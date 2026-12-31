package app

import (
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/gitx"
	"posse/internal/history"
)

// 连续的工具调用折成一行，点开后逐条列出；命中搜索的工具消息所在的组自动展开
func TestTranscriptToolRuns(t *testing.T) {
	d := &historyDetail{Messages: []history.Message{
		{Seq: 0, Role: "user", Text: "q"},
		{Seq: 1, Role: "tool", Text: "ls"},
		{Seq: 2, Role: "tool", Text: "cat"},
		{Seq: 3, Role: "assistant", Text: "a"},
		{Seq: 4, Role: "tool", Text: "grep"},
	}}
	kinds := func(items []transcriptItem) string {
		var s string
		for _, it := range items {
			if it.tools != nil {
				s += fmt.Sprintf("[%d]", len(it.tools))
			} else {
				s += it.msg.Role[:1]
			}
		}
		return s
	}
	if got := kinds(d.visible(-1)); got != "u[2]a[1]" {
		t.Fatalf("collapsed %s", got)
	}
	if got := kinds(d.visible(4)); got != "u[2]a[1]t" {
		t.Fatalf("hit opens its run: %s", got)
	}
	d.opened, d.openedV = map[int]bool{1: true}, 1
	if got := kinds(d.visible(-1)); got != "u[2]tta[1]" {
		t.Fatalf("opened run %s", got)
	}
}

// 代码块的复制按钮把代码放进剪贴板
func TestCodeBlockCopy(t *testing.T) {
	blocks := parseMarkdown("看这段：\n\n```go\nfunc main() {}\n```\n")
	if len(blocks) != 2 || blocks[1].lang != "go" {
		t.Fatalf("blocks %+v", blocks)
	}
	tt := newTester(func() {
		ui.Column().Children(func() { mdView{}.page(blocks) })
	}, 600, 300)
	tt.Frame()
	// 复制按钮照 GitHub 悬停在代码块上才出来
	if tt.HasText("复制代码") {
		t.Fatal("copy button shown without hover")
	}
	r, ok := tt.Find("func main() {}")
	if !ok {
		t.Fatal("code missing")
	}
	tt.MoveTo(ui.Point{X: r.X + 4, Y: r.Y + 4})
	tt.Frame()
	if err := tt.Click("复制代码"); err != nil {
		t.Fatal(err)
	}
	if tt.Clipboard() != "func main() {}" {
		t.Fatalf("clipboard %q", tt.Clipboard())
	}
}

// 渐隐只画在还有内容的那一边：在顶部时上边不画，滚到底后下边不画
func TestFadeEdges(t *testing.T) {
	s := ui.NewScrollState()
	items := make([]int, 100)
	for i := range items {
		items[i] = i
	}
	var list *ui.ListElement[int, int]
	bg := style.Hex("#FFFFFF")
	red := style.Hex("#FF0000")
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(bg)).Children(func() {
			list = ui.List(items, func(i int) int { return i }, func(i int, _ ui.ListRow) {
				ui.Box().Style(style.Height(30), style.Background(red))
			})
			fadeEdges(list.TrackScroll(s).Style(style.Grow(1)), s, bg)
		})
	}, 200, 300)
	tt.Frame()
	tt.Frame()
	px := func(y int) (r, g uint8) {
		img := tt.Image()
		c := img.RGBAAt(100*img.Rect.Dx()/200, y*img.Rect.Dy()/300)
		return c.R, c.G
	}
	if r, g := px(1); r < 240 || g > 20 {
		t.Fatalf("top faded at the top: r=%d g=%d", r, g)
	}
	if _, g := px(298); g < 200 {
		t.Fatalf("bottom not faded: g=%d", g)
	}
	list.ScrollToEnd()
	tt.Frame()
	tt.Frame()
	if _, g := px(1); g < 200 {
		t.Fatalf("top not faded at the end: g=%d", g)
	}
	if r, g := px(298); r < 240 || g > 20 {
		t.Fatalf("bottom faded at the end: r=%d g=%d", r, g)
	}
}

