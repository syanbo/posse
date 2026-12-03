package app

import (
	"os"
	"strings"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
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
	a.taskTab = 1
	a.sched.list = list
	a.sched.sel = list[0].ID
	a.sched.detail = detail

	// 1. 本机控制态：应看到分段切换（定时任务在左、派发任务在右）、运行历史和写按钮
	tt := newPreviewTester(a, false)
	tt.Frame()
	schedRect, ok := tt.Find("定时任务")
	if !ok {
		t.Fatalf("expected schedules tab button")
	}
	dispRect, ok := tt.Find("派发任务")
	if !ok {
		t.Fatalf("expected dispatched tab button")
	}
	if schedRect.X >= dispRect.X {
		t.Fatalf("expected 定时任务 on the left of 派发任务, got sched=%+v disp=%+v", schedRect, dispRect)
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
	for _, forbidden := range []string{"立即试跑", "暂停", "编辑", "删除", "全部标为已读", "标为已读"} {
		if _, ok := ttRO.Find(forbidden); ok {
			t.Errorf("read-only viewer must hide write button %q", forbidden)
		}
	}
	if _, ok := ttRO.Find("工作日早间单测巡检"); !ok {
		t.Fatalf("read-only viewer should still display schedule details")
	}

	// 3. 旧远端节点不宣告 schedules.v1 时自动隐藏定时任务分段
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"models.v1"}}
	ttOld := newPreviewTester(a, false)
	ttOld.Frame()
	if _, ok := ttOld.Find("定时任务"); ok {
		t.Errorf("legacy remote daemon without schedules.v1 should hide schedules tab")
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
	a.taskTab = 1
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
	a.taskTab = 1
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

func TestPreviewSchedules(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := map[bool]string{true: "dark", false: "light"}[dark]
		a := previewApp(t)
		list, detail := sampleSchedules()
		a.selected = taskBoardID
		a.taskTab = 1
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
	}
}
