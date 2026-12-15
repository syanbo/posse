package app

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// BenchmarkReactiveHotPaths 衡量高频刷新路径（内存轮询、用量状态、文件/Git 刷新、双窗并行、讨论流）下的
// 帧耗时与内存分配，用于验证 mygo 1.0 细粒度信号改造前后的真实运行时收益。
func BenchmarkReactiveHotPaths(b *testing.B) {
	b.Run("IdleMemoryTick", func(b *testing.B) {
		a := previewApp(b)
		tt := newTester(a.build, 1200, 760)
		tt.Frame()
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			a.selfKB = int64(80*1024 + (i%50)*1024)
			a.markMemoryDirty()
			tt.Frame()
		}
	})

	b.Run("UsageStatusTick", func(b *testing.B) {
		a := previewApp(b)
		tt := newTester(a.build, 1200, 760)
		tt.Frame()
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if a.daemon.Usage != nil && len(a.daemon.Usage.Usages) > 0 && len(a.daemon.Usage.Usages[0].Windows) > 0 {
				a.daemon.Usage.Usages[0].Windows[0].Percent = float64(40 + i%50)
			}
			a.markStatusDirty()
			tt.Frame()
		}
	})

	b.Run("FilesPanelRefresh", func(b *testing.B) {
		a := previewApp(b)
		w := a.workspace(a.selected)
		if w != nil {
			a.openFilesPanel(w, 0)
		}
		tt := newTester(a.build, 1200, 760)
		tt.Frame()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			a.markFilesDirty()
			tt.Frame()
		}
	})

	b.Run("TwoWindowsIdleMemoryTick", func(b *testing.B) {
		a := previewApp(b)
		a.settings.open = true
		a.settings.route = settingsRouteAppearance
		ttMain := newTester(a.build, 1200, 760)
		ttSettings := newTester(a.settingsWindowView, 880, 650)
		ttMain.Frame()
		ttSettings.Frame()
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			a.selfKB = int64(80*1024 + (i%50)*1024)
			a.markMemoryDirty()
			ttMain.Frame()
			ttSettings.Frame()
		}
	})

	b.Run("DiscussionStreamTick", func(b *testing.B) {
		a := previewApp(b)
		previewDiscussion(a)
		tt := newTester(a.build, 1200, 760)
		tt.Frame()
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if d := a.disc.d; d != nil && len(d.msgs) > 0 {
				d.msgs[len(d.msgs)-1].Body = fmt.Sprintf("streaming chunk %d", i)
			}
			a.markDiscDirty()
			tt.Frame()
		}
	})
}

func TestFineGrainedSignalIsolation(t *testing.T) {
	a := previewApp(t)
	a.settings.open = true
	a.settings.route = settingsRouteAppearance
	ttMain := newTester(a.build, 1200, 760)
	ttSettings := newTester(a.settingsWindowView, 880, 650)
	ttMain.Frame()
	ttSettings.Frame()

	// 1. 内存变动：底栏文本原地更新，不触发主窗 frameSeq 与独立设置窗重建。
	beforeSeq := a.frameSeq
	a.selfKB += 10 * 1024
	wantMB := mb(a.memoryTotalKB())
	a.markMemoryDirty()
	ttMain.Frame()
	ttSettings.Frame()
	if !ttMain.HasText(wantMB) {
		t.Fatalf("expected updated memory text %q in status bar", wantMB)
	}
	if a.frameSeq != beforeSeq {
		t.Fatalf("markMemoryDirty triggered full syncFrame: before=%d after=%d", beforeSeq, a.frameSeq)
	}

	// 2. 用量变动：仅刷新底栏状态区，不触发全量 syncFrame。
	if a.daemon.Usage != nil && len(a.daemon.Usage.Usages) > 0 && len(a.daemon.Usage.Usages[0].Windows) > 0 {
		a.daemon.Usage.Usages[0].Windows[0].Percent = 73
		a.markStatusDirty()
		ttMain.Frame()
		if !ttMain.HasText("73%") {
			t.Fatal("expected updated usage 73% in status bar")
		}
		if a.frameSeq != beforeSeq {
			t.Fatalf("markStatusDirty triggered full syncFrame: before=%d after=%d", beforeSeq, a.frameSeq)
		}
	}

	// 3. 讨论流式更新：仅刷新当前讨论页，不触发全量 syncFrame。
	previewDiscussion(a)
	a.disc.d.follow = true
	a.markDirty()
	ttMain.Frame()
	discSeq := a.frameSeq
	a.disc.d.msgs[len(a.disc.d.msgs)-1].Body = "fine-grained-stream-token-ok"
	a.markDiscDirty()
	ttMain.Frame()
	if !ttMain.HasText("fine-grained-stream-token-ok") {
		t.Fatal("expected updated discussion body after markDiscDirty")
	}
	if a.frameSeq != discSeq {
		t.Fatalf("markDiscDirty triggered full syncFrame: before=%d after=%d", discSeq, a.frameSeq)
	}
}

