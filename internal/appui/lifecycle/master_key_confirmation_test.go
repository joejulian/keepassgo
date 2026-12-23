package lifecycle

import (
	"errors"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestConfirmNewMasterKey(t *testing.T) {
	password := vault.MasterKey{Password: "  Ocean's Eleven  "}
	file := vault.MasterKey{KeyFileData: []byte("Bellagio vault")}
	both := vault.MasterKey{Password: password.Password, KeyFileData: file.KeyFileData}

	tests := []struct {
		name          string
		mode          vault.MasterKeyMode
		first, second vault.MasterKey
		want          error
	}{
		{name: "password", mode: vault.MasterKeyModePasswordOnly, first: password, second: password},
		{name: "key file", mode: vault.MasterKeyModeKeyFileOnly, first: file,
			second: vault.MasterKey{KeyFileData: []byte("Bellagio vault")}},
		{name: "composite", mode: vault.MasterKeyModePasswordAndKeyFile, first: both, second: both},
		{name: "password whitespace differs", mode: vault.MasterKeyModePasswordOnly, first: password,
			second: vault.MasterKey{Password: "Ocean's Eleven"}, want: ErrNewPasswordMismatch},
		{name: "file bytes differ", mode: vault.MasterKeyModePasswordAndKeyFile, first: both,
			second: vault.MasterKey{Password: password.Password, KeyFileData: []byte("Mirage vault")}, want: ErrNewKeyFileMismatch},
		{name: "empty password", mode: vault.MasterKeyModePasswordOnly, want: ErrNewKeyComponents},
		{name: "empty key file", mode: vault.MasterKeyModeKeyFileOnly, want: ErrNewKeyComponents},
		{name: "missing confirmation file", mode: vault.MasterKeyModePasswordAndKeyFile, first: both, second: password, want: ErrNewKeyComponents},
		{name: "unexpected file", mode: vault.MasterKeyModePasswordOnly, first: password, second: both, want: ErrNewKeyComponents},
		{name: "unexpected password", mode: vault.MasterKeyModeKeyFileOnly, first: both, second: file, want: ErrNewKeyComponents},
		{name: "missing mode", first: both, second: both, want: ErrNewKeyComponents},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ConfirmNewMasterKey(tt.mode, tt.first, tt.second); !errors.Is(err, tt.want) {
				t.Errorf("ConfirmNewMasterKey(%q, %s) error = %v, want %v", tt.mode, tt.name, err, tt.want)
			}
		})
	}
}
