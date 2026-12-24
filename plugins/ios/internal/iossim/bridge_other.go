//go:build !darwin

package iossim

import (
	"context"
	"image"
	"time"

	"posse/internal/deviceui"
)

type Session struct{}

func OpenSession(context.Context, Toolchain, string, SessionOptions) (*Session, error) {
	return nil, ErrUnavailable
}

func ObserveHeadless(context.Context, Toolchain, string) (*deviceui.Observation, error) {
	return nil, ErrUnavailable
}

func ObserveHeadlessWithPool(context.Context, Toolchain, string, *HIDPool) (*deviceui.Observation, error) {
	return nil, ErrUnavailable
}

func invalidateSimDeviceCache(string) {}
func clearSimDeviceCache()            {}

func WaitVisualQuietHeadless(context.Context, Toolchain, string, time.Duration, time.Duration) bool {
	return false
}

func (s *Session) ActiveDisplayInfo() DisplayInfo { return DisplayInfo{} }
func (s *Session) Displays() []DisplayInfo        { return nil }
func (s *Session) FoldState() FoldState           { return FoldState{} }
func (s *Session) SetHingeAngle(context.Context, float64) (FoldState, error) {
	return FoldState{}, ErrUnavailable
}
func (s *Session) RefreshDisplays()         {}
func (s *Session) LastFrame() *image.RGBA   { return nil }
func (s *Session) LastFrameTime() time.Time { return time.Time{} }
func (s *Session) WaitVisualQuiet(context.Context, time.Duration, time.Duration) bool {
	return false
}
func (s *Session) ScrollPageAX(context.Context, string) (bool, bool, error) {
	return false, false, ErrUnavailable
}
func (s *Session) DeterministicDragUI(context.Context, int, int, int, int, int, int, int) error {
	return ErrUnavailable
}
func (s *Session) SimAlert(context.Context, string, string) (AlertResult, error) {
	return AlertResult{}, ErrUnavailable
}
func (s *Session) SimPerform(context.Context, string, int, int, int, int, *deviceui.Rect, *float64) (string, float64, error) {
	return "", 0, ErrUnavailable
}
func (s *Session) Touch(TouchAction, int, int, int, int) error              { return ErrUnavailable }
func (s *Session) TouchUI(TouchAction, int, int, int, int) error            { return ErrUnavailable }
func (s *Session) TouchTwo(TouchAction, int, int, int, int, int, int) error { return ErrUnavailable }
func (s *Session) HandlePointerTouch(int, TouchAction, int, int, int, int) error {
	return ErrUnavailable
}
func (s *Session) Scroll(float64, float64) error                    { return ErrUnavailable }
func (s *Session) ScrollAt(ScrollInput)                             {}
func (s *Session) PreemptScroll()                                   {}
func (s *Session) HIDTransportKind() HIDTransportKind               { return HIDTransportNone }
func (s *Session) HIDStatus() HIDStatus                             { return HIDStatus{} }
func (s *Session) Button(ButtonKind) error                          { return ErrUnavailable }
func (s *Session) AppSwitcher() error                               { return ErrUnavailable }
func (s *Session) Key(uint32) error                                 { return ErrUnavailable }
func (s *Session) KeyChord([]uint32, uint32) error                  { return ErrUnavailable }
func (s *Session) CopyPasteboard(context.Context, string) error     { return ErrUnavailable }
func (s *Session) TrySetFocusedAXValue(string) bool                 { return false }
func (s *Session) PasteText(context.Context, string) error          { return ErrUnavailable }
func (s *Session) ReplaceFocusedText(context.Context, string) error { return ErrUnavailable }
func (s *Session) Observe(context.Context) (*deviceui.Observation, error) {
	return nil, ErrUnavailable
}
func (s *Session) Close() error { return nil }
func (s *Session) RotateFoldable(context.Context, string) (FoldState, error) {
	return FoldState{}, ErrUnavailable
}
func (s *Session) SetFoldableOrientation(context.Context, string) (FoldState, error) {
	return FoldState{}, ErrUnavailable
}
