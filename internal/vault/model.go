package vault

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
)

var ErrEntryNotFound = errors.New("entry not found")
var ErrGroupNotEmpty = errors.New("group is not empty")
var ErrGroupAlreadyExists = errors.New("destination group already exists")
var ErrGroupAnchor = errors.New("cannot move, rename, or delete a vault section root")
var ErrReservedGroupPath = errors.New("group path belongs to another vault section")
var ErrRemoteProfileNotFound = errors.New("remote profile not found")

type RemoteBackend string

const (
	RemoteBackendWebDAV RemoteBackend = "webdav"
)

type RemoteProfile struct {
	ID      string
	Name    string
	Backend RemoteBackend
	BaseURL string
	Path    string
}

type Entry struct {
	ID                string
	Title             string
	Username          string
	Password          string
	URL               string
	Notes             string
	Tags              []string
	Fields            map[string]string
	Attachments       map[string][]byte
	History           []Entry
	Path              []string
	LocationChangedAt time.Time
	kdbxMetadata      *entryKDBXMetadata
}

type SearchResult struct {
	Entry Entry
	Path  string
}

type Model struct {
	Entries        []Entry
	Templates      []Entry
	RecycleBin     []Entry
	Groups         [][]string
	RemoteProfiles []RemoteProfile
	RootGroupName  string
	TemplatesPath  []string
	RecycleBinPath []string
	// Root-relative group records, copied on write. Identity follows the
	// record when a group is moved, not the old path or session config.
	groupRecords map[string]groupRecord
	// KDBX deletion evidence can rule out independent-folder matching.
	// It does not authorize a deletion during synchronization.
	deletedObjects map[gokeepasslib.UUID]time.Time
}

// Clone returns a deep copy whose entries and collection storage can be
// mutated without changing the original model.
func (m Model) Clone() Model {
	clone := m
	clone.Entries = cloneHistory(m.Entries)
	clone.Templates = cloneHistory(m.Templates)
	clone.RecycleBin = cloneHistory(m.RecycleBin)
	clone.RemoteProfiles = slices.Clone(m.RemoteProfiles)
	clone.TemplatesPath = slices.Clone(m.TemplatesPath)
	clone.RecycleBinPath = slices.Clone(m.RecycleBinPath)
	clone.groupRecords = maps.Clone(m.groupRecords)
	clone.deletedObjects = maps.Clone(m.deletedObjects)
	if len(m.Groups) == 0 {
		clone.Groups = nil
		return clone
	}
	clone.Groups = make([][]string, len(m.Groups))
	for i := range m.Groups {
		clone.Groups[i] = slices.Clone(m.Groups[i])
	}
	return clone
}

func (m Model) ChildGroups(path []string) []string {
	seen := map[string]bool{}
	var groups []string
	for _, entry := range m.Entries {
		if len(path) > len(entry.Path) {
			continue
		}
		if !slices.Equal(entry.Path[:len(path)], path) {
			continue
		}
		if len(entry.Path) == len(path) {
			continue
		}
		group := entry.Path[len(path)]
		if seen[group] {
			continue
		}
		seen[group] = true
		groups = append(groups, group)
	}
	for _, groupPath := range m.Groups {
		if len(path) > len(groupPath) {
			continue
		}
		if !slices.Equal(groupPath[:len(path)], path) {
			continue
		}
		if len(groupPath) == len(path) {
			continue
		}
		group := groupPath[len(path)]
		if seen[group] {
			continue
		}
		seen[group] = true
		groups = append(groups, group)
	}
	slices.Sort(groups)
	return groups
}

func (m Model) EntriesInPath(path []string) []Entry {
	var entries []Entry
	for _, entry := range m.Entries {
		if slices.Equal(entry.Path, path) {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		switch {
		case a.Title < b.Title:
			return -1
		case a.Title > b.Title:
			return 1
		default:
			return 0
		}
	})
	return entries
}

func (m Model) EntriesUnderPath(path []string) []Entry {
	var entries []Entry
	for _, entry := range m.Entries {
		if !hasPathPrefix(entry.Path, path) {
			continue
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		switch {
		case a.Title < b.Title:
			return -1
		case a.Title > b.Title:
			return 1
		default:
			return 0
		}
	})
	return entries
}

