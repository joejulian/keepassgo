package appui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"git.julianfamily.org/keepassgo/internal/vault"
)

// setKeyboardFocus previously only updated the cosmetic u.keyboardFocus
// highlight; real gioui keyboard focus (and therefore paste) kept following
// whatever editor was last actually focused. These tests check the request
// state setKeyboardFocus now drives, and that requestEditorFocusIfPending
// consumes it correctly once the matching editor has rendered.
func TestSetKeyboardFocusRequestsTheMatchingEditor(t *testing.T) {
	t.Parallel()

	u := newUIWithModel("desktop", vault.Model{
		Entries: []vault.Entry{{
			ID:       "vault-console",
			Title:    "Vault Console",
			Username: "dannyocean",
			Password: "bellagio-pass-1",
			Path:     []string{"Root"},
		}},
	})
	u.showEntriesSection()
	u.filter()
	u.state.SelectedEntryID = "vault-console"
	u.loadSelectedEntryIntoEditor()

	u.setKeyboardFocus(detailFocusID(detailFieldUsername))
	if u.pendingFocusEditor != &u.entryUsername {
		t.Fatalf("pendingFocusEditor = %p, want &u.entryUsername (%p)", u.pendingFocusEditor, &u.entryUsername)
	}
	if u.clearPendingFocus {
		t.Fatal("clearPendingFocus = true, want false when the target has a real editor")
	}

	u.setKeyboardFocus(detailFocusID(detailFieldPassword))
	if u.pendingFocusEditor != &u.entryPassword {
		t.Fatalf("pendingFocusEditor = %p, want &u.entryPassword (%p) after moving to another detail field", u.pendingFocusEditor, &u.entryPassword)
	}

	u.setKeyboardFocus(focusSearch)
	if u.pendingFocusEditor != &u.search {
		t.Fatalf("pendingFocusEditor = %p, want &u.search (%p)", u.pendingFocusEditor, &u.search)
	}
}

// Moving to a target with no editable field of its own (a breadcrumb, a list
// row) must drop the pending request rather than leave real focus on
// whatever editor was focused before -- landing nowhere is safer than
// landing on the wrong field.
func TestSetKeyboardFocusClearsRealFocusForNonEditorTargets(t *testing.T) {
	t.Parallel()

	u := newUIWithModel("desktop", vault.Model{
		Entries: []vault.Entry{{ID: "bellagio-vault", Title: "Bellagio Vault", Path: []string{"Root"}}},
	})
	u.showEntriesSection()
	u.filter()
	u.state.SelectedEntryID = "bellagio-vault"
	u.loadSelectedEntryIntoEditor()

	u.setKeyboardFocus(detailFocusID(detailFieldTitle))
	if u.pendingFocusEditor == nil {
		t.Fatal("pendingFocusEditor = nil, want &u.entryTitle before moving away")
	}

	u.setKeyboardFocus(breadcrumbFocusID(0))
	if u.pendingFocusEditor != nil {
		t.Fatalf("pendingFocusEditor = %p, want nil after moving to a breadcrumb", u.pendingFocusEditor)
	}
	if !u.clearPendingFocus {
		t.Fatal("clearPendingFocus = false, want true after moving to a breadcrumb")
	}
}

func TestMoveKeyboardFocusReachesDetailFieldsWithRealFocusRequests(t *testing.T) {
	t.Parallel()

	u := newUIWithModel("desktop", vault.Model{
		Entries: []vault.Entry{{ID: "bellagio-vault", Title: "Bellagio Vault", Path: []string{"Root"}}},
	})
	u.showEntriesSection()
	u.filter()
	u.state.SelectedEntryID = "bellagio-vault"
	u.loadSelectedEntryIntoEditor()
	u.keyboardFocus = focusSearch

	// search -> breadcrumb -> list -> detail: the last hop must land on a
	// real editor (Title, the default detail field).
	for i := 0; i < 3; i++ {
		u.moveKeyboardFocus(1)
	}

	if u.pendingFocusEditor != &u.entryTitle {
		t.Fatalf("pendingFocusEditor = %p, want &u.entryTitle (%p) after tabbing into the detail pane", u.pendingFocusEditor, &u.entryTitle)
	}
}

// requestEditorFocusIfPending is the frame-side half of the mechanism: it
// must fire only for the editor that was actually requested, and clear the
// request so it does not fire again on a later, unrelated field.
func TestRequestEditorFocusIfPendingOnlyFiresForTheRequestedEditor(t *testing.T) {
	t.Parallel()

	u := newUIWithModel("desktop", vault.Model{})
	u.pendingFocusEditor = &u.entryUsername

	gtx := layout.Context{Ops: new(op.Ops), Constraints: layout.Constraints{Max: image.Pt(300, 600)}}

	u.requestEditorFocusIfPending(gtx, &u.entryTitle)
	if u.pendingFocusEditor != &u.entryUsername {
		t.Fatal("requestEditorFocusIfPending consumed the request for a non-matching editor")
	}

	u.requestEditorFocusIfPending(gtx, &u.entryUsername)
	if u.pendingFocusEditor != nil {
		t.Fatal("requestEditorFocusIfPending left a stale request pending after firing")
	}
}
