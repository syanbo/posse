package app

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/plugin"
	"posse/internal/rpc"
	"posse/internal/usage"
	"posse/locales"
)

func TestGrokPools(t *testing.T) {
	u := usage.Usage{Agent: "grok", Windows: []usage.Window{
		{Percent: 2.7, Minutes: 44640},
		{Percent: 0.2, Minutes: 44640, Name: "Auto"},
		{Percent: 77, Minutes: 44640, Name: "API"},
	}}
	ws := planWindows(u)
	if len(ws) != 2 || windowName(locales.In("zh-Hans"), ws[0]) != "Grok 模型" || windowName(locales.In("zh-Hans"), ws[1]) != "其他模型" {
		t.Fatalf("windows = %+v", ws)
	}
	if h := headWindow(u); h.Name != "Auto" || h.Percent != 0.2 {
		t.Fatalf("head = %+v", h)
	}
	// 没有 Auto 池时回退到 API 池
	apiOnly := usage.Usage{Agent: "grok", Windows: []usage.Window{{Percent: 77, Minutes: 44640, Name: "API"}}}
	if h := headWindow(apiOnly); h.Name != "API" || h.Percent != 77 {
		t.Fatalf("apiOnly head = %+v", h)
	}
	// 只有总额度的旧读数照常显示
	u.Windows = u.Windows[:1]
	if ws := planWindows(u); len(ws) != 1 || headWindow(u).Percent != 2.7 {
		t.Fatalf("windows = %+v", ws)
	}
	// Claude 的分池不影响状态栏取 5 小时
	c := usage.Usage{Agent: "claude", Windows: []usage.Window{
		{Percent: 40, Minutes: 300}, {Percent: 10, Minutes: 10080}, {Percent: 90, Minutes: 10080, Name: "Fable"},
	}}
	if len(planWindows(c)) != 3 || headWindow(c).Minutes != 300 {
		t.Fatalf("claude head = %+v", headWindow(c))
	}
}

func TestCodexExpiredWindow(t *testing.T) {
	now := time.Now()
	u := usage.Usage{Agent: "codex", UpdatedAt: now.Add(-48 * time.Hour).UnixMilli(), Windows: []usage.Window{
		{Minutes: 300, Percent: 65, ResetsAt: now.Add(-time.Hour).UnixMilli()},
		{Minutes: 10080, Percent: 85, ResetsAt: now.Add(42 * time.Minute).UnixMilli()},
	}}
	ws := planWindows(u)
	if !ws[0].Unknown || ws[1].Unknown || u.Windows[0].Unknown {
		t.Fatalf("window expiration or original mutated: %+v", ws)
	}
	a := &app{}
	a.state.UsageRemaining = true
	m := locales.In("en")
	if got := planWindowPercent(m, a, ws[0]); got != "Awaiting update" {
		t.Fatalf("expired window: %q", got)
	}
	if got := planWindowPercent(m, a, ws[1]); got != "Remaining 15%" {
		t.Fatalf("live window: %q", got)
	}
	if planResetText(m, ws[0], now) != "" || !strings.Contains(planReadingAge(m, u, now), "Outdated") {
		t.Fatal("expired reset or stale reading is misleading")
	}
	if !headWindow(usage.Usage{Agent: "codex"}).Unknown {
		t.Fatal("missing reading presented as zero")
	}
}

func TestGroupAntigravityWindows(t *testing.T) {
	ws := []usage.Window{
		{Name: "Gemini Models", Minutes: 10080, Percent: 26},
		{Name: "Claude and GPT models", Minutes: 10080, Percent: 0},
		{Name: "Gemini Models", Minutes: 300, Percent: 6},
		{Name: "Claude and GPT models", Minutes: 300, Percent: 0},
	}
	gs := groupAntigravityWindows(ws)
	if len(gs) != 2 || gs[0].name != "Gemini Models" || len(gs[0].windows) != 2 || gs[0].windows[1].Minutes != 300 ||
		gs[1].name != "Claude and GPT models" || len(gs[1].windows) != 2 || gs[1].windows[1].Minutes != 300 {
		t.Fatalf("groups = %+v", gs)
	}
}

func TestAntigravityHeadWindows(t *testing.T) {
	now := time.Now()
	future := now.Add(2 * time.Hour).UnixMilli()
	// 5h + 周：只取主力 Gemini 池，排除三方 3p 池，且短期（5h）在前、长期（周）在后。
	u := usage.Usage{Agent: "antigravity", Windows: []usage.Window{
		{QuotaID: "gemini-weekly", Name: "Gemini Models", Minutes: 10080, Percent: 18, ResetsAt: future},
		{QuotaID: "gemini-5h", Name: "Gemini Models", Minutes: 300, Percent: 17, ResetsAt: future},
		{QuotaID: "3p-weekly", Name: "Claude and GPT models", Minutes: 10080, Percent: 56, ResetsAt: future},
		{QuotaID: "3p-5h", Name: "Claude and GPT models", Minutes: 300, Percent: 41, ResetsAt: future},
	}}
	hs := headWindows(u)
	if len(hs) != 2 || hs[0].QuotaID != "gemini-5h" || hs[1].QuotaID != "gemini-weekly" {
		t.Fatalf("5h+week heads = %+v", hs)
	}
	// 天 + 周：天在前、周在后，中文简称分别为「天」「周」，英文为「1d」「wk」。
	daily := usage.Usage{Agent: "antigravity", Windows: []usage.Window{
		{QuotaID: "gemini-weekly", Name: "Gemini Models", Minutes: 10080, Percent: 22, ResetsAt: future},
		{QuotaID: "gemini-daily", Name: "Gemini Models", Minutes: 1440, Percent: 35, ResetsAt: future},
		{QuotaID: "3p-weekly", Name: "Claude and GPT models", Minutes: 10080, Percent: 95, ResetsAt: future},
	}}
	hs = headWindows(daily)
	if len(hs) != 2 || hs[0].QuotaID != "gemini-daily" || hs[1].QuotaID != "gemini-weekly" {
		t.Fatalf("daily+week heads = %+v", hs)
	}
	if got := windowShort(locales.In("zh-Hans"), 1440); got != "天" {
		t.Fatalf("zh day short = %q", got)
	}
	if got := windowShort(locales.In("en"), 1440); got != "1d" {
		t.Fatalf("en day short = %q", got)
	}
	// 无 quotaId 的旧读数按组名识别主力 Gemini 池，并兼容月周期。
	legacy := usage.Usage{Agent: "antigravity", Windows: []usage.Window{
		{Name: "Claude and GPT models", Minutes: 10080, Percent: 99, ResetsAt: future},
		{Name: "Gemini Models", Minutes: 43200, Percent: 12, ResetsAt: future},
		{Name: "Gemini Models", Minutes: 1440, Percent: 8, ResetsAt: future},
	}}
	hs = headWindows(legacy)
	if len(hs) != 2 || hs[0].Minutes != 1440 || hs[1].Minutes != 43200 {
		t.Fatalf("legacy daily+month heads = %+v", hs)
	}
	// 仅有三方额外池时不将其展示在底部摘要里。
	extraOnly := usage.Usage{Agent: "antigravity", Windows: []usage.Window{
		{QuotaID: "3p-weekly", Name: "Claude and GPT models", Minutes: 10080, Percent: 88, ResetsAt: future},
	}}
	if hs := headWindows(extraOnly); len(hs) != 0 {
		t.Fatalf("extra-only should not appear in status bar: %+v", hs)
	}
	// 状态栏渲染核对：Antigravity 展示主力天与周，不展示三方 95%；Grok 分两档展示 Grok（41%）和其他（100%）。
	a := previewApp(t)
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "grok", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Name: "Auto", Minutes: 43200, Percent: 41},
			{Name: "API", Minutes: 43200, Percent: 100},
		}},
		daily,
	}}
	tt := newTester(func() { a.planButton(a.daemon.Usage) }, 600, 80)
	tt.Frame()
	for _, want := range []string{"Grok", "41%", "其他", "100%", "天", "35%", "周", "22%"} {
		if _, ok := tt.Find(want); !ok {
			t.Fatalf("status bar missing %q: %v", want, tt.Texts())
		}
	}
	if _, ok := tt.Find("95%"); ok {
		t.Fatal("status bar leaked extra 3p pool percentage")
	}
}

