package mygo

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/internal/platform"
	"github.com/egoist/mygo/internal/viewhost"
)

type fakeEmbedSurface struct {
	platform.Surface
	gotView uintptr
	wv      platform.WebView
	err     error
}

func (f *fakeEmbedSurface) EmbedView(view uintptr) (platform.WebView, error) {
	f.gotView = view
	return f.wv, f.err
}

type fakeEmbeddedWebView struct {
	platform.WebView
	closed int
}

func (f *fakeEmbeddedWebView) Close() { f.closed++ }

func TestPosseNativeViewHostWiring(t *testing.T) {
	if viewhost.Embed == nil {
		t.Fatal("viewhost.Embed must be wired by native_view.go")
	}

	const handle = uintptr(0x123456)
	wv := &fakeEmbeddedWebView{}
	surf := &fakeEmbedSurface{wv: wv}

	goneCalls := 0
	got := viewhost.Embed(surf, handle, func() {
		goneCalls++
		wv.Close()
	})
	if got != wv {
		t.Fatalf("Embed returned %v, want %v", got, wv)
	}
	if surf.gotView != handle {
		t.Fatalf("EmbedView got handle %#x, want %#x", surf.gotView, handle)
	}

	ReleaseNativeView(handle)
	if goneCalls != 1 || wv.closed != 1 {
		t.Fatalf("ReleaseNativeView called gone=%d closed=%d, want 1/1", goneCalls, wv.closed)
	}

	// 重复释放应幂等，不重复触发回调。
	ReleaseNativeView(handle)
	if goneCalls != 1 {
		t.Fatalf("second ReleaseNativeView called gone=%d, want 1", goneCalls)
	}

	// EmbedView 返回错误时返回 nil 且不登记泄露回调。
	errSurf := &fakeEmbedSurface{err: errors.New("closed")}
	if got := viewhost.Embed(errSurf, handle, func() { goneCalls++ }); got != nil {
		t.Fatalf("Embed on error returned %v, want nil", got)
	}
	ReleaseNativeView(handle)
	if goneCalls != 1 {
		t.Fatalf("failed Embed should not register gone callback, got %d", goneCalls)
	}
}
