package main

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iosrunner"
	"posse/plugins/ios/internal/iossim"
)

func TestIOSCLIHelpers(t *testing.T) {
	if !isIOSElementRef("e1") || !isIOSElementRef("E99") || isIOSElementRef("e") || isIOSElementRef("12") {
		t.Fatal("isIOSElementRef mismatch")
	}
	x1, y1, x2, y2, ok := iosSwipeCoords("left", 1000, 2000)
	if !ok || x1 <= x2 || y1 != 1000 || y2 != 1000 {
		t.Fatalf("iosSwipeCoords(left) = (%d,%d)->(%d,%d) ok=%v", x1, y1, x2, y2, ok)
	}
	cond, err := parseIOSWaitCondition("label=Settings,type=Button")
	if err != nil || cond.Label != "Settings" || cond.Type != "Button" {
		t.Fatalf("parseIOSWaitCondition = %+v, %v", cond, err)
	}
	udid, useOCR, query, limit := parseObserveArgs([]string{"-u", "ABC", "--ocr", "-q", "Login", "--limit", "25"})
	if udid != "ABC" || !useOCR || query != "Login" || limit != 25 {
		t.Fatalf("parseObserveArgs = %q %v %q %d", udid, useOCR, query, limit)
	}
	srv := &iosPluginServer{snaps: map[string]*deviceui.SnapshotStore{}}
	obs := &deviceui.Observation{
		Width: 393, Height: 852,
		Nodes: []deviceui.Node{{Ref: "e1", Text: "Go", Bounds: deviceui.Rect{Left: 100, Top: 200, Right: 200, Bottom: 260}}},
	}
	srv.snapshotStore("U1").Save(obs, 0)
	pt, w, h, _, err := srv.resolveIOSPoint("U1", []string{"e1"})
	if err != nil || pt.X != 150 || pt.Y != 230 || w != 393 || h != 852 {
		t.Fatalf("resolveIOSPoint(e1) = %v %dx%d err=%v", pt, w, h, err)
	}
}

func TestMapHostModsToIOSHID(t *testing.T) {
	if got := mapHostModsToIOSHID(hostModCtrl); !slices.Equal(got, []uint32{hidLeftGUI}) {
		t.Fatalf("Ctrl -> %v, want [%x]", got, hidLeftGUI)
	}
	if got := mapHostModsToIOSHID(hostModCtrl | hostModShift); !slices.Equal(got, []uint32{hidLeftGUI, iossim.HIDKeyLeftShift}) {
		t.Fatalf("Ctrl+Shift -> %v, want [%x %x]", got, hidLeftGUI, iossim.HIDKeyLeftShift)
	}
	if got := mapHostModsToIOSHID(0); len(got) != 0 {
		t.Fatalf("no mods -> %v", got)
	}
}

func TestMergeAXAndOCRObservationAndTextMatch(t *testing.T) {
	ax := &deviceui.Observation{
		Source: "axp-translator",
		Width:  393, Height: 852,
		Nodes: []deviceui.Node{
			{Ref: "e1", Text: "Login", Bounds: deviceui.Rect{Left: 50, Top: 100, Right: 200, Bottom: 150}},
		},
	}
	ocrObs := &deviceui.Observation{
		Source: "ocr",
		Width:  393, Height: 852,
		Nodes: []deviceui.Node{
			// 重叠在 Login 内部，应被去重
			{Ref: "e1", Text: "Login", Bounds: deviceui.Rect{Left: 80, Top: 110, Right: 160, Bottom: 140}},
			// 不重叠的 Canvas 按钮，应保留并编号为 e2
			{Ref: "e2", Text: "Continue", Bounds: deviceui.Rect{Left: 50, Top: 400, Right: 250, Bottom: 460}},
		},
	}
	merged := mergeAXAndOCRObservation(ax, ocrObs)
	if merged.Source != "axp-translator+ocr" || len(merged.Nodes) != 2 || merged.Nodes[1].Ref != "e2" || merged.Nodes[1].Text != "Continue" {
		t.Fatalf("unexpected merged observation: %+v", merged)
	}
	// AllNodes 必须同步包含融合的 OCR 节点，否则 wait --present / --absent 会失准
	if !deviceui.CheckPresent(merged, []deviceui.Condition{{Text: "Continue"}}) {
		t.Fatal("CheckPresent did not find merged OCR node in AllNodes")
	}
	if abs, ok := deviceui.CheckAbsent(merged, []deviceui.Condition{{Text: "Continue"}}); abs || !ok {
		t.Fatalf("CheckAbsent falsely reported merged OCR node absent: abs=%v ok=%v", abs, ok)
	}
	matches := findTextMatchNodes(merged, "continue")
	if len(matches) != 1 || matches[0].Ref != "e2" {
		t.Fatalf("findTextMatchNodes(continue) = %+v", matches)
	}
}

