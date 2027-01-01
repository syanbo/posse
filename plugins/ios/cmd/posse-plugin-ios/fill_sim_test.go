package main

import (
	"context"
	"errors"
	"image"
	"testing"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iossim"
)

type fakeSimFillSession struct {
	inputBounds      deviceui.Rect
	inputText        string
	inputTraits      []string
	pasteMenuVisible bool
	allowSheet       bool
	cmdVWorks        bool
	pasteMenuWorks   bool
	focusAfterTaps   int // 需要点击目标输入框几次才真正接收键盘输入
	tapCountOnInput  int
	clipboard        string
	taps             []image.Point
	keys             []uint32
	chords           [][2]uint32
	typed            []string
	observeErr       error
	observePartial   bool
	observeNil       bool
	observeErrAfter  int
	observePartAfter int
	observeCalls     int
}

func (f *fakeSimFillSession) Touch(action iossim.TouchAction, x, y, _, _ int) error {
	if action != iossim.TouchUp {
		return nil
	}
	pt := image.Pt(x, y)
	f.taps = append(f.taps, pt)

	// 命中「允许粘贴」弹窗
	if f.allowSheet && pt.X >= 300 && pt.X <= 700 && pt.Y >= 1300 && pt.Y <= 1450 {
		f.allowSheet = false
		if f.clipboard != "" {
			f.inputText = f.clipboard
		}
		return nil
	}
	// 命中「粘贴」原生编辑菜单
	if f.pasteMenuVisible && pt.X >= 144 && pt.X <= 330 && pt.Y >= 2194 && pt.Y <= 2326 {
		f.pasteMenuVisible = false
		if f.pasteMenuWorks && f.clipboard != "" {
			f.inputText = f.clipboard
		}
		return nil
	}
	// 点击目标输入框
	if rectContainsPoint(f.inputBounds, pt) {
		f.tapCountOnInput++
		// 模拟 iOS：已聚焦后再次点输入框弹出「粘贴」菜单
		if f.tapCountOnInput >= 2 && f.clipboard != "" {
			f.pasteMenuVisible = true
		}
	}
	return nil
}

func (f *fakeSimFillSession) Key(usage uint32) error {
	f.keys = append(f.keys, usage)
	return nil
}

func (f *fakeSimFillSession) KeyChord(mods []uint32, usage uint32) error {
	var mod uint32
	if len(mods) > 0 {
		mod = mods[0]
	}
	f.chords = append(f.chords, [2]uint32{mod, usage})
	if mod == 0xE3 && usage == 0x19 {
		if f.cmdVWorks && f.clipboard != "" {
			f.inputText = f.clipboard
		}
	}
	return nil
}

func (f *fakeSimFillSession) TypeTextFast(text string) (bool, error) {
	if !iossim.IsFastASCIIText(text) {
		return false, nil
	}
	f.typed = append(f.typed, text)
	if f.focusAfterTaps <= 0 || f.tapCountOnInput >= f.focusAfterTaps {
		f.inputText = text
	}
	return true, nil
}

func (f *fakeSimFillSession) CopyPasteboard(_ context.Context, text string) error {
	f.clipboard = text
	return nil
}

func (f *fakeSimFillSession) TrySetFocusedAXValue(_ string) bool {
	return false
}

func (f *fakeSimFillSession) Observe(_ context.Context) (*deviceui.Observation, error) {
	f.observeCalls++
	if f.observeErr != nil && (f.observeErrAfter == 0 || f.observeCalls >= f.observeErrAfter) {
		return nil, f.observeErr
	}
	if f.observeNil {
		return nil, nil
	}
	traits := append([]string{"clickable", "editable"}, f.inputTraits...)
	nodes := []deviceui.Node{
		{Ref: "e1", Type: "text", Text: "一只妹", Bounds: deviceui.Rect{Left: 148, Top: 202, Right: 288, Bottom: 266}},
		{Ref: "e15", Type: "input", Text: f.inputText, Bounds: f.inputBounds, Traits: traits},
	}
	if f.pasteMenuVisible {
		nodes = append(nodes, deviceui.Node{
			Ref: "e16", Type: "text", Text: "粘贴", Bounds: deviceui.Rect{Left: 144, Top: 2194, Right: 330, Bottom: 2326},
		})
	}
	if f.allowSheet {
		nodes = append(nodes, deviceui.Node{
			Ref: "e17", Type: "button", Text: "允许粘贴", Bounds: deviceui.Rect{Left: 300, Top: 1300, Right: 700, Bottom: 1450}, Traits: []string{"clickable"},
		})
	}
	partial := f.observePartial || (f.observePartAfter > 0 && f.observeCalls >= f.observePartAfter)
	return &deviceui.Observation{
		Width:    1206,
		Height:   2622,
		Partial:  partial,
		Nodes:    nodes,
		AllNodes: nodes,
	}, nil
}

