//go:build darwin

package desk

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// vdisplayAPI 软绑定 macOS 私有 CGVirtualDisplay 与 CoreGraphics 显示模式配置符号。
// 符号缺失时全部安全降级报错，不影响正常物理屏采集。
type vdisplayAPI struct {
	once sync.Once

	clsDesc     objc.ID
	clsMode     objc.ID
	clsSettings objc.ID
	clsDisplay  objc.ID

	// CoreGraphics 模式枚举与切换
	copyAllModes func(uint32, uintptr) uintptr
	copyMode     func(uint32) uintptr
	modeWidth    func(uintptr) uintptr
	modeHeight   func(uintptr) uintptr
	modePixW     func(uintptr) uintptr
	modePixH     func(uintptr) uintptr
	modeRate     func(uintptr) float64
	modeID       func(uintptr) int32
	modeUsable   func(uintptr) bool
	beginConfig  func(*uintptr) int32
	configMode   func(uintptr, uint32, uintptr, uintptr) int32
	configOrigin func(uintptr, uint32, int32, int32) int32
	completeCfg  func(uintptr, uint32) int32
	cancelCfg    func(uintptr) int32
	setMode      func(uint32, uintptr, uintptr) int32
	uuidForDisp  func(uint32) uintptr
	cfUUIDString func(uintptr, uintptr) uintptr
	cfStringLen  func(uintptr) int
	cfStringUTF8 func(uintptr, *byte, int, uint32) bool
	keyDupLowRes uintptr

	// Accessibility 坐标/尺寸值构造与读取（将活跃或指定窗口移入虚拟屏）
	axValueCreate func(int32, unsafe.Pointer) uintptr
	axValueGet    func(uintptr, int32, unsafe.Pointer) bool
	axGetWindow   func(uintptr, *uint32) int32

	// ObjC 消息调用器（避免 amd64 大结构返回问题，虚拟屏均仅传标量/cgSize）
	setU32       func(objc.ID, objc.SEL, uint32)
	setSize      func(objc.ID, objc.SEL, cgPoint)
	initMode     func(objc.ID, objc.SEL, uintptr, uintptr, float64) objc.ID
	initWithDesc func(objc.ID, objc.SEL, objc.ID) objc.ID
	applySett    func(objc.ID, objc.SEL, objc.ID) bool
	getU32       func(objc.ID, objc.SEL) uint32
}

var vdisp vdisplayAPI

func (v *vdisplayAPI) load() {
	v.once.Do(func() {
		v.clsDesc = objc.ID(objc.GetClass("CGVirtualDisplayDescriptor"))
		v.clsMode = objc.ID(objc.GetClass("CGVirtualDisplayMode"))
		v.clsSettings = objc.ID(objc.GetClass("CGVirtualDisplaySettings"))
		v.clsDisplay = objc.ID(objc.GetClass("CGVirtualDisplay"))

		cg := softDl("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics")
		cf := softDl("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation")
		hi := softDl("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices")
		objcLib := softDl("/usr/lib/libobjc.A.dylib")
		sendAddr := softSym(objcLib, "objc_msgSend")

		v.copyAllModes = softFn[func(uint32, uintptr) uintptr](cg, "CGDisplayCopyAllDisplayModes")
		v.copyMode = softFn[func(uint32) uintptr](cg, "CGDisplayCopyDisplayMode")
		v.modeWidth = softFn[func(uintptr) uintptr](cg, "CGDisplayModeGetWidth")
		v.modeHeight = softFn[func(uintptr) uintptr](cg, "CGDisplayModeGetHeight")
		v.modePixW = softFn[func(uintptr) uintptr](cg, "CGDisplayModeGetPixelWidth")
		v.modePixH = softFn[func(uintptr) uintptr](cg, "CGDisplayModeGetPixelHeight")
		v.modeRate = softFn[func(uintptr) float64](cg, "CGDisplayModeGetRefreshRate")
		v.modeID = softFn[func(uintptr) int32](cg, "CGDisplayModeGetIODisplayModeID")
		v.modeUsable = softFn[func(uintptr) bool](cg, "CGDisplayModeIsUsableForDesktopGUI")
		v.beginConfig = softFn[func(*uintptr) int32](cg, "CGBeginDisplayConfiguration")
		v.configMode = softFn[func(uintptr, uint32, uintptr, uintptr) int32](cg, "CGConfigureDisplayWithDisplayMode")
		v.configOrigin = softFn[func(uintptr, uint32, int32, int32) int32](cg, "CGConfigureDisplayOrigin")
		v.completeCfg = softFn[func(uintptr, uint32) int32](cg, "CGCompleteDisplayConfiguration")
		v.cancelCfg = softFn[func(uintptr) int32](cg, "CGCancelDisplayConfiguration")
		v.setMode = softFn[func(uint32, uintptr, uintptr) int32](cg, "CGDisplaySetDisplayMode")
		v.uuidForDisp = softFn[func(uint32) uintptr](cg, "CGDisplayCreateUUIDFromDisplayID")
		v.cfUUIDString = softFn[func(uintptr, uintptr) uintptr](cf, "CFUUIDCreateString")
		v.cfStringLen = softFn[func(uintptr) int](cf, "CFStringGetLength")
		v.cfStringUTF8 = softFn[func(uintptr, *byte, int, uint32) bool](cf, "CFStringGetCString")
		v.keyDupLowRes = softCF(cg, "kCGDisplayShowDuplicateLowResolutionModes")
		v.axValueCreate = softFn[func(int32, unsafe.Pointer) uintptr](hi, "AXValueCreate")
		v.axValueGet = softFn[func(uintptr, int32, unsafe.Pointer) bool](hi, "AXValueGetValue")
		v.axGetWindow = softFn[func(uintptr, *uint32) int32](hi, "_AXUIElementGetWindow")

		if sendAddr != 0 {
			purego.RegisterFunc(&v.setU32, sendAddr)
			purego.RegisterFunc(&v.setSize, sendAddr)
			purego.RegisterFunc(&v.initMode, sendAddr)
			purego.RegisterFunc(&v.initWithDesc, sendAddr)
			purego.RegisterFunc(&v.applySett, sendAddr)
			purego.RegisterFunc(&v.getU32, sendAddr)
		}
	})
}

