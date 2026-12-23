package platform

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDocumentReadMIMEType(t *testing.T) {
	for _, tc := range []struct{ mime, want string }{
		{mime: "", want: "*/*"},
		{mime: "Application/Octet-Stream", want: "application/octet-stream"},
		{mime: "image/*", want: "image/*"},
		{mime: "application/vnd.bellagio+json", want: "application/vnd.bellagio+json"},
		{mime: "application/bellagio;name=plan"},
		{mime: "*/bellagio"},
		{mime: "application/bellagio,image/blueprint"},
		{mime: "application/" + strings.Repeat("bellagio", 17)},
	} {
		got, err := documentMIMEType(DocumentReadOptions{MIMEType: tc.mime})
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("documentMIMEType(%q) = %q, %v; want %q with error if empty", tc.mime, got, err, tc.want)
		}
	}
}

type documentReadTestFile struct {
	io.Reader
	closes int
}

func (f *documentReadTestFile) Close() error {
	f.closes++
	return nil
}

func TestDocumentReadBrokerRetiresUnclaimedStream(t *testing.T) {
	var broker documentReadBroker
	id, req := broker.begin(t.Context())
	file := &documentReadTestFile{Reader: strings.NewReader("Bellagio blueprint")}
	if !broker.complete(id, func(context.Context) documentReadResult { return documentReadResult{file: file} }) {
		t.Fatal("complete on the Bellagio request refused its first stream")
	}
	broker.release(id, req)
	if file.closes != 1 {
		t.Errorf("release after undelivered result closed the stream %d times, want 1", file.closes)
	}
	newID, reselection := broker.begin(t.Context())
	defer broker.release(newID, reselection)
	if broker.complete(id, func(context.Context) documentReadResult {
		t.Error("complete acquired a stale descriptor after the Mirage request started")
		return documentReadResult{}
	}) {
		t.Error("late completion was accepted")
	}
}

func TestDocumentReadBrokerRefusesAnotherPendingPicker(t *testing.T) {
	var broker documentReadBroker
	id, req := broker.begin(t.Context())
	if _, second := broker.begin(t.Context()); second != nil {
		t.Error("second begin accepted another concurrent picker")
	}
	broker.release(id, req)
	nextID, next := broker.begin(t.Context())
	if next == nil || nextID == id {
		t.Fatal("begin after release did not create a new request")
	}
	broker.release(nextID, next)
}

func TestDocumentReadBrokerRejectsResultBeforeJavaReceivesCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var broker documentReadBroker
		id, req := broker.begin(t.Context())
		if !broker.progress(id, documentPickerTransition) {
			t.Fatal("picker transition was not acknowledged")
		}
		if _, err := req.wait(t.Context(), time.Second, time.Second, time.Second); !errors.Is(err, ErrDocumentPickerResult) {
			t.Fatalf("wait for selection = %v, want selection timeout", err)
		}
		broker.release(id, req)
		// Go retires before posting Java cancel. A result delivered in this
		// window still sees Java's active request but must not submit OPEN.
		if broker.progress(id, documentProviderOpening) {
			t.Error("late picker result was acknowledged after Go retirement")
		}
		if broker.providerActive(id) {
			t.Error("late picker result has permission to enter provider I/O")
		}
	})
}

func TestDocumentReadBrokerRechecksAcknowledgedProvider(t *testing.T) {
	for _, tc := range []string{"retired", "context canceled"} {
		t.Run(tc, func(t *testing.T) {
			var broker documentReadBroker
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			id, req := broker.begin(ctx)
			defer broker.release(id, req)
			if broker.providerActive(id) {
				t.Error("provider work was authorized before the result")
			}
			if !broker.progress(id, documentProviderOpening) || !broker.providerActive(id) {
				t.Fatal("active picker result was not admitted")
			}
			if broker.progress(id, documentProviderOpening) || broker.progress(id, documentPickerTransition) {
				t.Error("duplicate or older progress was acknowledged")
			}

			// Retire after acknowledging Java's result but before its worker
			// starts (or before it begins the next provider operation).
			if tc == "retired" {
				broker.release(id, req)
			} else {
				cancel() // Even before Go releases the slot or posts Java cancel.
			}
			if broker.providerActive(id) {
				t.Errorf("provider work remained authorized after %s", tc)
			}
			if broker.complete(id, func(context.Context) documentReadResult {
				t.Error("descriptor acquisition ran after the request ended")
				return documentReadResult{}
			}) {
				t.Errorf("descriptor handoff succeeded after %s", tc)
			}
		})
	}
}

