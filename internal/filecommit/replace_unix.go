//go:build !windows

// Package filecommit publishes staged, already-synced files.
package filecommit

import (
	"fmt"
	"os"
	"path/filepath"
)

// Replace publishes a staged file and reports whether it is visible even
// when syncing its directory fails.
func Replace(staged, destination string) (published bool, err error) {
	dir, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return false, fmt.Errorf("open parent directory: %w", err)
	}
	defer func() { _ = dir.Close() }() // Sync, not Close, determines durability.
	if err := os.Rename(staged, destination); err != nil {
		return false, fmt.Errorf("replace file: %w", err)
	}
	if err := dir.Sync(); err != nil {
		return true, fmt.Errorf("sync parent directory: %w", err)
	}
	return true, nil
}
