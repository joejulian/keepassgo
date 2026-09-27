// Package webauthn builds and validates the WebAuthn JSON used for passkey
// vault unlock ceremonies.
package webauthn

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/passkey"
)

const (
	// ChallengeSize is the random challenge size for each ceremony.
	ChallengeSize    = 32
	_maxResponseSize = 1 << 20
	_ceremonyTimeout = 120_000
)

var (
	// ErrInvalidResponse reports a malformed, mismatched, or replayed response.
	ErrInvalidResponse = errors.New("invalid WebAuthn response")
	// ErrPRFResultUnavailable reports an authenticator that registered a
	// credential but needs a follow-up assertion to evaluate its PRF.
	ErrPRFResultUnavailable = errors.New("WebAuthn PRF result is unavailable")
	// ErrPRFUnsupported reports that an authenticator did not enable the PRF
	// extension required to derive a vault-unlock key.
	ErrPRFUnsupported = errors.New("WebAuthn PRF extension is unsupported")
)

// Operation identifies the WebAuthn ceremony represented by a response.
type Operation string

const (
	// OperationCreate identifies a credential-registration response.
	OperationCreate Operation = "webauthn.create"
	// OperationGet identifies a credential-assertion response.
	OperationGet Operation = "webauthn.get"
)

// Ceremony carries request JSON and the challenge required to validate the
// asynchronous platform response.
type Ceremony struct {
	RequestJSON string
	Challenge   []byte
}

// Result contains only the response material needed by vault key wrapping.
type Result struct {
	CredentialID []byte
	PRFOutput    []byte
}

type registrationRequest struct {
	Challenge              string                 `json:"challenge"`
	RP                     relyingParty           `json:"rp"`
	User                   userEntity             `json:"user"`
	PublicKeyParameters    []publicKeyParameter   `json:"pubKeyCredParams"`
	Timeout                int                    `json:"timeout"`
	Attestation            string                 `json:"attestation"`
	AuthenticatorSelection authenticatorSelection `json:"authenticatorSelection"`
	Extensions             registrationExtensions `json:"extensions"`
}

type relyingParty struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type userEntity struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

type publicKeyParameter struct {
	Type      string `json:"type"`
	Algorithm int    `json:"alg"`
}

type authenticatorSelection struct {
	Attachment       string `json:"authenticatorAttachment"`
	ResidentKey      string `json:"residentKey"`
	UserVerification string `json:"userVerification"`
}

type registrationExtensions struct {
	PRF registrationPRF `json:"prf"`
}

type registrationPRF struct {
	Eval prfValues `json:"eval"`
}

type prfValues struct {
	First string `json:"first"`
}

type authenticationRequest struct {
	Challenge        string                   `json:"challenge"`
	RPID             string                   `json:"rpId"`
	Timeout          int                      `json:"timeout"`
	UserVerification string                   `json:"userVerification"`
	AllowCredentials []credentialDescriptor   `json:"allowCredentials"`
	Extensions       authenticationExtensions `json:"extensions"`
}

type credentialDescriptor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type authenticationExtensions struct {
	PRF authenticationPRF `json:"prf"`
}

type authenticationPRF struct {
	EvalByCredential map[string]prfValues `json:"evalByCredential"`
}

type credentialResponse struct {
	ID                     string                 `json:"id"`
	RawID                  string                 `json:"rawId"`
	Type                   string                 `json:"type"`
	Response               responseData           `json:"response"`
	ClientExtensionResults clientExtensionResults `json:"clientExtensionResults"`
}

type responseData struct {
	ClientDataJSON string `json:"clientDataJSON"`
}

type clientExtensionResults struct {
	PRF responsePRF `json:"prf"`
}

type responsePRF struct {
	Enabled bool      `json:"enabled"`
	Results prfValues `json:"results"`
}

type collectedClientData struct {
	Type      Operation `json:"type"`
	Challenge string    `json:"challenge"`
}

