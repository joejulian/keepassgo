package appui

import (
	"errors"
	"strings"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

const (
	resolveSyncConflictLabel = "Check folder conflict"
	syncGroupConflictMessage = "Sync paused: KeePassGO couldn't safely combine some folders. No changes from this sync were written."
)

type syncDiagnosticPanel struct {
	manager    *session.Manager
	generation uint64
	binding    appstate.RemoteBinding
	pending    <-chan session.WebDAVGroupDiagnostic
	result     session.WebDAVGroupDiagnostic
	revision   session.MutationRevision
	status     string
	copyStatus string
	confirm    bool
	choice     vault.GroupConflictChoice
	list       widget.List
	copyReport widget.Clickable
	close      widget.Clickable
	keepBoth   widget.Clickable
	merge      widget.Clickable
	apply      widget.Clickable
	back       widget.Clickable
	applied    <-chan syncResolutionResult
}

func (u *ui) diagnosticMatchesSavedTarget(profile vault.RemoteProfile) bool {
	record, ok := u.boundRecentRemoteForLocalVault(u.vaultPath.Text())
	return ok && record.BaseURL != "" && record.Path != "" &&
		strings.TrimRight(record.BaseURL, "/") == strings.TrimRight(profile.BaseURL, "/") &&
		strings.TrimLeft(record.Path, "/") == strings.TrimLeft(profile.Path, "/")
}

type syncResolutionResult struct {
	revision session.MutationRevision
	err      error
}

func (u *ui) showRemoteSyncOnOpenError(err error) {
	if errors.Is(err, vault.ErrGroupIdentityConflict) {
		u.state.ErrorMessage = syncGroupConflictMessage
		return
	}
	u.showStatusMessage("Remote sync on open failed: " + err.Error())
}

// A diagnostic can contact only the binding explicitly saved for the current
// local vault. Do not guess a credential or use an unsaved WebDAV form.
func (u *ui) syncDiagnosticBinding() (appstate.RemoteBinding, bool) {
	record, ok := u.boundRecentRemoteForLocalVault(u.vaultPath.Text())
	if !ok ||
		record.RemoteProfileID != u.selectedVaultRemoteProfileID ||
		record.CredentialEntryID != u.selectedVaultRemoteCredentialEntryID {
		return appstate.RemoteBinding{}, false
	}
	return appstate.RemoteBinding{
		LocalVaultPath:    record.LocalVaultPath,
		RemoteProfileID:   record.RemoteProfileID,
		CredentialEntryID: record.CredentialEntryID,
		SyncMode:          normalizeUISyncMode(appstate.SyncMode(record.SyncMode)),
	}, true
}

func (u *ui) canDiagnoseSync() bool {
	manager, ok := u.state.Session.(*session.Manager)
	if !ok || !manager.HasVault() || manager.IsLocked() || manager.IsRemote() || u.lifecycleBusy() {
		return false
	}
	_, ok = u.syncDiagnosticBinding()
	return ok
}

func (u *ui) handleSyncDiagnosticOpenClicks(gtx layout.Context) {
	for u.openSyncDiagnostic.Clicked(gtx) {
		if u.state.ErrorMessage == syncGroupConflictMessage || u.syncMenuOpen {
			u.startSyncDiagnostic()
		}
	}
}

func (u *ui) startSyncDiagnostic() {
	if u.syncDiagnostic != nil || !u.canDiagnoseSync() {
		return
	}
	manager := u.state.Session.(*session.Manager)
	binding, _ := u.syncDiagnosticBinding()
	snapshot := manager.SnapshotForSynchronization()
	model, err := snapshot.Current()
	if err != nil {
		return
	}
	resolved, err := binding.Resolve(model)
	if err != nil {
		u.state.ErrorMessage = "The saved WebDAV connection is incomplete. Open Sync settings and check the saved connection and sign-in entry."
		return
	}
	if !u.diagnosticMatchesSavedTarget(resolved.Profile) {
		u.state.ErrorMessage = "The saved WebDAV address changed. Review and save the intended address in Sync settings before checking the conflict."
		return
	}
	client := webdav.Client{
		BaseURL:  resolved.Profile.BaseURL,
		Username: resolved.Credentials.Username,
		Password: resolved.Credentials.Password,
	}
	results := make(chan session.WebDAVGroupDiagnostic, 1)
	u.syncMenuOpen = false
	u.syncDialogOpen = false
	u.syncDiagnostic = &syncDiagnosticPanel{
		manager: manager, generation: u.vaultSelectionGeneration, binding: binding,
		pending: results, revision: snapshot.SyncDiagnosticRevision(),
		list: widget.List{List: layout.List{Axis: layout.Vertical}},
	}
	invalidate := u.invalidate
	go func() {
		results <- snapshot.DiagnoseWebDAVGroupsForDisplay(client, resolved.Profile.Path)
		if invalidate != nil {
			invalidate()
		}
	}()
}

func (p *syncDiagnosticPanel) current(u *ui) bool {
	if u.state.Session != p.manager || p.generation != u.vaultSelectionGeneration ||
		!p.manager.SyncDiagnosticIsCurrent(p.revision) {
		return false
	}
	binding, ok := u.syncDiagnosticBinding()
	return ok && binding == p.binding
}

func (u *ui) layoutSyncDiagnostic(gtx layout.Context) layout.Dimensions {
	p := u.syncDiagnostic
	event.Op(gtx.Ops, p)
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape}, key.Filter{Name: key.NameBack})
		if !ok {
			break
		}
		if ev, ok := ev.(key.Event); ok && ev.State == key.Press && p.applied == nil {
			u.syncDiagnostic = nil
			return layout.Dimensions{}
		}
	}
	if p.close.Clicked(gtx) {
		if p.applied != nil {
			return u.drawSyncDiagnostic(gtx, p)
		}
		u.syncDiagnostic = nil
		return layout.Dimensions{}
	}
	select {
	case p.result = <-p.pending:
		p.pending = nil
	default:
	}
	u.handleSyncResolutionClicks(gtx, p)
	u.copySyncDiagnosticReport(gtx, p)
	if u.finishSyncResolution(p) {
		return layout.Dimensions{}
	}
	return u.drawSyncDiagnostic(gtx, p)
}

