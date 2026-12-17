//go:build darwin

package desk

import (
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const nsBitmapImageFileTypePNG = 4

type darwinClipboardAPI struct {
	once sync.Once
	ok   bool
	mu   sync.Mutex

	clsNSPasteboard     objc.ID
	clsNSString         objc.ID
	clsNSData           objc.ID
	clsNSBitmapImageRep objc.ID
	clsNSURL            objc.ID
	dragPasteboardName  objc.ID

	selGeneralPasteboard   objc.SEL
	selPasteboardWithName  objc.SEL
	selUniquePasteboard    objc.SEL
	selReleaseGlobally     objc.SEL
	selChangeCount         objc.SEL
	selClearContents       objc.SEL
	selTypes               objc.SEL
	selPasteboardItems     objc.SEL
	selCount               objc.SEL
	selObjectAtIndex       objc.SEL
	selUTF8String          objc.SEL
	selStringUTF8          objc.SEL
	selDataForType         objc.SEL
	selStringForType       objc.SEL
	selPropertyListForType objc.SEL
	selSetDataForType      objc.SEL
	selDataWithBytes       objc.SEL
	selDataEmpty           objc.SEL
	selLength              objc.SEL
	selBytes               objc.SEL
	selImageRepWithData    objc.SEL
	selRepUsingType        objc.SEL
	selURLWithString       objc.SEL
	selFilePathURL         objc.SEL
	selPath                objc.SEL

	send0       func(objc.ID, objc.SEL) objc.ID
	sendVoid    func(objc.ID, objc.SEL)
	sendObj     func(objc.ID, objc.SEL, objc.ID) objc.ID
	sendObjObjB func(objc.ID, objc.SEL, objc.ID, objc.ID) bool
	sendPtr     func(objc.ID, objc.SEL, unsafe.Pointer) objc.ID
	sendPtrLen  func(objc.ID, objc.SEL, unsafe.Pointer, uintptr) objc.ID
	sendInt64   func(objc.ID, objc.SEL) int64
	sendUintptr func(objc.ID, objc.SEL) uintptr
	sendAtIndex func(objc.ID, objc.SEL, uintptr) objc.ID
	sendPtrRet  func(objc.ID, objc.SEL) unsafe.Pointer
	sendRepPNG  func(objc.ID, objc.SEL, uintptr, objc.ID) objc.ID
	memcpy      func(unsafe.Pointer, uintptr, uintptr) uintptr

	poolPush func() uintptr
	poolPop  func(uintptr)
}

var pbAPI darwinClipboardAPI

func (a *darwinClipboardAPI) withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := a.poolPush()
	defer a.poolPop(p)
	fn()
}

