package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// TestTabBarGitButtonsNoOverlapAfterClosingFilesPanel 回归验证：
// 当 Git 按钮位于顶栏（GitInTabBar=true）且文件栏处于展开态，关闭文件栏并在动画落定期间不额外 markDirty 时，
// tabBarButtons 的右侧留位会随 filesAnim 实时展开，Git 日志图标与悬浮文件栏开关按钮绝不重叠。
func TestTabBarGitButtonsNoOverlapAfterClosingFilesPanel(t *testing.T) {
	a := previewApp(t)
	_ = gitWorkspace(t, a)
	w := a.workspace(a.selected)
	a.state.GitInTabBar = true
	a.setFilesPanel(w.ProjectID, true)

	tt := newTester(a.build, 1280, 760)
	until(t, tt, "files panel settled open", func() bool {
		return a.filesPanelShown >= 0.99 && a.filesPanelSlotW > buttonBox()
	})
	settle(tt)

	m := locales.In("zh-Hans")
	gitLogLabel := a.withKey(m.GitLogTitle(), "gitLog")
	panelBtnLabel := a.withKey(m.FilesPanelTitle(), "filesPanel")

	// 关闭文件栏后仅推进动画帧（不再额外调用 a.markDirty），复现真实用户点击关闭按钮后的帧序。
	if err := tt.Click(panelBtnLabel); err != nil {
		t.Fatalf("click filesPanel button to close: %v", err)
	}
	if a.filesPanelOpen() {
		t.Fatal("files panel should be closed after click")
	}
	until(t, tt, "files panel animated closed", func() bool {
		return a.filesPanelSlotW == 0 && !a.filesPanelAnimating
	})
	tt.Frame()

	gitLogRect, ok := tt.Find(gitLogLabel)
	if !ok {
		t.Fatalf("gitLog button %q not found after closing files panel", gitLogLabel)
	}
	panelRect, ok := tt.Find(panelBtnLabel)
	if !ok {
		t.Fatalf("filesPanel button %q not found after closing files panel", panelBtnLabel)
	}
	if gitLogRect.X+gitLogRect.W > panelRect.X-1 {
		t.Fatalf("gitLog button overlaps filesPanel button after close: gitLog=%+v panelBtn=%+v", gitLogRect, panelRect)
	}
	// 再显式 markDirty 重建标签栏，gitLog 坐标应严格 0px 漂移（说明动画落定时已精确留位，不存在滞后）
	a.markDirty()
	tt.Frame()
	gitLogAfterDirty, _ := tt.Find(gitLogLabel)
	assertRectClose(t, "gitLog/after-close-markDirty", gitLogAfterDirty, gitLogRect, true, true, true, true)

	// 再次展开文件栏后（同样不额外 markDirty），留位应自动归零，不越过文件栏边界且与 markDirty 后坐标严格一致。
	if err := tt.Click(panelBtnLabel); err != nil {
		t.Fatalf("click filesPanel button to reopen: %v", err)
	}
	until(t, tt, "files panel animated open", func() bool {
		return a.filesPanelShown >= 0.99 && !a.filesPanelAnimating
	})
	tt.Frame()

	gitLogOpen, ok := tt.Find(gitLogLabel)
	if !ok {
		t.Fatal("gitLog button not found after reopening files panel")
	}
	panelBox := a.filesPanelRef.Bounds()
	if panelBox.W <= 0 {
		t.Fatalf("invalid filesPanelRef bounds: %+v", panelBox)
	}
	if gitLogOpen.X+gitLogOpen.W > panelBox.X {
		t.Fatalf("gitLog button crosses into files panel: gitLog=%+v panel=%+v", gitLogOpen, panelBox)
	}
	a.markDirty()
	tt.Frame()
	gitLogOpenAfterDirty, _ := tt.Find(gitLogLabel)
	assertRectClose(t, "gitLog/after-reopen-markDirty", gitLogOpenAfterDirty, gitLogOpen, true, true, true, true)
}

