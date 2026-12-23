package appui

import (
	"gioui.org/io/key"
	"gioui.org/widget"
)

func newVaultCredentialEditor(goos string, maxLen int) widget.Editor {
	editor := widget.Editor{
		SingleLine: true,
		Sensitive:  true,
		// Use the Android editor to apply each operation to its live
		// selection rather than editing from a previously published range.
		OrderedIME: goos == "android",
		InputHint:  key.HintPassword,
		MaxLen:     maxLen,
	}
	if maxLen != 0 {
		editor.Mask = '•'
	}
	return editor
}
