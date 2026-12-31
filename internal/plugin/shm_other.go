//go:build !unix

package plugin

import (
	"errors"
	"image"
	"net"
	"os"
)

type SHMRing struct{}

func CreateSHMRing(string, int) (*SHMRing, error) {
	return nil, errors.New("shm frame ring is only supported on unix")
}

func CreateSHMRingAt(string, int) (*SHMRing, string, error) {
	return nil, "", errors.New("shm frame ring is only supported on unix")
}

func OpenSHMRingByPath(string) (*SHMRing, error) {
	return nil, errors.New("shm frame ring is only supported on unix")
}

func OpenSHMRingFromFile(*os.File) (*SHMRing, error) {
	return nil, errors.New("shm frame ring is only supported on unix")
}

func (*SHMRing) File() *os.File      { return nil }
func (*SHMRing) SlotCapacity() int   { return 0 }
func (*SHMRing) MappedBytes() uint64 { return 0 }
func (*SHMRing) Close() error        { return nil }
func (*SHMRing) WriteRGBA(int, int, int, int64, []byte) (uint64, error) {
	return 0, errors.New("shm frame ring is only supported on unix")
}
func (*SHMRing) WriteNV12(int, int, int, YUVMatrix, bool, int64, []byte, int, []byte, int) (uint64, error) {
	return 0, errors.New("shm frame ring is only supported on unix")
}
func (*SHMRing) CopyLatest(dst *image.RGBA, _ uint64) (*image.RGBA, FrameMeta, bool, error) {
	return dst, FrameMeta{}, false, errors.New("shm frame ring is only supported on unix")
}
func (*SHMRing) CopyLatestFrame(dstRGBA *image.RGBA, dstNV12 *NV12Frame, _ uint64) (*image.RGBA, *NV12Frame, FrameMeta, bool, bool, error) {
	return dstRGBA, dstNV12, FrameMeta{}, false, false, errors.New("shm frame ring is only supported on unix")
}
func SendFD(*net.UnixConn, *os.File) error {
	return errors.New("unix fd passing is not supported on this platform")
}
func RecvFD(*net.UnixConn, string) (*os.File, error) {
	return nil, errors.New("unix fd passing is not supported on this platform")
}
func Socketpair() (*net.UnixConn, *os.File, error) {
	return nil, nil, errors.New("unix socketpair is not supported on this platform")
}
