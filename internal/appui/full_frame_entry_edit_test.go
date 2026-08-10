package appui

import (
	"image"
	"testing"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/vault"
)

// TestFullFrameEditSaveThenClickDifferentEntryRow drives the REAL top-level
// u.layout(gtx) through a real input.Router across multiple frames -- not
// direct method calls -- using widget.Clickable.Click() (a pointer-click
// equivalent, immune to focus/key-filter timing) to isolate whether the
// mouse-driven edit -> save -> click a different entry flow works when
// routed exactly as the running app would route it.
func TestFullFrameEditSaveThenClickDifferentEntryRow(t *testing.T) {
	var r input.Router
	u := newUIWithModel("desktop", vault.Model{
		Entries: []vault.Entry{
			{ID: "A", Title: "Alpha"},
			{ID: "B", Title: "Bravo"},
		},
	})
	u.invalidate = func() {}

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(1200, 800)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      r.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		r.Frame(gtx.Ops)
	}

	frame()

	u.state.SelectedEntryID = "A"
	u.editingEntry = true
	u.loadSelectedEntryIntoEditor()
	frame()

	u.entryTitle.SetText("Alpha SAVED")
	frame()

	u.saveEntry.Click()
	frame()
	t.Logf("after save click: editingEntry=%v SelectedEntryID=%q err=%q", u.editingEntry, u.state.SelectedEntryID, u.state.ErrorMessage)
	if u.editingEntry {
		t.Fatalf("editingEntry = true after clicking Save (pointer-equivalent) through the real layout pipeline, want false (err=%q)", u.state.ErrorMessage)
	}

	idxB := -1
	for i, e := range u.visible {
		if e.ID == "B" {
			idxB = i
		}
	}
	if idxB == -1 {
		t.Fatalf("entry B not found in u.visible: %+v", u.visible)
	}

	u.entryClicks[idxB].Click()
	frame()
	t.Logf("after clicking B row: SelectedEntryID=%q entryTitle=%q", u.state.SelectedEntryID, u.entryTitle.Text())
	if u.state.SelectedEntryID != "B" {
		t.Fatalf("SelectedEntryID = %q after clicking B's row through the real layout pipeline, want B", u.state.SelectedEntryID)
	}
	if got := u.entryTitle.Text(); got != "Bravo" {
		t.Fatalf("entryTitle.Text() = %q after clicking B's row, want Bravo", got)
	}

	u.editEntry.Click()
	frame()
	t.Logf("after clicking Edit on B: editingEntry=%v entryID=%q", u.editingEntry, u.entryID.Text())
	if !u.editingEntry {
		t.Fatalf("editingEntry = false after clicking Edit on B through the real layout pipeline, want true")
	}
	if u.entryID.Text() != "B" {
		t.Fatalf("entryID.Text() = %q after clicking Edit on B, want B", u.entryID.Text())
	}

	u.entryTitle.SetText("Bravo EDITED")
	frame()
	u.saveEntry.Click()
	frame()
	t.Logf("after saving B: editingEntry=%v err=%q", u.editingEntry, u.state.ErrorMessage)
	if u.editingEntry {
		t.Fatalf("editingEntry = true after saving B through the real layout pipeline, want false (err=%q)", u.state.ErrorMessage)
	}

	model, err := u.state.Session.Current()
	if err != nil {
		t.Fatalf("Session.Current() error = %v", err)
	}
	var gotA, gotB string
	for _, e := range model.Entries {
		if e.ID == "A" {
			gotA = e.Title
		}
		if e.ID == "B" {
			gotB = e.Title
		}
	}
	t.Logf("final vault state: A.Title=%q B.Title=%q", gotA, gotB)
	if gotA != "Alpha SAVED" {
		t.Errorf("A.Title = %q, want Alpha SAVED", gotA)
	}
	if gotB != "Bravo EDITED" {
		t.Errorf("B.Title = %q, want Bravo EDITED", gotB)
	}
}

// TestFullFrameFirstEntryCanBeDeselectedAndAddEntryStaysBlank reproduces the
// bug as it actually occurred in the running app: the FIRST entry ever
// created via "Add Entry" reaches UpsertEntry with an empty ID (nothing
// ever assigns one before that first save). Storing it with ID == ""
// collided with the empty-string "nothing selected" sentinel, so
// deselecting it snapped the selection back to it, and clicking "Add
// Entry" again reloaded its data instead of showing a blank form.
func TestFullFrameFirstEntryCanBeDeselectedAndAddEntryStaysBlank(t *testing.T) {
	var r input.Router
	u := newUIWithModel("desktop", vault.Model{})
	u.invalidate = func() {}

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(1200, 800)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      r.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		r.Frame(gtx.Ops)
	}

	frame()

	// Create the very first entry, exactly like a fresh vault in the real app.
	u.addEntry.Click()
	frame()
	u.entryTitle.SetText("Alpha")
	frame()
	u.saveEntry.Click()
	frame()

	firstID := u.state.SelectedEntryID
	if firstID == "" {
		t.Fatal("SelectedEntryID is empty after saving the first-ever entry, want a real generated ID")
	}

	idxAlpha := -1
	for i, e := range u.visible {
		if e.ID == firstID {
			idxAlpha = i
		}
	}
	if idxAlpha == -1 {
		t.Fatalf("Alpha not found in u.visible: %+v", u.visible)
	}

	// Re-clicking the selected row deselects it -- must land on no selection,
	// not snap back to Alpha.
	u.entryClicks[idxAlpha].Click()
	frame()
	if u.state.SelectedEntryID != "" {
		t.Fatalf("SelectedEntryID = %q after deselecting Alpha, want empty (no selection)", u.state.SelectedEntryID)
	}

	// "Add Entry" from a no-selection state must show a blank form, not
	// silently reload Alpha's data.
	u.addEntry.Click()
	frame()
	if u.state.SelectedEntryID != "" {
		t.Fatalf("SelectedEntryID = %q after Add Entry, want empty", u.state.SelectedEntryID)
	}
	if !u.editingEntry {
		t.Fatal("editingEntry = false after Add Entry, want true")
	}
	if got := u.entryTitle.Text(); got != "" {
		t.Fatalf("entryTitle.Text() = %q after Add Entry, want empty (blank new-entry form, not Alpha's leftover title)", got)
	}
}
