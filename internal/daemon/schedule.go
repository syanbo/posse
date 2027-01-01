package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/cronx"
	"posse/internal/gitx"
	"posse/internal/history"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	schedTickInterval        = 15 * time.Second
	schedMaxPrecheck         = 4 << 10  // Precheck 输出截断上限（4 KiB）
	schedMaxShellOut         = 32 << 10 // 纯脚本模式合并 stdout/stderr 截断上限（32 KiB）
	schedMaxMemoryRead       = 16 << 10 // 详情页单次读取 memory.md 上限
	schedMaxMemoryWrite      = 32 << 10 // worker 通过窄接口写入 memory.md 上限
	schedDefaultGrace        = 30
	schedDefaultPreSec       = 60
	schedDefaultKeepWT       = 3
	schedDefaultTimeS        = 900 // 单次运行默认硬超时 15 分钟
	schedJitterGrace         = 90 * time.Second
	schedDefaultMaxReuseRuns = 6   // 同一复用会话连续承载的定时轮数上限，到达后自动轮换新会话
	schedDefaultReuseMaxCtx  = 70  // 会话上下文占用率达到该阈值时自动轮换新会话
	schedDefaultRetainRuns   = 200 // 单条定时任务保留的最近终态运行记录上限
)

// schedState 是定时任务调度器在内存里的协调态；定义和运行记录全部持久化在 SQLite。
type schedState struct {
	mu        sync.Mutex
	kickMu    sync.Mutex
	runMu     sync.Mutex
	inFlight  map[string]context.CancelFunc // runID → 取消正在跑的 precheck / setup
	waitLock  atomic.Bool                   // 交接过来的新进程尚未拿到 possed.lock 时阻止触发，防两代双发
	unreadGen atomic.Uint64                 // 定时任务产生新未读或手动标回未读时递增，供终端输入热路径 O(1) 跳过重复查库
	kick      chan struct{}
	// 测试注入钩子
	now        func() time.Time
	launch     func(w store.Workspace, sc store.Schedule, run store.ScheduleRun, prompt string, env ...string) (*session, error)
	deliver    func(s *session, sc store.Schedule, run store.ScheduleRun, prompt string) error
	contextPct func(s *session) (int, bool)
	maxReuse   int
	maxCtxPct  int
}

func (d *Daemon) schedNow() time.Time {
	if d.sched.now != nil {
		return d.sched.now()
	}
	return time.Now()
}

func (d *Daemon) schedCanDispatch() bool {
	return !d.stopping.Load() && !d.exiting.Load() && !d.handoff.active() && !d.sched.waitLock.Load()
}

func (d *Daemon) schedKick() {
	d.sched.kickMu.Lock()
	ch := d.sched.kick
	d.sched.kickMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (d *Daemon) clearRunCancel(runID string) {
	d.sched.runMu.Lock()
	delete(d.sched.inFlight, runID)
	d.sched.runMu.Unlock()
}

func (d *Daemon) cancelInFlightRun(runID string) {
	d.sched.runMu.Lock()
	cancel := d.sched.inFlight[runID]
	d.sched.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *Daemon) schedLoop(ctx context.Context) {
	d.sched.kickMu.Lock()
	if d.sched.kick == nil {
		d.sched.kick = make(chan struct{}, 1)
	}
	kick := d.sched.kick
	d.sched.kickMu.Unlock()

	ticker := time.NewTicker(schedTickInterval)
	defer ticker.Stop()

	for {
		d.schedTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-kick:
		}
	}
}

// schedTick 执行一轮调度扫描：检查超时强停、推进到期 Cron、并派发排队中的 run。
func (d *Daemon) schedTick(ctx context.Context) {
	if d.store == nil || !d.schedCanDispatch() {
		return
	}
	d.sched.mu.Lock()
	defer d.sched.mu.Unlock()
	if !d.schedCanDispatch() {
		return
	}

	now := d.schedNow()
	d.checkScheduleTimeouts(now)

	list, err := d.store.Schedules()
	if err != nil {
		log.Printf("schedule list: %v", err)
		return
	}
	for _, sc := range list {
		if !d.schedCanDispatch() {
			return
		}
		if sc.Enabled {
			d.evaluateSchedule(ctx, sc, now)
		}
		d.dispatchQueuedRuns(ctx, sc)
	}
}

// checkScheduleTimeouts 基于 SQLite 的 started_at 检查单次运行硬超时（含 prechecking 与 running），热交接后同样有效。
func (d *Daemon) checkScheduleTimeouts(now time.Time) {
	active, err := d.store.ActiveScheduleRuns("")
	if err != nil {
		return
	}
	for _, run := range active {
		if !store.ScheduleRunInFlight(run.Status) || run.StartedAt == nil {
			continue
		}
		sc, err := d.store.Schedule(run.ScheduleID)
		if err != nil {
			continue
		}
		limit := time.Duration(normalizeTimeoutSec(sc.TimeoutSec)) * time.Second
		if now.Sub(*run.StartedAt) < limit {
			continue
		}
		d.timeoutScheduleRun(sc, run, now, limit)
	}
}

// timeoutScheduleRun 先 CAS 赢得终态再强停终端与发通知，彻底避免 workerGone 抢先结算导致双通知。
func (d *Daemon) timeoutScheduleRun(sc store.Schedule, run store.ScheduleRun, now time.Time, limit time.Duration) {
	summary := fmt.Sprintf("Timed out after %s and stopped automatically.", limit)
	unread := true
	if run.TaskID != "" {
		if t, err := d.store.Task(run.TaskID); err == nil && t.Worker != "" {
			if s := d.liveSession(t.Worker); s != nil && s.hasViewers() {
				unread = false
			}
		}
	}
	won, err := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunPrechecking, store.ScheduleRunRunning}, store.ScheduleRun{
		EndedAt: &now,
		Status:  store.ScheduleRunTimedOut,
		Summary: summary,
		Unread:  unread,
	})
	if err != nil || !won {
		return
	}
	// 重读已落库记录，避免 prechecking -> running 窗口期并发写入的 task_id/workspace_id 被旧快照漏关。
	if fresh, ferr := d.store.ScheduleRun(run.ID); ferr == nil {
		run = fresh
	}
	d.cancelInFlightRun(run.ID)
	_ = d.store.SetScheduleLastRun(sc.ID, now, now)
	var workerToClose string
	if run.TaskID != "" {
		if t, err := d.store.Task(run.TaskID); err == nil {
			_, _ = d.store.FinishTask(t.ID, store.TaskStopped, summary, "", now)
			_ = d.store.ClearScheduleSessionIfWorker(sc.ID, t.Worker, now)
			workerToClose = t.Worker
		}
	}
	if workerToClose != "" {
		go func(wid string) {
			d.perms.CancelTerminal(wid)
			if s := d.liveSession(wid); s != nil {
				d.closeSession(s, 2*time.Second)
			}
			if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
				d.pruneScheduleWorktrees(sc)
			}
		}(workerToClose)
	} else if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
		go d.pruneScheduleWorktrees(sc)
	}
	run.Status = store.ScheduleRunTimedOut
	run.EndedAt = &now
	run.Summary = summary
	run.Unread = unread
	if unread {
		d.bumpScheduleUnreadGen()
		d.archiveSupersededScheduleRuns(sc.ID, run)
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.notifyScheduleRun(sc, run, true)
	d.pruneOldScheduleRuns(sc.ID)
	d.schedKick()
}

// evaluateSchedule 计算单条启用中的定时任务在当前时刻是否有到期/休眠宽限槽位。
func (d *Daemon) evaluateSchedule(ctx context.Context, sc store.Schedule, now time.Time) {
	parsed, loc, err := cronx.Validate(sc.Expr, sc.Timezone)
	if err != nil {
		log.Printf("schedule %s invalid cron: %v", sc.ID, err)
		return
	}
	if sc.NextRunAt == nil {
		next := parsed.Next(now, loc)
		if !next.IsZero() {
			_ = d.store.AdvanceScheduleNext(sc.ID, &next, now)
		}
		return
	}
	if now.Before(*sc.NextRunAt) {
		return
	}

	prevNext := *sc.NextRunAt
	// 显式 graceMinutes=0 表示不补跑，仅放行 <= 90s 的正常 tick 抖动
	grace := time.Duration(max(0, sc.GraceMinutes)) * time.Minute
	effectiveGrace := max(grace, schedJitterGrace)

	// 以 1ns 精度无缝切分 [prevNext, winStart-1ns] 与 [winStart, now]，并用 RangeSummary 避免 256 槽截断与内存膨胀
	winStart := now.Add(-effectiveGrace)
	var expCount int
	var lastExp time.Time
	var expCapped bool
	var eligCount int
	var lastElig, prevElig time.Time
	if prevNext.Before(winStart) {
		expCount, lastExp, _, expCapped = parsed.RangeSummary(prevNext, winStart.Add(-time.Nanosecond), loc)
		eligCount, lastElig, prevElig, _ = parsed.RangeSummary(winStart, now, loc)
	} else {
		eligCount, lastElig, prevElig, _ = parsed.RangeSummary(prevNext, now, loc)
	}

	// 先落 missed/queued 记录再推进 next_run_at，避免崩溃时永久吞掉槽位
	if expCount > 0 {
		summary := fmt.Sprintf("Missed while sleeping/offline (delayed > %dm).", max(0, sc.GraceMinutes))
		if expCount > 1 {
			suffix := ""
			if expCapped {
				suffix = "+"
			}
			summary = fmt.Sprintf("Missed %d%s scheduled slots while sleeping/offline (latest %s).", expCount, suffix, lastExp.In(loc).Format("2006-01-02 15:04"))
		}
		ended := now
		_, _ = d.store.AddScheduleRun(store.ScheduleRun{
			ID:          store.NewID("sr_"),
			ScheduleID:  sc.ID,
			TriggerKind: store.ScheduleTriggerCron,
			ScheduledAt: lastExp,
			EndedAt:     &ended,
			Status:      store.ScheduleRunMissed,
			Summary:     summary,
			Unread:      false,
			CreatedAt:   now,
		})
	}
	if eligCount > 0 {
		chosen := lastElig
		kind := store.ScheduleTriggerCron
		if now.Sub(chosen) > schedJitterGrace {
			kind = store.ScheduleTriggerCatchup
		}
		// 宽限窗内存在多个可补跑槽时合并为单条折叠记录，避免高频任务醒来瞬间刷爆运行收件箱。
		if eligCount > 1 && !prevElig.IsZero() {
			ended := now
			summary := "Collapsed into latest catch-up run after wake."
			if eligCount > 2 {
				summary = fmt.Sprintf("Collapsed %d slots into latest catch-up run after wake.", eligCount-1)
			}
			_, _ = d.store.AddScheduleRun(store.ScheduleRun{
				ID:          store.NewID("sr_"),
				ScheduleID:  sc.ID,
				TriggerKind: store.ScheduleTriggerCron,
				ScheduledAt: prevElig,
				EndedAt:     &ended,
				Status:      store.ScheduleRunMissed,
				Summary:     summary,
				Unread:      false,
				CreatedAt:   now,
			})
		}
		if _, _, err := d.enqueueScheduleRun(ctx, sc, chosen, kind, now); err != nil {
			log.Printf("schedule %s enqueue: %v", sc.ID, err)
			return
		}
	}

	next := parsed.Next(now, loc)
	var nextPtr *time.Time
	if !next.IsZero() {
		nextPtr = &next
	}
	if err := d.store.AdvanceScheduleNext(sc.ID, nextPtr, now); err != nil {
		log.Printf("schedule %s advance next: %v", sc.ID, err)
	}
	if expCount > 0 || eligCount > 0 {
		d.emitEvent("schedule", "updated", sc.ID, 0)
		d.pruneOldScheduleRuns(sc.ID)
	}
}

func (d *Daemon) enqueueScheduleRun(_ context.Context, sc store.Schedule, scheduledAt time.Time, kind string, now time.Time) (store.ScheduleRun, bool, error) {
	active, err := d.store.ActiveScheduleRuns(sc.ID)
	if err != nil {
		return store.ScheduleRun{}, false, err
	}
	var inFlight []store.ScheduleRun
	var queued []store.ScheduleRun
	for _, r := range active {
		if store.ScheduleRunInFlight(r.Status) {
			inFlight = append(inFlight, r)
		} else if r.Status == store.ScheduleRunQueued {
			queued = append(queued, r)
		}
	}
	isManual := kind == store.ScheduleTriggerManual || kind == store.ScheduleTriggerTest
	if len(inFlight) > 0 && !isManual {
		switch normalizeOverlap(sc.OverlapPolicy) {
		case store.ScheduleOverlapSkip:
			ended := now
			run := store.ScheduleRun{
				ID:          store.NewID("sr_"),
				ScheduleID:  sc.ID,
				TriggerKind: kind,
				ScheduledAt: scheduledAt,
				EndedAt:     &ended,
				Status:      store.ScheduleRunMissed,
				Summary:     "Skipped because previous run is still active.",
				CreatedAt:   now,
			}
			_, _ = d.store.AddScheduleRun(run)
			return run, false, nil
		case store.ScheduleOverlapQueue:
			if len(queued) > 0 {
				return queued[0], false, nil
			}
		}
	}

	// 先认领新槽位成功，再执行 cancel_prev 副作用（防止旧槽重复命中把原运行误杀）
	run := store.ScheduleRun{
		ID:          store.NewID("sr_"),
		ScheduleID:  sc.ID,
		TriggerKind: kind,
		ScheduledAt: scheduledAt,
		Status:      store.ScheduleRunQueued,
		CreatedAt:   now,
	}
	ok, err := d.store.AddScheduleRun(run)
	if err != nil {
		return store.ScheduleRun{}, false, err
	}
	if !ok {
		return run, false, nil
	}
	if len(inFlight) > 0 && !isManual && normalizeOverlap(sc.OverlapPolicy) == store.ScheduleOverlapCancelPrev {
		for _, prev := range inFlight {
			d.cancelScheduleRun(prev, now, "Canceled by newer scheduled run.")
		}
	}
	return run, true, nil
}

