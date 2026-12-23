package appui

import (
	"image"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"git.julianfamily.org/keepassgo/internal/session"
)

func TestMasterPasswordShapeAndPrivacyAcrossEarlyInput(t *testing.T) {
	const dummy = "Bellagio"
	u := newUIWithState("phone", &session.Manager{}, statePaths{})
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(480, 920))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}

	// Regions use the same shaped glyph index that the editor paints. Compare
	// per-rune bounds so an incorrect cached shape cannot pass on Mask alone.
	shape := func(editor *widget.Editor) []image.Rectangle {
		var bounds []image.Rectangle
		for i := range len(dummy) {
			for _, region := range editor.Regions(i, i+1, nil) {
				bounds = append(bounds, region.Bounds)
			}
		}
		return bounds
	}
	reference := func(visualText string) []image.Rectangle {
		editor := widget.Editor{SingleLine: true}
		editor.SetText(visualText)
		ref := entrySwitchContext(u, image.Pt(320, 80))
		material.Editor(u.theme, &editor, "Master Password").Layout(ref)
		return shape(&editor)
	}
	masked, clear := reference(strings.Repeat("•", len(dummy))), reference(dummy)
	if len(masked) != len(dummy) || len(clear) != len(dummy) || slices.Equal(masked, clear) {
		t.Fatalf("master password reference shapes must differ and cover every rune: masked %v, clear %v", masked, clear)
	}
	assertShape := func(stage string, want []image.Rectangle) {
		t.Helper()
		if got := shape(u.masterPassword); !slices.Equal(got, want) {
			t.Errorf("master password glyph bounds after %s = %v, want %v", stage, got, want)
		}
	}
	assertPrivate := func(stage string) {
		t.Helper()
		if !gtx.Focused(u.masterPassword) {
			t.Fatalf("master password focus before %s = false, want true", stage)
		}
		u.masterPassword.SetCaret(len(dummy), 0)
		router.Queue(key.SnippetEvent{Start: 0, End: len(dummy)},
			key.Event{Name: "C", Modifiers: key.ModShortcut, State: key.Press},
			key.Event{Name: "X", Modifiers: key.ModShortcut, State: key.Press})
		frame()
		state := router.EditorState()
		if empty := state.Snippet == (key.Snippet{}); !state.NoSurroundingText || !empty {
			t.Errorf("IME after %s: private = %t, empty snippet = %t; want both true", stage, state.NoSurroundingText, empty)
		}
		if _, _, wrote := router.WriteClipboard(); wrote {
			t.Errorf("clipboard write after %s = true, want false", stage)
		}
		if u.masterPassword.Text() != dummy {
			t.Errorf("master password intact after %s = false, want true", stage)
		}
	}
	typeDummy := func() {
		for i := range len(dummy) {
			router.Queue(key.EditEvent{Range: key.Range{Start: i, End: i}, Text: dummy[i : i+1]})
			frame()
		}
	}

	if u.masterPassword.Mask != '•' || !u.masterPassword.Sensitive {
		t.Error("constructed master password editor was not masked and sensitive before its first frame")
	}
	frame()
	router.Source().Execute(key.FocusCmd{Tag: u.masterPassword})
	frame()
	if !gtx.Focused(u.masterPassword) {
		t.Fatal("master password editor did not receive focus")
	}
	typeDummy()
	assertShape("typing before layout with no reveal", masked)
	assertPrivate("masked copy, cut, and snippet requests")

	u.toggleMasterPassword.Click()
	frame()
	assertShape("explicit reveal", clear)
	assertPrivate("revealed copy, cut, and snippet requests")
	u.toggleMasterPassword.Click()
	frame()
	assertShape("hide without changing the text", masked)

	u.toggleMasterPassword.Click()
	frame()
	u.resetPasswordPeek()
	frame()
	assertShape("resetting reveal without changing the text", masked)

	u.toggleMasterPassword.Click()
	frame()
	u.clearMasterPassword()
	u.requestMasterPassFocus = true
	if u.masterPassword.Len() != 0 || u.masterPassword.Mask != '•' {
		t.Error("clearing a revealed master password did not empty and re-mask it before the next frame")
	}
	frame()
	typeDummy()
	assertShape("typing after clearing a revealed password", masked)
}

