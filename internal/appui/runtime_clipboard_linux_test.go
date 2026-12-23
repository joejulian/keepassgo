//go:build linux && !android

package appui

import (
	"image"
	"testing"
	"time"
	"unsafe"

	"gioui.org/app"
	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"

	"git.julianfamily.org/keepassgo/internal/clipboard"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestWaylandCopyRequiresLiveViewAndWindowFocus(t *testing.T) {
	const url = "https://bellagio.example.invalid"
	u := newUIWithState("desktop", &uiSession{model: vault.Model{Entries: []vault.Entry{
		{ID: "danny", Title: "Danny Ocean", URL: url},
	}}}, statePaths{})
	u.state.SelectedEntryID = "danny"
	fallback := new(memoryClipboardWriter)
	u.clipboardWriter = fallback

	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(1200, 800))
	gtx.Source = router.Source()
	// These addresses only identify synthetic views; no native calls use them.
	view := app.WaylandViewEvent{Display: unsafe.Pointer(new(byte)), Surface: unsafe.Pointer(new(byte))}
	replacement := app.WaylandViewEvent{Display: view.Display, Surface: unsafe.Pointer(new(byte))}
	var window frameClipboardWindow
	for _, step := range []struct {
		name      string
		event     any
		click     bool
		wantWrite bool
	}{
		{name: "focus with no view", event: app.ConfigEvent{Config: app.Config{Focused: true}}, click: true},
		{name: "live view without focus", event: view, click: true},
		{name: "focused live view", event: app.ConfigEvent{Config: app.Config{Focused: true}}, click: true, wantWrite: true},
		{name: "focus lost with an enabled source", event: app.ConfigEvent{}, click: true},
		{name: "refocus does not replay", event: app.ConfigEvent{Config: app.Config{Focused: true}}},
		{name: "new click after refocus", click: true, wantWrite: true},
		{name: "view invalidated while focused", event: app.WaylandViewEvent{}, click: true},
		{name: "focus with invalid view", event: app.ConfigEvent{Config: app.Config{Focused: true}}, click: true},
		{name: "replacement view has no inherited focus", event: replacement, click: true},
		{name: "fresh focus for replacement view", event: app.ConfigEvent{Config: app.Config{Focused: true}}, click: true, wantWrite: true},
	} {
		switch e := step.event.(type) {
		case app.ViewEvent:
			window.updateView(e)
		case app.ConfigEvent:
			window.updateFocus(e.Config.Focused)
		}
		if step.click {
			u.copyURL.Click()
		}
		gtx.Reset()
		u.layoutFrame(gtx, window.mode())
		router.Frame(gtx.Ops)

		mime, data, ok := router.WriteClipboard()
		if ok != step.wantWrite {
			t.Errorf("WriteClipboard(%s) wrote %t, want %t", step.name, ok, step.wantWrite)
		}
		if step.wantWrite {
			if mime != "application/text" || string(data) != url || !router.ClipboardSensitive() {
				t.Errorf("WriteClipboard(%s) = %q, %q, sensitive %t; want application/text, %q, true",
					step.name, mime, data, router.ClipboardSensitive(), url)
			}
			if got := u.state.StatusMessage; got != "Clipboard copy request submitted" {
				t.Errorf("Copy URL (%s) status = %q, want Clipboard copy request submitted", step.name, got)
			}
			if got := u.state.ErrorMessage; got != "" {
				t.Errorf("Copy URL (%s) error = %q, want empty", step.name, got)
			}
		} else {
			if got := u.state.StatusMessage; got != "" {
				t.Errorf("Copy URL (%s) status = %q, want empty", step.name, got)
			}
			if step.click && u.state.ErrorMessage != clipboard.ErrWriteFailed.Error() {
				t.Errorf("Copy URL (%s) error = %q, want %q", step.name, u.state.ErrorMessage, clipboard.ErrWriteFailed)
			}
		}
		if fallback.content != "" || u.clipboardWriter != fallback {
			t.Errorf("layoutFrame(%s) left writer %T and fallback data %q, want original writer and no fallback data",
				step.name, u.clipboardWriter, fallback.content)
		}
	}
}

