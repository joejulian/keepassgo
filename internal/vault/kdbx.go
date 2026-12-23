package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"git.julianfamily.org/keepassgo/internal/passkey"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

type KDBXConfig struct {
	Header                 *gokeepasslib.DBHeader
	InnerHeader            *gokeepasslib.InnerHeader
	GroupUUIDs             map[string]gokeepasslib.UUID
	TemplatesGroupUUID     gokeepasslib.UUID
	RecycleBinGroupUUID    gokeepasslib.UUID
	LegacyMultiRootTree    bool
	InvalidRecycleRootTree bool
	EntryIDRepairs         int
	DuplicateEntryUUIDs    int
	PasskeyUnlock          *passkey.Record
	PasskeyVaultKey        []byte
	metadata               *databaseKDBXMetadata
	groupMetadata          map[string]groupKDBXMetadata
}

var ErrInvalidMasterKey = errors.New("invalid master key")

// ErrRemoteProfileMetadata indicates settings that cannot safely be parsed or
// written without choosing between duplicate profile definitions.
var ErrRemoteProfileMetadata = errors.New("remote profile settings are malformed or contain duplicate IDs")

const (
	templatesRoot     = "Templates"
	recycleBinRoot    = "Recycle Bin"
	keepassRoot       = "keepass"
	keepassGOIDField  = "KeePassGO-ID"
	remoteProfilesKey = "keepassgo.remoteProfiles"
)

func LoadKDBX(r io.Reader, password string) (Model, error) {
	return LoadKDBXWithKey(r, MasterKey{Password: password})
}

func SaveKDBX(wr io.Writer, model Model, password string) error {
	return SaveKDBXWithKey(wr, model, MasterKey{Password: password})
}

func SaveKDBXWithKey(wr io.Writer, model Model, key MasterKey) error {
	return SaveKDBXWithConfigAndKey(wr, model, key, nil)
}

func SaveKDBXWithConfigAndKey(wr io.Writer, model Model, key MasterKey, config *KDBXConfig) error {
	seenProfiles := make(map[string]bool, len(model.RemoteProfiles))
	for _, profile := range model.RemoteProfiles {
		if seenProfiles[profile.ID] {
			return ErrRemoteProfileMetadata
		}
		seenProfiles[profile.ID] = true
	}
	model = model.Clone()
	if _, err := model.RepairEntryIDs(); err != nil {
		return fmt.Errorf("repair entry IDs for KDBX: %w", err)
	}

	credentials, err := newCredentials(key)
	if err != nil {
		return err
	}

	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	db.Credentials = credentials
	db.Content.Meta = gokeepasslib.NewMetaData()
	db.Content.Meta.CustomData = customDataForModel(model, config)
	if config != nil {
		config.metadata.applyTo(db.Content.Meta)
	}
	db.Content.Root = &gokeepasslib.RootData{}
	if err := configureKDBXHeaders(db, key, config); err != nil {
		return err
	}
	tree, err := buildGroupTree(db, model, config)
	if err != nil {
		return fmt.Errorf("build KDBX tree: %w", err)
	}
	db.Content.Root.Groups = []gokeepasslib.Group{tree.root}
	if tree.hasTemplates {
		db.Content.Meta.EntryTemplatesGroup = marshalUUID(tree.templatesUUID)
	}
	if tree.hasRecycleBin {
		db.Content.Meta.RecycleBinEnabled = w.NewBoolWrapper(true)
		db.Content.Meta.RecycleBinUUID = tree.recycleBinUUID
	}
	db.Content.Root.DeletedObjects = marshalDeletedObjects(model.deletedObjects, tree.root)

	if err := db.LockProtectedEntries(); err != nil {
		return fmt.Errorf("lock protected entries: %w", err)
	}

	if err := gokeepasslib.NewEncoder(wr).Encode(db); err != nil {
		return fmt.Errorf("encode kdbx: %w", err)
	}

	return nil
}

func configureKDBXHeaders(db *gokeepasslib.Database, key MasterKey, config *KDBXConfig) error {
	if config != nil && config.Header != nil {
		db.Header = cloneHeader(config.Header)
		db.Hashes = gokeepasslib.NewHashes(db.Header)
	}
	if err := preparePasskeyHeader(db.Header, config, key); err != nil {
		return err
	}
	switch {
	case !db.Header.IsKdbx4():
		db.Content.InnerHeader = nil
	case config != nil && config.InnerHeader != nil:
		db.Content.InnerHeader = cloneInnerHeader(config.InnerHeader)
	case db.Content.InnerHeader == nil:
		db.Content.InnerHeader = &gokeepasslib.InnerHeader{
			InnerRandomStreamID:  gokeepasslib.ChaChaStreamID,
			InnerRandomStreamKey: randomBytes(64),
		}
	}
	return nil
}

type groupCollection uint8

const (
	groupCollectionEntries groupCollection = iota
	groupCollectionTemplates
	groupCollectionRecycleBin
)

