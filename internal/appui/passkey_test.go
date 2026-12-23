package appui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/passkey"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

type passkeyBridgeStub struct {
	available      bool
	createRequests []string
	getRequests    []string
	result         string
	errorMessage   string
	pending        bool
	createErr      error
	getErr         error
}

func (s *passkeyBridgeStub) PasskeyAvailable() (bool, error) { return s.available, nil }

func (s *passkeyBridgeStub) RequestPasskeyCreate(request string) error {
	s.createRequests = append(s.createRequests, request)
	if s.createErr != nil {
		return s.createErr
	}
	s.pending = true
	return nil
}

func (s *passkeyBridgeStub) RequestPasskeyGet(request string) error {
	s.getRequests = append(s.getRequests, request)
	if s.getErr != nil {
		return s.getErr
	}
	s.pending = true
	return nil
}

func (s *passkeyBridgeStub) ConsumePasskeyResult() (string, error) {
	result := s.result
	s.result = ""
	return result, nil
}

func (s *passkeyBridgeStub) ConsumePasskeyError() (string, error) {
	message := s.errorMessage
	s.errorMessage = ""
	return message, nil
}

func (s *passkeyBridgeStub) PasskeyPending() (bool, error) { return s.pending, nil }

func (s *passkeyBridgeStub) complete(response string) {
	s.result = response
	s.pending = false
}

func TestPasskeyEnrollmentStartFailureStaysInSettings(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind passkey.Kind
	}{
		{name: "phone passkey", kind: passkey.KindPlatform},
		{name: "security key", kind: passkey.KindSecurityKey},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u, _, bridge, _ := newPasskeyTestUI(t)
			gtx := passkeyTestContext()
			u.openSecuritySettings.Click()
			u.handleHeaderAndDialogClicks(gtx)
			bridge.createErr = errors.New("Bellagio prompt could not start")
			if tt.kind == passkey.KindPlatform {
				u.enrollPlatformPasskey.Click()
			} else {
				u.enrollSecurityKey.Click()
			}
			u.handleSettingsClicks(gtx)

			want := "Couldn't add " + tt.name + ": Bellagio prompt could not start"
			if got := u.passkeyEnrollmentError; got != want {
				t.Errorf("Settings feedback after starting %s = %q, want %q", tt.name, got, want)
			}
			if got := u.state.ErrorMessage; got != "" {
				t.Errorf("vault error after starting %s = %q, want empty", tt.name, got)
			}
			if got := u.passkeyFlow.kind; got != passkeyFlowNone {
				t.Errorf("flow after starting %s = %v, want none", tt.name, got)
			}
		})
	}
}

func TestPhonePasskeyAsyncFailureIsRenderedAndClearedOnReopen(t *testing.T) {
	u, _, bridge, _ := newPasskeyTestUI(t)
	gtx := passkeyTestContext()
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	u.enrollPlatformPasskey.Click()
	u.handleSettingsClicks(gtx)
	bridge.errorMessage = "  Bellagio provider denied the request  "
	bridge.pending = false
	u.processPasskeyResult(gtx)

	const want = "Couldn't add phone passkey: Bellagio provider denied the request"
	gtx.Reset()
	gtx.Constraints = layout.Constraints{Max: image.Pt(320, 700)}
	gtx.Metric = unit.Metric{PxPerDp: 1, PxPerSp: 1}
	viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	semantic.DescriptionOp("Bellagio passkey controls").Add(gtx.Ops)
	u.passkeySettingsCard(gtx)
	viewport.Pop()
	var router input.Router
	router.Frame(gtx.Ops)
	var errorBounds, phoneBounds, securityKeyBounds image.Rectangle
	for _, node := range router.AppendSemantics(nil) {
		switch node.Desc.Label {
		case want:
			errorBounds = node.Desc.Bounds
		case "Add Phone Passkey":
			phoneBounds = node.Desc.Bounds
		case "Add Security Key / YubiKey":
			securityKeyBounds = node.Desc.Bounds
		}
	}
	if errorBounds.Empty() || phoneBounds.Empty() || securityKeyBounds.Empty() ||
		errorBounds.Min.Y >= phoneBounds.Min.Y || errorBounds.Min.Y >= securityKeyBounds.Min.Y {
		t.Errorf("passkey card after Android failure = error %v, phone %v, security key %v; want the error above both controls", errorBounds, phoneBounds, securityKeyBounds)
	}
	if got := u.state.ErrorMessage; got != "" {
		t.Errorf("vault error after Android enrollment failure = %q, want empty", got)
	}
	u.handlePhoneBack()
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	if got := u.passkeyEnrollmentError; got != "" || !u.securityDialogOpen {
		t.Errorf("reopen Settings = (open %t, feedback %q), want (true, empty)", u.securityDialogOpen, got)
	}
}

