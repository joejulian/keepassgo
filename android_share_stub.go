//go:build !android

package keepassgo

func newPlatformVaultSharer(goos string) vaultSharer {
	return nil
}
