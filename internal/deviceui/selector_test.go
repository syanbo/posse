package deviceui

import (
	"errors"
	"testing"
)

func TestContentTagStabilityAndSensitivity(t *testing.T) {
	base := &Observation{
		Source:            "uiautomation",
		Width:             1080,
		Height:            2400,
		ForegroundPackage: "com.demo.app",
		Nodes: []Node{
			{Ref: "e1", Type: "TextView", Text: "12:01", Bounds: Rect{Left: 20, Top: 10, Right: 120, Bottom: 50}},
			{Ref: "e2", Type: "Button", Text: "Login", Bounds: Rect{Left: 100, Top: 500, Right: 980, Bottom: 620}, Traits: []string{"clickable"}},
		},
	}
	tag1 := ContentTag(base)
	if len(tag1) != 16 {
		t.Fatalf("ContentTag length = %d (%q), want 16", len(tag1), tag1)
	}

	// 时钟变化不影响 ContentTag。
	clockChanged := *base
	clockChanged.Nodes = []Node{
		{Ref: "e1", Type: "TextView", Text: "12:02", Bounds: Rect{Left: 20, Top: 10, Right: 120, Bottom: 50}},
		base.Nodes[1],
	}
	if tag2 := ContentTag(&clockChanged); tag2 != tag1 {
		t.Fatalf("volatile clock should not change ContentTag: %q != %q", tag2, tag1)
	}

	// 列表滚动位移 1px 必须改变 ContentTag。
	moved := *base
	moved.Nodes = []Node{
		base.Nodes[0],
		{Ref: "e2", Type: "Button", Text: "Login", Bounds: Rect{Left: 100, Top: 501, Right: 980, Bottom: 621}, Traits: []string{"clickable"}},
	}
	if tag3 := ContentTag(&moved); tag3 == tag1 {
		t.Fatalf("expected coordinate move to change ContentTag, still %q", tag3)
	}

	// OCR 或 Partial 快照不生成 ContentTag。
	ocrObs := *base
	ocrObs.Source = "ax+ocr"
	if got := ContentTag(&ocrObs); got != "" {
		t.Fatalf("expected empty tag for OCR source, got %q", got)
	}
	partialObs := *base
	partialObs.Partial = true
	if got := ContentTag(&partialObs); got != "" {
		t.Fatalf("expected empty tag for partial snapshot, got %q", got)
	}
}

