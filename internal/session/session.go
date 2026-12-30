package session

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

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
	// ErrVaultSelectionChanged means an operation no longer targets the active vault.
	ErrVaultSelectionChanged = errors.New("vault selection changed")
	// ErrVaultFileChanged means the file no longer matches the observed image.
	ErrVaultFileChanged = errors.New("vault file changed")
)

// Manager owns the active vault shared by UI and hosted lifecycle calls.
// Its zero value is ready to use. A Manager must not be copied after first use.
type Manager struct {
	mu               sync.Mutex
	vaultGeneration  uint64
	syncRevision     uint64
	syncOrigin       vaultAttachment // Set only on synchronization snapshots.
	diagnosticOrigin MutationRevision
	managerState
}

// Keep the mutex and selection identity on the live manager when installing
// a staged state or cloning a snapshot for background work.
type managerState struct {
	model               vault.Model
	config              *vault.KDBXConfig
	path                string
	key                 vault.MasterKey
	vaultRoot           string
	locked              bool
	lockedSettings      vault.SecuritySettings
	lockedAuthorization LockedAuthorization
	quickLocked         bool
	encoded             []byte
	// baseline is an immutable encrypted image read from or written to the
	// configured source. Lock snapshots and unsaved re-encryption are not revisions.
	baseline      []byte
	remoteClient  *webdav.Client
	remotePath    string
	remoteVersion webdav.Version
	// The security choices before the first unsaved remote Settings edit.
	// Only the changed choices should override the remote config during sync.
	remoteSecurityBase *vault.SecuritySettings
	// An adopted push uses conditional writes even if the server only
	// supplies an ETag on GET.
	requireRemoteETag bool
	lastRemotePush    *remotePushRevision
	warning           string
	syncDraftID       string
	syncTemplate      bool
}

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
}

type PreparedUnlock struct {
	Model     vault.Model
	Config    *vault.KDBXConfig
	Key       vault.MasterKey
	VaultRoot string
	Warning   string
}

// PreparedSynchronization holds a write plan, not yet persisted or installed.
type PreparedSynchronization struct {
	snapshot *Manager
	write    func() error
}

// A synchronization revision survives Quick Lock and re-unlock.
type vaultAttachment struct {
	manager *Manager
	epoch   uint64
}

// VaultSelection identifies the active vault at the time an operation started.
type VaultSelection struct {
	manager    *Manager
	generation uint64
}

// MutationRevision binds a hosted model snapshot to its attachment and revision.
type MutationRevision struct {
	selection VaultSelection
	revision  uint64
}

// SecuritySettingsChange describes what a successful Settings save changed.
type SecuritySettingsChange uint8

const (
	// SecuritySettingsUnchanged means no vault change was needed.
	SecuritySettingsUnchanged SecuritySettingsChange = iota
	// SecuritySettingsModified means the session changed without writing its vault.
	SecuritySettingsModified
	// SecuritySettingsPersisted means the changed vault was saved.
	SecuritySettingsPersisted
)

func (m *Manager) SecuritySettings() vault.SecuritySettings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.securitySettings()
}

func (m *managerState) securitySettings() vault.SecuritySettings {
	if m.locked {
		return m.lockedSettings
	}
	return vault.DetectSecuritySettings(m.config)
}

// SecuritySettingsSnapshot captures the displayed settings and their selection together.
func (m *Manager) SecuritySettingsSnapshot() (vault.SecuritySettings, VaultSelection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.securitySettings(), m.vaultSelection()
}

func (m *Manager) vaultSelection() VaultSelection {
	return VaultSelection{manager: m, generation: m.vaultGeneration}
}

func (m *Manager) vaultAttachment() vaultAttachment {
	return vaultAttachment{manager: m, epoch: m.syncRevision}
}

func (m *Manager) vaultAttachmentChanged() {
	m.vaultGeneration++
	m.syncRevision++
}

// SaveSecuritySettings only applies a draft to the selection it was read from.
// The comparison, save-policy decision, mutation and persistence are serialized
// with attachment changes. Blank fields leave their current values unchanged.
// If the selection is stale, it returns ErrVaultSelectionChanged without writing.
func (m *Manager) SaveSecuritySettings(selection VaultSelection, settings vault.SecuritySettings, autoSaveRemote bool) (SecuritySettingsChange, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if selection != m.vaultSelection() {
		return SecuritySettingsUnchanged, ErrVaultSelectionChanged
	}
	current := m.securitySettings()
	if settings.Cipher == "" {
		settings.Cipher = current.Cipher
	}
	if settings.KDF == "" {
		settings.KDF = current.KDF
	}
	if settings == current {
		return SecuritySettingsUnchanged, nil
	}
	if m.hasSaveTarget() && (!m.isRemote() || autoSaveRemote) {
		if err := m.configureSecurityAndSave(settings); err != nil {
			return SecuritySettingsUnchanged, err
		}
		return SecuritySettingsPersisted, nil
	}
	if err := m.configureSecurityLocked(settings); err != nil {
		return SecuritySettingsUnchanged, err
	}
	return SecuritySettingsModified, nil
}

func (m *Manager) ConfigureSecurity(settings vault.SecuritySettings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.configureSecurityLocked(settings)
}

func (m *Manager) configureSecurityLocked(settings vault.SecuritySettings) error {
	before := m.securitySettings()
	if err := m.configureSecurity(settings); err != nil {
		return err
	}
	if m.isRemote() {
		if m.remoteSecurityBase == nil && m.securitySettings() != before {
			m.remoteSecurityBase = &before
		}
		if m.remoteSecurityBase != nil && m.securitySettings() == *m.remoteSecurityBase {
			m.remoteSecurityBase = nil
		}
	}
	m.syncRevision++
	return nil
}

