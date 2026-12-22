package session

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
)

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
			merged, err := mergeWebDAVPush(local, vault.Model{Entries: []vault.Entry{tt.remote}})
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
	merged, err := mergeWebDAVPush(local, remote)
	if err != nil {
		t.Fatalf("mergeWebDAVPush(moved group, remote edit) = %v, want success", err)
	}
	entry := merged.Entries[0]
	wantPath := []string{"keepass", "Crew", "Escape"}
	if entry.Notes != updated.Notes || !slices.Equal(entry.Path, wantPath) {
		t.Errorf("mergeWebDAVPush(moved group, remote edit) notes/path = %q/%q, want %q/%q", entry.Notes, entry.Path, updated.Notes, wantPath)
	}
	local.Entries[0].LocationChangedAt = original.LocationChangedAt
	if _, err := mergeWebDAVPush(local, remote); !errors.Is(err, ErrRemoteEntryLocationConflict) {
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
	}}}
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
	merged, err := mergeWebDAVPush(peer, reopened)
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
	base := vault.Model{Entries: []vault.Entry{{
		ID: id, Notes: "Casino floor",
		History: []vault.Entry{{ID: "roof-history", Notes: "Roof"}},
	}}}
	local, remote := base.Clone(), base.Clone()
	if err := local.RestoreEntryVersion(id, 0); err != nil {
		t.Fatalf("RestoreEntryVersion(%q, 0) = %v, want success", id, err)
	}
	edited := remote.Entries[0]
	edited.Notes = "Loading dock"
	remote.UpsertEntry(edited)
	merged, err := mergeWebDAVPush(local, remote)
	if err != nil {
		t.Fatalf("mergeWebDAVPush(B[A,B], C[A,B]) = %v, want success", err)
	}
	entry, err := merged.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(%q) = %v, want an active entry", id, err)
	}
	if entry.Notes != "Roof" || !slices.ContainsFunc(entry.History, func(version vault.Entry) bool {
		return version.Notes == edited.Notes
	}) {
		t.Errorf("mergeWebDAVPush(B[A,B], C[A,B]) head = %q, history count = %d, want restored Roof head and Loading dock in history", entry.Notes, len(entry.History))
	}
}

func TestWebDAVPreservesLocalProfileEdits(t *testing.T) {
	t.Parallel()
	old := vault.RemoteProfile{ID: "bellagio", Name: "Bellagio plans", Backend: vault.RemoteBackendWebDAV, BaseURL: "https://example.invalid", Path: "older-plans.kdbx"}
	edited := old
	edited.Name, edited.Path = "Bellagio rehearsal", "rehearsal-plans.kdbx"
	remoteOnly := vault.RemoteProfile{ID: "mirage", Name: "Mirage plans", Backend: vault.RemoteBackendWebDAV, BaseURL: "https://example.invalid", Path: "mirage-plans.kdbx"}
	local := vault.Model{RemoteProfiles: []vault.RemoteProfile{edited}}
	remote := vault.Model{RemoteProfiles: []vault.RemoteProfile{old, remoteOnly}}
	for _, test := range []struct {
		name  string
		merge func(vault.Model, vault.Model) (vault.Model, error)
	}{
		{name: "push", merge: mergeWebDAVPush},
		{name: "pull", merge: func(local, remote vault.Model) (vault.Model, error) {
			return mergeWebDAVPull(local, local, remote)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			merged, err := test.merge(local, remote)
			if err != nil {
				t.Fatalf("WebDAV %s(edited profile, stale peer) = %v, want success", test.name, err)
			}
			for _, want := range []vault.RemoteProfile{edited, remoteOnly} {
				got, err := merged.RemoteProfileByID(want.ID)
				if err != nil || got != want {
					t.Errorf("RemoteProfileByID(%q) = (%+v, %v), want %+v", want.ID, got, err, want)
				}
			}
			if remote.RemoteProfiles[0] != old {
				t.Error("WebDAV merge modified the input peer profile, want unchanged")
			}
		})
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
		{name: "push deletion", merge: func() (vault.Model, error) { return mergeWebDAVPush(deleted, edited) }},
		{name: "push edit", merge: func() (vault.Model, error) { return mergeWebDAVPush(edited, deleted) }},
		{name: "pull over local deletion", merge: func() (vault.Model, error) { return mergeWebDAVPull(base, deleted, edited) }},
		{name: "deletion wins equal location stamps", merge: func() (vault.Model, error) { return mergeWebDAVPush(edited, tied) }},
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
