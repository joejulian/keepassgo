package session

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

func publishStagedVault(staged, destination string) error {
	// Android disallows hard links from apps. Rename the fully written
	// file with an explicit no-replace flag, or leave both paths untouched.
	err := unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, destination, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return fmt.Errorf("atomic no-replace vault creation is unsupported: %w", err)
	}
	return err
}
