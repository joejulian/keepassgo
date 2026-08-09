package appui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"git.julianfamily.org/keepassgo/internal/vault"
)

// securityDialogButtonRow used to return layout.Dimensions{} outright on a
// narrow viewport, leaving the Settings dialog with no Close/Save button and
// -- since Escape doesn't close dialogs on desktop -- no way to dismiss it at
// all. It must always lay out real, clickable buttons, just stacked
// differently on a narrow width.
func TestSecurityDialogButtonRowNeverDisappearsOnNarrowViewport(t *testing.T) {
	t.Parallel()

	u := newUIWithModel("phone", vault.Model{})

	gtx := layout.Context{Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(320, 400)}}
	dims := u.securityDialogButtonRow(gtx)

	if dims.Size.Y == 0 {
		t.Fatal("securityDialogButtonRow() Size.Y = 0 on a narrow viewport, want real buttons laid out")
	}
	if dims.Size.X == 0 {
		t.Fatal("securityDialogButtonRow() Size.X = 0 on a narrow viewport, want real buttons laid out")
	}
}

func TestSecurityDialogButtonRowStacksOnlyWhenViewportIsCompact(t *testing.T) {
	t.Parallel()

	// Same gtx for both cases -- only usesCompactViewport()'s own cached
	// measurement changes, so tonedButton's separate width-based text-size
	// threshold can't confound the comparison.
	gtx := layout.Context{Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(900, 400)}}

	wideUI := newUIWithModel("desktop", vault.Model{})
	wideUI.viewportMeasured = true
	wideUI.compactViewport = false
	wideDims := wideUI.securityDialogButtonRow(gtx)

	compactUI := newUIWithModel("desktop", vault.Model{})
	compactUI.viewportMeasured = true
	compactUI.compactViewport = true
	compactDims := compactUI.securityDialogButtonRow(gtx)

	if wideDims.Size.Y == 0 || compactDims.Size.Y == 0 {
		t.Fatalf("securityDialogButtonRow() returned an empty layout: wide=%v compact=%v", wideDims, compactDims)
	}
	// Side by side (wide, one row) must be shorter than stacked (compact, two
	// rows plus a spacer) -- otherwise the two branches aren't actually
	// laying out differently.
	if wideDims.Size.Y >= compactDims.Size.Y {
		t.Fatalf("wide Size.Y = %d, want shorter than compact (stacked) Size.Y = %d", wideDims.Size.Y, compactDims.Size.Y)
	}
}
