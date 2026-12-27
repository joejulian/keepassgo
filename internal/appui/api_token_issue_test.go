package appui

import (
	"errors"
	"image"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/apiaudit"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestUIAPITokenIssuePersistsInitialDisabledState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		disabled bool
		authErr  error
	}{
		{name: "unchecked"},
		{name: "checked", disabled: true, authErr: apitokens.ErrDisabledToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := &apiTokenIssueSession{}
			u := newUIWithState("phone", sess, statePaths{})
			u.state.AuditLog = apiaudit.New(10)
			u.showAPITokensSection()
			u.apiTokenName.SetText(" Bellagio Console ")
			u.apiTokenClientName.SetText(" Rusty's Crew ")
			u.apiTokenDisabled.Value = tc.disabled

			if err := u.issueAPITokenAction(); err != nil {
				t.Fatalf("issueAPITokenAction(Disabled=%t) error = %v", tc.disabled, err)
			}
			if got := len(sess.replacements); got != 1 {
				t.Errorf("vault replacements after issuance = %d, want 1", got)
			}
			if got := len(sess.saves); got != 1 {
				t.Fatalf("vault saves after issuance = %d, want 1", got)
			}
			tokens, err := apitokens.Entries(sess.saves[0])
			if err != nil || len(tokens) != 1 {
				t.Fatalf("read first save: got %d tokens, decode error present = %t; want 1 token without error", len(tokens), err != nil)
			}
			token := tokens[0]
			if token.Disabled != tc.disabled || u.apiTokenDisabled.Value != tc.disabled {
				t.Errorf("issueAPITokenAction(Disabled=%t): first save Disabled=%t, editor Disabled=%t; want both %t", tc.disabled, token.Disabled, u.apiTokenDisabled.Value, tc.disabled)
			}
			if token.ID != u.state.SelectedEntryID || token.Name != "Bellagio Console" || token.ClientName != "Rusty's Crew" {
				t.Error("issued Bellagio token was not selected or did not retain its trimmed identity")
			}
			if token.RevokedAt != nil || len(token.Policies) != 0 {
				t.Error("new Bellagio token must not be revoked or have any policy rules")
			}
			if u.apiTokenSecret == "" {
				t.Fatal("issueAPITokenAction() did not present a one-time secret")
			}
			_, err = apitokens.Authenticate(tokens, u.apiTokenSecret, token.CreatedAt)
			if !errors.Is(err, tc.authErr) {
				t.Errorf("issued token authentication: error present = %t, disabled error = %t; want error %v", err != nil, errors.Is(err, apitokens.ErrDisabledToken), tc.authErr)
			}
			resource := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Bellagio Vault"}}
			if got := apitokens.Evaluate(token, apitokens.OperationListEntries, resource); got != apitokens.DecisionPrompt {
				t.Errorf("Evaluate(new token, list entries, Bellagio Vault) = %v, want approval required", got)
			}
			if events := u.state.AuditLog.Events(); len(events) != 1 || events[0].Type != apiaudit.EventTokenIssued {
				t.Error("issuance must record exactly one token-issued audit event")
			}
		})
	}
}

func TestUIAPITokenIssueAutosaveFailureRetainsSecretAndAudit(t *testing.T) {
	saveErr := errors.New("Bellagio vault save failed")
	sess := &apiTokenIssueSession{saveErr: saveErr}
	u := newUIWithState("desktop", sess, statePaths{})
	u.state.AuditLog = apiaudit.New(10)
	u.showAPITokensSection()
	u.apiTokenName.SetText("Bellagio Console")
	u.apiTokenClientName.SetText("Rusty's Crew")
	u.runAction("issue API token", u.issueAPITokenAction)

	token, ok := u.selectedAPIToken()
	secret := u.selectedAPITokenSecret()
	if !ok || token.Name != "Bellagio Console" || secret == "" {
		t.Fatal("Issue with failed autosave did not select the applied token and present its secret")
	}
	if !u.state.Dirty || !strings.Contains(u.state.ErrorMessage, saveErr.Error()) ||
		!strings.Contains(u.state.ErrorMessage, "Save Token") || strings.Contains(u.state.ErrorMessage, secret) {
		t.Error("Issue with failed autosave must report the save error and retry action without revealing the secret and leave the vault dirty")
	}
	if len(sess.saves) != 0 {
		t.Fatal("Issue with failed autosave unexpectedly persisted a vault")
	}
	if events := u.state.AuditLog.Events(); len(events) != 1 || events[0].Type != apiaudit.EventTokenIssued || events[0].TokenID != token.ID {
		t.Error("Issue with failed autosave must audit the applied token exactly once")
	}

	sess.saveErr = nil
	frame, tap := tokenTestGUI(t, u)
	tap("Save Token", "Bellagio Console")
	frame()
	if len(sess.saves) != 1 || u.state.Dirty || u.selectedAPITokenSecret() != secret {
		t.Fatal("Save Token retry did not persist once, clear dirty state, and retain the same one-time secret")
	}
	if got := len(sess.replacements); got != 1 {
		t.Errorf("Save Token retry: got %d model replacements, want only the original issuance", got)
	}
	persisted, err := apitokens.Entries(sess.saves[0])
	if err != nil || len(persisted) != 1 || persisted[0].ID != token.ID {
		t.Fatal("Save Token retry did not persist exactly the originally issued token")
	}
	if _, err := apitokens.Authenticate(persisted, secret, token.CreatedAt); err != nil {
		t.Error("Save Token retry persisted a token that did not authenticate with the original one-time secret")
	}
	if got := len(u.state.AuditLog.Events()); got != 1 {
		t.Errorf("Save Token retry: got %d audit events, want only the original issuance", got)
	}
}

