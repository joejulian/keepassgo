package vault

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/passkey"
	"github.com/tobischo/gokeepasslib/v3"
)

func TestPasskeyUnlockMetadataRoundTripsThroughKDBX(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	key := MasterKey{
		Password:    "eleven-person-crew",
		KeyFileData: []byte("bellagio-blueprint-key-file"),
	}
	prfOutput := bytes.Repeat([]byte{0x11}, passkey.PRFOutputSize)
	enrollment := passkey.Enrollment{
		Label:        "Danny's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone-passkey"),
		PRFSalt:      bytes.Repeat([]byte{0x21}, passkey.PRFSaltSize),
	}
	configured, err := EnablePasskeyUnlock(config, key, enrollment, prfOutput, bytes.NewReader(testPasskeyRandom(512)))
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock() error = %v", err)
	}

	model := Model{Entries: []Entry{{
		ID:       "bellagio-plan",
		Title:    "Bellagio Blueprint",
		Password: "vault-route",
		Path:     []string{"Ocean's Eleven"},
	}}}
	var encoded bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&encoded, model, key, configured); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(passkey config) error = %v", err)
	}

	options, err := PasskeyUnlockOptions(bytes.NewReader(encoded.Bytes()))
	if err != nil {
		t.Fatalf("PasskeyUnlockOptions(saved KDBX) error = %v", err)
	}
	if len(options) != 1 || options[0].Label != enrollment.Label || !bytes.Equal(options[0].PRFSalt, enrollment.PRFSalt) {
		t.Errorf("PasskeyUnlockOptions(saved KDBX) = %#v, want %#v", options, []passkey.Enrollment{enrollment})
	}

	gotKey, err := UnlockMasterKeyWithPasskey(bytes.NewReader(encoded.Bytes()), enrollment.CredentialID, prfOutput)
	if err != nil {
		t.Fatalf("UnlockMasterKeyWithPasskey(saved KDBX) error = %v", err)
	}
	if gotKey.Password != key.Password || !bytes.Equal(gotKey.KeyFileData, key.KeyFileData) {
		t.Errorf("UnlockMasterKeyWithPasskey(saved KDBX) = %#v, want password and key-file data to match", gotKey)
	}
	clear(gotKey.KeyFileData)

	loaded, loadedConfig, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(passkey KDBX) error = %v", err)
	}
	if got := PasskeyUnlockAuthenticators(loadedConfig); len(got) != 1 || got[0].Label != enrollment.Label {
		t.Errorf("PasskeyUnlockAuthenticators(loaded config) = %#v, want enrolled phone", got)
	}

	updatedKey := MasterKey{Password: "the-new-casino-password"}
	var rotated bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&rotated, loaded, updatedKey, loadedConfig); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(rotated master key) error = %v", err)
	}
	gotKey, err = UnlockMasterKeyWithPasskey(bytes.NewReader(rotated.Bytes()), enrollment.CredentialID, prfOutput)
	if err != nil {
		t.Fatalf("UnlockMasterKeyWithPasskey(rotated KDBX) error = %v", err)
	}
	if gotKey.Password != updatedKey.Password || len(gotKey.KeyFileData) != 0 {
		t.Errorf("UnlockMasterKeyWithPasskey(rotated KDBX) = %#v, want updated password-only key", gotKey)
	}
}

func TestPasskeyUnlockSupportsSeveralAuthenticators(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	key := MasterKey{Password: "eleven-person-crew"}
	phonePRF := bytes.Repeat([]byte{0x31}, passkey.PRFOutputSize)
	phone := passkey.Enrollment{
		Label:        "Linus's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("linus-phone"),
		PRFSalt:      bytes.Repeat([]byte{0x41}, passkey.PRFSaltSize),
	}
	configured, err := EnablePasskeyUnlock(config, key, phone, phonePRF, bytes.NewReader(testPasskeyRandom(512)))
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock(phone) error = %v", err)
	}

	yubiKeyPRF := bytes.Repeat([]byte{0x51}, passkey.PRFOutputSize)
	yubiKey := passkey.Enrollment{
		Label:        "Rusty's NFC YubiKey",
		Kind:         passkey.KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("rusty-nfc-yubikey"),
		PRFSalt:      bytes.Repeat([]byte{0x61}, passkey.PRFSaltSize),
	}
	configured, err = EnrollPasskeyUnlock(configured, yubiKey, yubiKeyPRF, bytes.NewReader(testPasskeyRandom(128)))
	if err != nil {
		t.Fatalf("EnrollPasskeyUnlock(yubiKey) error = %v", err)
	}

	var encoded bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&encoded, Model{}, key, configured); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(two passkeys) error = %v", err)
	}
	for _, test := range []struct {
		name         string
		credentialID []byte
		prfOutput    []byte
	}{
		{name: "phone", credentialID: phone.CredentialID, prfOutput: phonePRF},
		{name: "YubiKey", credentialID: yubiKey.CredentialID, prfOutput: yubiKeyPRF},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := UnlockMasterKeyWithPasskey(bytes.NewReader(encoded.Bytes()), test.credentialID, test.prfOutput)
			if err != nil {
				t.Fatalf("UnlockMasterKeyWithPasskey(%s) error = %v", test.name, err)
			}
			if got.Password != key.Password {
				t.Errorf("UnlockMasterKeyWithPasskey(%s).Password = %q, want %q", test.name, got.Password, key.Password)
			}
		})
	}
}

