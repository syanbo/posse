//go:build darwin

package desk

import (
	"math"
	"runtime"
	"structs"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

type cgPoint64 struct {
	_ structs.HostLayout
	X float64
	Y float64
}

type cgSize64 struct {
	_ structs.HostLayout
	W float64
	H float64
}

type darwinCursorAPI struct {
	once sync.Once
	ok   bool
	mu   sync.Mutex

	cgsCursorSeed func() int32

	clsNSCursor         objc.ID
	clsNSBitmapImageRep objc.ID

	selCurrentSystemCursor objc.SEL
	selImage               objc.SEL
	selHotSpot             objc.SEL
	selSize                objc.SEL
	selTIFFRepresentation  objc.SEL
	selImageRepWithData    objc.SEL
	selRepUsingType        objc.SEL
	selLength              objc.SEL
	selBytes               objc.SEL
	selPixelsWide          objc.SEL

	send0       func(objc.ID, objc.SEL) objc.ID
	sendObj     func(objc.ID, objc.SEL, objc.ID) objc.ID
	sendInt     func(objc.ID, objc.SEL) int
	sendUintptr func(objc.ID, objc.SEL) uintptr
	sendPtrRet  func(objc.ID, objc.SEL) unsafe.Pointer
	sendRepPNG  func(objc.ID, objc.SEL, uintptr, objc.ID) objc.ID
	memcpy      func(unsafe.Pointer, uintptr, uintptr) uintptr

	poolPush func() uintptr
	poolPop  func(uintptr)

	stdByHash map[uint32]byte
	cache     map[uint32]CursorShape
}

var curAPI darwinCursorAPI

func (a *darwinCursorAPI) withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := a.poolPush()
	defer a.poolPop(p)
	fn()
}

func loadDarwinCursorAPI() bool {
	curAPI.once.Do(func() {
		objcLib, err1 := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		_, err2 := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		cgLib, err3 := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		sysLib, err4 := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return
		}
		msg, err := purego.Dlsym(objcLib, "objc_msgSend")
		if err != nil {
			return
		}
		a := &curAPI
		purego.RegisterLibFunc(&a.poolPush, objcLib, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&a.poolPop, objcLib, "objc_autoreleasePoolPop")
		purego.RegisterLibFunc(&a.memcpy, sysLib, "memcpy")
		purego.RegisterFunc(&a.send0, msg)
		purego.RegisterFunc(&a.sendObj, msg)
		purego.RegisterFunc(&a.sendInt, msg)
		purego.RegisterFunc(&a.sendUintptr, msg)
		purego.RegisterFunc(&a.sendPtrRet, msg)
		purego.RegisterFunc(&a.sendRepPNG, msg)

		// CGSCurrentCursorSeed 零分配检测系统光标变化，先查 CoreGraphics 再兜底 SkyLight。
		if sym, err := purego.Dlsym(cgLib, "CGSCurrentCursorSeed"); err == nil && sym != 0 {
			purego.RegisterFunc(&a.cgsCursorSeed, sym)
		} else if sl, err := purego.Dlopen("/System/Library/PrivateFrameworks/SkyLight.framework/SkyLight", purego.RTLD_LAZY); err == nil {
			if sym, err := purego.Dlsym(sl, "CGSCurrentCursorSeed"); err == nil && sym != 0 {
				purego.RegisterFunc(&a.cgsCursorSeed, sym)
			}
		}

		a.clsNSCursor = objc.ID(objc.GetClass("NSCursor"))
		a.clsNSBitmapImageRep = objc.ID(objc.GetClass("NSBitmapImageRep"))
		if a.clsNSCursor == 0 {
			return
		}
		a.selCurrentSystemCursor = objc.RegisterName("currentSystemCursor")
		a.selImage = objc.RegisterName("image")
		a.selHotSpot = objc.RegisterName("hotSpot")
		a.selSize = objc.RegisterName("size")
		a.selTIFFRepresentation = objc.RegisterName("TIFFRepresentation")
		a.selImageRepWithData = objc.RegisterName("imageRepWithData:")
		a.selRepUsingType = objc.RegisterName("representationUsingType:properties:")
		a.selLength = objc.RegisterName("length")
		a.selBytes = objc.RegisterName("bytes")
		a.selPixelsWide = objc.RegisterName("pixelsWide")

		a.stdByHash = make(map[uint32]byte, 16)
		a.cache = make(map[uint32]CursorShape, 32)
		a.buildStdTableLocked()
		a.ok = true
	})
	return curAPI.ok
}

func (a *darwinCursorAPI) tiffHashLocked(img objc.ID) (uint32, objc.ID) {
	if img == 0 {
		return 0, 0
	}
	tiff := a.send0(img, a.selTIFFRepresentation)
	if tiff == 0 {
		return 0, 0
	}
	n := a.sendUintptr(tiff, a.selLength)
	if n == 0 || n > 256*1024 {
		return 0, 0
	}
	ptr := a.sendPtrRet(tiff, a.selBytes)
	if ptr == nil {
		return 0, 0
	}
	buf := make([]byte, int(n))
	a.memcpy(unsafe.Pointer(&buf[0]), uintptr(ptr), n)
	return cursorHashBytes(buf), tiff
}

