package vault

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
)

func TestGroupConflictKeepBothSurvivesReopenAndStaleReplay(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	beforeLocal, beforePeer := local.Clone(), peer.Clone()
	preview := PreviewGroupConflict(local, peer, display)
	if !slices.Equal(preview.Path, display.ResolvedPath) || preview.KeepBothName != "Crew (local)" || preview.CanMerge {
		t.Fatalf("PreviewGroupConflict(Bellagio crew) = %+v, want keep-both at Crew (local)", preview)
	}
	preview.Path[0] = "Decoy"
	if display.ResolvedPath[0] != "Bellagio" {
		t.Fatal("mutating the preview changed the collision display, want independent path storage")
	}
	// Display ordering is not an authorization to rename the group on that side.
	display.Groups[0], display.Groups[1] = display.Groups[1], display.Groups[0]
	staged, err := ResolveGroupConflict(local, peer, display, GroupConflictKeepBoth)
	if err != nil {
		t.Fatalf("ResolveGroupConflict(Bellagio keep-both) = %v, want success", err)
	}
	if !reflect.DeepEqual(local, beforeLocal) || !reflect.DeepEqual(peer, beforePeer) {
		t.Fatal("ResolveGroupConflict modified an input, want both inputs unchanged")
	}
	oldPath := display.ResolvedPath
	newPath := []string{"Bellagio", preview.KeepBothName}
	oldKey, newKey := logicalGroupKey(oldPath), logicalGroupKey(newPath)
	original, renamed := local.groupRecords[oldKey], staged.groupRecords[newKey]
	if renamed.uuid != original.uuid || !sameGroupMetadata(renamed.metadata, original.metadata) ||
		!renamed.location.After(original.location) || len(staged.deletedObjects) != 0 {
		t.Error("staged Bellagio group did not preserve UUID and metadata with a newer location and no tombstone")
	}
	wantEntryPath := []string{keepassRoot, "Bellagio", preview.KeepBothName, "Lookouts"}
	if got := staged.Entries[0]; got.ID != local.Entries[0].ID ||
		!got.LocationChangedAt.Equal(local.Entries[0].LocationChangedAt) || !slices.Equal(got.Path, wantEntryPath) {
		t.Errorf("staged Linus entry = %q at %q (%v), want unchanged ID and location clock at %q",
			got.ID, got.Path, got.LocationChangedAt, wantEntryPath)
	}

	tree, err := ReconcileGroupTrees(Model{}, staged, peer, false)
	if err != nil {
		t.Fatalf("ReconcileGroupTrees(staged Bellagio keep-both) = %v, want success", err)
	}
	combined := tree.Local
	combined.Entries = append(combined.Entries, tree.Peer.Entries...)
	var image bytes.Buffer
	const password = "Bellagio fake rehearsal key"
	if err := SaveKDBX(&image, combined, password); err != nil {
		t.Fatalf("SaveKDBX(combined Bellagio crews) = %v, want success", err)
	}
	reopened, err := LoadKDBX(&image, password)
	if err != nil {
		t.Fatalf("LoadKDBX(combined Bellagio crews) = %v, want success", err)
	}
	entries := reopened.EntriesInPath([]string{local.RootGroupName, "Bellagio", preview.KeepBothName, "Lookouts"})
	if len(entries) != 1 || len(entries[0].History) != 1 ||
		entries[0].History[0].Notes != "Linus's first rehearsal" ||
		string(entries[0].Attachments["Vault plan"]) != "Bellagio prop" {
		t.Error("reopened Bellagio crew lost the Linus entry, its history, or its attachment")
	}
	wantIDs := map[string]gokeepasslib.UUID{
		oldKey: peer.groupRecords[oldKey].uuid,
		newKey: original.uuid,
		logicalGroupKey(append(slices.Clone(newPath), "Lookouts")): local.groupRecords[oldKey+"\x00Lookouts"].uuid,
		logicalGroupKey(append(slices.Clone(newPath), "Decoys")):   local.groupRecords[oldKey+"\x00Decoys"].uuid,
	}
	for _, pair := range [][2]Model{{reopened, local}, {local, reopened}, {reopened, peer}, {peer, reopened}} {
		replayed, err := ReconcileGroupTrees(Model{}, pair[0], pair[1], false)
		if err != nil {
			t.Fatalf("ReconcileGroupTrees(reopened keep-both with a stale replica) = %v, want success", err)
		}
		for key, want := range wantIDs {
			if got := replayed.Local.groupRecords[key].uuid; got != want {
				t.Errorf("stale replay UUID at %q = %x, want %x", logicalGroupPath(key), got, want)
			}
		}
	}
}

