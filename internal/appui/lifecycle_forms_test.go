package appui

import (
	"image"
	"strings"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/session"
)

func TestLabeledMultilineEditorUsesBoundedViewport(t *testing.T) {
	u := newUIWithSession("phone", &session.Manager{})
	editor := widget.Editor{SingleLine: false}
	editor.SetText(strings.Repeat("A long note line that should remain reachable.\n", 40))

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(360, 1_000_000)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	dims := labeledMultilineEditorWithRealFocus(
		u,
		u.theme,
		u.accessibilityPrefs,
		"Notes",
		&editor,
		false,
		false,
		unit.Dp(108),
	)(gtx)

	if dims.Size.Y > 180 {
		t.Fatalf("multiline editor height = %d, want bounded notes viewport", dims.Size.Y)
	}
}
