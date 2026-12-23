package session

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"git.julianfamily.org/keepassgo/internal/passkey"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultview"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

var (
	ErrLocked                 = errors.New("vault is locked")
	ErrNoPath                 = errors.New("no vault path configured")
	ErrQuickUnlockUnavailable = errors.New("quick unlock is unavailable")
	ErrQuickUnlockFailed      = errors.New("quick unlock failed; full master key required")
	// ErrSynchronizationTargetChanged means a completed sync no longer matches the live vault.
	ErrSynchronizationTargetChanged = errors.New("vault changed before synchronization finished")
)

type Manager struct {
	model          vault.Model
	config         *vault.KDBXConfig
	path           string
	localBinding   *localVaultBinding
	key            vault.MasterKey
	vaultRoot      string
	locked         bool
	lockedSettings vault.SecuritySettings
	quickLocked    bool
	encoded        []byte
	// baseline is the persisted image eligible for a merge with the current key.
	baseline []byte
	// remoteClient is immutable while bound; its identity tracks that binding
	// across snapshots without matching a later open or adoption.
	remoteClient  *webdav.Client
	remotePath    string
	remoteVersion webdav.Version
	// remoteImage is the exact persisted remote revision, even if it can no
	// longer be used as a merge baseline. Like baseline, it is immutable.
	remoteImage []byte
	// previousRemoteKey opens the configured peer until the rotated key is
	// published. It is never persisted or retained across a full lock.
	previousRemoteKey *vault.MasterKey
	// Adopted targets and targets that supplied a strong ETag must keep
	// using conditional writes, even when PUT omits the next strong tag.
	requireRemoteETag bool
	lastRemotePush    *remotePushRevision
	warning           string
	syncDraftID       string
	syncTemplate      bool
}

// localVaultBinding identifies a local binding generation independently of its path.
// It must have nonzero size so distinct bindings have distinct addresses.
type localVaultBinding struct{ _ byte }

// A successful push is a common revision for its target, even if setup
// saves a different image to the local source before adopting the target.
type remotePushRevision struct {
	baseURL, path, username string
	image                   []byte
	version                 webdav.Version
}

type PreparedLocalOpen struct {
	Model     vault.Model
	Config    *vault.KDBXConfig
	Path      string
	Key       vault.MasterKey
	Encoded   []byte
	VaultRoot string
	Warning   string
}

type PreparedRemoteOpen struct {
	Model         vault.Model
	Config        *vault.KDBXConfig
	Client        webdav.Client
	Path          string
	Key           vault.MasterKey
	Encoded       []byte
	VaultRoot     string
	RemoteVersion webdav.Version
	Warning       string

	// A compatibility repair may replace the GET revision with an untagged PUT.
	requireRemoteETag bool
}

type PreparedUnlock struct {
	Model     vault.Model
	Config    *vault.KDBXConfig
	Key       vault.MasterKey
	VaultRoot string
	Warning   string
}

// PreparedSynchronization carries a synchronized snapshot on success, any
// validator requirement observed on failure, and confirmation of a remote PUT
// independently of whether the snapshot can be applied.
type PreparedSynchronization struct {
	manager            *Manager
	failedRemoteClient *webdav.Client
	cache              *synchronizationCache
	remotePut          *webdav.Version // Non-nil only after a confirmed PUT, even without an ETag.
}

func (m *Manager) SecuritySettings() vault.SecuritySettings {
	if m.locked {
		return m.lockedSettings
	}
	return vault.DetectSecuritySettings(m.config)
}

func (m *Manager) ConfigureSecurity(settings vault.SecuritySettings) error {
	if m.locked {
		return ErrLocked
	}
	config, err := vault.ApplySecuritySettings(configOrCurrent(m.config, nil), settings)
	if err != nil {
		return fmt.Errorf("configure security settings: %w", err)
	}
	m.config = config
	return nil
}

// ConfigureSecurityAndSave installs the changed settings only after their
// vault image is saved. On failure the caller can retry the same selection.
func (m *Manager) ConfigureSecurityAndSave(settings vault.SecuritySettings) error {
	next := *m
	if err := next.ConfigureSecurity(settings); err != nil {
		return err
	}
	if next.IsRemote() && next.remotePath != "" {
		if err := next.SaveRemote(); err != nil {
			return err
		}
	} else if err := next.saveLocalSecuritySettings(); err != nil {
		return err
	}
	*m = next
	return nil
}

func (m *Manager) saveLocalSecuritySettings() error {
	if m.path == "" {
		return ErrNoPath
	}
	// Preserve the existing symlink, if any, as for local synchronization.
	path, err := filepath.EvalSymlinks(m.path)
	if err != nil {
		return fmt.Errorf("resolve vault before saving security settings: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect settings save target: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("settings save target is not a regular file")
	}
	// An atomic rename needs directory access; also honor the same file
	// write permissions as an ordinary save without truncating the target.
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("check settings save target is writable: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close settings save target: %w", err)
	}
	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}
	if err := replaceFileAtomically(path, encoded); err != nil {
		return fmt.Errorf("save vault security settings: %w", err)
	}
	m.setPersistedBytes(encoded)
	return nil
}

// EnrollPasskey adds an OS-managed passkey or FIDO2 security key to the
// current vault configuration. The normal save or lock path persists it.
func (m *Manager) EnrollPasskey(enrollment passkey.Enrollment, prfOutput []byte) error {
	if m.locked {
		return ErrLocked
	}
	if !m.HasVault() {
		return fmt.Errorf("no vault is open")
	}

	var (
		config *vault.KDBXConfig
		err    error
	)
	if len(vault.PasskeyUnlockAuthenticators(m.config)) == 0 {
		config, err = vault.EnablePasskeyUnlock(m.config, m.key, enrollment, prfOutput, rand.Reader)
	} else {
		config, err = vault.EnrollPasskeyUnlock(m.config, enrollment, prfOutput, rand.Reader)
	}
	if err != nil {
		return fmt.Errorf("enroll passkey: %w", err)
	}
	m.config = config
	return nil
}

// PasskeyAuthenticators returns the authenticators enrolled for the current
// vault while it is unlocked.
func (m *Manager) PasskeyAuthenticators() []passkey.Enrollment {
	return vault.PasskeyUnlockAuthenticators(m.config)
}

// RemovePasskey revokes an authenticator from the current vault.
func (m *Manager) RemovePasskey(credentialID []byte) error {
	if m.locked {
		return ErrLocked
	}
	config, err := vault.RemovePasskeyUnlock(m.config, credentialID)
	if err != nil {
		return fmt.Errorf("remove passkey: %w", err)
	}
	m.config = config
	return nil
}

// PasskeyUnlockOptions reads the options that can unlock the current KDBX
// image without exposing encrypted vault contents.
func (m *Manager) PasskeyUnlockOptions() ([]passkey.Enrollment, error) {
	return vault.PasskeyUnlockOptions(bytes.NewReader(m.encoded))
}

// UnlockWithPasskey performs a full unlock without retaining a process-local
// master key from an earlier session.
func (m *Manager) UnlockWithPasskey(credentialID, prfOutput []byte) error {
	if !m.locked {
		return nil
	}
	prepared, err := PreparePasskeyUnlock(m.encoded, credentialID, prfOutput)
	if err != nil {
		return err
	}
	m.ApplyPreparedUnlock(prepared)
	return nil
}

func (m *Manager) Create(model vault.Model, key vault.MasterKey) error {
	storageRoot := vaultRootForModel(model)
	if !model.HasGroupRoot() {
		model.RootGroupName = storageRoot
	}
	root := vaultview.KeepassRoot
	model = normalizeUnderRoot(model, root).WithGroupRecords()
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, model, key, m.config); err != nil {
		return fmt.Errorf("encode new vault: %w", err)
	}

	m.model = model
	m.key = cloneMasterKey(key)
	m.localBinding = new(localVaultBinding)
	m.vaultRoot = root
	m.encoded = encoded.Bytes()
	m.baseline = nil
	m.clearPreviousRemoteKey()
	m.lastRemotePush = nil
	m.locked = false
	m.warning = ""
	return nil
}

func (m *Manager) HasVault() bool {
	return len(m.encoded) > 0 || m.path != "" || m.remotePath != ""
}

func (m *Manager) HasSaveTarget() bool {
	return m.path != "" || (m.remoteClient != nil && m.remotePath != "")
}

func (m *Manager) EncodedBytes() []byte {
	return append([]byte(nil), m.encoded...)
}

func (m *Manager) IsLocked() bool {
	return m.locked
}