type loadTreeContext struct {
	rootName        string
	templatesUUID   gokeepasslib.UUID
	hasTemplates    bool
	templatesPath   []string
	recycleBinUUID  gokeepasslib.UUID
	hasRecycleBin   bool
	recycleBinPath  []string
	legacyMultiRoot bool
	groupUUIDs      map[string]gokeepasslib.UUID
	seenGroupUUIDs  map[gokeepasslib.UUID]bool
	groupMetadata   map[string]groupKDBXMetadata
}

func appendGroupEntries(model *Model, db *gokeepasslib.Database, group gokeepasslib.Group, physicalParent, modelParent, groupParent []string, collection groupCollection, tree *loadTreeContext) error {
	physicalPath := append(clonePath(physicalParent), group.Name)

	nextCollection := collection
	switch {
	case tree.hasTemplates && group.UUID.Compare(tree.templatesUUID):
		nextCollection = groupCollectionTemplates
		modelParent = nil
		groupParent = nil
		tree.templatesPath = canonicalSpecialPath(tree, physicalPath)
		model.TemplatesPath = clonePath(tree.templatesPath)
	case tree.hasRecycleBin && group.UUID.Compare(tree.recycleBinUUID):
		nextCollection = groupCollectionRecycleBin
		modelParent = []string{tree.rootName}
		groupParent = nil
		tree.recycleBinPath = canonicalSpecialPath(tree, physicalPath)
		model.RecycleBinPath = clonePath(tree.recycleBinPath)
	}

	var modelPath, groupPath []string
	switch nextCollection {
	case groupCollectionTemplates:
		if nextCollection != collection {
			modelPath = []string{templatesRoot}
			groupPath = []string{templatesRoot}
		} else {
			modelPath = append(clonePath(modelParent), group.Name)
			groupPath = append(clonePath(groupParent), group.Name)
		}
	case groupCollectionRecycleBin:
		if nextCollection != collection {
			modelPath = []string{tree.rootName}
			groupPath = []string{recycleBinRoot}
		} else {
			modelPath = append(clonePath(modelParent), group.Name)
			groupPath = append(clonePath(groupParent), group.Name)
		}
	default:
		groupPath = tree.regularViewPath(physicalPath)
		modelPath = groupPath
	}
	if err := tree.rememberGroup(model, physicalPath, groupPath, group); err != nil {
		return err
	}
	if err := appendImportedEntries(model, db, group.Entries, modelPath, nextCollection); err != nil {
		return err
	}
	for _, child := range group.Groups {
		if err := appendGroupEntries(model, db, child, physicalPath, modelPath, groupPath, nextCollection, tree); err != nil {
			return err
		}
	}
	return nil
}

func (tree *loadTreeContext) regularViewPath(physicalPath []string) []string {
	switch tree.rootName {
	case "", templatesRoot, recycleBinRoot:
		// Reserve these first segments for the synthetic views.
		return append([]string{keepassRoot}, canonicalSpecialPath(tree, physicalPath)[1:]...)
	default:
		return physicalPath
	}
}

func appendImportedEntries(model *Model, db *gokeepasslib.Database, entries []gokeepasslib.Entry, path []string, collection groupCollection) error {
	for _, entry := range entries {
		item, err := unmarshalEntry(db, entry, path)
		if err != nil {
			return err
		}
		item.History = FlatEntryHistory(item.History)
		switch collection {
		case groupCollectionTemplates:
			model.Templates = append(model.Templates, item)
		case groupCollectionRecycleBin:
			model.RecycleBin = append(model.RecycleBin, item)
		default:
			model.Entries = append(model.Entries, item)
		}
	}

	return nil
}

func (tree *loadTreeContext) rememberGroup(model *Model, physicalPath, groupPath []string, group gokeepasslib.Group) error {
	if !isZeroUUID(group.UUID) && tree.seenGroupUUIDs[group.UUID] {
		return fmt.Errorf("%w: multiple imported groups have the same UUID", ErrGroupIdentityConflict)
	}
	tree.seenGroupUUIDs[group.UUID] = true
	metadata := groupMetadataFromKDBX(group)
	persistencePath := canonicalSpecialPath(tree, physicalPath)
	key := logicalGroupKey(persistencePath[1:])
	if _, exists := model.groupRecords[key]; exists {
		return fmt.Errorf("%w: multiple imported groups have the same path", ErrGroupIdentityConflict)
	}
	model.groupRecords[key] = groupRecord{uuid: group.UUID, metadata: &metadata, location: wrappedTime(group.Times.LocationChanged)}
	// Imported XML names are literal. The UI's slash/whitespace splitting
	// belongs only in CreateGroup.
	model.Groups = append(model.Groups, clonePath(groupPath))
	for _, path := range [][]string{physicalPath, persistencePath} {
		tree.groupUUIDs[groupPathKey(path)] = group.UUID
		tree.groupMetadata[groupPathKey(path)] = metadata
	}
	return nil
}

