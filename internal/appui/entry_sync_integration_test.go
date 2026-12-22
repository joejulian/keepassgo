package appui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

const (
	bellagioObject = "/dav/vaults/bellagio.kdbx"
	bellagioRoute  = "bellagio-escape-route"
	bellagioShift  = "bellagio-guard-shift"
)

func TestSavedRemoteEntryEditSurvivesRejectedSyncAndRestart(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	writer := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	reader := fixture.openInstance(t, "Rusty", appstate.SyncModeManual)
	editEntrySyncNotes(t, writer, bellagioRoute, "Use the service elevator")
	writerPath := writer.vaultPath.Text()
	checkEntrySyncNotes(t, "Danny's saved local vault", fixture.readLocal(t, writerPath), bellagioRoute, "Use the service elevator")
	checkEntrySyncNotes(t, bellagioObject+" before sync", fixture.readRemote(t), bellagioRoute, "Use the casino floor")

	writer = fixture.reopenInstance(t, "Danny")
	fixture.mu.Lock()
	fixture.rejectNextPut = true
	fixture.mu.Unlock()
	if err := runEntrySync(t, writer); !errors.Is(err, webdav.ErrConflict) || writer.state.ErrorMessage == "" {
		t.Fatalf("Sync(Danny, rejected PUT) = (%v, visible error %t), want WebDAV conflict with visible error", err, writer.state.ErrorMessage != "")
	}
	checkEntrySyncNotes(t, bellagioObject+" after rejected PUT", fixture.readRemote(t), bellagioRoute, "Use the casino floor")
	checkEntrySyncNotes(t, "Danny's local vault after rejected PUT", fixture.readLocal(t, writerPath), bellagioRoute, "Use the service elevator")

	writer = fixture.reopenInstance(t, "Danny")
	if err := runEntrySync(t, writer); err != nil {
		t.Fatalf("Sync(Danny, retry after restart) = %v, want success", err)
	}
	checkEntrySyncNotes(t, bellagioObject+" after retry", fixture.readRemote(t), bellagioRoute, "Use the service elevator")
	checkEntrySyncNotes(t, "Rusty's separate vault before sync", fixture.readLocal(t, reader.vaultPath.Text()), bellagioRoute, "Use the casino floor")
	if err := runEntrySync(t, reader); err != nil {
		t.Fatalf("Sync(Rusty, independent instance) = %v, want success", err)
	}
	checkEntrySyncNotes(t, "Rusty's separate vault after sync", fixture.readLocal(t, reader.vaultPath.Text()), bellagioRoute, "Use the service elevator")
}

func TestSavedRemoteEntryAutomaticSaveKeepsOtherInstanceEdit(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	danny := fixture.openInstance(t, "Danny", appstate.SyncModeAutomaticOnOpenSave)
	rusty := fixture.openInstance(t, "Rusty", appstate.SyncModeAutomaticOnOpenSave)
	editEntrySyncNotes(t, rusty, bellagioShift, "Midnight relief")
	if err := rusty.saveAction(); err != nil {
		t.Fatalf("Save Vault(Rusty) = %v, want success", err)
	}
	checkEntrySyncNotes(t, bellagioObject+" after Rusty's save", fixture.readRemote(t), bellagioShift, "Midnight relief")
	checkEntrySyncNotes(t, "Danny's stale local vault", fixture.readLocal(t, danny.vaultPath.Text()), bellagioShift, "Evening relief")

	editEntrySyncNotes(t, danny, bellagioRoute, "Use the service elevator")
	if err := danny.saveAction(); err != nil {
		t.Fatalf("Save Vault(Danny) = %v, want success", err)
	}
	remote := fixture.readRemote(t)
	checkEntrySyncNotes(t, bellagioObject+" after Danny's save", remote, bellagioRoute, "Use the service elevator")
	checkEntrySyncNotes(t, bellagioObject+" after Danny's save", remote, bellagioShift, "Midnight relief")
	if err := runEntrySync(t, rusty); err != nil {
		t.Fatalf("Sync(Rusty, independent instance) = %v, want success", err)
	}
	local := fixture.readLocal(t, rusty.vaultPath.Text())
	checkEntrySyncNotes(t, "Rusty's separate vault after sync", local, bellagioRoute, "Use the service elevator")
	checkEntrySyncNotes(t, "Rusty's separate vault after sync", local, bellagioShift, "Midnight relief")
}

type entrySyncFixture struct {
	dir      string
	key      vault.MasterKey
	server   *httptest.Server
	baseline []byte

	mu            sync.Mutex
	remote        []byte
	version       int
	rejectNextPut bool
}