func TestParseDeviceAndPosArgs(t *testing.T) {
	u, pos := parseDeviceAndPosArgs([]string{"./build/Demo.app"}, 2)
	if u != "" || !slices.Equal(pos, []string{"./build/Demo.app"}) {
		t.Fatalf("single arg = (%q, %v)", u, pos)
	}
	u, pos = parseDeviceAndPosArgs([]string{"B5FE03A4-8473-4725-87ED-3A03895C5F9E", "./build/Demo.app"}, 2)
	if u != "B5FE03A4-8473-4725-87ED-3A03895C5F9E" || !slices.Equal(pos, []string{"./build/Demo.app"}) {
		t.Fatalf("legacy udid arg = (%q, %v)", u, pos)
	}
	u, pos = parseDeviceAndPosArgs([]string{"-u", "SIM1", "com.example.app", "--flag"}, 2)
	if u != "SIM1" || !slices.Equal(pos, []string{"com.example.app", "--flag"}) {
		t.Fatalf("-u flag = (%q, %v)", u, pos)
	}
	// 40 位纯 hex 真机 UDID 与 24 位归一化 UDID 均应被识别
	hex40 := "0123456789abcdef0123456789abcdef01234567"
	if !looksLikeUDID(hex40) || !looksLikeUDID("00008120-000A084C01A1A01E") || !looksLikeUDID("00008120000A084C01A1A01E") {
		t.Fatal("looksLikeUDID should accept 40-hex, 8-16, and 24-hex UDIDs")
	}
	if looksLikeUDID("Retired") || looksLikeUDID("./build/Demo.app") || looksLikeUDID("com.example.app") {
		t.Fatal("looksLikeUDID falsely accepted non-UDID token")
	}
	u, pos = parseDeviceAndPosArgs([]string{hex40, "Retired"}, 1)
	if u != hex40 || !slices.Equal(pos, []string{"Retired"}) {
		t.Fatalf("crashes positional 40-hex udid = (%q, %v)", u, pos)
	}
	u, pos = parseDeviceAndPosArgs([]string{"Retired"}, 1)
	if u != "" || !slices.Equal(pos, []string{"Retired"}) {
		t.Fatalf("crashes subdir without udid = (%q, %v)", u, pos)
	}
}

