package appui

import (
	"bytes"
	"image"
	"os"
	"path/filepath"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestFullFramePhoneEntryEditIsReachable(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{Entries: []vault.Entry{
		{
			ID: "danny", Title: "Danny Ocean",
			Attachments: map[string][]byte{"Blueprint.txt": []byte("Bellagio blueprint")},
			History:     []vault.Entry{{Title: "Danny's Original Plan"}},
		},
		{ID: "rusty", Title: "Rusty Ryan"},
	}})
	u.invalidate = func() {}
	u.state.SelectedEntryID = "danny"
	u.loadSelectedEntryIntoEditor()

	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(360, 720))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		// Give Gio's semantic tree a single viewport parent for the hit test.
		viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
		semantic.DescriptionOp("Bellagio entry workflow").Add(gtx.Ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(gtx.Ops)
	}
	buttonCenter := func(label string) f32.Point {
		t.Helper()
		for _, node := range router.AppendSemantics(nil) {
			if node.Desc.Class != semantic.Button {
				continue
			}
			for _, child := range node.Children {
				if child.Desc.Label != label {
					continue
				}
				// The label's bounds describe text layout, not its tap target.
				center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
				pos := f32.Pt(float32(center.X), float32(center.Y))
				if hit, ok := router.SemanticAt(pos); ok && (hit == node.ID || hit == child.ID) {
					return pos
				}
			}
		}
		t.Fatalf("Danny's phone workflow: %q is not reachable in the current frame", label)
		return f32.Point{}
	}
	tap := func(label string) {
		t.Helper()
		pos := buttonCenter(label)
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
			pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
		)
		frame()
	}

	frame()
	buttonCenter("Edit")
	u.detailList.Position.Offset = 18
	frame()
	viewPos := u.detailList.Position
	if viewPos.First == 0 && viewPos.Offset == 0 {
		t.Fatal("scroll Danny's detail pane: position stayed at the top")
	}
	tap("Edit")
	if !u.editingEntry || u.entryTitle.Text() != "Danny Ocean" {
		t.Fatalf("tap Edit on Danny's phone entry: editing=%t, title=%q; want Danny's editor", u.editingEntry, u.entryTitle.Text())
	}
	if pos := u.compactEntryEditorList.Position; pos.Count == 0 || pos.First != 0 || pos.Offset != 0 {
		t.Errorf("tap Edit from scrolled Danny detail: editor position = %+v, want a laid-out editor at the top", pos)
	}

	u.entryTitle.SetText("Danny's Revised Bellagio Plan")
	u.compactEntryEditorList.Position.Offset = 400
	frame()
	scrolled := u.compactEntryEditorList.Position
	if scrolled.First == 0 && scrolled.Offset == 0 {
		t.Fatal("scroll Danny's editor: position stayed at the top")
	}
	u.entryClicks[indexOfVisibleID(u, "rusty")].Click()
	frame()
	tap("Keep Editing")
	if u.pendingEntryTransition.pending() || !u.editingEntry || u.state.SelectedEntryID != "danny" {
		t.Fatalf("Keep Editing Danny's draft: pending=%t, editing=%t, selected=%q; want Danny's editor without a prompt",
			u.pendingEntryTransition.pending(), u.editingEntry, u.state.SelectedEntryID)
	}
	if pos := u.compactEntryEditorList.Position; pos.First != scrolled.First || pos.Offset != scrolled.Offset {
		t.Errorf("Keep Editing Danny's draft: position = %d:%d, want %d:%d", pos.First, pos.Offset, scrolled.First, scrolled.Offset)
	}
	tap("Save Entry")
	model, err := u.state.Session.Current()
	if err != nil {
		t.Fatalf("Current(Bellagio) after Save Entry: %v", err)
	}
	entry, err := model.EntryByID("danny")
	if err != nil || entry.Title != "Danny's Revised Bellagio Plan" || u.editingEntry {
		t.Errorf("tap Save Entry on Danny's phone entry: title=%q, editing=%t, err=%v; want revised title in view mode", entry.Title, u.editingEntry, err)
	}
	if pos := u.detailList.Position; pos.First != viewPos.First || pos.Offset != viewPos.Offset {
		t.Errorf("return to Danny's detail: position = %d:%d, want %d:%d", pos.First, pos.Offset, viewPos.First, viewPos.Offset)
	}
	tap("Edit")
	if pos := u.compactEntryEditorList.Position; pos.Count == 0 || pos.First != 0 || pos.Offset != 0 {
		t.Errorf("reopen Danny's editor: position = %+v, want a laid-out editor at the top", pos)
	}

	u.compactEntryEditorList.Position.Offset = 400
	frame()
	tap("+ Add Entry")
	if !u.editingEntry || u.state.SelectedEntryID != "" || u.entryTitle.Text() != "" {
		t.Errorf("Add Entry from Danny's editor: editing=%t, selected=%q, title=%q; want a blank new draft",
			u.editingEntry, u.state.SelectedEntryID, u.entryTitle.Text())
	}
	if pos := u.compactEntryEditorList.Position; pos.Count == 0 || pos.First != 0 || pos.Offset != 0 {
		t.Errorf("Add Entry from scrolled Danny editor: position = %+v, want a laid-out editor at the top", pos)
	}
}

