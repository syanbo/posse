package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// TestPushDialogMultiSelectAndBranchHeaderSelectAll 回归验证 WebStorm 式推送提交弹窗多选：
// 1. ⌘ 点选多条提交后右侧聚合展示全部改动文件，点文件在弹窗内打开跨提交合并 Diff；
// 2. 点击顶部分支行（branch → origin : branch）一键全选全部待推送提交；
// 3. 键盘 ⇧+↓ / ⇧+↑ 按锚点扩展与收缩连续选区，⌘A 全选。
func TestPushDialogMultiSelectAndBranchHeaderSelectAll(t *testing.T) {
	a := previewApp(t)
	root := gitWorkspace(t, a)
	w := a.workspace(a.selected)

	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, filepath.Dir(bare), "init", "--bare", bare)
	gitRun(t, root, "remote", "add", "origin", bare)

	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeCommit := func(msg string, ops func()) string {
		t.Helper()
		ops()
		gitRun(t, root, "add", "-A")
		gitRun(t, root, "commit", "-m", msg)
		return gitRun(t, root, "rev-parse", "HEAD")
	}

	writeCommit("chore: base", func() {
		writeFile("base.ts", "base\n")
	})
	gitRun(t, root, "push", "-u", "origin", "main")

	_ = writeCommit("feat: add route and index", func() {
		writeFile("route.ts", "export const r = 1\n")
		writeFile("index.tsx", "v1\n")
	})
	c2 := writeCommit("fix: patch index and helper", func() {
		writeFile("index.tsx", "v2\n")
		writeFile("helper.ts", "export const h = 1\n")
	})
	c3 := writeCommit("feat: add track", func() {
		writeFile("track.ts", "export const t = 1\n")
	})

	tt := newTester(a.build, 1280, 820)
	v := a.filesFor(w)
	until(t, tt, "git status ready", func() bool { return v.git != nil && v.git.status != nil })

	m := locales.In("zh-Hans")
	a.openPush(m, w)
	a.markDirty()
	until(t, tt, "push preview loaded", func() bool {
		return a.push != nil && a.push.loaded && len(a.push.plan.Commits) == 3
	})
	ps := a.push
	settle(tt)

	filePaths := func(files []gitx.FileChange) []string {
		out := make([]string, len(files))
		for i, f := range files {
			out[i] = f.Path
		}
		slices.Sort(out)
		return out
	}

	// 1. 先单选 c2，再 ⌘ 点选 c1，验证右侧显示「已选中 2 个提交」及聚合文件
	if err := tt.Click("fix: patch index and helper"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "push c2 loaded", func() bool { return ps.commit != nil && ps.commit.info.Hash == c2 && ps.commit.files != nil })
	tt.HoldModifiers(ui.Cmd)
	err := tt.Click("feat: add route and index")
	tt.HoldModifiers(0)
	if err != nil {
		t.Fatal(err)
	}
	until(t, tt, "push c1+c2 multi loaded", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 2 && ps.commit.files != nil
	})
	settle(tt)

	if !tt.HasText(m.CompareSelectedCommits(2)) {
		t.Fatalf("push multi header %q missing in %v", m.CompareSelectedCommits(2), tt.Texts())
	}
	if got := filePaths(ps.commit.files); !slices.Equal(got, []string{"helper.ts", "index.tsx", "route.ts"}) {
		t.Fatalf("push c1+c2 files = %v, want [helper.ts index.tsx route.ts]", got)
	}

	// 点 index.tsx 应在弹窗内打开跨 c1+c2 的合并 Diff（oldRev="" -> newRev=c2）
	if err := tt.Click("index.tsx"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "push merged diff loaded", func() bool {
		return ps.detail != nil && ps.detail.kind == docDiff
	})
	if ps.detail.diff.oldRev != "" || ps.detail.diff.newRev != c2 {
		t.Fatalf("push merged diff spec = %+v, want oldRev='' newRev=%s", ps.detail.diff.diffSpec, c2)
	}

	// 2. 点击顶部分支行一键全选全部 3 个待推送提交，自动清理旧 diff 并聚合全部 4 个文件
	if err := tt.Click("main → origin : main"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "push branch header select all loaded", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 3 && ps.commit.files != nil
	})
	settle(tt)
	if ps.detail != nil {
		t.Fatal("selecting all push commits should clear stale single-file diff")
	}
	if !tt.HasText(m.CompareSelectedCommits(3)) {
		t.Fatalf("push 3-commit header missing in %v", tt.Texts())
	}
	if got := filePaths(ps.commit.files); !slices.Equal(got, []string{"helper.ts", "index.tsx", "route.ts", "track.ts"}) {
		t.Fatalf("push select-all files = %v, want 4 files", got)
	}

	// 3. 单击 c3 后，键盘 ⇧+↓ 扩展到 2 条、再 ⇧+↓ 扩展到 3 条，再 ⇧+↑ 收缩回 2 条，再 ⇧+↑ 收缩回单选 c3
	if err := tt.Click("feat: add track"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "push c3 single", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 0 && ps.commit.info.Hash == c3 && ps.commit.files != nil
	})
	tt.Key(ui.Shift, ui.KeyDown)
	until(t, tt, "push shift+down 2", func() bool { return ps.commit != nil && len(ps.commit.commits) == 2 && ps.commit.files != nil })
	tt.Key(ui.Shift, ui.KeyDown)
	until(t, tt, "push shift+down 3", func() bool { return ps.commit != nil && len(ps.commit.commits) == 3 && ps.commit.files != nil })
	tt.Key(ui.Shift, ui.KeyUp)
	until(t, tt, "push shift+up back to 2", func() bool { return ps.commit != nil && len(ps.commit.commits) == 2 && ps.commit.files != nil })
	tt.Key(ui.Shift, ui.KeyUp)
	until(t, tt, "push shift+up back to 1", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 0 && len(ps.picked) == 0 && ps.commit.info.Hash == c3 && ps.commit.files != nil
	})

	// 4. ⌘A 全选后按 ⇧+↑ 应从末行平滑收缩回 2 条（验证 P2-1 锚点与焦点覆盖区间两端）
	tt.Key(ui.Cmd, ui.KeyA)
	until(t, tt, "push cmd+a select all", func() bool { return ps.commit != nil && len(ps.commit.commits) == 3 && ps.commit.files != nil })
	tt.Key(ui.Shift, ui.KeyUp)
	until(t, tt, "push select-all shift+up shrinks to 2", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 2 && ps.commit.files != nil
	})

	// 5. 验证 P1-3：单选顶端 c3 后新增提交 c4 触发顶端自动跟随，anchor 同步推进到 c4，按 ⇧+↓ 可选中 [c4, c3]
	if err := tt.Click("feat: add track"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "push c3 re-selected", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 0 && ps.commit.info.Hash == c3 && ps.commit.files != nil
	})
	c4 := writeCommit("feat: follow tip", func() {
		writeFile("tip.ts", "export const tip = 1\n")
	})
	a.loadLocalPush(ps)
	until(t, tt, "push followed new tip c4", func() bool {
		return ps.commit != nil && ps.commit.info.Hash == c4 && ps.commit.files != nil
	})
	if ps.anchor != c4 {
		t.Fatalf("followPushTip did not advance anchor: got %q, want %q", ps.anchor, c4)
	}
	tt.Key(ui.Shift, ui.KeyDown)
	until(t, tt, "push shift+down after tip follow selects [c4, c3]", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 2 && ps.commit.files != nil
	})
	if !slices.Contains(ps.selected(), c4) || !slices.Contains(ps.selected(), c3) {
		t.Fatalf("expected [c4, c3] selected after tip follow + shift+down, got %v", ps.selected())
	}
}

