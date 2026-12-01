//go:build darwin

package app

import (
	"bytes"
	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"posse/internal/androiddevice"
	"runtime"
	"testing"
)

func TestAndroidClipboardReadsBoundedNSData(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))
	// 测试只构造内存中的 NSData，不接触用户的系统剪贴板。
	for _, size := range []int{0, 17, androiddevice.MaxClipboardImage + 1} {
		src := bytes.Repeat([]byte{0x99}, size)
		var p *byte
		if len(src) > 0 {
			p = &src[0]
		}
		data := objc.ID(objc.GetClass("NSData")).Send(objc.RegisterName("dataWithBytes:length:"), p, len(src))
		got, err := androidPNGBytes(data)
		if size > androiddevice.MaxClipboardImage {
			if err != errAndroidClipboardImageSize || len(got) != 0 {
				t.Fatal("unbounded clipboard was read")
			}
			continue
		}
		if err != nil || !bytes.Equal(got, src) {
			t.Fatal("failed to read bounded native data", err)
		}
	}
}
