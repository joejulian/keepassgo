package vault

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
)

func TestIndependentGroupMergeKeepsPeerIDsAcrossNestedMerge(t *testing.T) {
	local, peer := independentGroupModels()
	key := logicalGroupKey([]string{"Crew", "Loading Dock"})
	peerRecord := peer.groupRecords[key]
	peerRecord.location = time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	peer.groupRecords[key] = peerRecord
	deleted := gokeepasslib.NewUUID()
	local.deletedObjects = map[gokeepasslib.UUID]time.Time{deleted: peerRecord.location}
	latestDeletion := peerRecord.location.Add(time.Hour)
	peer.deletedObjects = map[gokeepasslib.UUID]time.Time{deleted: latestDeletion}
	entry := local.Entries[0]
	oldID := local.groupRecords[key].uuid
	entry.kdbxMetadata = &entryKDBXMetadata{previousParentGroup: &oldID}
	entry.History = []Entry{entry}
	local.Entries[0] = entry
	if err := local.CreateGroup(local.Entries[0].Path, "Lookouts"); err != nil {
		t.Fatal(err)
	}

	tree, err := ReconcileGroupTrees(Model{}, local, peer, false)
	if err != nil {
		t.Fatalf("ReconcileGroupTrees(independent nested groups) = %v, want success", err)
	}
	for _, merged := range []Model{tree.Local, tree.Peer} {
		if got, want := merged.groupRecords[key].uuid, peer.groupRecords[key].uuid; got != want {
			t.Errorf("merged Loading Dock UUID = %x, want peer UUID %x", got, want)
		}
		if !merged.groupRecords[key].location.Equal(peerRecord.location) {
			t.Error("matched folder did not retain the peer UUID's location stamp")
		}
		if !slices.Contains(merged.ChildGroups([]string{keepassRoot, "Crew", "Loading Dock"}), "Lookouts") {
			t.Error("merged Loading Dock has no Lookouts child")
		}
		if got := merged.deletedObjects[deleted]; !got.Equal(latestDeletion) {
			t.Errorf("merged deletion time for %x = %v, want %v", deleted, got, latestDeletion)
		}
	}
	mergedEntry := tree.Local.Entries[0]
	for _, snapshot := range []Entry{mergedEntry, mergedEntry.History[0]} {
		if got, want := snapshot.kdbxMetadata.previousParentGroup, peer.groupRecords[key].uuid; got == nil || *got != want {
			t.Error("merged entry or history retains a previous-parent reference to the superseded UUID")
		}
	}
	if local.groupRecords[key].uuid != oldID || *local.Entries[0].kdbxMetadata.previousParentGroup != oldID {
		t.Error("ReconcileGroupTrees modified the local input")
	}
	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, tree.Local, "Bellagio rehearsal"); err != nil {
		t.Fatal(err)
	}
	reopened, err := LoadKDBX(&encoded, "Bellagio rehearsal")
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.deletedObjects[deleted]; !got.Equal(latestDeletion) {
		t.Errorf("reopened deletion time for %x = %v, want %v", deleted, got, latestDeletion)
	}
	for _, pair := range [][2]Model{{tree.Local, tree.Peer}, {reopened, peer}} {
		again, err := ReconcileGroupTrees(Model{}, pair[0], pair[1], false)
		if err != nil {
			t.Fatalf("ReconcileGroupTrees(repeated merge) = %v, want success", err)
		}
		if got, want := again.Local.groupRecords[key].uuid, peer.groupRecords[key].uuid; got != want {
			t.Errorf("repeated merge changed the Loading Dock UUID: got %x, want %x", got, want)
		}
	}
}

func TestIndependentGroupMergeRejectsDivergentMetadata(t *testing.T) {
	local, peer := independentGroupModels()
	key := logicalGroupKey([]string{"Crew", "Loading Dock"})
	record := peer.groupRecords[key]
	record.metadata = &groupKDBXMetadata{notes: "Meet Linus at the loading dock"}
	peer.groupRecords[key] = record
	if _, err := ReconcileGroupTrees(Model{}, local, peer, false); !errors.Is(err, ErrGroupIdentityConflict) {
		t.Fatalf("ReconcileGroupTrees(divergent group metadata) = %v, want identity conflict", err)
	}
}

