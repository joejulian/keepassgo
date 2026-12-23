package appui

import (
	"image"
	"slices"
	"strings"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/op"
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
		gtx.Ops.Reset()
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
		if got := shape(&u.masterPassword); !slices.Equal(got, want) {
			t.Errorf("master password glyph bounds after %s = %v, want %v", stage, got, want)
		}
	}
	assertPrivate := func(stage string) {
		t.Helper()
		if !gtx.Focused(&u.masterPassword) {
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
	router.Source().Execute(key.FocusCmd{Tag: &u.masterPassword})
	frame()
	if !gtx.Focused(&u.masterPassword) {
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
	ed := &u.masterPassword
	if ed.Mask != '•' || !ed.Sensitive || !ed.SingleLine || !ed.Submit || ed.InputHint != key.HintPassword {
		t.Errorf("masterPasswordField with zero editor: mask %q, sensitive %t, single line %t, submit %t, hint %v; want bullet, true, true, true, password",
			ed.Mask, ed.Sensitive, ed.SingleLine, ed.Submit, ed.InputHint)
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
			if !gtx.Focused(&u.masterPassword) {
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
