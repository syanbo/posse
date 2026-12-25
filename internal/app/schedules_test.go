package app

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

func sampleSchedules() ([]scheduleInfo, *scheduleDetail) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.Local)
	next := now.Add(24 * time.Hour)
	started := now
	ended := now.Add(42 * time.Second)
	preExit := 1

	s1 := scheduleInfo{
		Schedule: store.Schedule{
			ID:            "sc_daily",
			Name:          "工作日早间单测巡检",
			Enabled:       true,
			Expr:          "0 9 * * 1-5",
			Timezone:      "Asia/Shanghai",
			GraceMinutes:  30,
			OverlapPolicy: store.ScheduleOverlapSkip,
			PrecheckCmd:   "git fetch -q && [ $(git rev-list HEAD..origin/main --count) -gt 0 ]",
			PrecheckSec:   60,
			ProjectID:     "p_1",
			WorkspaceID:   "w_1",
			WorkspaceMode: store.ScheduleWSNewPerRun,
			KeepWorktrees: 3,
			Agent:         "claude",
			Permission:    store.SchedulePermReadOnly,
			Prompt:        "检查过去 24h 的改动并运行核心单测；无异常回复 NO_REPORT。",
			TimeoutSec:    900,
			UseMemory:     true,
			NotifyDesktop: true,
			NotifyMobile:  true,
			NextRunAt:     &next,
			CreatedAt:     now.Add(-48 * time.Hour),
			UpdatedAt:     now,
		},
		ProjectName:   "posse",
		WorkspaceName: "posse / main",
		UnreadCount:   1,
	}
	s2 := scheduleInfo{
		Schedule: store.Schedule{
			ID:            "sc_pr",
			Name:          "每小时待审 PR 冲突检查",
			Enabled:       false,
			Expr:          "0 * * * *",
			Timezone:      "Asia/Shanghai",
			GraceMinutes:  30,
			OverlapPolicy: store.ScheduleOverlapSkip,
			ProjectID:     "p_1",
			WorkspaceID:   "w_1",
			WorkspaceMode: store.ScheduleWSNewPerRun,
			KeepWorktrees: 3,
			Agent:         "antigravity",
			Permission:    store.SchedulePermReadOnly,
			Prompt:        "Check open PR conflicts.",
			TimeoutSec:    900,
			UseMemory:     true,
			CreatedAt:     now.Add(-24 * time.Hour),
			UpdatedAt:     now,
		},
		ProjectName:   "posse",
		WorkspaceName: "posse / main",
	}
	detail := &scheduleDetail{
		scheduleInfo: s1,
		Memory:       "12-03: 已记录 TestGitTrace 偶发超时，若无新报错不再重复提醒。",
		Runs: []store.ScheduleRun{
			{
				ID:          "sr_1",
				ScheduleID:  s1.ID,
				TriggerKind: store.ScheduleTriggerCron,
				ScheduledAt: now,
				StartedAt:   &started,
				EndedAt:     &ended,
				Status:      store.ScheduleRunNeedsReview,
				TaskID:      "k_demo",
				Summary:     "发现 internal/daemon/push.go 限频变更导致 1 处测试竞态，已在隔离 worktree 补齐复现单测。",
				Unread:      true,
				CreatedAt:   now,
			},
			{
				ID:           "sr_2",
				ScheduleID:   s1.ID,
				TriggerKind:  store.ScheduleTriggerCron,
				ScheduledAt:  now.Add(-24 * time.Hour),
				StartedAt:    &started,
				EndedAt:      &started,
				Status:       store.ScheduleRunSkippedPrecheck,
				PrecheckExit: &preExit,
				Summary:      "Precheck exited with code 1; skipped agent run.",
				CreatedAt:    now.Add(-24 * time.Hour),
			},
		},
	}
	return []scheduleInfo{s1, s2}, detail
}

func TestSchedulesBoardAndReadOnlyGuard(t *testing.T) {
	a := previewApp(t)
	list, detail := sampleSchedules()
	a.selected = taskBoardID
	a.sched.list = list
	a.sched.sel = list[0].ID
	a.sched.detail = detail

	// 1. 本机控制态：直接展示纯定时任务模块（不再有派发任务分段）、运行历史和写按钮
	tt := newPreviewTester(a, false)
	tt.Frame()
	if _, ok := tt.Find("定时任务"); !ok {
		t.Fatalf("expected schedules module title")
	}
	if _, ok := tt.Find("派发任务"); ok {
		t.Fatalf("dispatched tasks tab must not exist")
	}
	if _, ok := tt.Find("立即试跑"); !ok {
		t.Fatalf("expected run-now button in writable mode")
	}
	if _, ok := tt.Find("暂停"); !ok {
		t.Fatalf("expected pause button in writable mode")
	}
	if _, ok := tt.Find("待审核"); !ok {
		t.Fatalf("expected needs_review status label")
	}

	// 2. 远端只读查看态（无控制租约）：应隐藏所有写按钮，仅保留查看
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"schedules.v1"}}
	a.host = &hostSession{}
	ttRO := newPreviewTester(a, false)
	ttRO.Frame()
	for _, forbidden := range []string{"立即试跑", "暂停", "编辑", "删除", "全部标为已读", "标为已读", "标为未读"} {
		if _, ok := ttRO.Find(forbidden); ok {
			t.Errorf("read-only viewer must hide write button %q", forbidden)
		}
	}
	if _, ok := ttRO.Find("工作日早间单测巡检"); !ok {
		t.Fatalf("read-only viewer should still display schedule details")
	}

	// 3. 旧远端节点不宣告 schedules.v1 时展示不支持提示且隐藏新建/写操作
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"models.v1"}}
	ttOld := newPreviewTester(a, false)
	ttOld.Frame()
	if !ttOld.HasText("暂不支持定时任务") {
		t.Errorf("legacy remote daemon without schedules.v1 should display unsupported hint")
	}
	if _, ok := ttOld.Find("新建定时任务…"); ok {
		t.Errorf("legacy remote daemon without schedules.v1 must not render create button")
	}
}

