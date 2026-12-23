package appui

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func finishSharedVaultDecisionForTest(t *testing.T, u *ui, revision uint64) {
	t.Helper()
	offer := u.sharedVaultInbox.current
	if offer == nil || offer.result == nil {
		t.Fatal("startSharedVaultDecision did not start work on the current offer")
	}
	select {
	case result := <-offer.result:
		ready := make(chan sharedVaultResult, 1)
		ready <- result
		offer.result = ready
		u.processSharedVaultInbox(revision)
	case <-time.After(5 * time.Second):
		t.Fatal("startSharedVaultDecision did not complete within 5 seconds")
	}
}

func TestWarmSharedVaultKeepsExactOfferAndActiveDraft(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	paths := defaultStatePaths(dir)
	destinationDir := filepath.Join(dir, "Bellagio")
	paths.DefaultSaveAsPath = filepath.Join(destinationDir, "vault.kdbx")
	active := &uiSession{model: vault.Model{Groups: [][]string{{"Bellagio"}}}}
	u := newUIWithState("phone", active, paths)
	u.setSelectedVaultPath(filepath.Join(dir, "Bellagio.kdbx"))
	currentVaultPath := u.vaultPath.Text()
	u.editingEntry = true
	u.state.Dirty = true
	u.entryTitle.SetText("Basher's unfinished draft")
	u.processSharedVaultInbox(0)
	if u.sharedVaultInbox.current != nil {
		t.Fatal("processSharedVaultInbox(0) found an offer before delivery")
	}

	if err := os.Mkdir(paths.SharedVaultInboxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	stage := func(id, name, payload string) string {
		t.Helper()
		path := filepath.Join(paths.SharedVaultInboxPath, id)
		data := append([]byte{byte(len(name))}, []byte(name+payload)...)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	stage("vault-0.partial", "Tess.kdbx", "incomplete")
	first := stage("vault-2.item", "Rusty.kdbx", "Rusty's copy")
	u.processSharedVaultInbox(1)
	offer := u.sharedVaultInbox.current
	if offer == nil || offer.path != first || offer.name != "Rusty.kdbx" {
		t.Fatal("first warm frame did not offer Rusty's completed share")
	}
	second := stage("vault-1.item", "Linus.kdbx", "Linus's copy")
	u.processSharedVaultInbox(2)
	if u.sharedVaultInbox.current != offer {
		t.Fatal("second arrival replaced the first visible offer")
	}

	// A file in place of the destination directory makes this attempt fail.
	if err := os.WriteFile(destinationDir, []byte("Bellagio"), 0o600); err != nil {
		t.Fatal(err)
	}
	u.startSharedVaultDecision(offer, true)
	finishSharedVaultDecisionForTest(t, u, 2)
	if u.sharedVaultInbox.current != offer || offer.message == "" {
		t.Fatal("failed import did not retain the exact item with retry feedback")
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("failed import removed Rusty's source: %v", err)
	}
	if err := os.Remove(destinationDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(destinationDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(destinationDir, "Rusty.kdbx")
	if err := os.WriteFile(existing, []byte("existing vault"), 0o600); err != nil {
		t.Fatal(err)
	}
	u.startSharedVaultDecision(offer, true)
	finishSharedVaultDecisionForTest(t, u, 2)
	assertSharedVaultFile(t, existing, "existing vault")
	assertSharedVaultFile(t, filepath.Join(destinationDir, "Rusty-2.kdbx"), "Rusty's copy")
	if next := u.sharedVaultInbox.current; next == nil || next.path != second || next.name != "Linus.kdbx" {
		t.Fatal("successful retry did not advance to Linus's unchanged staged item")
	}
	u.startSharedVaultDecision(offer, false) // An event for Rusty's controls cannot discard Linus.
	if u.sharedVaultInbox.current.result != nil {
		t.Fatal("stale decision started work on a different offer")
	}
	u.startSharedVaultDecision(u.sharedVaultInbox.current, false)
	finishSharedVaultDecisionForTest(t, u, 2)
	for _, path := range []string{first, second, filepath.Join(destinationDir, "Linus.kdbx")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("Stat(%s) = %v, want not exist", filepath.Base(path), err)
		}
	}
	if u.sharedVaultInbox.current != nil {
		t.Error("incomplete share was offered after the two completed items")
	}
	if u.state.Session != active || u.vaultPath.Text() != currentVaultPath ||
		!u.state.Dirty || !u.editingEntry || u.entryTitle.Text() != "Basher's unfinished draft" {
		t.Error("share receipt, import, or discard changed the active session or draft")
	}
}

func TestColdSharedVaultInboxOffersPublishedItemWithoutImporting(t *testing.T) {
	t.Parallel()
	paths := defaultStatePaths(t.TempDir())
	if err := os.Mkdir(paths.SharedVaultInboxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "Bellagio.kdbx"
	path := filepath.Join(paths.SharedVaultInboxPath, "vault-1.item")
	if err := os.WriteFile(path, append([]byte{byte(len(name))}, []byte(name+"Bellagio copy")...), 0o600); err != nil {
		t.Fatal(err)
	}
	u := newUIWithState("phone", &uiSession{}, paths)
	u.processSharedVaultInbox(0) // No native signal is needed after a cold launch.
	if offer := u.sharedVaultInbox.current; offer == nil || offer.path != path || offer.name != name {
		t.Fatal("processSharedVaultInbox(0) did not offer Bellagio's saved share")
	}
	target := filepath.Join(filepath.Dir(paths.DefaultSaveAsPath), name)
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stat(Bellagio import before consent) = %v, want not exist", err)
	}
}

func assertSharedVaultFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if string(data) != want || err != nil {
		t.Errorf("ReadFile(%s) = %q, %v; want %q", filepath.Base(path), data, err, want)
	}
}