func (u *ui) copySyncDiagnosticReport(gtx layout.Context, p *syncDiagnosticPanel) {
	if !p.copyReport.Clicked(gtx) || p.result.Report == "" || p.applied != nil {
		return
	}
	write := clipboard.WriteText
	if u.clipboardWriter != nil {
		write = u.clipboardWriter.WriteText
	}
	if write(p.result.Report) != nil {
		p.copyStatus = "Couldn't copy the report to the clipboard."
		return
	}
	p.copyStatus = "Redacted report copied."
}

func (u *ui) drawSyncDiagnostic(gtx layout.Context, p *syncDiagnosticPanel) layout.Dimensions {
	return layout.Center.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(unit.Dp(640)))
		return layout.UniformInset(unit.Dp(12)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return card(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(material.H6(u.theme, "Check vault sync").Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return material.List(u.theme, &p.list).Layout(gtx, 1, func(gtx layout.Context, _ int) layout.Dimensions {
							return u.syncDiagnosticContent(gtx, p)
						})
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return tonedButton(gtx, u.theme, &p.close, "Close")
					}),
				)
			})
		})
	})
}

func (u *ui) syncDiagnosticContent(gtx layout.Context, p *syncDiagnosticPanel) layout.Dimensions {
	if p.applied != nil {
		return material.Body1(u.theme, "Applying your choice and syncing both copies…").Layout(gtx)
	}
	if p.pending != nil {
		return material.Body1(u.theme, "Comparing folder information with the saved WebDAV vault. This won't change either copy.").Layout(gtx)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(material.Body2(u.theme, p.status).Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions { return u.syncConflictChoices(gtx, p) }),
		layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
		layout.Rigid(material.Body1(u.theme, "You can share the report below. It contains no vault names, folder names or credentials.").Layout),
		layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &p.copyReport, "Copy redacted report")
		}),
		layout.Rigid(material.Body2(u.theme, p.copyStatus).Layout),
		layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
		layout.Rigid(material.Body2(u.theme, p.result.Report).Layout),
	)
}

func (u *ui) syncConflictChoices(gtx layout.Context, p *syncDiagnosticPanel) layout.Dimensions {
	preview := p.result.Resolution
	if len(preview.Path) == 0 {
		if p.result.ResolutionBlocked != "" {
			return material.Body1(u.theme, p.result.ResolutionBlocked).Layout(gtx)
		}
		return layout.Dimensions{}
	}
	rows := []layout.FlexChild{
		layout.Rigid(material.H6(u.theme, "Folder conflict").Layout),
		layout.Rigid(material.Body1(u.theme, "Two different folders would end up at "+strings.Join(preview.Path, " › ")+". These folder names stay in this window.").Layout),
	}
	if p.confirm {
		message := "Rename the folder on this device to “" + preview.KeepBothName + "” and sync both folders to WebDAV. No folder will be deleted."
		if p.choice == vault.GroupConflictMerge {
			message = "Combine both folders into one and sync the result. Both folders’ contents will be kept."
		}
		rows = append(rows,
			layout.Rigid(material.Body1(u.theme, message).Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return tonedButton(gtx, u.theme, &p.apply, "Apply and sync")
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return tonedButton(gtx, u.theme, &p.back, "Back")
			}),
		)
	} else if p.status == "" {
		rows = append(rows, u.syncConflictChoiceButtons(p)...)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

func (u *ui) syncConflictChoiceButtons(p *syncDiagnosticPanel) []layout.FlexChild {
	preview := p.result.Resolution
	var rows []layout.FlexChild
	if preview.KeepBothName != "" {
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &p.keepBoth, "Keep both folders")
		}))
	} else {
		reason := p.result.ResolutionBlocked
		if reason == "" {
			reason = "No safe repair is available for this conflict. Leave both copies unchanged and select Copy redacted report below to ask for help."
		}
		rows = append(rows, layout.Rigid(material.Body1(u.theme, reason).Layout))
	}
	if preview.CanMerge {
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &p.merge, "Merge into one folder")
		}))
	} else if preview.KeepBothName != "" {
		rows = append(rows, layout.Rigid(material.Body2(u.theme, "Merging isn't offered because KeePassGO can't verify that everything would be kept.").Layout))
	}
	return rows
}

