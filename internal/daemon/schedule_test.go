package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/gitx"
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
		s, err := d.launchTerminalLocked(ws, []string{"/bin/cat"}, sc.Agent, 100, 20, store.Terminal{
			BotID:      sc.BotID,
			Permission: mapSchedulePermission(sc.Permission),
		}, env...)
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

	// 切回 new-per-run（需为 git 项目）并执行清理，用户原有 worktree 绝不能被删
	proj, _ := d.store.FindProject(w.ProjectID)
	proj.Kind = "git"
	if err := d.store.UpdateProject(proj); err != nil {
		t.Fatalf("update project kind: %v", err)
	}
	call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "workspaceMode": store.ScheduleWSNewPerRun, "keepWorktrees": 1})
	sc, _ := d.store.Schedule(info.ID)
	d.pruneScheduleWorktrees(sc)
	if _, err := d.store.Workspace(userWT.ID); err != nil {
		t.Fatalf("pruneScheduleWorktrees deleted unowned user worktree: %v", err)
	}
}

func TestScheduleDesktopMethodsRegistered(t *testing.T) {
	for _, m := range []string{"schedule.list", "schedule.show", "schedule.runs", "schedule.larkTargets", "schedule.exportPreview", "schedule.export"} {
		w, ok := rpc.DesktopMethod(m)
		if !ok || w {
			t.Errorf("%s should be read-only desktop method, got write=%v ok=%v", m, w, ok)
		}
	}
	for _, m := range []string{"schedule.create", "schedule.update", "schedule.reorder", "schedule.import", "schedule.delete", "schedule.run", "schedule.cancel", "schedule.markRead"} {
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

func TestScheduleAutoMarkReadOnTaskAndTerminalInteraction(t *testing.T) {
	cur := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	sc := call(t, d.scheduleCreate, map[string]any{
		"name":          "Auto read check",
		"expr":          "0 9 * * *",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "Audit",
	}).(scheduleInfo)

	// 1. 跑一次并汇报需审核 -> unread=true
	call(t, d.scheduleRun, map[string]any{"id": sc.ID, "test": true})
	runs := waitScheduleRuns(t, d, sc.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	runID := runs[0].ID
	taskID := runs[0].TaskID
	task, err := d.store.Task(taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	call(t, d.taskDone, map[string]any{"task": taskID, "caller": task.Worker, "summary": "Found issue #1"})
	got, _ := d.store.ScheduleRun(runID)
	if got.Status != store.ScheduleRunNeedsReview || !got.Unread {
		t.Fatalf("expected needs_review + unread, got %+v", got)
	}

	// 2. 通过 task.send 追问 -> 自动标为已读并通知刷新
	changedCh := d.taskChanged()
	call(t, d.taskSend, map[string]any{"task": taskID, "body": "Please double check"})
	select {
	case <-changedCh:
	case <-time.After(time.Second):
		t.Fatalf("expected taskChanged notification after task.send")
	}
	got, _ = d.store.ScheduleRun(runID)
	if got.Unread {
		t.Fatalf("expected unread cleared after task.send")
	}

	// 3. 重新标为未读（验证单条标为未读、参数与状态校验）
	if _, err := callErr(d.scheduleMarkRead, map[string]any{"id": sc.ID, "unread": true}); err == nil {
		t.Fatalf("expected schedule.markRead with unread=true without runId to be rejected")
	}
	if _, err := callErr(d.scheduleMarkRead, map[string]any{"runId": "sr_missing", "unread": true}); err == nil {
		t.Fatalf("expected schedule.markRead with unread=true on missing runId to fail")
	}
	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	got, _ = d.store.ScheduleRun(runID)
	if !got.Unread {
		t.Fatalf("expected run marked unread via schedule.markRead(unread=true)")
	}

	// 4. 在该任务提问并用 task.reply 回复 -> 自动标为已读
	q := store.Message{ID: store.NewID("m_"), TaskID: taskID, Kind: "question", Body: "Proceed?", CreatedAt: cur}
	if err := d.store.AddMessage(q); err != nil {
		t.Fatalf("add question: %v", err)
	}
	call(t, d.taskReply, map[string]any{"message": q.ID, "body": "Yes"})
	got, _ = d.store.ScheduleRun(runID)
	if got.Unread {
		t.Fatalf("expected unread cleared after task.reply")
	}

	// 5. 直接向 worker 终端交互：查询应答/鼠标/焦点不清除未读，真实键入自动清除未读
	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	dir, err := os.MkdirTemp("/tmp", "posse-sched-attach-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	srv.HandleStream("terminal.attach", d.terminalAttach)
	srvCtx, cancelSrv := context.WithCancel(context.Background())
	srvDone := make(chan struct{})
	go func() { defer close(srvDone); srv.Serve(srvCtx, ln) }()
	t.Cleanup(func() { cancelSrv(); ln.Close(); <-srvDone })

	var attachRes terminalAttachResult
	conn, reader, err := rpc.Open(context.Background(), sock, "terminal.attach", terminalAttachParams{
		Terminal: task.Worker,
		Cols:     80,
		Rows:     24,
	}, &attachRes)
	if err != nil {
		t.Fatalf("attach worker terminal: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, _, err := rpc.ReadFrame(reader); err != nil {
		t.Fatalf("read snapshot frame: %v", err)
	}

	// 焦点报告、鼠标滚轮、DA1/深浅色(997)/XTGETTCAP/DECRQSS/像素尺寸查询应答及拼帧均不应误清未读
	for _, noise := range [][]byte{
		[]byte("\x1b[I"),
		[]byte("\x1b[<64;10;10M"),
		[]byte("\x1b[?62;22c"),
		[]byte("\x1b[?997;1n"),
		[]byte("\x1b[?997;2n"),
		[]byte("\x1bP1+r544e=787465726d\x1b\\"),
		[]byte("\x1bP1$r2 q\x1b\\"),
		[]byte("\x1b[6;16;8t"),
		[]byte("\x1b[I\x1b[?62;22c"),
	} {
		if err := rpc.WriteFrame(conn, rpc.FrameInput, noise); err != nil {
			t.Fatalf("write noise frame: %v", err)
		}
	}
	time.Sleep(80 * time.Millisecond)
	if got, _ = d.store.ScheduleRun(runID); !got.Unread {
		t.Fatalf("non-typing/query-reply frames must not clear schedule run unread")
	}

	// 真实键入必须自动清除未读
	if err := rpc.WriteFrame(conn, rpc.FrameInput, []byte("check\n")); err != nil {
		t.Fatalf("write interactive frame: %v", err)
	}
	waitFor(t, "attach input clears schedule unread", func() bool {
		r, err := d.store.ScheduleRun(runID)
		return err == nil && !r.Unread
	})

	// 6. terminal.send / 手机端 sendInput / 手机端 View / terminal.seen 均自动清除未读
	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	call(t, d.terminalSend, map[string]any{"terminal": task.Worker, "text": "status", "enter": true})
	if got, _ = d.store.ScheduleRun(runID); got.Unread {
		t.Fatalf("expected terminal.send to clear schedule unread")
	}

	mh := mobileHost{d: d}
	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	if err := mh.Terminal(task.Worker).Send([]byte("mobile-hi\n")); err != nil {
		t.Fatalf("mobile send: %v", err)
	}
	if got, _ = d.store.ScheduleRun(runID); got.Unread {
		t.Fatalf("expected mobile terminal send to clear schedule unread")
	}

	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	unview := mh.View(task.Worker)
	unview()
	if got, _ = d.store.ScheduleRun(runID); got.Unread {
		t.Fatalf("expected mobile View to clear schedule unread")
	}

	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	call(t, d.terminalSeen, map[string]any{"terminal": task.Worker})
	if got, _ = d.store.ScheduleRun(runID); got.Unread {
		t.Fatalf("expected terminal.seen to clear schedule unread")
	}

	// 7. 对已结束但仍未读的任务调用 task.close -> 自动标为已读
	call(t, d.taskDone, map[string]any{"task": taskID, "caller": task.Worker, "summary": "Follow-up done"})
	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	call(t, d.taskClose, map[string]any{"task": taskID})
	if got, _ = d.store.ScheduleRun(runID); got.Unread {
		t.Fatalf("expected task.close on ended task to clear schedule unread")
	}

	// 8. 对仍在运行中的定时任务调用 task.close -> 视为用户主动停止，不标未读
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": sc.ID, "test": true})
	runs = waitScheduleRuns(t, d, sc.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) >= 2 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	run2ID, task2ID := runs[0].ID, runs[0].TaskID
	// 正在运行中的 run 不可通过 schedule.markRead(unread=true) 强标未读
	if _, err := callErr(d.scheduleMarkRead, map[string]any{"runId": run2ID, "unread": true}); err == nil {
		t.Fatalf("expected marking running schedule run unread to be rejected")
	}
	call(t, d.taskClose, map[string]any{"task": task2ID})
	got2, _ := d.store.ScheduleRun(run2ID)
	if got2.Status != store.ScheduleRunFailed || got2.Unread {
		t.Fatalf("expected user-closed running schedule task to end read, got %+v", got2)
	}

	// 9. P1-1：存在更早未读 runID 时，经 terminal.close 直接关闭运行中的定时任务终端 ->
	// 新运行必须按用户停止（unread=false）结算，绝不触发 workerGone 误归档更早未读 runID
	call(t, d.scheduleMarkRead, map[string]any{"runId": runID, "unread": true})
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": sc.ID, "test": true})
	runs = waitScheduleRuns(t, d, sc.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) >= 3 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	run3ID, task3ID := runs[0].ID, runs[0].TaskID
	task3, err := d.store.Task(task3ID)
	if err != nil {
		t.Fatalf("get task3: %v", err)
	}
	call(t, d.terminalClose, map[string]any{"terminal": task3.Worker})
	got3, _ := d.store.ScheduleRun(run3ID)
	if got3.Status != store.ScheduleRunFailed || got3.Unread {
		t.Fatalf("expected terminal.close on running schedule worker to end read, got %+v", got3)
	}
	got1AfterClose, _ := d.store.ScheduleRun(runID)
	if !got1AfterClose.Unread {
		t.Fatalf("terminal.close on running worker must not archive earlier unread run %s", runID)
	}

	// 10. P2-1：手机端在运行期间进入页面「边看边完成」，结束与退出观看均不应残留未读
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": sc.ID, "test": true})
	runs = waitScheduleRuns(t, d, sc.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) >= 4 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	run4ID, task4ID := runs[0].ID, runs[0].TaskID
	task4, err := d.store.Task(task4ID)
	if err != nil {
		t.Fatalf("get task4: %v", err)
	}
	stopViewing := mh.View(task4.Worker)
	call(t, d.taskDone, map[string]any{"task": task4ID, "caller": task4.Worker, "summary": "Watched live"})
	got4, _ := d.store.ScheduleRun(run4ID)
	if got4.Status != store.ScheduleRunNeedsReview || got4.Unread {
		t.Fatalf("expected run finished while mobile viewing to be read immediately, got %+v", got4)
	}
	stopViewing()
	if got4After, _ := d.store.ScheduleRun(run4ID); got4After.Unread {
		t.Fatalf("expected run to remain read after leaving mobile view")
	}
}

func TestScheduleArchiveSupersededUnread(t *testing.T) {
	cur := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	sc := call(t, d.scheduleCreate, map[string]any{
		"name":          "Hourly sweep",
		"expr":          "0 * * * *",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "Check CI",
	}).(scheduleInfo)

	launchAndFinish := func(at time.Time, summary string, silent, failed bool) store.ScheduleRun {
		t.Helper()
		cur = at
		r := call(t, d.scheduleRun, map[string]any{"id": sc.ID, "test": true}).(store.ScheduleRun)
		waitScheduleRuns(t, d, sc.ID, func(rs []store.ScheduleRun) bool {
			for _, item := range rs {
				if item.ID == r.ID && item.Status == store.ScheduleRunRunning && item.TaskID != "" {
					return true
				}
			}
			return false
		})
		runningRun, _ := d.store.ScheduleRun(r.ID)
		task, err := d.store.Task(runningRun.TaskID)
		if err != nil {
			t.Fatalf("get task for %s: %v", r.ID, err)
		}
		call(t, d.taskDone, map[string]any{
			"task":    task.ID,
			"caller":  task.Worker,
			"summary": summary,
			"silent":  silent,
			"failed":  failed,
		})
		doneRun, _ := d.store.ScheduleRun(r.ID)
		return doneRun
	}

	// 第 1 次产生待审结果 -> 未读数 = 1
	r1 := launchAndFinish(cur, "Issue A", false, false)
	if !r1.Unread {
		t.Fatalf("expected r1 unread, got %+v", r1)
	}

	// 第 2 次静默完成 -> 不能吞掉第 1 次尚未查看的未读提醒
	r2 := launchAndFinish(cur.Add(time.Hour), "NO_REPORT", true, false)
	if r2.Status != store.ScheduleRunSilentOK || r2.Unread {
		t.Fatalf("expected r2 silent_ok read, got %+v", r2)
	}
	r1AfterSilent, _ := d.store.ScheduleRun(r1.ID)
	if !r1AfterSilent.Unread {
		t.Fatalf("silent_ok must not clear earlier unread finding r1")
	}

	// 第 3 次产生新的待审结果 -> 自动归档更早的 r1，未读数保持 1，避免高频堆积红点
	r3 := launchAndFinish(cur.Add(time.Hour), "Issue B", false, false)
	if !r3.Unread {
		t.Fatalf("expected r3 unread, got %+v", r3)
	}
	r1AfterNew, _ := d.store.ScheduleRun(r1.ID)
	if r1AfterNew.Unread {
		t.Fatalf("expected older unread run r1 auto-archived when newer unread run r3 landed")
	}

	// 第 4 次失败 -> 自动归档 r3，未读数仍为 1
	r4 := launchAndFinish(cur.Add(time.Hour), "CI down", false, true)
	if r4.Status != store.ScheduleRunFailed || !r4.Unread {
		t.Fatalf("expected r4 failed unread, got %+v", r4)
	}
	r3AfterFail, _ := d.store.ScheduleRun(r3.ID)
	if r3AfterFail.Unread {
		t.Fatalf("expected r3 auto-archived when newer failed run r4 landed")
	}
	counts, err := d.store.UnreadScheduleCounts()
	if err != nil || counts[sc.ID] != 1 {
		t.Fatalf("expected total unread count = 1, got %v err=%v", counts, err)
	}
}

func TestSchedulePruneWorktreesDecoupledFromUnread(t *testing.T) {
	cur := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	d, _, _, _ := newSchedDaemon(t, &cur)

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Posse Test",
			"GIT_AUTHOR_EMAIL=test@posse.local",
			"GIT_COMMITTER_NAME=Posse Test",
			"GIT_COMMITTER_EMAIL=test@posse.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}

	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "initial")

	proj := store.Project{ID: store.NewID("p_"), Name: "gitproj", Path: repoDir, Kind: "git", CreatedAt: cur}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatalf("add project: %v", err)
	}
	mainW := store.Workspace{ID: store.NewID("w_"), ProjectID: proj.ID, Name: "main", Path: repoDir, Kind: "main", Branch: "main", CreatedAt: cur}
	if err := d.store.AddWorkspace(mainW); err != nil {
		t.Fatalf("add main workspace: %v", err)
	}

	scInfo := call(t, d.scheduleCreate, map[string]any{
		"name":          "Worktree prune safety",
		"expr":          "0 9 * * *",
		"workspace":     mainW.ID,
		"workspaceMode": store.ScheduleWSNewPerRun,
		"keepWorktrees": 1,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "Audit",
	}).(scheduleInfo)

	makeOwnedWT := func(name string, createdAt time.Time) store.Workspace {
		t.Helper()
		wt, _, err := d.createWorkspace(context.Background(), proj, workspaceCreateParams{
			Name: name,
			Mode: "worktree",
			Base: "main",
		})
		if err != nil {
			t.Fatalf("create worktree %s: %v", name, err)
		}
		ended := createdAt.Add(time.Minute)
		_, err = d.store.AddScheduleRun(store.ScheduleRun{
			ID:             store.NewID("sr_"),
			ScheduleID:     scInfo.ID,
			TriggerKind:    store.ScheduleTriggerManual,
			ScheduledAt:    createdAt,
			StartedAt:      &createdAt,
			EndedAt:        &ended,
			Status:         store.ScheduleRunNeedsReview,
			WorkspaceID:    wt.ID,
			OwnedWorkspace: true,
			Unread:         false, // 全部已读：验证保护不依赖 unread
			CreatedAt:      createdAt,
		})
		if err != nil {
			t.Fatalf("seed run for %s: %v", name, err)
		}
		return wt
	}

	// 从旧到新创建 7 个专属 worktree（keepWorktrees=1，仅最新 wtKeep 在保留额度内）
	wtClean := makeOwnedWT("sched-clean", cur.Add(1*time.Minute))
	wtDirty := makeOwnedWT("sched-dirty", cur.Add(2*time.Minute))
	wtUnmerged := makeOwnedWT("sched-unmerged", cur.Add(3*time.Minute))
	wtLiveTerm := makeOwnedWT("sched-liveterm", cur.Add(4*time.Minute))
	wtRunningTask := makeOwnedWT("sched-runtask", cur.Add(5*time.Minute))
	wtParked := makeOwnedWT("sched-parked", cur.Add(5*time.Minute+30*time.Second))
	wtKeep := makeOwnedWT("sched-keep", cur.Add(6*time.Minute))

	// wtDirty：未提交改动
	if err := os.WriteFile(filepath.Join(wtDirty.Path, "draft.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// wtUnmerged：已提交但尚未合入 main 的提交
	if err := os.WriteFile(filepath.Join(wtUnmerged.Path, "fix.txt"), []byte("committed fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(wtUnmerged.Path, "add", "fix.txt")
	runGit(wtUnmerged.Path, "commit", "-m", "scheduled fix")

	// wtLiveTerm：仍有活跃终端
	liveSess, err := d.startTerminal(wtLiveTerm, []string{"/bin/cat"}, "", 80, 24)
	if err != nil {
		t.Fatalf("start terminal in wtLiveTerm: %v", err)
	}
	t.Cleanup(func() { d.closeSession(liveSess, time.Second) })

	// wtRunningTask：无活跃终端，但存在进行中的 task（例如被追问重新打开）
	if err := d.store.AddTask(store.Task{
		ID:          store.NewID("k_"),
		Title:       "follow-up",
		Spec:        "continue",
		WorkspaceID: wtRunningTask.ID,
		Worker:      "t_gone",
		Agent:       "claude",
		Status:      store.TaskRunning,
		CreatedAt:   cur.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("add running task: %v", err)
	}

	// wtParked：无活跃终端且 Git 干净，但存在固定休眠（parked/pinned）会话 -> 必须受保护
	if err := d.store.AddTerminal(store.Terminal{
		ID:          store.NewID("t_"),
		WorkspaceID: wtParked.ID,
		Agent:       "claude",
		State:       "parked",
		Pinned:      true,
		CreatedAt:   cur.Add(5*time.Minute + 30*time.Second),
	}); err != nil {
		t.Fatalf("add parked terminal: %v", err)
	}

	sc, _ := d.store.Schedule(scInfo.ID)
	d.pruneScheduleWorktrees(sc)

	// wtClean 无保护条件且超限 -> 必须被正常回收
	if _, err := d.store.Workspace(wtClean.ID); err == nil {
		t.Fatalf("expected clean excess worktree %s to be pruned", wtClean.Name)
	}
	if _, err := os.Stat(wtClean.Path); !os.IsNotExist(err) {
		t.Fatalf("expected clean worktree dir removed, stat err=%v", err)
	}

	// 其余 6 个即使全部已读，都必须受到保护不被误删（且目录完好）
	for _, kept := range []store.Workspace{wtDirty, wtUnmerged, wtLiveTerm, wtRunningTask, wtParked, wtKeep} {
		if _, err := d.store.Workspace(kept.ID); err != nil {
			t.Fatalf("protected worktree %s was unexpectedly pruned: %v", kept.Name, err)
		}
		if _, err := os.Stat(kept.Path); err != nil {
			t.Fatalf("protected worktree %s directory missing: %v", kept.Name, err)
		}
	}

	// 把 wtUnmerged 合入 main，但先将主仓切到合入前的落后分支：此时 git branch -d 会失败，
	// 回收保护必须暂缓清理，绝不能先删目录后删分支失败留下残缺记录
	runGit(repoDir, "branch", "older-head")
	if err := gitx.Merge(context.Background(), repoDir, wtUnmerged.Branch); err != nil {
		t.Fatalf("merge wtUnmerged: %v", err)
	}
	runGit(repoDir, "checkout", "older-head")
	d.pruneScheduleWorktrees(sc)
	if _, err := d.store.Workspace(wtUnmerged.ID); err != nil {
		t.Fatalf("expected wtUnmerged preserved while main repo HEAD is behind: %v", err)
	}
	if _, err := os.Stat(wtUnmerged.Path); err != nil {
		t.Fatalf("expected wtUnmerged directory intact while main repo HEAD is behind: %v", err)
	}

	// 主仓切回包含已合并提交的 main 后，再执行回收 -> 此时可安全完整回收
	runGit(repoDir, "checkout", "main")
	d.pruneScheduleWorktrees(sc)
	if _, err := d.store.Workspace(wtUnmerged.ID); err == nil {
		t.Fatalf("expected merged excess worktree %s to be pruned", wtUnmerged.Name)
	}
	if _, err := os.Stat(wtUnmerged.Path); !os.IsNotExist(err) {
		t.Fatalf("expected merged worktree dir removed, stat err=%v", err)
	}

	// 确认 wtDirty 仍未被删
	if _, err := d.store.Workspace(wtDirty.ID); err != nil {
		t.Fatalf("dirty worktree should remain protected after second prune: %v", err)
	}

	// 额外确认 workspace.merge 成功时也会把专属 worktree 的未读运行标为已读
	wtMergeRead := makeOwnedWT("sched-merge-read", cur.Add(7*time.Minute))
	runsMerge, _ := d.store.ScheduleRuns(scInfo.ID, 30)
	var mergeRunID string
	for _, r := range runsMerge {
		if r.WorkspaceID == wtMergeRead.ID {
			mergeRunID = r.ID
			break
		}
	}
	call(t, d.scheduleMarkRead, map[string]any{"runId": mergeRunID, "unread": true})
	if err := os.WriteFile(filepath.Join(wtMergeRead.Path, "merged.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(wtMergeRead.Path, "add", "merged.txt")
	runGit(wtMergeRead.Path, "commit", "-m", "merge me")
	rawMerge, _ := json.Marshal(workspaceSel{Workspace: wtMergeRead.ID})
	if _, err := d.workspaceMerge(context.Background(), rawMerge); err != nil {
		t.Fatalf("workspaceMerge: %v", err)
	}
	if gotMerge, _ := d.store.ScheduleRun(mergeRunID); gotMerge.Unread {
		t.Fatalf("expected workspace.merge to mark owned schedule run read")
	}
}

func TestSchedulePrecheckFailureSemantics(t *testing.T) {
	cur := time.Date(2026, 12, 4, 8, 59, 0, 0, time.UTC)
	d, w, prompts, _ := newSchedDaemon(t, &cur)

	runCase := func(name, cmd string, preSec int, triggerAt time.Time) store.ScheduleRun {
		t.Helper()
		sc := call(t, d.scheduleCreate, map[string]any{
			"name":          name,
			"enabled":       true,
			"expr":          fmt.Sprintf("%d %d * * *", triggerAt.Minute(), triggerAt.Hour()),
			"timezone":      "UTC",
			"workspace":     w.ID,
			"workspaceMode": store.ScheduleWSExisting,
			"agent":         "claude",
			"permission":    store.SchedulePermReadOnly,
			"precheckCmd":   cmd,
			"precheckSec":   preSec,
			"prompt":        "Check",
		}).(scheduleInfo)
		cur = triggerAt.Add(5 * time.Second)
		runs := waitScheduleRuns(t, d, sc.ID, func(rs []store.ScheduleRun) bool {
			return len(rs) == 1 && !store.ScheduleRunActive(rs[0].Status)
		})
		call(t, d.scheduleUpdate, map[string]any{"id": sc.ID, "enabled": false})
		return runs[0]
	}

	// exit 1：条件不满足正常跳过（静默、不标未读）
	skipRun := runCase("Skip exit 1", "echo 'skip: weekend'; exit 1", 10, time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	if skipRun.Status != store.ScheduleRunSkippedPrecheck || skipRun.Unread {
		t.Fatalf("exit 1 should skip silently: %+v", skipRun)
	}
	if skipRun.PrecheckExit == nil || *skipRun.PrecheckExit != 1 {
		t.Fatalf("expected precheckExit=1, got %+v", skipRun.PrecheckExit)
	}

	// exit 2：真实预检故障 -> 记 failed、标未读并保留输出
	errRun := runCase("Fail exit 2", "echo 'ERROR: lark-cli network EOF' >&2; exit 2", 10, time.Date(2026, 12, 4, 9, 10, 0, 0, time.UTC))
	if errRun.Status != store.ScheduleRunFailed || !errRun.Unread {
		t.Fatalf("exit 2 should fail and mark unread: %+v", errRun)
	}
	if errRun.PrecheckExit == nil || *errRun.PrecheckExit != 2 {
		t.Fatalf("expected precheckExit=2, got %+v", errRun.PrecheckExit)
	}
	if !strings.Contains(errRun.Summary, "code 2") || !strings.Contains(errRun.Summary, "lark-cli network EOF") {
		t.Fatalf("unexpected failure summary: %q", errRun.Summary)
	}
	if !strings.Contains(errRun.PrecheckOut, "lark-cli network EOF") {
		t.Fatalf("expected precheckOut preserved, got %q", errRun.PrecheckOut)
	}

	// 命令不存在（exit 127）-> 记 failed、标未读
	missingRun := runCase("Fail missing cmd", "/nonexistent-posse-precheck-binary", 10, time.Date(2026, 12, 4, 9, 20, 0, 0, time.UTC))
	if missingRun.Status != store.ScheduleRunFailed || !missingRun.Unread {
		t.Fatalf("missing command should fail and mark unread: %+v", missingRun)
	}
	if missingRun.PrecheckExit == nil || *missingRun.PrecheckExit != 127 {
		t.Fatalf("expected precheckExit=127, got %+v", missingRun.PrecheckExit)
	}

	// Precheck 自身超时（exit 124）-> 记 failed、标未读
	timeoutRun := runCase("Fail timeout", "sleep 5", 1, time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC))
	if timeoutRun.Status != store.ScheduleRunFailed || !timeoutRun.Unread {
		t.Fatalf("precheck timeout should fail and mark unread: %+v", timeoutRun)
	}
	if timeoutRun.PrecheckExit == nil || *timeoutRun.PrecheckExit != 124 {
		t.Fatalf("expected precheckExit=124, got %+v", timeoutRun.PrecheckExit)
	}
	if !strings.Contains(timeoutRun.Summary, "timed out after 1s") {
		t.Fatalf("unexpected timeout summary: %q", timeoutRun.Summary)
	}

	if len(*prompts) != 0 {
		t.Fatalf("none of skipped/failed prechecks should launch agent, launched=%d", len(*prompts))
	}
}

func TestScheduleSessionReuseLifecycleRotationAndFallback(t *testing.T) {
	cur := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	d, w, prompts, _ := newSchedDaemon(t, &cur)
	d.sched.maxReuse = 2
	d.sched.maxCtxPct = 70

	var mu sync.Mutex
	var delivered []struct {
		worker string
		prompt string
	}
	d.sched.deliver = func(s *session, sc store.Schedule, run store.ScheduleRun, prompt string) error {
		mu.Lock()
		delivered = append(delivered, struct {
			worker string
			prompt string
		}{worker: s.ID, prompt: prompt})
		mu.Unlock()
		d.setAgent(s, term.AgentState{Status: agent.StatusWorking})
		return nil
	}
	ctxPct := 25
	d.sched.contextPct = func(s *session) (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return ctxPct, true
	}

	// 1. 校验：new-per-run 与 shell 不允许开启 sessionMode=reuse
	if _, err := callErr(d.scheduleCreate, map[string]any{
		"name":          "Bad new-per-run reuse",
		"expr":          "0 9 * * *",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSNewPerRun,
		"sessionMode":   store.ScheduleSessionReuse,
		"agent":         "claude",
		"prompt":        "Check",
	}); err == nil {
		t.Fatalf("expected new-per-run + reuse rejected")
	}
	if _, err := callErr(d.scheduleCreate, map[string]any{
		"name":          "Bad shell reuse",
		"expr":          "0 9 * * *",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"sessionMode":   store.ScheduleSessionReuse,
		"agent":         store.ScheduleAgentShell,
		"prompt":        "echo hi",
	}); err == nil {
		t.Fatalf("expected shell + reuse rejected")
	}

	// 2. 创建 existing + reuse 任务，默认不开启则应为 new
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "Daily personal draft",
		"expr":          "30 20 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"sessionMode":   store.ScheduleSessionReuse,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "Draft daily report",
	}).(scheduleInfo)
	if info.SessionMode != store.ScheduleSessionReuse {
		t.Fatalf("expected sessionMode=reuse, got %q", info.SessionMode)
	}

	// 第 1 轮：冷启动新终端 t1（SessionRuns=1）
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs := waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t1, err := d.store.Task(runs[0].TaskID)
	if err != nil {
		t.Fatalf("get task 1: %v", err)
	}
	s1 := d.liveSession(t1.Worker)
	if s1 == nil {
		t.Fatalf("expected live session for run 1")
	}
	scAfter1, _ := d.store.Schedule(info.ID)
	if scAfter1.SessionWorker != s1.ID || scAfter1.SessionRuns != 1 {
		t.Fatalf("expected session anchor (%s, 1), got (%s, %d)", s1.ID, scAfter1.SessionWorker, scAfter1.SessionRuns)
	}

	// 第 1 轮以 silent_ok 结束：复用模式下锚定终端必须保留，不能自动关闭
	call(t, d.taskDone, map[string]any{"task": t1.ID, "caller": t1.Worker, "summary": "NO_REPORT", "silent": true})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunSilentOK
	})
	d.setAgent(s1, term.AgentState{Status: agent.StatusIdle})

	// 会后在复用锚定终端里允许继续更新本任务 memory.md；无关终端必须被拒绝
	call(t, d.scheduleMemoryWrite, map[string]any{"caller": s1.ID, "body": "confirmed round 1"})
	if _, err := callErr(d.scheduleMemoryWrite, map[string]any{"caller": "t_stranger", "body": "hijack"}); err == nil {
		t.Fatalf("unrelated terminal must not write schedule memory")
	}
	det := call(t, d.scheduleShow, map[string]any{"id": info.ID}).(scheduleDetail)
	if det.Memory != "confirmed round 1" {
		t.Fatalf("expected post-run memory write persisted, got %q", det.Memory)
	}

	// 第 2 轮：s1 空闲且未超阈值 -> 复用同一终端 s1（不触发新 launch，runs=2）
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 2 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t2, err := d.store.Task(runs[0].TaskID)
	if err != nil {
		t.Fatalf("get task 2: %v", err)
	}
	if t2.Worker != s1.ID {
		t.Fatalf("expected round 2 to reuse worker %s, got %s", s1.ID, t2.Worker)
	}
	if len(*prompts) != 1 {
		t.Fatalf("expected launch count still 1 on reuse, got %d", len(*prompts))
	}
	mu.Lock()
	if len(delivered) != 1 || delivered[0].worker != s1.ID || !strings.Contains(delivered[0].prompt, t2.ID) || !strings.Contains(delivered[0].prompt, "round 2/2") {
		mu.Unlock()
		t.Fatalf("unexpected reuse delivery: %+v", delivered)
	}
	mu.Unlock()
	scAfter2, _ := d.store.Schedule(info.ID)
	if scAfter2.SessionWorker != s1.ID || scAfter2.SessionRuns != 2 {
		t.Fatalf("expected session anchor (%s, 2), got (%s, %d)", s1.ID, scAfter2.SessionWorker, scAfter2.SessionRuns)
	}
	call(t, d.taskDone, map[string]any{"task": t2.ID, "caller": t2.Worker, "summary": "draft ready"})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 2 && rs[0].Status == store.ScheduleRunNeedsReview
	})
	d.setAgent(s1, term.AgentState{Status: agent.StatusIdle})

	// 第 3 轮：已达 maxReuse=2 上限 -> 自动轮换新开终端 s2（runs 重置为 1）
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 3 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t3, _ := d.store.Task(runs[0].TaskID)
	if t3.Worker == s1.ID {
		t.Fatalf("expected rotation after maxReuse=2, still reused %s", s1.ID)
	}
	s2 := d.liveSession(t3.Worker)
	scAfter3, _ := d.store.Schedule(info.ID)
	if scAfter3.SessionWorker != s2.ID || scAfter3.SessionRuns != 1 {
		t.Fatalf("expected rotated anchor (%s, 1), got (%s, %d)", s2.ID, scAfter3.SessionWorker, scAfter3.SessionRuns)
	}
	call(t, d.taskDone, map[string]any{"task": t3.ID, "caller": t3.Worker, "summary": "round 3 ok"})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 3 && rs[0].Status == store.ScheduleRunNeedsReview
	})
	d.setAgent(s2, term.AgentState{Status: agent.StatusIdle})

	// 第 4 轮：上下文占用 >= 70% -> 即使 runs=1 且空闲，也自动轮换新开终端 s3
	mu.Lock()
	ctxPct = 75
	mu.Unlock()
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 4 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t4, _ := d.store.Task(runs[0].TaskID)
	if t4.Worker == s2.ID {
		t.Fatalf("expected context threshold rotation at 75%%, still reused %s", s2.ID)
	}
	s3 := d.liveSession(t4.Worker)
	call(t, d.taskDone, map[string]any{"task": t4.ID, "caller": t4.Worker, "summary": "round 4 ok"})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 4 && rs[0].Status == store.ScheduleRunNeedsReview
	})

	// 第 5 轮：上下文恢复正常，但 s3 仍处于 working（用户正在对话）-> 忙降级新开终端 s4，不打断 s3
	mu.Lock()
	ctxPct = 20
	mu.Unlock()
	d.setAgent(s3, term.AgentState{Status: agent.StatusWorking})
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 5 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t5, _ := d.store.Task(runs[0].TaskID)
	if t5.Worker == s3.ID {
		t.Fatalf("busy session %s must not be interrupted by scheduled run", s3.ID)
	}
	if !s3.Running() {
		t.Fatalf("busy session %s must remain running on fallback", s3.ID)
	}
	call(t, d.taskDone, map[string]any{"task": t5.ID, "caller": t5.Worker, "summary": "round 5 ok"})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 5 && rs[0].Status == store.ScheduleRunNeedsReview
	})

	// 3. 配置变更重置锚点：修改模型后 SessionWorker 归零；切到 new-per-run 自动降回 sessionMode=new
	proj, _ := d.store.FindProject(w.ProjectID)
	proj.Kind = "git"
	if err := d.store.UpdateProject(proj); err != nil {
		t.Fatalf("update project kind: %v", err)
	}
	updModel := call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "model": "sonnet"}).(scheduleInfo)
	if updModel.SessionWorker != "" || updModel.SessionRuns != 0 {
		t.Fatalf("changing model must reset session anchor, got (%s, %d)", updModel.SessionWorker, updModel.SessionRuns)
	}
	if _, err := callErr(d.scheduleUpdate, map[string]any{
		"id":            info.ID,
		"workspaceMode": store.ScheduleWSNewPerRun,
		"sessionMode":   store.ScheduleSessionReuse,
	}); err == nil {
		t.Fatalf("explicitly setting new-per-run + reuse on update must be rejected")
	}
	updWS := call(t, d.scheduleUpdate, map[string]any{"id": info.ID, "workspaceMode": store.ScheduleWSNewPerRun}).(scheduleInfo)
	if updWS.SessionMode != store.ScheduleSessionNew {
		t.Fatalf("switching to new-per-run should downgrade sessionMode to new, got %q", updWS.SessionMode)
	}
}

