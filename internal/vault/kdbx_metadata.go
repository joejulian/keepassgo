package vault

import (
	"slices"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

// These are immutable snapshots of fields the model does not edit. Copy
// pointer-backed values when handing them to the encoder, which may mutate
// their format (for example, timestamp wrappers).
type databaseKDBXMetadata struct {
	name                     string
	nameChanged              *w.TimeWrapper
	description              string
	descriptionChanged       *w.TimeWrapper
	defaultUserName          string
	defaultUserNameChanged   *w.TimeWrapper
	color                    string
	memoryProtection         gokeepasslib.MemProtection
	maintenanceHistoryDays   int64
	historyMaxItems          int64
	historyMaxSize           int64
	forceMasterKeyChangeOnce *w.BoolWrapper
	customIcons              []gokeepasslib.CustomIcon
	customData               []gokeepasslib.CustomData
}

func databaseMetadataFromKDBX(meta *gokeepasslib.MetaData) *databaseKDBXMetadata {
	if meta == nil {
		return nil
	}
	var customData []gokeepasslib.CustomData
	for _, item := range meta.CustomData {
		// These records are owned by the model/config. In particular, do
		// not retain another copy of a removable passkey vault key.
		if item.Key != remoteProfilesKey && item.Key != _passkeyVaultKeyMetaKey {
			customData = append(customData, item)
		}
	}
	return &databaseKDBXMetadata{
		name:                     meta.DatabaseName,
		nameChanged:              cloneOptional(meta.DatabaseNameChanged),
		description:              meta.DatabaseDescription,
		descriptionChanged:       cloneOptional(meta.DatabaseDescriptionChanged),
		defaultUserName:          meta.DefaultUserName,
		defaultUserNameChanged:   cloneOptional(meta.DefaultUserNameChanged),
		color:                    meta.Color,
		memoryProtection:         meta.MemoryProtection,
		maintenanceHistoryDays:   meta.MaintenanceHistoryDays,
		historyMaxItems:          meta.HistoryMaxItems,
		historyMaxSize:           meta.HistoryMaxSize,
		forceMasterKeyChangeOnce: meta.MasterKeyChangeForceOnce,
		customIcons:              meta.CustomIcons,
		customData:               customData,
	}
}

func (m *databaseKDBXMetadata) applyTo(dst *gokeepasslib.MetaData) {
	if m == nil {
		return
	}
	dst.DatabaseName, dst.DatabaseNameChanged = m.name, cloneOptional(m.nameChanged)
	dst.DatabaseDescription, dst.DatabaseDescriptionChanged = m.description, cloneOptional(m.descriptionChanged)
	dst.DefaultUserName, dst.DefaultUserNameChanged = m.defaultUserName, cloneOptional(m.defaultUserNameChanged)
	dst.Color = m.color
	dst.MemoryProtection = m.memoryProtection
	dst.MaintenanceHistoryDays = m.maintenanceHistoryDays
	dst.HistoryMaxItems, dst.HistoryMaxSize = m.historyMaxItems, m.historyMaxSize
	dst.MasterKeyChangeForceOnce = cloneOptional(m.forceMasterKeyChangeOnce)
	dst.CustomIcons = slices.Clone(m.customIcons)
	for i := range dst.CustomIcons {
		icon := &dst.CustomIcons[i]
		icon.LastModificationTime = cloneOptional(icon.LastModificationTime)
	}
}

type groupKDBXMetadata struct {
	notes               string
	iconID              int64
	autoTypeSequence    string
	enableAutoType      w.NullableBoolWrapper
	enableSearching     w.NullableBoolWrapper
	customIconUUID      gokeepasslib.UUID
	previousParentGroup *gokeepasslib.UUID
	tags                string
	customData          []gokeepasslib.CustomData
}

func groupMetadataFromKDBX(group gokeepasslib.Group) groupKDBXMetadata {
	return groupKDBXMetadata{
		notes:               group.Notes,
		iconID:              group.IconID,
		autoTypeSequence:    group.DefaultAutoTypeSequence,
		enableAutoType:      group.EnableAutoType,
		enableSearching:     group.EnableSearching,
		customIconUUID:      group.CustomIconUUID,
		previousParentGroup: group.PreviousParentGroup,
		tags:                group.Tags,
		customData:          group.CustomData,
	}
}

func (m groupKDBXMetadata) applyTo(dst *gokeepasslib.Group) {
	dst.Notes = m.notes
	dst.IconID = m.iconID
	dst.DefaultAutoTypeSequence = m.autoTypeSequence
	dst.EnableAutoType = m.enableAutoType
	dst.EnableSearching = m.enableSearching
	dst.CustomIconUUID = m.customIconUUID
	dst.PreviousParentGroup = cloneOptional(m.previousParentGroup)
	dst.Tags = m.tags
	dst.CustomData = cloneCustomData(m.customData)
}

type entryKDBXMetadata struct {
	expires             w.BoolWrapper
	expiryTime          *w.TimeWrapper
	autoType            gokeepasslib.AutoTypeData
	customIconUUID      gokeepasslib.UUID
	qualityCheck        *w.BoolWrapper
	previousParentGroup *gokeepasslib.UUID
	customData          []gokeepasslib.CustomData
	attachments         map[string]attachmentProtection
	protectedFields     map[string]struct{}
}

// WithLocationFrom preserves the entry's contents and takes the placement,
// timestamp and KDBX previous-parent reference from the same source.
func (e Entry) WithLocationFrom(source Entry) Entry {
	e.Path, e.LocationChangedAt = slices.Clone(source.Path), source.LocationChangedAt
	var parent *gokeepasslib.UUID
	if source.kdbxMetadata != nil {
		parent = source.kdbxMetadata.previousParentGroup
	}
	if e.kdbxMetadata == nil {
		if parent != nil {
			e.kdbxMetadata = &entryKDBXMetadata{previousParentGroup: cloneOptional(parent)}
		}
	} else if !sameOptionalValue(e.kdbxMetadata.previousParentGroup, parent) {
		metadata := *e.kdbxMetadata
		metadata.previousParentGroup = cloneOptional(parent)
		e.kdbxMetadata = &metadata
	}
	return e
}

func entryMetadataFromKDBX(entry gokeepasslib.Entry, attachments map[string]attachmentProtection) *entryKDBXMetadata {
	var protectedFields map[string]struct{}
	for _, field := range entry.Values {
		if field.Key == "Password" || !field.Value.Protected.Bool {
			continue
		}
		if protectedFields == nil {
			protectedFields = make(map[string]struct{})
		}
		protectedFields[field.Key] = struct{}{}
	}
	if isZeroUUID(entry.CustomIconUUID) && entry.QualityCheck == nil && entry.PreviousParentGroup == nil &&
		len(entry.CustomData) == 0 && len(attachments) == 0 && len(protectedFields) == 0 && !hasEntryPreferences(entry) {
		return nil
	}
	return &entryKDBXMetadata{
		expires:             entry.Times.Expires,
		expiryTime:          cloneOptional(entry.Times.ExpiryTime),
		autoType:            cloneAutoType(entry.AutoType),
		customIconUUID:      entry.CustomIconUUID,
		qualityCheck:        entry.QualityCheck,
		previousParentGroup: entry.PreviousParentGroup,
		customData:          entry.CustomData,
		attachments:         attachments,
		protectedFields:     protectedFields,
	}
}

func hasEntryPreferences(entry gokeepasslib.Entry) bool {
	return entry.Times.Expires.Bool || entry.Times.ExpiryTime != nil ||
		entry.AutoType.Enabled.Bool || entry.AutoType.DataTransferObfuscation != 0 ||
		entry.AutoType.DefaultSequence != "" || len(entry.AutoType.Associations) != 0
}

func (m *entryKDBXMetadata) applyTo(dst *gokeepasslib.Entry) {
	if m == nil {
		return
	}
	// Expiration is a preference, not an edit or movement timestamp.
	dst.Times.Expires, dst.Times.ExpiryTime = m.expires, cloneOptional(m.expiryTime)
	dst.AutoType = cloneAutoType(m.autoType)
	dst.CustomIconUUID = m.customIconUUID
	dst.QualityCheck = cloneOptional(m.qualityCheck)
	dst.PreviousParentGroup = cloneOptional(m.previousParentGroup)
	dst.CustomData = cloneCustomData(m.customData)
	for i := range dst.Values {
		field := &dst.Values[i]
		if _, protected := m.protectedFields[field.Key]; protected {
			field.Value.Protected = w.NewBoolWrapper(true)
		}
	}
}

func cloneAutoType(src gokeepasslib.AutoTypeData) gokeepasslib.AutoTypeData {
	src.Associations = slices.Clone(src.Associations)
	return src
}

func cloneCustomData(src []gokeepasslib.CustomData) []gokeepasslib.CustomData {
	out := slices.Clone(src)
	for i := range out {
		out[i].LastModificationTime = cloneOptional(out[i].LastModificationTime)
	}
	return out
}

func cloneOptional[T any](value *T) *T {
	if value == nil {
		return nil
	}
	return new(*value)
}
