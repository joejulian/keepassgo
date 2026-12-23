package appui

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
)

const mobileInactivityTimeout = 5 * time.Minute

type quickUnlockSession interface {
	QuickLock() error
	QuickUnlock() error
	QuickUnlockWithSuffix(string) error
	QuickUnlockAvailable() bool
	QuickUnlockSuffixAvailable() bool
}

type mobileSessionPlatform interface {
	Start(string) error
	NoteActivity() error
	ConsumeActivityRequest() (bool, error)
	ConsumeLockRequest() (bool, error)
	ConsumeAutofillAssociation() (string, error)
	CompleteAutofillAssociation(string) error
	CompleteAutofillUnlock() error
	SetLocked(bool) error
	Stop() error
	BiometricAvailable() (bool, error)
	RequestBiometricUnlock() error
	ConsumeBiometricToken() (string, error)
	ConsumeBiometricError() (string, error)
	BiometricPending() (bool, error)
}

type mobileSessionState struct {
	enabled            bool
	bridge             mobileSessionPlatform
	token              string
	lastActivity       time.Time
	biometricAvailable bool
	biometricPending   bool
	activityTag        struct{}
}

func (s *mobileSessionState) lockDue(now time.Time) bool {
	return !s.lastActivity.IsZero() && !now.Before(s.lastActivity.Add(mobileInactivityTimeout))
}

func (u *ui) beginMobileSession() {
	if !u.mobileSession.enabled || u.mobileSession.bridge == nil {
		return
	}
	token, err := newMobileSessionToken()
	if err != nil {
		u.state.ErrorMessage = "Quick Unlock could not create a secure session token."
		return
	}
	u.mobileSession.token = token
	u.mobileSession.lastActivity = u.now()
	u.mobileSession.biometricPending = false
	if err := u.mobileSession.bridge.Start(token); err != nil {
		u.showStatusMessage("The Android vault-session notification could not be started; KeePassGO will still lock while it is visible.")
	}
	available, err := u.mobileSession.bridge.BiometricAvailable()
	if err != nil {
		available = false
	}
	u.mobileSession.biometricAvailable = available
}

func newMobileSessionToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate mobile session token: %w", err)
	}
	defer clear(raw)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (u *ui) stopMobileSession() {
	u.resetQuickUnlockInput()
	if u.mobileSession.bridge != nil {
		_ = u.mobileSession.bridge.Stop()
	}
	u.mobileSession.token = ""
	u.mobileSession.lastActivity = time.Time{}
	u.mobileSession.biometricAvailable = false
	u.mobileSession.biometricPending = false
}

func newQuickUnlockSuffixEditor() *widget.Editor {
	return &widget.Editor{SingleLine: true, Mask: '•', InputHint: key.HintPassword, MaxLen: 3}
}

func (u *ui) resetQuickUnlockInput() {
	// Retire the editor itself so Undo and queued input cannot restore the suffix.
	u.quickUnlockSuffix = newQuickUnlockSuffixEditor()
	u.requestQuickUnlockFocus = false
}

func (u *ui) noteMobileActivity() {
	if !u.mobileSessionActive() || u.isVaultLocked() {
		return
	}
	u.mobileSession.lastActivity = u.now()
	_ = u.mobileSession.bridge.NoteActivity()
}

func (u *ui) mobileSessionActive() bool {
	return u.mobileSession.enabled && u.mobileSession.bridge != nil && u.mobileSession.token != ""
}

func (u *ui) processMobileSession(gtx layout.Context) {
	if !u.mobileSessionActive() {
		return
	}
	activityRequested, err := u.mobileSession.bridge.ConsumeActivityRequest()
	if err != nil {
		u.state.ErrorMessage = "Android vault-activity status could not be read."
	} else if activityRequested && !u.isVaultLocked() {
		u.mobileSession.lastActivity = u.now()
	}
	if u.isVaultLocked() {
		u.processBiometricResult(gtx)
		return
	}
	u.processPendingAutofillAssociation()

	lockRequested, err := u.mobileSession.bridge.ConsumeLockRequest()
	if err != nil {
		u.state.ErrorMessage = "Android vault-session status could not be read."
	}
	deadline := u.mobileSession.lastActivity.Add(mobileInactivityTimeout)
	if lockRequested || u.mobileSession.lockDue(u.now()) {
		if err := u.quickLockAction(); err != nil {
			u.state.ErrorMessage = u.describeActionError("auto-lock vault", err)
			return
		}
		u.syncAutofillCache()
		u.showStatusMessage("Vault quick-locked. Quick Unlock is ready.")
		return
	}
	gtx.Execute(op.InvalidateCmd{At: deadline})
}