func TestUIAPITokenRotateAutosaveFailureRetainsNewSecret(t *testing.T) {
	const name, clientName = " Bellagio\nConsole ", " Rusty's\nCrew "
	imported, original, err := apitokens.Issue(name, clientName, nil, time.Now())
	if err != nil {
		t.Fatalf("prepare imported Bellagio token: %v", err)
	}
	imported.Name, imported.ClientName = name, clientName
	var model vault.Model
	if err := apitokens.Upsert(&model, imported); err != nil {
		t.Fatalf("seed imported Bellagio token: %v", err)
	}
	sess := &apiTokenIssueSession{
		uiSession: uiSession{model: model},
		saves:     []vault.Model{model.Clone()},
	}
	u := newUIWithState("desktop", sess, statePaths{})
	u.state.AuditLog = apiaudit.New(10)
	u.showAPITokensSection()
	id := imported.ID
	u.state.SelectedEntryID = id
	u.loadSelectedAPITokenIntoEditor()
	saveErr := errors.New("Bellagio vault save failed")
	sess.saveErr = saveErr
	if err := u.rotateAPITokenAction(); !errors.Is(err, saveErr) {
		t.Fatal("Rotate with failed autosave did not report the save error")
	}
	if u.apiTokenName.Text() == name || u.apiTokenClientName.Text() == clientName {
		t.Fatal("fixture must exercise Gio's normalization of imported newlines")
	}
	secret := u.selectedAPITokenSecret()
	if secret == "" || secret == original || u.state.SelectedEntryID != id || !u.state.Dirty {
		t.Fatal("Rotate with failed autosave did not retain the new secret for the same token and leave the vault dirty")
	}
	if events := u.state.AuditLog.Events(); len(events) != 1 || events[0].Type != apiaudit.EventTokenRotated || events[0].TokenID != id {
		t.Error("Rotate with failed autosave must audit the applied rotation exactly once")
	}

	sess.saveErr = nil
	frame, tap := tokenTestGUI(t, u)
	tap("Save Token", "Bellagio Console")
	frame()
	if len(sess.saves) != 2 || u.state.Dirty || u.selectedAPITokenSecret() != secret {
		t.Fatal("Save Token after failed Rotate did not persist the rotation once and retain the new secret")
	}
	if len(sess.replacements) != 1 || len(u.state.AuditLog.Events()) != 1 {
		t.Error("Save Token after failed Rotate must not replace the model or record another audit event")
	}
	persisted, err := apitokens.Entries(sess.saves[1])
	if err != nil || len(persisted) != 1 || persisted[0].ID != id {
		t.Fatal("Save Token after failed Rotate did not persist the same token")
	}
	if persisted[0].Name != name || persisted[0].ClientName != clientName {
		t.Error("Save Token after failed Rotate must preserve the imported padding and newlines")
	}
	if len(sess.saves[1].Entries[0].History) != 1 {
		t.Error("Save Token after failed Rotate must preserve only the rotation history entry")
	}
	if _, err := apitokens.Authenticate(persisted, secret, persisted[0].CreatedAt); err != nil {
		t.Error("Save Token after failed Rotate persisted a token that did not authenticate with the new secret")
	}
}

func TestUIAPITokenDisableAutosaveFailureRefreshesIdentityForSave(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	id := issueTestAPIToken(t, u, "Bellagio Console")
	identity := u.apiTokenIdentity
	u.apiTokenName.SetText("Mirage Draft")

	saveErr := errors.New("Bellagio vault save failed")
	sess.saveErr = saveErr
	frame, tap := tokenTestGUI(t, u)
	tap("Disable", "Bellagio Console")
	frame()

	token, ok := u.selectedAPIToken()
	if !ok || token.ID != id || !token.Disabled || !u.state.Dirty || !strings.Contains(u.state.ErrorMessage, saveErr.Error()) {
		t.Fatal("Disable with failed autosave must apply to the selected token and leave the save error and dirty state")
	}
	if !u.apiTokenDisabled.Value || u.apiTokenName.Text() != token.Name || u.apiTokenIdentity == identity {
		t.Error("Disable with failed autosave did not replace the stale editor identity with the applied token")
	}

	sess.saveErr = nil
	tap("Save Token", "Bellagio Console")
	frame()
	if len(sess.saves) != 2 || u.state.Dirty {
		t.Fatal("Save Token after failed Disable did not persist the vault and clear dirty state")
	}
	persisted, err := apitokens.Entries(sess.saves[1])
	if err != nil || len(persisted) != 1 || persisted[0].ID != id || !persisted[0].Disabled || persisted[0].Name != token.Name {
		t.Error("Save Token after failed Disable did not keep the same token disabled with its applied identity")
	}
}

