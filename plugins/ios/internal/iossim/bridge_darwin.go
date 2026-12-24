//go:build darwin

package iossim

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"posse/internal/deviceui"
)

type cgRect struct{ X, Y, W, H float64 }

type vImageBuffer struct {
	data     unsafe.Pointer
	height   uintptr
	width    uintptr
	rowBytes uintptr
}

type simAPI struct {
	poolPush func() unsafe.Pointer
	poolPop  func(unsafe.Pointer)

	queueCreate  func(unsafe.Pointer, uintptr) uintptr
	queueRelease func(uintptr)
	queueSync    func(uintptr, objc.Block)
	globalQueue  func(int, uintptr) uintptr
	cCalloc      func(uintptr, uintptr) unsafe.Pointer
	cFree        func(unsafe.Pointer)

	surfLock   func(uintptr, uint32, *uint32) int32
	surfUnlock func(uintptr, uint32, *uint32) int32
	surfWidth  func(uintptr) uintptr
	surfHeight func(uintptr) uintptr
	surfBPR    func(uintptr) uintptr
	surfBase   func(uintptr) unsafe.Pointer

	vScale   func(*vImageBuffer, *vImageBuffer, unsafe.Pointer, uint32) int
	vPermute func(*vImageBuffer, *vImageBuffer, *[4]byte, uint32) int
	vRotate  func(*vImageBuffer, *vImageBuffer, uint8, *[4]byte, uint32) int

	clsServiceCtx objc.Class
	clsUUID       objc.Class
	clsString     objc.Class
	clsAXPTrans   objc.Class
	clsAXBridge   objc.Class

	skMu      sync.Mutex
	skLoaded  string
	clsHID    objc.Class
	mkMouse   func(*cgPoint, *cgPoint, uint32, uint32, uint32, float64, float64) unsafe.Pointer
	mkScroll  func(uint32, float64, float64, float64, uint32) uintptr
	mkButton  func(uint32, uint32, uint32) uintptr
	mkKey     func(uint32, uint32) uintptr
	fastTouch indigoTouchTemplate
}

type axTokenEntry struct {
	mu    sync.Mutex
	dev   atomic.Uintptr
	block objc.Block
}

type simDevCacheEntry struct {
	dev      objc.ID
	udid     string
	cachedAt time.Time
}

const simDevCacheTTL = 30 * time.Second

var (
	axBridgeMu       sync.Mutex
	axActiveDevice   atomic.Uintptr
	axBridgeBlock    objc.Block
	axBridgeInst     objc.ID
	axBridgeOnce     sync.Once
	axSupportsTokens atomic.Bool
	axTokenMapMu     sync.RWMutex
	axTokenEntries   = map[string]*axTokenEntry{}

	simDevCacheMu sync.Mutex
	simDevCache   = map[string]simDevCacheEntry{}
)

var loadSimAPI = sync.OnceValues(func() (*simAPI, error) {
	for _, p := range []string{
		"/System/Library/Frameworks/Foundation.framework/Foundation",
		"/System/Library/Frameworks/AppKit.framework/AppKit",
		CoreSimulatorPath,
		CoreSimDeviceIOPath,
		AXPFrameworkPath,
	} {
		if _, err := purego.Dlopen(p, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
			return nil, fmt.Errorf("load %s: %w", p, err)
		}
	}
	libsys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	iosurf, err := purego.Dlopen("/System/Library/Frameworks/IOSurface.framework/IOSurface", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	accel, err := purego.Dlopen("/System/Library/Frameworks/Accelerate.framework/Accelerate", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}

	var a simAPI
	purego.RegisterLibFunc(&a.poolPush, purego.RTLD_DEFAULT, "objc_autoreleasePoolPush")
	purego.RegisterLibFunc(&a.poolPop, purego.RTLD_DEFAULT, "objc_autoreleasePoolPop")
	purego.RegisterLibFunc(&a.queueCreate, libsys, "dispatch_queue_create")
	purego.RegisterLibFunc(&a.queueRelease, libsys, "dispatch_release")
	purego.RegisterLibFunc(&a.queueSync, libsys, "dispatch_sync")
	purego.RegisterLibFunc(&a.globalQueue, libsys, "dispatch_get_global_queue")
	purego.RegisterLibFunc(&a.cCalloc, libsys, "calloc")
	purego.RegisterLibFunc(&a.cFree, libsys, "free")

	purego.RegisterLibFunc(&a.surfLock, iosurf, "IOSurfaceLock")
	purego.RegisterLibFunc(&a.surfUnlock, iosurf, "IOSurfaceUnlock")
	purego.RegisterLibFunc(&a.surfWidth, iosurf, "IOSurfaceGetWidth")
	purego.RegisterLibFunc(&a.surfHeight, iosurf, "IOSurfaceGetHeight")
	purego.RegisterLibFunc(&a.surfBPR, iosurf, "IOSurfaceGetBytesPerRow")
	purego.RegisterLibFunc(&a.surfBase, iosurf, "IOSurfaceGetBaseAddress")

	purego.RegisterLibFunc(&a.vScale, accel, "vImageScale_ARGB8888")
	purego.RegisterLibFunc(&a.vPermute, accel, "vImagePermuteChannels_ARGB8888")
	purego.RegisterLibFunc(&a.vRotate, accel, "vImageRotate90_ARGB8888")

	a.clsServiceCtx = objc.GetClass("SimServiceContext")
	a.clsUUID = objc.GetClass("NSUUID")
	a.clsString = objc.GetClass("NSString")
	a.clsAXPTrans = objc.GetClass("AXPTranslator")
	if a.clsServiceCtx == 0 || a.clsUUID == 0 || a.clsString == 0 {
		return nil, ErrUnavailable
	}
	if err := a.ensureAXBridgeClass(); err != nil {
		return nil, err
	}
	return &a, nil
})

func (a *simAPI) ensureSimulatorKit(path string) error {
	if path == "" {
		return errors.New("SimulatorKit path is empty")
	}
	a.skMu.Lock()
	defer a.skMu.Unlock()
	if a.skLoaded != "" && a.clsHID != 0 && a.mkMouse != nil {
		return nil
	}
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("load SimulatorKit (%s): %w", path, err)
	}
	cls := objc.GetClass("SimulatorKit.SimDeviceLegacyHIDClient")
	if cls == 0 {
		return errors.New("SimulatorKit.SimDeviceLegacyHIDClient class not found")
	}
	var mkMouse func(*cgPoint, *cgPoint, uint32, uint32, uint32, float64, float64) unsafe.Pointer
	var mkScroll func(uint32, float64, float64, float64, uint32) uintptr
	var mkButton func(uint32, uint32, uint32) uintptr
	var mkKey func(uint32, uint32) uintptr
	purego.RegisterLibFunc(&mkMouse, h, "IndigoHIDMessageForMouseNSEvent")
	purego.RegisterLibFunc(&mkScroll, h, "IndigoHIDMessageForScrollEvent")
	purego.RegisterLibFunc(&mkButton, h, "IndigoHIDMessageForButton")
	purego.RegisterLibFunc(&mkKey, h, "IndigoHIDMessageForKeyboardArbitrary")
	a.clsHID = cls
	a.mkMouse = mkMouse
	a.mkScroll = mkScroll
	a.mkButton = mkButton
	a.mkKey = mkKey
	a.skLoaded = path
	a.calibrateFastTouch()
	return nil
}

func (a *simAPI) sendAXRequest(dev, request objc.ID) objc.ID {
	if dev == 0 || request == 0 {
		return 0
	}
	ch := make(chan objc.ID, 1)
	// 状态机：0=等待回调，1=回调已胜出并负责入队，2=主线程已超时。
	// 仅 CAS(0->1) 胜出的回调才 retain 并写 ch，彻底闭合超时瞬间的晚到 retain 泄漏窗口。
	var state atomic.Int32
	doneBlk := objc.NewBlock(func(_ objc.Block, resp objc.ID) {
		if !state.CompareAndSwap(0, 1) {
			return
		}
		if resp != 0 {
			objc.Send[objc.ID](resp, objc.RegisterName("retain"))
		}
		ch <- resp
	})
	// sendAccessibilityRequestAsync 内部会 Block_copy；调用方需无条件释放本地 block 句柄。
	defer doneBlk.Release()
	q := a.globalQueue(0, 0)
	objc.Send[uintptr](
		dev,
		objc.RegisterName("sendAccessibilityRequestAsync:completionQueue:completionHandler:"),
		request, q, doneBlk,
	)
	var resp objc.ID
	select {
	case resp = <-ch:
	case <-time.After(3 * time.Second):
		if !state.CompareAndSwap(0, 2) {
			// 回调刚刚赢得 0->1，正在向 ch 写入已 retain 对象：同步接住并释放，杜绝泄漏。
			if late := <-ch; late != 0 {
				objc.Send[uintptr](late, objc.RegisterName("release"))
			}
		}
	}
	if resp != 0 {
		objc.Send[objc.ID](resp, objc.RegisterName("autorelease"))
	}
	return resp
}

func (a *simAPI) getOrCreateAXTokenEntry(udid string) *axTokenEntry {
	udid = strings.ToUpper(strings.TrimSpace(udid))
	axTokenMapMu.RLock()
	e := axTokenEntries[udid]
	axTokenMapMu.RUnlock()
	if e != nil {
		return e
	}
	axTokenMapMu.Lock()
	defer axTokenMapMu.Unlock()
	if e = axTokenEntries[udid]; e != nil {
		return e
	}
	entry := &axTokenEntry{}
	entry.block = objc.NewBlock(func(_ objc.Block, request objc.ID) objc.ID {
		return a.sendAXRequest(objc.ID(entry.dev.Load()), request)
	})
	axTokenEntries[udid] = entry
	return entry
}

