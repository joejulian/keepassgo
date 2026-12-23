package appui

import (
	"bytes"
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"git.julianfamily.org/keepassgo/internal/appui/platform"
	"git.julianfamily.org/keepassgo/internal/vault"
)

const exportTestEntryID = "ocean-mirage-vault"

type fakeAttachmentExportDocument struct {
	writes, cancels int
	exported        []byte
	borrowed        []byte
	writing         chan struct{}
	err             error
}

func (d *fakeAttachmentExportDocument) Write(ctx context.Context, content []byte) error {
	d.writes++
	d.exported = bytes.Clone(content)
	d.borrowed = content // Inspect the caller's copy only after the worker finishes.
	if d.writing != nil {
		close(d.writing)
		<-ctx.Done()
		return ctx.Err()
	}
	return d.err
}

func (d *fakeAttachmentExportDocument) Cancel() {
	d.cancels++
}

func newAttachmentExportTestUI(t *testing.T, attachments map[string][]byte) (*ui, *uiSession) {
	t.Helper()
	sess := &uiSession{model: vault.Model{Entries: []vault.Entry{{
		ID: exportTestEntryID, Title: "Mirage vault", Attachments: attachments,
	}}}}
	u := newUIWithSession("phone", sess, defaultStatePaths(t.TempDir()))
	u.state.SelectedEntryID = exportTestEntryID
	u.loadSelectedEntryIntoEditor()
	u.beginEntryEdit()
	t.Cleanup(u.cancelAttachmentExport)
	return u, sess
}

func waitForAttachmentExport[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for attachment export worker timed out")
		var zero T
		return zero
	}
}

func attachmentExportWakes(u *ui) <-chan struct{} {
	wakes := make(chan struct{}, 1)
	u.invalidate = func() {
		select {
		case wakes <- struct{}{}:
		default:
		}
	}
	return wakes
}

func layoutAttachmentExportFrame(u *ui) {
	u.layout(layout.Context{Ops: new(op.Ops), Constraints: layout.Exact(image.Pt(460, 800))})
}

func TestAndroidAttachmentExportFromReadOnlyPanel(t *testing.T) {
	const name = "Mirage-blueprint.txt"
	payload := []byte("Fixture map")
	u, _ := newAttachmentExportTestUI(t, map[string][]byte{name: payload})
	u.editingEntry = false
	doc := &fakeAttachmentExportDocument{}
	pickerName := make(chan string, 1)
	u.chooseAttachmentExport = func(_ context.Context, proposed string) (attachmentExportDocument, error) {
		pickerName <- proposed
		return doc, nil
	}
	var router input.Router
	var ops op.Ops
	frame := func() []input.SemanticNode {
		ops.Reset()
		viewport := clip.Rect{Max: image.Pt(360, 600)}.Push(&ops)
		semantic.DescriptionOp("Attachment export fixture").Add(&ops)
		gtx := layout.Context{Ops: &ops, Source: router.Source(), Constraints: layout.Exact(image.Pt(360, 600))}
		u.handleAttachmentAndCopyClicks(gtx)
		u.attachmentSummaryPanel(gtx)
		viewport.Pop()
		router.Frame(&ops)
		return router.AppendSemantics(nil)
	}
	for _, node := range frame() {
		if node.Desc.Label == saveAttachmentDocumentLabel {
			t.Fatal("read-only attachment panel without selection shows a save action, want no action")
		}
	}
	u.selectAttachmentRow(layout.Context{}, name)
	var button image.Rectangle
	var warning image.Rectangle
	for _, node := range frame() {
		if node.Desc.Label == saveAttachmentDocumentNotice {
			warning = node.Desc.Bounds
		}
		if node.Desc.Class != semantic.Button {
			continue
		}
		for _, child := range node.Children {
			if child.Desc.Label == saveAttachmentDocumentLabel {
				button = node.Desc.Bounds
			}
		}
	}
	if button.Empty() {
		t.Fatal("read-only attachment panel with selection has no save action, want a tappable save button")
	}
	// Gio's label bounds are its text viewport, which extends into unused
	// layout space. The top locates the warning; the bottom is not a text edge.
	if warning.Empty() || warning.Min.Y >= button.Min.Y {
		t.Errorf("read-only attachment save button bounds %v and plaintext warning viewport %v, want the warning to start above the button", button, warning)
	}
	// Start listening after row selection's UI invalidation. Consume the
	// picker-ready wake before approving the write, so completion has its
	// own wake even when the provider returns immediately.
	wakes := attachmentExportWakes(u)
	center := button.Min.Add(button.Size().Div(2))
	pos := f32.Pt(float32(center.X), float32(center.Y))
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos},
		pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos},
	)
	frame()
	if got := waitForAttachmentExport(t, pickerName); got != name {
		t.Errorf("read-only attachment picker suggested %q, want %q", got, name)
	}
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if u.attachmentExport == nil || !u.attachmentExport.approved {
		t.Fatal("processAttachmentExport() after picker readiness did not approve the read-only export")
	}
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if u.attachmentExport != nil {
		t.Fatal("processAttachmentExport() after worker completion did not finish the read-only export")
	}
	if doc.writes != 1 || !bytes.Equal(doc.exported, payload) || u.editingEntry || u.state.Dirty {
		t.Errorf("read-only export produced %d writes, bytes %q, editing=%t, dirty=%t; want one write of %q without editing or dirty state",
			doc.writes, doc.exported, u.editingEntry, u.state.Dirty, payload)
	}
}