func (v *vdisplayAPI) readModeSpec(mode uintptr) DisplayModeSpec {
	if mode == 0 {
		return DisplayModeSpec{}
	}
	spec := DisplayModeSpec{
		Width:       int(v.modeWidth(mode)),
		Height:      int(v.modeHeight(mode)),
		PixelWidth:  int(v.modePixW(mode)),
		PixelHeight: int(v.modePixH(mode)),
		RefreshRate: v.modeRate(mode),
		Usable:      true,
	}
	if v.modeID != nil {
		spec.ID = v.modeID(mode)
	}
	if v.modeUsable != nil {
		spec.Usable = v.modeUsable(mode)
	}
	return spec
}

// stableDisplayKey 返回显示器的稳定 UUID 标识（虚拟屏返回 "virtual"），供持久化还原配置使用。
func (m *macAPI) stableDisplayKey(id, virtualID uint32) string {
	if id == 0 {
		return ""
	}
	if virtualID != 0 && id == virtualID {
		return "virtual"
	}
	vdisp.load()
	if vdisp.uuidForDisp == nil || vdisp.cfUUIDString == nil || vdisp.cfStringUTF8 == nil {
		return fmt.Sprintf("display-%d", id)
	}
	uuid := vdisp.uuidForDisp(id)
	if uuid == 0 {
		return fmt.Sprintf("display-%d", id)
	}
	defer m.cfRelease(uuid)
	cfStr := vdisp.cfUUIDString(0, uuid)
	if cfStr == 0 {
		return fmt.Sprintf("display-%d", id)
	}
	defer m.cfRelease(cfStr)
	var buf [128]byte
	// kCFStringEncodingUTF8 = 0x08000100
	if !vdisp.cfStringUTF8(cfStr, &buf[0], len(buf), 0x08000100) {
		return fmt.Sprintf("display-%d", id)
	}
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return strings.ToLower(string(buf[:n]))
}

// listModes 枚举指定显示器的全部模式，强制开启 kCGDisplayShowDuplicateLowResolutionModes 以暴露 2x HiDPI 档位。
func (m *macAPI) listModes(display uint32) ([]DisplayModeSpec, []uintptr, func()) {
	vdisp.load()
	if vdisp.copyAllModes == nil || vdisp.modeWidth == nil || vdisp.modePixW == nil || vdisp.modeRate == nil {
		return nil, nil, func() {}
	}
	var opts uintptr
	if vdisp.keyDupLowRes != 0 && m.clsDict != 0 && m.cfTrue != 0 {
		dict := m.dictOne(m.clsDict, m.sel("dictionaryWithObject:forKey:"), m.cfTrue, vdisp.keyDupLowRes)
		opts = uintptr(dict)
	}
	arr := vdisp.copyAllModes(display, opts)
	if arr == 0 {
		return nil, nil, func() {}
	}
	n := int(m.arrayCountCF(arr))
	specs := make([]DisplayModeSpec, 0, n)
	refs := make([]uintptr, 0, n)
	for i := range n {
		ref := m.arrayGet(arr, uintptr(i))
		if ref == 0 {
			continue
		}
		specs = append(specs, vdisp.readModeSpec(ref))
		refs = append(refs, ref)
	}
	return specs, refs, func() { m.cfRelease(arr) }
}

