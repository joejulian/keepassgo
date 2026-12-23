package api

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"git.julianfamily.org/keepassgo/internal/apiapproval"
	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestHostedEntryMutationRoundTrip(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{hostedEntryGroupRule(apitokens.EffectAllow, "Root")})
	base := fake.Snapshot().State().Version
	input := &keepassgov1.Entry{
		Id: "lookout", Title: "Linus at the lookout", Path: []string{"Bellagio", "Lookouts"},
		Tags: []string{"Ocean's crew"}, Fields: map[string]string{"Role": "Lookout"},
	}
	created, err := server.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{Entry: input})
	if err != nil || created.GetEntry().GetId() != "lookout" || !slices.Equal(created.GetEntry().GetPath(), []string{"Bellagio", "Lookouts"}) {
		t.Fatalf("UpsertEntry(lookout): code = %v, path = %v; want OK at Bellagio/Lookouts", status.Code(err), created.GetEntry().GetPath())
	}
	input.Path[0], input.Tags[0], input.Fields["Role"] = "Mirage", "Mirage crew", "Decoy"
	created.GetEntry().Path[0], created.GetEntry().Tags[0], created.GetEntry().Fields["Role"] = "Mirage", "Mirage crew", "Decoy"
	model := fake.Snapshot().State().Model.Clone()
	stored, err := model.EntryByID("lookout")
	if err != nil || !slices.Equal(stored.Path, []string{"keepass", "Bellagio", "Lookouts"}) ||
		!slices.Equal(stored.Tags, []string{"Ocean's crew"}) || stored.Fields["Role"] != "Lookout" {
		t.Fatal("UpsertEntry(lookout) did not publish a detached entry")
	}
	_, err = server.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{Entry: &keepassgov1.Entry{
		Id: "lookout", Title: "Linus at the Mirage", Path: []string{"Mirage"},
	}})
	if err != nil {
		t.Fatalf("UpsertEntry(lookout move): code = %v, want OK", status.Code(err))
	}
	restored, err := server.RestoreEntryHistory(ctx, &keepassgov1.RestoreEntryHistoryRequest{Id: "lookout"})
	if err != nil || restored.GetEntry().GetTitle() != "Linus at the lookout" ||
		!slices.Equal(restored.GetEntry().GetPath(), []string{"Mirage"}) {
		t.Fatalf("RestoreEntryHistory(lookout, 0): code = %v, path = %v; want original entry fields at Mirage", status.Code(err), restored.GetEntry().GetPath())
	}
	if _, err := server.DeleteEntry(ctx, &keepassgov1.DeleteEntryRequest{Id: "lookout"}); err != nil {
		t.Fatalf("DeleteEntry(lookout): code = %v, want OK", status.Code(err))
	}
	recovered, err := server.RestoreEntry(ctx, &keepassgov1.RestoreEntryRequest{Id: "lookout"})
	if err != nil || recovered.GetEntry().GetTitle() != "Linus at the lookout" || recovered.GetEntry().GetFields()["Role"] != "Lookout" {
		t.Fatalf("RestoreEntry(lookout): code = %v, want OK with the original lookout fields", status.Code(err))
	}
	state := fake.Snapshot().State()
	model = state.Model.Clone()
	stored, err = model.EntryByID("lookout")
	if err != nil || len(stored.History) != 2 || stored.History[0].Title != "Linus at the Mirage" ||
		len(model.RecycleBin) != 0 || !state.Dirty || state.Version.Epoch() != base.Epoch() || state.Version.Revision() != base.Revision()+5 {
		t.Error("Entry round trip did not retain the history chain and publish five dirty revisions")
	}
}

func TestHostedUpsertEntryMoveChecksDestinationBeforePrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{hostedEntryGroupRule(apitokens.EffectDeny, "Root", "Mirage")})
		base := fake.Snapshot().State().Version
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var err error
		go func() {
			_, err = server.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{Entry: &keepassgov1.Entry{
				Id: "cage", Title: "Mirage Cage", Path: []string{"Mirage"},
			}})
		}()
		synctest.Wait()
		if pending := server.ApprovalBroker().Pending(); len(pending) != 0 {
			cancel()
			t.Fatalf("UpsertEntry(cage move): pending approvals = %d, want 0", len(pending))
		}
		if status.Code(err) != codes.PermissionDenied || fake.Snapshot().State().Version != base {
			t.Errorf("UpsertEntry(cage move): code = %v, want PermissionDenied and unchanged version", status.Code(err))
		}
	})
}

