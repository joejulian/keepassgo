package appui

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

func TestUISettingsLiveChoicesSurviveDismissalWithoutSavingDraft(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		back bool
	}{
		{name: "desktop Close", mode: "desktop"},
		{name: "phone Close", mode: "phone"},
		{name: "phone Back", mode: "phone", back: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := defaultStatePaths(t.TempDir())
			manager := &session.Manager{}
			u := newUIWithState(tc.mode, manager, paths)
			gtx := layout.Context{Ops: new(op.Ops)}
			u.openSecuritySettings.Click()
			u.handleHeaderAndDialogClicks(gtx)
			if !u.securityDialogOpen {
				t.Fatal("Settings open click left the dialog closed")
			}
			original := manager.SecuritySettings()
			groupControls := u.settingsGroupControls.Value
			u.settingsGroupControls.Value = !groupControls
			u.settingsAutoSaveRemote.Value = true
			u.settingsDebugHeaderBounds.Value = true
			u.settingsMobileSuffixQuickUnlock.Value = true
			u.settingsCipher.SetText(vault.CipherAES256)
			u.settingsKDF.SetText(vault.KDFAES)

			u.settingsDensityComfortable.Click()
			u.handleSettingsClicks(gtx)
			if got := u.accessibilityPrefs.DisplayDensity; got != displayDensityComfortable {
				t.Errorf("display density before dismissal = %q, want %q", got, displayDensityComfortable)
			}
			if got := manager.SecuritySettings(); got != original {
				t.Errorf("display density click changed vault security to %+v, want %+v", got, original)
			}
			u.showSettingsSyncRemote.Click()
			u.handleSettingsClicks(gtx)
			if got := manager.SecuritySettings(); got != original {
				t.Errorf("sync source click changed vault security to %+v, want %+v", got, original)
			}
			// A pending invalid value must not stop an unrelated sync choice.
			u.settingsKDF.SetText("Bellagio rehearsal")
			u.showSettingsSyncPush.Click()
			u.handleSettingsClicks(gtx)
			if u.syncDefaultSourceMode != syncSourceRemote || u.syncDefaultDirection != syncDirectionPush {
				t.Errorf("live sync defaults = (%q, %q), want (%q, %q)", u.syncDefaultSourceMode, u.syncDefaultDirection, syncSourceRemote, syncDirectionPush)
			}
			if u.groupControlsHidden != groupControls || u.autoSaveRemote || u.state.AutoSaveRemote || u.debugLogHeaderBounds || u.mobileSuffixQuickUnlock {
				t.Error("live Settings clicks applied pending checkboxes")
			}
			if !u.settingsAutoSaveRemote.Value || u.settingsKDF.Text() != "Bellagio rehearsal" {
				t.Error("live Settings clicks reset pending edits before dismissal")
			}

			if tc.back {
				if !u.handlePhoneBack() {
					t.Fatal("handlePhoneBack() did not handle the open Settings dialog")
				}
			} else {
				u.closeSecuritySettings.Click()
				u.handleHeaderAndDialogClicks(gtx)
			}
			if u.securityDialogOpen {
				t.Fatal("dismissing Settings left the dialog open")
			}
			if got := (vault.SecuritySettings{Cipher: u.securityCipher.Text(), KDF: u.securityKDF.Text()}); got != original {
				t.Errorf("Create Vault settings after dismissal = %+v, want %+v", got, original)
			}
			u.openSecuritySettings.Click()
			u.handleHeaderAndDialogClicks(gtx)
			if !u.securityDialogOpen {
				t.Fatal("reopening Settings left the dialog closed")
			}
			if got := (vault.SecuritySettings{Cipher: u.settingsCipher.Text(), KDF: u.settingsKDF.Text()}); got != original {
				t.Errorf("reopened Settings security fields = %+v, want %+v", got, original)
			}
			if u.settingsGroupControls.Value != groupControls || u.settingsAutoSaveRemote.Value || u.settingsDebugHeaderBounds.Value || u.settingsMobileSuffixQuickUnlock.Value {
				t.Error("reopened Settings retained pending checkboxes")
			}
			reloaded := newUIWithState(tc.mode, &session.Manager{}, paths)
			if got := reloaded.accessibilityPrefs.DisplayDensity; got != displayDensityComfortable {
				t.Errorf("reloaded display density = %q, want %q", got, displayDensityComfortable)
			}
			if reloaded.syncDefaultSourceMode != syncSourceRemote || reloaded.syncDefaultDirection != syncDirectionPush {
				t.Errorf("reloaded sync defaults = (%q, %q), want (%q, %q)", reloaded.syncDefaultSourceMode, reloaded.syncDefaultDirection, syncSourceRemote, syncDirectionPush)
			}
			if reloaded.groupControlsHidden != groupControls || reloaded.autoSaveRemote || reloaded.debugLogHeaderBounds || reloaded.mobileSuffixQuickUnlock {
				t.Error("reloading preferences retained pending checkboxes")
			}
		})
	}
}

