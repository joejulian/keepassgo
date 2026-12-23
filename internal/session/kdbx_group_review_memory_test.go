package session

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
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
	original := slices.Clone(peer.image)
	model := currentGroupReviewModel(t, local)
	if err := model.DeleteGroup([]string{"keepass", "Crew"}); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	db.Content.Root.Groups[0].Groups[0].Notes = "Peer's edit to the removed group"
	peer.image = encodeRehearsal(t, db)
	checkGroupReviewBoundConflict(t, local, peer)
	peer.image = original
	if err := local.Synchronize(); err != nil {
		t.Fatalf("Synchronize() after peer reverted conflicting metadata edit = %v, want success", err)
	}
	if groups := decodeSessionKDBX(t, peer.image, key.Password).Content.Root.Groups[0].Groups; len(groups) != 0 {
		t.Errorf("Synchronize() after conflict resolution left %d groups, want 0", len(groups))
	}
}

func TestGroupReviewLockSnapshotIsNotARevision(t *testing.T) {
	for _, name := range []string{"lock", "quick-lock"} {
		t.Run(name, func(t *testing.T) {
			db, key := groupReviewDatabase()
			local, peer := openGroupReviewPeer(t, db, key)
			model := currentGroupReviewModel(t, local)
			if err := model.CreateGroup([]string{"keepass"}, "Unpublished"); err != nil {
				t.Fatal(err)
			}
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
	if err := model.CreateGroup([]string{"Templates"}, "Sample"); err != nil {
		t.Fatal(err)
	}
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

func TestGroupReviewAdoptPushedRevisionWithConcurrentPeerGroup(t *testing.T) {
	for _, omitPutETag := range []bool{false, true} {
		name := "PUT-ETag"
		if omitPutETag {
			name = "GET-only-ETag"
		}
		t.Run(name, func(t *testing.T) {
			checkAdoptPushedRevision(t, omitPutETag)
		})
	}
}

func checkAdoptPushedRevision(t *testing.T, omitPutETag bool) {
	t.Helper()
	const path = "bellagio.kdbx"
	db, key := groupReviewDatabase()
	peer := &rehearsalMemoryPeer{image: encodeRehearsal(t, db), omitPutETag: omitPutETag}
	client := peer.client()
	local := reopenRehearsal(t, peer.image, key)
	if err := local.SaveAs(filepath.Join(t.TempDir(), path)); err != nil {
		t.Fatal(err)
	}
	if err := local.SynchronizeToRemote(client, path); err != nil {
		t.Fatal(err)
	}
	pushed := slices.Clone(peer.image)

	// Remote setup persists local changes between the push and adoption.
	model := currentGroupReviewModel(t, local)
	profile := vault.RemoteProfile{
		ID: "bellagio", Name: "Bellagio rehearsal", Backend: vault.RemoteBackendWebDAV,
		BaseURL: "https://dav.example.invalid", Path: path,
	}
	model.UpsertRemoteProfile(profile)
	if err := model.CreateGroup([]string{"keepass"}, "Rehearsal"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	if err := local.Save(); err != nil {
		t.Fatal(err)
	}
	peerDB := decodeSessionKDBX(t, pushed, key.Password)
	lookouts := gokeepasslib.NewGroup()
	lookouts.Name = "Lookouts"
	root := &peerDB.Content.Root.Groups[0]
	root.Groups = append(root.Groups, lookouts)
	peer.image = encodeRehearsal(t, peerDB)
	peer.writes++
	peerBefore := slices.Clone(peer.image)

	if err := local.AdoptRemoteTarget(client, path); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(local.baseline, pushed) {
		t.Error("AdoptRemoteTarget() baseline does not match the push")
	}
	before, encoded, baseline := currentGroupReviewModel(t, local), local.EncodedBytes(), slices.Clone(local.baseline)
	version := local.remoteVersion
	if err := local.Save(); !errors.Is(err, webdav.ErrConflict) {
		t.Errorf("Save() after concurrent peer write = %v, want WebDAV conflict", err)
	}
	if !reflect.DeepEqual(currentGroupReviewModel(t, local), before) || !bytes.Equal(local.baseline, baseline) ||
		!bytes.Equal(local.EncodedBytes(), encoded) || local.remoteVersion != version || !bytes.Equal(peer.image, peerBefore) {
		t.Error("conflicting Save() changed the decoded model, persisted revision, or peer image")
	}
	for range 2 {
		if err := local.Synchronize(); err != nil {
			t.Fatal(err)
		}
	}
	if err := local.Save(); err != nil {
		t.Fatalf("Save() after synchronization = %v, want success with a verified ETag", err)
	}
	saved := decodeSessionKDBX(t, peer.image, key.Password)
	if got := kdbxGroupAt(t, saved, "Bellagio", "Lookouts").UUID; got != lookouts.UUID {
		t.Errorf("Synchronize() peer group UUID = %x, want %x", got, lookouts.UUID)
	}
	kdbxGroupAt(t, saved, "Bellagio", "Rehearsal")
	if !slices.Contains(currentGroupReviewModel(t, local).ChildGroups([]string{"keepass"}), "Lookouts") {
		t.Error("Synchronize() did not reconcile the peer group into the local model")
	}
	reopened, err := vault.LoadKDBXWithKey(bytes.NewReader(peer.image), key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.RemoteProfileByID(profile.ID); err != nil || got != profile {
		t.Errorf("remote profile after conflict, retry and reopen = %v, error %v; want the configured profile", got, err)
	}
}

func TestGroupReviewEmptyRecycleAnchorBlocksOrdinaryRename(t *testing.T) {
	db, key := groupReviewDatabase()
	root := &db.Content.Root.Groups[0]
	root.Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	root.Groups[0].Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	crewID := root.Groups[0].UUID
	local := reopenRehearsal(t, encodeRehearsal(t, db), key)
	model := currentGroupReviewModel(t, local)
	rootEntry := sessionUUIDText(root.Entries[0].UUID)
	if err := model.DeleteEntry(rootEntry); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)

	model = currentGroupReviewModel(t, local)
	if err := model.RestoreEntry(rootEntry); err != nil {
		t.Fatal(err)
	}
	before := model.Clone()
	if len(model.RecycleBinPath) == 0 || slices.ContainsFunc(model.Groups, func(path []string) bool {
		return slices.Equal(path, []string{"Recycle Bin"})
	}) {
		t.Fatal("expected a reserved recycle path without a visible group")
	}
	if err := model.RenameGroup([]string{"keepass", "Crew"}, "Recycle Bin"); !errors.Is(err, vault.ErrGroupAlreadyExists) {
		t.Errorf("RenameGroup(Crew, Recycle Bin) = %v, want group already exists", err)
	}
	if !reflect.DeepEqual(model.Clone(), before) {
		t.Error("failed rename changed the model")
	}
	local.Replace(model)
	image := rehearsalSessionImage(t, local)
	saved := decodeSessionKDBX(t, image, key.Password)
	if got := kdbxGroupAt(t, saved, "Bellagio", "Crew").UUID; got != crewID {
		t.Errorf("reopened Crew UUID = %x, want %x", got, crewID)
	}
	recycle := kdbxGroupAt(t, saved, "Bellagio", "Recycle Bin")
	if recycle.UUID != saved.Content.Meta.RecycleBinUUID || len(recycle.Entries) != 0 {
		t.Error("reopened recycle group lost its marker or acquired ordinary entries")
	}
	reopened := currentGroupReviewModel(t, reopenRehearsal(t, image, key))
	if len(reopened.Entries) != 2 || len(reopened.RecycleBin) != 0 {
		t.Errorf("reopened entry counts = %d live, %d recycled, want 2 live, 0 recycled", len(reopened.Entries), len(reopened.RecycleBin))
	}
}

func TestGroupReviewPeerEntryMoveCarriesPreviousParentWithLocation(t *testing.T) {
	db, key := groupReviewDatabase()
	root := &db.Content.Root.Groups[0]
	crew := &root.Groups[0]
	entry := gokeepasslib.NewEntry()
	entry.PreviousParentGroup = &root.UUID
	entry.AutoType.DefaultSequence = "{USERNAME}{TAB}"
	entry.Times.LocationChanged = &w.TimeWrapper{Time: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	crew.Entries = []gokeepasslib.Entry{entry}
	local, peer := openGroupReviewPeer(t, db, key)

	model := currentGroupReviewModel(t, local)
	edit := model.Entries[0]
	edit.Title = "Linus rehearses the decoy"
	model.UpsertEntry(edit)
	local.Replace(model)

	movedAt := entry.Times.LocationChanged.Time.Add(time.Hour)
	entry.Times.LocationChanged = &w.TimeWrapper{Time: movedAt}
	entry.PreviousParentGroup = &crew.UUID
	entry.AutoType.DefaultSequence = "{USERNAME}{ENTER}"
	crew.Entries, root.Entries = nil, []gokeepasslib.Entry{entry}
	peer.image = encodeRehearsal(t, db)
	for range 2 {
		if err := local.Synchronize(); err != nil {
			t.Fatal(err)
		}
		saved := decodeSessionKDBX(t, peer.image, key.Password).Content.Root.Groups[0]
		if len(saved.Entries) != 1 || len(saved.Groups[0].Entries) != 0 {
			t.Fatal("Synchronize() did not keep the peer's entry move")
		}
		got := saved.Entries[0]
		if got.GetTitle() != edit.Title || got.Times.LocationChanged == nil || !got.Times.LocationChanged.Time.Equal(movedAt) {
			t.Error("Synchronize() did not keep the local edit and peer location timestamp")
		}
		if got.PreviousParentGroup == nil || *got.PreviousParentGroup != crew.UUID {
			t.Errorf("Synchronize() previous parent = %v, want %x", got.PreviousParentGroup, crew.UUID)
		}
		if got.AutoType.DefaultSequence != "{USERNAME}{TAB}" {
			t.Errorf("Synchronize() auto-type sequence = %q, want the local sequence", got.AutoType.DefaultSequence)
		}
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
	model, baseline, version := currentGroupReviewModel(t, local), slices.Clone(local.baseline), local.remoteVersion
	if err := local.Synchronize(); !errors.Is(err, vault.ErrGroupIdentityConflict) {
		t.Fatalf("Synchronize() error = %v, want group identity conflict", err)
	}
	if peer.writes != 0 || !bytes.Equal(peer.image, original) || !bytes.Equal(local.EncodedBytes(), localBefore) {
		t.Error("Synchronize() changed an image after detecting a conflict")
	}
	if !reflect.DeepEqual(currentGroupReviewModel(t, local), model) || !bytes.Equal(local.baseline, baseline) || local.remoteVersion != version {
		t.Error("Synchronize() changed the decoded model or baseline after detecting a conflict")
	}
}
