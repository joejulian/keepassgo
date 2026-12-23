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

const (
	bellagioPage     = "https://bellagio.example.invalid/cage"
	bellagioPassword = "Benedict-Bellagio-combination"
	miragePassword   = "Benedict's Mirage combination"
)

func TestHostedBrowserScopedMatchAndCredential(t *testing.T) {
	fake, server, ctx := newHostedBrowserFixture(t, true)
	matches, err := server.FindBrowserLogins(ctx, &keepassgov1.FindBrowserLoginsRequest{PageUrl: bellagioPage})
	if err != nil || len(matches.GetMatches()) != 1 || matches.GetMatches()[0].GetId() != "bellagio-cage" ||
		matches.GetMatches()[0].GetQuality() != "exact-host" {
		t.Fatalf("FindBrowserLogins(Bellagio) code = %v, match count = %d; want one exact Bellagio match", status.Code(err), len(matches.GetMatches()))
	}
	resp, err := server.GetBrowserCredential(ctx, &keepassgov1.GetBrowserCredentialRequest{Id: "bellagio-cage", PageUrl: bellagioPage})
	if err != nil || resp.GetId() != "bellagio-cage" || resp.GetUsername() != "Danny" || resp.GetPassword() != bellagioPassword ||
		resp.GetUrl() != bellagioPage {
		t.Fatalf("GetBrowserCredential(Bellagio) code = %v, want authorized Bellagio fields", status.Code(err))
	}
	for _, tc := range []struct {
		id, page string
		want     codes.Code
	}{
		{id: "mirage-cage", page: bellagioPage, want: codes.PermissionDenied},
		{id: "bellagio-cage", page: "https://mirage.example.invalid", want: codes.InvalidArgument},
		{id: "bellagio-cage", page: "https://Danny:" + bellagioPassword + "@bellagio.example.invalid/%zz", want: codes.InvalidArgument},
		{id: "bellagio-token", want: codes.NotFound},
	} {
		resp, err := server.GetBrowserCredential(ctx, &keepassgov1.GetBrowserCredentialRequest{Id: tc.id, PageUrl: tc.page})
		requireHostedBrowserFailure(t, resp != nil, err, tc.want)
	}
	_, err = server.FindBrowserLogins(ctx, &keepassgov1.FindBrowserLoginsRequest{PageUrl: "https://Danny:" + bellagioPassword + "@bellagio.example.invalid/%zz"})
	requireHostedBrowserFailure(t, false, err, codes.InvalidArgument)
	fake.beforeCheck = func() error { return errors.New(bellagioPassword) }
	resp, err = server.GetBrowserCredential(ctx, &keepassgov1.GetBrowserCredentialRequest{Id: "bellagio-cage"})
	requireHostedBrowserFailure(t, resp != nil, err, codes.Internal)
	events := server.AuditLog().Events()
	if len(events) != 2 || events[0].Type != apiaudit.EventAutofillFound || events[1].Type != apiaudit.EventAutofillFound {
		t.Error("browser audit should contain only the successful match and read")
	}
}