func TestFullFrameSaveDraftAndSwitchAcrossLayouts(t *testing.T) {
	for _, tc := range entrySwitchLayoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			u := newTwoEntryEditorUI(tc.mode)
			u.invalidate = func() {}
			beginDannyEdit(t, u)
			var router input.Router
			gtx := entrySwitchContext(u, tc.size)
			gtx.Source = router.Source()
			frame := func() {
				gtx.Reset()
				u.layout(gtx)
				router.Frame(gtx.Ops)
			}
			frame()
			u.entryClicks[indexOfVisibleID(u, "rusty")].Click()
			frame()
			if !u.pendingEntryTransition.pending() {
				t.Fatal("click Rusty Ryan with Danny's draft: expected save or discard decision")
			}
			u.saveSwitchEntry.Click()
			frame()
			if u.state.SelectedEntryID != "rusty" || u.editingEntry {
				t.Fatalf("Save and Continue: selected=%q editing=%t, want Rusty in view mode", u.state.SelectedEntryID, u.editingEntry)
			}
			if i := indexOfVisibleID(u, "danny"); i < 0 || u.visible[i].Title != "Danny Ocean's Revised Bellagio Plan" {
				t.Error("Save and Continue: Danny's updated title is missing")
			}
			u.editEntry.Click()
			frame()
			if !u.editingEntry || u.entryTitle.Text() != "Rusty Ryan" {
				t.Error("Edit after switching: expected Rusty's editor")
			}
		})
	}
}

func TestEntryEditorPersistsFieldsAndKeepsAttachmentsAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	masterKey := vault.MasterKey{Password: "bellagio-rehearsal"}
	writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean", Path: []string{"Bellagio"},
		Fields:      map[string]string{"Route": "Old plan"},
		Attachments: map[string][]byte{"Blueprint.txt": []byte("Ocean's blueprint")},
	}}}, masterKey)
	manager := new(session.Manager)
	if err := manager.Open(path, masterKey); err != nil {
		t.Fatalf("Open(Bellagio) = %v", err)
	}
	u := newUIWithState("desktop", manager, statePaths{})
	model, err := manager.Current()
	if err != nil || len(model.Entries) != 1 {
		t.Fatalf("Current(Bellagio) = %d entries, %v, want one entry", len(model.Entries), err)
	}
	id := model.Entries[0].ID
	u.state.SelectedEntryID = id
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Danny Ocean's Plan")
	u.entryUsername.SetText("danny")
	u.entryURL.SetText("https://bellagio.example.invalid")
	u.entryNotes.SetText(" Bellagio\nBlueprint\n")
	u.entryTags.SetText("crew, vault")
	u.removeCustomFields[0].Click()
	u.handleCustomFieldClicks(entrySwitchContext(u, image.Pt(1200, 800)))
	if err := u.generatePasswordAction(); err != nil {
		t.Fatalf("generatePasswordAction() = %v", err)
	}
	password := u.entryPassword.Text()
	writer := new(memoryClipboardWriter)
	u.clipboardWriter = writer
	if err := u.copySelectedFieldAction(clipboard.TargetPassword); err != nil || writer.content != password {
		t.Errorf("copy generated draft password: err=%v, matches draft=%t", err, writer.content == password)
	}
	if !u.handleKeyPress("S", key.ModShortcut) || u.state.ErrorMessage != "" || u.editingEntry {
		t.Fatalf("Save shortcut while editing: editing=%t, error=%q, want successful save", u.editingEntry, u.state.ErrorMessage)
	}
	reopened := new(session.Manager)
	if err := reopened.Open(path, masterKey); err != nil {
		t.Fatalf("reopen saved Bellagio vault = %v", err)
	}
	model, err = reopened.Current()
	if err != nil {
		t.Fatalf("Current(reopened Bellagio) = %v", err)
	}
	got, err := model.EntryByID(id)
	if err != nil {
		t.Fatalf("EntryByID(reopened Danny) = %v", err)
	}
	if got.Title != "Danny Ocean's Plan" || got.Username != "danny" ||
		got.URL != "https://bellagio.example.invalid" || got.Password != password ||
		got.Notes != " Bellagio\nBlueprint\n" || len(got.Tags) != 2 {
		t.Error("reopen after saving Danny's draft: updated fields did not round trip")
	}
	if len(got.Fields) != 0 || string(got.Attachments["Blueprint.txt"]) != "Ocean's blueprint" {
		t.Error("reopen after saving Danny's draft: deleted custom field returned or attachment was lost")
	}
	if len(got.History) == 0 || got.History[0].Title != "Danny Ocean" {
		t.Error("reopen after saving Danny's draft: prior version was not retained")
	}
}

