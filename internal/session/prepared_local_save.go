package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"git.julianfamily.org/keepassgo/internal/filecommit"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

var (
	// ErrNoLocalRevision indicates that the session has no known persisted
	// local image. Prepared saves cannot create files or target WebDAV.
	ErrNoLocalRevision = errors.New("no persisted local vault revision")
	// ErrLocalRevisionChanged indicates that the original file no longer
	// matches the expected path, identity or contents.
	ErrLocalRevisionChanged = errors.New("persisted local vault revision changed")
	// ErrLocalSaveDurability means replacement succeeded but durability
	// was not confirmed. Reconcile before retrying; the target was replaced.
	ErrLocalSaveDurability = errors.New("local vault replaced but durability not confirmed")
)

// PreparedLocalSave is a single-owner transaction for an existing file. Do not
// copy it or use its methods concurrently. The caller hands it from the live
// manager's dispatcher to a worker and retains the reservation through all I/O.
type PreparedLocalSave struct {
	owner       *vaultowner.Owner
	version     vaultowner.Version
	reservation vaultowner.Reservation
	snapshot    *Manager

	source, target, temporary string
	baseline, encoded         []byte
	original                  os.FileInfo
	ready                     bool
}

// LocalSaveResult holds only the successfully persisted encrypted image.
// It does not retain the worker's decoded model or master key.
type LocalSaveResult struct {
	encoded []byte
}

// CaptureLocalSave snapshots the unlocked session on its owning dispatcher
// without touching disk. Reserve the checked version before capture. The
// immutable baseline, not the current lock image, identifies the revision.
func (m *Manager) CaptureLocalSave(owner *vaultowner.Owner, version vaultowner.Version, reservation vaultowner.Reservation) (*PreparedLocalSave, error) {
	if err := owner.CheckWrite(version, reservation); err != nil {
		return nil, err
	}
	if m.locked {
		return nil, ErrLocked
	}
	if m.IsRemote() || m.path == "" || len(m.baseline) == 0 {
		return nil, ErrNoLocalRevision
	}
	snapshot := m.cloneForBackground()
	return &PreparedLocalSave{owner: owner, version: version, reservation: reservation, snapshot: &snapshot}, nil
}

// Stage consumes the snapshot, checks the disk against the captured baseline,
// then encodes and fsyncs a private sibling file. Run it off the dispatcher.
// Call Discard when done, including on error, to release any unrenamed stage.
func (s *PreparedLocalSave) Stage() error {
	m := s.snapshot
	if m == nil {
		return errors.New("local save has no unconsumed snapshot")
	}
	s.snapshot = nil
	defer releaseLocalSaveSnapshot(m)
	if err := s.owner.CheckWrite(s.version, s.reservation); err != nil {
		return err
	}
	source := m.path
	target, err := resolveLocalVaultTarget(source)
	if err != nil {
		return fmt.Errorf("%w: resolve local save target: %w", ErrLocalRevisionChanged, err)
	}
	original, err := checkLocalSaveFile(source, target, nil, m.baseline)
	if err != nil {
		return err
	}
	encoded, err := m.persistableBytes()
	if err != nil {
		return err
	}
	s.temporary, err = stageVaultFile(target, encoded)
	if err != nil {
		return err
	}
	s.source, s.target, s.original = source, target, original
	s.baseline, s.encoded, s.ready = m.baseline, encoded, true
	return nil
}

// Commit attempts publication once, off the dispatcher. The original identity
// (observed during Stage) and exact persisted bytes are checked again, and the
// reservation must still belong to the captured version immediately before
// rename. These are point-in-time checks, not a filesystem compare-and-swap:
// an uncooperative writer can still race check/rename. Owner retirement after
// the final check can also race rename; FinishWrite must reject stale apply.
// On error, no rename occurred unless errors.Is(err, ErrLocalSaveDurability).
func (s *PreparedLocalSave) Commit() (LocalSaveResult, error) {
	return s.commit(filecommit.Replace)
}

