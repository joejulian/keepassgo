//go:build keepassgo_one_shot_document

package appui

import (
	"context"
	"errors"
	"io"

	"git.julianfamily.org/keepassgo/internal/appui/platform"
)

func androidSyncDocumentPicker() syncDocumentPicker {
	return func(ctx context.Context) (io.ReadCloser, error) {
		file, err := platform.ChooseReadDocument(ctx, platform.DocumentReadOptions{MIMEType: "*/*"})
		if errors.Is(err, platform.ErrDocumentReadCancelled) {
			return nil, context.Canceled
		}
		return file, err
	}
}
