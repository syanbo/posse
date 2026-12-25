package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func TestStatusBarChangesChipLifecycle(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	gitRun(t, root, "config", "user.email", "t@example.com")
	gitRun(t, root, "config", "user.name", "t")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "base")

	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	if a.filesPanelOpen() {
		t.Fatal("files panel should start closed")
	}
	v := a.filesFor(&a.workspaces[0])
	until(t, tt, "clean background poll", func() bool {
		return v.repos.scanned && v.git.status != nil && !v.git.poll.busy
	})
	m := locales.In("zh-Hans")
	if v.changeCount() != 0 {
		t.Fatalf("clean repo changeCount = %d", v.changeCount())
	}
	if !v.git.statusLight || v.git.status.IndexID != "" || v.git.head != nil {
		t.Fatalf("expected lightweight background status, got light=%v indexID=%q head=%v", v.git.statusLight, v.git.status.IndexID, v.git.head)
	}
	if _, ok := tt.Find(m.GitChangesBadgeTitle(0)); ok {
		t.Fatal("chip should stay hidden when there are no changes")
	}
	if _, ok := tt.Find(m.GitChangesBadgeTitle(1)); ok {
		t.Fatal("chip should stay hidden when there are no changes")
	}

	// 文件栏保持关闭：在磁盘制造 1 个已修改 + 1 个未跟踪，后台轻量轮询应自动更新状态栏芯片。
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# Posse\n\nupdated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "draft.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.git.poll.at = time.Time{}
	a.markDirty()
	until(t, tt, "background changes count", func() bool {
		return v.changeCount() == 2 && !v.git.poll.busy
	})
	if a.filesPanelOpen() {
		t.Fatal("background polling should not open files panel")
	}
	if !v.git.statusLight || v.git.status.IndexID != "" {
		t.Fatalf("background poll should remain lightweight: light=%v indexID=%q", v.git.statusLight, v.git.status.IndexID)
	}
	label2 := m.GitChangesBadgeTitle(2)
	if _, ok := tt.Find(label2); !ok {
		t.Fatalf("missing changes chip label %q", label2)
	}
	if !tt.HasText("+1") || !tt.HasText("~1") {
		t.Fatalf("expected compact chip counts +1 and ~1, got %v", tt.Texts())
	}
	tip := a.changesBadgeTip(m, v, v.changesSummary())
	if !strings.Contains(tip, m.GitChangesBadgeAdded(1)) || !strings.Contains(tip, m.GitChangesBadgeModified(1)) {
		t.Fatalf("unexpected single-repo tooltip:\n%s", tip)
	}

	// 点击芯片打开文件栏「改动」页，并立即升级到完整状态（含 IndexID 与行数统计）。
	if err := tt.Click(label2); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.filesPanelOpen() || v.side != sideChanges {
		t.Fatalf("clicking chip should open Changes tab: open=%v side=%d", a.filesPanelOpen(), v.side)
	}
	until(t, tt, "upgrade to full status", func() bool {
		return !v.git.statusLight && v.git.status.IndexID != "" && v.git.head != nil && !v.git.poll.busy
	})

	// 再次点击芯片关闭文件栏。
	if err := tt.Click(label2); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.filesPanelOpen() {
		t.Fatal("clicking active chip should close files panel")
	}

	// 切到标签栏模式，芯片照样出现在标签栏中。
	a.state.GitInTabBar = true
	tt.Frame()
	if _, ok := tt.Find(label2); !ok {
		t.Fatalf("missing changes chip in GitInTabBar mode: %q", label2)
	}
}