func TestRemovePasskeyUnlockRevokesAndThenDisables(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	key := MasterKey{Password: "eleven-person-crew"}
	phone := passkey.Enrollment{
		Label:        "Danny's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone"),
		PRFSalt:      bytes.Repeat([]byte{0xc1}, passkey.PRFSaltSize),
	}
	phonePRF := bytes.Repeat([]byte{0xd1}, passkey.PRFOutputSize)
	configured, err := EnablePasskeyUnlock(config, key, phone, phonePRF, bytes.NewReader(testPasskeyRandom(512)))
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock(phone) error = %v", err)
	}
	securityKey := passkey.Enrollment{
		Label:        "Rusty's YubiKey",
		Kind:         passkey.KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("rusty-yubikey"),
		PRFSalt:      bytes.Repeat([]byte{0xe1}, passkey.PRFSaltSize),
	}
	securityKeyPRF := bytes.Repeat([]byte{0xf1}, passkey.PRFOutputSize)
	configured, err = EnrollPasskeyUnlock(configured, securityKey, securityKeyPRF, bytes.NewReader(testPasskeyRandom(128)))
	if err != nil {
		t.Fatalf("EnrollPasskeyUnlock(security key) error = %v", err)
	}

	configured, err = RemovePasskeyUnlock(configured, phone.CredentialID)
	if err != nil {
		t.Fatalf("RemovePasskeyUnlock(phone) error = %v", err)
	}
	var oneAuthenticator bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&oneAuthenticator, Model{}, key, configured); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(after revoke) error = %v", err)
	}
	if _, err := UnlockMasterKeyWithPasskey(bytes.NewReader(oneAuthenticator.Bytes()), phone.CredentialID, phonePRF); !errors.Is(err, passkey.ErrAuthenticatorNotFound) {
		t.Errorf("UnlockMasterKeyWithPasskey(removed phone) error = %v, want ErrAuthenticatorNotFound", err)
	}
	if _, err := UnlockMasterKeyWithPasskey(bytes.NewReader(oneAuthenticator.Bytes()), securityKey.CredentialID, securityKeyPRF); err != nil {
		t.Errorf("UnlockMasterKeyWithPasskey(retained security key) error = %v", err)
	}

	configured, err = RemovePasskeyUnlock(configured, securityKey.CredentialID)
	if err != nil {
		t.Fatalf("RemovePasskeyUnlock(last authenticator) error = %v", err)
	}
	if configured.PasskeyUnlock != nil || len(configured.PasskeyVaultKey) != 0 {
		t.Fatalf("RemovePasskeyUnlock(last authenticator) retained passkey secrets")
	}
	var disabled bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&disabled, Model{}, key, configured); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(disabled) error = %v", err)
	}
	if _, err := PasskeyUnlockOptions(bytes.NewReader(disabled.Bytes())); !errors.Is(err, ErrPasskeyUnlockNotConfigured) {
		t.Errorf("PasskeyUnlockOptions(disabled) error = %v, want ErrPasskeyUnlockNotConfigured", err)
	}
}