func TestGroupConflictKeepBothNameChecksBothSides(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	parent := []string{keepassRoot, "Bellagio"}
	if err := local.CreateGroup(parent, "Crew (local)"); err != nil {
		t.Fatal(err)
	}
	if err := peer.CreateGroup(parent, "Crew (local 2)"); err != nil {
		t.Fatal(err)
	}
	const want = "Crew (local 3)"
	preview := PreviewGroupConflict(local, peer, display)
	if preview.KeepBothName != want {
		t.Fatalf("PreviewGroupConflict(occupied Bellagio names) = %q, want %q", preview.KeepBothName, want)
	}
	staged, err := ResolveGroupConflict(local, peer, display, GroupConflictKeepBoth)
	if err != nil {
		t.Fatalf("ResolveGroupConflict(occupied Bellagio names) = %v, want success", err)
	}
	if got, wantID := staged.groupRecords[logicalGroupKey([]string{"Bellagio", want})].uuid,
		local.groupRecords[logicalGroupKey(display.ResolvedPath)].uuid; got != wantID {
		t.Errorf("resolved group UUID at %q = %x, want %x", want, got, wantID)
	}
}

func TestGroupConflictKeepBothRefusesUnsafeBranches(t *testing.T) {
	tests := []struct {
		name   string
		change func(*testing.T, *Model, *Model, GroupPathCollisionDisplay)
	}{
		{"different lineage", func(_ *testing.T, _ *Model, peer *Model, _ GroupPathCollisionDisplay) {
			peer.groupRecords[""] = groupRecord{uuid: gokeepasslib.NewUUID()}
		}},
		{"same-path ancestor with different UUID", func(_ *testing.T, _ *Model, peer *Model, _ GroupPathCollisionDisplay) {
			peer.groupRecords[logicalGroupKey([]string{"Bellagio"})] = groupRecord{uuid: gokeepasslib.NewUUID()}
		}},
		{"ancestor movement clock changed", func(_ *testing.T, _ *Model, peer *Model, _ GroupPathCollisionDisplay) {
			key := logicalGroupKey([]string{"Bellagio"})
			group := peer.groupRecords[key]
			group.location = group.location.Add(time.Second)
			peer.groupRecords[key] = group
		}},
		{"stale display", func(t *testing.T, _ *Model, peer *Model, _ GroupPathCollisionDisplay) {
			if err := peer.RenameGroup([]string{keepassRoot, "Bellagio", "Crew"}, "Exit Team"); err != nil {
				t.Fatal(err)
			}
		}},
		{"previous parent", func(_ *testing.T, local *Model, _ *Model, display GroupPathCollisionDisplay) {
			key := logicalGroupKey(display.ResolvedPath)
			group := local.groupRecords[key]
			parent := gokeepasslib.NewUUID()
			group.metadata = &groupKDBXMetadata{previousParentGroup: &parent}
			local.groupRecords[key] = group
		}},
		{"deleted descendant", func(_ *testing.T, local *Model, peer *Model, display GroupPathCollisionDisplay) {
			group := local.groupRecords[logicalGroupKey(display.ResolvedPath)+"\x00Lookouts"]
			peer.deletedObjects = map[gokeepasslib.UUID]time.Time{group.uuid: group.location.Add(time.Second)}
		}},
		{"duplicate group identity", func(_ *testing.T, local *Model, _ *Model, display GroupPathCollisionDisplay) {
			key := logicalGroupKey(display.ResolvedPath)
			local.groupRecords[key+"\x00Lookouts"] = local.groupRecords[key]
		}},
		{"cross-vault entry identity", func(_ *testing.T, local *Model, peer *Model, display GroupPathCollisionDisplay) {
			peer.Entries[0].ID = marshalUUID(local.groupRecords[logicalGroupKey(display.ResolvedPath)].uuid)
		}},
		{"special descendant", func(_ *testing.T, local *Model, _ *Model, _ GroupPathCollisionDisplay) {
			local.TemplatesPath = []string{keepassRoot, "Bellagio", "Crew", "Decoys"}
		}},
		{"another unresolved group collision", func(t *testing.T, local *Model, peer *Model, _ GroupPathCollisionDisplay) {
			for _, m := range []*Model{local, peer} {
				if err := m.CreateGroup([]string{keepassRoot, "Bellagio"}, "Getaway Cars"); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local, peer, display := groupConflictFixture(t)
			tt.change(t, &local, &peer, display)
			if preview := PreviewGroupConflict(local, peer, display); preview.KeepBothName != "" || preview.CanMerge {
				t.Errorf("PreviewGroupConflict(%s) = %+v, want no options", tt.name, preview)
			}
			got, err := ResolveGroupConflict(local, peer, display, GroupConflictKeepBoth)
			if !errors.Is(err, ErrGroupIdentityConflict) || got.groupRecords != nil {
				t.Fatalf("ResolveGroupConflict(%s) = (%v, %v), want an empty model and identity conflict",
					tt.name, got.groupRecords != nil, err)
			}
			if strings.Contains(err.Error(), "Bellagio") || strings.Contains(err.Error(), "Crew") {
				t.Errorf("ResolveGroupConflict(%s) error = %q, want redacted error", tt.name, err)
			}
		})
	}
}

func TestGroupConflictKeepBothRejectsMovedIdentity(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	root := []string{keepassRoot, "Bellagio"}
	if err := peer.CreateGroup(root, "Safehouse"); err != nil {
		t.Fatal(err)
	}
	group := local.groupRecords[logicalGroupKey(display.ResolvedPath)]
	group.location = group.location.Add(-time.Second)
	peer.groupRecords[logicalGroupKey([]string{"Bellagio", "Safehouse"})] = group
	var moved GroupPathCollisionDisplay
	_, err := ReconcileGroupTreesWithDisplay(Model{}, local, peer, false, &moved)
	var collision *GroupPathCollisionError
	if !errors.As(err, &collision) {
		t.Fatalf("ReconcileGroupTreesWithDisplay(moved Bellagio crew) = %v, want path collision", err)
	}
	for _, claim := range []GroupPathCollisionDisplay{moved, display} {
		if _, err := ResolveGroupConflict(local, peer, claim, GroupConflictKeepBoth); !errors.Is(err, ErrGroupIdentityConflict) {
			t.Errorf("ResolveGroupConflict(moved identity, display %+v) = %v, want identity conflict", claim, err)
		}
	}
}

func TestGroupConflictKeepBothRejectsDeletionOutsideCollidingBranches(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	path := []string{keepassRoot, "Vending Room"}
	if err := peer.CreateGroup(path[:1], path[1]); err != nil {
		t.Fatalf("CreateGroup(Vending Room) = %v, want success", err)
	}
	id := peer.groupRecords[logicalGroupKey(path[1:])].uuid
	if isZeroUUID(id) {
		t.Fatal("Vending Room has no UUID")
	}
	local.deletedObjects = rememberDeletion(local.deletedObjects, id, time.Now())
	if got := PreviewGroupConflict(local, peer, display); got.KeepBothName != "" {
		t.Errorf("PreviewGroupConflict(unrelated deleted folder) = %+v, want no keep-both option", got)
	}
}

func TestGroupConflictKeepBothRejectsEntryTombstonesAcrossSnapshots(t *testing.T) {
	for collection, name := range [...]string{"ordinary", "templates", "recycle bin"} {
		for _, onPeer := range []bool{false, true} {
			side := "local live entry"
			if onPeer {
				side = "peer live entry"
			}
			t.Run(name+"/"+side, func(t *testing.T) {
				local, peer, display := groupConflictFixture(t)
				live, deleted := &local, &peer
				if onPeer {
					live, deleted = deleted, live
				}
				const id = "Reuben's off-site rehearsal"
				addGroupConflictEntry(live, groupCollection(collection), id)
				deleted.deletedObjects = map[gokeepasslib.UUID]time.Time{uuidForEntryID(id): time.Now()}
				checkKeepBothRefused(t, local, peer, display, name+" "+side+" versus tombstone")
			})
		}
	}
}

func TestGroupConflictKeepBothValidatesEntryUUIDsAcrossCollections(t *testing.T) {
	tests := []struct {
		name              string
		left, right       groupCollection
		sameSnapshot      bool
		differentIDString bool
		wantConflict      bool
	}{
		{name: "two live entries on one side", sameSnapshot: true, wantConflict: true},
		{name: "two collections on one side", right: groupCollectionRecycleBin, sameSnapshot: true, wantConflict: true},
		{name: "ordinary versus template", right: groupCollectionTemplates, wantConflict: true},
		{name: "template versus recycled", left: groupCollectionTemplates, right: groupCollectionRecycleBin, wantConflict: true},
		{name: "ordinary versus recycled", right: groupCollectionRecycleBin, wantConflict: true},
		{name: "same serialized UUID with distinct entry IDs", differentIDString: true, wantConflict: true},
		{name: "same entry in the same collection"},
		{name: "same template across snapshots", left: groupCollectionTemplates, right: groupCollectionTemplates},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local, peer, display := groupConflictFixture(t)
			right := &peer
			if tt.sameSnapshot {
				right = &local
			}
			id := marshalUUID(uuidForEntryID("Basher's rehearsal notes"))
			addGroupConflictEntry(&local, tt.left, id)
			if tt.differentIDString {
				id += "\n" // Base64 accepts a newline; entry merge compares ID strings.
			}
			addGroupConflictEntry(right, tt.right, id)
			if tt.wantConflict {
				checkKeepBothRefused(t, local, peer, display, tt.name)
				return
			}
			if preview := PreviewGroupConflict(local, peer, display); preview.KeepBothName == "" {
				t.Errorf("PreviewGroupConflict(%s) = %+v, want keep-both", tt.name, preview)
			}
			if _, err := ResolveGroupConflict(local, peer, display, GroupConflictKeepBoth); err != nil {
				t.Errorf("ResolveGroupConflict(%s) = %v, want success", tt.name, err)
			}
		})
	}
}