func TestSynchronizePromptsBeforeUsingVaultWithAnOpenDraft(t *testing.T) {
	u := newTwoEntryEditorUI("desktop")
	beginDannyEdit(t, u)
	u.startSynchronizeAction()
	if u.pendingEntryTransition.kind != entryTransitionSync {
		t.Fatal("Synchronize with pending edits: expected a draft decision before sync")
	}
	u.cancelPendingEntryTransition()
	if !u.hasUnsavedEntryChanges() || u.state.SelectedEntryID != "danny" {
		t.Error("Keep Editing before sync: expected Danny's draft to remain")
	}
}

func TestSaveAndContinueLeavesDraftOpenWhenVaultWriteFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bellagio.kdbx")
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean"},
		{ID: "rusty", Title: "Rusty Ryan"},
	}}, key)
	manager := new(session.Manager)
	if err := manager.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio) = %v", err)
	}
	u := newUIWithState("desktop", manager, statePaths{})
	dannyID, rustyID := u.visible[0].ID, u.visible[1].ID
	u.state.SelectedEntryID = dannyID
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Revised Bellagio Plan")
	u.requestEntryTransition(entryTransition{kind: entryTransitionSelect, entryID: rustyID})
	if err := os.Rename(path, filepath.Join(dir, "original.kdbx")); err != nil {
		t.Fatalf("move test vault aside: %v", err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("block writes at the test vault path: %v", err)
	}
	u.saveEntryAndContinue()
	if u.state.ErrorMessage == "" || !u.editingEntry ||
		!u.pendingEntryTransition.pending() || u.state.SelectedEntryID != dannyID ||
		u.entryTitle.Text() != "Revised Bellagio Plan" {
		t.Error("failed Save and Continue: expected error, original selection, and editable draft")
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current after failed save = %v", err)
	}
	entry, err := model.EntryByID(dannyID)
	if err != nil || entry.Title != "Danny Ocean" {
		t.Errorf("entry after failed save = %q, %v, want original title", entry.Title, err)
	}
}

func TestSynchronizeDraftMergesASeparateClientsLocalWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean"},
		{ID: "rusty", Title: "Rusty Ryan"},
	}}, key)
	manager := new(session.Manager)
	if err := manager.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio) = %v", err)
	}
	peer := new(session.Manager)
	if err := peer.Open(path, key); err != nil {
		t.Fatalf("peer.Open(Bellagio) = %v", err)
	}
	u := newUIWithState("desktop", manager, statePaths{})
	dannyID, rustyID := u.visible[0].ID, u.visible[1].ID
	u.state.SelectedEntryID = dannyID
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Revised Bellagio Plan")
	peerModel, err := peer.Current()
	if err != nil {
		t.Fatalf("peer.Current() = %v", err)
	}
	rusty, err := peerModel.EntryByID(rustyID)
	if err != nil {
		t.Fatalf("peer.EntryByID(Rusty) = %v", err)
	}
	rusty.Notes = "Rusty's escape route"
	peerModel.UpsertEntry(rusty)
	peer.Replace(peerModel)
	if err := peer.Save(); err != nil {
		t.Fatalf("peer.Save(Rusty's route) = %v", err)
	}
	u.startSynchronizeAction()
	if u.pendingEntryTransition.kind != entryTransitionSync {
		t.Fatal("Synchronize with Danny's draft: expected a pending decision")
	}
	u.saveEntryAndContinue()
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	if u.state.ErrorMessage != "" || u.state.Dirty || u.editingEntry {
		t.Fatalf("Save and synchronize = error %q, dirty=%t, editing=%t, want success", u.state.ErrorMessage, u.state.Dirty, u.editingEntry)
	}
	if err := peer.Open(path, key); err != nil {
		t.Fatalf("peer reopen after sync = %v", err)
	}
	result, err := peer.Current()
	if err != nil {
		t.Fatalf("peer.Current() after sync = %v", err)
	}
	danny, dannyErr := result.EntryByID(dannyID)
	rusty, rustyErr := result.EntryByID(rustyID)
	if dannyErr != nil || rustyErr != nil || danny.Title != "Revised Bellagio Plan" || rusty.Notes != "Rusty's escape route" {
		t.Errorf("peer reopen after sync = Danny %q (%v), Rusty notes %q (%v), want both edits", danny.Title, dannyErr, rusty.Notes, rustyErr)
	}
}