// QuickUnlockAvailable reports whether the vault was locked automatically and
// can still be unlocked with process-local key material.
func (m *Manager) QuickUnlockAvailable() bool {
	return m.locked && m.quickLocked
}

// QuickUnlockSuffixAvailable reports whether the current quick-lock session
// has a password with at least three characters.
func (m *Manager) QuickUnlockSuffixAvailable() bool {
	return m.QuickUnlockAvailable() && len([]rune(m.key.Password)) >= 3
}

func (m *Manager) IsRemote() bool {
	return m.remoteClient != nil && m.remotePath != ""
}

func (m *Manager) Open(path string, key vault.MasterKey) error {
	prepared, err := PrepareLocalOpen(path, key)
	if err != nil {
		return err
	}
	m.ApplyPreparedLocalOpen(prepared)
	return nil
}

func (m *Manager) ConsumeWarning() string {
	warning := strings.TrimSpace(m.warning)
	m.warning = ""
	return warning
}

func (m *Manager) Save() error {
	if m.remoteClient != nil && m.remotePath != "" {
		return m.SaveRemote()
	}

	if m.path == "" {
		return ErrNoPath
	}

	return m.saveToPath(m.path)
}

func (m *Manager) OpenRemote(client webdav.Client, path string, key vault.MasterKey) error {
	prepared, err := PrepareRemoteOpen(client, path, key)
	if err != nil {
		return err
	}
	m.ApplyPreparedRemoteOpen(prepared)
	return nil
}

func (m *Manager) SaveRemote() error {
	if m.remoteClient == nil || m.remotePath == "" {
		return ErrNoPath
	}

	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}

	expected, err := m.expectedRemoteWriteVersion()
	if err != nil {
		return err
	}
	version, err := m.remoteClient.Save(m.remotePath, bytes.NewReader(encoded), expected)
	if err != nil {
		return fmt.Errorf("save remote %s: %w", m.remotePath, err)
	}

	m.setPersistedBytes(encoded)
	m.recordRemoteRevision(encoded, version)
	return nil
}

func (m *Manager) recordRemoteRevision(image []byte, version webdav.Version) {
	m.clearPreviousRemoteKey()
	m.remoteImage, m.remoteVersion = image, version
	m.observeRemoteVersion(version)
}

// observeRemoteVersion latches the requirement without adopting an ETag for
// a revision not yet known to match this session's persisted bytes.
func (m *Manager) observeRemoteVersion(version webdav.Version) {
	m.requireRemoteETag = m.requireRemoteETag || isStrongWebDAVETag(version.ETag)
}

func (m *Manager) openConfiguredRemote() ([]byte, webdav.Version, error) {
	image, version, err := m.remoteClient.Open(m.remotePath)
	m.observeRemoteVersion(version)
	return image, version, err
}

func (m *Manager) expectedRemoteWriteVersion() (webdav.Version, error) {
	if !m.requireRemoteETag || isStrongWebDAVETag(m.remoteVersion.ETag) {
		return m.remoteVersion, nil
	}
	// A GET-only ETag is safe to use for a direct save only if the
	// fetched file is the exact persisted revision, not an unsaved snapshot.
	image, version, err := m.openConfiguredRemote()
	if err != nil {
		return webdav.Version{}, fmt.Errorf("verify remote %s before save: %w", m.remotePath, err)
	}
	if len(m.remoteImage) == 0 || !bytes.Equal(image, m.remoteImage) || !isStrongWebDAVETag(version.ETag) {
		return webdav.Version{}, fmt.Errorf("cannot verify revision of remote %s for save: %w", m.remotePath, webdav.ErrConflict)
	}
	return version, nil
}

func (m *Manager) Synchronize() error {
	switch {
	case m.remoteClient != nil && m.remotePath != "":
		remotePut, err := m.synchronizeRemote()
		return (PreparedSynchronization{remotePut: remotePut}).localUpdateError(err)
	case m.path != "":
		return m.synchronizeLocal()
	default:
		return ErrNoPath
	}
}

// PrepareSynchronization performs the current session's configured
// synchronization against an isolated snapshot. The caller may run it in a
// worker goroutine while the live Manager remains safe for UI reads.
// Apply its result even on error to retain any validator requirement observed
// for the same remote binding.
func PrepareSynchronization(current *Manager) (PreparedSynchronization, error) {
	if current == nil {
		return PreparedSynchronization{}, fmt.Errorf("session manager is required")
	}
	prepared := current.cloneForBackground()
	if prepared.remoteClient == nil || prepared.remotePath == "" {
		cache, err := captureSynchronizationCache(prepared.path)
		if err != nil {
			return PreparedSynchronization{}, err
		}
		if err := prepared.mergeLocalSynchronization(cache.original); err != nil {
			return PreparedSynchronization{}, err
		}
		return PreparedSynchronization{manager: &prepared, cache: cache}, nil
	}
	remotePut, err := prepared.synchronizeRemote()
	result := PreparedSynchronization{remotePut: remotePut}
	if err != nil {
		if prepared.requireRemoteETag {
			result.failedRemoteClient = prepared.remoteClient
		}
		return result, result.localUpdateError(err)
	}
	result.manager = &prepared
	return result, nil
}

// PrepareRemoteBindingSynchronization merges and publishes a single WebDAV
// revision. Only ApplyPreparedSynchronization may publish the local cache.
func PrepareRemoteBindingSynchronization(
	current *Manager,
	client webdav.Client,
	path string,
) (PreparedSynchronization, error) {
	if current == nil {
		return PreparedSynchronization{}, fmt.Errorf("session manager is required")
	}
	prepared := current.cloneForBackground()
	cache, err := captureSynchronizationCache(prepared.path)
	if err != nil {
		return PreparedSynchronization{}, err
	}
	// Unlike a local-file sync, the saved-binding merge does not incorporate
	// edits from a second local writer. Do not publish from an already stale base.
	if !bytes.Equal(cache.original, prepared.baseline) {
		return PreparedSynchronization{}, ErrSynchronizationTargetChanged
	}
	version, err := prepared.prepareRemoteBindingMerge(client, path)
	if err != nil {
		return PreparedSynchronization{}, err
	}
	return PreparedSynchronization{manager: &prepared, cache: cache, remotePut: &version}, nil
}

func (m *Manager) prepareRemoteBindingMerge(client webdav.Client, path string) (webdav.Version, error) {
	remote, config, version, err := loadRemoteSource(client, path, m.key)
	if err != nil {
		return webdav.Version{}, err
	}
	if !isStrongWebDAVETag(version.ETag) {
		return webdav.Version{}, fmt.Errorf("saved WebDAV sync requires a strong ETag to avoid overwriting a newer remote vault")
	}
	merged, current, err := m.mergedForWebDAVPush(remote)
	if err != nil {
		return webdav.Version{}, err
	}
	if err := m.checkSynchronizationDraft(merged); err != nil {
		return webdav.Version{}, err
	}
	local := merged
	copyTreeLayout(&local, current)
	if err := local.ValidateGroupMerge(); err != nil {
		return webdav.Version{}, err
	}
	encodedLocal, err := encodeModelWithConfig(local, m.key, m.config)
	if err != nil {
		return webdav.Version{}, err
	}
	nextVersion, err := saveModelToRemote(client, path, merged, m.key, configOrCurrent(config, m.config), version)
	if err != nil {
		return webdav.Version{}, err
	}
	m.model, m.locked = local, false
	m.setPersistedBytes(encodedLocal)
	return nextVersion, nil
}

// TargetChanged reports a stale result without implying that a confirmed PUT
// was rolled back.
func (p PreparedSynchronization) TargetChanged() error {
	return p.localUpdateError(ErrSynchronizationTargetChanged)
}

// DiscardError reports a confirmed remote side effect when the originating
// action is no longer current. It never applies the prepared changes.
func (p PreparedSynchronization) DiscardError() error {
	if p.remotePut == nil {
		return nil
	}
	return p.TargetChanged()
}

func (p PreparedSynchronization) localUpdateError(err error) error {
	if err == nil || p.remotePut == nil {
		return err
	}
	if p.cache != nil {
		return fmt.Errorf("remote vault was published, but the local cache was not updated: %w", err)
	}
	return fmt.Errorf("remote vault was published, but the local session was not updated: %w", err)
}

func isStrongWebDAVETag(tag string) bool {
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for _, octet := range []byte(tag[1 : len(tag)-1]) {
		if octet <= ' ' || octet == '"' || octet == 0x7f {
			return false
		}
	}
	return true
}

