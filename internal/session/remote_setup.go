package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

var (
	// ErrUnverifiedLocalVault means setup cannot safely replace its local cache.
	ErrUnverifiedLocalVault = errors.New("no verified local vault for remote setup")
	// ErrRemoteSetupCacheSave means the destination acknowledged the PUT but the
	// local cache was not replaced. The previous binding is still active.
	ErrRemoteSetupCacheSave = errors.New("remote setup wrote the destination but could not save the local cache")
	// ErrRemoteSetupCacheDurability means setup adopted the new binding after
	// replacing the cache, but could not confirm the rename's durability.
	ErrRemoteSetupCacheDurability = errors.New("remote setup replaced the local cache but could not verify its durability")
	// ErrRemoteSetupReopenRequired prevents setup replay after a partial or uncertain outcome.
	ErrRemoteSetupReopenRequired = errors.New("check the WebDAV target and reopen the local vault before trying remote setup again")
)

// RemoteSetupBlocked reports whether setup on this target requires recovery.
func (m *Manager) RemoteSetupBlocked(client webdav.Client, path string) bool {
	_, blocked := m.remoteSetupBlocked[client.SetupTarget(path)]
	return blocked
}

func (m *Manager) blockRemoteSetup(client webdav.Client, path string) {
	// Manager snapshots share the map until a setup adds a blocked target.
	blocked := make(map[string]struct{}, len(m.remoteSetupBlocked)+1)
	maps.Copy(blocked, m.remoteSetupBlocked)
	blocked[client.SetupTarget(path)] = struct{}{}
	m.remoteSetupBlocked = blocked
}

// SetupRemoteBinding pushes to the submitted target and stores configure's
// binding edit only in the local cache. It adopts the pushed revision only
// after the cache is replaced, even if directory sync then fails. It never
// saves through the old remote client.
func (m *Manager) SetupRemoteBinding(localPath string, client webdav.Client, path string, configure func(*vault.Model) error) error {
	return m.setupRemoteBinding(localPath, client, path, configure, syncVaultDirectory)
}

func (m *Manager) setupRemoteBinding(localPath string, client webdav.Client, path string, configure func(*vault.Model) error, syncDirectory func(string) error) error {
	if m.locked {
		return ErrLocked
	}
	if m.RemoteSetupBlocked(client, path) {
		return ErrRemoteSetupReopenRequired
	}
	if localPath == "" || localPath != m.LocalVaultPath() {
		return ErrUnverifiedLocalVault
	}
	cache := m.localCacheRevision
	if cache.target == "" {
		return ErrUnverifiedLocalVault
	}
	if err := cache.check(localPath); err != nil {
		return fmt.Errorf("%w: %w", ErrUnverifiedLocalVault, err)
	}

	next := m.cloneForBackground()
	image, version, err := client.OpenForSetup(path)
	missing := errors.Is(err, webdav.ErrNotFound)
	if err != nil && !missing {
		return err
	}
	var other vault.Model
	var config *vault.KDBXConfig
	if !missing {
		if !webdav.IsStrongETag(version.ETag) {
			return webdav.ErrSetupRevision
		}
		other, config, err = vault.LoadKDBXWithConfig(bytes.NewReader(image), next.key)
		if err != nil {
			return fmt.Errorf("decode WebDAV vault for setup: %w", err)
		}
	}
	push, err := next.mergeWebDAVPush(other, config, version)
	if err != nil {
		return err
	}
	// The push and cache share merge data; the local-only binding edit must
	// neither mutate the live model nor become part of the pending PUT.
	next.model = push.local.Clone()
	if err := configure(&next.model); err != nil {
		return err
	}
	encoded, err := next.persistableBytes()
	if err != nil {
		return err
	}

	pushed, err := next.writeWebDAVPush(client, path, push, func(path string, body io.Reader, version webdav.Version) (webdav.Version, error) {
		return client.SaveForSetup(path, body, version, missing)
	})
	if err != nil {
		if errors.Is(err, webdav.ErrSetupOutcomeUnknown) {
			m.blockRemoteSetup(client, path)
		}
		return err
	}
	if err := cache.replace(localPath, encoded); err != nil {
		m.blockRemoteSetup(client, path)
		return fmt.Errorf("%w: %w", ErrRemoteSetupCacheSave, err)
	}
	cache.image = encoded
	next.localCacheRevision = cache
	next.encoded = encoded
	next.adoptRemotePush(client, path, pushed)
	if err := syncDirectory(filepath.Dir(cache.target)); err != nil {
		next.blockRemoteSetup(client, path)
		*m = next
		return fmt.Errorf("%w: %w", ErrRemoteSetupCacheDurability, err)
	}
	*m = next
	return nil
}
