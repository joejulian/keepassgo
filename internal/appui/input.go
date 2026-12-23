package appui

import (
	"fmt"
	"strconv"
	"strings"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/appstate"
	editormodel "git.julianfamily.org/keepassgo/internal/appui/editor"
	"git.julianfamily.org/keepassgo/internal/clipboard"
)

type focusID string

type detailField = editormodel.Field

const (
	focusSearch              focusID = "search"
	focusKeepEditingEntry    focusID = "entry-confirmation:keep-editing"
	focusDiscardEntryChanges focusID = "entry-confirmation:discard"
	focusSaveEntryChanges    focusID = "entry-confirmation:save"

	detailFieldID              = editormodel.FieldID
	detailFieldTitle           = editormodel.FieldTitle
	detailFieldUsername        = editormodel.FieldUsername
	detailFieldPassword        = editormodel.FieldPassword
	detailFieldURL             = editormodel.FieldURL
	detailFieldPath            = editormodel.FieldPath
	detailFieldTags            = editormodel.FieldTags
	detailFieldPasswordProfile = editormodel.FieldPasswordProfile
	detailFieldNotes           = editormodel.FieldNotes
	detailFieldFields          = editormodel.FieldFields
	detailFieldHistoryIndex    = editormodel.FieldHistoryIndex
)

const (
	shortcutSearch       = "search"
	shortcutSave         = "save"
	shortcutLock         = "lock"
	shortcutNewEntry     = "new-entry"
	shortcutCopyUser     = "copy-user"
	shortcutCopyPassword = "copy-password"
	shortcutCopyURL      = "copy-url"
)

func breadcrumbFocusID(index int) focusID {
	return focusID(fmt.Sprintf("breadcrumb:%d", index))
}

func listFocusID(index int) focusID {
	return focusID(fmt.Sprintf("list:%d", index))
}

func detailFocusID(field detailField) focusID {
	return focusID("detail:" + string(field))
}

func (u *ui) processShortcuts(gtx layout.Context, skipCredentialReturn bool) {
	event.Op(gtx.Ops, u)
	for {
		ev, ok := gtx.Event(
			key.Filter{Name: "F", Required: key.ModShortcut},
			key.Filter{Name: "S", Required: key.ModShortcut},
			key.Filter{Name: "L", Required: key.ModShortcut},
			key.Filter{Name: "N", Required: key.ModShortcut},
			key.Filter{Name: "U", Required: key.ModShortcut},
			key.Filter{Name: "P", Required: key.ModShortcut},
			key.Filter{Name: "O", Required: key.ModShortcut},
			key.Filter{Name: key.NameTab, Optional: key.ModShift},
			key.Filter{Name: key.NameLeftArrow},
			key.Filter{Name: key.NameRightArrow},
			key.Filter{Name: key.NameUpArrow},
			key.Filter{Name: key.NameDownArrow},
			key.Filter{Name: key.NameReturn},
			key.Filter{Name: key.NameBack},
			key.Filter{Name: key.NameEscape},
		)
		if !ok {
			break
		}

		ke, ok := ev.(key.Event)
		if !ok || ke.State != key.Press {
			continue
		}
		if skipCredentialReturn && ke.Name == key.NameReturn {
			continue
		}
		u.noteMobileActivity()

		handled := u.handleKeyPress(ke.Name, ke.Modifiers)
		if ke.Name == key.NameReturn && u.credentialEditorsRetired {
			skipCredentialReturn = true
		}
		if !handled && (ke.Name == key.NameBack || ke.Name == key.NameEscape) {
			_ = u.handlePhoneBack()
		}
	}
}

func (u *ui) handleLifecyclePathInput(gtx layout.Context) bool {
	if !u.shouldShowLifecycleSetup() && !u.isVaultLocked() {
		return false
	}
	// Preserve desktop Return on a path field, but only dispatch it after
	// checking whether edits or selections invalidated the credential draft.
	pressedReturn := false
	for {
		ev, ok := gtx.Event(
			key.Filter{Focus: &u.vaultPath, Name: key.NameReturn},
			key.Filter{Focus: &u.keyFilePath, Name: key.NameReturn},
		)
		if !ok {
			break
		}
		if ke, ok := ev.(key.Event); ok && ke.State == key.Press {
			pressedReturn = true
		}
	}
	u.changeLifecycleTarget(func() {
		if u.shouldShowLifecycleSetup() && u.showLocalVaultChooser() {
			drainEditorInput(gtx, &u.vaultPath)
		}
		drainEditorInput(gtx, &u.keyFilePath)
	})
	return pressedReturn
}

