//go:build darwin

package deskclient

import (
	"errors"
	"math"
	"runtime"
	"structs"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"posse/internal/desk"
)

// NativeViewHandlers 是原生桌面视频视图回传给业务层的输入与交互回调。
type NativeViewHandlers struct {
	OnMove          func(x, y uint16)
	OnButton        func(down bool, button, clicks byte, x, y uint16)
	OnScroll        func(dx, dy int16)
	OnKey           func(down bool, hid uint16, mods byte)
	OnMagnify       func(phase byte, x, y uint16, delta int16)
	OnPointerHit    func() // 点击画面区时收起工具栏非模态浮层（SF-2）
	OnEscapeTap     func() // 独立线程 CGEventTap 捕获逃生组合键时退出快捷键直通
	OnDragState     func(active bool, count int, x, y uint16)
	OnFileDrop      func(paths []string, x, y uint16)
	OnDragOutProbe  func()
	OnDragOutStart  func(offer desk.DragSourceOffer, lastX, lastY uint16)
	OnDragOutPull   DragOutPullHandler
	OnDragOutResult func(batchID uint64, succeeded, total int, firstErr error)
}

// NativeView 是基于纯 Go + purego 的 macOS 原生远程桌面视频视图：
// 承载 AVSampleBufferDisplayLayer 零拷贝上屏、完整捕获键鼠/多键/滚轮/双指缩放、
// 处理 ⌘+KeyUp 防粘键、支持独立线程 CGEventTap 系统快捷键直通，并实现 ui.PlatformView。
type NativeView struct {
	id    uintptr
	view  objc.ID
	layer objc.ID

	handlers NativeViewHandlers
	videoW   atomic.Int64
	videoH   atomic.Int64

	focused     atomic.Bool
	windowKey   atomic.Bool
	passthrough atomic.Bool

	mu           sync.Mutex
	closed       bool
	heldKeys     map[uint16]bool
	heldButtons  map[byte]bool
	lastX, lastY uint16
	lastModFlags uint64
	keyUpMonitor objc.ID
	keyUpBlock   objc.Block
	tapPort      atomic.Uintptr
	tapStop      atomic.Bool
	tapDone      chan struct{}
	tapCancel    func()

	pointerInside  atomic.Bool
	dragHoverCount atomic.Int32
	dragOutActive  atomic.Bool
	dragOutMu      sync.Mutex
	dragOut        dragOutTracker
	dragOutQueue   objc.ID
	dragOutBatches map[uint64]*dragOutBatch
	cursorMu       sync.Mutex
	remoteCursor   objc.ID
	hiddenCursor   objc.ID
	cursorCache    map[uint32]objc.ID
}

type nsPoint struct {
	_    structs.HostLayout
	X, Y float64
}

type nsSize struct {
	_    structs.HostLayout
	W, H float64
}

type nsRect struct {
	_      structs.HostLayout
	Origin nsPoint
	Size   nsSize
}

type viewRuntimeAPI struct {
	once sync.Once
	err  error

	viewClass    objc.Class
	clsLayer     objc.ID
	clsEvent     objc.ID
	clsString    objc.ID
	clsTrackArea objc.ID
	clsCursor    objc.ID
	clsImage     objc.ID
	clsData      objc.ID
	clsArray     objc.ID
	clsURL       objc.ID

	msgSend     uintptr
	poolPush    func() unsafe.Pointer
	poolPop     func(unsafe.Pointer)
	alloc       func(objc.ID, objc.SEL) objc.ID
	init        func(objc.ID, objc.SEL) objc.ID
	release     func(objc.ID, objc.SEL)
	voidCall    func(objc.ID, objc.SEL)
	setBool     func(objc.ID, objc.SEL, bool)
	setPtr      func(objc.ID, objc.SEL, uintptr)
	getPtr      func(objc.ID, objc.SEL) objc.ID
	getInt      func(objc.ID, objc.SEL) int
	getU16      func(objc.ID, objc.SEL) uint16
	getU64      func(objc.ID, objc.SEL) uint64
	getF64      func(objc.ID, objc.SEL) float64
	nsStrUTF8   func(objc.ID, objc.SEL, unsafe.Pointer) objc.ID
	utf8Str     func(objc.ID, objc.SEL) unsafe.Pointer
	objAt       func(objc.ID, objc.SEL, int) objc.ID
	arrayCount  func(objc.ID, objc.SEL, unsafe.Pointer, int) objc.ID
	dataBytes   func(objc.ID, objc.SEL, unsafe.Pointer, uintptr) objc.ID
	initWithObj func(objc.ID, objc.SEL, objc.ID) objc.ID
	convertPt   func(objc.ID, objc.SEL, nsPoint, objc.ID) nsPoint
	locInWin    func(objc.ID, objc.SEL) nsPoint
	addMonitor  func(objc.ID, objc.SEL, uint64, uintptr) objc.ID
	remMonitor  func(objc.ID, objc.SEL, objc.ID)
	makeFirst   func(objc.ID, objc.SEL, objc.ID) bool
	isKeyWin    func(objc.ID, objc.SEL) bool
	gravityFill uintptr

	// CGEventTap 独立线程快捷键直通符号
	axTrusted          func() bool
	cgTapCreate        func(uint32, uint32, uint32, uint64, uintptr, uintptr) uintptr
	cgTapEnable        func(uintptr, bool)
	cgGetFlags         func(uintptr) uint64
	cgGetInt           func(uintptr, uint32) int64
	cfMachSource       func(uintptr, uintptr, int) uintptr
	cfRunLoopCur       func() uintptr
	cfRunLoopAdd       func(uintptr, uintptr, uintptr)
	cfRunLoopRunInMode func(uintptr, float64, bool) int32
	cfRunLoopStop      func(uintptr)
	cfRunLoopWakeUp    func(uintptr)
	cfRelease          func(uintptr)
	cfCommonModes      uintptr
	cfDefaultMode      uintptr
	tapCallback        uintptr
}

var (
	vAPI      viewRuntimeAPI
	viewsMu   sync.RWMutex
	viewsByID = map[objc.ID]*NativeView{}
	tapMu     sync.RWMutex
	tapByID   = map[uintptr]*NativeView{}
	nextTapID atomic.Uintptr
)

func (a *viewRuntimeAPI) withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := a.poolPush()
	defer a.poolPop(p)
	fn()
}