func TestGroupConflictKeepBothRejectsMissingLocalLocationStamp(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	key := logicalGroupKey(display.ResolvedPath)
	group := local.groupRecords[key]
	group.location = time.Time{}
	local.groupRecords[key] = group

	// Without the guard, the immediate merge would succeed but replay of
	// the old placement would not, even though the rename adds a new stamp.
	renamed := local.Clone()
	path := append([]string{keepassRoot}, display.ResolvedPath...)
	if err := renamed.RenameGroup(path, "Crew (local)"); err != nil {
		t.Fatalf("RenameGroup(unstamped Bellagio crew) = %v, want success", err)
	}
	merged, err := ReconcileGroupTrees(Model{}, renamed, peer, false)
	if err != nil {
		t.Fatalf("ReconcileGroupTrees(immediate unstamped rename) = %v, want success", err)
	}
	for _, pair := range [][2]Model{{merged.Local, local}, {local, merged.Local}} {
		if _, err := ReconcileGroupTrees(Model{}, pair[0], pair[1], false); !errors.Is(err, ErrGroupIdentityConflict) {
			t.Errorf("ReconcileGroupTrees(stale unstamped group) = %v, want identity conflict", err)
		}
	}
	checkKeepBothRefused(t, local, peer, display, "unstamped local group")
}

