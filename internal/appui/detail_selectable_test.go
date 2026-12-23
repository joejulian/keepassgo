package appui

import (
	"image"
	"strings"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestLongDetailMetadataWrapsWithoutChangingSelectionText(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	gtx := layout.Context{
		Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(210, 640)},
		Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	short := entry{Username: "Rusty", URL: "https://bellagio.example.invalid", Tags: []string{"crew"}}
	long := entry{
		Username: "Rusty " + strings.Repeat("rehearsal ", 12),
		URL:      short.URL + "/" + strings.Repeat("synthetictarget", 12),
		Tags:     []string{"crew", strings.Repeat("stage ", 15)},
	}
	shortHeight := u.detailMetadataCard(short, u.detailViewMetrics())(gtx).Size.Y
	longHeight := u.detailMetadataCard(long, u.detailViewMetrics())(gtx).Size.Y
	if longHeight <= shortHeight {
		t.Errorf("long metadata height = %d, want greater than the short layout %d", longHeight, shortHeight)
	}
	if u.detailURL.SingleLine || u.detailUsername.SingleLine || u.detailTags.SingleLine {
		t.Error("metadata editor still clips to a single line")
	}
	u.detailURL.SetCaret(0, len([]rune(long.URL)))
	if got := u.detailURL.SelectedText(); got != long.URL {
		t.Errorf("wrapped URL selection = %q, want exact original %q", got, long.URL)
	}
}

func TestDetailMetadataUsesReadOnlySelectableEditors(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	item := entry{
		Path:     []string{"Joe"},
		Username: "joe@example.invalid",
		URL:      "gm.com",
		Tags:     []string{"mail"},
	}
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(360, 640)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}

	u.detailMetadataCard(item, u.detailViewMetrics())(gtx)

	for _, test := range []struct {
		name     string
		editor   interface{ Text() string }
		readOnly bool
		want     string
	}{
		{name: "path", editor: &u.detailPath, readOnly: u.detailPath.ReadOnly, want: "Joe"},
		{name: "username", editor: &u.detailUsername, readOnly: u.detailUsername.ReadOnly, want: "joe@example.invalid"},
		{name: "url", editor: &u.detailURL, readOnly: u.detailURL.ReadOnly, want: "gm.com"},
		{name: "tags", editor: &u.detailTags, readOnly: u.detailTags.ReadOnly, want: "mail"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !test.readOnly {
				t.Fatal("detail editor is writable; long-press selection must be read-only")
			}
			if got := test.editor.Text(); got != test.want {
				t.Fatalf("editor text = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSyncDetailEditorPreservesSelectionWhenValueIsUnchanged(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	u.syncDetailEditor(&u.detailURL, "gm.com", true)
	u.detailURL.SetCaret(0, len("gm.com"))

	u.syncDetailEditor(&u.detailURL, "gm.com", true)
	start, end := u.detailURL.Selection()
	if start != 0 || end != len("gm.com") {
		t.Fatalf("selection = (%d, %d), want full unchanged selection", start, end)
	}
	if !u.detailURL.ReadOnly {
		t.Fatal("detail URL editor is writable")
	}
}

func TestCopyDetailNotesSelectionWritesOnlySelectedText(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	writer := &memoryClipboardWriter{}
	u.clipboardWriter = writer
	u.detailNotes.SetText("Only copy this middle phrase from the complete Bellagio planning note.")
	start := len([]rune("Only copy this "))
	end := start + len([]rune("middle phrase"))
	u.detailNotes.SetCaret(start, end)

	if err := u.copyDetailNotesSelectionAction(); err != nil {
		t.Fatalf("copyDetailNotesSelectionAction() error = %v", err)
	}
	if got := writer.content; got != "middle phrase" {
		t.Errorf(
			"copyDetailNotesSelectionAction() clipboard content = %q, want %q",
			got,
			"middle phrase",
		)
	}
}
