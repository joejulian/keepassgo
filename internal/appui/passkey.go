package appui

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/passkey"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/webauthn"
)

const passkeyRPID = "keepassgo.com"

type passkeyPlatform interface {
	PasskeyAvailable() (bool, error)
	RequestPasskeyCreate(string) error
	RequestPasskeyGet(string) error
	ConsumePasskeyResult() (string, error)
	ConsumePasskeyError() (string, error)
	PasskeyPending() (bool, error)
}

type passkeyFlowKind uint8

const (
	passkeyFlowNone passkeyFlowKind = iota
	passkeyFlowEnrollmentCreate
	passkeyFlowEnrollmentAssertion
	passkeyFlowUnlockCurrent
	passkeyFlowOpenLocal
)

type pendingPasskeyFlow struct {
	kind       passkeyFlowKind
	ceremony   webauthn.Ceremony
	enrollment passkey.Enrollment
	path       string
}

func (u *ui) refreshPasskeyAvailability() {
	u.passkeySupported = false
	if u.passkeyBridge == nil {
		return
	}
	available, err := u.passkeyBridge.PasskeyAvailable()
	if err == nil {
		u.passkeySupported = available
	}
}

func (u *ui) startPasskeyEnrollmentAction(kind passkey.Kind) {
	if !u.securityDialogOpen {
		return
	}
	u.passkeyEnrollmentError = ""
	if err := u.startPasskeyEnrollment(kind); err != nil {
		u.showPasskeyEnrollmentError(kind, u.describeActionError("enroll passkey", err))
	}
}

func (u *ui) startPasskeyEnrollment(kind passkey.Kind) error {
	if !u.passkeySupported || u.passkeyBridge == nil {
		return errors.New("passkeys require Android 14 or newer with Credential Manager enabled")
	}
	if u.passkeyFlow.kind != passkeyFlowNone {
		return errors.New("another passkey request is already active")
	}
	if _, err := u.state.Session.Current(); err != nil {
		return fmt.Errorf("unlock the vault before adding a passkey: %w", err)
	}

	label := strings.TrimSpace(u.passkeyLabel.Text())
	if label == "" {
		if kind == passkey.KindSecurityKey {
			label = "Security key"
		} else {
			label = "This phone"
		}
	}
	prfSalt := make([]byte, passkey.PRFSaltSize)
	if _, err := rand.Read(prfSalt); err != nil {
		return fmt.Errorf("generate passkey salt: %w", err)
	}
	enrollment := passkey.Enrollment{
		Label:   label,
		Kind:    kind,
		RPID:    passkeyRPID,
		PRFSalt: prfSalt,
	}
	ceremony, err := webauthn.NewRegistration(label, kind, passkeyRPID, prfSalt, rand.Reader)
	if err != nil {
		clear(prfSalt)
		return err
	}
	u.passkeyFlow = pendingPasskeyFlow{
		kind:       passkeyFlowEnrollmentCreate,
		ceremony:   ceremony,
		enrollment: enrollment,
	}
	if err := u.passkeyBridge.RequestPasskeyCreate(ceremony.RequestJSON); err != nil {
		u.clearPasskeyFlow()
		return err
	}
	return nil
}

func (u *ui) startPasskeyUnlockAction() {
	if !u.passkeySupported || u.passkeyBridge == nil {
		u.state.ErrorMessage = "Passkeys require Android 14 or newer with Credential Manager enabled."
		return
	}
	if u.passkeyFlow.kind != passkeyFlowNone {
		return
	}

	manager, managerOK := u.state.Session.(*session.Manager)
	if managerOK && manager.HasVault() && manager.IsLocked() {
		options, err := u.state.PasskeyUnlockOptions()
		if err != nil {
			u.state.ErrorMessage = u.describeActionError("unlock vault with passkey", err)
			return
		}
		u.beginPasskeyAuthentication(passkeyFlowUnlockCurrent, options, "")
		return
	}

	if strings.TrimSpace(u.lifecycleMode) != "local" {
		u.state.ErrorMessage = "Select the local or cached vault file before unlocking it with a passkey."
		return
	}
	path := strings.TrimSpace(u.vaultPath.Text())
	if path == "" {
		u.state.ErrorMessage = errVaultPathRequired
		return
	}
	options, err := session.LocalPasskeyUnlockOptions(path)
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("unlock vault with passkey", err)
		return
	}
	u.beginPasskeyAuthentication(passkeyFlowOpenLocal, options, path)
}

