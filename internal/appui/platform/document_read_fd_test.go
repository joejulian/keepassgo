//go:build linux || android

package platform

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestDocumentReadDescriptorPipeIsPollableAndIndependentlyOwned(t *testing.T) {
	source, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	defer writer.Close()
	file, pipe, err := duplicateDocumentFD(int(source.Fd()))
	if err != nil || !pipe {
		t.Fatalf("duplicateDocumentFD on a pipe = %v, %t, %v; want a pollable stream", file, pipe, err)
	}
	defer file.Close()
	if err := file.SetReadDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var buffer [1]byte
	if _, err := file.Read(buffer[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("Read on idle document pipe = %v; want deadline exceeded", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("B")); err != nil {
		t.Fatal(err)
	}
	if n, err := source.Read(buffer[:]); n != 1 || buffer[0] != 'B' || err != nil {
		t.Errorf("original pipe after the duplicate closed = %d, %q, %v; want 1, B, nil", n, buffer, err)
	}
}
