package session

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestExplicitFileSyncRetainsProfilesFromBothVaults(t *testing.T) {
	t.Parallel()
	for _, direction := range []string{"pull", "push"} {
		t.Run(direction, func(t *testing.T) {
			dir := t.TempDir()
			currentPath, peerPath := filepath.Join(dir, "current.kdbx"), filepath.Join(dir, "peer.kdbx")
			key := vault.MasterKey{Password: "synthetic rehearsal"}
			ours := vault.RemoteProfile{ID: "local", Name: "Local rehearsal", Backend: vault.RemoteBackendWebDAV}
			theirs := vault.RemoteProfile{ID: "peer", Name: "Peer rehearsal", Backend: vault.RemoteBackendWebDAV}
			writeKDBXTestFile(t, currentPath, vault.Model{RemoteProfiles: []vault.RemoteProfile{ours}}, key)
			writeKDBXTestFile(t, peerPath, vault.Model{RemoteProfiles: []vault.RemoteProfile{theirs}}, key)
			var current Manager
			if err := current.Open(currentPath, key); err != nil {
				t.Fatal(err)
			}
			destination := currentPath
			if direction == "pull" {
				if err := current.SynchronizeFromLocal(peerPath); err != nil {
					t.Fatal(err)
				}
			} else {
				destination = peerPath
				if err := current.SynchronizeToLocal(peerPath); err != nil {
					t.Fatal(err)
				}
			}
			var reopened Manager
			if err := reopened.Open(destination, key); err != nil {
				t.Fatal(err)
			}
			got, err := reopened.Current()
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []vault.RemoteProfile{ours, theirs} {
				if profile, err := got.RemoteProfileByID(want.ID); profile != want || err != nil {
					t.Errorf("reopen after %s: profile %q = %v, %v; want %v", direction, want.ID, profile, err, want)
				}
			}
		})
	}
}

func TestReconcileRemoteProfileRevisions(t *testing.T) {
	t.Parallel()
	base := vault.RemoteProfile{ID: "plans", Name: "Plans"}
	local := vault.RemoteProfile{ID: base.ID, Name: "Local plans"}
	peer := vault.RemoteProfile{ID: base.ID, Name: "Peer plans"}
	another := vault.RemoteProfile{ID: "rehearsal", Name: "Rehearsal"}
	only := func(profile vault.RemoteProfile) []vault.RemoteProfile { return []vault.RemoteProfile{profile} }
	for _, tc := range []struct {
		name              string
		base, local, peer []vault.RemoteProfile
		shared            bool
		want              []vault.RemoteProfile
		conflict          bool
	}{
		{name: "preserve edit", base: only(base), local: only(local), peer: only(base), shared: true, want: only(local)},
		{name: "accept peer edit", base: only(base), local: only(base), peer: only(peer), shared: true, want: only(peer)},
		{name: "keep independent additions", local: only(local), peer: only(another), shared: true, want: []vault.RemoteProfile{another, local}},
		{name: "retain local deletion", base: only(base), peer: only(base), shared: true},
		{name: "retain peer deletion", base: only(base), local: only(base), shared: true},
		{name: "deletion versus edit", base: only(base), peer: only(peer), shared: true, conflict: true},
		{name: "both edited", base: only(base), local: only(local), peer: only(peer), shared: true, conflict: true},
		{name: "independent absence is not deletion", local: only(local), want: only(local)},
		{name: "independent disagreement", local: only(local), peer: only(peer), conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mergeRemoteProfiles(tc.base, tc.local, tc.peer, tc.shared)
			if tc.conflict {
				if !errors.Is(err, ErrRemoteProfileConflict) || got != nil {
					t.Fatalf("merge = %v, %v; want conflict and no output", got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("merge = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
