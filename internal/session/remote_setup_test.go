package session

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

type setupRequestRecorder struct {
	peer  *rehearsalMemoryPeer
	calls []string
}

func (r *setupRequestRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls = append(r.calls, req.Method+" "+req.URL.Path)
	return r.peer.RoundTrip(req)
}

func TestSetupRemoteBindingRejectsIdenticalSymlinkRetarget(t *testing.T) {
	key := vault.MasterKey{Password: "Ocean's master plan"}
	for _, source := range []string{"prepared open", "save as"} {
		t.Run(source, func(t *testing.T) {
			dir := t.TempDir()
			bellagio := filepath.Join(dir, "Bellagio.kdbx")
			mirage := filepath.Join(dir, "Mirage.kdbx")
			link := filepath.Join(dir, "Ocean.kdbx")
			writeKDBXTestFile(t, bellagio, vault.Model{}, key)
			if err := os.Symlink(bellagio, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			var manager Manager
			var apply func()
			switch source {
			case "prepared open":
				prepared, err := PrepareLocalOpen(link, key)
				if err != nil {
					t.Fatal(err)
				}
				apply = func() { manager.ApplyPreparedLocalOpen(prepared) }
			case "save as":
				if err := manager.Open(bellagio, key); err != nil {
					t.Fatal(err)
				}
				if err := manager.SaveAs(link); err != nil {
					t.Fatal(err)
				}
				apply = func() {}
			}
			image, err := os.ReadFile(bellagio)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mirage, image, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(mirage, link); err != nil {
				t.Fatal(err)
			}
			apply()
			peer := &rehearsalMemoryPeer{image: image}
			trace := &setupRequestRecorder{peer: peer}
			client := peer.client()
			client.HTTPClient.Transport = trace
			err = manager.SetupRemoteBinding(link, client, "/Ocean.kdbx", func(*vault.Model) error { return nil })
			if !errors.Is(err, ErrUnverifiedLocalVault) {
				t.Errorf("SetupRemoteBinding(retargeted Ocean) = %v, want unverified local vault", err)
			}
			if len(trace.calls) != 0 {
				t.Errorf("SetupRemoteBinding(retargeted Ocean) sent %v, want no requests", trace.calls)
			}
		})
	}
}

func TestSetupRemoteBindingAdoptsRenamedCacheWhenDirectorySyncFails(t *testing.T) {
	const a, b = "/Bellagio.kdbx", "/Mirage.kdbx"
	path := filepath.Join(t.TempDir(), "Ocean.kdbx")
	key := vault.MasterKey{Password: "Ocean's master plan"}
	writeKDBXTestFile(t, path, vault.Model{}, key)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	peerA, peerB := &rehearsalMemoryPeer{image: before}, &rehearsalMemoryPeer{image: before}
	traceA, traceB := &setupRequestRecorder{peer: peerA}, &setupRequestRecorder{peer: peerB}
	clientA, clientB := peerA.client(), peerB.client()
	clientA.HTTPClient.Transport, clientB.HTTPClient.Transport = traceA, traceB
	var manager Manager
	if err := manager.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetupRemoteBinding(path, clientA, a, func(*vault.Model) error { return nil }); err != nil {
		t.Fatal(err)
	}
	cacheA := manager.localCacheRevision
	traceA.calls = nil
	configure := func(model *vault.Model) error {
		model.Entries = append(model.Entries, vault.Entry{Title: "Mirage plans"})
		return nil
	}
	syncErr := errors.New("Mirage directory sync failed")
	err = manager.setupRemoteBinding(path, clientB, b, configure, func(dir string) error {
		if dir != filepath.Dir(cacheA.target) {
			t.Errorf("sync directory = %q, want cache directory", dir)
		}
		image, err := os.ReadFile(cacheA.target)
		if err != nil || bytes.Equal(image, cacheA.image) {
			t.Errorf("read at directory sync error = %v, want the already replaced cache", err)
		}
		return syncErr
	})
	if !errors.Is(err, ErrRemoteSetupCacheDurability) || !errors.Is(err, syncErr) || errors.Is(err, ErrRemoteSetupCacheSave) {
		t.Errorf("SetupRemoteBinding(Mirage) = %v, want replaced with unverified durability", err)
	}
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	if manager.remotePath != b || manager.LocalVaultPath() != path || !bytes.Equal(image, manager.localCacheRevision.image) ||
		!bytes.Equal(peerB.image, manager.baseline) || len(model.Entries) != 1 || model.Entries[0].Title != "Mirage plans" {
		t.Error("SetupRemoteBinding(Mirage) did not adopt the renamed cache and actual remote revision")
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	saved, err := reopened.Current()
	if err != nil || len(saved.Entries) != 1 || saved.Entries[0].Title != "Mirage plans" {
		t.Errorf("reopen(Ocean cache) error = %v; want the committed Mirage plans", err)
	}
	if err := manager.SetupRemoteBinding(path, clientB, b, configure); !errors.Is(err, ErrRemoteSetupReopenRequired) {
		t.Errorf("SetupRemoteBinding(Mirage retry) = %v, want reopen required", err)
	}
	if len(traceA.calls) != 0 || !slices.Equal(traceB.calls, []string{"GET " + b, "PUT " + b}) {
		t.Errorf("setup and retry sent A=%v B=%v, want no A requests and one B GET/PUT", traceA.calls, traceB.calls)
	}
}
