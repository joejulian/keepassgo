package appui

import (
	"testing"

	"gioui.org/io/key"
	"gioui.org/widget"
	"git.julianfamily.org/keepassgo/internal/session"
)

func TestCaseSensitiveURLFieldsRequestURIKeyboard(t *testing.T) {
	u := newUIWithState("phone", &session.Manager{}, statePaths{})
	check := func(fields map[string]*widget.Editor) {
		t.Helper()
		for name, field := range fields {
			if field.InputHint != key.HintURL || !field.SingleLine {
				t.Errorf("%s hint and mode = %v, single-line %t; want URI and single-line", name, field.InputHint, field.SingleLine)
			}
		}
	}
	check(map[string]*widget.Editor{
		"remote base URL":  &u.remoteBaseURL,
		"remote path":      &u.remotePath,
		"sync base URL":    &u.syncRemoteBaseURL,
		"sync remote path": &u.syncRemotePath,
		"entry URL":        &u.entryURL,
	})
	u.rotateEntryEditors()
	check(map[string]*widget.Editor{"entry URL after editor rotation": &u.entryURL})
}
