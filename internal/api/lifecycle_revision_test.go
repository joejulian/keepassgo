package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func lifecycleFixture(t *testing.T, rules ...apitokens.PolicyRule) (*session.Manager, vault.MasterKey, vault.Model) {
	t.Helper()
	manager := new(session.Manager)
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	model := vault.Model{Entries: []vault.Entry{testAPITokenEntry(t, rules...), {ID: "route", Title: "Bellagio route"}}}
	if err := manager.ConfigureSecurity(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Create(model, key); err != nil {
		t.Fatal(err)
	}
	return manager, key, model
}

var allowLifecycle = apitokens.PolicyRule{
	Effect: apitokens.EffectAllow, Operation: apitokens.OperationManageVault,
	Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}},
}

func TestInitialSeedAuthorizesFirstOpen(t *testing.T) {
	manager := new(session.Manager)
	var destination session.Manager
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	if _, err := destination.CreateLocal(path, key, vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}, false); err != nil {
		t.Fatal(err)
	}
	seed := vault.Model{Entries: []vault.Entry{testAPITokenEntry(t, allowLifecycle)}}
	s := NewServerWithLifecycle(seed, nil, nil, manager)
	auth := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
	if _, err := s.OpenVault(auth, &keepassgov1.OpenVaultRequest{Path: path, Password: key.Password}); err != nil {
		t.Fatalf("first OpenVault with seeded token: %v", err)
	}
	if _, err := s.GetSessionStatus(auth, &keepassgov1.GetSessionStatusRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("seeded token after opening Bellagio = %v, want Unauthenticated", err)
	}
}

func TestLockedLifecycleUsesLiveTokenProjection(t *testing.T) {
	for _, name := range []string{"full lock", "quick lock", "revoked before lock"} {
		t.Run(name, func(t *testing.T) {
			manager, key, model := lifecycleFixture(t, allowLifecycle)
			s := NewServerWithLifecycle(model, nil, nil, manager)
			s.SetSessionState(model, false, false)
			if name == "revoked before lock" {
				current, revision, err := manager.MutationSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				tokens, err := apitokens.Entries(current)
				if err != nil || len(tokens) != 1 {
					t.Fatalf("Bellagio tokens = %d, %v; want one", len(tokens), err)
				}
				if err := apitokens.Upsert(&current, apitokens.Revoke(tokens[0], time.Now())); err != nil {
					t.Fatal(err)
				}
				if _, _, err := manager.CommitMutation(revision, current); err != nil {
					t.Fatal(err)
				}
			}
			lock := manager.Lock
			if name != "full lock" {
				lock = manager.QuickLock
			}
			if err := lock(); err != nil {
				t.Fatal(err)
			}
			auth := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
			report, err := s.GetSessionStatus(auth, &keepassgov1.GetSessionStatusRequest{})
			if name == "revoked before lock" {
				if status.Code(err) != codes.Unauthenticated || report != nil {
					t.Errorf("locked status after revocation = %v; want Unauthenticated without a response", err)
				}
				calls := []struct {
					name string
					call func() error
				}{
					{"open", func() error { _, err := s.OpenVault(auth, &keepassgov1.OpenVaultRequest{}); return err }},
					{"open remote", func() error { _, err := s.OpenRemoteVault(auth, &keepassgov1.OpenRemoteVaultRequest{}); return err }},
					{"save", func() error { _, err := s.SaveVault(auth, &keepassgov1.SaveVaultRequest{}); return err }},
					{"lock", func() error { _, err := s.LockVault(auth, &keepassgov1.LockVaultRequest{}); return err }},
					{"unlock", func() error {
						_, err := s.UnlockVault(auth, &keepassgov1.UnlockVaultRequest{Password: key.Password})
						return err
					}},
				}
				before := manager.LifecycleSnapshot().Revision
				for _, op := range calls {
					if err := op.call(); status.Code(err) != codes.Unauthenticated {
						t.Errorf("%s after revocation = %v, want Unauthenticated", op.name, err)
					}
				}
				if manager.LifecycleSnapshot().Revision != before || !manager.QuickUnlockAvailable() {
					t.Error("revoked lifecycle calls changed the revision or Quick Lock")
				}
				return
			}
			if err != nil || !report.GetLocked() || report.GetEntryCount() != 2 {
				t.Errorf("authorized Bellagio status = %v, %v; want locked with two entries", report, err)
			}
			if _, err := s.UnlockVault(auth, &keepassgov1.UnlockVaultRequest{Password: key.Password}); err != nil || manager.IsLocked() {
				t.Errorf("authorized Bellagio unlock = %v, locked=%t; want unlocked", err, manager.IsLocked())
			}
		})
	}
}

func TestLockedApprovalResolverRejectsPermanentChoices(t *testing.T) {
	manager, key, model := lifecycleFixture(t)
	s := NewServerWithLifecycle(model, nil, nil, manager)
	if err := manager.Lock(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	auth := metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
	done := make(chan error, 1)
	go func() {
		_, err := s.UnlockVault(auth, &keepassgov1.UnlockVaultRequest{Password: key.Password})
		done <- err
	}()
	prompt := waitForServerPendingApproval(t, s, 1)[0]
	for _, decision := range []apiapproval.Outcome{apiapproval.OutcomeAllowPermanent, apiapproval.OutcomeDenyPermanent} {
		if _, _, err := s.ResolveApproval(prompt.ID, decision); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("ResolveApproval(%s) while locked = %v, want FailedPrecondition", decision, err)
		}
	}
	if _, _, err := s.ResolveApproval(prompt.ID, apiapproval.OutcomeAllowOnce); err != nil {
		t.Fatalf("Allow Once for locked Bellagio: %v", err)
	}
	select {
	case err := <-done:
		if err != nil || manager.IsLocked() {
			t.Errorf("UnlockVault after Allow Once = %v, locked=%t; want unlocked", err, manager.IsLocked())
		}
	case <-ctx.Done():
		t.Fatal("one-time approval did not complete the unlock")
	}
}

func TestLifecycleApprovalCannotLockReplacementVault(t *testing.T) {
	manager, key, model := lifecycleFixture(t)
	s := NewServerWithLifecycle(model, nil, nil, manager)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	auth := metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
	done := make(chan error, 1)
	go func() {
		_, err := s.LockVault(auth, &keepassgov1.LockVaultRequest{})
		done <- err
	}()
	prompt := waitForServerPendingApproval(t, s, 1)[0]
	if prompt.Operation != apitokens.OperationManageVault {
		t.Fatalf("Bellagio approval = %q, want manage vault", prompt.Operation)
	}
	if err := manager.Create(model, key); err != nil {
		t.Fatal(err)
	}
	replacement := manager.LifecycleSnapshot().Revision
	if _, _, err := s.ResolveApproval(prompt.ID, apiapproval.OutcomeAllowOnce); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if status.Code(err) != codes.Aborted || manager.IsLocked() || manager.LifecycleSnapshot().Revision != replacement {
			t.Errorf("approved lock after replacement = %v, locked=%t; want Aborted with replacement unchanged", err, manager.IsLocked())
		}
	case <-ctx.Done():
		t.Fatal("pending lock did not finish")
	}
}
