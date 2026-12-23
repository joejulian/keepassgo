package platform

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxDocumentExportBytes is the largest payload accepted by a one-shot export.
const MaxDocumentExportBytes = 10 << 20

const documentExportChunk = 32 << 10

var (
	ErrDocumentExportUnavailable = errors.New("new document export is unavailable")
	ErrDocumentExportInvalidName = errors.New("invalid new document name")
	ErrDocumentExportBusy        = errors.New("new document export is busy")
	ErrDocumentExportLaunch      = errors.New("could not launch the new document picker")
	ErrDocumentExportCancelled   = errors.New("new document selection was cancelled")
	ErrDocumentExportTooLarge    = errors.New("new document export payload is too large")
	ErrDocumentExportUsed        = errors.New("new document export is already used")
	// ErrDocumentExportPartial means a document may exist, but the export
	// did not confirm a successful close. It may be empty, partial, or whole.
	ErrDocumentExportPartial = errors.New("a new document may exist without a confirmed export")
)

// NewDocumentExport is a one-shot acknowledgement for a document the Android
// picker has already created. It contains no caller-accessible URI or path.
type NewDocumentExport struct {
	request *documentExportRequest
}

// Write acknowledges the export and waits for a successful provider close.
// Do not modify payload until Write returns. The selection context and ctx
// can both cancel the write. Cancellation cannot undo an in-flight operation.
func (e *NewDocumentExport) Write(ctx context.Context, payload []byte) error {
	if e == nil || e.request == nil {
		return ErrDocumentExportUsed
	}
	r := e.request
	b := r.broker
	b.mu.Lock()
	if r.phase != exportReady {
		err := r.err
		b.mu.Unlock()
		if err != nil {
			return err
		}
		return ErrDocumentExportUsed
	}
	if err := ctx.Err(); err != nil {
		r.finish(err, true)
		b.mu.Unlock()
		r.cancelActivity()
		return r.result()
	}
	if r.contextDone() {
		b.mu.Unlock()
		<-r.done // The selection context callback reports the reason.
		return r.result()
	}
	if len(payload) > MaxDocumentExportBytes {
		r.finish(ErrDocumentExportTooLarge, true)
		b.mu.Unlock()
		r.cancelActivity()
		return r.result()
	}
	r.payload = payload
	r.writeDone = ctx.Done()
	r.stopWrite = context.AfterFunc(ctx, func() { r.retire(exportAny, ctx.Err()) })
	r.advance(exportWriting, 2*time.Minute)
	b.mu.Unlock()

	if err := b.ack(r.id); err != nil {
		r.retire(exportWriting, ErrDocumentExportPartial)
	}
	<-r.done
	return r.result()
}

// Cancel abandons an unused or in-flight export without deleting the document.
func (e *NewDocumentExport) Cancel() {
	if e != nil && e.request != nil {
		e.request.retire(exportAny, context.Canceled)
	}
}

type documentExportPhase uint8

const (
	exportAny documentExportPhase = iota
	exportLaunching
	exportPicking
	exportReady
	exportWriting
	exportDone
)

type documentExportReport uint8

const (
	exportReportBusy documentExportReport = iota
	exportReportLaunchFailed
	exportReportPickerCancelled
	exportReportInterrupted
	exportReportClosed
)

type documentExportBroker struct {
	launch func(id int64, name string) error
	ack    func(id int64) error
	cancel func(id int64)

	mu     sync.Mutex
	next   int64
	active *documentExportRequest
}

// Mutable fields belong to the broker mutex. The payload is borrowed only
// while Write is outstanding and is copied into Java a single chunk at a time.
type documentExportRequest struct {
	broker *documentExportBroker
	id     int64
	ready  chan struct{}
	done   chan struct{}

	phase         documentExportPhase
	timer         *time.Timer
	selectionDone <-chan struct{}
	writeDone     <-chan struct{}
	stopSelection func() bool
	stopWrite     func() bool
	payload       []byte
	offset        int
	err           error
}

