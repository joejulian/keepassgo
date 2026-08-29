//go:build !android

package platform

// MobileSession is a no-op implementation on non-Android platforms.
type MobileSession struct{}

func NewMobileSession(goos string) *MobileSession {
	return &MobileSession{}
}

func (*MobileSession) Start(string) error                    { return nil }
func (*MobileSession) NoteActivity() error                   { return nil }
func (*MobileSession) ConsumeActivityRequest() (bool, error) { return false, nil }
func (*MobileSession) ConsumeLockRequest() (bool, error)     { return false, nil }
func (*MobileSession) ConsumeAutofillAssociation() (string, error) {
	return "", nil
}
func (*MobileSession) CompleteAutofillAssociation(string) error { return nil }
func (*MobileSession) CompleteAutofillUnlock() error            { return nil }
func (*MobileSession) SetLocked(bool) error                     { return nil }
func (*MobileSession) Stop() error                              { return nil }
func (*MobileSession) BiometricAvailable() (bool, error)        { return false, nil }
func (*MobileSession) RequestBiometricUnlock() error            { return nil }
func (*MobileSession) ConsumeBiometricToken() (string, error)   { return "", nil }
func (*MobileSession) ConsumeBiometricError() (string, error)   { return "", nil }
func (*MobileSession) BiometricPending() (bool, error)          { return false, nil }
