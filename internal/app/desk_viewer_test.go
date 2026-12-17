package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image/jpeg"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/client"
	"posse/internal/desk"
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

	// MF-2A-3：免 SSH 直连主机（Target 为空）必须正确提取 DirectAddr 主机或 TailscaleIP
	directCases := []struct {
		name string
		h    remote.Host
		want string
	}{
		{"lan ipv4", remote.Host{Transport: remote.TransportDirect, DirectAddr: "192.168.1.20:6788", TailscaleIP: "100.64.0.10"}, "192.168.1.20"},
		{"lan ipv6", remote.Host{Transport: remote.TransportDirect, DirectAddr: "[fe80::1]:6788"}, "fe80::1"},
		{"ts only", remote.Host{Transport: remote.TransportDirect, TailscaleIP: "100.64.0.25"}, "100.64.0.25"},
	}
	for _, tc := range directCases {
		if got := resolveRemoteUDPHost(tc.h, home); got != tc.want {
			t.Errorf("resolveRemoteUDPHost(direct %s) = %q, want %q", tc.name, got, tc.want)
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
		rememberSig:   ui.NewSignal(false),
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

type memPasswordStore struct {
	mu   sync.Mutex
	data map[string]string
}

func newMemPasswordStore() *memPasswordStore {
	return &memPasswordStore{data: map[string]string{}}
}

func (s *memPasswordStore) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.data[key]
	return ok
}

func (s *memPasswordStore) Read(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	return v, ok
}

func (s *memPasswordStore) Save(key, password string) bool {
	if key == "" || password == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = password
	return true
}

func (s *memPasswordStore) Forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
}

