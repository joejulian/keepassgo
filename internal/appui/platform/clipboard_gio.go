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

type frameClipboardData struct {
	reader *strings.Reader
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
	data := &frameClipboardData{reader: strings.NewReader(text)}
	w.source.Execute(sensitiveClipboardCommand(data))
	// Gio can defer commands until Router.Frame. Its clipboard router reads
	// and closes Data synchronously when it executes a WriteCmd. Revoke any
	// unread data now: the deferred command must fail, not set an empty
	// selection or retain the secret for a later write.
	// A native-focused frame can still hit this when an editor pointer press
	// defers a FocusCmd ahead of an app shortcut. Supporting that case needs
	// a Gio clipboard submission that consumes Data synchronously without
	// flushing or reordering deferred input, and reports local acceptance
	// separately from compositor delivery.
	if data.reader != nil {
		data.reader = nil
		return appclipboard.ErrWriteFailed
	}
	// Consumption by Gio does not acknowledge compositor delivery.
	return nil
}

func (d *frameClipboardData) Read(p []byte) (int, error) {
	if d.reader == nil {
		return 0, io.ErrClosedPipe
	}
	return d.reader.Read(p)
}

func (d *frameClipboardData) Close() error {
	d.reader = nil
	return nil
}

// ClipboardWriteIsUnconfirmed reports whether a successful write only hands
// off the text to Gio or its queue, with no confirmation from the OS.
func ClipboardWriteIsUnconfirmed(writer appclipboard.Writer) bool {
	switch writer.(type) {
	case frameClipboardWriter, *clipboardCommandWriter:
		return true
	default:
		return false
	}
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
		gtx.Execute(sensitiveClipboardCommand(io.NopCloser(strings.NewReader(text))))
	}
}

func sensitiveClipboardCommand(data io.ReadCloser) gioclipboard.WriteCmd {
	return gioclipboard.WriteCmd{
		Type:      "application/text",
		Data:      data,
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
