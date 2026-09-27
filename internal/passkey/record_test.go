package passkey

import (
	"bytes"
	"errors"
	"testing"
)

func TestRecordWrapsMasterKeyForMultipleAuthenticators(t *testing.T) {
	t.Parallel()

	random := bytes.NewReader(testRandomBytes(512))
	masterKey := []byte("eleven-person-crew\x00bellagio-key-file")
	phonePRF := bytes.Repeat([]byte{0x11}, PRFOutputSize)
	phone := Enrollment{
		Label:        "Danny's phone",
		Kind:         KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("phone-passkey-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x21}, PRFSaltSize),
	}

	record, vaultKey, err := New(masterKey, phone, phonePRF, random)
	if err != nil {
		t.Fatalf("New(masterKey, phone, phonePRF) error = %v", err)
	}
	t.Cleanup(func() { clear(vaultKey) })

	got, err := record.Unlock(phone.CredentialID, phonePRF)
	if err != nil {
		t.Fatalf("record.Unlock(phone) error = %v", err)
	}
	if !bytes.Equal(got, masterKey) {
		t.Errorf("record.Unlock(phone) = %q, want %q", got, masterKey)
	}
	clear(got)

	yubiKeyPRF := bytes.Repeat([]byte{0x31}, PRFOutputSize)
	yubiKey := Enrollment{
		Label:        "Rusty's USB key",
		Kind:         KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("usb-yubikey-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x41}, PRFSaltSize),
	}
	if err := record.Enroll(vaultKey, yubiKey, yubiKeyPRF, random); err != nil {
		t.Fatalf("record.Enroll(yubiKey) error = %v", err)
	}

	got, err = record.Unlock(yubiKey.CredentialID, yubiKeyPRF)
	if err != nil {
		t.Fatalf("record.Unlock(yubiKey) error = %v", err)
	}
	if !bytes.Equal(got, masterKey) {
		t.Errorf("record.Unlock(yubiKey) = %q, want %q", got, masterKey)
	}
	clear(got)

	if got, want := len(record.Authenticators()), 2; got != want {
		t.Errorf("len(record.Authenticators()) = %d, want %d", got, want)
	}
}

func TestRecordRejectsWrongOrTamperedAuthenticatorSecret(t *testing.T) {
	t.Parallel()

	random := bytes.NewReader(testRandomBytes(256))
	prfOutput := bytes.Repeat([]byte{0x51}, PRFOutputSize)
	enrollment := Enrollment{
		Label:        "Linus's NFC key",
		Kind:         KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("nfc-yubikey-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x61}, PRFSaltSize),
	}
	record, vaultKey, err := New([]byte("casino-vault-key"), enrollment, prfOutput, random)
	if err != nil {
		t.Fatalf("New(masterKey, enrollment, prfOutput) error = %v", err)
	}
	t.Cleanup(func() { clear(vaultKey) })

	wrongPRF := bytes.Repeat([]byte{0x71}, PRFOutputSize)
	if _, err := record.Unlock(enrollment.CredentialID, wrongPRF); !errors.Is(err, ErrUnlockFailed) {
		t.Errorf("record.Unlock(wrong PRF) error = %v, want ErrUnlockFailed", err)
	}

	tampered := record.Clone()
	tampered.wrappedMasterKey.Ciphertext[0] ^= 0x80
	if _, err := tampered.Unlock(enrollment.CredentialID, prfOutput); !errors.Is(err, ErrUnlockFailed) {
		t.Errorf("tampered.Unlock() error = %v, want ErrUnlockFailed", err)
	}
}

func TestRecordRewrapsRotatedMasterKey(t *testing.T) {
	t.Parallel()

	random := bytes.NewReader(testRandomBytes(384))
	prfOutput := bytes.Repeat([]byte{0x81}, PRFOutputSize)
	enrollment := Enrollment{
		Label:        "Ocean's phone",
		Kind:         KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("ocean-phone-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x91}, PRFSaltSize),
	}
	record, vaultKey, err := New([]byte("old-master-key"), enrollment, prfOutput, random)
	if err != nil {
		t.Fatalf("New(oldMasterKey, enrollment, prfOutput) error = %v", err)
	}
	t.Cleanup(func() { clear(vaultKey) })

	updated := []byte("new-master-password\x00new-key-file")
	if err := record.WrapMasterKey(vaultKey, updated, random); err != nil {
		t.Fatalf("record.WrapMasterKey(vaultKey, updated) error = %v", err)
	}

	got, err := record.Unlock(enrollment.CredentialID, prfOutput)
	if err != nil {
		t.Fatalf("record.Unlock(after rotation) error = %v", err)
	}
	defer clear(got)
	if !bytes.Equal(got, updated) {
		t.Errorf("record.Unlock(after rotation) = %q, want %q", got, updated)
	}
}

func TestRecordRemoveRevokesOneOfSeveralAuthenticators(t *testing.T) {
	t.Parallel()

	random := bytes.NewReader(testRandomBytes(512))
	phonePRF := bytes.Repeat([]byte{0xc1}, PRFOutputSize)
	phone := Enrollment{
		Label:        "Danny's phone",
		Kind:         KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone"),
		PRFSalt:      bytes.Repeat([]byte{0xd1}, PRFSaltSize),
	}
	record, vaultKey, err := New([]byte("casino-master-key"), phone, phonePRF, random)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { clear(vaultKey) })
	securityKey := Enrollment{
		Label:        "Rusty's YubiKey",
		Kind:         KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("rusty-yubikey"),
		PRFSalt:      bytes.Repeat([]byte{0xe1}, PRFSaltSize),
	}
	securityKeyPRF := bytes.Repeat([]byte{0xf1}, PRFOutputSize)
	if err := record.Enroll(vaultKey, securityKey, securityKeyPRF, random); err != nil {
		t.Fatalf("Enroll(security key) error = %v", err)
	}

	if err := record.Remove(phone.CredentialID); err != nil {
		t.Fatalf("Remove(phone) error = %v", err)
	}
	if _, err := record.Unlock(phone.CredentialID, phonePRF); !errors.Is(err, ErrAuthenticatorNotFound) {
		t.Errorf("Unlock(removed phone) error = %v, want ErrAuthenticatorNotFound", err)
	}
	if _, err := record.Unlock(securityKey.CredentialID, securityKeyPRF); err != nil {
		t.Errorf("Unlock(retained security key) error = %v", err)
	}
	if err := record.Remove(securityKey.CredentialID); !errors.Is(err, ErrInvalidRecord) {
		t.Errorf("Remove(last authenticator) error = %v, want ErrInvalidRecord", err)
	}
}

func TestRecordRoundTripAndDefensiveCopies(t *testing.T) {
	t.Parallel()

	credentialID := []byte("crew-phone-credential")
	prfSalt := bytes.Repeat([]byte{0xa1}, PRFSaltSize)
	prfOutput := bytes.Repeat([]byte{0xb1}, PRFOutputSize)
	enrollment := Enrollment{
		Label:        "Crew phone",
		Kind:         KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: credentialID,
		PRFSalt:      prfSalt,
	}
	record, vaultKey, err := New([]byte("the-pinches-master-key"), enrollment, prfOutput, bytes.NewReader(testRandomBytes(256)))
	if err != nil {
		t.Fatalf("New(masterKey, enrollment, prfOutput) error = %v", err)
	}
	t.Cleanup(func() { clear(vaultKey) })

	credentialID[0] ^= 0xff
	prfSalt[0] ^= 0xff
	authenticators := record.Authenticators()
	authenticators[0].CredentialID[0] ^= 0xff
	authenticators[0].PRFSalt[0] ^= 0xff

	encoded, err := record.MarshalBinary()
	if err != nil {
		t.Fatalf("record.MarshalBinary() error = %v", err)
	}
	parsed, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse(MarshalBinary(record)) error = %v", err)
	}
	got, err := parsed.Unlock([]byte("crew-phone-credential"), prfOutput)
	if err != nil {
		t.Fatalf("parsed.Unlock(original credential) error = %v", err)
	}
	defer clear(got)
	if !bytes.Equal(got, []byte("the-pinches-master-key")) {
		t.Errorf("parsed.Unlock(original credential) = %q, want %q", got, "the-pinches-master-key")
	}
}

func TestParseRejectsMalformedRecords(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data []byte
		err  error
	}{
		{name: "empty", err: ErrInvalidRecord},
		{name: "unknown version", data: []byte(`{"version":99}`), err: ErrUnsupportedVersion},
		{name: "unknown field", data: []byte(`{"version":1,"wrappedMasterKey":{},"authenticators":[],"casino":true}`), err: ErrInvalidRecord},
		{name: "oversized", data: bytes.Repeat([]byte{'x'}, MaxRecordSize+1), err: ErrInvalidRecord},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := Parse(tt.data); !errors.Is(err, tt.err) {
				t.Errorf("Parse(%q) error = %v, want %v", tt.name, err, tt.err)
			}
		})
	}
}

func testRandomBytes(length int) []byte {
	out := make([]byte, length)
	for i := range out {
		out[i] = byte(i%251 + 1)
	}
	return out
}
