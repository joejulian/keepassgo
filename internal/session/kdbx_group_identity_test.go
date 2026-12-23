package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestLocalSaveRetainsGroupIdentityAcrossRenameMoveAndRecreate(t *testing.T) {
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(key.Password)
	group := func(name string, children ...gokeepasslib.Group) gokeepasslib.Group {
		out := gokeepasslib.NewGroup()
		out.Name, out.Notes, out.Groups = name, "Bellagio notes for "+name, children
		return out
	}
	locker := group("Locker")
	locker.Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	blueprint, discarded := group("Blueprint"), group("Old Plans")
	blueprint.Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	discarded.Entries = []gokeepasslib.Entry{gokeepasslib.NewEntry()}
	templates, recycle := group("Rehearsals", blueprint), group("Discarded", discarded)
	crew := group("Crew", locker, templates, recycle)
	spare, staging := group("Spare"), group("Staging")
	decoy := group("Decoy")
	decoy.UUID = locker.Entries[0].UUID
	root := group("Bellagio", crew, spare, staging, decoy)
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	templateUUID, err := templates.UUID.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	db.Content.Meta.EntryTemplatesGroup = string(templateUUID)
	db.Content.Meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	db.Content.Meta.RecycleBinUUID = recycle.UUID
	var fixture bytes.Buffer
	if err := gokeepasslib.NewEncoder(&fixture).Encode(db); err != nil {
		t.Fatalf("encode Bellagio fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), "bellagio.kdbx")
	if err := os.WriteFile(path, fixture.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var session Manager
	if err := session.Open(path, key); err != nil {
		t.Fatal(err)
	}
	original, err := session.Current()
	if err != nil {
		t.Fatal(err)
	}
	edited := original.Clone()
	if err := edited.RenameGroup([]string{"keepass", "Crew"}, "Staging"); !errors.Is(err, vault.ErrGroupAlreadyExists) {
		t.Fatalf("rename onto existing Staging error = %v, want ErrGroupAlreadyExists", err)
	}
	if err := edited.RenameGroup([]string{"Bellagio", "Crew"}, "Team"); err != nil {
		t.Fatalf("rename through persisted root alias: %v", err)
	}
	alternate := edited.Clone()
	if err := alternate.RenameGroup([]string{"keepass", "Team"}, "Alternate Crew"); err != nil {
		t.Fatal(err)
	}
	if err := edited.MoveGroup([]string{"keepass", "Team"}, []string{"keepass", "Staging"}); err != nil {
		t.Fatalf("move through normalized root alias: %v", err)
	}
	physicalTemplate := []string{"Bellagio", "Staging", "Team", "Rehearsals", "Blueprint"}
	if err := edited.RenameGroup(physicalTemplate, "Runbook"); !errors.Is(err, vault.ErrReservedGroupPath) {
		t.Fatalf("RenameGroup(%q, Runbook) = %v, want reserved path error", physicalTemplate, err)
	}
	if err := edited.RenameGroup([]string{"Templates", "Blueprint"}, "Runbook"); err != nil {
		t.Fatalf("rename template child through its explicit section path: %v", err)
	}
	if err := edited.RenameGroup([]string{"Recycle Bin", "Old Plans"}, "Retired Plans"); err != nil {
		t.Fatalf("rename through synthetic recycle path: %v", err)
	}
	if err := edited.DeleteGroup([]string{"keepass", "Spare"}); err != nil {
		t.Fatal(err)
	}
	if err := edited.CreateGroup([]string{"keepass"}, "Crew/Locker"); err != nil {
		t.Fatal(err)
	}
	if err := edited.CreateGroup([]string{"keepass"}, "Spare"); err != nil {
		t.Fatal(err)
	}
	if groups := original.ChildGroups([]string{"keepass", "Crew"}); len(groups) != 1 || groups[0] != "Locker" {
		t.Fatalf("editing the clone changed the original Crew groups: %v", groups)
	}
	session.Replace(edited)
	if err := session.Save(); err != nil {
		t.Fatal(err)
	}
	assertRetained := func(db *gokeepasslib.Database) {
		t.Helper()
		tests := []struct {
			want gokeepasslib.Group
			path []string
		}{
			{root, []string{"Bellagio"}},
			{crew, []string{"Bellagio", "Staging", "Team"}},
			{locker, []string{"Bellagio", "Staging", "Team", "Locker"}},
			{templates, []string{"Bellagio", "Staging", "Team", "Rehearsals"}},
			{blueprint, []string{"Bellagio", "Staging", "Team", "Rehearsals", "Runbook"}},
			{recycle, []string{"Bellagio", "Staging", "Team", "Discarded"}},
			{discarded, []string{"Bellagio", "Staging", "Team", "Discarded", "Retired Plans"}},
		}
		for _, tc := range tests {
			got := kdbxGroupAt(t, db, tc.path...)
			if got.UUID != tc.want.UUID || got.Notes != tc.want.Notes {
				t.Errorf("saved group %v did not retain its identity and notes", tc.path)
			}
		}
		if db.Content.Meta.EntryTemplatesGroup != string(templateUUID) || db.Content.Meta.RecycleBinUUID != recycle.UUID {
			t.Error("saved KDBX special group markers changed")
		}
		for _, path := range [][]string{
			{"Bellagio", "Staging", "Team", "Locker"},
			{"Bellagio", "Staging", "Team", "Rehearsals", "Runbook"},
			{"Bellagio", "Staging", "Team", "Discarded", "Retired Plans"},
		} {
			if got := len(kdbxGroupAt(t, db, path...).Entries); got != 1 {
				t.Errorf("saved group %v contains %d entries, want 1", path, got)
			}
		}
		assertUniqueKDBXGroupAndEntryIDs(t, db.Content.Root.Groups)
		savedDecoy := kdbxGroupAt(t, db, "Bellagio", "Decoy")
		if savedDecoy.UUID == decoy.UUID || savedDecoy.Notes != decoy.Notes {
			t.Error("group/entry UUID collision was not resolved without losing the group's notes")
		}
	}
	saved := decodeSessionKDBX(t, session.EncodedBytes(), key.Password)
	assertRetained(saved)
	recreatedCrew := kdbxGroupAt(t, saved, "Bellagio", "Crew")
	recreatedLocker := kdbxGroupAt(t, saved, "Bellagio", "Crew", "Locker")
	recreatedSpare := kdbxGroupAt(t, saved, "Bellagio", "Spare")
	if recreatedCrew.UUID == crew.UUID || recreatedLocker.UUID == locker.UUID || recreatedSpare.UUID == spare.UUID ||
		recreatedCrew.Notes != "" || recreatedLocker.Notes != "" || recreatedSpare.Notes != "" {
		t.Error("recreated group reused an old identity or notes")
	}
	var reopened Manager
	if err := reopened.Open(path, key); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Save(); err != nil {
		t.Fatal(err)
	}
	saved = decodeSessionKDBX(t, reopened.EncodedBytes(), key.Password)
	assertRetained(saved)
	if kdbxGroupAt(t, saved, "Bellagio", "Spare").UUID != recreatedSpare.UUID {
		t.Error("ordinary save after reopen changed the recreated group identity")
	}
}

func assertUniqueKDBXGroupAndEntryIDs(t *testing.T, groups []gokeepasslib.Group) {
	t.Helper()
	seen := make(map[gokeepasslib.UUID]bool)
	check := func(id gokeepasslib.UUID) {
		t.Helper()
		if seen[id] || id == (gokeepasslib.UUID{}) {
			t.Errorf("saved duplicate or unset UUID %v", id)
		}
		seen[id] = true
	}
	pending := append([]gokeepasslib.Group(nil), groups...)
	for len(pending) > 0 {
		group := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		check(group.UUID)
		for _, entry := range group.Entries {
			check(entry.UUID)
		}
		pending = append(pending, group.Groups...)
	}
}

func kdbxGroupAt(t *testing.T, db *gokeepasslib.Database, path ...string) gokeepasslib.Group {
	t.Helper()
	groups := db.Content.Root.Groups
	var group gokeepasslib.Group
	for _, name := range path {
		found := false
		for _, child := range groups {
			if child.Name == name {
				group, found = child, true
				break
			}
		}
		if !found {
			t.Fatalf("saved group %v is missing %q", path, name)
		}
		groups = group.Groups
	}
	return group
}
