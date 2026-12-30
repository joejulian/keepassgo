package vault

import "github.com/tobischo/gokeepasslib/v3"

// GroupInputPath describes one identity's input path without exposing it.
type GroupInputPath uint8

const (
	GroupInputAbsent GroupInputPath = iota
	GroupInputAtResolvedPath
	GroupInputAtDifferentPath
)

// GroupCollisionIdentity describes where one of the two identities existed.
type GroupCollisionIdentity struct {
	Local, Peer   GroupInputPath
	SameInputPath bool
}

// GroupPathCollisionError describes two distinct identities resolving to one
// path. It contains no identifiers or paths, even when inspected directly.
type GroupPathCollisionError struct {
	Groups          [2]GroupCollisionIdentity
	SharedInputPath bool
}

func (*GroupPathCollisionError) Error() string {
	return ErrGroupIdentityConflict.Error() + ": different groups occupy the same path"
}

func (*GroupPathCollisionError) Unwrap() error { return ErrGroupIdentityConflict }

// GroupPathCollisionDisplay contains sensitive, root-relative paths for
// on-device display only. Its two groups are in the same order as the error.
type GroupPathCollisionDisplay struct {
	ResolvedPath []string
	Groups       [2]struct{ LocalPath, PeerPath []string }
}

// ReconcileGroupTreesWithDisplay runs ordinary reconciliation and writes
// sensitive display details separately, only for a resolved-path collision.
func ReconcileGroupTreesWithDisplay(base, local, peer Model, trustBase bool, display *GroupPathCollisionDisplay) (GroupMerge, error) {
	if display != nil {
		*display = GroupPathCollisionDisplay{}
	}
	return reconcileGroupTrees(base, local, peer, trustBase, display)
}

func describeGroupPathCollision(a, b gokeepasslib.UUID, resolved string, inputs groupPlacementInputs, display *GroupPathCollisionDisplay) error {
	type inputPaths struct{ local, peer string }
	paths := [2]inputPaths{
		{inputs.local[a].key, inputs.peer[a].key},
		{inputs.local[b].key, inputs.peer[b].key},
	}
	err := &GroupPathCollisionError{
		SharedInputPath: equalGroupInputPaths(paths[0].local, paths[1].peer) ||
			equalGroupInputPaths(paths[1].local, paths[0].peer),
	}
	for i, path := range paths {
		err.Groups[i] = GroupCollisionIdentity{
			Local:         groupInputPath(path.local, resolved),
			Peer:          groupInputPath(path.peer, resolved),
			SameInputPath: equalGroupInputPaths(path.local, path.peer),
		}
	}
	// Number the groups by redacted evidence, not by UUID, path or map
	// iteration order whenever their shareable descriptions differ.
	if groupCollisionOrder(err.Groups[1]) < groupCollisionOrder(err.Groups[0]) {
		err.Groups[0], err.Groups[1] = err.Groups[1], err.Groups[0]
		paths[0], paths[1] = paths[1], paths[0]
	}
	if display != nil {
		display.ResolvedPath = logicalGroupPath(resolved)
		for i, path := range paths {
			display.Groups[i].LocalPath = logicalGroupPath(path.local)
			display.Groups[i].PeerPath = logicalGroupPath(path.peer)
		}
	}
	return err
}

func equalGroupInputPaths(a, b string) bool { return a != "" && a == b }

func groupInputPath(input, resolved string) GroupInputPath {
	switch input {
	case "":
		return GroupInputAbsent
	case resolved:
		return GroupInputAtResolvedPath
	default:
		return GroupInputAtDifferentPath
	}
}

func groupCollisionOrder(identity GroupCollisionIdentity) int {
	// Prefer locally present identities, then the remaining redacted facts.
	rank := func(path GroupInputPath) int {
		if path == GroupInputAbsent {
			return 2
		}
		return int(path) - 1
	}
	order := 6*rank(identity.Local) + 2*rank(identity.Peer)
	if identity.SameInputPath {
		order++
	}
	return order
}
