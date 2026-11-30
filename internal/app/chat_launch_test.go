package app

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func TestChatDefaultLaunch(t *testing.T) {
	type launch struct {
		Workspace string `json:"workspace"`
		Agent     string `json:"agent"`
		Model     string `json:"model"`
	}
	started := make(chan launch, 8)
	a := previewApp(t)
	a.home = t.TempDir()
	a.c = startLaunchTestServer(t, func(method string, raw json.RawMessage) (any, error) {
		if method == "terminal.create" {
			var p launch
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			started <- p
			return map[string]string{"id": "t-new"}, nil
		}
		return struct{}{}, nil
	})
	w := &a.workspaces[0]
	a.chatDir = w.Path
	*a.sectionsOpen["p3"] = false // 收起下方无标题的 Claude 会话行，避免 tt.Click("Claude") 先命中背景侧栏行
	a.daemon.Agents = []string{"claude", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog(), "antigravity": {Agent: "antigravity"}}
	a.state.AgentLaunch = map[string]agentLaunchPref{"claude": {Model: "claude-opus-5-5"}}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	plus := a.withKey("新草稿", "newChat")
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		settle(tt)
	}
	wantLaunch := func(ag, model string) {
		t.Helper()
		until(t, tt, "terminal.create", func() bool { return len(started) > 0 })
		if got := <-started; got != (launch{Workspace: w.ID, Agent: ag, Model: model}) {
			t.Fatalf("terminal.create = %+v, want agent %q, model %q", got, ag, model)
		}
	}
	openMenu := func() {
		t.Helper()
		if err := tt.RightClick(plus); err != nil {
			t.Fatal(err)
		}
		settle(tt)
	}

	click(plus)
	click("Claude")
	model, ok := tt.Find("Sonnet 5.5")
	if !ok {
		t.Fatal("missing model in the right panel")
	}
	click("Sonnet 5.5")
	if got, ok := tt.Find("Sonnet 5.5"); !ok || got.X != model.X {
		t.Fatalf("draft model appeared in the left menu or shifted the model panel: before=%+v after=%+v", model, got)
	}
	if a.state.ChatLaunch.Agent != "" || len(started) != 0 {
		t.Fatal("draft applied before confirmation")
	}
	click("设为默认并启动")
	wantLaunch("claude", "claude-sonnet-5-5")
	until(t, tt, "saved chat default", func() bool {
		return loadUIState(a.home).ChatLaunch.Model == "claude-sonnet-5-5"
	})
	a.state.ChatLaunch = loadUIState(a.home).ChatLaunch
	click(plus)
	wantLaunch("claude", "claude-sonnet-5-5")
	openMenu()
	click("启动 Claude")
	wantLaunch("claude", "claude-opus-5-5")

	openMenu()
	click("草稿默认模型")
	click("Antigravity")
	click("保存")
	if a.state.ChatLaunch.Agent != "antigravity" || !a.state.ChatLaunch.isEmpty() || len(started) != 0 {
		t.Fatalf("editing the default started a session or saved the wrong value: %+v", a.state.ChatLaunch)
	}
	a.state.SidebarHidden = true
	a.openSettings()
	settle(tt)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	wantLaunch("antigravity", "")

	a.disabled = []string{"antigravity"}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	settle(tt)
	if a.chatPicker == nil || len(started) != 0 {
		t.Fatal("shortcut with unavailable default did not show the menu with the sidebar hidden")
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	settle(tt)
	if !tt.HasText("设为默认并启动") || len(started) != 0 {
		t.Fatal("keyboard selection did not open the model panel")
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if a.chatPicker == nil || tt.HasText("设为默认并启动") {
		t.Fatal("first Escape did not close only the model panel")
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if a.chatPicker != nil || a.state.ChatLaunch.Agent != "antigravity" {
		t.Fatalf("after Escape: picker=%t, default=%+v", a.chatPicker != nil, a.state.ChatLaunch)
	}
}

func TestPreviewChatDefaults(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	a := previewApp(t)
	offlineClient(t, a)
	a.chatDir = a.workspaces[0].Path
	*a.sectionsOpen["p3"] = false
	a.daemon.Agents = []string{"claude", "codex", "cursor", "grok", "antigravity", "zcode"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	if err := tt.Click(a.withKey("新草稿", "newChat")); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	if err := tt.Click("Claude"); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	savePNG(t, tt, "chat-default-model-dark.png")
	a.openSettings()
	settleMenu(tt)
	savePNG(t, tt, "settings-order-dark.png")
}

func TestChatMultiWorkspacePickerAndRunningFilterClear(t *testing.T) {
	// 1. 草稿项目下有多个工作区时，按 ⇧⌘N 仍能通过顶栏锚点弹出默认模型选择器。
	a := previewApp(t)
	offlineClient(t, a)
	w := a.workspaces[1] // p2: /Users/x/Chat
	a.chatDir = w.Path
	a.workspaces = append(a.workspaces, workspace{
		ID: "w2-extra", ProjectID: w.ProjectID, Name: "feat-extra", Kind: "worktree", Project: w.Project, Label: "Chat/feat-extra", Path: "/Users/x/Chat-extra",
	})
	a.indexWorkspaces()
	a.daemon.Agents = []string{"claude", "codex"}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	if a.scratchPinned() {
		t.Fatal("multi-workspace drafts project should not be pinned at top")
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	settle(tt)
	if a.chatPicker == nil || !tt.HasText("Codex") {
		t.Fatalf("multi-workspace drafts shortcut did not render picker: picker=%v", a.chatPicker != nil)
	}

	// 2. 开启「只看运行中」后移除全部项目，筛选按钮仍保留以切回项目视图并恢复草稿入口。
	b := previewApp(t)
	offlineClient(t, b)
	b.projects, b.workspaces = nil, nil
	b.indexWorkspaces()
	b.state.SidebarGroup = sidebarByStatus
	tb := newTester(b.build, 1000, 640)
	settle(tb)
	if err := tb.Click("只看运行中的会话"); err != nil {
		t.Fatalf("running filter toggle disappeared with zero projects: %v", err)
	}
	settle(tb)
	if b.state.SidebarGroup == sidebarByStatus {
		t.Fatal("clicking running filter did not return to projects view")
	}
	if _, ok := tb.Find("草稿"); !ok {
		t.Fatal("drafts row did not reappear after clearing running filter")
	}
}

func TestChatVirtualSurvivesRefreshAndMultiWorkspaceMenu(t *testing.T) {
	// 1. 已有普通项目、尚未建草稿时，单击「草稿」打开虚拟启动页；轮询刷新不能把它切回普通项目，且不显示「打开文件」提示。
	a := previewApp(t)
	offlineClient(t, a)
	dir := filepath.Join(t.TempDir(), "Drafts")
	a.daemon.Chat = &rpc.ChatLocation{Path: dir}
	a.loaded = true
	a.selected = chatVirtualID
	a.apply(a.projects, a.workspaces)
	if a.selected != chatVirtualID {
		t.Fatalf("apply switched virtual drafts selection to %q", a.selected)
	}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	if tt.HasText("打开文件") {
		t.Fatal("virtual drafts empty page should not show quick-open file hint")
	}

	// 2. 草稿项目含多个工作区时，右键项目头应仍提供「草稿默认模型」。
	b := previewApp(t)
	offlineClient(t, b)
	chatDir := filepath.Join(t.TempDir(), "DraftsMulti")
	b.daemon.Chat = &rpc.ChatLocation{Path: chatDir, WorkspaceID: "w-chat-1"}
	b.projects = []project{{ID: "p-chat", Name: "草稿", Path: chatDir}}
	b.workspaces = []workspace{
		{ID: "w-chat-1", ProjectID: "p-chat", Project: "草稿", Name: "main", Kind: "main", Path: chatDir},
		{ID: "w-chat-2", ProjectID: "p-chat", Project: "草稿", Name: "feat", Kind: "worktree", Path: filepath.Join(chatDir, "feat")},
	}
	b.indexWorkspaces()
	tb := newTester(b.build, 1000, 640)
	settle(tb)
	if err := tb.RightClick("草稿"); err != nil {
		t.Fatalf("right click multi-workspace drafts project: %v", err)
	}
	settle(tb)
	if !tb.HasText("草稿默认模型") {
		t.Fatal("multi-workspace drafts project header menu missing ChatDefaultModel")
	}
}

func TestScratchContextMenuAndIconDialog(t *testing.T) {
	// 1. 已创建的置顶草稿（含历史遗留项目名「聊天」）：右键菜单只保留草稿适用项，更换图标对话框预览显示「草稿」与写字笔图标。
	a := previewApp(t)
	offlineClient(t, a)
	w := &a.workspaces[0]
	a.chatDir = w.Path
	for i := range a.projects {
		if a.projects[i].ID == w.ProjectID {
			a.projects[i].Name = "聊天"
		}
	}
	w.Project = "聊天"
	a.daemon.Agents = []string{"claude", "codex"}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	if err := tt.RightClick("草稿"); err != nil {
		t.Fatalf("right click pinned drafts: %v", err)
	}
	settle(tt)
	for _, want := range []string{"草稿默认模型", "启动 Claude", "启动 Codex", "打开终端", "在访达中打开", "更换图标…", "清理 agent 痕迹…"} {
		if !tt.HasText(want) {
			t.Fatalf("pinned drafts menu missing %q", want)
		}
	}
	for _, unwanted := range []string{"识别多个 Git 仓库", "在此项目新建工作区…", "移除项目…"} {
		if tt.HasText(unwanted) {
			t.Fatalf("pinned drafts menu should not contain %q", unwanted)
		}
	}
	if err := tt.Click("更换图标…"); err != nil {
		t.Fatalf("click change icon: %v", err)
	}
	settle(tt)
	if !a.iconEdit.open {
		t.Fatal("project icon dialog did not open for drafts")
	}
	if tt.HasText("聊天") {
		t.Fatal("drafts icon dialog showed legacy project name 聊天")
	}
	if a.projectDefaultIcon(w.ProjectID) != iconScratch {
		t.Fatal("drafts default icon should be iconScratch")
	}
	if !tt.HasText("草稿") || a.projectTitle(appL(), a.iconEdit.project) != appL().ChatTitle() {
		t.Fatalf("drafts project title = %q, want %q", a.projectTitle(appL(), a.iconEdit.project), appL().ChatTitle())
	}
	other := a.projects[1]
	if a.projectDefaultIcon(other.ID) != iconFolder || a.projectTitle(appL(), other) != other.Name {
		t.Fatalf("regular project icon/title affected: icon=%v title=%q", a.projectDefaultIcon(other.ID) == iconFolder, a.projectTitle(appL(), other))
	}

	// 2. 尚未创建草稿工作区时，右键仍可配置默认模型、启动指定 agent 或打开终端，且不展示本地已建项目的管理项。
	ensured := make(chan rpc.ChatEnsureParams, 2)
	started := make(chan string, 2)
	b := previewApp(t)
	chatDir := filepath.Join(t.TempDir(), "DraftsVirtual")
	b.chatDir = chatDir
	b.loaded = true
	b.daemon.Agents = []string{"claude"}
	var srvMu sync.Mutex
	srvProjects := append([]project(nil), b.projects...)
	srvWorkspaces := append([]workspace(nil), b.workspaces...)
	srvDaemon := b.daemon
	srvDir, err := os.MkdirTemp("/tmp", "posse-scratch-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(srvDir) })
	sock := filepath.Join(srvDir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	for _, method := range []string{"chat.ensure", "terminal.create", "project.list", "workspace.list", "daemon.status", "task.list"} {
		m := method
		srv.Handle(m, func(_ context.Context, raw json.RawMessage) (any, error) {
			srvMu.Lock()
			defer srvMu.Unlock()
			switch m {
			case "chat.ensure":
				var p rpc.ChatEnsureParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				ensured <- p
				srvProjects = append(srvProjects, project{ID: "p-chat-v", Name: p.Name, Path: chatDir})
				srvWorkspaces = append(srvWorkspaces, workspace{ID: "w-chat-v", ProjectID: "p-chat-v", Project: p.Name, Name: "main", Kind: "main", Path: chatDir})
				srvDaemon.Chat = &rpc.ChatLocation{Path: chatDir, WorkspaceID: "w-chat-v"}
				return rpc.ChatLocation{Path: chatDir, WorkspaceID: "w-chat-v"}, nil
			case "terminal.create":
				var p struct {
					Workspace string `json:"workspace"`
					Agent     string `json:"agent"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				started <- p.Workspace + ":" + p.Agent
				return map[string]string{"id": "t-v"}, nil
			case "project.list":
				return append([]project(nil), srvProjects...), nil
			case "workspace.list":
				return append([]workspace(nil), srvWorkspaces...), nil
			case "daemon.status":
				return srvDaemon, nil
			case "task.list":
				return []any{}, nil
			default:
				return struct{}{}, nil
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Serve(ctx, ln)
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})
	b.c = &client.Client{Socket: sock, Home: srvDir}
	tb := newTester(b.build, 1000, 640)
	settle(tb)
	if err := tb.RightClick("草稿"); err != nil {
		t.Fatalf("right click virtual drafts: %v", err)
	}
	settle(tb)
	for _, want := range []string{"草稿默认模型", "启动 Claude", "打开终端"} {
		if !tb.HasText(want) {
			t.Fatalf("virtual drafts menu missing %q", want)
		}
	}
	for _, unwanted := range []string{"在访达中打开", "更换图标…", "清理 agent 痕迹…", "移除项目…"} {
		if tb.HasText(unwanted) {
			t.Fatalf("virtual drafts menu should not contain %q", unwanted)
		}
	}
	if err := tb.Click("启动 Claude"); err != nil {
		t.Fatalf("click start claude on virtual drafts: %v", err)
	}
	until(t, tb, "virtual drafts launch", func() bool {
		b.runPending()
		return len(ensured) > 0 && len(started) > 0
	})
	if got := <-started; got != "w-chat-v:claude" {
		t.Fatalf("virtual drafts launch = %q, want w-chat-v:claude", got)
	}

	// 3. 远端只读查看端在已存在的草稿行上不弹出写菜单。
	r, _ := requestTestApp(t, "remote")
	r.loaded = true
	r.chatDir = "/target/drafts"
	r.daemon.Chat = &rpc.ChatLocation{Path: "/target/drafts", WorkspaceID: "w-remote-chat"}
	r.daemon.Agents = []string{"claude"}
	r.projects = []project{{ID: "p-remote-chat", Name: "草稿", Path: "/target/drafts"}}
	r.workspaces = []workspace{{ID: "w-remote-chat", ProjectID: "p-remote-chat", Project: "草稿", Name: "main", Kind: "main", Path: "/target/drafts"}}
	r.indexWorkspaces()
	tr := newTester(r.build, 1000, 640)
	settle(tr)
	if err := tr.RightClick("草稿"); err != nil {
		t.Fatalf("right click remote viewer drafts: %v", err)
	}
	settle(tr)
	for _, unwanted := range []string{"草稿默认模型", "启动 Claude", "打开终端", "在访达中打开", "更换图标…", "移除项目…"} {
		if tr.HasText(unwanted) {
			t.Fatalf("remote viewer drafts menu should not contain %q", unwanted)
		}
	}
}

func TestScratchProjectWorkspaceLabels(t *testing.T) {
	a := previewApp(t)
	main := a.workspaces[0]
	a.chatDir = main.Path
	a.projectByID(main.ProjectID).Name = "聊天"
	extra := workspace{ID: "extra", ProjectID: main.ProjectID, Project: "聊天", Kind: "worktree", Name: "feat", Label: "聊天/feat", Path: t.TempDir()}
	a.workspaces = append(a.workspaces, extra)
	a.indexWorkspaces()
	if name := a.folderGroup(filepath.Join(extra.Path, "subdir")); name != appL().ChatTitle() {
		t.Fatalf("history group = %q", name)
	}
	for _, shown := range []string{"", "branch-name"} {
		extra.Shown = shown
		want := extra.Name
		if shown != "" {
			want = shown
		}
		newTester(func(c *ui.Context) {
			l := L(c)
			if got := a.workspaceTitle(l, &extra); got != l.ChatTitle()+"/"+want {
				t.Errorf("workspace title = %q", got)
			}
			if got := a.whereOf(c, extra); got != l.ChatTitle()+" · "+want {
				t.Errorf("session location = %q", got)
			}
		}, 600, 300)
	}
}

func TestScratchWorkspaceDialogsAndGit(t *testing.T) {
	for _, locale := range []string{"zh-Hans", "en"} {
		t.Run(locale, func(t *testing.T) {
			a := previewApp(t)
			main := workspace{ID: "scratch-main", ProjectID: "scratch", Project: "聊天", Name: "main", Kind: "main", Path: t.TempDir(), Label: "聊天/main"}
			feat := workspace{ID: "scratch-feat", ProjectID: main.ProjectID, Project: main.Project, Name: "feat", Shown: "branch-name", Kind: "worktree", Path: t.TempDir(), Label: "聊天/feat"}
			a.chatDir = main.Path
			a.projects = []project{{ID: main.ProjectID, Name: main.Project, Path: main.Path}}
			a.workspaces = []workspace{main, feat}
			a.indexWorkspaces()
			m := locales.In(locale)
			want := m.ChatTitle() + "/branch-name"
			a.history.resumePicker = &historyResumePicker{request: a.request()}
			view := &filesView{git: &gitState{repo: main.Path}}
			b := gitx.Branch{Name: "branch-name", Worktree: feat.Path}
			for _, page := range []struct {
				render func(*ui.Context)
				title  string
			}{
				{a.historyResumeDialog, want},
				{func(c *ui.Context) { a.branchRow(c, &main, view, b, "local") }, m.BranchInWorkspace(want)},
				{func(c *ui.Context) { a.gitConsole(c, &feat, view) }, m.GitConsoleWorkspaces(m.ChatTitle())},
			} {
				tt := newTester(page.render, 780, 360)
				tt.SetLocale(locale)
				tt.Frame()
				if !tt.HasText(page.title) || tt.HasText(feat.Label) {
					t.Errorf("want %q in %v", page.title, tt.Texts())
				}
			}
			a.askRemoveOrphan(m, feat)
			if got := a.confirmTitle; got != m.AppOrphanWorkspaceTitle(want) {
				t.Errorf("orphan confirmation = %q", got)
			}
			a.askRemoveMissing(m, feat)
			if got := a.confirmTitle; got != m.AppRemoveWorkspaceConfirm(want) {
				t.Errorf("missing confirmation = %q", got)
			}
			a.stashTake(m, view, view.git, gitx.Stash{}, rpc.GitStashApply, m.GitStashApply(), b.Name, &feat)
			if got := a.confirmBody; got != m.GitStashOtherBody(m.GitStashWhereWorkspace(want, b.Name), m.GitStashApply()) {
				t.Errorf("stash confirmation = %q", got)
			}
		})
	}
}

func TestScratchRemoteWorkspaceRelocation(t *testing.T) {
	a, _ := requestTestApp(t, "remote")
	takeRequestTestControl(t, a)
	a.chatDir = "/target/drafts"
	a.daemon.Chat = &rpc.ChatLocation{WorkspaceID: "w-main", Path: a.chatDir}
	a.workspaces = []workspace{
		{ID: "w-main", ProjectID: "p", Kind: "main", Name: "main", Path: a.chatDir},
		{ID: "w-feat", ProjectID: "p", Project: "聊天", Kind: "folder", Name: "feat", Label: "聊天/feat", Path: "/target/feat"},
	}
	a.indexWorkspaces()
	m := locales.In("en")
	a.askRemoveWorkspace(m, a.workspaces[1])
	if got := a.confirmTitle; got != m.TracesRemoveTitle(m.ChatTitle()+"/feat") {
		t.Fatalf("remote remove title = %q", got)
	}
	a.relocateWorkspace(m, a.workspaces[1])
	a.runPending()
	defer a.closeTargetDirectory()
	if a.targetDir == nil || a.targetDir.title != m.AppRelocateTitle(m.ChatTitle()+"/feat") {
		t.Fatalf("remote relocation dialog = %+v", a.targetDir)
	}
}

func TestScratchPickerKeepsOriginalIdentity(t *testing.T) {
	m := locales.In("zh-Hans")
	a := previewApp(t)
	main := workspace{ID: "scratch-main", ProjectID: "scratch", Project: "聊天", Name: "main", Kind: "main", Label: "聊天/main", Path: "/remote/drafts"}
	feat := workspace{ID: "scratch-feat", ProjectID: main.ProjectID, Project: main.Project, Name: "feat", Kind: "folder", Label: "聊天/feat"}
	other := workspace{ID: "other-feat", ProjectID: "other", Project: m.ChatTitle(), Name: "feat", Kind: "folder", Label: m.ChatTitle() + "/feat"}
	a.viewID, a.chatDir = "remote", main.Path
	a.daemon.Chat = &rpc.ChatLocation{WorkspaceID: main.ID, Path: main.Path}
	a.projects = []project{{ID: main.ProjectID, Name: main.Project}, {ID: other.ProjectID, Name: other.Project}}
	a.workspaces = []workspace{main, feat, other}
	a.indexWorkspaces()
	for _, pick := range []struct {
		initial, want, from, to string
		render                  func(*ui.Context, *string)
	}{
		{main.Project, other.Project, "草稿 (scratch)", "草稿 (other)", func(c *ui.Context, value *string) { a.projectSelect(c, value) }},
		{other.Label, feat.Label, "草稿/feat (other-feat)", "草稿/feat (scratch-feat)", func(c *ui.Context, value *string) {
			chooseWorkspaceTitle(c, value, a.workspaceChoices(L(c), a.workspaces))
		}},
	} {
		selected := pick.initial
		tt := newTester(func(c *ui.Context) { pick.render(c, &selected) }, 600, 360)
		settle(tt)
		click(t, tt, pick.from)
		click(t, tt, pick.to)
		if selected != pick.want {
			t.Errorf("selected %q, want stored identity %q", selected, pick.want)
		}
	}
	if got := a.workspaceRecordLabel(m, "gone", feat.Label); got != feat.Label {
		t.Fatalf("unregistered workspace label = %q", got)
	}
}

func TestProjectIconMenuViewer(t *testing.T) {
	for _, name := range []string{"scratch", "project"} {
		t.Run(name, func(t *testing.T) {
			a := previewApp(t)
			w := &a.workspaces[0]
			a.host = newHostSession(localHostID, "local")
			a.host.current.Connected = true
			tt := newTester(func(c *ui.Context) {
				target := ui.Text(c, "target")
				if name == "scratch" {
					a.scratchContextMenu(c, target, w)
				} else {
					contextMenu(c, target, func(m *popMenu) { a.workspaceMenu(c, m, *w) })
				}
			}, 600, 500)
			if err := tt.RightClick("target"); err != nil {
				t.Fatal(err)
			}
			click(t, tt, "更换图标…")
			if a.iconEdit.open {
				t.Fatal("viewer could open project icon editor")
			}
		})
	}
}

func TestPreviewScratchMenuAndIcon(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	a := previewApp(t)
	offlineClient(t, a)
	w := &a.workspaces[0]
	a.chatDir = w.Path
	for i := range a.projects {
		if a.projects[i].ID == w.ProjectID {
			a.projects[i].Name = "聊天"
		}
	}
	w.Project = "聊天"
	a.daemon.Agents = []string{"codex", "cursor", "antigravity"}
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	if err := tt.RightClick("草稿"); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	savePNG(t, tt, "scratch-menu-dark.png")
	if err := tt.Click("更换图标…"); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	savePNG(t, tt, "scratch-icon-dialog-dark.png")
}
