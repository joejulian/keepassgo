package session

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func mergeWebDAVPushTestModels(local, peer vault.Model) (vault.Model, error) {
	tree, err := vault.ReconcileGroupTrees(vault.Model{}, local, peer, false)
	if err != nil {
		return vault.Model{}, err
	}
	return mergeWebDAVPush(tree)
}

func TestWebDAVPushResolvesEntryHistory(t *testing.T) {
	t.Parallel()

	const id = "bellagio-route"
	casino := vault.Entry{ID: "casino-floor-history", Notes: "Casino floor"}
	elevator := vault.Entry{ID: "service-elevator-history", Notes: "Service elevator"}
	loadingDock := vault.Entry{ID: "loading-dock-history", Notes: "Loading dock"}
	local := vault.Model{Entries: []vault.Entry{{ID: id, Notes: elevator.Notes, History: []vault.Entry{casino}}}}
	tests := []struct {
		name    string
		remote  vault.Entry
		want    string
		history int
	}{
		{
			name:   "successor",
			remote: vault.Entry{ID: id, Notes: loadingDock.Notes, History: []vault.Entry{elevator, casino}},
			want:   loadingDock.Notes, history: 2,
		},
		{
			name:   "reverts to earlier notes",
			remote: vault.Entry{ID: id, Notes: casino.Notes, History: []vault.Entry{elevator, casino}},
			want:   casino.Notes, history: 2,
		},
		{
			name:   "divergent history with matching notes",
			remote: vault.Entry{ID: id, Notes: casino.Notes, History: []vault.Entry{elevator, loadingDock}},
			want:   elevator.Notes, history: 3,
		},
		{
			name:   "legacy restore is ambiguous",
			remote: vault.Entry{ID: id, Notes: casino.Notes, History: []vault.Entry{elevator}},
			want:   elevator.Notes, history: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged, err := mergeWebDAVPushTestModels(local, vault.Model{Entries: []vault.Entry{tt.remote}})
			if err != nil {
				t.Fatalf("mergeWebDAVPush(%s) = %v, want success", tt.name, err)
			}
			entry, err := merged.EntryByID(id)
			if err != nil {
				t.Fatalf("mergeWebDAVPush(%s).EntryByID(%q) = %v, want existing entry", tt.name, id, err)
			}
			if entry.Notes != tt.want || len(entry.History) != tt.history {
				t.Errorf("mergeWebDAVPush(%s) notes, history count = %q, %d, want %q, %d", tt.name, entry.Notes, len(entry.History), tt.want, tt.history)
			}
		})
	}
}

func TestWebDAVTruncatedHistorySurvivesReopen(t *testing.T) {
	t.Parallel()
	const id = "bellagio-route"
	casino := vault.Entry{ID: "casino-floor-history", Notes: "Casino floor"}
	remote := vault.Model{Entries: []vault.Entry{{ID: id, Notes: casino.Notes, History: []vault.Entry{{ID: "older-roof-plan", Notes: "Roof"}}}}}
	local := vault.Model{Entries: []vault.Entry{{ID: id, Notes: "Service elevator", History: []vault.Entry{casino}}}}
	merged, err := mergeWebDAVPull(remote, remote, local)
	if err != nil {
		t.Fatalf("mergeWebDAVPull(local A[H], remote B[A]) = %v, want success", err)
	}
	var encoded bytes.Buffer
	if err := vault.SaveKDBX(&encoded, merged, "Ocean's rehearsal"); err != nil {
		t.Fatalf("SaveKDBX(merged) = %v, want success", err)
	}
	reopened, err := vault.LoadKDBX(&encoded, "Ocean's rehearsal")
	if err != nil {
		t.Fatalf("LoadKDBX(merged) = %v, want success", err)
	}
	entry, err := reopened.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(%s) = %v, want existing entry", id, err)
	}
	want := []string{"Casino floor", "Roof"}
	var notes []string
	for _, version := range entry.History {
		notes = append(notes, version.Notes)
		if len(version.History) != 0 {
			t.Error("reopened history is nested, want flat")
		}
	}
	if entry.Notes != "Service elevator" || !slices.Equal(notes, want) {
		t.Errorf("reopened head/history = %q/%q, want %q/%q", entry.Notes, notes, "Service elevator", want)
	}
}

