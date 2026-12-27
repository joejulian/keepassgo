package appui

import (
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestRepeatedDuplicateKeepsBothIDsAfterReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "fixture.kdbx")
	key := vault.MasterKey{Password: "synthetic duplicate fixture"}
	manager := &session.Manager{}
	root := []string{"Root"}
	const id = "f9e94d86d4874c7c943a70772dbe727f"
	if err := manager.Create(vault.Model{Entries: []vault.Entry{
		{ID: id, Title: "Fixture original", Path: root, Notes: "preserve original"},
	}}, key); err != nil {
		t.Fatal(err)
	}
	if err := manager.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	u := newUIWithSession("desktop", manager)
	duplicate := func() string {
		t.Helper()
		u.state.SelectedEntryID = id
		if err := u.duplicateSelectedEntryAction(); err != nil {
			t.Fatal(err)
		}
		return u.state.SelectedEntryID
	}
	first, second := duplicate(), duplicate()
	if first == second || first == id || second == id || first == "" || second == "" {
		t.Fatal("two Duplicate actions did not select separate new identities")
	}
	if err := u.deleteSelectedEntryAction(); err != nil {
		t.Fatal(err)
	}
	reopened := &session.Manager{}
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	model, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]string{}
	for _, entry := range model.Entries {
		live[entry.ID] = entry.Title
	}
	if len(live) != 2 || live[id] != "Fixture original" || live[first] != "Fixture original (Copy)" {
		t.Fatal("reopening did not preserve the original and first copy")
	}
	if len(model.RecycleBin) != 1 || model.RecycleBin[0].ID != second {
		t.Fatal("delete did not move only the selected second copy to the Recycle Bin")
	}
}
