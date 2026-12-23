package appui

import (
	"bytes"
	"errors"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/filecommit"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultview"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

func TestUIStopRemoteSyncClearsAutomaticAssociationsOnRestart(t *testing.T) {
	t.Parallel()
	u, manager, peer, key := openAdoptedBellagioVault(t)
	binding, _ := u.selectedVaultRemoteBinding()
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := model.RemoteProfileByID(binding.RemoteProfileID)
	if err != nil {
		t.Fatal(err)
	}
	equivalent := profile
	equivalent.ID, equivalent.Name = "crew-copy", "Crew copy"
	equivalent.BaseURL += "/"
	equivalent.Path = "/" + equivalent.Path
	mirage := vault.RemoteProfile{
		ID: "mirage", Name: "Mirage", Backend: vault.RemoteBackendWebDAV,
		BaseURL: "https://mirage.example.invalid", Path: "vaults/mirage.kdbx",
	}
	model.UpsertRemoteProfile(equivalent)
	model.UpsertRemoteProfile(mirage)
	manager.Replace(model)
	automatic := string(appstate.SyncModeAutomaticOnOpenSave)
	alias := filepath.Join(filepath.Dir(binding.LocalVaultPath), "crew-alias.kdbx")
	if err := os.Symlink(binding.LocalVaultPath, alias); err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("cannot create symlink: %v", err)
		}
		t.Fatal(err)
	}
	otherVault := filepath.Join(t.TempDir(), "terry.kdbx")
	unavailableAlias := filepath.Join(t.TempDir(), "service-elevator.kdbx")
	other := recentRemoteRecord{
		BaseURL: profile.BaseURL, Path: "vaults/terry.kdbx", LocalVaultPath: otherVault,
		RemoteProfileID: binding.RemoteProfileID, CredentialEntryID: binding.CredentialEntryID, SyncMode: automatic,
	}
	u.recentRemotes = append(u.recentRemotes, recentRemoteRecord{
		BaseURL: equivalent.BaseURL, Path: equivalent.Path, LocalVaultPath: alias,
		RemoteProfileID: equivalent.ID, CredentialEntryID: binding.CredentialEntryID, SyncMode: automatic,
	}, recentRemoteRecord{
		BaseURL: mirage.BaseURL, Path: mirage.Path, LocalVaultPath: binding.LocalVaultPath,
		RemoteProfileID: mirage.ID, CredentialEntryID: binding.CredentialEntryID, SyncMode: automatic,
	}, other, recentRemoteRecord{
		BaseURL: mirage.BaseURL, Path: "vaults/service-elevator.kdbx", LocalVaultPath: unavailableAlias,
		RemoteProfileID: mirage.ID, CredentialEntryID: binding.CredentialEntryID, SyncMode: automatic,
	})
	if err := u.saveRecentRemotes(); err != nil {
		t.Fatal(err)
	}
	otherImage := readEntrySyncBytes(t, binding.LocalVaultPath)
	requests := peer.requests
	if err := u.removeSelectedRemoteBindingAction(); err != nil {
		t.Fatal(err)
	}
	if peer.requests != requests {
		t.Error("Stop contacted the remote peer")
	}
	if err := os.Symlink(binding.LocalVaultPath, unavailableAlias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherVault, otherImage, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := &session.Manager{}
	restarted := newUIWithSession("phone", reopened, statePaths{RecentRemotesPath: u.recentRemotesPath})
	if record, ok := restarted.boundRecentRemoteForLocalVault(alias); ok {
		t.Fatalf("restarted crew alias still has a binding to the equivalent target: %q", record.RemoteProfileID)
	}
	if record, ok := restarted.boundRecentRemoteForLocalVault(binding.LocalVaultPath); !ok ||
		record.RemoteProfileID != mirage.ID || record.SyncMode != string(appstate.SyncModeManual) {
		t.Fatalf("restarted Bellagio association = %q (%q), want manual Mirage", record.RemoteProfileID, record.SyncMode)
	}
	if record, ok := restarted.boundRecentRemoteForLocalVault(otherVault); !ok ||
		record.RemoteProfileID != other.RemoteProfileID || record.CredentialEntryID != other.CredentialEntryID ||
		record.effectiveSyncMode() != appstate.SyncModeAutomaticOnOpenSave {
		t.Errorf("restarted Terry association changed: profile=%q, mode=%q", record.RemoteProfileID, record.SyncMode)
	}
	if err := reopened.Open(unavailableAlias, key); err != nil {
		t.Fatal(err)
	}
	restarted.setSelectedVaultPath(unavailableAlias)
	restarted.syncSavedRemoteBindingSelection()
	restored, _, ok, err := restarted.resolvedSelectedVaultRemoteBindingForAutoSync()
	if err != nil || !ok || restored.SyncMode != appstate.SyncModeManual {
		t.Errorf("automatic binding via restored Bellagio alias: mode=%q, ok=%t, err=%v; want manual binding",
			restored.SyncMode, ok, err)
	}
	if err := os.Remove(unavailableAlias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherVault, unavailableAlias); err != nil {
		t.Fatal(err)
	}
	for name, action := range map[string]func() error{
		"automatic sync on open": restarted.synchronizeSelectedRemoteBindingOnOpen,
		"save":                   restarted.saveAction,
	} {
		if err := action(); err == nil || !strings.Contains(err.Error(), "changed local vault path") {
			t.Errorf("%s(Bellagio alias changed since open) = %v, want changed local vault path error", name, err)
		}
	}
	if !bytes.Equal(readEntrySyncBytes(t, otherVault), otherImage) {
		t.Error("Save(Bellagio alias changed since open) modified the other vault")
	}
	restarted.setSelectedVaultPath(binding.LocalVaultPath)
	restarted.masterPassword.SetText(key.Password)
	if err := restarted.openVaultAction(); err != nil {
		t.Fatalf("restarted Open(Bellagio) = %v, want local open", err)
	}
	if reopened.IsRemote() || restarted.selectedVaultRemoteSyncMode != appstate.SyncModeManual {
		t.Fatal("restarted Open(Bellagio) reactivated automatic sync")
	}
	if err := restarted.saveAction(); err != nil {
		t.Errorf("restarted Save(Bellagio) = %v, want local save", err)
	}
	local, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{equivalent.ID, mirage.ID} {
		if _, err := local.RemoteProfileByID(id); err != nil {
			t.Errorf("reopened profile %q lookup = %v, want preserved profile", id, err)
		}
	}
	if _, err := local.EntryByID(binding.CredentialEntryID); err != nil {
		t.Errorf("reopened credential lookup = %v, want preserved entry", err)
	}
}