func (m *managerState) configureSecurity(settings vault.SecuritySettings) error {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.configureSecurityAndSave(settings)
}

func (m *Manager) configureSecurityAndSave(settings vault.SecuritySettings) error {
	next := Manager{managerState: m.managerState}
	if err := next.configureSecurityLocked(settings); err != nil {
		return err
	}
	if next.isRemote() {
		// A Settings write must never fall back to an unconditional PUT,
		// even when it reverts the last pending security choice.
		expected, err := m.expectedRemoteWriteVersion(true)
		if err != nil {
			return err
		}
		if err := next.writeRemote(expected); err != nil {
			return err
		}
	} else if err := next.saveLocalSecuritySettings(); err != nil {
		return err
	}
	m.managerState = next.managerState
	m.syncRevision++
	return nil
}

func (m *Manager) saveLocalSecuritySettings() error {
	if m.path == "" {
		return ErrNoPath
	}
	if len(m.baseline) == 0 {
		return fmt.Errorf("no saved vault revision; reopen the vault before changing security settings")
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
	checkRevision := func() error {
		target, err := filepath.EvalSymlinks(m.path)
		if err != nil {
			return fmt.Errorf("resolve vault before replacing security settings: %w", err)
		}
		if target != path {
			return ErrVaultFileChanged
		}
		return checkVaultFileRevision(path, m.baseline)
	}
	if err := replaceFileAtomicallyChecked(path, encoded, checkRevision); err != nil {
		if errors.Is(err, ErrVaultFileChanged) {
			return fmt.Errorf("reopen the vault before saving security settings: %w", err)
		}
		return fmt.Errorf("save vault security settings: %w", err)
	}
	m.setPersistedBytes(encoded)
	return nil
}

// EnrollPasskey adds an OS-managed passkey or FIDO2 security key to the
// current vault configuration. The normal save or lock path persists it.
func (m *Manager) EnrollPasskey(enrollment passkey.Enrollment, prfOutput []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return ErrLocked
	}
	if !m.hasVault() {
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
	m.syncRevision++
	return nil
}

// PasskeyAuthenticators returns the authenticators enrolled for the current
// vault while it is unlocked.
func (m *Manager) PasskeyAuthenticators() []passkey.Enrollment {
	m.mu.Lock()
	defer m.mu.Unlock()
	return vault.PasskeyUnlockAuthenticators(m.config)
}

// RemovePasskey revokes an authenticator from the current vault.
func (m *Manager) RemovePasskey(credentialID []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return ErrLocked
	}
	config, err := vault.RemovePasskeyUnlock(m.config, credentialID)
	if err != nil {
		return fmt.Errorf("remove passkey: %w", err)
	}
	m.config = config
	m.syncRevision++
	return nil
}

// PasskeyUnlockOptions reads the options that can unlock the current KDBX
// image without exposing encrypted vault contents.
func (m *Manager) PasskeyUnlockOptions() ([]passkey.Enrollment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return vault.PasskeyUnlockOptions(bytes.NewReader(m.encoded))
}

// UnlockWithPasskey performs a full unlock without retaining a process-local
// master key from an earlier session.
func (m *Manager) UnlockWithPasskey(credentialID, prfOutput []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.locked {
		return nil
	}
	prepared, err := PreparePasskeyUnlock(m.encoded, credentialID, prfOutput)
	if err != nil {
		return err
	}
	m.applyPreparedUnlock(prepared)
	return nil
}

func (m *Manager) Create(model vault.Model, key vault.MasterKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	m.vaultRoot = root
	m.encoded = encoded.Bytes()
	m.baseline = nil
	m.lastRemotePush = nil
	m.locked = false
	m.lockedAuthorization = LockedAuthorization{}
	m.warning = ""
	m.vaultAttachmentChanged()
	return nil
}

// Detach forgets the current vault without replacing the shared Manager.
func (m *Manager) Detach() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clearQuickUnlockKey()
	m.dropDecodedConfig()
	m.managerState = managerState{}
	m.vaultAttachmentChanged()
}

func (m *Manager) HasVault() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasVault()
}

func (m *managerState) hasVault() bool {
	return len(m.encoded) > 0 || m.path != "" || m.remotePath != ""
}

func (m *Manager) HasSaveTarget() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasSaveTarget()
}

func (m *managerState) hasSaveTarget() bool {
	return m.path != "" || (m.remoteClient != nil && m.remotePath != "")
}

func (m *Manager) EncodedBytes() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.encoded...)
}

func (m *Manager) IsLocked() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.locked
}

// QuickUnlockAvailable reports whether the vault was locked automatically and
// can still be unlocked with process-local key material.
func (m *Manager) QuickUnlockAvailable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.quickUnlockAvailable()
}

func (m *managerState) quickUnlockAvailable() bool {
	return m.locked && m.quickLocked
}

// QuickUnlockSuffixAvailable reports whether the current quick-lock session
// has a password with at least three characters.
func (m *Manager) QuickUnlockSuffixAvailable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.quickUnlockSuffixAvailable()
}

func (m *managerState) quickUnlockSuffixAvailable() bool {
	return m.quickUnlockAvailable() && len([]rune(m.key.Password)) >= 3
}

func (m *Manager) IsRemote() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isRemote()
}

func (m *managerState) isRemote() bool {
	return m.remoteClient != nil && m.remotePath != ""
}

func (m *Manager) Open(path string, key vault.MasterKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prepared, err := PrepareLocalOpen(path, key)
	if err != nil {
		return err
	}
	m.applyPreparedLocalOpen(prepared)
	return nil
}

