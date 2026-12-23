package platform

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestDocumentExportRequiresCallerAck(t *testing.T) {
	var broker documentExportBroker
	broker.launch = func(id int64, _ string) error {
		if !broker.pickerStarting(id) || !broker.pickerReady(id) {
			t.Fatal("picker did not reach ready")
		}
		if broker.providerActive(id) || broker.chunk(id, func([]byte) bool {
			t.Error("payload handed off before caller acknowledgement")
			return true
		}) != -1 {
			t.Error("provider admitted before caller acknowledgement")
		}
		return nil
	}
	payload := bytes.Repeat([]byte("Ocean's eleven"), 5000)
	broker.ack = func(id int64) error {
		if !broker.providerActive(id) {
			t.Fatal("provider not admitted after caller acknowledgement")
		}
		var got []byte
		for {
			n := broker.chunk(id, func(chunk []byte) bool {
				if len(chunk) > 32<<10 {
					t.Errorf("chunk length = %d, want at most 32 KiB", len(chunk))
				}
				got = append(got, chunk...)
				return true
			})
			if n <= 0 {
				if n != 0 {
					t.Errorf("final chunk = %d, want EOF", n)
				}
				break
			}
		}
		if !bytes.Equal(got, payload) {
			t.Error("chunked export differs from source payload")
		}
		broker.report(id, exportReportClosed)
		return nil
	}
	export, err := broker.choose(t.Context(), "Bellagio.txt")
	if err != nil {
		t.Fatalf("choose() = %v, want ready", err)
	}
	if err := export.Write(t.Context(), payload); err != nil {
		t.Fatalf("Write() = %v, want successful close", err)
	}
	if err := export.Write(t.Context(), payload); !errors.Is(err, ErrDocumentExportUsed) {
		t.Errorf("second Write() = %v, want used", err)
	}
}

func TestDocumentExportClosedBeforeAllBytesIsPartial(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	broker.ack = func(id int64) error {
		broker.report(id, exportReportClosed)
		return nil
	}
	export, err := broker.choose(t.Context(), "Mirage.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := export.Write(t.Context(), []byte("Mirage")); !errors.Is(err, ErrDocumentExportPartial) {
		t.Errorf("Write() with no chunks before close = %v, want partial", err)
	}
}