func TestUIStopRemoteSyncReportsRecentSettingsPersistenceFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		publish   func(string, string) (bool, error)
		message   string
		wantBound bool
	}{
		{
			name: "before_rename",
			publish: func(_, _ string) (bool, error) {
				return false, errors.New("Bellagio preferences rename failed")
			},
			message: "restart settings were not replaced", wantBound: true,
		},
		{
			name: "parent_sync",
			publish: func(staged, dest string) (bool, error) {
				if err := os.Rename(staged, dest); err != nil {
					return false, err
				}
				return true, errors.New("Bellagio preferences parent sync failed")
			},
			message: "restart settings were replaced, but could not be made durable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, manager, peer, key := openAdoptedBellagioVault(t)
			binding, _ := u.selectedVaultRemoteBinding()
			u.recentRemotes[0].SyncMode = string(appstate.SyncModeAutomaticOnOpenSave)
			if err := u.saveRecentRemotes(); err != nil {
				t.Fatal(err)
			}
			before := readEntrySyncBytes(t, binding.LocalVaultPath)
			requests := peer.requests
			u.runAction("remove remote sync binding", func() error {
				return u.removeSelectedRemoteBindingWithPublisher(tc.publish)
			})
			if u.state.StatusMessage != "" || !strings.Contains(u.state.ErrorMessage, tc.message) ||
				!strings.Contains(u.state.ErrorMessage, "current session still uses WebDAV") {
				t.Errorf("Stop(Bellagio): status=%q, error=%q; want %q and no success", u.state.StatusMessage, u.state.ErrorMessage, tc.message)
			}
			if !manager.IsRemote() || manager.LocalVaultPath() != binding.LocalVaultPath || peer.requests != requests ||
				!bytes.Equal(readEntrySyncBytes(t, binding.LocalVaultPath), before) {
				t.Error("blocked Stop(Bellagio) changed the vault or active target, or contacted WebDAV")
			}
			local := reopenDetachedBellagio(t, binding.LocalVaultPath, key)
			if _, err := local.RemoteProfileByID(binding.RemoteProfileID); err != nil {
				t.Errorf("local profile lookup = %v, want original profile", err)
			}
			restarted := newUIWithSession("phone", &session.Manager{}, statePaths{RecentRemotesPath: u.recentRemotesPath})
			if record, ok := restarted.boundRecentRemoteForLocalVault(binding.LocalVaultPath); ok != tc.wantBound ||
				(ok && record.SyncMode != string(appstate.SyncModeAutomaticOnOpenSave)) {
				t.Errorf("restart association: bound=%t, mode=%q; want bound=%t (automatic if bound)", ok, record.SyncMode, tc.wantBound)
			}
		})
	}
}

