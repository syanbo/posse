package app

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

// buildBotCardsFixture 构造包含 1:1 机器人直聊全场景（长技能列表、摘要、关键消息、交付文件与测试结果、
// 已停止可重试、冲突优先 worktree、挂起权限审批完整命令、已决来源回显、排队队列、第三方飞书只读卡片）的真实预览状态。
func buildBotCardsFixture(t *testing.T) (*app, *ui.Tester, *fakeDaemon) {
	t.Helper()
	a, tt, f := discTester(t, map[string]rpc.Handler{
		"discussion.permission.decide": func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"decided": true}, nil
		},
		"bot.chat.config": func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"pending": false}, nil
		},
		"bot.chat.reset": func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"archived": "fp/bot_cards_1", "discussion": map[string]any{"key": "fp/bot_cards_new"}}, nil
		},
		"discussion.restart_session": func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"discussion": "fp/bot_cards_1", "restarted": 1, "stopped": 0}, nil
		},
	})
	now := time.Now()
	t1 := now.Add(-12 * time.Minute)
	t2 := now.Add(-10 * time.Minute)
	t3 := now.Add(-8 * time.Minute)
	t4 := now.Add(-2 * time.Minute)
	keyAt := t2

	bot := store.Bot{
		ID:                 "bot_dev",
		Name:               "研发搭档",
		Description:        "负责排查线上缺陷、编写修复补丁与回归单测",
		Agent:              "claude",
		Model:              "claude-sonnet-4-5",
		Effort:             "medium",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: "w5",
		WritePaths:         []string{"internal/app", "internal/daemon", "internal/store", "internal/lark", "locales", "mobile/lib", "docs"},
	}
	a.roles.loaded = true
	a.roles.list = []store.Bot{bot}
	a.modelCatalogs = map[string]agent.ModelList{
		"claude": {
			Agent:        "claude",
			DefaultModel: "claude-sonnet-4-5",
			Models: []agent.ModelOption{
				{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", Efforts: []string{"low", "medium", "high"}},
				{ID: "claude-opus-4-6", Label: "Claude Opus 4.6", Efforts: []string{"medium", "high"}},
			},
			Efforts: []string{"low", "medium", "high"},
		},
	}

	chatKey := "fp/bot_cards_1"
	info := discSummary{
		Key:          chatKey,
		Title:        "消息卡片与飞书联动联调",
		Description:  "1:1 机器人直聊专项验证",
		ProjectID:    "p5",
		ProjectName:  "Skill",
		WorkspaceID:  "w5",
		Status:       "active",
		MsgSeq:       7,
		CreatedAt:    now.Add(-2 * time.Hour),
		BotID:        bot.ID,
		Lark:         true,
		LarkChatType: "p2p",
		Summary:      "已完成 Store 迁移与审批回调收口，正在核验桌面卡片交互。",
		SummaryBy:    "研发搭档",
		Members:      1,
	}

	extSent := now.Add(-9 * time.Minute)
	msgs := []discMessage{
		{
			ID: "m_ext", Seq: 1, Kind: "user", AuthorName: "CI Bot", AuthorID: "fp_other", CreatedAt: extSent,
			Body: "CI 告警卡片",
			Card: &store.ExternalCard{
				Platform:    "lark",
				Source:      "CI 监控机器人",
				Title:       "生产构建告警 #421",
				Subtitle:    "prod-cluster",
				Body:        "发现 **1 项测试失败**，请核对回滚窗口。",
				Fields:      []store.CardField{{Label: "服务", Value: "gateway"}, {Label: "分支", Value: "feat/mygo-1.0"}},
				Links:       []store.CardLink{{Label: "查看日志", URL: "https://ci.example.com/builds/421"}},
				SentAt:      &extSent,
				TemplateID:  "AAq001",
				Degraded:    true,
				DegradeNote: "Interactive buttons or unsupported components are omitted in read-only view.",
				Fallback:    "生产构建告警 #421\n服务: gateway\n分支: feat/mygo-1.0",
				ReadOnly:    true,
			},
		},
		{ID: "m_u1", Seq: 2, Kind: "user", Body: "检查一下审批同步逻辑并补单测。", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_done", CreatedAt: t1},
		{
			ID: "m_r1", Seq: 3, Kind: "reply", AuthorMember: "mb_dev", AuthorName: "研发搭档", AuthorAgent: "claude", Execution: "x_done", Outcome: "done",
			Body: "已完成审批同步修复与单测补充：\n\n- 补齐跨端并发防重与迟到回调收口\n- 增加真实文件归属与测试状态抽取", CreatedAt: t2, KeyAt: &keyAt,
		},
		{ID: "m_u2", Seq: 4, Kind: "user", Body: "上一轮被我停掉了，检查是否能直接看到重试按钮。", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_stopped", CreatedAt: t3},
		{ID: "m_u3", Seq: 5, Kind: "user", Body: "跑一下完整回归测试。", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_run", CreatedAt: t4},
		{ID: "m_u4", Seq: 6, Kind: "user", Body: "顺便整理发布说明（排队第一条）", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_q1", CreatedAt: now.Add(-60 * time.Second)},
		{ID: "m_u5", Seq: 7, Kind: "user", Body: "最后检查多语言遗漏（排队第二条）", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_q2", CreatedAt: now.Add(-30 * time.Second)},
	}

	execs := map[string]discExec{
		"x_done": {
			ID: "x_done", Member: "mb_dev", Message: "m_u1", State: "done", Agent: "claude", Model: "claude-sonnet-4-5", Effort: "medium",
			WorkspaceID: "w5", WorkspaceLabel: "Skill/main", StartedAt: &t1, EndedAt: &t2, TraceCount: 24,
			Deliverable: &store.ExecTraceDeliverable{
				Tools: 5, Commands: 2,
				Files: []store.ExecTraceFile{{Path: "internal/daemon/permission.go", Op: "edit"}, {Path: "internal/lark/gateway.go", Op: "edit"}},
				Tests: []store.ExecTraceTest{{Command: "go test ./internal/lark/...", Status: "passed"}},
			},
		},
		"x_stopped": {
			ID: "x_stopped", Member: "mb_dev", Message: "m_u2", State: "stopped", Reason: "stopped by the user",
			Agent: "claude", WorkspaceID: "w5", WorkspaceLabel: "Skill/main", CreatedAt: t3,
		},
		"x_run": {
			ID: "x_run", Member: "mb_dev", Message: "m_u3", State: "running", Agent: "claude", Model: "claude-sonnet-4-5", Effort: "medium",
			WorkspaceID: "w5", WorkspaceLabel: "Skill/main", TaskID: "k_dev", Worker: "t_dev", Terminal: true, StartedAt: &t4,
		},
		"x_q1": {
			ID: "x_q1", Member: "mb_dev", Message: "m_u4", State: "queued", Agent: "claude", WorkspaceID: "w5", WorkspaceLabel: "Skill/main",
			CreatedAt: now.Add(-60 * time.Second), QueueOrder: 1001,
		},
		"x_q2": {
			ID: "x_q2", Member: "mb_dev", Message: "m_u5", State: "queued", Agent: "claude", WorkspaceID: "w5", WorkspaceLabel: "Skill/main",
			CreatedAt: now.Add(-30 * time.Second), QueueOrder: 1002,
		},
	}

	mem := discMember{
		ID: "mb_dev", Discussion: chatKey, Name: "研发搭档",
		Agent: "claude", Model: "claude-opus-4-6", Effort: "high", Permission: store.BotPermAsk,
		WorkspaceID: "w5", WorkspaceLabel: "Skill/main", BotID: bot.ID,
		TaskID: "k_dev", Worker: "t_dev", ConfigVersion: 3, WorkerConfig: 2, ApplyPending: true,
		Terminal: &terminalInfo{ID: "t_dev", WorkspaceID: "w5", Agent: "claude", Running: true, AgentState: state("working")},
	}

	a.disc.list = []discSummary{info}
	a.disc.sel = chatKey
	a.disc.panel = true
	a.disc.pendingWorker = map[string]discBotPendingInfo{
		chatKey: {Worker: "t_dev", Agent: "claude", Model: "claude-sonnet-4-5", Effort: "medium", WorkspaceID: "w5", WorkspaceLabel: "Skill/main"},
	}
	a.disc.d = &discDetail{
		key: chatKey, info: info, members: []discMember{mem}, msgs: msgs, execs: execs, keyMsgs: []discMessage{msgs[2]},
		md:   map[string][]mdBlock{},
		live: map[string]string{"t_dev": "working"},
		progress: map[string]discProgress{
			"x_run": {
				Tool:      "Bash",
				ToolInput: "go test ./internal/daemon/...",
				Subagents: 2,
				Draft:     "### 回归测试进展\n\n正在执行 `internal/daemon` 竞态验证，已完成 **4/4** 用例。",
			},
		},
		perms: []discPerm{{
			ID: "perm_ui_1", ExecID: "x_run", Worker: "t_dev", Member: "mb_dev", Agent: "claude",
			Tool:        "Bash",
			Summary:     "git status && go test ./...",
			FullCommand: "cd /Users/x/Skill\ngit status --short\ngo test -race ./internal/daemon/...\ngo test -race ./internal/lark/...\necho done",
			Workspace:   "/Users/x/Skill",
			RuleLabel:   "go test",
			CreatedAt:   now,
		}},
		resolvedPerms: []discResolvedPerm{{
			ID: "perm_done_1", Worker: "t_dev", Agent: "claude", Tool: "Edit", Summary: "internal/lark/gateway.go",
			Behavior: "allow", Source: "feishu", CreatedAt: t4.Add(10 * time.Second), ResolvedAt: t4.Add(15 * time.Second),
		}},
		queuedDrafts: []store.DiscQueuedMessage{{
			ID: "dq_preview_1", Discussion: chatKey, Body: "核对完成后发一条飞书总结（预发送草稿）",
			State: store.DiscQueueStateQueued, CreatedAt: now.Add(-15 * time.Second),
		}},
		follow: true,
	}
	a.disc.details = map[string]*discDetail{chatKey: a.disc.d}
	a.openDiscTab(chatKey)
	a.markDirty()
	tt.Resize(1360, 840)
	settle(tt)
	return a, tt, f
}

// TestBotSessionCardsAndInteractionsGuard 覆盖目标 1-5 & 7 全部桌面交互守卫，并在指定目录输出真实渲染截图。
func TestBotSessionCardsAndInteractionsGuard(t *testing.T) {
	a, tt, _ := buildBotCardsFixture(t)

	// 1. 右侧栏（目标 1）：不重复「成员」，呈现执行环境/摘要/关键消息/会话信息，长可写路径列表可展开
	if !tt.HasText("执行环境") || !tt.HasText("会话信息") || !tt.HasText("并行开新") || !tt.HasText("归档换新") {
		t.Fatalf("missing bot inspector sections; texts=%v", tt.Texts())
	}
	if !tt.HasText("展开全部（7）") {
		t.Fatalf("expected expandable writePaths button, texts=%v", tt.Texts())
	}
	if err := tt.Click("展开全部（7）"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !tt.HasText("docs") || !tt.HasText("收起") {
		t.Fatalf("expected expanded writePaths list after click")
	}

	// 2. 目标 2：忙时独立排队托盘仅展示本地预发送草稿（不与正文 ExecQueued 重复），底部克制「下轮生效」提示保留，旧冗余排队条与输入框顶部横幅均已移除
	if !tt.HasText("排队消息") || !tt.HasText("核对完成后发一条飞书总结（预发送草稿）") || !tt.HasText("下轮生效") {
		t.Fatalf("missing composer/pending-config indicators; texts=%v", tt.Texts())
	}
	if n := countText(tt, "顺便整理发布说明（排队第一条）"); n != 1 {
		t.Fatalf("ExecQueued item should appear once (in feed only, not duplicated in tray), got %d; texts=%v", n, tt.Texts())
	}
	if tt.HasText("下轮待生效") {
		t.Fatalf("verbose pending banner should be replaced by compact hint; texts=%v", tt.Texts())
	}
	if tt.HasText("排队中（2）") {
		t.Fatalf("bottom queue strip should be removed; texts=%v", tt.Texts())
	}

	// 3. 目标 3 & 4：流式 Markdown、底部垂直编号权限审批卡完整命令展开、已决飞书来源回显
	if !tt.HasText(L().ChatPermAllow()) || !tt.HasText(L().ChatPermShowCommand()) || !tt.HasText("飞书") {
		t.Fatalf("missing permission card full-command or resolved Feishu source echo; texts=%v", tt.Texts())
	}

	// 4. 窄窗口下收起右侧抽屉后，主对话区正常排版无崩溃且保留统一排队托盘
	a.setDiscPanel(false)
	tt.Resize(820, 640)
	settle(tt)
	if !tt.HasText("排队消息") || tt.HasText("排队中（2）") {
		t.Fatalf("unexpected composer/queue state in narrow window; texts=%v", tt.Texts())
	}

	// 5. 输出深色宽屏、浅色宽屏、深色窄屏三张真实无头渲染 PNG 截图供视觉复核
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		aShot, _, _ := buildBotCardsFixture(t)
		ttDark := newPreviewTesterSize(aShot, true, 1360, 840)
		settle(ttDark)
		savePNG(t, ttDark, "01-bot-session-dark-wide.png")

		ttLight := newPreviewTesterSize(aShot, false, 1360, 840)
		settle(ttLight)
		savePNG(t, ttLight, "02-bot-session-light-wide.png")

		ttNarrow := newPreviewTesterSize(aShot, true, 860, 680)
		settle(ttNarrow)
		savePNG(t, ttNarrow, "03-bot-session-dark-narrow.png")
	}
}

// TestBotExternalCardDeliverablesAndRecoveryGuard 专项验证第三方飞书只读卡片、本轮真实交付物、stopped 重试恢复与冲突优先 worktree。
func TestBotExternalCardDeliverablesAndRecoveryGuard(t *testing.T) {
	a, tt, _ := buildBotCardsFixture(t)
	now := time.Now()
	d := a.disc.d
	// 精简为一屏全景消息流：第三方只读卡片 + 本轮回复与交付文件/测试 + 已停止可重试 + 同目录冲突优先 worktree
	d.msgs = []discMessage{
		d.msgs[0], // m_ext: 第三方飞书只读卡片
		d.msgs[2], // m_r1: 回复 + 本轮真实改动文件(2) + 测试通过
		d.msgs[3], // m_u2: stopped 可见重试
		{ID: "m_held", Seq: 8, Kind: "user", Body: "并行改一下配置文件。", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_held", CreatedAt: now},
	}
	d.execs = map[string]discExec{
		"x_done":    d.execs["x_done"],
		"x_stopped": d.execs["x_stopped"],
		"x_held": {
			ID: "x_held", Member: "mb_dev", Message: "m_held", State: "held", Reason: "concurrent:Codex 审查",
			Agent: "claude", WorkspaceID: "w5", WorkspaceLabel: "Skill/main", CreatedAt: now,
		},
	}
	d.perms = nil
	d.progress = nil
	d.queuedDrafts = nil
	a.disc.panel = false
	a.markDirty()
	tt.Resize(1360, 1080)
	settle(tt)

	if !tt.HasText("飞书卡片（只读）") || !tt.HasText("生产构建告警 #421") || !tt.HasText("纯文本") {
		t.Fatalf("missing third-party read-only Feishu card rendering; texts=%v", tt.Texts())
	}
	if !tt.HasText("本轮改动文件（2）") || !tt.HasText("通过") {
		t.Fatalf("missing real execution deliverables (files & tests); texts=%v", tt.Texts())
	}
	if !tt.HasText("重试") {
		t.Fatalf("stopped execution must expose Retry button (settled branch fix); texts=%v", tt.Texts())
	}
	if !tt.HasText("改用独立 worktree") || !tt.HasText("仍然继续") {
		t.Fatalf("missing conflict worktree-first controls; texts=%v", tt.Texts())
	}
	// 展开纯文本回退后能看到降级纯文本且按钮切换为「收起纯文本」
	if err := tt.Click("纯文本"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !tt.HasText("收起纯文本") {
		t.Fatal("expected plain-text fallback toggle to expand")
	}

	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		ttShot := newPreviewTesterSize(a, true, 1360, 1080)
		settle(ttShot)
		savePNG(t, ttShot, "04-bot-cards-ext-and-deliverables.png")
	}
}

// TestBotSessionTaskBarCollapsedWhenIdle 验证会话完全空闲时任务条与队列条自动收起，不占垂直空间。
func TestBotSessionTaskBarCollapsedWhenIdle(t *testing.T) {
	a, tt, _ := buildBotCardsFixture(t)
	a.disc.d.execs = map[string]discExec{"x_done": a.disc.d.execs["x_done"]}
	a.disc.d.perms = nil
	a.disc.d.progress = nil
	a.disc.d.queuedDrafts = nil
	a.markDirty()
	settle(tt)
	if tt.HasText("排队中") || tt.HasText("排队消息") || tt.HasText("待审批") || tt.HasText("执行中") {
		t.Fatalf("task bar and queue strip must collapse when idle; texts=%v", tt.Texts())
	}
	if !tt.HasText("发送") {
		t.Fatal("idle composer should show Send instead of Queue")
	}
}

// TestDiscCardsReviewGuards 覆盖外链协议清洗、终端直答审批文案、已结束轮次审批时间上界、降级提示汉化、归档换新单次确认与讨论态清理。
func TestDiscCardsReviewGuards(t *testing.T) {
	t.Run("external_card_url_sanitization", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{"https://ci.example.com/builds/421", "https://ci.example.com/builds/421"},
			{"http://127.0.0.1:8080/log", "http://127.0.0.1:8080/log"},
			{"javascript:alert(1)", ""},
			{"file:///etc/passwd", ""},
			{"file://localhost/etc/passwd", ""},
			{"data:text/html,hi", ""},
			{"https://", ""},
			{"", ""},
		}
		for _, tc := range cases {
			if got := safeExternalCardURL(tc.in); got != tc.want {
				t.Errorf("safeExternalCardURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}

		// 界面渲染验证：危险链接与危险 MessageURL 均不得出现为可点按钮
		a, tt, _ := buildBotCardsFixture(t)
		d := a.disc.d
		d.msgs = []discMessage{d.msgs[0]}
		d.execs = nil
		d.perms = nil
		d.progress = nil
		d.queuedDrafts = nil
		card := d.msgs[0].Card
		card.Links = []store.CardLink{
			{Label: "合法外链", URL: "https://ci.example.com/ok"},
			{Label: "危险脚本链", URL: "javascript:alert(1)"},
			{Label: "本地文件链", URL: "file:///etc/passwd"},
		}
		card.MessageURL = "file:///tmp/evil"
		a.disc.panel = false
		a.markDirty()
		settle(tt)
		if !tt.HasText("合法外链") {
			t.Fatal("expected valid https link to render")
		}
		if tt.HasText("危险脚本链") || tt.HasText("本地文件链") || tt.HasText("查看飞书原消息") {
			t.Fatalf("unsafe external card links must not render; texts=%v", tt.Texts())
		}
	})

	t.Run("terminal_handled_perm_text", func(t *testing.T) {
		p := palette{}
		zh := locales.In("zh-Hans")
		en := locales.In("en")
		if got, _ := discResolvedPermText(zh, p, "", "desktop"); got != zh.DiscPermResolvedTerminal() || got == zh.DiscPermResolvedAllow() {
			t.Fatalf("zh terminal-handled perm text = %q, want %q", got, zh.DiscPermResolvedTerminal())
		}
		if got, _ := discResolvedPermText(en, p, "", "desktop"); got != en.DiscPermResolvedTerminal() || got == en.DiscPermResolvedAllow() {
			t.Fatalf("en terminal-handled perm text = %q, want %q", got, en.DiscPermResolvedTerminal())
		}
		if got, _ := discResolvedPermText(en, p, "allow", "desktop"); got != en.DiscPermResolvedAllow() {
			t.Fatalf("explicit desktop allow should still show Allowed, got %q", got)
		}
	})

	t.Run("ended_round_perm_upper_bound", func(t *testing.T) {
		base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
		end := base.Add(30 * time.Second)
		x := discExec{ID: "x1", Worker: "t_dev", StartedAt: &base, EndedAt: &end}
		all := []discResolvedPerm{
			{ID: "p_before", Worker: "t_dev", CreatedAt: base.Add(-10 * time.Second)},
			{ID: "p_inside", Worker: "t_dev", CreatedAt: base.Add(15 * time.Second)},
			{ID: "p_later", Worker: "t_dev", CreatedAt: end.Add(10 * time.Second)},
			{ID: "p_other_worker", Worker: "t_other", CreatedAt: base.Add(10 * time.Second)},
		}
		got := discExecResolvedPerms(all, x)
		if len(got) != 1 || got[0].ID != "p_inside" {
			t.Fatalf("expected only p_inside within [StartedAt-2s, EndedAt+2s], got %+v", got)
		}
	})

	t.Run("degrade_note_localized_in_zh", func(t *testing.T) {
		prev := errtext.Current()
		errtext.SetCurrent(errtext.ZH)
		defer errtext.SetCurrent(prev)
		single := discExternalCardDegradeNote("Interactive buttons or unsupported components are omitted in read-only view.")
		if single != "只读视图已省略交互按钮或暂不支持的卡片组件。" {
			t.Fatalf("unexpected zh degrade note: %q", single)
		}
		combined := discExternalCardDegradeNote("Template card snapshot: only exposed template variables are visible. Card snapshot has missing or unrecognized fields.")
		if combined != "模板卡片快照：仅展示可见的模板变量内容。 卡片快照缺少可识别的字段内容。" {
			t.Fatalf("unexpected combined zh degrade note: %q", combined)
		}
	})

	t.Run("archive_reset_single_confirm_and_rpc", func(t *testing.T) {
		a, tt, f := buildBotCardsFixture(t)
		// 收缩上方长列表使右侧栏底部的「归档换新」按钮位于可视区域内
		a.roles.list[0].WritePaths = nil
		a.disc.d.keyMsgs = nil
		a.markDirty()
		tt.Resize(1360, 1200)
		settle(tt)
		if err := tt.Click("归档换新"); err != nil {
			t.Fatalf("click archive reset: %v", err)
		}
		settle(tt)
		if !a.confirming || a.confirmDo == nil {
			t.Fatal("expected single archive-reset confirm dialog")
		}
		do := a.confirmDo
		a.confirming = false
		a.confirmDo = nil
		// 模拟真实 confirm 对话框在后台协程触发回调，且当前会话含活跃执行，不得弹出第二次确认框。
		done := make(chan struct{})
		go func() {
			do()
			close(done)
		}()
		<-done
		settle(tt)
		if p := waitCall(t, tt, f, "bot.chat.reset"); p["discussion"] != "fp/bot_cards_1" {
			t.Fatalf("unexpected bot.chat.reset params: %+v", p)
		}
		if a.confirming {
			t.Fatal("must not pop a second confirmation dialog during archive reset")
		}
	})

	t.Run("restart_session_idle_and_busy_for_lark_group", func(t *testing.T) {
		a, tt, f := buildBotCardsFixture(t)
		// 模拟飞书群聊讨论（BotID 为空，Lark=true），空闲时点击「重启会话」直接走 force=false 且不弹确认框
		a.roles.list[0].WritePaths = nil
		a.disc.d.keyMsgs = nil
		a.disc.d.info.BotID = ""
		a.disc.d.info.Lark = true
		a.disc.d.info.LarkChatType = "group"
		a.disc.d.execs = nil
		a.disc.d.queuedDrafts = nil
		a.markDirty()
		tt.Resize(1360, 1200)
		settle(tt)
		if !tt.HasText("重启会话") {
			t.Fatalf("expected restart session button in Feishu group inspector")
		}
		if err := tt.Click("重启会话"); err != nil {
			t.Fatalf("click restart session (idle): %v", err)
		}
		settle(tt)
		if a.confirming {
			t.Fatal("idle restart session should not pop confirm dialog")
		}
		if p := waitCall(t, tt, f, "discussion.restart_session"); p["discussion"] != "fp/bot_cards_1" || p["force"] != false {
			t.Fatalf("unexpected idle restart_session params: %+v", p)
		}

		// 模拟存在运行中请求：先弹二次确认框，确认后才以 force=true 发送 RPC
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		a.disc.d.execs = map[string]discExec{"ex_run": {ID: "ex_run", Member: "m_bot", State: "running"}}
		a.markDirty()
		settle(tt)
		if err := tt.Click("重启会话"); err != nil {
			t.Fatalf("click restart session (busy): %v", err)
		}
		settle(tt)
		if !a.confirming || a.confirmDo == nil {
			t.Fatal("busy restart session must show confirmation dialog")
		}
		do := a.confirmDo
		a.confirming = false
		a.confirmDo = nil
		done := make(chan struct{})
		go func() {
			do()
			close(done)
		}()
		<-done
		settle(tt)
		if p := waitCall(t, tt, f, "discussion.restart_session"); p["discussion"] != "fp/bot_cards_1" || p["force"] != true {
			t.Fatalf("unexpected busy restart_session params: %+v", p)
		}
	})

	t.Run("lark_sidebar_row_context_menu_restart_session", func(t *testing.T) {
		var calls atomic.Int32
		a, tt, f := discTester(t, map[string]rpc.Handler{
			"discussion.restart_session": func(_ context.Context, raw json.RawMessage) (any, error) {
				calls.Add(1)
				return map[string]any{"discussion": "fp/d_lark_ctx", "restarted": 1, "stopped": 0}, nil
			},
		})
		s := discSummary{
			Key:          "fp/d_lark_ctx",
			Title:        "报障排查",
			Status:       "active",
			Lark:         true,
			LarkChatType: "group",
		}
		a.disc.list = []discSummary{s}
		tt = newTester(func() {
			a.botLarkSubRow(L(), s, false)
		}, 480, 320)
		tt.Frame()
		row, ok := tt.Find("报障排查")
		if !ok {
			t.Fatalf("missing feishu group row: %v", tt.Texts())
		}
		tt.RightClickAt(row.Center())
		tt.Frame()
		if !tt.HasText("重启会话") || !tt.HasText("归档") {
			t.Fatalf("feishu group context menu missing restart/archive: %v", tt.Texts())
		}
		if err := tt.Click("重启会话"); err != nil {
			t.Fatalf("click context menu restart session: %v", err)
		}
		settle(tt)
		if p := waitCall(t, tt, f, "discussion.restart_session"); p["discussion"] != "fp/d_lark_ctx" || p["force"] != false {
			t.Fatalf("unexpected context menu restart_session params: %+v", p)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 restart_session call, got %d", got)
		}
	})

	t.Run("choice_notes_and_removed_disc_pruning", func(t *testing.T) {
		a, _, _ := buildBotCardsFixture(t)
		b := &a.disc
		b.choiceNotes = map[string]string{"q1": "保留附言"}
		req := b.beginSend("q1", "选项 A\n\n保留附言", false)
		b.finishSend(a.disc.sel, req, false)
		if b.choiceNotes["q1"] != "保留附言" {
			t.Fatalf("failed answer must keep choiceNotes, got %q", b.choiceNotes["q1"])
		}
		req2 := b.beginSend("q1", "选项 A\n\n保留附言", false)
		b.finishSend(a.disc.sel, req2, true)
		if _, ok := b.choiceNotes["q1"]; ok {
			t.Fatal("successful finishSend must clear choiceNotes")
		}

		// 讨论被删除时清理关联的内存缓存键
		key := a.disc.sel
		b.d.msgs = append(b.d.msgs, discMessage{ID: "m_q2", Kind: "question", Question: "q2"})
		b.choiceNotes = map[string]string{"q2": "draft"}
		b.permExpanded = map[string]bool{"perm_ui_1": true}
		b.permErr = map[string]string{"perm_ui_1": "err"}
		b.extCardFallback = map[string]bool{"m_ext": true}
		b.inspectorExpanded = map[string]bool{key + ":skills": true}
		b.pendingWorker = map[string]discBotPendingInfo{key: {Worker: "t_dev"}}
		a.applyDiscussions(&discPoll{list: &discList{Seq: 99, Self: "me", Items: nil}})
		if len(b.choiceNotes) != 0 || len(b.permExpanded) != 0 || len(b.permErr) != 0 ||
			len(b.extCardFallback) != 0 || len(b.inspectorExpanded) != 0 || len(b.pendingWorker) != 0 {
			t.Fatalf("expected removed discussion state pruned, got choice=%v permExp=%v permErr=%v ext=%v ins=%v pending=%v",
				b.choiceNotes, b.permExpanded, b.permErr, b.extCardFallback, b.inspectorExpanded, b.pendingWorker)
		}
	})
}

// TestExternalCardMarkupSnapshotRendering 验证 lark-cli 预渲染的 <card> 快照经规范化后，
// 桌面端按结构化卡片（顶色带标题、正文、水平分隔线、可点外链按钮）展示，不再退化成代码块和降级黄字。
func TestExternalCardMarkupSnapshotRendering(t *testing.T) {
	now := time.Now()
	card := &store.ExternalCard{
		Platform: "lark",
		Source:   "多维表格助手",
		Body: `<card title="【捞月狗】用户赠送【能攻】【善守】两个礼物时未显示特效 用户反馈未设置礼物屏蔽 辛苦核实原因">
报障人：@黎欣欣(ou_8959de5a34ec5d57bdbed8e92b8465a7)
平台名称：捞月狗
问题发生系统：Android
版本：703
问题描述：狗号：91125170
手机型号：nova 7 SE 5G
app版号：703
具体卡顿问题：用户赠送了【能攻】【善守】两个礼物时未显示特效 未屏蔽特效 诉求补发特效
[查看详情](https://laoyuegou.feishu.cn/record/W0lOrenyleyElMcIKVVcdKuVnzc?ccm_open_type=im_card_workflow_button)
---
来自 [报障归纳](https://laoyuegou.feishu.cn/base/EHzJbcxeTaTjNXsgc1mca9Xbncf?ccm_open_type=im_card_workflow_link)
</card>`,
		MessageURL:  "https://applink.feishu.cn/client/chat/open?openChatId=oc_1&position=404",
		Degraded:    true,
		DegradeNote: store.ExternalCardTextSnapshotDegradeNote,
		SentAt:      &now,
		ReadOnly:    true,
	}
	store.NormalizeExternalCard(card)

	blocks := parseMarkdown(strings.TrimSpace(card.Body))
	hasRule := false
	for _, blk := range blocks {
		if blk.kind == mdRule {
			hasRule = true
		}
		if blk.kind == mdHeading {
			t.Fatalf("horizontal rule triggered unintended Setext heading: %+v", blk)
		}
		if blk.kind == mdCode {
			t.Fatalf("card markup should not render as code block: %+v", blk)
		}
	}
	if !hasRule {
		t.Fatalf("expected horizontal rule block in card body, got %+v", blocks)
	}

	a, tt, _ := buildBotCardsFixture(t)
	a.disc.d.msgs = []discMessage{
		{ID: "m_bitable", Seq: 1, Kind: "user", Body: card.Fallback, Card: card, CreatedAt: now},
	}
	a.disc.d.execs = nil
	a.disc.d.perms = nil
	a.disc.d.progress = nil
	a.disc.d.queuedDrafts = nil
	a.disc.panel = false
	a.markDirty()
	tt.Resize(1100, 680)
	settle(tt)

	if !tt.HasText("【捞月狗】用户赠送【能攻】【善守】两个礼物时未显示特效 用户反馈未设置礼物屏蔽 辛苦核实原因") {
		t.Fatalf("missing card title in header; texts=%v", tt.Texts())
	}
	if !tt.HasText("报障人：@黎欣欣") || !tt.HasText("查看详情") || !tt.HasText("查看原消息") {
		t.Fatalf("missing cleaned card body or action chips; texts=%v", tt.Texts())
	}
	if tt.HasText("当前按飞书纯文本快照展示，无法还原交互卡片排版。") {
		t.Fatalf("unexpected text-snapshot degrade warning on normalized card; texts=%v", tt.Texts())
	}
	if tt.HasText("<card title=") || tt.HasText("ou_8959de5a34ec5d57bdbed8e92b8465a7") {
		t.Fatalf("raw <card> markup or open_id leaked into rendered view; texts=%v", tt.Texts())
	}

	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		ttShot := newPreviewTesterSize(a, true, 1100, 680)
		settle(ttShot)
		savePNG(t, ttShot, "external-card-bitable-dark.png")
	}
}
