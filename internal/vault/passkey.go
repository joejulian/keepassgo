package vault

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"git.julianfamily.org/keepassgo/internal/passkey"
	"github.com/tobischo/gokeepasslib/v3"
)

const (
	_passkeyHeaderKey       = "keepassgo.passkeyUnlock.v1"
	_passkeyVaultKeyMetaKey = "keepassgo.passkeyUnlock.vaultKey.v1"
	_passkeyVariantVersion  = 0x0100
	_passkeyVariantBinary   = 0x42
	_maxKDBXHeaderFieldSize = 4 << 20
	_maxVariantItems        = 256
	_maxVariantNameSize     = 4096
	_maxMasterKeyDataSize   = passkey.MaxRecordSize / 2
	_masterKeyEncodingV1    = 1
)

var (
	// ErrPasskeyUnlockNotConfigured reports that a vault has no enrolled
	// passkey authenticator.
	ErrPasskeyUnlockNotConfigured = errors.New("passkey unlock is not configured")
	errInvalidPasskeyMasterKey    = errors.New("invalid wrapped KDBX master key")
)

var _masterKeyMagic = [4]byte{'K', 'G', 'M', 'K'}

// EnablePasskeyUnlock enrolls the first authenticator. KDBX3 configurations
// are migrated to KDBX4 because public custom header data is a KDBX4 feature.
func EnablePasskeyUnlock(config *KDBXConfig, key MasterKey, enrollment passkey.Enrollment, prfOutput []byte, random io.Reader) (*KDBXConfig, error) {
	out, err := passkeyCompatibleConfig(config)
	if err != nil {
		return nil, err
	}
	masterKey, err := marshalMasterKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(masterKey)

	record, vaultKey, err := passkey.New(masterKey, enrollment, prfOutput, random)
	if err != nil {
		return nil, fmt.Errorf("enable passkey unlock: %w", err)
	}
	out.PasskeyUnlock = record
	out.PasskeyVaultKey = vaultKey
	if err := setPasskeyRecord(out.Header, record); err != nil {
		clear(out.PasskeyVaultKey)
		return nil, err
	}
	return out, nil
}

// EnrollPasskeyUnlock adds an authenticator to an existing passkey setup.
func EnrollPasskeyUnlock(config *KDBXConfig, enrollment passkey.Enrollment, prfOutput []byte, random io.Reader) (*KDBXConfig, error) {
	if config == nil || config.PasskeyUnlock == nil || len(config.PasskeyVaultKey) == 0 {
		return nil, ErrPasskeyUnlockNotConfigured
	}
	out := config.Clone()
	if err := out.PasskeyUnlock.Enroll(out.PasskeyVaultKey, enrollment, prfOutput, random); err != nil {
		return nil, fmt.Errorf("enroll passkey authenticator: %w", err)
	}
	if err := setPasskeyRecord(out.Header, out.PasskeyUnlock); err != nil {
		return nil, err
	}
	return out, nil
}

// RemovePasskeyUnlock revokes an authenticator. Removing the final enrolled
// authenticator disables passkey unlock and erases the in-memory vault key.
func RemovePasskeyUnlock(config *KDBXConfig, credentialID []byte) (*KDBXConfig, error) {
	if config == nil || config.PasskeyUnlock == nil {
		return nil, ErrPasskeyUnlockNotConfigured
	}
	authenticators := config.PasskeyUnlock.Authenticators()
	match := -1
	for i := range authenticators {
		if bytes.Equal(authenticators[i].CredentialID, credentialID) {
			match = i
			break
		}
	}
	if match < 0 {
		return nil, passkey.ErrAuthenticatorNotFound
	}

	out := config.Clone()
	if len(authenticators) == 1 {
		out.PasskeyUnlock = nil
		clear(out.PasskeyVaultKey)
		out.PasskeyVaultKey = nil
		removePasskeyRecord(out.Header)
		return out, nil
	}
	if err := out.PasskeyUnlock.Remove(credentialID); err != nil {
		return nil, fmt.Errorf("remove passkey authenticator: %w", err)
	}
	if err := setPasskeyRecord(out.Header, out.PasskeyUnlock); err != nil {
		return nil, err
	}
	return out, nil
}

