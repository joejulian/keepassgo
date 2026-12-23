package clipboard

import (
	"errors"

	systemclipboard "github.com/atotto/clipboard"

	"git.julianfamily.org/keepassgo/internal/vault"
)

var ErrUnsupportedTarget = errors.New("unsupported clipboard target")
var ErrWriteFailed = errors.New("clipboard write failed")

type Target string

const (
	TargetUsername Target = "username"
	TargetPassword Target = "password"
	TargetURL      Target = "url"
)

type Writer interface {
	WriteText(text string) error
}

type Service struct {
	Writer Writer
}

func (s Service) Copy(model vault.Model, entryID string, target Target) error {
	entry, err := findEntry(model, entryID)
	if err != nil {
		return err
	}

	return s.CopyEntryField(entry, target)
}

// CopyEntryField copies a standard field from an entry or an editor draft.
func (s Service) CopyEntryField(entry vault.Entry, target Target) error {
	content, err := contentForTarget(entry, target)
	if err != nil {
		return err
	}

	if err := s.writer().WriteText(content); err != nil {
		return writeError{err: err}
	}

	return nil
}

// CopyCustomField writes an entry's custom string value to the clipboard.
// It returns ErrUnsupportedTarget when the requested key does not exist.
func (s Service) CopyCustomField(model vault.Model, entryID, key string) error {
	entry, err := findEntry(model, entryID)
	if err != nil {
		return err
	}
	return s.CopyEntryCustomField(entry, key)
}

// CopyEntryCustomField copies a custom string from an already resolved entry.
func (s Service) CopyEntryCustomField(entry vault.Entry, key string) error {
	content, ok := entry.Fields[key]
	if !ok {
		return ErrUnsupportedTarget
	}
	if err := s.writer().WriteText(content); err != nil {
		return writeError{err: err}
	}
	return nil
}

func (s Service) writer() Writer {
	if s.Writer != nil {
		return s.Writer
	}
	return systemWriter{}
}

func WriteText(text string) error {
	return systemWriter{}.WriteText(text)
}

func findEntry(model vault.Model, entryID string) (vault.Entry, error) {
	collections := [...][]vault.Entry{model.Entries, model.Templates, model.RecycleBin}
	for _, entries := range collections {
		for _, entry := range entries {
			if entry.ID == entryID {
				return entry, nil
			}
		}
	}
	return vault.Entry{}, vault.ErrEntryNotFound
}

func contentForTarget(entry vault.Entry, target Target) (string, error) {
	switch target {
	case TargetUsername:
		return entry.Username, nil
	case TargetPassword:
		return entry.Password, nil
	case TargetURL:
		return entry.URL, nil
	default:
		return "", ErrUnsupportedTarget
	}
}

type systemWriter struct{}

func (systemWriter) WriteText(text string) error {
	return systemclipboard.WriteAll(text)
}

type writeError struct {
	err error
}

func (e writeError) Error() string {
	return ErrWriteFailed.Error()
}

func (e writeError) Unwrap() error {
	return e.err
}

func (e writeError) Is(target error) bool {
	return target == ErrWriteFailed
}
