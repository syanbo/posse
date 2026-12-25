//go:build darwin && !ios

package darwin

import (
	"github.com/ebitengine/purego/objc"

	"github.com/egoist/mygo/internal/platform"
)

// Posse：全屏隐私屏保遮罩窗（ScreenShield）的 macOS 实现，独立成文件以减少上游 window.go 合并冲突。
const (
	nsScreenSaverWindowLevel = 1000
	screenShieldStyleMask    = styleNonactivatingPanel

	collectionStationary = 1 << 4

	presentationAutoHideDock           = 1 << 0
	presentationDisableHideApplication = 1 << 8

	// NSTrackingMouseEnteredAndExited | NSTrackingMouseMoved | NSTrackingActiveAlways | NSTrackingInVisibleRect
	shieldTrackingOptions = 0x01 | 0x02 | 0x80 | 0x200

	// kCGEventSourceUserData 用于区分远程桌面注入与电脑实体键鼠输入。
	cgFieldEventSourceUserData = 42
	// 实体指针位移防抖阈值（曼哈顿距离 18pt），避免桌面轻微震动误唤醒密码框。
	shieldLocalMoveThreshold = 18.0
)

var (
	screenShieldPresentationOn   bool
	screenShieldPrevOptions      uintptr
	screenShieldNotifySuppressed bool

	shieldLocalGlobal, shieldLocalLocal       id
	shieldLocalGlobalBlk, shieldLocalLocalBlk objc.Block
	shieldLocalBlocksMade                     bool
	shieldRemoteUserData                      int64
	shieldLocalIgnoreUserData                 int64
	shieldLocalOnInput                        func(clicked bool)
	shieldLocalMoveAnchor                     NSPoint
	shieldLocalHasAnchor                      bool
)

