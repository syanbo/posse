package iosrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"howett.net/plist"
	"posse/internal/deviceui"
)

func TestEmbedAndMaterializeProject(t *testing.T) {
	h1 := ProjectSourceHash()
	h2 := ProjectSourceHash()
	if len(h1) != 16 || h1 != h2 {
		t.Fatalf("ProjectSourceHash = %q / %q", h1, h2)
	}
	dir := filepath.Join(t.TempDir(), "src")
	if err := materializeProject(dir); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"Info.plist",
		"RunnerServer.swift",
		"AXSnapshot.swift",
		"InputSynthesizer.swift",
		"AlertHandler.swift",
		"PosseIOSRunner.xcodeproj/project.pbxproj",
		"Assets.xcassets/AppIcon.appiconset/AppIcon-1024.png",
	} {
		fi, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("missing materialized file %s: %v", rel, err)
		}
	}
}

func TestConfigValidationAndPersistence(t *testing.T) {
	if got := DefaultBundleID("MBNS5262S5"); got != "app.posse.iosrunner.mbns5262s5" {
		t.Fatalf("DefaultBundleID = %q", got)
	}
	if err := ValidateTeamID("MBNS5262S5"); err != nil {
		t.Fatalf("valid team ID rejected: %v", err)
	}
	if err := ValidateTeamID("-bad"); err == nil {
		t.Fatal("expected leading-dash team ID to fail")
	}
	if err := ValidateBundleID("app.posse.iosrunner.mbns5262s5"); err != nil {
		t.Fatalf("valid bundle ID rejected: %v", err)
	}
	if err := ValidateBundleID("../bad"); err == nil {
		t.Fatal("expected bad bundle ID to fail")
	}

	dir := t.TempDir()
	want := Config{TeamID: "MBNS5262S5", BundleID: "app.posse.iosrunner.mbns5262s5", CertSHA1: "AABB"}
	if err := SaveConfig(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(dir)
	if err != nil || got != want {
		t.Fatalf("LoadConfig = %+v, %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 config.json perm, got %v err=%v", fi, err)
	}
}

func TestClassifyRunnerError(t *testing.T) {
	cases := []struct {
		raw      string
		wantCode string
	}{
		{"Device does not have Developer Mode enabled", "developer_mode_disabled"},
		{"The developer profile has not been explicitly trusted", "profile_untrusted"},
		{"You have reached the maximum number of apps for free development profiles", "free_account_limit"},
		{"iPhone is locked; enter passcode", "device_untrusted"},
		// 包含 /Contents/Developer 路径时，trust this computer 不得被误判为 profile_untrusted。
		{"/Applications/Xcode.app/Contents/Developer/usr/bin/xcodebuild: please trust this computer", "device_untrusted"},
		{"Unable to mount Personalized Disk Image (DDI)", "ddi_unavailable"},
		// 日志中含 adding/embedding 子串不得被误判为 ddi_unavailable。
		{"adding embedded framework; Signing for PosseIOSRunner requires a development team", "signing_required"},
		{"Signing for PosseIOSRunner requires a development team", "signing_required"},
	}
	for _, tc := range cases {
		re := ClassifyRunnerError(tc.raw, nil)
		if re.Code != tc.wantCode {
			t.Fatalf("ClassifyRunnerError(%q) = %q, want %q", tc.raw, re.Code, tc.wantCode)
		}
	}
}

func TestWriteRuntimeXCTestRunInjectsToken(t *testing.T) {
	baseDoc := map[string]any{
		"TestConfigurations": []any{
			map[string]any{
				"TestTargets": []any{
					map[string]any{
						"BlueprintName":        "PosseIOSRunner",
						"EnvironmentVariables": map[string]any{"EXISTING": "1"},
					},
				},
			},
		},
	}
	var buf bytes.Buffer
	if err := plist.NewEncoderForFormat(&buf, plist.XMLFormat).Encode(baseDoc); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(t.TempDir(), "PosseIOSRunner.xctestrun")
	if err := os.WriteFile(basePath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	outPath, err := writeRuntimeXCTestRun(basePath, "secret-token-123")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outPath)

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "secret-token-123") || !strings.Contains(string(raw), "TestingEnvironmentVariables") {
		t.Fatalf("runtime xctestrun missing injected token/env:\n%s", string(raw))
	}
}

