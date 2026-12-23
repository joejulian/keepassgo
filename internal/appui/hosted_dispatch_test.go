package appui

import (
	"context"
	"errors"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

func TestHostedDispatchCompletionWithFullQueue(t *testing.T) {
	for _, name := range []string{"frame", "shutdown-after-success", "shutdown-after-error"} {
		t.Run(name, func(t *testing.T) {
			shutdown := name != "frame"
			wake := make(chan struct{}, 1)
			d := newHostedDispatcher(1, func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := d.owner.Attach(ctx, d.owner.Snapshot().Version, vaultowner.Update{Dirty: true,
				Model: vaultowner.FreezeModel(vault.Model{Entries: []vault.Entry{{Title: "Bellagio"}}}),
			}); err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			t.Cleanup(func() {
				if release != nil {
					close(release)
				}
				awaitHosted(t, d.shutdown())
			})
			workerGate := release
			applied := false
			var workErr error
			if name == "shutdown-after-error" {
				workErr = errors.New("Bellagio write outcome")
			}
			reply, err := d.startWrite(ctx, d.owner.Snapshot().Version, func() (vaultowner.Update, func(), error) {
				<-workerGate
				if workErr != nil {
					return vaultowner.Update{}, nil, workErr
				}
				return vaultowner.Update{Model: vaultowner.FreezeModel(vault.Model{})}, func() { applied = true }, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			cancel()

			queued := make(chan error, 1)
			go func() {
				queued <- d.queue.Call(t.Context(), func(context.Context) error {
					if !applied {
						t.Error("queued call ran before the ready write completion applied")
					}
					return nil
				})
			}()
			awaitHosted(t, wake)
			if err := d.queue.Call(t.Context(), func(context.Context) error { return nil }); !errors.Is(err, vaultowner.ErrQueueFull) {
				t.Fatalf("Call on saturated queue = %v, want ErrQueueFull", err)
			}

			if shutdown {
				done := d.shutdown()
				if err := awaitHosted(t, queued); !errors.Is(err, vaultowner.ErrClosed) {
					t.Errorf("pending Call after shutdown = %v, want ErrClosed", err)
				}
				select {
				case <-done:
					t.Fatal("shutdown drained before the worker returned")
				default:
				}
				close(release)
				release = nil
				awaitHosted(t, done)
				if err := awaitHosted(t, reply); !errors.Is(err, vaultowner.ErrClosed) || (workErr != nil && !errors.Is(err, workErr)) {
					t.Errorf("write reply = %v, want ErrClosed with work error %v", err, workErr)
				}
				if applied {
					t.Error("shutdown applied a retired write")
				}
				if snapshot := d.owner.Snapshot(); !snapshot.Locked || snapshot.Model.EntryCount() != 0 {
					t.Error("shutdown retained the unlocked publication")
				}
				return
			}

			close(release)
			release = nil
			awaitHosted(t, wake)
			d.frame()
			if err := awaitHosted(t, reply); err != nil || !applied || d.owner.Snapshot().Dirty {
				t.Errorf("write completion: got err=%v applied=%v dirty=%v, want success, applied and clean", err, applied, d.owner.Snapshot().Dirty)
			}
			if err := awaitHosted(t, queued); err != nil {
				t.Errorf("queued Call = %v, want nil", err)
			}
		})
	}
}

func TestHostedDispatchFrameBudget(t *testing.T) {
	const calls = hostedCallsPerFrame + 1
	wake := make(chan struct{}, 1)
	d := newHostedDispatcher(calls, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { awaitHosted(t, d.shutdown()) })
	replies := make(chan error, calls)
	ran := 0
	for range calls {
		go func() {
			replies <- d.queue.Call(t.Context(), func(context.Context) error {
				ran++
				return nil
			})
		}()
		awaitHosted(t, wake)
	}
	if spent := d.frame(); !spent || ran != hostedCallsPerFrame {
		t.Errorf("first frame spent budget=%v ran=%d, want true and %d", spent, ran, hostedCallsPerFrame)
	}
	if spent := d.frame(); spent || ran != calls {
		t.Errorf("second frame spent budget=%v ran=%d, want false and %d", spent, ran, calls)
	}
	for range calls {
		if err := awaitHosted(t, replies); err != nil {
			t.Errorf("dispatched Call = %v, want nil", err)
		}
	}
}

func awaitHosted[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for hosted dispatcher")
		var zero T
		return zero
	}
}