func TestPasskeyEnrollmentFailureAfterLeavingSettingsDoesNotLeak(t *testing.T) {
	u, _, bridge, _ := newPasskeyTestUI(t)
	gtx := passkeyTestContext()
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	u.enrollPlatformPasskey.Click()
	u.handleSettingsClicks(gtx)
	u.closeSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	bridge.errorMessage = "Bellagio provider responded after Close"
	u.processPasskeyResult(gtx)
	if got := u.state.ErrorMessage; got != "" {
		t.Errorf("vault error after Android enrollment failure with Settings closed = %q, want empty", got)
	}
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	if got := u.passkeyEnrollmentError; got != "" {
		t.Errorf("reopen Settings after a late enrollment failure = %q, want empty", got)
	}
}

func TestSecurityKeyFollowUpInvokeFailureStaysInSettings(t *testing.T) {
	u, _, bridge, _ := newPasskeyTestUI(t)
	gtx := passkeyTestContext()
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	u.enrollSecurityKey.Click()
	u.handleSettingsClicks(gtx)
	bridge.getErr = errors.New("Rusty's key confirmation could not start")
	bridge.complete(passkeyCredentialResponse(t, "webauthn.create", u.passkeyFlow.ceremony.Challenge, []byte("rusty-bellagio-key"), nil, false))
	u.processPasskeyResult(gtx)
	const want = "Couldn't add security key: Rusty's key confirmation could not start"
	if got := u.passkeyEnrollmentError; got != want {
		t.Errorf("Settings feedback after security key confirmation failure = %q, want %q", got, want)
	}
	if got := u.state.ErrorMessage; got != "" {
		t.Errorf("vault error after security key confirmation failure = %q, want empty", got)
	}
	u.enrollSecurityKey.Click()
	u.handleSettingsClicks(gtx)
	if got := u.passkeyEnrollmentError; got != "" || u.passkeyFlow.kind != passkeyFlowEnrollmentCreate {
		t.Errorf("retry security key enrollment = (feedback %q, flow %v), want (empty, enrollment create)", got, u.passkeyFlow.kind)
	}
}

