package session

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
)

func TestRecreatedKDBXGroupDoesNotInheritOriginalMetadata(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion41())
	root, _ := rehearsalRoot(db, key)
	crew := gokeepasslib.NewGroup()
	crew.Name, crew.Notes = "Crew", "Meet Rusty at the loading dock"
	root.Groups = []gokeepasslib.Group{crew}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	fixture := encodeRehearsal(t, db)

	for _, tc := range []struct {
		name     string
		remote   bool
		conflict bool
	}{
		{name: "local-save"},
		{name: "webdav-push", remote: true},
		{name: "remote-path-conflict", remote: true, conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bellagio.kdbx")
			if err := os.WriteFile(path, fixture, 0o600); err != nil {
				t.Fatal(err)
			}
			var m Manager
			if err := m.Open(path, key); err != nil {
				t.Fatal(err)
			}
			model, err := m.Current()
			if err != nil {
				t.Fatal(err)
			}
			if err := model.RenameGroup([]string{"keepass", "Crew"}, "Team"); err != nil {
				t.Fatal(err)
			}
			if err := model.CreateGroup([]string{"keepass"}, "Crew"); err != nil {
				t.Fatal(err)
			}
			m.Replace(model)
			remoteFixture := fixture
			if tc.conflict {
				other := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion41())
				otherRoot, _ := rehearsalRoot(other, key)
				peer := gokeepasslib.NewGroup()
				peer.Name, peer.Notes = "Crew", "Linus rehearses the other route"
				otherRoot.Groups = []gokeepasslib.Group{peer}
				other.Content.Root.Groups = []gokeepasslib.Group{otherRoot}
				remoteFixture = encodeRehearsal(t, other)
			}
			saveGroupRenameFixture(t, &m, key.Password, remoteFixture, tc.remote, tc.conflict, crew)
		})
	}
}

func saveGroupRenameFixture(t *testing.T, m *Manager, password string, fixture []byte, remote, conflict bool, crew gokeepasslib.Group) {
	t.Helper()
	var saved []byte
	if remote {
		written := make(chan []byte, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				w.Header().Set("ETag", `"bellagio-v1"`)
				_, _ = w.Write(fixture)
			case http.MethodPut:
				var b bytes.Buffer
				if _, err := b.ReadFrom(r.Body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				written <- b.Bytes()
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		}))
		t.Cleanup(server.Close)
		err := m.SynchronizeToRemote(webdav.Client{BaseURL: server.URL}, "bellagio.kdbx")
		if conflict {
			if err == nil {
				t.Fatal("expected an explicit conflict for the unrelated same-path group")
			}
			select {
			case <-written:
				t.Fatal("remote was overwritten despite a group identity conflict")
			default:
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		select {
		case saved = <-written:
		default:
			t.Fatal("expected remote write")
		}
	} else {
		if err := m.Save(); err != nil {
			t.Fatal(err)
		}
		saved = m.EncodedBytes()
	}
	reopened := decodeSessionKDBX(t, saved, password)
	seen := map[string]bool{}
	for _, group := range reopened.Content.Root.Groups[0].Groups {
		seen[group.Name] = true
		switch group.Name {
		case "Crew":
			if group.Notes != "" || group.UUID == crew.UUID {
				t.Errorf("replacement inherited the original group's notes or UUID")
			}
		case "Team":
			if group.Notes != crew.Notes || group.UUID != crew.UUID {
				t.Errorf("renamed group lost notes or UUID")
			}
		}
	}
	if !seen["Crew"] || !seen["Team"] {
		t.Errorf("save did not retain renamed and replacement groups: %v", seen)
	}
}