// 横向渐隐只画在还有溢出内容的一侧：开头只渐隐右边，滚到中间两边都渐隐，滚到末尾只渐隐左边，内容放得下时两边都不画。
func TestFadeHorizontalEdges(t *testing.T) {
	s := ui.NewScrollState()
	bg := style.Hex("#FFFFFF")
	red := style.Hex("#FF0000")
	contentW := ui.NewSignal[float32](600)
	tt := newTester(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(bg)).Children(func() {
			fadeHorizontalEdges(
				ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(200), style.Height(40)).Key("h").TrackScroll(s).Scrollbars(false),
				s, bg,
			).Children(func() {
				ui.Dynamic(func() {
					ui.Box().Style(style.Width(contentW.Get()), style.Height(40), style.NoShrink(true), style.Background(red))
				})
			})
		})
	}, 200, 40)
	tt.Frame()
	tt.Frame()
	px := func(x int) (r, g uint8) {
		img := tt.Image()
		c := img.RGBAAt(x*img.Rect.Dx()/200, 20*img.Rect.Dy()/40)
		return c.R, c.G
	}
	// 最左端：左边不渐隐（纯红），右边渐隐（趋近白底）
	if r, g := px(1); r < 240 || g > 20 {
		t.Fatalf("left faded at start: r=%d g=%d", r, g)
	}
	if _, g := px(198); g < 200 {
		t.Fatalf("right not faded at start: g=%d", g)
	}
	// 滚到中间：左右两边都渐隐
	s.ScrollTo(120, 0)
	tt.Frame()
	tt.Frame()
	if _, g := px(1); g < 200 {
		t.Fatalf("left not faded in middle: g=%d", g)
	}
	if _, g := px(198); g < 200 {
		t.Fatalf("right not faded in middle: g=%d", g)
	}
	// 滚到最右端：左边渐隐，右边不渐隐（纯红）
	s.ScrollTo(s.MaxX(), 0)
	tt.Frame()
	tt.Frame()
	if _, g := px(1); g < 200 {
		t.Fatalf("left not faded at end: g=%d", g)
	}
	if r, g := px(198); r < 240 || g > 20 {
		t.Fatalf("right faded at end: r=%d g=%d", r, g)
	}
	// 内容没溢出时两边都不画渐隐
	contentW.Set(160)
	s.ScrollTo(0, 0)
	tt.Frame()
	tt.Frame()
	if r, g := px(1); r < 240 || g > 20 {
		t.Fatalf("left faded without overflow: r=%d g=%d", r, g)
	}
	if r, g := px(158); r < 240 || g > 20 {
		t.Fatalf("right faded without overflow: r=%d g=%d", r, g)
	}
}

// 真实工作区标签栏溢出时左右两侧随滚动状态渐隐，且按工作区分栏独立保存滚动位置。
func TestTabStripHorizontalFade(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.selected = "w1"
	a.workspaces[0].Terminals = []terminalInfo{
		{ID: "t1", Agent: "antigravity", Name: "Incident Triage Alpha", Running: true, Lark: true, AgentState: state("idle")},
		{ID: "t2", Agent: "claude", Name: "UI Redesign Optimization", Running: true, AgentState: state("working")},
		{ID: "t3", Agent: "codex", Name: "Database Migration Plan", Running: true, AgentState: state("idle")},
		{ID: "t4", Agent: "antigravity", Name: "Works Incident Triage Followup", Running: true, Lark: true, AgentState: state("idle")},
		{ID: "t5", Agent: "grok", Name: "Release Packaging Checklist", Running: true, AgentState: state("idle")},
		{ID: "t6", Agent: "claude", Name: "Performance Benchmark Suite", Running: true, AgentState: state("idle")},
	}
	a.activeTerm["w1"] = "t3"
	tt := newPreviewTester(a, true)
	tt.Frame()
	tt.Frame()
	scroll := a.tabScrollState("w1:")
	if scroll.MaxX() <= 0 {
		t.Fatalf("expected overflowing tab strip, got MaxX=%v", scroll.MaxX())
	}
	scroll.ScrollTo(scroll.MaxX()/2, 0)
	tt.Frame()
	tt.Frame()
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "tab-strip-fade-dark.png")
		ttLight := newPreviewTester(a, false)
		ttLight.Frame()
		ttLight.Frame()
		scroll.ScrollTo(scroll.MaxX()/2, 0)
		ttLight.Frame()
		ttLight.Frame()
		savePNG(t, ttLight, "tab-strip-fade-light.png")
	}
}

// 照 Orca：能点的地方是手形指针，对话框里的文字和空白处是箭头。
func TestPointerCursor(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.selected = "w1"
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	at := func(s string) style.CursorShape {
		t.Helper()
		r, ok := tt.Find(s)
		if !ok {
			t.Fatalf("%q missing", s)
		}
		tt.MoveTo(r.Center())
		tt.Frame()
		return tt.Cursor()
	}
	if c := at("zsh"); c != style.CursorPointer {
		t.Errorf("tab cursor = %v", c)
	}
	if c := at("定时任务"); c != style.CursorPointer {
		t.Errorf("sidebar row cursor = %v", c)
	}
	// 拖项目排序时是抓握的手
	r, _ := tt.Find("Chat")
	tt.Press(r.Center(), 0)
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2 + 30})
	tt.Frame()
	if c := tt.Cursor(); c != style.CursorGrabbing {
		t.Errorf("dragging cursor = %v", c)
	}
	tt.Release(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2 + 30})
	tt.Frame()
	a.confirm("关闭 终端？", "里面正在运行的程序会被结束。", "关闭", nil)
	a.markDirty()
	tt.Frame()
	if c := at("里面正在运行的程序会被结束。"); c != style.CursorDefault {
		t.Errorf("dialog text cursor = %v", c)
	}
	if c := at("关闭"); c != style.CursorPointer {
		t.Errorf("dialog button cursor = %v", c)
	}
	tt.MoveTo(ui.Point{X: 5, Y: 700})
	tt.Frame()
	if c := tt.Cursor(); c != style.CursorDefault {
		t.Errorf("backdrop cursor = %v", c)
	}
}

