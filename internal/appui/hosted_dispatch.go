package appui

import (
	"context"

	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

const hostedCallsPerFrame = 8

// hostedDispatcher is the Gio-side transport for the future hosted adapter.
// Only the event loop starts writes, services frames and initiates shutdown.
// Adapter callers may use queue.Call and read owner snapshots off-loop.
type hostedDispatcher struct {
	queue      *vaultowner.Queue
	owner      *vaultowner.Owner
	invalidate func()
	completion chan func()
	wakeDone   chan struct{}
	drained    chan struct{}
}

func newHostedDispatcher(queueCapacity int, invalidate func()) *hostedDispatcher {
	d := &hostedDispatcher{
		queue:      vaultowner.NewQueue(queueCapacity),
		owner:      vaultowner.New(),
		invalidate: invalidate,
		// Owner permits one reservation, so the worker always has room
		// to return its outcome without waiting for a frame or the queue.
		completion: make(chan func(), 1),
		wakeDone:   make(chan struct{}),
	}
	go func() {
		defer close(d.wakeDone)
		for range d.queue.Wake() {
			invalidate()
		}
	}()
	return d
}

// startWrite reserves on the dispatcher before handing detached inputs to work.
// Work must not touch the live manager/UI or depend on the requesting context
// to deliver its outcome. The returned apply must be infallible and runs only
// on successful completion against the current version. Reply follows apply.
func (d *hostedDispatcher) startWrite(
	ctx context.Context, version vaultowner.Version, work func() (vaultowner.Update, func(), error),
) (<-chan error, error) {
	reservation, err := d.owner.ReserveWrite(ctx, version)
	if err != nil {
		return nil, err
	}
	reply := make(chan error, 1)
	go func() {
		update, apply, workErr := work()
		d.completion <- func() {
			err := d.owner.FinishWrite(reservation, update, workErr)
			if err == nil && apply != nil {
				apply()
			}
			reply <- err
		}
		d.invalidate()
	}()
	return reply, nil
}

// frame settles a ready write first, then runs a bounded number of short
// calls. If the budget was spent, request a follow-up from inside Gio's frame
// rather than relying solely on an external invalidation during that frame.
func (d *hostedDispatcher) frame() (budgetSpent bool) {
	select {
	case finish := <-d.completion:
		finish()
	default:
	}
	for range hostedCallsPerFrame {
		if !d.queue.RunNext() {
			return false
		}
	}
	return true
}

// shutdown rejects calls and retires publication synchronously. Once retired,
// completion can only settle the reservation, not touch the manager or UI, so
// the drain can take over off-loop without requiring another frame.
func (d *hostedDispatcher) shutdown() <-chan struct{} {
	if d.drained != nil {
		return d.drained
	}
	d.queue.Shutdown()
	ownerDone := d.owner.Shutdown()
	drained := make(chan struct{})
	d.drained = drained
	go func() {
		defer close(drained)
		select {
		case <-ownerDone:
		case finish := <-d.completion:
			finish()
			<-ownerDone
		}
		<-d.wakeDone
	}()
	return drained
}
