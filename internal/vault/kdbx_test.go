package vault

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestLoadKDBXBuildsModelFromNestedGroups(t *testing.T) {
	t.Parallel()

	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("correct horse battery staple"),
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{
				Groups: []gokeepasslib.Group{
					mustGroup("Root",
						mustGroup("Internet",
							mustEntry("Bellagio", "rustyryan", "https://bellagio.example.invalid", "hunter2"),
							mustEntry("Vault Console", "dannyocean", "https://vault.crew.example.invalid", "bellagio-pass-1"),
						),
						mustGroup("Security Office",
							mustEntry("Surveillance Console", "bashertarr", "https://surveillance.crew.example.invalid", "bellagio-pass-2"),
						),
					),
				},
			},
		},
	}

	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}

	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	model, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX failed: %v", err)
	}

	got := model.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 2 {
		t.Fatalf("len(EntriesInPath()) = %d, want 2", len(got))
	}

	if got[0].Title != "Bellagio" || got[0].Username != "rustyryan" || got[0].URL != "https://bellagio.example.invalid" {
		t.Fatalf("unexpected first entry: %#v", got[0])
	}

	if got[1].Title != "Vault Console" || got[1].Username != "dannyocean" || got[1].URL != "https://vault.crew.example.invalid" {
		t.Fatalf("unexpected second entry: %#v", got[1])
	}

	groups := model.ChildGroups([]string{"Root"})
	if len(groups) != 2 || groups[0] != "Internet" || groups[1] != "Security Office" {
		t.Fatalf("ChildGroups() = %v, want [Internet Security Office]", groups)
	}
}

func TestLoadKDBXRepairsDuplicateEntryIDsDeterministically(t *testing.T) {
	t.Parallel()

	sharedUUID := gokeepasslib.NewUUID()
	first := mustEntry("Bellagio Blueprint", "dannyocean", "https://vault-route.example.invalid", "vault-route")
	second := mustEntry("Bellagio Blueprint", "rustyryan", "https://elevator-route.example.invalid", "elevator-route")
	first.UUID = sharedUUID
	second.UUID = sharedUUID
	first.Values = append(first.Values, mkValue(keepassGOIDField, "shared-id"))
	second.Values = append(second.Values, mkValue(keepassGOIDField, "shared-id"))
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("correct horse battery staple"),
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{
				Groups: []gokeepasslib.Group{mustGroup("Root", first, second)},
			},
		},
	}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), MasterKey{Password: "correct horse battery staple"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(duplicate IDs) error = %v", err)
	}
	if len(model.Entries) != 2 || model.Entries[0].ID == model.Entries[1].ID {
		t.Fatalf("LoadKDBXWithConfig(duplicate IDs).Entries = %#v, want two distinct IDs", model.Entries)
	}
	if config.EntryIDRepairs != 1 {
		t.Fatalf("LoadKDBXWithConfig(duplicate IDs).EntryIDRepairs = %d, want 1", config.EntryIDRepairs)
	}

	reloaded, reloadedConfig, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), MasterKey{Password: "correct horse battery staple"})
	if err != nil {
		t.Fatalf("second LoadKDBXWithConfig(duplicate IDs) error = %v", err)
	}
	if reloadedConfig.EntryIDRepairs != 1 {
		t.Fatalf("second LoadKDBXWithConfig(duplicate IDs).EntryIDRepairs = %d, want 1", reloadedConfig.EntryIDRepairs)
	}
	if len(reloaded.Entries) != 2 || model.Entries[0].ID != reloaded.Entries[0].ID || model.Entries[1].ID != reloaded.Entries[1].ID {
		t.Fatalf("repeated decoded IDs = %#v, want stable IDs %#v", reloaded.Entries, model.Entries)
	}
}

func TestLoadKDBXReportsDuplicateSerializedUUIDsAcrossCollections(t *testing.T) {
	t.Parallel()

	sharedUUID := gokeepasslib.NewUUID()
	entry := func(id string) gokeepasslib.Entry {
		item := mustEntry("Bellagio Fifth Avenue Cache", "dannyocean", "https://vault-route.example.invalid", "vault-route")
		item.UUID = sharedUUID
		item.Values = append(item.Values, mkValue(keepassGOIDField, id))
		return item
	}
	live := entry("fifth-avenue-live")
	discarded := entry("fifth-avenue-recycle")
	recycle := mustGroup("Discarded Plans", discarded)
	root := mustGroup("Ocean's Eleven", live, recycle)
	meta := gokeepasslib.NewMetaData()
	meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	meta.RecycleBinUUID = recycle.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("correct horse battery staple"),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{root}},
		},
	}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), MasterKey{Password: "correct horse battery staple"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig() error = %v", err)
	}
	if len(model.Entries) != 1 || len(model.RecycleBin) != 1 {
		t.Fatalf("live/recycle entry counts = %d/%d, want 1/1", len(model.Entries), len(model.RecycleBin))
	}
	if model.Entries[0].ID == model.RecycleBin[0].ID {
		t.Fatal("fixture logical IDs unexpectedly match")
	}
	if config.EntryIDRepairs != 0 {
		t.Fatalf("EntryIDRepairs = %d, want 0 for distinct logical IDs", config.EntryIDRepairs)
	}
	if config.DuplicateEntryUUIDs != 1 {
		t.Fatalf("DuplicateEntryUUIDs = %d, want 1", config.DuplicateEntryUUIDs)
	}

	var rewritten bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&rewritten, model, MasterKey{Password: "correct horse battery staple"}, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey() error = %v", err)
	}
	rewrittenDB := decodeKDBXForTest(t, rewritten.Bytes(), "correct horse battery staple")
	if duplicates := countDuplicateEntryUUIDs(rewrittenDB.Content.Root.Groups); duplicates != 0 {
		t.Fatalf("rewritten duplicate entry UUIDs = %d, want 0", duplicates)
	}
}

