package appui

import (
	"image"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func (u *ui) attachmentActions(gtx layout.Context) layout.Dimensions {
	buttons := [...]layout.Widget{
		func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &u.addAttachment, "Add Attachment")
		},
		func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &u.replaceAttachment, "Replace Selected")
		},
		func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &u.exportAttachment, "Export Selected")
		},
		func(gtx layout.Context) layout.Dimensions {
			return tonedButton(gtx, u.theme, &u.removeAttachment, "Remove Selected")
		},
	}
	return wrapAttachmentActions(gtx, u.usesCompactViewport(), buttons[:])
}

// Lay out each button against the full pane width once. Move the whole button
// to the next row when it won't fit instead of narrowing its text and tap area.
func wrapAttachmentActions(gtx layout.Context, stack bool, buttons []layout.Widget) layout.Dimensions {
	gap := gtx.Dp(unit.Dp(6))
	child := gtx
	child.Constraints.Min = image.Point{}
	var x, y, width, rowHeight int
	for _, button := range buttons {
		m := op.Record(gtx.Ops)
		size := button(child).Size
		call := m.Stop()
		if x > 0 && (stack || x+gap+size.X > gtx.Constraints.Max.X) {
			y += rowHeight + gap
			x, rowHeight = 0, 0
		}
		if x > 0 {
			x += gap
		}
		offset := op.Offset(image.Pt(x, y)).Push(gtx.Ops)
		call.Add(gtx.Ops)
		offset.Pop()
		x += size.X
		width = max(width, x)
		rowHeight = max(rowHeight, size.Y)
	}
	return layout.Dimensions{Size: gtx.Constraints.Constrain(image.Pt(width, y+rowHeight))}
}