func TestHostedBrowserCredentialApprovalFence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*hostedLifecycleFake, context.Context) error
		outcome apiapproval.Outcome
		want    codes.Code
	}{
		{name: "all fields approved", outcome: apiapproval.OutcomeAllowOnce, want: codes.OK},
		{name: "password denied", outcome: apiapproval.OutcomeDenyOnce, want: codes.PermissionDenied},
		{name: "replacement with same entry ID", change: (*hostedLifecycleFake).replace, outcome: apiapproval.OutcomeAllowOnce, want: codes.Aborted},
		{name: "same attachment edited", change: reviseHostedBrowserFixture, outcome: apiapproval.OutcomeAllowOnce, want: codes.Aborted},
		{name: "same attachment locked", change: lockHostedBrowserFixture, outcome: apiapproval.OutcomeAllowOnce, want: codes.Aborted},
		{name: "token expired", change: func(*hostedLifecycleFake, context.Context) error { time.Sleep(time.Second); return nil }, outcome: apiapproval.OutcomeAllowOnce, want: codes.Unauthenticated},
		{name: "remembered allow", outcome: apiapproval.OutcomeAllowPermanent, want: codes.OK},
		{name: "remembered deny", outcome: apiapproval.OutcomeDenyPermanent, want: codes.PermissionDenied},
		{name: "stale remembered allow", change: reviseHostedBrowserFixture, outcome: apiapproval.OutcomeAllowPermanent, want: codes.Aborted},
		{name: "expired remembered deny", change: func(*hostedLifecycleFake, context.Context) error { time.Sleep(time.Second); return nil }, outcome: apiapproval.OutcomeDenyPermanent, want: codes.Unauthenticated},
		{name: "canceled", want: codes.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake, server, ctx := newHostedBrowserFixture(t, false)
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				before := fake.Snapshot().State().Version
				var resp *keepassgov1.GetBrowserCredentialResponse
				var err error
				done := make(chan struct{})
				go func() {
					defer close(done)
					resp, err = server.GetBrowserCredential(ctx, &keepassgov1.GetBrowserCredentialRequest{Id: "bellagio-cage", PageUrl: bellagioPage})
				}()
				username := pendingHostedBrowserApproval(t, server, apitokens.OperationCopyUsername)
				resolveHostedBrowserApproval(t, server, username.ID, apiapproval.OutcomeAllowOnce)
				password := pendingHostedBrowserApproval(t, server, apitokens.OperationCopyPassword)
				if tc.change != nil {
					if err := tc.change(fake, ctx); err != nil {
						t.Fatal(err)
					}
				}
				if tc.outcome == "" {
					cancel()
				} else {
					resolveHostedBrowserApproval(t, server, password.ID, tc.outcome)
				}
				if tc.want == codes.OK {
					url := pendingHostedBrowserApproval(t, server, apitokens.OperationCopyURL)
					resolveHostedBrowserApproval(t, server, url.ID, apiapproval.OutcomeAllowOnce)
				}
				<-done
				if tc.want == codes.OK {
					if err != nil || resp.GetId() != "bellagio-cage" || resp.GetPassword() != bellagioPassword {
						t.Errorf("GetBrowserCredential(Bellagio after approvals) code = %v, want original credential", status.Code(err))
					}
				} else {
					requireHostedBrowserFailure(t, resp != nil, err, tc.want)
					for _, event := range server.AuditLog().Events() {
						if event.Type == apiaudit.EventAutofillFound {
							t.Error("failed GetBrowserCredential audited a credential return")
						}
					}
				}
				if len(server.ApprovalBroker().Pending()) != 0 {
					t.Error("GetBrowserCredential left a pending approval")
				}
				remembered := tc.outcome == apiapproval.OutcomeAllowPermanent || tc.outcome == apiapproval.OutcomeDenyPermanent
				if tc.change == nil && !remembered && fake.Snapshot().State().Version != before {
					t.Error("GetBrowserCredential modified the vault")
				}
				if remembered {
					effect := apitokens.EffectAllow
					if tc.outcome == apiapproval.OutcomeDenyPermanent {
						effect = apitokens.EffectDeny
					}
					token := fake.Snapshot().auth.tokens[0]
					got := hasPolicyRule(token.Policies, apitokens.PolicyRule{
						Effect: effect, Operation: password.Operation, Resource: password.Resource,
					})
					if got != (tc.change == nil) || len(token.Policies) > 1 {
						t.Errorf("GetBrowserCredential persisted exact password rule = %v, want %v", got, tc.change == nil)
					}
				}
			})
		})
	}
}