func (m Model) Search(query string) []SearchResult {
	query = strings.TrimSpace(strings.ToLower(query))
	if query == "" {
		return nil
	}

	var results []SearchResult
	for _, entry := range m.Entries {
		haystack := strings.ToLower(
			entry.Title + " " +
				entry.Username + " " +
				entry.URL + " " +
				strings.Join(entry.Path, " "),
		)
		if !strings.Contains(haystack, query) {
			continue
		}
		results = append(results, SearchResult{
			Entry: entry,
			Path:  strings.Join(entry.Path, " / "),
		})
	}

	slices.SortFunc(results, func(a, b SearchResult) int {
		switch {
		case a.Entry.Title < b.Entry.Title:
			return -1
		case a.Entry.Title > b.Entry.Title:
			return 1
		default:
			return 0
		}
	})
	return results
}

const maxUniqueEntryIDAttempts = 32

type entryIDAssignment struct {
	target *string
	id     string
}

// NewUniqueEntryID returns a cryptographically random ID that does not collide
// with an entry, template, recycled entry, or history version in the model,
// either as text or as the UUID persisted to KDBX.
func (m Model) NewUniqueEntryID() (string, error) {
	return newUniqueEntryIDWithUUIDs(m.entryIDSet(), m.entryUUIDSet(), NewEntryID)
}

// RepairEntryIDs assigns collision-free IDs to entries, templates, recycled
// entries, and history entries whose IDs are empty, duplicated, or map to a
// duplicated KDBX UUID. It keeps the first occurrence and leaves the model
// unchanged if ID generation fails.
func (m *Model) RepairEntryIDs() (int, error) {
	return m.repairEntryIDs(NewEntryID)
}

// RepairEmptyEntryIDs is kept for callers that used the older repair name.
// It now repairs duplicate IDs as well as empty IDs so imported KeePass files
// remain valid when they contain repeated UUIDs.
func (m *Model) RepairEmptyEntryIDs() (int, error) {
	return m.RepairEntryIDs()
}

func (m *Model) repairEntryIDs(generate func() (string, error)) (int, error) {
	used := m.entryIDSet()
	usedUUIDs := m.entryUUIDSet()
	seenIDs := map[string]bool{}
	seenUUIDs := map[[16]byte]bool{}
	var assignments []entryIDAssignment
	var collectEntry func(*Entry) error
	collectEntry = func(entry *Entry) error {
		id := strings.TrimSpace(entry.ID)
		uuid := [16]byte{}
		if id != "" {
			uuid = [16]byte(uuidForEntryID(entry.ID))
		}
		if id != "" && !seenIDs[id] && !seenUUIDs[uuid] {
			seenIDs[id] = true
			seenUUIDs[uuid] = true
		} else {
			id, err := newUniqueEntryIDWithUUIDs(used, usedUUIDs, generate)
			if err != nil {
				return err
			}
			uuid = [16]byte(uuidForEntryID(id))
			used[id] = true
			usedUUIDs[uuid] = true
			seenIDs[id] = true
			seenUUIDs[uuid] = true
			assignments = append(assignments, entryIDAssignment{target: &entry.ID, id: id})
		}
		for i := range entry.History {
			if err := collectEntry(&entry.History[i]); err != nil {
				return err
			}
		}
		return nil
	}
	collect := func(entries []Entry) error {
		for i := range entries {
			if err := collectEntry(&entries[i]); err != nil {
				return err
			}
		}
		return nil
	}
	if err := collect(m.Entries); err != nil {
		return 0, err
	}
	if err := collect(m.Templates); err != nil {
		return 0, err
	}
	if err := collect(m.RecycleBin); err != nil {
		return 0, err
	}

	for _, assignment := range assignments {
		*assignment.target = assignment.id
	}
	return len(assignments), nil
}

func (m *Model) repairEmptyEntryIDs(generate func() (string, error)) (int, error) {
	return m.repairEntryIDs(generate)
}

func newUniqueEntryIDWithUUIDs(used map[string]bool, usedUUIDs map[[16]byte]bool, generate func() (string, error)) (string, error) {
	for range maxUniqueEntryIDAttempts {
		id, err := generate()
		if err != nil {
			return "", err
		}
		id = strings.TrimSpace(id)
		if id == "" || used[id] || usedUUIDs[[16]byte(uuidForEntryID(id))] {
			continue
		}
		return id, nil
	}
	return "", fmt.Errorf("generate unique entry ID after %d attempts", maxUniqueEntryIDAttempts)
}

