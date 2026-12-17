//go:build !darwin

package deskclient

import (
	"errors"

	"posse/internal/desk"
)

type NativeViewHandlers struct {
	OnMove          func(x, y uint16)
	OnButton        func(down bool, button, clicks byte, x, y uint16)
	OnScroll        func(dx, dy int16)
	OnKey           func(down bool, hid uint16, mods byte)
	OnMagnify       func(phase byte, x, y uint16, delta int16)
	OnPointerHit    func()
	OnEscapeTap     func()
	OnDragState     func(active bool, count int, x, y uint16)
	OnFileDrop      func(paths []string, x, y uint16)
	OnDragOutProbe  func()
	OnDragOutStart  func(offer desk.DragSourceOffer, lastX, lastY uint16)
	OnDragOutPull   DragOutPullHandler
	OnDragOutResult func(batchID uint64, succeeded, total int, firstErr error)
}

type NativeView struct{}

func NewNativeView(NativeViewHandlers) (*NativeView, error) {
	return nil, errors.New("deskclient: native viewer only supported on macOS")
}

func (*NativeView) NativeView() uintptr                      { return 0 }
func (*NativeView) DisplayLayer() uintptr                    { return 0 }
func (*NativeView) SetVideoSize(int, int)                    {}
func (*NativeView) WindowNumber() uint32                     { return 0 }
func (*NativeView) SetPassthrough(bool) bool                 { return false }
func (*NativeView) PassthroughEnabled() bool                 { return false }
func (*NativeView) SetWindowKey(bool)                        {}
func (*NativeView) SetRemoteCursor(desk.CursorShape)         {}
func (*NativeView) SetRemoteDragOffer(*desk.DragSourceOffer) {}
func (*NativeView) CancelDragOut()                           {}
func (*NativeView) Close()                                   {}

type VideoDecoder struct{}

func NewVideoDecoder(uintptr, func(uint64), func(int, int), func()) (*VideoDecoder, error) {
	return nil, errors.New("deskclient: hardware video decoder only supported on macOS")
}

func (*VideoDecoder) Decode(AssembledFrame) error { return nil }
func (*VideoDecoder) VideoSize() (int, int)       { return 0, 0 }
func (*VideoDecoder) Close()                      {}
