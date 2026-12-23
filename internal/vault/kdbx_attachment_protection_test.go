package vault

import (
	"bytes"
	"testing"

	"github.com/tobischo/gokeepasslib/v3"
)

func TestHistoricalSnapshotComparesProtectionOfPresentValues(t *testing.T) {
	const field, attachment = "Crew signal", "blueprint.txt"
	a := Entry{
		Fields:      map[string]string{field: ""},
		Attachments: map[string][]byte{attachment: nil},
		kdbxMetadata: &entryKDBXMetadata{
			protectedFields: map[string]struct{}{field: {}},
			attachments:     map[string]attachmentProtection{attachment: {memory: attachmentProtectedFlag}},
		},
	}
	b := cloneEntry(a)
	b.kdbxMetadata = nil
	if a.SameHistoricalSnapshot(b) {
		t.Error("snapshot ignored protection for a present empty field or attachment")
	}
	delete(a.Attachments, attachment)
	delete(b.Attachments, attachment)
	if a.SameHistoricalSnapshot(b) {
		t.Error("snapshot ignored protection for a present empty field")
	}
	delete(a.Fields, field)
	delete(b.Fields, field)
	if !a.SameHistoricalSnapshot(b) {
		t.Error("snapshot compared protection for an absent field or attachment")
	}
	a.Attachments[attachment], b.Attachments[attachment] = nil, nil
	if a.SameHistoricalSnapshot(b) {
		t.Error("snapshot ignored protection for a present empty attachment")
	}
}

func TestKDBXAttachmentProtectionSurvivesMixedFormatRoundTrip(t *testing.T) {
	db := newBellagioDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	live := &db.Content.Root.Groups[0].Entries[0]
	snapshot := gokeepasslib.NewEntry()
	snapshot.UUID = live.UUID
	live.Binaries = rehearsalAttachmentReferences(db, "Current blueprint")
	snapshot.Binaries = rehearsalAttachmentReferences(db, "Earlier blueprint")
	live.Histories = []gokeepasslib.History{{Entries: []gokeepasslib.Entry{snapshot}}}

	encoded := encodeBellagioDatabase(t, db)
	for _, header := range []*gokeepasslib.DBHeader{
		gokeepasslib.NewKDBX3Header(),
		gokeepasslib.NewKDBX40Header(),
	} {
		model, _, err := LoadKDBXWithConfig(bytes.NewReader(encoded), bellagioKey)
		if err != nil {
			t.Fatal(err)
		}
		var saved bytes.Buffer
		if err := SaveKDBXWithConfigAndKey(&saved, model, bellagioKey, &KDBXConfig{Header: header}); err != nil {
			t.Fatal(err)
		}
		encoded = saved.Bytes()
		reopened := decodeBellagioDatabase(t, encoded)
		if reopened.Header.IsKdbx4() != header.IsKdbx4() {
			t.Fatal("save did not write the requested KDBX format")
		}
		entry := reopened.Content.Root.Groups[0].Entries[0]
		assertRehearsalAttachmentProtection(t, reopened, entry, "Current blueprint")
		if len(entry.Histories) != 1 || len(entry.Histories[0].Entries) != 1 {
			t.Fatal("save did not preserve the historical entry")
		}
		assertRehearsalAttachmentProtection(t, reopened, entry.Histories[0].Entries[0], "Earlier blueprint")
	}
}

func rehearsalAttachmentReferences(db *gokeepasslib.Database, plan string) []gokeepasslib.BinaryReference {
	protected := db.AddBinary([]byte(plan))
	protected.MemoryProtection = 1
	ref := protected.CreateReference("blueprint.txt")
	plain := db.AddBinary([]byte("QUJDRA=="))
	return []gokeepasslib.BinaryReference{ref, plain.CreateReference("crew-list.txt")}
}

func assertRehearsalAttachmentProtection(t *testing.T, db *gokeepasslib.Database, entry gokeepasslib.Entry, plan string) {
	t.Helper()
	if len(entry.Binaries) != 2 {
		t.Fatalf("%s has %d attachments, want 2", plan, len(entry.Binaries))
	}
	for _, ref := range entry.Binaries {
		binary := db.FindBinary(ref.Value.ID)
		if binary == nil {
			t.Fatalf("%s attachment %q did not resolve", plan, ref.Name)
		}
		want, protected := "QUJDRA==", false
		if ref.Name == "blueprint.txt" {
			want, protected = plan, true
		} else if ref.Name != "crew-list.txt" {
			t.Errorf("unexpected attachment name %q", ref.Name)
		}
		data, err := binary.GetContentBytes()
		if err != nil || string(data) != want {
			t.Errorf("attachment %q content = %q, error = %v; want %q", ref.Name, data, err, want)
		}
		if db.Header.IsKdbx4() {
			if got := binary.MemoryProtection&1 != 0; got != protected {
				t.Errorf("KDBX 4 attachment %q protection = %t, want %t", ref.Name, got, protected)
			}
		} else {
			if got := binary.Protected != nil && binary.Protected.Bool; got != protected {
				t.Errorf("KDBX 3.1 attachment %q protection = %t, want %t", ref.Name, got, protected)
			}
			if protected && binary.Compressed.Bool {
				t.Errorf("KDBX 3.1 protected attachment %q was compressed", ref.Name)
			}
		}
	}
}
