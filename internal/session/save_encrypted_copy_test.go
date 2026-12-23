package session

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

type rejectCopyNetwork struct{ t *testing.T }

func (r rejectCopyNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	r.t.Error("SaveEncryptedCopy attempted a network request")
	return nil, errors.New("network forbidden during vault copy")
}

func TestSaveEncryptedCopyPreservesActiveRevision(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("encrypted-copy publication is Linux only")
	}
	dir := t.TempDir()
	active, copyPath := filepath.Join(dir, "bellagio.kdbx"), filepath.Join(dir, "mirage.kdbx")
	key := vault.MasterKey{Password: "ocean-rehearsal"}
	var manager Manager
	if _, err := manager.CreateLocal(active, key, vault.SecuritySettings{KDF: vault.KDFAES}, false); err != nil {
		t.Fatal(err)
	}
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	source, err := manager.EncryptedCopySource()
	if err != nil {
		t.Fatal(err)
	}
	manager.remoteClient = &webdav.Client{
		BaseURL: "https://bellagio.example.invalid", HTTPClient: &http.Client{Transport: rejectCopyNetwork{t}},
	}
	manager.remotePath = "bellagio.kdbx"
	manager.remoteVersion = webdav.Version{ETag: "rehearsal"}
	model, err := manager.Current()
	if err != nil {
		t.Fatal(err)
	}
	entry := vault.Entry{
		ID: "20000000-0000-4000-8000-000000000011", Title: "Bellagio blueprints",
		Attachments: map[string][]byte{"blueprints.txt": []byte("count room plans")},
	}
	profile := vault.RemoteProfile{
		ID: "mirage", Name: "Mirage", Backend: vault.RemoteBackendWebDAV,
		BaseURL: "https://mirage.example.invalid", Path: "/mirage.kdbx",
	}
	model.Entries = []vault.Entry{entry}
	model.RemoteProfiles = []vault.RemoteProfile{profile}
	manager.Replace(model)
	before := manager
	if err := os.WriteFile(copyPath, []byte("Reuben's existing vault"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.SaveEncryptedCopy(source, parent, filepath.Base(copyPath)); !errors.Is(err, os.ErrExist) {
		t.Errorf("SaveEncryptedCopy(existing) = %v, want file exists", err)
	}
	if got, err := os.ReadFile(copyPath); err != nil || string(got) != "Reuben's existing vault" {
		t.Errorf("existing target changed (read error %v)", err)
	}
	newPath := filepath.Join(dir, "desert-inn.kdbx")
	if err := manager.SaveEncryptedCopy(source, parent, filepath.Base(newPath)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manager, before) {
		t.Error("SaveEncryptedCopy changed the active manager or its revision")
	}
	if info, err := os.Stat(newPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("SaveEncryptedCopy did not publish a 0600 file on Linux: %v", err)
	}
	if got, err := os.ReadFile(active); err != nil || !bytes.Equal(got, before.baseline) {
		t.Errorf("active vault changed (read error %v)", err)
	}
	var reopened Manager
	if err := reopened.Open(newPath, key); err != nil {
		t.Fatal(err)
	}
	copyModel, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	if len(copyModel.Entries) != 1 || copyModel.Entries[0].ID != entry.ID ||
		copyModel.Entries[0].Title != entry.Title || !reflect.DeepEqual(copyModel.Entries[0].Attachments, entry.Attachments) {
		t.Error("reopened copy did not preserve the Bellagio entry, identity and attachment")
	}
	if !reflect.DeepEqual(copyModel.RemoteProfiles, []vault.RemoteProfile{profile}) || reopened.IsRemote() {
		t.Error("reopened copy did not preserve the profile independently of the live binding")
	}
	if err := manager.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := manager.SaveEncryptedCopy(source, parent, "locked.kdbx"); !errors.Is(err, ErrLocked) {
		t.Errorf("SaveEncryptedCopy(locked) = %v, want ErrLocked", err)
	}
	if err := manager.Unlock(key); err != nil {
		t.Fatal(err)
	}
	if err := manager.SaveEncryptedCopy(source, parent, "locked.kdbx"); !errors.Is(err, ErrStaleEncryptedCopySource) {
		t.Errorf("SaveEncryptedCopy(after unlock) = %v, want stale source", err)
	}
	if _, err := parent.Stat("locked.kdbx"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("denied or stale copy published a file: %v", err)
	}
}
