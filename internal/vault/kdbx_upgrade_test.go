package vault

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

var bellagioKey = MasterKey{Password: "bellagio-rehearsal"}

func marshalTestEntry(t *testing.T, db *gokeepasslib.Database, entry Entry) gokeepasslib.Entry {
	t.Helper()
	encoded, err := marshalEntry(db, entry)
	if err != nil {
		t.Fatalf("marshalEntry(%q) error = %v", entry.ID, err)
	}
	return encoded
}

func TestKDBX41SaveReopenPreservesSecurityAndMetadata(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion41())
	header := db.Header.FileHeaders
	header.KdfParameters.UUID = gokeepasslib.KdfArgon2id
	header.KdfParameters.Memory *= 2
	header.KdfParameters.Iterations++
	header.KdfParameters.Parallelism = 2
	stamp := &w.TimeWrapper{Time: time.Date(2001, 12, 7, 12, 0, 0, 0, time.UTC)}
	custom := func(key string) []gokeepasslib.CustomData {
		return []gokeepasslib.CustomData{{Key: key, Value: "Bellagio blueprint", LastModificationTime: stamp}}
	}
	icon := gokeepasslib.CustomIcon{
		UUID: gokeepasslib.NewUUID(), Name: "Bellagio", LastModificationTime: stamp,
		Data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAACklEQVR4nGMAAQAABQABDQottAAAAABJRU5ErkJggg==",
	}
	previousGroup := gokeepasslib.NewUUID()
	db.Content.Meta.CustomIcons = []gokeepasslib.CustomIcon{icon}
	db.Content.Meta.CustomData = custom("crew.database")
	db.Content.Meta.MasterKeyChangeForceOnce = new(w.NewBoolWrapper(true))
	root := &db.Content.Root.Groups[0]
	root.CustomData = custom("crew.group")
	root.PreviousParentGroup = &previousGroup
	root.Tags = "rehearsal"
	root.CustomIconUUID = icon.UUID
	entry := &root.Entries[0]
	entry.CustomIconUUID = icon.UUID
	entry.QualityCheck = new(w.NewBoolWrapper(false))
	entry.PreviousParentGroup = &previousGroup
	entry.CustomData = custom("crew.entry")
	historical := gokeepasslib.NewEntry()
	historical.UUID = entry.UUID
	historical.Values = []gokeepasslib.ValueData{value("Title", "Ocean's first plan")}
	historical.CustomData = custom("crew.history")
	entry.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{historical}}}
	// KDBX 4 stores these bytes raw even though they happen to be valid base64.
	attachment := db.AddBinary([]byte("QUJDRA=="))
	attachment.MemoryProtection = 1
	entry.Binaries = []gokeepasslib.BinaryReference{attachment.CreateReference("blueprint.txt")}

	encoded := encodeBellagioDatabase(t, db)
	for cycle := 1; cycle <= 2; cycle++ {
		model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded), bellagioKey)
		if err != nil {
			t.Fatalf("cycle %d LoadKDBXWithConfig(Bellagio) error = %v", cycle, err)
		}
		// Exercise a form-style edit that supplies only model fields, not KDBX metadata.
		if cycle == 1 {
			current := model.Entries[0]
			model.UpsertEntry(Entry{ID: current.ID, Title: "Ocean's revised plan", Password: current.Password, Attachments: current.Attachments, Path: current.Path})
		}
		var saved bytes.Buffer
		if err := SaveKDBXWithConfigAndKey(&saved, model, bellagioKey, config); err != nil {
			t.Fatalf("cycle %d SaveKDBXWithConfigAndKey(Bellagio) error = %v", cycle, err)
		}
		encoded = saved.Bytes()
		reopened := decodeBellagioDatabase(t, encoded)
		gotHeader := reopened.Header.FileHeaders
		if !reopened.Header.IsKdbx41() || !bytes.Equal(gotHeader.CipherID, header.CipherID) {
			t.Errorf("cycle %d saved format/cipher changed", cycle)
		}
		gotKDF, wantKDF := *gotHeader.KdfParameters, *header.KdfParameters
		gotKDF.RawData, wantKDF.RawData = nil, nil
		if !reflect.DeepEqual(gotKDF, wantKDF) {
			t.Errorf("cycle %d saved KDF parameters differ from the opened Argon2id parameters", cycle)
		}
		meta := reopened.Content.Meta
		if len(meta.CustomIcons) != 1 || meta.CustomIcons[0].Name != icon.Name ||
			meta.CustomIcons[0].Data != icon.Data || !sameStamp(meta.CustomIcons[0].LastModificationTime, stamp) {
			t.Errorf("cycle %d saved custom icon or its metadata changed", cycle)
		}
		if meta.MasterKeyChangeForceOnce == nil || !meta.MasterKeyChangeForceOnce.Bool {
			t.Errorf("cycle %d saved one-time master key change flag was lost", cycle)
		}
		assertBellagioCustomData(t, meta.CustomData, "crew.database", stamp)
		group := reopened.Content.Root.Groups[0]
		if group.Tags != root.Tags || group.PreviousParentGroup == nil ||
			*group.PreviousParentGroup != previousGroup || group.CustomIconUUID != icon.UUID {
			t.Errorf("cycle %d saved group metadata changed", cycle)
		}
		assertBellagioCustomData(t, group.CustomData, "crew.group", stamp)
		got := group.Entries[0]
		if got.QualityCheck == nil || got.QualityCheck.Bool || got.PreviousParentGroup == nil ||
			*got.PreviousParentGroup != previousGroup || got.CustomIconUUID != icon.UUID {
			t.Errorf("cycle %d saved entry metadata changed", cycle)
		}
		assertBellagioCustomData(t, got.CustomData, "crew.entry", stamp)
		if len(got.Histories) != 1 || len(got.Histories[0].Entries) != 2 {
			t.Fatalf("cycle %d saved %d history containers, want one with two versions", cycle, len(got.Histories))
		}
		assertBellagioCustomData(t, got.Histories[0].Entries[1].CustomData, "crew.history", stamp)
		assertBellagioAttachment(t, reopened, got, "QUJDRA==")
		if binary := reopened.FindBinary(got.Binaries[0].Value.ID); binary.MemoryProtection != 1 {
			t.Errorf("cycle %d attachment memory protection = %d, want 1", cycle, binary.MemoryProtection)
		}
	}
}