// TestTargetPushDialogMultiSelectAndPartialPrune 验证远端主机推送预览多选聚合及刷新部分提交消失时收敛同步。
func TestTargetPushDialogMultiSelectAndPartialPrune(t *testing.T) {
	a, f, v, _, tt := targetPushFixture(t, 3)
	id := v.git.identity
	c0, c1 := targetLogCommit(0), targetLogCommit(1)
	wrapDesktopMethod(t, f, "git.commitFiles", false, func(_ rpc.DesktopCall, q rpc.GitCommitFilesParams) (any, error) {
		switch q.Hash {
		case c0.Hash:
			return rpc.GitCommitFilesResult{
				Identity: id,
				Commit:   c0,
				DiffBase: c1.Hash,
				Files:    []gitx.FileChange{{Status: 'M', Path: "a.go"}, {Status: 'A', Path: "b.go"}},
			}, nil
		case c1.Hash:
			return rpc.GitCommitFilesResult{
				Identity: id,
				Commit:   c1,
				DiffBase: targetLogCommit(2).Hash,
				Files:    []gitx.FileChange{{Status: 'A', Path: "a.go"}, {Status: 'A', Path: "c.go"}},
			}, nil
		default:
			return nil, rpc.Errorf(rpc.CodeNotFound, "unknown hash %s", q.Hash)
		}
	})

	ps := openTargetPushTest(t, a, tt)
	a.clickPushCommit(ps, c0, 0)
	until(t, tt, "remote push c0 loaded", func() bool { return ps.commit != nil && ps.commit.files != nil })
	a.clickPushCommit(ps, c1, ui.Cmd)
	until(t, tt, "remote push multi loaded", func() bool {
		return ps.commit != nil && len(ps.commit.commits) == 2 && ps.commit.files != nil
	})
	paths := make([]string, len(ps.commit.files))
	for i, fc := range ps.commit.files {
		paths[i] = fc.Path
	}
	if !slices.Equal(paths, []string{"a.go", "b.go", "c.go"}) {
		t.Fatalf("remote push multi files = %v, want [a.go b.go c.go]", paths)
	}

	// 刷新预览后 c1 已推送消失、仅剩 c0：选区应收敛为单提交 c0
	wrapDesktopMethod(t, f, "git.pushPreview", false, func(_ rpc.DesktopCall, q rpc.GitPushPreviewParams) (any, error) {
		return rpc.GitPushPreviewResult{
			Identity: id,
			PushPreviewRead: gitx.PushPreviewRead{
				Plan:        gitx.PushPlan{Branch: q.Branch, Remote: "origin", RemoteBranch: q.Branch, Commits: []gitx.CommitInfo{c0}},
				BranchOID:   c0.Hash,
				TrackingRef: "refs/remotes/origin/" + q.Branch,
				TrackingOID: targetLogCommit(2000).Hash,
				Baseline:    strings.Repeat("b", 64),
			},
		}, nil
	})
	a.loadTargetPush(ps)
	until(t, tt, "remote push partial prune converged to c0", func() bool {
		return !ps.loading && len(ps.plan.Commits) == 1 && ps.commit != nil && len(ps.commit.commits) == 0 && ps.commit.info.Hash == c0.Hash && ps.commit.files != nil
	})
	if len(ps.picked) != 0 {
		t.Fatalf("remote push picked should be cleared after prune to 1 commit, got %v", ps.picked)
	}
}