func TestGroupConflictKeepBothAllowsMissingPeerLocationStamp(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	key := logicalGroupKey(display.ResolvedPath)
	group := peer.groupRecords[key]
	group.location = time.Time{}
	peer.groupRecords[key] = group
	if _, err := ResolveGroupConflict(local, peer, display, GroupConflictKeepBoth); err != nil {
		t.Errorf("ResolveGroupConflict(unstamped unchanged peer group) = %v, want success", err)
	}
}

func TestGroupConflictMergeUnavailableWithTombstoneReplay(t *testing.T) {
	local, peer, display := groupConflictFixture(t)
	key := logicalGroupKey(display.ResolvedPath)
	retired := local.groupRecords[key]
	// Even with equal metadata, a stale copy can present the retired UUID.
	local.groupRecords[key] = groupRecord{uuid: retired.uuid, location: retired.location}
	if preview := PreviewGroupConflict(local, peer, display); preview.CanMerge {
		t.Errorf("PreviewGroupConflict(equal metadata) = %+v, want merge unavailable", preview)
	}
	if got, err := ResolveGroupConflict(local, peer, display, GroupConflictMerge); !errors.Is(err, ErrGroupIdentityConflict) || got.groupRecords != nil {
		t.Fatalf("ResolveGroupConflict(merge) = (%v, %v), want an empty model and identity conflict", got.groupRecords != nil, err)
	}
	hypothetical := peer.Clone()
	hypothetical.deletedObjects = map[gokeepasslib.UUID]time.Time{retired.uuid: retired.location.Add(time.Hour)}
	for _, pair := range [][2]Model{{hypothetical, local}, {local, hypothetical}} {
		if _, err := ReconcileGroupTrees(Model{}, pair[0], pair[1], false); !errors.Is(err, ErrGroupIdentityConflict) {
			t.Errorf("ReconcileGroupTrees(tombstone and stale Bellagio crew) = %v, want unresolved identity conflict", err)
		}
	}
}

