package daemon

import (
	"cmp"
	"context"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

// discSoftStopFallbackTimeout 是软停发送单次 Esc 后等待 worker 回到就绪态的兜底超时；测试可覆盖改短。
var discSoftStopFallbackTimeout = 5 * time.Second

type stopExecMode int

const (
	// stopExecUser 表示普通用户主动停止：满足条件时优先走单 Esc 软停，保留热 worker 进程与上下文。
	stopExecUser stopExecMode = iota
	// stopExecForceHard 表示抢占放行（interrupt_prev）等必须立即释放热会话的停止路径，始终走硬停。
	stopExecForceHard
)

type stopExecOptions struct {
	mode            stopExecMode
	rejectStarting  bool
	pauseLocalQueue bool
	skipKick        bool
	actorID         string
	actorName       string
}

// softStopState 按 worker 维度维护单调递增的软停令牌，防止同一 worker 上旧软停的延迟兜底定时器干扰新软停。
type softStopState struct {
	mu     sync.Mutex
	seq    uint64
	tokens map[string]uint64
}

type softStopWatch struct {
	workerID    string
	memberID    string
	taskID      string
	runGen      int64
	token       uint64
	stopAt      time.Time
	prevRoundAt time.Time
}

func (d *Daemon) nextSoftStopToken(workerID string) uint64 {
	d.disc.softStop.mu.Lock()
	defer d.disc.softStop.mu.Unlock()
	d.disc.softStop.seq++
	tok := d.disc.softStop.seq
	if d.disc.softStop.tokens == nil {
		d.disc.softStop.tokens = make(map[string]uint64)
	}
	d.disc.softStop.tokens[workerID] = tok
	return tok
}

func (d *Daemon) isCurrentSoftStopToken(workerID string, token uint64) bool {
	d.disc.softStop.mu.Lock()
	defer d.disc.softStop.mu.Unlock()
	return d.disc.softStop.tokens[workerID] == token
}

func (d *Daemon) clearSoftStopToken(workerID string, token uint64) {
	d.disc.softStop.mu.Lock()
	defer d.disc.softStop.mu.Unlock()
	if d.disc.softStop.tokens[workerID] == token {
		delete(d.disc.softStop.tokens, workerID)
	}
}

// stopActiveExecution 是飞书、桌面、手机、CLI 四端共用的进行中轮次停止核心：
// 严格遵循 8e8558a8 的顺序——先结算主轮次，再在 dispatchMu 保护下级联取消本轮派出的托管子任务，
// 软停场景下仅在结算完成后向终端发送 1 次 0x1b，防止 checkDiscWorkerIdle 抢先记为 interrupted。
func (d *Daemon) stopActiveExecution(ctx context.Context, x store.Execution, opts stopExecOptions) error {
	if opts.rejectStarting && x.State == store.ExecStarting {
		return rpc.Errorf(rpc.CodeConflict, "execution %s is still starting; try again in a moment", x.ID)
	}
	_, err := withWorkspaceOp(d, ctx, func(context.Context) (struct{}, error) {
		const stopReason = "stopped by the user"
		d.freezeExecModel(x.ID, x.Agent, x.Worker)
		d.finalizeTraceAsync(x.ID, x.Worker)

		cancelOrigins := func() {
			// 单轮用户主动停止只取消显式 --dispatch 托管查询子任务，不误杀同轮派出的独立纯本地开发子任务；
			// 强制抢占（stopExecForceHard）仍连同本轮全部子任务一起终止。
			if opts.mode == stopExecUser {
				d.cancelManagedOriginTasksForExecBy(x.Discussion, x.ID, stopReason, opts.actorID, opts.actorName)
			} else {
				d.cancelOriginTasksForExecBy(x.Discussion, x.ID, stopReason, opts.actorID, opts.actorName)
			}
		}

		if d.shouldSoftStopExecution(x, opts.mode) {
			if _, ok, serr := d.store.StopRunningExecutionKeepWorker(x.TaskID, x.ID, stopReason, opts.pauseLocalQueue, time.Now()); serr == nil && ok {
				s := d.liveSession(x.Worker)
				d.cleanupUndeliveredNativeSyncDigests(x, s)
				d.cleanupGrokHookOnlyUserDigest(x.Member, x.ID, s)
				cancelOrigins()
				d.perms.CancelTerminal(x.Worker)
				if s != nil && s.Running() {
					stopAt := time.Now()
					prevRoundAt := s.lastRoundStart()
					runGen := s.runGen
					// 先记录软停代次再发送 0x1b，防止处于 150ms 提交窗口的 deliver 醒来后补发 \r。
					s.noteSoftStop()
					// 严格只发送 1 次 0x1b：Claude/Codex/Grok 连按多次 Esc 会弹出回退菜单或清空输入框草稿。
					_ = s.Inject([]byte{0x1b})
					s.resetDiscussionTurn()
					s.discardRoundSyncHookEvents(roundStartFor(s, x), stopAt)
					d.scheduleSoftStopFallback(softStopWatch{
						workerID:    x.Worker,
						memberID:    x.Member,
						taskID:      x.TaskID,
						runGen:      runGen,
						token:       d.nextSoftStopToken(x.Worker),
						stopAt:      stopAt,
						prevRoundAt: prevRoundAt,
					})
				} else if m, merr := d.store.Member(x.Member); merr == nil && m.Worker == x.Worker && m.TaskID == x.TaskID {
					// 终端在结算瞬间已退出，顺手解绑避免成员残留死 worker 绑定。
					_, _ = d.store.ReleaseWorker(x.Member, true)
				}
				d.taskNotify()
				if !opts.skipKick {
					d.discKick()
				}
				d.kickNativeBotSync(x.Worker)
				d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, stopReason)
				return struct{}{}, nil
			}
		}

		s := d.liveSession(x.Worker)
		d.store.EndTaskWithQueuePause(x.TaskID, store.TaskStopped, nil, store.ExecStopped, stopReason, false, opts.pauseLocalQueue, time.Now())
		d.cleanupUndeliveredNativeSyncDigests(x, s)
		d.cleanupGrokHookOnlyUserDigest(x.Member, x.ID, s)
		cancelOrigins()
		d.perms.CancelTerminal(x.Worker)
		d.destroyTerminal(x.Worker, 2*time.Second)
		d.taskNotify()
		if !opts.skipKick {
			d.discKick()
		}
		d.larkOnExecFinished(x.Discussion, x.ID, store.ExecStopped, stopReason)
		return struct{}{}, nil
	})
	return err
}

