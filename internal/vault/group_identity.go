package vault

import (
	"fmt"
	"maps"
	"slices"

	"github.com/tobischo/gokeepasslib/v3"
)

// groupIdentityEdit overrides a path in the opened KDBX config for local
// group edits. It either points to the original immutable record or reserves a
// fresh identity (including for vacated paths that might be recreated).
type groupIdentityEdit struct {
	freshUUID    gokeepasslib.UUID
	sourceUUID   gokeepasslib.UUID
	previousUUID gokeepasslib.UUID
	metadata     *groupKDBXMetadata
}

// MergeGroupPathEdits carries the winning path's identity change through the
// existing path-based group merge. It does not change which paths win.
func (m *Model) MergeGroupPathEdits(primary, secondary Model) {
	edits := maps.Clone(secondary.groupIdentityEdits)
	if len(primary.groupIdentityEdits) != 0 {
		if edits == nil {
			edits = make(map[string]groupIdentityEdit)
		}
		maps.Copy(edits, primary.groupIdentityEdits)
	}
	m.groupIdentityEdits = edits
}

func (m Model) freshGroupIdentity(key string) groupIdentityEdit {
	return groupIdentityEdit{freshUUID: gokeepasslib.NewUUID(), previousUUID: m.loadedGroupUUIDs[key]}
}

// persistedGroupPath is independent of the session's normalization of the
// visible root and the synthetic template/recycle paths.
func (m Model) persistedGroupPath(path []string) []string {
	root := m.RootGroupName
	if root == "" {
		return path
	}
	return groupPersistencePath(path, root,
		specialPersistencePath(m.TemplatesPath, root, templatesRoot),
		specialPersistencePath(m.RecycleBinPath, root, recycleBinRoot))
}

func (m Model) groupEditPath(path []string) []string {
	if m.RootGroupName == "" {
		return path
	}
	canonical := m.persistedGroupPath(path)
	for _, group := range m.Groups {
		if slices.Equal(m.persistedGroupPath(group), canonical) {
			return group
		}
	}
	return path
}

func (m Model) groupEditSection(path []string) groupCollection {
	if len(path) == 0 || path[0] == m.RootGroupName {
		return groupCollectionEntries
	}
	switch path[0] {
	case templatesRoot:
		return groupCollectionTemplates
	case recycleBinRoot:
		return groupCollectionRecycleBin
	default:
		return groupCollectionEntries
	}
}

func (m Model) isGroupAnchor(path []string) bool {
	return m.RootGroupName != "" && len(path) == 1 &&
		(path[0] == m.RootGroupName || path[0] == keepassRoot || m.groupEditSection(path) != groupCollectionEntries)
}

func (m Model) hasGroupDescendant(path []string) bool {
	for _, group := range m.Groups {
		canonical := m.persistedGroupPath(group)
		if len(canonical) > len(path) && hasPathPrefix(canonical, path) {
			return true
		}
	}
	return false
}

func (m Model) groupPathInUse(path []string) bool {
	for _, group := range m.Groups {
		if hasPathPrefix(m.persistedGroupPath(group), path) {
			return true
		}
	}
	return m.groupHasEntries(path)
}

func (m Model) groupHasEntries(path []string) bool {
	for _, entry := range m.Entries {
		entryPath := entry.Path
		if m.RootGroupName != "" {
			entryPath = regularPersistencePath(entryPath, m.RootGroupName)
		}
		if hasPathPrefix(entryPath, path) {
			return true
		}
	}
	for _, entry := range m.Templates {
		alias := append([]string{templatesRoot}, templateRelativePath(entry.Path)...)
		if hasPathPrefix(m.persistedGroupPath(alias), path) {
			return true
		}
	}
	for _, entry := range m.RecycleBin {
		alias := append([]string{recycleBinRoot}, recycleRelativePath(entry.Path, m.RootGroupName)...)
		if hasPathPrefix(m.persistedGroupPath(alias), path) {
			return true
		}
	}
	return false
}