func TestSamePollCoreClassification(t *testing.T) {
	base := &pollResult{
		running:  2,
		daemonMB: "50 MB",
		selfMB:   "120 MB",
		totalMB:  "170 MB",
		daemonKB: 50 * 1024,
		selfKB:   120 * 1024,
		projects: []project{{ID: "p1", Name: "Posse"}},
	}
	memDiff := *base
	memDiff.selfKB = 125 * 1024
	memDiff.selfMB = "125 MB"
	memDiff.totalMB = "175 MB"
	memDiff.running = 3
	if !samePollCore(base, &memDiff) {
		t.Fatal("memory/running-only change should satisfy samePollCore")
	}
	projDiff := *base
	projDiff.projects = []project{{ID: "p1", Name: "Posse2"}}
	if samePollCore(base, &projDiff) {
		t.Fatal("project change must not satisfy samePollCore")
	}
}

// TestPerfGripDragUsesLayoutSignalWithoutFullRebuild 验证侧栏与文件栏拖拽把手仅推进 layoutSig，
// 拖动期间零 frameSeq 递增（不重建侧栏、导航栏、标签栏与文件栏）。
func TestPerfGripDragUsesLayoutSignalWithoutFullRebuild(t *testing.T) {
	a := previewApp(t)
	_ = filesWorkspace(t, a)
	w := a.workspace(a.selected)
	if w == nil {
		t.Fatal("missing selected workspace")
	}
	a.openFilesPanel(w, sideFiles)
	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(w)
	until(t, tt, "files panel ready", func() bool {
		return v.list != nil && !v.poll.busy && v.repos.scanned && !v.repos.scanning && v.git != nil && v.git.status != nil && !v.git.poll.busy
	})
	settle(tt)
	a.runPending()
	tt.Frame()

	// 1. 拖动侧栏把手：整个按住拖动期间零 frameSeq/rev 递增，仅松手 saveState 持久化一次。
	beforeSeq := a.frameSeq
	beforeRev := a.sigs.ensure().Peek()
	sideX := navigationWidth() + a.sidebarWidth()
	startSideW := a.sidebarWidth()
	tt.MoveTo(ui.Point{X: sideX, Y: 300})
	tt.Press(ui.Point{X: sideX, Y: 300}, 0)
	for dx := float32(10); dx <= 50; dx += 10 {
		tt.MoveTo(ui.Point{X: sideX + dx, Y: 300})
		tt.Frame()
	}
	if a.frameSeq != beforeSeq || a.sigs.ensure().Peek() != beforeRev {
		t.Fatalf("sidebar grip drag triggered full rebuild during PointerMove: seq %d->%d rev %d->%d",
			beforeSeq, a.frameSeq, beforeRev, a.sigs.ensure().Peek())
	}
	tt.Release(ui.Point{X: sideX + 50, Y: 300})
	tt.Frame()
	if got := a.sidebarWidth(); got != startSideW+50 {
		t.Fatalf("sidebarWidth after drag = %v, want %v", got, startSideW+50)
	}

	// 2. 拖动文件栏把手：整个按住拖动期间零 frameSeq/rev 递增。
	beforeSeq = a.frameSeq
	beforeRev = a.sigs.ensure().Peek()
	startFilesW := a.filesPanelWidth()
	filesX := 1200 - startFilesW
	tt.MoveTo(ui.Point{X: filesX, Y: 300})
	tt.Press(ui.Point{X: filesX, Y: 300}, 0)
	for dx := float32(10); dx <= 40; dx += 10 {
		tt.MoveTo(ui.Point{X: filesX - dx, Y: 300})
		tt.Frame()
	}
	if a.frameSeq != beforeSeq || a.sigs.ensure().Peek() != beforeRev {
		t.Fatalf("files panel grip drag triggered full rebuild during PointerMove: seq %d->%d rev %d->%d",
			beforeSeq, a.frameSeq, beforeRev, a.sigs.ensure().Peek())
	}
	tt.Release(ui.Point{X: filesX - 40, Y: 300})
	tt.Frame()
	if got := a.filesPanelWidth(); got != startFilesW+40 {
		t.Fatalf("filesPanelWidth after drag = %v, want %v", got, startFilesW+40)
	}
}