func TestToDeviceUIObservationDesenseAndScaling(t *testing.T) {
	var resp ObserveResponse
	resp.OK = true
	resp.Bundle = "com.example.demo"
	resp.Scale = 3
	resp.RootFrame.W = 393
	resp.RootFrame.H = 852
	resp.Nodes = []ObserveNode{
		{
			Type:    "Button",
			Label:   "Sign In",
			Enabled: true,
			Frame:   [4]float64{20, 100, 200, 44},
		},
		{
			Type:    "SecureTextField",
			Label:   "Password",
			Title:   "leaked-title",
			Value:   "supersecret",
			Enabled: true,
			Focused: true,
			Secure:  true,
			Traits:  []string{"password", "focused"},
			Frame:   [4]float64{20, 40, 200, 40},
		},
	}
	obs := ToDeviceUIObservation(resp, 786, 1704) // 2x physical canvas
	if obs.Width != 786 || obs.Height != 1704 || len(obs.Nodes) != 2 {
		t.Fatalf("unexpected obs: %+v", obs)
	}
	if obs.Nodes[0].Bounds.Left != 40 || obs.Nodes[0].Bounds.Right != 440 {
		t.Fatalf("scaled button bounds = %+v", obs.Nodes[0].Bounds)
	}
	if obs.Nodes[1].Text != "" || !obs.Nodes[1].HasTrait("password") {
		t.Fatalf("secure field was not desensed: %+v", obs.Nodes[1])
	}
}