func (s *PreparedLocalSave) commit(publish func(string, string) (bool, error)) (LocalSaveResult, error) {
	if !s.ready {
		return LocalSaveResult{}, errors.New("local save has no committable stage")
	}
	s.ready = false
	baseline, encoded := s.baseline, s.encoded
	s.baseline, s.encoded = nil, nil
	if err := s.owner.CheckWrite(s.version, s.reservation); err != nil {
		return LocalSaveResult{}, err
	}
	if _, err := checkLocalSaveFile(s.source, s.target, s.original, baseline); err != nil {
		return LocalSaveResult{}, err
	}
	if err := s.owner.CheckWrite(s.version, s.reservation); err != nil {
		return LocalSaveResult{}, err
	}
	published, err := publish(s.temporary, s.target)
	if !published {
		return LocalSaveResult{}, fmt.Errorf("publish local vault: %w", err)
	}
	s.temporary = ""
	if err != nil {
		return LocalSaveResult{}, fmt.Errorf("%w: %w", ErrLocalSaveDurability, err)
	}
	return LocalSaveResult{encoded: encoded}, nil
}

// Discard abandons the transaction and removes only its unpublished stage.
// Run it off the dispatcher after worker I/O stops. It is safe to repeat,
// including after commit, and a failed removal can be retried.
func (s *PreparedLocalSave) Discard() error {
	if s.snapshot != nil {
		releaseLocalSaveSnapshot(s.snapshot)
		s.snapshot = nil
	}
	s.ready, s.baseline, s.encoded = false, nil, nil
	if s.temporary == "" {
		return nil
	}
	if err := removeVaultStage(s.temporary); err != nil {
		return err
	}
	s.temporary = ""
	return nil
}

// ApplyPreparedLocalSave advances the live session's persisted revision only.
// The caller must apply a successful result to the captured manager in the
// same dispatcher turn as successful FinishWrite for the reservation.
func (m *Manager) ApplyPreparedLocalSave(result LocalSaveResult) {
	if len(result.encoded) != 0 {
		m.setPersistedBytes(result.encoded)
	}
}

func releaseLocalSaveSnapshot(m *Manager) {
	clear(m.key.KeyFileData)
	if m.config != nil {
		clear(m.config.PasskeyVaultKey)
	}
	*m = Manager{}
}

func checkLocalSaveFile(source, target string, expected os.FileInfo, baseline []byte) (os.FileInfo, error) {
	info, err := os.Lstat(target)
	if err != nil {
		return nil, fmt.Errorf("%w: inspect local save target: %w", ErrLocalRevisionChanged, err)
	}
	if !info.Mode().IsRegular() || (expected != nil && !os.SameFile(expected, info)) {
		return nil, ErrLocalRevisionChanged
	}
	// Require file write access as ordinary saves do, without truncation.
	file, err := os.OpenFile(target, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open local save target for verification: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect opened local save target: %w", err)
	}
	if !os.SameFile(info, opened) || opened.Size() != int64(len(baseline)) {
		return nil, ErrLocalRevisionChanged
	}
	image, err := io.ReadAll(io.LimitReader(file, int64(len(baseline))+1))
	if err != nil {
		return nil, fmt.Errorf("read local save target: %w", err)
	}
	if !bytes.Equal(image, baseline) {
		return nil, ErrLocalRevisionChanged
	}
	resolved, err := resolveLocalVaultTarget(source)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve local save target again: %w", ErrLocalRevisionChanged, err)
	}
	if resolved != target {
		return nil, ErrLocalRevisionChanged
	}
	current, err := os.Lstat(target)
	if err != nil {
		return nil, fmt.Errorf("%w: reinspect local save target: %w", ErrLocalRevisionChanged, err)
	}
	if !os.SameFile(opened, current) {
		return nil, ErrLocalRevisionChanged
	}
	return opened, nil
}