func TestUIAPITokenSaveAfterSyncDoesNotApplyStaleIdentity(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	id := issueTestAPIToken(t, u, "Bellagio Console")
	u.apiTokenName.SetText("Mirage Draft")
	frame, tap := tokenTestGUI(t, u)
	tap("Save Token", "Bellagio Console")

	// Install the model that synchronization would hand back to the UI.
	model := sess.model.Clone()
	token, err := apitokens.Find(model, id)
	if err != nil {
		t.Fatalf("find Bellagio token before sync: %v", err)
	}
	token.Disabled = true
	if err := apitokens.Upsert(&model, token); err != nil {
		t.Fatalf("prepare synchronized Bellagio token: %v", err)
	}
	sess.Replace(model)
	frame()
	if !u.apiTokenDisabled.Value || u.apiTokenName.Text() != token.Name {
		t.Error("first frame after sync must replace the stale draft with the disabled Bellagio identity")
	}
	tap("Save Token", "Bellagio Console")
	frame()
	current, ok := u.selectedAPIToken()
	if !ok || current.ID != id || !current.Disabled || current.Name != token.Name {
		t.Fatal("Save Token after sync overwrote the synchronized Bellagio identity")
	}
	if len(sess.replacements) != 2 || len(sess.saves) != 1 {
		t.Error("queued and fresh Save Token clicks after sync must not mutate or save the unchanged Bellagio identity")
	}
}

func TestUIAPITokenSaveAutosaveFailureRetriesOnlyPersistence(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	u.state.AuditLog = apiaudit.New(10)
	id := issueTestAPIToken(t, u, "Bellagio Console")
	u.apiTokenName.SetText("Mirage Console")
	saveErr := errors.New("Bellagio vault save failed")
	sess.saveErr = saveErr
	if err := u.saveAPITokenAction(); !errors.Is(err, saveErr) || !u.state.Dirty {
		t.Fatal("Save Token with a Mirage draft and failed autosave must report the error and leave the vault dirty")
	}
	sess.saveErr = nil
	if err := u.saveAPITokenAction(); err != nil || u.state.Dirty {
		t.Fatal("unchanged Save Token retry must persist the applied Mirage draft")
	}
	if len(sess.replacements) != 2 || len(sess.saves) != 2 || len(u.state.AuditLog.Events()) != 2 {
		t.Fatal("Save Token retry must not replace the model or audit the identity edit again")
	}
	token, err := apitokens.Find(sess.saves[1], id)
	if err != nil || token.Name != "Mirage Console" {
		t.Error("Save Token retry did not persist the edited name under the original token ID")
	}
}

func TestUIAPITokenDeleteAutosaveFailureClearsAppliedSelection(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	u.state.AuditLog = apiaudit.New(10)
	id := issueTestAPIToken(t, u, "Bellagio Console")
	sess.locked = true
	if err := u.deleteAPITokenAction(); err == nil || u.state.SelectedEntryID != id || u.apiTokenSecret == "" {
		t.Fatal("Delete rejected by the model must preserve the selected Bellagio token and secret")
	}
	sess.locked = false

	saveErr := errors.New("Bellagio vault save failed")
	sess.saveErr = saveErr
	if err := u.deleteAPITokenAction(); !errors.Is(err, saveErr) {
		t.Fatal("applied Delete must return the autosave error")
	}
	tokens, err := u.state.APITokens()
	if err != nil || len(tokens) != 0 || u.state.SelectedEntryID != "" || u.apiTokenSecret != "" ||
		u.apiTokenSecretID != "" || !u.state.Dirty {
		t.Fatal("applied Delete must remove the live token, clear selection and retained secret, and leave the vault dirty")
	}
	sess.saveErr = nil
	if err := u.state.Save(); err != nil || len(sess.saves) != 2 || u.state.Dirty {
		t.Fatal("Save vault after failed Delete must persist once and clear dirty state")
	}
	tokens, err = apitokens.Entries(sess.saves[1])
	if err != nil || len(tokens) != 0 {
		t.Error("Save vault retry did not persist the deletion")
	}
	if events := u.state.AuditLog.Events(); len(events) != 2 || events[0].Type != apiaudit.EventTokenDeleted || events[0].TokenID != id {
		t.Error("Delete and Save vault retry must record exactly one deletion of the Bellagio token")
	}
}