func TestPlanCreditActivityLinkKeyboardAndOverflow(t *testing.T) {
	a := previewApp(t)
	now := time.Now()
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "claude", Plan: "Max 5x", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{{Minutes: 300, Percent: 20}, {Minutes: 10080, Percent: 40}}},
		{Agent: "codex", Plan: "Prolite", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{{Minutes: 10080, Percent: 2}}},
		{Agent: "grok", Plan: "Ultra $200/mo", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{{Name: "Auto", Minutes: 44640, Percent: 32}, {Name: "API", Minutes: 44640, Percent: 100}}},
		{Agent: "antigravity", Plan: "Google AI Ultra", UpdatedAt: now.UnixMilli(), AICredits: &usage.AICredits{Remaining: 0, At: now.UnixMilli()}, Windows: []usage.Window{
			{Name: "Gemini Models", Minutes: 10080, Percent: 26, ResetsAt: now.Add(6 * 24 * time.Hour).UnixMilli()},
			{Name: "Gemini Models", Minutes: 300, Percent: 6, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
			{Name: "Claude and GPT models", Minutes: 10080, Percent: 0, ResetsAt: now.Add(7 * 24 * time.Hour).UnixMilli()},
			{Name: "Claude and GPT models", Minutes: 300, Percent: 0, ResetsAt: now.Add(5 * time.Hour).UnixMilli()},
		}},
	}}
	// 最小窗口 900x560 + 最大字号下，五家读数滚动且顶栏不被裁出视口。
	defer setUIType(0, 0, 0)
	setUIType(maxUIFontSize, 0, 0)
	a.planOpen = true
	tt := newTester(a.build, 900, 560)
	tt.Frame()
	if r, ok := tt.Find("套餐用量"); !ok || r.Y < 0 || r.W <= 0 || r.H <= 0 {
		t.Fatalf("usage header clipped in 900x560 max font: ok=%v rect=%+v", ok, r)
	}
	if !tt.HasText("Google AI Ultra") {
		t.Fatalf("antigravity plan tier not rendered in usage popover: %v", tt.Texts())
	}
	if r, ok := tt.Find("剩余"); !ok || r.Y < 0 || r.W <= 0 || r.H <= 0 {
		t.Fatalf("usage toggle clipped in 900x560 max font: ok=%v rect=%+v", ok, r)
	}
	// 单独测试积分活动链接的 Tab 聚焦与回车触发。
	setUIType(0, 0, 0)
	a2 := previewApp(t)
	a2.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "antigravity", Plan: "Google AI Ultra", UpdatedAt: now.UnixMilli(), AICredits: &usage.AICredits{Remaining: 0, At: now.UnixMilli()}, Windows: []usage.Window{
			{Name: "Gemini Models", Minutes: 10080, Percent: 26},
		}},
	}}
	a2.planOpen = true
	kt := newTester(func() { a2.planPanel(a2.daemon.Usage.Usages) }, 900, 560)
	kt.Frame()
	opened := false
	for range 20 {
		kt.Key(0, ui.KeyTab)
		kt.Key(0, ui.KeyEnter)
		if slices.Contains(kt.OpenedURLs(), "https://one.google.com/ai/activity") {
			opened = true
			break
		}
	}
	if !opened {
		t.Fatalf("Tab+Enter did not open credit activity URL; opened=%v", kt.OpenedURLs())
	}
}

func TestPlanRefreshKeepsLayout(t *testing.T) {
	a := previewApp(t)
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{{Agent: "codex", Plan: "Plus", UpdatedAt: time.Now().UnixMilli(),
		Windows: []usage.Window{{Minutes: 300, Percent: 10}}}}}
	a.planOpen = true
	tt := newPreviewTester(a, false)
	before, ok := tt.Find("剩余")
	if !ok {
		t.Fatal("usage panel not visible")
	}
	a.planBusy = true
	a.daemon.Usage.CodexReading = true
	tt.Frame()
	during, _ := tt.Find("剩余")
	a.planBusy = false
	a.daemon.Usage.CodexReading = false
	tt.Frame()
	after, _ := tt.Find("剩余")
	if during != before || after != before {
		t.Fatalf("refresh moved the panel header: before=%+v during=%+v after=%+v", before, during, after)
	}
}

func TestPreviewPlanFreshness(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		now := time.Now()
		a.daemon.Usage = &planStatus{CodexError: "codex: usage query timed out", Usages: []usage.Usage{
			{Agent: "codex", Plan: "Plus", UpdatedAt: now.Add(-48 * time.Hour).UnixMilli(), Windows: []usage.Window{
				{Minutes: 300, Percent: 65, ResetsAt: now.Add(-time.Hour).UnixMilli()},
				{Minutes: 10080, Percent: 85, ResetsAt: now.Add(42 * time.Minute).UnixMilli()},
			}},
			{Agent: "antigravity", Plan: "Google AI Ultra", UpdatedAt: now.UnixMilli(), AICredits: &usage.AICredits{Remaining: 2500, At: now.UnixMilli()}, Windows: []usage.Window{
				{Name: "Gemini Models", Minutes: 10080, Percent: 26, ResetsAt: now.Add(6 * 24 * time.Hour).UnixMilli()},
				{Name: "Gemini Models", Minutes: 300, Percent: 6, ResetsAt: now.Add(4*time.Hour + 9*time.Minute).UnixMilli()},
				{Name: "Claude and GPT models", Minutes: 10080, Percent: 0, ResetsAt: now.Add(7 * 24 * time.Hour).UnixMilli()},
				{Name: "Claude and GPT models", Minutes: 300, Percent: 0, ResetsAt: now.Add(4*time.Hour + 59*time.Minute).UnixMilli()},
			}},
		}}
		a.state.UsageRemaining = true
		a.planOpen = true
		savePNG(t, newPreviewTester(a, dark), "plan-stale-"+suffix+".png")
		a.planBusy = true
		a.daemon.Usage.CodexReading = true
		savePNG(t, newPreviewTester(a, dark), "plan-refreshing-"+suffix+".png")
		a.planBusy = false
		a.daemon.Usage = &planStatus{CodexError: "codex: usage query timed out"}
		savePNG(t, newPreviewTester(a, dark), "plan-unavailable-"+suffix+".png")
	}
}

