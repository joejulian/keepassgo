package appui

import (
	"context"
	"image"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"git.julianfamily.org/keepassgo/internal/apiapproval"
)

func TestDesktopApprovalAttentionOnlyOncePerPendingInterval(t *testing.T) {
	var attention desktopApprovalAttention
	for _, tt := range []struct {
		name     string
		view     approvalAttentionKind
		interval uint64
		want     approvalAttentionKind
	}{
		{name: "Bellagio pending before view is ready", interval: 1},
		{name: "Bellagio on native raise view", view: approvalAttentionRaise, interval: 1, want: approvalAttentionRaise},
		{name: "Bellagio still pending on repaint", view: approvalAttentionRaise, interval: 1},
		{name: "Bellagio resolved", view: approvalAttentionRaise},
		{name: "Mirage starts a new interval", view: approvalAttentionRaise, interval: 2, want: approvalAttentionRaise},
		{name: "Alhambra pending with detached view", interval: 3},
		{name: "Alhambra on Wayland view", view: approvalAttentionNotify, interval: 3, want: approvalAttentionNotify},
		{name: "Alhambra still pending on repaint", view: approvalAttentionNotify, interval: 3},
	} {
		attention.view = tt.view
		attention.pendingInterval = func() uint64 { return tt.interval }
		if got := attention.next(); got != tt.want {
			t.Errorf("next() for %s (view %v, interval %d) = %v, want %v", tt.name, tt.view, tt.interval, got, tt.want)
		}
	}
}

func TestDesktopApprovalAttentionRetriesCoalescedWakeupUntilHandled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attention := desktopApprovalAttention{
			view:            approvalAttentionRaise,
			pendingInterval: func() uint64 { return 1 },
		}
		wakeups := 0
		notify, stop := attention.watchWakeups(func() { wakeups++ })
		defer stop()

		notify()
		synctest.Wait()
		if wakeups != 1 {
			t.Errorf("watchWakeups() after Bellagio arrived requested %d wakeups, want 1", wakeups)
		}
		// Simulate the first Gio wakeup being coalesced without an event.
		time.Sleep(approvalWakeupRetry)
		synctest.Wait()
		if wakeups != 2 {
			t.Errorf("watchWakeups() for unhandled Bellagio requested %d wakeups, want 2", wakeups)
		}
		if got := attention.next(); got != approvalAttentionRaise {
			t.Errorf("next() on the retried Bellagio wakeup = %v, want %v", got, approvalAttentionRaise)
		}
		attention.submitFrame(func() {})
		time.Sleep(2 * approvalWakeupRetry)
		synctest.Wait()
		if wakeups != 2 {
			t.Errorf("watchWakeups() after Bellagio was handled requested %d wakeups, want 2", wakeups)
		}
	})
}

func TestDesktopApprovalAttentionRepaintsRequestArrivingAfterLayout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pending atomic.Uint64
		attention := desktopApprovalAttention{view: approvalAttentionRaise, pendingInterval: pending.Load}
		wakeups := 0
		notify, stop := attention.watchWakeups(func() { wakeups++ })
		defer stop()

		u := newUIWithState("desktop", &uiSession{}, statePaths{})
		manager := &mainStubApprovalManager{}
		u.state.Approvals = manager
		gtx := layout.Context{
			Ops: new(op.Ops), Constraints: layout.Exact(image.Pt(900, 900)),
			Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		}
		attention.submitFrame(func() {
			if got := u.approvalDialogOverlay(gtx).Size; got != (image.Point{}) {
				t.Errorf("approvalDialogOverlay() before Bellagio arrived = %v, want no dialog", got)
			}
			manager.pending = []apiapproval.Request{{ID: "bellagio"}}
			pending.Store(1) // Arrives after layout, before this frame is submitted.
			notify()
		})
		if got := attention.next(); got != approvalAttentionRaise {
			t.Fatalf("next() after Bellagio's late arrival = %v, want %v", got, approvalAttentionRaise)
		}
		synctest.Wait()
		time.Sleep(approvalWakeupRetry)
		synctest.Wait()
		if wakeups != 2 {
			t.Fatalf("wakeups after Bellagio was raised but not painted = %d, want 2 (initial and retry)", wakeups)
		}
		// The retried wakeup produces a frame that can now lay out Bellagio.
		attention.submitFrame(func() {
			gtx.Ops.Reset()
			if got := u.approvalDialogOverlay(gtx).Size; got == (image.Point{}) {
				t.Errorf("approvalDialogOverlay() on Bellagio's retry = %v, want visible dialog", got)
			}
		})
		if got := attention.next(); got != approvalAttentionNone {
			t.Errorf("next() after painting Bellagio = %v, want no second raise", got)
		}
		time.Sleep(2 * approvalWakeupRetry)
		synctest.Wait()
		if wakeups != 2 {
			t.Errorf("wakeups after painting Bellagio = %d, want 2 total", wakeups)
		}
	})
}

func TestApprovalNotificationUsesGenericTextAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		notifyPendingApproval(t.Context(), func(ctx context.Context, name string, args ...string) {
			calls++
			if name != "notify-send" {
				t.Errorf("notifyPendingApproval() command = %q, want notify-send", name)
			}
			want := []string{"--app-name=KeePassGO", "KeePassGO", "An approval is pending. Open KeePassGO to review it."}
			if !slices.Equal(args, want) {
				t.Errorf("notifyPendingApproval() arguments = %q, want %q", args, want)
			}
			deadline, ok := ctx.Deadline()
			if got := time.Until(deadline); !ok || got != 2*time.Second {
				t.Errorf("notifyPendingApproval() command deadline = %v (present %t), want 2s", got, ok)
			}
		})
		if calls != 1 {
			t.Errorf("notifyPendingApproval() invoked command %d times, want 1", calls)
		}
	})
}

func TestApprovalNotificationWorkerSkipsRetiredIntervals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		queue := make(chan uint64, 1)
		calls := 0
		go runApprovalNotifications(ctx, queue, func() uint64 { return 2 }, func(context.Context) { calls++ })

		queue <- 1
		synctest.Wait()
		if calls != 0 {
			t.Errorf("runApprovalNotifications() with retired Bellagio interval notified %d times, want 0", calls)
		}
		queue <- 2
		synctest.Wait()
		if calls != 1 {
			t.Errorf("runApprovalNotifications() with current Mirage interval notified %d times total, want 1", calls)
		}
	})
}
