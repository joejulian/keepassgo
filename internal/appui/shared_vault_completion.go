package appui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const sharedCompletionSuffix = ".completion"

var errShareInvariant = errors.New("shared vault completion identity changed")

// Rename preserves this identity across publication. Matching the name or
// bytes alone would let a pre-existing copy masquerade as our publication.
type sharedFileIdentity struct {
	Device  uint64 `json:"device"`
	Inode   uint64 `json:"inode"`
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtimeNs"`
}

type sharedVaultCompletion struct {
	Target     string              `json:"target"`
	Stage      string              `json:"stage"`
	Output     sharedFileIdentity  `json:"output"`
	Source     sharedFileIdentity  `json:"source"`
	LegacyName *sharedFileIdentity `json:"legacyName,omitempty"`
	Recorded   bool                `json:"recorded"`
	Abandoned  bool                `json:"abandoned,omitempty"`
}

func sharedIdentity(info os.FileInfo) (sharedFileIdentity, error) {
	dev, ino, ok := sharedVaultFileID(info)
	if !ok || ino == 0 || !info.Mode().IsRegular() {
		return sharedFileIdentity{}, errShareInvariant
	}
	return sharedFileIdentity{Device: dev, Inode: ino, Size: info.Size(), MtimeNS: info.ModTime().UnixNano()}, nil
}

func verifyShareFile(path string, want sharedFileIdentity) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	got, err := sharedIdentity(info)
	if err != nil || got != want {
		return errShareInvariant
	}
	return nil
}

func syncShareDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows does not support Sync on directory handles.
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func ensureShareDirectory(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if err := ensureShareDirectory(parent); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncShareDirectory(parent)
}

func writeDurableState(path string, content []byte, publish func(string, string) error) error {
	dir := filepath.Dir(path)
	if err := ensureShareDirectory(dir); err != nil {
		return fmt.Errorf("prepare state directory: %w", err)
	}
	stage, _, err := stageShareFile(dir, ".share-state-", content)
	if err != nil {
		return err
	}
	// Only remove this temporary path if publication did not consume it.
	if err := publish(stage, path); err != nil {
		return errors.Join(err, os.Remove(stage))
	}
	return syncShareDirectory(dir)
}

func stageShareFile(dir, pattern string, content []byte) (string, os.FileInfo, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", nil, err
	}
	name := f.Name()
	_, writeErr := f.Write(content)
	syncErr := f.Sync()
	info, statErr := f.Stat()
	if err := errors.Join(writeErr, syncErr, statErr, f.Close()); err != nil {
		return "", nil, errors.Join(err, os.Remove(name))
	}
	return name, info, nil
}

func (c sharedVaultCompletion) save(source string, publish func(string, string) error) error {
	content, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeDurableState(source+sharedCompletionSuffix, content, publish)
}

func loadShareCompletion(path, dir string) (sharedVaultCompletion, error) {
	var c sharedVaultCompletion
	journal := path + sharedCompletionSuffix
	info, err := os.Lstat(journal)
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<10 {
		return c, errShareInvariant
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		// A journal that was seen must never be mistaken for no reservation.
		return c, errShareInvariant
	}
	if json.Unmarshal(data, &c) != nil ||
		c.Target == c.Stage ||
		c.Target != filepath.Join(dir, filepath.Base(c.Target)) ||
		c.Stage != filepath.Join(dir, filepath.Base(c.Stage)) ||
		sharedVaultName(filepath.Base(c.Target)) != filepath.Base(c.Target) ||
		!strings.HasPrefix(filepath.Base(c.Stage), ".share-output-") ||
		c.Output.Inode == 0 || c.Source.Inode == 0 ||
		c.Output.Size <= 0 || c.Output.Size > maxSharedVaultBytes {
		return c, errShareInvariant
	}
	return c, nil
}

