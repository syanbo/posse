package app

import (
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/deskclient"
	"posse/internal/remote"
	"posse/internal/rpc"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

// TestDeskViewerOnboardingAndZeroJitter 用无头 Tester 验证：
// 1) 右置彩色状态胶囊每秒跳变 RTT/FPS 时，左侧锁屏胶囊/解锁 Popover 零水平位移、键盘直通 Tooltip 持续稳定不闪烁；
// 2) 浮层通知 Toast 与解锁 Popover 不挤压内容区、且密码输入框可正常输入；
// 3) 远端缺辅助功能（仅观看胶囊+菜单）与远端缺录屏权限（两步引导卡片）正确渲染。
func TestDeskViewerOnboardingAndZeroJitter(t *testing.T) {
	owner := &app{
		viewID: localHostID,
	}
	dw := &deskViewerWindow{
		owner:         owner,
		host:          remote.Host{ID: "mac-qa", Name: "M2-Packer", Target: "ddt@172.31.10.6"},
		rev:           ui.NewSignal(uint64(0)),
		statsRev:      ui.NewSignal(uint64(0)),
		noticeRev:     ui.NewSignal(uint64(0)),
		unlockOpenSig: ui.NewSignal(false),
		pwdSig:        ui.NewSignal(""),
		state:         deskViewerStreaming,
		remoteLocked:  true,
		capPassword:   true,
		capFPS:        true,
		capRes:        true,
		stats:         deskclient.ClientStats{Route: "direct", RTTMs: 5, FPS: 60},
	}

	tt := newTester(func() {
		owner.deskViewerView(dw)
	}, 1100, 680)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()

	shotDir := os.Getenv("POSSE_SAVE_DESK_SHOTS")
	saveShot := func(name string) {
		if shotDir == "" {
			return
		}
		img := tt.Image()
		if img == nil {
			t.Fatalf("nil screenshot for %s", name)
		}
		p := filepath.Join(shotDir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", p, err)
		}
		defer f.Close()
		if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 86}); err != nil {
			t.Fatalf("encode %s: %v", p, err)
		}
	}

	m := appL()

	// 1. 悬停键盘直通按钮 -> 等待 700ms 出现 Tooltip，再连续 5 次刷新 statsRev（不同路线与宽窄数字），验证 Tooltip 全程稳定不闪烁
	if err := tt.Hover(m.DeskViewerPassthrough()); err != nil {
		t.Fatalf("hover passthrough button: %v", err)
	}
	tt.Advance(700 * time.Millisecond)
	wantTip := owner.withKey(m.DeskViewerPassthroughTooltip(), "deskReleaseKeys")
	if !tt.HasText(wantTip) {
		t.Fatalf("expected passthrough tooltip %q to show after 700ms, texts=%v", wantTip, tt.Texts())
	}
	saveShot("qa-tooltip-stable.jpg")

	lockBefore, ok := tt.Find(m.DeskViewerLocked())
	if !ok {
		t.Fatalf("locked chip not found")
	}

	samples := []deskclient.ClientStats{
		{Route: "direct", RTTMs: 12, FPS: 120},
		{Route: "ts", RTTMs: 185, FPS: 35},
		{Route: "relay", RTTMs: 342, FPS: 24},
		{Route: "direct", RTTMs: 4, FPS: 60},
	}
	for i, s := range samples {
		dw.mu.Lock()
		dw.stats = s
		dw.mu.Unlock()
		dw.statsRev.Set(dw.statsRev.Peek() + 1)
		tt.Advance(100 * time.Millisecond)
		if !tt.HasText(wantTip) {
			t.Fatalf("tick %d (%+v): tooltip disappeared/flickered during statsRev refresh!", i, s)
		}
		lockNow, ok := tt.Find(m.DeskViewerLocked())
		if !ok {
			t.Fatalf("tick %d: locked chip disappeared", i)
		}
		if lockNow.X != lockBefore.X || lockNow.Y != lockBefore.Y {
			t.Fatalf("tick %d (%+v): locked chip shifted from (%.2f,%.2f) to (%.2f,%.2f)",
				i, s, lockBefore.X, lockBefore.Y, lockNow.X, lockNow.Y)
		}
	}

	// 2. 打开解锁 Popover，验证密码框可聚焦输入且右置状态胶囊跳变不造成位移
	if err := tt.Click(m.DeskViewerLocked()); err != nil {
		t.Fatalf("click locked chip: %v", err)
	}
	tt.Frame()
	if !dw.unlockOpenSig.Peek() {
		t.Fatalf("expected unlock popover to open on click")
	}
	tt.Type("abc123")
	tt.Frame()
	if got := dw.pwdSig.Peek(); got != "abc123" {
		t.Fatalf("unlock password input = %q, want %q", got, "abc123")
	}
	saveShot("qa-unlock-popover-with-right-pill.jpg")
	dw.unlockOpenSig.Set(false)
	dw.pwdSig.Set("")
	tt.Frame()

	// 3. 远端缺辅助功能（仅观看胶囊 + 菜单）与本机缺辅助功能（浮层 Toast + 打开本机设置按钮）
	dw.mu.Lock()
	dw.remoteLocked = false
	dw.remoteNoAccess = true
	dw.stats = deskclient.ClientStats{Route: "ts", RTTMs: 185, FPS: 58}
	dw.noticeText = m.DeskViewerPassthroughNeedPerm()
	dw.noticeLocalAccess = true
	dw.mu.Unlock()
	dw.rev.Set(dw.rev.Peek() + 1)
	dw.statsRev.Set(dw.statsRev.Peek() + 1)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()

	if !tt.HasText(m.DeskViewerViewOnlyBadge()) {
		t.Fatalf("expected view-only badge to render")
	}
	if !tt.HasText(m.DeskViewerOpenLocalSettings()) {
		t.Fatalf("expected floating local accessibility notice with Open Local Settings button")
	}
	if err := tt.Click(m.DeskViewerViewOnlyBadge()); err != nil {
		t.Fatalf("click view-only chip: %v", err)
	}
	tt.Frame()
	// 确认底部浮层提示条与顶部「仅观看」下拉菜单互不遮挡（Y 坐标完全分离）
	toastBtnRect, ok := tt.Find(m.DeskViewerOpenLocalSettings())
	if !ok {
		t.Fatalf("expected Open Local Settings button bounds")
	}
	menuItemRect, ok := tt.Find(m.DeskViewerOpenRemoteSettings("M2-Packer"))
	if !ok {
		t.Fatalf("expected view-only menu item bounds")
	}
	if toastBtnRect.Y < menuItemRect.Y+menuItemRect.H+100 {
		t.Fatalf("floating toast (y=%.1f) too close to top menu (bottom=%.1f)", toastBtnRect.Y, menuItemRect.Y+menuItemRect.H)
	}
	saveShot("qa-viewonly-and-local-notice.jpg")
	tt.CloseMenu()
	tt.Frame()

	// 4. 远端缺录屏权限引导卡片
	dw.mu.Lock()
	dw.state = deskViewerNeedScreenPerm
	dw.remoteNoAccess = false
	dw.noticeText = ""
	dw.noticeLocalAccess = false
	dw.mu.Unlock()
	dw.rev.Set(dw.rev.Peek() + 1)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()

	for _, want := range []string{
		m.DeskViewerNeedScreenTitle("M2-Packer"),
		m.DeskViewerOpenRemoteSettings("M2-Packer"),
		m.DeskViewerCheckAgain(),
	} {
		if !tt.HasText(want) {
			t.Fatalf("missing screen perm onboarding text %q, got=%v", want, tt.Texts())
		}
	}
}
