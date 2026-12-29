package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestLookupRejectsApprovalAfterVaultSwitch(t *testing.T) {
	const page = "https://bellagio.example.invalid/login"
	for _, lookup := range []struct {
		name string
		call func(context.Context, *Server) (bool, error)
	}{
		{name: "browser matches", call: func(ctx context.Context, s *Server) (bool, error) {
			resp, err := s.FindBrowserLogins(ctx, &keepassgov1.FindBrowserLoginsRequest{PageUrl: page})
			return resp != nil, err
		}},
		{name: "list path", call: func(ctx context.Context, s *Server) (bool, error) {
			resp, err := s.ListEntries(ctx, &keepassgov1.ListEntriesRequest{Path: []string{"Crew"}})
			return resp != nil, err
		}},
		{name: "search entries", call: func(ctx context.Context, s *Server) (bool, error) {
			resp, err := s.ListEntries(ctx, &keepassgov1.ListEntriesRequest{Query: "Bellagio"})
			return resp != nil, err
		}},
		{name: "entry history", call: func(ctx context.Context, s *Server) (bool, error) {
			resp, err := s.ListEntryHistory(ctx, &keepassgov1.ListEntryHistoryRequest{Id: "linus-login"})
			return resp != nil, err
		}},
		{name: "download attachment", call: func(ctx context.Context, s *Server) (bool, error) {
			resp, err := s.DownloadAttachment(ctx, &keepassgov1.DownloadAttachmentRequest{EntryId: "linus-login", Name: "route.txt"})
			return resp != nil, err
		}},
	} {
		t.Run(lookup.name, func(t *testing.T) {
			for _, decision := range []apiapproval.Outcome{apiapproval.OutcomeAllowOnce, apiapproval.OutcomeAllowPermanent} {
				t.Run(string(decision), func(t *testing.T) {
					tokenEntry := testAPITokenEntry(t)
					login := vault.Entry{
						ID: "linus-login", Title: "Bellagio rehearsal", URL: page, Path: []string{"Root", "Crew"},
						History: []vault.Entry{{ID: "linus-history", Title: "Earlier route"}}, Attachments: map[string][]byte{"route.txt": []byte("prop map")},
					}
					manager := new(session.Manager)
					if err := manager.ConfigureSecurity(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}); err != nil {
						t.Fatal(err)
					}
					if err := manager.Create(vault.Model{Entries: []vault.Entry{login, tokenEntry}}, vault.MasterKey{Password: "Bellagio rehearsal"}); err != nil {
						t.Fatal(err)
					}
					s := NewServerWithLifecycle(vault.Model{}, nil, nil, manager)
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					auth := metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
					type outcome struct {
						returned bool
						err      error
					}
					done := make(chan outcome, 1)
					go func() {
						returned, err := lookup.call(auth, s)
						done <- outcome{returned, err}
					}()
					prompt := waitForServerPendingApproval(t, s, 1)[0]
					next := vault.Model{Entries: []vault.Entry{tokenEntry}}
					if err := manager.Create(next, vault.MasterKey{Password: "Mirage rehearsal"}); err != nil {
						t.Fatal(err)
					}
					// Exercise both an unchanged and a refreshed hosted cache.
					if decision == apiapproval.OutcomeAllowPermanent {
						s.SetSessionState(next, false, false)
					}
					if _, _, err := s.ResolveApproval(prompt.ID, decision); err != nil {
						t.Fatal(err)
					}
					select {
					case got := <-done:
						if status.Code(got.err) != codes.Aborted || got.returned {
							t.Errorf("lookup after vault switch: status=%s, returned response=%t; want Aborted without response", status.Code(got.err), got.returned)
						}
					case <-ctx.Done():
						t.Fatal("lookup did not finish")
					}
					model, err := manager.Current()
					if err != nil {
						t.Fatal(err)
					}
					tokens, err := apitokens.Entries(model)
					if err != nil || len(tokens) != 1 || len(tokens[0].Policies) != 0 {
						t.Errorf("Mirage token policy state after stale approval: token count=%d, err=%v; want its original token without rules", len(tokens), err)
					}
				})
			}
		})
	}
}

