// Package vaultowner coordinates publication and dispatch for a single live vault.
// It does not own a session manager, start workers, or perform persistence.
package vaultowner

import (
	"context"
	"errors"
	"sync"

	"git.julianfamily.org/keepassgo/internal/vault"
)

var (
	// ErrClosed indicates that the owner or queue has shut down.
	ErrClosed = errors.New("vault owner closed")
	// ErrStale indicates that the expected snapshot is no longer current.
	ErrStale = errors.New("vault snapshot is stale")
	// ErrLocked indicates that there is no unlocked model to modify.
	ErrLocked = errors.New("vault owner is locked")
	// ErrWriteBusy indicates that an earlier write has not finished.
	ErrWriteBusy = errors.New("vault write in progress")
	// ErrReservation indicates a wrong, missing, or already finished reservation.
	ErrReservation = errors.New("invalid vault write reservation")
)

// Version identifies a snapshot without retaining its model or owner. Compare
// the whole Version, not just its diagnostic epoch and revision numbers.
type Version struct {
	epoch    *epoch
	revision uint64
}

type epoch struct {
	number uint64
}

// Epoch is the attachment generation, or zero for an unset Version.
func (v Version) Epoch() uint64 {
	if v.epoch == nil {
		return 0
	}
	return v.epoch.number
}

// Revision is the publication number within the epoch.
func (v Version) Revision() uint64 { return v.revision }

// DirectlyFollows reports whether v is the next publication of the same attachment.
func (v Version) DirectlyFollows(base Version) bool {
	return v.epoch != nil && v.epoch == base.epoch && v.revision > base.revision && v.revision-base.revision == 1
}

// FrozenModel is a detached, immutable vault model. Its zero value is empty.
// Keep it only for the lifetime of the read or prepared operation that needs it.
type FrozenModel struct {
	model *vault.Model
}

// FreezeModel detaches model from mutable caller storage. The caller must
// ensure model is not being changed while it is copied.
func FreezeModel(model vault.Model) FrozenModel {
	detached := model.Clone()
	return FrozenModel{model: &detached}
}

// EntryCount reports the number of entries without copying decoded data.
func (m FrozenModel) EntryCount() int {
	if m.model == nil {
		return 0
	}
	return len(m.model.Entries)
}

// Clone returns a private mutable copy. No owner lock is needed.
func (m FrozenModel) Clone() vault.Model {
	if m.model == nil {
		return vault.Model{}
	}
	return m.model.Clone()
}

// Snapshot is a coherent value from one publication. Locked snapshots contain
// no decoded model. Holding an earlier snapshot does not keep it current; retain
// just Version across waits that don't need the model.
type Snapshot struct {
	Version Version
	Locked  bool
	Dirty   bool
	Model   FrozenModel

	retiredFrom Version
}

// RetiredFrom reports whether Retire produced this snapshot directly from
// version. It does not distinguish locking an attachment from detaching it.
func (s Snapshot) RetiredFrom(version Version) bool {
	return s.Locked && version != (Version{}) && s.retiredFrom == version
}

// Update is prepared outside the owner lock. Reuse the snapshot's FrozenModel
// when only dirty state changes.
type Update struct {
	Model FrozenModel
	Dirty bool
}

// Reservation identifies one write and contains no model or session state.
type Reservation struct {
	claim *writeClaim
}

type writeClaim struct {
	base Version
}

// Owner publishes vault snapshots and arbitrates writes. Its methods are safe
// to call concurrently; construct it with New and do not copy it.
type Owner struct {
	mu      sync.Mutex
	current Snapshot
	active  *writeClaim
	closed  bool
	drained chan struct{}
}

// New constructs a locked owner with no attached model.
func New() *Owner {
	o := &Owner{drained: make(chan struct{})}
	o.transition(true, Update{})
	return o
}

// Snapshot returns the last committed state without cloning the model.
func (o *Owner) Snapshot() Snapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.current
}

// Check reports whether version is still current. It is a point-in-time check,
// not a grant to mutate or to keep using a retired model.
func (o *Owner) Check(version Version) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.check(version)
}

