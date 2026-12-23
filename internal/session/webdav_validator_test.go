package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
	"github.com/tobischo/gokeepasslib/v3"
	"google.golang.org/grpc/test/bufconn"
)

const validatorVaultPath = "bellagio.kdbx"

func TestSaveRemoteRefreshesConfiguredValidator(t *testing.T) {
	for _, putTag := range []string{"", `W/"bellagio-weak"`} {
		t.Run("PUT response "+putTag, func(t *testing.T) {
			db, key := groupReviewDatabase()
			client := validatorPeer(t, encodeRehearsal(t, db), []validatorStep{
				{method: http.MethodGet, tag: `"bellagio-opening"`},
				{method: http.MethodPut, tag: `"bellagio-opening"`, putTag: putTag},
				{method: http.MethodGet, tag: `"bellagio-rehearsal"`},
				{method: http.MethodPut, tag: `"bellagio-rehearsal"`, putTag: putTag},
				{method: http.MethodGet, tag: `"bellagio-finale"`},
			})
			var m Manager
			if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
				t.Fatal(err)
			}
			addValidatorGroup(t, &m, "Rehearsal")
			if err := m.SaveRemote(); err != nil {
				t.Fatalf("SaveRemote(Rehearsal) = %v, want success", err)
			}
			addValidatorGroup(t, &m, "Finale")
			if err := m.SaveRemote(); err != nil {
				t.Fatalf("SaveRemote(Finale) = %v, want success with refreshed If-Match", err)
			}
			checkValidatorGroups(t, client, key, "Rehearsal", "Finale")
		})
	}
}

func TestSaveRemoteRefreshesConfiguredValidatorAfterMasterKeyChange(t *testing.T) {
	for _, putTag := range []string{"", `W/"bellagio-weak"`} {
		t.Run("PUT response "+putTag, func(t *testing.T) {
			db, key := groupReviewDatabase()
			nextKey := vault.MasterKey{Password: "bellagio-finale"}
			client := validatorPeer(t, encodeRehearsal(t, db), []validatorStep{
				{method: http.MethodGet, tag: `"bellagio-opening"`},
				{method: http.MethodPut, tag: `"bellagio-opening"`, putTag: putTag},
				{method: http.MethodGet, tag: `"bellagio-rehearsal"`},
				{method: http.MethodPut, tag: `"bellagio-rehearsal"`, putTag: putTag},
				{method: http.MethodGet, tag: `"bellagio-key-changed"`},
				{method: http.MethodPut, tag: `"bellagio-key-changed"`, putTag: putTag},
				{method: http.MethodGet, tag: `"bellagio-finale"`},
			})
			var m Manager
			if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
				t.Fatal(err)
			}
			addValidatorGroup(t, &m, "Rehearsal")
			if err := m.Save(); err != nil {
				t.Fatalf("Save(Rehearsal) = %v, want success", err)
			}
			if err := m.ChangeMasterKey(nextKey); err != nil {
				t.Fatalf("ChangeMasterKey() = %v, want success", err)
			}
			if err := m.Save(); err != nil {
				t.Fatalf("Save(after ChangeMasterKey) = %v, want success with refreshed If-Match", err)
			}
			addValidatorGroup(t, &m, "Finale")
			if err := m.Save(); err != nil {
				t.Fatalf("Save(Finale) = %v, want success with a tag for the newly persisted image", err)
			}
			checkValidatorGroups(t, client, nextKey, "Rehearsal", "Finale")
		})
	}
}