func (m Model) entryIDSet() map[string]bool {
	used := make(map[string]bool, len(m.Entries)+len(m.Templates)+len(m.RecycleBin))
	var collect func([]Entry)
	collect = func(entries []Entry) {
		for _, entry := range entries {
			if id := strings.TrimSpace(entry.ID); id != "" {
				used[id] = true
			}
			collect(entry.History)
		}
	}
	collect(m.Entries)
	collect(m.Templates)
	collect(m.RecycleBin)
	return used
}

func (m Model) entryUUIDSet() map[[16]byte]bool {
	used := make(map[[16]byte]bool, len(m.Entries)+len(m.Templates)+len(m.RecycleBin))
	var collect func([]Entry)
	collect = func(entries []Entry) {
		for _, entry := range entries {
			if strings.TrimSpace(entry.ID) != "" {
				used[[16]byte(uuidForEntryID(entry.ID))] = true
			}
			collect(entry.History)
		}
	}
	collect(m.Entries)
	collect(m.Templates)
	collect(m.RecycleBin)
	return used
}

func (m *Model) UpsertEntry(entry Entry) {
	for i := range m.Entries {
		if m.Entries[i].ID != entry.ID {
			continue
		}

		previous := cloneEntry(m.Entries[i])
		previous.History = nil
		entry.kdbxMetadata = keepEntryMetadata(entry, previous)
		if entry.LocationChangedAt.IsZero() {
			entry.LocationChangedAt = previous.LocationChangedAt
		}
		if !slices.Equal(previous.Path, entry.Path) && !entry.LocationChangedAt.After(previous.LocationChangedAt) {
			entry.LocationChangedAt = nextLocationChanged(previous.LocationChangedAt)
		}
		entry.History = append([]Entry{previous}, cloneHistory(m.Entries[i].History)...)
		m.Entries[i] = cloneEntry(entry)
		return
	}

	if entry.LocationChangedAt.IsZero() {
		entry.LocationChangedAt = nextLocationChanged(time.Time{})
	}
	m.Entries = append(m.Entries, cloneEntry(entry))
}

func (m *Model) RemoveEntryByID(id string) bool {
	for i := range m.Entries {
		if m.Entries[i].ID != id {
			continue
		}
		m.Entries = append(m.Entries[:i], m.Entries[i+1:]...)
		return true
	}
	return false
}

func (m *Model) EntryByID(id string) (Entry, error) {
	for _, entry := range m.Entries {
		if entry.ID == id {
			return cloneEntry(entry), nil
		}
	}
	return Entry{}, ErrEntryNotFound
}

func (m *Model) UpsertRemoteProfile(profile RemoteProfile) {
	for i := range m.RemoteProfiles {
		if m.RemoteProfiles[i].ID != profile.ID {
			continue
		}
		m.RemoteProfiles[i] = profile
		return
	}
	m.RemoteProfiles = append(m.RemoteProfiles, profile)
}

func (m *Model) RemoveRemoteProfileByID(id string) bool {
	for i := range m.RemoteProfiles {
		if m.RemoteProfiles[i].ID != id {
			continue
		}
		m.RemoteProfiles = append(m.RemoteProfiles[:i], m.RemoteProfiles[i+1:]...)
		return true
	}
	return false
}

func (m Model) RemoteProfileByID(id string) (RemoteProfile, error) {
	for _, profile := range m.RemoteProfiles {
		if profile.ID == id {
			return profile, nil
		}
	}
	return RemoteProfile{}, ErrRemoteProfileNotFound
}

func (m *Model) UpsertTemplate(entry Entry) {
	for i := range m.Templates {
		if m.Templates[i].ID != entry.ID {
			continue
		}

		entry.kdbxMetadata = keepEntryMetadata(entry, m.Templates[i])
		m.Templates[i] = cloneEntry(entry)
		return
	}

	m.Templates = append(m.Templates, cloneEntry(entry))
}

func (m *Model) DeleteTemplate(id string) error {
	for i := range m.Templates {
		if m.Templates[i].ID != id {
			continue
		}

		m.Templates = append(m.Templates[:i], m.Templates[i+1:]...)
		return nil
	}

	return ErrEntryNotFound
}