func TestWebDAVEntryAncestryKeepsGroupChanges(t *testing.T) {
	t.Parallel()
	original := vault.Entry{
		ID: "bellagio-route", Notes: "Casino floor", Path: []string{"keepass", "Plans"},
		LocationChangedAt: time.Date(2026, 8, 22, 19, 0, 0, 0, time.UTC),
	}
	local := vault.Model{Entries: []vault.Entry{original}}
	remote := local.Clone()
	updated := original
	updated.Notes = "Service elevator"
	remote.UpsertEntry(updated)
	if err := local.RenameGroup(original.Path, "Escape"); err != nil {
		t.Fatalf("RenameGroup(Plans, Escape) = %v, want success", err)
	}
	if err := local.MoveGroup([]string{"keepass", "Escape"}, []string{"keepass", "Crew"}); err != nil {
		t.Fatalf("MoveGroup(Escape, Crew) = %v, want success", err)
	}
	merged, err := mergeWebDAVPushTestModels(local, remote)
	if err != nil {
		t.Fatalf("mergeWebDAVPush(moved group, remote edit) = %v, want success", err)
	}
	entry := merged.Entries[0]
	wantPath := []string{"keepass", "Crew", "Escape"}
	if entry.Notes != updated.Notes || !slices.Equal(entry.Path, wantPath) {
		t.Errorf("mergeWebDAVPush(moved group, remote edit) notes/path = %q/%q, want %q/%q", entry.Notes, entry.Path, updated.Notes, wantPath)
	}
	local.Entries[0].LocationChangedAt = original.LocationChangedAt
	if _, err := mergeWebDAVPushTestModels(local, remote); !errors.Is(err, ErrRemoteEntryLocationConflict) {
		t.Errorf("mergeWebDAVPush(unstamped legacy move, remote edit) = %v, want location conflict", err)
	}
}

func TestWebDAVPullKeepsAmbiguousLocalEditAfterRestart(t *testing.T) {
	t.Parallel()
	const id = "bellagio-route"
	local := vault.Model{Entries: []vault.Entry{{ID: id, Notes: "Service elevator"}}}
	remote := vault.Model{Entries: []vault.Entry{{ID: id, Notes: "Loading dock"}}}
	merged, err := mergeWebDAVPull(local, local, remote)
	if err != nil {
		t.Fatalf("mergeWebDAVPull(restarted cache, divergent peer) = %v, want success", err)
	}
	entry, err := merged.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(%s) = %v, want existing entry", id, err)
	}
	if entry.Notes != "Service elevator" || len(entry.History) != 1 || entry.History[0].Notes != "Loading dock" {
		t.Errorf("merged route notes = %q, retained versions = %d, want local head and remote notes in history", entry.Notes, len(entry.History))
	}
}

func TestWebDAVRestorePropagatesAfterReopen(t *testing.T) {
	t.Parallel()
	const id = "bellagio-route"
	stamp := time.Date(2026, 8, 22, 19, 0, 0, 0, time.UTC)
	path := []string{"keepass", "Plans"}
	peer := vault.Model{RootGroupName: "keepass", Entries: []vault.Entry{{
		ID: id, Notes: "Service elevator", Path: path, LocationChangedAt: stamp,
		History: []vault.Entry{{ID: "casino-floor-history", Notes: "Casino floor", Path: path, LocationChangedAt: stamp}},
	}}}.WithGroupRecords()
	restored := peer.Clone()
	if err := restored.RestoreEntryVersion(id, 0); err != nil {
		t.Fatalf("RestoreEntryVersion(%s, 0) = %v, want success", id, err)
	}
	var encoded bytes.Buffer
	if err := vault.SaveKDBX(&encoded, restored, "Ocean's rehearsal"); err != nil {
		t.Fatalf("SaveKDBX(restored route) = %v, want success", err)
	}
	reopened, err := vault.LoadKDBX(&encoded, "Ocean's rehearsal")
	if err != nil {
		t.Fatalf("LoadKDBX(restored route) = %v, want success", err)
	}
	merged, err := mergeWebDAVPushTestModels(peer, reopened)
	if err != nil {
		t.Fatalf("mergeWebDAVPush(stale cache, restored peer) = %v, want success", err)
	}
	entry, err := merged.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(%s) = %v, want existing entry", id, err)
	}
	if entry.Notes != "Casino floor" || len(entry.History) != 2 || entry.History[0].Notes != "Service elevator" {
		t.Errorf("restored route notes = %q, retained versions = %d, want restored head and preserved preceding history", entry.Notes, len(entry.History))
	}
}