func TestHistoryAndAttachmentRejectTokenDisabledInLiveVault(t *testing.T) {
	manager := new(session.Manager)
	if err := manager.ConfigureSecurity(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}); err != nil {
		t.Fatal(err)
	}
	tokenEntry := testAPITokenEntry(t, apitokens.PolicyRule{
		Effect: apitokens.EffectAllow, Operation: apitokens.OperationReadEntry,
		Resource: apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: "linus-login", Path: []string{"Root", "Crew"}},
	})
	login := vault.Entry{
		ID: "linus-login", Title: "Bellagio rehearsal", Path: []string{"Root", "Crew"},
		History: []vault.Entry{{ID: "linus-history", Title: "Earlier route"}}, Attachments: map[string][]byte{"route.txt": []byte("prop map")},
	}
	if err := manager.Create(vault.Model{Entries: []vault.Entry{tokenEntry, login}}, vault.MasterKey{Password: "Bellagio rehearsal"}); err != nil {
		t.Fatal(err)
	}
	model, revision, err := manager.MutationSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	s := NewServerWithLifecycle(model, nil, nil, manager)
	s.SetSessionState(model, false, false)
	model = model.Clone()
	tokens, err := apitokens.Entries(model)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("Bellagio tokens = %d, %v; want one", len(tokens), err)
	}
	if err := apitokens.Upsert(&model, apitokens.Disable(tokens[0])); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.CommitMutation(revision, model); err != nil {
		t.Fatal(err)
	}
	// Do not refresh the host cache after the local token disable.
	auth := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
	if resp, err := s.DownloadAttachment(auth, &keepassgov1.DownloadAttachmentRequest{EntryId: login.ID, Name: "route.txt"}); status.Code(err) != codes.Unauthenticated || resp != nil {
		t.Errorf("download after disabling token: status=%s, returned=%t; want Unauthenticated without content", status.Code(err), resp != nil)
	}
	if resp, err := s.ListEntryHistory(auth, &keepassgov1.ListEntryHistoryRequest{Id: login.ID}); status.Code(err) != codes.Unauthenticated || resp != nil {
		t.Errorf("history after disabling token: status=%s, returned=%t; want Unauthenticated without history", status.Code(err), resp != nil)
	}
}