// 加进来的 worktree 记成 folder，但目录不是项目目录：侧栏照样画分支图标。
func TestIsWorktree(t *testing.T) {
	a := &app{byProject: map[string][]workspace{"p": {
		{ID: "m", ProjectID: "p", Kind: "main", Path: "/r"},
		{ID: "f", ProjectID: "p", Kind: "folder", Path: "/r"},
		{ID: "w", ProjectID: "p", Kind: "worktree", Path: "/h/wt"},
		{ID: "x", ProjectID: "p", Kind: "folder", Path: "/elsewhere/wt"},
	}}}
	want := map[string]bool{"m": false, "f": false, "w": true, "x": true}
	for _, w := range a.byProject["p"] {
		if got := a.isWorktree(&w); got != want[w.ID] {
			t.Errorf("isWorktree(%s) = %v", w.ID, got)
		}
	}
}

// 深色主题下主按钮正常态应为强调色底 + 白字；禁用态退回中性灰底 + 弱灰字，不出现半透明暗棕底配黑字。
func TestAccentButtonColorsAndDisabledStyle(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
	})
	applyPluginThemeSet(nil, nil)

	const w, h = 420, 120
	tt := newTester(func() {
		c := ui.Current()
		th := posseTheme(true)
		c.SetTheme(th)
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(th.Background), style.Padding(20), style.Gap(12), style.Align(style.Center)).Children(func() {
			accentButton("启动终端")
			accentButton("保存").Disabled(true)
			pillAccentButton("应用").Disabled(true)
			compactAccentButton("继续").Disabled(true)
		})
	}, w, h)
	tt.Frame()
	img := tt.Image()
	sx := float32(img.Rect.Dx()) / w
	sy := float32(img.Rect.Dy()) / h

	inspect := func(label string) (bgR, bgG, bgB, maxR, maxG, maxB uint8) {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("button %q missing", label)
		}
		// mygo 1.0 中 tt.Find 优先匹配带 Label 的外层按钮节点；向右进 4 DIP 落在按钮左侧内边距的纯背景区，避免采到文字笔画
		bgPx := img.RGBAAt(int((r.X+4)*sx), int((r.Y+r.H/2)*sy))
		bgR, bgG, bgB = bgPx.R, bgPx.G, bgPx.B
		x0, x1 := int(r.X*sx), int((r.X+r.W)*sx)
		y0, y1 := int(r.Y*sy), int((r.Y+r.H)*sy)
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				px := img.RGBAAt(x, y)
				if int(px.R)+int(px.G)+int(px.B) > int(maxR)+int(maxG)+int(maxB) {
					maxR, maxG, maxB = px.R, px.G, px.B
				}
			}
		}
		return
	}

	// 1. 正常态主按钮：暖橙底 + 亮白字
	bgR, _, bgB, maxR, maxG, maxB := inspect("启动终端")
	if bgR < 180 || int(bgR)-int(bgB) < 80 {
		t.Fatalf("enabled accentButton background not warm accent: R=%d B=%d", bgR, bgB)
	}
	if maxR < 220 || maxG < 220 || maxB < 220 {
		t.Fatalf("enabled accentButton text not white: max RGB=(%d,%d,%d)", maxR, maxG, maxB)
	}

	// 2. 三种禁用态主按钮：中性灰底（无暖橙色偏）+ 可读弱灰字（明显亮于按钮底色）
	for _, label := range []string{"保存", "应用", "继续"} {
		bgR, bgG, bgB, maxR, maxG, maxB := inspect(label)
		diff := int(bgR) - int(bgB)
		if diff < 0 {
			diff = -diff
		}
		if diff > 15 {
			t.Fatalf("disabled %q background should be neutral fill, got RGB=(%d,%d,%d)", label, bgR, bgG, bgB)
		}
		if int(maxR)-int(bgR) < 40 || int(maxG)-int(bgG) < 40 || int(maxB)-int(bgB) < 40 {
			t.Fatalf("disabled %q text not legible over neutral fill: bg=(%d,%d,%d) maxText=(%d,%d,%d)", label, bgR, bgG, bgB, maxR, maxG, maxB)
		}
	}
}

