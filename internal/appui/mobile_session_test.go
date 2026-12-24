package appui

import (
	"encoding/json"
	"errors"
	"image"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/autofillcache"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

type mobileSessionBridgeStub struct {
	startedTokens              []string
	noteActivityCount          int
	activityRequested          bool
	locked                     bool
	stopped                    bool
	biometricAvailable         bool
	biometricToken             string
	biometricError             string
	biometricPending           bool
	autofillAssociation        string
	autofillAssociationResults []string
	autofillUnlockCompletions  int
}

func (s *mobileSessionBridgeStub) Start(token string) error {
	s.startedTokens = append(s.startedTokens, token)
	s.stopped = false
	return nil
}

func (s *mobileSessionBridgeStub) NoteActivity() error {
	s.noteActivityCount++
	return nil
}

func (s *mobileSessionBridgeStub) ConsumeActivityRequest() (bool, error) {
	requested := s.activityRequested
	s.activityRequested = false
	return requested, nil
}

func (s *mobileSessionBridgeStub) ConsumeLockRequest() (bool, error) { return false, nil }
func (s *mobileSessionBridgeStub) ConsumeAutofillAssociation() (string, error) {
	request := s.autofillAssociation
	s.autofillAssociation = ""
	return request, nil
}
func (s *mobileSessionBridgeStub) CompleteAutofillAssociation(message string) error {
	s.autofillAssociationResults = append(s.autofillAssociationResults, message)
	return nil
}
func (s *mobileSessionBridgeStub) CompleteAutofillUnlock() error {
	s.autofillUnlockCompletions++
	return nil
}
func (s *mobileSessionBridgeStub) SetLocked(locked bool) error {
	s.locked = locked
	return nil
}
func (s *mobileSessionBridgeStub) Stop() error {
	s.stopped = true
	return nil
}
func (s *mobileSessionBridgeStub) BiometricAvailable() (bool, error) {
	return s.biometricAvailable, nil
}
func (s *mobileSessionBridgeStub) RequestBiometricUnlock() error {
	s.biometricPending = true
	return nil
}
func (s *mobileSessionBridgeStub) ConsumeBiometricToken() (string, error) {
	token := s.biometricToken
	s.biometricToken = ""
	return token, nil
}
func (s *mobileSessionBridgeStub) ConsumeBiometricError() (string, error) {
	message := s.biometricError
	s.biometricError = ""
	return message, nil
}
func (s *mobileSessionBridgeStub) BiometricPending() (bool, error) {
	return s.biometricPending, nil
}

func TestMobileSwitchFromQuickLockKeepsVaultChooserOpen(t *testing.T) {
	t.Parallel()

	bridge := &mobileSessionBridgeStub{locked: true}
	u := newUIWithSession("phone", summarySession{hasVault: true, locked: true})
	u.mobileSession.enabled = true
	u.mobileSession.bridge = bridge
	u.mobileSession.token = "outgoing fixture session"
	u.mobileSession.lastActivity = u.now().Add(-mobileInactivityTimeout)
	u.mobileSession.biometricPending = true
	u.quickUnlockSuffix.SetText("gio")
	outgoingSuffixEditor := u.quickUnlockSuffix
	u.requestQuickUnlockFocus = true
	u.securityDialogOpen = true
	u.settingsCipher.SetText("fixture-staged-cipher")
	generation := u.vaultSelectionGeneration

	u.switchToLifecycleSelection("local")
	if u.vaultSelectionGeneration == generation || u.settingsCipher.Text() != "" {
		t.Fatal("switching from Quick Lock retained the outgoing vault's settings draft")
	}
	u.setSelectedVaultPath(filepath.Join(t.TempDir(), "another-fixture.kdbx"))
	var ops op.Ops
	u.processMobileSession(layout.Context{Ops: &ops})

	if !bridge.stopped || u.mobileSessionActive() || u.mobileSession.biometricPending {
		t.Fatal("switching vaults retained the outgoing Android session")
	}
	if u.quickUnlockSuffix == outgoingSuffixEditor || u.quickUnlockSuffix.Text() != "" || u.requestQuickUnlockFocus {
		t.Error("switching vaults retained unsubmitted Quick Unlock input, undo history, or focus")
	}
	if !u.shouldShowLifecycleSetup() || u.isVaultLocked() || !u.hasSelectedVaultPath() {
		t.Fatal("outgoing inactivity timer replaced the new vault's open form")
	}
	if u.state.ErrorMessage != "" {
		t.Fatalf("unexpected chooser error: %s", u.state.ErrorMessage)
	}
}

func TestMobileSwitchIgnoresPendingPasswordUnlock(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
	}{
		{name: "successful decode", password: "danny-ocean-bellagio"},
		{name: "failed decode", password: "mirage-rehearsal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, bellagio, bridge := newMobileSessionTestUI(t)
			u.beginMobileSession()
			if err := u.quickLockAction(); err != nil {
				t.Fatal(err)
			}
			u.masterPassword.SetText(tc.password)
			u.startUnlockAction()
			_, outgoingSelection := bellagio.SecuritySettingsSnapshot()
			miragePath := filepath.Join(t.TempDir(), "mirage.kdbx")
			u.clearVaultSelection.Click()
			u.handleClearSelectionClicks(layout.Context{})
			u.setSelectedVaultPath(miragePath)
			u.masterPassword.SetText("linus-mirage-rehearsal")
			u.loadSettingsDraft()
			u.securityDialogOpen = true
			u.settingsCipher.SetText(vault.CipherAES256)
			u.settingsAutoSaveRemote.Value = true
			current, generation := u.state.Session, u.vaultSelectionGeneration
			now := u.now()

			result := waitForBackgroundResult(t, u)
			if wantErr := tc.name == "failed decode"; (result.err != nil) != wantErr {
				t.Fatalf("Bellagio unlock preparation error = %v, want error=%t", result.err, wantErr)
			}
			u.applyBackgroundResult(result)
			u.now = func() time.Time { return now.Add(mobileInactivityTimeout) }
			u.processMobileSession(layout.Context{Ops: new(op.Ops)})

			if bellagio.HasVault() || bellagio.QuickUnlockAvailable() || current != bellagio || u.state.Session != bellagio ||
				!u.shouldShowLifecycleSetup() || u.isVaultLocked() || !u.hasSelectedVaultPath() || u.vaultPath.Text() != miragePath {
				t.Error("Choose Another Vault or late Bellagio unlock retained the outgoing vault, replaced the shared manager or changed the Mirage form")
			}
			if _, err := bellagio.SaveSecuritySettings(outgoingSelection, vault.SecuritySettings{Cipher: vault.CipherChaCha20}, false); !errors.Is(err, session.ErrVaultSelectionChanged) {
				t.Errorf("SaveSecuritySettings after leaving Bellagio = %v, want ErrVaultSelectionChanged", err)
			}
			if !bridge.stopped || len(bridge.startedTokens) != 1 || u.mobileSessionActive() || !u.mobileSession.lastActivity.IsZero() || bridge.autofillUnlockCompletions != 0 {
				t.Error("late Bellagio unlock rearmed the Android session, timer or Autofill")
			}
			if u.vaultSelectionGeneration != generation || !u.securityDialogOpen || u.settingsCipher.Text() != vault.CipherAES256 || !u.settingsAutoSaveRemote.Value || u.masterPassword.Text() != "linus-mirage-rehearsal" {
				t.Error("late Bellagio unlock discarded Mirage input or invalidated its Settings draft")
			}
			if u.state.ErrorMessage != "" || u.state.StatusMessage != "" {
				t.Errorf("late Bellagio unlock changed Mirage banners: error=%q status=%q", u.state.ErrorMessage, u.state.StatusMessage)
			}
		})
	}
}