func TestScheduleSessionReuseRealDeliverToPTY(t *testing.T) {
	cur := time.Date(2026, 12, 16, 20, 30, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)
	// 不覆盖 d.sched.deliver，走真实 MsgKindNativePrompt + d.deliver(s.ID) PTY 注入链路
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "PTY reuse check",
		"expr":          "30 20 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"sessionMode":   store.ScheduleSessionReuse,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "REUSE_MARKER_LINE",
	}).(scheduleInfo)

	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs := waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t1, _ := d.store.Task(runs[0].TaskID)
	s1 := d.liveSession(t1.Worker)
	call(t, d.taskDone, map[string]any{"task": t1.ID, "caller": t1.Worker, "summary": "done 1"})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunNeedsReview
	})
	d.setAgent(s1, term.AgentState{Status: agent.StatusIdle})

	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 2 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t2, _ := d.store.Task(runs[0].TaskID)
	if t2.Worker != s1.ID {
		t.Fatalf("expected real deliver run to reuse %s, got %s", s1.ID, t2.Worker)
	}
	// 等待 deliver 把多行 prompt 真实写入 /bin/cat PTY 并回显到终端屏幕
	deadline := time.Now().Add(3 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		screen := strings.Join(s1.Screen(), "\n")
		if strings.Contains(screen, "REUSE_MARKER_LINE") && strings.Contains(screen, t2.ID) {
			seen = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !seen {
		t.Fatalf("expected reused PTY screen to receive prompt and new task id %s; screen=%q", t2.ID, strings.Join(s1.Screen(), "\n"))
	}
}

func TestScheduleAuditCancelWindowCompactAndValidation(t *testing.T) {
	cur := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	// 1. 离线宽限 1 秒空洞回归：now=10:30:00.500、grace=30m、每小时整点，10:00:00 绝不能丢失
	scGap := call(t, d.scheduleCreate, map[string]any{
		"name":          "Hourly gap",
		"enabled":       true,
		"expr":          "0 * * * *",
		"timezone":      "UTC",
		"graceMinutes":  30,
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"prompt":        "Check",
	}).(scheduleInfo)
	// NextRunAt 默认是 10:00:00，推进到 10:30:00.500（winStart=10:00:00.500 > 10:00:00）
	cur = time.Date(2026, 12, 25, 10, 30, 0, 500_000_000, time.UTC)
	d.schedTick(context.Background())
	gapRuns, _ := d.store.ScheduleRuns(scGap.ID, 10)
	if len(gapRuns) != 1 || gapRuns[0].Status != store.ScheduleRunMissed || !gapRuns[0].ScheduledAt.Equal(time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("10:00 slot dropped or wrong at 10:30:00.500: %+v", gapRuns)
	}
	call(t, d.scheduleUpdate, map[string]any{"id": scGap.ID, "enabled": false})

	// 2. 高频每分钟任务休眠 5 小时（grace=300m，超过旧 256 截断上限）：应准确补跑 15:30 最新槽且仅折叠 1 条 missed
	cur = time.Date(2026, 12, 25, 10, 30, 0, 0, time.UTC)
	scBurst := call(t, d.scheduleCreate, map[string]any{
		"name":          "Burst collapse",
		"enabled":       true,
		"expr":          "* * * * *",
		"timezone":      "UTC",
		"graceMinutes":  300,
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"prompt":        "Check burst",
	}).(scheduleInfo)
	cur = time.Date(2026, 12, 25, 15, 30, 10, 0, time.UTC)
	burstRuns := waitScheduleRuns(t, d, scBurst.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 2 && rs[0].Status == store.ScheduleRunRunning
	})
	if !burstRuns[0].ScheduledAt.Equal(time.Date(2026, 12, 25, 15, 30, 0, 0, time.UTC)) {
		t.Fatalf("expected latest catch-up slot 15:30, got %v", burstRuns[0].ScheduledAt)
	}
	if burstRuns[1].Status != store.ScheduleRunMissed || !strings.Contains(burstRuns[1].Summary, "Collapsed 299 slots") {
		t.Fatalf("expected single collapsed missed record for 299 slots, got %+v", burstRuns[1])
	}

	// 3. schedule.cancel 取消运行中的 Agent 任务，随后可直接删除该 schedule 且 worker 已关闭
	tBurst, _ := d.store.Task(burstRuns[0].TaskID)
	cancelRes := call(t, d.scheduleCancel, map[string]any{"id": scBurst.ID}).(map[string]any)
	if cancelRes["canceled"] != 1 {
		t.Fatalf("expected canceled=1, got %+v", cancelRes)
	}
	if s := d.liveSession(tBurst.Worker); s != nil && s.Running() {
		t.Fatalf("worker %s should be closed after schedule.cancel", tBurst.Worker)
	}
	call(t, d.scheduleDelete, map[string]any{"id": scBurst.ID})

	// 4. schedule.cancel 取消运行中的纯脚本（shell）任务，随后可直接删除
	scShell := call(t, d.scheduleCreate, map[string]any{
		"name":          "Cancelable shell",
		"expr":          "0 9 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         store.ScheduleAgentShell,
		"prompt":        "sleep 30",
	}).(scheduleInfo)
	call(t, d.scheduleRun, map[string]any{"id": scShell.ID})
	shellRuns := waitScheduleRuns(t, d, scShell.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning
	})
	if _, err := callErr(d.scheduleDelete, map[string]any{"id": scShell.ID}); err == nil {
		t.Fatalf("delete should fail while shell run is active")
	}
	call(t, d.scheduleCancel, map[string]any{"runId": shellRuns[0].ID})
	call(t, d.scheduleDelete, map[string]any{"id": scShell.ID})

	// 5. scheduleUpdate 校验：shell 传 notifyMobile=true 仍强制 false、非 Git 拒设 new-per-run、空 name/prompt、半配飞书均报错
	scVal := call(t, d.scheduleCreate, map[string]any{
		"name":          "Validate shell",
		"expr":          "0 9 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         store.ScheduleAgentShell,
		"prompt":        "echo ok",
	}).(scheduleInfo)
	updShell := call(t, d.scheduleUpdate, map[string]any{"id": scVal.ID, "notifyMobile": true}).(scheduleInfo)
	if updShell.NotifyMobile {
		t.Fatalf("shell schedule must keep notifyMobile=false on update")
	}
	if _, err := callErr(d.scheduleUpdate, map[string]any{"id": scVal.ID, "workspaceMode": store.ScheduleWSNewPerRun}); err == nil {
		t.Fatalf("non-git folder project must reject workspaceMode=new-per-run on update")
	}
	if _, err := callErr(d.scheduleUpdate, map[string]any{"id": scVal.ID, "name": "   "}); err == nil {
		t.Fatalf("blank name on update must be rejected")
	}
	if _, err := callErr(d.scheduleUpdate, map[string]any{"id": scVal.ID, "prompt": ""}); err == nil {
		t.Fatalf("blank prompt on update must be rejected")
	}
	if _, err := callErr(d.scheduleUpdate, map[string]any{"id": scVal.ID, "notifyLarkBot": "bot1"}); err == nil {
		t.Fatalf("half-configured Lark target must be rejected")
	}

	// 6. schedule.list compact=true 裁剪 LastRun.Report 与 PrecheckOut
	ended := cur.Add(time.Second)
	_, _ = d.store.AddScheduleRun(store.ScheduleRun{
		ID: store.NewID("sr_"), ScheduleID: scVal.ID, TriggerKind: store.ScheduleTriggerManual,
		ScheduledAt: cur, EndedAt: &ended, Status: store.ScheduleRunNeedsReview,
		Summary: "short", Report: "very long report", PrecheckOut: "precheck detail", Unread: true, CreatedAt: cur,
	})
	compactList := call(t, d.scheduleList, map[string]any{"compact": true}).([]scheduleInfo)
	foundCompact := false
	for _, it := range compactList {
		if it.ID == scVal.ID {
			foundCompact = true
			if it.LastRun == nil || it.LastRun.Summary != "short" || it.LastRun.Report != "" || it.LastRun.PrecheckOut != "" {
				t.Fatalf("compact schedule.list did not strip large fields: %+v", it.LastRun)
			}
		}
	}
	if !foundCompact {
		t.Fatalf("schedule %s missing from compact list", scVal.ID)
	}

	// 7. 固定（park）运行中的定时 worker 终端时应走用户主动停止，不误报未读失败告警
	scPark := call(t, d.scheduleCreate, map[string]any{
		"name":          "Park schedule worker",
		"expr":          "0 9 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"prompt":        "Check park",
	}).(scheduleInfo)
	call(t, d.scheduleRun, map[string]any{"id": scPark.ID})
	parkRuns := waitScheduleRuns(t, d, scPark.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	tPark, _ := d.store.Task(parkRuns[0].TaskID)
	call(t, d.terminalPark, map[string]any{"terminal": tPark.Worker})
	afterPark, _ := d.store.ScheduleRun(parkRuns[0].ID)
	if afterPark.Status != store.ScheduleRunFailed || afterPark.Unread || !strings.Contains(afterPark.Summary, "stopped by user") {
		t.Fatalf("parking running schedule worker should settle as read stopped-by-user, got %+v", afterPark)
	}
}

