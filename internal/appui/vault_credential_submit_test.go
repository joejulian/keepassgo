package appui

import (
	"image"
	"testing"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/op"
)

func TestVaultPasswordSubmitsScopedAndroidReturn(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  key.Name
	}{
		{name: "IME action", key: key.NameReturn},
		{name: "keypad enter", key: key.NameEnter},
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
			router.Queue(input.EditorKeyEvent{Event: key.Event{Name: tc.key, State: key.Press}})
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
