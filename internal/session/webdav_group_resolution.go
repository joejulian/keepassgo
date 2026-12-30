package session

import (
	"errors"
	"slices"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

// ErrRemoteSyncCacheUpdate indicates WebDAV was updated but the local cache
// update failed. Do not present this as a write-free failure.
var ErrRemoteSyncCacheUpdate = errors.New("remote sync succeeded but updating the local cache failed")

// ErrGroupResolutionUnavailable indicates that the reviewed change cannot be
// made safely using the current vaults.
var ErrGroupResolutionUnavailable = errors.New("folder conflict resolution is unavailable")

func (m *Manager) previewWebDAVGroupResolution(local, peer vault.Model, result WebDAVGroupDiagnostic) vault.GroupConflictPreview {
	display, ok := diagnosticCollisionDisplay(result)
	if !ok {
		return vault.GroupConflictPreview{}
	}
	preview := vault.PreviewGroupConflict(local, peer, display)
	preview.Path = slices.Clone(display.ResolvedPath)
	if preview.KeepBothName != "" {
		if _, _, err := m.resolvedWebDAVGroupModels(local, peer, display, vault.GroupConflictKeepBoth); err != nil {
			preview.KeepBothName = ""
		}
	}
	if preview.CanMerge {
		_, _, err := m.resolvedWebDAVGroupModels(local, peer, display, vault.GroupConflictMerge)
		preview.CanMerge = err == nil
	}
	return preview
}

// If two operations found different collisions, don't offer to fix only one.
func diagnosticCollisionDisplay(result WebDAVGroupDiagnostic) (vault.GroupPathCollisionDisplay, bool) {
	if len(result.LocalOnly) == 0 {
		return vault.GroupPathCollisionDisplay{}, false
	}
	conflict := result.LocalOnly[0]
	display := vault.GroupPathCollisionDisplay{ResolvedPath: conflict.ResolvedPath}
	for i, group := range conflict.Groups {
		display.Groups[i].LocalPath, display.Groups[i].PeerPath = group.LocalPath, group.WebDAVPath
	}
	for _, other := range result.LocalOnly[1:] {
		if !slices.Equal(conflict.ResolvedPath, other.ResolvedPath) {
			return display, false
		}
		for i, group := range conflict.Groups {
			if !slices.Equal(group.LocalPath, other.Groups[i].LocalPath) ||
				!slices.Equal(group.WebDAVPath, other.Groups[i].WebDAVPath) {
				return display, false
			}
		}
	}
	return display, true
}

func (m *Manager) resolvedWebDAVGroupModels(local, peer vault.Model, display vault.GroupPathCollisionDisplay, choice vault.GroupConflictChoice) (vault.Model, vault.Model, error) {
	local, err := vault.ResolveGroupConflict(local, peer, display, choice)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	tree, err := m.reconcilePeerGroupTrees(local, peer, nil)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	merged, err := mergeWebDAVPush(tree)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	cache := merged
	copyTreeLayout(&cache, local)
	if err := cache.ValidateGroupMerge(); err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	return merged, local, nil
}

// ResolveWebDAVGroupConflict applies an explicitly reviewed folder choice.
// No writes occur unless both the local revision and remote ETag still match.
func (m *Manager) ResolveWebDAVGroupConflict(
	revision MutationRevision, client webdav.Client, path string,
	diagnostic WebDAVGroupDiagnostic, choice vault.GroupConflictChoice,
) error {
	snapshot := m.SnapshotForSynchronization()
	if snapshot.SyncDiagnosticRevision() != revision || diagnostic.revision != revision ||
		snapshot.locked || !diagnostic.HasStrongRemoteVersion() {
		return ErrVaultSelectionChanged
	}
	client, ok := diagnosticWebDAVClient(client, path)
	if !ok || diagnostic.remoteTarget != diagnosticWebDAVTarget(client, path) {
		return ErrGroupResolutionUnavailable
	}
	display, ok := diagnosticCollisionDisplay(diagnostic)
	if !ok {
		return ErrGroupResolutionUnavailable
	}
	localPath, checkCache, err := snapshot.prepareRemoteBindingCacheCheck()
	if err != nil {
		if errors.Is(err, ErrVaultSelectionChanged) {
			return ErrVaultSelectionChanged
		}
		return ErrGroupResolutionUnavailable
	}
	peer, config, version, err := loadRemoteSource(client, path, snapshot.key)
	if err != nil {
		return ErrGroupResolutionUnavailable
	}
	if !diagnostic.MatchesRemoteVersion(version) {
		return webdav.ErrConflict
	}
	local, err := snapshot.currentModelForPersistence()
	if err != nil {
		return ErrGroupResolutionUnavailable
	}
	peer = normalizeUnderRoot(peer, snapshot.vaultRoot)
	preview := vault.PreviewGroupConflict(local, peer, display)
	if (choice == vault.GroupConflictKeepBoth && (preview.KeepBothName == "" || preview.KeepBothName != diagnostic.Resolution.KeepBothName)) ||
		(choice == vault.GroupConflictMerge && (!preview.CanMerge || !diagnostic.Resolution.CanMerge)) {
		return ErrGroupResolutionUnavailable
	}
	merged, current, err := snapshot.resolvedWebDAVGroupModels(local, peer, display, choice)
	if err != nil {
		return ErrGroupResolutionUnavailable
	}
	write, err := snapshot.prepareMergedRemoteBindingWrite(client, path, localPath, checkCache, merged, current, config, version)
	if err != nil {
		return ErrGroupResolutionUnavailable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || m.mutationRevision() != revision {
		return ErrVaultSelectionChanged
	}
	err = m.applyPreparedSynchronization(PreparedSynchronization{snapshot: snapshot, write: write})
	for _, safe := range []error{ErrVaultSelectionChanged, webdav.ErrConflict, ErrRemoteSyncCacheUpdate} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	if err != nil {
		return ErrGroupResolutionUnavailable
	}
	return nil
}
