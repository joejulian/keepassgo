package appui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gioui.org/layout"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

var pendingSharedLookupURLPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

// finishOpeningVault runs the bookkeeping every create/open/unlock
// completion path needs once the vault is current: leave edit mode,
// repair any empty or duplicate entry ID from an imported or older vault, and
// refresh the visible entry list.
func (u *ui) finishOpeningVault() error {
	u.resetSyncLocalDocument()
	u.editingEntry = false
	u.clearPendingEntryTransition()
	u.rotateEntryEditors()
	if err := u.state.RepairEntryIDs(); err != nil {
		return err
	}
	u.filter()
	u.populateEntryEditors()
	u.beginMobileSession()
	u.refreshMobileAutofillAfterUnlock()
	return nil
}

func (u *ui) createVaultAction() error {
	key, err := u.currentMasterKey()
	defer u.clearMasterPassword()
	if err != nil {
		return err
	}
	if err := u.state.ConfigureSecurity(vault.SecuritySettings{
		Cipher: strings.TrimSpace(u.securityCipher.Text()),
		KDF:    strings.TrimSpace(u.securityKDF.Text()),
	}); err != nil {
		return err
	}
	if err := u.state.CreateVault(key); err != nil {
		return err
	}
	if u.lifecycleMode == "local" {
		u.selectedVaultRemoteProfileID = ""
		u.selectedVaultRemoteCredentialEntryID = ""
		u.selectedVaultRemoteSyncMode = appstate.SyncModeManual
		u.remoteBaseURL.SetText("")
		u.remotePath.SetText("")
		u.remoteUsername.SetText("")
		u.remotePassword.SetText("")
		if err := u.state.SaveAs(u.saveAsTargetPath()); err != nil {
			return err
		}
		u.setSelectedVaultPath(u.saveAsTargetPath())
		u.noteRecentVault(u.saveAsTargetPath())
	}
	u.resetPasswordPeek()
	u.adoptStateCurrentPath()
	u.loadSecuritySettingsFromSession()
	return u.finishOpeningVault()
}

func (u *ui) openVaultAction() error {
	key, err := u.currentMasterKey()
	defer u.clearMasterPassword()
	if err != nil {
		return err
	}
	path := strings.TrimSpace(u.vaultPath.Text())
	if path == "" {
		return errors.New(errVaultPathRequired)
	}
	if err := u.state.OpenVault(path, key); err != nil {
		return err
	}
	u.setSelectedVaultPath(path)
	u.noteRecentVault(path)
	u.resetPasswordPeek()
	u.adoptStateCurrentPath()
	u.restoreRecentVaultGroup(path)
	u.syncSavedRemoteBindingSelection()
	if err := u.synchronizeSelectedRemoteBindingOnOpen(); err != nil {
		u.showStatusMessage("Remote sync on open failed: " + err.Error())
	}
	u.loadSecuritySettingsFromSession()
	if err := u.finishOpeningVault(); err != nil {
		return err
	}
	u.applyPendingSharedLookup()
	u.applyPendingLifecycleOpenIntent()
	return nil
}

func (u *ui) startOpenVaultAction() {
	manager, ok := u.state.Session.(*session.Manager)
	if !ok {
		u.runAction("open vault", u.openVaultAction)
		return
	}
	key, err := u.currentMasterKey()
	u.clearMasterPassword()
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("open vault", err)
		u.requestMasterPassFocus = true
		return
	}
	path := strings.TrimSpace(u.vaultPath.Text())
	if path == "" {
		u.state.ErrorMessage = u.describeActionError("open vault", errors.New(errVaultPathRequired))
		u.requestMasterPassFocus = true
		return
	}
	u.lastLifecycleAction = "open vault"
	u.runBackgroundAction("open vault", func() (func() error, error) {
		prepared, err := session.PrepareLocalOpen(path, key)
		if err != nil {
			return nil, err
		}
		return func() error {
			manager.ApplyPreparedLocalOpen(prepared)
			u.setSelectedVaultPath(path)
			u.consumeSessionWarning()
			u.noteRecentVault(path)
			u.resetPasswordPeek()
			u.adoptStateCurrentPath()
			u.restoreRecentVaultGroup(path)
			u.syncSavedRemoteBindingSelection()
			if err := u.synchronizeSelectedRemoteBindingOnOpen(); err != nil {
				u.showStatusMessage("Remote sync on open failed: " + err.Error())
			}
			u.loadSecuritySettingsFromSession()
			if err := u.finishOpeningVault(); err != nil {
				return err
			}
			u.applyPendingSharedLookup()
			u.applyPendingLifecycleOpenIntent()
			return nil
		}, nil
	})
}

