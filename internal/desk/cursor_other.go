//go:build !darwin

package desk

func CurrentCursorSeed() (int32, bool)         { return 0, false }
func CaptureSystemCursor() (CursorShape, bool) { return CursorShape{}, false }