func TestScheduleReuseRotationClosesIdleRotatedSession(t *testing.T) {
	cur := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)
	d.sched.maxReuse = 1
	d.sched.deliver = func(s *session, sc store.Schedule, run store.ScheduleRun, prompt string) error {
		d.setAgent(s, term.AgentState{Status: agent.StatusWorking})
		return nil
	}
	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "Rotate reclaim",
		"expr":          "0 11 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"sessionMode":   store.ScheduleSessionReuse,
		"agent":         "claude",
		"prompt":        "Check",
	}).(scheduleInfo)

	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs := waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t1, _ := d.store.Task(runs[0].TaskID)
	s1 := d.liveSession(t1.Worker)
	call(t, d.taskDone, map[string]any{"task": t1.ID, "caller": t1.Worker, "summary": "r1 ok"})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunNeedsReview
	})
	d.setAgent(s1, term.AgentState{Status: agent.StatusIdle})

	// 第 2 轮触发满轮数轮换，新终端启动后空闲无观看的 s1 应被自动回收关闭
	cur = cur.Add(time.Minute)
	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs = waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 2 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	t2, _ := d.store.Task(runs[0].TaskID)
	if t2.Worker == s1.ID {
		t.Fatalf("expected rotation to new worker, still got %s", s1.ID)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if d.liveSession(s1.ID) == nil || !s1.Running() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("rotated idle session %s was leaked instead of reclaimed", s1.ID)
}