func (m *macAPI) currentModeSpec(display uint32) (DisplayModeSpec, bool) {
	vdisp.load()
	if vdisp.copyMode == nil || vdisp.modeWidth == nil {
		return DisplayModeSpec{}, false
	}
	ref := vdisp.copyMode(display)
	if ref == 0 {
		return DisplayModeSpec{}, false
	}
	defer m.cfRelease(ref)
	return vdisp.readModeSpec(ref), true
}

func (m *macAPI) applyCGDisplayMode(display uint32, modeRef uintptr) error {
	vdisp.load()
	if modeRef == 0 {
		return errors.New("desk: display mode not found")
	}
	if vdisp.beginConfig != nil && vdisp.configMode != nil && vdisp.completeCfg != nil {
		var cfg uintptr
		if rc := vdisp.beginConfig(&cfg); rc != 0 {
			return fmt.Errorf("desk: CGBeginDisplayConfiguration failed (%d)", rc)
		}
		if rc := vdisp.configMode(cfg, display, modeRef, 0); rc != 0 {
			if vdisp.cancelCfg != nil {
				vdisp.cancelCfg(cfg)
			}
			return fmt.Errorf("desk: CGConfigureDisplayWithDisplayMode failed (%d)", rc)
		}
		// kCGConfigureForSession = 1
		if rc := vdisp.completeCfg(cfg, 1); rc != 0 {
			return fmt.Errorf("desk: CGCompleteDisplayConfiguration failed (%d)", rc)
		}
		return nil
	}
	if vdisp.setMode != nil {
		if rc := vdisp.setMode(display, modeRef, 0); rc != 0 {
			return fmt.Errorf("desk: CGDisplaySetDisplayMode failed (%d)", rc)
		}
		return nil
	}
	return errors.New("desk: display mode switching API unavailable")
}

// virtualMonitor 持有单个原生 CGVirtualDisplay 对象及其 DisplayID。
type virtualMonitor struct {
	obj objc.ID
	id  uint32
}

func (m *macAPI) createOrResizeVirtual(prev *virtualMonitor, spec VirtualDisplaySpec) (*virtualMonitor, bool, error) {
	if err := spec.Validate(); err != nil {
		return prev, false, err
	}
	vdisp.load()
	if vdisp.clsDesc == 0 || vdisp.clsMode == 0 || vdisp.clsSettings == 0 || vdisp.clsDisplay == 0 || vdisp.initWithDesc == nil || vdisp.applySett == nil {
		return prev, false, errors.New("desk: CGVirtualDisplay is unavailable on this macOS version")
	}
	created := prev == nil || prev.obj == 0
	mon := prev
	if created {
		desc := m.init(m.alloc(vdisp.clsDesc, m.sel("alloc")), m.sel("init"))
		if desc == 0 {
			return nil, false, errors.New("desk: failed to allocate CGVirtualDisplayDescriptor")
		}
		defer m.release(desc, m.sel("release"))
		m.setPtr(desc, m.sel("setName:"), uintptr(m.string("Posse Virtual Display")))
		vdisp.setU32(desc, m.sel("setVendorID:"), 0x5053) // "PS"
		vdisp.setU32(desc, m.sel("setProductID:"), 1)
		vdisp.setU32(desc, m.sel("setSerialNum:"), 1)
		vdisp.setU32(desc, m.sel("setMaxPixelsWide:"), 8192)
		vdisp.setU32(desc, m.sel("setMaxPixelsHigh:"), 8192)
		vdisp.setSize(desc, m.sel("setSizeInMillimeters:"), cgPoint{X: 520, Y: 325})
		obj := vdisp.initWithDesc(m.alloc(vdisp.clsDisplay, m.sel("alloc")), m.sel("initWithDescriptor:"), desc)
		if obj == 0 {
			return nil, false, errors.New("desk: macOS declined to create CGVirtualDisplay")
		}
		mon = &virtualMonitor{obj: obj, id: vdisp.getU32(obj, m.sel("displayID"))}
	}
	applyVirtualMode := func(hiDPI bool, rate float64) bool {
		settings := m.init(m.alloc(vdisp.clsSettings, m.sel("alloc")), m.sel("init"))
		if settings == 0 {
			return false
		}
		defer m.release(settings, m.sel("release"))
		hi := uint32(0)
		if hiDPI {
			hi = 1
		}
		vdisp.setU32(settings, m.sel("setHiDPI:"), hi)
		mode := vdisp.initMode(m.alloc(vdisp.clsMode, m.sel("alloc")), m.sel("initWithWidth:height:refreshRate:"), uintptr(spec.Width), uintptr(spec.Height), rate)
		if mode == 0 {
			return false
		}
		defer m.release(mode, m.sel("release"))
		modeID := uintptr(mode)
		modesArr := m.arrayCount(m.clsArray, m.sel("arrayWithObjects:count:"), unsafe.Pointer(&modeID), 1)
		m.setPtr(settings, m.sel("setModes:"), uintptr(modesArr))
		return vdisp.applySett(mon.obj, m.sel("applySettings:"), settings)
	}
	rate := spec.NormalizedRefreshRate()
	appliedHiDPI := spec.HiDPI
	applied := applyVirtualMode(spec.HiDPI, rate)
	if !applied && rate > 60.0 {
		applied = applyVirtualMode(spec.HiDPI, 60.0)
	}
	if !applied && spec.HiDPI {
		appliedHiDPI = false
		applied = applyVirtualMode(false, 60.0)
	}
	if !applied {
		// 首次新建但模式应用失败时必须立即销毁对象，避免系统残留幽灵虚拟显示器。
		if created {
			m.destroyVirtual(mon)
			return nil, false, errors.New("desk: macOS could not apply virtual display settings")
		}
		return mon, false, errors.New("desk: macOS could not apply virtual display settings")
	}
	mon.id = vdisp.getU32(mon.obj, m.sel("displayID"))
	return mon, appliedHiDPI, nil
}