func TestPhonePasskeyEnrollmentAndFullUnlock(t *testing.T) {
	t.Parallel()

	u, manager, bridge, path := newPasskeyTestUI(t)
	u.passkeyLabel.SetText("Danny's phone")
	if err := u.startPasskeyEnrollment(passkey.KindPlatform); err != nil {
		t.Fatalf("startPasskeyEnrollment() error = %v", err)
	}
	if len(bridge.createRequests) != 1 {
		t.Fatalf("create requests = %d, want 1", len(bridge.createRequests))
	}
	assertAuthenticatorAttachment(t, bridge.createRequests[0], "platform")

	credentialID := []byte("danny-phone-credential")
	prfOutput := bytes.Repeat([]byte{0x41}, passkey.PRFOutputSize)
	bridge.complete(passkeyCredentialResponse(t, "webauthn.create", u.passkeyFlow.ceremony.Challenge, credentialID, prfOutput, true))
	u.processPasskeyResult(passkeyTestContext())

	authenticators := manager.PasskeyAuthenticators()
	if len(authenticators) != 1 || authenticators[0].Label != "Danny's phone" {
		t.Fatalf("PasskeyAuthenticators() = %#v, want Danny's phone", authenticators)
	}
	if err := manager.Lock(); err != nil {
		t.Fatalf("Lock() error = %v", err)
	}
	u.startPasskeyUnlockAction()
	const bridgeUnlockFailure = "Bellagio unlock confirmation failed"
	bridge.errorMessage = bridgeUnlockFailure
	bridge.pending = false
	u.processPasskeyResult(passkeyTestContext())
	if got := u.state.ErrorMessage; got != bridgeUnlockFailure {
		t.Errorf("vault error after passkey unlock failure = %q, want %q", got, bridgeUnlockFailure)
	}
	if got := u.passkeyEnrollmentError; got != "" {
		t.Errorf("Settings feedback after passkey unlock failure = %q, want empty", got)
	}
	u.startPasskeyUnlockAction()
	if len(bridge.getRequests) != 2 {
		t.Fatalf("get requests = %d, want 2", len(bridge.getRequests))
	}
	bridge.complete(passkeyCredentialResponse(t, "webauthn.get", u.passkeyFlow.ceremony.Challenge, credentialID, prfOutput, true))
	u.processPasskeyResult(passkeyTestContext())
	u.applyNextBackgroundResult(t)
	if manager.IsLocked() {
		t.Fatal("manager.IsLocked() = true after passkey unlock")
	}

	var reopened session.Manager
	restarted := newUIWithSession("phone", &reopened)
	restarted.passkeyBridge = bridge
	restarted.passkeySupported = true
	restarted.vaultPath.SetText(path)
	restarted.startPasskeyUnlockAction()
	if len(bridge.getRequests) != 3 {
		t.Fatalf("get requests after restart = %d, want 3", len(bridge.getRequests))
	}
	bridge.complete(passkeyCredentialResponse(t, "webauthn.get", restarted.passkeyFlow.ceremony.Challenge, credentialID, prfOutput, true))
	restarted.processPasskeyResult(passkeyTestContext())
	restarted.applyNextBackgroundResult(t)
	model, err := reopened.Current()
	if err != nil {
		t.Fatalf("Current() after restarted passkey open error = %v", err)
	}
	if len(model.Entries) != 1 || model.Entries[0].Title != "Bellagio Vault Console" {
		t.Fatalf("Current().Entries = %#v, want Bellagio vault", model.Entries)
	}
}

func TestSecurityKeyEnrollmentUsesFollowUpAssertionWhenPRFIsDeferred(t *testing.T) {
	t.Parallel()

	u, manager, bridge, _ := newPasskeyTestUI(t)
	u.passkeyLabel.SetText("Rusty's YubiKey")
	if err := u.startPasskeyEnrollment(passkey.KindSecurityKey); err != nil {
		t.Fatalf("startPasskeyEnrollment() error = %v", err)
	}
	assertAuthenticatorAttachment(t, bridge.createRequests[0], "cross-platform")

	credentialID := []byte("rusty-yubikey-credential")
	createChallenge := append([]byte(nil), u.passkeyFlow.ceremony.Challenge...)
	bridge.complete(passkeyCredentialResponse(t, "webauthn.create", createChallenge, credentialID, nil, false))
	u.processPasskeyResult(passkeyTestContext())
	if u.passkeyFlow.kind != passkeyFlowEnrollmentAssertion || len(bridge.getRequests) != 1 {
		t.Fatalf("follow-up flow = (%d, %d requests), want enrollment assertion and one request", u.passkeyFlow.kind, len(bridge.getRequests))
	}

	prfOutput := bytes.Repeat([]byte{0x51}, passkey.PRFOutputSize)
	bridge.complete(passkeyCredentialResponse(t, "webauthn.get", u.passkeyFlow.ceremony.Challenge, credentialID, prfOutput, true))
	u.processPasskeyResult(passkeyTestContext())
	authenticators := manager.PasskeyAuthenticators()
	if len(authenticators) != 1 || authenticators[0].Kind != passkey.KindSecurityKey {
		t.Fatalf("PasskeyAuthenticators() = %#v, want enrolled security key", authenticators)
	}
}