func (a *simAPI) ensureAXBridgeClass() error {
	if a.clsAXPTrans == 0 {
		return nil
	}
	var regErr error
	axBridgeOnce.Do(func() {
		axBridgeBlock = objc.NewBlock(func(_ objc.Block, request objc.ID) objc.ID {
			return a.sendAXRequest(objc.ID(axActiveDevice.Load()), request)
		})

		cls, err := objc.RegisterClass(
			"PosseSimAXBridge",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{
				{
					Cmd: objc.RegisterName("accessibilityTranslationDelegateBridgeCallback"),
					Fn: func(self objc.ID, _cmd objc.SEL) objc.Block {
						return axBridgeBlock
					},
				},
				{
					Cmd: objc.RegisterName("accessibilityTranslationConvertPlatformFrameToSystem:"),
					Fn: func(self objc.ID, _cmd objc.SEL, r cgRect) cgRect {
						return r
					},
				},
				{
					Cmd: objc.RegisterName("accessibilityTranslationConvertPlatformFrameToSystem:withContext:postProcess:"),
					Fn: func(self objc.ID, _cmd objc.SEL, r cgRect, ctx uint32, post bool) cgRect {
						return r
					},
				},
				{
					Cmd: objc.RegisterName("accessibilityTranslationRootParent"),
					Fn: func(self objc.ID, _cmd objc.SEL) objc.ID {
						return 0
					},
				},
				// AXPTranslationTokenDelegateHelper：按 simulator UDID token 路由至各自 SimDevice，消除跨模拟器全局串行锁。
				{
					Cmd: objc.RegisterName("accessibilityTranslationDelegateBridgeCallbackWithToken:"),
					Fn: func(self objc.ID, _cmd objc.SEL, token objc.ID) objc.Block {
						if token != 0 && objc.Send[bool](token, objc.RegisterName("isKindOfClass:"), objc.ID(a.clsString)) {
							if udid := strings.ToUpper(strings.TrimSpace(goStr(token))); udid != "" {
								axTokenMapMu.RLock()
								entry := axTokenEntries[udid]
								axTokenMapMu.RUnlock()
								if entry != nil {
									return entry.block
								}
							}
						}
						return axBridgeBlock
					},
				},
				{
					Cmd: objc.RegisterName("accessibilityTranslationConvertPlatformFrameToSystem:withToken:"),
					Fn: func(self objc.ID, _cmd objc.SEL, r cgRect, _token objc.ID) cgRect {
						return r
					},
				},
				{
					Cmd: objc.RegisterName("accessibilityTranslationRootParentWithToken:"),
					Fn: func(self objc.ID, _cmd objc.SEL, _token objc.ID) objc.ID {
						return 0
					},
				},
			},
		)
		if err != nil {
			regErr = fmt.Errorf("register PosseSimAXBridge: %w", err)
			return
		}
		a.clsAXBridge = cls
		alloc := objc.Send[objc.ID](objc.ID(cls), objc.RegisterName("alloc"))
		axBridgeInst = objc.Send[objc.ID](alloc, objc.RegisterName("init"))

		// 一次性初始化 AXPTranslator 令牌委派（若当前 macOS 支持），多台模拟器后续可完全并发 observe。
		tr := objc.Send[objc.ID](objc.ID(a.clsAXPTrans), objc.RegisterName("sharedInstance"))
		if tr != 0 {
			selResp := objc.RegisterName("respondsToSelector:")
			selSetTokDel := objc.RegisterName("setBridgeTokenDelegate:")
			selSetSupTok := objc.RegisterName("setSupportsDelegateTokens:")
			objc.Send[uintptr](tr, objc.RegisterName("setBridgeDelegate:"), axBridgeInst)
			objc.Send[uintptr](tr, objc.RegisterName("setAccessibilityEnabled:"), true)
			if objc.Send[bool](tr, selResp, selSetTokDel) && objc.Send[bool](tr, selResp, selSetSupTok) {
				objc.Send[uintptr](tr, selSetTokDel, axBridgeInst)
				objc.Send[uintptr](tr, selSetSupTok, true)
				axSupportsTokens.Store(true)
			}
		}
	})
	return regErr
}

// withAXTranslator 在线程安全且带 autoreleasepool 的上下文中执行 AXPTranslator 调用：
// 当系统支持 AXPTranslationTokenDelegateHelper 时仅锁当前模拟器 UDID（不同模拟器可完全并发）；
// 否则自动回退到进程级 axBridgeMu + axActiveDevice。
func (s *Session) withAXTranslator(fn func(tr, tokenObj objc.ID)) error {
	if s == nil || s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	if s.api == nil || s.api.clsAXPTrans == 0 || axBridgeInst == 0 {
		return errors.New("AccessibilityPlatformTranslation unavailable")
	}
	simDev := s.retainSimDev()
	if simDev == 0 {
		return errors.New("simulator session is closed")
	}
	defer s.api.withPool(func() {
		objc.Send[uintptr](simDev, objc.RegisterName("release"))
	})

	if axSupportsTokens.Load() && strings.TrimSpace(s.udid) != "" {
		normUDID := strings.ToUpper(strings.TrimSpace(s.udid))
		entry := s.api.getOrCreateAXTokenEntry(normUDID)
		entry.mu.Lock()
		defer entry.mu.Unlock()
		s.api.withPool(func() {
			entry.dev.Store(uintptr(simDev))
			defer entry.dev.Store(0)
			tr := objc.Send[objc.ID](objc.ID(s.api.clsAXPTrans), objc.RegisterName("sharedInstance"))
			if tr == 0 {
				return
			}
			tokenObj := s.api.nsString(normUDID)
			fn(tr, tokenObj)
		})
		return nil
	}

	axBridgeMu.Lock()
	defer axBridgeMu.Unlock()
	s.api.withPool(func() {
		axActiveDevice.Store(uintptr(simDev))
		defer axActiveDevice.Store(0)
		tr := objc.Send[objc.ID](objc.ID(s.api.clsAXPTrans), objc.RegisterName("sharedInstance"))
		if tr == 0 {
			return
		}
		objc.Send[uintptr](tr, objc.RegisterName("setBridgeDelegate:"), axBridgeInst)
		objc.Send[uintptr](tr, objc.RegisterName("setAccessibilityEnabled:"), true)
		fn(tr, 0)
	})
	return nil
}

// translationAppObjectForPID 优先使用带 token 参数的原子选择器构造 AXPTranslationObject，避免构造期无 token 回调落空。
func translationAppObjectForPID(tr objc.ID, pid int32, tokenObj objc.ID) objc.ID {
	if tr == 0 || pid <= 0 {
		return 0
	}
	if tokenObj != 0 {
		selWithTok := objc.RegisterName("translationApplicationObjectForPid:bridgeDelegateToken:")
		if objc.Send[bool](tr, objc.RegisterName("respondsToSelector:"), selWithTok) {
			if obj := objc.Send[objc.ID](tr, selWithTok, pid, tokenObj); obj != 0 {
				stampAXTranslationToken(obj, tokenObj)
				return obj
			}
		}
	}
	obj := objc.Send[objc.ID](tr, objc.RegisterName("translationApplicationObjectForPid:"), pid)
	stampAXTranslationToken(obj, tokenObj)
	return obj
}

// stampAXTranslationToken 将模拟器 UDID token 写入 AXPTranslationObject，确保跨 PID 翻译也走令牌并发通道。
func stampAXTranslationToken(transObj, tokenObj objc.ID) {
	if transObj == 0 || tokenObj == 0 {
		return
	}
	selSet := objc.RegisterName("setBridgeDelegateToken:")
	if objc.Send[bool](transObj, objc.RegisterName("respondsToSelector:"), selSet) {
		objc.Send[uintptr](transObj, selSet, tokenObj)
	}
}

func (a *simAPI) withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := a.poolPush()
	defer a.poolPop(p)
	fn()
}

func (a *simAPI) nsString(s string) objc.ID {
	b := append([]byte(s), 0)
	return objc.Send[objc.ID](objc.ID(a.clsString), objc.RegisterName("stringWithUTF8String:"), unsafe.Pointer(&b[0]))
}