// TestFieldInputsStretchWidth 防止无固定宽度的 fieldInput / fieldInputSig 在 Box(Align Center) 或 Row 下塌缩成 24px 空胶囊。
func TestFieldInputsStretchWidth(t *testing.T) {
	t.Run("logRefs", func(t *testing.T) {
		a := previewApp(t)
		offlineClient(t, a)
		v := &filesView{
			root: "/tmp/repo",
			git: &gitState{
				repo:     "/tmp/repo",
				status:   &gitx.Status{Head: "main"},
				branches: branchInfo{list: []gitx.Branch{{Name: "main", Current: true}}},
			},
		}
		d := &fileDoc{log: &logDoc{root: "/tmp/repo"}}
		tt := newTester(func() {
			a.reactive(func() {
				ui.Column().Style(style.Width(240), style.Height(400)).Children(func() {
					a.logRefs(v, d)
				})
			})
		}, 260, 420)
		settle(tt)
		r, ok := tt.Find(L().LogFilterRefs())
		if !ok {
			t.Fatalf("log refs filter input missing, texts=%v", tt.Texts())
		}
		if r.W < 180 {
			t.Fatalf("log refs filter input collapsed: rect=%v (want width >= 180 in 240px column)", r)
		}
	})

	t.Run("appsToolSearch", func(t *testing.T) {
		a := previewApp(t)
		offlineClient(t, a)
		ts := &pluginToolState{kind: "apps"}
		tt := newTester(func() {
			a.reactive(func() {
				ui.Column().Style(style.Width(420), style.Height(300)).Children(func() {
					a.drawAppsToolBody(ts)
				})
			})
		}, 440, 320)
		settle(tt)
		r, ok := tt.Find(L().DeviceToolSearchApps())
		if !ok {
			t.Fatalf("apps tool search input missing, texts=%v", tt.Texts())
		}
		if r.W < 200 {
			t.Fatalf("apps tool search input collapsed: rect=%v (want width >= 200 in 420px dialog)", r)
		}
	})

	t.Run("discMultiQuestionNote", func(t *testing.T) {
		a := previewApp(t)
		offlineClient(t, a)
		previewDiscussion(a)
		a.disc.d.execs = map[string]discExec{
			"x_multi": {ID: "x_multi", State: "waiting"},
		}
		a.disc.d.msgs = []discMessage{{
			ID:         "m_multi",
			Seq:        1,
			Kind:       "question",
			AuthorName: "Architect",
			Body:       "请选择执行方案",
			Execution:  "x_multi",
			Question:   "q_multi_1",
			Choices:    []string{"方案 A", "方案 B"},
			Multi:      true,
		}}
		tt := newTester(func() {
			a.reactive(func() {
				ui.Column().Style(style.Width(520), style.Height(400)).Children(func() {
					a.discMessageRow(a.disc.d, a.disc.d.msgs[0])
				})
			})
		}, 540, 420)
		settle(tt)
		r, ok := tt.Find(L().DiscMultiNotePlaceholder())
		if !ok {
			t.Fatalf("multi-choice note input missing, texts=%v", tt.Texts())
		}
		if r.W < 200 {
			t.Fatalf("multi-choice note input collapsed: rect=%v (want width >= 200 in 520px row)", r)
		}
	})
}

