package vault

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

// GroupMerge contains the same resolved group hierarchy projected into each
// vault's entry model. Each destination retains its own database root.
type GroupMerge struct {
	Base, Local, Peer Model
}

type placedGroup struct {
	groupRecord
	key    string
	parent gokeepasslib.UUID
	name   string
}

type groupAnchor struct {
	key     string
	present bool
}

// ReconcileGroupTrees resolves group placements before any entry merge or
// write. Only a baseline known to come from the same source can prove a
// deletion. Explicit merges of independent vaults may share a logical
// folder when its placement and metadata agree and there is no known lineage.
func ReconcileGroupTrees(base, local, peer Model, trustBase bool) (GroupMerge, error) {
	return reconcileGroupTrees(base, local, peer, trustBase, nil)
}

func reconcileGroupTrees(base, local, peer Model, trustBase bool, display *GroupPathCollisionDisplay) (GroupMerge, error) {
	if local.groupRecords == nil && peer.groupRecords == nil {
		return GroupMerge{Base: base, Local: local, Peer: peer}, nil
	}
	if untrackedGroupTree(local) || untrackedGroupTree(peer) {
		return GroupMerge{}, fmt.Errorf("%w: a populated vault has no group identities", ErrGroupIdentityConflict)
	}
	localIDs, err := indexGroupRecords(local.groupRecords)
	if err != nil {
		return GroupMerge{}, err
	}
	peerIDs, err := indexGroupRecords(peer.groupRecords)
	if err != nil {
		return GroupMerge{}, err
	}
	inputs := groupPlacementInputs{local: localIDs, peer: peerIDs}
	if !trustBase {
		return reconcileIndependentGroupTrees(base, local, peer, inputs, display)
	}
	baseIDs, err := sharedGroupBaseline(base, local, peer)
	if err != nil {
		return GroupMerge{}, err
	}
	return reconcileIndexedGroupTrees(base, local, peer, baseIDs, inputs, inputs, display)
}

type groupPlacementInputs struct {
	local, peer map[gokeepasslib.UUID]placedGroup
}

func reconcileIndexedGroupTrees(base, local, peer Model, baseIDs map[gokeepasslib.UUID]placedGroup, inputs, original groupPlacementInputs, display *GroupPathCollisionDisplay) (GroupMerge, error) {
	chosen, err := chooseGroupPlacements(baseIDs, inputs.local, inputs.peer)
	if err != nil {
		return GroupMerge{}, err
	}
	placements, records, err := resolveGroupPaths(chosen, original, display)
	if err != nil {
		return GroupMerge{}, err
	}
	templates, err := chooseGroupAnchor(local, peer, groupCollectionTemplates, placements)
	if err != nil {
		return GroupMerge{}, err
	}
	recycle, err := chooseGroupAnchor(local, peer, groupCollectionRecycleBin, placements)
	if err != nil {
		return GroupMerge{}, err
	}
	if templates.overlaps(recycle) {
		return GroupMerge{}, fmt.Errorf("%w: overlapping templates and recycle bin", ErrGroupIdentityConflict)
	}
	tree, err := projectGroupMerge(base, local, peer, placements, records, templates, recycle)
	if err != nil {
		return GroupMerge{}, err
	}
	return reconcileGroupRoot(tree, base, local, peer, baseIDs != nil)
}

func reconcileGroupRoot(tree GroupMerge, base, local, peer Model, trusted bool) (GroupMerge, error) {
	left, right := local.groupRecords[""], peer.groupRecords[""]
	if isZeroUUID(left.uuid) || left.uuid != right.uuid {
		return tree, nil // An independent destination retains its own root metadata.
	}
	original := placedGroup{}
	if trusted {
		original = placedGroup{groupRecord: base.groupRecords[""], key: "root"}
	}
	metadata, err := reconcileGroupMetadata(original, left.metadata, right.metadata)
	if err != nil {
		return GroupMerge{}, err
	}
	left.metadata, right.metadata = metadata, metadata
	tree.Local.groupRecords[""], tree.Peer.groupRecords[""] = left, right
	return tree, nil
}

func sharedGroupBaseline(base, local, peer Model) (map[gokeepasslib.UUID]placedGroup, error) {
	// A cache for an independent vault is not evidence of a deletion.
	root := base.groupRecords[""].uuid
	if isZeroUUID(root) || root != local.groupRecords[""].uuid || root != peer.groupRecords[""].uuid {
		return nil, nil
	}
	return indexGroupRecords(base.groupRecords)
}

func (a groupAnchor) overlaps(b groupAnchor) bool {
	p, q := logicalGroupPath(a.key), logicalGroupPath(b.key)
	return a.present && b.present && (hasPathPrefix(p, q) || hasPathPrefix(q, p))
}