func canonicalSpecialPath(tree *loadTreeContext, physicalPath []string) []string {
	if tree.legacyMultiRoot && physicalPath[0] != tree.rootName {
		return append([]string{tree.rootName}, physicalPath...)
	}
	return clonePath(physicalPath)
}

func marshalUUID(id gokeepasslib.UUID) string {
	text, err := id.MarshalText()
	if err != nil {
		return ""
	}
	return string(text)
}

func clonePath(path []string) []string {
	if len(path) == 0 {
		return nil
	}
	out := make([]string, len(path))
	copy(out, path)
	return out
}

func splitTags(tags string) []string {
	if strings.TrimSpace(tags) == "" {
		return nil
	}

	fields := strings.Split(tags, ";")
	var out []string
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		out = append(out, field)
	}
	return out
}

func extractCustomFields(entry gokeepasslib.Entry) map[string]string {
	fields := map[string]string{}
	for _, value := range entry.Values {
		switch value.Key {
		case "Title", "UserName", "Password", "URL", "Notes", keepassGOIDField:
			continue
		default:
			fields[value.Key] = value.Value.Content
		}
	}

	if len(fields) == 0 {
		return nil
	}

	return fields
}

func extractEntryID(entry gokeepasslib.Entry) string {
	if id := entry.GetContent(keepassGOIDField); id != "" {
		return id
	}

	return marshalUUID(entry.UUID)
}

func unmarshalEntry(db *gokeepasslib.Database, entry gokeepasslib.Entry, path []string) (Entry, error) {
	attachments, encodings, err := extractAttachments(db, entry)
	if err != nil {
		return Entry{}, err
	}
	item := Entry{
		ID:                extractEntryID(entry),
		Title:             entry.GetTitle(),
		Username:          entry.GetContent("UserName"),
		Password:          entry.GetPassword(),
		URL:               entry.GetContent("URL"),
		Notes:             entry.GetContent("Notes"),
		Tags:              splitTags(entry.Tags),
		Fields:            extractCustomFields(entry),
		Attachments:       attachments,
		Path:              clonePath(path),
		LocationChangedAt: wrappedTime(entry.Times.LocationChanged),
		kdbxMetadata:      entryMetadataFromKDBX(entry, encodings),
	}
	for _, history := range entry.Histories {
		for _, historical := range history.Entries {
			snapshot, err := unmarshalEntry(db, historical, path)
			if err != nil {
				return Entry{}, fmt.Errorf("read entry history: %w", err)
			}
			item.History = append(item.History, snapshot)
		}
	}
	return item, nil
}

type groupNode struct {
	name     string
	uuid     gokeepasslib.UUID
	metadata *groupKDBXMetadata
	location time.Time
	children map[string]*groupNode
	entries  []Entry
}

type persistenceTree struct {
	root           gokeepasslib.Group
	hasTemplates   bool
	templatesUUID  gokeepasslib.UUID
	hasRecycleBin  bool
	recycleBinUUID gokeepasslib.UUID
}

type MasterKey struct {
	Password    string
	KeyFileData []byte
}

func buildGroupTree(db *gokeepasslib.Database, model Model, config *KDBXConfig) (persistenceTree, error) {
	rootName := persistenceRootName(model)
	model = model.withSpecialGroupPaths(rootName)
	if err := model.validateKDBXGroupSections(rootName); err != nil {
		return persistenceTree{}, err
	}
	rootPath := []string{rootName}
	hasTemplates := len(model.TemplatesPath) > 0
	templatesPath := specialPersistencePath(model.TemplatesPath, rootName, templatesRoot)
	hasRecycleBin := len(model.RecycleBinPath) > 0
	recycleBinPath := specialPersistencePath(model.RecycleBinPath, rootName, recycleBinRoot)
	var templatesNode, recycleBinNode *groupNode
	identities := groupIdentityResolver{
		config: config, records: model.groupRecords,
		preferred: make(map[string]gokeepasslib.UUID), used: model.entryUUIDSet(),
	}
	if config != nil {
		identities.preferred[groupPathKey(templatesPath)] = config.TemplatesGroupUUID
		identities.preferred[groupPathKey(recycleBinPath)] = config.RecycleBinGroupUUID
	}
	root := newGroupNode(rootName, rootPath, identities)
	if hasTemplates {
		templatesNode = ensureGroupPath(root, templatesPath, identities)
	}
	if hasRecycleBin {
		recycleBinNode = ensureGroupPath(root, recycleBinPath, identities)
	}

	for _, entry := range model.Entries {
		path := regularPersistencePath(entry.Path, rootName)
		node := ensureGroupPath(root, path, identities)
		item := cloneEntry(entry)
		item.Path = path
		node.entries = append(node.entries, item)
	}
	for _, entry := range model.Templates {
		path := append(clonePath(templatesPath), templateRelativePath(entry.Path)...)
		node := ensureGroupPath(root, path, identities)
		item := cloneEntry(entry)
		item.Path = path
		node.entries = append(node.entries, item)
	}
	for _, entry := range model.RecycleBin {
		path := append(clonePath(recycleBinPath), recycleRelativePath(entry.Path, rootName)...)
		node := ensureGroupPath(root, path, identities)
		item := cloneEntry(entry)
		item.Path = path
		node.entries = append(node.entries, item)
	}
	for _, path := range model.Groups {
		ensureGroupPath(root, groupPersistencePath(path, rootName, templatesPath, recycleBinPath), identities)
	}

	group, err := marshalGroup(db, root)
	if err != nil {
		return persistenceTree{}, err
	}
	tree := persistenceTree{
		root:          group,
		hasTemplates:  hasTemplates,
		hasRecycleBin: hasRecycleBin,
	}
	if templatesNode != nil {
		tree.templatesUUID = templatesNode.uuid
	}
	if recycleBinNode != nil {
		tree.recycleBinUUID = recycleBinNode.uuid
	}
	return tree, nil
}