func TestUISettingsSecurityEditsOnlyApplyOnSave(t *testing.T) {
	dir := t.TempDir()
	manager := &session.Manager{}
	u := newUIWithState("desktop", manager, defaultStatePaths(dir))
	u.masterPassword.SetText("Bellagio rehearsal")
	if err := u.createVaultAction(); err != nil {
		t.Fatalf("createVaultAction() error = %v", err)
	}
	var router input.Router
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Exact(image.Pt(620, 1700)),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      router.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.handleHeaderAndDialogClicks(gtx)
		if u.securityDialogOpen {
			u.securityDialogContent(gtx)
		}
		router.Frame(gtx.Ops)
	}
	u.openSecuritySettings.Click()
	frame()
	original := manager.SecuritySettings()
	gtx.Execute(key.FocusCmd{Tag: u.settingsCipher})
	router.Queue(key.EditEvent{Range: key.Range{End: len(original.Cipher)}, Text: vault.CipherAES256})
	frame()
	if got := u.settingsCipher.Text(); got != vault.CipherAES256 {
		t.Fatalf("Cipher editor after input = %q, want %q", got, vault.CipherAES256)
	}
	if got := manager.SecuritySettings(); got != original {
		t.Errorf("typing in Cipher applied %+v before Save, want %+v", got, original)
	}

	const invalidKDF = "Bellagio rehearsal"
	u.settingsKDF.SetText(invalidKDF)
	u.settingsAutoSaveRemote.Value = true
	u.saveSecuritySettings.Click()
	frame()
	if !u.securityDialogOpen || u.state.ErrorMessage == "" || u.state.AutoSaveRemote {
		t.Fatalf("Save Pending Settings with invalid KDF left open=%t, error=%q, autosave=%t; want open with an error and autosave unchanged", u.securityDialogOpen, u.state.ErrorMessage, u.state.AutoSaveRemote)
	}
	if got := manager.SecuritySettings(); got != original {
		t.Errorf("Save Pending Settings with invalid KDF changed vault security to %+v, want %+v", got, original)
	}
	// Even at the bottom of a short Settings viewport, the error must be
	// inside the dialog's visible and accessible content, not behind it.
	gtx.Constraints = layout.Exact(image.Pt(360, 480))
	u.securityDialogList.Position.First = 1000 // Clamps to the end of the form.
	u.state.ErrorMessage = ""                  // The global banner is independent.
	frame()
	found := false
	var errorNodes []input.SemanticDesc
	for _, node := range router.AppendSemantics(nil) {
		if strings.HasPrefix(node.Desc.Label, "Settings error:") {
			errorNodes = append(errorNodes, node.Desc)
			if strings.Contains(node.Desc.Label, invalidKDF) && !node.Desc.Bounds.Empty() &&
				node.Desc.Bounds.Min.Y >= 0 && node.Desc.Bounds.Min.Y < 480 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("Settings layout at the bottom of a short viewport exposed error nodes %+v with error %q, want a visible accessible KDF error", errorNodes, u.settingsSaveError)
	}
	u.settingsSaveError = strings.Repeat("A long fixture validation error. ", 150)
	frame()
	var visibleError, closeButton, saveButton bool
	for _, node := range router.AppendSemantics(nil) {
		bounds := node.Desc.Bounds
		visible := !bounds.Empty() && bounds.Min.Y >= 0 && bounds.Min.Y < gtx.Constraints.Max.Y
		switch {
		case strings.HasPrefix(node.Desc.Label, "Settings error:"):
			visibleError = visible && strings.HasSuffix(node.Desc.Label, "error. ")
		case node.Desc.Label == "Close":
			closeButton = visible
		case node.Desc.Label == "Save Pending Settings":
			saveButton = visible
		}
	}
	if !visibleError || !closeButton || !saveButton {
		t.Errorf("long settings error: full accessible error visible=%t, Close=%t, Save=%t; want all three", visibleError, closeButton, saveButton)
	}

	// The final queued edit must be read even when Save is clicked in the same frame.
	gtx.Constraints = layout.Exact(image.Pt(620, 1700))
	u.securityDialogList.Position.First = 0
	frame()
	gtx.Execute(key.FocusCmd{Tag: u.settingsKDF})
	router.Queue(key.EditEvent{Range: key.Range{End: len(invalidKDF)}, Text: vault.KDFAES})
	u.saveSecuritySettings.Click()
	frame()
	if u.securityDialogOpen || u.state.ErrorMessage != "" {
		t.Fatalf("Save Pending Settings left open=%t, error=%q; want closed without error", u.securityDialogOpen, u.state.ErrorMessage)
	}
	want := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	if got := manager.SecuritySettings(); got != want {
		t.Errorf("vault security after Save Pending Settings = %+v, want %+v", got, want)
	}
	if got := (vault.SecuritySettings{Cipher: u.securityCipher.Text(), KDF: u.securityKDF.Text()}); got != want {
		t.Errorf("Create Vault settings after Save Pending Settings = %+v, want %+v", got, want)
	}
	if !u.state.AutoSaveRemote {
		t.Error("Save Pending Settings did not apply the staged remote autosave checkbox")
	}
}

