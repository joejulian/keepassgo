package session

import (
	"slices"

	"git.julianfamily.org/keepassgo/internal/vault"
)

// mergeWebDAVPush keeps remote edits that are known successors of a stale
// local copy. Divergent edits still use the ordinary push conflict policy.
func mergeWebDAVPush(local, remote vault.Model) vault.Model {
	local = preferWebDAVDescendants(local, remote)
	remote = preferWebDAVDescendants(remote, local)
	return mergePeerModels(local, remote)
}

// preferWebDAVDescendants replaces existing entries only when the other
// image proves their ancestry. Additions and recycle/restore conflicts are
// still handled by the normal merge of each collection.
func preferWebDAVDescendants(model, peer vault.Model) vault.Model {
	model.Entries = preferEntryDescendants(model.Entries, peer.Entries)
	model.Templates = preferEntryDescendants(model.Templates, peer.Templates)
	model.RecycleBin = preferEntryDescendants(model.RecycleBin, peer.RecycleBin)
	return model
}

func preferEntryDescendants(entries, peer []vault.Entry) []vault.Entry {
	if len(entries) == 0 || len(peer) == 0 {
		return entries
	}
	peerByID := mapEntries(peer)
	merged := slices.Clone(entries)
	for i, entry := range entries {
		if candidate, ok := peerByID[entry.ID]; ok && descendsFromEntry(candidate, entry) {
			merged[i] = candidate
		}
	}
	return merged
}

// descendsFromEntry requires the full older version chain as a strict suffix
// of the newer one. A matching value somewhere in history is not enough:
// conflict history can include versions from a divergent branch.
func descendsFromEntry(newer, older vault.Entry) bool {
	offset := len(newer.History) - len(older.History) - 1
	if offset < 0 || !sameHistoricalSnapshot(newer.History[offset], older) {
		return false
	}
	return slices.EqualFunc(newer.History[offset+1:], older.History, sameHistoricalSnapshot)
}

func sameHistoricalSnapshot(a, b vault.Entry) bool {
	// The parent entry is already matched by ID. Stored history versions have
	// their own repaired IDs and inherit the current entry's group path on load.
	// Compare their contents and persisted location change time instead.
	a.ID, b.ID = "", ""
	a.History, b.History = nil, nil
	a.Path, b.Path = nil, nil
	return a.LocationChangedAt.Equal(b.LocationChangedAt) && entriesEqual(a, b)
}