// Attach publishes an unlocked model in a new epoch, even for a reattachment
// of the same manager. It does not release an earlier write reservation.
func (o *Owner) Attach(ctx context.Context, expected Version, update Update) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.checkContext(ctx, expected); err != nil {
		return err
	}
	o.transition(false, update)
	return nil
}

// Retire locks the owner in a new epoch and drops its decoded model. Dirty
// status is preserved. An in-flight write may finish but cannot publish here.
func (o *Owner) Retire(ctx context.Context, expected Version) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.checkContext(ctx, expected); err != nil {
		return err
	}
	o.transition(true, Update{Dirty: o.current.Dirty})
	o.current.retiredFrom = expected
	return nil
}

// Commit publishes an in-memory update against an unlocked, unreserved version.
func (o *Owner) Commit(ctx context.Context, expected Version, update Update) error {
	_, err := o.CommitVersion(ctx, expected, update)
	return err
}

// CommitVersion returns the exact publication produced by this commit.
func (o *Owner) CommitVersion(ctx context.Context, expected Version, update Update) (Version, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.checkWritable(ctx, expected); err != nil {
		return Version{}, err
	}
	o.publish(update)
	return o.current.Version, nil
}

// ReserveWrite claims the single persistence slot for an unlocked version
// without waiting. Cancellation does not release a granted reservation.
func (o *Owner) ReserveWrite(ctx context.Context, expected Version) (Reservation, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.checkWritable(ctx, expected); err != nil {
		return Reservation{}, err
	}
	o.active = &writeClaim{base: expected}
	return Reservation{claim: o.active}, nil
}

// CheckWrite verifies that reservation still holds the slot for expected and
// that expected is current. It does not hold the owner lock across I/O.
func (o *Owner) CheckWrite(expected Version, reservation Reservation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if reservation.claim == nil || reservation.claim != o.active || reservation.claim.base != expected {
		return ErrReservation
	}
	return o.check(expected)
}

// FinishWrite settles a reservation exactly once. Call it only when the worker
// has actually returned from all I/O, or when it is certain none will start.
// Pass the actual work error (including failure to start); a failed write
// leaves the published state unchanged. Successful I/O is published only if
// its base is still current. Staleness does not roll back external effects.
func (o *Owner) FinishWrite(reservation Reservation, update Update, workErr error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if reservation.claim == nil || reservation.claim != o.active {
		return ErrReservation
	}
	o.active = nil
	if o.closed {
		close(o.drained)
	}
	if err := o.check(reservation.claim.base); err != nil {
		if workErr != nil {
			return errors.Join(err, workErr)
		}
		return err
	}
	if workErr != nil {
		return workErr
	}
	o.publish(update)
	return nil
}

// Shutdown closes the owner to new work, discards its snapshot, and returns
// immediately. Its signal closes only after any active write is settled.
func (o *Owner) Shutdown() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.closed {
		o.closed = true
		o.transition(true, Update{})
		if o.active == nil {
			close(o.drained)
		}
	}
	return o.drained
}

func (o *Owner) check(expected Version) error {
	if o.closed {
		return ErrClosed
	}
	if expected != o.current.Version {
		return ErrStale
	}
	return nil
}

func (o *Owner) checkContext(ctx context.Context, expected Version) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return o.check(expected)
}

func (o *Owner) checkWritable(ctx context.Context, expected Version) error {
	if err := o.checkContext(ctx, expected); err != nil {
		return err
	}
	if o.current.Locked {
		return ErrLocked
	}
	if o.active != nil {
		return ErrWriteBusy
	}
	return nil
}

func (o *Owner) publish(update Update) {
	o.current.Version.revision++
	o.current.Model = update.Model
	o.current.Dirty = update.Dirty
}

func (o *Owner) transition(locked bool, update Update) {
	o.current = Snapshot{
		Version: Version{epoch: &epoch{number: o.current.Version.Epoch() + 1}},
		Locked:  locked,
		Dirty:   update.Dirty,
		Model:   update.Model,
	}
}