func TestUIStopRemoteSyncRestartAfterGuardBlocksVaultPublication(t *testing.T) {
	t.Parallel()
	u, manager, peer, key := openAdoptedBellagioVault(t)
	binding, _ := u.selectedVaultRemoteBinding()
	local := reopenDetachedBellagio(t, binding.LocalVaultPath, key)
	mirage := vault.RemoteProfile{
		ID: "mirage", Name: "Mirage", Backend: vault.RemoteBackendWebDAV,
		BaseURL: "https://mirage.example.invalid", Path: "vaults/mirage.kdbx",
	}
	local.UpsertRemoteProfile(mirage)
	replacement := filepath.Join(filepath.Dir(binding.LocalVaultPath), "crew-revision.kdbx")
	writeKDBXMainTestFile(t, replacement, local, key)
	u.recentRemotes[0].SyncMode = string(appstate.SyncModeAutomaticOnOpenSave)
	u.recentRemotes = append(u.recentRemotes, recentRemoteRecord{
		BaseURL: mirage.BaseURL, Path: mirage.Path, LocalVaultPath: binding.LocalVaultPath,
		RemoteProfileID: mirage.ID, CredentialEntryID: binding.CredentialEntryID,
		SyncMode: string(appstate.SyncModeAutomaticOnOpenSave),
	})
	if err := u.saveRecentRemotes(); err != nil {
		t.Fatal(err)
	}
	requests := peer.requests
	u.runAction("remove remote sync binding", func() error {
		return u.removeSelectedRemoteBindingWithPublisher(func(staged, dest string) (bool, error) {
			published, err := filecommit.Replace(staged, dest)
			if err == nil {
				// Simulate an independent local writer after preferences are durable.
				if err := os.Rename(replacement, binding.LocalVaultPath); err != nil {
					t.Fatal(err)
				}
			}
			return published, err
		})
	})
	if !manager.IsRemote() || peer.requests != requests || u.state.StatusMessage != "" ||
		!strings.Contains(u.state.ErrorMessage, "automatic sync is disabled on restart") ||
		!strings.Contains(u.state.ErrorMessage, "The selected profile was not removed") {
		t.Fatalf("Stop(Bellagio, cache changed after preferences): remote=%t, status=%q, error=%q; want partial failure with original session active",
			manager.IsRemote(), u.state.StatusMessage, u.state.ErrorMessage)
	}
	reopened := &session.Manager{}
	restarted := newUIWithSession("phone", reopened, statePaths{RecentRemotesPath: u.recentRemotesPath})
	restarted.setSelectedVaultPath(binding.LocalVaultPath)
	restarted.masterPassword.SetText(key.Password)
	if record, ok := restarted.boundRecentRemoteForLocalVault(binding.LocalVaultPath); !ok ||
		record.RemoteProfileID != mirage.ID || record.SyncMode != string(appstate.SyncModeManual) {
		t.Fatalf("restart association = %q (%q), want manual Mirage", record.RemoteProfileID, record.SyncMode)
	}
	if err := restarted.openVaultAction(); err != nil {
		t.Fatalf("Open(Bellagio after failed vault publication) = %v, want local open", err)
	}
	if err := restarted.saveAction(); err != nil {
		t.Fatalf("Save(Bellagio after failed vault publication) = %v, want local save", err)
	}
	local, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{binding.RemoteProfileID, mirage.ID} {
		if _, err := local.RemoteProfileByID(id); err != nil {
			t.Errorf("restarted profile %q = %v, want preserved", id, err)
		}
	}
}

