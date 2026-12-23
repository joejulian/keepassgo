package session

import (
	"errors"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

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
