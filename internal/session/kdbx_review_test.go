package session

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestMixedKDBXHistoryUsesLogicalTimeEquality(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	stamp := time.Date(2001, 12, 7, 12, 0, 0, 0, time.UTC)
	load := func(version gokeepasslib.DatabaseOption, expiry time.Time) vault.Entry {
		t.Helper()
		db := gokeepasslib.NewDatabase(version)
		root, entry := rehearsalRoot(db, key)
		versionEntry := entry
		versionEntry.Times.Expires = w.NewBoolWrapper(true)
		versionEntry.Times.ExpiryTime = &w.TimeWrapper{Time: expiry}
		versionEntry.Times.LocationChanged = &w.TimeWrapper{Time: stamp}
		entry.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{versionEntry}}}
		root.Entries = []gokeepasslib.Entry{entry}
		db.Content.Root.Groups = []gokeepasslib.Group{root}
		model, err := vault.LoadKDBXWithKey(bytes.NewReader(encodeRehearsal(t, db)), key)
		if err != nil {
			t.Fatal(err)
		}
		return model.Entries[0]
	}
	legacy := load(gokeepasslib.WithDatabaseKDBXVersion3(), stamp)
	modern := load(gokeepasslib.WithDatabaseKDBXVersion40(), stamp)
	legacy.ID, modern.ID = "bellagio-plan", "bellagio-plan"
	legacy.History[0].ID, modern.History[0].ID = legacy.ID, modern.ID
	if !legacy.History[0].SameHistoricalSnapshot(modern.History[0]) || !sameEntryVersion(legacy, modern) {
		t.Error("identical history was treated as an edit after changing KDBX timestamp wrappers")
	}
	different := load(gokeepasslib.WithDatabaseKDBXVersion40(), stamp.Add(time.Hour))
	if modern.History[0].SameHistoricalSnapshot(different.History[0]) {
		t.Error("different historical expiry times were treated as the same snapshot")
	}
}

func TestLockDropsDecodedMetadataAndUnlockRestoresIt(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, entry := rehearsalRoot(db, key)
	root.Notes = "Loading dock rehearsal"
	root.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	db.Content.Meta.DatabaseDescription = "Bellagio crew plans"
	encoded := encodeRehearsal(t, db)
	for _, quick := range []bool{false, true} {
		prepared, err := PrepareUnlock(encoded, key)
		if err != nil {
			t.Fatal(err)
		}
		var manager Manager
		manager.ApplyPreparedUnlock(prepared)
		wantSettings := manager.SecuritySettings()
		lock, unlock := manager.Lock, func() error { return manager.Unlock(key) }
		if quick {
			lock, unlock = manager.QuickLock, manager.QuickUnlock
		}
		if err := lock(); err != nil {
			t.Fatal(err)
		}
		if manager.config != nil || manager.SecuritySettings() != wantSettings {
			t.Errorf("lock (quick=%t) retained decoded metadata or changed the security summary", quick)
		}
		if _, err := manager.Current(); !errors.Is(err, ErrLocked) {
			t.Errorf("Current() on locked vault error = %v, want ErrLocked", err)
		}
		if !quick {
			if err := manager.Unlock(vault.MasterKey{Password: "incorrect rehearsal key"}); err == nil ||
				!manager.IsLocked() || manager.config != nil {
				t.Error("an unsuccessful unlock did not leave the decoded config discarded")
			}
		}
		if err := unlock(); err != nil {
			t.Fatal(err)
		}
		saved, err := manager.persistableBytes()
		if err != nil {
			t.Fatal(err)
		}
		reopened := decodeSessionKDBX(t, saved, key.Password)
		if reopened.Content.Meta.DatabaseDescription != "Bellagio crew plans" ||
			reopened.Content.Root.Groups[0].Notes != "Loading dock rehearsal" {
			t.Errorf("unlock (quick=%t) did not recover the encrypted metadata", quick)
		}
	}
}

