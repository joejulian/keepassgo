package appui

import (
	"image"
	"slices"
	"testing"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/vault"
)

type entrySwitchLayoutCase struct {
	name string
	mode string
	size image.Point
}

func entrySwitchLayoutCases() []entrySwitchLayoutCase {
	return []entrySwitchLayoutCase{
		{name: "desktop", mode: "desktop", size: image.Pt(1200, 800)},
		{name: "phone", mode: "phone", size: image.Pt(360, 720)},
		{name: "tablet", mode: "phone", size: image.Pt(900, 1200)},
	}
}

func newTwoEntryEditorUI(mode string) *ui {
	u := newUIWithModel(mode, vault.Model{
		Entries: []vault.Entry{
			{ID: "danny", Title: "Danny Ocean", Username: "danny"},
			{ID: "rusty", Title: "Rusty Ryan", Username: "rusty"},
		},
	})
	u.filter()
	return u
}

func indexOfVisibleID(u *ui, id string) int {
	for i, item := range u.visible {
		if item.ID == id {
			return i
		}
	}
	return -1
}

func entrySwitchContext(u *ui, size image.Point) layout.Context {
	return layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: size},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
}

func beginDannyEdit(t *testing.T, u *ui) {
	t.Helper()
	u.state.SelectedEntryID = "danny"
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Danny Ocean's Revised Bellagio Plan")
}

func TestEntryRowAsksBeforeDiscardingUnsavedEditsAcrossLayouts(t *testing.T) {
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			u := newTwoEntryEditorUI(tc.mode)
			gtx := entrySwitchContext(u, tc.size)
			u.updateViewportLayoutMode(gtx)
			beginDannyEdit(t, u)

			idx := indexOfVisibleID(u, "rusty")
			u.entryClicks[idx].Click()
			u.entryRow(gtx, &u.entryClicks[idx], idx, u.visible[idx])

			if got := u.state.SelectedEntryID; got != "danny" {
				t.Errorf("SelectedEntryID after guarded switch = %q, want %q", got, "danny")
			}
			if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
				t.Errorf("entryTitle.Text() after guarded switch = %q, want draft preserved", got)
			}
			if got := u.pendingEntryTransition; got.kind != entryTransitionSelect || got.entryID != "rusty" {
				t.Errorf("pendingEntryTransition = %+v, want select transition for rusty", got)
			}
			if got := u.keyboardFocus; got != focusKeepEditingEntry {
				t.Errorf("keyboardFocus = %q, want %q", got, focusKeepEditingEntry)
			}
		})
	}
}

func TestEntryRowSwitchesImmediatelyWhenNothingChanged(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	u.state.SelectedEntryID = "danny"
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true

	idx := indexOfVisibleID(u, "rusty")
	gtx := entrySwitchContext(u, image.Pt(1200, 800))
	u.entryClicks[idx].Click()
	u.entryRow(gtx, &u.entryClicks[idx], idx, u.visible[idx])

	if got := u.state.SelectedEntryID; got != "rusty" {
		t.Errorf("SelectedEntryID = %q, want immediate switch to rusty", got)
	}
	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition = %+v, want none", u.pendingEntryTransition)
	}
}

func TestClickingCurrentRowAsksBeforeDiscardingDraft(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)

	idx := indexOfVisibleID(u, "danny")
	gtx := entrySwitchContext(u, image.Pt(1200, 800))
	u.entryClicks[idx].Click()
	u.entryRow(gtx, &u.entryClicks[idx], idx, u.visible[idx])

	if got := u.pendingEntryTransition.kind; got != entryTransitionDeselect {
		t.Fatalf("pendingEntryTransition.kind = %v, want %v", got, entryTransitionDeselect)
	}
	if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
		t.Errorf("entryTitle.Text() = %q, want draft preserved", got)
	}
	u.confirmPendingEntryTransition()
	if got := u.state.SelectedEntryID; got != "" {
		t.Errorf("SelectedEntryID after confirmed deselect = %q, want empty", got)
	}
	if u.editingEntry {
		t.Error("editingEntry = true after confirmed deselect, want false")
	}
}