func TestSaveKDBXRepairsDuplicateEntryIDsAtPersistenceBoundary(t *testing.T) {
	t.Parallel()

	model := Model{Entries: []Entry{
		{ID: "shared-id", Title: "Bellagio Blueprint", Path: []string{"Ocean's Eleven"}},
		{ID: "shared-id", Title: "Vault Escape Route", Path: []string{"Ocean's Eleven"}},
	}}
	var repairedEncoded bytes.Buffer
	if err := SaveKDBX(&repairedEncoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX(duplicate IDs) error = %v", err)
	}
	if model.Entries[0].ID != model.Entries[1].ID {
		t.Fatalf("SaveKDBX mutated caller IDs = %#v, want original duplicate IDs unchanged", model.Entries)
	}
	reopened, err := LoadKDBX(bytes.NewReader(repairedEncoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX(saved model) failed: %v", err)
	}
	if len(reopened.Entries) != 2 || reopened.Entries[0].ID == reopened.Entries[1].ID {
		t.Fatalf("reopened duplicate IDs = %#v, want two distinct IDs", reopened.Entries)
	}
}

func TestLoadKDBXPreservesEntryDetails(t *testing.T) {
	t.Parallel()

	entry := mustEntry("Surveillance Console", "bashertarr", "https://surveillance.crew.example.invalid", "bellagio-pass-2")
	entry.Tags = "automation; home"
	entry.Values = append(entry.Values,
		mkValue("Notes", "Long-lived token used by Codex for home automation tasks."),
		mkValue("X-Role", "automation"),
	)

	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("correct horse battery staple"),
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{
				Groups: []gokeepasslib.Group{
					mustGroup("Root", mustGroup("Security Office", entry)),
				},
			},
		},
	}

	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}

	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	model, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX failed: %v", err)
	}

	got := model.EntriesInPath([]string{"Root", "Security Office"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}

	if got[0].Password != "bellagio-pass-2" {
		t.Fatalf("Entry.Password = %q, want %q", got[0].Password, "bellagio-pass-2")
	}

	if got[0].Notes != "Long-lived token used by Codex for home automation tasks." {
		t.Fatalf("Entry.Notes = %q, want %q", got[0].Notes, "Long-lived token used by Codex for home automation tasks.")
	}

	if len(got[0].Tags) != 2 || got[0].Tags[0] != "automation" || got[0].Tags[1] != "home" {
		t.Fatalf("Entry.Tags = %v, want [automation home]", got[0].Tags)
	}

	if got[0].Fields["X-Role"] != "automation" {
		t.Fatalf("Entry.Fields[\"X-Role\"] = %q, want %q", got[0].Fields["X-Role"], "automation")
	}
}

func TestSaveKDBXRoundTripsModel(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "bellagio-pass-1",
				URL:      "https://vault.crew.example.invalid",
				Notes:    "Personal git server token entry used for automation and CLI auth.",
				Tags:     []string{"git", "infra"},
				Fields: map[string]string{
					"X-Role": "automation",
				},
				Path: []string{"Root", "Internet"},
			},
			{
				ID:       "entry-2",
				Title:    "Surveillance Console",
				Username: "bashertarr",
				Password: "bellagio-pass-2",
				URL:      "https://surveillance.crew.example.invalid",
				Notes:    "Long-lived token used by Codex for home automation tasks.",
				Tags:     []string{"automation", "home"},
				Path:     []string{"Root", "Security Office"},
			},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	got := loaded.Search("vault")
	if len(got) != 1 {
		t.Fatalf("len(Search(\"git\")) = %d, want 1", len(got))
	}

	if got[0].Entry.Notes != "Personal git server token entry used for automation and CLI auth." {
		t.Fatalf("Search(\"git\") notes = %q, want %q", got[0].Entry.Notes, "Personal git server token entry used for automation and CLI auth.")
	}

	if got[0].Entry.Fields["X-Role"] != "automation" {
		t.Fatalf("Search(\"git\") X-Role = %q, want %q", got[0].Entry.Fields["X-Role"], "automation")
	}

	homeAssistant := loaded.EntriesInPath([]string{"Root", "Security Office"})
	if len(homeAssistant) != 1 {
		t.Fatalf("len(EntriesInPath(Security Office)) = %d, want 1", len(homeAssistant))
	}

	if homeAssistant[0].Password != "bellagio-pass-2" {
		t.Fatalf("Security Office password = %q, want %q", homeAssistant[0].Password, "bellagio-pass-2")
	}
}

func TestSaveKDBXRoundTripsEntryLocationChangedTime(t *testing.T) {
	t.Parallel()

	want := time.Date(2026, time.August, 22, 19, 11, 12, 0, time.UTC)
	model := Model{Entries: []Entry{{
		ID:                "fifth-avenue-decoy",
		Title:             "Fifth Avenue Decoy",
		Path:              []string{"Root", "Internet"},
		LocationChangedAt: want,
	}}}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "eleven-person-crew"); err != nil {
		t.Fatalf("SaveKDBX(location timestamp) error = %v", err)
	}
	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(location timestamp) error = %v", err)
	}
	entry, err := loaded.EntryByID("fifth-avenue-decoy")
	if err != nil {
		t.Fatalf("EntryByID(fifth-avenue-decoy) error = %v", err)
	}
	if got := entry.LocationChangedAt; !got.Equal(want) {
		t.Errorf("EntryByID(fifth-avenue-decoy).LocationChangedAt = %v, want %v", got, want)
	}
}

