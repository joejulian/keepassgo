package appui

import (
	"strings"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestBlankNewEntryStaysInEditor(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"desktop", "phone"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			u := newUIWithModel(mode, vault.Model{})
			u.beginEntryEdit()
			u.entryTitle.SetText("   ")
			u.entryPath.SetText("Root / Fixture")
			u.runAction("save entry", u.saveEntryAction)
			model, err := u.state.Session.Current()
			if err != nil || len(model.Entries) != 0 || !u.editingEntry {
				t.Fatal("empty new entry was saved or its draft was dismissed")
			}
			if !strings.Contains(u.state.ErrorMessage, "enter at least one field") {
				t.Fatalf("missing actionable error: %q", u.state.ErrorMessage)
			}

			u.entryNotes.SetText("Intentionally title-less note.")
			if err := u.saveEntryAction(); err != nil {
				t.Fatal(err)
			}
			saved, ok := u.selectedEntry()
			if !ok || saved.Title != "" || saved.Notes != "Intentionally title-less note." {
				t.Fatal("nonempty title-less draft was not saved as entered")
			}
		})
	}
}