func TestPendingEntrySwitchUsesStableIDAndCancelsIfFilteredOut(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "rusty"})

	u.search.SetText("Danny")
	u.filter()
	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition after target was filtered out = %+v, want cleared", u.pendingEntryTransition)
	}
	u.confirmPendingEntryTransition()

	if got := u.state.SelectedEntryID; got != "danny" {
		t.Errorf("SelectedEntryID after target was filtered out = %q, want %q", got, "danny")
	}
	if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
		t.Errorf("entryTitle.Text() after target was filtered out = %q, want draft preserved", got)
	}
	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition = %+v, want cleared", u.pendingEntryTransition)
	}
}

func TestKeyboardReturningToSelectedRowPreservesDraft(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.keyboardFocus = detailFocusID(detailFieldTitle)

	if !u.handleDetailKey(key.NameLeftArrow) {
		t.Fatal("handleDetailKey(LeftArrow) = false, want true")
	}

	if got := u.state.SelectedEntryID; got != "danny" {
		t.Errorf("SelectedEntryID = %q, want %q", got, "danny")
	}
	if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
		t.Errorf("entryTitle.Text() = %q, want draft preserved", got)
	}
	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition = %+v, want no transition for current row", u.pendingEntryTransition)
	}
}

func TestKeyboardSelectingAnotherRowAsksBeforeDiscardingDraft(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.keyboardFocus = listFocusID(indexOfVisibleID(u, "danny"))

	if !u.handleListKey(key.NameDownArrow) {
		t.Fatal("handleListKey(DownArrow) = false, want true")
	}

	if got := u.pendingEntryTransition; got.kind != entryTransitionSelect || got.entryID != "rusty" {
		t.Errorf("pendingEntryTransition = %+v, want select transition for rusty", got)
	}
	if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
		t.Errorf("entryTitle.Text() = %q, want draft preserved", got)
	}
}

func TestAddEntryAndCurrentRowDeselectUseTheSameGuard(t *testing.T) {
	tests := []struct {
		name       string
		transition entryTransition
		wantKind   entryTransitionKind
	}{
		{name: "add entry", transition: entryTransition{kind: entryTransitionNew}, wantKind: entryTransitionNew},
		{name: "deselect current row", transition: entryTransition{kind: entryTransitionDeselect}, wantKind: entryTransitionDeselect},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := newTwoEntryEditorUI("desktop")
			beginDannyEdit(t, u)

			u.requestEntryTransition(tc.transition)

			if got := u.pendingEntryTransition.kind; got != tc.wantKind {
				t.Errorf("pendingEntryTransition.kind = %v, want %v", got, tc.wantKind)
			}
			if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
				t.Errorf("entryTitle.Text() = %q, want draft preserved", got)
			}
		})
	}
}

func TestSectionAndPathNavigationUseTheSameGuard(t *testing.T) {
	tests := []struct {
		name        string
		navigate    func(*ui)
		wantKind    entryTransitionKind
		wantPath    []string
		wantSection appstate.Section
	}{
		{
			name:        "open templates",
			navigate:    func(u *ui) { u.showTemplatesSection() },
			wantKind:    entryTransitionSection,
			wantSection: appstate.SectionTemplates,
		},
		{
			name:     "open Bellagio group",
			navigate: func(u *ui) { u.setCurrentPath([]string{"Root", "Bellagio"}) },
			wantKind: entryTransitionPath,
			wantPath: []string{"Root", "Bellagio"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := newTwoEntryEditorUI("desktop")
			beginDannyEdit(t, u)

			tc.navigate(u)

			got := u.pendingEntryTransition
			if got.kind != tc.wantKind || got.section != tc.wantSection || !slices.Equal(got.path, tc.wantPath) {
				t.Errorf("pendingEntryTransition = %+v, want kind=%v section=%q path=%v", got, tc.wantKind, tc.wantSection, tc.wantPath)
			}
			if title := u.entryTitle.Text(); title != "Danny Ocean's Revised Bellagio Plan" {
				t.Errorf("entryTitle.Text() = %q, want draft preserved", title)
			}
		})
	}
}

func TestPendingEntryTransitionKeyboardDefaultsToKeepEditing(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "rusty"})

	if !u.handleKeyPress(key.NameReturn, 0) {
		t.Fatal("handleKeyPress(Return) = false, want true for pending confirmation")
	}

	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition = %+v, want cancelled by safe default", u.pendingEntryTransition)
	}
	if got := u.state.SelectedEntryID; got != "danny" {
		t.Errorf("SelectedEntryID = %q, want %q", got, "danny")
	}
	if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
		t.Errorf("entryTitle.Text() = %q, want draft preserved", got)
	}
}