func TestMobileSessionLocksAtFiveMinutes(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, time.August, 27, 12, 0, 0, 0, time.UTC)
	state := mobileSessionState{lastActivity: started}
	if state.lockDue(started.Add(mobileInactivityTimeout - time.Nanosecond)) {
		t.Fatal("lockDue() = true before five minutes")
	}
	if !state.lockDue(started.Add(mobileInactivityTimeout)) {
		t.Fatal("lockDue() = false at five minutes")
	}
}

func TestExternalAutofillActivityResetsGoInactivityDeadline(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	started := u.now()
	u.beginMobileSession()
	u.now = func() time.Time { return started.Add(mobileInactivityTimeout) }
	bridge.activityRequested = true
	var router input.Router
	gtx := layout.Context{Ops: new(op.Ops), Source: router.Source()}

	u.processMobileSession(gtx)

	if manager.IsLocked() {
		t.Fatal("manager.IsLocked() = true after Autofill activity reset")
	}
	if got := u.mobileSession.lastActivity; !got.Equal(u.now()) {
		t.Fatalf("lastActivity = %v, want %v", got, u.now())
	}
	if bridge.activityRequested {
		t.Fatal("activity request was not consumed")
	}
}

func TestMobilePointerActivityAlsoReachesChildControls(t *testing.T) {
	t.Parallel()

	u, _, bridge := newMobileSessionTestUI(t)
	u.beginMobileSession()
	var router input.Router
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Exact(image.Pt(100, 100)),
		Source:      router.Source(),
	}

	activityArea := u.pushMobilePointerActivityArea(gtx)
	childTag := new(int)
	childArea := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, childTag)
	childArea.Pop()
	activityArea.Pop()
	router.Frame(gtx.Ops)
	gtx.Reset()
	u.processMobilePointerActivity(gtx)
	if bridge.noteActivityCount != 0 {
		t.Fatalf("initial router events counted as activity: %d", bridge.noteActivityCount)
	}
	_, _ = router.Event(pointer.Filter{Target: childTag, Kinds: pointer.Press})
	router.Queue(pointer.Event{
		Kind:     pointer.Press,
		Source:   pointer.Touch,
		Buttons:  pointer.ButtonPrimary,
		Position: f32.Pt(50, 50),
	})

	u.processMobilePointerActivity(gtx)
	if bridge.noteActivityCount != 1 {
		t.Fatalf("noteActivityCount = %d, want 1", bridge.noteActivityCount)
	}
	if _, ok := gtx.Event(pointer.Filter{Target: childTag, Kinds: pointer.Press}); !ok {
		t.Fatal("child control did not receive the observed pointer press")
	}
}