func goStr(id objc.ID) string {
	if id == 0 {
		return ""
	}
	p := objc.Send[unsafe.Pointer](id, objc.RegisterName("UTF8String"))
	if p == nil {
		return ""
	}
	var n int
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

func (a *simAPI) findSimDevice(developerDir, udid string) (objc.ID, string, error) {
	var nsErr objc.ID
	devDirStr := a.nsString(developerDir)
	ctx := objc.Send[objc.ID](
		objc.ID(a.clsServiceCtx),
		objc.RegisterName("sharedServiceContextForDeveloperDir:error:"),
		devDirStr, unsafe.Pointer(&nsErr),
	)
	if ctx == 0 {
		return 0, "", fmt.Errorf("open SimServiceContext: %s", errString(nsErr))
	}
	set := objc.Send[objc.ID](ctx, objc.RegisterName("defaultDeviceSetWithError:"), unsafe.Pointer(&nsErr))
	if set == 0 {
		return 0, "", fmt.Errorf("open default SimDeviceSet: %s", errString(nsErr))
	}
	devs := objc.Send[objc.ID](set, objc.RegisterName("devices"))
	if devs == 0 {
		return 0, "", ErrNoDevice
	}
	count := objc.Send[int](devs, objc.RegisterName("count"))
	selAt := objc.RegisterName("objectAtIndex:")
	selUDID := objc.RegisterName("UDID")
	selUUIDStr := objc.RegisterName("UUIDString")
	selState := objc.RegisterName("state")
	want := strings.ToUpper(strings.TrimSpace(udid))

	for i := range count {
		d := objc.Send[objc.ID](devs, selAt, i)
		if d == 0 {
			continue
		}
		u := objc.Send[objc.ID](d, selUDID)
		idStr := strings.ToUpper(strings.TrimSpace(goStr(objc.Send[objc.ID](u, selUUIDStr))))
		st := objc.Send[uint64](d, selState)
		if want != "" && idStr != want {
			continue
		}
		if want == "" && st != 3 { // 3 = Booted
			continue
		}
		if st != 3 {
			return 0, "", fmt.Errorf("iOS simulator %s is not booted", idStr)
		}
		objc.Send[objc.ID](d, objc.RegisterName("retain"))
		return d, idStr, nil
	}
	return 0, "", ErrNoDevice
}

// findSimDeviceCached 按 (developerDir, udid) 复用已验证处于 Booted 状态的 SimDevice 句柄，
// 避免高频无头 CLI（observe / wait / tap-text）反复打开 SimServiceContext 与扫描 SimDeviceSet。
// 返回的 objc.ID 持有调用方专属 +1 retain，调用方须负责 release。
func (a *simAPI) findSimDeviceCached(developerDir, udid string) (objc.ID, string, error) {
	want := strings.ToUpper(strings.TrimSpace(udid))
	if want != "" {
		cacheKey := developerDir + "|" + want
		var cachedDev objc.ID
		var cachedUDID string
		var expiredDev objc.ID
		simDevCacheMu.Lock()
		if ent, ok := simDevCache[cacheKey]; ok && ent.dev != 0 {
			if time.Since(ent.cachedAt) < simDevCacheTTL {
				objc.Send[objc.ID](ent.dev, objc.RegisterName("retain"))
				cachedDev = ent.dev
				cachedUDID = ent.udid
			} else {
				// 超过 30s TTL 时立即摘除并释放旧句柄，避免外部已关机/删除的模拟器句柄永久滞留。
				expiredDev = ent.dev
				delete(simDevCache, cacheKey)
			}
		}
		simDevCacheMu.Unlock()
		if expiredDev != 0 {
			objc.Send[uintptr](expiredDev, objc.RegisterName("release"))
		}
		if cachedDev != 0 {
			if objc.Send[uint64](cachedDev, objc.RegisterName("state")) == 3 {
				return cachedDev, cachedUDID, nil
			}
			// 模拟器已关机或重启：释放本次拷贝并驱逐过期缓存条目。
			objc.Send[uintptr](cachedDev, objc.RegisterName("release"))
			var stale objc.ID
			simDevCacheMu.Lock()
			if cur, ok := simDevCache[cacheKey]; ok && cur.dev == cachedDev {
				stale = cur.dev
				delete(simDevCache, cacheKey)
			}
			simDevCacheMu.Unlock()
			if stale != 0 {
				objc.Send[uintptr](stale, objc.RegisterName("release"))
			}
		}
	}

	dev, resolvedUDID, err := a.findSimDevice(developerDir, udid)
	if err != nil || dev == 0 {
		return dev, resolvedUDID, err
	}
	if resolvedUDID != "" {
		cacheKey := developerDir + "|" + resolvedUDID
		objc.Send[objc.ID](dev, objc.RegisterName("retain"))
		var replaced objc.ID
		simDevCacheMu.Lock()
		if prev, ok := simDevCache[cacheKey]; ok {
			replaced = prev.dev
		}
		simDevCache[cacheKey] = simDevCacheEntry{
			dev:      dev,
			udid:     resolvedUDID,
			cachedAt: time.Now(),
		}
		simDevCacheMu.Unlock()
		if replaced != 0 {
			objc.Send[uintptr](replaced, objc.RegisterName("release"))
		}
	}
	return dev, resolvedUDID, nil
}

func invalidateSimDeviceCache(udid string) {
	want := strings.ToUpper(strings.TrimSpace(udid))
	if want == "" {
		return
	}
	suffix := "|" + want
	var evicted []objc.ID
	simDevCacheMu.Lock()
	for k, ent := range simDevCache {
		if strings.HasSuffix(k, suffix) {
			if ent.dev != 0 {
				evicted = append(evicted, ent.dev)
			}
			delete(simDevCache, k)
		}
	}
	simDevCacheMu.Unlock()
	if len(evicted) == 0 {
		return
	}
	if api, err := loadSimAPI(); err == nil && api != nil {
		api.withPool(func() {
			selRel := objc.RegisterName("release")
			for _, d := range evicted {
				objc.Send[uintptr](d, selRel)
			}
		})
	}
}

func clearSimDeviceCache() {
	var evicted []objc.ID
	simDevCacheMu.Lock()
	for k, ent := range simDevCache {
		if ent.dev != 0 {
			evicted = append(evicted, ent.dev)
		}
		delete(simDevCache, k)
	}
	simDevCacheMu.Unlock()
	if len(evicted) == 0 {
		return
	}
	if api, err := loadSimAPI(); err == nil && api != nil {
		api.withPool(func() {
			selRel := objc.RegisterName("release")
			for _, d := range evicted {
				objc.Send[uintptr](d, selRel)
			}
		})
	}
}

func errString(nsErr objc.ID) string {
	if nsErr == 0 {
		return "unknown error"
	}
	desc := objc.Send[objc.ID](nsErr, objc.RegisterName("localizedDescription"))
	if s := goStr(desc); s != "" {
		return s
	}
	return "unknown error"
}

type registeredPort struct {
	desc     objc.ID
	uuid     objc.ID
	frmBlock objc.Block
	sfcBlock objc.Block
	prpBlock objc.Block
}

// Session 代表一条已连接到本机已启动 iOS 模拟器的原生画面 + HID + AX 会话（零 XCTest Runner）。
// 当 OnFrame == nil 时处于无帧模式，跳过 IOSurface 注册并按需懒加载 HID 连接。
type Session struct {
	tc               Toolchain
	udid             string
	api              *simAPI
	maxLongSide      int
	minFrameInterval time.Duration
	hidPool          *HIDPool
	onFrame          func(*image.RGBA, DisplayInfo)
	onError          func(error)

	simDev objc.ID
	queue  uintptr

	// deliverMu 串行化帧解码与 onFrame 投递（固定锁序：deliverMu -> mu），
	// 保证尾帧严格保序不并发重入，并让 Close() 排空在途 timer 回调后再释放 ObjC 对象。
	deliverMu sync.Mutex

	mu                 sync.Mutex
	closed             bool
	ports              []registeredPort
	displays           []DisplayInfo
	active             DisplayInfo
	lastFrame          *image.RGBA
	scaledBuf          []byte
	rotBuf             []byte
	pendingTimer       *time.Timer
	pendingDesc        objc.ID
	closedAtomic       atomic.Bool
	closing            atomic.Bool
	lastFrameNs        atomic.Int64
	lastDeliveredNs    atomic.Int64
	refreshingDisplays atomic.Bool
	refreshPending     atomic.Bool
	foldAngle          float64
	foldAngleSet       bool
	foldRefreshGen     atomic.Uint64
	physicalOrient     int
	physicalOrientSet  bool
	lastDisplayRot     string

	hidMu         sync.Mutex
	hidLease      *HIDLease
	ownedPrimary  hidSender
	ownedLegacy   hidSender
	hidStatus     HIDStatus
	scrollAgg     *ScrollAggregator
	pointerMerger TouchPointerMerger
	scrollEpoch   atomic.Uint64
	canvasEpoch   atomic.Uint64
	cliEpoch      atomic.Uint64
}

// retainSimDev 在锁内安全拷贝并 retain SimDevice 句柄，防止与 Close() 并发触发 UAF。
func (s *Session) retainSimDev() objc.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.simDev == 0 {
		return 0
	}
	objc.Send[objc.ID](s.simDev, objc.RegisterName("retain"))
	return s.simDev
}

