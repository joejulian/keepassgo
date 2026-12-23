package appui

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"

	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

const (
	setupTestBaseURL = "https://dav.example.invalid/Bellagio"
	setupTestPath    = "/vaults/Bellagio crew.kdbx"
	setupTestSecret  = "  The Bellagio job  "
)

type setupMemoryPeer struct {
	methods     []string
	image       []byte
	requests    []*http.Request
	err         error
	routes      map[string]*setupMemoryPeer
	etag        string
	revision    int
	afterPut    func()
	getETagOnly bool
	omitGetETag bool
	putLost     bool
	putStatus   int
	beforePut   func()
}

func (p *setupMemoryPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	p.methods = append(p.methods, req.Method)
	p.requests = append(p.requests, req)
	if p.routes != nil {
		if target := p.routes[req.URL.Path]; target != nil {
			return target.RoundTrip(req)
		}
		return nil, errors.New("unexpected test destination")
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.etag == "" {
		p.etag = `"Bellagio"`
	}
	response := &http.Response{Header: make(http.Header), Body: http.NoBody}
	switch req.Method {
	case http.MethodGet:
		response.StatusCode = http.StatusNotFound
		if len(p.image) != 0 {
			response.StatusCode = http.StatusOK
			if !p.omitGetETag {
				response.Header.Set("ETag", p.etag)
			}
			response.Body = io.NopCloser(bytes.NewReader(p.image))
		}
	case http.MethodPut:
		defer req.Body.Close()
		if p.beforePut != nil {
			p.beforePut()
		}
		if req.Header.Get("If-None-Match") == "*" && len(p.image) != 0 {
			response.StatusCode = http.StatusPreconditionFailed
			return response, nil
		}
		if match := req.Header.Get("If-Match"); match != "" && (len(p.image) == 0 || match != p.etag) {
			response.StatusCode = http.StatusPreconditionFailed
			return response, nil
		}
		payload, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		p.image = payload
		p.revision++
		p.etag = fmt.Sprintf(`"Bellagio-%d"`, p.revision)
		response.StatusCode = http.StatusNoContent
		if !p.getETagOnly {
			response.Header.Set("ETag", p.etag)
		}
		if p.afterPut != nil {
			p.afterPut()
		}
		if p.putLost {
			return nil, io.ErrUnexpectedEOF
		}
		if p.putStatus != 0 {
			response.StatusCode = p.putStatus
		}
	default:
		response.StatusCode = http.StatusMethodNotAllowed
	}
	return response, nil
}

func newSetupMemoryPeer(t *testing.T) *setupMemoryPeer {
	t.Helper()
	// Keep these tests serial: intercept the default client's requests in-process.
	peer := new(setupMemoryPeer)
	original := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: peer}
	t.Cleanup(func() { http.DefaultClient = original })
	return peer
}

func newRemoteSetupTestUI(t *testing.T, mode string) (*ui, *session.Manager, vault.MasterKey, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "Bellagio.kdbx")
	key := vault.MasterKey{Password: "Ocean's master plan"}
	writeKDBXMainTestFile(t, path, vault.Model{
		Entries:       []vault.Entry{{ID: "danny", Title: "Bellagio Job", Path: []string{"Root", "Crew"}}},
		TemplatesPath: []string{"Root", "Decoys"},
		Templates:     []vault.Entry{{ID: "decoy", Title: "Bellagio Decoy", Path: []string{"Root", "Decoys"}}},
	}, key)
	manager := new(session.Manager)
	if err := manager.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio vault) = %v, want success", err)
	}
	u := newUIWithSession(mode, manager, statePaths{RecentRemotesPath: filepath.Join(dir, "recent-remotes.json")})
	u.invalidate = func() {}
	u.vaultPath.SetText(path)
	u.openRemoteSyncSetupDialog()
	u.syncRemoteBaseURL.SetText(setupTestBaseURL)
	u.syncRemotePath.SetText(setupTestPath)
	u.syncRemoteUsername.SetText("linus")
	u.syncRemotePassword.SetText(setupTestSecret)
	return u, manager, key, path
}

func TestRemoteSetupMalformedInputHasNoSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*ui)
		want string
	}{
		{"empty password", func(u *ui) { u.syncRemotePassword.SetText("") }, "credential password is required"},
		{"missing local vault path", func(u *ui) { u.vaultPath.SetText("") }, "open the local vault selected"},
		{"different local vault", func(u *ui) { u.vaultPath.SetText(filepath.Join(filepath.Dir(u.vaultPath.Text()), "Mirage.kdbx")) }, "open the local vault selected"},
		{"reserved group", func(u *ui) { u.currentPath = []string{"Root", "Decoys"} }, "group path belongs to another vault section"},
		{"missing base URL", func(u *ui) { u.syncRemoteBaseURL.SetText(" ") }, "remote base URL is required"},
		{"missing remote path", func(u *ui) { u.syncRemotePath.SetText(" ") }, "remote path is required"},
		{"unsupported URL scheme", func(u *ui) { u.syncRemoteBaseURL.SetText("ftp://dav.example.invalid/Bellagio") }, "HTTP or HTTPS WebDAV base URL"},
		{"URL with embedded credential", func(u *ui) { u.syncRemoteBaseURL.SetText("https://linus:MirageDecoy@dav.example.invalid") }, "without credentials"},
		{"invalid URL escape", func(u *ui) { u.syncRemoteBaseURL.SetText(setupTestBaseURL + "/%MirageDecoy") }, "HTTP or HTTPS WebDAV base URL"},
		{"URL with query", func(u *ui) { u.syncRemoteBaseURL.SetText(setupTestBaseURL + "?ticket=MirageDecoy") }, "without credentials"},
		{"path with fragment", func(u *ui) { u.syncRemotePath.SetText(setupTestPath + "#MirageDecoy") }, "file path without a query or fragment"},
		{"invalid path escape", func(u *ui) { u.syncRemotePath.SetText("/vaults/%MirageDecoy.kdbx") }, "valid WebDAV file path"},
		{"absolute path URL", func(u *ui) { u.syncRemotePath.SetText(setupTestBaseURL + setupTestPath) }, "relative to the WebDAV base URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := newSetupMemoryPeer(t)
			u, manager, _, path := newRemoteSetupTestUI(t, "phone")
			before := readRemoteSetupTestFile(t, path)
			model, err := manager.Current()
			if err != nil {
				t.Fatalf("Current(Bellagio vault) = %v, want success", err)
			}
			model = model.Clone()
			tc.edit(u)
			form := u.syncDialogRemoteBindingInput()
			rawFields := func() [4]string {
				return [4]string{u.syncRemoteBaseURL.Text(), u.syncRemotePath.Text(), u.syncRemoteUsername.Text(), u.syncRemotePassword.Text()}
			}
			fields := rawFields()
			profileID, credentialID := u.selectedVaultRemoteProfileID, u.selectedVaultRemoteCredentialEntryID

			u.runAdvancedSync.Click()
			u.handleDialogControlClicks(layout.Context{})

			if !u.syncDialogOpen || !strings.Contains(u.syncDialogError, tc.want) || u.state.ErrorMessage != "" {
				t.Errorf("submit(%s) did not show the expected in-dialog guidance %q", tc.name, tc.want)
			}
			if strings.Contains(u.syncDialogError, "MirageDecoy") || strings.Contains(u.syncDialogError, setupTestSecret) {
				t.Errorf("submit(%s) echoed sensitive input", tc.name)
			}
			if rawFields() != fields || !reflect.DeepEqual(u.syncDialogRemoteBindingInput(), form) {
				t.Errorf("submit(%s) changed form input, want it preserved for retry", tc.name)
			}
			if len(peer.methods) != 0 || len(peer.image) != 0 {
				t.Errorf("submit(%s) sent %v, want no WebDAV requests", tc.name, peer.methods)
			}
			current, err := manager.Current()
			if err != nil || !reflect.DeepEqual(current, model) ||
				!bytes.Equal(readRemoteSetupTestFile(t, path), before) || manager.IsRemote() || u.state.Dirty {
				t.Errorf("submit(%s) changed the live model, local file, or session state", tc.name)
			}
			if _, err := os.Stat(u.recentRemotesPath); !errors.Is(err, os.ErrNotExist) || len(u.recentRemotes) != 0 ||
				u.selectedVaultRemoteProfileID != profileID || u.selectedVaultRemoteCredentialEntryID != credentialID {
				t.Errorf("submit(%s) changed recent remotes or selected binding", tc.name)
			}
		})
	}
}

func TestRemoteSetupPhoneFeedbackStaysWithSubmitAndClearsOnRetryOrClose(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, _, _, _ := newRemoteSetupTestUI(t, "phone")
	u.syncRemotePassword.SetText("")
	const feedback = "credential password is required"
	var ops op.Ops
	var router input.Router
	size := image.Pt(360, 290) // A short phone viewport with the keyboard open.
	frame := func() []input.SemanticNode {
		ops.Reset()
		viewport := clip.Rect{Max: size}.Push(&ops)
		semantic.DescriptionOp("Bellagio remote setup").Add(&ops)
		u.layout(layout.Context{
			Ops: &ops, Source: router.Source(), Constraints: layout.Exact(size),
			Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		})
		viewport.Pop()
		router.Frame(&ops)
		return router.AppendSemantics(nil)
	}
	button := func(nodes []input.SemanticNode, label string) image.Rectangle {
		t.Helper()
		for _, node := range nodes {
			if node.Desc.Class != semantic.Button {
				continue
			}
			for _, child := range node.Children {
				if child.Desc.Label == label {
					center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
					if hit, ok := router.SemanticAt(f32.Pt(float32(center.X), float32(center.Y))); ok && (hit == node.ID || hit == child.ID) {
						return node.Desc.Bounds
					}
				}
			}
		}
		t.Fatalf("layout(Bellagio phone setup): %q is not hittable", label)
		return image.Rectangle{}
	}
	confirm := "Set Up Remote Sync"
	first := button(frame(), confirm)
	tapPhoneViewport(&router, f32.Pt(float32(first.Min.X+10), float32(first.Min.Y+10)))
	nodes := frame()
	after := button(nodes, confirm)
	var message image.Rectangle
	for _, node := range nodes {
		if node.Desc.Label == feedback {
			message = node.Desc.Bounds
		}
	}
	// Gio reports the label's available area, not the glyph bounds. The label
	// starts at the top of that area and the button starts after it is laid out.
	if message.Empty() || !message.Min.In(image.Rectangle{Max: size}) || message.Min.Y >= after.Min.Y || first.Max.Y != after.Max.Y {
		t.Errorf("layout(Bellagio phone setup) feedback bounds = %v, want visible immediately above %v", message, after)
	}
	if len(peer.methods) != 0 || u.state.ErrorMessage != "" {
		t.Error("submit(Bellagio phone setup, empty password) reached WebDAV or the global error banner")
	}

	if !u.handlePhoneBack() || u.syncDialogOpen || u.syncDialogError != "" {
		t.Error("Back(Bellagio phone setup) did not close the dialog and clear feedback")
	}
	u.openRemoteSyncSetupDialog()
	u.runAdvancedSync.Click()
	frame()
	cancel := button(frame(), "Cancel")
	tapPhoneViewport(&router, f32.Pt(float32(cancel.Min.X+10), float32(cancel.Min.Y+10)))
	frame()
	if u.syncDialogOpen || u.syncDialogError != "" {
		t.Error("Cancel(Bellagio phone setup) did not close the dialog and clear feedback")
	}

	u.openRemoteSyncSetupDialog()
	u.runAdvancedSync.Click()
	frame()
	u.syncRemotePassword.SetText(setupTestSecret)
	u.runAdvancedSync.Click()
	frame()
	if u.syncDialogOpen || u.syncDialogError != "" || !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut}) {
		t.Errorf("retry(Bellagio phone setup) sent %v, want GET/PUT and no stale dialog", peer.methods)
	}
}