func TestUniqueLocalDownloadPath(t *testing.T) {
	dir := t.TempDir()
	first := uniqueLocalDownloadPath(dir, "crash.ips")
	if first != filepath.Join(dir, "crash.ips") {
		t.Fatalf("first = %q", first)
	}
	if err := os.WriteFile(first, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := uniqueLocalDownloadPath(dir, "crash.ips")
	if second != filepath.Join(dir, "crash-1.ips") {
		t.Fatalf("second = %q", second)
	}
}

func TestDecimateDragPathAndOutcomeUnknown(t *testing.T) {
	raw := make([]iosrunner.PathPoint, 0, 50)
	for i := range 50 {
		raw = append(raw, iosrunner.PathPoint{X: float64(i * 5), Y: 100, TMs: i * 60})
	}
	dec := decimateDragPath(raw, 18)
	if len(dec) != 18 {
		t.Fatalf("len(dec) = %d, want 18", len(dec))
	}
	if dec[0].X != 0 || dec[len(dec)-1].X != raw[len(raw)-1].X {
		t.Fatalf("endpoints not preserved: first=%+v last=%+v", dec[0], dec[len(dec)-1])
	}
	if dec[len(dec)-1].TMs > 1500 {
		t.Fatalf("duration exceeded 1500ms clamp: %d", dec[len(dec)-1].TMs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	werr := wrapPhysicalWriteErr(ctx, errors.New("canceled"))
	if !strings.Contains(werr.Error(), "outcome_unknown=true") || !strings.Contains(werr.Error(), "retry_safe=false") {
		t.Fatalf("plain-text outcomeUnknownError missing hint: %q", werr.Error())
	}
	js, ok := emitOutcomeUnknownJSON(werr)
	if !ok || !strings.Contains(js, `"outcome_unknown":true`) || !strings.Contains(js, `"retry_safe":false`) {
		t.Fatalf("emitOutcomeUnknownJSON = (%q, %v)", js, ok)
	}
}

func TestPhysicalGestureAggCloseNoPanicAndLiftedTrails(t *testing.T) {
	// 并发 close() 与 enqueue() 绝不得触发 send on closed channel panic，且 close() 必须清空残留的 pointers/lifted 轨迹状态。
	g := newPhysicalGestureAgg()
	g.mu.Lock()
	g.pointers[1] = &pointerTrail{startX: 10, startY: 20}
	g.lifted = []*pointerTrail{{startX: 30, startY: 40}}
	g.hadTwoFing = true
	g.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			g.enqueue(func() {})
		}
	}()
	g.close()
	<-done

	g.mu.Lock()
	closed, ptrs, lifted, twoFing := g.closed, len(g.pointers), len(g.lifted), g.hadTwoFing
	g.mu.Unlock()
	if !closed || ptrs != 0 || lifted != 0 || twoFing {
		t.Fatalf("close did not clear gesture state: closed=%v ptrs=%d lifted=%d twoFing=%v", closed, ptrs, lifted, twoFing)
	}
	ranAfterClose := false
	g.enqueue(func() { ranAfterClose = true })
	if ranAfterClose {
		t.Fatal("enqueue after close must not run callback")
	}
}

func TestParsePhysicalVirtualPath(t *testing.T) {
	k, dt, did, rel, err := parsePhysicalVirtualPath("/")
	if err != nil || k != "root" || dt != "" || did != "" || rel != "" {
		t.Fatalf("root = (%q,%q,%q,%q,%v)", k, dt, did, rel, err)
	}
	k, dt, did, rel, err = parsePhysicalVirtualPath("/crashes/App-2026.ips")
	if err != nil || k != "domain" || dt != "systemCrashLogs" || did != "" || rel != "App-2026.ips" {
		t.Fatalf("crashes = (%q,%q,%q,%q,%v)", k, dt, did, rel, err)
	}
	k, dt, did, rel, err = parsePhysicalVirtualPath("/containers")
	if err != nil || k != "containers_root" {
		t.Fatalf("containers root = (%q,%v)", k, err)
	}
	k, dt, did, rel, err = parsePhysicalVirtualPath("/containers/com.laoyuegou.test/Documents/ACMDatabase.sqlite")
	if err != nil || k != "domain" || dt != "appDataContainer" || did != "com.laoyuegou.test" || rel != "Documents/ACMDatabase.sqlite" {
		t.Fatalf("containers file = (%q,%q,%q,%q,%v)", k, dt, did, rel, err)
	}
	if _, _, _, _, err := parsePhysicalVirtualPath("/unknown/foo"); err == nil {
		t.Fatal("expected error for unsupported virtual path")
	}
}

func TestParseCrashArgs(t *testing.T) {
	opts, err := parseCrashArgs([]string{"-u", "SIM-UDID", "--latest", "-p", "DemoApp", "--since", "2h", "--frames", "25", "--all-threads"})
	if err != nil {
		t.Fatalf("parseCrashArgs: %v", err)
	}
	if opts.UDID != "SIM-UDID" || !opts.Latest || opts.Process != "DemoApp" || opts.Since != 2*time.Hour || opts.Frames != 25 || !opts.AllThreads {
		t.Fatalf("unexpected opts: %+v", opts)
	}

	// 兼容旧式位置 40-hex UDID + subDir
	hex40 := "0123456789abcdef0123456789abcdef01234567"
	opts, err = parseCrashArgs([]string{hex40, "Retired"})
	if err != nil || opts.UDID != hex40 || opts.Target != "Retired" {
		t.Fatalf("positional udid + subdir = (%+v, %v)", opts, err)
	}

	// 支持按天 --since 7d 与序号目标
	opts, err = parseCrashArgs([]string{"--since", "7d", "1"})
	if err != nil || opts.Since != 7*24*time.Hour || opts.Target != "1" {
		t.Fatalf("days + index = (%+v, %v)", opts, err)
	}

	if _, err := parseCrashArgs([]string{"--unknown"}); err == nil {
		t.Fatal("expected error for unknown crashes flag")
	}
}

func TestParseLaunchArgs(t *testing.T) {
	opts, err := parseLaunchArgs([]string{
		"com.example.myapp",
		"--restart",
		"--env", "API_BASE_URL=http://127.0.0.1:8080?x=1&y=2",
		"-e=FEATURE_X=true",
		"-u", "B5FE03A4-8473-4725-87ED-3A03895C5F9E",
		"--", "-reset-onboarding", "-e", "app-arg",
	})
	if err != nil {
		t.Fatalf("parseLaunchArgs: %v", err)
	}
	if opts.UDID != "B5FE03A4-8473-4725-87ED-3A03895C5F9E" || opts.BundleID != "com.example.myapp" || !opts.Restart {
		t.Fatalf("unexpected launch opts: %+v", opts)
	}
	if opts.Env["API_BASE_URL"] != "http://127.0.0.1:8080?x=1&y=2" || opts.Env["FEATURE_X"] != "true" {
		t.Fatalf("unexpected env map: %+v", opts.Env)
	}
	if !slices.Equal(opts.Args, []string{"-reset-onboarding", "-e", "app-arg"}) {
		t.Fatalf("unexpected passthrough args: %v", opts.Args)
	}

	// 兼容旧式位置参数与无 -- 的 App 启动参数
	opts, err = parseLaunchArgs([]string{"B5FE03A4-8473-4725-87ED-3A03895C5F9E", "com.example.myapp", "-AppleLanguages", "(en)"})
	if err != nil || opts.UDID != "B5FE03A4-8473-4725-87ED-3A03895C5F9E" || opts.BundleID != "com.example.myapp" || !slices.Equal(opts.Args, []string{"-AppleLanguages", "(en)"}) {
		t.Fatalf("legacy positional launch = (%+v, %v)", opts, err)
	}

	if _, err := parseLaunchArgs([]string{"com.example.myapp", "--env", "NO_EQUALS"}); err == nil {
		t.Fatal("expected error for --env without =")
	}
}

func TestParseSettleSpecThreeState(t *testing.T) {
	cases := []struct {
		args    []string
		wantSet bool
		wantDur time.Duration
		wantErr bool
	}{
		{[]string{"--settle", "0"}, true, 0, false},
		{[]string{"--settle=0"}, true, 0, false},
		{[]string{"--settle", "auto"}, false, 0, false},
		{[]string{"--settle=AUTO"}, false, 0, false},
		{[]string{"--settle", "450ms"}, true, 450 * time.Millisecond, false},
		{[]string{"--settle=1.5s"}, true, 1500 * time.Millisecond, false},
		{[]string{"--settle", "-100ms"}, false, 0, true},
		{[]string{"--settle", "bad"}, false, 0, true},
		{[]string{"--settle"}, false, 0, true},
	}
	for _, tc := range cases {
		i := 0
		sp, ok, err := parseSettleSpec(tc.args, &i)
		if !ok {
			t.Fatalf("parseSettleSpec(%v) ok=false", tc.args)
		}
		if (err != nil) != tc.wantErr {
			t.Fatalf("parseSettleSpec(%v) err=%v wantErr=%v", tc.args, err, tc.wantErr)
		}
		if err == nil && (sp.Set != tc.wantSet || sp.Duration != tc.wantDur) {
			t.Fatalf("parseSettleSpec(%v) = %+v, want Set=%v Dur=%v", tc.args, sp, tc.wantSet, tc.wantDur)
		}
	}
}

func TestParseScrollToArgsAndSegment(t *testing.T) {
	opts, err := parseScrollToArgs([]string{"开发者", "--direction", "up", "--max-scrolls", "12", "--tap", "--settle", "0"})
	if err != nil {
		t.Fatalf("parseScrollToArgs: %v", err)
	}
	if opts.Query != "开发者" || opts.Direction != "up" || opts.MaxScrolls != 12 || !opts.Tap || !opts.Settle.Set || opts.Settle.Duration != 0 {
		t.Fatalf("unexpected opts: %+v", opts)
	}
	if opts.Condition != nil {
		t.Fatalf("plain text should not set Condition: %+v", opts.Condition)
	}

	condOpts, err := parseScrollToArgs([]string{"text=Privacy,type=button", "--toward", "down"})
	if err != nil {
		t.Fatalf("parseScrollToArgs condition: %v", err)
	}
	if condOpts.Condition == nil || condOpts.Condition.Text != "Privacy" || condOpts.Condition.Type != "button" {
		t.Fatalf("unexpected condition: %+v", condOpts.Condition)
	}

	if _, err := parseScrollToArgs([]string{"目标", "--direction", "diagonal"}); err == nil {
		t.Fatal("expected error for invalid direction")
	}
	if _, err := parseScrollToArgs([]string{"--tap"}); err == nil {
		t.Fatal("expected error when target is missing")
	}

	// 验证确定性滚动安全区：down 向上拖（y1 > y2），且起止点远离顶部下拉刷新区（>20%）和底部手势条（<80%）。
	x1, y1, x2, y2 := deterministicScrollSegment(nil, 1206, 2622, "down")
	if x1 != 603 || x2 != 603 || y1 <= y2 {
		t.Fatalf("down segment unexpected: (%d,%d)->(%d,%d)", x1, y1, x2, y2)
	}
	if y2 < 2622*20/100 || y1 > 2622*80/100 {
		t.Fatalf("down segment outside safe zone: y1=%d y2=%d", y1, y2)
	}
	// up 向下拖（y1 < y2），且起点远离顶部避免误触发下拉刷新。
	_, uy1, _, uy2 := deterministicScrollSegment(nil, 1206, 2622, "up")
	if uy1 >= uy2 || uy1 < 2622*12/100 {
		t.Fatalf("up segment unsafe: y1=%d y2=%d", uy1, uy2)
	}

	// 底部半屏 Sheet 列表容器：起止点必须严格留在容器 [1800, 2622] 内，绝不得跳回全屏中心。
	bottomSheetObs := &deviceui.Observation{
		Width: 1206, Height: 2622,
		AllNodes: []deviceui.Node{
			{Type: "list", Traits: []string{"scrollable"}, Bounds: deviceui.Rect{Left: 0, Top: 1800, Right: 1206, Bottom: 2622}},
		},
	}
	_, sy1, _, sy2 := deterministicScrollSegment(bottomSheetObs, 1206, 2622, "down")
	if sy1 <= sy2 || sy2 < 1800 || sy1 > 2622 {
		t.Fatalf("bottom sheet segment escaped container [1800..2622]: y1=%d y2=%d", sy1, sy2)
	}

	// 右侧分栏列表容器：横向滚动不得产生负 span 或拖出容器 [800..1206]。
	rightPaneObs := &deviceui.Observation{
		Width: 1206, Height: 2622,
		AllNodes: []deviceui.Node{
			{Type: "list", Traits: []string{"scrollable"}, Bounds: deviceui.Rect{Left: 800, Top: 200, Right: 1206, Bottom: 2400}},
		},
	}
	rx1, _, rx2, _ := deterministicScrollSegment(rightPaneObs, 1206, 2622, "right")
	if rx1 <= rx2 || rx2 < 800 || rx1 > 1206 {
		t.Fatalf("right pane horizontal segment invalid for [800..1206]: x1=%d x2=%d", rx1, rx2)
	}
}

func TestPhysicalSurfaceVisualQuietAndFrameHash(t *testing.T) {
	img1 := image.NewRGBA(image.Rect(0, 0, 160, 320))
	img2 := image.NewRGBA(image.Rect(0, 0, 160, 320))
	for y := 0; y < 320; y++ {
		for x := 0; x < 160; x++ {
			img1.SetRGBA(x, y, color.RGBA{R: 32, G: 64, B: 96, A: 255})
			img2.SetRGBA(x, y, color.RGBA{R: 200, G: 64, B: 96, A: 255})
		}
	}
	if frameSampleHash(img1) == frameSampleHash(img2) {
		t.Fatal("distinct frames must produce different sample hashes")
	}
	surf := &iosSurface{physical: true, lastFrame: img1}
	if !waitPhysicalSurfaceVisualQuiet(context.Background(), surf, 60*time.Millisecond, 400*time.Millisecond) {
		t.Fatal("static physical frame should converge as visually quiet")
	}
}

func TestFindTextMatchNodesDeranksOccludedAndDisabled(t *testing.T) {
	obs := &deviceui.Observation{
		Width:  1206,
		Height: 2622,
		Nodes: []deviceui.Node{
			{Ref: "e1", Type: "button", Text: "通用", Bounds: deviceui.Rect{Left: 40, Top: 2200, Right: 1160, Bottom: 2320}, Traits: []string{"clickable", "occluded"}},
			{Ref: "e2", Type: "button", Text: "通用", Bounds: deviceui.Rect{Left: 40, Top: 1200, Right: 1160, Bottom: 1320}, Traits: []string{"clickable", "disabled"}},
			{Ref: "e3", Type: "button", Text: "通用", Bounds: deviceui.Rect{Left: 40, Top: 800, Right: 1160, Bottom: 920}, Traits: []string{"clickable"}},
		},
	}
	matches := findTextMatchNodes(obs, "通用")
	if len(matches) != 3 {
		t.Fatalf("expected 3 matches, got %d", len(matches))
	}
	if matches[0].Ref != "e3" || matches[1].Ref != "e2" || matches[2].Ref != "e1" {
		t.Fatalf("expected order [e3 visible, e2 disabled, e1 occluded], got [%s, %s, %s]", matches[0].Ref, matches[1].Ref, matches[2].Ref)
	}

	// 验证 matchScrollToNodes 过滤 UITableView 视口外的离屏预加载节点（y > Height）
	offscreenObs := &deviceui.Observation{
		Width:  1179,
		Height: 2556,
		Nodes: []deviceui.Node{
			{Ref: "e40", Type: "Cell", Text: "键盘", Bounds: deviceui.Rect{Left: 48, Top: 2835, Right: 1131, Bottom: 2970}, Traits: []string{"clickable"}},
		},
	}
	if got := matchScrollToNodes(offscreenObs, scrollToOptions{Query: "键盘"}); len(got) != 0 {
		t.Fatalf("off-screen preloaded UITableView cell must not match scroll-to before scrolling into view, got %+v", got)
	}
}

func TestCheckIOSHoldNormalization(t *testing.T) {
	ctx := withIOSHoldPolicy(context.Background(), true, []string{"00008130-0011223344556677"})
	if err := checkIOSHold(ctx, "000081300011223344556677"); err == nil {
		t.Fatal("expected compact UDID to match dashed held UDID")
	} else {
		var ae *deviceui.ActionError
		if !errors.As(err, &ae) || ae.Code != deviceui.ErrCodeManualControl || ae.Effect != deviceui.EffectNone {
			t.Fatalf("unexpected hold error: %#v", err)
		}
	}
	if err := checkIOSHold(ctx, "OTHER-UDID"); err != nil {
		t.Fatalf("unexpected hold error for unheld device: %v", err)
	}
	readCtx := withIOSHoldPolicy(context.Background(), false, []string{"00008130-0011223344556677"})
	if err := checkIOSHold(readCtx, "00008130-0011223344556677"); err != nil {
		t.Fatalf("read-only call must not be blocked by hold: %v", err)
	}
}

func TestDeriveIOSCapabilitiesStatic(t *testing.T) {
	srv := &iosPluginServer{}
	usbL1 := srv.deriveIOSCapabilities("usb", "UDID-USB", true)
	if usbL1.Level != "L1" || usbL1.SupportsTouch || !usbL1.SupportsThrottle || usbL1.SupportsSimControls {
		t.Fatalf("unexpected USB L1 caps: %+v", usbL1)
	}
	if usbL1.UnavailableReasons["touch"] != "l2_runner_inactive" || usbL1.UnavailableReasons["sim"] != "simulator_only" {
		t.Fatalf("unexpected USB L1 reasons: %+v", usbL1.UnavailableReasons)
	}
	simBooted := srv.deriveIOSCapabilities("simulator", "UDID-SIM", true)
	if simBooted.Level != "simulator" || !simBooted.SupportsTouch || simBooted.SupportsPinch || simBooted.SupportsThrottle || !simBooted.SupportsSimControls {
		t.Fatalf("unexpected booted simulator caps: %+v", simBooted)
	}
	simOff := srv.deriveIOSCapabilities("simulator", "UDID-SIM-OFF", false)
	if simOff.SupportsTouch || simOff.UnavailableReasons["touch"] != "simulator_shutdown" {
		t.Fatalf("unexpected shutdown simulator caps: %+v", simOff)
	}
}
