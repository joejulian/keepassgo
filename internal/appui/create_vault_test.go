package appui

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestUICreateVaultUsesDefaultsAfterLeavingPreviousVault(t *testing.T) {
	paths := defaultStatePaths(t.TempDir())
	var manager session.Manager
	bellagio := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "Bellagio night shift"}
	nondefault := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}
	if _, err := manager.CreateLocal(bellagio, key, nondefault, false); err != nil {
		t.Fatal(err)
	}
	u := newUIWithState("desktop", &manager, paths)
	u.setSelectedVaultPath(bellagio)
	u.masterPassword.SetText(key.Password)
	if err := u.openVaultAction(); err != nil {
		t.Fatal(err)
	}
	if err := u.lockAction(); err != nil {
		t.Fatal(err)
	}
	gtx := layout.Context{Ops: new(op.Ops)}
	u.clearVaultSelection.Click()
	u.handleClearSelectionClicks(gtx)
	u.openSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	want := vault.SecuritySettings{Cipher: vault.CipherChaCha20, KDF: vault.KDFArgon2}
	if got := (vault.SecuritySettings{Cipher: u.settingsCipher.Text(), KDF: u.settingsKDF.Text()}); got != want {
		t.Fatalf("Settings in the new vault chooser = %+v, want %+v", got, want)
	}
	u.settingsCipher.SetText(nondefault.Cipher)
	u.settingsKDF.SetText(nondefault.KDF)
	u.closeSecuritySettings.Click()
	u.handleHeaderAndDialogClicks(gtx)
	mirageKey := vault.MasterKey{Password: "Mirage night shift"}
	u.masterPassword.SetText(mirageKey.Password)
	if err := u.createVaultAction(); err != nil {
		t.Fatal(err)
	}
	var reopened session.Manager
	if err := reopened.Open(u.selectedLocalVaultPath, mirageKey); err != nil {
		t.Fatal(err)
	}
	if got := reopened.SecuritySettings(); got != want {
		t.Errorf("reopened new vault settings = %+v, want chooser defaults %+v", got, want)
	}
}

func TestUICreateVaultAfterOpeningDifferentVault(t *testing.T) {
	for _, mode := range []string{"desktop", "phone", "tablet"} {
		t.Run(mode, func(t *testing.T) {
			paths := defaultStatePaths(t.TempDir())
			u := newUIWithSession(mode, &session.Manager{}, paths)
			keys := []string{"bellagio-night-shift", "mirage-night-shift", "mgm-night-shift"}
			u.masterPassword.SetText(keys[0])
			if err := u.createVaultAction(); err != nil {
				t.Fatalf("createVaultAction() on first use: %v", err)
			}
			if got := u.selectedLocalVaultPath; got != paths.DefaultSaveAsPath {
				t.Fatalf("first create selected %q, want %q", got, paths.DefaultSaveAsPath)
			}
			if err := u.state.CreateGroup("Bellagio Crew"); err != nil {
				t.Fatalf("CreateGroup(Bellagio Crew): %v", err)
			}
			original, err := os.ReadFile(paths.DefaultSaveAsPath)
			if err != nil {
				t.Fatal(err)
			}

			created := []string{paths.DefaultSaveAsPath}
			for _, password := range keys[1:] {
				if err := u.lockAction(); err != nil {
					t.Fatalf("lockAction() before switching vault: %v", err)
				}
				u.clearVaultSelection.Click()
				u.handleClearSelectionClicks(layout.Context{})
				u.masterPassword.SetText(password)
				if err := u.createVaultAction(); err != nil {
					t.Fatalf("createVaultAction() after Open Different Vault: %v", err)
				}
				path := u.selectedLocalVaultPath
				if path == "" || slices.Contains(created, path) {
					t.Fatalf("repeat create selected %q, want a new vault path", path)
				}
				created = append(created, path)
			}
			if err := u.state.CreateGroup("MGM Crew"); err != nil {
				t.Fatalf("CreateGroup(MGM Crew) in allocated vault: %v", err)
			}

			got, err := os.ReadFile(paths.DefaultSaveAsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, original) {
				t.Error("repeat create changed the original KDBX bytes")
			}
			if got := u.recentVaults; !slices.Equal(got, []string{created[2], created[1], created[0]}) {
				t.Errorf("recent vaults = %v, want all new and original paths in recency order", got)
			}
			for i, path := range created {
				var reopened session.Manager
				if err := reopened.Open(path, vault.MasterKey{Password: keys[i]}); err != nil {
					t.Fatalf("Open(%q) with its original key: %v", path, err)
				}
				state := appstate.State{Session: &reopened}
				groups, err := state.ChildGroups()
				if err != nil {
					t.Fatal(err)
				}
				if hasCrew := slices.Contains(groups, "Bellagio Crew"); hasCrew != (i == 0) {
					t.Errorf("ChildGroups() in %q = %v, want Bellagio Crew only in the original vault", path, groups)
				}
				if hasCrew := slices.Contains(groups, "MGM Crew"); hasCrew != (i == 2) {
					t.Errorf("ChildGroups() in %q = %v, want MGM Crew only in the most recent vault", path, groups)
				}
			}
		})
	}
}

func TestUICreateVaultCollisionDoesNotChangeSelectionOrSession(t *testing.T) {
	paths := defaultStatePaths(t.TempDir())
	if err := os.WriteFile(paths.DefaultSaveAsPath, []byte("Bellagio blueprints"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &session.Manager{}
	u := newUIWithSession("desktop", manager, paths)
	u.setSelectedVaultPath("mirage.kdbx")
	u.selectedVaultRemoteProfileID = "mirage-remote"
	u.saveAsPath.SetText(paths.DefaultSaveAsPath)
	u.masterPassword.SetText("bellagio-night-shift")

	if err := u.createVaultAction(); !errors.Is(err, os.ErrExist) {
		t.Errorf("createVaultAction() with occupied explicit path = %v, want file exists", err)
	}
	if manager.HasVault() || manager.HasSaveTarget() || u.state.Session != manager {
		t.Error("failed create activated a vault or changed the session")
	}
	if u.selectedLocalVaultPath != "mirage.kdbx" || u.selectedVaultRemoteProfileID != "mirage-remote" || len(u.recentVaults) != 0 {
		t.Error("failed create changed the selected vault, remote binding, or recent list")
	}
	if got, err := os.ReadFile(paths.DefaultSaveAsPath); err != nil || string(got) != "Bellagio blueprints" {
		t.Errorf("explicit destination after failed create: original bytes preserved = %v, read error = %v", string(got) == "Bellagio blueprints", err)
	}
}
