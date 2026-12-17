package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/gitx"
	"posse/locales"
)

// TestBackgroundGitTraceDoesNotBumpGlobalRev 验证后台 git 命令追踪：
// 1. 日志浮层未打开时静默记录，不推进全局 rev 也不推进 gitConsoleSig；
// 2. 日志浮层打开时仅推进 gitConsoleSig，全局 rev 仍零增长。
func TestBackgroundGitTraceDoesNotBumpGlobalRev(t *testing.T) {
	a := previewApp(t)
	prevTrace := gitx.Trace
	t.Cleanup(func() { gitx.Trace = prevTrace })
	a.traceGit()

	beforeRev := a.sigs.ensure().Peek()
	beforeConsole := a.sigs.gitConsoleSig().Peek()

	gitx.Trace(gitx.Run{ID: 101, Op: "status", Dir: "/tmp/repo", Args: []string{"status"}, Start: time.Now(), Done: true})
	a.runPending()

	if len(a.gitRuns) != 1 || a.gitRuns[0].ID != 101 {
		t.Fatalf("gitx.Trace did not record run: %+v", a.gitRuns)
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("closed git console bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.gitConsoleSig().Peek(); got != beforeConsole {
		t.Fatalf("closed git console bumped gitConsoleSig: %d -> %d", beforeConsole, got)
	}

	a.setLogPanel(true)
	beforeRev = a.sigs.ensure().Peek()
	beforeConsole = a.sigs.gitConsoleSig().Peek()

	gitx.Trace(gitx.Run{ID: 102, Op: "status", Dir: "/tmp/repo", Args: []string{"status"}, Start: time.Now(), Done: true})
	a.runPending()

	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("open git console bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.gitConsoleSig().Peek(); got != beforeConsole+1 {
		t.Fatalf("open git console did not bump gitConsoleSig: %d -> %d", beforeConsole, got)
	}
}

// TestBackgroundGitInTabBarAndScopedSignalsNoRebuild 验证启用 GitInTabBar 后，
// 仓库改动轮询、分支 ahead/behind 轮询、设备刷新与右侧面板刷新均不推进全局 rev，也不重建主文档视图。
func TestBackgroundGitInTabBarAndScopedSignalsNoRebuild(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	a.state.GitInTabBar = true
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "config", "user.name", "Test")
	gitRun(t, root, "config", "user.email", "test@example.com")
	mdPath := filepath.Join(root, "README.md")
	if err := os.WriteFile(mdPath, []byte("# 标题\n\n| 列 | 说明 |\n| --- | --- |\n| 1 | 内容描述 |\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "README.md")
	gitRun(t, root, "commit", "-q", "-m", "init")

	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1200, 720)
	v := a.filesFor(w)
	until(t, tt, "repo, tree and md ready", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdPreviewRef != (ui.Element{}) && v.git.status != nil && v.treeRev > 0
	})
	settle(tt)

	origRef := v.cur.mdPreviewRef
	beforeRev := a.sigs.ensure().Peek()
	beforeStatus := a.sigs.statusSig().Peek()
	beforeTreeRev := v.treeRev

	// 1. 仓库出现新未跟踪文件并轮询（仓库状态 + 目录树轮询）：均应仅走 markFilesDirty，不推进全局 rev。
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.git.poll.at = time.Time{}
	a.pollRepoMode(v.git, true, false)
	v.poll.at = time.Time{}
	a.pollFiles(v)
	until(t, tt, "git status and tree updated", func() bool {
		return v.git.status != nil && len(v.git.status.Entries) >= 1 && v.treeRev > beforeTreeRev
	})
	settle(tt)

	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("GitInTabBar file change bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.statusSig().Peek(); got <= beforeStatus {
		t.Fatalf("GitInTabBar file change did not bump statusSig: %d -> %d", beforeStatus, got)
	}
	if v.cur.mdPreviewRef != origRef {
		t.Fatal("GitInTabBar git status refresh rebuilt read-only markdown preview")
	}

	// 2. pollTrack 在结果无变化时不得推进全局 rev 也不重建预览。
	tr := a.pollTrack(w)
	tr.poll.at = time.Time{}
	a.pollTrack(w)
	until(t, tt, "pollTrack done", func() bool { return !tr.poll.busy })
	settle(tt)
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("pollTrack bumped global rev: %d -> %d", beforeRev, got)
	}
	if v.cur.mdPreviewRef != origRef {
		t.Fatal("pollTrack rebuilt read-only markdown preview")
	}

	// 3. 设备芯片与右侧抽屉局部信号不推进全局 rev，也不重建主文档视图。
	beforeDev := a.sigs.deviceSig().Peek()
	beforePanel := a.sigs.panelSig().Peek()
	a.markDeviceDirty()
	a.markRightPanelDirty()
	tt.Frame()
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("device/right-panel dirty bumped global rev: %d -> %d", beforeRev, got)
	}
	if a.sigs.deviceSig().Peek() != beforeDev+1 || a.sigs.panelSig().Peek() != beforePanel+1 {
		t.Fatal("scoped device/panel signals did not advance")
	}
	if v.cur.mdPreviewRef != origRef {
		t.Fatal("scoped device/panel dirty rebuilt read-only markdown preview")
	}
}

