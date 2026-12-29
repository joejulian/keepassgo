package session

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

func TestStaleLifecycleCommitsHaveNoEffects(t *testing.T) {
	var manager Manager
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if _, err := manager.CreateLocal(path, key, vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}, false); err != nil {
		t.Fatal(err)
	}
	stale := manager.LifecycleSnapshot().Revision
	manager.Replace(vault.Model{Entries: []vault.Entry{{ID: "lookout", Title: "Linus on lookout"}}})
	if err := manager.QuickLock(); err != nil {
		t.Fatal(err)
	}
	before := manager.LifecycleSnapshot()
	image := manager.EncodedBytes()
	for _, op := range []struct {
		name string
		call func() error
	}{
		{"open", func() error { return manager.OpenAtRevision(stale, path, key) }},
		{"open remote", func() error { return manager.OpenRemoteAtRevision(stale, webdav.Client{}, "bellagio.kdbx", key) }},
		{"save", func() error { return manager.SaveAtRevision(stale) }},
		{"lock", func() error { return manager.LockAtRevision(stale) }},
		{"unlock", func() error { return manager.UnlockAtRevision(stale, key) }},
	} {
		if err := op.call(); !errors.Is(err, ErrVaultSelectionChanged) {
			t.Errorf("stale %s = %v, want revision conflict", op.name, err)
		}
		if manager.LifecycleSnapshot().Revision != before.Revision || !manager.QuickUnlockAvailable() || !bytes.Equal(image, manager.EncodedBytes()) {
			t.Errorf("stale %s changed the revision, lock, or encrypted image", op.name)
		}
	}
}

func TestPreparedSyncRefreshesLockedAuthorization(t *testing.T) {
	var manager Manager
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if _, err := manager.CreateLocal(path, key, vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}, false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token, secret, err := apitokens.Issue("Linus", "Bellagio browser", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	model := vault.Model{}
	if err := apitokens.Upsert(&model, token); err != nil {
		t.Fatal(err)
	}
	manager.Replace(model)
	snapshot := manager.SnapshotForSynchronization()
	if err := apitokens.Upsert(&model, apitokens.Revoke(token, now)); err != nil {
		t.Fatal(err)
	}
	snapshot.Replace(model)
	prepared, err := PrepareSynchronization(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.QuickLock(); err != nil {
		t.Fatal(err)
	}
	if _, err := apitokens.Authenticate(manager.LifecycleSnapshot().Projection.Tokens, secret, now); err != nil {
		t.Fatalf("Linus token at Quick Lock = %v, want authorized", err)
	}
	if err := manager.ApplyPreparedSynchronization(prepared); err != nil {
		t.Fatal(err)
	}
	locked := manager.LifecycleSnapshot()
	if !locked.Locked || len(locked.Model.Entries) != 0 {
		t.Error("prepared sync exposed the model or released Quick Lock")
	}
	if _, err := apitokens.Authenticate(locked.Projection.Tokens, secret, now); !errors.Is(err, apitokens.ErrDisabledToken) {
		t.Errorf("Linus token after sync while locked = %v, want revoked token rejected", err)
	}
}