func TestMobileQuickLockSuffixRoundTripRotatesSessionToken(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.mobileSuffixQuickUnlock = true
	u.beginMobileSession()
	firstToken := u.mobileSession.token
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() error = %v", err)
	}
	if !manager.QuickUnlockAvailable() || !bridge.locked {
		t.Fatalf("quick lock state = (%t, %t), want (true, true)", manager.QuickUnlockAvailable(), bridge.locked)
	}
	u.quickUnlockSuffix.SetText("gio")
	if err := u.quickUnlockWithSuffixAction(); err != nil {
		t.Fatalf("quickUnlockWithSuffixAction() error = %v", err)
	}
	if manager.IsLocked() {
		t.Fatal("manager.IsLocked() = true after suffix quick unlock")
	}
	if len(bridge.startedTokens) != 2 {
		t.Fatalf("len(startedTokens) = %d, want 2", len(bridge.startedTokens))
	}
	if u.mobileSession.token == firstToken {
		t.Fatal("mobile session token was reused after quick unlock")
	}
	if bridge.autofillUnlockCompletions != 1 {
		t.Fatalf("autofillUnlockCompletions = %d, want 1 after suffix unlock", bridge.autofillUnlockCompletions)
	}
}

func TestFullMobileUnlockRefreshesAutofillAndResumesPendingRequest(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.autofillCachePath = filepath.Join(t.TempDir(), "autofill-cache.json")
	u.beginMobileSession()
	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() error = %v", err)
	}
	u.masterPassword.SetText("danny-ocean-bellagio")

	if err := u.unlockAction(); err != nil {
		t.Fatalf("unlockAction() error = %v", err)
	}

	if manager.IsLocked() {
		t.Fatal("manager.IsLocked() = true after full unlock")
	}
	if bridge.autofillUnlockCompletions != 1 {
		t.Fatalf("autofillUnlockCompletions = %d, want 1", bridge.autofillUnlockCompletions)
	}
	assertBellagioAutofillCache(t, u.autofillCachePath)
}

