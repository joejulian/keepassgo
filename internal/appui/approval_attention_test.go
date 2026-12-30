package appui

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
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
		time.Sleep(2 * approvalWakeupRetry)
		synctest.Wait()
		if wakeups != 2 {
			t.Errorf("watchWakeups() after Bellagio was handled requested %d wakeups, want 2", wakeups)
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
