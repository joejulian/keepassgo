package platform

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

type stalledDocument struct {
	started, unblock, closed chan struct{}
	blockedBuffer            []byte
}

func (s *stalledDocument) Read(p []byte) (int, error) {
	s.blockedBuffer = p
	close(s.started)
	<-s.unblock
	return copy(p, "Bellagio blueprint"), io.EOF
}

func (s *stalledDocument) Close() error {
	close(s.closed)
	return nil
}

func TestDocumentReadWorkerCloseDoesNotWaitForRegularRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lane := make(documentReaderLane, 1)
		backend := &stalledDocument{started: make(chan struct{}), unblock: make(chan struct{}), closed: make(chan struct{})}
		stream, err := lane.open(t.Context(), time.Minute, time.Second, func() (documentReadSource, error) {
			return documentReadSource{file: backend}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		buffer := []byte(strings.Repeat("X", 2*documentReadScratchSize))
		go func() {
			_, err := stream.Read(buffer)
			result <- err
		}()
		<-backend.started
		if got := len(backend.blockedBuffer); got != documentReadScratchSize {
			t.Errorf("backend buffer = %d bytes, want %d", got, documentReadScratchSize)
		}
		if err := stream.Close(); err != nil {
			t.Errorf("logical Close = %v, want nil before backend returns", err)
		}
		if err := <-result; !errors.Is(err, os.ErrClosed) {
			t.Errorf("Read after Close = %v, want ErrClosed", err)
		}
		_, err = lane.open(t.Context(), time.Minute, time.Second, func() (documentReadSource, error) {
			t.Error("a stalled read allowed a second physical reader")
			return documentReadSource{}, errors.New("Mirage should not open")
		})
		if !errors.Is(err, ErrDocumentReadBusy) {
			t.Errorf("second open = %v, want busy", err)
		}
		select {
		case <-backend.closed:
			t.Error("backend was closed concurrently with a blocked regular read")
		default:
		}
		close(backend.unblock)
		<-backend.closed
		synctest.Wait()
		if string(buffer) != strings.Repeat("X", len(buffer)) {
			t.Error("late backend wrote into the caller's buffer after Read returned")
		}
		for _, b := range backend.blockedBuffer {
			if b != 0 {
				t.Error("worker did not wipe its scratch after a late read")
				break
			}
		}
		checkDocumentReadLaneReusable(t, lane)
	})
}

func TestDocumentReadWorkerTimeoutRetainsPhysicalSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lane := make(documentReaderLane, 1)
		backend := &stalledDocument{started: make(chan struct{}), unblock: make(chan struct{}), closed: make(chan struct{})}
		stream, err := lane.open(t.Context(), time.Minute, time.Second, func() (documentReadSource, error) {
			return documentReadSource{file: backend}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var p [16]byte
		if _, err := stream.Read(p[:]); !errors.Is(err, ErrDocumentReadStream) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("stalled Read = %v, want a stream deadline", err)
		}
		if len(lane) != 1 {
			t.Error("deadline released a still-occupied physical worker slot")
		}
		close(backend.unblock)
		<-backend.closed
		synctest.Wait()
		checkDocumentReadLaneReusable(t, lane)
	})
}

func TestDocumentReadWorkerContextCancelsPollableSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		lane := make(documentReaderLane, 1)
		backend := &stalledDocument{started: make(chan struct{}), unblock: make(chan struct{}), closed: make(chan struct{})}
		stream, err := lane.open(ctx, time.Minute, time.Second, func() (documentReadSource, error) {
			return documentReadSource{file: backend, interrupt: func() { close(backend.unblock) }}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() {
			var p [16]byte
			_, err := stream.Read(p[:])
			result <- err
		}()
		<-backend.started
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Errorf("pollable Read after caller cancellation = %v, want context.Canceled", err)
		}
		<-backend.closed
		synctest.Wait()
		checkDocumentReadLaneReusable(t, lane)
	})
}