func TestRemoteSetupValidBindingPersistsAndExistingSyncRewrites(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, manager, key, path := newRemoteSetupTestUI(t, "desktop")
	peerPath := filepath.Join(t.TempDir(), "Mirage.kdbx")
	writeKDBXMainTestFile(t, peerPath, vault.Model{
		Entries: []vault.Entry{{ID: "rusty", Title: "Mirage Recon", Path: []string{"Root", "Crew"}}},
	}, key)
	peer.image = readRemoteSetupTestFile(t, peerPath)
	u.syncRemoteUsername.SetText(" ") // The existing setup policy permits a blank username.
	u.syncSetupAutomatic.Value = false

	if err := u.advancedSyncAction(); err != nil {
		t.Fatalf("advancedSyncAction(Bellagio setup) = %v, want success", err)
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut}) || !manager.IsRemote() || manager.LocalVaultPath() != path {
		t.Fatalf("advancedSyncAction(Bellagio setup) sent %v, want GET/PUT and adopted target", peer.methods)
	}
	for _, req := range peer.requests {
		username, password, ok := req.BasicAuth()
		if !ok || username != "" || password != setupTestSecret || req.URL.Path != "/Bellagio"+setupTestPath {
			t.Errorf("setup %s did not use the exact submitted credentials and composed file path", req.Method)
		}
	}
	if got := peer.requests[1].Header.Get("If-Match"); got != `"Bellagio"` {
		t.Errorf("setup PUT If-Match = %q, want peer revision", got)
	}
	if got := peer.requests[1].Header.Get("If-None-Match"); got != "" {
		t.Errorf("setup PUT for existing Bellagio If-None-Match = %q, want absent", got)
	}

	var reopened session.Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio cache) = %v, want success", err)
	}
	model, err := reopened.Current()
	if err != nil {
		t.Fatalf("Current(Bellagio cache) = %v, want success", err)
	}
	binding, ok := u.selectedVaultRemoteBinding()
	if !ok || binding.SyncMode != appstate.SyncModeManual || binding.LocalVaultPath != path {
		t.Fatal("setup(Bellagio) did not retain the local path and manual policy")
	}
	resolved, err := binding.Resolve(model)
	if err != nil || resolved.Profile.BaseURL != setupTestBaseURL || resolved.Profile.Path != setupTestPath ||
		resolved.Credentials.Username != "" || resolved.Credentials.Password != setupTestSecret {
		t.Error("reopen(Bellagio cache) did not resolve the submitted binding and exact credentials")
	}
	if _, err := model.EntryByID("rusty"); err != nil {
		t.Errorf("EntryByID(Mirage Recon) after reopening Bellagio cache = %v, want merged entry", err)
	}

	if err := u.state.Synchronize(); err != nil {
		t.Fatalf("Synchronize(Bellagio adopted target) = %v, want success", err)
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut, http.MethodGet, http.MethodPut}) {
		t.Fatalf("Synchronize(Bellagio adopted target) sent %v, want setup and follow-up GET/PUT", peer.methods)
	}
	remoteModel, err := vault.LoadKDBXWithKey(bytes.NewReader(peer.image), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(Bellagio remote rewrite) = %v, want success", err)
	}
	if _, err := binding.Resolve(remoteModel); err != nil {
		t.Errorf("Resolve(Bellagio remote rewrite) = %v, want persisted binding", err)
	}

	// Reopen the local cache and edit its existing settings. The push must use
	// the newly submitted token, not either the cached or the remote credential.
	if err := manager.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio cache before settings change) = %v, want success", err)
	}
	u.openRemoteSyncSetupDialog()
	u.toggleSyncPassword.Click()
	u.handleDialogControlClicks(layout.Context{})
	u.openRemoteSyncSetupDialog()
	if u.syncRemotePassword.Mask == 0 || u.syncRemotePassword.Text() != setupTestSecret {
		t.Error("reopen(Bellagio setup) did not mask the saved sign-in prefill")
	}
	const revisedToken = "  The Bellagio job, take two  "
	u.syncRemotePassword.SetText(revisedToken)
	u.syncSetupAutomatic.Value = true
	if err := u.advancedSyncAction(); err != nil {
		t.Fatalf("advancedSyncAction(Bellagio settings rewrite) = %v, want success", err)
	}
	if !slices.Equal(peer.methods[4:], []string{http.MethodGet, http.MethodPut}) {
		t.Fatalf("advancedSyncAction(Bellagio settings rewrite) sent %v after setup and sync, want GET/PUT", peer.methods[4:])
	}
	for _, req := range peer.requests[4:] {
		_, password, ok := req.BasicAuth()
		if !ok || password != revisedToken {
			t.Errorf("settings rewrite %s did not use the newly submitted token exactly", req.Method)
		}
	}
	updated, ok := u.selectedVaultRemoteBinding()
	if !ok || updated.RemoteProfileID != binding.RemoteProfileID || updated.CredentialEntryID != binding.CredentialEntryID ||
		updated.SyncMode != appstate.SyncModeAutomaticOnOpenSave {
		t.Error("settings rewrite(Bellagio) did not update the existing binding and mode")
	}
	cache, err := vault.LoadKDBXWithKey(bytes.NewReader(readRemoteSetupTestFile(t, path)), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(Bellagio cache after settings rewrite) = %v, want success", err)
	}
	newCredential, err := updated.Resolve(cache)
	if err != nil || newCredential.Credentials.Password != revisedToken || len(cache.RemoteProfiles) != 1 {
		t.Error("reopen(Bellagio cache after settings rewrite) did not retain the revised credential and single profile")
	}
	if recent := readRemoteSetupTestFile(t, u.recentRemotesPath); bytes.Contains(recent, []byte(revisedToken)) || bytes.Contains(recent, []byte(setupTestSecret)) {
		t.Error("recent remotes(Bellagio settings rewrite) contain a WebDAV token, want references only")
	}

	// Opening the saved remote via its local binding must also keep the cache
	// identity available for later settings preflight.
	u.switchToLifecycleSelection("remote")
	u.setSelectedVaultPath(path)
	u.selectedVaultRemoteProfileID = updated.RemoteProfileID
	u.selectedVaultRemoteCredentialEntryID = updated.CredentialEntryID
	u.masterPassword.SetText(key.Password)
	u.startOpenRemoteAction()
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	if opened := u.state.Session.(*session.Manager); !opened.IsRemote() || opened.LocalVaultPath() != path {
		t.Fatal("open saved remote(Bellagio) did not retain the opened cache identity")
	}
	u.openRemoteSyncSetupDialog()
	u.syncRemotePassword.SetText("")
	if err := u.advancedSyncAction(); err == nil || !strings.Contains(err.Error(), "credential password is required") {
		t.Error("setup preflight(Bellagio saved remote) did not reach credential validation")
	}
	if len(peer.methods) != 7 || peer.methods[6] != http.MethodGet {
		t.Errorf("open then submit invalid settings(Bellagio) sent %v after settings rewrite, want only the open GET", peer.methods[6:])
	}
}