func (m *Model) DeleteEntry(id string) error {
	for i := range m.Entries {
		if m.Entries[i].ID != id {
			continue
		}

		entry := cloneEntry(m.Entries[i])
		entry.LocationChangedAt = nextLocationChanged(entry.LocationChangedAt)
		m.RecycleBin = append(m.RecycleBin, entry)
		m.Entries = append(m.Entries[:i], m.Entries[i+1:]...)
		return nil
	}

	return ErrEntryNotFound
}

func (m *Model) RestoreEntry(id string) error {
	for i := range m.RecycleBin {
		if m.RecycleBin[i].ID != id {
			continue
		}

		entry := cloneEntry(m.RecycleBin[i])
		if err := m.ValidateEntryPath(entry.Path); err != nil {
			return err
		}
		entry.LocationChangedAt = nextLocationChanged(entry.LocationChangedAt)
		m.Entries = append(m.Entries, entry)
		m.RecycleBin = append(m.RecycleBin[:i], m.RecycleBin[i+1:]...)
		return nil
	}

	return ErrEntryNotFound
}

func (m *Model) InstantiateTemplate(templateID string, overrides Entry) (Entry, error) {
	for i := range m.Templates {
		if m.Templates[i].ID != templateID {
			continue
		}

		entry := mergeEntryTemplate(m.Templates[i], overrides)
		if err := m.ValidateEntryPath(entry.Path); err != nil {
			return Entry{}, err
		}
		m.UpsertEntry(entry)
		return cloneEntry(entry), nil
	}

	return Entry{}, ErrEntryNotFound
}

func (m *Model) DuplicateEntry(id string) (Entry, error) {
	for i := range m.Entries {
		if m.Entries[i].ID != id {
			continue
		}

		duplicateID, err := m.NewUniqueEntryID()
		if err != nil {
			return Entry{}, err
		}
		duplicate := cloneEntry(m.Entries[i])
		duplicate.ID = duplicateID
		duplicate.Title = duplicate.Title + " (Copy)"
		duplicate.History = nil
		duplicate.LocationChangedAt = nextLocationChanged(time.Time{})
		m.Entries = append(m.Entries, duplicate)
		return cloneEntry(duplicate), nil
	}

	return Entry{}, ErrEntryNotFound
}

func (m *Model) RestoreEntryVersion(id string, historyIndex int) error {
	for i := range m.Entries {
		if m.Entries[i].ID != id {
			continue
		}
		if historyIndex < 0 || historyIndex >= len(m.Entries[i].History) {
			return ErrEntryNotFound
		}

		current := cloneEntry(m.Entries[i])
		current.History = nil
		restored := cloneEntry(m.Entries[i].History[historyIndex])
		restored.ID = current.ID
		restored.Path = current.Path
		restored.LocationChangedAt = current.LocationChangedAt
		// A restore is a new edit, not a swap between current and history.
		// Retain the preceding chain so another copy can recognize the restore.
		restored.History = append([]Entry{current}, cloneHistory(m.Entries[i].History)...)
		m.Entries[i] = restored
		return nil
	}

	return ErrEntryNotFound
}

func (m *Model) CreateGroup(parent []string, name string) error {
	parts := splitGroupPath(name)
	if len(parts) == 0 {
		return nil
	}
	updated := *m
	if updated.HasGroupRoot() && len(parent) > 0 {
		updated.initSpecialPathForEdit(parent[0])
	}
	destination := append(clonePath(parent), parts...)
	if err := updated.validateGroupEditPath(destination, updated.groupEditSection(parent)); err != nil {
		return err
	}
	updated.Groups = slices.Clone(updated.Groups)
	groupPath := clonePath(updated.groupEditPath(parent))
	for _, part := range parts {
		groupPath = append(groupPath, part)
		groupPath = updated.groupEditPath(groupPath)
		if groupPathExists(updated.Groups, groupPath) {
			groupPath = clonePath(groupPath)
			continue
		}
		updated.Groups = append(updated.Groups, clonePath(groupPath))
	}
	updated.refreshGroupRecords()
	*m = updated
	return nil
}

