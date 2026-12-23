package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

func TestRemoveRemoteBindingRejectsRetargetedAlias(t *testing.T) {
	for _, transition := range []string{"prepared-open", "local", "before-adoption", "after-adoption"} {
		t.Run(transition, func(t *testing.T) {
			var m Manager
			key, original := saveBellagioDetachVault(t, &m)
			image := m.EncodedBytes()
			alias, other, retarget := bellagioDetachAlias(t, original, image)
			prepared, err := PrepareLocalOpen(alias, key)
			if err != nil {
				t.Fatal(err)
			}
			if transition == "prepared-open" {
				retarget()
			}
			m.ApplyPreparedLocalOpen(prepared)
			if transition == "local" || transition == "before-adoption" {
				retarget()
			}
			if transition == "before-adoption" || transition == "after-adoption" {
				client := webdav.Client{BaseURL: "https://bellagio.example.invalid", Username: "Rusty"}
				m.lastRemotePush = &remotePushRevision{baseURL: client.BaseURL, path: "crew.kdbx", username: client.Username, image: image}
				if err := m.AdoptRemoteTarget(client, "crew.kdbx"); err != nil {
					t.Fatal(err)
				}
			}
			if transition == "after-adoption" {
				retarget()
			}
			wasRemote := m.IsRemote()
			if err := m.RemoveRemoteBinding(alias, "bellagio", "rusty"); !errors.Is(err, errLocalVaultRetargeted) {
				t.Errorf("RemoveRemoteBinding(retargeted alias, identical bytes) = %v, want retarget error", err)
			}
			if m.IsRemote() != wasRemote || m.LocalVaultPath() != alias {
				t.Error("failed detach changed the live session target")
			}
			if _, err := m.model.RemoteProfileByID("bellagio"); err != nil {
				t.Errorf("failed detach removed the live profile: %v", err)
			}
			checkBellagioDetachImages(t, image, original, other)
		})
	}
}

func TestLocalVaultReplacementRechecksAliasAfterStaging(t *testing.T) {
	var m Manager
	_, original := saveBellagioDetachVault(t, &m)
	image := m.EncodedBytes()
	alias, other, retarget := bellagioDetachAlias(t, original, image)
	err := m.localRevision.replaceWithStager(alias, []byte("Danny's replacement"), func(target string, content []byte) (string, error) {
		staged, err := stageVaultFile(target, content)
		if err == nil {
			retarget()
		}
		return staged, err
	})
	if !errors.Is(err, errLocalVaultRetargeted) {
		t.Errorf("replace(alias retargeted during staging) = %v, want retarget error", err)
	}
	checkBellagioDetachImages(t, image, original, other)
}

func TestRemoveRemoteBindingPreservesUnchangedAlias(t *testing.T) {
	var m Manager
	key, original := saveBellagioDetachVault(t, &m)
	image := m.EncodedBytes()
	alias, other, _ := bellagioDetachAlias(t, original, image)
	if err := m.Open(alias, key); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveRemoteBinding(alias, "bellagio", "rusty"); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(alias); target != original || err != nil || m.LocalVaultPath() != alias {
		t.Errorf("detach did not preserve original alias: target=%q, err=%v, local path=%q", target, err, m.LocalVaultPath())
	}
	var reopened Manager
	if err := reopened.Open(original, key); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.model.RemoteProfileByID("bellagio"); !errors.Is(err, vault.ErrRemoteProfileNotFound) {
		t.Errorf("reopened original profile lookup = %v, want missing", err)
	}
	checkBellagioDetachImages(t, image, other)
}

func TestRemoveRemoteBindingRejectsDuplicateProfileIDs(t *testing.T) {
	var m Manager
	_, original := saveBellagioDetachVault(t, &m)
	image := m.EncodedBytes()
	m.model.RemoteProfiles = append(m.model.RemoteProfiles, vault.RemoteProfile{ID: "bellagio", Name: "Terry's duplicate"})
	if err := m.RemoveRemoteBinding(original, "bellagio", "rusty"); !errors.Is(err, ErrRemoteProfileConflict) {
		t.Errorf("RemoveRemoteBinding(duplicate Bellagio) = %v, want profile conflict", err)
	}
	if len(m.model.RemoteProfiles) != 2 || m.model.RemoteProfiles[1].Name != "Terry's duplicate" {
		t.Error("failed detach changed the live profiles")
	}
	checkBellagioDetachImages(t, image, original)
}

func saveBellagioDetachVault(t *testing.T, m *Manager) (vault.MasterKey, string) {
	t.Helper()
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	err := m.Create(vault.Model{
		Entries: []vault.Entry{{ID: "rusty", Title: "Rusty", Username: "Rusty"}},
		RemoteProfiles: []vault.RemoteProfile{{
			ID: "bellagio", Name: "Bellagio", Backend: vault.RemoteBackendWebDAV,
			BaseURL: "https://bellagio.example.invalid/", Path: "/crew.kdbx",
		}},
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SaveAs(path); err != nil {
		t.Fatal(err)
	}
	return key, path
}

func bellagioDetachAlias(t *testing.T, original string, image []byte) (string, string, func()) {
	t.Helper()
	alias := filepath.Join(filepath.Dir(original), "crew.kdbx")
	other := filepath.Join(filepath.Dir(original), "mirage.kdbx")
	if err := os.WriteFile(other, image, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, alias); err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("cannot create symlink: %v", err)
		}
		t.Fatal(err)
	}
	return alias, other, func() {
		t.Helper()
		if err := os.Remove(alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, alias); err != nil {
			t.Fatal(err)
		}
	}
}

func checkBellagioDetachImages(t *testing.T, want []byte, paths ...string) {
	t.Helper()
	for _, path := range paths {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("detach changed %q or made it unreadable: %v", path, err)
		}
	}
}
