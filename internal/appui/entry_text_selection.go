package appui

import (
	"runtime"
	"slices"
	"strings"

	"gioui.org/layout"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func (u *ui) draftSelectionEditors() []*widget.Editor {
	editors := []*widget.Editor{
		&u.entryTitle, &u.entryUsername, &u.entryPassword, &u.entryURL,
		&u.entryNotes, &u.entryTags, &u.entryPath, &u.passwordProfile,
	}
	for i := range u.customFieldKeys {
		editors = append(editors, &u.customFieldKeys[i])
	}
	for i := range u.customFieldValues {
		editors = append(editors, &u.customFieldValues[i])
	}
	return editors
}

func (u *ui) viewSelectionEditors() []*widget.Editor {
	editors := []*widget.Editor{
		&u.detailTitle, &u.detailPath, &u.detailUsername, &u.detailURL,
		&u.detailTags, &u.detailNotes, &u.detailPasswordSelection,
	}
	for i := range u.detailCustomFields {
		editors = append(editors, &u.detailCustomFields[i])
	}
	return editors
}

func (u *ui) resetViewSelectionEditors() {
	for _, editor := range u.viewSelectionEditors() {
		*editor = widget.Editor{ReadOnly: true}
	}
	u.detailCustomFields = nil
}

func (u *ui) updateEntrySelectionOptions() {
	if runtime.GOOS != "android" {
		return
	}
	for _, editor := range u.draftSelectionEditors() {
		editor.ContextSelection = true
		editor.SelectAllOnTripleClick = true
	}
	// Keep the password mask active during Update as well as drawing.
	u.entryPassword.Mask = '•'
	if u.showEntryEditPassword {
		u.entryPassword.Mask = 0
	}
	for _, editor := range u.viewSelectionEditors() {
		editor.ContextSelection = true
		editor.SelectAllOnTripleClick = true
	}
	if !u.showPassword {
		u.detailPasswordSelection.ContextSelection = false
	}
}

type entrySelectionCopy struct {
	editor     *widget.Editor
	start, end int
	entryID    string
	editing    bool
	section    appstate.Section
}

func (u *ui) entrySelectionText(request entrySelectionCopy) string {
	editor := request.editor
	if editor == nil || editor.Mask != 0 || !editor.ContextSelection {
		return ""
	}
	if request.entryID != u.state.SelectedEntryID || request.editing != u.editingEntry || request.section != u.state.Section {
		return ""
	}
	if start, end := editor.Selection(); start != request.start || end != request.end {
		return ""
	}
	if u.loadingActionLabel != "" || u.pendingEntryTransition.pending() || u.mainMenuOpen ||
		u.securityDialogOpen || u.syncDialogOpen || u.remotePrefsDialogOpen {
		return ""
	}
	model, err := u.state.Session.Current()
	if err != nil || u.apiHost != nil {
		// Android uses a frame-owned vault session. Do not authorize a
		// deferred selection copy in a concurrently API-managed session.
		return ""
	}
	if u.editingEntry {
		if !slices.Contains(u.draftSelectionEditors(), editor) {
			return ""
		}
		if editor == &u.entryPassword && !u.showEntryEditPassword {
			return ""
		}
	} else if !u.entrySelectionMatchesView(model, editor) {
		return ""
	}
	return editor.SelectedText()
}

func (u *ui) entrySelectionMatchesView(model vault.Model, editor *widget.Editor) bool {
	id := u.state.SelectedEntryID
	if id == "" {
		return false
	}
	var entries []vault.Entry
	switch u.state.Section {
	case appstate.SectionEntries:
		entries = model.Entries
	case appstate.SectionTemplates:
		entries = model.Templates
	case appstate.SectionRecycleBin:
		entries = model.RecycleBin
	default:
		return false
	}
	var item *vault.Entry
	for i := range entries {
		if entries[i].ID == id {
			if item != nil {
				return false
			}
			item = &entries[i]
		}
	}
	if item == nil {
		return false
	}
	text := editor.Text()
	switch editor {
	case &u.detailTitle:
		return text == item.Title
	case &u.detailPath:
		return text == strings.Join(u.displayEntryPath(item.Path), " / ")
	case &u.detailUsername:
		return text == item.Username
	case &u.detailURL:
		return text == item.URL
	case &u.detailTags:
		return text == strings.Join(item.Tags, ", ")
	case &u.detailNotes:
		return text == item.Notes
	case &u.detailPasswordSelection:
		return u.showPassword && text == item.Password
	}
	for i := range u.detailCustomFields {
		if editor == &u.detailCustomFields[i] {
			fields := u.detailExtraStrings()
			if i >= len(fields) {
				return false
			}
			field := fields[i]
			value, ok := item.Fields[field.Key]
			return ok && field.Revealed && text == value
		}
	}
	return false
}

func (u *ui) consumeEntrySelectionCopy(gtx layout.Context, request entrySelectionCopy) {
	if request.editor == nil || !gtx.Focused(request.editor) {
		return
	}
	text := u.entrySelectionText(request)
	if text == "" || u.clipboardWriter == nil {
		return
	}
	u.runAction("copy text selection", func() error {
		if err := u.clipboardWriter.WriteText(text); err != nil {
			return clipboard.ErrWriteFailed
		}
		return nil
	})
}
