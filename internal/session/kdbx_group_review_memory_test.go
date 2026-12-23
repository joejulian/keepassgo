package session

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"github.com/tobischo/gokeepasslib/v3"
)

func TestGroupReviewMergeMetadataIndependentlyOfPlacement(t *testing.T) {
	db, key := groupReviewDatabase()
	local, peer := openGroupReviewPeer(t, db, key)
	model := currentGroupReviewModel(t, local)
	if err := model.RenameGroup([]string{"keepass", "Crew"}, "Stage"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	root := &db.Content.Root.Groups[0]
	crew := &root.Groups[0]
	crew.Notes, crew.IconID = "Peer's notes", 14
	root.Notes = "Peer's root notes"
	peer.image = encodeRehearsal(t, db)
	for range 2 {
		if err := local.Synchronize(); err != nil {
			t.Fatal(err)
		}
	}
	saved := decodeSessionKDBX(t, peer.image, key.Password)
	got := kdbxGroupAt(t, saved, "Bellagio", "Stage")
	if got.UUID != crew.UUID || got.Notes != crew.Notes || got.IconID != crew.IconID {
		t.Error("Synchronize(move, metadata edit) did not combine the move and peer metadata")
	}
	if saved.Content.Root.Groups[0].Notes != root.Notes {
		t.Error("Synchronize(root metadata edit) did not retain the peer's notes")
	}
}

func TestGroupReviewUnorderedMetadataConflictDoesNotWrite(t *testing.T) {
	db, key := groupReviewDatabase()
	local := reopenRehearsal(t, encodeRehearsal(t, db), key)
	model := currentGroupReviewModel(t, local)
	if err := model.RenameGroup([]string{"keepass", "Crew"}, "Stage"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	db.Content.Root.Groups[0].Groups[0].Notes = "Unordered peer notes"
	checkGroupPushConflict(t, local, &rehearsalMemoryPeer{image: encodeRehearsal(t, db)})
}

func TestGroupReviewDeletionVersusMetadataConflictDoesNotWrite(t *testing.T) {
	db, key := groupReviewDatabase()
	local, peer := openGroupReviewPeer(t, db, key)
	model := currentGroupReviewModel(t, local)
	if err := model.DeleteGroup([]string{"keepass", "Crew"}); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	db.Content.Root.Groups[0].Groups[0].Notes = "Peer's edit to the removed group"
	peer.image = encodeRehearsal(t, db)
	checkGroupReviewBoundConflict(t, local, peer)
}

func TestGroupReviewLockSnapshotIsNotARevision(t *testing.T) {
	for _, name := range []string{"lock", "quick-lock"} {
		t.Run(name, func(t *testing.T) {
			db, key := groupReviewDatabase()
			local, peer := openGroupReviewPeer(t, db, key)
			model := currentGroupReviewModel(t, local)
			model.CreateGroup([]string{"keepass"}, "Unpublished")
			local.Replace(model)
			lock, unlock := local.Lock, func() error { return local.Unlock(key) }
			if name == "quick-lock" {
				lock, unlock = local.QuickLock, local.QuickUnlock
			}
			if err := lock(); err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(local.EncodedBytes(), peer.image) {
				t.Fatal("lock did not capture the staged model")
			}
			if err := unlock(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := local.Synchronize(); err != nil {
					t.Fatal(err)
				}
			}
			kdbxGroupAt(t, decodeSessionKDBX(t, peer.image, key.Password), "Bellagio", "Unpublished")
		})
	}
}

func TestGroupReviewCollidingUUIDRepairIsStable(t *testing.T) {
	db, key := groupReviewDatabase()
	group := &db.Content.Root.Groups[0].Groups[0]
	entry := gokeepasslib.NewEntry()
	entry.UUID = group.UUID
	entry.PreviousParentGroup = &group.UUID
	group.Entries = []gokeepasslib.Entry{entry}
	local, peer := openGroupReviewPeer(t, db, key)
	first := decodeSessionKDBX(t, rehearsalSessionImage(t, local), key.Password)
	second := decodeSessionKDBX(t, rehearsalSessionImage(t, local), key.Password)
	want := kdbxGroupAt(t, first, "Bellagio", "Crew").UUID
	if got := kdbxGroupAt(t, second, "Bellagio", "Crew").UUID; want == entry.UUID || got != want {
		t.Errorf("successive saves have UUIDs %x and %x, want one stable non-colliding UUID", want, got)
	}
	if err := local.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := local.Unlock(key); err != nil {
		t.Fatal(err)
	}
	model := currentGroupReviewModel(t, local)
	if err := model.RenameGroup([]string{"keepass", "Crew"}, "Stage"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	if err := local.Synchronize(); err != nil {
		t.Fatal(err)
	}
	got := kdbxGroupAt(t, decodeSessionKDBX(t, peer.image, key.Password), "Bellagio", "Stage")
	if got.UUID != want {
		t.Errorf("Synchronize after repaired rename UUID = %x, want %x", got.UUID, want)
	}
	if len(got.Entries) != 1 || got.Entries[0].PreviousParentGroup == nil || *got.Entries[0].PreviousParentGroup != want {
		t.Error("the previous-parent reference did not follow the repaired UUID")
	}
}

func TestGroupReviewRootCollisionAfterProjectionDoesNotWrite(t *testing.T) {
	db, key := groupReviewDatabase()
	root := &db.Content.Root.Groups[0]
	root.Groups = nil
	local := reopenRehearsal(t, encodeRehearsal(t, db), key)
	entry := gokeepasslib.NewEntry()
	entry.UUID = root.UUID
	root.Name, root.UUID = "Other root", gokeepasslib.NewUUID()
	root.Entries = []gokeepasslib.Entry{entry}
	peer := &rehearsalMemoryPeer{image: encodeRehearsal(t, db)}
	checkGroupPushConflict(t, local, peer)
}

func TestGroupReviewFirstSpecialGroupsDoNotClaimOrdinaryNames(t *testing.T) {
	db, key := groupReviewDatabase()
	root := &db.Content.Root.Groups[0]
	for _, name := range []string{"Templates", "Recycle Bin"} {
		ordinary := gokeepasslib.NewGroup()
		ordinary.Name, ordinary.Notes = name, "Ordinary "+name
		ordinary.Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
		root.Groups = append(root.Groups, ordinary)
	}
	local := reopenRehearsal(t, encodeRehearsal(t, db), key)
	model := currentGroupReviewModel(t, local)
	model.CreateGroup([]string{"Templates"}, "Sample")
	model.UpsertTemplate(vault.Entry{ID: "rehearsal-template", Path: []string{"Templates", "Sample"}})
	model.UpsertEntry(vault.Entry{ID: "rehearsal-removed", Path: []string{"keepass"}})
	if err := model.DeleteEntry("rehearsal-removed"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	image := rehearsalSessionImage(t, local)
	saved := decodeSessionKDBX(t, image, key.Password)
	for _, ordinary := range root.Groups[1:] {
		got := kdbxGroupAt(t, saved, "Bellagio", ordinary.Name)
		if got.UUID != ordinary.UUID || got.Notes != ordinary.Notes || len(got.Entries) != 1 {
			t.Errorf("save changed the ordinary %s group", ordinary.Name)
		}
	}
	template := kdbxGroupAt(t, saved, "Bellagio", "Templates (2)")
	recycle := kdbxGroupAt(t, saved, "Bellagio", "Recycle Bin (2)")
	if saved.Content.Meta.EntryTemplatesGroup != sessionUUIDText(template.UUID) || saved.Content.Meta.RecycleBinUUID != recycle.UUID {
		t.Fatal("save attached a special role to the wrong group")
	}
	got := currentGroupReviewModel(t, reopenRehearsal(t, image, key))
	if len(got.Entries) != 2 || len(got.Templates) != 1 || len(got.RecycleBin) != 1 {
		t.Errorf("reopen counts = %d live, %d templates, %d recycled; want 2/1/1", len(got.Entries), len(got.Templates), len(got.RecycleBin))
	}
}

func TestGroupReviewMergeEntryMoveBeforeGroupDeletion(t *testing.T) {
	db, key := groupReviewDatabase()
	db.Content.Root.Groups[0].Groups[0].Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	local, peer := openGroupReviewPeer(t, db, key)
	remote := reopenRehearsal(t, peer.image, key)
	r := currentGroupReviewModel(t, remote)
	if err := r.MoveEntry(r.Entries[0].ID, []string{"keepass"}); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteGroup([]string{"keepass", "Crew"}); err != nil {
		t.Fatal(err)
	}
	remote.Replace(r)
	peer.image = rehearsalSessionImage(t, remote)
	l := currentGroupReviewModel(t, local)
	edit := l.Entries[0]
	edit.Title = "Unpublished edit"
	l.UpsertEntry(edit)
	local.Replace(l)
	for range 2 {
		if err := local.Synchronize(); err != nil {
			t.Fatal(err)
		}
	}
	root := decodeSessionKDBX(t, peer.image, key.Password).Content.Root.Groups[0]
	if len(root.Groups) != 0 || len(root.Entries) != 1 || root.Entries[0].GetTitle() != edit.Title {
		t.Error("Synchronize(entry move and group deletion) did not retain the moved entry and its edit")
	}
}

func TestGroupReviewUnresolvedEntryInDeletedGroupDoesNotWrite(t *testing.T) {
	db, key := groupReviewDatabase()
	db.Content.Root.Groups[0].Groups[0].Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	local, peer := openGroupReviewPeer(t, db, key)
	db.Content.Root.Groups[0].Groups = nil
	peer.image = encodeRehearsal(t, db)
	checkGroupReviewBoundConflict(t, local, peer)
}

func groupReviewDatabase() (*gokeepasslib.Database, vault.MasterKey) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion41())
	root, _ := rehearsalRoot(db, key)
	crew := gokeepasslib.NewGroup()
	crew.Name, crew.Notes = "Crew", "Original notes"
	root.Groups = []gokeepasslib.Group{crew}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	return db, key
}

func openGroupReviewPeer(t *testing.T, db *gokeepasslib.Database, key vault.MasterKey) (*Manager, *rehearsalMemoryPeer) {
	t.Helper()
	peer := &rehearsalMemoryPeer{image: encodeRehearsal(t, db)}
	var local Manager
	if err := local.OpenRemote(peer.client(), "rehearsal.kdbx", key); err != nil {
		t.Fatal(err)
	}
	return &local, peer
}

func currentGroupReviewModel(t *testing.T, local *Manager) vault.Model {
	t.Helper()
	model, err := local.Current()
	if err != nil {
		t.Fatal(err)
	}
	return model.Clone()
}

func checkGroupReviewBoundConflict(t *testing.T, local *Manager, peer *rehearsalMemoryPeer) {
	t.Helper()
	original, localBefore := slices.Clone(peer.image), local.EncodedBytes()
	if err := local.Synchronize(); !errors.Is(err, vault.ErrGroupIdentityConflict) {
		t.Fatalf("Synchronize() error = %v, want group identity conflict", err)
	}
	if peer.writes != 0 || !bytes.Equal(peer.image, original) || !bytes.Equal(local.EncodedBytes(), localBefore) {
		t.Error("Synchronize() changed an image after detecting a conflict")
	}
}
