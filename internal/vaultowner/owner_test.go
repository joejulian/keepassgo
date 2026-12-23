package vaultowner_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

func TestSnapshotDetachesModelAndChecksRevision(t *testing.T) {
	o := vaultowner.New()
	model := vault.Model{
		Entries: []vault.Entry{{
			Title: "Danny Ocean",
			History: []vault.Entry{{
				Fields:      map[string]string{"Crew": "Ocean's Eleven"},
				Attachments: map[string][]byte{"Bellagio": {11}},
			}},
		}},
		Groups: [][]string{{"Bellagio"}},
	}
	attach(t, o, vaultowner.Update{Model: vaultowner.FreezeModel(model)})
	before := o.Snapshot()
	model.Entries[0].History[0].Fields["Crew"] = "Benedict"
	model.Groups[0][0] = "Mirage"
	fromRead := before.Model.Clone()
	fromRead.Entries[0].History[0].Attachments["Bellagio"][0] = 12
	got := o.Snapshot().Model.Clone()
	if got.Entries[0].History[0].Fields["Crew"] != "Ocean's Eleven" ||
		got.Entries[0].History[0].Attachments["Bellagio"][0] != 11 ||
		got.Groups[0][0] != "Bellagio" {
		t.Error("Snapshot model changed through its input or a reader's copy")
	}

	update := vaultowner.Update{Model: before.Model, Dirty: true}
	if err := o.Commit(t.Context(), before.Version, update); err != nil {
		t.Fatalf("Commit current revision = %v, want nil", err)
	}
	after := o.Snapshot()
	if !after.Dirty || before.Dirty || after.Version.Epoch() != before.Version.Epoch() ||
		after.Version.Revision() != before.Version.Revision()+1 {
		t.Error("Commit did not advance only the current snapshot's revision and dirty state")
	}
	if err := o.Commit(t.Context(), before.Version, vaultowner.Update{}); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("Commit old revision = %v, want ErrStale", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := o.Commit(ctx, after.Version, vaultowner.Update{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Commit canceled context = %v, want context.Canceled", err)
	}
	other := vaultowner.New()
	attach(t, other, update)
	if err := other.Commit(t.Context(), before.Version, update); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("Commit another owner's matching epoch/revision = %v, want ErrStale", err)
	}
}

func TestSamePointerReattachRejectsOldCompletion(t *testing.T) {
	o := vaultowner.New()
	manager := &struct{ model vault.Model }{
		model: vault.Model{Entries: []vault.Entry{{Title: "Tess Ocean"}}},
	}
	attach(t, o, vaultowner.Update{Model: vaultowner.FreezeModel(manager.model)})
	before := o.Snapshot()
	write := reserve(t, o, before.Version)
	attach(t, o, vaultowner.Update{Model: vaultowner.FreezeModel(manager.model), Dirty: true})
	after := o.Snapshot()
	if after.Version.Epoch() == before.Version.Epoch() || after.Version.Revision() != before.Version.Revision() {
		t.Fatal("reattaching the same manager did not create a new epoch at the same revision")
	}
	if _, err := o.ReserveWrite(t.Context(), after.Version); !errors.Is(err, vaultowner.ErrWriteBusy) {
		t.Errorf("ReserveWrite after reattach with old I/O active = %v, want ErrWriteBusy", err)
	}
	if err := o.FinishWrite(write, vaultowner.Update{Model: before.Model}, nil); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("FinishWrite for the prior attachment = %v, want ErrStale", err)
	}
	if got := o.Snapshot(); got.Version != after.Version || !got.Dirty {
		t.Error("prior attachment's completion changed the current snapshot")
	}
	next := reserve(t, o, after.Version)
	if err := o.FinishWrite(write, vaultowner.Update{}, nil); !errors.Is(err, vaultowner.ErrReservation) {
		t.Errorf("duplicate FinishWrite = %v, want ErrReservation", err)
	}
	if _, err := o.ReserveWrite(t.Context(), after.Version); !errors.Is(err, vaultowner.ErrWriteBusy) {
		t.Errorf("ReserveWrite after duplicate completion = %v, want ErrWriteBusy", err)
	}
	ioErr := errors.New("the Bellagio door would not open")
	if err := o.FinishWrite(next, vaultowner.Update{}, ioErr); !errors.Is(err, ioErr) {
		t.Errorf("FinishWrite failed I/O = %v, want %v", err, ioErr)
	}
	if got := o.Snapshot(); got.Version != after.Version || !got.Dirty {
		t.Error("failed I/O altered the current revision or cleared dirty state")
	}
}