func TestAndroidAttachmentExportExactRoundTrip(t *testing.T) {
	// A newline in the legacy key is shown as a space in the name editor.
	const exact, alias = "Mirage\nblueprint.bin", "Mirage blueprint.bin"
	want := []byte{0x00, 0xff, 0x0a, 0x1a, 'O', '1', '1', 0x00}
	attachments := map[string][]byte{exact: bytes.Clone(want), alias: []byte("Tess's decoy")}
	u, _ := newAttachmentExportTestUI(t, attachments)
	doc := &fakeAttachmentExportDocument{}
	pickerName := make(chan string, 1)
	u.chooseAttachmentExport = func(_ context.Context, name string) (attachmentExportDocument, error) {
		pickerName <- name
		return doc, nil
	}
	u.selectAttachmentRow(layout.Context{}, exact)
	if got := u.attachmentName.Text(); got != alias || !u.attachmentRowSelected(exact) || u.attachmentRowSelected(alias) {
		t.Fatalf("Android row selection for %q with editor text %q did not distinguish %q", exact, got, alias)
	}
	rawDestination := filepath.Join(t.TempDir(), "Mirage-copy.bin")
	u.exportAttachmentPath.SetText(rawDestination)
	wakes := attachmentExportWakes(u)
	u.exportAttachment.Click()
	u.handleAttachmentAndCopyClicks(layout.Context{})
	if got := waitForAttachmentExport(t, pickerName); got != "Attachment" {
		t.Errorf("document suggestion for %q = %q, want safe fallback Attachment", exact, got)
	}
	waitForAttachmentExport(t, wakes)
	if u.attachmentExport.approved {
		t.Fatal("picker readiness authorized a write before the UI frame")
	}

	layoutAttachmentExportFrame(u)
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if doc.writes != 1 || doc.cancels != 1 || !bytes.Equal(doc.exported, want) {
		t.Errorf("export of %q = %x (%d writes, %d releases), want %x (1 write, 1 release)", exact, doc.exported, doc.writes, doc.cancels, want)
	}
	if !bytes.Equal(doc.borrowed, make([]byte, len(want))) {
		t.Error("export's borrowed payload was not wiped after Write returned")
	}
	if !bytes.Equal(attachments[exact], want) || string(attachments[alias]) != "Tess's decoy" || u.state.Dirty {
		t.Error("export changed the vault bytes or marked the vault dirty")
	}
	if _, err := os.Stat(rawDestination); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Android export accessed the inapplicable desktop destination, stat error = %v", err)
	}
	if u.state.StatusMessage != "Attachment saved as a new document." || u.state.ErrorMessage != "" {
		t.Errorf("completed export status = %q, error = %q", u.state.StatusMessage, u.state.ErrorMessage)
	}
	u.attachmentName.SetText("Tess's decoy.bin")
	u.exportAttachment.Click()
	u.handleAttachmentAndCopyClicks(layout.Context{})
	if u.attachmentExport != nil || u.state.ErrorMessage != "Select an attachment row first." {
		t.Errorf("export after editing the selected name: pending=%t, error=%q; want no picker and a row-selection error",
			u.attachmentExport != nil, u.state.ErrorMessage)
	}
	if u.state.StatusMessage != "" || !u.statusExpiresAt.IsZero() {
		t.Errorf("export after editing the selected name: status=%q, expiry=%v; want no previous success status or expiry",
			u.state.StatusMessage, u.statusExpiresAt)
	}
}