// OpenSession 连接到一台已启动的 iOS 模拟器。
// 若 opts.OnFrame != nil，注册所有可用屏幕的 IOSurface 回调并抓初始帧；
// 若 opts.OnFrame == nil，则以轻量无帧模式打开（供无头 CLI 复用 HIDPool）。
func OpenSession(ctx context.Context, tc Toolchain, udid string, opts SessionOptions) (*Session, error) {
	api, err := loadSimAPI()
	if err != nil {
		return nil, err
	}
	if opts.MaxLongSide <= 0 {
		opts.MaxLongSide = 1280
	}

	var displays []DisplayInfo
	var active DisplayInfo
	if opts.OnFrame == nil && opts.HIDPool != nil {
		if cached, ok := opts.HIDPool.CachedDisplay(udid, 2*time.Second); ok {
			active = cached
			displays = []DisplayInfo{cached}
		}
	}
	if active.Width <= 0 || active.Height <= 0 {
		if list, derr := tc.ListDisplays(ctx, udid); derr == nil {
			displays = list
			active, _ = ActiveDisplay(displays)
			if opts.HIDPool != nil && active.Width > 0 && active.Height > 0 {
				opts.HIDPool.UpdateDisplay(udid, active)
			}
		}
	}

	minInterval := 16 * time.Millisecond // 默认上限 60fps，消除 ProMotion 120Hz 冗余复制并保留尾帧合并
	if opts.MaxFPS > 0 {
		minInterval = time.Second / time.Duration(opts.MaxFPS)
	} else if opts.MaxFPS < 0 {
		minInterval = 0
	}

	s := &Session{
		tc:               tc,
		udid:             udid,
		api:              api,
		maxLongSide:      opts.MaxLongSide,
		minFrameInterval: minInterval,
		hidPool:          opts.HIDPool,
		onFrame:          opts.OnFrame,
		onError:          opts.OnError,
		displays:         displays,
		active:           active,
	}

	var openErr error
	api.withPool(func() {
		dev, resolvedUDID, derr := api.findSimDeviceCached(tc.DeveloperDir, udid)
		if derr != nil {
			openErr = derr
			return
		}
		s.simDev = dev
		if resolvedUDID != "" {
			s.udid = resolvedUDID
		}

		if opts.OnFrame == nil {
			return
		}

		qName := append([]byte("posse.iossim.frame"), 0)
		s.queue = api.queueCreate(unsafe.Pointer(&qName[0]), 0)

		ioObj := objc.Send[objc.ID](dev, objc.RegisterName("io"))
		if ioObj == 0 {
			openErr = errors.New("simulator IO interface unavailable")
			return
		}
		ports := objc.Send[objc.ID](ioObj, objc.RegisterName("ioPorts"))
		if ports == 0 {
			openErr = errors.New("simulator IO ports unavailable")
			return
		}
		count := objc.Send[int](ports, objc.RegisterName("count"))
		selAt := objc.RegisterName("objectAtIndex:")
		selPortID := objc.RegisterName("portIdentifier")
		selDesc := objc.RegisterName("descriptor")
		selSurf := objc.RegisterName("framebufferSurface")
		selReg := objc.RegisterName("registerScreenCallbacksWithUUID:callbackQueue:frameCallback:surfacesChangedCallback:propertiesChangedCallback:")

		for i := range count {
			p := objc.Send[objc.ID](ports, selAt, i)
			if p == 0 {
				continue
			}
			pid := goStr(objc.Send[objc.ID](p, selPortID))
			if pid != "com.apple.framebuffer.display" {
				continue
			}
			desc := objc.Send[objc.ID](p, selDesc)
			if desc == 0 {
				continue
			}
			surf := objc.Send[objc.ID](desc, selSurf)
			if surf == 0 {
				continue
			}
			objc.Send[objc.ID](desc, objc.RegisterName("retain"))
			uuid := objc.Send[objc.ID](objc.ID(api.clsUUID), objc.RegisterName("UUID"))
			objc.Send[objc.ID](uuid, objc.RegisterName("retain"))

			portDesc := desc
			frmBlk := objc.NewBlock(func(_ objc.Block) {
				s.handleSurfaceUpdate(portDesc)
			})
			sfcBlk := objc.NewBlock(func(_ objc.Block, _, _ objc.ID) {
				go s.refreshDisplays()
				s.handleSurfaceUpdate(portDesc)
			})
			prpBlk := objc.NewBlock(func(_ objc.Block, _ objc.ID) {
				go s.refreshDisplays()
			})
			objc.Send[uintptr](desc, selReg, uuid, s.queue, frmBlk, sfcBlk, prpBlk)
			s.ports = append(s.ports, registeredPort{
				desc:     desc,
				uuid:     uuid,
				frmBlock: frmBlk,
				sfcBlock: sfcBlk,
				prpBlock: prpBlk,
			})
		}
		if len(s.ports) == 0 {
			openErr = errors.New("no active simulator framebuffer display port found")
			return
		}
	})

	if openErr != nil {
		s.Close()
		return nil, openErr
	}

	// 有帧模式下立即拉取一帧初始画面，确保打开停靠栏 100ms 内可见。
	if opts.OnFrame != nil {
		s.captureInitialFrame()
	}
	return s, nil
}

func (s *Session) captureInitialFrame() {
	s.mu.Lock()
	ports := append([]registeredPort(nil), s.ports...)
	active := s.active
	s.mu.Unlock()
	if len(ports) == 0 {
		return
	}
	// 优先选与 activeDisplay 尺寸匹配的端口
	chosen := ports[0].desc
	if active.Width > 0 && active.Height > 0 {
		s.api.withPool(func() {
			selSurf := objc.RegisterName("framebufferSurface")
			for _, rp := range ports {
				surf := objc.Send[objc.ID](rp.desc, selSurf)
				if surf == 0 {
					continue
				}
				w := int(s.api.surfWidth(uintptr(surf)))
				h := int(s.api.surfHeight(uintptr(surf)))
				if (w == active.Width && h == active.Height) || (w == active.Height && h == active.Width) {
					chosen = rp.desc
					break
				}
			}
		})
	}
	s.handleSurfaceUpdate(chosen)
}

func (s *Session) refreshDisplays() {
	if s.closedAtomic.Load() {
		return
	}
	if !s.refreshingDisplays.CompareAndSwap(false, true) {
		s.refreshPending.Store(true)
		return
	}
	defer s.refreshingDisplays.Store(false)
	for !s.closedAtomic.Load() {
		s.refreshPending.Store(false)
		s.refreshDisplaysOnce()
		if !s.refreshPending.Swap(false) {
			break
		}
	}
}

func (s *Session) refreshDisplaysOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	list, err := s.tc.ListDisplays(ctx, s.udid)
	if err != nil || len(list) == 0 {
		return
	}
	act, ok := ActiveDisplay(list)
	changed := false
	s.mu.Lock()
	s.displays = list
	if ok {
		if s.active.DisplayID != act.DisplayID ||
			s.active.Orientation != act.Orientation ||
			s.active.DeviceOrientation != act.DeviceOrientation ||
			s.active.Width != act.Width ||
			s.active.Height != act.Height {
			changed = true
		}
		s.active = act
		if s.hidPool != nil && act.Width > 0 && act.Height > 0 {
			s.hidPool.UpdateDisplay(s.udid, act)
		}
	}
	s.mu.Unlock()
	if changed && !s.closedAtomic.Load() && s.onFrame != nil {
		s.captureInitialFrame()
	}
}

func (s *Session) handleSurfaceUpdate(desc objc.ID) {
	if s.closedAtomic.Load() || desc == 0 {
		return
	}
	nowNs := time.Now().UnixNano()
	// 始终先刷新实时帧时间戳，保证 Auto-Settle 视觉静默检测不受预览节流影响。
	s.lastFrameNs.Store(nowNs)

	if s.minFrameInterval > 0 {
		if prev := s.lastDeliveredNs.Load(); prev > 0 {
			elapsed := time.Duration(nowNs - prev)
			if elapsed < s.minFrameInterval {
				s.schedulePendingSurfaceFrame(desc, s.minFrameInterval-elapsed)
				return
			}
		}
		// 直通投递前清理已排队的尾帧 timer，避免 timer 与当前帧在极短时间内连续双发。
		s.cancelPendingSurfaceFrame()
	}
	s.deliverSurfaceDesc(desc)
}

func (s *Session) cancelPendingSurfaceFrame() {
	var oldDesc objc.ID
	s.mu.Lock()
	if s.pendingTimer != nil {
		s.pendingTimer.Stop()
		s.pendingTimer = nil
	}
	oldDesc = s.pendingDesc
	s.pendingDesc = 0
	s.mu.Unlock()
	if oldDesc != 0 {
		s.api.withPool(func() {
			objc.Send[uintptr](oldDesc, objc.RegisterName("release"))
		})
	}
}

func (s *Session) schedulePendingSurfaceFrame(desc objc.ID, delay time.Duration) {
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	var oldDesc objc.ID
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	oldDesc = s.pendingDesc
	objc.Send[objc.ID](desc, objc.RegisterName("retain"))
	s.pendingDesc = desc
	if s.pendingTimer == nil {
		s.pendingTimer = time.AfterFunc(delay, func() {
			s.flushPendingSurfaceFrame()
		})
	}
	s.mu.Unlock()
	if oldDesc != 0 {
		s.api.withPool(func() {
			objc.Send[uintptr](oldDesc, objc.RegisterName("release"))
		})
	}
}

func (s *Session) flushPendingSurfaceFrame() {
	s.mu.Lock()
	s.pendingTimer = nil
	desc := s.pendingDesc
	s.pendingDesc = 0
	closed := s.closed
	s.mu.Unlock()
	if desc == 0 {
		return
	}
	defer s.api.withPool(func() {
		objc.Send[uintptr](desc, objc.RegisterName("release"))
	})
	if closed || s.closedAtomic.Load() {
		return
	}
	if s.minFrameInterval > 0 {
		if prev := s.lastDeliveredNs.Load(); prev > 0 {
			elapsed := time.Duration(time.Now().UnixNano() - prev)
			if elapsed < s.minFrameInterval {
				s.schedulePendingSurfaceFrame(desc, s.minFrameInterval-elapsed)
				return
			}
		}
	}
	s.deliverSurfaceDesc(desc)
}