func (a *viewRuntimeAPI) load() error {
	a.once.Do(func() {
		objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		_, _ = purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		avf, _ := purego.Dlopen("/System/Library/Frameworks/AVFoundation.framework/AVFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		cg, _ := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		cf, _ := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		as, _ := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_GLOBAL|purego.RTLD_NOW)

		sendAddr, err := purego.Dlsym(objcLib, "objc_msgSend")
		if err != nil {
			a.err = err
			return
		}
		a.msgSend = sendAddr

		reg := func(dst any, lib uintptr, name string) {
			if lib == 0 {
				return
			}
			if sym, e := purego.Dlsym(lib, name); e == nil {
				purego.RegisterFunc(dst, sym)
			}
		}
		reg(&a.poolPush, objcLib, "objc_autoreleasePoolPush")
		reg(&a.poolPop, objcLib, "objc_autoreleasePoolPop")
		purego.RegisterFunc(&a.alloc, sendAddr)
		purego.RegisterFunc(&a.init, sendAddr)
		purego.RegisterFunc(&a.release, sendAddr)
		purego.RegisterFunc(&a.voidCall, sendAddr)
		purego.RegisterFunc(&a.setBool, sendAddr)
		purego.RegisterFunc(&a.setPtr, sendAddr)
		purego.RegisterFunc(&a.getPtr, sendAddr)
		purego.RegisterFunc(&a.getInt, sendAddr)
		purego.RegisterFunc(&a.getU16, sendAddr)
		purego.RegisterFunc(&a.getU64, sendAddr)
		purego.RegisterFunc(&a.getF64, sendAddr)
		purego.RegisterFunc(&a.nsStrUTF8, sendAddr)
		purego.RegisterFunc(&a.utf8Str, sendAddr)
		purego.RegisterFunc(&a.objAt, sendAddr)
		purego.RegisterFunc(&a.arrayCount, sendAddr)
		purego.RegisterFunc(&a.dataBytes, sendAddr)
		purego.RegisterFunc(&a.initWithObj, sendAddr)
		purego.RegisterFunc(&a.convertPt, sendAddr)
		purego.RegisterFunc(&a.locInWin, sendAddr)
		purego.RegisterFunc(&a.addMonitor, sendAddr)
		purego.RegisterFunc(&a.remMonitor, sendAddr)
		purego.RegisterFunc(&a.makeFirst, sendAddr)
		purego.RegisterFunc(&a.isKeyWin, sendAddr)

		if avf != 0 {
			if sym, e := purego.Dlsym(avf, "AVLayerVideoGravityResizeAspect"); e == nil {
				a.gravityFill = readWord(sym)
			}
		}
		reg(&a.axTrusted, as, "AXIsProcessTrusted")
		reg(&a.cgTapCreate, cg, "CGEventTapCreate")
		reg(&a.cgTapEnable, cg, "CGEventTapEnable")
		reg(&a.cgGetFlags, cg, "CGEventGetFlags")
		reg(&a.cgGetInt, cg, "CGEventGetIntegerValueField")
		reg(&a.cfMachSource, cf, "CFMachPortCreateRunLoopSource")
		reg(&a.cfRunLoopCur, cf, "CFRunLoopGetCurrent")
		reg(&a.cfRunLoopAdd, cf, "CFRunLoopAddSource")
		reg(&a.cfRunLoopRunInMode, cf, "CFRunLoopRunInMode")
		reg(&a.cfRunLoopStop, cf, "CFRunLoopStop")
		reg(&a.cfRunLoopWakeUp, cf, "CFRunLoopWakeUp")
		reg(&a.cfRelease, cf, "CFRelease")
		if cf != 0 {
			if sym, e := purego.Dlsym(cf, "kCFRunLoopCommonModes"); e == nil {
				a.cfCommonModes = readWord(sym)
			}
			if sym, e := purego.Dlsym(cf, "kCFRunLoopDefaultMode"); e == nil {
				a.cfDefaultMode = readWord(sym)
			}
		}
		a.tapCallback = purego.NewCallback(cgEventTapProc)

		a.clsLayer = objc.ID(objc.GetClass("AVSampleBufferDisplayLayer"))
		a.clsEvent = objc.ID(objc.GetClass("NSEvent"))
		a.clsString = objc.ID(objc.GetClass("NSString"))
		a.clsTrackArea = objc.ID(objc.GetClass("NSTrackingArea"))
		a.clsCursor = objc.ID(objc.GetClass("NSCursor"))
		a.clsImage = objc.ID(objc.GetClass("NSImage"))
		a.clsData = objc.ID(objc.GetClass("NSData"))
		a.clsArray = objc.ID(objc.GetClass("NSArray"))
		a.clsURL = objc.ID(objc.GetClass("NSURL"))
		if a.clsLayer == 0 {
			a.err = errors.New("deskclient: AVSampleBufferDisplayLayer class unavailable")
			return
		}

		// 动态注册 PosseDeskViewerView 子类（NSView），确保进程级只注册一次。
		cls, err := objc.RegisterClass(
			"PosseDeskViewerView",
			objc.GetClass("NSView"),
			nil,
			nil,
			[]objc.MethodDef{
				{Cmd: objc.RegisterName("acceptsFirstResponder"), Fn: func(self objc.ID, _ objc.SEL) bool { return true }},
				{Cmd: objc.RegisterName("acceptsFirstMouse:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID) bool { return true }},
				{Cmd: objc.RegisterName("becomeFirstResponder"), Fn: viewBecomeFirstResponder},
				{Cmd: objc.RegisterName("resignFirstResponder"), Fn: viewResignFirstResponder},
				{Cmd: objc.RegisterName("mouseEntered:"), Fn: viewMouseEntered},
				{Cmd: objc.RegisterName("mouseExited:"), Fn: viewMouseExited},
				{Cmd: objc.RegisterName("cursorUpdate:"), Fn: viewCursorUpdate},
				{Cmd: objc.RegisterName("mouseMoved:"), Fn: viewMouseMoved},
				{Cmd: objc.RegisterName("mouseDragged:"), Fn: viewMouseDragged},
				{Cmd: objc.RegisterName("rightMouseDragged:"), Fn: viewMouseMoved},
				{Cmd: objc.RegisterName("otherMouseDragged:"), Fn: viewMouseMoved},
				{Cmd: objc.RegisterName("mouseDown:"), Fn: viewMouseDown},
				{Cmd: objc.RegisterName("mouseUp:"), Fn: viewMouseUp},
				{Cmd: objc.RegisterName("rightMouseDown:"), Fn: viewRightMouseDown},
				{Cmd: objc.RegisterName("rightMouseUp:"), Fn: viewRightMouseUp},
				{Cmd: objc.RegisterName("otherMouseDown:"), Fn: viewOtherMouseDown},
				{Cmd: objc.RegisterName("otherMouseUp:"), Fn: viewOtherMouseUp},
				{Cmd: objc.RegisterName("scrollWheel:"), Fn: viewScrollWheel},
				{Cmd: objc.RegisterName("magnifyWithEvent:"), Fn: viewMagnify},
				{Cmd: objc.RegisterName("keyDown:"), Fn: viewKeyDown},
				{Cmd: objc.RegisterName("keyUp:"), Fn: viewKeyUp},
				{Cmd: objc.RegisterName("flagsChanged:"), Fn: viewFlagsChanged},
				{Cmd: objc.RegisterName("performKeyEquivalent:"), Fn: viewPerformKeyEquivalent},
				{Cmd: objc.RegisterName("draggingEntered:"), Fn: viewDraggingEntered},
				{Cmd: objc.RegisterName("draggingUpdated:"), Fn: viewDraggingUpdated},
				{Cmd: objc.RegisterName("draggingExited:"), Fn: viewDraggingExited},
				{Cmd: objc.RegisterName("performDragOperation:"), Fn: viewPerformDragOperation},
			},
		)
		if err != nil {
			a.err = err
			return
		}
		a.viewClass = cls
	})
	return a.err
}

// NewNativeView 创建承载 AVSampleBufferDisplayLayer 的原生 NSView（须在主线程调用）。
func NewNativeView(h NativeViewHandlers) (*NativeView, error) {
	if err := vAPI.load(); err != nil {
		return nil, err
	}
	nv := &NativeView{
		id:          nextTapID.Add(1),
		handlers:    h,
		heldKeys:    map[uint16]bool{},
		heldButtons: map[byte]bool{},
		cursorCache: map[uint32]objc.ID{},
	}
	vAPI.withPool(func() {
		v := vAPI.init(vAPI.alloc(objc.ID(vAPI.viewClass), objc.RegisterName("alloc")), objc.RegisterName("init"))
		layer := vAPI.init(vAPI.alloc(vAPI.clsLayer, objc.RegisterName("alloc")), objc.RegisterName("init"))
		if vAPI.gravityFill != 0 {
			vAPI.setPtr(layer, objc.RegisterName("setVideoGravity:"), vAPI.gravityFill)
		}
		// AppKit 规定 layer-hosting 视图必须先 setLayer: 再 setWantsLayer:YES，
		// 这样缩放窗口时默认 layout 会自动同步 AVSampleBufferDisplayLayer 的 frame 与 contentsScale。
		vAPI.setPtr(v, objc.RegisterName("setLayer:"), uintptr(layer))
		vAPI.setBool(v, objc.RegisterName("setWantsLayer:"), true)

		// MF-2 + Wave 2B：注册 NSTrackingArea（MouseEnteredAndExited | MouseMoved | CursorUpdate | ActiveInKeyWindow | InVisibleRect），
		// 确保移动光标能稳定收到 mouseMoved:，且 0 延迟本地光标能在进入/移动/离开视频区时即时切换与还原。
		if vAPI.clsTrackArea != 0 {
			const trackOpts = uint64(0x01 | 0x02 | 0x04 | 0x20 | 0x200)
			ta := vAPI.alloc(vAPI.clsTrackArea, objc.RegisterName("alloc"))
			ta = objc.Send[objc.ID](ta, objc.RegisterName("initWithRect:options:owner:userInfo:"), nsRect{}, trackOpts, v, objc.ID(0))
			if ta != 0 {
				vAPI.setPtr(v, objc.RegisterName("addTrackingArea:"), uintptr(ta))
				vAPI.release(ta, objc.RegisterName("release"))
			}
		}

		// Wave 3：注册 Finder 文件拖拽接收类型，允许本机文件直接拖入远程桌面画面投递至远端窗口。
		if vAPI.clsArray != 0 && vAPI.clsString != 0 {
			types := [2]uintptr{
				uintptr(vAPI.makeNSString("public.file-url")),
				uintptr(vAPI.makeNSString("NSFilenamesPboardType")),
			}
			arr := vAPI.arrayCount(vAPI.clsArray, objc.RegisterName("arrayWithObjects:count:"), unsafe.Pointer(&types[0]), len(types))
			if arr != 0 {
				vAPI.setPtr(v, objc.RegisterName("registerForDraggedTypes:"), uintptr(arr))
			}
		}

		nv.view = v
		nv.layer = layer

		// 挂载本进程 NSEventMaskKeyUp (1<<11) 局部监听，补获按住 ⌘ 时被 AppKit 吞掉的 KeyUp 防止远端粘键；
		// 严格限定仅事件窗口与本视图所在窗口一致且处于活动焦点时才消费，不截走主窗口终端输入。
		selWin := objc.RegisterName("window")
		blk := objc.NewBlock(func(_ objc.Block, ev objc.ID) objc.ID {
			if nv.isActiveInputTarget() {
				evWin := vAPI.getPtr(ev, selWin)
				myWin := vAPI.getPtr(v, selWin)
				if evWin != 0 && evWin == myWin {
					nv.handleKeyEvent(ev, false)
				}
			}
			return ev
		})
		nv.keyUpBlock = blk
		nv.keyUpMonitor = vAPI.addMonitor(vAPI.clsEvent, objc.RegisterName("addLocalMonitorForEventsMatchingMask:handler:"), 1<<11, uintptr(blk))
	})

	viewsMu.Lock()
	viewsByID[nv.view] = nv
	viewsMu.Unlock()
	tapMu.Lock()
	tapByID[nv.id] = nv
	tapMu.Unlock()
	return nv, nil
}

// NativeView 实现 mygo/ui.PlatformView 接口。
func (nv *NativeView) NativeView() uintptr {
	nv.mu.Lock()
	defer nv.mu.Unlock()
	if nv.closed {
		return 0
	}
	return uintptr(nv.view)
}

func (nv *NativeView) DisplayLayer() uintptr {
	nv.mu.Lock()
	l := nv.layer
	nv.mu.Unlock()
	return uintptr(l)
}

func (nv *NativeView) SetVideoSize(w, h int) {
	nv.videoW.Store(int64(w))
	nv.videoH.Store(int64(h))
}

// WindowNumber 返回托管该视图的 NSWindow 对应的 CGWindowID，用于本机环回调试自动排除（NH-3）。
func (nv *NativeView) WindowNumber() uint32 {
	var id uint32
	vAPI.withPool(func() {
		nv.mu.Lock()
		v := nv.view
		closed := nv.closed
		nv.mu.Unlock()
		if closed || v == 0 {
			return
		}
		win := vAPI.getPtr(v, objc.RegisterName("window"))
		if win != 0 {
			if n := vAPI.getInt(win, objc.RegisterName("windowNumber")); n > 0 {
				id = uint32(n)
			}
		}
	})
	return id
}

// SetPassthrough 开关独立线程 CGEventTap 系统快捷键直通模式（需要本机辅助功能权限）。
func (nv *NativeView) SetPassthrough(on bool) bool {
	if !on {
		nv.passthrough.Store(false)
		nv.stopEventTap()
		return true
	}
	if vAPI.axTrusted == nil || !vAPI.axTrusted() {
		nv.passthrough.Store(false)
		return false
	}
	nv.passthrough.Store(true)
	nv.startEventTap()
	return true
}

func (nv *NativeView) PassthroughEnabled() bool { return nv.passthrough.Load() }

// SetWindowKey 同步宿主 NSWindow 的激活状态（OnFocus/OnBlur）；
// AppKit 窗口切到后台时不会调用 resignFirstResponder，因此必须显式降级并释放按住的键鼠。
func (nv *NativeView) SetWindowKey(key bool) {
	nv.windowKey.Store(key)
	if !key {
		nv.releaseAllHeld()
	}
}

func (nv *NativeView) isActiveInputTarget() bool {
	return nv.focused.Load() && nv.windowKey.Load()
}

// Close 释放本地监听、独立线程 CGEventTap 与原生视图引用（须在 mygo.ReleaseNativeView 之后于主线程调用）。
func (nv *NativeView) Close() {
	nv.mu.Lock()
	if nv.closed {
		nv.mu.Unlock()
		return
	}
	nv.closed = true
	v := nv.view
	layer := nv.layer
	mon := nv.keyUpMonitor
	blk := nv.keyUpBlock
	nv.view = 0
	nv.layer = 0
	nv.keyUpMonitor = 0
	nv.keyUpBlock = 0
	nv.mu.Unlock()

	nv.focused.Store(false)
	nv.windowKey.Store(false)
	nv.pointerInside.Store(false)
	nv.passthrough.Store(false)
	nv.stopEventTap()
	nv.closeDragOut()
	nv.releaseAllHeld()

	wasInside := nv.pointerInside.Swap(false)
	nv.cursorMu.Lock()
	cachedCursors := nv.cursorCache
	nv.cursorCache = nil
	hiddenCur := nv.hiddenCursor
	nv.hiddenCursor = 0
	nv.remoteCursor = 0
	nv.cursorMu.Unlock()

	viewsMu.Lock()
	delete(viewsByID, v)
	viewsMu.Unlock()
	tapMu.Lock()
	delete(tapByID, nv.id)
	tapMu.Unlock()

	vAPI.withPool(func() {
		if wasInside && vAPI.clsCursor != 0 {
			if arrow := standardNSCursor(desk.CursorStdArrow); arrow != 0 {
				vAPI.voidCall(arrow, objc.RegisterName("set"))
			}
		}
		for _, cur := range cachedCursors {
			if cur != 0 {
				vAPI.release(cur, objc.RegisterName("release"))
			}
		}
		if hiddenCur != 0 {
			vAPI.release(hiddenCur, objc.RegisterName("release"))
		}
		if mon != 0 {
			vAPI.remMonitor(vAPI.clsEvent, objc.RegisterName("removeMonitor:"), mon)
		}
		if blk != 0 {
			blk.Release()
		}
		if layer != 0 {
			vAPI.release(layer, objc.RegisterName("release"))
		}
		if v != 0 {
			vAPI.release(v, objc.RegisterName("release"))
		}
	})
}

func lookupView(self objc.ID) *NativeView {
	viewsMu.RLock()
	nv := viewsByID[self]
	viewsMu.RUnlock()
	return nv
}

func (nv *NativeView) viewBounds() nsRect {
	// 使用 objc.Send[nsRect] 兼容 darwin/arm64 与 darwin/amd64（objc_msgSend_stret）
	return objc.Send[nsRect](nv.view, objc.RegisterName("bounds"))
}

func (nv *NativeView) eventNormPoint(ev objc.ID) (uint16, uint16, bool) {
	loc := vAPI.locInWin(ev, objc.RegisterName("locationInWindow"))
	pt := vAPI.convertPt(nv.view, objc.RegisterName("convertPoint:fromView:"), loc, 0)
	b := nv.viewBounds()
	// NSView 默认左下角为原点，转换为左上角原点（Y 向下）
	yTop := b.Size.H - pt.Y
	nx, ny, inside := NormalizeVideoPoint(pt.X, yTop, b.Size.W, b.Size.H, float64(nv.videoW.Load()), float64(nv.videoH.Load()))
	nv.mu.Lock()
	nv.lastX, nv.lastY = nx, ny
	nv.mu.Unlock()
	return nx, ny, inside
}

func (nv *NativeView) releaseAllHeld() {
	nv.dragOutMu.Lock()
	nv.dragOut.OnLeftUp()
	nv.dragOutMu.Unlock()

	nv.mu.Lock()
	keys := make([]uint16, 0, len(nv.heldKeys))
	for k := range nv.heldKeys {
		keys = append(keys, k)
	}
	clear(nv.heldKeys)
	btns := make([]byte, 0, len(nv.heldButtons))
	for b := range nv.heldButtons {
		btns = append(btns, b)
	}
	clear(nv.heldButtons)
	x, y := nv.lastX, nv.lastY
	nv.lastModFlags = 0
	nv.mu.Unlock()

	if nv.handlers.OnKey != nil {
		for _, k := range keys {
			nv.handlers.OnKey(false, k, 0)
		}
	}
	if nv.handlers.OnButton != nil {
		for _, b := range btns {
			nv.handlers.OnButton(false, b, 1, x, y)
		}
	}
}

func (nv *NativeView) handleKeyEvent(ev objc.ID, down bool) {
	vk := vAPI.getU16(ev, objc.RegisterName("keyCode"))
	hid, ok := MacKeyCodeToHID(vk)
	if !ok {
		return
	}
	flags := vAPI.getU64(ev, objc.RegisterName("modifierFlags"))
	mods := NSEventFlagsToDeskMods(flags)
	nv.mu.Lock()
	if down {
		nv.heldKeys[hid] = true
	} else {
		if !nv.heldKeys[hid] {
			nv.mu.Unlock()
			return
		}
		delete(nv.heldKeys, hid)
	}
	nv.mu.Unlock()
	// NH-DO-1：远端拖拽过程中用户按 Esc 取消拖拽时，同步清空本地已装载报价，防止仍按住左键移出窗口误触发。
	if down && hid == 0x29 {
		nv.dragOutMu.Lock()
		nv.dragOut.SetOffer(nil)
		nv.dragOutMu.Unlock()
	}
	if nv.handlers.OnKey != nil {
		nv.handlers.OnKey(down, hid, mods)
	}
}

func (nv *NativeView) handleFlagsChanged(ev objc.ID) {
	vk := vAPI.getU16(ev, objc.RegisterName("keyCode"))
	hid, ok := MacKeyCodeToHID(vk)
	if !ok {
		return
	}
	flags := vAPI.getU64(ev, objc.RegisterName("modifierFlags"))
	mods := NSEventFlagsToDeskMods(flags)
	var down bool
	switch hid {
	case 0xE0:
		down = mods&desk.ModLCtrl != 0
	case 0xE1:
		down = mods&desk.ModLShift != 0
	case 0xE2:
		down = mods&desk.ModLAlt != 0
	case 0xE3:
		down = mods&desk.ModLGUI != 0
	case 0xE4:
		down = mods&desk.ModRCtrl != 0
	case 0xE5:
		down = mods&desk.ModRShift != 0
	case 0xE6:
		down = mods&desk.ModRAlt != 0
	case 0xE7:
		down = mods&desk.ModRGUI != 0
	case 0x39:
		down = flags&(1<<16) != 0
	default:
		return
	}
	nv.mu.Lock()
	nv.lastModFlags = flags
	if down {
		nv.heldKeys[hid] = true
	} else {
		delete(nv.heldKeys, hid)
	}
	nv.mu.Unlock()
	if nv.handlers.OnKey != nil {
		nv.handlers.OnKey(down, hid, mods)
	}
}

func viewBecomeFirstResponder(self objc.ID, _ objc.SEL) bool {
	if nv := lookupView(self); nv != nil {
		nv.focused.Store(true)
		if win := vAPI.getPtr(self, objc.RegisterName("window")); win != 0 && vAPI.isKeyWin(win, objc.RegisterName("isKeyWindow")) {
			nv.windowKey.Store(true)
		}
	}
	return true
}

func viewResignFirstResponder(self objc.ID, _ objc.SEL) bool {
	if nv := lookupView(self); nv != nil {
		nv.focused.Store(false)
		nv.releaseAllHeld()
	}
	return true
}

func viewMouseMoved(self objc.ID, _ objc.SEL, ev objc.ID) {
	nv := lookupView(self)
	if nv == nil || nv.handlers.OnMove == nil {
		return
	}
	nx, ny, _ := nv.eventNormPoint(ev)
	nv.handlers.OnMove(nx, ny)
}

func viewMouseDragged(self objc.ID, _ objc.SEL, ev objc.ID) {
	nv := lookupView(self)
	if nv == nil {
		return
	}
	if nv.handlers.OnDragOutPull != nil && !nv.dragOutActive.Load() {
		loc := vAPI.locInWin(ev, objc.RegisterName("locationInWindow"))
		pt := vAPI.convertPt(nv.view, objc.RegisterName("convertPoint:fromView:"), loc, 0)
		b := nv.viewBounds()
		nv.dragOutMu.Lock()
		wantProbe, trigger := nv.dragOut.OnDragged(pt.X, pt.Y, b.Size.W, b.Size.H, time.Now())
		nv.dragOutMu.Unlock()
		if wantProbe && nv.handlers.OnDragOutProbe != nil {
			go nv.handlers.OnDragOutProbe()
		}
		if trigger != nil && nv.beginLocalDragOut(self, ev, pt, trigger) {
			return
		}
	}
	if nv.handlers.OnMove == nil {
		return
	}
	nx, ny, _ := nv.eventNormPoint(ev)
	nv.handlers.OnMove(nx, ny)
}

func handleMouseBtn(self objc.ID, ev objc.ID, down bool, btn byte) {
	nv := lookupView(self)
	if nv == nil {
		return
	}
	if btn == desk.ButtonLeft {
		if down {
			loc := vAPI.locInWin(ev, objc.RegisterName("locationInWindow"))
			pt := vAPI.convertPt(nv.view, objc.RegisterName("convertPoint:fromView:"), loc, 0)
			nv.dragOutMu.Lock()
			nv.dragOut.OnLeftDown(pt.X, pt.Y)
			nv.dragOutMu.Unlock()
		} else {
			nv.dragOutMu.Lock()
			nv.dragOut.OnLeftUp()
			nv.dragOutMu.Unlock()
		}
	}
	if down {
		if win := vAPI.getPtr(self, objc.RegisterName("window")); win != 0 {
			vAPI.makeFirst(win, objc.RegisterName("makeFirstResponder:"), self)
			if vAPI.isKeyWin(win, objc.RegisterName("isKeyWindow")) {
				nv.windowKey.Store(true)
			}
		}
		if nv.handlers.OnPointerHit != nil {
			nv.handlers.OnPointerHit()
		}
	}
	nx, ny, _ := nv.eventNormPoint(ev)
	clicks := byte(max(1, min(3, vAPI.getInt(ev, objc.RegisterName("clickCount")))))
	nv.mu.Lock()
	if down {
		nv.heldButtons[btn] = true
	} else {
		delete(nv.heldButtons, btn)
	}
	nv.mu.Unlock()
	if nv.handlers.OnButton != nil {
		nv.handlers.OnButton(down, btn, clicks, nx, ny)
	}
}

func viewMouseDown(self objc.ID, _ objc.SEL, ev objc.ID) {
	handleMouseBtn(self, ev, true, desk.ButtonLeft)
}
func viewMouseUp(self objc.ID, _ objc.SEL, ev objc.ID) {
	handleMouseBtn(self, ev, false, desk.ButtonLeft)
}
func viewRightMouseDown(self objc.ID, _ objc.SEL, ev objc.ID) {
	handleMouseBtn(self, ev, true, desk.ButtonRight)
}
func viewRightMouseUp(self objc.ID, _ objc.SEL, ev objc.ID) {
	handleMouseBtn(self, ev, false, desk.ButtonRight)
}

func otherButtonCode(ev objc.ID) byte {
	switch vAPI.getInt(ev, objc.RegisterName("buttonNumber")) {
	case 2:
		return desk.ButtonMiddle
	case 3:
		return desk.ButtonBack
	case 4:
		return desk.ButtonForward
	default:
		return desk.ButtonMiddle
	}
}

func viewOtherMouseDown(self objc.ID, _ objc.SEL, ev objc.ID) {
	handleMouseBtn(self, ev, true, otherButtonCode(ev))
}
func viewOtherMouseUp(self objc.ID, _ objc.SEL, ev objc.ID) {
	handleMouseBtn(self, ev, false, otherButtonCode(ev))
}

func viewScrollWheel(self objc.ID, _ objc.SEL, ev objc.ID) {
	nv := lookupView(self)
	if nv == nil || nv.handlers.OnScroll == nil {
		return
	}
	dx := vAPI.getF64(ev, objc.RegisterName("scrollingDeltaX"))
	dy := vAPI.getF64(ev, objc.RegisterName("scrollingDeltaY"))
	if vAPI.getInt(ev, objc.RegisterName("hasPreciseScrollingDeltas")) == 0 {
		dx *= 10
		dy *= 10
	}
	b := nv.viewBounds()
	scale := float64(desk.ScrollPerScreen) / math.Max(b.Size.H, 600)
	sdx := int16(max(-32767, min(32767, int(math.Round(dx*scale)))))
	sdy := int16(max(-32767, min(32767, int(math.Round(dy*scale)))))
	if sdx != 0 || sdy != 0 {
		nv.handlers.OnScroll(sdx, sdy)
	}
}

func viewMagnify(self objc.ID, _ objc.SEL, ev objc.ID) {
	nv := lookupView(self)
	if nv == nil || nv.handlers.OnMagnify == nil {
		return
	}
	nx, ny, _ := nv.eventNormPoint(ev)
	phaseRaw := vAPI.getU64(ev, objc.RegisterName("phase"))
	var phase byte = desk.MagnifyPhaseChange
	switch {
	case phaseRaw&1 != 0:
		phase = desk.MagnifyPhaseBegin
	case phaseRaw&(8|16) != 0:
		phase = desk.MagnifyPhaseEnd
	}
	mag := vAPI.getF64(ev, objc.RegisterName("magnification"))
	delta := int16(max(-32767, min(32767, int(math.Round(mag*1000)))))
	nv.handlers.OnMagnify(phase, nx, ny, delta)
}

func viewKeyDown(self objc.ID, _ objc.SEL, ev objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.handleKeyEvent(ev, true)
	}
}

func viewKeyUp(self objc.ID, _ objc.SEL, ev objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.handleKeyEvent(ev, false)
	}
}

func viewFlagsChanged(self objc.ID, _ objc.SEL, ev objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.handleFlagsChanged(ev)
	}
}

