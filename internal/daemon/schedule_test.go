package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/term"
)

func newSchedDaemon(t *testing.T, clock *time.Time) (*Daemon, store.Workspace, *[]string, *[][]string) {
	t.Helper()
	d, w := newTestDaemon(t)
	var mu sync.Mutex
	var launchedPrompts []string
	var launchedEnvs [][]string
	if clock != nil {
		d.sched.now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return *clock
		}
	}
	d.sched.launch = func(ws store.Workspace, sc store.Schedule, run store.ScheduleRun, prompt string, env ...string) (*session, error) {
		mu.Lock()
		launchedPrompts = append(launchedPrompts, prompt)
		launchedEnvs = append(launchedEnvs, slices.Clone(env))
		mu.Unlock()
		s, err := d.launchTerminalLocked(ws, []string{"/bin/cat"}, sc.Agent, 100, 20, store.Terminal{}, env...)
		if err == nil {
			d.setAgent(s, term.AgentState{Status: agent.StatusWorking})
		}
		return s, err
	}
	return d, w, &launchedPrompts, &launchedEnvs
}

func waitScheduleRuns(t *testing.T, d *Daemon, schedID string, cond func([]store.ScheduleRun) bool) []store.ScheduleRun {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d.schedTick(context.Background())
		runs, err := d.store.ScheduleRuns(schedID, 30)
		if err == nil && cond(runs) {
			return runs
		}
		time.Sleep(25 * time.Millisecond)
	}
	runs, _ := d.store.ScheduleRuns(schedID, 30)
	t.Fatalf("timed out waiting schedule runs for %s; latest=%+v", schedID, runs)
	return nil
}

func TestSchedulePrecheckManualReadOnlyAndMemoryWrite(t *testing.T) {
	cur := time.Date(2026, 12, 4, 8, 59, 0, 0, time.UTC)
	d, w, prompts, envs := newSchedDaemon(t, &cur)

	// P0-1：Grok 不支持硬只读，创建必须拒绝
	if _, err := callErr(d.scheduleCreate, map[string]any{
		"name":       "Bad grok ro",
		"expr":       "0 9 * * *",
		"workspace":  w.ID,
		"agent":      "grok",
		"permission": store.SchedulePermReadOnly,
		"prompt":     "Check",
	}); err == nil {
		t.Fatalf("expected grok readonly creation to be rejected")
	}

	// P2-3：永不触发的 2 月 31 日必须拒绝
	if _, err := callErr(d.scheduleCreate, map[string]any{
		"name":      "Feb 31",
		"expr":      "0 9 31 2 *",
		"workspace": w.ID,
		"agent":     "claude",
		"prompt":    "Never",
	}); err == nil {
		t.Fatalf("expected impossible cron Feb 31 to be rejected")
	}

	// P0-3：半小时偏移时区 Asia/Kolkata 必须瞬时返回合法 next_run_at，绝不卡死
	kolkata := call(t, d.scheduleCreate, map[string]any{
		"name":          "Kolkata check",
		"enabled":       true,
		"expr":          "0 9 * * *",
		"timezone":      "Asia/Kolkata",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"prompt":        "Check",
	}).(scheduleInfo)
	if kolkata.NextRunAt == nil {
		t.Fatalf("expected non-nil NextRunAt for Asia/Kolkata")
	}
	call(t, d.scheduleUpdate, map[string]any{"id": kolkata.ID, "enabled": false})

	// 默认创建为暂停态（Enabled=false）
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "PR check",
		"expr":          "0 9 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"precheckCmd":   "exit 1",
		"prompt":        "Check PRs",
	}).(scheduleInfo)
	if info.Enabled {
		t.Fatalf("expected new schedule paused by default")
	}

	// 启用并推进时钟到 09:00：Precheck 返回 1 应直接记 skipped_precheck 且零启动
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "enabled": true})
	cur = time.Date(2026, 12, 4, 9, 0, 5, 0, time.UTC)
	runs := waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunSkippedPrecheck
	})
	if runs[0].Unread || len(*prompts) != 0 {
		t.Fatalf("precheck skip should not mark unread or launch agent: run=%+v launched=%d", runs[0], len(*prompts))
	}

	// 手动试跑绕过 Precheck，且必须注入 POSSE_READONLY=1 与 memory.md 提示
	call(t, d.scheduleRun, map[string]any{"id": info.ID, "test": true})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) >= 2 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "memory.md") {
		t.Fatalf("expected manual run to inject memory.md, prompts=%v", *prompts)
	}
	if !slices.Contains((*envs)[0], "POSSE_READONLY=1") {
		t.Fatalf("readonly schedule worker missing POSSE_READONLY=1: %v", (*envs)[0])
	}

	// P1-8：存在活跃 run 时拒绝删除
	if _, err := callErr(d.scheduleDelete, map[string]any{"id": info.ID}); err == nil {
		t.Fatalf("expected delete with active run to be rejected")
	}

	// P1-13：restoreLaunchOptions 必须保留调度 worker 的只读权限和 POSSE_READONLY=1
	taskID := runs[0].TaskID
	task, err := d.store.Task(taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	lm, renv := d.restoreLaunchOptions(store.Terminal{ID: task.Worker, Agent: "claude"}, w)
	if lm.Permission != agent.PermissionReadOnly || !slices.Contains(renv, "POSSE_READONLY=1") {
		t.Fatalf("restoreLaunchOptions lost schedule readonly constraint: model=%+v env=%v", lm, renv)
	}

	// P1-14：硬只读模式下通过窄接口 schedule.memoryWrite 更新自己的 memory.md
	call(t, d.scheduleMemoryWrite, map[string]any{"caller": task.Worker, "body": "handled #42"})
	detail := call(t, d.scheduleShow, map[string]any{"id": info.ID}).(scheduleDetail)
	if detail.Memory != "handled #42" {
		t.Fatalf("expected memory updated via narrow RPC, got %q", detail.Memory)
	}

	// 汇报 NO_REPORT / silent=true -> silent_ok 且不标未读
	call(t, d.taskDone, map[string]any{"task": taskID, "caller": task.Worker, "summary": "NO_REPORT: clean", "silent": true})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return rs[0].Status == store.ScheduleRunSilentOK
	})
	if runs[0].Unread {
		t.Fatalf("silent_ok must not be unread")
	}
}

