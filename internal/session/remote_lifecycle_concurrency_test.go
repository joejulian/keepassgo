package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"git.julianfamily.org/keepassgo/internal/vault"
	"git.julianfamily.org/keepassgo/internal/webdav"
)

type lifecycleRoundTripFunc func(*http.Request) (*http.Response, error)

func (f lifecycleRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRemoteLifecycleReadDoesNotHoldManagerLock(t *testing.T) {
	for _, name := range []string{"open", "save verification", "automatic pull", "automatic push", "direct sync", "bound sync"} {
		t.Run(name, func(t *testing.T) {
			verifySave := name == "save verification"
			openFirst := verifySave || name == "direct sync"
			key := vault.MasterKey{Password: "Bellagio rehearsal"}
			cfg, err := vault.NewSecurityConfig(vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES})
			if err != nil {
				t.Fatal(err)
			}
			image, err := encodeModelWithConfig(vault.Model{}, key, cfg)
			if err != nil {
				t.Fatal(err)
			}
			reading, release := make(chan bool, 1), make(chan struct{})
			var requests atomic.Int32
			client := webdav.Client{BaseURL: "https://bellagio.example.invalid", HTTPClient: &http.Client{
				Transport: lifecycleRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodGet {
						return nil, errors.New("unexpected Bellagio PUT after lock")
					}
					headers := make(http.Header)
					if !openFirst || requests.Add(1) > 1 {
						_, bounded := r.Context().Deadline()
						reading <- bounded
						<-release
						headers.Set("ETag", `"bellagio-v1"`)
					}
					return &http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(bytes.NewReader(image))}, nil
				}),
			}}
			var manager Manager
			do := func() error { return manager.OpenRemote(client, "bellagio.kdbx", key) }
			if openFirst {
				if err := do(); err != nil {
					t.Fatal(err)
				}
			} else if err := manager.Create(vault.Model{}, key); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "save verification":
				manager.requireRemoteETag = true
				do = manager.Save
			case "automatic pull":
				do = func() error { return manager.SynchronizeFromRemote(client, "bellagio.kdbx") }
			case "automatic push":
				do = func() error { return manager.SynchronizeToRemote(client, "bellagio.kdbx") }
			case "direct sync":
				do = manager.Synchronize
			case "bound sync":
				_, err := manager.CreateLocal(filepath.Join(t.TempDir(), "bellagio-cache.kdbx"), key,
					vault.SecuritySettings{Cipher: vault.CipherAES256, KDF: vault.KDFAES}, false)
				if err != nil {
					t.Fatal(err)
				}
				do = func() error {
					prepared, err := PrepareRemoteBindingSynchronization(&manager, client, "bellagio.kdbx")
					if err != nil {
						return err
					}
					return manager.ApplyPreparedSynchronization(prepared)
				}
			}
			done := make(chan error, 1)
			defer close(release)
			go func() { done <- do() }()
			select {
			case bounded := <-reading:
				if !bounded {
					t.Error("Bellagio GET has no request deadline")
				}
			case err := <-done:
				t.Fatalf("remote operation finished before the stalled GET: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("remote operation did not reach the GET")
			}
			lockDone := make(chan error, 1)
			go func() { lockDone <- manager.Lock() }()
			select {
			case err := <-lockDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Lock could not proceed while the remote GET was stalled")
			}
			// Release the GET before verifying that it cannot install or write
			// against the now-locked attachment.
			release <- struct{}{}
			select {
			case err := <-done:
				if !errors.Is(err, ErrVaultSelectionChanged) || !manager.IsLocked() {
					t.Errorf("remote operation after Lock = %v, want selection conflict and locked vault", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("remote operation did not finish after releasing the GET")
			}
		})
	}
}

func TestRemoteSavePUTTimesOut(t *testing.T) {
	key := vault.MasterKey{Password: "Bellagio rehearsal"}
	var fixture bytes.Buffer
	if err := vault.SaveKDBXWithKey(&fixture, vault.Model{}, key); err != nil {
		t.Fatal(err)
	}
	client := webdav.Client{BaseURL: "https://bellagio.example.invalid", HTTPClient: &http.Client{
		Timeout: 50 * time.Millisecond,
		Transport: lifecycleRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPut {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			header := make(http.Header)
			header.Set("ETag", `"bellagio-v1"`)
			return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(fixture.Bytes()))}, nil
		}),
	}}
	var manager Manager
	if err := manager.OpenRemote(client, "bellagio.kdbx", key); err != nil {
		t.Fatal(err)
	}
	before := manager.EncodedBytes()
	if err := manager.Save(); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Save to stalled Bellagio PUT = %v, want deadline exceeded", err)
	}
	if !bytes.Equal(manager.EncodedBytes(), before) {
		t.Error("timed-out Bellagio PUT advanced the local persisted revision")
	}
}
