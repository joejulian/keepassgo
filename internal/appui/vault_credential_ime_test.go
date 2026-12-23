package appui

import (
	"image"
	"strings"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/op"
	"git.julianfamily.org/keepassgo/internal/vault"
)

func TestVaultCredentialOrderedInputAndRedaction(t *testing.T) {
	u := newUIWithModel("phone", vault.Model{})
	u.masterPassword = newVaultCredentialEditor("android", 0)
	var router input.Router
	gtx := entrySwitchContext(u, image.Pt(460, 920))
	gtx.Source = router.Source()
	frame := func() {
		gtx.Ops = new(op.Ops)
		u.masterPasswordField(gtx, "fixture only")
		router.Frame(gtx.Ops)
	}
	u.requestMasterPassFocus = true
	frame()
	frame()
	for _, r := range "desk" {
		router.Queue(key.IMEEvent{Kind: key.IMECompose, Text: string(r), Cursor: 1, Commit: true})
	}
	frame()
	if u.masterPassword.Text() != "desk" {
		t.Fatal("ordered native input did not reach the initially focused password field")
	}
	for _, reveal := range []bool{false, true} {
		u.showPassword = reveal
		frame()
		state := router.EditorState()
		if !state.OrderedIME || !state.NoSurroundingText || state.Snippet.Text != "" || state.UTF16Widths != strings.Repeat("1", 4) {
			t.Fatalf("native password state lost editor ordering or privacy (reveal = %t)", reveal)
		}
	}
	for _, platform := range []string{"linux", "windows"} {
		if editor := newVaultCredentialEditor(platform, 3); editor.OrderedIME || !editor.Sensitive || editor.MaxLen != 3 || editor.Mask == 0 {
			t.Errorf("%s Quick Unlock credential editor changed keyboard routing or protection", platform)
		}
	}
}