func TestUIStopRemoteSyncReportsVisibleVaultWithFailedParentSync(t *testing.T) {
	t.Parallel()
	u, manager, peer, _ := openAdoptedBellagioVault(t)
	u.state.Session = &detachSyncErrorSession{Manager: manager}
	requests := peer.requests
	u.runAction("remove remote sync binding", u.removeSelectedRemoteBindingAction)
	if u.state.StatusMessage != "" ||
		!strings.Contains(u.state.ErrorMessage, "automatic sync is disabled on restart and the current session is local") ||
		!strings.Contains(u.state.ErrorMessage, "durability could not be confirmed; use Save to retry") {
		t.Errorf("Stop(Bellagio, vault parent sync failure): status=%q, error=%q; want visible-but-not-durable warning and no success",
			u.state.StatusMessage, u.state.ErrorMessage)
	}
	if manager.IsRemote() || !u.state.Dirty || peer.requests != requests {
		t.Errorf("Stop(Bellagio, vault parent sync failure): remote=%t, dirty=%t, new requests=%d; want local, dirty, zero requests",
			manager.IsRemote(), u.state.Dirty, peer.requests-requests)
	}
	if err := u.saveAction(); err != nil || u.state.Dirty || peer.requests != requests {
		t.Errorf("Save(Bellagio after vault parent sync failure): err=%v, dirty=%t, new requests=%d; want durable local save",
			err, u.state.Dirty, peer.requests-requests)
	}
}

// The session tests inject at the filesystem boundary. Here we exercise the
// UI/state contract for the published-but-not-durable outcome.
type detachSyncErrorSession struct {
	*session.Manager
}

func (s *detachSyncErrorSession) RemoveRemoteBindingAfter(path, profile, credential string, beforePublish func(string) error) (bool, error) {
	published, err := s.Manager.RemoveRemoteBindingAfter(path, profile, credential, beforePublish)
	if err != nil {
		return published, err
	}
	return published, errors.New("Bellagio vault parent sync failed")
}

