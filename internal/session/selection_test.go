package session

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestPreparedSynchronizationRejectsSnapshotFromBeforeReopen(t *testing.T) {
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	settings := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	var manager Manager
	if _, err := manager.CreateLocal(path, key, settings, false); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.SnapshotForSynchronization()
	snapshot.Replace(vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny's blueprint"}}})

	// The worker starts after the live manager has reopened the very same path.
	if err := manager.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if err := manager.QuickLock(); err != nil {
		t.Fatal(err)
	}
	before := manager.EncodedBytes()
	prepared, err := PrepareSynchronization(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.ApplyPreparedSynchronization(prepared); !errors.Is(err, ErrVaultSelectionChanged) {
		t.Errorf("ApplyPreparedSynchronization after Bellagio reopen = %v, want ErrVaultSelectionChanged", err)
	}
	if !manager.QuickUnlockAvailable() || !bytes.Equal(manager.EncodedBytes(), before) {
		t.Error("stale synchronization changed the reopened Bellagio Quick Lock image")
	}
}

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
