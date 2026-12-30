package appui

import (
	"context"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"
)

type approvalAttentionKind uint8

const (
	approvalAttentionNone approvalAttentionKind = iota
	approvalAttentionRaise
	approvalAttentionNotify
)

// The window event loop owns the view and records attention and repaint
// separately. The wakeup worker reads those acknowledgments and the broker.
type desktopApprovalAttention struct {
	view            approvalAttentionKind
	pendingInterval func() uint64
	lastInterval    atomic.Uint64
	paintedInterval atomic.Uint64
}

func supportsDesktopApprovalAttention() bool {
	switch runtime.GOOS {
	case "windows", "darwin", "linux", "freebsd", "openbsd":
		return true
	default:
		return false
	}
}

func (a *desktopApprovalAttention) next() approvalAttentionKind {
	if a.view == approvalAttentionNone || a.pendingInterval == nil {
		return approvalAttentionNone
	}
	interval := a.pendingInterval()
	if interval == 0 || interval == a.lastInterval.Load() {
		return approvalAttentionNone
	}
	a.lastInterval.Store(interval)
	return a.view
}

func (a *desktopApprovalAttention) submitFrame(layoutAndSubmit func()) {
	var interval uint64
	if a.pendingInterval != nil {
		interval = a.pendingInterval()
	}
	layoutAndSubmit()
	// An arrival after layout started may still need its first repaint.
	a.paintedInterval.Store(interval)
}

func (a *desktopApprovalAttention) needsWakeup(interval uint64) bool {
	return interval != a.lastInterval.Load() || interval != a.paintedInterval.Load()
}

func (a *desktopApprovalAttention) watchWakeups(invalidate func()) (notify, stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	changes := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.retryWakeups(ctx, changes, invalidate)
	}()
	notify = func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	stop = func() {
		cancel()
		<-done
	}
	return notify, stop
}

const approvalWakeupRetry = 25 * time.Millisecond

func (a *desktopApprovalAttention) retryWakeups(ctx context.Context, changes <-chan struct{}, invalidate func()) {
	var lastRetried uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
			if ctx.Err() != nil {
				return
			}
			invalidate()
			interval := a.pendingInterval()
			if interval != 0 && interval != lastRetried && a.needsWakeup(interval) {
				lastRetried = interval
				a.retryWakeup(ctx, interval, invalidate)
			}
		}
	}
}

func (a *desktopApprovalAttention) retryWakeup(ctx context.Context, interval uint64, invalidate func()) {
	// Gio can coalesce an invalidation into an event the client is already
	// handling. Retry briefly in case the window then went idle without a frame.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ticks := time.NewTicker(approvalWakeupRetry)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			if ctx.Err() != nil || interval != a.pendingInterval() || !a.needsWakeup(interval) {
				return
			}
			invalidate()
		}
	}
}

// waylandApprovalNotifier is used only by the window event loop. Its worker
// serializes command I/O and retains at most the latest interval while busy.
type waylandApprovalNotifier struct {
	queue chan uint64
	stop  func()
}

func (n *waylandApprovalNotifier) request(interval uint64, currentInterval func() uint64) {
	if n.queue == nil {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		queue := make(chan uint64, 1)
		n.queue = queue
		n.stop = func() {
			cancel()
			<-done
		}
		go func() {
			defer close(done)
			runApprovalNotifications(ctx, queue, currentInterval, sendWaylandApprovalNotification)
		}()
	}
	select {
	case <-n.queue:
	default:
	}
	n.queue <- interval // The sole producer just made room.
}

func (n *waylandApprovalNotifier) close() {
	if n.stop != nil {
		n.stop()
	}
}

func runApprovalNotifications(ctx context.Context, queue <-chan uint64, currentInterval func() uint64, notify func(context.Context)) {
	for {
		select {
		case <-ctx.Done():
			return
		case interval := <-queue:
			if ctx.Err() == nil && interval == currentInterval() {
				notify(ctx)
			}
		}
	}
}

func sendWaylandApprovalNotification(ctx context.Context) {
	notifyPendingApproval(ctx, func(ctx context.Context, name string, args ...string) {
		// CommandContext looks up notify-send on PATH. If it is missing or
		// fails, the in-app approval is still available.
		_ = exec.CommandContext(ctx, name, args...).Run()
	})
}

func notifyPendingApproval(ctx context.Context, run func(context.Context, string, ...string)) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	run(ctx, "notify-send", "--app-name="+productName, productName,
		"An approval is pending. Open KeePassGO to review it.")
}
