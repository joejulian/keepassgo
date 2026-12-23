package appui

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/api"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestEntryEditorsKeepIMEPrivacyAcrossRevealAndReset(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	u.nativeEntrySelection = true
	u.updateEntrySelectionOptions()
	u.appendCustomFieldRow("Vault route", "Bellagio")
	customView := u.detailCustomFieldEditor("Vault route")
	for _, editor := range []*widget.Editor{
		&u.entryPassword, &u.entryNotes, &u.entryTitle,
		&u.detailPasswordSelection, &u.detailNotes, &u.detailTitle,
		u.customFieldKeys[len(u.customFieldKeys)-1], u.customFieldValues[len(u.customFieldValues)-1], customView,
	} {
		if !editor.Sensitive {
			t.Error("entry editor Sensitive = false, want true")
		}
	}
	u.showEntryEditPassword = true
	u.updateEntrySelectionOptions()
	if ed := &u.entryPassword; !ed.Sensitive || ed.Mask != 0 || ed.InputHint != key.HintAny || ed.ReadOnly {
		t.Errorf("revealed draft password: Sensitive=%v Mask=%q InputHint=%v ReadOnly=%v, want true, zero, HintAny, false", ed.Sensitive, ed.Mask, ed.InputHint, ed.ReadOnly)
	}
	u.toggleDetailPasswordReveal()
	u.toggleDetailPasswordReveal()
	oldDraft := &u.entryPassword
	oldDraft.SetText("Bellagio rehearsal")
	u.requestFocus(oldDraft)
	u.loadSelectedEntryIntoEditor()
	if &u.entryPassword == oldDraft || oldDraft.Text() != "" || u.pendingFocusEditor == oldDraft {
		t.Error("reload retained the retired draft password editor or its pending focus")
	}
	if ed := &u.entryPassword; !ed.Sensitive || ed.Mask == 0 || ed.InputHint != key.HintPassword {
		t.Errorf("hidden draft password: Sensitive=%v Mask=%q InputHint=%v, want true, nonzero, HintPassword", ed.Sensitive, ed.Mask, ed.InputHint)
	}
	for _, editor := range []*widget.Editor{&u.detailPasswordSelection, &u.detailNotes, u.detailCustomFieldEditor("Vault route")} {
		if !editor.Sensitive || !editor.ReadOnly {
			t.Errorf("reset view editor: Sensitive=%v ReadOnly=%v, want both true", editor.Sensitive, editor.ReadOnly)
		}
	}
	if old := customView; old.Text() != "" || old == u.detailCustomFields["Vault route"] {
		t.Error("reload did not retire the original custom view editor")
	}
}

func TestDesktopTripleClickSelectsEntireEntryFields(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, defaultStatePaths(t.TempDir()))
	u.nativeEntrySelection = false
	u.rotateEntryEditors()
	if !u.entryNotes.SelectAllOnTripleClick || !u.detailNotes.SelectAllOnTripleClick {
		t.Fatal("desktop Notes must select the whole field on triple-click in both views")
	}
	if u.detailNotes.ContextSelection || u.entryNotes.OrderedIME {
		t.Fatal("whole-field selection must not enable the Android clipboard or IME paths on desktop")
	}
}

func TestEntrySelectionCopyUsesVisibleFieldAndCurrentEntry(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean", Notes: "Bellagio\nVault route"},
		{ID: "rusty", Title: "Rusty Ryan", Notes: "Bellagio\nVault route"},
	}})
	u.state.SelectedEntryID = "danny"
	u.detailNotes.ContextSelection = true
	u.detailNotes.SetText("Bellagio\nVault route")
	u.detailNotes.SetCaret(5, 14)
	req := u.captureEntrySelectionCopy(&u.detailNotes)
	if got := u.entrySelectionText(req); got != "gio\nVault" {
		t.Errorf("entrySelectionText(Danny's notes) = %q, want %q", got, "gio\nVault")
	}
	u.state.SelectedEntryID = "rusty"
	if got := u.entrySelectionText(req); got != "" {
		t.Error("entrySelectionText(previous entry) returned a stale selection")
	}
	u.state.SelectedEntryID = "danny"
	if err := u.lockAction(); err != nil {
		t.Fatalf("Lock(Bellagio) = %v, want success", err)
	}
	if got := u.entrySelectionText(req); got != "" {
		t.Error("entrySelectionText(locked vault) returned a selection")
	}
}