func TestKDBXHistoryAndNonPasswordProtectionSurviveSave(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	entry := &db.Content.Root.Groups[0].Entries[0]
	const custom = "Crew signal"
	entry.Values = append(entry.Values, protectedValue("UserName", "Rusty"), protectedValue(custom, "Rehearsal"))
	plans := []string{"Bellagio lobby", "Bellagio loading dock"}
	var history gokeepasslib.History
	for _, plan := range plans {
		snapshot := gokeepasslib.NewEntry()
		snapshot.UUID = entry.UUID
		snapshot.Values = []gokeepasslib.ValueData{protectedValue("Notes", plan), value(custom, plan)}
		snapshot.Binaries = []gokeepasslib.BinaryReference{db.AddBinary([]byte(plan)).CreateReference("blueprint.txt")}
		history.Entries = append(history.Entries, snapshot)
	}
	entry.Histories = []gokeepasslib.History{history}
	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encodeBellagioDatabase(t, db)), bellagioKey)
	if err != nil {
		t.Fatalf("load Bellagio vault: %v", err)
	}
	original := model.Entries[0]
	// An editor can replace the public fields without supplying KDBX metadata.
	model.UpsertEntry(Entry{ID: original.ID, Title: original.Title, Password: original.Password, Username: "Linus",
		Fields: map[string]string{custom: "Final rehearsal"}, Path: original.Path})
	var saved bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&saved, model, bellagioKey, config); err != nil {
		t.Fatalf("save Bellagio vault: %v", err)
	}
	reopened := decodeBellagioDatabase(t, saved.Bytes())
	got := reopened.Content.Root.Groups[0].Entries[0]
	assertKDBXField(t, got, "UserName", "Linus", true)
	assertKDBXField(t, got, custom, "Final rehearsal", true)
	if len(got.Histories) != 1 || len(got.Histories[0].Entries) != 3 {
		t.Fatalf("saved %d history containers, want one with three ordered versions", len(got.Histories))
	}
	versions := got.Histories[0].Entries
	assertKDBXField(t, versions[0], "UserName", "Rusty", true)
	assertKDBXField(t, versions[0], custom, "Rehearsal", true)
	for i, plan := range plans {
		assertKDBXField(t, versions[i+1], "Notes", plan, true)
		assertKDBXField(t, versions[i+1], custom, plan, false)
		assertBellagioAttachment(t, reopened, versions[i+1], plan)
	}
}

