package appui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
)

const maxAndroidKeyFileBytes = 1 << 20

var (
	errKeyFilePickCancelled = errors.New("key file selection cancelled")
	errKeyFileEmpty         = errors.New("key file is empty")
	errKeyFileTooLarge      = errors.New("key file exceeds 1 MiB")
	errKeyFileUnreadable    = errors.New("could not read the selected key file")
	errKeyFileWrongTarget   = errors.New("selected key file belongs to a different vault action; clear the vault selection before choosing a key file for a new vault")
	errKeyFileExpired       = errors.New("key file selection expired; choose the file again")
)

// chooseKeyDocument is the app's one-shot input, not a filesystem path or an
// Android grant. Its adapter translates platform cancellation at the boundary.
type chooseKeyDocument func(context.Context) (io.ReadCloser, error)

type keyFileAction uint8

const (
	keyFileOpenLocal keyFileAction = iota + 1
	keyFileCreate
	keyFileUnlock
	keyFileOpenRemote
)

type keyFileTarget struct {
	kind                         keyFileAction
	path, baseURL, remotePath    string
	profileID, credentialEntryID string
	username                     string
}

type pickedKeyFile struct {
	name string
	data []byte
	err  error
}

func (p *pickedKeyFile) wipe() {
	clear(p.data[:cap(p.data)])
	*p = pickedKeyFile{}
}

type keyFilePick struct {
	cancel   context.CancelFunc
	deadline time.Time
	result   *pickedKeyFile
}

type keyFileUse struct {
	prepared []byte
}

// androidKeyFiles is shared by the Gio window, Android lifecycle callbacks and
// workers. Target and view transitions revoke the outstanding request/use by
// identity, including A -> B -> A and same-target view recreation.
type androidKeyFiles struct {
	choose chooseKeyDocument

	mu         sync.Mutex
	viewReady  bool
	background bool
	target     keyFileTarget
	pending    *keyFilePick
	selection  pickedKeyFile
	use        *keyFileUse
}

func (f *androidKeyFiles) setView(valid bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.viewReady = valid
	f.clearLocked()
}

func (f *androidKeyFiles) setBackground(background bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.background = background
	// The system picker itself can stop the Gio activity. Keep the prior
	// selection suspended until that bounded request returns to this view.
	if background && f.pending == nil {
		f.clearLocked()
	}
}

func (f *androidKeyFiles) setTarget(target keyFileTarget) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.target != target {
		f.clearLocked()
		f.target = target
	}
}

func (f *androidKeyFiles) clear() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearLocked()
}

func (f *androidKeyFiles) clearLocked() {
	f.selection.wipe()
	if f.pending != nil {
		f.pending.cancel()
		if f.pending.result != nil {
			f.pending.result.wipe()
		}
		f.pending = nil
	}
	if f.use != nil {
		clear(f.use.prepared)
		f.use.prepared = nil
		f.use = nil
	}
}

func (f *androidKeyFiles) presentation() (name string, pending, ready bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.selection.name, f.pending != nil, f.viewReady && !f.background
}

func (f *androidKeyFiles) canRemove() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.selection.data != nil || f.selection.err != nil
}

func (f *androidKeyFiles) beginPick() (context.Context, *keyFilePick) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.viewReady || f.background || f.target.kind == 0 || f.pending != nil || f.use != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	deadline, _ := ctx.Deadline()
	f.pending = &keyFilePick{cancel: cancel, deadline: deadline}
	return ctx, f.pending
}

func (f *androidKeyFiles) expirePick(request *keyFilePick) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending != request {
		return
	}
	f.clearLocked()
	f.selection.err = errKeyFileExpired
}

func (f *androidKeyFiles) publishPick(request *keyFilePick, result pickedKeyFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending != request {
		result.wipe()
		return
	}
	request.result = &result
}

func (f *androidKeyFiles) applyPick() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.background || f.pending == nil {
		return nil
	}
	request := f.pending
	if !time.Now().Before(request.deadline) {
		f.clearLocked()
		f.selection.err = errKeyFileExpired
		return errKeyFileExpired
	}
	if request.result == nil {
		return nil
	}
	f.pending = nil
	request.cancel()
	result := *request.result
	request.result = nil
	if errors.Is(result.err, errKeyFilePickCancelled) {
		result.wipe()
		return nil
	}
	// A failed replacement is not a cancellation. Don't let an old key or
	// a password-only submission stand in for the file the user just chose.
	f.selection.wipe()
	f.selection = result
	return result.err
}

func (f *androidKeyFiles) keyFor(action keyFileAction) ([]byte, *keyFileUse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.background || !f.viewReady || f.pending != nil || f.use != nil {
		return nil, nil, errKeyFileExpired
	}
	if f.selection.err != nil {
		return nil, nil, f.selection.err
	}
	if f.selection.data == nil {
		return nil, nil, nil
	}
	if action != f.target.kind {
		return nil, nil, errKeyFileWrongTarget
	}
	f.use = new(keyFileUse)
	return bytes.Clone(f.selection.data), f.use, nil
}

// holdPrepared owns a clone made by session.Prepare*. The worker must not
// read it after handing it off. Only the UI can claim it for ApplyPrepared*.
func (f *androidKeyFiles) holdPrepared(use *keyFileUse, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if use == nil || f.use != use {
		clear(data)
		return
	}
	use.prepared = data
}

func (f *androidKeyFiles) claimUse(use *keyFileUse) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if use == nil || f.use != use {
		return nil, false
	}
	f.use = nil
	prepared := use.prepared
	use.prepared = nil
	return prepared, true
}

func readPickedKeyFile(ctx context.Context, choose chooseKeyDocument) pickedKeyFile {
	doc, err := choose(ctx)
	if doc != nil {
		// A read-only document has no writes to flush. Never surface provider
		// diagnostics (which can contain private paths or URIs).
		defer doc.Close()
	}
	if errors.Is(err, errKeyFilePickCancelled) {
		return pickedKeyFile{err: errKeyFilePickCancelled}
	}
	if err != nil || doc == nil || ctx.Err() != nil {
		return pickedKeyFile{err: errKeyFileUnreadable}
	}

	// One allocation with one guard byte. Growing a buffer would leave
	// old backing arrays containing copies we can no longer wipe.
	buf := make([]byte, maxAndroidKeyFileBytes+1)
	defer func() { clear(buf) }()
	total := 0
	for total < len(buf) && ctx.Err() == nil {
		n, err := doc.Read(buf[total:])
		total += n
		switch {
		case total == len(buf):
			return pickedKeyFile{err: errKeyFileTooLarge}
		case errors.Is(err, io.EOF):
			if total == 0 {
				return pickedKeyFile{err: errKeyFileEmpty}
			}
			name := "Key file"
			if named, ok := doc.(interface{ Name() string }); ok {
				name = keyFileDisplayName(named.Name())
			}
			result := pickedKeyFile{name: name, data: buf[:total]}
			buf = nil // Transfer the only backing array to the result.
			return result
		case err != nil || n == 0:
			return pickedKeyFile{err: errKeyFileUnreadable}
		}
	}
	return pickedKeyFile{err: errKeyFileUnreadable}
}

func keyFileDisplayName(name string) string {
	name = name[strings.LastIndexAny(name, "/\\")+1:]
	var display strings.Builder
	for _, r := range name {
		if display.Len() >= 120 {
			break
		}
		if !unicode.IsControl(r) && !unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			display.WriteRune(r)
		}
	}
	if name := strings.TrimSpace(display.String()); name != "" && name != "." && name != ".." {
		return name
	}
	return "Key file"
}
