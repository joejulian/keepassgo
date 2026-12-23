package appui

import (
	"io"
	"slices"
	"strings"

	gioclipboard "gioui.org/io/clipboard"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

// Addressable widgets are their Gio event tags. Replace this entire set when
// the draft or view changes owner, so old events and editor history cannot
// follow a new entry that happens to use the same field.
type entryEditors struct {
	entryID, entryTitle, entryUsername, entryPassword, entryURL widget.Editor
	entryNotes, entryTags, entryPath, passwordProfile           widget.Editor
	detailTitle, detailPath, detailUsername, detailURL          widget.Editor
	detailTags, detailNotes, detailPasswordSelection            widget.Editor
	historyIndex, attachmentName, attachmentPath                widget.Editor
	exportAttachmentPath                                        widget.Editor
	detailCustomFields                                          map[string]*widget.Editor
	customFieldKeys, customFieldValues                          []*widget.Editor
	toggleEntryEditPassword                                     widget.Clickable
}

func newEntryEditors() *entryEditors {
	return &entryEditors{
		entryID:                 widget.Editor{SingleLine: true},
		entryTitle:              widget.Editor{SingleLine: true},
		entryUsername:           widget.Editor{SingleLine: true},
		entryPassword:           widget.Editor{SingleLine: true, Mask: '•', InputHint: key.HintPassword},
		entryURL:                widget.Editor{SingleLine: true, InputHint: key.HintURL},
		entryTags:               widget.Editor{SingleLine: true},
		entryPath:               widget.Editor{SingleLine: true},
		passwordProfile:         widget.Editor{SingleLine: true},
		detailTitle:             widget.Editor{SingleLine: true, ReadOnly: true},
		detailPath:              widget.Editor{SingleLine: true, ReadOnly: true},
		detailUsername:          widget.Editor{SingleLine: true, ReadOnly: true},
		detailURL:               widget.Editor{SingleLine: true, ReadOnly: true},
		detailTags:              widget.Editor{SingleLine: true, ReadOnly: true},
		detailNotes:             widget.Editor{ReadOnly: true},
		detailPasswordSelection: widget.Editor{ReadOnly: true},
		historyIndex:            widget.Editor{SingleLine: true},
		attachmentName:          widget.Editor{SingleLine: true},
		attachmentPath:          widget.Editor{SingleLine: true},
		exportAttachmentPath:    widget.Editor{SingleLine: true},
	}
}

func (u *ui) retireEntryEditor(editor *widget.Editor) {
	if u.pendingFocusEditor == editor {
		u.pendingFocusEditor = nil
	}
	*editor = widget.Editor{}
}

func (u *ui) rotateEntryEditors() {
	profile := u.passwordProfile.Text()
	for _, editor := range u.draftSelectionEditors() {
		u.retireEntryEditor(editor)
	}
	for _, editor := range u.viewSelectionEditors() {
		u.retireEntryEditor(editor)
	}
	for _, editor := range []*widget.Editor{&u.entryID, &u.historyIndex, &u.attachmentName, &u.attachmentPath, &u.exportAttachmentPath} {
		u.retireEntryEditor(editor)
	}
	u.entryEditors = newEntryEditors()
	u.passwordProfile.SetText(profile)
	u.resetPasswordPeek()
	u.clearGeneratedPasswordDraft()
	u.selectedHistoryIndex = -1
	u.entryEditorSnapshot = vault.Entry{}
	u.updateEntrySelectionOptions()
}

func (u *ui) draftSelectionEditors() []*widget.Editor {
	editors := []*widget.Editor{
		&u.entryTitle, &u.entryUsername, &u.entryPassword, &u.entryURL,
		&u.entryNotes, &u.entryTags, &u.entryPath, &u.passwordProfile,
	}
	editors = append(editors, u.customFieldKeys...)
	editors = append(editors, u.customFieldValues...)
	return editors
}

func (u *ui) viewSelectionEditors() []*widget.Editor {
	editors := u.fixedViewSelectionEditors()
	for _, editor := range u.detailCustomFields {
		editors = append(editors, editor)
	}
	return editors
}

func (u *ui) fixedViewSelectionEditors() []*widget.Editor {
	return []*widget.Editor{
		&u.detailTitle, &u.detailPath, &u.detailUsername, &u.detailURL,
		&u.detailTags, &u.detailNotes, &u.detailPasswordSelection,
	}
}

func (u *ui) updateEntryPasswordPresentation() {
	// Mask and keyboard hint track visibility. Sensitive does not.
	u.entryPassword.Mask = '•'
	u.entryPassword.InputHint = key.HintPassword
	if u.showEntryEditPassword {
		u.entryPassword.Mask = 0
		u.entryPassword.InputHint = key.HintAny
	}
}

func (u *ui) updateEntrySelectionOptions() {
	u.updateEntryPasswordPresentation()
	for _, editor := range u.draftSelectionEditors() {
		u.configureEntrySelection(editor)
	}
	for _, editor := range u.viewSelectionEditors() {
		u.configureEntrySelection(editor)
	}
	if !u.showPassword {
		u.detailPasswordSelection.ContextSelection = false
	}
}

func (u *ui) configureEntrySelection(editor *widget.Editor) {
	editor.SelectAllOnTripleClick = true
	if editor.ReadOnly && u.state.Section == appstate.SectionTemplates {
		// Route desktop selection copy through the same fresh lookup as
		// Android instead of letting Gio copy the previously rendered text.
		editor.ContextSelection = true
	}
	if u.nativeEntrySelection {
		editor.ContextSelection = true
		editor.Sensitive = true
		editor.OrderedIME = !editor.ReadOnly
	}
}

type entrySelectionCopy struct {
	template   *templateDetailBinding
	editor     *widget.Editor
	start, end int
	session    appstate.CurrentSession
	revision   uint64
	entryID    string
	editing    bool
	section    appstate.Section
}

func (u *ui) captureEntrySelectionCopy(editor *widget.Editor) entrySelectionCopy {
	sess := u.entrySelectionSession()
	if sess == nil || !u.canCopyEntrySelection() {
		return entrySelectionCopy{}
	}
	start, end := editor.Selection()
	var template *templateDetailBinding
	if u.state.Section == appstate.SectionTemplates {
		template = u.templateDetailBinding()
		if _, ok := u.templateActionItem(template); !ok {
			return entrySelectionCopy{}
		}
	}
	return entrySelectionCopy{
		template: template,
		editor:   editor, start: start, end: end, session: sess, revision: u.entrySelectionRevision,
		entryID: u.state.SelectedEntryID, editing: u.editingEntry, section: u.state.Section,
	}
}

func (u *ui) entrySelectionSession() appstate.CurrentSession {
	if u.apiHost != nil {
		// Deferred UI authorization only applies to a frame-owned session.
		return nil
	}
	switch sess := u.state.Session.(type) {
	case *session.Manager:
		if sess != nil && sess.HasVault() && !sess.IsLocked() {
			return sess
		}
	case *uiSession:
		if sess != nil && sess.HasVault() && !sess.IsLocked() {
			return sess
		}
	}
	return nil
}

func (r entrySelectionCopy) matchesCurrentSelection(u *ui) bool {
	if r.editor == nil || r.editor.Mask != 0 || !r.editor.ContextSelection {
		return false
	}
	if r.revision != u.entrySelectionRevision || r.entryID != u.state.SelectedEntryID ||
		r.editing != u.editingEntry || r.section != u.state.Section {
		return false
	}
	start, end := r.editor.Selection()
	return start != end && start == r.start && end == r.end
}

func (u *ui) canCopyEntrySelection() bool {
	switch u.state.Section {
	case appstate.SectionTemplates:
		if !u.templatesAvailable() {
			return false
		}
	case appstate.SectionEntries, appstate.SectionRecycleBin:
	default:
		return false
	}
	return u.loadingActionLabel == "" && !u.pendingEntryTransition.pending() && !u.mainMenuOpen &&
		!u.securityDialogOpen && !u.syncDialogOpen && !u.remotePrefsDialogOpen && !u.clearPendingFocus
}

func (u *ui) entrySelectionText(request entrySelectionCopy) string {
	if !request.matchesCurrentSelection(u) || !u.canCopyEntrySelection() {
		return ""
	}
	if request.section == appstate.SectionTemplates {
		if _, ok := u.templateActionItem(request.template); !ok {
			return ""
		}
	}
	sess := u.entrySelectionSession()
	if sess == nil || sess != request.session {
		return ""
	}
	model, err := sess.Current()
	if err != nil {
		return ""
	}
	editor := request.editor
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
	item := u.currentEntryForSelection(model)
	if item == nil || !editor.ReadOnly {
		return false
	}
	text := editor.Text()
	switch editor {
	case &u.detailTitle:
		return text == item.Title
	case &u.detailPath:
		// Metadata shows the selected UI projection, not the storage path.
		displayed, ok := u.selectedEntry()
		return ok && text == u.detailEntryPath(displayed)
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
	return u.customSelectionMatchesView(editor, item)
}

func (u *ui) currentEntryForSelection(model vault.Model) *vault.Entry {
	var entries []vault.Entry
	switch u.state.Section {
	case appstate.SectionEntries:
		entries = model.Entries
	case appstate.SectionTemplates:
		if !u.templatesAvailable() {
			return nil
		}
		entries = model.Templates
	case appstate.SectionRecycleBin:
		entries = model.RecycleBin
	default:
		return nil
	}
	return uniqueEntryByID(entries, u.state.SelectedEntryID)
}

func uniqueEntryByID(entries []vault.Entry, id string) *vault.Entry {
	if id == "" {
		return nil
	}
	var item *vault.Entry
	for i := range entries {
		if entries[i].ID == id {
			if item != nil {
				return nil
			}
			item = &entries[i]
		}
	}
	return item
}

func (u *ui) customSelectionMatchesView(editor *widget.Editor, item *vault.Entry) bool {
	for key, fieldEditor := range u.detailCustomFields {
		if editor == fieldEditor {
			value, ok := item.Fields[key]
			return ok && u.revealedCustomFields[key] && editor.Text() == value
		}
	}
	return false
}

func (u *ui) recordEntryEditorLayout(editor *widget.Editor, dims layout.Dimensions) layout.Dimensions {
	if u.entryCopyAwaitingLayout == editor && dims.Size.X > 0 && dims.Size.Y > 0 {
		u.entryCopyAwaitingLayout = nil
	}
	return dims
}

func (u *ui) consumeEntrySelectionCopy(gtx layout.Context, request entrySelectionCopy) {
	if request.editor == nil || !gtx.FocusedForAction(request.editor) ||
		(u.pendingFocusEditor != nil && u.pendingFocusEditor != request.editor) {
		return
	}
	text := u.entrySelectionText(request)
	if text == "" {
		return
	}
	if u.clipboardWriter == nil {
		if request.section == appstate.SectionTemplates {
			// Desktop normally uses Gio's clipboard for selection shortcuts.
			gtx.Execute(gioclipboard.WriteCmd{
				Type: "application/text", Data: io.NopCloser(strings.NewReader(text)), Sensitive: true,
			})
		}
		return
	}
	u.runAction("copy text selection", func() error {
		if err := u.clipboardWriter.WriteText(text); err != nil {
			return clipboard.ErrWriteFailed
		}
		return nil
	})
	gtx.Execute(op.InvalidateCmd{})
}
