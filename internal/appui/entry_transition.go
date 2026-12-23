package appui

import (
	"fmt"
	"slices"
	"strings"

	"gioui.org/layout"
	"gioui.org/widget"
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
	entryTransitionSync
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
	if !transition.pending() || !u.entryTransitionAvailable(transition) {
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

func (u *ui) entryTransitionAvailable(transition entryTransition) bool {
	if u.templatesAvailable() {
		return true
	}
	if transition.kind == entryTransitionSection {
		return transition.section != appstate.SectionTemplates
	}
	return u.state.Section != appstate.SectionTemplates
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
	if !u.entryTransitionAvailable(transition) {
		return false
	}
	switch transition.kind {
	case entryTransitionSelect:
		if transition.entryID == u.state.SelectedEntryID {
			return true
		}
		if _, ok := u.visibleEntryByID(transition.entryID); !ok {
			return false
		}
		if u.state.Section == appstate.SectionTemplates {
			if _, ok := u.templateByID(transition.entryID); !ok {
				return false
			}
		}
		u.state.SelectedEntryID = transition.entryID
		u.editingEntry = false
		u.loadSelectedEntryIntoEditor()
		return true
	case entryTransitionDeselect:
		u.state.SelectedEntryID = ""
		u.editingEntry = false
		u.loadSelectedEntryIntoEditor()
		return true
	case entryTransitionNew:
		if u.state.Section == appstate.SectionTemplates {
			return false
		}
		u.state.BeginNewEntry()
		u.loadSelectedEntryIntoEditor()
		u.entryPath.SetText(strings.Join(u.displayPath(), " / "))
		u.beginEntryEdit()
		u.setKeyboardFocus(detailFocusID(detailFieldTitle))
		return true
	case entryTransitionPath:
		u.editingEntry = false
		u.applyCurrentPath(transition.path)
		u.filter()
		u.loadSelectedEntryIntoEditor()
		return true
	case entryTransitionSection:
		u.applySectionTransition(transition.section)
		return true
	case entryTransitionSync:
		u.editingEntry = false
		u.loadSelectedEntryIntoEditor()
		u.startSynchronizeAction()
		return true
	default:
		return false
	}
}

func (u *ui) beginEntryEdit() {
	u.editingEntry = true
	// A fresh compact editor starts at Basics, without inheriting either
	// the detail view's position or the previous draft's scroll gesture.
	u.compactEntryEditorList = widget.List{List: layout.List{Axis: layout.Vertical}}
}

// saveEntryAndContinue keeps the editor and pending action open if saving fails.
func (u *ui) saveEntryAndContinue() {
	if u.state.Section == appstate.SectionTemplates {
		return
	}
	transition := u.pendingEntryTransition
	if transition.kind == entryTransitionSync {
		u.startSynchronizeWithDraft()
		return
	}
	saved := false
	u.runAction("save entry", func() error {
		err := u.saveEntryAction()
		saved = err == nil
		return err
	})
	if saved && transition.pending() {
		u.applyEntryTransition(transition)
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
	if transition.kind == entryTransitionSection {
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
		return "You have unsaved changes. Add a new entry?"
	case entryTransitionDeselect:
		return "You have unsaved changes. Close this entry?"
	case entryTransitionPath:
		path := strings.Join(u.displayEntryPath(u.pendingEntryTransition.path), " / ")
		if path == "" {
			path = "Vault root (/)"
		}
		return fmt.Sprintf("You have unsaved changes. Navigate to %q?", path)
	case entryTransitionSection:
		return fmt.Sprintf("You have unsaved changes. Open %s?", entryTransitionSectionLabel(u.pendingEntryTransition.section))
	case entryTransitionSync:
		return "Save or discard entry changes before synchronizing."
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
		return fmt.Sprintf("You have unsaved changes. Switch to %q in %q?", title, path)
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
