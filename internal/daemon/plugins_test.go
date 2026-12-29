package daemon

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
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
	readOnly := [][]string{
		nil,
		{"devices"},
		{"observe", "-s", "SER1"},
		{"logcat", "--serial=SER1", "--lines", "50"},
		{"info", "-s", "SER1"},
		{"logs", "-u", "UDID1"},
		{"throttle"},
		{"throttle", "status", "-s", "SER1"},
		{"record", "start", "-s", "SER1"},
		{"record", "--duration", "4s"},
		{"wait", "-u", "SIM-1", "--present", "Login"},
		{"runner", "doctor"},
		{"runner", "status"},
		{"runner", "teams"},
		{"dumpsys", "window", "windows", "--grep", "mFrame"},
		{"prop", "--prefix", "hw_sc."},
	}
	for _, args := range readOnly {
		if mut, _ := pluginCLIIsMutating(plugin.OfficialAndroid, args); mut {
			t.Fatalf("expected read-only args %v not to be marked mutating", args)
		}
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
