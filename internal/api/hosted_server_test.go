package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apiaudit"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const bellagioBearer = "Ocean's Bellagio crew"

func TestHostedServerLifecycle(t *testing.T) {
	fake, server, ctx := newHostedServerFixture(t, apitokens.EffectAllow)
	requireHostedStatus(t, server, ctx, false, true, 2)
	if _, err := server.SaveVault(ctx, nil); err != nil {
		t.Fatal(err)
	}
	requireHostedStatus(t, server, ctx, false, false, 2)
	if _, err := server.LockVault(ctx, nil); err != nil {
		t.Fatal(err)
	}
	requireHostedStatus(t, server, ctx, true, false, 2)
	if fake.Snapshot().State().Model.EntryCount() != 0 {
		t.Fatal("lock did not drop the published model")
	}
	if _, err := server.UnlockVault(ctx, &keepassgov1.UnlockVaultRequest{}); err != nil {
		t.Fatal(err)
	}
	requireHostedStatus(t, server, ctx, false, false, 2)
	if _, err := server.OpenVault(ctx, &keepassgov1.OpenVaultRequest{Path: "Mirage.kdbx"}); err != nil {
		t.Fatal(err)
	}
	if resp, err := server.GetSessionStatus(ctx, nil); resp != nil || status.Code(err) != codes.Unauthenticated {
		t.Fatalf("GetSessionStatus after replacement: response present = %v, code = %v; want no response and Unauthenticated", resp != nil, status.Code(err))
	}
	replacement := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+mirageBearer))
	requireHostedStatus(t, server, replacement, false, false, 1)
}

func TestHostedServerRejectsStaleStatusAndLifecycleAdmission(t *testing.T) {
	fake, server, ctx := newHostedServerFixture(t, apitokens.EffectAllow)
	fake.beforeCheck = func() error { return fake.replace(ctx) }
	if resp, err := server.GetSessionStatus(ctx, nil); resp != nil || status.Code(err) != codes.Aborted {
		t.Fatalf("GetSessionStatus after replacement: response present = %v, code = %v; want no response and Aborted", resp != nil, status.Code(err))
	}

	fake, server, ctx = newHostedServerFixture(t, apitokens.EffectAllow)
	fake.beforeDispatch = func() error { return fake.replace(ctx) }
	if _, err := server.LockVault(ctx, nil); status.Code(err) != codes.Aborted {
		t.Fatalf("LockVault against replaced vault: code = %v, want Aborted", status.Code(err))
	}
	if fake.Snapshot().State().Locked {
		t.Error("stale LockVault locked the replacement")
	}
}

func TestHostedServerApprovalFences(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome apiapproval.Outcome
		replace bool
		want    codes.Code
	}{
		{name: "allow once", outcome: apiapproval.OutcomeAllowOnce, want: codes.OK},
		{name: "deny once", outcome: apiapproval.OutcomeDenyOnce, want: codes.PermissionDenied},
		{name: "replacement while pending", outcome: apiapproval.OutcomeAllowOnce, replace: true, want: codes.Aborted},
		{name: "permanent allow", outcome: apiapproval.OutcomeAllowPermanent, want: codes.OK},
		{name: "permanent deny", outcome: apiapproval.OutcomeDenyPermanent, want: codes.PermissionDenied},
		{name: "stale permanent deny", outcome: apiapproval.OutcomeDenyPermanent, replace: true, want: codes.Aborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake, server, ctx := newHostedServerFixture(t, "")
				done := make(chan error, 1)
				go func() {
					_, err := server.LockVault(ctx, nil)
					done <- err
				}()
				synctest.Wait()
				pending := server.ApprovalBroker().Pending()
				if len(pending) != 1 || pending[0].Operation != apitokens.OperationManageVault {
					t.Fatal("LockVault did not prompt for manage-vault")
				}
				resp, err := server.GetSessionStatus(ctx, nil)
				if err != nil || resp.GetPendingApprovalCount() != 1 || resp.GetTokenPendingApprovalCount() != 1 {
					t.Fatal("GetSessionStatus did not report the pending approval")
				}
				if tc.replace {
					if err := fake.replace(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if _, _, err := server.ApprovalBroker().Resolve(pending[0].ID, tc.outcome); err != nil {
					t.Fatal(err)
				}
				if got := status.Code(<-done); got != tc.want {
					t.Fatalf("LockVault: code = %v, want %v", got, tc.want)
				}
				if got := fake.Snapshot().State().Locked; got != (tc.want == codes.OK) {
					t.Errorf("LockVault left locked = %v, want %v", got, tc.want == codes.OK)
				}
				if !tc.replace || tc.outcome == apiapproval.OutcomeAllowOnce {
					want := apiaudit.EventApprovalAllowed
					if tc.outcome == apiapproval.OutcomeDenyOnce || tc.outcome == apiapproval.OutcomeDenyPermanent {
						want = apiaudit.EventApprovalDenied
					}
					events := server.AuditLog().Events()
					if len(events) != 2 || events[1].Type != apiaudit.EventApprovalRequested || events[0].Type != want {
						t.Error("LockVault did not audit the approval request and decision")
					}
				}
				if tc.outcome == apiapproval.OutcomeAllowPermanent || tc.outcome == apiapproval.OutcomeDenyPermanent && !tc.replace {
					token, err := fake.Snapshot().Authenticate(bellagioBearer, time.Now())
					effect := apitokens.EffectAllow
					if tc.outcome == apiapproval.OutcomeDenyPermanent {
						effect = apitokens.EffectDeny
					}
					if err != nil || len(token.Policies) != 1 || !hasPolicyRule(token.Policies, apitokens.PolicyRule{
						Effect: effect, Operation: apitokens.OperationManageVault, Resource: pending[0].Resource,
					}) {
						t.Error("LockVault did not retain exactly the approved manage-vault rule")
					}
				}
			})
		})
	}
}