func TestStatusBarChangesMultiRepoAndTooltip(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = "/tmp/multi"
	v := a.filesFor(w)
	v.repos.scanned = true
	v.repos.scanAt = time.Now()
	v.repos.single = a.projectSingleRepo(v)
	v.repos.partial = true
	v.repos.list = nil
	for i := range 10 {
		repoDir := filepath.Join(v.root, fmt.Sprintf("repo-%02d", i))
		entries := []gitx.Entry{{Path: "a.go", X: '.', Y: 'M'}}
		if i == 0 {
			entries = append(entries, gitx.Entry{Path: "conflict.go", X: 'U', Y: 'U', Conflict: true})
		}
		if i == 1 {
			entries = append(entries, gitx.Entry{Path: "new.txt", X: '?', Y: '?', Untracked: true})
		}
		v.repos.list = append(v.repos.list, &gitState{
			v:       v,
			repo:    repoDir,
			headRef: "main",
			headAt:  time.Now(),
			poll:    panelPoll{at: time.Now()},
			status:  &gitx.Status{Head: "main", Entries: entries},
		})
	}
	v.git = v.repos.list[0]

	s := v.changesSummary()
	if s.total != 12 || s.conflicts != 1 || s.added != 1 || s.modified != 10 || s.deleted != 0 || len(s.repos) != 10 {
		t.Fatalf("unexpected multi-repo summary: %+v", s)
	}
	for _, lang := range []string{"zh-Hans", "en"} {
		m := locales.In(lang)
		tip := a.changesBadgeTip(m, v, s)
		for _, want := range []string{
			m.GitChangesBadgeTitle(12),
			m.GitChangesBadgeConflicts(1),
			m.GitChangesBadgeRepo("repo-00", 2),
			m.GitChangesBadgeRepo("repo-07", 1),
			m.GitChangesBadgeMoreRepos(2),
			m.GitReposPartial(),
		} {
			if !strings.Contains(tip, want) {
				t.Errorf("[%s] tooltip missing %q:\n%s", lang, want, tip)
			}
		}
		if strings.Contains(tip, "repo-08") {
			t.Errorf("[%s] tooltip should truncate beyond 8 repos:\n%s", lang, tip)
		}
	}

	// 芯片按分类渲染紧凑计数；partial 扫描提示仅保留在悬停提示中，不在芯片末尾追加 "…"。
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	for _, want := range []string{"!1", "+1", "~10"} {
		if !tt.HasText(want) {
			t.Fatalf("expected multi-repo partial badge text %q, got %v", want, tt.Texts())
		}
	}
	if slices.Contains(tt.Texts(), "…") {
		t.Fatalf("multi-repo partial badge should not render ellipsis, got %v", tt.Texts())
	}
}

func TestStatusBarChangesBreakdownAndChip(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = "/tmp/single"
	v := a.filesFor(w)
	v.repos.scanned = true
	v.repos.scanAt = time.Now()
	v.repos.single = true
	g := &gitState{
		v:       v,
		repo:    w.Path,
		real:    w.Path,
		headRef: "main",
		headAt:  time.Now(),
		poll:    panelPoll{at: time.Now()},
		status: &gitx.Status{
			Head: "main",
			Entries: []gitx.Entry{
				{Path: "conflict.go", X: 'U', Y: 'U', Conflict: true},
				{Path: "staged_new.go", X: 'A', Y: '.'},
				{Path: "staged_new_edited.go", X: 'A', Y: 'M'},
				{Path: "untracked1.go", X: '?', Y: '?', Untracked: true},
				{Path: "untracked2.go", X: '?', Y: '?', Untracked: true},
				{Path: "untracked3.go", X: '?', Y: '?', Untracked: true},
				{Path: "mod1.go", X: '.', Y: 'M'},
				{Path: "mod2.go", X: 'M', Y: '.'},
				{Path: "renamed.go", Orig: "old.go", X: 'R', Y: '.'},
				{Path: "del1.go", X: '.', Y: 'D'},
				{Path: "del2.go", X: 'D', Y: '.'},
				{Path: "added_then_deleted.go", X: 'A', Y: 'D'},
			},
		},
	}
	v.git = g
	v.repos.list = []*gitState{g}

	s := v.changesSummary()
	if s.total != 12 || s.conflicts != 1 || s.added != 5 || s.modified != 3 || s.deleted != 3 {
		t.Fatalf("unexpected breakdown summary: %+v", s)
	}

	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	for _, want := range []string{"!1", "+5", "~3", "-3"} {
		if !tt.HasText(want) {
			t.Fatalf("expected chip token %q, got %v", want, tt.Texts())
		}
	}

	for _, lang := range []string{"zh-Hans", "en"} {
		m := locales.In(lang)
		tip := a.changesBadgeTip(m, v, s)
		wantLine := strings.Join([]string{
			m.GitChangesBadgeConflicts(1),
			m.GitChangesBadgeAdded(5),
			m.GitChangesBadgeModified(3),
			m.GitChangesBadgeDeleted(3),
		}, m.GitChangesBadgeSeparator())
		if !strings.Contains(tip, wantLine) {
			t.Errorf("[%s] tooltip missing %q:\n%s", lang, wantLine, tip)
		}
	}

	// 只有已暂存新增和删除时，不显示修改项。
	g.status.Entries = []gitx.Entry{
		{Path: "only_staged_new.go", X: 'A', Y: '.'},
		{Path: "only_del.go", X: '.', Y: 'D'},
	}
	s2 := v.changesSummary()
	if s2.added != 1 || s2.deleted != 1 || s2.modified != 0 {
		t.Fatalf("unexpected staged-only summary: %+v", s2)
	}
	a.markDirty()
	tt.Frame()
	if !tt.HasText("+1") || !tt.HasText("-1") || tt.HasText("~1") {
		t.Fatalf("expected +1 and -1 without ~, got %v", tt.Texts())
	}
}

