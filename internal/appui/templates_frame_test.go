package appui

import (
	"errors"
	"image"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/api"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestFullFrameTemplatesWorkflow(t *testing.T) {
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			sess := &uiSession{model: vault.Model{
				Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean", Username: "Danny"}},
				Templates: []vault.Entry{{
					ID: "danny", Title: "Bellagio Blueprint", Username: "Rusty Ryan",
					Path: []string{"Templates", "Rehearsal"}, Fields: map[string]string{"Route": "Bellagio"},
				}},
			}}
			u := newUIWithState(tc.mode, sess, statePaths{})
			frame, tap, reachable, _ := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			if u.state.Section != appstate.SectionTemplates || reachable("Use Template") {
				t.Fatal("open Templates: expected list with no selection or Use Template action")
			}
			tap("Bellagio Blueprint")
			frame()
			for _, label := range []string{"Add Template", "Edit Template", "Delete Template", "Save Template"} {
				if reachable(label) {
					t.Errorf("read-only template selection: %q is reachable, want no management controls", label)
				}
			}
			_ = u.performShortcut(shortcutNewEntry)
			if u.editingEntry {
				t.Fatal("new-entry shortcut in Templates opened an editor, want read-only view")
			}
			tap("Use Template")
			if u.state.Section != appstate.SectionEntries || !u.editingEntry || u.state.SelectedEntryID != "" ||
				u.entryID.Text() != "" || u.entryPath.Text() != "" ||
				u.entryTitle.Text() != "Bellagio Blueprint" || u.entryUsername.Text() != "Rusty Ryan" ||
				len(sess.model.Entries) != 1 || sess.model.Entries[0].Title != "Danny Ocean" || u.state.Dirty {
				t.Fatal("Use Template: expected a fresh unsaved draft from the template, with the vault unchanged")
			}
			if fields, err := u.currentCustomFields(); err != nil || fields["Route"] != "Bellagio" {
				t.Errorf("Use Template: expected copied custom field, error=%v", err)
			}
			tap("Cancel")
			if len(sess.model.Entries) != 1 || len(sess.model.Templates) != 1 || u.editingEntry || u.state.Dirty {
				t.Fatal("Cancel: expected no draft and no vault changes")
			}
		})
	}
}

func TestFullFrameTemplateActionsRejectStaleOrAmbiguousSelection(t *testing.T) {
	for _, variant := range []string{"missing", "duplicate"} {
		t.Run(variant, func(t *testing.T) {
			tc := entrySwitchLayoutCases()[0]
			item := vault.Entry{ID: "danny", Title: "Bellagio Blueprint", Username: "Rusty Ryan"}
			sess := &uiSession{model: vault.Model{
				Entries:   []vault.Entry{{ID: item.ID, Title: "Danny Ocean", Username: "Danny"}},
				Templates: []vault.Entry{item},
			}}
			u := newUIWithState(tc.mode, sess, statePaths{})
			writer := new(memoryClipboardWriter)
			u.clipboardWriter = writer
			frame, tap, reachable, _ := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			tap("Bellagio Blueprint")
			frame()
			if !reachable("Use Template") {
				t.Fatal("select Bellagio Blueprint: Use Template is not reachable")
			}
			// Invalidate the current model without redrawing the stale action.
			switch variant {
			case "missing":
				sess.model.Templates = nil
			case "duplicate":
				sess.model.Templates = append(sess.model.Templates, vault.Entry{ID: item.ID, Title: "Mirage Blueprint"})
				u.search.SetText("Bellagio Blueprint") // Only one matching row; the ID is still ambiguous.
			}
			tap("Use Template")
			if u.state.Section != appstate.SectionTemplates || u.editingEntry || reachable("Use Template") {
				t.Fatal("tap stale Use Template: expected no draft and no reachable action for invalid selection")
			}
			if err := u.copySelectedFieldAction(clipboard.TargetUsername); !errors.Is(err, vault.ErrEntryNotFound) || writer.content != "" {
				t.Fatalf("copy invalid template selection: error=%v, want entry-not-found and no clipboard write", err)
			}
			if err := u.copySelectedCustomFieldAction("Route"); !errors.Is(err, vault.ErrEntryNotFound) || writer.content != "" {
				t.Fatalf("copy custom field from invalid template selection: error=%v, want entry-not-found and no clipboard write", err)
			}
		})
	}
}