func persistenceRootName(model Model) string {
	if model.HasGroupRoot() {
		return model.RootGroupName
	}
	seen := persistenceRootCandidates(model)
	for _, preferred := range []string{keepassRoot, "Root"} {
		if seen[preferred] {
			return preferred
		}
	}
	if len(seen) == 1 {
		for name := range seen {
			return name
		}
	}
	return keepassRoot
}

func persistenceRootCandidates(model Model) map[string]bool {
	seen := map[string]bool{}
	for _, entry := range model.Entries {
		if len(entry.Path) > 0 {
			seen[entry.Path[0]] = true
		}
	}
	for _, entry := range model.RecycleBin {
		if len(entry.Path) > 0 && entry.Path[0] != recycleBinRoot {
			seen[entry.Path[0]] = true
		}
	}
	for _, path := range model.Groups {
		if len(path) == 0 || (path[0] == templatesRoot && len(model.Templates) > 0) || path[0] == recycleBinRoot {
			continue
		}
		seen[path[0]] = true
	}
	return seen
}

func specialPersistencePath(path []string, rootName, fallbackName string) []string {
	if len(path) > 1 && path[0] == rootName {
		return clonePath(path)
	}
	if len(path) > 1 && path[0] == keepassRoot && rootName != keepassRoot {
		return append([]string{rootName}, clonePath(path[1:])...)
	}
	return []string{rootName, fallbackName}
}

func regularPersistencePath(path []string, rootName string) []string {
	if len(path) == 0 {
		return []string{rootName}
	}
	if path[0] == rootName {
		return clonePath(path)
	}
	if path[0] == keepassRoot && rootName != keepassRoot {
		return append([]string{rootName}, clonePath(path[1:])...)
	}
	return append([]string{rootName}, clonePath(path)...)
}

func templateRelativePath(path []string) []string {
	if len(path) > 0 && path[0] == templatesRoot {
		return clonePath(path[1:])
	}
	return clonePath(path)
}

func recycleRelativePath(path []string, rootName string) []string {
	if len(path) > 0 && path[0] == rootName {
		return clonePath(path[1:])
	}
	if len(path) > 0 && path[0] == keepassRoot && rootName != keepassRoot {
		return clonePath(path[1:])
	}
	if len(path) > 0 && path[0] == recycleBinRoot {
		return clonePath(path[1:])
	}
	return clonePath(path)
}

func groupPersistencePath(path []string, rootName string, templatesPath, recycleBinPath []string) []string {
	switch {
	case len(path) == 0:
		return []string{rootName}
	case path[0] == templatesRoot:
		return append(clonePath(templatesPath), clonePath(path[1:])...)
	case path[0] == recycleBinRoot:
		return append(clonePath(recycleBinPath), clonePath(path[1:])...)
	case path[0] == rootName:
		return clonePath(path)
	case path[0] == keepassRoot && rootName != keepassRoot:
		return append([]string{rootName}, clonePath(path[1:])...)
	default:
		return append([]string{rootName}, clonePath(path)...)
	}
}

func hasSyntheticGroupPath(groups [][]string, name string) bool {
	for _, path := range groups {
		if len(path) > 0 && path[0] == name {
			return true
		}
	}
	return false
}

func ensureGroupPath(root *groupNode, path []string, identities groupIdentityResolver) *groupNode {
	if len(path) == 0 || path[0] != root.name {
		return root
	}
	node := root
	for i, segment := range path[1:] {
		child := node.children[segment]
		if child == nil {
			child = newGroupNode(segment, path[:i+2], identities)
			node.children[segment] = child
		}
		node = child
	}
	return node
}

func newGroupNode(name string, path []string, identities groupIdentityResolver) *groupNode {
	record := identities.resolve(path)
	return &groupNode{name: name, uuid: record.uuid, metadata: record.metadata, location: record.location, children: map[string]*groupNode{}}
}

func groupPathKey(path []string) string {
	return strings.Join(path, "\x00")
}