// TestBackgroundPrunePanesNoopAndOffBoardDiscNoGlobalRevBump 验证：
// 1. prunePanes 未发生实际布局清理时返回 false；
// 2. 不在讨论页时后台仅更新讨论详情（列表未变）只推 discSig，不推全局 rev。
func TestBackgroundPrunePanesNoopAndOffBoardDiscNoGlobalRevBump(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	a.selected = w.ID
	a.state.Panes = map[string]layoutState{
		w.ID: {
			Root: paneNode{ID: "p1", Tabs: []string{"t-gone"}, Active: "t-gone"},
		},
	}
	now := time.Now()
	if a.prunePanes(now) {
		t.Fatal("first prunePanes should only mark grace timestamp and return false")
	}
	if a.prunePanes(now.Add(time.Second)) {
		t.Fatal("prunePanes within grace period should return false")
	}
	if !a.prunePanes(now.Add(paneGoneAfter + time.Second)) {
		t.Fatal("prunePanes after grace period should drop gone tab and return true")
	}

	// 后台讨论仅更新详情且讨论列表未变时，不在讨论页也不得推进全局 rev。
	previewDiscussion(a)
	a.selected = w.ID
	a.discLoaded = true
	room := a.disc.d.key
	a.disc.sel = room
	gen := a.discGen()
	beforeRev := a.sigs.ensure().Peek()
	beforeDisc := a.sigs.discSig().Peek()

	a.applyDiscussions(&discPoll{
		key:   room,
		gen:   gen,
		since: a.disc.d.rev,
		view: &discView{
			Delta: true,
			Live:  map[string]string{"t1": "working"},
		},
	})
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("off-board background discussion detail update bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.discSig().Peek(); got != beforeDisc+1 {
		t.Fatalf("off-board background discussion detail update did not bump discSig: %d -> %d", beforeDisc, got)
	}
}

