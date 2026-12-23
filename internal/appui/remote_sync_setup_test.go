package appui

import (
	"bytes"
	"errors"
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
)

const (
	setupTestBaseURL = "https://dav.example.invalid/Bellagio"
	setupTestPath    = "/vaults/Bellagio crew.kdbx"
	setupTestSecret  = "  The Bellagio job  "
)

type setupMemoryPeer struct {
	methods  []string
	image    []byte
	requests []*http.Request
	err      error
}

func (p *setupMemoryPeer) RoundTrip(req *http.Request) (*http.Response, error) {
	p.methods = append(p.methods, req.Method)
	p.requests = append(p.requests, req)
	if p.err != nil {
		return nil, p.err
	}
	response := &http.Response{Header: make(http.Header), Body: http.NoBody}
	switch req.Method {
	case http.MethodGet:
		response.StatusCode = http.StatusNotFound
		if len(p.image) != 0 {
			response.StatusCode = http.StatusOK
			response.Header.Set("ETag", `"Bellagio"`)
			response.Body = io.NopCloser(bytes.NewReader(p.image))
		}
	case http.MethodPut:
		defer req.Body.Close()
		payload, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		p.image = payload
		response.StatusCode = http.StatusNoContent
		response.Header.Set("ETag", `"Bellagio"`)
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

func readRemoteSetupTestFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(Bellagio test fixture) = %v, want success", err)
	}
	return content
}
