package vault

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
)

// ErrGroupIdentityConflict indicates that saving would conflate distinct
// group identities or choose an ambiguous group location.
var ErrGroupIdentityConflict = errors.New("vault groups cannot be reconciled")

type groupRecord struct {
	uuid     gokeepasslib.UUID
	metadata *groupKDBXMetadata
	location time.Time
}

// Keys omit the database root's name. A prefix distinguishes the root from
// a group with an empty name. KDBX names are literal XML strings, not paths.
func logicalGroupKey(relative []string) string {
	if len(relative) == 0 {
		return ""
	}
	return "\x00" + groupPathKey(relative)
}

func logicalGroupPath(key string) []string {
	if key == "" {
		return nil
	}
	return strings.Split(key[1:], "\x00")
}

// HasGroupRoot distinguishes an imported, literally empty root name from
// a model that has not yet been assigned a root.
func (m Model) HasGroupRoot() bool {
	_, tracked := m.groupRecords[""]
	return m.RootGroupName != "" || tracked
}

// persistedGroupPath is independent of the session's normalization of the
// visible root and the synthetic template/recycle paths.
func (m Model) persistedGroupPath(path []string) []string {
	root := m.RootGroupName
	if !m.HasGroupRoot() {
		return path
	}
	return groupPersistencePath(path, root,
		specialPersistencePath(m.TemplatesPath, root, templatesRoot),
		specialPersistencePath(m.RecycleBinPath, root, recycleBinRoot))
}

func (m Model) groupEditPath(path []string) []string {
	if !m.HasGroupRoot() {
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
	if len(path) == 0 {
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
	return m.HasGroupRoot() && len(path) == 1 &&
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
		if m.HasGroupRoot() {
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
		if m.groupRecords == nil {
			out[i].LocationChangedAt = nextLocationChanged(entry.LocationChangedAt)
		}
	}
	m.RecycleBin = out
}

func (m Model) copyGroupRecords() map[string]groupRecord {
	records := maps.Clone(m.groupRecords)
	if records == nil {
		records = make(map[string]groupRecord)
	}
	return records
}

func retainGroupPath(records, previous map[string]groupRecord, path []string) {
	for length := 1; length <= len(path); length++ {
		key := logicalGroupKey(path[1:length])
		if _, exists := records[key]; exists {
			continue
		}
		record, exists := previous[key]
		if !exists {
			record = groupRecord{uuid: gokeepasslib.NewUUID(), location: nextLocationChanged(time.Time{})}
		}
		records[key] = record
	}
}

// WithGroupRecords gives newly built groups (including parents implied by an
// entry path) identities before the session can save or synchronize them.
func (m Model) WithGroupRecords() Model {
	return m.WithGroupRecordsFrom(Model{})
}

func (m *Model) refreshGroupRecords() {
	if m.groupRecords != nil {
		*m = m.WithGroupRecords()
	}
}

// WithGroupRecordsFrom also permits an entry-only replacement within the
// same session to retain the existing identities of the paths it still uses.
// An identity-bearing model always supplies its own records.
func (m Model) WithGroupRecordsFrom(previous Model) Model {
	if !m.HasGroupRoot() {
		m.RootGroupName = persistenceRootName(m)
		if previous.HasGroupRoot() {
			m.RootGroupName = previous.RootGroupName
		}
	}
	retained := m.groupRecords
	if retained == nil && m.RootGroupName == previous.RootGroupName {
		retained = previous.groupRecords
	}
	m.groupRecords = make(map[string]groupRecord, len(retained))
	add := func(path []string) {
		retainGroupPath(m.groupRecords, retained, path)
	}
	add([]string{m.RootGroupName})
	for _, path := range m.Groups {
		add(m.persistedGroupPath(path))
	}
	if len(m.Templates) != 0 || len(m.TemplatesPath) != 0 || hasSyntheticGroupPath(m.Groups, templatesRoot) {
		m.TemplatesPath = specialPersistencePath(m.TemplatesPath, m.RootGroupName, templatesRoot)
		add(m.TemplatesPath)
	}
	if len(m.RecycleBin) != 0 || len(m.RecycleBinPath) != 0 || hasSyntheticGroupPath(m.Groups, recycleBinRoot) {
		m.RecycleBinPath = specialPersistencePath(m.RecycleBinPath, m.RootGroupName, recycleBinRoot)
		add(m.RecycleBinPath)
	}
	for section, entries := range [...][]Entry{
		groupCollectionEntries:    m.Entries,
		groupCollectionTemplates:  m.Templates,
		groupCollectionRecycleBin: m.RecycleBin,
	} {
		for _, entry := range entries {
			add(m.entryGroupPath(entry.Path, groupCollection(section)))
		}
	}
	return m
}

func (m Model) entryGroupPath(path []string, collection groupCollection) []string {
	switch collection {
	case groupCollectionTemplates:
		return append(specialPersistencePath(m.TemplatesPath, m.RootGroupName, templatesRoot), templateRelativePath(path)...)
	case groupCollectionRecycleBin:
		return append(specialPersistencePath(m.RecycleBinPath, m.RootGroupName, recycleBinRoot), recycleRelativePath(path, m.RootGroupName)...)
	default:
		return regularPersistencePath(path, m.RootGroupName)
	}
}

// UseGroupRootFrom changes only the destination's database root, leaving
// the reconciled descendant placements and special anchors intact.
func (m *Model) UseGroupRootFrom(source Model) bool {
	if m.groupRecords == nil {
		return false
	}
	if source.HasGroupRoot() {
		m.RootGroupName = source.RootGroupName
	}
	if root, ok := source.groupRecords[""]; ok {
		m.groupRecords = m.copyGroupRecords()
		m.groupRecords[""] = root
	}
	return true
}

func (m *Model) recordGroupRepath(path, newPath []string) {
	if m.groupRecords == nil {
		return
	}
	from, to := m.persistedGroupPath(path), m.persistedGroupPath(newPath)
	records := m.copyGroupRecords()
	// A special group's visible path can remain unchanged when its physical
	// ancestor moves, so move records in the actual root-relative hierarchy.
	for key, record := range m.groupRecords {
		oldPath := logicalGroupPath(key)
		if !hasPathPrefix(oldPath, from[1:]) {
			continue
		}
		delete(records, key)
		if slices.Equal(oldPath, from[1:]) {
			record.location = nextLocationChanged(record.location)
		}
		newKey := logicalGroupKey(append(clonePath(to[1:]), oldPath[len(from)-1:]...))
		records[newKey] = record
	}
	m.groupRecords = records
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
	records   map[string]groupRecord
	preferred map[string]gokeepasslib.UUID
	used      map[[16]byte]bool
}

func (r groupIdentityResolver) resolve(path []string) groupRecord {
	record := r.records[logicalGroupKey(path[1:])]
	// Only callers which have no tracked model tree use the legacy config.
	if r.records == nil && r.config != nil {
		key := groupPathKey(path)
		record.uuid = r.preferred[key]
		if isZeroUUID(record.uuid) {
			record.uuid = r.config.GroupUUIDs[key]
		}
		if metadata, ok := r.config.groupMetadata[key]; ok {
			record.metadata = &metadata
		}
	}
	for isZeroUUID(record.uuid) || r.used[record.uuid] {
		record.uuid = gokeepasslib.NewUUID()
	}
	r.used[record.uuid] = true
	return record
}