func TestFullFrameTemplateClipboardUsesRenderedTemplateWithSameID(t *testing.T) {
	tc := entrySwitchLayoutCases()[0]
	sess := &uiSession{model: vault.Model{
		Entries:   []vault.Entry{{ID: "danny", Title: "Danny Ocean", Username: "Danny", Fields: map[string]string{"Route": "Mirage"}}},
		Templates: []vault.Entry{{ID: "danny", Title: "Bellagio Blueprint", Username: "Rusty Ryan", Fields: map[string]string{"Route": "Bellagio"}}},
	}}
	u := newUIWithState(tc.mode, sess, statePaths{})
	writer := new(memoryClipboardWriter)
	u.clipboardWriter = writer
	frame, tap, _, _ := templateFrame(t, u, tc)
	tap("Menu")
	tap("Templates")
	tap("Bellagio Blueprint")
	frame()
	sess.model.Templates[0].Username = "Linus Caldwell"
	tap("Copy Username")
	if writer.content != "" {
		t.Fatal("Copy Username from stale render: expected no clipboard write")
	}
	tap("Copy Username")
	if writer.content != "Linus Caldwell" {
		t.Error("Copy Username: expected the fresh template value despite normal entry with the same ID")
	}
}

func TestDesktopTemplateSelectionCopyRejectsStaleNotes(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{
		Entries:   []vault.Entry{{ID: "danny", Title: "Danny Ocean", Notes: "Mirage route"}},
		Templates: []vault.Entry{{ID: "danny", Title: "Bellagio Blueprint", Notes: "Bellagio route"}},
	}, appstate.SectionTemplates)
	f.ui.clipboardWriter = nil // Desktop uses Gio for keyboard selection copy.
	f.frame()
	editor := &f.ui.detailNotes
	f.gtx.Execute(key.FocusCmd{Tag: editor})
	f.frame()
	editor.SetCaret(0, 8)
	f.router.Queue(key.Event{Name: "C", Modifiers: key.ModShortcut, State: key.Press})
	f.frame()
	if _, got, ok := f.router.WriteClipboard(); !ok || string(got) != "Bellagio" {
		t.Fatal("Ctrl+C in template notes: expected selected template text, not the same-ID entry")
	}

	sess := f.ui.state.Session.(*uiSession)
	sess.model.Templates[0].Notes = "Rehearsal route"
	editor.SetCaret(0, 8)
	f.router.Queue(key.Event{Name: "C", Modifiers: key.ModShortcut, State: key.Press})
	f.frame()
	if _, _, direct := f.router.WriteClipboard(); direct {
		t.Fatal("Ctrl+C with stale rendered template notes: expected no clipboard write")
	}
}

func TestFullFrameHostedTemplatesWithholdsMenuAndStaleClick(t *testing.T) {
	tc := entrySwitchLayoutCases()[0]
	u, sess := newTwoTemplateUI(tc.mode)
	sess.model.Entries = []vault.Entry{{ID: "danny", Title: "Danny Ocean"}}
	frame, tap, reachable, queueTap := templateFrame(t, u, tc)
	tap("Menu")
	queueTap("Templates")
	u.apiHost = &api.Host{}
	frame()
	if u.state.Section != appstate.SectionEntries || u.templateClicks != nil {
		t.Fatalf("hosted frame after stale Templates click: section=%v, want Entries without template bindings", u.state.Section)
	}
	if reachable("Templates") || !reachable("Entries") {
		t.Fatal("hosted main menu: expected Entries without Templates")
	}
}

type templateQuerySpy struct {
	uiSession
	reads int
}

func (s *templateQuerySpy) Current() (vault.Model, error) {
	s.reads++
	return s.uiSession.Current()
}

