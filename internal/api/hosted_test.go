package api

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

func TestHostedLockPreservesOnlySameAttachmentAuthorization(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)
	op := apitokens.OperationManageVault
	root := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}}
	physicalRoot := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"keepass"}}
	token := apitokens.Token{
		ID: "oceans-crew", Name: "Ocean's crew", SecretHash: hashSecretForTest("Benedict's vault"),
		ExpiresAt: &expires, Policies: []apitokens.PolicyRule{{Effect: apitokens.EffectAllow, Operation: op, Resource: root}},
	}
	model := vault.Model{Entries: []vault.Entry{
		token.Entry(apitokens.EntryPath),
		{ID: "bellagio", Title: "Bellagio", Path: []string{"keepass", "Casinos"}},
	}}
	owner := attachHostedTestVault(t, model)
	before := NewHostedSnapshot(owner.Snapshot())
	if err := owner.Retire(ctx, before.State().Version); err != nil {
		t.Fatal(err)
	}
	locked := HostedSnapshotAfterLock(owner.Snapshot(), before)
	if !locked.State().Locked || locked.State().Model.EntryCount() != 0 || locked.EntryCount() != 2 {
		t.Fatal("same-vault lock did not preserve status count without retaining model")
	}
	first, err := locked.Authenticate("Benedict's vault", now)
	if err != nil {
		t.Fatal(err)
	}
	first.Policies[0].Resource.Path[0] = "Mirage"
	*first.ExpiresAt = now
	valid, err := locked.Authenticate("Benedict's vault", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := locked.Evaluate(valid, op, root); got != apitokens.DecisionAllow {
		t.Errorf("Evaluate(locked manage vault) = %v, want allow", got)
	}
	if got := locked.Evaluate(valid, op, physicalRoot); got != apitokens.DecisionAllow {
		t.Errorf("Evaluate(locked physical root) = %v, want allow", got)
	}
	denied := valid
	denied.Policies = append(slices.Clone(valid.Policies), apitokens.PolicyRule{
		Effect: apitokens.EffectDeny, Operation: op, Resource: physicalRoot,
	})
	if got := locked.Evaluate(denied, op, root); got != apitokens.DecisionDeny {
		t.Errorf("Evaluate(locked conflicting manage vault rules) = %v, want deny", got)
	}
	if got := locked.Evaluate(valid, apitokens.OperationCopyPassword, root); got != apitokens.DecisionPrompt {
		t.Errorf("Evaluate(locked copy password) = %v, want prompt", got)
	}
	if _, err := locked.Authenticate("Benedict's vault", expires); !errors.Is(err, apitokens.ErrExpiredToken) {
		t.Errorf("Authenticate(expired) = %v, want expired token", err)
	}
	other := attachHostedTestVault(t, model)
	if err := other.Retire(ctx, other.Snapshot().Version); err != nil {
		t.Fatal(err)
	}
	for name, view := range map[string]HostedSnapshot{
		"foreign lock": HostedSnapshotAfterLock(other.Snapshot(), before),
		"detach":       NewHostedSnapshot(owner.Snapshot()),
	} {
		if _, err := view.Authenticate("Benedict's vault", now); !errors.Is(err, apitokens.ErrInvalidToken) {
			t.Errorf("Authenticate(%s) = %v, want invalid token", name, err)
		}
	}
}

func TestHostedRequestPinsReadMutationAndLifecycle(t *testing.T) {
	ctx := t.Context()
	owner := attachHostedTestVault(t, vault.Model{})
	adapter := &hostedTestAdapter{owner: owner}
	view, read := BeginHostedRequest(adapter)
	edit := func(model *vault.Model) error {
		model.Entries = append(model.Entries, vault.Entry{Title: "Bellagio"})
		return nil
	}
	if err := read.Mutate(ctx, edit); err != nil {
		t.Fatal(err)
	}
	if view.EntryCount() != 0 || adapter.Snapshot().EntryCount() != 1 {
		t.Fatal("mutation did not produce a distinct read publication")
	}
	if err := read.Check(ctx); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("Check(old read) = %v, want stale", err)
	}
	_, queued := BeginHostedRequest(adapter)
	adapter.beforeDispatch = func() error {
		return owner.Attach(ctx, owner.Snapshot().Version, vaultowner.Update{})
	}
	if err := queued.Mutate(ctx, func(*vault.Model) error {
		t.Error("stale edit was invoked at dispatch")
		return nil
	}); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("Mutate(replaced at dispatch) = %v, want stale", err)
	}
	_, queued = BeginHostedRequest(adapter)
	if err := queued.Lifecycle(ctx, HostedLifecycleChange{Kind: HostedLock}); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("Lifecycle(replaced at dispatch) = %v, want stale", err)
	}
	if owner.Snapshot().Locked {
		t.Error("stale lifecycle request locked the replacement")
	}
	adapter.beforeDispatch = nil
	_, current := BeginHostedRequest(adapter)
	if err := current.Lifecycle(ctx, HostedLifecycleChange{Kind: HostedLock}); err != nil {
		t.Fatal(err)
	}
	if !owner.Snapshot().Locked {
		t.Error("Lifecycle(lock) returned before publication")
	}
}

