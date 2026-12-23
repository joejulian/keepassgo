package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestCreateLocalConcurrentSameDestination(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bellagio.kdbx")
	passwords := []string{"ocean-night-shift", "ryan-night-shift", "tarr-night-shift", "malloy-night-shift"}
	type result struct {
		manager *Manager
		key     vault.MasterKey
		path    string
		err     error
	}
	start := make(chan struct{})
	results := make(chan result)
	for _, password := range passwords {
		go func() {
			<-start
			key := vault.MasterKey{Password: password}
			var manager Manager
			created, err := manager.CreateLocal(path, key, vault.SecuritySettings{KDF: vault.KDFAES}, false)
			results <- result{manager: &manager, key: key, path: created, err: err}
		}()
	}
	close(start)

	var winners []result
	for range passwords {
		got := <-results
		switch {
		case got.err == nil:
			winners = append(winners, got)
		case !errors.Is(got.err, os.ErrExist):
			t.Errorf("CreateLocal(%q) error = %v, want success or file exists", path, got.err)
		case got.path != "" || got.manager.HasVault() || got.manager.HasSaveTarget():
			t.Error("CreateLocal() losing caller received a path or an active session")
		}
	}
	if len(winners) != 1 {
		t.Fatalf("CreateLocal(%q) succeeded %d times, want exactly one", path, len(winners))
	}
	winner := winners[0]
	if winner.path != path || !winner.manager.HasSaveTarget() {
		t.Errorf("CreateLocal(%q) winner path = %q, has save target = %v", path, winner.path, winner.manager.HasSaveTarget())
	}
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(image, winner.manager.EncodedBytes()) {
		t.Error("published KDBX bytes differ from the winner's image")
	}
	var reopened Manager
	if err := reopened.Open(path, winner.key); err != nil {
		t.Errorf("Open(%q) with the winner's key: %v", path, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Errorf("directory after concurrent CreateLocal has %d entries, want only %q", len(entries), filepath.Base(path))
	}
}

func TestCreateLocalPreservesSymlinkDestinations(t *testing.T) {
	dir := t.TempDir()
	const contents = "Bellagio blueprints"
	target := filepath.Join(dir, "bellagio.kdbx")
	if err := os.WriteFile(target, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "mirage.kdbx")
	for _, dst := range []string{target, missing} {
		t.Run(filepath.Base(dst), func(t *testing.T) {
			link := filepath.Join(dir, "link-to-"+filepath.Base(dst))
			if err := os.Symlink(dst, link); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink unavailable: %v", err)
				}
				t.Fatal(err)
			}
			var manager Manager
			key := vault.MasterKey{Password: "bellagio-night-shift"}
			settings := vault.SecuritySettings{KDF: vault.KDFAES}
			if _, err := manager.CreateLocal(link, key, settings, false); !errors.Is(err, os.ErrExist) {
				t.Errorf("CreateLocal(%q) = %v, want file exists", link, err)
			}
			if got, err := os.Readlink(link); err != nil || got != dst {
				t.Errorf("Readlink(%q) = %q, %v, want %q", link, got, err, dst)
			}
		})
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != contents {
		t.Errorf("symlink target bytes preserved = %v, read error = %v", string(got) == contents, err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Lstat(dangling symlink target) = %v, want not exist", err)
	}
}

func TestCreateLocalWriteFailurePreservesLockedVault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "bellagio-night-shift"}
	settings := vault.SecuritySettings{KDF: vault.KDFAES}
	var manager Manager
	if _, err := manager.CreateLocal(path, key, settings, false); err != nil {
		t.Fatal(err)
	}
	if err := manager.Lock(); err != nil {
		t.Fatal(err)
	}
	before := manager.EncodedBytes()

	blocked := filepath.Join(path, "mirage.kdbx")
	otherKey := vault.MasterKey{Password: "mirage-night-shift"}
	if _, err := manager.CreateLocal(blocked, otherKey, settings, true); err == nil {
		t.Errorf("CreateLocal(%q) succeeded with a file as parent, want failure", blocked)
	}
	if !manager.IsLocked() || manager.path != path || !bytes.Equal(manager.EncodedBytes(), before) {
		t.Error("CreateLocal() failure changed the locked vault or its save target")
	}
	if err := manager.Unlock(key); err != nil {
		t.Errorf("Unlock() with the original key after failed create: %v", err)
	}
}

func TestCreateLocalCollisionAfterStagingPreservesActiveVault(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, "bellagio.kdbx")
	destination := filepath.Join(dir, "mirage.kdbx")
	key := vault.MasterKey{Password: "bellagio-night-shift"}
	newKey := vault.MasterKey{Password: "mirage-night-shift"}
	settings := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	newSettings := vault.SecuritySettings{Cipher: vault.CipherChaCha20, KDF: vault.KDFAES}
	var manager Manager
	if _, err := manager.CreateLocal(active, key, settings, false); err != nil {
		t.Fatal(err)
	}
	original := manager.EncodedBytes()

	const competingFile = "Mirage blueprints"
	createCompetitorThenPublish := func(staged, candidate string) error {
		if candidate != destination {
			t.Fatalf("publish candidate = %q, want %q", candidate, destination)
		}
		if _, err := os.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Lstat(%q) before competing create = %v, want not exist", candidate, err)
		}
		var stagedVault Manager
		if err := stagedVault.Open(staged, newKey); err != nil {
			t.Fatalf("Open(staged vault) before publish: %v", err)
		}
		if err := os.WriteFile(candidate, []byte(competingFile), 0o600); err != nil {
			t.Fatal(err)
		}
		return publishStagedVault(staged, candidate)
	}
	path, err := manager.createLocal(destination, newKey, newSettings, false, createCompetitorThenPublish)
	if path != "" || !errors.Is(err, os.ErrExist) {
		t.Errorf("createLocal(%q) = %q, %v, want no path and file exists", destination, path, err)
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != competingFile {
		t.Errorf("competing destination bytes preserved = %v, read error = %v", string(got) == competingFile, err)
	}
	if manager.IsLocked() || manager.path != active || manager.SecuritySettings() != settings ||
		!bytes.Equal(manager.EncodedBytes(), original) || !bytes.Equal(manager.baseline, original) {
		t.Fatal("createLocal() collision changed the active vault, settings, or baseline")
	}
	if err := manager.Save(); err != nil {
		t.Fatalf("Save() after rejected create: %v", err)
	}
	var reopened Manager
	if err := reopened.Open(active, key); err != nil {
		t.Errorf("Open(%q) with the original key after rejected create: %v", active, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != filepath.Base(active) || entries[1].Name() != filepath.Base(destination) {
		t.Errorf("directory after rejected create has %d entries, want only the active and competing files", len(entries))
	}
}
