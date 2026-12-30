package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/passkey"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestManagerPasskeyEnrollmentAndFullUnlock(t *testing.T) {
	t.Parallel()

	manager := &Manager{}
	key := vault.MasterKey{
		Password:    "eleven-person-crew",
		KeyFileData: []byte("bellagio-blueprint-key-file"),
	}
	if err := manager.Create(vault.Model{Entries: []vault.Entry{{
		ID:       "vault-route",
		Title:    "Bellagio Vault Route",
		Password: "left-left-right",
		Path:     []string{"Ocean's Eleven"},
	}}}, key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	prfOutput := bytes.Repeat([]byte{0x11}, passkey.PRFOutputSize)
	enrollment := passkey.Enrollment{
		Label:        "Danny's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone-passkey"),
		PRFSalt:      bytes.Repeat([]byte{0x21}, passkey.PRFSaltSize),
	}
	if err := manager.EnrollPasskey(enrollment, prfOutput); err != nil {
		t.Fatalf("EnrollPasskey() error = %v", err)
	}
	worker := manager.SnapshotForSynchronization()
	workerKey := bytes.Clone(worker.config.PasskeyVaultKey)
	if err := manager.Lock(); err != nil {
		t.Fatalf("Lock() error = %v", err)
	}
	if !manager.IsLocked() {
		t.Fatal("IsLocked() = false after Lock()")
	}
	if manager.config != nil {
		t.Error("Lock() retained the decoded vault config in memory")
	}
	if !bytes.Equal(worker.config.PasskeyVaultKey, workerKey) {
		t.Error("locking the live session changed the key of an in-flight snapshot")
	}

	options, err := manager.PasskeyUnlockOptions()
	if err != nil {
		t.Fatalf("PasskeyUnlockOptions() error = %v", err)
	}
	if len(options) != 1 || options[0].Label != enrollment.Label {
		t.Errorf("PasskeyUnlockOptions() = %#v, want enrolled phone", options)
	}
	if err := manager.UnlockWithPasskey(enrollment.CredentialID, prfOutput); err != nil {
		t.Fatalf("UnlockWithPasskey() error = %v", err)
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current() after passkey unlock error = %v", err)
	}
	if len(model.Entries) != 1 || model.Entries[0].Title != "Bellagio Vault Route" {
		t.Errorf("Current() after passkey unlock = %#v, want Bellagio entry", model)
	}
	if len(manager.config.PasskeyVaultKey) != passkey.VaultKeySize {
		t.Fatal("passkey unlock did not restore the vault key from encrypted KDBX metadata")
	}
}

func TestManagerWrongPasskeyOutputLeavesVaultLocked(t *testing.T) {
	t.Parallel()

	manager := &Manager{}
	if err := manager.Create(vault.Model{}, vault.MasterKey{Password: "eleven-person-crew"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	enrollment := passkey.Enrollment{
		Label:        "Rusty's YubiKey",
		Kind:         passkey.KindSecurityKey,
		RPID:         "keepassgo.com",
		CredentialID: []byte("rusty-yubikey"),
		PRFSalt:      bytes.Repeat([]byte{0x31}, passkey.PRFSaltSize),
	}
	if err := manager.EnrollPasskey(enrollment, bytes.Repeat([]byte{0x41}, passkey.PRFOutputSize)); err != nil {
		t.Fatalf("EnrollPasskey() error = %v", err)
	}
	if err := manager.Lock(); err != nil {
		t.Fatalf("Lock() error = %v", err)
	}

	err := manager.UnlockWithPasskey(enrollment.CredentialID, bytes.Repeat([]byte{0x51}, passkey.PRFOutputSize))
	if !errors.Is(err, passkey.ErrUnlockFailed) {
		t.Errorf("UnlockWithPasskey(wrong PRF) error = %v, want ErrUnlockFailed", err)
	}
	if !manager.IsLocked() {
		t.Error("IsLocked() = false after rejected passkey output")
	}
}

func TestManagerRemovePasskeyDisablesLastAuthenticator(t *testing.T) {
	t.Parallel()

	manager := &Manager{}
	if err := manager.Create(vault.Model{}, vault.MasterKey{Password: "eleven-person-crew"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	enrollment := passkey.Enrollment{
		Label:        "Danny's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone"),
		PRFSalt:      bytes.Repeat([]byte{0x61}, passkey.PRFSaltSize),
	}
	if err := manager.EnrollPasskey(enrollment, bytes.Repeat([]byte{0x71}, passkey.PRFOutputSize)); err != nil {
		t.Fatalf("EnrollPasskey() error = %v", err)
	}
	if err := manager.RemovePasskey(enrollment.CredentialID); err != nil {
		t.Fatalf("RemovePasskey() error = %v", err)
	}
	if got := manager.PasskeyAuthenticators(); len(got) != 0 {
		t.Fatalf("PasskeyAuthenticators() after removal = %#v, want none", got)
	}
	if len(manager.config.PasskeyVaultKey) != 0 {
		t.Fatal("RemovePasskey() retained the passkey vault key")
	}
}

func TestPrepareLocalPasskeyOpenReadsOptionsAndUnlocksSavedVault(t *testing.T) {
	t.Parallel()

	manager := &Manager{}
	key := vault.MasterKey{Password: "eleven-person-crew", KeyFileData: []byte("casino-blueprint")}
	model := vault.Model{Entries: []vault.Entry{{
		ID:       "gaming-license",
		Title:    "Nevada Gaming License",
		Password: "approved",
	}}}
	if err := manager.Create(model, key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	enrollment := passkey.Enrollment{
		Label:        "Linus's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("linus-phone-credential"),
		PRFSalt:      bytes.Repeat([]byte{0x61}, passkey.PRFSaltSize),
	}
	prfOutput := bytes.Repeat([]byte{0x71}, passkey.PRFOutputSize)
	if err := manager.EnrollPasskey(enrollment, prfOutput); err != nil {
		t.Fatalf("EnrollPasskey() error = %v", err)
	}
	path := filepath.Join(t.TempDir(), "casino.kdbx")
	if err := manager.SaveAs(path); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}

	options, err := LocalPasskeyUnlockOptions(path)
	if err != nil {
		t.Fatalf("LocalPasskeyUnlockOptions() error = %v", err)
	}
	if len(options) != 1 || options[0].Label != enrollment.Label {
		t.Fatalf("LocalPasskeyUnlockOptions() = %#v, want Linus's phone", options)
	}
	var reopened Manager
	_, selection := reopened.PasswordUnlockSnapshot()
	prepared, err := PrepareLocalPasskeyOpen(path, enrollment.CredentialID, prfOutput)
	if err != nil {
		t.Fatalf("PrepareLocalPasskeyOpen() error = %v", err)
	}
	reopened.Detach()
	if err := reopened.ApplyPreparedLocalPasskeyOpen(selection, prepared); !errors.Is(err, ErrVaultSelectionChanged) {
		t.Errorf("ApplyPreparedLocalPasskeyOpen after selecting a different vault = %v, want ErrVaultSelectionChanged", err)
	}
	_, selection = reopened.PasswordUnlockSnapshot()
	if err := reopened.ApplyPreparedLocalPasskeyOpen(selection, prepared); err != nil {
		t.Fatalf("ApplyPreparedLocalPasskeyOpen() = %v", err)
	}
	got, err := reopened.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Title != model.Entries[0].Title {
		t.Fatalf("Current().Entries = %#v, want saved gaming license", got.Entries)
	}
}

func TestPasskeyMetadataSurvivesExternalReaderRoundTrip(t *testing.T) {
	t.Parallel()

	checks := []struct {
		name    string
		mode    string
		command string
	}{
		{name: "KeePass2Android", mode: "kp2a-roundtrip", command: os.Getenv("KEEPASSGO_KP2A_CHECK")},
		{name: "KeePass 2", mode: "keepass2-roundtrip", command: os.Getenv("KEEPASSGO_KEEPASS2_CHECK")},
	}
	if checks[0].command == "" && checks[1].command == "" {
		t.Skip("KeePass source interoperability readers are not configured")
	}

	manager := &Manager{}
	if err := manager.ConfigureSecurity(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}); err != nil {
		t.Fatalf("ConfigureSecurity(AES-KDF) error = %v", err)
	}
	password := "eleven-person-crew"
	if err := manager.Create(vault.Model{Entries: []vault.Entry{{
		ID:       "casino-blueprint",
		Title:    "Bellagio Blueprint",
		Password: "vault-route",
	}}}, vault.MasterKey{Password: password}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	prfOutput := bytes.Repeat([]byte{0x91}, passkey.PRFOutputSize)
	enrollment := passkey.Enrollment{
		Label:        "Danny's phone",
		Kind:         passkey.KindPlatform,
		RPID:         "keepassgo.com",
		CredentialID: []byte("danny-phone-roundtrip"),
		PRFSalt:      bytes.Repeat([]byte{0xa1}, passkey.PRFSaltSize),
	}
	if err := manager.EnrollPasskey(enrollment, prfOutput); err != nil {
		t.Fatalf("EnrollPasskey() error = %v", err)
	}
	basePath := filepath.Join(t.TempDir(), "passkey-source.kdbx")
	if err := manager.SaveAs(basePath); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}
	base, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatalf("ReadFile(base passkey KDBX) error = %v", err)
	}

	mono := os.Getenv("KEEPASSGO_MONO")
	if mono == "" {
		mono = "mono"
	}
	for _, check := range checks {
		check := check
		if check.command == "" {
			continue
		}
		t.Run(check.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "passkey-roundtrip.kdbx")
			if err := os.WriteFile(path, base, 0o600); err != nil {
				t.Fatalf("WriteFile(round-trip fixture) error = %v", err)
			}
			output, err := exec.Command(mono, check.command, check.mode, path, password).CombinedOutput()
			if err != nil {
				t.Fatalf("%s source round-trip failed: %v\n%s", check.name, err, output)
			}
			roundTripped, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile(round-tripped KDBX) error = %v", err)
			}
			gotKey, err := vault.UnlockMasterKeyWithPasskey(bytes.NewReader(roundTripped), enrollment.CredentialID, prfOutput)
			if err != nil {
				t.Fatalf("UnlockMasterKeyWithPasskey(after %s round-trip) error = %v", check.name, err)
			}
			if gotKey.Password != password {
				t.Fatalf("passkey-unwrapped password after %s round-trip = %q, want original", check.name, gotKey.Password)
			}
		})
	}
}

func TestCreateSaveAsLockAndUnlockRoundTripsVault(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	var sess Manager
	if err := sess.Create(model, key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "keepassgo.kdbx")
	if err := sess.SaveAs(path); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Stat(saved path) error = %v", err)
	}

	if err := sess.Lock(); err != nil {
		t.Fatalf("Lock() error = %v", err)
	}

	if _, err := sess.Current(); !errors.Is(err, ErrLocked) {
		t.Fatalf("Current() error = %v, want ErrLocked", err)
	}

	if err := sess.Unlock(key); err != nil {
		t.Fatalf("Unlock() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() after Unlock() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 || got[0].Title != "Vault Console" || got[0].Password != "token-1" {
		t.Fatalf("Current() entries = %#v, want persisted Vault Console entry", got)
	}
}