func TestRemoteSetupPreflightDoesNotChangeAdvancedPushOrPull(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, manager, _, _ := newRemoteSetupTestUI(t, "desktop")
	u.syncRemoteUsername.SetText("")
	u.syncRemotePassword.SetText("")
	for _, direction := range []syncDirection{syncDirectionPush, syncDirectionPull} {
		u.openAdvancedSyncDialog()
		u.syncSourceMode = syncSourceRemote
		u.syncDirection = direction
		if err := u.advancedSyncAction(); err != nil {
			t.Fatalf("advancedSyncAction(Bellagio, %v, anonymous WebDAV) = %v, want success", direction, err)
		}
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut, http.MethodGet}) || manager.IsRemote() || len(u.recentRemotes) != 0 {
		t.Errorf("advancedSyncAction(Bellagio push then pull) sent %v, want GET/PUT/GET and no binding", peer.methods)
	}
}

func TestRemoteSetupRequiresLocalReopenToPreserveCommittedCacheEdits(t *testing.T) {
	router := newSetupMemoryPeer(t)
	u, _, key, path := newRemoteSetupTestUI(t, "desktop")
	u.syncSetupAutomatic.Value = false
	const miragePath = "/vaults/Mirage.kdbx"
	bellagio, mirage := new(setupMemoryPeer), &setupMemoryPeer{getETagOnly: true}
	router.routes = map[string]*setupMemoryPeer{"/Bellagio" + setupTestPath: bellagio, "/Bellagio" + miragePath: mirage}
	if err := u.remoteSyncSetupAction(); err != nil {
		t.Fatalf("setup(Bellagio) = %v, want success", err)
	}
	var local session.Manager
	if err := local.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio cache) = %v, want success", err)
	}
	model, err := local.Current()
	if err != nil {
		t.Fatalf("Current(Bellagio cache) = %v, want success", err)
	}
	const localID = "livingston"
	const localTitle = "Livingston's local-only rehearsal"
	model.Entries = append(model.Entries, vault.Entry{ID: localID, Title: localTitle, Path: []string{"Root", "Crew"}})
	local.Replace(model)
	if err := local.Save(); err != nil {
		t.Fatalf("Save(Bellagio cache with local-only entry) = %v, want success", err)
	}
	// Open the direct session through the saved cache, as on a later launch.
	u.switchToLifecycleSelection("remote")
	u.setSelectedVaultPath(path)
	u.masterPassword.SetText(key.Password)
	u.startOpenRemoteAction()
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	manager := u.state.Session.(*session.Manager)
	if !manager.IsRemote() || manager.LocalVaultPath() != path {
		t.Fatal("open(Bellagio saved remote) did not activate a direct session with its cache")
	}
	direct, err := manager.Current()
	if err != nil {
		t.Fatalf("Current(Bellagio direct) = %v, want success", err)
	}
	if _, err := direct.EntryByID(localID); err == nil {
		t.Fatal("EntryByID(Livingston in Bellagio direct) succeeded, want cache-only entry absent")
	}
	direct = direct.Clone()
	oldImage := bytes.Clone(bellagio.image)
	oldRequests := len(bellagio.requests)
	mirage.image = bytes.Clone(oldImage)
	mirage.etag = `"Mirage-existing"`
	u.openRemoteSyncSetupDialog()
	u.syncRemotePath.SetText(miragePath)
	const mirageToken = "Mirage recon pass"
	u.syncRemotePassword.SetText(mirageToken)
	cacheBefore := readRemoteSetupTestFile(t, path)
	recentsBefore := readRemoteSetupTestFile(t, u.recentRemotesPath)
	bindingBefore, _ := u.selectedVaultRemoteBinding()
	if err := u.remoteSyncSetupAction(); err == nil || !strings.Contains(err.Error(), "open the local vault directly") {
		t.Fatalf("setup(Bellagio direct to Mirage) = %v, want explicit local reopen guidance", err)
	}
	current, err := manager.Current()
	binding, _ := u.selectedVaultRemoteBinding()
	if len(bellagio.requests) != oldRequests || len(mirage.requests) != 0 ||
		!bytes.Equal(bellagio.image, oldImage) || !bytes.Equal(mirage.image, oldImage) ||
		!bytes.Equal(readRemoteSetupTestFile(t, path), cacheBefore) ||
		!bytes.Equal(readRemoteSetupTestFile(t, u.recentRemotesPath), recentsBefore) ||
		err != nil || !reflect.DeepEqual(current, direct) || binding != bindingBefore || !manager.IsRemote() {
		t.Error("setup(Bellagio direct to Mirage) changed requests, vault data, recents, binding, or live session; want no side effects")
	}

	u.switchToLifecycleSelection("local")
	u.setSelectedVaultPath(path)
	u.masterPassword.SetText(key.Password)
	u.startOpenVaultAction()
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	manager = u.state.Session.(*session.Manager)
	if manager.IsRemote() || manager.LocalVaultPath() != path {
		t.Fatal("open local(Bellagio cache) did not activate a local session")
	}
	u.openRemoteSyncSetupDialog()
	u.syncRemotePath.SetText(miragePath)
	u.syncRemotePassword.SetText(mirageToken)
	if err := u.remoteSyncSetupAction(); err != nil {
		t.Fatalf("setup(Bellagio to Mirage) = %v, want success", err)
	}
	if got := mirage.methods; !slices.Equal(got, []string{http.MethodGet, http.MethodPut}) {
		t.Fatalf("setup(Bellagio to Mirage) sent %v to Mirage, want GET/PUT only", got)
	}
	if got := mirage.requests[1].Header.Get("If-Match"); got != `"Mirage-existing"` {
		t.Errorf("setup(Bellagio to Mirage) If-Match = %q, want Mirage's GET revision", got)
	}
	for _, req := range mirage.requests {
		if user, pass, ok := req.BasicAuth(); !ok || user != "linus" || pass != mirageToken {
			t.Errorf("%s(Mirage) did not use the submitted sign-in", req.Method)
		}
	}
	verifyRemoteSetupCache(t, u, key, path, miragePath, mirageToken)
	writtenETag := mirage.etag
	if err := u.state.Save(); err != nil {
		t.Fatalf("Save(adopted Mirage) = %v, want success", err)
	}
	if got := mirage.methods[2:]; !slices.Equal(got, []string{http.MethodGet, http.MethodPut}) {
		t.Errorf("Save(adopted Mirage) sent %v, want a GET to verify the exact pushed image before PUT", got)
	}
	if got := mirage.requests[len(mirage.requests)-1].Header.Get("If-Match"); got != writtenETag {
		t.Errorf("Save(adopted Mirage) If-Match = %q, want %q", got, writtenETag)
	}
	if len(bellagio.requests) != oldRequests || !bytes.Equal(bellagio.image, oldImage) {
		t.Error("setup(Bellagio to Mirage) or following Save touched the previous Bellagio target")
	}
	for name, image := range map[string][]byte{
		"Bellagio cache": readRemoteSetupTestFile(t, path),
		"Mirage peer":    mirage.image,
	} {
		reopened, err := vault.LoadKDBXWithKey(bytes.NewReader(image), key)
		if err != nil {
			t.Errorf("decode(%s) = %v, want success", name, err)
			continue
		}
		entry, err := reopened.EntryByID(localID)
		if err != nil || entry.Title != localTitle {
			t.Errorf("EntryByID(Livingston in %s) did not retain the committed cache-only entry", name)
		}
	}
}

