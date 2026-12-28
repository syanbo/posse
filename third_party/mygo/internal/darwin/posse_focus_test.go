//go:build darwin && !ios

package darwin

import (
	"os"
	"testing"
)

func TestPosseShouldRestoreSurfaceResponder(t *testing.T) {
	load()
	withPool(func() {
		container := msgInitRect(send(class("NSView"), "alloc"), sel("initWithFrame:"), NSRect{Size: NSSize{200, 100}})
		defer release(container)
		surfView := msgInitRect(send(class("NSView"), "alloc"), sel("initWithFrame:"), NSRect{Size: NSSize{200, 100}})
		defer release(surfView)
		child := msgInitRect(send(class("NSView"), "alloc"), sel("initWithFrame:"), NSRect{Size: NSSize{100, 50}})
		defer release(child)
		send(container, "addSubview:", uintptr(child))

		fakeWin := id(0x1234)
		w := &window{win: fakeWin, surface: &surface{view: surfView}}

		if !w.shouldRestoreSurfaceResponder(0) {
			t.Fatal("nil firstResponder should restore surface")
		}
		if !w.shouldRestoreSurfaceResponder(fakeWin) {
			t.Fatal("window itself as firstResponder should restore surface")
		}
		if w.shouldRestoreSurfaceResponder(surfView) {
			t.Fatal("surface view itself should not trigger restore")
		}
		// 脱离窗口的视图应交回 surface。
		if !w.shouldRestoreSurfaceResponder(child) {
			t.Fatal("detached view (window != w.win) should restore surface")
		}
		// 父容器隐藏后，子视图（如隐藏 WebView）也应交回 surface。
		w.win = 0
		if w.shouldRestoreSurfaceResponder(child) {
			t.Fatal("visible view matching w.win should keep keyboard focus")
		}
		send(container, "setHidden:", 1)
		if !w.shouldRestoreSurfaceResponder(child) {
			t.Fatal("hidden ancestor view should restore surface")
		}
	})
}

func TestPosseSuppressForeground(t *testing.T) {
	load()
	withPool(func() {
		var nilBackend *Backend
		if nilBackend.suppressForeground() {
			t.Fatal("nil backend should not suppress foreground")
		}

		app := send(class("NSApplication"), "sharedApplication")
		if (&Backend{app: app, background: false}).suppressForeground() {
			t.Fatal("non-background backend should not suppress foreground")
		}
		if (&Backend{app: 0, background: true}).suppressForeground() {
			t.Fatal("backend without NSApplication should not suppress foreground")
		}
		got := (&Backend{app: app, background: true}).suppressForeground()
		want := !sendBool(app, "isActive")
		if front := send(workspace(), "frontmostApplication"); front != 0 {
			want = sendInt(front, "processIdentifier") != os.Getpid()
		}
		if got != want {
			t.Fatalf("suppressForeground() = %v, want %v", got, want)
		}
	})
}
