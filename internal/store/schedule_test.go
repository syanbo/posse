package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestScheduleCRUDAndIdempotency(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Millisecond)
	next := now.Add(time.Hour)
	sc := Schedule{
		ID:            NewID("sc_"),
		Name:          "Morning audit",
		Enabled:       false,
		Expr:          "0 9 * * 1-5",
		Timezone:      "Asia/Shanghai",
		GraceMinutes:  30,
		OverlapPolicy: ScheduleOverlapSkip,
		PrecheckSec:   60,
		ProjectID:     "p_1",
		WorkspaceMode: ScheduleWSNewPerRun,
		KeepWorktrees: 3,
		Agent:         "codex",
		Permission:    SchedulePermReadOnly,
		Prompt:        "Check tests",
		TimeoutSec:    900,
		UseMemory:     true,
		NotifyDesktop: true,
		NotifyMobile:  true,
		NextRunAt:     &next,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.AddSchedule(sc); err != nil {
		t.Fatalf("add schedule: %v", err)
	}

	got, err := st.Schedule(sc.ID)
	if err != nil || got.Name != sc.Name || got.Enabled {
		t.Fatalf("get schedule: %+v, err=%v", got, err)
	}

	slot := now.Truncate(time.Minute)
	run := ScheduleRun{
		ID:             NewID("sr_"),
		ScheduleID:     sc.ID,
		TriggerKind:    ScheduleTriggerCron,
		ScheduledAt:    slot,
		Status:         ScheduleRunRunning,
		TaskID:         "k_1",
		WorkspaceID:    "w_owned",
		OwnedWorkspace: true,
		Unread:         true,
		CreatedAt:      now,
	}
	ok, err := st.AddScheduleRun(run)
	if err != nil || !ok {
		t.Fatalf("first insert: ok=%v err=%v", ok, err)
	}
	// 同槽位的 catchup 也必须被自动唯一索引拦住（跨 cron/catchup 幂等）
	dupCatchup := run
	dupCatchup.ID = NewID("sr_")
	dupCatchup.TriggerKind = ScheduleTriggerCatchup
	ok, err = st.AddScheduleRun(dupCatchup)
	if err != nil || ok {
		t.Fatalf("duplicate auto slot across cron/catchup should be ignored: ok=%v err=%v", ok, err)
	}

	// 同毫秒两次 manual 触发不应冲突
	m1 := ScheduleRun{ID: NewID("sr_"), ScheduleID: sc.ID, TriggerKind: ScheduleTriggerManual, ScheduledAt: now, Status: ScheduleRunQueued, CreatedAt: now}
	m2 := ScheduleRun{ID: NewID("sr_"), ScheduleID: sc.ID, TriggerKind: ScheduleTriggerManual, ScheduledAt: now, Status: ScheduleRunQueued, CreatedAt: now}
	if ins, err := st.AddScheduleRun(m1); err != nil || !ins {
		t.Fatalf("manual 1 failed: ins=%v err=%v", ins, err)
	}
	if ins, err := st.AddScheduleRun(m2); err != nil || !ins {
		t.Fatalf("manual 2 same ms should succeed: ins=%v err=%v", ins, err)
	}

	// SetScheduleLastRun 绝不能回退 AdvanceScheduleNext 推进过的游标
	next2 := next.Add(time.Hour)
	if err := st.AdvanceScheduleNext(sc.ID, &next2, now); err != nil {
		t.Fatalf("advance next: %v", err)
	}
	if err := st.SetScheduleLastRun(sc.ID, now, now); err != nil {
		t.Fatalf("set last run: %v", err)
	}
	afterCur, _ := st.Schedule(sc.ID)
	if afterCur.NextRunAt == nil || !afterCur.NextRunAt.Equal(next2) {
		t.Fatalf("next_run_at regressed: got %v want %v", afterCur.NextRunAt, next2)
	}

	// 未读工作区应被阻拦清理，已读后解锁（且只列出 owned_workspace=1）
	blocked, err := st.ScheduleWorkspaceBlocked("w_owned")
	if err != nil || !blocked {
		t.Fatalf("expected running+unread workspace blocked, got %v err=%v", blocked, err)
	}
	if _, err := st.MarkScheduleRunRead(run.ID); err != nil {
		t.Fatalf("mark read: %v", err)
	}
	// CAS 结束 run
	ended := now.Add(time.Minute)
	won, err := st.FinishScheduleRunCAS(run.ID, []string{ScheduleRunRunning}, ScheduleRun{Status: ScheduleRunSilentOK, EndedAt: &ended, Summary: "ok"})
	if err != nil || !won {
		t.Fatalf("expected CAS finish win: won=%v err=%v", won, err)
	}
	// 第二次 CAS 必须失败，防止双结算
	won2, err := st.FinishScheduleRunCAS(run.ID, []string{ScheduleRunRunning}, ScheduleRun{Status: ScheduleRunTimedOut, EndedAt: &ended, Summary: "timeout"})
	if err != nil || won2 {
		t.Fatalf("expected second CAS finish rejected: won=%v err=%v", won2, err)
	}
	blocked, _ = st.ScheduleWorkspaceBlocked("w_owned")
	if blocked {
		t.Fatalf("expected finished+read workspace unblocked")
	}
}
