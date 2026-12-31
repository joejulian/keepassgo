package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
)

const (
	diagnosticGroup = "Bellagio / Loading Dock"
	diagnosticRoute = "Rustys-Covert-Route.kdbx"
	diagnosticETag  = `"Yens-Rehearsal-Revision"`
)

func TestWebDAVGroupDiagnosticSeparatesLocalDisplayFromShareableReport(t *testing.T) {
	live, local, peer, secrets := webDAVGroupDiagnosticFixture(t)
	before := time.Unix(1234567890, 0)
	if err := os.Chtimes(live.path, before, before); err != nil {
		t.Fatalf("set synthetic cache timestamp: %v", err)
	}
	snapshot := live.SnapshotForSynchronization()
	revision := snapshot.SyncDiagnosticRevision()
	var gets atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/"+diagnosticRoute {
			t.Errorf("diagnostic request = %s %q, want GET %q", r.Method, r.URL.Path, "/"+diagnosticRoute)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gets.Add(1)
		w.Header().Set("ETag", diagnosticETag)
		if _, err := w.Write(peer); err != nil {
			t.Errorf("write synthetic WebDAV fixture: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	client := webdav.Client{HTTPClient: server.Client(), BaseURL: server.URL, Username: "Basher-Account", Password: "Basher-Secret"}
	result := snapshot.DiagnoseWebDAVGroupsForDisplay(client, diagnosticRoute)
	if got := gets.Load(); got != 1 {
		t.Errorf("DiagnoseWebDAVGroupsForDisplay(colliding vaults) GET count = %d, want 1", got)
	}
	for _, label := range []string{"Open/pull", "Manual/push"} {
		want := label + ": two different group identities resolve to the same path."
		if !strings.Contains(result.Report, want) {
			t.Errorf("DiagnoseWebDAVGroupsForDisplay(colliding vaults) report = %q, want %q", result.Report, want)
		}
	}
	if len(result.LocalOnly) != 2 {
		t.Errorf("DiagnoseWebDAVGroupsForDisplay(colliding vaults) display conflict count = %d, want 2", len(result.LocalOnly))
	}
	for _, collision := range result.LocalOnly {
		want := []string{diagnosticGroup}
		if !slices.Equal(collision.ResolvedPath, want) ||
			!slices.Equal(collision.Groups[0].LocalPath, want) || collision.Groups[0].WebDAVPath != nil ||
			collision.Groups[1].LocalPath != nil || !slices.Equal(collision.Groups[1].WebDAVPath, want) {
			t.Errorf("DiagnoseWebDAVGroupsForDisplay(%s) paths = %+v, want %q as group 1 local and group 2 WebDAV only", collision.Operation, collision, want)
		}
	}
	serialized, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal synthetic diagnostic: %v", err)
	}
	secrets = append(secrets, diagnosticRoute, diagnosticETag, "Yens-Rehearsal-Revision", client.Username, client.Password, server.URL,
		fmt.Sprintf("%x", sha256.Sum256(peer)), fmt.Sprintf("%x", sha256.Sum256(local)))
	for _, secret := range secrets {
		if strings.Contains(result.Report, secret) || bytes.Contains(serialized, []byte(secret)) {
			t.Errorf("DiagnoseWebDAVGroupsForDisplay(colliding vaults) shared output contains %q, want redacted", secret)
		}
	}
	if !result.HasStrongRemoteVersion() || !result.MatchesRemoteVersion(webdav.Version{ETag: diagnosticETag}) ||
		result.MatchesRemoteVersion(webdav.Version{ETag: "W/" + diagnosticETag}) {
		t.Error("DiagnoseWebDAVGroupsForDisplay(strong ETag) did not match exactly the fetched strong version")
	}
	if !live.SyncDiagnosticIsCurrent(revision) || snapshot.EncodedBytes() == nil || !bytes.Equal(snapshot.EncodedBytes(), local) {
		t.Error("DiagnoseWebDAVGroupsForDisplay(colliding vaults) changed snapshot bytes or live revision, want neither changed")
	}
	checkDiagnosticCache(t, live.path, local, before)
}

func TestWebDAVGroupDiagnosticDoesNotWriteOnSuccessfulReconciliation(t *testing.T) {
	live, local, _, _ := webDAVGroupDiagnosticFixture(t)
	before := time.Unix(1234567890, 0)
	if err := os.Chtimes(live.path, before, before); err != nil {
		t.Fatalf("set synthetic cache timestamp: %v", err)
	}
	var gets atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("diagnostic request method = %s, want only GET", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gets.Add(1)
		if _, err := w.Write(local); err != nil {
			t.Errorf("write synthetic WebDAV fixture: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	report := live.SnapshotForSynchronization().DiagnoseWebDAVGroups(
		webdav.Client{HTTPClient: server.Client(), BaseURL: server.URL}, diagnosticRoute)
	if got := gets.Load(); got != 1 {
		t.Errorf("DiagnoseWebDAVGroups(identical vaults) GET count = %d, want 1", got)
	}
	if got := strings.Count(report, "no group-tree conflict detected."); got != 2 {
		t.Errorf("DiagnoseWebDAVGroups(identical vaults) report = %q, want two successful checks", report)
	}
	checkDiagnosticCache(t, live.path, local, before)
}

func TestFolderCollisionWithoutStrongVersionExplainsBlockedRepair(t *testing.T) {
	live, _, peer, _ := webDAVGroupDiagnosticFixture(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("folder diagnostic request = %s, want GET", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if _, err := w.Write(peer); err != nil {
			t.Errorf("write Bellagio fixture: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	result := live.SnapshotForSynchronization().DiagnoseWebDAVGroupsForDisplay(
		webdav.Client{HTTPClient: server.Client(), BaseURL: server.URL}, diagnosticRoute)
	if !slices.Equal(result.Resolution.Path, []string{diagnosticGroup}) || result.Resolution.KeepBothName != "" {
		t.Errorf("no-ETag preview = %+v, want local path and no write action", result.Resolution)
	}
	if !strings.Contains(result.Report, "enable strong ETags") || strings.Contains(result.Report, diagnosticGroup) {
		t.Errorf("no-ETag report = %q, want safe next step and no folder name", result.Report)
	}
}

func TestWebDAVGroupDiagnosticRejectsUnsafeTransportAndRedirects(t *testing.T) {
	live, _, _, _ := webDAVGroupDiagnosticFixture(t)
	snapshot := live.SnapshotForSynchronization()
	var requests atomic.Int32
	const redirect = "/Yens-Hidden-Tunnel.kdbx"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/"+diagnosticRoute {
			t.Errorf("diagnostic requested %q, want only %q", r.URL.Path, "/"+diagnosticRoute)
		}
		w.Header().Set("Location", redirect)
		w.WriteHeader(http.StatusTemporaryRedirect)
		if _, err := w.Write([]byte("Yens-Private-Response")); err != nil {
			t.Errorf("write synthetic redirect body: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	client := webdav.Client{HTTPClient: server.Client(), BaseURL: server.URL}
	for _, insecureURL := range []string{
		strings.Replace(server.URL, "https:", "http:", 1),
		strings.Replace(server.URL, "https://", "https://Danny:FakeSecret@", 1),
		server.URL + "?token=FakeSecret",
	} {
		insecure := client
		insecure.BaseURL = insecureURL
		if got := snapshot.DiagnoseWebDAVGroups(insecure, diagnosticRoute); !strings.Contains(got, "verified HTTPS") || strings.Contains(got, "FakeSecret") {
			t.Errorf("DiagnoseWebDAVGroups(unsafe URL) report = %q, want redacted policy rejection", got)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("DiagnoseWebDAVGroups(unsafe URLs) request count = %d, want 0", got)
	}
	insecureHTTP := *server.Client()
	insecureTransport := insecureHTTP.Transport.(*http.Transport).Clone()
	insecureTransport.TLSClientConfig.InsecureSkipVerify = true
	insecureHTTP.Transport = insecureTransport
	insecure := client
	insecure.HTTPClient = &insecureHTTP
	if got := snapshot.DiagnoseWebDAVGroups(insecure, diagnosticRoute); !strings.Contains(got, "verified HTTPS") {
		t.Errorf("DiagnoseWebDAVGroups(unverified TLS) report = %q, want policy rejection", got)
	}

	report := snapshot.DiagnoseWebDAVGroups(client, diagnosticRoute)
	if got := requests.Load(); got != 1 {
		t.Errorf("DiagnoseWebDAVGroups(redirect) request count = %d, want 1", got)
	}
	if !strings.Contains(report, "Both checks skipped") || strings.Contains(report, "307") ||
		strings.Contains(report, redirect) || strings.Contains(report, "Yens-Private-Response") || strings.Contains(report, server.URL) {
		t.Errorf("DiagnoseWebDAVGroups(redirect) report = %q, want only a redacted read failure", report)
	}
}

func TestWebDAVGroupDiagnosticRevisionInvalidatesOnEditOrLock(t *testing.T) {
	live, _, _, _ := webDAVGroupDiagnosticFixture(t)
	revision := live.SnapshotForSynchronization().SyncDiagnosticRevision()
	if !live.SyncDiagnosticIsCurrent(revision) || new(Manager).SyncDiagnosticIsCurrent(revision) {
		t.Error("SyncDiagnosticIsCurrent(original revision) did not identify only the original live vault")
	}
	model, err := live.Current()
	if err != nil {
		t.Fatalf("read synthetic vault model: %v", err)
	}
	live.Replace(model)
	if live.SyncDiagnosticIsCurrent(revision) {
		t.Error("SyncDiagnosticIsCurrent(pre-edit revision) = true, want false")
	}
	revision = live.SnapshotForSynchronization().SyncDiagnosticRevision()
	if err := live.QuickLock(); err != nil {
		t.Fatalf("lock synthetic vault: %v", err)
	}
	if live.SyncDiagnosticIsCurrent(revision) {
		t.Error("SyncDiagnosticIsCurrent(pre-lock revision) = true while locked, want false")
	}
	if err := live.Unlock(vault.MasterKey{Password: "Linus-Fake-Master-Key"}); err != nil {
		t.Fatalf("unlock synthetic vault: %v", err)
	}
	if live.SyncDiagnosticIsCurrent(revision) {
		t.Error("SyncDiagnosticIsCurrent(pre-lock revision) = true after unlock, want false")
	}
}

func webDAVGroupDiagnosticFixture(t *testing.T) (*Manager, []byte, []byte, []string) {
	t.Helper()
	const title, password = "Ocean's Private Blueprint", "Reuben-Fake-Password"
	key := vault.MasterKey{Password: "Linus-Fake-Master-Key"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion41())
	root, entry := rehearsalRoot(db, key)
	entry.Values = []gokeepasslib.ValueData{
		{Key: "Title", Value: gokeepasslib.V{Content: title}},
		{Key: "Password", Value: gokeepasslib.V{Content: password}},
	}
	group := gokeepasslib.NewGroup()
	group.Name, group.Notes, group.Entries = diagnosticGroup, "Turk's private notes", []gokeepasslib.Entry{entry}
	root.Groups = []gokeepasslib.Group{group}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	local := encodeRehearsal(t, db)
	replacement := gokeepasslib.NewGroup()
	replacement.Name = diagnosticGroup
	db.Content.Root.Groups[0].Groups = []gokeepasslib.Group{replacement}
	peer := encodeRehearsal(t, db)
	path := filepath.Join(t.TempDir(), "Bellagio-Private-Cache.kdbx")
	if err := os.WriteFile(path, local, 0o600); err != nil {
		t.Fatalf("write synthetic vault: %v", err)
	}
	var live Manager
	if err := live.Open(path, key); err != nil {
		t.Fatalf("open synthetic vault: %v", err)
	}
	secrets := []string{path, root.Name, diagnosticGroup, title, password, key.Password, group.Notes}
	for _, id := range []gokeepasslib.UUID{root.UUID, group.UUID, replacement.UUID, entry.UUID} {
		encoded, err := id.MarshalText()
		if err != nil {
			t.Fatalf("encode synthetic UUID: %v", err)
		}
		secrets = append(secrets, string(encoded), fmt.Sprintf("%x", [16]byte(id)))
	}
	return &live, live.EncodedBytes(), peer, secrets
}

func checkDiagnosticCache(t *testing.T, path string, want []byte, before time.Time) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reread synthetic cache: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Error("diagnostic changed synthetic cache bytes, want byte-for-byte equality")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("restat synthetic cache: %v", err)
	}
	if got := info.ModTime(); !got.Equal(before) {
		t.Errorf("synthetic cache modification time after diagnostic = %v, want %v", got, before)
	}
}