func TestLegacyBlankEntryIDBecomesStableAcrossKDBXSaveAndReopen(t *testing.T) {
	t.Parallel()

	model := Model{Entries: []Entry{{Title: "Danny Ocean", Path: []string{"Root", "Bellagio"}}}}
	var first bytes.Buffer
	if err := SaveKDBX(&first, model, "eleven-person-crew"); err != nil {
		t.Fatalf("SaveKDBX(legacy model) error = %v", err)
	}
	loaded, err := LoadKDBX(bytes.NewReader(first.Bytes()), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(legacy model) error = %v", err)
	}
	if len(loaded.Entries) != 1 || loaded.Entries[0].ID == "" {
		t.Fatalf("LoadKDBX(legacy model).Entries = %#v, want one entry with a repaired ID", loaded.Entries)
	}
	firstID := loaded.Entries[0].ID

	var second bytes.Buffer
	if err := SaveKDBX(&second, loaded, "eleven-person-crew"); err != nil {
		t.Fatalf("SaveKDBX(repaired model) error = %v", err)
	}
	reopened, err := LoadKDBX(bytes.NewReader(second.Bytes()), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(repaired model) error = %v", err)
	}
	if len(reopened.Entries) != 1 || reopened.Entries[0].ID != firstID {
		t.Fatalf("reopened entry ID = %q, want stable repaired ID %q", reopened.Entries[0].ID, firstID)
	}
}

func TestSaveKDBXRoundTripsTemplates(t *testing.T) {
	t.Parallel()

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

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	if len(loaded.Templates) != 1 {
		t.Fatalf("len(Templates) = %d, want 1", len(loaded.Templates))
	}

	if loaded.Templates[0].Title != "Website Login" {
		t.Fatalf("Templates[0].Title = %q, want %q", loaded.Templates[0].Title, "Website Login")
	}

	if loaded.Templates[0].Fields["Environment"] != "prod" {
		t.Fatalf("Templates[0].Fields[Environment] = %q, want %q", loaded.Templates[0].Fields["Environment"], "prod")
	}

	if len(loaded.Entries) != 0 {
		t.Fatalf("len(Entries) = %d, want 0", len(loaded.Entries))
	}
}

func TestSaveKDBXRoundTripsRemoteProfiles(t *testing.T) {
	t.Parallel()

	model := Model{
		RemoteProfiles: []RemoteProfile{
			{
				ID:      "bellagio-webdav",
				Name:    "Bellagio Vault",
				Backend: RemoteBackendWebDAV,
				BaseURL: "https://dav.example.invalid/remote.php/dav",
				Path:    "files/bellagio/keepass.kdbx",
			},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	if len(loaded.RemoteProfiles) != 1 {
		t.Fatalf("len(RemoteProfiles) = %d, want 1", len(loaded.RemoteProfiles))
	}

	got := loaded.RemoteProfiles[0]
	if got.ID != "bellagio-webdav" || got.Name != "Bellagio Vault" {
		t.Fatalf("loaded remote profile = %#v, want bellagio-webdav Bellagio Vault", got)
	}
	if got.Backend != RemoteBackendWebDAV {
		t.Fatalf("remote backend = %q, want %q", got.Backend, RemoteBackendWebDAV)
	}
	if got.BaseURL != "https://dav.example.invalid/remote.php/dav" {
		t.Fatalf("remote base URL = %q, want remote.php/dav URL", got.BaseURL)
	}
	if got.Path != "files/bellagio/keepass.kdbx" {
		t.Fatalf("remote path = %q, want files/bellagio/keepass.kdbx", got.Path)
	}
}

func TestSaveKDBXRoundTripsEntryHistory(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "new-token",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
				History: []Entry{
					{
						ID:       "entry-1-old",
						Title:    "Vault Console",
						Username: "dannyocean",
						Password: "old-token",
						URL:      "https://vault.crew.example.invalid",
						Path:     []string{"Root", "Internet"},
						Notes:    "Original version",
					},
				},
			},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	got := loaded.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}

	if len(got[0].History) != 1 {
		t.Fatalf("len(History) = %d, want 1", len(got[0].History))
	}

	if got[0].History[0].Password != "old-token" || got[0].History[0].Notes != "Original version" {
		t.Fatalf("History[0] = %#v, want preserved prior version", got[0].History[0])
	}
}

func TestKDBXReopenRecoversNestedLegacyHistoryAsFlatVersions(t *testing.T) {
	t.Parallel()
	const password = "Ocean rehearsal"
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	db.Credentials = gokeepasslib.NewPasswordCredentials(password)
	root := gokeepasslib.NewGroup()
	root.Name = "Bellagio"
	entry := marshalTestEntry(t, db, Entry{ID: "bellagio-route", Notes: "Service elevator"})
	displaced := marshalTestEntry(t, db, Entry{ID: "loading-dock-route", Notes: "Loading dock"})
	older := marshalTestEntry(t, db, Entry{ID: "roof-route", Notes: "Roof"})
	displaced.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{older}}}
	entry.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{displaced}}}
	root.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{root}

	loaded, err := LoadKDBX(bytes.NewReader(encodeKDBXForTest(t, db)), password)
	if err != nil {
		t.Fatalf("LoadKDBX(nested Bellagio history) = %v, want success", err)
	}
	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, loaded, password); err != nil {
		t.Fatalf("SaveKDBX(Bellagio recovered history) = %v, want success", err)
	}
	saved := decodeKDBXForTest(t, encoded.Bytes(), password)
	var notes []string
	for _, history := range saved.Content.Root.Groups[0].Entries[0].Histories {
		for _, version := range history.Entries {
			notes = append(notes, version.GetContent("Notes"))
			if len(version.Histories) != 0 {
				t.Error("saved Bellagio history still contains a nested version")
			}
		}
	}
	if want := []string{"Loading dock", "Roof"}; !slices.Equal(notes, want) {
		t.Errorf("saved Bellagio KDBX history = %q, want %q", notes, want)
	}
}