func TestUISettingsDraftCannotCrossVaultSelections(t *testing.T) {
	manager := &session.Manager{}
	u := newUIWithState("desktop", manager, defaultStatePaths(t.TempDir()))
	u.setSelectedVaultPath("Bellagio.kdbx")
	gtx := layout.Context{Ops: new(op.Ops)}
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	original := manager.SecuritySettings()
	u.settingsCipher.SetText(vault.CipherAES256)
	u.settingsAutoSaveRemote.Value = true

	// Returning to the same path must not make an old draft valid again.
	u.setSelectedVaultPath("Mirage.kdbx")
	u.setSelectedVaultPath("Bellagio.kdbx")
	u.saveSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	if got := manager.SecuritySettings(); got != original || u.state.AutoSaveRemote || !u.securityDialogOpen {
		t.Errorf("Save after Bellagio → Mirage → Bellagio: security=%+v autosave=%t open=%t, want %+v false true",
			got, u.state.AutoSaveRemote, u.securityDialogOpen, original)
	}
}

type settingsAttachFailureSession struct {
	session.Manager
	attachErr error
}

func (s *settingsAttachFailureSession) OpenRemote(client webdav.Client, path string, _ vault.MasterKey) error {
	s.ApplyPreparedRemoteOpen(session.PreparedRemoteOpen{
		Model: vault.Model{RootGroupName: "Mirage"}, Client: client, Path: path,
	})
	return nil
}

func (s *settingsAttachFailureSession) SaveAs(string) error { return s.attachErr }

func TestUISettingsDraftInvalidatedWhenRemoteCacheAttachFails(t *testing.T) {
	attachErr := errors.New("Mirage cache unavailable")
	sess := &settingsAttachFailureSession{attachErr: attachErr}
	u := newUIWithState("desktop", sess, defaultStatePaths(t.TempDir()))
	u.setSelectedVaultPath("Bellagio.kdbx") // Cache path won't change during the attach.
	gtx := layout.Context{Ops: new(op.Ops)}
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	u.settingsCipher.SetText(vault.CipherAES256)
	u.settingsAutoSaveRemote.Value = true
	u.masterPassword.SetText("Mirage rehearsal")
	u.remotePath.SetText("Mirage.kdbx")
	if err := u.openRemoteAction(); !errors.Is(err, attachErr) || !sess.IsRemote() {
		t.Fatalf("openRemoteAction(Mirage) = %v, remote=%t, want failed cache attach after remote open", err, sess.IsRemote())
	}
	if got := u.settingsCipher.Text(); got != "" {
		t.Errorf("Settings cipher after failed attachment = %q, want discarded draft", got)
	}
	u.saveSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	if !u.securityDialogOpen || u.state.AutoSaveRemote || !strings.Contains(u.settingsSaveError, "vault selection changed") {
		t.Errorf("Save after failed attachment: open=%t autosave=%t error=%q, want open with stale-selection error and no changes",
			u.securityDialogOpen, u.state.AutoSaveRemote, u.settingsSaveError)
	}
}