func isZeroUUID(uuid gokeepasslib.UUID) bool {
	return uuid == gokeepasslib.UUID{}
}

func LoadKDBXWithKey(r io.Reader, key MasterKey) (Model, error) {
	model, _, err := LoadKDBXWithConfig(r, key)
	return model, err
}

func LoadKDBXWithConfig(r io.Reader, key MasterKey) (Model, *KDBXConfig, error) {
	credentials, err := newCredentials(key)
	if err != nil {
		return Model{}, nil, err
	}

	db := gokeepasslib.NewDatabase()
	db.Credentials = credentials
	sourceHash := sha256.New()

	if err := gokeepasslib.NewDecoder(io.TeeReader(r, sourceHash)).Decode(db); err != nil {
		if isInvalidCredentialError(err) {
			return Model{}, nil, ErrInvalidMasterKey
		}
		return Model{}, nil, fmt.Errorf("decode kdbx: %w", err)
	}

	if err := db.UnlockProtectedEntries(); err != nil {
		return Model{}, nil, fmt.Errorf("unlock protected entries: %w", err)
	}

	duplicateEntryUUIDs := countDuplicateEntryUUIDs(db.Content.Root.Groups)
	invalidRecycleRootTree := repairInvalidRecycleRootTree(db)
	tree := loadTreeContextForDatabase(db)
	model := Model{RootGroupName: tree.rootName, groupRecords: make(map[string]groupRecord)}
	for _, object := range db.Content.Root.DeletedObjects {
		model.deletedObjects = rememberDeletion(model.deletedObjects, object.UUID, wrappedTime(object.DeletionTime))
	}
	for _, group := range db.Content.Root.Groups {
		if err := appendGroupEntries(&model, db, group, nil, nil, nil, groupCollectionEntries, &tree); err != nil {
			return Model{}, nil, fmt.Errorf("import KDBX entries: %w", err)
		}
	}
	model.RemoteProfiles, err = remoteProfilesFromMeta(db.Content.Meta)
	if err != nil {
		return Model{}, nil, err
	}
	imageDigest := sourceHash.Sum(nil)
	entryIDRepairs, err := model.repairEntryIDs(deterministicEntryIDGenerator(imageDigest))
	if err != nil {
		return Model{}, nil, fmt.Errorf("repair decoded KDBX entry IDs: %w", err)
	}
	model = model.repairGroupUUIDsFromImage(imageDigest)

	passkeyRecord, _ := passkeyRecordFromHeader(db.Header)
	config := &KDBXConfig{
		Header:                 cloneHeader(db.Header),
		InnerHeader:            cloneInnerHeader(db.Content.InnerHeader),
		GroupUUIDs:             tree.groupUUIDs,
		TemplatesGroupUUID:     tree.templatesUUID,
		RecycleBinGroupUUID:    tree.recycleBinUUID,
		LegacyMultiRootTree:    tree.legacyMultiRoot,
		InvalidRecycleRootTree: invalidRecycleRootTree,
		EntryIDRepairs:         entryIDRepairs,
		DuplicateEntryUUIDs:    duplicateEntryUUIDs,
		PasskeyUnlock:          passkeyRecord,
		PasskeyVaultKey:        passkeyVaultKeyFromMeta(db.Content.Meta),
		metadata:               databaseMetadataFromKDBX(db.Content.Meta),
		groupMetadata:          tree.groupMetadata,
	}
	normalizeAESKDFForInterop(config)
	return model, config, nil
}

func countDuplicateEntryUUIDs(groups []gokeepasslib.Group) int {
	seen := map[gokeepasslib.UUID]bool{}
	duplicates := 0
	var walk func([]gokeepasslib.Group)
	walk = func(groups []gokeepasslib.Group) {
		for _, group := range groups {
			for _, entry := range group.Entries {
				if isZeroUUID(entry.UUID) {
					continue
				}
				if seen[entry.UUID] {
					duplicates++
				} else {
					seen[entry.UUID] = true
				}
			}
			walk(group.Groups)
		}
	}
	walk(groups)
	return duplicates
}

func deterministicEntryIDGenerator(sourceHash []byte) func() (string, error) {
	var counter uint64
	return func() (string, error) {
		counter++
		hash := sha256.New()
		_, _ = hash.Write([]byte("KeePassGO KDBX entry ID repair\x00"))
		_, _ = hash.Write(sourceHash)
		var encodedCounter [8]byte
		binary.BigEndian.PutUint64(encodedCounter[:], counter)
		_, _ = hash.Write(encodedCounter[:])
		sum := hash.Sum(nil)
		return base64.StdEncoding.EncodeToString(sum[:16]), nil
	}
}