func TestPerformIOSFillVerified_ChineseEditMenuFallback(t *testing.T) {
	sess := &fakeSimFillSession{
		inputBounds:    deviceui.Rect{Left: 180, Top: 2342, Right: 843, Bottom: 2472},
		inputText:      "请输入新消息",
		cmdVWorks:      false, // 模拟 Flutter 忽略 ⌘V
		pasteMenuWorks: true,
	}
	target := sess.inputBounds.Center()
	_, err := performIOSFillVerified(context.Background(), sess, simFillOptions{
		Target:     &target,
		Width:      1206,
		Height:     2622,
		Text:       "哈哈哈",
		PressEnter: true,
	})
	if err != nil {
		t.Fatalf("expected Chinese paste-menu fallback to succeed, got err: %v", err)
	}
	if sess.inputText != "哈哈哈" {
		t.Fatalf("inputText = %q, want 哈哈哈", sess.inputText)
	}
	if len(sess.keys) == 0 || sess.keys[len(sess.keys)-1] != iossim.HIDKeyEnter {
		t.Fatalf("expected Enter key after verified paste, keys=%v", sess.keys)
	}
}

func TestPerformIOSFillVerified_ChineseFailureDoesNotPressEnter(t *testing.T) {
	sess := &fakeSimFillSession{
		inputBounds:    deviceui.Rect{Left: 180, Top: 2342, Right: 843, Bottom: 2472},
		inputText:      "请输入新消息",
		cmdVWorks:      false,
		pasteMenuWorks: false, // 模拟粘贴彻底失败
	}
	target := sess.inputBounds.Center()
	_, err := performIOSFillVerified(context.Background(), sess, simFillOptions{
		Target:     &target,
		Width:      1206,
		Height:     2622,
		Text:       "哈哈哈",
		PressEnter: true,
	})
	if err == nil {
		t.Fatal("expected error when text injection fails verification")
	}
	for _, k := range sess.keys {
		if k == iossim.HIDKeyEnter {
			t.Fatalf("Enter must NOT be pressed when text injection failed, keys=%v", sess.keys)
		}
	}
}

func TestPerformIOSFillVerified_AllowPastePermissionSheet(t *testing.T) {
	sess := &fakeSimFillSession{
		inputBounds: deviceui.Rect{Left: 180, Top: 2342, Right: 843, Bottom: 2472},
		inputText:   "请输入新消息",
		allowSheet:  true,
	}
	target := sess.inputBounds.Center()
	_, err := performIOSFillVerified(context.Background(), sess, simFillOptions{
		Target:     &target,
		Width:      1206,
		Height:     2622,
		Text:       "测试消息",
		PressEnter: false,
	})
	if err != nil {
		t.Fatalf("expected Allow Paste auto-accept to succeed, got %v", err)
	}
	if sess.inputText != "测试消息" {
		t.Fatalf("inputText = %q, want 测试消息", sess.inputText)
	}
}

func TestPerformIOSFillVerified_CoordMissFails(t *testing.T) {
	sess := &fakeSimFillSession{
		inputBounds: deviceui.Rect{Left: 180, Top: 2342, Right: 843, Bottom: 2472},
		inputText:   "请输入新消息",
	}
	miss := image.Pt(100, 100)
	_, err := performIOSFillVerified(context.Background(), sess, simFillOptions{
		Target:        &miss,
		Width:         1206,
		Height:        2622,
		Text:          "https://example.com",
		PressEnter:    true,
		TargetByCoord: true,
	})
	if err == nil {
		t.Fatal("expected coordinate miss on page with editable input to fail loudly")
	}
	if len(sess.typed) != 0 || len(sess.keys) != 0 {
		t.Fatalf("expected no typing/enter on focus failure, typed=%v keys=%v", sess.typed, sess.keys)
	}
}