// ApplyPreparedSynchronization transfers a successful snapshot only if it still
// matches the live binding. A failed sync can only latch a validator requirement
// on the same remote binding. Callers must invoke it on the UI thread.
func (m *Manager) ApplyPreparedSynchronization(prepared PreparedSynchronization) error {
	next := prepared.manager
	if next == nil {
		if prepared.failedRemoteClient != nil && m.remoteClient == prepared.failedRemoteClient {
			m.requireRemoteETag = true
		}
		return nil
	}
	if m.remoteClient != next.remoteClient || m.localBinding != next.localBinding || m.path != next.path {
		return prepared.TargetChanged()
	}
	if prepared.cache != nil {
		if err := prepared.cache.publish(next.encoded); err != nil {
			return prepared.localUpdateError(err)
		}
	}
	requireRemoteETag := next.requireRemoteETag || m.requireRemoteETag
	if m.locked {
		m.encoded = next.encoded
		m.baseline = next.baseline
		m.remoteImage = next.remoteImage
		m.remoteVersion = next.remoteVersion
		if next.previousRemoteKey == nil {
			m.clearPreviousRemoteKey()
		}
		m.requireRemoteETag = requireRemoteETag
		m.lockedSettings = next.SecuritySettings()
		return nil
	}
	m.clearPreviousRemoteKey()
	*m = *next
	m.requireRemoteETag = requireRemoteETag
	m.syncDraftID = ""
	m.syncTemplate = false
	return nil
}

// SnapshotForSynchronization creates an isolated session on which callers
// can stage edits without changing the live model or its merge baseline.
func (m *Manager) SnapshotForSynchronization() *Manager {
	snapshot := m.cloneForBackground()
	return &snapshot
}

// ProtectSynchronizationDraft requires the edited item to survive the merge.
// Use it on a snapshot created for a single synchronization.
func (m *Manager) ProtectSynchronizationDraft(id string, template bool) {
	m.syncDraftID = id
	m.syncTemplate = template
}

func (m *Manager) checkSynchronizationDraft(merged vault.Model) error {
	if m.syncDraftID == "" {
		return nil
	}
	entries := merged.Entries
	staged := m.model.Entries
	if m.syncTemplate {
		entries = merged.Templates
		staged = m.model.Templates
	}
	for _, draft := range staged {
		if draft.ID != m.syncDraftID {
			continue
		}
		for _, entry := range entries {
			if entry.ID != draft.ID {
				continue
			}
			entry.History, draft.History = nil, nil
			if entriesEqual(entry, draft) {
				return nil
			}
			return errors.New("another client changed this entry; the draft is still open")
		}
		break
	}
	return errors.New("another client removed the entry; the draft is still open")
}

func (m *Manager) cloneForBackground() Manager {
	clone := *m
	clone.model = cloneModel(m.model)
	clone.encoded = slices.Clone(m.encoded)
	clone.key.KeyFileData = slices.Clone(m.key.KeyFileData)
	if m.previousRemoteKey != nil {
		key := cloneMasterKey(*m.previousRemoteKey)
		clone.previousRemoteKey = &key
	}
	if m.config != nil {
		// Lock can clear the live passkey vault key while this already
		// authorized snapshot is still running. Do not share key storage.
		config := *m.config
		config.PasskeyVaultKey = slices.Clone(config.PasskeyVaultKey)
		clone.config = &config
	}
	return clone
}

func (m *Manager) SynchronizeFromLocal(path string) error {
	other, _, err := loadLocalSource(path, m.key)
	if err != nil {
		return err
	}
	merged, err := m.mergedFromPeer(other)
	if err != nil {
		return err
	}
	return m.persistMergedToCurrentSource(merged)
}

func (m *Manager) SynchronizeFromLocalBytes(name string, content []byte) error {
	other, _, err := loadLocalSourceBytes(name, content, m.key)
	if err != nil {
		return err
	}
	merged, err := m.mergedFromPeer(other)
	if err != nil {
		return err
	}
	return m.persistMergedToCurrentSource(merged)
}

func (m *Manager) SynchronizeToLocal(path string) error {
	other, config, err := loadLocalSourceOrEmpty(path, m.key)
	if err != nil {
		return err
	}
	merged, current, err := m.mergedToPeer(other)
	if err != nil {
		return err
	}
	merged = normalizeUnderRoot(merged, m.vaultRoot)
	local := merged
	copyTreeLayout(&local, current)
	if err := local.ValidateGroupMerge(); err != nil {
		return err
	}
	if err := saveModelToLocal(path, merged, m.key, configOrCurrent(config, m.config)); err != nil {
		return err
	}
	m.model = local
	m.locked = false
	return nil
}

func (m *Manager) SynchronizeFromRemote(client webdav.Client, path string) error {
	slog.Info("vault synchronization started", "operation", "pull", "source", "webdav")
	other, config, version, err := loadRemoteSource(client, path, m.key)
	if err != nil {
		return err
	}
	merged, err := m.mergedForWebDAVPull(other)
	if err != nil {
		return err
	}
	if needsCompatibilityRepair(config) {
		logVaultModel("vault compatibility repair started", "pull", "webdav", other)
		migrated, err := encodeModelWithConfig(other, m.key, config)
		if err != nil {
			return fmt.Errorf("encode remote %s compatibility repair: %w", path, err)
		}
		if _, err := client.Save(path, bytes.NewReader(migrated), version); err != nil {
			return fmt.Errorf("save remote %s compatibility repair: %w", path, err)
		}
		logVaultModel("vault compatibility repair saved", "pull", "webdav", other)
	}
	if err := m.persistMergedToCurrentSource(merged); err != nil {
		return err
	}
	logVaultModel("vault synchronization completed", "pull", "webdav", merged)
	return nil
}

func (m *Manager) SynchronizeToRemote(client webdav.Client, path string) error {
	slog.Info("vault synchronization started", "operation", "push", "source", "webdav")
	other, config, version, err := loadRemoteSourceOrEmpty(client, path, m.key)
	if err != nil {
		return err
	}
	merged, current, err := m.mergedForWebDAVPush(other)
	if err != nil {
		return err
	}
	merged = normalizeUnderRoot(merged, m.vaultRoot)
	local := merged
	copyTreeLayout(&local, current)
	if err := local.ValidateGroupMerge(); err != nil {
		return err
	}
	if _, err := encodeModelWithConfig(local, m.key, m.config); err != nil {
		return fmt.Errorf("encode current vault before WebDAV push: %w", err)
	}
	image, err := encodeModelWithConfig(merged, m.key, configOrCurrent(config, m.config))
	if err != nil {
		return err
	}
	written, err := client.Save(path, bytes.NewReader(image), version)
	if err != nil {
		return fmt.Errorf("save synchronized remote %s: %w", path, err)
	}
	m.lastRemotePush = &remotePushRevision{
		baseURL: client.BaseURL, path: path, username: client.Username, image: image, version: written,
	}
	m.model = local
	m.locked = false
	logVaultModel("vault synchronization completed", "push", "webdav", merged)
	return nil
}

// AdoptRemoteTarget binds to the revision actually written by the preceding
// push. A newer peer revision must be merged, never adopted as the baseline.
func (m *Manager) AdoptRemoteTarget(client webdav.Client, path string) error {
	if m.locked {
		return ErrLocked
	}
	pushed := m.lastRemotePush
	if pushed == nil || pushed.baseURL != client.BaseURL || pushed.path != path || pushed.username != client.Username {
		return fmt.Errorf("cannot adopt remote %s without a matching successful push", path)
	}
	m.remoteClient = &client
	m.localBinding = nil
	m.remotePath = path
	m.requireRemoteETag = true
	m.recordRemoteRevision(pushed.image, pushed.version)
	m.path = ""
	m.baseline = pushed.image
	m.lastRemotePush = nil
	return nil
}

func (m *Manager) SaveAs(path string) error {
	if err := m.saveToPath(path); err != nil {
		return err
	}

	if !m.IsRemote() && m.path != path {
		m.localBinding = new(localVaultBinding)
	}
	m.path = path
	return nil
}

func (m *Manager) Replace(model vault.Model) {
	root := m.vaultRoot
	if root == "" {
		root = vaultview.KeepassRoot
	}
	if !model.HasGroupRoot() {
		model.RootGroupName = m.model.RootGroupName
	}
	if len(model.TemplatesPath) == 0 {
		model.TemplatesPath = slices.Clone(m.model.TemplatesPath)
	}
	if len(model.RecycleBinPath) == 0 {
		model.RecycleBinPath = slices.Clone(m.model.RecycleBinPath)
	}
	m.model = normalizeUnderRoot(model, root).WithGroupRecordsFrom(m.model)
	m.vaultRoot = root
	m.locked = false
}