func TestWaylandCopyShortcutFailsClosedDuringSameFrameEditorFocusChange(t *testing.T) {
	const password = "Bellagio rehearsal"
	u := newUIWithState("desktop", &uiSession{model: vault.Model{Entries: []vault.Entry{{
		ID: "danny", Title: "Danny Ocean", Username: "dannyocean", Password: password,
	}}}}, statePaths{})
	u.state.SelectedEntryID = "danny"
	u.loadSelectedEntryIntoEditor()
	u.beginEntryEdit()

	var window frameClipboardWindow
	window.updateView(app.WaylandViewEvent{Display: unsafe.Pointer(new(byte)), Surface: unsafe.Pointer(new(byte))})
	window.updateFocus(true)
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(1200, 800))
	gtx.Source = router.Source()
	gtx.Now = time.Unix(1, 0)
	draw := func() {
		gtx.Reset()
		u.layoutFrame(gtx, window.mode())
		router.Frame(gtx.Ops)
	}

	u.setKeyboardFocus(detailFocusID(detailFieldUsername))
	draw()
	if !gtx.Focused(&u.entryUsername) {
		t.Fatal("layoutFrame(username focus) did not focus the username editor")
	}
	draw() // Publish the caret after the editor receives its focus event.
	sel := router.EditorState().Selection
	if sel.Ascent <= 0 {
		t.Fatalf("EditorState() with username focused has caret ascent %v, want a laid-out caret", sel.Ascent)
	}
	usernamePos := sel.Transform.Transform(sel.Pos.Add(f32.Pt(1, -sel.Ascent/2)))
	u.setKeyboardFocus(detailFocusID(detailFieldTitle))
	draw()
	if !gtx.Focused(&u.entryTitle) {
		t.Fatal("layoutFrame(title focus) did not focus the title editor")
	}

	// Gio defers the pointer's FocusCmd because the title editor has already
	// finished polling. The remaining shortcut must not leave text behind.
	copyKey := key.Event{Name: "P", Modifiers: key.ModShortcut, State: key.Press}
	router.Queue(copyKey, pointer.Event{
		Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: usernamePos,
	})
	gtx.Reset()
	u.layoutFrame(gtx, window.mode())
	if !gtx.Focused(&u.entryTitle) {
		t.Error("layoutFrame(Ctrl+P then username press) moved focus before Router.Frame, want deferred focus")
	}
	if u.state.StatusMessage != "" || u.state.ErrorMessage != clipboard.ErrWriteFailed.Error() {
		t.Errorf("layoutFrame(Ctrl+P then username press) status = %q, error = %q; want no status and %q",
			u.state.StatusMessage, u.state.ErrorMessage, clipboard.ErrWriteFailed)
	}
	router.Frame(gtx.Ops)
	if !gtx.Focused(&u.entryUsername) {
		t.Error("Router.Frame() after username press left focus elsewhere, want username focus")
	}
	if _, _, ok := router.WriteClipboard(); ok {
		t.Error("WriteClipboard() after deferred copy reports data, want no write (not even empty data)")
	}
	draw()
	if _, _, ok := router.WriteClipboard(); ok {
		t.Error("WriteClipboard() in the next frame reports data, want no replay")
	}

	router.Queue(copyKey)
	draw()
	if mime, data, ok := router.WriteClipboard(); !ok || mime != "application/text" || string(data) != password || !router.ClipboardSensitive() {
		t.Errorf("WriteClipboard() after fresh Ctrl+P = %q, %q, %t (sensitive %t); want exact sensitive password",
			mime, data, ok, router.ClipboardSensitive())
	}
	if u.state.StatusMessage != "Clipboard copy request submitted" || u.state.ErrorMessage != "" {
		t.Errorf("layoutFrame(fresh Ctrl+P) status = %q, error = %q; want submission-only status and no error",
			u.state.StatusMessage, u.state.ErrorMessage)
	}
}

func TestLinuxX11KeepsExistingClipboardBackend(t *testing.T) {
	var window frameClipboardWindow
	window.updateView(app.X11ViewEvent{Display: unsafe.Pointer(new(byte)), Window: 1})
	window.updateFocus(true)
	if got := window.mode(); got != clipboardExisting {
		t.Errorf("mode(X11ViewEvent) = %v, want existing backend to avoid writing to PRIMARY", got)
	}
}
