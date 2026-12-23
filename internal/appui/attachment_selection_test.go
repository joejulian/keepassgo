package appui

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
)

const (
	mirageExactAttachment = "Mirage\nblueprint.txt"
	mirageAttachmentAlias = "Mirage blueprint.txt"
	mirageOriginalPlan    = "Danny's original blueprint"
	mirageDecoyPlan       = "Tess's decoy blueprint"
	mirageReplacementPlan = "Linus's revised blueprint"
)

func newAndroidAttachmentMutationUI(t *testing.T) (*ui, *uiSession, string) {
	t.Helper()
	u, sess := newAttachmentExportTestUI(t, map[string][]byte{
		mirageExactAttachment: []byte(mirageOriginalPlan),
		mirageAttachmentAlias: []byte(mirageDecoyPlan),
	})
	u.chooseAttachmentExport = func(context.Context, string) (attachmentExportDocument, error) {
		return nil, platform.ErrDocumentExportCancelled
	}
	path := filepath.Join(t.TempDir(), "linus-blueprint.txt")
	if err := os.WriteFile(path, []byte(mirageReplacementPlan), 0o600); err != nil {
		t.Fatalf("WriteFile(%q) for the replacement fixture: %v", path, err)
	}
	u.attachmentPath.SetText(path)
	return u, sess, path
}

func TestAndroidAttachmentMutationsUseExactRow(t *testing.T) {
	u, sess, _ := newAndroidAttachmentMutationUI(t)
	selectRow := func() {
		// Exercise the same row click the editor registers for the exact key.
		u.attachmentRowClick(0, mirageExactAttachment).Click()
		u.attachmentList(layout.Context{Ops: new(op.Ops), Constraints: layout.Exact(image.Pt(400, 300))})
	}
	selectRow()
	if got := u.attachmentName.Text(); got != mirageAttachmentAlias {
		t.Fatalf("editor text for row %q = %q, want alias %q", mirageExactAttachment, got, mirageAttachmentAlias)
	}
	if err := u.replaceAttachmentAction(); err != nil {
		t.Fatalf("replaceAttachmentAction() for row %q = %v, want nil", mirageExactAttachment, err)
	}
	files := sess.model.Entries[0].Attachments
	if len(files) != 2 || string(files[mirageExactAttachment]) != mirageReplacementPlan || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
		t.Errorf("attachments after replacing row %q = %q, want replacement at the exact key and the original decoy at %q",
			mirageExactAttachment, files, mirageAttachmentAlias)
	}

	selectRow()
	if err := u.removeAttachmentAction(); err != nil {
		t.Fatalf("removeAttachmentAction() for row %q = %v, want nil", mirageExactAttachment, err)
	}
	files = sess.model.Entries[0].Attachments
	if len(files) != 1 || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
		t.Errorf("attachments after removing row %q = %q, want only the decoy at %q", mirageExactAttachment, files, mirageAttachmentAlias)
	}
}