func (s *Session) deliverSurfaceDesc(desc objc.ID) {
	s.deliverMu.Lock()
	defer s.deliverMu.Unlock()
	if s.closedAtomic.Load() || desc == 0 {
		return
	}
	s.lastDeliveredNs.Store(time.Now().UnixNano())
	var (
		frame         *image.RGBA
		disp          DisplayInfo
		triggerRefrsh bool
	)
	s.api.withPool(func() {
		surfID := objc.Send[objc.ID](desc, objc.RegisterName("framebufferSurface"))
		if surfID == 0 {
			return
		}
		surf := uintptr(surfID)
		w := int(s.api.surfWidth(surf))
		h := int(s.api.surfHeight(surf))
		if w <= 0 || h <= 0 {
			return
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		// 多屏设备过滤非活跃息屏；若另一块屏产生帧变化，异步刷新一次 displays 确认是否切屏。
		act := s.active
		matched := s.matchDisplayLocked(w, h)
		if act.Width > 0 && act.Height > 0 && matched.DisplayID != 0 && act.DisplayID != 0 && matched.DisplayID != act.DisplayID {
			s.mu.Unlock()
			triggerRefrsh = true
			return
		}
		if matched.DisplayID != 0 {
			disp = matched
		} else {
			scale := act.Scale
			if scale <= 0 {
				scale = 3
			}
			disp = DisplayInfo{
				DisplayID:         act.DisplayID,
				Width:             w,
				Height:            h,
				Scale:             scale,
				Primary:           act.Primary,
				Active:            true,
				Orientation:       act.Orientation,
				DeviceOrientation: act.DeviceOrientation,
			}
		}

		dstW, dstH := scaleDims(w, h, s.maxLongSide)
		renderOrient := disp.RenderOrientation()
		perm := [4]byte{2, 1, 0, 3} // BGRA -> RGBA

		if dstW == w && dstH == h {
			// 1:1 直通快速路径：跳过 vScale 与 scaledBuf 中转，直接从 IOSurface 转置至 RGBA 后立刻释放 GPU 锁。
			rgba := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
			copied := false
			if s.api.surfLock(surf, 1 /*kIOSurfaceLockReadOnly*/, nil) == 0 {
				base := s.api.surfBase(surf)
				bpr := s.api.surfBPR(surf)
				if base != nil {
					src := vImageBuffer{data: base, height: uintptr(h), width: uintptr(w), rowBytes: bpr}
					dst := vImageBuffer{data: unsafe.Pointer(&rgba.Pix[0]), height: uintptr(dstH), width: uintptr(dstW), rowBytes: uintptr(rgba.Stride)}
					s.api.vPermute(&src, &dst, &perm, 0)
					copied = true
				}
				s.api.surfUnlock(surf, 1, nil)
			}
			if copied {
				frame = s.applyOrientationLocked(rgba, renderOrient)
			}
		} else {
			// 缩放路径：仅在 vScale 拷出到 scaledBuf 期间持有 IOSurface 读锁，立刻解锁后再执行堆分配、BGRA->RGBA 与旋转。
			need := dstW * dstH * 4
			if len(s.scaledBuf) < need {
				s.scaledBuf = make([]byte, need)
			}
			scaled := false
			if s.api.surfLock(surf, 1 /*kIOSurfaceLockReadOnly*/, nil) == 0 {
				base := s.api.surfBase(surf)
				bpr := s.api.surfBPR(surf)
				if base != nil {
					src := vImageBuffer{data: base, height: uintptr(h), width: uintptr(w), rowBytes: bpr}
					mid := vImageBuffer{data: unsafe.Pointer(&s.scaledBuf[0]), height: uintptr(dstH), width: uintptr(dstW), rowBytes: uintptr(dstW * 4)}
					s.api.vScale(&src, &mid, nil, 0)
					scaled = true
				}
				s.api.surfUnlock(surf, 1, nil)
			}
			if scaled {
				rgba := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
				mid := vImageBuffer{data: unsafe.Pointer(&s.scaledBuf[0]), height: uintptr(dstH), width: uintptr(dstW), rowBytes: uintptr(dstW * 4)}
				dst := vImageBuffer{data: unsafe.Pointer(&rgba.Pix[0]), height: uintptr(dstH), width: uintptr(dstW), rowBytes: uintptr(rgba.Stride)}
				s.api.vPermute(&mid, &dst, &perm, 0)
				frame = s.applyOrientationLocked(rgba, renderOrient)
			}
		}

		if frame != nil {
			s.lastFrame = frame
			if s.active.Width == 0 {
				s.active = disp
			}
		}
		s.mu.Unlock()
	})

	if triggerRefrsh {
		go s.refreshDisplays()
		return
	}
	if frame != nil && s.onFrame != nil && !s.closedAtomic.Load() {
		s.onFrame(frame, disp)
	}
}

func (s *Session) matchDisplayLocked(w, h int) DisplayInfo {
	for _, d := range s.displays {
		if (d.Width == w && d.Height == h) || (d.Width == h && d.Height == w) {
			return d
		}
	}
	return DisplayInfo{}
}

func (s *Session) applyOrientationLocked(src *image.RGBA, orientation string) *image.RGBA {
	var rotConst uint8
	var outW, outH int
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	switch strings.ToLower(strings.TrimSpace(orientation)) {
	case "rot90":
		rotConst = 3 // vImage 顺时针 90°
		outW, outH = sh, sw
	case "rot180":
		rotConst = 2 // 180°
		outW, outH = sw, sh
	case "rot270":
		rotConst = 1 // 逆时针 90°
		outW, outH = sh, sw
	default:
		return src
	}
	out := image.NewRGBA(image.Rect(0, 0, outW, outH))
	srcBuf := vImageBuffer{data: unsafe.Pointer(&src.Pix[0]), height: uintptr(sh), width: uintptr(sw), rowBytes: uintptr(src.Stride)}
	dstBuf := vImageBuffer{data: unsafe.Pointer(&out.Pix[0]), height: uintptr(outH), width: uintptr(outW), rowBytes: uintptr(out.Stride)}
	bg := [4]byte{0, 0, 0, 255}
	s.api.vRotate(&srcBuf, &dstBuf, rotConst, &bg, 0)
	return out
}

// ActiveDisplayInfo 返回当前会话追踪的活跃屏幕信息。
func (s *Session) ActiveDisplayInfo() DisplayInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// Displays 返回当前会话追踪到的所有屏幕（用于识别折叠双屏模拟器）。
func (s *Session) Displays() []DisplayInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]DisplayInfo(nil), s.displays...)
}

// RefreshDisplays 主动同步一次屏幕列表与方向（旋转或切屏后调用，立即刷新旋转帧）。
func (s *Session) RefreshDisplays() {
	s.refreshDisplays()
}

// ensureHIDSender 按需懒加载当前会话的 HID 发送器（优先复用 HIDPool 租约）。
// 若当前连接已失效，触发重连并在单次调用内返回可用发送器；不持 Session.mu 执行任何 IO。
func (s *Session) ensureHIDSender(ctx context.Context, disp DisplayInfo) (hidSender, *digitizerArbiter, error) {
	if s.closedAtomic.Load() {
		return nil, nil, errors.New("simulator session is closed")
	}
	s.hidMu.Lock()
	if s.hidPool != nil {
		if s.hidLease != nil {
			if s.hidLease.Valid() {
				sender := s.hidLease.SenderForDisplay(disp)
				if sender != nil && sender.Healthy() {
					arb := s.hidLease.Arbiter()
					s.hidMu.Unlock()
					return sender, arb, nil
				}
			}
			old := s.hidLease
			s.hidLease = nil
			s.hidMu.Unlock()
			old.Release()
		} else {
			s.hidMu.Unlock()
		}
		lease, err := s.hidPool.Acquire(ctx, s.tc, s.udid)
		if err != nil {
			return nil, nil, err
		}
		s.hidMu.Lock()
		if s.closedAtomic.Load() {
			s.hidMu.Unlock()
			lease.Release()
			return nil, nil, errors.New("simulator session is closed")
		}
		if s.hidLease != nil {
			old := s.hidLease
			s.hidLease = lease
			s.hidStatus = lease.Status()
			sender := lease.SenderForDisplay(disp)
			arb := lease.Arbiter()
			s.hidMu.Unlock()
			old.Release()
			return sender, arb, nil
		}
		s.hidLease = lease
		s.hidStatus = lease.Status()
		sender := lease.SenderForDisplay(disp)
		arb := lease.Arbiter()
		s.hidMu.Unlock()
		return sender, arb, nil
	}

	// 无外部 HIDPool 时，会话自持有连接（保持独立调用方兼容）。
	if s.ownedPrimary != nil && s.ownedPrimary.Healthy() {
		sender := s.ownedPrimary
		needLazyLegacy := disp.DisplayID > 0 && !disp.Primary && sender.Kind() == HIDTransportDTUHID && s.ownedLegacy == nil
		if disp.DisplayID > 0 && !disp.Primary && sender.Kind() == HIDTransportDTUHID && s.ownedLegacy != nil {
			sender = s.ownedLegacy
		}
		s.hidMu.Unlock()
		if needLazyLegacy {
			if leg, lerr := openLegacyIndigoForDevice(s.tc, s.udid); lerr == nil && leg != nil {
				s.hidMu.Lock()
				if s.closedAtomic.Load() {
					s.hidMu.Unlock()
					_ = leg.Close()
					return nil, nil, errors.New("simulator session is closed")
				}
				if s.ownedLegacy == nil {
					s.ownedLegacy = leg
				} else {
					_ = leg.Close()
				}
				sender = s.ownedLegacy
				s.hidMu.Unlock()
			}
		}
		return sender, nil, nil
	}
	oldP, oldL := s.ownedPrimary, s.ownedLegacy
	s.ownedPrimary, s.ownedLegacy = nil, nil
	s.hidMu.Unlock()
	closeSenders(oldP, oldL)

	primary, legacy, st, err := openHIDTransport(ctx, s.tc, s.udid, EffectiveHIDTransportMode(HIDModeAuto))
	if err != nil {
		return nil, nil, err
	}
	if disp.DisplayID > 0 && !disp.Primary && primary.Kind() == HIDTransportDTUHID && legacy == nil {
		legacy, _ = openLegacyIndigoForDevice(s.tc, s.udid)
	}
	s.hidMu.Lock()
	if s.closedAtomic.Load() {
		s.hidMu.Unlock()
		closeSenders(primary, legacy)
		return nil, nil, errors.New("simulator session is closed")
	}
	s.ownedPrimary = primary
	s.ownedLegacy = legacy
	s.hidStatus = st
	sender := primary
	if disp.DisplayID > 0 && !disp.Primary && sender.Kind() == HIDTransportDTUHID && legacy != nil {
		sender = legacy
	}
	s.hidMu.Unlock()
	return sender, nil, nil
}