// PasskeyUnlockAuthenticators returns defensive copies of enrolled metadata.
func PasskeyUnlockAuthenticators(config *KDBXConfig) []passkey.Enrollment {
	if config == nil || config.PasskeyUnlock == nil {
		return nil
	}
	return config.PasskeyUnlock.Authenticators()
}

// PasskeyUnlockOptions reads the public authenticator metadata needed to ask
// Credential Manager or a security key for PRF output before KDBX decryption.
func PasskeyUnlockOptions(r io.Reader) ([]passkey.Enrollment, error) {
	record, err := readPasskeyRecord(r)
	if err != nil {
		return nil, err
	}
	return record.Authenticators(), nil
}

// UnlockMasterKeyWithPasskey unwraps the existing KDBX password and key-file
// material using an authenticator's PRF output.
func UnlockMasterKeyWithPasskey(r io.Reader, credentialID, prfOutput []byte) (MasterKey, error) {
	record, err := readPasskeyRecord(r)
	if err != nil {
		return MasterKey{}, err
	}
	encoded, err := record.Unlock(credentialID, prfOutput)
	if err != nil {
		return MasterKey{}, err
	}
	defer clear(encoded)
	return unmarshalMasterKey(encoded)
}

func passkeyCompatibleConfig(config *KDBXConfig) (*KDBXConfig, error) {
	if config == nil || config.Header == nil || config.Header.FileHeaders == nil {
		return NewSecurityConfig(SecuritySettings{})
	}
	if config.Header.IsKdbx4() {
		return config.Clone(), nil
	}

	settings := SecuritySettings{Cipher: CipherChaCha20, KDF: KDFArgon2}
	if slices.Equal(config.Header.FileHeaders.CipherID, gokeepasslib.CipherAES) {
		settings.Cipher = CipherAES256
	}
	if len(config.Header.FileHeaders.TransformSeed) > 0 {
		settings.KDF = KDFAES
	}
	out, err := NewSecurityConfig(settings)
	if err != nil {
		return nil, fmt.Errorf("migrate KDBX4 security settings for passkey unlock: %w", err)
	}
	if settings.KDF == KDFAES && config.Header.FileHeaders.TransformRounds > 0 {
		out.Header.FileHeaders.KdfParameters.Rounds = config.Header.FileHeaders.TransformRounds
	}
	copyKDBXCompatibilityMetadata(out, config)
	return out, nil
}

// Clone detaches mutable configuration and shares internal read-only metadata.
// A nil config clones to nil.
func (config *KDBXConfig) Clone() *KDBXConfig {
	if config == nil {
		return nil
	}
	out := &KDBXConfig{
		Header:                 cloneHeader(config.Header),
		InnerHeader:            cloneInnerHeader(config.InnerHeader),
		GroupUUIDs:             maps.Clone(config.GroupUUIDs),
		TemplatesGroupUUID:     config.TemplatesGroupUUID,
		RecycleBinGroupUUID:    config.RecycleBinGroupUUID,
		LegacyMultiRootTree:    config.LegacyMultiRootTree,
		InvalidRecycleRootTree: config.InvalidRecycleRootTree,
		EntryIDRepairs:         config.EntryIDRepairs,
		DuplicateEntryUUIDs:    config.DuplicateEntryUUIDs,
		PasskeyUnlock:          config.PasskeyUnlock.Clone(),
		PasskeyVaultKey:        slices.Clone(config.PasskeyVaultKey),
		metadata:               config.metadata,
		groupMetadata:          config.groupMetadata,
	}
	return out
}

func copyKDBXCompatibilityMetadata(dst, src *KDBXConfig) {
	dst.GroupUUIDs = maps.Clone(src.GroupUUIDs)
	dst.TemplatesGroupUUID = src.TemplatesGroupUUID
	dst.RecycleBinGroupUUID = src.RecycleBinGroupUUID
	dst.LegacyMultiRootTree = src.LegacyMultiRootTree
	dst.InvalidRecycleRootTree = src.InvalidRecycleRootTree
	dst.EntryIDRepairs = src.EntryIDRepairs
	dst.DuplicateEntryUUIDs = src.DuplicateEntryUUIDs
	dst.metadata = src.metadata
	dst.groupMetadata = src.groupMetadata
}