func (u *ui) refreshMobileAutofillAfterUnlock() {
	if !u.mobileSession.enabled || u.mobileSession.bridge == nil {
		return
	}
	u.syncAutofillCache()
	if err := u.mobileSession.bridge.CompleteAutofillUnlock(); err != nil {
		u.state.ErrorMessage = "Android could not resume the pending Autofill request."
	}
}

func (u *ui) processPendingAutofillAssociation() {
	rawRequest, err := u.mobileSession.bridge.ConsumeAutofillAssociation()
	if err != nil {
		u.state.ErrorMessage = "Android app association status could not be read."
		return
	}
	if rawRequest == "" {
		return
	}
	entryID, target, err := parseAndroidAppAssociation(rawRequest)
	if err != nil {
		u.state.ErrorMessage = "Android sent an invalid app association request."
		u.completeAutofillAssociation("KeePassGO could not verify this app association.")
		return
	}
	field, added, err := u.state.AssociateAndroidApp(entryID, target)
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("associate Android app", err)
		u.completeAutofillAssociation("KeePassGO could not add this app to the vault entry.")
		return
	}
	if added {
		u.syncAutofillCache()
		u.showStatusMessage("Added this app to the vault entry as " + field + ".")
	}
	u.completeAutofillAssociation("")
}

func (u *ui) completeAutofillAssociation(message string) {
	if err := u.mobileSession.bridge.CompleteAutofillAssociation(message); err != nil {
		u.state.ErrorMessage = "Android could not return to the pending autofill request."
	}
}

func parseAndroidAppAssociation(rawRequest string) (string, string, error) {
	entryID, target, ok := strings.Cut(rawRequest, "\n")
	entryID = strings.TrimSpace(entryID)
	target = strings.TrimSpace(target)
	if !ok || entryID == "" || strings.ContainsAny(entryID, "\r\n") || strings.ContainsAny(target, "\r\n") {
		return "", "", fmt.Errorf("invalid Android app association request")
	}
	if _, err := appstate.NormalizeAndroidAppTarget(target); err != nil {
		return "", "", err
	}
	return entryID, target, nil
}

func (u *ui) processMobilePointerActivity(gtx layout.Context) {
	if !u.mobileSession.enabled {
		return
	}
	for {
		eventValue, ok := gtx.Event(pointer.Filter{Target: &u.mobileSession.activityTag, Kinds: pointer.Press})
		if !ok {
			break
		}
		pointerEvent, ok := eventValue.(pointer.Event)
		if ok && pointerEvent.Kind == pointer.Press {
			u.noteMobileActivity()
		}
	}
}

// pushMobilePointerActivityArea attaches the activity handler to a clip that
// must remain on the operation stack while the rest of the UI is laid out. It
// then observes controls as their parent without preventing their own events.
func (u *ui) pushMobilePointerActivityArea(gtx layout.Context) clip.Stack {
	area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, &u.mobileSession.activityTag)
	return area
}

func (u *ui) quickLockAction() error {
	quickSession, ok := u.state.Session.(quickUnlockSession)
	if !ok {
		return u.lockAction()
	}
	if err := quickSession.QuickLock(); err != nil {
		return err
	}
	u.state.SelectedEntryID = ""
	u.prepareLockedUI()
	if err := u.mobileSession.bridge.SetLocked(true); err != nil {
		u.state.ErrorMessage = "The vault is locked, but the Android notification could not be updated."
	}
	return nil
}