func (u *ui) shouldShowLifecycleRemoteSyncAction() bool {
	return strings.TrimSpace(u.vaultPath.Text()) != ""
}

func (u *ui) lifecycleRemoteSyncActionLabel() string {
	path := strings.TrimSpace(u.vaultPath.Text())
	if path == "" {
		return "Open Vault And Set Up Remote Sync"
	}
	if hasBoundRecentRemote(u.recentRemotes, path) {
		return "Open Vault And Open Remote Sync Settings"
	}
	return "Open Vault And Set Up Remote Sync"
}

func (u *ui) beginLifecycleRemoteSyncOpen() {
	path := strings.TrimSpace(u.vaultPath.Text())
	switch {
	case path == "":
		u.pendingLifecycleOpenIntent = lifecycleOpenIntentNone
	case hasBoundRecentRemote(u.recentRemotes, path):
		u.pendingLifecycleOpenIntent = lifecycleOpenIntentRemoteSyncSettings
	default:
		u.pendingLifecycleOpenIntent = lifecycleOpenIntentRemoteSyncSetup
	}
	u.startOpenVaultAction()
}

func (u *ui) applyPendingLifecycleOpenIntent() {
	intent := u.pendingLifecycleOpenIntent
	u.pendingLifecycleOpenIntent = lifecycleOpenIntentNone
	switch intent {
	case lifecycleOpenIntentRemoteSyncSetup, lifecycleOpenIntentRemoteSyncSettings:
		u.openRemoteSyncSetupDialog()
	}
}

func (u *ui) saveAction() error {
	if u.hasUnsavedEntryChanges() {
		return errors.New("save the entry draft before saving the vault")
	}
	if err := u.state.Save(); err != nil {
		return err
	}
	if err := u.synchronizeSelectedRemoteBindingOnSave(); err != nil {
		return err
	}
	u.filter()
	return nil
}

func (u *ui) saveAsAction() error {
	if u.hasUnsavedEntryChanges() {
		return errors.New("save the entry draft before saving a copy of the vault")
	}
	path := u.saveAsTargetPath()
	if err := u.state.SaveAs(path); err != nil {
		return err
	}
	u.resetSyncLocalDocument()
	u.setSelectedVaultPath(path)
	u.noteRecentVault(path)
	u.filter()
	return nil
}

func (u *ui) openRemoteAction() error {
	key, err := u.currentMasterKey()
	defer u.clearMasterPassword()
	if err != nil {
		return err
	}
	if binding, resolved, ok, err := u.bootstrapSelectedVaultRemoteBinding(key); err != nil {
		return err
	} else if ok {
		if err := u.state.OpenBoundRemoteVault(binding, key); err != nil {
			return err
		}
		u.remoteBaseURL.SetText(resolved.Profile.BaseURL)
		u.remotePath.SetText(resolved.Profile.Path)
		u.noteRecentRemote(resolved.Profile.BaseURL, resolved.Profile.Path)
		u.resetPasswordPeek()
		u.restoreRecentRemoteGroup(resolved.Profile.BaseURL, resolved.Profile.Path)
		u.loadSecuritySettingsFromSession()
		return u.finishOpeningVault()
	}
	client := webdav.Client{
		BaseURL:  strings.TrimSpace(u.remoteBaseURL.Text()),
		Username: strings.TrimSpace(u.remoteUsername.Text()),
		Password: u.remotePassword.Text(),
	}
	if err := u.state.OpenRemoteVault(client, strings.TrimSpace(u.remotePath.Text()), key); err != nil {
		return err
	}
	if err := u.materializeCurrentRemoteCache(); err != nil {
		return err
	}
	u.noteRecentRemote(
		strings.TrimSpace(u.remoteBaseURL.Text()),
		strings.TrimSpace(u.remotePath.Text()),
	)
	u.resetPasswordPeek()
	u.restoreRecentRemoteGroup(strings.TrimSpace(u.remoteBaseURL.Text()), strings.TrimSpace(u.remotePath.Text()))
	u.loadSecuritySettingsFromSession()
	return u.finishOpeningVault()
}

