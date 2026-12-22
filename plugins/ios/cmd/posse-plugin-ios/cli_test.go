package main

import (
	"context"
	"errors"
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
	// 并发 close() 与 enqueue() 绝不得触发 send on closed channel panic。
	g := newPhysicalGestureAgg()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			g.enqueue(func() {})
		}
	}()
	g.close()
	<-done
	g.enqueue(func() {})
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