func TestHostedServerDoesNotRouteUnsupportedRPCs(t *testing.T) {
	var server keepassgov1.VaultServiceServer = NewHostedServer(nil)
	if _, err := server.OpenRemoteVault(t.Context(), nil); status.Code(err) != codes.Unimplemented {
		t.Errorf("OpenRemoteVault: code = %v, want Unimplemented", status.Code(err))
	}
	if _, err := server.UpsertTemplate(t.Context(), nil); status.Code(err) != codes.Unimplemented {
		t.Errorf("UpsertTemplate: code = %v, want Unimplemented", status.Code(err))
	}
	if _, err := server.GetSessionStatus(t.Context(), nil); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("GetSessionStatus without adapter: code = %v, want FailedPrecondition", status.Code(err))
	}
}

func TestHostedServerRememberedSaveSurvivesLockAndUnlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedServerFixture(t, "")
		done := make(chan error, 1)
		go func() {
			_, err := server.SaveVault(ctx, nil)
			done <- err
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 || pending[0].Operation != apitokens.OperationManageVault {
			t.Fatal("SaveVault did not prompt for manage-vault")
		}
		resolveHostedBrowserApproval(t, server, pending[0].ID, apiapproval.OutcomeAllowPermanent)
		if err := <-done; err != nil || fake.Snapshot().State().Dirty {
			t.Fatalf("SaveVault with remembered allow: code = %v, dirty = %v; want OK and clean", status.Code(err), fake.Snapshot().State().Dirty)
		}
		if _, err := server.LockVault(ctx, nil); err != nil {
			t.Fatalf("LockVault using remembered rule: code = %v, want OK", status.Code(err))
		}
		if _, err := server.UnlockVault(ctx, nil); err != nil {
			t.Fatalf("UnlockVault using remembered rule: code = %v, want OK", status.Code(err))
		}
		token, err := fake.Snapshot().Authenticate(bellagioBearer, time.Now())
		if err != nil || len(token.Policies) != 1 || token.Policies[0].Effect != apitokens.EffectAllow {
			t.Error("reopened fake vault did not contain exactly one remembered allow")
		}
	})
}

func TestHostedServerRejectsRememberedUnlockWhileLocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedServerFixture(t, "")
		if err := lockHostedBrowserFixture(fake, ctx); err != nil {
			t.Fatal(err)
		}
		version := fake.Snapshot().State().Version
		done := make(chan error, 1)
		go func() {
			_, err := server.UnlockVault(ctx, nil)
			done <- err
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 {
			t.Fatal("UnlockVault did not prompt for manage-vault")
		}
		resolveHostedBrowserApproval(t, server, pending[0].ID, apiapproval.OutcomeAllowPermanent)
		if got := status.Code(<-done); got != codes.Unimplemented {
			t.Errorf("UnlockVault with remembered allow: code = %v, want Unimplemented", got)
		}
		if state := fake.Snapshot().State(); !state.Locked || state.Version != version {
			t.Error("UnlockVault with remembered allow modified the locked publication")
		}
	})
}

func TestHostedServerDeniesLifecycleWithoutDispatch(t *testing.T) {
	fake, server, ctx := newHostedServerFixture(t, apitokens.EffectDeny)
	fake.beforeDispatch = func() error {
		t.Error("denied LockVault reached the adapter")
		return nil
	}
	if _, err := server.LockVault(ctx, nil); status.Code(err) != codes.PermissionDenied {
		t.Errorf("LockVault: code = %v, want PermissionDenied", status.Code(err))
	}
	if len(server.ApprovalBroker().Pending()) != 0 {
		t.Error("denied LockVault created an approval")
	}
}

func TestHostedServerRechecksExpiryAfterApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedServerFixture(t, "")
		before := fake.owner.Snapshot()
		model := before.Model.Clone()
		token, ok, err := apitokens.TokenFromEntry(model.Entries[0])
		if err != nil || !ok {
			t.Fatal("Bellagio token fixture missing")
		}
		expires := time.Now().Add(time.Second)
		token.ExpiresAt = &expires
		model.Entries[0] = token.Entry(model.Entries[0].Path)
		if err := fake.owner.Commit(ctx, before.Version, vaultowner.Update{Model: vaultowner.FreezeModel(model)}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := server.LockVault(ctx, nil)
			done <- err
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 {
			t.Fatal("LockVault did not prompt before token expiry")
		}
		time.Sleep(time.Second)
		if _, _, err := server.ApprovalBroker().Resolve(pending[0].ID, apiapproval.OutcomeAllowOnce); err != nil {
			t.Fatal(err)
		}
		if got := status.Code(<-done); got != codes.Unauthenticated {
			t.Errorf("LockVault after token expiry: code = %v, want Unauthenticated", got)
		}
		if fake.owner.Snapshot().Locked {
			t.Error("expired token locked the vault")
		}
	})
}