// TestCompareMultiSelectAggregatesFilesAndDiffSpecs 验证分支比较页多选提交时，
// 右侧面板聚合展示全部选中提交的改动文件与准确 Diff 范围（含连续多选、A+D 抵消、非连续 ⌘ 多选与取消多选回退）。
func TestCompareMultiSelectAggregatesFilesAndDiffSpecs(t *testing.T) {
	a := previewApp(t)
	root := gitWorkspace(t, a)
	w := a.workspace(a.selected)
	writeCommit := func(msg string, ops func()) string {
		t.Helper()
		ops()
		gitRun(t, root, "add", "-A")
		gitRun(t, root, "commit", "-m", msg)
		return gitRun(t, root, "rev-parse", "HEAD")
	}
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

	// main 基线包含 base.ts 和 other.ts
	writeCommit("chore: base", func() {
		writeFile("base.ts", "base\n")
		writeFile("other.ts", "v1\n")
	})
	gitRun(t, root, "checkout", "-b", "feature")
	c1 := writeCommit("feat: add route and index", func() {
		writeFile("route.ts", "export const route = 1\n")
		writeFile("index.tsx", "v1\n")
	})
	c2 := writeCommit("fix: patch index and add helper", func() {
		writeFile("index.tsx", "v2\n")
		writeFile("helper.ts", "export const h = 1\n")
	})
	c3 := writeCommit("chore: temp and touch other", func() {
		writeFile("temp.ts", "tmp\n")
		writeFile("other.ts", "v2\n")
	})
	c4 := writeCommit("feat: drop temp and add final", func() {
		if err := os.Remove(filepath.Join(root, "temp.ts")); err != nil {
			t.Fatal(err)
		}
		writeFile("final.ts", "done\n")
	})
	gitRun(t, root, "checkout", "main")

	tt := newTester(a.build, 1280, 820)
	v := a.filesFor(w)
	until(t, tt, "git status ready", func() bool { return v.git != nil && v.git.status != nil })

	a.openCompare(w, "feature", "main", false)
	a.markDirty()
	var cd *compareDoc
	until(t, tt, "compare loaded", func() bool {
		if v.cur != nil && v.cur.comp != nil && len(v.cur.comp.onlyOther) == 4 {
			cd = v.cur.comp
			return true
		}
		return false
	})
	settle(tt)

	filePaths := func(files []gitx.FileChange) []string {
		out := make([]string, len(files))
		for i, f := range files {
			out[i] = f.Path
		}
		slices.Sort(out)
		return out
	}

	// 1. 连续多选 c1 + c2（先点 c2 再 ⌘ 点 c1，复现截图场景）
	if err := tt.Click("fix: patch index and add helper"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c2 single loaded", func() bool { return cd.commit != nil && cd.commit.info.Hash == c2 && cd.commit.files != nil })
	tt.HoldModifiers(ui.Cmd)
	err := tt.Click("feat: add route and index")
	tt.HoldModifiers(0)
	if err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c1+c2 multi loaded", func() bool {
		return cd.commit != nil && len(cd.commit.commits) == 2 && cd.commit.files != nil
	})
	settle(tt)

	m := locales.In("zh-Hans")
	if !tt.HasText(m.CompareSelectedCommits(2)) {
		t.Fatalf("missing multi-commit header %q in %v", m.CompareSelectedCommits(2), tt.Texts())
	}
	wantC12 := []string{"helper.ts", "index.tsx", "route.ts"}
	if got := filePaths(cd.commit.files); !slices.Equal(got, wantC12) {
		t.Fatalf("c1+c2 combined files = %v, want %v", got, wantC12)
	}
	for _, sp := range cd.commit.diffSpecs() {
		if sp.newRev != c2 || sp.oldRev != "" {
			t.Fatalf("unexpected c1+c2 diffSpec for %s: %+v", sp.rel, sp)
		}
	}

	// ⌘ 取消选中 c2 后，右侧应平滑回退为仅显示 c1 的单提交视图（不再包含 helper.ts）
	tt.HoldModifiers(ui.Cmd)
	err = tt.Click("fix: patch index and add helper")
	tt.HoldModifiers(0)
	if err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c1 single fallback loaded", func() bool {
		return cd.commit != nil && len(cd.commit.commits) == 0 && cd.commit.info.Hash == c1 && cd.commit.files != nil
	})
	if got := filePaths(cd.commit.files); !slices.Equal(got, []string{"index.tsx", "route.ts"}) {
		t.Fatalf("after unselecting c2, files = %v, want [index.tsx route.ts]", got)
	}

	// 2. 连续多选 c3 + c4：temp.ts 新增后又删除应抵消，仅剩 final.ts 与 other.ts
	if err := tt.Click("chore: temp and touch other"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c3 single loaded", func() bool { return cd.commit != nil && cd.commit.info.Hash == c3 && cd.commit.files != nil })
	tt.HoldModifiers(ui.Shift)
	err = tt.Click("feat: drop temp and add final")
	tt.HoldModifiers(0)
	if err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c3+c4 net loaded", func() bool {
		return cd.commit != nil && len(cd.commit.commits) == 2 && cd.commit.files != nil
	})
	if got := filePaths(cd.commit.files); !slices.Equal(got, []string{"final.ts", "other.ts"}) {
		t.Fatalf("c3+c4 net files = %v, want [final.ts other.ts] (temp.ts should cancel out)", got)
	}
	for _, sp := range cd.commit.diffSpecs() {
		if sp.rel == "other.ts" && (sp.oldRev != c2 || sp.newRev != c4) {
			t.Fatalf("other.ts range spec = %+v, want oldRev=%s newRev=%s", sp, c2, c4)
		}
	}

	// 3. 非连续 ⌘ 多选 c1 + c4（跳过 c2、c3）：仅包含 c1 与 c4 的文件，不混入 c2 的 helper.ts 或 c3 的 other.ts
	if err := tt.Click("feat: add route and index"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c1 single ready", func() bool { return cd.commit != nil && cd.commit.info.Hash == c1 && cd.commit.files != nil })
	tt.HoldModifiers(ui.Cmd)
	err = tt.Click("feat: drop temp and add final")
	tt.HoldModifiers(0)
	if err != nil {
		t.Fatal(err)
	}
	until(t, tt, "c1+c4 non-contiguous loaded", func() bool {
		return cd.commit != nil && len(cd.commit.commits) == 2 && cd.commit.files != nil
	})
	wantNonContig := []string{"final.ts", "index.tsx", "route.ts", "temp.ts"}
	if got := filePaths(cd.commit.files); !slices.Equal(got, wantNonContig) {
		t.Fatalf("c1+c4 non-contiguous files = %v, want %v", got, wantNonContig)
	}
	specByRel := map[string]diffSpec{}
	for _, sp := range cd.commit.diffSpecs() {
		specByRel[sp.rel] = sp
	}
	if sp := specByRel["route.ts"]; sp.newRev != c1 || sp.oldRev != "" {
		t.Fatalf("non-contiguous route.ts spec = %+v, want c1 only", sp)
	}
	if sp := specByRel["final.ts"]; sp.newRev != c4 || sp.oldRev != "" {
		t.Fatalf("non-contiguous final.ts spec = %+v, want c4 only", sp)
	}
	if sp := specByRel["temp.ts"]; sp.newRev != c4 || sp.oldRev != c3 {
		t.Fatalf("non-contiguous temp.ts spec = %+v, want c3->c4", sp)
	}
}