func TestHostedUpsertEntryMovePinsBothApprovals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedReadFixture(t, nil)
		base := fake.Snapshot().State().Version
		input := &keepassgov1.Entry{
			Id: "cage", Title: "Mirage Cage", Path: []string{"Mirage"},
			Tags: []string{"Ocean's crew"}, Fields: map[string]string{"Role": "Lookout"},
		}
		var response *keepassgov1.UpsertEntryResponse
		var err error
		go func() {
			response, err = server.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{Entry: input})
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 || pending[0].Resource.EntryID != "cage" ||
			pending[0].Details.Action != apiapproval.ActionUpdateEntry ||
			!slices.Contains(pending[0].Details.ChangedFields, "Location") {
			t.Fatal("UpsertEntry(cage move) did not prompt for the source entry and changed fields")
		}
		input.Path[0], input.Tags[0], input.Fields["Role"] = "Bellagio", "Mirage crew", "Decoy"
		resolveHostedBrowserApproval(t, server, pending[0].ID, apiapproval.OutcomeAllowPermanent)
		synctest.Wait()
		pending = server.ApprovalBroker().Pending()
		if len(pending) != 1 || pending[0].Resource.Kind != apitokens.ResourceGroup ||
			!slices.Equal(pending[0].Resource.Path, []string{"Root", "Mirage"}) {
			t.Fatal("UpsertEntry(cage move) did not separately prompt for the original destination")
		}
		resolveHostedBrowserApproval(t, server, pending[0].ID, apiapproval.OutcomeAllowOnce)
		synctest.Wait()
		state := fake.Snapshot().State()
		entry := response.GetEntry()
		if err != nil || !slices.Equal(entry.GetPath(), []string{"Mirage"}) || entry.GetFields()["Role"] != "Lookout" ||
			!slices.Equal(entry.GetTags(), []string{"Ocean's crew"}) || state.Version.Epoch() != base.Epoch() ||
			state.Version.Revision() != base.Revision()+2 || !state.Dirty {
			t.Errorf("UpsertEntry(cage move) after both approvals: code = %v, want OK with the original input and two revisions", status.Code(err))
		}
	})
}

func TestHostedRestoreEntryHistoryRejectsHistoryEditDuringApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedReadFixture(t, nil)
		var response *keepassgov1.RestoreEntryHistoryResponse
		var err error
		go func() {
			response, err = server.RestoreEntryHistory(ctx, &keepassgov1.RestoreEntryHistoryRequest{Id: "cage"})
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 || pending[0].Resource.EntryID != "cage" {
			t.Fatal("RestoreEntryHistory(cage, 0) did not prompt for the cage")
		}
		state := fake.Snapshot().State()
		model := state.Model.Clone()
		model.Entries[1].History[0].Title = "Tess's decoy"
		commitHostedEntryFixture(t, ctx, fake, model)
		replacement := fake.Snapshot().State().Version
		resolveHostedBrowserApproval(t, server, pending[0].ID, apiapproval.OutcomeAllowPermanent)
		synctest.Wait()
		if response != nil || status.Code(err) != codes.Aborted || fake.Snapshot().State().Version != replacement {
			t.Errorf("RestoreEntryHistory(cage, 0) after a history edit: code = %v, want Aborted without a policy or entry write", status.Code(err))
		}
	})
}

func TestHostedRestoreEntryRejectsExpiredApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake, server, ctx := newHostedReadFixture(t, nil)
		model := fake.Snapshot().State().Model.Clone()
		if err := model.DeleteEntry("cage"); err != nil {
			t.Fatal(err)
		}
		model.Entries[0].Fields[apitokens.FieldExpiresAt] = time.Now().Add(time.Second).Format(time.RFC3339)
		commitHostedEntryFixture(t, ctx, fake, model)
		base := fake.Snapshot().State().Version
		var response *keepassgov1.RestoreEntryResponse
		var err error
		go func() {
			response, err = server.RestoreEntry(ctx, &keepassgov1.RestoreEntryRequest{Id: "cage"})
		}()
		synctest.Wait()
		pending := server.ApprovalBroker().Pending()
		if len(pending) != 1 {
			t.Fatal("RestoreEntry(cage) did not prompt")
		}
		time.Sleep(2 * time.Second)
		resolveHostedBrowserApproval(t, server, pending[0].ID, apiapproval.OutcomeAllowPermanent)
		synctest.Wait()
		if response != nil || status.Code(err) != codes.Unauthenticated || fake.Snapshot().State().Version != base {
			t.Errorf("RestoreEntry(cage) after token expiry: code = %v, want Unauthenticated and no policy or entry write", status.Code(err))
		}
	})
}

func TestHostedRestoreEntryChecksDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		want codes.Code
	}{
		{name: "same ID in another epoch", want: codes.Aborted},
		{name: "canceled", want: codes.Canceled},
		{name: "expired", want: codes.Unauthenticated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{hostedEntryGroupRule(apitokens.EffectAllow, "Root")})
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				model := fake.Snapshot().State().Model.Clone()
				if err := model.DeleteEntry("cage"); err != nil {
					t.Fatal(err)
				}
				model.Entries[0].Fields[apitokens.FieldExpiresAt] = time.Now().Add(time.Second).Format(time.RFC3339)
				commitHostedEntryFixture(t, ctx, fake, model)
				base := fake.Snapshot().State().Version
				fake.beforeDispatch = func() error {
					switch tc.want {
					case codes.Aborted:
						if err := fake.owner.Attach(ctx, base, vaultowner.Update{Model: vaultowner.FreezeModel(model)}); err != nil {
							return err
						}
						base = fake.Snapshot().State().Version
					case codes.Canceled:
						cancel()
					case codes.Unauthenticated:
						time.Sleep(2 * time.Second)
					}
					return nil
				}
				response, err := server.RestoreEntry(ctx, &keepassgov1.RestoreEntryRequest{Id: "cage"})
				state := fake.Snapshot().State()
				if response != nil || status.Code(err) != tc.want || state.Version != base || state.Dirty {
					t.Errorf("RestoreEntry(cage) at dispatch: code = %v, want %v and unchanged publication", status.Code(err), tc.want)
				}
			})
		})
	}
}

