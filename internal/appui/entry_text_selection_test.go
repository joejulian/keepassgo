package appui

import (
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestEntrySelectionCopyUsesVisibleFieldAndCurrentEntry(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean", Notes: "Bellagio\nVault route"},
		{ID: "rusty", Title: "Rusty Ryan", Notes: "Bellagio\nVault route"},
	}})
	u.state.SelectedEntryID = "danny"
	u.detailNotes.ContextSelection = true
	u.detailNotes.SetText("Bellagio\nVault route")
	u.detailNotes.SetCaret(5, 14)
	req := entrySelectionCopy{
		editor: &u.detailNotes, start: 5, end: 14,
		entryID: "danny", section: u.state.Section,
	}
	if got := u.entrySelectionText(req); got != "gio\nVault" {
		t.Errorf("entrySelectionText(Danny's notes) = %q, want %q", got, "gio\nVault")
	}
	u.state.SelectedEntryID = "rusty"
	if got := u.entrySelectionText(req); got != "" {
		t.Error("entrySelectionText(previous entry) returned a stale selection")
	}
	u.state.SelectedEntryID = "danny"
	if err := u.state.Lock(); err != nil {
		t.Fatalf("Lock(Bellagio) = %v, want success", err)
	}
	if got := u.entrySelectionText(req); got != "" {
		t.Error("entrySelectionText(locked vault) returned a selection")
	}
}

func TestEntrySelectionCopyDeniesRemaskedDraftPassword(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	u.editingEntry = true
	u.showEntryEditPassword = true
	u.entryPassword.ContextSelection = true
	u.entryPassword.SetText("Bellagio rehearsal")
	u.entryPassword.SetCaret(0, 8)
	req := entrySelectionCopy{
		editor: &u.entryPassword, start: 0, end: 8,
		editing: true, section: u.state.Section,
	}
	if got := u.entrySelectionText(req); got != "Bellagio" {
		t.Errorf("entrySelectionText(revealed draft) = %q, want %q", got, "Bellagio")
	}
	u.showEntryEditPassword = false
	if got := u.entrySelectionText(req); got != "" {
		t.Error("entrySelectionText(remasked draft) returned a selection")
	}
}
