//go:build linux

package appui

import (
	"image"
	"testing"

	"gioui.org/gpu/headless"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestMultilineFieldOutlineFollowsMeasuredHeight(t *testing.T) {
	window, err := headless.NewWindow(180, 144)
	if err != nil {
		t.Skipf("headless renderer unavailable: %v", err)
	}
	t.Cleanup(window.Release)
	const width, height = 180, 108
	ops := new(op.Ops)
	gtx := layout.Context{
		Ops:         ops,
		Constraints: layout.Constraints{Max: window.Size()},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	prefs := defaultAccessibilityPreferences()
	dims := outlinedFieldStateWithPrefs(gtx, prefs, false, func(layout.Context) layout.Dimensions {
		return layout.Dimensions{Size: image.Pt(width, height)}
	})
	if dims.Size != image.Pt(width, height) {
		t.Fatalf("outlinedFieldStateWithPrefs(multiline) size = %v, want %dx%d", dims.Size, width, height)
	}
	if err := window.Frame(ops); err != nil {
		t.Fatalf("Frame(multiline field) error = %v, want success", err)
	}
	rendered := image.NewRGBA(image.Rectangle{Max: window.Size()})
	if err := window.Screenshot(rendered); err != nil {
		t.Fatalf("Screenshot(multiline field) error = %v, want success", err)
	}
	top := rendered.RGBAAt(width/2, 0)
	bottom := rendered.RGBAAt(width/2, height-1)
	inside := rendered.RGBAAt(width/2, height-2)
	if top != bottom || bottom == inside {
		t.Errorf("multiline field border samples: top=%v bottom=%v inside=%v, want matching top and bottom borders distinct from background", top, bottom, inside)
	}
}