func TestHostedServerRedactsLifecycleErrors(t *testing.T) {
	fake, server, ctx := newHostedServerFixture(t, apitokens.EffectAllow)
	const fixtureKey = "Benedict's vault key"
	fake.beforeDispatch = func() error { return errors.New(fixtureKey) }
	_, err := server.OpenVault(ctx, &keepassgov1.OpenVaultRequest{Password: fixtureKey})
	if status.Code(err) != codes.Internal || strings.Contains(status.Convert(err).Message(), fixtureKey) {
		t.Error("OpenVault did not return a redacted Internal error")
	}
	if len(server.AuditLog().Events()) != 0 {
		t.Error("OpenVault recorded an unexpected audit event for the backend error")
	}
}

const mirageBearer = "Ocean's Mirage crew"

type hostedLifecycleFake struct {
	*hostedTestAdapter
	locked      HostedSnapshot
	saved       vaultowner.FrozenModel
	replacement vaultowner.FrozenModel
	beforeCheck func() error
}

func (a *hostedLifecycleFake) Snapshot() HostedSnapshot {
	if a.owner.Snapshot().Locked {
		return a.locked
	}
	return a.hostedTestAdapter.Snapshot()
}

func (a *hostedLifecycleFake) Check(version vaultowner.Version) error {
	if a.beforeCheck != nil {
		if err := a.beforeCheck(); err != nil {
			return err
		}
	}
	return a.hostedTestAdapter.Check(version)
}

func (a *hostedLifecycleFake) replace(ctx context.Context) error {
	return a.owner.Attach(ctx, a.owner.Snapshot().Version, vaultowner.Update{Model: a.replacement})
}

func (a *hostedLifecycleFake) Lifecycle(ctx context.Context, req HostedLifecycleRequest) error {
	if a.beforeDispatch != nil {
		if err := a.beforeDispatch(); err != nil {
			return err
		}
	}
	change, err := req.Admit(ctx, a.owner)
	if err != nil {
		return err
	}
	switch change.Kind {
	case HostedSave:
		a.saved = a.owner.Snapshot().Model
		return a.owner.Commit(ctx, req.Version(), vaultowner.Update{Model: a.saved})
	case HostedLock:
		before := a.Snapshot()
		if err := a.owner.Retire(ctx, req.Version()); err != nil {
			return err
		}
		a.locked = HostedSnapshotAfterLock(a.owner.Snapshot(), before)
		return nil
	case HostedUnlock:
		return a.owner.Attach(ctx, req.Version(), vaultowner.Update{Model: a.saved})
	case HostedOpen:
		if change.Path == "Mirage.kdbx" {
			return a.owner.Attach(ctx, req.Version(), vaultowner.Update{Model: a.replacement})
		}
	}
	return errors.New("unexpected Ocean's crew lifecycle operation")
}

func newHostedServerFixture(t *testing.T, effect apitokens.Effect) (*hostedLifecycleFake, *HostedServer, context.Context) {
	t.Helper()
	bellagio := apitokens.Token{ID: "bellagio", Name: "Bellagio", SecretHash: hashSecretForTest(bellagioBearer)}
	if effect != "" {
		bellagio.Policies = []apitokens.PolicyRule{{
			Effect: effect, Operation: apitokens.OperationManageVault,
			Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}},
		}}
	}
	mirage := apitokens.Token{ID: "mirage", Name: "Mirage", SecretHash: hashSecretForTest(mirageBearer)}
	owner := attachHostedTestVault(t, vault.Model{Entries: []vault.Entry{bellagio.Entry(apitokens.EntryPath), {Title: "Benedict"}}})
	saved := owner.Snapshot().Model
	if err := owner.Commit(t.Context(), owner.Snapshot().Version, vaultowner.Update{Model: saved, Dirty: true}); err != nil {
		t.Fatal(err)
	}
	fake := &hostedLifecycleFake{
		hostedTestAdapter: &hostedTestAdapter{owner: owner},
		saved:             saved,
		replacement:       vaultowner.FreezeModel(vault.Model{Entries: []vault.Entry{mirage.Entry(apitokens.EntryPath)}}),
	}
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+bellagioBearer))
	return fake, NewHostedServer(fake), ctx
}

func requireHostedStatus(t *testing.T, server *HostedServer, ctx context.Context, locked, dirty bool, count uint32) {
	t.Helper()
	got, err := server.GetSessionStatus(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Locked != locked || got.Dirty != dirty || got.EntryCount != count {
		t.Errorf("GetSessionStatus = (locked %v, dirty %v, count %d), want (%v, %v, %d)", got.Locked, got.Dirty, got.EntryCount, locked, dirty, count)
	}
}