func (m *Manager) Current() (vault.Model, error) {
	if m.locked {
		return vault.Model{}, ErrLocked
	}

	return m.model, nil
}

func (m *Manager) Lock() error {
	if m.locked {
		if m.quickLocked {
			m.clearQuickUnlockKey()
		}
		return nil
	}
	if err := m.encodeForLock(); err != nil {
		return err
	}
	m.clearQuickUnlockKey()
	return nil
}

// QuickLock encrypts and removes the live vault model while retaining its
// master key only in this process for an explicitly requested quick unlock.
func (m *Manager) QuickLock() error {
	if m.locked {
		return nil
	}
	if err := m.encodeForLock(); err != nil {
		return err
	}
	m.quickLocked = true
	return nil
}

func (m *Manager) encodeForLock() error {
	var encoded bytes.Buffer
	model := normalizeUnderRoot(m.model, m.vaultRoot)
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, model, m.key, m.config); err != nil {
		return fmt.Errorf("encode vault for lock: %w", err)
	}

	m.encoded = encoded.Bytes()
	m.model = vault.Model{}
	m.dropDecodedConfig()
	m.locked = true
	return nil
}

func (m *Manager) clearQuickUnlockKey() {
	m.key.Password = ""
	clear(m.key.KeyFileData)
	m.key.KeyFileData = nil
	m.clearPreviousRemoteKey()
	m.quickLocked = false
}

func (m *Manager) clearPreviousRemoteKey() {
	if m.previousRemoteKey != nil {
		clear(m.previousRemoteKey.KeyFileData)
		*m.previousRemoteKey = vault.MasterKey{}
		m.previousRemoteKey = nil
	}
}

func (m *Manager) dropDecodedConfig() {
	m.lockedSettings = vault.DetectSecuritySettings(m.config)
	if m.config != nil {
		clear(m.config.PasskeyVaultKey)
		m.config = nil
	}
}

func (m *Manager) Unlock(key vault.MasterKey) error {
	prepared, err := PrepareUnlock(m.encoded, key)
	if err != nil {
		return err
	}
	m.ApplyPreparedUnlock(prepared)
	return nil
}

// QuickUnlock unlocks a quick-locked vault with the master key retained only
// by the current process.
func (m *Manager) QuickUnlock() error {
	if !m.QuickUnlockAvailable() {
		return ErrQuickUnlockUnavailable
	}
	prepared, err := PrepareUnlock(m.encoded, m.key)
	if err != nil {
		m.clearQuickUnlockKey()
		return fmt.Errorf("quick unlock vault: %w", err)
	}
	m.ApplyPreparedUnlock(prepared)
	return nil
}

// QuickUnlockWithSuffix attempts quick unlock with the final three password
// characters. A mismatch destroys the retained key so another quick-unlock
// attempt cannot be made.
func (m *Manager) QuickUnlockWithSuffix(suffix string) error {
	if !m.QuickUnlockSuffixAvailable() {
		return ErrQuickUnlockUnavailable
	}
	passwordRunes := []rune(m.key.Password)
	want := string(passwordRunes[len(passwordRunes)-3:])
	if subtle.ConstantTimeCompare([]byte(suffix), []byte(want)) != 1 {
		m.clearQuickUnlockKey()
		return ErrQuickUnlockFailed
	}
	return m.QuickUnlock()
}

func PrepareLocalOpen(path string, key vault.MasterKey) (PreparedLocalOpen, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return PreparedLocalOpen{}, fmt.Errorf("read %s: %w", path, err)
	}
	return prepareLocalOpenContent(path, content, key)
}

// LocalPasskeyUnlockOptions reads the public passkey metadata from a local
// KDBX file without decrypting its protected contents.
func LocalPasskeyUnlockOptions(path string) ([]passkey.Enrollment, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close()

	options, err := vault.PasskeyUnlockOptions(file)
	if err != nil {
		return nil, fmt.Errorf("read passkey unlock options from %s: %w", path, err)
	}
	return options, nil
}

// PrepareLocalPasskeyOpen unwraps a local KDBX master key with authenticator
// output and decodes the same file snapshot into a result for the UI thread.
func PrepareLocalPasskeyOpen(path string, credentialID, prfOutput []byte) (PreparedLocalOpen, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return PreparedLocalOpen{}, fmt.Errorf("read %s: %w", path, err)
	}
	key, err := vault.UnlockMasterKeyWithPasskey(bytes.NewReader(content), credentialID, prfOutput)
	if err != nil {
		return PreparedLocalOpen{}, fmt.Errorf("unlock %s with passkey: %w", path, err)
	}
	defer clear(key.KeyFileData)
	return prepareLocalOpenContent(path, content, key)
}

func prepareLocalOpenContent(path string, content []byte, key vault.MasterKey) (PreparedLocalOpen, error) {
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return PreparedLocalOpen{}, fmt.Errorf("open %s: %w", path, err)
	}
	logVaultModel("vault opened", "open", "local", model)
	warning := normalizationWarning(config)
	if needsCompatibilityRepair(config) {
		logVaultModel("vault compatibility repair started", "open", "local", model)
		migrated, err := encodeModelWithConfig(model, key, config)
		if err == nil {
			err = replaceFileAtomically(path, migrated)
		}
		if err != nil {
			slog.Warn("vault compatibility repair could not be saved", "source", "local")
			warning = migrationDeferredWarning(err)
		} else {
			logVaultModel("vault compatibility repair saved", "open", "local", model)
			content = migrated
			config.LegacyMultiRootTree = false
			config.InvalidRecycleRootTree = false
			config.EntryIDRepairs = 0
			config.DuplicateEntryUUIDs = 0
		}
	}
	return PreparedLocalOpen{
		Model:     normalizeUnderRoot(model, vaultview.KeepassRoot),
		Config:    config,
		Path:      path,
		Key:       cloneMasterKey(key),
		Encoded:   content,
		VaultRoot: vaultview.KeepassRoot,
		Warning:   warning,
	}, nil
}

func PrepareRemoteOpen(client webdav.Client, path string, key vault.MasterKey) (PreparedRemoteOpen, error) {
	content, version, err := client.Open(path)
	if err != nil {
		return PreparedRemoteOpen{}, fmt.Errorf("open remote %s: %w", path, err)
	}
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return PreparedRemoteOpen{}, fmt.Errorf("decode remote %s: %w", path, err)
	}
	logVaultModel("vault opened", "open", "webdav", model)
	requireRemoteETag := isStrongWebDAVETag(version.ETag)
	warning := normalizationWarning(config)
	if needsCompatibilityRepair(config) {
		logVaultModel("vault compatibility repair started", "open", "webdav", model)
		migrated, err := encodeModelWithConfig(model, key, config)
		var written webdav.Version
		if err == nil {
			written, err = client.Save(path, bytes.NewReader(migrated), version)
		}
		if err != nil {
			slog.Warn("vault compatibility repair could not be saved", "source", "webdav")
			warning = migrationDeferredWarning(err)
		} else {
			logVaultModel("vault compatibility repair saved", "open", "webdav", model)
			content = migrated
			version = written
			config.LegacyMultiRootTree = false
			config.InvalidRecycleRootTree = false
			config.EntryIDRepairs = 0
			config.DuplicateEntryUUIDs = 0
		}
	}
	return PreparedRemoteOpen{
		Model:         normalizeUnderRoot(model, vaultview.KeepassRoot),
		Config:        config,
		Client:        client,
		Path:          path,
		Key:           cloneMasterKey(key),
		Encoded:       content,
		VaultRoot:     vaultview.KeepassRoot,
		RemoteVersion: version,
		Warning:       warning,

		requireRemoteETag: requireRemoteETag,
	}, nil
}

func logVaultModel(message, operation, source string, model vault.Model) {
	slog.Info(
		message,
		"operation", operation,
		"source", source,
		"entry_count", len(model.Entries),
		"group_count", len(model.Groups),
		"template_count", len(model.Templates),
		"recycle_entry_count", len(model.RecycleBin),
	)
}

func PrepareUnlock(encoded []byte, key vault.MasterKey) (PreparedUnlock, error) {
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(encoded), key)
	if err != nil {
		return PreparedUnlock{}, fmt.Errorf("unlock vault: %w", err)
	}
	logVaultModel("vault unlocked", "unlock", "memory", model)
	return PreparedUnlock{
		Model:     normalizeUnderRoot(model, vaultview.KeepassRoot),
		Config:    config,
		Key:       cloneMasterKey(key),
		VaultRoot: vaultview.KeepassRoot,
		Warning:   normalizationWarning(config),
	}, nil
}

