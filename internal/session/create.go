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

	path, target, err := publishNewVault(path, next.encoded, useAvailableName, publish)
	if err != nil {
		return "", err
	}
	next.path = path
	next.setPersistedBytes(next.encoded)
	next.localCacheRevision = localVaultRevision{target: target, image: next.encoded}
	*m = next
	return path, nil
}

func publishNewVault(path string, content []byte, useAvailableName bool, publish func(staged, destination string) error) (candidate, target string, err error) {
	dir := localVaultParent(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("create parent directory for new vault: %w", err)
	}
	dir, err = resolveLocalVaultTarget(dir)
	if err != nil {
		return "", "", fmt.Errorf("resolve parent directory for new vault: %w", err)
	}
	staged, err := stageVaultFile(filepath.Join(dir, filepath.Base(path)), content)
	if err != nil {
		return "", "", err
	}
	published := false
	defer func() {
		if !published {
			removeStagedVault(staged)
		}
	}()
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	candidate = path
	for suffix := 2; ; suffix++ {
		// The publisher consumes the stage on success without replacing
		// any existing directory entry, including a dangling symlink.
		target := filepath.Join(dir, filepath.Base(candidate))
		err := publish(staged, target)
		if err == nil {
			published = true
			syncPublishedVaultDirectory(dir)
			return candidate, target, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", "", fmt.Errorf("publish new vault: %w", err)
		}
		if !useAvailableName {
			return "", "", fmt.Errorf("create new vault at %q: %w", candidate, os.ErrExist)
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
	// A sync failure after publication is not a create failure.
	if err := syncVaultDirectory(path); err != nil {
		slog.Warn("could not sync published vault directory")
	}
}

func syncVaultDirectory(path string) (returnErr error) {
	// os.File.Sync cannot flush a directory handle on Windows.
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open vault directory for sync: %w", err)
	}
	defer func() {
		if err := dir.Close(); err != nil && returnErr == nil {
			returnErr = fmt.Errorf("close vault directory: %w", err)
		}
	}()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync vault directory: %w", err)
	}
	return nil
}