func TestMasterPasswordFieldInitializesZeroEditor(t *testing.T) {
	u := &ui{theme: material.NewTheme()}
	gtx := entrySwitchContext(u, image.Pt(320, 160))
	u.masterPasswordField(gtx, "")
	ed := u.masterPassword
	if ed.Mask != '•' || !ed.Sensitive || !ed.SingleLine || !ed.Submit || ed.InputHint != key.HintPassword {
		t.Errorf("masterPasswordField with zero editor: mask %q, sensitive %t, single line %t, submit %t, hint %v; want bullet, true, true, true, password",
			ed.Mask, ed.Sensitive, ed.SingleLine, ed.Submit, ed.InputHint)
	}
}

func TestVaultPasswordSubmitUsesFirstAcceptedText(t *testing.T) {
	u, manager, _ := newMobileSessionTestUI(t)
	if err := u.lockAction(); err != nil {
		t.Fatal("fixture did not lock")
	}
	const correct = "danny-ocean-bellagio"
	old := u.masterPassword
	old.SetText(correct)
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(480, 920))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}
	frame()
	frame()
	if !gtx.Focused(old) {
		t.Fatal("master password editor did not receive focus")
	}
	enter := input.EditorKeyEvent{Event: key.Event{Name: key.NameReturn, State: key.Press}}
	router.Queue(enter, key.EditEvent{Range: key.Range{End: len(correct)}, Text: "Rusty"}, enter,
		key.Event{Name: key.NameReturn, State: key.Press})
	frame()
	if u.backgroundActionSerial != 1 || u.masterPassword == old || u.masterPassword.Len() != 0 {
		t.Fatal("credential submission did not dispatch once and retire its editor")
	}
	u.applyBackgroundResult(waitForBackgroundResult(t, u))
	if manager.IsLocked() {
		t.Fatal("the later edit displaced the accepted password")
	}
}

func TestChangingRecentTargetRetiresDraftAndRejectsStaleInput(t *testing.T) {
	u := newUIWithState("desktop", &session.Manager{}, statePaths{})
	u.selectLocalLifecycleTarget("/Bellagio/Ocean.kdbx")
	old := u.masterPassword
	old.SetText("Ocean")
	u.selectLocalLifecycleTarget("/Bellagio/Ocean.kdbx")
	if u.masterPassword != old || u.masterPassword.Len() == 0 {
		t.Fatal("same-target selection discarded the draft")
	}
	u.recentVaults = []string{"/Mirage/Rusty.kdbx"}
	u.recentVaultClicks = make([]widget.Clickable, 1)
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(1180, 760))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}
	frame()
	frame()
	if !gtx.Focused(old) {
		t.Fatal("old master password editor did not receive focus")
	}
	u.recentVaultClicks[0].Click()
	u.toggleMasterPassword.Click()
	u.openVault.Click()
	router.Queue(key.EditEvent{Text: "Linus"})
	frame()
	frame()
	if u.showMasterPassword || u.backgroundActionSerial != 0 {
		t.Fatal("queued reveal or open action crossed the target boundary")
	}
	if u.masterPassword == old || !gtx.Focused(u.masterPassword) || u.masterPassword.Len() != 0 {
		t.Fatal("changing the target did not isolate the fresh, focused editor from stale IME text")
	}
	router.Queue(key.Event{Name: "Z", State: key.Press, Modifiers: key.ModShortcut})
	frame()
	if u.masterPassword.Len() != 0 {
		t.Fatal("undo restored the previous target's password")
	}
}

