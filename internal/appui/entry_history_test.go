package appui

import (
	"image"
	"strings"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func bellagioHistoryModel() vault.Model {
	return vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean", Notes: "Bellagio plan",
			History: []vault.Entry{
				{ID: "danny", Title: "Danny's First Plan", Notes: "Mirage plan"},
				{ID: "danny", Title: "Danny's Original Plan", Notes: strings.Repeat("Desert Inn blueprint. ", 100)},
			}},
		{ID: "rusty", Title: "Rusty Ryan", History: []vault.Entry{
			{ID: "rusty", Title: "Rusty's Original Plan"},
		}},
	}}
}

func newBellagioHistoryUI(t *testing.T, mode string, model vault.Model, section appstate.Section) *ui {
	t.Helper()
	u := newUIWithSession(mode, &uiSession{model: model}, defaultStatePaths(t.TempDir()))
	u.invalidate = func() {}
	u.state.ShowSection(section)
	u.state.SelectedEntryID = "danny"
	u.filter()
	u.loadSelectedEntryIntoEditor()
	return u
}

func TestFullFrameHistoryRestoreIsReachable(t *testing.T) {
	for _, tc := range []struct {
		mode string
		size image.Point
	}{
		{mode: "phone", size: image.Pt(360, 720)},
		{mode: "desktop", size: image.Pt(1120, 720)},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			u := newBellagioHistoryUI(t, tc.mode, bellagioHistoryModel(), appstate.SectionEntries)
			u.historyHidden = true
			var router input.Router
			gtx := entrySwitchContext(u, tc.size)
			gtx.Source = router.Source()
			frame := func() {
				gtx.Reset()
				viewport := clip.Rect{Max: tc.size}.Push(gtx.Ops)
				semantic.DescriptionOp("Bellagio history workflow").Add(gtx.Ops)
				u.layout(gtx)
				viewport.Pop()
				router.Frame(gtx.Ops)
			}
			tap := func(label string) {
				t.Helper()
				for range 30 {
					if pos, ok := historyButtonPosition(&router, label); ok {
						router.Queue(
							pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
							pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
						)
						frame()
						return
					}
					router.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse,
						Position: f32.Pt(float32(tc.size.X-48), float32(tc.size.Y-56)), Scroll: f32.Pt(0, 55)})
					frame()
				}
				t.Fatalf("scroll and tap %q in %s Bellagio detail: button is not reachable (%+v)", label, tc.mode, u.detailList.Position)
			}
			frame()
			tap("History")
			if u.historyView == nil {
				t.Fatal("tap History for Danny Ocean did not open saved versions")
			}
			if _, ok := historyButtonPosition(&router, "Restore Version 1"); ok {
				t.Error("open Danny Ocean's history: restore button appeared before selecting a version")
			}
			tap("Version 1")
			tap("Restore Version 1")
			const prompt = `Restore Version 1 of "Danny Ocean"?`
			promptNamed := false
			for _, node := range router.AppendSemantics(nil) {
				promptNamed = promptNamed || strings.Contains(node.Desc.Label, prompt)
			}
			if !promptNamed {
				t.Errorf("tap Restore Version 1: confirmation does not name %q", prompt)
			}
			tap("Cancel")
			if item, _ := u.selectedEntry(); item.Title != "Danny Ocean" || u.state.Dirty || len(item.History) != 2 {
				t.Fatalf("cancel Danny Ocean restore: title=%q, dirty=%t, versions=%d; want unchanged entry", item.Title, u.state.Dirty, len(item.History))
			}
			tap("Restore Version 1")
			tap("Confirm Restore")
			item, _ := u.selectedEntry()
			if item.Title != "Danny's Original Plan" || len(item.History) != 3 || item.History[0].Title != "Danny Ocean" {
				t.Errorf("confirm restore Version 1: title=%q, versions=%d; want original plan and prior current version retained", item.Title, len(item.History))
			}
			if u.entryTitle.Text() != "Danny's Original Plan" {
				t.Errorf("editor after restore Version 1: title=%q, want Danny's Original Plan", u.entryTitle.Text())
			}
			if u.historyView != nil && u.historyView.selection != nil {
				t.Error("confirm restore Version 1: old history selection survived the restore")
			}
		})
	}
}