// HIDTransportKind 返回当前会话活跃的 HID 通道类型（"dtuhid" / "indigo" / ""）。
func (s *Session) HIDTransportKind() HIDTransportKind {
	s.hidMu.Lock()
	defer s.hidMu.Unlock()
	if s.hidLease != nil {
		return s.hidLease.Kind()
	}
	if s.ownedPrimary != nil {
		return s.ownedPrimary.Kind()
	}
	if s.hidPool != nil {
		return s.hidPool.Status(s.udid).Transport
	}
	return HIDTransportNone
}

// HIDStatus 返回当前会话对应的 HID 通道诊断信息。
func (s *Session) HIDStatus() HIDStatus {
	s.hidMu.Lock()
	st := s.hidStatus
	pool := s.hidPool
	s.hidMu.Unlock()
	if pool != nil {
		if ps := pool.Status(s.udid); ps.Transport != "" || ps.LastError != "" || ps.FallbackReason != "" {
			return ps
		}
	}
	return st
}

func (s *Session) currentArbiter() *digitizerArbiter {
	s.hidMu.Lock()
	lease := s.hidLease
	s.hidMu.Unlock()
	if lease == nil {
		return nil
	}
	return lease.Arbiter()
}

// ScrollAt 将画布滚轮/触控板滚动事件经 ScrollAggregator 转换为平滑的连续触摸流。
func (s *Session) ScrollAt(in ScrollInput) {
	if s.closedAtomic.Load() || s.closing.Load() {
		return
	}
	// 在 ScrollAggregator 锁外预热 HID 租约，避免首次滚动建连阻塞 PreemptScroll。
	_, _, _ = s.ensureHIDSender(context.Background(), s.ActiveDisplayInfo())
	s.hidMu.Lock()
	agg := s.scrollAgg
	if agg == nil {
		agg = NewScrollAggregator(func(action TouchAction, x, y, w, h int) error {
			return s.touchOwned(action, ownerScroll, s.scrollEpoch.Load(), x, y, -1, -1, w, h, true)
		}, func() float64 {
			d := s.ActiveDisplayInfo()
			logShort := min(d.LogicalWidth(), d.LogicalHeight())
			s.mu.Lock()
			lf := s.lastFrame
			s.mu.Unlock()
			if logShort > 0 && lf != nil {
				b := lf.Bounds()
				viewShort := float64(min(b.Dx(), b.Dy()))
				if viewShort > 0 {
					return viewShort / logShort
				}
			}
			return 0
		})
		agg.SetLifecycleHooks(func() bool {
			_, arb, err := s.ensureHIDSender(context.Background(), s.ActiveDisplayInfo())
			if err != nil {
				return false
			}
			if arb == nil {
				return true
			}
			ep, _, ok := arb.Claim(context.Background(), ownerScroll, 0)
			if !ok {
				return false
			}
			s.scrollEpoch.Store(ep)
			return true
		}, func() {
			if arb := s.currentArbiter(); arb != nil {
				arb.ReleaseEpoch(ownerScroll, s.scrollEpoch.Swap(0))
			}
		})
		s.scrollAgg = agg
	}
	s.hidMu.Unlock()
	agg.Handle(in)
}

// PreemptScroll 立即安全终止正在进行的滚轮触摸流（人工手指按下、CLI 抢占或关闭前调用）。
func (s *Session) PreemptScroll() {
	s.hidMu.Lock()
	agg := s.scrollAgg
	s.hidMu.Unlock()
	if agg != nil {
		agg.Preempt()
	}
	if arb := s.currentArbiter(); arb != nil {
		arb.ReleaseEpoch(ownerScroll, s.scrollEpoch.Swap(0))
	}
}

// HandlePointerTouch 处理来自宿主画布的带 PointerID 触摸输入（自动合并双指捏合与仲裁）。
func (s *Session) HandlePointerTouch(pointerID int, action TouchAction, x, y, w, h int) error {
	if s.closedAtomic.Load() || s.closing.Load() {
		return errors.New("simulator session is closed")
	}
	if action == TouchDown {
		s.PreemptScroll()
	}
	// 先确保 HID 租约就绪，保证首个画布手势就纳入 digitizerArbiter 仲裁。
	_, arb, err := s.ensureHIDSender(context.Background(), s.ActiveDisplayInfo())
	if err != nil {
		return err
	}
	if arb != nil && action == TouchDown {
		ep, _, _ := arb.Claim(context.Background(), ownerCanvas, 0)
		s.canvasEpoch.Store(ep)
	}
	err = s.pointerMerger.Handle(pointerID, action, x, y, w, h, PointerTouchSink{
		Touch: func(act TouchAction, tx, ty, tw, th int) error {
			return s.touchOwned(act, ownerCanvas, s.canvasEpoch.Load(), tx, ty, -1, -1, tw, th, true)
		},
		TouchTwo: func(act TouchAction, x1, y1, x2, y2, tw, th int) error {
			return s.touchOwned(act, ownerCanvas, s.canvasEpoch.Load(), x1, y1, x2, y2, tw, th, true)
		},
	})
	if err != nil && action == TouchDown {
		s.pointerMerger.Reset()
		if arb != nil {
			arb.ReleaseEpoch(ownerCanvas, s.canvasEpoch.Swap(0))
		}
		return err
	}
	if action == TouchUp && !s.pointerMerger.Active() && arb != nil {
		arb.ReleaseEpoch(ownerCanvas, s.canvasEpoch.Swap(0))
	}
	return err
}

// Scroll 兼容保留旧签名，转发到 ScrollAt。
func (s *Session) Scroll(dx, dy float64) error {
	s.mu.Lock()
	lf := s.lastFrame
	s.mu.Unlock()
	w, h := 390, 844
	if lf != nil {
		b := lf.Bounds()
		if b.Dx() > 0 && b.Dy() > 0 {
			w, h = b.Dx(), b.Dy()
		}
	}
	s.ScrollAt(ScrollInput{
		X:      w / 2,
		Y:      h / 2,
		Width:  w,
		Height: h,
		DeltaX: dx,
		DeltaY: dy,
	})
	return nil
}

// LastFrame 返回最新解码/缩放后的 RGBA 帧。
func (s *Session) LastFrame() *image.RGBA {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastFrame
}

// Touch 发送单指触摸事件（坐标为投屏渲染画面 [0..w, 0..h] 空间，按 RenderOrientation 换算回物理坐标）。
func (s *Session) Touch(action TouchAction, x, y, w, h int) error {
	return s.touchOwned(action, ownerCanvas, 0, x, y, -1, -1, w, h, true)
}

// TouchUI 发送来自无障碍 UI 树坐标空间（disp.Orientation）的单指触摸事件，供 CLI tap/swipe/fill 使用。
func (s *Session) TouchUI(action TouchAction, x, y, w, h int) error {
	return s.touchOwned(action, ownerCLI, 0, x, y, -1, -1, w, h, false)
}

// TouchTwo 发送单指或双指触摸事件（当 x2>=0 && y2>=0 时为双指，用于捏合缩放）。
func (s *Session) TouchTwo(action TouchAction, x1, y1, x2, y2, w, h int) error {
	return s.touchOwned(action, ownerCanvas, 0, x1, y1, x2, y2, w, h, true)
}

func (s *Session) touchOwned(action TouchAction, owner digitizerOwner, epoch uint64, x1, y1, x2, y2, w, h int, useRenderOrient bool) error {
	if s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	if w <= 0 || h <= 0 {
		return errors.New("invalid touch viewport size")
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("simulator session is closed")
	}
	disp := s.active
	s.mu.Unlock()

	sender, arb, err := s.ensureHIDSender(context.Background(), disp)
	if err != nil {
		return err
	}
	if arb != nil {
		switch owner {
		case ownerCLI:
			switch action {
			case TouchDown:
				ep, prev, ok := arb.Claim(context.Background(), ownerCLI, 500*time.Millisecond)
				if !ok {
					return errors.New("simulator touch is currently held by user interaction")
				}
				if prev == ownerScroll {
					// CLI 优先级高于滚轮：先停止滚轮聚合器，避免其继续发帧。
					s.PreemptScroll()
				}
				s.cliEpoch.Store(ep)
			case TouchMove:
				if !arb.Owns(ownerCLI, s.cliEpoch.Load()) {
					return nil
				}
			case TouchUp:
				ep := s.cliEpoch.Swap(0)
				if !arb.Owns(ownerCLI, ep) {
					return nil
				}
				defer arb.ReleaseEpoch(ownerCLI, ep)
			}
		case ownerScroll, ownerCanvas:
			if epoch != 0 && !arb.Owns(owner, epoch) {
				return nil
			}
		}
	}

	logW, logH := disp.LogicalWidth(), disp.LogicalHeight()
	if logW <= 0 || logH <= 0 {
		logW, logH = float64(w), float64(h)
	}
	orient := disp.Orientation
	if useRenderOrient {
		orient = disp.RenderOrientation()
	}
	p0 := mapTouchPoint(x1, y1, w, h, logW, logH, orient)
	n1 := NormPoint{X: clampNorm(p0.X / logW), Y: clampNorm(p0.Y / logH)}
	var n2Ptr *NormPoint
	if x2 >= 0 && y2 >= 0 {
		p1 := mapTouchPoint(x2, y2, w, h, logW, logH, orient)
		n2 := NormPoint{X: clampNorm(p1.X / logW), Y: clampNorm(p1.Y / logH)}
		n2Ptr = &n2
	}
	return sender.Touch(action, owner, n1, n2Ptr, disp)
}

// Button 发送物理按键事件（home / lock / siri / side / volumeUp / volumeDown）。
func (s *Session) Button(kind ButtonKind) error {
	return s.sendButtonPresses(kind, 1)
}

// AppSwitcher 唤出模拟器多任务切换器（双按 Home 键，在全面屏与 Home 键机型、竖屏与横屏下均可触发）。
func (s *Session) AppSwitcher() error {
	return s.sendButtonPresses(ButtonHome, 2)
}