func (u *ui) startOpenRemoteAction() {
	manager, ok := u.state.Session.(*session.Manager)
	if !ok {
		u.runAction("open remote vault", u.openRemoteAction)
		return
	}
	key, err := u.currentMasterKey()
	u.clearMasterPassword()
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("open remote vault", err)
		u.requestMasterPassFocus = true
		return
	}
	client := webdav.Client{
		BaseURL:  strings.TrimSpace(u.remoteBaseURL.Text()),
		Username: strings.TrimSpace(u.remoteUsername.Text()),
		Password: u.remotePassword.Text(),
	}
	remotePath := strings.TrimSpace(u.remotePath.Text())
	u.lastLifecycleAction = "open remote vault"
	u.runBackgroundAction("open remote vault", func() (func() error, error) {
		binding, bindingOK := u.selectedVaultRemoteBinding()
		if bindingOK && !u.hasOpenVault() && strings.TrimSpace(binding.LocalVaultPath) != "" {
			preparedLocal, err := session.PrepareLocalOpen(binding.LocalVaultPath, key)
			if err != nil {
				return nil, err
			}
			resolved, err := binding.Resolve(preparedLocal.Model)
			if err != nil {
				return nil, err
			}
			preparedRemote, err := session.PrepareRemoteOpen(webdav.Client{
				BaseURL:  resolved.Profile.BaseURL,
				Username: resolved.Credentials.Username,
				Password: resolved.Credentials.Password,
			}, resolved.Profile.Path, key)
			if err != nil {
				return nil, err
			}
			return func() error {
				manager.ApplyPreparedLocalOpen(preparedLocal)
				u.consumeSessionWarning()
				u.setSelectedVaultPath(binding.LocalVaultPath)
				u.noteRecentVault(binding.LocalVaultPath)
				u.restoreRecentVaultGroup(binding.LocalVaultPath)
				manager.ApplyPreparedRemoteOpen(preparedRemote)
				u.consumeSessionWarning()
				u.remoteBaseURL.SetText(resolved.Profile.BaseURL)
				u.remotePath.SetText(resolved.Profile.Path)
				u.noteRecentRemote(resolved.Profile.BaseURL, resolved.Profile.Path)
				u.resetPasswordPeek()
				u.restoreRecentRemoteGroup(resolved.Profile.BaseURL, resolved.Profile.Path)
				u.loadSecuritySettingsFromSession()
				return u.finishOpeningVault()
			}, nil
		}
		if u.hasOpenVault() {
			if _, resolved, ok, err := u.resolvedSelectedVaultRemoteBinding(); err != nil {
				return nil, err
			} else if ok {
				client = webdav.Client{
					BaseURL:  resolved.Profile.BaseURL,
					Username: resolved.Credentials.Username,
					Password: resolved.Credentials.Password,
				}
				remotePath = resolved.Profile.Path
				u.remoteBaseURL.SetText(resolved.Profile.BaseURL)
				u.remotePath.SetText(resolved.Profile.Path)
			}
		}
		prepared, err := session.PrepareRemoteOpen(client, remotePath, key)
		if err != nil {
			return nil, err
		}
		return func() error {
			manager.ApplyPreparedRemoteOpen(prepared)
			u.consumeSessionWarning()
			if err := u.materializeCurrentRemoteCache(); err != nil {
				return err
			}
			u.noteRecentRemote(
				strings.TrimSpace(u.remoteBaseURL.Text()),
				remotePath,
			)
			u.resetPasswordPeek()
			u.restoreRecentRemoteGroup(strings.TrimSpace(u.remoteBaseURL.Text()), remotePath)
			u.loadSecuritySettingsFromSession()
			if err := u.finishOpeningVault(); err != nil {
				return err
			}
			return nil
		}, nil
	})
}

func (u *ui) lockAction() error {
	u.clearMasterPassword()
	if err := u.state.Lock(); err != nil {
		return err
	}
	u.stopMobileSession()
	// Lock is never blocked by an unsaved draft. Security takes precedence;
	// locking explicitly discards editor-only changes and pending navigation.
	u.prepareLockedUI()
	return nil
}

func (u *ui) unlockAction() error {
	key, err := u.currentMasterKey()
	defer u.clearMasterPassword()
	if err != nil {
		return err
	}
	if err := u.state.Unlock(key); err != nil {
		return err
	}
	u.resetPasswordPeek()
	u.adoptStateCurrentPath()
	u.loadSecuritySettingsFromSession()
	return u.finishOpeningVault()
}

