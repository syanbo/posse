//go:build !mygo_noinspector

package ui

import (
	"testing"

	"github.com/egoist/mygo/internal/platform"
)

// TestInspectPickKeyYieldsToFocusedHandler 验证启用 DevTools 检查器时，⇧⌘C（非 macOS 为 Ctrl+Shift+C）
// 先交由聚焦控件处理；聚焦控件消费时不开检查器，未消费时回退打开检查器拾取。Posse。
func TestInspectPickKeyYieldsToFocusedHandler(t *testing.T) {
	consume := true
	consumedCount := 0
	tt := NewTester(func(c *Context) {
		Box(c.Key("term")).Fill().AutoFocus().HandleInput(func(ev InputEvent) bool {
			if ev.Kind == InputKeyDown && ev.Key == KeyC && consume {
				consumedCount++
				return true
			}
			return false
		})
	}, 400, 300)
	tt.rt.insp.enabled = true
	tt.Frame()

	mods := Ctrl | Shift
	if platform.MacKeys {
		mods = Super | Shift
	}

	// 1. 聚焦控件消费 ⇧⌘C 时，不打开检查器。
	tt.Key(mods, KeyC)
	tt.Frame()
	if consumedCount != 1 {
		t.Fatalf("focused handler consumed %d times, want 1", consumedCount)
	}
	if tt.rt.insp.open || tt.rt.insp.picking {
		t.Fatalf("inspector should stay closed when focused handler consumes key: open=%v picking=%v", tt.rt.insp.open, tt.rt.insp.picking)
	}

	// 2. 聚焦控件不消费时，回退打开检查器并进入拾取模式。
	consume = false
	tt.Key(mods, KeyC)
	tt.Frame()
	if !tt.rt.insp.open || !tt.rt.insp.picking {
		t.Fatalf("inspector should open and pick when focused handler declines key: open=%v picking=%v", tt.rt.insp.open, tt.rt.insp.picking)
	}
}
