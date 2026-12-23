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
	// Excluded by a direct remote open: the file identity is known, but
	// the current model and merge baseline came from the remote alone.
	excludedFromModel bool
}

func localVaultParent(path string) string {
	// Unlike Dir, Split does not collapse an intermediate "link/..".
	dir, _ := filepath.Split(path)
	if dir == "" {
		return "."
	}
	return dir
}

func resolveLocalVaultTarget(path string) (string, error) {
	// Resolve links before interpreting ".."; filepath.Abs cleans it first.
	original := path
	if !filepath.IsAbs(path) && filepath.VolumeName(path) == "" && path != "" && !os.IsPathSeparator(path[0]) {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = dir + string(filepath.Separator) + path
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return "", err
	}
	actual, err := os.Stat(original)
	if err != nil {
		return "", err
	}
	resolved, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	if !os.SameFile(actual, resolved) {
		return "", errors.New("resolved vault path refers to a different file")
	}
	return target, nil
}

func confirmedLocalVaultTarget(path, before string) string {
	if after, err := resolveLocalVaultTarget(path); err == nil && before == after {
		return after
	}
	return ""
}

// writeLocalVaultImage uses the original path for ordinary Save, even when
// no stable target can be recorded for a subsequent atomic setup replacement.
func writeLocalVaultImage(path string, image []byte) (localVaultRevision, error) {
	target, err := resolveLocalVaultTarget(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			// Capture a new slot, but leave a dangling link unverified.
			if parent, parentErr := resolveLocalVaultTarget(localVaultParent(path)); parentErr == nil {
				target = filepath.Join(parent, filepath.Base(path))
			}
		}
	}
	if err := os.WriteFile(path, image, 0o600); err != nil {
		return localVaultRevision{}, err
	}
	return localVaultRevision{target: confirmedLocalVaultTarget(path, target), image: image}, nil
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
