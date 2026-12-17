package deskclient

import (
	"testing"
	"time"

	"posse/internal/desk"
)

func TestDragOutTrackerStateMachine(t *testing.T) {
	var tr dragOutTracker
	now := time.Now()
	offer := &desk.DragSourceOffer{
		Token:       "drg_abc",
		ChangeCount: 12,
		Items:       []desk.DragSourceItem{{Index: 0, Name: "demo.pdf", UTI: "com.adobe.pdf"}},
	}

	// 1. 未按左键时到达的报价必须被忽略（防止松手后网络延迟污染下次拖动）
	tr.SetOffer(offer)
	if wantProbe, trig := tr.OnDragged(-10, 100, 1000, 800, now); wantProbe || trig != nil {
		t.Fatalf("without leftDown got (%v, %v)", wantProbe, trig)
	}

	// 2. 按下左键，小幅抖动（<6px）不发探测
	tr.OnLeftDown(100, 100)
	if wantProbe, trig := tr.OnDragged(103, 102, 1000, 800, now); wantProbe || trig != nil {
		t.Fatalf("small jitter got (%v, %v)", wantProbe, trig)
	}

	// 3. 拖动超过 6px 触发首轮 drag_probe；窗口内继续拖动不再重复发 probe
	if wantProbe, trig := tr.OnDragged(120, 100, 1000, 800, now); !wantProbe || trig != nil {
		t.Fatalf("first drag >=6px got (%v, %v), want probe", wantProbe, trig)
	}
	if wantProbe, trig := tr.OnDragged(200, 100, 1000, 800, now.Add(50*time.Millisecond)); wantProbe || trig != nil {
		t.Fatalf("in-window drag after probe got (%v, %v)", wantProbe, trig)
	}

	// 4. 收到远端报价后，若仍在窗口内拖动不触发；一旦越过窗口边缘立刻触发拖出
	tr.SetOffer(offer)
	if wantProbe, trig := tr.OnDragged(998, 400, 1000, 800, now.Add(60*time.Millisecond)); wantProbe || trig != nil {
		t.Fatalf("inside window with offer got (%v, %v)", wantProbe, trig)
	}
	wantProbe, trig := tr.OnDragged(1005, 400, 1000, 800, now.Add(70*time.Millisecond))
	if wantProbe || trig == nil || trig.Token != "drg_abc" {
		t.Fatalf("edge crossing got (%v, %+v), want trigger drg_abc", wantProbe, trig)
	}

	// 5. 触发一次后同一手势不可重复触发
	if wantProbe, trig := tr.OnDragged(1020, 400, 1000, 800, now.Add(80*time.Millisecond)); wantProbe || trig != nil {
		t.Fatalf("duplicate trigger after consume got (%v, %v)", wantProbe, trig)
	}

	// 6. 靠边快速拖出：在报价到达前已越过边缘，最多按 40ms 冷却补发探测至 3 次，报价一到立即触发
	tr.OnLeftDown(5, 300)
	if wantProbe, _ := tr.OnDragged(-5, 300, 1000, 800, now); !wantProbe {
		t.Fatal("expected edge probe #1")
	}
	if wantProbe, _ := tr.OnDragged(-10, 300, 1000, 800, now.Add(10*time.Millisecond)); wantProbe {
		t.Fatal("expected cooldown suppression before 40ms")
	}
	if wantProbe, _ := tr.OnDragged(-15, 300, 1000, 800, now.Add(45*time.Millisecond)); !wantProbe {
		t.Fatal("expected edge probe #2 after cooldown")
	}
	if wantProbe, _ := tr.OnDragged(-20, 300, 1000, 800, now.Add(90*time.Millisecond)); !wantProbe {
		t.Fatal("expected edge probe #3 after cooldown")
	}
	if wantProbe, _ := tr.OnDragged(-25, 300, 1000, 800, now.Add(200*time.Millisecond)); wantProbe {
		t.Fatal("expected probes capped at 3 for non-file window drags")
	}
	tr.SetOffer(offer)
	if _, trig := tr.OnDragged(-30, 300, 1000, 800, now.Add(210*time.Millisecond)); trig == nil {
		t.Fatal("expected immediate trigger once late offer arrives outside edge")
	}

	// 7. 窗口内松手必须清空报价，防止下一次普通拖动误触发
	tr.OnLeftDown(100, 100)
	tr.SetOffer(offer)
	tr.OnLeftUp()
	tr.OnLeftDown(100, 100)
	if _, trig := tr.OnDragged(-10, 100, 1000, 800, now); trig != nil {
		t.Fatalf("stale offer triggered after mouseUp: %+v", trig)
	}
}
