package appui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
)

// outlinedFieldStateWithPrefs paints a field box at a fixed minimum size, but
// gioui's Stack.Layout always zeroes Constraints.Min for Stacked children
// before invoking them. Unless outlinedFieldStateWithPrefs re-imposes that
// minimum on the widget it wraps, the wrapped editor lays out (and registers
// its own pointer/click hit region) at its natural, shorter content size,
// leaving the bottom of the visibly-painted box dead to clicks.
func TestOutlinedFieldStateGivesWrappedWidgetTheFullFieldMinimum(t *testing.T) {
	t.Parallel()

	ops := new(op.Ops)
	gtx := layout.Context{
		Ops:         ops,
		Constraints: layout.Constraints{Max: image.Pt(300, 600)},
	}

	var gotMin image.Point
	probe := func(gtx layout.Context) layout.Dimensions {
		gotMin = gtx.Constraints.Min
		// Simulate a widget whose natural content (e.g. one line of text) is
		// shorter than the field box -- the case that exposes the bug.
		return layout.Dimensions{Size: image.Pt(gtx.Constraints.Min.X, 20)}
	}

	prefs := defaultAccessibilityPreferences()
	appearance := fieldFocusAppearance(gtx.Metric, prefs, false)

	dims := outlinedFieldStateWithPrefs(gtx, prefs, false, probe)

	if gotMin.Y < appearance.MinHeight {
		t.Fatalf("wrapped widget received Constraints.Min.Y = %d, want >= %d (the field's own minimum height) -- the click/focus region gioui derives from this constraint will be shorter than the painted box", gotMin.Y, appearance.MinHeight)
	}
	if gotMin.X != 300 {
		t.Fatalf("wrapped widget received Constraints.Min.X = %d, want 300 (the field's full width)", gotMin.X)
	}
	if dims.Size.Y < appearance.MinHeight {
		t.Fatalf("outlinedFieldStateWithPrefs() Dimensions.Size.Y = %d, want >= %d", dims.Size.Y, appearance.MinHeight)
	}
}
