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
	"runtime"
	"slices"
	"strings"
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

func TestConfiguredRemoteBackgroundSyncReportsPublishedPUT(t *testing.T) {
	for _, mode := range []string{"retired action", "rebound vault", "matching locked vault"} {
		t.Run(mode, func(t *testing.T) {
			key := vault.MasterKey{Password: "bellagio-rehearsal"}
			var initial bytes.Buffer
			if err := vault.SaveKDBXWithKey(&initial, vault.Model{RootGroupName: "Bellagio"}, key); err != nil {
				t.Fatal(err)
			}
			const tag = `"bellagio-rehearsal"`
			var gets, puts int
			var published []byte
			client := webdav.Client{
				BaseURL: "https://bellagio.example.invalid",
				HTTPClient: &http.Client{Transport: entrySyncTransport(func(req *http.Request) (*http.Response, error) {
					switch req.Method {
					case http.MethodGet:
						gets++
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Etag": {tag}},
							Body:       io.NopCloser(bytes.NewReader(initial.Bytes())),
						}, nil
					case http.MethodPut:
						puts++
						defer req.Body.Close()
						if got := req.Header.Get("If-Match"); got != tag {
							return nil, fmt.Errorf("Bellagio PUT If-Match = %q, want %q", got, tag)
						}
						var err error
						published, err = io.ReadAll(req.Body)
						// A successful PUT need not return an ETag.
						return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, err
					default:
						return nil, fmt.Errorf("unexpected Bellagio request: %s", req.Method)
					}
				})},
			}
			manager := new(session.Manager)
			if err := manager.OpenRemote(client, bellagioObject, key); err != nil {
				t.Fatal(err)
			}
			u := newUIWithState("desktop", manager, statePaths{})
			u.state.Dirty = true
			u.startSynchronizeAction()
			result := waitForBackgroundResult(t, u)
			if result.err != nil {
				t.Fatalf("prepare configured Bellagio sync = %v, want success", result.err)
			}
			switch mode {
			case "retired action":
				u.activeBackgroundAction = 0
			case "rebound vault":
				path := filepath.Join(t.TempDir(), "mirage.kdbx")
				writeKDBXMainTestFile(t, path, vault.Model{RootGroupName: "Mirage"}, key)
				if err := manager.Open(path, key); err != nil {
					t.Fatal(err)
				}
			}
			if err := manager.QuickLock(); err != nil {
				t.Fatal(err)
			}
			before := bytes.Clone(manager.EncodedBytes())
			u.applyBackgroundResult(result)
			if gets != 2 || puts != 1 {
				t.Errorf("OpenRemote + configured sync + apply: GETs = %d, PUTs = %d; want 2 GETs and 1 PUT", gets, puts)
			}
			if !manager.IsLocked() {
				t.Error("applying configured sync unlocked the vault")
			}
			if mode == "matching locked vault" {
				if u.state.ErrorMessage != "" || u.state.Dirty || !bytes.Equal(manager.EncodedBytes(), published) {
					t.Errorf("matching locked sync: error = %q, dirty = %t, adopted PUT = %t; want clean adoption",
						u.state.ErrorMessage, u.state.Dirty, bytes.Equal(manager.EncodedBytes(), published))
				}
				return
			}
			if !strings.Contains(u.state.ErrorMessage, "remote vault was published") {
				t.Errorf("stale configured sync error = %q, want confirmed remote publication", u.state.ErrorMessage)
			}
			if !u.state.Dirty || !bytes.Equal(manager.EncodedBytes(), before) {
				t.Error("stale configured sync changed the live payload or cleared the dirty state")
			}
		})
	}
}