func TestSaveKDBXRoundTripsRecycleBinEntries(t *testing.T) {
	t.Parallel()

	model := Model{
		RecycleBin: []Entry{
			{
				ID:       "entry-1",
				Title:    "Surveillance Console",
				Username: "bashertarr",
				Password: "bellagio-pass-2",
				URL:      "https://surveillance.crew.example.invalid",
				Path:     []string{"Root", "Security Office"},
			},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	if len(loaded.RecycleBin) != 1 {
		t.Fatalf("len(RecycleBin) = %d, want 1", len(loaded.RecycleBin))
	}

	if loaded.RecycleBin[0].Title != "Surveillance Console" {
		t.Fatalf("RecycleBin[0].Title = %q, want %q", loaded.RecycleBin[0].Title, "Surveillance Console")
	}

	if len(loaded.RecycleBin[0].Path) != 2 || loaded.RecycleBin[0].Path[0] != "Root" || loaded.RecycleBin[0].Path[1] != "Security Office" {
		t.Fatalf("RecycleBin[0].Path = %v, want [Root Security Office]", loaded.RecycleBin[0].Path)
	}

	if len(loaded.Entries) != 0 {
		t.Fatalf("len(Entries) = %d, want 0", len(loaded.Entries))
	}
}

func TestLoadKDBXWithKeyFileCredentials(t *testing.T) {
	t.Parallel()

	keyData := []byte(`<?xml version="1.0" encoding="utf-8"?>
<KeyFile>
  <Meta>
    <Version>1.0</Version>
  </Meta>
  <Key>
    <Data>PbLBYmgEXFhLWf2gxoBMARXgDZGE7f34tr+anCw52LI=</Data>
  </Key>
</KeyFile>
`)

	credentials, err := newCredentials(MasterKey{KeyFileData: keyData})
	if err != nil {
		t.Fatalf("newCredentials() error = %v", err)
	}

	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: credentials,
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{
				Groups: []gokeepasslib.Group{
					mustGroup("Root", mustGroup("Internet", mustEntry("Vault Console", "dannyocean", "https://vault.crew.example.invalid", "bellagio-pass-1"))),
				},
			},
		},
	}

	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}

	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	model, err := LoadKDBXWithKey(bytes.NewReader(encoded.Bytes()), MasterKey{KeyFileData: keyData})
	if err != nil {
		t.Fatalf("LoadKDBXWithKey() error = %v", err)
	}

	got := model.Search("vault")
	if len(got) != 1 || got[0].Entry.Password != "bellagio-pass-1" {
		t.Fatalf("LoadKDBXWithKey() = %#v, want password-preserving vault entry", got)
	}
}

func TestLoadKDBXWithCompositeCredentials(t *testing.T) {
	t.Parallel()

	keyData := []byte(`<?xml version="1.0" encoding="utf-8"?>
<KeyFile>
  <Meta>
    <Version>1.0</Version>
  </Meta>
  <Key>
    <Data>PbLBYmgEXFhLWf2gxoBMARXgDZGE7f34tr+anCw52LI=</Data>
  </Key>
</KeyFile>
`)

	credentials, err := newCredentials(MasterKey{
		Password:    "correct horse battery staple",
		KeyFileData: keyData,
	})
	if err != nil {
		t.Fatalf("newCredentials() error = %v", err)
	}

	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: credentials,
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{
				Groups: []gokeepasslib.Group{
					mustGroup("Root", mustGroup("Security Office", mustEntry("Surveillance Console", "bashertarr", "https://surveillance.crew.example.invalid", "bellagio-pass-2"))),
				},
			},
		},
	}

	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}

	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	model, err := LoadKDBXWithKey(bytes.NewReader(encoded.Bytes()), MasterKey{
		Password:    "correct horse battery staple",
		KeyFileData: keyData,
	})
	if err != nil {
		t.Fatalf("LoadKDBXWithKey() error = %v", err)
	}

	got := model.EntriesInPath([]string{"Root", "Security Office"})
	if len(got) != 1 || got[0].Password != "bellagio-pass-2" {
		t.Fatalf("LoadKDBXWithKey() = %#v, want Security Office entry with password", got)
	}
}

func TestLoadKDBXReturnsInvalidCredentialsError(t *testing.T) {
	t.Parallel()

	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("correct horse battery staple"),
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{
				Groups: []gokeepasslib.Group{
					mustGroup("Root", mustGroup("Internet", mustEntry("Vault Console", "dannyocean", "https://vault.crew.example.invalid", "bellagio-pass-1"))),
				},
			},
		},
	}

	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries failed: %v", err)
	}

	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	_, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "definitely wrong password")
	if !errors.Is(err, ErrInvalidMasterKey) {
		t.Fatalf("LoadKDBX() error = %v, want %v", err, ErrInvalidMasterKey)
	}
}

