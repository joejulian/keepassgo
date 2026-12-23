package session

import (
	"errors"
	"os"
	"path/filepath"
)

// resolveLocalVaultTarget resolves an existing path and confirms that the
// resolved name selects the same file as the original OS path.
func resolveLocalVaultTarget(path string) (string, error) {
	original := path
	if !filepath.IsAbs(path) && filepath.VolumeName(path) == "" && path != "" && !os.IsPathSeparator(path[0]) {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Abs and Join would collapse ".." before following intermediate links.
		path = dir + string(filepath.Separator) + path
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return "", err
	}
	actual, err := os.Stat(original)
	if err != nil {
		return "", err
	}
	resolved, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	if !os.SameFile(actual, resolved) {
		return "", errors.New("resolved vault path refers to a different file")
	}
	return target, nil
}