func TestPlanButtonHiddenWhenNoAgentsInstalled(t *testing.T) {
	a := previewApp(t)
	a.daemon.Agents = []string{}
	a.daemon.Usage = &planStatus{CodexError: "codex: not logged in; run codex login"}
	tt := newTester(func() { a.reactive(func() { a.planButton(a.daemon.Usage) }) }, 600, 80)
	tt.Frame()
	if len(tt.Texts()) != 0 {
		t.Fatalf("planButton should hide when no agent CLIs are installed, got %v", tt.Texts())
	}
	// 安装了其他 agent 但未安装 codex 时，也不应合成 Codex 报错占位，正常回落到暂无用量
	a.daemon.Agents = []string{"claude"}
	a.markDirty()
	tt.Frame()
	if tt.HasText("本期") {
		t.Fatalf("planButton synthesized codex chip when codex is not installed: %v", tt.Texts())
	}
}

func TestAwakeButtonHiddenOnLinuxRemote(t *testing.T) {
	a := previewApp(t)
	a.daemon.Awake = &awakeStatus{Mode: "auto", Active: false}
	a.c = &client.Client{Platform: "linux", Remote: true}
	tt := newTester(func() { a.reactive(a.awakeButton) }, 240, 60)
	tt.Frame()
	if len(tt.Texts()) != 0 {
		t.Fatalf("awakeButton should hide on linux remote, got %v", tt.Texts())
	}
	a.c.Platform = "darwin"
	a.markDirty()
	tt.Frame()
	if len(tt.Texts()) == 0 {
		t.Fatal("awakeButton should render on darwin")
	}
}

// 套餐用量浮层支持拖动排序并记进 ui.json，底栏与浮层共用同一顺序；拖动不关闭浮层。
func TestPlanUsageDragReorderAndPersist(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	now := time.Now()
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "claude", Plan: "Max 5x", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{{Minutes: 300, Percent: 10}}},
		{Agent: "codex", Plan: "Prolite", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{{Minutes: 10080, Percent: 20}}},
		{Agent: "grok", Plan: "Ultra $200/mo", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{{Name: "Auto", Minutes: 43200, Percent: 30}}},
	}}
	a.planOpen = true
	tt := newTester(a.build, 1000, 700)
	tt.Frame()

	grokR, ok1 := tt.Find("Ultra $200/月")
	claudeR, ok2 := tt.Find("Max 5x")
	if !ok1 || !ok2 {
		t.Fatalf("missing usage sections: %v", tt.Texts())
	}
	drag(tt, grokR.X+grokR.W/2, grokR.Y+grokR.H/2, claudeR.X+claudeR.W/2, claudeR.Y+claudeR.H/2)
	tt.Frame()
	want := []string{"grok", "claude", "codex"}
	if !slices.Equal(a.state.UsageOrder, want) {
		t.Fatalf("UsageOrder = %v, want %v (grok=%+v claude=%+v)", a.state.UsageOrder, want, grokR, claudeR)
	}
	if !a.planOpen {
		t.Fatal("dragging inside usage popover should keep popover open")
	}
	// 新顺序立即生效：Grok 排在 Claude 上面，且新出现的 agent 排在已有顺序后面
	grokAfter, _ := tt.Find("Ultra $200/月")
	claudeAfter, _ := tt.Find("Max 5x")
	if grokAfter.Y >= claudeAfter.Y {
		t.Fatalf("popover order not updated: grokY=%v claudeY=%v", grokAfter.Y, claudeAfter.Y)
	}
	// 底栏顺序同步更新（30% 在 10% 左边）
	p30, ok30 := tt.Find("30%")
	p10, ok10 := tt.Find("10%")
	if !ok30 || !ok10 || p30.X >= p10.X {
		t.Fatalf("status bar order not updated: 30%%=%+v 10%%=%+v", p30, p10)
	}
	// 持久化到 ui.json 后可重新读出
	flushUIStateSaves()
	loaded := loadUIState(a.home)
	if !slices.Equal(loaded.UsageOrder, want) {
		t.Fatalf("persisted UsageOrder = %v, want %v", loaded.UsageOrder, want)
	}
	// 新出现的 agent（如 antigravity）追加在记住的顺序之后
	sorted := sortUsages([]usage.Usage{{Agent: "claude"}, {Agent: "antigravity"}, {Agent: "grok"}, {Agent: "codex"}}, loaded.UsageOrder)
	got := []string{sorted[0].Agent, sorted[1].Agent, sorted[2].Agent, sorted[3].Agent}
	if !slices.Equal(got, []string{"grok", "claude", "codex", "antigravity"}) {
		t.Fatalf("sortUsages with new agent = %v", got)
	}
	// 在仅含部分可见 agent 的视图（如远端主机）拖动排序，应保留未出现 agent 的既有顺序
	a.state.UsageOrder = []string{"grok", "claude", "codex", "antigravity"}
	subsetMoved := moveUsage(a.state.UsageOrder, []usage.Usage{{Agent: "grok"}, {Agent: "codex"}}, "codex", "grok")
	if !slices.Equal(subsetMoved, []string{"codex", "grok", "claude", "antigravity"}) {
		t.Fatalf("subset moveUsage dropped hidden agents: %v", subsetMoved)
	}
}