// cancelScheduleRunCore 原子将活跃 run 转为已取消终态并重读最新 task_id，返回待关闭的 worker ID（不在持 sched.mu 期间关终端）。
func (d *Daemon) cancelScheduleRunCore(run store.ScheduleRun, now time.Time, reason string) (workerToClose string, canceled bool) {
	won, err := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunQueued, store.ScheduleRunPrechecking, store.ScheduleRunRunning}, store.ScheduleRun{
		EndedAt: &now,
		Status:  store.ScheduleRunFailed,
		Summary: reason,
		Unread:  false,
	})
	if err != nil || !won {
		return "", false
	}
	// 重读已落库记录，避免 prechecking -> running 瞬间并发绑定的 task_id 被旧快照遗漏导致孤儿终端。
	if fresh, ferr := d.store.ScheduleRun(run.ID); ferr == nil {
		run = fresh
	}
	d.cancelInFlightRun(run.ID)
	if run.TaskID != "" {
		if t, err := d.store.Task(run.TaskID); err == nil {
			_, _ = d.store.FinishTask(t.ID, store.TaskStopped, reason, "", now)
			_ = d.store.ClearScheduleSessionIfWorker(run.ScheduleID, t.Worker, now)
			workerToClose = t.Worker
		}
	}
	return workerToClose, true
}

func (d *Daemon) cancelScheduleRun(run store.ScheduleRun, now time.Time, reason string) {
	workerToClose, canceled := d.cancelScheduleRunCore(run, now, reason)
	if !canceled {
		return
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", run.ScheduleID, 0)
	if workerToClose != "" {
		go func(wid, sid string) {
			d.perms.CancelTerminal(wid)
			if s := d.liveSession(wid); s != nil {
				d.closeSession(s, 2*time.Second)
			}
			d.maybePruneScheduleWorktrees(sid)
		}(workerToClose, run.ScheduleID)
	} else {
		d.maybePruneScheduleWorktrees(run.ScheduleID)
	}
	d.pruneOldScheduleRuns(run.ScheduleID)
}

func (d *Daemon) dispatchQueuedRuns(ctx context.Context, sc store.Schedule) {
	active, err := d.store.ActiveScheduleRuns(sc.ID)
	if err != nil || len(active) == 0 {
		return
	}
	var next *store.ScheduleRun
	for i := range active {
		if store.ScheduleRunInFlight(active[i].Status) {
			return
		}
		if active[i].Status == store.ScheduleRunQueued && next == nil {
			next = &active[i]
		}
	}
	if next == nil {
		return
	}
	run := *next
	// 在异步执行里先取得 handoff 写门禁再 CAS 占槽；此处用内存 inFlight 占位避免同一 queued 被重复拉起
	d.sched.runMu.Lock()
	if d.sched.inFlight == nil {
		d.sched.inFlight = map[string]context.CancelFunc{}
	}
	if _, busy := d.sched.inFlight[run.ID]; busy {
		d.sched.runMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	d.sched.inFlight[run.ID] = cancel
	d.sched.runMu.Unlock()

	go d.executeScheduleRun(runCtx, cancel, sc, run)
}

func (d *Daemon) executeScheduleRun(runCtx context.Context, cancel context.CancelFunc, sc store.Schedule, run store.ScheduleRun) {
	defer func() {
		cancel()
		d.clearRunCancel(run.ID)
	}()

	// 先纳入 handoff 退出/交接门禁；若交接已开始返回 busy，保持 queued 留给新 daemon 接续，绝不误记失败
	opCtx, finish, opErr := d.beginWorkspaceOperation(runCtx)
	if opErr != nil {
		return
	}
	defer finish()

	now := d.schedNow()
	claimed, err := d.store.ClaimQueuedScheduleRun(run.ID, now)
	if err != nil || !claimed {
		return
	}
	run.Status = store.ScheduleRunPrechecking
	run.StartedAt = &now

	// 给 precheck + setup 施加单次运行总超时截止
	totalLimit := time.Duration(normalizeTimeoutSec(sc.TimeoutSec)) * time.Second
	opCtx, opCancel := context.WithTimeout(opCtx, totalLimit)
	defer opCancel()

	proj, err := d.store.FindProject(sc.ProjectID)
	if err != nil {
		d.failScheduleRun(sc, run, fmt.Sprintf("project not found: %v", err))
		return
	}

	// 0. 若绑定了全局机器人，实时回查最新机器人配置（机器人被删时 fail-closed，绝不降级裸跑）；
	// 并在创建任何工作区前校验 agent 配置与硬只读能力，避免无效配置残留 worktree。
	effective := sc
	var botPtr *store.Bot
	var botSoul string
	var botMem string
	if sc.BotID != "" {
		r, rerr := d.store.Bot(sc.BotID)
		if rerr != nil {
			d.failScheduleRun(sc, run, fmt.Sprintf("bound bot %q not found", sc.BotID))
			return
		}
		botPtr = &r
		botSoul = d.botSoulText(r.ID)
		botMem = d.botMemorySection(r.ID)
		effective.Permission = cmp.Or(r.Permission, store.BotPermAsk)
		effective.Sandbox = r.Sandbox
		if ag := agent.NormalizeName(r.Agent); ag != "" {
			effective.Agent = ag
		} else if effective.Agent == "" || effective.Agent == store.ScheduleAgentShell {
			picked, perr := d.pickDefaultMemberAgentFor(effective.Permission)
			if perr != nil {
				d.failScheduleRun(sc, run, perr.Error())
				return
			}
			effective.Agent = picked
		}
		effective.Model = r.Model
		effective.Effort = r.Effort
		if effective.Permission == store.SchedulePermReadOnly && !agent.SupportsHardReadOnly(effective.Agent) {
			d.failScheduleRun(sc, run, fmt.Sprintf("%s does not support strict read-only mode", effective.Agent))
			return
		}
	}
	if d.sched.launch == nil {
		if err := d.validateScheduleAgent(effective); err != nil {
			d.failScheduleRun(sc, run, err.Error())
			return
		}
	}

	// 1. Precheck 门控：仅对定时/补跑触发执行；manual 与 test 故意绕过以便验证
	isScheduled := run.TriggerKind == store.ScheduleTriggerCron || run.TriggerKind == store.ScheduleTriggerCatchup
	if isScheduled && strings.TrimSpace(sc.PrecheckCmd) != "" {
		dir, preWS, derr := d.precheckDir(proj, sc)
		if derr != nil {
			d.failScheduleRun(sc, run, derr.Error())
			return
		}
		preSec := normalizePrecheckSec(sc.PrecheckSec)
		exitCode, out, outcome, preErr := runSchedulePrecheck(opCtx, dir, sc.PrecheckCmd, d.scheduleShellEnv(sc, run, preWS), preSec)
		run.PrecheckExit = &exitCode
		run.PrecheckOut = out
		if runCtx.Err() != nil {
			// 已被 cancel_prev、外部超时强停或 daemon 停止取消
			return
		}
		if errors.Is(opCtx.Err(), context.DeadlineExceeded) {
			d.failScheduleRun(sc, run, formatPrecheckFailure(int(totalLimit/time.Second), exitCode, out, precheckTimedOut, preErr))
			return
		}
		switch outcome {
		case precheckSkipped:
			endNow := d.schedNow()
			skipMsg := fmt.Sprintf("Precheck exited with code %d; skipped agent run.", exitCode)
			if sc.Agent == store.ScheduleAgentShell {
				skipMsg = fmt.Sprintf("Precheck exited with code %d; skipped script run.", exitCode)
			}
			won, _ := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunPrechecking}, store.ScheduleRun{
				EndedAt:      &endNow,
				Status:       store.ScheduleRunSkippedPrecheck,
				PrecheckExit: &exitCode,
				PrecheckOut:  out,
				Summary:      skipMsg,
				Unread:       false,
			})
			if won {
				_ = d.store.SetScheduleLastRun(sc.ID, endNow, endNow)
				d.taskNotify()
				d.emitEvent("schedule", "updated", sc.ID, 0)
				d.pruneOldScheduleRuns(sc.ID)
				d.schedKick()
			}
			return
		case precheckFailed, precheckTimedOut:
			d.failScheduleRun(sc, run, formatPrecheckFailure(preSec, exitCode, out, outcome, preErr))
			return
		}
	}

	// 2. 准备目标工作区（默认 new-per-run 独立 Worktree；标记 OwnedWorkspace=true 才允许后续自动清理）
	w, ownedWS, err := d.resolveScheduleWorkspace(opCtx, proj, sc, run)
	if err != nil {
		if runCtx.Err() != nil {
			return
		}
		d.failScheduleRun(sc, run, fmt.Sprintf("workspace setup failed: %v", err))
		return
	}
	run.WorkspaceID = w.ID
	run.OwnedWorkspace = ownedWS

	// 纯脚本模式：直接以独立进程组运行 /bin/sh -c，不拉起 Agent 终端，完整复用 Worktree 隔离、硬超时与收件箱
	if sc.Agent == store.ScheduleAgentShell {
		d.executeScheduleShellRun(opCtx, runCtx, sc, run, w, ownedWS, totalLimit)
		return
	}

	// 3. 准备 memory.md（若开启）
	memPath := ""
	if sc.UseMemory {
		memPath = d.scheduleMemoryPath(sc.ID)
		if err := os.MkdirAll(filepath.Dir(memPath), 0o700); err != nil {
			log.Printf("schedule memory mkdir: %v", err)
		}
	}

	// 4. 若开启会话复用，在拿 handoff 锁前先做无锁预检（避免在读锁内读磁盘上下文日志）
	reuseSess, nextReuseRuns, rotatedIdleWorker := d.reusableScheduleSession(sc, effective, w)

	// 5. 构造 Task 与只读环境，并在 handoff.startMu.RLock() 内原子完成启动/复用+绑库
	startNow := d.schedNow()
	t := store.Task{
		ID:          store.NewID("k_"),
		Title:       fmt.Sprintf("[Schedule] %s", effective.Name),
		Spec:        effective.Prompt,
		WorkspaceID: w.ID,
		Agent:       effective.Agent,
		BotID:       effective.BotID,
		Permission:  effective.Permission,
		Sandbox:     agent.EffectivePolicy(effective.Permission, effective.Sandbox, "", "", "").Sandbox,
		Model:       effective.Model,
		Effort:      effective.Effort,
		Fast:        effective.Fast,
		Status:      store.TaskRunning,
		CreatedAt:   startNow,
	}
	prompt := scheduleWorkerPromptWithBot(effective, run, t, w, memPath, botPtr, botSoul, botMem)
	env := scheduleLaunchEnv(effective, run, t, memPath)

	d.handoff.startMu.RLock()
	// 启动前复核 run 仍处于 prechecking（防止 cancel_prev 之后复活）
	curRun, rerr := d.store.ScheduleRun(run.ID)
	if rerr != nil || curRun.Status != store.ScheduleRunPrechecking || runCtx.Err() != nil || d.exiting.Load() || d.stopping.Load() {
		d.handoff.startMu.RUnlock()
		if ownedWS {
			go d.cleanupOwnedWorkspace(w.ID)
		}
		return
	}

	// 在锁内复核复用终端依然存活、空闲且未脱离/重启，再经单事务原子绑定轮次与任务；
	// 若人类刚好在并发窗口调用 DetachWorkerTerminal 清掉 session_worker，bound=false 时无缝降级为新建只读会话。
	if reuseSess != nil && d.canReuseSessionLocked(reuseSess, effective, w) {
		t.Worker = reuseSess.ID
		bound, stillPrechecking, berr := d.store.BindScheduleReuseTask(sc.ID, run.ID, reuseSess.ID, t, w.ID, run.PrecheckExit, run.PrecheckOut, nextReuseRuns, startNow)
		if berr != nil {
			d.handoff.startMu.RUnlock()
			d.failScheduleRun(sc, run, fmt.Sprintf("bind reuse task failed: %v", berr))
			return
		}
		if !stillPrechecking {
			d.handoff.startMu.RUnlock()
			return
		}
		if bound {
			d.handoff.startMu.RUnlock()
			run.TaskID = t.ID
			reuseSess.markSchedTurnOwned(true)
			reusePrompt := scheduleReusePromptWithBot(effective, run, t, memPath, nextReuseRuns, d.scheduleReuseCap(), botPtr, botMem)
			if err := d.deliverScheduleReusePrompt(reuseSess, effective, run, t, reusePrompt, startNow); err != nil {
				reuseSess.markSchedTurnOwned(false)
				_, _ = d.store.FinishTask(t.ID, store.TaskFailed, err.Error(), "", d.schedNow())
				_ = d.store.ClearScheduleSessionIfWorker(sc.ID, reuseSess.ID, d.schedNow())
				d.failScheduleRun(sc, run, fmt.Sprintf("deliver to reused session failed: %v", err))
				return
			}
			_ = d.store.SetScheduleLastRun(sc.ID, startNow, startNow)
			d.taskNotify()
			d.emitEvent("schedule", "updated", sc.ID, 0)
			return
		}
		t.Worker = ""
	}

	var s *session
	if d.sched.launch != nil {
		s, err = d.sched.launch(w, effective, run, prompt, env...)
	} else {
		m := scheduleAgentModel(effective)
		if m.Permission == agent.PermissionReadOnly {
			m.NotesDir = d.scheduleNotesDir(w, effective.ID)
		}
		s, err = d.startAgentLockedWithBot(w, "", effective.Agent, m, prompt, 0, 0, effective.BotID, env...)
	}
	if err != nil {
		d.handoff.startMu.RUnlock()
		if ownedWS {
			go d.cleanupOwnedWorkspace(w.ID)
		}
		d.failScheduleRun(sc, run, fmt.Sprintf("launch agent failed: %v", err))
		return
	}
	t.Worker = s.ID
	s.markSchedTurnOwned(true)
	if err := d.store.AddTask(t); err != nil {
		d.handoff.startMu.RUnlock()
		d.closeSession(s, 2*time.Second)
		if ownedWS {
			go d.cleanupOwnedWorkspace(w.ID)
		}
		d.failScheduleRun(sc, run, fmt.Sprintf("record task failed: %v", err))
		return
	}
	marked, merr := d.store.MarkScheduleRunRunning(run.ID, t.ID, w.ID, ownedWS, run.PrecheckExit, run.PrecheckOut)
	d.handoff.startMu.RUnlock()
	if merr != nil || !marked {
		// 恰好被取消或超时抢先终结，立即回收 worker 终端
		d.closeSession(s, 2*time.Second)
		_, _ = d.store.FinishTask(t.ID, store.TaskStopped, "canceled during launch", "", d.schedNow())
		return
	}
	run.TaskID = t.ID
	if effective.SessionMode == store.ScheduleSessionReuse && effective.WorkspaceMode == store.ScheduleWSExisting {
		_ = d.store.SetScheduleSession(sc.ID, s.ID, 1, startNow)
		if rotatedIdleWorker != "" && rotatedIdleWorker != s.ID {
			go d.reclaimRotatedScheduleSession(rotatedIdleWorker)
		}
	}

	_ = d.store.SetScheduleLastRun(sc.ID, startNow, startNow)
	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)
}

