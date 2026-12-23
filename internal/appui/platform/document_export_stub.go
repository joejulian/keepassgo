//go:build !android

package platform

import "context"

// ChooseNewDocument is only available on Android.
func ChooseNewDocument(ctx context.Context, _ string) (*NewDocumentExport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, ErrDocumentExportUnavailable
}