func TestBrowserCredentialPinsRevisionAcrossApprovals(t *testing.T) {
	for _, name := range []string{"permanent approval", "switch between checks", "switch before disclosure"} {
		t.Run(name, func(t *testing.T) {
			switchBetween := name == "switch between checks"
			switchAtEnd := name == "switch before disclosure"
			login := vault.Entry{ID: "bellagio-login", Title: "Bellagio rehearsal", Username: "linus", Password: "rehearsal only"}
			tokenEntry := testAPITokenEntry(t)
			manager := new(session.Manager)
			if err := manager.Create(vault.Model{Entries: []vault.Entry{login, tokenEntry}},
				vault.MasterKey{Password: "Bellagio rehearsal"}); err != nil {
				t.Fatal(err)
			}
			s := NewServerWithLifecycle(vault.Model{}, nil, nil, manager)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			auth := metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
			prompts := make(chan apiapproval.Request, 2)
			var switchOnce sync.Once
			var switchErr error
			completed := 0
			s.ApprovalBroker().SetChangeNotifier(func() {
				pending := s.ApprovalBroker().Pending()
				if len(pending) > 0 {
					prompts <- pending[0]
					return
				}
				completed++
				if (switchBetween && completed == 1) || (switchAtEnd && completed == 2) {
					// The broker removes the approval before the request
					// continues. Leave the cache stale in the final case.
					switchOnce.Do(func() {
						another := login
						another.Title = "Mirage rehearsal"
						next := vault.Model{Entries: []vault.Entry{another, tokenEntry}}
						switchErr = manager.Create(next, vault.MasterKey{Password: "Mirage rehearsal"})
						if switchBetween {
							s.SetSessionState(next, false, false)
						}
					})
				}
			})
			type outcome struct {
				response *keepassgov1.GetBrowserCredentialResponse
				err      error
			}
			done := make(chan outcome, 1)
			go func() {
				response, err := s.GetBrowserCredential(auth, &keepassgov1.GetBrowserCredentialRequest{Id: login.ID})
				done <- outcome{response, err}
			}()
			select {
			case prompt := <-prompts:
				if prompt.Operation != apitokens.OperationCopyUsername {
					t.Fatalf("first Bellagio approval = %q, want copy username", prompt.Operation)
				}
				decision := apiapproval.OutcomeAllowPermanent
				if switchBetween || switchAtEnd {
					decision = apiapproval.OutcomeAllowOnce
				}
				if _, _, err := s.ResolveApproval(prompt.ID, decision); err != nil {
					t.Fatal(err)
				}
			case got := <-done:
				t.Fatalf("browser request finished before its first approval: %v", got.err)
			case <-ctx.Done():
				t.Fatal("no username approval")
			}
			select {
			case prompt := <-prompts:
				if switchBetween || prompt.Operation != apitokens.OperationCopyPassword {
					t.Fatalf("unexpected second approval %q", prompt.Operation)
				}
				decision := apiapproval.OutcomeAllowPermanent
				if switchAtEnd {
					decision = apiapproval.OutcomeAllowOnce
				}
				if _, _, err := s.ResolveApproval(prompt.ID, decision); err != nil {
					t.Fatal(err)
				}
				select {
				case got := <-done:
					if switchAtEnd {
						if status.Code(got.err) != codes.Aborted || got.response != nil || switchErr != nil {
							t.Errorf("browser request at disclosure: status=%v, returned credential=%t, switch error=%v; want Aborted and no credential", status.Code(got.err), got.response != nil, switchErr)
						}
					} else if got.err != nil || got.response.GetId() != login.ID {
						t.Errorf("browser request after both approvals: %v, want Bellagio credential", got.err)
					}
				case <-ctx.Done():
					t.Fatal("browser request did not finish after both approvals")
				}
			case got := <-done:
				if !switchBetween || status.Code(got.err) != codes.Aborted || got.response != nil || switchErr != nil {
					t.Errorf("browser request between checks: status=%v, returned credential=%t, switch error=%v; want Aborted and no credential", status.Code(got.err), got.response != nil, switchErr)
				}
			case <-ctx.Done():
				t.Fatal("browser request did not reach the next check or abort")
			}
			model, err := manager.Current()
			if err != nil {
				t.Fatal(err)
			}
			tokens, err := apitokens.Entries(model)
			if err != nil || len(tokens) != 1 {
				t.Fatalf("tokens after browser request: count=%d, err=%v; want one", len(tokens), err)
			}
			wantRules := 2
			if switchBetween || switchAtEnd {
				wantRules = 0
			}
			if got := len(tokens[0].Policies); got != wantRules {
				t.Errorf("rules after browser request = %d, want %d", got, wantRules)
			}
		})
	}
}

func TestPermanentApprovalUsesHostedEditRevision(t *testing.T) {
	for _, stale := range []bool{false, true} {
		name := "same revision"
		if stale {
			name = "changed while waiting"
		}
		t.Run(name, func(t *testing.T) {
			model := vault.Model{Entries: []vault.Entry{testAPITokenEntry(t)}}
			manager := new(session.Manager)
			if err := manager.Create(model, vault.MasterKey{Password: "Bellagio rehearsal"}); err != nil {
				t.Fatal(err)
			}
			s := NewServerWithLifecycle(model, nil, nil, manager)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			auth := metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
			done := make(chan error, 1)
			go func() {
				_, err := s.UpsertEntry(auth, &keepassgov1.UpsertEntryRequest{
					Entry: &keepassgov1.Entry{Id: "linus-plan", Title: "Linus's blueprint"},
				})
				done <- err
			}()
			pending := waitForServerPendingApproval(t, s, 1)[0]
			if stale {
				model.UpsertEntry(vault.Entry{ID: "rusty-route", Title: "Rusty's escape route"})
				manager.Replace(model)
				s.SetSessionState(model, false, true)
			}
			if _, _, err := s.ResolveApproval(pending.ID, apiapproval.OutcomeAllowPermanent); err != nil {
				t.Fatal(err)
			}
			want := codes.OK
			if stale {
				want = codes.Aborted
			}
			select {
			case err := <-done:
				if status.Code(err) != want {
					t.Errorf("Linus edit after permanent approval = %v, want %s", err, want)
				}
			case <-ctx.Done():
				t.Fatal("hosted edit did not finish")
			}
			current, err := manager.Current()
			if err != nil {
				t.Fatal(err)
			}
			_, entryErr := current.EntryByID("linus-plan")
			tokens, err := apitokens.Entries(current)
			if err != nil || len(tokens) != 1 {
				t.Fatalf("Bellagio tokens after approval = %d, %v; want one token", len(tokens), err)
			}
			if (entryErr == nil) == stale || (len(tokens[0].Policies) != 0) == stale {
				t.Errorf("after approval: entry err=%v, policy count=%d, want edit and rule applied=%t", entryErr, len(tokens[0].Policies), !stale)
			}
		})
	}
}

