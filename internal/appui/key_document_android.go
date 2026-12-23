//go:build android

package appui

import (
	"context"
	"errors"
	"io"

	"git.julianfamily.org/keepassgo/internal/appui/platform"
)

func newRuntimeAndroidKeyFiles() *androidKeyFiles {
	return &androidKeyFiles{choose: func(ctx context.Context) (io.ReadCloser, error) {
		doc, err := platform.ChooseReadDocument(ctx, platform.DocumentReadOptions{MIMEType: "*/*"})
		if errors.Is(err, platform.ErrDocumentReadCancelled) {
			return doc, errKeyFilePickCancelled
		}
		return doc, err
	}}
}
