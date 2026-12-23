//go:build !linux

package appui

import (
	"errors"
	"os"
)

func sharedVaultFileID(os.FileInfo) (uint64, uint64, bool) {
	return 0, 0, false
}

func renameSharedVaultNoReplace(_, _ string) error {
	return errors.New("recoverable Android vault import is unsupported on this platform")
}
