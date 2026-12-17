//go:build darwin

package desk

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

type dropNSPoint struct{ X, Y float64 }

type dropNSSize struct{ W, H float64 }

type dropNSRect struct {
	Origin dropNSPoint
	Size   dropNSSize
}

type dropMacAPI struct {
	once        sync.Once
	err         error
	appInitOnce sync.Once

	srcClass    objc.Class
	clsApp      objc.ID
	clsPanel    objc.ID
	clsURL      objc.ID
	clsDragItem objc.ID
	clsImage    objc.ID
	clsEvent    objc.ID
	clsColor    objc.ID
	clsProcInfo objc.ID
	clsArray    objc.ID

	sendPtr    func(objc.ID, objc.SEL, uintptr) objc.ID
	sendVoid   func(objc.ID, objc.SEL)
	sendBool   func(objc.ID, objc.SEL, bool)
	sendInt    func(objc.ID, objc.SEL, int64)
	sendU64    func(objc.ID, objc.SEL, uint64)
	sendF64    func(objc.ID, objc.SEL, float64)
	getInt     func(objc.ID, objc.SEL) int64
	getF64     func(objc.ID, objc.SEL) float64
	beginDrag  func(objc.ID, objc.SEL, objc.ID, objc.ID, objc.ID) objc.ID
	makeEvent  func(objc.ID, objc.SEL, uint64, dropNSPoint, uint64, float64, int64, objc.ID, int64, int64, float32) objc.ID
	initPanel  func(objc.ID, objc.SEL, dropNSRect, uint64, uint64, bool) objc.ID
	setDragFrm func(objc.ID, objc.SEL, dropNSRect, objc.ID)
	arrayCount func(objc.ID, objc.SEL, unsafe.Pointer, int) objc.ID
}

type activeDropSession struct {
	panel   objc.ID
	cleaned bool // 2.5s 超时清理已执行但 CoreDrag 尚未回调 endedAtPoint 时置 true，由 endedAtPoint 负责最终 release(source)
	done    chan uint64
	endOnce sync.Once
	mac     *macAPI
}

var (
	dropAPI       dropMacAPI
	dropSessionsM sync.Mutex
	dropSessions  = map[objc.ID]*activeDropSession{}
)

