//go:build darwin && !ios

package darwin

import (
	"testing"

	"github.com/ebitengine/purego/objc"
)

func TestPosseScreenShieldUsesNonactivatingPanel(t *testing.T) {
	load()
	withPool(func() {
		if objc.GetClass("MyGoScreenShieldWindow") == 0 {
			registerScreenShieldClasses()
		}

		cls := objc.GetClass("MyGoScreenShieldWindow")
		if cls == 0 {
			t.Fatal("MyGoScreenShieldWindow class not registered")
		}
		panelCls := objc.GetClass("NSPanel")
		if got := cls.SuperClass(); got != panelCls {
			t.Fatalf("MyGoScreenShieldWindow superclass = %v, want NSPanel (%v)", got, panelCls)
		}
		if screenShieldStyleMask&styleNonactivatingPanel == 0 {
			t.Fatalf("screenShieldStyleMask = %#x, missing styleNonactivatingPanel (%#x)", screenShieldStyleMask, styleNonactivatingPanel)
		}
		if screenShieldStyleMask&styleTitled != 0 {
			t.Fatalf("screenShieldStyleMask = %#x, must stay borderless (no styleTitled)", screenShieldStyleMask)
		}
	})
}

func TestPosseScreenShieldLocalInputFilter(t *testing.T) {
	const tag int64 = 0x504F53534544534B
	anchor := NSPoint{X: 100, Y: 100}
	hasAnchor := true

	// 手机远程注入的点击与大幅移动一律忽略，并同步刷新锚点，防止后续本机微震动误触。
	if trig, _ := shouldTriggerScreenShieldLocalInput(1, tag, tag, NSPoint{X: 500, Y: 400}, &anchor, &hasAnchor); trig {
		t.Fatal("remote click must be ignored")
	}
	if anchor.X != 500 || anchor.Y != 400 {
		t.Fatalf("anchor after remote click = %+v, want (500,400)", anchor)
	}
	if trig, _ := shouldTriggerScreenShieldLocalInput(5, tag, tag, NSPoint{X: 900, Y: 600}, &anchor, &hasAnchor); trig {
		t.Fatal("remote move must be ignored")
	}
	if anchor.X != 900 || anchor.Y != 600 {
		t.Fatalf("anchor after remote move = %+v, want (900,600)", anchor)
	}

	// 桌面轻微震动（低于阈值）不唤醒。
	if trig, _ := shouldTriggerScreenShieldLocalInput(5, 0, tag, NSPoint{X: 904, Y: 603}, &anchor, &hasAnchor); trig {
		t.Fatal("sub-threshold jitter must not trigger")
	}

	// 本机实体鼠标明显移动、滚动与点击应立即唤醒。
	if trig, clicked := shouldTriggerScreenShieldLocalInput(5, 0, tag, NSPoint{X: 925, Y: 600}, &anchor, &hasAnchor); !trig || clicked {
		t.Fatalf("physical move = (trig=%v, clicked=%v), want (true, false)", trig, clicked)
	}
	if trig, clicked := shouldTriggerScreenShieldLocalInput(22, 0, tag, NSPoint{X: 925, Y: 600}, &anchor, &hasAnchor); !trig || clicked {
		t.Fatalf("physical scroll = (trig=%v, clicked=%v), want (true, false)", trig, clicked)
	}
	if trig, clicked := shouldTriggerScreenShieldLocalInput(1, 0, tag, NSPoint{X: 925, Y: 600}, &anchor, &hasAnchor); !trig || !clicked {
		t.Fatalf("physical click = (trig=%v, clicked=%v), want (true, true)", trig, clicked)
	}

	// P1-1 回归：手机端拖拽（LeftMouseDragged=6）与松手（LeftMouseUp=2）同步刷新锚点，
	// 随后电脑端 1pt 鼠标微抖动不得误唤醒；实体鼠标拖拽超阈值则正常唤醒。
	if trig, _ := shouldTriggerScreenShieldLocalInput(6, tag, tag, NSPoint{X: 300, Y: 250}, &anchor, &hasAnchor); trig {
		t.Fatal("remote drag must be ignored")
	}
	if trig, _ := shouldTriggerScreenShieldLocalInput(2, tag, tag, NSPoint{X: 320, Y: 260}, &anchor, &hasAnchor); trig {
		t.Fatal("remote mouse up must be ignored")
	}
	if anchor.X != 320 || anchor.Y != 260 {
		t.Fatalf("anchor after remote drag/up = %+v, want (320,260)", anchor)
	}
	if trig, _ := shouldTriggerScreenShieldLocalInput(5, 0, tag, NSPoint{X: 321, Y: 260}, &anchor, &hasAnchor); trig {
		t.Fatal("1pt jitter after remote drag must not trigger")
	}
	if trig, clicked := shouldTriggerScreenShieldLocalInput(6, 0, tag, NSPoint{X: 345, Y: 260}, &anchor, &hasAnchor); !trig || clicked {
		t.Fatalf("physical drag = (trig=%v, clicked=%v), want (true, false)", trig, clicked)
	}

	// P1-1 回归：MyGoScreenShieldView 层过滤带远程标记的事件，防 localUnlocking 期间手机点击持续续期。
	if !shouldIgnoreScreenShieldViewEvent(tag, tag) {
		t.Fatal("shield view must ignore events carrying remote userData tag")
	}
	if shouldIgnoreScreenShieldViewEvent(0, tag) {
		t.Fatal("shield view must accept physical events with userData=0")
	}
}