func (u *ui) prepareLockedUI() {
	u.settingsVaultSelectionChanged()
	quickUnlock := u.quickUnlockAvailable()
	u.requestMasterPassFocus = !quickUnlock
	u.requestQuickUnlockFocus = quickUnlock && !u.mobileSession.biometricAvailable && u.quickUnlockSuffixAvailable()
	u.adoptStateCurrentPath()
	u.editingEntry = false
	u.clearPendingEntryTransition()
	u.filter()
	u.loadSelectedEntryIntoEditor()
}

func (u *ui) quickUnlockWithSuffixAction() error {
	quickSession, ok := u.state.Session.(quickUnlockSession)
	if !ok || !u.mobileSuffixQuickUnlock {
		return session.ErrQuickUnlockUnavailable
	}
	suffix := u.quickUnlockSuffix.Text()
	u.resetQuickUnlockInput()
	if err := quickSession.QuickUnlockWithSuffix(suffix); err != nil {
		if errors.Is(err, session.ErrQuickUnlockFailed) {
			u.stopMobileSession()
			u.requestMasterPassFocus = true
		}
		return err
	}
	return u.finishQuickUnlock()
}

func (u *ui) requestBiometricUnlockAction() error {
	if !u.mobileSession.biometricAvailable {
		return errors.New("no enrolled biometric is available on this device")
	}
	if err := u.mobileSession.bridge.RequestBiometricUnlock(); err != nil {
		return err
	}
	u.mobileSession.biometricPending = true
	u.showStatusMessage("Waiting for biometric confirmation…")
	return nil
}

func (u *ui) processBiometricResult(gtx layout.Context) {
	if !u.mobileSession.biometricPending {
		return
	}
	token, err := u.mobileSession.bridge.ConsumeBiometricToken()
	if err != nil {
		u.mobileSession.biometricPending = false
		u.state.ErrorMessage = "Biometric quick-unlock status could not be read."
		return
	}
	if token != "" {
		u.mobileSession.biometricPending = false
		if subtle.ConstantTimeCompare([]byte(token), []byte(u.mobileSession.token)) != 1 {
			u.invalidateQuickUnlock("Biometric quick unlock did not match the active vault session. Use the full master key.")
			return
		}
		quickSession, ok := u.state.Session.(quickUnlockSession)
		if !ok {
			u.invalidateQuickUnlock("Quick Unlock expired. Use the full master key.")
			return
		}
		if err := quickSession.QuickUnlock(); err != nil {
			u.invalidateQuickUnlock("Quick Unlock expired. Use the full master key.")
			return
		}
		if err := u.finishQuickUnlock(); err != nil {
			u.state.ErrorMessage = err.Error()
		}
		return
	}
	message, err := u.mobileSession.bridge.ConsumeBiometricError()
	if err != nil {
		u.mobileSession.biometricPending = false
		u.state.ErrorMessage = "Biometric quick-unlock status could not be read."
		return
	}
	if strings.TrimSpace(message) != "" {
		u.mobileSession.biometricPending = false
		u.state.ErrorMessage = strings.TrimSpace(message)
		return
	}
	pending, err := u.mobileSession.bridge.BiometricPending()
	if err != nil || !pending {
		u.mobileSession.biometricPending = false
		return
	}
	gtx.Execute(op.InvalidateCmd{At: u.now().Add(100 * time.Millisecond)})
}

func (u *ui) invalidateQuickUnlock(message string) {
	if err := u.state.Lock(); err != nil {
		message += " The retained vault key could not be cleared cleanly."
	}
	u.stopMobileSession()
	u.prepareLockedUI()
	u.state.ErrorMessage = message
}

func (u *ui) finishQuickUnlock() error {
	u.settingsVaultSelectionChanged()
	u.mobileSession.biometricPending = false
	if err := u.finishOpeningVault(); err != nil {
		return err
	}
	u.showStatusMessage("Vault unlocked with Quick Unlock.")
	return nil
}

func (u *ui) quickUnlockAvailable() bool {
	quickSession, ok := u.state.Session.(quickUnlockSession)
	return ok && quickSession.QuickUnlockAvailable()
}

func (u *ui) quickUnlockSuffixAvailable() bool {
	quickSession, ok := u.state.Session.(quickUnlockSession)
	return ok && u.mobileSuffixQuickUnlock && quickSession.QuickUnlockSuffixAvailable()
}