// TestBackgroundUsagePollNoFileClearsLoadingAndContinues 验证右侧「技能与工具」面板在尚无会话文件时：
// 首次探测完成应立即退出「正在加载…」切到无文件提示（且不推进全局 rev、不产生 UntrackedRead）。
func TestBackgroundUsagePollNoFileClearsLoadingAndContinues(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	a.state.RightPanel = panelUsage
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{{
		ID:          "t_usage_empty",
		WorkspaceID: w.ID,
		Agent:       "claude",
		Title:       "Claude",
		Running:     true,
		AgentState:  &agentState{SessionID: "nonexistent-session-id-for-guard-test"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.selectKey(w, "t_usage_empty", true)

	tt := newTester(func() { a.build() }, 1200, 720)
	m := locales.In("zh-Hans")
	beforeRev := a.sigs.ensure().Peek()
	until(t, tt, "usage no-file state shown", func() bool {
		return !a.usage.poll.busy && !a.usage.poll.at.IsZero() && tt.HasText(m.UsageToolsNoFile())
	})
	if tt.HasText(m.CommonLoading()) {
		t.Fatal("usage panel stayed stuck on loading after empty initial probe")
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("usage poll empty probe bumped global rev: %d -> %d", beforeRev, got)
	}
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "usage.go") || strings.Contains(loc, "panels.go") || strings.Contains(loc, "images.go") {
			t.Fatalf("unexpected untracked read in usage/right panel: %s", loc)
		}
	}
}

// TestBackgroundPollingSurvivesRepoRescanWithoutMarkDirty 复现并守卫 >60s 静置后
// rescanDueEvery 与 v.poll / g.poll 同拍到期且无变化跳过 markDirty 的场景：
// 磁盘与 Git 周期定时器必须自动续挂不断链，后续外部文件改动无需手动交互即可刷新且全局 rev 零增长。
func TestBackgroundPollingSurvivesRepoRescanWithoutMarkDirty(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	a.state.GitInTabBar = true
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "config", "user.name", "Test")
	gitRun(t, root, "config", "user.email", "test@example.com")
	mdPath := filepath.Join(root, "README.md")
	if err := os.WriteFile(mdPath, []byte("# 标题\n\n| 列 | 说明 |\n| --- | --- |\n| 1 | 宽表静置轮询验证 |\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "README.md")
	gitRun(t, root, "commit", "-q", "-m", "init")

	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.setFilesPanel(w.ProjectID, true)
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1200, 720)
	v := a.filesFor(w)
	until(t, tt, "initial repo, tree and md ready", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdPreviewRef != (ui.Element{}) &&
			v.repos.scanned && !v.repos.scanning && v.git.status != nil && !v.git.poll.busy &&
			v.treeRev > 0 && !v.poll.busy
	})
	settle(tt)

	origRef := v.cur.mdPreviewRef
	beforeRev := a.sigs.ensure().Peek()

	// 模拟静置超过 repoRescanEvery(60s)：三条轮询同拍到期，且在非构建栈（!ui.InWindow()）触发一次空变更周期。
	expired := time.Now().Add(-repoRescanEvery - time.Second)
	if v.repos.afterCancel != nil {
		v.repos.afterCancel()
		v.repos.afterCancel = nil
		v.repos.afterAt = time.Time{}
	}
	v.repos.scanAt = expired
	v.poll.done()
	v.poll.at = expired
	v.git.poll.done()
	v.git.poll.at = expired

	a.tickWorkspaceRepos(w.ID)
	until(t, tt, "no-op rescan + git + file polls finished", func() bool {
		return !v.repos.scanning && !v.poll.busy && !v.git.poll.busy && !v.repos.scanAt.Equal(expired)
	})
	settle(tt)

	if v.poll.cancel == nil || v.git.poll.cancel == nil || v.repos.afterCancel == nil {
		t.Fatalf("polling timers broke after no-op >60s rescan: file=%v git=%v rescan=%v",
			v.poll.cancel != nil, v.git.poll.cancel != nil, v.repos.afterCancel != nil)
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("no-op >60s rescan bumped global rev: %d -> %d", beforeRev, got)
	}

	// 不手动调用 pollFiles/pollRepoMode，也不触发 markDirty：仅写新文件并推进定时器时钟，确认后台自动刷新。
	beforeTreeRev := v.treeRev
	beforeStatus := a.sigs.statusSig().Peek()
	if err := os.WriteFile(filepath.Join(root, "after_rescan.txt"), []byte("alive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.poll.at = time.Now().Add(-filesPollEvery - time.Second)
	v.git.poll.at = time.Now().Add(-gitPollEvery - time.Second)
	tt.Advance(2 * time.Second)

	until(t, tt, "auto-scheduled timers detected new file", func() bool {
		return v.git.status != nil && len(v.git.status.Entries) >= 1 && v.treeRev > beforeTreeRev
	})
	settle(tt)

	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("auto-scheduled post-rescan refresh bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.statusSig().Peek(); got <= beforeStatus {
		t.Fatalf("auto-scheduled post-rescan refresh did not bump statusSig: %d -> %d", beforeStatus, got)
	}
	if v.cur.mdPreviewRef != origRef {
		t.Fatal("auto-scheduled post-rescan refresh rebuilt read-only markdown preview")
	}
}

// TestBackgroundDiscussionWorkspacePollingSurvivesIdle 验证机器人/群聊会话页（a.selected 为 disc:<room>）
// 复用关联工作区的右栏文件/改动与只读 Markdown 子标签时，在无新聊天消息推进 discSig 的静置状态下，
// 首拍及 >60s 重扫后定时器仍自动续链，外部写盘无需手动交互即可刷新文件树与 Git 改动且全局 rev 零增长。
func TestBackgroundDiscussionWorkspacePollingSurvivesIdle(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "config", "user.name", "Test")
	gitRun(t, root, "config", "user.email", "test@example.com")
	mdPath := filepath.Join(root, "README.md")
	if err := os.WriteFile(mdPath, []byte("# 会话内文档\n\n| 列 | 说明 |\n| --- | --- |\n| 1 | 群聊子标签静置轮询验证 |\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "README.md")
	gitRun(t, root, "commit", "-q", "-m", "init")

	w := &a.workspaces[0]
	w.Path = root
	a.indexWorkspaces()

	previewDiscussion(a)
	room := a.disc.d.key
	a.disc.d.info.BotID = "bot_dev"
	a.disc.d.info.WorkspaceID = w.ID
	a.disc.list[0].BotID = "bot_dev"
	a.disc.list[0].WorkspaceID = w.ID
	a.disc.panel = true
	a.disc.rightTab = discRightFiles
	a.openDiscTab(room)
	a.openDoc(w, mdPath, 0, [2]int{}, false)

	tt := newTester(func() { a.build() }, 1280, 760)
	v := a.filesFor(w)
	until(t, tt, "discussion workspace repo, tree and md ready", func() bool {
		return a.activeDiscKey() == room &&
			v.cur != nil && v.cur.kind == docText && v.cur.mdPreviewRef != (ui.Element{}) &&
			v.repos.scanned && !v.repos.scanning && v.git.status != nil && !v.git.poll.busy &&
			v.treeRev > 0 && !v.poll.busy
	})
	settle(tt)

	origRef := v.cur.mdPreviewRef
	beforeRev := a.sigs.ensure().Peek()

	// 校验首拍结束后群聊关联工作区已自动续挂文件、Git 与重扫三条定时器。
	if v.poll.cancel == nil || v.git.poll.cancel == nil || v.repos.afterCancel == nil {
		t.Fatalf("discussion workspace timers missing after initial poll: file=%v git=%v rescan=%v",
			v.poll.cancel != nil, v.git.poll.cancel != nil, v.repos.afterCancel != nil)
	}

	// 模拟无新聊天消息静置超过 60s 后外部写盘：仅推进定时器时钟，不手动触发任何 poll 或 markDirty。
	beforeTreeRev := v.treeRev
	beforeFiles := a.sigs.filesSig().Peek()
	if err := os.WriteFile(filepath.Join(root, "disc_idle_new.txt"), []byte("from worker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-repoRescanEvery - time.Second)
	v.repos.scanAt = expired
	v.poll.at = expired
	v.git.poll.at = expired
	tt.Advance(2 * time.Second)

	until(t, tt, "discussion workspace auto-polling detected new file", func() bool {
		return v.git.status != nil && len(v.git.status.Entries) >= 1 && v.treeRev > beforeTreeRev
	})
	settle(tt)

	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("discussion workspace idle refresh bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.filesSig().Peek(); got <= beforeFiles {
		t.Fatalf("discussion workspace idle refresh did not bump filesSig: %d -> %d", beforeFiles, got)
	}
	if v.cur.mdPreviewRef != origRef {
		t.Fatal("discussion workspace idle refresh rebuilt read-only markdown preview")
	}
}
