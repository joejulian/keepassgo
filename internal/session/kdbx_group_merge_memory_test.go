package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

const (
	rehearsalLocalRoot = " Bellagio / rehearsal "
	rehearsalPeerRoot  = " Italian Job / rehearsal "
	rehearsalLiteral   = " Loading / Dock "
)

func TestDurableGroupIdentityAcrossReopenAndRepeatedSync(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := rehearsalGroupDatabase(key, rehearsalLocalRoot)
	original := db.Content.Root.Groups[0].Groups[0]
	localImage := encodeRehearsal(t, db)
	peerRoot := &db.Content.Root.Groups[0]
	peerRoot.Name, peerRoot.UUID = rehearsalPeerRoot, gokeepasslib.NewUUID()
	peerChild := gokeepasslib.NewGroup()
	peerChild.Name = "Added by peer"
	peerRoot.Groups[0].Groups = append(peerRoot.Groups[0].Groups, peerChild)
	original.Groups = append(original.Groups, peerChild)
	peerID := peerRoot.UUID
	peer := &rehearsalMemoryPeer{image: encodeRehearsal(t, db)}
	client := peer.client()
	local := reopenRehearsal(t, localImage, key)

	model, err := local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := model.CreateGroup([]string{rehearsalLocalRoot, "Crew", "Rehearsals"}, "Notebook"); !errors.Is(err, vault.ErrReservedGroupPath) {
		t.Fatalf("CreateGroup(ordinary path into templates) = %v, want reserved path error", err)
	}
	if err := model.RenameGroup([]string{"keepass", "Crew"}, "Team"); err != nil {
		t.Fatal(err)
	}
	if err := model.CreateGroup([]string{"keepass"}, "Crew"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	local = reopenRehearsal(t, rehearsalSessionImage(t, local), key)
	if err := local.SynchronizeToRemote(client, "rehearsal.kdbx"); err != nil {
		t.Fatal(err)
	}
	saved := decodeSessionKDBX(t, peer.image, key.Password)
	replacement := kdbxGroupAt(t, saved, rehearsalPeerRoot, "Crew")
	if replacement.UUID == original.UUID || replacement.Notes != "" {
		t.Error("the recreated path inherited the old UUID or group notes")
	}
	checkRehearsalTree(t, saved, rehearsalPeerRoot, "Team", original, replacement.UUID)
	if saved.Content.Root.Groups[0].UUID != peerID {
		t.Error("push replaced the destination root identity")
	}

	// Reopen both sides after the first write. A second rename must compare
	// against the identities just written, not the first session's old paths.
	local = reopenRehearsal(t, rehearsalSessionImage(t, local), key)
	model, err = local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := model.RenameGroup([]string{"keepass", "Team"}, "Stage Crew"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	for range 2 {
		if err := local.SynchronizeToRemote(client, "rehearsal.kdbx"); err != nil {
			t.Fatal(err)
		}
	}
	checkRehearsalTree(t, decodeSessionKDBX(t, peer.image, key.Password), rehearsalPeerRoot, "Stage Crew", original, replacement.UUID)
	checkRehearsalTree(t, decodeSessionKDBX(t, rehearsalSessionImage(t, local), key.Password), rehearsalLocalRoot, "Stage Crew", original, replacement.UUID)

	var connected Manager
	if err := connected.OpenRemote(client, "rehearsal.kdbx", key); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := connected.Synchronize(); err != nil {
			t.Fatal(err)
		}
	}
	checkRehearsalTree(t, decodeSessionKDBX(t, peer.image, key.Password), rehearsalPeerRoot, "Stage Crew", original, replacement.UUID)
}

func TestDurableGroupConflictAcrossDistinctRootsDoesNotWrite(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	local := reopenRehearsal(t, encodeRehearsal(t, rehearsalGroupDatabase(key, rehearsalLocalRoot)), key)
	independent := rehearsalGroupDatabase(key, rehearsalPeerRoot)
	independent.Content.Root.Groups[0].Groups[0].Groups = nil
	original := encodeRehearsal(t, independent)
	peer := &rehearsalMemoryPeer{image: original}
	model, err := local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := model.RenameGroup([]string{"keepass", "Crew"}, "Team"); err != nil {
		t.Fatal(err)
	}
	if err := model.CreateGroup([]string{"keepass"}, "Crew"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	checkGroupPushConflict(t, local, peer)
}

func TestDurableGroupMovesWithPeerEntryEdit(t *testing.T) {
	for _, name := range []string{"Templates", "Recycle Bin", ""} {
		t.Run(fmt.Sprintf("root-%q", name), func(t *testing.T) {
			checkGroupMoveWithPeerEdit(t, name)
		})
	}
}

func checkGroupMoveWithPeerEdit(t *testing.T, name string) {
	t.Helper()
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := rehearsalGroupDatabase(key, name)
	original := db.Content.Root.Groups[0].Groups[0]
	image := encodeRehearsal(t, db)
	local, remote := reopenRehearsal(t, image, key), reopenRehearsal(t, image, key)
	l, err := local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := l.CreateGroup([]string{"keepass"}, "Staging"); err != nil {
		t.Fatal(err)
	}
	if err := l.MoveGroup([]string{"keepass", "Crew"}, []string{"keepass", "Staging"}); err != nil {
		t.Fatal(err)
	}
	local.Replace(l)
	r, err := remote.Current()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 1 {
		t.Fatal("ordinary entry was assigned to the synthetic Templates view")
	}
	entry := r.Entries[0]
	entry.Title = "Edited by the peer"
	r.UpsertEntry(entry)
	remote.Replace(r)
	peer := &rehearsalMemoryPeer{image: rehearsalSessionImage(t, remote)}
	for range 2 {
		if err := local.SynchronizeToRemote(peer.client(), "rehearsal.kdbx"); err != nil {
			t.Fatal(err)
		}
	}
	db = decodeSessionKDBX(t, peer.image, key.Password)
	moved := kdbxGroupAt(t, db, name, "Staging", "Crew")
	if moved.UUID != original.UUID || len(db.Content.Root.Groups[0].Groups) != 1 {
		t.Fatal("group move changed the identity or left an old group")
	}
	child := kdbxGroupAt(t, db, name, "Staging", "Crew", rehearsalLiteral)
	if len(child.Entries) != 1 || child.Entries[0].GetTitle() != entry.Title {
		t.Fatal("peer edit did not follow the moved group")
	}
	if history := child.Entries[0].Histories; len(history) != 1 || len(history[0].Entries) != 1 {
		t.Fatal("repeated synchronization changed the number of history snapshots")
	}
	anchor := kdbxGroupAt(t, db, name, "Staging", "Crew", "Rehearsals")
	id, _ := anchor.UUID.MarshalText()
	if anchor.UUID != original.Groups[1].UUID || db.Content.Meta.EntryTemplatesGroup != string(id) {
		t.Fatal("database root name shadowed the template anchor")
	}
}

func TestDurableGroupMoveWithoutOrderingDoesNotWrite(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := rehearsalGroupDatabase(key, rehearsalLocalRoot)
	group := &db.Content.Root.Groups[0].Groups[0]
	group.Times.LocationChanged = &w.TimeWrapper{Time: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)}
	local := reopenRehearsal(t, encodeRehearsal(t, db), key)
	group.Name = "Another crew"
	peer := &rehearsalMemoryPeer{image: encodeRehearsal(t, db)}
	checkGroupPushConflict(t, local, peer)
}

func TestDurableGroupConcurrentMovesCannotCreateCycle(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := rehearsalGroupDatabase(key, rehearsalLocalRoot)
	lookouts := gokeepasslib.NewGroup()
	lookouts.Name = "Lookouts"
	db.Content.Root.Groups[0].Groups = append(db.Content.Root.Groups[0].Groups, lookouts)
	image := encodeRehearsal(t, db)
	move := func(group, parent string) *Manager {
		session := reopenRehearsal(t, image, key)
		m, err := session.Current()
		if err != nil {
			t.Fatal(err)
		}
		if err := m.MoveGroup([]string{"keepass", group}, []string{"keepass", parent}); err != nil {
			t.Fatal(err)
		}
		session.Replace(m)
		return session
	}
	local, remote := move("Crew", "Lookouts"), move("Lookouts", "Crew")
	checkGroupPushConflict(t, local, &rehearsalMemoryPeer{image: rehearsalSessionImage(t, remote)})
}

func TestDurableGroupExplicitPullPreservesUnpublishedGroup(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	image := encodeRehearsal(t, rehearsalGroupDatabase(key, rehearsalLocalRoot))
	local, err := vault.LoadKDBXWithKey(bytes.NewReader(image), key)
	if err != nil {
		t.Fatal(err)
	}
	peer := local.Clone()
	if err := local.CreateGroup([]string{rehearsalLocalRoot}, "Unpublished"); err != nil {
		t.Fatal(err)
	}
	merged, err := mergeWebDAVPull(local, local, peer)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(merged.ChildGroups([]string{"keepass"}), "Unpublished") {
		t.Fatal("explicit pull mistook a saved local-only group for a deletion")
	}
}

func TestDurableGroupRecreatedAfterDeletionGetsNewUUID(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	local := reopenRehearsal(t, encodeRehearsal(t, rehearsalGroupDatabase(key, rehearsalLocalRoot)), key)
	m, err := local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CreateGroup([]string{"keepass"}, "Temporary"); err != nil {
		t.Fatal(err)
	}
	local.Replace(m)
	before := decodeSessionKDBX(t, rehearsalSessionImage(t, local), key.Password)
	old := kdbxGroupAt(t, before, rehearsalLocalRoot, "Temporary").UUID
	if err := m.DeleteGroup([]string{"keepass", "Temporary"}); err != nil {
		t.Fatal(err)
	}
	local.Replace(m)
	local = reopenRehearsal(t, rehearsalSessionImage(t, local), key)
	m, err = local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CreateGroup([]string{"keepass"}, "Temporary"); err != nil {
		t.Fatal(err)
	}
	local.Replace(m)
	after := decodeSessionKDBX(t, rehearsalSessionImage(t, local), key.Password)
	if kdbxGroupAt(t, after, rehearsalLocalRoot, "Temporary").UUID == old {
		t.Fatal("a group created after deletion and reopen reused the deleted UUID")
	}
}

func TestDurableGroupReplacementConflictsWithStaleDistinctRootPeer(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, _ := rehearsalRoot(db, key)
	root.Name = rehearsalLocalRoot
	original := gokeepasslib.NewGroup()
	original.Name = "Lookouts"
	root.Groups = []gokeepasslib.Group{original}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	local := reopenRehearsal(t, encodeRehearsal(t, db), key)

	root.Name, root.UUID = rehearsalPeerRoot, gokeepasslib.NewUUID()
	db.Content.Root.Groups[0] = root
	peer := &rehearsalMemoryPeer{image: encodeRehearsal(t, db)}

	model, err := local.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := model.DeleteGroup([]string{"keepass", "Lookouts"}); err != nil {
		t.Fatal(err)
	}
	if err := model.CreateGroup([]string{"keepass"}, "Lookouts"); err != nil {
		t.Fatal(err)
	}
	local.Replace(model)
	checkGroupPushConflict(t, local, peer)

	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if err := local.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	checkGroupPushConflict(t, &reopened, peer)
	before := reopened.EncodedBytes()
	if err := reopened.SynchronizeFromLocalBytes("italian-job.kdbx", peer.image); !errors.Is(err, vault.ErrGroupIdentityConflict) {
		t.Errorf("pull from stale distinct-root Lookouts = %v, want group identity conflict", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Error("conflicting pull rewrote the local vault")
	}

	// Save again from the decoded model to check retention of imported
	// deletion evidence, not just the initial emission by DeleteGroup.
	if err := reopened.Save(); err != nil {
		t.Fatal(err)
	}
	saved := decodeSessionKDBX(t, reopened.EncodedBytes(), key.Password)
	if got := kdbxGroupAt(t, saved, rehearsalLocalRoot, "Lookouts").UUID; got == original.UUID {
		t.Errorf("reopened Lookouts UUID = %x, want a different UUID from the deleted group", got)
	}
	deleted := saved.Content.Root.DeletedObjects
	if len(deleted) != 1 || deleted[0].UUID != original.UUID ||
		deleted[0].DeletionTime == nil || deleted[0].DeletionTime.Time.IsZero() {
		t.Errorf("reopened vault has %v deletion markers, want one dated marker for Lookouts UUID %x", deleted, original.UUID)
	}
}

func checkGroupPushConflict(t *testing.T, local *Manager, peer *rehearsalMemoryPeer) {
	t.Helper()
	original, localBefore := slices.Clone(peer.image), slices.Clone(local.EncodedBytes())
	if err := local.SynchronizeToRemote(peer.client(), "rehearsal.kdbx"); !errors.Is(err, vault.ErrGroupIdentityConflict) {
		t.Fatalf("push error = %v, want group identity conflict", err)
	}
	if peer.writes != 0 || !bytes.Equal(peer.image, original) {
		t.Error("conflicting group identities changed the peer image")
	}
	if !bytes.Equal(local.EncodedBytes(), localBefore) {
		t.Error("conflicting group identities changed the local encoded image")
	}
}

func rehearsalGroupDatabase(key vault.MasterKey, rootName string) *gokeepasslib.Database {
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, _ := rehearsalRoot(db, key)
	root.Name = rootName
	group := func(name string, children ...gokeepasslib.Group) gokeepasslib.Group {
		result := gokeepasslib.NewGroup()
		result.Name, result.Notes, result.Groups = name, "Notes for "+name, children
		return result
	}
	literal := group(rehearsalLiteral)
	_, entry := rehearsalRoot(db, key)
	literal.Entries = []gokeepasslib.Entry{entry}
	templates := group("Rehearsals", group("Notebook"))
	recycle := group("Retired Plans")
	root.Groups = []gokeepasslib.Group{group("Crew", literal, templates, recycle)}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	templateID, _ := templates.UUID.MarshalText()
	db.Content.Meta.EntryTemplatesGroup = string(templateID)
	db.Content.Meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	db.Content.Meta.RecycleBinUUID = recycle.UUID
	return db
}

func checkRehearsalTree(t *testing.T, db *gokeepasslib.Database, root, name string, original gokeepasslib.Group, replacement gokeepasslib.UUID) {
	t.Helper()
	found := kdbxGroupAt(t, db, root, name)
	if found.UUID != original.UUID || found.Notes != original.Notes || len(found.Groups) != len(original.Groups) {
		t.Errorf("saved %s group lost its UUID, metadata or children", name)
	}
	if got := kdbxGroupAt(t, db, root, name, rehearsalLiteral); got.UUID != original.Groups[0].UUID || len(got.Entries) != 1 {
		t.Error("literal child name, identity or entry did not survive")
	}
	notebook := kdbxGroupAt(t, db, root, name, "Rehearsals", "Notebook")
	if want := original.Groups[1].Groups[0]; notebook.UUID != want.UUID || notebook.Notes != want.Notes {
		t.Error("creating via a persisted special-group alias replaced its existing child")
	}
	if got := kdbxGroupAt(t, db, root, "Crew"); got.UUID != replacement || len(got.Groups) != 0 {
		t.Error("recreated group was replaced or acquired the old descendants")
	}
	if child := kdbxGroupAt(t, db, root, name, "Added by peer"); child.UUID != original.Groups[3].UUID {
		t.Error("the peer's new child did not follow its actual parent UUID")
	}
	if len(db.Content.Root.Groups[0].Groups) != 2 {
		t.Error("sync resurrected an old group path")
	}
	templateID, _ := original.Groups[1].UUID.MarshalText()
	if db.Content.Meta.EntryTemplatesGroup != string(templateID) || db.Content.Meta.RecycleBinUUID != original.Groups[2].UUID {
		t.Error("special-group markers do not point to the relocated anchors")
	}
}

type rehearsalMemoryPeer struct {
	image       []byte
	writes      int
	omitPutETag bool
}

func (p *rehearsalMemoryPeer) client() webdav.Client {
	return webdav.Client{BaseURL: "https://example.invalid", HTTPClient: &http.Client{Transport: p}}
}

func (p *rehearsalMemoryPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	tag := func() string { return fmt.Sprintf(`"rehearsal-%d"`, p.writes) }
	headers := http.Header{"Etag": {tag()}}
	switch req.Method {
	case http.MethodGet:
		return &http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(bytes.NewReader(p.image))}, nil
	case http.MethodPut:
		defer req.Body.Close()
		if req.Header.Get("If-Match") != tag() {
			return &http.Response{StatusCode: http.StatusPreconditionFailed, Body: http.NoBody}, nil
		}
		image, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		p.image = image
		p.writes++
		headers.Set("ETag", tag())
		if p.omitPutETag {
			headers.Del("ETag")
		}
		return &http.Response{StatusCode: http.StatusNoContent, Header: headers, Body: http.NoBody}, nil
	default:
		return nil, fmt.Errorf("unexpected synthetic method %q", req.Method)
	}
}

func reopenRehearsal(t *testing.T, image []byte, key vault.MasterKey) *Manager {
	t.Helper()
	prepared, err := PrepareUnlock(image, key)
	if err != nil {
		t.Fatal(err)
	}
	var manager Manager
	manager.ApplyPreparedUnlock(prepared)
	return &manager
}

func rehearsalSessionImage(t *testing.T, manager *Manager) []byte {
	t.Helper()
	image, err := manager.persistableBytes()
	if err != nil {
		t.Fatal(err)
	}
	return image
}
