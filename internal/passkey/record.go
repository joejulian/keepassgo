// Package passkey protects vault master-key material with authenticator-bound
// WebAuthn PRF output.
package passkey

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const (
	// PRFOutputSize is the WebAuthn PRF output size required for vault unlock.
	PRFOutputSize = 32
	// PRFSaltSize is the salt size used for a WebAuthn PRF evaluation.
	PRFSaltSize = 32
	// VaultKeySize is the size of the random key that protects KDBX master-key
	// material between enrolled authenticators and the encrypted vault body.
	VaultKeySize = 32
	// MaxRecordSize bounds passkey metadata read from an untrusted KDBX header.
	MaxRecordSize = 1 << 20

	_recordVersion        = 1
	_maxAuthenticators    = 64
	_maxCredentialIDSize  = 4096
	_maxLabelSize         = 256
	_maxRPIDSize          = 253
	_keyDerivationContext = "KeePassGO passkey vault-unlock KEK v1"
	_masterKeyAAD         = "KeePassGO wrapped KDBX master key v1"
)

var (
	// ErrInvalidRecord reports malformed or incomplete passkey metadata.
	ErrInvalidRecord = errors.New("invalid passkey unlock record")
	// ErrUnsupportedVersion reports metadata written in an unknown format.
	ErrUnsupportedVersion = errors.New("unsupported passkey unlock record version")
	// ErrAuthenticatorNotFound reports that a credential is not enrolled.
	ErrAuthenticatorNotFound = errors.New("passkey authenticator not found")
	// ErrUnlockFailed reports that authenticator output could not unwrap the key.
	ErrUnlockFailed = errors.New("passkey unlock failed")
)

// Kind identifies where an enrolled passkey is expected to be used.
type Kind string

const (
	// KindPlatform identifies a passkey managed by the operating system.
	KindPlatform Kind = "platform"
	// KindSecurityKey identifies a roaming FIDO2 security key.
	KindSecurityKey Kind = "security-key"
)

// Enrollment contains the public metadata required to use one passkey.
type Enrollment struct {
	Label        string `json:"label"`
	Kind         Kind   `json:"kind"`
	RPID         string `json:"rpId"`
	CredentialID []byte `json:"credentialId"`
	PRFSalt      []byte `json:"prfSalt"`
}

type sealed struct {
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

type authenticator struct {
	Enrollment
	WrappedVaultKey sealed `json:"wrappedVaultKey"`
}

type recordWire struct {
	Version          int             `json:"version"`
	WrappedMasterKey sealed          `json:"wrappedMasterKey"`
	Authenticators   []authenticator `json:"authenticators"`
}

// Record is the public, versioned metadata stored in a KDBX4 header.
type Record struct {
	version          int
	wrappedMasterKey sealed
	authenticators   []authenticator
}

// New creates a passkey record and enrolls its first authenticator. The
// returned vault key must be stored only inside the encrypted KDBX payload.
func New(masterKey []byte, enrollment Enrollment, prfOutput []byte, random io.Reader) (*Record, []byte, error) {
	if len(masterKey) == 0 || random == nil {
		return nil, nil, ErrInvalidRecord
	}

	vaultKey := make([]byte, VaultKeySize)
	if _, err := io.ReadFull(random, vaultKey); err != nil {
		return nil, nil, fmt.Errorf("generate passkey vault key: %w", err)
	}

	record := &Record{version: _recordVersion}
	if err := record.WrapMasterKey(vaultKey, masterKey, random); err != nil {
		clear(vaultKey)
		return nil, nil, err
	}
	if err := record.Enroll(vaultKey, enrollment, prfOutput, random); err != nil {
		clear(vaultKey)
		return nil, nil, err
	}
	return record, vaultKey, nil
}

// Parse decodes and validates a passkey record from a KDBX4 header.
func Parse(data []byte) (*Record, error) {
	if len(data) == 0 || len(data) > MaxRecordSize {
		return nil, ErrInvalidRecord
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var wire recordWire
	if err := decoder.Decode(&wire); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrInvalidRecord, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, ErrInvalidRecord
	}
	if wire.Version != _recordVersion {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, wire.Version)
	}

	record := &Record{
		version:          wire.Version,
		wrappedMasterKey: cloneSealed(wire.WrappedMasterKey),
		authenticators:   cloneAuthenticators(wire.Authenticators),
	}
	if err := record.validate(); err != nil {
		return nil, err
	}
	return record, nil
}