func TestEnablePasskeyUnlockMigratesKDBX3Configuration(t *testing.T) {
	t.Parallel()

	legacyConfig := &KDBXConfig{Header: gokeepasslib.NewKDBX3Header()}
	legacyConfig.Header.FileHeaders.TransformRounds = 12345
	groupUUID := gokeepasslib.NewUUID()
	legacyConfig.GroupUUIDs = map[string]gokeepasslib.UUID{"Ocean's Eleven": groupUUID}
	enrollment := passkey.Enrollment{
		Label:        "Saul's security key",
		Kind:         passkey.KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("saul-security-key"),
		PRFSalt:      bytes.Repeat([]byte{0x71}, passkey.PRFSaltSize),
	}

	configured, err := EnablePasskeyUnlock(
		legacyConfig,
		MasterKey{Password: "eleven-person-crew"},
		enrollment,
		bytes.Repeat([]byte{0x81}, passkey.PRFOutputSize),
		bytes.NewReader(testPasskeyRandom(512)),
	)
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock(KDBX3 config) error = %v", err)
	}
	if !configured.Header.IsKdbx4() {
		t.Fatal("EnablePasskeyUnlock(KDBX3 config) did not migrate to KDBX4")
	}
	if got := configured.Header.FileHeaders.KdfParameters.Rounds; got != 12345 {
		t.Errorf("migrated AES-KDF rounds = %d, want 12345", got)
	}
	if got := configured.GroupUUIDs["Ocean's Eleven"]; !got.Compare(groupUUID) {
		t.Errorf("migrated GroupUUIDs changed")
	}
	if !slices.Equal(configured.Header.FileHeaders.CipherID, gokeepasslib.CipherAES) {
		t.Errorf("migrated cipher = %x, want AES", configured.Header.FileHeaders.CipherID)
	}
}

func TestPasskeyUnlockRejectsWrongPRFAndUnconfiguredVault(t *testing.T) {
	t.Parallel()

	var plain bytes.Buffer
	if err := SaveKDBX(&plain, Model{}, "eleven-person-crew"); err != nil {
		t.Fatalf("SaveKDBX(unconfigured) error = %v", err)
	}
	if _, err := PasskeyUnlockOptions(bytes.NewReader(plain.Bytes())); !errors.Is(err, ErrPasskeyUnlockNotConfigured) {
		t.Errorf("PasskeyUnlockOptions(unconfigured) error = %v, want ErrPasskeyUnlockNotConfigured", err)
	}

	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	enrollment := passkey.Enrollment{
		Label:        "Basher's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("basher-phone"),
		PRFSalt:      bytes.Repeat([]byte{0x91}, passkey.PRFSaltSize),
	}
	configured, err := EnablePasskeyUnlock(
		config,
		MasterKey{Password: "eleven-person-crew"},
		enrollment,
		bytes.Repeat([]byte{0xa1}, passkey.PRFOutputSize),
		bytes.NewReader(testPasskeyRandom(512)),
	)
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock() error = %v", err)
	}
	var encoded bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&encoded, Model{}, MasterKey{Password: "eleven-person-crew"}, configured); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey() error = %v", err)
	}
	_, err = UnlockMasterKeyWithPasskey(
		bytes.NewReader(encoded.Bytes()),
		enrollment.CredentialID,
		bytes.Repeat([]byte{0xb1}, passkey.PRFOutputSize),
	)
	if !errors.Is(err, passkey.ErrUnlockFailed) {
		t.Errorf("UnlockMasterKeyWithPasskey(wrong PRF) error = %v, want ErrUnlockFailed", err)
	}
}

func TestPasskeyEnabledSaveRejectsMissingEncryptedVaultKey(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	enrollment := passkey.Enrollment{
		Label:        "Danny's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone"),
		PRFSalt:      bytes.Repeat([]byte{0x12}, passkey.PRFSaltSize),
	}
	configured, err := EnablePasskeyUnlock(
		config,
		MasterKey{Password: "eleven-person-crew"},
		enrollment,
		bytes.Repeat([]byte{0x13}, passkey.PRFOutputSize),
		bytes.NewReader(testPasskeyRandom(512)),
	)
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock() error = %v", err)
	}
	clear(configured.PasskeyVaultKey)
	configured.PasskeyVaultKey = nil

	var encoded bytes.Buffer
	err = SaveKDBXWithConfigAndKey(&encoded, Model{}, MasterKey{Password: "new-master-key"}, configured)
	if !errors.Is(err, passkey.ErrInvalidRecord) {
		t.Fatalf("SaveKDBXWithConfigAndKey(missing vault key) error = %v, want ErrInvalidRecord", err)
	}
}

func testPasskeyRandom(length int) []byte {
	out := make([]byte, length)
	for i := range out {
		out[i] = byte(i%251 + 1)
	}
	return out
}
