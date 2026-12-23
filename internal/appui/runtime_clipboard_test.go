package appui

import (
	"image"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"

	"git.julianfamily.org/keepassgo/internal/appui/platform"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestGioCopyFeedbackOnlyReportsSubmission(t *testing.T) {
	for _, tt := range []struct {
		name string
		copy func(*ui, layout.Context)
		want string
	}{
		{
			name: "password shortcut",
			copy: func(u *ui, _ layout.Context) { u.handleShortcutKey("P", key.ModShortcut) },
			want: "Bellagio rehearsal",
		},
		{
			name: "notes selection",
			copy: func(u *ui, gtx layout.Context) {
				u.detailNotes.SetText("Mirage route\nBellagio vault")
				u.detailNotes.SetCaret(0, len("Mirage route"))
				u.copyNotesSelection.Click()
				u.handleAttachmentAndCopyClicks(gtx)
			},
			want: "Mirage route",
		},
		{
			name: "extra string",
			copy: func(u *ui, gtx layout.Context) {
				u.ensureExtraStringClickables(1)
				u.copyCustomFields[0].Click()
				u.detailExtraStringsCard(gtx)
			},
			want: "Bellagio loading dock",
		},
		{
			name: "API token secret",
			copy: func(u *ui, gtx layout.Context) {
				u.apiTokenSecret = "Danny Ocean rehearsal token"
				u.copyAPITokenSecret.Click()
				u.handleAPITokenClicks(gtx)
			},
			want: "Danny Ocean rehearsal token",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUIWithState("desktop", &uiSession{model: vault.Model{Entries: []vault.Entry{{
				ID: "danny", Title: "Danny Ocean", Password: "Bellagio rehearsal",
				Fields: map[string]string{"Route": "Bellagio loading dock"},
			}}}}, statePaths{})
			u.state.SelectedEntryID = "danny"
			u.filter()
			u.clipboardWriter = platform.NewClipboardWriter("android", nil)
			var router input.Router
			gtx := entrySwitchContext(u, image.Pt(1200, 800))
			gtx.Source = router.Source()

			tt.copy(u, gtx)

			if got := u.state.StatusMessage; got != "Clipboard copy request submitted" {
				t.Errorf("Copy(%s) status = %q, want Clipboard copy request submitted", tt.name, got)
			}
			if got := u.state.ErrorMessage; got != "" {
				t.Errorf("Copy(%s) error = %q, want empty", tt.name, got)
			}
			if _, _, ok := router.WriteClipboard(); ok {
				t.Errorf("WriteClipboard(%s) before draining Android queue reports data, want no write", tt.name)
			}
			platform.ProcessClipboardWrites(gtx, u.clipboardWriter)
			router.Frame(gtx.Ops)
			if _, data, ok := router.WriteClipboard(); !ok || string(data) != tt.want || !router.ClipboardSensitive() {
				t.Errorf("WriteClipboard(%s) after drain = %q, wrote %t, sensitive %t; want %q, true, true",
					tt.name, data, ok, router.ClipboardSensitive(), tt.want)
			}
		})
	}
}