func TestQuickLockUnlockKeepsKeyOnlyUntilQuickUnlockCompletes(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "danny-ocean-bellagio", KeyFileData: []byte("eleven-crew-key-file")}
	model := vault.Model{Entries: []vault.Entry{{ID: "bellagio-entry", Title: "Bellagio Vault Console", Password: "rusty-ryan-night-shift-code"}}}
	var sess Manager
	if err := sess.Create(model, key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.QuickLock(); err != nil {
		t.Fatalf("QuickLock() error = %v", err)
	}
	if !sess.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = false, want true")
	}
	if err := sess.QuickUnlock(); err != nil {
		t.Fatalf("QuickUnlock() error = %v", err)
	}
	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	if got := current.Entries[0].Password; got != "rusty-ryan-night-shift-code" {
		t.Fatalf("Current().Entries[0].Password = %q, want Rusty Ryan's night-shift code", got)
	}
}

func TestQuickUnlockWithSuffixUsesFinalThreeCharacters(t *testing.T) {
	t.Parallel()

	var sess Manager
	if err := sess.Create(vault.Model{}, vault.MasterKey{Password: "danny-ocean-bellagio"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.QuickLock(); err != nil {
		t.Fatalf("QuickLock() error = %v", err)
	}
	if !sess.QuickUnlockSuffixAvailable() {
		t.Fatal("QuickUnlockSuffixAvailable() = false, want true")
	}
	if err := sess.QuickUnlockWithSuffix("gio"); err != nil {
		t.Fatalf("QuickUnlockWithSuffix(correct suffix) error = %v", err)
	}
	if sess.IsLocked() {
		t.Fatal("IsLocked() = true after correct quick-unlock suffix")
	}
}

func TestWrongQuickUnlockSuffixDestroysQuickUnlock(t *testing.T) {
	t.Parallel()

	var sess Manager
	if err := sess.Create(vault.Model{}, vault.MasterKey{Password: "danny-ocean-bellagio"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.QuickLock(); err != nil {
		t.Fatalf("QuickLock() error = %v", err)
	}
	if err := sess.QuickUnlockWithSuffix("yen"); !errors.Is(err, ErrQuickUnlockFailed) {
		t.Fatalf("QuickUnlockWithSuffix(wrong suffix) error = %v, want ErrQuickUnlockFailed", err)
	}
	if sess.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = true after wrong suffix, want false")
	}
	if err := sess.QuickUnlock(); !errors.Is(err, ErrQuickUnlockUnavailable) {
		t.Fatalf("QuickUnlock() after wrong suffix error = %v, want ErrQuickUnlockUnavailable", err)
	}
}

func TestExplicitLockDestroysQuickUnlock(t *testing.T) {
	t.Parallel()

	var sess Manager
	if err := sess.Create(vault.Model{}, vault.MasterKey{Password: "danny-ocean-bellagio"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.QuickLock(); err != nil {
		t.Fatalf("QuickLock() error = %v", err)
	}
	if err := sess.Lock(); err != nil {
		t.Fatalf("Lock() error = %v", err)
	}
	if sess.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = true after explicit Lock(), want false")
	}
}

func TestQuickUnlockSuffixRequiresThreePasswordCharacters(t *testing.T) {
	t.Parallel()

	var sess Manager
	if err := sess.Create(vault.Model{}, vault.MasterKey{Password: "11", KeyFileData: []byte("reuben-key-file")}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.QuickLock(); err != nil {
		t.Fatalf("QuickLock() error = %v", err)
	}
	if sess.QuickUnlockSuffixAvailable() {
		t.Fatal("QuickUnlockSuffixAvailable() = true for two-character password, want false")
	}
}

func TestOpenLoadsExistingKDBXFromDisk(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Surveillance Console",
				Username: "codex",
				Password: "token-2",
				URL:      "https://surveillance.crew.example.invalid",
				Path:     []string{"Root", "Home Assistant"},
			},
		},
	}

	path := filepath.Join(t.TempDir(), "existing.kdbx")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create(existing path) error = %v", err)
	}
	if err := vault.SaveKDBXWithKey(file, model, key); err != nil {
		file.Close()
		t.Fatalf("SaveKDBXWithKey() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close(existing path) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Home Assistant"})
	if len(got) != 1 || got[0].Password != "token-2" {
		t.Fatalf("Current() entries = %#v, want Home Assistant entry", got)
	}
}

func TestOpenPreservesValidKeePassRootNameWithoutWarning(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Surveillance Console",
				Username: "codex",
				Password: "token-2",
				URL:      "https://surveillance.crew.example.invalid",
				Path:     []string{"Root", "Home Assistant"},
			},
		},
		Groups: [][]string{
			{"Root"},
			{"Root", "Home Assistant"},
		},
	}

	path := filepath.Join(t.TempDir(), "oceans-eleven.kdbx")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create(legacy path) error = %v", err)
	}
	if err := vault.SaveKDBXWithKey(file, model, key); err != nil {
		file.Close()
		t.Fatalf("SaveKDBXWithKey() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close(legacy path) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	if got := current.EntriesInPath([]string{"keepass", "Home Assistant"}); len(got) != 1 || got[0].ID != "entry-1" {
		t.Fatalf("Current().EntriesInPath([keepass Home Assistant]) = %#v, want logical entry under the hidden app root", got)
	}
	if got := sess.ConsumeWarning(); got != "" {
		t.Errorf("ConsumeWarning() = %q, want no warning for a valid KeePass root", got)
	}
	if err := sess.Save(); err != nil {
		t.Fatalf("Save(valid KeePass-root vault) error = %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(saved valid KeePass-root vault) error = %v", err)
	}
	reopened, err := vault.LoadKDBXWithKey(bytes.NewReader(saved), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(saved valid KeePass-root vault) error = %v", err)
	}
	if reopened.RootGroupName != "Root" {
		t.Errorf("LoadKDBXWithKey(saved valid KeePass-root vault).RootGroupName = %q, want %q", reopened.RootGroupName, "Root")
	}
}

func TestOpenSavePreservesKeePassSpecialGroupNamesAndSubtrees(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	path := filepath.Join(t.TempDir(), "custom-special-groups.kdbx")
	original := customSpecialGroupVaultBytes(t, key.Password)
	originalDB := decodeSessionKDBX(t, original, key.Password)
	originalRoot := originalDB.Content.Root.Groups[0]
	originalTemplates := sessionChildGroupByName(t, originalRoot, "Blueprint Library")
	originalRecycleBin := sessionChildGroupByName(t, originalRoot, "Discarded Plans")
	originalColdStorage := sessionChildGroupByName(t, originalRecycleBin, "Cold Storage")
	originalUnusedRoutes := sessionChildGroupByName(t, originalRecycleBin, "Unused Routes")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatalf("WriteFile(custom special-group vault) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open(custom special-group vault) error = %v", err)
	}
	if got := sess.ConsumeWarning(); got != "" {
		t.Errorf("ConsumeWarning() = %q, want no migration warning for valid KeePass tree", got)
	}
	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	if got := len(current.Templates); got != 1 {
		t.Errorf("len(Current().Templates) = %d, want 1", got)
	}
	if got := len(current.RecycleBin); got != 1 {
		t.Errorf("len(Current().RecycleBin) = %d, want 1", got)
	}
	if err := sess.Save(); err != nil {
		t.Fatalf("Save(custom special-group vault) error = %v", err)
	}

	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(saved custom special-group vault) error = %v", err)
	}
	db := decodeSessionKDBX(t, saved, key.Password)
	if got := len(db.Content.Root.Groups); got != 1 {
		t.Fatalf("len(saved custom special-group vault.Root.Groups) = %d, want 1", got)
	}
	root := db.Content.Root.Groups[0]
	if root.Name != "Ocean's Eleven" {
		t.Errorf("saved root name = %q, want %q", root.Name, "Ocean's Eleven")
	}
	if !root.UUID.Compare(originalRoot.UUID) {
		t.Errorf("saved root UUID changed across open/save")
	}
	if got := len(root.Groups); got != 3 {
		t.Errorf("len(saved root.Groups) = %d, want 3 without reparented recycle-bin children", got)
	}
	templates := sessionChildGroupByName(t, root, "Blueprint Library")
	recycleBin := sessionChildGroupByName(t, root, "Discarded Plans")
	coldStorage := sessionChildGroupByName(t, recycleBin, "Cold Storage")
	unusedRoutes := sessionChildGroupByName(t, recycleBin, "Unused Routes")
	if !templates.UUID.Compare(originalTemplates.UUID) {
		t.Errorf("saved template group UUID changed across open/save")
	}
	if !recycleBin.UUID.Compare(originalRecycleBin.UUID) {
		t.Errorf("saved recycle-bin group UUID changed across open/save")
	}
	if !coldStorage.UUID.Compare(originalColdStorage.UUID) {
		t.Errorf("saved Cold Storage group UUID changed across open/save")
	}
	if !unusedRoutes.UUID.Compare(originalUnusedRoutes.UUID) {
		t.Errorf("saved empty Unused Routes group UUID changed across open/save")
	}
	if got, want := db.Content.Meta.EntryTemplatesGroup, sessionUUIDText(templates.UUID); got != want {
		t.Errorf("saved template group UUID metadata = %q, want %q", got, want)
	}
	if !db.Content.Meta.RecycleBinUUID.Compare(recycleBin.UUID) {
		t.Errorf("saved recycle-bin UUID metadata does not reference Discarded Plans")
	}
}

func TestOpenSynchronizePreservesCompleteKeePassTree(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	path := filepath.Join(t.TempDir(), "oceans-eleven.kdbx")
	if err := os.WriteFile(path, customSpecialGroupVaultBytes(t, key.Password), 0o600); err != nil {
		t.Fatalf("WriteFile(KeePass-compatible vault) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open(KeePass-compatible vault) error = %v", err)
	}
	if err := sess.Synchronize(); err != nil {
		t.Fatalf("Synchronize(KeePass-compatible vault) error = %v", err)
	}

	synchronized, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(synchronized KeePass-compatible vault) error = %v", err)
	}
	db := decodeSessionKDBX(t, synchronized, key.Password)
	if got := len(db.Content.Root.Groups); got != 1 {
		t.Fatalf("len(synchronized vault.Root.Groups) = %d, want 1", got)
	}
	root := db.Content.Root.Groups[0]
	if got := root.Name; got != "Ocean's Eleven" {
		t.Errorf("synchronized vault root name = %q, want %q", got, "Ocean's Eleven")
	}
	crew := sessionChildGroupByName(t, root, "Crew")
	if got := len(crew.Entries); got != 1 {
		t.Errorf("len(synchronized vault Crew.Entries) = %d, want 1", got)
	}
	recycleBin := sessionChildGroupByName(t, root, "Discarded Plans")
	if !db.Content.Meta.RecycleBinUUID.Compare(recycleBin.UUID) {
		t.Errorf("synchronized vault recycle-bin metadata does not reference Discarded Plans")
	}
}

func TestOpenSynchronizeToNewLocalPreservesCompleteKeePassTree(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "oceans-eleven.kdbx")
	targetPath := filepath.Join(dir, "bellagio-synced-copy.kdbx")
	if err := os.WriteFile(sourcePath, customSpecialGroupVaultBytes(t, key.Password), 0o600); err != nil {
		t.Fatalf("WriteFile(KeePass-compatible source vault) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(sourcePath, key); err != nil {
		t.Fatalf("Open(KeePass-compatible source vault) error = %v", err)
	}
	if err := sess.SynchronizeToLocal(targetPath); err != nil {
		t.Fatalf("SynchronizeToLocal(new copy) error = %v", err)
	}

	synchronized, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("ReadFile(synchronized copy) error = %v", err)
	}
	db := decodeSessionKDBX(t, synchronized, key.Password)
	if got := len(db.Content.Root.Groups); got != 1 {
		t.Fatalf("len(synchronized copy.Root.Groups) = %d, want 1", got)
	}
	root := db.Content.Root.Groups[0]
	crew := sessionChildGroupByName(t, root, "Crew")
	if got := len(crew.Entries); got != 1 {
		t.Errorf("len(synchronized copy Crew.Entries) = %d, want 1", got)
	}
	recycleBin := sessionChildGroupByName(t, root, "Discarded Plans")
	if !db.Content.Meta.RecycleBinUUID.Compare(recycleBin.UUID) {
		t.Errorf("synchronized copy recycle-bin metadata does not reference Discarded Plans")
	}
}