func scheduleAgentModel(sc store.Schedule) agent.Model {
	eff := agent.EffectivePolicy(mapSchedulePermission(sc.Permission), sc.Sandbox, "", "", "")
	return agent.Model{
		Name:       sc.Model,
		Effort:     sc.Effort,
		Fast:       sc.Fast,
		Worker:     true,
		Permission: eff.Permission,
		Sandbox:    eff.Sandbox,
	}
}

func scheduleLaunchEnv(sc store.Schedule, run store.ScheduleRun, t store.Task, memPath string) []string {
	env := []string{
		"POSSE_TASK_ID=" + t.ID,
		"POSSE_SCHEDULE_ID=" + sc.ID,
		"POSSE_SCHEDULE_RUN_ID=" + run.ID,
	}
	if sc.BotID != "" {
		env = append(env, "POSSE_BOT_ID="+sc.BotID)
	}
	if memPath != "" {
		env = append(env, "POSSE_SCHEDULE_MEMORY="+memPath)
	}
	eff := agent.EffectivePolicy(mapSchedulePermission(sc.Permission), sc.Sandbox, "", "", "")
	env = append(env, "POSSE_SANDBOX="+eff.Sandbox)
	// P0-1：Claude 与 Antigravity 的硬只读钩子依赖 POSSE_READONLY=1 激活
	if eff.Permission == agent.PermissionReadOnly {
		env = append(env, "POSSE_READONLY=1")
	}
	return env
}

func (d *Daemon) executeScheduleShellRun(opCtx, runCtx context.Context, sc store.Schedule, run store.ScheduleRun, w store.Workspace, ownedWS bool, totalLimit time.Duration) {
	startNow := d.schedNow()
	d.handoff.startMu.RLock()
	curRun, rerr := d.store.ScheduleRun(run.ID)
	if rerr != nil || curRun.Status != store.ScheduleRunPrechecking || runCtx.Err() != nil || d.exiting.Load() || d.stopping.Load() {
		d.handoff.startMu.RUnlock()
		if ownedWS {
			go d.cleanupOwnedWorkspace(w.ID)
		}
		return
	}
	marked, merr := d.store.MarkScheduleRunRunning(run.ID, "", w.ID, ownedWS, run.PrecheckExit, run.PrecheckOut)
	d.handoff.startMu.RUnlock()
	if merr != nil || !marked {
		if ownedWS {
			go d.cleanupOwnedWorkspace(w.ID)
		}
		return
	}
	_ = d.store.SetScheduleLastRun(sc.ID, startNow, startNow)
	d.taskNotify()

	exitCode, out, _ := runShellCommand(opCtx, w.Path, sc.Prompt, d.scheduleShellEnv(sc, run, w), schedMaxShellOut)
	if runCtx.Err() != nil {
		// 已被 cancel_prev、timeoutScheduleRun 或 daemon 停止取消，不覆盖终态
		if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
			go d.pruneScheduleWorktrees(sc)
		}
		return
	}

	endNow := d.schedNow()
	nextStatus := store.ScheduleRunFailed
	unread := true
	summary := ""
	report := ""

	switch {
	case errors.Is(opCtx.Err(), context.DeadlineExceeded):
		nextStatus = store.ScheduleRunTimedOut
		summary = fmt.Sprintf("Timed out after %s and stopped automatically.", totalLimit)
		report = strings.TrimSpace(out)
	case exitCode == 0:
		trimmed := strings.TrimSpace(out)
		isSilent := trimmed == "" || isNoReportSummary(trimmed)
		if isSilent && run.WorkspaceID != "" {
			if d.scheduleWorkspaceDirtyOrUnknown(run.WorkspaceID) {
				isSilent = false
			}
		}
		if isSilent {
			nextStatus = store.ScheduleRunSilentOK
			unread = false
			if trimmed != "" {
				summary = firstLineSummary(trimmed, 200)
				if trimmed != summary {
					report = trimmed
				}
			} else {
				summary = "Script exited with code 0 (silent)."
			}
		} else {
			nextStatus = store.ScheduleRunNeedsReview
			unread = true
			if trimmed == "" {
				summary = "Workspace has uncommitted changes to review."
			} else {
				summary, report = summarizeShellOutput(trimmed, 0)
			}
		}
	default:
		nextStatus = store.ScheduleRunFailed
		unread = true
		summary, report = summarizeShellOutput(out, exitCode)
	}

	won, err := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunRunning}, store.ScheduleRun{
		EndedAt:        &endNow,
		Status:         nextStatus,
		WorkspaceID:    run.WorkspaceID,
		OwnedWorkspace: run.OwnedWorkspace,
		PrecheckExit:   run.PrecheckExit,
		PrecheckOut:    run.PrecheckOut,
		Summary:        summary,
		Report:         report,
		Unread:         unread,
	})
	if err != nil || !won {
		return
	}
	_ = d.store.SetScheduleLastRun(sc.ID, endNow, endNow)
	run.Status = nextStatus
	run.EndedAt = &endNow
	run.Summary = summary
	run.Report = report
	run.Unread = unread
	if unread {
		d.bumpScheduleUnreadGen()
		d.archiveSupersededScheduleRuns(sc.ID, run)
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)
	if nextStatus == store.ScheduleRunNeedsReview || nextStatus == store.ScheduleRunFailed || nextStatus == store.ScheduleRunTimedOut {
		d.notifyScheduleRun(sc, run, true)
	}
	if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
		go d.pruneScheduleWorktrees(sc)
	}
	d.pruneOldScheduleRuns(sc.ID)
	d.schedKick()
}

func (d *Daemon) scheduleShellEnv(sc store.Schedule, run store.ScheduleRun, w store.Workspace) []string {
	overrides := map[string]string{
		"GIT_TRACE2_EVENT":       "0",
		"POSSE_HOME":             d.cfg.Home,
		"POSSE_SOCKET":           SocketPath(d.cfg.Home),
		"POSSE_WORKSPACE_ID":     w.ID,
		"POSSE_SCHEDULE_ID":      sc.ID,
		"POSSE_SCHEDULE_RUN_ID":  run.ID,
		"POSSE_SCHEDULE_TRIGGER": run.TriggerKind,
	}
	binDir := filepath.Join(d.cfg.Home, "bin")
	base := os.Environ()
	out := make([]string, 0, len(base)+len(overrides)+1)
	sawPath := false
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if k == "PATH" {
			sawPath = true
			if v == "" {
				out = append(out, "PATH="+binDir)
			} else if !strings.HasPrefix(v, binDir+string(os.PathListSeparator)) {
				out = append(out, "PATH="+binDir+string(os.PathListSeparator)+v)
			} else {
				out = append(out, kv)
			}
			continue
		}
		if _, skip := overrides[k]; skip {
			continue
		}
		out = append(out, kv)
	}
	if !sawPath {
		out = append(out, "PATH="+binDir)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func firstLineSummary(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if len(s) > maxLen {
		// 按 rune 截断避免切碎 UTF-8 字符
		var b strings.Builder
		for _, r := range s {
			if b.Len()+len(string(r)) > maxLen-3 {
				break
			}
			b.WriteRune(r)
		}
		return b.String() + "..."
	}
	return s
}

func summarizeShellOutput(out string, exitCode int) (summary, report string) {
	trimmed := strings.TrimSpace(out)
	if exitCode == 0 {
		summary = firstLineSummary(trimmed, 220)
		if trimmed != summary {
			report = trimmed
		}
		return summary, report
	}
	if trimmed == "" {
		return fmt.Sprintf("Script exited with code %d.", exitCode), ""
	}
	first := firstLineSummary(trimmed, 180)
	summary = fmt.Sprintf("Script exited with code %d: %s", exitCode, first)
	if trimmed != first {
		report = trimmed
	}
	return summary, report
}

func normalizeScheduleAgent(name string) string {
	if strings.EqualFold(strings.TrimSpace(name), store.ScheduleAgentShell) {
		return store.ScheduleAgentShell
	}
	return agent.NormalizeName(name)
}

func isValidScheduleAgent(ag string) bool {
	return ag == store.ScheduleAgentShell || slices.Contains(agent.Known, ag)
}

func allowedScheduleAgents() string {
	all := make([]string, 0, len(agent.Known)+1)
	all = append(all, agent.Known...)
	all = append(all, store.ScheduleAgentShell)
	return strings.Join(all, ", ")
}

func (d *Daemon) validateScheduleAgent(sc store.Schedule) error {
	if sc.Agent == store.ScheduleAgentShell {
		return nil
	}
	if !slices.Contains(agent.Known, sc.Agent) {
		return rpc.Errorf(rpc.CodeBadRequest, "unsupported agent %q (%s)", sc.Agent, allowedScheduleAgents())
	}
	if normalizePerm(sc.Permission) == store.SchedulePermReadOnly && !agent.SupportsHardReadOnly(sc.Agent) {
		return rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", sc.Agent)
	}
	if err := d.checkEnabled(sc.Agent); err != nil {
		return err
	}
	if !d.agentInstalled(sc.Agent) {
		return rpc.Errorf(rpc.CodeBadRequest, "%s is not installed on this host", sc.Agent)
	}
	return d.validateLaunchConfig(sc.Agent, agent.Model{Name: sc.Model, Effort: sc.Effort, Fast: sc.Fast}, "")
}

func (d *Daemon) precheckDir(proj store.Project, sc store.Schedule) (string, store.Workspace, error) {
	if sc.WorkspaceID != "" {
		w, err := d.store.Workspace(sc.WorkspaceID)
		if err != nil {
			return "", store.Workspace{}, fmt.Errorf("configured workspace %s no longer exists", sc.WorkspaceID)
		}
		return w.Path, w, nil
	}
	return proj.Path, store.Workspace{ProjectID: proj.ID, Path: proj.Path}, nil
}

func (d *Daemon) failScheduleRun(sc store.Schedule, run store.ScheduleRun, reason string) {
	now := d.schedNow()
	won, err := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunQueued, store.ScheduleRunPrechecking, store.ScheduleRunRunning}, store.ScheduleRun{
		EndedAt:        &now,
		Status:         store.ScheduleRunFailed,
		TaskID:         run.TaskID,
		WorkspaceID:    run.WorkspaceID,
		OwnedWorkspace: run.OwnedWorkspace,
		PrecheckExit:   run.PrecheckExit,
		PrecheckOut:    run.PrecheckOut,
		Summary:        reason,
		Unread:         true,
	})
	if err != nil || !won {
		return
	}
	_ = d.store.SetScheduleLastRun(sc.ID, now, now)
	run.Status = store.ScheduleRunFailed
	run.EndedAt = &now
	run.Summary = reason
	run.Unread = true
	d.bumpScheduleUnreadGen()
	d.archiveSupersededScheduleRuns(sc.ID, run)
	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.notifyScheduleRun(sc, run, true)
	d.pruneOldScheduleRuns(sc.ID)
	d.schedKick()
}

// onScheduleTaskEnded 在 taskDone / taskClose / workerGone 时用 CAS 把执行结果回流到关联的 schedule_run。
func (d *Daemon) onScheduleTaskEnded(taskID, taskStatus, summary, report string, silent bool) {
	if d.store == nil || taskID == "" {
		return
	}
	run, err := d.store.ScheduleRunByTask(taskID)
	if err != nil || !store.ScheduleRunActive(run.Status) {
		return
	}
	sc, err := d.store.Schedule(run.ScheduleID)
	if err != nil {
		return
	}
	now := d.schedNow()
	sum := strings.TrimSpace(summary)
	nextStatus := store.ScheduleRunFailed
	unread := true

	switch taskStatus {
	case store.TaskDone:
		isSilent := silent || isNoReportSummary(sum)
		// 静默判定：若工作区（含多仓工作区）存在任意未提交改动或无法核实干净状态，强制进入待审阅
		if isSilent && run.WorkspaceID != "" {
			if dirtyOrErr := d.scheduleWorkspaceDirtyOrUnknown(run.WorkspaceID); dirtyOrErr {
				isSilent = false
			}
		}
		if isSilent {
			nextStatus = store.ScheduleRunSilentOK
			unread = false
		} else {
			nextStatus = store.ScheduleRunNeedsReview
			unread = true
		}
	case store.TaskStopped:
		// 用户主动关闭运行中的任务，视为已处理，不再标未读或重复推送失败提醒
		nextStatus = store.ScheduleRunFailed
		unread = false
	default:
		nextStatus = store.ScheduleRunFailed
		unread = true
	}

	// 若手机端正停留在对应 worker 的终端/对话页观看本轮完成，直接按已读结算，避免边看边完成残留未读红点
	if unread && run.TaskID != "" {
		if t, terr := d.store.Task(run.TaskID); terr == nil && t.Worker != "" {
			if s := d.liveSession(t.Worker); s != nil && s.hasViewers() {
				unread = false
			}
		}
	}

	won, err := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunPrechecking, store.ScheduleRunRunning}, store.ScheduleRun{
		EndedAt:        &now,
		Status:         nextStatus,
		TaskID:         run.TaskID,
		WorkspaceID:    run.WorkspaceID,
		OwnedWorkspace: run.OwnedWorkspace,
		Summary:        sum,
		Report:         report,
		Unread:         unread,
	})
	if err != nil || !won {
		return
	}

	run.Status = nextStatus
	run.EndedAt = &now
	run.Summary = sum
	run.Report = report
	run.Unread = unread
	if unread {
		d.bumpScheduleUnreadGen()
		d.archiveSupersededScheduleRuns(sc.ID, run)
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", sc.ID, 0)

	// 静默结案或用户主动停止时抑制随后的单次 working->idle 幽灵未读铃铛，不误伤用户后续接手会话。
	if !unread && run.TaskID != "" {
		if t, terr := d.store.Task(run.TaskID); terr == nil && t.Worker != "" {
			if s := d.liveSession(t.Worker); s != nil {
				s.markSchedSuppressIdle()
			}
		}
	}

	// 团队飞书卡片与个人端 viewer 已读状态解耦；仅用户主动停止（TaskStopped）不发失败告警。
	if nextStatus == store.ScheduleRunNeedsReview || (nextStatus == store.ScheduleRunFailed && taskStatus != store.TaskStopped) {
		d.notifyScheduleRun(sc, run, true)
	}
	// 静默完成后自动释放调度专属 worker 终端，避免终端与临时 worktree 长期滞留无法回收；
	// 3 秒回调内重查最新 Schedule.SessionWorker，消除首轮极快 silent_ok 与 SetScheduleSession 落库的先后竞态。
	if nextStatus == store.ScheduleRunSilentOK && run.TaskID != "" {
		if t, terr := d.store.Task(run.TaskID); terr == nil && t.Worker != "" {
			workerID := t.Worker
			schedID := sc.ID
			wsMode := sc.WorkspaceMode
			time.AfterFunc(3*time.Second, func() {
				if latest, lerr := d.store.Schedule(schedID); lerr == nil &&
					latest.SessionMode == store.ScheduleSessionReuse && latest.SessionWorker == workerID {
					return
				}
				if s := d.liveSession(workerID); s != nil {
					d.closeSession(s, 2*time.Second)
				}
				if wsMode == store.ScheduleWSNewPerRun {
					d.pruneScheduleWorktrees(sc)
				}
			})
		}
	} else if sc.WorkspaceMode == store.ScheduleWSNewPerRun {
		go d.pruneScheduleWorktrees(sc)
	}
	d.pruneOldScheduleRuns(sc.ID)
	d.schedKick()
}

