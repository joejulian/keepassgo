package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"git.julianfamily.org/keepassgo/internal/filecommit"
	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/vaultowner"
)

func TestPreparedLocalSavePersistsDetachedModel(t *testing.T) {
	m, owner, version, reservation := newBellagioSave(t)
	original := bytes.Clone(m.baseline)
	m.model.Entries[0].Title = "Bellagio route"
	save := captureBellagioSave(t, m, owner, version, reservation)
	// Mutate the underlying storage directly, so a shallow capture would
	// leak the change into the worker's image.
	m.model.Entries[0].Title = "Mirage route"
	if err := save.Stage(); err != nil {
		t.Fatalf("Stage() = %v, want success", err)
	}
	if got := readBellagioFile(t, m.path); !bytes.Equal(got, original) {
		t.Error("Stage() modified the original file")
	}
	stage := save.temporary
	result, err := save.Commit()
	if err != nil {
		t.Fatalf("Commit() = %v, want success", err)
	}
	if !bytes.Equal(m.baseline, original) {
		t.Error("Commit() modified the live baseline before dispatcher apply")
	}
	var reopened Manager
	if err := reopened.Open(m.path, m.key); err != nil {
		t.Fatalf("Open(committed file) = %v, want success", err)
	}
	if got := reopened.model.Entries[0].Title; got != "Bellagio route" {
		t.Errorf("Open(committed file) title = %q, want Bellagio route", got)
	}
	if err := owner.FinishWrite(reservation, vaultowner.Update{}, nil); err != nil {
		t.Fatalf("FinishWrite() = %v, want success", err)
	}
	m.ApplyPreparedLocalSave(result)
	if !bytes.Equal(m.baseline, reopened.baseline) || m.model.Entries[0].Title != "Mirage route" {
		t.Error("ApplyPreparedLocalSave() should advance only the persisted image")
	}
	if err := save.Discard(); err != nil {
		t.Fatalf("Discard(after commit) = %v, want success", err)
	}
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stat(committed stage) = %v, want not exist", err)
	}
	nextVersion := owner.Snapshot().Version
	nextReservation, err := owner.ReserveWrite(t.Context(), nextVersion)
	if err != nil {
		t.Fatalf("ReserveWrite(next save) = %v, want success", err)
	}
	next := captureBellagioSave(t, m, owner, nextVersion, nextReservation)
	if err := next.Stage(); err != nil {
		t.Errorf("Stage(next save) = %v, want success against updated baseline", err)
	}
}