func (m *Manager) ConsumeWarning() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	warning := strings.TrimSpace(m.warning)
	m.warning = ""
	return warning
}

func (m *Manager) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.save()
}

func (m *Manager) save() error {
	if m.remoteClient != nil && m.remotePath != "" {
		return m.saveRemote()
	}

	if m.path == "" {
		return ErrNoPath
	}

	return m.saveToPath(m.path)
}

func (m *Manager) OpenRemote(client webdav.Client, path string, key vault.MasterKey) error {
	return m.openRemote(nil, client, path, key)
}

func (m *Manager) openRemote(expected *MutationRevision, client webdav.Client, path string, key vault.MasterKey) error {
	m.mu.Lock()
	revision := m.mutationRevision()
	m.mu.Unlock()
	if expected != nil && revision != *expected {
		return ErrVaultSelectionChanged
	}
	prepared, err := readRemoteOpen(client, path, key)
	if err != nil {
		return err
	}
	defer clear(prepared.Key.KeyFileData)
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() {
		return ErrVaultSelectionChanged
	}
	finishRemoteOpen(&prepared)
	m.applyPreparedRemoteOpen(prepared)
	return nil
}

func (m *Manager) SaveRemote() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveRemote()
}

func (m *Manager) saveRemote() error {
	if m.remoteClient == nil || m.remotePath == "" {
		return ErrNoPath
	}

	expected, err := m.expectedRemoteWriteVersion(false)
	if err != nil {
		return err
	}
	return m.writeRemote(expected)
}

func (m *Manager) writeRemote(expected webdav.Version) error {
	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}
	client := boundedRemoteClient(*m.remoteClient)
	version, err := client.Save(m.remotePath, bytes.NewReader(encoded), expected)
	if err != nil {
		return fmt.Errorf("save remote %s: %w", m.remotePath, err)
	}

	m.setPersistedBytes(encoded)
	m.remoteVersion = version
	return nil
}

// expectedRemoteWriteVersion is called with m.mu held and returns with it held.
// A verification GET never holds the lock; its result only authorizes the
// original attachment and revision.
func (m *Manager) expectedRemoteWriteVersion(forceETag bool) (webdav.Version, error) {
	if (!forceETag && !m.requireRemoteETag && m.remoteSecurityBase == nil) || isStrongWebDAVETag(m.remoteVersion.ETag) {
		return m.remoteVersion, nil
	}
	// A GET-only ETag is safe to use for a direct save only if the
	// fetched file is the exact revision already represented in the model.
	client, path := boundedRemoteClient(*m.remoteClient), m.remotePath
	revision := m.mutationRevision()
	m.mu.Unlock()
	image, version, err := client.Open(path)
	m.mu.Lock()
	if err != nil {
		return webdav.Version{}, fmt.Errorf("verify remote %s before save: %w", path, err)
	}
	if revision != m.mutationRevision() {
		return webdav.Version{}, ErrVaultSelectionChanged
	}
	if !bytes.Equal(image, m.baseline) || !isStrongWebDAVETag(version.ETag) {
		return webdav.Version{}, fmt.Errorf("cannot verify revision of remote %s for save: %w", m.remotePath, webdav.ErrConflict)
	}
	return version, nil
}

func (m *Manager) Synchronize() error {
	prepared, err := PrepareSynchronization(m)
	if err != nil {
		return err
	}
	return m.ApplyPreparedSynchronization(prepared)
}

func (m *Manager) prepareSynchronization() (func() error, error) {
	switch {
	case m.remoteClient != nil && m.remotePath != "":
		return m.prepareRemoteSynchronization()
	case m.path != "":
		return m.prepareLocalSynchronization()
	default:
		return nil, ErrNoPath
	}
}

// PrepareSynchronization reads and merges on a snapshot without writing.
func PrepareSynchronization(current *Manager) (PreparedSynchronization, error) {
	if current == nil {
		return PreparedSynchronization{}, fmt.Errorf("session manager is required")
	}
	prepared := current.cloneForBackground()
	write, err := prepared.prepareSynchronization()
	return PreparedSynchronization{snapshot: prepared, write: write}, err
}

// PrepareRemoteBindingSynchronization prepares the WebDAV and cache images
// without writing either one.
func PrepareRemoteBindingSynchronization(
	current *Manager,
	client webdav.Client,
	path string,
) (PreparedSynchronization, error) {
	if current == nil {
		return PreparedSynchronization{}, fmt.Errorf("session manager is required")
	}
	prepared := current.cloneForBackground()
	write, err := prepared.prepareRemoteBindingSynchronization(client, path)
	return PreparedSynchronization{snapshot: prepared, write: write}, err
}

func (m *Manager) prepareRemoteBindingSynchronization(client webdav.Client, path string) (func() error, error) {
	localPath, checkCache, err := m.prepareRemoteBindingCacheCheck()
	if err != nil {
		return nil, err
	}
	return m.prepareRemoteBindingWrite(client, path, localPath, checkCache)
}

func (m *Manager) prepareRemoteBindingCacheCheck() (string, func() error, error) {
	if m.path == "" {
		return "", nil, ErrNoPath
	}
	// The local save path may be a symlink. Replace its target, not the link.
	localPath, err := filepath.EvalSymlinks(m.path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve local vault before WebDAV sync: %w", err)
	}
	cache, err := os.ReadFile(localPath)
	if err != nil {
		return "", nil, fmt.Errorf("read local cache before WebDAV sync: %w", err)
	}
	if len(m.baseline) > 0 && !bytes.Equal(cache, m.baseline) {
		return "", nil, fmt.Errorf("local cache changed before WebDAV sync: %w", ErrVaultSelectionChanged)
	}
	return localPath, func() error {
		target, err := filepath.EvalSymlinks(m.path)
		if err != nil {
			return fmt.Errorf("resolve local vault before cache update: %w", err)
		}
		if target != localPath {
			return ErrVaultSelectionChanged
		}
		return checkVaultFileRevision(localPath, cache)
	}, nil
}