func (d *Daemon) scheduleWorkspaceDirtyOrUnknown(workspaceID string) bool {
	w, err := d.store.Workspace(workspaceID)
	if err != nil {
		return false
	}
	if w.Kind != "worktree" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if len(w.Repos) > 0 {
		for _, r := range w.Repos {
			entries, derr := repoDirtyEntries(ctx, w, r)
			if derr != nil || len(entries) > 0 {
				return true
			}
		}
		return false
	}
	out, derr := gitx.Dirty(ctx, w.Path)
	return derr != nil || strings.TrimSpace(out) != ""
}

func isNoReportSummary(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	return u == "NO_REPORT" || strings.HasPrefix(u, "NO_REPORT:") || strings.HasPrefix(u, "NO_REPORT ")
}

func (d *Daemon) resolveScheduleWorkspace(ctx context.Context, proj store.Project, sc store.Schedule, run store.ScheduleRun) (store.Workspace, bool, error) {
	var baseWS store.Workspace
	if sc.WorkspaceID != "" {
		w, err := d.store.Workspace(sc.WorkspaceID)
		if err != nil {
			// 显式指定的工作区已移除时绝不悄悄退回 main
			return store.Workspace{}, false, fmt.Errorf("configured workspace %s no longer exists", sc.WorkspaceID)
		}
		baseWS = w
	} else {
		ws, err := d.store.Workspaces(proj.ID)
		if err != nil {
			return store.Workspace{}, false, err
		}
		for _, w := range ws {
			if w.Kind == "main" {
				baseWS = w
				break
			}
		}
		if baseWS.ID == "" && len(ws) > 0 {
			baseWS = ws[0]
		}
	}
	if sc.WorkspaceMode == store.ScheduleWSExisting {
		if baseWS.ID == "" {
			return store.Workspace{}, false, fmt.Errorf("no workspace found in project %s", proj.Name)
		}
		return baseWS, false, nil
	}
	// 支持单仓 git 项目，以及带 Repos 的多仓工作区
	var repos []string
	for _, r := range baseWS.Repos {
		repos = append(repos, r.Path)
	}
	if proj.Kind != "git" && len(repos) == 0 {
		return store.Workspace{}, false, fmt.Errorf("project %s is not a git repository; switch workspace mode to existing", proj.Name)
	}

	// 追加随机 4 字节 hex 避免与用户已有分支重名（gitx.AddWorktree 会检出同名旧分支）
	slug := scheduleSlug(sc.Name)
	randTag := store.NewID("")
	name := fmt.Sprintf("sched-%s-%s-%s", slug, run.ScheduledAt.Local().Format("0102-1504"), randTag)
	base := strings.TrimSpace(sc.BaseBranch)
	if base == "" && baseWS.Branch != "" {
		base = baseWS.Branch
	}
	nw, setupRes, err := d.createWorkspace(ctx, proj, workspaceCreateParams{
		Name:  name,
		Mode:  "worktree",
		Base:  base,
		Repos: repos,
	})
	if err != nil {
		return store.Workspace{}, false, err
	}
	if setupRes != nil && !setupRes.OK {
		d.cleanupOwnedWorkspace(nw.ID)
		return store.Workspace{}, false, fmt.Errorf("workspace setup script failed: %s", strings.TrimSpace(setupRes.Output))
	}
	return nw, true, nil
}

func (d *Daemon) cleanupOwnedWorkspace(wsID string) {
	if wsID == "" {
		return
	}
	raw, _ := json.Marshal(workspaceRmParams{Workspace: wsID, DeleteBranch: true})
	_, _ = d.workspaceRm(context.Background(), raw)
}

// pruneScheduleWorktrees 只清理 owned_workspace=1（由调度器专属新建）且超出 KeepWorktrees 上限的旧 worktree；
// 保护依据完全与工作区和任务真实状态绑定（活跃运行/任务、活跃终端、未提交改动、未合并提交），
// 与未读提醒状态解耦，确保自动已读后不会误删尚未处理完的临时 worktree。
func (d *Daemon) pruneScheduleWorktrees(sc store.Schedule) {
	if d.store == nil || sc.WorkspaceMode != store.ScheduleWSNewPerRun {
		return
	}
	keep := normalizeKeepWorktrees(sc.KeepWorktrees)
	wsIDs, err := d.store.OwnedScheduleWorkspaces(sc.ID)
	if err != nil {
		return
	}
	kept := 0
	for _, wsID := range wsIDs {
		w, err := d.store.Workspace(wsID)
		if err != nil || w.Kind != "worktree" {
			continue
		}
		if kept < keep {
			kept++
			continue
		}
		blocked, berr := d.store.ScheduleWorkspaceBlocked(wsID)
		if berr != nil || blocked {
			continue
		}
		if d.runningIn(wsID) > 0 {
			continue
		}
		checkCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		protected := d.scheduleWorktreeHasUnpreservedChanges(checkCtx, w)
		cancel()
		if protected {
			continue
		}
		// 非强制移除：双重兜底，若并发产生未提交改动或分支未合并，workspaceRm 返回 conflict 自动跳过
		raw, _ := json.Marshal(workspaceRmParams{Workspace: wsID, DeleteBranch: true})
		_, _ = d.workspaceRm(context.Background(), raw)
	}
}

// scheduleWorktreeHasUnpreservedChanges 检查专属 worktree 是否存在未提交改动、未合并提交或无法核实的异常状态（fail-closed）。
// 同时核对分支已合入源仓库当前 HEAD，避免主仓检出在落后分支时 workspaceRm 先删目录、后 git branch -d 失败留下残缺记录。
func (d *Daemon) scheduleWorktreeHasUnpreservedChanges(ctx context.Context, w store.Workspace) bool {
	if w.Kind != "worktree" {
		return true
	}
	if len(w.Repos) > 0 {
		for _, r := range w.Repos {
			dir := repoDir(w.Path, r.Path)
			rBase := scheduleEffectiveBase(ctx, r.Source, r.Base)
			if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
				if w.Branch != "" && rBase != "" && (d.branchHasUnmergedCommits(ctx, r.Source, w.Branch, rBase) || d.branchHasUnmergedCommits(ctx, r.Source, w.Branch, "HEAD")) {
					return true
				}
				continue
			}
			if out, err := repoDirty(ctx, w, r); err != nil || strings.TrimSpace(out) != "" {
				return true
			}
			if rBase == "" {
				return true
			}
			if n, err := gitx.UnmergedCommits(ctx, dir, rBase, "HEAD"); err != nil || n > 0 {
				return true
			}
			if w.Branch != "" && (d.branchHasUnmergedCommits(ctx, r.Source, w.Branch, rBase) || d.branchHasUnmergedCommits(ctx, r.Source, w.Branch, "HEAD")) {
				return true
			}
		}
		return false
	}

	proj, err := d.store.FindProject(w.ProjectID)
	if err != nil {
		return true
	}
	base := scheduleEffectiveBase(ctx, proj.Path, w.BaseRef)
	if _, err := os.Stat(w.Path); errors.Is(err, os.ErrNotExist) {
		if w.Branch != "" && base != "" && (d.branchHasUnmergedCommits(ctx, proj.Path, w.Branch, base) || d.branchHasUnmergedCommits(ctx, proj.Path, w.Branch, "HEAD")) {
			return true
		}
		return false
	}
	if out, derr := gitx.Dirty(ctx, w.Path); derr != nil || strings.TrimSpace(out) != "" {
		return true
	}
	if base == "" {
		return true
	}
	if n, derr := gitx.UnmergedCommits(ctx, w.Path, base, "HEAD"); derr != nil || n > 0 {
		return true
	}
	if w.Branch != "" && (d.branchHasUnmergedCommits(ctx, proj.Path, w.Branch, base) || d.branchHasUnmergedCommits(ctx, proj.Path, w.Branch, "HEAD")) {
		return true
	}
	return false
}

func scheduleEffectiveBase(ctx context.Context, src, rawBase string) string {
	base := gitx.ResolveBaseRef(ctx, src, rawBase)
	if base != "" && !gitx.BranchExists(ctx, src, base) {
		if cur, err := gitx.CurrentBranch(ctx, src); err == nil && cur == "HEAD" {
			if headSHA := gitx.ResolveBaseRef(ctx, src, "HEAD"); headSHA != "" && headSHA != "HEAD" {
				return headSHA
			}
		}
	}
	return base
}

func (d *Daemon) branchHasUnmergedCommits(ctx context.Context, repoPath, branch, base string) bool {
	if !gitx.BranchExists(ctx, repoPath, branch) {
		return false
	}
	n, err := gitx.UnmergedCommits(ctx, repoPath, base, branch)
	return err != nil || n > 0
}

func (d *Daemon) bumpScheduleUnreadGen() {
	d.sched.unreadGen.Add(1)
}

// noteScheduleWorkerInput 在终端收到真实交互输入时按未读代次去重触发自动已读，避免按键热路径重复查 SQLite。
func (d *Daemon) noteScheduleWorkerInput(s *session, async bool) {
	if d.store == nil || s == nil {
		return
	}
	gen := d.sched.unreadGen.Load() + 1
	if s.schedReadGen.Swap(gen) == gen {
		return
	}
	if async {
		go d.markScheduleRunReadByWorker(s.ID)
		return
	}
	d.markScheduleRunReadByWorker(s.ID)
}

// stopRunningScheduleTasksForWorker 在用户经 terminal.close 直接关闭运行中的定时任务 worker 终端前，
// 先按用户主动停止（TaskStopped）结算关联任务与定时运行，避免随后 s.Close 回调 workerGone 误发告警并误归档历史未读。
func (d *Daemon) stopRunningScheduleTasksForWorker(workerID string) {
	if d.store == nil || workerID == "" {
		return
	}
	ts, err := d.store.Tasks(store.TaskFilter{Worker: workerID, Running: true})
	if err != nil {
		return
	}
	now := time.Now()
	for _, t := range ts {
		if t.DiscussionID != "" {
			continue
		}
		run, rerr := d.store.ScheduleRunByTask(t.ID)
		if rerr != nil || !store.ScheduleRunActive(run.Status) {
			continue
		}
		if ok, ferr := d.store.FinishTask(t.ID, store.TaskStopped, "stopped by user", "", now); ferr == nil && ok {
			d.taskNotify()
			d.onScheduleTaskEnded(t.ID, store.TaskStopped, "stopped by user", "", false)
		}
	}
}

func (d *Daemon) archiveSupersededScheduleRuns(scheduleID string, run store.ScheduleRun) {
	if d.store == nil || scheduleID == "" || run.ID == "" {
		return
	}
	_, _ = d.store.ArchiveSupersededScheduleRuns(scheduleID, run.ID, run.CreatedAt)
}

func (d *Daemon) maybePruneScheduleWorktrees(schedID string) {
	if d.store == nil || schedID == "" {
		return
	}
	if sc, err := d.store.Schedule(schedID); err == nil && sc.WorkspaceMode == store.ScheduleWSNewPerRun {
		go d.pruneScheduleWorktrees(sc)
	}
}

func (d *Daemon) maybePruneScheduleWorktreesByTask(taskID string) {
	if d.store == nil || taskID == "" {
		return
	}
	if run, err := d.store.ScheduleRunByTask(taskID); err == nil {
		d.maybePruneScheduleWorktrees(run.ScheduleID)
	}
}

func (d *Daemon) maybePruneScheduleWorktreesByWorker(workerID string) {
	if d.store == nil || workerID == "" {
		return
	}
	if sc, _, err := d.store.ScheduleByWorker(workerID); err == nil && sc.WorkspaceMode == store.ScheduleWSNewPerRun {
		go d.pruneScheduleWorktrees(sc)
	}
}

func (d *Daemon) pruneOldScheduleRuns(schedID string) {
	if d.store == nil || schedID == "" {
		return
	}
	go func(id string) {
		if _, err := d.store.PruneScheduleRuns(id, schedDefaultRetainRuns); err != nil {
			log.Printf("prune schedule runs %s: %v", id, err)
		}
	}(schedID)
}