// shouldSoftStopExecution 判断当前停止请求是否走单 Esc 软停：
// 仅普通用户主动停止且成员不存在待生效权限/配置轮换时允许软停；
// 满足前提后，当讨论存在其他轮次在途子任务（hasOtherOrigins）或目标成员为原生 claude / codex 时，优先保留热 worker。
func (d *Daemon) shouldSoftStopExecution(x store.Execution, mode stopExecMode) bool {
	if mode != stopExecUser {
		return false
	}
	if x.State != store.ExecRunning && x.State != store.ExecWaiting {
		return false
	}
	if x.Worker == "" || x.TaskID == "" || d.store == nil || x.Member == "" {
		return false
	}
	s := d.liveSession(x.Worker)
	if s == nil || !s.Running() {
		return false
	}
	// 安全边界优先于 hasOtherRunningOrigins：凡权限或配置待轮换，一律强制硬停销毁旧 worker。
	m, merr := d.store.Member(x.Member)
	if merr != nil || m.ApplyPending || (m.WorkerConfig != 0 && m.WorkerConfig != m.ConfigVersion) {
		return false
	}
	if d.hasOtherRunningOrigins(x.Discussion, x.ID) {
		return true
	}
	return d.isNativeSoftStopAgent(x, m, s)
}

// hasOtherRunningOrigins 检查讨论中是否存在属于其他轮次的在途托管子任务（需保留主会话终端承接并行单子）。
func (d *Daemon) hasOtherRunningOrigins(discKey, execID string) bool {
	if d.store == nil || discKey == "" {
		return false
	}
	runningOrigins, err := d.store.RunningTaskOriginsForDiscussion(discKey)
	if err != nil {
		return false
	}
	for _, o := range runningOrigins {
		if o.OriginExec != execID {
			return true
		}
	}
	return false
}