func TestRemoteSetupRotatesDirectCredentialsAcrossETags(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, _, key, path := newRemoteSetupTestUI(t, "desktop")
	if err := u.remoteSyncSetupAction(); err != nil {
		t.Fatalf("setup(Bellagio) = %v, want success", err)
	}
	// The peer advances after the session first adopted it.
	peer.etag = `"Bellagio-rusty"`
	u.openRemoteSyncSetupDialog()
	const revisedToken = "  Bellagio second take  "
	u.syncRemotePassword.SetText(revisedToken)
	if err := u.remoteSyncSetupAction(); err != nil {
		t.Fatalf("setup(Bellagio revised sign-in) = %v, want success", err)
	}
	if got := peer.methods[2:]; !slices.Equal(got, []string{http.MethodGet, http.MethodPut}) {
		t.Fatalf("setup(Bellagio revised sign-in) sent %v, want exact GET/PUT", got)
	}
	if got := peer.requests[3].Header.Get("If-Match"); got != `"Bellagio-rusty"` {
		t.Errorf("setup(Bellagio revised sign-in) If-Match = %q, want latest GET revision", got)
	}
	verifyRemoteSetupCache(t, u, key, path, setupTestPath, revisedToken)
	writtenETag := peer.etag
	if err := u.state.Save(); err != nil {
		t.Fatalf("Save(revised Bellagio) = %v, want success", err)
	}
	if got := peer.requests[4].Header.Get("If-Match"); got != writtenETag {
		t.Errorf("Save(revised Bellagio) If-Match = %q, want exact PUT revision %q", got, writtenETag)
	}
	for _, req := range peer.requests[2:] {
		if user, pass, ok := req.BasicAuth(); !ok || user != "linus" || pass != revisedToken {
			t.Errorf("%s(Bellagio after credential rotation) did not use the submitted sign-in", req.Method)
		}
	}
}

