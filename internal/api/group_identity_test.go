package api

import (
	"bytes"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"github.com/tobischo/gokeepasslib/v3"
	"google.golang.org/grpc/metadata"
)

func TestAPIMutationsRetainNormalizedImplicitGroupIdentity(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	rootPolicy := apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}}
	initial := vault.Model{
		Groups: [][]string{{"Root"}},
		Entries: []vault.Entry{testAPITokenEntry(t,
			apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateEntry, Resource: rootPolicy},
			apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: apitokens.OperationMutateGroup, Resource: rootPolicy},
		)},
	}
	var manager session.Manager
	if err := manager.Create(initial, key); err != nil {
		t.Fatal(err)
	}
	initial, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	s := NewServerWithLifecycle(initial, nil, nil, &manager)
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+defaultTestTokenSecret))
	if err := manager.SaveAs(filepath.Join(t.TempDir(), "bellagio.kdbx")); err != nil {
		t.Fatal(err)
	}
	crewPath := []string{"Lookouts"}
	resp, err := s.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{
		Entry: &keepassgov1.Entry{Id: "linus-lookout", Title: "Linus at the loading dock", Path: crewPath},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Save(); err != nil {
		t.Fatal(err)
	}
	want := savedAPITestGroupID(t, &manager, key, "Lookouts")
	_, err = s.UpsertEntry(ctx, &keepassgov1.UpsertEntryRequest{
		Entry: &keepassgov1.Entry{Id: resp.GetEntry().GetId(), Title: "Linus at the vault", Path: crewPath},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Save(); err != nil {
		t.Fatal(err)
	}
	if got := savedAPITestGroupID(t, &manager, key, "Lookouts"); got != want {
		t.Errorf("second UpsertEntry() group UUID = %x, want %x", got, want)
	}

	// Use an explicit empty group for deletion and recreation.
	decoys := &keepassgov1.CreateGroupRequest{Name: "Decoys"}
	if _, err := s.CreateGroup(ctx, decoys); err != nil {
		t.Fatal(err)
	}
	if err := manager.Save(); err != nil {
		t.Fatal(err)
	}
	old := savedAPITestGroupID(t, &manager, key, "Decoys")
	if _, err := s.DeleteGroup(ctx, &keepassgov1.DeleteGroupRequest{Path: []string{"Decoys"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateGroup(ctx, decoys); err != nil {
		t.Fatal(err)
	}
	if err := manager.Save(); err != nil {
		t.Fatal(err)
	}
	if recreated := savedAPITestGroupID(t, &manager, key, "Decoys"); recreated == old {
		t.Errorf("DeleteGroup()/CreateGroup() reused deleted UUID %x", old)
	}
}

func savedAPITestGroupID(t *testing.T, manager *session.Manager, key vault.MasterKey, name string) gokeepasslib.UUID {
	t.Helper()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	if err := gokeepasslib.NewDecoder(bytes.NewReader(manager.EncodedBytes())).Decode(db); err != nil {
		t.Fatal(err)
	}
	for _, group := range db.Content.Root.Groups[0].Groups {
		if group.Name == name {
			return group.UUID
		}
	}
	t.Fatalf("saved group %q not found", name)
	return gokeepasslib.UUID{}
}
