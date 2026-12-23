package vault

import (
	"fmt"
	"slices"

	"github.com/tobischo/gokeepasslib/v3"
)

type SecuritySettings struct {
	Cipher string
	KDF    string
}

const (
	CipherAES256   = "aes256"
	CipherChaCha20 = "chacha20"
	KDFAES         = "aes-kdf"
	KDFArgon2      = "argon2"
)

func SupportedSecuritySettings() (ciphers []string, kdfs []string) {
	return []string{CipherAES256, CipherChaCha20}, []string{KDFAES, KDFArgon2}
}

func DetectSecuritySettings(config *KDBXConfig) SecuritySettings {
	settings := SecuritySettings{
		Cipher: CipherChaCha20,
		KDF:    KDFArgon2,
	}
	if config == nil || config.Header == nil || config.Header.FileHeaders == nil {
		return settings
	}
	if slices.Equal(config.Header.FileHeaders.CipherID, gokeepasslib.CipherAES) {
		settings.Cipher = CipherAES256
	}
	if !config.Header.IsKdbx4() ||
		(config.Header.FileHeaders.KdfParameters != nil &&
			(slices.Equal(config.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES3) ||
				slices.Equal(config.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES4))) {
		settings.KDF = KDFAES
	}
	return settings
}

func NewSecurityConfig(settings SecuritySettings) (*KDBXConfig, error) {
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	config := &KDBXConfig{
		Header:      cloneHeader(db.Header),
		InnerHeader: cloneInnerHeader(db.Content.InnerHeader),
	}
	return ApplySecuritySettings(config, settings)
}

func ApplySecuritySettings(config *KDBXConfig, settings SecuritySettings) (*KDBXConfig, error) {
	if config == nil || config.Header == nil || config.Header.FileHeaders == nil {
		return NewSecurityConfig(settings)
	}
	out := cloneKDBXConfig(config)
	// UI controls describe families, not the full configuration. A matching
	// selection must not replace an imported variant or its tuning.
	current := DetectSecuritySettings(config)
	if settings.Cipher != "" && settings.Cipher != current.Cipher {
		if err := applyCipher(out.Header.FileHeaders, settings.Cipher); err != nil {
			return nil, err
		}
	}
	if settings.KDF != "" && settings.KDF != current.KDF {
		if !out.Header.IsKdbx4() {
			return nil, fmt.Errorf("changing the KDF requires a KDBX 4 vault")
		}
		if err := applyKDF(out.Header.FileHeaders, settings.KDF); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func applyCipher(header *gokeepasslib.FileHeaders, cipher string) error {
	switch cipher {
	case CipherChaCha20:
		header.CipherID = slices.Clone(gokeepasslib.CipherChaCha20)
		header.EncryptionIV = randomBytes(12)
	case CipherAES256:
		header.CipherID = slices.Clone(gokeepasslib.CipherAES)
		header.EncryptionIV = randomBytes(16)
	default:
		return fmt.Errorf("unsupported cipher %q", cipher)
	}
	return nil
}

func applyKDF(header *gokeepasslib.FileHeaders, kdf string) error {
	switch kdf {
	case KDFArgon2:
		header.KdfParameters = gokeepasslib.NewKDBX4FileHeaders().KdfParameters
	case KDFAES:
		// KeePass uses this AES-KDF UUID in both KDBX3 and KDBX4. The
		// library's KdfAES4 constant is a challenge-response variant that
		// KeePass and KeePass2Android do not support as ordinary AES-KDF.
		header.KdfParameters = &gokeepasslib.KdfParameters{
			UUID:   slices.Clone(gokeepasslib.KdfAES3),
			Rounds: 6000,
			Salt:   [32]byte(randomBytes(32)),
		}
	default:
		return fmt.Errorf("unsupported KDF %q", kdf)
	}
	return nil
}

func normalizeAESKDFForInterop(config *KDBXConfig) {
	if config == nil || config.Header == nil || config.Header.FileHeaders == nil || config.Header.FileHeaders.KdfParameters == nil {
		return
	}
	if slices.Equal(config.Header.FileHeaders.KdfParameters.UUID, gokeepasslib.KdfAES4) {
		// Older KeePassGO releases wrote the library's challenge-response
		// UUID while performing ordinary AES-KDF. Repair it after decrypting
		// so the next save is readable by other KeePass implementations.
		config.Header.FileHeaders.KdfParameters.UUID = slices.Clone(gokeepasslib.KdfAES3)
	}
}