func TestRecentVaultSelectionWinsOverQueuedPathInput(t *testing.T) {
	const recent = "/Mirage/Rusty.kdbx"
	u := newUIWithState("desktop", &session.Manager{}, statePaths{})
	u.recentVaults = []string{recent}
	router, frame := vaultCredentialTestFrame(u)
	frame()
	router.Source().Execute(key.FocusCmd{Tag: &u.vaultPath})
	frame()
	if !router.Source().Focused(&u.vaultPath) {
		t.Fatal("vault path editor did not receive focus before the edit")
	}
	u.masterPassword.SetText("Ocean")
	router.Queue(key.EditEvent{Text: "/Bellagio/Ocean.kdbx"}, key.Event{Name: key.NameReturn, State: key.Press})
	u.recentVaultClicks[0].Click()
	frame()
	frame()
	if got := u.vaultPath.Text(); got != recent || !u.hasSelectedVaultPath() {
		t.Errorf("recent click with a queued path edit: path = %q, selected = %t; want %q and selected", got, u.hasSelectedVaultPath(), recent)
	}
	if u.masterPassword.Len() != 0 || u.backgroundActionSerial != 0 {
		t.Errorf("recent click with a queued Return: draft length = %d, submissions = %d; want both zero", u.masterPassword.Len(), u.backgroundActionSerial)
	}
}

func TestDesktopRemoteModeOpenButtonMatchesPasswordReturn(t *testing.T) {
	for _, tc := range []struct {
		name, typedPath, want string
	}{
		{name: "editable local path", typedPath: filepath.Join(t.TempDir(), "Ocean.kdbx"), want: "open vault"},
		{name: "remote-only selection", want: "open remote vault"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, button := range []bool{false, true} {
				u := newUIWithState("desktop", &session.Manager{}, statePaths{})
				// Malformed on purpose; dispatch the remote action without any HTTP request.
				u.selectRecentRemoteTarget(recentRemoteRecord{BaseURL: "://Mirage", Path: "Rusty.kdbx"})
				if tc.typedPath != "" {
					u.selectedRemoteConnection = false
				}
				router, frame := vaultCredentialTestFrame(u)
				frame()
				if tc.typedPath != "" {
					router.Source().Execute(key.FocusCmd{Tag: &u.vaultPath})
					frame()
					u.masterPassword.SetText("Rusty")
					old := u.masterPassword
					router.Queue(key.EditEvent{Text: tc.typedPath})
					frame()
					if u.vaultPath.Text() != tc.typedPath || !u.hasSelectedLifecycleTarget() || u.masterPassword == old {
						t.Fatal("typing into the visible remote-mode path did not select a new authentication target")
					}
				}
				u.masterPassword.SetText("Ocean")
				router.Source().Execute(key.FocusCmd{Tag: u.masterPassword})
				frame()
				if button {
					u.openVault.Click()
				} else {
					router.Queue(input.EditorKeyEvent{Event: key.Event{Name: key.NameReturn, State: key.Press}})
				}
				frame()
				if got := u.loadingActionLabel; got != tc.want || u.backgroundActionSerial != 1 {
					t.Fatalf("remote-mode open (button=%t): action = %q, count = %d; want %q once", button, got, u.backgroundActionSerial, tc.want)
				}
				u.applyBackgroundResult(waitForBackgroundResult(t, u))
				if !u.canRetryLifecycleOpen() {
					t.Fatalf("remote-mode open failure (button=%t): Retry unavailable, want available", button)
				}
				u.masterPassword.SetText("Ocean")
				u.retryLifecycleOpen.Click()
				frame()
				if got := u.loadingActionLabel; got != tc.want || u.backgroundActionSerial != 2 {
					t.Fatalf("Retry after remote-mode open (button=%t): action = %q, count = %d; want %q as second attempt", button, got, u.backgroundActionSerial, tc.want)
				}
				u.applyBackgroundResult(waitForBackgroundResult(t, u))
			}
		})
	}
}