func TestConfiguredRemoteBackgroundSyncFailureKeepsValidatorRequirement(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	var image bytes.Buffer
	if err := vault.SaveKDBXWithKey(&image, vault.Model{RootGroupName: "Bellagio"}, key); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		method, ifMatch, tag string
		status               int
	}{
		{method: http.MethodGet, status: http.StatusOK},
		{method: http.MethodGet, status: http.StatusOK, tag: `"bellagio-lookouts"`},
		{method: http.MethodPut, status: http.StatusPreconditionFailed, ifMatch: `"bellagio-lookouts"`},
		{method: http.MethodGet, status: http.StatusOK},
	}
	next := 0
	client := webdav.Client{
		BaseURL: "https://bellagio.example.invalid",
		HTTPClient: &http.Client{Transport: entrySyncTransport(func(req *http.Request) (*http.Response, error) {
			if req.Body != nil {
				defer req.Body.Close()
			}
			if next == len(steps) {
				return nil, fmt.Errorf("unexpected extra %s %s", req.Method, req.URL.Path)
			}
			step := steps[next]
			next++
			if got := req.Header.Get("If-Match"); req.Method != step.method || req.URL.Path != bellagioObject || got != step.ifMatch {
				return nil, fmt.Errorf("request = %s %s If-Match %q, want %s %s If-Match %q",
					req.Method, req.URL.Path, got, step.method, bellagioObject, step.ifMatch)
			}
			response := &http.Response{StatusCode: step.status, Header: make(http.Header), Body: http.NoBody}
			if step.tag != "" {
				response.Header.Set("ETag", step.tag)
			}
			if step.method == http.MethodGet {
				response.Body = io.NopCloser(bytes.NewReader(image.Bytes()))
			}
			return response, nil
		})},
	}
	manager := &session.Manager{}
	if err := manager.OpenRemote(client, bellagioObject, key); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	u := newUIWithState("desktop", manager, statePaths{
		DefaultSaveAsPath: filepath.Join(dir, "bellagio.kdbx"),
		RecentVaultsPath:  filepath.Join(dir, "bellagio-vaults.json"),
		RecentRemotesPath: filepath.Join(dir, "bellagio-remotes.json"),
		UIPreferencesPath: filepath.Join(dir, "bellagio-ui.json"),
		SettingsPath:      filepath.Join(dir, "bellagio-settings.json"),
	})
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	staged := model.Clone()
	if err := staged.CreateGroup([]string{"keepass"}, "Rehearsal"); err != nil {
		t.Fatal(err)
	}
	manager.Replace(staged)
	u.state.Dirty = true
	before := manager.EncodedBytes()

	u.startSynchronizeAction()
	result := waitForBackgroundResult(t, u)
	u.applyBackgroundResult(result)
	if !errors.Is(result.err, webdav.ErrConflict) || u.state.ErrorMessage == "" {
		t.Fatalf("Sync(Bellagio, rejected PUT) = (%v, visible error %t), want visible WebDAV conflict", result.err, u.state.ErrorMessage != "")
	}
	if result.discardErr != nil {
		t.Errorf("Sync(Bellagio, rejected PUT) discard report = %v, want no confirmed publication", result.discardErr)
	}
	if !u.state.Dirty || !bytes.Equal(manager.EncodedBytes(), before) {
		t.Error("Sync(Bellagio, rejected PUT) advanced the live payload or cleared the dirty state")
	}
	if model, err := manager.Current(); err != nil || !slices.Contains(model.ChildGroups([]string{"keepass"}), "Rehearsal") {
		t.Errorf("Current() after failed sync = (has Rehearsal: %t, %v), want staged group and no error",
			slices.Contains(model.ChildGroups([]string{"keepass"}), "Rehearsal"), err)
	}
	if err := u.state.Save(); !errors.Is(err, webdav.ErrConflict) {
		t.Errorf("Save(Bellagio, GET without validator after failed sync) = %v, want WebDAV conflict before PUT", err)
	}
	if !u.state.Dirty || next != len(steps) {
		t.Errorf("Save(Bellagio, after failed sync) = (%d requests, dirty %t), want (%d requests, dirty true)", next, u.state.Dirty, len(steps))
	}
}

type entrySyncTransport func(*http.Request) (*http.Response, error)