func drainEditorInput(gtx layout.Context, editor *widget.Editor) {
	for {
		if _, ok := editor.Update(gtx); !ok {
			return
		}
	}
}

// Drain focused credential editor events before global shortcuts or layout can
// consume them. Android's keyboard action is an editor-scoped Enter.
func (u *ui) handleVaultCredentialSubmit(gtx layout.Context) bool {
	busy := u.loadingMessage != "" || u.pendingEntryTransition.pending()
	switch {
	case u.quickUnlockSuffix != nil && u.isVaultLocked() && u.quickUnlockSuffixAvailable() && gtx.Focused(u.quickUnlockSuffix):
		if submit, ok := firstCredentialSubmit(gtx, u.quickUnlockSuffix); ok {
			if !busy {
				u.noteMobileActivity()
				u.runAction("quick unlock", func() error { return u.quickUnlockWithSuffix(submit.Text) })
			}
			return true
		}
	case u.masterPassword != nil && (u.isVaultLocked() || u.shouldShowLifecycleSetup()) && gtx.Focused(u.masterPassword):
		u.prepareMasterPasswordInput(gtx)
		if submit, ok := firstCredentialSubmit(gtx, u.masterPassword); ok {
			if !busy {
				u.noteMobileActivity()
				u.submitMasterPassword(submit.Text)
			}
			return true
		}
	}
	return false
}

func (u *ui) setMasterPasswordRevealed(revealed bool) {
	u.showMasterPassword = revealed
	u.syncMasterPasswordEditor()
}

func (u *ui) syncMasterPasswordEditor() {
	if u.masterPassword == nil {
		u.masterPassword = new(widget.Editor)
	}
	if u.toggleMasterPassword == nil {
		u.toggleMasterPassword = new(widget.Clickable)
	}
	ed := u.masterPassword
	ed.SingleLine = true
	ed.Submit = true
	ed.Sensitive = true
	ed.InputHint = key.HintPassword
	// Editor.Update can shape text before Layout. Keep the mask installed
	// between frames, including when starting from a zero-value editor.
	ed.Mask = '•'
	if u.showMasterPassword {
		ed.Mask = 0
	}
}

func (u *ui) prepareMasterPasswordInput(gtx layout.Context) {
	u.syncMasterPasswordEditor()
	// Gio's Sensitive flag does not block desktop clipboard shortcuts on a
	// revealed editor. Master password reveal is visual only.
	for {
		_, ok := gtx.Event(
			key.Filter{Focus: u.masterPassword, Name: "C", Required: key.ModShortcut},
			key.Filter{Focus: u.masterPassword, Name: "X", Required: key.ModShortcut},
		)
		if !ok {
			return
		}
	}
}

// clearMasterPassword retires the Gio event tag and drops its undo history.
func (u *ui) clearMasterPassword() {
	u.credentialEditorsRetired = true
	if u.masterPassword != nil {
		*u.masterPassword = widget.Editor{}
	}
	u.masterPassword = nil
	// A release from an earlier press must not reveal the replacement editor.
	u.toggleMasterPassword = nil
	u.setMasterPasswordRevealed(false)
}

func (u *ui) resetQuickUnlockSuffix() {
	if u.quickUnlockSuffix != nil {
		u.credentialEditorsRetired = true
		*u.quickUnlockSuffix = widget.Editor{}
	}
	u.quickUnlockSuffix = &widget.Editor{
		SingleLine: true, Submit: true, Sensitive: true, Mask: '•', InputHint: key.HintPassword, MaxLen: 3,
	}
}

func (u *ui) retireVaultCredentials() {
	u.clearMasterPassword()
	u.resetQuickUnlockSuffix()
	u.requestMasterPassFocus = false
	u.requestQuickUnlockFocus = false
}

// Stop at the accepted submit. Later queued input belongs to the retiring tag.
func firstCredentialSubmit(gtx layout.Context, editor *widget.Editor) (widget.SubmitEvent, bool) {
	for {
		ev, ok := editor.Update(gtx)
		if !ok {
			return widget.SubmitEvent{}, false
		}
		if submit, ok := ev.(widget.SubmitEvent); ok {
			return submit, true
		}
	}
}

func (u *ui) submitMasterPassword(password string) {
	if u.loadingMessage != "" {
		return
	}
	switch {
	case u.isVaultLocked():
		u.startUnlockWithPassword(password)
	case u.shouldOpenLifecycleRemote():
		u.startOpenRemoteWithPassword(password)
	default:
		u.startOpenVaultWithPassword(password)
	}
}

