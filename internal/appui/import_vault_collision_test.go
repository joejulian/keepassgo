package appui

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestUIImportSameFilenameCreatesIndependentVaults(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	u := newUIWithSession("phone", &session.Manager{}, statePaths{
		DefaultSaveAsPath: filepath.Join(dir, "vault.kdbx"),
		RecentVaultsPath:  filepath.Join(dir, "recent.json"),
	})
	key := vault.MasterKey{Password: "test-fixture only"}
	encode := func(title string) []byte {
		t.Helper()
		var data bytes.Buffer
		model := vault.Model{Entries: []vault.Entry{{Title: title, Path: []string{"Root"}}}}
		if err := vault.SaveKDBXWithKey(&data, model, key); err != nil {
			t.Fatal(err)
		}
		return data.Bytes()
	}

	first := encode("First imported entry")
	second := encode("Second imported entry")
	const name = "shared-vault.kdbx"
	if err := u.importSharedVaultBytesAction(name, first); err != nil {
		t.Fatal(err)
	}
	firstPath := u.vaultPath.Text()
	if err := u.importSharedVaultBytesAction(name, second); err != nil {
		t.Fatal(err)
	}
	secondPath := u.vaultPath.Text()
	if firstPath != filepath.Join(dir, name) || secondPath != filepath.Join(dir, "shared-vault-2.kdbx") {
		t.Fatalf("managed import paths are not distinct: %q and %q", firstPath, secondPath)
	}
	if len(u.recentVaults) != 2 || u.recentVaults[0] != secondPath || u.recentVaults[1] != firstPath {
		t.Fatal("recents did not retain both imported vaults")
	}
	for _, check := range []struct {
		path    string
		title   string
		content []byte
	}{
		{firstPath, "First imported entry", first},
		{secondPath, "Second imported entry", second},
	} {
		got, err := os.ReadFile(check.path)
		if err != nil || !bytes.Equal(got, check.content) {
			t.Fatalf("stored %q differs from its input, read error %v", check.title, err)
		}
		mgr := &session.Manager{}
		if err := mgr.Open(check.path, key); err != nil {
			t.Fatal(err)
		}
		model, err := mgr.Current()
		if err != nil || len(model.Entries) != 1 || model.Entries[0].Title != check.title {
			t.Fatalf("independent import %q could not be reopened, error %v", check.title, err)
		}
	}
}
