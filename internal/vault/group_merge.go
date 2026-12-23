package vault

import (
	"fmt"
	"maps"
	"slices"

	"github.com/tobischo/gokeepasslib/v3"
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
// deletion. Equal names do not prove that two groups share an identity.
func ReconcileGroupTrees(base, local, peer Model, trustBase bool) (GroupMerge, error) {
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
	baseIDs, err := sharedGroupBaseline(base, local, peer, trustBase)
	if err != nil {
		return GroupMerge{}, err
	}
	placements, records, err := chooseGroupPlacements(baseIDs, localIDs, peerIDs)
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
	return projectGroupMerge(base, local, peer, placements, records, templates, recycle)
}

func sharedGroupBaseline(base, local, peer Model, trusted bool) (map[gokeepasslib.UUID]placedGroup, error) {
	// A cache for an independent vault is not evidence of a deletion.
	root := base.groupRecords[""].uuid
	if !trusted || isZeroUUID(root) || root != local.groupRecords[""].uuid || root != peer.groupRecords[""].uuid {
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

func chooseGroupPlacements(base, local, peer map[gokeepasslib.UUID]placedGroup) (map[gokeepasslib.UUID]placedGroup, map[string]groupRecord, error) {
	ids := make(map[gokeepasslib.UUID]struct{}, len(local)+len(peer))
	for id := range local {
		ids[id] = struct{}{}
	}
	for id := range peer {
		ids[id] = struct{}{}
	}
	placements := make(map[gokeepasslib.UUID]placedGroup, len(ids))
	for id := range ids {
		winner, err := chooseGroupPlacement(base[id], local[id], peer[id])
		if err != nil {
			return nil, nil, err
		}
		if winner.key != "" {
			placements[id] = winner
		}
	}
	return resolveGroupPaths(placements)
}

func resolveGroupPaths(placements map[gokeepasslib.UUID]placedGroup) (map[gokeepasslib.UUID]placedGroup, map[string]groupRecord, error) {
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
		if _, exists := records[group.key]; exists {
			return "", fmt.Errorf("%w: different groups occupy the same path", ErrGroupIdentityConflict)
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
			} else if live {
				return nil, fmt.Errorf("%w: a deleted group still contains an entry", ErrGroupIdentityConflict)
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

func historyAtGroup(history []Entry, path []string) []Entry {
	out := slices.Clone(history)
	for i, snapshot := range out {
		out[i].Path = slices.Clone(path)
		out[i].History = historyAtGroup(snapshot.History, path)
	}
	return out
}