func repairInvalidRecycleRootTree(db *gokeepasslib.Database) bool {
	if db.Content == nil || db.Content.Root == nil || db.Content.Meta == nil || len(db.Content.Root.Groups) != 1 {
		return false
	}
	root := &db.Content.Root.Groups[0]
	meta := db.Content.Meta
	if !meta.RecycleBinEnabled.Bool || !root.UUID.Compare(meta.RecycleBinUUID) {
		return false
	}

	// A KeePass recycle bin must be a descendant of the database root. Older
	// KeePassGO builds could instead assign the root UUID to both the recycle-bin
	// metadata and a generated wrapper. Unwrap that exact invalid shape so all
	// entries remain visible, then clear the unusable recycle-bin designation.
	if len(root.Entries) == 0 && len(root.Groups) == 1 {
		wrapper := root.Groups[0]
		if wrapper.Name == recycleBinRoot && wrapper.UUID.Compare(root.UUID) {
			root.Entries = wrapper.Entries
			root.Groups = wrapper.Groups
		}
	}
	meta.RecycleBinEnabled = w.NewBoolWrapper(false)
	meta.RecycleBinUUID = gokeepasslib.UUID{}
	return true
}

func loadTreeContextForDatabase(db *gokeepasslib.Database) loadTreeContext {
	groups := db.Content.Root.Groups
	rootName, legacyMultiRoot := rootContextForGroups(groups)
	tree := loadTreeContext{
		rootName:        rootName,
		groupUUIDs:      map[string]gokeepasslib.UUID{},
		seenGroupUUIDs:  map[gokeepasslib.UUID]bool{},
		groupMetadata:   map[string]groupKDBXMetadata{},
		legacyMultiRoot: legacyMultiRoot,
	}

	if db.Content.Meta != nil {
		if uuid, ok := parseUUID(db.Content.Meta.EntryTemplatesGroup); ok && !isZeroUUID(uuid) && !isSoleDatabaseRootUUID(groups, uuid) {
			tree.templatesUUID = uuid
			tree.hasTemplates = true
		}
		if db.Content.Meta.RecycleBinEnabled.Bool &&
			!isZeroUUID(db.Content.Meta.RecycleBinUUID) &&
			!isSoleDatabaseRootUUID(groups, db.Content.Meta.RecycleBinUUID) {
			tree.recycleBinUUID = db.Content.Meta.RecycleBinUUID
			tree.hasRecycleBin = true
		}
	}
	if tree.legacyMultiRoot {
		for _, group := range groups {
			switch group.Name {
			case templatesRoot:
				if !tree.hasTemplates {
					tree.templatesUUID = group.UUID
					tree.hasTemplates = true
				}
			case recycleBinRoot:
				if !tree.hasRecycleBin {
					tree.recycleBinUUID = group.UUID
					tree.hasRecycleBin = true
				}
			}
		}
	}
	return tree
}

func isSoleDatabaseRootUUID(groups []gokeepasslib.Group, uuid gokeepasslib.UUID) bool {
	return len(groups) == 1 && groups[0].UUID.Compare(uuid)
}

func rootContextForGroups(groups []gokeepasslib.Group) (string, bool) {
	switch {
	case len(groups) == 1:
		return groups[0].Name, false
	case len(groups) > 1:
		for _, group := range groups {
			if group.Name == keepassRoot {
				return keepassRoot, true
			}
		}
		return groups[0].Name, true
	default:
		return keepassRoot, false
	}
}

func parseUUID(value string) (gokeepasslib.UUID, bool) {
	if strings.TrimSpace(value) == "" {
		return gokeepasslib.UUID{}, false
	}
	var uuid gokeepasslib.UUID
	if err := uuid.UnmarshalText([]byte(value)); err != nil {
		return gokeepasslib.UUID{}, false
	}
	return uuid, true
}

func customDataForModel(model Model, config *KDBXConfig) []gokeepasslib.CustomData {
	var customData []gokeepasslib.CustomData
	if config != nil && config.metadata != nil {
		customData = cloneCustomData(config.metadata.customData)
	}
	if len(model.RemoteProfiles) > 0 {
		content, err := json.Marshal(model.RemoteProfiles)
		if err == nil {
			customData = append(customData, gokeepasslib.CustomData{
				Key:   remoteProfilesKey,
				Value: string(content),
			})
		}
	}
	if config != nil && len(config.PasskeyVaultKey) == passkey.VaultKeySize {
		customData = append(customData, gokeepasslib.CustomData{
			Key:   _passkeyVaultKeyMetaKey,
			Value: base64.StdEncoding.EncodeToString(config.PasskeyVaultKey),
		})
	}
	return customData
}

func remoteProfilesFromMeta(meta *gokeepasslib.MetaData) ([]RemoteProfile, error) {
	if meta == nil {
		return nil, nil
	}
	var all []RemoteProfile
	for _, item := range meta.CustomData {
		if item.Key != remoteProfilesKey {
			continue
		}
		var profiles []*RemoteProfile
		if err := json.Unmarshal([]byte(item.Value), &profiles); err != nil || profiles == nil {
			return nil, ErrRemoteProfileMetadata
		}
		// Retain repeated items so synchronization can reject an ambiguous
		// ID instead of silently accepting the first definition.
		for _, profile := range profiles {
			if profile == nil || strings.TrimSpace(profile.ID) == "" {
				return nil, ErrRemoteProfileMetadata
			}
			all = append(all, *profile)
		}
	}
	return all, nil
}