// isNativeSoftStopAgent 判定目标成员是否属于允许软停的原生 claude / codex 会话。
func (d *Daemon) isNativeSoftStopAgent(x store.Execution, m store.Member, s *session) bool {
	if d.store == nil || x.Discussion == "" {
		return false
	}
	disc, derr := d.store.Discussion(x.Discussion)
	if derr != nil || !d.isNativeBotSession(disc, m) {
		return false
	}
	ag := agent.NormalizeName(cmp.Or(m.Agent, x.Agent))
	if ag == "" && s != nil {
		ag = agent.NormalizeName(s.agentName())
	}
	return ag == "claude" || ag == "codex"
}

// scheduleSoftStopFallback 在不持有任何锁的前提下安排软停超时兜底定时器。
func (d *Daemon) scheduleSoftStopFallback(w softStopWatch) {
	wait := discSoftStopFallbackTimeout
	if wait <= 0 {
		wait = 5 * time.Second
	}
	time.AfterFunc(wait, func() {
		d.runSoftStopFallback(w)
	})
}

// runSoftStopFallback 在软停超时后复核代次、归属与轮次状态，仅当原终端确实仍卡住未就绪时转硬停。
func (d *Daemon) runSoftStopFallback(w softStopWatch) {
	defer d.clearSoftStopToken(w.workerID, w.token)
	if d.stopping.Load() || d.exiting.Load() || d.handoff.active() || d.store == nil {
		return
	}
	if !d.isCurrentSoftStopToken(w.workerID, w.token) {
		return
	}
	// 无锁快检：多数已顺利回到空闲或已开始新轮次的场景直接返回，不争用终端锁。
	if !d.shouldEscalateSoftStop(d.liveSession(w.workerID), w) {
		return
	}
	// 持单终端生命周期锁二次复核后再解绑并关闭（不持 dispatchMu 或 startMu，严守 lockTerminal -> startMu 锁序）。
	escalated := func() bool {
		unlock := d.lockTerminal(w.workerID)
		defer unlock()
		if d.stopping.Load() || d.exiting.Load() || d.handoff.active() || d.store == nil {
			return false
		}
		if !d.isCurrentSoftStopToken(w.workerID, w.token) {
			return false
		}
		cur := d.liveSession(w.workerID)
		if !d.shouldEscalateSoftStop(cur, w) {
			return false
		}
		// 用 force=true 解绑：若下一轮仅处于 queued 等待卡死的 worker 也能顺利释放并由新 worker 接手；
		// 若新轮次已进入 starting/running/waiting，ReleaseWorker 会在事务内以 ErrBusyMember 拒绝。
		old, rerr := d.store.ReleaseWorker(w.memberID, true)
		if rerr != nil || old.Worker != w.workerID {
			return false
		}
		d.perms.CancelTerminal(w.workerID)
		_, _ = d.closeSessionLocked(cur, 2*time.Second, false, true)
		return true
	}()
	if escalated {
		d.taskNotify()
		d.discKick()
	}
}

// shouldEscalateSoftStop 校验软停超时转硬停的全部守卫条件：
// 1. 终端仍存活且运行代次（runGen）未变；
// 2. 终端尚未回到就绪态，且发 Esc 之后未曾退回过空闲；
// 3. worker 仍归属该成员且绑定任务未换；
// 4. 期间没有任何新轮次启动（内存派发时间、任务状态、活跃执行表三重核对）。
func (d *Daemon) shouldEscalateSoftStop(cur *session, w softStopWatch) bool {
	if cur == nil || !cur.Running() || cur.runGen != w.runGen {
		return false
	}
	if cur.discussionReady() {
		return false
	}
	if idleAt := cur.lastIdle(); !idleAt.IsZero() && idleAt.After(w.stopAt) {
		return false
	}
	if roundAt := cur.lastRoundStart(); !roundAt.IsZero() && roundAt.After(w.prevRoundAt) {
		return false
	}
	m, merr := d.store.Member(w.memberID)
	if merr != nil || m.RemovedAt != nil || m.Worker != w.workerID || m.TaskID != w.taskID {
		return false
	}
	t, terr := d.store.Task(w.taskID)
	if terr != nil || t.Status != store.TaskStopped || t.Worker != w.workerID {
		return false
	}
	active, aerr := d.store.ActiveExecutions()
	if aerr != nil {
		return false
	}
	for _, ax := range active {
		if ax.Worker == w.workerID || ax.Member == w.memberID || ax.TaskID == w.taskID {
			return false
		}
	}
	return true
}
