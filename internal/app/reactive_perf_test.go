package app

import (
	"fmt"
	"testing"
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