// snapshotPhysicalOrigins 记录当前所有在线物理显示器的原始全局坐标与逻辑宽度。
func (m *macAPI) snapshotPhysicalOrigins(excludeID uint32) []DisplayOrigin {
	if m.displayBounds == nil {
		return nil
	}
	ids := m.displayIDs()
	out := make([]DisplayOrigin, 0, len(ids))
	for _, id := range ids {
		if id == 0 || id == excludeID {
			continue
		}
		b := m.displayBounds(id)
		out = append(out, DisplayOrigin{
			ID:    id,
			X:     int32(math.Round(b.X)),
			Y:     int32(math.Round(b.Y)),
			Width: int32(math.Round(b.W)),
		})
	}
	return out
}

// applyDisplayOrigins 一次性原子提交一组显示器的全局原点排布，避免多屏与虚拟屏重叠。
func (m *macAPI) applyDisplayOrigins(origins []DisplayOrigin) error {
	if len(origins) == 0 {
		return nil
	}
	vdisp.load()
	if vdisp.beginConfig == nil || vdisp.configOrigin == nil || vdisp.completeCfg == nil {
		return errors.New("desk: CGConfigureDisplayOrigin unavailable")
	}
	var cfg uintptr
	if rc := vdisp.beginConfig(&cfg); rc != 0 {
		return fmt.Errorf("desk: CGBeginDisplayConfiguration failed (%d)", rc)
	}
	for _, o := range origins {
		if o.ID == 0 {
			continue
		}
		if rc := vdisp.configOrigin(cfg, o.ID, o.X, o.Y); rc != 0 {
			if vdisp.cancelCfg != nil {
				vdisp.cancelCfg(cfg)
			}
			return fmt.Errorf("desk: CGConfigureDisplayOrigin(%d) failed (%d)", o.ID, rc)
		}
	}
	// kCGConfigureForSession = 1；CGCompleteDisplayConfiguration 无论成败均会消费 cfg，无需再调 cancelCfg。
	if rc := vdisp.completeCfg(cfg, 1); rc != 0 {
		return fmt.Errorf("desk: CGCompleteDisplayConfiguration failed (%d)", rc)
	}
	return nil
}

func (m *macAPI) destroyVirtual(mon *virtualMonitor) {
	if mon == nil || mon.obj == 0 {
		return
	}
	m.release(mon.obj, m.sel("release"))
	mon.obj = 0
	mon.id = 0
}

// restorePhysicalOriginsLocked 还原所有仍在线物理屏的原始坐标；keepVirtualID 非 0 时将其放到全部物理屏最右侧。
func (e *engine) restorePhysicalOriginsLocked(keepVirtualID uint32) {
	if len(e.origDisplayOrigins) == 0 {
		return
	}
	orig := e.origDisplayOrigins
	e.origDisplayOrigins = nil
	e.mac.withPool(func() {
		online := e.mac.displayIDs()
		var toApply []DisplayOrigin
		var onlineOrig []DisplayOrigin
		for _, o := range orig {
			if slices.Contains(online, o.ID) {
				toApply = append(toApply, o)
				onlineOrig = append(onlineOrig, o)
			}
		}
		if keepVirtualID != 0 && slices.Contains(online, keepVirtualID) {
			toApply = append(toApply, DisplayOrigin{
				ID: keepVirtualID,
				X:  ComputeNonPrimaryVirtualX(onlineOrig),
				Y:  0,
			})
		}
		if err := e.mac.applyDisplayOrigins(toApply); err != nil {
			e.logf("virtual display restore origins: %v", err)
		}
	})
}