func TestPlanUsageDisplaysAccountAndRefreshingPlaceholder(t *testing.T) {
	a := previewApp(t)
	now := time.Now()
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "antigravity", Plan: "Google AI Ultra", Account: "alice.work@gmail.com", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Name: "Gemini Models", Minutes: 10080, Percent: 12},
		}},
		{Agent: "codex", Plan: "Plus", Account: "codex@example.com", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Minutes: 300, Percent: 10},
		}},
		{Agent: "claude", Plan: "Max 5x", Account: "claude@example.com", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Minutes: 300, Percent: 20},
		}},
	}}
	tt := newTester(func() { a.planPanel(a.daemon.Usage.Usages) }, 900, 560)
	tt.Frame()
	for _, want := range []string{"alice.work@gmail.com", "codex@example.com", "claude@example.com"} {
		if !tt.HasText(want) {
			t.Fatalf("usage panel missing account %q: %v", want, tt.Texts())
		}
	}

	// Antigravity 刚切号正在刷新新额度时，状态栏和浮窗都应保留条目并展示新账号与刷新状态。
	a.daemon.Usage = &planStatus{
		AntigravityReading: true,
		Usages:             []usage.Usage{{Agent: "antigravity", Account: "bob@company.com"}},
	}
	bar := newTester(func() { a.planButton(a.daemon.Usage) }, 600, 80)
	bar.Frame()
	if !bar.HasText("—") {
		t.Fatalf("status bar dropped refreshing antigravity chip: %v", bar.Texts())
	}
	panel := newTester(func() { a.planPanel(a.daemon.Usage.Usages) }, 900, 560)
	panel.Frame()
	if !panel.HasText("bob@company.com") || !panel.HasText("正在查询") {
		t.Fatalf("refreshing antigravity panel missing account or status: %v", panel.Texts())
	}
}

func TestCodexAndClaudeHeadWindows(t *testing.T) {
	now := time.Now()
	future := now.Add(2 * time.Hour).UnixMilli()
	// Codex 有 5h + 周窗口时，底栏并排展示短期和长期窗口，避免 5h 0% 掩盖周 100%。
	codex := usage.Usage{
		Agent:     "codex",
		UpdatedAt: now.UnixMilli(),
		Windows: []usage.Window{
			{Minutes: 300, Percent: 0, ResetsAt: future},
			{Minutes: 10080, Percent: 100, ResetsAt: future},
		},
	}
	hs := headWindows(codex)
	if len(hs) != 2 || hs[0].Minutes != 300 || hs[0].Percent != 0 || hs[1].Minutes != 10080 || hs[1].Percent != 100 {
		t.Fatalf("codex heads = %+v", hs)
	}
	// Claude 取总额度的 5h + 周，排除 Fable 等命名分池。
	claude := usage.Usage{
		Agent:     "claude",
		UpdatedAt: now.UnixMilli(),
		Windows: []usage.Window{
			{Minutes: 10080, Percent: 82},
			{Minutes: 300, Percent: 15},
			{Name: "Fable", Minutes: 10080, Percent: 95},
		},
	}
	hs = headWindows(claude)
	if len(hs) != 2 || hs[0].Minutes != 300 || hs[0].Percent != 15 || hs[1].Minutes != 10080 || hs[1].Percent != 82 {
		t.Fatalf("claude heads = %+v", hs)
	}
	// Claude 未返回 5h 窗口时仍补 5h 0% 在前，与周额度并排展示。
	claudeWeekOnly := usage.Usage{
		Agent:   "claude",
		Windows: []usage.Window{{Minutes: 10080, Percent: 60}},
	}
	hs = headWindows(claudeWeekOnly)
	if len(hs) != 2 || hs[0].Minutes != 300 || hs[0].Percent != 0 || hs[1].Minutes != 10080 || hs[1].Percent != 60 {
		t.Fatalf("claude week-only heads = %+v", hs)
	}
	// 状态栏渲染核对：Codex 展示 5h 0% 和 周 100%，Claude 展示 5h 15% 和 周 82%，不泄露 Fable 95%。
	a := previewApp(t)
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{codex, claude}}
	tt := newTester(func() { a.planButton(a.daemon.Usage) }, 600, 80)
	tt.Frame()
	for _, want := range []string{"5h", "0%", "周", "100%", "15%", "82%"} {
		if _, ok := tt.Find(want); !ok {
			t.Fatalf("status bar missing %q: %v", want, tt.Texts())
		}
	}
	if _, ok := tt.Find("95%"); ok {
		t.Fatal("status bar leaked Claude named pool percentage")
	}
}

func TestPlanFactsOmitsIncludedSpend(t *testing.T) {
	now := time.Now()
	u := usage.Usage{
		Agent:     "grok",
		Plan:      "Team $40/mo",
		UpdatedAt: now.UnixMilli(),
		Windows: []usage.Window{
			{Name: "Auto", Minutes: 43200, Percent: 0.2},
			{Name: "API", Minutes: 43200, Percent: 0.1},
		},
		Spend:    &usage.Spend{Used: 220, Limit: 2000},
		OnDemand: &usage.Spend{Used: 845223, Limit: 2093300},
	}
	facts := planFacts(locales.In("zh-Hans"), u)
	if len(facts) != 1 || !strings.Contains(facts[0], "按需用量 $8452.23") {
		t.Fatalf("planFacts = %v, want only on-demand spend", facts)
	}
	a := previewApp(t)
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{u}}
	tt := newTester(func() { a.planPanel(a.daemon.Usage.Usages) }, 900, 560)
	tt.Frame()
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "套餐内用量") || strings.Contains(txt, "$2.20") {
			t.Fatalf("usage panel should not show included spend line, got %q", txt)
		}
	}
	if !tt.HasText("按需用量 $8452.23，上限 $20933.00") {
		t.Fatalf("usage panel missing on-demand line: %v", tt.Texts())
	}
}

func TestGrokHeadWindows(t *testing.T) {
	// 有 Auto 和 API 分池时，不论输入顺序均按 Grok 模型（Auto）在前、其他模型（API）在后分两档展示。
	grok := usage.Usage{
		Agent: "grok",
		Windows: []usage.Window{
			{Percent: 2.7, Minutes: 44640},
			{Name: "API", Percent: 31, Minutes: 44640},
			{Name: "Auto", Percent: 0, Minutes: 44640},
		},
	}
	hs := headWindows(grok)
	if len(hs) != 2 || hs[0].Name != "Auto" || hs[0].Percent != 0 || hs[1].Name != "API" || hs[1].Percent != 31 {
		t.Fatalf("grok pool heads = %+v", hs)
	}
	zh := locales.In("zh-Hans")
	en := locales.In("en")
	if got := windowChipShort(zh, hs[0]); got != "Grok" {
		t.Fatalf("zh auto chip short = %q", got)
	}
	if got := windowChipShort(zh, hs[1]); got != "其他" {
		t.Fatalf("zh api chip short = %q", got)
	}
	if got := windowChipShort(en, hs[0]); got != "Grok" {
		t.Fatalf("en auto chip short = %q", got)
	}
	if got := windowChipShort(en, hs[1]); got != "Other" {
		t.Fatalf("en api chip short = %q", got)
	}
	// 无分池（本地日志读数或未分池套餐）维持单窗并显示周期简称。
	plain := usage.Usage{
		Agent:   "grok",
		Windows: []usage.Window{{Percent: 12, Minutes: 10080}},
	}
	hs = headWindows(plain)
	if len(hs) != 1 || hs[0].Name != "" || hs[0].Percent != 12 {
		t.Fatalf("grok plain heads = %+v", hs)
	}
	if got := windowChipShort(zh, hs[0]); got != "周" {
		t.Fatalf("zh plain chip short = %q", got)
	}
}

