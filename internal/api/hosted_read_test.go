package api

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestHostedReadProjections(t *testing.T) {
	crew := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root", "Bellagio"}}
	policies := []apitokens.PolicyRule{
		{Effect: apitokens.EffectAllow, Operation: apitokens.OperationListEntries, Resource: crew},
		{Effect: apitokens.EffectAllow, Operation: apitokens.OperationReadEntry, Resource: crew},
		{Effect: apitokens.EffectAllow, Operation: apitokens.OperationListGroups, Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}}},
		{Effect: apitokens.EffectAllow, Operation: apitokens.OperationListTemplates, Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: templatePolicyPath}},
	}
	_, server, ctx := newHostedReadFixture(t, policies)
	entries, err := server.ListEntries(ctx, &keepassgov1.ListEntriesRequest{Path: []string{"Bellagio"}})
	if err != nil || len(entries.GetEntries()) != 1 || !slices.Equal(entries.GetEntries()[0].GetPath(), []string{"Bellagio"}) {
		t.Errorf("ListEntries(Bellagio): count = %d, code = %v; want one entry with a visible path", len(entries.GetEntries()), status.Code(err))
	}
	search, err := server.ListEntries(ctx, &keepassgov1.ListEntriesRequest{Query: "Cage"})
	if err != nil || len(search.GetEntries()) != 1 || search.GetEntries()[0].GetId() != "cage" {
		t.Errorf("ListEntries(Cage search): count = %d, code = %v; want one allowed entry", len(search.GetEntries()), status.Code(err))
	}
	groups, err := server.ListGroups(ctx, nil)
	if err != nil || !slices.Equal(groups.GetNames(), []string{"Bellagio", "Mirage"}) {
		t.Errorf("ListGroups(root): names = %v, code = %v; want Bellagio and Mirage", groups.GetNames(), status.Code(err))
	}
	history, err := server.ListEntryHistory(ctx, &keepassgov1.ListEntryHistoryRequest{Id: "cage"})
	if err != nil || len(history.GetEntries()) != 1 || history.GetEntries()[0].GetPassword() != "Rusty's old plan" {
		t.Errorf("ListEntryHistory(cage): count = %d, code = %v; want one historical version", len(history.GetEntries()), status.Code(err))
	}
	templates, err := server.ListTemplates(ctx, nil)
	if err != nil || len(templates.GetTemplates()) != 1 || templates.GetTemplates()[0].GetTitle() != "Ocean's plan" {
		t.Errorf("ListTemplates(): count = %d, code = %v; want one heist template", len(templates.GetTemplates()), status.Code(err))
	}
	names, err := server.ListAttachments(ctx, &keepassgov1.ListAttachmentsRequest{EntryId: "cage"})
	if err != nil || !slices.Equal(names.GetNames(), []string{"cage", "van"}) {
		t.Errorf("ListAttachments(cage): names = %v, code = %v; want cage and van", names.GetNames(), status.Code(err))
	}
	data, err := server.DownloadAttachment(ctx, &keepassgov1.DownloadAttachmentRequest{EntryId: "cage", Name: "van"})
	if err != nil || string(data.GetContent()) != "Basher's van" {
		t.Errorf("DownloadAttachment(cage, van): code = %v; want the van plans", status.Code(err))
	}
}

func TestHostedReadApprovalFencesSameID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome apiapproval.Outcome
		replace bool
		want    codes.Code
	}{
		{name: "allow once after switch", outcome: apiapproval.OutcomeAllowOnce, replace: true, want: codes.Aborted},
		{name: "permanent allow after switch", outcome: apiapproval.OutcomeAllowPermanent, replace: true, want: codes.Aborted},
		{name: "permanent allow", outcome: apiapproval.OutcomeAllowPermanent, want: codes.OK},
		{name: "permanent deny", outcome: apiapproval.OutcomeDenyPermanent, want: codes.PermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake, server, ctx := newHostedReadFixture(t, nil)
				var response *keepassgov1.DownloadAttachmentResponse
				var err error
				go func() {
					response, err = server.DownloadAttachment(ctx, &keepassgov1.DownloadAttachmentRequest{EntryId: "cage", Name: "van"})
				}()
				synctest.Wait()
				pending := server.ApprovalBroker().Pending()
				if len(pending) != 1 || pending[0].Operation != apitokens.OperationReadEntry || pending[0].Resource.EntryID != "cage" {
					t.Fatal("DownloadAttachment(cage, van) did not request approval for the cage entry")
				}
				if tc.replace {
					if err := fake.replace(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if _, _, err := server.ApprovalBroker().Resolve(pending[0].ID, tc.outcome); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if status.Code(err) != tc.want || (response != nil) != (tc.want == codes.OK) {
					t.Fatalf("DownloadAttachment(cage, van): code = %v, response present = %v; want %v", status.Code(err), response != nil, tc.want)
				}
				if response != nil && string(response.GetContent()) != "Basher's van" {
					t.Error("DownloadAttachment(cage, van) did not return the original attachment")
				}
				wantDirty := !tc.replace && tc.outcome != apiapproval.OutcomeAllowOnce
				if got := fake.Snapshot().State().Dirty; got != wantDirty {
					t.Errorf("DownloadAttachment(cage, van): dirty = %v, want %v", got, wantDirty)
				}
			})
		})
	}
}

