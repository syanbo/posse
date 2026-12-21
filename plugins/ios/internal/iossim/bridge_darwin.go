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

var (
	axBridgeMu     sync.Mutex
	axActiveDevice atomic.Uintptr
	axBridgeBlock  objc.Block
	axBridgeInst   objc.ID
	axBridgeOnce   sync.Once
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

func (a *simAPI) ensureAXBridgeClass() error {
	if a.clsAXPTrans == 0 {
		return nil
	}
	var regErr error
	axBridgeOnce.Do(func() {
		axBridgeBlock = objc.NewBlock(func(_ objc.Block, request objc.ID) objc.ID {
			dev := objc.ID(axActiveDevice.Load())
			if dev == 0 || request == 0 {
				return 0
			}
			ch := make(chan objc.ID, 1)
			var timedOut atomic.Bool
			doneBlk := objc.NewBlock(func(_ objc.Block, resp objc.ID) {
				if timedOut.Load() {
					return
				}
				if resp != 0 {
					objc.Send[objc.ID](resp, objc.RegisterName("retain"))
				}
				select {
				case ch <- resp:
				default:
					if resp != 0 {
						objc.Send[uintptr](resp, objc.RegisterName("release"))
					}
				}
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
				timedOut.Store(true)
				// 回收与超时瞬间并发落入缓冲通道的晚到对象，避免 retain 泄漏。
				select {
				case late := <-ch:
					if late != 0 {
						objc.Send[uintptr](late, objc.RegisterName("release"))
					}
				default:
				}
			}
			if resp != 0 {
				objc.Send[objc.ID](resp, objc.RegisterName("autorelease"))
			}
			return resp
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
			},
		)
		if err != nil {
			regErr = fmt.Errorf("register PosseSimAXBridge: %w", err)
			return
		}
		a.clsAXBridge = cls
		alloc := objc.Send[objc.ID](objc.ID(cls), objc.RegisterName("alloc"))
		axBridgeInst = objc.Send[objc.ID](alloc, objc.RegisterName("init"))
	})
	return regErr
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

func (a *simAPI) findSimDevice(developerDir, udid string) (objc.ID, error) {
	var nsErr objc.ID
	devDirStr := a.nsString(developerDir)
	ctx := objc.Send[objc.ID](
		objc.ID(a.clsServiceCtx),
		objc.RegisterName("sharedServiceContextForDeveloperDir:error:"),
		devDirStr, unsafe.Pointer(&nsErr),
	)
	if ctx == 0 {
		return 0, fmt.Errorf("open SimServiceContext: %s", errString(nsErr))
	}
	set := objc.Send[objc.ID](ctx, objc.RegisterName("defaultDeviceSetWithError:"), unsafe.Pointer(&nsErr))
	if set == 0 {
		return 0, fmt.Errorf("open default SimDeviceSet: %s", errString(nsErr))
	}
	devs := objc.Send[objc.ID](set, objc.RegisterName("devices"))
	if devs == 0 {
		return 0, ErrNoDevice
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
		idStr := strings.ToUpper(goStr(objc.Send[objc.ID](u, selUUIDStr)))
		st := objc.Send[uint64](d, selState)
		if want != "" && idStr != want {
			continue
		}
		if want == "" && st != 3 { // 3 = Booted
			continue
		}
		if st != 3 {
			return 0, fmt.Errorf("iOS simulator %s is not booted", idStr)
		}
		objc.Send[objc.ID](d, objc.RegisterName("retain"))
		return d, nil
	}
	return 0, ErrNoDevice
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
type Session struct {
	tc          Toolchain
	udid        string
	api         *simAPI
	maxLongSide int
	onFrame     func(*image.RGBA, DisplayInfo)
	onError     func(error)

	simDev objc.ID
	hid    objc.ID
	queue  uintptr

	mu                 sync.Mutex
	closed             bool
	ports              []registeredPort
	displays           []DisplayInfo
	active             DisplayInfo
	lastFrame          *image.RGBA
	lastMoveAt         time.Time
	scaledBuf          []byte
	rotBuf             []byte
	closedAtomic       atomic.Bool
	refreshingDisplays atomic.Bool
	refreshPending     atomic.Bool
}

// retainHID 在锁内安全拷贝并 retain HID 句柄，防止与 Close() 并发触发 UAF。
func (s *Session) retainHID() objc.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.hid == 0 {
		return 0
	}
	objc.Send[objc.ID](s.hid, objc.RegisterName("retain"))
	return s.hid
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

// OpenSession 连接到一台已启动的 iOS 模拟器，注册所有可用屏幕的 IOSurface 变化回调并建立 HID 客户端。
func OpenSession(ctx context.Context, tc Toolchain, udid string, opts SessionOptions) (*Session, error) {
	api, err := loadSimAPI()
	if err != nil {
		return nil, err
	}
	if opts.MaxLongSide <= 0 {
		opts.MaxLongSide = 1280
	}
	if tc.SimulatorKitPath != "" {
		if err := api.ensureSimulatorKit(tc.SimulatorKitPath); err != nil {
			return nil, err
		}
	}

	var displays []DisplayInfo
	if list, derr := tc.ListDisplays(ctx, udid); derr == nil {
		displays = list
	}
	active, _ := ActiveDisplay(displays)

	s := &Session{
		tc:          tc,
		udid:        udid,
		api:         api,
		maxLongSide: opts.MaxLongSide,
		onFrame:     opts.OnFrame,
		onError:     opts.OnError,
		displays:    displays,
		active:      active,
	}

	var openErr error
	api.withPool(func() {
		dev, derr := api.findSimDevice(tc.DeveloperDir, udid)
		if derr != nil {
			openErr = derr
			return
		}
		s.simDev = dev

		if api.clsHID != 0 {
			var nsErr objc.ID
			alloc := objc.Send[objc.ID](objc.ID(api.clsHID), objc.RegisterName("alloc"))
			hid := objc.Send[objc.ID](alloc, objc.RegisterName("initWithDevice:error:"), dev, unsafe.Pointer(&nsErr))
			if hid != 0 {
				s.hid = hid
			}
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

	// 立即拉取一帧初始画面，确保打开停靠栏 100ms 内可见，无需等待下次画面变动。
	s.captureInitialFrame()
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
	}
	s.mu.Unlock()
	if changed && !s.closedAtomic.Load() {
		s.captureInitialFrame()
	}
}

func (s *Session) handleSurfaceUpdate(desc objc.ID) {
	if s.closedAtomic.Load() || desc == 0 {
		return
	}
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
		need := dstW * dstH * 4
		if len(s.scaledBuf) < need {
			s.scaledBuf = make([]byte, need)
		}

		if s.api.surfLock(surf, 1 /*kIOSurfaceLockReadOnly*/, nil) == 0 {
			base := s.api.surfBase(surf)
			bpr := s.api.surfBPR(surf)
			if base != nil {
				src := vImageBuffer{data: base, height: uintptr(h), width: uintptr(w), rowBytes: bpr}
				mid := vImageBuffer{data: unsafe.Pointer(&s.scaledBuf[0]), height: uintptr(dstH), width: uintptr(dstW), rowBytes: uintptr(dstW * 4)}
				s.api.vScale(&src, &mid, nil, 0)
				rgba := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
				dst := vImageBuffer{data: unsafe.Pointer(&rgba.Pix[0]), height: uintptr(dstH), width: uintptr(dstW), rowBytes: uintptr(rgba.Stride)}
				perm := [4]byte{2, 1, 0, 3} // BGRA -> RGBA
				s.api.vPermute(&mid, &dst, &perm, 0)
				frame = s.applyOrientationLocked(rgba, disp.RenderOrientation())
			}
			s.api.surfUnlock(surf, 1, nil)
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

// Scroll 发送原生 IndigoHID 滚轮事件，相比拖拽模拟更跟手流畅。
func (s *Session) Scroll(dx, dy float64) error {
	if s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	if s.api.mkScroll == nil {
		return errors.New("simulator scroll HID unavailable")
	}
	hid := s.retainHID()
	if hid == 0 {
		return errors.New("simulator HID client unavailable")
	}
	s.mu.Lock()
	target := indigoTargetForDisplay(s.active.DisplayID)
	s.mu.Unlock()
	s.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		msg := s.api.mkScroll(target, dx, dy, 0, 1)
		if msg == 0 {
			return
		}
		objc.Send[uintptr](
			hid,
			objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:"),
			msg, true, uintptr(0), uintptr(0),
		)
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
	return s.touchInternal(action, x, y, -1, -1, w, h, true)
}

// TouchUI 发送来自无障碍 UI 树坐标空间（disp.Orientation）的单指触摸事件，供 CLI tap/swipe/fill 使用。
func (s *Session) TouchUI(action TouchAction, x, y, w, h int) error {
	return s.touchInternal(action, x, y, -1, -1, w, h, false)
}

// TouchTwo 发送单指或双指触摸事件（当 x2>=0 && y2>=0 时为双指，用于捏合缩放）。
func (s *Session) TouchTwo(action TouchAction, x1, y1, x2, y2, w, h int) error {
	return s.touchInternal(action, x1, y1, x2, y2, w, h, true)
}

func (s *Session) touchInternal(action TouchAction, x1, y1, x2, y2, w, h int, useRenderOrient bool) error {
	if s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	if s.api.mkMouse == nil {
		return errors.New("simulator HID client unavailable")
	}
	if w <= 0 || h <= 0 {
		return errors.New("invalid touch viewport size")
	}

	s.mu.Lock()
	if s.closed || s.hid == 0 {
		s.mu.Unlock()
		return errors.New("simulator HID client unavailable")
	}
	useFast := x2 < 0 && y2 < 0 && s.api.fastTouch.ready
	// 仅在未命中 60Hz 原始报文快路径（或双指走 mkMouse）时应用 17ms 拖动限流避免返回 NULL。
	if !useFast && action == TouchMove && time.Since(s.lastMoveAt) < 17*time.Millisecond {
		s.mu.Unlock()
		return nil
	}
	if action == TouchMove {
		s.lastMoveAt = time.Now()
	} else {
		s.lastMoveAt = time.Time{}
	}
	disp := s.active
	hid := s.hid
	objc.Send[objc.ID](hid, objc.RegisterName("retain"))
	s.mu.Unlock()

	logW, logH := disp.LogicalWidth(), disp.LogicalHeight()
	if logW <= 0 || logH <= 0 {
		logW, logH = float64(w), float64(h)
	}
	orient := disp.Orientation
	if useRenderOrient {
		orient = disp.RenderOrientation()
	}
	p0 := mapTouchPoint(x1, y1, w, h, logW, logH, orient)
	var p1Ptr *cgPoint
	if x2 >= 0 && y2 >= 0 {
		p1 := mapTouchPoint(x2, y2, w, h, logW, logH, orient)
		p1Ptr = &p1
	}

	var evType uint32
	switch action {
	case TouchDown:
		evType = 1 // NSEventTypeLeftMouseDown
	case TouchUp:
		evType = 2 // NSEventTypeLeftMouseUp
	default:
		evType = 6 // NSEventTypeLeftMouseDragged
	}
	target := indigoTargetForDisplay(disp.DisplayID)

	var sendErr error
	s.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		var msg unsafe.Pointer
		if useFast {
			msg = s.api.buildFastTouchMessage(action, p0.X/logW, p0.Y/logH, target)
		}
		if msg == nil {
			msg = s.api.mkMouse(&p0, p1Ptr, target, evType, 0, logW, logH)
		}
		if msg == nil {
			return
		}
		objc.Send[uintptr](
			hid,
			objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:"),
			uintptr(msg), true, uintptr(0), uintptr(0),
		)
	})
	return sendErr
}

// Button 发送物理按键事件（home / lock / siri / side / volumeUp / volumeDown）。
func (s *Session) Button(kind ButtonKind) error {
	src, err := buttonSourceCode(kind)
	if err != nil {
		return err
	}
	return s.sendButtonPresses(src, 1)
}

// AppSwitcher 唤出模拟器多任务切换器（双按 IndigoHID Home 键，在全面屏与 Home 键机型、竖屏与横屏下均可触发）。
func (s *Session) AppSwitcher() error {
	return s.sendButtonPresses(0 /* IndigoButtonEventSourceHomeButton */, 2)
}

func (s *Session) sendButtonPresses(src uint32, count int) error {
	if s.closedAtomic.Load() {
		return errors.New("simulator session is closed")
	}
	if s.api.mkButton == nil {
		return errors.New("simulator HID client unavailable")
	}
	hid := s.retainHID()
	if hid == 0 {
		return errors.New("simulator HID client unavailable")
	}
	s.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		sel := objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:")
		for i := range count {
			if i > 0 {
				time.Sleep(60 * time.Millisecond)
			}
			if m1 := s.api.mkButton(src, 1, 0x32); m1 != 0 {
				objc.Send[uintptr](hid, sel, m1, true, uintptr(0), uintptr(0))
			}
			time.Sleep(35 * time.Millisecond)
			if m2 := s.api.mkButton(src, 2, 0x32); m2 != 0 {
				objc.Send[uintptr](hid, sel, m2, true, uintptr(0), uintptr(0))
			}
		}
	})
	return nil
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
	if s.api.mkKey == nil {
		return errors.New("simulator HID client unavailable")
	}
	hid := s.retainHID()
	if hid == 0 {
		return errors.New("simulator HID client unavailable")
	}
	s.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		sel := objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:")
		send := func(code, op uint32) {
			if m := s.api.mkKey(code, op); m != 0 {
				objc.Send[uintptr](hid, sel, m, true, uintptr(0), uintptr(0))
			}
		}
		for _, m := range mods {
			send(m, 1)
			time.Sleep(15 * time.Millisecond)
		}
		send(usage, 1)
		time.Sleep(25 * time.Millisecond)
		send(usage, 2)
		for i := len(mods) - 1; i >= 0; i-- {
			time.Sleep(15 * time.Millisecond)
			send(mods[i], 2)
		}
	})
	return nil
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
	simDev := s.retainSimDev()
	if simDev == 0 {
		return nil, errors.New("simulator session is closed")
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

	axBridgeMu.Lock()
	defer axBridgeMu.Unlock()

	var (
		rawNodes   []RawAXNode
		foreground string
		obsErr     error
	)
	s.api.withPool(func() {
		defer objc.Send[uintptr](simDev, objc.RegisterName("release"))
		axActiveDevice.Store(uintptr(simDev))
		defer axActiveDevice.Store(0)

		tr := objc.Send[objc.ID](objc.ID(s.api.clsAXPTrans), objc.RegisterName("sharedInstance"))
		if tr == 0 {
			obsErr = errors.New("AXPTranslator sharedInstance unavailable")
			return
		}
		objc.Send[uintptr](tr, objc.RegisterName("setBridgeDelegate:"), axBridgeInst)
		objc.Send[uintptr](tr, objc.RegisterName("setAccessibilityEnabled:"), true)

		appElem := s.resolveForegroundAXElement(tr, disp)
		if appElem == 0 {
			obsErr = errors.New("no foreground accessibility application found")
			return
		}

		// 若尚未获取到物理尺寸，从根元素逻辑尺寸推算
		appRect := objc.Send[cgRect](appElem, objc.RegisterName("accessibilityFrame"))
		if physW <= 0 && appRect.W > 0 {
			physW = int(math.Round(appRect.W * scale))
			physH = int(math.Round(appRect.H * scale))
		}
		foreground = goStr(objc.Send[objc.ID](appElem, objc.RegisterName("accessibilityLabel")))
		rawNodes = walkAXTree(appElem, 20, 450)
	})
	if obsErr != nil {
		return nil, obsErr
	}
	return BuildObservation(rawNodes, physW, physH, scale, foreground, "axp-translator"), nil
}

// ObserveHeadless 在未开启画面流时一次性读取模拟器无障碍 UI 树（供无头 CLI 只读调用）。
func ObserveHeadless(ctx context.Context, tc Toolchain, udid string) (*deviceui.Observation, error) {
	api, err := loadSimAPI()
	if err != nil {
		return nil, err
	}
	displays, _ := tc.ListDisplays(ctx, udid)
	disp, _ := ActiveDisplay(displays)
	var simDev objc.ID
	var findErr error
	api.withPool(func() {
		simDev, findErr = api.findSimDevice(tc.DeveloperDir, udid)
	})
	if findErr != nil {
		return nil, findErr
	}
	defer api.withPool(func() {
		if simDev != 0 {
			objc.Send[uintptr](simDev, objc.RegisterName("release"))
		}
	})
	tmp := &Session{tc: tc, udid: udid, api: api, simDev: simDev, displays: displays, active: disp}
	return tmp.Observe(ctx)
}

func (s *Session) resolveForegroundAXElement(tr objc.ID, disp DisplayInfo) objc.ID {
	selHit := objc.RegisterName("objectAtPoint:displayId:bridgeDelegateToken:")
	selByPid := objc.RegisterName("translationApplicationObjectForPid:")
	selFront := objc.RegisterName("frontmostApplicationWithDisplayId:bridgeDelegateToken:")
	selMac := objc.RegisterName("macPlatformElementFromTranslation:")
	selPid := objc.RegisterName("pid")
	selFrame := objc.RegisterName("accessibilityFrame")

	// 1. 优先用活跃屏中心命中测试找真实前台 PID，避免 Duo 切屏后 frontmostApplication 返回陈旧 PID。
	if disp.Width > 0 && disp.Height > 0 {
		center := cgPoint{X: disp.OrientedLogicalWidth() * 0.5, Y: disp.OrientedLogicalHeight() * 0.5}
		if hit := objc.Send[objc.ID](tr, selHit, center, disp.DisplayID, objc.ID(0)); hit != 0 {
			if pid := objc.Send[int32](hit, selPid); pid > 0 {
				if appTrans := objc.Send[objc.ID](tr, selByPid, pid); appTrans != 0 {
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
		if appTrans := objc.Send[objc.ID](tr, selFront, did, objc.ID(0)); appTrans != 0 {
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
	if text == "" || s.api.clsAXPTrans == 0 || axBridgeInst == 0 {
		return false
	}
	simDev := s.retainSimDev()
	if simDev == 0 {
		return false
	}
	axBridgeMu.Lock()
	defer axBridgeMu.Unlock()
	var ok bool
	s.api.withPool(func() {
		defer objc.Send[uintptr](simDev, objc.RegisterName("release"))
		axActiveDevice.Store(uintptr(simDev))
		defer axActiveDevice.Store(0)
		tr := objc.Send[objc.ID](objc.ID(s.api.clsAXPTrans), objc.RegisterName("sharedInstance"))
		if tr == 0 {
			return
		}
		objc.Send[uintptr](tr, objc.RegisterName("setBridgeDelegate:"), axBridgeInst)
		objc.Send[uintptr](tr, objc.RegisterName("setAccessibilityEnabled:"), true)
		s.mu.Lock()
		disp := s.active
		s.mu.Unlock()
		appElem := s.resolveForegroundAXElement(tr, disp)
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

// Close 反注册所有屏幕回调，排空串行队列后再安全释放 CoreSimulator / HID 对象。
func (s *Session) Close() error {
	if s.closedAtomic.Swap(true) {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	ports := s.ports
	s.ports = nil
	hid := s.hid
	s.hid = 0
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
		// 2. 排空串行回调队列，确保在途的 frmBlock/sfcBlock 全部退出后再释放 desc 与 block。
		if q != 0 && s.api.queueSync != nil {
			drain := objc.NewBlock(func(_ objc.Block) {})
			s.api.queueSync(q, drain)
			drain.Release()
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
		if hid != 0 {
			objc.Send[uintptr](hid, selRel)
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