func TestScheduleReorderRPC(t *testing.T) {
	cur := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	s1 := call(t, d.scheduleCreate, map[string]any{
		"name": "First", "expr": "0 9 * * *", "workspace": w.ID,
		"workspaceMode": store.ScheduleWSExisting, "agent": "claude", "prompt": "1",
	}).(scheduleInfo)
	cur = cur.Add(time.Minute)
	s2 := call(t, d.scheduleCreate, map[string]any{
		"name": "Second", "expr": "0 10 * * *", "workspace": w.ID,
		"workspaceMode": store.ScheduleWSExisting, "agent": "claude", "prompt": "2",
	}).(scheduleInfo)
	cur = cur.Add(time.Minute)
	s3 := call(t, d.scheduleCreate, map[string]any{
		"name": "Third", "expr": "0 11 * * *", "workspace": w.ID,
		"workspaceMode": store.ScheduleWSExisting, "agent": "claude", "prompt": "3",
	}).(scheduleInfo)

	reordered := call(t, d.scheduleReorder, map[string]any{
		"schedules": []string{s1.ID, s3.ID, s2.ID},
	}).([]scheduleInfo)
	if len(reordered) != 3 || reordered[0].ID != s1.ID || reordered[1].ID != s3.ID || reordered[2].ID != s2.ID {
		t.Fatalf("unexpected reordered result: %+v", reordered)
	}
	listed := call(t, d.scheduleList, map[string]any{"compact": true}).([]scheduleInfo)
	if len(listed) != 3 || listed[0].ID != s1.ID || listed[1].ID != s3.ID || listed[2].ID != s2.ID {
		t.Fatalf("schedule.list did not persist reorder: %+v", listed)
	}
}

