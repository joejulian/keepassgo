package vault

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tobischo/gokeepasslib/v3"
)

// GroupConflictChoice selects an explicit resolution for a group collision.
type GroupConflictChoice uint8

const (
	// GroupConflictKeepBoth renames the local group and retains both identities.
	GroupConflictKeepBoth GroupConflictChoice = iota + 1
	// GroupConflictMerge is reserved for merging identities; it is not supported.
	GroupConflictMerge
)

// GroupConflictPreview describes available choices for on-device display only.
type GroupConflictPreview struct {
	Path         []string // Root-relative collision path.
	KeepBothName string   // Empty if keep-both is unavailable.
	CanMerge     bool
}

// PreviewGroupConflict validates the choices against the normalized snapshots
// used to generate display. A preview is not authorization to resolve a
// collision on different snapshots.
func PreviewGroupConflict(local, peer Model, display GroupPathCollisionDisplay) GroupConflictPreview {
	_, name, err := prepareGroupKeepBoth(local, peer, display)
	if err != nil {
		return GroupConflictPreview{}
	}
	return GroupConflictPreview{Path: slices.Clone(display.ResolvedPath), KeepBothName: name}
}

// ResolveGroupConflict stages the previewed choice without mutating either
// input. The caller must bind approval to the same snapshots, reconcile the
// staged model with the peer using the normal sync pipeline, and condition any
// write on the approved peer revision. Refusals wrap ErrGroupIdentityConflict
// and do not include paths, names, or UUIDs.
func ResolveGroupConflict(local, peer Model, display GroupPathCollisionDisplay, choice GroupConflictChoice) (Model, error) {
	switch choice {
	case GroupConflictKeepBoth:
		staged, _, err := prepareGroupKeepBoth(local, peer, display)
		return staged, err
	case GroupConflictMerge:
		// Untrusted reconciliation can select a live group from a stale
		// replica even when the other replica has a tombstone for its UUID.
		return Model{}, fmt.Errorf("a stale replica can revive a merged group: %w", ErrGroupIdentityConflict)
	default:
		return Model{}, fmt.Errorf("unknown group conflict choice: %w", ErrGroupIdentityConflict)
	}
}

func prepareGroupKeepBoth(local, peer Model, display GroupPathCollisionDisplay) (Model, string, error) {
	path := display.ResolvedPath
	if !staticCollisionAt(display, path) {
		return Model{}, "", fmt.Errorf("not a static group collision: %w", ErrGroupIdentityConflict)
	}
	key := logicalGroupKey(path)
	if !local.SharesGroupRoot(peer) || touchesGroupAnchor(local, key) || touchesGroupAnchor(peer, key) {
		return Model{}, "", fmt.Errorf("group collision crosses lineages or touches a special group: %w", ErrGroupIdentityConflict)
	}
	if err := validateKeepBothBranches(local, peer, key); err != nil {
		return Model{}, "", err
	}
	// Renaming stamps the new placement, but stale copies still have the
	// original stamp. Reconciliation requires both stamps to order a move.
	if local.groupRecords[key].location.IsZero() {
		return Model{}, "", fmt.Errorf("stale placement of the local group cannot be ordered: %w", ErrGroupIdentityConflict)
	}
	if err := validateKeepBothEntries(local, peer); err != nil {
		return Model{}, "", err
	}
	if !sameStaticGroupCollision(local, peer, path) {
		return Model{}, "", fmt.Errorf("group collision no longer matches: %w", ErrGroupIdentityConflict)
	}
	return stageKeepBoth(local, peer, path, key)
}

func sameStaticGroupCollision(local, peer Model, path []string) bool {
	var fresh GroupPathCollisionDisplay
	_, err := ReconcileGroupTreesWithDisplay(Model{}, local, peer, false, &fresh)
	var collision *GroupPathCollisionError
	return errors.As(err, &collision) && staticCollisionAt(fresh, path)
}

func stageKeepBoth(local, peer Model, path []string, key string) (Model, string, error) {
	destination := slices.Clone(path)
	oldName := path[len(path)-1]
	name := oldName + " (local)"
	for suffix := 2; ; suffix++ {
		destination[len(path)-1] = name
		k := logicalGroupKey(destination)
		if isZeroUUID(local.groupRecords[k].uuid) && isZeroUUID(peer.groupRecords[k].uuid) &&
			!touchesGroupAnchor(local, k) && !touchesGroupAnchor(peer, k) {
			break
		}
		name = fmt.Sprintf("%s (local %d)", oldName, suffix)
	}

	staged := local.Clone()
	if err := staged.RenameGroup(append([]string{keepassRoot}, path...), name); err != nil {
		return Model{}, "", fmt.Errorf("cannot rename the local group: %w", ErrGroupIdentityConflict)
	}
	tree, err := ReconcileGroupTrees(Model{}, staged, peer, false)
	if err != nil || tree.Local.ValidateGroupMerge() != nil || tree.Peer.ValidateGroupMerge() != nil {
		return Model{}, "", fmt.Errorf("renamed group does not reconcile: %w", ErrGroupIdentityConflict)
	}
	// The ordinary reconciler must retain both branches at the intended
	// paths, including empty descendant groups that carry no entries.
	to := logicalGroupKey(destination)
	if !keepsGroupBranch(local, staged, key, to) || !keepsGroupBranch(local, tree.Local, key, to) ||
		!keepsGroupBranch(peer, tree.Peer, key, key) {
		return Model{}, "", fmt.Errorf("rename would change a group identity: %w", ErrGroupIdentityConflict)
	}
	return staged, name, nil
}

