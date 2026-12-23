package vault

import (
	"bytes"
	"errors"
	"testing"
)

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

func modelWithNestedGroupAnchors() Model {
	return Model{
		RootGroupName:  "Root",
		TemplatesPath:  []string{"Root", "Bellagio", "Rehearsal Templates"},
		RecycleBinPath: []string{"Root", "Bellagio", "Discarded Plans"},
		Groups:         [][]string{{"Root", "Bellagio"}, {"Root", "Lookouts"}},
		Entries:        []Entry{{ID: "Linus", Path: []string{"Root", "Lookouts"}}},
	}.WithGroupRecords()
}