// TestPerfSidebarAndRightPanelAnimationsNoRebuild 验证侧栏滑移与右侧面板滑移期间不触发整窗重建，
// 且终端 ResizeDeferred 在动画推进期实时置真、落定后置假。
func TestPerfSidebarAndRightPanelAnimationsNoRebuild(t *testing.T) {
	a := previewApp(t)
	tt := newTester(a.build, 1200, 760)
	settle(tt)

	// 1. 收起侧栏：切换瞬间产生一次 markDirty，后续滑移动画帧零 frameSeq 递增且实时同步 paneResizeDeferred。
	a.state.SidebarHidden = true
	a.markDirty()
	tt.Frame()
	seqAfterToggle := a.frameSeq
	sawMidSlide := false
	sawDeferred := false
	for range 8 {
		pass(tt, 25*time.Millisecond)
		tt.Frame()
		if a.sidebarSlotW > 8 && a.sidebarSlotW < a.sidebarWidth() {
			sawMidSlide = true
			if a.paneResizeDeferred() {
				sawDeferred = true
			}
		}
	}
	settle(tt)
	if !sawMidSlide || !sawDeferred {
		t.Fatalf("expected mid-slide deferred state: mid=%v deferred=%v", sawMidSlide, sawDeferred)
	}
	if a.paneResizeDeferred() {
		t.Fatal("paneResizeDeferred stayed true after sidebar slide settled")
	}
	if a.frameSeq != seqAfterToggle {
		t.Fatalf("sidebar slide animation triggered full rebuilds: seq %d->%d", seqAfterToggle, a.frameSeq)
	}

	// 2. 打开右侧面板（速查）：先让首帧异步数据加载稳定，再验证关闭与再次展开的滑移中间帧零整窗重建。
	a.state.RightPanel = panelCheat
	a.markDirty()
	settle(tt)
	a.runPending()
	tt.Frame()
	a.state.RightPanel = ""
	a.markDirty()
	tt.Frame()
	seqPanel := a.frameSeq
	for range 8 {
		pass(tt, 25*time.Millisecond)
		tt.Frame()
	}
	if a.frameSeq != seqPanel {
		t.Fatalf("right panel slide animation triggered full rebuilds: seq %d->%d", seqPanel, a.frameSeq)
	}
}

// TestPerfEditorTypingSkipsRedundantFullRebuild 验证代码编辑器仅在未保存态翻转时触发整窗刷新，
// 后续连续敲字零整窗 markDirty。
func TestPerfEditorTypingSkipsRedundantFullRebuild(t *testing.T) {
	a := previewApp(t)
	dir := filesWorkspace(t, a)
	path := filepath.Join(dir, "main.go")
	w := a.workspace(a.selected)
	a.openFile(w, path, 0, [2]int{})
	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(w)
	until(t, tt, "doc and git ready", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil &&
			v.repos.scanned && !v.repos.scanning && v.git != nil && v.git.status != nil && !v.git.poll.busy
	})
	settle(tt)
	a.runPending()
	tt.Frame()

	// 显式聚焦编辑器，再执行第 1 次编辑（clean -> dirty）：允许触发一次整窗刷新以更新脏点与保存按钮。
	d := v.cur
	if eb := d.edRef.Bounds(); eb.W > 0 && eb.H > 0 {
		tt.ClickAt(ui.Point{X: eb.X + eb.W/2, Y: eb.Y + eb.H/2})
		tt.Frame()
	}
	tt.Type("a")
	tt.Frame()
	tt.Frame()
	if !d.isModified() {
		t.Fatal("expected document to become modified after first edit")
	}
	tt.Frame()

	// 后续连续编辑（已处于 dirty 态）：不应再触发整窗 markDirty。
	beforeSeq := a.frameSeq
	beforeRev := a.sigs.ensure().Peek()
	for range 20 {
		tt.Type("x")
		tt.Frame()
	}
	if a.frameSeq != beforeSeq || a.sigs.ensure().Peek() != beforeRev {
		t.Fatalf("subsequent editor edits triggered full rebuild: seq %d->%d rev %d->%d",
			beforeSeq, a.frameSeq, beforeRev, a.sigs.ensure().Peek())
	}
}

// TestPerfExecDurationViewLocalTickAndCleanup 验证讨论页进行中轮次的耗时组件仅局部刷新，
// 不推进全局 rev 或 discRev，卸载后定时器立即停止。
func TestPerfExecDurationViewLocalTickAndCleanup(t *testing.T) {
	a := previewApp(t)
	started := time.Now().Add(-5 * time.Second)
	exec := discExec{ID: "x1", State: "running", StartedAt: &started}
	show := ui.NewSignal(true)
	tt := newTester(func() {
		ui.Show(show.Get, func() {
			execDurationView(exec)
		})
	}, 200, 60)
	tt.Frame()

	beforeRev := a.sigs.ensure().Peek()
	beforeDisc := a.sigs.discSig().Peek()
	pass(tt, 2500*time.Millisecond)
	tt.Frame()
	if a.sigs.ensure().Peek() != beforeRev || a.sigs.discSig().Peek() != beforeDisc {
		t.Fatalf("execDurationView tick bumped app signals: rev %d->%d disc %d->%d",
			beforeRev, a.sigs.ensure().Peek(), beforeDisc, a.sigs.discSig().Peek())
	}

	// 卸载后继续推进时钟不应 panic 或触发任何信号。
	show.Set(false)
	tt.Frame()
	pass(tt, 3*time.Second)
	tt.Frame()
}

