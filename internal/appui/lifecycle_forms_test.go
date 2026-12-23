package appui

import (
	"fmt"
	"image"
	"strings"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/x/explorer"
	"git.julianfamily.org/keepassgo/internal/session"
)

func TestCanceledAndroidPickerDoesNotReportCompletion(t *testing.T) {
	for _, label := range []string{"choose vault file", "choose sync file", "import shared vault"} {
		t.Run(label, func(t *testing.T) {
			u := newUIWithState("phone", &session.Manager{}, statePaths{})
			u.setSelectedVaultPath("/Bellagio/crew.kdbx")
			u.masterPassword.SetText("Ocean")
			master := u.masterPassword
			u.syncLocalPath.SetText("/Bellagio/other-crew.kdbx")
			u.runBackgroundAction(label, func() (func() error, error) {
				return nil, fmt.Errorf("choose document: %w", explorer.ErrUserDecline)
			})
			u.applyBackgroundResult(waitForBackgroundResult(t, u))
			if u.loadingMessage != "" || u.state.StatusMessage != "" || u.state.ErrorMessage != "" {
				t.Errorf("cancel left loading=%q, status=%q, error=%q", u.loadingMessage, u.state.StatusMessage, u.state.ErrorMessage)
			}
			if u.masterPassword != master || u.masterPassword.Len() == 0 {
				t.Error("cancel retired an unchanged target's draft")
			}
			if u.vaultPath.Text() != "/Bellagio/crew.kdbx" || u.syncLocalPath.Text() != "/Bellagio/other-crew.kdbx" {
				t.Error("cancel changed an existing vault or sync selection")
			}
		})
	}
}

func TestFreshStartupTypesIntoVaultPathWithoutClick(t *testing.T) {
	var router input.Router
	u := newUIWithState("desktop", &session.Manager{}, statePaths{})
	u.invalidate = func() {}
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(1180, 760)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Source:      router.Source(),
	}
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}

	frame()
	router.Queue(key.FocusEvent{Focus: true})
	const path = "/tmp/bellagio.kdbx"
	for i, r := range path {
		router.Queue(key.EditEvent{Range: key.Range{Start: i, End: i}, Text: string(r)})
		frame()
		frame() // Allow conditional layout to react before typing the next rune.
	}
	if got := u.vaultPath.Text(); got != path {
		t.Errorf("incrementally typed vault path = %q; want %q", got, path)
	}
	if !u.showLocalVaultChooser() {
		t.Error("typing text in the path editor hid the chooser")
	}

	// An explicit focus move, followed by window reactivation, must not
	// reapply startup focus.
	router.Source().Execute(key.FocusCmd{Tag: u.masterPassword})
	frame()
	router.Queue(key.FocusEvent{Focus: false}, key.FocusEvent{Focus: true})
	router.Queue(key.EditEvent{Text: "Ocean"})
	frame()
	if got := u.masterPassword.Text(); got != "Ocean" {
		t.Errorf("lifecycle editor text after moving focus and reactivating = %q, want Ocean", got)
	}
}

func TestLocalVaultOpenGuidanceMatchesPlatformPicker(t *testing.T) {
	for _, tc := range []struct {
		goos   string
		picker bool
		want   string
	}{
		{goos: "android", picker: true, want: "pick a .kdbx file"},
		{goos: "android", picker: false, want: "enter a .kdbx path"},
		{goos: "linux", picker: true, want: "enter a .kdbx path"},
	} {
		msg := localVaultOpenMessage(tc.goos, tc.picker)
		if !strings.Contains(msg, tc.want) {
			t.Errorf("open guidance for %s, picker=%t = %q; want %q", tc.goos, tc.picker, msg, tc.want)
		}
	}
}

func TestLabeledMultilineEditorUsesBoundedViewport(t *testing.T) {
	u := newUIWithSession("phone", &session.Manager{})
	editor := widget.Editor{SingleLine: false}
	editor.SetText(strings.Repeat("A long note line that should remain reachable.\n", 40))

	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Constraints{Max: image.Pt(360, 1_000_000)},
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	dims := labeledMultilineEditorWithRealFocus(
		u,
		u.theme,
		u.accessibilityPrefs,
		"Notes",
		&editor,
		false,
		false,
		unit.Dp(108),
	)(gtx)

	if dims.Size.Y > 180 {
		t.Fatalf("multiline editor height = %d, want bounded notes viewport", dims.Size.Y)
	}
}
