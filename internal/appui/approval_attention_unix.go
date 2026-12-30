//go:build (linux && !android) || freebsd || openbsd

package appui

import "gioui.org/app"

func approvalAttentionForView(e app.ViewEvent) approvalAttentionKind {
	if !e.Valid() {
		return approvalAttentionNone
	}
	switch e.(type) {
	case app.X11ViewEvent:
		return approvalAttentionRaise
	case app.WaylandViewEvent:
		// The pinned Gio Wayland driver does not implement ActionRaise.
		return approvalAttentionNotify
	default:
		return approvalAttentionNone
	}
}