func TestHostedTemplatesGuardsModelReads(t *testing.T) {
	sess := &templateQuerySpy{uiSession: uiSession{model: vault.Model{
		Templates: []vault.Entry{{ID: "bellagio", Title: "Bellagio Blueprint", Notes: "Vault rehearsal"}},
	}}}
	u := newUIWithState("desktop", sess, statePaths{})
	u.apiHost = &api.Host{}
	sess.reads = 0
	u.showTemplatesSection()
	u.applySectionTransition(appstate.SectionTemplates)
	if sess.reads != 0 || u.state.Section != appstate.SectionEntries {
		t.Fatalf("hosted direct Templates navigation: reads=%d, section=%v; want zero reads and Entries", sess.reads, u.state.Section)
	}

	u.state.Section = appstate.SectionTemplates // Exercise the read guards even with stale section state.
	u.state.SelectedEntryID = "bellagio"
	u.search.SetText("Vault rehearsal")
	u.filter()
	u.childGroups()
	u.selectedTemplate()
	u.templateForClick(&templateClickBindings{}, "bellagio")
	u.refreshTemplateClickBindings()
	u.applyEntryTransition(entryTransition{kind: entryTransitionDeselect})
	if sess.reads != 0 || len(u.visible) != 0 || u.templateClicks != nil {
		t.Fatalf("hosted stale Templates state: reads=%d, visible=%d, bindings=%t; want zero reads, no rows, and no bindings",
			sess.reads, len(u.visible), u.templateClicks != nil)
	}
}

func TestFullFrameTemplateRowRejectsClickAfterListChanges(t *testing.T) {
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name+"/filter", func(t *testing.T) {
			u, _ := newTwoTemplateUI(tc.mode)
			frame, tap, _, queueTap := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			queueTap("Bellagio Blueprint")
			u.search.SetText("Mirage")
			frame()
			if u.state.SelectedEntryID != "" {
				t.Fatalf("stale Bellagio row after filtering: selected %q, want no selection", u.state.SelectedEntryID)
			}
			tap("Mirage Blueprint")
			if u.state.SelectedEntryID != "mirage" {
				t.Fatalf("fresh Mirage row after filtering: selected %q, want mirage", u.state.SelectedEntryID)
			}
		})
		t.Run(tc.name+"/reorder", func(t *testing.T) {
			u, sess := newTwoTemplateUI(tc.mode)
			frame, tap, _, queueTap := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			queueTap("Bellagio Blueprint")
			sess.model.Templates[0].Title = "Vault Blueprint"
			frame()
			if u.state.SelectedEntryID != "" {
				t.Fatalf("stale Bellagio row after reordering: selected %q, want no selection", u.state.SelectedEntryID)
			}
			tap("Vault Blueprint")
			if u.state.SelectedEntryID != "bellagio" {
				t.Fatalf("fresh Vault row after reordering: selected %q, want bellagio", u.state.SelectedEntryID)
			}
		})
	}
}

func TestFullFrameUseTemplateRejectsClickAfterSelectionChanges(t *testing.T) {
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			u, _ := newTwoTemplateUI(tc.mode)
			frame, tap, _, queueTap := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			tap("Bellagio Blueprint")
			frame()
			queueTap("Use Template")
			u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "mirage"})
			frame()
			if u.state.Section != appstate.SectionTemplates || u.state.SelectedEntryID != "mirage" || u.editingEntry {
				t.Fatalf("stale Use Template for Bellagio: section=%v, selected=%q, editing=%t; want Mirage selected without a draft",
					u.state.Section, u.state.SelectedEntryID, u.editingEntry)
			}
			tap("Use Template")
			if !u.editingEntry || u.entryTitle.Text() != "Mirage Blueprint" {
				t.Fatal("fresh Use Template for Mirage: expected a Mirage draft")
			}
		})
	}
}

func TestFullFrameUseTemplateRejectsClickWithQueuedRowSwitch(t *testing.T) {
	tc := entrySwitchLayoutCases()[0]
	u, _ := newTwoTemplateUI(tc.mode)
	frame, tap, _, queueTap := templateFrame(t, u, tc)
	tap("Menu")
	tap("Templates")
	tap("Bellagio Blueprint")
	queueTap("Mirage Blueprint")
	queueTap("Use Template")
	frame()
	if u.state.Section != appstate.SectionTemplates || u.state.SelectedEntryID != "mirage" || u.editingEntry {
		t.Fatalf("queued Mirage row and Bellagio Use Template: section=%v, selected=%q, editing=%t; want Mirage selected without a draft",
			u.state.Section, u.state.SelectedEntryID, u.editingEntry)
	}
}