func TestPerformIOSFillVerified_ASCIIFocusRetry(t *testing.T) {
	sess := &fakeSimFillSession{
		inputBounds:    deviceui.Rect{Left: 180, Top: 2342, Right: 843, Bottom: 2472},
		inputText:      "请输入新消息",
		focusAfterTaps: 2, // 模拟首次点击未完成聚焦，二次点击成功
	}
	pt := image.Pt(386, 2408)
	_, err := performIOSFillVerified(context.Background(), sess, simFillOptions{
		Target:        &pt,
		Width:         1206,
		Height:        2622,
		Text:          "https://www.laoyuegou.com",
		PressEnter:    true,
		TargetByCoord: true,
	})
	if err != nil {
		t.Fatalf("expected ASCII focus retry to succeed, got %v", err)
	}
	if sess.inputText != "https://www.laoyuegou.com" {
		t.Fatalf("inputText = %q, want URL", sess.inputText)
	}
}

func TestPerformIOSFillVerified_PasswordSkipsReadBack(t *testing.T) {
	sess := &fakeSimFillSession{
		inputBounds: deviceui.Rect{Left: 180, Top: 1200, Right: 843, Bottom: 1300},
		inputText:   "",
		inputTraits: []string{"password"},
	}
	pt := sess.inputBounds.Center()
	var pasteWrites []string
	isPW, err := performIOSFillVerified(context.Background(), sess, simFillOptions{
		Target:     &pt,
		Width:      1206,
		Height:     2622,
		Text:       "s3cr3t中文",
		PressEnter: true,
		OnPasteboardWrite: func(txt string) {
			pasteWrites = append(pasteWrites, txt)
		},
	})
	if err != nil {
		t.Fatalf("password fill should skip plaintext read-back verification, got %v", err)
	}
	if !isPW {
		t.Fatal("expected password fill to report isPassword=true back to caller")
	}
	// 密码框走剪贴板后必须立即清空模拟器剪贴板并通知回声抑制，防止泄露到宿主机 Mac 剪贴板。
	if sess.clipboard != "" {
		t.Fatalf("expected simulator clipboard cleared after password paste, got %q", sess.clipboard)
	}
	if len(pasteWrites) < 2 || pasteWrites[0] != "s3cr3t中文" || pasteWrites[len(pasteWrites)-1] != "" {
		t.Fatalf("unexpected OnPasteboardWrite calls: %v", pasteWrites)
	}
	if len(sess.keys) == 0 || sess.keys[len(sess.keys)-1] != iossim.HIDKeyEnter {
		t.Fatalf("expected Enter key for password fill, keys=%v", sess.keys)
	}
}

func TestFillSimReviewRegressions(t *testing.T) {
	// 1. --clear 假阳性防护：原值 "hello world" 目标 "hello" 若未清空不得误判成功
	if verifySimFillResult("hello world", "hello world", "hello", true) {
		t.Fatal("clearFirst must fail when old text remained intact")
	}
	if verifySimFillResult("hello world", "hello worldhello", "hello", true) {
		t.Fatal("clearFirst must fail when old text remained prefixed")
	}
	if !verifySimFillResult("hello world", "hello", "hello", true) {
		t.Fatal("clearFirst should pass when replaced with exact target")
	}
	if verifySimFillResult("abc", "abc", "", true) {
		t.Fatal("clearFirst with empty wantText must verify field became empty")
	}
	if !verifySimFillResult("abc", "", "", true) {
		t.Fatal("clearFirst with empty wantText should pass when field is empty")
	}

	// 2. 多行大输入框内部浮出的紧凑「粘贴」按钮应命中；远端无关「Paste」业务按钮必须忽略
	multiline := deviceui.Rect{Left: 40, Top: 400, Right: 1160, Bottom: 1800}
	obs := &deviceui.Observation{
		Width:  1206,
		Height: 2622,
		Nodes: []deviceui.Node{
			{Ref: "e1", Type: "input", Bounds: multiline, Traits: []string{"editable"}},
			{Ref: "e2", Type: "button", Text: "粘贴", Bounds: deviceui.Rect{Left: 200, Top: 600, Right: 340, Bottom: 680}},
		},
	}
	if btn := findEditMenuAction(obs, multiline, "粘贴", "Paste"); btn == nil || btn.Ref != "e2" {
		t.Fatalf("expected compact in-box paste menu on multiline input, got %+v", btn)
	}
	farObs := &deviceui.Observation{
		Width:  1206,
		Height: 2622,
		Nodes: []deviceui.Node{
			{Ref: "e1", Type: "input", Bounds: deviceui.Rect{Left: 100, Top: 2200, Right: 900, Bottom: 2300}, Traits: []string{"editable"}},
			{Ref: "e2", Type: "button", Text: "Paste", Bounds: deviceui.Rect{Left: 900, Top: 100, Right: 1100, Bottom: 180}},
		},
	}
	if btn := findEditMenuAction(farObs, farObs.Nodes[0].Bounds, "粘贴", "Paste"); btn != nil {
		t.Fatalf("distant Paste button must not be mis-tapped as edit menu, got %+v", btn)
	}

	// 3. 含换行文本不得走 TypeTextFast（避免双回车或单行误提交）
	if canUseFastASCII("line1\nline2") || canUseFastASCII("line1\r\nline2") {
		t.Fatal("text containing newlines must use paste instead of fast ASCII HID")
	}
	if !canUseFastASCII("https://example.com/a?b=1") {
		t.Fatal("single-line ASCII should use fast ASCII HID")
	}

	// 4. --settle=300ms 语法与非法值报错校验
	args := []string{"--settle=300ms", "--settle", "bad"}
	i := 0
	if d, ok, err := parseSettleArg(args, &i); !ok || err != nil || d != 300*1e6 {
		t.Fatalf("parseSettleArg(--settle=300ms) = (%v, %v, %v)", d, ok, err)
	}
	i = 1
	if _, ok, err := parseSettleArg(args, &i); !ok || err == nil {
		t.Fatalf("expected error for invalid --settle duration, got ok=%v err=%v", ok, err)
	}
}

