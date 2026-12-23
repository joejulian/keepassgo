package appui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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
}

func (s *passkeyBridgeStub) PasskeyAvailable() (bool, error) { return s.available, nil }

func (s *passkeyBridgeStub) RequestPasskeyCreate(request string) error {
	s.createRequests = append(s.createRequests, request)
	s.pending = true
	return nil
}

func (s *passkeyBridgeStub) RequestPasskeyGet(request string) error {
	s.getRequests = append(s.getRequests, request)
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
	if len(bridge.getRequests) != 1 {
		t.Fatalf("get requests = %d, want 1", len(bridge.getRequests))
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
	if len(bridge.getRequests) != 2 {
		t.Fatalf("get requests after restart = %d, want 2", len(bridge.getRequests))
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

func TestLockedViewRendersOnePasskeyControl(t *testing.T) {
	for _, tc := range []struct {
		name             string
		quick, supported bool
		want             int
	}{
		{name: "full master key", supported: true, want: 1},
		{name: "quick and full master key", quick: true, supported: true, want: 1},
		{name: "unavailable on quick lock", quick: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, manager, _, _ := newPasskeyTestUI(t)
			u.passkeySupported = tc.supported
			lock := manager.Lock
			if tc.quick {
				lock = manager.QuickLock
			}
			if err := lock(); err != nil {
				t.Fatal(err)
			}
			var router input.Router
			gtx := passkeyTestContext()
			gtx.Source = router.Source()
			gtx.Metric = unit.Metric{PxPerDp: 1, PxPerSp: 1}
			viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
			semantic.DescriptionOp("Bellagio vault unlock").Add(gtx.Ops)
			layout.Flex{Axis: layout.Vertical}.Layout(gtx, u.lockedDetailChildren()...)
			viewport.Pop()
			router.Frame(gtx.Ops)
			var count int
			for _, n := range router.AppendSemantics(nil) {
				if n.Desc.Label == "Unlock with Passkey or Security Key" {
					count++
				}
			}
			if count != tc.want {
				t.Errorf("passkey actions = %d, want %d", count, tc.want)
			}
		})
	}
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