func (m *Model) RenameGroup(path []string, newName string) error {
	if len(path) == 0 {
		return ErrEntryNotFound
	}
	if err := m.validateGroupSource(path); err != nil {
		return err
	}

	path = m.groupEditPath(path)
	newPath := append(clonePath(path[:len(path)-1]), newName)
	return m.repathGroup(path, newPath)
}

func (m *Model) MoveEntry(id string, path []string) error {
	for i := range m.Entries {
		if m.Entries[i].ID != id {
			continue
		}
		if err := m.ValidateEntryPath(path); err != nil {
			return err
		}
		if slices.Equal(m.Entries[i].Path, path) {
			return nil
		}
		m.Entries[i].Path = append([]string(nil), path...)
		m.Entries[i].LocationChangedAt = nextLocationChanged(m.Entries[i].LocationChangedAt)
		return nil
	}
	return ErrEntryNotFound
}

func (m *Model) MoveGroup(path, parent []string) error {
	if len(path) == 0 {
		return ErrEntryNotFound
	}
	if err := m.validateGroupSource(path); err != nil {
		return err
	}
	destination := append(clonePath(parent), path[len(path)-1])
	if err := m.validateGroupEditPath(destination, m.groupEditSection(path)); err != nil {
		return err
	}
	path, parent = m.groupEditPath(path), m.groupEditPath(parent)
	groupName := path[len(path)-1]
	return m.repathGroup(path, append(clonePath(parent), groupName))
}

func (m *Model) repathGroup(path, newPath []string) error {
	if m.isGroupAnchor(path) {
		return ErrGroupAnchor
	}
	if m.groupEditSection(path) != m.groupEditSection(newPath) {
		return fmt.Errorf("cannot move a group between vault sections")
	}
	from, to := m.persistedGroupPath(path), m.persistedGroupPath(newPath)
	if !m.groupPathInUse(from) {
		return ErrEntryNotFound
	}
	if slices.Equal(from, to) {
		return nil
	}
	if hasPathPrefix(to, from) || m.groupPathInUse(to) {
		return ErrGroupAlreadyExists
	}
	if err := m.validateGroupEditPath(newPath, m.groupEditSection(path)); err != nil {
		return err
	}
	m.recordGroupRepath(path, newPath)
	m.repathGroupEntries(path, newPath)
	m.Groups = slices.Clone(m.Groups)
	for i, group := range m.Groups {
		if hasPathPrefix(group, path) {
			m.Groups[i] = append(slices.Clone(newPath), group[len(path):]...)
		}
	}
	if !groupPathExists(m.Groups, newPath) {
		m.Groups = append(m.Groups, clonePath(newPath))
	}
	m.refreshGroupRecords()
	return nil
}

func (m *Model) repathGroupEntries(path, newPath []string) {
	// An entry did not move relative to its parent UUID. Only legacy,
	// identity-free models have to use entry timestamps for group moves.
	stampEntries := m.groupRecords == nil
	switch m.groupEditSection(path) {
	case groupCollectionTemplates:
		m.Templates = repathEntries(m.Templates, path, newPath, stampEntries)
	case groupCollectionRecycleBin:
		m.repathRecycleEntries(path, newPath)
	default:
		m.Entries = repathEntries(m.Entries, path, newPath, stampEntries)
	}
}

func repathEntries(entries []Entry, path, newPath []string, stampEntries bool) []Entry {
	out := slices.Clone(entries)
	for i, entry := range out {
		if hasPathPrefix(entry.Path, path) {
			out[i].Path = append(clonePath(newPath), entry.Path[len(path):]...)
			if stampEntries {
				out[i].LocationChangedAt = nextLocationChanged(entry.LocationChangedAt)
			}
		}
	}
	return out
}

func (m *Model) MoveTemplate(id string, path []string) error {
	for i := range m.Templates {
		if m.Templates[i].ID != id {
			continue
		}
		if slices.Equal(m.Templates[i].Path, path) {
			return nil
		}
		m.Templates[i].Path = append([]string(nil), path...)
		m.Templates[i].LocationChangedAt = nextLocationChanged(m.Templates[i].LocationChangedAt)
		return nil
	}
	return ErrEntryNotFound
}