func TestBlockedWriteLeavesReadsResponsiveAndCompetingWritesExcluded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := vaultowner.New()
		attach(t, o, vaultowner.Update{
			Model: vaultowner.FreezeModel(vault.Model{Entries: []vault.Entry{{Title: "Rusty Ryan"}}}),
			Dirty: true,
		})
		before := o.Snapshot()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		write, err := o.ReserveWrite(ctx, before.Version)
		if err != nil {
			t.Fatalf("ReserveWrite = %v, want nil", err)
		}
		started, finish := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(finish) })
		defer unblock()
		result := make(chan error, 1)
		go func() {
			close(started)
			<-finish // The persistence worker can return success even after cancellation.
			result <- o.FinishWrite(write, vaultowner.Update{Model: before.Model}, nil)
		}()
		<-started
		cancel()
		q := vaultowner.NewQueue(1)
		defer q.Shutdown()
		var got vaultowner.Snapshot
		read := make(chan error, 1)
		go func() {
			read <- q.Call(t.Context(), func(context.Context) error {
				got = o.Snapshot()
				return nil
			})
		}()
		<-q.Wake()
		if !q.RunNext() {
			t.Fatal("RunNext did not dispatch a read during blocked I/O")
		}
		if err := <-read; err != nil {
			t.Fatalf("Call for read during blocked I/O = %v, want nil", err)
		}
		if got.Locked || !got.Dirty || got.Version != before.Version || got.Model.EntryCount() != 1 {
			t.Error("Snapshot during blocked I/O did not return the last committed state")
		}
		if err := o.Commit(t.Context(), before.Version, vaultowner.Update{}); !errors.Is(err, vaultowner.ErrWriteBusy) {
			t.Errorf("competing Commit = %v, want ErrWriteBusy", err)
		}
		if _, err := o.ReserveWrite(t.Context(), before.Version); !errors.Is(err, vaultowner.ErrWriteBusy) {
			t.Errorf("competing ReserveWrite after cancellation = %v, want ErrWriteBusy", err)
		}
		unblock()
		if err := <-result; err != nil {
			t.Errorf("FinishWrite after real success = %v, want nil", err)
		}
		if got := o.Snapshot(); got.Dirty || got.Version.Revision() != before.Version.Revision()+1 {
			t.Error("completed write did not publish its clean revision")
		}
	})
}

func TestRetireAndShutdownDropModelWithoutReleasingWrite(t *testing.T) {
	o := vaultowner.New()
	attach(t, o, vaultowner.Update{
		Model: vaultowner.FreezeModel(vault.Model{Entries: []vault.Entry{{Title: "Linus Caldwell"}}}),
		Dirty: true,
	})
	before := o.Snapshot()
	write := reserve(t, o, before.Version)
	if err := o.Retire(t.Context(), before.Version); err != nil {
		t.Fatalf("Retire current epoch = %v, want nil", err)
	}
	locked := o.Snapshot()
	if !locked.Locked || !locked.Dirty || locked.Model.Clone().Entries != nil ||
		locked.Version.Epoch() == before.Version.Epoch() {
		t.Error("Retire did not clear the published model and advance the epoch while preserving dirty")
	}
	if err := o.Commit(t.Context(), locked.Version, vaultowner.Update{}); !errors.Is(err, vaultowner.ErrLocked) {
		t.Errorf("Commit locked snapshot = %v, want ErrLocked", err)
	}
	if err := o.FinishWrite(write, vaultowner.Update{Model: before.Model}, nil); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("FinishWrite after lock = %v, want ErrStale", err)
	}
	if got := o.Snapshot(); got.Version != locked.Version || got.Model.Clone().Entries != nil {
		t.Error("late write republished a retired model")
	}

	attach(t, o, vaultowner.Update{Model: before.Model})
	active := o.Snapshot()
	write = reserve(t, o, active.Version)
	drained := o.Shutdown()
	select {
	case <-drained:
		t.Error("Shutdown signaled drained before write completion")
	default:
	}
	if got := o.Snapshot(); !got.Locked || got.Dirty || got.Model.Clone().Entries != nil {
		t.Error("Shutdown did not discard the published model and dirty state")
	}
	if err := o.Attach(t.Context(), active.Version, vaultowner.Update{}); !errors.Is(err, vaultowner.ErrClosed) {
		t.Errorf("Attach after Shutdown = %v, want ErrClosed", err)
	}
	if err := o.FinishWrite(write, vaultowner.Update{Model: active.Model}, nil); !errors.Is(err, vaultowner.ErrClosed) {
		t.Errorf("FinishWrite after Shutdown = %v, want ErrClosed", err)
	}
	select {
	case <-drained:
	default:
		t.Error("Shutdown did not signal drain after write completion")
	}
	if o.Shutdown() != drained {
		t.Error("repeated Shutdown returned a different drain signal")
	}
}

func attach(t *testing.T, o *vaultowner.Owner, update vaultowner.Update) {
	t.Helper()
	if err := o.Attach(t.Context(), o.Snapshot().Version, update); err != nil {
		t.Fatalf("Attach current version = %v, want nil", err)
	}
}

func reserve(t *testing.T, o *vaultowner.Owner, version vaultowner.Version) vaultowner.Reservation {
	t.Helper()
	write, err := o.ReserveWrite(t.Context(), version)
	if err != nil {
		t.Fatalf("ReserveWrite current version = %v, want nil", err)
	}
	return write
}