func (u *ui) startUnlockAction() {
	manager, ok := u.state.Session.(*session.Manager)
	if !ok {
		u.runAction("unlock vault", u.unlockAction)
		return
	}
	key, err := u.currentMasterKey()
	u.clearMasterPassword()
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("unlock vault", err)
		u.requestMasterPassFocus = true
		return
	}
	encoded := append([]byte(nil), manager.EncodedBytes()...)
	u.runBackgroundAction("unlock vault", func() (func() error, error) {
		prepared, err := session.PrepareUnlock(encoded, key)
		if err != nil {
			return nil, err
		}
		return func() error {
			manager.ApplyPreparedUnlock(prepared)
			u.consumeSessionWarning()
			u.resetPasswordPeek()
			u.adoptStateCurrentPath()
			u.loadSecuritySettingsFromSession()
			return u.finishOpeningVault()
		}, nil
	})
}

func (u *ui) changeMasterKeyAction() error {
	key, err := u.currentMasterKey()
	defer u.clearMasterPassword()
	if err != nil {
		return err
	}
	if err := u.state.ChangeMasterKey(key); err != nil {
		return err
	}
	u.beginMobileSession()
	return nil
}

func (u *ui) loadSecuritySettingsFromSession() {
	settings, err := u.state.SecuritySettings()
	if err != nil {
		return
	}
	u.securityCipher.SetText(settings.Cipher)
	u.securityKDF.SetText(settings.KDF)
}

func (u *ui) consumeSessionWarning() {
	warningSession, ok := u.state.Session.(appstate.WarningSession)
	if !ok {
		return
	}
	if warning := strings.TrimSpace(warningSession.ConsumeWarning()); warning != "" {
		u.showStatusMessage(warning)
	}
}

func (u *ui) clearMasterPassword() {
	u.masterPassword.SetText("")
}

func (u *ui) synchronizeAction() error {
	synchronizedBinding, err := u.synchronizeSelectedRemoteBinding()
	if err != nil {
		return err
	}
	if !synchronizedBinding {
		err = u.state.Synchronize()
	}
	if err != nil {
		return err
	}
	u.syncMenuOpen = false
	u.filter()
	return nil
}

func (u *ui) startSynchronizeAction() {
	if u.hasUnsavedEntryChanges() {
		u.requestEntryTransition(entryTransition{kind: entryTransitionSync})
		return
	}
	u.startSynchronize(nil)
}

func (u *ui) startSynchronizeWithDraft() {
	entry, err := u.editorEntry()
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("save entry", err)
		return
	}
	u.startSynchronize(&entry)
}

func (u *ui) startSynchronize(draft *vault.Entry) {
	liveManager, ok := u.state.Session.(*session.Manager)
	if !ok {
		if draft != nil {
			u.state.ErrorMessage = "This vault session cannot synchronize entry drafts."
			return
		}
		u.runAction("synchronize vault", u.synchronizeAction)
		return
	}
	manager := liveManager.SnapshotForSynchronization()

	var (
		binding    appstate.RemoteBinding
		resolved   appstate.ResolvedRemoteBinding
		hasBinding bool
	)
	if !u.currentSessionIsRemote() {
		var err error
		binding, resolved, hasBinding, err = u.resolvedSelectedVaultRemoteBindingForAutoSync()
		if err != nil {
			u.state.ErrorMessage = u.describeActionError("synchronize vault", err)
			return
		}
	}

	selectedID := u.state.SelectedEntryID
	if draft != nil {
		var err error
		selectedID, err = u.stageSynchronizationDraft(manager, *draft)
		if err != nil {
			u.state.ErrorMessage = u.describeActionError("save entry", err)
			return
		}
	}
	u.runBackgroundAction("synchronize vault", func() (func() error, error) {
		var (
			prepared session.PreparedSynchronization
			err      error
		)
		if hasBinding {
			prepared, err = session.PrepareRemoteBindingSynchronization(manager, webdav.Client{
				BaseURL:  resolved.Profile.BaseURL,
				Username: resolved.Credentials.Username,
				Password: resolved.Credentials.Password,
			}, resolved.Profile.Path)
		} else {
			prepared, err = session.PrepareSynchronization(manager)
		}
		if err != nil {
			return nil, err
		}
		return func() error {
			if u.state.Session != liveManager {
				return errors.New("vault changed before synchronization finished")
			}
			liveManager.ApplyPreparedSynchronization(prepared)
			u.state.Dirty = false
			if liveManager.IsLocked() {
				return nil
			}
			if draft != nil {
				u.state.SelectedEntryID = selectedID
			}
			u.editingEntry = false
			u.clearPendingEntryTransition()
			u.filter()
			u.loadSelectedEntryIntoEditor()
			if hasBinding {
				if err := u.reapplyResolvedRemoteBinding(binding, resolved); err != nil {
					return err
				}
				u.noteRecentRemote(resolved.Profile.BaseURL, resolved.Profile.Path)
			}
			u.syncMenuOpen = false
			return nil
		}, nil
	})
}