func (a *darwinCursorAPI) buildStdTableLocked() {
	entries := []struct {
		sel string
		id  byte
	}{
		{"arrowCursor", CursorStdArrow},
		{"IBeamCursor", CursorStdIBeam},
		{"pointingHandCursor", CursorStdPointingHand},
		{"openHandCursor", CursorStdOpenHand},
		{"closedHandCursor", CursorStdClosedHand},
		{"crosshairCursor", CursorStdCrosshair},
		{"resizeLeftRightCursor", CursorStdResizeEW},
		{"resizeUpDownCursor", CursorStdResizeNS},
		{"operationNotAllowedCursor", CursorStdNotAllowed},
		{"dragCopyCursor", CursorStdCopy},
		{"contextualMenuCursor", CursorStdContextMenu},
		{"IBeamCursorForVerticalLayout", CursorStdIBeamVertical},
	}
	a.withPool(func() {
		for _, ent := range entries {
			cur := a.send0(a.clsNSCursor, objc.RegisterName(ent.sel))
			if cur == 0 {
				continue
			}
			img := a.send0(cur, a.selImage)
			if h, _ := a.tiffHashLocked(img); h != 0 {
				a.stdByHash[h] = ent.id
			}
		}
	})
}

// CurrentCursorSeed 返回 macOS 当前光标变化计数（零分配）；符号不可用时返回 (0, false)。
func CurrentCursorSeed() (int32, bool) {
	if !loadDarwinCursorAPI() || curAPI.cgsCursorSeed == nil {
		return 0, false
	}
	return curAPI.cgsCursorSeed(), true
}

// CaptureSystemCursor 采集当前全系统光标形态：命中标准表直接返回 16 字节标准 ID，否则下发缓存的轻量 PNG。
func CaptureSystemCursor() (CursorShape, bool) {
	if !loadDarwinCursorAPI() {
		return CursorShape{}, false
	}
	curAPI.mu.Lock()
	defer curAPI.mu.Unlock()

	var shape CursorShape
	var ok bool
	curAPI.withPool(func() {
		cur := curAPI.send0(curAPI.clsNSCursor, curAPI.selCurrentSystemCursor)
		if cur == 0 {
			// 无活跃前台光标时回退箭头
			shape = CursorShape{Kind: CursorKindStandard, StdID: CursorStdArrow, Scale: 1, Hash: uint32(CursorStdArrow)}
			ok = true
			return
		}
		img := curAPI.send0(cur, curAPI.selImage)
		h, tiff := curAPI.tiffHashLocked(img)
		if h == 0 {
			shape = CursorShape{Kind: CursorKindStandard, StdID: CursorStdArrow, Scale: 1, Hash: uint32(CursorStdArrow)}
			ok = true
			return
		}
		if stdID, matched := curAPI.stdByHash[h]; matched {
			shape = CursorShape{
				Kind:  CursorKindStandard,
				StdID: stdID,
				Scale: 1,
				Hash:  h,
			}
			ok = true
			return
		}
		if cached, hit := curAPI.cache[h]; hit {
			shape = cached
			ok = true
			return
		}
		hot := objc.Send[cgPoint64](cur, curAPI.selHotSpot)
		sz := objc.Send[cgSize64](img, curAPI.selSize)
		w := uint16(clampFloat(math.Round(sz.W), 1, 128))
		ht := uint16(clampFloat(math.Round(sz.H), 1, 128))
		hx := uint16(clampFloat(math.Round(hot.X), 0, float64(w)))
		hy := uint16(clampFloat(math.Round(hot.Y), 0, float64(ht)))

		var pngData []byte
		scale := byte(1)
		if tiff != 0 && curAPI.clsNSBitmapImageRep != 0 {
			rep := curAPI.sendObj(curAPI.clsNSBitmapImageRep, curAPI.selImageRepWithData, tiff)
			if rep != 0 {
				if pxW := curAPI.sendInt(rep, curAPI.selPixelsWide); w > 0 && pxW >= int(w)*2 {
					scale = 2
				}
				pngObj := curAPI.sendRepPNG(rep, curAPI.selRepUsingType, nsBitmapImageFileTypePNG, 0)
				if pngObj != 0 {
					n := curAPI.sendUintptr(pngObj, curAPI.selLength)
					if n > 0 && n <= CursorMaxPNGBytes {
						if ptr := curAPI.sendPtrRet(pngObj, curAPI.selBytes); ptr != nil {
							pngData = make([]byte, int(n))
							curAPI.memcpy(unsafe.Pointer(&pngData[0]), uintptr(ptr), n)
						}
					}
				}
			}
		}
		if len(pngData) > 0 {
			shape = CursorShape{
				Kind:   CursorKindCustomPNG,
				Scale:  scale,
				Hash:   h,
				HotX:   hx,
				HotY:   hy,
				Width:  w,
				Height: ht,
				PNG:    pngData,
			}
		} else {
			// 超出单包上限的超大自定义光标降级为标准箭头，避免阻塞或分片
			shape = CursorShape{
				Kind:  CursorKindStandard,
				StdID: CursorStdArrow,
				Scale: 1,
				Hash:  h,
			}
		}
		if len(curAPI.cache) >= 64 {
			clear(curAPI.cache)
		}
		curAPI.cache[h] = shape
		ok = true
	})
	return shape, ok
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