func TestPlanCompactModeAndToggles(t *testing.T) {
	now := time.Now()
	future := now.Add(2 * time.Hour).UnixMilli()
	a := previewApp(t)
	offlineClient(t, a)
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "antigravity", Windows: []usage.Window{
			{QuotaID: "gemini-5h", Name: "Gemini Models", Minutes: 300, Percent: 13, ResetsAt: future},
			{QuotaID: "gemini-weekly", Name: "Gemini Models", Minutes: 10080, Percent: 9, ResetsAt: future},
		}},
		{Agent: "codex", Windows: []usage.Window{
			{Minutes: 300, Percent: 0, ResetsAt: future},
			{Minutes: 10080, Percent: 11, ResetsAt: future},
		}},
		{Agent: "grok", Windows: []usage.Window{
			{Name: "Auto", Minutes: 44640, Percent: 100},
			{Name: "API", Minutes: 44640, Percent: 0},
		}},
		{Agent: "claude", Windows: []usage.Window{
			{Minutes: 300, Percent: 20},
			{Minutes: 10080, Percent: 0, Unknown: true},
		}},
	}}

	tt := newTester(func() {
		ui.Row().Children(func() {
			a.planButtonReactive()
		})
	}, 900, 560)
	tt.Frame()

	// 1. 完整模式：显示各窗口短标签，记录总宽
	fullPlan, ok := tt.Find(L().UsageTitle())
	if !ok {
		t.Fatalf("plan button missing in full mode: %v", tt.Texts())
	}
	if !tt.HasText("5h") || !tt.HasText("周") || !tt.HasText("Grok") {
		t.Fatalf("expected window short labels in full mode, got %v", tt.Texts())
	}

	// 2. 打开浮层并点击顶栏「底栏简洁模式」按钮，立即切换到底栏紧凑双数（隐藏 5h/周/Grok/其他）
	tt.ClickAt(fullPlan.Center())
	settle(tt)
	compactBtn, ok := tt.Find(L().UsageCompactLabel())
	if !ok {
		t.Fatalf("compact toggle button missing in plan popover, texts=%v", tt.Texts())
	}
	tt.ClickAt(compactBtn.Center())
	settle(tt)
	if !a.state.UsageCompact {
		t.Fatal("clicking popover compact button did not enable UsageCompact")
	}

	// 关闭浮层后校验底栏：不再有窗口短标签、双数以 / 连接、未知第二窗时第一窗保留 %、整体宽度明显收窄
	a.planOpen = false
	a.markStatusDirty()
	settle(tt)
	compactPlan, ok := tt.Find(L().UsageTitle())
	if !ok {
		t.Fatal("plan button missing in compact mode")
	}
	texts := tt.Texts()
	for _, banned := range []string{"5h", "周", "Grok", "其他"} {
		if slices.Contains(texts, banned) {
			t.Fatalf("compact mode should hide window label %q, got %v", banned, texts)
		}
	}
	for _, want := range []string{"13", "/", "9%", "100", "20%", "—"} {
		if !slices.Contains(texts, want) {
			t.Fatalf("compact mode missing %q, got %v", want, texts)
		}
	}
	if compactPlan.W >= fullPlan.W*0.75 {
		t.Fatalf("expected compact plan width %g < 75%% of full width %g", compactPlan.W, fullPlan.W)
	}
	// 紧凑模式下带 Tooltip 的子项不应阻断点击打开浮层
	tt.ClickAt(compactPlan.Center())
	settle(tt)
	if !a.planOpen {
		t.Fatal("clicking plan button in compact mode did not open popover")
	}

	// 验证跨主机视图偏好同步覆盖 UsageCompact
	var copied uiState
	copyWindowPreferences(&copied, a.state)
	if !copied.UsageCompact {
		t.Fatal("copyWindowPreferences did not preserve UsageCompact")
	}

	// 3. 设置页「底栏简洁模式」Switch 与浮层状态同步且可关闭
	st := newTester(func() {
		a.reactive(func() {
			a.planSettings()
		})
	}, 520, 360)
	st.Frame()
	if err := st.Click(L().UsageCompactLabel()); err != nil {
		t.Fatalf("click compact switch in planSettings failed: %v (texts=%v)", err, st.Texts())
	}
	settle(st)
	if a.state.UsageCompact {
		t.Fatal("toggling settings compact switch did not disable UsageCompact")
	}
}

// TestPlanPopoverUpdatesOnStatusDirty 回归验证：
// 状态栏 planButtonReactive 在按键门控的 ui.DynamicOn（inBuild > 0）中挂载 Popover 时，
// 浮层内部仍须独立订阅 statusSig；刷新结束（planBusy=false + markStatusDirty）与切「已用/剩余」必须即时重绘。
func TestPlanPopoverUpdatesOnStatusDirty(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	now := time.Now()
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "codex", Plan: "Plus", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Minutes: 300, Percent: 10, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
		}},
	}}

	tt := newTester(func() { a.statusBarView() }, 960, 520)
	tt.Frame()

	planBtn, ok := tt.Find(L().UsageTitle())
	if !ok {
		t.Fatalf("plan button missing in statusBarView: %v", tt.Texts())
	}
	// 点击打开浮层，触发 planButtonReactive（inBuild > 0）重建带 open=true 的 planButton。
	tt.ClickAt(planBtn.Center())
	settle(tt)
	if !a.planOpen {
		t.Fatal("clicking plan button did not open popover")
	}
	if _, ok := tt.Find(L().UsageRefreshTip()); !ok {
		t.Fatalf("expected refresh button in open popover, texts=%v", tt.Texts())
	}

	// 进入刷新态：仅推进 statusSig，转圈出现且刷新按钮隐藏。
	a.planBusy = true
	a.markStatusDirty()
	settle(tt)
	if _, ok := tt.Find(L().UsageRefreshing()); !ok {
		t.Fatalf("expected refreshing spinner after planBusy=true + markStatusDirty, texts=%v", tt.Texts())
	}
	if _, ok := tt.Find(L().UsageRefreshTip()); ok {
		t.Fatal("refresh button should be replaced by spinner while planBusy=true")
	}

	// 刷新完成：仅推进 statusSig，转圈消失、刷新按钮恢复且新读数落地。
	a.planBusy = false
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "codex", Plan: "Plus", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Minutes: 300, Percent: 35, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
		}},
	}}
	a.markStatusDirty()
	settle(tt)
	if _, ok := tt.Find(L().UsageRefreshing()); ok {
		t.Fatal("spinner remained stuck after planBusy=false + markStatusDirty")
	}
	if _, ok := tt.Find(L().UsageRefreshTip()); !ok {
		t.Fatalf("refresh button did not return after planBusy=false, texts=%v", tt.Texts())
	}
	wantUsed := L().UsageShownPercent(L().UsageUsed(), "35%")
	if !tt.HasText(wantUsed) {
		t.Fatalf("expected updated usage %q in popover, texts=%v", wantUsed, tt.Texts())
	}

	// 在浮层内切换「剩余」（仅调 markStatusDirty），应立即生效。
	if err := tt.Click(L().UsageRemaining()); err != nil {
		t.Fatalf("click remaining toggle failed: %v", err)
	}
	settle(tt)
	wantRem := L().UsageShownPercent(L().UsageRemaining(), "65%")
	if !tt.HasText(wantRem) {
		t.Fatalf("expected remaining usage %q after clicking toggle, texts=%v", wantRem, tt.Texts())
	}
}