func TestOpenSynchronizeRecoversVaultWhoseRootIsMarkedAsRecycleBin(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	path := filepath.Join(t.TempDir(), "oceans-eleven.kdbx")
	if err := os.WriteFile(path, rootMarkedAsRecycleBinVaultBytes(t, key.Password), 0o600); err != nil {
		t.Fatalf("WriteFile(root-marked-as-recycle vault) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open(root-marked-as-recycle vault) error = %v", err)
	}
	if got := sess.ConsumeWarning(); !strings.Contains(got, "Automatically repaired") {
		t.Errorf("ConsumeWarning() = %q, want automatic invalid recycle-root repair notice", got)
	}
	repairedOnOpen, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(root-marked-as-recycle vault after Open) error = %v", err)
	}
	repairedDB := decodeSessionKDBX(t, repairedOnOpen, key.Password)
	repairedRoot := repairedDB.Content.Root.Groups[0]
	if got := len(sessionChildGroupByName(t, repairedRoot, "Crew").Entries); got != 1 {
		t.Errorf("len(vault repaired on open Crew.Entries) = %d, want 1", got)
	}
	if err := sess.Synchronize(); err != nil {
		t.Fatalf("Synchronize(root-marked-as-recycle vault) error = %v", err)
	}

	synchronized, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(synchronized root-marked-as-recycle vault) error = %v", err)
	}
	db := decodeSessionKDBX(t, synchronized, key.Password)
	if got := len(db.Content.Root.Groups); got != 1 {
		t.Fatalf("len(recovered vault.Root.Groups) = %d, want 1", got)
	}
	root := db.Content.Root.Groups[0]
	crew := sessionChildGroupByName(t, root, "Crew")
	if got := len(crew.Entries); got != 1 {
		t.Errorf("len(recovered vault Crew.Entries) = %d, want 1", got)
	}
}

func TestOpenRemoteAutomaticallyRepairsDuplicateRootRecycleBinContainer(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	stored := rootMarkedAsRecycleBinVaultBytes(t, key.Password)
	putCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"bellagio-broken-v1"`)
			_, _ = w.Write(stored)
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != `"bellagio-broken-v1"` {
				t.Errorf("OpenRemote repair If-Match = %q, want %q", got, `"bellagio-broken-v1"`)
			}
			var err error
			stored, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll(OpenRemote repair body) error = %v", err)
			}
			putCalls++
			w.Header().Set("ETag", `"bellagio-repaired-v2"`)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("OpenRemote repair method = %s, want GET or PUT", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.OpenRemote(webdav.Client{BaseURL: server.URL}, "vaults/oceans.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(duplicate-root recycle wrapper) error = %v", err)
	}
	if putCalls != 1 {
		t.Errorf("OpenRemote duplicate-root repair PUT calls = %d, want 1", putCalls)
	}
	if got := sess.ConsumeWarning(); !strings.Contains(got, "Automatically repaired") {
		t.Errorf("ConsumeWarning() = %q, want automatic invalid recycle-root repair notice", got)
	}
	db := decodeSessionKDBX(t, stored, key.Password)
	root := db.Content.Root.Groups[0]
	if got := len(sessionChildGroupByName(t, root, "Crew").Entries); got != 1 {
		t.Errorf("len(remote vault repaired on open Crew.Entries) = %d, want 1", got)
	}
}

func TestOpenAutomaticallyMigratesLegacyKeePassGOMultiRootVault(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	path := filepath.Join(t.TempDir(), "legacy-keepassgo.kdbx")
	if err := os.WriteFile(path, legacyKeePassGOVaultBytes(t, key.Password), 0o600); err != nil {
		t.Fatalf("WriteFile(legacy KeePassGO vault) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open(legacy KeePassGO vault) error = %v", err)
	}
	if got := sess.ConsumeWarning(); !strings.Contains(got, "Automatically migrated") {
		t.Errorf("ConsumeWarning() = %q, want automatic migration notice", got)
	}
	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	if got := current.EntriesInPath([]string{"keepass", "Crew"}); len(got) != 1 || got[0].Title != "Danny Ocean" {
		t.Errorf("Current().EntriesInPath([keepass Crew]) = %#v, want Danny Ocean", got)
	}
	if got := len(current.Templates); got != 1 {
		t.Errorf("len(Current().Templates) = %d, want 1", got)
	}
	if got := len(current.RecycleBin); got != 1 {
		t.Errorf("len(Current().RecycleBin) = %d, want 1", got)
	}

	migrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(migrated KeePassGO vault) error = %v", err)
	}
	db := decodeSessionKDBX(t, migrated, key.Password)
	if got := len(db.Content.Root.Groups); got != 1 {
		t.Fatalf("len(migrated KeePassGO vault.Root.Groups) = %d, want 1", got)
	}
	if got := db.Content.Root.Groups[0].Name; got != "keepass" {
		t.Errorf("migrated KeePassGO root name = %q, want %q", got, "keepass")
	}

	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatalf("Open(migrated KeePassGO vault) error = %v", err)
	}
	current, err = reopened.Current()
	if err != nil {
		t.Fatalf("Current() after reopening migrated vault: %v", err)
	}
	if got := len(current.Templates); got != 1 {
		t.Fatalf("len(Current().Templates) after reopening migrated vault = %d, want 1", got)
	}
	if got := current.Templates[0].Title; got != "Bellagio Blueprint" {
		t.Errorf("Current().Templates[0].Title after reopening migrated vault = %q, want %q", got, "Bellagio Blueprint")
	}
}

func TestOpenRemoteAutomaticallyMigratesLegacyKeePassGOMultiRootVault(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	stored := legacyKeePassGOVaultBytes(t, key.Password)
	putCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"legacy-v1"`)
			_, _ = w.Write(stored)
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != `"legacy-v1"` {
				t.Errorf("OpenRemote migration If-Match = %q, want %q", got, `"legacy-v1"`)
			}
			var err error
			stored, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll(OpenRemote migration body) error = %v", err)
			}
			putCalls++
			w.Header().Set("ETag", `"migrated-v2"`)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("OpenRemote migration method = %s, want GET or PUT", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.OpenRemote(webdav.Client{BaseURL: server.URL}, "vaults/oceans.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(legacy KeePassGO vault) error = %v", err)
	}
	if putCalls != 1 {
		t.Errorf("OpenRemote legacy migration PUT calls = %d, want 1", putCalls)
	}
	if got := len(decodeSessionKDBX(t, stored, key.Password).Content.Root.Groups); got != 1 {
		t.Errorf("len(migrated remote vault.Root.Groups) = %d, want 1", got)
	}
}