func (u *ui) shouldOpenLifecycleRemote() bool {
	// An available local path wins, even on the chooser reached from a remote vault.
	if u.lifecycleMode != "remote" || strings.TrimSpace(u.vaultPath.Text()) != "" {
		return false
	}
	return u.hasSelectedRemoteTarget() ||
		(strings.TrimSpace(u.remoteBaseURL.Text()) != "" && strings.TrimSpace(u.remotePath.Text()) != "")
}

func (u *ui) performShortcut(name string) error {
	switch name {
	case shortcutSearch:
		u.setKeyboardFocus(focusSearch)
		return nil
	case shortcutSave:
		if u.editingEntry {
			if u.pendingEntryTransition.pending() {
				u.saveEntryAndContinue()
				return nil
			}
			if u.state.Section == appstate.SectionTemplates {
				return u.saveTemplateAction()
			}
			return u.saveEntryAction()
		}
		return u.saveAction()
	case shortcutLock:
		return u.lockAction()
	case shortcutNewEntry:
		u.requestEntryTransition(entryTransition{kind: entryTransitionNew})
		return nil
	case shortcutCopyUser:
		return u.copySelectedFieldAction(clipboard.TargetUsername)
	case shortcutCopyPassword:
		return u.copySelectedFieldAction(clipboard.TargetPassword)
	case shortcutCopyURL:
		return u.copySelectedFieldAction(clipboard.TargetURL)
	default:
		return nil
	}
}

func (u *ui) handleKeyPress(name key.Name, modifiers key.Modifiers) bool {
	if u.pendingEntryTransition.pending() && u.handleEntryTransitionKey(name) {
		return true
	}
	if u.handleShortcutKey(name, modifiers) {
		return true
	}
	if u.isVaultLocked() && name == key.NameReturn {
		if u.quickUnlockSuffixAvailable() {
			u.runAction("quick unlock", u.quickUnlockWithSuffixAction)
			return true
		}
		u.submitMasterPassword(u.masterPassword.Text())
		return true
	}
	if u.shouldShowLifecycleSetup() && name == key.NameReturn {
		u.submitMasterPassword(u.masterPassword.Text())
		return true
	}

	switch name {
	case key.NameTab:
		delta := 1
		if modifiers.Contain(key.ModShift) {
			delta = -1
		}
		u.moveKeyboardFocus(delta)
		return true
	case key.NameLeftArrow, key.NameRightArrow, key.NameUpArrow, key.NameDownArrow, key.NameReturn:
		return u.handleFocusedKey(name)
	default:
		return false
	}
}

func (u *ui) handleEntryTransitionKey(name key.Name) bool {
	switch name {
	case key.NameBack, key.NameEscape:
		u.cancelPendingEntryTransition()
		return true
	case key.NameReturn:
		switch u.keyboardFocus {
		case focusSaveEntryChanges:
			u.saveEntryAndContinue()
		case focusDiscardEntryChanges:
			u.confirmPendingEntryTransition()
		default:
			u.cancelPendingEntryTransition()
		}
		return true
	default:
		return false
	}
}

func (u *ui) moveKeyboardFocus(delta int) {
	order := u.focusOrder()
	if len(order) == 0 {
		return
	}

	current := canonicalFocusID(u.keyboardFocus)
	index := 0
	for i, item := range order {
		if canonicalFocusID(item) == current {
			index = i
			break
		}
	}

	index += delta
	if index < 0 {
		index = len(order) - 1
	}
	if index >= len(order) {
		index = 0
	}
	u.setKeyboardFocus(order[index])
}

func (u *ui) focusOrder() []focusID {
	if u.pendingEntryTransition.pending() {
		return []focusID{focusKeepEditingEntry, focusDiscardEntryChanges, focusSaveEntryChanges}
	}
	if u.isVaultLocked() {
		return []focusID{detailFocusID(detailFieldPassword)}
	}
	order := []focusID{focusSearch}
	if u.state.Section != appstate.SectionRecycleBin {
		order = append(order, breadcrumbFocusID(0))
	}
	if len(u.visible) > 0 {
		order = append(order, listFocusID(u.focusedListIndexOrZero()))
	}
	order = append(order, detailFocusID(u.focusedDetailFieldOrDefault()))
	return order
}

func (u *ui) setKeyboardFocus(id focusID) {
	u.keyboardFocus = id
	if strings.HasPrefix(string(id), "list:") {
		u.focusListIndex(focusIndex(id))
	}
	if editor := u.editorForFocusID(id); editor != nil {
		u.requestFocus(editor)
	} else {
		u.requestFocusClear()
	}
}

