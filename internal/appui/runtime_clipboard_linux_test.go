//go:build linux && !android

package appui

import (
	"image"
	"testing"

	"gioui.org/app"
	"gioui.org/io/input"

	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestLinuxExplicitCopyUsesWaylandFrameClipboard(t *testing.T) {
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
	// The event type identifies the backend; the test does not need native handles.
	nativeClipboard := isWaylandView(app.WaylandViewEvent{})
	if !nativeClipboard {
		t.Fatal("isWaylandView(WaylandViewEvent) = false, want true")
	}
	u.copyURL.Click()
	u.layoutFrame(gtx, nativeClipboard)
	router.Frame(gtx.Ops)

	mime, data, ok := router.WriteClipboard()
	if !ok || mime != "application/text" || string(data) != url || !router.ClipboardSensitive() {
		t.Errorf("Copy URL (Danny Ocean) = mime %q, text %q, wrote %t, sensitive %t; want application/text, %q, true, true",
			mime, data, ok, router.ClipboardSensitive(), url)
	}
	if u.state.ErrorMessage != "" {
		t.Errorf("Copy URL (Danny Ocean) error message = %q, want empty", u.state.ErrorMessage)
	}
	if fallback.content != "" {
		t.Errorf("Copy URL (Danny Ocean) wrote %q to the fallback, want no fallback write", fallback.content)
	}
	if u.clipboardWriter != fallback {
		t.Errorf("layoutFrame(Wayland) left clipboard writer %T, want the original writer", u.clipboardWriter)
	}

	gtx.Reset()
	u.layoutFrame(gtx, nativeClipboard)
	router.Frame(gtx.Ops)
	if _, _, ok := router.WriteClipboard(); ok {
		t.Error("layoutFrame(Wayland) without another Copy URL click produced a write, want no replay")
	}
}

func TestLinuxX11DoesNotUseWaylandFrameClipboard(t *testing.T) {
	if isWaylandView(app.X11ViewEvent{}) {
		t.Error("isWaylandView(X11ViewEvent) = true, want false to avoid also writing to PRIMARY")
	}
}
