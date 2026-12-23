package appui

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		t.Skip("Android import publication requires Linux no-replace rename")
	}
	dir := t.TempDir()
	paths := defaultStatePaths(dir)
	destinationDir := filepath.Join(dir, "Bellagio")
	paths.DefaultSaveAsPath = filepath.Join(destinationDir, "vault.kdbx")
	active := &uiSession{model: vault.Model{Groups: [][]string{{"Bellagio"}}}}
	u := newUIWithState("phone", active, paths)
	u.setSelectedVaultPath(filepath.Join(dir, "Bellagio.kdbx"))
	currentVaultPath := u.vaultPath.Text()
	u.noteRecentVault(currentVaultPath)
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
	restarted := newUIWithState("phone", &uiSession{}, paths)
	copyPath := filepath.Join(destinationDir, "Rusty-2.kdbx")
	if restarted.vaultPath.Text() != currentVaultPath || !restarted.unopenedRecentVaults[copyPath] ||
		!restarted.showLifecycleRecentVaults(restarted.showLocalVaultChooser()) {
		t.Errorf("startup after importing Rusty: selected %q, recents %v; want Bellagio selected and Rusty listed unopened",
			restarted.vaultPath.Text(), restarted.recentVaults)
	}
}

func TestSharedVaultCompletionRestartsAtEachPhase(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		t.Skip("Android import publication requires Linux no-replace rename")
	}
	phases := []string{"reserved", "published", "recents-written", "cleanup-authorized", "source-removed", "finished"}
	for last, phase := range phases {
		t.Run(phase, func(t *testing.T) {
			paths, item := stageRustyShare(t)
			dir := filepath.Dir(paths.DefaultSaveAsPath)
			before := newUIWithState("phone", &uiSession{}, paths)
			c, err := reserveShareCompletion(item, rustyShareIdentity(t, item), false, dir, "")
			if err != nil {
				t.Fatalf("reserveShareCompletion(Rusty) = %v, want success", err)
			}
			advance := []func() error{
				func() error { return c.publish(item) },
				func() error { return before.recordSavedShare(c.Target) },
				func() error {
					c.Recorded = true
					return c.save(item, os.Rename)
				},
				func() error { return os.Remove(item) },
				func() error { return c.cleanup(item, "") },
			}
			for i := 0; i < last; i++ {
				if err := advance[i](); err != nil {
					t.Fatalf("advance Rusty to %s = %v, want success", phases[i+1], err)
				}
			}

			after := newUIWithState("phone", &uiSession{}, paths)
			after.processSharedVaultInbox(0)
			if phase != "finished" {
				finishSharedVaultDecisionForTest(t, after, 0)
			}
			if offer := after.sharedVaultInbox.current; offer != nil {
				t.Fatalf("recover Rusty after %s left offer: %s", phase, offer.message)
			}
			// Reload again: both the copy's listing and its unopened state
			// must come from durable state, not the recovery UI instance.
			reopened := newUIWithState("phone", &uiSession{}, paths)
			if got := reopened.vaultPath.Text(); got != "" {
				t.Errorf("startup selection after %s = %q, want no vault", phase, got)
			}
			if !reopened.shouldShowLifecycleSetup() || !reopened.showLifecycleRecentVaults(reopened.showLocalVaultChooser()) ||
				!slices.Equal(reopened.recentVaults, []string{c.Target}) ||
				!reopened.unopenedRecentVaults[c.Target] || !reopened.recentVaultUsedAt[c.Target].IsZero() {
				t.Errorf("startup recents after %s = %v, want exactly the unopened Rusty copy", phase, reopened.recentVaults)
			}
			assertSharedVaultFile(t, c.Target, "Rusty's copy")
			if err := verifyShareFile(c.Target, c.Output); err != nil {
				t.Errorf("verify reserved Rusty output after %s = %v, want original identity", phase, err)
			}
			if got, err := filepath.Glob(filepath.Join(dir, "*.kdbx")); err != nil || !slices.Equal(got, []string{c.Target}) {
				t.Errorf("vault files after %s = %v, %v; want only reserved Rusty copy", phase, got, err)
			}
			for _, path := range []string{item, item + sharedCompletionSuffix, c.Stage} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Lstat(%s) after %s = %v, want absent", filepath.Base(path), phase, err)
				}
			}

			active := filepath.Join(dir, "Bellagio.kdbx")
			reopened.noteRecentVault(active)
			withDefault := newUIWithState("phone", &uiSession{}, paths)
			if got := withDefault.vaultPath.Text(); got != active || !withDefault.showLifecycleRecentVaults(withDefault.showLocalVaultChooser()) {
				t.Errorf("startup with Bellagio selected = %q, want Bellagio and the saved-copy chooser", got)
			}
			withDefault.noteRecentVault(c.Target) // The bookkeeping used by a successful open.
			opened := newUIWithState("phone", &uiSession{}, paths)
			if got := opened.vaultPath.Text(); got != c.Target || opened.unopenedRecentVaults[c.Target] {
				t.Errorf("startup after opening Rusty = %q, want Rusty as an opened vault", got)
			}
		})
	}
}