func TestTermGitRunNudgesBackgroundPoll(t *testing.T) {
	a := previewApp(t)
	w := &a.workspaces[0]
	v := a.filesFor(w)
	g1 := &gitState{v: v, repo: "/ws/app", real: "/ws/app", aliases: []string{"/alias/app"}, poll: panelPoll{at: time.Now()}}
	g2 := &gitState{v: v, repo: "/ws/busy", real: "/ws/busy", poll: panelPoll{at: time.Now(), busy: true}}
	g3 := &gitState{v: v, repo: "/ws/other", real: "/ws/other", poll: panelPoll{at: time.Now()}}
	v.repos.scanned = true
	v.repos.list = []*gitState{g1, g2, g3}
	v.git = g1

	// initial=true 的历史记录不应触发重读。
	a.addTermRuns([]termGitRun{{Seq: 1, Dir: "/ws/app", Args: []string{"commit"}, Start: time.Now()}}, true)
	if g1.poll.at.IsZero() {
		t.Fatal("initial term runs should not reset poll timer")
	}

	// 新产生的终端/手机 git 命令应立刻把匹配仓库（含子目录与别名）标记为马上重读，忙碌的仓库记 pollAgain。
	a.addTermRuns([]termGitRun{
		{Seq: 2, Dir: "/alias/app/subdir", Args: []string{"commit"}, Start: time.Now()},
		{Seq: 3, Dir: "/ws/busy", Args: []string{"add", "."}, Start: time.Now()},
	}, false)
	if !g1.poll.at.IsZero() {
		t.Fatal("matching idle repo via alias should reset poll timer")
	}
	if !g2.pollAgain {
		t.Fatal("matching busy repo should set pollAgain")
	}
	if g3.poll.at.IsZero() || g3.pollAgain {
		t.Fatal("unrelated repo should not be nudged")
	}
}

func TestStatusBarMultiRepoUpgradeAndAtomicCommitGuard(t *testing.T) {
	a := previewApp(t)
	a.projects[0].SingleRepo = false
	root := t.TempDir()
	initRepo := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "init", "-q", "-b", "main")
		gitRun(t, dir, "config", "user.email", "t@example.com")
		gitRun(t, dir, "config", "user.name", "t")
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("base\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, dir, "add", ".")
		gitRun(t, dir, "commit", "-q", "-m", "base")
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	initRepo("repo-a")
	initRepo("repo-b")
	a.workspaces[0].Path = root
	a.indexWorkspaces()

	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(&a.workspaces[0])
	until(t, tt, "multi-repo background light poll", func() bool {
		if !v.repos.scanned || len(v.repos.list) != 2 {
			return false
		}
		for _, g := range v.repos.list {
			if g.status == nil || g.poll.busy {
				return false
			}
		}
		return true
	})
	for _, g := range v.repos.list {
		if !g.statusLight || !g.upgradeDue || g.status.IndexID != "" {
			t.Fatalf("repo %s expected light background state, got light=%v upgrade=%v indexID=%q", g.repo, g.statusLight, g.upgradeDue, g.status.IndexID)
		}
	}

	// 打开文件栏后，当前仓库与其余仓库都必须立即补齐 IndexID；行数统计只读当前仓库。
	a.openFilesPanel(&a.workspaces[0], sideChanges)
	until(t, tt, "all repos upgraded with IndexID", func() bool {
		for _, g := range v.repos.list {
			if g.poll.busy || g.statusLight || g.status == nil || g.status.IndexID == "" {
				return false
			}
		}
		return v.git.head != nil
	})
	for _, g := range v.repos.list {
		if g != v.git && g.head != nil {
			t.Fatalf("non-current repo %s should not fetch NumStatHEAD", g.repo)
		}
	}

	// 若目标提交发起时仍有任一仓库缺少 IndexID，整批必须拒绝而不产生部分提交。
	reqApp, f := requestTestApp(t, "multi-commit-guard")
	takeRequestTestControl(t, reqApp)
	a.host = reqApp.host
	var commitCalls atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "git.commit" {
			commitCalls.Add(1)
		}
		return nil, nil
	}
	f.mu.Unlock()
	for _, g := range v.repos.list {
		g.identity = gitx.RepositoryIdentity{Root: g.repo}
	}
	v.repos.list[1].status.IndexID = ""
	v.ch.message = "multi commit"
	a.targetCommit(locales.In("zh-Hans"), v)
	if commitCalls.Load() != 0 {
		t.Fatalf("partial commit started %d RPCs when one repo lacked IndexID", commitCalls.Load())
	}
	if a.err == "" {
		t.Fatal("expected error when committing with incomplete repo baseline")
	}
}

