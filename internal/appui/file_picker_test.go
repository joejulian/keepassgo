package appui

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"gioui.org/x/explorer"
)

func TestDesktopPickerFallbackStopsAtCancellation(t *testing.T) {
	failed := errors.New("picker could not start")
	for _, tc := range []struct {
		name            string
		dialogErrors    []error
		wantErrors      []error
		wantInvocations []string
	}{
		{"first dialog canceled", []error{explorer.ErrUserDecline}, []error{explorer.ErrUserDecline}, []string{"kdialog"}},
		{"fallback canceled", []error{exec.ErrNotFound, explorer.ErrUserDecline}, []error{explorer.ErrUserDecline}, []string{"kdialog", "zenity"}},
		{"installed dialog failed", []error{failed, exec.ErrNotFound}, []error{failed}, []string{"kdialog", "zenity"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var invoked []string
			_, err := pickExistingFileWith(func(name string, _ ...string) (string, error) {
				if len(invoked) >= len(tc.dialogErrors) {
					t.Fatalf("unexpected picker invocation: %s", name)
				}
				invoked = append(invoked, name)
				return "", tc.dialogErrors[len(invoked)-1]
			})
			for _, want := range tc.wantErrors {
				if !errors.Is(err, want) {
					t.Errorf("picker error = %v, want %v", err, want)
				}
			}
			if !slices.Equal(invoked, tc.wantInvocations) {
				t.Errorf("picker invocations = %v, want %v", invoked, tc.wantInvocations)
			}
		})
	}
}

func TestDesktopPickerDistinguishesCancelFromFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX picker fixture")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	picker := filepath.Join(dir, "zenity")
	for _, tc := range []struct {
		script string
		cancel bool
	}{
		{"exit 1", true},
		{"printf 'MESA-EGL: warning: no DRI3 device\\n' >&2; exit 1", true},
		{"printf 'Gtk-Message: 01:21:31.471: GtkDialog mapped without a transient parent. This is discouraged.\\n' >&2; exit 1", true},
		{"printf 'cannot open display\\n' >&2; exit 1", false},
		{"exit 2", false},
	} {
		if err := os.WriteFile(picker, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := runFilePicker("zenity")
		if err == nil || errors.Is(err, explorer.ErrUserDecline) != tc.cancel {
			t.Errorf("picker fixture %q: error = %v; want canceled = %v", tc.script, err, tc.cancel)
		}
	}
}

func TestSynchronousFilePickerCancellationIsSilent(t *testing.T) {
	u := &ui{}
	u.runAction("choose vault path", func() error { return explorer.ErrUserDecline })
	if u.state.ErrorMessage != "" || u.state.StatusMessage != "" || u.loadingMessage != "" {
		t.Fatalf("cancel left error %q, status %q or loading %q", u.state.ErrorMessage, u.state.StatusMessage, u.loadingMessage)
	}
}
