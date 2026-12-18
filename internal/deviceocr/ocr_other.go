//go:build !darwin

package deviceocr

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

func FindTextBoxes(context.Context, *image.RGBA, string, Options) ([]Box, error) {
	return nil, ErrUnavailable
}
