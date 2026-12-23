package session

import (
	"errors"
	"fmt"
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
	// ErrRemoteSetupReopenRequired prevents replay after either partial outcome.
	ErrRemoteSetupReopenRequired = errors.New("reopen the local vault before trying remote setup again")
)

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
	if m.remoteSetupNeedsReopen {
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
	push, err := next.prepareWebDAVPush(client, path)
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

	pushed, err := next.writeWebDAVPush(client, path, push)
	if err != nil {
		return err
	}
	if err := cache.replace(localPath, encoded); err != nil {
		m.remoteSetupNeedsReopen = true
		return fmt.Errorf("%w: %w", ErrRemoteSetupCacheSave, err)
	}
	cache.image = encoded
	next.localCacheRevision = cache
	next.encoded = encoded
	next.adoptRemotePush(client, path, pushed)
	if err := syncDirectory(filepath.Dir(cache.target)); err != nil {
		next.remoteSetupNeedsReopen = true
		*m = next
		return fmt.Errorf("%w: %w", ErrRemoteSetupCacheDurability, err)
	}
	*m = next
	return nil
}