func TestStatusBarUpgradeFailureDoesNotRetryStorm(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	gitRun(t, root, "config", "user.email", "t@example.com")
	gitRun(t, root, "config", "user.name", "t")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "base")

	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(&a.workspaces[0])
	until(t, tt, "initial light poll", func() bool {
		return v.repos.scanned && v.git.status != nil && v.git.statusLight && !v.git.poll.busy
	})

	// 破坏仓库索引后打开文件栏：不改工作区根目录 mtime（避免压力下触发目录重扫把 v.git 换成 none），
	// 只触发一次前景升级，失败后不得把 poll.at 清零循环重试。
	if err := os.WriteFile(filepath.Join(root, ".git", "index"), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openFilesPanel(&a.workspaces[0], sideChanges)
	tt.Frame()
	until(t, tt, "upgrade failure settled", func() bool {
		return !v.git.poll.busy && v.git.err != ""
	})
	if v.git.upgradeDue {
		t.Fatal("upgradeDue should be consumed after upgrade attempt")
	}
	tt.Frame()
	if v.git.poll.busy || v.git.poll.at.IsZero() {
		t.Fatalf("failed upgrade triggered immediate retry storm: busy=%v at=%v", v.git.poll.busy, v.git.poll.at)
	}
}

func TestEmptyWorkspaceBackgroundRescanDiscoversNewRepo(t *testing.T) {
	a := previewApp(t)
	a.projects[0].SingleRepo = false
	root := t.TempDir()
	a.workspaces[0].Path = root
	a.indexWorkspaces()

	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(&a.workspaces[0])
	until(t, tt, "initial empty scan", func() bool {
		return v.repos.scanned && !v.repos.scanning
	})
	if len(v.repos.list) != 0 {
		t.Fatalf("expected 0 repos initially, got %d", len(v.repos.list))
	}

	// 文件栏保持关闭，新建子仓库并模拟到重扫周期：后台应能重新发现仓库并读出改动。
	sub := filepath.Join(root, "newrepo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, sub, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(sub, "hello.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.repos.scanAt = time.Now().Add(-2 * repoRescanEvery)
	a.markDirty()
	until(t, tt, "background rescan discovers sub-repo", func() bool {
		return len(v.repos.list) == 1 && v.changeCount() == 1 && !v.git.poll.busy
	})
	if a.filesPanelOpen() {
		t.Fatal("files panel should remain closed")
	}
}

func TestPreviewStatusBarChanges(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	setup := func(t *testing.T, conflict bool, open bool, inTabBar bool) *app {
		a := previewApp(t)
		a.state.GitInTabBar = inTabBar
		w := &a.workspaces[0]
		w.Path = "/Users/x/Posse"
		w.Branch = "main"
		v := a.filesFor(w)
		v.repos.scanned = true
		v.repos.single = a.projectSingleRepo(v)
		v.repos.scanAt = time.Now()
		v.repos.statAt = time.Now()
		entries := []gitx.Entry{
			{Path: "internal/app/new_chip.go", X: 'A', Y: '.'},
			{Path: "internal/app/branchpop.go", X: '.', Y: 'M'},
			{Path: "internal/app/repos.go", X: 'M', Y: '.'},
			{Path: "internal/app/legacy.go", X: '.', Y: 'D'},
			{Path: "internal/app/statusbar_changes_test.go", X: '?', Y: '?', Untracked: true},
		}
		if conflict {
			entries = append(entries, gitx.Entry{Path: "internal/app/planusage.go", X: 'U', Y: 'U', Conflict: true})
		}
		st := &gitx.Status{Head: "main", Commit: strings.Repeat("a", 40), Ahead: 2, Behind: 1, Entries: entries}
		v.git = &gitState{
			v:       v,
			repo:    w.Path,
			real:    w.Path,
			headRef: "main",
			headAt:  time.Now(),
			status:  st,
			poll:    panelPoll{at: time.Now()},
		}
		v.git.rows = changeRows(v.git, st, nil)
		v.repos.list = []*gitState{v.git}
		a.track = map[string]*trackInfo{
			w.Path: {ahead: 2, behind: 1, poll: panelPoll{at: time.Now()}},
		}
		if open {
			a.openFilesPanel(w, sideChanges)
		}
		return a
	}
	for _, dark := range []bool{true, false} {
		suffix := map[bool]string{true: "dark", false: "light"}[dark]
		savePNG(t, newPreviewTester(setup(t, false, false, false), dark), "statusbar-changes-closed-"+suffix+".png")
		savePNG(t, newPreviewTester(setup(t, false, true, false), dark), "statusbar-changes-open-"+suffix+".png")
		savePNG(t, newPreviewTester(setup(t, true, false, false), dark), "statusbar-changes-conflict-"+suffix+".png")
		savePNG(t, newPreviewTester(setup(t, false, false, true), dark), "statusbar-changes-tabbar-"+suffix+".png")
	}
}