// TestKeptCollapsibleAndChevronAnimations 验证跨 reactive 重建保活的折叠高度过渡与箭头旋转过渡。
func TestKeptCollapsibleAndChevronAnimations(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	open := false

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(260), style.Height(400)).Children(func() {
				ui.Row().Key("hdr").Style(style.Height(30), style.Align(style.Center)).Children(func() {
					a.chevronIcon("demo", open, fsSmall, style.Palette.TextMuted)
					bodyText("分组头")
				})
				a.collapsible("demo", open, 180*time.Millisecond, func() {
					ui.Box().Style(style.Height(80)).Children(func() { bodyText("子项内容") })
				})
				bodyText("底部锚点")
			})
		})
	}, 280, 420)
	tt.Frame()
	closedAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing when collapsed")
	}
	if tt.HasText("子项内容") {
		t.Fatal("collapsible body should stay unmounted while closed")
	}

	// 展开：中段帧应处于平滑展开过渡（锚点介于收起与完全展开之间），且中途 markDirty 不打断进度
	open = true
	a.markDirty()
	tt.Frame()
	tt.Advance(32 * time.Millisecond)
	tt.Frame()
	midAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing mid-open")
	}
	midChev := a.keptAnims["chev:demo"].val
	if midChev <= 0 || midChev >= 90 {
		t.Fatalf("expected chevron angle mid-open in (0, 90), got %g", midChev)
	}
	// 中途触发额外 markDirty 重建并直接推进到下一帧，锚点与箭头均不得闪塌回零或跳满
	a.markDirty()
	tt.Advance(16 * time.Millisecond)
	tt.Frame()
	afterDirtyAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing after mid-open rebuild")
	}
	if !(afterDirtyAnchor.Y > midAnchor.Y) {
		t.Fatalf("mid-open rebuild collapsed or stalled height: before=%g after=%g", midAnchor.Y, afterDirtyAnchor.Y)
	}
	afterDirtyChev := a.keptAnims["chev:demo"].val
	if afterDirtyChev <= midChev || afterDirtyChev >= 90 {
		t.Fatalf("mid-animation rebuild disrupted chevron progress: before=%g after=%g", midChev, afterDirtyChev)
	}
	tt.Advance(220 * time.Millisecond)
	tt.Frame()
	openAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing when settled open")
	}
	if !(midAnchor.Y > closedAnchor.Y && midAnchor.Y < openAnchor.Y) {
		t.Fatalf("expected mid-open anchor Y=%g strictly between closed=%g and open=%g", midAnchor.Y, closedAnchor.Y, openAnchor.Y)
	}
	if got := a.keptAnims["chev:demo"].val; got != 90 {
		t.Fatalf("expected settled open chevron angle 90, got %g", got)
	}

	// 收起：模拟真实点击后经过一个 vsync 间隔再渲染首帧（loops.run 先于首帧 layout 推进动画），
	// 首帧不得因新建 inner.Size() 为 0 而闪塌到 closedAnchor.Y 再弹回，全过程应严格单调回缩。
	open = false
	a.markDirty()
	tt.Advance(16 * time.Millisecond)
	tt.Frame()
	firstCloseAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing on first close frame")
	}
	if !(firstCloseAnchor.Y < openAnchor.Y && firstCloseAnchor.Y > closedAnchor.Y) {
		t.Fatalf("first close frame collapsed/jumped: first=%g open=%g closed=%g", firstCloseAnchor.Y, openAnchor.Y, closedAnchor.Y)
	}
	tt.Advance(44 * time.Millisecond)
	tt.Frame()
	midCloseAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing mid-close")
	}
	if !(midCloseAnchor.Y < firstCloseAnchor.Y && midCloseAnchor.Y > closedAnchor.Y) {
		t.Fatalf("close animation jumped backwards instead of shrinking monotonically: first=%g mid=%g closed=%g", firstCloseAnchor.Y, midCloseAnchor.Y, closedAnchor.Y)
	}
	tt.Advance(240 * time.Millisecond)
	tt.Frame()
	if tt.HasText("子项内容") {
		t.Fatal("collapsible body should unmount after closing settles")
	}
	finalAnchor, ok := tt.Find("底部锚点")
	if !ok || finalAnchor.Y != closedAnchor.Y {
		t.Fatalf("expected anchor back at closed Y=%g, got %v (ok=%v)", closedAnchor.Y, finalAnchor, ok)
	}

	// 再次展开（已有历史自然高度缓存）：首帧推进后即平滑起跳，不卡在 closedAnchor.Y
	open = true
	a.markDirty()
	tt.Advance(16 * time.Millisecond)
	tt.Frame()
	reopenFirstAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing on reopen first frame")
	}
	if !(reopenFirstAnchor.Y > closedAnchor.Y && reopenFirstAnchor.Y < openAnchor.Y) {
		t.Fatalf("reopen first frame stalled at closed or overshot: first=%g closed=%g open=%g", reopenFirstAnchor.Y, closedAnchor.Y, openAnchor.Y)
	}
}

// TestCollapsibleInitialOpenCollapseDoesNotFlashZero 验证启动时即处于展开态的分组（如「草稿」/已展开项目）
// 首次点击收起且在下一帧 layout 前动画已推进时，不会因新建 inner.Size() 为 0 而首帧闪塌再弹回。
func TestCollapsibleInitialOpenCollapseDoesNotFlashZero(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	open := true

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(style.Width(260), style.Height(400)).Children(func() {
				ui.Column().Style(style.NoShrink(true)).Children(func() {
					ui.Row().Key("hdr").Style(style.Height(30), style.Align(style.Center)).Children(func() {
						bodyText("分组头")
					})
					a.collapsible("init-open", open, 180*time.Millisecond, func() {
						ui.Box().Style(style.Height(80)).Children(func() { bodyText("子项内容") })
					}, style.Padding(2, 0, 0, 0))
				})
				bodyText("底部锚点")
			})
		})
	}, 280, 420)
	tt.Frame()
	openAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing when initially open")
	}

	open = false
	a.markDirty()
	tt.Advance(16 * time.Millisecond)
	tt.Frame()
	prevY := openAnchor.Y
	firstAnchor, ok := tt.Find("底部锚点")
	if !ok {
		t.Fatal("anchor missing on first close frame")
	}
	// 首帧应已开始回缩，但绝不能直接塌到 0（openAnchor.Y - 82）
	if !(firstAnchor.Y < prevY && firstAnchor.Y > openAnchor.Y-50) {
		t.Fatalf("initial-open close first frame collapsed: first=%g open=%g", firstAnchor.Y, openAnchor.Y)
	}
	prevY = firstAnchor.Y

	// 逐帧步进直至收起结束，全程锚点 Y 必须单调递减，无回弹或尾帧突变
	for range 16 {
		tt.Advance(16 * time.Millisecond)
		tt.Frame()
		cur, ok := tt.Find("底部锚点")
		if !ok {
			t.Fatal("anchor missing during close")
		}
		if cur.Y > prevY+0.01 {
			t.Fatalf("close animation bounced downward: prev=%g cur=%g", prevY, cur.Y)
		}
		prevY = cur.Y
	}
	if tt.HasText("子项内容") {
		t.Fatal("collapsible body should unmount after closing settles")
	}
	// 总回缩位移应精确等于 80 + 2（顶距含在折叠体内，随动画一起归零）
	if diff := (openAnchor.Y - prevY) - 82; diff < -0.5 || diff > 0.5 {
		t.Fatalf("expected total collapse delta 82, got %g (open=%g final=%g)", openAnchor.Y-prevY, openAnchor.Y, prevY)
	}
}