func (u *ui) handleSyncResolutionClicks(gtx layout.Context, p *syncDiagnosticPanel) {
	if p.applied != nil {
		return
	}
	preview := p.result.Resolution
	switch {
	case p.back.Clicked(gtx):
		p.confirm = false
		p.status = ""
	case p.keepBoth.Clicked(gtx) && !p.confirm && preview.KeepBothName != "":
		p.confirm = true
		p.choice = vault.GroupConflictKeepBoth
	case p.merge.Clicked(gtx) && !p.confirm && preview.CanMerge:
		p.confirm = true
		p.choice = vault.GroupConflictMerge
	case p.apply.Clicked(gtx) && p.confirm:
		u.startSyncResolution(p)
	}
}

func (u *ui) startSyncResolution(p *syncDiagnosticPanel) {
	if !p.current(u) {
		u.syncDiagnostic = nil
		return
	}
	if u.hasUnsavedEntryChanges() {
		p.status = "Close this window and save or discard the entry you're editing before resolving the folder conflict."
		return
	}
	model, err := p.manager.Current()
	if err != nil {
		u.syncDiagnostic = nil
		return
	}
	resolved, err := p.binding.Resolve(model)
	if err != nil || !u.diagnosticMatchesSavedTarget(resolved.Profile) {
		p.status = "Check the saved WebDAV connection and sign-in entry in Sync settings."
		return
	}
	done := make(chan syncResolutionResult, 1)
	p.applied = done
	client := webdav.Client{
		BaseURL: resolved.Profile.BaseURL, Username: resolved.Credentials.Username, Password: resolved.Credentials.Password,
	}
	manager, revision, diagnostic, choice := p.manager, p.revision, p.result, p.choice
	path, invalidate := resolved.Profile.Path, u.invalidate
	go func() {
		revision, err := manager.ResolveWebDAVGroupConflictWithRevision(revision, client, path, diagnostic, choice)
		done <- syncResolutionResult{revision: revision, err: err}
		if invalidate != nil {
			invalidate()
		}
	}()
}

func (u *ui) finishSyncResolution(p *syncDiagnosticPanel) bool {
	select {
	case outcome := <-p.applied:
		p.applied = nil
		if u.state.Session != p.manager || u.vaultSelectionGeneration != p.generation || p.manager.IsLocked() {
			u.syncDiagnostic = nil
			return true
		}
		if err := outcome.err; err != nil {
			p.confirm = false
			p.result.Resolution.KeepBothName = ""
			p.result.Resolution.CanMerge = false
			p.result.ResolutionBlocked = ""
			switch {
			case errors.Is(err, session.ErrRemoteSyncCacheUpdate):
				p.status = "WebDAV was updated, but the local vault couldn't be saved. Keep both copies and check Sync again before making more changes."
				u.state.ErrorMessage = p.status
			case errors.Is(err, webdav.ErrConflict), errors.Is(err, session.ErrVaultSelectionChanged):
				p.status = "A vault changed after you reviewed the folders. Close this window, then check Sync again."
			default:
				p.status = "Couldn't confirm that sync finished. Check the WebDAV connection, then run Check Sync again."
				u.state.ErrorMessage = p.status
			}
			return false
		}
		u.syncDiagnostic = nil
		u.state.ErrorMessage = ""
		if !p.manager.SyncDiagnosticIsCurrent(outcome.revision) {
			u.consumeHostedChange()
			u.showStatusMessage("Folder conflict resolved. Newer vault edits still need to sync.")
			return true
		}
		u.state.Dirty = false
		u.consumeHostedChange()
		u.filter()
		u.loadSelectedEntryIntoEditor()
		u.syncAutofillCache()
		u.showStatusMessage("Folder conflict resolved. Both vaults are synced.")
		return true
	default:
		return false
	}
}
