package vault

import (
	"maps"
	"reflect"
	"slices"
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
		reflect.DeepEqual(e.kdbxMetadata, other.kdbxMetadata) &&
		e.LocationChangedAt.Equal(other.LocationChangedAt)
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