func TestIndependentGroupMergeAllowsUnrelatedBaselineDeletion(t *testing.T) {
	base, peer := independentGroupModels()
	root := []string{keepassRoot}
	if err := base.CreateGroup(root, "Temporary"); err != nil {
		t.Fatalf("CreateGroup(%q, Temporary) = %v, want success", root, err)
	}
	local := base.Clone()
	if err := local.DeleteGroup([]string{keepassRoot, "Temporary"}); err != nil {
		t.Fatalf("DeleteGroup(keepass/Temporary) = %v, want success", err)
	}

	tree, err := ReconcileGroupTrees(base, local, peer, false)
	if err != nil {
		t.Fatalf("ReconcileGroupTrees(unrelated Temporary deletion, independent Crew) = %v, want success", err)
	}
	for _, model := range []Model{tree.Local, tree.Peer} {
		for _, path := range [][]string{{"Crew"}, {"Crew", "Loading Dock"}} {
			key := logicalGroupKey(path)
			if got, want := model.groupRecords[key].uuid, peer.groupRecords[key].uuid; got != want {
				t.Errorf("ReconcileGroupTrees(%q) UUID = %x, want peer UUID %x", path, got, want)
			}
		}
		key := logicalGroupKey([]string{"Temporary"})
		if _, found := model.groupRecords[key]; found {
			t.Error("ReconcileGroupTrees(unrelated Temporary deletion) kept Temporary, want no group")
		}
		if !model.hasDeletion(base.groupRecords[key].uuid) {
			t.Error("ReconcileGroupTrees(unrelated Temporary deletion) lost the Temporary tombstone, want retained")
		}
	}
}

func TestIndependentGroupMergeRejectsMovedGroupAtMatchingDestination(t *testing.T) {
	base := Model{Groups: [][]string{{keepassRoot, "Temporary"}}}.WithGroupRecords()
	local := base.Clone()
	if err := local.RenameGroup([]string{keepassRoot, "Temporary"}, "Crew"); err != nil {
		t.Fatalf("RenameGroup(keepass/Temporary, Crew) = %v, want success", err)
	}
	_, peer := independentGroupModels()
	if _, err := ReconcileGroupTrees(base, local, peer, false); !errors.Is(err, ErrGroupIdentityConflict) {
		t.Errorf("ReconcileGroupTrees(Temporary renamed to independent Crew) = %v, want identity conflict", err)
	}
}

func TestIndependentGroupMergeRejectsKnownReplacement(t *testing.T) {
	local, peer := independentGroupModels()
	base := local.Clone()
	key := logicalGroupKey([]string{"Crew", "Loading Dock"})
	replacement := peer.groupRecords[key]
	local.groupRecords[key] = replacement
	peer.groupRecords[key] = base.groupRecords[key]
	if _, err := ReconcileGroupTrees(base, local, peer, false); !errors.Is(err, ErrGroupIdentityConflict) {
		t.Fatalf("ReconcileGroupTrees(known replaced group across roots) = %v, want identity conflict", err)
	}

	local.deletedObjects = map[gokeepasslib.UUID]time.Time{peer.groupRecords[key].uuid: time.Now()}
	if _, err := ReconcileGroupTrees(Model{}, local, peer, false); !errors.Is(err, ErrGroupIdentityConflict) {
		t.Fatalf("ReconcileGroupTrees(deletion marker across roots) = %v, want identity conflict", err)
	}
	local.deletedObjects = nil

	peer.groupRecords[""] = local.groupRecords[""]
	if _, err := ReconcileGroupTrees(Model{}, local, peer, false); !errors.Is(err, ErrGroupIdentityConflict) {
		t.Fatalf("ReconcileGroupTrees(replaced group within shared root) = %v, want identity conflict", err)
	}
}

func independentGroupModels() (Model, Model) {
	newModel := func(title string) Model {
		return Model{Entries: []Entry{{ID: title, Title: title, Path: []string{keepassRoot, "Crew", "Loading Dock"}}}}.WithGroupRecords()
	}
	return newModel("Danny"), newModel("Linus")
}
