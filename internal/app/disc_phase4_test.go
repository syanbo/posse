package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/internal/store"
)

func setupPhase4BotRoles(a *app) {
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "bot_keke", Name: "Keke 助手", Agent: "claude", Avatar: "🦊", Color: 2},
		{ID: "bot_ops", Name: "值班排障官", Agent: "codex", Avatar: "🛟", Color: 4},
	}
}

func TestDiscPhase4Direct1on1VsFeishuGroupSchemeA(t *testing.T) {
	now := time.Now()

	// 1. 模式一（1:1 机器人直聊）：极简空态仅显示机器人头像与名称，无多余说明文案
	t.Run("direct_1on1_minimal_empty_and_frameless_stream", func(t *testing.T) {
		a := previewApp(t)
		setupPhase4BotRoles(a)
		room := "fp/p4_direct_empty"
		a.disc.list = []discSummary{{
			Key: room, Title: "Keke 助手", Status: "active", BotID: "bot_keke", Host: "host_self",
		}}
		a.disc.d = &discDetail{
			key:  room,
			info: a.disc.list[0],
			members: []discMember{{
				ID: "mb_keke", Discussion: room, Name: "Keke 助手", Agent: "claude", BotID: "bot_keke",
			}},
			execs:  map[string]discExec{},
			md:     map[string][]mdBlock{},
			follow: true,
		}
		a.disc.details = map[string]*discDetail{room: a.disc.d}
		a.disc.sel = room
		a.selected = discTabKey(room)
		a.disc.panel = false
		a.state.SidebarHidden = true

		tt := newPreviewTesterSize(a, true, 1280, 760)
		settle(tt)

		if !a.discIsDirect1on1(a.disc.d) {
			t.Fatal("expected 1:1 bot chat to be detected as direct 1:1 mode")
		}
		if !tt.HasText("Keke 助手") {
			t.Fatalf("expected bot name in minimal empty state; texts=%v", tt.Texts())
		}
		if tt.HasText(L().DiscNoMessagesHint()) {
			t.Fatalf("minimal 1:1 empty state should omit DiscNoMessagesHint; texts=%v", tt.Texts())
		}

		// 加入 1:1 对话消息：房主无头像右对齐气泡、机器人无边框 760pt 正文（无头像头行/无模型尾注）、无竖杠引用与 42s 耗时分隔线
		tStart := now.Add(-42 * time.Second)
		tEnd := now
		a.disc.d.execs["x1"] = discExec{
			ID: "x1", Member: "mb_keke", Message: "u1", Reply: "r1", State: "done",
			Agent: "claude", Model: "claude-opus-4-6", Effort: "high", WorkspaceLabel: "posse/main",
			Worker: "t_live_1", StartedAt: &tStart, EndedAt: &tEnd, CreatedAt: tStart,
		}
		a.disc.d.execs["x2"] = discExec{
			ID: "x2", Member: "mb_keke", Message: "u2", State: "running",
			Agent: "claude", StartedAt: &tEnd, CreatedAt: tEnd,
		}
		a.disc.d.live = map[string]string{"t_live_1": agent.StatusIdle}
		a.disc.d.msgs = []discMessage{
			{ID: "u1", Seq: 1, Kind: "user", AuthorID: "host_self", AuthorName: "邓博", Body: "检查一下今天发版前需要回归的清单", Target: "mb_keke", Execution: "x1", CreatedAt: tStart},
			{ID: "r1", Seq: 2, Kind: "reply", AuthorMember: "mb_keke", AuthorName: "Keke 助手", AuthorAgent: "claude", Execution: "x1", Quote: "u1", Body: "已完成全部静态检查与关键路径核验，核心结论如下：\n\n- 登录态刷新与分屏焦点保持稳定\n- 导出配置已通过签名校验", CreatedAt: tEnd},
			{ID: "u2", Seq: 3, Kind: "user", AuthorID: "host_self", AuthorName: "邓博", Body: "顺便跑一下构建", Target: "mb_keke", Execution: "x2", CreatedAt: tEnd},
		}
		a.disc.d.info.MsgSeq = 3
		a.markDiscDirty()
		settle(tt)

		// 1:1 模式下房主气泡无姓名头行（"邓博" 仅出现在 r1 内嵌的「↩ 邓博 摘要」引用胶囊中，位于 u1 下方）
		u1Rect, okU1 := tt.Find("检查一下今天发版前需要回归的清单")
		quoteAuthorRect, okQA := tt.Find("邓博")
		if !okU1 || !okQA || quoteAuthorRect.Y <= u1Rect.Y {
			t.Fatalf("1:1 owner bubble should omit top sender header (quote pill author must sit below u1): u1=%+v (%v) author=%+v (%v)", u1Rect, okU1, quoteAuthorRect, okQA)
		}
		if n := countText(tt, "邓博"); n != 1 {
			t.Fatalf("expected owner name only once inside quote pill, got %d copies", n)
		}
		// 1:1 模式下机器人回复省略头像与名称头行（仅顶部标题栏保留 1 处）
		if n := countText(tt, "Keke 助手"); n != 1 {
			t.Fatalf("1:1 bot reply should omit top bot name header (expect only 1 in titlebar), got %d copies", n)
		}
		if tt.HasText("claude-opus-4-6") || tt.HasText("posse/main") {
			t.Fatalf("1:1 bot reply should omit repetitive model/workspace footer; texts=%v", tt.Texts())
		}
		if !tt.HasText(L().ChatWorkedFor("42s")) {
			t.Fatalf("expected worked divider %q outside 1:1 reply; texts=%v", L().ChatWorkedFor("42s"), tt.Texts())
		}
		// 纯运行态无步骤/trace：显示共享原语 chatInlineWorkingStrip
		if !tt.HasText(L().ChatStatusProcessing()) {
			t.Fatalf("expected chatInlineWorkingStrip while running without steps; texts=%v", tt.Texts())
		}
		// 挂起权限审批卡时 chatInlineWorkingStrip 自动隐藏
		a.disc.d.perms = []discPerm{{
			ID: "p1", ExecID: "x2", Member: "mb_keke", Agent: "claude", Tool: "Bash", Summary: "go build ./...", CreatedAt: now,
		}}
		a.markDiscDirty()
		settle(tt)
		if tt.HasText(L().ChatStatusProcessing()) {
			t.Fatalf("chatInlineWorkingStrip must hide when permission card is pending; texts=%v", tt.Texts())
		}
		// 首个步骤出现后平稳交棒给 execCard
		a.disc.d.progress = map[string]discProgress{"x2": {Tool: "Bash"}}
		a.markDiscDirty()
		settle(tt)
		if !tt.HasText(L().DiscPermRequired()) {
			t.Fatalf("expected execCard handoff after first step; texts=%v", tt.Texts())
		}
	})

	// 2. 模式二（飞书群方案 A）：同事柔蓝气泡去「飞书群」标签、房主无头像气泡、机器人 p.botCard 轻卡片无重复尾注
	t.Run("feishu_group_scheme_a_containers", func(t *testing.T) {
		a := previewApp(t)
		setupPhase4BotRoles(a)
		room := "fp/p4_lark_group"
		a.disc.list = []discSummary{{
			Key: room, Title: "报障排查群", Status: "active", BotID: "bot_ops", Host: "host_self",
			Lark: true, LarkChatType: "group", LarkChatName: "报障排查群",
		}}
		a.disc.d = &discDetail{
			key:  room,
			info: a.disc.list[0],
			members: []discMember{{
				ID: "mb_ops", Discussion: room, Name: "值班排障官", Agent: "codex", BotID: "bot_ops",
			}},
			execs: map[string]discExec{
				"x_g1": {
					ID: "x_g1", Member: "mb_ops", Message: "u_peer", Reply: "r_bot", State: "done",
					Agent: "codex", Model: "gpt-5.4", WorkspaceLabel: "srv/main", CreatedAt: now,
				},
			},
			msgs: []discMessage{
				{
					ID: "u_peer", Seq: 1, Kind: "user", AuthorID: "lark:ou_lin", AuthorName: "林远",
					Target: "mb_ops", Execution: "x_g1",
					Body:      "[Feishu chat_id=oc_ops chat_type=group message_id=om_1 sender=林远]\n\n华东节点延迟抖动，请帮忙排查原因。",
					CreatedAt: now,
				},
				{
					ID: "u_owner", Seq: 2, Kind: "user", AuthorID: "host_self", AuthorName: "邓博",
					Body:      "[Feishu chat_id=oc_ops chat_type=group message_id=om_2 sender=邓博]\n\n顺便看下最近的发布记录。",
					CreatedAt: now.Add(10 * time.Second),
				},
				{
					ID: "r_bot", Seq: 3, Kind: "reply", AuthorMember: "mb_ops", AuthorName: "值班排障官", AuthorAgent: "codex",
					Execution: "x_g1", Quote: "u_peer",
					Body:      "已核对近 15 分钟链路指标，根因为上游缓存失效风暴，已触发限流保护。",
					CreatedAt: now.Add(25 * time.Second),
				},
			},
			md:     map[string][]mdBlock{},
			follow: true,
		}
		a.disc.details = map[string]*discDetail{room: a.disc.d}
		a.disc.sel = room
		a.selected = discTabKey(room)
		a.disc.panel = false
		a.state.SidebarHidden = true

		tt := newPreviewTesterSize(a, true, 1280, 760)
		settle(tt)

		if a.discIsDirect1on1(a.disc.d) {
			t.Fatal("Feishu group must use Mode 2 Scheme A, not direct 1:1")
		}
		if !tt.HasText("林远") || !tt.HasText("值班排障官") {
			t.Fatalf("expected colleague and bot top headers in Scheme A; texts=%v", tt.Texts())
		}
		if tt.HasText("邓博") {
			t.Fatalf("Scheme A owner bubble should omit sender name header; texts=%v", tt.Texts())
		}
		if tt.HasText("飞书群") {
			t.Fatalf("Scheme A should omit redundant 飞书群 tag on colleague messages; texts=%v", tt.Texts())
		}
		if tt.HasText("gpt-5.4") || tt.HasText("srv/main") {
			t.Fatalf("Scheme A bot reply should omit repetitive model/workspace footer; texts=%v", tt.Texts())
		}
		// 校验左对齐同事气泡与右对齐房主气泡的几何方向
		peerRect, okPeer := tt.Find("华东节点延迟抖动，请帮忙排查原因。")
		ownerRect, okOwner := tt.Find("顺便看下最近的发布记录。")
		if !okPeer || !okOwner {
			t.Fatalf("missing message texts: peer=%v owner=%v", okPeer, okOwner)
		}
		if ownerRect.X <= peerRect.X+120 {
			t.Fatalf("expected right-aligned owner bubble (x=%.1f) well to the right of left-aligned colleague bubble (x=%.1f)", ownerRect.X, peerRect.X)
		}
	})
}

