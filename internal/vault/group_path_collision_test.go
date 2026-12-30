package vault

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
)

func TestGroupPathCollisionReportsConvergenceAfterParentMove(t *testing.T) {
	root, parent := gokeepasslib.NewUUID(), gokeepasslib.NewUUID()
	danny, rusty := gokeepasslib.NewUUID(), gokeepasslib.NewUUID()
	old, moved := []string{"Bellagio Rehearsal"}, []string{"Bellagio Loading Dock"}
	localPath, peerPath := append(slices.Clone(old), "Crew"), append(slices.Clone(moved), "Crew")
	earlier := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	local := Model{groupRecords: map[string]groupRecord{
		"":                         {uuid: root},
		logicalGroupKey(old):       {uuid: parent, location: earlier},
		logicalGroupKey(localPath): {uuid: danny},
	}}
	peer := Model{groupRecords: map[string]groupRecord{
		"":                        {uuid: root},
		logicalGroupKey(moved):    {uuid: parent, location: earlier.Add(time.Hour)},
		logicalGroupKey(peerPath): {uuid: rusty},
	}}
	var gotDisplay GroupPathCollisionDisplay
	_, err := ReconcileGroupTreesWithDisplay(Model{}, local, peer, false, &gotDisplay)
	var collision *GroupPathCollisionError
	if !errors.As(err, &collision) || !errors.Is(err, ErrGroupIdentityConflict) {
		t.Fatalf("ReconcileGroupTreesWithDisplay(parent move collision) = %v, want typed group identity conflict", err)
	}
	want := [2]GroupCollisionIdentity{
		{Local: GroupInputAtDifferentPath, Peer: GroupInputAbsent},
		{Local: GroupInputAbsent, Peer: GroupInputAtResolvedPath},
	}
	if collision.SharedInputPath || collision.Groups != want {
		t.Errorf("ReconcileGroupTreesWithDisplay(parent move collision) = %+v, want distinct input paths and groups %+v", collision, want)
	}
	if !slices.Equal(gotDisplay.ResolvedPath, peerPath) ||
		!slices.Equal(gotDisplay.Groups[0].LocalPath, localPath) ||
		!slices.Equal(gotDisplay.Groups[1].PeerPath, peerPath) ||
		gotDisplay.Groups[0].PeerPath != nil || gotDisplay.Groups[1].LocalPath != nil {
		t.Errorf("ReconcileGroupTreesWithDisplay(parent move collision) display = %+v, want resolved %q, local-only %q and peer-only %q",
			gotDisplay, peerPath, localPath, peerPath)
	}
	_, ordinary := ReconcileGroupTrees(Model{}, local, peer, false)
	if want := ErrGroupIdentityConflict.Error() + ": different groups occupy the same path"; ordinary == nil || ordinary.Error() != want {
		t.Errorf("ReconcileGroupTrees(parent move collision) = %v, want legacy message %q", ordinary, want)
	}
}