func TestSaveKDBXWithKeyRoundTripsModel(t *testing.T) {
	t.Parallel()

	keyData := []byte(`<?xml version="1.0" encoding="utf-8"?>
<KeyFile>
  <Meta>
    <Version>1.0</Version>
  </Meta>
  <Key>
    <Data>PbLBYmgEXFhLWf2gxoBMARXgDZGE7f34tr+anCw52LI=</Data>
  </Key>
</KeyFile>
`)

	model := Model{
		Entries: []Entry{
			{
				ID:       "vault-console",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "bellagio-pass-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBXWithKey(&encoded, model, MasterKey{KeyFileData: keyData}); err != nil {
		t.Fatalf("SaveKDBXWithKey() error = %v", err)
	}

	loaded, err := LoadKDBXWithKey(bytes.NewReader(encoded.Bytes()), MasterKey{KeyFileData: keyData})
	if err != nil {
		t.Fatalf("LoadKDBXWithKey() error = %v", err)
	}

	got := loaded.Search("vault")
	if len(got) != 1 || got[0].Entry.Password != "bellagio-pass-1" {
		t.Fatalf("round-trip with key file = %#v, want vault entry with password", got)
	}
}

func TestSaveKDBXWithCompositeKeyRoundTripsModel(t *testing.T) {
	t.Parallel()

	keyData := []byte(`<?xml version="1.0" encoding="utf-8"?>
<KeyFile>
  <Meta>
    <Version>1.0</Version>
  </Meta>
  <Key>
    <Data>PbLBYmgEXFhLWf2gxoBMARXgDZGE7f34tr+anCw52LI=</Data>
  </Key>
</KeyFile>
`)

	model := Model{
		Entries: []Entry{
			{
				ID:       "surveillance-console",
				Title:    "Surveillance Console",
				Username: "bashertarr",
				Password: "bellagio-pass-2",
				URL:      "https://surveillance.crew.example.invalid",
				Path:     []string{"Root", "Security Office"},
			},
		},
	}

	key := MasterKey{
		Password:    "correct horse battery staple",
		KeyFileData: keyData,
	}

	var encoded bytes.Buffer
	if err := SaveKDBXWithKey(&encoded, model, key); err != nil {
		t.Fatalf("SaveKDBXWithKey() error = %v", err)
	}

	loaded, err := LoadKDBXWithKey(bytes.NewReader(encoded.Bytes()), key)
	if err != nil {
		t.Fatalf("LoadKDBXWithKey() error = %v", err)
	}

	got := loaded.EntriesInPath([]string{"Root", "Security Office"})
	if len(got) != 1 || got[0].Password != "bellagio-pass-2" {
		t.Fatalf("composite key round-trip = %#v, want Security Office entry with password", got)
	}
}

func TestKDBXRoundTripsEntryAttachments(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "vault-console",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "bellagio-pass-1",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"Root", "Internet"},
				Attachments: map[string][]byte{
					"token.txt": []byte("secret attachment contents"),
				},
			},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	got := loaded.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}

	if string(got[0].Attachments["token.txt"]) != "secret attachment contents" {
		t.Fatalf("attachment contents = %q, want %q", string(got[0].Attachments["token.txt"]), "secret attachment contents")
	}
}

func TestKDBXReopenCyclesPreserveStableIDsAndCrossFeatureState(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "bellagio-pass-2",
				URL:      "https://vault.crew.example.invalid",
				Notes:    "Current credential",
				Path:     []string{"Root", "Internet"},
				Attachments: map[string][]byte{
					"token.txt": []byte("secret attachment contents"),
				},
				History: []Entry{
					{
						ID:       "entry-1-history-1",
						Title:    "Vault Console",
						Username: "dannyocean",
						Password: "bellagio-pass-1",
						URL:      "https://vault.crew.example.invalid",
						Notes:    "Original credential",
						Path:     []string{"Root", "Internet"},
					},
				},
			},
		},
		Templates: []Entry{
			{
				ID:       "tpl-1",
				Title:    "Website Login",
				Username: "template-user",
				Password: "template-password",
				Path:     []string{"Templates", "Web"},
			},
		},
		RecycleBin: []Entry{
			{
				ID:       "deleted-1",
				Title:    "Retired Entry",
				Username: "archived-user",
				Password: "retired-token",
				Path:     []string{"Root", "Archive"},
			},
		},
		Groups: [][]string{
			{"Root", "Archive"},
			{"Root", "Empty Group"},
			{"Templates", "Web"},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX(first cycle) error = %v", err)
	}

	reopened, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX(first cycle) error = %v", err)
	}

	encoded.Reset()
	if err := SaveKDBX(&encoded, reopened, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX(second cycle) error = %v", err)
	}

	reopened, err = LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX(second cycle) error = %v", err)
	}

	got := reopened.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath(Root/Internet)) = %d, want 1", len(got))
	}
	if got[0].ID != "entry-1" {
		t.Fatalf("entry ID after reopen cycles = %q, want %q", got[0].ID, "entry-1")
	}
	if len(got[0].History) != 1 {
		t.Fatalf("len(History) after reopen cycles = %d, want 1", len(got[0].History))
	}
	if got[0].History[0].ID != "entry-1-history-1" {
		t.Fatalf("history ID after reopen cycles = %q, want %q", got[0].History[0].ID, "entry-1-history-1")
	}
	if string(got[0].Attachments["token.txt"]) != "secret attachment contents" {
		t.Fatalf("attachment after reopen cycles = %q, want %q", string(got[0].Attachments["token.txt"]), "secret attachment contents")
	}

	if len(reopened.Templates) != 1 || reopened.Templates[0].Path[1] != "Web" {
		t.Fatalf("Templates after reopen cycles = %#v, want Website Login in Templates/Web", reopened.Templates)
	}
	if len(reopened.RecycleBin) != 1 || reopened.RecycleBin[0].Path[1] != "Archive" {
		t.Fatalf("RecycleBin after reopen cycles = %#v, want recycled entry in Root/Archive", reopened.RecycleBin)
	}

	rootGroups := reopened.ChildGroups([]string{"Root"})
	if !slices.Equal(rootGroups, []string{"Archive", "Empty Group", "Internet"}) {
		t.Fatalf("ChildGroups(Root) after reopen cycles = %v, want [Archive Empty Group Internet]", rootGroups)
	}
	templateGroups := reopened.ChildGroups([]string{"Templates"})
	if !slices.Equal(templateGroups, []string{"Web"}) {
		t.Fatalf("ChildGroups(Templates) after reopen cycles = %v, want [Web]", templateGroups)
	}
}