func (m *Manager) prepareRemoteBindingWrite(client webdav.Client, path, localPath string, checkCache func() error) (func() error, error) {
	client = boundedRemoteClient(client)
	remote, config, version, err := loadRemoteSource(client, path, m.key)
	if err != nil {
		return nil, err
	}
	if !isStrongWebDAVETag(version.ETag) {
		return nil, fmt.Errorf("saved WebDAV sync requires a strong ETag to avoid overwriting a newer remote vault")
	}
	merged, current, err := m.mergedForWebDAVPush(remote)
	if err != nil {
		return nil, err
	}
	return m.prepareMergedRemoteBindingWrite(client, path, localPath, checkCache, merged, current, config, version)
}

func (m *Manager) prepareMergedRemoteBindingWrite(
	client webdav.Client, path, localPath string, checkCache func() error,
	merged, current vault.Model, config *vault.KDBXConfig, version webdav.Version,
) (func() error, error) {
	if err := m.checkSynchronizationDraft(merged); err != nil {
		return nil, err
	}
	local := merged
	copyTreeLayout(&local, current)
	if err := local.ValidateGroupMerge(); err != nil {
		return nil, err
	}
	encodedLocal, err := encodeModelWithConfig(local, m.key, m.config)
	if err != nil {
		return nil, err
	}
	encodedRemote, err := encodeModelWithConfig(merged, m.key, configOrCurrent(config, m.config))
	if err != nil {
		return nil, err
	}
	return func() error {
		if err := checkCache(); err != nil {
			return err
		}
		if _, err := client.Save(path, bytes.NewReader(encodedRemote), version); err != nil {
			return fmt.Errorf("save synchronized remote %s: %w", path, err)
		}
		if err := replaceFileAtomicallyChecked(localPath, encodedLocal, checkCache); err != nil {
			return fmt.Errorf("%w: %w", ErrRemoteSyncCacheUpdate, err)
		}
		m.model, m.locked = local, false
		m.setPersistedBytes(encodedLocal)
		return nil
	}, nil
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

// ApplyPreparedSynchronization serializes the writes and installation with
// attachment and revision changes. Only an encrypted image is installed if
// the original vault has since been quick-locked.
func (m *Manager) ApplyPreparedSynchronization(prepared PreparedSynchronization) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.applyPreparedSynchronization(prepared)
}

func (m *Manager) applyPreparedSynchronization(prepared PreparedSynchronization) error {
	if prepared.write == nil || prepared.snapshot.syncOrigin != m.vaultAttachment() {
		return ErrVaultSelectionChanged
	}
	if err := prepared.write(); err != nil {
		return err
	}
	state := prepared.snapshot.managerState
	m.syncRevision++
	if m.locked {
		m.encoded = state.encoded
		m.baseline = state.baseline
		m.remoteVersion = state.remoteVersion
		m.remoteSecurityBase = state.remoteSecurityBase
		m.lockedSettings = state.securitySettings()
		m.lockedAuthorization = projectLockedAuthorization(state.model)
		return nil
	}
	m.managerState = state
	m.syncDraftID = ""
	m.syncTemplate = false
	return nil
}

// SynchronizationIsCurrent reports whether the committed result is still
// current when its caller is ready to refresh the UI. Call it only after
// ApplyPreparedSynchronization succeeds.
func (m *Manager) SynchronizationIsCurrent(prepared PreparedSynchronization) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if prepared.snapshot == nil {
		return false
	}
	committed := prepared.snapshot.syncOrigin
	committed.epoch++
	return committed == m.vaultAttachment()
}

// SnapshotForSynchronization creates an isolated session on which callers
// can stage edits without changing the live model or its merge baseline. It
// captures the original attachment before any staging or background work.
func (m *Manager) SnapshotForSynchronization() *Manager {
	return m.cloneForBackground()
}