// TestGitDisclosureKeptAnimation 验证 Git 面板的折叠箭头跨 reactive 重建仍保持 0°→90° 平滑过渡。
func TestGitDisclosureKeptAnimation(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	open := false

	tt := newTester(func() {
		a.reactive(func() {
			ui.Row().Style(style.Width(200), style.Height(40), style.Align(style.Center)).Children(func() {
				a.gitDisclosure("demo-group", open, "展开分组", "收起分组", func() {
					open = !open
					a.markDirty()
				})
			})
		})
	}, 220, 60)
	tt.Frame()
	if err := tt.Click("展开分组"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(40 * time.Millisecond)
	tt.Frame()
	mid := a.keptAnims["chev:git:demo-group"].val
	if !(mid > 0 && mid < 90) {
		t.Fatalf("expected gitDisclosure mid-open angle in (0, 90), got %g", mid)
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if got := a.keptAnims["chev:git:demo-group"].val; got != 90 {
		t.Fatalf("expected settled open angle 90, got %g", got)
	}
}

// TestPosseLoaderResolvesPaletteToken 防止 posseLoader 对 style.Palette.Accent 等主题令牌直接调用 Mix，
// 导致外圈六边形丢掉色相变成纯黑/纯灰。
func TestPosseLoaderResolvesPaletteToken(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
	})
	applyPluginThemeSet(nil, nil)

	const w, h = 80, 80
	tt := newTester(func() {
		c := ui.Current()
		th := posseTheme(false)
		c.SetTheme(th)
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(255, 255, 255)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			posseLoader(48, style.Palette.Accent, true)
		})
	}, w, h)
	tt.Frame()
	img := tt.Image()

	// 扫整张渲染图：点亮的外圈六边形应呈现暖色主题强调色（R 明显高于 B），且绝不能出现纯黑/深灰像素（R≈G≈B 且很暗）。
	var warmLit int
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			px := img.RGBAAt(x, y)
			if px.R == 255 && px.G == 255 && px.B == 255 {
				continue
			}
			if px.R < 80 && px.G < 80 && px.B < 80 {
				t.Fatalf("posseLoader painted near-black pixel RGB=(%d,%d,%d) at (%d,%d): Palette token was not resolved before Mix", px.R, px.G, px.B, x, y)
			}
			if int(px.R)-int(px.B) >= 60 {
				warmLit++
			}
		}
	}
	if warmLit < 20 {
		t.Fatalf("posseLoader missing accent-tinted hexagons: warmLit=%d", warmLit)
	}
}

