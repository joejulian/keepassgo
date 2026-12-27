package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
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
