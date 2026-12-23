//go:build !linux || android

package appui

import "gioui.org/app"

type frameClipboardWindow struct{}

func (*frameClipboardWindow) updateView(app.ViewEvent) {}
func (*frameClipboardWindow) updateFocus(bool)         {}
func (frameClipboardWindow) mode() frameClipboardMode  { return clipboardExisting }
