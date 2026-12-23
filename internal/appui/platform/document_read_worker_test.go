package platform

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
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
