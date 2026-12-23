package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"github.com/tobischo/gokeepasslib/v3"
)

func TestDamagedRootAndSplitMetadataDoNotEraseProfiles(t *testing.T) {
	t.Parallel()
	key := vault.MasterKey{Password: "synthetic rehearsal"}
	profile := vault.RemoteProfile{ID: "local", Name: "Local rehearsal"}
	image := func(t *testing.T, items ...vault.RemoteProfile) []byte {
		t.Helper()
		db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
		root, _ := rehearsalRoot(db, key)
		root.UUID = gokeepasslib.UUID{}
		db.Content.Root.Groups = []gokeepasslib.Group{root}
		for _, item := range items {
			payload, err := json.Marshal([]vault.RemoteProfile{item})
			if err != nil {
				t.Fatal(err)
			}
			db.Content.Meta.CustomData = append(db.Content.Meta.CustomData, gokeepasslib.CustomData{
				Key: "keepassgo.remoteProfiles", Value: string(payload),
			})
		}
		return encodeRehearsal(t, db)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.kdbx")
	write := func(content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(image(t, profile))
	var current Manager
	if err := current.Open(path, key); err != nil {
		t.Fatal(err)
	}
	write(image(t))
	if err := current.Synchronize(); err != nil {
		t.Fatal(err)
	}
	model, err := current.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := model.RemoteProfileByID(profile.ID); got != profile || err != nil {
		t.Errorf("damaged root replacement: profile = %v, %v; want preserved", got, err)
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	persisted, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := persisted.RemoteProfileByID(profile.ID); got != profile || err != nil {
		t.Errorf("profile after damaged root repair and reopen = %v, %v; want preserved", got, err)
	}
	if !model.RemoveRemoteProfileByID(profile.ID) {
		t.Fatal("profile missing before deletion")
	}
	current.Replace(model)
	if err := current.Synchronize(); err != nil {
		t.Fatal(err)
	}
	if got, err := current.Current(); err != nil || len(got.RemoteProfiles) != 0 {
		t.Fatalf("profile deletion after repaired-root save = %v, %v; want deleted", got.RemoteProfiles, err)
	}
	for _, second := range []vault.RemoteProfile{profile, {ID: profile.ID, Name: "Other definition"}} {
		ambiguous := image(t, profile, second)
		write(ambiguous)
		if err := current.Synchronize(); !errors.Is(err, ErrRemoteProfileConflict) {
			t.Fatalf("split duplicate profile definitions: sync = %v; want profile conflict", err)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, ambiguous) {
			t.Fatalf("ambiguous replacement was changed: read error %v", err)
		}
	}
}

func TestLocalSyncDoesNotTrustReplacementVaultForProfileDeletion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "vault.kdbx")
	key := vault.MasterKey{Password: "synthetic rehearsal"}
	profile := vault.RemoteProfile{ID: "local", Name: "Local rehearsal"}
	writeKDBXTestFile(t, path, vault.Model{RemoteProfiles: []vault.RemoteProfile{profile}}, key)
	var current Manager
	if err := current.Open(path, key); err != nil {
		t.Fatal(err)
	}
	writeKDBXTestFile(t, path, vault.Model{}, key)
	if err := current.Synchronize(); err != nil {
		t.Fatal(err)
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	model, err := reopened.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := model.RemoteProfileByID(profile.ID); got != profile || err != nil {
		t.Errorf("profile after replacement sync = %v, %v; want preserved profile", got, err)
	}
}

func TestProfileConflictLeavesLocalAndPeerImagesUntouched(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, other := filepath.Join(dir, "vault.kdbx"), filepath.Join(dir, "other.kdbx")
	key := vault.MasterKey{Password: "synthetic rehearsal"}
	profile := vault.RemoteProfile{ID: "conflicting", Name: "Local definition"}
	different := vault.RemoteProfile{ID: profile.ID, Name: "Peer definition"}
	writeKDBXTestFile(t, path, vault.Model{RemoteProfiles: []vault.RemoteProfile{profile}}, key)
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, _ := rehearsalRoot(db, key)
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	payload, err := json.Marshal([]vault.RemoteProfile{profile, different})
	if err != nil {
		t.Fatal(err)
	}
	db.Content.Meta.CustomData = []gokeepasslib.CustomData{{Key: "keepassgo.remoteProfiles", Value: string(payload)}}
	if err := os.WriteFile(other, encodeRehearsal(t, db), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		image, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return image
	}
	localImage, peerImage := read(path), read(other)
	var current Manager
	if err := current.Open(path, key); err != nil {
		t.Fatal(err)
	}
	for _, sync := range []func(string) error{current.SynchronizeFromLocal, current.SynchronizeToLocal} {
		if err := sync(other); !errors.Is(err, ErrRemoteProfileConflict) {
			t.Fatalf("sync with inconsistent duplicate profiles = %v; want conflict", err)
		}
		if !bytes.Equal(read(path), localImage) || !bytes.Equal(read(other), peerImage) {
			t.Fatal("sync changed an image despite the profile conflict")
		}
		if !bytes.Equal(current.EncodedBytes(), localImage) {
			t.Fatal("sync changed the current encoded image despite the profile conflict")
		}
	}
}

func TestMalformedProfileMetadataRejectsSyncBeforeWriting(t *testing.T) {
	t.Parallel()
	key := vault.MasterKey{Password: "synthetic rehearsal"}
	profile := vault.RemoteProfile{ID: "local", Name: "Local rehearsal"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, _ := rehearsalRoot(db, key)
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	profiles, err := json.Marshal([]vault.RemoteProfile{profile})
	if err != nil {
		t.Fatal(err)
	}
	db.Content.Meta.CustomData = []gokeepasslib.CustomData{{Key: "keepassgo.remoteProfiles", Value: string(profiles)}}
	path := filepath.Join(t.TempDir(), "vault.kdbx")
	if err := os.WriteFile(path, encodeRehearsal(t, db), 0o600); err != nil {
		t.Fatal(err)
	}
	var current Manager
	if err := current.Open(path, key); err != nil {
		t.Fatal(err)
	}
	for _, malformed := range []string{"[{", "[null]", "[{}]"} {
		db.Content.Meta.CustomData[0].Value = malformed
		broken := encodeRehearsal(t, db)
		if err := os.WriteFile(path, broken, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := current.Synchronize(); !errors.Is(err, vault.ErrRemoteProfileMetadata) {
			t.Fatalf("synchronize malformed profile metadata %q = %v; want metadata error", malformed, err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, broken) {
			t.Fatalf("synchronize rewrote malformed image %q: read error %v", malformed, err)
		}
	}
}

func TestRecreatingMissingVaultRejectsDuplicateRemoteProfiles(t *testing.T) {
	t.Parallel()
	key := vault.MasterKey{Password: "synthetic rehearsal"}
	path := filepath.Join(t.TempDir(), "missing.kdbx")
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, _ := rehearsalRoot(db, key)
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	db.Content.Meta.CustomData = []gokeepasslib.CustomData{{
		Key: "keepassgo.remoteProfiles", Value: `[{"ID":"overlap","Name":"One"},{"ID":"overlap","Name":"Two"}]`,
	}}
	if err := os.WriteFile(path, encodeRehearsal(t, db), 0o600); err != nil {
		t.Fatal(err)
	}
	var current Manager
	if err := current.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(filepath.Dir(path), "retained.kdbx")); err != nil {
		t.Fatal(err)
	}
	if err := current.Synchronize(); !errors.Is(err, vault.ErrRemoteProfileMetadata) {
		t.Fatalf("synchronize missing file with duplicate metadata = %v; want metadata error", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid vault should not have been recreated: stat error %v", err)
	}
}

func TestExplicitFileSyncRetainsProfilesFromBothVaults(t *testing.T) {
	t.Parallel()
	for _, direction := range []string{"pull", "push"} {
		t.Run(direction, func(t *testing.T) {
			dir := t.TempDir()
			currentPath, peerPath := filepath.Join(dir, "current.kdbx"), filepath.Join(dir, "peer.kdbx")
			key := vault.MasterKey{Password: "synthetic rehearsal"}
			ours := vault.RemoteProfile{ID: "local", Name: "Local rehearsal", Backend: vault.RemoteBackendWebDAV}
			theirs := vault.RemoteProfile{ID: "peer", Name: "Peer rehearsal", Backend: vault.RemoteBackendWebDAV}
			writeKDBXTestFile(t, currentPath, vault.Model{RemoteProfiles: []vault.RemoteProfile{ours}}, key)
			writeKDBXTestFile(t, peerPath, vault.Model{RemoteProfiles: []vault.RemoteProfile{theirs}}, key)
			var current Manager
			if err := current.Open(currentPath, key); err != nil {
				t.Fatal(err)
			}
			destination := currentPath
			if direction == "pull" {
				if err := current.SynchronizeFromLocal(peerPath); err != nil {
					t.Fatal(err)
				}
			} else {
				destination = peerPath
				if err := current.SynchronizeToLocal(peerPath); err != nil {
					t.Fatal(err)
				}
			}
			var reopened Manager
			if err := reopened.Open(destination, key); err != nil {
				t.Fatal(err)
			}
			got, err := reopened.Current()
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []vault.RemoteProfile{ours, theirs} {
				if profile, err := got.RemoteProfileByID(want.ID); profile != want || err != nil {
					t.Errorf("reopen after %s: profile %q = %v, %v; want %v", direction, want.ID, profile, err, want)
				}
			}
		})
	}
}

func TestReconcileRemoteProfileRevisions(t *testing.T) {
	t.Parallel()
	base := vault.RemoteProfile{ID: "plans", Name: "Plans"}
	local := vault.RemoteProfile{ID: base.ID, Name: "Local plans"}
	peer := vault.RemoteProfile{ID: base.ID, Name: "Peer plans"}
	another := vault.RemoteProfile{ID: "rehearsal", Name: "Rehearsal"}
	only := func(profile vault.RemoteProfile) []vault.RemoteProfile { return []vault.RemoteProfile{profile} }
	for _, tc := range []struct {
		name              string
		base, local, peer []vault.RemoteProfile
		shared            bool
		want              []vault.RemoteProfile
		conflict          bool
	}{
		{name: "preserve edit", base: only(base), local: only(local), peer: only(base), shared: true, want: only(local)},
		{name: "accept peer edit", base: only(base), local: only(base), peer: only(peer), shared: true, want: only(peer)},
		{name: "keep independent additions", local: only(local), peer: only(another), shared: true, want: []vault.RemoteProfile{another, local}},
		{name: "retain local deletion", base: only(base), peer: only(base), shared: true},
		{name: "retain peer deletion", base: only(base), local: only(base), shared: true},
		{name: "deletion versus edit", base: only(base), peer: only(peer), shared: true, conflict: true},
		{name: "both edited", base: only(base), local: only(local), peer: only(peer), shared: true, conflict: true},
		{name: "independent absence is not deletion", local: only(local), want: only(local)},
		{name: "independent disagreement", local: only(local), peer: only(peer), conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mergeRemoteProfiles(tc.base, tc.local, tc.peer, tc.shared)
			if tc.conflict {
				if !errors.Is(err, ErrRemoteProfileConflict) || got != nil {
					t.Fatalf("merge = %v, %v; want conflict and no output", got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("merge = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
