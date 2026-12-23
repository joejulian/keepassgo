package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/filecommit"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

var errLocalVaultRetargeted = errors.New("original local vault now points to a different file")

// localVaultRevision is evidence for replacing a known local path, separate
// from the WebDAV merge baseline. The image is immutable.
type localVaultRevision struct {
	target string
	image  []byte
	// Set after detach; subsequent writes to the original path must still
	// refer to the file we published, not a replacement with identical bytes.
	detachedFile os.FileInfo
}

// Split without cleaning: a symlink immediately before ".." changes which
// parent the filesystem actually traverses.
func splitLocalVaultPath(path string) (dir, name string) {
	dir, name = filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	return dir, name
}

func (m *Manager) isDetachedLocalDestination(path string) bool {
	revision := m.localRevision
	if revision.detachedFile == nil {
		return false
	}
	if path == m.path {
		return true
	}
	if target, err := resolveLocalVaultTarget(path); err == nil && target == revision.target {
		return true
	}
	info, err := os.Stat(path)
	return err == nil && os.SameFile(revision.detachedFile, info)
}

func (m *Manager) checkDetachedLocalSource() error {
	revision := m.localRevision
	if revision.detachedFile == nil {
		return nil
	}
	if err := revision.checkPath(m.path); err != nil {
		return err
	}
	return revision.checkRevision()
}

// writeLocalRevision is the publication boundary for writes to the current
// source. A different Save As destination may establish a new local revision.
func (m *Manager) writeLocalRevision(path string, encoded []byte, write func() (string, error)) error {
	if m.isDetachedLocalDestination(path) {
		return m.replaceDetachedLocalRevision(path, encoded)
	}
	target, err := write()
	if err != nil {
		return err
	}
	if m.IsRemote() {
		// A local Save As copy isn't a revision of the WebDAV source.
		m.encoded = encoded
	} else {
		m.setLocalPersistedBytes(target, encoded)
	}
	return nil
}

func (m *Manager) replaceDetachedLocalRevision(path string, encoded []byte) error {
	revision := m.localRevision
	if err := revision.checkPath(m.path); err != nil {
		return err
	}
	info, err := revision.replace(path, encoded, stageVaultFile, filecommit.Replace)
	if info != nil {
		m.setLocalPersistedBytes(revision.target, encoded)
		m.localRevision.detachedFile = info
	}
	return err
}

func resolveLocalVaultTarget(path string) (string, error) {
	if runtime.GOOS == "windows" && !filepath.IsAbs(path) {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		path = absolute
	}
	if !filepath.IsAbs(path) && filepath.VolumeName(path) == "" {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Abs and Join clean away ".." before following intermediate links.
		path = dir + string(filepath.Separator) + path
	}
	return filepath.EvalSymlinks(path)
}

// RemoveRemoteBinding saves the live vault without the selected profile to its
// verified local source. It never contacts WebDAV or deletes a sign-in entry.
func (m *Manager) RemoveRemoteBinding(localPath, profileID, credentialID string) error {
	_, err := m.RemoveRemoteBindingAfter(localPath, profileID, credentialID, nil)
	return err
}

// RemoveRemoteBindingAfter runs the restart-settings publication after
// validating the current target but before replacing the vault. The callback
// receives the captured local target for matching aliases. The result reports
// whether the replacement is visible, independently of its durability.
func (m *Manager) RemoveRemoteBindingAfter(localPath, profileID, credentialID string, beforePublish func(string) error) (bool, error) {
	return m.removeRemoteBindingAfter(localPath, profileID, credentialID, beforePublish, filecommit.Replace)
}

func (m *Manager) removeRemoteBindingAfter(localPath, profileID, credentialID string, beforePublish func(string) error, publish func(string, string) (bool, error)) (bool, error) {
	if m.locked {
		return false, ErrLocked
	}
	profiles, err := profileRevisions(m.model.RemoteProfiles)
	if err != nil {
		return false, fmt.Errorf("resolve selected remote profile: %w", err)
	}
	selected, ok := profiles[profileID]
	if !ok {
		return false, fmt.Errorf("resolve selected remote profile: %w", vault.ErrRemoteProfileNotFound)
	}
	path, cache, err := m.remoteDetachCache(localPath, selected.profile, credentialID)
	if err != nil {
		return false, err
	}
	if err := cache.checkRevision(); err != nil {
		return false, err
	}

	next := *m
	// Removing a profile compacts the slice in place. Keep the live model
	// unchanged until the replacement file has been published.
	next.model.RemoteProfiles = slices.Clone(m.model.RemoteProfiles)
	next.model.RemoveRemoteProfileByID(profileID)
	encoded, err := next.persistableBytes()
	if err != nil {
		return false, err
	}
	if beforePublish != nil {
		if err := beforePublish(cache.target); err != nil {
			return false, err
		}
	}
	info, err := cache.replace(path, encoded, stageVaultFile, publish)
	if info == nil {
		return false, fmt.Errorf("save vault without remote sync: %w", err)
	}
	next.path = path
	next.clearRemoteTarget()
	next.setLocalPersistedBytes(cache.target, encoded)
	next.localRevision.detachedFile = info
	*m = next
	return true, err
}

