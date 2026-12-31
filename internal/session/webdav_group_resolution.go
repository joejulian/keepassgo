package session

import (
	"errors"
	"maps"
	"reflect"
	"slices"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

// ErrRemoteSyncCacheUpdate indicates WebDAV was updated but the local cache
// update failed. Do not present this as a write-free failure.
var ErrRemoteSyncCacheUpdate = errors.New("remote sync succeeded but updating the local cache failed")

// ErrGroupResolutionUnavailable indicates that the reviewed change cannot be
// made safely using the current vaults.
var ErrGroupResolutionUnavailable = errors.New("folder conflict resolution is unavailable")

func (m *Manager) previewWebDAVGroupResolution(local, peer vault.Model, result WebDAVGroupDiagnostic) (vault.GroupConflictPreview, string) {
	const support = " Leave both copies unchanged and select Copy redacted report below to ask for help."
	display, ok := diagnosticCollisionDisplay(result)
	if !ok {
		return vault.GroupConflictPreview{}, "Opening and syncing found different folder conflicts. KeePassGO can't safely fix them one at a time." + support
	}
	pathOnly := vault.GroupConflictPreview{Path: slices.Clone(display.ResolvedPath)}
	if !result.HasStrongRemoteVersion() {
		return pathOnly, "WebDAV didn't provide a strong version identifier (ETag). KeePassGO can't check that no one else changed the remote vault before writing. Ask whoever manages WebDAV to enable strong ETags, then run Check Sync again." + support
	}
	preview := vault.PreviewGroupConflict(local, peer, display)
	preview.Path = pathOnly.Path
	if !safeGroupResolutionPolicies(local, peer) {
		return pathOnly, "Renaming the folder could change which credentials an API token can access, or restore an older token. KeePassGO won't change access as part of a folder repair." + support
	}
	if preview.KeepBothName == "" {
		return pathOnly, "KeePassGO couldn't verify that renaming the local folder would keep both folder trees intact." + support
	}
	var blocked string
	if preview.KeepBothName != "" {
		if _, _, err := m.resolvedWebDAVGroupModels(local, peer, display, vault.GroupConflictKeepBoth); err != nil {
			preview.KeepBothName = ""
			blocked = "The proposed rename didn't pass a trial sync. KeePassGO couldn't verify that both vaults would retain their contents and access rules." + support
		}
	}
	if preview.CanMerge {
		_, _, err := m.resolvedWebDAVGroupModels(local, peer, display, vault.GroupConflictMerge)
		preview.CanMerge = err == nil
	}
	return preview, blocked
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
	if !safeGroupResolutionPolicies(local, peer) {
		return vault.Model{}, vault.Model{}, ErrGroupResolutionUnavailable
	}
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
	if !safeGroupResolutionPolicies(local, merged) {
		return vault.Model{}, vault.Model{}, ErrGroupResolutionUnavailable
	}
	cache := merged
	copyTreeLayout(&cache, local)
	if err := cache.ValidateGroupMerge(); err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	// Encoding would repair conflicting or missing IDs independently in the
	// two outputs, including a history record colliding with a live entry.
	repairCheck := merged.Clone()
	if count, err := repairCheck.RepairEntryIDs(); err != nil || count != 0 {
		return vault.Model{}, vault.Model{}, ErrGroupResolutionUnavailable
	}
	return merged, local, nil
}

// A group policy follows names, not the folder UUID. Reassigning even a
// single path can grant a remote credential to an existing token.
func safeGroupResolutionPolicies(local, peer vault.Model) bool {
	tokens, err := apitokens.Entries(local)
	other, otherErr := apitokens.Entries(peer)
	if err != nil || otherErr != nil || !reflect.DeepEqual(tokens, other) {
		return false
	}
	localEntries, localOK := tokenEntryIDs(local)
	peerEntries, peerOK := tokenEntryIDs(peer)
	if !localOK || !peerOK || !maps.Equal(localEntries, peerEntries) {
		return false
	}
	for _, token := range tokens {
		for _, rule := range token.Policies {
			if rule.Resource.Kind == apitokens.ResourceGroup {
				return false
			}
		}
	}
	return true
}

func tokenEntryIDs(model vault.Model) (map[string]string, bool) {
	ids := make(map[string]string)
	for _, entry := range model.Entries {
		if entry.Fields[apitokens.FieldType] != apitokens.EntryTypeAPIToken {
			continue
		}
		id := entry.Fields[apitokens.FieldTokenID]
		if _, duplicate := ids[id]; id == "" || entry.ID == "" || duplicate {
			return nil, false
		}
		ids[id] = entry.ID
	}
	return ids, true
}

// ResolveWebDAVGroupConflict applies an explicitly reviewed folder choice.
// No writes occur unless both the local revision and remote ETag still match.
func (m *Manager) ResolveWebDAVGroupConflict(
	revision MutationRevision, client webdav.Client, path string,
	diagnostic WebDAVGroupDiagnostic, choice vault.GroupConflictChoice,
) error {
	_, err := m.ResolveWebDAVGroupConflictWithRevision(revision, client, path, diagnostic, choice)
	return err
}

// ResolveWebDAVGroupConflictWithRevision includes the committed revision so
// callers can distinguish a successful write from a subsequently edited vault.
func (m *Manager) ResolveWebDAVGroupConflictWithRevision(
	revision MutationRevision, client webdav.Client, path string,
	diagnostic WebDAVGroupDiagnostic, choice vault.GroupConflictChoice,
) (MutationRevision, error) {
	snapshot := m.SnapshotForSynchronization()
	if snapshot.SyncDiagnosticRevision() != revision || diagnostic.revision != revision ||
		snapshot.locked || !diagnostic.HasStrongRemoteVersion() {
		return MutationRevision{}, ErrVaultSelectionChanged
	}
	write, err := snapshot.prepareWebDAVGroupResolution(client, path, diagnostic, choice)
	if err != nil {
		return MutationRevision{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || m.mutationRevision() != revision {
		return MutationRevision{}, ErrVaultSelectionChanged
	}
	err = m.applyPreparedSynchronization(PreparedSynchronization{snapshot: snapshot, write: write})
	for _, safe := range []error{ErrRemoteSyncCacheUpdate, ErrVaultSelectionChanged, webdav.ErrConflict} {
		if errors.Is(err, safe) {
			return MutationRevision{}, safe
		}
	}
	if err != nil {
		return MutationRevision{}, ErrGroupResolutionUnavailable
	}
	return m.mutationRevision(), nil
}

func (m *Manager) prepareWebDAVGroupResolution(
	client webdav.Client, path string, diagnostic WebDAVGroupDiagnostic, choice vault.GroupConflictChoice,
) (func() error, error) {
	client, ok := diagnosticWebDAVClient(client, path)
	if !ok || diagnostic.remoteTarget != diagnosticWebDAVTarget(client, path) {
		return nil, ErrGroupResolutionUnavailable
	}
	display, ok := diagnosticCollisionDisplay(diagnostic)
	if !ok {
		return nil, ErrGroupResolutionUnavailable
	}
	localPath, checkCache, err := m.prepareRemoteBindingCacheCheck()
	if err != nil {
		if errors.Is(err, ErrVaultSelectionChanged) {
			return nil, ErrVaultSelectionChanged
		}
		return nil, ErrGroupResolutionUnavailable
	}
	peer, config, version, err := loadRemoteSource(client, path, m.key)
	if err != nil {
		return nil, ErrGroupResolutionUnavailable
	}
	if !diagnostic.MatchesRemoteVersion(version) {
		return nil, webdav.ErrConflict
	}
	local, err := m.currentModelForPersistence()
	if err != nil {
		return nil, ErrGroupResolutionUnavailable
	}
	peer = normalizeUnderRoot(peer, m.vaultRoot)
	preview := vault.PreviewGroupConflict(local, peer, display)
	if !groupResolutionChoiceStillMatches(choice, preview, diagnostic.Resolution) {
		return nil, ErrGroupResolutionUnavailable
	}
	merged, current, err := m.resolvedWebDAVGroupModels(local, peer, display, choice)
	if err != nil {
		return nil, ErrGroupResolutionUnavailable
	}
	write, err := m.prepareMergedRemoteBindingWrite(client, path, localPath, checkCache, merged, current, config, version)
	if err != nil {
		return nil, ErrGroupResolutionUnavailable
	}
	return write, nil
}

func groupResolutionChoiceStillMatches(choice vault.GroupConflictChoice, current, reviewed vault.GroupConflictPreview) bool {
	switch choice {
	case vault.GroupConflictKeepBoth:
		return current.KeepBothName != "" && current.KeepBothName == reviewed.KeepBothName
	case vault.GroupConflictMerge:
		return current.CanMerge && reviewed.CanMerge
	default:
		return false
	}
}