// PreparePasskeyUnlock unwraps the KDBX master key and decodes the vault in an
// isolated result suitable for a background worker.
func PreparePasskeyUnlock(encoded, credentialID, prfOutput []byte) (PreparedUnlock, error) {
	key, err := vault.UnlockMasterKeyWithPasskey(bytes.NewReader(encoded), credentialID, prfOutput)
	if err != nil {
		return PreparedUnlock{}, fmt.Errorf("unlock vault with passkey: %w", err)
	}
	defer clear(key.KeyFileData)
	return PrepareUnlock(encoded, key)
}

func (m *Manager) ApplyPreparedLocalOpen(prepared PreparedLocalOpen) {
	m.model = prepared.Model
	m.config = prepared.Config
	m.path = prepared.Path
	m.localBinding = new(localVaultBinding)
	m.key = cloneMasterKey(prepared.Key)
	m.vaultRoot = prepared.VaultRoot
	m.setPersistedBytes(prepared.Encoded)
	m.locked = false
	m.quickLocked = false
	m.remoteClient = nil
	m.remotePath = ""
	m.remoteVersion = webdav.Version{}
	m.remoteImage = nil
	m.clearPreviousRemoteKey()
	m.requireRemoteETag = false
	m.lastRemotePush = nil
	m.warning = prepared.Warning
}

func (m *Manager) ApplyPreparedRemoteOpen(prepared PreparedRemoteOpen) {
	m.model = prepared.Model
	m.config = prepared.Config
	m.key = cloneMasterKey(prepared.Key)
	m.vaultRoot = prepared.VaultRoot
	m.setPersistedBytes(prepared.Encoded)
	m.locked = false
	m.quickLocked = false
	m.remoteClient = &prepared.Client
	m.localBinding = nil
	m.remotePath = prepared.Path
	m.requireRemoteETag = prepared.requireRemoteETag
	m.recordRemoteRevision(prepared.Encoded, prepared.RemoteVersion)
	m.lastRemotePush = nil
	m.path = ""
	m.warning = prepared.Warning
}

func (m *Manager) ApplyPreparedUnlock(prepared PreparedUnlock) {
	m.model = prepared.Model
	m.config = prepared.Config
	m.key = cloneMasterKey(prepared.Key)
	m.vaultRoot = prepared.VaultRoot
	m.locked = false
	m.quickLocked = false
	m.warning = prepared.Warning
}

func (m *Manager) ChangeMasterKey(key vault.MasterKey) error {
	var (
		model  vault.Model
		config *vault.KDBXConfig
		err    error
	)

	if m.locked {
		if !m.quickLocked {
			return ErrLocked
		}
		model, config, err = vault.LoadKDBXWithConfig(bytes.NewReader(m.encoded), m.key)
		if err != nil {
			return fmt.Errorf("decode locked vault: %w", err)
		}
	} else {
		model = m.model
		config = m.config
	}

	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, model, key, config); err != nil {
		return fmt.Errorf("encode vault with updated master key: %w", err)
	}
	// Rekey the common ancestor separately from the current revision. In
	// particular, unsaved local edits must not become part of the ancestor.
	var baseline []byte
	if len(m.baseline) != 0 {
		base, baseConfig, err := vault.LoadKDBXWithConfig(bytes.NewReader(m.baseline), m.key)
		if err != nil {
			return fmt.Errorf("decode merge baseline for master key change: %w", err)
		}
		baseline, err = encodeModelWithConfig(base, key, baseConfig)
		if err != nil {
			return fmt.Errorf("rekey merge baseline: %w", err)
		}
	}

	if !m.locked && m.IsRemote() && m.previousRemoteKey == nil {
		previous := cloneMasterKey(m.key)
		m.previousRemoteKey = &previous
	}
	m.key = cloneMasterKey(key)
	m.config = config
	m.encoded = encoded.Bytes()
	m.baseline = baseline
	m.lastRemotePush = nil
	if m.locked {
		m.clearQuickUnlockKey()
		m.dropDecodedConfig()
		return nil
	}
	m.model = model

	return nil
}

func (m *Manager) saveToPath(path string) error {
	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create parent dir for %s: %w", path, err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	if m.IsRemote() {
		// SaveAs may write a local copy without changing the configured
		// WebDAV source. The copy is not a revision of that source.
		m.encoded = encoded
	} else {
		m.setPersistedBytes(encoded)
	}
	return nil
}

func (m *Manager) setPersistedBytes(encoded []byte) {
	m.encoded, m.baseline = encoded, encoded
}

func cloneMasterKey(key vault.MasterKey) vault.MasterKey {
	key.KeyFileData = slices.Clone(key.KeyFileData)
	return key
}

func (m *Manager) persistableBytes() ([]byte, error) {
	if m.locked {
		return append([]byte(nil), m.encoded...), nil
	}
	model, err := m.currentModelForPersistence()
	if err != nil {
		return nil, err
	}

	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, model, m.key, m.config); err != nil {
		return nil, fmt.Errorf("encode vault: %w", err)
	}
	return encoded.Bytes(), nil
}

func (m *Manager) synchronizeLocal() error {
	if m.locked {
		return ErrLocked
	}
	content, err := os.ReadFile(m.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m.saveToPath(m.path)
		}
		return fmt.Errorf("read %s: %w", m.path, err)
	}
	next := *m
	if err := next.mergeLocalSynchronization(content); err != nil {
		return err
	}
	if err := os.WriteFile(m.path, next.encoded, 0o600); err != nil {
		return fmt.Errorf("write synchronized %s: %w", m.path, err)
	}
	*m = next
	return nil
}

func (m *Manager) mergeLocalSynchronization(content []byte) error {
	current, err := m.currentModelForPersistence()
	if err != nil {
		return err
	}
	latest, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), m.key)
	if err != nil {
		return fmt.Errorf("open %s for synchronize: %w", m.path, err)
	}
	latest = normalizeUnderRoot(latest, m.vaultRoot)

	base, err := m.baseModel()
	if err != nil {
		return err
	}

	merged, err := mergeGroupAwareModels(base, current, latest)
	if err != nil {
		return err
	}
	if err := m.checkSynchronizationDraft(merged); err != nil {
		return err
	}
	merged = normalizeUnderRoot(merged, m.vaultRoot)
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, merged, m.key, config); err != nil {
		return fmt.Errorf("encode synchronized vault: %w", err)
	}
	m.model = merged
	m.config = config
	m.setPersistedBytes(encoded.Bytes())
	m.locked = false
	return nil
}

// synchronizeRemote records the version as soon as the PUT is confirmed. A
// non-nil version reports publication independently of any later local error.
func (m *Manager) synchronizeRemote() (*webdav.Version, error) {
	current, err := m.currentModelForPersistence()
	if err != nil {
		return nil, err
	}

	content, version, err := m.openConfiguredRemote()
	if err != nil {
		return nil, fmt.Errorf("open remote %s for synchronize: %w", m.remotePath, err)
	}
	if m.requireRemoteETag && !isStrongWebDAVETag(version.ETag) {
		return nil, fmt.Errorf("cannot synchronize remote %s without a strong ETag: %w", m.remotePath, webdav.ErrConflict)
	}

	readKey := m.key
	if m.previousRemoteKey != nil {
		readKey = *m.previousRemoteKey
	}
	latest, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), readKey)
	if m.previousRemoteKey != nil && errors.Is(err, vault.ErrInvalidMasterKey) {
		// The peer may already have the rotated key, e.g. if a prior
		// write succeeded but its response was interrupted.
		latest, config, err = vault.LoadKDBXWithConfig(bytes.NewReader(content), m.key)
	}
	if err != nil {
		return nil, fmt.Errorf("decode remote %s for synchronize: %w", m.remotePath, err)
	}
	latest = normalizeUnderRoot(latest, m.vaultRoot)

	base, err := m.baseModel()
	if err != nil {
		return nil, err
	}

	merged, err := mergeGroupAwareModels(base, current, latest)
	if err != nil {
		return nil, err
	}
	if err := m.checkSynchronizationDraft(merged); err != nil {
		return nil, err
	}
	merged = normalizeUnderRoot(merged, m.vaultRoot)
	if m.previousRemoteKey != nil {
		// Keep the current protection settings, not the pre-rotation peer's.
		config = m.config
	}
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, merged, m.key, config); err != nil {
		return nil, fmt.Errorf("encode synchronized remote vault: %w", err)
	}

	nextVersion, err := m.remoteClient.Save(m.remotePath, bytes.NewReader(encoded.Bytes()), version)
	if err != nil {
		return nil, fmt.Errorf("save synchronized remote %s: %w", m.remotePath, err)
	}
	remotePut := &nextVersion

	m.model = merged
	m.config = config
	m.setPersistedBytes(encoded.Bytes())
	m.recordRemoteRevision(encoded.Bytes(), nextVersion)
	m.locked = false
	return remotePut, nil
}