func TestDocumentReadBrokerRejectsCanceledContextBeforeRelease(t *testing.T) {
	var broker documentReadBroker
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	id, req := broker.begin(ctx)
	defer broker.release(id, req)
	cancel()
	if broker.progress(id, documentProviderOpening) {
		t.Error("provider opening was acknowledged for a canceled context")
	}
	broker.fail(id, ErrDocumentProviderOpen)
	if _, err := req.wait(ctx, time.Second, time.Second, time.Second); err != context.Canceled {
		t.Errorf("wait after cancellation and provider failure = %v, want context.Canceled", err)
	}
}

func TestDocumentReadBrokerCancellationDuringAcquisition(t *testing.T) {
	var broker documentReadBroker
	id, req := broker.begin(t.Context())
	acquiring := make(chan struct{})
	releaseProvider := make(chan struct{})
	delivered := make(chan bool, 1)
	file := &documentReadTestFile{Reader: strings.NewReader("Mirage blueprint")}
	go func() {
		delivered <- broker.complete(id, func(context.Context) documentReadResult {
			close(acquiring)
			<-releaseProvider
			return documentReadResult{file: file}
		})
	}()
	<-acquiring
	broker.fail(id, ErrDocumentReadCancelled)
	_, err := req.wait(t.Context(), time.Second, time.Second, time.Second)
	broker.release(id, req)
	close(releaseProvider)
	if got := <-delivered; got || err != ErrDocumentReadCancelled || file.closes != 1 {
		t.Errorf("cancel during acquisition: delivered = %t, error = %v, closes = %d; want false, cancellation and 1", got, err, file.closes)
	}
}

func TestDocumentReadBrokerAllowsReturnWithinSelectionWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var broker documentReadBroker
		id, req := broker.begin(t.Context())
		defer broker.release(id, req)
		file := &documentReadTestFile{Reader: strings.NewReader("Bellagio blueprint")}
		go func() {
			broker.progress(id, documentPickerTransition)
			time.Sleep(2 * time.Second) // More than launch allows, but within selection time.
			broker.progress(id, documentProviderOpening)
			broker.complete(id, func(context.Context) documentReadResult { return documentReadResult{file: file} })
		}()
		got, err := req.wait(t.Context(), time.Second, 3*time.Second, time.Second)
		if got != file || err != nil || file.closes != 0 {
			t.Fatalf("wait after Home/return = %v, %v, closes %d; want ownership of the open stream", got, err, file.closes)
		}
		if err := got.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestDocumentReadBrokerTimesOutMissingCallbacks(t *testing.T) {
	for _, tc := range []struct {
		phase documentReadPhase
		want  error
	}{{0, ErrDocumentPickerLaunch}, {documentPickerTransition, ErrDocumentPickerResult}, {documentProviderOpening, ErrDocumentProviderOpen}} {
		synctest.Test(t, func(t *testing.T) {
			var broker documentReadBroker
			id, req := broker.begin(t.Context())
			defer broker.release(id, req)
			if tc.phase != 0 {
				broker.progress(id, tc.phase)
			}
			// A duplicate/older callback cannot extend the last phase.
			go func() {
				time.Sleep(time.Second / 2)
				broker.progress(id, tc.phase)
			}()
			start := time.Now()
			got, err := req.wait(t.Context(), time.Second, time.Second, time.Second)
			if got != nil || !errors.Is(err, tc.want) || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
				t.Errorf("wait at phase %v without callback = %v, %v after %v; want %v at the original deadline", tc.phase, got, err, time.Since(start), tc.want)
			}
		})
	}
}