func preparePasskeyHeader(header *gokeepasslib.DBHeader, config *KDBXConfig, key MasterKey) error {
	if config == nil || config.PasskeyUnlock == nil {
		return nil
	}
	if len(config.PasskeyVaultKey) != passkey.VaultKeySize {
		return fmt.Errorf("%w: encrypted vault key is unavailable", passkey.ErrInvalidRecord)
	}
	record := config.PasskeyUnlock.Clone()
	masterKey, err := marshalMasterKey(key)
	if err != nil {
		return err
	}
	defer clear(masterKey)
	if err := record.WrapMasterKey(config.PasskeyVaultKey, masterKey, rand.Reader); err != nil {
		return fmt.Errorf("update passkey master-key envelope: %w", err)
	}
	return setPasskeyRecord(header, record)
}

func setPasskeyRecord(header *gokeepasslib.DBHeader, record *passkey.Record) error {
	if header == nil || header.FileHeaders == nil || !header.IsKdbx4() {
		return errInvalidRecordForKDBX()
	}
	data, err := record.MarshalBinary()
	if err != nil {
		return fmt.Errorf("encode passkey KDBX header: %w", err)
	}
	dict := header.FileHeaders.PublicCustomData
	if dict == nil {
		dict = &gokeepasslib.VariantDictionary{Version: _passkeyVariantVersion}
		header.FileHeaders.PublicCustomData = dict
	}
	for _, item := range dict.Items {
		if string(item.Name) != _passkeyHeaderKey {
			continue
		}
		item.Type = _passkeyVariantBinary
		item.NameLength = int32(len(item.Name))
		item.Value = slices.Clone(data)
		item.ValueLength = int32(len(item.Value))
		return nil
	}
	dict.Items = append(dict.Items, &gokeepasslib.VariantDictionaryItem{
		Type:        _passkeyVariantBinary,
		NameLength:  int32(len(_passkeyHeaderKey)),
		Name:        []byte(_passkeyHeaderKey),
		ValueLength: int32(len(data)),
		Value:       data,
	})
	return nil
}

func removePasskeyRecord(header *gokeepasslib.DBHeader) {
	if header == nil || header.FileHeaders == nil || header.FileHeaders.PublicCustomData == nil {
		return
	}
	items := header.FileHeaders.PublicCustomData.Items
	for i := range items {
		if string(items[i].Name) != _passkeyHeaderKey {
			continue
		}
		header.FileHeaders.PublicCustomData.Items = slices.Delete(items, i, i+1)
		return
	}
}

func errInvalidRecordForKDBX() error {
	return fmt.Errorf("%w: KDBX4 public header is required", passkey.ErrInvalidRecord)
}

func passkeyRecordFromHeader(header *gokeepasslib.DBHeader) (*passkey.Record, error) {
	if header == nil || header.FileHeaders == nil || header.FileHeaders.PublicCustomData == nil {
		return nil, ErrPasskeyUnlockNotConfigured
	}
	item := header.FileHeaders.PublicCustomData.Get(_passkeyHeaderKey)
	if item == nil {
		return nil, ErrPasskeyUnlockNotConfigured
	}
	if item.Type != _passkeyVariantBinary {
		return nil, passkey.ErrInvalidRecord
	}
	return passkey.Parse(item.Value)
}

func readPasskeyRecord(r io.Reader) (*passkey.Record, error) {
	var signature gokeepasslib.Signature
	if err := binary.Read(r, binary.LittleEndian, &signature); err != nil {
		return nil, fmt.Errorf("read KDBX signature for passkey unlock: %w", err)
	}
	if signature.BaseSignature != gokeepasslib.BaseSignature || signature.SecondarySignature != gokeepasslib.SecondarySignature {
		return nil, fmt.Errorf("%w: invalid KDBX signature", passkey.ErrInvalidRecord)
	}
	if signature.MajorVersion != 4 {
		return nil, ErrPasskeyUnlockNotConfigured
	}

	for fieldCount := 0; fieldCount < _maxVariantItems; fieldCount++ {
		var (
			fieldID     uint8
			fieldLength uint32
		)
		if err := binary.Read(r, binary.LittleEndian, &fieldID); err != nil {
			return nil, fmt.Errorf("read KDBX4 header field ID: %w", err)
		}
		if err := binary.Read(r, binary.LittleEndian, &fieldLength); err != nil {
			return nil, fmt.Errorf("read KDBX4 header field length: %w", err)
		}
		if fieldLength > _maxKDBXHeaderFieldSize {
			return nil, passkey.ErrInvalidRecord
		}
		if fieldID == 0 {
			if _, err := io.CopyN(io.Discard, r, int64(fieldLength)); err != nil {
				return nil, fmt.Errorf("read KDBX4 header terminator: %w", err)
			}
			return nil, ErrPasskeyUnlockNotConfigured
		}
		if fieldID != 12 {
			if _, err := io.CopyN(io.Discard, r, int64(fieldLength)); err != nil {
				return nil, fmt.Errorf("skip KDBX4 header field: %w", err)
			}
			continue
		}
		data := make([]byte, fieldLength)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("read KDBX4 public custom data: %w", err)
		}
		return readPasskeyVariantDictionary(data)
	}
	return nil, passkey.ErrInvalidRecord
}

