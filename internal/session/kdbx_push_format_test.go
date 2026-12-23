package session

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestMixedFormatWebDAVPushDoesNotReplaceUnsavableLocalModel(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	legacy := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion3())
	legacyRoot, _ := rehearsalRoot(legacy, key)
	legacy.Content.Root.Groups = []gokeepasslib.Group{legacyRoot}
	original := encodeRehearsal(t, legacy)
	localPath := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if err := os.WriteFile(localPath, original, 0o600); err != nil {
		t.Fatal(err)
	}

	modern := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion41())
	modernRoot, entry := rehearsalRoot(modern, key)
	qualityCheck := w.NewBoolWrapper(false)
	entry.QualityCheck = &qualityCheck
	modernRoot.Entries = []gokeepasslib.Entry{entry}
	modern.Content.Root.Groups = []gokeepasslib.Group{modernRoot}
	remote := encodeRehearsal(t, modern)
	var puts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"bellagio-v1"`)
			_, _ = w.Write(remote)
		case http.MethodPut:
			puts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)

	var m Manager
	if err := m.Open(localPath, key); err != nil {
		t.Fatalf("open legacy vault: %v", err)
	}
	err := m.SynchronizeToRemote(webdav.Client{BaseURL: server.URL}, "bellagio.kdbx")
	var incompatible gokeepasslib.ErrKdbxVersionUpgradeRequired
	if !errors.As(err, &incompatible) || puts.Load() != 0 {
		t.Fatalf("mixed-format push: error = %v, PUTs = %d; want format error and no remote writes", err, puts.Load())
	}
	after, err := os.ReadFile(localPath)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("rejected push changed local file or made it unreadable: %v", err)
	}
	if err := m.Save(); err != nil {
		t.Fatalf("save after rejected push: %v", err)
	}
	if err := m.Lock(); err != nil {
		t.Fatalf("lock after rejected push: %v", err)
	}
	if err := m.Unlock(key); err != nil {
		t.Fatalf("unlock after rejected push: %v", err)
	}
	model, err := m.Current()
	if err != nil || len(model.Entries) != 0 {
		t.Fatalf("local model includes unexpected entries after a rejected push: %v", err)
	}
}
