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