// TestPlanPopoverAsyncRefreshAndRemount 端到端覆盖真实 refreshPlanQuery 异步 RPC 回调链：
// 1. 打开浮层自动补查 → 转圈出现 → RPC 返回带拓扑变更（planShapeHash 变化触发 planButtonReactive 重建）→ 转圈消失；
// 2. 重建后的浮层再次点击手动刷新（拓扑不变、仅走 markStatusDirty）→ 转圈正常出现并在 RPC 返回后消失；
// 3. 刷新失败走 markDirty 清理 planBusy 并暴露错误，再次点击重试恢复。
func TestPlanPopoverAsyncRefreshAndRemount(t *testing.T) {
	a := previewApp(t)
	a.home = t.TempDir()
	now := time.Now()
	a.daemon.Usage = &planStatus{Usages: []usage.Usage{
		{Agent: "codex", Plan: "Plus", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
			{Minutes: 300, Percent: 10, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
		}},
		{Agent: "antigravity", Account: "dev@example.com"},
	}, AntigravityReading: true}

	sockDir, err := os.MkdirTemp("/tmp", "posse-plan-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "u.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	var (
		step    atomic.Int32
		started = make(chan int32, 8)
		release = make(chan struct{})
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req rpc.Request
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				n := step.Add(1)
				started <- n
				<-release
				var resp rpc.Response
				switch n {
				case 1:
					// 第 1 次：Antigravity 读数落地，触发 planShapeHash 变化并在开窗态重挂 planButton+Popover。
					st := planStatus{Usages: []usage.Usage{
						{Agent: "codex", Plan: "Plus", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
							{Minutes: 300, Percent: 20, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
						}},
						{Agent: "antigravity", Plan: "Google AI Ultra", Account: "dev@example.com", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
							{QuotaID: "gemini-weekly", Name: "Gemini Models", Minutes: 10080, Percent: 55, ResetsAt: now.Add(48 * time.Hour).UnixMilli()},
							{QuotaID: "gemini-5h", Name: "Gemini Models", Minutes: 300, Percent: 2, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
						}},
					}}
					resp.Result, _ = json.Marshal(st)
				case 2:
					// 第 2 次：拓扑完全不变，仅数值变化，检验重挂后的 Popover 仍保持 statusSig 订阅。
					st := planStatus{Usages: []usage.Usage{
						{Agent: "codex", Plan: "Plus", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
							{Minutes: 300, Percent: 42, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
						}},
						{Agent: "antigravity", Plan: "Google AI Ultra", Account: "dev@example.com", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
							{QuotaID: "gemini-weekly", Name: "Gemini Models", Minutes: 10080, Percent: 55, ResetsAt: now.Add(48 * time.Hour).UnixMilli()},
							{QuotaID: "gemini-5h", Name: "Gemini Models", Minutes: 300, Percent: 2, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
						}},
					}}
					resp.Result, _ = json.Marshal(st)
				case 3:
					resp.Error = &rpc.Error{Code: rpc.CodeInternal, Message: "usage backend busy"}
				default:
					st := planStatus{Usages: []usage.Usage{
						{Agent: "codex", Plan: "Plus", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
							{Minutes: 300, Percent: 48, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
						}},
						{Agent: "antigravity", Plan: "Google AI Ultra", Account: "dev@example.com", UpdatedAt: now.UnixMilli(), Windows: []usage.Window{
							{QuotaID: "gemini-weekly", Name: "Gemini Models", Minutes: 10080, Percent: 55, ResetsAt: now.Add(48 * time.Hour).UnixMilli()},
							{QuotaID: "gemini-5h", Name: "Gemini Models", Minutes: 300, Percent: 2, ResetsAt: now.Add(4 * time.Hour).UnixMilli()},
						}},
					}}
					resp.Result, _ = json.Marshal(st)
				}
				b, _ := json.Marshal(resp)
				_, _ = c.Write(append(b, '\n'))
			}(conn)
		}
	}()
	a.c = &client.Client{Socket: sock}

	waitReq := func(want int32) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("rpc step = %d, want %d", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for usage.refresh #%d", want)
		}
	}

	tt := newTester(func() { a.statusBarView() }, 960, 560)
	tt.Frame()
	planBtn, ok := tt.Find(L().UsageTitle())
	if !ok {
		t.Fatalf("plan button missing: %v", tt.Texts())
	}

	// 1. 点击打开浮层，自动触发 Codex 补查（#1），期间显示转圈。
	tt.ClickAt(planBtn.Center())
	settle(tt)
	waitReq(1)
	if _, ok := tt.Find(L().UsageRefreshing()); !ok {
		t.Fatalf("expected spinner during auto refresh #1, texts=%v", tt.Texts())
	}
	release <- struct{}{}
	until(t, tt, "refresh #1 settled", func() bool {
		_, spinning := tt.Find(L().UsageRefreshing())
		return !a.planBusy && !spinning && tt.HasText("Google AI Ultra")
	})

	// 2. 重挂后的浮层点手动刷新（#2，拓扑不变仅 statusSig 刷新），转圈正常结束并展示 42%。
	refreshBtn, ok := tt.Find(L().UsageRefreshTip())
	if !ok {
		t.Fatalf("refresh button missing after remount, texts=%v", tt.Texts())
	}
	tt.ClickAt(refreshBtn.Center())
	settle(tt)
	waitReq(2)
	if _, ok := tt.Find(L().UsageRefreshing()); !ok {
		t.Fatalf("expected spinner during manual refresh #2, texts=%v", tt.Texts())
	}
	release <- struct{}{}
	want42 := L().UsageShownPercent(L().UsageUsed(), "42%")
	until(t, tt, "refresh #2 settled", func() bool {
		_, spinning := tt.Find(L().UsageRefreshing())
		return !a.planBusy && !spinning && tt.HasText(want42)
	})

	// 3. 失败分支（#3）走 markDirty 清掉 planBusy 并记录 a.err，随后再次重试（#4）恢复。
	refreshBtn, ok = tt.Find(L().UsageRefreshTip())
	if !ok {
		t.Fatal("refresh button missing before error case")
	}
	tt.ClickAt(refreshBtn.Center())
	settle(tt)
	waitReq(3)
	release <- struct{}{}
	until(t, tt, "refresh #3 error settled", func() bool {
		_, spinning := tt.Find(L().UsageRefreshing())
		return !a.planBusy && !spinning && a.err != ""
	})
	a.err = ""

	refreshBtn, ok = tt.Find(L().UsageRefreshTip())
	if !ok {
		t.Fatal("refresh button missing after error recovery")
	}
	tt.ClickAt(refreshBtn.Center())
	settle(tt)
	waitReq(4)
	release <- struct{}{}
	want48 := L().UsageShownPercent(L().UsageUsed(), "48%")
	until(t, tt, "refresh #4 retry settled", func() bool {
		_, spinning := tt.Find(L().UsageRefreshing())
		return !a.planBusy && !spinning && tt.HasText(want48)
	})
}