func TestKDBXKeepassRootEntriesPreserveAttachmentsWithTemplates(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "entry-1",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "bellagio-pass-2",
				URL:      "https://vault.crew.example.invalid",
				Path:     []string{"keepass", "Internet"},
				Attachments: map[string][]byte{
					"token.txt": []byte("secret attachment contents"),
				},
			},
		},
		Templates: []Entry{
			{
				ID:       "tpl-1",
				Title:    "Website Login",
				Username: "template-user",
				Password: "template-password",
				Path:     []string{"Templates", "Web"},
			},
		},
		Groups: [][]string{
			{"keepass", "Internet"},
			{"Templates", "Web"},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveKDBX() error = %v", err)
	}

	loaded, err := LoadKDBX(bytes.NewReader(encoded.Bytes()), "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadKDBX() error = %v", err)
	}

	got := loaded.EntriesInPath([]string{"keepass", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}
	if string(got[0].Attachments["token.txt"]) != "secret attachment contents" {
		t.Fatalf("attachment contents = %q, want %q", string(got[0].Attachments["token.txt"]), "secret attachment contents")
	}
}

func TestSaveKDBXWritesOneKeePassRootGroupWithStandardSpecialGroupMetadata(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{{
			ID:    "danny-plan",
			Title: "Danny Ocean's Bellagio Plan",
			Path:  []string{"keepass", "Crew"},
		}},
		Templates: []Entry{{
			ID:    "blueprint-template",
			Title: "Bellagio Blueprint",
			Path:  []string{"Templates", "Blueprints"},
		}},
		RecycleBin: []Entry{{
			ID:    "retired-route",
			Title: "Retired Escape Route",
			Path:  []string{"keepass", "Archive"},
		}},
		Groups: [][]string{
			{"keepass", "Crew"},
			{"Templates", "Blueprints"},
		},
	}

	var encoded bytes.Buffer
	if err := SaveKDBX(&encoded, model, "eleven-person-crew"); err != nil {
		t.Fatalf("SaveKDBX(model) error = %v", err)
	}
	db := decodeKDBXForTest(t, encoded.Bytes(), "eleven-person-crew")

	if got := len(db.Content.Root.Groups); got != 1 {
		t.Fatalf("len(SaveKDBX(model).Root.Groups) = %d, want 1 KeePass root group", got)
	}
	root := db.Content.Root.Groups[0]
	if root.Name != "keepass" {
		t.Errorf("SaveKDBX(model).Root.Groups[0].Name = %q, want %q", root.Name, "keepass")
	}
	templates := childGroupByName(t, root, "Templates")
	recycleBin := childGroupByName(t, root, "Recycle Bin")
	if got, want := db.Content.Meta.EntryTemplatesGroup, marshalUUID(templates.UUID); got != want {
		t.Errorf("SaveKDBX(model).Meta.EntryTemplatesGroup = %q, want template group UUID %q", got, want)
	}
	if !db.Content.Meta.RecycleBinUUID.Compare(recycleBin.UUID) {
		t.Errorf("SaveKDBX(model).Meta.RecycleBinUUID = %q, want recycle-bin group UUID %q", marshalUUID(db.Content.Meta.RecycleBinUUID), marshalUUID(recycleBin.UUID))
	}

	loaded, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded.Bytes()), MasterKey{Password: "eleven-person-crew"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(saved model) error = %v", err)
	}
	var reopened bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&reopened, loaded, MasterKey{Password: "eleven-person-crew"}, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(reopened model) error = %v", err)
	}
	reopenedDB := decodeKDBXForTest(t, reopened.Bytes(), "eleven-person-crew")
	if !reopenedDB.Content.Root.Groups[0].UUID.Compare(root.UUID) {
		t.Errorf("reopened root UUID = %q, want preserved UUID %q", marshalUUID(reopenedDB.Content.Root.Groups[0].UUID), marshalUUID(root.UUID))
	}
}

func TestLoadKDBXDoesNotTreatReservedRootNameAsACollection(t *testing.T) {
	t.Parallel()

	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("eleven-person-crew"),
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{
				mustGroup("Templates", mustEntry("Rusty Ryan's Casino Login", "rusty", "https://casino.example.invalid", "inside-man")),
			}},
		},
	}
	encoded := encodeKDBXForTest(t, db)

	model, err := LoadKDBX(bytes.NewReader(encoded), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(valid Templates-root vault) error = %v", err)
	}
	if got := len(model.Entries); got != 1 {
		t.Errorf("len(LoadKDBX(valid Templates-root vault).Entries) = %d, want 1 ordinary entry", got)
	}
	if got := len(model.Templates); got != 0 {
		t.Errorf("len(LoadKDBX(valid Templates-root vault).Templates) = %d, want 0 without template metadata", got)
	}
}

func TestLoadKDBXUsesGroupUUIDMetadataForTemplatesAndRecycleBin(t *testing.T) {
	t.Parallel()

	templates := mustGroup("Blueprint Library", mustEntry("Bellagio Blueprint", "linus", "https://blueprints.example.invalid", "vault-drill"))
	recycleBin := mustGroup("Discarded Plans", mustEntry("Retired Escape Route", "basher", "https://routes.example.invalid", "pinch"))
	root := mustGroup("Ocean's Eleven", templates, recycleBin)
	meta := gokeepasslib.NewMetaData()
	meta.EntryTemplatesGroup = marshalUUID(templates.UUID)
	meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	meta.RecycleBinUUID = recycleBin.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("eleven-person-crew"),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{root}},
		},
	}
	encoded := encodeKDBXForTest(t, db)

	model, err := LoadKDBX(bytes.NewReader(encoded), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(UUID-role vault) error = %v", err)
	}
	if got := len(model.Templates); got != 1 || model.Templates[0].Title != "Bellagio Blueprint" {
		t.Errorf("LoadKDBX(UUID-role vault).Templates = %#v, want Bellagio Blueprint", model.Templates)
	}
	if got := len(model.RecycleBin); got != 1 || model.RecycleBin[0].Title != "Retired Escape Route" {
		t.Errorf("LoadKDBX(UUID-role vault).RecycleBin = %#v, want Retired Escape Route", model.RecycleBin)
	}
	if got := len(model.Entries); got != 0 {
		t.Errorf("len(LoadKDBX(UUID-role vault).Entries) = %d, want 0 special-group entries in ordinary entries", got)
	}
}