func loadDarwinClipboardAPI() bool {
	pbAPI.once.Do(func() {
		objcLib, err1 := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		_, err2 := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		appKitLib, err3 := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		sysLib, err4 := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return
		}
		msg, err := purego.Dlsym(objcLib, "objc_msgSend")
		if err != nil {
			return
		}
		a := &pbAPI
		purego.RegisterLibFunc(&a.poolPush, objcLib, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&a.poolPop, objcLib, "objc_autoreleasePoolPop")
		purego.RegisterLibFunc(&a.memcpy, sysLib, "memcpy")
		purego.RegisterFunc(&a.send0, msg)
		purego.RegisterFunc(&a.sendVoid, msg)
		purego.RegisterFunc(&a.sendObj, msg)
		purego.RegisterFunc(&a.sendObjObjB, msg)
		purego.RegisterFunc(&a.sendPtr, msg)
		purego.RegisterFunc(&a.sendPtrLen, msg)
		purego.RegisterFunc(&a.sendInt64, msg)
		purego.RegisterFunc(&a.sendUintptr, msg)
		purego.RegisterFunc(&a.sendAtIndex, msg)
		purego.RegisterFunc(&a.sendPtrRet, msg)
		purego.RegisterFunc(&a.sendRepPNG, msg)

		a.clsNSPasteboard = objc.ID(objc.GetClass("NSPasteboard"))
		a.clsNSString = objc.ID(objc.GetClass("NSString"))
		a.clsNSData = objc.ID(objc.GetClass("NSData"))
		a.clsNSBitmapImageRep = objc.ID(objc.GetClass("NSBitmapImageRep"))
		a.clsNSURL = objc.ID(objc.GetClass("NSURL"))
		if a.clsNSPasteboard == 0 || a.clsNSString == 0 || a.clsNSData == 0 {
			return
		}
		if sym, serr := purego.Dlsym(appKitLib, "NSPasteboardNameDrag"); serr == nil && sym != 0 {
			a.dragPasteboardName = objc.ID(readWord(sym))
		}
		a.selGeneralPasteboard = objc.RegisterName("generalPasteboard")
		a.selPasteboardWithName = objc.RegisterName("pasteboardWithName:")
		a.selUniquePasteboard = objc.RegisterName("pasteboardWithUniqueName")
		a.selReleaseGlobally = objc.RegisterName("releaseGlobally")
		a.selChangeCount = objc.RegisterName("changeCount")
		a.selClearContents = objc.RegisterName("clearContents")
		a.selTypes = objc.RegisterName("types")
		a.selPasteboardItems = objc.RegisterName("pasteboardItems")
		a.selCount = objc.RegisterName("count")
		a.selObjectAtIndex = objc.RegisterName("objectAtIndex:")
		a.selUTF8String = objc.RegisterName("UTF8String")
		a.selStringUTF8 = objc.RegisterName("stringWithUTF8String:")
		a.selDataForType = objc.RegisterName("dataForType:")
		a.selStringForType = objc.RegisterName("stringForType:")
		a.selPropertyListForType = objc.RegisterName("propertyListForType:")
		a.selSetDataForType = objc.RegisterName("setData:forType:")
		a.selDataWithBytes = objc.RegisterName("dataWithBytes:length:")
		a.selDataEmpty = objc.RegisterName("data")
		a.selLength = objc.RegisterName("length")
		a.selBytes = objc.RegisterName("bytes")
		a.selImageRepWithData = objc.RegisterName("imageRepWithData:")
		a.selRepUsingType = objc.RegisterName("representationUsingType:properties:")
		a.selURLWithString = objc.RegisterName("URLWithString:")
		a.selFilePathURL = objc.RegisterName("filePathURL")
		a.selPath = objc.RegisterName("path")
		a.ok = true
	})
	return pbAPI.ok
}

func (a *darwinClipboardAPI) nsStr(s string) objc.ID {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return a.sendPtr(a.clsNSString, a.selStringUTF8, unsafe.Pointer(&b[0]))
}

func (a *darwinClipboardAPI) goStr(ns objc.ID) string {
	return a.goStrMax(ns, 512)
}

func (a *darwinClipboardAPI) goStrMax(ns objc.ID, limit int) string {
	if ns == 0 {
		return ""
	}
	p := a.sendPtrRet(ns, a.selUTF8String)
	if p == nil {
		return ""
	}
	// C 字符串以 NUL 结尾
	var n int
	for n < limit {
		if *(*byte)(unsafe.Add(p, n)) == 0 {
			break
		}
		n++
	}
	if n == 0 {
		return ""
	}
	out := make([]byte, n)
	a.memcpy(unsafe.Pointer(&out[0]), uintptr(p), uintptr(n))
	return string(out)
}

func (a *darwinClipboardAPI) nsDataBytes(d objc.ID, maxBytes int) ([]byte, bool) {
	if d == 0 {
		return nil, false
	}
	n := a.sendUintptr(d, a.selLength)
	if n == 0 || (maxBytes > 0 && n > uintptr(maxBytes)) {
		return nil, false
	}
	p := a.sendPtrRet(d, a.selBytes)
	if p == nil {
		return nil, false
	}
	out := make([]byte, int(n))
	a.memcpy(unsafe.Pointer(&out[0]), uintptr(p), n)
	return out, true
}

