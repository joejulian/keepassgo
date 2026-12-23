package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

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

func resolveLocalVaultSlot(path string) (string, error) {
	dir, err := resolveLocalVaultTarget(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(path)), nil
}

// writeLocalVaultImage resolves the target before writing, not after. If the
// destination cannot be resolved (e.g. a dangling symlink), preserve ordinary
// Save behavior but don't produce evidence for a subsequent setup.
func writeLocalVaultImage(path string, image []byte) (localVaultRevision, error) {
	target, err := resolveLocalVaultTarget(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			// An unresolved slot still falls back to the ordinary write.
			target, _ = resolveLocalVaultSlot(path)
		}
	}
	destination := path
	if target != "" {
		destination = target
	}
	if err := os.WriteFile(destination, image, 0o600); err != nil {
		return localVaultRevision{}, err
	}
	return localVaultRevision{target: target, image: image}, nil
}

func (cache localVaultRevision) replace(path string, encoded []byte) error {
	staged, err := stageVaultFile(cache.target, encoded)
	if err != nil {
		return err
	}
	defer removeStagedVault(staged)

	// Recheck the path and exact image after staging, close to the rename.
	if err := cache.check(path); err != nil {
		return err
	}
	if err := os.Rename(staged, cache.target); err != nil {
		return fmt.Errorf("replace original local vault: %w", err)
	}
	return nil
}

func (cache localVaultRevision) check(path string) error {
	target, err := resolveLocalVaultTarget(path)
	if err != nil {
		return fmt.Errorf("resolve original local vault: %w", err)
	}
	if target != cache.target {
		return errors.New("original local vault now points to a different file")
	}
	return cache.checkRevision()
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