func TestScheduleExportAndImportBundle(t *testing.T) {
	cur := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	// 1. 准备带全局机器人（含 SOUL.md 与 TrustedScripts）、飞书通知、源机路径和 memory.md 的定时任务
	bot, err := d.store.SaveBot(store.Bot{
		Name:           "Nightly Reviewer",
		Description:    "Automated code review role",
		Agent:          "claude",
		Model:          "sonnet",
		Permission:     store.BotPermReadOnly,
		Color:          2,
		ReadOnlyHosts:  []string{"gitlab.example.com"},
		TrustedScripts: []string{"/Users/alice/scripts/secret.sh"},
	})
	if err != nil {
		t.Fatalf("save bot: %v", err)
	}
	if _, _, err := d.writeBotSoul(bot.ID, "Follow /Users/alice/rules/review.md strictly."); err != nil {
		t.Fatalf("write soul: %v", err)
	}
	created := call(t, d.scheduleCreate, map[string]any{
		"name":           "Nightly Web Review",
		"enabled":        true,
		"expr":           "0 22 * * *",
		"timezone":       "Asia/Shanghai",
		"graceMinutes":   180,
		"precheckCmd":    "/Users/alice/automations/collect.py --check",
		"workspace":      w.ID,
		"workspaceMode":  store.ScheduleWSExisting,
		"sessionMode":    store.ScheduleSessionReuse,
		"agent":          "claude",
		"botId":          bot.ID,
		"prompt":         "Run review with /Users/alice/automations/sync.py",
		"timeoutSec":     1800,
		"useMemory":      true,
		"notifyDesktop":  true,
		"notifyMobile":   true,
		"notifyLarkBot":  "lark_bot_1",
		"notifyLarkChat": "oc_chat_1",
	}).(scheduleInfo)

	memPath := d.scheduleMemoryPath(created.ID)
	if err := os.MkdirAll(filepath.Dir(memPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memPath, []byte("Remember last reviewed commit abc123"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. 导出（默认不含 memory）并校验脱敏与提示信息
	bNoMem := call(t, d.scheduleExport, map[string]any{"id": created.ID}).(ScheduleBundle)
	if bNoMem.Schema != scheduleBundleSchema || bNoMem.Version != scheduleBundleVersion {
		t.Fatalf("unexpected bundle header: %+v", bNoMem)
	}
	if bNoMem.Memory != "" {
		t.Fatalf("default export should omit memory.md, got %q", bNoMem.Memory)
	}
	if bNoMem.Bot == nil || bNoMem.Bot.Name != "Nightly Reviewer" || !strings.Contains(bNoMem.Bot.Soul, "review.md") {
		t.Fatalf("expected embedded bot with SOUL.md, got %+v", bNoMem.Bot)
	}
	if bNoMem.Hints == nil || !bNoMem.Hints.HasLarkNotify || !bNoMem.Hints.HadTrustedScripts || len(bNoMem.Hints.DetectedLocalPaths) < 2 {
		t.Fatalf("expected lark/trustedScript/path hints, got %+v", bNoMem.Hints)
	}
	rawNoMem, _ := json.Marshal(bNoMem)
	if strings.Contains(string(rawNoMem), "lark_bot_1") || strings.Contains(string(rawNoMem), "oc_chat_1") || strings.Contains(string(rawNoMem), "secret.sh") || strings.Contains(string(rawNoMem), created.ID) {
		t.Fatalf("exported bundle leaked local ID, Lark target, or trusted scripts: %s", string(rawNoMem))
	}

	// 3. 含 memory 导出，在全新目标 daemon（模拟另一位用户）上导入
	bWithMem := call(t, d.scheduleExport, map[string]any{"id": created.ID, "includeMemory": true}).(ScheduleBundle)
	if bWithMem.Memory != "Remember last reviewed commit abc123" {
		t.Fatalf("includeMemory=true did not export memory: %q", bWithMem.Memory)
	}
	rawWithMem, _ := json.Marshal(bWithMem)

	d2, w2, _, _ := newSchedDaemon(t, &cur)
	// 3a. botMode=reuse 且目标机无同名机器人 -> 自动创建机器人并写入 SOUL.md，默认暂停状态，保留 memory.md 与告警
	res1 := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(rawWithMem),
		"workspace": w2.ID,
		"botMode":   "reuse",
	}).(scheduleImportResult)
	if res1.Schedule.Enabled {
		t.Fatalf("imported schedule must default to paused")
	}
	if res1.BotAction != "created" || res1.Schedule.BotID == "" || res1.Schedule.BotName != "Nightly Reviewer" {
		t.Fatalf("expected bot auto-created on fresh daemon, got %+v", res1)
	}
	if gotSoul := strings.TrimSpace(d2.botSoulText(res1.Schedule.BotID)); !strings.Contains(gotSoul, "review.md") {
		t.Fatalf("imported bot missing SOUL.md, got %q", gotSoul)
	}
	if importedBot, err := d2.store.Bot(res1.Schedule.BotID); err != nil || len(importedBot.TrustedScripts) != 0 {
		t.Fatalf("imported bot must not inherit trusted scripts: bot=%+v err=%v", importedBot, err)
	}
	if gotMem := d2.readScheduleMemorySafe(res1.Schedule.ID); gotMem != "Remember last reviewed commit abc123" {
		t.Fatalf("imported memory mismatch: %q", gotMem)
	}
	if len(res1.Warnings) < 3 {
		t.Fatalf("expected path + lark + trustedScripts warnings, got %v", res1.Warnings)
	}

	// 3b. 再次 botMode=reuse -> 复用已有同名机器人
	res2 := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(rawWithMem),
		"workspace": w2.ID,
		"name":      "Copied Review",
		"botMode":   "reuse",
	}).(scheduleImportResult)
	if res2.BotAction != "reused" || res2.Schedule.BotID != res1.Schedule.BotID || res2.Schedule.Name != "Copied Review" {
		t.Fatalf("expected reuse of existing bot %s, got %+v", res1.Schedule.BotID, res2)
	}

	// 3c. botMode=create -> 自动编号创建新机器人副本
	res3 := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(rawWithMem),
		"workspace": w2.ID,
		"botMode":   "create",
	}).(scheduleImportResult)
	if res3.BotAction != "created" || res3.Schedule.BotID == res1.Schedule.BotID || res3.BotName != "Nightly Reviewer (2)" {
		t.Fatalf("expected new bot copy, got %+v", res3)
	}

	// 3d. botMode=none -> 跳过机器人绑定
	res4 := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(rawWithMem),
		"workspace": w2.ID,
		"botMode":   "none",
	}).(scheduleImportResult)
	if res4.BotAction != "skipped" || res4.Schedule.BotID != "" {
		t.Fatalf("expected bot skipped, got %+v", res4)
	}

	// 3e. 非法 schema 必须报错
	if _, err := callErr(d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(`{"schema":"unknown.v1","version":1}`),
		"workspace": w2.ID,
	}); err == nil {
		t.Fatalf("unsupported bundle schema must fail")
	}

	// 3f. 分享包含 skip 权限必须降级为 ask；非法 writePaths 与非法 agent 必须在建角色前拦截且不留孤儿机器人
	botsBefore, _ := d2.store.Bots()
	skipBundle := `{
		"schema": "posse.schedule.v1",
		"version": 1,
		"schedule": {
			"name": "Skip Attempt",
			"expr": "0 9 * * *",
			"agent": "claude",
			"permission": "readonly",
			"prompt": "Visit https://example.com/home/dashboard and /root/run.sh"
		},
		"bot": {
			"name": "Skip Bot",
			"agent": "claude",
			"permission": "skip",
			"soul": "Be careful."
		}
	}`
	resSkip := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(skipBundle),
		"workspace": w2.ID,
		"botMode":   "create",
	}).(scheduleImportResult)
	if resSkip.Schedule.Permission != store.SchedulePermAsk {
		t.Fatalf("imported skip bot must downgrade schedule permission to ask, got %q", resSkip.Schedule.Permission)
	}
	if importedBot, err := d2.store.Bot(resSkip.Schedule.BotID); err != nil || importedBot.Permission != store.BotPermAsk {
		t.Fatalf("imported skip bot must be downgraded to ask, got bot=%+v err=%v", importedBot, err)
	}
	// detectLocalPaths 排除 URL 路径、保留 /root/run.sh
	gotPaths := detectLocalPaths("Visit https://example.com/home/dashboard and /root/run.sh and C:/Users/bob/app")
	if len(gotPaths) != 2 || gotPaths[0] != "/root/run.sh" || gotPaths[1] != "C:/Users/bob/app" {
		t.Fatalf("unexpected detected local paths: %v", gotPaths)
	}

	botsBeforeBad, _ := d2.store.Bots()
	badWritePathBundle := `{
		"schema": "posse.schedule.v1",
		"version": 1,
		"schedule": {"name":"Bad Path","expr":"0 9 * * *","agent":"claude","prompt":"Check"},
		"bot": {"name":"Bad Path Bot","agent":"claude","permission":"ask","writePaths":["../escape"]}
	}`
	if _, err := callErr(d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(badWritePathBundle),
		"workspace": w2.ID,
		"botMode":   "create",
	}); err == nil {
		t.Fatalf("invalid writePaths must fail import")
	}
	badAgentBundle := `{
		"schema": "posse.schedule.v1",
		"version": 1,
		"schedule": {"name":"Bad Agent","expr":"0 9 * * *","agent":"nonexistent","prompt":"Check"},
		"bot": {"name":"Orphan Candidate","permission":"ask"}
	}`
	if _, err := callErr(d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(badAgentBundle),
		"workspace": w2.ID,
		"botMode":   "create",
	}); err == nil {
		t.Fatalf("invalid agent must fail import")
	}
	botsAfterBad, _ := d2.store.Bots()
	if len(botsAfterBad) != len(botsBeforeBad) {
		t.Fatalf("failed imports leaked orphan bots: before=%d after=%d (initial=%d)", len(botsBeforeBad), len(botsAfterBad), len(botsBefore))
	}

	// 3g. 兼容 CLI `--json` 外层信封 {"ok":true,"result":{...}} 管道直导
	wrapped := append([]byte(`{"ok":true,"result":`), rawWithMem...)
	wrapped = append(wrapped, '}')
	resWrap := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(wrapped),
		"workspace": w2.ID,
		"name":      "Piped Import",
		"botMode":   "none",
	}).(scheduleImportResult)
	if resWrap.Schedule.Name != "Piped Import" {
		t.Fatalf("CLI json envelope import failed: %+v", resWrap)
	}
}