func TestHostedBrowserMatchApprovalRejectsReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedBrowserFixture(t, false)
		var resp *keepassgov1.FindBrowserLoginsResponse
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			resp, err = server.FindBrowserLogins(ctx, &keepassgov1.FindBrowserLoginsRequest{PageUrl: bellagioPage})
		}()
		pending := pendingHostedMatchApproval(t, server)
		if err := fake.replace(ctx); err != nil {
			t.Fatal(err)
		}
		resolveHostedBrowserApproval(t, server, pending.ID, apiapproval.OutcomeAllowOnce)
		<-done
		requireHostedBrowserFailure(t, resp != nil, err, codes.Aborted)
	})
}

func TestHostedBrowserRememberedMatchScopeAndReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedBrowserFixture(t, false)
		req := &keepassgov1.FindBrowserLoginsRequest{PageUrl: bellagioPage}
		done := make(chan error, 1)
		var first *keepassgov1.FindBrowserLoginsResponse
		go func() {
			var err error
			first, err = server.FindBrowserLogins(ctx, req)
			done <- err
		}()
		pending := pendingHostedMatchApproval(t, server)
		resolveHostedBrowserApproval(t, server, pending.ID, apiapproval.OutcomeAllowPermanent)
		if err := <-done; err != nil || len(first.GetMatches()) != 1 || first.GetMatches()[0].GetId() != "bellagio-cage" {
			t.Fatalf("FindBrowserLogins with remembered allow: code = %v, matches = %d; want Bellagio only", status.Code(err), len(first.GetMatches()))
		}
		version := fake.Snapshot().State().Version
		if _, _, err := server.ApprovalBroker().Resolve(pending.ID, apiapproval.OutcomeDenyPermanent); !errors.Is(err, apiapproval.ErrRequestNotFound) {
			t.Errorf("Resolve(completed request) = %v, want request not found", err)
		}
		next, err := server.FindBrowserLogins(ctx, req)
		if err != nil || len(next.GetMatches()) != 1 || next.GetMatches()[0].GetId() != "bellagio-cage" || fake.Snapshot().State().Version != version {
			t.Errorf("FindBrowserLogins using saved rule: code = %v, matches = %d; want Bellagio only and unchanged version", status.Code(err), len(next.GetMatches()))
		}
	})
}

func TestHostedBrowserRememberedApprovalAdmissionAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name        string
		atAdmission bool
		expire      bool
		want        codes.Code
	}{
		{name: "cancel before mutation admission", atAdmission: true, want: codes.Canceled},
		{name: "expire before mutation admission", atAdmission: true, expire: true, want: codes.Unauthenticated},
		{name: "replacement after approval commit", want: codes.Aborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake, server, ctx := newHostedBrowserFixture(t, false)
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				before := fake.Snapshot().State().Version
				if tc.atAdmission {
					fake.beforeDispatch = func() error {
						if tc.expire {
							time.Sleep(time.Second)
						} else {
							cancel()
						}
						return nil
					}
				} else {
					fake.afterMutation = func() error { return fake.replace(ctx) }
				}
				done := make(chan error, 1)
				var resp *keepassgov1.FindBrowserLoginsResponse
				go func() {
					var err error
					resp, err = server.FindBrowserLogins(ctx, &keepassgov1.FindBrowserLoginsRequest{PageUrl: bellagioPage})
					done <- err
				}()
				pending := pendingHostedMatchApproval(t, server)
				resolveHostedBrowserApproval(t, server, pending.ID, apiapproval.OutcomeAllowPermanent)
				err := <-done
				requireHostedBrowserFailure(t, resp != nil, err, tc.want)
				view := fake.Snapshot()
				if tc.atAdmission && view.State().Version != before || len(view.auth.tokens[0].Policies) != 0 {
					t.Error("FindBrowserLogins persisted into a rejected admission or replacement")
				}
			})
		})
	}
}

func pendingHostedMatchApproval(t *testing.T, server *HostedServer) apiapproval.Request {
	t.Helper()
	synctest.Wait()
	pending := server.ApprovalBroker().Pending()
	if len(pending) != 1 || pending[0].Operation != apitokens.OperationListEntries {
		t.Fatal("FindBrowserLogins(Bellagio) did not prompt for list-entries")
	}
	return pending[0]
}

