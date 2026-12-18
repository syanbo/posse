package ui

import (
	"testing"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/style"
)

type stubPlatformView uintptr

func (s stubPlatformView) NativeView() uintptr { return uintptr(s) }

type stubEmbeddedWebView struct {
	platform.WebView
	closed int
}

func (w *stubEmbeddedWebView) Close() { w.closed++ }

// TestPosseNativeViewReleaseAfterWindowClose 复现远程桌面次级窗口关闭路径：
// window.Closed 先执行 detachContent -> engine.close()（清空 e.nodes），随后 OnClosed 调
// ReleaseNativeView 触发 platformView.leave()，此时绝不能因 e.mark(e.root) 越界 panic 拖垮整个应用。
func TestPosseNativeViewReleaseAfterWindowClose(t *testing.T) {
	var capturedGone func()
	wv := &stubEmbeddedWebView{}

	tt := NewTester(func() {
		NativeView(stubPlatformView(0xdeadbeef)).Style(style.Width(200), style.Height(120))
	}, 320, 200)
	tt.h.plat.embed = func(_ uintptr, gone func()) platform.WebView {
		capturedGone = gone
		return wv
	}
	tt.Frame()
	if capturedGone == nil {
		// 首次 NewTester 构造时的首帧早于 tt.h.plat.embed 赋值，重新触发一帧以挂载 embed。
		tt.Resize(321, 200)
		tt.Frame()
	}
	if capturedGone == nil {
		t.Fatal("expected NativeView to register gone callback")
	}

	// 模拟次级窗口关闭：detachContent 先关停 engine 并清空 e.nodes。
	tt.Close()

	// 随后 win.OnClosed 调用 ReleaseNativeView -> platformView.leave()，不应 panic。
	capturedGone()
	if wv.closed != 1 {
		t.Fatalf("expected embedded webview closed once, got %d", wv.closed)
	}
}