func newEntrySyncFixture(t *testing.T) *entrySyncFixture {
	t.Helper()
	f := &entrySyncFixture{dir: t.TempDir(), key: vault.MasterKey{Password: "Ocean's Eleven rehearsal"}, version: 1}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != bellagioObject {
			t.Errorf("WebDAV %s target = %q, want %q", r.Method, r.URL.Path, bellagioObject)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		username, password, authenticated := r.BasicAuth()
		if !authenticated || username != "linus" || password != "the-pinch" {
			t.Errorf("WebDAV %s %s used incorrect synthetic binding credentials", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		etag := fmt.Sprintf(`"bellagio-%d"`, f.version)
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			if _, err := w.Write(f.remote); err != nil {
				t.Errorf("GET %s response write = %v, want success", r.URL.Path, err)
			}
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != etag {
				t.Errorf("PUT %s If-Match = %q, want %q", r.URL.Path, got, etag)
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if f.rejectNextPut {
				f.rejectNextPut = false
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("PUT %s request read = %v, want success", r.URL.Path, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.remote = payload
			f.version++
			w.Header().Set("ETag", fmt.Sprintf(`"bellagio-%d"`, f.version))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("WebDAV %s method = %q, want GET or PUT", r.URL.Path, r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(f.server.Close)
	model := vault.Model{Entries: []vault.Entry{
		{ID: bellagioRoute, Title: "Bellagio escape route", Notes: "Use the casino floor", Path: []string{"Root", "Plans"}},
		{ID: bellagioShift, Title: "Bellagio guard shift", Notes: "Evening relief", Path: []string{"Root", "Plans"}},
		{ID: "linus-sign-in", Title: "Linus WebDAV sign-in", Username: "linus", Password: "the-pinch", Path: []string{"Root", "Crew"}},
	}, RemoteProfiles: []vault.RemoteProfile{{
		ID: "bellagio-webdav", Name: "Bellagio vault", Backend: vault.RemoteBackendWebDAV,
		BaseURL: f.server.URL + "/dav", Path: "vaults/bellagio.kdbx",
	}}}
	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithKey(&encoded, model, f.key); err != nil {
		t.Fatalf("SaveKDBXWithKey(Bellagio fixture) = %v, want success", err)
	}
	f.baseline = encoded.Bytes()
	f.mu.Lock()
	f.remote = f.baseline
	f.mu.Unlock()
	return f
}

func (f *entrySyncFixture) openInstance(t *testing.T, name string, mode appstate.SyncMode) *ui {
	t.Helper()
	dir := filepath.Join(f.dir, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir(%s's state) = %v, want success", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bellagio.kdbx"), f.baseline, 0o600); err != nil {
		t.Fatalf("WriteFile(%s's vault) = %v, want success", name, err)
	}
	u := f.newUI(name)
	u.recentRemotes = []recentRemoteRecord{{
		BaseURL: f.server.URL + "/dav", Path: "vaults/bellagio.kdbx", LocalVaultPath: filepath.Join(dir, "bellagio.kdbx"),
		RemoteProfileID: "bellagio-webdav", CredentialEntryID: "linus-sign-in", SyncMode: string(mode),
	}}
	u.saveRecentRemotes()
	return f.reopenInstance(t, name)
}

func (f *entrySyncFixture) reopenInstance(t *testing.T, name string) *ui {
	t.Helper()
	u := f.newUI(name)
	if got := len(u.recentRemotes); got != 1 {
		t.Fatalf("Loaded recent remote bindings(%s) = %d, want the one saved binding", name, got)
	}
	u.vaultPath.SetText(filepath.Join(f.dir, name, "bellagio.kdbx"))
	u.masterPassword.SetText(f.key.Password)
	if err := u.openVaultAction(); err != nil {
		t.Fatalf("Open Vault(%s) = %v, want success", name, err)
	}
	return u
}

func (f *entrySyncFixture) newUI(name string) *ui {
	dir := filepath.Join(f.dir, name)
	return newUIWithState("desktop", &session.Manager{}, statePaths{
		DefaultSaveAsPath: filepath.Join(dir, "bellagio.kdbx"),
		RecentVaultsPath:  filepath.Join(dir, "recent-vaults.json"),
		RecentRemotesPath: filepath.Join(dir, "recent-remotes.json"),
		UIPreferencesPath: filepath.Join(dir, "ui-prefs.json"),
		SettingsPath:      filepath.Join(dir, "settings.json"),
	})
}

func editEntrySyncNotes(t *testing.T, u *ui, id, notes string) {
	t.Helper()
	u.state.SelectedEntryID = id
	u.editingEntry = true
	u.loadSelectedEntryIntoEditor()
	u.entryNotes.SetText(notes)
	if err := u.saveEntryAction(); err != nil {
		t.Fatalf("Save Entry(%s) = %v, want success", id, err)
	}
}

func runEntrySync(t *testing.T, u *ui) error {
	t.Helper()
	u.startSynchronizeAction()
	result := waitForBackgroundResult(t, u)
	u.applyBackgroundResult(result)
	if result.err == nil && u.state.ErrorMessage != "" {
		t.Fatalf("Sync(Bellagio) apply error = %s, want success", u.state.ErrorMessage)
	}
	return result.err
}

func (f *entrySyncFixture) readRemote(t *testing.T) vault.Model {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.decode(t, bellagioObject, f.remote)
}

func (f *entrySyncFixture) readLocal(t *testing.T, path string) vault.Model {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s) = %v, want success", path, err)
	}
	return f.decode(t, path, content)
}

func (f *entrySyncFixture) decode(t *testing.T, source string, content []byte) vault.Model {
	t.Helper()
	model, err := vault.LoadKDBXWithKey(bytes.NewReader(content), f.key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(%s) = %v, want success", source, err)
	}
	return model
}

func checkEntrySyncNotes(t *testing.T, source string, model vault.Model, id, want string) {
	t.Helper()
	entry, err := model.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(%s, %s) = %v, want existing entry", source, id, err)
	}
	if entry.Notes != want {
		t.Errorf("EntryByID(%s, %s).Notes = %q, want %q", source, id, entry.Notes, want)
	}
}