func TestSynchronizeMergesConflictingSiblingsAfterMasterKeyChange(t *testing.T) {
	db, key := groupReviewDatabase()
	_, entry := rehearsalRoot(db, key)
	entry.Values = []gokeepasslib.ValueData{{Key: "Title", Value: gokeepasslib.V{Content: "Bellagio plans"}}}
	db.Content.Root.Groups[0].Entries = append(db.Content.Root.Groups[0].Entries, entry)
	original := encodeRehearsal(t, db)
	peer := reopenRehearsal(t, original, key)
	peerModel := currentGroupReviewModel(t, peer)
	peerModel.Entries[0].Title = "Lookout's plans"
	peer.Replace(peerModel)
	addValidatorGroup(t, peer, "Lookouts")
	client := validatorPeer(t, original, []validatorStep{
		{method: http.MethodGet, tag: `"bellagio-opening"`},
		{method: http.MethodGet, tag: `"bellagio-lookouts"`, image: rehearsalSessionImage(t, peer)},
		{method: http.MethodPut, tag: `"bellagio-lookouts"`, putTag: `"bellagio-merged"`},
		{method: http.MethodGet, tag: `"bellagio-merged"`},
		{method: http.MethodGet, tag: `"bellagio-merged"`},
		{method: http.MethodPut, tag: `"bellagio-merged"`, putTag: `"bellagio-finale"`},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	local := currentGroupReviewModel(t, &m)
	local.Entries[0].Title = "Driver's plans"
	m.Replace(local)
	addValidatorGroup(t, &m, "Drivers")
	nextKey := vault.MasterKey{Password: "bellagio-finale"}
	if err := m.ChangeMasterKey(nextKey); err != nil {
		t.Fatal(err)
	}
	rotated := reopenRehearsal(t, m.EncodedBytes(), nextKey)
	if got := currentGroupReviewModel(t, rotated).Entries[0].Title; got != "Driver's plans" {
		t.Fatalf("rotated local entry = %q, want Driver's plans", got)
	}
	prepared, err := PrepareSynchronization(&m)
	if err != nil {
		t.Fatalf("PrepareSynchronization(after rotation) = %v, want merged siblings", err)
	}
	if err := m.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatal(err)
	}
	if m.previousRemoteKey != nil {
		t.Error("successful rotation sync retained the old remote key")
	}
	image, _, err := client.Open(validatorVaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.LoadKDBXWithKey(bytes.NewReader(image), key); !errors.Is(err, vault.ErrInvalidMasterKey) {
		t.Errorf("decode merged remote with old key = %v, want ErrInvalidMasterKey", err)
	}
	for _, model := range []vault.Model{
		currentGroupReviewModel(t, &m),
		currentGroupReviewModel(t, reopenRehearsal(t, image, nextKey)),
	} {
		if len(model.Entries) != 1 {
			t.Fatalf("merged entry count = %d, want 1", len(model.Entries))
		}
		got := model.Entries[0]
		if got.Title != "Driver's plans" || !slices.ContainsFunc(got.History, func(entry vault.Entry) bool {
			return entry.Title == "Lookout's plans"
		}) {
			t.Errorf("merged entry = %q with %d history entries, want Driver's plans with Lookout's plans in history", got.Title, len(got.History))
		}
		groups := model.ChildGroups([]string{"keepass"})
		if !slices.Contains(groups, "Drivers") || !slices.Contains(groups, "Lookouts") {
			t.Errorf("merged groups = %v, want Drivers and Lookouts", groups)
		}
	}
	if err := m.Synchronize(); err != nil {
		t.Fatalf("Synchronize(again after publishing new key) = %v, want success", err)
	}
}

func TestInterruptedConfiguredGETLatchesValidatorWithoutAdoptingRevision(t *testing.T) {
	db, key := groupReviewDatabase()
	original := encodeRehearsal(t, db)
	peer := reopenRehearsal(t, original, key)
	addValidatorGroup(t, peer, "Lookouts")
	client := validatorPeer(t, original, []validatorStep{
		{method: http.MethodGet},
		{method: http.MethodGet, tag: `"bellagio-lookouts"`, image: rehearsalSessionImage(t, peer), interrupted: true},
		{method: http.MethodGet, image: original},
		{method: http.MethodGet, tag: `"bellagio-restored"`},
		{method: http.MethodPut, tag: `"bellagio-restored"`},
		{method: http.MethodGet},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	addValidatorGroup(t, &m, "Drivers")
	before, encoded, baseline := currentGroupReviewModel(t, &m), m.EncodedBytes(), slices.Clone(m.baseline)
	prepared, err := PrepareSynchronization(&m)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("PrepareSynchronization(interrupted GET) = %v, want io.ErrUnexpectedEOF", err)
	}
	if err := m.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(currentGroupReviewModel(t, &m), before) || !bytes.Equal(m.EncodedBytes(), encoded) ||
		!bytes.Equal(m.baseline, baseline) || !bytes.Equal(m.remoteImage, original) || m.remoteVersion.ETag != "" {
		t.Error("interrupted GET changed the model, persisted images, or saved validator")
	}
	if err := m.SaveRemote(); !errors.Is(err, webdav.ErrConflict) {
		t.Fatalf("SaveRemote(untagged GET after interruption) = %v, want conflict without PUT", err)
	}
	if err := m.SaveRemote(); err != nil {
		t.Fatalf("SaveRemote(verified GET after interruption) = %v, want conditional PUT", err)
	}
	checkValidatorGroups(t, client, key, "Drivers")
}

func TestSynchronizeUsesFetchedConfiguredValidator(t *testing.T) {
	t.Run("already tagged", func(t *testing.T) {
		checkSynchronizeUsesFetchedConfiguredValidator(t, `"bellagio-opening"`)
	})
	t.Run("first strong tag during sync", func(t *testing.T) {
		checkSynchronizeUsesFetchedConfiguredValidator(t, "")
	})
}

func checkSynchronizeUsesFetchedConfiguredValidator(t *testing.T, openingTag string) {
	t.Helper()
	db, key := groupReviewDatabase()
	original := encodeRehearsal(t, db)
	peer := reopenRehearsal(t, original, key)
	addValidatorGroup(t, peer, "Lookouts")
	client := validatorPeer(t, original, []validatorStep{
		{method: http.MethodGet, tag: openingTag},
		{method: http.MethodGet, tag: `"bellagio-lookouts"`, image: rehearsalSessionImage(t, peer)},
		{method: http.MethodPut, tag: `"bellagio-lookouts"`},
		{method: http.MethodGet, tag: `"bellagio-merged"`},
		{method: http.MethodPut, tag: `"bellagio-merged"`},
		{method: http.MethodGet, tag: `"bellagio-finale"`},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	addValidatorGroup(t, &m, "Rehearsal")
	if err := m.Synchronize(); err != nil {
		t.Fatalf("Synchronize(Rehearsal, Lookouts) = %v, want success with fetched If-Match", err)
	}
	addValidatorGroup(t, &m, "Finale")
	if err := m.SaveRemote(); err != nil {
		t.Fatalf("SaveRemote(Finale after synchronization) = %v, want success with refreshed If-Match", err)
	}
	checkValidatorGroups(t, client, key, "Rehearsal", "Lookouts", "Finale")
}

func TestFailedConfiguredSyncKeepsObservedValidatorRequirement(t *testing.T) {
	db, key := groupReviewDatabase()
	original := encodeRehearsal(t, db)
	peer := reopenRehearsal(t, original, key)
	addValidatorGroup(t, peer, "Lookouts")
	peerImage := rehearsalSessionImage(t, peer)
	client := validatorPeer(t, original, []validatorStep{
		{method: http.MethodGet},
		{method: http.MethodGet, tag: `"bellagio-lookouts"`, image: peerImage},
		{method: http.MethodPut, tag: `"bellagio-lookouts"`, putStatus: http.StatusPreconditionFailed},
		{method: http.MethodGet, tag: `"bellagio-lookouts"`},
		{method: http.MethodGet, tag: `"bellagio-restored"`, image: original},
		{method: http.MethodPut, tag: `"bellagio-restored"`},
		{method: http.MethodGet, tag: `"bellagio-finale"`},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	addValidatorGroup(t, &m, "Rehearsal")
	before, encoded, baseline, version := currentGroupReviewModel(t, &m), m.EncodedBytes(), slices.Clone(m.baseline), m.remoteVersion
	if err := m.Synchronize(); !errors.Is(err, webdav.ErrConflict) {
		t.Fatalf("Synchronize(rejected conditional PUT) = %v, want WebDAV conflict", err)
	}
	if !reflect.DeepEqual(currentGroupReviewModel(t, &m), before) || !bytes.Equal(m.EncodedBytes(), encoded) ||
		!bytes.Equal(m.baseline, baseline) || m.remoteVersion != version {
		t.Error("Synchronize(rejected conditional PUT) changed the model, persisted bytes, or saved validator")
	}
	if err := m.Save(); !errors.Is(err, webdav.ErrConflict) {
		t.Fatalf("Save(with different peer bytes after failed sync) = %v, want WebDAV conflict before PUT", err)
	}
	if err := m.Save(); err != nil {
		t.Fatalf("Save(with exact persisted bytes restored) = %v, want success with refreshed If-Match", err)
	}
	checkValidatorGroups(t, client, key, "Rehearsal")
}

func TestFailedPreparedConfiguredSyncIgnoresReopenedBinding(t *testing.T) {
	db, key := groupReviewDatabase()
	client := validatorPeer(t, encodeRehearsal(t, db), []validatorStep{
		{method: http.MethodGet},
		{method: http.MethodGet, tag: `"bellagio-lookouts"`},
		{method: http.MethodPut, tag: `"bellagio-lookouts"`, putStatus: http.StatusPreconditionFailed},
		{method: http.MethodGet},
		{method: http.MethodPut},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareSynchronization(m.SnapshotForSynchronization())
	if !errors.Is(err, webdav.ErrConflict) {
		t.Fatalf("PrepareSynchronization(rejected conditional PUT) = %v, want WebDAV conflict", err)
	}
	if m.requireRemoteETag {
		t.Error("PrepareSynchronization() changed the live binding before applying the result")
	}
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatalf("OpenRemote(reopen untagged binding) = %v, want success", err)
	}
	if err := m.ApplyPreparedSynchronization(prepared); err != nil {
		t.Errorf("ApplyPreparedSynchronization(stale failure) = %v, want no error", err)
	}
	if err := m.Save(); err != nil {
		t.Fatalf("Save(reopened untagged binding) = %v, want legacy save unaffected by the old result", err)
	}
}

func TestPreparedConfiguredSyncAppliesOnlyToCurrentBinding(t *testing.T) {
	for _, tt := range []struct {
		name   string
		reopen bool
		lock   bool
	}{
		{name: "matching unlocked binding"},
		{name: "matching locked binding", lock: true},
		{name: "reopened unlocked binding", reopen: true},
		{name: "reopened locked binding", reopen: true, lock: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, key := groupReviewDatabase()
			original := encodeRehearsal(t, db)
			steps := []validatorStep{
				{method: http.MethodGet},
				{method: http.MethodGet, tag: `"bellagio-rehearsal"`},
				{method: http.MethodPut, tag: `"bellagio-rehearsal"`, putTag: `"bellagio-finale"`},
			}
			if tt.reopen {
				steps = append(steps, validatorStep{method: http.MethodGet, image: original})
			}
			client := validatorPeer(t, original, steps)
			var m Manager
			if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
				t.Fatalf("OpenRemote(Bellagio) = %v, want success", err)
			}
			snapshot := m.SnapshotForSynchronization()
			addValidatorGroup(t, snapshot, "Lookouts")
			prepared, err := PrepareSynchronization(snapshot)
			if err != nil {
				t.Fatalf("PrepareSynchronization(Lookouts) = %v, want success", err)
			}
			if tt.reopen {
				if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
					t.Fatalf("OpenRemote(same Bellagio target) = %v, want success", err)
				}
			}
			if tt.lock {
				if err := m.Lock(); err != nil {
					t.Fatalf("Lock(Bellagio) = %v, want success", err)
				}
			}
			wantEncoded, wantBaseline, wantRemote := m.EncodedBytes(), m.baseline, m.remoteImage
			wantVersion, wantValidator := m.remoteVersion, m.requireRemoteETag
			if !tt.reopen {
				wantEncoded, wantBaseline, wantRemote = prepared.manager.EncodedBytes(), prepared.manager.baseline, prepared.manager.remoteImage
				wantVersion, wantValidator = webdav.Version{ETag: `"bellagio-finale"`}, true
			}
			var wantErr error
			if tt.reopen {
				wantErr = ErrSynchronizationTargetChanged
			}
			if err := m.ApplyPreparedSynchronization(prepared); !errors.Is(err, wantErr) {
				t.Errorf("ApplyPreparedSynchronization(%s) = %v, want %v", tt.name, err, wantErr)
			}
			if got := m.IsLocked(); got != tt.lock {
				t.Errorf("IsLocked() after applying Bellagio sync = %t, want %t", got, tt.lock)
			}
			if !bytes.Equal(m.EncodedBytes(), wantEncoded) ||
				!bytes.Equal(m.baseline, wantBaseline) || !bytes.Equal(m.remoteImage, wantRemote) {
				t.Errorf("applying Bellagio sync kept the wrong encoded image, merge baseline, or remote image (%s)", tt.name)
			}
			if m.remoteVersion != wantVersion || m.requireRemoteETag != wantValidator {
				t.Errorf("Bellagio remote revision, validator requirement = %v, %t, want %v, %t",
					m.remoteVersion, m.requireRemoteETag, wantVersion, wantValidator)
			}
			if m.IsLocked() {
				if err := m.Unlock(key); err != nil {
					t.Fatalf("Unlock(Bellagio) after apply = %v, want success", err)
				}
			}
			groups := currentGroupReviewModel(t, &m).ChildGroups([]string{"keepass"})
			if got := slices.Contains(groups, "Lookouts"); got != !tt.reopen {
				t.Errorf("Bellagio model contains Lookouts = %t, want %t", got, !tt.reopen)
			}
		})
	}
}

func TestConfiguredRemoteWriteRejectsUnverifiedRevision(t *testing.T) {
	tests := []struct {
		name       string
		tag        string
		peerEdited bool
		run        func(*Manager) error
	}{
		{name: "save after missing GET tag", run: (*Manager).SaveRemote},
		{name: "save after weak GET tag", tag: `W/"bellagio-rehearsal"`, run: (*Manager).SaveRemote},
		{name: "save after different bytes with strong tag", tag: `"bellagio-lookouts"`, peerEdited: true, run: (*Manager).SaveRemote},
		{name: "synchronize after missing GET tag", run: (*Manager).Synchronize},
		{name: "synchronize after weak GET tag", tag: `W/"bellagio-rehearsal"`, run: (*Manager).Synchronize},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, key := groupReviewDatabase()
			original := encodeRehearsal(t, db)
			fetched := validatorStep{method: http.MethodGet, tag: tt.tag}
			if tt.peerEdited {
				peer := reopenRehearsal(t, original, key)
				addValidatorGroup(t, peer, "Lookouts")
				fetched.image = rehearsalSessionImage(t, peer)
			}
			client := validatorPeer(t, original, []validatorStep{
				{method: http.MethodGet, tag: `"bellagio-opening"`},
				{method: http.MethodPut, tag: `"bellagio-opening"`},
				fetched,
			})
			var m Manager
			if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
				t.Fatal(err)
			}
			if err := m.SaveRemote(); err != nil {
				t.Fatal(err)
			}
			addValidatorGroup(t, &m, "Unpublished")
			before, version := slices.Clone(m.baseline), m.remoteVersion
			if err := tt.run(&m); !errors.Is(err, webdav.ErrConflict) {
				t.Errorf("%s = %v, want WebDAV conflict before PUT", tt.name, err)
			}
			if !bytes.Equal(m.baseline, before) || !bytes.Equal(m.EncodedBytes(), before) || m.remoteVersion != version {
				t.Errorf("%s changed the saved revision on conflict", tt.name)
			}
			if !slices.Contains(currentGroupReviewModel(t, &m).ChildGroups([]string{"keepass"}), "Unpublished") {
				t.Errorf("%s lost the unsaved group on conflict", tt.name)
			}
		})
	}
}

func TestOpenRemoteRepairRetainsConfiguredValidator(t *testing.T) {
	key := vault.MasterKey{Password: "eleven-person-crew"}
	client := validatorPeer(t, legacyKeePassGOVaultBytes(t, key.Password), []validatorStep{
		{method: http.MethodGet, tag: `"bellagio-legacy"`},
		{method: http.MethodPut, tag: `"bellagio-legacy"`},
		{method: http.MethodGet, tag: `"bellagio-repaired"`},
		{method: http.MethodPut, tag: `"bellagio-repaired"`},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveRemote(); err != nil {
		t.Fatalf("SaveRemote(after untagged repair PUT) = %v, want success with refreshed If-Match", err)
	}
}

func TestSaveRemoteKeepsUntaggedLegacyBehavior(t *testing.T) {
	db, key := groupReviewDatabase()
	client := validatorPeer(t, encodeRehearsal(t, db), []validatorStep{
		{method: http.MethodGet},
		{method: http.MethodPut},
		{method: http.MethodPut},
		{method: http.MethodGet},
	})
	var m Manager
	if err := m.OpenRemote(client, validatorVaultPath, key); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"Rehearsal", "Finale"} {
		addValidatorGroup(t, &m, group)
		if err := m.SaveRemote(); err != nil {
			t.Fatalf("SaveRemote(%s, untagged server) = %v, want success", group, err)
		}
	}
	checkValidatorGroups(t, client, key, "Rehearsal", "Finale")
}

func addValidatorGroup(t *testing.T, m *Manager, group string) {
	t.Helper()
	model := currentGroupReviewModel(t, m)
	if err := model.CreateGroup([]string{"keepass"}, group); err != nil {
		t.Fatal(err)
	}
	m.Replace(model)
}

func checkValidatorGroups(t *testing.T, client webdav.Client, key vault.MasterKey, groups ...string) {
	t.Helper()
	image, _, err := client.Open(validatorVaultPath)
	if err != nil {
		t.Fatalf("GET after remote writes: %v", err)
	}
	model, err := vault.LoadKDBXWithKey(bytes.NewReader(image), key)
	if err != nil {
		t.Fatalf("decode GET after remote writes: %v", err)
	}
	for _, group := range groups {
		if !slices.Contains(model.ChildGroups([]string{"Bellagio"}), group) {
			t.Errorf("GET after remote writes missing Bellagio group %q", group)
		}
	}
}

type validatorStep struct {
	method      string
	tag         string // GET response ETag or required PUT If-Match
	putTag      string
	putStatus   int    // non-success overrides the normal PUT without replacing the image
	image       []byte // optional peer write before this GET reply
	interrupted bool
}

func validatorPeer(t *testing.T, image []byte, steps []validatorStep) webdav.Client {
	t.Helper()
	var mu sync.Mutex
	next := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if next == len(steps) {
			t.Errorf("unexpected extra %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		step := steps[next]
		next++
		if r.Method != step.method || r.URL.Path != "/"+validatorVaultPath {
			t.Errorf("request = %s %s, want %s /%s", r.Method, r.URL.Path, step.method, validatorVaultPath)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Method == http.MethodGet {
			if step.tag != "" {
				w.Header().Set("ETag", step.tag)
			}
			if step.image != nil {
				image = step.image
			}
			if step.interrupted {
				// Even a decodable prefix must not count as a complete HTTP body.
				w.Header().Set("Content-Length", strconv.Itoa(len(image)+1))
			}
			if _, err := w.Write(image); err != nil {
				t.Errorf("write GET response: %v", err)
			}
			return
		}
		if got := r.Header.Get("If-Match"); got != step.tag {
			t.Errorf("PUT If-Match = %q, want %q", got, step.tag)
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if step.putStatus != 0 {
			w.WriteHeader(step.putStatus)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read PUT body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		image = body
		if step.putTag != "" {
			w.Header().Set("ETag", step.putTag)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	// Exercise actual HTTP requests and responses without opening a socket.
	listener := bufconn.Listen(64 << 10)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		},
	}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		if err := server.Close(); err != nil {
			t.Errorf("close WebDAV test server: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("WebDAV test server = %v, want server closed", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if next != len(steps) {
			t.Errorf("server received %d of %d expected WebDAV requests", next, len(steps))
		}
	})
	return webdav.Client{
		BaseURL:    "http://bellagio.example.invalid",
		HTTPClient: &http.Client{Transport: transport, Timeout: 5 * time.Second},
	}
}