func (m *Model) repathRecycleEntries(path, newPath []string) {
	// Recycle entries have root-relative storage paths, but their groups
	// are edited in the synthetic recycle tree.
	out := slices.Clone(m.RecycleBin)
	for i, entry := range out {
		alias := append([]string{recycleBinRoot}, recycleRelativePath(entry.Path, m.RootGroupName)...)
		if !hasPathPrefix(alias, path) {
			continue
		}
		root := m.RootGroupName
		if len(entry.Path) != 0 && (entry.Path[0] == keepassRoot || entry.Path[0] == recycleBinRoot) {
			root = entry.Path[0]
		}
		out[i].Path = append([]string{root}, newPath[1:]...)
		out[i].Path = append(out[i].Path, alias[len(path):]...)
		out[i].LocationChangedAt = nextLocationChanged(entry.LocationChangedAt)
	}
	m.RecycleBin = out
}

func (m *Model) copyGroupIdentityEdits() map[string]groupIdentityEdit {
	edits := maps.Clone(m.groupIdentityEdits)
	if edits == nil {
		edits = make(map[string]groupIdentityEdit)
	}
	return edits
}

func (m *Model) recordGroupRepath(path, newPath []string) {
	if m.RootGroupName == "" {
		return
	}
	from, to := m.persistedGroupPath(path), m.persistedGroupPath(newPath)
	edits := m.copyGroupIdentityEdits()
	// Test each group's persisted path. Special groups can have an unchanged
	// synthetic model path while their physical ancestor moves.
	for _, group := range append([][]string{path}, m.Groups...) {
		oldPath := m.persistedGroupPath(group)
		if !hasPathPrefix(oldPath, from) {
			continue
		}
		oldKey := groupPathKey(oldPath)
		identity, ok := m.groupIdentityEdits[oldKey]
		if !ok {
			identity.sourceUUID = m.loadedGroupUUIDs[oldKey]
			if metadata, exists := m.loadedGroupMetadata[oldKey]; exists {
				identity.metadata = &metadata
			}
		}
		edits[oldKey] = m.freshGroupIdentity(oldKey)
		newKey := groupPathKey(append(clonePath(to), oldPath[len(from):]...))
		identity.previousUUID = m.loadedGroupUUIDs[newKey]
		edits[newKey] = identity
	}
	m.groupIdentityEdits = edits
	shiftAnchor := func(anchor []string) []string {
		if len(anchor) == 0 {
			return anchor
		}
		physical := specialPersistencePath(anchor, m.RootGroupName, anchor[len(anchor)-1])
		if hasPathPrefix(physical, from) {
			return append(clonePath(to), physical[len(from):]...)
		}
		return anchor
	}
	m.TemplatesPath = shiftAnchor(m.TemplatesPath)
	m.RecycleBinPath = shiftAnchor(m.RecycleBinPath)
}

type groupIdentityResolver struct {
	config    *KDBXConfig
	edits     map[string]groupIdentityEdit
	preferred map[string]gokeepasslib.UUID
	used      map[[16]byte]bool
}

func (r groupIdentityResolver) checkConflicts() error {
	if r.config == nil {
		return nil
	}
	for key, edit := range r.edits {
		existing := r.config.GroupUUIDs[key]
		if isZeroUUID(existing) || existing == edit.previousUUID ||
			existing == edit.sourceUUID || existing == edit.freshUUID {
			continue
		}
		return fmt.Errorf("cannot save group changes: the other vault has a different group at a changed path")
	}
	return nil
}

func (r groupIdentityResolver) resolve(path []string) (gokeepasslib.UUID, string, *groupKDBXMetadata) {
	key := groupPathKey(path)
	candidate := r.preferred[key]
	var metadata *groupKDBXMetadata
	if edit, ok := r.edits[key]; ok {
		key, candidate = "", edit.freshUUID
		if isZeroUUID(candidate) {
			candidate, metadata = edit.sourceUUID, edit.metadata
		}
	}
	if key != "" && r.config != nil && isZeroUUID(candidate) {
		candidate = r.config.GroupUUIDs[key]
	}
	for isZeroUUID(candidate) || r.used[candidate] {
		candidate = gokeepasslib.NewUUID()
	}
	r.used[candidate] = true
	return candidate, key, metadata
}
