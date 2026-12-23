package session

import (
	"errors"
	"slices"

	"git.julianfamily.org/keepassgo/internal/vault"
)

// ErrRemoteEntryLocationConflict means WebDAV and the cache disagree on a
// group path without trustworthy ordering for the two locations.
var ErrRemoteEntryLocationConflict = errors.New("local and WebDAV entry locations differ without a newer location stamp; align the entry locations before syncing")

// ErrRemoteProfileConflict means both copies define the same profile ID
// differently, without a trusted shared baseline.
var ErrRemoteProfileConflict = errors.New("local and WebDAV settings differ for the same remote profile; reconcile the profile settings before syncing")

func mergeWebDAVPush(local, remote vault.Model) (vault.Model, error) {
	tree, err := vault.ReconcileGroupTrees(vault.Model{}, local, remote, false)
	if err != nil {
		return vault.Model{}, err
	}
	local, remote = tree.Local, tree.Peer
	resolved, err := reconcileWebDAVEntries(local, remote)
	if err != nil {
		return vault.Model{}, err
	}
	remote, err = remoteWithReconciledData(remote, resolved)
	if err != nil {
		return vault.Model{}, err
	}
	// Reconciliation has already resolved shared entries and preserved both
	// histories. The ordinary merge handles groups and recycle transitions.
	return checkedGroupMerge(mergePeerModels(resolved, remote))
}

func mergeWebDAVPull(base, local, remote vault.Model) (vault.Model, error) {
	// The saved local cache can contain changes never published to WebDAV.
	tree, err := vault.ReconcileGroupTrees(base, local, remote, false)
	if err != nil {
		return vault.Model{}, err
	}
	base, local, remote = tree.Base, tree.Local, tree.Peer
	resolved, err := reconcileWebDAVEntries(local, remote)
	if err != nil {
		return vault.Model{}, err
	}
	remote, err = remoteWithReconciledData(remote, resolved)
	if err != nil {
		return vault.Model{}, err
	}
	return checkedGroupMerge(mergeModels(base, resolved, remote))
}

func reconcileWebDAVEntries(local, remote vault.Model) (vault.Model, error) {
	var err error
	if local.Entries, err = reconcileWebDAVEntrySet(local.Entries, remote.Entries); err != nil {
		return vault.Model{}, err
	}
	if local.Templates, err = reconcileWebDAVEntrySet(local.Templates, remote.Templates); err != nil {
		return vault.Model{}, err
	}
	local.RecycleBin, err = reconcileWebDAVEntrySet(local.RecycleBin, remote.RecycleBin)
	return local, err
}

func reconcileWebDAVEntrySet(local, remote []vault.Entry) ([]vault.Entry, error) {
	remoteByID := mapEntries(remote)
	resolved := slices.Clone(local)
	for i, localEntry := range local {
		remoteEntry, shared := remoteByID[localEntry.ID]
		if !shared {
			continue
		}
		merged, err := reconcileWebDAVEntry(localEntry, remoteEntry)
		if err != nil {
			return nil, err
		}
		resolved[i] = merged
	}
	return resolved, nil
}

func remoteWithReconciledData(remote, resolved vault.Model) (vault.Model, error) {
	// The last local save is not the last common WebDAV revision. Only
	// combine profiles that agree or are present on just one side.
	remote.RemoteProfiles = slices.Clone(remote.RemoteProfiles)
	for _, profile := range resolved.RemoteProfiles {
		existing, err := remote.RemoteProfileByID(profile.ID)
		switch {
		case errors.Is(err, vault.ErrRemoteProfileNotFound):
			remote.RemoteProfiles = append(remote.RemoteProfiles, profile)
		case err != nil:
			return vault.Model{}, err
		case existing != profile:
			return vault.Model{}, ErrRemoteProfileConflict
		}
	}
	remote.Entries = copyResolvedEntries(remote.Entries, resolved.Entries)
	remote.Templates = copyResolvedEntries(remote.Templates, resolved.Templates)
	remote.RecycleBin = copyResolvedEntries(remote.RecycleBin, resolved.RecycleBin)
	return remote, nil
}

func copyResolvedEntries(entries, resolved []vault.Entry) []vault.Entry {
	byID := mapEntries(resolved)
	out := slices.Clone(entries)
	for i, entry := range entries {
		if merged, ok := byID[entry.ID]; ok {
			out[i] = merged
		}
	}
	return out
}

func reconcileWebDAVEntry(local, remote vault.Entry) (vault.Entry, error) {
	if !slices.Equal(local.Path, remote.Path) &&
		(local.LocationChangedAt.IsZero() || remote.LocationChangedAt.IsZero() || local.LocationChangedAt.Equal(remote.LocationChangedAt)) {
		return vault.Entry{}, ErrRemoteEntryLocationConflict
	}
	location := local
	if remote.LocationChangedAt.After(local.LocationChangedAt) {
		location = remote
	}

	// The saved cache is not a shared baseline after restart. When neither
	// side is a better-proven successor, keep the local head and archive
	// the other branch rather than replacing a possibly unpublished edit.
	head, peer := local, remote
	if entryAncestry(remote, local) > entryAncestry(local, remote) {
		head, peer = remote, local
	}
	head = mergeConflictedEntry(head, peer)
	head.Path, head.LocationChangedAt = location.Path, location.LocationChangedAt
	return head, nil
}

type ancestry int

const (
	noAncestry ancestry = iota
	truncatedAncestry
	completeAncestry
)

// entryAncestry requires a matching previous head and matching overlapping
// snapshots. A full preceding chain is stronger than a match against a
// pruned history. An equal-strength match both ways has no known ordering.
func entryAncestry(newer, older vault.Entry) ancestry {
	result := noAncestry
	for i, snapshot := range newer.History {
		if !sameHistoricalContents(snapshot, older) {
			continue
		}
		tail := newer.History[i+1:]
		n := min(len(tail), len(older.History))
		if !slices.EqualFunc(tail[:n], older.History[:n], sameHistoricalContents) {
			continue
		}
		if n == len(older.History) {
			return completeAncestry
		}
		// A truncated match is unconvincing if the alleged older branch
		// already records a version from at or after the proposed fork.
		// Shared snapshots in the aligned tail are expected, not a conflict.
		if !sharesBranchHistory(newer, older, newer.History[:i+1]) {
			result = truncatedAncestry
		}
	}
	return result
}

func sharesBranchHistory(newer, older vault.Entry, newerPrefix []vault.Entry) bool {
	return slices.ContainsFunc(older.History, func(snapshot vault.Entry) bool {
		return sameHistoricalContents(snapshot, newer) ||
			slices.ContainsFunc(newerPrefix, func(candidate vault.Entry) bool {
				return sameHistoricalContents(snapshot, candidate)
			})
	})
}

func sameHistoricalContents(a, b vault.Entry) bool {
	// Location is reconciled separately from content and is not an edit clock.
	a.LocationChangedAt = b.LocationChangedAt
	return a.SameHistoricalSnapshot(b)
}