func TestRemoteSetupRejectsUnverifiedDirectCache(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, manager, key, path := newRemoteSetupTestUI(t, "desktop")
	peer.image = readRemoteSetupTestFile(t, path)
	client := webdav.Client{BaseURL: setupTestBaseURL}
	if err := manager.OpenRemote(client, setupTestPath, key); err != nil {
		t.Fatalf("OpenRemote(Bellagio without cache) = %v, want success", err)
	}
	// Save As produces a copy, not proof of an original cache association.
	if err := manager.SaveAs(path); err != nil {
		t.Fatalf("SaveAs(Bellagio copy) = %v, want success", err)
	}
	before := readRemoteSetupTestFile(t, path)
	if err := u.remoteSyncSetupAction(); err == nil || !strings.Contains(err.Error(), "verified local vault") {
		t.Error("setup(Bellagio copy) did not require opening a verified local vault")
	}
	if len(peer.methods) != 1 || !bytes.Equal(readRemoteSetupTestFile(t, path), before) {
		t.Error("setup(Bellagio copy) contacted WebDAV or rewrote an unverified local vault")
	}
}

func TestRemoteSetupAcknowledgesRemoteWriteIfCacheChangesAndDoesNotReplay(t *testing.T) {
	router := newSetupMemoryPeer(t)
	u, manager, key, path := newRemoteSetupTestUI(t, "phone")
	const miragePath = "/vaults/Mirage.kdbx"
	bellagio, mirage := new(setupMemoryPeer), new(setupMemoryPeer)
	router.routes = map[string]*setupMemoryPeer{"/Bellagio" + setupTestPath: bellagio, "/Bellagio" + miragePath: mirage}
	if err := u.remoteSyncSetupAction(); err != nil {
		t.Fatalf("setup(Bellagio) = %v, want success", err)
	}
	external := filepath.Join(t.TempDir(), "Mirage-alternate.kdbx")
	writeKDBXMainTestFile(t, external, vault.Model{Entries: []vault.Entry{{ID: "basher", Title: "Basher's diversion"}}}, key)
	replacement := readRemoteSetupTestFile(t, external)
	var replaceErr error
	mirage.afterPut = func() { replaceErr = os.WriteFile(path, replacement, 0o600) }
	before, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	before = before.Clone()
	bindingBefore, _ := u.selectedVaultRemoteBinding()
	recentsBefore := readRemoteSetupTestFile(t, u.recentRemotesPath)
	u.openRemoteSyncSetupDialog()
	u.syncRemotePath.SetText(miragePath)
	u.syncRemotePassword.SetText("Mirage recon pass")
	u.runAdvancedSync.Click()
	u.handleDialogControlClicks(layout.Context{})
	u.runAdvancedSync.Click()
	u.handleDialogControlClicks(layout.Context{})
	if replaceErr != nil {
		t.Fatalf("replace Bellagio test cache during PUT = %v", replaceErr)
	}
	if !u.syncDialogOpen || !strings.Contains(u.syncDialogError, "remote vault was updated") ||
		!strings.Contains(u.syncDialogError, "local cache") {
		t.Error("setup(Bellagio to Mirage) did not explain the confirmed remote write and failed local update")
	}
	if !slices.Equal(mirage.methods, []string{http.MethodGet, http.MethodPut}) || len(bellagio.methods) != 2 {
		t.Errorf("setup(Bellagio to Mirage) contacted Bellagio %v and Mirage %v, want one Mirage GET/PUT and no replay", bellagio.methods, mirage.methods)
	}
	model, err := manager.Current()
	binding, _ := u.selectedVaultRemoteBinding()
	if err != nil || !reflect.DeepEqual(model, before) || binding != bindingBefore || u.state.Dirty ||
		!bytes.Equal(readRemoteSetupTestFile(t, path), replacement) ||
		!bytes.Equal(readRemoteSetupTestFile(t, u.recentRemotesPath), recentsBefore) {
		t.Error("setup(Bellagio to Mirage) changed the live model, binding, recents, or newer cache after local failure")
	}
	u.closeSyncDialog()
	u.openRemoteSyncSetupDialog()
	u.syncRemotePath.SetText(miragePath)
	u.syncRemotePassword.SetText("Mirage recon pass")
	if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
		t.Errorf("setup(Mirage after reopening only the dialog) = %v, want vault reopen required", err)
	}
	u.syncRemotePath.SetText(setupTestPath)
	if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
		t.Errorf("setup(Bellagio after partial Mirage setup) = %v, want vault reopen required", err)
	}
	if len(bellagio.methods) != 2 || len(mirage.methods) != 2 {
		t.Errorf("setup(Mirage after reopening only the dialog) replayed WebDAV requests: A=%v B=%v", bellagio.methods, mirage.methods)
	}
}