func TestMasterPasswordRevealPressDoesNotCrossTargetChange(t *testing.T) {
	u := newUIWithState("desktop", &session.Manager{}, statePaths{})
	u.selectLocalLifecycleTarget("/Bellagio/Ocean.kdbx")
	u.masterPassword.SetText("Ocean")
	u.recentVaults = []string{"/Mirage/Rusty.kdbx"}
	u.recentVaultClicks = make([]widget.Clickable, 1)
	router, frame := vaultCredentialTestFrame(u)
	frame()
	pos := revealButtonCenter(t, router)
	press := pointer.Event{Kind: pointer.Press, Source: pointer.Touch, Position: pos}
	release := pointer.Event{Kind: pointer.Release, Source: pointer.Touch, Position: pos}
	router.Queue(press)
	frame()
	if !u.toggleMasterPassword.Pressed() {
		t.Fatal("pointer down did not reach the old Reveal button")
	}
	u.recentVaultClicks[0].Click()
	frame()
	u.masterPassword.SetText("Rusty")
	router.Queue(release)
	frame()
	if u.showMasterPassword || u.masterPassword.Mask != '•' {
		t.Error("releasing the old Reveal press exposed the new target's draft, want masked")
	}
	pos = revealButtonCenter(t, router)
	press.Position, release.Position = pos, pos
	router.Queue(press, release)
	frame()
	if !u.showMasterPassword || u.masterPassword.Mask != 0 {
		t.Error("a fresh Reveal press did not reveal the current draft")
	}
}

func revealButtonCenter(t *testing.T, router *input.Router) f32.Point {
	t.Helper()
	for _, node := range router.AppendSemantics(nil) {
		if node.Desc.Description == "Show master password" {
			center := node.Desc.Bounds.Min.Add(node.Desc.Bounds.Size().Div(2))
			return f32.Pt(float32(center.X), float32(center.Y))
		}
	}
	t.Fatal("Show master password button is not in the current frame")
	return f32.Point{}
}

func vaultCredentialTestFrame(u *ui) (*input.Router, func()) {
	router := new(input.Router)
	gtx := entrySwitchContext(u, image.Pt(1180, 900))
	gtx.Source = router.Source()
	return router, func() {
		gtx.Reset()
		viewport := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
		semantic.DescriptionOp("Bellagio vault credentials").Add(gtx.Ops)
		u.layout(gtx)
		viewport.Pop()
		router.Frame(gtx.Ops)
	}
}

func assertVaultCredentialEditorsRetired(t *testing.T, u *ui, master, suffix *widget.Editor) {
	t.Helper()
	if u.masterPassword == master || u.quickUnlockSuffix == suffix ||
		u.masterPassword.Len() != 0 || u.quickUnlockSuffix.Len() != 0 {
		t.Error("credential retirement did not replace both editor tags with empty editors")
	}
}

func TestRecentRemoteRetiresOnlyOnTargetChange(t *testing.T) {
	u := newUIWithState("desktop", &session.Manager{}, statePaths{})
	record := recentRemoteRecord{BaseURL: "https://bellagio.example.invalid", Path: "Ocean.kdbx"}
	u.selectRecentRemoteTarget(record)
	u.masterPassword.SetText("Ocean")
	u.quickUnlockSuffix.SetText("gio")
	master, suffix := u.masterPassword, u.quickUnlockSuffix
	u.selectRecentRemoteTarget(record)
	if u.masterPassword != master || u.quickUnlockSuffix != suffix || u.masterPassword.Len() == 0 {
		t.Fatal("same remote target did not retain its credential draft")
	}
	record.Path = "Rusty.kdbx"
	u.selectRecentRemoteTarget(record)
	assertVaultCredentialEditorsRetired(t, u, master, suffix)
}