func staticCollisionAt(display GroupPathCollisionDisplay, path []string) bool {
	if len(path) == 0 || !slices.Equal(display.ResolvedPath, path) {
		return false
	}
	for _, part := range path {
		if strings.ContainsRune(part, 0) {
			return false
		}
	}
	for i, group := range display.Groups {
		other := display.Groups[1-i]
		if slices.Equal(group.LocalPath, path) && len(group.PeerPath) == 0 &&
			slices.Equal(other.PeerPath, path) && len(other.LocalPath) == 0 {
			return true
		}
	}
	return false
}

// validateKeepBothBranches rejects movement or deletion evidence for either
// branch and verifies that every ancestor has the same identity and placement.
func validateKeepBothBranches(local, peer Model, key string) error {
	for _, pair := range [][2]Model{{local, peer}, {peer, local}} {
		current, other := pair[0], pair[1]
		if err := current.ValidateGroupMerge(); err != nil {
			return fmt.Errorf("vault has invalid group identities or sections: %w", ErrGroupIdentityConflict)
		}
		otherIDs, err := indexGroupRecords(other.groupRecords)
		if err != nil {
			return fmt.Errorf("vault has ambiguous group identities: %w", ErrGroupIdentityConflict)
		}
		otherEntries := other.entryUUIDSet()
		if isZeroUUID(current.groupRecords[key].uuid) {
			return fmt.Errorf("collision group is missing: %w", ErrGroupIdentityConflict)
		}
		for path, group := range current.groupRecords {
			if current.hasDeletion(group.uuid) || other.hasDeletion(group.uuid) || otherEntries[group.uuid] {
				return fmt.Errorf("group has deletion evidence or a reused UUID: %w", ErrGroupIdentityConflict)
			}
			inBranch := groupKeyWithin(path, key)
			if !inBranch && !groupKeyWithin(key, path) && path != "" {
				continue
			}
			if !validKeepBothPlacement(group, otherIDs[group.uuid], path, inBranch) {
				return fmt.Errorf("collision has ambiguous group placement or ancestry: %w", ErrGroupIdentityConflict)
			}
		}
	}
	return nil
}

func validKeepBothPlacement(group groupRecord, match placedGroup, path string, inBranch bool) bool {
	if inBranch {
		return match.key == "" && !hasPreviousGroupParent(group)
	}
	return path == "" || (match.key == path && match.location.Equal(group.location) && !hasPreviousGroupParent(group))
}

// validateKeepBothEntries checks the entire vault because the sync writes all
// collections. Histories are versions of live entries, not separate objects.
func validateKeepBothEntries(local, peer Model) error {
	type entryPlacement struct {
		id         string
		collection groupCollection
		snapshot   int
	}
	seen := make(map[gokeepasslib.UUID]entryPlacement)
	snapshots := [2]Model{local, peer}
	for side, model := range snapshots {
		other := snapshots[1-side]
		for collection, entries := range [...][]Entry{
			groupCollectionEntries:    model.Entries,
			groupCollectionTemplates:  model.Templates,
			groupCollectionRecycleBin: model.RecycleBin,
		} {
			for _, entry := range entries {
				if entry.ID == "" {
					return fmt.Errorf("entry is missing its identity: %w", ErrGroupIdentityConflict)
				}
				uuid := uuidForEntryID(entry.ID)
				if other.hasDeletion(uuid) {
					return fmt.Errorf("live entry conflicts with deletion evidence: %w", ErrGroupIdentityConflict)
				}
				placement := entryPlacement{id: entry.ID, collection: groupCollection(collection), snapshot: side}
				if prior, exists := seen[uuid]; exists &&
					(prior.snapshot == side || prior.collection != placement.collection || prior.id != placement.id) {
					return fmt.Errorf("entry UUID has ambiguous ownership: %w", ErrGroupIdentityConflict)
				}
				seen[uuid] = placement
			}
		}
	}
	return nil
}

func keepsGroupBranch(source, target Model, from, to string) bool {
	for path, record := range source.groupRecords {
		if groupKeyWithin(path, from) && target.groupRecords[to+path[len(from):]].uuid != record.uuid {
			return false
		}
	}
	return true
}

func groupKeyWithin(key, parent string) bool {
	return key == parent || strings.HasPrefix(key, parent+"\x00")
}

func hasPreviousGroupParent(group groupRecord) bool {
	return group.metadata != nil && group.metadata.previousParentGroup != nil &&
		!isZeroUUID(*group.metadata.previousParentGroup)
}
