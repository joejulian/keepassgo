package session

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// synchronizationCache records the exact file read before detached work.
// The configured path may be a symlink; publication must not replace the link.
type synchronizationCache struct {
	path, target string
	file         os.FileInfo
	original     []byte
}

func captureSynchronizationCache(path string) (*synchronizationCache, error) {
	if path == "" {
		return nil, ErrNoPath
	}
	target, err := synchronizationTarget(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(target)
	if err != nil {
		return nil, fmt.Errorf("open local vault revision: %w", err)
	}
	defer f.Close()
	file, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat local vault revision: %w", err)
	}
	if !file.Mode().IsRegular() {
		return nil, fmt.Errorf("local vault target is not a regular file")
	}
	original, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read local vault revision: %w", err)
	}
	return &synchronizationCache{path: path, target: target, file: file, original: original}, nil
}

func synchronizationTarget(path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err == nil {
		target, err = filepath.Abs(target)
	}
	if err != nil {
		return "", fmt.Errorf("resolve local vault for synchronization: %w", err)
	}
	return target, nil
}

// publish runs in the serialized apply callback. It stages one encrypted
// image (including fsync), re-resolves the path, reads at most the original
// image size plus one byte, and renames. No network or KDBX coding runs here.
// The check and rename are not a CAS against external writers.
func (c *synchronizationCache) publish(encoded []byte) error {
	return replaceFileAfterCheck(c.target, encoded, c.check)
}

func (c *synchronizationCache) check() error {
	target, err := synchronizationTarget(c.path)
	if err != nil {
		return err
	}
	if target != c.target {
		return ErrSynchronizationTargetChanged
	}
	f, err := os.Open(target)
	if err != nil {
		return fmt.Errorf("reopen local vault revision: %w", err)
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat current local vault revision: %w", err)
	}
	if !os.SameFile(c.file, current) || current.Size() != int64(len(c.original)) {
		return ErrSynchronizationTargetChanged
	}
	content, err := io.ReadAll(io.LimitReader(f, int64(len(c.original))+1))
	if err != nil {
		return fmt.Errorf("read current local vault revision: %w", err)
	}
	if !bytes.Equal(content, c.original) {
		return ErrSynchronizationTargetChanged
	}
	return nil
}