func historyButtonPosition(router *input.Router, label string) (f32.Point, bool) {
	for _, node := range router.AppendSemantics(nil) {
		if node.Desc.Class != semantic.Button {
			continue
		}
		for _, child := range node.Children {
			if child.Desc.Label != label {
				continue
			}
			// Use the center of the actual tap target and verify clipping.
			center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
			pos := f32.Pt(float32(center.X), float32(center.Y))
			if hit, ok := router.SemanticAt(pos); ok {
				if hit == node.ID {
					return pos, true
				}
				for _, descendant := range node.Children {
					if hit == descendant.ID {
						return pos, true
					}
				}
			}
		}
	}
	return f32.Point{}, false
}

func TestHistoryRestoreRetiresStaleConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ui)
	}{
		{name: "different entry", change: func(u *ui) {
			u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "rusty"})
		}},
		{name: "different section", change: func(u *ui) {
			u.showRecycleBinSection()
			u.showEntriesSection()
		}},
		{name: "different version", change: func(u *ui) { u.historyView.versions[1].Click() }},
		{name: "different vault with same ID", change: func(u *ui) {
			u.state.Session = &uiSession{model: bellagioHistoryModel()}
		}},
		{name: "history reordered in replacement model", change: func(u *ui) {
			model := bellagioHistoryModel()
			history := model.Entries[0].History
			history[0], history[1] = history[1], history[0]
			u.state.Session.(*uiSession).Replace(model)
		}},
		{name: "lock", change: func(u *ui) { u.state.Session.(*uiSession).locked = true }},
		{name: "collapsed history", change: func(u *ui) { u.historyHidden = true }},
		{name: "draft", change: func(u *ui) {
			u.beginEntryEdit()
			u.entryTitle.SetText("Danny's Unfinished Plan")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newBellagioHistoryUI(t, "desktop", bellagioHistoryModel(), appstate.SectionEntries)
			u.historyHidden = false
			gtx := layout.Context{}
			u.handleHistoryClicks(gtx)
			u.historyView.versions[0].Click()
			u.handleHistoryClicks(gtx)
			u.historyView.selection.restore.Click()
			u.handleHistoryClicks(gtx)
			stale := u.historyView.selection.prompt
			tc.change(u)
			stale.confirm.Click()
			u.handleHistoryClicks(gtx)
			if u.state.Dirty || (u.historyView != nil && u.historyView.selection != nil && u.historyView.selection.prompt != nil) {
				t.Errorf("confirm Version 0 after %s: dirty=%t; want no restore and no pending confirmation", tc.name, u.state.Dirty)
			}
			if u.editingEntry && u.entryTitle.Text() != "Danny's Unfinished Plan" {
				t.Errorf("confirm Version 0 during draft: title=%q, want unchanged draft", u.entryTitle.Text())
			}
		})
	}
}

func TestHistoryBrowsingDoesNotRestoreOutsideLiveEntries(t *testing.T) {
	for _, section := range []appstate.Section{appstate.SectionTemplates, appstate.SectionRecycleBin} {
		t.Run(string(section), func(t *testing.T) {
			model := bellagioHistoryModel()
			// Include the same ID in the live collection to exercise the
			// section guard independently of the model's ID lookup.
			if section == appstate.SectionTemplates {
				model.Templates = model.Clone().Entries
			} else {
				model.RecycleBin = model.Clone().Entries
			}
			u := newBellagioHistoryUI(t, "desktop", model, section)
			u.historyHidden = false
			gtx := layout.Context{}
			u.handleHistoryClicks(gtx)
			u.historyView.versions[0].Click()
			u.handleHistoryClicks(gtx)
			u.historyView.selection.restore.Click()
			u.handleHistoryClicks(gtx)
			if u.canRestoreHistory() || u.historyView.selection.prompt != nil || u.state.Dirty {
				t.Errorf("select Version 0 in %s: restore allowed=%t, dirty=%t; want read-only history", section, u.canRestoreHistory(), u.state.Dirty)
			}
		})
	}
}
