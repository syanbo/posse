package app

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/remote"
	"posse/internal/rpc"
)

func TestHostNavigationModuleOwners(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	a.workspaces = []workspace{{ID: "same-w", Path: "/local/project"}}
	b.workspaces = []workspace{{ID: "same-w", Path: "/remote/project"}, {ID: "chat-w", Kind: "main", Path: "/remote/chat"}}
	a.state.LastWorkspace, b.state.LastWorkspace = "same-w", "same-w"
	b.chatDir = "/remote/chat"
	for _, id := range []string{skillsBoardID} {
		t.Run(id, func(t *testing.T) {
			v.activate("remote")
			b.selected = "same-w"
			b.openBoard(id)
			if v.active.Load() != a || a.selected != id || v.target != b || b.selected != "same-w" {
				t.Fatal("device module changed workspace target or remote selection")
			}
			a.openBoard(historyBoardID)
			if v.active.Load() != b || b.selected != historyBoardID || a.selected != id {
				t.Fatal("history did not return to the selected host")
			}
			b.openBoard(id)
			a.openBoard(taskBoardID)
			if v.active.Load() != b || !b.sched.home || b.selected != taskBoardID || a.sched.home {
				t.Fatal("schedules changed the wrong host")
			}
			b.openBoard(id)
			a.openChat(appL(), false)
			if v.active.Load() != b || b.selected != "chat-w" {
				t.Fatal("chat did not return to the selected host")
			}
			b.openBoard(id)
			a.closeBoard()
			if v.active.Load() != b || b.selected != "same-w" || v.target != b {
				t.Fatal("closing local page did not restore remote workspace")
			}
		})
	}
	v.activate("remote")
	b.selected = "same-w"
	b.openMobile()
	if !a.settingsOpen() || a.settingsRoute() != settingsRouteMobile || v.active.Load() != b || v.target != b || b.selected != "same-w" {
		t.Fatal("openMobile did not open standalone settings without disturbing remote workspace")
	}
	v.activate(localHostID)
	a.openWorkspaces()
	if v.target != a || v.active.Load() != a || a.selected != "same-w" {
		t.Fatal("explicit local host selection retained remote return target")
	}
}

func TestHostNavigationDiscussionIdentity(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	a.refreshQueued.Store(true)
	a.projects = []project{{ID: "local-p", Name: "Local project"}}
	a.disc.sel = "same-discussion"
	a.disc.text, b.disc.text = "local draft", "remote draft"
	v.activate("remote")
	b.openDiscussion("same-discussion")
	if v.active.Load() != b || a.disc.text != "local draft" {
		t.Fatal("remote discussion ID opened a local resource")
	}
	a.openDiscussion("same-discussion")
	// 群聊现在作为本机工作区 Tab 打开，打开本机群聊会将目标主机一并切回本机，与左侧工作区侧栏保持一致
	if v.active.Load() != a || v.target != a || a.disc.text != "local draft" {
		t.Fatal("local discussion entry lost its owner or draft")
	}
	v.activate("remote")
	b.openNewDiscussion()
	if v.active.Load() != a || !a.disc.newOpen || a.disc.newProj != "Local project" || b.disc.newOpen {
		t.Fatal("new discussion used the remote project list")
	}
}

