package appui

import (
	"image"
	"path/filepath"
	"testing"

	"gioui.org/io/input"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"github.com/google/go-cmp/cmp"
)

func TestPhoneEditorAddsRenamesAndRemovesCustomFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "bellagio-dress-rehearsal"}
	writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean",
		Fields: map[string]string{"Entrance": "Service elevator", "Old route": "West stairwell", "Vault": "Bellagio"},
	}}}, key)
	manager := new(session.Manager)
	if err := manager.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio) = %v, want a loaded vault", err)
	}
	u := newUIWithState("phone", manager, statePaths{})
	id := u.visible[0].ID
	u.state.SelectedEntryID = id
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(390, 844))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}
	frame()
	u.editEntry.Click()
	frame()
	if !u.editingEntry || len(u.customFieldKeys) != 3 {
		t.Fatalf("Edit(Danny) = editing %t with %d rows, want editing with three rows", u.editingEntry, len(u.customFieldKeys))
	}
	u.customFieldKeys[0].SetText("Entry point")
	u.removeCustomFields[1].Click()
	frame()
	u.addCustomField.Click()
	frame()
	if len(u.customFieldKeys) != 3 || u.customFieldKeys[2].Text() != "" {
		t.Fatalf("Remove then add field(Danny) = %d rows, want two retained and one new empty row", len(u.customFieldKeys))
	}
	u.customFieldKeys[2].SetText("Meet at")
	u.customFieldValues[2].SetText("Bellagio loading dock\nNorth gate")
	u.saveEntry.Click()
	frame()
	if u.editingEntry || u.state.ErrorMessage != "" {
		t.Fatalf("Save(Danny) = editing %t, error %q, want closed editor with no error", u.editingEntry, u.state.ErrorMessage)
	}
	reopened := new(session.Manager)
	if err := reopened.Open(path, key); err != nil {
		t.Fatalf("Open(saved Bellagio) = %v, want success", err)
	}
	model, err := reopened.Current()
	if err != nil {
		t.Fatalf("Current(saved Bellagio) = %v, want success", err)
	}
	entry, err := model.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(Danny) = %v, want Danny's saved entry", err)
	}
	want := map[string]string{
		"Entry point": "Service elevator",
		"Meet at":     "Bellagio loading dock\nNorth gate",
		"Vault":       "Bellagio",
	}
	if diff := cmp.Diff(want, entry.Fields); diff != "" {
		t.Errorf("Fields(reopened Danny) mismatch (-want +got):\n%s", diff)
	}
}
