package vault

import (
	"errors"
	"slices"
	"testing"

	"github.com/tobischo/gokeepasslib/v3"
)

func testModel() Model {
	return Model{
		Entries: []Entry{
			{ID: "1", Title: "Bellagio", Username: "rustyryan", URL: "https://bellagio.example.invalid", Path: []string{"Crew", "Internet"}},
			{ID: "2", Title: "Vault Console", Username: "dannyocean", URL: "https://vault.crew.example.invalid", Path: []string{"Crew", "Internet"}},
			{ID: "3", Title: "Surveillance Console", Username: "codex", URL: "https://surveillance.crew.example.invalid", Path: []string{"Crew", "Home Assistant"}},
			{ID: "4", Title: "Alma (WA Prep)", Username: "christina.julian", URL: "https://waprep.getalma.com", Path: []string{"Tricia", "School"}},
		},
	}
}

func TestChildGroupsReturnsImmediateGroupsOnly(t *testing.T) {
	model := testModel()

	got := model.ChildGroups([]string{"Crew"})
	want := []string{"Home Assistant", "Internet"}

	if !slices.Equal(got, want) {
		t.Fatalf("ChildGroups() = %v, want %v", got, want)
	}
}

func TestEntriesInPathReturnsOnlyDirectEntries(t *testing.T) {
	model := testModel()

	got := model.EntriesInPath([]string{"Crew", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath()) = %d, want 2", len(got))
	}

	if got[0].Title != "Bellagio" || got[1].Title != "Vault Console" {
		t.Fatalf("EntriesInPath() titles = %q, %q", got[0].Title, got[1].Title)
	}
}

func TestEntriesUnderPathReturnsDescendantEntries(t *testing.T) {
	t.Parallel()

	model := testModel()
	got := model.EntriesUnderPath([]string{"Crew"})
	if len(got) != 3 {
		t.Fatalf("len(EntriesUnderPath(Crew)) = %d, want 3", len(got))
	}
	if got[0].Title != "Bellagio" || got[1].Title != "Surveillance Console" || got[2].Title != "Vault Console" {
		t.Fatalf("EntriesUnderPath(Crew) titles = %q, %q, %q", got[0].Title, got[1].Title, got[2].Title)
	}
}

func TestSearchReturnsMatchesWithFullPathContext(t *testing.T) {
	model := testModel()

	got := model.Search("vault")
	if len(got) != 1 {
		t.Fatalf("len(Search()) = %d, want 1", len(got))
	}

	if got[0].Entry.Title != "Vault Console" {
		t.Fatalf("Search() title = %q, want %q", got[0].Entry.Title, "Vault Console")
	}

	if got[0].Path != "Crew / Internet" {
		t.Fatalf("Search() path = %q, want %q", got[0].Path, "Crew / Internet")
	}
}

func TestTemplateEntriesAreStoredSeparatelyFromNormalEntries(t *testing.T) {
	model := testModel()

	model.UpsertTemplate(Entry{
		ID:       "tpl-1",
		Title:    "Website Login",
		Username: "template-user",
		Password: "template-password",
		URL:      "https://example.com",
		Notes:    "Reusable template for website accounts.",
		Tags:     []string{"template", "web"},
		Path:     []string{"Templates"},
	})

	if len(model.Entries) != 4 {
		t.Fatalf("len(Entries) = %d, want 4", len(model.Entries))
	}

	if len(model.Templates) != 1 {
		t.Fatalf("len(Templates) = %d, want 1", len(model.Templates))
	}

	if got := model.Templates[0].Title; got != "Website Login" {
		t.Fatalf("Templates[0].Title = %q, want %q", got, "Website Login")
	}
}

