package appui

import (
	"errors"
	"testing"
	"time"

	"gioui.org/layout"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

type mobileSessionBridgeStub struct {
	startedTokens      []string
	noteActivityCount  int
	locked             bool
	stopped            bool
	biometricAvailable bool
	biometricToken     string
	biometricError     string
	biometricPending   bool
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

func (s *mobileSessionBridgeStub) ConsumeLockRequest() (bool, error) { return false, nil }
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
	u.quickUnlockSuffix.SetText("ple")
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
}

func TestWrongMobileSuffixStopsSessionAndRequiresMasterKey(t *testing.T) {
	t.Parallel()

	u, manager, bridge := newMobileSessionTestUI(t)
	u.mobileSuffixQuickUnlock = true
	u.beginMobileSession()
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() error = %v", err)
	}
	u.quickUnlockSuffix.SetText("bad")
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
	bridge.biometricToken = "token-from-another-process-session"
	u.processBiometricResult(layout.Context{})
	if manager.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = true after mismatched biometric token")
	}
	if !manager.IsLocked() || !bridge.stopped {
		t.Fatalf("locked/stopped = (%t, %t), want (true, true)", manager.IsLocked(), bridge.stopped)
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

func newMobileSessionTestUI(t *testing.T) (*ui, *session.Manager, *mobileSessionBridgeStub) {
	t.Helper()
	manager := &session.Manager{}
	if err := manager.Create(
		vault.Model{Entries: []vault.Entry{{ID: "entry-1", Title: "Vault Console", Password: "token-1"}}},
		vault.MasterKey{Password: "correct horse battery staple"},
	); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	u := newUIWithSession("phone", manager)
	bridge := &mobileSessionBridgeStub{}
	u.mobileSession = mobileSessionState{enabled: true, bridge: bridge}
	u.now = func() time.Time { return time.Date(2026, time.August, 27, 12, 0, 0, 0, time.UTC) }
	return u, manager, bridge
}
