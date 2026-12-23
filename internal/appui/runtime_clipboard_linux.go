//go:build linux && !android

package appui

import "gioui.org/app"

type frameClipboardWindow struct {
	wayland app.WaylandViewEvent
	focused bool
	x11     bool
}

func (w *frameClipboardWindow) updateView(view app.ViewEvent) {
	switch view := view.(type) {
	case app.WaylandViewEvent:
		if view != w.wayland {
			w.focused = false
		}
		w.wayland, w.x11 = view, false
	case app.X11ViewEvent:
		// Gio's X11 clipboard also claims PRIMARY. Keep our existing writer.
		*w = frameClipboardWindow{x11: view.Valid()}
	default:
		*w = frameClipboardWindow{}
	}
}

func (w *frameClipboardWindow) updateFocus(focused bool) {
	// Gio's Wayland driver updates Config.Focused on keyboard enter/leave.
	// Source.Enabled and widget focus do not report native window focus.
	w.focused = focused && w.liveWaylandView()
}

func (w frameClipboardWindow) mode() frameClipboardMode {
	switch {
	case w.x11:
		return clipboardExisting
	case w.liveWaylandView() && w.focused:
		return clipboardWayland
	default:
		// No fallback before the backend is known or after Wayland loses
		// focus or its native view.
		return clipboardUnavailable
	}
}

func (w frameClipboardWindow) liveWaylandView() bool {
	return w.wayland.Display != nil && w.wayland.Surface != nil
}
