package platform

import (
	"errors"
	"slices"
	"testing"

	"gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"

	appclipboard "git.julianfamily.org/keepassgo/internal/clipboard"
)

func TestNewPlatformClipboardWriterUsesCommandWriterOnAndroid(t *testing.T) {
	t.Parallel()

	writer := NewClipboardWriter("android", nil)
	if _, ok := writer.(*clipboardCommandWriter); !ok {
		t.Fatalf("NewClipboardWriter(android) = %T, want *clipboardCommandWriter", writer)
	}
}

func TestNewPlatformClipboardWriterUsesSystemClipboardOffAndroid(t *testing.T) {
	t.Parallel()

	for _, goos := range []string{"linux", "windows", "darwin"} {
		if writer := NewClipboardWriter(goos, nil); writer != nil {
			t.Errorf("NewClipboardWriter(%s) = %T, want nil for the system clipboard", goos, writer)
		}
	}
}

func TestFrameClipboardWriterRejectsDisabledSource(t *testing.T) {
	t.Parallel()

	var router input.Router
	writer := NewFrameClipboardWriter(router.Source().Disabled())
	if err := writer.WriteText("Bellagio blueprint"); !errors.Is(err, appclipboard.ErrWriteFailed) {
		t.Errorf("WriteText(Bellagio blueprint) with disabled source = %v, want %v", err, appclipboard.ErrWriteFailed)
	}
	var frame op.Ops
	router.Frame(&frame)
	if _, _, ok := router.WriteClipboard(); ok {
		t.Error("WriteClipboard() after disabled-source write reports data, want no write")
	}
}

func TestFrameClipboardWriterRevokesDeferredWrite(t *testing.T) {
	t.Parallel()

	var router input.Router
	var ops op.Ops
	source := router.Source()
	tag := new(int)
	event.Op(&ops, tag)
	router.Frame(&ops)
	// Exhaust this handler's events. Changing its focus now makes Gio
	// defer that command and subsequent commands until Router.Frame.
	for {
		if _, ok := source.Event(key.FocusFilter{Target: tag}); !ok {
			break
		}
	}
	source.Execute(key.FocusCmd{Tag: tag})
	if source.Focused(tag) {
		t.Fatal("Focused(Bellagio handler) before Router.Frame = true, want false while commands are deferred")
	}

	writer := NewFrameClipboardWriter(source)
	if err := writer.WriteText("Bellagio blueprint"); !errors.Is(err, appclipboard.ErrWriteFailed) {
		t.Errorf("WriteText(Bellagio blueprint) while commands are deferred = %v, want %v", err, appclipboard.ErrWriteFailed)
	}
	router.Frame(&ops)
	if !source.Focused(tag) {
		t.Error("Focused(Bellagio handler) after Router.Frame = false, want true")
	}
	if _, _, ok := router.WriteClipboard(); ok {
		t.Error("WriteClipboard() after rejected deferred command reports data, want no write (not even empty data)")
	}

	// A fresh request can submit after deferral clears; nothing is retried.
	writer = NewFrameClipboardWriter(source)
	if err := writer.WriteText("Mirage blueprint"); err != nil {
		t.Errorf("WriteText(Mirage blueprint) in fresh frame = %v, want nil", err)
	}
	router.Frame(&ops)
	if _, data, ok := router.WriteClipboard(); !ok || string(data) != "Mirage blueprint" {
		t.Errorf("WriteClipboard() after fresh request = %q, wrote %t; want Mirage blueprint, true", data, ok)
	}
}

func TestClipboardCommandWriterDrainsQueuedWrites(t *testing.T) {
	t.Parallel()

	writer := &clipboardCommandWriter{}
	if err := writer.WriteText("username"); err != nil {
		t.Fatalf("WriteText(username) error = %v", err)
	}
	if err := writer.WriteText("password"); err != nil {
		t.Fatalf("WriteText(password) error = %v", err)
	}

	if got := writer.drain(); !slices.Equal(got, []string{"username", "password"}) {
		t.Fatalf("drain() = %v, want [username password]", got)
	}
	if got := writer.drain(); got != nil {
		t.Fatalf("drain() after flush = %v, want nil", got)
	}
}

func TestAndroidClipboardWriteUsesSensitiveMetadata(t *testing.T) {
	const value = "first line\nsecond line"
	var router input.Router
	writer := NewClipboardWriter("android", nil)
	if err := writer.WriteText(value); err != nil {
		t.Fatalf("WriteText(synthetic Notes) error = %v, want nil", err)
	}
	var frame op.Ops
	ProcessClipboardWrites(layout.Context{Ops: &frame, Source: router.Source()}, writer)
	router.Frame(&frame)
	mime, data, ok := router.WriteClipboard()
	if !ok || mime != "application/text" || string(data) != value {
		t.Errorf("clipboard write = (%q, %q, %t), want application/text with exact synthetic Notes", mime, data, ok)
	}
	if !router.ClipboardSensitive() {
		t.Error("Android clipboard write lacks sensitive metadata")
	}
}