func TestClientTokenHeaderAndCancelStatus(t *testing.T) {
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Posse-Token")
		if r.URL.Path == "/tap" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "canceled": true, "error": "action canceled by user takeover"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "ready": true, "pid": 42})
	}))
	defer srv.Close()

	c := &Client{token: "tok-xyz", http: srv.Client()}
	// 直接复用测试服务器 Transport 走内存回环验证鉴权头与 409 取消处理。
	origURL := srv.URL
	c.http = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			u, _ := http.NewRequestWithContext(req.Context(), req.Method, origURL+req.URL.RequestURI(), req.Body)
			u.Header = clone.Header
			return srv.Client().Transport.RoundTrip(u)
		}),
	}

	st, err := c.Status(context.Background())
	if err != nil || !st.Ready || st.PID != 42 || gotToken != "tok-xyz" {
		t.Fatalf("Status = %+v err=%v token=%q", st, err, gotToken)
	}
	if err := c.Tap(context.Background(), 10, 20, false); err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("expected 409 cancel error, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestParseAndMergeXcodeProvisioningTeams(t *testing.T) {
	raw := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>IDEProvisioningTeams</key>
  <dict>
    <key>user@example.com</key>
    <array>
      <dict>
        <key>isFreeProvisioningTeam</key><true/>
        <key>teamID</key><string>FREE123456</string>
        <key>teamName</key><string>Alice (Personal Team)</string>
        <key>teamType</key><string>Personal Team</string>
      </dict>
      <dict>
        <key>isFreeProvisioningTeam</key><false/>
        <key>teamID</key><string>PAID999999</string>
        <key>teamName</key><string>Acme Corp</string>
        <key>teamType</key><string>Company</string>
      </dict>
    </array>
  </dict>
</dict></plist>`)
	xt := parseXcodeProvisioningTeams(raw)
	if len(xt) != 2 {
		t.Fatalf("parseXcodeProvisioningTeams len = %d, want 2", len(xt))
	}
	merged := mergeSigningTeams([]SigningIdentity{
		{SHA1: "AAAA", CommonName: "Apple Development: Alice", TeamID: "FREE123456"},
	}, xt)
	if len(merged) != 2 {
		t.Fatalf("merged len = %d, want 2", len(merged))
	}
	// 付费 Team 排在前，且无证书的全新用户也能看到自己的 Team。
	if merged[0].TeamID != "PAID999999" || merged[0].Free || merged[0].HasCert {
		t.Fatalf("unexpected first team: %+v", merged[0])
	}
	if merged[1].TeamID != "FREE123456" || !merged[1].Free || !merged[1].HasCert || merged[1].CertSHA1 != "AAAA" {
		t.Fatalf("unexpected second team: %+v", merged[1])
	}
}

func TestValidateEmbeddedProvisioningProfileAndCacheKeyUDID(t *testing.T) {
	k1 := ComputeCacheKey("src1", "TEAM1", "app.posse.iosrunner.team1", "00008120-000A084C01A1A01E", "Xcode 27.2")
	k2 := ComputeCacheKey("src1", "TEAM1", "app.posse.iosrunner.team1", "00008110-000650201E61401E", "Xcode 27.2")
	if k1 == k2 {
		t.Fatalf("ComputeCacheKey must differentiate distinct device UDIDs: %q == %q", k1, k2)
	}

	writeProf := func(t *testing.T, exp time.Time, devices []string) string {
		t.Helper()
		var buf bytes.Buffer
		doc := map[string]any{
			"ExpirationDate":     exp,
			"ProvisionedDevices": devices,
		}
		if err := plist.NewEncoderForFormat(&buf, plist.XMLFormat).Encode(doc); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "embedded.mobileprovision")
		wrapped := append([]byte("CMS-HEADER"), buf.Bytes()...)
		wrapped = append(wrapped, []byte("CMS-TRAILER")...)
		if err := os.WriteFile(p, wrapped, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	now := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	validProf := writeProf(t, now.Add(24*time.Hour), []string{"00008120-000A084C01A1A01E"})
	if !validateEmbeddedProvisioningProfile(validProf, "00008120000a084c01a1a01e", now) {
		t.Fatal("expected valid profile matching normalized UDID to pass")
	}
	if validateEmbeddedProvisioningProfile(validProf, "00008110-000650201E61401E", now) {
		t.Fatal("expected profile missing target UDID to be rejected")
	}
	expiredProf := writeProf(t, now.Add(-1*time.Hour), []string{"00008120-000A084C01A1A01E"})
	if validateEmbeddedProvisioningProfile(expiredProf, "00008120-000A084C01A1A01E", now) {
		t.Fatal("expected expired 7-day profile to be rejected")
	}
}

func TestProfileDaysLeft(t *testing.T) {
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	if d := ProfileDaysLeft(time.Time{}, now); d != 0 {
		t.Fatalf("zero exp days = %d, want 0", d)
	}
	if d := ProfileDaysLeft(now.Add(-time.Minute), now); d != 0 {
		t.Fatalf("expired days = %d, want 0", d)
	}
	if d := ProfileDaysLeft(now.Add(2*time.Hour), now); d != 1 {
		t.Fatalf("2h left days = %d, want 1", d)
	}
	if d := ProfileDaysLeft(now.Add(7*24*time.Hour), now); d != 7 {
		t.Fatalf("7d left days = %d, want 7", d)
	}
}

func TestManagerOnSessionStoppedIdleAndExit(t *testing.T) {
	mgr := NewManager(t.TempDir())
	defer mgr.CloseAll()
	mgr.idleTimeout = 100 * time.Millisecond

	type stopEv struct {
		udid   string
		reason string
	}
	evCh := make(chan stopEv, 4)
	mgr.SetOnSessionStopped(func(udid, reason string) {
		evCh <- stopEv{udid: udid, reason: reason}
	})

	// 1. 180s 空闲回收回调（reason="idle"）
	sIdle := &Session{
		UDID:     "00008120-000A084C01A1A01E",
		done:     make(chan struct{}),
		lastUsed: time.Now().Add(-time.Second),
	}
	close(sIdle.done)
	// 先模拟活跃 session（未结束但超 idleTimeout）
	sIdle.done = make(chan struct{})
	mgr.mu.Lock()
	mgr.sessions["00008120000a084c01a1a01e"] = sIdle
	mgr.mu.Unlock()
	mgr.reapStaleSessions(time.Now())

	select {
	case ev := <-evCh:
		if ev.udid != sIdle.UDID || ev.reason != "idle" {
			t.Fatalf("idle event = %+v, want udid=%q reason=idle", ev, sIdle.UDID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for idle stop callback")
	}

	// 2. Runner 进程意外退出回调（reason="exited"）
	sExit := &Session{
		UDID:     "00008110-000650201E61401E",
		done:     make(chan struct{}),
		lastUsed: time.Now(),
	}
	key := "00008110000650201e61401e"
	mgr.mu.Lock()
	mgr.sessions[key] = sExit
	mgr.mu.Unlock()
	go mgr.watchSessionExit(key, sExit)
	close(sExit.done)

	select {
	case ev := <-evCh:
		if ev.udid != sExit.UDID || ev.reason != "exited" {
			t.Fatalf("exit event = %+v, want udid=%q reason=exited", ev, sExit.UDID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for exited stop callback")
	}

	// 3. 主动 StopSession 回调（reason="manual"），确保 CLI runner stop 与 GUI 停止都能同步投屏底栏
	sManual := &Session{
		UDID:     "00008110-000650201E614099",
		done:     make(chan struct{}),
		lastUsed: time.Now(),
	}
	close(sManual.done)
	mgr.mu.Lock()
	mgr.sessions["00008110000650201E614099"] = sManual
	mgr.mu.Unlock()
	mgr.StopSession(sManual.UDID)

	select {
	case ev := <-evCh:
		if ev.udid != sManual.UDID || ev.reason != "manual" {
			t.Fatalf("manual stop event = %+v, want udid=%q reason=manual", ev, sManual.UDID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for manual stop callback")
	}

	// 4. StopAll 停止全部会话并逐个触发 manual 回调，且不置死 Manager（后续仍可继续管理会话）
	sAll1 := &Session{UDID: "00008110-000650201E614011", done: make(chan struct{}), lastUsed: time.Now()}
	sAll2 := &Session{UDID: "00008110-000650201E614022", done: make(chan struct{}), lastUsed: time.Now()}
	close(sAll1.done)
	close(sAll2.done)
	mgr.mu.Lock()
	mgr.sessions["00008110000650201E614011"] = sAll1
	mgr.sessions["00008110000650201E614022"] = sAll2
	mgr.mu.Unlock()
	mgr.StopAll()

	gotAll := map[string]bool{}
	for range 2 {
		select {
		case ev := <-evCh:
			if ev.reason != "manual" {
				t.Fatalf("StopAll event = %+v, want reason=manual", ev)
			}
			gotAll[ev.udid] = true
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for StopAll manual callbacks")
		}
	}
	if !gotAll[sAll1.UDID] || !gotAll[sAll2.UDID] {
		t.Fatalf("StopAll callbacks = %v, want both sessions", gotAll)
	}
	mgr.mu.Lock()
	closedAfterStopAll := mgr.closed
	mgr.mu.Unlock()
	if closedAfterStopAll {
		t.Fatal("StopAll must not mark Manager closed")
	}

	// 5. 启动回调注册与通知
	startCh := make(chan string, 1)
	mgr.SetOnSessionStarted(func(udid string, sess *Session) {
		if sess != nil {
			startCh <- udid
		}
	})
	mgr.notifySessionStarted(sManual.UDID, sManual)
	select {
	case got := <-startCh:
		if got != sManual.UDID {
			t.Fatalf("started udid = %q, want %q", got, sManual.UDID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for session started callback")
	}
}

func TestToDeviceUIObservationActivityIndicator(t *testing.T) {
	resp := ObserveResponse{
		OK:     true,
		Bundle: "com.example.app",
		Scale:  3,
		Nodes: []ObserveNode{
			{Type: "Button", Label: "首页", Frame: [4]float64{16, 100, 120, 44}, Enabled: true},
			{Type: "ActivityIndicator", Frame: [4]float64{180, 400, 32, 32}, Enabled: true},
		},
	}
	obs := ToDeviceUIObservation(resp, 1206, 2622)
	if !deviceui.IsLoadingIndicator(obs) {
		t.Fatal("expected ActivityIndicator from PosseIOSRunner to be detected by deviceui.IsLoadingIndicator")
	}
	// 动态加载指示器坐标抖动不得阻断 ObservationStable
	resp2 := resp
	resp2.Nodes = []ObserveNode{
		{Type: "Button", Label: "首页", Frame: [4]float64{16, 100, 120, 44}, Enabled: true},
		{Type: "ProgressIndicator", Frame: [4]float64{180, 460, 32, 32}, Enabled: true},
	}
	obs2 := ToDeviceUIObservation(resp2, 1206, 2622)
	if !deviceui.ObservationStable(obs, obs2, deviceui.DefaultStabilityTolerancePx) {
		t.Fatal("expected ActivityIndicator/ProgressIndicator movement to be ignored by ObservationStable")
	}
}

func TestToDeviceUIObservationMarksOccludedNodes(t *testing.T) {
	resp := ObserveResponse{
		OK:     true,
		Bundle: "com.apple.Preferences",
		Scale:  3,
		Nodes: []ObserveNode{
			{Type: "Button", Label: "屏幕时间", Frame: [4]float64{16, 750, 361, 48}, Enabled: true},
			{Type: "SearchField", Label: "搜索", Frame: [4]float64{28, 756, 337, 36}, Enabled: true},
			{Type: "Button", Label: "听写", Frame: [4]float64{330, 760, 28, 28}, Enabled: true},
		},
	}
	obs := ToDeviceUIObservation(resp, 1179, 2556)
	if len(obs.Nodes) != 3 {
		t.Fatalf("expected 3 nodes, got %d", len(obs.Nodes))
	}
	if !obs.Nodes[0].HasTrait("occluded") || !obs.AllNodes[0].HasTrait("occluded") {
		t.Fatalf("expected physical row behind floating SearchField to be occluded in Nodes & AllNodes: %+v", obs.Nodes[0].Traits)
	}
	if obs.Nodes[2].HasTrait("occluded") {
		t.Fatalf("embedded Dictate icon inside SearchField must NOT be occluded: %+v", obs.Nodes[2].Traits)
	}

	// 验证真机无文本 Table 仅入 AllNodes（不挤占 Nodes / [eN] 编号），并能保护列表外吸底按钮不被反向标成 occluded。
	resp2 := ObserveResponse{
		OK:     true,
		Bundle: "com.example.shop",
		Scale:  3,
		Nodes: []ObserveNode{
			{Type: "Table", Frame: [4]float64{0, 40, 393, 690}, Enabled: true},
			{Type: "Button", Label: "商品规格", Frame: [4]float64{16, 700, 361, 48}, Enabled: true},
			{Type: "Button", Label: "立即购买", Frame: [4]float64{16, 735, 361, 50}, Enabled: true},
		},
	}
	obs2 := ToDeviceUIObservation(resp2, 1179, 2556)
	if len(obs2.AllNodes) != 3 || len(obs2.Nodes) != 2 {
		t.Fatalf("expected label-less Table only in AllNodes (all=3, nodes=2), got all=%d nodes=%d", len(obs2.AllNodes), len(obs2.Nodes))
	}
	if obs2.Nodes[0].Ref != "e1" || obs2.Nodes[1].Ref != "e2" {
		t.Fatalf("unexpected refs: %s %s", obs2.Nodes[0].Ref, obs2.Nodes[1].Ref)
	}
	if obs2.Nodes[1].HasTrait("occluded") {
		t.Fatalf("sticky bottom CTA outside Table must NOT be occluded: %+v", obs2.Nodes[1].Traits)
	}
}

func TestClientPreemptCancelTrackingAndScreenHint(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var gotScreenW, gotScreenH float64
	var gotFast bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/observe":
			close(started)
			<-release
			_, _ = w.Write([]byte(`{"ok":true,"nodes":[]}`))
		case "/type":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotScreenW, _ = body["screenW"].(float64)
			gotScreenH, _ = body["screenH"].(float64)
			gotFast, _ = body["fast"].(bool)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	c := &Client{
		http: srv.Client(),
		tr:   srv.Client().Transport.(*http.Transport),
	}
	// 重定向 DialContext 到测试服务器
	c.tr = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
	}
	c.http = &http.Client{Transport: c.tr}

	// 1. 桌面输入（WithDesktopInput）不置位 NeedPreemptCancel，且附带 screenW/screenH 与 fast=true
	dctx := WithDesktopInput(WithScreenHint(context.Background(), 852, 393))
	if err := c.TypeFast(dctx, "hello"); err != nil {
		t.Fatalf("TypeFast err = %v", err)
	}
	if gotScreenW != 852 || gotScreenH != 393 || !gotFast {
		t.Fatalf("TypeFast payload mismatch: w=%v h=%v fast=%v", gotScreenW, gotScreenH, gotFast)
	}
	if c.NeedPreemptCancel() {
		t.Fatal("desktop input must not trigger NeedPreemptCancel")
	}

	// 2. 外部 CLI Observe 被提前取消（模拟 plugin.reclaim）：即使 cliInFlight 归零，dirtyAfterAbort 必须触发一次 NeedPreemptCancel
	cliCtx, cliCancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Observe(cliCtx, "", 16, 100)
		done <- err
	}()
	<-started
	if !c.NeedPreemptCancel() {
		t.Fatal("expected NeedPreemptCancel while CLI Observe is in flight")
	}
	cliCancel()
	<-done
	close(release)
	if !c.NeedPreemptCancel() {
		t.Fatal("expected NeedPreemptCancel once after aborted CLI request")
	}
	if c.NeedPreemptCancel() {
		t.Fatal("dirtyAfterAbort should auto-clear after consumption")
	}
}

func TestPeekableConnDetectsPeerCloseBeforeWrite(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, aerr := ln.Accept()
		if aerr == nil {
			_ = conn.Close()
		}
	}()

	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	<-serverDone
	time.Sleep(15 * time.Millisecond)

	pc := wrapPeekableConn(raw).(*peekableConn)
	// 回拨 lastActive 超过 500ms 探活阈值，确保 Write 前执行 MSG_PEEK
	pc.lastActive.Store(time.Now().Add(-2 * time.Second).UnixNano())
	n, werr := pc.Write([]byte("POST /tap HTTP/1.1\r\n\r\n"))
	if n != 0 || !errors.Is(werr, errStaleIdleConn) {
		t.Fatalf("Write on peer-closed idle conn = (%d, %v), want (0, errStaleIdleConn)", n, werr)
	}
}

func TestPeekableConnKeepAliveIdleWithConcurrentReadLoopDoesNotDeadlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tr := &http.Transport{
		MaxIdleConns:        2,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     30 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return wrapPeekableConn(c), nil
		},
	}
	defer tr.CloseIdleConnections()
	cli := &http.Client{Transport: tr, Timeout: 3 * time.Second}

	for i := range 2 {
		resp, err := cli.Post(srv.URL+"/tap", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("request %d failed: %v", i+1, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if i == 0 {
			// 等待超过 idleProbeThreshold(500ms)，确保第二次复用时 net/http readLoop 已持有 fd.readLock。
			time.Sleep(600 * time.Millisecond)
		}
	}
}