// isEscapeCombo 判定逃生快捷键 ⌃⌥Esc（与 keymap.go 中的 deskReleaseKeys 一致，避免撞上 macOS ⌃⌥⌘Esc 强制退出）。
func isEscapeCombo(vk uint16, mods byte) bool {
	hasCtrl := mods&(desk.ModLCtrl|desk.ModRCtrl) != 0
	hasAlt := mods&(desk.ModLAlt|desk.ModRAlt) != 0
	hasCmd := mods&(desk.ModLGUI|desk.ModRGUI) != 0
	return vk == 0x35 && hasCtrl && hasAlt && !hasCmd
}

// viewPerformKeyEquivalent 在聚焦且窗口激活时拦截 ⌘W/⌘C/⌘V 等快捷键发往远端 Mac，
// 避免被本地 Posse 菜单栏抢走；逃生组合键 ⌃⌥Esc 退出快捷键直通模式。
func viewPerformKeyEquivalent(self objc.ID, _ objc.SEL, ev objc.ID) bool {
	nv := lookupView(self)
	if nv == nil || !nv.isActiveInputTarget() {
		return false
	}
	vk := vAPI.getU16(ev, objc.RegisterName("keyCode"))
	flags := vAPI.getU64(ev, objc.RegisterName("modifierFlags"))
	mods := NSEventFlagsToDeskMods(flags)
	if isEscapeCombo(vk, mods) {
		nv.SetPassthrough(false)
		nv.releaseAllHeld()
		if nv.handlers.OnEscapeTap != nil {
			nv.handlers.OnEscapeTap()
		}
		return true
	}
	nv.handleKeyEvent(ev, true)
	return true
}

