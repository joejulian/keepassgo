package webauthn

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"git.julianfamily.org/keepassgo/internal/passkey"
)

func TestNewRegistrationRequestsPRFForSelectedAuthenticator(t *testing.T) {
	t.Parallel()

	prfSalt := bytes.Repeat([]byte{0x11}, passkey.PRFSaltSize)
	ceremony, err := NewRegistration(
		"Danny's phone",
		passkey.KindPlatform,
		"keepassgo.com",
		prfSalt,
		bytes.NewReader(testCeremonyRandom(128)),
	)
	if err != nil {
		t.Fatalf("NewRegistration(platform) error = %v", err)
	}
	var request map[string]any
	if err := json.Unmarshal([]byte(ceremony.RequestJSON), &request); err != nil {
		t.Fatalf("json.Unmarshal(registration request) error = %v", err)
	}
	if got := request["challenge"]; got != base64.RawURLEncoding.EncodeToString(ceremony.Challenge) {
		t.Errorf("registration challenge = %v, want encoded ceremony challenge", got)
	}
	authenticator := request["authenticatorSelection"].(map[string]any)
	if got := authenticator["authenticatorAttachment"]; got != "platform" {
		t.Errorf("authenticatorAttachment = %v, want platform", got)
	}
	extensions := request["extensions"].(map[string]any)
	prf := extensions["prf"].(map[string]any)
	eval := prf["eval"].(map[string]any)
	if got := eval["first"]; got != base64.RawURLEncoding.EncodeToString(prfSalt) {
		t.Errorf("PRF first salt = %v, want encoded input salt", got)
	}

	securityKey, err := NewRegistration(
		"Rusty's YubiKey",
		passkey.KindSecurityKey,
		"keepassgo.com",
		prfSalt,
		bytes.NewReader(testCeremonyRandom(128)),
	)
	if err != nil {
		t.Fatalf("NewRegistration(security key) error = %v", err)
	}
	if err := json.Unmarshal([]byte(securityKey.RequestJSON), &request); err != nil {
		t.Fatalf("json.Unmarshal(security-key request) error = %v", err)
	}
	authenticator = request["authenticatorSelection"].(map[string]any)
	if got := authenticator["authenticatorAttachment"]; got != "cross-platform" {
		t.Errorf("security-key authenticatorAttachment = %v, want cross-platform", got)
	}
}

func TestNewAuthenticationMapsEachCredentialToItsPRFSalt(t *testing.T) {
	t.Parallel()

	phone := passkey.Enrollment{
		Label:        "Linus's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("linus-phone-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x21}, passkey.PRFSaltSize),
	}
	yubiKey := passkey.Enrollment{
		Label:        "Basher's USB YubiKey",
		Kind:         passkey.KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("basher-yubikey-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x31}, passkey.PRFSaltSize),
	}
	ceremony, err := NewAuthentication([]passkey.Enrollment{phone, yubiKey}, bytes.NewReader(testCeremonyRandom(128)))
	if err != nil {
		t.Fatalf("NewAuthentication() error = %v", err)
	}
	var request struct {
		RPID             string `json:"rpId"`
		AllowCredentials []struct {
			ID string `json:"id"`
		} `json:"allowCredentials"`
		Extensions struct {
			PRF struct {
				EvalByCredential map[string]struct {
					First string `json:"first"`
				} `json:"evalByCredential"`
			} `json:"prf"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal([]byte(ceremony.RequestJSON), &request); err != nil {
		t.Fatalf("json.Unmarshal(authentication request) error = %v", err)
	}
	if request.RPID != "keepassgo.com" || len(request.AllowCredentials) != 2 {
		t.Errorf("authentication request = %#v, want RP and two credentials", request)
	}
	for _, enrollment := range []passkey.Enrollment{phone, yubiKey} {
		credentialID := base64.RawURLEncoding.EncodeToString(enrollment.CredentialID)
		got := request.Extensions.PRF.EvalByCredential[credentialID].First
		want := base64.RawURLEncoding.EncodeToString(enrollment.PRFSalt)
		if got != want {
			t.Errorf("evalByCredential[%q].first = %q, want %q", credentialID, got, want)
		}
	}
}

func TestParseResponseValidatesChallengeAndPRF(t *testing.T) {
	t.Parallel()

	challenge := bytes.Repeat([]byte{0x41}, ChallengeSize)
	credentialID := []byte("frank-phone-credential")
	prfOutput := bytes.Repeat([]byte{0x51}, passkey.PRFOutputSize)
	response := testCredentialResponse(t, "webauthn.get", challenge, credentialID, prfOutput, true)

	got, err := ParseResponse(response, OperationGet, challenge)
	if err != nil {
		t.Fatalf("ParseResponse(valid) error = %v", err)
	}
	if !bytes.Equal(got.CredentialID, credentialID) || !bytes.Equal(got.PRFOutput, prfOutput) {
		t.Errorf("ParseResponse(valid) = %#v, want credential ID and PRF output", got)
	}

	wrongChallenge := bytes.Repeat([]byte{0x61}, ChallengeSize)
	if _, err := ParseResponse(response, OperationGet, wrongChallenge); !errors.Is(err, ErrInvalidResponse) {
		t.Errorf("ParseResponse(wrong challenge) error = %v, want ErrInvalidResponse", err)
	}
}

func TestParseRegistrationWithoutPRFRequestsFollowUpAssertion(t *testing.T) {
	t.Parallel()

	challenge := bytes.Repeat([]byte{0x71}, ChallengeSize)
	credentialID := []byte("saul-yubikey-credential")
	response := testCredentialResponse(t, "webauthn.create", challenge, credentialID, nil, false)

	got, err := ParseResponse(response, OperationCreate, challenge)
	if !errors.Is(err, ErrPRFResultUnavailable) {
		t.Fatalf("ParseResponse(registration without PRF) error = %v, want ErrPRFResultUnavailable", err)
	}
	if !bytes.Equal(got.CredentialID, credentialID) {
		t.Errorf("ParseResponse(registration without PRF).CredentialID = %q, want %q", got.CredentialID, credentialID)
	}
}

func TestParseRegistrationRejectsAuthenticatorWithoutPRF(t *testing.T) {
	t.Parallel()

	challenge := bytes.Repeat([]byte{0x81}, ChallengeSize)
	credentialID := []byte("unsupported-security-key")
	response := testCredentialResponse(t, "webauthn.create", challenge, credentialID, nil, false)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(response), &decoded); err != nil {
		t.Fatalf("json.Unmarshal(response) error = %v", err)
	}
	delete(decoded, "clientExtensionResults")
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("json.Marshal(response without PRF) error = %v", err)
	}

	got, err := ParseResponse(string(encoded), OperationCreate, challenge)
	if !errors.Is(err, ErrPRFUnsupported) {
		t.Fatalf("ParseResponse(registration without PRF support) error = %v, want ErrPRFUnsupported", err)
	}
	if !bytes.Equal(got.CredentialID, credentialID) {
		t.Errorf("ParseResponse(registration without PRF support).CredentialID = %q, want %q", got.CredentialID, credentialID)
	}
}

func testCredentialResponse(t *testing.T, ceremonyType string, challenge, credentialID, prfOutput []byte, includePRF bool) string {
	t.Helper()

	clientData, err := json.Marshal(map[string]string{
		"type":      ceremonyType,
		"challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"origin":    "android:apk-key-hash:casino-heist-fixture",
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

func testCeremonyRandom(length int) []byte {
	out := make([]byte, length)
	for i := range out {
		out[i] = byte(i%251 + 1)
	}
	return out
}