// TestMergeMultiCommitFilesStatusFolding 验证远端/通用多提交状态折叠（重命名链、A+D 抵消、D+A 还原等）。
func TestMergeMultiCommitFilesStatusFolding(t *testing.T) {
	now := time.Now()
	commits := []gitx.CommitInfo{
		{Hash: "1111111aaaa", Parents: []string{"0000000base"}, Subject: "c1", Time: now},
		{Hash: "2222222bbbb", Parents: []string{"1111111aaaa"}, Subject: "c2", Time: now},
		{Hash: "3333333cccc", Parents: []string{"2222222bbbb"}, Subject: "c3", Time: now},
	}
	perCommit := [][]gitx.FileChange{
		{
			{Status: 'A', Path: "ephemeral.go"},
			{Status: 'A', Path: "created.go"},
			{Status: 'M', Path: "moved.go"},
			{Status: 'R', Orig: "bounce.go", Path: "bounce2.go"},
			{Status: 'D', Path: "reborn.go"},
		},
		{
			{Status: 'D', Path: "ephemeral.go"},
			{Status: 'R', Orig: "created.go", Path: "created_renamed.go"},
			{Status: 'R', Orig: "moved.go", Path: "moved2.go"},
			{Status: 'R', Orig: "bounce2.go", Path: "bounce.go"},
			{Status: 'A', Path: "reborn.go"},
		},
		{
			{Status: 'M', Path: "created_renamed.go"},
			{Status: 'D', Path: "moved2.go"},
		},
	}
	bases := []string{"0000000base", "1111111aaaa", "2222222bbbb"}

	files, specs := mergeMultiCommitFiles("/repo", commits, perCommit, bases, true)
	got := map[string]gitx.FileChange{}
	for _, f := range files {
		got[f.Path] = f
	}
	if _, ok := got["ephemeral.go"]; ok {
		t.Fatalf("A+D ephemeral.go should cancel out: %+v", files)
	}
	if f, ok := got["created_renamed.go"]; !ok || f.Status != 'A' || f.Orig != "" {
		t.Fatalf("A+R+M created_renamed.go = %+v, want Status='A' Orig=''", f)
	}
	if f, ok := got["moved.go"]; !ok || f.Status != 'D' || f.Orig != "" {
		t.Fatalf("M+R+D moved.go = %+v, want Status='D' at orig path", f)
	}
	if f, ok := got["bounce.go"]; !ok || f.Status != 'M' || f.Orig != "" {
		t.Fatalf("R+R back to orig bounce.go = %+v, want Status='M'", f)
	}
	if f, ok := got["reborn.go"]; !ok || f.Status != 'M' {
		t.Fatalf("D+A reborn.go = %+v, want Status='M'", f)
	}
	if len(specs) != len(files) {
		t.Fatalf("specs len %d != files len %d", len(specs), len(files))
	}
	for i, sp := range specs {
		if sp.newRev != "3333333cccc" {
			t.Fatalf("contiguous spec[%d] newRev = %q, want newest", i, sp.newRev)
		}
		if files[i].Status == 'A' && sp.oldRev != "" {
			t.Fatalf("added file spec[%d] oldRev = %q, want empty", i, sp.oldRev)
		}
		if files[i].Status != 'A' && sp.oldRev != "0000000base" {
			t.Fatalf("non-added file spec[%d] oldRev = %q, want base", i, sp.oldRev)
		}
	}
}

