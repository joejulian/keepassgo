package api

import (
	"context"
	"errors"
	"slices"
	"time"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	"git.julianfamily.org/keepassgo/internal/vaultview"
)

var errHostedTokenData = errors.New("invalid hosted API token data")

// HostedAdapter is the API's boundary to a single session dispatcher. Its
// methods can be called concurrently by RPCs. It is not installed by StartHost.
type HostedAdapter interface {
	Snapshot() HostedSnapshot
	Check(vaultowner.Version) error

	// Mutate prepares and applies the edit in one dispatcher turn. Return
	// the exact version produced by that one commit only after both owner
	// publication and manager apply succeed. Never sample a later snapshot
	// to obtain the receipt.
	Mutate(ctx context.Context, mutation HostedMutation) (vaultowner.Version, error)

	// Lifecycle checks the full version at admission and fences completion
	// against the same target. A nil result means the change has been applied,
	// not just queued. Cancellation may stop waiting, not settle admitted I/O.
	Lifecycle(ctx context.Context, request HostedLifecycleRequest) error
}

// HostedSnapshot pairs an owner publication and the authorization view
// derived from it. Publish this value atomically, not as independent fields.
type HostedSnapshot struct {
	state vaultowner.Snapshot
	auth  hostedAuthorization
}

type hostedAuthorization struct {
	tokens     []apitokens.Token
	invalid    bool
	root       []string
	entryCount int
}

// NewHostedSnapshot derives authorization from an unlocked publication. For
// initial, detached, or shut-down locked state it carries no authorization.
func NewHostedSnapshot(state vaultowner.Snapshot) HostedSnapshot {
	view := HostedSnapshot{state: state}
	if !state.Locked {
		model := state.Model.Clone()
		tokens, err := apitokens.Entries(model)
		view.auth = hostedAuthorization{
			tokens: tokens, invalid: err != nil,
			root: vaultview.VaultRoot(model).ToPhysicalPath(nil), entryCount: state.Model.EntryCount(),
		}
	}
	return view
}

// HostedSnapshotAfterLock preserves authentication for a successful lock of
// the same attachment. Call it only for locking, never for detach, replacement,
// or shutdown. A mismatched predecessor drops authorization.
func HostedSnapshotAfterLock(state vaultowner.Snapshot, before HostedSnapshot) HostedSnapshot {
	view := NewHostedSnapshot(state)
	if !before.state.Locked && state.RetiredFrom(before.state.Version) {
		view.auth = before.auth
	}
	return view
}

// State returns the owner publication. Its Model is empty while locked.
func (s HostedSnapshot) State() vaultowner.Snapshot { return s.state }

// EntryCount preserves the existing authenticated status count on same-vault
// lock; the retained count does not require a decoded model.
func (s HostedSnapshot) EntryCount() int { return s.auth.entryCount }

// Authenticate uses the existing token verifier at the supplied time. The
// returned token is detached from the publication and omits its verifier.
func (s HostedSnapshot) Authenticate(bearer string, now time.Time) (apitokens.Token, error) {
	if s.auth.invalid {
		return apitokens.Token{}, errHostedTokenData
	}
	token, err := apitokens.Authenticate(s.auth.tokens, bearer, now)
	if err != nil {
		return apitokens.Token{}, err
	}
	token.SecretHash = ""
	token.ExpiresAt = cloneHostedTime(token.ExpiresAt)
	token.RevokedAt = cloneHostedTime(token.RevokedAt)
	token.Policies = slices.Clone(token.Policies)
	for i := range token.Policies {
		token.Policies[i].Resource.Path = slices.Clone(token.Policies[i].Resource.Path)
	}
	return token, nil
}

func cloneHostedTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// Evaluate applies the same path and policy rules as the legacy API, including
// deny precedence and prompting. It does not grant access to locked vault data.
func (s HostedSnapshot) Evaluate(token apitokens.Token, op apitokens.Operation, resource apitokens.Resource) apitokens.Decision {
	return evaluateAuthorizationWithRoot(s.auth.root, token, op, resource)
}

// HostedRequest carries only a version and adapter across an approval wait.
// Callers must authenticate and authorize against the paired view before
// submitting work, and must not retain the view in queued callbacks.
type HostedRequest struct {
	adapter HostedAdapter
	version vaultowner.Version
}

