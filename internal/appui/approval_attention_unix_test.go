//go:build (linux && !android) || freebsd || openbsd

package appui

import (
	"testing"
	"unsafe"

	"gioui.org/app"
)

func TestApprovalAttentionUsesActualGioView(t *testing.T) {
	// Deliberately contradictory session metadata: a Wayland login can run X11
	// windows, and the environment is not how we identify the Gio driver.
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	for _, tt := range []struct {
		view app.ViewEvent
		want approvalAttentionKind
	}{
		{view: app.X11ViewEvent{Window: 1}, want: approvalAttentionRaise},
		{view: app.WaylandViewEvent{Surface: unsafe.Pointer(new(byte))}, want: approvalAttentionNotify},
		{view: app.X11ViewEvent{}, want: approvalAttentionNone},
		{view: app.WaylandViewEvent{}, want: approvalAttentionNone},
	} {
		if got := approvalAttentionForView(tt.view); got != tt.want {
			t.Errorf("approvalAttentionForView(%#v) = %v, want %v", tt.view, got, tt.want)
		}
	}
}