func (f entrySyncTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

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

func TestSavedRemoteEntryETagAdvancePreservesBothBranches(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	writer := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	peer := fixture.openInstance(t, "Rusty", appstate.SyncModeManual)
	editEntrySyncNotes(t, writer, bellagioRoute, "Use the service elevator")
	editEntrySyncNotes(t, peer, bellagioRoute, "Use the loading dock")
	editEntrySyncNotes(t, peer, bellagioShift, "Midnight relief")
	writerPath := writer.vaultPath.Text()
	before := readEntrySyncBytes(t, writerPath)
	writer = fixture.reopenInstance(t, "Danny")
	peerBytes := readEntrySyncBytes(t, peer.vaultPath.Text())
	fixture.mu.Lock()
	fixture.peerAtNextPut = peerBytes
	fixture.mu.Unlock()

	if err := runEntrySync(t, writer); !errors.Is(err, webdav.ErrConflict) {
		t.Fatalf("Sync(Danny, peer advanced ETag) = %v, want WebDAV conflict", err)
	}
	if !bytes.Equal(before, readEntrySyncBytes(t, writerPath)) {
		t.Error("Sync(Danny, rejected stale PUT) changed local KDBX, want original saved bytes")
	}
	checkEntrySyncNotes(t, bellagioObject+" after rejected stale PUT", fixture.readRemote(t), bellagioRoute, "Use the loading dock")

	writer = fixture.reopenInstance(t, "Danny")
	if err := runEntrySync(t, writer); err != nil {
		t.Fatalf("Sync(Danny, retry against newer ETag) = %v, want success", err)
	}
	for _, model := range []vault.Model{fixture.readLocal(t, writerPath), fixture.readRemote(t)} {
		checkEntrySyncNotes(t, "merged vault", model, bellagioRoute, "Use the service elevator")
		checkEntrySyncNotes(t, "merged vault", model, bellagioShift, "Midnight relief")
		entry, err := model.EntryByID(bellagioRoute)
		if err != nil {
			t.Fatal(err)
		}
		var notes []string
		for _, version := range entry.History {
			if len(version.History) != 0 {
				t.Error("merged route history is nested, want flat")
			}
			notes = append(notes, version.Notes)
		}
		if want := []string{"Use the loading dock", "Use the casino floor"}; !slices.Equal(notes, want) {
			t.Errorf("merged route history notes = %q, want %q", notes, want)
		}
	}
	peer = fixture.reopenInstance(t, "Rusty")
	if err := runEntrySync(t, peer); err != nil {
		t.Fatalf("Sync(Rusty, after Danny's retry) = %v, want success", err)
	}
	checkEntrySyncNotes(t, "Rusty's reopened cache", fixture.readLocal(t, peer.vaultPath.Text()), bellagioRoute, "Use the service elevator")
	checkEntrySyncNotes(t, bellagioObject+" after Rusty's sync", fixture.readRemote(t), bellagioRoute, "Use the service elevator")
}

func TestSavedRemoteEntryCarriedProfileSurvivesSecondSync(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	writer := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	localModel, err := writer.state.Session.Current()
	if err != nil {
		t.Fatalf("Current(Danny) = %v, want success", err)
	}
	// The second profile is not the active binding and has no credential
	// entry. Reapplying the selected binding cannot restore this profile.
	profile := vault.RemoteProfile{
		ID: "ocean-backup", Name: "Ocean rehearsal", Backend: vault.RemoteBackendWebDAV,
		BaseURL: "https://example.invalid", Path: "ocean-rehearsal.kdbx",
	}
	localModel.UpsertRemoteProfile(profile)
	writer.state.Session.(*session.Manager).Replace(localModel)
	if err := writer.state.Save(); err != nil {
		t.Fatalf("Save(Danny, carried profile) = %v, want success", err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		writer = fixture.reopenInstance(t, "Danny")
		if got, err := fixture.readLocal(t, writer.vaultPath.Text()).RemoteProfileByID(profile.ID); err != nil || got != profile {
			t.Fatalf("RemoteProfileByID(%q) before sync %d = (%+v, %v), want carried profile", profile.ID, attempt, got, err)
		}
		if err := runEntrySync(t, writer); err != nil {
			t.Fatalf("Sync(Danny, attempt %d) = %v, want success", attempt, err)
		}
		for _, model := range []vault.Model{fixture.readLocal(t, writer.vaultPath.Text()), fixture.readRemote(t)} {
			got, err := model.RemoteProfileByID(profile.ID)
			if err != nil || got != profile {
				t.Errorf("RemoteProfileByID(%q) after sync %d = (%+v, %v), want carried profile", profile.ID, attempt, got, err)
			}
		}
	}
}

func TestSavedRemoteEntryWithoutETagDoesNotWriteEitherCopy(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	writer := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	editEntrySyncNotes(t, writer, bellagioRoute, "Use the service elevator")
	path := writer.vaultPath.Text()
	before := readEntrySyncBytes(t, path)
	fixture.mu.Lock()
	fixture.omitETag = true
	fixture.mu.Unlock()
	if err := runEntrySync(t, writer); err == nil {
		t.Error("Sync(Danny, missing ETag) error = nil, want refusal to overwrite")
	}
	if !bytes.Equal(before, readEntrySyncBytes(t, path)) {
		t.Error("Sync(Danny, missing ETag) changed local KDBX, want original bytes")
	}
	checkEntrySyncNotes(t, bellagioObject+" without ETag", fixture.readRemote(t), bellagioRoute, "Use the casino floor")
}

func TestSavedRemoteEntryDivergentProfileDoesNotWriteEitherCopy(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	writer := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	path := writer.vaultPath.Text()
	model, err := writer.state.Session.Current()
	if err != nil {
		t.Fatalf("Current(Danny) = %v, want success", err)
	}
	profile, err := model.RemoteProfileByID("bellagio-webdav")
	if err != nil {
		t.Fatalf("RemoteProfileByID(bellagio-webdav) = %v, want success", err)
	}
	profile.Name = "Bellagio rehearsal"
	model.UpsertRemoteProfile(profile)
	writer.state.Session.(*session.Manager).Replace(model)
	if err := writer.state.Save(); err != nil {
		t.Fatalf("Save(Danny, local profile edit) = %v, want success", err)
	}
	before := readEntrySyncBytes(t, path)
	writer = fixture.reopenInstance(t, "Danny")
	if err := runEntrySync(t, writer); !errors.Is(err, session.ErrRemoteProfileConflict) || writer.state.ErrorMessage == "" {
		t.Errorf("Sync(Danny, profile divergence) returned %v, want a visible conflict", err)
	}
	if !bytes.Equal(before, readEntrySyncBytes(t, path)) {
		t.Error("Sync(Danny, profile divergence) changed local KDBX, want original bytes")
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.version != 1 || !bytes.Equal(fixture.baseline, fixture.remote) {
		t.Error("Sync(Danny, profile divergence) changed the WebDAV object, want original revision and bytes")
	}
}

func TestSavedRemoteEntryKeepsLocalVaultSymlink(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	writer := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	peer := fixture.openInstance(t, "Rusty", appstate.SyncModeManual)
	editEntrySyncNotes(t, peer, bellagioRoute, "Use the loading dock")
	if err := runEntrySync(t, peer); err != nil {
		t.Fatalf("Sync(Rusty, route edit) = %v, want success", err)
	}
	link := writer.vaultPath.Text()
	target := filepath.Join(filepath.Dir(link), "ocean-safe.kdbx")
	if err := os.Rename(link, target); err != nil {
		t.Fatalf("Rename(Danny's vault to symlink target) = %v, want success", err)
	}
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("vault symlink unavailable: %v", err)
		}
		t.Fatalf("Symlink(Danny's vault) = %v, want success", err)
	}
	if err := runEntrySync(t, writer); err != nil {
		t.Fatalf("Sync(Danny, symlinked vault) = %v, want success", err)
	}
	if got, err := os.Readlink(link); err != nil || got != filepath.Base(target) {
		t.Errorf("Readlink(Danny's vault) = (%q, %v), want original target", got, err)
	}
	checkEntrySyncNotes(t, "Danny's symlink target", fixture.readLocal(t, target), bellagioRoute, "Use the loading dock")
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
	peerAtNextPut []byte
	omitETag      bool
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
			if !f.omitETag {
				w.Header().Set("ETag", etag)
			}
			if _, err := w.Write(f.remote); err != nil {
				t.Errorf("GET %s response write = %v, want success", r.URL.Path, err)
			}
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != etag {
				t.Errorf("PUT %s If-Match = %q, want %q", r.URL.Path, got, etag)
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if f.peerAtNextPut != nil {
				f.remote, f.peerAtNextPut = f.peerAtNextPut, nil
				f.version++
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
	return f.decode(t, path, readEntrySyncBytes(t, path))
}

func readEntrySyncBytes(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s) = %v, want success", path, err)
	}
	return content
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
