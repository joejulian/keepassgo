package vault

import (
	"maps"
	"slices"
	"strings"

	"github.com/tobischo/gokeepasslib/v3"
)

func reconcileIndependentGroupTrees(base, local, peer Model, original groupPlacementInputs, display *GroupPathCollisionDisplay) (GroupMerge, error) {
	aliases := independentGroupAliases(base, local, peer, original.local, original.peer)
	if len(aliases) == 0 {
		return reconcileIndexedGroupTrees(base, local, peer, nil, original, original, display)
	}
	base = base.withGroupAliases(aliases, peer.groupRecords)
	local = local.withGroupAliases(aliases, peer.groupRecords)
	peer = peer.withGroupAliases(aliases, peer.groupRecords)
	localIDs, err := indexGroupRecords(local.groupRecords)
	if err != nil {
		return GroupMerge{}, err
	}
	peerIDs, err := indexGroupRecords(peer.groupRecords)
	if err != nil {
		return GroupMerge{}, err
	}
	return reconcileIndexedGroupTrees(base, local, peer, nil, groupPlacementInputs{local: localIDs, peer: peerIDs}, original, display)
}

// independentGroupAliases is a compatibility rule for combining independently
// created folders, not a rule for inferring identity within a vault lineage.
// Keep the peer's UUID so a pull can be repeated without rewriting the source.
func independentGroupAliases(base, local, peer Model, localIDs, peerIDs map[gokeepasslib.UUID]placedGroup) map[gokeepasslib.UUID]gokeepasslib.UUID {
	if !independentGroupLineages(local, peer, localIDs, peerIDs) {
		return nil
	}
	blocked := make(map[string]bool)
	markGroupReplacementPaths(blocked, base, local, localIDs, peerIDs)
	markGroupReplacementPaths(blocked, base, peer, peerIDs, localIDs)
	aliases := make(map[gokeepasslib.UUID]gokeepasslib.UUID)
	var localEntries, peerEntries map[[16]byte]bool
	for _, key := range slices.Sorted(maps.Keys(local.groupRecords)) {
		if blocked[key] || !canAliasGroupAt(local, peer, key, aliases) {
			continue
		}
		left, right := local.groupRecords[key].uuid, peer.groupRecords[key].uuid
		if localEntries == nil {
			localEntries, peerEntries = local.entryUUIDSet(), peer.entryUUIDSet()
		}
		if peerEntries[left] || localEntries[right] {
			continue // Do not let the alias conceal a cross-vault UUID collision.
		}
		aliases[left] = right
	}
	return aliases
}

func independentGroupLineages(local, peer Model, localIDs, peerIDs map[gokeepasslib.UUID]placedGroup) bool {
	localRoot, peerRoot := local.groupRecords[""].uuid, peer.groupRecords[""].uuid
	if isZeroUUID(localRoot) || isZeroUUID(peerRoot) || localRoot == peerRoot {
		return false
	}
	if localIDs[peerRoot].key != "" || peerIDs[localRoot].key != "" ||
		local.hasDeletion(peerRoot) || peer.hasDeletion(localRoot) {
		return false
	}
	for id := range localIDs {
		if _, shared := peerIDs[id]; shared || peer.hasDeletion(id) {
			return false
		}
	}
	for id := range peerIDs {
		if local.hasDeletion(id) {
			return false
		}
	}
	return true
}

func canAliasGroupAt(local, peer Model, key string, aliases map[gokeepasslib.UUID]gokeepasslib.UUID) bool {
	left, right := local.groupRecords[key], peer.groupRecords[key]
	if key == "" || isZeroUUID(right.uuid) {
		return false
	}
	// Lexical order visits parents before their children. A same-name
	// child is only compatible when both parents already matched.
	parent := key[:strings.LastIndexByte(key, 0)]
	if parent != "" && aliases[local.groupRecords[parent].uuid] != peer.groupRecords[parent].uuid {
		return false
	}
	return !touchesGroupAnchor(local, key) && !touchesGroupAnchor(peer, key) &&
		compatibleFolderMetadata(left.metadata, right.metadata)
}

// markGroupReplacementPaths uses a saved snapshot to rule out aliasing in
// affected branches without treating the snapshot as a synchronized revision.
func markGroupReplacementPaths(blocked map[string]bool, base, current Model, currentIDs, otherIDs map[gokeepasslib.UUID]placedGroup) {
	if !base.SharesGroupRoot(current) {
		return
	}
	for key, old := range base.groupRecords {
		other := otherIDs[old.uuid].key
		if key == "" || (current.groupRecords[key].uuid == old.uuid && other == "") {
			continue
		}
		// Mark the old and surviving paths and their ancestors, except the
		// root. Descendants cannot alias if their parent did not alias.
		for _, path := range [...]string{key, currentIDs[old.uuid].key, other} {
			for path != "" && !blocked[path] {
				blocked[path] = true
				path = path[:strings.LastIndexByte(path, 0)]
			}
		}
	}
}

func touchesGroupAnchor(model Model, key string) bool {
	for _, path := range [][]string{model.TemplatesPath, model.RecycleBinPath} {
		if len(path) == 0 {
			continue
		}
		anchor := logicalGroupKey(path[1:])
		if key == anchor || strings.HasPrefix(key, anchor+"\x00") || strings.HasPrefix(anchor, key+"\x00") {
			return true
		}
	}
	return false
}

func compatibleFolderMetadata(left, right *groupKDBXMetadata) bool {
	// A previous parent is identity evidence, and a custom icon references
	// destination-specific database metadata. Neither is portable by name.
	if left != nil && (left.previousParentGroup != nil || !isZeroUUID(left.customIconUUID)) {
		return false
	}
	return sameGroupMetadata(left, right)
}

func (m Model) withGroupAliases(aliases map[gokeepasslib.UUID]gokeepasslib.UUID, peer map[string]groupRecord) Model {
	m.groupRecords = maps.Clone(m.groupRecords)
	for key, group := range m.groupRecords {
		if id, ok := aliases[group.uuid]; ok {
			group.uuid = id
			// The peer UUID keeps its own movement clock.
			group.location = peer[key].location
			m.groupRecords[key] = group
		}
	}
	m.remapPreviousGroups(aliases)
	return m
}
