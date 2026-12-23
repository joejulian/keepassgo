package platform

import (
	"context"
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
	id, req := broker.begin()
	file := &documentReadTestFile{Reader: strings.NewReader("Bellagio blueprint")}
	if !broker.complete(id, func() documentReadResult { return documentReadResult{file: file} }) {
		t.Fatal("complete on the Bellagio request refused its first stream")
	}
	broker.release(id, req)
	if file.closes != 1 {
		t.Errorf("release after undelivered result closed the stream %d times, want 1", file.closes)
	}
	newID, reselection := broker.begin()
	defer broker.release(newID, reselection)
	if broker.complete(id, func() documentReadResult {
		t.Error("complete acquired a stale descriptor after the Mirage request started")
		return documentReadResult{}
	}) {
		t.Error("late completion was accepted")
	}
}

func TestDocumentReadBrokerCancellationDuringAcquisition(t *testing.T) {
	var broker documentReadBroker
	id, req := broker.begin()
	acquiring := make(chan struct{})
	releaseProvider := make(chan struct{})
	delivered := make(chan bool, 1)
	file := &documentReadTestFile{Reader: strings.NewReader("Mirage blueprint")}
	go func() {
		delivered <- broker.complete(id, func() documentReadResult {
			close(acquiring)
			<-releaseProvider
			return documentReadResult{file: file}
		})
	}()
	<-acquiring
	broker.fail(id, ErrDocumentReadCancelled)
	_, err := req.wait(t.Context(), time.Second, time.Second)
	broker.release(id, req)
	close(releaseProvider)
	if got := <-delivered; got || err != ErrDocumentReadCancelled || file.closes != 1 {
		t.Errorf("cancel during acquisition: delivered = %t, error = %v, closes = %d; want false, cancellation and 1", got, err, file.closes)
	}
}

func TestDocumentReadBrokerDoesNotTimeoutAnOpenPicker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var broker documentReadBroker
		id, req := broker.begin()
		defer broker.release(id, req)
		file := &documentReadTestFile{Reader: strings.NewReader("Bellagio blueprint")}
		go func() {
			broker.progress(id, documentPickerVisible)
			time.Sleep(time.Hour) // The user can leave and return while selecting.
			broker.progress(id, documentProviderOpening)
			broker.complete(id, func() documentReadResult { return documentReadResult{file: file} })
		}()
		got, err := req.wait(t.Context(), time.Second, time.Second)
		if got != file || err != nil || file.closes != 0 {
			t.Fatalf("wait after Home/return = %v, %v, closes %d; want ownership of the open stream", got, err, file.closes)
		}
		if err := got.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestDocumentReadBrokerTimesOutMissingCallbacks(t *testing.T) {
	for _, phase := range []documentReadPhase{0, documentProviderOpening} {
		synctest.Test(t, func(t *testing.T) {
			var broker documentReadBroker
			id, req := broker.begin()
			defer broker.release(id, req)
			if phase != 0 {
				broker.progress(id, documentPickerVisible)
				broker.progress(id, phase)
			}
			got, err := req.wait(context.Background(), time.Second, time.Second)
			if got != nil || err == nil {
				t.Errorf("wait at phase %v without callback = %v, %v; want a timeout", phase, got, err)
			}
		})
	}
}
