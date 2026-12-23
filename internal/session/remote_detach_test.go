package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"git.julianfamily.org/keepassgo/internal/filecommit"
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
	_, err := m.localRevision.replace(alias, []byte("Danny's replacement"), func(target string, content []byte) (string, error) {
		staged, err := stageVaultFile(target, content)
		if err == nil {
			retarget()
		}
		return staged, err
	}, filecommit.Replace)
	if !errors.Is(err, errLocalVaultRetargeted) {
		t.Errorf("replace(alias retargeted during staging) = %v, want retarget error", err)
	}
	checkBellagioDetachImages(t, image, original, other)
}

func TestRemoveRemoteBindingPreservesUnchangedAlias(t *testing.T) {
	var m Manager
	key, original := saveBellagioDetachVault(t, &m)
	image := m.EncodedBytes()
	alias, other, retarget := bellagioDetachAlias(t, original, image)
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
	detachedImage := m.EncodedBytes()
	retarget()
	if err := m.Save(); !errors.Is(err, errLocalVaultRetargeted) {
		t.Errorf("Save(retargeted Bellagio alias) = %v, want retarget error", err)
	}
	checkBellagioDetachImages(t, detachedImage, original)
	checkBellagioDetachImages(t, image, other)
}

func TestDetachedLocalWritesKeepAliasGuard(t *testing.T) {
	for name, write := range map[string]func(*Manager) error{
		"save":             (*Manager).Save,
		"security":         func(m *Manager) error { return m.ConfigureSecurityAndSave(m.SecuritySettings()) },
		"local sync":       (*Manager).Synchronize,
		"merged source":    func(m *Manager) error { return m.SynchronizeFromLocalBytes("crew.kdbx", m.EncodedBytes()) },
		"same target push": func(m *Manager) error { return m.SynchronizeToLocal(m.LocalVaultPath()) },
	} {
		t.Run(name, func(t *testing.T) {
			var m Manager
			key, original := saveBellagioDetachVault(t, &m)
			decoyImage := m.EncodedBytes()
			alias, other, retarget := bellagioDetachAlias(t, original, decoyImage)
			if err := m.Open(alias, key); err != nil {
				t.Fatal(err)
			}
			if err := m.RemoveRemoteBinding(alias, "bellagio", "rusty"); err != nil {
				t.Fatal(err)
			}
			if err := write(&m); err != nil {
				t.Fatalf("%s(stable Bellagio alias) = %v, want success", name, err)
			}
			image := m.EncodedBytes()
			retarget()
			if err := write(&m); !errors.Is(err, errLocalVaultRetargeted) {
				t.Errorf("%s(retargeted Bellagio alias) = %v, want retarget error", name, err)
			}
			if err := m.Save(); !errors.Is(err, errLocalVaultRetargeted) {
				t.Errorf("Save(after %s on retargeted Bellagio alias) = %v, want retarget error", name, err)
			}
			checkBellagioDetachImages(t, image, original)
			checkBellagioDetachImages(t, decoyImage, other)
		})
	}
}

func TestDetachedSaveAsAndPushKeepCapturedDestination(t *testing.T) {
	for _, change := range []string{"missing", "redirected"} {
		t.Run(change, func(t *testing.T) {
			var m Manager
			key, original := saveBellagioDetachVault(t, &m)
			otherImage := m.EncodedBytes()
			alias, other, _ := bellagioDetachAlias(t, original, otherImage)
			if err := m.Open(alias, key); err != nil {
				t.Fatal(err)
			}
			if err := m.RemoveRemoteBinding(alias, "bellagio", "rusty"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(original); err != nil {
				t.Fatal(err)
			}
			if change == "redirected" {
				if err := os.Symlink(other, original); err != nil {
					t.Fatal(err)
				}
			}
			before := m.EncodedBytes()
			for name, write := range map[string]func(string) error{
				"SaveAs": m.SaveAs, "SynchronizeToLocal": m.SynchronizeToLocal,
			} {
				err := write(original)
				if change == "missing" && !errors.Is(err, os.ErrNotExist) ||
					change == "redirected" && !errors.Is(err, errLocalVaultRetargeted) {
					t.Errorf("%s(%s Bellagio target) = %v, want changed-destination error", name, change, err)
				}
				if m.LocalVaultPath() != alias || !bytes.Equal(m.EncodedBytes(), before) {
					t.Errorf("%s(%s Bellagio target) changed the live session", name, change)
				}
			}
			if change == "missing" {
				if _, err := os.Lstat(original); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Bellagio target after refused writes: %v, want missing", err)
				}
			} else if target, err := os.Readlink(original); err != nil || target != other {
				t.Errorf("Bellagio redirect after refused writes = %q, %v, want unchanged", target, err)
			}
			checkBellagioDetachImages(t, otherImage, other)
		})
	}
}