func TestUIStopRemoteSyncReturnsAdoptedSessionToImportedVault(t *testing.T) {
	t.Parallel()

	u, manager, peer, key := openAdoptedBellagioVault(t)
	path := u.vaultPath.Text()
	binding, ok := u.selectedVaultRemoteBinding()
	if !ok || binding.SyncMode != appstate.SyncModeManual || !manager.IsRemote() {
		t.Fatal("manual setup did not activate the configured remote target")
	}
	if err := runEntrySync(t, u); err != nil {
		t.Fatalf("Sync(Bellagio) before disconnect = %v, want success", err)
	}
	peer.offline = true
	requests := peer.requests

	editEntrySyncNotes(t, u, "rusty", "Meet by the service elevator")
	if !u.state.Dirty {
		t.Fatal("Save Entry(Rusty) in the offline remote session did not leave an unsaved edit")
	}
	u.runAction("remove remote sync binding", u.removeSelectedRemoteBindingAction)
	if u.state.ErrorMessage != "" || u.state.StatusMessage != "Remote sync is no longer set up for this vault." {
		t.Fatalf("Stop Using Remote Sync(Bellagio, offline): error=%q, status=%q; want success", u.state.ErrorMessage, u.state.StatusMessage)
	}
	if manager.IsRemote() || !manager.HasSaveTarget() || manager.LocalVaultPath() != path || u.state.Dirty {
		t.Errorf("stopped session: remote=%t, save target=%t, path=%q, dirty=%t; want false, true, %q, false",
			manager.IsRemote(), manager.HasSaveTarget(), manager.LocalVaultPath(), u.state.Dirty, path)
	}
	if u.shouldShowDirectRemoteSyncShortcut() || !u.shouldShowRemoteSyncSetupShortcut() {
		t.Error("Stop Using Remote Sync(Bellagio) did not switch the menu back to setup")
	}
	if record, ok := u.boundRecentRemoteForLocalVault(path); ok {
		t.Errorf("Stop Using Remote Sync(Bellagio) kept recent binding %q", record.RemoteProfileID)
	}
	reloaded := newUIWithSession("phone", &session.Manager{}, statePaths{RecentRemotesPath: u.recentRemotesPath})
	if _, ok := reloaded.boundRecentRemoteForLocalVault(path); ok {
		t.Error("reloaded recent remotes still bind the detached vault")
	}

	local := reopenDetachedBellagio(t, path, key)
	checkEntrySyncNotes(t, "cache immediately after Stop", local, "rusty", "Meet by the service elevator")
	if _, err := local.RemoteProfileByID(binding.RemoteProfileID); !errors.Is(err, vault.ErrRemoteProfileNotFound) {
		t.Errorf("reopened profile lookup = %v, want missing profile", err)
	}
	if _, err := local.EntryByID(binding.CredentialEntryID); err != nil {
		t.Errorf("reopened WebDAV sign-in lookup = %v, want preserved entry", err)
	}

	u.showEntriesSection()
	u.state.NavigateToPath([]string{"Crew"})
	u.filter()
	u.state.SelectedEntryID = "rusty"
	u.loadSelectedEntryIntoEditor()
	u.entryPath.SetText("Roof")
	if err := u.saveEntryAction(); err != nil {
		t.Fatalf("Save Entry(Rusty, Roof, offline) = %v, want success", err)
	}
	if u.state.Dirty || u.state.StatusMessage != "Entry saved to the vault." {
		t.Errorf("offline Save Entry(Rusty): dirty=%t, status=%q; want clean and saved", u.state.Dirty, u.state.StatusMessage)
	}
	local = reopenDetachedBellagio(t, path, key)
	entry, err := local.EntryByID("rusty")
	if err != nil || !slices.Equal(entry.Path, []string{vaultview.KeepassRoot, "Roof"}) {
		t.Errorf("reopened Rusty path = %v, %v; want Root / Roof", entry.Path, err)
	}
	if err := u.saveAction(); err != nil {
		t.Errorf("Save Vault(Bellagio, offline) = %v, want success", err)
	}
	// Opening from Remote Sync or editing a form must not change the active
	// vault's identity. Leave the previous remote target in the editors.
	u.lifecycleMode = "remote"
	u.vaultPath.SetText(filepath.Join(filepath.Dir(path), "mirage.kdbx"))
	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() after Stop Using Remote Sync(Bellagio) = %v, want success", err)
	}
	if got := u.currentVaultSummary(); got.Title != filepath.Base(path) || got.Detail != path {
		t.Errorf("currentVaultSummary() after Stop and lock = %+v, want local Bellagio file %q", got, path)
	}
	checkLockedVaultChooser(t, u, "LOCAL VAULT", filepath.Base(path)+"\n"+path, "Open Different Vault", "local")
	if got := peer.requests - requests; got != 0 {
		t.Errorf("Stop, saves, and lock workflow reached WebDAV %d times, want zero", got)
	}
}

func TestUIStopRemoteSyncRejectsChangedOriginalCache(t *testing.T) {
	t.Parallel()

	u, manager, peer, key := openAdoptedBellagioVault(t)
	path := u.vaultPath.Text()
	binding, _ := u.selectedVaultRemoteBinding()
	writeKDBXMainTestFile(t, path, vault.Model{
		Entries: []vault.Entry{{ID: "terry", Title: "Terry's separate vault"}},
	}, key)
	replacement := readEntrySyncBytes(t, path)
	editEntrySyncNotes(t, u, "rusty", "Meet by the service elevator")
	peer.offline = true
	requests := peer.requests

	u.runAction("remove remote sync binding", u.removeSelectedRemoteBindingAction)
	if u.state.ErrorMessage == "" || u.state.StatusMessage != "" {
		t.Errorf("Stop Using Remote Sync(Bellagio, replaced cache): error=%q, status=%q; want error and no success status",
			u.state.ErrorMessage, u.state.StatusMessage)
	}
	if selected, ok := u.selectedVaultRemoteBinding(); !ok || selected != binding {
		t.Error("failed Stop changed the selected binding")
	}
	if !manager.IsRemote() || !u.state.Dirty {
		t.Errorf("failed Stop: remote=%t, dirty=%t; want both true", manager.IsRemote(), u.state.Dirty)
	}
	current, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := current.RemoteProfileByID(binding.RemoteProfileID); err != nil {
		t.Errorf("failed Stop changed the live profile: %v", err)
	}
	checkEntrySyncNotes(t, "live vault after failed Stop", current, "rusty", "Meet by the service elevator")
	if !bytes.Equal(readEntrySyncBytes(t, path), replacement) {
		t.Error("failed Stop overwrote Terry's vault")
	}
	if got := peer.requests - requests; got != 0 {
		t.Errorf("failed Stop reached WebDAV %d times, want zero", got)
	}
}