func (a *darwinClipboardAPI) nsDataFromBytes(b []byte) objc.ID {
	if len(b) == 0 {
		return a.send0(a.clsNSData, a.selDataEmpty)
	}
	return a.sendPtrLen(a.clsNSData, a.selDataWithBytes, unsafe.Pointer(&b[0]), uintptr(len(b)))
}

type darwinPasteboard struct {
	// custom 为 0 时使用系统 generalPasteboard；测试可传入独立 pasteboardWithUniqueName。
	custom objc.ID
}

// SystemClipboard 返回当前系统的剪贴板后端实现（macOS 绑定 NSPasteboard.generalPasteboard）。
func SystemClipboard() ClipboardBackend {
	return &darwinPasteboard{}
}

// SystemClipboardChangeCount 共享进程唯一 NSPasteboard 互斥锁读取系统剪贴板 changeCount。
func SystemClipboardChangeCount() (int64, bool) {
	return (&darwinPasteboard{}).ChangeCount()
}

// SystemClipboardText 共享进程唯一 NSPasteboard 互斥锁读取系统剪贴板 UTF-8 纯文本（不过滤敏感 UTI，供本机 daemon 既有调用方复用）。
func SystemClipboardText(maxBytes int) (string, bool) {
	if !loadDarwinClipboardAPI() {
		return "", false
	}
	pbAPI.mu.Lock()
	defer pbAPI.mu.Unlock()
	var text string
	var ok bool
	pbAPI.withPool(func() {
		pb := pbAPI.send0(pbAPI.clsNSPasteboard, pbAPI.selGeneralPasteboard)
		if pb == 0 {
			return
		}
		ut := pbAPI.nsStr("public.utf8-plain-text")
		if ut == 0 {
			return
		}
		nsData := pbAPI.sendObj(pb, pbAPI.selDataForType, ut)
		raw, rok := pbAPI.nsDataBytes(nsData, maxBytes)
		if !rok || len(raw) == 0 {
			return
		}
		text = string(raw)
		ok = true
	})
	return text, ok
}

func (d *darwinPasteboard) targetLocked() objc.ID {
	if d.custom != 0 {
		return d.custom
	}
	return pbAPI.send0(pbAPI.clsNSPasteboard, pbAPI.selGeneralPasteboard)
}

func (d *darwinPasteboard) ChangeCount() (int64, bool) {
	if !loadDarwinClipboardAPI() {
		return 0, false
	}
	pbAPI.mu.Lock()
	defer pbAPI.mu.Unlock()
	var cnt int64
	var ok bool
	pbAPI.withPool(func() {
		pb := d.targetLocked()
		if pb == 0 {
			return
		}
		cnt = pbAPI.sendInt64(pb, pbAPI.selChangeCount)
		ok = true
	})
	return cnt, ok
}

