package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

const documentReadScratchSize = 32 << 10

// documentReaderLane has one slot and no queue. A provider that never returns
// from a regular-file read or close occupies the slot until process exit;
// abandoning the caller must not release it and start another blocked reader.
type documentReaderLane chan struct{}

type documentReadSource struct {
	file      io.ReadCloser
	name      string
	interrupt func() // Only for a pollable stream, never a regular-file Close.
}

func (lane documentReaderLane) open(ctx context.Context, lifetime, idle time.Duration, acquire func() (documentReadSource, error)) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case lane <- struct{}{}:
	default:
		return nil, ErrDocumentReadBusy
	}
	source, err := acquire()
	if err != nil {
		<-lane
		return nil, err
	}
	ctx, expire := context.WithTimeoutCause(ctx, lifetime, &documentReadTerminal{documentReadTimeout()})
	ctx, stop := context.WithCancelCause(ctx)
	stream := &documentWorkerStream{
		name: source.name, idle: idle, done: ctx.Done(),
		stop:  func(err error) { stop(&documentReadTerminal{err}) },
		cause: func() error { return documentReadCause(ctx) },
		jobs:  make(chan documentReadJob),
	}
	go func() {
		defer func() { <-lane }()
		defer expire()
		defer func() { _ = source.file.Close() }() // Physical close has no waiting caller.
		if source.interrupt != nil {
			finished := make(chan struct{})
			stopInterrupt := context.AfterFunc(ctx, func() {
				defer close(finished)
				source.interrupt()
			})
			defer func() {
				if !stopInterrupt() {
					<-finished
				}
			}()
		}
		stream.serve(ctx, source.file)
	}()
	return stream, nil
}

// Only this transport tags its terminal causes. A parent's cause is never
// exposed as a read result, even when it looks like EOF or a stream error.
type documentReadTerminal struct{ error }

func documentReadCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	if cause == nil {
		return nil
	}
	if terminal, ok := cause.(*documentReadTerminal); ok {
		return terminal.error
	}
	return ctx.Err()
}

func documentReadTimeout() error {
	return fmt.Errorf("%w: %w", ErrDocumentReadStream, context.DeadlineExceeded)
}

type documentReadJob struct {
	size     int
	result   chan documentReadChunk
	consumed chan struct{}
}

type documentReadChunk struct {
	data []byte
	err  error
}

type documentWorkerStream struct {
	name  string
	idle  time.Duration
	done  <-chan struct{}
	stop  func(error)
	cause func() error
	jobs  chan documentReadJob
}

func (d *documentWorkerStream) Name() string { return d.name }

func (d *documentWorkerStream) Read(p []byte) (int, error) {
	if err := d.cause(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	timer := time.NewTimer(d.idle)
	defer timer.Stop()
	job := documentReadJob{
		size: min(len(p), documentReadScratchSize), result: make(chan documentReadChunk), consumed: make(chan struct{}),
	}
	select {
	case d.jobs <- job:
	case <-d.done:
		return 0, d.cause()
	case <-timer.C:
		d.stop(documentReadTimeout())
		return 0, d.cause()
	}
	select {
	case chunk := <-job.result:
		defer close(job.consumed)
		// Commit a terminal result before reporting it. Otherwise a parent
		// cancellation could replace an EOF the caller has already observed.
		if chunk.err != nil {
			d.stop(chunk.err)
		}
		if err := d.cause(); err != chunk.err {
			return 0, err
		}
		return copy(p, chunk.data), chunk.err
	case <-d.done:
		return 0, d.cause()
	case <-timer.C:
		d.stop(documentReadTimeout())
		return 0, d.cause()
	}
}

// Close retires the stream immediately. The worker releases its descriptor
// once any in-flight kernel read returns; Close cannot interrupt a regular
// file read in the kernel and does not wait for it or report close errors.
func (d *documentWorkerStream) Close() error {
	d.stop(os.ErrClosed)
	return nil
}

func (d *documentWorkerStream) serve(ctx context.Context, file io.Reader) {
	scratch := make([]byte, documentReadScratchSize)
	defer clear(scratch)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case job := <-d.jobs:
			if !d.serveJob(ctx, file, job, scratch) {
				return
			}
		}
	}
}

func (d *documentWorkerStream) serveJob(ctx context.Context, file io.Reader, job documentReadJob, scratch []byte) bool {
	// The caller's buffer is never given to the OS or a provider. Until an
	// uninterruptible syscall returns, only this bounded scratch can be held.
	n, err := file.Read(scratch[:job.size])
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		err = documentReadTimeout()
	case err != nil && err != io.EOF:
		err = ErrDocumentReadStream // Never surface provider metadata.
	}
	select {
	case job.result <- documentReadChunk{data: scratch[:n], err: err}:
		// Receiving the chunk obliges the caller to acknowledge before reuse.
		<-job.consumed
	case <-ctx.Done():
		return false
	}
	clear(scratch[:n])
	return err == nil
}
