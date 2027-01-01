package daemon

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/plugin"
	"posse/internal/rpc"
)

func TestDaemonPluginRPCAndSubscribe(t *testing.T) {
	// macOS Unix socket 路径硬上限 104 字节，长测试名配 t.TempDir() 会超长，用短 /tmp 目录
	home, err := os.MkdirTemp("/tmp", "pplug-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	// 安装一个 L0 主题插件，验证 plugin.list / dump / doctor / reload / subscribe 全链路
	pdir := filepath.Join(plugin.PluginsDir(home), "example.theme")
	if err := os.MkdirAll(filepath.Join(pdir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "themes", "dark.json"), []byte(`{"id":"ex-dark","name":"Ex Dark","appearance":"dark","ui":{"background":"#11121a","accent":"#7aa2f7"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m := `{"schemaVersion":1,"id":"example.theme","name":"Example Theme","version":"0.1.0","runtime":{"type":"none"},"contributes":{"themes":[{"id":"ex-dark","name":"Ex Dark","appearance":"dark","path":"themes/dark.json"}]}}`
	if err := os.WriteFile(filepath.Join(pdir, plugin.ManifestFilename), []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{Home: home})
	}()
	sock := SocketPath(home)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("unix", sock, 100*time.Millisecond); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	var listRes struct {
		Plugins []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
			Active  bool   `json:"active"`
		} `json:"plugins"`
		Official []plugin.OfficialEntry `json:"official"`
	}
	if err := rpc.Call(ctx, sock, "plugin.list", nil, &listRes); err != nil {
		t.Fatalf("plugin.list: %v", err)
	}
	if len(listRes.Plugins) != 1 || listRes.Plugins[0].ID != "example.theme" || !listRes.Plugins[0].Active {
		t.Fatalf("unexpected plugin.list: %+v", listRes.Plugins)
	}
	if len(listRes.Official) < 2 {
		t.Fatalf("expected official catalog in plugin.list, got %+v", listRes.Official)
	}

	// 建立 plugin.subscribe 长连接并触发 plugin.reload，验证实时推送事件到达
	var subAck struct {
		Subscribed bool `json:"subscribed"`
		CanWrite   bool `json:"canWrite"`
	}
	conn, r, err := rpc.Open(ctx, sock, "plugin.subscribe", nil, &subAck)
	if err != nil {
		t.Fatalf("plugin.subscribe: %v", err)
	}
	defer conn.Close()
	if !subAck.Subscribed || !subAck.CanWrite {
		t.Fatalf("unexpected subscribe ack: %+v", subAck)
	}

	if err := rpc.Call(ctx, sock, "plugin.reload", nil, nil); err != nil {
		t.Fatalf("plugin.reload: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read subscribed event: %v", err)
	}
	var ev pluginEventEnvelope
	if err := json.Unmarshal(line, &ev); err != nil || ev.Event != "plugin.reloaded" {
		t.Fatalf("unexpected event line %q (%v)", string(line), err)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("daemon did not shut down cleanly")
	}
}

func TestPluginCLIIsMutatingAndActiveCancel(t *testing.T) {
	readOnlyShared := [][]string{
		nil,
		{"devices"},
		{"throttle"},
		{"record", "--duration", "4s"},
		{"runner", "doctor"},
		{"runner", "status"},
		{"runner", "teams"},
		{"dumpsys", "window", "windows", "--grep", "mFrame"},
		{"prop", "--prefix", "hw_sc."},
	}
	readOnlyAndroid := append(append([][]string(nil), readOnlyShared...),
		[]string{"observe", "-s", "SER1"},
		[]string{"logcat", "--serial=SER1", "--lines", "50"},
		[]string{"info", "-s", "SER1"},
		[]string{"throttle", "status", "-s", "SER1"},
		[]string{"record", "start", "-s", "SER1"},
	)
	readOnlyIOS := append(append([][]string(nil), readOnlyShared...),
		[]string{"observe", "-u", "UDID1"},
		[]string{"logs", "-u", "UDID1"},
		[]string{"info", "-u", "UDID1"},
		[]string{"throttle", "status", "-u", "UDID1"},
		[]string{"wait", "-u", "SIM-1", "--present", "Login"},
	)
	for _, args := range readOnlyAndroid {
		if mut, _ := pluginCLIIsMutating(plugin.OfficialAndroid, args); mut {
			t.Fatalf("expected read-only Android args %v not to be marked mutating", args)
		}
	}
	for _, args := range readOnlyIOS {
		if mut, _ := pluginCLIIsMutating(plugin.OfficialIOS, args); mut {
			t.Fatalf("expected read-only iOS args %v not to be marked mutating", args)
		}
	}
	if kind, canCancel, dev := classifyPluginCLI(plugin.OfficialIOS, []string{"wait", "-u", "SIM-1", "--present", "Login"}); kind != pluginCLIObserveLong || !canCancel || dev != "SIM-1" {
		t.Fatalf("classifyPluginCLI(wait) = (%v, %v, %q), want (observeLong, true, SIM-1)", kind, canCancel, dev)
	}
	if kind, canCancel, dev := classifyPluginCLI(plugin.OfficialAndroid, []string{"record", "start", "-s", "SER1"}); kind != pluginCLIObserveLong || canCancel || dev != "SER1" {
		t.Fatalf("classifyPluginCLI(record) = (%v, %v, %q), want (observeLong, false, SER1)", kind, canCancel, dev)
	}

	mutating := []struct {
		pluginID string
		args     []string
		device   string
	}{
		{plugin.OfficialAndroid, []string{"tap", "-s", "SER1", "100", "200"}, "SER1"},
		{plugin.OfficialAndroid, []string{"--serial=SER2", "fill", "e1", "hello"}, "SER2"},
		{plugin.OfficialAndroid, []string{"logcat", "-s", "SER3", "--clear"}, "SER3"},
		{plugin.OfficialAndroid, []string{"rm", "-s", "SER4", "/sdcard/a.txt"}, "SER4"},
		{plugin.OfficialAndroid, []string{"throttle", "3g", "-s", "SER5"}, "SER5"},
		{plugin.OfficialAndroid, []string{"throttle", "--down", "100", "-s", "SER6"}, "SER6"},
		// Android 单设备省略 -s 时第二参数是 APK 路径/包名，deviceID 必须留空以匹配人工接管取消
		{plugin.OfficialAndroid, []string{"install", "/tmp/demo.apk"}, ""},
		{plugin.OfficialAndroid, []string{"launch", "com.example.app"}, ""},
		{plugin.OfficialIOS, []string{"runner", "start", "-u", "UDID-1"}, "UDID-1"},
		{plugin.OfficialIOS, []string{"install", "B5FE03A4-8473-4725-87ED-3A03895C5F9E", "/tmp/Demo.app"}, "B5FE03A4-8473-4725-87ED-3A03895C5F9E"},
		{plugin.OfficialIOS, []string{"install", "/tmp/Demo.app"}, ""},
		{plugin.OfficialIOS, []string{"unknown-write-cmd"}, ""},
	}
	for _, tc := range mutating {
		mut, dev := pluginCLIIsMutating(tc.pluginID, tc.args)
		if !mut || dev != tc.device {
			t.Fatalf("pluginCLIIsMutating(%q, %v) = (%v, %q), want (true, %q)", tc.pluginID, tc.args, mut, dev, tc.device)
		}
	}

	d := &Daemon{}
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	ctx3, cancel3 := context.WithCancel(context.Background())
	id1 := d.registerActivePluginCLI(plugin.OfficialAndroid, "SER1", "term-a", cancel1)
	_ = d.registerActivePluginCLI(plugin.OfficialAndroid, "SER2", "term-a", cancel2)
	id3 := d.registerActivePluginCLI(plugin.OfficialIOS, "UDID1", "term-b", cancel3)
	defer d.unregisterActivePluginCLI(id3)

	// Reclaim SER1 只取消 SER1 的在途 CLI，不影响 SER2 与 iOS
	d.cancelActivePluginCLI(plugin.OfficialAndroid, "SER1")
	if ctx1.Err() == nil || ctx2.Err() != nil || ctx3.Err() != nil {
		t.Fatalf("reclaim SER1 cancel mismatch: ctx1=%v ctx2=%v ctx3=%v", ctx1.Err(), ctx2.Err(), ctx3.Err())
	}
	d.unregisterActivePluginCLI(id1)

	// 终端退出只取消该终端发起的在途 CLI
	d.cancelActivePluginCLIByTerminal("term-a")
	if ctx2.Err() == nil || ctx3.Err() != nil {
		t.Fatalf("terminal exit cancel mismatch: ctx2=%v ctx3=%v", ctx2.Err(), ctx3.Err())
	}
}

func TestPluginHoldDesktopMethodsRegistered(t *testing.T) {
	if write, ok := rpc.DesktopMethod("plugin.holds"); !ok || write {
		t.Fatalf("plugin.holds DesktopMethod = (%v, %v), want (false, true)", write, ok)
	}
	if write, ok := rpc.DesktopMethod("plugin.setHold"); !ok || !write {
		t.Fatalf("plugin.setHold DesktopMethod = (%v, %v), want (true, true)", write, ok)
	}
}

func TestPluginHoldOrderRaceAndUDIDNormalization(t *testing.T) {
	d := &Daemon{}
	const udidDashed = "00008130-0011223344556677"
	const udidCompact = "000081300011223344556677"

	// 验证并发 setHold 与 registerActivePluginCLIAndSnapshotHolds 不存在“既未取消也未看到 Hold”的空档。
	for i := 0; i < 1000; i++ {
		d.setPluginDeviceHold(plugin.OfficialIOS, udidDashed, false, 0)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan []string, 1)
		release := make(chan struct{})
		go func() {
			id, held := d.registerActivePluginCLIAndSnapshotHolds(plugin.OfficialIOS, udidCompact, "t1", cancel)
			done <- held
			<-release
			d.unregisterActivePluginCLI(id)
		}()
		d.setPluginDeviceHold(plugin.OfficialIOS, udidDashed, true, time.Minute)
		held := <-done
		sawHold := false
		for _, h := range held {
			if samePluginDeviceID(plugin.OfficialIOS, h, udidCompact) {
				sawHold = true
				break
			}
		}
		if !sawHold && ctx.Err() == nil {
			close(release)
			t.Fatalf("iteration %d: write call neither saw hold nor got canceled", i)
		}
		close(release)
		cancel()
	}

	// 验证 TTL 自动释放。
	d.setPluginDeviceHold(plugin.OfficialAndroid, "SER-TTL", true, 30*time.Millisecond)
	_, heldNow := d.registerActivePluginCLIAndSnapshotHolds(plugin.OfficialAndroid, "SER-TTL", "", nil)
	if len(heldNow) != 1 || heldNow[0] != "SER-TTL" {
		t.Fatalf("expected SER-TTL held immediately, got %v", heldNow)
	}
	time.Sleep(80 * time.Millisecond)
	_, heldAfter := d.registerActivePluginCLIAndSnapshotHolds(plugin.OfficialAndroid, "SER-TTL", "", nil)
	if len(heldAfter) != 0 {
		t.Fatalf("expected SER-TTL hold expired after TTL, got %v", heldAfter)
	}
}

func TestPluginHoldSpoofedDeviceIDAndTerminalPeerGuard(t *testing.T) {
	d, ws, _ := newDiscDaemon(t)
	home := d.cfg.Home

	// 安装一个未声明 supportsHold 的设备提供插件（无需真正启动子进程：若预检放行会进入 d.plugins.Call 返回 CodeInternal 而非 manual_control）
	const pid = "demo.device"
	pdir := filepath.Join(plugin.PluginsDir(home), pid)
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"schemaVersion":1,"id":"demo.device","name":"Demo Device","version":"0.1.0","runtime":{"type":"rpc","command":"bin/missing"},"contributes":{"deviceProvider":{"platform":"android","title":"Demo"},"cli":[{"name":"demodev","summary":"demo"}]}}`
	if err := os.WriteFile(filepath.Join(pdir, plugin.ManifestFilename), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := plugin.NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	d.plugins = plugin.NewManager(reg, plugin.ManagerOptions{})

	d.setPluginDeviceHold(pid, "SER-REAL", true, time.Minute)

	// 1. 伪造 deviceId="SER-FAKE" 而 args 实际操作被 Hold 的 "-s SER-REAL"：必须被预检以 manual_control 拦截
	t.Run("spoofed deviceId with -s SER-REAL", func(t *testing.T) {
		raw1, _ := json.Marshal(map[string]any{
			"pluginId": pid,
			"command":  "demodev",
			"deviceId": "SER-FAKE",
			"args":     []string{"tap", "-s", "SER-REAL", "10", "20"},
		})
		_, err1 := d.pluginCLIExec(context.Background(), raw1)
		var re1 *rpc.Error
		if err1 == nil || !errorAsRPC(err1, &re1) || re1.Code != "manual_control" {
			t.Fatalf("spoofed deviceId with -s SER-REAL: got err=%v, want manual_control", err1)
		}
	})

	// 2. 伪造 deviceId="SER-FAKE" 且 args 省略 -s（单设备默认目标）：supportsHold=false 必须保守拦截
	t.Run("spoofed deviceId omitting -s", func(t *testing.T) {
		raw2, _ := json.Marshal(map[string]any{
			"pluginId": pid,
			"command":  "demodev",
			"deviceId": "SER-FAKE",
			"args":     []string{"tap", "10", "20"},
		})
		_, err2 := d.pluginCLIExec(context.Background(), raw2)
		var re2 *rpc.Error
		if err2 == nil || !errorAsRPC(err2, &re2) || re2.Code != "manual_control" {
			t.Fatalf("spoofed deviceId omitting -s: got err=%v, want manual_control", err2)
		}
	})

	// 3. classifyPluginCLI 严格按插件隔离 flag，阻断跨平台混用、-- 透参、带值 flag 吞词、冲突多设备及非官方插件绕过
	t.Run("classifyPluginCLI resists arg spoofing", func(t *testing.T) {
		cases := []struct {
			pluginID string
			args     []string
			wantKind pluginCLIKind
			wantDev  string
		}{
			// 非官方设备插件一律保守按写操作 + 空 deviceID
			{pid, []string{"devices", "-s", "SER-FAKE"}, pluginCLIWrite, ""},
			{pid, []string{"tap", "-u", "SER-FAKE"}, pluginCLIWrite, ""},
			// Android 忽略 -u
			{plugin.OfficialAndroid, []string{"wait", "-s", "SER-REAL", "--present", "Login", "-u", "SER-FAKE"}, pluginCLIObserveLong, "SER-REAL"},
			// iOS 忽略 -s
			{plugin.OfficialIOS, []string{"wait", "-u", "B5FE03A4-8473-4725-87ED-3A03895C5F9E", "--present", "Login", "-s", "FAKE"}, pluginCLIObserveLong, "B5FE03A4-8473-4725-87ED-3A03895C5F9E"},
			// 冲突设备 ID 必须退化为 "" 保守拦截/取消
			{plugin.OfficialAndroid, []string{"tap", "-s", "SER-REAL", "-s", "SER-FAKE", "10", "20"}, pluginCLIWrite, ""},
			// 带值 flag 吞词（--label -s SER-FAKE）不得误提取 SER-FAKE
			{plugin.OfficialAndroid, []string{"fill", "-s", "SER-REAL", "--label", "-s", "SER-FAKE"}, pluginCLIWrite, ""},
			// -- 之后参数不参与 flag 解析
			{plugin.OfficialIOS, []string{"launch", "-u", "B5FE03A4-8473-4725-87ED-3A03895C5F9E", "com.example.app", "--", "-u", "UDID-FAKE"}, pluginCLIWrite, "B5FE03A4-8473-4725-87ED-3A03895C5F9E"},
			// iOS shutdown booted / 设备名不提取为规范 UDID
			{plugin.OfficialIOS, []string{"shutdown", "booted"}, pluginCLIWrite, ""},
		}
		for _, tc := range cases {
			kind, _, dev := classifyPluginCLI(tc.pluginID, tc.args)
			if kind != tc.wantKind || dev != tc.wantDev {
				t.Fatalf("classifyPluginCLI(%q, %v) = (%v, %q), want (%v, %q)", tc.pluginID, tc.args, kind, dev, tc.wantKind, tc.wantDev)
			}
		}
	})

	// 4. 托管终端内子进程不得调用画布/接管 RPC，也不得经 deviceAction 绕过 Hold 或经 host.call 代理
	t.Run("terminal peer blocked on hold canvas and deviceAction", func(t *testing.T) {
		termPID := startSleepTermPID(t, d, ws.ID)
		termCtx := rpc.WithPeerPID(context.Background(), termPID)

		rawSetHold, _ := json.Marshal(map[string]any{"pluginId": pid, "deviceId": "SER-REAL", "hold": false})
		if _, err := d.pluginSetHold(termCtx, rawSetHold); err == nil {
			t.Fatal("terminal peer was allowed to clear Manual Hold via plugin.setHold")
		}
		_, heldNow := d.registerActivePluginCLIAndSnapshotHolds(pid, "SER-REAL", "", nil)
		if len(heldNow) != 1 || heldNow[0] != "SER-REAL" {
			t.Fatalf("Manual Hold on SER-REAL was cleared by terminal peer: held=%v", heldNow)
		}

		// 非终端上下文（桌面端）可以正常操作 plugin.setHold / plugin.reclaim
		if _, err := d.pluginReclaim(context.Background(), []byte(`{"pluginId":"demo.device","deviceId":"SER-REAL"}`)); err != nil {
			t.Fatalf("non-terminal plugin.reclaim failed: %v", err)
		}

		rawReclaim, _ := json.Marshal(map[string]any{"pluginId": pid, "deviceId": "SER-REAL"})
		if _, err := d.pluginReclaim(termCtx, rawReclaim); err == nil {
			t.Fatal("terminal peer was allowed to call plugin.reclaim")
		}

		rawInput, _ := json.Marshal(map[string]any{"pluginId": pid, "input": map[string]any{"sessionId": "s1", "kind": "tap"}})
		if _, err := d.pluginSurfaceInput(termCtx, rawInput); err == nil {
			t.Fatal("terminal peer was allowed to call plugin.surfaceInput")
		}

		rawAction, _ := json.Marshal(map[string]any{"pluginId": pid, "sessionId": "and_1", "actionId": "home"})
		if _, err := d.pluginSurfaceAction(termCtx, rawAction); err == nil {
			t.Fatal("terminal peer was allowed to call plugin.surfaceAction")
		}

		rawViewers, _ := json.Marshal(map[string]any{"pluginId": pid, "delta": -1})
		if _, err := d.pluginSurfaceViewers(termCtx, rawViewers); err == nil {
			t.Fatal("terminal peer was allowed to call plugin.surfaceViewers")
		}

		rawOpen, _ := json.Marshal(map[string]any{"pluginId": pid, "deviceId": "SER-REAL"})
		if err := d.pluginSurfaceOpen(termCtx, rawOpen, nil, nil); err == nil {
			t.Fatal("terminal peer was allowed to call plugin.surfaceOpen")
		}

		rawDevAct, _ := json.Marshal(map[string]any{
			"pluginId": pid,
			"method":   "device.tool",
			"payload":  map[string]any{"deviceId": "SER-REAL", "action": "reboot"},
		})
		_, derr := d.pluginDeviceAction(termCtx, rawDevAct)
		var dre *rpc.Error
		if derr == nil || !errorAsRPC(derr, &dre) || dre.Code != rpc.CodePermissionDenied {
			t.Fatalf("terminal peer plugin.deviceAction: got err=%v, want permission_denied", derr)
		}

		for _, blocked := range []string{"plugin.setHold", "plugin.reclaim", "plugin.surfaceInput", "plugin.surfaceAction", "plugin.surfaceViewers"} {
			if _, ok := hostCallAllowed(blocked); ok {
				t.Fatalf("hostCallAllowed(%q) = true, want false", blocked)
			}
		}
	})
}

func errorAsRPC(err error, dst **rpc.Error) bool {
	re, ok := err.(*rpc.Error)
	if ok {
		*dst = re
	}
	return ok
}

func startSleepTermPID(t *testing.T, d *Daemon, workspaceID string) int {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"workspace": workspaceID,
		"command":   []string{"/bin/sh", "-c", "sleep 30"},
	})
	res, err := d.terminalCreate(context.Background(), raw)
	if err != nil {
		t.Fatalf("terminalCreate: %v", err)
	}
	termID := res.(terminalInfo).ID
	t.Cleanup(func() { d.destroyTerminal(termID, time.Second) })
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range d.sessionsIn("") {
			if s != nil && s.ID == termID && s.Running() && s.Pid() > 0 {
				return s.Pid()
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("terminal %s did not start with valid pid", termID)
	return 0
}

func TestPluginDeviceActionTerminalPeerDefaultDeny(t *testing.T) {
	d, ws, _ := newDiscDaemon(t)
	home := d.cfg.Home

	// 安装官方 iOS 与 Android 设备插件清单（不启真实子进程：放行路径进入 d.plugins.Call 返回 CodeInternal，拒绝路径直接返回 permission_denied）
	for _, spec := range []struct {
		id       string
		platform string
		cli      string
	}{
		{plugin.OfficialIOS, "ios", "ios"},
		{plugin.OfficialAndroid, "android", "android"},
	} {
		pdir := filepath.Join(plugin.PluginsDir(home), spec.id)
		if err := os.MkdirAll(pdir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := `{"schemaVersion":1,"id":"` + spec.id + `","name":"` + spec.id + `","version":"0.1.0","runtime":{"type":"rpc","command":"bin/missing"},"contributes":{"deviceProvider":{"platform":"` + spec.platform + `","title":"` + spec.id + `","supportsHold":true},"cli":[{"name":"` + spec.cli + `","summary":"dev"}]}}`
		if err := os.WriteFile(filepath.Join(pdir, plugin.ManifestFilename), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := plugin.NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	d.plugins = plugin.NewManager(reg, plugin.ManagerOptions{})

	const heldIOS = "B5FE03A4-8473-4725-87ED-3A03895C5F9E"
	const otherIOS = "11111111-2222-3333-4444-555555555555"
	const heldAndroid = "emulator-5554"
	const otherAndroid = "SER-OTHER-2"

	termPID := startSleepTermPID(t, d, ws.ID)
	termCtx := rpc.WithPeerPID(context.Background(), termPID)

	blockedCases := []struct {
		name     string
		pluginID string
		method   string
		payload  map[string]any
	}{
		{"iOS canonical boot without hold", plugin.OfficialIOS, "device.boot", map[string]any{"deviceId": otherIOS}},
		{"iOS alias booted", plugin.OfficialIOS, "device.shutdown", map[string]any{"deviceId": "booted"}},
		{"iOS compact held udid", plugin.OfficialIOS, "device.shutdown", map[string]any{"udid": strings.ReplaceAll(heldIOS, "-", "")}},
		{"iOS device.tool", plugin.OfficialIOS, "device.tool", map[string]any{"action": "kill_sim"}},
		{"Android canonical shutdown without hold", plugin.OfficialAndroid, "device.shutdown", map[string]any{"serial": otherAndroid}},
		{"Android device.manage", plugin.OfficialAndroid, "device.manage", map[string]any{"managedId": "Pixel_8_API_35", "deviceId": otherAndroid}},
		{"Android device.connect", plugin.OfficialAndroid, "device.connect", map[string]any{"addr": "192.168.1.5:5555"}},
		{"Android device.pair", plugin.OfficialAndroid, "device.pair", map[string]any{"addr": "192.168.1.5:37000", "code": "123456"}},
		{"Android device.disconnect", plugin.OfficialAndroid, "device.disconnect", map[string]any{"deviceId": otherAndroid, "addr": "127.0.0.1:5555"}},
		{"Android device.tool", plugin.OfficialAndroid, "device.tool", map[string]any{"deviceId": otherAndroid, "action": "restart_adb"}},
	}
	// 无 Hold 与有 Hold 状态下，托管终端调用非 discover 动作一律返回 permission_denied
	for _, withHold := range []bool{false, true} {
		if withHold {
			d.setPluginDeviceHold(plugin.OfficialIOS, heldIOS, true, time.Minute)
			d.setPluginDeviceHold(plugin.OfficialAndroid, heldAndroid, true, time.Minute)
		}
		for _, tc := range blockedCases {
			raw, _ := json.Marshal(map[string]any{
				"pluginId": tc.pluginID,
				"method":   tc.method,
				"payload":  tc.payload,
			})
			_, err := d.pluginDeviceAction(termCtx, raw)
			var re *rpc.Error
			if err == nil || !errorAsRPC(err, &re) || re.Code != rpc.CodePermissionDenied {
				t.Fatalf("withHold=%v %s: got err=%v, want permission_denied", withHold, tc.name, err)
			}
		}
	}

	// 托管终端的 device.discover 与桌面端/宿主机外部调用的写类动作正常放行（穿过权限检查进入 plugin.Call -> CodeInternal）
	allowedCases := []struct {
		name     string
		ctx      context.Context
		pluginID string
		method   string
		payload  map[string]any
	}{
		{"terminal device.discover", termCtx, plugin.OfficialIOS, "device.discover", map[string]any{}},
		{"desktop device.boot", context.Background(), plugin.OfficialIOS, "device.boot", map[string]any{"deviceId": otherIOS}},
		{"desktop device.shutdown", context.Background(), plugin.OfficialAndroid, "device.shutdown", map[string]any{"serial": heldAndroid}},
		{"desktop device.tool", context.Background(), plugin.OfficialAndroid, "device.tool", map[string]any{"action": "restart_adb"}},
	}
	for _, tc := range allowedCases {
		raw, _ := json.Marshal(map[string]any{
			"pluginId": tc.pluginID,
			"method":   tc.method,
			"payload":  tc.payload,
		})
		_, err := d.pluginDeviceAction(tc.ctx, raw)
		var re *rpc.Error
		if err == nil || !errorAsRPC(err, &re) || re.Code != rpc.CodeInternal {
			t.Fatalf("%s: got err=%v, want plugin call CodeInternal (allowed past guard)", tc.name, err)
		}
	}
}
