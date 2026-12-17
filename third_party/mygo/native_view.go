package mygo

import (
	"sync"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/internal/viewhost"
)

// Posse：补齐裁剪上游 native/ 后缺失的 viewhost.Embed 接线，供 macOS 远程桌面等原生 NSView
// 通过 ui.NativeView 零拷贝嵌入窗口，并在视图销毁前主动通知宿主窗口摘除并释放引用。
var nativeViewHost struct {
	mu   sync.Mutex
	gone map[uintptr][]func()
}

func init() {
	viewhost.Embed = embedNativeView
}

func embedNativeView(s platform.Surface, view uintptr, gone func()) platform.WebView {
	if s == nil || view == 0 {
		return nil
	}
	vs, ok := s.(platform.ViewSurface)
	if !ok {
		return nil
	}
	wv, err := vs.EmbedView(view)
	if err != nil || wv == nil {
		return nil
	}
	if gone != nil {
		nativeViewHost.mu.Lock()
		if nativeViewHost.gone == nil {
			nativeViewHost.gone = map[uintptr][]func(){}
		}
		nativeViewHost.gone[view] = append(nativeViewHost.gone[view], gone)
		nativeViewHost.mu.Unlock()
	}
	return wv
}

// ReleaseNativeView 通知所有托管过 view 的窗口立即摘除该原生视图并释放其宿主引用。
// 必须在主线程调用（或在已停止事件循环的单测中调用），与 EmbedView 的 retain 配对。
func ReleaseNativeView(view uintptr) {
	if view == 0 {
		return
	}
	nativeViewHost.mu.Lock()
	cbs := nativeViewHost.gone[view]
	delete(nativeViewHost.gone, view)
	nativeViewHost.mu.Unlock()
	for _, fn := range cbs {
		fn()
	}
}
