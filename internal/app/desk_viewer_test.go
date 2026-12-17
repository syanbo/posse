package app

import (
	"os"
	"path/filepath"
	"testing"

	"posse/internal/remote"
	"posse/internal/rpc"

	"github.com/egoist/mygo/style"
)

func TestResolveRemoteUDPHost(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "Host studio\n  HostName 100.64.10.20\n  User alice\n"
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		target string
		want   string
	}{
		{"alice@192.168.1.5", "192.168.1.5"},
		{"studio", "100.64.10.20"},
		{"bob@studio", "100.64.10.20"},
		{"[::1]", "::1"},
		{"127.0.0.1:2222", "127.0.0.1"},
	}
	for _, tc := range cases {
		got := resolveRemoteUDPHost(remote.Host{Target: tc.target}, home)
		if got != tc.want {
			t.Errorf("resolveRemoteUDPHost(%q) = %q, want %q", tc.target, got, tc.want)
		}
	}

	if !isLoopbackHost("127.0.0.1") || !isLoopbackHost("localhost") || !isLoopbackHost("::1") {
		t.Error("expected loopback hosts to be detected")
	}
	if isLoopbackHost("100.64.10.20") {
		t.Error("non-loopback IP should not be flagged as loopback")
	}
}

func TestHostActionsIncludesRemoteDesktopOnlyWhenDeskV1Advertised(t *testing.T) {
	m := appL()
	h := remote.Host{ID: "mac-studio", Name: "Mac Studio", Target: "alice@studio"}
	hasLabel := func(build func(*popMenu), label string) bool {
		seq := 0
		pm := newPopMenu(&seq, -1)
		build(pm)
		for _, item := range pm.items {
			if item.label == label {
				return true
			}
		}
		return false
	}

	// 未声明 desk.v1 的远程主机（例如 Linux）不应出现「远程桌面」入口
	aLinux := &app{
		viewID:     h.ID,
		host:       newHostSession(h.ID, "test"),
		remoteInfo: &rpc.RemoteInfo{Platform: "linux", Features: []string{"terminal.pin.v1"}},
	}
	aLinux.host.current = hostSnapshot{HostID: h.ID, Connected: true, Controlled: true}
	if hasLabel(aLinux.hostActionsBuild(m, h, true), m.HostRemoteDesktop()) {
		t.Fatal("linux host without desk.v1 should not show Remote Desktop action")
	}

	// 声明了 desk.v1 的 macOS 远程主机应出现「远程桌面」入口
	aMac := &app{
		viewID:     h.ID,
		host:       newHostSession(h.ID, "test"),
		remoteInfo: &rpc.RemoteInfo{Platform: "darwin", Features: []string{"desk.v1"}},
	}
	aMac.host.current = hostSnapshot{HostID: h.ID, Connected: true, Controlled: true}
	if !hasLabel(aMac.hostActionsBuild(m, h, true), m.HostRemoteDesktop()) {
		t.Fatal("darwin host advertising desk.v1 should show Remote Desktop action")
	}

	// 未连接的离线远端主机也应直接显示「远程桌面」入口（支持一键直连而不切走主窗口）
	aOffline := &app{
		viewID: localHostID,
		host:   newHostSession(localHostID, "test"),
	}
	if !hasLabel(aOffline.hostActionsBuild(m, h, false), m.HostRemoteDesktop()) {
		t.Fatal("disconnected remote host should show Remote Desktop action for direct launch")
	}
}

// TestHostConnectionsHoldActiveMatchesRemotePool 验证 hostConnections.holdActive 与真实 *remote.Connections.HoldActive
// 的 3 返回值签名完全匹配（回归 MF-1）。
func TestHostConnectionsHoldActiveMatchesRemotePool(t *testing.T) {
	// 编译期约束：确保 *remote.Connections 精确实现 hostConnections.holdActive 断言的接口签名
	type holdActivePool interface {
		hostTransportCleanup
		HoldActive(string) (*remote.Session, func(), error)
	}
	var pool holdActivePool = remote.NewConnections()
	defer pool.Close()

	k := &hostConnections{pool: pool}
	// 未连接主机时应走通 3 返回值分支并安全返回 (nil, nil)
	if got, rel := k.holdActive("missing"); got != nil || rel != nil {
		t.Fatalf("holdActive(missing) = (%v, %t), want (nil, false)", got, rel != nil)
	}
}

// TestDeskViewerCloseReentrantSafe 验证关闭窗口期间同步触发重入 close(false) 绝不死锁主线程。
func TestDeskViewerCloseReentrantSafe(t *testing.T) {
	owner := &app{}
	dw := &deskViewerWindow{owner: owner}
	owner.deskViewers = []*deskViewerWindow{dw}
	reentered := make(chan struct{})
	dw.holdRelease = func() {
		dw.close(false)
		close(reentered)
	}
	dw.close(false)
	dw.close(false)
	<-reentered
	if len(owner.deskViewers) != 0 {
		t.Fatalf("deskViewers not cleared: %d", len(owner.deskViewers))
	}
}

func TestDeskStatusColorsMatchMobileSemantics(t *testing.T) {
	pal := currentThemeSet().palDark
	if got := deskRouteColor(pal, "direct"); got != pal.sage {
		t.Fatalf("direct color = %v, want sage", got)
	}
	if got := deskRouteColor(pal, "ts"); got != pal.sky {
		t.Fatalf("ts color = %v, want sky", got)
	}
	if got := deskRouteColor(pal, "relay"); got != pal.honey {
		t.Fatalf("relay color = %v, want honey", got)
	}
	if got := deskLatencyColor(pal, 0, pal.sky); got != pal.sky {
		t.Fatalf("unmeasured rtt color = %v, want fallback sky", got)
	}
	if got := deskLatencyColor(pal, 12, pal.honey); got != pal.sage {
		t.Fatalf("12ms color = %v, want sage", got)
	}
	if got := deskLatencyColor(pal, 200, pal.sage); got != style.Palette.TextMuted {
		t.Fatalf("200ms color = %v, want TextMuted", got)
	}
	if got := deskLatencyColor(pal, 350, pal.sage); got != pal.honey {
		t.Fatalf("350ms color = %v, want honey", got)
	}
}