func TestEntrySelectionCopySessionAuthority(t *testing.T) {
	model := vault.Model{Groups: [][]string{{"Bellagio"}}}
	u := newUIWithModel("phone", model)
	u.editingEntry = true
	u.entryNotes.ContextSelection = true
	u.entryNotes.SetText("Bellagio vault route")
	u.entryNotes.SetCaret(0, 8)
	req := u.captureEntrySelectionCopy(&u.entryNotes)
	if got := u.entrySelectionText(req); got != "Bellagio" {
		t.Fatalf("entrySelectionText(open draft) = %q, want Bellagio", got)
	}
	original := u.state.Session
	for _, test := range []struct {
		name string
		sess appstate.CurrentSession
		host *api.Host
	}{
		{name: "unopened", sess: &session.Manager{}},
		{name: "missing"},
		{name: "typed nil", sess: (*session.Manager)(nil)},
		{name: "different open session", sess: &uiSession{model: model}},
		{name: "API hosted", sess: original, host: &api.Host{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			u.state.Session, u.apiHost = test.sess, test.host
			if got := u.entrySelectionText(req); got != "" {
				t.Errorf("entrySelectionText(%s) = %q, want no copy", test.name, got)
			}
		})
	}
}

func TestEntrySelectionCopyDeniesRemaskedDraftPassword(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}}})
	u.clearPendingFocus = false
	u.editingEntry = true
	u.showEntryEditPassword = true
	u.updateEntryPasswordPresentation()
	u.entryPassword.ContextSelection = true
	u.entryPassword.SetText("Bellagio rehearsal")
	u.entryPassword.SetCaret(0, 8)
	req := u.captureEntrySelectionCopy(&u.entryPassword)
	if got := u.entrySelectionText(req); got != "Bellagio" {
		t.Errorf("entrySelectionText(revealed draft) = %q, want %q", got, "Bellagio")
	}
	u.showEntryEditPassword = false
	if got := u.entrySelectionText(req); got != "" {
		t.Error("entrySelectionText(remasked draft) returned a selection")
	}
}

type entryCopyFrame struct {
	router input.Router
	gtx    layout.Context
	ui     *ui
	writer memoryClipboardWriter
}

func newEntryCopyFrame(t *testing.T, model vault.Model, section appstate.Section) *entryCopyFrame {
	t.Helper()
	f := &entryCopyFrame{
		ui: newUIWithState("desktop", &uiSession{model: model}, defaultStatePaths(t.TempDir())),
		gtx: layout.Context{
			Now:         time.Unix(1, 0),
			Ops:         new(op.Ops),
			Constraints: layout.Exact(image.Pt(1200, 1600)),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		},
	}
	f.gtx.Source = f.router.Source()
	f.ui.invalidate = func() {}
	f.ui.clipboardWriter = &f.writer
	f.ui.state.ShowSection(section)
	f.ui.state.SelectedEntryID = "danny"
	f.ui.filter()
	f.ui.loadSelectedEntryIntoEditor()
	return f
}

func (f *entryCopyFrame) frame() {
	f.gtx.Reset()
	f.ui.layout(f.gtx)
	f.router.Frame(f.gtx.Ops)
}

func (f *entryCopyFrame) queueCopy(t *testing.T, editor *widget.Editor, start, end int) {
	t.Helper()
	menu := f.openSelectionMenu(t, editor, start, end)
	if !f.router.QueueContextToolbarAction(menu.Generation, key.ContextActionCopy) {
		t.Fatalf("QueueContextToolbarAction(Copy, range %d:%d) rejected for menu %+v", start, end, menu)
	}
}