func TestTypedKeyFileChangeRetiresVaultDraft(t *testing.T) {
	u := newUIWithState("desktop", &session.Manager{}, statePaths{})
	u.selectLocalLifecycleTarget("/Bellagio/Ocean.kdbx")
	u.masterPassword.SetText("Ocean")
	master, suffix := u.masterPassword, u.quickUnlockSuffix
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(1180, 760))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Reset()
		u.layout(gtx)
		router.Frame(gtx.Ops)
	}
	frame()
	gtx.Execute(key.FocusCmd{Tag: &u.keyFilePath})
	frame()
	router.Queue(key.EditEvent{Text: "/Bellagio/Rusty.key"})
	frame()
	if u.keyFilePath.Text() != "/Bellagio/Rusty.key" {
		t.Fatal("key-file editor did not receive the test edit")
	}
	assertVaultCredentialEditorsRetired(t, u, master, suffix)
}

func TestKeyFileEditRejectsReadyLockedUnlockResult(t *testing.T) {
	const keyFile = "/Bellagio/Rusty.key"
	for _, tc := range []struct {
		name, password string
		wantErr        bool
	}{
		{name: "prepared success", password: "danny-ocean-bellagio"},
		{name: "prepared failure", password: "rusty-ryan-mirage", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, manager, _ := newMobileSessionTestUI(t)
			if err := u.lockAction(); err != nil {
				t.Fatalf("lock Bellagio fixture: %v", err)
			}
			router, frame := vaultCredentialTestFrame(u)
			frame()
			router.Source().Execute(key.FocusCmd{Tag: &u.keyFilePath})
			frame()
			if !router.Source().Focused(&u.keyFilePath) {
				t.Fatal("key-file editor did not receive focus before unlock")
			}
			u.startUnlockWithPassword(tc.password)
			result := waitForBackgroundResult(t, u)
			if gotErr := result.err != nil; gotErr != tc.wantErr {
				t.Fatalf("Bellagio unlock preparation produced error = %t, want %t", gotErr, tc.wantErr)
			}
			// Both are ready before the same frame. The edit must invalidate even
			// a result that could already have been applied.
			u.backgroundResults <- result
			router.Queue(key.EditEvent{Text: keyFile})
			frame()
			if got := u.keyFilePath.Text(); got != keyFile {
				t.Errorf("key-file edit with queued result: path = %q, want %q", got, keyFile)
			}
			if !manager.IsLocked() || u.activeBackgroundAction != 0 || u.loadingMessage != "" || len(u.backgroundResults) != 0 {
				t.Errorf("edited unlock: locked=%t, active=%d, loading=%q, queued=%d; want locked with no pending action",
					manager.IsLocked(), u.activeBackgroundAction, u.loadingMessage, len(u.backgroundResults))
			}
			if u.state.ErrorMessage != "" || u.state.StatusMessage != "" {
				t.Errorf("edited unlock: error=%q, status=%q; want neither from the obsolete result", u.state.ErrorMessage, u.state.StatusMessage)
			}
		})
	}
}

func TestVaultPasswordSubmitsScopedAndroidReturn(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  key.Name
		edit bool
	}{
		{name: "IME action", key: key.NameReturn},
		{name: "keypad enter", key: key.NameEnter},
		{name: "IME committed newline", edit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, manager, _ := newMobileSessionTestUI(t)
			if err := u.lockAction(); err != nil {
				t.Fatal("fixture did not lock")
			}
			u.masterPassword.SetText("danny-ocean-bellagio")
			var router input.Router
			gtx := entrySwitchContext(u, image.Pt(480, 920))
			gtx.Source = router.Source()
			frame := func() {
				gtx.Ops = new(op.Ops)
				u.layout(gtx)
				router.Frame(gtx.Ops)
			}
			frame()
			frame()
			if !gtx.Focused(u.masterPassword) {
				t.Fatal("test master password editor did not receive focus")
			}
			if tc.edit {
				router.Queue(key.EditEvent{Text: "\n"})
			} else {
				router.Queue(input.EditorKeyEvent{Event: key.Event{Name: tc.key, State: key.Press}})
			}
			frame()
			if u.loadingActionLabel != "unlock vault" || u.masterPassword.Text() != "" {
				t.Fatal("focused credential Enter did not dispatch exactly the full unlock")
			}
			if !manager.IsLocked() {
				t.Fatal("unlock changed the session outside the background completion")
			}
		})
	}
}