func TestDiscPhase4MDChunkDualModeHoverSelLinksAndLocalTaskIsolation(t *testing.T) {
	// 1. 校验 discBotChunkChrome 双模式参数与块间零双边框契约
	for _, pos := range []chunkPos{chunkSingle, chunkFirst, chunkMiddle, chunkLast} {
		chDirect := discBotChunkChrome(true, pos)
		if chDirect.hasCardFrame {
			t.Fatalf("direct 1:1 pos=%d should not have card frame", pos)
		}
		chGroup := discBotChunkChrome(false, pos)
		if !chGroup.hasCardFrame {
			t.Fatalf("Scheme A group pos=%d should have card frame", pos)
		}
	}

	// 2. 跨分块悬停点亮末块操作栏（零列表/零行重建）+ 完整链接芯片 + 远端视图下本机 taskLink 隔离
	workDir := t.TempDir()
	notePath := filepath.Join(workDir, "notes.md")
	if err := os.WriteFile(notePath, []byte("# Notes\nhello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(workDir, "subdir")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "task-report.md")
	if err := os.WriteFile(reportPath, []byte("# Task Report\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var localTaskShowCalled atomic.Bool
	v, localApp, remoteApp, _, remoteDaemon := localDiscussionFixture(t, map[string]rpc.Handler{
		"task.show": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			if p["task"] == "k_11223344" {
				localTaskShowCalled.Store(true)
			}
			return map[string]any{
				"id":          "k_11223344",
				"title":       "本地排障任务",
				"status":      "done",
				"workspaceId": "ws_local",
				"report":      reportPath,
			}, nil
		},
	})
	setupPhase4BotRoles(localApp)
	localApp.workspaces = []workspace{{ID: "ws_local", ProjectID: "p_local", Label: "main", Path: workDir}}
	localApp.tasks = []taskInfo{{
		ID: "k_11223344", Title: "本地排障任务", Status: "done",
	}}

	// 在长回复首段与末段均放入文件/目录/外链/任务号芯片，确保进入 chunked 路径
	longBody := make8KLongMarkdownReport("P4CHUNK") +
		"\n\n关联文档：[查看说明](notes.md)、代码路径 `notes.md:1`、目录 [subdir](subdir/)、任务号 k_11223344 与 [官网](https://example.com)。\n"

	now := time.Now()
	room := "fp/p4_chunk_room"
	localApp.disc.list = []discSummary{{
		Key: room, Title: "长文排查群", Status: "active", BotID: "bot_ops",
		WorkspaceID: "ws_local", ProjectPath: workDir, Host: "host_self",
		Lark: true, LarkChatType: "group", LarkChatName: "长文排查群",
	}}
	localApp.disc.d = &discDetail{
		key:  room,
		info: localApp.disc.list[0],
		members: []discMember{{
			ID: "mb_ops", Discussion: room, Name: "值班排障官", Agent: "codex", BotID: "bot_ops", WorkspaceID: "ws_local",
		}},
		execs: map[string]discExec{
			"x_chunk": {ID: "x_chunk", Member: "mb_ops", Message: "u_c1", Reply: "r_c1", State: "done", WorkspaceID: "ws_local", CreatedAt: now},
		},
		msgs: []discMessage{
			{ID: "u_c1", Seq: 1, Kind: "user", AuthorID: "lark:ou_peer", AuthorName: "林远", Target: "mb_ops", Execution: "x_chunk", Body: "输出完整长报告", CreatedAt: now},
			{ID: "r_c1", Seq: 2, Kind: "reply", AuthorMember: "mb_ops", AuthorName: "值班排障官", AuthorAgent: "codex", Execution: "x_chunk", Body: longBody, CreatedAt: now},
		},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	localApp.disc.details = map[string]*discDetail{room: localApp.disc.d}
	localApp.disc.sel = room
	localApp.selected = discTabKey(room)
	localApp.disc.panel = false
	localApp.state.SidebarHidden = true

	// 先在足够高视口内验证跨分块悬停点亮末块操作栏且零列表/行重建
	v.activate(localHostID)
	tt := newPreviewTesterSize(localApp, true, 1280, 3400)
	settle(tt)

	if chunks := localApp.disc.d.cachedMarkdownChunks("r_c1", longBody); len(chunks) < 6 {
		t.Fatalf("expected longBody split into >= 6 chunks, got %d", len(chunks))
	}
	origList := localApp.disc.d.listEl
	built := map[string]int{}
	localApp.disc.onDiscRowBuild = func(key string) { built[key]++ }
	defer func() { localApp.disc.onDiscRowBuild = nil }()

	firstChunkRect, okFirst := tt.Find("P4CHUNK 线上慢帧排查总结")
	if !okFirst {
		t.Fatalf("chunk 0 heading not visible; texts=%v", tt.Texts())
	}
	if tt.HasText(L().DiscMemorySaveToBot()) {
		t.Fatal("hover bar should not be visible before hovering")
	}
	tt.MoveTo(firstChunkRect.Center())
	settle(tt)
	if !tt.HasText(L().ChatActionQuote()) || !tt.HasText(L().ChatActionCopy()) || !tt.HasText(L().DiscMemorySaveToBot()) {
		t.Fatalf("hovering chunk 0 should light up hover action bar on last chunk; texts=%v", tt.Texts())
	}
	if localApp.disc.d.listEl != origList || len(built) != 0 {
		t.Fatalf("cross-chunk hover rebuilt list or rows: sameList=%v built=%v", localApp.disc.d.listEl == origList, built)
	}
	if !tt.HasText("查看说明") || !tt.HasText("notes.md:1") || !tt.HasText("k_11223344") {
		t.Fatalf("expected full link chips in continuation chunk; texts=%v", tt.Texts())
	}

	// 切到远端主机视图后触发 remoteApp.discMarkdownTaskLink()，必须自动切回本机宿主且零远端 RPC 泄漏
	v.activate("remote")
	if localApp.displayed() != remoteApp {
		t.Fatal("expected remote host active before testing local taskLink isolation")
	}
	taskLinkFn := remoteApp.discMarkdownTaskLink()
	if taskLinkFn == nil {
		t.Fatal("expected non-nil local taskLink even when called from remote host app")
	}
	openTask := taskLinkFn("k_11223344")
	if openTask == nil {
		t.Fatal("expected k_11223344 resolved from local windowOwner().task")
	}
	openTask()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		localApp.runPending()
		remoteApp.runPending()
		if localTaskShowCalled.Load() && localApp.selected == previewBoardID && localApp.preview != nil && localApp.preview.cur != nil && localApp.preview.cur.path == filepath.Clean(reportPath) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !localTaskShowCalled.Load() {
		t.Fatal("clicking k_11223344 did not call local daemon task.show")
	}
	if localApp.displayed() != localApp {
		t.Fatal("clicking bot taskLink did not activate local owner view")
	}
	if localApp.selected != previewBoardID || localApp.preview == nil || localApp.preview.cur == nil || localApp.preview.cur.path != filepath.Clean(reportPath) {
		t.Fatalf("clicking bot taskLink did not open local report in preview tab: selected=%q preview=%+v", localApp.selected, localApp.preview)
	}
	assertNoRemoteDiscussion(t, remoteDaemon, "k_11223344")
	remoteDaemon.mu.Lock()
	for _, call := range remoteDaemon.calls {
		method := call.method
		if call.method == "desktop.call" {
			method, _ = call.params["method"].(string)
		}
		if method == "task.show" {
			remoteDaemon.mu.Unlock()
			t.Fatalf("bot taskLink leaked task.show to remote daemon: %+v", call)
		}
	}
	remoteDaemon.mu.Unlock()
}

func TestDiscPhase4FeishuCard20AndTableZoom(t *testing.T) {
	// 1. 验证全部 6 组语义模板色在深浅色主题下均产出高对比、非透明语义色
	templates := []string{"red", "carmine", "orange", "yellow", "green", "turquoise", "blue", "indigo", "purple", "violet", "grey", "gray", ""}
	for _, dark := range []bool{true, false} {
		th := posseTheme(dark)
		pal := colors(th)
		for _, tpl := range templates {
			tone := discExternalCardTone(th, pal, tpl)
			if tone.hdrTop.A == 0 || tone.tagBg.A == 0 || tone.tagBorder.A == 0 || tone.fg.A == 0 || tone.dot.A == 0 {
				t.Fatalf("dark=%v template=%q produced transparent tone component: %+v", dark, tpl, tone)
			}
		}
	}

	// 2. 验证 cardTableToMDBlock：表头 + 内联 Markdown + 数字右对齐 + 无表头兜底
	tblWithHeader := store.CardTable{
		Columns: []string{"节点", "指标", "P99 延迟", "错误率"},
		Rows: [][]string{
			{"`cn-east-1`", "**API Gateway**", "1,240ms", "9.4%"},
			{"`cn-north-2`", "[监控详情](https://example.com/m)", "42ms", "0.02%"},
		},
	}
	blk := cardTableToMDBlock(tblWithHeader)
	if blk.kind != mdTable || blk.size == nil || len(blk.rows) != 3 || len(blk.align) != 4 {
		t.Fatalf("unexpected mdBlock from cardTableToMDBlock: kind=%v size=%v rows=%d align=%v", blk.kind, blk.size, len(blk.rows), blk.align)
	}
	if blk.align[0] != style.Start || blk.align[2] != style.End || blk.align[3] != style.End {
		t.Fatalf("expected numeric columns right-aligned, got align=%v", blk.align)
	}
	if len(blk.rows[1][0]) == 0 || blk.rows[1][0][0].style&mdMono == 0 {
		t.Fatalf("expected inline mono markdown parsed in cell, got %+v", blk.rows[1][0])
	}
	if len(blk.rows[1][1]) == 0 || blk.rows[1][1][0].style&mdBold == 0 {
		t.Fatalf("expected inline bold markdown parsed in cell, got %+v", blk.rows[1][1])
	}
	if len(blk.rows[2][1]) == 0 || blk.rows[2][1][0].url != "https://example.com/m" {
		t.Fatalf("expected inline link parsed in cell, got %+v", blk.rows[2][1])
	}

	tblHeaderless := store.CardTable{
		Rows: [][]string{
			{"服务", "状态"},
			{"auth-api", "OK"},
		},
	}
	blkNoHdr := cardTableToMDBlock(tblHeaderless)
	if blkNoHdr.kind != mdTable || len(blkNoHdr.rows) != 2 || len(blkNoHdr.rows[0]) != 2 {
		t.Fatalf("headerless card table fallback failed: %+v", blkNoHdr)
	}

	// 3. UI 验证：头像与作者/时间上移到卡片上方、卡片全宽 760pt、窄分屏字段自动单列、宽表放大浮层透传钩子
	now := time.Now()
	a := previewApp(t)
	setupPhase4BotRoles(a)
	a.tasks = []taskInfo{{ID: "k_aabbccdd", Title: "线上告警跟进", Status: "done"}}
	room := "fp/p4_card20"
	a.disc.list = []discSummary{{
		Key: room, Title: "报障排查群", Status: "active", BotID: "bot_ops",
		Lark: true, LarkChatType: "group", LarkChatName: "报障排查群",
	}}
	card := &store.ExternalCard{
		Platform:    "feishu",
		Source:      "告警机器人",
		Title:       "P0 核心链路延迟异常",
		Subtitle:    "prod-east-gateway · 连续 3 分钟超阈值",
		HeaderColor: "red",
		HeaderTags:  []string{"P0 告警", "自动触发"},
		Body:        "请立即核查关联工单 k_aabbccdd，详情见下方区域对比表。",
		Fields: []store.CardField{
			{Label: "影响范围", Value: "华东区 3 个可用区"},
			{Label: "当前值班", Value: "林远 / 值班排障官"},
		},
		Tables: []store.CardTable{{
			Columns: []string{"集群", "实例", "P99 延迟", "错误率", "QPS", "状态"},
			Rows: [][]string{
				{"cn-east-1a", "`gw-01`", "1,480ms", "12.5%", "18,420", "降级"},
				{"cn-east-1b", "`gw-02`", "1,310ms", "9.8%", "17,910", "降级"},
			},
		}},
		Links:           []store.CardLink{{Label: "查看监控面板", URL: "https://monitor.example.com/p0"}},
		DisabledActions: []string{"确认恢复", "转交值班"},
		SentAt:          &now,
	}
	a.disc.d = &discDetail{
		key:     room,
		info:    a.disc.list[0],
		members: []discMember{{ID: "mb_ops", Discussion: room, Name: "值班排障官", Agent: "codex", BotID: "bot_ops"}},
		msgs: []discMessage{{
			ID: "m_card_1", Seq: 1, Kind: "user", AuthorID: "lark:ou_alert", AuthorName: "告警机器人",
			Card: card, CreatedAt: now,
		}},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	a.disc.details = map[string]*discDetail{room: a.disc.d}
	a.disc.sel = room
	a.selected = discTabKey(room)
	a.disc.panel = false
	a.state.SidebarHidden = true

	tt := newPreviewTesterSize(a, true, 1280, 900)
	settle(tt)

	// 作者/时间顶行必须位于卡片标题上方，而不是挤在卡片左侧
	authorRect, okAuthor := tt.Find("告警机器人")
	titleRect, okTitle := tt.Find("P0 核心链路延迟异常")
	if !okAuthor || !okTitle {
		t.Fatalf("missing card author/title: author=%v title=%v texts=%v", okAuthor, okTitle, tt.Texts())
	}
	if authorRect.Y >= titleRect.Y {
		t.Fatalf("expected author row above Card 2.0 header, got author=%+v title=%+v", authorRect, titleRect)
	}
	if !tt.HasText("P0 告警") || !tt.HasText("确认恢复") || !tt.HasText("查看监控面板") || !tt.HasText("k_aabbccdd") {
		t.Fatalf("missing expected Card 2.0 tags/actions/task chip; texts=%v", tt.Texts())
	}
	// 宽屏下 2 个 Short 字段同行并排
	f1Wide, ok1 := tt.Find("影响范围")
	f2Wide, ok2 := tt.Find("当前值班")
	if !ok1 || !ok2 {
		t.Fatalf("missing card fields: ok1=%v ok2=%v", ok1, ok2)
	}
	if math.Abs(float64(f1Wide.Y-f2Wide.Y)) > 4 || f2Wide.X <= f1Wide.X+100 {
		t.Fatalf("expected 2-col short fields side-by-side on wide viewport: f1=%+v f2=%+v", f1Wide, f2Wide)
	}

	// 悬停宽表格并点击右上角放大按钮：打开 mdPreviewTable 浮层并保留链接钩子
	tblRect, okTbl := tt.Find("cn-east-1a")
	if !okTbl {
		t.Fatalf("Card 2.0 table cell not rendered; texts=%v", tt.Texts())
	}
	tt.MoveTo(tblRect.Center())
	settle(tt)
	if err := tt.Click(L().MarkdownExpandView()); err != nil {
		t.Fatalf("click wide card table zoom button: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	if !a.mdPreview.open || a.mdPreview.kind != mdPreviewTable {
		t.Fatalf("expected mdPreviewTable open from Card 2.0 wide table, got open=%v kind=%v", a.mdPreview.open, a.mdPreview.kind)
	}
	if a.mdPreview.tableHooks.taskLink == nil || a.mdPreview.tableHooks.webLink == nil {
		t.Fatal("expected Card 2.0 table zoom dialog to receive taskLink and webLink hooks")
	}
	a.closeMDPreview()
	settle(tt)

	// 窄分屏下 2 个 Short 字段自动折叠为单列
	tt.Resize(440, 900)
	settle(tt)
	f1Narrow, ok1 := tt.Find("影响范围")
	f2Narrow, ok2 := tt.Find("当前值班")
	if !ok1 || !ok2 {
		t.Fatalf("missing card fields on narrow viewport: ok1=%v ok2=%v", ok1, ok2)
	}
	if f2Narrow.Y <= f1Narrow.Y+10 {
		t.Fatalf("expected short fields stacked into 1 column on narrow viewport: f1=%+v f2=%+v", f1Narrow, f2Narrow)
	}
}

func TestDiscPhase4FiveMDPreviewHooksAndBotTimelineRail(t *testing.T) {
	now := time.Now()
	mdWithTableAndTask := "请跟踪任务 k_55667788：\n\n| 列 A | 列 B |\n| --- | --- |\n| alpha | beta |\n"

	// 1. 验证全部 5 处补接 withMDPreviewHooks 与 k_xxx 芯片
	t.Run("five_md_preview_hooks_wired", func(t *testing.T) {
		a := previewApp(t)
		setupPhase4BotRoles(a)
		a.tasks = []taskInfo{{ID: "k_55667788", Title: "联动验证任务", Status: "done"}}
		room := "fp/p4_hooks"
		d := &discDetail{
			key:  room,
			info: discSummary{Key: room, Title: "Hooks 校验", Status: "active", BotID: "bot_keke", Summary: mdWithTableAndTask},
			members: []discMember{{
				ID: "mb_k", Discussion: room, Name: "Keke 助手", Agent: "claude", BotID: "bot_keke",
			}},
			execs: map[string]discExec{},
			md:    map[string][]mdBlock{},
		}
		a.disc.d = d
		a.disc.details = map[string]*discDetail{room: d}
		a.disc.memCache = map[string]discBotMemCache{
			"bot_keke": {loaded: true, memory: mdWithTableAndTask},
		}

		hoverAndExpand := func(tt *ui.Tester, site string) {
			t.Helper()
			r, ok := tt.Find("alpha")
			if !ok {
				t.Fatalf("%s missing table cell alpha; texts=%v", site, tt.Texts())
			}
			tt.MoveTo(r.Center())
			settle(tt)
			if err := tt.Click(L().MarkdownExpandView()); err != nil {
				t.Fatalf("%s missing preview hook: %v (texts=%v)", site, err, tt.Texts())
			}
			if !a.mdPreview.open || a.mdPreview.kind != mdPreviewTable || a.mdPreview.tableHooks.taskLink == nil {
				t.Fatalf("%s preview did not open with taskLink: open=%v kind=%v", site, a.mdPreview.open, a.mdPreview.kind)
			}
			a.closeMDPreview()
		}

		// 1a. disctrace.go: discLiveDraftBlock
		tt1 := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.discLiveDraftBlock(d, "x_draft", mdWithTableAndTask)
			})
		}, 900, 420)
		settle(tt1)
		hoverAndExpand(tt1, "disctrace.go discLiveDraftBlock")

		// 1b. disc_cards.go: discInspectorSummarySection
		tt2 := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.discInspectorSummarySection(d, &d.members[0], false)
			})
		}, 900, 420)
		settle(tt2)
		hoverAndExpand(tt2, "disc_cards.go discInspectorSummarySection")

		// 1c. disc_cards.go: discExternalCard 正文 Markdown
		cardMsg := discMessage{
			ID: "m_card_body", Seq: 2, Kind: "user",
			Card: &store.ExternalCard{Title: "卡片正文表", Body: mdWithTableAndTask},
		}
		tt3 := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.discExternalCard(d, cardMsg, cardMsg.Card)
			})
		}, 900, 480)
		settle(tt3)
		hoverAndExpand(tt3, "disc_cards.go discExternalCard")

		// 1d. disc_turns.go: discInspectorMemoryTab
		tt4 := newTester(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.discInspectorMemoryTab(d, &d.members[0], false)
			})
		}, 900, 520)
		settle(tt4)
		hoverAndExpand(tt4, "disc_turns.go discInspectorMemoryTab")

		// 1e. skills_reader.go: skillDocumentView
		skDir := t.TempDir()
		skFile := filepath.Join(skDir, "SKILL.md")
		if err := os.WriteFile(skFile, []byte("# Skill\n\n"+mdWithTableAndTask), 0o600); err != nil {
			t.Fatal(err)
		}
		sk := skills.Skill{Dir: skDir, File: skFile}
		a.readSkillDocument(sk, skFile)
		t.Cleanup(a.skills.reader.close)
		tt5 := newTester(func() {
			a.runPending()
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.skillDocumentView(sk)
			})
		}, 900, 480)
		until(t, tt5, "skill table ready", func() bool { return tt5.HasText("alpha") && tt5.HasText("k_55667788") })
		hoverAndExpand(tt5, "skills_reader.go skillDocumentView")
	})

	// 2. 验证机器人会话接入 chatTimelineRailView 波浪导轨、悬停预览浮卡与点击跳转
	t.Run("bot_wave_timeline_rail_hover_and_jump", func(t *testing.T) {
		a := previewApp(t)
		setupPhase4BotRoles(a)
		room := "fp/p4_rail"
		a.disc.list = []discSummary{{
			Key: room, Title: "Keke 助手", Status: "active", BotID: "bot_keke", Host: "host_self",
		}}
		msgs := make([]discMessage, 0, 20)
		execs := map[string]discExec{}
		for i := 1; i <= 10; i++ {
			uid := fmt.Sprintf("u_%d", i)
			rid := fmt.Sprintf("r_%d", i)
			xid := fmt.Sprintf("x_%d", i)
			execs[xid] = discExec{ID: xid, Member: "mb_keke", Message: uid, Reply: rid, State: "done", CreatedAt: now}
			msgs = append(msgs,
				discMessage{ID: uid, Seq: int64(i*2 - 1), Kind: "user", AuthorID: "host_self", Target: "mb_keke", Execution: xid, Body: fmt.Sprintf("第 %d 个排查问题锚点", i), CreatedAt: now.Add(time.Duration(i) * time.Minute)},
				discMessage{ID: rid, Seq: int64(i * 2), Kind: "reply", AuthorMember: "mb_keke", AuthorName: "Keke 助手", AuthorAgent: "claude", Execution: xid, Body: fmt.Sprintf("回复 #%d：\n\n- 关键结论摘要 %d\n- 详细分析内容 %s", i, i, strings.Repeat("填充正文行用于拉高列表高度。", 8)), CreatedAt: now.Add(time.Duration(i)*time.Minute + 5*time.Second)},
			)
		}
		a.disc.d = &discDetail{
			key:     room,
			info:    a.disc.list[0],
			members: []discMember{{ID: "mb_keke", Discussion: room, Name: "Keke 助手", Agent: "claude", BotID: "bot_keke"}},
			msgs:    msgs,
			execs:   execs,
			md:      map[string][]mdBlock{},
			follow:  true,
		}
		a.disc.details = map[string]*discDetail{room: a.disc.d}
		a.disc.sel = room
		a.selected = discTabKey(room)
		a.disc.panel = false
		a.state.SidebarHidden = true

		tt := newPreviewTesterSize(a, true, 1280, 760)
		settle(tt)

		turn1Label := L().ChatTimelineTurnLabel(1, "第 1 个排查问题锚点")
		tickRect, ok := tt.Find(turn1Label)
		if !ok {
			t.Fatalf("expected bot timeline rail tick %q; texts=%v", turn1Label, tt.Texts())
		}
		// 悬停导轨第 1 轮刻度：浮出锚定预览卡（包含提问标题与回复摘要）
		tt.MoveTo(tickRect.Center())
		settle(tt)
		if !tt.HasText("关键结论摘要 1") {
			t.Fatalf("expected timeline hover preview card to display reply preview line; texts=%v", tt.Texts())
		}

		// 点击第 1 轮刻度：平滑滚动至顶部第 1 轮并点亮 flash 高亮
		if err := tt.Click(turn1Label); err != nil {
			t.Fatalf("click timeline rail turn 1: %v", err)
		}
		tt.Advance(250 * time.Millisecond)
		settle(tt)
		if a.disc.flash != "u_1" {
			t.Fatalf("expected flash=u_1 after jumping via timeline rail, got %q", a.disc.flash)
		}
		if a.disc.d.follow {
			t.Fatal("expected follow=false after jumping up via timeline rail")
		}
		if !tt.HasText("第 1 个排查问题锚点") {
			t.Fatalf("expected turn 1 scrolled into viewport after clicking timeline rail")
		}
	})
}