func (s *Session) sendButtonPresses(kind ButtonKind, count int) error {
	if s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	// 硬件按键（电源/音量/Home）属于整机级 HID 输入，固定走主 DTUHID 通道，
	// 避免折叠屏内屏活跃时误切到仅用于多屏触控的 Legacy Indigo 导致音量/锁屏失效。
	sender, _, err := s.ensureHIDSender(context.Background(), DisplayInfo{Primary: true})
	if err != nil {
		return err
	}
	return sender.Button(context.Background(), kind, count)
}

// Key 发送单次 USB HID 键盘按键（down 后延迟抬起）。
func (s *Session) Key(usage uint32) error {
	return s.KeyChord(nil, usage)
}

// KeyChord 发送组合键（如 Cmd+V）。
func (s *Session) KeyChord(mods []uint32, usage uint32) error {
	if s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	disp := s.ActiveDisplayInfo()
	sender, _, err := s.ensureHIDSender(context.Background(), disp)
	if err != nil {
		return err
	}
	return sender.KeyChord(context.Background(), mods, usage)
}

// CopyPasteboard 将 UTF-8 文本写入模拟器剪贴板，不触发粘贴按键。
func (s *Session) CopyPasteboard(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	return s.tc.CopyPasteboard(ctx, s.udid, text)
}

// TrySetFocusedAXValue 尝试通过无障碍接口直接写入当前聚焦输入框并精确读回校验。
func (s *Session) TrySetFocusedAXValue(text string) bool {
	return s.trySetFocusedAXValue(text)
}

// PasteText 在当前光标处粘贴任意 UTF-8 文本（含中文）：写入模拟器剪贴板后发送 ⌘V，不覆盖已有文本。
func (s *Session) PasteText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	if err := s.tc.CopyPasteboard(ctx, s.udid, text); err != nil {
		return err
	}
	// LeftGUI (0xE3) + V (0x19)
	return s.KeyChord([]uint32{0xE3}, 0x19)
}

// ReplaceFocusedText 整框替换当前已聚焦输入框的内容（供 --clear 场景使用）：
// 优先经 AX 直接替换（仅作用于 isAccessibilityFocused 为真的输入框并精确校验），失败回退全选删除 + 粘贴。
func (s *Session) ReplaceFocusedText(ctx context.Context, text string) error {
	if text != "" && s.trySetFocusedAXValue(text) {
		return nil
	}
	_ = s.KeyChord([]uint32{0xE3}, 0x04) // Cmd+A
	time.Sleep(45 * time.Millisecond)
	_ = s.Key(0x2A) // Backspace
	time.Sleep(45 * time.Millisecond)
	if text == "" {
		return nil
	}
	return s.PasteText(ctx, text)
}

// Observe 通过 AXPTranslator 抓取当前活跃屏幕的完整无障碍 UI 树。
func (s *Session) Observe(ctx context.Context) (*deviceui.Observation, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.closedAtomic.Load() {
		return nil, errors.New("simulator session is closed")
	}
	if s.api.clsAXPTrans == 0 || axBridgeInst == 0 {
		return nil, errors.New("AccessibilityPlatformTranslation unavailable")
	}

	s.mu.Lock()
	disp := s.active
	s.mu.Unlock()
	if disp.Width <= 0 || disp.Height <= 0 {
		s.refreshDisplays()
		s.mu.Lock()
		disp = s.active
		s.mu.Unlock()
	}
	scale := disp.Scale
	if scale <= 0 {
		scale = 3
	}
	physW, physH := disp.OrientedWidth(), disp.OrientedHeight()

	var (
		rawNodes   []RawAXNode
		foreground string
		obsErr     error
	)
	if err := s.withAXTranslator(func(tr, tokenObj objc.ID) {
		appElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
		if appElem == 0 {
			obsErr = errors.New("no foreground accessibility application found")
			return
		}

		// 若尚未获取到物理尺寸，或前台 App 已自动横竖屏切换（与缓存朝向轴向相反），以真实 appRect 校核并淘汰旧显示器缓存。
		appRect := objc.Send[cgRect](appElem, objc.RegisterName("accessibilityFrame"))
		if appRect.W > 0 && appRect.H > 0 {
			axisMismatch := physW > 0 && physH > 0 && (appRect.W > appRect.H) != (physW > physH)
			if physW <= 0 || axisMismatch {
				physW = int(math.Round(appRect.W * scale))
				physH = int(math.Round(appRect.H * scale))
				if axisMismatch && s.hidPool != nil && s.udid != "" {
					s.hidPool.InvalidateDisplay(s.udid)
				}
			}
		}
		foreground = goStr(objc.Send[objc.ID](appElem, objc.RegisterName("accessibilityLabel")))
		rawNodes = walkAXTree(appElem, 20, 450)
	}); err != nil {
		return nil, err
	}
	if obsErr != nil {
		return nil, obsErr
	}
	return BuildObservation(rawNodes, physW, physH, scale, foreground, "axp-translator"), nil
}

// ObserveHeadless 在未开启画面流时一次性读取模拟器无障碍 UI 树（供无头 CLI 只读调用）。
func ObserveHeadless(ctx context.Context, tc Toolchain, udid string) (*deviceui.Observation, error) {
	return ObserveHeadlessWithPool(ctx, tc, udid, nil)
}

// ObserveHeadlessWithPool 复用 HIDPool 显示器缓存与 SimDevice 句柄缓存执行无头 AX 采集，
// 避免每次 CLI observe 派生 simctl 子进程与重建 SimServiceContext（单次耗时由 ~1s 降至 ~45ms）。
func ObserveHeadlessWithPool(ctx context.Context, tc Toolchain, udid string, pool *HIDPool) (*deviceui.Observation, error) {
	api, err := loadSimAPI()
	if err != nil {
		return nil, err
	}
	// 先解析并校验 Booted SimDevice（兼顾 udid == "" 与未启动场景，避免无效派生 simctl/devicectl）。
	var simDev objc.ID
	var resolvedUDID string
	var findErr error
	api.withPool(func() {
		simDev, resolvedUDID, findErr = api.findSimDeviceCached(tc.DeveloperDir, udid)
	})
	if findErr != nil {
		return nil, findErr
	}
	defer api.withPool(func() {
		if simDev != 0 {
			objc.Send[uintptr](simDev, objc.RegisterName("release"))
		}
	})
	if resolvedUDID == "" {
		resolvedUDID = strings.ToUpper(strings.TrimSpace(udid))
	}

	var (
		displays  []DisplayInfo
		disp      DisplayInfo
		fromCache bool
	)
	if pool != nil && resolvedUDID != "" {
		if cached, ok := pool.CachedDisplay(resolvedUDID, 5*time.Second); ok {
			disp = cached
			displays = []DisplayInfo{cached}
			fromCache = true
		}
	}
	if !fromCache {
		displays, _ = tc.ListDisplays(ctx, resolvedUDID)
		disp, _ = ActiveDisplay(displays)
		// 仅在真正拉取过 ListDisplays 后写入缓存，禁止命中缓存时滑动续期导致 5s TTL 永不过期。
		if pool != nil && disp.Width > 0 && disp.Height > 0 && resolvedUDID != "" {
			pool.UpdateDisplay(resolvedUDID, disp)
		}
	}
	tmp := &Session{tc: tc, udid: resolvedUDID, api: api, hidPool: pool, simDev: simDev, displays: displays, active: disp}
	return tmp.Observe(ctx)
}

func (s *Session) resolveForegroundAXElement(tr objc.ID, disp DisplayInfo, tokenObj objc.ID) objc.ID {
	selHit := objc.RegisterName("objectAtPoint:displayId:bridgeDelegateToken:")
	selFront := objc.RegisterName("frontmostApplicationWithDisplayId:bridgeDelegateToken:")
	selMac := objc.RegisterName("macPlatformElementFromTranslation:")
	selPid := objc.RegisterName("pid")
	selFrame := objc.RegisterName("accessibilityFrame")

	// 1. 优先用活跃屏中心命中测试找真实前台 PID，避免 Duo 切屏后 frontmostApplication 返回陈旧 PID。
	if disp.Width > 0 && disp.Height > 0 {
		center := cgPoint{X: disp.OrientedLogicalWidth() * 0.5, Y: disp.OrientedLogicalHeight() * 0.5}
		if hit := objc.Send[objc.ID](tr, selHit, center, disp.DisplayID, tokenObj); hit != 0 {
			if pid := objc.Send[int32](hit, selPid); pid > 0 {
				if appTrans := translationAppObjectForPID(tr, pid, tokenObj); appTrans != 0 {
					if elem := objc.Send[objc.ID](tr, selMac, appTrans); elem != 0 {
						f := objc.Send[cgRect](elem, selFrame)
						if f.W > 0 && f.H > 0 {
							return elem
						}
					}
				}
			}
		}
	}

	// 2. 回退 frontmostApplicationWithDisplayId
	for _, did := range []uint32{disp.DisplayID, 0} {
		if appTrans := objc.Send[objc.ID](tr, selFront, did, tokenObj); appTrans != 0 {
			stampAXTranslationToken(appTrans, tokenObj)
			if elem := objc.Send[objc.ID](tr, selMac, appTrans); elem != 0 {
				f := objc.Send[cgRect](elem, selFrame)
				if f.W > 0 && f.H > 0 {
					return elem
				}
			}
		}
	}
	return 0
}

