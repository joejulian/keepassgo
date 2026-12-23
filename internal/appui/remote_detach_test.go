package appui

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultview"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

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
	if got := peer.requests - requests; got != 0 {
		t.Errorf("Stop and subsequent saves reached WebDAV %d times, want zero", got)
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
	if got := peer.requests - requests; got != 0 {
		t.Errorf("blocked Stop reached WebDAV %d times, want zero", got)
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