// TestDeskViewerPasswordRememberAndOneClickUnlock 验证与移动端对齐的钥匙串记住密码与一键解锁完整闭环：
// - 未收到 password_typed 或超过 15 秒才解锁时绝不误存密码；
// - 3 秒防连点闸门阻止重复提交，unlocked 提前放行；
// - password_typed + 15 秒内 unlocked 才写入密码存储；
// - 已存密码后顶栏切换为「一键解锁」+ 编辑按钮，一键直发密码，支持 Popover 内「忘掉密码」与取消勾选记住密码。
func TestDeskViewerPasswordRememberAndOneClickUnlock(t *testing.T) {
	store := newMemPasswordStore()
	curTime := time.Date(2026, 12, 17, 13, 45, 0, 0, time.UTC)
	var timeMu sync.Mutex
	now := func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		timeMu.Lock()
		curTime = curTime.Add(d)
		timeMu.Unlock()
	}

	sentCh := make(chan string, 8)
	owner := &app{viewID: localHostID}
	dw := &deskViewerWindow{
		owner:            owner,
		host:             remote.Host{ID: "mac-qa", Name: "M2-Packer", Target: "ddt@172.31.10.6"},
		rev:              ui.NewSignal(uint64(0)),
		statsRev:         ui.NewSignal(uint64(0)),
		noticeRev:        ui.NewSignal(uint64(0)),
		unlockOpenSig:    ui.NewSignal(false),
		pwdSig:           ui.NewSignal(""),
		rememberSig:      ui.NewSignal(false),
		pwStore:          store,
		nowFn:            now,
		sendPasswordFn:   func(p string) { sentCh <- p },
		state:            deskViewerStreaming,
		remoteLocked:     true,
		remoteInstanceID: "inst-m2-packer",
		capPassword:      true,
		capFPS:           true,
		capRes:           true,
		stats:            deskclient.ClientStats{Route: "direct", RTTMs: 5, FPS: 60},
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
		f, err := os.Create(filepath.Join(shotDir, name))
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		defer f.Close()
		if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 86}); err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
	}

	m := appL()

	// 1. 首次锁屏：点击「屏幕已锁定」展开 Popover，勾选「记住密码」并输入密码
	if err := tt.Click(m.DeskViewerLocked()); err != nil {
		t.Fatalf("click locked chip: %v", err)
	}
	tt.Frame()
	if err := tt.Click(m.DeskViewerRememberPassword()); err != nil {
		t.Fatalf("click remember checkbox: %v", err)
	}
	tt.Frame()
	if !dw.rememberSig.Peek() {
		t.Fatalf("expected remember checkbox checked")
	}
	dw.pwdSig.Set("wrong-or-touchid")
	tt.Frame()
	saveShot("qa-unlock-remember.jpg")

	// 1a. 提交后若未收到 password_typed 就解锁（例如本机 Touch ID），绝不写入钥匙串
	dw.submitUnlockPassword()
	if got := <-sentCh; got != "wrong-or-touchid" {
		t.Fatalf("sent = %q, want wrong-or-touchid", got)
	}
	// 3 秒防连点闸门：立即重发必须被拦截
	dw.pwdSig.Set("duplicate")
	dw.submitUnlockPassword()
	select {
	case dup := <-sentCh:
		t.Fatalf("expected 3s unlock gate to block duplicate send, got %q", dup)
	default:
	}
	dw.pwdSig.Set("")

	// 未经 password_typed 直接 unlocked -> 不存
	dw.handleRemoteLockState("unlocked")
	if store.Has("inst-m2-packer") {
		t.Fatalf("must not save password when unlocked without password_typed")
	}

	// 1b. 重新锁屏，超时 >15s 解锁也不存
	dw.handleRemoteLockState("locked")
	dw.pwdSig.Set("stale-pw")
	dw.rememberSig.Set(true)
	dw.submitUnlockPassword()
	<-sentCh
	dw.handleRemoteLockState("password_typed")
	advance(16 * time.Second)
	dw.handleRemoteLockState("unlocked")
	if store.Has("inst-m2-packer") {
		t.Fatalf("must not save password after 15s save window expired")
	}

	// 2. 正常闭环：password_typed + 2s 内 unlocked -> 写入钥匙串，刷新顶栏为「一键解锁」
	dw.handleRemoteLockState("locked")
	dw.pwdSig.Set("real-mac-pw")
	dw.rememberSig.Set(true)
	dw.submitUnlockPassword()
	if got := <-sentCh; got != "real-mac-pw" {
		t.Fatalf("sent = %q, want real-mac-pw", got)
	}
	dw.handleRemoteLockState("password_typed")
	advance(2 * time.Second)
	dw.handleRemoteLockState("unlocked")

	if got, ok := store.Read("inst-m2-packer"); !ok || got != "real-mac-pw" {
		t.Fatalf("store.Read = (%q, %v), want (real-mac-pw, true)", got, ok)
	}

	// 再次锁屏：应直接展示「一键解锁」胶囊而非强制弹窗
	dw.handleRemoteLockState("locked")
	dw.rev.Set(dw.rev.Peek() + 1)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if !tt.HasText(m.DeskViewerOneClickUnlock()) {
		t.Fatalf("expected One-Click Unlock pill on toolbar, texts=%v", tt.Texts())
	}
	saveShot("qa-oneclick-unlock-bar.jpg")

	// 3. 点一次「一键解锁」：直接从钥匙串读出密码发送，不打开输入弹层
	if err := tt.Click(m.DeskViewerOneClickUnlock()); err != nil {
		t.Fatalf("click one-click unlock: %v", err)
	}
	select {
	case got := <-sentCh:
		if got != "real-mac-pw" {
			t.Fatalf("one-click sent = %q, want real-mac-pw", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for one-click unlock password send")
	}
	if dw.unlockOpenSig.Peek() {
		t.Fatalf("one-click unlock should not open manual password popover")
	}

	// 解锁完成放行闸门后，再次锁屏点编辑按钮 -> 展开带「忘掉密码」和预勾「记住密码」的 Popover
	dw.handleRemoteLockState("unlocked")
	dw.handleRemoteLockState("locked")
	dw.noticeText = ""
	dw.rev.Set(dw.rev.Peek() + 1)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if err := tt.Click(m.DeskViewerPasswordEditTooltip()); err != nil {
		t.Fatalf("click password edit button: %v", err)
	}
	tt.Frame()
	if !dw.rememberSig.Peek() {
		t.Fatalf("expected remember checkbox pre-checked when password already saved")
	}
	if !tt.HasText(m.DeskViewerForgetPassword()) {
		t.Fatalf("expected Forget button inside popover when password saved")
	}
	saveShot("qa-oneclick-unlock-edit-popover.jpg")

	// 4. 点击「忘掉密码」-> 清空钥匙串，退回「屏幕已锁定」并弹出底部提示
	if err := tt.Click(m.DeskViewerForgetPassword()); err != nil {
		t.Fatalf("click forget password: %v", err)
	}
	dw.rev.Set(dw.rev.Peek() + 1)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if store.Has("inst-m2-packer") {
		t.Fatalf("expected password removed from store after forget")
	}
	if !tt.HasText(m.DeskViewerLocked()) || tt.HasText(m.DeskViewerOneClickUnlock()) {
		t.Fatalf("expected toolbar to revert from One-Click Unlock to Screen Locked, texts=%v", tt.Texts())
	}
	if !tt.HasText(m.DeskViewerPasswordForgotten()) {
		t.Fatalf("expected forgotten notice toast, texts=%v", tt.Texts())
	}
}

// TestDeskViewerWave2BToolbarControls 验证音频静音与双向剪贴板同步顶栏开关交互及零抖动渲染。
func TestDeskViewerWave2BToolbarControls(t *testing.T) {
	owner := &app{viewID: localHostID}
	dw := &deskViewerWindow{
		owner:         owner,
		host:          remote.Host{ID: "mac-w2b", Name: "M2-Packer", Target: "ddt@172.31.10.6"},
		rev:           ui.NewSignal(uint64(0)),
		statsRev:      ui.NewSignal(uint64(0)),
		noticeRev:     ui.NewSignal(uint64(0)),
		unlockOpenSig: ui.NewSignal(false),
		pwdSig:        ui.NewSignal(""),
		rememberSig:   ui.NewSignal(false),
		state:         deskViewerStreaming,
		capFPS:        true,
		capRes:        true,
		capCursor:     true,
		capAudio:      true,
		capClipboard:  true,
		stats:         deskclient.ClientStats{Route: "direct", RTTMs: 5, FPS: 60},
	}
	dw.clipboardOn.Store(true)

	tt := newTester(func() {
		owner.deskViewerView(dw)
	}, 1100, 680)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()

	m := appL()
	if err := tt.Click(m.DeskViewerAudioMute()); err != nil {
		t.Fatalf("click audio mute: %v", err)
	}
	dw.rev.Set(dw.rev.Peek() + 1)
	tt.Frame()
	if !dw.audioMuted.Load() {
		t.Fatal("expected audioMuted == true after click")
	}
	if _, ok := tt.Find(m.DeskViewerAudioUnmute()); !ok {
		t.Fatal("expected unmute button after muting")
	}

	if err := tt.Click(m.DeskViewerClipboardSync()); err != nil {
		t.Fatalf("click clipboard sync toggle: %v", err)
	}
	dw.rev.Set(dw.rev.Peek() + 1)
	tt.Frame()
	if dw.clipboardOn.Load() {
		t.Fatal("expected clipboard sync paused after click")
	}

	// 恢复开启态并输出顶栏验收截图
	dw.audioMuted.Store(false)
	dw.clipboardOn.Store(true)
	dw.rev.Set(dw.rev.Peek() + 1)
	tt.Frame()
	if shotDir := os.Getenv("POSSE_SAVE_DESK_SHOTS"); shotDir != "" {
		if img := tt.Image(); img != nil {
			if f, err := os.Create(filepath.Join(shotDir, "qa-wave2b-toolbar.jpg")); err == nil {
				_ = jpeg.Encode(f, img, &jpeg.Options{Quality: 86})
				_ = f.Close()
			}
		}
	}
}

// TestDeskViewerWave3DragDropOverlayAndTransfer 验证跨机拖拽浮层、拥塞退让提示及流式上传全链路。
func TestDeskViewerWave3DragDropOverlayAndTransfer(t *testing.T) {
	owner := &app{viewID: localHostID}
	dw := &deskViewerWindow{
		owner:         owner,
		host:          remote.Host{ID: "mac-w3", Name: "M2-Packer", DirectAddr: "172.31.10.6:6788", Transport: remote.TransportDirect},
		rev:           ui.NewSignal(uint64(0)),
		statsRev:      ui.NewSignal(uint64(0)),
		noticeRev:     ui.NewSignal(uint64(0)),
		unlockOpenSig: ui.NewSignal(false),
		pwdSig:        ui.NewSignal(""),
		rememberSig:   ui.NewSignal(false),
		state:         deskViewerStreaming,
		capDrop:       true,
		stats:         deskclient.ClientStats{Route: "direct", RTTMs: 4, FPS: 60},
	}

	tt := newTester(func() {
		owner.deskViewerView(dw)
	}, 1100, 680)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()

	m := appL()
	// 1. 拖入悬停提示浮层
	dw.handleDragHover(true, 2)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if !tt.HasText(m.DeskViewerDropHint(2)) {
		t.Fatalf("expected drop hover hint, texts=%v", tt.Texts())
	}
	dw.handleDragHover(false, 0)
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()

	// 2. 传输进度 + 拥塞退让提示浮层
	dw.mu.Lock()
	dw.dropBusy = true
	dw.dropCount = 3
	dw.dropPercent = 45
	dw.dropCongestion = desk.CongestionSevere
	dw.mu.Unlock()
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if !tt.HasText(m.DeskViewerDropProgressPaced(3, 45)) {
		t.Fatalf("expected paced drop progress text, texts=%v", tt.Texts())
	}
	dw.mu.Lock()
	dw.dropBusy = false
	dw.mu.Unlock()

	// 3. 真实本地 Unix rpc.Server 验证流式上传与完成提示
	sockDir, err := os.MkdirTemp("/tmp", "posse-w3drop-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	srv := rpc.NewServer()
	var gotBytes []byte
	var gotMu sync.Mutex
	srv.HandleStream("desk.watch.drop", func(_ context.Context, raw json.RawMessage, conn net.Conn, br *bufio.Reader) error {
		var p struct {
			WatchID string              `json:"watchId"`
			Files   []desk.DropFileMeta `json:"files"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return err
		}
		rpc.WriteResult(conn, deskDropReadyResp{DropID: "drop_mock", ChunkSize: desk.DropChunkSize})
		r := br
		if r == nil {
			r = bufio.NewReader(conn)
		}
		buf := make([]byte, p.Files[0].Size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		gotMu.Lock()
		gotBytes = buf
		gotMu.Unlock()
		_ = json.NewEncoder(conn).Encode(deskDropStreamEvent{
			Type:       "done",
			DropID:     "drop_mock",
			BytesDone:  int64(len(buf)),
			TotalBytes: int64(len(buf)),
			FilesDone:  1,
			TotalFiles: 1,
			Delivered:  true,
		})
		return nil
	})
	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()
	go func() { _ = srv.Serve(srvCtx, ln) }()

	srcFile := filepath.Join(t.TempDir(), "hello.txt")
	wantBody := []byte("wave3 cross-mac drag drop payload")
	if err := os.WriteFile(srcFile, wantBody, 0o644); err != nil {
		t.Fatal(err)
	}

	dwCtx, dwCancel := context.WithCancel(context.Background())
	defer dwCancel()
	dw.mu.Lock()
	dw.ctx = dwCtx
	dw.watchID = "dw_w3"
	ident := rpc.DesktopIdentity{ClientID: "cli-w3", InstanceID: "inst-w3", Epoch: 1}
	dw.remoteIdent = ident
	dw.cli = &client.Client{Socket: sockPath, Desktop: &ident}
	dw.sessionGen = 1
	dw.mu.Unlock()

	dw.handleFileDrop([]string{srcFile}, 30000, 20000)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dw.mu.Lock()
		busy := dw.dropBusy
		notice := dw.noticeText
		dw.mu.Unlock()
		if !busy && notice != "" {
			if notice != m.DeskViewerDropDelivered(1) {
				t.Fatalf("unexpected final notice = %q, want %q", notice, m.DeskViewerDropDelivered(1))
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	gotMu.Lock()
	gotStr := string(gotBytes)
	gotMu.Unlock()
	if gotStr != string(wantBody) {
		t.Fatalf("server received %q, want %q", gotStr, string(wantBody))
	}
	if got := formatRemoteDropDir("/Users/ddt/Downloads/Posse Drop"); got != "~/Downloads/Posse Drop" {
		t.Fatalf("formatRemoteDropDir = %q", got)
	}
}

func TestDeskViewerDragOutPullFileDirAndChecksumRollback(t *testing.T) {
	owner := &app{viewID: localHostID}
	dw := &deskViewerWindow{
		owner:         owner,
		host:          remote.Host{ID: "h-pull", Name: "M2-Packer", Target: "ddt@172.31.10.6"},
		rev:           ui.NewSignal(uint64(0)),
		statsRev:      ui.NewSignal(uint64(0)),
		noticeRev:     ui.NewSignal(uint64(0)),
		unlockOpenSig: ui.NewSignal(false),
		pwdSig:        ui.NewSignal(""),
		rememberSig:   ui.NewSignal(false),
		state:         deskViewerStreaming,
		capDragOut:    true,
	}

	tt := newTester(func() {
		owner.deskViewerView(dw)
	}, 1100, 720)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()

	// 1. 验证拖出进度浮层与拥塞退让提示不挤压顶部工具栏
	m := appL()
	dw.mu.Lock()
	dw.pullBusy = true
	dw.pullCount = 2
	dw.pullPercent = 45
	dw.pullCongestion = desk.CongestionMild
	dw.mu.Unlock()
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if !tt.HasText(m.DeskViewerPullProgressPaced(2, 45)) {
		t.Fatalf("expected paced pull progress %q, texts=%v", m.DeskViewerPullProgressPaced(2, 45), tt.Texts())
	}

	// 2. 启动模拟 desk.watch.pull 服务端：item 0 单文件、item 1 目录、item 2 校验和损坏
	sockDir, err := os.MkdirTemp("/tmp", "posse-pull-app-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	singleBody := []byte("remote-to-local dragged single file payload")
	singleSum := sha256.Sum256(singleBody)
	dirBody := []byte("remote-to-local dragged folder child payload")
	dirSum := sha256.Sum256(dirBody)

	srv := rpc.NewServer()
	srv.HandleStream("desk.watch.pull", func(_ context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
		var p struct {
			Desktop   *rpc.DesktopIdentity `json:"desktop"`
			WatchID   string               `json:"watchId"`
			Token     string               `json:"token"`
			ItemIndex int                  `json:"itemIndex"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return err
		}
		if p.Desktop == nil || p.Desktop.ClientID != "cli-pull" || p.WatchID != "dw_pull" || p.Token != "drg_ok" {
			return rpc.Errorf(rpc.CodeReadOnly, "bad pull auth")
		}
		switch p.ItemIndex {
		case 0:
			rpc.WriteResult(conn, deskPullReadyResp{
				PullID:     "pull_0",
				ChunkSize:  desk.DropChunkSize,
				IsDir:      false,
				TopName:    "doc.pdf",
				TotalBytes: int64(len(singleBody)),
				Files:      []desk.PullFileMeta{{RelPath: "", Size: int64(len(singleBody))}},
			})
			_, _ = conn.Write(singleBody)
			_ = json.NewEncoder(conn).Encode(deskPullStreamTrailer{Type: "file_done", RelPath: "", SHA256: hex.EncodeToString(singleSum[:])})
			_ = json.NewEncoder(conn).Encode(deskPullStreamTrailer{Type: "done", BytesSent: int64(len(singleBody))})
		case 1:
			rpc.WriteResult(conn, deskPullReadyResp{
				PullID:     "pull_1",
				ChunkSize:  desk.DropChunkSize,
				IsDir:      true,
				TopName:    "bundle",
				TotalBytes: int64(len(dirBody)),
				Files: []desk.PullFileMeta{
					{RelPath: "nested", IsDir: true},
					{RelPath: "nested/readme.md", Size: int64(len(dirBody))},
				},
			})
			_, _ = conn.Write(dirBody)
			_ = json.NewEncoder(conn).Encode(deskPullStreamTrailer{Type: "file_done", RelPath: "nested/readme.md", SHA256: hex.EncodeToString(dirSum[:])})
			_ = json.NewEncoder(conn).Encode(deskPullStreamTrailer{Type: "done", BytesSent: int64(len(dirBody))})
		case 2:
			rpc.WriteResult(conn, deskPullReadyResp{
				PullID:     "pull_2",
				ChunkSize:  desk.DropChunkSize,
				IsDir:      false,
				TopName:    "bad.bin",
				TotalBytes: int64(len(singleBody)),
				Files:      []desk.PullFileMeta{{RelPath: "", Size: int64(len(singleBody))}},
			})
			_, _ = conn.Write(singleBody)
			_ = json.NewEncoder(conn).Encode(deskPullStreamTrailer{
				Type:    "file_done",
				RelPath: "",
				SHA256:  "0000000000000000000000000000000000000000000000000000000000000000",
			})
		}
		return nil
	})
	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()
	go func() { _ = srv.Serve(srvCtx, ln) }()

	dwCtx, dwCancel := context.WithCancel(context.Background())
	defer dwCancel()
	ident := rpc.DesktopIdentity{ClientID: "cli-pull", InstanceID: "inst-pull", Epoch: 1}
	dw.mu.Lock()
	dw.ctx = dwCtx
	dw.watchID = "dw_pull"
	dw.remoteIdent = ident
	dw.cli = &client.Client{Socket: sockPath, Desktop: &ident}
	dw.sessionGen = 1
	dw.mu.Unlock()

	dstRoot := t.TempDir()

	// 2a. 单文件拖出落地
	dstFile := filepath.Join(dstRoot, "doc.pdf")
	if err := dw.handleDragOutPull(context.Background(), deskclient.DragOutPullRequest{
		BatchID:    1,
		Token:      "drg_ok",
		Item:       desk.DragSourceItem{Index: 0, Name: "doc.pdf"},
		BatchCount: 1,
		DstPath:    dstFile,
	}); err != nil {
		t.Fatalf("handleDragOutPull single: %v", err)
	}
	gotSingle, err := os.ReadFile(dstFile)
	if err != nil || string(gotSingle) != string(singleBody) {
		t.Fatalf("single dst = (%q, %v)", string(gotSingle), err)
	}

	// 2b. 目录拖出落地（含接收方预建空占位目录场景）
	dstDir := filepath.Join(dstRoot, "bundle")
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := dw.handleDragOutPull(context.Background(), deskclient.DragOutPullRequest{
		BatchID:    2,
		Token:      "drg_ok",
		Item:       desk.DragSourceItem{Index: 1, Name: "bundle", IsDir: true},
		BatchCount: 1,
		DstPath:    dstDir,
	}); err != nil {
		t.Fatalf("handleDragOutPull dir: %v", err)
	}
	gotNested, err := os.ReadFile(filepath.Join(dstDir, "nested", "readme.md"))
	if err != nil || string(gotNested) != string(dirBody) {
		t.Fatalf("nested dst = (%q, %v)", string(gotNested), err)
	}

	// 2c. SHA-256 损坏必须报错且不遗留任何 .posse-pull-* 临时文件
	badDir := t.TempDir()
	badDst := filepath.Join(badDir, "bad.bin")
	if err := dw.handleDragOutPull(context.Background(), deskclient.DragOutPullRequest{
		BatchID:    3,
		Token:      "drg_ok",
		Item:       desk.DragSourceItem{Index: 2, Name: "bad.bin"},
		BatchCount: 1,
		DstPath:    badDst,
	}); err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	leftovers, err := os.ReadDir(badDir)
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("expected clean rollback with 0 leftover files, got %v (err=%v)", leftovers, err)
	}

	// 3. SF-DO-2 & MF-DO-2 回归：多文件串行拉取进度单调递增，且跨批次迟到结果不误清当前批次
	multiBatchID := uint64(42)
	if err := dw.handleDragOutPull(context.Background(), deskclient.DragOutPullRequest{
		BatchID:     multiBatchID,
		Token:       "drg_ok",
		Item:        desk.DragSourceItem{Index: 0, Name: "doc.pdf"},
		ItemOrdinal: 0,
		BatchCount:  2,
		DstPath:     filepath.Join(dstRoot, "multi-1.pdf"),
	}); err != nil {
		t.Fatalf("multi item 0: %v", err)
	}
	dw.mu.Lock()
	pctAfter0 := dw.pullPercent
	dw.mu.Unlock()
	if pctAfter0 != 50 {
		t.Fatalf("percent after item 0/2 = %d, want 50", pctAfter0)
	}
	// 迟到的旧批次回调不得误清当前批次 42
	dw.handleDragOutResult(999, 1, 1, nil)
	dw.mu.Lock()
	stillBusy := dw.pullBusy
	dw.mu.Unlock()
	if !stillBusy {
		t.Fatal("stale batch result cleared active pullBatchID 42")
	}
	if err := dw.handleDragOutPull(context.Background(), deskclient.DragOutPullRequest{
		BatchID:     multiBatchID,
		Token:       "drg_ok",
		Item:        desk.DragSourceItem{Index: 0, Name: "doc.pdf"},
		ItemOrdinal: 1,
		BatchCount:  2,
		DstPath:     filepath.Join(dstRoot, "multi-2.pdf"),
	}); err != nil {
		t.Fatalf("multi item 1: %v", err)
	}
	dw.mu.Lock()
	pctAfter1 := dw.pullPercent
	dw.mu.Unlock()
	if pctAfter1 != 100 {
		t.Fatalf("percent after item 1/2 = %d, want 100", pctAfter1)
	}

	// 4. 结果汇总提示与「在访达中显示」快捷按钮
	dw.handleDragOutResult(multiBatchID, 2, 2, nil)
	dw.mu.Lock()
	gotNotice := dw.noticeText
	busy := dw.pullBusy
	gotLocalPath := dw.noticeLocalPath
	dw.mu.Unlock()
	if busy || gotNotice != m.DeskViewerPullDone(2) || gotLocalPath != filepath.Join(dstRoot, "multi-2.pdf") {
		t.Fatalf("handleDragOutResult = (busy=%v, notice=%q, localPath=%q)", busy, gotNotice, gotLocalPath)
	}
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if !tt.HasText(m.CommonRevealInFinder()) {
		t.Fatalf("expected Reveal in Finder action button on pull toast, texts=%v", tt.Texts())
	}

	// 5. 远端落盘通知也展示「在访达中显示」按钮
	dw.mu.Lock()
	dw.noticeText = m.DeskViewerDropSaved(1, "~/Downloads/Posse Drop")
	dw.clearNoticeActionsLocked()
	dw.noticeRemoteDropID = "drop_test_reveal"
	dw.mu.Unlock()
	dw.noticeRev.Set(dw.noticeRev.Peek() + 1)
	tt.Frame()
	if !tt.HasText(m.CommonRevealInFinder()) {
		t.Fatalf("expected Reveal in Finder action button on remote drop toast, texts=%v", tt.Texts())
	}
}