func (a *dropMacAPI) load(m *macAPI) error {
	a.once.Do(func() {
		_, _ = purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		sendAddr, err := purego.Dlsym(objcLib, "objc_msgSend")
		if err != nil {
			a.err = err
			return
		}
		purego.RegisterFunc(&a.sendPtr, sendAddr)
		purego.RegisterFunc(&a.sendVoid, sendAddr)
		purego.RegisterFunc(&a.sendBool, sendAddr)
		purego.RegisterFunc(&a.sendInt, sendAddr)
		purego.RegisterFunc(&a.sendU64, sendAddr)
		purego.RegisterFunc(&a.sendF64, sendAddr)
		purego.RegisterFunc(&a.getInt, sendAddr)
		purego.RegisterFunc(&a.getF64, sendAddr)
		purego.RegisterFunc(&a.beginDrag, sendAddr)
		purego.RegisterFunc(&a.makeEvent, sendAddr)
		purego.RegisterFunc(&a.initPanel, sendAddr)
		purego.RegisterFunc(&a.setDragFrm, sendAddr)
		purego.RegisterFunc(&a.arrayCount, sendAddr)

		a.clsApp = objc.ID(objc.GetClass("NSApplication"))
		a.clsPanel = objc.ID(objc.GetClass("NSPanel"))
		a.clsURL = objc.ID(objc.GetClass("NSURL"))
		a.clsDragItem = objc.ID(objc.GetClass("NSDraggingItem"))
		a.clsImage = objc.ID(objc.GetClass("NSImage"))
		a.clsEvent = objc.ID(objc.GetClass("NSEvent"))
		a.clsColor = objc.ID(objc.GetClass("NSColor"))
		a.clsProcInfo = objc.ID(objc.GetClass("NSProcessInfo"))
		a.clsArray = objc.ID(objc.GetClass("NSArray"))

		cls, err := objc.RegisterClass(
			"PosseDeskDropSource",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{
				{
					Cmd: objc.RegisterName("draggingSession:sourceOperationMaskForDraggingContext:"),
					Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ int64) uint64 {
						// Copy (1) | Generic (4)：优先让 Finder 与应用复制或直接接收，避免意外删除落盘副本。
						return 1 | 4
					},
				},
				{
					Cmd: objc.RegisterName("draggingSession:willBeginAtPoint:"),
					Fn: func(self objc.ID, _ objc.SEL, _ objc.ID, _ dropNSPoint) {
						dropSessionsM.Lock()
						st := dropSessions[self]
						var panel objc.ID
						if st != nil {
							panel = st.panel
						}
						dropSessionsM.Unlock()
						if panel != 0 {
							// 拖拽一启动立刻让透明无焦点面板忽略鼠标并退场，确保后续落点直达下方真实目标窗口。
							a.sendBool(panel, objc.RegisterName("setIgnoresMouseEvents:"), true)
							a.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
						}
					},
				},
				{
					Cmd: objc.RegisterName("draggingSession:endedAtPoint:operation:"),
					Fn: func(self objc.ID, _ objc.SEL, _ objc.ID, _ dropNSPoint, op uint64) {
						dropSessionsM.Lock()
						st := dropSessions[self]
						delete(dropSessions, self)
						var (
							panel          objc.ID
							alreadyCleaned bool
							macRef         *macAPI
						)
						if st != nil {
							panel = st.panel
							st.panel = 0
							alreadyCleaned = st.cleaned
							macRef = st.mac
						}
						dropSessionsM.Unlock()
						if panel != 0 {
							a.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
						}
						if st != nil {
							st.endOnce.Do(func() {
								st.done <- op
							})
						}
						// MF-3-2：若 2.5s 超时先触发 cleanBlk，source 的 release 被延后到此回调执行，杜绝 CoreDrag 悬垂指针 UAF。
						if alreadyCleaned && macRef != nil {
							macRef.release(self, macRef.sel("release"))
						}
					},
				},
			},
		)
		if err != nil {
			a.err = err
			return
		}
		a.srcClass = cls
	})
	return a.err
}

// ensureDropAppReady 在首次投递拖拽时把 helper 切至 Accessory（仍不进 Dock 与 Cmd+Tab）并完成 AppKit 启动，
// 以便 NSPanel 与 NSDraggingSession 能正常派发系统级拖放会话。
func (a *dropMacAPI) ensureDropAppReady(m *macAPI) {
	a.appInitOnce.Do(func() {
		if a.clsApp == 0 {
			return
		}
		app := m.init(a.clsApp, m.sel("sharedApplication"))
		if app == 0 {
			return
		}
		const activationPolicyAccessory = 1
		a.sendInt(app, objc.RegisterName("setActivationPolicy:"), activationPolicyAccessory)
		a.sendVoid(app, objc.RegisterName("finishLaunching"))
	})
}

// performFileDrop 在远端目标屏幕落点发起透明无焦点 NSPanel + NSDraggingSession 原生文件投递，
// 无论是否被目标窗口接收都会通过 KindDropResult 回传结果，文件始终保留在安全落盘目录中兜底。
func (e *engine) performFileDrop(req DropRequest) {
	res := e.runFileDrop(req)
	payload, err := json.Marshal(res)
	if err != nil {
		return
	}
	e.write(Frame{
		Kind:            KindDropResult,
		CaptureUnixNano: time.Now().UnixNano(),
		Payload:         payload,
	})
}