func (d *Daemon) markScheduleRunReadByTask(taskID string) {
	if d.store == nil || taskID == "" {
		return
	}
	schedID, changed, err := d.store.MarkScheduleRunsReadByTask(taskID)
	if err != nil || !changed {
		return
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", schedID, 0)
	d.maybePruneScheduleWorktrees(schedID)
}

func (d *Daemon) hasActiveScheduleRunForWorker(workerID string) bool {
	if d.store == nil || workerID == "" {
		return false
	}
	_, run, err := d.store.ScheduleByWorker(workerID)
	return err == nil && store.ScheduleRunActive(run.Status)
}

func (d *Daemon) markScheduleRunReadByWorker(workerID string) {
	if d.store == nil || workerID == "" {
		return
	}
	schedID, changed, err := d.store.MarkScheduleRunsReadByWorker(workerID)
	if err != nil || !changed {
		return
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", schedID, 0)
	d.maybePruneScheduleWorktrees(schedID)
}

func (d *Daemon) markOwnedScheduleRunReadByWorkspace(workspaceID string) {
	if d.store == nil || workspaceID == "" {
		return
	}
	schedID, changed, err := d.store.MarkOwnedScheduleRunsReadByWorkspace(workspaceID)
	if err != nil || !changed {
		return
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", schedID, 0)
	d.maybePruneScheduleWorktrees(schedID)
}

func (d *Daemon) notifyScheduleRun(sc store.Schedule, run store.ScheduleRun, allowLark bool) {
	if run.Unread && sc.NotifyMobile && d.mobile != nil {
		d.scheduleMobilePush(sc, run)
	}
	if allowLark && strings.TrimSpace(sc.NotifyLarkBot) != "" && strings.TrimSpace(sc.NotifyLarkChat) != "" {
		go d.sendScheduleLarkCard(sc, run)
	}
}

func (d *Daemon) sendScheduleLarkCard(sc store.Schedule, run store.ScheduleRun) {
	bot, ok := d.larkBotByID(sc.NotifyLarkBot)
	// 发送前复核机器人仍启用、非个人分身模式且目标群仍在绑定配置中
	if !ok || !bot.Enabled || bot.IsUserMode() || strings.TrimSpace(bot.Profile) == "" {
		return
	}
	chatAllowed := false
	for _, ch := range bot.Chats {
		if ch.ChatID == sc.NotifyLarkChat {
			chatAllowed = true
			break
		}
	}
	if !chatAllowed {
		return
	}
	template := "blue"
	statusLabel := run.Status
	switch run.Status {
	case store.ScheduleRunNeedsReview:
		template = "orange"
		statusLabel = "Needs Review"
	case store.ScheduleRunFailed, store.ScheduleRunTimedOut:
		template = "red"
		statusLabel = strings.ToUpper(run.Status)
	case store.ScheduleRunSilentOK:
		template = "green"
	}
	title := fmt.Sprintf("[Posse Schedule] %s (%s)", sc.Name, statusLabel)
	body := strings.TrimSpace(run.Summary)
	if body == "" {
		body = "(no summary)"
	}
	if rep := strings.TrimSpace(run.Report); rep != "" && rep != body {
		if len(rep) > 1500 {
			rep = rep[:1500]
			for !utf8.ValidString(rep) && len(rep) > 0 {
				rep = rep[:len(rep)-1]
			}
			rep += "\n...(truncated)"
		}
		body = body + "\n\n```\n" + rep + "\n```"
	}
	card := lark.BuildNoticeCard(title, template, body)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := d.larkClient().SendCard(ctx, bot.Profile, sc.NotifyLarkChat, card); err != nil {
		log.Printf("schedule lark notify %s: %v", sc.ID, err)
	}
}

type limitedBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       bytes.Buffer
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	if l.buf.Len() < l.limit {
		rem := l.limit - l.buf.Len()
		if len(p) > rem {
			l.buf.Write(p[:rem])
			l.truncated = true
		} else {
			l.buf.Write(p)
		}
	} else if len(p) > 0 {
		l.truncated = true
	}
	return n, nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.TrimSpace(l.buf.String())
	if l.truncated {
		return s + "\n...(truncated)"
	}
	return s
}

type precheckOutcome uint8

const (
	precheckPassed precheckOutcome = iota
	precheckSkipped
	precheckFailed
	precheckTimedOut
)

// runSchedulePrecheck 在独立进程组内执行门控 Shell，超时强杀整个进程组并使用有界缓存防止 OOM 或挂死管道。
// 语义约定：exit 0 通过；正常启动并显式返回 exit 1 跳过；其余非 0 退出码、启动失败或自身超时均记失败。
func runSchedulePrecheck(ctx context.Context, dir, cmdStr string, env []string, timeoutSec int) (exitCode int, output string, outcome precheckOutcome, runErr error) {
	tctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()
	if len(env) == 0 {
		env = append(os.Environ(), "GIT_TRACE2_EVENT=0")
	}
	exitCode, output, runErr = runShellCommand(tctx, dir, cmdStr, env, schedMaxPrecheck)
	if exitCode == 0 && runErr == nil {
		return exitCode, output, precheckPassed, nil
	}
	if errors.Is(tctx.Err(), context.DeadlineExceeded) {
		return exitCode, output, precheckTimedOut, runErr
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) && exitCode == 1 {
		return exitCode, output, precheckSkipped, runErr
	}
	return exitCode, output, precheckFailed, runErr
}

func formatPrecheckFailure(timeoutSec, exitCode int, out string, outcome precheckOutcome, runErr error) string {
	trimmed := strings.TrimSpace(out)
	if outcome == precheckTimedOut {
		if trimmed == "" {
			return fmt.Sprintf("Precheck timed out after %ds.", timeoutSec)
		}
		return fmt.Sprintf("Precheck timed out after %ds: %s", timeoutSec, firstLineSummary(trimmed, 180))
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		if trimmed == "" {
			return fmt.Sprintf("Precheck failed with code %d.", exitCode)
		}
		return fmt.Sprintf("Precheck failed with code %d: %s", exitCode, firstLineSummary(trimmed, 180))
	}
	if trimmed != "" {
		return fmt.Sprintf("Precheck failed to start: %s", firstLineSummary(trimmed, 180))
	}
	if runErr != nil {
		return fmt.Sprintf("Precheck failed to start: %v", runErr)
	}
	return fmt.Sprintf("Precheck failed with code %d.", exitCode)
}

// runShellCommand 在独立进程组内执行脚本（默认 /bin/sh -c；首行带 #! 时写临时可执行脚本交由系统解析 shebang），
// 支持上下文取消/超时强杀整组进程并限制输出内存。
func runShellCommand(ctx context.Context, dir, cmdStr string, env []string, maxBytes int) (exitCode int, output string, runErr error) {
	script := strings.TrimPrefix(cmdStr, "\ufeff")
	var cmd *exec.Cmd
	if strings.HasPrefix(script, "#!") {
		// 规范化 CRLF，避免 Unix execve 把首行末尾的 \r 当作解释器路径的一部分
		normalized := strings.ReplaceAll(script, "\r\n", "\n")
		if !strings.HasSuffix(normalized, "\n") {
			normalized += "\n"
		}
		f, err := os.CreateTemp("", "posse-sched-*")
		if err != nil {
			return 1, err.Error(), err
		}
		tmpPath := f.Name()
		defer os.Remove(tmpPath)
		if err := f.Chmod(0o700); err != nil {
			_ = f.Close()
			return 1, err.Error(), err
		}
		if _, err := f.WriteString(normalized); err != nil {
			_ = f.Close()
			return 1, err.Error(), err
		}
		// 必须先关闭写句柄再 exec，防止 Linux 返回 ETXTBSY
		if err := f.Close(); err != nil {
			return 1, err.Error(), err
		}
		cmd = exec.Command(tmpPath)
	} else {
		cmd = exec.Command("/bin/sh", "-c", script)
	}
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	outBuf := &limitedBuffer{limit: maxBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	if err := cmd.Start(); err != nil {
		return 1, err.Error(), err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			err = ctx.Err()
		}
	}
	out := outBuf.String()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 124, out, ctx.Err()
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return 130, out, ctx.Err()
	}
	if err == nil {
		return 0, out, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), out, err
	}
	return 1, strings.TrimSpace(out + "\n" + err.Error()), err
}

func (d *Daemon) scheduleMemoryPath(scheduleID string) string {
	return filepath.Join(d.cfg.Home, "schedules", scheduleID, "memory.md")
}

// scheduleNotesDir 为只读定时任务 worker 准备跨复用轮次稳定的受控报告目录 $PROJECT/.posse/schedules/<scheduleId>，
// 供 Codex Seatbelt --add-dir 与 Claude/Antigravity 只读钩子统一放行。
func (d *Daemon) scheduleNotesDir(w store.Workspace, scheduleID string) string {
	if scheduleID == "" || d.store == nil {
		return ""
	}
	proj, err := d.store.FindProject(w.ProjectID)
	if err != nil || proj.Path == "" {
		return ""
	}
	dir := filepath.Join(proj.Path, ".posse", "schedules", scheduleID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return dir
}

// readScheduleMemorySafe 拒绝符号链接与非普通文件，并在读取阶段限长避免内存膨胀或阻塞 RPC。
func (d *Daemon) readScheduleMemorySafe(scheduleID string) string {
	p := d.scheduleMemoryPath(scheduleID)
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, schedMaxMemoryRead))
	if err != nil {
		return ""
	}
	return string(data)
}

func scheduleWorkerPromptWithBot(sc store.Schedule, run store.ScheduleRun, t store.Task, w store.Workspace, memPath string, bot *store.Bot, botSoul, botMemory string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are running a Posse scheduled task.\n")
	fmt.Fprintf(&b, "Schedule: %s (%s)\nRun ID: %s (%s)\nTask ID: %s\n", sc.Name, sc.ID, run.ID, run.TriggerKind, t.ID)
	if w.Kind == "worktree" && w.Branch != "" {
		fmt.Fprintf(&b, "You are working in an isolated git worktree on branch %s.\n", w.Branch)
	}
	if bot != nil {
		fmt.Fprintf(&b, "\nActive Posse Bot: %s", bot.Name)
		switch bot.Permission {
		case store.BotPermReadOnly:
			b.WriteString(" (read-only: inspect and report only; do not modify repository files or run mutating commands)")
		case store.BotPermAsk:
			b.WriteString(" (approval required for mutating actions)")
		case store.BotPermSkip:
			b.WriteString(" (auto-execute)")
		}
		b.WriteByte('\n')
		writeBotIdentitySection(&b, bot.Description, botSoul)
		if capNote := botCapabilityNote(*bot); capNote != "" {
			b.WriteString(capNote)
			b.WriteByte('\n')
		}
		if strings.TrimSpace(botMemory) != "" {
			b.WriteString(strings.TrimSpace(botMemory))
			b.WriteByte('\n')
		}
	}
	if memPath != "" {
		fmt.Fprintf(&b, "\nPersistent memory file across runs: %s\n", memPath)
		b.WriteString("Before acting, read that file if it exists so you avoid repeating already-reported items.\n")
		b.WriteString("Before finishing, update cross-run memory cleanly via: posse schedule memory-write --body \"<concise markdown>\"\n")
	}
	if mapSchedulePermission(sc.Permission) == agent.PermissionReadOnly {
		fmt.Fprintf(&b, "\nIf you need to write a detailed report file in read-only mode, write it under $POSSE_NOTES/schedules/%s/%s.md.\n", sc.ID, run.ID)
		b.WriteString("Standard read-only commands (e.g., git status/log/show, ls, rg) can run directly; if a script or shell pipeline is blocked by the read-only hook, run it via: posse sandbox exec -- <command>\n")
	}
	b.WriteString("\nWhen finished, report back by running:\n")
	fmt.Fprintf(&b, "  posse task done %s --summary \"<concise summary>\" [--report <path-to-report-file>] [--failed] [--silent]\n", t.ID)
	b.WriteString("If everything is healthy and there is nothing worth notifying the user about, pass --silent (or start the summary with NO_REPORT) so Posse archives this run silently.\n")
	b.WriteString("Do not ask interactive questions unless strictly blocked.\n\n")
	b.WriteString("Task instructions:\n")
	b.WriteString(sc.Prompt)
	b.WriteByte('\n')
	return b.String()
}

func scheduleReusePromptWithBot(sc store.Schedule, run store.ScheduleRun, t store.Task, memPath string, round, maxRounds int, bot *store.Bot, botMemory string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "New scheduled run (reusing this session, round %d/%d).\n", round, maxRounds)
	fmt.Fprintf(&b, "Schedule: %s (%s)\nRun ID: %s (%s)\nTask ID: %s\n", sc.Name, sc.ID, run.ID, run.TriggerKind, t.ID)
	if bot != nil {
		fmt.Fprintf(&b, "Active Posse Bot: %s\n", bot.Name)
		if strings.TrimSpace(botMemory) != "" {
			b.WriteString(strings.TrimSpace(botMemory))
			b.WriteByte('\n')
		}
	}
	if memPath != "" {
		fmt.Fprintf(&b, "\nPersistent memory file across runs: %s\n", memPath)
		b.WriteString("Before acting, re-read that file if needed so you stay consistent with previous runs.\n")
		b.WriteString("Before finishing, update cross-run memory cleanly via: posse schedule memory-write --body \"<concise markdown>\"\n")
	}
	if mapSchedulePermission(sc.Permission) == agent.PermissionReadOnly {
		fmt.Fprintf(&b, "\nIf you need to write a detailed report file in read-only mode, write it under $POSSE_NOTES/schedules/%s/%s.md (do not use $POSSE_TASK_ID from earlier rounds).\n", sc.ID, run.ID)
		b.WriteString("Standard read-only commands (e.g., git status/log/show, ls, rg) can run directly; if a script or shell pipeline is blocked by the read-only hook, run it via: posse sandbox exec -- <command>\n")
	}
	b.WriteString("\nWhen finished, report back for THIS run using the new Task ID explicitly (do not rely on $POSSE_TASK_ID):\n")
	fmt.Fprintf(&b, "  posse task done %s --summary \"<concise summary>\" [--report <path-to-report-file>] [--failed] [--silent]\n", t.ID)
	b.WriteString("If everything is healthy and there is nothing worth notifying the user about, pass --silent (or start the summary with NO_REPORT) so Posse archives this run silently.\n")
	b.WriteString("Do not ask interactive questions unless strictly blocked.\n\n")
	b.WriteString("Task instructions:\n")
	b.WriteString(sc.Prompt)
	b.WriteByte('\n')
	return b.String()
}

func (d *Daemon) scheduleReuseCap() int {
	if d.sched.maxReuse > 0 {
		return d.sched.maxReuse
	}
	return schedDefaultMaxReuseRuns
}