// NewRegistration creates a credential-creation request that requires user
// verification and evaluates the vault's PRF salt when supported.
func NewRegistration(label string, kind passkey.Kind, rpID string, prfSalt []byte, random io.Reader) (Ceremony, error) {
	if strings.TrimSpace(label) == "" || strings.TrimSpace(rpID) == "" || len(prfSalt) != passkey.PRFSaltSize || random == nil {
		return Ceremony{}, ErrInvalidResponse
	}
	attachment := "platform"
	if kind == passkey.KindSecurityKey {
		attachment = "cross-platform"
	} else if kind != passkey.KindPlatform {
		return Ceremony{}, ErrInvalidResponse
	}

	challenge, err := randomBytes(random, ChallengeSize)
	if err != nil {
		return Ceremony{}, fmt.Errorf("generate WebAuthn registration challenge: %w", err)
	}
	userID, err := randomBytes(random, ChallengeSize)
	if err != nil {
		clear(challenge)
		return Ceremony{}, fmt.Errorf("generate WebAuthn user ID: %w", err)
	}
	defer clear(userID)

	request := registrationRequest{
		Challenge: encodeBase64URL(challenge),
		RP: relyingParty{
			ID:   rpID,
			Name: "KeePassGO",
		},
		User: userEntity{
			ID:          encodeBase64URL(userID),
			Name:        "KeePassGO vault",
			DisplayName: label,
		},
		PublicKeyParameters: []publicKeyParameter{
			{Type: "public-key", Algorithm: -7},
			{Type: "public-key", Algorithm: -257},
		},
		Timeout:     _ceremonyTimeout,
		Attestation: "none",
		AuthenticatorSelection: authenticatorSelection{
			Attachment:       attachment,
			ResidentKey:      "required",
			UserVerification: "required",
		},
		Extensions: registrationExtensions{
			PRF: registrationPRF{
				Eval: prfValues{First: encodeBase64URL(prfSalt)},
			},
		},
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		clear(challenge)
		return Ceremony{}, fmt.Errorf("encode WebAuthn registration request: %w", err)
	}
	return Ceremony{RequestJSON: string(encoded), Challenge: challenge}, nil
}

// NewAuthentication creates one assertion request for all enrolled
// credentials, mapping each credential to its own PRF salt.
func NewAuthentication(enrollments []passkey.Enrollment, random io.Reader) (Ceremony, error) {
	if len(enrollments) == 0 || random == nil {
		return Ceremony{}, ErrInvalidResponse
	}
	rpID := strings.TrimSpace(enrollments[0].RPID)
	if rpID == "" {
		return Ceremony{}, ErrInvalidResponse
	}

	allowCredentials := make([]credentialDescriptor, 0, len(enrollments))
	evalByCredential := make(map[string]prfValues, len(enrollments))
	for i := range enrollments {
		enrollment := enrollments[i]
		if strings.TrimSpace(enrollment.RPID) != rpID || len(enrollment.CredentialID) == 0 || len(enrollment.PRFSalt) != passkey.PRFSaltSize {
			return Ceremony{}, ErrInvalidResponse
		}
		credentialID := encodeBase64URL(enrollment.CredentialID)
		if _, exists := evalByCredential[credentialID]; exists {
			return Ceremony{}, ErrInvalidResponse
		}
		allowCredentials = append(allowCredentials, credentialDescriptor{Type: "public-key", ID: credentialID})
		evalByCredential[credentialID] = prfValues{First: encodeBase64URL(enrollment.PRFSalt)}
	}

	challenge, err := randomBytes(random, ChallengeSize)
	if err != nil {
		return Ceremony{}, fmt.Errorf("generate WebAuthn authentication challenge: %w", err)
	}
	request := authenticationRequest{
		Challenge:        encodeBase64URL(challenge),
		RPID:             rpID,
		Timeout:          _ceremonyTimeout,
		UserVerification: "required",
		AllowCredentials: allowCredentials,
		Extensions: authenticationExtensions{
			PRF: authenticationPRF{EvalByCredential: evalByCredential},
		},
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		clear(challenge)
		return Ceremony{}, fmt.Errorf("encode WebAuthn authentication request: %w", err)
	}
	return Ceremony{RequestJSON: string(encoded), Challenge: challenge}, nil
}

