//go:build !linux || android

package appui

import "gioui.org/app"

func isWaylandView(app.ViewEvent) bool { return false }
