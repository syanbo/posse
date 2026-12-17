//go:build darwin

package desk

import (
	"errors"
	"fmt"
	"math"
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
	completeCfg  func(uintptr, uint32) int32
	cancelCfg    func(uintptr) int32
	setMode      func(uint32, uintptr, uintptr) int32
	uuidForDisp  func(uint32) uintptr
	cfUUIDString func(uintptr, uintptr) uintptr
	cfStringLen  func(uintptr) int
	cfStringUTF8 func(uintptr, *byte, int, uint32) bool
	keyDupLowRes uintptr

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
		v.completeCfg = softFn[func(uintptr, uint32) int32](cg, "CGCompleteDisplayConfiguration")
		v.cancelCfg = softFn[func(uintptr) int32](cg, "CGCancelDisplayConfiguration")
		v.setMode = softFn[func(uint32, uintptr, uintptr) int32](cg, "CGDisplaySetDisplayMode")
		v.uuidForDisp = softFn[func(uint32) uintptr](cg, "CGDisplayCreateUUIDFromDisplayID")
		v.cfUUIDString = softFn[func(uintptr, uintptr) uintptr](cf, "CFUUIDCreateString")
		v.cfStringLen = softFn[func(uintptr) int](cf, "CFStringGetLength")
		v.cfStringUTF8 = softFn[func(uintptr, *byte, int, uint32) bool](cf, "CFStringGetCString")
		v.keyDupLowRes = softCF(cg, "kCGDisplayShowDuplicateLowResolutionModes")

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

func (m *macAPI) createOrResizeVirtual(prev *virtualMonitor, spec VirtualDisplaySpec) (*virtualMonitor, error) {
	if err := spec.Validate(); err != nil {
		return prev, err
	}
	vdisp.load()
	if vdisp.clsDesc == 0 || vdisp.clsMode == 0 || vdisp.clsSettings == 0 || vdisp.clsDisplay == 0 || vdisp.initWithDesc == nil || vdisp.applySett == nil {
		return prev, errors.New("desk: CGVirtualDisplay is unavailable on this macOS version")
	}
	mon := prev
	if mon == nil || mon.obj == 0 {
		desc := m.init(m.alloc(vdisp.clsDesc, m.sel("alloc")), m.sel("init"))
		if desc == 0 {
			return nil, errors.New("desk: failed to allocate CGVirtualDisplayDescriptor")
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
			return nil, errors.New("desk: macOS declined to create CGVirtualDisplay")
		}
		mon = &virtualMonitor{obj: obj, id: vdisp.getU32(obj, m.sel("displayID"))}
	}
	settings := m.init(m.alloc(vdisp.clsSettings, m.sel("alloc")), m.sel("init"))
	if settings == 0 {
		return mon, errors.New("desk: failed to allocate CGVirtualDisplaySettings")
	}
	defer m.release(settings, m.sel("release"))
	hiDPI := uint32(0)
	if spec.HiDPI {
		hiDPI = 1
	}
	vdisp.setU32(settings, m.sel("setHiDPI:"), hiDPI)
	mode := vdisp.initMode(m.alloc(vdisp.clsMode, m.sel("alloc")), m.sel("initWithWidth:height:refreshRate:"), uintptr(spec.Width), uintptr(spec.Height), 60.0)
	if mode == 0 {
		return mon, errors.New("desk: failed to allocate CGVirtualDisplayMode")
	}
	defer m.release(mode, m.sel("release"))
	modeID := uintptr(mode)
	modesArr := m.arrayCount(m.clsArray, m.sel("arrayWithObjects:count:"), unsafe.Pointer(&modeID), 1)
	m.setPtr(settings, m.sel("setModes:"), uintptr(modesArr))
	if !vdisp.applySett(mon.obj, m.sel("applySettings:"), settings) {
		return mon, errors.New("desk: macOS could not apply virtual display settings")
	}
	mon.id = vdisp.getU32(mon.obj, m.sel("displayID"))
	return mon, nil
}

func (m *macAPI) destroyVirtual(mon *virtualMonitor) {
	if mon == nil || mon.obj == 0 {
		return
	}
	m.release(mon.obj, m.sel("release"))
	mon.obj = 0
	mon.id = 0
}

// setVirtualDisplay 在采集子进程内创建、调整或销毁原生虚拟显示器，并在就绪后刷新列表。
func (e *engine) setVirtualDisplay(spec VirtualDisplaySpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	e.vdispMu.Lock()
	defer e.vdispMu.Unlock()
	if spec.Width == 0 && spec.Height == 0 {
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
	var err error
	var mon *virtualMonitor
	e.mac.withPool(func() {
		mon, err = e.mac.createOrResizeVirtual(e.vmon, spec)
	})
	if err != nil {
		return err
	}
	e.vmon = mon
	e.vmonID.Store(mon.id)
	// 等待 CoreGraphics 将虚拟屏发布进活跃显示器列表（响应停止信号及时退出）
	deadline := time.Now().Add(2 * time.Second)
	for !e.stopping.Load() && time.Now().Before(deadline) {
		pw, ph := e.mac.displayPixels(mon.id)
		if pw >= 2 && ph >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.logf("virtual display %d ready (%dx%d hiDPI=%v)", mon.id, spec.Width, spec.Height, spec.HiDPI)
	return nil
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