func TestOpenRemoteKeepsLegacyVaultUsableWhenAutomaticMigrationConflicts(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	legacy := legacyKeePassGOVaultBytes(t, key.Password)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"legacy-v1"`)
			_, _ = w.Write(legacy)
		case http.MethodPut:
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.OpenRemote(webdav.Client{BaseURL: server.URL}, "vaults/oceans.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(legacy vault with migration conflict) error = %v, want usable vault", err)
	}
	if got := sess.ConsumeWarning(); !strings.Contains(got, "could not be saved") {
		t.Errorf("ConsumeWarning() = %q, want deferred migration warning", got)
	}
	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() after migration conflict error = %v", err)
	}
	if got := current.EntriesInPath([]string{"keepass", "Crew"}); len(got) != 1 || got[0].Title != "Danny Ocean" {
		t.Errorf("Current().EntriesInPath([keepass Crew]) after migration conflict = %#v, want Danny Ocean", got)
	}
}

func TestSavePersistsEditsBackToCurrentPath(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	path := filepath.Join(t.TempDir(), "editable.kdbx")

	var sess Manager
	if err := sess.Create(model, key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.SaveAs(path); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}

	updated := model
	updated.UpsertEntry(vault.Entry{
		ID:       "entry-1",
		Title:    "Vault Console",
		Username: "dannyocean",
		Password: "token-2",
		URL:      "https://vault.crew.example.invalid",
		Path:     []string{"Root", "Internet"},
	})
	sess.Replace(updated)

	if err := sess.Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	reopened, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open(saved path) error = %v", err)
	}
	defer reopened.Close()

	loaded, err := vault.LoadKDBXWithKey(reopened, key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey() error = %v", err)
	}

	got := loaded.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 || got[0].Password != "token-2" {
		t.Fatalf("loaded entries = %#v, want updated password token-2", got)
	}
}

func TestSaveReparentsMixedPathsUnderSingleVaultRoot(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	path := filepath.Join(t.TempDir(), "hidden-root.kdbx")

	var initial bytes.Buffer
	if err := vault.SaveKDBX(&initial, vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"keepass", "Crew", "Internet"},
			},
			{
				ID:       "entry-2",
				Title:    "Mail",
				Username: "dannyocean",
				Password: "token-2",
				URL:      "https://dispatch.crew.example.invalid",
				Path:     []string{"keepass", "Crew", "eMail"},
			},
		},
	}, key.Password); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}
	if err := os.WriteFile(path, initial.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile(hidden-root.kdbx) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	current.Entries[0].Path = []string{"Crew", "Internet"}
	current.Groups = append(current.Groups, []string{"Crew"}, []string{"Crew", "Internet"}, []string{"Crew", "eMail"})
	sess.Replace(current)

	if err := sess.Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	reopened, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open(saved path) error = %v", err)
	}
	defer reopened.Close()

	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	if err := gokeepasslib.NewDecoder(reopened).Decode(db); err != nil {
		t.Fatalf("Decode(saved path) error = %v", err)
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		t.Fatalf("UnlockProtectedEntries() error = %v", err)
	}

	if len(db.Content.Root.Groups) != 1 || db.Content.Root.Groups[0].Name != "keepass" {
		t.Fatalf("top-level groups = %#v, want single keepass root", db.Content.Root.Groups)
	}
	rootGroups := db.Content.Root.Groups[0].Groups
	if len(rootGroups) != 1 || rootGroups[0].Name != "Crew" {
		t.Fatalf("keepass child groups = %#v, want single Crew group", rootGroups)
	}
}

func TestSaveWithoutPathFails(t *testing.T) {
	t.Parallel()

	var sess Manager
	if err := sess.Create(vault.Model{}, vault.MasterKey{Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	err := sess.Save()
	if !errors.Is(err, ErrNoPath) {
		t.Fatalf("Save() error = %v, want ErrNoPath", err)
	}
}

func TestOpenRemoteLoadsExistingKDBXFromWebDAV(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithKey(&encoded, model, key); err != nil {
		t.Fatalf("SaveKDBXWithKey() error = %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/vaults/main.kdbx" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}

		w.Header().Set("ETag", "\"v1\"")
		_, _ = w.Write(encoded.Bytes())
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}

	var sess Manager
	if err := sess.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("OpenRemote() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 || got[0].Password != "token-1" {
		t.Fatalf("Current() entries = %#v, want Vault Console entry from remote vault", got)
	}
}

func TestSaveRemotePersistsEditsBackToWebDAV(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Surveillance Console",
				Username: "codex",
				Password: "token-1",
				URL:      "https://surveillance.crew.example.invalid",
				Path:     []string{"Root", "Home Assistant"},
			},
		},
	}

	var (
		savedETag  string
		savedBytes []byte
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			var encoded bytes.Buffer
			if err := vault.SaveKDBXWithKey(&encoded, model, key); err != nil {
				t.Fatalf("SaveKDBXWithKey() error = %v", err)
			}
			w.Header().Set("ETag", "\"v1\"")
			_, _ = w.Write(encoded.Bytes())
		case http.MethodPut:
			savedETag = r.Header.Get("If-Match")
			var err error
			savedBytes, err = io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("ReadAll(PUT body) error = %v", err)
			}
			w.Header().Set("ETag", "\"v2\"")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}

	var sess Manager
	if err := sess.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("OpenRemote() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	current.UpsertEntry(vault.Entry{
		ID:       "entry-1",
		Title:    "Surveillance Console",
		Username: "codex",
		Password: "token-2",
		URL:      "https://surveillance.crew.example.invalid",
		Path:     []string{"Root", "Home Assistant"},
	})
	sess.Replace(current)

	if err := sess.SaveRemote(); err != nil {
		t.Fatalf("SaveRemote() error = %v", err)
	}

	if savedETag != "\"v1\"" {
		t.Fatalf("If-Match header = %q, want %q", savedETag, "\"v1\"")
	}

	loaded, err := vault.LoadKDBXWithKey(bytes.NewReader(savedBytes), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(savedBytes) error = %v", err)
	}

	got := loaded.EntriesInPath([]string{"Root", "Home Assistant"})
	if len(got) != 1 || got[0].Password != "token-2" {
		t.Fatalf("loaded remote entries = %#v, want updated token-2 entry", got)
	}
}

func TestSaveUsesRemoteTargetWhenVaultWasOpenedFromWebDAV(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	var putCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			var encoded bytes.Buffer
			if err := vault.SaveKDBXWithKey(&encoded, model, key); err != nil {
				t.Fatalf("SaveKDBXWithKey() error = %v", err)
			}
			w.Header().Set("ETag", "\"v1\"")
			_, _ = w.Write(encoded.Bytes())
		case http.MethodPut:
			putCount++
			w.Header().Set("ETag", "\"v2\"")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}

	var sess Manager
	if err := sess.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("OpenRemote() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	current.UpsertEntry(vault.Entry{
		ID:       "entry-1",
		Title:    "Vault Console",
		Username: "dannyocean",
		Password: "token-2",
		URL:      "https://vault.crew.example.invalid",
		Path:     []string{"Root", "Internet"},
	})
	sess.Replace(current)

	if err := sess.Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	if putCount != 1 {
		t.Fatalf("remote PUT count = %d, want 1", putCount)
	}
}

func TestChangeMasterKeyReencryptsSavedAndQuickLockedVault(t *testing.T) {
	t.Parallel()

	originalKey := vault.MasterKey{Password: "old-password"}
	updatedKey := vault.MasterKey{
		Password:    "new-password",
		KeyFileData: []byte("updated-key-file"),
	}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	path := filepath.Join(t.TempDir(), "keepassgo.kdbx")

	var sess Manager
	if err := sess.Create(model, originalKey); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.SaveAs(path); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}
	if err := sess.QuickLock(); err != nil {
		t.Fatalf("QuickLock() error = %v", err)
	}
	if err := sess.ChangeMasterKey(updatedKey); err != nil {
		t.Fatalf("ChangeMasterKey() error = %v", err)
	}
	if sess.QuickUnlockAvailable() {
		t.Fatal("QuickUnlockAvailable() = true after ChangeMasterKey(), want false")
	}
	if err := sess.Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	if err := sess.Unlock(updatedKey); err != nil {
		t.Fatalf("Unlock(updatedKey) error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 || got[0].Title != "Vault Console" {
		t.Fatalf("Current() entries = %#v, want Vault Console entry after ChangeMasterKey", got)
	}

	var reopened Manager
	if err := reopened.Open(path, updatedKey); err != nil {
		t.Fatalf("Open(updatedKey) error = %v", err)
	}
	if err := reopened.Open(path, originalKey); !errors.Is(err, vault.ErrInvalidMasterKey) {
		t.Fatalf("Open(originalKey) error = %v, want ErrInvalidMasterKey", err)
	}
}

func TestSavePreservesOpenedKDBXSecuritySettings(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	db.Content.Root.Groups = []gokeepasslib.Group{
		{
			Name: "Root",
			Entries: []gokeepasslib.Entry{
				{
					UUID: gokeepasslib.NewUUID(),
					Values: []gokeepasslib.ValueData{
						{Key: "Title", Value: gokeepasslib.V{Content: "Vault Console"}},
						{Key: "UserName", Value: gokeepasslib.V{Content: "dannyocean"}},
						{Key: "Password", Value: gokeepasslib.V{Content: "token-1", Protected: w.NewBoolWrapper(true)}},
						{Key: "URL", Value: gokeepasslib.V{Content: "https://vault.crew.example.invalid"}},
					},
				},
			},
		},
	}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries() error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "kdbx4.kdbx")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create(path) error = %v", err)
	}
	if err := gokeepasslib.NewEncoder(file).Encode(db); err != nil {
		file.Close()
		t.Fatalf("Encode() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close(path) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(path, key); err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	current.UpsertEntry(vault.Entry{
		ID:       current.Entries[0].ID,
		Title:    "Vault Console",
		Username: "dannyocean",
		Password: "token-2",
		URL:      "https://vault.crew.example.invalid",
		Path:     current.Entries[0].Path,
	})
	sess.Replace(current)

	if err := sess.Save(); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	saved, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open(saved path) error = %v", err)
	}
	defer saved.Close()

	reloaded := gokeepasslib.NewDatabase()
	reloaded.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	if err := gokeepasslib.NewDecoder(saved).Decode(reloaded); err != nil {
		t.Fatalf("Decode(saved path) error = %v", err)
	}

	if !reloaded.Header.IsKdbx4() {
		t.Fatal("saved header is not KDBX4, want preserved KDBX4 format")
	}
	if !bytes.Equal(reloaded.Header.FileHeaders.CipherID, db.Header.FileHeaders.CipherID) {
		t.Fatalf("saved cipher = %x, want %x", reloaded.Header.FileHeaders.CipherID, db.Header.FileHeaders.CipherID)
	}
	if !bytes.Equal(reloaded.Header.FileHeaders.KdfParameters.UUID, db.Header.FileHeaders.KdfParameters.UUID) {
		t.Fatalf("saved KDF UUID = %x, want %x", reloaded.Header.FileHeaders.KdfParameters.UUID, db.Header.FileHeaders.KdfParameters.UUID)
	}
}

func TestRemoteSaveAndReopenPreservesCrossFeatureState(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-2",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
				Attachments: map[string][]byte{
					"token.txt": []byte("secret attachment contents"),
				},
				History: []vault.Entry{
					{
						ID:       "entry-1-history-1",
						Title:    "Vault Console",
						Username: "dannyocean",
						Password: "token-1",
						URL:      "https://vault.crew.example.invalid",
						Path:     []string{"Root", "Internet"},
					},
				},
			},
		},
		Templates: []vault.Entry{
			{
				ID:       "tpl-1",
				Title:    "Website Login",
				Username: "template-user",
				Password: "template-password",
				Path:     []string{"Templates", "Web"},
			},
		},
		RecycleBin: []vault.Entry{
			{
				ID:       "deleted-1",
				Title:    "Retired Entry",
				Username: "archived-user",
				Password: "retired-token",
				Path:     []string{"Root", "Archive"},
			},
		},
		Groups: [][]string{
			{"Root", "Archive"},
			{"Root", "Empty Group"},
			{"Templates", "Web"},
		},
	}

	var remoteBytes bytes.Buffer
	if err := vault.SaveKDBXWithKey(&remoteBytes, model, key); err != nil {
		t.Fatalf("SaveKDBXWithKey(seed remote) error = %v", err)
	}

	etag := "\"v1\""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes.Bytes())
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != etag {
				t.Fatalf("If-Match header = %q, want %q", got, etag)
			}

			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("ReadAll(PUT body) error = %v", err)
			}

			remoteBytes.Reset()
			if _, err := remoteBytes.Write(payload); err != nil {
				t.Fatalf("Write(remoteBytes) error = %v", err)
			}

			etag = "\"v2\""
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}

	var sess Manager
	if err := sess.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("OpenRemote() error = %v", err)
	}
	if err := sess.SaveRemote(); err != nil {
		t.Fatalf("SaveRemote() error = %v", err)
	}

	var reopened Manager
	if err := reopened.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("reopen OpenRemote() error = %v", err)
	}

	current, err := reopened.Current()
	if err != nil {
		t.Fatalf("Current() after reopen error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) after reopen = %d, want 1", len(got))
	}
	if got[0].ID != "entry-1" {
		t.Fatalf("entry ID after remote reopen = %q, want %q", got[0].ID, "entry-1")
	}
	if len(got[0].History) != 1 || got[0].History[0].ID != "entry-1-history-1" {
		t.Fatalf("History after remote reopen = %#v, want stable history ID entry-1-history-1", got[0].History)
	}
	if string(got[0].Attachments["token.txt"]) != "secret attachment contents" {
		t.Fatalf("attachment after remote reopen = %q, want %q", string(got[0].Attachments["token.txt"]), "secret attachment contents")
	}
	if len(current.Templates) != 1 || current.Templates[0].Path[1] != "Web" {
		t.Fatalf("Templates after remote reopen = %#v, want Website Login in Templates/Web", current.Templates)
	}
	if len(current.RecycleBin) != 1 || current.RecycleBin[0].Path[1] != "Archive" {
		t.Fatalf("RecycleBin after remote reopen = %#v, want retired entry in Root/Archive", current.RecycleBin)
	}
}

func TestConfigureSecurityAppliesToCreatedVaultAndPersists(t *testing.T) {
	t.Parallel()

	var sess Manager
	if err := sess.ConfigureSecurity(vault.SecuritySettings{
		Cipher: vault.CipherAES256,
		KDF:    vault.KDFAES,
	}); err != nil {
		t.Fatalf("ConfigureSecurity() error = %v", err)
	}
	if err := sess.Create(vault.Model{}, vault.MasterKey{Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "secure.kdbx")
	if err := sess.SaveAs(path); err != nil {
		t.Fatalf("SaveAs() error = %v", err)
	}

	var reopened Manager
	if err := reopened.Open(path, vault.MasterKey{Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	got := reopened.SecuritySettings()
	if got.Cipher != vault.CipherAES256 || got.KDF != vault.KDFAES {
		t.Fatalf("SecuritySettings() = %#v, want aes256/aes-kdf", got)
	}
}

func TestSynchronizeRemotePreservesOverwrittenRemoteVariantInHistory(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	model := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	var remoteBytes bytes.Buffer
	if err := vault.SaveKDBXWithKey(&remoteBytes, model, key); err != nil {
		t.Fatalf("SaveKDBXWithKey(seed remote) error = %v", err)
	}

	etag := "\"v1\""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes.Bytes())
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != etag {
				t.Fatalf("If-Match header = %q, want %q", got, etag)
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("ReadAll(PUT body) error = %v", err)
			}
			remoteBytes.Reset()
			if _, err := remoteBytes.Write(payload); err != nil {
				t.Fatalf("Write(remoteBytes) error = %v", err)
			}
			switch etag {
			case "\"v1\"":
				etag = "\"v2\""
			default:
				etag = "\"v3\""
			}
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}

	var first Manager
	if err := first.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("first OpenRemote() error = %v", err)
	}
	var second Manager
	if err := second.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("second OpenRemote() error = %v", err)
	}

	firstCurrent, err := first.Current()
	if err != nil {
		t.Fatalf("first Current() error = %v", err)
	}
	firstCurrent.UpsertEntry(vault.Entry{
		ID:       "entry-1",
		Title:    "Vault Console",
		Username: "dannyocean",
		Password: "remote-token-2",
		URL:      "https://vault.crew.example.invalid",
		Notes:    "updated remotely first",
		Path:     []string{"Root", "Internet"},
	})
	first.Replace(firstCurrent)
	if err := first.SaveRemote(); err != nil {
		t.Fatalf("first SaveRemote() error = %v", err)
	}

	secondCurrent, err := second.Current()
	if err != nil {
		t.Fatalf("second Current() error = %v", err)
	}
	secondCurrent.UpsertEntry(vault.Entry{
		ID:       "entry-1",
		Title:    "Vault Console",
		Username: "dannyocean",
		Password: "local-token-2",
		URL:      "https://vault.crew.example.invalid/security/badges",
		Path:     []string{"Root", "Internet"},
	})
	second.Replace(secondCurrent)
	if err := second.Synchronize(); err != nil {
		t.Fatalf("second Synchronize() error = %v", err)
	}

	var reopened Manager
	if err := reopened.OpenRemote(client, "vaults/main.kdbx", key); err != nil {
		t.Fatalf("reopened OpenRemote() error = %v", err)
	}
	current, err := reopened.Current()
	if err != nil {
		t.Fatalf("reopened Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) = %d, want 1", len(got))
	}
	if got[0].Password != "local-token-2" || got[0].URL != "https://vault.crew.example.invalid/security/badges" {
		t.Fatalf("entry after synchronize = %#v, want local winning version", got[0])
	}
	if len(got[0].History) == 0 {
		t.Fatal("len(History) = 0, want overwritten remote variant preserved")
	}
	if got[0].History[0].Password != "remote-token-2" || got[0].History[0].Notes != "updated remotely first" {
		t.Fatalf("History[0] = %#v, want displaced remote version first", got[0].History[0])
	}
}

// These merge tests exercise different entries in copies of one group tree.
// They do not depend on the separate compatibility rule for independent trees.
func shareTestGroupTree(current, other vault.Model) (vault.Model, vault.Model) {
	current = current.WithGroupRecords()
	peer := current.Clone()
	peer.Entries = other.Entries
	return current, peer
}

func TestSynchronizeFromLocalMergesOtherVaultIntoCurrentSource(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	currentPath := filepath.Join(t.TempDir(), "current.kdbx")
	otherPath := filepath.Join(t.TempDir(), "other.kdbx")

	currentModel := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-current",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-current",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}
	otherModel := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-other",
				Title:    "Bellagio",
				Username: "rustyryan",
				Password: "token-other",
				URL:      "https://bellagio.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	currentModel, otherModel = shareTestGroupTree(currentModel, otherModel)
	writeKDBXTestFile(t, currentPath, currentModel, key)
	writeKDBXTestFile(t, otherPath, otherModel, key)

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(current) error = %v", err)
	}

	if err := sess.SynchronizeFromLocal(otherPath); err != nil {
		t.Fatalf("SynchronizeFromLocal() error = %v", err)
	}

	var reopened Manager
	if err := reopened.Open(currentPath, key); err != nil {
		t.Fatalf("reopen Open(current) error = %v", err)
	}
	current, err := reopened.Current()
	if err != nil {
		t.Fatalf("reopened Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) = %d, want 2", len(got))
	}
}

func TestSynchronizeFromLocalBytesMergesOtherVaultIntoCurrentSource(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	currentPath := filepath.Join(t.TempDir(), "current.kdbx")

	currentModel := vault.Model{
		Entries: []vault.Entry{{
			ID:       "entry-current",
			Title:    "Vault Console",
			Username: "dannyocean",
			Password: "token-current",
			URL:      "https://vault.crew.example.invalid",
			Path:     []string{"Root", "Internet"},
		}},
	}
	otherModel := vault.Model{
		Entries: []vault.Entry{{
			ID:       "entry-other",
			Title:    "Bellagio",
			Username: "rustyryan",
			Password: "token-other",
			URL:      "https://bellagio.example.invalid",
			Path:     []string{"Root", "Internet"},
		}},
	}

	currentModel, otherModel = shareTestGroupTree(currentModel, otherModel)
	writeKDBXTestFile(t, currentPath, currentModel, key)
	var other bytes.Buffer
	if err := vault.SaveKDBX(&other, otherModel, key.Password); err != nil {
		t.Fatalf("SaveKDBX(other) error = %v", err)
	}

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(current) error = %v", err)
	}

	if err := sess.SynchronizeFromLocalBytes("picked-other.kdbx", other.Bytes()); err != nil {
		t.Fatalf("SynchronizeFromLocalBytes() error = %v", err)
	}

	var reopened Manager
	if err := reopened.Open(currentPath, key); err != nil {
		t.Fatalf("reopen Open(current) error = %v", err)
	}
	current, err := reopened.Current()
	if err != nil {
		t.Fatalf("reopened Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) = %d, want 2", len(got))
	}
}

func TestSynchronizeToLocalWritesMergedVaultToTarget(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	currentPath := filepath.Join(t.TempDir(), "current.kdbx")
	otherPath := filepath.Join(t.TempDir(), "other.kdbx")

	currentModel := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-current",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-current",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}
	otherModel := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-other",
				Title:    "Bellagio",
				Username: "rustyryan",
				Password: "token-other",
				URL:      "https://bellagio.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	currentModel, otherModel = shareTestGroupTree(currentModel, otherModel)
	writeKDBXTestFile(t, currentPath, currentModel, key)
	writeKDBXTestFile(t, otherPath, otherModel, key)

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(current) error = %v", err)
	}

	if err := sess.SynchronizeToLocal(otherPath); err != nil {
		t.Fatalf("SynchronizeToLocal() error = %v", err)
	}

	var reopened Manager
	if err := reopened.Open(otherPath, key); err != nil {
		t.Fatalf("reopen Open(other) error = %v", err)
	}
	current, err := reopened.Current()
	if err != nil {
		t.Fatalf("reopened Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) = %d, want 2", len(got))
	}
}

func TestSynchronizeFromLocalPreservesCurrentKeePassTreeIdentity(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	currentPath := filepath.Join(t.TempDir(), "oceans-eleven.kdbx")
	otherPath := filepath.Join(t.TempDir(), "italian-job.kdbx")
	writeKDBXTestFile(t, currentPath, vault.Model{
		RootGroupName: "Ocean's Eleven",
		Entries: []vault.Entry{{
			ID:    "danny-plan",
			Title: "Danny Ocean's Plan",
			Path:  []string{"Ocean's Eleven", "Crew"},
		}},
	}, key)
	writeKDBXTestFile(t, otherPath, vault.Model{
		RootGroupName: "The Italian Job",
		Entries: []vault.Entry{{
			ID:    "charlie-plan",
			Title: "Charlie Croker's Plan",
			Path:  []string{"The Italian Job", "Lookouts"},
		}},
	}, key)

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(current KeePass tree) error = %v", err)
	}
	if err := sess.SynchronizeFromLocal(otherPath); err != nil {
		t.Fatalf("SynchronizeFromLocal(other KeePass tree) error = %v", err)
	}

	saved, err := os.ReadFile(currentPath)
	if err != nil {
		t.Fatalf("ReadFile(synchronized current KeePass tree) error = %v", err)
	}
	model, err := vault.LoadKDBXWithKey(bytes.NewReader(saved), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(synchronized current KeePass tree) error = %v", err)
	}
	if model.RootGroupName != "Ocean's Eleven" {
		t.Errorf("synchronized current root name = %q, want %q", model.RootGroupName, "Ocean's Eleven")
	}
}

func TestSynchronizeToNewLocalPreservesSourceKeePassTreeIdentity(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	dir := t.TempDir()
	currentPath := filepath.Join(dir, "oceans-eleven.kdbx")
	targetPath := filepath.Join(dir, "new-target.kdbx")
	writeKDBXTestFile(t, currentPath, vault.Model{
		RootGroupName: "Ocean's Eleven",
		Entries: []vault.Entry{{
			ID:    "danny-plan",
			Title: "Danny Ocean's Plan",
			Path:  []string{"Ocean's Eleven", "Crew"},
		}},
	}, key)

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(source KeePass tree) error = %v", err)
	}
	if err := sess.SynchronizeToLocal(targetPath); err != nil {
		t.Fatalf("SynchronizeToLocal(new target) error = %v", err)
	}

	saved, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("ReadFile(new synchronized target) error = %v", err)
	}
	model, err := vault.LoadKDBXWithKey(bytes.NewReader(saved), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(new synchronized target) error = %v", err)
	}
	if model.RootGroupName != "Ocean's Eleven" {
		t.Errorf("new synchronized target root name = %q, want %q", model.RootGroupName, "Ocean's Eleven")
	}
}

func TestSynchronizeToExistingLocalPreservesEachKeePassTreeIdentity(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	dir := t.TempDir()
	currentPath := filepath.Join(dir, "oceans-eleven.kdbx")
	targetPath := filepath.Join(dir, "italian-job.kdbx")
	writeKDBXTestFile(t, currentPath, vault.Model{
		RootGroupName: "Ocean's Eleven",
		Entries: []vault.Entry{{
			ID:    "danny-plan",
			Title: "Danny Ocean's Plan",
			Path:  []string{"Ocean's Eleven", "Crew"},
		}},
	}, key)
	writeKDBXTestFile(t, targetPath, vault.Model{
		RootGroupName: "The Italian Job",
		Entries: []vault.Entry{{
			ID:    "charlie-plan",
			Title: "Charlie Croker's Plan",
			Path:  []string{"The Italian Job", "Lookouts"},
		}},
	}, key)

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(source KeePass tree) error = %v", err)
	}
	if err := sess.SynchronizeToLocal(targetPath); err != nil {
		t.Fatalf("SynchronizeToLocal(existing target) error = %v", err)
	}
	if err := sess.Save(); err != nil {
		t.Fatalf("Save(current tree after target synchronization) error = %v", err)
	}

	for path, wantRoot := range map[string]string{
		currentPath: "Ocean's Eleven",
		targetPath:  "The Italian Job",
	} {
		saved, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile(%s) error = %v", path, err)
		}
		model, err := vault.LoadKDBXWithKey(bytes.NewReader(saved), key)
		if err != nil {
			t.Fatalf("LoadKDBXWithKey(%s) error = %v", path, err)
		}
		if model.RootGroupName != wantRoot {
			t.Errorf("root name for %s = %q, want %q", filepath.Base(path), model.RootGroupName, wantRoot)
		}
	}
}

func TestSynchronizeToRemoteWritesMergedVaultToTarget(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	currentPath := filepath.Join(t.TempDir(), "current.kdbx")
	currentModel := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-current",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-current",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}
	remoteModel := vault.Model{
		Entries: []vault.Entry{
			{
				ID:       "entry-remote",
				Title:    "Bellagio",
				Username: "rustyryan",
				Password: "token-remote",
				URL:      "https://bellagio.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	currentModel, remoteModel = shareTestGroupTree(currentModel, remoteModel)
	writeKDBXTestFile(t, currentPath, currentModel, key)

	var remoteBytes bytes.Buffer
	if err := vault.SaveKDBXWithKey(&remoteBytes, remoteModel, key); err != nil {
		t.Fatalf("SaveKDBXWithKey(remote) error = %v", err)
	}

	etag := "\"v1\""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes.Bytes())
		case http.MethodPut:
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("ReadAll(PUT body) error = %v", err)
			}
			remoteBytes.Reset()
			if _, err := remoteBytes.Write(payload); err != nil {
				t.Fatalf("Write(remoteBytes) error = %v", err)
			}
			etag = "\"v2\""
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.Open(currentPath, key); err != nil {
		t.Fatalf("Open(current) error = %v", err)
	}

	if err := sess.SynchronizeToRemote(webdav.Client{BaseURL: server.URL}, "vaults/other.kdbx"); err != nil {
		t.Fatalf("SynchronizeToRemote() error = %v", err)
	}

	var reopened Manager
	if err := reopened.OpenRemote(webdav.Client{BaseURL: server.URL}, "vaults/other.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(reopened) error = %v", err)
	}
	current, err := reopened.Current()
	if err != nil {
		t.Fatalf("reopened Current() error = %v", err)
	}

	got := current.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) = %d, want 2", len(got))
	}
}

func TestSynchronizeRemoteTwoDevicesPropagatesChanges(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	initialModel := vault.Model{Entries: []vault.Entry{{
		ID:       "shared-entry",
		Title:    "Shared Entry",
		Username: "alice",
		Password: "initial-password",
		Path:     []string{"Root", "Internet"},
	}}}
	var remoteBytes bytes.Buffer
	if err := vault.SaveKDBXWithKey(&remoteBytes, initialModel, key); err != nil {
		t.Fatalf("SaveKDBXWithKey(initial remote) error = %v", err)
	}
	etag := `"v1"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes.Bytes())
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != etag {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			remoteBytes.Reset()
			_, _ = remoteBytes.Write(payload)
			etag = fmt.Sprintf(`"v%d"`, strings.Count(etag, "v")+1)
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}
	var deviceA, deviceB Manager
	if err := deviceA.OpenRemote(client, "vault.kdbx", key); err != nil {
		t.Fatalf("deviceA.OpenRemote() error = %v", err)
	}
	if err := deviceB.OpenRemote(client, "vault.kdbx", key); err != nil {
		t.Fatalf("deviceB.OpenRemote() error = %v", err)
	}

	model, err := deviceA.Current()
	if err != nil {
		t.Fatalf("deviceA.Current() error = %v", err)
	}
	model.UpsertEntry(vault.Entry{
		ID:       "device-a-entry",
		Title:    "Device A Entry",
		Password: "device-a-password",
		Path:     []string{"keepass", "Internet"},
	})
	deviceA.Replace(model)
	if err := deviceA.Synchronize(); err != nil {
		t.Fatalf("deviceA.Synchronize() error = %v", err)
	}

	if err := deviceB.Synchronize(); err != nil {
		t.Fatalf("deviceB.Synchronize() error = %v", err)
	}
	model, err = deviceB.Current()
	if err != nil {
		t.Fatalf("deviceB.Current() after device A sync error = %v", err)
	}
	if _, err := model.EntryByID("device-a-entry"); err != nil {
		t.Fatalf("deviceB.Current().EntryByID(device-a-entry) error = %v, want device A change", err)
	}

	model.UpsertEntry(vault.Entry{
		ID:       "device-b-entry",
		Title:    "Device B Entry",
		Password: "device-b-password",
		Path:     []string{"keepass", "Internet"},
	})
	deviceB.Replace(model)
	if err := deviceB.Synchronize(); err != nil {
		t.Fatalf("deviceB.Synchronize() after local change error = %v", err)
	}

	if err := deviceA.Synchronize(); err != nil {
		t.Fatalf("deviceA.Synchronize() after device B sync error = %v", err)
	}
	model, err = deviceA.Current()
	if err != nil {
		t.Fatalf("deviceA.Current() after device B sync error = %v", err)
	}
	for _, id := range []string{"device-a-entry", "device-b-entry"} {
		if _, err := model.EntryByID(id); err != nil {
			t.Errorf("deviceA.Current().EntryByID(%q) error = %v, want both device changes", id, err)
		}
	}
}