func untrackedGroupTree(m Model) bool {
	return m.groupRecords == nil && (len(m.Groups) != 0 || len(m.Entries) != 0 || len(m.Templates) != 0 || len(m.RecycleBin) != 0)
}

func indexGroupRecords(records map[string]groupRecord) (map[gokeepasslib.UUID]placedGroup, error) {
	byID := make(map[gokeepasslib.UUID]placedGroup, len(records))
	for key, record := range records {
		if key == "" {
			continue // The database root represents the destination, not a child group.
		}
		if _, exists := byID[record.uuid]; exists || isZeroUUID(record.uuid) || record.uuid == records[""].uuid {
			return nil, fmt.Errorf("%w: missing or duplicate group UUID", ErrGroupIdentityConflict)
		}
		path := logicalGroupPath(key)
		var parent gokeepasslib.UUID
		if len(path) > 1 {
			parent = records[logicalGroupKey(path[:len(path)-1])].uuid
			if isZeroUUID(parent) {
				return nil, fmt.Errorf("%w: a group has no identified parent", ErrGroupIdentityConflict)
			}
		}
		byID[record.uuid] = placedGroup{groupRecord: record, key: key, parent: parent, name: path[len(path)-1]}
	}
	return byID, nil
}

func chooseGroupPlacements(base, local, peer map[gokeepasslib.UUID]placedGroup) (map[gokeepasslib.UUID]placedGroup, error) {
	ids := make(map[gokeepasslib.UUID]struct{}, len(local)+len(peer))
	for id := range local {
		ids[id] = struct{}{}
	}
	for id := range peer {
		ids[id] = struct{}{}
	}
	placements := make(map[gokeepasslib.UUID]placedGroup, len(ids))
	for id := range ids {
		winner, err := reconcileGroupRecord(base[id], local[id], peer[id])
		if err != nil {
			return nil, err
		}
		if winner.key != "" {
			placements[id] = winner
		}
	}
	return placements, nil
}

func reconcileGroupRecord(base, local, peer placedGroup) (placedGroup, error) {
	winner, err := chooseGroupPlacement(base, local, peer)
	if err != nil || winner.key == "" || local.key == "" || peer.key == "" {
		return winner, err
	}
	winner.metadata, err = reconcileGroupMetadata(base, local.metadata, peer.metadata)
	return winner, err
}

func reconcileGroupMetadata(base placedGroup, local, peer *groupKDBXMetadata) (*groupKDBXMetadata, error) {
	switch {
	case sameGroupMetadata(local, peer):
		return local, nil
	case base.key != "" && sameGroupMetadata(base.metadata, local):
		return peer, nil
	case base.key != "" && sameGroupMetadata(base.metadata, peer):
		return local, nil
	default:
		return nil, fmt.Errorf("%w: group metadata differs without an unchanged revision", ErrGroupIdentityConflict)
	}
}

func sameGroupMetadata(left, right *groupKDBXMetadata) bool {
	defaults := groupKDBXMetadata{enableAutoType: w.NewNullableBoolWrapper(true), enableSearching: w.NewNullableBoolWrapper(true)}
	l, r := defaults, defaults
	if left != nil {
		l = *left
	}
	if right != nil {
		r = *right
	}
	lData, rData := l.customData, r.customData
	l.customData, r.customData = nil, nil
	return reflect.DeepEqual(l, r) && slices.EqualFunc(lData, rData, func(a, b gokeepasslib.CustomData) bool {
		return a.Key == b.Key && a.Value == b.Value &&
			wrappedTime(a.LastModificationTime).Equal(wrappedTime(b.LastModificationTime))
	})
}

func resolveGroupPaths(placements map[gokeepasslib.UUID]placedGroup, original groupPlacementInputs, display *GroupPathCollisionDisplay) (map[gokeepasslib.UUID]placedGroup, map[string]groupRecord, error) {
	resolved := make(map[gokeepasslib.UUID]placedGroup, len(placements))
	visiting := make(map[gokeepasslib.UUID]bool)
	records := make(map[string]groupRecord, len(placements))
	var resolve func(gokeepasslib.UUID) (string, error)
	resolve = func(id gokeepasslib.UUID) (string, error) {
		if group, ok := resolved[id]; ok {
			return group.key, nil
		}
		group, exists := placements[id]
		if !exists || visiting[id] {
			return "", fmt.Errorf("%w: group moves form a cycle or leave a missing parent", ErrGroupIdentityConflict)
		}
		visiting[id] = true
		var parent string
		if !isZeroUUID(group.parent) {
			var err error
			parent, err = resolve(group.parent)
			if err != nil {
				return "", err
			}
		}
		group.key = parent + "\x00" + group.name
		if other, exists := records[group.key]; exists {
			return "", describeGroupPathCollision(other.uuid, id, group.key, original, display)
		}
		resolved[id], records[group.key] = group, group.groupRecord
		delete(visiting, id)
		return group.key, nil
	}
	for id := range placements {
		if _, err := resolve(id); err != nil {
			return nil, nil, err
		}
	}
	return resolved, records, nil
}

