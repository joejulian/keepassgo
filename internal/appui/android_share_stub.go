//go:build !android

package appui

func newPlatformVaultSharer(goos string) vaultSharer {
	return nil
}
