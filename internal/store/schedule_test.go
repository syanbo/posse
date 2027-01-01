package store

import (
	"context"
	"errors"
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
	blocked, err = st.ScheduleWorkspaceBlocked("w_owned")
	if err != nil || blocked {
		t.Fatalf("expected finished workspace unblocked at store level even when unread: blocked=%v err=%v", blocked, err)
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

func TestDeleteEndedTasksPreservesScheduleTasksAndPruneRuns(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Millisecond)
	sc := Schedule{
		ID:            NewID("sc_"),
		Name:          "Prune check",
		Expr:          "* * * * *",
		ProjectID:     "p_1",
		WorkspaceID:   "w_1",
		WorkspaceMode: ScheduleWSExisting,
		SessionMode:   ScheduleSessionReuse,
		Agent:         "claude",
		Permission:    SchedulePermReadOnly,
		Prompt:        "Check",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.AddSchedule(sc); err != nil {
		t.Fatalf("add schedule: %v", err)
	}
	// 普通已结束任务（会被 DeleteEndedTasks 删除）与定时关联任务（必须被保护）
	if err := st.AddTask(Task{ID: "k_plain", Title: "plain", WorkspaceID: "w_1", Worker: "t_plain", Status: TaskDone, CreatedAt: now}); err != nil {
		t.Fatalf("add plain task: %v", err)
	}
	// 1. 最老的已读终态 + 孤儿任务（应被 PruneScheduleRuns 裁剪并连带清理 tasks 行）
	if err := st.AddTask(Task{ID: "k_old_drop", Title: "old", WorkspaceID: "w_1", Worker: "t_gone", Status: TaskDone, CreatedAt: now}); err != nil {
		t.Fatalf("add old task: %v", err)
	}
	if _, err := st.AddScheduleRun(ScheduleRun{
		ID: "sr_old_drop", ScheduleID: sc.ID, TriggerKind: ScheduleTriggerManual,
		ScheduledAt: now.Add(-4 * time.Hour), Status: ScheduleRunSilentOK, TaskID: "k_old_drop",
		Summary: "old", Report: "big report", PrecheckOut: "big precheck", Unread: false, CreatedAt: now.Add(-4 * time.Hour),
	}); err != nil {
		t.Fatalf("add sr_old_drop: %v", err)
	}
	// 2. 较老但关联了 parked 休眠终端的任务（必须被 PruneScheduleRuns 保护）
	if err := st.AddTerminal(Terminal{ID: "t_parked_sched", WorkspaceID: "w_1", Agent: "claude", State: "parked", Pinned: true, CreatedAt: now}); err != nil {
		t.Fatalf("add parked term: %v", err)
	}
	if err := st.AddTask(Task{ID: "k_parked", Title: "parked", WorkspaceID: "w_1", Worker: "t_parked_sched", Status: TaskDone, CreatedAt: now.Add(-3 * time.Hour)}); err != nil {
		t.Fatalf("add parked task: %v", err)
	}
	if _, err := st.AddScheduleRun(ScheduleRun{
		ID: "sr_parked", ScheduleID: sc.ID, TriggerKind: ScheduleTriggerManual,
		ScheduledAt: now.Add(-3 * time.Hour), Status: ScheduleRunSilentOK, TaskID: "k_parked",
		Summary: "parked", Unread: false, CreatedAt: now.Add(-3 * time.Hour),
	}); err != nil {
		t.Fatalf("add sr_parked: %v", err)
	}
	// 3. 较老但未读（必须被保护）
	if _, err := st.AddScheduleRun(ScheduleRun{
		ID: "sr_unread", ScheduleID: sc.ID, TriggerKind: ScheduleTriggerManual,
		ScheduledAt: now.Add(-2 * time.Hour), Status: ScheduleRunNeedsReview,
		Summary: "unread", Unread: true, CreatedAt: now.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("add sr_unread: %v", err)
	}
	// 4. 最新一条（包含大字段，测试 LatestScheduleRunsContext compact 裁剪）
	if err := st.AddTask(Task{ID: "k_latest", Title: "latest", WorkspaceID: "w_1", Worker: "t_latest", Status: TaskDone, CreatedAt: now}); err != nil {
		t.Fatalf("add latest task: %v", err)
	}
	if _, err := st.AddScheduleRun(ScheduleRun{
		ID: "sr_latest", ScheduleID: sc.ID, TriggerKind: ScheduleTriggerManual,
		ScheduledAt: now, Status: ScheduleRunNeedsReview, TaskID: "k_latest",
		Summary: "latest summary", Report: "full report body", PrecheckOut: "precheck output", Unread: false, CreatedAt: now,
	}); err != nil {
		t.Fatalf("add sr_latest: %v", err)
	}

	// DeleteEndedTasks 只删 k_plain，必须保留定时关联的 k_old_drop / k_parked / k_latest
	deleted, err := st.DeleteEndedTasks()
	if err != nil || deleted != 1 {
		t.Fatalf("DeleteEndedTasks = (%d, %v), want (1, nil)", deleted, err)
	}
	if _, err := st.Task("k_plain"); err == nil {
		t.Fatalf("expected k_plain to be deleted")
	}
	for _, keepID := range []string{"k_old_drop", "k_parked", "k_latest"} {
		if _, err := st.Task(keepID); err != nil {
			t.Fatalf("expected schedule task %s to survive DeleteEndedTasks: %v", keepID, err)
		}
	}

	// LatestScheduleRunsContext compact 模式应裁剪 Report 和 PrecheckOut
	compactMap, err := st.LatestScheduleRunsContext(t.Context(), true)
	if err != nil {
		t.Fatalf("LatestScheduleRunsContext compact: %v", err)
	}
	if got := compactMap[sc.ID]; got.ID != "sr_latest" || got.Summary != "latest summary" || got.Report != "" || got.PrecheckOut != "" {
		t.Fatalf("unexpected compact latest run: %+v", got)
	}
	fullMap, err := st.LatestScheduleRunsContext(t.Context(), false)
	if err != nil {
		t.Fatalf("LatestScheduleRunsContext full: %v", err)
	}
	if got := fullMap[sc.ID]; got.Report != "full report body" || got.PrecheckOut != "precheck output" {
		t.Fatalf("unexpected full latest run: %+v", got)
	}

	// 额外插入一条普通非定时任务的已结束 task 及其未读消息（其终端已退出），
	// 验证 PruneScheduleRuns 与 DeleteSchedule 绝不能误删普通 posse task 与收件箱消息。
	if err := st.AddTask(Task{
		ID: "k_regular_done", Coordinator: "t_coord", Worker: "t_regular_exited", WorkspaceID: "w_1",
		Title: "Regular delegated task", Status: TaskDone, CreatedAt: now, EndedAt: &now,
	}); err != nil {
		t.Fatalf("add regular task: %v", err)
	}
	if err := st.AddMessage(Message{
		ID: NewID("m_"), TaskID: "k_regular_done", Kind: "done", Body: "unread result", CreatedAt: now,
	}); err != nil {
		t.Fatalf("add regular task message: %v", err)
	}

	// PruneScheduleRuns(keep=1) 应裁剪 sr_old_drop 并清理孤儿 k_old_drop，保留 sr_parked/sr_unread/sr_latest 及普通 k_regular_done
	pruned, err := st.PruneScheduleRuns(sc.ID, 1)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneScheduleRuns = (%d, %v), want (1, nil)", pruned, err)
	}
	if _, err := st.ScheduleRun("sr_old_drop"); err == nil {
		t.Fatalf("expected sr_old_drop to be pruned")
	}
	if _, err := st.Task("k_old_drop"); err == nil {
		t.Fatalf("expected orphan task k_old_drop to be cleaned up with pruned run")
	}
	if _, err := st.Task("k_regular_done"); err != nil {
		t.Fatalf("PruneScheduleRuns must never delete unrelated regular posse task: %v", err)
	}
	for _, keepRun := range []string{"sr_parked", "sr_unread", "sr_latest"} {
		if _, err := st.ScheduleRun(keepRun); err != nil {
			t.Fatalf("expected run %s to be protected from prune: %v", keepRun, err)
		}
	}

	// DeleteSchedule 级联删除 schedule_runs 后同事务清理无活跃/休眠终端的孤儿 k_latest，同时保留关联 parked 终端的 k_parked 及普通 k_regular_done
	if err := st.DeleteSchedule(sc.ID); err != nil {
		t.Fatalf("DeleteSchedule: %v", err)
	}
	if _, err := st.Task("k_latest"); err == nil {
		t.Fatalf("expected orphan k_latest to be deleted with schedule")
	}
	if _, err := st.Task("k_parked"); err != nil {
		t.Fatalf("expected parked terminal task k_parked to survive DeleteSchedule: %v", err)
	}
	if _, err := st.Task("k_regular_done"); err != nil {
		t.Fatalf("DeleteSchedule must never delete unrelated regular posse task: %v", err)
	}
	if msgs, err := st.Messages("k_regular_done"); err != nil || len(msgs) != 1 {
		t.Fatalf("DeleteSchedule cascaded regular task messages: msgs=%+v err=%v", msgs, err)
	}
}

func TestReorderSchedulesPersistence(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Millisecond)
	mk := func(id, name string, enabled bool, offset time.Duration) {
		if err := st.AddSchedule(Schedule{
			ID: id, Name: name, Enabled: enabled, Expr: "0 9 * * *",
			ProjectID: "p_1", WorkspaceMode: ScheduleWSExisting, Agent: "claude",
			Permission: SchedulePermReadOnly, Prompt: "Check",
			CreatedAt: now.Add(offset), UpdatedAt: now.Add(offset),
		}); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	mk("sc_a", "A", true, 0)
	mk("sc_b", "B", true, time.Minute)
	mk("sc_c", "C", false, 2*time.Minute)

	// 默认按 enabled DESC, created_at DESC 排：sc_b, sc_a, sc_c
	got, err := st.Schedules()
	if err != nil || len(got) != 3 || got[0].ID != "sc_b" || got[1].ID != "sc_a" || got[2].ID != "sc_c" {
		t.Fatalf("unexpected default order: %+v err=%v", got, err)
	}

	// 自定义排序：只传部分 ID 时，未列出的按原序续排在末尾
	if err := st.ReorderSchedules([]string{"sc_c", "sc_a"}); err != nil {
		t.Fatalf("ReorderSchedules: %v", err)
	}
	got, _ = st.Schedules()
	if got[0].ID != "sc_c" || got[1].ID != "sc_a" || got[2].ID != "sc_b" {
		t.Fatalf("unexpected custom order: %s, %s, %s", got[0].ID, got[1].ID, got[2].ID)
	}

	// UpdateSchedule 不能清零 sort_order
	scC := got[0]
	scC.Name = "C renamed"
	if err := st.UpdateSchedule(scC); err != nil {
		t.Fatalf("UpdateSchedule: %v", err)
	}
	got, _ = st.Schedules()
	if got[0].ID != "sc_c" || got[0].SortOrder != 1 {
		t.Fatalf("UpdateSchedule clobbered sort_order: %+v", got[0])
	}

	// 新增未排序的任务（sort_order=0）排在已自定义排序的任务之后
	mk("sc_d", "D", true, 3*time.Minute)
	got, _ = st.Schedules()
	if len(got) != 4 || got[0].ID != "sc_c" || got[1].ID != "sc_a" || got[2].ID != "sc_b" || got[3].ID != "sc_d" {
		t.Fatalf("new unsorted schedule broke custom order: %s, %s, %s, %s", got[0].ID, got[1].ID, got[2].ID, got[3].ID)
	}
}

func TestDetachWorkerTerminalAndBindScheduleReuseTaskAtomicContract(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Millisecond)
	sc := Schedule{
		ID:            NewID("sc_"),
		Name:          "Weekly postmortem",
		Expr:          "0 18 * * 5",
		ProjectID:     "p_1",
		WorkspaceID:   "w_1",
		WorkspaceMode: ScheduleWSExisting,
		SessionMode:   ScheduleSessionReuse,
		Agent:         "antigravity",
		Permission:    SchedulePermReadOnly,
		Prompt:        "Scan commits",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := st.AddSchedule(sc); err != nil {
		t.Fatal(err)
	}
	workerID := "t_sched_1"
	if err := st.AddTerminal(Terminal{
		ID:          workerID,
		WorkspaceID: "w_1",
		Agent:       "antigravity",
		BotID:       "b_readonly",
		Permission:  "readonly",
		State:       "running",
		CreatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetScheduleSession(sc.ID, workerID, 1, now); err != nil {
		t.Fatal(err)
	}

	// 1. 先执行 BindScheduleReuseTask：绑定成功后 ActiveBusyWorkersContext 必须包含该 worker，
	//    且 DetachWorkerTerminal 必须返回 ErrWorkerBusy 并保持 session_worker 与 permission 不变。
	run1 := ScheduleRun{
		ID:          NewID("sr_"),
		ScheduleID:  sc.ID,
		TriggerKind: ScheduleTriggerCron,
		ScheduledAt: now.Add(time.Minute),
		Status:      ScheduleRunPrechecking,
		CreatedAt:   now.Add(time.Minute),
	}
	if _, err := st.AddScheduleRun(run1); err != nil {
		t.Fatal(err)
	}
	tk1 := Task{
		ID:          NewID("k_"),
		Title:       "[Schedule] round 2",
		WorkspaceID: "w_1",
		Worker:      workerID,
		Agent:       "antigravity",
		Permission:  SchedulePermReadOnly,
		Status:      TaskRunning,
		CreatedAt:   now.Add(time.Minute),
	}
	bound, stillPre, err := st.BindScheduleReuseTask(sc.ID, run1.ID, workerID, tk1, "w_1", nil, "", 2, now.Add(time.Minute))
	if err != nil || !bound || !stillPre {
		t.Fatalf("BindScheduleReuseTask = (%v, %v, %v), want (true, true, nil)", bound, stillPre, err)
	}
	busy, err := st.ActiveBusyWorkersContext(context.Background())
	if err != nil || !busy[workerID] {
		t.Fatalf("ActiveBusyWorkersContext = (%v, %v), want %s busy", busy, err, workerID)
	}
	if err := st.DetachWorkerTerminal(workerID, "ask"); !errors.Is(err, ErrWorkerBusy) {
		t.Fatalf("DetachWorkerTerminal while active = %v, want ErrWorkerBusy", err)
	}
	scMid, _ := st.Schedule(sc.ID)
	if scMid.SessionWorker != workerID || scMid.SessionRuns != 2 {
		t.Fatalf("failed detach mutated schedule anchor: %+v", scMid)
	}

	// 2. 轮次结束后脱离成功；随后同一 schedule 的下一轮调用 BindScheduleReuseTask 必须返回 bound=false（无缝降级新建只读会话），
	//    且不能插入复用任务或篡改已脱离终端。
	endAt := now.Add(2 * time.Minute)
	if _, err := st.FinishTask(tk1.ID, TaskDone, "ok", "", endAt); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.FinishScheduleRunCAS(run1.ID, []string{ScheduleRunRunning}, ScheduleRun{
		Status:  ScheduleRunNeedsReview,
		EndedAt: &endAt,
	}); err != nil || !ok {
		t.Fatalf("FinishScheduleRunCAS = (%v, %v)", ok, err)
	}
	busy, err = st.ActiveBusyWorkersContext(context.Background())
	if err != nil || busy[workerID] {
		t.Fatalf("ActiveBusyWorkersContext after finish = (%v, %v), want idle", busy, err)
	}
	if err := st.DetachWorkerTerminal(workerID, "ask"); err != nil {
		t.Fatalf("DetachWorkerTerminal after finish failed: %v", err)
	}
	scAfter, _ := st.Schedule(sc.ID)
	if scAfter.SessionWorker != "" || scAfter.SessionRuns != 0 {
		t.Fatalf("expected cleared schedule anchor after detach, got %+v", scAfter)
	}

	run2 := ScheduleRun{
		ID:          NewID("sr_"),
		ScheduleID:  sc.ID,
		TriggerKind: ScheduleTriggerCron,
		ScheduledAt: now.Add(3 * time.Minute),
		Status:      ScheduleRunPrechecking,
		CreatedAt:   now.Add(3 * time.Minute),
	}
	if _, err := st.AddScheduleRun(run2); err != nil {
		t.Fatal(err)
	}
	tk2 := Task{
		ID:          NewID("k_"),
		Title:       "[Schedule] round 3",
		WorkspaceID: "w_1",
		Worker:      workerID,
		Agent:       "antigravity",
		Permission:  SchedulePermReadOnly,
		Status:      TaskRunning,
		CreatedAt:   now.Add(3 * time.Minute),
	}
	bound, stillPre, err = st.BindScheduleReuseTask(sc.ID, run2.ID, workerID, tk2, "w_1", nil, "", 3, now.Add(3*time.Minute))
	if err != nil || bound || !stillPre {
		t.Fatalf("BindScheduleReuseTask after detach = (%v, %v, %v), want (false, true, nil)", bound, stillPre, err)
	}
	if _, err := st.Task(tk2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected reuse bind must not insert task, got err=%v", err)
	}
	r2After, _ := st.ScheduleRun(run2.ID)
	if r2After.Status != ScheduleRunPrechecking {
		t.Fatalf("rejected reuse bind must leave run in prechecking, got %q", r2After.Status)
	}

	// 3. 讨论任务绑定终端必须返回 ErrWorkerManaged
	discWorker := "t_disc_1"
	if err := st.AddTerminal(Terminal{
		ID:          discWorker,
		WorkspaceID: "w_1",
		Agent:       "claude",
		Permission:  "readonly",
		State:       "running",
		CreatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddTask(Task{
		ID:           NewID("k_"),
		Title:        "disc task",
		WorkspaceID:  "w_1",
		Worker:       discWorker,
		DiscussionID: "d_1",
		Agent:        "claude",
		Status:       TaskDone,
		CreatedAt:    now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.DetachWorkerTerminal(discWorker, "ask"); !errors.Is(err, ErrWorkerManaged) {
		t.Fatalf("DetachWorkerTerminal on discussion task worker = %v, want ErrWorkerManaged", err)
	}
}