func TestRemoteBindingSynchronizationPropagatesDeletedEntryAfterRestart(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	initialModel := vault.Model{Entries: []vault.Entry{{
		ID:       "fifth-avenue-decoy",
		Title:    "Fifth Avenue Decoy",
		Username: "linuscaldwell",
		Password: "incorrect-override",
		Path:     []string{"Root", "Internet"},
	}}}.WithGroupRecords()
	config, err := vault.NewSecurityConfig(vault.SecuritySettings{
		Cipher: vault.CipherAES256,
		KDF:    vault.KDFAES,
	})
	if err != nil {
		t.Fatalf("NewSecurityConfig(AES-KDF) error = %v", err)
	}
	localPath := filepath.Join(t.TempDir(), "bellagio-local.kdbx")
	var localBytes bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&localBytes, initialModel, key, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(initial local) error = %v", err)
	}
	if err := os.WriteFile(localPath, localBytes.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile(initial local) error = %v", err)
	}

	var remoteBytes bytes.Buffer
	if err := vault.SaveKDBXWithConfigAndKey(&remoteBytes, initialModel, key, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(initial remote) error = %v", err)
	}
	var putSeen atomic.Bool
	etag := `"v1"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes.Bytes())
		case http.MethodPut:
			putSeen.Store(true)
			if got := r.Header.Get("If-Match"); got != etag {
				t.Errorf("PUT If-Match = %q, want %q", got, etag)
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll(PUT body) error = %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			remoteBytes.Reset()
			_, _ = remoteBytes.Write(payload)
			etag = `"v2"`
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("remote binding sync method = %s, want GET or PUT", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)

	var local Manager
	if err := local.Open(localPath, key); err != nil {
		t.Fatalf("Open(local cache) error = %v", err)
	}
	model, err := local.Current()
	if err != nil {
		t.Fatalf("Current() before delete error = %v", err)
	}
	if err := model.DeleteEntry("fifth-avenue-decoy"); err != nil {
		t.Fatalf("DeleteEntry(fifth-avenue-decoy) error = %v", err)
	}
	local.Replace(model)
	if err := local.Save(); err != nil {
		t.Fatalf("Save(local deletion) error = %v", err)
	}

	var restarted Manager
	if err := restarted.Open(localPath, key); err != nil {
		t.Fatalf("Open(local cache after restart) error = %v", err)
	}
	cacheBefore := restarted.EncodedBytes()
	prepared, err := PrepareRemoteBindingSynchronization(
		&restarted,
		webdav.Client{BaseURL: server.URL},
		"vault.kdbx",
	)
	if err != nil {
		t.Fatalf("PrepareRemoteBindingSynchronization() error = %v", err)
	}
	if cached, err := os.ReadFile(localPath); err != nil || !bytes.Equal(cached, cacheBefore) {
		t.Errorf("prepare Bellagio sync left cache unchanged=%t, err=%v; want no cache write", bytes.Equal(cached, cacheBefore), err)
	}
	if putSeen.Load() {
		t.Error("prepare Bellagio sync issued a WebDAV PUT")
	}
	// A same-vault edit invalidates the already prepared remote and cache writes.
	newer, err := restarted.Current()
	if err != nil {
		t.Fatal(err)
	}
	restarted.Replace(newer)
	if err := restarted.ApplyPreparedSynchronization(prepared); !errors.Is(err, ErrVaultSelectionChanged) {
		t.Errorf("commit stale Bellagio WebDAV sync = %v, want ErrVaultSelectionChanged", err)
	}
	if cached, err := os.ReadFile(localPath); putSeen.Load() || err != nil || !bytes.Equal(cached, cacheBefore) {
		t.Fatalf("stale Bellagio WebDAV sync: PUT=%t, cache unchanged=%t, err=%v; want neither write", putSeen.Load(), bytes.Equal(cached, cacheBefore), err)
	}
	prepared, err = PrepareRemoteBindingSynchronization(&restarted, webdav.Client{BaseURL: server.URL}, "vault.kdbx")
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatalf("ApplyPreparedSynchronization(Bellagio cache) = %v", err)
	}

	current, err := restarted.Current()
	if err != nil {
		t.Fatalf("Current() after remote binding sync error = %v", err)
	}
	if _, err := current.EntryByID("fifth-avenue-decoy"); !errors.Is(err, vault.ErrEntryNotFound) {
		t.Errorf("Current().EntryByID(fifth-avenue-decoy) error = %v, want %v", err, vault.ErrEntryNotFound)
	}
	if got := len(current.RecycleBin); got != 1 || current.RecycleBin[0].ID != "fifth-avenue-decoy" {
		t.Errorf("Current().RecycleBin = %#v, want one fifth-avenue-decoy entry", current.RecycleBin)
	}

	remoteModel, err := vault.LoadKDBXWithKey(bytes.NewReader(remoteBytes.Bytes()), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(remote after deletion sync) error = %v", err)
	}
	if _, err := remoteModel.EntryByID("fifth-avenue-decoy"); !errors.Is(err, vault.ErrEntryNotFound) {
		t.Errorf("remote EntryByID(fifth-avenue-decoy) error = %v, want %v", err, vault.ErrEntryNotFound)
	}
	if got := len(remoteModel.RecycleBin); got != 1 || remoteModel.RecycleBin[0].ID != "fifth-avenue-decoy" {
		t.Errorf("remote RecycleBin = %#v, want one fifth-avenue-decoy entry", remoteModel.RecycleBin)
	}
	checkKDBXWithExternalReaders(t, remoteBytes.Bytes(), key.Password)
}

func TestMergePeerModelsKeepsNewerRestoredEntryLocation(t *testing.T) {
	t.Parallel()

	recycledAt := time.Date(2026, time.August, 22, 19, 11, 12, 0, time.UTC)
	restoredAt := recycledAt.Add(time.Minute)
	primary := vault.Model{Entries: []vault.Entry{{
		ID:                "bellagio-route",
		Title:             "Bellagio Route",
		Path:              []string{"Root", "Plans"},
		LocationChangedAt: restoredAt,
	}}}
	secondary := vault.Model{RecycleBin: []vault.Entry{{
		ID:                "bellagio-route",
		Title:             "Bellagio Route",
		Path:              []string{"Root", "Plans"},
		LocationChangedAt: recycledAt,
	}}}

	merged := mergePeerModels(primary, secondary)
	if got := len(merged.Entries); got != 1 || merged.Entries[0].ID != "bellagio-route" {
		t.Errorf("mergePeerModels().Entries = %#v, want one restored bellagio-route entry", merged.Entries)
	}
	if got := len(merged.RecycleBin); got != 0 {
		t.Errorf("len(mergePeerModels().RecycleBin) = %d, want 0 for newer restored location", got)
	}
}

func TestSynchronizeRemotePreservesEntriesWhileRepairingDuplicateUUIDs(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	remoteBytes := duplicateEntryUUIDVaultBytes(t, key.Password)
	etag := `"v1"`
	putCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes)
		case http.MethodPut:
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll(PUT body) error = %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			remoteBytes = payload
			putCount++
			etag = fmt.Sprintf(`"v%d"`, putCount+1)
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.OpenRemote(webdav.Client{BaseURL: server.URL}, "vault.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(duplicate UUID vault) error = %v", err)
	}
	if putCount != 1 {
		t.Fatalf("PUT count after OpenRemote(duplicate UUID vault) = %d, want 1 compatibility repair", putCount)
	}
	if warning := sess.ConsumeWarning(); !strings.Contains(warning, "duplicate entry IDs") {
		t.Fatalf("OpenRemote(duplicate UUID vault) warning = %q, want duplicate entry ID repair", warning)
	}
	if err := sess.Synchronize(); err != nil {
		t.Fatalf("Synchronize(duplicate UUID vault) error = %v", err)
	}
	if putCount != 2 {
		t.Fatalf("PUT count after Synchronize(duplicate UUID vault) = %d, want 2", putCount)
	}

	db := decodeSessionKDBX(t, remoteBytes, key.Password)
	entries := db.Content.Root.Groups[0].Entries
	if len(entries) != 2 {
		t.Fatalf("len(synchronized live entries) = %d, want 2", len(entries))
	}
	if entries[0].UUID.Compare(entries[1].UUID) {
		t.Fatalf("synchronized live entry UUIDs are equal, want distinct UUIDs")
	}
	checkKDBXWithExternalReaders(t, remoteBytes, key.Password)
}

func TestOpenRemoteRewritesDuplicateSerializedUUIDAcrossLiveAndRecycleEntries(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	remoteBytes := duplicateSerializedEntryUUIDAcrossCollectionsVaultBytes(t, key.Password)
	etag := `"v1"`
	putCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes)
		case http.MethodPut:
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll(PUT body) error = %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			remoteBytes = payload
			putCount++
			etag = fmt.Sprintf(`"v%d"`, putCount+1)
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.OpenRemote(webdav.Client{BaseURL: server.URL}, "vault.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(cross-collection duplicate UUID vault) error = %v", err)
	}
	if putCount != 1 {
		t.Fatalf("PUT count after OpenRemote(cross-collection duplicate UUID vault) = %d, want 1 compatibility rewrite", putCount)
	}
	if warning := sess.ConsumeWarning(); !strings.Contains(warning, "duplicate KDBX entry UUID") {
		t.Fatalf("OpenRemote(cross-collection duplicate UUID vault) warning = %q, want serialized UUID repair", warning)
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	if got := current.Search("Bellagio Fifth Avenue Cache"); len(got) != 1 {
		t.Fatalf("live Bellagio Fifth Avenue Cache entries = %d, want 1", len(got))
	}
	if got := len(current.RecycleBin); got != 1 {
		t.Fatalf("recycle-bin entries = %d, want 1", got)
	}

	db := decodeSessionKDBX(t, remoteBytes, key.Password)
	root := db.Content.Root.Groups[0]
	recycle := sessionChildGroupByName(t, root, "Discarded Plans")
	if len(root.Entries) != 1 || len(recycle.Entries) != 1 {
		t.Fatalf("rewritten live/recycle entry counts = %d/%d, want 1/1", len(root.Entries), len(recycle.Entries))
	}
	if root.Entries[0].UUID.Compare(recycle.Entries[0].UUID) {
		t.Fatal("rewritten live and recycle entries still share a KDBX UUID")
	}
	checkKDBXWithExternalReaders(t, remoteBytes, key.Password)
}

func TestSynchronizeFromRemoteRewritesDuplicateSerializedUUIDAtSource(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "eleven-person-crew"}
	remoteBytes := duplicateSerializedEntryUUIDAcrossCollectionsVaultBytes(t, key.Password)
	etag := `"v1"`
	putCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes)
		case http.MethodPut:
			if got := r.Header.Get("If-Match"); got != etag {
				t.Errorf("PUT If-Match = %q, want %q", got, etag)
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("ReadAll(PUT body) error = %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			remoteBytes = payload
			putCount++
			etag = fmt.Sprintf(`"v%d"`, putCount+1)
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	var sess Manager
	if err := sess.Create(vault.Model{}, key); err != nil {
		t.Fatalf("Create(local cache) error = %v", err)
	}
	if err := sess.SaveAs(filepath.Join(t.TempDir(), "local-cache.kdbx")); err != nil {
		t.Fatalf("SaveAs(local cache) error = %v", err)
	}

	client := webdav.Client{BaseURL: server.URL}
	if err := sess.SynchronizeFromRemote(client, "vault.kdbx"); err != nil {
		t.Fatalf("SynchronizeFromRemote(cross-collection duplicate UUID vault) error = %v", err)
	}
	if putCount != 1 {
		t.Fatalf("PUT count after SynchronizeFromRemote(cross-collection duplicate UUID vault) = %d, want 1 compatibility rewrite", putCount)
	}

	db := decodeSessionKDBX(t, remoteBytes, key.Password)
	root := db.Content.Root.Groups[0]
	recycle := sessionChildGroupByName(t, root, "Discarded Plans")
	if len(root.Entries) != 1 || len(recycle.Entries) != 1 {
		t.Fatalf("rewritten live/recycle entry counts = %d/%d, want 1/1", len(root.Entries), len(recycle.Entries))
	}
	if root.Entries[0].UUID.Compare(recycle.Entries[0].UUID) {
		t.Fatal("rewritten live and recycle entries still share a KDBX UUID")
	}
	checkKDBXWithExternalReaders(t, remoteBytes, key.Password)
}

func TestSynchronizeFromRemoteAppliesChangedEntryToLocalCache(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}
	initialModel := vault.Model{Entries: []vault.Entry{
		{
			ID:       "shared-entry",
			Title:    "Shared Entry",
			Password: "initial-password",
			Path:     []string{"Root", "Internet"},
		},
		{
			ID:       "other-entry",
			Title:    "Other Entry",
			Password: "other-password",
			Path:     []string{"Root", "Internet"},
		},
	}}.WithGroupRecords()
	currentAPath := filepath.Join(t.TempDir(), "device-a.kdbx")
	currentBPath := filepath.Join(t.TempDir(), "device-b.kdbx")
	writeKDBXTestFile(t, currentAPath, initialModel, key)
	writeKDBXTestFile(t, currentBPath, initialModel, key)

	var remoteBytes bytes.Buffer
	if err := vault.SaveKDBXWithKey(&remoteBytes, initialModel, key); err != nil {
		t.Fatalf("SaveKDBXWithKey(initial remote) error = %v", err)
	}
	etag := `"v1"`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", etag)
			_, _ = w.Write(remoteBytes.Bytes())
		case http.MethodPut:
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			remoteBytes.Reset()
			_, _ = remoteBytes.Write(payload)
			etag = `"v2"`
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}
	var deviceA, deviceB Manager
	if err := deviceA.Open(currentAPath, key); err != nil {
		t.Fatalf("deviceA.Open() error = %v", err)
	}
	if err := deviceB.Open(currentBPath, key); err != nil {
		t.Fatalf("deviceB.Open() error = %v", err)
	}

	model, err := deviceA.Current()
	if err != nil {
		t.Fatalf("deviceA.Current() error = %v", err)
	}
	model.UpsertEntry(vault.Entry{
		ID:       "shared-entry",
		Title:    "Shared Entry",
		Password: "changed-on-device-a",
		Path:     []string{"keepass", "Internet"},
	})
	deviceA.Replace(model)
	if err := deviceA.SynchronizeToRemote(client, "vault.kdbx"); err != nil {
		t.Fatalf("deviceA.SynchronizeToRemote() error = %v", err)
	}
	remoteModel, err := vault.LoadKDBXWithKey(bytes.NewReader(remoteBytes.Bytes()), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(remote after device A sync) error = %v", err)
	}
	remoteEntry, err := remoteModel.EntryByID("shared-entry")
	if err != nil {
		t.Fatalf("remote EntryByID(shared-entry) after device A sync error = %v", err)
	}
	if remoteEntry.Password != "changed-on-device-a" {
		t.Fatalf("remote EntryByID(shared-entry).Password = %q, want %q after device A sync", remoteEntry.Password, "changed-on-device-a")
	}
	if err := deviceB.SynchronizeFromRemote(client, "vault.kdbx"); err != nil {
		t.Fatalf("deviceB.SynchronizeFromRemote() error = %v", err)
	}
	model, err = deviceB.Current()
	if err != nil {
		t.Fatalf("deviceB.Current() after remote pull error = %v", err)
	}
	entry, err := model.EntryByID("shared-entry")
	if err != nil {
		t.Fatalf("deviceB.Current().EntryByID(shared-entry) error = %v", err)
	}
	if entry.Password != "changed-on-device-a" {
		t.Fatalf("deviceB.Current().EntryByID(shared-entry).Password = %q, want %q", entry.Password, "changed-on-device-a")
	}
	model.UpsertEntry(vault.Entry{
		ID:       "other-entry",
		Title:    "Other Entry",
		Password: "changed-on-device-b",
		Path:     []string{"keepass", "Internet"},
	})
	deviceB.Replace(model)
	if err := deviceB.SynchronizeToRemote(client, "vault.kdbx"); err != nil {
		t.Fatalf("deviceB.SynchronizeToRemote() error = %v", err)
	}
	remoteModel, err = vault.LoadKDBXWithKey(bytes.NewReader(remoteBytes.Bytes()), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey(remote after device B sync) error = %v", err)
	}
	remoteEntry, err = remoteModel.EntryByID("other-entry")
	if err != nil {
		t.Fatalf("remote EntryByID(other-entry) after device B sync error = %v", err)
	}
	if remoteEntry.Password != "changed-on-device-b" {
		t.Fatalf("remote EntryByID(other-entry).Password = %q, want %q after device B sync", remoteEntry.Password, "changed-on-device-b")
	}
	if err := deviceA.SynchronizeFromRemote(client, "vault.kdbx"); err != nil {
		t.Fatalf("deviceA.SynchronizeFromRemote() error = %v", err)
	}
	model, err = deviceA.Current()
	if err != nil {
		t.Fatalf("deviceA.Current() after device B sync error = %v", err)
	}
	for id, wantPassword := range map[string]string{
		"shared-entry": "changed-on-device-a",
		"other-entry":  "changed-on-device-b",
	} {
		entry, err := model.EntryByID(id)
		if err != nil {
			t.Errorf("deviceA.Current().EntryByID(%q) error = %v, want both device changes", id, err)
			continue
		}
		if entry.Password != wantPassword {
			t.Errorf("deviceA.Current().EntryByID(%q).Password = %q, want %q", id, entry.Password, wantPassword)
		}
	}
}

func TestAdoptRemoteTargetMakesFollowingSaveAndSynchronizeReachTheRemote(t *testing.T) {
	t.Parallel()

	key := vault.MasterKey{Password: "correct horse battery staple"}

	var stored []byte
	etag := "\"v1\""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if stored == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", etag)
			_, _ = w.Write(stored)
		case http.MethodPut:
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("ReadAll(PUT body) error = %v", err)
			}
			stored = payload
			etag = "\"v2\""
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	client := webdav.Client{BaseURL: server.URL}

	// A brand-new vault, never opened from (or saved to) any local path,
	// mirroring "create a vault, then set up remote sync" before ever
	// touching local disk.
	var sess Manager
	if err := sess.Create(vault.Model{}, key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := sess.SynchronizeToRemote(client, "vault.kdbx"); err != nil {
		t.Fatalf("SynchronizeToRemote() (first push) error = %v", err)
	}

	// Without adopting the remote as the ongoing target, the session has
	// nowhere to save or synchronize to.
	if err := sess.Synchronize(); !errors.Is(err, ErrNoPath) {
		t.Fatalf("Synchronize() before AdoptRemoteTarget() error = %v, want %v", err, ErrNoPath)
	}

	if err := sess.AdoptRemoteTarget(client, "vault.kdbx"); err != nil {
		t.Fatalf("AdoptRemoteTarget() error = %v", err)
	}
	if !sess.IsRemote() {
		t.Fatal("IsRemote() = false after AdoptRemoteTarget(), want true")
	}

	current, err := sess.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	current.UpsertEntry(vault.Entry{ID: "e1", Title: "Site", Username: "alice", Password: "p1", Path: []string{"keepass"}})
	sess.Replace(current)

	if err := sess.Save(); err != nil {
		t.Fatalf("Save() after AdoptRemoteTarget() error = %v", err)
	}

	var reopened Manager
	if err := reopened.OpenRemote(client, "vault.kdbx", key); err != nil {
		t.Fatalf("OpenRemote(reopened) error = %v", err)
	}
	reopenedModel, err := reopened.Current()
	if err != nil {
		t.Fatalf("reopened.Current() error = %v", err)
	}
	got := reopenedModel.EntriesInPath([]string{"keepass"})
	if len(got) != 1 || got[0].Password != "p1" {
		t.Fatalf("reopened entries = %#v, want the entry saved after AdoptRemoteTarget()", got)
	}

	if err := sess.Synchronize(); err != nil {
		t.Fatalf("Synchronize() after AdoptRemoteTarget() error = %v", err)
	}
}

func writeKDBXTestFile(t *testing.T, path string, model vault.Model, key vault.MasterKey) {
	t.Helper()

	var encoded bytes.Buffer
	if err := vault.SaveKDBXWithKey(&encoded, model, key); err != nil {
		t.Fatalf("SaveKDBXWithKey(%s) error = %v", path, err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", path, err)
	}
}

func duplicateEntryUUIDVaultBytes(t *testing.T, password string) []byte {
	t.Helper()

	sharedUUID := gokeepasslib.NewUUID()
	entry := func(title string) gokeepasslib.Entry {
		item := gokeepasslib.NewEntry()
		item.UUID = sharedUUID
		item.Values = append(item.Values,
			gokeepasslib.ValueData{Key: "Title", Value: gokeepasslib.V{Content: title}},
			gokeepasslib.ValueData{Key: "Password", Value: gokeepasslib.V{Content: "bellagio-pass", Protected: w.NewBoolWrapper(true)}},
		)
		return item
	}
	group := gokeepasslib.NewGroup()
	group.Name = "Ocean's Eleven"
	group.Entries = []gokeepasslib.Entry{
		entry("Bellagio Blueprint"),
		entry("Vault Escape Route"),
	}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	db.Credentials = gokeepasslib.NewPasswordCredentials(password)
	var kdfSalt [32]byte
	copy(kdfSalt[:], []byte("bellagio-aes-kdf-salt"))
	// KeePass uses the AES-KDF UUID represented by gokeepasslib.KdfAES3 in
	// both KDBX 3 and KDBX 4; KDBX 4 stores its settings in a variant map.
	db.Header.FileHeaders.KdfParameters = &gokeepasslib.KdfParameters{
		UUID:   slices.Clone(gokeepasslib.KdfAES3),
		Rounds: 6000,
		Salt:   kdfSalt,
	}
	db.Content.Root.Groups = []gokeepasslib.Group{group}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(duplicate UUID vault) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(duplicate UUID vault) error = %v", err)
	}
	return encoded.Bytes()
}

func duplicateSerializedEntryUUIDAcrossCollectionsVaultBytes(t *testing.T, password string) []byte {
	t.Helper()

	sharedUUID := gokeepasslib.NewUUID()
	entry := func(id string) gokeepasslib.Entry {
		item := gokeepasslib.NewEntry()
		item.UUID = sharedUUID
		item.Values = append(item.Values,
			gokeepasslib.ValueData{Key: "Title", Value: gokeepasslib.V{Content: "Bellagio Fifth Avenue Cache"}},
			gokeepasslib.ValueData{Key: "Password", Value: gokeepasslib.V{Content: "bellagio-pass", Protected: w.NewBoolWrapper(true)}},
			gokeepasslib.ValueData{Key: "KeePassGO-ID", Value: gokeepasslib.V{Content: id}},
		)
		return item
	}

	root := gokeepasslib.NewGroup()
	root.Name = "Ocean's Eleven"
	root.Entries = []gokeepasslib.Entry{entry("fifth-avenue-live")}
	recycle := gokeepasslib.NewGroup()
	recycle.Name = "Discarded Plans"
	recycle.Entries = []gokeepasslib.Entry{entry("fifth-avenue-recycle")}
	root.Groups = []gokeepasslib.Group{recycle}

	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	db.Credentials = gokeepasslib.NewPasswordCredentials(password)
	var kdfSalt [32]byte
	copy(kdfSalt[:], []byte("fifth-avenue-aes-kdf-salt"))
	db.Header.FileHeaders.KdfParameters = &gokeepasslib.KdfParameters{
		UUID:   slices.Clone(gokeepasslib.KdfAES3),
		Rounds: 6000,
		Salt:   kdfSalt,
	}
	db.Content.Meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	db.Content.Meta.RecycleBinUUID = recycle.UUID
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(cross-collection duplicate UUID vault) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(cross-collection duplicate UUID vault) error = %v", err)
	}
	return encoded.Bytes()
}

func checkKDBXWithExternalReaders(t *testing.T, encoded []byte, password string) {
	t.Helper()

	mono := os.Getenv("KEEPASSGO_MONO")
	if mono == "" {
		mono = "mono"
	}
	path := filepath.Join(t.TempDir(), "oceans-eleven-synchronized.kdbx")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatalf("WriteFile(external-reader fixture) error = %v", err)
	}
	checks := []struct {
		name    string
		env     string
		mode    string
		command string
	}{
		{name: "KeePass2Android", env: "KEEPASSGO_KP2A_CHECK", mode: "kp2a", command: os.Getenv("KEEPASSGO_KP2A_CHECK")},
		{name: "KeePass 2", env: "KEEPASSGO_KEEPASS2_CHECK", mode: "keepass2", command: os.Getenv("KEEPASSGO_KEEPASS2_CHECK")},
	}
	for _, check := range checks {
		if check.command == "" {
			continue
		}
		output, err := exec.Command(mono, check.command, check.mode, path, password).CombinedOutput()
		if err != nil {
			t.Errorf("%s source reader from %s failed for synchronized KDBX: %v\n%s", check.name, check.env, err, output)
		}
	}
}

func legacyKeePassGOVaultBytes(t *testing.T, password string) []byte {
	t.Helper()
	entry := func(title string) gokeepasslib.Entry {
		item := gokeepasslib.NewEntry()
		item.Values = append(item.Values,
			gokeepasslib.ValueData{Key: "Title", Value: gokeepasslib.V{Content: title}},
			gokeepasslib.ValueData{Key: "Password", Value: gokeepasslib.V{Content: "bellagio-pass", Protected: w.NewBoolWrapper(true)}},
		)
		return item
	}
	group := func(name string, entries []gokeepasslib.Entry, children ...gokeepasslib.Group) gokeepasslib.Group {
		item := gokeepasslib.NewGroup()
		item.Name = name
		item.Entries = entries
		item.Groups = children
		return item
	}
	meta := gokeepasslib.NewMetaData()
	// A zero UUID means no explicit template group. The legacy name-based
	// migration must not treat it as a template group reference.
	meta.EntryTemplatesGroup = sessionUUIDText(gokeepasslib.UUID{})
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials(password),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{
				group("keepass", nil, group("Crew", []gokeepasslib.Entry{entry("Danny Ocean")})),
				group("Templates", []gokeepasslib.Entry{entry("Bellagio Blueprint")}),
				group("Recycle Bin", []gokeepasslib.Entry{entry("Retired Escape Route")}),
			}},
		},
	}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(legacy KeePassGO vault) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(legacy KeePassGO vault) error = %v", err)
	}
	return encoded.Bytes()
}

func customSpecialGroupVaultBytes(t *testing.T, password string) []byte {
	t.Helper()
	entry := func(title string) gokeepasslib.Entry {
		item := gokeepasslib.NewEntry()
		item.Values = append(item.Values,
			gokeepasslib.ValueData{Key: "Title", Value: gokeepasslib.V{Content: title}},
			gokeepasslib.ValueData{Key: "Password", Value: gokeepasslib.V{Content: "bellagio-pass", Protected: w.NewBoolWrapper(true)}},
		)
		return item
	}
	group := func(name string, entries []gokeepasslib.Entry, children ...gokeepasslib.Group) gokeepasslib.Group {
		item := gokeepasslib.NewGroup()
		item.Name = name
		item.Entries = entries
		item.Groups = children
		return item
	}
	templates := group("Blueprint Library", []gokeepasslib.Entry{entry("Bellagio Blueprint")})
	recycleBin := group(
		"Discarded Plans",
		nil,
		group("Cold Storage", []gokeepasslib.Entry{entry("Retired Escape Route")}),
		group("Unused Routes", nil),
	)
	meta := gokeepasslib.NewMetaData()
	meta.EntryTemplatesGroup = sessionUUIDText(templates.UUID)
	meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	meta.RecycleBinUUID = recycleBin.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials(password),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{
				group(
					"Ocean's Eleven",
					nil,
					group("Crew", []gokeepasslib.Entry{entry("Danny Ocean")}),
					templates,
					recycleBin,
				),
			}},
		},
	}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(custom special-group vault) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(custom special-group vault) error = %v", err)
	}
	return encoded.Bytes()
}

func rootMarkedAsRecycleBinVaultBytes(t *testing.T, password string) []byte {
	t.Helper()
	entry := func(title string) gokeepasslib.Entry {
		item := gokeepasslib.NewEntry()
		item.Values = append(item.Values,
			gokeepasslib.ValueData{Key: "Title", Value: gokeepasslib.V{Content: title}},
			gokeepasslib.ValueData{Key: "Password", Value: gokeepasslib.V{Content: "bellagio-pass", Protected: w.NewBoolWrapper(true)}},
		)
		return item
	}
	group := func(name string, entries []gokeepasslib.Entry, children ...gokeepasslib.Group) gokeepasslib.Group {
		item := gokeepasslib.NewGroup()
		item.Name = name
		item.Entries = entries
		item.Groups = children
		return item
	}
	root := group(
		"Ocean's Eleven",
		nil,
	)
	recycleWrapper := group(
		"Recycle Bin",
		nil,
		group("Crew", []gokeepasslib.Entry{entry("Danny Ocean")}),
		group("Recycle Bin", []gokeepasslib.Entry{entry("Retired Escape Route")}),
	)
	recycleWrapper.UUID = root.UUID
	root.Groups = []gokeepasslib.Group{recycleWrapper}
	meta := gokeepasslib.NewMetaData()
	meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	meta.RecycleBinUUID = root.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials(password),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{root}},
		},
	}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(root-marked-as-recycle vault) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(root-marked-as-recycle vault) error = %v", err)
	}
	return encoded.Bytes()
}

func sessionChildGroupByName(t *testing.T, parent gokeepasslib.Group, name string) gokeepasslib.Group {
	t.Helper()
	for _, child := range parent.Groups {
		if child.Name == name {
			return child
		}
	}
	t.Fatalf("group %q has no child named %q", parent.Name, name)
	return gokeepasslib.Group{}
}

func sessionUUIDText(id gokeepasslib.UUID) string {
	text, err := id.MarshalText()
	if err != nil {
		return ""
	}
	return string(text)
}

func decodeSessionKDBX(t *testing.T, encoded []byte, password string) *gokeepasslib.Database {
	t.Helper()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(password)
	if err := gokeepasslib.NewDecoder(bytes.NewReader(encoded)).Decode(db); err != nil {
		t.Fatalf("Decode(session test KDBX) error = %v", err)
	}
	return db
}