func newCredentials(key MasterKey) (*gokeepasslib.DBCredentials, error) {
	switch {
	case key.Password != "" && len(key.KeyFileData) > 0:
		credentials, err := gokeepasslib.NewPasswordAndKeyDataCredentials(key.Password, key.KeyFileData)
		if err != nil {
			return nil, fmt.Errorf("build password+key credentials: %w", err)
		}
		return credentials, nil
	case len(key.KeyFileData) > 0:
		credentials, err := gokeepasslib.NewKeyDataCredentials(key.KeyFileData)
		if err != nil {
			return nil, fmt.Errorf("build key credentials: %w", err)
		}
		return credentials, nil
	default:
		return gokeepasslib.NewPasswordCredentials(key.Password), nil
	}
}

func cloneHeader(header *gokeepasslib.DBHeader) *gokeepasslib.DBHeader {
	if header == nil {
		return nil
	}

	out := *header
	out.RawData = nil
	if header.Signature != nil {
		signature := *header.Signature
		out.Signature = &signature
	}
	if header.FileHeaders != nil {
		fileHeaders := *header.FileHeaders
		fileHeaders.Comment = slices.Clone(header.FileHeaders.Comment)
		fileHeaders.CipherID = slices.Clone(header.FileHeaders.CipherID)
		fileHeaders.MasterSeed = slices.Clone(header.FileHeaders.MasterSeed)
		fileHeaders.TransformSeed = slices.Clone(header.FileHeaders.TransformSeed)
		fileHeaders.EncryptionIV = slices.Clone(header.FileHeaders.EncryptionIV)
		fileHeaders.ProtectedStreamKey = slices.Clone(header.FileHeaders.ProtectedStreamKey)
		fileHeaders.StreamStartBytes = slices.Clone(header.FileHeaders.StreamStartBytes)
		if header.FileHeaders.KdfParameters != nil {
			kdf := *header.FileHeaders.KdfParameters
			kdf.UUID = slices.Clone(header.FileHeaders.KdfParameters.UUID)
			kdf.SecretKey = slices.Clone(header.FileHeaders.KdfParameters.SecretKey)
			kdf.AssocData = slices.Clone(header.FileHeaders.KdfParameters.AssocData)
			if header.FileHeaders.KdfParameters.RawData != nil {
				kdf.RawData = cloneVariantDictionary(header.FileHeaders.KdfParameters.RawData)
			}
			fileHeaders.KdfParameters = &kdf
		}
		if header.FileHeaders.PublicCustomData != nil {
			fileHeaders.PublicCustomData = cloneVariantDictionary(header.FileHeaders.PublicCustomData)
		}
		out.FileHeaders = &fileHeaders
	}

	return &out
}

func cloneVariantDictionary(dict *gokeepasslib.VariantDictionary) *gokeepasslib.VariantDictionary {
	if dict == nil {
		return nil
	}

	out := &gokeepasslib.VariantDictionary{Version: dict.Version}
	out.Items = make([]*gokeepasslib.VariantDictionaryItem, 0, len(dict.Items))
	for _, item := range dict.Items {
		cloned := *item
		cloned.Name = slices.Clone(item.Name)
		cloned.Value = slices.Clone(item.Value)
		out.Items = append(out.Items, &cloned)
	}
	return out
}

func cloneInnerHeader(header *gokeepasslib.InnerHeader) *gokeepasslib.InnerHeader {
	if header == nil {
		return nil
	}

	// Binaries are regenerated from the model, never from the old index.
	return &gokeepasslib.InnerHeader{
		InnerRandomStreamID:  header.InnerRandomStreamID,
		InnerRandomStreamKey: slices.Clone(header.InnerRandomStreamKey),
	}
}

func randomBytes(length int) []byte {
	buf := make([]byte, length)
	_, _ = io.ReadFull(rand.Reader, buf)
	return buf
}

func isInvalidCredentialError(err error) bool {
	if errors.Is(err, gokeepasslib.ErrInvalidDatabaseOrCredentials) {
		return true
	}

	return strings.Contains(err.Error(), "Wrong password?")
}

func marshalChildGroups(db *gokeepasslib.Database, node *groupNode) ([]gokeepasslib.Group, error) {
	names := slices.Collect(maps.Keys(node.children))
	slices.SortFunc(names, compareGroupNames)

	var groups []gokeepasslib.Group
	for _, name := range names {
		child, err := marshalGroup(db, node.children[name])
		if err != nil {
			return nil, err
		}
		groups = append(groups, child)
	}

	return groups, nil
}