func (a *viewRuntimeAPI) makeNSString(s string) objc.ID {
	b := append([]byte(s), 0)
	return a.nsStrUTF8(a.clsString, objc.RegisterName("stringWithUTF8String:"), unsafe.Pointer(&b[0]))
}

func (a *viewRuntimeAPI) goString(obj objc.ID) string {
	if obj == 0 || a.utf8Str == nil {
		return ""
	}
	p := a.utf8Str(obj, objc.RegisterName("UTF8String"))
	if p == nil {
		return ""
	}
	var n int
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

func (nv *NativeView) dragNormPoint(sender objc.ID) (uint16, uint16) {
	loc := vAPI.locInWin(sender, objc.RegisterName("draggingLocation"))
	pt := vAPI.convertPt(nv.view, objc.RegisterName("convertPoint:fromView:"), loc, 0)
	b := nv.viewBounds()
	yTop := b.Size.H - pt.Y
	nx, ny, _ := NormalizeVideoPoint(pt.X, yTop, b.Size.W, b.Size.H, float64(nv.videoW.Load()), float64(nv.videoH.Load()))
	return nx, ny
}

// extractDraggedFilePaths 从 NSDraggingInfo 的拖拽剪贴板解析本机文件绝对路径，
// 优先经 NSURL.filePathURL 解出 macOS Finder 的 file:///.file/id=... 引用路径。
func extractDraggedFilePaths(sender objc.ID) []string {
	if sender == 0 || vAPI.clsString == 0 {
		return nil
	}
	var out []string
	// NH-3-2：局部自动释放池即时回收大批量拖拽时产生的临时 NSString / NSURL。
	vAPI.withPool(func() {
		pb := vAPI.getPtr(sender, objc.RegisterName("draggingPasteboard"))
		if pb == 0 {
			return
		}
		seen := map[string]bool{}
		add := func(p string) {
			if p == "" || seen[p] {
				return
			}
			seen[p] = true
			out = append(out, p)
		}

		selStrForType := objc.RegisterName("stringForType:")
		selURLWithStr := objc.RegisterName("URLWithString:")
		selFilePathURL := objc.RegisterName("filePathURL")
		selPath := objc.RegisterName("path")
		selCount := objc.RegisterName("count")
		selObjAt := objc.RegisterName("objectAtIndex:")

		if items := vAPI.getPtr(pb, objc.RegisterName("pasteboardItems")); items != 0 {
			tFileURL := vAPI.makeNSString("public.file-url")
			n := vAPI.getInt(items, selCount)
			for i := range n {
				it := vAPI.objAt(items, selObjAt, i)
				if it == 0 {
					continue
				}
				rawURL := vAPI.initWithObj(it, selStrForType, tFileURL)
				if rawURL == 0 || vAPI.clsURL == 0 {
					continue
				}
				u := vAPI.initWithObj(vAPI.clsURL, selURLWithStr, rawURL)
				if u == 0 {
					continue
				}
				if resolved := vAPI.getPtr(u, selFilePathURL); resolved != 0 {
					u = resolved
				}
				add(vAPI.goString(vAPI.getPtr(u, selPath)))
			}
		}
		if len(out) == 0 {
			if arr := vAPI.initWithObj(pb, objc.RegisterName("propertyListForType:"), vAPI.makeNSString("NSFilenamesPboardType")); arr != 0 {
				n := vAPI.getInt(arr, selCount)
				for i := range n {
					add(vAPI.goString(vAPI.objAt(arr, selObjAt, i)))
				}
			}
		}
	})
	return out
}

func viewDraggingEntered(self objc.ID, _ objc.SEL, sender objc.ID) uint64 {
	nv := lookupView(self)
	if nv == nil || nv.handlers.OnFileDrop == nil || nv.dragOutActive.Load() {
		return 0
	}
	paths := extractDraggedFilePaths(sender)
	if len(paths) == 0 {
		nv.dragHoverCount.Store(0)
		return 0
	}
	nv.dragHoverCount.Store(int32(len(paths)))
	nx, ny := nv.dragNormPoint(sender)
	if nv.handlers.OnDragState != nil {
		nv.handlers.OnDragState(true, len(paths), nx, ny)
	}
	return 1 // NSDragOperationCopy
}

func viewDraggingUpdated(self objc.ID, _ objc.SEL, sender objc.ID) uint64 {
	nv := lookupView(self)
	if nv == nil || nv.handlers.OnFileDrop == nil || nv.dragOutActive.Load() {
		return 0
	}
	n := int(nv.dragHoverCount.Load())
	if n <= 0 {
		return 0
	}
	return 1
}

func viewDraggingExited(self objc.ID, _ objc.SEL, _ objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.dragHoverCount.Store(0)
		if nv.handlers.OnDragState != nil {
			nv.handlers.OnDragState(false, 0, 0, 0)
		}
	}
}