func (s *Session) trySetFocusedAXValue(text string) bool {
	if text == "" {
		return false
	}
	var ok bool
	_ = s.withAXTranslator(func(tr, tokenObj objc.ID) {
		s.mu.Lock()
		disp := s.active
		s.mu.Unlock()
		appElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
		if appElem == 0 {
			return
		}
		// 仅匹配当前明确聚焦（isAccessibilityFocused）的输入框，绝不误改未聚焦的字段。
		selResp := objc.RegisterName("respondsToSelector:")
		selRole := objc.RegisterName("accessibilityRole")
		selFocused := objc.RegisterName("isAccessibilityFocused")
		selSetVal := objc.RegisterName("setAccessibilityValue:")
		selChildren := objc.RegisterName("accessibilityChildren")
		selCount := objc.RegisterName("count")
		selAt := objc.RegisterName("objectAtIndex:")

		var candidate objc.ID
		queue := []objc.ID{appElem}
		for len(queue) > 0 && len(queue) < 250 {
			e := queue[0]
			queue = queue[1:]
			role := ""
			if objc.Send[bool](e, selResp, selRole) {
				role = goStr(objc.Send[objc.ID](e, selRole))
			}
			if role == "AXTextField" || role == "AXTextArea" || role == "AXSearchField" {
				if objc.Send[bool](e, selResp, selFocused) && objc.Send[bool](e, selFocused) {
					candidate = e
					break
				}
			}
			if objc.Send[bool](e, selResp, selChildren) {
				ch := objc.Send[objc.ID](e, selChildren)
				if ch != 0 {
					n := objc.Send[int](ch, selCount)
					for i := range n {
						if c := objc.Send[objc.ID](ch, selAt, i); c != 0 {
							queue = append(queue, c)
						}
					}
				}
			}
		}
		if candidate != 0 && objc.Send[bool](candidate, selResp, selSetVal) {
			objc.Send[uintptr](candidate, selSetVal, s.api.nsString(text))
			// 读回精确校验是否完整写入，避免旧文本子串误判成功。
			selVal := objc.RegisterName("accessibilityValue")
			if objc.Send[bool](candidate, selResp, selVal) {
				v := objc.Send[objc.ID](candidate, selVal)
				if v != 0 && objc.Send[bool](v, objc.RegisterName("isKindOfClass:"), objc.ID(s.api.clsString)) {
					if goStr(v) == text {
						ok = true
					}
				}
			}
		}
	})
	return ok
}

func walkAXTree(root objc.ID, maxDepth, maxNodes int) []RawAXNode {
	selResp := objc.RegisterName("respondsToSelector:")
	selRole := objc.RegisterName("accessibilityRole")
	selSubrole := objc.RegisterName("accessibilitySubrole")
	selLabel := objc.RegisterName("accessibilityLabel")
	selTitle := objc.RegisterName("accessibilityTitle")
	selIdent := objc.RegisterName("accessibilityIdentifier")
	selVal := objc.RegisterName("accessibilityValue")
	selFrame := objc.RegisterName("accessibilityFrame")
	selHidden := objc.RegisterName("isAccessibilityHidden")
	selEnabled := objc.RegisterName("isAccessibilityEnabled")
	selFocused := objc.RegisterName("isAccessibilityFocused")
	selSelected := objc.RegisterName("isAccessibilitySelected")
	selChildren := objc.RegisterName("accessibilityChildren")
	selCount := objc.RegisterName("count")
	selAt := objc.RegisterName("objectAtIndex:")
	clsStr := objc.ID(objc.GetClass("NSString"))
	selIsKind := objc.RegisterName("isKindOfClass:")

	out := make([]RawAXNode, 0, 64)
	var visit func(e objc.ID, depth int)
	visit = func(e objc.ID, depth int) {
		if e == 0 || depth > maxDepth || len(out) >= maxNodes {
			return
		}
		if objc.Send[bool](e, selResp, selHidden) && objc.Send[bool](e, selHidden) {
			return
		}
		var n RawAXNode
		n.Enabled = true
		if objc.Send[bool](e, selResp, selRole) {
			n.Role = goStr(objc.Send[objc.ID](e, selRole))
		}
		if objc.Send[bool](e, selResp, selSubrole) {
			n.Subrole = goStr(objc.Send[objc.ID](e, selSubrole))
		}
		if objc.Send[bool](e, selResp, selLabel) {
			n.Label = goStr(objc.Send[objc.ID](e, selLabel))
		}
		if objc.Send[bool](e, selResp, selTitle) {
			n.Title = goStr(objc.Send[objc.ID](e, selTitle))
		}
		if objc.Send[bool](e, selResp, selIdent) {
			n.Identifier = goStr(objc.Send[objc.ID](e, selIdent))
		}
		if objc.Send[bool](e, selResp, selVal) {
			v := objc.Send[objc.ID](e, selVal)
			if v != 0 && objc.Send[bool](v, selIsKind, clsStr) {
				n.Value = goStr(v)
			}
		}
		if objc.Send[bool](e, selResp, selFrame) {
			r := objc.Send[cgRect](e, selFrame)
			n.X, n.Y, n.W, n.H = r.X, r.Y, r.W, r.H
		}
		if objc.Send[bool](e, selResp, selEnabled) {
			n.Enabled = objc.Send[bool](e, selEnabled)
		}
		if objc.Send[bool](e, selResp, selFocused) {
			n.Focused = objc.Send[bool](e, selFocused)
		}
		if objc.Send[bool](e, selResp, selSelected) {
			n.Selected = objc.Send[bool](e, selSelected)
		}
		out = append(out, n)

		if objc.Send[bool](e, selResp, selChildren) {
			ch := objc.Send[objc.ID](e, selChildren)
			if ch != 0 {
				cnt := objc.Send[int](ch, selCount)
				for i := range cnt {
					if len(out) >= maxNodes {
						break
					}
					visit(objc.Send[objc.ID](ch, selAt, i), depth+1)
				}
			}
		}
	}
	visit(root, 0)
	return out
}

// Close 终止滚轮聚合、抬起残留触点、归还/关闭 HID 租约、反注册屏幕回调并排空队列后安全释放 CoreSimulator 对象。
func (s *Session) Close() error {
	if s.closing.Swap(true) {
		return nil
	}
	// 记录本会话是否确实持有活跃触控，避免并发无头 CLI 会话关闭时误抬其他会话正在进行的手势。
	hadOwnedTouch := s.pointerMerger.Active() ||
		s.canvasEpoch.Load() != 0 ||
		s.scrollEpoch.Load() != 0 ||
		s.cliEpoch.Load() != 0

	// 先在 closedAtomic 置位前终止滚轮并抬起本会话的残留触点，确保最后的 TouchUp 真正经由传输层发出。
	s.PreemptScroll()
	s.pointerMerger.Reset()

	disp := s.ActiveDisplayInfo()
	s.hidMu.Lock()
	lease := s.hidLease
	ownedP, ownedL := s.ownedPrimary, s.ownedLegacy
	s.hidMu.Unlock()

	if lease != nil {
		if sender := lease.SenderForDisplay(disp); sender != nil {
			if hadOwnedTouch {
				_ = sender.ReleaseActive()
			}
			_ = sender.Flush()
		}
		if arb := lease.Arbiter(); arb != nil {
			arb.ReleaseEpoch(ownerCanvas, s.canvasEpoch.Swap(0))
			arb.ReleaseEpoch(ownerScroll, s.scrollEpoch.Swap(0))
			arb.ReleaseEpoch(ownerCLI, s.cliEpoch.Swap(0))
		}
	} else if ownedP != nil {
		if hadOwnedTouch {
			_ = ownedP.ReleaseActive()
		}
		_ = ownedP.Flush()
	}

	s.closedAtomic.Store(true)

	s.hidMu.Lock()
	lease = s.hidLease
	s.hidLease = nil
	ownedP, ownedL = s.ownedPrimary, s.ownedLegacy
	s.ownedPrimary, s.ownedLegacy = nil, nil
	s.hidMu.Unlock()

	if lease != nil {
		lease.Release()
	}
	closeSenders(ownedP, ownedL)

	s.mu.Lock()
	s.closed = true
	if s.pendingTimer != nil {
		s.pendingTimer.Stop()
		s.pendingTimer = nil
	}
	pendingDesc := s.pendingDesc
	s.pendingDesc = 0
	ports := s.ports
	s.ports = nil
	simDev := s.simDev
	s.simDev = 0
	q := s.queue
	s.queue = 0
	s.mu.Unlock()

	if s.api == nil {
		return nil
	}
	s.api.withPool(func() {
		selUnreg := objc.RegisterName("unregisterScreenCallbacksWithUUID:")
		selRel := objc.RegisterName("release")
		// 1. 先反注册全部屏幕回调，阻止新回调入队。
		for _, rp := range ports {
			if rp.desc != 0 && rp.uuid != 0 {
				objc.Send[uintptr](rp.desc, selUnreg, rp.uuid)
			}
		}
		// 2. 排空串行回调队列与在途 timer 投递（deliverMu），确保全部在途回调退出后再释放 desc/block/simDev。
		if q != 0 && s.api.queueSync != nil {
			drain := objc.NewBlock(func(_ objc.Block) {})
			s.api.queueSync(q, drain)
			drain.Release()
		}
		s.deliverMu.Lock()
		s.deliverMu.Unlock()
		if pendingDesc != 0 {
			objc.Send[uintptr](pendingDesc, selRel)
		}
		for _, rp := range ports {
			if rp.uuid != 0 {
				objc.Send[uintptr](rp.uuid, selRel)
			}
			if rp.desc != 0 {
				objc.Send[uintptr](rp.desc, selRel)
			}
			rp.frmBlock.Release()
			rp.sfcBlock.Release()
			rp.prpBlock.Release()
		}
		if simDev != 0 {
			objc.Send[uintptr](simDev, selRel)
		}
		if q != 0 {
			s.api.queueRelease(q)
		}
	})
	return nil
}