func TestUISettingsDiscardCannotBeUndone(t *testing.T) {
	manager := &session.Manager{}
	u := newUIWithState("desktop", manager, defaultStatePaths(t.TempDir()))
	var router input.Router
	gtx := layout.Context{
		Ops: new(op.Ops), Constraints: layout.Exact(image.Pt(620, 1700)),
		Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Source: router.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.handleHeaderAndDialogClicks(gtx)
		if u.securityDialogOpen {
			u.securityDialogContent(gtx)
		}
		router.Frame(gtx.Ops)
	}
	u.openSecuritySettings.Click()
	frame()
	before := u.settingsCipher
	original := manager.SecuritySettings().Cipher
	gtx.Execute(key.FocusCmd{Tag: u.settingsCipher})
	router.Queue(key.EditEvent{Range: key.Range{End: len(original)}, Text: vault.CipherAES256})
	frame()
	if got := u.settingsCipher.Text(); got != vault.CipherAES256 {
		t.Fatalf("Settings cipher after edit = %q, want %q", got, vault.CipherAES256)
	}
	u.closeSecuritySettings.Click()
	frame()
	if u.settingsCipher == before || u.settingsCipher.Text() != "" {
		t.Fatal("closing Settings did not retire the previous cipher editor")
	}
	u.openSecuritySettings.Click()
	frame()
	if u.settingsCipher == before || u.settingsCipher.Text() != original {
		t.Fatal("reopening Settings did not load the committed cipher into a fresh editor")
	}
	gtx.Execute(key.FocusCmd{Tag: u.settingsCipher})
	router.Queue(key.Event{Name: "Z", Modifiers: key.ModShortcut, State: key.Press})
	frame()
	// Gio may undo the initial SetText to empty, but must never recover
	// the discarded text from the previous editor's history.
	if got := u.settingsCipher.Text(); got != "" && got != original {
		t.Errorf("Settings cipher after reopening and Undo = %q, want empty or %q", got, original)
	}
}