func (f *entryCopyFrame) openSelectionMenu(t *testing.T, editor *widget.Editor, start, end int) input.ContextMenuState {
	t.Helper()
	f.ui.nativeEntrySelection = true
	editor.ContextSelection = true
	// Use a collapsed caret only to locate the word in window coordinates.
	// The touch hold creates the selection and makes the toolbar visible.
	at := (start + end) / 2
	editor.SetCaret(at, at)
	f.gtx.Execute(key.FocusCmd{Tag: editor})
	f.frame()
	state := f.router.EditorState()
	if !f.gtx.Focused(editor) || !state.NoSurroundingText || state.Selection.Start != at || state.Selection.End != at {
		t.Fatalf("EditorState() before touch hold = focused %t, private %t, range %+v; want focused private caret at %d",
			f.gtx.Focused(editor), state.NoSurroundingText, state.Selection.Range, at)
	}
	pos := state.Selection.Transform.Transform(state.Selection.Pos.Sub(f32.Pt(0, state.Selection.Ascent/2)))
	f.router.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Touch, PointerID: 1, Position: pos, Time: time.Duration(f.gtx.Now.UnixNano())})
	f.frame()
	const hold = 600 * time.Millisecond
	f.gtx.Now = f.gtx.Now.Add(hold)
	f.frame()
	f.router.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Touch, PointerID: 1, Position: pos, Time: time.Duration(f.gtx.Now.UnixNano())})
	f.frame()
	a, b := editor.Selection()
	if min(a, b) != start || max(a, b) != end {
		t.Fatalf("touch hold at rune %d selected range %d:%d, want %d:%d", at, a, b, start, end)
	}
	menu := f.router.ContextMenu()
	if !menu.Show || menu.Actions&key.ContextActionCopy == 0 {
		t.Fatalf("ContextMenu() for range %d:%d = %+v, want visible toolbar with Copy", start, end, menu)
	}
	return menu
}

func TestEntrySelectionCopyAfterRowSwitch(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean", Notes: "Bellagio route"},
		{ID: "rusty", Title: "Rusty Ryan", Notes: "Bellagio route"},
	}}, appstate.SectionEntries)
	f.frame()
	f.queueCopy(t, &f.ui.detailNotes, 0, 8)
	for i, item := range f.ui.visible {
		if item.ID == "rusty" {
			f.ui.entryClicks[i].Click()
		}
	}
	f.frame()
	if got := f.ui.state.SelectedEntryID; got != "rusty" {
		t.Fatalf("layout(Copy and Rusty's row) selected %q, want rusty", got)
	}
	if got := f.writer.content; got != "" {
		t.Errorf("layout(Copy and Rusty's row) clipboard = %q, want no copy", got)
	}
}

func TestEntrySelectionCopyAfterCustomRemask(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean", Fields: map[string]string{"Route": "Bellagio route"},
	}}}, appstate.SectionEntries)
	f.ui.toggleExtraStringReveal("Route")
	f.frame()
	f.queueCopy(t, f.ui.detailCustomFields["Route"], 0, 8)
	f.frame()
	if got := f.writer.content; got != "Bellagio" {
		t.Fatalf("layout(Copy revealed Route) clipboard = %q, want Bellagio", got)
	}
	f.writer.content = ""
	f.queueCopy(t, f.ui.detailCustomFields["Route"], 0, 8)
	f.ui.toggleCustomFields[0].Click()
	f.frame()
	if f.ui.revealedCustomFields["Route"] {
		t.Fatal("layout(Copy and Route toggle) left Route revealed, want masked")
	}
	if got := f.writer.content; got != "" {
		t.Errorf("layout(Copy and Route toggle) clipboard = %q, want no copy", got)
	}
}

func TestEntrySelectionCopyGioFeedback(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean", Notes: "Bellagio route",
	}}}, appstate.SectionEntries)
	f.ui.clipboardWriter = platform.NewClipboardWriter("android", nil)
	f.frame()
	f.queueCopy(t, &f.ui.detailNotes, 0, 8)
	f.frame()

	if got := f.ui.state.StatusMessage; got != "Clipboard copy request submitted" {
		t.Errorf("layout(Copy Bellagio selection) status = %q, want Clipboard copy request submitted", got)
	}
	if _, _, ok := f.router.WriteClipboard(); ok {
		t.Error("WriteClipboard(Bellagio selection) before draining Android queue reports data, want no write")
	}
	platform.ProcessClipboardWrites(f.gtx, f.ui.clipboardWriter)
	f.router.Frame(f.gtx.Ops)
	if _, data, ok := f.router.WriteClipboard(); !ok || string(data) != "Bellagio" {
		t.Errorf("WriteClipboard(Bellagio selection) after drain = %q, wrote %t; want Bellagio, true", data, ok)
	}
}

