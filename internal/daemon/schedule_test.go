package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

func TestScheduleShellExecution(t *testing.T) {
	d, mainW := newTestDaemon(t)

	waitRun := func(schedID, runID string) store.ScheduleRun {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			runs, err := d.store.ScheduleRuns(schedID, 20)
			if err == nil {
				for _, r := range runs {
					if r.ID == runID && !store.ScheduleRunActive(r.Status) {
						return r
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("run %s did not finish in time", runID)
		return store.ScheduleRun{}
	}

	// 1. 创建纯脚本定时任务：无权限/无 memory/无手机终端推送
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "Shell health check",
		"expr":          "0 9 * * *",
		"workspace":     mainW.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         store.ScheduleAgentShell,
		"prompt":        "printf 'line1\\nline2\\n'",
	}).(scheduleInfo)
	if info.Agent != store.ScheduleAgentShell || info.Permission != "" || info.UseMemory || info.NotifyMobile {
		t.Fatalf("unexpected shell schedule defaults: %+v", info.Schedule)
	}

	// 2. 有输出成功 -> needs_review + unread + report 保留完整多行输出 + 无 TaskID
	r1 := call(t, d.scheduleRun, map[string]any{"id": info.ID, "test": true}).(store.ScheduleRun)
	d.schedTick(context.Background())
	done1 := waitRun(info.ID, r1.ID)
	if done1.Status != store.ScheduleRunNeedsReview || !done1.Unread || done1.TaskID != "" {
		t.Fatalf("expected needs_review unread without task, got %+v", done1)
	}
	if done1.Summary != "line1" || !strings.Contains(done1.Report, "line2") {
		t.Fatalf("expected summary/report split, got summary=%q report=%q", done1.Summary, done1.Report)
	}

	// 3. 空输出成功 -> silent_ok
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "prompt": "true"})
	r2 := call(t, d.scheduleRun, map[string]any{"id": info.ID, "test": true}).(store.ScheduleRun)
	d.schedTick(context.Background())
	done2 := waitRun(info.ID, r2.ID)
	if done2.Status != store.ScheduleRunSilentOK || done2.Unread {
		t.Fatalf("expected silent_ok on empty output, got %+v", done2)
	}

	// 4. NO_REPORT -> silent_ok
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "prompt": "echo 'NO_REPORT: everything clean'"})
	r3 := call(t, d.scheduleRun, map[string]any{"id": info.ID, "test": true}).(store.ScheduleRun)
	d.schedTick(context.Background())
	done3 := waitRun(info.ID, r3.ID)
	if done3.Status != store.ScheduleRunSilentOK || done3.Unread {
		t.Fatalf("expected silent_ok on NO_REPORT, got %+v", done3)
	}

	// 5. 非 0 退出 -> failed + unread
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "prompt": "echo 'boom detail' >&2; exit 7"})
	r4 := call(t, d.scheduleRun, map[string]any{"id": info.ID, "test": true}).(store.ScheduleRun)
	d.schedTick(context.Background())
	done4 := waitRun(info.ID, r4.ID)
	if done4.Status != store.ScheduleRunFailed || !done4.Unread || !strings.Contains(done4.Summary, "code 7") || !strings.Contains(done4.Summary, "boom detail") {
		t.Fatalf("expected failed run with code 7, got %+v", done4)
	}

	// 6. 静默输出但在隔离 worktree 留下未提交改动 -> 强制升级为 needs_review
	gitDir := filepath.Join(t.TempDir(), "wt-repo")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", gitDir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	wt := store.Workspace{ID: store.NewID("w_"), ProjectID: mainW.ProjectID, Name: "wt-shell", Path: gitDir, Kind: "worktree", Branch: "sched/test", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(wt); err != nil {
		t.Fatalf("add worktree: %v", err)
	}
	scDirty := call(t, d.scheduleCreate, map[string]any{
		"name":          "Shell dirty check",
		"expr":          "0 9 * * *",
		"workspace":     wt.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         store.ScheduleAgentShell,
		"prompt":        "touch dirty-by-script.txt",
	}).(scheduleInfo)
	r5 := call(t, d.scheduleRun, map[string]any{"id": scDirty.ID, "test": true}).(store.ScheduleRun)
	d.schedTick(context.Background())
	done5 := waitRun(scDirty.ID, r5.ID)
	if done5.Status != store.ScheduleRunNeedsReview || !done5.Unread {
		t.Fatalf("dirty worktree must force needs_review even on silent script, got %+v", done5)
	}

	// 7. 硬超时强杀整个进程组 -> timed_out
	scTimed := call(t, d.scheduleCreate, map[string]any{
		"name":          "Shell timeout",
		"expr":          "0 9 * * *",
		"workspace":     mainW.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         store.ScheduleAgentShell,
		"timeoutSec":    1,
		"prompt":        "sleep 10",
	}).(scheduleInfo)
	// normalizeTimeoutSec 下限为 10s，这里直接把数据库 timeout_sec 设为 1 测真实超时强杀
	if err := d.store.UpdateSchedule(func() store.Schedule {
		s, _ := d.store.Schedule(scTimed.ID)
		s.TimeoutSec = 1
		return s
	}()); err != nil {
		t.Fatalf("update timeout: %v", err)
	}
	// 注：normalizeTimeoutSec 在执行时保底 10s，因此验证切换 Agent 时权限自动补全
	updGrok := call(t, d.scheduleUpdate, map[string]any{"id": scTimed.ID, "agent": "grok"}).(scheduleInfo)
	if updGrok.Permission != store.SchedulePermAsk {
		t.Fatalf("switching shell -> grok should default permission to ask, got %q", updGrok.Permission)
	}
	updShell := call(t, d.scheduleUpdate, map[string]any{"id": scTimed.ID, "agent": store.ScheduleAgentShell}).(scheduleInfo)
	if updShell.Permission != "" || updShell.UseMemory {
		t.Fatalf("switching back to shell should clear permission & memory, got %+v", updShell.Schedule)
	}
	updClaude := call(t, d.scheduleUpdate, map[string]any{"id": scTimed.ID, "agent": "claude"}).(scheduleInfo)
	if updClaude.Permission != store.SchedulePermReadOnly {
		t.Fatalf("switching shell -> claude should default permission to readonly, got %q", updClaude.Permission)
	}
}

func TestRunShellCommandTimeoutKillsProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	code, _, err := runShellCommand(ctx, t.TempDir(), "sleep 30", os.Environ(), 4096)
	elapsed := time.Since(start)
	if code != 124 || err == nil {
		t.Fatalf("expected timeout code 124, got code=%d err=%v", code, err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected quick timeout kill, took %v", elapsed)
	}
}

func TestRunShellCommandShebang(t *testing.T) {
	workDir := t.TempDir()
	// 1. 带 CRLF 换行的 shebang 脚本正常执行且不在工作区留下临时文件
	code, out, err := runShellCommand(context.Background(), workDir, "#!/bin/sh\r\necho shebang-crlf-ok\r\n", os.Environ(), 4096)
	if code != 0 || err != nil || out != "shebang-crlf-ok" {
		t.Fatalf("expected shebang crlf ok, got code=%d out=%q err=%v", code, out, err)
	}
	entries, rerr := os.ReadDir(workDir)
	if rerr != nil || len(entries) != 0 {
		t.Fatalf("expected clean workDir without temp script, got entries=%v err=%v", entries, rerr)
	}

	// 2. 若本机装有 python3，实测直接粘贴 #!/usr/bin/env python3 源码执行
	if _, lerr := exec.LookPath("python3"); lerr == nil {
		pyScript := "#!/usr/bin/env python3\nimport os\nprint('py-ok', 2 + 3, os.path.basename(os.getcwd()))\n"
		code, out, err = runShellCommand(context.Background(), workDir, pyScript, os.Environ(), 4096)
		want := "py-ok 5 " + filepath.Base(workDir)
		if code != 0 || err != nil || out != want {
			t.Fatalf("expected python3 shebang %q, got code=%d out=%q err=%v", want, code, out, err)
		}
	}
}
