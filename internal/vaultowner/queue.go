package vaultowner

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// ErrQueueFull indicates that the dispatcher has reached its pending call limit.
var ErrQueueFull = errors.New("vault owner queue full")

// Queue transfers short calls to a single dispatcher without starting a
// goroutine. Call and Shutdown are safe from any goroutine; only the dispatcher
// calls RunNext. A Queue must be constructed with NewQueue and not copied.
type Queue struct {
	mu       sync.Mutex
	pending  []*queuedCall
	capacity int
	wake     chan struct{}
	closed   bool
}

type queuedCall struct {
	run   func() error
	reply chan error
}

// NewQueue constructs a queue with a positive pending limit (not counting a
// dispatched call). A non-positive limit panics.
func NewQueue(capacity int) *Queue {
	if capacity <= 0 {
		panic("vault owner queue capacity must be positive")
	}
	return &Queue{capacity: capacity, wake: make(chan struct{}, 1)}
}

// Wake returns a coalescing signal, closed on shutdown. A signal means to try
// RunNext; cancellation can leave a signal with no work behind it.
func (q *Queue) Wake() <-chan struct{} { return q.wake }

// Call enqueues fn and waits for its result or ctx cancellation. A full queue
// rejects immediately. Call must be used off the dispatcher. fn runs on the
// dispatcher, so it must not wait, perform I/O, or call Call on the same queue.
// Cancellation removes a pending call; after dispatch it may stop the wait
// without stopping work, so fn must check ctx at any cancellable commit.
func (q *Queue) Call(ctx context.Context, fn func(context.Context) error) error {
	call := &queuedCall{
		run: func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return fn(ctx)
		},
		reply: make(chan error, 1),
	}
	if err := q.enqueue(ctx, call); err != nil {
		return err
	}
	select {
	case err := <-call.reply:
		return err
	case <-ctx.Done():
		q.remove(call)
		return ctx.Err()
	}
}

// RunNext takes the oldest pending call and services it outside the queue lock.
// If there is more work, it rearms Wake so a dispatcher can limit work per turn.
func (q *Queue) RunNext() bool {
	call := q.take()
	if call == nil {
		return false
	}
	call.reply <- call.run()
	return true
}

// Shutdown rejects pending and future calls and closes Wake. It neither waits
// for nor fabricates a result for a call already claimed by the dispatcher.
func (q *Queue) Shutdown() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	pending := q.pending
	q.pending = nil
	close(q.wake)
	q.mu.Unlock()

	for _, call := range pending {
		call.reply <- ErrClosed
	}
}

func (q *Queue) enqueue(ctx context.Context, call *queuedCall) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if q.closed {
		return ErrClosed
	}
	if len(q.pending) == q.capacity {
		return ErrQueueFull
	}
	q.pending = append(q.pending, call)
	q.signal()
	return nil
}

func (q *Queue) remove(call *queuedCall) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.pending, call); i >= 0 {
		q.pending = slices.Delete(q.pending, i, i+1)
	}
}

func (q *Queue) take() *queuedCall {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return nil
	}
	call := q.pending[0]
	q.pending = slices.Delete(q.pending, 0, 1)
	if len(q.pending) != 0 {
		q.signal()
	}
	return call
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