func TestDocumentReadWorkerCancelsAfterPartialDelivery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{name: "EOF", cause: io.EOF},
		{name: "private text", cause: errors.New("Danny Ocean's private blueprint")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				lane := make(documentReaderLane, 1)
				backend := &stalledDocument{started: make(chan struct{}), unblock: make(chan struct{}), closed: make(chan struct{})}
				stream, err := lane.open(ctx, time.Minute, time.Second, func() (documentReadSource, error) {
					file := struct {
						io.Reader
						io.Closer
					}{Reader: io.MultiReader(strings.NewReader("Mirage route"), backend), Closer: backend}
					return documentReadSource{file: file}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				defer stream.Close()
				var p [32]byte
				if n, err := stream.Read(p[:]); string(p[:n]) != "Mirage route" || err != nil {
					t.Fatalf("initial Read = %q, %v; want the Mirage route", p[:n], err)
				}
				type readResult struct {
					data string
					err  error
				}
				remainder := make(chan readResult, 1)
				go func() {
					data, err := io.ReadAll(stream)
					remainder <- readResult{data: string(data), err: err}
				}()
				<-backend.started
				cancel(tc.cause)
				close(backend.unblock) // The pending read also finishes with real EOF.
				if got := <-remainder; got.data != "" || got.err != context.Canceled {
					t.Errorf("ReadAll after partial delivery and parent cause %v = %q, %v; want no remaining bytes and context.Canceled", tc.cause, got.data, got.err)
				}
				<-backend.closed
			})
		})
	}
}

func TestDocumentReadWorkerParentDeadlineDoesNotExposeCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second, errors.New("Danny Ocean's private deadline"))
		defer cancel()
		lane := make(documentReaderLane, 1)
		stream, err := lane.open(ctx, time.Minute, time.Minute, func() (documentReadSource, error) {
			return documentReadSource{file: io.NopCloser(strings.NewReader("Mirage route"))}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		<-ctx.Done()
		if _, err := io.ReadAll(stream); err != context.DeadlineExceeded {
			t.Errorf("ReadAll after parent deadline = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestDocumentReadWorkerKeepsDeliveredEOF(t *testing.T) {
	lane := make(documentReaderLane, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream, err := lane.open(ctx, time.Minute, time.Second, func() (documentReadSource, error) {
		return documentReadSource{file: io.NopCloser(iotest.DataErrReader(strings.NewReader("Mirage route")))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var p [32]byte
	if n, err := stream.Read(p[:]); string(p[:n]) != "Mirage route" || err != io.EOF {
		t.Fatalf("terminal Read = %q, %v; want the Mirage route and EOF", p[:n], err)
	}
	cancel()
	if n, err := stream.Read(p[:]); n != 0 || err != io.EOF {
		t.Errorf("Read after delivered EOF and parent cancellation = %d, %v; want 0, EOF", n, err)
	}
}

func TestDocumentReadWorkerKeepsSanitizedProviderError(t *testing.T) {
	lane := make(documentReaderLane, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	stream, err := lane.open(ctx, time.Minute, time.Second, func() (documentReadSource, error) {
		return documentReadSource{file: io.NopCloser(iotest.ErrReader(errors.New("Mirage provider blueprint")))}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := io.ReadAll(stream); err != ErrDocumentReadStream {
		t.Errorf("ReadAll after provider failure = %v, want ErrDocumentReadStream", err)
	}
	cancel(io.EOF)
	if _, err := io.ReadAll(stream); err != ErrDocumentReadStream {
		t.Errorf("ReadAll after provider failure and parent cancellation = %v, want ErrDocumentReadStream", err)
	}
}

func TestDocumentReadWorkerLifetimeExpiresWithoutARead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lane := make(documentReaderLane, 1)
		backend := &stalledDocument{started: make(chan struct{}), unblock: make(chan struct{}), closed: make(chan struct{})}
		stream, err := lane.open(t.Context(), time.Second, time.Minute, func() (documentReadSource, error) {
			return documentReadSource{file: backend}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		<-backend.closed
		var p [16]byte
		if _, err := stream.Read(p[:]); !errors.Is(err, ErrDocumentReadStream) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Read after stream lifetime = %v, want a stream deadline", err)
		}
		synctest.Wait()
		checkDocumentReadLaneReusable(t, lane)
	})
}

func checkDocumentReadLaneReusable(t *testing.T, lane documentReaderLane) {
	t.Helper()
	stream, err := lane.open(t.Context(), time.Minute, time.Second, func() (documentReadSource, error) {
		return documentReadSource{file: io.NopCloser(strings.NewReader("Mirage route"))}, nil
	})
	if err != nil {
		t.Fatalf("open after physical cleanup = %v, want available lane", err)
	}
	defer stream.Close()
	got, err := io.ReadAll(stream)
	if err != nil || string(got) != "Mirage route" {
		t.Errorf("read on reused lane = %q, %v; want Mirage route", got, err)
	}
}