func TestScheduleSleepGraceLongOfflineAndTimeout(t *testing.T) {
	cur := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	// P1-3：分钟级任务离线 6 小时（360+ 槽 > 256 截断），30m 宽限窗内仍必须精准补跑最近一次
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "Minutely sweep",
		"enabled":       true,
		"expr":          "* * * * *",
		"timezone":      "UTC",
		"graceMinutes":  30,
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "codex",
		"prompt":        "Sweep",
	}).(scheduleInfo)

	// 交接期间 waitLock=true 时不得触发
	d.sched.waitLock.Store(true)
	cur = time.Date(2026, 12, 4, 6, 0, 10, 0, time.UTC)
	d.schedTick(context.Background())
	if rs, _ := d.store.ScheduleRuns(info.ID, 10); len(rs) != 0 {
		t.Fatalf("waitLock=true must block scheduling, got %+v", rs)
	}

	// 解锁唤醒：既有超窗 missed，也能精准拿到宽限窗内的最新槽（06:00）
	d.sched.waitLock.Store(false)
	runs := waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		hasRunning, hasMissed := false, false
		for _, r := range rs {
			if r.Status == store.ScheduleRunRunning {
				hasRunning = true
			}
			if r.Status == store.ScheduleRunMissed {
				hasMissed = true
			}
		}
		return hasRunning && hasMissed
	})

	// P1-5：模拟超时强停（CAS 唯一终态），且停掉后不应被覆盖回 failed
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "timeoutSec": 60})
	cur = cur.Add(2 * time.Minute)
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		for _, r := range rs {
			if r.Status == store.ScheduleRunTimedOut {
				return true
			}
		}
		return false
	})
	var timedOut *store.ScheduleRun
	for i := range runs {
		if runs[i].Status == store.ScheduleRunTimedOut {
			timedOut = &runs[i]
			break
		}
	}
	if timedOut == nil || !timedOut.Unread {
		t.Fatalf("expected timed_out run marked unread, got %+v", runs)
	}
	call(t, d.scheduleMarkRead, map[string]any{"runId": timedOut.ID})
	got, _ := d.store.ScheduleRun(timedOut.ID)
	if got.Unread {
		t.Fatalf("expected unread cleared after schedule.markRead")
	}
}

func TestSchedulePruneNeverDeletesUnownedWorktree(t *testing.T) {
	cur := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	// 模拟一个用户自己建好的 worktree 记录，先被 existing 模式复用（OwnedWorkspace=false）
	userWT := store.Workspace{
		ID:        store.NewID("w_"),
		ProjectID: w.ProjectID,
		Name:      "user-feature",
		Path:      w.Path,
		Kind:      "worktree",
		Branch:    "feat/user-work",
		CreatedAt: cur,
	}
	if err := d.store.AddWorkspace(userWT); err != nil {
		t.Fatalf("add user worktree: %v", err)
	}
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "Keep user wt safe",
		"expr":          "0 9 * * *",
		"workspace":     userWT.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"keepWorktrees": 1,
		"agent":         "codex",
		"prompt":        "Audit",
	}).(scheduleInfo)

	// 写入一条历史上复用过用户 worktree（OwnedWorkspace=false）的已完成已读记录
	ended := cur.Add(time.Minute)
	_, err := d.store.AddScheduleRun(store.ScheduleRun{
		ID:             store.NewID("sr_"),
		ScheduleID:     info.ID,
		TriggerKind:    store.ScheduleTriggerManual,
		ScheduledAt:    cur,
		StartedAt:      &cur,
		EndedAt:        &ended,
		Status:         store.ScheduleRunSilentOK,
		WorkspaceID:    userWT.ID,
		OwnedWorkspace: false,
		Unread:         false,
		CreatedAt:      cur,
	})
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}

	// 切回 new-per-run 并执行清理，用户原有 worktree 绝不能被删
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "workspaceMode": store.ScheduleWSNewPerRun, "keepWorktrees": 1})
	sc, _ := d.store.Schedule(info.ID)
	d.pruneScheduleWorktrees(sc)
	if _, err := d.store.Workspace(userWT.ID); err != nil {
		t.Fatalf("pruneScheduleWorktrees deleted unowned user worktree: %v", err)
	}
}

func TestScheduleDesktopMethodsRegistered(t *testing.T) {
	for _, m := range []string{"schedule.list", "schedule.show", "schedule.runs", "schedule.larkTargets"} {
		w, ok := rpc.DesktopMethod(m)
		if !ok || w {
			t.Errorf("%s should be read-only desktop method, got write=%v ok=%v", m, w, ok)
		}
	}
	for _, m := range []string{"schedule.create", "schedule.update", "schedule.delete", "schedule.run", "schedule.markRead"} {
		w, ok := rpc.DesktopMethod(m)
		if !ok || !w {
			t.Errorf("%s should be writable desktop method, got write=%v ok=%v", m, w, ok)
		}
	}
}