func (d *darwinPasteboard) Read() (ClipboardItem, bool) {
	if !loadDarwinClipboardAPI() {
		return ClipboardItem{}, false
	}
	pbAPI.mu.Lock()
	defer pbAPI.mu.Unlock()
	var out ClipboardItem
	var ok bool
	pbAPI.withPool(func() {
		pb := d.targetLocked()
		if pb == 0 {
			return
		}
		cnt := pbAPI.sendInt64(pb, pbAPI.selChangeCount)
		typesArr := pbAPI.send0(pb, pbAPI.selTypes)
		if typesArr == 0 {
			return
		}
		n := pbAPI.sendUintptr(typesArr, pbAPI.selCount)
		if n == 0 || n > 128 {
			return
		}
		types := make([]string, 0, int(n))
		var hasText, hasPNG, hasTIFF bool
		for i := range n {
			ts := pbAPI.goStr(pbAPI.sendAtIndex(typesArr, pbAPI.selObjectAtIndex, i))
			if ts == "" {
				continue
			}
			types = append(types, ts)
			switch ts {
			case "public.utf8-plain-text":
				hasText = true
			case "public.png":
				hasPNG = true
			case "public.tiff":
				hasTIFF = true
			}
		}
		if ShouldIgnoreClipboardTypes(types) {
			return
		}
		// 优先读取纯文本；若为纯图片（截图/预览复制）则读取 PNG 或将 TIFF 转为 PNG
		if hasText {
			if data, good := pbAPI.nsDataBytes(pbAPI.sendObj(pb, pbAPI.selDataForType, pbAPI.nsStr("public.utf8-plain-text")), ClipboardMaxTextBytes); good {
				out = ClipboardItem{
					MIME:        ClipboardMIMEText,
					Data:        data,
					Hash:        ClipboardHash(ClipboardMIMEText, data),
					ChangeCount: cnt,
				}
				ok = true
				return
			}
		}
		if hasPNG {
			if data, good := pbAPI.nsDataBytes(pbAPI.sendObj(pb, pbAPI.selDataForType, pbAPI.nsStr("public.png")), ClipboardMaxImageBytes); good {
				out = ClipboardItem{
					MIME:        ClipboardMIMEImagePNG,
					Data:        data,
					Hash:        ClipboardHash(ClipboardMIMEImagePNG, data),
					ChangeCount: cnt,
				}
				ok = true
				return
			}
		}
		if hasTIFF && pbAPI.clsNSBitmapImageRep != 0 {
			tiffObj := pbAPI.sendObj(pb, pbAPI.selDataForType, pbAPI.nsStr("public.tiff"))
			if tiffObj != 0 && pbAPI.sendUintptr(tiffObj, pbAPI.selLength) <= ClipboardMaxImageBytes*4 {
				rep := pbAPI.sendObj(pbAPI.clsNSBitmapImageRep, pbAPI.selImageRepWithData, tiffObj)
				if rep != 0 {
					pngObj := pbAPI.sendRepPNG(rep, pbAPI.selRepUsingType, nsBitmapImageFileTypePNG, 0)
					if data, good := pbAPI.nsDataBytes(pngObj, ClipboardMaxImageBytes); good {
						out = ClipboardItem{
							MIME:        ClipboardMIMEImagePNG,
							Data:        data,
							Hash:        ClipboardHash(ClipboardMIMEImagePNG, data),
							ChangeCount: cnt,
						}
						ok = true
						return
					}
				}
			}
		}
	})
	return out, ok
}

func (d *darwinPasteboard) Write(item ClipboardItem) (int64, bool) {
	if !ValidateClipboardItem(item.MIME, item.Data) || !loadDarwinClipboardAPI() {
		return 0, false
	}
	var uti string
	switch item.MIME {
	case ClipboardMIMEText:
		uti = "public.utf8-plain-text"
	case ClipboardMIMEImagePNG:
		uti = "public.png"
	default:
		return 0, false
	}
	pbAPI.mu.Lock()
	defer pbAPI.mu.Unlock()
	var cnt int64
	var ok bool
	pbAPI.withPool(func() {
		pb := d.targetLocked()
		if pb == 0 {
			return
		}
		_ = pbAPI.sendInt64(pb, pbAPI.selClearContents)
		payload := pbAPI.nsDataFromBytes(item.Data)
		if payload == 0 {
			return
		}
		if !pbAPI.sendObjObjB(pb, pbAPI.selSetDataForType, payload, pbAPI.nsStr(uti)) {
			return
		}
		// 附带 Posse 自定义标记与 AutoGeneratedType，防止本机或其他剪贴板同步工具触发回环
		empty := pbAPI.nsDataFromBytes(nil)
		if empty != 0 {
			_ = pbAPI.sendObjObjB(pb, pbAPI.selSetDataForType, empty, pbAPI.nsStr(ClipboardRemoteMarkerUTI))
			_ = pbAPI.sendObjObjB(pb, pbAPI.selSetDataForType, empty, pbAPI.nsStr(ClipboardAutoGeneratedUTI))
		}
		cnt = pbAPI.sendInt64(pb, pbAPI.selChangeCount)
		ok = true
	})
	return cnt, ok
}