func (a placedGroup) samePlacement(b placedGroup) bool {
	return a.parent == b.parent && a.name == b.name
}

func chooseGroupPlacement(base, local, peer placedGroup) (placedGroup, error) {
	if local.key == "" || peer.key == "" {
		existing := local
		if existing.key == "" {
			existing = peer
		}
		if base.key == "" {
			return existing, nil
		}
		if !existing.samePlacement(base) || existing.location.After(base.location) {
			return placedGroup{}, fmt.Errorf("%w: group deletion conflicts with a move", ErrGroupIdentityConflict)
		}
		if !sameGroupMetadata(existing.metadata, base.metadata) {
			return placedGroup{}, fmt.Errorf("%w: group deletion conflicts with a metadata edit", ErrGroupIdentityConflict)
		}
		return placedGroup{}, nil
	}
	if local.samePlacement(peer) {
		if local.location.After(peer.location) {
			return local, nil
		}
		return peer, nil
	}
	if local.location.IsZero() || peer.location.IsZero() || local.location.Equal(peer.location) {
		return placedGroup{}, fmt.Errorf("%w: no newer location for a moved group", ErrGroupIdentityConflict)
	}
	if local.location.After(peer.location) {
		return local, nil
	}
	return peer, nil
}

func (m Model) anchorID(section groupCollection) gokeepasslib.UUID {
	path, name := m.TemplatesPath, templatesRoot
	if section == groupCollectionRecycleBin {
		path, name = m.RecycleBinPath, recycleBinRoot
	}
	if len(path) == 0 || m.groupRecords == nil {
		return gokeepasslib.UUID{}
	}
	physical := specialPersistencePath(path, m.RootGroupName, name)
	return m.groupRecords[logicalGroupKey(physical[1:])].uuid
}

func chooseGroupAnchor(local, peer Model, section groupCollection, placements map[gokeepasslib.UUID]placedGroup) (groupAnchor, error) {
	l, r := local.anchorID(section), peer.anchorID(section)
	if isZeroUUID(r) {
		r = l
	}
	if !isZeroUUID(l) && l != r {
		return groupAnchor{}, fmt.Errorf("%w: different special group identities", ErrGroupIdentityConflict)
	}
	if isZeroUUID(r) {
		return groupAnchor{}, nil
	}
	placement, ok := placements[r]
	if !ok {
		return groupAnchor{}, fmt.Errorf("%w: the special group is missing", ErrGroupIdentityConflict)
	}
	return groupAnchor{key: placement.key, present: true}, nil
}

func projectGroupMerge(base, local, peer Model, placements map[gokeepasslib.UUID]placedGroup, records map[string]groupRecord, templates, recycle groupAnchor) (GroupMerge, error) {
	l, err := projectGroupModel(local, peer, placements, records, templates, recycle, true)
	if err != nil {
		return GroupMerge{}, err
	}
	p, err := projectGroupModel(peer, local, placements, records, templates, recycle, true)
	if err != nil {
		return GroupMerge{}, err
	}
	deleted := mergeDeletedObjects(local.deletedObjects, peer.deletedObjects)
	l.deletedObjects, p.deletedObjects = deleted, deleted
	b, err := projectGroupModel(base, local, placements, records, templates, recycle, false)
	if err != nil {
		return GroupMerge{}, err
	}
	return GroupMerge{Base: b, Local: l, Peer: p}, nil
}

func projectGroupModel(source, fallback Model, placements map[gokeepasslib.UUID]placedGroup, records map[string]groupRecord, templates, recycle groupAnchor, live bool) (Model, error) {
	if !live && source.groupRecords == nil {
		return source, nil
	}
	out := source
	if !out.HasGroupRoot() {
		out.RootGroupName = fallback.RootGroupName
	}
	out.groupRecords = maps.Clone(records)
	root, ok := source.groupRecords[""]
	if !ok {
		root = fallback.groupRecords[""]
	}
	out.groupRecords[""] = root
	out.TemplatesPath, out.RecycleBinPath = templates.storagePath(), recycle.storagePath()
	out.Groups = [][]string{{keepassRoot}}
	for _, key := range slices.Sorted(maps.Keys(records)) {
		out.Groups = append(out.Groups, groupViewPath(key, templates, recycle))
	}
	var err error
	if out.Entries, err = projectGroupEntries(source, source.Entries, groupCollectionEntries, placements, templates, recycle, live); err != nil {
		return Model{}, err
	}
	if out.Templates, err = projectGroupEntries(source, source.Templates, groupCollectionTemplates, placements, templates, recycle, live); err != nil {
		return Model{}, err
	}
	if out.RecycleBin, err = projectGroupEntries(source, source.RecycleBin, groupCollectionRecycleBin, placements, templates, recycle, live); err != nil {
		return Model{}, err
	}
	return out, nil
}