// BeginHostedRequest captures the read view and a continuation pinned to it.
func BeginHostedRequest(adapter HostedAdapter) (HostedSnapshot, HostedRequest) {
	view := adapter.Snapshot()
	return view, HostedRequest{adapter: adapter, version: view.state.Version}
}

// Check revalidates before a sensitive response or side effect. It is not an
// admission check for a queued write; the dispatcher must check again.
func (r HostedRequest) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.adapter.Check(r.version)
}

// Mutate submits an edit against the view used for authorization.
func (r HostedRequest) Mutate(ctx context.Context, edit func(*vault.Model) error) error {
	_, err := r.mutate(ctx, edit)
	return err
}

func (r HostedRequest) mutate(ctx context.Context, edit func(*vault.Model) error) (HostedRequest, error) {
	if err := r.Check(ctx); err != nil {
		return HostedRequest{}, err
	}
	if err := ctx.Err(); err != nil {
		return HostedRequest{}, err
	}
	version, err := r.adapter.Mutate(ctx, HostedMutation{version: r.version, edit: edit})
	if err != nil {
		return HostedRequest{}, err
	}
	if !version.DirectlyFollows(r.version) {
		return HostedRequest{}, vaultowner.ErrStale
	}
	return HostedRequest{adapter: r.adapter, version: version}, nil
}

// HostedMutation pairs an authorized edit with its base version. The edit must
// not do I/O, prompt, or call the dispatcher. Read edit results only after a
// successful Mutate return, since cancellation can stop waiting.
type HostedMutation struct {
	version vaultowner.Version
	edit    func(*vault.Model) error
}

// Version identifies the publication that must still be current at commit.
func (m HostedMutation) Version() vaultowner.Version { return m.version }

// Prepare checks admission and runs the edit on a private copy. Call it at most
// once on the dispatcher. Commit against Version in the same dispatcher turn.
// Discard the result on error; Prepare never changes the live manager or owner.
func (m HostedMutation) Prepare(ctx context.Context, owner *vaultowner.Owner) (vault.Model, error) {
	if err := ctx.Err(); err != nil {
		return vault.Model{}, err
	}
	if err := owner.Check(m.version); err != nil {
		return vault.Model{}, err
	}
	snapshot := owner.Snapshot()
	if snapshot.Version != m.version {
		return vault.Model{}, vaultowner.ErrStale
	}
	if snapshot.Locked {
		return vault.Model{}, vaultowner.ErrLocked
	}
	model := snapshot.Model.Clone()
	if err := m.edit(&model); err != nil {
		return vault.Model{}, err
	}
	return model, nil
}

// Lifecycle submits a lifecycle change against the view used for authorization.
func (r HostedRequest) Lifecycle(ctx context.Context, change HostedLifecycleChange) error {
	if err := r.Check(ctx); err != nil {
		return err
	}
	change.Key.KeyFileData = slices.Clone(change.Key.KeyFileData)
	return r.adapter.Lifecycle(ctx, HostedLifecycleRequest{version: r.version, change: change})
}

// HostedLifecycleRequest couples lifecycle inputs to the authorization version.
type HostedLifecycleRequest struct {
	version vaultowner.Version
	change  HostedLifecycleChange
}

// Version identifies the base for dispatcher admission and completion checks.
func (r HostedLifecycleRequest) Version() vaultowner.Version { return r.version }

// Admit releases the inputs after the dispatcher checks the request version.
// The dispatcher must still enforce state, reservation, and target checks.
func (r HostedLifecycleRequest) Admit(ctx context.Context, owner *vaultowner.Owner) (HostedLifecycleChange, error) {
	if err := ctx.Err(); err != nil {
		return HostedLifecycleChange{}, err
	}
	if err := owner.Check(r.version); err != nil {
		return HostedLifecycleChange{}, err
	}
	return r.change, nil
}

// HostedLifecycleKind identifies an authorized lifecycle operation.
type HostedLifecycleKind uint8

const (
	HostedOpen HostedLifecycleKind = iota + 1
	HostedOpenRemote
	HostedSave
	HostedLock
	HostedUnlock
)

// HostedLifecycleChange carries inputs, never a live manager or client. Only
// Open and OpenRemote use Path; only OpenRemote uses the remote fields.
// Key is used by Open, OpenRemote, and Unlock. Do not log or retain these
// inputs beyond the lifetime of the operation.
type HostedLifecycleChange struct {
	Kind     HostedLifecycleKind
	Path     string
	BaseURL  string
	Username string
	Password string
	Key      vault.MasterKey
}
