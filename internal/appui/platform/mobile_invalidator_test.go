package platform

import "testing"

func TestMobileSessionInvalidatorCanBeReplacedAndCleared(t *testing.T) {
	called := 0
	SetMobileSessionInvalidator(func() { called++ })
	t.Cleanup(func() { SetMobileSessionInvalidator(nil) })

	notifyMobileSessionInvalidator()
	if called != 1 {
		t.Fatalf("invalidator call count = %d, want 1", called)
	}
	SetMobileSessionInvalidator(nil)
	notifyMobileSessionInvalidator()
	if called != 1 {
		t.Fatalf("invalidator call count after clear = %d, want 1", called)
	}
}