func TestEntrySelectionCopyAfterDraftEditWithSameRange(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean",
	}}}, appstate.SectionEntries)
	f.ui.editingEntry = true
	f.frame()
	editor := &f.ui.entryTitle
	// Exercise the app's revision check with keyboard Copy. Gio invalidates a
	// queued toolbar action before delivering it if an IME edit is also queued.
	editor.Sensitive = false
	editor.ContextSelection = true
	editor.SetCaret(0, 5)
	f.gtx.Execute(key.FocusCmd{Tag: editor})
	f.frame()
	copyKey := key.Event{Name: "C", Modifiers: key.ModShortcut, State: key.Press}
	f.router.Queue(copyKey)
	f.frame()
	if got := f.writer.content; got != "Danny" {
		t.Fatalf("layout(Copy without an IME edit) clipboard = %q, want Danny", got)
	}
	f.writer.content = ""
	f.router.Queue(
		copyKey,
		key.EditEvent{Range: key.Range{Start: 0, End: 5}, Text: "Rusty"},
		key.SelectionEvent{Start: 0, End: 5},
	)
	f.frame()
	if selected := editor.SelectedText(); selected != "Rusty" {
		t.Fatalf("layout(Copy then IME edit) selection = %q, want Rusty at the original range", selected)
	}
	if got := f.writer.content; got != "" {
		t.Errorf("layout(Copy then IME edit) clipboard = %q, want no copy", got)
	}
}

func TestEntrySelectionCopyAfterDraftRowRemoval(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean", Fields: map[string]string{"Alibi": "Mirage", "Route": "Bellagio"},
	}}}, appstate.SectionEntries)
	f.ui.editingEntry = true
	f.frame()
	remaining := f.ui.customFieldValues[1]
	f.queueCopy(t, f.ui.customFieldValues[0], 0, 6)
	start, end := f.ui.customFieldValues[0].Selection()
	remaining.SetCaret(start, end)
	f.ui.removeCustomFields[0].Click()
	f.frame()
	if got := len(f.ui.customFieldValues); got != 1 {
		t.Fatalf("layout(Copy and Remove Field) left %d rows, want 1", got)
	}
	if f.ui.customFieldValues[0] != remaining {
		t.Error("layout(Copy and Remove Field) changed the remaining row's editor identity, want the original Route editor")
	}
	if got := f.writer.content; got != "" {
		t.Errorf("layout(Copy and Remove Field) clipboard = %q, want no copy", got)
	}
}

func TestEntrySelectionCopyRenderedPath(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean", Path: []string{"keepass", "Bellagio", "Vault"},
	}}}, appstate.SectionEntries)
	f.ui.search.SetText("Danny")
	f.frame()
	if got := f.ui.detailPath.Text(); got != "Bellagio / Vault" {
		t.Fatalf("layout(physical KeePass path) drew %q, want Bellagio / Vault", got)
	}
	f.queueCopy(t, &f.ui.detailPath, 0, 8)
	f.frame()
	if got := f.writer.content; got != "Bellagio" {
		t.Errorf("layout(Copy displayed path) clipboard = %q, want Bellagio", got)
	}
}

func TestEntrySelectionCopyRecycleTitle(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{RecycleBin: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean",
	}}}, appstate.SectionRecycleBin)
	f.frame()
	if got := f.ui.detailTitle.Text(); got != "Danny Ocean" {
		t.Fatalf("layout(recycle entry) selectable title = %q, want Danny Ocean", got)
	}
	f.queueCopy(t, &f.ui.detailTitle, 0, 5)
	f.frame()
	if got := f.writer.content; got != "Danny" {
		t.Errorf("layout(Copy recycle title) clipboard = %q, want Danny", got)
	}
}