func (a groupAnchor) storagePath() []string {
	if !a.present {
		return nil
	}
	return append([]string{keepassRoot}, logicalGroupPath(a.key)...)
}

func groupViewPath(key string, templates, recycle groupAnchor) []string {
	path := logicalGroupPath(key)
	if templatePath := logicalGroupPath(templates.key); templates.present && hasPathPrefix(path, templatePath) {
		return append([]string{templatesRoot}, path[len(templatePath):]...)
	}
	if recyclePath := logicalGroupPath(recycle.key); recycle.present && hasPathPrefix(path, recyclePath) {
		return append([]string{recycleBinRoot}, path[len(recyclePath):]...)
	}
	return append([]string{keepassRoot}, path...)
}

func projectGroupEntries(source Model, entries []Entry, section groupCollection, placements map[gokeepasslib.UUID]placedGroup, templates, recycle groupAnchor, live bool) ([]Entry, error) {
	out := slices.Clone(entries)
	for i, entry := range out {
		key := logicalGroupKey(source.entryGroupPath(entry.Path, section)[1:])
		if old, ok := source.groupRecords[key]; ok && key != "" {
			if picked, exists := placements[old.uuid]; exists {
				key = picked.key
			} else {
				// Keep the unresolved identity distinct from any replacement
				// at its former path, until the entry merge picks a location.
				pending := pendingGroupPath(section, old.uuid)
				out[i].Path = pending
				out[i].History = historyAtGroup(entry.History, pending)
				continue
			}
		}
		path := groupViewPath(key, templates, recycle)
		projected := groupCollectionEntries
		switch path[0] {
		case templatesRoot:
			projected = groupCollectionTemplates
		case recycleBinRoot:
			projected = groupCollectionRecycleBin
		}
		if live && projected != section {
			return nil, fmt.Errorf("%w: an entry changed vault sections during group reconciliation", ErrGroupIdentityConflict)
		}
		if path[0] == recycleBinRoot {
			path[0] = keepassRoot // Recycle entries are stored relative to the root.
		}
		out[i].Path = path
		// KDBX histories live inside their entry, not in separately placed
		// groups. A group move must not look like a history edit during sync.
		out[i].History = historyAtGroup(entry.History, path)
	}
	return out, nil
}

func pendingGroupPath(section groupCollection, id gokeepasslib.UUID) []string {
	root := keepassRoot
	if section == groupCollectionTemplates {
		root = templatesRoot
	}
	return []string{root, "\x00" + marshalUUID(id)}
}

// FinishGroupMerge validates the resolved placements and normalizes history
// paths to their surviving entry. A KDBX history has no placement of its own.
func (m Model) FinishGroupMerge() (Model, error) {
	if err := m.ValidateGroupMerge(); err != nil {
		return Model{}, err
	}
	if m.groupRecords != nil {
		m.Entries = settleGroupHistory(m.Entries)
		m.Templates = settleGroupHistory(m.Templates)
		m.RecycleBin = settleGroupHistory(m.RecycleBin)
	}
	return m, nil
}

func settleGroupHistory(entries []Entry) []Entry {
	out := slices.Clone(entries)
	for i, entry := range out {
		out[i].History = historyAtGroup(entry.History, entry.Path)
	}
	return out
}

// ValidateGroupMerge checks the surviving entry locations after entry merge,
// before any serialization, migration repair, or write.
func (m Model) ValidateGroupMerge() error {
	for _, entries := range [...][]Entry{m.Entries, m.Templates, m.RecycleBin} {
		for _, entry := range entries {
			for _, segment := range entry.Path {
				if strings.ContainsRune(segment, 0) {
					return fmt.Errorf("%w: an entry still belongs to a deleted group", ErrGroupIdentityConflict)
				}
			}
		}
	}
	used := m.entryUUIDSet()
	for _, group := range m.groupRecords {
		if isZeroUUID(group.uuid) || used[group.uuid] {
			return fmt.Errorf("%w: merged group UUID collides with another record", ErrGroupIdentityConflict)
		}
		used[group.uuid] = true
	}
	return m.validateKDBXGroupSections(persistenceRootName(m))
}

func historyAtGroup(history []Entry, path []string) []Entry {
	out := slices.Clone(history)
	for i, snapshot := range out {
		out[i].Path = slices.Clone(path)
		out[i].History = historyAtGroup(snapshot.History, path)
	}
	return out
}