func (m *Manager) currentModelForPersistence() (vault.Model, error) {
	if m.locked {
		// The quick-unlock key is not authorization to reopen the decoded
		// config implicitly during synchronization.
		return vault.Model{}, ErrLocked
	}
	return normalizeUnderRoot(m.model, m.vaultRoot), nil
}

func (m *Manager) baseModel() (vault.Model, error) {
	if len(m.baseline) == 0 {
		return vault.Model{}, nil
	}
	model, err := vault.LoadKDBXWithKey(bytes.NewReader(m.baseline), m.key)
	if err != nil {
		return vault.Model{}, fmt.Errorf("decode baseline vault: %w", err)
	}
	return normalizeUnderRoot(model, m.vaultRoot), nil
}

func (m *Manager) mergedToPeer(other vault.Model) (vault.Model, vault.Model, error) {
	other = normalizeUnderRoot(other, m.vaultRoot)
	current, err := m.currentModelForPersistence()
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	tree, err := m.reconcilePeerGroupTrees(current, other)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	merged := mergePeerModels(tree.Local, tree.Peer)
	merged.RemoteProfiles, err = mergeRemoteProfiles(nil, current.RemoteProfiles, other.RemoteProfiles, false)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	if !other.HasGroupRoot() {
		copyTreeLayout(&merged, current)
	}
	if err := merged.ValidateGroupMerge(); err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	return merged, current, nil
}

func (m *Manager) mergedForWebDAVPush(other vault.Model) (vault.Model, vault.Model, error) {
	other = normalizeUnderRoot(other, m.vaultRoot)
	current, err := m.currentModelForPersistence()
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	tree, err := m.reconcilePeerGroupTrees(current, other)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	merged, err := mergeWebDAVPush(tree)
	if err != nil {
		return vault.Model{}, vault.Model{}, err
	}
	if !other.HasGroupRoot() {
		copyTreeLayout(&merged, current)
	}
	return merged, current, nil
}

func (m *Manager) mergedForWebDAVPull(other vault.Model) (vault.Model, error) {
	other = normalizeUnderRoot(other, m.vaultRoot)
	current, err := m.currentModelForPersistence()
	if err != nil {
		return vault.Model{}, err
	}
	base, err := m.baseModel()
	if err != nil {
		return vault.Model{}, err
	}
	merged, err := mergeWebDAVPull(base, current, other)
	if err != nil {
		return vault.Model{}, err
	}
	copyTreeLayout(&merged, current)
	return checkedGroupMerge(merged)
}

func (m *Manager) mergedFromPeer(other vault.Model) (vault.Model, error) {
	other = normalizeUnderRoot(other, m.vaultRoot)
	current, err := m.currentModelForPersistence()
	if err != nil {
		return vault.Model{}, err
	}
	tree, err := m.reconcilePeerGroupTrees(current, other)
	if err != nil {
		return vault.Model{}, err
	}
	merged := mergePeerModels(tree.Local, tree.Peer)
	merged.RemoteProfiles, err = mergeRemoteProfiles(nil, current.RemoteProfiles, other.RemoteProfiles, false)
	if err != nil {
		return vault.Model{}, err
	}
	copyTreeLayout(&merged, current)
	return checkedGroupMerge(merged)
}

func (m *Manager) reconcilePeerGroupTrees(current, peer vault.Model) (vault.GroupMerge, error) {
	if !peer.HasGroupRoot() || current.SharesGroupRoot(peer) {
		return vault.ReconcileGroupTrees(vault.Model{}, current, peer, false)
	}
	base, err := m.baseModel()
	if err != nil {
		return vault.GroupMerge{}, err
	}
	return vault.ReconcileGroupTrees(base, current, peer, false)
}

func copyTreeLayout(destination *vault.Model, source vault.Model) {
	if destination.UseGroupRootFrom(source) {
		return
	}
	destination.RootGroupName = source.RootGroupName
	destination.TemplatesPath = slices.Clone(source.TemplatesPath)
	destination.RecycleBinPath = slices.Clone(source.RecycleBinPath)
}

func (m *Manager) persistMergedToCurrentSource(merged vault.Model) error {
	merged = normalizeUnderRoot(merged, m.vaultRoot)
	encoded, err := encodeModelWithConfig(merged, m.key, m.config)
	if err != nil {
		return err
	}
	switch {
	case m.remoteClient != nil && m.remotePath != "":
		expected, err := m.expectedRemoteWriteVersion()
		if err != nil {
			return err
		}
		version, err := m.remoteClient.Save(m.remotePath, bytes.NewReader(encoded), expected)
		if err != nil {
			return fmt.Errorf("save synchronized remote %s: %w", m.remotePath, err)
		}
		if version.ETag == "" {
			// Some servers only return the revision on GET. Never adopt
			// a concurrent writer's ETag for our different image.
			content, fetched, err := m.openConfiguredRemote()
			if err != nil {
				return fmt.Errorf("reopen synchronized remote %s: %w", m.remotePath, err)
			}
			if !bytes.Equal(content, encoded) {
				return fmt.Errorf("remote %s changed after synchronization: %w", m.remotePath, webdav.ErrConflict)
			}
			version = fetched
		}
		m.recordRemoteRevision(encoded, version)
	case m.path != "":
		if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
			return fmt.Errorf("create parent dir for %s: %w", m.path, err)
		}
		if err := os.WriteFile(m.path, encoded, 0o600); err != nil {
			return fmt.Errorf("write synchronized %s: %w", m.path, err)
		}
	default:
		return ErrNoPath
	}
	m.model = merged
	m.vaultRoot = vaultview.KeepassRoot
	m.setPersistedBytes(encoded)
	m.locked = false
	return nil
}

func mergeGroupAwareModels(base, local, latest vault.Model) (vault.Model, error) {
	tree, err := vault.ReconcileGroupTrees(base, local, latest, true)
	if err != nil {
		return vault.Model{}, err
	}
	merged := mergeModels(tree.Base, tree.Local, tree.Peer)
	sharedBaseline := base.SharesGroupRoot(local) && base.SharesGroupRoot(latest)
	merged.RemoteProfiles, err = mergeRemoteProfiles(base.RemoteProfiles, local.RemoteProfiles, latest.RemoteProfiles, sharedBaseline)
	if err != nil {
		return vault.Model{}, err
	}
	return checkedGroupMerge(merged)
}

func checkedGroupMerge(merged vault.Model) (vault.Model, error) {
	return merged.FinishGroupMerge()
}

func mergeModels(base, local, latest vault.Model) vault.Model {
	merged := latest
	merged.Entries = mergeEntrySet(base.Entries, local.Entries, latest.Entries, local.RecycleBin)
	merged.Templates = mergeEntrySet(base.Templates, local.Templates, latest.Templates, nil)
	merged.RecycleBin = mergeEntrySet(base.RecycleBin, local.RecycleBin, latest.RecycleBin, local.Entries)
	merged.Groups = mergeGroups(base.Groups, local.Groups, latest.Groups)
	resolveEntryLocations(&merged)
	return merged
}

func mergePeerModels(primary, secondary vault.Model) vault.Model {
	merged := cloneModel(secondary)
	merged.Entries = mergePeerEntrySet(primary.Entries, secondary.Entries)
	merged.Templates = mergePeerEntrySet(primary.Templates, secondary.Templates)
	merged.RecycleBin = mergePeerEntrySet(primary.RecycleBin, secondary.RecycleBin)
	merged.Groups = mergePeerGroups(primary.Groups, secondary.Groups)
	resolveEntryLocations(&merged)
	return merged
}