func TestScheduleShellModeUI(t *testing.T) {
	a := previewApp(t)
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.Local)
	ended := now.Add(3 * time.Second)
	sh := scheduleInfo{
		Schedule: store.Schedule{
			ID:            "sc_shell",
			Name:          "每日磁盘空间检查",
			Enabled:       false,
			Expr:          "0 9 * * *",
			WorkspaceMode: store.ScheduleWSExisting,
			Agent:         store.ScheduleAgentShell,
			Prompt:        "df -h /",
			TimeoutSec:    60,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		ProjectName:   "posse",
		WorkspaceName: "posse / main",
		UnreadCount:   1,
	}
	a.selected = taskBoardID
	a.sched.list = []scheduleInfo{sh}
	a.sched.sel = sh.ID
	a.sched.detail = &scheduleDetail{
		scheduleInfo: sh,
		Runs: []store.ScheduleRun{{
			ID:          "sr_sh1",
			ScheduleID:  sh.ID,
			TriggerKind: store.ScheduleTriggerManual,
			ScheduledAt: now,
			StartedAt:   &now,
			EndedAt:     &ended,
			Status:      store.ScheduleRunNeedsReview,
			Summary:     "Filesystem Size Used Avail",
			Report:      "Filesystem Size Used Avail\n/dev/disk3s1 460Gi 210Gi 250Gi",
			Unread:      true,
		}},
	}

	tt := newPreviewTester(a, false)
	tt.Frame()
	if _, ok := tt.Find("纯脚本"); !ok {
		t.Fatalf("expected shell label in schedule detail")
	}
	if _, ok := tt.Find("df -h /"); !ok {
		t.Fatalf("expected shell command body in schedule detail")
	}
	if !tt.HasText("/dev/disk3s1") {
		t.Fatalf("expected run report output in run card")
	}
	if _, ok := tt.Find("跨次记忆"); ok {
		t.Fatalf("shell schedule must not render memory.md section")
	}

	// 打开编辑弹窗：应选中纯脚本并隐藏权限档位与 memory/mobile 开关
	a.openScheduleDialog(&sh)
	tt.Frame()
	if _, ok := tt.Find("纯脚本"); !ok {
		t.Fatalf("expected shell option in schedule dialog")
	}
	for _, hidden := range []string{"只读", "需审批", "自动放行", "启用跨次记忆（memory.md）"} {
		if _, ok := tt.Find(hidden); ok {
			t.Errorf("shell schedule dialog must hide %q", hidden)
		}
	}
}

func TestScheduleDialogRender(t *testing.T) {
	a := previewApp(t)
	a.selected = taskBoardID
	a.openScheduleDialog(nil)
	tt := newPreviewTester(a, false)
	tt.Frame()
	for _, want := range []string{"新建定时任务", "保存（暂停）", "保存并试跑"} {
		if _, ok := tt.Find(want); !ok {
			t.Errorf("schedule dialog missing %q", want)
		}
	}
	if !strings.Contains(a.sched.fExpr, "*") {
		t.Errorf("expected default cron expr, got %q", a.sched.fExpr)
	}
}