func (u *ui) stageSynchronizationDraft(manager *session.Manager, draft vault.Entry) (string, error) {
	staged := appstate.State{Session: manager}
	template := u.state.Section == appstate.SectionTemplates
	stage := staged.StageEntry
	if template {
		stage = staged.StageTemplate
	}
	if err := stage(draft); err != nil {
		return "", err
	}
	id := staged.SelectedEntryID
	if draft.ID == "" {
		u.entryID.SetText(id)
		u.entryEditorSnapshot.ID = id
	}
	manager.ProtectSynchronizationDraft(id, template)
	return id, nil
}

func (u *ui) openAdvancedSyncDialog() {
	u.resetSyncLocalDocument()
	u.syncDialogOpen = true
	u.syncMenuOpen = false
	u.showSyncPassword = false
	u.syncDialogList.Position = layout.Position{}
	u.syncDialogPurpose = syncDialogPurposeAdvanced
	u.syncSourceMode = u.syncDefaultSourceMode
	u.syncDirection = u.syncDefaultDirection
	u.prefillSyncLocalPath(runtime.GOOS)
	u.syncSavedRemoteBindingSelection()
	u.prefillAdvancedSyncRemoteFromSavedBinding()
}

func (u *ui) openRemoteSyncSetupDialog() {
	u.resetSyncLocalDocument()
	u.syncDialogOpen = true
	u.syncMenuOpen = false
	u.showSyncPassword = false
	u.syncDialogList.Position = layout.Position{}
	u.syncDialogPurpose = syncDialogPurposeRemoteSetup
	u.syncSourceMode = syncSourceRemote
	u.syncDirection = syncDirectionPush
	u.syncSetupAutomatic.Value = true
	u.prefillSyncLocalPath(runtime.GOOS)
	u.syncSavedRemoteBindingSelection()
	u.prefillAdvancedSyncRemoteFromSavedBinding()
	if _, ok := u.selectedVaultRemoteBinding(); ok && u.selectedVaultRemoteSyncMode == appstate.SyncModeManual {
		u.syncSetupAutomatic.Value = false
	}
}

func (u *ui) prefillSyncLocalPath(goos string) {
	// On Android, the path editor is a manual push destination, never a pull source.
	if goos != "android" && strings.TrimSpace(u.syncLocalPath.Text()) == "" {
		u.syncLocalPath.SetText(strings.TrimSpace(u.vaultPath.Text()))
	}
}

const syncLocalDocumentPickerAction = "choose sync file"

func (u *ui) discardPendingSyncLocalDocumentPick() {
	if u.cancelSyncLocalDocument != nil {
		u.cancelSyncLocalDocument()
		u.cancelSyncLocalDocument = nil
	}
	if u.loadingActionLabel != syncLocalDocumentPickerAction {
		return
	}
	// The picker may still return, but its action ID no longer belongs to this dialog and choice.
	u.activeBackgroundAction = 0
	u.loadingMessage = ""
	u.loadingActionLabel = ""
}

func (u *ui) resetSyncLocalDocument() {
	u.discardPendingSyncLocalDocumentPick()
	u.syncLocalImportName = ""
	u.syncLocalImportContent = nil
}

func (u *ui) closeSyncDialog() {
	u.resetSyncLocalDocument()
	u.syncDialogOpen = false
	u.showSyncPassword = false
}

func (u *ui) setSyncDialogChoice(source syncSourceMode, direction syncDirection) {
	if u.syncSourceMode != source || u.syncDirection != direction {
		u.resetSyncLocalDocument()
	}
	u.syncSourceMode, u.syncDirection = source, direction
}

func (u *ui) changeSyncLocalDocumentView(valid bool) {
	u.resetSyncLocalDocument()
	u.chooseSyncLocalDocument = nil
	if valid {
		u.chooseSyncLocalDocument = androidSyncDocumentPicker()
	}
}

func sanitizeSyncSourceMode(mode syncSourceMode) syncSourceMode {
	switch mode {
	case syncSourceRemote:
		return syncSourceRemote
	default:
		return syncSourceLocal
	}
}

func sanitizeSyncDirection(direction syncDirection) syncDirection {
	switch direction {
	case syncDirectionPush:
		return syncDirectionPush
	default:
		return syncDirectionPull
	}
}

