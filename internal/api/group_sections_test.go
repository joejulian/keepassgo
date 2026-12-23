package api

import (
	"reflect"
	"testing"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestAPIRejectsOrdinaryWritesUnderHiddenGroupAnchors(t *testing.T) {
	root := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}}
	initial := vault.Model{
		RootGroupName:  "Root",
		Groups:         [][]string{{"Root"}, {"Root", "Crew"}, {"Templates", "Staging"}, {"Recycle Bin", "Staging"}},
		TemplatesPath:  []string{"Root", "Crew", "Rehearsal Templates"},
		RecycleBinPath: []string{"Root", "Crew", "Discarded Plans"},
		Entries: []vault.Entry{testAPITokenEntry(t,
			apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateEntry, Resource: root},
			apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateGroup, Resource: root},
		)},
	}.WithGroupRecords()
	client, _, server, cleanup := newTestHarnessForModel(t, initial)
	t.Cleanup(cleanup)
	ctx := tokenContext(defaultTestTokenSecret)
	before, _ := server.snapshotModel()
	before = before.Clone()
	for _, anchor := range []string{"Rehearsal Templates", "Discarded Plans"} {
		path := []string{"Crew", anchor, "Staging"}
		if _, err := client.CreateGroup(ctx, &keepassgov1.CreateGroupRequest{ParentPath: path, Name: "Decoys"}); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("CreateGroup(%q, Decoys) = %v, want failed precondition", path, err)
		}
		if _, err := client.DeleteGroup(ctx, &keepassgov1.DeleteGroupRequest{Path: path}); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("DeleteGroup(%q) = %v, want failed precondition", path, err)
		}
		if _, err := client.RenameGroup(ctx, &keepassgov1.RenameGroupRequest{Path: path, NewName: "Decoys"}); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("RenameGroup(%q, Decoys) = %v, want failed precondition", path, err)
		}
		if _, err := client.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{
			Entry: &keepassgov1.Entry{Id: "linus-lookout", Path: path},
		}); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("UpsertEntry(Linus, %q) = %v, want failed precondition", path, err)
		}
	}
	after, _ := server.snapshotModel()
	if !reflect.DeepEqual(after, before) {
		t.Error("rejected API writes changed the model")
	}
}
