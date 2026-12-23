//go:build linux && !android

package appui

import "gioui.org/app"

func isWaylandView(view app.ViewEvent) bool {
	// Check the actual backend, not the session environment. The Gio X11
	// driver also claims PRIMARY, unlike our existing X11 clipboard writer.
	_, ok := view.(app.WaylandViewEvent)
	return ok
}
