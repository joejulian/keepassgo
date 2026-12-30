package appui

import (
	"image"
	"testing"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/apiapproval"
)

func TestApprovalControlsDoNotRetargetQueuedClick(t *testing.T) {
	bellagio := apiapproval.Request{ID: "bellagio"}
	mirage := apiapproval.Request{ID: "mirage"}
	for _, tt := range []struct {
		name    string
		pending []apiapproval.Request
	}{
		{name: "Bellagio canceled with Mirage waiting", pending: []apiapproval.Request{mirage}},
		{name: "Mirage became head with Bellagio still pending", pending: []apiapproval.Request{mirage, bellagio}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager := &mainStubApprovalManager{pending: []apiapproval.Request{bellagio, mirage}}
			u := newUIWithState("desktop", &uiSession{}, statePaths{})
			u.state.Approvals = manager
			gtx := layout.Context{
				Ops:         new(op.Ops),
				Constraints: layout.Exact(image.Pt(900, 900)),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			}
			u.approvalDialogOverlay(gtx)
			old := u.approvalControls
			if old == nil || old.requestID != bellagio.ID {
				t.Fatal("approvalDialogOverlay(Bellagio) did not bind Bellagio's Gio controls")
			}
			old.allowOnce.Click()
			manager.pending = tt.pending

			// Input is handled before the replacement dialog gets laid out.
			u.handleApprovalClicks(gtx)
			if manager.lastID != "" {
				t.Errorf("handleApprovalClicks(old Bellagio activation) resolved %q, want no decision", manager.lastID)
			}
			gtx.Ops.Reset()
			u.approvalDialogOverlay(gtx)
			current := u.approvalControls
			if current == nil || current == old || current.requestID != mirage.ID {
				t.Fatal("approvalDialogOverlay(Mirage) did not replace Bellagio's Gio controls")
			}

			// A delayed activation on the retired tag cannot hit the new dialog.
			old.allowPermanent.Click()
			u.handleApprovalClicks(gtx)
			if manager.lastID != "" {
				t.Errorf("handleApprovalClicks(retired Bellagio tag) resolved %q, want no decision", manager.lastID)
			}
			current.allowOnce.Click()
			u.handleApprovalClicks(gtx)
			if manager.lastID != mirage.ID || manager.lastOutcome != apiapproval.OutcomeAllowOnce {
				t.Errorf("handleApprovalClicks(fresh Mirage activation) resolved (%q, %q), want (%q, %q)",
					manager.lastID, manager.lastOutcome, mirage.ID, apiapproval.OutcomeAllowOnce)
			}
		})
	}
}