// TestLogViewMultiSelectAndShiftArrowNavigation 验证 Git 日志支持 ⌘ 点选与 ⇧+↓/↑ 区间多选聚合文件。
func TestLogViewMultiSelectAndShiftArrowNavigation(t *testing.T) {
	a := previewApp(t)
	root := gitWorkspace(t, a)
	w := a.workspace(a.selected)

	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeCommit := func(msg string, ops func()) string {
		t.Helper()
		ops()
		gitRun(t, root, "add", "-A")
		gitRun(t, root, "commit", "-m", msg)
		return gitRun(t, root, "rev-parse", "HEAD")
	}
	// 先提交工作区初始脏文件作为基线，确保后续两笔提交只含测试文件
	writeCommit("chore: baseline", func() {})
	c1 := writeCommit("feat: log one", func() {
		writeFile("one.go", "package x\n")
		writeFile("shared.go", "v1\n")
	})
	c2 := writeCommit("fix: log two", func() {
		writeFile("shared.go", "v2\n")
		writeFile("two.go", "package x\n")
	})

	tt := newTester(a.build, 1280, 820)
	v := a.filesFor(w)
	until(t, tt, "git status ready", func() bool { return v.git != nil && v.git.status != nil })

	a.openLog(w, "", "")
	a.markDirty()
	var ld *logDoc
	until(t, tt, "log loaded", func() bool {
		if len(v.logs) > 0 && v.logs[0].log != nil && len(v.logs[0].log.commits) >= 2 {
			ld = v.logs[0].log
			return true
		}
		return false
	})
	settle(tt)

	if err := tt.Click("fix: log two"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "log c2 loaded", func() bool { return ld.commit != nil && ld.commit.info.Hash == c2 && ld.commit.files != nil })

	// ⇧+↓ 扩展多选到 "feat: log one"
	tt.Key(ui.Shift, ui.KeyDown)
	until(t, tt, "log shift+down multi loaded", func() bool {
		return ld.commit != nil && len(ld.commit.commits) == 2 && ld.commit.files != nil
	})
	settle(tt)

	m := locales.In("zh-Hans")
	if !tt.HasText(m.CompareSelectedCommits(2)) {
		t.Fatalf("log multi header %q missing in %v", m.CompareSelectedCommits(2), tt.Texts())
	}
	paths := make([]string, len(ld.commit.files))
	for i, f := range ld.commit.files {
		paths[i] = f.Path
	}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"one.go", "shared.go", "two.go"}) {
		t.Fatalf("log multi files = %v, want [one.go shared.go two.go]", paths)
	}

	// 验证 P1-1：多选态下调用 jumpToCommit 跳转至 c1，必须清空 ld.picked 并把 ld.anchor 同步到 c1
	a.jumpToCommit(v, v.logs[0], c1)
	until(t, tt, "log jumped to c1", func() bool {
		return ld.commit != nil && len(ld.commit.commits) == 0 && ld.commit.info.Hash == c1 && ld.commit.files != nil
	})
	if len(ld.picked) != 0 || ld.anchor != c1 {
		t.Fatalf("jumpToCommit left stale selection: picked=%v anchor=%q want nil/%q", ld.picked, ld.anchor, c1)
	}

	// 验证 P1-3：单选顶端 c2 后新增 c3 触发 reloadLog 跟随，ld.anchor 推进至 c3，按 ⇧+↓ 可选中 [c3, c2]
	if err := tt.Click("fix: log two"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "log c2 re-selected", func() bool {
		return ld.commit != nil && len(ld.commit.commits) == 0 && ld.commit.info.Hash == c2 && ld.commit.files != nil
	})
	c3 := writeCommit("feat: log three", func() {
		writeFile("three.go", "package x\n")
	})
	a.reloadLog(v, v.logs[0])
	until(t, tt, "log followed tip c3", func() bool {
		return ld.commit != nil && ld.commit.info.Hash == c3 && ld.commit.files != nil
	})
	if ld.anchor != c3 {
		t.Fatalf("followLogTip did not advance anchor: got %q, want %q", ld.anchor, c3)
	}
	tt.Key(ui.Shift, ui.KeyDown)
	until(t, tt, "log shift+down after follow selects [c3, c2]", func() bool {
		return ld.commit != nil && len(ld.commit.commits) == 2 && ld.commit.files != nil
	})
	if !slices.Contains(ld.selected(), c3) || !slices.Contains(ld.selected(), c2) {
		t.Fatalf("expected [c3, c2] selected after followLogTip + shift+down, got %v", ld.selected())
	}

	// ⇧+↑ 收缩回单选 c3
	tt.Key(ui.Shift, ui.KeyUp)
	until(t, tt, "log shift+up back to single c3", func() bool {
		return ld.commit != nil && len(ld.commit.commits) == 0 && len(ld.picked) == 0 && ld.commit.info.Hash == c3 && ld.commit.files != nil
	})

	// 验证 P1-2：筛选结果为空时，单选详情与锚点也必须一并清理
	ld.filter.Text = "no-commit-matches-this-sentinel"
	a.loadLog(v, v.logs[0], false)
	until(t, tt, "log empty filter cleared selection", func() bool {
		return !ld.loading && len(ld.commits) == 0 && ld.commit == nil
	})
	if len(ld.picked) != 0 || ld.anchor != "" {
		t.Fatalf("empty log filter left stale selection: picked=%v anchor=%q", ld.picked, ld.anchor)
	}
}
