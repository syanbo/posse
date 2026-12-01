//go:build !darwin

package androidmedia

import (
	"errors"
	"image"
	"os"
)

func moveNewMovie(src, dst string) error { return os.Link(src, dst) }

func openMovie(string, image.Point, bool) (movieWriter, error) {
	return nil, errors.New("Android movie recording requires macOS")
}