func buildPhase4VisualScene(t *testing.T, groupMode bool, emptyDirect bool) *app {
	t.Helper()
	now := time.Now()
	a := previewApp(t)
	setupPhase4BotRoles(a)
	a.tasks = []taskInfo{{ID: "k_7f3a91c2", Title: "定位慢查询根因", Status: "done"}}

	if !groupMode {
		room := "fp/p4_vis_direct"
		a.disc.list = []discSummary{{
			Key: room, Title: "Keke 助手", Status: "active", BotID: "bot_keke", Host: "host_self",
		}}
		d := &discDetail{
			key:     room,
			info:    a.disc.list[0],
			members: []discMember{{ID: "mb_keke", Discussion: room, Name: "Keke 助手", Agent: "claude", BotID: "bot_keke"}},
			execs:   map[string]discExec{},
			md:      map[string][]mdBlock{},
			follow:  true,
		}
		if !emptyDirect {
			t1Start := now.Add(-5 * time.Minute)
			t1End := t1Start.Add(34 * time.Second)
			t2Start := now.Add(-2 * time.Minute)
			t2End := t2Start.Add(18 * time.Second)
			d.execs["x1"] = discExec{
				ID: "x1", Member: "mb_keke", Message: "u1", Reply: "r1", State: "done",
				Agent: "claude", Model: "claude-opus-4-6", TraceCount: 3, StartedAt: &t1Start, EndedAt: &t1End, CreatedAt: t1Start,
			}
			d.execs["x2"] = discExec{
				ID: "x2", Member: "mb_keke", Message: "u2", Reply: "r2", State: "done",
				Agent: "claude", Model: "claude-opus-4-6", StartedAt: &t2Start, EndedAt: &t2End, CreatedAt: t2Start,
			}
			d.msgs = []discMessage{
				{ID: "u1", Seq: 1, Kind: "user", AuthorID: "host_self", AuthorName: "邓博", Target: "mb_keke", Execution: "x1", Body: "帮我检查一下桌面端机器人消息流对齐情况，顺便看下任务 k_7f3a91c2 的结果。", CreatedAt: t1Start},
				{ID: "r1", Seq: 2, Kind: "reply", AuthorMember: "mb_keke", AuthorName: "Keke 助手", AuthorAgent: "claude", Execution: "x1", Body: "已完成全部核心路径排查（关联子任务 k_7f3a91c2）：\n\n### 核对结果\n\n1. 760pt 居中版心在宽屏自动居中，分屏与检查器展开后平滑铺满。\n2. 1:1 机器人直聊与活跃会话保持同构：无多余头像头行与每条重复的模型/工作区尾注。\n\n| 检查项 | 状态 | 备注 |\n| --- | --- | --- |\n| 居中版心 | 通过 | 760pt 随字号缩放 |\n| 悬停图标栏 | 通过 | 固定高度零抖动 |", CreatedAt: t1End},
				{ID: "u2", Seq: 3, Kind: "user", AuthorID: "host_self", AuthorName: "邓博", Target: "mb_keke", Execution: "x2", Quote: "r1", Body: "很好，下一步把深浅色视觉截图也一并检查下。", CreatedAt: t2Start},
				{ID: "r2", Seq: 4, Kind: "reply", AuthorMember: "mb_keke", AuthorName: "Keke 助手", AuthorAgent: "claude", Execution: "x2", Body: "好的，已准备深色与浅色双主题离屏截图，重点核对对比度、引用胶囊与波浪时间线导轨位置。", CreatedAt: t2End},
			}
			d.info.MsgSeq = 4
		}
		a.disc.d = d
		a.disc.details = map[string]*discDetail{room: d}
		a.disc.sel = room
		a.selected = discTabKey(room)
		a.disc.panel = false
		a.state.SidebarHidden = true
		return a
	}

	room := "fp/p4_vis_group"
	a.disc.list = []discSummary{{
		Key: room, Title: "报障排查群", Status: "active", BotID: "bot_ops", Host: "host_self",
		Lark: true, LarkChatType: "group", LarkChatName: "报障排查群",
	}}
	tCard := now.Add(-4 * time.Minute)
	tPeer := now.Add(-3 * time.Minute)
	tOwn := now.Add(-2 * time.Minute)
	tBotStart := now.Add(-2 * time.Minute)
	tBotEnd := tBotStart.Add(28 * time.Second)
	card := &store.ExternalCard{
		Platform:    "feishu",
		Source:      "告警机器人",
		Title:       "P0 核心支付网关延迟飙升",
		Subtitle:    "prod-east-paygw · 连续 3 分钟 P99 > 1200ms",
		HeaderColor: "red",
		HeaderTags:  []string{"P0 告警", "生产环境"},
		Body:        "触发规则 `paygw_p99_critical`，已自动建单 k_7f3a91c2，请值班研发尽快核查。",
		Fields: []store.CardField{
			{Label: "影响地域", Value: "华东-上海 / 3 可用区"},
			{Label: "值班负责人", Value: "林远 · 值班排障官"},
		},
		Tables: []store.CardTable{{
			Columns: []string{"集群", "实例", "P99 延迟", "错误率", "QPS", "当前状态"},
			Rows: [][]string{
				{"cn-east-1a", "`paygw-01`", "1,482ms", "11.4%", "16,820", "已限流"},
				{"cn-east-1b", "`paygw-02`", "1,295ms", "8.6%", "15,490", "观察中"},
			},
		}},
		Links:           []store.CardLink{{Label: "查看监控大盘", URL: "https://monitor.example.com/paygw"}},
		DisabledActions: []string{"确认恢复", "转交二线"},
		SentAt:          &tCard,
	}
	d := &discDetail{
		key:  room,
		info: a.disc.list[0],
		members: []discMember{{
			ID: "mb_ops", Discussion: room, Name: "值班排障官", Agent: "codex", BotID: "bot_ops",
		}},
		execs: map[string]discExec{
			"x_g1": {
				ID: "x_g1", Member: "mb_ops", Message: "u_own", Reply: "r_bot", State: "done",
				Agent: "codex", Model: "gpt-5.4", TraceCount: 4, StartedAt: &tBotStart, EndedAt: &tBotEnd, CreatedAt: tBotStart,
			},
		},
		msgs: []discMessage{
			{ID: "m_card", Seq: 1, Kind: "user", AuthorID: "lark:ou_alert", AuthorName: "告警机器人", Card: card, CreatedAt: tCard},
			{ID: "u_peer", Seq: 2, Kind: "user", AuthorID: "lark:ou_lin", AuthorName: "林远", Body: "[Feishu chat_id=oc_1 chat_type=group message_id=om_2 sender=林远]\n\n我看 paygw-01 的连接池刚打满，是不是缓存雪崩导致的？", CreatedAt: tPeer},
			{ID: "u_own", Seq: 3, Kind: "user", AuthorID: "host_self", AuthorName: "邓博", Target: "mb_ops", Execution: "x_g1", Quote: "u_peer", Body: "[Feishu chat_id=oc_1 chat_type=group message_id=om_3 sender=邓博]\n\n帮我们比对下 14:00 前后的慢日志和发布记录，确认是否需要回滚。", CreatedAt: tOwn},
			{ID: "r_bot", Seq: 4, Kind: "reply", AuthorMember: "mb_ops", AuthorName: "值班排障官", AuthorAgent: "codex", Execution: "x_g1", Quote: "u_own", Body: "已完成日志与发布 diff 比对（关联任务 k_7f3a91c2）：\n\n- **直接根因**：13:58 灰度发布将热点商品 TTL 从 300s 误改为了 5s，导致 Redis 穿透打满 DB 连接池。\n- **恢复建议**：立即回滚配置项 `hot_item_ttl_sec=300` 并释放只读副本限流。\n\n```yaml\nhot_item_ttl_sec: 300\ncircuit_breaker: auto\n```", CreatedAt: tBotEnd},
		},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	d.info.MsgSeq = 4
	a.disc.d = d
	a.disc.details = map[string]*discDetail{room: d}
	a.disc.sel = room
	a.selected = discTabKey(room)
	a.disc.panel = false
	a.state.SidebarHidden = true
	return a
}

func TestDiscPhase4ThemeSwitchZeroUntrackedAndOwnedWrites(t *testing.T) {
	a := buildPhase4VisualScene(t, true, false)
	// 追加一条超长回复确保 msg_md 分块 + hoverMsgSel + chatTimelineRailView 全部参与深浅色切换验证
	now := time.Now()
	a.disc.d.msgs = append(a.disc.d.msgs, discMessage{
		ID: "r_long", Seq: 5, Kind: "reply", AuthorMember: "mb_ops", AuthorName: "值班排障官", AuthorAgent: "codex",
		Body: make8KLongMarkdownReport("THEME"), CreatedAt: now,
	})
	a.disc.d.info.MsgSeq = 5

	tt := newPreviewTesterSize(a, true, 1280, 900)
	settle(tt)

	// 悬停分块消息并切换深浅色主题，严查零 Untracked 与零 WriteInOwnedScope
	if r, ok := tt.Find("最终交付结论"); ok {
		tt.MoveTo(r.Center())
		settle(tt)
	}
	untrackedBefore := len(tt.Untracked())
	ownedBefore := len(tt.OwnedWrites())

	winCtx := a.uiContext()
	if winCtx == nil {
		t.Fatal("missing window context for theme switch")
	}
	winCtx.SetTheme(posseTheme(false))
	settle(tt)
	winCtx.SetTheme(posseTheme(true))
	settle(tt)

	if delta := tt.OwnedWrites()[ownedBefore:]; len(delta) != 0 {
		t.Fatalf("theme switch produced WriteInOwnedScope (%d): %v", len(delta), delta)
	}
	for _, loc := range tt.Untracked()[untrackedBefore:] {
		if strings.Contains(loc, "disc_feed.go") ||
			strings.Contains(loc, "disc_cards.go") ||
			strings.Contains(loc, "disc_md_chunk.go") ||
			strings.Contains(loc, "disc_turns.go") ||
			strings.Contains(loc, "disctrace.go") ||
			strings.Contains(loc, "discussions.go") ||
			strings.Contains(loc, "chat_widgets.go") ||
			strings.Contains(loc, "skills_reader.go") {
			t.Fatalf("theme switch produced Untracked read in Phase 4 code: %s", loc)
		}
	}

	// 独立验证机器人时间线导轨在深浅色切换下零 Untracked 读取（无任何豁免）
	items, _ := buildDiscFeedItems(a.disc.d, "", nil)
	visSig := ui.NewSignal(chatVisibleTurnRange{firstID: "m_card", lastID: "u_own"})
	actSig := ui.NewSignal("u_own")
	var railCtx *ui.Context
	ttRail := newTester(func() {
		c := ui.Current()
		railCtx = c
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			type rk struct {
				th  *ui.Theme
				loc string
			}
			ui.DynamicOn(func() rk {
				return rk{th: currentTheme(c), loc: c.Locale()}
			}, func(k rk) {
				turns, order := extractDiscTurnMarkers(items, k.th, colors(k.th))
				chatTimelineRailView(chatTimelineRailConfig{
					Turns:           turns,
					TurnOrder:       order,
					VisibleTurnsSig: visSig,
					ActiveTurnSig:   actSig,
					Theme:           k.th,
				})
			})
		})
	}, 480, 480)
	settle(ttRail)
	railCtx.SetTheme(posseTheme(false))
	settle(ttRail)
	railCtx.SetTheme(posseTheme(true))
	settle(ttRail)
	if u := ttRail.Untracked(); len(u) != 0 {
		t.Fatalf("standalone bot timeline rail theme switch produced Untracked reads: %v", u)
	}
	if ow := ttRail.OwnedWrites(); len(ow) != 0 {
		t.Fatalf("standalone bot timeline rail theme switch produced OwnedWrites: %v", ow)
	}
}

