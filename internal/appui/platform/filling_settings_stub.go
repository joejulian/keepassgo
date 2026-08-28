//go:build !android

package platform

import "errors"

// FillingSettings represents Android's native filling setup screen.
type FillingSettings struct{}

// NewFillingSettings reports that native filling setup is unavailable.
func NewFillingSettings() *FillingSettings {
	return nil
}

// Open reports that native filling setup is unavailable.
func (*FillingSettings) Open() error {
	return errors.New("android filling setup is unavailable")
}