// TestStatusBarPopoversReactiveIsolation 覆盖 statusBarView() 下的内存浮层与设备插件浮层：
// 验证两者在按键门控 ui.DynamicOn（inBuild > 0）下均保持独立域订阅，且内存浮层响应语言切换。
func TestStatusBarPopoversReactiveIsolation(t *testing.T) {
	a := previewApp(t)
	a.loaded = true
	a.mem.poll.at = time.Now()
	a.mem.rows = []memWorkspace{{id: "w1", label: "MemBefore", kb: 32 * 1024}}
	a.mem.terms = 32 * 1024
	a.selfKB = 64 * 1024
	a.plugins.plugins = []plugin.Installed{{
		State: plugin.EntryState{Enabled: true},
		Manifest: plugin.Manifest{
			ID:          "posse.test.device",
			Contributes: plugin.Contributes{DeviceProvider: &plugin.DeviceProviderSpec{}},
		},
	}}
	a.pluginDev.lastRefresh = time.Now()
	a.pluginDev.devices = []plugin.DeviceInfo{{PluginID: "posse.test.device", Platform: "android", ID: "dev-1", Name: "PixelBefore", State: "online", Connected: true, Controllable: true}}

	tt := newTester(func() { a.statusBarView() }, 960, 520)
	tt.Frame()

	// 1. 内存浮层：在 statusBarView() 中打开，markMemoryDirty 刷新且 SetLocale("en") 即时切换语言。
	a.mem.open = true
	a.markDirty()
	settle(tt)
	if !tt.HasText("MemBefore") {
		t.Fatalf("expected MemBefore in statusBarView memory popover, texts=%v", tt.Texts())
	}
	a.mem.rows = []memWorkspace{{id: "w1", label: "MemAfter", kb: 48 * 1024}}
	a.mem.terms = 48 * 1024
	a.markMemoryDirty()
	settle(tt)
	if !tt.HasText("MemAfter") {
		t.Fatalf("memory popover did not refresh on markMemoryDirty, texts=%v", tt.Texts())
	}
	tt.SetLocale("en")
	settle(tt)
	if !tt.HasText(locales.In("en").MemoryTitle()) {
		t.Fatalf("memory popover did not update on locale switch to en, texts=%v", tt.Texts())
	}
	tt.SetLocale("zh-Hans")
	a.mem.open = false
	a.markDirty()
	settle(tt)

	// 2. 设备插件浮层：在 statusBarView() 中打开，markDeviceDirty 实时刷新设备列表。
	a.pluginDev.popOpen = true
	a.markDeviceDirty()
	settle(tt)
	if !tt.HasText("PixelBefore") {
		t.Fatalf("expected PixelBefore in device popover, texts=%v", tt.Texts())
	}
	a.pluginDev.devices = []plugin.DeviceInfo{{PluginID: "posse.test.device", Platform: "android", ID: "dev-1", Name: "PixelAfter", State: "online", Connected: true, Controllable: true}}
	a.markDeviceDirty()
	settle(tt)
	if !tt.HasText("PixelAfter") {
		t.Fatalf("device popover did not refresh on markDeviceDirty, texts=%v", tt.Texts())
	}
}

