package appui

import (
	"context"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"testing"

	"gioui.org/f32"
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
			// Keep both rows and both action buttons in the same viewport.
			u.phoneSplit.Value = 0.25
			gtx := entrySwitchContext(u, image.Pt(460, 2000))
			gtx.Source = router.Source()
			frame := func() {
				gtx.Reset()
				viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
				semantic.DescriptionOp("Mirage attachment editor").Add(gtx.Ops)
				u.layout(gtx)
				viewport.Pop()
				router.Frame(gtx.Ops)
			}
			tap := func(label string) {
				t.Helper()
				for _, node := range router.AppendSemantics(nil) {
					if node.Desc.Label != label || node.Desc.Bounds.Empty() {
						continue
					}
					center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
					if center.In(image.Rectangle{Max: gtx.Constraints.Max}) {
						tapPhoneViewport(&router, f32.Pt(float32(center.X), float32(center.Y)))
						return
					}
				}
				t.Fatalf("layout(Mirage attachment editor): %q not in the viewport", label)
			}

			frame()
			tap(fmt.Sprintf("%q", mirageExactAttachment))
			frame()
			if key, ok := u.selectedAttachmentRowKey(); !ok || key != mirageExactAttachment || u.attachmentName.Text() != mirageAttachmentAlias {
				t.Fatalf("tap %q: exact selection = (%q, %t), displayed = %q; want that row displayed as %q",
					mirageExactAttachment, key, ok, u.attachmentName.Text(), mirageAttachmentAlias)
			}

			aliasLabel := fmt.Sprintf("%q", mirageAttachmentAlias)
			tap(aliasLabel)
			tap(tt.button)
			frame()
			files := sess.model.Entries[0].Attachments
			if len(files) != 2 || string(files[mirageExactAttachment]) != mirageOriginalPlan || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
				t.Errorf("tap %q and %q in one frame: attachments = %q, want both original attachments", mirageAttachmentAlias, tt.button, files)
			}
			if key, ok := u.selectedAttachmentRowKey(); ok || u.state.ErrorMessage == "" {
				t.Fatalf("tap %q and %q in one frame: selection = (%q, %t), error = %q; want no selection and a rejection",
					mirageAttachmentAlias, tt.button, key, ok, u.state.ErrorMessage)
			}

			tap(aliasLabel)
			frame()
			if key, ok := u.selectedAttachmentRowKey(); !ok || key != mirageAttachmentAlias {
				t.Fatalf("reselect %q after %q rejection: exact selection = (%q, %t), want the alias row with no replayed action",
					mirageAttachmentAlias, tt.button, key, ok)
			}
			files = sess.model.Entries[0].Attachments
			if len(files) != 2 || string(files[mirageExactAttachment]) != mirageOriginalPlan || string(files[mirageAttachmentAlias]) != mirageDecoyPlan {
				t.Errorf("reselect %q without another %q tap: attachments = %q, want both original attachments", mirageAttachmentAlias, tt.button, files)
			}
			tap(tt.button)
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
