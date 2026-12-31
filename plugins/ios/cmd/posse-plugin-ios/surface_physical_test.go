package main

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"posse/internal/plugin"
	"posse/plugins/ios/internal/ioscond"
	"posse/plugins/ios/internal/iosrunner"
)

func TestMapHostModsToRunnerMods(t *testing.T) {
	if got := mapHostModsToRunnerMods(0); len(got) != 0 {
		t.Fatalf("mods(0) = %v, want empty", got)
	}
	if got := mapHostModsToRunnerMods(hostModCtrl); !slices.Equal(got, []string{"command"}) {
		t.Fatalf("mods(Ctrl) = %v, want [command]", got)
	}
	if got := mapHostModsToRunnerMods(hostModSuper | hostModShift); !slices.Equal(got, []string{"command", "shift"}) {
		t.Fatalf("mods(Super|Shift) = %v, want [command shift]", got)
	}
	if got := mapHostModsToRunnerMods(hostModAlt); !slices.Equal(got, []string{"option"}) {
		t.Fatalf("mods(Alt) = %v, want [option]", got)
	}
}

func TestPhysicalLogicalScreenOrientation(t *testing.T) {
	sess := &iosrunner.Session{ScreenW: 393, ScreenH: 852}
	surf := &iosSurface{lastW: 1179, lastH: 2556}
	sw, sh := physicalLogicalScreen(surf, sess)
	if sw != 393 || sh != 852 {
		t.Fatalf("portrait = (%v,%v), want (393,852)", sw, sh)
	}
	surf.lastW, surf.lastH = 2556, 1179
	sw, sh = physicalLogicalScreen(surf, sess)
	if sw != 852 || sh != 393 {
		t.Fatalf("landscape = (%v,%v), want (852,393)", sw, sh)
	}
}

func TestPhysicalGestureScrollLatestWins(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()
	g.scrollDelay = 10 * time.Millisecond

	sess := &iosrunner.Session{ScreenW: 400, ScreenH: 800}
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	var calls int
	var lastDY float64

	dispatch := func(_, y1, _, y2 float64, _ int) {
		mu.Lock()
		calls++
		c := calls
		lastDY = y2 - y1
		mu.Unlock()
		started <- struct{}{}
		if c == 1 {
			<-release
		}
	}

	g.recordScroll(200, 400, 0, 40, 400, 800, sess, nil, dispatch)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first scroll dispatch")
	}

	// 在第一笔滑动尚未结束时连续发送 8 次滚轮事件，应合并为最多 1 笔最新增量，绝不积压 8 笔。
	for range 8 {
		g.recordScroll(200, 400, 0, 15, 400, 800, sess, nil, dispatch)
	}
	close(release)

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for coalesced second scroll dispatch")
	}
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("scroll dispatch count = %d, want 2 (1 in-flight + 1 coalesced)", calls)
	}
	if lastDY < 100 {
		t.Fatalf("coalesced delta = %v, want >= 100", lastDY)
	}
}

func TestPhysicalGestureTextBatchingAndFlushOrder(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()
	g.textDelay = 30 * time.Millisecond

	var mu sync.Mutex
	var events []string
	done := make(chan struct{}, 1)

	dispatchText := func(batch string) {
		mu.Lock()
		events = append(events, "text:"+batch)
		mu.Unlock()
	}

	g.recordText("h", dispatchText)
	g.recordText("i", dispatchText)
	g.recordText("!", dispatchText)
	// 在 30ms 窗口到期前触发 flushText + key，必须先把 "hi!" 合批入队再执行回车。
	g.flushText()
	g.enqueue(func() {
		mu.Lock()
		events = append(events, "key:enter")
		mu.Unlock()
		done <- struct{}{}
	})

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for flushed text + key")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"text:hi!", "key:enter"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestPhysicalGestureHoldTimerLifecycle(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()

	fired := make(chan struct{}, 2)
	g.mu.Lock()
	tr := &pointerTrail{startAt: time.Now(), startX: 100, startY: 200}
	g.pointers[1] = tr
	tr.holdTimer = time.AfterFunc(25*time.Millisecond, func() {
		g.mu.Lock()
		if g.closed || g.pointers[1] != tr || tr.longFired || tr.maxDistPx > 6 {
			g.mu.Unlock()
			return
		}
		tr.longFired = true
		tr.holdTimer = nil
		g.mu.Unlock()
		fired <- struct{}{}
	})
	g.mu.Unlock()

	select {
	case <-fired:
	case <-time.After(time.Second):
		t.Fatal("expected hold timer to fire while stationary")
	}
	g.mu.Lock()
	if !tr.longFired {
		g.mu.Unlock()
		t.Fatal("expected tr.longFired to be true after hold timer")
	}
	g.mu.Unlock()

	// 验证超过 6px 移动或 stopAllHoldTimersLocked 后不会误触。
	tr2 := &pointerTrail{startAt: time.Now(), startX: 100, startY: 200}
	g.mu.Lock()
	g.pointers[2] = tr2
	tr2.holdTimer = time.AfterFunc(25*time.Millisecond, func() {
		fired <- struct{}{}
	})
	g.stopAllHoldTimersLocked()
	g.mu.Unlock()

	select {
	case <-fired:
		t.Fatal("stopped hold timer must not fire")
	case <-time.After(60 * time.Millisecond):
	}
}

