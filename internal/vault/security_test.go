package vault

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/passkey"
	"github.com/tobischo/gokeepasslib/v3"
)

func TestNewSecurityConfigCreatesRequestedCipherAndKDF(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{Cipher: CipherAES256, KDF: KDFAES})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	if !slices.Equal(config.Header.FileHeaders.CipherID, gokeepasslib.CipherAES) {
		t.Fatalf("CipherID = %x, want %x", config.Header.FileHeaders.CipherID, gokeepasslib.CipherAES)
	}
	if !slices.Equal(config.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES3) {
		t.Fatalf("KDF UUID = %x, want interoperable AES-KDF %x", config.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES3)
	}
}

func TestDetectSecuritySettingsRecognizesLegacyChallengeResponseUUID(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{Cipher: CipherAES256, KDF: KDFAES})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	config.Header.FileHeaders.KdfParameters.UUID = slices.Clone(gokeepasslib.KdfAES4)
	got := DetectSecuritySettings(config)
	if got.KDF != KDFAES {
		t.Fatalf("DetectSecuritySettings(legacy AES UUID).KDF = %q, want %q", got.KDF, KDFAES)
	}
}

func TestLoadNormalizesLegacyChallengeResponseUUID(t *testing.T) {
	t.Parallel()

	key := MasterKey{Password: "eleven-person-crew"}
	config, err := NewSecurityConfig(SecuritySettings{Cipher: CipherAES256, KDF: KDFAES})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	config.Header.FileHeaders.KdfParameters.UUID = slices.Clone(gokeepasslib.KdfAES4)
	var encoded bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&encoded, Model{}, key, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(legacy AES UUID) error = %v", err)
	}

	_, loaded, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(legacy AES UUID) error = %v", err)
	}
	if !slices.Equal(loaded.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES3) {
		t.Fatalf("loaded KDF UUID = %x, want interoperable AES-KDF %x", loaded.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES3)
	}
}

func TestApplySecuritySettingsPreservesRequestedChoicesAcrossSave(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{Cipher: CipherChaCha20, KDF: KDFArgon2})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	config, err = ApplySecuritySettings(config, SecuritySettings{Cipher: CipherAES256, KDF: KDFAES})
	if err != nil {
		t.Fatalf("ApplySecuritySettings() error = %v", err)
	}

	var encoded bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&encoded, Model{}, MasterKey{Password: "correct horse battery staple"}, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey() error = %v", err)
	}
	_, reloadedConfig, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), MasterKey{Password: "correct horse battery staple"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig() error = %v", err)
	}
	got := DetectSecuritySettings(reloadedConfig)
	if got.Cipher != CipherAES256 || got.KDF != KDFAES {
		t.Fatalf("DetectSecuritySettings() = %#v, want aes256/aes-kdf", got)
	}
}

func TestApplyCipherChangeDoesNotResetArgon2id(t *testing.T) {
	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig(Bellagio) error = %v", err)
	}
	kdf := config.Header.FileHeaders.KdfParameters
	kdf.UUID = gokeepasslib.KdfArgon2id
	kdf.Iterations++
	kdf.Memory *= 2
	kdf.Parallelism = 2
	updated, err := ApplySecuritySettings(config, SecuritySettings{Cipher: CipherAES256, KDF: KDFArgon2})
	if err != nil {
		t.Fatalf("ApplySecuritySettings(Bellagio cipher only) error = %v", err)
	}
	if got := updated.Header.FileHeaders; !slices.Equal(got.CipherID, gokeepasslib.CipherAES) ||
		!reflect.DeepEqual(got.KdfParameters, kdf) {
		t.Error("cipher-only update did not retain the complete Argon2id configuration")
	}
}

func TestApplySecuritySettingsPreservesTreeCompatibilityMetadata(t *testing.T) {
	t.Parallel()

	groupUUID := gokeepasslib.NewUUID()
	templatesUUID := gokeepasslib.NewUUID()
	recycleBinUUID := gokeepasslib.NewUUID()
	config, err := NewSecurityConfig(SecuritySettings{Cipher: CipherChaCha20, KDF: KDFArgon2})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	config.GroupUUIDs = map[string]gokeepasslib.UUID{"Ocean's Eleven\x00Crew": groupUUID}
	config.TemplatesGroupUUID = templatesUUID
	config.RecycleBinGroupUUID = recycleBinUUID
	config.LegacyMultiRootTree = true

	updated, err := ApplySecuritySettings(config, SecuritySettings{Cipher: CipherAES256, KDF: KDFAES})
	if err != nil {
		t.Fatalf("ApplySecuritySettings() error = %v", err)
	}
	if got := updated.GroupUUIDs["Ocean's Eleven\x00Crew"]; !got.Compare(groupUUID) {
		t.Errorf("ApplySecuritySettings().GroupUUIDs changed")
	}
	if !updated.TemplatesGroupUUID.Compare(templatesUUID) {
		t.Errorf("ApplySecuritySettings().TemplatesGroupUUID changed")
	}
	if !updated.RecycleBinGroupUUID.Compare(recycleBinUUID) {
		t.Errorf("ApplySecuritySettings().RecycleBinGroupUUID changed")
	}
	if !updated.LegacyMultiRootTree {
		t.Errorf("ApplySecuritySettings().LegacyMultiRootTree = false, want true")
	}
}

func TestApplySecuritySettingsPreservesPasskeyUnlock(t *testing.T) {
	t.Parallel()

	config, err := NewSecurityConfig(SecuritySettings{})
	if err != nil {
		t.Fatalf("NewSecurityConfig() error = %v", err)
	}
	prfOutput := bytes.Repeat([]byte{0x31}, passkey.PRFOutputSize)
	enrollment := passkey.Enrollment{
		Label:        "Frank's security key",
		Kind:         passkey.KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("frank-security-key"),
		PRFSalt:      bytes.Repeat([]byte{0x41}, passkey.PRFSaltSize),
	}
	config, err = EnablePasskeyUnlock(
		config,
		MasterKey{Password: "eleven-person-crew"},
		enrollment,
		prfOutput,
		bytes.NewReader(testPasskeyRandom(512)),
	)
	if err != nil {
		t.Fatalf("EnablePasskeyUnlock() error = %v", err)
	}

	updated, err := ApplySecuritySettings(config, SecuritySettings{Cipher: CipherAES256, KDF: KDFAES})
	if err != nil {
		t.Fatalf("ApplySecuritySettings(passkey config) error = %v", err)
	}
	got := PasskeyUnlockAuthenticators(updated)
	if len(got) != 1 || got[0].Label != enrollment.Label {
		t.Errorf("PasskeyUnlockAuthenticators(updated) = %#v, want enrolled security key", got)
	}
	if !bytes.Equal(updated.PasskeyVaultKey, config.PasskeyVaultKey) {
		t.Errorf("ApplySecuritySettings() changed encrypted passkey recovery key")
	}
	if len(updated.PasskeyVaultKey) > 0 {
		updated.PasskeyVaultKey[0] ^= 0xff
		if bytes.Equal(updated.PasskeyVaultKey, config.PasskeyVaultKey) {
			t.Errorf("ApplySecuritySettings() aliased passkey vault key")
		}
	}
}