func TestUIStopRemoteSyncRejectsDifferentLocalPath(t *testing.T) {
	t.Parallel()

	u, manager, peer, _ := openAdoptedBellagioVault(t)
	original := u.vaultPath.Text()
	copyPath := filepath.Join(t.TempDir(), "bellagio-copy.kdbx")
	// Even a valid save-as from this session is not its original cache.
	if err := manager.SaveAs(copyPath); err != nil {
		t.Fatal(err)
	}
	originalBytes, copyBytes := readEntrySyncBytes(t, original), readEntrySyncBytes(t, copyPath)
	u.setSelectedVaultPath(copyPath)
	peer.offline = true
	requests := peer.requests
	if err := u.removeSelectedRemoteBindingAction(); err == nil {
		t.Error("Stop Using Remote Sync(Bellagio copy) succeeded, want mismatched path error")
	}
	if !manager.IsRemote() || manager.LocalVaultPath() != original {
		t.Errorf("failed Stop changed the active remote or original local path: %q", manager.LocalVaultPath())
	}
	if !bytes.Equal(readEntrySyncBytes(t, original), originalBytes) || !bytes.Equal(readEntrySyncBytes(t, copyPath), copyBytes) {
		t.Error("failed Stop at mismatched path changed a local file")
	}
	if got := peer.requests - requests; got != 0 {
		t.Errorf("failed Stop reached WebDAV %d times, want zero", got)
	}
}

func TestUIStopRemoteSyncRejectsDifferentLiveTarget(t *testing.T) {
	t.Parallel()

	u, manager, peer, _ := openAdoptedBellagioVault(t)
	binding, _ := u.selectedVaultRemoteBinding()
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	model = model.Clone()
	profile, err := model.RemoteProfileByID(binding.RemoteProfileID)
	if err != nil {
		t.Fatal(err)
	}
	profile.Path = "vaults/mirage.kdbx"
	model.UpsertRemoteProfile(profile)
	manager.Replace(model)
	peer.offline = true
	requests := peer.requests
	if err := u.removeSelectedRemoteBindingAction(); err == nil {
		t.Error("Stop Using Remote Sync(Mirage selection, Bellagio session) succeeded, want mismatched target error")
	}
	if !manager.IsRemote() {
		t.Error("failed Stop detached the active Bellagio target")
	}
	if got := peer.requests - requests; got != 0 {
		t.Errorf("failed Stop reached WebDAV %d times, want zero", got)
	}
}

func TestUIStopRemoteSyncRequiresVerifiedCacheForDirectRemoteOpen(t *testing.T) {
	t.Parallel()

	u, manager, peer, key := openAdoptedBellagioVault(t)
	path := u.vaultPath.Text()
	cache := readEntrySyncBytes(t, path)
	peer.image = cache
	prepared, err := session.PrepareRemoteOpen(peer.client(), "vaults/bellagio.kdbx", key)
	if err != nil {
		t.Fatal(err)
	}
	// An association hint is useful for settings but isn't proof of a
	// local revision that can be replaced.
	prepared.LocalCachePath = path
	manager.ApplyPreparedRemoteOpen(prepared)
	peer.offline = true
	requests := peer.requests
	err = u.removeSelectedRemoteBindingAction()
	if err == nil || !strings.Contains(err.Error(), "no verified original local vault") {
		t.Errorf("Stop Using Remote Sync(Bellagio, direct open) = %v, want explicit local-cache blocker", err)
	}
	if !manager.IsRemote() || !bytes.Equal(readEntrySyncBytes(t, path), cache) {
		t.Error("blocked Stop detached the direct remote or changed the local vault")
	}
	// Keep the real WebDAV transport out of the test. Only presentation
	// sees these synthetic endpoint fields, after the failed detach.
	prepared.Client.BaseURL = "https://linus:BellagioUserInfo@example.invalid/dav?BellagioBaseQuery=yes#BellagioBaseFragment"
	prepared.Path = "vaults/bellagio.kdbx?BellagioPathQuery=yes#BellagioPathFragment"
	manager.ApplyPreparedRemoteOpen(prepared)
	u.lifecycleMode = "local"
	u.remoteBaseURL.SetText("https://mirage.example.invalid")
	u.remotePath.SetText("vaults/mirage.kdbx")
	u.openAdvancedSyncDialog()
	u.syncRemoteBaseURL.SetText("https://example.invalid/BellagioDialog")
	u.remotePrefsDialogOpen = true
	u.state.ErrorMessage = "BellagioPreviousFailure"
	if err := u.lockAction(); err != nil {
		t.Fatalf("lockAction() after blocked Stop Using Remote Sync(Bellagio) = %v, want success", err)
	}
	if got := u.currentVaultSummary(); got.Title != "bellagio.kdbx · example.invalid" || got.Detail != "https://example.invalid" {
		t.Error("currentVaultSummary() after blocked Stop and lock did not return the safe Bellagio WebDAV target")
	}
	checkLockedVaultChooser(t, u, "REMOTE VAULT", "bellagio.kdbx · example.invalid", "Open Different Connection", "remote",
		"linus", "BellagioUserInfo", "BellagioBaseQuery", "BellagioBaseFragment", "BellagioPathQuery", "BellagioPathFragment",
		"BellagioDialog", "BellagioPreviousFailure")
	if got := peer.requests - requests; got != 0 {
		t.Errorf("blocked Stop and lock workflow reached WebDAV %d times, want zero", got)
	}
}

