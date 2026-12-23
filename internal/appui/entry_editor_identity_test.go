package appui

import (
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestDesktopEntryEditorCopyAndCut(t *testing.T) {
	for _, name := range []key.Name{"C", "X"} {
		t.Run(string(name), func(t *testing.T) {
			f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
				ID: "danny", Title: "Danny Ocean", Notes: "Bellagio route",
			}}}, appstate.SectionEntries)
			f.ui.editingEntry = true
			f.frame()
			ed := &f.ui.entryNotes
			ed.SetCaret(0, 8)
			f.gtx.Execute(key.FocusCmd{Tag: ed})
			f.frame()
			f.router.Queue(key.Event{Name: name, Modifiers: key.ModShortcut, State: key.Press})
			f.frame()
			if _, got, ok := f.router.WriteClipboard(); !ok || string(got) != "Bellagio" {
				t.Errorf("desktop shortcut %s wrote %q, want Bellagio", name, got)
			}
			want := "Bellagio route"
			if name == "X" {
				want = " route"
			}
			if got := ed.Text(); got != want {
				t.Errorf("desktop shortcut %s left %q, want %q", name, got, want)
			}
			if name == "X" {
				f.router.Queue(key.Event{Name: "Z", Modifiers: key.ModShortcut, State: key.Press})
				f.frame()
				if got := ed.Text(); got != "Bellagio route" {
					t.Errorf("desktop Undo after Cut restored %q, want Bellagio route", got)
				}
			}
		})
	}
}

func TestEntryEditorNewDraftRotatesFocusIdentity(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean",
	}}}, appstate.SectionEntries)
	u := f.ui
	u.nativeEntrySelection = true
	u.editingEntry = true
	old := &u.entryTitle
	f.frame()
	f.gtx.Execute(key.FocusCmd{Tag: old})
	f.frame()
	generation := f.router.EditorFocusGeneration()
	if generation == 0 || !f.gtx.Focused(old) {
		t.Fatal("expected original title editor to have a focus generation")
	}
	u.addEntry.Click()
	f.frame()
	current := &u.entryTitle
	if current == old || old.Text() != "" || current.Text() != "" {
		t.Fatal("new draft must retire the previous editor and start with a fresh empty title")
	}
	if !f.gtx.Focused(current) || f.router.EditorFocusGeneration() == generation {
		t.Fatal("new draft title must receive a fresh focus generation")
	}
	if f.router.QueueSensitiveSelectAll(generation) {
		t.Error("old input connection selected the new draft")
	}
	f.router.Queue(key.EditEvent{Text: "Rusty"}, key.SelectionEvent{Start: 5, End: 5})
	f.frame()
	if got := current.Text(); got != "Rusty" {
		t.Errorf("current draft after valid IME input = %q, want Rusty", got)
	}
}

func TestEditPasswordRevealControlBelongsToDraft(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Example entry", Password: "synthetic sample",
	}}}, appstate.SectionEntries)
	u := f.ui
	u.editingEntry = true
	f.frame()
	old := &u.toggleEntryEditPassword
	old.Click()
	f.frame()
	if !u.showEntryEditPassword || u.entryPassword.Mask != 0 {
		t.Fatal("reveal control did not reveal the current draft")
	}

	u.applyEntryTransition(entryTransition{kind: entryTransitionNew})
	f.frame()
	if current := &u.toggleEntryEditPassword; current == old {
		t.Fatal("new draft reused the previous draft's reveal control")
	}
	if u.showEntryEditPassword || u.entryPassword.Mask == 0 {
		t.Fatal("new draft did not start masked")
	}
	u.toggleEntryEditPassword.Click()
	f.frame()
	if !u.showEntryEditPassword || u.entryPassword.Mask != 0 {
		t.Fatal("new draft reveal control did not respond")
	}
}

func TestSuccessfulSaveRetiresEditPasswordReveal(t *testing.T) {
	item := vault.Entry{
		ID: "danny", Title: "Example entry", Password: "synthetic sample",
	}
	t.Run("entry", func(t *testing.T) {
		f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{item}}, appstate.SectionEntries)
		assertSaveRetiresEditPasswordReveal(t, f, f.ui.saveEntryAction)
	})
	t.Run("template", func(t *testing.T) {
		item.Path = []string{"Templates"}
		f := newEntryCopyFrame(t, vault.Model{Templates: []vault.Entry{item}}, appstate.SectionTemplates)
		assertSaveRetiresEditPasswordReveal(t, f, f.ui.saveTemplateAction)
	})
}