func TestInstantiateTemplateCreatesNormalEntryWithOverrides(t *testing.T) {
	model := Model{
		Templates: []Entry{
			{
				ID:       "tpl-1",
				Title:    "Website Login",
				Username: "template-user",
				Password: "template-password",
				URL:      "https://example.com",
				Notes:    "Reusable template for website accounts.",
				Tags:     []string{"template", "web"},
				Fields: map[string]string{
					"Environment": "prod",
				},
				Path: []string{"Templates"},
			},
		},
	}

	entry, err := model.InstantiateTemplate("tpl-1", Entry{
		ID:       "entry-1",
		Title:    "Bellagio",
		Username: "rustyryan",
		Password: "hunter2",
		URL:      "https://bellagio.example.invalid",
		Path:     []string{"Crew", "Internet"},
		Tags:     []string{"dns"},
	})
	if err != nil {
		t.Fatalf("InstantiateTemplate() error = %v", err)
	}

	if entry.ID != "entry-1" {
		t.Fatalf("entry.ID = %q, want %q", entry.ID, "entry-1")
	}

	if entry.Title != "Bellagio" {
		t.Fatalf("entry.Title = %q, want %q", entry.Title, "Bellagio")
	}

	if entry.Username != "rustyryan" || entry.Password != "hunter2" || entry.URL != "https://bellagio.example.invalid" {
		t.Fatalf("entry credentials = %#v, want override values", entry)
	}

	if entry.Notes != "Reusable template for website accounts." {
		t.Fatalf("entry.Notes = %q, want %q", entry.Notes, "Reusable template for website accounts.")
	}

	if !slices.Equal(entry.Tags, []string{"dns"}) {
		t.Fatalf("entry.Tags = %v, want [dns]", entry.Tags)
	}

	if entry.Fields["Environment"] != "prod" {
		t.Fatalf("entry.Fields[Environment] = %q, want %q", entry.Fields["Environment"], "prod")
	}

	got := model.EntriesInPath([]string{"Crew", "Internet"})
	if len(got) != 1 || got[0].Title != "Bellagio" {
		t.Fatalf("EntriesInPath() = %#v, want instantiated Bellagio entry", got)
	}
}

func TestInstantiateTemplateFailsForUnknownTemplate(t *testing.T) {
	model := Model{}

	_, err := model.InstantiateTemplate("missing-template", Entry{ID: "entry-1"})
	if err == nil {
		t.Fatal("InstantiateTemplate() error = nil, want ErrEntryNotFound")
	}

	if !errors.Is(err, ErrEntryNotFound) {
		t.Fatalf("InstantiateTemplate() error = %v, want ErrEntryNotFound", err)
	}
}

func TestDeleteTemplateRemovesTemplateWithoutTouchingEntries(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{ID: "entry-1", Title: "Vault Console", Path: []string{"Root", "Internet"}},
		},
		Templates: []Entry{
			{ID: "tpl-1", Title: "Website Login", Path: []string{"Templates"}},
		},
	}

	if err := model.DeleteTemplate("tpl-1"); err != nil {
		t.Fatalf("DeleteTemplate() error = %v", err)
	}

	if len(model.Templates) != 0 {
		t.Fatalf("len(Templates) = %d, want 0", len(model.Templates))
	}
	if len(model.Entries) != 1 || model.Entries[0].ID != "entry-1" {
		t.Fatalf("Entries = %#v, want unchanged normal entry", model.Entries)
	}
}

func TestMoveTemplateChangesItsPath(t *testing.T) {
	t.Parallel()

	model := Model{
		Templates: []Entry{
			{ID: "tpl-1", Title: "Website Login", Path: []string{"Templates", "Web"}},
		},
	}

	if err := model.MoveTemplate("tpl-1", []string{"Templates", "Infra"}); err != nil {
		t.Fatalf("MoveTemplate() error = %v", err)
	}

	if got := model.Templates[0].Path; !slices.Equal(got, []string{"Templates", "Infra"}) {
		t.Fatalf("Templates[0].Path = %v, want [Templates Infra]", got)
	}
}

func TestDuplicateEntryCopiesEntryWithNewIDAndTitle(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "token-1",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	duplicate, err := model.DuplicateEntry("entry-1")
	if err != nil {
		t.Fatalf("DuplicateEntry() error = %v", err)
	}

	if duplicate.ID == "" || duplicate.ID == "entry-1" {
		t.Fatalf("duplicate.ID = %q, want a fresh ID", duplicate.ID)
	}
	if duplicate.Title != "Vault Console (Copy)" {
		t.Fatalf("duplicate.Title = %q, want %q", duplicate.Title, "Vault Console (Copy)")
	}
	if duplicate.LocationChangedAt.IsZero() {
		t.Error("duplicate.LocationChangedAt is zero, want new entry location timestamp")
	}
	got := model.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath()) = %d, want 2", len(got))
	}
}