// editorForFocusID resolves a focusID to the *widget.Editor it visually
// highlights via isFocused, if any. Moving u.keyboardFocus only changes that
// cosmetic highlight; this is what lets setKeyboardFocus also ask gioui for
// the matching real keyboard focus, so typing and paste land on the field
// that looks focused instead of whatever editor held real focus before.
func (u *ui) editorForFocusID(id focusID) *widget.Editor {
	switch {
	case id == focusSearch:
		return &u.search
	case strings.HasPrefix(string(id), "detail:"):
		return u.detailFieldEditor(strings.TrimPrefix(string(id), "detail:"))
	default:
		return nil
	}
}

func (u *ui) detailFieldEditor(name string) *widget.Editor {
	switch detailField(name) {
	case detailFieldTitle:
		return &u.entryTitle
	case detailFieldUsername:
		return &u.entryUsername
	case detailFieldPassword:
		return &u.entryPassword
	case detailFieldURL:
		return &u.entryURL
	case detailFieldPath:
		return &u.entryPath
	case detailFieldTags:
		return &u.entryTags
	case detailFieldPasswordProfile:
		return &u.passwordProfile
	case detailFieldNotes:
		return &u.entryNotes
	case detailFieldHistoryIndex:
		return &u.historyIndex
	default:
		return nil
	}
}

// requestFocus asks the next frame to give editor real keyboard focus. See
// requestEditorFocusIfPending in frame.go for where the request is fulfilled.
func (u *ui) requestFocus(editor *widget.Editor) {
	u.pendingFocusEditor = editor
	u.clearPendingFocus = false
}

// requestFocusClear asks the next frame to drop real keyboard focus entirely,
// for a navigation target with no editable field of its own (a breadcrumb, a
// list row, a dialog with no obvious first field). Landing nowhere is safer
// than silently landing on whatever editor held focus before.
func (u *ui) requestFocusClear() {
	u.pendingFocusEditor = nil
	u.clearPendingFocus = true
}

func (u *ui) handleFocusedKey(name key.Name) bool {
	switch {
	case u.keyboardFocus == focusSearch:
		if name == key.NameDownArrow && len(u.visible) > 0 {
			u.setKeyboardFocus(listFocusID(u.focusedListIndexOrZero()))
			return true
		}
	case strings.HasPrefix(string(u.keyboardFocus), "breadcrumb:"):
		return u.handleBreadcrumbKey(name)
	case strings.HasPrefix(string(u.keyboardFocus), "list:"):
		return u.handleListKey(name)
	case strings.HasPrefix(string(u.keyboardFocus), "detail:"):
		return u.handleDetailKey(name)
	}
	return false
}

func (u *ui) handleBreadcrumbKey(name key.Name) bool {
	crumbs := u.breadcrumbLabels()
	if len(crumbs) == 0 {
		return false
	}

	index := focusIndex(u.keyboardFocus)
	switch name {
	case key.NameLeftArrow:
		if index > 0 {
			u.setKeyboardFocus(breadcrumbFocusID(index - 1))
		}
		return true
	case key.NameRightArrow:
		if index < len(crumbs)-1 {
			u.setKeyboardFocus(breadcrumbFocusID(index + 1))
		}
		return true
	case key.NameDownArrow:
		if len(u.visible) > 0 {
			u.setKeyboardFocus(listFocusID(u.focusedListIndexOrZero()))
		}
		return true
	case key.NameReturn:
		u.activateBreadcrumb(index)
		return true
	default:
		return false
	}
}

func (u *ui) handleListKey(name key.Name) bool {
	if len(u.visible) == 0 {
		return false
	}

	index := focusIndex(u.keyboardFocus)
	switch name {
	case key.NameUpArrow:
		if index > 0 {
			u.setKeyboardFocus(listFocusID(index - 1))
		}
		return true
	case key.NameDownArrow:
		if index < len(u.visible)-1 {
			u.setKeyboardFocus(listFocusID(index + 1))
		}
		return true
	case key.NameLeftArrow:
		u.setKeyboardFocus(breadcrumbFocusID(len(u.breadcrumbLabels()) - 1))
		return true
	case key.NameRightArrow, key.NameReturn:
		u.setKeyboardFocus(detailFocusID(u.focusedDetailFieldOrDefault()))
		return true
	default:
		return false
	}
}