func (u *ui) beginPasskeyAuthentication(kind passkeyFlowKind, options []passkey.Enrollment, path string) {
	ceremony, err := webauthn.NewAuthentication(options, rand.Reader)
	if err != nil {
		u.state.ErrorMessage = u.describeActionError("unlock vault with passkey", err)
		return
	}
	u.passkeyFlow = pendingPasskeyFlow{kind: kind, ceremony: ceremony, path: path}
	if err := u.passkeyBridge.RequestPasskeyGet(ceremony.RequestJSON); err != nil {
		u.clearPasskeyFlow()
		u.state.ErrorMessage = u.describeActionError("unlock vault with passkey", err)
		return
	}
	u.state.ErrorMessage = ""
	u.showStatusMessage("Waiting for passkey confirmation…")
}

func (u *ui) processPasskeyResult(gtx layout.Context) {
	if u.passkeyFlow.kind == passkeyFlowNone || u.passkeyBridge == nil {
		return
	}
	response, err := u.passkeyBridge.ConsumePasskeyResult()
	if err != nil {
		u.failPasskeyFlow("Android passkey status could not be read.")
		return
	}
	if response != "" {
		u.handlePasskeyResponse(response)
		return
	}
	message, err := u.passkeyBridge.ConsumePasskeyError()
	if err != nil {
		u.failPasskeyFlow("Android passkey status could not be read.")
		return
	}
	if strings.TrimSpace(message) != "" {
		u.failPasskeyFlow(strings.TrimSpace(message))
		return
	}
	pending, err := u.passkeyBridge.PasskeyPending()
	if err != nil {
		u.failPasskeyFlow("Android passkey status could not be read.")
		return
	}
	if !pending {
		u.failPasskeyFlow("The passkey request ended without a result.")
		return
	}
	gtx.Execute(op.InvalidateCmd{At: u.now().Add(100 * time.Millisecond)})
}

func (u *ui) handlePasskeyResponse(response string) {
	switch u.passkeyFlow.kind {
	case passkeyFlowEnrollmentCreate:
		u.handlePasskeyRegistrationResponse(response)
	case passkeyFlowEnrollmentAssertion:
		u.handlePasskeyEnrollmentAssertion(response)
	case passkeyFlowUnlockCurrent, passkeyFlowOpenLocal:
		result, err := webauthn.ParseResponse(response, webauthn.OperationGet, u.passkeyFlow.ceremony.Challenge)
		if err != nil {
			u.failPasskeyFlow(passkeyResponseError(err))
			return
		}
		u.completePasskeyUnlock(result)
	default:
		u.failPasskeyFlow("KeePassGO received an unexpected passkey response.")
	}
}

func (u *ui) handlePasskeyRegistrationResponse(response string) {
	result, err := webauthn.ParseResponse(response, webauthn.OperationCreate, u.passkeyFlow.ceremony.Challenge)
	if err == nil {
		u.passkeyFlow.enrollment.CredentialID = slices.Clone(result.CredentialID)
		u.completePasskeyEnrollment(result.PRFOutput)
		return
	}
	if !errors.Is(err, webauthn.ErrPRFResultUnavailable) || len(result.CredentialID) == 0 {
		u.failPasskeyFlow(passkeyResponseError(err))
		return
	}

	u.passkeyFlow.enrollment.CredentialID = slices.Clone(result.CredentialID)
	ceremony, ceremonyErr := webauthn.NewAuthentication([]passkey.Enrollment{u.passkeyFlow.enrollment}, rand.Reader)
	if ceremonyErr != nil {
		u.failPasskeyFlow(ceremonyErr.Error())
		return
	}
	clear(u.passkeyFlow.ceremony.Challenge)
	u.passkeyFlow.kind = passkeyFlowEnrollmentAssertion
	u.passkeyFlow.ceremony = ceremony
	if requestErr := u.passkeyBridge.RequestPasskeyGet(ceremony.RequestJSON); requestErr != nil {
		u.failPasskeyFlow(requestErr.Error())
		return
	}
}

func (u *ui) handlePasskeyEnrollmentAssertion(response string) {
	result, err := webauthn.ParseResponse(response, webauthn.OperationGet, u.passkeyFlow.ceremony.Challenge)
	if err != nil {
		u.failPasskeyFlow(passkeyResponseError(err))
		return
	}
	if !bytes.Equal(result.CredentialID, u.passkeyFlow.enrollment.CredentialID) {
		clear(result.PRFOutput)
		u.failPasskeyFlow("Android returned a different passkey than the one being enrolled.")
		return
	}
	u.completePasskeyEnrollment(result.PRFOutput)
}

