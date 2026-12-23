package session

import (
	"bytes"
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
	"github.com/tobischo/gokeepasslib/v3"
	w "github.com/tobischo/gokeepasslib/v3/wrappers"
)

func TestWebDAVMergeRecognizesPeerEditAfterProtectedValueRemoval(t *testing.T) {
	const field = "Crew signal"
	const attachment = "blueprint.txt"
	const peerNotes = "Meet Rusty at the loading dock"
	key := vault.MasterKey{Password: "bellagio-rehearsal"}
	db := gokeepasslib.NewDatabase(gokeepasslib.WithDatabaseKDBXVersion40())
	root, entry := rehearsalRoot(db, key)
	entry.Values = []gokeepasslib.ValueData{{
		Key: field, Value: gokeepasslib.V{Content: "Rehearsal only", Protected: w.NewBoolWrapper(true)},
	}}
	binary := db.AddBinary([]byte("Bellagio loading dock blueprint"))
	binary.MemoryProtection = 1
	entry.Binaries = []gokeepasslib.BinaryReference{binary.CreateReference(attachment)}
	root.Entries = []gokeepasslib.Entry{entry}
	db.Content.Root.Groups = []gokeepasslib.Group{root}
	if err := db.LockProtectedEntries(); err != nil {
		t.Fatal(err)
	}
	base, config, err := vault.LoadKDBXWithConfig(bytes.NewReader(encodeRehearsal(t, db)), key)
	if err != nil {
		t.Fatal(err)
	}
	reopen := func(t *testing.T, model vault.Model) vault.Model {
		t.Helper()
		var image bytes.Buffer
		if err := vault.SaveKDBXWithConfigAndKey(&image, model, key, config); err != nil {
			t.Fatal(err)
		}
		reopened, err := vault.LoadKDBXWithKey(&image, key)
		if err != nil {
			t.Fatal(err)
		}
		return reopened
	}
	for _, tc := range []struct {
		name    string
		remove  func(*vault.Entry)
		present func(vault.Entry) bool
	}{
		{
			name:    "protected custom field",
			remove:  func(e *vault.Entry) { delete(e.Fields, field) },
			present: func(e vault.Entry) bool { _, ok := e.Fields[field]; return ok },
		},
		{
			name:    "protected attachment",
			remove:  func(e *vault.Entry) { delete(e.Attachments, attachment) },
			present: func(e vault.Entry) bool { _, ok := e.Attachments[attachment]; return ok },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := base.Clone()
			local.UpsertEntry(local.Entries[0])
			// The staged head still has its immutable imported protection
			// metadata. Encoding a peer image correctly drops absent values.
			tc.remove(&local.Entries[0])
			peer := reopen(t, local)
			updated := peer.Entries[0]
			updated.Notes = peerNotes
			peer.UpsertEntry(updated)
			peer = reopen(t, peer)

			for round := 1; round <= 3; round++ {
				// Exercise the production WebDAV merge without an HTTP server.
				merged, err := mergeWebDAVPushTestModels(local, peer)
				if err != nil {
					t.Fatalf("merge round %d: %v", round, err)
				}
				head := merged.Entries[0]
				if head.Notes != peerNotes || len(head.History) != 2 {
					t.Fatalf("merge round %d head/history = %q/%d, want peer edit %q and two snapshots", round, head.Notes, len(head.History), peerNotes)
				}
				if tc.present(head) || tc.present(head.History[0]) || !tc.present(head.History[1]) {
					t.Errorf("merge round %d did not retain the removal and the original protected snapshot", round)
				}
				local, peer = merged, reopen(t, merged)
			}
		})
	}
}
