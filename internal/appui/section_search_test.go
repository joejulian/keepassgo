package appui

import (
	"slices"
	"testing"

	"gioui.org/io/key"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestUISectionSearchStaysInItsOwnDomain(t *testing.T) {
	for _, mode := range []string{"desktop", "phone"} {
		t.Run(mode, func(t *testing.T) {
			path := []string{"Root", "Bellagio"}
			u := newUIWithModel(mode, vault.Model{
				Entries: []vault.Entry{
					{ID: "danny", Title: "Danny Ocean", Path: path},
					{ID: "rusty", Title: "Rusty Ryan", Path: path},
				},
				RecycleBin: []vault.Entry{{ID: "linus", Title: "Linus Caldwell", Path: path}},
			})
			u.setCurrentPath(path)
			u.search.SetText("Danny")
			u.filter()
			if !u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: "danny"}) {
				t.Fatal("could not select Danny Ocean in Entries")
			}

			u.showEntriesSection()
			if got := u.search.Text(); got != "Danny" {
				t.Errorf("showEntriesSection() while already in Entries: query = %q, want Danny", got)
			}

			u.showAPIAuditSection()
			if got := u.search.Text(); got != "" {
				t.Errorf("showAPIAuditSection() from Entries: query = %q, want empty", got)
			}
			const auditQuery = "missing Bellagio audit marker"
			u.search.SetText(auditQuery)
			u.filter()
			u.showAPIAuditSection()
			if got := u.listEmptyState().Title; got != "No matching audit events" {
				t.Errorf("listEmptyState() after reselecting API Audit with %q = %q, want No matching audit events", auditQuery, got)
			}

			u.showAboutSection()
			if got := u.search.Text(); got != "" {
				t.Errorf("showAboutSection() from API Audit: query = %q, want empty", got)
			}
			u.showAPIAuditSection()
			if got := u.search.Text(); got != "" {
				t.Errorf("showAPIAuditSection() on re-entry: query = %q, want empty", got)
			}
			u.search.SetText(auditQuery)
			u.filter()
			u.showRecycleBinSection()
			if got := u.filteredTitles(); !slices.Equal(got, []string{"Linus Caldwell"}) {
				t.Errorf("filteredTitles() after API Audit → Recycle Bin = %v, want [Linus Caldwell]", got)
			}

			u.search.SetText("Linus")
			u.filter()
			u.showEntriesSection()
			if got := u.search.Text(); got != "Danny" {
				t.Errorf("showEntriesSection() after Recycle Bin: query = %q, want Danny", got)
			}
			if got := u.currentPath; !slices.Equal(got, path) {
				t.Errorf("showEntriesSection() after Recycle Bin: path = %v, want %v", got, path)
			}
			if got := u.state.SelectedEntryID; got != "danny" {
				t.Errorf("showEntriesSection() after Recycle Bin: selected entry = %q, want danny", got)
			}
			if got := u.filteredTitles(); !slices.Equal(got, []string{"Danny Ocean"}) {
				t.Errorf("filteredTitles() after returning to Entries = %v, want [Danny Ocean]", got)
			}
		})
	}
}

func TestUIAboutEmptyStateIgnoresSearchText(t *testing.T) {
	u := newUIWithModel("desktop", vault.Model{})
	u.showAboutSection()
	u.search.SetText("Mandalay rehearsal")

	want := emptyState{
		Title: "About KeePassGO",
		Body:  "Product details, compatibility notes, and platform targets appear in the detail pane.",
	}
	if got := u.listEmptyState(); got != want {
		t.Errorf("listEmptyState() in About with stale search text = %+v, want %+v", got, want)
	}
}

func TestUISectionSearchSavesAnEditQueuedWithNavigation(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}}}, appstate.SectionEntries)
	u := f.ui
	u.setKeyboardFocus(focusSearch)
	f.frame()

	f.router.Queue(key.EditEvent{Text: "Danny"})
	u.showAPIAudit.Click()
	f.frame()
	if got := u.search.Text(); u.state.Section != appstate.SectionAPIAudit || got != "" {
		t.Errorf("edit Entries search and open API Audit in the same frame: section = %q, query = %q, want API Audit and empty query", u.state.Section, got)
	}

	u.showEntriesSection()
	if got := u.search.Text(); got != "Danny" {
		t.Errorf("showEntriesSection() after queued Entries edit and navigation: query = %q, want Danny", got)
	}
}

func TestUISectionSearchUndoDoesNotRestorePreviousDomain(t *testing.T) {
	f := newEntryCopyFrame(t, vault.Model{RecycleBin: []vault.Entry{{ID: "linus", Title: "Linus Caldwell"}}}, appstate.SectionEntries)
	u := f.ui
	u.showAPIAuditSection()
	u.search.SetText("Mirage audit marker")
	u.showRecycleBinSection()
	f.frame()
	u.setKeyboardFocus(focusSearch)
	f.frame()
	if !f.gtx.Focused(u.editorForFocusID(focusSearch)) {
		t.Fatal("Recycle Bin search did not receive keyboard focus")
	}
	f.router.Queue(key.EditEvent{Text: "Linus"})
	f.frame()
	if got := u.search.Text(); got != "Linus" {
		t.Fatalf("type Linus in Recycle Bin: query = %q, want Linus", got)
	}
	for i := 1; i <= 2; i++ {
		f.router.Queue(key.Event{Name: "Z", Modifiers: key.ModShortcut, State: key.Press})
		f.frame()
		if got := u.search.Text(); got != "" {
			t.Errorf("Undo #%d in Recycle Bin after leaving API Audit: query = %q, want empty", i, got)
		}
	}
}

func TestUISectionSearchAcrossLockAndVaultSwitch(t *testing.T) {
	u := newUIWithModel("desktop", vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}}})
	u.search.SetText("Danny")
	u.showAPIAuditSection()
	u.search.SetText("Mirage audit marker")

	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() error = %v, want nil", err)
	}
	if got := u.listEmptyState().Title; got != "Vault locked" {
		t.Errorf("listEmptyState() after lock = %q, want Vault locked", got)
	}
	if err := u.state.Unlock(vault.MasterKey{}); err != nil {
		t.Fatalf("Unlock() error = %v, want nil", err)
	}
	if err := u.finishOpeningVault(); err != nil {
		t.Fatalf("finishOpeningVault() after unlock error = %v, want nil", err)
	}
	if got := u.search.Text(); got != "Mirage audit marker" || u.state.Section != appstate.SectionAPIAudit {
		t.Errorf("unlock in same vault: section = %q, query = %q, want API Audit and Mirage audit marker", u.state.Section, got)
	}
	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() before vault switch error = %v, want nil", err)
	}
	u.switchToLifecycleSelection("local")
	if got := u.search.Text(); got != "" || u.entriesState.SearchQuery != "" {
		t.Errorf("switchToLifecycleSelection(local): active query = %q, saved Entries query = %q, want both empty", got, u.entriesState.SearchQuery)
	}
}
