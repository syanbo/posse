//go:build !darwin

package devicemedia

import (
	"errors"
	"image"
)

type LosslessMP4Writer struct{}

func OpenLosslessMP4(_ string, _ image.Point) (*LosslessMP4Writer, error) {
	return nil, errors.New("lossless MP4 writer is only supported on macOS")
}

func (*LosslessMP4Writer) AppendRGBA(_ *image.RGBA, _ int64) (int64, error) {
	return 0, errors.New("lossless MP4 writer is only supported on macOS")
}

func (*LosslessMP4Writer) Finish(_ int64) (MuxH264Result, error) {
	return MuxH264Result{}, errors.New("lossless MP4 writer is only supported on macOS")
}

func (*LosslessMP4Writer) Cancel() {}

func ReadMP4Frames(_ string, _ map[int]bool, _ func(int, *image.RGBA) error) error {
	return errors.New("MP4 frame reader is only supported on macOS")
}