// registerScreenShieldClasses 注册全屏隐私遮罩专用面板类与纯黑底视图类。
// 必须继承 NSPanel 并搭配 styleNonactivatingPanel，WindowServer 才允许常规应用在
// 其他应用的原生全屏 Space 上方显示遮罩与交互浮窗。
func registerScreenShieldClasses() {
	classDef("MyGoScreenShieldWindow", "NSPanel", nil, []objc.MethodDef{
		// 原样返回 frameRect，防止 AppKit 在刘海屏或菜单栏未收起时把全屏遮罩压回 visibleFrame。
		method("constrainFrameRect:toScreen:", func(self id, _ objc.SEL, frame NSRect, _ id) NSRect {
			return frame
		}),
		method("canBecomeKeyWindow", func(self id, _ objc.SEL) bool {
			w := theBackend.byNSWindow[self]
			return w != nil && !w.opts.Blank
		}),
		method("canBecomeMainWindow", func(self id, _ objc.SEL) bool { return false }),
		// 吞掉 NSPanel 默认的 Esc 关闭行为（cancelOperation: 会绕过 windowShouldClose:）。
		method("cancelOperation:", func(self id, _ objc.SEL, _ id) {}),
	})

	fireActivity := func(self, ev id, clicked bool) {
		if theBackend == nil {
			return
		}
		if shouldIgnoreScreenShieldViewEvent(screenShieldEventUserData(ev), shieldRemoteUserData) {
			return
		}
		if w := theBackend.byShieldView[self]; w != nil && !w.closed && w.opts.OnActivity != nil {
			w.opts.OnActivity(clicked)
		}
	}
	classDef("MyGoScreenShieldView", "NSView", nil, []objc.MethodDef{
		method("acceptsFirstMouse:", func(self id, _ objc.SEL, _ id) bool { return true }),
		method("mouseMoved:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, false) }),
		method("mouseEntered:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, false) }),
		method("mouseDown:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, true) }),
		method("rightMouseDown:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, true) }),
		method("otherMouseDown:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, true) }),
		method("scrollWheel:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, false) }),
		method("keyDown:", func(self id, _ objc.SEL, ev id) { fireActivity(self, ev, true) }),
	})
}

// createScreenShield 创建无标题栏、无系统圆角、NSScreenSaverWindowLevel 的全屏隐私遮罩窗。
func (w *window) createScreenShield() {
	o := w.opts
	content := NSRect{Size: NSSize{float64(o.Width), float64(o.Height)}}
	// Borderless(0) | NonactivatingPanel：无标题栏与系统圆角，铺满屏幕四角不漏光，
	// 且允许 WindowServer 在其他应用的原生全屏 Space 上方正常上屏。
	w.win = msgInitWindow(send(class("MyGoScreenShieldWindow"), "alloc"), sel("initWithContentRect:styleMask:backing:defer:"),
		content, screenShieldStyleMask, nsBackingStoreBuffered, false)
	send(w.win, "setReleasedWhenClosed:", 0)
	w.delegate = alloc("MyGoWindowDelegate")
	send(w.win, "setDelegate:", uintptr(w.delegate))
	send(w.win, "setTitle:", uintptr(nsString(o.Title)))
	send(w.win, "setTabbingMode:", 2) // NSWindowTabbingModeDisallowed
	send(w.win, "setHidesOnDeactivate:", 0)
	// 禁止随 ⌘H 隐藏应用一起隐藏，保证穿透模式下隐藏主窗口时实体屏遮罩不露出桌面。
	send(w.win, "setCanHide:", 0)
	send(w.win, "setHasShadow:", 0)
	send(w.win, "setMovable:", 0)
	// 整值覆盖 collectionBehavior，避免 FullScreenAuxiliary 与 FullScreenPrimary/None 互斥崩溃。
	const behavior = collectionCanJoinAllSpaces | collectionFullScreenAuxiliary | collectionStationary | collectionIgnoresCycle
	send(w.win, "setCollectionBehavior:", uintptr(behavior))
	send(w.win, "setLevel:", uintptr(nsScreenSaverWindowLevel+o.ScreenShieldLevel))

	if o.Blank {
		loadSurface()
		if o.BackgroundColor != nil {
			send(w.win, "setBackgroundColor:", uintptr(nsColor(*o.BackgroundColor)))
		} else {
			send(w.win, "setBackgroundColor:", uintptr(send(class("NSColor"), "blackColor")))
		}
		send(w.win, "setOpaque:", 1)
		w.view = msgInitRect(send(class("MyGoScreenShieldView"), "alloc"), sel("initWithFrame:"), NSRect{Size: content.Size})
		send(w.view, "setAutoresizingMask:", nsViewWidthHeightSizable)
		w.shieldTracking = msgInitTracking(send(class("NSTrackingArea"), "alloc"), sel("initWithRect:options:owner:userInfo:"),
			NSRect{}, shieldTrackingOptions, w.view, 0)
		send(w.view, "addTrackingArea:", uintptr(w.shieldTracking))
		send(w.win, "setContentView:", uintptr(w.view))
		w.b.byShieldView[w.view] = w
	} else {
		w.fillWindow(content, o.CornerRadius)
	}

	r := platform.Rect{X: o.X, Y: o.Y, Width: o.Width, Height: o.Height}
	msgSetRectBool(w.win, sel("setFrame:display:"), rectToMac(r), false)
	w.register()
}

func (w *window) cleanupScreenShield() {
	if w.shieldTracking != 0 {
		send(w.view, "removeTrackingArea:", uintptr(w.shieldTracking))
		release(w.shieldTracking)
		w.shieldTracking = 0
	}
	if w.view != 0 {
		delete(w.b.byShieldView, w.view)
	}
}

// showScreenShield 按跨全屏 Space 安全顺序显示遮罩窗：
// 先 orderFrontRegardless 挂到当前 Space 并同步 orderedIn 状态（清零 orderedOut 恢复表面绘制），
// 交互浮窗再成为 key window 并激活应用。
func (w *window) showScreenShield(activate bool) {
	wasVisible := sendBool(w.win, "isVisible")
	send(w.win, "orderFrontRegardless")
	w.orderedIn(wasVisible)
	if !activate || w.opts.Blank {
		return
	}
	send(w.win, "makeKeyAndOrderFront:", 0)
	send(w.b.app, "activateIgnoringOtherApps:", 1)
}

func screenShieldEventUserData(ev id) int64 {
	if ev == 0 || cgEventGetIntegerValueField == nil {
		return 0
	}
	cgEv := send(ev, "CGEvent")
	if cgEv == 0 {
		return 0
	}
	return cgEventGetIntegerValueField(uintptr(cgEv), cgFieldEventSourceUserData)
}

func shouldIgnoreScreenShieldViewEvent(userData, remoteUserData int64) bool {
	return remoteUserData != 0 && userData == remoteUserData
}

// shouldTriggerScreenShieldLocalInput 过滤带远程注入标记的事件，仅对本机实体输入返回触发信号。
func shouldTriggerScreenShieldLocalInput(evType int, userData, ignoreUserData int64, loc NSPoint, anchor *NSPoint, hasAnchor *bool) (trigger bool, clicked bool) {
	if ignoreUserData != 0 && userData == ignoreUserData {
		*anchor = loc
		*hasAnchor = true
		return false, false
	}
	switch evType {
	case 1, 3, 25, 10: // NSEventTypeLeftMouseDown, RightMouseDown, OtherMouseDown, KeyDown
		*anchor = loc
		*hasAnchor = true
		return true, true
	case 2, 4, 26: // NSEventTypeLeftMouseUp, RightMouseUp, OtherMouseUp
		*anchor = loc
		*hasAnchor = true
		return false, false
	case 22: // NSEventTypeScrollWheel
		*anchor = loc
		*hasAnchor = true
		return true, false
	case 5, 6, 7, 27: // NSEventTypeMouseMoved, Left/Right/OtherMouseDragged
		if !*hasAnchor {
			*anchor = loc
			*hasAnchor = true
			return false, false
		}
		dx := loc.X - anchor.X
		if dx < 0 {
			dx = -dx
		}
		dy := loc.Y - anchor.Y
		if dy < 0 {
			dy = -dy
		}
		if dx+dy >= shieldLocalMoveThreshold {
			*anchor = loc
			return true, false
		}
		return false, false
	default:
		return false, false
	}
}

func handleScreenShieldLocalMonitorEvent(ev id) {
	cb := shieldLocalOnInput
	if cb == nil || ev == 0 {
		return
	}
	evType := sendInt(ev, "type")
	userData := screenShieldEventUserData(ev)
	loc := msgPoint(class("NSEvent"), sel("mouseLocation"))
	if trigger, clicked := shouldTriggerScreenShieldLocalInput(evType, userData, shieldLocalIgnoreUserData, loc, &shieldLocalMoveAnchor, &shieldLocalHasAnchor); trigger {
		cb(clicked)
	}
}

// SetScreenShieldLocalInputMonitor 在穿透态隐私屏保期间监听本机实体键鼠输入，
// 忽略携带 ignoreUserData 标记的远程注入事件；传 fn == nil 时卸载监听。
func SetScreenShieldLocalInputMonitor(ignoreUserData int64, fn func(clicked bool)) {
	if theBackend == nil || theBackend.app == 0 {
		return
	}
	withPool(func() {
		if fn == nil {
			shieldLocalOnInput = nil
			shieldLocalIgnoreUserData = 0
			shieldLocalHasAnchor = false
			if shieldLocalGlobal != 0 {
				send(class("NSEvent"), "removeMonitor:", uintptr(shieldLocalGlobal))
				release(shieldLocalGlobal)
				shieldLocalGlobal = 0
			}
			if shieldLocalLocal != 0 {
				send(class("NSEvent"), "removeMonitor:", uintptr(shieldLocalLocal))
				release(shieldLocalLocal)
				shieldLocalLocal = 0
			}
			return
		}
		loadSurface()
		if ignoreUserData != 0 {
			shieldRemoteUserData = ignoreUserData
		}
		shieldLocalIgnoreUserData = ignoreUserData
		shieldLocalOnInput = fn
		shieldLocalMoveAnchor = msgPoint(class("NSEvent"), sel("mouseLocation"))
		shieldLocalHasAnchor = true
		if shieldLocalGlobal != 0 || shieldLocalLocal != 0 {
			return
		}
		if !shieldLocalBlocksMade {
			shieldLocalBlocksMade = true
			shieldLocalGlobalBlk = newBlock(func(_ objc.Block, ev id) {
				handleScreenShieldLocalMonitorEvent(ev)
			})
			shieldLocalLocalBlk = newBlock(func(_ objc.Block, ev id) id {
				handleScreenShieldLocalMonitorEvent(ev)
				return ev
			})
		}
		// 全局监听仅订阅鼠标按下/抬起/移动/拖拽与滚轮（无需额外输入监控 TCC 授权），
		// 覆盖远程拖拽与松手以确保锚点实时对齐；本应用前台时额外监听按键。
		const globalMask = 1<<1 | 1<<2 | 1<<3 | 1<<4 | 1<<25 | 1<<26 | 1<<5 | 1<<6 | 1<<7 | 1<<27 | 1<<22
		const localMask = globalMask | 1<<10
		shieldLocalGlobal = retain(send(class("NSEvent"), "addGlobalMonitorForEventsMatchingMask:handler:", globalMask, uintptr(shieldLocalGlobalBlk)))
		shieldLocalLocal = retain(send(class("NSEvent"), "addLocalMonitorForEventsMatchingMask:handler:", localMask, uintptr(shieldLocalLocalBlk)))
	})
}

// SetScreenShieldPresentation 在屏保开启期间自动隐藏菜单栏与 Dock 并禁用应用隐藏，
// 不修改全局 visibleFrame，且绝不传入 NSApplicationPresentationFullScreen(1<<10) 或与其绑定的 AutoHideToolbar(1<<11)。
func SetScreenShieldPresentation(active bool) {
	if theBackend == nil || theBackend.app == 0 {
		return
	}
	const fullScreenOnlyMask = presentationFullScreen | presentationAutoHideToolbar
	withPool(func() {
		if active {
			if !screenShieldPresentationOn {
				screenShieldPrevOptions = uintptr(sendInt(theBackend.app, "presentationOptions")) &^ fullScreenOnlyMask
			}
			const opts = presentationAutoHideDock | presentationAutoHideMenuBar | presentationDisableHideApplication
			send(theBackend.app, "setPresentationOptions:", uintptr(opts))
			screenShieldPresentationOn = true
			return
		}
		if screenShieldPresentationOn {
			send(theBackend.app, "setPresentationOptions:", screenShieldPrevOptions&^fullScreenOnlyMask)
			screenShieldPresentationOn = false
			screenShieldPrevOptions = 0
		}
	})
}

// SetScreenShieldNotifySuppressed 独立控制隐私屏保期间是否抑制前台及排队通知横幅，
// 避免穿透态释放菜单栏/Dock presentationOptions 时泄露敏感通知。
func SetScreenShieldNotifySuppressed(suppress bool) {
	screenShieldNotifySuppressed = suppress
}

// HasModalWindow 报告当前是否存在应用级模态对话框（NSApp.modalWindow != nil）。
func HasModalWindow() bool {
	if theBackend == nil || theBackend.app == 0 {
		return false
	}
	return send(theBackend.app, "modalWindow") != 0
}

// HideCursorUntilMouseMoves 调用 NSCursor setHiddenUntilMouseMoves: 隐藏或恢复指针。
func HideCursorUntilMouseMoves(hide bool) {
	if theBackend == nil || theBackend.app == 0 {
		return
	}
	withPool(func() {
		send(class("NSCursor"), "setHiddenUntilMouseMoves:", boolArg(hide))
	})
}

// NativeWindowID 返回 macOS NSWindow 当前在 WindowServer 中的 CGWindowID；窗口尚未上屏或已关闭时返回 0。
func (w *window) NativeWindowID() uint32 {
	if w.closed || w.win == 0 {
		return 0
	}
	n := sendInt(w.win, "windowNumber")
	if n <= 0 {
		return 0
	}
	return uint32(n)
}