type pausedHostedCommit struct {
	*session.Manager
	started chan struct{}
	proceed <-chan struct{}
}

func (b pausedHostedCommit) CommitMutation(rev session.MutationRevision, model vault.Model) (vault.Model, session.MutationRevision, error) {
	b.started <- struct{}{}
	<-b.proceed
	return b.Manager.CommitMutation(rev, model)
}

func TestHostedEditCannotReplaceConcurrentSyncRevision(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	root := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}}
	model := vault.Model{
		Groups: [][]string{{"Root"}},
		Entries: []vault.Entry{testAPITokenEntry(t,
			apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateEntry, Resource: root},
		)},
	}
	cfg, err := vault.NewSecurityConfig(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES})
	if err != nil {
		t.Fatal(err)
	}
	var image bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&image, model, key, cfg); err != nil {
		t.Fatal(err)
	}
	putStarted, releasePUT := make(chan struct{}), make(chan struct{})
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"bellagio-v1"`)
			_, _ = w.Write(image.Bytes())
		case http.MethodPut:
			close(putStarted)
			select {
			case <-releasePUT:
				w.Header().Set("ETag", `"bellagio-v2"`)
				w.WriteHeader(http.StatusNoContent)
			case <-ctx.Done():
			}
		}
	}))
	t.Cleanup(dav.Close)

	manager := new(session.Manager)
	if err := manager.OpenRemote(webdav.Client{BaseURL: dav.URL}, "bellagio.kdbx", key); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.SnapshotForSynchronization()
	merged, err := snapshot.Current()
	if err != nil {
		t.Fatal(err)
	}
	merged.UpsertEntry(vault.Entry{ID: "rusty-route", Title: "Rusty's escape route"})
	snapshot.Replace(merged)
	prepared, err := session.PrepareSynchronization(snapshot)
	if err != nil {
		t.Fatal(err)
	}

	started, proceed := make(chan struct{}, 1), make(chan struct{})
	defer func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	}()
	s := NewServerWithLifecycle(model, nil, nil, pausedHostedCommit{manager, started, proceed})
	auth := metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
	req := &keepassgov1.UpsertEntryRequest{
		Entry: &keepassgov1.Entry{Id: "linus-plan", Title: "Linus's blueprint"},
	}
	editDone, syncDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := s.UpsertEntry(auth, req)
		editDone <- err
	}()
	select {
	case <-started:
	case err := <-editDone:
		t.Fatalf("hosted edit failed before commit: %v", err)
	case <-ctx.Done():
		t.Fatal("hosted edit never reached commit")
	}
	go func() { syncDone <- manager.ApplyPreparedSynchronization(prepared) }()
	select {
	case <-putStarted:
	case err := <-syncDone:
		t.Fatalf("sync ended before PUT: %v", err)
	case <-ctx.Done():
		t.Fatal("sync never reached PUT")
	}
	close(proceed)
	close(releasePUT)
	select {
	case err := <-syncDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("sync did not finish")
	}
	select {
	case err := <-editDone:
		if status.Code(err) != codes.Aborted {
			t.Errorf("stale hosted edit = %v, want Aborted", err)
		}
	case <-ctx.Done():
		t.Fatal("hosted edit did not finish")
	}
	current, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := current.EntryByID("rusty-route"); err != nil || entry.Title != "Rusty's escape route" {
		t.Errorf("Rusty's merged entry = %q, %v; want synchronized route", entry.Title, err)
	}
	if _, err := current.EntryByID("linus-plan"); err == nil {
		t.Error("stale Linus edit was applied to the merged vault")
	}
	if _, err := s.UpsertEntry(auth, req); err != nil {
		t.Fatalf("retry of Linus's edit on the merged revision: %v", err)
	}
	current, err = manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"rusty-route", "linus-plan"} {
		if _, err := current.EntryByID(id); err != nil {
			t.Errorf("entry %q after retry: %v, want both sync and hosted changes", id, err)
		}
	}
}