func TestHostedMutationDiscardsRejectedEdit(t *testing.T) {
	ctx := t.Context()
	owner := attachHostedTestVault(t, vault.Model{Entries: []vault.Entry{{Title: "Bellagio"}}})
	adapter := &hostedTestAdapter{owner: owner}
	view, request := BeginHostedRequest(adapter)
	rejected := errors.New("Benedict rejected the edit")
	err := request.Mutate(ctx, func(model *vault.Model) error {
		model.Entries[0].Title = "Mirage"
		return rejected
	})
	if !errors.Is(err, rejected) {
		t.Errorf("Mutate(rejected edit) = %v, want rejection", err)
	}
	current := adapter.Snapshot().State()
	if current.Version != view.State().Version || current.Dirty || current.Model.Clone().Entries[0].Title != "Bellagio" {
		t.Error("rejected edit changed the publication")
	}
	if err := request.Lifecycle(ctx, HostedLifecycleChange{Kind: HostedLock}); err != nil {
		t.Fatal(err)
	}
	_, locked := BeginHostedRequest(adapter)
	if err := locked.Mutate(ctx, func(*vault.Model) error {
		t.Error("locked mutation invoked edit")
		return nil
	}); !errors.Is(err, vaultowner.ErrLocked) {
		t.Errorf("Mutate(locked) = %v, want locked", err)
	}
}

func attachHostedTestVault(t *testing.T, model vault.Model) *vaultowner.Owner {
	t.Helper()
	owner := vaultowner.New()
	if err := owner.Attach(t.Context(), owner.Snapshot().Version, vaultowner.Update{Model: vaultowner.FreezeModel(model)}); err != nil {
		t.Fatal(err)
	}
	return owner
}

// hostedTestAdapter exercises the contract with a real owner and a
// deterministic interposition between preflight and dispatcher admission.
type hostedTestAdapter struct {
	owner          *vaultowner.Owner
	beforeDispatch func() error
	afterMutation  func() error
}

func (a *hostedTestAdapter) Snapshot() HostedSnapshot         { return NewHostedSnapshot(a.owner.Snapshot()) }
func (a *hostedTestAdapter) Check(v vaultowner.Version) error { return a.owner.Check(v) }

func (a *hostedTestAdapter) Mutate(ctx context.Context, mutation HostedMutation) (vaultowner.Version, error) {
	if a.beforeDispatch != nil {
		if err := a.beforeDispatch(); err != nil {
			return vaultowner.Version{}, err
		}
	}
	model, err := mutation.Prepare(ctx, a.owner)
	if err != nil {
		return vaultowner.Version{}, err
	}
	version, err := a.owner.CommitVersion(ctx, mutation.Version(), vaultowner.Update{Model: vaultowner.FreezeModel(model), Dirty: true})
	if err == nil && a.afterMutation != nil {
		err = a.afterMutation()
	}
	return version, err
}

func (a *hostedTestAdapter) Lifecycle(ctx context.Context, request HostedLifecycleRequest) error {
	if a.beforeDispatch != nil {
		if err := a.beforeDispatch(); err != nil {
			return err
		}
	}
	change, err := request.Admit(ctx, a.owner)
	if err != nil {
		return err
	}
	if change.Kind != HostedLock {
		return errors.New("Ocean's crew can only lock this fixture")
	}
	return a.owner.Retire(ctx, request.Version())
}