func assertSaveRetiresEditPasswordReveal(t *testing.T, f *entryCopyFrame, save func() error) {
	t.Helper()
	u := f.ui
	u.editingEntry = true
	f.frame()
	oldEditor := &u.entryPassword
	oldReveal := &u.toggleEntryEditPassword
	oldReveal.Click()
	f.frame()
	if oldEditor.Mask != 0 {
		t.Fatal("fixture did not reveal the draft password")
	}
	u.entryTitle.SetText("Updated example")
	if err := save(); err != nil {
		t.Fatalf("save() = %v, want success", err)
	}
	f.frame()
	if u.editingEntry || u.showEntryEditPassword || u.entryPassword.Mask == 0 {
		t.Error("save did not close and remask the edit form")
	}
	if &u.entryPassword == oldEditor || &u.toggleEntryEditPassword == oldReveal || oldEditor.Text() != "" {
		t.Error("save did not retire the draft password editor and reveal control")
	}
	if got := u.entryTitle.Text(); got != "Updated example" {
		t.Errorf("title after save = %q, want Updated example", got)
	}
}

func TestEntryEditorLockRetiresQueuedIMEAndUndo(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{}, appstate.SectionEntries)
	u, m, _ := newMobileSessionTestUI(t)
	f.ui = u
	u.nativeEntrySelection = true
	u.invalidate = func() {}
	u.beginMobileSession()
	model, err := m.Current()
	if err != nil {
		t.Fatal(err)
	}
	u.state.SelectedEntryID = model.Entries[0].ID
	u.filter()
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	old := &u.entryTitle
	old.SetText("Bellagio rehearsal")
	f.frame()
	f.gtx.Execute(key.FocusCmd{Tag: old})
	f.frame()
	deadline := u.mobileSession.lastActivity.Add(mobileInactivityTimeout)
	u.now = func() time.Time { return deadline }
	f.router.Queue(key.EditEvent{Range: key.Range{Start: 0, End: 8}, Text: "Mandalay"})
	f.frame()
	if !m.IsLocked() || &u.entryTitle == old || old.Text() != "" || u.entryTitle.Text() != "" {
		t.Fatal("expiry must lock, retire the old editor and leave both titles empty despite queued IME input")
	}
	if err := m.QuickUnlock(); err != nil {
		t.Fatal(err)
	}
	if err := u.finishOpeningVault(); err != nil {
		t.Fatal(err)
	}
	u.applyEntryTransition(entryTransition{kind: entryTransitionNew})
	f.frame()
	for i := 0; i < 5; i++ {
		f.router.Queue(key.Event{Name: "Z", Modifiers: key.ModShortcut, State: key.Press})
		f.frame()
		if got := u.entryTitle.Text(); got != "" {
			t.Fatalf("new draft title after undo %d = %q, want empty", i+1, got)
		}
	}
}

func TestEntrySelectionCopyRevokedByTouchFocusInEitherOrder(t *testing.T) {
	for _, order := range []string{"copy-first", "touch-first"} {
		t.Run(order, func(t *testing.T) {
			f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
				ID: "danny", Title: "Danny Ocean", Password: "Bellagio route", Notes: "Mirage plan",
			}}}, appstate.SectionEntries)
			u := f.ui
			u.nativeEntrySelection = true
			u.editingEntry = true
			u.showEntryEditPassword = true
			f.frame()
			f.gtx.Execute(key.FocusCmd{Tag: &u.entryNotes})
			f.frame()
			if !f.gtx.Focused(&u.entryNotes) {
				t.Fatal("fixture notes editor did not receive focus")
			}
			state := f.router.EditorState()
			pos := state.Selection.Transform.Transform(state.Selection.Pos.Add(f32.Pt(3, -state.Selection.Ascent/2)))
			menu := f.openSelectionMenu(t, &u.entryPassword, 0, 8)
			queueCopy := func() bool {
				return f.router.QueueContextToolbarAction(menu.Generation, key.ContextActionCopy)
			}
			if order == "copy-first" && !queueCopy() {
				t.Fatal("fixture could not queue Copy before moving focus")
			}
			at := time.Duration(f.gtx.Now.UnixNano())
			f.router.Queue(
				pointer.Event{Kind: pointer.Press, Source: pointer.Touch, PointerID: 2, Time: at, Position: pos},
				pointer.Event{Kind: pointer.Release, Source: pointer.Touch, PointerID: 2, Time: at + 50*time.Millisecond, Position: pos},
			)
			if order == "touch-first" && !queueCopy() {
				t.Fatal("fixture could not queue Copy after the touch and before processing focus")
			}
			f.frame()
			if !f.gtx.Focused(&u.entryNotes) {
				t.Fatal("touch did not focus the notes editor")
			}
			if got := f.writer.content; got != "" {
				t.Errorf("touch moved focus to notes but wrote %q to clipboard, want no write", got)
			}
		})
	}
}
