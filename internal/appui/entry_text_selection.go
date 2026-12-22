package appui

import (
	"runtime"
	"slices"

	"gioui.org/layout"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/clipboard"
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
}

func (u *ui) consumeEntrySelectionCopy(gtx layout.Context, request entrySelectionCopy) {
	editor := request.editor
	if editor == nil || !gtx.Focused(editor) || editor.Mask != 0 || !editor.ContextSelection {
		return
	}
	if request.entryID != u.state.SelectedEntryID || request.editing != u.editingEntry {
		return
	}
	if start, end := editor.Selection(); start != request.start || end != request.end {
		return
	}
	if u.loadingActionLabel != "" || u.pendingEntryTransition.pending() ||
		u.securityDialogOpen || u.syncDialogOpen || u.remotePrefsDialogOpen {
		return
	}
	if u.editingEntry {
		if !slices.Contains(u.draftSelectionEditors(), editor) {
			return
		}
	} else if u.state.SelectedEntryID == "" || !slices.Contains(u.viewSelectionEditors(), editor) {
		return
	}
	if editor == &u.detailPasswordSelection && !u.showPassword {
		return
	}
	if editor == &u.entryPassword && !u.showEntryEditPassword {
		return
	}
	if !u.editingEntry {
		for i := range u.detailCustomFields {
			if editor == &u.detailCustomFields[i] {
				fields := u.detailExtraStrings()
				if i >= len(fields) || !fields[i].Revealed || fields[i].Value != editor.Text() {
					return
				}
				break
			}
		}
	}
	if _, err := u.state.Session.Current(); err != nil {
		return
	}
	text := editor.SelectedText()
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