func (d *Daemon) scheduleReuseCtxCap() int {
	if d.sched.maxCtxPct > 0 {
		return d.sched.maxCtxPct
	}
	return schedDefaultReuseMaxCtx
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func (d *Daemon) scheduleSessionContextPct(s *session) (int, bool) {
	if s == nil {
		return 0, false
	}
	if d.sched.contextPct != nil {
		return d.sched.contextPct(s)
	}
	ag := agent.NormalizeName(s.agentName())
	a := s.Agent()
	sid := strings.TrimSpace(a.SessionID)
	path := history.TranscriptPath(ag, sid, a.TranscriptPath)
	if sid != "" {
		if ctx, ok := history.ReadReportedContext(d.cfg.Home, ag, sid, path); ok && (ctx.ReportedPercent != nil || ctx.Window > 0) {
			return ctx.Percent(), true
		}
	}
	if path != "" {
		s.mu.Lock()
		model := s.model
		s.mu.Unlock()
		if ctx, ok := history.ReadContext(ag, path, model); ok && (ctx.ReportedPercent != nil || ctx.Window > 0) {
			return ctx.Percent(), true
		}
	}
	return 0, false
}

func (d *Daemon) scheduleSessionIdle(s *session) bool {
	if s == nil || !s.Running() {
		return false
	}
	if s.antigravityBusy() {
		return false
	}
	st := s.Agent()
	if st.Status != agent.StatusIdle && !agent.Parked(st) {
		return false
	}
	if lt := s.lastUserTyping(); !lt.IsZero() && time.Since(lt) < nudgeQuiet {
		return false
	}
	if li := s.LastInput(); !li.IsZero() && time.Since(li) < nudgeQuiet {
		return false
	}
	return true
}

func (d *Daemon) scheduleSessionMatchesConfig(s *session, effective store.Schedule, w store.Workspace) bool {
	if s == nil || !s.Running() || s.restarting.Load() {
		return false
	}
	if s.WorkspaceID != w.ID {
		return false
	}
	if agent.NormalizeName(s.agentName()) != effective.Agent || !slices.Contains(agent.Known, effective.Agent) {
		return false
	}
	if strings.TrimSpace(s.BotID) != strings.TrimSpace(effective.BotID) {
		return false
	}
	s.mu.Lock()
	livePerm := strings.TrimSpace(s.permission)
	s.mu.Unlock()
	if livePerm != "" && livePerm != mapSchedulePermission(effective.Permission) {
		return false
	}
	ts, err := d.store.Tasks(store.TaskFilter{Worker: s.ID})
	if err != nil || len(ts) == 0 {
		return false
	}
	for _, task := range ts {
		if task.Status == store.TaskRunning {
			return false
		}
	}
	last := ts[len(ts)-1]
	return last.Agent == effective.Agent &&
		last.WorkspaceID == w.ID &&
		last.BotID == effective.BotID &&
		last.Permission == effective.Permission &&
		last.Model == effective.Model &&
		last.Effort == effective.Effort &&
		boolPtrEqual(last.Fast, effective.Fast)
}

func (d *Daemon) canReuseSessionLocked(s *session, effective store.Schedule, w store.Workspace) bool {
	return d.scheduleSessionMatchesConfig(s, effective, w) && d.scheduleSessionIdle(s)
}

// reusableScheduleSession 检查是否可安全复用上一次锚定终端：存活、空闲、配置一致、未达轮数与上下文阈值；
// 若因达到轮数/上下文上限而触发轮换，返回可回收的旧空闲终端 ID 供新会话启动后释放内存（忙碌/固定/有观看者的旧终端绝不关闭）。
func (d *Daemon) reusableScheduleSession(sc, effective store.Schedule, w store.Workspace) (*session, int, string) {
	if effective.SessionMode != store.ScheduleSessionReuse || effective.WorkspaceMode != store.ScheduleWSExisting || effective.Agent == store.ScheduleAgentShell {
		return nil, 0, ""
	}
	if d.store == nil {
		return nil, 0, ""
	}
	latest, err := d.store.Schedule(sc.ID)
	if err != nil || latest.SessionMode != store.ScheduleSessionReuse || latest.SessionWorker == "" {
		return nil, 0, ""
	}
	s := d.liveSession(latest.SessionWorker)
	if !d.canReuseSessionLocked(s, effective, w) {
		return nil, 0, ""
	}
	curRuns := latest.SessionRuns
	if curRuns <= 0 {
		curRuns = 1
	}
	if curRuns >= d.scheduleReuseCap() {
		return nil, 0, latest.SessionWorker
	}
	if pct, ok := d.scheduleSessionContextPct(s); ok && pct >= d.scheduleReuseCtxCap() {
		return nil, 0, latest.SessionWorker
	}
	return s, curRuns + 1, ""
}

// reclaimRotatedScheduleSession 释放因满轮数或高上下文被轮换淘汰的旧空闲终端，避免 Agent 进程长期滞留内存；
// 若旧终端已被固定、有桌面/手机观看者、正在交互输入或仍有运行中任务，则保留不关。
func (d *Daemon) reclaimRotatedScheduleSession(workerID string) {
	if workerID == "" || d.store == nil {
		return
	}
	s := d.liveSession(workerID)
	if s == nil || !s.Running() || s.isPinned() || s.ViewerCount() > 0 || s.AttachCount() > 0 {
		return
	}
	if !d.scheduleSessionIdle(s) {
		return
	}
	if ts, err := d.store.Tasks(store.TaskFilter{Worker: workerID, Running: true}); err != nil || len(ts) > 0 {
		return
	}
	d.closeSession(s, 2*time.Second)
}

func (d *Daemon) deliverScheduleReusePrompt(s *session, sc store.Schedule, run store.ScheduleRun, t store.Task, prompt string, at time.Time) error {
	if d.sched.deliver != nil {
		return d.sched.deliver(s, sc, run, prompt)
	}
	msg := store.Message{
		ID:        store.NewID("m_"),
		TaskID:    t.ID,
		Kind:      store.MsgKindNativePrompt,
		Body:      prompt,
		CreatedAt: at,
	}
	if err := d.store.AddMessage(msg); err != nil {
		return err
	}
	go d.deliver(s.ID)
	return nil
}

func mapSchedulePermission(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case store.SchedulePermSkip:
		return agent.PermissionSkip
	case store.SchedulePermAsk:
		return agent.PermissionAsk
	default:
		return agent.PermissionReadOnly
	}
}

func normalizePrecheckSec(v int) int {
	if v <= 0 {
		return schedDefaultPreSec
	}
	if v > 600 {
		return 600
	}
	return v
}

func normalizeKeepWorktrees(v int) int {
	if v <= 0 {
		return schedDefaultKeepWT
	}
	if v > 20 {
		return 20
	}
	return v
}

func normalizeTimeoutSec(v int) int {
	if v <= 0 {
		return schedDefaultTimeS
	}
	if v > 6*3600 {
		return 6 * 3600
	}
	return v
}

func normalizeOverlap(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case store.ScheduleOverlapQueue:
		return store.ScheduleOverlapQueue
	case store.ScheduleOverlapCancelPrev:
		return store.ScheduleOverlapCancelPrev
	default:
		return store.ScheduleOverlapSkip
	}
}

func normalizeWSMode(v string) string {
	if strings.ToLower(strings.TrimSpace(v)) == store.ScheduleWSExisting {
		return store.ScheduleWSExisting
	}
	return store.ScheduleWSNewPerRun
}

func parseSessionMode(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", store.ScheduleSessionNew:
		return store.ScheduleSessionNew, nil
	case store.ScheduleSessionReuse:
		return store.ScheduleSessionReuse, nil
	default:
		return "", rpc.Errorf(rpc.CodeBadRequest, "unsupported sessionMode %q (new, reuse)", v)
	}
}

func normalizePerm(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case store.SchedulePermAsk:
		return store.SchedulePermAsk
	case store.SchedulePermSkip:
		return store.SchedulePermSkip
	default:
		return store.SchedulePermReadOnly
	}
}

func scheduleSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
		}
		if b.Len() >= 18 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "job"
	}
	return out
}

// --- RPC 数据结构与接口 ---

type scheduleInfo struct {
	store.Schedule
	BotName       string             `json:"botName,omitempty"`
	ProjectName   string             `json:"projectName,omitempty"`
	WorkspaceName string             `json:"workspaceName,omitempty"`
	UnreadCount   int                `json:"unreadCount"`
	LastRun       *store.ScheduleRun `json:"lastRun,omitempty"`
}

type scheduleDetail struct {
	scheduleInfo
	Memory string              `json:"memory,omitempty"`
	Runs   []store.ScheduleRun `json:"runs"`
}

