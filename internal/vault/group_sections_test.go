package vault

import (
	"bytes"
	"errors"
	"slices"
	"testing"
)

func TestDeleteGroupProtectsEmptyTrackedRoot(t *testing.T) {
	for _, name := range []string{"Bellagio", ""} {
		root := []string{name}
		for _, path := range [][]string{nil, {keepassRoot}, root} {
			model := Model{Groups: [][]string{root}}.WithGroupRecords()
			before := model.groupRecords[""].uuid

			if err := model.DeleteGroup(path); !errors.Is(err, ErrGroupAnchor) {
				t.Errorf("DeleteGroup(%q) with root %q = %v, want anchor error", path, root, err)
			}
			if got := model.groupRecords[""].uuid; got != before {
				t.Errorf("DeleteGroup(%q) root UUID = %x, want %x", path, got, before)
			}
			if got := model.Groups; len(got) != 1 || !slices.Equal(got[0], root) {
				t.Errorf("DeleteGroup(%q) groups = %q, want only root %q", path, got, root)
			}
			if model.hasDeletion(before) {
				t.Errorf("DeleteGroup(%q) recorded a deletion for root %q, want no tombstone", path, root)
			}
		}
	}
}

func TestOrdinaryGroupEditsCannotEnterSpecialGroupPaths(t *testing.T) {
	for _, anchor := range []string{"Discarded Plans", "Rehearsal Templates"} {
		model := modelWithNestedGroupAnchors()
		for _, destination := range [][]string{
			{"Root", "Bellagio", anchor},
			{"Root", "Bellagio", anchor, "Staging"},
		} {
			if err := model.MoveGroup([]string{"Root", "Lookouts"}, destination); !errors.Is(err, ErrReservedGroupPath) {
				t.Errorf("MoveGroup(Lookouts, %q) = %v, want reserved path error", destination, err)
			}
			if err := model.MoveEntry("Linus", destination); !errors.Is(err, ErrReservedGroupPath) {
				t.Errorf("MoveEntry(Linus, %q) = %v, want reserved path error", destination, err)
			}
			if err := model.CreateGroup(destination, "Decoys"); !errors.Is(err, ErrReservedGroupPath) {
				t.Errorf("CreateGroup(%q, Decoys) = %v, want reserved path error", destination, err)
			}
		}
		if got := model.ChildGroups([]string{"Root"}); len(got) != 2 {
			t.Errorf("rejected edits left ordinary root groups %q, want Bellagio and Lookouts", got)
		}
	}
}

func TestSaveRejectsEntriesInHiddenGroupSections(t *testing.T) {
	for _, anchor := range []string{"Discarded Plans", "Rehearsal Templates"} {
		model := modelWithNestedGroupAnchors()
		model.Entries[0].Path = []string{"Root", "Bellagio", anchor, "Staging"}
		var encoded bytes.Buffer
		if err := SaveKDBX(&encoded, model, "Bellagio rehearsal"); !errors.Is(err, ErrReservedGroupPath) || encoded.Len() != 0 {
			t.Errorf("SaveKDBX(ordinary entry under %q) = %v and %d bytes, want reserved path error and no writes", anchor, err, encoded.Len())
		}
	}
}

func TestGroupSourceIsCheckedBeforeResolvingHiddenAliases(t *testing.T) {
	for _, section := range []struct{ anchor, alias string }{
		{anchor: "Rehearsal Templates", alias: templatesRoot},
		{anchor: "Discarded Plans", alias: recycleBinRoot},
	} {
		t.Run(section.anchor, func(t *testing.T) {
			model := modelWithNestedGroupAnchors()
			if err := model.CreateGroup([]string{section.alias}, "Staging"); err != nil {
				t.Fatal(err)
			}
			source := []string{"keepass", "Bellagio", section.anchor, "Staging"}
			if err := model.MoveGroup(source, []string{"keepass", "Lookouts"}); !errors.Is(err, ErrReservedGroupPath) {
				t.Errorf("MoveGroup(%q, Lookouts) = %v, want reserved path error", source, err)
			}
			if err := model.RenameGroup(source, "Decoys"); !errors.Is(err, ErrReservedGroupPath) {
				t.Errorf("RenameGroup(%q, Decoys) = %v, want reserved path error", source, err)
			}
			if err := model.DeleteGroup(source); !errors.Is(err, ErrReservedGroupPath) {
				t.Errorf("DeleteGroup(%q) = %v, want reserved path error", source, err)
			}
			if err := model.RenameGroup([]string{section.alias, "Staging"}, "Decoys"); err != nil {
				t.Fatalf("RenameGroup(%q, Decoys) using the section path = %v, want success", section.alias, err)
			}
			if err := model.DeleteGroup([]string{section.alias, "Decoys"}); err != nil {
				t.Errorf("DeleteGroup(%q/Decoys) using the section path = %v, want success", section.alias, err)
			}
		})
	}
}

func modelWithNestedGroupAnchors() Model {
	return Model{
		RootGroupName:  "Root",
		TemplatesPath:  []string{"Root", "Bellagio", "Rehearsal Templates"},
		RecycleBinPath: []string{"Root", "Bellagio", "Discarded Plans"},
		Groups:         [][]string{{"Root", "Bellagio"}, {"Root", "Lookouts"}},
		Entries:        []Entry{{ID: "Linus", Path: []string{"Root", "Lookouts"}}},
	}.WithGroupRecords()
}