func (u *ui) advancedSyncAction() error {
	return u.advancedSyncActionForPlatform(runtime.GOOS)
}

func (u *ui) advancedSyncActionForPlatform(goos string) error {
	if u.hasUnsavedEntryChanges() {
		return errors.New("save or cancel the entry edit before using advanced synchronization")
	}
	var err error
	switch u.syncDirection {
	case syncDirectionPush:
		err = u.advancedSyncToAction(goos)
	default:
		err = u.advancedSyncFromAction(goos)
	}
	if err == nil && u.editingEntry {
		u.editingEntry = false
		u.clearPendingEntryTransition()
		u.loadSelectedEntryIntoEditor()
	}
	return err
}

func (u *ui) advancedSyncFromAction(goos string) error {
	switch u.syncSourceMode {
	case syncSourceRemote:
		client := webdav.Client{
			BaseURL:  strings.TrimSpace(u.syncRemoteBaseURL.Text()),
			Username: strings.TrimSpace(u.syncRemoteUsername.Text()),
			Password: u.syncRemotePassword.Text(),
		}
		if err := u.state.SynchronizeFromRemote(client, strings.TrimSpace(u.syncRemotePath.Text())); err != nil {
			return err
		}
	default:
		if goos == "android" {
			if !u.syncDialogOpen || u.syncLocalPicker(goos) != syncLocalPickerDocument || u.syncLocalImportName == "" {
				return errors.New("choose a local vault file to pull from")
			}
			if err := u.state.SynchronizeFromLocalBytes(u.syncLocalImportName, u.syncLocalImportContent); err != nil {
				return err
			}
			break
		}
		path := strings.TrimSpace(u.syncLocalPath.Text())
		if path == "" {
			return errors.New(errVaultPathRequired)
		}
		if err := u.state.SynchronizeFromLocal(path); err != nil {
			return err
		}
	}
	u.closeSyncDialog()
	u.filter()
	return nil
}

func (u *ui) startChooseSyncLocalSourceAction() {
	u.chooseSyncLocalSource(runtime.GOOS)
}

