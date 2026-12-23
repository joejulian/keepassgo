//go:build !android

package session

import "os"

func publishStagedVault(staged, destination string) error {
	if err := os.Link(staged, destination); err != nil {
		return err
	}
	// Do not report failure after committing the destination.
	removeStagedVault(staged)
	return nil
}