func TestHostedEntryMutationsRejectWrongTargets(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{hostedEntryGroupRule(apitokens.EffectAllow, "Root")})
	model := fake.Snapshot().State().Model.Clone()
	model.RecycleBin = []vault.Entry{{ID: "mirage", Title: "Mirage decoy"}, {ID: "decoy", Title: "Tess's decoy"}}
	model.TemplatesPath = []string{"keepass", "Bellagio", "Rehearsals"}
	commitHostedEntryFixture(t, ctx, fake, model)
	base := fake.Snapshot().State().Version
	for _, tc := range []struct {
		name string
		id   string
		path []string
		want codes.Code
	}{
		{name: "token entry", id: "bellagio-token", want: codes.NotFound},
		{name: "recycled ID", id: "decoy", want: codes.FailedPrecondition},
		{name: "template anchor", id: "rehearsal", path: []string{"Bellagio", "Rehearsals"}, want: codes.FailedPrecondition},
		{name: "token group", id: "rehearsal", path: []string{"API Tokens"}, want: codes.FailedPrecondition},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := server.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{
				Entry: &keepassgov1.Entry{Id: tc.id, Path: tc.path},
			})
			if response != nil || status.Code(err) != tc.want || fake.Snapshot().State().Version != base {
				t.Errorf("UpsertEntry(%s): code = %v, want %v and unchanged version", tc.id, status.Code(err), tc.want)
			}
		})
	}
	if response, err := server.RestoreEntry(ctx, &keepassgov1.RestoreEntryRequest{Id: "mirage"}); response != nil || status.Code(err) != codes.FailedPrecondition {
		t.Errorf("RestoreEntry(mirage with active collision): code = %v, want FailedPrecondition", status.Code(err))
	}
	if response, err := server.RestoreEntryHistory(ctx, &keepassgov1.RestoreEntryHistoryRequest{Id: "cage", HistoryIndex: ^uint32(0)}); response != nil || status.Code(err) != codes.NotFound {
		t.Errorf("RestoreEntryHistory(cage, max index): code = %v, want NotFound", status.Code(err))
	}
	if got := fake.Snapshot().State().Version; got != base {
		t.Error("Rejected entry targets changed the publication")
	}
}

func TestHostedEntryPolicyUsesPhysicalCustomRoot(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{
		hostedEntryGroupRule(apitokens.EffectAllow, "Root"),
		hostedEntryGroupRule(apitokens.EffectDeny, "Root", "Mirage"),
	})
	model := fake.Snapshot().State().Model.Clone()
	model.RootGroupName = "Ocean's vault"
	for i := range model.Groups {
		model.Groups[i][0] = model.RootGroupName
	}
	for i := range model.Entries {
		model.Entries[i].Path[0] = model.RootGroupName
	}
	commitHostedEntryFixture(t, ctx, fake, model)
	base := fake.Snapshot().State().Version
	response, err := server.DeleteEntry(ctx, &keepassgov1.DeleteEntryRequest{Id: "mirage"})
	if response != nil || status.Code(err) != codes.PermissionDenied || fake.Snapshot().State().Version != base {
		t.Errorf("DeleteEntry(mirage) under a custom root: code = %v, want PermissionDenied and unchanged version", status.Code(err))
	}
}

func TestHostedEntryMutationDoesNotProjectReplacement(t *testing.T) {
	fake, server, ctx := newHostedReadFixture(t, []apitokens.PolicyRule{hostedEntryGroupRule(apitokens.EffectAllow, "Root")})
	fake.afterMutation = func() error { return fake.replace(ctx) }
	response, err := server.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{Entry: &keepassgov1.Entry{
		Id: "cage", Title: "Linus at the vault", Path: []string{"Bellagio"},
	}})
	if response != nil || status.Code(err) != codes.Aborted || fake.Snapshot().State().Dirty {
		t.Errorf("UpsertEntry(cage) after replacement at reply: code = %v, want Aborted without an entry response", status.Code(err))
	}
}

func hostedEntryGroupRule(effect apitokens.Effect, path ...string) apitokens.PolicyRule {
	return apitokens.PolicyRule{
		Effect: effect, Operation: apitokens.OperationMutateEntry,
		Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: path},
	}
}

func commitHostedEntryFixture(t *testing.T, ctx context.Context, fake *hostedLifecycleFake, model vault.Model) {
	t.Helper()
	base := fake.Snapshot().State().Version
	if err := fake.owner.Commit(ctx, base, vaultowner.Update{Model: vaultowner.FreezeModel(model)}); err != nil {
		t.Fatalf("Publish heist fixture: %v", err)
	}
}