// MarshalBinary encodes a record for storage in a KDBX4 public custom-data
// dictionary.
func (r *Record) MarshalBinary() ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	wire := recordWire{
		Version:          r.version,
		WrappedMasterKey: cloneSealed(r.wrappedMasterKey),
		Authenticators:   cloneAuthenticators(r.authenticators),
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("marshal passkey unlock record: %w", err)
	}
	if len(data) > MaxRecordSize {
		return nil, ErrInvalidRecord
	}
	return data, nil
}

// Clone returns a deep copy of the record.
func (r *Record) Clone() *Record {
	if r == nil {
		return nil
	}
	return &Record{
		version:          r.version,
		wrappedMasterKey: cloneSealed(r.wrappedMasterKey),
		authenticators:   cloneAuthenticators(r.authenticators),
	}
}

// Authenticators returns defensive copies of the enrolled public metadata.
func (r *Record) Authenticators() []Enrollment {
	if r == nil {
		return nil
	}
	out := make([]Enrollment, len(r.authenticators))
	for i := range r.authenticators {
		out[i] = cloneEnrollment(r.authenticators[i].Enrollment)
	}
	return out
}

// Enroll wraps the vault key for another authenticator.
func (r *Record) Enroll(vaultKey []byte, enrollment Enrollment, prfOutput []byte, random io.Reader) error {
	if r == nil || r.version != _recordVersion || len(vaultKey) != VaultKeySize || len(prfOutput) != PRFOutputSize || random == nil {
		return ErrInvalidRecord
	}
	if err := validateEnrollment(enrollment); err != nil {
		return err
	}
	if len(r.authenticators) >= _maxAuthenticators {
		return ErrInvalidRecord
	}
	for i := range r.authenticators {
		if bytes.Equal(r.authenticators[i].CredentialID, enrollment.CredentialID) {
			return ErrInvalidRecord
		}
	}

	wrappingKey, err := deriveWrappingKey(prfOutput, enrollment)
	if err != nil {
		return err
	}
	defer clear(wrappingKey)

	wrapper, err := seal(wrappingKey, vaultKey, authenticatorAAD(enrollment), random)
	if err != nil {
		return fmt.Errorf("wrap passkey vault key: %w", err)
	}
	r.authenticators = append(r.authenticators, authenticator{
		Enrollment:      cloneEnrollment(enrollment),
		WrappedVaultKey: wrapper,
	})
	return nil
}

// Remove revokes one authenticator while retaining at least one way to unwrap
// the vault key. Callers that remove the final authenticator must discard the
// complete record instead.
func (r *Record) Remove(credentialID []byte) error {
	if err := r.validate(); err != nil {
		return err
	}
	if len(r.authenticators) == 1 {
		return ErrInvalidRecord
	}
	for i := range r.authenticators {
		if !bytes.Equal(r.authenticators[i].CredentialID, credentialID) {
			continue
		}
		r.authenticators = slices.Delete(r.authenticators, i, i+1)
		return nil
	}
	return ErrAuthenticatorNotFound
}

// WrapMasterKey updates the master-key envelope after a KDBX key change.
func (r *Record) WrapMasterKey(vaultKey, masterKey []byte, random io.Reader) error {
	if r == nil || r.version != _recordVersion || len(vaultKey) != VaultKeySize || len(masterKey) == 0 || random == nil {
		return ErrInvalidRecord
	}
	wrapper, err := seal(vaultKey, masterKey, []byte(_masterKeyAAD), random)
	if err != nil {
		return fmt.Errorf("wrap KDBX master key: %w", err)
	}
	r.wrappedMasterKey = wrapper
	return nil
}

// Unlock unwraps the KDBX master-key bytes using an enrolled authenticator's
// PRF output.
func (r *Record) Unlock(credentialID, prfOutput []byte) ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	if len(prfOutput) != PRFOutputSize {
		return nil, ErrUnlockFailed
	}

	for i := range r.authenticators {
		auth := r.authenticators[i]
		if !bytes.Equal(auth.CredentialID, credentialID) {
			continue
		}
		wrappingKey, err := deriveWrappingKey(prfOutput, auth.Enrollment)
		if err != nil {
			return nil, ErrUnlockFailed
		}
		vaultKey, err := open(wrappingKey, auth.WrappedVaultKey, authenticatorAAD(auth.Enrollment))
		clear(wrappingKey)
		if err != nil {
			return nil, ErrUnlockFailed
		}
		masterKey, err := open(vaultKey, r.wrappedMasterKey, []byte(_masterKeyAAD))
		clear(vaultKey)
		if err != nil {
			return nil, ErrUnlockFailed
		}
		return masterKey, nil
	}
	return nil, ErrAuthenticatorNotFound
}

