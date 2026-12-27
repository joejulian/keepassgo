package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

var (
	ErrDocumentReadCancelled = errors.New("document selection cancelled")
	ErrDocumentPickerLaunch  = errors.New("could not start the Android document picker")
	ErrDocumentPickerResult  = errors.New("no selection returned by the Android document picker")
	ErrDocumentReadGrant     = errors.New("selected document did not provide usable read access")
	ErrDocumentProviderOpen  = errors.New("could not open the selected file from its Android document provider")
	ErrDocumentReadStream    = errors.New("could not read the selected Android document")
	ErrDocumentReadBusy      = errors.New("the Android document reader is still busy")
)

// DocumentReadOptions configures a one-shot read, not a write or persistent grant.
type DocumentReadOptions struct {
	// MIMEType is a single media type or wildcard such as image/*. Empty means */*.
	MIMEType string
}

func documentMIMEType(options DocumentReadOptions) (string, error) {
	value := options.MIMEType
	if value == "" || value == "*/*" {
		return "*/*", nil
	}
	major, minor, ok := strings.Cut(value, "/")
	if len(value) > 127 || !ok || !documentMIMEToken(major) || minor != "*" && !documentMIMEToken(minor) {
		return "", errors.New("document picker requires one bounded MIME type")
	}
	return strings.ToLower(value), nil
}

func documentMIMEToken(token string) bool {
	if token == "" {
		return false
	}
	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$&^_.+-"
	for i := range len(token) {
		if strings.IndexByte(allowed, token[i]) < 0 {
			return false
		}
	}
	return true
}

type documentReadPhase uint8

const (
	documentPickerLaunching documentReadPhase = iota
	documentPickerTransition
	documentProviderOpening
)

type documentReadResult struct {
	file io.ReadCloser
	err  error
}

type documentReadRequest struct {
	progress   chan documentReadPhase
	result     chan documentReadResult
	phase      documentReadPhase // Protected by the broker mutex.
	delivering bool              // Protected by the broker mutex.
	ctx        context.Context   // The JNI callback cannot receive a Go context directly.
}

// documentReadBroker transfers at most one owned stream to the waiting Go
// worker. Cancellation and callbacks serialize their ownership changes here.
type documentReadBroker struct {
	mu      sync.Mutex
	next    int64
	pending map[int64]*documentReadRequest
}

func (b *documentReadBroker) begin(ctx context.Context) (int64, *documentReadRequest) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = make(map[int64]*documentReadRequest)
	}
	if len(b.pending) != 0 {
		return 0, nil
	}
	b.next++
	// There are at most two progress events and one terminal event per request.
	request := &documentReadRequest{ctx: ctx, progress: make(chan documentReadPhase, 2), result: make(chan documentReadResult, 1)}
	b.pending[b.next] = request
	return b.next, request
}

// progress acknowledges a new phase only while the Go request is active.
func (b *documentReadBroker) progress(id int64, phase documentReadPhase) bool {
	if phase != documentPickerTransition && phase != documentProviderOpening {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	request := b.pending[id]
	if request == nil || request.delivering || phase <= request.phase || request.ctx.Err() != nil {
		return false
	}
	request.phase = phase
	request.progress <- phase // The buffer can hold both distinct advances.
	return true
}

// providerActive rechecks admission at each Java worker boundary without
// holding the broker lock during any provider call.
func (b *documentReadBroker) providerActive(id int64) bool {
	return b.activeInPhase(id, documentProviderOpening)
}

// activeInPhase checks admission without acknowledging a phase transition.
func (b *documentReadBroker) activeInPhase(id int64, phase documentReadPhase) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	request := b.pending[id]
	return request != nil && request.phase == phase && !request.delivering && request.ctx.Err() == nil
}

// complete calls acquire only if the request still owns the result slot.
// This lets JNI keep its descriptor when a callback is stale.
func (b *documentReadBroker) complete(id int64, acquire func(context.Context) documentReadResult) bool {
	b.mu.Lock()
	request := b.pending[id]
	if request == nil || request.delivering || request.ctx.Err() != nil {
		b.mu.Unlock()
		return false
	}
	request.delivering = true
	b.mu.Unlock()

	// Descriptor validation may enter the provider's filesystem. Never
	// hold the broker lock across it; cancellation may retire this slot.
	result := acquire(request.ctx)
	b.mu.Lock()
	if b.pending[id] == request {
		delete(b.pending, id)
		request.result <- result
		b.mu.Unlock()
		return true
	}
	b.mu.Unlock()
	if result.file != nil {
		_ = result.file.Close()
	}
	return false
}

func (b *documentReadBroker) fail(id int64, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if request := b.pending[id]; request != nil && request.ctx.Err() == nil {
		delete(b.pending, id)
		request.result <- documentReadResult{err: err}
	}
}

func (b *documentReadBroker) release(id int64, request *documentReadRequest) {
	b.mu.Lock()
	delete(b.pending, id)
	b.mu.Unlock()
	// After removing the slot there can be no new producer. If cancellation
	// won the select, release an already-queued stream ourselves.
	select {
	case result := <-request.result:
		if result.file != nil {
			_ = result.file.Close() // Cancellation is deliberately quiet.
		}
	default:
	}
}

func (r *documentReadRequest) wait(ctx context.Context, launch, selection, open time.Duration) (io.ReadCloser, error) {
	timer := time.NewTimer(launch)
	defer timer.Stop()
	phase := documentPickerLaunching
	phaseError := ErrDocumentPickerLaunch
	advance := func(next documentReadPhase) bool {
		if next <= phase {
			return false
		}
		phase = next
		if next == documentProviderOpening {
			phaseError = ErrDocumentProviderOpen
			timer.Reset(open)
		} else {
			phaseError = ErrDocumentPickerResult
			timer.Reset(selection)
		}
		return true
	}
wait:
	for {
		select {
		case result := <-r.result:
			return result.file, result.err
		case <-ctx.Done():
			return nil, ctx.Err()
		case next := <-r.progress:
			advance(next)
		case <-timer.C:
			// A ready result or genuine phase advance wins a racing
			// timeout. Stale/duplicate progress must never disarm it.
			for {
				select {
				case result := <-r.result:
					return result.file, result.err
				case next := <-r.progress:
					if advance(next) {
						continue wait
					}
				default:
					return nil, fmt.Errorf("%w: %w", phaseError, context.DeadlineExceeded)
				}
			}
		}
	}
}
