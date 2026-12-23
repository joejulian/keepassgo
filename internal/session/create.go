package session

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"git.julianfamily.org/keepassgo/internal/vault"
)

// CreateLocal creates an empty vault and activates it only after the file
// has been published. If useAvailableName is true, it tries numbered names
// when the requested path is occupied; otherwise the error matches os.ErrExist.
func (m *Manager) CreateLocal(path string, key vault.MasterKey, settings vault.SecuritySettings, useAvailableName bool) (string, error) {
	return m.createLocal(path, key, settings, useAvailableName, publishStagedVault)
}

// StoreImportedVault stores an independent copy of an incoming KDBX at the
// requested path or a numbered alternative. It never replaces another vault.
func StoreImportedVault(path string, content []byte) (string, error) {
	if path == "" {
		return "", ErrNoPath
	}
	return publishNewVault(path, content, true, publishStagedVault)
}

// SaveEncryptedCopy publishes the current unlocked vault as a new KDBX.
// It preserves vault contents (including remote profiles) without changing the
// active target, remote binding, or last persisted revision.
func (m *Manager) SaveEncryptedCopy(path string) error {
	if m.locked {
		return ErrLocked
	}
	if !m.HasVault() || path == "" {
		return ErrNoPath
	}
	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}
	_, err = publishNewVault(path, encoded, false, publishStagedVault)
	return err
}

func (m *Manager) createLocal(
	path string,
	key vault.MasterKey,
	settings vault.SecuritySettings,
	useAvailableName bool,
	publish func(staged, destination string) error,
) (string, error) {
	if path == "" {
		return "", ErrNoPath
	}
	var next Manager
	if err := next.ConfigureSecurity(settings); err != nil {
		return "", err
	}
	if err := next.Create(vault.Model{}, key); err != nil {
		return "", err
	}

	path, err := publishNewVault(path, next.encoded, useAvailableName, publish)
	if err != nil {
		return "", err
	}
	next.path = path
	next.setPersistedBytes(next.encoded)
	*m = next
	return path, nil
}

func publishNewVault(path string, content []byte, useAvailableName bool, publish func(staged, destination string) error) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create parent directory for new vault: %w", err)
	}
	staged, err := stageVaultFile(path, content)
	if err != nil {
		return "", err
	}
	published := false
	defer func() {
		if !published {
			removeStagedVault(staged)
		}
	}()
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	candidate := path
	for suffix := 2; ; suffix++ {
		// The publisher consumes the stage on success without replacing
		// any existing directory entry, including a dangling symlink.
		err := publish(staged, candidate)
		if err == nil {
			published = true
			syncPublishedVaultDirectory(dir)
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("publish new vault: %w", err)
		}
		if !useAvailableName {
			return "", fmt.Errorf("create new vault at %q: %w", candidate, os.ErrExist)
		}
		candidate = fmt.Sprintf("%s-%d%s", stem, suffix, ext)
	}
}

func removeStagedVault(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("could not remove staged vault file")
	}
}

func syncPublishedVaultDirectory(path string) {
	// os.File.Sync cannot flush a directory handle on Windows.
	if runtime.GOOS == "windows" {
		return
	}
	dir, err := os.Open(path)
	if err != nil {
		slog.Warn("could not open published vault directory for sync")
		return
	}
	defer func() {
		if err := dir.Close(); err != nil {
			slog.Warn("could not close published vault directory")
		}
	}()
	// The vault is already visible; a sync failure is not a create failure.
	if err := dir.Sync(); err != nil {
		slog.Warn("could not sync published vault directory")
	}
}