func TestUIAPITokenSyncInvalidatesRetainedSecret(t *testing.T) {
	for _, change := range []string{"rotate", "revoke"} {
		t.Run(change, func(t *testing.T) {
			sess := &apiTokenIssueSession{}
			u := newUIWithState("desktop", sess, statePaths{})
			id := issueTestAPIToken(t, u, "Bellagio Console")
			writer := &memoryClipboardWriter{}
			u.clipboardWriter = writer
			if err := u.copyAPITokenSecretAction(); err != nil || writer.content == "" {
				t.Fatal("Copy Secret before sync must copy the newly issued Bellagio secret")
			}
			writer.content = ""

			// Apply the model that synchronization would install, keeping the
			// selected ID and changing the token outside the editor's actions.
			model := sess.model.Clone()
			token, err := apitokens.Find(model, id)
			if err != nil {
				t.Fatalf("find Bellagio token before sync: %v", err)
			}
			switch change {
			case "rotate":
				token, _, err = apitokens.Rotate(token, token.CreatedAt.Add(time.Hour))
				if err != nil {
					t.Fatalf("prepare Bellagio rotation: %v", err)
				}
			case "revoke":
				token = apitokens.Revoke(token, token.CreatedAt.Add(time.Hour))
			}
			if err := apitokens.Upsert(&model, token); err != nil {
				t.Fatalf("prepare synchronized Bellagio token: %v", err)
			}
			sess.Replace(model)

			if change == "revoke" {
				u.prepareAPITokenButtons()
				if u.apiTokenSecret != "" {
					t.Error("preparing the synchronized revoked token must discard the secret before the detail card renders")
				}
			}
			if err := u.copyAPITokenSecretAction(); err == nil || writer.content != "" {
				t.Error("Copy Secret must reject the stale Bellagio secret after sync")
			}
			if u.selectedAPITokenSecret() != "" || u.apiTokenSecret != "" || u.apiTokenSecretID != "" || u.apiTokenSecretVerifier != "" {
				t.Error("sync must hide and discard the stale secret and its binding")
			}
			if u.state.SelectedEntryID != id {
				t.Error("invalidating the stale Bellagio secret must not change the selected token")
			}
		})
	}
}

func TestUIAPITokenLockClearsRetainedSecret(t *testing.T) {
	for _, tc := range []struct {
		name string
		lock func(*ui) error
	}{
		{name: "full", lock: (*ui).lockAction},
		{name: "quick", lock: (*ui).quickLockAction},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, manager, _ := newMobileSessionTestUI(t)
			issueTestAPIToken(t, u, "Bellagio Console")
			if u.selectedAPITokenSecret() == "" {
				t.Fatal("issuing the Bellagio token must retain its one-time secret before locking")
			}
			if err := tc.lock(u); err != nil || !manager.IsLocked() {
				t.Fatalf("%s lock error = %v, locked = %t; want nil, true", tc.name, err, manager.IsLocked())
			}
			if u.apiTokenSecret != "" || u.apiTokenSecretID != "" || u.apiTokenSecretVerifier != "" {
				t.Errorf("%s lock retained Bellagio secret state; want all retained fields cleared immediately", tc.name)
			}
		})
	}
}

func TestUIAPITokenObservedSharedLockClearsRetainedSecret(t *testing.T) {
	u, manager, _ := newMobileSessionTestUI(t)
	issueTestAPIToken(t, u, "Bellagio Console")
	if u.apiTokenSecret == "" {
		t.Fatal("setup did not retain the issued Bellagio secret")
	}
	if err := manager.Lock(); err != nil {
		t.Fatalf("lock the shared Bellagio session outside the UI: %v", err)
	}
	u.prepareAPITokenButtons()
	if u.apiTokenSecret != "" || u.apiTokenSecretID != "" || u.apiTokenSecretVerifier != "" {
		t.Error("observing a locked shared session must discard the retained secret and its binding")
	}
}

func TestUIAPITokenHostedLockAndUnlockBetweenFramesClearsRetainedSecret(t *testing.T) {
	u, manager, _ := newMobileSessionTestUI(t)
	u.mode = "desktop"
	id := issueTestAPIToken(t, u, "Bellagio Console")
	before, _ := u.selectedAPIToken()
	if u.apiTokenSecret == "" {
		t.Fatal("setup did not retain the issued Bellagio secret")
	}
	frame, tap := tokenTestGUI(t, u)
	buttons, identity := u.apiTokenButtons, u.apiTokenIdentity
	tap("Rotate", "Bellagio Console")
	redraws := 0
	u.invalidate = func() { redraws++ }
	lifecycle := &hostedVaultLifecycle{Manager: manager, ui: u}
	if err := lifecycle.Lock(); err != nil {
		t.Fatalf("lock the Bellagio session through the hosted lifecycle: %v", err)
	}
	if err := lifecycle.Unlock(vault.MasterKey{Password: "danny-ocean-bellagio"}); err != nil {
		t.Fatalf("unlock the Bellagio session through the hosted lifecycle: %v", err)
	}
	if redraws != 2 {
		t.Errorf("hosted lock and unlock requested %d redraws, want 2", redraws)
	}
	frame()
	frame()
	if u.apiTokenButtons == buttons || u.apiTokenIdentity == identity || u.state.SelectedEntryID != "" {
		t.Error("hosted lock and unlock must retire the old controls, identity editor, and selection")
	}
	tokens, err := u.state.APITokens()
	if err != nil || len(tokens) != 1 || tokens[0].ID != id || tokens[0].SecretHash != before.SecretHash {
		t.Error("the pre-lock Rotate gesture must not mutate the reopened Bellagio token")
	}
	if u.apiTokenSecret != "" || u.apiTokenSecretID != "" || u.apiTokenSecretVerifier != "" {
		t.Error("a hosted lock and unlock between frames must discard the retained secret and its binding")
	}
}

