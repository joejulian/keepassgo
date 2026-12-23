package lifecycle

import (
	"bytes"
	"errors"

	"git.julianfamily.org/keepassgo/internal/vault"
)

var (
	// ErrNewKeyComponents indicates that an input does not match the selected mode.
	ErrNewKeyComponents = errors.New("enter and confirm the components for the selected master key type")
	// ErrNewPasswordMismatch directs the user back to password confirmation.
	ErrNewPasswordMismatch = errors.New("the new master passwords do not match")
	// ErrNewKeyFileMismatch directs the user back to key file confirmation.
	ErrNewKeyFileMismatch = errors.New("the selected key files do not contain the same bytes")
)

// ConfirmNewMasterKey checks two independent inputs without retaining them.
// The KDBX codec validates their use as credentials during preparation.
func ConfirmNewMasterKey(mode vault.MasterKeyMode, first, second vault.MasterKey) error {
	var password, keyFile bool
	switch mode {
	case vault.MasterKeyModePasswordOnly:
		password = true
	case vault.MasterKeyModeKeyFileOnly:
		keyFile = true
	case vault.MasterKeyModePasswordAndKeyFile:
		password, keyFile = true, true
	default:
		return ErrNewKeyComponents
	}
	matchesMode := func(key vault.MasterKey) bool {
		return (key.Password != "") == password && (len(key.KeyFileData) > 0) == keyFile
	}
	if !matchesMode(first) || !matchesMode(second) {
		return ErrNewKeyComponents
	}
	if first.Password != second.Password {
		return ErrNewPasswordMismatch
	}
	if !bytes.Equal(first.KeyFileData, second.KeyFileData) {
		return ErrNewKeyFileMismatch
	}
	return nil
}