func TestScheduleOpenTaskAutoReadAndMarkUnreadToggle(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-app-sched-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	type markCall struct {
		ID     string `json:"id"`
		RunID  string `json:"runId"`
		Unread *bool  `json:"unread"`
	}
	calls := make(chan markCall, 4)
	srv := rpc.NewServer()
	srv.Handle("schedule.markRead", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p markCall
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		calls <- p
		return map[string]bool{"ok": true}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.Serve(ctx, ln) }()
	t.Cleanup(func() { cancel(); ln.Close(); <-done })

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.tasks = append(a.tasks, taskInfo{ID: "k_demo", Title: "[Schedule] 工作日早间单测巡检", Status: "done", Worker: "t2"})
	a.indexTasks()
	list, detail := sampleSchedules()
	a.selected = taskBoardID
	a.sched.list = list
	a.sched.sel = list[0].ID
	a.sched.detail = detail

	tt := newPreviewTester(a, false)
	tt.Frame()

	// 未读卡片显示「标为已读」，skipped_precheck 卡片不显示「标为未读」
	if _, ok := tt.Find("标为已读"); !ok {
		t.Fatalf("expected 标为已读 on unread run card")
	}
	if _, ok := tt.Find("标为未读"); ok {
		t.Fatalf("skipped_precheck run must not show 标为未读")
	}

	// 1. 点击「打开终端」应自动标为已读、清零本地未读数并直达关联 worker 终端
	if err := tt.Click("打开终端"); err != nil {
		t.Fatalf("click 打开终端: %v", err)
	}
	tt.Frame()
	if a.selected != "w1" || a.activeTerm["w1"] != "t2" {
		t.Fatalf("expected switched to worker terminal w1/t2, got selected=%q active=%q", a.selected, a.activeTerm["w1"])
	}
	if a.sched.list[0].UnreadCount != 0 || a.sched.detail.Runs[0].Unread {
		t.Fatalf("expected local unread cleared immediately on Open Terminal: count=%d runUnread=%v",
			a.sched.list[0].UnreadCount, a.sched.detail.Runs[0].Unread)
	}
	select {
	case c := <-calls:
		if c.RunID != "sr_1" || (c.Unread != nil && *c.Unread) {
			t.Fatalf("unexpected schedule.markRead payload on Open Terminal: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting schedule.markRead RPC on Open Terminal")
	}

	// 2. 切回定时任务详情：已读的 needs_review 卡片应显示「标为未读」，点击后恢复未读并发送 unread=true
	a.selected = taskBoardID
	a.markDirty()
	tt.Frame()
	if _, ok := tt.Find("标为未读"); !ok {
		t.Fatalf("expected 标为未读 on read needs_review run card")
	}
	if err := tt.Click("标为未读"); err != nil {
		t.Fatalf("click 标为未读: %v", err)
	}
	tt.Frame()
	if a.sched.list[0].UnreadCount != 1 || !a.sched.detail.Runs[0].Unread {
		t.Fatalf("expected local unread restored immediately on Mark Unread: count=%d runUnread=%v",
			a.sched.list[0].UnreadCount, a.sched.detail.Runs[0].Unread)
	}
	select {
	case c := <-calls:
		if c.RunID != "sr_1" || c.Unread == nil || !*c.Unread {
			t.Fatalf("unexpected schedule.markRead payload on Mark Unread: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting schedule.markRead(unread=true) RPC")
	}

	// 2b. 当 worker 终端已关闭但保留了隔离 worktree 工作区时，运行卡片提供「打开工作区」并同样自动标为已读
	a.tasks[len(a.tasks)-1].Worker = "t_closed"
	a.sched.detail.Runs[0].WorkspaceID = "w6"
	a.sched.detail.Runs[0].OwnedWorkspace = true
	a.markDirty()
	tt.Frame()
	if err := tt.Click("打开工作区"); err != nil {
		t.Fatalf("click 打开工作区: %v", err)
	}
	tt.Frame()
	if a.selected != "w6" || a.sched.list[0].UnreadCount != 0 || a.sched.detail.Runs[0].Unread {
		t.Fatalf("expected switched to workspace w6 and cleared unread: selected=%q count=%d", a.selected, a.sched.list[0].UnreadCount)
	}
	select {
	case c := <-calls:
		if c.RunID != "sr_1" || (c.Unread != nil && *c.Unread) {
			t.Fatalf("unexpected schedule.markRead payload on Open Workspace: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting schedule.markRead RPC on Open Workspace")
	}

	// 3. Nit-2：detail 未加载时，applyScheduleUnreadLocal 仍应按 list.LastRun 同步更新 UnreadCount
	last := detail.Runs[0]
	last.Unread = true
	a.sched.list[0].LastRun = &last
	a.sched.list[0].UnreadCount = 1
	a.sched.detail = nil
	a.applyScheduleUnreadLocal(list[0].ID, last.ID, false)
	if a.sched.list[0].UnreadCount != 0 || a.sched.list[0].LastRun.Unread {
		t.Fatalf("expected fallback LastRun local unread update without detail: count=%d unread=%v",
			a.sched.list[0].UnreadCount, a.sched.list[0].LastRun.Unread)
	}

	// 4. P2-1：桌面端聚焦关联了未读定时任务的 worker 终端，即使终端本身 cur.Unread=false 也应发送 terminal.seen
	seenCh := make(chan string, 2)
	srv.Handle("terminal.seen", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Terminal string `json:"terminal"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		seenCh <- p.Terminal
		return map[string]any{}, nil
	})
	a.sched.list[0].UnreadCount = 1
	a.tasks = append(a.tasks, taskInfo{ID: "k_sched_seen", Worker: "t_sched_worker", ScheduleID: list[0].ID, Status: "failed"})
	a.indexTasks()
	a.focused.Store(true)
	a.markRead(&terminalInfo{ID: "t_sched_worker", Running: false, Unread: false})
	select {
	case gotTerm := <-seenCh:
		if gotTerm != "t_sched_worker" {
			t.Fatalf("expected terminal.seen for t_sched_worker, got %q", gotTerm)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting terminal.seen for non-cur.Unread schedule worker")
	}
}

func TestPreviewSchedules(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := map[bool]string{true: "dark", false: "light"}[dark]
		a := previewApp(t)
		list, detail := sampleSchedules()
		a.selected = taskBoardID
		a.sched.list = list
		a.sched.sel = list[0].ID
		a.sched.detail = detail
		tt := newPreviewTester(a, dark)
		tt.Frame()
		savePNG(t, tt, "schedules-"+suffix+".png")

		a.openScheduleDialog(nil)
		ttDlg := newPreviewTester(a, dark)
		ttDlg.Frame()
		pass(ttDlg, 300*time.Millisecond)
		ttDlg.Frame()
		savePNG(t, ttDlg, "schedules-dialog-"+suffix+".png")
		ttDlg.Resize(960, 600)
		ttDlg.Frame()
		ttDlg.Frame()
		savePNG(t, ttDlg, "schedules-dialog-small-"+suffix+".png")
	}
}

func TestScheduleDialogCompactWindow(t *testing.T) {
	a := previewApp(t)
	a.selected = taskBoardID
	a.openScheduleDialog(nil)
	tt := newPreviewTesterSize(a, false, 960, 600)
	m := locales.In("zh-Hans")
	for _, label := range []string{m.SchedFieldCron(), m.SchedFieldTimezone()} {
		if r, ok := tt.Find(label); !ok || r.W < 180 {
			t.Errorf("%q field too narrow: %v", label, r)
		}
	}
	if r, ok := tt.Find(m.SchedSaveAndTest()); !ok || r.Y+r.H > 600-dialogMargin {
		t.Errorf("save action outside dialog: %v", r)
	}
}

func TestScheduleDialogLarkTargetSelectAndFieldArea(t *testing.T) {
	a := previewApp(t)
	a.selected = taskBoardID
	a.sched.larkTargets = []scheduleLarkTarget{
		{BotID: "b1", BotName: "Keke", ChatID: "c1", Label: "Keke / AI 万宝箱"},
		{BotID: "b1", BotName: "Keke", ChatID: "c2", Label: "Keke / Posse 迭代"},
		{BotID: "b1", BotName: "Keke", ChatID: "c3", Label: "Keke / 前端外交官"},
		{BotID: "b1", BotName: "Keke", ChatID: "c4", Label: "Keke / 报障排查"},
		{BotID: "b1", BotName: "Keke", ChatID: "c5", Label: "Keke / 线上值班通知群"},
	}
	a.openScheduleDialog(nil)
	a.sched.fName = "个人日报 · 20:30 草稿"
	a.sched.fExpr = "30 20 * * *"
	a.sched.fTimezone = "Asia/Shanghai"
	a.sched.fPrecheck = "/opt/homebrew/bin/python3 /Users/dengbo/Desktop/AI/automations/frontend.py"
	a.sched.fPrompt = strings.Join([]string{
		"1. 汇总今日已完成的重点提交与线上排查记录。",
		"2. 核对昨日遗留事项的当前状态与阻塞项。",
		"3. 提炼 3～5 条核心重点工作，按「重点工作 | 状态 | 截止时间 | 进展说明」输出分条草稿，状态严格落入 B 列下拉枚举，截止时间留空；进展说明精简为一句话，只写核心结果与当前状态，不要写仓库名、分支名、打包/真机验证等过程细节。",
		"4. 严格只读：禁止写入飞书表格、禁止发送飞书消息、禁止修改任何本地代码。输出今日日报文档链接与精简草稿，等待确认后再写入。",
		"5. 若今日无新增有效产出，直接回复 NO_REPORT。",
	}, "\n")

	tt := newPreviewTesterSize(a, true, 900, 920)
	tt.Frame()
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "schedules-dialog-lark-fixed.png")
	}

	m := locales.In("zh-Hans")
	if !tt.HasText(m.SchedLarkTarget()) {
		t.Fatalf("expected visible label %q for Lark target selector", m.SchedLarkTarget())
	}
	selRect, ok := tt.Find(m.SchedLarkTarget())
	if !ok {
		t.Fatalf("missing Lark target selector")
	}
	nameRect, ok := tt.Find(m.SchedFieldName())
	if !ok {
		t.Fatalf("missing name field")
	}
	promptRect, ok := tt.Find(m.SchedFieldPrompt())
	if !ok {
		t.Fatalf("missing prompt fieldArea")
	}
	// fieldArea 的 TextArea 应贴到外层聚焦框内侧（仅差 1px 边框），不能再被外层 12px padding 缩进导致滚动条悬空
	nameOuterRight := nameRect.X + nameRect.W + 12
	if promptRect.X+promptRect.W < nameOuterRight-2 {
		t.Errorf("prompt TextArea right edge inset too far: prompt=%+v nameOuterRight=%g", promptRect, nameOuterRight)
	}
	// 下拉框与弹窗其它全宽控件对齐，不向右越界
	if selRect.X+selRect.W > nameOuterRight+2 {
		t.Errorf("Lark target select overflows dialog fields: sel=%+v nameOuterRight=%g", selRect, nameOuterRight)
	}

	// 打开下拉菜单并选择第 4 个群聊
	if err := tt.Click(m.SchedLarkTarget()); err != nil {
		t.Fatalf("open Lark target select: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Keke / 报障排查"); err != nil {
		t.Fatalf("choose Lark target: %v", err)
	}
	tt.Frame()
	if a.sched.fLarkBot != "b1" || a.sched.fLarkChat != "c4" || !a.sched.larkDirty {
		t.Fatalf("Lark target = (%q, %q, dirty=%v), want (b1, c4, true)", a.sched.fLarkBot, a.sched.fLarkChat, a.sched.larkDirty)
	}

	// 点击提示词多行输入框并连续输入多行文本，每次 OnChange(markDirty) 重建弹窗时不应被名称框 AutoFocus 抢走焦点
	a.sched.fName = ""
	a.sched.fPrompt = ""
	a.markDirty()
	tt.Frame()
	if err := tt.Click(m.SchedFieldPrompt()); err != nil {
		t.Fatalf("click prompt fieldArea: %v", err)
	}
	tt.Frame()
	tt.Type("第一行内容")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Type("第二行内容")
	tt.Frame()
	if a.sched.fPrompt != "第一行内容\n第二行内容" {
		t.Fatalf("prompt typing stolen or lost: fPrompt=%q fName=%q", a.sched.fPrompt, a.sched.fName)
	}
	if a.sched.fName != "" {
		t.Fatalf("name field unexpectedly received prompt input: %q", a.sched.fName)
	}
}

func TestScheduleSessionReuseUI(t *testing.T) {
	a := previewApp(t)
	now := time.Date(2026, 12, 16, 20, 30, 0, 0, time.Local)
	reuseSched := scheduleInfo{
		Schedule: store.Schedule{
			ID:            "sc_reuse",
			Name:          "个人日报草稿",
			Enabled:       true,
			Expr:          "30 20 * * *",
			WorkspaceMode: store.ScheduleWSExisting,
			SessionMode:   store.ScheduleSessionReuse,
			Agent:         "antigravity",
			Permission:    store.SchedulePermReadOnly,
			Prompt:        "生成今日日报草稿",
			TimeoutSec:    900,
			UseMemory:     true,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		ProjectName:   "Works",
		WorkspaceName: "Works / main",
	}
	a.selected = taskBoardID
	a.sched.list = []scheduleInfo{reuseSched}
	a.sched.sel = reuseSched.ID
	a.sched.detail = &scheduleDetail{scheduleInfo: reuseSched}

	m := locales.In("zh-Hans")
	tt := newPreviewTester(a, false)
	tt.Frame()
	if !tt.HasText(m.SchedSessionReuse()) {
		t.Fatalf("expected detail card to display %q when sessionMode=reuse", m.SchedSessionReuse())
	}

	// 切回定时任务首页再测新建弹窗，避免背景详情卡片里的同名徽标干扰查找
	a.showScheduleHome()
	a.markDirty()

	// 新建弹窗默认 new-per-run：应隐藏会话复用开关
	a.openScheduleDialog(nil)
	tt.Frame()
	if _, ok := tt.Find(m.SchedSessionReuse()); ok {
		t.Fatalf("new-per-run workspace mode must hide session reuse checkbox")
	}
	if tt.HasText(m.SchedSessionReuseHint()) {
		t.Fatalf("new-per-run workspace mode must hide session reuse hint")
	}

	// 切到当前工作区：应展示会话复用开关和轮换说明
	a.sched.fWSMode = 1
	a.markDirty()
	tt.Frame()
	if _, ok := tt.Find(m.SchedSessionReuse()); !ok {
		t.Fatalf("existing workspace mode must render session reuse checkbox")
	}
	if !tt.HasText(m.SchedSessionReuseHint()) {
		t.Fatalf("existing workspace mode must render session reuse hint")
	}

	// 切到纯脚本模式：即便在当前工作区下也必须隐藏会话复用开关
	a.sched.fAgent = store.ScheduleAgentShell
	a.markDirty()
	tt.Frame()
	if _, ok := tt.Find(m.SchedSessionReuse()); ok {
		t.Fatalf("shell schedule must hide session reuse checkbox")
	}

	// 编辑已有复用任务：打开时自动勾选 fReuseSession
	a.openScheduleDialog(&reuseSched)
	tt.Frame()
	if !a.sched.fReuseSession {
		t.Fatalf("expected fReuseSession=true when editing reuse schedule")
	}
}

func TestScheduleAuditDesktopUI(t *testing.T) {
	a := previewApp(t)
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.Local)

	// 1. 活跃运行卡片展示「中止运行」按钮
	activeSched := scheduleInfo{
		Schedule: store.Schedule{
			ID: "sc_act", Name: "Running script", Enabled: true, Expr: "0 9 * * *",
			WorkspaceMode: store.ScheduleWSExisting, Agent: store.ScheduleAgentShell,
			Prompt: "sleep 60", NotifyDesktop: true, TimeoutSec: 900, GraceMinutes: 30,
		},
	}
	a.selected = taskBoardID
	a.sched.list = []scheduleInfo{activeSched}
	a.sched.sel = activeSched.ID
	a.sched.detail = &scheduleDetail{
		scheduleInfo: activeSched,
		Runs: []store.ScheduleRun{{
			ID: "sr_act1", ScheduleID: activeSched.ID, TriggerKind: store.ScheduleTriggerManual,
			ScheduledAt: now, StartedAt: &now, Status: store.ScheduleRunRunning, CreatedAt: now,
		}},
	}
	tt := newPreviewTester(a, true)
	tt.Frame()
	m := locales.In("zh-Hans")
	if _, ok := tt.Find(m.SchedCancelRun()); !ok {
		t.Fatalf("expected %q button on active schedule run card", m.SchedCancelRun())
	}

	// 2. badgeCount 计入 NotifyDesktop=true 的定时未读，不计入 NotifyDesktop=false，且不与定时终端双计
	a.workspaces = []workspace{{
		ID: "w1", ProjectID: "p1", Name: "main", Kind: "main",
		Terminals: []terminalInfo{{
			ID: "t_sched_w", WorkspaceID: "w1", Agent: "claude", Running: true, Unread: true,
			AgentState: &agentState{Status: agent.StatusIdle},
		}},
	}}
	a.indexWorkspaces()
	a.applyTasks([]taskInfo{{ID: "k_s1", Worker: "t_sched_w", ScheduleID: "sc_desk", Status: "done"}})
	a.sched.list = []scheduleInfo{
		{Schedule: store.Schedule{ID: "sc_desk", NotifyDesktop: true}, UnreadCount: 2},
		{Schedule: store.Schedule{ID: "sc_mute", NotifyDesktop: false}, UnreadCount: 5},
	}
	if got := a.badgeCount(); got != 2 {
		t.Fatalf("badgeCount() = %d, want 2 (no double-count with schedule worker and ignore NotifyDesktop=false)", got)
	}

	// 3. applySchedules 遇到 lost 且 a.win == nil 时不应 panic
	a.win = nil
	a.sched.lastRunKey = map[string]string{"sc_desk": "sr_0:running"}
	a.applySchedules([]scheduleInfo{{
		Schedule: store.Schedule{ID: "sc_desk", Name: "Desk", NotifyDesktop: true},
		LastRun:  &store.ScheduleRun{ID: "sr_1", ScheduleID: "sc_desk", Status: store.ScheduleRunLost, Unread: true},
	}}, nil)

	// 4. 远端视图编辑已绑定角色的定时任务，渲染弹窗绝不能静默清空 fBotID
	v, _, remote := hostViewsFixture(t)
	remote.host.current.Connected = true
	remote.host.current.Controlled = true
	remote.host.current.Client = nil
	v.activate("remote")
	remote.selected = taskBoardID
	bound := scheduleInfo{
		Schedule: store.Schedule{
			ID: "sc_rem", Name: "Remote Role Sched", Expr: "0 9 * * *",
			WorkspaceMode: store.ScheduleWSExisting, Agent: "claude", BotID: "b_rem1",
			Prompt: "Check remote", NotifyDesktop: true,
		},
		RoleName: "Remote Reviewer",
	}
	remote.openScheduleDialog(&bound)
	if !remote.sched.editing {
		t.Fatalf("expected remote schedule dialog to open")
	}
	rt := newPreviewTester(remote, true)
	rt.Frame()
	if remote.sched.fBotID != "b_rem1" {
		t.Fatalf("remote dialog clobbered bound role fBotID=%q, want b_rem1", remote.sched.fBotID)
	}

	// 5. needs_review 状态标签随 Unread 联动：未读显示「待审核」，标为已读后立即显示「已完成」，标回未读切回「待审核」
	a2 := previewApp(t)
	reviewSched := scheduleInfo{
		Schedule: store.Schedule{
			ID: "sc_rev", Name: "Review sync", Enabled: true, Expr: "0 22 * * *",
			WorkspaceMode: store.ScheduleWSExisting, Agent: "antigravity",
			Prompt: "Review", NotifyDesktop: true, TimeoutSec: 900, GraceMinutes: 30,
		},
		UnreadCount: 1,
		LastRun: &store.ScheduleRun{
			ID: "sr_rev1", ScheduleID: "sc_rev", Status: store.ScheduleRunRunning,
		},
	}
	a2.selected = taskBoardID
	a2.sched.list = []scheduleInfo{reviewSched}
	a2.sched.sel = reviewSched.ID
	a2.sched.detail = &scheduleDetail{
		scheduleInfo: reviewSched,
		Runs: []store.ScheduleRun{{
			ID: "sr_rev1", ScheduleID: "sc_rev", TriggerKind: store.ScheduleTriggerCron,
			ScheduledAt: now, StartedAt: &now, EndedAt: &now,
			Status: store.ScheduleRunNeedsReview, Summary: "done", Unread: true, CreatedAt: now,
		}},
	}
	tt2 := newPreviewTester(a2, true)
	tt2.Frame()
	if !tt2.HasText(m.SchedRunNeedsReview()) {
		t.Fatalf("unread needs_review run should display %q", m.SchedRunNeedsReview())
	}
	// 侧栏在 LastRun 处于 running 时实时展示「运行中」
	if !tt2.HasText(m.SchedRunRunning()) {
		t.Fatalf("sidebar row should display %q when LastRun is active", m.SchedRunRunning())
	}
	a2.applyScheduleUnreadLocal("sc_rev", "sr_rev1", false)
	a2.markDirty()
	tt2.Frame()
	if tt2.HasText(m.SchedRunNeedsReview()) || !tt2.HasText(m.SchedRunDone()) {
		t.Fatalf("read needs_review run should switch from %q to %q", m.SchedRunNeedsReview(), m.SchedRunDone())
	}
	a2.applyScheduleUnreadLocal("sc_rev", "sr_rev1", true)
	a2.markDirty()
	tt2.Frame()
	if !tt2.HasText(m.SchedRunNeedsReview()) {
		t.Fatalf("marking run unread again should switch back to %q", m.SchedRunNeedsReview())
	}

	// 6. selectSchedule 重入上次离开的同一条定时任务时，不得因 sel 相同而跳过重新订阅与刷新
	a2.setWantedSchedule("")
	a2.refreshQueued.Store(true)
	a2.selectSchedule("sc_rev")
	if got := a2.wantedSchedule(); got != "sc_rev" {
		t.Fatalf("re-entering same schedule should restore wantedSchedule, got %q", got)
	}
}

func TestScheduleSidebarDragReorder(t *testing.T) {
	a := previewApp(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.Local)
	a.selected = taskBoardID
	a.sched.home = true
	a.sched.list = []scheduleInfo{
		{Schedule: store.Schedule{ID: "sc_1", Name: "任务甲", Enabled: true, Expr: "0 9 * * *", Agent: "claude", CreatedAt: now}},
		{Schedule: store.Schedule{ID: "sc_2", Name: "任务乙", Enabled: true, Expr: "0 10 * * *", Agent: "claude", CreatedAt: now}},
		{Schedule: store.Schedule{ID: "sc_3", Name: "任务丙", Enabled: true, Expr: "0 11 * * *", Agent: "claude", CreatedAt: now}},
	}
	tt := newPreviewTester(a, true)
	tt.Frame()

	r1, ok1 := tt.Find("任务甲")
	r3, ok3 := tt.Find("任务丙")
	if !ok1 || !ok3 {
		t.Fatalf("missing schedule rows: ok1=%v ok3=%v", ok1, ok3)
	}

	// 单击选中第一项不受拖拽影响
	if err := tt.Click("任务甲"); err != nil {
		t.Fatalf("click first schedule: %v", err)
	}
	tt.Frame()
	if a.sched.sel != "sc_1" {
		t.Fatalf("click did not select sc_1, got %q", a.sched.sel)
	}

	// 按住「任务甲」向下拖到「任务丙」下半部并松手：顺序变为 乙、丙、甲
	start := ui.Point{X: r1.X + r1.W/2, Y: r1.Y + r1.H/2}
	end := ui.Point{X: r3.X + r3.W/2, Y: r3.Y + r3.H + 14}
	tt.Press(start, 0)
	tt.MoveTo(ui.Point{X: start.X, Y: start.Y + 12})
	tt.Frame()
	tt.MoveTo(end)
	tt.Frame()
	tt.Release(end)
	tt.Frame()

	gotIDs := scheduleIDs(a.sched.list)
	wantIDs := []string{"sc_2", "sc_3", "sc_1"}
	if strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("drag reorder got %v, want %v", gotIDs, wantIDs)
	}

	// 乐观提交期间收到旧顺序轮询，applySchedules 必须维持新顺序不回跳
	a.sched.pendingOrder = wantIDs
	a.applySchedules([]scheduleInfo{
		{Schedule: store.Schedule{ID: "sc_1", Name: "任务甲", SortOrder: 1}},
		{Schedule: store.Schedule{ID: "sc_2", Name: "任务乙", SortOrder: 2}},
		{Schedule: store.Schedule{ID: "sc_3", Name: "任务丙", SortOrder: 3}},
	}, nil)
	if got := scheduleIDs(a.sched.list); strings.Join(got, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("pendingOrder failed to guard against stale poll: got %v, want %v", got, wantIDs)
	}
}

func TestScheduleSplitLayoutAndShareImportUI(t *testing.T) {
	a := previewApp(t)
	now := time.Date(2026, 12, 25, 19, 0, 0, 0, time.Local)
	next := now.Add(time.Hour)
	m := locales.In("zh-Hans")

	sc := scheduleInfo{
		Schedule: store.Schedule{
			ID: "sc_split", Name: "荷光者 · 晚间审查", Enabled: true, Expr: "0 22 * * *",
			Timezone: "Asia/Shanghai", WorkspaceMode: store.ScheduleWSExisting,
			Agent: "claude", Permission: store.SchedulePermReadOnly,
			Prompt: "Review recent commits", TimeoutSec: 1800, GraceMinutes: 180,
			UseMemory: true, NotifyDesktop: true, NextRunAt: &next,
		},
		WorkspaceName: "repo/main",
		UnreadCount:   1,
	}
	a.selected = taskBoardID
	a.sched.list = []scheduleInfo{sc}
	a.sched.sel = sc.ID
	a.sched.detail = &scheduleDetail{
		scheduleInfo: sc,
		Memory:       "Last review summary",
		Runs: []store.ScheduleRun{{
			ID: "sr_sp1", ScheduleID: sc.ID, TriggerKind: store.ScheduleTriggerCron,
			ScheduledAt: now, StartedAt: &now, EndedAt: &now,
			Status: store.ScheduleRunNeedsReview, Summary: "Found 2 issues", Unread: true, CreatedAt: now,
		}},
	}

	// 1. 宽屏方案 D 双栏：左栏操作卡 + 配置 + 记忆，右栏运行收件箱与就地「全部标为已读」
	tt := newPreviewTester(a, true)
	tt.Frame()
	runBtn, okRun := tt.Find(m.SchedRunNow())
	pauseBtn, okPause := tt.Find(m.SchedPause())
	editBtn, okEdit := tt.Find(m.SchedEdit())
	shareBtn, okShare := tt.Find(m.SchedShare())
	moreBtn, okMore := tt.Find(m.SchedMoreActions())
	markAllBtn, okMarkAll := tt.Find(m.SchedMarkAllRead())
	if !okRun || !okPause || !okEdit || !okShare || !okMore || !okMarkAll {
		t.Fatalf("missing Plan D controls: run=%v pause=%v edit=%v share=%v more=%v markAll=%v",
			okRun, okPause, okEdit, okShare, okMore, okMarkAll)
	}
	// 操作按钮位于左栏卡片内，而非右栏运行收件箱上方（左栏按钮 X 明显小于右栏「全部标为已读」按钮 X）
	if runBtn.X >= markAllBtn.X || shareBtn.X >= markAllBtn.X || pauseBtn.X >= markAllBtn.X || editBtn.X >= markAllBtn.X || moreBtn.X >= markAllBtn.X {
		t.Fatalf("expected left-column action card (runX=%.0f) to sit left of right-column inbox markAll (X=%.0f)", runBtn.X, markAllBtn.X)
	}

	// 2. 侧栏顶栏提供导入按钮，点击打开「导入定时任务」弹窗并校验实时预览与非法 JSON 拦截
	if _, ok := tt.Find(m.SchedImportEllipsis()); !ok {
		t.Fatalf("expected sidebar import icon button %q", m.SchedImportEllipsis())
	}
	a.openScheduleImportDialog()
	a.markDirty()
	tt.Frame()
	if !tt.HasText(m.SchedImportTitle()) {
		t.Fatalf("expected import dialog title %q", m.SchedImportTitle())
	}

	// 粘贴非法 JSON -> 展示格式错误提示
	a.sched.importRaw = `{"schema":"bad"}`
	a.markDirty()
	tt.Frame()
	if !tt.HasText(m.SchedImportInvalid()) {
		t.Fatalf("expected invalid bundle hint %q", m.SchedImportInvalid())
	}

	// 粘贴合法 posse.schedule.v1 分享包（含内嵌角色、源路径、飞书提示）-> 展示角色处理选项与路径/飞书提醒
	a.sched.importRaw = `{
		"schema": "posse.schedule.v1",
		"version": 1,
		"schedule": {
			"name": "Shared Review",
			"expr": "0 22 * * *",
			"timezone": "Asia/Shanghai",
			"agent": "claude",
			"permission": "readonly",
			"prompt": "Run /Users/alice/scripts/check.py"
		},
		"role": {
			"name": "Shared Bot",
			"agent": "claude",
			"permission": "readonly",
			"soul": "Be strict."
		},
		"hints": {
			"hasLarkNotify": true,
			"detectedLocalPaths": ["/Users/alice/scripts/check.py"]
		}
	}`
	a.markDirty()
	tt.Frame()
	if !tt.HasText("Shared Review") || !tt.HasText(m.SchedImportRoleLabel("Shared Bot")) || !tt.HasText(m.SchedImportPathWarn(1)) || !tt.HasText(m.SchedImportLarkHint()) {
		t.Fatalf("import preview missing expected role/path/lark hints")
	}

	// 3. 角色带 skip 权限 + URL 含 /home/ + 信任脚本提示：预览必须展示降级为「需审批」提醒、不误报 URL 为本地路径
	a.sched.importRaw = `{
		"schema": "posse.schedule.v1",
		"version": 1,
		"schedule": {
			"name": "Skip Preview",
			"expr": "0 22 * * *",
			"agent": "claude",
			"permission": "readonly",
			"prompt": "Open https://example.com/home/dashboard"
		},
		"role": {
			"name": "Risky Bot",
			"agent": "claude",
			"permission": "skip"
		},
		"hints": {"hadTrustedScripts": true}
	}`
	a.markDirty()
	tt.Frame()
	if !tt.HasText(m.SchedImportSkipDowngrade()) || !tt.HasText(m.SchedImportTrustedScriptsHint()) {
		t.Fatalf("expected skip downgrade and trusted scripts hints in preview")
	}
	if tt.HasText(m.SchedImportPathWarn(1)) {
		t.Fatalf("URL https://example.com/home/dashboard must not trigger local path warning")
	}

	// 4. 非法 Cron 表达式应在预览阶段直接提示错误
	a.sched.importRaw = `{"schema":"posse.schedule.v1","version":1,"schedule":{"name":"Bad Cron","expr":"99 99 * * *","agent":"claude","prompt":"Check"}}`
	a.markDirty()
	tt.Frame()
	if !tt.HasText(m.SchedImportInvalidCron()) {
		t.Fatalf("expected invalid cron hint %q", m.SchedImportInvalidCron())
	}

	// 5. 用户接手已结案且收件箱已读的定时任务终端后，不再被 isScheduleSuppressedTerminal 屏蔽桌面通知与角标
	a.workspaces = []workspace{{
		ID: "w_takeover", ProjectID: "p1", Name: "main", Kind: "main",
		Terminals: []terminalInfo{{
			ID: "t_takeover", WorkspaceID: "w_takeover", Agent: "claude", Running: true, Unread: true,
			AgentState: &agentState{Status: agent.StatusIdle},
		}},
	}}
	a.indexWorkspaces()
	a.applyTasks([]taskInfo{{ID: "k_takeover", Worker: "t_takeover", ScheduleID: "sc_split", Status: "done"}})
	// 当收件箱有未读时由定时任务统一计入（避免双计）
	a.sched.list[0].UnreadCount = 1
	if !a.isScheduleSuppressedTerminal(a.workspaces[0].Terminals[0]) {
		t.Fatalf("expected terminal suppressed while schedule has unread inbox items")
	}
	// 当定时任务已读结案后，用户继续人工对话产生的新终端未读恢复正常通知与角标
	a.sched.list[0].UnreadCount = 0
	if a.isScheduleSuppressedTerminal(a.workspaces[0].Terminals[0]) {
		t.Fatalf("expected terminal unsuppressed after schedule run ended and marked read")
	}

	// 6. 分享导出弹窗：展示自动扫描到的技能、脚本、记忆勾选项与复制/导出按钮
	a.closeScheduleImportDialog()
	a.openScheduleExportDialog(sc)
	a.sched.exportLoading = false
	a.sched.exportPreview = &scheduleExportPreviewResult{
		ScheduleName: sc.Name,
		HasRole:      true,
		RoleName:     "Web Reviewer",
		HasMemory:    true,
		MemoryBytes:  512,
		Skills: []scheduleAssetCandidate{{
			ID: "my-review", Kind: "skill", Label: "my-review",
			SourcePath: "/Users/alice/.agents/skills/my-review", FileCount: 2, Bytes: 2048, Selected: true,
		}},
		Scripts: []scheduleAssetCandidate{{
			ID: "/Users/alice/scripts/collect.py", Kind: "script", Label: "collect.py",
			SourcePath: "/Users/alice/scripts/collect.py", FileCount: 1, Bytes: 1024, Selected: true,
		}},
		UnbundledPaths: []string{"/Users/alice/missing.py"},
	}
	a.sched.exportSkills = map[string]bool{"my-review": true}
	a.sched.exportScripts = map[string]bool{"/Users/alice/scripts/collect.py": true}
	a.markDirty()
	tt.Frame()
	if !tt.HasText(m.SchedExportTitle()) || !tt.HasText("my-review") || !tt.HasText("collect.py") || !tt.HasText(m.SchedExportUnbundledHint(1)) {
		t.Fatalf("export dialog missing discovered skill/script/unbundled hints")
	}
	if _, ok := tt.Find(m.SchedCopyBundle()); !ok {
		t.Fatalf("export dialog missing copy button")
	}
	if _, ok := tt.Find(m.SchedExportFile()); !ok {
		t.Fatalf("export dialog missing export file button")
	}
	a.closeScheduleExportDialog()

	// 7. 导入弹窗随包技能与脚本源码审查：粘贴含 skills/scripts 的分享包，点击「查看源码」展开预览
	a.openScheduleImportDialog()
	a.sched.importRaw = `{
		"schema": "posse.schedule.v1",
		"version": 1,
		"schedule": {
			"name": "Self Contained",
			"expr": "0 22 * * *",
			"agent": "claude",
			"permission": "readonly",
			"prompt": "Read {{POSSE_SKILL:my-review}}/SKILL.md and run {{POSSE_SCRIPT:collect.py}}"
		},
		"skills": [{"name": "my-review", "files": [{"path": "SKILL.md", "content": "# My Review Skill\nDo checks."}]}],
		"scripts": [{"path": "collect.py", "content": "#!/usr/bin/env python3\nprint('UNIQUE_SCRIPT_TOKEN')\n", "executable": true}]
	}`
	a.markDirty()
	tt.Frame()
	if !tt.HasText(m.SchedImportSkillsLabel(1)) || !tt.HasText(m.SchedImportScriptsCheck(1)) {
		t.Fatalf("import dialog missing bundled skill/script controls")
	}
	if tt.HasText("UNIQUE_SCRIPT_TOKEN") {
		t.Fatalf("script source should stay collapsed until inspected")
	}
	a.sched.importInspectKey = "script:collect.py"
	a.markDirty()
	tt.Frame()
	if !tt.HasText("UNIQUE_SCRIPT_TOKEN") || !tt.HasText(m.SchedImportHideCode()) {
		t.Fatalf("expected expanded script source code and hide toggle")
	}
}