func (u *ui) completePasskeyEnrollment(prfOutput []byte) {
	defer clear(prfOutput)
	enrollment := u.passkeyFlow.enrollment
	if err := u.state.EnrollPasskey(enrollment, prfOutput); err != nil {
		u.failPasskeyFlow(u.describeActionError("enroll passkey", err))
		return
	}
	label := enrollment.Label
	u.clearPasskeyFlow()
	u.passkeyLabel.SetText("")
	u.passkeyEnrollmentError = ""
	u.showStatusMessage("Passkey \"" + label + "\" can now unlock this vault.")
}

func (u *ui) removePasskeyAction(enrollment passkey.Enrollment) {
	if err := u.state.RemovePasskey(enrollment.CredentialID); err != nil {
		u.state.ErrorMessage = u.describeActionError("remove passkey", err)
		return
	}
	remaining := u.state.PasskeyAuthenticators()
	u.ensurePasskeyRemoveClickables(len(remaining))
	u.state.ErrorMessage = ""
	if len(remaining) == 0 {
		u.showStatusMessage("Passkey unlock disabled. Your master password and key file still work.")
		return
	}
	u.showStatusMessage("Passkey \"" + enrollment.Label + "\" removed from this vault.")
}

func (u *ui) completePasskeyUnlock(result webauthn.Result) {
	kind := u.passkeyFlow.kind
	path := u.passkeyFlow.path
	credentialID := slices.Clone(result.CredentialID)
	prfOutput := slices.Clone(result.PRFOutput)
	clear(result.PRFOutput)
	u.clearPasskeyFlow()

	manager, ok := u.state.Session.(*session.Manager)
	if !ok {
		clear(prfOutput)
		u.state.ErrorMessage = "The current vault session does not support passkey unlock."
		return
	}
	if kind == passkeyFlowOpenLocal {
		u.openLocalVaultWithPasskey(manager, path, credentialID, prfOutput)
		return
	}
	u.unlockCurrentVaultWithPasskey(manager, credentialID, prfOutput)
}

func (u *ui) unlockCurrentVaultWithPasskey(manager *session.Manager, credentialID, prfOutput []byte) {
	encoded := manager.EncodedBytes()
	u.runBackgroundAction("unlock vault with passkey", func() (func() error, error) {
		defer clear(prfOutput)
		prepared, err := session.PreparePasskeyUnlock(encoded, credentialID, prfOutput)
		if err != nil {
			return nil, err
		}
		return func() error {
			if u.state.Session != manager {
				return errors.New("the selected vault changed during passkey unlock")
			}
			manager.ApplyPreparedUnlock(prepared)
			u.consumeSessionWarning()
			u.resetPasswordPeek()
			u.adoptStateCurrentPath()
			u.loadSecuritySettingsFromSession()
			return u.finishOpeningVault()
		}, nil
	})
}