func TestDocumentExportContextRetiresInFlightProvider(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	started := make(chan int64, 1)
	broker.ack = func(id int64) error {
		started <- id
		return nil // Simulate a provider that does not return after cancellation.
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	export, err := broker.choose(ctx, "Tess.txt")
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- export.Write(t.Context(), []byte("Tess")) }()
	id := <-started
	cause := errors.New("Tess's private metadata")
	cancel(cause)
	err = <-result
	if !errors.Is(err, ErrDocumentExportPartial) || !errors.Is(err, context.Canceled) || errors.Is(err, cause) {
		t.Fatalf("Write() after cancellation = %v, want redacted partial cancellation", err)
	}
	if broker.providerActive(id) || broker.chunk(id, func([]byte) bool {
		t.Error("retired request provided data")
		return true
	}) != -1 {
		t.Error("retired provider remained active")
	}
	next, err := broker.choose(t.Context(), "Linus.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Cancel()
	broker.ack = func(nextID int64) error {
		if broker.requestActive(id) || !broker.requestActive(nextID) {
			t.Error("requestActive() should recognize only the replacement while it writes")
		}
		// Make a close eligible to succeed if misrouted to the replacement.
		if n := broker.chunk(nextID, func(chunk []byte) bool { return string(chunk) == "Linus" }); n != len("Linus") {
			t.Errorf("chunk(%d) = %d, want all of Linus's bytes", nextID, n)
		}
		broker.report(id, exportReportClosed)
		select {
		case <-next.request.done:
			t.Error("report(retired, closed) ended the replacement write")
		default:
		}
		broker.report(nextID, exportReportClosed)
		return nil
	}
	if err := next.Write(t.Context(), []byte("Linus")); err != nil {
		t.Errorf("Write(Linus) = %v, want success from Linus's own close", err)
	}
}

func TestDocumentExportReadyTimeoutWithUndeliveredCancel(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	cancelAttempted := make(chan int64, 1)
	broker.cancel = func(id int64) { cancelAttempted <- id } // Java never receives it.
	export, err := broker.choose(t.Context(), "Tess.txt")
	if err != nil {
		t.Fatal(err)
	}
	r := export.request
	if !broker.requestActive(r.id) {
		t.Fatal("requestActive(ready) = false, want true")
	}
	broker.mu.Lock()
	r.advance(exportReady, 0)
	broker.mu.Unlock()
	select {
	case id := <-cancelAttempted:
		if id != r.id {
			t.Errorf("cancel() got id %d, want %d", id, r.id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ready deadline did not attempt cancellation")
	}
	if err := export.Write(t.Context(), []byte("Tess")); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrDocumentExportPartial) {
		t.Errorf("Write(Tess) after ready timeout = %v, want partial deadline error", err)
	}
	if broker.requestActive(r.id) || broker.providerActive(r.id) {
		t.Error("timed-out request still reported live or authorized")
	}
}

func TestDocumentExportAckDispatchFailureWithUndeliveredCancel(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	dispatchErr := errors.New("Reuben's private dispatch diagnostic")
	broker.ack = func(int64) error { return dispatchErr }
	cancelAttempted := make(chan int64, 1)
	broker.cancel = func(id int64) { cancelAttempted <- id } // Java never receives it.
	export, err := broker.choose(t.Context(), "Reuben.txt")
	if err != nil {
		t.Fatal(err)
	}
	id := export.request.id
	if err := export.Write(t.Context(), []byte("Reuben")); !errors.Is(err, ErrDocumentExportPartial) || errors.Is(err, dispatchErr) {
		t.Errorf("Write(Reuben) after failed ack dispatch = %v, want redacted partial error", err)
	}
	select {
	case cancelled := <-cancelAttempted:
		if cancelled != id {
			t.Errorf("cancel() got id %d, want %d", cancelled, id)
		}
	default:
		t.Error("failed ack dispatch did not attempt cancellation")
	}
	if broker.requestActive(id) || broker.providerActive(id) {
		t.Error("failed ack dispatch left Reuben live or authorized")
	}
}

func TestDocumentExportRejectsOversizedPayloadWithoutOpening(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	broker.ack = func(int64) error {
		t.Fatal("oversized payload reached provider acknowledgement")
		return nil
	}
	export, err := broker.choose(t.Context(), "Rusty.txt")
	if err != nil {
		t.Fatal(err)
	}
	err = export.Write(t.Context(), make([]byte, MaxDocumentExportBytes+1))
	if !errors.Is(err, ErrDocumentExportPartial) || !errors.Is(err, ErrDocumentExportTooLarge) {
		t.Errorf("Write() with oversized payload = %v, want partial and too large", err)
	}
}

func TestDocumentExportPickerCancellationDoesNotReportPartial(t *testing.T) {
	var broker documentExportBroker
	broker.launch = func(id int64, _ string) error {
		broker.pickerStarting(id)
		broker.report(id, exportReportPickerCancelled)
		return nil
	}
	_, err := broker.choose(t.Context(), "Reuben.txt")
	if !errors.Is(err, ErrDocumentExportCancelled) || errors.Is(err, ErrDocumentExportPartial) {
		t.Errorf("choose() after picker cancellation = %v, want clean cancellation", err)
	}
}

func TestDocumentExportInterruptionAfterPickerLaunchMayHaveCreatedDocument(t *testing.T) {
	var broker documentExportBroker
	broker.launch = func(id int64, _ string) error {
		broker.pickerStarting(id)
		broker.report(id, exportReportInterrupted)
		if broker.pickerReady(id) {
			t.Error("pickerReady() accepted a late result after interruption")
		}
		return nil
	}
	_, err := broker.choose(t.Context(), "Saul.txt")
	if !errors.Is(err, ErrDocumentExportPartial) {
		t.Errorf("choose() after losing a picker result = %v, want partial", err)
	}
}

func TestDocumentExportCancelWithoutAcknowledgement(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	broker.ack = func(int64) error {
		t.Error("Write() acknowledged a cancelled export")
		return nil
	}
	export, err := broker.choose(t.Context(), "Basher.txt")
	if err != nil {
		t.Fatal(err)
	}
	export.Cancel()
	err = export.Write(t.Context(), []byte("Basher"))
	if !errors.Is(err, ErrDocumentExportPartial) || !errors.Is(err, context.Canceled) {
		t.Errorf("Write() after Cancel() = %v, want partial cancellation", err)
	}
}

func TestDocumentExportWriteWithCancelledContext(t *testing.T) {
	var broker documentExportBroker
	broker.launch = readyExport(&broker)
	broker.ack = func(int64) error {
		t.Error("Write() acknowledged an export with a cancelled context")
		return nil
	}
	export, err := broker.choose(t.Context(), "Livingston.txt")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = export.Write(ctx, []byte("Livingston"))
	if !errors.Is(err, ErrDocumentExportPartial) || !errors.Is(err, context.Canceled) {
		t.Errorf("Write() with a cancelled context = %v, want partial cancellation", err)
	}
}

func readyExport(broker *documentExportBroker) func(int64, string) error {
	return func(id int64, _ string) error {
		broker.pickerStarting(id)
		broker.pickerReady(id)
		return nil
	}
}