func TestPreparedLocalSaveRejectsChangedRevision(t *testing.T) {
	tests := []struct {
		name   string
		change func(*testing.T, string, []byte)
	}{
		{name: "in-place edit", change: func(t *testing.T, path string, data []byte) {
			data[len(data)-1] ^= 1
			writeBellagioFile(t, path, data)
		}},
		{name: "replacement with identical bytes", change: func(t *testing.T, path string, data []byte) {
			replacement := filepath.Join(filepath.Dir(path), "mirage.kdbx")
			writeBellagioFile(t, replacement, data)
			if err := os.Rename(replacement, path); err != nil {
				t.Fatalf("Rename(replacement) = %v, want success", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, owner, version, reservation := newBellagioSave(t)
			save := captureBellagioSave(t, m, owner, version, reservation)
			if err := save.Stage(); err != nil {
				t.Fatalf("Stage() = %v, want success", err)
			}
			expected := bytes.Clone(m.baseline)
			tt.change(t, m.path, expected)
			if _, err := save.Commit(); !errors.Is(err, ErrLocalRevisionChanged) {
				t.Errorf("Commit(%s) = %v, want ErrLocalRevisionChanged", tt.name, err)
			}
			if got := readBellagioFile(t, m.path); !bytes.Equal(got, expected) {
				t.Error("Commit() overwrote an external revision")
			}
		})
	}
}

func TestPreparedLocalSaveChecksBaselineBeforeStaging(t *testing.T) {
	m, owner, version, reservation := newBellagioSave(t)
	writeBellagioFile(t, m.path, []byte("Mirage vault revision"))
	save := captureBellagioSave(t, m, owner, version, reservation)
	if err := save.Stage(); !errors.Is(err, ErrLocalRevisionChanged) || save.temporary != "" {
		t.Errorf("Stage(changed baseline) = %v, stage created = %t; want conflict without a stage", err, save.temporary != "")
	}
}

func TestPreparedLocalSaveRejectsRetargetedSymlink(t *testing.T) {
	m, owner, version, reservation := newBellagioSave(t)
	target := m.path
	other := filepath.Join(filepath.Dir(target), "mirage.kdbx")
	writeBellagioFile(t, other, m.baseline)
	link := filepath.Join(filepath.Dir(target), "vault-entrance.kdbx")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("Symlink() unavailable: %v", err)
	}
	m.path = link
	save := captureBellagioSave(t, m, owner, version, reservation)
	if err := save.Stage(); err != nil {
		t.Fatalf("Stage(symlink) = %v, want success", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatalf("Remove(old symlink) = %v, want success", err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatalf("Symlink(new target) = %v, want success", err)
	}
	if _, err := save.Commit(); !errors.Is(err, ErrLocalRevisionChanged) {
		t.Errorf("Commit(retargeted symlink) = %v, want ErrLocalRevisionChanged", err)
	}
	for _, path := range []string{target, other} {
		if got := readBellagioFile(t, path); !bytes.Equal(got, m.baseline) {
			t.Errorf("Commit(retargeted symlink) overwrote %q", path)
		}
	}
}

func TestPreparedLocalSaveFollowsIntermediateLinkBeforeDotDot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not require Unix link/.. traversal semantics")
	}
	m, owner, version, reservation := newBellagioSave(t)
	decoy := m.path
	root := filepath.Dir(decoy)
	inner := filepath.Join(root, "mirage", "counting-room")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatalf("MkdirAll(counting room) = %v, want success", err)
	}
	target := filepath.Join(filepath.Dir(inner), filepath.Base(decoy))
	writeBellagioFile(t, target, m.baseline)
	if err := os.Symlink(inner, filepath.Join(root, "entrance")); err != nil {
		t.Fatalf("Symlink(entrance, counting room) = %v, want success", err)
	}
	t.Chdir(root)
	m.path = "entrance/../" + filepath.Base(decoy)
	m.model.Entries[0].Title = "Mirage vault route"
	save := captureBellagioSave(t, m, owner, version, reservation)
	if err := save.Stage(); err != nil {
		t.Fatalf("Stage(entrance/../bellagio.kdbx) = %v, want success", err)
	}
	result, err := save.Commit()
	if err != nil {
		t.Fatalf("Commit(entrance/../bellagio.kdbx) = %v, want success", err)
	}
	if !bytes.Equal(readBellagioFile(t, target), result.encoded) {
		t.Error("Commit(entrance/../bellagio.kdbx) did not replace the OS-selected file")
	}
	if !bytes.Equal(readBellagioFile(t, decoy), m.baseline) {
		t.Error("Commit(entrance/../bellagio.kdbx) replaced the lexically collapsed decoy")
	}
}

func TestPreparedLocalSaveRenameFailureDoesNotPublish(t *testing.T) {
	m, owner, version, reservation := newBellagioSave(t)
	save := captureBellagioSave(t, m, owner, version, reservation)
	if err := save.Stage(); err != nil {
		t.Fatalf("Stage() = %v, want success", err)
	}
	if err := os.Remove(save.temporary); err != nil {
		t.Fatalf("Remove(stage) = %v, want success", err)
	}
	if _, err := save.Commit(); !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrLocalSaveDurability) {
		t.Errorf("Commit(missing stage) = %v, want prepublication not-exist error", err)
	}
	if got := readBellagioFile(t, m.path); !bytes.Equal(got, m.baseline) {
		t.Error("failed rename modified the original vault")
	}
}