func TestHostedReadSearchPromptRespectsDeniedChild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{{
			Effect: apitokens.EffectDeny, Operation: apitokens.OperationListEntries,
			Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root", "Bellagio", "Cage"}},
		}})
		state := fake.owner.Snapshot()
		model := state.Model.Clone()
		model.Entries = append(model.Entries, vault.Entry{
			ID: "cage-guard", Title: "Cage Guard", Path: []string{"keepass", "Bellagio", "Cage"},
		})
		if err := fake.owner.Commit(ctx, state.Version, vaultowner.Update{Model: vaultowner.FreezeModel(model)}); err != nil {
			t.Fatal(err)
		}
		var response *keepassgov1.ListEntriesResponse
		var err error
		go func() {
			response, err = server.ListEntries(ctx, &keepassgov1.ListEntriesRequest{Query: "Cage", Path: []string{"Bellagio"}})
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 || !slices.Equal(pending[0].Resource.Path, []string{"Root", "Bellagio"}) {
			t.Fatal("ListEntries(Cage search in Bellagio) did not prompt for Bellagio")
		}
		if _, _, err := server.ApprovalBroker().Resolve(pending[0].ID, apiapproval.OutcomeAllowPermanent); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		entries := response.GetEntries()
		if err != nil || len(entries) != 1 || entries[0].GetId() != "cage" {
			t.Errorf("ListEntries(Cage search in Bellagio): count = %d, code = %v; want just the cage", len(entries), status.Code(err))
		}
	})
}

func TestHostedReadRetirementDiscardsSensitiveHistory(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{{
		Effect: apitokens.EffectAllow, Operation: apitokens.OperationReadEntry,
		Resource: apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: "cage"},
	}})
	checks := 0
	fake.beforeCheck = func() error {
		checks++
		if checks == 4 {
			return fake.owner.Retire(ctx, fake.owner.Snapshot().Version)
		}
		return nil
	}
	response, err := server.ListEntryHistory(ctx, &keepassgov1.ListEntryHistoryRequest{Id: "cage"})
	if response != nil || status.Code(err) != codes.Aborted {
		t.Errorf("ListEntryHistory(cage) at retirement: response present = %v, code = %v; want no response and Aborted", response != nil, status.Code(err))
	}
}

func newHostedReadFixture(t *testing.T, policies []apitokens.PolicyRule) (*hostedLifecycleFake, *HostedServer, context.Context) {
	t.Helper()
	token := apitokens.Token{ID: "bellagio-token", Name: "Bellagio", SecretHash: hashSecretForTest(bellagioBearer), Policies: policies}
	tokenEntry := token.Entry(apitokens.EntryPath)
	bellagio := vault.Entry{
		ID: "cage", Title: "Bellagio Cage", Path: []string{"keepass", "Bellagio"},
		History:     []vault.Entry{{Title: "Rusty's old plan", Password: "Rusty's old plan", Path: []string{"keepass", "Bellagio"}}},
		Attachments: map[string][]byte{"van": []byte("Basher's van"), "cage": []byte("Danny's cage")},
	}
	mirage := vault.Entry{
		ID: "mirage", Title: "Mirage Cage", Path: []string{"keepass", "Mirage"},
		Attachments: map[string][]byte{"van": []byte("Linus's van")},
	}
	model := vault.Model{
		Entries:   []vault.Entry{tokenEntry, bellagio, mirage},
		Groups:    [][]string{{"keepass", "Bellagio"}, {"keepass", "Mirage"}},
		Templates: []vault.Entry{{Title: "Ocean's plan"}},
	}
	owner := attachHostedTestVault(t, model)
	mirage.ID = bellagio.ID
	fake := &hostedLifecycleFake{
		hostedTestAdapter: &hostedTestAdapter{owner: owner},
		replacement:       vaultowner.FreezeModel(vault.Model{Entries: []vault.Entry{tokenEntry, mirage}}),
	}
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+bellagioBearer))
	return fake, NewHostedServer(fake), ctx
}
