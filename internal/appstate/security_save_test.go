package appstate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestFailedSecurityAutosaveLeavesSettingsRetryable(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	manager := &session.Manager{}
	if err := manager.Create(vault.Model{}, key); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "bellagio.kdbx")
	if err := manager.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	old := manager.SecuritySettings()
	before := manager.EncodedBytes()
	backup := filepath.Join(dir, "bellagio-original.kdbx")
	// Temporarily remove the save target without modifying the source bytes.
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	state := State{Session: manager, Dirty: true}
	requested := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: old.KDF}
	if err := state.ConfigureSecurity(requested); err == nil {
		t.Fatal("ConfigureSecurity against unavailable target succeeded")
	}
	if got := manager.SecuritySettings(); got != old || !bytes.Equal(before, manager.EncodedBytes()) || !state.Dirty {
		t.Errorf("failed autosave advertised %v, want %v with the old encoded vault and previous dirty state", got, old)
	}
	if original, err := os.ReadFile(backup); err != nil || !bytes.Equal(before, original) {
		t.Errorf("original file bytes changed after failed settings save, read error = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	if err := state.ConfigureSecurity(requested); err != nil || state.Dirty {
		t.Fatalf("retry security autosave: error = %v, dirty = %t", err, state.Dirty)
	}
	var reopened session.Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if got := reopened.SecuritySettings(); got != requested {
		t.Errorf("reopened settings = %v, want %v from retry", got, requested)
	}
}