func TestPhysicalGestureRunSyncOrdersAfterFlushedText(t *testing.T) {
	g := newPhysicalGestureAgg()
	defer g.close()
	g.textDelay = 50 * time.Millisecond

	var mu sync.Mutex
	var events []string

	g.recordText("hello", func(batch string) {
		mu.Lock()
		events = append(events, "text:"+batch)
		mu.Unlock()
	})
	err := g.runSync(context.Background(), func() error {
		mu.Lock()
		events = append(events, "toolbar:home")
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("runSync err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"text:hello", "toolbar:home"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestIOSThrottleSurfaceMappingAndFormat(t *testing.T) {
	dnsSt := ioscond.Status{
		Active:      true,
		Preset:      "dns",
		ProfileID:   "SlowNetworkHighLatencyDNS",
		ProfileName: "High Latency DNS",
		DNSDelayMs:  3000,
	}
	surfSt := surfaceThrottleFromIOSStatus(dnsSt)
	if !surfSt.Active || surfSt.Preset != "dns" || surfSt.LatencyMs != 3000 || surfSt.Offline {
		t.Fatalf("surfaceThrottleFromIOSStatus(dns) = %+v", surfSt)
	}
	if got := formatIOSThrottleSpec(dnsSt); got != "DNS +3000ms" {
		t.Fatalf("formatIOSThrottleSpec(dns) = %q, want %q", got, "DNS +3000ms")
	}

	jitterSt := ioscond.Status{
		Active:    true,
		Preset:    "jitter",
		ProfileID: "SlowNetworkVeryBadNetwork",
		DownKBps:  125,
		UpKBps:    125,
		LatencyMs: 500,
		DropPct:   10,
	}
	if got := formatIOSThrottleSpec(jitterSt); got != "down=125 KB/s up=125 KB/s latency=500ms loss=10%" {
		t.Fatalf("formatIOSThrottleSpec(jitter) = %q", got)
	}

	offSt := ioscond.Status{Active: true, Preset: "offline", Offline: true, DropPct: 100}
	if got := formatIOSThrottleSpec(offSt); got != "100% packet loss / offline" {
		t.Fatalf("formatIOSThrottleSpec(offline) = %q", got)
	}
}

func TestPhysicalRunnerBannerSyncAndLifecyclePush(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	srvConn := plugin.NewConn(c1)
	cliConn := plugin.NewConn(c2)
	stateCh := make(chan plugin.SurfaceState, 8)
	cliConn.OnEvent(func(event string, params json.RawMessage) {
		if event != "surface.state" {
			return
		}
		var st plugin.SurfaceState
		if json.Unmarshal(params, &st) == nil {
			stateCh <- st
		}
	})
	srvConn.StartLoop()
	cliConn.StartLoop()

	dataDir := t.TempDir()
	mgr := iosrunner.NewManager(dataDir)
	defer mgr.CloseAll()

	const udid = "00008120-000A084C01A1A01E"
	const udid2 = "00008120-000A084C01A1A02F"
	srv := &iosPluginServer{
		conn:   srvConn,
		runner: mgr,
		surfaces: map[string]*iosSurface{
			"ios_phys_1": {
				id:          "ios_phys_1",
				udid:        udid,
				physical:    true,
				encoderName: "CoreMediaIO",
			},
			"ios_phys_2": {
				id:          "ios_phys_2",
				udid:        udid2,
				physical:    true,
				encoderName: "CoreMediaIO",
			},
		},
	}
	mgr.SetOnSessionStarted(srv.onRunnerSessionStarted)
	mgr.SetOnSessionStopped(srv.onRunnerSessionStopped)

	// 0. pushSurfaceState 在 conn == nil 时安全空操作不 panic
	(&iosPluginServer{}).pushSurfaceState(&iosSurface{id: "nil_conn", physical: true}, nil)

	// 1. 未配置 Team 时，physicalActionBanner 返回只读观看引导
	b1 := srv.physicalActionBanner(udid)
	if b1 == nil || b1.Text != "View-only (USB L1)" {
		t.Fatalf("unconfigured banner = %+v, want View-only (USB L1)", b1)
	}

	// 2. 通过 handleRunnerTool("save") 保存全局配置后，必须同步全部已打开的真机投屏窗为 Touch control idle
	if _, err := srv.handleRunnerTool(context.Background(), udid, "save", json.RawMessage(`{"teamId":"MBNS5262S5","bundleId":"app.posse.iosrunner.mbns5262s5","certSha1":"AABBCC","certName":"Old Cert"}`)); err != nil {
		t.Fatalf("handleRunnerTool(save) err = %v", err)
	}
	seenSaved := map[string]bool{}
	for range 2 {
		select {
		case st := <-stateCh:
			if st.ActionBanner == nil || st.ActionBanner.Text != "Touch control idle" || st.ActionBanner.ActionLabel != "Activate" || st.ActionBanner.ToolKind != "runner" || st.ActionBanner.ActionID != "" {
				t.Fatalf("after save ActionBanner = %+v, want Touch control idle with runner dialog", st.ActionBanner)
			}
			seenSaved[st.SessionID] = true
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for surface.state on all physical surfaces after save")
		}
	}
	if !seenSaved["ios_phys_1"] || !seenSaved["ios_phys_2"] {
		t.Fatalf("expected both physical surfaces synced after save, got %v", seenSaved)
	}

	// 3. onRunnerSessionStarted 遇到已不活跃的过期会话时，绝不可覆盖底栏为假 L2 状态
	srv.onRunnerSessionStarted(udid, &iosrunner.Session{UDID: udid, Port: 54321})
	select {
	case st := <-stateCh:
		t.Fatalf("stale onRunnerSessionStarted must not push state, got %+v", st)
	case <-time.After(80 * time.Millisecond):
	}

	// 4. handleRunnerTool("start") 删空 TeamID 必须返回 bad_request，不可静默回退旧配置
	if _, err := srv.handleRunnerTool(context.Background(), udid, "start", json.RawMessage(`{"teamId":"","bundleId":"","certSha1":"","certName":""}`)); err == nil {
		t.Fatal("expected bad_request when teamId is explicitly cleared")
	}

	// 5. handleRunnerTool("build") 切换新 Team 且传空 bundleId/certSha1 时，必须清空旧证书指纹并回落新默认包名
	ctxCanceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = srv.handleRunnerTool(ctxCanceled, udid, "build", json.RawMessage(`{"teamId":"NEWTEAM999","bundleId":"","certSha1":"","certName":""}`))
	savedCfg, err := iosrunner.LoadConfig(dataDir)
	if err != nil {
		t.Fatalf("LoadConfig err = %v", err)
	}
	if savedCfg.TeamID != "NEWTEAM999" || savedCfg.BundleID != "app.posse.iosrunner.newteam999" || savedCfg.CertSHA1 != "" || savedCfg.CertName != "" {
		t.Fatalf("expected switched team with cleared cert and default bundle, got %+v", savedCfg)
	}
	// 排空 build 保存与 progress/defer 经管道异步投递的残留状态推送，避免干扰下一步断言
	drainTimer := time.NewTimer(50 * time.Millisecond)
	for {
		select {
		case <-stateCh:
			if !drainTimer.Stop() {
				select {
				case <-drainTimer.C:
				default:
				}
			}
			drainTimer.Reset(50 * time.Millisecond)
		case <-drainTimer.C:
			goto drained
		}
	}
drained:

	// 6. syncPhysicalRunnerBanner 在不传 UDID 时（如 CLI runner setup）能同步所有真机投屏窗
	srv.syncPhysicalRunnerBanner("")
	seenGlobal := map[string]bool{}
	for range 2 {
		select {
		case st := <-stateCh:
			if st.ActionBanner == nil || st.ActionBanner.Text != "Touch control idle" || st.ActionBanner.ActionLabel != "Activate" || st.ActionBanner.ToolKind != "runner" || st.ActionBanner.ActionID != "" {
				t.Fatalf("after global sync ActionBanner = %+v, want Touch control idle with runner dialog", st.ActionBanner)
			}
			seenGlobal[st.SessionID] = true
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for surface.state after global sync")
		}
	}
	if !seenGlobal["ios_phys_1"] || !seenGlobal["ios_phys_2"] {
		t.Fatalf("expected both physical surfaces synced on global sync, got %v", seenGlobal)
	}
}

func TestPrepareDragPathFlingVsSlowDragAndCompaction(t *testing.T) {
	// 1. 快速列表甩动（即使 up 重复追加了与最后 move 重合的终点），按 [tEnd-65ms, tEnd-15ms] 窗口应识别为快滑并压缩回放时长
	var fling []iosrunner.PathPoint
	for i := 0; i <= 20; i++ {
		fling = append(fling, iosrunner.PathPoint{
			X:   200,
			Y:   700 - float64(i)*22,
			TMs: i * 25, // 总长 500ms，末速 880 pt/s
		})
	}
	// 模拟 up 重复追加相同终点坐标
	last := fling[len(fling)-1]
	fling = append(fling, iosrunner.PathPoint{X: last.X, Y: last.Y, TMs: last.TMs + 10})
	gotFling := prepareDragPath(fling)
	if span := gotFling[len(gotFling)-1].TMs; span < 70 || span > 230 {
		t.Fatalf("fast fling should compress duration into [70,230]ms, got %dms (%d pts)", span, len(gotFling))
	}

	// 2. 抬指前已停稳的精准慢拖（总长 900ms，最后 150ms 静止），必须保持 1:1 原始节奏不压缩甩飞
	slow := []iosrunner.PathPoint{
		{X: 100, Y: 500, TMs: 0},
		{X: 180, Y: 500, TMs: 300},
		{X: 250, Y: 500, TMs: 750},
		{X: 251, Y: 500, TMs: 850},
		{X: 251, Y: 500, TMs: 900},
	}
	gotSlow := prepareDragPath(slow)
	if span := gotSlow[len(gotSlow)-1].TMs; span < 850 {
		t.Fatalf("settled slow drag must preserve 1:1 timing, got %dms", span)
	}

	// 3. 高回报率鼠标超过 256 点时前段偶数抽稀，保留首点与尾部近期轨迹不硬截断
	pts := make([]rawTouchPt, 256)
	for i := range pts {
		pts[i] = rawTouchPt{x: float64(i), y: float64(i * 2), tMs: i * 2}
	}
	compacted := compactTrailPoints(pts)
	if len(compacted) >= 256 {
		t.Fatalf("expected compacted len < 256, got %d", len(compacted))
	}
	if compacted[0].x != 0 || compacted[len(compacted)-1].x != 255 {
		t.Fatalf("compactTrailPoints lost endpoints: first=%+v last=%+v", compacted[0], compacted[len(compacted)-1])
	}
}

func TestEnsureLatestRGBAReturnsImmutableFramesForAsyncRecording(t *testing.T) {
	const w, h = 8, 8
	yStride, uvStride, yBytes, uvBytes, total := plugin.NV12Layout(w, h)
	surf := &iosSurface{
		lastNV12: &plugin.NV12Frame{
			Width:     w,
			Height:    h,
			YStride:   yStride,
			UVStride:  uvStride,
			Matrix:    plugin.YUVMatrixBT709,
			FullRange: true,
			Data:      make([]byte, total),
		},
		lastNV12Seq: 1,
	}
	for i := 0; i < yBytes; i++ {
		surf.lastNV12.Data[i] = 200
	}
	for i := yBytes; i < yBytes+uvBytes; i++ {
		surf.lastNV12.Data[i] = 128
	}
	f1 := surf.ensureLatestRGBA()
	if f1 == nil {
		t.Fatal("expected first RGBA frame")
	}
	snap1 := f1.RGBAAt(0, 0)

	// 下一帧更新 NV12 亮度后再次转码，不能原地修改 f1 的像素（录屏通道可能仍在异步编码 f1）。
	for i := 0; i < yBytes; i++ {
		surf.lastNV12.Data[i] = 20
	}
	surf.lastNV12Seq = 2
	f2 := surf.ensureLatestRGBA()
	if f2 == nil || f2 == f1 {
		t.Fatalf("expected distinct immutable RGBA frame for next seq, got same pointer=%v", f2 == f1)
	}
	if got := f1.RGBAAt(0, 0); got != snap1 {
		t.Fatalf("previous frame pixels were mutated in place: got %+v, want %+v", got, snap1)
	}
	if got := f2.RGBAAt(0, 0); got.R >= snap1.R {
		t.Fatalf("expected darker second frame, f1=%+v f2=%+v", snap1, got)
	}
}
