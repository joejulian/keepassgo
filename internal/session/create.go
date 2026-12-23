package session

import (
	"crypto/rand"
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

var ErrStaleEncryptedCopySource = errors.New("the active vault changed; start Save Encrypted Copy again")

// EncryptedCopySource identifies an open/unlocked lifetime, not an edit revision.
// The non-zero-sized marker distinguishes even a reopen of the same vault.
type EncryptedCopySource struct {
	manager *Manager
	epoch   *byte
}

// EncryptedCopySource must be captured by the session owner before choosing
// a destination. Like other Manager operations, it is not concurrency-safe.
func (m *Manager) EncryptedCopySource() (EncryptedCopySource, error) {
	if m.locked {
		return EncryptedCopySource{}, ErrLocked
	}
	if !m.HasVault() {
		return EncryptedCopySource{}, ErrNoPath
	}
	return EncryptedCopySource{manager: m, epoch: m.copyEpoch}, nil
}

// SaveEncryptedCopy revalidates the source and publishes a new KDBX in the
// caller's already validated directory. The session owner must serialize the
// whole operation. It does not change the active vault or persisted revision.
func (m *Manager) SaveEncryptedCopy(source EncryptedCopySource, parent *os.Root, name string) error {
	if runtime.GOOS != "linux" {
		return errors.New("encrypted copy publication is only supported on Linux")
	}
	if m.locked {
		return ErrLocked
	}
	if !m.HasVault() || source.manager != m || source.epoch != m.copyEpoch {
		return ErrStaleEncryptedCopySource
	}
	if parent == nil || name != filepath.Base(name) || !strings.EqualFold(filepath.Ext(name), ".kdbx") {
		return errors.New("choose a new .kdbx filename in the destination folder")
	}
	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}
	return publishEncryptedCopy(parent, name, encoded)
}

func publishEncryptedCopy(parent *os.Root, name string, content []byte) error {
	// The stage cannot have the same name as the .kdbx destination.
	stage := ".keepassgo-vault-" + rand.Text()
	file, err := parent.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temporary vault file: %w", err)
	}
	defer func() {
		if err := parent.Remove(stage); err != nil {
			slog.Warn("could not remove staged encrypted copy")
		}
	}()
	if err := writeStagedVault(file, content); err != nil {
		_ = file.Close()
		return err
	}
	if err := parent.Link(stage, name); err != nil {
		return fmt.Errorf("publish encrypted copy: %w", err)
	}
	if dir, err := parent.Open("."); err == nil {
		defer dir.Close()
		syncVaultDirectory(dir)
	} else {
		slog.Warn("could not open published vault directory for sync")
	}
	return nil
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
	syncVaultDirectory(dir)
}

func syncVaultDirectory(dir *os.File) {
	// The vault is already visible; a sync failure is not a create failure.
	if err := dir.Sync(); err != nil {
		slog.Warn("could not sync published vault directory")
	}
}