func TestResolveSimulatorPhysicalSizeIgnoresDownscaledSurface(t *testing.T) {
	s := &iosPluginServer{
		snaps: map[string]*deviceui.SnapshotStore{},
	}
	const udid = "B5FE03A4-8473-4725-87ED-3A03895C5F9E"
	s.snapshotStore(udid).Save(&deviceui.Observation{Width: 1206, Height: 2622}, 0)
	// 投屏流因为 MaxLongSide=1280 缩放到了 588x1280，绝不能覆盖物理分辨率 1206x2622。
	surf := &iosSurface{udid: udid, lastW: 588, lastH: 1280}
	w, h := s.resolveSimulatorPhysicalSize(udid, nil, surf)
	if w != 1206 || h != 2622 {
		t.Fatalf("resolveSimulatorPhysicalSize = %dx%d, want 1206x2622", w, h)
	}
}

func TestPerformIOSFillVerified_FailClosedOnObserveErrorOrPartial(t *testing.T) {
	inputRect := deviceui.Rect{Left: 180, Top: 1200, Right: 843, Bottom: 1300}
	center := inputRect.Center()

	cases := []struct {
		name   string
		sess   *fakeSimFillSession
		target *image.Point
		text   string
	}{
		{
			name: "observe error before fill blocks write",
			sess: &fakeSimFillSession{
				inputBounds: inputRect,
				observeErr:  errors.New("axp unavailable"),
			},
			text: "secret123",
		},
		{
			name: "observe nil before fill blocks write",
			sess: &fakeSimFillSession{
				inputBounds: inputRect,
				observeNil:  true,
			},
			text: "secret123",
		},
		{
			name: "partial tree before fill blocks write and pasteboard",
			sess: &fakeSimFillSession{
				inputBounds:    inputRect,
				observePartial: true,
			},
			text: "密码中文",
		},
		{
			name: "partial tree after tap blocks write and clears pasteboard",
			sess: &fakeSimFillSession{
				inputBounds:      inputRect,
				observePartAfter: 2,
			},
			target: &center,
			text:   "密码中文",
		},
		{
			name: "observe error after tap blocks write and clears pasteboard",
			sess: &fakeSimFillSession{
				inputBounds:     inputRect,
				observeErr:      errors.New("axp crashed"),
				observeErrAfter: 2,
			},
			target: &center,
			text:   "密码中文",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := performIOSFillVerified(context.Background(), tc.sess, simFillOptions{
				Target:     tc.target,
				Width:      1206,
				Height:     2622,
				Text:       tc.text,
				PressEnter: true,
			})
			var ae *deviceui.ActionError
			if !errors.As(err, &ae) || ae.Code != deviceui.ErrCodeUnsupportedOperation || ae.Reason != "accessibility_unavailable" {
				t.Fatalf("expected accessibility_unavailable ActionError, got %#v", err)
			}
			if len(tc.sess.typed) != 0 || len(tc.sess.keys) != 0 || len(tc.sess.chords) != 0 {
				t.Fatalf("fail-closed fill must not type or press keys: typed=%v keys=%v chords=%v", tc.sess.typed, tc.sess.keys, tc.sess.chords)
			}
			if tc.sess.clipboard != "" {
				t.Fatalf("fail-closed fill left sensitive text in pasteboard: %q", tc.sess.clipboard)
			}
		})
	}
}
