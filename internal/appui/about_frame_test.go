package appui

import (
	"image"
	"testing"

	"gioui.org/app"
	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
)

func TestFullFrameAboutAcrossViewports(t *testing.T) {
	const version = "v5.7.0"
	previous := appVersion
	appVersion = version
	t.Cleanup(func() { appVersion = previous })

	tests := []struct {
		name    string
		mode    string
		size    image.Point
		heading string
		compact bool
		scroll  bool
	}{
		{name: "phone", mode: "phone", size: image.Pt(360, 780), heading: "About KeePassGO", compact: true},
		{name: "short_phone", mode: "phone", size: image.Pt(360, 420), heading: "About KeePassGO", compact: true, scroll: true},
		{name: "tablet", mode: "phone", size: image.Pt(900, 780), heading: "KeePassGO"},
		{name: "desktop", mode: "desktop", size: image.Pt(1200, 800), heading: "KeePassGO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newTwoEntryEditorUI(tt.mode)
			u.invalidate = func() {}
			// Enter About through the same action as the main menu.
			u.showAbout.Click()

			var ops op.Ops
			var router input.Router
			frame := func() map[string]image.Rectangle {
				gtx := app.NewContext(&ops, app.FrameEvent{
					Size: tt.size, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Source: router.Source(),
				})
				viewport := clip.Rect{Max: tt.size}.Push(&ops)
				semantic.DescriptionOp("Bellagio About workflow").Add(&ops)
				u.layout(gtx)
				viewport.Pop()
				router.Frame(&ops)
				bounds := make(map[string]image.Rectangle)
				for _, node := range router.AppendSemantics(nil) {
					// Gio label areas can extend past the text to the enclosing clip.
					if rect := node.Desc.Bounds; node.Desc.Label != "" && rect.Min.In(image.Rectangle{Max: tt.size}) {
						bounds[node.Desc.Label] = rect
					}
					if node.Desc.Class == semantic.Button {
						for _, child := range node.Children {
							if child.Desc.Label == "Lock" {
								bounds["Lock button"] = node.Desc.Bounds
							}
						}
					}
				}
				return bounds
			}

			bounds := frame()
			heading, lock, rail := bounds[tt.heading], bounds["Lock button"], bounds["About"]
			if heading.Empty() || lock.Empty() {
				t.Errorf("layout(About, %v): %q bounds = %v, Lock bounds = %v; want both visible",
					tt.size, tt.heading, heading, lock)
			}
			if tt.compact {
				if !rail.Empty() || u.phoneSpan != 0 {
					t.Errorf("layout(About, %v): rail = %v, split span = %d; want neither", tt.size, rail, u.phoneSpan)
				}
				if gap := heading.Min.Y - lock.Max.Y; heading.Min.X >= 40 || gap < 0 || gap > 32 {
					t.Errorf("layout(About, %v): heading = %v, Lock = %v; want heading just below header at left inset",
						tt.size, heading, lock)
				}
			} else if rail.Empty() || rail.Max.X >= heading.Min.X || rail.Min.Y >= heading.Min.Y {
				t.Errorf("layout(About, %v): rail = %v, detail heading = %v; want rail left of detail", tt.size, rail, heading)
			}

			if tt.scroll {
				if !bounds[version].Empty() {
					t.Errorf("layout(About, %v): version initially visible; want it below the short viewport", tt.size)
				}
				router.Queue(pointer.Event{
					Kind: pointer.Scroll, Source: pointer.Mouse,
					Position: f32.Pt(50, float32(tt.size.Y-32)), Scroll: f32.Pt(0, 600),
				})
				bounds = frame()
				if got := bounds["Lock button"]; got != lock {
					t.Errorf("scroll(About, %v): Lock bounds = %v, want pinned at %v", tt.size, got, lock)
				}
			}
			if label, value := bounds["Version"], bounds[version]; label.Empty() || value.Empty() || label.Min.Y >= value.Min.Y {
				t.Errorf("layout(About, %v, scrolled=%t): Version = %v, %s = %v; want visible label and version",
					tt.size, tt.scroll, label, version, value)
			}
		})
	}
}
