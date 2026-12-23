package appui

import (
	"image"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/appstate"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestEntryCopyURLNextToField(t *testing.T) {
	const saved = "https://bellagio.example.invalid/oceans-eleven?crew=Danny%20Ocean&vault=1#blueprint"
	const draft = "https://mirage.example.invalid/oceans-eleven?crew=Rusty%20Ryan&vault=2#blueprint"
	for _, tc := range []struct {
		name string
		size image.Point
		edit bool
	}{
		{name: "desktop detail", size: image.Pt(1200, 1000)},
		{name: "desktop editor", size: image.Pt(1200, 1000), edit: true},
		{name: "phone detail", size: image.Pt(360, 720)},
		{name: "phone editor", size: image.Pt(360, 720), edit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEntryCopyFrame(t, vault.Model{Entries: []vault.Entry{{
				ID: "danny", Title: "Danny Ocean", Username: "Danny", URL: saved,
			}}}, appstate.SectionEntries)
			f.gtx.Constraints = layout.Exact(tc.size)
			want, nextLabel := saved, "TAGS"
			editor := &f.ui.detailURL
			if tc.edit {
				f.ui.beginEntryEdit()
				f.ui.entryURL.SetText(draft)
				want, nextLabel = draft, "PATH"
				editor = &f.ui.entryURL
			}
			frame := func() {
				f.gtx.Reset()
				viewport := clip.Rect{Max: tc.size}.Push(f.gtx.Ops)
				semantic.DescriptionOp("Bellagio entry workflow").Add(f.gtx.Ops)
				f.ui.layout(f.gtx)
				viewport.Pop()
				f.router.Frame(f.gtx.Ops)
			}
			frame()
			if tc.size.X < 720 {
				if tc.edit {
					f.ui.compactEntryEditorList.Position.Offset += 100
				} else {
					f.ui.detailList.Position.Offset += 80
				}
				frame()
			}

			var urlLabel, next, button image.Rectangle
			var buttonCount int
			var buttonID, labelID input.SemanticID
			nodes := f.router.AppendSemantics(nil)
			for _, node := range nodes {
				switch node.Desc.Label {
				case "URL":
					urlLabel = node.Desc.Bounds
				case nextLabel:
					if !urlLabel.Empty() && node.Desc.Bounds.Min.Y > urlLabel.Min.Y && next.Empty() {
						next = node.Desc.Bounds
					}
				}
				if node.Desc.Class == semantic.Button {
					for _, child := range node.Children {
						if child.Desc.Label == "Copy URL" {
							buttonCount++
							button = node.Desc.Bounds
							buttonID, labelID = node.ID, child.ID
						}
					}
				}
			}
			if buttonCount != 1 || urlLabel.Empty() || next.Empty() {
				t.Fatalf("layout(%s): Copy URL count=%d, URL=%v, %s=%v; want one button and both labels", tc.name, buttonCount, urlLabel, nextLabel, next)
			}
			var field image.Rectangle
			for _, node := range nodes {
				bounds := node.Desc.Bounds
				if node.Desc.Class == semantic.Editor && bounds.Min.Y > urlLabel.Min.Y && bounds.Max.Y <= next.Min.Y {
					field = bounds
					break
				}
			}
			if field.Empty() {
				t.Fatalf("layout(%s): no URL editor between %v and %v", tc.name, urlLabel, next)
			}
			if tc.size.X < 720 {
				// The editable field has an 8dp outline inset outside its semantic bounds.
				if gap := button.Min.Y - field.Max.Y; gap < 0 || gap > 12 || button.Max.Y > next.Min.Y {
					t.Errorf("layout(%s): Copy URL=%v, field=%v, next=%v; want button immediately under field", tc.name, button, field, next)
				}
			} else if button.Min.X <= urlLabel.Min.X || button.Max.Y <= urlLabel.Min.Y ||
				button.Min.Y > urlLabel.Min.Y || button.Max.Y > field.Min.Y {
				t.Errorf("layout(%s): Copy URL=%v, label=%v, field=%v; want button beside label above field", tc.name, button, urlLabel, field)
			}

			center := button.Min.Add(button.Size().Div(2))
			pos := f32.Pt(float32(center.X), float32(center.Y))
			if hit, ok := f.router.SemanticAt(pos); !ok || (hit != buttonID && hit != labelID) {
				t.Fatalf("SemanticAt(%s, %v) = %v, %t; want a Copy URL hit", tc.name, pos, hit, ok)
			}
			source := pointer.Mouse
			if tc.size.X < 720 {
				source = pointer.Touch
			}
			f.gtx.Execute(key.FocusCmd{Tag: editor})
			editor.SetCaret(8, 16)
			frame()
			if !f.gtx.Focused(editor) || editor.SelectedText() != want[8:16] {
				t.Fatalf("layout(%s): URL focus=%t, selection=%q; want focus and %q", tc.name, f.gtx.Focused(editor), editor.SelectedText(), want[8:16])
			}
			f.router.Queue(
				pointer.Event{Kind: pointer.Press, Source: source, Position: pos, Buttons: pointer.ButtonPrimary},
				pointer.Event{Kind: pointer.Release, Source: source, Position: pos},
			)
			frame()
			if got := f.writer.content; got != want {
				t.Errorf("click Copy URL (%s) copied %q, want %q", tc.name, got, want)
			}
			if !f.gtx.Focused(editor) || editor.SelectedText() != want[8:16] {
				t.Errorf("click Copy URL (%s): URL focus=%t, selection=%q; want preserved focus and %q", tc.name, f.gtx.Focused(editor), editor.SelectedText(), want[8:16])
			}
		})
	}
}
