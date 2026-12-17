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

	// 活跃运行应阻拦工作区自动清理；已读/未读状态与工作区清理保护解耦
	blocked, err := st.ScheduleWorkspaceBlocked("w_owned")
	if err != nil || !blocked {
		t.Fatalf("expected running workspace blocked, got %v err=%v", blocked, err)
	}
	if _, err := st.MarkScheduleRunRead(run.ID); err != nil {
		t.Fatalf("mark read: %v", err)
	}
	// 已读但仍在运行中，仍须继续阻拦清理
	blocked, err = st.ScheduleWorkspaceBlocked("w_owned")
	if err != nil || !blocked {
		t.Fatalf("expected read-but-running workspace still blocked, got %v err=%v", blocked, err)
	}
	// CAS 结束 run 为待审核（未读）
	ended := now.Add(time.Minute)
	won, err := st.FinishScheduleRunCAS(run.ID, []string{ScheduleRunRunning}, ScheduleRun{Status: ScheduleRunNeedsReview, EndedAt: &ended, Summary: "review", Unread: true})
	if err != nil || !won {
		t.Fatalf("expected CAS finish win: won=%v err=%v", won, err)
	}
	// 第二次 CAS 必须失败，防止双结算
	won2, err := st.FinishScheduleRunCAS(run.ID, []string{ScheduleRunRunning}, ScheduleRun{Status: ScheduleRunTimedOut, EndedAt: &ended, Summary: "timeout"})
	if err != nil || won2 {
		t.Fatalf("expected second CAS finish rejected: won=%v err=%v", won2, err)
	}
	// 无活跃运行与活跃任务时，仅未读标记不再阻拦 ScheduleWorkspaceBlocked
	blocked, _ = st.ScheduleWorkspaceBlocked("w_owned")
	if blocked {
		t.Fatalf("expected finished workspace unblocked at store level even when unread")
	}

	// 同工作区存在活跃 task（例如用户通过 task.send 追问重新打开）时必须阻拦清理
	if err := st.AddTask(Task{
		ID:          "k_1",
		Title:       "sched task",
		Spec:        "check",
		WorkspaceID: "w_owned",
		Worker:      "t_w1",
		Agent:       "codex",
		Status:      TaskRunning,
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("add task: %v", err)
	}
	blocked, err = st.ScheduleWorkspaceBlocked("w_owned")
	if err != nil || !blocked {
		t.Fatalf("expected workspace with running task blocked, got %v err=%v", blocked, err)
	}
	if _, err := st.FinishTask("k_1", TaskDone, "ok", "", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("finish task: %v", err)
	}
	if blocked, err = st.ScheduleWorkspaceBlocked("w_owned"); err != nil || blocked {
		t.Fatalf("expected workspace unblocked after task finished, got %v err=%v", blocked, err)
	}

	// 同工作区存在固定/休眠终端（parked/pinned）时必须阻拦清理
	if err := st.AddTerminal(Terminal{
		ID:          "t_parked",
		WorkspaceID: "w_owned",
		Agent:       "claude",
		State:       "parked",
		Pinned:      true,
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("add parked terminal: %v", err)
	}
	if blocked, err = st.ScheduleWorkspaceBlocked("w_owned"); err != nil || !blocked {
		t.Fatalf("expected workspace with parked/pinned terminal blocked, got %v err=%v", blocked, err)
	}

	// 按 task / worker / owned workspace 自动已读，以及单条未读切换与过期未读归档
	sid, changed, err := st.MarkScheduleRunsReadByWorker("t_w1")
	if err != nil || !changed || sid != sc.ID {
		t.Fatalf("MarkScheduleRunsReadByWorker = (%q, %v, %v), want (%q, true, nil)", sid, changed, err, sc.ID)
	}
	if _, changed, err := st.SetScheduleRunUnread(run.ID, true); err != nil || !changed {
		t.Fatalf("SetScheduleRunUnread(true) = (%v, %v)", changed, err)
	}
	if sid, changed, err := st.MarkScheduleRunsReadByTask("k_1"); err != nil || !changed || sid != sc.ID {
		t.Fatalf("MarkScheduleRunsReadByTask = (%q, %v, %v)", sid, changed, err)
	}
	if _, changed, err := st.SetScheduleRunUnread(run.ID, true); err != nil || !changed {
		t.Fatalf("SetScheduleRunUnread(true) again = (%v, %v)", changed, err)
	}
	if sid, changed, err := st.MarkOwnedScheduleRunsReadByWorkspace("w_owned"); err != nil || !changed || sid != sc.ID {
		t.Fatalf("MarkOwnedScheduleRunsReadByWorkspace = (%q, %v, %v)", sid, changed, err)
	}

	// 验证 ArchiveSupersededScheduleRuns 只归档不晚于当前运行的旧未读，不动更新的未读
	_, _, _ = st.SetScheduleRunUnread(run.ID, true)
	newer := ScheduleRun{
		ID:          NewID("sr_"),
		ScheduleID:  sc.ID,
		TriggerKind: ScheduleTriggerCron,
		ScheduledAt: slot.Add(time.Hour),
		Status:      ScheduleRunNeedsReview,
		Unread:      true,
		CreatedAt:   now.Add(time.Hour),
	}
	if _, err := st.AddScheduleRun(newer); err != nil {
		t.Fatalf("add newer run: %v", err)
	}
	future := ScheduleRun{
		ID:          NewID("sr_"),
		ScheduleID:  sc.ID,
		TriggerKind: ScheduleTriggerCron,
		ScheduledAt: slot.Add(2 * time.Hour),
		Status:      ScheduleRunNeedsReview,
		Unread:      true,
		CreatedAt:   now.Add(2 * time.Hour),
	}
	if _, err := st.AddScheduleRun(future); err != nil {
		t.Fatalf("add future run: %v", err)
	}
	archived, err := st.ArchiveSupersededScheduleRuns(sc.ID, newer.ID, newer.CreatedAt)
	if err != nil || archived != 1 {
		t.Fatalf("ArchiveSupersededScheduleRuns = (%d, %v), want (1, nil)", archived, err)
	}
	rOld, _ := st.ScheduleRun(run.ID)
	rNew, _ := st.ScheduleRun(newer.ID)
	rFut, _ := st.ScheduleRun(future.ID)
	if rOld.Unread || !rNew.Unread || !rFut.Unread {
		t.Fatalf("unexpected unread states after archive: old=%v new=%v future=%v", rOld.Unread, rNew.Unread, rFut.Unread)
	}
}

func TestScheduleSessionReusePersistence(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Millisecond)
	sc := Schedule{
		ID:            NewID("sc_"),
		Name:          "Daily digest",
		Expr:          "30 20 * * *",
		ProjectID:     "p_1",
		WorkspaceID:   "w_1",
		WorkspaceMode: ScheduleWSExisting,
		SessionMode:   ScheduleSessionReuse,
		Agent:         "antigravity",
		Permission:    SchedulePermReadOnly,
		Prompt:        "Draft report",
		UseMemory:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.AddSchedule(sc); err != nil {
		t.Fatalf("add schedule: %v", err)
	}
	got, err := st.Schedule(sc.ID)
	if err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.SessionMode != ScheduleSessionReuse || got.SessionWorker != "" || got.SessionRuns != 0 {
		t.Fatalf("unexpected initial session fields: %+v", got)
	}

	// SetScheduleSession 独立记录锚定终端与复用计数；随后 UpdateSchedule 不应覆写它们
	if err := st.SetScheduleSession(sc.ID, "t_reuse_1", 2, now.Add(time.Minute)); err != nil {
		t.Fatalf("set session: %v", err)
	}
	sc.Name = "Daily digest v2"
	sc.UpdatedAt = now.Add(2 * time.Minute)
	if err := st.UpdateSchedule(sc); err != nil {
		t.Fatalf("update schedule: %v", err)
	}
	got, _ = st.Schedule(sc.ID)
	if got.Name != "Daily digest v2" || got.SessionWorker != "t_reuse_1" || got.SessionRuns != 2 {
		t.Fatalf("UpdateSchedule clobbered session state: %+v", got)
	}

	// ClearScheduleSessionIfWorker 仅匹配对应 worker 才清理
	if err := st.ClearScheduleSessionIfWorker(sc.ID, "t_other", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("clear mismatch worker: %v", err)
	}
	got, _ = st.Schedule(sc.ID)
	if got.SessionWorker != "t_reuse_1" || got.SessionRuns != 2 {
		t.Fatalf("mismatched ClearScheduleSessionIfWorker should keep state: %+v", got)
	}
	if err := st.ClearScheduleSessionIfWorker(sc.ID, "t_reuse_1", now.Add(4*time.Minute)); err != nil {
		t.Fatalf("clear matching worker: %v", err)
	}
	got, _ = st.Schedule(sc.ID)
	if got.SessionWorker != "" || got.SessionRuns != 0 {
		t.Fatalf("expected cleared session anchor, got %+v", got)
	}
}
