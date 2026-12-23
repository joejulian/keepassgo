package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSynchronizationCacheRejectsRetargetedPath(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "bellagio.kdbx")
	alias := filepath.Join(dir, "crew.kdbx")
	other := filepath.Join(dir, "mirage.kdbx")
	for _, path := range []string{original, other} {
		if err := os.WriteFile(path, []byte("Bellagio rehearsal"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s) = %v, want success", filepath.Base(path), err)
		}
	}
	if err := os.Symlink(original, alias); err != nil {
		t.Skipf("symlink support required: %v", err)
	}
	cache, err := captureSynchronizationCache(alias)
	if err != nil {
		t.Fatalf("captureSynchronizationCache(crew alias) = %v, want success", err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatalf("Remove(crew alias) = %v, want success", err)
	}
	if err := os.Symlink(other, alias); err != nil {
		t.Fatalf("Symlink(Mirage, crew alias) = %v, want success", err)
	}
	if err := cache.publish([]byte("Bellagio finale")); !errors.Is(err, ErrSynchronizationTargetChanged) {
		t.Errorf("publish(retargeted crew alias) = %v, want %v", err, ErrSynchronizationTargetChanged)
	}
	for _, path := range []string{original, other} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "Bellagio rehearsal" {
			t.Errorf("ReadFile(%s) = %q, %v, want unchanged rehearsal", filepath.Base(path), got, err)
		}
	}
}