func TestUISettingsLiveAccessibilityPreservesLegacySyncUntilMigration(t *testing.T) {
	paths := defaultStatePaths(t.TempDir())
	if err := os.WriteFile(paths.UIPreferencesPath, []byte(`{"syncSourceDefault":"remote","syncDirectionDefault":"push"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(paths.SettingsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	u := newUIWithState("desktop", &session.Manager{}, paths)
	gtx := layout.Context{Ops: new(op.Ops)}
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	u.settingsDensityComfortable.Click()
	u.handleSettingsClicks(gtx)
	u.saveSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	restarted := newUIWithState("desktop", &session.Manager{}, paths)
	if restarted.accessibilityPrefs.DisplayDensity != displayDensityComfortable ||
		restarted.syncDefaultSourceMode != syncSourceRemote || restarted.syncDefaultDirection != syncDirectionPush {
		t.Errorf("reload before migration: density=%q source=%q direction=%q, want comfortable/remote/push",
			restarted.accessibilityPrefs.DisplayDensity, restarted.syncDefaultSourceMode, restarted.syncDefaultDirection)
	}

	if err := os.Remove(paths.SettingsPath); err != nil {
		t.Fatal(err)
	}
	u.saveSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	migrated := newUIWithState("desktop", &session.Manager{}, paths)
	if u.securityDialogOpen || migrated.syncDefaultSourceMode != syncSourceRemote || migrated.syncDefaultDirection != syncDirectionPush {
		t.Errorf("reload after migration: open=%t source=%q direction=%q, want closed/remote/push",
			u.securityDialogOpen, migrated.syncDefaultSourceMode, migrated.syncDefaultDirection)
	}
	if err := os.Remove(paths.SettingsPath); err != nil {
		t.Fatal(err)
	}
	withoutSettings := newUIWithState("desktop", &session.Manager{}, paths)
	if withoutSettings.syncDefaultSourceMode != syncSourceLocal || withoutSettings.syncDefaultDirection != syncDirectionPull {
		t.Errorf("reload without migrated file: source=%q direction=%q, want local/pull after legacy cleanup",
			withoutSettings.syncDefaultSourceMode, withoutSettings.syncDefaultDirection)
	}
}

type settingsSaveCountingSession struct {
	session.Manager
	securitySaves int
}

func (s *settingsSaveCountingSession) ConfigureSecurity(settings vault.SecuritySettings) error {
	s.securitySaves++
	return s.Manager.ConfigureSecurity(settings)
}

func TestUISettingsPersistenceFailureKeepsDialogOpenForRetry(t *testing.T) {
	for _, failedFile := range []string{"settings.json", "UI preferences"} {
		t.Run(failedFile, func(t *testing.T) {
			paths := defaultStatePaths(t.TempDir())
			blocked := paths.SettingsPath
			if failedFile == "UI preferences" {
				blocked = paths.UIPreferencesPath
			}
			if err := os.Mkdir(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			sess := &settingsSaveCountingSession{}
			u := newUIWithState("desktop", sess, paths)
			gtx := layout.Context{Ops: new(op.Ops)}
			u.openSecuritySettings.Click()
			u.handleHeaderAndDialogClicks(gtx)
			u.settingsCipher.SetText(vault.CipherAES256)
			wantGroupControlsHidden := !u.groupControlsHidden
			u.settingsGroupControls.Value = wantGroupControlsHidden
			u.settingsAutoSaveRemote.Value = true
			u.saveSecuritySettings.Click()
			u.handleHeaderAndDialogClicks(gtx)
			if !u.securityDialogOpen || !strings.Contains(u.settingsSaveError, filepath.Base(blocked)) || u.state.StatusMessage != "" {
				t.Errorf("Save with blocked %s: open=%t error=%q status=%q, want open with a persistence error and no success",
					failedFile, u.securityDialogOpen, u.settingsSaveError, u.state.StatusMessage)
			}
			if u.state.AutoSaveRemote != (failedFile == "UI preferences") || u.groupControlsHidden == u.settingsGroupControls.Value {
				t.Errorf("Save with blocked %s: autosave=%t group tools hidden=%t (draft=%t), want only successfully stored preferences applied",
					failedFile, u.state.AutoSaveRemote, u.groupControlsHidden, u.settingsGroupControls.Value)
			}
			if got := sess.SecuritySettings().Cipher; got != vault.CipherAES256 || sess.securitySaves != 1 {
				t.Errorf("Vault security after partial Save = %q (%d applications), want %q (one application)", got, sess.securitySaves, vault.CipherAES256)
			}
			reloaded := newUIWithState("desktop", &session.Manager{}, paths)
			if reloaded.state.AutoSaveRemote != (failedFile == "UI preferences") ||
				reloaded.groupControlsHidden == wantGroupControlsHidden {
				t.Errorf("Reload after blocked %s: autosave=%t group tools hidden=%t, want only the preferences written before the error",
					failedFile, reloaded.state.AutoSaveRemote, reloaded.groupControlsHidden)
			}
			if err := os.Remove(blocked); err != nil {
				t.Fatal(err)
			}
			u.saveSecuritySettings.Click()
			u.handleHeaderAndDialogClicks(gtx)
			reloaded = newUIWithState("desktop", &session.Manager{}, paths)
			if u.securityDialogOpen || u.settingsSaveError != "" || !reloaded.state.AutoSaveRemote ||
				reloaded.groupControlsHidden != wantGroupControlsHidden || sess.securitySaves != 1 {
				t.Errorf("Retry after repairing %s: open=%t error=%q persisted autosave=%t persisted group tools hidden=%t security applications=%d, want success without reapplying security",
					failedFile, u.securityDialogOpen, u.settingsSaveError, reloaded.state.AutoSaveRemote, reloaded.groupControlsHidden, sess.securitySaves)
			}
		})
	}
}