func TestDiscPhase4VisualSnapshots(t *testing.T) {
	capture := os.Getenv("POSSE_PREVIEW_DIR") != ""

	cases := []struct {
		name        string
		groupMode   bool
		emptyDirect bool
		longChunk   bool
		dark        bool
		width       int
		height      int
	}{
		{"01-direct-1on1-dark.png", false, false, false, true, 1280, 920},
		{"02-direct-1on1-light.png", false, false, false, false, 1280, 920},
		{"03-direct-1on1-empty-dark.png", false, true, false, true, 1280, 760},
		{"04-direct-1on1-empty-light.png", false, true, false, false, 1280, 760},
		{"05-feishu-group-schemeA-dark.png", true, false, false, true, 1280, 1240},
		{"06-feishu-group-schemeA-light.png", true, false, false, false, 1280, 1240},
		{"07-feishu-group-long-chunk-dark.png", true, false, true, true, 1280, 1080},
		{"08-feishu-group-long-chunk-light.png", true, false, true, false, 1280, 1080},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := buildPhase4VisualScene(t, tc.groupMode, tc.emptyDirect)
			if tc.longChunk {
				now := time.Now()
				tStart := now.Add(-19 * time.Second)
				a.disc.d.execs["x_long"] = discExec{
					ID: "x_long", Member: "mb_ops", Message: "u_own", Reply: "r_long", State: "done",
					Agent: "codex", StartedAt: &tStart, EndedAt: &now, CreatedAt: tStart,
				}
				a.disc.d.msgs = append(a.disc.d.msgs, discMessage{
					ID: "r_long", Seq: 5, Kind: "reply", AuthorMember: "mb_ops", AuthorName: "值班排障官", AuthorAgent: "codex",
					Execution: "x_long", Body: make8KLongMarkdownReport("VIS"), CreatedAt: now,
				})
				a.disc.d.info.MsgSeq = 5
			}
			tt := newPreviewTesterSize(a, tc.dark, tc.width, tc.height)
			settle(tt)
			if capture {
				savePNG(t, tt, tc.name)
			}
		})
	}
}