// TestReactiveOnSubscribesAcrossInBuildAndDomains 验证 reactiveOn 只在同域且未跨非跟踪边界时去重：
// 覆盖按键门控 ui.DynamicOn、不同细粒度域、bumpedWithRev 正反分支，以及跨 Owner.Run 非跟踪边界不产生 UntrackedRead。
func TestReactiveOnSubscribesAcrossInBuildAndDomains(t *testing.T) {
	a := previewApp(t)
	var (
		keyedLabel        = "k-init"
		pluginLabel       = "p-init"
		statusLabel       = "s-init"
		subsumedRevLabel  = "sr-init"
		isolatedRevLabel  = "pr-init"
		outerBuilds       = 0
		nestedBuilds      = 0
		statusOuterBuilds = 0
		statusRevBuilds   = 0
		pluginOuterBuilds = 0
		pluginRevBuilds   = 0
	)
	localSig := ui.NewSignal("loc-init")
	tt := newTester(func() {
		// 1. 按键门控 ui.DynamicOn（inBuild++、不置 reactiveSig）内嵌 reactiveOn(statusSig)
		ui.DynamicOn(func() int { return 1 }, func(int) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			a.reactiveOn((*appSignals).statusSig, func() {
				ui.Text(keyedLabel)
			})
		})
		// 2. settingsSig 内嵌 pluginsSig：markPluginsDirty 仅推 pluginsSig 时仍应刷新内层
		a.reactiveOn((*appSignals).settingsSig, func() {
			a.reactiveOn((*appSignals).pluginsSig, func() {
				ui.Text(pluginLabel)
			})
		})
		// 3. rev 内嵌 statusSig + 同域 rev：statusSig 独立刷新，同域 rev 仍去重不重复构建
		a.reactive(func() {
			outerBuilds++
			a.reactive(func() {
				nestedBuilds++
			})
			a.reactiveOn((*appSignals).statusSig, func() {
				ui.Text(statusLabel)
			})
		})
		// 4. bumpedWithRev 正分支：statusSig 内嵌 rev 保持去重，且 markStatusDirty/markDirty 均可刷新
		a.reactiveOn((*appSignals).statusSig, func() {
			statusOuterBuilds++
			a.reactive(func() {
				statusRevBuilds++
				ui.Text(subsumedRevLabel)
			})
			// 5. 跨 Owner.Run（ui.DynamicOn）非跟踪边界后同域 reactiveOn(statusSig) 不得短路，
			//    既能正常响应局部 Signal 与 curTheme()，也不产生 UntrackedRead。
			ui.DynamicOn(func() int { return 1 }, func(int) {
				a.reactiveOn((*appSignals).statusSig, func() {
					_ = curTheme()
					ui.Text(localSig.Get())
				})
			})
		})
		// 6. bumpedWithRev 反分支：pluginsSig 不随 bump() 推进，内嵌 rev 不得去重，markDirty 须独立刷新内层
		a.reactiveOn((*appSignals).pluginsSig, func() {
			pluginOuterBuilds++
			a.reactive(func() {
				pluginRevBuilds++
				ui.Text(isolatedRevLabel)
			})
		})
	}, 400, 200)
	tt.Frame()
	if !tt.HasText("k-init") || !tt.HasText("p-init") || !tt.HasText("s-init") ||
		!tt.HasText("sr-init") || !tt.HasText("pr-init") || !tt.HasText("loc-init") {
		t.Fatalf("initial labels missing: %v", tt.Texts())
	}
	if outerBuilds == 0 || outerBuilds != nestedBuilds {
		t.Fatalf("expected deduplicated initial rev builds, got outer=%d nested=%d", outerBuilds, nestedBuilds)
	}
	if statusOuterBuilds == 0 || statusOuterBuilds != statusRevBuilds {
		t.Fatalf("expected statusSig->rev to be deduplicated, got outer=%d inner=%d", statusOuterBuilds, statusRevBuilds)
	}
	baseBuilds := outerBuilds
	baseStatusBuilds := statusOuterBuilds

	// 局部 Signal 在跨越 Owner.Run 后的同域 reactiveOn 内应独立响应且零 UntrackedRead。
	localSig.Set("loc-updated")
	tt.Frame()
	if !tt.HasText("loc-updated") {
		t.Fatalf("local signal inside cross-boundary reactiveOn did not update: %v", tt.Texts())
	}
	if statusOuterBuilds != baseStatusBuilds {
		t.Fatalf("local signal update should not rebuild outer statusSig scope: before=%d after=%d", baseStatusBuilds, statusOuterBuilds)
	}

	keyedLabel = "k-updated"
	statusLabel = "s-updated"
	subsumedRevLabel = "sr-status"
	a.markStatusDirty()
	tt.Frame()
	if !tt.HasText("k-updated") || !tt.HasText("s-updated") || !tt.HasText("sr-status") {
		t.Fatalf("markStatusDirty did not update statusSig scopes: %v", tt.Texts())
	}
	if outerBuilds != baseBuilds {
		t.Fatalf("markStatusDirty should not rebuild outer rev scope: before=%d after=%d", baseBuilds, outerBuilds)
	}
	if statusOuterBuilds != baseStatusBuilds+1 || statusRevBuilds != statusOuterBuilds {
		t.Fatalf("expected statusSig->rev deduplicated after markStatusDirty: outer=%d inner=%d", statusOuterBuilds, statusRevBuilds)
	}

	pluginLabel = "p-updated"
	a.markPluginsDirty()
	tt.Frame()
	if !tt.HasText("p-updated") {
		t.Fatalf("markPluginsDirty did not update pluginsSig nested inside settingsSig: %v", tt.Texts())
	}
	afterPluginOuter := pluginOuterBuilds
	afterPluginRev := pluginRevBuilds

	isolatedRevLabel = "pr-dirty"
	a.markDirty()
	tt.Frame()
	if outerBuilds != baseBuilds+1 || nestedBuilds != baseBuilds+1 {
		t.Fatalf("same-domain nested reactive should stay deduplicated: outer=%d nested=%d want=%d", outerBuilds, nestedBuilds, baseBuilds+1)
	}
	if !tt.HasText("pr-dirty") {
		t.Fatalf("markDirty did not refresh rev nested inside pluginsSig: %v", tt.Texts())
	}
	if pluginOuterBuilds != afterPluginOuter || pluginRevBuilds <= afterPluginRev {
		t.Fatalf("expected pluginsSig->rev to refresh inner rev without rebuilding outer pluginsSig: outer %d->%d inner %d->%d",
			afterPluginOuter, pluginOuterBuilds, afterPluginRev, pluginRevBuilds)
	}
	if u := tt.Untracked(); len(u) != 0 {
		t.Fatalf("unexpected untracked reads across reactiveOn boundaries: %v", u)
	}
}

// TestBindWindowCtxMultiWindowAndDynamicRebuild 验证 bindWindowCtx 按上下文独立计数并保序：
// 1. 副窗口（如设置窗/角色窗）打开与关闭不会劫持或清空仍存活主窗口的 postCtx；
// 2. 主窗口内 DynamicOn 先建新子树、后清旧子树重建后，postCtx 仍保持有效；
// 3. 所有窗口关闭后，postCtx 干净归零不泄漏。
func TestBindWindowCtxMultiWindowAndDynamicRebuild(t *testing.T) {
	a := previewApp(t)
	var mainCtx, auxCtx *ui.Context
	branch := ui.NewSignal(1)

	ttMain := newTester(func() {
		mainCtx = ui.Current()
		ui.DynamicOn(branch.Get, func(int) {
			a.reactiveOn((*appSignals).statusSig, func() {
				ui.Text("main")
			})
		})
	}, 400, 200)
	ttMain.Frame()
	if mainCtx == nil || a.sigs.postCtx.Load() != mainCtx {
		t.Fatalf("postCtx after main mount = %p, want mainCtx %p", a.sigs.postCtx.Load(), mainCtx)
	}

	// 打开共用同一 owner 的副窗口（如设置窗/角色窗），不得劫持主窗口的 postCtx。
	ttAux := newTester(func() {
		auxCtx = ui.Current()
		a.reactiveOn((*appSignals).settingsSig, func() {
			ui.Text("settings")
		})
	}, 400, 200)
	ttAux.Frame()
	if auxCtx == nil || auxCtx == mainCtx {
		t.Fatalf("expected distinct auxCtx, got main=%p aux=%p", mainCtx, auxCtx)
	}
	if got := a.sigs.postCtx.Load(); got != mainCtx {
		t.Fatalf("aux window hijacked postCtx: got %p, want mainCtx %p", got, mainCtx)
	}

	// 关闭副窗口后，主窗口的 postCtx 必须完好保留，不得被清成 nil。
	ttAux.Close()
	if got := a.sigs.postCtx.Load(); got != mainCtx {
		t.Fatalf("closing aux window cleared or changed postCtx: got %p, want mainCtx %p", got, mainCtx)
	}

	// 主窗口 DynamicOn 重建（先建新子树再清理旧子树）后，postCtx 仍须有效。
	branch.Set(2)
	ttMain.Frame()
	if got := a.sigs.postCtx.Load(); got != mainCtx {
		t.Fatalf("main DynamicOn remount lost postCtx: got %p, want mainCtx %p", got, mainCtx)
	}

	// 全部窗口关闭后，postCtx 应归零。
	ttMain.Close()
	if got := a.sigs.postCtx.Load(); got != nil {
		t.Fatalf("postCtx leaked after all windows closed: got %p", got)
	}
}