func reserveShareCompletion(path string, source sharedFileIdentity, legacy bool, dir, legacyName string, recents []string) (sharedVaultCompletion, error) {
	var c sharedVaultCompletion
	file, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return c, err
	}
	c.Source, err = sharedIdentity(info)
	if err != nil {
		return c, err
	}
	if c.Source != source {
		return c, errShareInvariant
	}
	name := defaultSharedName
	if !legacy {
		name, err = readSharedVaultName(file)
		if err != nil {
			return c, err
		}
	}
	if legacyName != "" {
		if info, err := os.Lstat(legacyName); err == nil && info.Mode().IsRegular() {
			id, err := sharedIdentity(info)
			if err != nil {
				return c, err
			}
			c.LegacyName = &id
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return c, err
		}
	}
	content, err := io.ReadAll(io.LimitReader(file, maxSharedVaultBytes+1))
	if err != nil {
		return c, err
	}
	if len(content) == 0 || len(content) > maxSharedVaultBytes {
		return c, errors.New("invalid shared vault size")
	}
	if err := verifyShareFile(path, c.Source); err != nil {
		return c, err
	}
	if err := ensureShareDirectory(dir); err != nil {
		return c, err
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	excluded := make(map[string]bool, len(recents))
	for _, recent := range recents {
		if absolute, err := filepath.Abs(recent); err == nil {
			excluded[absolute] = true
		}
	}
	absoluteDir, err := filepath.Abs(dir)
	if err != nil {
		return c, err
	}
	for n := 2; ; n++ {
		c.Target = filepath.Join(dir, name)
		if !excluded[filepath.Join(absoluteDir, name)] {
			if _, err := os.Lstat(c.Target); errors.Is(err, os.ErrNotExist) {
				break
			} else if err != nil {
				return c, err
			}
		}
		suffix := fmt.Sprintf("-%d%s", n, ext)
		name = stem + suffix
		if len(name) > maxSharedVaultName {
			name = fmt.Sprintf("shared-vault-%d%s", n, ext)
		}
	}
	c.Stage, info, err = stageShareFile(dir, ".share-output-", content)
	if err != nil {
		return c, err
	}
	c.Output, err = sharedIdentity(info)
	if err == nil {
		err = syncShareDirectory(dir)
	}
	if err != nil {
		return c, errors.Join(err, os.Remove(c.Stage))
	}
	if err := c.save(path, renameSharedVaultNoReplace); err != nil {
		// The journal rename may have succeeded before a directory sync
		// failed. Keep the stage in that case so retry can verify it.
		if _, statErr := os.Lstat(path + sharedCompletionSuffix); errors.Is(statErr, os.ErrNotExist) {
			err = errors.Join(err, os.Remove(c.Stage))
		}
		return c, err
	}
	return c, nil
}

func (c sharedVaultCompletion) publish(path string) error {
	if c.Abandoned {
		return errShareInvariant
	}
	// Retry may be entering after the journal rename but before its sync.
	if err := syncShareDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	if err := verifyShareFile(path, c.Source); err != nil && !(c.Recorded && errors.Is(err, os.ErrNotExist)) {
		return fmt.Errorf("verify inbox source: %w", err)
	}
	err := verifyShareFile(c.Target, c.Output)
	if errors.Is(err, os.ErrNotExist) && !c.Recorded {
		if err := verifyShareFile(c.Stage, c.Output); err != nil {
			return fmt.Errorf("verify reserved output: %w", err)
		}
		if err := renameSharedVaultNoReplace(c.Stage, c.Target); err != nil {
			return fmt.Errorf("publish reserved output: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("verify published output: %w", err)
	} else if _, err := os.Lstat(c.Stage); !errors.Is(err, os.ErrNotExist) {
		return errShareInvariant
	}
	return syncShareDirectory(filepath.Dir(c.Target))
}

func (c sharedVaultCompletion) cleanup(path, legacyName string) error {
	remove := removeVerifiedShareFile
	if c.Abandoned {
		// Never touch Target, even if it now has the expected identity.
		remove = removeOwnedShareFile
		if err := remove(c.Stage, c.Output); err != nil {
			return fmt.Errorf("remove abandoned stage: %w", err)
		}
		if err := syncShareDirectory(filepath.Dir(c.Stage)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		if !c.Recorded {
			return errShareInvariant
		}
		if err := verifyShareFile(c.Target, c.Output); err != nil {
			return fmt.Errorf("verify output before cleanup: %w", err)
		}
		if err := verifyShareFile(path, c.Source); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("verify source before cleanup: %w", err)
		}
	}
	if c.LegacyName != nil {
		if legacyName == "" || filepath.Dir(legacyName) != filepath.Dir(path) {
			return errShareInvariant
		}
		if err := remove(legacyName, *c.LegacyName); err != nil {
			return fmt.Errorf("remove legacy inbox metadata: %w", err)
		}
	}
	if err := remove(path, c.Source); err != nil {
		return fmt.Errorf("remove completed inbox item: %w", err)
	}
	dir := filepath.Dir(path)
	if err := syncShareDirectory(dir); err != nil {
		return err
	}
	if err := os.Remove(path + sharedCompletionSuffix); err != nil {
		return err
	}
	if err := syncShareDirectory(dir); err != nil {
		// Re-expose the recovery record for an in-process retry if the
		// deletion could not be made durable. Never replace a new record.
		return errors.Join(err, c.save(path, renameSharedVaultNoReplace))
	}
	return nil
}

func (c sharedVaultCompletion) outputUnavailable() bool {
	err := verifyShareFile(c.Target, c.Output)
	if !errors.Is(err, os.ErrNotExist) {
		return errors.Is(err, errShareInvariant)
	}
	if c.Recorded {
		return true
	}
	err = verifyShareFile(c.Stage, c.Output)
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, errShareInvariant)
}

func removeOwnedShareFile(path string, id sharedFileIdentity) error {
	err := removeVerifiedShareFile(path, id)
	if errors.Is(err, errShareInvariant) {
		return nil // The path was reused; it no longer belongs to this import.
	}
	return err
}

func removeVerifiedShareFile(path string, id sharedFileIdentity) error {
	if err := verifyShareFile(path, id); err == nil {
		return os.Remove(path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
