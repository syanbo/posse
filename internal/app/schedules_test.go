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