// resolveEntryLocations collapses a live/recycle conflict to the entry's
// newest KDBX location. Recycled entries win equal timestamps so stale live
// copies cannot resurrect a deletion when KDBX second-level times tie.
func resolveEntryLocations(model *vault.Model) {
	recycledByID := mapEntries(model.RecycleBin)
	liveLocations := make(map[string]bool, len(model.Entries))
	entries := make([]vault.Entry, 0, len(model.Entries))
	for _, entry := range model.Entries {
		recycled, found := recycledByID[entry.ID]
		if !found {
			entries = append(entries, entry)
			continue
		}
		if entry.LocationChangedAt.After(recycled.LocationChangedAt) {
			entries = append(entries, mergeConflictedEntry(entry, recycled))
			liveLocations[entry.ID] = true
			continue
		}
		recycledByID[entry.ID] = mergeConflictedEntry(recycled, entry)
	}

	recycleBin := make([]vault.Entry, 0, len(model.RecycleBin))
	for _, entry := range model.RecycleBin {
		if liveLocations[entry.ID] {
			continue
		}
		recycleBin = append(recycleBin, recycledByID[entry.ID])
	}
	model.Entries = entries
	model.RecycleBin = recycleBin
}

func mergeEntrySet(base, local, latest, movedToOtherLocation []vault.Entry) []vault.Entry {
	baseByID := mapEntries(base)
	localByID := mapEntries(local)
	latestByID := mapEntries(latest)
	movedByID := mapEntries(movedToOtherLocation)

	for id, current := range localByID {
		original, hadBase := baseByID[id]
		if !hadBase || !entriesEqual(original, current) {
			if latestCurrent, latestChanged := latestByID[id]; hadBase && latestChanged && !entriesEqual(original, latestCurrent) && !entriesEqual(latestCurrent, current) {
				current = mergeEntryEditAndPlacement(original, current, latestCurrent)
			}
			latestByID[id] = current
		}
	}
	for id := range baseByID {
		current, stillLocal := localByID[id]
		if stillLocal {
			// Keep unchanged local entries when the remote is an independent target.
			if _, stillLatest := latestByID[id]; !stillLatest {
				latestByID[id] = cloneEntry(current)
			}
			continue
		}
		// A recycle or restore still needs location resolution. In
		// particular, the other location may hold an edit worth archiving.
		if _, moved := movedByID[id]; !moved {
			delete(latestByID, id)
		}
	}

	out := make([]vault.Entry, 0, len(latestByID))
	for _, item := range latestByID {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b vault.Entry) int {
		switch {
		case a.Title < b.Title:
			return -1
		case a.Title > b.Title:
			return 1
		default:
			return 0
		}
	})
	return out
}

func mergeEntryEditAndPlacement(base, local, peer vault.Entry) vault.Entry {
	out := mergeConflictedEntry(local, peer)
	if slices.Equal(local.Path, base.Path) && !slices.Equal(peer.Path, base.Path) {
		// A local content edit did not undo the peer's move.
		out = out.WithLocationFrom(peer)
	}
	return out
}

func mergeConflictedEntry(current, latest vault.Entry) vault.Entry {
	mergedHistory := vault.FlatEntryHistory(current.History)
	latestHistory := vault.FlatEntryHistory(latest.History)
	if !sameHistoricalContents(current, latest) && !slices.ContainsFunc(mergedHistory, latest.SameHistoricalSnapshot) {
		displaced := latest
		displaced.History = nil
		// Keep the displaced branch together so a peer with that head can
		// recognize the resolved entry as its successor on the next sync.
		mergedHistory, latestHistory = append([]vault.Entry{displaced}, latestHistory...), mergedHistory
	}
	for _, version := range latestHistory {
		if slices.ContainsFunc(mergedHistory, version.SameHistoricalSnapshot) {
			continue
		}
		mergedHistory = append(mergedHistory, version)
	}
	current.History = cloneHistory(mergedHistory)
	return current
}

func mergePeerEntrySet(primary, secondary []vault.Entry) []vault.Entry {
	outByID := mapEntries(secondary)
	for _, item := range primary {
		if existing, ok := outByID[item.ID]; ok && !sameEntryVersion(item, existing) {
			outByID[item.ID] = mergeConflictedEntry(cloneEntry(item), existing)
			continue
		}
		outByID[item.ID] = cloneEntry(item)
	}

	out := make([]vault.Entry, 0, len(outByID))
	for _, item := range outByID {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b vault.Entry) int {
		switch {
		case a.Title < b.Title:
			return -1
		case a.Title > b.Title:
			return 1
		default:
			return 0
		}
	})
	return out
}

func mapEntries(entries []vault.Entry) map[string]vault.Entry {
	out := make(map[string]vault.Entry, len(entries))
	for _, item := range entries {
		out[item.ID] = item
	}
	return out
}

func entriesEqual(a, b vault.Entry) bool {
	return a.ID == b.ID &&
		a.Title == b.Title &&
		a.Username == b.Username &&
		a.Password == b.Password &&
		a.URL == b.URL &&
		a.Notes == b.Notes &&
		slices.Equal(a.Tags, b.Tags) &&
		slices.Equal(a.Path, b.Path) &&
		slices.EqualFunc(a.History, b.History, sameStoredSnapshot) &&
		reflect.DeepEqual(a.Fields, b.Fields) &&
		equalAttachments(a.Attachments, b.Attachments)
}

func sameStoredSnapshot(a, b vault.Entry) bool {
	return a.ID == b.ID && slices.Equal(a.Path, b.Path) && a.SameHistoricalSnapshot(b) &&
		slices.EqualFunc(a.History, b.History, sameStoredSnapshot)
}

func equalAttachments(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if !slices.Equal(value, b[key]) {
			return false
		}
	}
	return true
}

func cloneEntry(entry vault.Entry) vault.Entry {
	entry.Tags = slices.Clone(entry.Tags)
	entry.Path = slices.Clone(entry.Path)
	entry.History = cloneHistory(entry.History)
	if entry.Fields != nil {
		fields := make(map[string]string, len(entry.Fields))
		for key, value := range entry.Fields {
			fields[key] = value
		}
		entry.Fields = fields
	}
	if entry.Attachments != nil {
		attachments := make(map[string][]byte, len(entry.Attachments))
		for key, value := range entry.Attachments {
			attachments[key] = slices.Clone(value)
		}
		entry.Attachments = attachments
	}
	return entry
}

func cloneHistory(history []vault.Entry) []vault.Entry {
	if len(history) == 0 {
		return nil
	}
	out := make([]vault.Entry, len(history))
	for i := range history {
		out[i] = cloneEntry(history[i])
	}
	return out
}

func cloneModel(model vault.Model) vault.Model {
	out := model
	out.Entries = cloneHistory(model.Entries)
	out.Templates = cloneHistory(model.Templates)
	out.RecycleBin = cloneHistory(model.RecycleBin)
	out.RemoteProfiles = slices.Clone(model.RemoteProfiles)
	if len(model.Groups) > 0 {
		out.Groups = make([][]string, len(model.Groups))
		for i := range model.Groups {
			out.Groups[i] = slices.Clone(model.Groups[i])
		}
	}
	out.TemplatesPath = slices.Clone(model.TemplatesPath)
	out.RecycleBinPath = slices.Clone(model.RecycleBinPath)
	return out
}

func sameEntryVersion(a, b vault.Entry) bool {
	return entriesEqual(a, b)
}

func mergeGroups(base, local, latest [][]string) [][]string {
	set := map[string][]string{}
	for _, path := range latest {
		set[pathKey(path)] = append([]string(nil), path...)
	}
	baseSet := map[string]bool{}
	for _, path := range base {
		baseSet[pathKey(path)] = true
	}
	localSet := map[string]bool{}
	for _, path := range local {
		key := pathKey(path)
		localSet[key] = true
		set[key] = append([]string(nil), path...)
	}
	for key := range baseSet {
		if localSet[key] {
			continue
		}
		delete(set, key)
	}
	out := make([][]string, 0, len(set))
	for _, path := range set {
		out = append(out, path)
	}
	slices.SortFunc(out, func(a, b []string) int {
		joinedA := pathKey(a)
		joinedB := pathKey(b)
		switch {
		case joinedA < joinedB:
			return -1
		case joinedA > joinedB:
			return 1
		default:
			return 0
		}
	})
	return out
}

func mergePeerGroups(primary, secondary [][]string) [][]string {
	set := map[string][]string{}
	for _, path := range secondary {
		set[pathKey(path)] = slices.Clone(path)
	}
	for _, path := range primary {
		set[pathKey(path)] = slices.Clone(path)
	}
	out := make([][]string, 0, len(set))
	for _, path := range set {
		out = append(out, path)
	}
	slices.SortFunc(out, func(a, b []string) int {
		joinedA := pathKey(a)
		joinedB := pathKey(b)
		switch {
		case joinedA < joinedB:
			return -1
		case joinedA > joinedB:
			return 1
		default:
			return 0
		}
	})
	return out
}