func TestVaultLockRetainsCompletedSynchronizationWithoutUnlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}}}, key)
	manager := new(session.Manager)
	if err := manager.Open(path, key); err != nil {
		t.Fatalf("Open(Bellagio) = %v", err)
	}
	u := newUIWithState("phone", manager, statePaths{})
	u.mobileSession.bridge = &mobileSessionBridgeStub{}
	id := u.visible[0].ID
	u.state.SelectedEntryID = id
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryTitle.SetText("Revised Bellagio Plan")
	u.startSynchronizeAction()
	u.saveEntryAndContinue()
	result := waitForBackgroundResult(t, u)
	if result.err != nil {
		t.Fatalf("prepare synchronization = %v", result.err)
	}
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() = %v", err)
	}
	u.state.Dirty = true
	u.applyBackgroundResult(result)
	if u.state.ErrorMessage != "" || u.state.Dirty {
		t.Errorf("applying matching Bellagio sync while locked: error = %q, dirty = %t, want no error and clean state",
			u.state.ErrorMessage, u.state.Dirty)
	}
	if !manager.IsLocked() {
		t.Fatal("apply sync result after quick lock: vault unexpectedly unlocked")
	}
	if err := manager.QuickUnlock(); err != nil {
		t.Fatalf("QuickUnlock(Bellagio) = %v", err)
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current after QuickUnlock = %v", err)
	}
	got, err := model.EntryByID(id)
	if err != nil || got.Title != "Revised Bellagio Plan" {
		t.Errorf("entry after QuickUnlock = %q, %v, want synchronized draft", got.Title, err)
	}
}

func TestSynchronizeRejectsReboundLocalVaultWithoutClearingDirty(t *testing.T) {
	for _, tt := range []struct {
		name   string
		lock   bool
		saveAs bool
	}{
		{name: "reopened unlocked"},
		{name: "reopened locked", lock: true},
		{name: "saved under a new path", saveAs: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bellagio.kdbx")
			key := vault.MasterKey{Password: "bellagio-rehearsal"}
			writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}}}, key)
			manager := new(session.Manager)
			if err := manager.Open(path, key); err != nil {
				t.Fatalf("Open(Bellagio) = %v, want success", err)
			}
			u := newUIWithState("desktop", manager, statePaths{})
			draft := u.visible[0]
			draft.Title = "Old Bellagio Plan"
			u.startSynchronize(&draft)
			result := waitForBackgroundResult(t, u)
			if result.err != nil {
				t.Fatalf("prepare sync of Old Bellagio Plan = %v, want success", result.err)
			}

			if tt.saveAs {
				if err := manager.SaveAs(filepath.Join(filepath.Dir(path), "mirage.kdbx")); err != nil {
					t.Fatalf("SaveAs(Mirage) = %v, want success", err)
				}
			} else {
				writeKDBXMainTestFile(t, path, vault.Model{Entries: []vault.Entry{{ID: "linus", Title: "New Bellagio Plan"}}}, key)
				if err := manager.Open(path, key); err != nil {
					t.Fatalf("Open(replacement at same Bellagio path) = %v, want success", err)
				}
			}
			if tt.lock {
				if err := manager.Lock(); err != nil {
					t.Fatalf("Lock(reopened Bellagio) = %v, want success", err)
				}
			}
			before := manager.EncodedBytes()
			u.state.Dirty = true
			u.syncMenuOpen = true
			u.applyBackgroundResult(result)
			if u.state.ErrorMessage != session.ErrSynchronizationTargetChanged.Error() ||
				u.state.StatusMessage != "" || !u.state.Dirty || !u.syncMenuOpen {
				t.Errorf("applying stale Bellagio sync: error = %q, status = %q, dirty = %t, menu open = %t; want rejection with dirty state and menu retained",
					u.state.ErrorMessage, u.state.StatusMessage, u.state.Dirty, u.syncMenuOpen)
			}
			if got := manager.IsLocked(); got != tt.lock {
				t.Errorf("IsLocked() after stale Bellagio sync = %t, want %t", got, tt.lock)
			}
			if !bytes.Equal(manager.EncodedBytes(), before) {
				t.Error("applying stale Bellagio sync replaced the current vault's encoded image")
			}
		})
	}
}

