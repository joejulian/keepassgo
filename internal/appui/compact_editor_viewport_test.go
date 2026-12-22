package appui

import (
	"image"
	"testing"

	"gioui.org/app"
	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
)

func TestCompactEntryEditorWithKeyboardInsets(t *testing.T) {
	u := newTwoEntryEditorUI("phone")
	u.invalidate = func() {}
	beginDannyEdit(t, u)
	const preferredSplit = 0.57
	u.phoneSplit.Value = preferredSplit

	var ops op.Ops
	var router input.Router
	// At a fractional density the slider and both spacers must be rounded
	// separately, just as they are when laying out the actual divider.
	metric := unit.Metric{PxPerDp: 1.375, PxPerSp: 1.375}
	size := image.Pt(metric.Dp(360), metric.Dp(780))
	const topInset = 24
	frame := func(bottomInset unit.Dp) {
		gtx := app.NewContext(&ops, app.FrameEvent{
			Size: size, Metric: metric, Source: router.Source(),
			Insets: app.Insets{Top: topInset, Bottom: bottomInset},
		})
		viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(&ops)
		semantic.DescriptionOp("Bellagio entry workflow").Add(&ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(&ops)
	}
	saveButton := func() image.Rectangle {
		t.Helper()
		for _, node := range router.AppendSemantics(nil) {
			if node.Desc.Class != semantic.Button {
				continue
			}
			for _, child := range node.Children {
				if child.Desc.Label == "Save Entry" {
					center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
					if hit, ok := router.SemanticAt(f32.Pt(float32(center.X), float32(center.Y))); ok && (hit == node.ID || hit == child.ID) {
						return node.Desc.Bounds
					}
				}
			}
		}
		t.Fatal("layout(Bellagio editor): Save Entry is not hittable")
		return image.Rectangle{}
	}

	const systemBottom = 24
	frame(systemBottom)
	fullSave := saveButton()
	router.Source().Execute(key.FocusCmd{Tag: &u.entryTitle})
	frame(systemBottom)

	const keyboardBottom = 324
	frame(keyboardBottom)
	shortSave := saveButton()
	editorBottom := size.Y - metric.Dp(keyboardBottom) - metric.Dp(16)
	editorTop := shortSave.Min.Y - metric.Dp(10)
	if got, want := editorBottom-editorTop, metric.Dp(220); got != want {
		t.Errorf("layout(Bellagio editor, keyboard inset %ddp): editor pane height = %dpx, want %dpx", keyboardBottom, got, want)
	}
	if !router.Source().Focused(&u.entryTitle) {
		t.Error("layout(Bellagio editor, keyboard open): title lost focus")
	}
	const revisedTitle = "Danny's Bellagio Escape Plan"
	router.Queue(key.EditEvent{
		Range: key.Range{End: len([]rune(u.entryTitle.Text()))},
		Text:  revisedTitle,
	})
	frame(keyboardBottom)
	if got := u.entryTitle.Text(); got != revisedTitle {
		t.Errorf("type(Bellagio editor, keyboard open): title = %q, want %q", got, revisedTitle)
	}

	// The list viewport should accept a real scroll below the pinned actions.
	before := u.compactEntryEditorList.Position
	router.Queue(pointer.Event{
		Kind: pointer.Scroll, Source: pointer.Mouse,
		Position: f32.Pt(float32(metric.Dp(31)), float32(shortSave.Max.Y+metric.Dp(16))),
		Scroll:   f32.Pt(0, float32(metric.Dp(125))),
	})
	frame(keyboardBottom)
	if got := u.compactEntryEditorList.Position; got.First == before.First && got.Offset == before.Offset {
		t.Errorf("scroll(Bellagio editor, keyboard open): position = %d:%d, want movement", got.First, got.Offset)
	}
	if got := saveButton(); got != shortSave {
		t.Errorf("scroll(Bellagio editor, keyboard open): Save Entry bounds = %v, want pinned at %v", got, shortSave)
	}

	// If the remaining height cannot fit both panes, the editor takes it.
	const tightBottom = 500
	frame(tightBottom)
	tightSave := saveButton()
	primaryTop := tightSave.Min.Y - metric.Dp(10)
	tightEditorBottom := size.Y - metric.Dp(tightBottom) - metric.Dp(16)
	if got, want := tightEditorBottom-primaryTop, metric.Dp(160); got < want {
		t.Errorf("layout(Bellagio editor, very short viewport): editor pane height = %dpx, want at least %dpx", got, want)
	}

	frame(systemBottom)
	if got := saveButton(); got != fullSave {
		t.Errorf("layout(Bellagio editor, keyboard dismissed): Save Entry bounds = %v, want restored %v", got, fullSave)
	}
	fullBottom := size.Y - metric.Dp(systemBottom) - metric.Dp(16)
	divider := metric.Dp(24) + 2*metric.Dp(6)
	wantFullSaveY := primaryTop + int(float32(fullBottom-primaryTop-divider)*preferredSplit) + divider + metric.Dp(10)
	if got := fullSave.Min.Y; got != wantFullSaveY {
		t.Errorf("layout(Bellagio editor, preferred split %.2f): Save Entry Y = %dpx, want %dpx", preferredSplit, got, wantFullSaveY)
	}
	if got := u.phoneSplit.Value; got != preferredSplit {
		t.Errorf("layout(Bellagio editor, keyboard open and close): preferred split = %v, want %v", got, preferredSplit)
	}

	frame(keyboardBottom)
	tapPhoneViewport(&router, f32.Pt(float32(metric.Dp(70)), float32(primaryTop+metric.Dp(32))))
	frame(keyboardBottom)
	if !router.Source().Focused(&u.search) {
		t.Error("tap Search(Bellagio editor, keyboard open): browser search is not hittable above the editor")
	}
	save := saveButton()
	center := save.Min.Add(save.Size().Div(2))
	tapPhoneViewport(&router, f32.Pt(float32(center.X), float32(center.Y)))
	frame(keyboardBottom)
	entry, ok := u.selectedEntry()
	if !ok || u.editingEntry || entry.Title != revisedTitle {
		t.Errorf("tap Save Entry(Bellagio editor, keyboard open): selected = %t, editing = %t, title = %q; want saved title %q in view mode",
			ok, u.editingEntry, entry.Title, revisedTitle)
	}
}

func TestCompactBrowserSearchWithKeyboardInsets(t *testing.T) {
	u := newTwoEntryEditorUI("phone")
	u.invalidate = func() {}
	var ops op.Ops
	var router input.Router
	frame := func(bottomInset unit.Dp) {
		gtx := app.NewContext(&ops, app.FrameEvent{
			Size: image.Pt(360, 780), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Insets: app.Insets{Top: 24, Bottom: bottomInset}, Source: router.Source(),
		})
		u.layout(gtx)
		router.Frame(&ops)
	}
	searchPoint := f32.Pt(70, 110)
	frame(24)
	tapPhoneViewport(&router, searchPoint)
	frame(24)
	const keyboardBottom = 550
	frame(keyboardBottom)
	router.Queue(key.EditEvent{Text: "Danny"})
	frame(keyboardBottom)
	if got := u.search.Text(); got != "Danny" || u.state.SelectedEntryID != "" {
		t.Errorf("type in Search(no selection, keyboard open): query = %q, selection = %q; want Danny and no selection", got, u.state.SelectedEntryID)
	}

	// With a detail pane present, a short non-editing layout must still
	// leave enough room to tap Search again.
	u.state.SelectedEntryID = "danny"
	router.Source().Execute(key.FocusCmd{})
	frame(keyboardBottom)
	tapPhoneViewport(&router, searchPoint)
	frame(keyboardBottom)
	if !router.Source().Focused(&u.search) {
		t.Error("tap Search(Danny selected, keyboard open): search is not reachable")
	}
}

func tapPhoneViewport(router *input.Router, pos f32.Point) {
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
		pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
	)
}