func normalizeUnderRoot(model vault.Model, root string) vault.Model {
	if root == "" {
		return model
	}

	out := cloneModel(model)
	originalRoot := model.RootGroupName
	normalizePath := func(path []string) []string { return normalizeStoragePath(path, originalRoot, root) }

	for i := range out.Entries {
		out.Entries[i].Path = normalizePath(out.Entries[i].Path)
		for j := range out.Entries[i].History {
			out.Entries[i].History[j].Path = normalizePath(out.Entries[i].History[j].Path)
		}
	}
	for i := range out.RecycleBin {
		out.RecycleBin[i].Path = normalizePath(out.RecycleBin[i].Path)
		for j := range out.RecycleBin[i].History {
			out.RecycleBin[i].History[j].Path = normalizePath(out.RecycleBin[i].History[j].Path)
		}
	}
	for i := range out.Templates {
		out.Templates[i].Path = normalizePath(out.Templates[i].Path)
		for j := range out.Templates[i].History {
			out.Templates[i].History[j].Path = normalizePath(out.Templates[i].History[j].Path)
		}
	}
	for i := range out.Groups {
		out.Groups[i] = normalizePath(out.Groups[i])
	}
	if len(out.TemplatesPath) > 0 {
		out.TemplatesPath = normalizePath(out.TemplatesPath)
	}
	if len(out.RecycleBinPath) > 0 {
		out.RecycleBinPath = normalizePath(out.RecycleBinPath)
	}
	return out
}

func normalizeStoragePath(path []string, originalRoot, root string) []string {
	switch {
	case len(path) == 0:
		return []string{root}
	case path[0] == "Templates", path[0] == "Recycle Bin":
		return path
	case path[0] == originalRoot:
		return replacePathRoot(path, root)
	case path[0] == "Root":
		return replacePathRoot(path, root)
	case path[0] == root:
		return path
	default:
		return append([]string{root}, path...)
	}
}

func replacePathRoot(path []string, root string) []string {
	if len(path) == 1 {
		return []string{root}
	}
	return append([]string{root}, path[1:]...)
}

func normalizationWarning(config *vault.KDBXConfig) string {
	if config == nil {
		return ""
	}
	if config.EntryIDRepairs > 0 {
		return fmt.Sprintf("Automatically repaired %d empty or duplicate entry IDs before synchronization.", config.EntryIDRepairs)
	}
	if config.DuplicateEntryUUIDs > 0 {
		return fmt.Sprintf("Automatically repaired %d duplicate KDBX entry UUIDs before synchronization.", config.DuplicateEntryUUIDs)
	}
	if config.InvalidRecycleRootTree {
		return "Automatically repaired a vault whose invalid recycle-bin metadata hid the normal KeePass tree."
	}
	if config.LegacyMultiRootTree {
		return "Automatically migrated a legacy KeePassGO multi-root vault to a KeePass-compatible tree."
	}
	return ""
}

func needsCompatibilityRepair(config *vault.KDBXConfig) bool {
	return config != nil &&
		(config.LegacyMultiRootTree ||
			config.InvalidRecycleRootTree ||
			config.EntryIDRepairs > 0 ||
			config.DuplicateEntryUUIDs > 0)
}

func migrationDeferredWarning(err error) string {
	return fmt.Sprintf("Opened a vault that needs KeePass compatibility repair, but the automatic repair could not be saved: %v. The vault remains open; save again to retry.", err)
}

func replaceFileAtomically(path string, content []byte) error {
	return replaceFileAfterCheck(path, content, nil)
}

func replaceFileAfterCheck(path string, content []byte, check func() error) (returnErr error) {
	temporaryPath, err := stageVaultFile(path, content)
	if err != nil {
		return err
	}
	defer func() {
		if err := os.Remove(temporaryPath); err != nil && !errors.Is(err, os.ErrNotExist) && returnErr == nil {
			returnErr = fmt.Errorf("remove temporary vault file: %w", err)
		}
	}()
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace vault file: %w", err)
	}
	return nil
}

func stageVaultFile(path string, content []byte) (_ string, returnErr error) {
	const stagePrefix = ".keepassgo-vault-"
	pattern := stagePrefix + "*"
	// The staging file itself must never claim the destination's name.
	if strings.HasPrefix(strings.ToLower(filepath.Base(path)), stagePrefix) {
		pattern = ".keepassgo-stage-*"
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return "", fmt.Errorf("create temporary vault file: %w", err)
	}
	defer func() {
		if returnErr != nil {
			// Preserve the staging error while cleaning up the failed write.
			_ = temporary.Close()
			_ = os.Remove(temporary.Name())
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return "", fmt.Errorf("secure temporary vault file: %w", err)
	}
	if _, err := temporary.Write(content); err != nil {
		return "", fmt.Errorf("write temporary vault file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return "", fmt.Errorf("sync temporary vault file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("close temporary vault file: %w", err)
	}
	return temporary.Name(), nil
}

func vaultRootForModel(model vault.Model) string {
	if root := vaultview.HiddenRoot(model); root != "" {
		return root
	}
	return vaultview.KeepassRoot
}

func loadLocalSource(path string, key vault.MasterKey) (vault.Model, *vault.KDBXConfig, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return vault.Model{}, nil, fmt.Errorf("open %s for synchronize: %w", path, err)
	}
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return vault.Model{}, nil, fmt.Errorf("decode %s for synchronize: %w", path, err)
	}
	return model, config, nil
}

func loadLocalSourceBytes(name string, content []byte, key vault.MasterKey) (vault.Model, *vault.KDBXConfig, error) {
	if len(content) == 0 {
		return vault.Model{}, nil, fmt.Errorf("open %s for synchronize: %w", name, io.EOF)
	}
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return vault.Model{}, nil, fmt.Errorf("decode %s for synchronize: %w", name, err)
	}
	return model, config, nil
}

func loadLocalSourceOrEmpty(path string, key vault.MasterKey) (vault.Model, *vault.KDBXConfig, error) {
	model, config, err := loadLocalSource(path, key)
	if err == nil {
		return model, config, nil
	}
	if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), os.ErrNotExist.Error()) {
		return vault.Model{}, nil, nil
	}
	return vault.Model{}, nil, err
}

func loadRemoteSource(client webdav.Client, path string, key vault.MasterKey) (vault.Model, *vault.KDBXConfig, webdav.Version, error) {
	content, version, err := client.Open(path)
	if err != nil {
		return vault.Model{}, nil, webdav.Version{}, fmt.Errorf("open remote %s for synchronize: %w", path, err)
	}
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return vault.Model{}, nil, webdav.Version{}, fmt.Errorf("decode remote %s for synchronize: %w", path, err)
	}
	return model, config, version, nil
}

func loadRemoteSourceOrEmpty(client webdav.Client, path string, key vault.MasterKey) (vault.Model, *vault.KDBXConfig, webdav.Version, error) {
	model, config, version, err := loadRemoteSource(client, path, key)
	if err == nil {
		return model, config, version, nil
	}
	if strings.Contains(err.Error(), "unexpected status 404") {
		return vault.Model{}, nil, webdav.Version{}, nil
	}
	return vault.Model{}, nil, webdav.Version{}, err
}

func encodeModelWithConfig(model vault.Model, key vault.MasterKey, config *vault.KDBXConfig) ([]byte, error) {
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, model, key, config); err != nil {
		return nil, fmt.Errorf("encode synchronized vault: %w", err)
	}
	return encoded.Bytes(), nil
}

func saveModelToLocal(path string, model vault.Model, key vault.MasterKey, config *vault.KDBXConfig) error {
	encoded, err := encodeModelWithConfig(model, key, config)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create parent dir for %s: %w", path, err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return fmt.Errorf("write synchronized %s: %w", path, err)
	}
	return nil
}

func saveModelToRemote(client webdav.Client, path string, model vault.Model, key vault.MasterKey, config *vault.KDBXConfig, version webdav.Version) (webdav.Version, error) {
	encoded, err := encodeModelWithConfig(model, key, config)
	if err != nil {
		return webdav.Version{}, err
	}
	nextVersion, err := client.Save(path, bytes.NewReader(encoded), version)
	if err != nil {
		return webdav.Version{}, fmt.Errorf("save synchronized remote %s: %w", path, err)
	}
	return nextVersion, nil
}

func configOrCurrent(config, fallback *vault.KDBXConfig) *vault.KDBXConfig {
	if config != nil {
		return config
	}
	return fallback
}

func pathKey(path []string) string {
	return strings.Join(path, "\x00")
}