func TestCopyDraftRequiresUnlockedVault(t *testing.T) {
	manager := new(session.Manager)
	if err := manager.Create(vault.Model{}, vault.MasterKey{Password: "bellagio-rehearsal"}); err != nil {
		t.Fatalf("Create(Bellagio) = %v", err)
	}
	u := newUIWithState("desktop", manager, statePaths{})
	u.editingEntry = true
	u.entryPassword.SetText("the-pinch")
	u.entryUsername.SetText("danny")
	u.entryURL.SetText("https://bellagio.example.invalid")
	writer := &memoryClipboardWriter{content: "Ocean's blueprint"}
	u.clipboardWriter = writer
	if err := manager.Lock(); err != nil {
		t.Fatalf("Lock(Bellagio) = %v", err)
	}
	for _, target := range []clipboard.Target{clipboard.TargetUsername, clipboard.TargetPassword, clipboard.TargetURL} {
		if err := u.copySelectedFieldAction(target); err == nil || writer.content != "Ocean's blueprint" {
			t.Errorf("copy %s after session lock: err=%v, clipboard changed=%t", target, err, writer.content != "Ocean's blueprint")
		}
	}
}

func TestSaveAndSyncDraftRemainsBoundAfterQuickLock(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	u := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	u.mobileSession.bridge = &mobileSessionBridgeStub{}
	u.state.SelectedEntryID = bellagioRoute
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true
	u.entryNotes.SetText("Use the service elevator")
	u.startSynchronizeAction()
	if u.pendingEntryTransition.kind != entryTransitionSync {
		t.Fatal("Synchronize with a WebDAV draft: expected a save decision")
	}
	u.saveEntryAndContinue()
	result := waitForBackgroundResult(t, u)
	if result.err != nil {
		t.Fatalf("prepare WebDAV draft synchronization = %v", result.err)
	}
	if err := u.quickLockAction(); err != nil {
		t.Fatalf("quickLockAction() = %v", err)
	}
	u.applyBackgroundResult(result)
	manager := u.state.Session.(*session.Manager)
	if !manager.IsLocked() {
		t.Fatal("apply WebDAV result after quick lock: vault unexpectedly unlocked")
	}
	if err := manager.QuickUnlock(); err != nil {
		t.Fatalf("QuickUnlock(Bellagio) = %v", err)
	}
	model, err := manager.Current()
	if err != nil {
		t.Fatalf("Current after QuickUnlock = %v", err)
	}
	checkEntrySyncNotes(t, "unlocked Bellagio vault", model, bellagioRoute, "Use the service elevator")
	reopened := fixture.reopenInstance(t, "Danny")
	if err := runEntrySync(t, reopened); err != nil {
		t.Fatalf("Sync(Bellagio, reopen after quick lock) = %v", err)
	}
	checkEntrySyncNotes(t, "remote Bellagio vault", fixture.readRemote(t), bellagioRoute, "Use the service elevator")
}

