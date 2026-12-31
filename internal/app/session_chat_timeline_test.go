package app

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func TestChatTimelineRailHelpers(t *testing.T) {
	// 1. 静止态保留按轮次内容量比例变化的长短（6..14pt），悬停态展开对称波峰且远处刻度保持各自比例
	if got := chatTimelineTickWidth(0, -1, 0); got != 6 {
		t.Fatalf("idle width weight=0 = %v, want 6", got)
	}
	if got := chatTimelineTickWidth(1, -1, 0.5); got != 10 {
		t.Fatalf("idle width weight=0.5 = %v, want 10", got)
	}
	if got := chatTimelineTickWidth(2, -1, 1); got != 14 {
		t.Fatalf("idle width weight=1 = %v, want 14", got)
	}
	wantWave := []float32{10, 14, 17, 22, 28, 22, 17, 14, 10}
	for i, want := range wantWave {
		if got := chatTimelineTickWidth(i, 4, 0.5); got != want {
			t.Fatalf("wave width[%d] (hov=4, weight=0.5) = %v, want %v", i, got, want)
		}
	}
	// 远离波峰的刻度（d >= 4）继续保留各自默认比例长短
	if shortFar, longFar := chatTimelineTickWidth(0, 5, 0), chatTimelineTickWidth(0, 5, 1); shortFar != 6 || longFar != 14 {
		t.Fatalf("far ticks should keep proportional width: short=%v long=%v, want 6 and 14", shortFar, longFar)
	}

	// 2. 指针局部 Y 坐标映射与边界夹紧
	if got := chatTimelinePointerIndex(0, 10); got != 0 {
		t.Fatalf("pointer index at top = %d, want 0", got)
	}
	if got := chatTimelinePointerIndex(chatTimelineRailPadY+2*chatTimelineTickPitch+1, 10); got != 2 {
		t.Fatalf("pointer index at row 2 = %d, want 2", got)
	}
	if got := chatTimelinePointerIndex(999, 10); got != 9 {
		t.Fatalf("pointer index past bottom = %d, want 9", got)
	}
	if got := chatTimelinePointerIndex(10, 0); got != -1 {
		t.Fatalf("pointer index for empty rail = %d, want -1", got)
	}

	// 3. 视口可见轮次闭区间计算
	rows := []cardTranscriptRow{
		{id: "u1", kind: cardRowEntry, role: "user", msgID: "u1"},
		{id: "a1", kind: cardRowEntry, role: "assistant", msgID: "a1"},
		{id: "u2", kind: cardRowEntry, role: "user", msgID: "u2"},
		{id: "s2", kind: cardRowStepGroup, msgID: "s2"},
		{id: "a2", kind: cardRowEntry, role: "assistant", msgID: "a2"},
		{id: "u3", kind: cardRowEntry, role: "user", msgID: "u3"},
		{id: "a3", kind: cardRowEntry, role: "assistant", msgID: "a3"},
	}
	// 视口顶落在 a1、底落在 a2（半开 [1, 5)）：应覆盖 u1..u2
	if got := computeChatVisibleTurnRange(rows, 1, 5, false); got != (chatVisibleTurnRange{firstID: "u1", lastID: "u2"}) {
		t.Fatalf("range [1,5) = %+v, want u1..u2", got)
	}
	// 贴底时末轮必包含
	if got := computeChatVisibleTurnRange(rows, 3, 7, true); got != (chatVisibleTurnRange{firstID: "u2", lastID: "u3"}) {
		t.Fatalf("range [3,7) atEnd = %+v, want u2..u3", got)
	}
	// 首帧未布局 (0, 0) 按贴底兜底末轮
	if got := computeChatVisibleTurnRange(rows, 0, 0, true); got != (chatVisibleTurnRange{firstID: "u3", lastID: "u3"}) {
		t.Fatalf("range (0,0) atEnd = %+v, want u3..u3", got)
	}

	// 4. 助手回复结构化摘要（段落 + 加粗小节 + 列表 + 行内标记剥离 + 截断）
	lines, trunc := extractChatReplyPreviewLines("已完成两项调整。\n\n**Claude Code CLI 已同步**\n- 默认模型为 `DeepSeek` 见 [配置](config.json)\n- 第四条超出上限会被截断")
	if !trunc || len(lines) != 3 {
		t.Fatalf("extractChatReplyPreviewLines got len=%d trunc=%v lines=%+v, want len=3 trunc=true", len(lines), trunc, lines)
	}
	if lines[0].Kind != chatReplyLineBody || lines[0].Text != "已完成两项调整。" {
		t.Fatalf("line 0 = %+v", lines[0])
	}
	if lines[1].Kind != chatReplyLineHeading || lines[1].Text != "Claude Code CLI 已同步" {
		t.Fatalf("line 1 = %+v", lines[1])
	}
	if lines[2].Kind != chatReplyLineBullet || !strings.Contains(lines[2].Text, "默认模型为 DeepSeek 见 配置") || !strings.HasSuffix(lines[2].Text, "…") {
		t.Fatalf("line 2 = %+v", lines[2])
	}

	// 5. 深浅色配色层次：悬停焦点 > 静止视口可见 > 静止视口外，且悬停导轨时非焦点统一压暗
	for _, dark := range []bool{true, false} {
		dimIdle := chatTimelineTickColor(dark, false, false, false)
		visIdle := chatTimelineTickColor(dark, false, false, true)
		dimHov := chatTimelineTickColor(dark, false, true, true)
		focusHov := chatTimelineTickColor(dark, true, true, false)
		if dimIdle != dimHov {
			t.Fatalf("dark=%v: hovered rail non-focused tick (%v) should dim to idle dim (%v)", dark, dimHov, dimIdle)
		}
		if visIdle == dimIdle || focusHov == visIdle {
			t.Fatalf("dark=%v: expected distinct dim (%v) / visible (%v) / focus (%v) colors", dark, dimIdle, visIdle, focusHov)
		}
	}

	// 6. 零重排动画器：帧率无关（60fps vs 120fps 同耗时一致）、收敛后自动停帧、ReduceMotion 即刻到位
	runAnim := func(fps int, steps int) (float32, float32, bool) {
		an := newChatTimelineAnimator(1)
		an.setTarget(0, 6, 0.18)
		an.markReady()
		t0 := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
		if an.step(t0, false) {
			t.Fatal("settled initial animator should not request repaint")
		}
		an.setTarget(0, 28, 1.0)
		// t=0 首帧锚定动画起点
		if !an.step(t0, false) {
			t.Fatal("awakened animator should request repaint")
		}
		stepDur := time.Second / time.Duration(fps)
		moving := true
		for i := 1; i <= steps; i++ {
			moving = an.step(t0.Add(time.Duration(i)*stepDur), false)
		}
		return an.curW[0], an.curA[0], moving
	}
	// 6 帧@60fps 与 12 帧@120fps 均为精确 100ms
	w60, a60, _ := runAnim(60, 6)
	w120, a120, _ := runAnim(120, 12)
	if math.Abs(float64(w60-w120)) > 0.05 || math.Abs(float64(a60-a120)) > 0.005 {
		t.Fatalf("frame-rate independence drift: 60fps=(%.3f, %.4f) vs 120fps=(%.3f, %.4f)", w60, a60, w120, a120)
	}
	wEnd, aEnd, stillMoving := runAnim(120, 72)
	if stillMoving || wEnd != 28 || aEnd != 1.0 {
		t.Fatalf("animator did not settle to idle: moving=%v w=%v a=%v", stillMoving, wEnd, aEnd)
	}
	rm := newChatTimelineAnimator(1)
	rm.setTarget(0, 6, 0.18)
	rm.markReady()
	rm.setTarget(0, 28, 1.0)
	rm.step(time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC), true)
	if rm.curW[0] != 28 {
		t.Fatalf("ReduceMotion should snap width immediately to 28, got %v", rm.curW[0])
	}
}