func (u *ui) chooseSyncLocalSource(goos string) {
	if !u.syncDialogOpen {
		return
	}
	chooseDocument := u.chooseSyncLocalDocument
	switch u.syncLocalPicker(goos) {
	case syncLocalPickerDesktop:
		u.runAction("choose sync path", func() error {
			path, err := pickExistingFile()
			if err != nil {
				return err
			}
			u.syncLocalPath.SetText(path)
			return nil
		})
		return
	case syncLocalPickerDocument:
		if chooseDocument == nil || strings.TrimSpace(u.loadingMessage) != "" {
			return
		}
	default:
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.cancelSyncLocalDocument = cancel
	u.runBackgroundAction(syncLocalDocumentPickerAction, func() (func() error, error) {
		defer cancel()
		file, err := chooseDocument(ctx)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		content, err := readSyncLocalDocument(ctx, file, maxSyncLocalDocumentBytes)
		if err != nil {
			return nil, err
		}
		name := pickedDocumentName(file, "selected-vault.kdbx")
		return func() error {
			u.syncLocalImportName = name
			u.syncLocalImportContent = content
			return nil
		}, nil
	})
}

type syncDocumentPicker func(context.Context) (io.ReadCloser, error)

// Bound the Android-only in-memory buffer without applying the per-attachment
// limit to a vault containing multiple attachments.
const maxSyncLocalDocumentBytes = 64 << 20

var errSyncLocalDocumentTooLarge = errors.New("selected vault exceeds the 64 MiB Android sync limit")

func readSyncLocalDocument(ctx context.Context, file io.Reader, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if cancelErr := ctx.Err(); cancelErr != nil {
		return nil, cancelErr
	}
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > limit {
		return nil, errSyncLocalDocumentTooLarge
	}
	if len(content) == 0 {
		return nil, errors.New("selected vault file is empty")
	}
	return content, nil
}

func pickedDocumentName(file io.ReadCloser, fallback string) string {
	if named, ok := file.(interface{ Name() string }); ok {
		if base := filepath.Base(strings.TrimSpace(named.Name())); base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
	}
	fallback = filepath.Base(strings.TrimSpace(fallback))
	if fallback == "" || fallback == "." || fallback == string(filepath.Separator) {
		return "selected-vault.kdbx"
	}
	return fallback
}

func (u *ui) startChooseVaultPathAction() {
	if runtime.GOOS != "android" || u.fileExplorer == nil {
		u.runAction("choose vault path", func() error {
			path, err := pickExistingFile()
			if err != nil {
				return err
			}
			u.setSelectedVaultPath(path)
			u.requestMasterPassFocus = true
			return nil
		})
		return
	}
	u.runBackgroundAction("choose vault file", func() (func() error, error) {
		file, err := u.fileExplorer.ChooseFile(".kdbx")
		if err != nil {
			return nil, err
		}
		defer file.Close()
		content, err := io.ReadAll(file)
		if err != nil {
			return nil, err
		}
		name := pickedDocumentName(file, "selected-vault.kdbx")
		return func() error {
			return u.importSharedVaultBytesAction(name, content)
		}, nil
	})
}

func (u *ui) startImportSharedVaultAction() {
	if !supportsSharedVaultImport(runtime.GOOS) || u.fileExplorer == nil {
		return
	}
	u.runBackgroundAction("import shared vault", func() (func() error, error) {
		file, err := u.fileExplorer.ChooseFile(".kdbx")
		if err != nil {
			return nil, err
		}
		defer file.Close()
		content, err := io.ReadAll(file)
		if err != nil {
			return nil, err
		}
		return func() error {
			return u.importSharedVaultBytesAction("shared-vault.kdbx", content)
		}, nil
	})
}

func (u *ui) advancedSyncToAction(goos string) error {
	switch u.syncSourceMode {
	case syncSourceRemote:
		baseURL := strings.TrimSpace(u.syncRemoteBaseURL.Text())
		remotePath := strings.TrimSpace(u.syncRemotePath.Text())
		client := webdav.Client{
			BaseURL:  baseURL,
			Username: strings.TrimSpace(u.syncRemoteUsername.Text()),
			Password: u.syncRemotePassword.Text(),
		}
		if err := u.state.SynchronizeToRemote(client, remotePath); err != nil {
			return err
		}
		if u.syncDialogPurpose == syncDialogPurposeRemoteSetup {
			if err := u.persistSyncDialogRemoteBinding(baseURL, remotePath); err != nil {
				return err
			}
			if err := u.state.AdoptRemoteTarget(client, remotePath); err != nil {
				return err
			}
			u.showStatusMessage("Remote sync is set up for this vault.")
		}
	default:
		path := strings.TrimSpace(u.syncLocalPath.Text())
		if path == "" {
			return errors.New(errVaultPathRequired)
		}
		if goos == "android" {
			if !filepath.IsAbs(path) {
				return errors.New("enter an absolute path to the destination vault")
			}
			if filepath.Clean(path) == filepath.Clean(strings.TrimSpace(u.vaultPath.Text())) {
				return errors.New("choose a destination other than the current vault")
			}
		}
		if err := u.state.SynchronizeToLocal(path); err != nil {
			return err
		}
	}
	u.closeSyncDialog()
	u.filter()
	return nil
}

func (u *ui) persistSyncDialogRemoteBinding(baseURL, remotePath string) error {
	baseURL = strings.TrimSpace(baseURL)
	remotePath = strings.TrimSpace(remotePath)
	if baseURL == "" || remotePath == "" {
		return fmt.Errorf("remote setup requires base URL and path")
	}
	input := appstate.RemoteBindingInput{
		LocalVaultPath:    strings.TrimSpace(u.vaultPath.Text()),
		RemoteProfileID:   "remote-profile-" + remoteBindingSuffix(baseURL, remotePath, strings.TrimSpace(u.syncRemoteUsername.Text())),
		RemoteProfileName: friendlyRecentRemoteLabel(recentRemoteRecord{BaseURL: baseURL, Path: remotePath}),
		BaseURL:           baseURL,
		RemotePath:        remotePath,
		CredentialEntryID: "remote-credential-" + remoteBindingSuffix(baseURL, remotePath, strings.TrimSpace(u.syncRemoteUsername.Text())),
		CredentialTitle: "WebDAV Sign-In" + func() string {
			if user := strings.TrimSpace(u.syncRemoteUsername.Text()); user != "" {
				return " · " + user
			}
			return ""
		}(),
		Username:       strings.TrimSpace(u.syncRemoteUsername.Text()),
		Password:       u.syncRemotePassword.Text(),
		CredentialPath: append([]string(nil), u.currentPath...),
		SyncMode:       u.syncSetupMode(),
	}
	binding, err := u.state.ConfigureRemoteBinding(input)
	if err != nil {
		return err
	}
	if err := u.state.Save(); err != nil {
		return err
	}
	u.selectedVaultRemoteProfileID = binding.RemoteProfileID
	u.selectedVaultRemoteCredentialEntryID = binding.CredentialEntryID
	u.selectedVaultRemoteSyncMode = binding.SyncMode
	u.remoteBaseURL.SetText(baseURL)
	u.remotePath.SetText(remotePath)
	u.remoteUsername.SetText(strings.TrimSpace(u.syncRemoteUsername.Text()))
	u.remotePassword.SetText(u.syncRemotePassword.Text())
	u.noteRecentRemote(baseURL, remotePath)
	return nil
}

func (u *ui) saveAsTargetPath() string {
	path := strings.TrimSpace(u.saveAsPath.Text())
	if path != "" {
		return path
	}
	return u.defaultSaveAsPath
}

func (u *ui) importedVaultDestination(name string) string {
	baseTarget := u.saveAsTargetPath()
	baseDir := filepath.Dir(baseTarget)
	baseName := filepath.Base(strings.TrimSpace(name))
	switch {
	case baseName == "" || baseName == "." || baseName == string(filepath.Separator):
		return baseTarget
	case strings.HasSuffix(strings.ToLower(baseName), ".kdbx"):
		return filepath.Join(baseDir, baseName)
	default:
		return baseTarget
	}
}

func (u *ui) consumePendingSharedVaultImport() {
	path := strings.TrimSpace(u.pendingSharedVaultPath)
	if path == "" {
		return
	}
	content, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			u.state.ErrorMessage = fmt.Sprintf("import shared vault: %v", err)
		}
		return
	}
	name := "shared-vault.kdbx"
	if namePath := strings.TrimSpace(u.pendingSharedVaultNamePath); namePath != "" {
		if rawName, err := os.ReadFile(namePath); err == nil {
			if trimmed := strings.TrimSpace(string(rawName)); trimmed != "" {
				name = trimmed
			}
		}
	}
	if err := u.importSharedVaultBytesAction(name, content); err != nil {
		u.state.ErrorMessage = fmt.Sprintf("import shared vault: %v", err)
		return
	}
	_ = os.Remove(path)
	if namePath := strings.TrimSpace(u.pendingSharedVaultNamePath); namePath != "" {
		_ = os.Remove(namePath)
	}
}