func TestWebDAVRestoreIsNotAnAncestorOfSiblingEdit(t *testing.T) {
	t.Parallel()
	const id = "bellagio-route"
	roof := vault.Entry{ID: "roof-history", Notes: "Roof"}
	casino := vault.Entry{ID: "casino-history", Notes: "Casino floor"}
	for _, test := range []struct {
		name    string
		history []vault.Entry
	}{
		{name: "B[A,B] vs C[A,B]", history: []vault.Entry{roof}},
		{name: "B[A,B,A] vs C[A,B,A]", history: []vault.Entry{roof, casino}},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := vault.Model{Entries: []vault.Entry{{ID: id, Notes: casino.Notes, History: test.history}}}
			local, remote := base.Clone(), base.Clone()
			if err := local.RestoreEntryVersion(id, 0); err != nil {
				t.Fatalf("RestoreEntryVersion(%q, 0) = %v, want success", id, err)
			}
			edited := remote.Entries[0]
			edited.Notes = "Loading dock"
			remote.UpsertEntry(edited)
			merged, err := mergeWebDAVPushTestModels(local, remote)
			if err != nil {
				t.Fatalf("mergeWebDAVPush(%s) = %v, want success", test.name, err)
			}
			entry, err := merged.EntryByID(id)
			if err != nil {
				t.Fatalf("EntryByID(%q) = %v, want an active entry", id, err)
			}
			if entry.Notes != roof.Notes || !slices.ContainsFunc(entry.History, func(version vault.Entry) bool {
				return version.Notes == edited.Notes
			}) {
				t.Errorf("mergeWebDAVPush(%s) head = %q, history count = %d, want restored Roof head and Loading dock in history", test.name, entry.Notes, len(entry.History))
			}
		})
	}
}

func TestWebDAVRejectsDivergentProfilesWithoutSharedBaseline(t *testing.T) {
	t.Parallel()
	old := vault.RemoteProfile{ID: "bellagio", Name: "Bellagio plans", Backend: vault.RemoteBackendWebDAV, BaseURL: "https://example.invalid", Path: "older-plans.kdbx"}
	edited := old
	edited.Name, edited.Path = "Bellagio rehearsal", "rehearsal-plans.kdbx"
	local := vault.Model{RemoteProfiles: []vault.RemoteProfile{edited}}
	remote := vault.Model{RemoteProfiles: []vault.RemoteProfile{old}}
	for _, test := range []struct {
		name  string
		merge func(vault.Model, vault.Model) (vault.Model, error)
	}{
		{name: "push", merge: mergeWebDAVPushTestModels},
		{name: "pull", merge: func(local, remote vault.Model) (vault.Model, error) {
			// The saved local snapshot is not a shared WebDAV ancestor.
			return mergeWebDAVPull(local, local, remote)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.merge(local, remote); !errors.Is(err, ErrRemoteProfileConflict) {
				t.Errorf("WebDAV %s(divergent same-ID profiles) error = %v, want profile conflict", test.name, err)
			}
			if remote.RemoteProfiles[0] != old {
				t.Error("WebDAV merge modified the input peer profile, want unchanged")
			}
		})
	}
}

func TestWebDAVRestoreKeepsRecycledBranchAfterReopen(t *testing.T) {
	t.Parallel()
	const id = "bellagio-route"
	const password = "Ocean's rehearsal"
	stamp := time.Date(2026, 8, 22, 19, 0, 0, 0, time.UTC)
	base := vault.Model{RootGroupName: "keepass", RecycleBin: []vault.Entry{{
		ID: id, Notes: "Casino floor", Path: []string{"keepass", "Plans"}, LocationChangedAt: stamp,
	}}}
	restored, peer := base.Clone(), base.Clone()
	if err := restored.RestoreEntry(id); err != nil {
		t.Fatalf("RestoreEntry(%q) = %v, want success", id, err)
	}
	peer.RecycleBin[0].Notes = "Loading dock"
	peer.RecycleBin[0].History = []vault.Entry{{ID: "roof-history", Notes: "Roof", LocationChangedAt: stamp}}
	merged, err := mergeWebDAVPull(base, restored, peer)
	if err != nil {
		t.Fatalf("mergeWebDAVPull(restored route, recycled edit) = %v, want success", err)
	}
	var encoded bytes.Buffer
	if err := vault.SaveKDBX(&encoded, merged, password); err != nil {
		t.Fatalf("SaveKDBX(restored merge) = %v, want success", err)
	}
	reopened, err := vault.LoadKDBX(&encoded, password)
	if err != nil {
		t.Fatalf("LoadKDBX(restored merge) = %v, want success", err)
	}
	entry, err := reopened.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(%q) = %v, want an active entry", id, err)
	}
	var notes []string
	for _, version := range entry.History {
		notes = append(notes, version.Notes)
		if len(version.History) != 0 {
			t.Error("reopened restored history is nested, want flat")
		}
	}
	if entry.Notes != "Casino floor" || !slices.Equal(notes, []string{"Loading dock", "Roof"}) || len(reopened.RecycleBin) != 0 {
		t.Errorf("reopened restored head/history/recycled count = %q/%q/%d, want Casino floor/[Loading dock Roof]/0", entry.Notes, notes, len(reopened.RecycleBin))
	}
}