func verifyRemoteSetupCache(t *testing.T, u *ui, key vault.MasterKey, path, remotePath, token string) {
	t.Helper()
	cache, err := vault.LoadKDBXWithKey(bytes.NewReader(readRemoteSetupTestFile(t, path)), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(Bellagio cache) = %v, want success", err)
	}
	binding, ok := u.selectedVaultRemoteBinding()
	resolved, err := binding.Resolve(cache)
	if !ok || err != nil || binding.LocalVaultPath != path ||
		resolved.Profile.Path != remotePath || resolved.Credentials.Password != token {
		t.Error("reopen(Bellagio cache) did not resolve the submitted binding")
	}
}

func TestSyncSheetsMaskPreservedPasswordAfterCloseAndBack(t *testing.T) {
	u, _, _, _ := newRemoteSetupTestUI(t, "phone")
	u.syncDefaultSourceMode = syncSourceRemote
	for _, open := range []struct {
		name string
		show func()
	}{
		{name: "remote setup", show: u.openRemoteSyncSetupDialog},
		{name: "advanced sync", show: u.openAdvancedSyncDialog},
	} {
		t.Run(open.name, func(t *testing.T) {
			const token = "  Livingston's decoy token  "
			open.show()
			u.syncRemotePassword.SetText(token)
			for _, dismiss := range []struct {
				name  string
				close func()
			}{
				{name: "Close", close: func() {
					u.closeAdvancedSync.Click()
					u.handleDialogControlClicks(layout.Context{})
				}},
				{name: "Back", close: func() {
					if !u.handlePhoneBack() {
						t.Error("Back(sync sheet) was not handled")
					}
				}},
			} {
				u.toggleSyncPassword.Click()
				u.handleDialogControlClicks(layout.Context{})
				if u.syncRemotePassword.Mask != 0 {
					t.Fatalf("Reveal(%s) did not unmask the visible editor", open.name)
				}
				dismiss.close()
				if u.syncDialogOpen || u.syncRemotePassword.Mask == 0 {
					t.Errorf("%s(%s) left the password editor unmasked or the sheet open", dismiss.name, open.name)
				}
				u.toggleSyncPassword.Click() // A queued reveal for the closed sheet.
				open.show()
				u.handleDialogControlClicks(layout.Context{})
				if !u.syncDialogOpen || u.syncRemotePassword.Mask == 0 || u.syncRemotePassword.Text() != token {
					t.Errorf("reopen(%s) after %s did not preserve and mask the typed password", open.name, dismiss.name)
				}
			}
		})
	}
}

func TestRemoteSetupTransportErrorDoesNotEchoRequestDetails(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	peer.err = errors.New("MirageDecoy connection failure")
	u, _, _, _ := newRemoteSetupTestUI(t, "tablet")
	u.runAdvancedSync.Click()
	u.handleDialogControlClicks(layout.Context{})
	if !u.syncDialogOpen || !strings.Contains(u.syncDialogError, "could not synchronize the WebDAV vault") ||
		strings.Contains(u.syncDialogError, "MirageDecoy") || strings.Contains(u.syncDialogError, setupTestBaseURL) {
		t.Error("submit(Bellagio setup, transport failure) did not show safe in-dialog guidance")
	}
}

