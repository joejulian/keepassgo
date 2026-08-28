//go:build android

package platform

// FillingSettings opens KeePassGO's native Android filling setup screen.
type FillingSettings struct{}

// NewFillingSettings returns the Android filling-settings launcher.
func NewFillingSettings() *FillingSettings {
	return &FillingSettings{}
}

// Open displays KeePassGO's native Android filling setup screen.
func (*FillingSettings) Open() error {
	return androidContextVoidCall(
		"org.julianfamily.keepassgo.AndroidFillingSettingsBridge",
		"open",
		"open Android filling setup",
	)
}
