//go:build darwin

package daemon

import (
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// nsUTF8StringEncoding 对应 Foundation 的 NSUTF8StringEncoding。
const nsUTF8StringEncoding = 4

var darwinPasteboardAPI struct {
	once sync.Once
	ok   bool
	mu   sync.Mutex

	clsNSPasteboard objc.ID
	clsNSString     objc.ID

	selGeneralPasteboard objc.SEL
	selChangeCount       objc.SEL
	selStringForType     objc.SEL
	selStringUTF8        objc.SEL
	selDataUsingEncoding objc.SEL
	selLength            objc.SEL
	selBytes             objc.SEL

	send0       func(objc.ID, objc.SEL) objc.ID
	sendObj     func(objc.ID, objc.SEL, objc.ID) objc.ID
	sendPtr     func(objc.ID, objc.SEL, unsafe.Pointer) objc.ID
	sendInt64   func(objc.ID, objc.SEL) int64
	sendUintptr func(objc.ID, objc.SEL) uintptr
	sendUintArg func(objc.ID, objc.SEL, uintptr) objc.ID
	sendPtrRet  func(objc.ID, objc.SEL) unsafe.Pointer

	poolPush func() uintptr
	poolPop  func(uintptr)
}

var darwinPasteboardUTF8Type = []byte("public.utf8-plain-text\x00")

func loadDarwinPasteboardAPI() bool {
	darwinPasteboardAPI.once.Do(func() {
		objcLib, err1 := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		_, err2 := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		_, err3 := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err1 != nil || err2 != nil || err3 != nil {
			return
		}
		msg, err := purego.Dlsym(objcLib, "objc_msgSend")
		if err != nil {
			return
		}
		a := &darwinPasteboardAPI
		purego.RegisterLibFunc(&a.poolPush, objcLib, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&a.poolPop, objcLib, "objc_autoreleasePoolPop")
		purego.RegisterFunc(&a.send0, msg)
		purego.RegisterFunc(&a.sendObj, msg)
		purego.RegisterFunc(&a.sendPtr, msg)
		purego.RegisterFunc(&a.sendInt64, msg)
		purego.RegisterFunc(&a.sendUintptr, msg)
		purego.RegisterFunc(&a.sendUintArg, msg)
		purego.RegisterFunc(&a.sendPtrRet, msg)

		a.clsNSPasteboard = objc.ID(objc.GetClass("NSPasteboard"))
		a.clsNSString = objc.ID(objc.GetClass("NSString"))
		if a.clsNSPasteboard == 0 || a.clsNSString == 0 {
			return
		}
		a.selGeneralPasteboard = objc.RegisterName("generalPasteboard")
		a.selChangeCount = objc.RegisterName("changeCount")
		a.selStringForType = objc.RegisterName("stringForType:")
		a.selStringUTF8 = objc.RegisterName("stringWithUTF8String:")
		a.selDataUsingEncoding = objc.RegisterName("dataUsingEncoding:")
		a.selLength = objc.RegisterName("length")
		a.selBytes = objc.RegisterName("bytes")
		a.ok = true
	})
	return darwinPasteboardAPI.ok
}

// sysClipboardChangeCount 读取 macOS 通用剪贴板的 changeCount；
// 绑定 OS 线程以保证 autorelease pool 推入与弹出落在同一线程。
func sysClipboardChangeCount() (int64, bool) {
	if !loadDarwinPasteboardAPI() {
		return 0, false
	}
	a := &darwinPasteboardAPI
	a.mu.Lock()
	defer a.mu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := a.poolPush()
	defer a.poolPop(pool)

	pb := a.send0(a.clsNSPasteboard, a.selGeneralPasteboard)
	if pb == 0 {
		return 0, false
	}
	return a.sendInt64(pb, a.selChangeCount), true
}

// sysClipboardText 读取 macOS 通用剪贴板的纯文本（UTF-8），超过 maxBytes 时放弃返回。
func sysClipboardText(maxBytes int) (string, bool) {
	if !loadDarwinPasteboardAPI() {
		return "", false
	}
	a := &darwinPasteboardAPI
	a.mu.Lock()
	defer a.mu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := a.poolPush()
	defer a.poolPop(pool)

	pb := a.send0(a.clsNSPasteboard, a.selGeneralPasteboard)
	if pb == 0 {
		return "", false
	}
	utType := a.sendPtr(a.clsNSString, a.selStringUTF8, unsafe.Pointer(&darwinPasteboardUTF8Type[0]))
	if utType == 0 {
		return "", false
	}
	nsStr := a.sendObj(pb, a.selStringForType, utType)
	if nsStr == 0 {
		return "", false
	}
	nsData := a.sendUintArg(nsStr, a.selDataUsingEncoding, nsUTF8StringEncoding)
	if nsData == 0 {
		return "", false
	}
	length := a.sendUintptr(nsData, a.selLength)
	if length == 0 || (maxBytes > 0 && length > uintptr(maxBytes)) {
		return "", false
	}
	ptr := a.sendPtrRet(nsData, a.selBytes)
	if ptr == nil {
		return "", false
	}
	return string(unsafe.Slice((*byte)(ptr), int(length))), true
}