// TestWorkingStarVerticallyCentered 验证 workingStar 所有动画帧在内置 Geist 与系统字体下，
// 字形墨迹中心都与盒子垂直中线对齐（避免旧的 0.125*size 补偿或回退字体行框差异造成明显偏移）。
func TestWorkingStarVerticallyCentered(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
		setUIFont(uiFontChoiceGeist)
	})
	applyPluginThemeSet(nil, nil)

	const (
		box = 48
		// 渲染在 48×48 画布正中，像素索引 [0..47] 的中心为 23.5。
		boxCenter = float64(box-1) / 2.0
	)
	// 用真实 workingStar 配合 TesterOptions.Now 逐帧覆盖 starFrames 的 6 个不同字形，
	// 同时在常用尺寸（fsSmall=12、smallIcon=14）与 2x 等效尺寸（28）下校验。
	for _, choice := range []string{uiFontChoiceGeist, uiFontChoiceSystem} {
		setUIFont(choice)
		for _, size := range []float32{12, 14, 28} {
			for frameIdx := range 6 {
				glyph := starFrames[frameIdx]
				// 偏移半帧，确保 NewTesterWith 首帧推进 16ms 后仍稳落在当前帧内。
				at := time.Unix(0, int64(frameIdx)*int64(starFrame)+int64(starFrame/4))
				tt := ui.NewTesterWith(func() {
					c := ui.Current()
					c.SetTheme(posseTheme(false))
					ui.Box().Style(
						style.Width(style.Fill),
						style.Height(style.Fill),
						style.Background(style.RGB(255, 255, 255)),
						style.Align(style.Center),
						style.Justify(style.Center),
					).Children(func() {
						workingStar(size, style.RGB(0, 0, 0))
					})
				}, box, box, ui.TesterOptions{Now: at})
				img := tt.Image()

				minX, maxX, minY, maxY := box, -1, box, -1
				var wSum, wySum float64
				for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
					for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
						ink := float64(255 - int(img.RGBAAt(x, y).R))
						if ink >= 8 {
							if x < minX {
								minX = x
							}
							if x > maxX {
								maxX = x
							}
							if y < minY {
								minY = y
							}
							if y > maxY {
								maxY = y
							}
							wSum += ink
							wySum += float64(y) * ink
						}
					}
				}
				if wSum == 0 {
					t.Fatalf("choice=%q size=%.0f glyph=%s: no ink pixels painted", choice, size, glyph)
				}
				cy := float64(minY+maxY) / 2.0
				wcy := wySum / wSum
				dy := cy - boxCenter
				wdy := wcy - boxCenter
				t.Logf("choice=%-6q size=%2.0f glyph=%s inkY=[%2d..%2d] cy=%.2f(dy=%+.2f) wcy=%.2f(wdy=%+.2f) inkX=[%2d..%2d]",
					choice, size, glyph, minY, maxY, cy, dy, wcy, wdy, minX, maxX)
				maxWdy, maxDy := 0.75, 1.0
				// 系统字体下中点「·」在不同 macOS 版本随字号呈约 0.1*size 的垂直偏移；内置 Geist 与所有星形保持严格阈值。
				if choice == uiFontChoiceSystem && glyph == "·" {
					tol := math.Max(1.6, float64(size)*0.12)
					maxWdy, maxDy = tol, tol
				}
				if math.Abs(wdy) > maxWdy || math.Abs(dy) > maxDy {
					t.Errorf("choice=%q size=%.0f glyph=%s off-center vertically: inkY=[%d..%d] dy=%+.2f wdy=%+.2f (center=%.2f)",
						choice, size, glyph, minY, maxY, dy, wdy, boxCenter)
				}
			}
		}
	}
}