// ProtectSynchronizationDraft requires the edited item to survive the merge.
// Use it on a snapshot created for a single synchronization.
func (m *Manager) ProtectSynchronizationDraft(id string, template bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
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

func (m *Manager) cloneForBackground() *Manager {
	m.mu.Lock()
	defer m.mu.Unlock()
	origin := m.syncOrigin
	diagnosticOrigin := m.diagnosticOrigin
	if origin.manager == nil {
		origin = m.vaultAttachment()
		diagnosticOrigin = m.mutationRevision()
	}
	clone := &Manager{managerState: m.managerState, syncOrigin: origin, diagnosticOrigin: diagnosticOrigin}
	clone.model = cloneModel(m.model)
	clone.encoded = slices.Clone(m.encoded)
	clone.key.KeyFileData = slices.Clone(m.key.KeyFileData)
	if m.config != nil {
		// Lock can clear the live passkey vault key while this already
		// authorized snapshot is still running. Do not share key storage.
		config := *m.config
		config.PasskeyVaultKey = slices.Clone(config.PasskeyVaultKey)
		clone.config = &config
	}
	if m.remoteClient != nil {
		client := *m.remoteClient
		clone.remoteClient = &client
	}
	return clone
}

func (m *Manager) SynchronizeFromLocal(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	m.mu.Lock()
	defer m.mu.Unlock()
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
	m.mu.Lock()
	defer m.mu.Unlock()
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
	m.syncRevision++
	return nil
}

func (m *Manager) SynchronizeFromRemote(client webdav.Client, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	client = boundedRemoteClient(client)
	slog.Info("vault synchronization started", "operation", "pull", "source", "webdav")
	other, config, version, err := m.readSyncPeer(client, path, loadRemoteSource)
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
	m.mu.Lock()
	defer m.mu.Unlock()
	client = boundedRemoteClient(client)
	slog.Info("vault synchronization started", "operation", "push", "source", "webdav")
	other, config, version, err := m.readSyncPeer(client, path, loadRemoteSourceOrEmpty)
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
	m.syncRevision++
	logVaultModel("vault synchronization completed", "push", "webdav", merged)
	return nil
}

// readSyncPeer returns with m.mu held; the network read must not delay a lock
// or attachment change. Only a still-current revision may use the result.
func (m *Manager) readSyncPeer(
	client webdav.Client, path string,
	load func(webdav.Client, string, vault.MasterKey) (vault.Model, *vault.KDBXConfig, webdav.Version, error),
) (vault.Model, *vault.KDBXConfig, webdav.Version, error) {
	if m.locked {
		return vault.Model{}, nil, webdav.Version{}, ErrLocked
	}
	key, revision := cloneMasterKey(m.key), m.mutationRevision()
	defer clear(key.KeyFileData)
	m.mu.Unlock()
	model, config, version, err := load(client, path, key)
	m.mu.Lock()
	if err == nil && revision != m.mutationRevision() {
		return vault.Model{}, nil, webdav.Version{}, ErrVaultSelectionChanged
	}
	return model, config, version, err
}

// AdoptRemoteTarget binds to the revision actually written by the preceding
// push. A newer peer revision must be merged, never adopted as the baseline.
func (m *Manager) AdoptRemoteTarget(client webdav.Client, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return ErrLocked
	}
	pushed := m.lastRemotePush
	if pushed == nil || pushed.baseURL != client.BaseURL || pushed.path != path || pushed.username != client.Username {
		return fmt.Errorf("cannot adopt remote %s without a matching successful push", path)
	}
	m.remoteClient = &client
	m.remotePath = path
	m.remoteVersion = pushed.version
	m.requireRemoteETag = true
	m.path = ""
	m.baseline = pushed.image
	m.lastRemotePush = nil
	m.vaultAttachmentChanged()
	return nil
}

func (m *Manager) SaveAs(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.saveToPath(path); err != nil {
		return err
	}

	if m.path != path {
		m.path = path
		m.vaultAttachmentChanged()
	}
	return nil
}

func (m *Manager) Replace(model vault.Model) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replace(model)
}

func (m *Manager) replace(model vault.Model) {
	m.lockedAuthorization = LockedAuthorization{}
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
	m.syncRevision++
}

// MutationSnapshot captures the model and commit revision under the same lock.
// A locked vault returns its revision but does not expose the model.
func (m *Manager) MutationSnapshot() (vault.Model, MutationRevision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	revision := m.mutationRevision()
	if m.locked {
		return vault.Model{}, revision, ErrLocked
	}
	return cloneModel(m.model), revision, nil
}

func (m *Manager) mutationRevision() MutationRevision {
	return MutationRevision{selection: m.vaultSelection(), revision: m.syncRevision}
}

// CommitMutation installs a hosted edit only if it used the current model.
func (m *Manager) CommitMutation(revision MutationRevision, model vault.Model) (vault.Model, MutationRevision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() || m.locked {
		return vault.Model{}, MutationRevision{}, ErrVaultSelectionChanged
	}
	m.replace(model)
	return cloneModel(m.model), m.mutationRevision(), nil
}

// CommitEdit applies an editor change and any required autosave together.
// A failed save leaves the current model and lock state untouched.
func (m *Manager) CommitEdit(revision MutationRevision, model vault.Model, autoSave, autoSaveRemote bool) (saved bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != m.mutationRevision() || m.locked {
		return false, ErrVaultSelectionChanged
	}
	if !autoSave || !m.hasSaveTarget() || (m.isRemote() && !autoSaveRemote) {
		m.replace(model)
		return false, nil
	}
	var expected webdav.Version
	if m.isRemote() {
		expected, err = m.expectedRemoteWriteVersion(false)
		if err != nil {
			return false, err
		}
	}
	next := Manager{managerState: m.managerState}
	next.replace(model)
	if next.isRemote() {
		err = next.writeRemote(expected)
	} else {
		err = next.saveToPath(next.path)
	}
	if err != nil {
		return false, err
	}
	m.managerState = next.managerState
	m.syncRevision++
	return true, nil
}

func (m *Manager) Current() (vault.Model, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked {
		return vault.Model{}, ErrLocked
	}

	// Mutations must go through Replace rather than aliasing the live model.
	return cloneModel(m.model), nil
}

func (m *Manager) Lock() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lock()
}

func (m *Manager) lock() error {
	if m.locked {
		if m.quickLocked {
			m.clearQuickUnlockKey()
			m.syncRevision++
		}
		return nil
	}
	if err := m.encodeForLock(); err != nil {
		return err
	}
	m.clearQuickUnlockKey()
	m.syncRevision++
	return nil
}

// QuickLock encrypts and removes the live vault model while retaining its
// master key only in this process for an explicitly requested quick unlock.
func (m *Manager) QuickLock() error {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	m.lockedAuthorization = projectLockedAuthorization(model)
	m.model = vault.Model{}
	m.dropDecodedConfig()
	m.locked = true
	m.vaultGeneration++
	return nil
}

func (m *Manager) clearQuickUnlockKey() {
	m.key.Password = ""
	clear(m.key.KeyFileData)
	m.key.KeyFileData = nil
	m.quickLocked = false
}