// TestPerfIdleGitPollNoDirtyBump 验证本地 Git 状态未变化时，轮询结果零刷脏（不推进 rev 与 filesRev）。
func TestPerfIdleGitPollNoDirtyBump(t *testing.T) {
	a := previewApp(t)
	_ = filesWorkspace(t, a)
	w := a.workspace(a.selected)
	a.openFilesPanel(w, sideChanges)
	tt := newTester(a.build, 1200, 760)
	v := a.filesFor(w)
	until(t, tt, "git scanned and polled", func() bool {
		return v.repos.scanned && v.git != nil && v.git.status != nil && !v.git.poll.busy
	})
	settle(tt)

	// 再次轮询完全相同的仓库状态：应零刷脏。
	beforeRev := a.sigs.ensure().Peek()
	beforeFiles := a.sigs.filesSig().Peek()
	v.git.poll.busy = true
	a.pollRepo(v.git, true)
	deadline := time.Now().Add(5 * time.Second)
	for v.git.poll.busy {
		if time.Now().After(deadline) {
			t.Fatal("idle git poll did not finish")
		}
		a.runPending()
		time.Sleep(time.Millisecond)
	}
	tt.Frame()
	if a.sigs.ensure().Peek() != beforeRev || a.sigs.filesSig().Peek() != beforeFiles {
		t.Fatalf("idle git poll bumped signals with no repo change: rev %d->%d files %d->%d",
			beforeRev, a.sigs.ensure().Peek(), beforeFiles, a.sigs.filesSig().Peek())
	}
}

// TestPerfDiscStructHashDetectsNonBodyChanges 验证讨论页结构指纹在仅流式更新正文时不变，
// 但在缩略图解码、过程事件新增、跳转高亮到期、执行终端就绪与成员配置变动时都能即时感知。
func TestPerfDiscStructHashDetectsNonBodyChanges(t *testing.T) {
	a := previewApp(t)
	previewDiscussion(a)
	room := a.disc.d.key
	d := a.disc.d

	base := a.discStructHash(room)
	// 纯流式正文变更：结构指纹必须不变（由消息内部响应式文本原地刷新）。
	d.msgs[len(d.msgs)-1].Body = "streaming chunk 1"
	if got := a.discStructHash(room); got != base {
		t.Fatalf("streaming body change altered discStructHash: %x -> %x", base, got)
	}

	// 1. 缩略图版本号变化
	a.discThumbs.ver++
	if got := a.discStructHash(room); got == base {
		t.Fatal("discThumbs.ver bump did not alter discStructHash")
	}
	base = a.discStructHash(room)

	// 2. 展开过程面板事件数增长（map 长度不变）
	a.disc.traceData = map[string]discExecTrace{
		"x1": {ExecID: "x1", EventCount: 1, Summary: discExecTraceSummary{Tools: 1}},
	}
	base = a.discStructHash(room)
	td := a.disc.traceData["x1"]
	td.EventCount = 2
	td.Summary.Tools = 2
	a.disc.traceData["x1"] = td
	if got := a.discStructHash(room); got == base {
		t.Fatal("traceData EventCount growth did not alter discStructHash")
	}

	// 3. 跳转高亮过期
	a.disc.flash = "m1"
	a.disc.flashAt = time.Now()
	base = a.discStructHash(room)
	a.disc.flashAt = time.Now().Add(-3 * time.Second)
	if got := a.discStructHash(room); got == base {
		t.Fatal("flash highlight expiry did not alter discStructHash")
	}

	// 4. 执行项 Terminal 挂上（显示「打开终端」）
	base = a.discStructHash(room)
	x := d.execs["x3"]
	x.Terminal = true
	d.execs["x3"] = x
	if got := a.discStructHash(room); got == base {
		t.Fatal("exec Terminal flag change did not alter discStructHash")
	}

	// 5. 成员待生效配置标记变化
	base = a.discStructHash(room)
	d.members[0].ApplyPending = true
	if got := a.discStructHash(room); got == base {
		t.Fatal("member ApplyPending change did not alter discStructHash")
	}
}
