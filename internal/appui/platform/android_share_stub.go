//go:build !android

package platform

func NewVaultSharer(goos string) VaultSharer {
	return nil
}