func TestAndroidAttachmentExportLockInputWinsOverReadyPicker(t *testing.T) {
	const name = "Mirage-blueprint.bin"
	u, sess := newAttachmentExportTestUI(t, map[string][]byte{name: []byte("Linus's map")})
	doc := &fakeAttachmentExportDocument{}
	u.chooseAttachmentExport = func(context.Context, string) (attachmentExportDocument, error) {
		return doc, nil
	}
	u.selectAttachmentRow(layout.Context{}, name)
	wakes := attachmentExportWakes(u)
	u.startAttachmentExport()
	waitForAttachmentExport(t, wakes)

	// The result and a lock click are ready for the same UI frame.
	u.lockVault.Click()
	layoutAttachmentExportFrame(u)
	if u.attachmentExport != nil {
		waitForAttachmentExport(t, wakes)
		u.processAttachmentExport()
	}
	if !sess.IsLocked() || doc.writes != 0 || doc.cancels != 1 {
		t.Errorf("ready picker plus lock click: locked=%t, writes=%d, releases=%d; want true, 0, 1", sess.IsLocked(), doc.writes, doc.cancels)
	}
	if u.state.ErrorMessage != attachmentExportPartialNotice {
		t.Errorf("lock after document creation: notice = %q, want explicit partial outcome", u.state.ErrorMessage)
	}
}

func TestAndroidAttachmentExportRejectsStaleApproval(t *testing.T) {
	const name, other = "Mirage-blueprint.bin", "Mirage-decoy.bin"
	tests := []struct {
		name   string
		change func(*ui, *uiSession)
	}{
		{name: "Reuben changes the attachment row", change: func(u *ui, _ *uiSession) { u.selectAttachmentRow(layout.Context{}, other) }},
		{name: "Reuben types a different name", change: func(u *ui, _ *uiSession) { u.attachmentName.SetText(other) }},
		{name: "Reuben changes the entry", change: func(u *ui, _ *uiSession) { u.state.SelectedEntryID = "reuben-mansion" }},
		{name: "Reuben switches vaults", change: func(u *ui, sess *uiSession) { u.state.Session = &uiSession{model: sess.model} }},
		{name: "Reuben reopens the same editor", change: func(u *ui, _ *uiSession) {
			u.rotateEntryEditors()
			u.selectAttachmentRow(layout.Context{}, name)
		}},
		{name: "Reuben has the same selection in a new editor generation", change: func(u *ui, _ *uiSession) {
			editors := newEntryEditors()
			editors.attachmentName.SetText(u.attachmentName.Text())
			editors.attachmentSelection = u.attachmentSelection
			u.entryEditors = editors
		}},
		{name: "Reuben replaces the live bytes", change: func(_ *ui, sess *uiSession) {
			sess.model = vault.Model{Entries: []vault.Entry{{
				ID: exportTestEntryID, Attachments: map[string][]byte{name: []byte("Tess's map")},
			}}}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, sess := newAttachmentExportTestUI(t, map[string][]byte{
				name: []byte("Linus's map"), other: []byte("Rusty's map"),
			})
			doc := &fakeAttachmentExportDocument{}
			u.chooseAttachmentExport = func(context.Context, string) (attachmentExportDocument, error) {
				return doc, nil
			}
			u.selectAttachmentRow(layout.Context{}, name)
			wakes := attachmentExportWakes(u)
			u.startAttachmentExport()
			waitForAttachmentExport(t, wakes)
			// Drop row-selection invalidations during the change; the original
			// worker still holds its own invalidator for completion.
			u.invalidate = nil
			tt.change(u, sess)
			u.processAttachmentExport()
			if u.attachmentExport != nil {
				waitForAttachmentExport(t, wakes)
				u.processAttachmentExport()
			}
			if doc.writes != 0 || doc.cancels != 1 || u.state.ErrorMessage != attachmentExportPartialNotice {
				t.Errorf("stale export: writes=%d, releases=%d, notice=%q; want 0, 1, partial notice", doc.writes, doc.cancels, u.state.ErrorMessage)
			}
		})
	}
}

func TestAndroidAttachmentExportChecksSizeBeforePickerAndAllowsEmpty(t *testing.T) {
	const name = "Mirage-vault.bin"
	u, sess := newAttachmentExportTestUI(t, map[string][]byte{name: make([]byte, platform.MaxDocumentExportBytes+1)})
	doc := &fakeAttachmentExportDocument{}
	picked := make(chan string, 1)
	u.chooseAttachmentExport = func(_ context.Context, name string) (attachmentExportDocument, error) {
		picked <- name
		return doc, nil
	}
	u.selectAttachmentRow(layout.Context{}, name)
	u.startAttachmentExport()
	if u.attachmentExport != nil || u.state.ErrorMessage == "" {
		t.Fatal("oversize attachment started a picker attempt or did not report the size limit")
	}

	sess.model.Entries[0].Attachments[name] = nil
	wakes := attachmentExportWakes(u)
	u.startAttachmentExport()
	if got := waitForAttachmentExport(t, picked); got != name {
		t.Errorf("empty attachment document suggestion = %q, want %q", got, name)
	}
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if doc.writes != 1 || len(doc.exported) != 0 || doc.cancels != 1 || u.state.ErrorMessage != "" {
		t.Errorf("empty export: writes=%d, bytes=%d, releases=%d, error=%q; want 1, 0, 1, no error", doc.writes, len(doc.exported), doc.cancels, u.state.ErrorMessage)
	}
}