type scheduleCreateParams struct {
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	Expr           string `json:"expr"`
	Timezone       string `json:"timezone"`
	GraceMinutes   *int   `json:"graceMinutes,omitempty"`
	OverlapPolicy  string `json:"overlapPolicy"`
	PrecheckCmd    string `json:"precheckCmd"`
	PrecheckSec    *int   `json:"precheckSec,omitempty"`
	Project        string `json:"project"`
	Workspace      string `json:"workspace"`
	WorkspaceMode  string `json:"workspaceMode"`
	SessionMode    string `json:"sessionMode,omitempty"`
	BaseBranch     string `json:"baseBranch"`
	KeepWorktrees  *int   `json:"keepWorktrees,omitempty"`
	Bot            string `json:"bot,omitempty"`
	BotID          string `json:"botId,omitempty"`
	Agent          string `json:"agent"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	Fast           *bool  `json:"fast,omitempty"`
	Permission     string `json:"permission"`
	Prompt         string `json:"prompt"`
	TimeoutSec     *int   `json:"timeoutSec,omitempty"`
	UseMemory      *bool  `json:"useMemory,omitempty"`
	NotifyDesktop  *bool  `json:"notifyDesktop,omitempty"`
	NotifyMobile   *bool  `json:"notifyMobile,omitempty"`
	NotifyLarkBot  string `json:"notifyLarkBot"`
	NotifyLarkChat string `json:"notifyLarkChat"`
}

type scheduleUpdateParams struct {
	ID             string  `json:"id"`
	Name           *string `json:"name,omitempty"`
	Enabled        *bool   `json:"enabled,omitempty"`
	Expr           *string `json:"expr,omitempty"`
	Timezone       *string `json:"timezone,omitempty"`
	GraceMinutes   *int    `json:"graceMinutes,omitempty"`
	OverlapPolicy  *string `json:"overlapPolicy,omitempty"`
	PrecheckCmd    *string `json:"precheckCmd,omitempty"`
	PrecheckSec    *int    `json:"precheckSec,omitempty"`
	Workspace      *string `json:"workspace,omitempty"`
	WorkspaceMode  *string `json:"workspaceMode,omitempty"`
	SessionMode    *string `json:"sessionMode,omitempty"`
	BaseBranch     *string `json:"baseBranch,omitempty"`
	KeepWorktrees  *int    `json:"keepWorktrees,omitempty"`
	Bot            *string `json:"bot,omitempty"`
	BotID          *string `json:"botId,omitempty"`
	Agent          *string `json:"agent,omitempty"`
	Model          *string `json:"model,omitempty"`
	Effort         *string `json:"effort,omitempty"`
	Fast           *bool   `json:"fast,omitempty"`
	Permission     *string `json:"permission,omitempty"`
	Prompt         *string `json:"prompt,omitempty"`
	TimeoutSec     *int    `json:"timeoutSec,omitempty"`
	UseMemory      *bool   `json:"useMemory,omitempty"`
	NotifyDesktop  *bool   `json:"notifyDesktop,omitempty"`
	NotifyMobile   *bool   `json:"notifyMobile,omitempty"`
	NotifyLarkBot  *string `json:"notifyLarkBot,omitempty"`
	NotifyLarkChat *string `json:"notifyLarkChat,omitempty"`
}

type scheduleIDParams struct {
	ID     string `json:"id"`
	Limit  int    `json:"limit,omitempty"`
	Test   bool   `json:"test,omitempty"`
	RunID  string `json:"runId,omitempty"`
	Unread *bool  `json:"unread,omitempty"`
}

type scheduleMemoryWriteParams struct {
	Caller string `json:"caller"`
	Body   string `json:"body"`
}

type scheduleLarkTarget struct {
	BotID   string `json:"botId"`
	BotName string `json:"botName"`
	ChatID  string `json:"chatId"`
	Label   string `json:"label"`
}

type scheduleListParams struct {
	Compact bool `json:"compact,omitempty"`
}

func (d *Daemon) rejectReadOnlyScheduleCaller(ctx context.Context) error {
	info, err := d.resolveBotCaller(ctx, "")
	if err != nil {
		return err
	}
	if info.IsReadOnly {
		return rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot modify schedules")
	}
	return nil
}

func validateLarkNotifyPair(botID, chatID string) error {
	hasBot := strings.TrimSpace(botID) != ""
	hasChat := strings.TrimSpace(chatID) != ""
	if hasBot != hasChat {
		return rpc.Errorf(rpc.CodeBadRequest, "notifyLarkBot and notifyLarkChat must both be set or both empty")
	}
	return nil
}

func (d *Daemon) buildScheduleInfo(sc store.Schedule, unread map[string]int, idx *workspaceIndex, bots map[string]store.Bot, latestRuns map[string]store.ScheduleRun) scheduleInfo {
	info := scheduleInfo{Schedule: sc, UnreadCount: unread[sc.ID]}
	if sc.BotID != "" && d.store != nil {
		var r store.Bot
		var ok bool
		if bots != nil {
			r, ok = bots[sc.BotID]
		} else if found, err := d.store.Bot(sc.BotID); err == nil {
			r, ok = found, true
		}
		if ok {
			info.BotName = r.Name
			if ag := agent.NormalizeName(r.Agent); ag != "" {
				info.Agent = ag
			}
			info.Model = r.Model
			info.Effort = r.Effort
			info.Permission = cmp.Or(r.Permission, store.BotPermAsk)
		}
	}
	if idx != nil {
		if name, ok := idx.projects[sc.ProjectID]; ok {
			info.ProjectName = name
		}
		if sc.WorkspaceID != "" {
			if w, ok := idx.workspaces[sc.WorkspaceID]; ok {
				info.WorkspaceName = idx.label(w)
			}
		}
	} else {
		if p, err := d.store.FindProject(sc.ProjectID); err == nil {
			info.ProjectName = p.Name
		}
		if sc.WorkspaceID != "" {
			if w, err := d.store.Workspace(sc.WorkspaceID); err == nil {
				info.WorkspaceName = d.workspaceLabel(w)
			}
		}
	}
	if latestRuns != nil {
		if r, ok := latestRuns[sc.ID]; ok {
			info.LastRun = &r
		}
	} else if runs, err := d.store.ScheduleRuns(sc.ID, 1); err == nil && len(runs) > 0 {
		r := runs[0]
		info.LastRun = &r
	}
	return info
}

func (d *Daemon) scheduleList(ctx context.Context, raw json.RawMessage) (any, error) {
	var p scheduleListParams
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	list, err := d.store.SchedulesContext(ctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list schedules: %v", err)
	}
	unread, _ := d.store.UnreadScheduleCountsContext(ctx)
	idx, _ := d.loadWorkspaceIndexContext(ctx, true)
	bots := map[string]store.Bot{}
	if allBots, berr := d.store.BotsContext(ctx); berr == nil {
		for _, b := range allBots {
			bots[b.ID] = b
		}
	}
	latestRuns, _ := d.store.LatestScheduleRunsContext(ctx, p.Compact)
	out := make([]scheduleInfo, 0, len(list))
	for _, sc := range list {
		out = append(out, d.buildScheduleInfo(sc, unread, idx, bots, latestRuns))
	}
	return out, nil
}

func (d *Daemon) findScheduleBot(sel string) (store.Bot, error) {
	r, err := d.store.FindBot(sel)
	if errors.Is(err, store.ErrNotFound) {
		return store.Bot{}, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", sel)
	}
	if err != nil {
		return store.Bot{}, rpc.Errorf(rpc.CodeInternal, "find bot: %v", err)
	}
	return r, nil
}

func (d *Daemon) validateScheduleCronNext(expr, tz string) (time.Time, time.Time, error) {
	parsed, loc, err := cronx.Validate(expr, tz)
	if err != nil {
		return time.Time{}, time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	now := d.schedNow()
	nextSlot := parsed.Next(now, loc)
	if nextSlot.IsZero() {
		return time.Time{}, time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "cron expression never matches any future date")
	}
	return now, nextSlot, nil
}

func (d *Daemon) scheduleShow(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[scheduleIDParams](raw)
	if err != nil {
		return nil, err
	}
	sc, err := d.store.Schedule(strings.TrimSpace(p.ID))
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
	}
	unread, _ := d.store.UnreadScheduleCounts()
	limit := p.Limit
	if limit <= 0 {
		limit = 30
	}
	runs, err := d.store.ScheduleRuns(sc.ID, limit)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list schedule runs: %v", err)
	}
	mem := ""
	if sc.UseMemory {
		mem = d.readScheduleMemorySafe(sc.ID)
	}
	return scheduleDetail{
		scheduleInfo: d.buildScheduleInfo(sc, unread, nil, nil, nil),
		Memory:       mem,
		Runs:         runs,
	}, nil
}

func (d *Daemon) scheduleRuns(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[scheduleIDParams](raw)
	if err != nil {
		return nil, err
	}
	runs, err := d.store.ScheduleRuns(strings.TrimSpace(p.ID), p.Limit)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "list schedule runs: %v", err)
	}
	return runs, nil
}

func (d *Daemon) scheduleCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleCreateParams](raw)
	if err != nil {
		return nil, err
	}
	p.Name = strings.TrimSpace(p.Name)
	p.Prompt = strings.TrimSpace(p.Prompt)
	p.Expr = cronx.NormalizePreset(p.Expr)
	p.Timezone = strings.TrimSpace(p.Timezone)
	p.Agent = normalizeScheduleAgent(p.Agent)
	if p.Name == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule name required")
	}
	if p.Prompt == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt required")
	}
	if err := validateLarkNotifyPair(p.NotifyLarkBot, p.NotifyLarkChat); err != nil {
		return nil, err
	}
	botSel := cmp.Or(strings.TrimSpace(p.BotID), strings.TrimSpace(p.Bot))
	var botID string
	var perm string
	modelName := strings.TrimSpace(p.Model)
	effort := strings.TrimSpace(p.Effort)
	fast := p.Fast
	if botSel != "" {
		if p.Agent == store.ScheduleAgentShell {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "bot and shell executor are exclusive")
		}
		r, rerr := d.findScheduleBot(botSel)
		if rerr != nil {
			return nil, rerr
		}
		botID = r.ID
		perm = cmp.Or(r.Permission, store.BotPermAsk)
		botAg := agent.NormalizeName(r.Agent)
		if botAg != "" {
			if p.Agent != "" && p.Agent != botAg {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "agent conflicts with bound bot agent %q", botAg)
			}
			p.Agent = botAg
		} else if p.Agent == "" {
			picked, perr := d.pickDefaultMemberAgentFor(perm)
			if perr != nil {
				return nil, perr
			}
			p.Agent = picked
		}
		modelName = r.Model
		effort = r.Effort
	}
	if !isValidScheduleAgent(p.Agent) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "agent required (%s)", allowedScheduleAgents())
	}
	isShell := p.Agent == store.ScheduleAgentShell
	if !isShell {
		if botID == "" {
			perm = normalizePerm(p.Permission)
		}
		if perm == store.SchedulePermReadOnly && !agent.SupportsHardReadOnly(p.Agent) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", p.Agent)
		}
	} else {
		perm = ""
	}
	now, nextSlot, err := d.validateScheduleCronNext(p.Expr, p.Timezone)
	if err != nil {
		return nil, err
	}

	var proj store.Project
	var wsID string
	var refWS store.Workspace
	if strings.TrimSpace(p.Workspace) != "" {
		w, werr := d.workspace(strings.TrimSpace(p.Workspace))
		if werr != nil {
			return nil, werr
		}
		wsID = w.ID
		refWS = w
		proj, err = d.store.FindProject(w.ProjectID)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
		}
	} else if strings.TrimSpace(p.Project) != "" {
		proj, err = d.store.FindProject(strings.TrimSpace(p.Project))
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
		}
	} else {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "project or workspace required")
	}

	explicitNewPerRun := strings.EqualFold(strings.TrimSpace(p.WorkspaceMode), store.ScheduleWSNewPerRun)
	wsMode := normalizeWSMode(p.WorkspaceMode)
	if wsMode == store.ScheduleWSNewPerRun && proj.Kind != "git" && len(refWS.Repos) == 0 {
		wsMode = store.ScheduleWSExisting
	}
	sessMode, err := parseSessionMode(p.SessionMode)
	if err != nil {
		return nil, err
	}
	if sessMode == store.ScheduleSessionReuse {
		if isShell {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "session reuse is not supported for shell executor")
		}
		if explicitNewPerRun || wsMode != store.ScheduleWSExisting {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "session reuse requires workspace mode 'existing'")
		}
	}

	grace := schedDefaultGrace
	if p.GraceMinutes != nil {
		grace = max(0, min(24*60, *p.GraceMinutes))
	}
	preSec := schedDefaultPreSec
	if p.PrecheckSec != nil {
		preSec = normalizePrecheckSec(*p.PrecheckSec)
	}
	keepWT := schedDefaultKeepWT
	if p.KeepWorktrees != nil {
		keepWT = normalizeKeepWorktrees(*p.KeepWorktrees)
	}
	timeoutSec := schedDefaultTimeS
	if p.TimeoutSec != nil {
		timeoutSec = normalizeTimeoutSec(*p.TimeoutSec)
	}
	useMem := !isShell
	if p.UseMemory != nil && !isShell {
		useMem = *p.UseMemory
	}
	if isShell {
		modelName, effort, fast = "", "", nil
	}
	nDesk := true
	if p.NotifyDesktop != nil {
		nDesk = *p.NotifyDesktop
	}
	nMob := !isShell
	if p.NotifyMobile != nil && !isShell {
		nMob = *p.NotifyMobile
	}

	if isShell {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.create (agent=shell)"); err != nil {
			return nil, err
		}
	} else if perm == store.SchedulePermSkip {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.create (permission=skip)"); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(p.PrecheckCmd) != "" {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.create (precheckCmd)"); err != nil {
			return nil, err
		}
	}

	var nextPtr *time.Time
	if p.Enabled {
		nextPtr = &nextSlot
	}
	sc := store.Schedule{
		ID:             store.NewID("sc_"),
		Name:           p.Name,
		Enabled:        p.Enabled,
		Expr:           p.Expr,
		Timezone:       p.Timezone,
		GraceMinutes:   grace,
		OverlapPolicy:  normalizeOverlap(p.OverlapPolicy),
		PrecheckCmd:    strings.TrimSpace(p.PrecheckCmd),
		PrecheckSec:    preSec,
		ProjectID:      proj.ID,
		WorkspaceID:    wsID,
		WorkspaceMode:  wsMode,
		SessionMode:    sessMode,
		BaseBranch:     strings.TrimSpace(p.BaseBranch),
		KeepWorktrees:  keepWT,
		Agent:          p.Agent,
		BotID:          botID,
		Model:          modelName,
		Effort:         effort,
		Fast:           fast,
		Permission:     perm,
		Prompt:         p.Prompt,
		TimeoutSec:     timeoutSec,
		UseMemory:      useMem,
		NotifyDesktop:  nDesk,
		NotifyMobile:   nMob,
		NotifyLarkBot:  strings.TrimSpace(p.NotifyLarkBot),
		NotifyLarkChat: strings.TrimSpace(p.NotifyLarkChat),
		NextRunAt:      nextPtr,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := d.store.AddSchedule(sc); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save schedule: %v", err)
	}
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.schedKick()
	return d.buildScheduleInfo(sc, nil, nil, nil, nil), nil
}

func (d *Daemon) scheduleUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleUpdateParams](raw)
	if err != nil {
		return nil, err
	}
	d.sched.mu.Lock()
	defer d.sched.mu.Unlock()

	sc, err := d.store.Schedule(strings.TrimSpace(p.ID))
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
	}
	wasEnabled := sc.Enabled
	prevSessionConfig := sc
	cronChanged := false
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule name required")
		}
		sc.Name = n
	}
	if p.Enabled != nil {
		sc.Enabled = *p.Enabled
	}
	if p.Expr != nil {
		expr := cronx.NormalizePreset(*p.Expr)
		if expr != sc.Expr {
			sc.Expr = expr
			cronChanged = true
		}
	}
	if p.Timezone != nil {
		tz := strings.TrimSpace(*p.Timezone)
		if tz != sc.Timezone {
			sc.Timezone = tz
			cronChanged = true
		}
	}
	if p.GraceMinutes != nil {
		sc.GraceMinutes = max(0, min(24*60, *p.GraceMinutes))
	}
	if p.OverlapPolicy != nil {
		sc.OverlapPolicy = normalizeOverlap(*p.OverlapPolicy)
	}
	if p.PrecheckCmd != nil {
		sc.PrecheckCmd = strings.TrimSpace(*p.PrecheckCmd)
	}
	if p.PrecheckSec != nil {
		sc.PrecheckSec = normalizePrecheckSec(*p.PrecheckSec)
	}
	if p.Workspace != nil {
		if ws := strings.TrimSpace(*p.Workspace); ws != "" {
			w, werr := d.workspace(ws)
			if werr != nil {
				return nil, werr
			}
			sc.WorkspaceID = w.ID
			sc.ProjectID = w.ProjectID
		} else {
			sc.WorkspaceID = ""
		}
	}
	if p.WorkspaceMode != nil {
		sc.WorkspaceMode = normalizeWSMode(*p.WorkspaceMode)
	}
	explicitReuse := false
	if p.SessionMode != nil {
		sm, serr := parseSessionMode(*p.SessionMode)
		if serr != nil {
			return nil, serr
		}
		sc.SessionMode = sm
		explicitReuse = sm == store.ScheduleSessionReuse
	}
	if p.BaseBranch != nil {
		sc.BaseBranch = strings.TrimSpace(*p.BaseBranch)
	}
	if p.KeepWorktrees != nil {
		sc.KeepWorktrees = normalizeKeepWorktrees(*p.KeepWorktrees)
	}
	if p.Agent != nil {
		ag := normalizeScheduleAgent(*p.Agent)
		if !isValidScheduleAgent(ag) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported agent %q (%s)", *p.Agent, allowedScheduleAgents())
		}
		sc.Agent = ag
	}
	if p.Model != nil {
		sc.Model = strings.TrimSpace(*p.Model)
	}
	if p.Effort != nil {
		sc.Effort = strings.TrimSpace(*p.Effort)
	}
	if p.Fast != nil {
		sc.Fast = p.Fast
	}
	if p.Permission != nil {
		sc.Permission = normalizePerm(*p.Permission)
	}
	if p.BotID != nil || p.Bot != nil {
		var botSel string
		if p.BotID != nil {
			botSel = strings.TrimSpace(*p.BotID)
		} else {
			botSel = strings.TrimSpace(*p.Bot)
		}
		if botSel == "" {
			sc.BotID = ""
		} else {
			if p.Agent != nil && sc.Agent == store.ScheduleAgentShell {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "bot and shell executor are exclusive")
			}
			r, rerr := d.findScheduleBot(botSel)
			if rerr != nil {
				return nil, rerr
			}
			sc.BotID = r.ID
			sc.Permission = cmp.Or(r.Permission, store.BotPermAsk)
			sc.Model = r.Model
			sc.Effort = r.Effort
			if ag := agent.NormalizeName(r.Agent); ag != "" {
				if p.Agent != nil && sc.Agent != ag {
					return nil, rpc.Errorf(rpc.CodeBadRequest, "agent conflicts with bound bot agent %q", ag)
				}
				sc.Agent = ag
			} else if sc.Agent == "" || sc.Agent == store.ScheduleAgentShell {
				picked, perr := d.pickDefaultMemberAgentFor(sc.Permission)
				if perr != nil {
					return nil, perr
				}
				sc.Agent = picked
			}
		}
	} else if sc.BotID != "" && p.Agent != nil {
		if sc.Agent == store.ScheduleAgentShell {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "bot and shell executor are exclusive")
		}
		if r, rerr := d.store.Bot(sc.BotID); rerr == nil {
			if ag := agent.NormalizeName(r.Agent); ag != "" && sc.Agent != ag {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "agent conflicts with bound bot agent %q", ag)
			}
		}
	}
	if sc.BotID != "" && sc.Agent == store.ScheduleAgentShell {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot and shell executor are exclusive")
	}
	if p.UseMemory != nil {
		sc.UseMemory = *p.UseMemory
	}
	if p.Prompt != nil {
		pr := strings.TrimSpace(*p.Prompt)
		if pr == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "schedule prompt required")
		}
		sc.Prompt = pr
	}
	if p.TimeoutSec != nil {
		sc.TimeoutSec = normalizeTimeoutSec(*p.TimeoutSec)
	}
	if p.NotifyDesktop != nil {
		sc.NotifyDesktop = *p.NotifyDesktop
	}
	if p.NotifyMobile != nil {
		sc.NotifyMobile = *p.NotifyMobile
	}
	if p.NotifyLarkBot != nil {
		sc.NotifyLarkBot = strings.TrimSpace(*p.NotifyLarkBot)
	}
	if p.NotifyLarkChat != nil {
		sc.NotifyLarkChat = strings.TrimSpace(*p.NotifyLarkChat)
	}
	if err := validateLarkNotifyPair(sc.NotifyLarkBot, sc.NotifyLarkChat); err != nil {
		return nil, err
	}
	// 放行非 Git 项目校验与 shell 字段归一化：必须在 p.NotifyMobile / p.UseMemory 写入之后执行。
	if sc.Agent == store.ScheduleAgentShell {
		if explicitReuse {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "session reuse is not supported for shell executor")
		}
		sc.Permission = ""
		sc.UseMemory = false
		sc.NotifyMobile = false
		sc.SessionMode = store.ScheduleSessionNew
		sc.Model = ""
		sc.Effort = ""
		sc.Fast = nil
	} else {
		if sc.WorkspaceMode != store.ScheduleWSExisting {
			if explicitReuse {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "session reuse requires workspace mode 'existing'")
			}
			sc.SessionMode = store.ScheduleSessionNew
		}
		if sc.Permission == "" {
			if agent.SupportsHardReadOnly(sc.Agent) {
				sc.Permission = store.SchedulePermReadOnly
			} else {
				sc.Permission = store.SchedulePermAsk
			}
		}
		if sc.Permission == store.SchedulePermReadOnly && !agent.SupportsHardReadOnly(sc.Agent) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", sc.Agent)
		}
	}
	// 启用或显式切到 new-per-run 时复核项目存在性与 Git 能力，防止孤儿任务重新启用或非 Git 项目运行必败。
	proj, projErr := d.store.FindProject(sc.ProjectID)
	if sc.Enabled && projErr != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "project not found")
	}
	if p.WorkspaceMode != nil && sc.WorkspaceMode == store.ScheduleWSNewPerRun && projErr == nil {
		var refRepos int
		if sc.WorkspaceID != "" {
			if w, werr := d.store.Workspace(sc.WorkspaceID); werr == nil {
				refRepos = len(w.Repos)
			}
		}
		if proj.Kind != "git" && refRepos == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "project %s is not a git repository; switch workspace mode to existing", proj.Name)
		}
	}

	if sc.Agent == store.ScheduleAgentShell {
		if sc.Agent != prevSessionConfig.Agent || sc.Prompt != prevSessionConfig.Prompt {
			if err := d.deskRejectTerminalPeer(ctx, "schedule.update (agent=shell)"); err != nil {
				return nil, err
			}
		}
	} else if sc.Permission == store.SchedulePermSkip && prevSessionConfig.Permission != store.SchedulePermSkip {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.update (permission=skip)"); err != nil {
			return nil, err
		}
	}
	if sc.PrecheckCmd != "" && sc.PrecheckCmd != prevSessionConfig.PrecheckCmd {
		if err := d.deskRejectTerminalPeer(ctx, "schedule.update (precheckCmd)"); err != nil {
			return nil, err
		}
	}

	now, nextSlot, err := d.validateScheduleCronNext(sc.Expr, sc.Timezone)
	if err != nil {
		return nil, err
	}
	if !sc.Enabled {
		sc.NextRunAt = nil
	} else if !wasEnabled || cronChanged || sc.NextRunAt == nil {
		sc.NextRunAt = &nextSlot
	}
	sc.UpdatedAt = now
	sessionConfigChanged := sc.SessionMode != prevSessionConfig.SessionMode ||
		sc.WorkspaceMode != prevSessionConfig.WorkspaceMode ||
		sc.ProjectID != prevSessionConfig.ProjectID ||
		sc.WorkspaceID != prevSessionConfig.WorkspaceID ||
		sc.Agent != prevSessionConfig.Agent ||
		sc.BotID != prevSessionConfig.BotID ||
		sc.Permission != prevSessionConfig.Permission ||
		sc.Model != prevSessionConfig.Model ||
		sc.Effort != prevSessionConfig.Effort ||
		!boolPtrEqual(sc.Fast, prevSessionConfig.Fast)
	if err := d.store.UpdateSchedule(sc); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "update schedule: %v", err)
	}
	if sessionConfigChanged {
		_ = d.store.SetScheduleSession(sc.ID, "", 0, now)
		sc.SessionWorker = ""
		sc.SessionRuns = 0
	}
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.schedKick()
	unread, _ := d.store.UnreadScheduleCounts()
	return d.buildScheduleInfo(sc, unread, nil, nil, nil), nil
}

type scheduleReorderParams struct {
	Schedules []string `json:"schedules"`
}

func (d *Daemon) scheduleReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleReorderParams](raw)
	if err != nil {
		return nil, err
	}
	d.sched.mu.Lock()
	err = d.store.ReorderSchedules(p.Schedules)
	d.sched.mu.Unlock()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "reorder schedules: %v", err)
	}
	d.emitEvent("schedule", "updated", "", 0)
	return d.scheduleList(ctx, nil)
}

func (d *Daemon) scheduleDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleIDParams](raw)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	d.sched.mu.Lock()
	defer d.sched.mu.Unlock()
	if active, err := d.store.ActiveScheduleRuns(id); err == nil && len(active) > 0 {
		return nil, rpc.Errorf(rpc.CodeConflict, "schedule has active runs; cancel or wait for them to finish before deleting")
	}
	if err := d.store.DeleteSchedule(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "delete schedule: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(d.cfg.Home, "schedules", id)); err != nil {
		log.Printf("remove schedule memory dir %s: %v", id, err)
	}
	d.taskNotify()
	d.emitEvent("schedule", "updated", id, 0)
	return map[string]string{"deleted": id}, nil
}

// scheduleRun 手动触发或试跑一次定时任务（故意绕过 Precheck，同 Orca 约定）。
func (d *Daemon) scheduleRun(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleIDParams](raw)
	if err != nil {
		return nil, err
	}
	d.sched.mu.Lock()
	sc, err := d.store.Schedule(strings.TrimSpace(p.ID))
	if err != nil {
		d.sched.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
	}
	kind := store.ScheduleTriggerManual
	if p.Test {
		kind = store.ScheduleTriggerTest
	}
	now := d.schedNow()
	run, _, err := d.enqueueScheduleRun(ctx, sc, now, kind, now)
	d.sched.mu.Unlock()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "enqueue schedule run: %v", err)
	}
	d.emitEvent("schedule", "updated", sc.ID, 0)
	d.schedKick()
	return run, nil
}

// scheduleCancel 取消单次活跃定时运行（runId）或指定定时任务下的全部活跃运行（id），覆盖排队、门控、纯脚本与 Agent 运行态。
func (d *Daemon) scheduleCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleIDParams](raw)
	if err != nil {
		return nil, err
	}
	rid := strings.TrimSpace(p.RunID)
	sid := strings.TrimSpace(p.ID)
	if rid == "" && sid == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "id or runId required")
	}

	var workersToClose []string
	var canceledIDs []string
	affectedScheds := map[string]bool{}

	d.sched.mu.Lock()
	var targets []store.ScheduleRun
	if rid != "" {
		r, rerr := d.store.ScheduleRun(rid)
		if errors.Is(rerr, store.ErrNotFound) {
			d.sched.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeNotFound, "schedule run not found")
		}
		if rerr != nil {
			d.sched.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeInternal, "load schedule run: %v", rerr)
		}
		if !store.ScheduleRunActive(r.Status) {
			d.sched.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeConflict, "schedule run is not active")
		}
		targets = []store.ScheduleRun{r}
	} else {
		if _, serr := d.store.Schedule(sid); serr != nil {
			d.sched.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeNotFound, "schedule not found")
		}
		active, aerr := d.store.ActiveScheduleRuns(sid)
		if aerr != nil {
			d.sched.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeInternal, "list active schedule runs: %v", aerr)
		}
		targets = active
	}
	now := d.schedNow()
	for _, r := range targets {
		wid, ok := d.cancelScheduleRunCore(r, now, "Canceled by user.")
		if !ok {
			continue
		}
		canceledIDs = append(canceledIDs, r.ID)
		affectedScheds[r.ScheduleID] = true
		if wid != "" {
			workersToClose = append(workersToClose, wid)
		}
	}
	d.sched.mu.Unlock()

	// 严格在释放 sched.mu 后同步关闭关联终端，既防止跨模块锁嵌套，又确保返回后可直接安全删除 schedule。
	for _, wid := range workersToClose {
		d.perms.CancelTerminal(wid)
		if s := d.liveSession(wid); s != nil {
			d.closeSession(s, 2*time.Second)
		}
	}
	if len(canceledIDs) > 0 {
		d.taskNotify()
		for scID := range affectedScheds {
			d.emitEvent("schedule", "updated", scID, 0)
			d.maybePruneScheduleWorktrees(scID)
			d.pruneOldScheduleRuns(scID)
		}
		d.schedKick()
	}
	return map[string]any{"canceled": len(canceledIDs), "runIds": canceledIDs}, nil
}

func (d *Daemon) scheduleMarkRead(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.rejectReadOnlyScheduleCaller(ctx); err != nil {
		return nil, err
	}
	p, err := decodeRPC[scheduleIDParams](raw)
	if err != nil {
		return nil, err
	}
	wantUnread := p.Unread != nil && *p.Unread
	var schedID string
	var changed bool
	if rid := strings.TrimSpace(p.RunID); rid != "" {
		if wantUnread {
			run, rerr := d.store.ScheduleRun(rid)
			if errors.Is(rerr, store.ErrNotFound) {
				return nil, rpc.Errorf(rpc.CodeNotFound, "schedule run not found")
			}
			if rerr != nil {
				return nil, rpc.Errorf(rpc.CodeInternal, "load schedule run: %v", rerr)
			}
			if !store.ScheduleRunCanMarkUnread(run.Status) {
				return nil, rpc.Errorf(rpc.CodeConflict, "schedule run in status %s cannot be marked unread", run.Status)
			}
		}
		var err error
		schedID, changed, err = d.store.SetScheduleRunUnread(rid, wantUnread)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "mark run read: %v", err)
		}
	} else if id := strings.TrimSpace(p.ID); id != "" {
		if wantUnread {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "runId required to mark unread")
		}
		schedID = id
		var err error
		changed, err = d.store.MarkScheduleAllReadChanged(id)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "mark schedule read: %v", err)
		}
	} else {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "id or runId required")
	}
	if changed {
		if wantUnread {
			d.bumpScheduleUnreadGen()
		}
		d.taskNotify()
		d.emitEvent("schedule", "updated", schedID, 0)
	}
	// 标为已读后顺带评估一次旧专属 worktree 清理（实际是否回收仍由活跃状态与 Git 改动保护决定）
	if !wantUnread {
		d.maybePruneScheduleWorktrees(schedID)
	}
	return map[string]bool{"ok": true}, nil
}

// scheduleMemoryWrite 供正在运行的调度 worker 安全更新其所属定时任务的 memory.md（即使处于硬只读沙箱中也可写且绝不越权）。
func (d *Daemon) scheduleMemoryWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[scheduleMemoryWriteParams](raw)
	if err != nil {
		return nil, err
	}
	// 经内核 peerPID 校验调用方终端身份，防止其他终端伪造 caller 篡改本定时任务的 memory.md。
	callerInfo, err := d.resolveBotCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	callerID := strings.TrimSpace(callerInfo.TerminalID)
	if callerID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "caller terminal required")
	}
	sc, run, err := d.store.ScheduleByWorker(callerID)
	isActiveReuse := err == nil && sc.SessionMode == store.ScheduleSessionReuse && sc.SessionWorker == callerID
	if err != nil || (run.Status != store.ScheduleRunRunning && !isActiveReuse) {
		return nil, rpc.Errorf(rpc.CodeConflict, "caller is not an active scheduled task worker")
	}
	if !sc.UseMemory {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "cross-run memory is disabled for this schedule")
	}
	if len(p.Body) > schedMaxMemoryWrite {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "memory exceeds %d bytes", schedMaxMemoryWrite)
	}
	if err := d.writeScheduleMemoryAtomic(sc.ID, p.Body); err != nil {
		return nil, err
	}
	d.emitEvent("schedule", "updated", sc.ID, 0)
	return map[string]any{"scheduleId": sc.ID, "bytes": len(p.Body)}, nil
}

func (d *Daemon) writeScheduleMemoryAtomic(scheduleID, body string) error {
	memPath := d.scheduleMemoryPath(scheduleID)
	if err := os.MkdirAll(filepath.Dir(memPath), 0o700); err != nil {
		return rpc.Errorf(rpc.CodeInternal, "create memory dir: %v", err)
	}
	// 拒绝写入符号链接
	if fi, serr := os.Lstat(memPath); serr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return rpc.Errorf(rpc.CodeConflict, "refusing to write symlink memory file")
	}
	tmp := memPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return rpc.Errorf(rpc.CodeInternal, "write memory: %v", err)
	}
	if err := os.Rename(tmp, memPath); err != nil {
		_ = os.Remove(tmp)
		return rpc.Errorf(rpc.CodeInternal, "save memory: %v", err)
	}
	return nil
}

// scheduleLarkTargets 返回本节点已配置的飞书机器人及其已绑定群聊，供定时任务直推选择。
func (d *Daemon) scheduleLarkTargets(context.Context, json.RawMessage) (any, error) {
	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		return []scheduleLarkTarget{}, nil
	}
	var out []scheduleLarkTarget
	seen := map[string]bool{}
	for _, bot := range cfg.Bots {
		if !bot.Enabled || bot.IsUserMode() || strings.TrimSpace(bot.Profile) == "" {
			continue
		}
		for _, ch := range bot.Chats {
			if strings.TrimSpace(ch.ChatID) == "" {
				continue
			}
			key := bot.ID + "|" + ch.ChatID
			if seen[key] {
				continue
			}
			seen[key] = true
			label := ch.Name
			if label == "" {
				label = ch.ChatID
			}
			out = append(out, scheduleLarkTarget{
				BotID:   bot.ID,
				BotName: bot.Name,
				ChatID:  ch.ChatID,
				Label:   fmt.Sprintf("%s / %s", bot.Name, label),
			})
		}
	}
	return out, nil
}