func (e *engine) runFileDrop(req DropRequest) DropResult {
	res := DropResult{DropID: req.DropID}
	if e.locked.Load() {
		res.Reason = "locked"
		return res
	}
	if !e.accessibilityTrusted() {
		res.Reason = "no_accessibility"
		return res
	}
	if len(req.Paths) == 0 {
		res.Reason = "empty"
		return res
	}
	validPaths := make([]string, 0, len(req.Paths))
	for _, p := range req.Paths {
		clean := filepath.Clean(p)
		if !filepath.IsAbs(clean) {
			continue
		}
		if _, err := os.Lstat(clean); err == nil {
			validPaths = append(validPaths, clean)
		}
	}
	if len(validPaths) == 0 {
		res.Reason = "missing_files"
		return res
	}
	if err := dropAPI.load(e.mac); err != nil {
		res.Reason = "unavailable"
		return res
	}

	in := e.injector()
	if in.missing {
		res.Reason = "input_unavailable"
		return res
	}
	in.mu.Lock()
	in.refreshBounds()
	cgPt := in.point(req.X, req.Y)
	in.mu.Unlock()

	mainBounds := e.mac.displayBounds(e.mac.mainDisplay())
	if mainBounds.H < 1 {
		res.Reason = "display_unavailable"
		return res
	}
	// CG 坐标左上角原点 → AppKit 坐标主屏左下角原点
	appKitY := mainBounds.H - cgPt.Y

	e.dropMu.Lock()
	defer e.dropMu.Unlock()

	done := make(chan uint64, 1)
	started := make(chan bool, 1)
	blkDone := make(chan struct{})
	var (
		startMu  sync.Mutex
		aborted  bool
		didStart bool
		srcObj   objc.ID
		panelObj objc.ID
	)

	// 必须在主线程创建 NSPanel 并调用 beginDraggingSessionWithItems:event:source:。
	// MF-3-2：通过 startMu 严密序列化超时取消与 beginDraggingSession 启动边界：
	// - 若调用方先超时置 aborted=true，晚到的 Block 直接放弃启动并释放局部对象，绝不留孤儿面板/拖放会话；
	// - 若 Block 先置 didStart=true 并启动拖放，超时分支会同步等 started 并完整走 cleanBlk 清理；
	// - blkDone 在 Block 完全返回 ObjC 后再由后台协程调用 blk.Release()，零泄漏且零自释放重入。
	var blk objc.Block
	blk = objc.NewBlock(func(objc.Block) {
		defer close(blkDone)
		startMu.Lock()
		if aborted {
			startMu.Unlock()
			return
		}
		startMu.Unlock()
		e.mac.withPool(func() {
			dropAPI.ensureDropAppReady(e.mac)
			if dropAPI.clsPanel == 0 || dropAPI.clsURL == 0 || dropAPI.clsDragItem == 0 || dropAPI.clsEvent == 0 {
				started <- false
				return
			}
			// 1. 构造 4x4 透明无焦点 NSPanel，不抢占前台焦点、不进任务切换
			const (
				styleNonActivatingPanel = uint64(1 << 7)
				backingBuffered         = uint64(2)
				levelFloatingOverlay    = int64(1000)
				behaviorAllSpacesAux    = uint64((1 << 0) | (1 << 8))
			)
			rect := dropNSRect{
				Origin: dropNSPoint{X: cgPt.X - 2, Y: appKitY - 2},
				Size:   dropNSSize{W: 4, H: 4},
			}
			panel := dropAPI.initPanel(
				e.mac.alloc(dropAPI.clsPanel, e.mac.sel("alloc")),
				objc.RegisterName("initWithContentRect:styleMask:backing:defer:"),
				rect, styleNonActivatingPanel, backingBuffered, false,
			)
			if panel == 0 {
				started <- false
				return
			}
			dropAPI.sendBool(panel, objc.RegisterName("setReleasedWhenClosed:"), false)
			dropAPI.sendBool(panel, objc.RegisterName("setOpaque:"), false)
			dropAPI.sendF64(panel, objc.RegisterName("setAlphaValue:"), 0.0)
			if dropAPI.clsColor != 0 {
				clearColor := e.mac.init(dropAPI.clsColor, e.mac.sel("clearColor"))
				dropAPI.sendPtr(panel, objc.RegisterName("setBackgroundColor:"), uintptr(clearColor))
			}
			dropAPI.sendInt(panel, objc.RegisterName("setLevel:"), levelFloatingOverlay)
			dropAPI.sendU64(panel, objc.RegisterName("setCollectionBehavior:"), behaviorAllSpacesAux)
			dropAPI.sendVoid(panel, objc.RegisterName("orderFrontRegardless"))

			contentView := e.mac.init(panel, e.mac.sel("contentView"))
			if contentView == 0 {
				dropAPI.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
				e.mac.release(panel, e.mac.sel("release"))
				started <- false
				return
			}

			// 2. 为每个落盘文件构造 NSDraggingItem（NSURL 原生实现 NSPasteboardWriting）
			icon := objc.ID(0)
			if dropAPI.clsImage != 0 {
				icon = dropAPI.sendPtr(dropAPI.clsImage, objc.RegisterName("imageNamed:"), uintptr(e.mac.string("NSMultipleDocuments")))
			}
			dragItems := make([]uintptr, 0, len(validPaths))
			for idx, p := range validPaths {
				url := dropAPI.sendPtr(dropAPI.clsURL, objc.RegisterName("fileURLWithPath:"), uintptr(e.mac.string(p)))
				if url == 0 {
					continue
				}
				di := dropAPI.sendPtr(
					e.mac.alloc(dropAPI.clsDragItem, e.mac.sel("alloc")),
					objc.RegisterName("initWithPasteboardWriter:"),
					uintptr(url),
				)
				if di == 0 {
					continue
				}
				itemFrame := dropNSRect{
					Origin: dropNSPoint{X: float64(idx * 2), Y: float64(idx * 2)},
					Size:   dropNSSize{W: 32, H: 32},
				}
				dropAPI.setDragFrm(di, objc.RegisterName("setDraggingFrame:contents:"), itemFrame, icon)
				dragItems = append(dragItems, uintptr(di))
			}
			if len(dragItems) == 0 {
				dropAPI.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
				e.mac.release(panel, e.mac.sel("release"))
				started <- false
				return
			}
			itemsArr := dropAPI.arrayCount(
				dropAPI.clsArray,
				objc.RegisterName("arrayWithObjects:count:"),
				unsafe.Pointer(&dragItems[0]),
				len(dragItems),
			)
			for _, raw := range dragItems {
				e.mac.release(objc.ID(raw), e.mac.sel("release"))
			}

			// 3. 构造合成 LeftMouseDown NSEvent 并启动 NSDraggingSession
			var uptime float64
			if dropAPI.clsProcInfo != 0 {
				pi := e.mac.init(dropAPI.clsProcInfo, e.mac.sel("processInfo"))
				uptime = dropAPI.getF64(pi, objc.RegisterName("systemUptime"))
			}
			winNum := dropAPI.getInt(panel, objc.RegisterName("windowNumber"))
			mouseDown := dropAPI.makeEvent(
				dropAPI.clsEvent,
				objc.RegisterName("mouseEventWithType:location:modifierFlags:timestamp:windowNumber:context:eventNumber:clickCount:pressure:"),
				1, // NSEventTypeLeftMouseDown
				dropNSPoint{X: 2, Y: 2},
				0,
				uptime,
				winNum,
				0,
				1,
				1,
				1.0,
			)
			if mouseDown == 0 {
				dropAPI.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
				e.mac.release(panel, e.mac.sel("release"))
				started <- false
				return
			}

			src := e.mac.init(e.mac.alloc(objc.ID(dropAPI.srcClass), e.mac.sel("alloc")), e.mac.sel("init"))
			startMu.Lock()
			if aborted {
				startMu.Unlock()
				dropAPI.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
				dropAPI.sendVoid(panel, objc.RegisterName("close"))
				e.mac.release(panel, e.mac.sel("release"))
				e.mac.release(src, e.mac.sel("release"))
				started <- false
				return
			}
			didStart = true
			startMu.Unlock()

			st := &activeDropSession{panel: panel, done: done, mac: e.mac}
			dropSessionsM.Lock()
			dropSessions[src] = st
			dropSessionsM.Unlock()

			// 先把系统光标移至落点，再启动拖放会话并立即撤出透明面板
			in.mu.Lock()
			in.postMouse(cgMouseMoved, cgPt, cgButtonLeft, 0)
			in.mu.Unlock()

			sess := dropAPI.beginDrag(
				contentView,
				objc.RegisterName("beginDraggingSessionWithItems:event:source:"),
				itemsArr,
				mouseDown,
				src,
			)
			if sess == 0 {
				dropSessionsM.Lock()
				delete(dropSessions, src)
				dropSessionsM.Unlock()
				dropAPI.sendPtr(panel, objc.RegisterName("orderOut:"), 0)
				dropAPI.sendVoid(panel, objc.RegisterName("close"))
				e.mac.release(panel, e.mac.sel("release"))
				e.mac.release(src, e.mac.sel("release"))
				started <- false
				return
			}
			dropAPI.sendBool(sess, objc.RegisterName("setAnimatesToStartingPositionsOnCancelOrFail:"), false)
			srcObj = src
			panelObj = panel
			started <- true
		})
	})
	e.mac.perform(e.mac.mainLoop(), e.mac.commonModes, uintptr(blk))
	e.mac.wake(e.mac.mainLoop())
	go func() {
		<-blkDone
		blk.Release()
	}()

	okStart := false
	select {
	case okStart = <-started:
	case <-time.After(1500 * time.Millisecond):
		startMu.Lock()
		aborted = true
		alreadyStarted := didStart
		startMu.Unlock()
		if !alreadyStarted {
			res.Reason = "main_loop_timeout"
			return res
		}
		okStart = <-started
	}
	if !okStart {
		res.Reason = "drag_session_unavailable"
		return res
	}

	// SF-3-1：合成鼠标拖动/松手协程监听 stopSynth 并在 runFileDrop 返回前汇合退出，避免提前结束时向实时会话注入迟到事件。
	stopSynth := make(chan struct{})
	synthDone := make(chan struct{})
	go func() {
		defer close(synthDone)
		waitStep := func(d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-stopSynth:
				return false
			case <-t.C:
				return true
			}
		}
		nudge := cgPoint{X: cgPt.X + 4, Y: cgPt.Y + 4}
		if !waitStep(35 * time.Millisecond) {
			return
		}
		in.mu.Lock()
		in.postMouse(cgMouseLeftDragged, nudge, cgButtonLeft, 1)
		in.mu.Unlock()
		if !waitStep(45 * time.Millisecond) {
			return
		}
		in.mu.Lock()
		in.postMouse(cgMouseLeftDragged, cgPt, cgButtonLeft, 1)
		in.mu.Unlock()
		if !waitStep(45 * time.Millisecond) {
			return
		}
		in.mu.Lock()
		in.postMouse(cgMouseLeftUp, cgPt, cgButtonLeft, 1)
		in.mu.Unlock()
	}()

	var op uint64
	timedOut := false
	select {
	case op = <-done:
	case <-time.After(2500 * time.Millisecond):
		timedOut = true
	}
	close(stopSynth)
	<-synthDone

	// MF-3-2：统一在主线程清理 panel 与 source 引用；
	// 若 2.5s 超时时 CoreDrag 尚未回调 endedAtPoint（dropSessions[srcObj] 仍在表中），仅置 st.cleaned=true
	// 把最终 release(srcObj) 交由 endedAtPoint 回调执行，防止释放 CoreDrag 弱持有的 source 引发 UAF。
	cleanupDone := make(chan struct{})
	var cleanBlk objc.Block
	cleanBlk = objc.NewBlock(func(objc.Block) {
		defer close(cleanupDone)
		e.mac.withPool(func() {
			var releaseSrc bool
			if srcObj != 0 {
				dropSessionsM.Lock()
				if st, stillActive := dropSessions[srcObj]; stillActive && st != nil {
					st.panel = 0
					st.cleaned = true
				} else {
					releaseSrc = true
				}
				dropSessionsM.Unlock()
			}
			if panelObj != 0 {
				dropAPI.sendPtr(panelObj, objc.RegisterName("orderOut:"), 0)
				dropAPI.sendVoid(panelObj, objc.RegisterName("close"))
				e.mac.release(panelObj, e.mac.sel("release"))
			}
			if releaseSrc {
				e.mac.release(srcObj, e.mac.sel("release"))
			}
		})
	})
	e.mac.perform(e.mac.mainLoop(), e.mac.commonModes, uintptr(cleanBlk))
	e.mac.wake(e.mac.mainLoop())
	go func() {
		<-cleanupDone
		cleanBlk.Release()
	}()
	select {
	case <-cleanupDone:
	case <-time.After(time.Second):
	}

	if timedOut {
		res.Reason = "timeout"
		return res
	}
	res.Operation = op
	if op != 0 {
		res.Delivered = true
		return res
	}
	res.Reason = "rejected"
	return res
}
