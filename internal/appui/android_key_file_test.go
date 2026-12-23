package appui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/session"
)

type testKeyDocument struct {
	io.Reader
	name   string
	closed bool
	buffer []byte
}

func (d *testKeyDocument) Name() string { return d.name }
func (d *testKeyDocument) Read(p []byte) (int, error) {
	if d.buffer == nil {
		d.buffer = p
	}
	return d.Reader.Read(p)
}

func (d *testKeyDocument) Close() error {
	d.closed = true
	return nil
}

func TestAndroidKeyFileReadBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		err  error
	}{
		{name: "empty", err: errKeyFileEmpty},
		{name: "limit", size: maxAndroidKeyFileBytes},
		{name: "oversize", size: maxAndroidKeyFileBytes + 1, err: errKeyFileTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.NewReader(strings.Repeat("D", tc.size))
			doc := &testKeyDocument{Reader: src, name: "Downloads/Danny\u202E\n.key"}
			got := readPickedKeyFile(t.Context(), func(context.Context) (io.ReadCloser, error) { return doc, nil })
			defer got.wipe()
			if !doc.closed || !errors.Is(got.err, tc.err) {
				t.Fatalf("readPickedKeyFile(%d): closed=%t err=%v, want closed and %v", tc.size, doc.closed, got.err, tc.err)
			}
			if tc.err != nil {
				if got.data != nil || got.name != "" {
					t.Error("readPickedKeyFile(invalid document) retained bytes or a name, want neither")
				}
				if !keyFileBytesCleared(doc.buffer) {
					t.Error("readPickedKeyFile(invalid document) left bytes in its read buffer, want zeros")
				}
			} else if len(got.data) != tc.size || got.name != "Danny.key" {
				t.Errorf("readPickedKeyFile(%d): length=%d name=%q, want length=%d and Danny.key", tc.size, len(got.data), got.name, tc.size)
			}
		})
	}
}

func TestAndroidKeyFileCancellationKeepsOnlySameTarget(t *testing.T) {
	f := &androidKeyFiles{viewReady: true}
	target := keyFileTarget{kind: keyFileOpenLocal, path: "Bellagio.kdbx"}
	f.setTarget(target)

	prior := []byte("Ocean")
	_, first := f.beginPick()
	f.publishPick(first, pickedKeyFile{name: "Ocean.key", data: prior})
	if err := f.applyPick(); err != nil {
		t.Fatalf("applyPick(initial selection) = %v, want nil", err)
	}

	_, second := f.beginPick()
	f.setBackground(true) // Android's document UI can cover the activity.
	f.publishPick(second, readPickedKeyFile(t.Context(), func(context.Context) (io.ReadCloser, error) {
		return nil, fmt.Errorf("picker: %w", errKeyFilePickCancelled)
	}))
	if err := f.applyPick(); err != nil {
		t.Fatalf("applyPick(background cancellation) = %v, want nil", err)
	}
	f.setBackground(false)
	if err := f.applyPick(); err != nil || f.selection.name != "Ocean.key" || string(prior) != "Ocean" {
		t.Errorf("applyPick(same target, cancelled) = %v, selected=%t, want prior selection without error", err, f.selection.name == "Ocean.key")
	}

	_, third := f.beginPick()
	f.setTarget(keyFileTarget{kind: keyFileOpenLocal, path: "Mirage.kdbx"})
	f.setTarget(target) // A -> B -> A must still invalidate the old request.
	late := []byte("Rusty")
	f.publishPick(third, pickedKeyFile{name: "Rusty.key", data: late})
	if err := f.applyPick(); err != nil {
		t.Fatalf("applyPick(stale completion) = %v, want nil", err)
	}
	if f.selection.data != nil || !keyFileBytesCleared(prior) || !keyFileBytesCleared(late) {
		t.Error("applyPick(after target changed and returned) retained key material, want none")
	}
}

func TestAndroidKeyFileViewAndWorkerOwnership(t *testing.T) {
	f := &androidKeyFiles{viewReady: true}
	f.setTarget(keyFileTarget{kind: keyFileUnlock, path: "Bellagio.kdbx"})
	prior := []byte("Bash")
	_, request := f.beginPick()
	f.publishPick(request, pickedKeyFile{name: "Bash.key", data: prior})
	if err := f.applyPick(); err != nil {
		t.Fatalf("applyPick(Bash.key) = %v, want nil", err)
	}
	work, use, err := f.keyFor(keyFileUnlock)
	if err != nil || use == nil || !bytes.Equal(work, prior) {
		t.Fatalf("keyFor(Unlock with selection): err=%v, got usable clone=%t, want usable clone", err, use != nil && bytes.Equal(work, prior))
	}
	defer clear(work)
	prepared := bytes.Clone(work)
	f.holdPrepared(use, prepared)
	f.setView(true) // Even a valid replacement is a new view generation.
	if !keyFileBytesCleared(prior) || !keyFileBytesCleared(prepared) || string(work) != "Bash" {
		t.Error("setView(replacement) must wipe selection and prepared bytes, leaving the worker's private input alone")
	}
	if _, ok := f.claimUse(use); ok {
		t.Error("claimUse(old view) succeeded, want rejection")
	}
	late := bytes.Clone(work)
	f.holdPrepared(use, late)
	if !keyFileBytesCleared(late) {
		t.Error("holdPrepared(stale worker) retained key bytes, want wiped")
	}
}

