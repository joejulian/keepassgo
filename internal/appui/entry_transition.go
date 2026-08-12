package appui

import (
	"fmt"
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/appstate"
)

type entryTransitionKind uint8

const (
	entryTransitionNone entryTransitionKind = iota
	entryTransitionSelect
	entryTransitionDeselect
	entryTransitionNew
	entryTransitionPath
	entryTransitionSection
)

type entryTransition struct {
	kind    entryTransitionKind
	entryID string
	path    []string
	section appstate.Section
}

func (t entryTransition) pending() bool {
	return t.kind != entryTransitionNone
}

// requestEntryTransition applies a navigation action immediately unless it
// would discard an entry draft. Destructive transitions all pass through this
// method so pointer and keyboard navigation share the same behavior.
func (u *ui) requestEntryTransition(transition entryTransition) bool {
	if !transition.pending() {
		return false
	}
	transition.path = slices.Clone(transition.path)
	if !u.entryTransitionChangesState(transition) {
		return true
	}
	if u.hasUnsavedEntryChanges() {
		u.pendingEntryTransition = transition
		u.keyboardFocus = focusKeepEditingEntry
		u.requestFocusClear()
		if u.invalidate != nil {
			u.invalidate()
		}
		return false
	}
	u.clearPendingEntryTransition()
	return u.applyEntryTransition(transition)
}

func (u *ui) entryTransitionChangesState(transition entryTransition) bool {
	switch transition.kind {
	case entryTransitionSelect:
		return transition.entryID != u.state.SelectedEntryID
	case entryTransitionPath:
		return !slices.Equal(transition.path, u.state.CurrentPath)
	case entryTransitionSection:
		return true
	default:
		return true
	}
}

func (u *ui) applyEntryTransition(transition entryTransition) bool {
	switch transition.kind {
	case entryTransitionSelect:
		if transition.entryID == u.state.SelectedEntryID {
			return true
		}
		if _, ok := u.visibleEntryByID(transition.entryID); !ok {
			return false
		}
		u.state.SelectedEntryID = transition.entryID
		u.loadSelectedEntryIntoEditor()
		return true
	case entryTransitionDeselect:
		u.state.SelectedEntryID = ""
		u.editingEntry = false
		u.loadSelectedEntryIntoEditor()
		return true
	case entryTransitionNew:
		u.state.BeginNewEntry()
		u.loadSelectedEntryIntoEditor()
		u.entryPath.SetText(strings.Join(u.displayPath(), " / "))
		u.editingEntry = true
		u.setKeyboardFocus(detailFocusID(detailFieldTitle))
		return true
	case entryTransitionPath:
		u.applyCurrentPath(transition.path)
		u.filter()
		return true
	case entryTransitionSection:
		u.applySectionTransition(transition.section)
		return true
	default:
		return false
	}
}

func (u *ui) visibleEntryByID(id string) (entry, bool) {
	for _, item := range u.visible {
		if item.ID == id {
			return item, true
		}
	}
	return entry{}, false
}

func (u *ui) confirmPendingEntryTransition() {
	transition := u.pendingEntryTransition
	u.clearPendingEntryTransition()
	if transition.kind == entryTransitionPath || transition.kind == entryTransitionSection {
		u.editingEntry = false
	}
	if !u.applyEntryTransition(transition) {
		u.setKeyboardFocus(detailFocusID(u.focusedDetailFieldOrDefault()))
	}
}

func (u *ui) cancelPendingEntryTransition() {
	u.clearPendingEntryTransition()
	u.setKeyboardFocus(detailFocusID(u.focusedDetailFieldOrDefault()))
}

func (u *ui) clearPendingEntryTransition() {
	u.pendingEntryTransition = entryTransition{}
}

func (u *ui) pendingEntryTransitionLabel() string {
	switch u.pendingEntryTransition.kind {
	case entryTransitionNew:
		return "Discard unsaved changes and add a new entry?"
	case entryTransitionDeselect:
		return "Discard unsaved changes and close this entry?"
	case entryTransitionPath:
		path := strings.Join(u.displayEntryPath(u.pendingEntryTransition.path), " / ")
		if path == "" {
			path = "Vault root (/)"
		}
		return fmt.Sprintf("Discard unsaved changes and navigate to %q?", path)
	case entryTransitionSection:
		return fmt.Sprintf("Discard unsaved changes and open %s?", entryTransitionSectionLabel(u.pendingEntryTransition.section))
	case entryTransitionSelect:
		target, ok := u.visibleEntryByID(u.pendingEntryTransition.entryID)
		if !ok {
			return ""
		}
		title := strings.TrimSpace(target.Title)
		if title == "" {
			title = "Untitled entry"
		}
		path := strings.Join(u.displayEntryPath(target.Path), " / ")
		if path == "" {
			path = "Vault root (/)"
		}
		return fmt.Sprintf("Discard unsaved changes and switch to %q in %q?", title, path)
	default:
		return ""
	}
}

func entryTransitionSectionLabel(section appstate.Section) string {
	switch section {
	case appstate.SectionEntries:
		return "Entries"
	case appstate.SectionTemplates:
		return "Templates"
	case appstate.SectionRecycleBin:
		return "Recycle Bin"
	case appstate.SectionAPITokens:
		return "API Tokens"
	case appstate.SectionAPIAudit:
		return "API Audit"
	case appstate.SectionAbout:
		return "About"
	default:
		return "the selected section"
	}
}
