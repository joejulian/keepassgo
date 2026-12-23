package platform

import (
	"io"
	"strings"
	"sync"

	gioclipboard "gioui.org/io/clipboard"
	"gioui.org/io/input"
	"gioui.org/layout"

	appclipboard "git.julianfamily.org/keepassgo/internal/clipboard"
)

type VaultSharer interface {
	ShareVault(path, title string) error
}

type clipboardCommandWriter struct {
	mu         sync.Mutex
	pending    []string
	invalidate func()
}

type frameClipboardWriter struct {
	source input.Source
}

// NewFrameClipboardWriter returns a writer for synchronous GUI actions in the
// current Gio frame. It must not be retained or used by background callers.
func NewFrameClipboardWriter(source input.Source) frameClipboardWriter {
	return frameClipboardWriter{source: source}
}

func (w frameClipboardWriter) WriteText(text string) error {
	if !w.source.Enabled() {
		return appclipboard.ErrWriteFailed
	}
	// Gio accepts the command but does not report compositor delivery.
	w.source.Execute(sensitiveClipboardCommand(text))
	return nil
}

func NewClipboardWriter(goos string, invalidate func()) appclipboard.Writer {
	if strings.EqualFold(goos, "android") {
		return &clipboardCommandWriter{invalidate: invalidate}
	}
	return nil
}

func ProcessClipboardWrites(gtx layout.Context, writer appclipboard.Writer) {
	commandWriter, ok := writer.(*clipboardCommandWriter)
	if !ok {
		return
	}
	commandWriter.Process(gtx)
}

func (w *clipboardCommandWriter) WriteText(text string) error {
	w.mu.Lock()
	w.pending = append(w.pending, text)
	w.mu.Unlock()
	if w.invalidate != nil {
		w.invalidate()
	}
	return nil
}

func (w *clipboardCommandWriter) Process(gtx layout.Context) {
	for _, text := range w.drain() {
		gtx.Execute(sensitiveClipboardCommand(text))
	}
}

func sensitiveClipboardCommand(text string) gioclipboard.WriteCmd {
	return gioclipboard.WriteCmd{
		Type:      "application/text",
		Data:      io.NopCloser(strings.NewReader(text)),
		Sensitive: true,
	}
}

func (w *clipboardCommandWriter) drain() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		return nil
	}
	pending := append([]string(nil), w.pending...)
	w.pending = nil
	return pending
}