func viewPerformDragOperation(self objc.ID, _ objc.SEL, sender objc.ID) bool {
	nv := lookupView(self)
	if nv == nil || nv.handlers.OnFileDrop == nil || nv.dragOutActive.Load() {
		return false
	}
	nv.dragHoverCount.Store(0)
	paths := extractDraggedFilePaths(sender)
	nx, ny := nv.dragNormPoint(sender)
	if nv.handlers.OnDragState != nil {
		nv.handlers.OnDragState(false, 0, 0, 0)
	}
	if len(paths) == 0 {
		return false
	}
	nv.handlers.OnFileDrop(paths, nx, ny)
	return true
}

// --- 独立 OS 线程 CGEventTap：拦截 ⌘Tab / ⌘Space / ⌃←/→，绝不阻塞 UI 主线程 ---

func lookupTapView(id uintptr) *NativeView {
	tapMu.RLock()
	nv := tapByID[id]
	tapMu.RUnlock()
	return nv
}

func (nv *NativeView) startEventTap() {
	if vAPI.cgTapCreate == nil || vAPI.cfMachSource == nil || vAPI.cfRunLoopRunInMode == nil {
		return
	}
	nv.mu.Lock()
	if nv.tapCancel != nil {
		nv.mu.Unlock()
		return
	}
	nv.tapStop.Store(false)
	started := make(chan uintptr, 1)
	done := make(chan struct{})
	nv.tapDone = done
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)

		// kCGSessionEventTap=1, kCGHeadInsertEventTap=0, kCGEventTapOptionDefault=0
		// mask = KeyDown(1<<10) | KeyUp(1<<11) | FlagsChanged(1<<12)
		const mask = (1 << 10) | (1 << 11) | (1 << 12)
		port := vAPI.cgTapCreate(1, 0, 0, mask, vAPI.tapCallback, nv.id)
		if port == 0 {
			started <- 0
			return
		}
		nv.tapPort.Store(port)
		src := vAPI.cfMachSource(0, port, 0)
		rl := vAPI.cfRunLoopCur()
		vAPI.cfRunLoopAdd(rl, src, vAPI.cfCommonModes)
		vAPI.cgTapEnable(port, true)
		started <- rl
		// 使用带短超时的 CFRunLoopRunInMode 轮询 tapStop 标志，
		// 彻底消除 stopEventTap 在 RunLoop 进入前调用 CFRunLoopStop 被丢弃导致线程永久卡死的竞态。
		for !nv.tapStop.Load() {
			vAPI.cfRunLoopRunInMode(vAPI.cfDefaultMode, 0.2, false)
		}
		vAPI.cgTapEnable(port, false)
		nv.tapPort.Store(0)
		if src != 0 {
			vAPI.cfRelease(src)
		}
		vAPI.cfRelease(port)
	}()
	rl := <-started
	if rl != 0 {
		nv.tapCancel = func() {
			nv.tapStop.Store(true)
			if vAPI.cfRunLoopStop != nil {
				vAPI.cfRunLoopStop(rl)
			}
			if vAPI.cfRunLoopWakeUp != nil {
				vAPI.cfRunLoopWakeUp(rl)
			}
			<-done
		}
	} else {
		nv.tapDone = nil
	}
	nv.mu.Unlock()
}