func TestQuickLockHidesWebDAVDialogAndLateError(t *testing.T) {
	u, manager, _, _ := openAdoptedBellagioVault(t)
	u.mobileSession.bridge = &mobileSessionBridgeStub{}
	u.openAdvancedSyncDialog()
	u.syncSourceMode = syncSourceRemote
	u.syncRemoteBaseURL.SetText("https://example.invalid/BellagioDialog")
	u.state.ErrorMessage = "BellagioPreviousFailure"
	u.showStatusMessage("BellagioPreviousStatus")
	if err := u.quickLockAction(); err != nil {
		t.Fatal(err)
	}
	if !manager.QuickUnlockAvailable() || u.syncDialogOpen || u.bannerSurface().Message != "" || u.statusToastSurface().Message != "" {
		t.Error("Quick Lock(Bellagio) did not clear the WebDAV dialog and prior messages")
	}
	u.applyBackgroundResult(backgroundActionResult{
		label: "synchronize vault",
		err:   errors.New("BellagioLateFailure: https://example.invalid/BellagioDialog"),
	})
	if got := u.bannerSurface().Message; got != "Vault synchronization failed. Unlock the vault to retry." {
		t.Error("locked Bellagio banner after WebDAV fails did not show the generic retry message")
	}
}

func checkLockedVaultChooser(t *testing.T, u *ui, heading, target, action, mode string, hidden ...string) {
	t.Helper()
	u.invalidate = func() {}
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(420, 800))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
		semantic.DescriptionOp("Bellagio lock workflow").Add(gtx.Ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(gtx.Ops)
	}
	var pos f32.Point
	// Check the same chooser is reachable in all layouts, then exercise the
	// phone tap that corresponds to the reported Pixel workflow.
	for _, viewport := range []struct {
		mode string
		size image.Point
	}{
		{"desktop", image.Pt(1180, 760)},
		{"tablet", image.Pt(900, 1000)},
		{"phone", image.Pt(420, 800)},
	} {
		u.mode = viewport.mode
		gtx.Constraints.Max = viewport.size
		frame()
		var foundHeading, foundTarget, foundAction bool
		for _, node := range router.AppendSemantics(nil) {
			for _, secret := range hidden {
				if strings.Contains(node.Desc.Label, secret) || strings.Contains(node.Desc.Description, secret) {
					t.Errorf("locked Bellagio screen (%s) exposed synthetic endpoint credentials or metadata", viewport.mode)
				}
			}
			foundHeading = foundHeading || node.Desc.Label == heading
			foundTarget = foundTarget || node.Desc.Label == target
			if node.Desc.Class != semantic.Button {
				continue
			}
			for _, child := range node.Children {
				if child.Desc.Label != action {
					continue
				}
				center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
				pos = f32.Pt(float32(center.X), float32(center.Y))
				hit, ok := router.SemanticAt(pos)
				foundAction = ok && (hit == node.ID || hit == child.ID)
			}
		}
		if !foundHeading || !foundTarget {
			t.Errorf("locked Bellagio screen (%s): heading %q present=%t, target %q present=%t; want both present",
				viewport.mode, heading, foundHeading, target, foundTarget)
		}
		if !foundAction {
			t.Fatalf("locked Bellagio screen (%s) has no reachable %q button", viewport.mode, action)
		}
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
		pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
	)
	frame()
	if !u.shouldShowLifecycleSetup() || u.lifecycleMode != mode {
		t.Errorf("tap %q on locked Bellagio vault: chooser=%t, mode=%q; want true, %q",
			action, u.shouldShowLifecycleSetup(), u.lifecycleMode, mode)
	}
}