func TestNewDraftKeepsItsIDAcrossWebDAVRetry(t *testing.T) {
	fixture := newEntrySyncFixture(t)
	u := fixture.openInstance(t, "Danny", appstate.SyncModeManual)
	u.requestEntryTransition(entryTransition{kind: entryTransitionNew})
	u.entryTitle.SetText("Ocean's spare blueprint")
	u.startSynchronizeAction()
	fixture.mu.Lock()
	fixture.rejectNextPut = true
	fixture.mu.Unlock()
	u.saveEntryAndContinue()
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	draftID := u.entryID.Text()
	if draftID == "" || !u.editingEntry || !u.pendingEntryTransition.pending() || u.state.ErrorMessage == "" {
		t.Fatal("rejected Save and Continue: expected stable ID, editable draft, sync decision and visible error")
	}
	u.saveEntryAndContinue()
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	if u.editingEntry || u.state.ErrorMessage != "" || u.state.SelectedEntryID != draftID {
		t.Fatalf("retry Save and Continue: editing=%t selected=%q err=%q, want saved draft %q", u.editingEntry, u.state.SelectedEntryID, u.state.ErrorMessage, draftID)
	}
	remote := fixture.readRemote(t)
	entry, err := remote.EntryByID(draftID)
	if err != nil || entry.Title != "Ocean's spare blueprint" {
		t.Errorf("retry remote draft = %q, %v, want saved blueprint", entry.Title, err)
	}
}

func TestFullFrameCommitsQueuedIMEEditBeforeAddEntryGuard(t *testing.T) {
	var router input.Router
	u := newUIWithModel("phone", vault.Model{
		Entries: []vault.Entry{{ID: "danny", Title: "Danny Ocean"}},
	})
	u.invalidate = func() {}
	u.state.SelectedEntryID = "danny"
	u.loadSelectedEntryIntoEditor()
	u.editingEntry = true

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(360, 720)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      router.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}

	gtx.Execute(key.FocusCmd{Tag: &u.entryTitle})
	frame()
	router.Queue(key.EditEvent{
		Range: key.Range{Start: 0, End: len([]rune("Danny Ocean"))},
		Text:  "Danny Ocean Revised Plan",
	})
	u.addEntry.Click()
	frame()

	if got := u.entryTitle.Text(); got != "Danny Ocean Revised Plan" {
		t.Errorf("entryTitle.Text() after queued IME edit = %q, want %q", got, "Danny Ocean Revised Plan")
	}
	if got := u.pendingEntryTransition.kind; got != entryTransitionNew {
		t.Errorf("pendingEntryTransition.kind = %v, want %v", got, entryTransitionNew)
	}
	if got := u.state.SelectedEntryID; got != "danny" {
		t.Errorf("SelectedEntryID = %q, want draft owner %q", got, "danny")
	}
}

// TestFullFrameEditSaveThenClickDifferentEntryRow drives the REAL top-level
// u.layout(gtx) through a real input.Router across multiple frames -- not
// direct method calls -- using widget.Clickable.Click() (a pointer-click
// equivalent, immune to focus/key-filter timing) to isolate whether the
// mouse-driven edit -> save -> click a different entry flow works when
// routed exactly as the running app would route it.
func TestFullFrameEditSaveThenClickDifferentEntryRow(t *testing.T) {
	var r input.Router
	u := newUIWithModel("desktop", vault.Model{
		Entries: []vault.Entry{
			{ID: "danny", Title: "Danny Ocean"},
			{ID: "rusty", Title: "Rusty Ryan"},
		},
	})
	u.invalidate = func() {}

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(1200, 800)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      r.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		r.Frame(gtx.Ops)
	}

	frame()

	u.state.SelectedEntryID = "danny"
	u.editingEntry = true
	u.loadSelectedEntryIntoEditor()
	frame()

	u.entryTitle.SetText("Danny Ocean Saved Plan")
	frame()

	u.saveEntry.Click()
	frame()
	t.Logf("after save click: editingEntry=%v SelectedEntryID=%q err=%q", u.editingEntry, u.state.SelectedEntryID, u.state.ErrorMessage)
	if u.editingEntry {
		t.Fatalf("editingEntry = true after clicking Save (pointer-equivalent) through the real layout pipeline, want false (err=%q)", u.state.ErrorMessage)
	}

	idxRusty := -1
	for i, e := range u.visible {
		if e.ID == "rusty" {
			idxRusty = i
		}
	}
	if idxRusty == -1 {
		t.Fatalf("Rusty Ryan not found in u.visible: %+v", u.visible)
	}

	u.entryClicks[idxRusty].Click()
	frame()
	t.Logf("after clicking Rusty Ryan row: SelectedEntryID=%q entryTitle=%q", u.state.SelectedEntryID, u.entryTitle.Text())
	if u.state.SelectedEntryID != "rusty" {
		t.Fatalf("SelectedEntryID = %q after clicking Rusty Ryan's row through the real layout pipeline, want rusty", u.state.SelectedEntryID)
	}
	if got := u.entryTitle.Text(); got != "Rusty Ryan" {
		t.Fatalf("entryTitle.Text() = %q after clicking Rusty Ryan's row, want Rusty Ryan", got)
	}

	u.editEntry.Click()
	frame()
	t.Logf("after clicking Edit on B: editingEntry=%v entryID=%q", u.editingEntry, u.entryID.Text())
	if !u.editingEntry {
		t.Fatalf("editingEntry = false after clicking Edit on B through the real layout pipeline, want true")
	}
	if u.entryID.Text() != "rusty" {
		t.Fatalf("entryID.Text() = %q after clicking Edit on Rusty Ryan, want rusty", u.entryID.Text())
	}

	u.entryTitle.SetText("Rusty Ryan Revised Plan")
	frame()
	u.saveEntry.Click()
	frame()
	t.Logf("after saving B: editingEntry=%v err=%q", u.editingEntry, u.state.ErrorMessage)
	if u.editingEntry {
		t.Fatalf("editingEntry = true after saving B through the real layout pipeline, want false (err=%q)", u.state.ErrorMessage)
	}

	model, err := u.state.Session.Current()
	if err != nil {
		t.Fatalf("Session.Current() error = %v", err)
	}
	var gotDanny, gotRusty string
	for _, e := range model.Entries {
		if e.ID == "danny" {
			gotDanny = e.Title
		}
		if e.ID == "rusty" {
			gotRusty = e.Title
		}
	}
	t.Logf("final vault state: Danny.Title=%q Rusty.Title=%q", gotDanny, gotRusty)
	if gotDanny != "Danny Ocean Saved Plan" {
		t.Errorf("Danny.Title = %q, want Danny Ocean Saved Plan", gotDanny)
	}
	if gotRusty != "Rusty Ryan Revised Plan" {
		t.Errorf("Rusty.Title = %q, want Rusty Ryan Revised Plan", gotRusty)
	}
}