func TestCreateGroupMakesItVisibleAsChildGroup(t *testing.T) {
	model := testModel()

	if err := model.CreateGroup([]string{"Crew"}, "Finance"); err != nil {
		t.Fatal(err)
	}

	got := model.ChildGroups([]string{"Crew"})
	want := []string{"Finance", "Home Assistant", "Internet"}
	if !slices.Equal(got, want) {
		t.Fatalf("ChildGroups() = %v, want %v", got, want)
	}
}

func TestCreateGroupSupportsNestedRelativePath(t *testing.T) {
	t.Parallel()

	model := testModel()
	if err := model.CreateGroup([]string{"Crew"}, "Infrastructure / Prod"); err != nil {
		t.Fatal(err)
	}

	got := model.ChildGroups([]string{"Crew"})
	if !slices.Equal(got, []string{"Home Assistant", "Infrastructure", "Internet"}) {
		t.Fatalf("ChildGroups(Crew) = %v, want [Home Assistant Infrastructure Internet]", got)
	}
	got = model.ChildGroups([]string{"Crew", "Infrastructure"})
	if !slices.Equal(got, []string{"Prod"}) {
		t.Fatalf("ChildGroups(Crew/Infrastructure) = %v, want [Prod]", got)
	}
}

func TestRenameGroupMovesEntriesAndKeepsHierarchy(t *testing.T) {
	model := testModel()

	if err := model.RenameGroup([]string{"Crew", "Internet"}, "Infra"); err != nil {
		t.Fatalf("RenameGroup() error = %v", err)
	}

	got := model.EntriesInPath([]string{"Crew", "Infra"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Crew/Infra)) = %d, want 2", len(got))
	}

	if len(model.EntriesInPath([]string{"Crew", "Internet"})) != 0 {
		t.Fatal("EntriesInPath(Crew/Internet) should be empty after rename")
	}
}

func TestMoveEntryChangesItsPath(t *testing.T) {
	model := testModel()

	if err := model.MoveEntry("1", []string{"Tricia", "School"}); err != nil {
		t.Fatalf("MoveEntry() error = %v", err)
	}

	got := model.EntriesInPath([]string{"Tricia", "School"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Tricia/School)) = %d, want 2", len(got))
	}
}

func TestMoveGroupMovesEntriesAndNestedGroups(t *testing.T) {
	t.Parallel()

	model := testModel()
	if err := model.CreateGroup([]string{"Crew", "Internet"}, "Infrastructure"); err != nil {
		t.Fatal(err)
	}
	if err := model.MoveGroup([]string{"Crew", "Internet"}, []string{"Tricia"}); err != nil {
		t.Fatalf("MoveGroup() error = %v", err)
	}

	got := model.EntriesInPath([]string{"Tricia", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath(Tricia/Internet)) = %d, want 2", len(got))
	}
	if len(model.EntriesInPath([]string{"Crew", "Internet"})) != 0 {
		t.Fatal("EntriesInPath(Crew/Internet) should be empty after move")
	}
	gotGroups := model.ChildGroups([]string{"Tricia", "Internet"})
	if !slices.Equal(gotGroups, []string{"Infrastructure"}) {
		t.Fatalf("ChildGroups(Tricia/Internet) = %v, want [Infrastructure]", gotGroups)
	}
}

func TestDeleteEmptyGroupRemovesItFromNavigation(t *testing.T) {
	model := testModel()

	if err := model.CreateGroup([]string{"Crew"}, "Finance"); err != nil {
		t.Fatal(err)
	}
	if err := model.DeleteGroup([]string{"Crew", "Finance"}); err != nil {
		t.Fatalf("DeleteGroup() error = %v", err)
	}

	got := model.ChildGroups([]string{"Crew"})
	want := []string{"Home Assistant", "Internet"}
	if !slices.Equal(got, want) {
		t.Fatalf("ChildGroups() = %v, want %v", got, want)
	}
}