func normalizePendingSharedLookupQuery(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	if match := pendingSharedLookupURLPattern.FindString(value); match != "" {
		value = match
	}
	if parsed, err := url.Parse(value); err == nil && strings.TrimSpace(parsed.Hostname()) != "" {
		return strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	}
	return value
}

func (u *ui) consumePendingSharedLookup() {
	path := strings.TrimSpace(u.pendingSharedLookupPath)
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			u.state.ErrorMessage = fmt.Sprintf("shared lookup: %v", err)
		}
		return
	}
	_ = os.Remove(path)
	u.pendingSharedLookupQuery = normalizePendingSharedLookupQuery(string(data))
	u.applyPendingSharedLookup()
}

func (u *ui) applyPendingSharedLookup() {
	query := strings.TrimSpace(u.pendingSharedLookupQuery)
	status, ok := u.state.Session.(sessionStatus)
	if query == "" || !ok || !status.HasVault() || status.IsLocked() {
		return
	}
	u.pendingSharedLookupQuery = ""
	u.state.Section = appstate.SectionEntries
	u.search.SetText(query)
	u.filter()
}

func (u *ui) importSharedVaultBytesAction(name string, content []byte) error {
	target := u.importedVaultDestination(name)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(target, append([]byte(nil), content...), 0o600); err != nil {
		return err
	}
	u.lifecycleMode = "local"
	u.setSelectedVaultPath(target)
	u.noteRecentVault(target)
	u.state.ErrorMessage = ""
	u.state.StatusMessage = ""
	u.requestMasterPassFocus = true
	u.filter()
	return nil
}

func (u *ui) currentShareableVaultPath() string {
	return strings.TrimSpace(u.vaultPath.Text())
}

func (u *ui) shareCurrentVaultAction() error {
	if u.vaultSharer == nil {
		return fmt.Errorf("vault sharing is not available on this platform")
	}
	path := u.currentShareableVaultPath()
	if path == "" {
		return errors.New(errVaultPathRequired)
	}
	if err := u.state.Save(); err != nil {
		return err
	}
	return u.vaultSharer.ShareVault(path, friendlyRecentVaultLabel(path))
}