func (m *Manager) dropDecodedConfig() {
	m.lockedSettings = vault.DetectSecuritySettings(m.config)
	if m.config != nil {
		clear(m.config.PasskeyVaultKey)
		m.config = nil
	}
}

func (m *Manager) Unlock(key vault.MasterKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	prepared, err := PrepareUnlock(m.encoded, key)
	if err != nil {
		return err
	}
	m.applyPreparedUnlock(prepared)
	return nil
}

// QuickUnlock unlocks a quick-locked vault with the master key retained only
// by the current process.
func (m *Manager) QuickUnlock() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.quickUnlock()
}

func (m *Manager) quickUnlock() error {
	if !m.quickUnlockAvailable() {
		return ErrQuickUnlockUnavailable
	}
	prepared, err := PrepareUnlock(m.encoded, m.key)
	if err != nil {
		m.clearQuickUnlockKey()
		return fmt.Errorf("quick unlock vault: %w", err)
	}
	m.applyPreparedUnlock(prepared)
	return nil
}

// QuickUnlockWithSuffix attempts quick unlock with the final three password
// characters. A mismatch destroys the retained key so another quick-unlock
// attempt cannot be made.
func (m *Manager) QuickUnlockWithSuffix(suffix string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.quickUnlockSuffixAvailable() {
		return ErrQuickUnlockUnavailable
	}
	passwordRunes := []rune(m.key.Password)
	want := string(passwordRunes[len(passwordRunes)-3:])
	if subtle.ConstantTimeCompare([]byte(suffix), []byte(want)) != 1 {
		m.clearQuickUnlockKey()
		return ErrQuickUnlockFailed
	}
	return m.quickUnlock()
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
// output and decodes the same file snapshot without modifying the file.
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
	return decodeLocalOpen(path, content, key)
}

func prepareLocalOpenContent(path string, content []byte, key vault.MasterKey) (PreparedLocalOpen, error) {
	prepared, err := decodeLocalOpen(path, content, key)
	if err != nil {
		return PreparedLocalOpen{}, err
	}
	repairPreparedLocalOpen(&prepared)
	prepared.Model = normalizeUnderRoot(prepared.Model, prepared.VaultRoot)
	return prepared, nil
}

func decodeLocalOpen(path string, content []byte, key vault.MasterKey) (PreparedLocalOpen, error) {
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return PreparedLocalOpen{}, fmt.Errorf("open %s: %w", path, err)
	}
	logVaultModel("vault opened", "open", "local", model)
	return PreparedLocalOpen{
		Model:     model,
		Config:    config,
		Path:      path,
		Key:       cloneMasterKey(key),
		Encoded:   content,
		VaultRoot: vaultview.KeepassRoot,
		Warning:   normalizationWarning(config),
	}, nil
}

func repairPreparedLocalOpen(prepared *PreparedLocalOpen) {
	config := prepared.Config
	if needsCompatibilityRepair(config) {
		logVaultModel("vault compatibility repair started", "open", "local", prepared.Model)
		migrated, err := encodeModelWithConfig(prepared.Model, prepared.Key, config)
		if err == nil {
			err = replaceFileAtomically(prepared.Path, migrated)
		}
		if err != nil {
			slog.Warn("vault compatibility repair could not be saved", "source", "local")
			prepared.Warning = migrationDeferredWarning(err)
		} else {
			logVaultModel("vault compatibility repair saved", "open", "local", prepared.Model)
			prepared.Encoded = migrated
			config.LegacyMultiRootTree = false
			config.InvalidRecycleRootTree = false
			config.EntryIDRepairs = 0
			config.DuplicateEntryUUIDs = 0
		}
	}
}

func PrepareRemoteOpen(client webdav.Client, path string, key vault.MasterKey) (PreparedRemoteOpen, error) {
	prepared, err := readRemoteOpen(client, path, key)
	if err != nil {
		return PreparedRemoteOpen{}, err
	}
	finishRemoteOpen(&prepared)
	return prepared, nil
}

func readRemoteOpen(client webdav.Client, path string, key vault.MasterKey) (PreparedRemoteOpen, error) {
	content, version, err := boundedRemoteClient(client).Open(path)
	if err != nil {
		return PreparedRemoteOpen{}, fmt.Errorf("open remote %s: %w", path, err)
	}
	model, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), key)
	if err != nil {
		return PreparedRemoteOpen{}, fmt.Errorf("decode remote %s: %w", path, err)
	}
	logVaultModel("vault opened", "open", "webdav", model)
	return PreparedRemoteOpen{
		Model: model, Config: config, Client: client, Path: path,
		Key: cloneMasterKey(key), Encoded: content, VaultRoot: vaultview.KeepassRoot,
		RemoteVersion: version, Warning: normalizationWarning(config),
	}, nil
}

func finishRemoteOpen(prepared *PreparedRemoteOpen) {
	model, config := prepared.Model, prepared.Config
	if needsCompatibilityRepair(config) {
		logVaultModel("vault compatibility repair started", "open", "webdav", model)
		migrated, err := encodeModelWithConfig(model, prepared.Key, config)
		version := prepared.RemoteVersion
		if err == nil {
			if !isStrongWebDAVETag(version.ETag) {
				err = webdav.ErrConflict
			} else {
				version, err = boundedRemoteClient(prepared.Client).Save(prepared.Path, bytes.NewReader(migrated), version)
			}
		}
		if err != nil {
			slog.Warn("vault compatibility repair could not be saved", "source", "webdav")
			prepared.Warning = migrationDeferredWarning(err)
		} else {
			logVaultModel("vault compatibility repair saved", "open", "webdav", model)
			prepared.Encoded, prepared.RemoteVersion = migrated, version
			config.LegacyMultiRootTree = false
			config.InvalidRecycleRootTree = false
			config.EntryIDRepairs = 0
			config.DuplicateEntryUUIDs = 0
		}
	}
	prepared.Model = normalizeUnderRoot(model, prepared.VaultRoot)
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyPreparedLocalOpen(prepared)
}