func TestRemoteSecuritySaveIsRetryable(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	var fixture bytes.Buffer
	if err := vault.SaveKDBXWithKey(&fixture, vault.Model{}, key); err != nil {
		t.Fatal(err)
	}
	var puts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"rehearsal-v1"`)
			_, _ = w.Write(fixture.Bytes())
		case http.MethodPut:
			if r.Header.Get("If-Match") != `"rehearsal-v1"` {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if puts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("ETag", `"rehearsal-v2"`)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	var manager Manager
	if err := manager.OpenRemote(webdav.Client{BaseURL: server.URL}, "bellagio.kdbx", key); err != nil {
		t.Fatal(err)
	}
	old := manager.SecuritySettings()
	requested := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: old.KDF}
	if err := manager.ConfigureSecurityAndSave(requested); err == nil || manager.SecuritySettings() != old ||
		!bytes.Equal(manager.EncodedBytes(), fixture.Bytes()) || manager.remoteVersion.ETag != `"rehearsal-v1"` {
		t.Errorf("failed remote settings save error = %v; want unchanged settings, image, and ETag", err)
	}
	if err := manager.ConfigureSecurityAndSave(requested); err != nil {
		t.Fatalf("retry remote settings save: %v", err)
	}
	if manager.SecuritySettings() != requested || manager.remoteVersion.ETag != `"rehearsal-v2"` || puts.Load() != 2 {
		t.Error("retry did not commit security settings using the original ETag")
	}
}

func TestRemoteSyncPersistsPendingSecuritySettings(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	initial := vault.SecuritySettings{Cipher: vault.CipherChaCha20, KDF: vault.KDFAES}
	config, err := vault.NewSecurityConfig(initial)
	if err != nil {
		t.Fatal(err)
	}
	image, err := encodeModelWithConfig(vault.Model{}, key, config)
	if err != nil {
		t.Fatal(err)
	}
	type remoteRevision struct {
		image []byte
		etag  string
	}
	var revision atomic.Pointer[remoteRevision]
	revision.Store(&remoteRevision{image: image, etag: `"bellagio-v1"`})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := revision.Load()
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", current.etag)
			_, _ = w.Write(current.image)
		case http.MethodPut:
			if r.Header.Get("If-Match") != current.etag {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			image, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			revision.Store(&remoteRevision{image: image, etag: `"bellagio-v2"`})
			w.Header().Set("ETag", `"bellagio-v2"`)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	client := webdav.Client{BaseURL: server.URL}
	var manager Manager
	if err := manager.OpenRemote(client, "bellagio.kdbx", key); err != nil {
		t.Fatal(err)
	}
	_, selection := manager.SecuritySettingsSnapshot()
	requested := vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: initial.KDF}
	if change, err := manager.SaveSecuritySettings(selection, requested, false); err != nil || change != SecuritySettingsModified {
		t.Fatalf("remote Settings save with autosave off = (%v, %v), want modified only", change, err)
	}
	if revision.Load().etag != `"bellagio-v1"` {
		t.Fatal("remote Settings save with autosave off unexpectedly wrote the vault")
	}
	prepared, err := PrepareSynchronization(manager.SnapshotForSynchronization())
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.QuickLock(); err != nil {
		t.Fatal(err)
	}
	if err := manager.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatal(err)
	}
	if got := manager.SecuritySettings(); got != requested || !manager.QuickUnlockAvailable() {
		t.Errorf("locked Bellagio settings after sync = %+v, want %+v and Quick Lock intact", got, requested)
	}
	var reopened Manager
	if err := reopened.OpenRemote(client, "bellagio.kdbx", key); err != nil {
		t.Fatal(err)
	}
	if got := reopened.SecuritySettings(); got != requested {
		t.Errorf("reopened Bellagio settings = %+v, want %+v", got, requested)
	}
}

func rehearsalRoot(db *gokeepasslib.Database, key vault.MasterKey) (gokeepasslib.Group, gokeepasslib.Entry) {
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	root, entry := gokeepasslib.NewGroup(), gokeepasslib.NewEntry()
	root.Name = "Bellagio"
	return root, entry
}

func encodeRehearsal(t *testing.T, db *gokeepasslib.Database) []byte {
	t.Helper()
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}