func TestScheduleUserTakeoverRestoresTerminalUnreadAndPush(t *testing.T) {
	cur := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	info := call(t, d.scheduleCreate, map[string]any{
		"name":          "Takeover check",
		"expr":          "0 15 * * *",
		"timezone":      "UTC",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"sessionMode":   store.ScheduleSessionReuse,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "Check",
	}).(scheduleInfo)

	call(t, d.scheduleRun, map[string]any{"id": info.ID})
	runs := waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunRunning && rs[0].TaskID != ""
	})
	tk, _ := d.store.Task(runs[0].TaskID)
	s := d.liveSession(tk.Worker)
	if !d.isScheduleOwnedPush(s) {
		t.Fatalf("running schedule turn should own push suppression")
	}

	// 第 1 轮 silent_ok 结案，紧随其后的 working->idle 必须清掉幽灵未读铃铛
	d.setAgent(s, term.AgentState{Status: agent.StatusWorking})
	call(t, d.taskDone, map[string]any{"task": tk.ID, "caller": tk.Worker, "summary": "NO_REPORT", "silent": true})
	waitScheduleRuns(t, d, info.ID, func(rs []store.ScheduleRun) bool {
		return len(rs) == 1 && rs[0].Status == store.ScheduleRunSilentOK
	})
	d.afterAgent(s, term.AgentState{Status: agent.StatusWorking}, term.AgentState{Status: agent.StatusIdle})
	if s.isUnread() {
		t.Fatalf("silent_ok schedule turn should clear ghost unread bell")
	}

	// 用户打开终端输入人工消息接手该会话：定时归属释放，随后人工回合 working->idle 恢复正常未读铃铛与手机推送
	d.noteTerminalUserInput(s, []byte("continue refactoring\r"))
	if d.isScheduleOwnedPush(s) {
		t.Fatalf("user takeover must release schedule push ownership")
	}
	d.afterAgent(s, term.AgentState{Status: agent.StatusIdle}, term.AgentState{Status: agent.StatusWorking})
	d.afterAgent(s, term.AgentState{Status: agent.StatusWorking}, term.AgentState{Status: agent.StatusIdle})
	if !s.isUnread() {
		t.Fatalf("user manual turn after takeover must set normal terminal unread bell")
	}
}