func TestFullFrameUseTemplateRejectsClickAcrossRevisions(t *testing.T) {
	for _, change := range []string{"selection-revisited", "model-replaced", "content-changed"} {
		t.Run(change, func(t *testing.T) {
			tc := entrySwitchLayoutCases()[0]
			u, sess := newTwoTemplateUI(tc.mode)
			frame, tap, _, queueTap := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			tap("Bellagio Blueprint")
			queueTap("Use Template")
			switch change {
			case "selection-revisited":
				u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "mirage"})
				u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "bellagio"})
			case "model-replaced":
				sess.Replace(sess.model.Clone())
			case "content-changed":
				sess.model.Templates[0].Password = "Bellagio rehearsal"
			}
			frame()
			if u.state.Section != appstate.SectionTemplates || u.state.SelectedEntryID != "bellagio" || u.editingEntry {
				t.Fatalf("stale Use Template after %s: section=%v, selected=%q, editing=%t; want Bellagio selected without a draft",
					change, u.state.Section, u.state.SelectedEntryID, u.editingEntry)
			}
			tap("Use Template")
			if !u.editingEntry || u.entryTitle.Text() != "Bellagio Blueprint" {
				t.Fatal("fresh Use Template after revision change: expected a Bellagio draft")
			}
			if change == "content-changed" && u.entryPassword.Text() != "Bellagio rehearsal" {
				t.Fatal("fresh Use Template after in-place edit: expected the newly rendered draft fields")
			}
		})
	}
}

func TestFullFrameTemplateCopyRejectsQueuedRowSwitch(t *testing.T) {
	tc := entrySwitchLayoutCases()[0]
	for _, label := range []string{"Copy Username", "Copy Password", "Copy URL"} {
		t.Run(label, func(t *testing.T) {
			u, sess := newTwoTemplateUI(tc.mode)
			sess.model.Templates[0].Username = "Danny Ocean"
			sess.model.Templates[0].Password = "Bellagio rehearsal"
			sess.model.Templates[0].URL = "https://bellagio.example.invalid"
			sess.model.Templates[1].Username = "Rusty Ryan"
			sess.model.Templates[1].Password = "Mirage rehearsal"
			sess.model.Templates[1].URL = "https://mirage.example.invalid"
			writer := new(memoryClipboardWriter)
			u.clipboardWriter = writer
			frame, tap, _, queueTap := templateFrame(t, u, tc)
			tap("Menu")
			tap("Templates")
			tap("Bellagio Blueprint")
			queueTap("Mirage Blueprint")
			queueTap(label)
			frame()
			if u.state.SelectedEntryID != "mirage" || writer.content != "" {
				t.Fatalf("queued Mirage selection and Bellagio %q: selected %q, want Mirage and no clipboard write", label, u.state.SelectedEntryID)
			}
			tap(label)
			if writer.content == "" {
				t.Fatalf("fresh Mirage %q: expected a clipboard write", label)
			}
		})
	}
}

func TestFullFrameTemplateCustomCopyRejectsRenamedAndReorderedFields(t *testing.T) {
	tc := entrySwitchLayoutCases()[0]
	tc.size.Y = 1500
	u, sess := newTwoTemplateUI(tc.mode)
	fields := map[string]string{"Access": "Bellagio", "Route": "Mirage"}
	sess.model.Templates[0].Fields = fields
	writer := new(memoryClipboardWriter)
	u.clipboardWriter = writer
	frame, tap, _, queueTap := templateFrame(t, u, tc)
	tap("Menu")
	tap("Templates")
	tap("Bellagio Blueprint")
	queueTap("Copy extra string: Route")
	delete(fields, "Route")
	fields["Blueprint"] = "Rehearsal"
	fields["Aisle"] = "Vault"
	frame()
	if writer.content != "" {
		t.Fatal("queued Route copy after rename and reorder: expected no clipboard write")
	}
	tap("Copy extra string: Blueprint")
	if writer.content != "Rehearsal" {
		t.Fatal("fresh Blueprint copy: expected the Blueprint field value")
	}
}

