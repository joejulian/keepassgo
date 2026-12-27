package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestSecuritySettingsRejectsNewerLocalFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	initial := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	var manager, peer Manager
	if _, err := manager.CreateLocal(path, key, initial, false); err != nil {
		t.Fatal(err)
	}
	_, selection := manager.SecuritySettingsSnapshot()
	if err := peer.Open(path, key); err != nil {
		t.Fatal(err)
	}
	peer.Replace(vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny's revised plan"}}})
	if err := peer.Save(); err != nil {
		t.Fatal(err)
	}
	changed, err := manager.SaveSecuritySettings(selection, vault.SecuritySettings{Cipher: vault.CipherChaCha20}, false)
	if changed != SecuritySettingsUnchanged || !errors.Is(err, ErrVaultFileChanged) {
		t.Errorf("Settings save after a peer's Bellagio save = (%v, %v), want unchanged with ErrVaultFileChanged", changed, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, peer.EncodedBytes()) {
		t.Errorf("Bellagio file after rejected Settings save: kept peer revision=%t, err=%v", bytes.Equal(got, peer.EncodedBytes()), err)
	}
	if got := manager.SecuritySettings(); got != initial {
		t.Errorf("Bellagio settings after rejection = %+v, want %+v", got, initial)
	}
}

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
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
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
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, onDisk) {
		t.Errorf("Bellagio file after stale synchronization: unchanged=%t, err=%v; want unchanged file", bytes.Equal(got, onDisk), err)
	}
}

func TestPreparedSynchronizationDoesNotOverwriteNewerEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	var manager Manager
	settings := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	if _, err := manager.CreateLocal(path, key, settings, false); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := manager.SnapshotForSynchronization()
	snapshot.Replace(vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny's old plan"}}})
	prepared, err := PrepareSynchronization(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	manager.Replace(vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny's revised plan"}}})
	if err := manager.ApplyPreparedSynchronization(prepared); !errors.Is(err, ErrVaultSelectionChanged) {
		t.Errorf("commit after newer Bellagio edit = %v, want ErrVaultSelectionChanged", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
		t.Errorf("Bellagio file after stale edit sync: unchanged=%t, err=%v; want unchanged file", bytes.Equal(got, before), err)
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := model.EntryByID("danny"); err != nil || entry.Title != "Danny's revised plan" {
		t.Errorf("Bellagio entry after stale sync = %q, %v; want Danny's revised plan", entry.Title, err)
	}
}

func TestPreparedSynchronizationCommitsThroughQuickLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	var manager Manager
	settings := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	if _, err := manager.CreateLocal(path, key, settings, false); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.SnapshotForSynchronization()
	snapshot.Replace(vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny's escape route"}}})
	prepared, err := PrepareSynchronization(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.QuickLock(); err != nil {
		t.Fatal(err)
	}
	if err := manager.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatalf("commit Bellagio sync after Quick Lock = %v, want success", err)
	}
	if !manager.QuickUnlockAvailable() {
		t.Fatal("sync commit did not preserve Quick Lock")
	}
	if err := manager.QuickUnlock(); err != nil {
		t.Fatal(err)
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	if len(model.Entries) != 1 || model.Entries[0].Title != "Danny's escape route" {
		t.Error("Quick Unlock after the sync commit did not load Danny's escape route")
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
	if manager.ApplyPreparedLockedUnlock(unlockSelection, image, prepared) || !manager.IsLocked() {
		t.Error("ApplyPreparedLockedUnlock accepted a result from before reopening Bellagio")
	}
}
