//go:build !darwin

package iossim

import "context"

func SetHingeAngleHeadless(context.Context, Toolchain, string, *HIDPool, float64) (FoldState, DisplayInfo, error) {
	return FoldState{}, DisplayInfo{}, ErrUnavailable
}

func RotateFoldableHeadless(context.Context, Toolchain, string, *HIDPool, string) (FoldState, DisplayInfo, error) {
	return FoldState{}, DisplayInfo{}, ErrUnavailable
}
