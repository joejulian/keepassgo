package platform

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

// ErrDocumentReadCancelled is a quiet dismissal, distinct from a provider failure.
var ErrDocumentReadCancelled = errors.New("document selection cancelled")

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
	for i := range len(token) {
		b := token[i]
		if !('a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' ||
			strings.IndexByte("!#$&^_.+-", b) >= 0) {
			return false
		}
	}
	return true
}

type documentReadPhase uint8

const (
	documentPickerVisible documentReadPhase = iota + 1
	documentProviderOpening
)

type documentReadResult struct {
	file io.ReadCloser
	err  error
}

type documentReadRequest struct {
	progress   chan documentReadPhase
	result     chan documentReadResult
	delivering bool // Protected by the broker mutex.
}

// documentReadBroker transfers at most one owned stream to the waiting Go
// worker. Cancellation and callbacks serialize their ownership changes here.
type documentReadBroker struct {
	mu      sync.Mutex
	next    int64
	pending map[int64]*documentReadRequest
}

func (b *documentReadBroker) begin() (int64, *documentReadRequest) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = make(map[int64]*documentReadRequest)
	}
	b.next++
	// There are at most two progress events and one terminal event per request.
	request := &documentReadRequest{progress: make(chan documentReadPhase, 2), result: make(chan documentReadResult, 1)}
	b.pending[b.next] = request
	return b.next, request
}

func (b *documentReadBroker) progress(id int64, phase documentReadPhase) {
	if phase != documentPickerVisible && phase != documentProviderOpening {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if request := b.pending[id]; request != nil {
		select {
		case request.progress <- phase:
		default:
		}
	}
}

// complete calls acquire only if the request still owns the result slot.
// This lets JNI keep its descriptor when a callback is stale.
func (b *documentReadBroker) complete(id int64, acquire func() documentReadResult) bool {
	b.mu.Lock()
	request := b.pending[id]
	if request == nil || request.delivering {
		b.mu.Unlock()
		return false
	}
	request.delivering = true
	b.mu.Unlock()

	// Descriptor validation may enter the provider's filesystem. Never
	// hold the broker lock across it; cancellation may retire this slot.
	result := acquire()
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
	if request := b.pending[id]; request != nil {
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

func (r *documentReadRequest) wait(ctx context.Context, launch, open time.Duration) (io.ReadCloser, error) {
	timer := time.NewTimer(launch)
	defer timer.Stop()
	timeout := timer.C
	phase := documentReadPhase(0)
	for {
		select {
		case result := <-r.result:
			return result.file, result.err
		case <-ctx.Done():
			return nil, ctx.Err()
		case next := <-r.progress:
			if next <= phase {
				continue
			}
			phase = next
			timer.Stop()
			timeout = nil
			if phase == documentProviderOpening {
				timer.Reset(open)
				timeout = timer.C
			}
		case <-timeout:
			// A ready phase transition/result wins over a racing timeout.
			select {
			case result := <-r.result:
				return result.file, result.err
			case next := <-r.progress:
				phase = next
				timeout = nil
				if phase == documentProviderOpening {
					timer.Reset(open)
					timeout = timer.C
				}
			default:
				return nil, errors.New("Android did not complete the attachment file request")
			}
		}
	}
}