func TestNewEntryIDReturnsUniqueNonEmptyIDs(t *testing.T) {
	a, err := NewEntryID()
	if err != nil {
		t.Fatalf("NewEntryID() error = %v", err)
	}
	b, err := NewEntryID()
	if err != nil {
		t.Fatalf("NewEntryID() error = %v", err)
	}

	if a == "" || b == "" {
		t.Fatalf("NewEntryID() returned an empty ID: %q, %q", a, b)
	}
	if a == b {
		t.Fatalf("NewEntryID() returned the same ID twice: %q", a)
	}
	if uuid := uuidForEntryID(a); uuid == (gokeepasslib.UUID{}) {
		t.Fatalf("uuidForEntryID(%q) returned the zero UUID -- NewEntryID's format doesn't round-trip", a)
	}
}

func TestNewEntryIDReportsEntropyFailure(t *testing.T) {
	wantErr := errors.New("the Bellagio entropy source is unavailable")
	_, err := newEntryID(errorReader{err: wantErr})
	if !errors.Is(err, wantErr) {
		t.Fatalf("newEntryID(errorReader) error = %v, want errors.Is(_, %v)", err, wantErr)
	}
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}

// An empty entry ID collides with the "nothing selected" sentinel used
// throughout the app (an empty SelectedEntryID), which makes the affected
// entry impossible to deselect or to hide behind a blank "add entry" form.
func TestRepairEmptyEntryIDsAssignsFreshIDsToBlankOnes(t *testing.T) {
	model := Model{
		Entries:    []Entry{{ID: "", Title: "Danny Ocean"}, {ID: "2", Title: "Bellagio Vault Console"}},
		Templates:  []Entry{{ID: "", Title: "Casino Login"}},
		RecycleBin: []Entry{{ID: "", Title: "Discarded Floor Plan"}},
	}

	got, err := model.RepairEmptyEntryIDs()
	if err != nil {
		t.Fatalf("RepairEmptyEntryIDs() error = %v", err)
	}
	if got != 3 {
		t.Fatalf("RepairEmptyEntryIDs() = %d, want 3", got)
	}

	if model.Entries[0].ID == "" {
		t.Error("Entries[0].ID still empty after repair")
	}
	if model.Entries[1].ID != "2" {
		t.Errorf("Entries[1].ID = %q, want unchanged (2)", model.Entries[1].ID)
	}
	if model.Templates[0].ID == "" {
		t.Error("Templates[0].ID still empty after repair")
	}
	if model.RecycleBin[0].ID == "" {
		t.Error("RecycleBin[0].ID still empty after repair")
	}
	if model.Entries[0].ID == model.Templates[0].ID || model.Entries[0].ID == model.RecycleBin[0].ID {
		t.Error("repaired IDs collided with each other")
	}
}

func TestRepairEmptyEntryIDsIsNoopWhenNothingIsBlank(t *testing.T) {
	model := testModel()

	got, err := model.RepairEmptyEntryIDs()
	if err != nil {
		t.Fatalf("RepairEmptyEntryIDs() error = %v", err)
	}
	if got != 0 {
		t.Fatalf("RepairEmptyEntryIDs() = %d, want 0", got)
	}
}

func TestRepairEntryIDsRepairsDuplicatesAcrossCollectionsAndHistory(t *testing.T) {
	model := Model{
		Entries: []Entry{
			{ID: "shared-id", Title: "First", History: []Entry{{ID: "history-id", Title: "First old"}}},
			{ID: "shared-id", Title: "Second", History: []Entry{{ID: "history-id", Title: "Second old"}}},
		},
		Templates:  []Entry{{ID: "shared-id", Title: "Template"}},
		RecycleBin: []Entry{{ID: "", Title: "Discarded"}},
	}
	generated := []string{"second-id", "second-history-id", "template-id", "recycle-id"}
	next := 0

	got, err := model.repairEntryIDs(func() (string, error) {
		id := generated[next]
		next++
		return id, nil
	})
	if err != nil {
		t.Fatalf("repairEntryIDs() error = %v", err)
	}
	if got != len(generated) {
		t.Fatalf("repairEntryIDs() = %d, want %d", got, len(generated))
	}

	if model.Entries[0].ID != "shared-id" || model.Entries[1].ID != "second-id" {
		t.Fatalf("entry IDs = %q, %q, want shared-id, second-id", model.Entries[0].ID, model.Entries[1].ID)
	}
	if model.Entries[0].History[0].ID != "history-id" || model.Entries[1].History[0].ID != "second-history-id" {
		t.Fatalf("history IDs = %q, %q, want history-id, second-history-id", model.Entries[0].History[0].ID, model.Entries[1].History[0].ID)
	}
	if model.Templates[0].ID != "template-id" || model.RecycleBin[0].ID != "recycle-id" {
		t.Fatalf("special collection IDs = %q, %q, want template-id, recycle-id", model.Templates[0].ID, model.RecycleBin[0].ID)
	}
}

