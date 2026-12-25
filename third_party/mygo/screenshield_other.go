//go:build !darwin

package mygo

// SetScreenShieldPresentation 在非 macOS 平台上为空操作。
func SetScreenShieldPresentation(bool) {}

// SetScreenShieldNotifySuppressed 在非 macOS 平台上为空操作。
func SetScreenShieldNotifySuppressed(bool) {}

// SetScreenShieldLocalInputMonitor 在非 macOS 平台上为空操作。
func SetScreenShieldLocalInputMonitor(int64, func(bool)) {}

// HideCursorUntilMouseMoves 在非 macOS 平台上为空操作。
func HideCursorUntilMouseMoves(bool) {}

// HasModalWindow 在非 macOS 平台上始终返回 false。
func HasModalWindow() bool { return false }

// PostMain 将 fn 排入主线程执行而不请求任何窗口重绘。
func PostMain(fn func()) {
	if fn == nil || !App.IsReady() {
		return
	}
	loop.post(fn)
}