func TestAndroidAttachmentExportBackIsQuiet(t *testing.T) {
	const name = "Mirage-blueprint.bin"
	u, _ := newAttachmentExportTestUI(t, map[string][]byte{name: []byte("Linus's map")})
	u.chooseAttachmentExport = func(context.Context, string) (attachmentExportDocument, error) {
		return nil, platform.ErrDocumentExportCancelled
	}
	u.selectAttachmentRow(layout.Context{}, name)
	wakes := attachmentExportWakes(u)
	u.startAttachmentExport()
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if u.attachmentExport != nil || u.state.ErrorMessage != "" || u.state.StatusMessage != "" {
		t.Errorf("Back before creation: pending=%t, error=%q, status=%q; want idle and quiet", u.attachmentExport != nil, u.state.ErrorMessage, u.state.StatusMessage)
	}
}

func TestAndroidAttachmentExportDiscardsPickerThatReturnsAfterVaultSwitch(t *testing.T) {
	const name = "Mirage-blueprint.bin"
	u, _ := newAttachmentExportTestUI(t, map[string][]byte{name: []byte("Linus's map")})
	doc := &fakeAttachmentExportDocument{}
	launched := make(chan struct{})
	u.chooseAttachmentExport = func(ctx context.Context, _ string) (attachmentExportDocument, error) {
		close(launched)
		// The document may have been created just as cancellation arrived.
		<-ctx.Done()
		return doc, nil
	}
	u.selectAttachmentRow(layout.Context{}, name)
	wakes := attachmentExportWakes(u)
	u.startAttachmentExport()
	waitForAttachmentExport(t, launched)
	u.switchToLifecycleSelection("local")
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if u.attachmentExport != nil {
		waitForAttachmentExport(t, wakes)
		u.processAttachmentExport()
	}
	if doc.writes != 0 || doc.cancels != 1 || u.state.ErrorMessage != attachmentExportPartialNotice {
		t.Errorf("late picker after vault switch: writes=%d, releases=%d, notice=%q; want 0, 1, partial notice", doc.writes, doc.cancels, u.state.ErrorMessage)
	}
}

func TestAndroidAttachmentExportDoesNotRetryProviderFailure(t *testing.T) {
	const name = "Mirage-blueprint.bin"
	u, _ := newAttachmentExportTestUI(t, map[string][]byte{name: []byte("Linus's map")})
	doc := &fakeAttachmentExportDocument{err: errors.New("Mirage provider close failed")}
	picked := 0
	u.chooseAttachmentExport = func(context.Context, string) (attachmentExportDocument, error) {
		picked++
		return doc, nil
	}
	u.selectAttachmentRow(layout.Context{}, name)
	wakes := attachmentExportWakes(u)
	u.startAttachmentExport()
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	layoutAttachmentExportFrame(u)
	if picked != 1 || doc.writes != 1 || doc.cancels != 1 || u.state.ErrorMessage != attachmentExportPartialNotice {
		t.Errorf("provider failure: picks=%d, writes=%d, releases=%d, notice=%q; want 1, 1, 1, partial notice", picked, doc.writes, doc.cancels, u.state.ErrorMessage)
	}
}

func TestAndroidAttachmentExportCancelsInFlightWrite(t *testing.T) {
	const name = "Mirage-blueprint.bin"
	u, _ := newAttachmentExportTestUI(t, map[string][]byte{name: []byte("Linus's map")})
	doc := &fakeAttachmentExportDocument{writing: make(chan struct{})}
	u.chooseAttachmentExport = func(context.Context, string) (attachmentExportDocument, error) {
		return doc, nil
	}
	u.selectAttachmentRow(layout.Context{}, name)
	wakes := attachmentExportWakes(u)
	u.startAttachmentExport()
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	waitForAttachmentExport(t, doc.writing)
	u.cancelAttachmentExport()
	waitForAttachmentExport(t, wakes)
	u.processAttachmentExport()
	if doc.writes != 1 || doc.cancels != 1 || !bytes.Equal(doc.borrowed, make([]byte, len(doc.exported))) ||
		u.state.ErrorMessage != attachmentExportPartialNotice {
		t.Errorf("cancelled write: writes=%d, releases=%d, payload=%x, notice=%q; want 1, 1, wiped payload, partial notice",
			doc.writes, doc.cancels, doc.borrowed, u.state.ErrorMessage)
	}
}
