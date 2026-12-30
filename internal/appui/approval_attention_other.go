//go:build (!linux && !freebsd && !openbsd) || android

package appui

import (
	"runtime"

	"gioui.org/app"
)

func approvalAttentionForView(e app.ViewEvent) approvalAttentionKind {
	if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && e.Valid() {
		return approvalAttentionRaise
	}
	return approvalAttentionNone
}
