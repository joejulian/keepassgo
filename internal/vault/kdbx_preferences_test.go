package vault

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestKDBXPreservesDescriptiveMetadataAndPreferences(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	meta := db.Content.Meta
	meta.DatabaseName = "Bellagio Rehearsal Vault"
	meta.DatabaseDescription = "Ocean's crew plans"
	meta.DefaultUserName = "Rusty"
	meta.Color = "#29485A"
	stamp := &w.TimeWrapper{Time: time.Date(2001, 12, 7, 12, 0, 0, 0, time.UTC)}
	meta.DatabaseNameChanged, meta.DatabaseDescriptionChanged, meta.DefaultUserNameChanged = stamp, stamp, stamp
	meta.MemoryProtection = gokeepasslib.MemProtection{
		ProtectUserName: w.NewBoolWrapper(true),
		ProtectPassword: w.NewBoolWrapper(true),
		ProtectNotes:    w.NewBoolWrapper(true),
	}
	meta.MaintenanceHistoryDays, meta.HistoryMaxItems, meta.HistoryMaxSize = 42, 0, -1
	root := &db.Content.Root.Groups[0]
	root.Notes = "Crew only during rehearsal"
	root.DefaultAutoTypeSequence = "{USERNAME}{TAB}{PASSWORD}"
	root.EnableAutoType = w.NewNullableBoolWrapper(false)
	child := gokeepasslib.NewGroup()
	child.Name, child.Notes = "Loading Dock", "West gate walkthrough"
	root.Groups = []gokeepasslib.Group{child}

	encoded := encodeBellagioDatabase(t, db)
	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded), bellagioKey)
	if err != nil {
		t.Fatalf("load Bellagio vault: %v", err)
	}
	reopened := saveAndDecodeBellagio(t, model, config)
	got := reopened.Content.Meta
	if got.DatabaseName != meta.DatabaseName || got.DatabaseDescription != meta.DatabaseDescription ||
		got.DefaultUserName != meta.DefaultUserName || got.Color != meta.Color {
		t.Error("saved database description, name, default user, or color differs from the source")
	}
	if !sameStamp(got.DatabaseNameChanged, stamp) || !sameStamp(got.DatabaseDescriptionChanged, stamp) ||
		!sameStamp(got.DefaultUserNameChanged, stamp) {
		t.Error("saved descriptive database metadata lost its change timestamps")
	}
	if got.MemoryProtection != meta.MemoryProtection {
		t.Errorf("saved memory protection = %v, want %v", got.MemoryProtection, meta.MemoryProtection)
	}
	if got.MaintenanceHistoryDays != 42 || got.HistoryMaxItems != 0 || got.HistoryMaxSize != -1 {
		t.Errorf("saved history preferences (days/items/bytes) = %d/%d/%d, want 42/0/-1",
			got.MaintenanceHistoryDays, got.HistoryMaxItems, got.HistoryMaxSize)
	}
	savedRoot := reopened.Content.Root.Groups[0]
	if savedRoot.Notes != root.Notes || len(savedRoot.Groups) != 1 || savedRoot.Groups[0].Notes != child.Notes {
		t.Error("saved root or child group notes differ from the source")
	}
	if savedRoot.DefaultAutoTypeSequence != root.DefaultAutoTypeSequence || savedRoot.EnableAutoType != root.EnableAutoType {
		t.Error("saved group changed the entry auto-type defaults")
	}
}

func TestKDBXPreservesEntryAndHistoryPreferencesWithoutRestoringEditTimes(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	entry := &db.Content.Root.Groups[0].Entries[0]
	oldStamp := &w.TimeWrapper{Time: time.Date(2001, 12, 7, 12, 0, 0, 0, time.UTC)}
	entry.Times.LastModificationTime = oldStamp
	entry.Times.LocationChanged = oldStamp
	entry.Times.Expires = w.NewBoolWrapper(true)
	entry.Times.ExpiryTime = &w.TimeWrapper{Time: oldStamp.Time.AddDate(25, 0, 0)}
	entry.AutoType = gokeepasslib.AutoTypeData{
		Enabled: w.NewBoolWrapper(true), DataTransferObfuscation: 1,
		DefaultSequence: "{USERNAME}{TAB}{PASSWORD}",
		Associations: []gokeepasslib.AutoTypeAssociation{
			{Window: "Bellagio Rehearsal Console", KeystrokeSequence: "{USERNAME}{TAB}{PASSWORD}{ENTER}"},
			{Window: "Bellagio Loading Dock Console", KeystrokeSequence: "{PASSWORD}"},
		},
	}
	snapshot := gokeepasslib.NewEntry()
	snapshot.UUID = entry.UUID
	snapshot.Times.Expires = w.NewBoolWrapper(false)
	snapshot.Times.ExpiryTime = &w.TimeWrapper{Time: oldStamp.Time.AddDate(24, 0, 0)}
	snapshot.AutoType = gokeepasslib.AutoTypeData{DefaultSequence: "{USERNAME}"}
	entry.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{snapshot}}}

	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encodeBellagioDatabase(t, db)), bellagioKey)
	if err != nil {
		t.Fatalf("load Bellagio vault: %v", err)
	}
	loaded := model.Entries[0]
	model.UpsertEntry(Entry{ID: loaded.ID, Path: loaded.Path, Title: "Bellagio revised plan", Password: loaded.Password})
	reopened := saveAndDecodeBellagio(t, model, config)
	got := reopened.Content.Root.Groups[0].Entries[0]
	assertEntryPreferences(t, got, *entry)
	if got.GetTitle() != "Bellagio revised plan" || got.Times.LastModificationTime == nil ||
		!got.Times.LastModificationTime.Time.After(oldStamp.Time) || !sameStamp(got.Times.LocationChanged, oldStamp) {
		t.Error("the edit must advance modification time without moving the entry or changing the location timestamp")
	}
	if len(got.Histories) != 1 || len(got.Histories[0].Entries) != 2 {
		t.Fatalf("saved %d history containers, want one with two versions", len(got.Histories))
	}
	assertEntryPreferences(t, got.Histories[0].Entries[0], *entry)
	assertEntryPreferences(t, got.Histories[0].Entries[1], snapshot)
}

func saveAndDecodeBellagio(t *testing.T, model Model, config *KDBXConfig) *gokeepasslib.Database {
	t.Helper()
	var encoded bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&encoded, model, bellagioKey, config); err != nil {
		t.Fatalf("save Bellagio vault: %v", err)
	}
	return decodeBellagioDatabase(t, encoded.Bytes())
}

func assertEntryPreferences(t *testing.T, got, want gokeepasslib.Entry) {
	t.Helper()
	if got.Times.Expires != want.Times.Expires || !sameStamp(got.Times.ExpiryTime, want.Times.ExpiryTime) {
		t.Error("saved entry expiration differs from the source")
	}
	if !reflect.DeepEqual(got.AutoType, want.AutoType) {
		t.Error("saved entry auto-type settings differ from the source")
	}
}