func TestLoadKDBXRejectsRecycleBinMetadataPointingAtDatabaseRoot(t *testing.T) {
	t.Parallel()

	root := mustGroup(
		"Ocean's Eleven",
		mustGroup("Crew", mustEntry("Danny Ocean", "danny", "https://bellagio.example.invalid", "eleven")),
		mustGroup("Recycle Bin", mustEntry("Retired Escape Route", "basher", "https://routes.example.invalid", "pinch")),
	)
	meta := gokeepasslib.NewMetaData()
	meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	meta.RecycleBinUUID = root.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("eleven-person-crew"),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{root}},
		},
	}
	encoded := encodeKDBXForTest(t, db)

	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded), MasterKey{Password: "eleven-person-crew"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(root-marked-as-recycle vault) error = %v", err)
	}
	if got := len(model.Entries); got != 2 {
		t.Errorf("len(LoadKDBX(root-marked-as-recycle vault).Entries) = %d, want 2 ordinary entries", got)
	}
	if got := len(model.RecycleBin); got != 0 {
		t.Errorf("len(LoadKDBX(root-marked-as-recycle vault).RecycleBin) = %d, want 0 because root metadata is invalid", got)
	}

	var synchronized bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&synchronized, model, MasterKey{Password: "eleven-person-crew"}, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(root-marked-as-recycle vault) error = %v", err)
	}
	saved := decodeKDBXForTest(t, synchronized.Bytes(), "eleven-person-crew")
	if got := len(saved.Content.Root.Groups); got != 1 {
		t.Fatalf("len(saved root-marked-as-recycle vault.Root.Groups) = %d, want 1", got)
	}
	savedRoot := saved.Content.Root.Groups[0]
	crew := childGroupByName(t, savedRoot, "Crew")
	if got := len(crew.Entries); got != 1 {
		t.Errorf("len(saved root-marked-as-recycle vault Crew.Entries) = %d, want 1", got)
	}
}

func TestLoadKDBXUnwrapsDuplicateRootRecycleBinContainer(t *testing.T) {
	t.Parallel()

	root := mustGroup("Ocean's Eleven")
	recycleWrapper := mustGroup(
		"Recycle Bin",
		mustEntry("Rusty Ryan", "rusty", "https://bellagio.example.invalid", "eleven"),
		mustGroup("Crew", mustEntry("Danny Ocean", "danny", "https://vault.example.invalid", "inside-man")),
		mustGroup("Recycle Bin", mustEntry("Retired Escape Route", "basher", "https://routes.example.invalid", "pinch")),
	)
	recycleWrapper.UUID = root.UUID
	root.Groups = []gokeepasslib.Group{recycleWrapper}
	meta := gokeepasslib.NewMetaData()
	meta.RecycleBinEnabled = w.NewBoolWrapper(true)
	meta.RecycleBinUUID = root.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("eleven-person-crew"),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{root}},
		},
	}
	encoded := encodeKDBXForTest(t, db)

	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded), MasterKey{Password: "eleven-person-crew"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(duplicate-root recycle wrapper) error = %v", err)
	}
	if !config.InvalidRecycleRootTree {
		t.Error("LoadKDBXWithConfig(duplicate-root recycle wrapper).InvalidRecycleRootTree = false, want true")
	}
	if got := len(model.Entries); got != 3 {
		t.Errorf("len(LoadKDBX(duplicate-root recycle wrapper).Entries) = %d, want 3 recovered ordinary entries", got)
	}
	if got := len(model.RecycleBin); got != 0 {
		t.Errorf("len(LoadKDBX(duplicate-root recycle wrapper).RecycleBin) = %d, want 0 after rejecting invalid metadata", got)
	}

	var recovered bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&recovered, model, MasterKey{Password: "eleven-person-crew"}, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(recovered duplicate-root recycle wrapper) error = %v", err)
	}
	saved := decodeKDBXForTest(t, recovered.Bytes(), "eleven-person-crew")
	savedRoot := saved.Content.Root.Groups[0]
	crew := childGroupByName(t, savedRoot, "Crew")
	if got := len(crew.Entries); got != 1 {
		t.Errorf("len(recovered duplicate-root vault Crew.Entries) = %d, want 1", got)
	}
	if got := len(savedRoot.Entries); got != 1 {
		t.Errorf("len(recovered duplicate-root vault root.Entries) = %d, want 1", got)
	}
}

func TestLoadKDBXTreatsDisabledRecycleBinAsOrdinaryGroup(t *testing.T) {
	t.Parallel()

	discardedPlans := mustGroup("Discarded Plans", mustEntry("Unused Route", "linus", "https://routes.example.invalid", "pinch"))
	meta := gokeepasslib.NewMetaData()
	meta.RecycleBinEnabled = w.NewBoolWrapper(false)
	meta.RecycleBinUUID = discardedPlans.UUID
	db := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("eleven-person-crew"),
		Content: &gokeepasslib.DBContent{
			Meta: meta,
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{
				mustGroup("Ocean's Eleven", discardedPlans),
			}},
		},
	}
	encoded := encodeKDBXForTest(t, db)

	model, err := LoadKDBX(bytes.NewReader(encoded), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(disabled recycle-bin vault) error = %v", err)
	}
	if got := len(model.Entries); got != 1 {
		t.Errorf("len(LoadKDBX(disabled recycle-bin vault).Entries) = %d, want 1 ordinary entry", got)
	}
	if got := len(model.RecycleBin); got != 0 {
		t.Errorf("len(LoadKDBX(disabled recycle-bin vault).RecycleBin) = %d, want 0", got)
	}
}