func marshalGroup(db *gokeepasslib.Database, node *groupNode) (gokeepasslib.Group, error) {
	group := gokeepasslib.NewGroup()
	group.UUID = node.uuid
	group.Name = node.name
	if node.metadata != nil {
		node.metadata.applyTo(&group)
	}
	if !node.location.IsZero() {
		group.Times.LocationChanged = &w.TimeWrapper{Time: node.location}
	}
	entries, err := marshalEntries(db, node.entries)
	if err != nil {
		return gokeepasslib.Group{}, err
	}
	children, err := marshalChildGroups(db, node)
	if err != nil {
		return gokeepasslib.Group{}, err
	}
	group.Entries, group.Groups = entries, children
	return group, nil
}

func compareGroupNames(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "Root":
		return -1
	case b == "Root":
		return 1
	case a == keepassRoot:
		return -1
	case b == keepassRoot:
		return 1
	case a == templatesRoot:
		return -1
	case b == templatesRoot:
		return 1
	case a == recycleBinRoot:
		return 1
	case b == recycleBinRoot:
		return -1
	case a < b:
		return -1
	default:
		return 1
	}
}

func marshalEntries(db *gokeepasslib.Database, entries []Entry) ([]gokeepasslib.Entry, error) {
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

	var out []gokeepasslib.Entry
	for _, entry := range entries {
		item, err := marshalEntry(db, entry)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}

	return out, nil
}

func marshalEntry(db *gokeepasslib.Database, entry Entry) (gokeepasslib.Entry, error) {
	item, err := marshalEntrySnapshot(db, entry)
	if err != nil {
		return gokeepasslib.Entry{}, err
	}
	var history gokeepasslib.History
	for _, historical := range FlatEntryHistory(entry.History) {
		snapshot, err := marshalEntrySnapshot(db, historical)
		if err != nil {
			return gokeepasslib.Entry{}, fmt.Errorf("write entry history: %w", err)
		}
		history.Entries = append(history.Entries, snapshot)
	}
	if len(history.Entries) > 0 {
		item.Histories = []gokeepasslib.History{history}
	}
	return item, nil
}

func marshalEntrySnapshot(db *gokeepasslib.Database, entry Entry) (gokeepasslib.Entry, error) {
	item := gokeepasslib.NewEntry()
	item.UUID = uuidForEntryID(entry.ID)
	if !entry.LocationChangedAt.IsZero() {
		locationChanged := w.TimeWrapper{Time: entry.LocationChangedAt.UTC()}
		item.Times.LocationChanged = &locationChanged
	}
	item.Tags = strings.Join(entry.Tags, "; ")
	item.Values = append(item.Values,
		value("Title", entry.Title),
		value("UserName", entry.Username),
		protectedValue("Password", entry.Password),
		value("URL", entry.URL),
		value("Notes", entry.Notes),
		value(keepassGOIDField, entry.ID),
	)

	keys := slices.Collect(maps.Keys(entry.Fields))
	slices.Sort(keys)
	for _, key := range keys {
		item.Values = append(item.Values, value(key, entry.Fields[key]))
	}
	entry.kdbxMetadata.applyTo(&item)

	attachmentNames := slices.Collect(maps.Keys(entry.Attachments))
	slices.Sort(attachmentNames)
	for _, name := range attachmentNames {
		ref, err := marshalAttachment(db, name, entry.Attachments[name], entry.kdbxMetadata)
		if err != nil {
			return gokeepasslib.Entry{}, err
		}
		item.Binaries = append(item.Binaries, ref)
	}

	return item, nil
}

func wrappedTime(value *w.TimeWrapper) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.Time.UTC()
}

// NewEntryID returns a cryptographically random identifier suitable for a new
// Entry. The result round-trips through uuidForEntryID without a hash fallback.
func NewEntryID() (string, error) {
	return newEntryID(rand.Reader)
}

func newEntryID(random io.Reader) (string, error) {
	var id [16]byte
	if _, err := io.ReadFull(random, id[:]); err != nil {
		return "", fmt.Errorf("generate entry ID: %w", err)
	}
	return base64.StdEncoding.EncodeToString(id[:]), nil
}

func uuidForEntryID(id string) gokeepasslib.UUID {
	if id != "" {
		var uuid gokeepasslib.UUID
		if err := uuid.UnmarshalText([]byte(id)); err == nil {
			return uuid
		}
	}

	sum := sha256.Sum256([]byte(id))
	var uuid gokeepasslib.UUID
	copy(uuid[:], sum[:len(uuid)])
	if id == "" {
		copy(uuid[:], time.Now().UTC().AppendFormat(nil, time.RFC3339Nano))
	}
	return uuid
}

func value(key, content string) gokeepasslib.ValueData {
	return gokeepasslib.ValueData{Key: key, Value: gokeepasslib.V{Content: content}}
}

func protectedValue(key, content string) gokeepasslib.ValueData {
	return gokeepasslib.ValueData{
		Key:   key,
		Value: gokeepasslib.V{Content: content, Protected: w.NewBoolWrapper(true)},
	}
}
