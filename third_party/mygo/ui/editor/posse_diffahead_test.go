package editor_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// TestPosseCompareTextsLargeAndNoTrailingNewline 验证 >1 MiB / >10,000 行文本经 CompareTexts
// 不会触发上游 full() 里的 nil Buffer.watched 崩溃，且产出的 Hunks 与只读 DiffState 直接比较一致（含末行无换行和忽略空白）。
func TestPosseCompareTextsLargeAndNoTrailingNewline(t *testing.T) {
	var oldB, newB strings.Builder
	// 12,000 行、单行 ~100 字节，总计 >1.2 MiB（双端合计 >2.4 MiB），跨过 diffSyncLines(10000) 和 diffSyncBytes(1 MiB)
	pad := strings.Repeat("abcdefghij", 9)
	for i := range 12000 {
		line := pad + "\n"
		oldB.WriteString(line)
		switch i {
		case 10:
			newB.WriteString("   " + pad + "  \n") // 仅空白差异
		case 6000:
			newB.WriteString("CHANGED_" + line)
		default:
			newB.WriteString(line)
		}
	}
	// 末行差异：旧版带换行，新版末行不带换行
	oldB.WriteString("tail\n")
	newB.WriteString("tail")

	oldStr, newStr := oldB.String(), newB.String()

	for _, ignoreSpace := range []bool{false, true} {
		// 1. 后台预比较不得 panic
		cmp := editor.CompareTexts(oldStr, newStr, ignoreSpace)

		// 2. 通过 UseComparison 喂给只读 DiffState
		stAhead := &editor.DiffState{
			Old:              editor.NewBuffer(oldStr),
			New:              editor.NewBuffer(newStr),
			IgnoreWhitespace: ignoreSpace,
		}
		stAhead.UseComparison(cmp)
		tt := ui.NewTester(func() {
			editor.DiffView(stAhead).Style(style.Size(style.Fill, style.Fill))
		}, 800, 600)
		tt.Frame()
		gotAhead := stAhead.Hunks()

		// 3. 对照组：不预比较、同步直接求 Hunks()（无窗口观察时走同步 compare）
		stDirect := &editor.DiffState{
			Old:              editor.NewBuffer(oldStr),
			New:              editor.NewBuffer(newStr),
			IgnoreWhitespace: ignoreSpace,
		}
		gotDirect := stDirect.Hunks()

		if !slices.Equal(gotAhead, gotDirect) {
			t.Fatalf("ignoreSpace=%v: UseComparison hunks=%+v != direct hunks=%+v", ignoreSpace, gotAhead, gotDirect)
		}
		if ignoreSpace && len(gotAhead) != 2 {
			// 仅 6000 行改动 + 末行无换行差异，第 10 行空白差异须忽略
			t.Fatalf("ignoreSpace=true: got %d hunks %+v, want 2", len(gotAhead), gotAhead)
		}
		if !ignoreSpace && len(gotAhead) != 3 {
			// 第 10 行空白差异 + 第 6000 行改动 + 末行无换行差异
			t.Fatalf("ignoreSpace=false: got %d hunks %+v, want 3", len(gotAhead), gotAhead)
		}

		// 4. 切换 IgnoreWhitespace 须重新比较，不得继续沿用旧结果
		stAhead.IgnoreWhitespace = !ignoreSpace
		stAhead.Refresh()
		tt.Frame()
		deadline := time.Now().Add(5 * time.Second)
		for stAhead.Comparing() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
			tt.Frame()
		}
		if stAhead.Comparing() {
			t.Fatalf("ignoreSpace=%v: toggled comparison did not finish", ignoreSpace)
		}
		gotToggled := stAhead.Hunks()
		wantToggled := 3
		if !ignoreSpace {
			wantToggled = 2
		}
		if len(gotToggled) != wantToggled {
			t.Fatalf("toggling IgnoreWhitespace did not recompute hunks: before=%d after=%d want=%d", len(gotAhead), len(gotToggled), wantToggled)
		}
	}
}
