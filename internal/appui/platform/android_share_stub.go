//go:build !android

package platform

import "log"

func NewVaultSharer(goos string) VaultSharer {
	return nil
}

func LogInfo(tag, msg string) {
	log.Printf("%s: %s", tag, msg)
}