func TestWrongMobileSuffixStopsSessionAndRequiresMasterKey(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.mobileSuffixQuickUnlock = true
	u.beginMobileSession()
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() error = %v", err)
	}
	u.quickUnlockSuffix.SetText("yen")
	err := u.quickUnlockWithSuffixAction()
	if !errors.Is(err, session.ErrQuickUnlockFailed) {
		t.Fatalf("quickUnlockWithSuffixAction() error = %v, want ErrQuickUnlockFailed", err)
	}
	if manager.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = true after wrong suffix")
	}
	if !bridge.stopped || u.mobileSession.token != "" {
		t.Fatalf("mobile session stopped/token = (%t, %q), want (true, empty)", bridge.stopped, u.mobileSession.token)
	}
}

func TestBiometricTokenMustMatchCurrentProcessSession(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	bridge.biometricAvailable = true
	u.beginMobileSession()
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() error = %v", err)
	}
	u.mobileSession.biometricPending = true
	bridge.biometricToken = "benedict-crew-session-token"
	u.processBiometricResult(layout.Context{})
	if manager.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = true after mismatched biometric token")
	}
	if !manager.IsLocked() || !bridge.stopped {
		t.Fatalf("locked/stopped = (%t, %t), want (true, true)", manager.IsLocked(), bridge.stopped)
	}
}

func TestBiometricUnlockRefreshesAutofillAndResumesPendingRequest(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.autofillCachePath = filepath.Join(t.TempDir(), "autofill-cache.json")
	bridge.biometricAvailable = true
	u.beginMobileSession()
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() error = %v", err)
	}
	u.mobileSession.biometricPending = true
	bridge.biometricPending = true
	bridge.biometricToken = u.mobileSession.token

	u.processBiometricResult(layout.Context{})

	if manager.IsLocked() {
		t.Fatal("manager.IsLocked() = true after biometric unlock")
	}
	if bridge.autofillUnlockCompletions != 1 {
		t.Fatalf("autofillUnlockCompletions = %d, want 1", bridge.autofillUnlockCompletions)
	}
	assertBellagioAutofillCache(t, u.autofillCachePath)
}

func assertBellagioAutofillCache(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(autofill cache) error = %v", err)
	}
	var cache autofillcache.File
	if err := json.Unmarshal(data, &cache); err != nil {
		t.Fatalf("Unmarshal(autofill cache) error = %v", err)
	}
	if len(cache.Entries) != 1 || cache.Entries[0].Username != "rusty.ryan" || cache.Entries[0].Password == "" {
		t.Fatalf("autofill cache = %#v, want restored Bellagio credential", cache.Entries)
	}
}

func TestExplicitMobileLockStopsQuickUnlockSession(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.beginMobileSession()
	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() error = %v", err)
	}
	if !manager.IsLocked() || manager.QuickUnlockAvailable() {
		t.Fatalf("locked/quick = (%t, %t), want (true, false)", manager.IsLocked(), manager.QuickUnlockAvailable())
	}
	if !bridge.stopped {
		t.Fatal("mobile foreground session was not stopped by explicit lock")
	}
}