func TestRemoteSetupCommittedPUTWithoutConfirmationRequiresVaultReopen(t *testing.T) {
	for _, status := range []int{0, http.StatusBadGateway} {
		t.Run(fmt.Sprintf("PUT status %d", status), func(t *testing.T) {
			peer := newSetupMemoryPeer(t)
			peer.putLost, peer.putStatus = status == 0, status
			u, manager, key, path := newRemoteSetupTestUI(t, "phone")
			before := readRemoteSetupTestFile(t, path)
			u.runAdvancedSync.Click()
			u.handleDialogControlClicks(layout.Context{})
			if !strings.Contains(u.syncDialogError, "may have been updated") || !u.syncSetupNeedsRecovery() {
				t.Errorf("setup(Bellagio, unconfirmed PUT) = %q, want uncertain outcome and recovery guard", u.syncDialogError)
			}
			if peer.revision != 1 || manager.IsRemote() || !bytes.Equal(before, readRemoteSetupTestFile(t, path)) {
				t.Error("setup(Bellagio, unconfirmed PUT) should commit once remotely and leave the local vault and binding unchanged")
			}
			if !u.handlePhoneBack() || u.syncDialogOpen {
				t.Fatal("Back(Bellagio setup) did not dismiss setup")
			}
			u.openAdvancedSyncDialog()
			var ops op.Ops
			var router input.Router
			semantic.DescriptionOp("Bellagio advanced sync").Add(&ops)
			u.syncDialogActions(layout.Context{Ops: &ops, Constraints: layout.Exact(image.Pt(600, 100)), Source: router.Source(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}})
			router.Frame(&ops)
			if !slices.ContainsFunc(router.AppendSemantics(nil), func(node input.SemanticNode) bool {
				return node.Desc.Label == u.syncDialogConfirmButtonLabel()
			}) {
				t.Error("Advanced Sync(Bellagio) did not render its confirmation control after setup failure")
			}
			u.openRemoteSyncSetupDialog()
			u.syncRemoteUsername.SetText("rusty")
			if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
				t.Errorf("setup(Bellagio after Back and sign-in edit) = %v, want vault reopen required", err)
			}
			if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut}) {
				t.Fatalf("setup(Bellagio after Back) sent %v, want only the original GET and PUT", peer.methods)
			}
			u.syncRemotePath.SetText("/vaults/Mirage.kdbx")
			if !u.syncSetupNeedsRecovery() {
				t.Error("setup(Mirage) did not require recovery after Bellagio's uncertain PUT")
			}
			if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
				t.Errorf("setup(Mirage after uncertain Bellagio PUT) = %v, want vault reopen required", err)
			}
			u.syncRemotePath.SetText(setupTestPath)
			u.syncRemoteBaseURL.SetText("https://dav.example.invalid:/Bellagio")
			if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
				t.Errorf("setup(Bellagio with explicit empty port) = %v, want vault reopen required", err)
			}
			u.syncRemoteBaseURL.SetText(setupTestBaseURL)
			if err := manager.Lock(); err != nil {
				t.Fatal(err)
			}
			if err := manager.Unlock(key); err != nil {
				t.Fatal(err)
			}
			if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
				t.Errorf("setup(Bellagio after lock and unlock) = %v, want vault reopen required", err)
			}
			if err := manager.Open(filepath.Join(filepath.Dir(path), "Tropicana.kdbx"), key); err == nil {
				t.Fatal("Open(missing Tropicana) succeeded, want an error")
			}
			if err := u.remoteSyncSetupAction(); !errors.Is(err, session.ErrRemoteSetupReopenRequired) {
				t.Errorf("setup(Bellagio after failed open) = %v, want vault reopen required", err)
			}
			if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut}) {
				t.Fatalf("blocked setup retries sent %v, want only the original GET and PUT", peer.methods)
			}
			if err := manager.Open(path, key); err != nil {
				t.Fatal(err)
			}
			peer.putLost, peer.putStatus = false, 0
			if err := u.remoteSyncSetupAction(); err != nil || peer.revision != 2 {
				t.Errorf("setup(Bellagio after vault reopen) = %v with %d writes, want success and two writes", err, peer.revision)
			}
		})
	}
}

func TestRemoteSetupExclusiveCreateLosesRaceWithoutOverwrite(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, manager, _, path := newRemoteSetupTestUI(t, "tablet")
	before := readRemoteSetupTestFile(t, path)
	peer.beforePut = func() { peer.image = bytes.Clone(before) }
	if err := u.remoteSyncSetupAction(); err == nil || !strings.Contains(err.Error(), "changed during setup") {
		t.Errorf("setup(Bellagio concurrent create) = %v, want a conflict", err)
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodPut}) {
		t.Fatalf("setup(Bellagio absent) sent %v, want GET and PUT", peer.methods)
	}
	headers := peer.requests[1].Header
	if headers.Get("If-None-Match") != "*" || headers.Get("If-Match") != "" {
		t.Errorf("setup(Bellagio absent) PUT validators = %q/%q, want exclusive create only", headers.Get("If-None-Match"), headers.Get("If-Match"))
	}
	if peer.revision != 0 || manager.IsRemote() || u.syncSetupNeedsRecovery() ||
		!bytes.Equal(peer.image, before) || !bytes.Equal(readRemoteSetupTestFile(t, path), before) {
		t.Error("setup(Bellagio concurrent create) modified the winning image, local vault or binding, or treated a 412 as uncertain")
	}
}

func TestRemoteSetupRejectsExistingVaultWithoutStrongETag(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	u, manager, _, path := newRemoteSetupTestUI(t, "tablet")
	peer.image = readRemoteSetupTestFile(t, path)
	peer.omitGetETag = true
	if err := u.remoteSyncSetupAction(); err == nil || !strings.Contains(err.Error(), "strong ETag") {
		t.Errorf("setup(untagged Bellagio) = %v, want a strong ETag error", err)
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet}) || manager.IsRemote() {
		t.Errorf("setup(untagged Bellagio) sent %v, want GET only and no binding", peer.methods)
	}
	client := webdav.Client{BaseURL: setupTestBaseURL}
	if err := manager.SynchronizeToRemote(client, setupTestPath); err != nil {
		t.Fatalf("advanced push(untagged Bellagio) = %v, want legacy success", err)
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet, http.MethodGet, http.MethodPut}) {
		t.Fatalf("advanced push(untagged Bellagio) sent %v, want an additional GET and PUT", peer.methods)
	}
	headers := peer.requests[2].Header
	if headers.Get("If-Match") != "" || headers.Get("If-None-Match") != "" {
		t.Errorf("advanced push(untagged Bellagio) validators = %q/%q, want neither", headers.Get("If-Match"), headers.Get("If-None-Match"))
	}
}

func TestRemoteSetupDoesNotTreatGETErrorTextAsNotFound(t *testing.T) {
	peer := newSetupMemoryPeer(t)
	peer.err = errors.New("Bellagio proxy: unexpected status 404")
	u, _, _, _ := newRemoteSetupTestUI(t, "tablet")
	if err := u.remoteSyncSetupAction(); err == nil {
		t.Error("setup(Bellagio GET transport error) succeeded without receiving an HTTP 404")
	}
	if !slices.Equal(peer.methods, []string{http.MethodGet}) {
		t.Errorf("setup(Bellagio GET transport error) sent %v, want GET only", peer.methods)
	}
}

func readRemoteSetupTestFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(Bellagio test fixture) = %v, want success", err)
	}
	return content
}