func TestUIAPITokenHostedSameVaultOpenRetiresViewBeforeDirectCopy(t *testing.T) {
	u, manager, _ := newMobileSessionTestUI(t)
	id := issueTestAPIToken(t, u, "Bellagio Console")
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if err := manager.SaveAs(path); err != nil {
		t.Fatalf("save synthetic Bellagio vault: %v", err)
	}
	u.prepareAPITokenButtons()
	buttons, identity := u.apiTokenButtons, u.apiTokenIdentity
	writer := &memoryClipboardWriter{}
	u.clipboardWriter = writer
	lifecycle := &hostedVaultLifecycle{Manager: manager, ui: u}
	if err := lifecycle.Open(path, vault.MasterKey{Password: "danny-ocean-bellagio"}); err != nil {
		t.Fatalf("hosted Open of the same Bellagio vault: %v", err)
	}
	if token, ok := u.selectedAPIToken(); !ok || token.ID != id {
		t.Fatal("hosted Open fixture must preserve the selected token ID before the UI observes it")
	}
	if err := u.copyAPITokenSecretAction(); err == nil || writer.content != "" {
		t.Error("direct Copy Secret before a render must fail closed after hosted Open")
	}
	if !buttons.retired || u.apiTokenButtons != nil || u.apiTokenIdentity == identity || u.apiTokenSecret != "" {
		t.Error("direct Copy Secret must retire the whole pre-open token view")
	}
}

func TestUIAPITokenBusyTransitionDropsQueuedAction(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	id := issueTestAPIToken(t, u, "Bellagio Console")
	frame, tap := tokenTestGUI(t, u)
	buttons := u.apiTokenButtons
	tap("Delete", "Bellagio Console")

	lifecycle := &hostedVaultLifecycle{ui: u}
	// Run a frame while a hosted commit owns the gate, without timing or
	// goroutine scheduling. The frame must return without consuming Delete.
	if err := lifecycle.commitTransition(func() error {
		frame()
		if !buttons.retired || u.apiTokenButtons != nil {
			t.Error("frame during a hosted commit must retire the old token controls")
		}
		return nil
	}); err != nil {
		t.Fatalf("complete hosted Bellagio transition: %v", err)
	}
	frame()
	frame()
	if _, err := apitokens.Find(sess.model, id); err != nil || len(sess.replacements) != 1 {
		t.Fatal("queued Delete must not run after a frame skipped a hosted transition")
	}
}

func TestUIAPITokenQueuedMutationHoldsTransitionGate(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	id := issueTestAPIToken(t, u, "Bellagio Console")
	checked := false
	sess.onReplace = func() {
		checked = true
		if u.vaultTransitionGate.TryLock() {
			u.vaultTransitionGate.Unlock()
			t.Error("hosted transition gate was free during the queued Disable mutation")
		}
	}
	frame, tap := tokenTestGUI(t, u)
	tap("Disable", "Bellagio Console")
	frame()
	token, err := apitokens.Find(sess.model, id)
	if !checked || err != nil || !token.Disabled {
		t.Fatal("queued Disable did not apply to the Bellagio token under the transition gate")
	}
}

func TestUIAPITokenPreparedRemoteOpenRetiresViewBeforeCacheFailure(t *testing.T) {
	u, manager, _ := newMobileSessionTestUI(t)
	issueTestAPIToken(t, u, "Bellagio Console")
	u.prepareAPITokenButtons()
	buttons := u.apiTokenButtons
	model, err := manager.Current()
	if err != nil {
		t.Fatalf("read Bellagio fixture: %v", err)
	}
	// A directory cannot be replaced by the encrypted cache file.
	u.vaultPath.SetText(t.TempDir())
	prepared := session.PreparedRemoteOpen{
		Model: model.Clone(),
		Key:   vault.MasterKey{Password: "danny-ocean-bellagio"},
		Path:  "/bellagio.kdbx",
	}
	if err := u.applyPreparedRemoteVaultAndCache(manager, prepared); err == nil || !manager.IsRemote() {
		t.Fatalf("prepared Bellagio remote open did not install its session and report the cache failure")
	}
	if !buttons.retired || u.apiTokenButtons != nil || u.state.SelectedEntryID != "" || u.apiTokenSecret != "" {
		t.Error("a cache failure after remote apply must leave the old token view and secret retired")
	}
}

func TestUIAPITokenRevokeClearsPresentedSecret(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, statePaths{})
	u.showAPITokensSection()
	u.apiTokenName.SetText("Bellagio Console")
	if err := u.issueAPITokenAction(); err != nil {
		t.Fatalf("issueAPITokenAction() error = %v", err)
	}
	id, secret := u.state.SelectedEntryID, u.apiTokenSecret
	if id == "" || secret == "" {
		t.Fatal("issuance did not select a token and present its secret")
	}

	if err := u.revokeAPITokenAction(); err != nil {
		t.Fatalf("revokeAPITokenAction() error = %v", err)
	}
	if u.apiTokenSecret != "" {
		t.Error("revokeAPITokenAction() left a one-time secret visible")
	}
	token, ok := u.selectedAPIToken()
	if !ok || token.ID != id || !token.Disabled || token.RevokedAt == nil {
		t.Fatal("revokeAPITokenAction() did not leave the selected token disabled and revoked")
	}
	_, err := apitokens.Authenticate([]apitokens.Token{token}, secret, token.CreatedAt)
	if !errors.Is(err, apitokens.ErrDisabledToken) {
		t.Error("Authenticate(revoked Bellagio token) did not reject it as disabled")
	}
}

