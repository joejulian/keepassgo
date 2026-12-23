package vault

import (
	"maps"
	"slices"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

// SameHistoricalSnapshot compares version contents, including the persisted
// location stamp. The parent supplies the identity; KDBX history does not
// carry each snapshot's original group path.
func (e Entry) SameHistoricalSnapshot(other Entry) bool {
	return e.Title == other.Title &&
		e.Username == other.Username &&
		e.Password == other.Password &&
		e.URL == other.URL &&
		e.Notes == other.Notes &&
		slices.Equal(e.Tags, other.Tags) &&
		maps.Equal(e.Fields, other.Fields) &&
		maps.EqualFunc(e.Attachments, other.Attachments, slices.Equal[[]byte]) &&
		sameHistoricalMetadata(e, other) &&
		e.LocationChangedAt.Equal(other.LocationChangedAt)
}

// The caller has already established that both snapshots contain the same
// fields and attachments. Ignore sidecar flags that would not be serialized.
func sameHistoricalMetadata(left, right Entry) bool {
	var a, b entryKDBXMetadata
	if left.kdbxMetadata != nil {
		a = *left.kdbxMetadata
	}
	if right.kdbxMetadata != nil {
		b = *right.kdbxMetadata
	}
	return a.expires == b.expires &&
		sameKDBXTime(a.expiryTime, b.expiryTime) &&
		sameAutoType(a.autoType, b.autoType) &&
		a.customIconUUID == b.customIconUUID &&
		sameOptionalValue(a.qualityCheck, b.qualityCheck) &&
		sameOptionalValue(a.previousParentGroup, b.previousParentGroup) &&
		slices.EqualFunc(a.customData, b.customData, sameCustomData) &&
		sameAttachmentProtection(left.Attachments, a.attachments, b.attachments) &&
		sameFieldProtection(left.Fields, a.protectedFields, b.protectedFields)
}

func sameKDBXTime(a, b *w.TimeWrapper) bool {
	if a == nil || b == nil {
		return a == b
	}
	// The encoding's Formatted bit and time zone are not part of the instant.
	return a.Time.Equal(b.Time)
}

func sameOptionalValue[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameAutoType(a, b gokeepasslib.AutoTypeData) bool {
	return a.Enabled == b.Enabled &&
		a.DataTransferObfuscation == b.DataTransferObfuscation &&
		a.DefaultSequence == b.DefaultSequence &&
		slices.Equal(a.Associations, b.Associations)
}

func sameCustomData(a, b gokeepasslib.CustomData) bool {
	return a.Key == b.Key && a.Value == b.Value && sameKDBXTime(a.LastModificationTime, b.LastModificationTime)
}

func sameAttachmentProtection(attachments map[string][]byte, a, b map[string]attachmentProtection) bool {
	for name := range attachments {
		if a[name].memoryFlags() != b[name].memoryFlags() {
			return false
		}
	}
	return true
}

func sameFieldProtection(fields map[string]string, a, b map[string]struct{}) bool {
	matches := func(name string) bool {
		_, protectedA := a[name]
		_, protectedB := b[name]
		return protectedA == protectedB
	}
	// Standard strings are emitted even when their value is empty.
	for _, name := range [...]string{"Title", "UserName", "Password", "URL", "Notes", keepassGOIDField} {
		if !matches(name) {
			return false
		}
	}
	for name := range fields {
		if !matches(name) {
			return false
		}
	}
	return true
}

// FlatEntryHistory retains the ordered top-level versions and recovers any
// otherwise missing snapshots from nested history written by older versions.
func FlatEntryHistory(history []Entry) []Entry {
	out := slices.Clone(history)
	for i := range out {
		out[i].History = nil
	}
	for _, snapshot := range history {
		appendNestedHistory(&out, snapshot.History)
	}
	return out
}

func appendNestedHistory(out *[]Entry, nested []Entry) {
	for _, version := range nested {
		snapshot := version
		snapshot.History = nil
		if !slices.ContainsFunc(*out, snapshot.SameHistoricalSnapshot) {
			*out = append(*out, snapshot)
		}
		appendNestedHistory(out, version.History)
	}
}