func (m *Model) DeleteGroup(path []string) error {
	if err := m.validateGroupSource(path); err != nil {
		return err
	}
	path = m.groupEditPath(path)
	physical := m.persistedGroupPath(path)
	if m.HasGroupRoot() && len(physical) == 1 {
		return ErrGroupAnchor
	}
	if m.groupHasEntries(physical) || m.hasGroupDescendant(physical) {
		return ErrGroupNotEmpty
	}

	for i := range m.Groups {
		if slices.Equal(m.Groups[i], path) {
			m.Groups = slices.Clone(m.Groups)
			m.Groups = append(m.Groups[:i], m.Groups[i+1:]...)
			if m.groupRecords != nil {
				record := m.groupRecords[logicalGroupKey(physical[1:])]
				m.deletedObjects = maps.Clone(m.deletedObjects)
				m.deletedObjects = rememberDeletion(m.deletedObjects, record.uuid, time.Now().UTC().Truncate(time.Second))
			}
			m.refreshGroupRecords()
			return nil
		}
	}
	return ErrEntryNotFound
}

func hasPathPrefix(path, prefix []string) bool {
	if len(prefix) > len(path) {
		return false
	}
	return slices.Equal(path[:len(prefix)], prefix)
}

func splitGroupPath(name string) []string {
	var parts []string
	for _, part := range strings.Split(name, "/") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		parts = append(parts, part)
	}
	return parts
}

func groupPathExists(groups [][]string, path []string) bool {
	for _, existing := range groups {
		if slices.Equal(existing, path) {
			return true
		}
	}
	return false
}

func mergeEntryTemplate(template, overrides Entry) Entry {
	entry := cloneEntry(template)

	if overrides.ID != "" {
		entry.ID = overrides.ID
	}
	if overrides.Title != "" {
		entry.Title = overrides.Title
	}
	if overrides.Username != "" {
		entry.Username = overrides.Username
	}
	if overrides.Password != "" {
		entry.Password = overrides.Password
	}
	if overrides.URL != "" {
		entry.URL = overrides.URL
	}
	if overrides.Notes != "" {
		entry.Notes = overrides.Notes
	}
	if len(overrides.Tags) > 0 {
		entry.Tags = slices.Clone(overrides.Tags)
	}
	if len(overrides.Path) > 0 {
		entry.Path = slices.Clone(overrides.Path)
	}

	entry.Fields = mergeStringMaps(template.Fields, overrides.Fields)
	entry.Attachments = mergeBinaryMaps(template.Attachments, overrides.Attachments)
	entry.History = nil

	return entry
}

func mergeStringMaps(base, overrides map[string]string) map[string]string {
	if len(base) == 0 && len(overrides) == 0 {
		return nil
	}

	out := make(map[string]string, len(base)+len(overrides))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range overrides {
		out[key] = value
	}

	return out
}

func mergeBinaryMaps(base, overrides map[string][]byte) map[string][]byte {
	if len(base) == 0 && len(overrides) == 0 {
		return nil
	}

	out := make(map[string][]byte, len(base)+len(overrides))
	for key, value := range base {
		out[key] = slices.Clone(value)
	}
	for key, value := range overrides {
		out[key] = slices.Clone(value)
	}

	return out
}

func cloneEntry(entry Entry) Entry {
	entry.Tags = slices.Clone(entry.Tags)
	entry.Path = slices.Clone(entry.Path)
	entry.History = cloneHistory(entry.History)
	if entry.Fields != nil {
		fields := make(map[string]string, len(entry.Fields))
		for key, value := range entry.Fields {
			fields[key] = value
		}
		entry.Fields = fields
	}
	if entry.Attachments != nil {
		attachments := make(map[string][]byte, len(entry.Attachments))
		for key, value := range entry.Attachments {
			attachments[key] = slices.Clone(value)
		}
		entry.Attachments = attachments
	}
	return entry
}

// nextLocationChanged returns a KDBX-serializable timestamp newer than the
// entry's previous location timestamp, including across wall-clock rollback.
func nextLocationChanged(previous time.Time) time.Time {
	previous = previous.UTC().Truncate(time.Second)
	now := time.Now().UTC().Truncate(time.Second)
	if now.After(previous) {
		return now
	}
	return previous.Add(time.Second)
}

func cloneHistory(history []Entry) []Entry {
	if len(history) == 0 {
		return nil
	}

	out := make([]Entry, len(history))
	for i := range history {
		out[i] = cloneEntry(history[i])
	}
	return out
}
