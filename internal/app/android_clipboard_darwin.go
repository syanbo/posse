//go:build darwin

package app

import (
	"github.com/ebitengine/purego/objc"
	"posse/internal/androiddevice"
)

// 由界面主线程调用，只在系统的更改计数递增后才向剪贴板请求实际内容。
func androidMacClipboardRevision() int64 {
	board := objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard"))
	return int64(board.Send(objc.RegisterName("changeCount")))
}

func androidMacClipboardImage() ([]byte, error) {
	send := func(id objc.ID, selector string, args ...any) objc.ID {
		return id.Send(objc.RegisterName(selector), args...)
	}
	name := func(s string) objc.ID { return send(objc.ID(objc.GetClass("NSString")), "stringWithUTF8String:", s) }
	board := send(objc.ID(objc.GetClass("NSPasteboard")), "generalPasteboard")
	data := send(board, "dataForType:", name("public.png"))
	for _, uti := range []string{"public.tiff", "public.jpeg", "public.heic", "com.compuserve.gif", "org.webmproject.webp"} {
		if data != 0 {
			break
		}
		original := send(board, "dataForType:", name(uti))
		if original == 0 {
			continue
		}
		rep := send(objc.ID(objc.GetClass("NSBitmapImageRep")), "imageRepWithData:", original)
		if rep != 0 {
			data = send(rep, "representationUsingType:properties:", 4, send(objc.ID(objc.GetClass("NSDictionary")), "dictionary"))
		}
	}
	return androidPNGBytes(data)
}

func androidPNGBytes(data objc.ID) ([]byte, error) {
	if data == 0 {
		return nil, nil
	}
	length := uint64(data.Send(objc.RegisterName("length")))
	if length > androiddevice.MaxClipboardImage {
		return nil, errAndroidClipboardImageSize
	}
	if length == 0 {
		return nil, nil
	}
	png := make([]byte, length)
	data.Send(objc.RegisterName("getBytes:length:"), &png[0], len(png))
	return png, nil
}
