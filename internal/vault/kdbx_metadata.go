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
		forceMasterKeyChangeOnce: meta.MasterKeyChangeForceOnce,
		customIcons:              meta.CustomIcons,
		customData:               customData,
	}
}

func (m *databaseKDBXMetadata) applyTo(dst *gokeepasslib.MetaData) {
	if m == nil {
		return
	}
	dst.MasterKeyChangeForceOnce = cloneOptional(m.forceMasterKeyChangeOnce)
	dst.CustomIcons = slices.Clone(m.customIcons)
	for i := range dst.CustomIcons {
		icon := &dst.CustomIcons[i]
		icon.LastModificationTime = cloneOptional(icon.LastModificationTime)
	}
}

type groupKDBXMetadata struct {
	customIconUUID      gokeepasslib.UUID
	previousParentGroup *gokeepasslib.UUID
	tags                string
	customData          []gokeepasslib.CustomData
}

func groupMetadataFromKDBX(group gokeepasslib.Group) groupKDBXMetadata {
	return groupKDBXMetadata{
		customIconUUID:      group.CustomIconUUID,
		previousParentGroup: group.PreviousParentGroup,
		tags:                group.Tags,
		customData:          group.CustomData,
	}
}

func (m groupKDBXMetadata) applyTo(dst *gokeepasslib.Group) {
	dst.CustomIconUUID = m.customIconUUID
	dst.PreviousParentGroup = cloneOptional(m.previousParentGroup)
	dst.Tags = m.tags
	dst.CustomData = cloneCustomData(m.customData)
}

type entryKDBXMetadata struct {
	customIconUUID      gokeepasslib.UUID
	qualityCheck        *w.BoolWrapper
	previousParentGroup *gokeepasslib.UUID
	customData          []gokeepasslib.CustomData
	attachments         map[string]attachmentProtection
	protectedFields     map[string]struct{}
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
		len(entry.CustomData) == 0 && len(attachments) == 0 && len(protectedFields) == 0 {
		return nil
	}
	return &entryKDBXMetadata{
		customIconUUID:      entry.CustomIconUUID,
		qualityCheck:        entry.QualityCheck,
		previousParentGroup: entry.PreviousParentGroup,
		customData:          entry.CustomData,
		attachments:         attachments,
		protectedFields:     protectedFields,
	}
}

func (m *entryKDBXMetadata) applyTo(dst *gokeepasslib.Entry) {
	if m == nil {
		return
	}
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