// ParseResponse validates that a response belongs to the outstanding
// ceremony and extracts its credential-bound PRF output. Successful AES-GCM
// unwrapping later authenticates the PRF output itself.
func ParseResponse(data string, operation Operation, challenge []byte) (Result, error) {
	if len(data) == 0 || len(data) > _maxResponseSize || len(challenge) != ChallengeSize {
		return Result{}, ErrInvalidResponse
	}
	response, credentialID, err := decodeCredentialResponse(data)
	if err != nil {
		return Result{}, err
	}
	if err := validateClientData(response.Response.ClientDataJSON, operation, challenge); err != nil {
		return Result{}, err
	}
	return responsePRFResult(response, operation, credentialID)
}

func decodeCredentialResponse(data string) (credentialResponse, []byte, error) {
	decoder := json.NewDecoder(bytes.NewBufferString(data))
	var response credentialResponse
	if err := decoder.Decode(&response); err != nil {
		return credentialResponse{}, nil, fmt.Errorf("%w: decode credential: %v", ErrInvalidResponse, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return credentialResponse{}, nil, ErrInvalidResponse
	}
	if response.Type != "public-key" || response.RawID == "" || response.Response.ClientDataJSON == "" {
		return credentialResponse{}, nil, ErrInvalidResponse
	}
	credentialID, err := decodeBase64URL(response.RawID)
	if err != nil || len(credentialID) == 0 {
		return credentialResponse{}, nil, ErrInvalidResponse
	}
	if response.ID != "" {
		id, decodeErr := decodeBase64URL(response.ID)
		if decodeErr != nil || !slices.Equal(id, credentialID) {
			return credentialResponse{}, nil, ErrInvalidResponse
		}
	}
	return response, credentialID, nil
}

func validateClientData(encoded string, operation Operation, challenge []byte) error {
	clientDataJSON, err := decodeBase64URL(encoded)
	if err != nil {
		return ErrInvalidResponse
	}
	defer clear(clientDataJSON)
	var clientData collectedClientData
	if err := json.Unmarshal(clientDataJSON, &clientData); err != nil || clientData.Type != operation {
		return ErrInvalidResponse
	}
	returnedChallenge, err := decodeBase64URL(clientData.Challenge)
	if err != nil || subtle.ConstantTimeCompare(returnedChallenge, challenge) != 1 {
		clear(returnedChallenge)
		return ErrInvalidResponse
	}
	clear(returnedChallenge)
	return nil
}

func responsePRFResult(response credentialResponse, operation Operation, credentialID []byte) (Result, error) {
	result := Result{CredentialID: credentialID}
	if operation == OperationCreate && !response.ClientExtensionResults.PRF.Enabled {
		return result, ErrPRFUnsupported
	}
	if response.ClientExtensionResults.PRF.Results.First == "" {
		return result, ErrPRFResultUnavailable
	}
	prfOutput, err := decodeBase64URL(response.ClientExtensionResults.PRF.Results.First)
	if err != nil || len(prfOutput) != passkey.PRFOutputSize {
		clear(prfOutput)
		return Result{}, ErrInvalidResponse
	}
	result.PRFOutput = prfOutput
	return result, nil
}

func randomBytes(random io.Reader, size int) ([]byte, error) {
	value := make([]byte, size)
	if _, err := io.ReadFull(random, value); err != nil {
		return nil, err
	}
	return value, nil
}

func encodeBase64URL(value []byte) string {
	return base64.RawURLEncoding.EncodeToString(value)
}

func decodeBase64URL(value string) ([]byte, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err == nil {
		return decoded, nil
	}
	decoded, err = base64.URLEncoding.DecodeString(value)
	if err != nil {
		return nil, err
	}
	return decoded, nil
}
