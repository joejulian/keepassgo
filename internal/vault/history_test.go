package vault

import (
	"testing"
	"time"
)

func TestUpsertEntryPreservesPreviousVersionInHistory(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "vault-console",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "old-token",
				URL:      "https://vault.crew.example.invalid",
				Notes:    "Original note",
				Path:     []string{"Root", "Internet"},
			},
		},
	}

	model.UpsertEntry(Entry{
		ID:       "vault-console",
		Title:    "Vault Console",
		Username: "dannyocean",
		Password: "new-token",
		URL:      "https://vault.crew.example.invalid",
		Notes:    "Updated note",
		Path:     []string{"Root", "Internet"},
	})

	got := model.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}

	if got[0].Password != "new-token" {
		t.Fatalf("Entry.Password = %q, want %q", got[0].Password, "new-token")
	}

	if len(got[0].History) != 1 {
		t.Fatalf("len(Entry.History) = %d, want 1", len(got[0].History))
	}

	if got[0].History[0].Password != "old-token" || got[0].History[0].Notes != "Original note" {
		t.Fatalf("Entry.History[0] = %#v, want prior entry version", got[0].History[0])
	}
}

func TestDeleteEntryMovesItToRecycleBin(t *testing.T) {
	t.Parallel()

	previousLocation := time.Date(2026, time.August, 22, 19, 11, 12, 0, time.UTC)
	model := Model{
		Entries: []Entry{
			{
				ID:                "surveillance-console",
				Title:             "Surveillance Console",
				Username:          "codex",
				Password:          "token-2",
				URL:               "https://surveillance.crew.example.invalid",
				Path:              []string{"Root", "Home Assistant"},
				LocationChangedAt: previousLocation,
			},
		},
	}

	if err := model.DeleteEntry("surveillance-console"); err != nil {
		t.Fatalf("DeleteEntry() error = %v", err)
	}

	if got := model.EntriesInPath([]string{"Root", "Home Assistant"}); len(got) != 0 {
		t.Fatalf("EntriesInPath() = %#v, want empty after delete", got)
	}

	if len(model.RecycleBin) != 1 {
		t.Fatalf("len(RecycleBin) = %d, want 1", len(model.RecycleBin))
	}

	if model.RecycleBin[0].Title != "Surveillance Console" {
		t.Fatalf("RecycleBin[0].Title = %q, want %q", model.RecycleBin[0].Title, "Surveillance Console")
	}
	if got := model.RecycleBin[0].LocationChangedAt; !got.After(previousLocation) {
		t.Errorf("RecycleBin[0].LocationChangedAt = %v, want after %v", got, previousLocation)
	}
}

func TestRestoreEntryMovesItBackFromRecycleBin(t *testing.T) {
	t.Parallel()

	previousLocation := time.Date(2026, time.August, 22, 19, 11, 12, 0, time.UTC)
	model := Model{
		RecycleBin: []Entry{
			{
				ID:                "bellagio",
				Title:             "Bellagio",
				Username:          "rustyryan",
				Password:          "token-3",
				URL:               "https://bellagio.example.invalid",
				Path:              []string{"Root", "Internet"},
				LocationChangedAt: previousLocation,
			},
		},
	}

	if err := model.RestoreEntry("bellagio"); err != nil {
		t.Fatalf("RestoreEntry() error = %v", err)
	}

	got := model.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}

	if got[0].Title != "Bellagio" {
		t.Fatalf("EntriesInPath()[0].Title = %q, want %q", got[0].Title, "Bellagio")
	}
	if !got[0].LocationChangedAt.After(previousLocation) {
		t.Errorf("EntriesInPath()[0].LocationChangedAt = %v, want after %v", got[0].LocationChangedAt, previousLocation)
	}

	if len(model.RecycleBin) != 0 {
		t.Fatalf("len(RecycleBin) = %d, want 0", len(model.RecycleBin))
	}
}

func TestMoveEntryAdvancesLocationChangedTime(t *testing.T) {
	t.Parallel()

	previousLocation := time.Date(2026, time.August, 22, 19, 11, 12, 0, time.UTC)
	model := Model{Entries: []Entry{{
		ID:                "bellagio-route",
		Title:             "Bellagio Route",
		Path:              []string{"Root", "Plans"},
		LocationChangedAt: previousLocation,
	}}}

	if err := model.MoveEntry("bellagio-route", []string{"Root", "Escape Routes"}); err != nil {
		t.Fatalf("MoveEntry(bellagio-route) error = %v", err)
	}
	entry, err := model.EntryByID("bellagio-route")
	if err != nil {
		t.Fatalf("EntryByID(bellagio-route) error = %v", err)
	}
	if got := entry.LocationChangedAt; !got.After(previousLocation) {
		t.Errorf("EntryByID(bellagio-route).LocationChangedAt = %v, want after %v", got, previousLocation)
	}
}

func TestRestoreEntryVersionPromotesHistoricalVersionAndRetainsCurrentInHistory(t *testing.T) {
	t.Parallel()

	model := Model{
		Entries: []Entry{
			{
				ID:       "vault-console",
				Title:    "Vault Console",
				Username: "dannyocean",
				Password: "new-token",
				Notes:    "Current note",
				Path:     []string{"Root", "Internet"},
				History: []Entry{
					{
						ID:       "vault-console-history-1",
						Title:    "Vault Console",
						Username: "dannyocean",
						Password: "old-token",
						Notes:    "Previous note",
						Path:     []string{"Root", "Internet"},
					},
				},
			},
		},
	}

	if err := model.RestoreEntryVersion("vault-console", 0); err != nil {
		t.Fatalf("RestoreEntryVersion() error = %v", err)
	}

	got := model.EntriesInPath([]string{"Root", "Internet"})
	if len(got) != 1 {
		t.Fatalf("len(EntriesInPath()) = %d, want 1", len(got))
	}
	if got[0].Password != "old-token" || got[0].Notes != "Previous note" {
		t.Fatalf("restored entry = %#v, want old-token/Previous note current version", got[0])
	}
	if len(got[0].History) != 2 {
		t.Fatalf("len(History) = %d, want 2 including the original history snapshot", len(got[0].History))
	}
	if got[0].History[0].Password != "new-token" || got[0].History[0].Notes != "Current note" {
		t.Fatalf("History[0] = %#v, want prior current version retained", got[0].History[0])
	}
}
