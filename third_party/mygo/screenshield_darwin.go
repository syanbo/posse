//go:build darwin

package mygo

import "github.com/egoist/mygo/internal/darwin"

// SetScreenShieldPresentation 在全屏隐私遮罩开启/关闭时切换 macOS 的
// NSApp presentationOptions（自动隐藏菜单栏与 Dock、禁止系统隐藏应用）。
func SetScreenShieldPresentation(active bool) {
	if !App.IsReady() {
		return
	}
	onMain(func() { darwin.SetScreenShieldPresentation(active) })
}

// SetScreenShieldNotifySuppressed 独立控制隐私屏保期间是否抑制前台及排队通知横幅。
func SetScreenShieldNotifySuppressed(suppress bool) {
	if !App.IsReady() {
		return
	}
	onMain(func() { darwin.SetScreenShieldNotifySuppressed(suppress) })
}

// HideCursorUntilMouseMoves 调用 NSCursor setHiddenUntilMouseMoves:，
// 在屏保静止时隐藏系统鼠标指针，物理鼠标移动后由系统自动恢复。
func HideCursorUntilMouseMoves(hide bool) {
	if !App.IsReady() {
		return
	}
	onMain(func() { darwin.HideCursorUntilMouseMoves(hide) })
}

// HasModalWindow 报告当前是否存在 macOS 应用级模态对话框。
func HasModalWindow() bool {
	if !App.IsReady() {
		return false
	}
	return onMainValue(darwin.HasModalWindow)
}

// PostMain 将 fn 排入主线程执行而不请求任何窗口重绘。
func PostMain(fn func()) {
	if fn == nil || !App.IsReady() {
		return
	}
	loop.post(fn)
}
