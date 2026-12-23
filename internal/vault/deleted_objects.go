package vault

import (
	"maps"
	"slices"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func (m Model) hasDeletion(id gokeepasslib.UUID) bool {
	_, found := m.deletedObjects[id]
	return found
}

func rememberDeletion(deleted map[gokeepasslib.UUID]time.Time, id gokeepasslib.UUID, when time.Time) map[gokeepasslib.UUID]time.Time {
	if isZeroUUID(id) {
		return deleted
	}
	if deleted == nil {
		deleted = make(map[gokeepasslib.UUID]time.Time)
	}
	if previous, ok := deleted[id]; !ok || when.After(previous) {
		deleted[id] = when
	}
	return deleted
}

func mergeDeletedObjects(left, right map[gokeepasslib.UUID]time.Time) map[gokeepasslib.UUID]time.Time {
	if len(right) == 0 {
		return left
	}
	merged := maps.Clone(left)
	for id, when := range right {
		merged = rememberDeletion(merged, id, when)
	}
	return merged
}

func marshalDeletedObjects(deleted map[gokeepasslib.UUID]time.Time, root gokeepasslib.Group) []gokeepasslib.DeletedObjectData {
	if len(deleted) == 0 {
		return nil
	}
	// An imported marker or a merge can leave a marker for a live object.
	// Do not export a deletion that could remove that object in another client.
	absent := maps.Clone(deleted)
	var keepLive func(gokeepasslib.Group)
	keepLive = func(group gokeepasslib.Group) {
		delete(absent, group.UUID)
		for _, entry := range group.Entries {
			delete(absent, entry.UUID)
		}
		for _, child := range group.Groups {
			keepLive(child)
		}
	}
	keepLive(root)

	ids := slices.SortedFunc(maps.Keys(absent), func(a, b gokeepasslib.UUID) int {
		return slices.Compare(a[:], b[:])
	})
	var objects []gokeepasslib.DeletedObjectData
	for _, id := range ids {
		objects = append(objects, gokeepasslib.DeletedObjectData{
			UUID: id, DeletionTime: &w.TimeWrapper{Time: absent[id]},
		})
	}
	return objects
}