// setVirtualDisplay 在采集子进程内创建、调整或销毁原生虚拟显示器，并在就绪后刷新列表。
func (e *engine) setVirtualDisplay(spec VirtualDisplaySpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	e.vdispMu.Lock()
	defer e.vdispMu.Unlock()
	if spec.Width == 0 && spec.Height == 0 {
		e.restorePhysicalOriginsLocked(0)
		if e.vmon != nil {
			oldID := e.vmon.id
			e.mac.withPool(func() { e.mac.destroyVirtual(e.vmon) })
			e.vmon = nil
			e.vmonID.Store(0)
			if e.restoreStore != nil {
				_ = e.restoreStore.Clear("virtual")
			}
			e.logf("virtual display %d removed", oldID)
			go func() {
				time.Sleep(150 * time.Millisecond)
				e.writeDisplays()
			}()
		}
		return nil
	}
	// 退出清理阶段（cleanupVirtualAndModes 释放 vdispMu 后）不得再新建虚拟屏或平移物理屏原点。
	if e.stopping.Load() {
		return errors.New("desk: stopping")
	}
	var err error
	var mon *virtualMonitor
	var appliedHiDPI bool
	reused := e.vmon != nil && e.vmon.obj != 0
	prevW, prevH := 0, 0
	if reused {
		e.mac.withPool(func() { prevW, prevH = e.mac.displayPixels(e.vmon.id) })
	}
	e.mac.withPool(func() {
		mon, appliedHiDPI, err = e.mac.createOrResizeVirtual(e.vmon, spec)
	})
	if err != nil {
		return err
	}
	e.vmon = mon
	e.vmonID.Store(mon.id)
	// 等待 CoreGraphics 按实际生效的 HiDPI 倍率发布新像素尺寸（避免 1x→2x 同逻辑尺寸提前跳出）
	wantScale := 1
	if appliedHiDPI {
		wantScale = 2
	}
	wantPW, wantPH := spec.Width*wantScale, spec.Height*wantScale
	deadline := time.Now().Add(1500 * time.Millisecond)
	for !e.stopping.Load() && time.Now().Before(deadline) {
		var pw, ph int
		e.mac.withPool(func() { pw, ph = e.mac.displayPixels(mon.id) })
		if pw >= 2 && ph >= 2 {
			if (pw == wantPW && ph == wantPH) || (reused && (pw != prevW || ph != prevH)) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if e.stopping.Load() {
		return errors.New("desk: stopping")
	}
	// 可选：临时设为主屏（Dock 随行）。旋转/缩放改变宽度时同步平移全部物理屏防止重叠。
	if spec.Primary {
		e.mac.withPool(func() {
			if len(e.origDisplayOrigins) == 0 {
				e.origDisplayOrigins = e.mac.snapshotPhysicalOrigins(mon.id)
			}
			online := e.mac.displayIDs()
			var onlineOrig []DisplayOrigin
			for _, o := range e.origDisplayOrigins {
				if slices.Contains(online, o.ID) {
					onlineOrig = append(onlineOrig, o)
				}
			}
			shifted := ComputePrimaryShiftOrigins(spec.Width, onlineOrig)
			layout := make([]DisplayOrigin, 0, 1+len(shifted))
			layout = append(layout, DisplayOrigin{ID: mon.id, X: 0, Y: 0})
			layout = append(layout, shifted...)
			if perr := e.mac.applyDisplayOrigins(layout); perr != nil {
				e.logf("virtual display primary layout: %v", perr)
			}
		})
	} else if len(e.origDisplayOrigins) > 0 {
		e.restorePhysicalOriginsLocked(mon.id)
	}
	e.logf("virtual display %d ready (%dx%d hiDPI=%v rate=%.0f primary=%v)", mon.id, spec.Width, spec.Height, appliedHiDPI, spec.NormalizedRefreshRate(), spec.Primary)
	return nil
}

// performMoveActiveWindow 执行窗口移入虚拟屏并通过 KindMoveWindowResult 回传结果给常驻进程。
func (e *engine) performMoveActiveWindow(targetWID uint32) {
	res := e.moveActiveWindowToVirtual(targetWID)
	payload, err := json.Marshal(res)
	if err != nil {
		return
	}
	e.write(Frame{
		Kind:            KindMoveWindowResult,
		CaptureUnixNano: time.Now().UnixNano(),
		Payload:         payload,
	})
}

// moveActiveWindowToVirtual 通过 Accessibility 将指定窗口（targetWID > 0）或物理屏上最顶层的活跃窗口（targetWID == 0）移入虚拟屏居中适配。
func (e *engine) moveActiveWindowToVirtual(targetWID uint32) MoveWindowResult {
	vid := e.vmonID.Load()
	if vid == 0 {
		return MoveWindowResult{Error: "desk: no active virtual display"}
	}
	vdisp.load()
	if e.mac.axApp == nil || e.mac.axCopy == nil || e.mac.axSet == nil || vdisp.axValueCreate == nil || e.mac.displayBounds == nil {
		return MoveWindowResult{Error: "desk: accessibility window move API unavailable"}
	}
	var moveErr error
	var movedWID uint32
	var movedApp string
	e.mac.withPool(func() {
		bounds := e.mac.displayBounds(vid)
		if bounds.W <= 0 || bounds.H <= 0 {
			moveErr = errors.New("desk: virtual display bounds unavailable")
			return
		}
		excluded := e.excludedWindowIDs()
		inVirtual := func(w rawWindow) bool {
			cx := w.X + w.W/2
			cy := w.Y + w.H/2
			return cx >= bounds.X && cx < bounds.X+bounds.W && cy >= bounds.Y && cy < bounds.Y+bounds.H
		}
		selfPID := int32(os.Getpid())
		allWins := e.mac.windowInfos(cgListOnScreen|cgListExcludeDesktop, 0)

		// 构造按优先级排序的候选窗口：指定 ID 精确匹配；未指定 ID 时跳过已在虚拟屏内、桌面、浮层及排除窗口，
		// 优先选择前台 App 位于物理屏的窗口，若前台是空桌面（如 Finder）或已在虚拟屏，则顺延至物理屏最顶层普通窗口。
		var candidates []rawWindow
		if targetWID != 0 {
			for _, w := range allWins {
				if w.ID == targetWID && w.PID != 0 && w.PID != selfPID {
					candidates = append(candidates, w)
					break
				}
			}
			if len(candidates) == 0 {
				moveErr = fmt.Errorf("desk: target window %d not found", targetWID)
				return
			}
		} else {
			front := e.mac.frontPID()
			var frontWins, otherWins []rawWindow
			for _, w := range allWins {
				appName := cleanName(w.App)
				if w.Layer != 0 || w.Alpha <= 0 || w.PID == 0 || w.PID == selfPID || appName == "" {
					continue
				}
				if w.W < windowMinW || w.H < windowMinH {
					continue
				}
				if slices.Contains(excluded, w.ID) || inVirtual(w) {
					continue
				}
				// Finder 桌面背景窗无标题且占满整块屏幕，跳过以免误把桌面当作可移动窗口
				if appName == "Finder" && cleanName(w.Title) == "" {
					continue
				}
				if front != 0 && w.PID == front {
					frontWins = append(frontWins, w)
				} else {
					otherWins = append(otherWins, w)
				}
			}
			candidates = append(frontWins, otherWins...)
			if len(candidates) == 0 {
				moveErr = errors.New("desk: no movable window on physical displays")
				return
			}
		}

		findAXWindow := func(app uintptr, target rawWindow) uintptr {
			var wins uintptr
			if rc := e.mac.axCopy(app, uintptr(e.mac.string("AXWindows")), &wins); rc == 0 && wins != 0 {
				defer e.mac.cfRelease(wins)
				n := int(e.mac.arrayCountCF(wins))
				var exact uintptr
				var best uintptr
				bestScore := math.MaxFloat64
				for i := range n {
					cand := e.mac.arrayGet(wins, uintptr(i))
					if cand == 0 {
						continue
					}
					if vdisp.axGetWindow != nil {
						var cid uint32
						if vdisp.axGetWindow(cand, &cid) == 0 && cid != 0 {
							if cid == target.ID {
								exact = cand
								break
							}
							// 已明确拿到真实 CGWindowID 且与目标不符，禁止落入坐标打分误搬同进程其他窗口。
							continue
						}
					}
					if vdisp.axValueGet != nil {
						var p, s cgPoint
						var pv, sv uintptr
						if e.mac.axCopy(cand, uintptr(e.mac.string("AXPosition")), &pv) == 0 && pv != 0 {
							vdisp.axValueGet(pv, 1, unsafe.Pointer(&p))
							e.mac.cfRelease(pv)
						}
						if e.mac.axCopy(cand, uintptr(e.mac.string("AXSize")), &sv) == 0 && sv != 0 {
							vdisp.axValueGet(sv, 2, unsafe.Pointer(&s))
							e.mac.cfRelease(sv)
						}
						score := math.Abs(p.X-target.X) + math.Abs(p.Y-target.Y) + math.Abs(s.X-target.W) + math.Abs(s.Y-target.H)
						if score < bestScore {
							bestScore = score
							best = cand
						}
					}
				}
				if exact != 0 {
					e.mac.cfRetain(exact)
					return exact
				}
				if best != 0 && bestScore < 64 {
					e.mac.cfRetain(best)
					return best
				}
			}
			// 明确指定窗口 ID 时不回退到任意 AXFocusedWindow，避免目标在其它 Space/已最小化时误搬同应用其他窗口。
			if targetWID != 0 {
				return 0
			}
			var focused uintptr
			if rc := e.mac.axCopy(app, uintptr(e.mac.string("AXFocusedWindow")), &focused); rc == 0 && focused != 0 {
				if vdisp.axGetWindow != nil {
					var cid uint32
					if vdisp.axGetWindow(focused, &cid) == 0 && cid != 0 && cid != target.ID {
						e.mac.cfRelease(focused)
						return 0
					}
				}
				return focused
			}
			return 0
		}

		var lastErr error
		for _, cand := range candidates {
			app := e.mac.axApp(cand.PID)
			if app == 0 {
				lastErr = fmt.Errorf("desk: AXUIElement unavailable for pid %d", cand.PID)
				continue
			}
			win := findAXWindow(app, cand)
			if win == 0 {
				e.mac.cfRelease(app)
				lastErr = fmt.Errorf("desk: app %q has no movable AX window", cleanName(cand.App))
				continue
			}

			curSize := cgPoint{X: cand.W, Y: cand.H}
			var sizeVal uintptr
			// kAXValueCGSizeType = 2
			if e.mac.axCopy(win, uintptr(e.mac.string("AXSize")), &sizeVal) == 0 && sizeVal != 0 {
				if vdisp.axValueGet != nil {
					vdisp.axValueGet(sizeVal, 2, unsafe.Pointer(&curSize))
				}
				e.mac.cfRelease(sizeVal)
			}
			nx, ny, nw, nh := ComputeMovedWindowFrame(bounds.X, bounds.Y, bounds.W, bounds.H, curSize.X, curSize.Y)
			pos := cgPoint{X: nx, Y: ny}
			sz := cgPoint{X: nw, Y: nh}
			// 跨屏搬移采用 AXSize -> AXPosition -> AXSize 三步法：
			// 部分桌面 App 最小宽度大于竖屏宽度，AXSize 可能返回 -25200 或被钳到最小宽，
			// 因此 AXSize 仅做尽力适配，以 AXPosition 成功移入虚拟屏为准。
			if sv1 := vdisp.axValueCreate(2, unsafe.Pointer(&sz)); sv1 != 0 {
				_ = e.mac.axSet(win, uintptr(e.mac.string("AXSize")), sv1)
				e.mac.cfRelease(sv1)
			}
			var posRC int32 = -1
			if pv := vdisp.axValueCreate(1, unsafe.Pointer(&pos)); pv != 0 {
				posRC = e.mac.axSet(win, uintptr(e.mac.string("AXPosition")), pv)
				e.mac.cfRelease(pv)
			}
			if sv2 := vdisp.axValueCreate(2, unsafe.Pointer(&sz)); sv2 != 0 {
				_ = e.mac.axSet(win, uintptr(e.mac.string("AXSize")), sv2)
				e.mac.cfRelease(sv2)
			}
			if posRC != 0 {
				e.mac.cfRelease(win)
				e.mac.cfRelease(app)
				lastErr = fmt.Errorf("desk: set AXPosition failed (%d) for %q", posRC, cleanName(cand.App))
				continue
			}
			// 移入后置顶并设为活跃主窗，确保立即可见且可接收键盘输入
			if e.mac.cfTrue != 0 {
				_ = e.mac.axSet(win, uintptr(e.mac.string("AXMain")), e.mac.cfTrue)
				_ = e.mac.axSet(app, uintptr(e.mac.string("AXFrontmost")), e.mac.cfTrue)
			}
			if e.mac.axAction != nil {
				_ = e.mac.axAction(win, uintptr(e.mac.string("AXRaise")))
			}
			e.mac.cfRelease(win)
			e.mac.cfRelease(app)
			movedWID = cand.ID
			movedApp = cleanName(cand.App)
			lastErr = nil
			break
		}
		moveErr = lastErr
	})
	if moveErr != nil {
		e.logf("move active window: %v", moveErr)
		return MoveWindowResult{Error: moveErr.Error()}
	}
	e.logf("moved window %d (%s) to virtual display %d", movedWID, movedApp, vid)
	return MoveWindowResult{OK: true, Window: movedWID, App: movedApp}
}

// matchDisplayMode 按客户端分辨率匹配物理屏或虚拟屏，并持久化原始模式以便断连安全还原。
func (e *engine) matchDisplayMode(req MatchModeRequest) error {
	if req.Width <= 0 || req.Height <= 0 {
		return errors.New("desk: invalid target resolution")
	}
	targetID := req.Display
	if targetID == 0 {
		targetID = e.shown.Load()
	}
	if targetID == 0 {
		targetID = e.mac.mainDisplay()
	}
	if targetID == 0 {
		return errors.New("desk: no target display")
	}
	if vid := e.vmonID.Load(); vid != 0 && targetID == vid {
		return e.setVirtualDisplay(VirtualDisplaySpec{Width: req.Width, Height: req.Height, HiDPI: req.HiDPI})
	}
	var applyErr error
	e.mac.withPool(func() {
		cur, ok := e.mac.currentModeSpec(targetID)
		if !ok {
			applyErr = errors.New("desk: display unavailable")
			return
		}
		specs, refs, release := e.mac.listModes(targetID)
		defer release()
		best, found := SelectMatchingDisplayMode(specs, req.Width, req.Height, req.HiDPI, cur.RefreshRate)
		if !found {
			applyErr = fmt.Errorf("desk: display %d does not support %dx%d hiDPI=%v", targetID, req.Width, req.Height, req.HiDPI)
			return
		}
		if cur.Matches(best) {
			return
		}
		var targetRef uintptr
		for i, sp := range specs {
			if sp.Matches(best) && (best.ID == 0 || sp.ID == best.ID) {
				targetRef = refs[i]
				break
			}
		}
		if targetRef == 0 {
			for i, sp := range specs {
				if sp.Matches(best) {
					targetRef = refs[i]
					break
				}
			}
		}
		key := e.mac.stableDisplayKey(targetID, e.vmonID.Load())
		if e.restoreStore != nil && key != "" {
			_ = e.restoreStore.Record(key, cur, best)
		}
		if err := e.mac.applyCGDisplayMode(targetID, targetRef); err != nil {
			applyErr = err
			return
		}
	})
	if applyErr != nil {
		return applyErr
	}
	e.logf("matched display %d to %dx%d hiDPI=%v", targetID, req.Width, req.Height, req.HiDPI)
	time.Sleep(150 * time.Millisecond)
	_ = e.rebuildDisplay(targetID)
	e.writeDisplays()
	return nil
}

// restoreDisplayModes 还原指定或全部已记录的物理屏原始分辨率（支持 onlyIfUnchanged 守卫）。
func (e *engine) restoreDisplayModes(req RestoreModeRequest) error {
	if e.restoreStore == nil {
		return nil
	}
	entries := e.restoreStore.All()
	if len(entries) == 0 {
		return nil
	}
	vid := e.vmonID.Load()
	var ids []uint32
	if req.Display != 0 {
		ids = []uint32{req.Display}
	} else {
		e.mac.withPool(func() { ids = e.mac.displayIDs() })
	}
	var firstErr error
	for _, id := range ids {
		if id == 0 || id == vid {
			continue
		}
		key := e.mac.stableDisplayKey(id, vid)
		entry, ok := entries[key]
		if !ok {
			continue
		}
		e.mac.withPool(func() {
			cur, hasCur := e.mac.currentModeSpec(id)
			if !hasCur {
				return
			}
			if !ShouldRestore(cur, entry.Original, entry.Applied, req.OnlyIfUnchanged) {
				_ = e.restoreStore.Clear(key)
				return
			}
			specs, refs, release := e.mac.listModes(id)
			defer release()
			var targetRef uintptr
			for i, sp := range specs {
				if sp.Matches(entry.Original) && (entry.Original.ID == 0 || sp.ID == entry.Original.ID) {
					targetRef = refs[i]
					break
				}
			}
			if targetRef == 0 {
				for i, sp := range specs {
					if sp.Matches(entry.Original) {
						targetRef = refs[i]
						break
					}
				}
			}
			if targetRef == 0 {
				return
			}
			if err := e.mac.applyCGDisplayMode(id, targetRef); err != nil && firstErr == nil {
				firstErr = err
				return
			}
			_ = e.restoreStore.Clear(key)
			e.logf("restored display %d to %dx%d", id, entry.Original.Width, entry.Original.Height)
		})
	}
	return firstErr
}

// cleanupVirtualAndModes 在子进程退出前安全还原改动过的物理屏并销毁本次拉起的虚拟屏。
func (e *engine) cleanupVirtualAndModes() {
	_ = e.restoreDisplayModes(RestoreModeRequest{Display: 0, OnlyIfUnchanged: true})
	e.vdispMu.Lock()
	e.restorePhysicalOriginsLocked(0)
	mon := e.vmon
	e.vmon = nil
	e.vmonID.Store(0)
	e.vdispMu.Unlock()
	if mon != nil {
		e.mac.withPool(func() { e.mac.destroyVirtual(mon) })
	}
}

func (e *engine) annotateDisplayMeta(list []Display) []Display {
	vid := e.vmonID.Load()
	var entries map[string]displayRestoreEntry
	if e.restoreStore != nil {
		entries = e.restoreStore.All()
	}
	for i := range list {
		if vid != 0 && list[i].ID == vid {
			list[i].IsVirtual = true
		}
		if cur, ok := e.mac.currentModeSpec(list[i].ID); ok {
			list[i].RefreshRate = math.Round(cur.RefreshRate*100) / 100
			if len(entries) > 0 {
				key := e.mac.stableDisplayKey(list[i].ID, vid)
				if entry, exists := entries[key]; exists && !entry.Original.Matches(cur) {
					list[i].CanRestore = true
				}
			}
		}
	}
	return list
}