func TestRemovingLastPasskeyDisablesPasskeyUnlock(t *testing.T) {
	t.Parallel()

	u, manager, bridge, path := newPasskeyTestUI(t)
	if err := u.startPasskeyEnrollment(passkey.KindPlatform); err != nil {
		t.Fatalf("startPasskeyEnrollment() error = %v", err)
	}
	credentialID := []byte("danny-removable-phone")
	prfOutput := bytes.Repeat([]byte{0x81}, passkey.PRFOutputSize)
	bridge.complete(passkeyCredentialResponse(t, "webauthn.create", u.passkeyFlow.ceremony.Challenge, credentialID, prfOutput, true))
	u.processPasskeyResult(passkeyTestContext())
	authenticators := manager.PasskeyAuthenticators()
	if len(authenticators) != 1 {
		t.Fatalf("PasskeyAuthenticators() = %#v, want one phone", authenticators)
	}

	u.removePasskeyAction(authenticators[0])
	if got := manager.PasskeyAuthenticators(); len(got) != 0 {
		t.Fatalf("PasskeyAuthenticators() after removal = %#v, want none", got)
	}
	options, err := session.LocalPasskeyUnlockOptions(path)
	if err == nil || len(options) != 0 {
		t.Fatalf("LocalPasskeyUnlockOptions() after removal = (%#v, %v), want disabled", options, err)
	}
}

func newPasskeyTestUI(t *testing.T) (*ui, *session.Manager, *passkeyBridgeStub, string) {
	t.Helper()
	manager := &session.Manager{}
	if err := manager.Create(vault.Model{Entries: []vault.Entry{{
		ID:       "bellagio-entry",
		Title:    "Bellagio Vault Console",
		Password: "left-left-right",
	}}}, vault.MasterKey{Password: "eleven-person-crew", KeyFileData: []byte("blueprint-key")}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if err := manager.SaveAs(path); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}
	u := newUIWithSession("phone", manager)
	bridge := &passkeyBridgeStub{available: true}
	u.passkeyBridge = bridge
	u.passkeySupported = true
	return u, manager, bridge, path
}

func (u *ui) applyNextBackgroundResult(t *testing.T) {
	t.Helper()
	select {
	case result := <-u.backgroundResults:
		u.applyBackgroundResult(result)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for passkey unlock")
	}
}

func passkeyTestContext() layout.Context {
	return layout.Context{Ops: new(op.Ops), Constraints: layout.Exact(image.Pt(412, 915))}
}

func assertAuthenticatorAttachment(t *testing.T, requestJSON, want string) {
	t.Helper()
	var request struct {
		AuthenticatorSelection struct {
			Attachment string `json:"authenticatorAttachment"`
		} `json:"authenticatorSelection"`
	}
	if err := json.Unmarshal([]byte(requestJSON), &request); err != nil {
		t.Fatalf("json.Unmarshal(registration request) error = %v", err)
	}
	if request.AuthenticatorSelection.Attachment != want {
		t.Fatalf("authenticatorAttachment = %q, want %q", request.AuthenticatorSelection.Attachment, want)
	}
}

func passkeyCredentialResponse(t *testing.T, ceremonyType string, challenge, credentialID, prfOutput []byte, includePRF bool) string {
	t.Helper()
	clientData, err := json.Marshal(map[string]string{
		"type":      ceremonyType,
		"challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"origin":    "android:apk-key-hash:public-test-fixture",
	})
	if err != nil {
		t.Fatalf("json.Marshal(client data) error = %v", err)
	}
	response := map[string]any{
		"id":    base64.RawURLEncoding.EncodeToString(credentialID),
		"rawId": base64.RawURLEncoding.EncodeToString(credentialID),
		"type":  "public-key",
		"response": map[string]string{
			"clientDataJSON": base64.RawURLEncoding.EncodeToString(clientData),
		},
	}
	if includePRF || ceremonyType == "webauthn.create" {
		prf := map[string]any{"enabled": true}
		if includePRF {
			prf["results"] = map[string]string{
				"first": base64.RawURLEncoding.EncodeToString(prfOutput),
			}
		}
		response["clientExtensionResults"] = map[string]any{
			"prf": prf,
		}
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("json.Marshal(credential response) error = %v", err)
	}
	return string(encoded)
}