func TestPreparedDetachedSyncAppliesVisibleReplacementDespiteDurabilityError(t *testing.T) {
	for _, mode := range []string{"unlocked", "quick-locked", "saved-WebDAV"} {
		t.Run(mode, func(t *testing.T) {
			var m Manager
			key, path := saveBellagioDetachVault(t, &m)
			if err := m.RemoveRemoteBinding(path, "bellagio", "rusty"); err != nil {
				t.Fatal(err)
			}
			before := m.EncodedBytes()
			snapshot := m.SnapshotForSynchronization()
			model := snapshot.model
			const wantTitle = "Rusty's service elevator plan"
			model.Entries[0].Title = wantTitle
			snapshot.Replace(model)

			syncFailure := errors.New("Bellagio directory sync failed")
			snapshot.publishDetachedVault = func(string, string) (bool, error) { return false, syncFailure }
			ready, err := PrepareSynchronization(snapshot)
			if ready.Ready() || !errors.Is(err, syncFailure) || errors.Is(err, ErrLocalVaultNotDurable) {
				t.Fatalf("PrepareSynchronization(Bellagio before publication) = ready %t, %v, want unready ordinary failure", ready.Ready(), err)
			}
			checkBellagioDetachImages(t, before, path)
			snapshot.publishDetachedVault = func(staged, dest string) (bool, error) {
				published, err := filecommit.Replace(staged, dest)
				if err != nil {
					return published, err
				}
				return published, syncFailure
			}
			if mode == "quick-locked" {
				if err := m.QuickLock(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "saved-WebDAV" {
				peer := &rehearsalMemoryPeer{image: before}
				ready, err = PrepareRemoteBindingSynchronization(snapshot, peer.client(), "crew.kdbx")
			} else {
				ready, err = PrepareSynchronization(snapshot)
			}
			if !ready.Ready() || !errors.Is(err, ErrLocalVaultNotDurable) || !errors.Is(err, syncFailure) {
				t.Fatalf("PrepareSynchronization(Bellagio after publication) = ready %t, %v, want ready durability warning", ready.Ready(), err)
			}
			if m.LocalDurabilityWarning() != "" {
				t.Error("preparation mutated the live Bellagio warning")
			}
			m.ApplyPreparedSynchronization(ready)
			if m.LocalDurabilityWarning() == "" {
				t.Error("applying visible Bellagio revision lost its durability warning")
			}
			if mode == "quick-locked" {
				if !m.IsLocked() || !m.QuickUnlockAvailable() {
					t.Fatal("applying visible Bellagio revision changed Quick Lock")
				}
				if err := m.QuickUnlock(); err != nil {
					t.Fatal(err)
				}
				if m.LocalDurabilityWarning() == "" {
					t.Error("QuickUnlock lost the Bellagio durability warning")
				}
			}
			checkBellagioDetachImages(t, m.EncodedBytes(), path)
			var reopened Manager
			if err := reopened.Open(path, key); err != nil {
				t.Fatal(err)
			}
			for _, current := range []*Manager{&m, &reopened} {
				entry, err := current.model.EntryByID("rusty")
				if err != nil || entry.Title != wantTitle {
					t.Errorf("Bellagio merged Rusty entry = %q, %v, want %q", entry.Title, err, wantTitle)
				}
			}
			m.publishDetachedVault = nil
			if err := m.Save(); err != nil || m.LocalDurabilityWarning() != "" {
				t.Errorf("Save(Bellagio retry) = %v, warning %q, want durable success", err, m.LocalDurabilityWarning())
			}
		})
	}
}

func TestApplyPreparedLocalSyncWhileQuickLockedKeepsDetachRevision(t *testing.T) {
	var m Manager
	_, path := saveBellagioDetachVault(t, &m)
	snapshot := m.SnapshotForSynchronization()
	model := snapshot.model
	model.Entries = []vault.Entry{{ID: "rusty", Title: "Rusty's new plan", Username: "Rusty"}}
	snapshot.Replace(model)
	if err := m.QuickLock(); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareSynchronization(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	m.ApplyPreparedSynchronization(prepared)
	if !m.IsLocked() || !m.QuickUnlockAvailable() {
		t.Fatal("ApplyPreparedSynchronization(Bellagio) did not preserve quick lock")
	}
	if err := m.QuickUnlock(); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveRemoteBinding(path, "bellagio", "rusty"); err != nil {
		t.Fatalf("RemoveRemoteBinding(Bellagio after quick unlock) = %v, want success", err)
	}
	entry, err := m.model.EntryByID("rusty")
	if err != nil || entry.Title != "Rusty's new plan" {
		t.Errorf("detached EntryByID(rusty) title = %q, err = %v; want synchronized plan", entry.Title, err)
	}
}

func TestNewVaultWritesFollowSymlinkBeforeParentTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX path traversal")
	}
	for _, operation := range []string{"save-as", "create", "import"} {
		t.Run(operation, func(t *testing.T) {
			var m Manager
			key, source := saveBellagioDetachVault(t, &m)
			intended := filepath.Join(filepath.Dir(source), "mirage.kdbx")
			crew := filepath.Join(filepath.Dir(source), "crew")
			if err := os.Mkdir(crew, 0o700); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			link := filepath.Join(dir, "service-elevator")
			if err := os.Symlink(crew, link); err != nil {
				t.Fatal(err)
			}
			input := link + "/../mirage.kdbx"
			decoy := filepath.Join(dir, "mirage.kdbx")
			image := m.EncodedBytes()
			if err := os.WriteFile(decoy, image, 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch operation {
			case "save-as":
				err = m.SaveAs(input)
			case "create":
				_, err = m.CreateLocal(input, key, m.SecuritySettings(), true)
			case "import":
				var stored string
				stored, err = StoreImportedVault(input, image)
				if err == nil && stored != intended {
					t.Errorf("StoreImportedVault(Mirage) = %q, want %q", stored, intended)
				}
				if err == nil {
					err = m.Open(stored, key)
				}
			}
			if err != nil {
				t.Fatalf("%s(Mirage) = %v, want success", operation, err)
			}
			if got := m.localRevision.target; got != intended {
				t.Errorf("%s(Mirage) recorded %q, want %q", operation, got, intended)
			}
			checkBellagioDetachImages(t, m.EncodedBytes(), intended)
			checkBellagioDetachImages(t, image, decoy)
		})
	}
}

func TestDetachReportsPublishedVaultWithFailedParentSync(t *testing.T) {
	var m Manager
	key, original := saveBellagioDetachVault(t, &m)
	before := m.EncodedBytes()
	alias, _, _ := bellagioDetachAlias(t, original, before)
	if err := m.Open(alias, key); err != nil {
		t.Fatal(err)
	}
	syncFailure := errors.New("Bellagio parent sync failed")
	settingsDurable := false
	published, err := m.removeRemoteBindingAfter(alias, "bellagio", "rusty", func(string) error {
		settingsDurable = true
		return nil
	}, func(staged, destination string) (bool, error) {
		if !settingsDurable {
			t.Fatal("vault publication began before settings were durable")
		}
		checkBellagioDetachImages(t, before, original)
		if err := os.Rename(staged, destination); err != nil {
			t.Fatal(err)
		}
		return true, syncFailure
	})
	if !published || !errors.Is(err, syncFailure) || m.IsRemote() || m.LocalVaultPath() != alias {
		t.Fatalf("detach after parent sync failure: published=%t, err=%v, remote=%t, path=%q; want visible local replacement with sync error", published, err, m.IsRemote(), m.LocalVaultPath())
	}
	if err := m.Save(); err != nil {
		t.Fatalf("Save(Bellagio after parent sync failure) = %v, want success", err)
	}
	var reopened Manager
	if err := reopened.Open(alias, key); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.model.RemoteProfileByID("bellagio"); !errors.Is(err, vault.ErrRemoteProfileNotFound) {
		t.Errorf("reopened Bellagio profile = %v, want removed", err)
	}
	if _, err := reopened.model.EntryByID("rusty"); err != nil {
		t.Errorf("reopened Rusty login = %v, want preserved", err)
	}
}

func TestDetachAndRepeatedSaveKeepPublishedIdentity(t *testing.T) {
	var m Manager
	key, path := saveBellagioDetachVault(t, &m)
	if err := m.RemoveRemoteBinding(path, "bellagio", "rusty"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Save(); err != nil {
			t.Fatalf("save the same vault after detach: %v", err)
		}
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.model.RemoteProfileByID("bellagio"); !errors.Is(err, vault.ErrRemoteProfileNotFound) {
		t.Errorf("reopened Bellagio profile = %v, want removed", err)
	}
}

func TestDetachFollowsIntermediateSymlinkBeforeParentTraversal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses POSIX path traversal")
	}
	var m Manager
	key, original := saveBellagioDetachVault(t, &m)
	dir := t.TempDir()
	sub := filepath.Join(filepath.Dir(original), "crew")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "service-elevator")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	image := m.EncodedBytes()
	decoy := filepath.Join(dir, filepath.Base(original))
	if err := os.WriteFile(decoy, image, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := link + "/../" + filepath.Base(original)
	if err := m.Open(alias, key); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveRemoteBinding(alias, "bellagio", "rusty"); err != nil {
		t.Fatal(err)
	}
	checkBellagioDetachImages(t, image, decoy)
	checkBellagioDetachImages(t, m.EncodedBytes(), original)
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
