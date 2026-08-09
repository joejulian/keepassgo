package appui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func newTwoEntryEditorUI() *ui {
	u := newUIWithModel("desktop", vault.Model{
		Entries: []vault.Entry{
			{ID: "A", Title: "Alpha", Username: "alpha-user"},
			{ID: "B", Title: "Bravo", Username: "bravo-user"},
		},
	})
	u.filter()
	return u
}

func indexOfVisibleID(u *ui, id string) int {
	for i, e := range u.visible {
		if e.ID == id {
			return i
		}
	}
	return -1
}

// Clicking a different entry's row while mid-edit used to call
// loadSelectedEntryIntoEditor unconditionally, silently overwriting every
// editor field -- including unsaved typed changes -- with no warning.
func TestEntryRowAsksBeforeDiscardingUnsavedEditsOnSwitch(t *testing.T) {
	t.Parallel()

	u := newTwoEntryEditorUI()
	u.state.SelectedEntryID = "A"
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Alpha EDITED")

	idxB := indexOfVisibleID(u, "B")
	if idxB < 0 {
		t.Fatalf("entry B not found in u.visible: %+v", u.visible)
	}

	gtx := layout.Context{Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(1200, 800)}}
	u.entryClicks[idxB].Click()
	u.entryRow(gtx, &u.entryClicks[idxB], idxB, u.visible[idxB])

	if u.state.SelectedEntryID != "A" {
		t.Errorf("SelectedEntryID = %q, want A (switch must wait for confirmation)", u.state.SelectedEntryID)
	}
	if got := u.entryTitle.Text(); got != "Alpha EDITED" {
		t.Errorf("entryTitle.Text() = %q, want unsaved edit preserved (Alpha EDITED)", got)
	}
	if u.pendingSwitchEntryIndex != idxB {
		t.Fatalf("pendingSwitchEntryIndex = %d, want %d (pending confirmation for B)", u.pendingSwitchEntryIndex, idxB)
	}

	// Confirming discards the edit and completes the switch.
	u.confirmSwitchEntry.Click()
	u.handleEntryEditorClicks(gtx)

	if u.state.SelectedEntryID != "B" {
		t.Errorf("after confirm: SelectedEntryID = %q, want B", u.state.SelectedEntryID)
	}
	if got := u.entryTitle.Text(); got != "Bravo" {
		t.Errorf("after confirm: entryTitle.Text() = %q, want Bravo", got)
	}
	if !u.editingEntry {
		t.Errorf("after confirm: editingEntry = false, want true (still editing, now B)")
	}
	if u.pendingSwitchEntryIndex != -1 {
		t.Errorf("after confirm: pendingSwitchEntryIndex = %d, want -1", u.pendingSwitchEntryIndex)
	}
}

// "Keep Editing" must cancel the pending switch and leave the in-progress
// edit completely untouched.
func TestEntryRowKeepEditingCancelsPendingSwitch(t *testing.T) {
	t.Parallel()

	u := newTwoEntryEditorUI()
	u.state.SelectedEntryID = "A"
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Alpha EDITED")

	idxB := indexOfVisibleID(u, "B")
	gtx := layout.Context{Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(1200, 800)}}
	u.entryClicks[idxB].Click()
	u.entryRow(gtx, &u.entryClicks[idxB], idxB, u.visible[idxB])

	if u.pendingSwitchEntryIndex != idxB {
		t.Fatalf("pendingSwitchEntryIndex = %d, want %d", u.pendingSwitchEntryIndex, idxB)
	}

	u.cancelSwitchEntry.Click()
	u.handleEntryEditorClicks(gtx)

	if u.pendingSwitchEntryIndex != -1 {
		t.Errorf("pendingSwitchEntryIndex = %d, want -1 after Keep Editing", u.pendingSwitchEntryIndex)
	}
	if u.state.SelectedEntryID != "A" {
		t.Errorf("SelectedEntryID = %q, want A (unchanged)", u.state.SelectedEntryID)
	}
	if got := u.entryTitle.Text(); got != "Alpha EDITED" {
		t.Errorf("entryTitle.Text() = %q, want Alpha EDITED (unchanged)", got)
	}
}

// With no unsaved changes, switching entries while editing must stay
// immediate -- the confirmation banner would be pure friction here.
func TestEntryRowSwitchesImmediatelyWithNoUnsavedChanges(t *testing.T) {
	t.Parallel()

	u := newTwoEntryEditorUI()
	u.state.SelectedEntryID = "A"
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	// No edits made -- editor still matches the loaded snapshot.

	idxB := indexOfVisibleID(u, "B")
	gtx := layout.Context{Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(1200, 800)}}
	u.entryClicks[idxB].Click()
	u.entryRow(gtx, &u.entryClicks[idxB], idxB, u.visible[idxB])

	if u.state.SelectedEntryID != "B" {
		t.Errorf("SelectedEntryID = %q, want B (immediate switch, nothing to lose)", u.state.SelectedEntryID)
	}
	if got := u.entryTitle.Text(); got != "Bravo" {
		t.Errorf("entryTitle.Text() = %q, want Bravo", got)
	}
	if u.pendingSwitchEntryIndex != -1 {
		t.Errorf("pendingSwitchEntryIndex = %d, want -1 (no confirmation needed)", u.pendingSwitchEntryIndex)
	}
}

func TestHasUnsavedEntryChangesFalseWhenNotEditing(t *testing.T) {
	t.Parallel()

	u := newTwoEntryEditorUI()
	u.state.SelectedEntryID = "A"
	u.loadSelectedEntryIntoEditor()
	u.entryTitle.SetText("Alpha EDITED")

	if u.hasUnsavedEntryChanges() {
		t.Error("hasUnsavedEntryChanges() = true while editingEntry is false, want false")
	}
}