func TestSelectDisambiguationStrictAndIfTag(t *testing.T) {
	obs := &Observation{
		Source:            "uiautomation",
		Width:             1080,
		Height:            2400,
		ForegroundPackage: "com.demo.app",
		Nodes: []Node{
			// 标题 TextView（非 clickable，且不在非全屏 clickable 父容器内）
			{Ref: "e1", Type: "TextView", Text: "登录", Bounds: Rect{Left: 100, Top: 120, Right: 300, Bottom: 200}},
			// 按钮内 TextView（自身无 clickable，但中心在下方按钮父容器内）
			{Ref: "e2", Type: "TextView", Text: "登录", Bounds: Rect{Left: 420, Top: 920, Right: 660, Bottom: 980}},
		},
		AllNodes: []Node{
			{Type: "FrameLayout", Bounds: Rect{Left: 0, Top: 0, Right: 1080, Bottom: 2400}, Traits: []string{"clickable"}},
			{Type: "LinearLayout", Bounds: Rect{Left: 100, Top: 880, Right: 980, Bottom: 1020}, Traits: []string{"clickable"}},
			{Ref: "e1", Type: "TextView", Text: "登录", Bounds: Rect{Left: 100, Top: 120, Right: 300, Bottom: 200}},
			{Ref: "e2", Type: "TextView", Text: "登录", Bounds: Rect{Left: 420, Top: 920, Right: 660, Bottom: 980}},
		},
	}
	obs.Tag = ContentTag(obs)

	// 几何包含消歧应唯一选中按钮内 e2，即便在 strict 模式下也不歧义。
	res, err := Select(obs, SelectOptions{
		Condition: Condition{Text: "登录"},
		Strict:    true,
		IfTag:     obs.Tag,
	})
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if res.Node.Ref != "e2" || res.Ambiguous {
		t.Fatalf("expected unique e2 via clickable parent containment, got %+v", res)
	}

	// 两个同等可点击的“删除”按钮：非 strict 选首个并带 ambiguous 警告；strict 报错；显式 --index 放行。
	dupObs := &Observation{
		Source: "uiautomation",
		Width:  1080,
		Height: 2400,
		Nodes: []Node{
			{Ref: "e1", Type: "Button", Text: "删除", Bounds: Rect{Left: 800, Top: 200, Right: 1000, Bottom: 280}, Traits: []string{"clickable"}},
			{Ref: "e2", Type: "Button", Text: "删除", Bounds: Rect{Left: 800, Top: 400, Right: 1000, Bottom: 480}, Traits: []string{"clickable"}},
		},
	}
	nonStrict, err := Select(dupObs, SelectOptions{Condition: Condition{Text: "删除"}})
	if err != nil || nonStrict.Node.Ref != "e1" || !nonStrict.Ambiguous || nonStrict.CandidateCount != 2 {
		t.Fatalf("unexpected non-strict ambiguous result: %+v err=%v", nonStrict, err)
	}
	if _, err := Select(dupObs, SelectOptions{Condition: Condition{Text: "删除"}, Strict: true}); err == nil {
		t.Fatal("expected ambiguous_selector under strict mode")
	} else {
		var ae *ActionError
		if !errors.As(err, &ae) || ae.Code != ErrCodeAmbiguousSelector || len(ae.Candidates) != 2 {
			t.Fatalf("unexpected strict error: %#v", err)
		}
	}
	indexed, err := Select(dupObs, SelectOptions{Condition: Condition{Text: "删除"}, Strict: true, Index: 1, HasIndex: true})
	if err != nil || indexed.Node.Ref != "e2" || indexed.Ambiguous {
		t.Fatalf("expected --index 1 to pick e2 cleanly, got %+v err=%v", indexed, err)
	}

	// 禁用节点：strict 默认拒绝，--allow-disabled 放行。
	disObs := &Observation{
		Source: "uiautomation",
		Width:  1080,
		Height: 2400,
		Nodes: []Node{
			{Ref: "e1", Type: "Button", Text: "提交", Bounds: Rect{Left: 100, Top: 800, Right: 980, Bottom: 900}, Traits: []string{"clickable", "disabled"}},
		},
	}
	if _, err := Select(disObs, SelectOptions{Condition: Condition{Text: "提交"}, Strict: true}); err == nil {
		t.Fatal("expected element_disabled under strict mode")
	}
	if allowed, err := Select(disObs, SelectOptions{Condition: Condition{Text: "提交"}, Strict: true, AllowDisabled: true}); err != nil || allowed.Node.Ref != "e1" {
		t.Fatalf("expected AllowDisabled to pass, got %+v err=%v", allowed, err)
	}

	// 错误的 IfTag 报 snapshot_changed。
	if _, err := Select(obs, SelectOptions{Condition: Condition{Text: "登录"}, IfTag: "0000000000000000"}); err == nil {
		t.Fatal("expected snapshot_changed on mismatched if-tag")
	} else {
		var ae *ActionError
		if !errors.As(err, &ae) || ae.Code != ErrCodeSnapshotChanged {
			t.Fatalf("unexpected if-tag error: %#v", err)
		}
	}
}

func TestVerifyRefTarget(t *testing.T) {
	prev := Node{Ref: "e3", Type: "Button", Text: "Save", Bounds: Rect{Left: 100, Top: 500, Right: 300, Bottom: 580}}
	curOK := &Observation{
		Nodes: []Node{
			{Ref: "e4", Type: "Button", Text: "Save", Bounds: Rect{Left: 102, Top: 503, Right: 302, Bottom: 583}},
		},
	}
	got, err := VerifyRefTarget(prev, curOK, DefaultStabilityTolerancePx)
	if err != nil || got.Bounds.Left != 102 {
		t.Fatalf("expected shifted-within-tolerance match, got %+v err=%v", got, err)
	}

	curMoved := &Observation{
		Nodes: []Node{
			{Ref: "e4", Type: "Button", Text: "Save", Bounds: Rect{Left: 100, Top: 700, Right: 300, Bottom: 780}},
		},
	}
	if _, err := VerifyRefTarget(prev, curMoved, DefaultStabilityTolerancePx); err == nil {
		t.Fatal("expected snapshot_changed when ref target moved beyond tolerance")
	}
}