// ApplyPreparedLocalPasskeyOpen verifies the chooser selection and file image
// before performing any compatibility repair or installing the opened vault.
func (m *Manager) ApplyPreparedLocalPasskeyOpen(selection VaultSelection, prepared PreparedLocalOpen) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if selection != m.vaultSelection() || m.hasVault() {
		return ErrVaultSelectionChanged
	}
	if err := checkVaultFileRevision(prepared.Path, prepared.Encoded); err != nil {
		return err
	}
	repairPreparedLocalOpen(&prepared)
	prepared.Model = normalizeUnderRoot(prepared.Model, prepared.VaultRoot)
	m.applyPreparedLocalOpen(prepared)
	return nil
}

func (m *Manager) applyPreparedLocalOpen(prepared PreparedLocalOpen) {
	m.lockedAuthorization = LockedAuthorization{}
	m.model = prepared.Model
	m.config = prepared.Config
	m.path = prepared.Path
	m.key = cloneMasterKey(prepared.Key)
	m.vaultRoot = prepared.VaultRoot
	m.setPersistedBytes(prepared.Encoded)
	m.locked = false
	m.quickLocked = false
	m.remoteClient = nil
	m.remotePath = ""
	m.remoteVersion = webdav.Version{}
	m.requireRemoteETag = false
	m.lastRemotePush = nil
	m.warning = prepared.Warning
	m.vaultAttachmentChanged()
}

func (m *Manager) ApplyPreparedRemoteOpen(prepared PreparedRemoteOpen) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyPreparedRemoteOpen(prepared)
}

func (m *Manager) applyPreparedRemoteOpen(prepared PreparedRemoteOpen) {
	m.lockedAuthorization = LockedAuthorization{}
	m.model = prepared.Model
	m.config = prepared.Config
	m.key = cloneMasterKey(prepared.Key)
	m.vaultRoot = prepared.VaultRoot
	m.setPersistedBytes(prepared.Encoded)
	m.locked = false
	m.quickLocked = false
	m.remoteClient = &prepared.Client
	m.remotePath = prepared.Path
	m.remoteVersion = prepared.RemoteVersion
	m.requireRemoteETag = false
	m.lastRemotePush = nil
	m.path = ""
	m.warning = prepared.Warning
	m.vaultAttachmentChanged()
}

// PasswordUnlockSnapshot returns an isolated encrypted image along with the
// selection against which its background decode may be installed.
func (m *Manager) PasswordUnlockSnapshot() ([]byte, VaultSelection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.encoded), m.vaultSelection()
}

// ApplyPreparedLockedUnlock installs the result only if the same locked
// vault still holds the image used for the decode.
func (m *Manager) ApplyPreparedLockedUnlock(selection VaultSelection, encoded []byte, prepared PreparedUnlock) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.locked || selection != m.vaultSelection() || !bytes.Equal(encoded, m.encoded) {
		return false
	}
	m.applyPreparedUnlock(prepared)
	return true
}

func (m *Manager) ApplyPreparedUnlock(prepared PreparedUnlock) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyPreparedUnlock(prepared)
}

func (m *Manager) applyPreparedUnlock(prepared PreparedUnlock) {
	if !m.locked {
		// Reloading an already unlocked vault may replace unsaved content.
		m.syncRevision++
	}
	m.model = prepared.Model
	m.lockedAuthorization = LockedAuthorization{}
	m.config = prepared.Config
	m.key = cloneMasterKey(prepared.Key)
	m.vaultRoot = prepared.VaultRoot
	m.locked = false
	m.quickLocked = false
	m.warning = prepared.Warning
	m.vaultGeneration++
}

func (m *Manager) ChangeMasterKey(key vault.MasterKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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

	m.key = cloneMasterKey(key)
	m.config = config
	m.encoded = encoded.Bytes()
	m.baseline = nil // The persisted revision still uses the previous key.
	m.lastRemotePush = nil
	// A sync encrypted with the previous key must not be installed.
	m.syncRevision++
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

	if m.isRemote() {
		// SaveAs may write a local copy without changing the configured
		// WebDAV source. The copy is not a revision of that source.
		m.encoded = encoded
		m.syncRevision++
	} else {
		m.setPersistedBytes(encoded)
	}
	return nil
}

func (m *Manager) setPersistedBytes(encoded []byte) {
	m.encoded, m.baseline = encoded, encoded
	m.remoteSecurityBase = nil
	m.syncRevision++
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

func (m *Manager) prepareLocalSynchronization() (func() error, error) {
	current, err := m.currentModelForPersistence()
	if err != nil {
		return nil, err
	}

	content, err := os.ReadFile(m.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return func() error {
				if err := checkVaultFileRevision(m.path, nil); err != nil {
					return err
				}
				return m.saveToPath(m.path)
			}, nil
		}
		return nil, fmt.Errorf("read %s: %w", m.path, err)
	}

	latest, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), m.key)
	if err != nil {
		return nil, fmt.Errorf("open %s for synchronize: %w", m.path, err)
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
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, merged, m.key, config); err != nil {
		return nil, fmt.Errorf("encode synchronized vault: %w", err)
	}
	return func() error {
		if err := checkVaultFileRevision(m.path, content); err != nil {
			return err
		}
		if err := os.WriteFile(m.path, encoded.Bytes(), 0o600); err != nil {
			return fmt.Errorf("write synchronized %s: %w", m.path, err)
		}

		m.model = merged
		m.config = config
		m.setPersistedBytes(encoded.Bytes())
		m.locked = false
		return nil
	}, nil
}