// TestTargetCompareMultiSelectAggregatesFiles 验证远端主机分支比较页多选提交时，
// 经 git.commitFiles 聚合多个提交的改动文件并正确设置 Diff 区间。
func TestTargetCompareMultiSelectAggregatesFiles(t *testing.T) {
	a, f, v, _, tt := targetCompareFixture(t, 3)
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

	d := openTargetCompare(t, a, v, tt)
	cd := d.comp
	a.clickCommit(v, cd, cd.onlyOther, cd.onlyOther, c0, 0)
	until(t, tt, "remote c0 loaded", func() bool { return cd.commit != nil && cd.commit.files != nil })
	a.clickCommit(v, cd, cd.onlyOther, cd.onlyOther, c1, ui.Cmd)
	until(t, tt, "remote multi loaded", func() bool {
		return cd.commit != nil && len(cd.commit.commits) == 2 && cd.commit.files != nil
	})
	paths := make([]string, len(cd.commit.files))
	for i, fc := range cd.commit.files {
		paths[i] = fc.Path
	}
	want := []string{"a.go", "b.go", "c.go"}
	if !slices.Equal(paths, want) {
		t.Fatalf("remote multi files = %v, want %v", paths, want)
	}

	// 验证 P1：远端刷新后仅部分已选提交消失（其中消失的恰好是 cd.commit.info = c1），
	// cd.picked 应收敛为空，右侧面板自动切换为仅剩的 c0 单提交视图，而不是置 nil 关闭面板。
	wrapDesktopMethod(t, f, "git.compare", false, func(_ rpc.DesktopCall, q rpc.GitCompareParams) (any, error) {
		return rpc.GitCompareResult{
			Identity: id,
			Current:  q.Current,
			Other:    q.Other,
			CompareRead: gitx.CompareRead{
				CurrentOID:  targetLogCommit(2000).Hash,
				OtherOID:    c0.Hash,
				OnlyCurrent: []gitx.CommitInfo{targetLogCommit(2000)},
				OnlyOther:   []gitx.CommitInfo{c0},
				Baseline:    strings.Repeat("b", 64),
			},
		}, nil
	})
	a.loadCompare(v, d)
	until(t, tt, "remote compare refreshed", func() bool {
		return !cd.loading && len(cd.onlyOther) == 1
	})
	if cd.err != "" || cd.commit == nil {
		t.Fatalf("after partial prune: err=%q commit=%+v picked=%v onlyOther=%d", cd.err, cd.commit, cd.picked, len(cd.onlyOther))
	}
	until(t, tt, "remote partial prune converged to single c0", func() bool {
		return len(cd.commit.commits) == 0 && cd.commit.info.Hash == c0.Hash && cd.commit.files != nil
	})
	if len(cd.picked) != 0 {
		t.Fatalf("expected cd.picked cleared after partial prune to 1 commit, got %v", cd.picked)
	}
	c0Paths := make([]string, len(cd.commit.files))
	for i, fc := range cd.commit.files {
		c0Paths[i] = fc.Path
	}
	if !slices.Equal(c0Paths, []string{"a.go", "b.go"}) {
		t.Fatalf("after pruning c1, single c0 files = %v, want [a.go b.go]", c0Paths)
	}
}