func TestAndroidKeyFileRejectsCrossActionUse(t *testing.T) {
	f := &androidKeyFiles{viewReady: true}
	f.setTarget(keyFileTarget{kind: keyFileOpenLocal, path: "Bellagio.kdbx"})
	_, request := f.beginPick()
	f.publishPick(request, pickedKeyFile{name: "Rusty.key", data: []byte("Rusty")})
	if err := f.applyPick(); err != nil {
		t.Fatalf("applyPick(Rusty.key) = %v, want nil", err)
	}
	defer f.clear()
	if data, _, err := f.keyFor(keyFileCreate); data != nil || !errors.Is(err, errKeyFileWrongTarget) {
		t.Errorf("keyFor(Create with Open selection): got key=%t err=%v, want no key and wrong-target error", data != nil, err)
	}
	f.setBackground(true)
	f.setBackground(false)
	if f.selection.data != nil {
		t.Error("setBackground(no picker active) retained key material, want none")
	}
}

func TestAndroidKeyFileVaultLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, password string
	}{
		{name: "key_only"},
		{name: "composite", password: "eleven-person-crew"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "Bellagio.kdbx")
			u := newUIWithState("phone", &session.Manager{}, statePaths{})
			u.saveAsPath.SetText(path)
			u.keyFilePath.SetText("/Downloads/Heist.key") // Must not be read on Android.
			u.androidKeyFiles = &androidKeyFiles{viewReady: true, choose: func(context.Context) (io.ReadCloser, error) {
				return &testKeyDocument{Reader: strings.NewReader("Ocean's blueprint"), name: "Heist.key"}, nil
			}}
			t.Cleanup(u.androidKeyFiles.clear)
			signal := make(chan struct{}, 1)
			u.invalidate = func() {
				select {
				case signal <- struct{}{}:
				default:
				}
			}
			pick := func() []byte {
				t.Helper()
				u.startAndroidKeyFilePicker()
				timeout := time.NewTimer(5 * time.Second)
				defer timeout.Stop()
				for u.androidKeyFilePickerPending() {
					select {
					case <-signal:
						u.applyAndroidKeyFilePick()
					case <-timeout.C:
						t.Fatal("startAndroidKeyFilePicker(Heist.key) did not complete")
					}
				}
				name, pending, _ := u.androidKeyFiles.presentation()
				if name != "Heist.key" || pending {
					t.Fatalf("applyAndroidKeyFilePick: name=%q pending=%t, want Heist.key and no pending request", name, pending)
				}
				u.masterPassword.SetText(tc.password)
				return u.androidKeyFiles.selection.data
			}

			createBytes := pick()
			if err := u.createVaultAction(); err != nil || !keyFileBytesCleared(createBytes) {
				t.Fatalf("createVaultAction(%s): err=%v wiped=%t, want success and a wiped selection", tc.name, err, keyFileBytesCleared(createBytes))
			}
			if err := u.lockAction(); err != nil {
				t.Fatalf("lockAction(after create) error = %v, want nil", err)
			}
			u.switchToLifecycleSelection("local")
			u.setSelectedVaultPath(path)

			staleBytes := pick()
			u.startOpenVaultAction()
			stale := waitForBackgroundResult(t, u)
			u.setSelectedVaultPath(filepath.Join(filepath.Dir(path), "Mirage.kdbx"))
			u.setSelectedVaultPath(path)
			u.applyBackgroundResult(stale)
			if u.hasOpenVault() || !keyFileBytesCleared(staleBytes) {
				t.Fatal("applying a prepared open after a target round trip opened the vault or retained the old selection")
			}

			openBytes := pick()
			u.startOpenVaultAction()
			u.applyNextBackgroundResult(t)
			if u.state.ErrorMessage != "" || !u.hasOpenVault() || !keyFileBytesCleared(openBytes) {
				t.Fatalf("startOpenVaultAction(%s): error=%q open=%t wiped=%t, want successful open and a wiped selection", tc.name, u.state.ErrorMessage, u.hasOpenVault(), keyFileBytesCleared(openBytes))
			}
			if err := u.state.Save(); err != nil {
				t.Fatalf("Save(after worker cleanup) error = %v, want nil", err)
			}
			if err := u.lockAction(); err != nil {
				t.Fatalf("lockAction(after open) error = %v, want nil", err)
			}
			if tc.password != "" {
				pick()
				u.masterPassword.SetText("")
				u.startUnlockAction()
				u.applyNextBackgroundResult(t)
				if !u.isVaultLocked() {
					t.Fatal("startUnlockAction(composite without password) unlocked the vault, want it locked")
				}
			}

			unlockBytes := pick()
			u.startUnlockAction()
			u.applyNextBackgroundResult(t)
			if u.state.ErrorMessage != "" || u.isVaultLocked() || !keyFileBytesCleared(unlockBytes) {
				t.Fatalf("startUnlockAction(%s): error=%q locked=%t wiped=%t, want unlocked and a wiped selection", tc.name, u.state.ErrorMessage, u.isVaultLocked(), keyFileBytesCleared(unlockBytes))
			}
			if err := u.lockAction(); err != nil {
				t.Errorf("lockAction(after unlock cleanup) error = %v, want nil", err)
			}
		})
	}
}

func keyFileBytesCleared(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}