func TestLegacyKeePassGOMultiRootVaultMigratesOnSave(t *testing.T) {
	t.Parallel()

	legacy := &gokeepasslib.Database{
		Header:      gokeepasslib.NewHeader(),
		Credentials: gokeepasslib.NewPasswordCredentials("eleven-person-crew"),
		Content: &gokeepasslib.DBContent{
			Meta: gokeepasslib.NewMetaData(),
			Root: &gokeepasslib.RootData{Groups: []gokeepasslib.Group{
				mustGroup("keepass", mustGroup("Crew", mustEntry("Danny Ocean", "danny", "https://bellagio.example.invalid", "eleven"))),
				mustGroup("Templates", mustEntry("Casino Login Blueprint", "linus", "https://templates.example.invalid", "blueprint")),
				mustGroup("Recycle Bin", mustGroup("Archive", mustEntry("Retired Inside Man", "saul", "https://archive.example.invalid", "retired"))),
			}},
		},
	}
	legacyBytes := encodeKDBXForTest(t, legacy)

	model, config, err := LoadKDBXWithConfig(bytes.NewReader(legacyBytes), MasterKey{Password: "eleven-person-crew"})
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(legacy KeePassGO vault) error = %v", err)
	}
	var migrated bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&migrated, model, MasterKey{Password: "eleven-person-crew"}, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(legacy KeePassGO vault) error = %v", err)
	}
	raw := decodeKDBXForTest(t, migrated.Bytes(), "eleven-person-crew")
	if got := len(raw.Content.Root.Groups); got != 1 {
		t.Fatalf("len(migrated legacy vault.Root.Groups) = %d, want 1", got)
	}
	migratedRoot := raw.Content.Root.Groups[0]
	if !migratedRoot.UUID.Compare(legacy.Content.Root.Groups[0].UUID) {
		t.Errorf("migrated root UUID changed")
	}
	migratedCrew := childGroupByName(t, migratedRoot, "Crew")
	legacyCrew := childGroupByName(t, legacy.Content.Root.Groups[0], "Crew")
	if !migratedCrew.UUID.Compare(legacyCrew.UUID) {
		t.Errorf("migrated Crew group UUID changed")
	}
	migratedTemplates := childGroupByName(t, migratedRoot, "Templates")
	if !migratedTemplates.UUID.Compare(legacy.Content.Root.Groups[1].UUID) {
		t.Errorf("migrated Templates group UUID changed")
	}
	migratedRecycleBin := childGroupByName(t, migratedRoot, "Recycle Bin")
	if !migratedRecycleBin.UUID.Compare(legacy.Content.Root.Groups[2].UUID) {
		t.Errorf("migrated Recycle Bin group UUID changed")
	}
	migratedArchive := childGroupByName(t, migratedRecycleBin, "Archive")
	legacyArchive := childGroupByName(t, legacy.Content.Root.Groups[2], "Archive")
	if !migratedArchive.UUID.Compare(legacyArchive.UUID) {
		t.Errorf("migrated Archive group UUID changed")
	}

	reopened, err := LoadKDBX(bytes.NewReader(migrated.Bytes()), "eleven-person-crew")
	if err != nil {
		t.Fatalf("LoadKDBX(migrated legacy vault) error = %v", err)
	}
	if got := len(reopened.Entries); got != 1 {
		t.Errorf("len(migrated legacy vault.Entries) = %d, want 1", got)
	}
	if got := len(reopened.Templates); got != 1 {
		t.Errorf("len(migrated legacy vault.Templates) = %d, want 1", got)
	}
	if got := len(reopened.RecycleBin); got != 1 {
		t.Errorf("len(migrated legacy vault.RecycleBin) = %d, want 1", got)
	}
}

func mustGroup(name string, children ...any) gokeepasslib.Group {
	group := gokeepasslib.NewGroup()
	group.Name = name
	for _, child := range children {
		switch value := child.(type) {
		case gokeepasslib.Group:
			group.Groups = append(group.Groups, value)
		case gokeepasslib.Entry:
			group.Entries = append(group.Entries, value)
		default:
			panic("unsupported child type")
		}
	}
	return group
}

func encodeKDBXForTest(t *testing.T, db *gokeepasslib.Database) []byte {
	t.Helper()
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(test database) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(test database) error = %v", err)
	}
	return encoded.Bytes()
}

func decodeKDBXForTest(t *testing.T, encoded []byte, password string) *gokeepasslib.Database {
	t.Helper()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(password)
	if err := gokeepasslib.NewDecoder(bytes.NewReader(encoded)).Decode(db); err != nil {
		t.Fatalf("Decode(test database) error = %v", err)
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		t.Fatalf("UnlockProtectedEntries(test database) error = %v", err)
	}
	return db
}

func childGroupByName(t *testing.T, parent gokeepasslib.Group, name string) gokeepasslib.Group {
	t.Helper()
	for _, group := range parent.Groups {
		if group.Name == name {
			return group
		}
	}
	t.Fatalf("childGroupByName(%q, %q) did not find group", parent.Name, name)
	return gokeepasslib.Group{}
}

func mustEntry(title, username, url, password string) gokeepasslib.Entry {
	entry := gokeepasslib.NewEntry()
	entry.Values = append(entry.Values,
		mkValue("Title", title),
		mkValue("UserName", username),
		mkValue("URL", url),
		mkProtectedValue("Password", password),
	)
	return entry
}

func mkValue(key, value string) gokeepasslib.ValueData {
	return gokeepasslib.ValueData{Key: key, Value: gokeepasslib.V{Content: value}}
}

func mkProtectedValue(key, value string) gokeepasslib.ValueData {
	return gokeepasslib.ValueData{
		Key:   key,
		Value: gokeepasslib.V{Content: value, Protected: w.NewBoolWrapper(true)},
	}
}
