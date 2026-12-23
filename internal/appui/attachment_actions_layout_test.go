package appui

import (
	"image"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestAttachmentActionsWrapWholeButtons(t *testing.T) {
	for _, tc := range []struct {
		name, mode  string
		width, rows int
	}{
		{name: "wide desktop", mode: "desktop", width: 760, rows: 1},
		{name: "constrained detail pane", mode: "desktop", width: 350, rows: 2},
		{name: "compact phone", mode: "phone", width: 350, rows: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUIWithModel(tc.mode, vault.Model{})
			var router input.Router
			var ops op.Ops
			gtx := layout.Context{Ops: &ops, Source: router.Source(), Constraints: layout.Constraints{Max: image.Pt(tc.width, 400)}, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
			viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(&ops)
			semantic.DescriptionOp("Bellagio attachments").Add(&ops)
			u.attachmentActions(gtx)
			viewport.Pop()
			router.Frame(&ops)
			rows := make(map[int]bool)
			labels := make(map[string]bool)
			for _, n := range router.AppendSemantics(nil) {
				if n.Desc.Class != semantic.Button {
					continue
				}
				if n.Desc.Bounds.Max.X > tc.width || n.Desc.Bounds.Dy() > 46 {
					t.Errorf("attachment button wrapped or clipped within its hitbox: %v (pane width %d)", n.Desc.Bounds, tc.width)
				}
				rows[n.Desc.Bounds.Min.Y] = true
				for _, child := range n.Children {
					labels[child.Desc.Label] = true
				}
			}
			for _, label := range []string{"Add Attachment", "Replace Selected", "Export Selected", "Remove Selected"} {
				if !labels[label] {
					t.Errorf("missing attachment action %q", label)
				}
			}
			if len(rows) != tc.rows {
				t.Errorf("attachment action rows = %d, want %d", len(rows), tc.rows)
			}
		})
	}
}
