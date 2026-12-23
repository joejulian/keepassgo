package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

var errLocalVaultRetargeted = errors.New("original local vault now points to a different file")

// localVaultRevision is evidence for replacing a known local path, separate
// from the WebDAV merge baseline. The image is immutable.
type localVaultRevision struct {
	target string
	image  []byte
}

func resolveLocalVaultTarget(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

// RemoveRemoteBinding saves the live vault without the selected profile to its
// verified local source. It never contacts WebDAV or deletes a sign-in entry.
func (m *Manager) RemoveRemoteBinding(localPath, profileID, credentialID string) error {
	if m.locked {
		return ErrLocked
	}
	profiles, err := profileRevisions(m.model.RemoteProfiles)
	if err != nil {
		return fmt.Errorf("resolve selected remote profile: %w", err)
	}
	selected, ok := profiles[profileID]
	if !ok {
		return fmt.Errorf("resolve selected remote profile: %w", vault.ErrRemoteProfileNotFound)
	}
	path, cache, err := m.remoteDetachCache(localPath, selected.profile, credentialID)
	if err != nil {
		return err
	}

	next := *m
	// Removing a profile compacts the slice in place. Keep the live model
	// unchanged until the replacement file has been published.
	next.model.RemoteProfiles = slices.Clone(m.model.RemoteProfiles)
	next.model.RemoveRemoteProfileByID(profileID)
	encoded, err := next.persistableBytes()
	if err != nil {
		return err
	}
	if err := cache.replace(path, encoded); err != nil {
		return fmt.Errorf("save vault without remote sync: %w", err)
	}
	next.path = path
	next.clearRemoteTarget()
	next.setLocalPersistedBytes(cache.target, encoded)
	*m = next
	return nil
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

func (cache localVaultRevision) replace(path string, encoded []byte) error {
	return cache.replaceWithStager(path, encoded, stageVaultFile)
}

func (cache localVaultRevision) replaceWithStager(path string, encoded []byte, stage func(string, []byte) (string, error)) error {
	staged, err := stage(cache.target, encoded)
	if err != nil {
		return err
	}
	defer removeStagedVault(staged)

	// These checks narrow the race with external writers; rename is not a
	// compare-and-swap. Publish only to the captured target, never a new alias target.
	if err := cache.checkRevision(); err != nil {
		return err
	}
	if err := cache.checkPath(path); err != nil {
		return err
	}
	if err := os.Rename(staged, cache.target); err != nil {
		return fmt.Errorf("replace original local vault: %w", err)
	}
	syncPublishedVaultDirectory(filepath.Dir(cache.target))
	return nil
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