func (r *Record) validate() error {
	if r == nil || r.version != _recordVersion || len(r.authenticators) == 0 || len(r.authenticators) > _maxAuthenticators {
		return ErrInvalidRecord
	}
	if err := validateSealed(r.wrappedMasterKey); err != nil {
		return err
	}
	seen := make(map[string]bool, len(r.authenticators))
	for i := range r.authenticators {
		auth := r.authenticators[i]
		if err := validateEnrollment(auth.Enrollment); err != nil {
			return err
		}
		if err := validateSealed(auth.WrappedVaultKey); err != nil {
			return err
		}
		key := string(auth.CredentialID)
		if seen[key] {
			return ErrInvalidRecord
		}
		seen[key] = true
	}
	return nil
}

func validateEnrollment(enrollment Enrollment) error {
	if strings.TrimSpace(enrollment.Label) == "" || len(enrollment.Label) > _maxLabelSize {
		return ErrInvalidRecord
	}
	if enrollment.Kind != KindPlatform && enrollment.Kind != KindSecurityKey {
		return ErrInvalidRecord
	}
	if strings.TrimSpace(enrollment.RPID) == "" || len(enrollment.RPID) > _maxRPIDSize {
		return ErrInvalidRecord
	}
	if len(enrollment.CredentialID) == 0 || len(enrollment.CredentialID) > _maxCredentialIDSize || len(enrollment.PRFSalt) != PRFSaltSize {
		return ErrInvalidRecord
	}
	return nil
}

func validateSealed(value sealed) error {
	var zeroKey [VaultKeySize]byte
	block, err := aes.NewCipher(zeroKey[:])
	if err != nil {
		return ErrInvalidRecord
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return ErrInvalidRecord
	}
	if len(value.Nonce) != gcm.NonceSize() || len(value.Ciphertext) < gcm.Overhead() {
		return ErrInvalidRecord
	}
	return nil
}

func deriveWrappingKey(prfOutput []byte, enrollment Enrollment) ([]byte, error) {
	salt := sha256.Sum256(authenticatorAAD(enrollment))
	key, err := hkdf.Key(sha256.New, prfOutput, salt[:], _keyDerivationContext, VaultKeySize)
	if err != nil {
		return nil, fmt.Errorf("derive passkey wrapping key: %w", err)
	}
	return key, nil
}

func seal(key, plaintext, aad []byte, random io.Reader) (sealed, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return sealed{}, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return sealed{}, fmt.Errorf("create AES-GCM: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(random, nonce); err != nil {
		return sealed{}, fmt.Errorf("generate AES-GCM nonce: %w", err)
	}
	return sealed{
		Nonce:      nonce,
		Ciphertext: gcm.Seal(nil, nonce, plaintext, aad),
	}, nil
}

func open(key []byte, value sealed, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, value.Nonce, value.Ciphertext, aad)
}

func authenticatorAAD(enrollment Enrollment) []byte {
	buf := make([]byte, 0, len(enrollment.RPID)+len(enrollment.CredentialID)+64)
	buf = append(buf, "KeePassGO authenticator-bound vault key v1"...)
	buf = appendLengthPrefixed(buf, []byte(enrollment.RPID))
	buf = appendLengthPrefixed(buf, enrollment.CredentialID)
	return buf
}

func appendLengthPrefixed(dst, value []byte) []byte {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(value)))
	dst = append(dst, size[:]...)
	return append(dst, value...)
}

func cloneEnrollment(enrollment Enrollment) Enrollment {
	enrollment.CredentialID = slices.Clone(enrollment.CredentialID)
	enrollment.PRFSalt = slices.Clone(enrollment.PRFSalt)
	return enrollment
}

func cloneSealed(value sealed) sealed {
	return sealed{
		Nonce:      slices.Clone(value.Nonce),
		Ciphertext: slices.Clone(value.Ciphertext),
	}
}

func cloneAuthenticators(values []authenticator) []authenticator {
	if values == nil {
		return nil
	}
	out := make([]authenticator, len(values))
	for i := range values {
		out[i] = authenticator{
			Enrollment:      cloneEnrollment(values[i].Enrollment),
			WrappedVaultKey: cloneSealed(values[i].WrappedVaultKey),
		}
	}
	return out
}