func TestPreparedLocalSaveDiscardsRetiredStage(t *testing.T) {
	m, owner, version, reservation := newBellagioSave(t)
	if _, err := m.CaptureLocalSave(owner, version, vaultowner.Reservation{}); !errors.Is(err, vaultowner.ErrReservation) {
		t.Fatalf("CaptureLocalSave(missing reservation) = %v, want ErrReservation", err)
	}
	save := captureBellagioSave(t, m, owner, version, reservation)
	if err := save.Stage(); err != nil {
		t.Fatalf("Stage() = %v, want success", err)
	}
	stage := save.temporary
	if err := owner.Retire(t.Context(), version); err != nil {
		t.Fatalf("Retire() = %v, want success", err)
	}
	if _, err := save.Commit(); !errors.Is(err, vaultowner.ErrStale) {
		t.Errorf("Commit(retired version) = %v, want ErrStale", err)
	}
	if err := save.Discard(); err != nil {
		t.Fatalf("Discard(retired stage) = %v, want success", err)
	}
	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stat(discarded stage) = %v, want not exist", err)
	}
	if got := readBellagioFile(t, m.path); !bytes.Equal(got, m.baseline) {
		t.Error("Discard() or retired Commit() modified the original vault")
	}
}

func TestPreparedLocalSaveReportsDurabilityAfterRename(t *testing.T) {
	m, owner, version, reservation := newBellagioSave(t)
	save := captureBellagioSave(t, m, owner, version, reservation)
	if err := save.Stage(); err != nil {
		t.Fatalf("Stage() = %v, want success", err)
	}
	staged := readBellagioFile(t, save.temporary)
	syncErr := errors.New("Bellagio directory sync failed")
	result, err := save.commit(func(staged, target string) (bool, error) {
		published, err := filecommit.Replace(staged, target)
		if err != nil {
			return published, err
		}
		return true, syncErr
	})
	if !errors.Is(err, ErrLocalSaveDurability) || !errors.Is(err, syncErr) {
		t.Errorf("Commit(directory sync fails) = %v, want durability and sync errors", err)
	}
	if save.temporary != "" {
		t.Error("Commit(directory sync fails) retained ownership of the published stage")
	}
	m.ApplyPreparedLocalSave(result)
	if bytes.Equal(m.baseline, staged) {
		t.Error("durability failure advanced the live baseline")
	}
	if err := save.Discard(); err != nil {
		t.Fatalf("Discard(after rename and sync failure) = %v, want success", err)
	}
	if got := readBellagioFile(t, m.path); !bytes.Equal(got, staged) {
		t.Error("directory sync failure did not leave the staged image published")
	}
}

func newBellagioSave(t *testing.T) (*Manager, *vaultowner.Owner, vaultowner.Version, vaultowner.Reservation) {
	t.Helper()
	m := &Manager{}
	if err := m.Create(vault.Model{Entries: []vault.Entry{{Title: "Bellagio vault"}}}, vault.MasterKey{Password: "Ocean's Eleven"}); err != nil {
		t.Fatalf("Create(Bellagio) = %v, want success", err)
	}
	if err := m.SaveAs(filepath.Join(t.TempDir(), "bellagio.kdbx")); err != nil {
		t.Fatalf("SaveAs(Bellagio) = %v, want success", err)
	}
	owner := vaultowner.New()
	if err := owner.Attach(t.Context(), owner.Snapshot().Version, vaultowner.Update{Dirty: true}); err != nil {
		t.Fatalf("Attach(Bellagio) = %v, want success", err)
	}
	version := owner.Snapshot().Version
	reservation, err := owner.ReserveWrite(t.Context(), version)
	if err != nil {
		t.Fatalf("ReserveWrite(Bellagio) = %v, want success", err)
	}
	return m, owner, version, reservation
}

func captureBellagioSave(t *testing.T, m *Manager, owner *vaultowner.Owner, version vaultowner.Version, reservation vaultowner.Reservation) *PreparedLocalSave {
	t.Helper()
	save, err := m.CaptureLocalSave(owner, version, reservation)
	if err != nil {
		t.Fatalf("CaptureLocalSave(Bellagio) = %v, want success", err)
	}
	t.Cleanup(func() {
		if err := save.Discard(); err != nil {
			t.Errorf("Discard(Bellagio) = %v, want success", err)
		}
	})
	return save
}

func readBellagioFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v, want success", path, err)
	}
	return data
}

func writeBellagioFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile(%q) = %v, want success", path, err)
	}
}
