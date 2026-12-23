package appui

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestUIReportsOrdinaryEntryMoveIntoHiddenGroupAnchors(t *testing.T) {
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	initial := vault.Model{
		RootGroupName:  "Root",
		TemplatesPath:  []string{"Root", "Crew", "Rehearsal Templates"},
		RecycleBinPath: []string{"Root", "Crew", "Discarded Plans"},
		Entries:        []vault.Entry{{ID: "linus-lookout", Title: "Linus", Path: []string{"Root", "Crew"}}},
	}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	writeKDBXMainTestFile(t, path, initial, key)
	var manager session.Manager
	if err := manager.Open(path, key); err != nil {
		t.Fatal(err)
	}
	u := newUIWithSession("desktop", &manager)
	u.state.SelectedEntryID = "linus-lookout"
	u.loadSelectedEntryIntoEditor()
	before := manager.EncodedBytes()
	for _, anchor := range []string{"Rehearsal Templates", "Discarded Plans"} {
		u.entryPath.SetText("Crew / " + anchor + " / Staging")
		u.runAction("save entry", u.saveEntryAction)
		if got := u.state.ErrorMessage; !strings.Contains(got, vault.ErrReservedGroupPath.Error()) {
			t.Errorf("save entry under %q reported %q, want reserved path error", anchor, got)
		}
	}
	if u.state.Dirty || !bytes.Equal(before, readEntrySyncBytes(t, path)) {
		t.Error("rejected edits changed vault bytes or marked the session dirty")
	}
}
