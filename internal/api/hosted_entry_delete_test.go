package api

import (
	"slices"
	"testing"
	"testing/synctest"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestHostedDeleteEntryRecyclesOnlyAuthorizedEntry(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{
		{Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateEntry, Resource: apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: "cage"}},
		{Effect: apitokens.EffectDeny, Operation: apitokens.OperationMutateEntry, Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root", "Mirage"}}},
	})
	before := fake.Snapshot().State().Version
	response, err := server.DeleteEntry(ctx, &keepassgov1.DeleteEntryRequest{Id: "mirage"})
	if response != nil || status.Code(err) != codes.PermissionDenied || fake.Snapshot().State().Version != before {
		t.Fatalf("DeleteEntry(mirage): response present = %v, code = %v; want PermissionDenied and unchanged revision", response != nil, status.Code(err))
	}
	response, err = server.DeleteEntry(ctx, &keepassgov1.DeleteEntryRequest{Id: "cage"})
	state := fake.Snapshot().State()
	if response == nil || err != nil || !state.Dirty || !state.Version.DirectlyFollows(before) {
		t.Fatalf("DeleteEntry(cage): response present = %v, code = %v; want one dirty successor", response != nil, status.Code(err))
	}
	model := state.Model.Clone()
	if _, err := findEntryByID(model, "cage"); err == nil || len(model.RecycleBin) != 1 {
		t.Fatal("DeleteEntry(cage) did not move the entry to the recycle bin")
	}
	entry := model.RecycleBin[0]
	if entry.ID != "cage" || !slices.Equal(entry.Path, []string{"keepass", "Bellagio"}) ||
		string(entry.Attachments["van"]) != "Basher's van" || len(entry.History) != 1 {
		t.Error("DeleteEntry(cage) did not preserve the entry path, attachment, and history")
	}
}

func TestHostedDeleteEntryPinsPermanentApproval(t *testing.T) {
	for _, replace := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			fake, server, ctx := newHostedReadFixture(t, nil)
			before := fake.Snapshot().State().Version
			var response *keepassgov1.DeleteEntryResponse
			var err error
			go func() {
				response, err = server.DeleteEntry(ctx, &keepassgov1.DeleteEntryRequest{Id: "cage"})
			}()
			synctest.Wait()
			pending := server.ApprovalBroker().Pending()
			if len(pending) != 1 || pending[0].Operation != apitokens.OperationMutateEntry || pending[0].Resource.EntryID != "cage" {
				t.Fatal("DeleteEntry(cage) did not prompt for the entry")
			}
			if replace {
				if err := fake.replace(ctx); err != nil {
					t.Fatal(err)
				}
				before = fake.Snapshot().State().Version
			}
			if _, _, err := server.ApprovalBroker().Resolve(pending[0].ID, apiapproval.OutcomeAllowPermanent); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			state := fake.Snapshot().State()
			if replace {
				if response != nil || status.Code(err) != codes.Aborted || state.Version != before || state.Dirty {
					t.Errorf("DeleteEntry(cage) after same-ID switch: response present = %v, code = %v; want Aborted and untouched replacement", response != nil, status.Code(err))
				}
				return
			}
			if response == nil || err != nil || !state.Dirty || state.Version.Epoch() != before.Epoch() ||
				state.Version.Revision() != before.Revision()+2 || len(state.Model.Clone().RecycleBin) != 1 {
				t.Errorf("DeleteEntry(cage) with permanent allow: response present = %v, code = %v; want approval and delete revisions", response != nil, status.Code(err))
			}
		})
	}
}

func TestHostedDeleteEntryRejectsRecycleCollision(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{{
		Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateEntry,
		Resource: apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: "cage"},
	}})
	state := fake.Snapshot().State()
	model := state.Model.Clone()
	model.RecycleBin = []vault.Entry{{ID: "cage", Title: "Mirage Cage"}}
	if err := fake.owner.Commit(ctx, state.Version, vaultowner.Update{Model: vaultowner.FreezeModel(model)}); err != nil {
		t.Fatal(err)
	}
	before := fake.Snapshot().State().Version
	response, err := server.DeleteEntry(ctx, &keepassgov1.DeleteEntryRequest{Id: "cage"})
	if response != nil || status.Code(err) != codes.FailedPrecondition || fake.Snapshot().State().Version != before {
		t.Errorf("DeleteEntry(cage) with recycled ID collision: response present = %v, code = %v; want FailedPrecondition and unchanged revision", response != nil, status.Code(err))
	}
}