func (u *ui) openLocalVaultWithPasskey(manager *session.Manager, path string, credentialID, prfOutput []byte) {
	u.lastLifecycleAction = "open vault"
	u.runBackgroundAction("open vault with passkey", func() (func() error, error) {
		defer clear(prfOutput)
		prepared, err := session.PrepareLocalPasskeyOpen(path, credentialID, prfOutput)
		if err != nil {
			return nil, err
		}
		return func() error {
			if u.state.Session != manager {
				return errors.New("the selected vault changed during passkey unlock")
			}
			manager.ApplyPreparedLocalOpen(prepared)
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

func (u *ui) failPasskeyFlow(message string) {
	flowKind, enrollmentKind := u.passkeyFlow.kind, u.passkeyFlow.enrollment.Kind
	u.clearPasskeyFlow()
	switch flowKind {
	case passkeyFlowEnrollmentCreate, passkeyFlowEnrollmentAssertion:
		u.showPasskeyEnrollmentError(enrollmentKind, message)
		return
	}
	u.state.StatusMessage = ""
	u.statusExpiresAt = time.Time{}
	u.state.ErrorMessage = strings.TrimSpace(message)
}

func (u *ui) showPasskeyEnrollmentError(kind passkey.Kind, message string) {
	if u.securityDialogOpen {
		u.passkeyEnrollmentError = "Couldn't add " + passkeyKindLabel(kind) + ": " + strings.TrimSpace(message)
	}
}

func (u *ui) clearPasskeyFlow() {
	clear(u.passkeyFlow.ceremony.Challenge)
	clear(u.passkeyFlow.enrollment.CredentialID)
	clear(u.passkeyFlow.enrollment.PRFSalt)
	u.passkeyFlow = pendingPasskeyFlow{}
}

func passkeyResponseError(err error) string {
	if errors.Is(err, webauthn.ErrPRFResultUnavailable) || errors.Is(err, webauthn.ErrPRFUnsupported) {
		return "This authenticator does not provide the PRF/hmac-secret capability required for vault unlock."
	}
	return "Android returned an invalid passkey response."
}

func (u *ui) passkeyUnlockButton(gtx layout.Context) layout.Dimensions {
	if !u.passkeySupported {
		return layout.Dimensions{}
	}
	label := "Unlock with Passkey or Security Key"
	if u.passkeyFlow.kind == passkeyFlowUnlockCurrent || u.passkeyFlow.kind == passkeyFlowOpenLocal {
		label = "Waiting for Passkey…"
	}
	return tonedButton(gtx, u.theme, &u.passkeyUnlockVault, label)
}

func (u *ui) passkeySettingsCard(gtx layout.Context) layout.Dimensions {
	if !u.passkeySupported || !u.hasOpenVault() || u.isVaultLocked() {
		return layout.Dimensions{}
	}
	authenticators := u.state.PasskeyAuthenticators()
	removeClicks := u.ensurePasskeyRemoveClickables(len(authenticators))
	return compactCard(gtx, func(gtx layout.Context) layout.Dimensions {
		rows := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				label := material.Label(u.theme, unit.Sp(13), "PASSKEY UNLOCK")
				label.Color = accentColor
				return label.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				label := material.Label(u.theme, unit.Sp(12), "Add this phone's OS passkey or a FIDO2 security key such as a YubiKey. Your existing master password and key file keep working.")
				label.Color = mutedColor
				return label.Layout(gtx)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			layout.Rigid(labeledEditorHelp(u.theme, "Authenticator name", "Use a name that identifies the phone or physical key.", &u.passkeyLabel, false)),
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			layout.Rigid(u.passkeyEnrollmentFeedback),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return tonedButton(gtx, u.theme, &u.enrollPlatformPasskey, "Add Phone Passkey")
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return tonedButton(gtx, u.theme, &u.enrollSecurityKey, "Add Security Key / YubiKey")
			}),
		}
		if len(authenticators) > 0 {
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					label := material.Label(u.theme, unit.Sp(12), "Enrolled authenticators")
					label.Color = mutedColor
					return label.Layout(gtx)
				}),
			)
			for i := range authenticators {
				authenticator := authenticators[i]
				removeClick := &removeClicks[i]
				rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							label := material.Body2(u.theme, "• "+authenticator.Label+" ("+passkeyKindLabel(authenticator.Kind)+")")
							return label.Layout(gtx)
						}),
						layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return compactTonedButton(gtx, u.theme, removeClick, "Remove")
						}),
					)
				}))
			}
		}
		return layout.UniformInset(unit.Dp(10)).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
}

func (u *ui) passkeyEnrollmentFeedback(gtx layout.Context) layout.Dimensions {
	message := u.passkeyEnrollmentError
	if message == "" {
		switch u.passkeyFlow.kind {
		case passkeyFlowEnrollmentCreate:
			message = "Waiting for Android to create the passkey…"
		case passkeyFlowEnrollmentAssertion:
			message = "Passkey created. Confirm it once more to finish setup…"
		default:
			return layout.Dimensions{}
		}
	}
	return layout.Inset{Bottom: unit.Dp(8)}.Layout(gtx, material.Body2(u.theme, message).Layout)
}

func (u *ui) ensurePasskeyRemoveClickables(count int) []widget.Clickable {
	if count <= 0 {
		u.passkeyRemoveAuthenticators = nil
		return nil
	}
	if len(u.passkeyRemoveAuthenticators) == count {
		return u.passkeyRemoveAuthenticators
	}
	clicks := make([]widget.Clickable, count)
	copy(clicks, u.passkeyRemoveAuthenticators)
	u.passkeyRemoveAuthenticators = clicks
	return clicks
}

func passkeyKindLabel(kind passkey.Kind) string {
	if kind == passkey.KindSecurityKey {
		return "security key"
	}
	return "phone passkey"
}