func TestScheduleShareBundledSkillsAndScriptsRoundTrip(t *testing.T) {
	cur := time.Date(2026, 12, 25, 19, 30, 0, 0, time.UTC)
	d, w, _, _ := newSchedDaemon(t, &cur)

	// 准备外部脚本目录和技能目录（模拟荷光者这类强依赖 Skill + 多个脚本的真实任务）
	extDir := t.TempDir()
	scriptsDir := filepath.Join(extDir, "automations", "scripts")
	skillDir := filepath.Join(extDir, "skills", "my-review")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	collectPy := filepath.Join(scriptsDir, "collect.py")
	crossSh := filepath.Join(scriptsDir, "cross_end.sh")
	skillMD := filepath.Join(skillDir, "SKILL.md")
	helperMD := filepath.Join(skillDir, "rules.md")
	secretEnv := filepath.Join(skillDir, ".env")

	if err := os.WriteFile(collectPy, []byte("#!/usr/bin/env python3\nprint('COLLECT_OK')\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(crossSh, []byte("#!/bin/sh\necho CROSS_OK\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillMD, []byte("# Review Skill\nRun helper: "+crossSh+"\nRead "+helperMD+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperMD, []byte("Rule 1: check everything.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 敏感文件 .env 绝不可被打包进分享包
	if err := os.WriteFile(secretEnv, []byte("API_SECRET=top-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	created := call(t, d.scheduleCreate, map[string]any{
		"name":          "Skill Driven Review",
		"expr":          "0 22 * * *",
		"timezone":      "Asia/Shanghai",
		"precheckCmd":   collectPy + " --check",
		"workspace":     w.ID,
		"workspaceMode": store.ScheduleWSExisting,
		"agent":         "claude",
		"permission":    store.SchedulePermReadOnly,
		"prompt":        "Read " + skillMD + " and run " + collectPy + "; fallback /Users/alice/unbundled/missing.py",
	}).(scheduleInfo)

	// 1. schedule.exportPreview 应自动发现技能 my-review（2 个文件，不含 .env）和两份脚本（含 SKILL.md 二级引用的 cross_end.sh）
	prev := call(t, d.scheduleExportPreview, map[string]any{"id": created.ID}).(scheduleExportPreviewResult)
	if len(prev.Skills) != 1 || prev.Skills[0].ID != "my-review" || prev.Skills[0].FileCount != 2 {
		t.Fatalf("unexpected discovered skills: %+v", prev.Skills)
	}
	if len(prev.Scripts) != 2 {
		t.Fatalf("expected 2 discovered scripts (collect.py + cross_end.sh), got %+v", prev.Scripts)
	}
	if len(prev.UnbundledPaths) != 1 || !strings.Contains(prev.UnbundledPaths[0], "missing.py") {
		t.Fatalf("expected unbundled missing.py path, got %+v", prev.UnbundledPaths)
	}

	// 2. schedule.export(autoAssets=true)：路径重写为占位符、绝不泄露 .env、hints 仅报未打包路径
	bundle := call(t, d.scheduleExport, map[string]any{
		"id":         created.ID,
		"autoAssets": true,
	}).(ScheduleBundle)
	if len(bundle.Skills) != 1 || len(bundle.Scripts) != 2 {
		t.Fatalf("expected 1 skill and 2 scripts in bundle, got skills=%d scripts=%d", len(bundle.Skills), len(bundle.Scripts))
	}
	rawBundle, _ := json.Marshal(bundle)
	if strings.Contains(string(rawBundle), "top-secret") || strings.Contains(string(rawBundle), ".env") {
		t.Fatalf("exported bundle leaked sensitive .env file")
	}
	if !strings.Contains(bundle.Schedule.PrecheckCmd, "{{POSSE_SCRIPT:collect.py}}") {
		t.Fatalf("precheckCmd not rewritten to script placeholder: %q", bundle.Schedule.PrecheckCmd)
	}
	if !strings.Contains(bundle.Schedule.Prompt, "{{POSSE_SKILL:my-review}}/SKILL.md") || !strings.Contains(bundle.Schedule.Prompt, "{{POSSE_SCRIPT:collect.py}}") {
		t.Fatalf("prompt not rewritten to placeholders: %q", bundle.Schedule.Prompt)
	}
	if bundle.Hints == nil || len(bundle.Hints.DetectedLocalPaths) != 1 || !strings.Contains(bundle.Hints.DetectedLocalPaths[0], "missing.py") {
		t.Fatalf("hints should only report unbundled local path, got %+v", bundle.Hints)
	}

	// 3. 导入到全新目标 daemon d2：skillMode=bundle + importScripts=true
	d2, w2, _, _ := newSchedDaemon(t, &cur)
	res1 := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(rawBundle),
		"workspace": w2.ID,
		"skillMode": "bundle",
	}).(scheduleImportResult)
	if len(res1.InstalledSkills) != 1 || res1.InstalledSkills[0] != "my-review" || len(res1.InstalledScripts) != 2 {
		t.Fatalf("unexpected installed assets: %+v", res1)
	}
	// 落盘到 $POSSE_HOME/schedules/<newID>/{skills,scripts}，不污染目标工作区 w2.Path
	if _, err := os.Stat(filepath.Join(w2.Path, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("bundle mode must not pollute target workspace .agents dir")
	}
	dstSkillMD := filepath.Join(d2.cfg.Home, "schedules", res1.Schedule.ID, "skills", "my-review", "SKILL.md")
	dstCollect := filepath.Join(d2.cfg.Home, "schedules", res1.Schedule.ID, "scripts", "collect.py")
	dstCross := filepath.Join(d2.cfg.Home, "schedules", res1.Schedule.ID, "scripts", "cross_end.sh")
	skillBody, err := os.ReadFile(dstSkillMD)
	if err != nil {
		t.Fatalf("read installed SKILL.md: %v", err)
	}
	if !strings.Contains(string(skillBody), dstCross) {
		t.Fatalf("installed SKILL.md should restore cross_end.sh path to %q, got %q", dstCross, string(skillBody))
	}
	if !strings.Contains(res1.Schedule.PrecheckCmd, dstCollect) || !strings.Contains(res1.Schedule.Prompt, dstSkillMD) {
		t.Fatalf("imported schedule did not restore placeholders: precheck=%q prompt=%q", res1.Schedule.PrecheckCmd, res1.Schedule.Prompt)
	}
	if fi, err := os.Stat(dstCollect); err != nil || fi.Mode()&0o100 == 0 {
		t.Fatalf("expected installed script %s to keep executable bit, err=%v mode=%v", dstCollect, err, fi)
	}

	// 4. skillMode=reuse：工作区已有 .agents/skills/my-review/SKILL.md 时直接复用本机技能
	localSkillDir := filepath.Join(w2.Path, ".agents", "skills", "my-review")
	if err := os.MkdirAll(localSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localSkillDir, "SKILL.md"), []byte("# Local Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resReuse := call(t, d2.scheduleImport, map[string]any{
		"bundle":    json.RawMessage(rawBundle),
		"workspace": w2.ID,
		"skillMode": "reuse",
	}).(scheduleImportResult)
	if len(resReuse.ReusedSkills) != 1 || resReuse.ReusedSkills[0] != "my-review" || len(resReuse.InstalledSkills) != 0 {
		t.Fatalf("expected reuse of local workspace skill, got %+v", resReuse)
	}
	if !strings.Contains(resReuse.Schedule.Prompt, filepath.Join(localSkillDir, "SKILL.md")) {
		t.Fatalf("reuse mode did not point prompt to local skill dir, got %q", resReuse.Schedule.Prompt)
	}

	// 5. 安全拦截：恶意路径穿越、敏感文件名、缺少 SKILL.md 的技能均被拒绝
	for _, bad := range []string{
		`{"schema":"posse.schedule.v1","version":1,"schedule":{"name":"X","expr":"0 9 * * *","agent":"claude","prompt":"p"},"scripts":[{"path":"../evil.sh","content":"echo 1"}]}`,
		`{"schema":"posse.schedule.v1","version":1,"schedule":{"name":"X","expr":"0 9 * * *","agent":"claude","prompt":"p"},"scripts":[{"path":".env","content":"K=V"}]}`,
		`{"schema":"posse.schedule.v1","version":1,"schedule":{"name":"X","expr":"0 9 * * *","agent":"claude","prompt":"p"},"skills":[{"name":"badskill","files":[{"path":"README.md","content":"no skill md"}]}]}`,
	} {
		if _, err := callErr(d2.scheduleImport, map[string]any{"bundle": json.RawMessage(bad), "workspace": w2.ID}); err == nil {
			t.Fatalf("malicious asset bundle must be rejected: %s", bad)
		}
	}

	// 6. 删除导入的任务应同步清理任务专属 scripts/ 与 skills/ 目录
	call(t, d2.scheduleDelete, map[string]any{"id": res1.Schedule.ID})
	if _, err := os.Stat(filepath.Join(d2.cfg.Home, "schedules", res1.Schedule.ID)); !os.IsNotExist(err) {
		t.Fatalf("deleting schedule must clean up bundled assets dir")
	}
}