func openAdoptedBellagioVault(t *testing.T) (*ui, *session.Manager, *detachWebDAVPeer, vault.MasterKey) {
	t.Helper()
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	dir := t.TempDir()
	source := filepath.Join(dir, "crew.kdbx")
	writeKDBXMainTestFile(t, source, vault.Model{
		Groups:  [][]string{{"Root", "Crew"}, {"Root", "Roof"}},
		Entries: []vault.Entry{{ID: "rusty", Title: "Rusty", Path: []string{"Root", "Crew"}}},
	}, key)
	manager := &session.Manager{}
	u := newUIWithSession("phone", manager, statePaths{
		DefaultSaveAsPath: filepath.Join(dir, "managed", "vault.kdbx"),
		RecentVaultsPath:  filepath.Join(dir, "recent-vaults.json"),
		RecentRemotesPath: filepath.Join(dir, "recent-remotes.json"),
		UIPreferencesPath: filepath.Join(dir, "ui-prefs.json"),
	})
	if err := u.importSharedVaultBytesAction("bellagio.kdbx", readEntrySyncBytes(t, source)); err != nil {
		t.Fatal(err)
	}
	u.masterPassword.SetText(key.Password)
	if err := u.openVaultAction(); err != nil {
		t.Fatal(err)
	}
	const remotePath = "vaults/bellagio.kdbx"
	peer := &detachWebDAVPeer{image: readEntrySyncBytes(t, source)}
	client := peer.client()
	u.openRemoteSyncSetupDialog()
	u.syncSetupAutomatic.Value = false
	// Use the setup action's state transitions with a transport that never dials.
	if err := u.state.SynchronizeToRemote(client, remotePath); err != nil {
		t.Fatal(err)
	}
	u.remoteBaseURL.SetText(client.BaseURL)
	u.remotePath.SetText(remotePath)
	u.remoteUsername.SetText(client.Username)
	u.remotePassword.SetText(client.Password)
	if err := u.saveCurrentRemoteBindingAction(); err != nil {
		t.Fatal(err)
	}
	if err := u.state.Save(); err != nil {
		t.Fatal(err)
	}
	u.noteRecentRemote(client.BaseURL, remotePath)
	if err := u.state.AdoptRemoteTarget(client, remotePath); err != nil {
		t.Fatal(err)
	}
	u.syncDialogOpen = false
	return u, manager, peer, key
}

func reopenDetachedBellagio(t *testing.T, path string, key vault.MasterKey) vault.Model {
	t.Helper()
	var reopened session.Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatalf("Open(%s) = %v, want success", path, err)
	}
	model, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	return model
}

type detachWebDAVPeer struct {
	image    []byte
	requests int
	offline  bool
}

func (p *detachWebDAVPeer) client() webdav.Client {
	return webdav.Client{
		BaseURL: "https://dav.example.invalid", Username: "linus", Password: "Bellagio sign-in",
		HTTPClient: &http.Client{Transport: p},
	}
}

func (p *detachWebDAVPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	p.requests++
	if req.Body != nil {
		defer req.Body.Close()
	}
	if p.offline {
		return nil, errors.New("Bellagio peer is offline")
	}
	resp := &http.Response{Header: http.Header{"Etag": {`"bellagio"`}}, Body: http.NoBody}
	switch req.Method {
	case http.MethodGet:
		resp.StatusCode = http.StatusOK
		resp.Body = io.NopCloser(bytes.NewReader(p.image))
	case http.MethodPut:
		image, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		p.image = image
		resp.StatusCode = http.StatusNoContent
	default:
		return nil, errors.New("unexpected Bellagio request")
	}
	return resp, nil
}
