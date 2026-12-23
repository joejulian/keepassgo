package platform

import (
	"sync"
	"sync/atomic"
)

var sharedVaultInboxRevision atomic.Uint64

// SharedVaultInboxRevision changes whenever Android publishes a complete share.
func SharedVaultInboxRevision() uint64 { return sharedVaultInboxRevision.Load() }

var mobileSessionInvalidator struct {
	mu       sync.RWMutex
	callback func()
}

// SetMobileSessionInvalidator registers the thread-safe window callback used
// when Android changes the vault lock state outside a Gio frame. Passing nil
// removes the callback during window teardown.
func SetMobileSessionInvalidator(callback func()) {
	mobileSessionInvalidator.mu.Lock()
	defer mobileSessionInvalidator.mu.Unlock()
	mobileSessionInvalidator.callback = callback
}

func notifyMobileSessionInvalidator() {
	mobileSessionInvalidator.mu.RLock()
	callback := mobileSessionInvalidator.callback
	mobileSessionInvalidator.mu.RUnlock()
	if callback != nil {
		callback()
	}
}