func TestHostNavigationClicks(t *testing.T) {
	k, a, b, _, _, _ := connectionFixture(t)
	v := k.views
	h := remoteTestHost("remote")
	h.Name = "Office Mac"
	writeHostMenuConfig(t, a, h)
	a.loadHostMenu()
	b.selected, b.state.LastWorkspace = "remote-w", "remote-w"
	b.workspaces = []workspace{{ID: "remote-w", Path: "/remote/project"}}
	a.selected, a.state.LastWorkspace = "local-w", "local-w"
	a.workspaces = []workspace{{ID: "local-w", Path: "/local/project"}}
	v.activate("remote")
	tt := newTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { v.active.Load().navigation() })
	}, 900, 560)
	settle(tt)
	if _, ok := tt.Find("手机（本机）"); ok {
		t.Fatal("mobile tile should not be rendered in global navigation")
	}
	if err := tt.Click("机器人（本机）"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !a.rolesWindowOpen() || v.active.Load() != b || v.target != b {
		t.Fatal("local bots window should open without stealing remote context")
	}
	if err := tt.Click("技能（本机）"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if v.active.Load() != a || v.target != b {
		t.Fatal("local navigation selected remote context")
	}
	// 点击左侧导航栏里的远端主机磁贴切回远端工作区（首次未连时发起连接，已连时直接切回不重拨）
	if err := tt.Click("Office Mac"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if b.connecting {
		awaitHostUpdate(t, b)
	}
	if v.active.Load() != b || b.selected != "remote-w" {
		t.Fatal("remote host tile did not restore remote workspace")
	}
	// 点击本机工作台磁贴固定切回本机工作区
	if err := tt.Click("工作台"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if v.active.Load() != a || v.target != a || a.selected != "local-w" {
		t.Fatal("local workspace tile did not switch back to local host")
	}
}

func TestHostNavigationLocalDevicePageRoundTrip(t *testing.T) {
	k, a, b, _, _, _ := connectionFixture(t)
	_, localBase := newHostControlFixture(t)
	a.c = localBase
	a.host = newHostSession(localHostID, "Posse")
	a.connectLocal(context.Background())
	if !a.host.snapshot().Controlled {
		t.Fatal("local initial connect did not take control")
	}
	h := remoteTestHost("remote")
	writeHostMenuConfig(t, a, h)
	a.loadHostMenu()

	// 连接远端并自动接管
	a.selectRemoteHost(h)
	awaitHostUpdate(t, b)
	if !b.host.snapshot().Connected || !b.host.snapshot().Controlled {
		t.Fatalf("remote did not connect with control: %+v", b.host.snapshot())
	}

	// 从远端进入本机技能页：本机应自动请求控制，不卡只读
	b.openBoard(skillsBoardID)
	a.connectLocal(context.Background())
	if !a.host.snapshot().Connected || !a.host.snapshot().Controlled {
		t.Fatalf("entering local settings left local read-only: %+v", a.host.snapshot())
	}

	// 从本机页切回远端任务页（保活宽限期内）：直接切回在线会话，不重新拨号。
	a.openBoard(taskBoardID)
	if k.views.active.Load() != b || b.connecting || !b.host.snapshot().Connected || !b.host.snapshot().Controlled {
		t.Fatalf("returning from local settings to remote task did not keep session live: active=%s connecting=%v snap=%+v", k.views.active.Load().viewID, b.connecting, b.host.snapshot())
	}

	// 若用户主动断开远端，再进本机页并切回任务页，不得擅自重连
	k.disconnect(h.ID)
	b.openBoard(skillsBoardID)
	a.openBoard(taskBoardID)
	if b.connecting || b.host.snapshot().Connected {
		t.Fatalf("manually disconnected remote unexpectedly reconnected: connecting=%v snap=%+v", b.connecting, b.host.snapshot())
	}

	// 从本机页停留超过空闲保活时间后经 showModuleReady 返回挂起的远端，动作回调须等重连完成后再以有效控制身份执行
	k.idleTTL = 30 * time.Millisecond
	a.selectRemoteHost(h)
	for i := 0; i < 4 && b.connecting; i++ {
		awaitHostUpdate(t, b)
	}
	b.openBoard(skillsBoardID)
	for range 80 {
		b.runPending()
		if !b.host.snapshot().Connected {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if b.host.snapshot().Connected {
		t.Fatal("suspended remote host did not expire before showModuleReady test")
	}
	var ran, writable bool
	a.showModuleReady(workspacesBoardID, func(target *app) {
		ran = true
		writable = target.request().canWrite()
	})
	if ran {
		t.Fatal("showModuleReady invoked callback before remote reconnect finished")
	}
	for i := 0; i < 4 && b.connecting; i++ {
		awaitHostUpdate(t, b)
	}
	if !ran || !writable {
		t.Fatalf("showModuleReady callback after reconnect: ran=%v writable=%v", ran, writable)
	}
	k.idleTTL = defaultRemoteIdleTTL

	// 离开远端进入本机页后若配置的目标地址变更，返回远端模块不得自动连向新地址
	b.openBoard(skillsBoardID)
	changed := h
	changed.Target = "new-target.example"
	writeHostMenuConfig(t, a, changed)
	a.loadHostMenu()
	a.openBoard(taskBoardID)
	if b.connecting || b.host.snapshot().Connected {
		t.Fatalf("changed host config unexpectedly auto-reconnected: connecting=%v snap=%+v", b.connecting, b.host.snapshot())
	}

	// 尚未连上的建连中状态切入本机页（原建连被取消），返回任务页不得自动重新拨号
	writeHostMenuConfig(t, a, h)
	a.loadHostMenu()
	blockDial := make(chan struct{})
	defer close(blockDial)
	oldDial := k.dial
	k.dial = func(ctx context.Context, host remote.Host, opts remote.Options) (hostTransport, error) {
		select {
		case <-ctx.Done():
			return hostTransport{}, ctx.Err()
		case <-blockDial:
			return oldDial(ctx, host, opts)
		}
	}
	a.selectRemoteHost(h)
	if !b.connecting {
		t.Fatal("expected remote host to be connecting")
	}
	b.openBoard(skillsBoardID)
	a.openBoard(taskBoardID)
	if b.connecting || b.host.snapshot().Connected {
		t.Fatalf("canceled dial unexpectedly auto-reconnected on module return: connecting=%v snap=%+v", b.connecting, b.host.snapshot())
	}
}

func TestHostNavigationNewMenu(t *testing.T) {
	for _, label := range []string{"新建工作区…", "连接手机…"} {
		t.Run(label, func(t *testing.T) {
			k, a, b, _, _, _ := connectionFixture(t)
			v := k.views
			h := remoteTestHost("remote")
			writeHostMenuConfig(t, a, h)
			a.loadHostMenu()
			b.projects = []project{{ID: "remote-p", Name: "Remote project"}}
			b.workspaces = []workspace{{ID: "remote-w", Project: "Remote project", Label: "Remote project/main"}}
			b.selected = "remote-w"
			a.selectRemoteHost(h)
			awaitHostUpdate(t, b)
			b.openBoard(skillsBoardID)
			tt := newTester(func() {
				ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { v.active.Load().navigation() })
			}, 900, 560)
			settle(tt)
			if err := tt.Click("新建"); err != nil {
				t.Fatal(err)
			}
			settle(tt)
			if _, ok := tt.Find("派发任务…"); ok {
				t.Fatal("dispatch task item must be removed from New menu")
			}
			if v.active.Load() != a {
				t.Fatal("collecting menu items switched host")
			}
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
			settle(tt)
			for i := 0; i < 4 && b.connecting; i++ {
				awaitHostUpdate(t, b)
				settle(tt)
			}
			switch label {
			case "新建工作区…":
				if v.active.Load() != b || !b.creating || b.newRequest.app != b || b.newProject != "Remote project" || a.creating {
					t.Fatal("workspace form used local host")
				}
			case "连接手机…":
				if !a.settingsOpen() || a.settingsRoute() != settingsRouteMobile || v.target != b {
					t.Fatal("phone form did not open settings mobile route or changed workspace target")
				}
			}
		})
	}
}

func TestHostNavigationChatContextMenu(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	b.loaded = true
	b.chatDir = "/remote/chat"
	v.activate("remote")
	b.selected = "remote-w"
	b.workspaces = []workspace{{ID: "remote-w", Project: "Remote app", Kind: "main", Path: "/remote/app"}}
	b.projects = []project{{ID: "p1", Name: "Remote app", Path: "/remote/app"}}
	b.indexWorkspaces()

	// 1. 只读查看模式且远端尚未建过草稿工作区：侧栏顶部不渲染空的草稿入口
	ttViewer := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { b.sidebar() })
	}, 320, 560)
	settle(ttViewer)
	if _, ok := ttViewer.Find("草稿"); ok {
		t.Fatal("viewer rendered empty remote Drafts entry before creation")
	}

	// 2. 远端已有草稿工作区时：侧栏顶部渲染「草稿」，右键可执行远端草稿菜单操作且不混入普通项目项
	b.c.Desktop = &rpc.DesktopIdentity{}
	b.host.current = hostSnapshot{HostID: "remote", Client: b.c, Connected: true, Controlled: true}
	b.daemon.Agents = []string{"claude"}
	b.projects = append(b.projects, project{ID: "p-chat", Name: "Remote chat", Path: b.chatDir})
	b.workspaces = append(b.workspaces, workspace{ID: "chat-w", ProjectID: "p-chat", Project: "Remote chat", Kind: "main", Path: b.chatDir})
	b.indexWorkspaces()
	tt := newTester(v.build, 1000, 640)
	settle(tt)
	if err := tt.RightClick("草稿"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	for _, unwanted := range []string{"在此项目新建工作区…", "移除项目…", "在访达中打开", "更换图标…"} {
		if tt.HasText(unwanted) {
			t.Fatalf("remote drafts menu should not contain %q", unwanted)
		}
	}
	if err := tt.Click("草稿默认模型"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if v.active.Load() != b || b.chatPicker == nil || b.chatPicker.request.app != b || b.chatPicker.workspace != "chat-w" || a.chatPicker != nil {
		t.Fatal("drafts menu opened a hidden or local picker")
	}
}

func TestPreviewHostNavigation(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprint(dark), func(t *testing.T) {
			a, b := previewApp(t), previewApp(t)
			offlineClient(t, a)
			offlineClient(t, b)
			a.home, b.home = "", ""
			previewDiscussion(a)
			a.disc.panel = false
			b.selected, b.state.LastWorkspace = "w9", "w9"
			b.projects[0].Name = "Remote machine"
			a.hostMenu.hosts = []remote.Host{{ID: "remote", Name: "Office Mac", Target: "office"}}
			v := newHostViews(a)
			v.add("remote", b)
			v.activate("remote")
			tt := newTester(v.build, 1200, 760)
			tt.SetDark(dark)
			settle(tt)
			savePNG(t, tt, fmt.Sprintf("host-navigation-remote-%t.png", dark))
			if err := tt.Click("讨论（本机）"); err != nil {
				t.Fatal(err)
			}
			settle(tt)
			if v.active.Load() != a || !tt.HasText("重做登录流程") {
				t.Fatal("local discussion did not render")
			}
			savePNG(t, tt, fmt.Sprintf("host-navigation-discussions-%t.png", dark))
			if err := tt.Click("Office Mac"); err != nil {
				t.Fatal(err)
			}
			settle(tt)
			if v.active.Load() != b || !tt.HasText("Remote machine") || b.selected != "w9" {
				t.Fatal("remote workspace did not return")
			}
		})
	}
}