func TestSharedVaultRecoveryRejectsOccupiedReservedTarget(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		t.Skip("Android import publication requires Linux no-replace rename")
	}
	paths, item := stageRustyShare(t)
	dir := filepath.Dir(paths.DefaultSaveAsPath)
	c, err := reserveShareCompletion(item, rustyShareIdentity(t, item), false, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	// Even an independently created output with identical bytes is not ours.
	if err := os.WriteFile(c.Target, []byte("Rusty's copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := newUIWithState("phone", &uiSession{}, paths)
	reopened.processSharedVaultInbox(0)
	finishSharedVaultDecisionForTest(t, reopened, 0)
	offer := reopened.sharedVaultInbox.current
	if offer == nil || offer.message == "" || !offer.completing || len(reopened.recentVaults) != 0 {
		t.Fatal("recovery with an occupied reservation did not fail closed")
	}
	reopened.startSharedVaultDecision(offer, false)
	if offer.result != nil {
		t.Error("discard started on an accepted import")
	}
	assertSharedVaultFile(t, c.Target, "Rusty's copy")
	assertSharedVaultFile(t, c.Stage, "Rusty's copy")
	if err := verifyShareFile(item, c.Source); err != nil {
		t.Errorf("verify Rusty inbox item after conflict = %v, want unchanged", err)
	}
}

func TestSharedVaultRecoveryRejectsLostPublishedTarget(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		t.Skip("Android import publication requires Linux no-replace rename")
	}
	paths, item := stageRustyShare(t)
	c, err := reserveShareCompletion(item, rustyShareIdentity(t, item), false, filepath.Dir(paths.DefaultSaveAsPath), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.publish(item); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c.Target); err != nil {
		t.Fatal(err)
	}
	reopened := newUIWithState("phone", &uiSession{}, paths)
	reopened.processSharedVaultInbox(0)
	finishSharedVaultDecisionForTest(t, reopened, 0)
	if offer := reopened.sharedVaultInbox.current; offer == nil || offer.message == "" || len(reopened.recentVaults) != 0 {
		t.Fatal("recovery with a lost output did not reject the missing identity")
	}
	if err := verifyShareFile(item, c.Source); err != nil {
		t.Errorf("verify Rusty inbox item after output loss = %v, want unchanged", err)
	}
	if _, err := os.Lstat(c.Target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Lstat(Rusty output after loss) = %v, want absent", err)
	}
}

func TestSharedVaultRecoveryRetainsSourceWhenRecentsCannotBeSaved(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		t.Skip("Android import publication requires Linux no-replace rename")
	}
	paths, item := stageRustyShare(t)
	if err := os.Mkdir(paths.RecentVaultsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	u := newUIWithState("phone", &uiSession{}, paths)
	u.processSharedVaultInbox(0)
	u.startSharedVaultDecision(u.sharedVaultInbox.current, true)
	finishSharedVaultDecisionForTest(t, u, 0)
	c, err := loadShareCompletion(item, filepath.Dir(paths.DefaultSaveAsPath))
	if err != nil || c.Recorded {
		t.Fatalf("loadShareCompletion(Rusty after recents failure) = %+v, %v; want pending", c, err)
	}
	if err := verifyShareFile(item, c.Source); err != nil {
		t.Errorf("verify Rusty source after recents failure = %v, want unchanged", err)
	}
	if err := verifyShareFile(c.Target, c.Output); err != nil {
		t.Errorf("verify Rusty output after recents failure = %v, want reserved identity", err)
	}
	if offer := u.sharedVaultInbox.current; offer == nil || offer.message == "" || len(u.recentVaults) != 0 {
		t.Fatal("recents failure did not retain Rusty's offer without an in-memory listing")
	}
	if err := os.Remove(paths.RecentVaultsPath); err != nil {
		t.Fatal(err)
	}
	reopened := newUIWithState("phone", &uiSession{}, paths)
	reopened.processSharedVaultInbox(0)
	finishSharedVaultDecisionForTest(t, reopened, 0)
	if reopened.sharedVaultInbox.current != nil || !slices.Equal(reopened.recentVaults, []string{c.Target}) {
		t.Errorf("recovery after fixing recents = %v, want only Rusty's reserved copy", reopened.recentVaults)
	}
	if err := verifyShareFile(c.Target, c.Output); err != nil {
		t.Errorf("verify Rusty output after recents retry = %v, want reserved identity", err)
	}
}

func stageRustyShare(t *testing.T) (statePaths, string) {
	t.Helper()
	paths := defaultStatePaths(t.TempDir())
	if err := os.Mkdir(paths.SharedVaultInboxPath, 0o700); err != nil {
		t.Fatal(err)
	}
	const name = "Rusty.kdbx"
	item := filepath.Join(paths.SharedVaultInboxPath, "vault-rusty.item")
	if err := os.WriteFile(item, append([]byte{byte(len(name))}, []byte(name+"Rusty's copy")...), 0o600); err != nil {
		t.Fatal(err)
	}
	return paths, item
}

func rustyShareIdentity(t *testing.T, item string) sharedFileIdentity {
	t.Helper()
	info, err := os.Lstat(item)
	if err != nil {
		t.Fatal(err)
	}
	id, err := sharedIdentity(info)
	if err != nil {
		t.Fatal(err)
	}
	return id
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