func TestUIAPITokenIssueRetiresQueuedTokenAction(t *testing.T) {
	for _, label := range []string{"Revoke", "Delete", "Disable", "Rotate", "Save Token", "Add Rule"} {
		t.Run(label, func(t *testing.T) {
			u := newUIWithState("desktop", &uiSession{}, statePaths{})
			u.state.AuditLog = apiaudit.New(10)
			original := issueTestAPIToken(t, u, "Bellagio Console")
			u.apiPolicyPath.SetText("Bellagio Vault")
			if label == "Add Rule" {
				u.detailList.ScrollTo(8) // Policy Composer; Issue stays in the directory toolbar.
			}
			frame, tap := tokenTestGUI(t, u)
			tap("Issue API Token", "Bellagio Console")
			tap(label, "Bellagio Console")
			frame()
			frame() // The retired action must not fire on a later frame either.

			tokens, err := u.state.APITokens()
			if err != nil || len(tokens) != 2 {
				t.Fatalf("Issue + %s: got %d tokens, read error = %t; want 2 tokens without error", label, len(tokens), err != nil)
			}
			if got := u.state.SelectedEntryID == original; got {
				t.Errorf("Issue + %s kept the original token selected, want a new selection", label)
			}
			for _, token := range tokens {
				if token.Disabled || token.RevokedAt != nil || len(token.Policies) != 0 {
					t.Errorf("Issue + %s changed a token's lifecycle state or rules, want only issuance", label)
				}
			}
			if u.apiTokenSecret == "" {
				t.Errorf("Issue + %s lost the newly issued secret", label)
			}
			if got := len(u.state.AuditLog.Events()); got != 2 {
				t.Errorf("Issue + %s: got %d token audit events, want only the two issuances", label, got)
			}
		})
	}
}

func TestUIAPITokenRowChangeRetiresQueuedRevoke(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, statePaths{})
	first := issueTestAPIToken(t, u, "Bellagio Console")
	_ = issueTestAPIToken(t, u, "Mirage Console")
	u.list.ScrollTo(0)
	frame, tap := tokenTestGUI(t, u)
	tap("Bellagio Console", "token directory")
	tap("Revoke", "Mirage Console")
	frame()
	frame()

	if u.state.SelectedEntryID != first {
		t.Error("row click + Revoke did not select the clicked token")
	}
	tokens, err := u.state.APITokens()
	if err != nil || len(tokens) != 2 {
		t.Fatalf("row click + Revoke: got %d tokens, read error = %t; want 2 tokens without error", len(tokens), err != nil)
	}
	for _, token := range tokens {
		if token.RevokedAt != nil {
			t.Error("row click + Revoke revoked a token, want the old view's action retired")
		}
	}
}

func TestUIAPITokenSectionChangeRetiresQueuedIssue(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, statePaths{})
	_ = issueTestAPIToken(t, u, "Bellagio Console")
	u.mainMenuOpen = true
	frame, tap := tokenTestGUI(t, u)
	tap("API Audit", "API Token Management")
	tap("Issue API Token", "Bellagio Console")
	frame()
	frame()

	if u.state.Section != appstate.SectionAPIAudit {
		t.Errorf("API Audit + Issue: section = %q, want API Audit", u.state.Section)
	}
	tokens, err := u.state.APITokens()
	if err != nil || len(tokens) != 1 {
		t.Fatalf("API Audit + Issue: got %d tokens, read error = %t; want 1 token without error", len(tokens), err != nil)
	}
}

func TestUIAPITokenPolicyEditRetiresQueuedRemove(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, statePaths{})
	_ = issueTestAPIToken(t, u, "Bellagio Console")
	u.apiPolicyPath.SetText("Bellagio Vault")
	if err := u.addAPIPolicyRuleAction(); err != nil {
		t.Fatalf("addAPIPolicyRuleAction(Bellagio Vault) error = %v, want nil", err)
	}
	frame, tap := tokenTestGUI(t, u)
	tap("Edit", "policy rule")
	tap("Remove", "policy rule")
	frame()
	frame()

	if got := u.selectedAPIPolicyIndex; got != 0 {
		t.Errorf("Edit + Remove: edited rule index = %d, want 0", got)
	}
	token, ok := u.selectedAPIToken()
	if !ok || len(token.Policies) != 1 {
		t.Fatal("Edit + Remove removed the old view's policy rule")
	}
}

