package session

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

func TestGroupResolutionRefusesRestoringRemovedAPIToken(t *testing.T) {
	token := apitokens.Token{
		ID: "bellagio-token", Name: "Rusty's rehearsal",
		Policies: []apitokens.PolicyRule{{
			Effect: apitokens.EffectAllow, Operation: apitokens.OperationReadEntry,
			Resource: apitokens.Resource{Kind: apitokens.ResourceEntry, EntryID: "crew-entry"},
		}},
	}
	empty := vault.Model{}
	stale := vault.Model{Entries: []vault.Entry{token.Entry([]string{"keepass"})}}
	if !safeGroupResolutionPolicies(stale, stale) {
		t.Fatal("safeGroupResolutionPolicies(equal entry-scoped tokens) = false, want true")
	}
	if safeGroupResolutionPolicies(empty, stale) || safeGroupResolutionPolicies(stale, empty) {
		t.Fatal("safeGroupResolutionPolicies(token missing on either side) = true, want false")
	}
	other := stale.Clone()
	other.Entries[0].ID = "duplicated-rehearsal-token-entry"
	if safeGroupResolutionPolicies(stale, other) {
		t.Fatal("safeGroupResolutionPolicies(same token, different backing entry) = true, want false")
	}
}

func TestResolveWebDAVGroupConflictKeepsBothAfterReopenAndRepeatSync(t *testing.T) {
	live, _, peer, _ := webDAVGroupDiagnosticFixture(t)
	path, key := live.path, live.key
	var mu sync.Mutex
	version, puts := diagnosticETag, 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", version)
			if _, err := w.Write(peer); err != nil {
				t.Errorf("write synthetic WebDAV vault: %v", err)
			}
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != version {
				t.Errorf("PUT If-Match = %q, want %q", got, version)
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			content, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read synthetic PUT body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			peer, version = content, `"Bellagio-next"`
			puts++
			w.Header().Set("ETag", version)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	client := webdav.Client{HTTPClient: server.Client(), BaseURL: server.URL}
	snapshot := live.SnapshotForSynchronization()
	preview := snapshot.DiagnoseWebDAVGroupsForDisplay(client, diagnosticRoute)
	newName := preview.Resolution.KeepBothName
	if newName == "" {
		t.Fatalf("preview for the Bellagio folder conflict = %q, want a keep-both option", preview.Report)
	}
	if err := live.ResolveWebDAVGroupConflict(snapshot.SyncDiagnosticRevision(), client, diagnosticRoute, preview, vault.GroupConflictKeepBoth); err != nil {
		t.Fatalf("ResolveWebDAVGroupConflict(Keep both) = %v, want success", err)
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatalf("Open(resolved cache) = %v, want success", err)
	}
	prepared, err := PrepareRemoteBindingSynchronization(&reopened, client, diagnosticRoute)
	if err != nil {
		t.Fatalf("PrepareRemoteBindingSynchronization(reopened cache) = %v, want success", err)
	}
	if err := reopened.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatalf("ApplyPreparedSynchronization(reopened cache) = %v, want success", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if puts != 2 {
		t.Errorf("resolution and repeated sync PUTs = %d, want 2", puts)
	}
	remote, err := vault.LoadKDBXWithKey(bytes.NewReader(peer), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(resolved remote) = %v, want success", err)
	}
	for _, name := range []string{diagnosticGroup, newName} {
		if !slices.ContainsFunc(remote.Groups, func(path []string) bool { return len(path) == 2 && path[1] == name }) {
			t.Errorf("resolved remote groups = %v, want folder %q", remote.Groups, name)
		}
	}
}

func TestResolveWebDAVGroupConflictRefusesChangedRemote(t *testing.T) {
	live, local, peer, _ := webDAVGroupDiagnosticFixture(t)
	var reads int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("stale preview sent %s, want only GET", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		reads++
		tag := diagnosticETag
		if reads > 1 {
			tag = `"Bellagio-changed"`
		}
		w.Header().Set("ETag", tag)
		if _, err := w.Write(peer); err != nil {
			t.Errorf("write synthetic WebDAV vault: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	client := webdav.Client{HTTPClient: server.Client(), BaseURL: server.URL}
	snapshot := live.SnapshotForSynchronization()
	preview := snapshot.DiagnoseWebDAVGroupsForDisplay(client, diagnosticRoute)
	err := live.ResolveWebDAVGroupConflict(snapshot.SyncDiagnosticRevision(), client, diagnosticRoute, preview, vault.GroupConflictKeepBoth)
	if !errors.Is(err, webdav.ErrConflict) {
		t.Errorf("ResolveWebDAVGroupConflict(stale WebDAV) = %v, want conflict", err)
	}
	cache, err := os.ReadFile(live.path)
	if err != nil || !bytes.Equal(cache, local) {
		t.Errorf("cache after rejected resolution changed or could not be read: %v", err)
	}
}