func (b *documentExportBroker) choose(ctx context.Context, name string) (*NewDocumentExport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validDocumentExportName(name) {
		return nil, ErrDocumentExportInvalidName
	}
	b.mu.Lock()
	if b.active != nil {
		b.mu.Unlock()
		return nil, ErrDocumentExportBusy
	}
	b.next++
	r := &documentExportRequest{
		broker: b, id: b.next, ready: make(chan struct{}), done: make(chan struct{}),
		selectionDone: ctx.Done(),
	}
	b.active = r
	r.stopSelection = context.AfterFunc(ctx, func() { r.retire(exportAny, ctx.Err()) })
	r.advance(exportLaunching, 15*time.Second)
	b.mu.Unlock()

	if err := b.launch(r.id, name); err != nil {
		r.retire(exportAny, ErrDocumentExportLaunch)
	}
	select {
	case <-r.ready:
	case <-r.done:
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.phase == exportReady && !r.contextDone() {
		return &NewDocumentExport{request: r}, nil
	}
	if r.phase != exportDone {
		// Only the selection context can be done while the request is ready.
		return nil, errors.Join(ErrDocumentExportPartial, ctx.Err())
	}
	return nil, r.err
}

func validDocumentExportName(name string) bool {
	return len(name) <= 255 && utf8.ValidString(name) && strings.TrimSpace(name) != "" &&
		name != "." && name != ".." && !strings.ContainsAny(name, "/\\") &&
		strings.IndexFunc(name, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) < 0
}

func (r *documentExportRequest) contextDone() bool {
	select {
	case <-r.selectionDone:
		return true
	case <-r.writeDone:
		return true
	default:
		return false
	}
}

func (r *documentExportRequest) advance(phase documentExportPhase, limit time.Duration) {
	if r.timer != nil {
		r.timer.Stop()
	}
	r.phase = phase
	r.timer = time.AfterFunc(limit, func() { r.retire(phase, context.DeadlineExceeded) })
}

func (r *documentExportRequest) result() error {
	r.broker.mu.Lock()
	defer r.broker.mu.Unlock()
	return r.err
}

func (r *documentExportRequest) retire(expected documentExportPhase, err error) {
	b := r.broker
	b.mu.Lock()
	if r.phase == exportDone || (expected != exportAny && r.phase != expected) {
		b.mu.Unlock()
		return
	}
	r.finish(err, r.phase >= exportPicking)
	b.mu.Unlock()
	r.cancelActivity()
}

func (r *documentExportRequest) cancelActivity() {
	if r.broker.cancel != nil {
		r.broker.cancel(r.id)
	}
}

func (r *documentExportRequest) finish(err error, partial bool) {
	if partial && !errors.Is(err, ErrDocumentExportPartial) {
		err = errors.Join(ErrDocumentExportPartial, err)
	}
	r.err = err
	r.phase = exportDone
	r.payload = nil
	r.timer.Stop()
	r.stopSelection()
	if r.stopWrite != nil {
		r.stopWrite()
	}
	r.broker.active = nil
	close(r.done)
}

func (b *documentExportBroker) inPhase(id int64, phase documentExportPhase) *documentExportRequest {
	r := b.active
	if r == nil || r.id != id || r.phase != phase || r.contextDone() {
		return nil
	}
	return r
}

// requestActive lets Android clean up a pre-write request if cancellation
// dispatch is lost. It does not authorize provider I/O.
func (b *documentExportBroker) requestActive(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.active
	return r != nil && r.id == id && !r.contextDone()
}

func (b *documentExportBroker) pickerStarting(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.inPhase(id, exportLaunching)
	if r == nil {
		return false
	}
	// From this point Android may create a document before delivering a result.
	r.advance(exportPicking, 5*time.Minute)
	return true
}

func (b *documentExportBroker) pickerReady(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.inPhase(id, exportPicking)
	if r == nil {
		return false
	}
	r.advance(exportReady, 30*time.Second)
	close(r.ready)
	return true
}

func (b *documentExportBroker) providerActive(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inPhase(id, exportWriting) != nil
}

// The sink must be a bounded memory copy, never a provider call. Holding the
// lock lets Write return on cancellation without leaving Java access to payload.
func (b *documentExportBroker) chunk(id int64, copyChunk func([]byte) bool) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.inPhase(id, exportWriting)
	if r == nil {
		return -1
	}
	n := min(len(r.payload)-r.offset, documentExportChunk)
	if n > 0 {
		if !copyChunk(r.payload[r.offset : r.offset+n]) {
			return -1
		}
		r.offset += n
	}
	return n
}

func (b *documentExportBroker) report(id int64, report documentExportReport) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.active
	if r == nil || r.id != id || r.contextDone() {
		return
	}
	switch report {
	case exportReportBusy:
		if r.phase == exportLaunching {
			r.finish(ErrDocumentExportBusy, false)
		}
	case exportReportLaunchFailed:
		if r.phase == exportLaunching || r.phase == exportPicking {
			r.finish(ErrDocumentExportLaunch, false)
		}
	case exportReportPickerCancelled:
		if r.phase == exportPicking {
			r.finish(ErrDocumentExportCancelled, false)
		}
	case exportReportInterrupted:
		if r.phase >= exportPicking {
			r.finish(ErrDocumentExportPartial, true)
		} else {
			r.finish(ErrDocumentExportLaunch, false)
		}
	case exportReportClosed:
		r.completeProviderClose()
	}
}

func (r *documentExportRequest) completeProviderClose() {
	if r.phase != exportWriting {
		return
	}
	if r.offset != len(r.payload) {
		r.finish(ErrDocumentExportPartial, true)
		return
	}
	r.finish(nil, false)
}