func TestRepairEntryIDsRepairsDistinctIDsWithSameKDBXUUID(t *testing.T) {
	canonicalID := "AAAAAAAAAAAAAAAAAAAAAA=="
	nonCanonicalAlias := "AAAAAAAAAAAAAAAAAAAAAB=="
	if !uuidForEntryID(canonicalID).Compare(uuidForEntryID(nonCanonicalAlias)) {
		t.Fatal("test IDs do not map to the same KDBX UUID")
	}

	model := Model{
		Entries:    []Entry{{ID: canonicalID, Title: "Bellagio Fifth Avenue Cache"}},
		RecycleBin: []Entry{{ID: nonCanonicalAlias, Title: "Bellagio Fifth Avenue Cache"}},
	}
	repairs, err := model.repairEntryIDs(func() (string, error) {
		return "fresh-fifth-avenue-id", nil
	})
	if err != nil {
		t.Fatalf("repairEntryIDs() error = %v", err)
	}
	if repairs != 1 {
		t.Fatalf("repairEntryIDs() = %d, want 1", repairs)
	}
	if model.Entries[0].ID != canonicalID {
		t.Fatalf("first ID = %q, want preserved canonical ID", model.Entries[0].ID)
	}
	if model.RecycleBin[0].ID != "fresh-fifth-avenue-id" {
		t.Fatalf("recycled ID = %q, want fresh-fifth-avenue-id", model.RecycleBin[0].ID)
	}
	if uuidForEntryID(model.Entries[0].ID).Compare(uuidForEntryID(model.RecycleBin[0].ID)) {
		t.Fatal("repaired IDs still map to the same KDBX UUID")
	}
}

func TestRepairEmptyEntryIDsRetriesCollisionsAcrossVaultCollections(t *testing.T) {
	model := Model{
		Entries: []Entry{
			{ID: "crew-id", Title: "Rusty Ryan", History: []Entry{{ID: "history-id", Title: "Rusty Ryan Before the Heist"}}},
			{Title: "Linus Caldwell"},
		},
		Templates:  []Entry{{ID: "template-id", Title: "Bellagio Blueprint"}},
		RecycleBin: []Entry{{ID: "recycle-id", Title: "Discarded Casino Map"}},
	}
	generated := []string{"crew-id", "template-id", "history-id", "recycle-id", "fresh-linus-id"}
	next := 0

	got, err := model.repairEmptyEntryIDs(func() (string, error) {
		id := generated[next]
		next++
		return id, nil
	})
	if err != nil {
		t.Fatalf("repairEmptyEntryIDs() error = %v", err)
	}
	if got != 1 {
		t.Fatalf("repairEmptyEntryIDs() = %d, want 1", got)
	}
	if gotID := model.Entries[1].ID; gotID != "fresh-linus-id" {
		t.Errorf("model.Entries[1].ID = %q, want %q", gotID, "fresh-linus-id")
	}
}

func TestRepairEmptyEntryIDsDoesNotMutateOnEntropyFailure(t *testing.T) {
	wantErr := errors.New("the vault drill jammed")
	model := Model{Entries: []Entry{{Title: "Basher Tarr"}}}

	got, err := model.repairEmptyEntryIDs(func() (string, error) {
		return "", wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("repairEmptyEntryIDs() error = %v, want errors.Is(_, %v)", err, wantErr)
	}
	if got != 0 {
		t.Errorf("repairEmptyEntryIDs() = %d, want 0", got)
	}
	if gotID := model.Entries[0].ID; gotID != "" {
		t.Errorf("model.Entries[0].ID = %q, want empty after failed repair", gotID)
	}
}
