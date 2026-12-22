//go:build !darwin

package iossim

import "context"

func openHIDTransport(context.Context, Toolchain, string, HIDTransportMode) (hidSender, hidSender, HIDStatus, error) {
	return nil, nil, HIDStatus{}, ErrUnavailable
}

func openLegacyIndigoForDevice(Toolchain, string) (hidSender, error) {
	return nil, ErrUnavailable
}