func TestFullFrameTemplateKeyboardCopyRejectsChangedSelection(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Templates: []vault.Entry{
		{ID: "danny", Title: "Bellagio Blueprint", Username: "Danny Ocean"},
		{ID: "rusty", Title: "Mirage Blueprint", Username: "Rusty Ryan"},
	}}, appstate.SectionTemplates)
	f.frame()
	f.router.Queue(key.Event{Name: "U", Modifiers: key.ModShortcut, State: key.Press})
	for i := range f.ui.templateClicks.rows {
		row := &f.ui.templateClicks.rows[i]
		if row.id == "rusty" {
			row.click.Click()
			break
		}
	}
	f.frame()
	if f.writer.content != "" || f.ui.state.SelectedEntryID != "rusty" {
		t.Fatalf("same-frame row update and Bellagio copy shortcut: selected %q, want Mirage and no clipboard write", f.ui.state.SelectedEntryID)
	}
	f.router.Queue(key.Event{Name: "U", Modifiers: key.ModShortcut, State: key.Press})
	f.frame()
	if f.writer.content != "Rusty Ryan" {
		t.Fatal("fresh Mirage copy shortcut: expected the Mirage username")
	}
}

func TestFullFrameTemplateCopySelectionRejectsInPlaceNotesChange(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Templates: []vault.Entry{{
		ID: "danny", Title: "Bellagio Blueprint", Notes: "Bellagio route",
	}}}, appstate.SectionTemplates)
	f.frame()
	f.ui.detailNotes.SetCaret(0, 8)
	f.frame()
	button := f.ui.templateDetailBinding().copy[templateCopyKey{notes: true}]
	if button == nil || !button.rendered {
		t.Fatal("select Bellagio notes: expected a rendered Copy Selection button")
	}
	sess := f.ui.state.Session.(*uiSession)
	sess.model.Templates[0].Notes = "Rehearsal route"
	button.Click()
	f.frame()
	if f.writer.content != "" {
		t.Fatal("queue Copy Selection before Bellagio notes change: expected no clipboard write")
	}
	f.ui.detailNotes.SetCaret(0, 9)
	f.frame()
	button = f.ui.templateDetailBinding().copy[templateCopyKey{notes: true}]
	if button == nil || !button.rendered {
		t.Fatal("select fresh notes: expected a rendered Copy Selection button")
	}
	button.Click()
	f.frame()
	if f.writer.content != "Rehearsal" {
		t.Fatal("fresh Copy Selection: expected selected Rehearsal text")
	}
}

func newTwoTemplateUI(mode string) (*ui, *uiSession) {
	sess := &uiSession{model: vault.Model{Templates: []vault.Entry{
		{ID: "bellagio", Title: "Bellagio Blueprint"},
		{ID: "mirage", Title: "Mirage Blueprint"},
	}}}
	return newUIWithState(mode, sess, statePaths{}), sess
}

func templateFrame(t *testing.T, u *ui, tc entrySwitchLayoutCase) (frame func(), tap func(string), reachable func(string) bool, queueTap func(string)) {
	t.Helper()
	u.invalidate = func() {}
	var router input.Router
	gtx := entrySwitchContext(u, tc.size)
	gtx.Source = router.Source()
	frame = func() {
		gtx.Reset()
		viewport := clip.Rect{Max: tc.size}.Push(gtx.Ops)
		semantic.DescriptionOp("Bellagio template workflow").Add(gtx.Ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(gtx.Ops)
	}
	target := func(label string) (f32.Point, bool) {
		nodes := router.AppendSemantics(nil)
		byID := make(map[input.SemanticID]input.SemanticNode, len(nodes))
		for _, node := range nodes {
			byID[node.ID] = node
		}
		for _, node := range nodes {
			if node.Desc.Label != label && node.Desc.Description != label {
				continue
			}
			for node.ID != 0 && node.Desc.Gestures&input.ClickGesture == 0 {
				node = byID[node.ParentID]
			}
			center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
			if node.ID == 0 || node.Desc.Bounds.Empty() || !center.In(image.Rectangle{Max: tc.size}) {
				continue
			}
			pos := f32.Pt(float32(center.X), float32(center.Y))
			hit, ok := router.SemanticAt(pos)
			for ok && hit != 0 {
				if hit == node.ID {
					return pos, true
				}
				hit = byID[hit].ParentID
			}
		}
		return f32.Point{}, false
	}
	queueTap = func(label string) {
		t.Helper()
		pos, ok := target(label)
		if !ok {
			t.Fatalf("%s frame: %q is not reachable", tc.name, label)
		}
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
			pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
		)
	}
	tap = func(label string) {
		t.Helper()
		queueTap(label)
		frame()
	}
	frame()
	return frame, tap, func(label string) bool {
		_, ok := target(label)
		return ok
	}, queueTap
}