func checkKeepBothRefused(t *testing.T, local, peer Model, display GroupPathCollisionDisplay, scenario string) {
	t.Helper()
	if preview := PreviewGroupConflict(local, peer, display); preview.KeepBothName != "" {
		t.Errorf("PreviewGroupConflict(%s) = %+v, want keep-both unavailable", scenario, preview)
	}
	if got, err := ResolveGroupConflict(local, peer, display, GroupConflictKeepBoth); !errors.Is(err, ErrGroupIdentityConflict) || got.groupRecords != nil {
		t.Errorf("ResolveGroupConflict(%s) = (nonempty: %t, %v), want empty model and identity conflict",
			scenario, got.groupRecords != nil, err)
	}
}

func addGroupConflictEntry(model *Model, collection groupCollection, id string) {
	entry := Entry{ID: id, Title: "Basher's rehearsal notes", Path: []string{keepassRoot}}
	switch collection {
	case groupCollectionEntries:
		model.Entries = append(model.Entries, entry)
	case groupCollectionTemplates:
		entry.Path = []string{templatesRoot}
		model.Templates = append(model.Templates, entry)
	case groupCollectionRecycleBin:
		model.RecycleBin = append(model.RecycleBin, entry)
	}
}

func groupConflictFixture(t *testing.T) (Model, Model, GroupPathCollisionDisplay) {
	t.Helper()
	parent := []string{keepassRoot, "Bellagio"}
	crew := append(slices.Clone(parent), "Crew")
	local := Model{
		RootGroupName:  "Ocean's rehearsal vault",
		Groups:         [][]string{parent},
		TemplatesPath:  []string{keepassRoot, "Rehearsal Templates"},
		RecycleBinPath: []string{keepassRoot, "Rehearsal Discards"},
	}.WithGroupRecords()
	peer := local.Clone()
	for _, m := range []*Model{&local, &peer} {
		if err := m.CreateGroup(parent, "Crew"); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"Lookouts", "Decoys"} {
		if err := local.CreateGroup(crew, name); err != nil {
			t.Fatal(err)
		}
	}
	key := logicalGroupKey(crew[1:])
	group := local.groupRecords[key]
	group.metadata = &groupKDBXMetadata{notes: "Danny's local rehearsal notes"}
	local.groupRecords[key] = group
	local.Entries = []Entry{{
		ID: "Linus", Title: "Linus", Path: append(slices.Clone(crew), "Lookouts"),
		LocationChangedAt: group.location,
		Attachments:       map[string][]byte{"Vault plan": []byte("Bellagio prop")},
		History:           []Entry{{ID: "Linus", Title: "Linus", Notes: "Linus's first rehearsal"}},
	}}
	peer.Entries = []Entry{{ID: "Rusty", Title: "Rusty", Path: crew}}
	var display GroupPathCollisionDisplay
	_, err := ReconcileGroupTreesWithDisplay(Model{}, local, peer, false, &display)
	var collision *GroupPathCollisionError
	if !errors.As(err, &collision) {
		t.Fatalf("ReconcileGroupTreesWithDisplay(Bellagio crew) = %v, want path collision", err)
	}
	return local, peer, display
}