func readPasskeyVariantDictionary(data []byte) (*passkey.Record, error) {
	r := bytes.NewReader(data)
	var version uint16
	if err := binary.Read(r, binary.LittleEndian, &version); err != nil || version != _passkeyVariantVersion {
		return nil, passkey.ErrInvalidRecord
	}
	for itemCount := 0; itemCount < _maxVariantItems; itemCount++ {
		itemType, err := r.ReadByte()
		if err != nil {
			return nil, passkey.ErrInvalidRecord
		}
		if itemType == 0 {
			return nil, ErrPasskeyUnlockNotConfigured
		}
		name, err := readVariantBytes(r, _maxVariantNameSize)
		if err != nil {
			return nil, err
		}
		value, err := readVariantBytes(r, passkey.MaxRecordSize)
		if err != nil {
			return nil, err
		}
		if string(name) != _passkeyHeaderKey {
			continue
		}
		if itemType != _passkeyVariantBinary {
			return nil, passkey.ErrInvalidRecord
		}
		return passkey.Parse(value)
	}
	return nil, passkey.ErrInvalidRecord
}

func readVariantBytes(r *bytes.Reader, maximum int) ([]byte, error) {
	var length int32
	if err := binary.Read(r, binary.LittleEndian, &length); err != nil || length < 0 || int64(length) > int64(maximum) || int64(length) > int64(r.Len()) {
		return nil, passkey.ErrInvalidRecord
	}
	value := make([]byte, int(length))
	if _, err := io.ReadFull(r, value); err != nil {
		return nil, passkey.ErrInvalidRecord
	}
	return value, nil
}

func marshalMasterKey(key MasterKey) ([]byte, error) {
	password := []byte(key.Password)
	if len(password)+len(key.KeyFileData) > _maxMasterKeyDataSize {
		return nil, errInvalidPasskeyMasterKey
	}
	data := make([]byte, 13+len(password)+len(key.KeyFileData))
	copy(data[:4], _masterKeyMagic[:])
	data[4] = _masterKeyEncodingV1
	binary.BigEndian.PutUint32(data[5:9], uint32(len(password)))
	binary.BigEndian.PutUint32(data[9:13], uint32(len(key.KeyFileData)))
	copy(data[13:], password)
	copy(data[13+len(password):], key.KeyFileData)
	clear(password)
	return data, nil
}

func unmarshalMasterKey(data []byte) (MasterKey, error) {
	if len(data) < 13 || !bytes.Equal(data[:4], _masterKeyMagic[:]) || data[4] != _masterKeyEncodingV1 {
		return MasterKey{}, errInvalidPasskeyMasterKey
	}
	passwordLength := int(binary.BigEndian.Uint32(data[5:9]))
	keyFileLength := int(binary.BigEndian.Uint32(data[9:13]))
	if passwordLength < 0 || keyFileLength < 0 || passwordLength+keyFileLength > _maxMasterKeyDataSize || 13+passwordLength+keyFileLength != len(data) {
		return MasterKey{}, errInvalidPasskeyMasterKey
	}
	return MasterKey{
		Password:    string(data[13 : 13+passwordLength]),
		KeyFileData: slices.Clone(data[13+passwordLength:]),
	}, nil
}

func passkeyVaultKeyFromMeta(meta *gokeepasslib.MetaData) []byte {
	if meta == nil {
		return nil
	}
	for _, item := range meta.CustomData {
		if item.Key != _passkeyVaultKeyMetaKey {
			continue
		}
		value, err := base64.StdEncoding.DecodeString(item.Value)
		if err != nil || len(value) != passkey.VaultKeySize {
			clear(value)
			return nil
		}
		return value
	}
	return nil
}