func (m *Manager) prepareRemoteSynchronization() (func() error, error) {
	client := boundedRemoteClient(*m.remoteClient)
	current, err := m.currentModelForPersistence()
	if err != nil {
		return nil, err
	}

	content, version, err := client.Open(m.remotePath)
	if err != nil {
		return nil, fmt.Errorf("open remote %s for synchronize: %w", m.remotePath, err)
	}
	if (m.requireRemoteETag || m.syncOrigin.manager != nil || m.remoteSecurityBase != nil) && !isStrongWebDAVETag(version.ETag) {
		return nil, fmt.Errorf("cannot synchronize remote %s without a strong ETag: %w", m.remotePath, webdav.ErrConflict)
	}

	latest, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(content), m.key)
	if err != nil {
		return nil, fmt.Errorf("decode remote %s for synchronize: %w", m.remotePath, err)
	}
	config, err = m.applyPendingRemoteSecuritySettings(config)
	if err != nil {
		return nil, fmt.Errorf("apply pending security settings to remote revision: %w", err)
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
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&encoded, merged, m.key, config); err != nil {
		return nil, fmt.Errorf("encode synchronized remote vault: %w", err)
	}

	return func() error {
		nextVersion, err := client.Save(m.remotePath, bytes.NewReader(encoded.Bytes()), version)
		if err != nil {
			return fmt.Errorf("save synchronized remote %s: %w", m.remotePath, err)
		}

		m.model = merged
		m.config = config
		m.setPersistedBytes(encoded.Bytes())
		m.remoteVersion = nextVersion
		m.locked = false
		return nil
	}, nil
}

func (m *Manager) applyPendingRemoteSecuritySettings(config *vault.KDBXConfig) (*vault.KDBXConfig, error) {
	if m.remoteSecurityBase == nil {
		return config, nil
	}
	base, wanted := *m.remoteSecurityBase, m.securitySettings()
	var changes vault.SecuritySettings
	if wanted.Cipher != base.Cipher {
		changes.Cipher = wanted.Cipher
	}
	if wanted.KDF != base.KDF {
		changes.KDF = wanted.KDF
	}
	return vault.ApplySecuritySettings(config, changes)
}

// Cap requests without changing the caller's client or a shorter timeout.
func boundedRemoteClient(client webdav.Client) webdav.Client {
	const timeout = 30 * time.Second
	httpClient := client.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	if httpClient.Timeout <= 0 || httpClient.Timeout > timeout {
		bounded := *httpClient
		bounded.Timeout = timeout
		client.HTTPClient = &bounded
	}
	return client
}

// checkVaultFileRevision detects an out-of-process save since preparation.
// A nil image denotes a previously absent file.
func checkVaultFileRevision(path string, expected []byte) error {
	actual, err := os.ReadFile(path)
	if expected == nil && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check vault file %s: %w", path, err)
	}
	if err != nil || expected == nil || !bytes.Equal(actual, expected) {
		return fmt.Errorf("check %s: %w", path, ErrVaultFileChanged)
	}
	return nil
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
	tree, err := m.reconcilePeerGroupTrees(current, other, nil)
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
	tree, err := m.reconcilePeerGroupTrees(current, other, nil)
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
	tree, err := m.reconcilePeerGroupTrees(current, other, nil)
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

func (m *Manager) reconcilePeerGroupTrees(current, peer vault.Model, display *vault.GroupPathCollisionDisplay) (vault.GroupMerge, error) {
	return reconcilePeerGroupsWithBaseline(current, peer, m.baseModel, display)
}

func reconcilePeerGroupsWithBaseline(current, peer vault.Model, readBase func() (vault.Model, error), display *vault.GroupPathCollisionDisplay) (vault.GroupMerge, error) {
	if !peer.HasGroupRoot() || current.SharesGroupRoot(peer) {
		return reconcileWebDAVGroupTrees(vault.Model{}, current, peer, display)
	}
	base, err := readBase()
	if err != nil {
		return vault.GroupMerge{}, err
	}
	return reconcileWebDAVGroupTrees(base, current, peer, display)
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
		expected, err := m.expectedRemoteWriteVersion(false)
		if err != nil {
			return err
		}
		client := boundedRemoteClient(*m.remoteClient)
		version, err := client.Save(m.remotePath, bytes.NewReader(encoded), expected)
		if err != nil {
			return fmt.Errorf("save synchronized remote %s: %w", m.remotePath, err)
		}
		if version.ETag == "" {
			// Some servers only return the revision on GET. Never adopt
			// a concurrent writer's ETag for our different image.
			content, fetched, err := client.Open(m.remotePath)
			if err != nil {
				return fmt.Errorf("reopen synchronized remote %s: %w", m.remotePath, err)
			}
			if !bytes.Equal(content, encoded) {
				return fmt.Errorf("remote %s changed after synchronization: %w", m.remotePath, webdav.ErrConflict)
			}
			version = fetched
		}
		m.remoteVersion = version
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
	return replaceFileAtomicallyChecked(path, content, nil)
}

func replaceFileAtomicallyChecked(path string, content []byte, check func() error) (returnErr error) {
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

func configOrCurrent(config, fallback *vault.KDBXConfig) *vault.KDBXConfig {
	if config != nil {
		return config
	}
	return fallback
}

func pathKey(path []string) string {
	return strings.Join(path, "\x00")
}