// TestMergeMultiCommitFilesRareBoundaries 验证 P2 罕见折叠边界：非连续 D→M 更新为 M，以及先 D target 后 R old→target 归并为 D old + M target。
func TestMergeMultiCommitFilesRareBoundaries(t *testing.T) {
	now := time.Now()
	commits := []gitx.CommitInfo{
		{Hash: "aaaa1111", Parents: []string{"0000base"}, Subject: "c1", Time: now},
		{Hash: "bbbb2222", Parents: []string{"xxxxmid"}, Subject: "c2", Time: now},
	}
	perCommit := [][]gitx.FileChange{
		{
			{Status: 'D', Path: "ghost.go"},
			{Status: 'D', Path: "target.go"},
			{Status: 'M', Path: "old.go"},
		},
		{
			{Status: 'M', Path: "ghost.go"},
			{Status: 'R', Orig: "old.go", Path: "target.go"},
		},
	}
	bases := []string{"0000base", "xxxxmid"}
	files, _ := mergeMultiCommitFiles("/repo", commits, perCommit, bases, false)
	got := map[string]gitx.FileChange{}
	for _, f := range files {
		got[f.Path] = f
	}
	if f := got["ghost.go"]; f.Status != 'M' {
		t.Fatalf("non-contiguous D->M ghost.go = %+v, want M", f)
	}
	if f := got["target.go"]; f.Status != 'M' || f.Orig != "" {
		t.Fatalf("D target + R old->target: target.go = %+v, want M", f)
	}
	if f := got["old.go"]; f.Status != 'D' || f.Orig != "" {
		t.Fatalf("D target + R old->target: old.go = %+v, want D", f)
	}
}

// TestSidebarCollapseUpdatesTopBarInsetWithoutExtraMarkDirty 验证侧栏收起与展开动画落定期间不额外 markDirty，
// 顶栏左侧 barInset 仍通过 sideAnim 实时同步、零滞后。
func TestSidebarCollapseUpdatesTopBarInsetWithoutExtraMarkDirty(t *testing.T) {
	a := previewApp(t)
	_ = gitWorkspace(t, a)
	tt := newTester(a.build, 1280, 760)
	until(t, tt, "sidebar settled open", func() bool {
		return !a.state.SidebarHidden && a.sidebarSlotW > 0 && !a.sidebarAnimating
	})
	settle(tt)

	m := locales.In("zh-Hans")
	tt.Key(ui.Cmd, ui.KeyB)
	tt.Frame()
	until(t, tt, "sidebar animated closed", func() bool {
		return a.sidebarSlotW == 0 && !a.sidebarAnimating
	})
	tt.Frame()

	newTermLabel := m.TabNewTerminal()
	plusBefore, ok := tt.Find(newTermLabel)
	if !ok {
		t.Fatalf("new terminal button %q not found after sidebar collapse", newTermLabel)
	}
	a.markDirty()
	tt.Frame()
	plusAfter, _ := tt.Find(newTermLabel)
	assertRectClose(t, "newTerm/after-sidebar-collapse-markDirty", plusAfter, plusBefore, true, true, true, true)
}