func TestUIAPITokenPolicyChangeRetiresQueuedSave(t *testing.T) {
	u := newUIWithState("desktop", &uiSession{}, statePaths{})
	_ = issueTestAPIToken(t, u, "Bellagio Console")
	for _, path := range []string{"Bellagio Vault", "Mirage Vault"} {
		u.apiPolicyPath.SetText(path)
		if err := u.addAPIPolicyRuleAction(); err != nil {
			t.Fatalf("addAPIPolicyRuleAction(%q) error = %v, want nil", path, err)
		}
	}
	if err := u.editAPIPolicyRuleAction(0); err != nil {
		t.Fatalf("editAPIPolicyRuleAction(0) error = %v, want nil", err)
	}
	u.apiPolicyPath.SetText("Ocean's Hideout")
	u.detailList.ScrollTo(8) // Policy Editor.
	frame, tap := tokenTestGUI(t, u)
	tap("Save Rule", "Bellagio Vault")

	// Change the live policy without the editor's action handler. The old
	// policy index still exists, but now belongs to the Mirage rule.
	token, ok := u.selectedAPIToken()
	if !ok || len(token.Policies) != 2 {
		t.Fatal("policy setup did not create two rules")
	}
	token.Policies = token.Policies[1:]
	if err := u.state.UpsertAPIToken(token); err != nil {
		t.Fatalf("UpsertAPIToken() error = %v, want nil", err)
	}
	frame()
	frame()

	token, ok = u.selectedAPIToken()
	if !ok || len(token.Policies) != 1 || !slices.Equal(token.Policies[0].Resource.Path, []string{"Mirage Vault"}) {
		t.Error("queued Save Rule overwrote the rule that moved into the old slot")
	}
	if got := u.selectedAPIPolicyIndex; got != -1 {
		t.Errorf("edited rule index after the policy changed = %d, want -1", got)
	}
}

func TestUIAPITokenRevokeAutosaveFailureClearsOnlyAppliedSecret(t *testing.T) {
	sess := &apiTokenIssueSession{}
	u := newUIWithState("desktop", sess, statePaths{})
	id := issueTestAPIToken(t, u, "Bellagio Console")
	secret := u.apiTokenSecret
	if secret == "" {
		t.Fatal("issuance did not present its secret")
	}

	// A canceled action must not clear the secret or change the vault.
	u.loadingMessage = "Checking the Bellagio vault"
	u.runAction("revoke API token", u.revokeAPITokenAction)
	u.loadingMessage = ""
	if token, ok := u.selectedAPIToken(); !ok || token.RevokedAt != nil || u.apiTokenSecret != secret {
		t.Fatal("canceled Revoke changed the token or its presented secret")
	}

	sess.locked = true
	if err := u.revokeAPITokenAction(); err == nil || u.apiTokenSecret != secret {
		t.Fatal("Revoke rejected by the model must report an error and retain the secret")
	}
	sess.locked = false

	saveErr := errors.New("Bellagio vault save failed")
	sess.saveErr = saveErr
	clipboard := &memoryClipboardWriter{}
	u.clipboardWriter = clipboard
	frame, tap := tokenTestGUI(t, u)
	tap("Revoke", "Bellagio Console")
	tap("Copy Secret", "Bellagio Console")
	frame()
	frame()
	token, ok := u.selectedAPIToken()
	if !ok || token.ID != id || token.RevokedAt == nil || !token.Disabled {
		t.Fatal("Revoke with autosave failure did not update the exact token in memory")
	}
	if u.apiTokenSecret != "" || !u.state.Dirty || !strings.Contains(u.state.ErrorMessage, saveErr.Error()) {
		t.Error("Revoke with autosave failure did not clear the secret while retaining dirty state and the save error")
	}
	if clipboard.content != "" {
		t.Error("Copy Secret queued with failed Revoke wrote to the clipboard")
	}
	if len(sess.saves) != 1 {
		t.Fatalf("successful saves after failed autosave = %d, want 1", len(sess.saves))
	}
	persisted, err := apitokens.Entries(sess.saves[0])
	if err != nil || len(persisted) != 1 || persisted[0].RevokedAt != nil {
		t.Fatal("failed autosave changed the last saved token")
	}
	sess.saveErr = nil
	if err := u.state.Save(); err != nil {
		t.Fatalf("retry save: error = %v, want nil", err)
	}
	if len(sess.saves) != 2 {
		t.Fatalf("successful saves after retry = %d, want 2", len(sess.saves))
	}
	persisted, err = apitokens.Entries(sess.saves[1])
	if err != nil || len(persisted) != 1 || persisted[0].RevokedAt == nil || u.state.Dirty {
		t.Error("retry save did not persist revocation and clear dirty state")
	}
}

func issueTestAPIToken(t *testing.T, u *ui, name string) string {
	t.Helper()
	if u.state.Section != appstate.SectionAPITokens {
		u.showAPITokensSection()
	}
	u.apiTokenName.SetText(name)
	if err := u.issueAPITokenAction(); err != nil {
		t.Fatalf("issueAPITokenAction(%q) error = %v, want nil", name, err)
	}
	return u.state.SelectedEntryID
}