func pendingHostedBrowserApproval(t *testing.T, server *HostedServer, op apitokens.Operation) apiapproval.Request {
	t.Helper()
	synctest.Wait()
	pending := server.ApprovalBroker().Pending()
	if len(pending) != 1 || pending[0].Operation != op || pending[0].Resource.EntryID != "bellagio-cage" ||
		pending[0].Details.Action != apiapproval.ActionRetrieveCredential {
		t.Fatalf("GetBrowserCredential(Bellagio) pending count = %d, want one %s prompt for Bellagio", len(pending), op)
	}
	return pending[0]
}

func resolveHostedBrowserApproval(t *testing.T, server *HostedServer, id string, outcome apiapproval.Outcome) {
	t.Helper()
	if _, _, err := server.ApprovalBroker().Resolve(id, outcome); err != nil {
		t.Fatal(err)
	}
}

func requireHostedBrowserFailure(t *testing.T, response bool, err error, want codes.Code) {
	t.Helper()
	if response || status.Code(err) != want {
		t.Errorf("browser RPC response present = %v, code = %v; want no response and %v", response, status.Code(err), want)
	}
	message := status.Convert(err).Message()
	for _, secret := range []string{bellagioPassword, miragePassword, bellagioBearer} {
		if strings.Contains(message, secret) {
			t.Error("browser RPC error exposed a fixture secret")
		}
	}
}

func lockHostedBrowserFixture(fake *hostedLifecycleFake, ctx context.Context) error {
	before := fake.Snapshot()
	if err := fake.owner.Retire(ctx, before.State().Version); err != nil {
		return err
	}
	fake.locked = HostedSnapshotAfterLock(fake.owner.Snapshot(), before)
	return nil
}

func reviseHostedBrowserFixture(fake *hostedLifecycleFake, ctx context.Context) error {
	state := fake.Snapshot().State()
	return fake.owner.Commit(ctx, state.Version, vaultowner.Update{Model: fake.replacement})
}

func newHostedBrowserFixture(t *testing.T, scoped bool) (*hostedLifecycleFake, *HostedServer, context.Context) {
	t.Helper()
	expires := time.Now().Add(time.Second)
	token := apitokens.Token{ID: "bellagio-token", Name: "Bellagio", SecretHash: hashSecretForTest(bellagioBearer)}
	if scoped {
		for _, op := range []apitokens.Operation{apitokens.OperationListEntries, apitokens.OperationCopyUsername, apitokens.OperationCopyPassword, apitokens.OperationCopyURL} {
			token.Policies = append(token.Policies,
				apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: op, Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root", "Bellagio"}}},
				apitokens.PolicyRule{Effect: apitokens.EffectDeny, Operation: op, Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root", "Mirage"}}})
		}
	} else {
		token.ExpiresAt = &expires
	}
	tokenEntry := token.Entry(apitokens.EntryPath)
	bellagio := vault.Entry{ID: "bellagio-cage", Title: "Bellagio Cage", Username: "Danny", Password: bellagioPassword, URL: bellagioPage, Path: []string{"keepass", "Bellagio"}}
	mirage := vault.Entry{ID: "mirage-cage", Title: "Mirage Cage", Username: "Rusty", Password: miragePassword, URL: bellagioPage, Path: []string{"keepass", "Mirage"}}
	owner := attachHostedTestVault(t, vault.Model{Entries: []vault.Entry{tokenEntry, bellagio, mirage}})
	mirage.ID = bellagio.ID
	fake := &hostedLifecycleFake{
		hostedTestAdapter: &hostedTestAdapter{owner: owner},
		replacement:       vaultowner.FreezeModel(vault.Model{Entries: []vault.Entry{tokenEntry, mirage}}),
	}
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+bellagioBearer))
	return fake, NewHostedServer(fake), ctx
}
