package session

import (
	"errors"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestVaultSelectionDoesNotSurviveReopeningSamePath(t *testing.T) {
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	settings := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	var manager Manager
	if _, err := manager.CreateLocal(path, key, settings, false); err != nil {
		t.Fatal(err)
	}
	_, selection := manager.SecuritySettingsSnapshot()
	if err := manager.Open(path, key); err != nil {
		t.Fatal(err)
	}
	change, err := manager.SaveSecuritySettings(selection, vault.SecuritySettings{Cipher: vault.CipherChaCha20}, false)
	if change != SecuritySettingsUnchanged || !errors.Is(err, ErrVaultSelectionChanged) {
		t.Errorf("SaveSecuritySettings after reopening Bellagio = (%v, %v), want unchanged with ErrVaultSelectionChanged", change, err)
	}
	if got := manager.SecuritySettings(); got != settings {
		t.Errorf("Bellagio settings after stale save = %+v, want %+v", got, settings)
	}

	if err := manager.Lock(); err != nil {
		t.Fatal(err)
	}
	image, unlockSelection := manager.PasswordUnlockSnapshot()
	prepared, err := PrepareUnlock(image, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if err := manager.Lock(); err != nil {
		t.Fatal(err)
	}
	if manager.ApplyPreparedPasswordUnlock(unlockSelection, image, prepared) || !manager.IsLocked() {
		t.Error("ApplyPreparedPasswordUnlock accepted a result from before reopening Bellagio")
	}
}
