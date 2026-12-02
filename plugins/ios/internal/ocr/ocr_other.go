//go:build !darwin

package ocr

import (
	"context"
	"image"
)

func Available() bool { return false }

func RecognizeFile(context.Context, string, Options) ([]Box, error) {
	return nil, ErrUnavailable
}

func RecognizeImage(context.Context, *image.RGBA, Options) ([]Box, error) {
	return nil, ErrUnavailable
}