func TestPendingEntryTransitionKeyboardCanConfirmDiscard(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "rusty"})

	if !u.handleKeyPress(key.NameTab, 0) {
		t.Fatal("handleKeyPress(Tab) = false, want true")
	}
	if got := u.keyboardFocus; got != focusDiscardEntryChanges {
		t.Fatalf("keyboardFocus after Tab = %q, want %q", got, focusDiscardEntryChanges)
	}
	if !u.handleKeyPress(key.NameReturn, 0) {
		t.Fatal("handleKeyPress(Return) = false, want true")
	}

	if got := u.state.SelectedEntryID; got != "rusty" {
		t.Errorf("SelectedEntryID after confirmed discard = %q, want %q", got, "rusty")
	}
	if got := u.entryTitle.Text(); got != "Rusty Ryan" {
		t.Errorf("entryTitle.Text() after confirmed discard = %q, want %q", got, "Rusty Ryan")
	}
}

func TestPendingEntryTransitionEscapeKeepsEditing(t *testing.T) {
	u := newTwoEntryEditorUI("phone")
	beginDannyEdit(t, u)
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "rusty"})

	if !u.handleKeyPress(key.NameEscape, 0) {
		t.Fatal("handleKeyPress(Escape) = false, want true")
	}

	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition = %+v, want cancelled", u.pendingEntryTransition)
	}
	if got := u.entryTitle.Text(); got != "Danny Ocean's Revised Bellagio Plan" {
		t.Errorf("entryTitle.Text() = %q, want draft preserved", got)
	}
}

func TestLockImmediatelyDiscardsDraftAndPendingTransition(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "rusty"})

	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() error = %v", err)
	}

	if !u.isVaultLocked() {
		t.Error("isVaultLocked() = false, want true")
	}
	if u.editingEntry {
		t.Error("editingEntry = true after lock, want false")
	}
	if u.pendingEntryTransition.pending() {
		t.Errorf("pendingEntryTransition after lock = %+v, want cleared", u.pendingEntryTransition)
	}
}

func TestPendingEntryTransitionLabelIncludesPathContext(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	u.visible[indexOfVisibleID(u, "rusty")].Path = []string{"Bellagio", "Crew"}
	u.pendingEntryTransition = entryTransition{kind: entryTransitionSelect, entryID: "rusty"}

	got := u.pendingEntryTransitionLabel()
	want := `You have unsaved changes. Switch to "Rusty Ryan" in "Bellagio / Crew"?`
	if got != want {
		t.Errorf("pendingEntryTransitionLabel() = %q, want %q", got, want)
	}
}

func TestGroupButtonKeepsDraftUntilConfirmed(t *testing.T) {
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			u := newUIWithModel(tc.mode, vault.Model{
				Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}},
				Groups:  [][]string{{"Bellagio"}},
			})
			gtx := entrySwitchContext(u, tc.size)
			u.updateViewportLayoutMode(gtx)
			beginDannyEdit(t, u)
			u.groupBar(gtx)
			if len(u.groupClicks) != 1 {
				t.Fatalf("group buttons = %d, want one Bellagio button", len(u.groupClicks))
			}
			u.groupClicks[0].Click()
			gtx.Ops.Reset()
			u.groupBar(gtx)
			if u.pendingEntryTransition.kind != entryTransitionPath || u.state.SelectedEntryID != "danny" {
				t.Fatal("click Bellagio group: expected pending navigation and Danny still selected")
			}
			u.confirmPendingEntryTransition()
			if u.editingEntry || u.entryID.Text() != "" || !slices.Equal(u.state.CurrentPath, []string{"Bellagio"}) {
				t.Errorf("discard and enter Bellagio: editing=%t editor ID=%q path=%v", u.editingEntry, u.entryID.Text(), u.state.CurrentPath)
			}
		})
	}
}

func TestHasUnsavedEntryChangesFalseWhenNotEditing(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	u.state.SelectedEntryID = "danny"
	u.loadSelectedEntryIntoEditor()
	u.entryTitle.SetText("Danny Ocean's Revised Bellagio Plan")

	if u.hasUnsavedEntryChanges() {
		t.Error("hasUnsavedEntryChanges() = true while editingEntry is false, want false")
	}
}
