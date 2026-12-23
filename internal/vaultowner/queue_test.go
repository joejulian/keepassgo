package vaultowner_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

func TestQueueCancellationFreesCapacityAndSkipsDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := vaultowner.NewQueue(1)
		defer q.Shutdown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		canceled := make(chan error, 1)
		work := func(context.Context) error {
			t.Error("canceled or rejected call was dispatched")
			return nil
		}
		go func() { canceled <- q.Call(ctx, work) }()
		<-q.Wake()
		if err := q.Call(t.Context(), work); !errors.Is(err, vaultowner.ErrQueueFull) {
			t.Fatalf("Call with a full queue = %v, want ErrQueueFull", err)
		}
		cancel()
		if err := <-canceled; !errors.Is(err, context.Canceled) {
			t.Errorf("canceled Call = %v, want context.Canceled", err)
		}
		if err := q.Call(ctx, work); !errors.Is(err, context.Canceled) {
			t.Errorf("already canceled Call = %v, want context.Canceled", err)
		}
		if q.RunNext() {
			t.Fatal("RunNext dispatched a canceled call")
		}
		next := make(chan error, 1)
		want := errors.New("Bellagio door jammed")
		go func() { next <- q.Call(t.Context(), func(context.Context) error { return want }) }()
		<-q.Wake()
		if !q.RunNext() {
			t.Fatal("RunNext did not dispatch after capacity was reclaimed")
		}
		if err := <-next; !errors.Is(err, want) {
			t.Errorf("Call result = %v, want %v", err, want)
		}
	})
}

func TestQueueWakeRearmsAndShutdownRejectsPendingCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := vaultowner.NewQueue(2)
		defer q.Shutdown()
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- q.Call(t.Context(), func(context.Context) error { return nil }) }()
		<-q.Wake()
		go func() {
			second <- q.Call(t.Context(), func(context.Context) error {
				t.Error("shutdown dispatched a pending call")
				return nil
			})
		}()
		<-q.Wake()
		if !q.RunNext() {
			t.Fatal("RunNext did not dispatch the first call")
		}
		if err := <-first; err != nil {
			t.Errorf("first Call = %v, want nil", err)
		}
		<-q.Wake() // RunNext rearmed the wake for the second call.
		q.Shutdown()
		if err := <-second; !errors.Is(err, vaultowner.ErrClosed) {
			t.Errorf("pending Call after Shutdown = %v, want ErrClosed", err)
		}
		if _, open := <-q.Wake(); open {
			t.Error("Wake remained open after Shutdown")
		}
		if err := q.Call(t.Context(), nil); !errors.Is(err, vaultowner.ErrClosed) {
			t.Errorf("Call after Shutdown = %v, want ErrClosed", err)
		}
		if q.RunNext() {
			t.Error("RunNext dispatched after Shutdown")
		}
	})
}

func TestQueueCancelAfterDispatchDoesNotWaitForCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := vaultowner.NewQueue(1)
		defer q.Shutdown()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, finish := make(chan struct{}), make(chan struct{})
		result := make(chan error, 1)
		go func() {
			result <- q.Call(ctx, func(ctx context.Context) error {
				close(started)
				<-finish
				return ctx.Err()
			})
		}()
		<-q.Wake()
		dispatched := make(chan bool, 1)
		go func() { dispatched <- q.RunNext() }()
		<-started
		cancel()
		err := <-result
		q.Shutdown() // Must also return before the callback does.
		close(finish)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Call canceled during dispatch = %v, want context.Canceled", err)
		}
		if !<-dispatched {
			t.Error("RunNext did not dispatch the started call")
		}
	})
}

func TestQueueShutdownDoesNotFabricateClaimedResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := vaultowner.NewQueue(1)
		defer q.Shutdown()
		started, finish := make(chan struct{}), make(chan struct{})
		result := make(chan error, 1)
		want := errors.New("Benedict changed the plan")
		go func() {
			result <- q.Call(t.Context(), func(context.Context) error {
				close(started)
				<-finish
				return want
			})
		}()
		<-q.Wake()
		go q.RunNext()
		<-started
		q.Shutdown()
		synctest.Wait()
		select {
		case err := <-result:
			close(finish)
			t.Fatalf("Call returned %v before the dispatched callback finished", err)
		default:
		}
		close(finish)
		if err := <-result; !errors.Is(err, want) {
			t.Errorf("Call after dispatched callback finished = %v, want %v", err, want)
		}
	})
}