func TestMobileSessionAssociatesAndroidAppAndRefreshesAutofillCache(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.autofillCachePath = filepath.Join(t.TempDir(), "autofill-cache.json")
	bridge.autofillAssociation = "bellagio-entry\nandroidapp://com.benedict.bellagio"

	u.processPendingAutofillAssociation()

	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	entry, err := model.EntryByID("bellagio-entry")
	if err != nil {
		t.Fatalf("EntryByID() error = %v", err)
	}
	if got := entry.Fields["ANDROIDAPP1"]; got != "androidapp://com.benedict.bellagio" {
		t.Fatalf("ANDROIDAPP1 = %q, want Benedict app target", got)
	}
	if bridge.autofillAssociation != "" {
		t.Fatalf("pending association = %q, want consumed", bridge.autofillAssociation)
	}
	if !slices.Equal(bridge.autofillAssociationResults, []string{""}) {
		t.Fatalf("association results = %#v, want one successful completion", bridge.autofillAssociationResults)
	}
	cacheData, err := os.ReadFile(u.autofillCachePath)
	if err != nil {
		t.Fatalf("ReadFile(autofill cache) error = %v", err)
	}
	var cache autofillcache.File
	if err := json.Unmarshal(cacheData, &cache); err != nil {
		t.Fatalf("Unmarshal(autofill cache) error = %v", err)
	}
	if len(cache.Entries) != 1 || !slices.Contains(cache.Entries[0].Targets, "androidapp://com.benedict.bellagio") {
		t.Fatalf("autofill cache entries = %#v, want refreshed Benedict app target", cache.Entries)
	}
	if u.state.ErrorMessage != "" {
		t.Fatalf("ErrorMessage = %q, want empty", u.state.ErrorMessage)
	}
}

func TestMobileSessionRejectsMalformedAndroidAppAssociation(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	bridge.autofillAssociation = "rusty-entry\nhttps://bellagio.example.invalid/login"

	u.processPendingAutofillAssociation()

	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	entry, err := model.EntryByID("bellagio-entry")
	if err != nil {
		t.Fatalf("EntryByID() error = %v", err)
	}
	if len(entry.Fields) != 0 {
		t.Fatalf("Fields = %#v, want unchanged", entry.Fields)
	}
	if u.state.ErrorMessage == "" {
		t.Fatal("ErrorMessage is empty, want malformed-association error")
	}
	if len(bridge.autofillAssociationResults) != 1 || bridge.autofillAssociationResults[0] == "" {
		t.Fatalf("association results = %#v, want one user-visible failure", bridge.autofillAssociationResults)
	}
}

func TestParseAndroidAppAssociation(t *testing.T) {
	t.Parallel()

	entryID, target, err := parseAndroidAppAssociation(
		"linus-caldwell-login\nandroidapp://com.caldwell.devices",
	)
	if err != nil {
		t.Fatalf("parseAndroidAppAssociation() error = %v", err)
	}
	if entryID != "linus-caldwell-login" || target != "androidapp://com.caldwell.devices" {
		t.Fatalf("parseAndroidAppAssociation() = (%q, %q), want Linus request", entryID, target)
	}

	for _, raw := range []string{
		"",
		"danny-ocean",
		"danny-ocean\nandroidapp://not a package",
		"danny-ocean\nandroidapp://com.ocean.planning\nextra",
	} {
		if _, _, err := parseAndroidAppAssociation(raw); err == nil {
			t.Errorf("parseAndroidAppAssociation(%q) error = nil, want error", raw)
		}
	}
}

func newMobileSessionTestUI(t *testing.T) (*ui, *session.Manager, *mobileSessionBridgeStub) {
	t.Helper()
	manager := &session.Manager{}
	if err := manager.Create(
		vault.Model{Entries: []vault.Entry{{
			ID:       "bellagio-entry",
			Title:    "Bellagio Vault Console",
			Username: "rusty.ryan",
			Password: "rusty-ryan-night-shift-code",
			URL:      "https://bellagio.example.invalid/login",
		}}},
		vault.MasterKey{Password: "danny-ocean-bellagio"},
	); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	u := newUIWithState("phone", manager, statePaths{})
	bridge := &mobileSessionBridgeStub{}
	u.mobileSession = mobileSessionState{enabled: true, bridge: bridge}
	u.now = func() time.Time { return time.Date(2026, time.August, 27, 12, 0, 0, 0, time.UTC) }
	return u, manager, bridge
}