// TestFullFrameFirstEntryCanBeDeselectedAndAddEntryStaysBlank reproduces the
// bug as it actually occurred in the running app: the FIRST entry ever
// created via "Add Entry" reaches UpsertEntry with an empty ID (nothing
// ever assigns one before that first save). Storing it with ID == ""
// collided with the empty-string "nothing selected" sentinel, so
// deselecting it snapped the selection back to it, and clicking "Add
// Entry" again reloaded its data instead of showing a blank form.
func TestFullFrameFirstEntryCanBeDeselectedAndAddEntryStaysBlank(t *testing.T) {
	var r input.Router
	u := newUIWithModel("desktop", vault.Model{})
	u.invalidate = func() {}

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(1200, 800)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      r.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		r.Frame(gtx.Ops)
	}

	frame()

	// Create the very first entry, exactly like a fresh vault in the real app.
	u.addEntry.Click()
	frame()
	u.entryTitle.SetText("Danny Ocean")
	frame()
	u.saveEntry.Click()
	frame()

	firstID := u.state.SelectedEntryID
	if firstID == "" {
		t.Fatal("SelectedEntryID is empty after saving the first-ever entry, want a real generated ID")
	}

	idxDanny := -1
	for i, e := range u.visible {
		if e.ID == firstID {
			idxDanny = i
		}
	}
	if idxDanny == -1 {
		t.Fatalf("Danny Ocean not found in u.visible: %+v", u.visible)
	}

	// Re-clicking the selected row deselects it -- must land on no selection,
	// not snap back to Danny Ocean.
	u.entryClicks[idxDanny].Click()
	frame()
	if u.state.SelectedEntryID != "" {
		t.Fatalf("SelectedEntryID = %q after deselecting Danny Ocean, want empty (no selection)", u.state.SelectedEntryID)
	}

	// "Add Entry" from a no-selection state must show a blank form, not
	// silently reload Danny Ocean's data.
	u.addEntry.Click()
	frame()
	if u.state.SelectedEntryID != "" {
		t.Fatalf("SelectedEntryID = %q after Add Entry, want empty", u.state.SelectedEntryID)
	}
	if !u.editingEntry {
		t.Fatal("editingEntry = false after Add Entry, want true")
	}
	if got := u.entryTitle.Text(); got != "" {
		t.Fatalf("entryTitle.Text() = %q after Add Entry, want empty (blank new-entry form, not Danny Ocean's leftover title)", got)
	}
}