func tokenTestGUI(t *testing.T, u *ui) (frame func(), tap func(label, context string)) {
	t.Helper()
	u.invalidate = func() {}
	size := image.Pt(1440, 1200)
	var router input.Router
	gtx := entrySwitchContext(u, size)
	gtx.Source = router.Source()
	var nodes []input.SemanticNode
	frame = func() {
		gtx.Reset()
		viewport := clip.Rect{Max: size}.Push(gtx.Ops)
		semantic.DescriptionOp("Bellagio token actions").Add(gtx.Ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(gtx.Ops)
		nodes = router.AppendSemantics(nodes[:0])
	}
	tap = func(label, context string) {
		t.Helper()
		queueTap := func(pos f32.Point) {
			router.Queue(
				pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
				pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
			)
		}
		center := func(rect image.Rectangle) f32.Point {
			pt := rect.Min.Add(rect.Size().Div(2))
			return f32.Pt(float32(pt.X), float32(pt.Y))
		}
		for _, node := range nodes {
			if node.Desc.Disabled || node.Desc.Gestures&input.ClickGesture == 0 {
				continue
			}
			for _, child := range node.Children {
				if child.Desc.Label != label {
					continue
				}
				pos := center(node.Desc.Bounds)
				hit, ok := router.SemanticAt(pos)
				if ok && (hit == node.ID || slices.ContainsFunc(node.Children, func(n input.SemanticNode) bool { return n.ID == hit })) {
					queueTap(pos)
					return
				}
			}
		}
		t.Fatalf("token GUI (%s): %q is not reachable", context, label)
	}
	frame()
	return frame, tap
}

func TestUIAPITokenIssueLayoutRequiresSelectionForPolicy(t *testing.T) {
	const guidance = "Issue or select an API token before adding policy rules."
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			u := newUIWithState(tc.mode, &uiSession{model: vault.Model{
				Groups: [][]string{{"Bellagio Vault"}},
			}}, statePaths{})
			u.invalidate = func() {}
			u.showAPITokensSection()

			var router input.Router
			gtx := entrySwitchContext(u, tc.size)
			gtx.Source = router.Source()
			frame := func() []input.SemanticNode {
				gtx.Reset()
				viewport := clip.Rect{Max: tc.size}.Push(gtx.Ops)
				semantic.DescriptionOp("Bellagio token workflow").Add(gtx.Ops)
				u.layout(gtx)
				viewport.Pop()
				router.Frame(gtx.Ops)
				return router.AppendSemantics(nil)
			}
			hasLabel := func(nodes []input.SemanticNode, label string) bool {
				for _, node := range nodes {
					if node.Desc.Label == label {
						return true
					}
				}
				return false
			}
			controlCenter := func(nodes []input.SemanticNode, class semantic.ClassOp, label string) f32.Point {
				t.Helper()
				for _, node := range nodes {
					if node.Desc.Class != class || node.Desc.Disabled {
						continue
					}
					for _, child := range node.Children {
						if child.Desc.Label != label {
							continue
						}
						center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
						pos := f32.Pt(float32(center.X), float32(center.Y))
						if hit, ok := router.SemanticAt(pos); ok && (hit == node.ID || hit == child.ID) {
							return pos
						}
					}
				}
				t.Fatalf("token issuance layout: %q is not reachable", label)
				return f32.Point{}
			}
			tap := func(pos f32.Point) {
				router.Queue(
					pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
					pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
				)
			}

			frame()
			// Scroll past the management summary to the issuance form.
			u.detailList.ScrollTo(2)
			u.detailList.Position.Offset = 150
			nodes := frame()
			if hasLabel(nodes, "Add Rule") || hasLabel(nodes, "Policy Composer") {
				t.Error("issuance layout showed the policy composer without a selected token")
			}
			if !hasLabel(nodes, guidance) {
				t.Error("issuance layout did not say to issue or select a token before adding rules")
			}
			issue := controlCenter(nodes, semantic.Button, "Issue API Token")
			disabled := controlCenter(nodes, semantic.CheckBox, "Disabled")
			if tc.name == "phone" && issue.Y <= disabled.Y {
				t.Errorf("scrolled phone form: issue action center %v, Disabled center %v; want action below Disabled", issue, disabled)
			}
			u.apiTokenName.SetText("Bellagio Console")
			// A fast tap on each control can reach the UI in the same frame.
			tap(disabled)
			tap(issue)
			frame()
			if token, ok := u.selectedAPIToken(); !ok || !token.Disabled {
				t.Fatal("tapping Disabled then Issue API Token did not select a new disabled token")
			}
			u.detailList.ScrollTo(8)
			u.detailList.Position.Offset = 300
			nodes = frame()
			if !hasLabel(nodes, "Add Rule") {
				t.Error("policy composer did not appear after issuing and selecting the token")
			}
		})
	}
}

type apiTokenIssueSession struct {
	uiSession
	replacements []vault.Model
	saves        []vault.Model
	saveErr      error
	onReplace    func()
}

func (s *apiTokenIssueSession) Replace(model vault.Model) {
	if s.onReplace != nil {
		s.onReplace()
	}
	s.replacements = append(s.replacements, model)
	s.uiSession.Replace(model)
}

func (s *apiTokenIssueSession) Save() error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.saves = append(s.saves, s.model.Clone())
	return nil
}