func (m *Manager) remoteDetachCache(localPath string, profile vault.RemoteProfile, credentialID string) (string, localVaultRevision, error) {
	path := m.LocalVaultPath()
	cache := m.localRevision
	if m.IsRemote() {
		cache = m.localCacheRevision
		entry, err := m.model.EntryByID(credentialID)
		if err != nil || profile.Backend != vault.RemoteBackendWebDAV ||
			!m.matchesRemoteTarget(profile.BaseURL, profile.Path, entry.Username) {
			return "", localVaultRevision{}, errors.New("selected remote binding does not match the active WebDAV target")
		}
	}
	if cache.target == "" {
		return "", localVaultRevision{}, errors.New("no verified original local vault; open the local vault directly before stopping remote sync")
	}
	if localPath == "" || localPath != path {
		return "", localVaultRevision{}, errors.New("selected local path does not match the original local vault")
	}
	if err := cache.checkPath(path); err != nil {
		return "", localVaultRevision{}, err
	}
	return path, cache, nil
}

func (m *Manager) matchesRemoteTarget(baseURL, path, username string) bool {
	return m.IsRemote() &&
		strings.TrimRight(baseURL, "/") == strings.TrimRight(m.remoteClient.BaseURL, "/") &&
		strings.TrimLeft(path, "/") == strings.TrimLeft(m.remotePath, "/") &&
		username == m.remoteClient.Username
}

func (m *Manager) clearRemoteTarget() {
	m.remoteClient = nil
	m.remotePath = ""
	m.remoteVersion = webdav.Version{}
	m.requireRemoteETag = false
	m.localCachePath = ""
	m.localCacheRevision = localVaultRevision{}
	m.lastRemotePush = nil
}

func (cache localVaultRevision) replace(path string, encoded []byte, stage func(string, []byte) (string, error), publish func(string, string) (bool, error)) (os.FileInfo, error) {
	if err := cache.checkPath(path); err != nil {
		return nil, err
	}
	staged, err := stage(cache.target, encoded)
	if err != nil {
		return nil, err
	}
	defer removeStagedVault(staged)
	info, err := stagedVaultIdentity(staged)
	if err != nil {
		return nil, fmt.Errorf("inspect staged vault: %w", err)
	}

	// These checks narrow the race with external writers; rename is not a
	// compare-and-swap. Publish only to the captured target, never a new alias target.
	if err := cache.checkRevision(); err != nil {
		return nil, err
	}
	if err := cache.checkPath(path); err != nil {
		return nil, err
	}
	published, err := publish(staged, cache.target)
	if !published {
		return nil, err
	}
	return info, err
}

// Stat by handle records the file ID even on Windows, where path-based
// FileInfo may look up identity lazily after the staged name has moved.
func stagedVaultIdentity(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if err := errors.Join(statErr, closeErr); err != nil {
		return nil, err
	}
	return info, nil
}

func (cache localVaultRevision) checkPath(path string) error {
	target, err := resolveLocalVaultTarget(path)
	if err != nil {
		return fmt.Errorf("resolve original local vault: %w", err)
	}
	if target != cache.target {
		return errLocalVaultRetargeted
	}
	return nil
}

func (cache localVaultRevision) checkRevision() error {
	info, err := os.Lstat(cache.target)
	if err != nil {
		return fmt.Errorf("inspect original local vault: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("original local vault is no longer a regular file")
	}
	if cache.detachedFile != nil && !os.SameFile(cache.detachedFile, info) {
		return errors.New("original local vault was replaced")
	}
	// Match normal Save permissions without truncating the file.
	file, err := os.OpenFile(cache.target, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open original local vault for replacement: %w", err)
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect opened local vault: %w", err)
	}
	if !os.SameFile(info, opened) {
		return errors.New("original local vault was replaced")
	}
	content, err := io.ReadAll(io.LimitReader(file, int64(len(cache.image))+1))
	if err != nil {
		return fmt.Errorf("read original local vault: %w", err)
	}
	current, err := os.Lstat(cache.target)
	if err != nil {
		return fmt.Errorf("recheck original local vault: %w", err)
	}
	if !os.SameFile(opened, current) || !bytes.Equal(content, cache.image) {
		return errors.New("original local vault has changed since it was saved; no file was replaced")
	}
	return nil
}