func assertKDBXField(t *testing.T, entry gokeepasslib.Entry, key, content string, protected bool) {
	t.Helper()
	field := entry.Get(key)
	if field == nil || field.Value.Content != content || field.Value.Protected.Bool != protected {
		t.Errorf("saved field %q did not retain its expected value and Protected=%t", key, protected)
	}
}

func TestKDBX31ProtectedAttachmentSurvivesSave(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion3())
	db.Header.FileHeaders.TransformRounds += 137
	binary := db.AddBinary(nil)
	binary.Protected = new(w.NewBoolWrapper(true))
	binary.Compressed = w.NewBoolWrapper(false)
	if err := binary.SetContent([]byte("Rusty's blueprint")); err != nil {
		t.Fatal(err)
	}
	db.Content.Root.Groups[0].Entries[0].Binaries = []gokeepasslib.BinaryReference{binary.CreateReference("blueprint.txt")}
	encoded := encodeBellagioDatabase(t, db)
	model, config, err := LoadKDBXWithConfig(bytes.NewReader(encoded), bellagioKey)
	if err != nil {
		t.Fatalf("LoadKDBXWithConfig(Bellagio KDBX 3.1) error = %v", err)
	}
	var saved bytes.Buffer
	if err := SaveKDBXWithConfigAndKey(&saved, model, bellagioKey, config); err != nil {
		t.Fatalf("SaveKDBXWithConfigAndKey(Bellagio KDBX 3.1) error = %v", err)
	}
	reopened := decodeBellagioDatabase(t, saved.Bytes())
	if reopened.Header.IsKdbx4() || reopened.Header.FileHeaders.TransformRounds != db.Header.FileHeaders.TransformRounds ||
		!bytes.Equal(reopened.Header.FileHeaders.CipherID, db.Header.FileHeaders.CipherID) {
		t.Error("saved KDBX 3.1 format, cipher or AES-KDF rounds changed")
	}
	entry := reopened.Content.Root.Groups[0].Entries[0]
	assertBellagioAttachment(t, reopened, entry, "Rusty's blueprint")
	got := reopened.FindBinary(entry.Binaries[0].Value.ID)
	if got.Protected == nil || !got.Protected.Bool {
		t.Error("saved KDBX 3.1 attachment lost stream protection")
	}
	if got := entry.GetPassword(); got != "Rusty's vault route" {
		t.Errorf("KDBX 3.1 protected password = %q, want Rusty's vault route", got)
	}
}

func TestKDBX31PlainAttachmentAcceptsXMLWhitespace(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion3())
	binary := db.AddBinary(nil)
	binary.Compressed = w.NewBoolWrapper(false)
	binary.Content = []byte(" \tQUJD\r\nRA== ")
	db.Content.Root.Groups[0].Entries[0].Binaries = []gokeepasslib.BinaryReference{binary.CreateReference("blueprint.txt")}
	model, err := LoadKDBXWithKey(bytes.NewReader(encodeBellagioDatabase(t, db)), bellagioKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(model.Entries[0].Attachments["blueprint.txt"]); got != "ABCD" {
		t.Errorf("KDBX 3.1 attachment = %q, want decoded ABCD", got)
	}
}

