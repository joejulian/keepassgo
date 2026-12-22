package session

import (
	"testing"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestWebDAVPushResolvesEntryHistory(t *testing.T) {
	t.Parallel()

	const id = "bellagio-route"
	casino := vault.Entry{ID: "casino-floor-history", Notes: "Casino floor"}
	elevator := vault.Entry{ID: "service-elevator-history", Notes: "Service elevator"}
	loadingDock := vault.Entry{ID: "loading-dock-history", Notes: "Loading dock"}
	local := vault.Model{Entries: []vault.Entry{{ID: id, Notes: elevator.Notes, History: []vault.Entry{casino}}}}
	tests := []struct {
		name    string
		remote  vault.Entry
		want    string
		history int
	}{
		{
			name:   "successor",
			remote: vault.Entry{ID: id, Notes: loadingDock.Notes, History: []vault.Entry{elevator, casino}},
			want:   loadingDock.Notes, history: 2,
		},
		{
			name:   "reverts to earlier notes",
			remote: vault.Entry{ID: id, Notes: casino.Notes, History: []vault.Entry{elevator, casino}},
			want:   casino.Notes, history: 2,
		},
		{
			name:   "divergent history with matching notes",
			remote: vault.Entry{ID: id, Notes: casino.Notes, History: []vault.Entry{elevator, loadingDock}},
			want:   elevator.Notes, history: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged := mergeWebDAVPush(local, vault.Model{Entries: []vault.Entry{tt.remote}})
			entry, err := merged.EntryByID(id)
			if err != nil {
				t.Fatalf("mergeWebDAVPush(%s).EntryByID(%q) = %v, want existing entry", tt.name, id, err)
			}
			if entry.Notes != tt.want || len(entry.History) != tt.history {
				t.Errorf("mergeWebDAVPush(%s) notes, history count = %q, %d, want %q, %d", tt.name, entry.Notes, len(entry.History), tt.want, tt.history)
			}
		})
	}
}