func (nv *NativeView) stopEventTap() {
	nv.mu.Lock()
	cancel := nv.tapCancel
	nv.tapCancel = nil
	nv.tapDone = nil
	nv.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// cgEventTapProc 运行在专属 OS 线程的 CFRunLoop 中；非激活或未开直通时零锁直通返回原 event。
func cgEventTapProc(_ uintptr, typ uint32, event uintptr, userInfo uintptr) uintptr {
	nv := lookupTapView(userInfo)
	if nv == nil {
		return event
	}
	// kCGEventTapDisabledByTimeout = 0xFFFFFFFE
	if typ == 0xFFFFFFFE || typ == 0xFFFFFFFF {
		if p := nv.tapPort.Load(); p != 0 && vAPI.cgTapEnable != nil && !nv.tapStop.Load() {
			vAPI.cgTapEnable(p, true)
		}
		return event
	}
	if !nv.isActiveInputTarget() || !nv.passthrough.Load() {
		return event
	}
	// kCGKeyboardEventKeycode = 9
	vk := uint16(vAPI.cgGetInt(event, 9))
	flags := vAPI.cgGetFlags(event)
	mods := NSEventFlagsToDeskMods(flags)

	// 逃生组合键 ⌃⌥Esc：立即放行、释放按住的键并关闭快捷键直通
	if typ == 10 && isEscapeCombo(vk, mods) {
		nv.passthrough.Store(false)
		go func() {
			nv.releaseAllHeld()
			if nv.handlers.OnEscapeTap != nil {
				nv.handlers.OnEscapeTap()
			}
		}()
		return 0
	}

	// 只拦截系统级热键：⌘Tab / ⌘Space / ⌘` / ⌃← / ⌃→ / ⌃↑ / ⌃↓，普通键照常走 AppKit NSView 路径
	isSystemCombo := ((mods&(desk.ModLGUI|desk.ModRGUI)) != 0 && (vk == 0x30 || vk == 0x31 || vk == 0x32)) ||
		((mods&(desk.ModLCtrl|desk.ModRCtrl)) != 0 && (vk == 0x7B || vk == 0x7C || vk == 0x7D || vk == 0x7E))
	if !isSystemCombo {
		return event
	}
	hid, ok := MacKeyCodeToHID(vk)
	if !ok {
		return event
	}
	if typ == 10 || typ == 11 {
		down := typ == 10
		nv.mu.Lock()
		if down {
			nv.heldKeys[hid] = true
		} else {
			delete(nv.heldKeys, hid)
		}
		nv.mu.Unlock()
		if nv.handlers.OnKey != nil {
			nv.handlers.OnKey(down, hid, mods)
		}
		return 0
	}
	return event
}

func standardNSCursor(stdID byte) objc.ID {
	if vAPI.clsCursor == 0 {
		return 0
	}
	var selName string
	switch stdID {
	case desk.CursorStdIBeam:
		selName = "IBeamCursor"
	case desk.CursorStdPointingHand:
		selName = "pointingHandCursor"
	case desk.CursorStdOpenHand:
		selName = "openHandCursor"
	case desk.CursorStdClosedHand:
		selName = "closedHandCursor"
	case desk.CursorStdCrosshair:
		selName = "crosshairCursor"
	case desk.CursorStdResizeEW:
		selName = "resizeLeftRightCursor"
	case desk.CursorStdResizeNS:
		selName = "resizeUpDownCursor"
	case desk.CursorStdNotAllowed:
		selName = "operationNotAllowedCursor"
	case desk.CursorStdCopy:
		selName = "dragCopyCursor"
	case desk.CursorStdContextMenu:
		selName = "contextualMenuCursor"
	case desk.CursorStdIBeamVertical:
		selName = "IBeamCursorForVerticalLayout"
	default:
		selName = "arrowCursor"
	}
	return vAPI.getPtr(vAPI.clsCursor, objc.RegisterName(selName))
}

// transparent1x1PNG 是标准 1x1 全透明 RGBA PNG，用于 CursorKindHidden 仅在观看视图区内隐藏光标。
var transparent1x1PNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0b, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
	0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

func (nv *NativeView) hiddenNSCursorLocked() objc.ID {
	if nv.hiddenCursor != 0 {
		return nv.hiddenCursor
	}
	if vAPI.clsData == 0 || vAPI.clsImage == 0 || vAPI.clsCursor == 0 {
		return 0
	}
	data := vAPI.dataBytes(vAPI.clsData, objc.RegisterName("dataWithBytes:length:"), unsafe.Pointer(&transparent1x1PNG[0]), uintptr(len(transparent1x1PNG)))
	if data == 0 {
		return 0
	}
	img := vAPI.initWithObj(vAPI.alloc(vAPI.clsImage, objc.RegisterName("alloc")), objc.RegisterName("initWithData:"), data)
	if img == 0 {
		return 0
	}
	created := objc.Send[objc.ID](vAPI.alloc(vAPI.clsCursor, objc.RegisterName("alloc")), objc.RegisterName("initWithImage:hotSpot:"), img, nsPoint{})
	vAPI.release(img, objc.RegisterName("release"))
	if created != 0 {
		nv.hiddenCursor = created
	}
	return created
}

// SetRemoteCursor 更新本地 0 延迟渲染的远端系统光标形态（须在主线程调用）。
func (nv *NativeView) SetRemoteCursor(shape desk.CursorShape) {
	if nv == nil || vAPI.clsCursor == 0 {
		return
	}
	nv.mu.Lock()
	closed := nv.closed
	nv.mu.Unlock()
	if closed {
		return
	}
	vAPI.withPool(func() {
		var cur objc.ID
		switch shape.Kind {
		case desk.CursorKindHidden:
			nv.cursorMu.Lock()
			if nv.cursorCache != nil {
				cur = nv.hiddenNSCursorLocked()
			}
			nv.cursorMu.Unlock()
		case desk.CursorKindStandard:
			cur = standardNSCursor(shape.StdID)
		case desk.CursorKindCustomPNG:
			nv.cursorMu.Lock()
			if nv.cursorCache != nil {
				cur = nv.cursorCache[shape.Hash]
			}
			nv.cursorMu.Unlock()
			if cur == 0 && len(shape.PNG) > 0 && vAPI.clsData != 0 && vAPI.clsImage != 0 {
				data := vAPI.dataBytes(vAPI.clsData, objc.RegisterName("dataWithBytes:length:"), unsafe.Pointer(&shape.PNG[0]), uintptr(len(shape.PNG)))
				if data != 0 {
					img := vAPI.initWithObj(vAPI.alloc(vAPI.clsImage, objc.RegisterName("alloc")), objc.RegisterName("initWithData:"), data)
					if img != 0 {
						if shape.Width > 0 && shape.Height > 0 {
							objc.Send[uintptr](img, objc.RegisterName("setSize:"), nsSize{W: float64(shape.Width), H: float64(shape.Height)})
						}
						hot := nsPoint{X: float64(shape.HotX), Y: float64(shape.HotY)}
						created := objc.Send[objc.ID](vAPI.alloc(vAPI.clsCursor, objc.RegisterName("alloc")), objc.RegisterName("initWithImage:hotSpot:"), img, hot)
						vAPI.release(img, objc.RegisterName("release"))
						if created != 0 {
							nv.cursorMu.Lock()
							if nv.cursorCache != nil {
								if len(nv.cursorCache) >= 32 {
									for k, old := range nv.cursorCache {
										// MF-3：跳过当前正激活的光标时不从缓存移除，留待后续淘汰或 Close() 统一 release，避免 +1 泄漏。
										if old == nv.remoteCursor {
											continue
										}
										if old != 0 {
											vAPI.release(old, objc.RegisterName("release"))
										}
										delete(nv.cursorCache, k)
									}
								}
								nv.cursorCache[shape.Hash] = created
								cur = created
							} else {
								vAPI.release(created, objc.RegisterName("release"))
							}
							nv.cursorMu.Unlock()
						}
					}
				}
			}
			if cur == 0 {
				cur = standardNSCursor(desk.CursorStdArrow)
			}
		default:
			cur = standardNSCursor(desk.CursorStdArrow)
		}

		nv.cursorMu.Lock()
		nv.remoteCursor = cur
		nv.cursorMu.Unlock()
		if nv.pointerInside.Load() && cur != 0 {
			vAPI.voidCall(cur, objc.RegisterName("set"))
		}
	})
}

func (nv *NativeView) applyCurrentCursor() {
	nv.cursorMu.Lock()
	cur := nv.remoteCursor
	nv.cursorMu.Unlock()
	if cur == 0 {
		cur = standardNSCursor(desk.CursorStdArrow)
	}
	if cur != 0 {
		vAPI.voidCall(cur, objc.RegisterName("set"))
	}
}

func viewMouseEntered(self objc.ID, _ objc.SEL, _ objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.pointerInside.Store(true)
		nv.applyCurrentCursor()
	}
}

func viewMouseExited(self objc.ID, _ objc.SEL, _ objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.pointerInside.Store(false)
		if arrow := standardNSCursor(desk.CursorStdArrow); arrow != 0 {
			vAPI.voidCall(arrow, objc.RegisterName("set"))
		}
	}
}

func viewCursorUpdate(self objc.ID, _ objc.SEL, _ objc.ID) {
	if nv := lookupView(self); nv != nil {
		nv.pointerInside.Store(true)
		nv.applyCurrentCursor()
	}
}