func TestAndroidAttachmentMutationsRejectSameFrameRowClick(t *testing.T) {
	for _, tt := range []struct {
		button    string
		wantCount int
		wantAlias string
	}{
		{button: "Replace Selected", wantCount: 2, wantAlias: mirageReplacementPlan},
		{button: "Remove Selected", wantCount: 1},
	} {
		t.Run(tt.button, func(t *testing.T) {
			u, sess, _ := newAndroidAttachmentMutationUI(t)
			var router input.Router
			// The real phone editor is a vertical list item. Match Gio's
			// list-item main-axis constraint while keeping the phone width.
			gtx := entrySwitchContext(u, image.Pt(460, 1_000_000))
			gtx.Source = router.Source()
			var panel layout.Dimensions
			frame := func() {
				gtx.Reset()
				viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
				semantic.DescriptionOp("Mirage attachment editor").Add(gtx.Ops)
				// Match the full frame: process input and action buttons before
				// the editor layout can consume attachment row clicks.
				u.handleEntryInputUpdates(gtx)
				u.handleAttachmentAndCopyClicks(gtx)
				panel = u.entryEditorPanel(gtx)
				viewport.Pop()
				router.Frame(gtx.Ops)
			}
			tap := func(label string, row bool) {
				t.Helper()
				nodes := router.AppendSemantics(nil)
				for _, node := range nodes {
					if node.Desc.Class != semantic.Button || node.Desc.Gestures&input.ClickGesture == 0 || node.Desc.Disabled || node.Desc.Bounds.Empty() {
						continue
					}
					if row && node.Desc.Label != label {
						continue
					}
					point := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
					if row {
						// The gutter belongs to the row, outside the inset text
						// viewports that can win a semantic hit at the center.
						point.X = node.Desc.Bounds.Min.X + 1
					}
					pos := layout.FPt(point)
					hit, _ := router.SemanticAt(pos)
					if !row {
						// Material buttons expose their text as a child of the
						// actual button. Match that child but tap the button.
						for _, child := range node.Children {
							if child.Desc.Label == label && (hit == node.ID || hit == child.ID) {
								tapPhoneViewport(&router, pos)
								return
							}
						}
						continue
					}
					if hit != node.ID {
						t.Fatalf("layout(Mirage attachment editor): row %q bounds %v, semantic hit at %v = %v, want row %v",
							label, node.Desc.Bounds, point, hit, node.ID)
					}
					tapPhoneViewport(&router, pos)
					return
				}
				for _, node := range nodes {
					if node.Desc.Class == semantic.Button || node.Desc.Label == label {
						t.Logf("control %q: id=%v parent=%v class=%v gestures=%v disabled=%t bounds=%v",
							node.Desc.Label, node.ID, node.ParentID, node.Desc.Class, node.Desc.Gestures, node.Desc.Disabled, node.Desc.Bounds)
						for _, child := range node.Children {
							t.Logf("child %q: id=%v bounds=%v", child.Desc.Label, child.ID, child.Desc.Bounds)
						}
					}
				}
				t.Fatalf("layout(Mirage attachment editor): no hittable control labeled %q; panel=%v, viewport=%v, rows=%q",
					label, panel.Size, gtx.Constraints, u.selectedAttachmentNames())
			}

			frame()
			tap(u.attachmentRowLabel(mirageExactAttachment), true)
			frame()
			if key, ok := u.selectedAttachmentRowKey(); !ok || key != mirageExactAttachment || u.attachmentName.Text() != mirageAttachmentAlias {
				t.Fatalf("tap %q: exact selection = (%q, %t), displayed = %q; want that row displayed as %q",
					mirageExactAttachment, key, ok, u.attachmentName.Text(), mirageAttachmentAlias)
			}

			aliasLabel := u.attachmentRowLabel(mirageAttachmentAlias)
			tap(aliasLabel, true)
			tap(tt.button, false)
			frame()
			files := sess.model.Entries[0].Attachments
			if len(files) != 2 || string(files[mirageExactAttachment]) != mirageOriginalPlan || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
				t.Errorf("tap %q and %q in one frame: attachments = %q, want both original attachments", mirageAttachmentAlias, tt.button, files)
			}
			const wantRejection = "select the attachment row again before replacing or removing it"
			if key, ok := u.selectedAttachmentRowKey(); ok || u.state.ErrorMessage != wantRejection {
				t.Fatalf("tap %q and %q in one frame: selection = (%q, %t), error = %q; want no selection and %q",
					mirageAttachmentAlias, tt.button, key, ok, u.state.ErrorMessage, wantRejection)
			}

			tap(aliasLabel, true)
			frame()
			if key, ok := u.selectedAttachmentRowKey(); !ok || key != mirageAttachmentAlias {
				t.Fatalf("reselect %q after %q rejection: exact selection = (%q, %t), want the alias row with no replayed action",
					mirageAttachmentAlias, tt.button, key, ok)
			}
			files = sess.model.Entries[0].Attachments
			if len(files) != 2 || string(files[mirageExactAttachment]) != mirageOriginalPlan || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
				t.Errorf("reselect %q without another %q tap: attachments = %q, want both original attachments", mirageAttachmentAlias, tt.button, files)
			}
			tap(tt.button, false)
			frame()
			files = sess.model.Entries[0].Attachments
			if len(files) != tt.wantCount || string(files[mirageExactAttachment]) != mirageOriginalPlan || string(files[mirageAttachmentAlias]) != tt.wantAlias {
				t.Errorf("tap %q in a later frame: attachments = %q, want %d attachments, unchanged %q and %q at the alias",
					tt.button, files, tt.wantCount, mirageExactAttachment, tt.wantAlias)
			}
		})
	}
}

func TestAndroidAttachmentMutationsRejectTypedAlias(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(*testing.T, *ui)
	}{
		{name: "typed without selecting", setup: func(_ *testing.T, u *ui) {
			u.attachmentName.SetText(mirageAttachmentAlias)
		}},
		{name: "typed after editor rotation", setup: func(_ *testing.T, u *ui) {
			u.selectAttachmentRow(layout.Context{}, mirageExactAttachment)
			u.loadSelectedEntryIntoEditor()
			u.attachmentName.SetText(mirageAttachmentAlias)
		}},
		{name: "edited away and back in one frame", setup: func(t *testing.T, u *ui) {
			u.selectAttachmentRow(layout.Context{}, mirageExactAttachment)
			var router input.Router
			var ops op.Ops
			gtx := layout.Context{Ops: &ops, Source: router.Source(), Constraints: layout.Exact(image.Pt(400, 100))}
			labeledEditor(u.theme, "Attachment Name", &u.attachmentName, false)(gtx)
			router.Frame(&ops)
			gtx.Execute(key.FocusCmd{Tag: &u.attachmentName})
			u.handleEntryInputUpdates(gtx)
			if got, ok := u.selectedAttachmentRowKey(); !ok || got != mirageExactAttachment {
				t.Fatalf("selectedAttachmentRowKey() before the queued edits = (%q, %t), want (%q, true)", got, ok, mirageExactAttachment)
			}
			router.Queue(
				key.EditEvent{Range: key.Range{End: len(mirageAttachmentAlias)}, Text: "Linus"},
				key.EditEvent{Range: key.Range{End: len("Linus")}, Text: mirageAttachmentAlias},
			)
			u.handleEntryInputUpdates(gtx)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u, sess, path := newAndroidAttachmentMutationUI(t)
			tt.setup(t, u)
			u.attachmentPath.SetText(path)
			if got := u.attachmentName.Text(); got != mirageAttachmentAlias {
				t.Fatalf("editor text after %s = %q, want %q", tt.name, got, mirageAttachmentAlias)
			}
			if err := u.replaceAttachmentAction(); err == nil {
				t.Errorf("replaceAttachmentAction() for typed alias %q = nil, want a selection error", mirageAttachmentAlias)
			}
			if err := u.removeAttachmentAction(); err == nil {
				t.Errorf("removeAttachmentAction() for typed alias %q = nil, want a selection error", mirageAttachmentAlias)
			}
			files := sess.model.Entries[0].Attachments
			if len(files) != 2 || string(files[mirageExactAttachment]) != mirageOriginalPlan || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
				t.Errorf("attachments after mutation attempts with alias %q = %q, want both original attachments", mirageAttachmentAlias, files)
			}
		})
	}
}
