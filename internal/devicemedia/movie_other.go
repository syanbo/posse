//go:build !darwin

package devicemedia

import (
	"errors"
	"image"
	"os"
)

func moveNewMovie(src, dst string) error { return os.Link(src, dst) }

func openMovie(string, image.Point, bool) (movieWriter, error) {
	return nil, errors.New("device movie recording requires macOS")
}