func (u *ui) handleDetailKey(name key.Name) bool {
	fields := detailFocusOrder()
	index := u.focusedDetailIndex()

	switch name {
	case key.NameUpArrow:
		if index > 0 {
			u.setKeyboardFocus(detailFocusID(fields[index-1]))
		}
		return true
	case key.NameDownArrow:
		if index < len(fields)-1 {
			u.setKeyboardFocus(detailFocusID(fields[index+1]))
		}
		return true
	case key.NameLeftArrow:
		if len(u.visible) > 0 {
			u.setKeyboardFocus(listFocusID(u.focusedListIndexOrZero()))
		}
		return true
	default:
		return false
	}
}

func (u *ui) handleShortcutKey(name key.Name, modifiers key.Modifiers) bool {
	if !modifiers.Contain(key.ModShortcut) {
		return false
	}

	switch name {
	case "F":
		_ = u.performShortcut(shortcutSearch)
	case "S":
		if u.editingEntry {
			u.saveEntryAndContinue()
			if !u.editingEntry && u.loadingMessage == "" &&
				u.selectedVaultRemoteSyncMode == appstate.SyncModeAutomaticOnOpenSave {
				u.runAction("save vault", u.saveAction)
			}
		} else {
			u.runAction("save vault", u.saveAction)
		}
	case "L":
		_ = u.performShortcut(shortcutLock)
	case "N":
		_ = u.performShortcut(shortcutNewEntry)
	case "U":
		_ = u.performShortcut(shortcutCopyUser)
	case "P":
		_ = u.performShortcut(shortcutCopyPassword)
	case "O":
		_ = u.performShortcut(shortcutCopyURL)
	default:
		return false
	}

	return true
}

func (u *ui) activateBreadcrumb(index int) {
	var path []string
	if index <= 0 {
		path = nil
	} else {
		crumbs := u.breadcrumbLabels()
		path = append([]string{}, crumbs[1:index+1]...)
	}
	if !u.setCurrentPath(path) {
		return
	}
	if index >= len(u.breadcrumbLabels()) {
		index = len(u.breadcrumbLabels()) - 1
	}
	if index < 0 {
		index = 0
	}
	u.setKeyboardFocus(breadcrumbFocusID(index))
}

func (u *ui) breadcrumbLabels() []string {
	if u.state.Section == appstate.SectionRecycleBin {
		return nil
	}

	labels := append([]string{"Vault"}, u.state.CurrentPath...)
	if u.state.Section == appstate.SectionTemplates {
		labels = append([]string{"Templates"}, u.state.CurrentPath...)
	}
	return labels
}

func (u *ui) focusListIndex(index int) {
	if len(u.visible) == 0 {
		return
	}
	if index < 0 {
		index = 0
	}
	if index >= len(u.visible) {
		index = len(u.visible) - 1
	}

	u.keyboardFocus = listFocusID(index)
	targetID := u.visible[index].ID
	if targetID == u.state.SelectedEntryID {
		return
	}
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: targetID})
}

func (u *ui) focusedListIndexOrZero() int {
	if strings.HasPrefix(string(u.keyboardFocus), "list:") {
		index := focusIndex(u.keyboardFocus)
		if index >= 0 && index < len(u.visible) {
			return index
		}
	}

	for i, item := range u.visible {
		if item.ID == u.state.SelectedEntryID {
			return i
		}
	}

	return 0
}

func (u *ui) focusedDetailFieldOrDefault() detailField {
	if strings.HasPrefix(string(u.keyboardFocus), "detail:") {
		name := strings.TrimPrefix(string(u.keyboardFocus), "detail:")
		for _, field := range detailFocusOrder() {
			if string(field) == name {
				return field
			}
		}
	}

	return detailFieldTitle
}

func (u *ui) focusedDetailIndex() int {
	current := u.focusedDetailFieldOrDefault()
	for i, field := range detailFocusOrder() {
		if field == current {
			return i
		}
	}
	return 0
}

func detailFocusOrder() []detailField {
	return editormodel.FocusOrder()
}

func canonicalFocusID(id focusID) focusID {
	switch {
	case strings.HasPrefix(string(id), "breadcrumb:"):
		return breadcrumbFocusID(0)
	case strings.HasPrefix(string(id), "list:"):
		return listFocusID(0)
	case strings.HasPrefix(string(id), "detail:"):
		return detailFocusID(detailFieldTitle)
	default:
		return id
	}
}

func focusIndex(id focusID) int {
	_, value, ok := strings.Cut(string(id), ":")
	if !ok {
		return 0
	}

	index, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return index
}
