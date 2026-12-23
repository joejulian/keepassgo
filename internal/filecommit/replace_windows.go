//go:build windows

package filecommit

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// Replace publishes a staged file using the Windows write-through move API
// rather than attempting to fsync a directory handle.
func Replace(staged, destination string) (published bool, err error) {
	from, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return false, fmt.Errorf("encode staged path: %w", err)
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return false, fmt.Errorf("encode destination path: %w", err)
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return false, fmt.Errorf("replace file with write-through: %w", err)
	}
	return true, nil
}
