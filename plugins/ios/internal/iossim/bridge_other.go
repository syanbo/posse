//go:build !darwin

package iossim

import (
	"context"
	"image"

	"posse/internal/deviceui"
)

type Session struct{}

func OpenSession(context.Context, Toolchain, string, SessionOptions) (*Session, error) {
	return nil, ErrUnavailable
}

func ObserveHeadless(context.Context, Toolchain, string) (*deviceui.Observation, error) {
	return nil, ErrUnavailable
}

func (s *Session) ActiveDisplayInfo() DisplayInfo                           { return DisplayInfo{} }
func (s *Session) Displays() []DisplayInfo                                  { return nil }
func (s *Session) RefreshDisplays()                                         {}
func (s *Session) LastFrame() *image.RGBA                                   { return nil }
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