// TestResizeGripCenterExpandAnimation 验证分隔线悬停/拖拽高亮的防误闪延迟、几何中点双向展开、
// 离开即时向中点收回、以及按下拖拽跳过延迟的像素表现。
func TestResizeGripCenterExpandAnimation(t *testing.T) {
	const w, h = 120, 240
	bg := style.Hex("#171716")
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		ui.Box().Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Background(bg),
		).Children(func() {
			ui.Box().Style(
				style.Position(style.Absolute),
				style.Left(w/2),
				style.Top(0),
				style.Bottom(0),
				style.Width(hairline),
			).Children(func() {
				resizeGrip("test-grip", nil, nil)
			})
		})
	}, w, h, ui.TesterOptions{Now: time.Unix(1000, 0)})
	tt.Frame()

	bright := func(x, y int) int {
		img := tt.Image()
		sx := x * img.Rect.Dx() / w
		sy := y * img.Rect.Dy() / h
		c := img.RGBAAt(sx, sy)
		return int(c.R)
	}
	baseR := bright(w/2, h/2)

	// 1. 静息态无高亮
	if got := bright(w/2, h/2); got != baseR {
		t.Fatalf("idle center brightness = %d, want %d", got, baseR)
	}

	// 2. 快速划过（< gripHoverDelay）：MoveTo(+16ms) + Advance(20ms -> +36ms) = 52ms < 70ms，
	// 期间未亮起；随后移出并推进 120ms，全程不应闪现高亮。
	tt.MoveTo(ui.Point{X: w / 2, Y: h * 3 / 4})
	tt.Advance(20 * time.Millisecond)
	if got := bright(w/2, h/2); got > baseR+2 {
		t.Fatalf("hovered ~52ms (within %v delay) already lit: %d > %d", gripHoverDelay, got, baseR)
	}
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	tt.Advance(120 * time.Millisecond)
	if got := bright(w/2, h/2); got > baseR+2 {
		t.Fatalf("quick sweep flashed after leave: %d > %d", got, baseR)
	}

	// 3. 停留悬停（指针放在偏下方 3/4 处，验证仍从几何中点 h/2 对称展开）
	// MoveTo(+16ms) + Advance(60ms -> +76ms) = 92ms，约进入 140ms 展开曲线 22ms（p≈0.40）
	tt.MoveTo(ui.Point{X: w / 2, Y: h * 3 / 4})
	tt.Advance(60 * time.Millisecond)
	midDuring := bright(w/2, h/2)
	topDuring := bright(w/2, 6)
	botDuring := bright(w/2, h-6)
	if midDuring <= baseR+8 {
		t.Fatalf("mid-expand center not lit: mid=%d base=%d", midDuring, baseR)
	}
	if topDuring > baseR+4 || botDuring > baseR+4 {
		t.Fatalf("mid-expand should not reach ends yet: top=%d bot=%d base=%d", topDuring, botDuring, baseR)
	}

	// 4. 展开完成：中点与上下两端均亮起
	tt.Advance(200 * time.Millisecond)
	midFull := bright(w/2, h/2)
	topFull := bright(w/2, 6)
	botFull := bright(w/2, h-6)
	if midFull <= midDuring || topFull <= baseR+12 || botFull <= baseR+12 {
		t.Fatalf("full-expand brightness too low: mid=%d (was %d) top=%d bot=%d base=%d",
			midFull, midDuring, topFull, botFull, baseR)
	}

	// 5. 移出后立即开始向中点收回并淡出（无延迟）：MoveTo(+16ms) + Advance(10ms -> +26ms) = 42ms
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	tt.Advance(10 * time.Millisecond)
	topLeave := bright(w/2, 6)
	midLeave := bright(w/2, h/2)
	if topLeave > baseR+4 {
		t.Fatalf("leave retract should clear ends quickly: top=%d base=%d", topLeave, baseR)
	}
	if midLeave <= baseR+4 {
		t.Fatalf("leave retract mid-flight should still show center: mid=%d base=%d", midLeave, baseR)
	}
	tt.Advance(150 * time.Millisecond)
	if got := bright(w/2, h/2); got > baseR+2 {
		t.Fatalf("after leave settled, center still lit: %d > %d", got, baseR)
	}

	// 6. 按下拖拽跳过悬停延迟，立即展开（Press(+16ms) + Advance(10ms -> +26ms) = 42ms < 70ms）
	tt.MoveTo(ui.Point{X: w / 2, Y: h / 2})
	tt.Press(ui.Point{X: w / 2, Y: h / 2}, 0)
	tt.Advance(10 * time.Millisecond)
	if got := bright(w/2, h/2); got <= baseR+12 {
		t.Fatalf("drag press should bypass hover delay: mid=%d base=%d", got, baseR)
	}
	tt.Release(ui.Point{X: w / 2, Y: h / 2})
}

// TestVResizeGripHorizontalExpandAnimation 验证横向分隔条（vResizeGrip）静息态保留细线且悬停从水平中点双向展开。
func TestVResizeGripHorizontalExpandAnimation(t *testing.T) {
	const w, h = 240, 80
	bg := style.Hex("#171716")
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		ui.Column().Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Background(bg),
			style.Justify(style.Center),
		).Children(func() {
			vResizeGrip("test-vgrip", true, nil, nil, nil)
		})
	}, w, h, ui.TesterOptions{Now: time.Unix(2000, 0)})
	tt.Frame()

	bright := func(x, y int) int {
		img := tt.Image()
		sx := x * img.Rect.Dx() / w
		sy := y * img.Rect.Dy() / h
		return int(img.RGBAAt(sx, sy).R)
	}
	idleMid := bright(w/2, h/2)
	idleEdge := bright(6, h/2)
	// 悬停并推进到展开中途（MoveTo +16ms, Advance 60ms -> +76ms, 总计 92ms）：水平中点亮起、左右两端尚未到达
	tt.MoveTo(ui.Point{X: w * 3 / 4, Y: h / 2})
	tt.Advance(60 * time.Millisecond)
	midDuring := bright(w/2, h/2)
	leftDuring := bright(6, h/2)
	rightDuring := bright(w-6, h/2)
	if midDuring <= idleMid+8 {
		t.Fatalf("horizontal mid-expand center not lit: mid=%d idle=%d", midDuring, idleMid)
	}
	if leftDuring > idleEdge+4 || rightDuring > idleEdge+4 {
		t.Fatalf("horizontal mid-expand reached edges early: left=%d right=%d idle=%d", leftDuring, rightDuring, idleEdge)
	}
	// 展开完成：两端也亮起
	tt.Advance(200 * time.Millisecond)
	if leftFull, rightFull := bright(6, h/2), bright(w-6, h/2); leftFull <= idleEdge+12 || rightFull <= idleEdge+12 {
		t.Fatalf("horizontal full-expand edges not lit: left=%d right=%d idle=%d", leftFull, rightFull, idleEdge)
	}
}
