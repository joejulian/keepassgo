//go:build !android

package platform

import (
	"context"
	"errors"
	"io"
)

func ChooseReadDocument(context.Context, DocumentReadOptions) (io.ReadCloser, error) {
	return nil, errors.New("document selection requires Android")
}