func TestKDBXRejectsIncompleteAttachmentImports(t *testing.T) {
	t.Run("missing current attachment", func(t *testing.T) {
		db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion3())
		db.Content.Root.Groups[0].Entries[0].Binaries = []gokeepasslib.BinaryReference{
			gokeepasslib.NewBinaryReference("blueprint.txt", 13),
		}
		model, config, err := LoadKDBXWithConfig(bytes.NewReader(encodeBellagioDatabase(t, db)), bellagioKey)
		if err == nil || config != nil || len(model.Entries) != 0 {
			t.Fatalf("LoadKDBXWithConfig(missing attachment) = %d entries, config present %t, error %v; want no import and an error", len(model.Entries), config != nil, err)
		}
	})

	t.Run("unreadable historical attachment", func(t *testing.T) {
		db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion3())
		binary := db.AddBinary(nil)
		binary.Content = []byte(base64.StdEncoding.EncodeToString([]byte("Uncompressed blueprint data")))
		entry := &db.Content.Root.Groups[0].Entries[0]
		snapshot := gokeepasslib.NewEntry()
		snapshot.UUID = entry.UUID
		snapshot.Binaries = []gokeepasslib.BinaryReference{binary.CreateReference("blueprint.txt")}
		entry.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{snapshot}}}
		model, config, err := LoadKDBXWithConfig(bytes.NewReader(encodeBellagioDatabase(t, db)), bellagioKey)
		if !errors.Is(err, gzip.ErrHeader) || config != nil || len(model.Entries) != 0 {
			t.Fatalf("LoadKDBXWithConfig(unreadable history attachment) = %d entries, config present %t, error %v; want no import and a gzip header error", len(model.Entries), config != nil, err)
		}
	})
}

func newBellagioDatabase(version gokeepasslib.DatabaseOption) *gokeepasslib.Database {
	db := gokeepasslib.NewDatabase(version)
	db.Credentials = gokeepasslib.NewPasswordCredentials(bellagioKey.Password)
	group := gokeepasslib.NewGroup()
	group.Name = "Bellagio"
	entry := gokeepasslib.NewEntry()
	entry.Values = []gokeepasslib.ValueData{value("Title", "Ocean's plan"), protectedValue("Password", "Rusty's vault route")}
	group.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{group}
	return db
}

func encodeBellagioDatabase(t *testing.T, db *gokeepasslib.Database) []byte {
	t.Helper()
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatalf("LockProtectedEntries(Bellagio) error = %v", err)
	}
	var encoded bytes.Buffer
	if err := gokeepasslib.NewEncoder(&encoded).Encode(db); err != nil {
		t.Fatalf("Encode(Bellagio) error = %v", err)
	}
	return encoded.Bytes()
}

func decodeBellagioDatabase(t *testing.T, encoded []byte) *gokeepasslib.Database {
	t.Helper()
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(bellagioKey.Password)
	if err := gokeepasslib.NewDecoder(bytes.NewReader(encoded)).Decode(db); err != nil {
		t.Fatalf("Decode(Bellagio) error = %v", err)
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		t.Fatalf("UnlockProtectedEntries(Bellagio) error = %v", err)
	}
	return db
}

func sameStamp(got, want *w.TimeWrapper) bool {
	return got != nil && got.Time.Equal(want.Time)
}

func assertBellagioCustomData(t *testing.T, data []gokeepasslib.CustomData, key string, stamp *w.TimeWrapper) {
	t.Helper()
	if len(data) != 1 || data[0].Key != key || data[0].Value != "Bellagio blueprint" ||
		!sameStamp(data[0].LastModificationTime, stamp) {
		t.Errorf("saved custom data for %q changed", key)
	}
}

func assertBellagioAttachment(t *testing.T, db *gokeepasslib.Database, entry gokeepasslib.Entry, want string) {
	t.Helper()
	if len(entry.Binaries) != 1 || entry.Binaries[0].Name != "blueprint.txt" {
		t.Fatalf("saved blueprint.txt reference missing: %v", entry.Binaries)
	}
	binary := db.FindBinary(entry.Binaries[0].Value.ID)
	if binary == nil {
		t.Fatal("saved blueprint.txt binary missing")
	}
	if got, err := binary.GetContentBytes(); err != nil || string(got) != want {
		t.Errorf("GetContentBytes(blueprint.txt) = %q, %v; want %q, nil", got, err, want)
	}
}