func TestSessionChatTimelineRailWaveAndPreview(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}

	type turnSpec struct {
		user  string
		reply string
	}
	specs := []turnSpec{
		{"先检查磁盘空间分布", "查了一下，你的 Mac 硬盘快满了，可用空间只剩 18 GB，建议先清理构建缓存。"},
		{"先不清理", "好的，暂时不动任何文件，先记录当前占用明细供你决定。"},
		{"Go 编译缓存 为什么这么多 先清理掉", "我先核对 Go 缓存路径和当前磁盘占用，再按安全命令清理并复测剩余空间。"},
		{"已用内存怎么这么高", "Go 缓存已清理，成功释放约 27.6 GB。\n现在剩余 276.4 GB。"},
		{"再看下", "现在比刚才好很多，但内存压力仍然偏高。\n\n**前后对比**\n- 可用磁盘提升 27.6 GB"},
		{"删掉另外那台 没有在使用的", "已删除闲置的 49A432AA 模拟器。\n- 保留 957D8EB3，Posse 测试实例继续运行。"},
		{"帮我本机的 Claude code cli 改一下配置", "桌面端的 DeepSeek 密钥已加密保存，按后台约定不会自动弹出系统授权窗口。"},
		{"可以", ""}, // 无助手文本回复：验证单行紧凑预览浮卡
		{"[Image #1] 这个 mcp 帮我清理一下", "我会一并移除截图箭头指向的残留项，并同步刷新配置缓存。"},
		{"iphone-use 和 iphone-sim 清理范围确认", "按你最新的范围，只移除旧版临时依赖，保留当前仍在使用的本机工具。"},
		{"iphone-use 还有残留吗", "还有一点残留，刚刚已补清理。\n- 13 个历史 MCP 缓存文件，已删除。"},
		{"iPhone-use 也清理干净", "已复检相关目录与启动项，未发现其他残留进程或配置文件。"},
		{"- 整机卸载 iPhoneUse，包括相关 CLI", "已完成两项调整。\n\n**Claude Code CLI 已与桌面端对齐**\n- 默认模型为 DeepSeek Flash"},
		{"再跑一遍健康检查确认", "CPU 与磁盘 I/O 均已恢复平稳，后台无异常高占用进程。"},
		{"看下 我电脑为什么卡卡的", "我先连续采样 CPU、内存、磁盘与后台进程状态，看看卡顿时哪些进程持续占满资源。仅做只读检查，不关闭应用。"},
	}

	var msgs []history.ChatMessage
	for i, sp := range specs {
		uID := fmt.Sprintf("u%d", i+1)
		msgs = append(msgs, history.ChatMessage{
			ID:        uID,
			Role:      "user",
			Timestamp: ts(i * 30),
			Blocks:    []history.ChatBlock{{Type: "text", Text: sp.user}},
		})
		if sp.reply != "" {
			msgs = append(msgs, history.ChatMessage{
				ID:        fmt.Sprintf("a%d", i+1),
				Role:      "assistant",
				Timestamp: ts(i*30 + 10),
				Blocks:    []history.ChatBlock{{Type: "text", Text: sp.reply}},
			})
		}
	}

	wsDir := t.TempDir()
	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:     p.Terminal,
			Agent:        "codex",
			SessionID:    "sess-timeline-wave",
			Messages:     msgs,
			BeforeOffset: 0,
			EndOffset:    2048,
		}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	a.state.DefaultSessionView = sessionViewChat
	a.state.SessionButtonsHidden = false
	w := &a.workspaces[0]
	w.Path = wsDir
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true, Dir: wsDir,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-timeline-wave"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 820)
	tt.SetDark(true)
	settle(tt)

	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "timeline 15 turns loaded", func() bool {
		return tt.HasText("看下 我电脑为什么卡卡的")
	})

	shotDir := strings.TrimSpace(os.Getenv("POSSE_TIMELINE_SHOT_DIR"))
	if shotDir != "" {
		_ = os.MkdirAll(shotDir, 0o755)
		saveCardPNG(t, tt, filepath.Join(shotDir, "01_dark_idle.png"))
	}

	// 1. 悬停末轮（索引 14）：预览浮卡出现在导轨左侧且垂直对齐末轮刻度，无旧版“第 N 轮”徽标
	lastLabel := m.ChatTimelineTurnLabel(15, "看下 我电脑为什么卡卡的")
	lastRect, ok := tt.Find(lastLabel)
	if !ok {
		t.Fatalf("missing last tick label %q", lastLabel)
	}
	if err := tt.Hover(lastLabel); err != nil {
		t.Fatalf("hover last tick: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	settle(tt)
	if !tt.HasText("我先连续采样 CPU") {
		t.Fatalf("preview card missing reply body after hover last tick, texts=%v", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if txt == m.ChatTimelineTurnBadge(15) {
			t.Fatalf("preview card should not render legacy turn badge %q", txt)
		}
	}
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "02_dark_hover_last.png"))
	}

	// 2. 悬停带列表的中间轮（第 6 轮）：验证预览浮卡在导轨左侧、垂直居中对齐该刻度且渲染列表圆点
	mid6Label := m.ChatTimelineTurnLabel(6, "删掉另外那台 没有在使用的")
	mid6Rect, ok := tt.Find(mid6Label)
	if !ok {
		t.Fatalf("missing turn 6 tick %q", mid6Label)
	}
	if err := tt.Hover(mid6Label); err != nil {
		t.Fatalf("hover turn 6: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	settle(tt)
	bulletRect, ok := tt.Find("•")
	if !ok {
		t.Fatalf("preview card missing bullet marker for list reply, texts=%v", tt.Texts())
	}
	// 预览浮卡必须在右侧导轨的左边
	if bulletRect.X >= mid6Rect.X {
		t.Fatalf("preview card (x=%v) should appear to the left of right-side rail (x=%v)", bulletRect.X, mid6Rect.X)
	}
	// 预览浮卡垂直位置应贴近当前悬停刻度
	if math.Abs(float64((bulletRect.Y+bulletRect.H/2)-(mid6Rect.Y+mid6Rect.H/2))) > 90 {
		t.Fatalf("preview card vertical alignment drifted from hovered tick: bullet=%+v tick=%+v", bulletRect, mid6Rect)
	}
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "03_dark_hover_mid_list.png"))
	}

	// 3. 悬停无助手回复的短轮次（第 8 轮「可以」）：仅渲染标题且紧凑高度
	shortLabel := m.ChatTimelineTurnLabel(8, "可以")
	if err := tt.Hover(shortLabel); err != nil {
		t.Fatalf("hover short turn 8: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	settle(tt)
	if tt.HasText("•") {
		t.Fatalf("short turn without reply should not leak previous bullet preview")
	}
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "04_dark_hover_short.png"))
	}

	// 4. 悬停第 13 轮（段落 + 加粗小节 + 列表）并切换浅色主题验证
	richLabel := m.ChatTimelineTurnLabel(13, "- 整机卸载 iPhoneUse，包括相关 CLI")
	if err := tt.Hover(richLabel); err != nil {
		t.Fatalf("hover turn 13: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	settle(tt)
	if !tt.HasText("Claude Code CLI 已与桌面端对齐") {
		t.Fatalf("preview card missing heading line for turn 13")
	}
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "05_dark_hover_rich.png"))
	}
	tt.SetDark(false)
	settle(tt)
	if err := tt.Hover(richLabel); err != nil {
		t.Fatalf("hover turn 13 in light mode: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	settle(tt)
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "06_light_hover_rich.png"))
	}

	// 5. 点击第 2 轮刻度跳转并验证 flashMsgID 与零 Untracked 读
	turn2Label := m.ChatTimelineTurnLabel(2, "先不清理")
	if err := tt.Click(turn2Label); err != nil {
		t.Fatalf("click turn 2 tick: %v", err)
	}
	settle(tt)
	cv := a.cardViews["t1"]
	if cv == nil || cv.flashMsgID != "u2" {
		t.Fatalf("clicking turn 2 did not set flashMsgID=u2, got %+v", cv)
	}

	// 6. 鼠标移离导轨后预览浮卡消失，且确认最后一条刻度仍在右侧
	tt.MoveTo(ui.Point{X: 20, Y: 20})
	tt.Advance(200 * time.Millisecond)
	settle(tt)
	if tt.HasText("Claude Code CLI 已与桌面端对齐") && lastRect.X < 600 {
		t.Fatalf("unexpected rail position or leaked preview")
	}
	assertNoChatUntracked(t, tt)
}