func TestWebDAVConcurrentDeletionKeepsEditInReopenedRecycleBin(t *testing.T) {
	t.Parallel()
	const id = "bellagio-route"
	const password = "Ocean's rehearsal"
	stamp := time.Date(2026, 8, 22, 19, 0, 0, 0, time.UTC)
	original := vault.Entry{ID: id, Notes: "Casino floor", Path: []string{"keepass", "Plans"}, LocationChangedAt: stamp}
	base := vault.Model{RootGroupName: "keepass", Entries: []vault.Entry{original}}
	deleted, edited := base.Clone(), base.Clone()
	if err := deleted.DeleteEntry(id); err != nil {
		t.Fatalf("DeleteEntry(%q) = %v, want success", id, err)
	}
	replacement := original
	replacement.Notes = "Service elevator"
	edited.UpsertEntry(replacement)
	tied := deleted.Clone()
	tied.RecycleBin[0].LocationChangedAt = stamp
	for _, test := range []struct {
		name  string
		merge func() (vault.Model, error)
	}{
		{name: "push deletion", merge: func() (vault.Model, error) { return mergeWebDAVPushTestModels(deleted, edited) }},
		{name: "push edit", merge: func() (vault.Model, error) { return mergeWebDAVPushTestModels(edited, deleted) }},
		{name: "pull over local deletion", merge: func() (vault.Model, error) { return mergeWebDAVPull(base, deleted, edited) }},
		{name: "deletion wins equal location stamps", merge: func() (vault.Model, error) { return mergeWebDAVPushTestModels(edited, tied) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			merged, err := test.merge()
			if err != nil {
				t.Fatalf("WebDAV merge(%s) = %v, want success", test.name, err)
			}
			var encoded bytes.Buffer
			if err := vault.SaveKDBX(&encoded, merged, password); err != nil {
				t.Fatalf("SaveKDBX(%s) = %v, want success", test.name, err)
			}
			reopened, err := vault.LoadKDBX(&encoded, password)
			if err != nil {
				t.Fatalf("LoadKDBX(%s) = %v, want success", test.name, err)
			}
			if _, err := reopened.EntryByID(id); !errors.Is(err, vault.ErrEntryNotFound) {
				t.Errorf("EntryByID(%q) after reopen error = %v, want no live entry", id, err)
			}
			if len(reopened.RecycleBin) != 1 || reopened.RecycleBin[0].ID != id {
				t.Fatalf("reopened recycle bin contains %d entries, want only %q", len(reopened.RecycleBin), id)
			}
			recycled := reopened.RecycleBin[0]
			if recycled.Notes != original.Notes || !slices.ContainsFunc(recycled.History, func(version vault.Entry) bool {
				return version.Notes == replacement.Notes && len(version.History) == 0
			}) {
				t.Errorf("reopened recycled head = %q, history count = %d, want Casino floor head and flat Service elevator history", recycled.Notes, len(recycled.History))
			}
		})
	}
}

func TestWebDAVStrongETag(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		tag  string
		want bool
	}{
		{tag: `"bellagio-v1"`, want: true},
		{tag: `"bellagio,plans"`, want: true},
		{tag: `W/"bellagio-v1"`, want: false},
		{tag: "*", want: false},
		{tag: `"bellagio-v1", "bellagio-v2"`, want: false},
		{tag: "", want: false},
	} {
		if got := isStrongWebDAVETag(tt.tag); got != tt.want {
			t.Errorf("isStrongWebDAVETag(%q) = %t, want %t", tt.tag, got, tt.want)
		}
	}
}
