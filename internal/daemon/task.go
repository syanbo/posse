package daemon

// 多 agent 编排：派发方（一个 agent，或在界面里操作的用户）把任务派给新开的 worker agent。
// worker 用 posse task ask/check/done 和派发方通信。有新消息时 posse 给对方一行提醒，让它去读收件箱：
// 有 hook 的 agent 在工具做完或本轮结束时由 hook 交给它（takeNudge），否则等它空闲时往终端里输入（deliver）。

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/history"
	"posse/internal/nativechat"
	"posse/internal/rpc"
	"posse/internal/sandbox"
	"posse/internal/store"
)

const (
	// worker 还能再派 worker，层数超过这个值就拒绝，防止失控地递归派发
	maxTaskDepth = 3
	// 用户最近这么久内在终端里打过字，就先不往里注入提醒，免得和用户输入混在一起
	nudgeQuiet = 5 * time.Second
	// 低于常见 agent 的 shell 工具 10 分钟上限，超时前能把续等命令交给 worker
	defaultAskTimeout = 9 * time.Minute
)

type taskInfo struct {
	store.Task
	BotName         string                `json:"botName,omitempty"`
	Workspace       string                `json:"workspace"`
	WorkspaceKind   string                `json:"workspaceKind,omitempty"`
	Branch          string                `json:"branch,omitempty"`
	BaseRef         string                `json:"baseRef,omitempty"`
	Repos           []store.WorkspaceRepo `json:"repos,omitempty"`           // 多仓库的 worktree 工作区里的仓库
	Terminal        *terminalInfo         `json:"terminal,omitempty"`        // worker 终端还在时的状态
	NativeSessionID string                `json:"nativeSessionId,omitempty"` // worker 对应的原生会话 ID，供已结束任务精准回跳历史
	TranscriptPath  string                `json:"transcriptPath,omitempty"`  // worker 对应的原生会话日志路径
	Questions       int                   `json:"questions"`                 // 还没回复的问题
	Messages        []store.Message       `json:"messages,omitempty"`
	Screen          []string              `json:"screen,omitempty"`
	ScheduleID      string                `json:"scheduleId,omitempty"` // 所属定时任务 ID，非空时由定时收件箱统一通知
}

// taskInfo 的 idx 为 nil 时逐条查询工作区和项目，列表接口传入批量查好的 idx。
func (d *Daemon) taskInfo(t store.Task, questions map[string]int, idx *workspaceIndex) taskInfo {
	info := taskInfo{Task: t, Questions: questions[t.ID]}
	if t.BotID != "" && d.store != nil {
		if r, err := d.store.Bot(t.BotID); err == nil {
			info.BotName = r.Name
		}
	}
	var w store.Workspace
	found := false
	if idx != nil {
		w, found = idx.workspaces[t.WorkspaceID]
	} else if ws, err := d.store.Workspace(t.WorkspaceID); err == nil {
		w, found = ws, true
	}
	if found {
		label := ""
		if idx != nil {
			label = idx.label(w)
		} else {
			label = d.workspaceLabel(w)
		}
		info.Workspace, info.WorkspaceKind, info.Branch, info.BaseRef, info.Repos = label, w.Kind, w.Branch, w.BaseRef, w.Repos
	} else {
		info.Workspace = "(removed workspace)"
	}
	if s := d.liveSession(t.Worker); s != nil {
		ti := d.terminalInfo(s)
		info.Terminal = &ti
	}
	return info
}

// taskChanged 返回一个在任务或消息下次变化时关闭的 channel。
func (d *Daemon) taskChanged() <-chan struct{} {
	d.tmu.Lock()
	defer d.tmu.Unlock()
	return d.tchanged
}

// waitingOn 记下 caller 开始等任务，返回的函数在等完时调用。
func (d *Daemon) waitingOn(caller string) func() {
	d.tmu.Lock()
	if d.waiting == nil {
		d.waiting = map[string]int{}
	}
	d.waiting[caller]++
	d.tmu.Unlock()
	return func() {
		d.tmu.Lock()
		if d.waiting[caller]--; d.waiting[caller] <= 0 {
			delete(d.waiting, caller)
		}
		d.tmu.Unlock()
	}
}

// waitingTasks 报告终端是不是正阻塞在 task wait 里。
func (d *Daemon) waitingTasks(terminalID string) bool {
	d.tmu.Lock()
	defer d.tmu.Unlock()
	return d.waiting[terminalID] > 0
}

func (d *Daemon) taskNotify() {
	d.taskVersion.Add(1)
	d.tmu.Lock()
	close(d.tchanged)
	d.tchanged = make(chan struct{})
	d.tmu.Unlock()
	d.emitEvent("task", "updated", "", 0)
}

// --- 派发

// maxDispatchedTasksPerDiscussion 是同一讨论通过 --dispatch 并发在途托管子任务的默认上限。
var maxDispatchedTasksPerDiscussion = 3

// originWorkerReclaimGrace 是托管子任务结束后自动关闭子 worker 终端释放内存的宽限时间。
var originWorkerReclaimGrace = 90 * time.Second

// maxTaskGroupSize 是单次并发多模型派单（task.start_group）允许的最大目标数。
const maxTaskGroupSize = 4

type taskStartParams struct {
	Caller    string   `json:"caller"` // 调用方终端（POSSE_TERMINAL_ID），即派发方
	Cwd       string   `json:"cwd"`
	Workspace string   `json:"workspace"`
	Worktree  string   `json:"worktree"` // 为 worker 新建这个名字的 git worktree
	Base      string   `json:"base"`
	Repos     []string `json:"repos"` // 多仓库目录上建 worktree 时放进去的仓库
	NoSetup   bool     `json:"noSetup,omitempty"`
	Bot       string   `json:"bot,omitempty"`
	BotID     string   `json:"botId,omitempty"`
	Agent     string   `json:"agent"`
	agent.Model
	Command  []string `json:"command"` // 不用 agent 时直接运行的命令
	Title    string   `json:"title"`
	Spec     string   `json:"spec"`
	Group    string   `json:"group"`
	Dispatch bool     `json:"dispatch,omitempty"` // 讨论主会话托管派单模式：daemon 强制 readonly + 同工作区 + 并发上限 + origin 回传
	ReplyTo  string   `json:"replyTo,omitempty"`  // 可选：托管派单对应的原始飞书消息 ID（om_xxx）
	Cols     int      `json:"cols"`
	Rows     int      `json:"rows"`
}

type taskStartGroupParams struct {
	Caller    string             `json:"caller"`
	Cwd       string             `json:"cwd"`
	Workspace string             `json:"workspace"`
	Worktree  string             `json:"worktree"`
	Base      string             `json:"base"`
	Repos     []string           `json:"repos"`
	NoSetup   bool               `json:"noSetup,omitempty"`
	Title     string             `json:"title"`
	Spec      string             `json:"spec"`
	Targets   []agent.TargetSpec `json:"targets"`
	Cols      int                `json:"cols"`
	Rows      int                `json:"rows"`
}

type taskGroupStartResult struct {
	Group string     `json:"group"`
	Tasks []taskInfo `json:"tasks"`
}

func (d *Daemon) taskStartGroup(ctx context.Context, raw json.RawMessage) (any, error) {
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p taskStartGroupParams) (any, error) {
		return d.taskStartGroupRun(ctx, p)
	})
}

func groupWorktreeShortAgent(name string) string {
	switch agent.NormalizeName(name) {
	case "antigravity":
		return "agy"
	default:
		return agent.NormalizeName(name)
	}
}

func (d *Daemon) taskStartGroupRun(ctx context.Context, p taskStartGroupParams) (any, error) {
	p.Spec = strings.TrimSpace(p.Spec)
	if p.Spec == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "spec required")
	}
	if len(p.Targets) < 2 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "task.start_group requires at least 2 targets")
	}
	if len(p.Targets) > maxTaskGroupSize {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "too many targets (%d/%d)", len(p.Targets), maxTaskGroupSize)
	}
	preCaller, cerr := d.resolveBotCaller(ctx, p.Caller)
	if cerr != nil {
		return nil, cerr
	}
	if preCaller.Trust == store.TrustExternal {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session can only start tasks via managed --dispatch")
	}
	if preCaller.IsReadOnly {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot start group tasks")
	}
	if preCaller.FromPeerPID && preCaller.TerminalID != "" {
		p.Caller = preCaller.TerminalID
	}
	if depth := d.taskDepth(p.Caller); depth >= maxTaskDepth {
		return nil, rpc.Errorf(rpc.CodeConflict, "workers are already nested %d deep; do this task yourself", depth)
	}
	// 全量预检所有 target，避免起了一半才因参数/未安装失败。
	targets := make([]agent.TargetSpec, len(p.Targets))
	for i, rawTarget := range p.Targets {
		name := agent.NormalizeName(rawTarget.Agent)
		if name == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "target #%d missing agent", i+1)
		}
		if err := d.checkEnabled(name); err != nil {
			return nil, err
		}
		if slices.Contains(agent.Known, name) && !d.agentInstalled(name) {
			have := "none of " + strings.Join(agent.Known, ", ")
			if got := d.enabledAgents(); len(got) > 0 {
				have = strings.Join(got, ", ")
			}
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%s is not installed on this Mac (installed: %s)", name, have)
		}
		if err := d.validateLaunchConfig(name, rawTarget.Model, ""); err != nil {
			return nil, err
		}
		targets[i] = agent.TargetSpec{Agent: name, Model: rawTarget.Model}
	}
	// 预检基础工作区、派生 worktree 命名冲突与仓库 setup 信任门禁，保证失败零残留。
	var baseWS store.Workspace
	var err error
	if p.Workspace != "" {
		baseWS, err = d.workspace(p.Workspace)
	} else {
		baseWS, err = d.currentWorkspace(p.Caller, p.Cwd)
	}
	if err != nil {
		return nil, err
	}
	var wtNames []string
	if strings.TrimSpace(p.Worktree) != "" {
		prefix := strings.TrimSpace(p.Worktree)
		if err := validName(prefix); err != nil {
			return nil, err
		}
		proj, perr := d.store.FindProject(baseWS.ProjectID)
		if perr != nil {
			return nil, perr
		}
		if !p.NoSetup && strings.TrimSpace(proj.SetupScript) == "" {
			rinfo, rerr := inspectRepoSetup(proj)
			if rerr != nil {
				return nil, rerr
			}
			if rinfo.Exists && !rinfo.Trusted {
				shortHash := rinfo.Hash
				if len(shortHash) > 12 {
					shortHash = shortHash[:12]
				}
				return nil, rpc.Errorf(rpc.CodePermissionDenied,
					"untrusted repo setup script %s (sha256:%s) in project %s; run `posse project trust-setup %s` or pass --no-setup to skip",
					repoWorktreeSetupRel, shortHash, proj.Name, proj.Name)
			}
		}
		existingWS, _ := d.store.Workspaces(proj.ID)
		used := make(map[string]bool, len(existingWS))
		for _, w := range existingWS {
			used[w.Name] = true
		}
		wtNames = make([]string, len(targets))
		for i, tg := range targets {
			name := fmt.Sprintf("%s-%d-%s", prefix, i+1, groupWorktreeShortAgent(tg.Agent))
			if err := validName(name); err != nil {
				return nil, err
			}
			if used[name] {
				return nil, rpc.Errorf(rpc.CodeConflict, "workspace %s/%s already exists", proj.Name, name)
			}
			if _, serr := os.Stat(filepath.Join(d.worktreeRoot(), proj.Name, name)); serr == nil {
				return nil, rpc.Errorf(rpc.CodeConflict, "worktree directory %s already exists", name)
			}
			used[name] = true
			wtNames[i] = name
		}
	}
	groupID := store.NewID("g_")
	type startedItem struct {
		info          taskInfo
		createdWT     bool
		branchCreated bool
		workspaceID   string
	}
	started := make([]startedItem, 0, len(targets))
	rollback := func() {
		for i := len(started) - 1; i >= 0; i-- {
			it := started[i]
			_, _ = d.store.FinishTask(it.info.ID, store.TaskStopped, "group start rolled back", "", time.Now())
			// 启动半途回滚时同步清除刚登记的 task_origins，避免向协调者注入虚假的用户停止注记。
			_ = d.store.DeleteTaskOrigin(it.info.ID)
			if it.info.Worker != "" {
				d.destroyTerminal(it.info.Worker, 2*time.Second)
			}
			if it.createdWT && it.workspaceID != "" {
				if w, werr := d.store.Workspace(it.workspaceID); werr == nil {
					d.cleanupOwnedWorktree(ctx, w, it.branchCreated)
				}
			}
		}
		d.taskNotify()
	}
	for i, tg := range targets {
		single := taskStartParams{
			Caller:    p.Caller,
			Cwd:       p.Cwd,
			Workspace: baseWS.ID,
			Base:      p.Base,
			Repos:     p.Repos,
			NoSetup:   p.NoSetup,
			Agent:     tg.Agent,
			Model:     tg.Model,
			Title:     p.Title,
			Spec:      p.Spec,
			Group:     groupID,
			Cols:      p.Cols,
			Rows:      p.Rows,
		}
		if len(wtNames) > 0 {
			single.Worktree = wtNames[i]
		}
		ti, createdWT, branchCreated, serr := d.taskStartRunWithMeta(ctx, single)
		if serr != nil {
			rollback()
			return nil, serr
		}
		started = append(started, startedItem{
			info:          ti,
			createdWT:     createdWT,
			branchCreated: branchCreated,
			workspaceID:   ti.WorkspaceID,
		})
	}
	out := make([]taskInfo, len(started))
	for i, it := range started {
		out[i] = it.info
	}
	return taskGroupStartResult{Group: groupID, Tasks: out}, nil
}

func mapBotPermissionToAgent(perm string) string {
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case store.BotPermReadOnly:
		return agent.PermissionReadOnly
	case store.BotPermSkip:
		return agent.PermissionSkip
	default:
		return agent.PermissionAsk
	}
}

func (d *Daemon) taskStart(ctx context.Context, raw json.RawMessage) (any, error) {
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p taskStartParams) (any, error) {
		return d.taskStartRun(ctx, p)
	})
}

func (d *Daemon) taskStartRun(ctx context.Context, p taskStartParams) (any, error) {
	ti, _, _, err := d.taskStartRunWithMeta(ctx, p)
	return ti, err
}

func (d *Daemon) taskStartRunWithMeta(ctx context.Context, p taskStartParams) (taskInfo, bool, bool, error) {
	p.Agent = agent.NormalizeName(p.Agent)
	p.Spec = strings.TrimSpace(p.Spec)
	if p.Spec == "" {
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "spec required")
	}
	preCallerTrust := ""
	var callerMaxPerm, callerMinSandbox string
	if preCaller, cerr := d.resolveBotCaller(ctx, p.Caller); cerr != nil {
		return taskInfo{}, false, false, cerr
	} else {
		preCallerTrust = preCaller.Trust
		callerMaxPerm = preCaller.Permission
		callerMinSandbox = preCaller.Sandbox
		if preCaller.Trust == store.TrustExternal && !p.Dispatch {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodePermissionDenied, "external session can only start tasks via managed --dispatch")
		}
		if preCaller.IsReadOnly && !p.Dispatch {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodePermissionDenied, "read-only session can only start tasks via managed --dispatch")
		}
		if preCaller.FromPeerPID && preCaller.TerminalID != "" {
			p.Caller = preCaller.TerminalID
		}
	}
	botSel := cmp.Or(strings.TrimSpace(p.BotID), strings.TrimSpace(p.Bot))
	var dispatchOrigin *store.TaskOrigin
	if p.Dispatch {
		if isDesktopRequest(ctx) {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "managed dispatch is only allowed from an active discussion worker")
		}
		// 串行化托管派单并发上限检查与原子建单，杜绝同轮并发请求绕过 3 并发上限
		d.dispatchMu.Lock()
		defer d.dispatchMu.Unlock()

		callerInfo, cerr := d.resolveBotCaller(ctx, p.Caller)
		if cerr != nil {
			return taskInfo{}, false, false, cerr
		}
		if _, hasPeer := rpc.PeerPID(ctx); hasPeer && !callerInfo.FromPeerPID {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "managed dispatch requires a verified live discussion worker process")
		}
		if callerInfo.TerminalID == "" {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "managed dispatch requires a live discussion worker caller")
		}
		if callerInfo.IsSchedule {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "scheduled worker cannot nest managed dispatch")
		}
		if d.isDispatchedTaskWorker(callerInfo.TerminalID) {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "dispatched task worker cannot nest managed dispatch")
		}
		m, merr := d.store.MemberByWorker(callerInfo.TerminalID)
		if merr != nil || m.Discussion == "" {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "managed dispatch is only allowed from an active discussion member")
		}
		if botSel == "" {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "managed dispatch requires --bot")
		}
		if len(p.Command) > 0 || p.Worktree != "" || p.Base != "" || len(p.Repos) > 0 || p.Workspace != "" || p.Agent != "" || !p.Model.IsZero() {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "managed dispatch forbids worktree, workspace, agent, model, or command overrides")
		}
		running, rerr := d.store.RunningTaskOriginsForDiscussion(m.Discussion)
		if rerr != nil {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeInternal, "check active dispatched tasks: %v", rerr)
		}
		if activeManaged := countManagedRunningOrigins(running); maxDispatchedTasksPerDiscussion > 0 && activeManaged >= maxDispatchedTasksPerDiscussion {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "too many active dispatched tasks (%d/%d); wait for one to finish", activeManaged, maxDispatchedTasksPerDiscussion)
		}
		// 锁定调用方当前工作区，禁止借 cwd 越界到其他项目
		p.Caller = callerInfo.TerminalID
		p.Workspace = m.WorkspaceID
		p.Cwd = ""
		var originExec, quoteMsgID, threadID, originReplyTo string
		if m.TaskID != "" {
			if ax, axerr := d.store.ActiveExecutionForTask(m.TaskID); axerr == nil {
				originExec = ax.ID
				quoteMsgID = ax.Message
			}
		}
		if originExec == "" {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "managed dispatch requires an active execution round")
		}
		if originExec != "" {
			if oc, ocerr := d.store.LarkCard("exec", originExec); ocerr == nil {
				originReplyTo = strings.TrimSpace(oc.ReplyTo)
				threadID = strings.TrimSpace(oc.ThreadID)
			}
		}
		replyTo := strings.TrimSpace(p.ReplyTo)
		if replyTo == "" {
			replyTo = originReplyTo
		}
		if replyTo != "" {
			if !isValidLarkMessageID(replyTo) {
				return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "invalid replyTo message id %q", replyTo)
			}
			if replyTo != originReplyTo && !d.store.DiscussionHasLarkMessage(m.Discussion, replyTo) {
				return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "replyTo %q does not belong to discussion %s", replyTo, m.Discussion)
			}
		}
		dispatchOrigin = &store.TaskOrigin{
			DiscussionKey: m.Discussion,
			MemberID:      m.ID,
			OriginExec:    originExec,
			ReplyTo:       replyTo,
			ThreadID:      threadID,
			QuoteMsgID:    quoteMsgID,
		}
	} else if p.Caller != "" && !isDesktopRequest(ctx) {
		// 活跃原生机器人未显式传 --dispatch 派发子任务时，自动登记纯本地托管归属：
		// 子任务结束经 deliverOriginTaskResult 落本地托管回传卡并唤醒机器人，物理隔离飞书外发且不占 --dispatch 配额。
		if m, merr := d.store.MemberByWorker(p.Caller); merr == nil && m.Discussion != "" && m.RemovedAt == nil {
			if disc, derr := d.store.Discussion(m.Discussion); derr == nil && disc.Status == store.DiscussionActive && d.isNativeBotSession(disc, m) {
				var originExec, quoteMsgID, callerOpenID string
				trust := cmp.Or(preCallerTrust, store.TrustOwner)
				if m.TaskID != "" {
					if ax, axerr := d.store.ActiveExecutionForTask(m.TaskID); axerr == nil {
						originExec = ax.ID
						quoteMsgID = ax.Message
						if ax.Trust != "" {
							trust = store.MinTrust(trust, ax.Trust)
						}
						callerOpenID = ax.CallerOpenID
					}
				}
				dispatchOrigin = &store.TaskOrigin{
					DiscussionKey: m.Discussion,
					MemberID:      m.ID,
					OriginExec:    originExec,
					ReplyTo:       "",
					QuoteMsgID:    quoteMsgID,
					Trust:         trust,
					CallerOpenID:  callerOpenID,
					LocalOnly:     true,
				}
			}
		}
	}
	var botPtr *store.Bot
	var taskPerm, taskSandbox string
	if botSel != "" {
		if len(p.Command) > 0 {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "bot and command are exclusive")
		}
		r, rerr := d.findScheduleBot(botSel)
		if rerr != nil {
			return taskInfo{}, false, false, rerr
		}
		botPtr = &r
		eff := agent.EffectivePolicy(r.Permission, r.Sandbox, callerMaxPerm, callerMinSandbox, preCallerTrust)
		taskPerm = eff.Permission
		if taskPerm == "" {
			taskPerm = store.BotPermAsk
		}
		taskSandbox = eff.Sandbox
		if p.Dispatch && taskPerm != store.BotPermReadOnly {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "managed dispatch requires a strict read-only target bot (got %q)", taskPerm)
		}
		botAgent := agent.NormalizeName(r.Agent)
		if p.Agent == "" {
			if botAgent != "" {
				p.Agent = botAgent
			} else {
				picked, perr := d.pickDefaultMemberAgentFor(taskPerm)
				if perr != nil {
					return taskInfo{}, false, false, perr
				}
				p.Agent = picked
			}
		}
		if taskPerm == store.BotPermReadOnly && !agent.SupportsHardReadOnly(p.Agent) {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", p.Agent)
		}
		if taskPerm == store.BotPermReadOnly && preCallerTrust == store.TrustExternal && !agent.SupportsExternalReadOnly(p.Agent) {
			return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "%s does not support external read-only mode", p.Agent)
		}
		if botAgent == "" || p.Agent == botAgent {
			if p.Model.Name == "" {
				p.Model.Name = r.Model
			}
			if p.Model.Effort == "" {
				p.Model.Effort = r.Effort
			}
		}
	} else if callerMaxPerm != "" || callerMinSandbox != "" {
		// 非角色子任务也必须受调用方终端的权限与沙箱上限约束，防止 workspace 沙箱或 ask 终端借 task.start/start_group 提权为 skip+host。
		basePerm := agent.PermissionMode(d.cfg.Home)
		eff := agent.EffectivePolicy(basePerm, "", callerMaxPerm, callerMinSandbox, preCallerTrust)
		taskPerm = eff.Permission
		taskSandbox = eff.Sandbox
	}
	switch {
	case p.Agent == "" && len(p.Command) == 0:
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "agent required (%s)", strings.Join(agent.Known, ", "))
	case p.Agent != "" && len(p.Command) > 0:
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "agent and command are exclusive")
	case !p.Model.IsZero() && p.Agent == "":
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "model, effort, and fast mode require agent")
	case taskSandbox == agent.SandboxWorkspace && len(p.Command) > 0:
		// workspace 沙箱下禁止借自定义 command 逃逸，建 worktree 前 fail-closed 拒绝。
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodePermissionDenied, "workspace sandbox forbids starting custom command workers")
	case taskSandbox == agent.SandboxWorkspace && p.Agent != "codex" && !sandbox.SupportsWorkspaceProcessAgent(p.Agent):
		// 不支持工作区进程沙箱的引擎（如 grok/opencode）在 workspace 沙箱下 fail-closed 拒绝，防止未包裹启动。
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodePermissionDenied, "%s does not support workspace sandbox mode", p.Agent)
	case p.Agent != "" && d.checkEnabled(p.Agent) != nil:
		return taskInfo{}, false, false, d.checkEnabled(p.Agent)
	case p.Agent != "" && slices.Contains(agent.Known, p.Agent) && !d.agentInstalled(p.Agent):
		have := "none of " + strings.Join(agent.Known, ", ")
		if got := d.enabledAgents(); len(got) > 0 {
			have = strings.Join(got, ", ")
		}
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodeBadRequest, "%s is not installed on this Mac (installed: %s)", p.Agent, have)
	}
	if p.Agent != "" {
		// 建 worktree 前校验模型/档位/快速模式配置，避免参数无效却残留 worktree
		if err := d.validateLaunchConfig(p.Agent, p.Model, ""); err != nil {
			return taskInfo{}, false, false, err
		}
	}
	if depth := d.taskDepth(p.Caller); depth >= maxTaskDepth {
		return taskInfo{}, false, false, rpc.Errorf(rpc.CodeConflict, "workers are already nested %d deep; do this task yourself", depth)
	}
	w, createdWT, branchCreated, err := d.taskWorkspaceWithMeta(ctx, p)
	if err != nil {
		return taskInfo{}, false, false, err
	}
	botID := ""
	botSoul := ""
	botMem := ""
	if botPtr != nil {
		botID = botPtr.ID
		botSoul = d.botSoulText(botPtr.ID)
		botMem = d.botMemorySection(botPtr.ID)
	}
	t := store.Task{ID: store.NewID("k_"), Title: p.Title, Spec: p.Spec, Coordinator: p.Caller, WorkspaceID: w.ID,
		Agent: p.Agent, BotID: botID, Permission: taskPerm, Sandbox: taskSandbox, Model: p.Model.Name, Effort: p.Model.Effort, Fast: p.Model.Fast, Group: p.Group, Status: store.TaskRunning, CreatedAt: time.Now()}
	if t.Title == "" {
		t.Title = firstLine(p.Spec, 60)
	}
	env := []string{"POSSE_TASK_ID=" + t.ID}
	var notesDir string
	if botPtr != nil {
		env = append(env, "POSSE_BOT_ID="+botPtr.ID)
	}
	if taskSandbox != "" {
		env = append(env, "POSSE_SANDBOX="+taskSandbox)
	}
	if taskPerm == store.BotPermReadOnly {
		env = append(env, "POSSE_READONLY=1")
		notesDir = d.taskNotesDir(w, t.ID)
	}
	// 聊天里派出的 worker 和派发方在同一个聊天文件夹里，相对路径指的是同一批文件
	var dir string
	if c := d.liveSession(p.Caller); c != nil && c.WorkspaceID == w.ID && d.isChatFolder(c.Dir) {
		dir = c.Dir
	}
	// 首条提示发出前任务必须已登记。交接也要看见完整的 worker 和 pending 状态。
	d.handoff.startMu.RLock()
	var s *session
	switch p.Agent {
	case "":
		s, err = d.launchTerminalLocked(w, p.Command, "", p.Cols, p.Rows, store.Terminal{Cwd: dir}, env...)
	default:
		m := p.Model
		m.Worker = true
		if taskPerm != "" {
			m.Permission = mapBotPermissionToAgent(taskPerm)
		}
		if taskSandbox != "" {
			m.Sandbox = taskSandbox
		}
		if notesDir != "" {
			m.NotesDir = notesDir
		}
		s, err = d.startAgentLockedValidatedWithBot(w, dir, p.Agent, m, workerPromptWithBot(t, w, botPtr, botSoul, botMem, dispatchOrigin != nil && !dispatchOrigin.LocalOnly), p.Cols, p.Rows, botID, env...)
	}
	if err != nil {
		d.handoff.startMu.RUnlock()
		if createdWT {
			d.cleanupOwnedWorktree(ctx, w, branchCreated)
		}
		return taskInfo{}, false, false, err
	}
	t.Worker = s.ID
	addErr := d.store.AddTaskWithOrigin(t, dispatchOrigin)
	d.handoff.startMu.RUnlock()
	if addErr != nil {
		// 先释放 startMu 读锁再关会话，保持 lockTerminal 始终在 startMu 外层。
		d.closeSession(s, 2*time.Second)
		if createdWT {
			d.cleanupOwnedWorktree(ctx, w, branchCreated)
		}
		return taskInfo{}, false, false, addErr
	}
	d.taskNotify()
	return d.taskInfo(t, nil, nil), createdWT, branchCreated, nil
}

// taskNotesDir 为只读任务 worker 准备受控报告目录 $PROJECT/.posse/tasks/<taskId>，供 Codex Seatbelt 沙盒挂载可写规则。
func (d *Daemon) taskNotesDir(w store.Workspace, taskID string) string {
	if taskID == "" || d.store == nil {
		return ""
	}
	proj, err := d.store.FindProject(w.ProjectID)
	if err != nil || proj.Path == "" {
		return ""
	}
	dir := filepath.Join(proj.Path, ".posse", "tasks", taskID)
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// taskWorkspace 决定 worker 在哪里工作：指定的工作区，否则派发方所在的工作区；
// 要求 worktree 时在其所属项目里新建一个。
func (d *Daemon) taskWorkspace(ctx context.Context, p taskStartParams) (store.Workspace, error) {
	w, _, _, err := d.taskWorkspaceWithMeta(ctx, p)
	return w, err
}

func (d *Daemon) taskWorkspaceWithMeta(ctx context.Context, p taskStartParams) (store.Workspace, bool, bool, error) {
	var w store.Workspace
	var err error
	if p.Workspace != "" {
		w, err = d.workspace(p.Workspace)
	} else {
		w, err = d.currentWorkspace(p.Caller, p.Cwd)
	}
	if err != nil || p.Worktree == "" {
		return w, false, false, err
	}
	proj, err := d.store.FindProject(w.ProjectID)
	if err != nil {
		return w, false, false, err
	}
	base, repos := p.Base, p.Repos
	if base == "" && w.Kind == "worktree" {
		// 从派发方所在的分支分出去，而不是项目目录当前的分支
		base = w.Branch
	}
	if len(repos) == 0 {
		// 派发方在多仓库的 worktree 里：worker 拿同样的几个仓库
		for _, r := range w.Repos {
			repos = append(repos, r.Path)
		}
	}
	nw, setup, branchCreated, err := d.createWorkspaceWithMeta(ctx, proj, workspaceCreateParams{Name: p.Worktree, Mode: "worktree", Base: base, Repos: repos, NoSetup: p.NoSetup})
	if err != nil {
		return nw, false, false, err
	}
	if setup != nil && !setup.OK {
		d.cleanupOwnedWorktree(ctx, nw, branchCreated)
		out := strings.TrimSpace(setup.Output)
		if out == "" {
			out = "setup script exited with non-zero status"
		}
		return store.Workspace{}, false, false, rpc.Errorf(rpc.CodeInternal, "worktree setup failed: %s", out)
	}
	return nw, true, branchCreated, nil
}

// taskDepth 是终端在派发链上的层数：不是 worker 为 0，用户派发的 worker 为 1。
func (d *Daemon) taskDepth(terminalID string) int {
	depth := 0
	for id := terminalID; id != "" && depth <= maxTaskDepth; depth++ {
		ts, err := d.store.Tasks(store.TaskFilter{Worker: id})
		if err != nil || len(ts) == 0 {
			break
		}
		id = ts[len(ts)-1].Coordinator
	}
	return depth
}

// workerPrompt 是交给 worker 的完整提示：怎么和派发方通信，然后是任务本身。
func workerPrompt(t store.Task, w store.Workspace) string {
	return workerPromptWithBot(t, w, nil, "", "", false)
}

func workerPromptWithBot(t store.Task, w store.Workspace, bot *store.Bot, botSoul, botMemory string, isOrigin bool) string {
	who := "another agent"
	if t.Coordinator == "" {
		who = "the user, who follows this task in the Posse window"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are a worker dispatched through Posse. Task ID: %s.\n", t.ID)
	fmt.Fprintf(&b, "Your coordinator is %s. It cannot see this terminal, so reach it only with these shell commands:\n\n", who)
	if isOrigin {
		b.WriteString("Do NOT call `posse task ask` (disabled for managed read-only subtasks). If any input is missing or uncertain, write it under an open-questions section in your report and finish with `posse task done`.\n\n")
	} else {
		fmt.Fprintf(&b, "posse task ask %s [--choice \"<option>\"]... [--multi] \"<question>\"\n", t.ID)
		b.WriteString("  Ask the coordinator and wait; the command prints the answer. Use it instead of asking here or with a question tool: nobody is watching this terminal. It waits up to 9 minutes, so give your shell tool a 10-minute timeout; if it times out, run the command it prints to keep waiting on the same question.\n\n")
	}
	fmt.Fprintf(&b, "posse task check %s\n", t.ID)
	b.WriteString("  Read follow-up notes from the coordinator. Run it at natural checkpoints and once more right before reporting.\n\n")
	fmt.Fprintf(&b, "posse task done %s --summary \"<3 sentences: what you did, what you found, what is left>\" [--report <file>] [--failed]\n", t.ID)
	b.WriteString("  Report once when you finish, and once after each follow-up. Pass --failed when the task could not be completed; never hide a failure in prose. Add --report only for a file you actually wrote.\n")
	fmt.Fprintf(&b, "  Write a report file under $POSSE_NOTES/tasks/%s/ (a git-ignored folder at the project root that outlives worktrees) unless the coordinator named another place.\n\n", t.ID)
	b.WriteString("Stay inside the task: edit only what it lets you change, and ask before going beyond it. In the summary, name the evidence that shows the result, such as the command you ran and what it printed.\n")
	b.WriteString("After `posse task done`, stop and wait at the prompt: no new work, no polling. If the user talks to you directly, do what they say.\n")
	fmt.Fprintf(&b, "The coordinator may send follow-up work for the same task later. Posse then gives you a reminder line: run `posse task check %s`, do the follow-up, and report it with `posse task done` again.\n", t.ID)
	if w.Kind == "worktree" && len(w.Repos) > 0 {
		var dirs []string
		for _, r := range w.Repos {
			dirs = append(dirs, fmt.Sprintf("%s (from %s)", r.Path, r.Base))
		}
		fmt.Fprintf(&b, "\nYou work in your own git worktrees on branch %s, one per repository: %s. Commit your changes on this branch in each repository you change before reporting.\n", w.Branch, strings.Join(dirs, ", "))
	} else if w.Kind == "worktree" {
		fmt.Fprintf(&b, "\nYou work in your own git worktree on branch %s, created from %s. Commit your changes on this branch before reporting.\n", w.Branch, w.BaseRef)
	}
	if bot != nil {
		b.WriteString("\n=== BOT ===\n")
		fmt.Fprintf(&b, "Active Posse Bot: %s", bot.Name)
		switch bot.Permission {
		case store.BotPermReadOnly:
			b.WriteString(" (read-only: inspect and report only; do not modify repository files or run mutating commands; reports may be written under $POSSE_NOTES/tasks/" + t.ID + "/)")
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
	b.WriteString("\n=== TASK ===\n")
	b.WriteString(t.Spec)
	return b.String()
}

func firstLine(s string, n int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return agent.Truncate(line, n)
}

// --- 查询

type taskListParams struct {
	Caller  string `json:"caller"`
	All     bool   `json:"all"`
	Group   string `json:"group,omitempty"`
	Compact bool   `json:"compact"` // 桌面每秒轮询只取侧栏/标题/定时归属所需的精简字段，跳过 spec/summary 等大文本列与多余查询
}

type compactTaskInfo struct {
	store.TaskSummary
	ScheduleID string `json:"scheduleId,omitempty"`
}

// taskList 在 agent 终端里默认只列它派发的任务，在终端之外或带 all 时列出全部。
func (d *Daemon) taskList(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskListParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	caller, info, err := d.resolveAuthoritativeCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	f := store.TaskFilter{Group: strings.TrimSpace(p.Group)}
	if info.Trust == store.TrustExternal {
		f.Coordinator = &caller
	} else if caller != "" && !p.All {
		f.Coordinator = &caller
	}
	if p.Compact {
		ts, err := d.store.TaskSummariesContext(ctx, f)
		if err != nil {
			return nil, err
		}
		taskIDs := make([]string, len(ts))
		for i, t := range ts {
			taskIDs[i] = t.ID
		}
		schedByTask, _ := d.store.ScheduleIDsByTasksContext(ctx, taskIDs)
		out := make([]compactTaskInfo, len(ts))
		for i, t := range ts {
			out[i] = compactTaskInfo{
				TaskSummary: t,
				ScheduleID:  schedByTask[t.ID],
			}
		}
		return out, nil
	}
	ts, err := d.store.TasksContext(ctx, f)
	if err != nil {
		return nil, err
	}
	questions, err := d.store.OpenQuestionsContext(ctx)
	if err != nil {
		return nil, err
	}
	idx, err := d.loadWorkspaceIndexContext(ctx, true)
	if err != nil {
		return nil, err
	}
	taskIDs := make([]string, len(ts))
	for i, t := range ts {
		taskIDs[i] = t.ID
	}
	schedByTask, _ := d.store.ScheduleIDsByTasksContext(ctx, taskIDs)
	out := []taskInfo{}
	for _, t := range ts {
		ti := d.taskInfo(t, questions, idx)
		ti.ScheduleID = schedByTask[t.ID]
		out = append(out, ti)
	}
	return out, nil
}

type taskSel struct {
	Task   string `json:"task"`
	Caller string `json:"caller"`
}

func (d *Daemon) taskShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskSel
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	caller, callerInfo, err := d.resolveAuthoritativeCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	t, err := d.resolveTask(p.Task, caller)
	if err != nil {
		return nil, err
	}
	if callerInfo.Trust == store.TrustExternal && t.Worker != caller && t.Coordinator != caller {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "external session cannot view task %s", t.ID)
	}
	questions, err := d.store.OpenQuestions()
	if err != nil {
		return nil, err
	}
	info := d.taskInfo(t, questions, nil)
	if info.Messages, err = d.store.Messages(t.ID); err != nil {
		return nil, err
	}
	if s := d.liveSession(t.Worker); s != nil {
		info.Screen = trimEmpty(s.Screen())
	}
	// 仅对有权访问会话历史的非受限调用方（桌面、手机、个人管理端）返回宿主机原生会话锚点，
	// 阻断托管 worker 与 trust=external 会话借 task.show 泄露宿主机路径或枚举他人会话日志。
	if !callerInfo.IsWorker && !callerInfo.IsLark && !callerInfo.IsSchedule && callerInfo.BotID == "" &&
		callerInfo.Trust != store.TrustExternal && d.authorizeTerminalHistoryCaller(ctx, caller) == nil {
		info.NativeSessionID, info.TranscriptPath = d.resolveTaskNativeSession(ctx, t)
	}
	return info, nil
}

// resolveTaskNativeSession 提取任务 worker 的原生会话锚点：
// 已结束任务优先按精确 task_id 查 disc_exec_trace / disc_members，防止热终端复用切会话后串号；
// 运行中任务优先读取存活终端当前会话，再按精确绑定与 worker 历史记录回退。
func (d *Daemon) resolveTaskNativeSession(ctx context.Context, t store.Task) (sessionID, transcriptPath string) {
	ag := agent.NormalizeName(t.Agent)
	fillFromLive := func() {
		if s := d.liveSession(t.Worker); s != nil && t.Worker != "" {
			liveAg, liveSID, livePath := d.terminalChatTarget(ctx, s, false)
			ag = cmp.Or(ag, liveAg)
			if sessionID == "" {
				sessionID = cmp.Or(liveSID, s.Agent().SessionID)
				if sessionID == "" {
					s.mu.Lock()
					sessionID = strings.TrimSpace(s.saved.sid)
					s.mu.Unlock()
				}
			}
			if transcriptPath == "" && (sessionID == "" || liveSID == "" || liveSID == sessionID) {
				transcriptPath = cmp.Or(livePath, s.Agent().TranscriptPath)
			}
		}
	}
	fillFromExact := func() {
		if d.store == nil {
			return
		}
		exAg, exSID, exPath := d.store.TaskSessionExactByTaskID(t.ID)
		ag = cmp.Or(ag, agent.NormalizeName(exAg))
		sessionID = cmp.Or(sessionID, exSID)
		transcriptPath = cmp.Or(transcriptPath, exPath)
	}
	fillFromWorkerFallback := func() {
		if d.store == nil || sessionID != "" {
			return
		}
		fbAg, fbSID := d.store.TaskSessionFallbackByWorker(t.Worker)
		ag = cmp.Or(ag, agent.NormalizeName(fbAg))
		sessionID = cmp.Or(sessionID, fbSID)
	}

	if t.Status != store.TaskRunning {
		fillFromExact()
		if sessionID == "" && transcriptPath == "" {
			fillFromLive()
			fillFromWorkerFallback()
		}
	} else {
		fillFromLive()
		if sessionID == "" || transcriptPath == "" {
			fillFromExact()
		}
		if sessionID == "" {
			fillFromWorkerFallback()
		}
	}

	if transcriptPath == "" && sessionID != "" && ag != "" {
		transcriptPath = history.TranscriptPathIn(d.agentDataHome(), ag, sessionID, "")
		if transcriptPath == "" {
			if idx, err := d.historyIndex(); err == nil && idx != nil {
				qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				hs, ferr := idx.FindAgentSession(qctx, ag, sessionID)
				cancel()
				if ferr == nil && hs.Path != "" {
					transcriptPath = hs.Path
				}
			}
		}
	}
	return sessionID, transcriptPath
}

func trimEmpty(lines []string) []string {
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	return lines
}

// resolveTask 按 ID 找任务；不给 ID 时取调用方作为 worker 正在做的任务。
func (d *Daemon) resolveTask(sel, caller string) (store.Task, error) {
	if sel != "" {
		t, err := d.store.Task(sel)
		if err == store.ErrNotFound {
			return t, rpc.Errorf(rpc.CodeNotFound, "task %s not found", sel)
		}
		return t, err
	}
	if caller != "" {
		if ts, err := d.store.Tasks(store.TaskFilter{Worker: caller, Running: true}); err == nil && len(ts) > 0 {
			return ts[len(ts)-1], nil
		}
	}
	return store.Task{}, rpc.Errorf(rpc.CodeBadRequest, "task id required")
}

// 汇报和提问必须来自 worker 自己的终端；终端之外（用户手动）不受限
func authorizeWorker(t store.Task, caller string) error {
	if caller != "" && caller != t.Worker {
		return rpc.Errorf(rpc.CodeConflict, "only task %s's worker terminal (%s) can do this; you are %s", t.ID, t.Worker, caller)
	}
	return nil
}

// isValidLarkMessageID 校验飞书 message_id 格式（om_ 开头 + 字母数字下划线连字符），拒绝 CLI 选项注入。
func isValidLarkMessageID(id string) bool {
	if len(id) < 4 || len(id) > 128 || !strings.HasPrefix(id, "om_") {
		return false
	}
	for i := 3; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// countManagedRunningOrigins 仅统计显式 --dispatch 派出的托管子任务数，排除原生机器人自动登记的纯本地子任务。
func countManagedRunningOrigins(origins []store.TaskOrigin) int {
	n := 0
	for _, o := range origins {
		if !o.LocalOnly {
			n++
		}
	}
	return n
}

// isDispatchedTaskWorker 报告该终端是否为托管派发出的子任务 worker，用于禁止任何子任务嵌套派单。
func (d *Daemon) isDispatchedTaskWorker(termID string) bool {
	if termID == "" || d.store == nil {
		return false
	}
	tasks, err := d.store.Tasks(store.TaskFilter{Worker: termID})
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if o, err := d.store.TaskOrigin(t.ID); err == nil && !o.LocalOnly {
			return true
		}
	}
	return false
}

// authorizeTaskCoordinator 校验派发方控制权限：
// 先经 resolveRoleCaller 按内核 peerPID 解析真实调用方，防止只读子进程 env -u POSSE_TERMINAL_ID 绕过；
// 托管 origin 任务仅允许同讨论内对应的主控成员（或宿主机外部/桌面用户）控制，子任务 worker 无法越权操作。
func (d *Daemon) authorizeTaskCoordinator(ctx context.Context, t store.Task, caller string) error {
	info, cerr := d.resolveBotCaller(ctx, caller)
	if cerr != nil {
		return cerr
	}
	if _, hasPeer := rpc.PeerPID(ctx); hasPeer && !isDesktopRequest(ctx) && strings.TrimSpace(caller) != "" && !info.FromPeerPID {
		return rpc.Errorf(rpc.CodeConflict, "caller terminal %s is not verified by peer process", caller)
	}
	if origin, err := d.store.TaskOrigin(t.ID); err == nil {
		if info.TerminalID == "" {
			return nil
		}
		if !origin.LocalOnly && d.isDispatchedTaskWorker(info.TerminalID) {
			return rpc.Errorf(rpc.CodeConflict, "dispatched task worker %s cannot control dispatched task %s", info.TerminalID, t.ID)
		}
		if m, merr := d.store.MemberByWorker(info.TerminalID); merr == nil && m.Discussion == origin.DiscussionKey && m.ID == origin.MemberID {
			return nil
		}
		if origin.LocalOnly && t.Coordinator != "" && info.TerminalID == t.Coordinator {
			return nil
		}
		return rpc.Errorf(rpc.CodeConflict, "task %s belongs to discussion %s member %s, not caller %s", t.ID, origin.DiscussionKey, origin.MemberID, info.TerminalID)
	}
	return authorizeCoordinator(t, info.TerminalID)
}

// cancelOriginTasksForDiscussion 在飞书 /new 重置、讨论归档或空闲 /stop 时同步关闭该讨论下全部在途托管子任务与子终端，
// 防止旧子任务继续消耗内存/额度或在共享讨论重置后把旧结果回传进新会话。
func (d *Daemon) cancelOriginTasksForDiscussion(discKey, memberID, reason string) int {
	return d.cancelOriginTasks(discKey, memberID, "", reason, "", "", true)
}

// cancelOriginTasksForDiscussionBy 终止指定讨论下某成员的在途托管子任务并记录操作人信息。
func (d *Daemon) cancelOriginTasksForDiscussionBy(discKey, memberID, reason, actorID, actorName string) int {
	return d.cancelOriginTasks(discKey, memberID, "", reason, actorID, actorName, true)
}

// cancelManagedOriginTasksForDiscussionBy 仅终止显式 --dispatch 托管子任务（供飞书 /stop 隔离纯本地子任务）。
func (d *Daemon) cancelManagedOriginTasksForDiscussionBy(discKey, memberID, reason, actorID, actorName string) int {
	return d.cancelOriginTasks(discKey, memberID, "", reason, actorID, actorName, false)
}

// cancelOriginTasksForExec 精准取消指定执行轮次（origin_exec == execID）派出的全部在途托管子任务，
// 不影响同讨论下由其他独立轮次派出的并行子任务。
func (d *Daemon) cancelOriginTasksForExec(discKey, execID, reason string) int {
	return d.cancelOriginTasksForExecBy(discKey, execID, reason, "", "")
}

func (d *Daemon) cancelOriginTasksForExecBy(discKey, execID, reason, actorID, actorName string) int {
	if execID == "" {
		return 0
	}
	return d.cancelOriginTasks(discKey, "", execID, reason, actorID, actorName, true)
}

// cancelManagedOriginTasksForExecBy 仅取消指定轮次派出的显式 --dispatch 托管子任务（供单轮用户软停隔离独立纯本地子任务）。
func (d *Daemon) cancelManagedOriginTasksForExecBy(discKey, execID, reason, actorID, actorName string) int {
	if execID == "" {
		return 0
	}
	return d.cancelOriginTasks(discKey, "", execID, reason, actorID, actorName, false)
}

func (d *Daemon) cancelOriginTasks(discKey, memberID, execID, reason, actorID, actorName string, includeLocal bool) int {
	if discKey == "" || d.store == nil {
		return 0
	}
	// 与 taskStartRun(--dispatch) 共享 dispatchMu 串行化，避免主轮次刚结算瞬间在途派单落库后逃逸。
	d.dispatchMu.Lock()
	origins, err := d.store.RunningTaskOriginsForDiscussion(discKey)
	if err != nil || len(origins) == 0 {
		d.dispatchMu.Unlock()
		return 0
	}
	now := time.Now()
	stopped := 0
	var workersToClose []string
	var stoppedOrigins []store.TaskOrigin
	for _, o := range origins {
		if !includeLocal && o.LocalOnly {
			continue
		}
		if memberID != "" && o.MemberID != memberID {
			continue
		}
		if execID != "" && o.OriginExec != execID {
			continue
		}
		t, terr := d.store.Task(o.TaskID)
		if terr != nil || t.Status != store.TaskRunning {
			continue
		}
		if ok, ferr := d.store.StopOriginTask(t.ID, reason, actorID, actorName, false, now); ferr == nil && ok {
			stopped++
			stoppedOrigins = append(stoppedOrigins, o)
		}
		if t.Worker != "" {
			workersToClose = append(workersToClose, t.Worker)
		}
	}
	d.dispatchMu.Unlock()
	for _, wid := range workersToClose {
		d.perms.CancelTerminal(wid)
		if s := d.liveSession(wid); s != nil && s.Running() {
			d.closeSession(s, 2*time.Second)
		}
	}
	for _, o := range stoppedOrigins {
		if !o.LocalOnly {
			d.larkOnOriginTaskUpdated(o)
		}
	}
	return stopped
}

// stopRunningOriginTasksForWorker 在用户直接关闭托管子任务 worker 终端时（terminal.close），
// 先按用户主动停止原子结算，避免 s.Close 触发 workerGone 误报为异常崩溃退出并向群里发错误卡。
func (d *Daemon) stopRunningOriginTasksForWorker(workerID string) {
	if workerID == "" || d.store == nil {
		return
	}
	ts, err := d.store.Tasks(store.TaskFilter{Worker: workerID, Running: true})
	if err != nil || len(ts) == 0 {
		return
	}
	now := time.Now()
	var updated []store.TaskOrigin
	var localStopped []struct {
		t store.Task
		o store.TaskOrigin
	}
	for _, t := range ts {
		origin, oerr := d.store.TaskOrigin(t.ID)
		if oerr != nil {
			continue
		}
		if ok, serr := d.store.StopOriginTask(t.ID, "stopped by the user", "user", "", origin.LocalOnly, now); serr == nil && ok {
			if origin.LocalOnly {
				if fresh, ferr := d.store.Task(t.ID); ferr == nil {
					t = fresh
				}
				localStopped = append(localStopped, struct {
					t store.Task
					o store.TaskOrigin
				}{t: t, o: origin})
			} else {
				updated = append(updated, origin)
			}
		}
	}
	if len(updated) > 0 || len(localStopped) > 0 {
		d.taskNotify()
		for _, item := range localStopped {
			d.maybeDeliverOriginResult(item.t, item.o, store.TaskStopped, "stopped by the user", "")
		}
		for _, o := range updated {
			d.larkOnOriginTaskUpdated(o)
		}
	}
}

// stopOriginTask 精准停止单条托管子任务及其 worker 终端，不影响同讨论下其他并行子任务。
func (d *Daemon) stopOriginTask(discKey, memberID, taskID, reason, actorID, actorName string, notifyLark bool) (bool, store.TaskOrigin, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || d.store == nil {
		return false, store.TaskOrigin{}, rpc.Errorf(rpc.CodeBadRequest, "task ID required")
	}
	d.dispatchMu.Lock()
	origin, err := d.store.TaskOrigin(taskID)
	if err != nil {
		d.dispatchMu.Unlock()
		return false, store.TaskOrigin{}, err
	}
	if discKey != "" && origin.DiscussionKey != discKey {
		d.dispatchMu.Unlock()
		return false, store.TaskOrigin{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found in discussion", taskID)
	}
	if memberID != "" && origin.MemberID != "" && origin.MemberID != memberID {
		d.dispatchMu.Unlock()
		return false, store.TaskOrigin{}, rpc.Errorf(rpc.CodeNotFound, "task %s does not belong to member", taskID)
	}
	t, terr := d.store.Task(taskID)
	if terr != nil {
		d.dispatchMu.Unlock()
		return false, origin, terr
	}
	if t.Status != store.TaskRunning {
		d.dispatchMu.Unlock()
		return false, origin, nil
	}
	ok, ferr := d.store.StopOriginTask(t.ID, reason, actorID, actorName, false, time.Now())
	if ferr != nil {
		d.dispatchMu.Unlock()
		return false, origin, ferr
	}
	workerID := ""
	if ok {
		origin.StoppedBy = strings.TrimSpace(actorID)
		origin.StoppedByName = strings.TrimSpace(actorName)
		workerID = t.Worker
	}
	d.dispatchMu.Unlock()
	if workerID != "" {
		d.perms.CancelTerminal(workerID)
		if s := d.liveSession(workerID); s != nil && s.Running() {
			d.closeSession(s, 2*time.Second)
		}
	}
	if ok {
		d.taskNotify()
		if notifyLark && !origin.LocalOnly {
			d.larkOnOriginTaskUpdated(origin)
		}
	}
	return ok, origin, nil
}

// retryOriginTask 克隆原托管子任务的规格与归属重新派发一条严格只读子任务，受同讨论并发上限与持久化防重保护。
// 非主人点击重试时显式覆写 origin.Trust 为 TrustExternal 并记录点击者身份，防止继承原主人轮次的 TrustOwner。
func (d *Daemon) retryOriginTask(discKey, memberID, taskID string, isOwner bool, callerOpenID, callerName string) (store.Task, store.TaskOrigin, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || d.store == nil {
		return store.Task{}, store.TaskOrigin{}, rpc.Errorf(rpc.CodeBadRequest, "task ID required")
	}
	d.dispatchMu.Lock()
	defer d.dispatchMu.Unlock()

	oldOrigin, err := d.store.TaskOrigin(taskID)
	if err != nil {
		return store.Task{}, store.TaskOrigin{}, err
	}
	if discKey != "" && oldOrigin.DiscussionKey != discKey {
		return store.Task{}, store.TaskOrigin{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found in discussion", taskID)
	}
	if memberID != "" && oldOrigin.MemberID != "" && oldOrigin.MemberID != memberID {
		return store.Task{}, store.TaskOrigin{}, rpc.Errorf(rpc.CodeNotFound, "task %s does not belong to member", taskID)
	}
	disc, derr := d.store.Discussion(oldOrigin.DiscussionKey)
	if derr != nil || disc.Status != store.DiscussionActive {
		return store.Task{}, oldOrigin, store.ErrArchived
	}
	oldTask, terr := d.store.Task(taskID)
	if terr != nil {
		return store.Task{}, oldOrigin, terr
	}
	if oldTask.Status != store.TaskStopped && oldTask.Status != store.TaskFailed && oldTask.Status != store.TaskExited && oldTask.Status != store.TaskLost {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeConflict, "task %s is %s and cannot be retried", taskID, oldTask.Status)
	}
	if d.store.HasRetriedOrigin(taskID) {
		return store.Task{}, oldOrigin, store.ErrRetried
	}
	running, rerr := d.store.RunningTaskOriginsForDiscussion(oldOrigin.DiscussionKey)
	if rerr != nil {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeInternal, "check active dispatched tasks: %v", rerr)
	}
	if activeManaged := countManagedRunningOrigins(running); maxDispatchedTasksPerDiscussion > 0 && activeManaged >= maxDispatchedTasksPerDiscussion {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeConflict, "too many active dispatched tasks (%d/%d); wait for one to finish", activeManaged, maxDispatchedTasksPerDiscussion)
	}
	w, werr := d.store.Workspace(oldTask.WorkspaceID)
	if werr != nil {
		return store.Task{}, oldOrigin, werr
	}
	var botPtr *store.Bot
	var botSoul, botMem string
	agentName := agent.NormalizeName(oldTask.Agent)
	modelName := oldTask.Model
	effort := oldTask.Effort
	if oldTask.BotID != "" {
		r, rerr := d.store.FindBot(oldTask.BotID)
		if rerr != nil {
			return store.Task{}, oldOrigin, rerr
		}
		perm := r.Permission
		if perm == "" {
			perm = store.BotPermAsk
		}
		if perm != store.BotPermReadOnly {
			return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeConflict, "managed dispatch requires a strict read-only target bot (got %q)", perm)
		}
		botPtr = &r
		botSoul = d.botSoulText(r.ID)
		botMem = d.botMemorySection(r.ID)
		// 机器人仍在时优先采用最新 agent/model/effort 配置，便于主人修正模型后直接点「重试」生效
		if botAgent := agent.NormalizeName(r.Agent); botAgent != "" {
			agentName = botAgent
		}
		if strings.TrimSpace(r.Model) != "" {
			modelName = r.Model
			effort = r.Effort
		} else if strings.TrimSpace(r.Effort) != "" {
			effort = r.Effort
		}
	} else if oldTask.Permission != store.BotPermReadOnly {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeConflict, "managed dispatch requires a strict read-only target bot (got %q)", oldTask.Permission)
	}
	if agentName == "" {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeBadRequest, "agent required (%s)", strings.Join(agent.Known, ", "))
	}
	if !agent.SupportsHardReadOnly(agentName) {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeBadRequest, "%s does not support strict read-only mode", agentName)
	}
	effectiveTrust := oldOrigin.Trust
	if effectiveTrust == "" && oldOrigin.OriginExec != "" {
		if ox, oxerr := d.store.Execution(oldOrigin.OriginExec); oxerr == nil {
			effectiveTrust = ox.Trust
		}
	}
	if (!isOwner || effectiveTrust == store.TrustExternal) && !agent.SupportsExternalReadOnly(agentName) {
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeBadRequest, "%s does not support external read-only mode", agentName)
	}
	if err := d.checkEnabled(agentName); err != nil {
		return store.Task{}, oldOrigin, err
	}
	if slices.Contains(agent.Known, agentName) && !d.agentInstalled(agentName) {
		have := "none of " + strings.Join(agent.Known, ", ")
		if got := d.enabledAgents(); len(got) > 0 {
			have = strings.Join(got, ", ")
		}
		return store.Task{}, oldOrigin, rpc.Errorf(rpc.CodeBadRequest, "%s is not installed on this Mac (installed: %s)", agentName, have)
	}
	m := agent.Model{Name: modelName, Effort: effort, Fast: oldTask.Fast}
	if err := d.validateLaunchConfig(agentName, m, ""); err != nil {
		return store.Task{}, oldOrigin, err
	}

	coordinator := oldTask.Coordinator
	if oldOrigin.MemberID != "" {
		if mem, merr := d.store.Member(oldOrigin.MemberID); merr == nil && strings.TrimSpace(mem.Worker) != "" {
			coordinator = mem.Worker
		}
	}

	t := store.Task{
		ID:          store.NewID("k_"),
		Title:       oldTask.Title,
		Spec:        oldTask.Spec,
		Coordinator: coordinator,
		WorkspaceID: w.ID,
		Agent:       agentName,
		BotID:       oldTask.BotID,
		Permission:  store.BotPermReadOnly,
		Sandbox:     agent.SandboxReadOnly,
		Model:       modelName,
		Effort:      effort,
		Fast:        oldTask.Fast,
		Group:       oldTask.Group,
		Status:      store.TaskRunning,
		CreatedAt:   time.Now(),
	}
	newOrigin := store.TaskOrigin{
		DiscussionKey: oldOrigin.DiscussionKey,
		MemberID:      oldOrigin.MemberID,
		OriginExec:    oldOrigin.OriginExec,
		ReplyTo:       oldOrigin.ReplyTo,
		ThreadID:      oldOrigin.ThreadID,
		QuoteMsgID:    oldOrigin.QuoteMsgID,
		RetryOf:       taskID,
		Trust:         oldOrigin.Trust,
		CallerOpenID:  oldOrigin.CallerOpenID,
		RetriedBy:     strings.TrimSpace(callerOpenID),
		RetriedByName: strings.TrimSpace(callerName),
	}
	if !isOwner {
		newOrigin.Trust = store.TrustExternal
		newOrigin.CallerOpenID = strings.TrimSpace(callerOpenID)
	}
	env := []string{"POSSE_TASK_ID=" + t.ID, "POSSE_READONLY=1", "POSSE_SANDBOX=" + agent.SandboxReadOnly}
	if botPtr != nil {
		env = append(env, "POSSE_BOT_ID="+botPtr.ID)
	}
	notesDir := d.taskNotesDir(w, t.ID)

	d.handoff.startMu.RLock()
	m.Worker = true
	m.Permission = mapBotPermissionToAgent(store.BotPermReadOnly)
	m.Sandbox = agent.SandboxReadOnly
	m.NotesDir = notesDir
	s, serr := d.startAgentLockedValidatedWithBot(w, "", agentName, m, workerPromptWithBot(t, w, botPtr, botSoul, botMem, true), 0, 0, oldTask.BotID, env...)
	if serr != nil {
		d.handoff.startMu.RUnlock()
		return store.Task{}, oldOrigin, serr
	}
	t.Worker = s.ID
	addErr := d.store.AddTaskWithOrigin(t, &newOrigin)
	d.handoff.startMu.RUnlock()
	if addErr != nil {
		d.closeSession(s, 2*time.Second)
		return store.Task{}, oldOrigin, addErr
	}
	d.taskNotify()
	return t, newOrigin, nil
}

// deliverOriginTaskResult 将托管子任务（task_origins）的终态直接投递回原讨论生成一条全新真实 exec，
// 不走 PTY/Stop hook 唤醒（彻底杜绝 Stop hook 串台，且每个结果自带真实 exec 跑通确认回填）。
func (d *Daemon) deliverOriginTaskResult(t store.Task, origin store.TaskOrigin, status, summary, report string) {
	disc, err := d.store.Discussion(origin.DiscussionKey)
	if err != nil || disc.Status != store.DiscussionActive {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Managed subtask %s %s]\n", t.ID, status)
	if origin.RetryOf != "" {
		fmt.Fprintf(&b, "Retried from: %s\n", origin.RetryOf)
	}
	if t.Title != "" {
		fmt.Fprintf(&b, "Title: %s\n", t.Title)
	}
	if !origin.LocalOnly && origin.ReplyTo != "" {
		fmt.Fprintf(&b, "Origin Feishu message_id: %s\n", origin.ReplyTo)
	}
	if strings.TrimSpace(summary) != "" {
		fmt.Fprintf(&b, "\nSummary:\n%s\n", strings.TrimSpace(summary))
	}
	if strings.TrimSpace(report) != "" {
		fmt.Fprintf(&b, "\nReport file: %s\n", strings.TrimSpace(report))
	}
	if origin.LocalOnly {
		b.WriteString("\nReview the subtask result above and continue assisting the user directly.")
	} else {
		b.WriteString("\nRead the report above and output the final Feishu Card 2.0 response for this ticket directly.")
	}

	// 继承发起托管子任务的原轮次信任级别与调用者身份，防止外部报障经子任务回传后自动提权为 TrustOwner；
	// 若本条子任务经非主人重试显式降级为 TrustExternal（origin.Trust 非空），优先采用显式降级结果。
	trust := store.TrustExternal
	var callerOpenID, callerAppID string
	if origin.Trust != "" {
		trust = origin.Trust
		callerOpenID = origin.CallerOpenID
	} else if origin.OriginExec != "" {
		if ox, oxerr := d.store.Execution(origin.OriginExec); oxerr == nil {
			trust = ox.Trust
			callerOpenID = ox.CallerOpenID
			callerAppID = ox.CallerAppID
		}
	}
	clientIDPrefix := "origin-result-"
	if origin.LocalOnly {
		clientIDPrefix = "origin-local-"
	}
	_, xs, _, perr := d.store.PostMessageMulti(store.PostInput{
		Discussion:   origin.DiscussionKey,
		Body:         strings.TrimSpace(b.String()),
		Quote:        origin.QuoteMsgID,
		Target:       origin.MemberID,
		Targets:      []string{origin.MemberID},
		ClientID:     clientIDPrefix + t.ID + "-" + status,
		CallerOpenID: callerOpenID,
		CallerAppID:  callerAppID,
		Trust:        trust,
		At:           time.Now(),
	})
	if perr != nil {
		log.Printf("task %s: deliver origin result to discussion %s: %v", t.ID, origin.DiscussionKey, perr)
		return
	}
	// 纯本地自动挂载的原生机器人子任务严禁登记飞书执行卡，物理隔离飞书外发；
	// 既有 --dispatch 托管子任务照常登记 origin_result 飞书卡以承接群聊原消息回复与异常错误卡。
	if !origin.LocalOnly {
		if bind, ok := d.activeLarkBinding(origin.DiscussionKey); ok {
			for _, x := range xs {
				_ = d.store.SaveLarkCard(store.LarkCard{
					Kind: "exec", RefID: x.ID, BotID: bind.BotID, ChatID: bind.ChatID,
					ReplyTo: origin.ReplyTo, ThreadID: origin.ThreadID, DiscussionKey: origin.DiscussionKey, Status: "origin_result",
				})
			}
		}
	}
	d.taskNotify()
	d.discKick()
}

// maybeDeliverOriginResult 统一分派托管子任务终态回传：
// 纯本地任务组（origin.LocalOnly && t.Group != ""）等待同组全部任务结案后合并为单条聚合回传卡一次性唤醒主机器人，
// 避免并行任务组每完成 1 个子任务就拆成多轮碎片唤醒。
func (d *Daemon) maybeDeliverOriginResult(t store.Task, origin store.TaskOrigin, status, summary, report string) {
	if !origin.LocalOnly || t.Group == "" {
		d.deliverOriginTaskResult(t, origin, status, summary, report)
		return
	}
	gts, err := d.store.Tasks(store.TaskFilter{Group: t.Group})
	if err != nil || len(gts) <= 1 {
		d.deliverOriginTaskResult(t, origin, status, summary, report)
		return
	}
	for _, gt := range gts {
		if gt.Status == store.TaskRunning {
			return
		}
	}
	d.deliverOriginGroupResult(t.Group, gts, origin)
}

// deliverOriginGroupResult 将已全部结案的纯本地任务组聚合为单条幂等讨论消息唤醒原生机器人（零飞书外发）。
func (d *Daemon) deliverOriginGroupResult(groupID string, gts []store.Task, origin store.TaskOrigin) {
	disc, err := d.store.Discussion(origin.DiscussionKey)
	if err != nil || disc.Status != store.DiscussionActive {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Managed subtask group %s settled (%d/%d)]\n", groupID, len(gts), len(gts))
	for _, gt := range gts {
		title := ""
		if strings.TrimSpace(gt.Title) != "" {
			title = " " + strings.TrimSpace(gt.Title)
		}
		fmt.Fprintf(&b, "\n- %s [%s] (%s)%s\n", gt.ID, gt.Status, gt.Agent, title)
		if strings.TrimSpace(gt.Summary) != "" {
			fmt.Fprintf(&b, "  Summary: %s\n", strings.TrimSpace(gt.Summary))
		}
		if strings.TrimSpace(gt.Report) != "" {
			fmt.Fprintf(&b, "  Report file: %s\n", strings.TrimSpace(gt.Report))
		}
	}
	b.WriteString("\nReview the subtask results above and continue assisting the user directly.")

	trust := store.TrustExternal
	var callerOpenID, callerAppID string
	if origin.Trust != "" {
		trust = origin.Trust
		callerOpenID = origin.CallerOpenID
	} else if origin.OriginExec != "" {
		if ox, oxerr := d.store.Execution(origin.OriginExec); oxerr == nil {
			trust = ox.Trust
			callerOpenID = ox.CallerOpenID
			callerAppID = ox.CallerAppID
		}
	}
	if _, _, _, perr := d.store.PostMessageMulti(store.PostInput{
		Discussion:   origin.DiscussionKey,
		Body:         strings.TrimSpace(b.String()),
		Quote:        origin.QuoteMsgID,
		Target:       origin.MemberID,
		Targets:      []string{origin.MemberID},
		ClientID:     "origin-local-group-" + groupID,
		CallerOpenID: callerOpenID,
		CallerAppID:  callerAppID,
		Trust:        trust,
		At:           time.Now(),
	}); perr != nil {
		log.Printf("group %s: deliver origin group result to discussion %s: %v", groupID, origin.DiscussionKey, perr)
		return
	}
	d.taskNotify()
	d.discKick()
}

// notifyLocalOriginTaskQuestion 处理纯本地托管子任务的 posse task ask 投递：
// 原协调者存活时直接投递；若原终端已轮换则迁转至成员当前存活 worker；若成员当前无存活终端则通过纯本地唤醒轮次拉起 --resume 应答。
func (d *Daemon) notifyLocalOriginTaskQuestion(t store.Task, origin store.TaskOrigin, q store.Message) {
	if t.Coordinator != "" {
		if s := d.liveSession(t.Coordinator); s != nil && s.Running() {
			go d.deliver(t.Coordinator)
			return
		}
	}
	if origin.MemberID != "" {
		if m, merr := d.store.Member(origin.MemberID); merr == nil && m.RemovedAt == nil && m.Worker != "" {
			if s := d.liveSession(m.Worker); s != nil && s.Running() {
				_ = d.store.UpdateTaskCoordinator(t.ID, m.Worker)
				d.store.UnmarkNudged([]string{q.ID})
				go d.deliver(m.Worker)
				return
			}
		}
	}
	d.deliverLocalOriginTaskQuestion(t, origin, q)
}

func (d *Daemon) deliverLocalOriginTaskQuestion(t store.Task, origin store.TaskOrigin, q store.Message) {
	disc, err := d.store.Discussion(origin.DiscussionKey)
	if err != nil || disc.Status != store.DiscussionActive {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Managed subtask %s asked a question]\n", t.ID)
	if strings.TrimSpace(t.Title) != "" {
		fmt.Fprintf(&b, "Title: %s\n", strings.TrimSpace(t.Title))
	}
	fmt.Fprintf(&b, "Question (%s):\n%s\n\n", q.ID, strings.TrimSpace(q.Body))
	fmt.Fprintf(&b, "Answer the subtask directly by running:\n  posse task reply %s \"<your answer>\"\n", q.ID)

	trust := store.TrustExternal
	var callerOpenID, callerAppID string
	if origin.Trust != "" {
		trust = origin.Trust
		callerOpenID = origin.CallerOpenID
	} else if origin.OriginExec != "" {
		if ox, oxerr := d.store.Execution(origin.OriginExec); oxerr == nil {
			trust = ox.Trust
			callerOpenID = ox.CallerOpenID
			callerAppID = ox.CallerAppID
		}
	}
	// 先将问题记为已提醒，避免随后 --resume 拉起的新 worker 再次收到重复 PTY nudge。
	d.store.MarkNudged([]string{q.ID}, time.Now())
	if _, _, _, perr := d.store.PostMessageMulti(store.PostInput{
		Discussion:   origin.DiscussionKey,
		Body:         strings.TrimSpace(b.String()),
		Quote:        origin.QuoteMsgID,
		Target:       origin.MemberID,
		Targets:      []string{origin.MemberID},
		ClientID:     "origin-local-" + t.ID + "-ask-" + q.ID,
		CallerOpenID: callerOpenID,
		CallerAppID:  callerAppID,
		Trust:        trust,
		At:           time.Now(),
	}); perr != nil {
		log.Printf("task %s: deliver local origin question to discussion %s: %v", t.ID, origin.DiscussionKey, perr)
		return
	}
	d.taskNotify()
	d.discKick()
}

// scheduleOriginWorkerReclaim 在托管子任务结束后按宽限自动关闭其 worker 终端释放内存（H2）。
func (d *Daemon) scheduleOriginWorkerReclaim(taskID, workerID string) {
	if workerID == "" {
		return
	}
	grace := originWorkerReclaimGrace
	if grace <= 0 {
		grace = time.Second
	}
	time.AfterFunc(grace, func() {
		if d.stopping.Load() || d.store == nil {
			return
		}
		if t, err := d.store.Task(taskID); err == nil && t.Status == store.TaskRunning {
			return
		}
		if s := d.liveSession(workerID); s != nil && s.Running() {
			d.closeSession(s, 2*time.Second)
		}
	})
}

// 回复和指挥必须来自派发方；用户（终端之外或界面）可以接手任何任务
func authorizeCoordinator(t store.Task, caller string) error {
	if caller != "" && caller != t.Coordinator {
		return rpc.Errorf(rpc.CodeConflict, "task %s was dispatched by %s, not you (%s)", t.ID, dash(t.Coordinator), caller)
	}
	return nil
}

func dash(s string) string {
	if s == "" {
		return "the user"
	}
	return s
}

// --- worker 一侧

type taskDoneParams struct {
	Task    string `json:"task"`
	Caller  string `json:"caller"`
	Summary string `json:"summary"`
	Report  string `json:"report"`
	Failed  bool   `json:"failed"`
	Silent  bool   `json:"silent"`
	// 讨论任务必带：这一轮的 execution ID 和完整回复正文
	Execution string   `json:"execution"`
	Body      string   `json:"body"`
	Actions   []string `json:"actions,omitempty"`
}

func (d *Daemon) taskDone(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskDoneParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	caller, _, err := d.resolveAuthoritativeCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	t, err := d.resolveTask(p.Task, caller)
	if err != nil {
		return nil, err
	}
	if err := authorizeWorker(t, caller); err != nil {
		return nil, err
	}
	if t.DiscussionID != "" {
		return d.discDone(t, p)
	}
	if p.Summary = strings.TrimSpace(p.Summary); p.Summary == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "summary required")
	}
	status := store.TaskDone
	if p.Failed {
		status = store.TaskFailed
	}
	ok, err := d.store.FinishTask(t.ID, status, p.Summary, p.Report, time.Now())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, rpc.Errorf(rpc.CodeConflict, "task %s is already %s", t.ID, t.Status)
	}
	done := store.Message{ID: store.NewID("m_"), TaskID: t.ID, Kind: "done", Body: p.Summary, Outcome: status, CreatedAt: time.Now()}
	if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil {
		// 托管子任务不走 PTY/Stop hook 唤醒协调者，直接往讨论投递新请求；
		// 仅显式 --dispatch 托管子任务刷新飞书受理卡并宽限回收只读子终端，纯本地子任务物理隔离飞书外发且保留常规 worker 终端。
		_ = d.store.AddMessage(done)
		t, _ = d.store.Task(t.ID)
		d.maybeDeliverOriginResult(t, origin, status, p.Summary, p.Report)
		if !origin.LocalOnly {
			d.larkOnOriginTaskUpdated(origin)
			d.scheduleOriginWorkerReclaim(t.ID, t.Worker)
		}
		return d.taskInfo(t, nil, nil), nil
	}
	if err := d.postMessage(t, done); err != nil {
		return nil, err
	}
	t, _ = d.store.Task(t.ID)
	d.onScheduleTaskEnded(t.ID, status, p.Summary, p.Report, p.Silent)
	return d.taskInfo(t, nil, nil), nil
}

type taskAskParams struct {
	Task      string `json:"task"`
	Caller    string `json:"caller"`
	Question  string `json:"question"`
	Resume    string `json:"resume"` // 接着等之前提过的问题
	TimeoutMs int    `json:"timeoutMs"`
	Execution string `json:"execution"` // 讨论任务必带
	// Choices 是可选答案：讨论里画成按钮，别的任务写进问题正文
	Choices []string `json:"choices"`
	// Multi 标记是否允许同时选多项（需搭配 Choices 使用）
	Multi bool `json:"multi"`
}

type taskAskResult struct {
	Task     string `json:"task"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// taskAsk 记下 worker 的问题并阻塞到派发方回复；超时后问题仍在，可以用 resume 接着等。
func (d *Daemon) taskAsk(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskAskParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	caller, _, err := d.resolveAuthoritativeCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	t, err := d.resolveTask(p.Task, caller)
	if err != nil {
		return nil, err
	}
	if err := authorizeWorker(t, caller); err != nil {
		return nil, err
	}
	var q store.Message
	if p.Resume != "" {
		q, err = d.store.Message(p.Resume)
		if err != nil || q.TaskID != t.ID || q.Kind != "question" {
			return nil, rpc.Errorf(rpc.CodeNotFound, "question %s not found in task %s", p.Resume, t.ID)
		}
		if t.DiscussionID != "" {
			if dq, err := d.store.QuestionByTaskMessage(q.ID); err != nil || dq.Execution != p.Execution {
				return nil, discRoundErr(t, p.Execution)
			}
		} else if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil && origin.LocalOnly {
			if _, aerr := d.store.Answer(q.ID); aerr != nil {
				if s := d.liveSession(t.Coordinator); s == nil || !s.Running() {
					d.notifyLocalOriginTaskQuestion(t, origin, q)
				}
			}
		}
	} else {
		if p.Choices, err = store.NormalizeChoices(p.Choices); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
		if p.Multi && len(p.Choices) == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "multi-choice requires at least one --choice")
		}
		if t.DiscussionID != "" {
			if t.Status != store.TaskRunning {
				return nil, rpc.Errorf(rpc.CodeConflict, "task %s is already %s", t.ID, t.Status)
			}
			if p.Question = strings.TrimSpace(p.Question); p.Question == "" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "question required")
			}
			if q, err = d.discAsk(t, p); err != nil {
				return nil, err
			}
		} else {
			origin, hasOrigin := func() (store.TaskOrigin, bool) {
				o, oerr := d.store.TaskOrigin(t.ID)
				return o, oerr == nil
			}()
			if hasOrigin && !origin.LocalOnly {
				return nil, rpc.Errorf(rpc.CodeConflict, "dispatched read-only subtask cannot use posse task ask; record open questions in your report and run posse task done")
			}
			if t.Status != store.TaskRunning {
				return nil, rpc.Errorf(rpc.CodeConflict, "task %s is already %s", t.ID, t.Status)
			}
			if p.Question = strings.TrimSpace(p.Question); p.Question == "" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "question required")
			}
			if len(p.Choices) > 0 {
				p.Question += "\n\n" + store.ChoiceList(p.Choices, p.Multi)
			}
			q = store.Message{ID: store.NewID("m_"), TaskID: t.ID, Kind: "question", Body: p.Question, CreatedAt: time.Now()}
			if err := d.store.AddMessage(q); err != nil {
				return nil, err
			}
			d.taskNotify()
			if hasOrigin && origin.LocalOnly {
				d.notifyLocalOriginTaskQuestion(t, origin, q)
			} else {
				go d.deliver(t.Coordinator)
			}
		}
	}
	timeout := defaultAskTimeout
	if p.TimeoutMs > 0 {
		timeout = min(time.Duration(p.TimeoutMs)*time.Millisecond, time.Hour)
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		changed := d.taskChanged()
		if a, err := d.store.Answer(q.ID); err == nil {
			d.store.MarkRead([]string{a.ID}, time.Now())
			return taskAskResult{Task: t.ID, Question: q.ID, Answer: a.Body}, nil
		}
		if cur, err := d.store.Task(t.ID); err == nil && cur.Status != store.TaskRunning {
			return nil, rpc.Errorf(rpc.CodeConflict, "task %s was %s before an answer arrived", t.ID, cur.Status)
		}
		resumeCmd := fmt.Sprintf("posse task ask %s --resume %s", t.ID, q.ID)
		if p.Execution != "" {
			resumeCmd = fmt.Sprintf("posse task ask %s --execution %s --resume %s", t.ID, p.Execution, q.ID)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			// 常驻进程退出时问题已经记下了，调用方要改成 resume 接着等，不能再问一遍
			e := rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down; keep waiting with: %s", resumeCmd)
			e.Data, _ = json.Marshal(map[string]string{"resume": q.ID})
			return nil, e
		case <-deadline.C:
			return nil, rpc.Errorf(rpc.CodeTimeout, "no answer yet to question %s; keep waiting with: %s", q.ID, resumeCmd)
		}
	}
}

type taskCheckParams struct {
	taskSel
	Execution string `json:"execution"` // 讨论任务必带
}

// taskCheck 取出派发方发给 worker 的未读回复和补充说明。
func (d *Daemon) taskCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskCheckParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	caller, _, err := d.resolveAuthoritativeCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	t, err := d.resolveTask(p.Task, caller)
	if err != nil {
		return nil, err
	}
	if err := authorizeWorker(t, caller); err != nil {
		return nil, err
	}
	if t.DiscussionID != "" {
		if err := d.checkDiscRound(t, p.Execution); err != nil {
			return nil, err
		}
	}
	msgs, err := d.store.Inbox(store.Inbox{TaskID: t.ID, Unread: true})
	if err != nil {
		return nil, err
	}
	d.markRead(msgs)
	return orEmpty(msgs), nil
}

func orEmpty(msgs []store.Message) []store.Message {
	if msgs == nil {
		return []store.Message{}
	}
	return msgs
}

func (d *Daemon) markRead(msgs []store.Message) {
	var ids []string
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	if len(ids) > 0 {
		d.store.MarkRead(ids, time.Now())
		d.taskNotify()
	}
}

// --- 派发方一侧

type taskWaitParams struct {
	Caller    string `json:"caller"`
	Group     string `json:"group,omitempty"`
	Block     bool   `json:"block"`
	TimeoutMs int    `json:"timeoutMs"`
}

// inboxItem 是派发方收件箱里的一条消息，附带任务的当前状态。
type inboxItem struct {
	store.Message
	Title  string `json:"title"`
	Status string `json:"status"`
	Report string `json:"report,omitempty"`
	Worker string `json:"worker"`
	Group  string `json:"group,omitempty"`
}

// taskWait 取出派发方的未读消息（完成、提问、worker 退出）；block 时阻塞到有消息为止。
func (d *Daemon) taskWait(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskWaitParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	caller, info, err := d.resolveAuthoritativeCaller(ctx, p.Caller)
	if err != nil {
		return nil, err
	}
	if info.Trust == store.TrustExternal || info.FromPeerPID {
		p.Caller = caller
	}
	group := strings.TrimSpace(p.Group)
	timeout := 10 * time.Minute
	if p.TimeoutMs > 0 {
		timeout = time.Duration(p.TimeoutMs) * time.Millisecond
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	if p.Block && p.Caller != "" {
		defer d.waitingOn(p.Caller)()
	}
	for {
		changed := d.taskChanged()
		msgs, err := d.store.Inbox(store.Inbox{Coordinator: &p.Caller, Group: group, Unread: true})
		if err != nil {
			return nil, err
		}
		if len(msgs) > 0 || !p.Block {
			d.markRead(msgs)
			out := []inboxItem{}
			for _, m := range msgs {
				item := inboxItem{Message: m}
				if t, err := d.store.Task(m.TaskID); err == nil {
					item.Title, item.Status, item.Report, item.Worker, item.Group = t.Title, t.Status, t.Report, t.Worker, t.Group
				}
				if m.Outcome != "" {
					item.Status = m.Outcome
				}
				out = append(out, item)
			}
			return out, nil
		}
		running, err := d.store.Tasks(store.TaskFilter{Coordinator: &p.Caller, Group: group, Running: true})
		if err != nil {
			return nil, err
		}
		if len(running) == 0 {
			return nil, rpc.Errorf(rpc.CodeConflict, "no running tasks and no unread messages; nothing to wait for")
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, rpc.Errorf(rpc.CodeTimeout, "no new task messages within %s; %d tasks still running", timeout, len(running))
		}
	}
}

type taskReplyParams struct {
	Message string `json:"message"`
	Caller  string `json:"caller"`
	Body    string `json:"body"`
}

func (d *Daemon) taskReply(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskReplyParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	q, err := d.store.Message(p.Message)
	if err != nil || q.Kind != "question" {
		return nil, rpc.Errorf(rpc.CodeNotFound, "question %s not found", p.Message)
	}
	t, err := d.store.Task(q.TaskID)
	if err != nil {
		return nil, err
	}
	if err := d.authorizeTaskCoordinator(ctx, t, p.Caller); err != nil {
		return nil, err
	}
	if t.DiscussionID != "" {
		// 任务页和讨论里回答的是同一个问题：走同一个事务，只接受一次
		if _, err := d.answerDiscussion(q.ID, p.Body, ""); err != nil {
			return nil, err
		}
		return map[string]string{"task": t.ID, "question": q.ID}, nil
	}
	if p.Body = strings.TrimSpace(p.Body); p.Body == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "reply text required")
	}
	if _, err := d.store.Answer(q.ID); err == nil {
		return nil, rpc.Errorf(rpc.CodeConflict, "question %s already answered", q.ID)
	}
	d.store.MarkRead([]string{q.ID}, time.Now())
	if err := d.addMessage(t, "answer", p.Body, q.ID); err != nil {
		return nil, err
	}
	d.markScheduleRunReadByTask(t.ID)
	return map[string]string{"task": t.ID, "question": q.ID}, nil
}

type taskSendParams struct {
	Task   string `json:"task"`
	Caller string `json:"caller"`
	Body   string `json:"body"`
}

// taskSend 给 worker 补充说明；worker 在检查点用 posse task check 读取，空闲时 posse 会提醒它。
func (d *Daemon) taskSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskSendParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	t, err := d.resolveTask(p.Task, "")
	if err != nil {
		return nil, err
	}
	if err := d.authorizeTaskCoordinator(ctx, t, p.Caller); err != nil {
		return nil, err
	}
	if t.DiscussionID != "" {
		// 讨论的请求按成员排队，一轮一个执行：不能绕过队列往同一轮里追加
		return nil, rpc.Errorf(rpc.CodeConflict, "task %s is a discussion worker; send it a request in the discussion (posse discussion post %s --to <member>)", t.ID, t.DiscussionID)
	}
	if p.Body = strings.TrimSpace(p.Body); p.Body == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "message text required")
	}
	res := map[string]string{"task": t.ID}
	reopened := false
	if t.Status != store.TaskRunning {
		if reopened, err = d.reopenTask(t); err != nil {
			return nil, err
		}
		if reopened {
			res["reopened"] = t.Status // 重新打开前的状态，CLI 据此告诉派发方会再收到一次汇报
		}
	}
	if err := d.addMessage(t, "note", p.Body, ""); err != nil {
		if reopened {
			// 消息没记下，worker 不会被提醒：退回原来的状态，免得任务一直挂在运行中
			d.store.FinishTask(t.ID, t.Status, t.Summary, t.Report, time.Now())
		}
		return nil, err
	}
	if reopened && !d.workerAlive(t) {
		// 检查之后、重新打开之前 agent 退出了：那时任务不在运行中，workerGone 没管它
		d.workerGone(t.Worker, "worker agent exited before reporting")
	}
	d.markScheduleRunReadByTask(t.ID)
	return res, nil
}

// reopenTask 让已汇报的任务回到运行中：worker 汇报后停在输入框，追加的活接着交给它，
// 保留它已有的上下文。worker 的 agent 已经退出、换成了别的 agent 时只能重派。
// 同时有别人刚把它重新打开时返回 false，消息照常追加。
func (d *Daemon) reopenTask(t store.Task) (bool, error) {
	if t.Status != store.TaskDone && t.Status != store.TaskFailed {
		return false, rpc.Errorf(rpc.CodeConflict, "task %s is %s; its worker is gone, use `posse task retry %s`", t.ID, t.Status, t.ID)
	}
	s := d.liveSession(t.Worker)
	if s == nil || !s.Running() {
		return false, rpc.Errorf(rpc.CodeConflict, "the worker terminal of task %s is closed; use `posse task retry %s`", t.ID, t.ID)
	}
	if !d.workerAlive(t) {
		return false, rpc.Errorf(rpc.CodeConflict, "the worker agent of task %s is no longer running in its terminal; use `posse task retry %s`", t.ID, t.ID)
	}
	ok, err := d.store.ReopenTask(t.ID)
	if err != nil || ok {
		return ok, err
	}
	if cur, err := d.store.Task(t.ID); err == nil && cur.Status == store.TaskRunning {
		return false, nil
	}
	return false, rpc.Errorf(rpc.CodeConflict, "task %s changed state; run `posse task show %s`", t.ID, t.ID)
}

// workerAlive 是任务的 worker 终端里还在运行派它时的那家 agent。
func (d *Daemon) workerAlive(t store.Task) bool {
	s := d.liveSession(t.Worker)
	if s == nil || !s.Running() {
		return false
	}
	name := s.agentName()
	return name != "" && (t.Agent == "" || name == t.Agent)
}

// taskClose 关掉 worker 终端；任务还没汇报就记为已停止。worktree 留着，由用户决定合并或删除。
func (d *Daemon) taskClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var p taskSel
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	t, err := d.resolveTask(p.Task, "")
	if err != nil {
		return nil, err
	}
	if err := d.authorizeTaskCoordinator(ctx, t, p.Caller); err != nil {
		return nil, err
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	callerInfo, _ := d.resolveBotCaller(ctx, p.Caller)
	origin, hasOrigin := func() (store.TaskOrigin, bool) {
		o, oerr := d.store.TaskOrigin(t.ID)
		return o, oerr == nil
	}()
	// 先改状态，worker 终端退出时就不会再当作意外退出通知派发方。讨论任务的轮次一起记成停止、解开成员绑定，
	// 下一轮重新启动 worker
	stoppedLocalOrigin := false
	if t.DiscussionID != "" {
		if _, err := d.store.EndTask(t.ID, store.TaskStopped, nil, store.ExecStopped, "stopped by the user", false, time.Now()); err != nil {
			return nil, err
		}
		if err := d.store.UnbindTask(t.ID); err != nil {
			return nil, err
		}
		defer d.discKick()
	} else if t.Status == store.TaskRunning {
		if hasOrigin {
			// 外部用户从桌面/CLI 关闭子任务时通知协调者；协调者自己主动关单则在同一事务内标为已通知。
			// 纯本地子任务由外部关闭时直接走 deliverOriginTaskResult 落本地托管回传卡，故一并标为已通知防重复注记。
			selfClose := callerInfo.TerminalID != ""
			actorID := "user"
			if selfClose {
				actorID = callerInfo.TerminalID
			}
			changed, err := d.store.StopOriginTask(t.ID, "stopped by the user", actorID, "", selfClose || origin.LocalOnly, time.Now())
			if err != nil {
				return nil, err
			}
			stoppedLocalOrigin = origin.LocalOnly && changed && !selfClose
		} else if _, err := d.store.FinishTask(t.ID, store.TaskStopped, "", "", time.Now()); err != nil {
			return nil, err
		}
	}
	d.destroyTerminal(t.Worker, 2*time.Second)
	d.taskNotify()
	t, _ = d.store.Task(t.ID)
	if t.Group != "" && t.Coordinator != "" && !hasOrigin {
		go d.deliver(t.Coordinator)
	}
	if stoppedLocalOrigin {
		d.maybeDeliverOriginResult(t, origin, store.TaskStopped, "stopped by the user", "")
	}
	if hasOrigin && !origin.LocalOnly {
		d.larkOnOriginTaskUpdated(origin)
	}
	d.onScheduleTaskEnded(t.ID, store.TaskStopped, "stopped by user", "", false)
	d.markScheduleRunReadByTask(t.ID)
	d.maybePruneScheduleWorktreesByTask(t.ID)
	return d.taskInfo(t, nil, nil), nil
}

func (d *Daemon) taskClear(ctx context.Context, raw json.RawMessage) (any, error) {
	n, err := d.store.DeleteEndedTasks()
	if err != nil {
		return nil, err
	}
	d.taskNotify()
	return map[string]int64{"removed": n}, nil
}

func (d *Daemon) addMessage(t store.Task, kind, body, replyTo string) error {
	return d.postMessage(t, store.Message{ID: store.NewID("m_"), TaskID: t.ID, Kind: kind, Body: body, ReplyTo: replyTo, CreatedAt: time.Now()})
}

func (d *Daemon) postMessage(t store.Task, m store.Message) error {
	if err := d.store.AddMessage(m); err != nil {
		return err
	}
	d.taskNotify()
	if store.ToCoordinator(m.Kind) {
		go d.deliver(t.Coordinator)
	} else {
		go d.deliver(t.Worker)
	}
	return nil
}

// workerGone 在 worker 终端或其中的 agent 退出时调用：还没汇报的任务记为意外退出并通知派发方。
func (d *Daemon) workerGone(terminalID, reason string) {
	if d.stopping.Load() {
		return
	}
	ts, err := d.store.Tasks(store.TaskFilter{Worker: terminalID, Running: true})
	if err != nil {
		return
	}
	for _, t := range ts {
		// 讨论任务：任务、exit 消息和进行中的轮次在一个事务里记成中断，成员队列暂停等「重新启动并继续」
		exit := store.Message{ID: store.NewID("m_"), TaskID: t.ID, Kind: "exit", Body: reason, CreatedAt: time.Now()}
		if ok, err := d.store.EndTask(t.ID, store.TaskExited, &exit, store.ExecInterrupted, reason, true, time.Now()); err == nil && ok {
			d.taskNotify()
			d.onScheduleTaskEnded(t.ID, store.TaskExited, reason, "", false)
			if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil {
				t, _ = d.store.Task(t.ID)
				d.maybeDeliverOriginResult(t, origin, store.TaskExited, "worker exited unexpectedly: "+reason, "")
				if !origin.LocalOnly {
					d.larkOnOriginTaskUpdated(origin)
				}
				continue
			}
			go d.deliver(t.Coordinator)
		}
	}
}

type nudgeBatch struct {
	text           string
	ids            []string
	isNative       bool
	workerTaskIDs  []string
	workerExecIDs  []string
	nudgeDigestKey string
}

// deliver 在终端里的 agent 空闲时输入一行提醒，告诉它有未读的任务消息。hook 已经交过的不再输入。
// agent 正在工作时什么也不做，等它空闲（hooks 或标题报告 idle）时会再调用。
func (d *Daemon) deliver(terminalID string) {
	if terminalID == "" || d.stopping.Load() || d.handoff.active() {
		return
	}
	s := d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return
	}
	name := s.agentName()
	st := s.Agent()
	ready := st.Status == agent.StatusIdle || agent.Parked(st) || s.discussionDelivery()
	nativeScreenReady := !ready && (st.Status == "" || st.Status == agent.StatusStarting) &&
		time.Since(s.CreatedAt) >= 800*time.Millisecond && nativechat.InputReady(name, s.Screen())
	if !slices.Contains(agent.Known, name) || (!ready && !nativeScreenReady) {
		return
	}
	if wait := nudgeQuiet - time.Since(s.LastInput()); wait > 0 {
		time.AfterFunc(wait, func() { d.deliver(terminalID) })
		return
	}
	runGen := s.runGen
	prevInterrupt := s.lastInterrupt()
	prevSoftStop := s.softStopSeq()
	preInput := s.LastInput()
	preTyping := s.lastUserTyping()
	prevRoundAt := s.lastRoundStart()
	prevBusy := s.lastBusy()
	prevHookSeq := s.currentHookSeq()
	_, prevAgentGen := s.agentIdentity()
	// 取提醒和记已提醒在锁里，hook 就不会再交同一条；打字在锁外，免得别的终端的 hook 跟着等
	batch := d.takeNudgeBatch(terminalID, false, nativeScreenReady)
	if batch.text == "" {
		return
	}
	if !d.canSubmitDeliveredNudge(terminalID, s, runGen, prevInterrupt, prevSoftStop, batch.workerTaskIDs) {
		d.cleanupAbortedDeliverDigests(s, prevRoundAt, batch)
		return
	}
	// 在写入 payload 前即刻递增确认序号，令尚未到期的旧确认协程失效，防止其在本次 EnterDelay 睡眠期间抢发 \r。
	confirmSeq := s.nextConfirmSeq()
	policy := agent.SendPolicyFor(name)
	payload := policy.EncodeNudgeText(batch.text, s.BracketedPaste())
	if len(payload) == 0 {
		d.cleanupAbortedDeliverDigests(s, prevRoundAt, batch)
		return
	}
	if err := s.Inject(payload); err != nil {
		d.store.UnmarkNudged(batch.ids)
		d.cleanupAbortedDeliverDigests(s, prevRoundAt, batch)
		return
	}
	// 和 terminal send 一样：回车与文本分开到达，TUI 才会当作提交；
	// 睡眠后必须复核终端、软停/中断标记、并发新投递、用户输入、轮次与目标任务仍一致，防止误提交。
	if delay := policy.EnterDelayFor(batch.text, agent.SendNudge); delay > 0 {
		time.Sleep(delay)
	}
	if !d.canSubmitDeliveredNudge(terminalID, s, runGen, prevInterrupt, prevSoftStop, batch.workerTaskIDs) ||
		s.currentConfirmSeq() != confirmSeq ||
		!s.LastInput().Equal(preInput) || !s.lastUserTyping().Equal(preTyping) ||
		!s.lastRoundStart().Equal(prevRoundAt) {
		d.cleanupAbortedDeliverDigests(s, prevRoundAt, batch)
		return
	}
	if _, curAgentGen := s.agentIdentity(); curAgentGen != prevAgentGen {
		d.cleanupAbortedDeliverDigests(s, prevRoundAt, batch)
		return
	}
	// 在发送回车之前先置位 oscTurn（失败时回滚），避免多核下子进程先发出 OSC 7501 working 被误当冷启动吞掉。
	postEnterAt := time.Now()
	prevTurn := s.markOSCTurnBegun()
	if err := s.Inject([]byte("\r")); err != nil {
		s.restoreOSCTurn(prevTurn)
		d.store.UnmarkNudged(batch.ids)
		d.cleanupAbortedDeliverDigests(s, prevRoundAt, batch)
		return
	}
	// s.Inject 不更新人手 LastInput/lastUserTyping，此处沿用注入前采集的输入与状态快照供单次确认窗口严格核对。
	d.scheduleDeliverConfirm(deliverConfirmSpec{
		source:        "deliver",
		terminalID:    terminalID,
		session:       s,
		agentName:     name,
		sentText:      batch.text,
		runGen:        runGen,
		confirmSeq:    confirmSeq,
		prevInterrupt: prevInterrupt,
		prevSoftStop:  prevSoftStop,
		prevOSCTurn:   prevTurn,
		postEnterAt:   postEnterAt,
		postEnterIn:   preInput,
		prevTyping:    preTyping,
		prevRoundAt:   prevRoundAt,
		prevBusy:      prevBusy,
		prevHookSeq:   prevHookSeq,
		prevAgentGen:  prevAgentGen,
		workerTaskIDs: batch.workerTaskIDs,
		messageIDs:    batch.ids,
	})
}

const deliverNoAcceptReason = "prompt was not accepted by agent terminal"

// deliverConfirmDelayNanos 是 deliver 与 CompactSession 首次注入 \r 后单次屏幕确认的原子等待窗口（默认 450ms）。
var deliverConfirmDelayNanos atomic.Int64

// deliverNoAcceptDelayNanos 是 deliver 注入正文与回车后检测终端完全未接单（空输入框且无工作/Hook/日志推进）的等待窗口（默认 6 秒）。
var deliverNoAcceptDelayNanos atomic.Int64

func init() {
	deliverConfirmDelayNanos.Store(int64(450 * time.Millisecond))
	deliverNoAcceptDelayNanos.Store(int64(6 * time.Second))
}

func getDeliverConfirmDelay() time.Duration {
	return time.Duration(deliverConfirmDelayNanos.Load())
}

func setDeliverConfirmDelay(d time.Duration) time.Duration {
	return time.Duration(deliverConfirmDelayNanos.Swap(int64(d)))
}

func getDeliverNoAcceptDelay() time.Duration {
	return time.Duration(deliverNoAcceptDelayNanos.Load())
}

func setDeliverNoAcceptDelay(d time.Duration) time.Duration {
	return time.Duration(deliverNoAcceptDelayNanos.Swap(int64(d)))
}

type deliverConfirmSpec struct {
	source        string
	terminalID    string
	session       *session
	agentName     string
	sentText      string
	runGen        int64
	confirmSeq    uint64
	confirmDelay  time.Duration
	prevInterrupt time.Time
	prevSoftStop  uint64
	prevOSCTurn   bool
	postEnterAt   time.Time
	postEnterIn   time.Time
	prevTyping    time.Time
	prevRoundAt   time.Time
	prevBusy      time.Time
	prevHookSeq   uint64
	prevAgentGen  uint64
	workerTaskIDs []string
	messageIDs    []string
	retryCount    int
	extraCheck    func() bool
}

// scheduleDeliverConfirm 在首次 \r 注入后异步调度至多一次的严格条件屏幕确认与单次 \r 补发，
// 并在 source=="deliver" 且绑定 worker 任务时追加无接单看门狗（空框且无任何进展时自动重投 1 次，仍未接单则快速中止），
// 不阻塞热路径并在常驻进程退出或会话关闭时立即中止，避免 goroutine/timer 泄漏及 closeAll 退场竞态。
func (d *Daemon) scheduleDeliverConfirm(spec deliverConfirmSpec) {
	delay := getDeliverConfirmDelay()
	if delay <= 0 || spec.session == nil || spec.terminalID == "" || strings.TrimSpace(spec.sentText) == "" {
		return
	}
	spec.agentName = agent.NormalizeName(spec.agentName)
	if !nativechat.SupportsPendingInput(spec.agentName) {
		return
	}
	if spec.confirmSeq == 0 {
		spec.confirmSeq = spec.session.nextConfirmSeq()
	}
	spec.confirmDelay = delay
	exiting := d.exitDone()
	closed := spec.session.closedDone()
	d.confirmMu.Lock()
	if d.confirmClosed || d.stopping.Load() || d.exiting.Load() {
		d.confirmMu.Unlock()
		return
	}
	d.confirmWG.Add(1)
	d.confirmMu.Unlock()
	go func() {
		defer d.confirmWG.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-exiting:
			return
		case <-closed:
			return
		}
		if resentAt, resent := d.confirmSingleEnter(spec); resent {
			spec.postEnterAt = resentAt
		}
		if spec.source != "deliver" || len(spec.workerTaskIDs) == 0 {
			return
		}
		noAcceptDelay := getDeliverNoAcceptDelay()
		if noAcceptDelay <= 0 {
			return
		}
		watchTimer := time.NewTimer(noAcceptDelay)
		defer watchTimer.Stop()
		select {
		case <-watchTimer.C:
		case <-exiting:
			return
		case <-closed:
			return
		}
		d.checkDeliverNoAccept(spec, exiting, closed)
	}()
}

// confirmSingleEnter 执行严格 fail-closed 核验：仅在全部条件同时成立且屏幕正向证明输入框仍残留本次文本时，
// 补发精确 1 次 \r（绝不循环），且全程不持有 Daemon.mu / lockTerminal / nudgeMu。
func (d *Daemon) confirmSingleEnter(spec deliverConfirmSpec) (time.Time, bool) {
	if d.stopping.Load() || d.exiting.Load() || d.handoff.active() {
		return time.Time{}, false
	}
	cur := d.liveSession(spec.terminalID)
	if cur == nil || cur != spec.session || !cur.Running() || cur.runGen != spec.runGen {
		return time.Time{}, false
	}
	if cur.currentConfirmSeq() != spec.confirmSeq {
		return time.Time{}, false
	}
	curAgentName, curAgentGen := cur.agentIdentity()
	if agent.NormalizeName(curAgentName) != spec.agentName || curAgentGen != spec.prevAgentGen {
		return time.Time{}, false
	}
	if cur.softStopSeq() != spec.prevSoftStop || !cur.lastInterrupt().Equal(spec.prevInterrupt) {
		return time.Time{}, false
	}
	if !cur.LastInput().Equal(spec.postEnterIn) || !cur.lastUserTyping().Equal(spec.prevTyping) {
		return time.Time{}, false
	}
	if !cur.lastRoundStart().Equal(spec.prevRoundAt) || !cur.lastBusy().Equal(spec.prevBusy) {
		return time.Time{}, false
	}
	if spec.source == "deliver" || len(spec.workerTaskIDs) > 0 {
		if !d.canSubmitDeliveredNudge(spec.terminalID, spec.session, spec.runGen, spec.prevInterrupt, spec.prevSoftStop, spec.workerTaskIDs) {
			return time.Time{}, false
		}
	}
	if spec.extraCheck != nil && !spec.extraCheck() {
		return time.Time{}, false
	}
	st := cur.Agent()
	// 带后台子 agent 的 Parked 协调者与 Codex 后台复用（discussionDelivery）主提示符已可接收投递，
	// 此处仅拦截非豁免的 working 与等待/退出/错误态。
	if (st.Status == agent.StatusWorking && !agent.Parked(st) && !cur.discussionDelivery()) ||
		st.Status == agent.StatusWaiting || st.Status == agent.StatusExited ||
		st.Status == "error" || (st.Event == "StopFailure" && !st.At.IsZero() && st.At.After(spec.postEnterAt)) ||
		cur.antigravityBusy() {
		return time.Time{}, false
	}
	if !nativechat.PendingSubmittedInput(spec.agentName, cur.Screen(), spec.sentText) {
		return time.Time{}, false
	}
	resentAt := time.Now()
	prevTurn := cur.markOSCTurnBegun()
	if err := cur.Inject([]byte("\r")); err != nil {
		cur.restoreOSCTurn(prevTurn)
		log.Printf("%s confirm %s (%s): resend CR failed: %v", spec.source, spec.terminalID, spec.agentName, err)
		return time.Time{}, false
	}
	d.deliverConfirmResent.Add(1)
	log.Printf("%s confirm %s (%s): resent single CR after %s", spec.source, spec.terminalID, spec.agentName, spec.confirmDelay)
	return resentAt, true
}

// checkDeliverNoAccept 核验投递后终端是否完全未接收输入（空输入框 + 零忙碌/Hook/状态/日志推进）：
// 所有 fail-closed 守卫同时满足时，首次自动重投 1 次，重投后仍未接单则对运行中的讨论轮次快速中止并通知飞书/前端展示重试入口。
func (d *Daemon) checkDeliverNoAccept(spec deliverConfirmSpec, exiting, closed <-chan struct{}) {
	if d.stopping.Load() || d.exiting.Load() || d.handoff.active() {
		return
	}
	cur := d.liveSession(spec.terminalID)
	if cur == nil || cur != spec.session || !cur.Running() || cur.runGen != spec.runGen {
		return
	}
	if cur.currentConfirmSeq() != spec.confirmSeq {
		return
	}
	curAgentName, curAgentGen := cur.agentIdentity()
	if agent.NormalizeName(curAgentName) != spec.agentName || curAgentGen != spec.prevAgentGen {
		return
	}
	if cur.softStopSeq() != spec.prevSoftStop || !cur.lastInterrupt().Equal(spec.prevInterrupt) {
		return
	}
	if !cur.LastInput().Equal(spec.postEnterIn) || !cur.lastUserTyping().Equal(spec.prevTyping) {
		return
	}
	if !cur.lastRoundStart().Equal(spec.prevRoundAt) || !cur.lastBusy().Equal(spec.prevBusy) {
		return
	}
	if cur.currentHookSeq() != spec.prevHookSeq {
		return
	}
	if !d.canSubmitDeliveredNudge(spec.terminalID, spec.session, spec.runGen, spec.prevInterrupt, spec.prevSoftStop, spec.workerTaskIDs) {
		return
	}
	if d.perms.HasPending(spec.terminalID) {
		return
	}
	st := cur.Agent()
	// 对齐 deliver() 的就绪态：涵盖空闲、--resume 懒恢复（"" / starting）与 Codex 后台复用（discussionDelivery）；
	// 排除 Notification（60s idle_prompt）等纯空闲提醒对 st.At 的刷新，防止误当成极快回合漏检。
	readyStatus := st.Status == agent.StatusIdle || cur.discussionDelivery() || st.Status == "" || st.Status == agent.StatusStarting
	stateAdvanced := !st.At.IsZero() && st.At.After(spec.postEnterAt) && st.Event != "Notification"
	if !readyStatus || len(st.Subagents) > 0 || cur.antigravityBusy() || stateAdvanced {
		return
	}
	if !nativechat.IdleEmptyInput(spec.agentName, cur.Screen()) {
		return
	}
	if len(spec.messageIDs) > 0 && !d.hasUnreadMessageIDs(spec.workerTaskIDs, spec.messageIDs) {
		return
	}
	if d.anyWorkerTranscriptAdvanced(cur, spec.workerTaskIDs) {
		return
	}
	if spec.retryCount == 0 {
		d.retryUnacceptedDelivery(cur, spec, exiting, closed)
		return
	}
	d.failUnacceptedDelivery(cur, spec)
}

func (d *Daemon) hasUnreadMessageIDs(taskIDs, msgIDs []string) bool {
	if d.store == nil || len(msgIDs) == 0 {
		return false
	}
	want := make(map[string]bool, len(msgIDs))
	for _, id := range msgIDs {
		want[id] = true
	}
	for _, tid := range taskIDs {
		msgs, err := d.store.Inbox(store.Inbox{TaskID: tid, Unread: true})
		if err != nil {
			continue
		}
		for _, m := range msgs {
			if want[m.ID] {
				return true
			}
		}
	}
	return false
}

func (d *Daemon) anyWorkerTranscriptAdvanced(cur *session, taskIDs []string) bool {
	if d.store == nil {
		return false
	}
	agentState := cur.Agent()
	agentName := cur.agentName()
	for _, tid := range taskIDs {
		t, err := d.store.Task(tid)
		if err != nil || t.DiscussionID == "" {
			continue
		}
		x, err := d.store.ActiveExecutionForTask(tid)
		if err != nil || x.State != store.ExecRunning {
			continue
		}
		tr, err := d.store.ExecTrace(x.ID)
		if err == nil && tr.TranscriptPath == "" && (agentState.TranscriptPath != "" || agentState.SessionID != "") {
			d.ensureTracePath(x.ID, agentName, agentState.SessionID, agentState.TranscriptPath)
			tr, err = d.store.ExecTrace(x.ID)
		}
		if err != nil || tr.TranscriptPath == "" {
			continue
		}
		if fi, statErr := os.Stat(tr.TranscriptPath); statErr == nil && fi.Size() > tr.StartOffset {
			return true
		}
	}
	return false
}

func (d *Daemon) retryUnacceptedDelivery(cur *session, spec deliverConfirmSpec, exiting, closed <-chan struct{}) {
	retrySeq := cur.nextConfirmSeq()
	policy := agent.SendPolicyFor(spec.agentName)
	payload := policy.EncodeNudgeText(spec.sentText, cur.BracketedPaste())
	if len(payload) == 0 {
		d.failUnacceptedDelivery(cur, spec)
		return
	}
	if err := cur.Inject(payload); err != nil {
		log.Printf("deliver watchdog %s (%s): retry payload inject failed: %v", spec.terminalID, spec.agentName, err)
		if cur.Running() {
			d.failUnacceptedDelivery(cur, spec)
		}
		return
	}
	if delay := policy.EnterDelayFor(spec.sentText, agent.SendNudge); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-exiting:
			return
		case <-closed:
			return
		}
	}
	if !d.canSubmitDeliveredNudge(spec.terminalID, cur, spec.runGen, spec.prevInterrupt, spec.prevSoftStop, spec.workerTaskIDs) ||
		cur.currentConfirmSeq() != retrySeq ||
		!cur.LastInput().Equal(spec.postEnterIn) || !cur.lastUserTyping().Equal(spec.prevTyping) ||
		!cur.lastRoundStart().Equal(spec.prevRoundAt) || !cur.lastBusy().Equal(spec.prevBusy) ||
		cur.currentHookSeq() != spec.prevHookSeq {
		return
	}
	if _, curAgentGen := cur.agentIdentity(); curAgentGen != spec.prevAgentGen {
		return
	}
	postEnterAt := time.Now()
	prevTurn := cur.markOSCTurnBegun()
	if err := cur.Inject([]byte("\r")); err != nil {
		cur.restoreOSCTurn(prevTurn)
		log.Printf("deliver watchdog %s (%s): retry CR inject failed: %v", spec.terminalID, spec.agentName, err)
		if cur.Running() {
			d.failUnacceptedDelivery(cur, spec)
		}
		return
	}
	d.deliverNoAcceptRetried.Add(1)
	log.Printf("deliver watchdog %s (%s): prompt unaccepted while idle at empty prompt; retried once", spec.terminalID, spec.agentName)
	retrySpec := spec
	retrySpec.confirmSeq = retrySeq
	retrySpec.postEnterAt = postEnterAt
	retrySpec.retryCount = spec.retryCount + 1
	d.scheduleDeliverConfirm(retrySpec)
}

func (d *Daemon) failUnacceptedDelivery(cur *session, spec deliverConfirmSpec) {
	if d.store == nil {
		return
	}
	aborted := 0
	unmarkedNonDisc := false
	for _, tid := range spec.workerTaskIDs {
		t, err := d.store.Task(tid)
		if err != nil || t.Status != store.TaskRunning {
			continue
		}
		if t.DiscussionID == "" {
			unmarkedNonDisc = true
			continue
		}
		x, err := d.store.ActiveExecutionForTask(t.ID)
		if err != nil || x.State != store.ExecRunning {
			continue
		}
		updated, ok, ierr := d.store.InterruptRunningExecution(t.ID, x.ID, deliverNoAcceptReason, time.Now())
		if ierr != nil || !ok {
			continue
		}
		aborted++
		_ = d.store.DeleteNativeSyncDigestsByExec(updated.ID)
		cur.resetDiscussionTurn()
		cur.discardRoundSyncHookEvents(roundStartFor(cur, x), time.Now())
		cur.restoreOSCTurn(spec.prevOSCTurn)
		d.freezeExecModel(updated.ID, updated.Agent, updated.Worker)
		d.finalizeTraceAsync(updated.ID, updated.Worker)
		d.taskNotify()
		d.discKick()
		d.larkOnExecFinished(updated.Discussion, updated.ID, store.ExecInterrupted, deliverNoAcceptReason)
	}
	if unmarkedNonDisc && len(spec.messageIDs) > 0 {
		d.store.UnmarkNudged(spec.messageIDs)
		cur.restoreOSCTurn(spec.prevOSCTurn)
	}
	if aborted > 0 || unmarkedNonDisc {
		d.deliverNoAcceptFailed.Add(1)
		log.Printf("deliver watchdog %s (%s): prompt still unaccepted after retry (aborted=%d unmarkedNonDisc=%v)", spec.terminalID, spec.agentName, aborted, unmarkedNonDisc)
	}
}

func (d *Daemon) canSubmitDeliveredNudge(terminalID string, s *session, runGen int64, prevInterrupt time.Time, prevSoftStop uint64, workerTaskIDs []string) bool {
	if d.stopping.Load() || d.handoff.active() {
		return false
	}
	cur := d.liveSession(terminalID)
	if cur == nil || cur != s || !cur.Running() || cur.runGen != runGen {
		return false
	}
	if cur.softStopSeq() != prevSoftStop || !cur.lastInterrupt().Equal(prevInterrupt) {
		return false
	}
	if d.store != nil {
		for _, taskID := range workerTaskIDs {
			t, err := d.store.Task(taskID)
			if err != nil || t.Status != store.TaskRunning {
				return false
			}
		}
	}
	return true
}

// nudgeText 是给这个终端里的 agent 的一行提醒和它涵盖的消息；没有未提醒过的消息时为空。调用方持有 nudgeMu。
func (d *Daemon) nudgeText(terminalID string) (text string, ids []string) {
	b := d.nudgeBatchFor(terminalID, false, false)
	return b.text, b.ids
}

// nudgeTextFor 与 nudgeText 相同；viaHook 为 true 时跳过原生机器人会话的用户直接输入
// （native_prompt 只通过 PTY 键盘注入，不走 Stop/PostToolUse hook 回包）；
// nativeOnly 为 true 时仅取原生用户提示（供 --resume 屏幕就绪兜底投递）。
func (d *Daemon) nudgeTextFor(terminalID string, viaHook, nativeOnly bool) (text string, ids []string, isNative bool) {
	b := d.nudgeBatchFor(terminalID, viaHook, nativeOnly)
	return b.text, b.ids, b.isNative
}

func (d *Daemon) nudgeBatchFor(terminalID string, viaHook, nativeOnly bool) nudgeBatch {
	var (
		notes []string
		ids   []string
		text  string
	)
	if !nativeOnly {
		msgs, _ := d.store.Inbox(store.Inbox{Coordinator: &terminalID, Unread: true, Unnudged: true})
		type groupState struct {
			total   int
			running int
			settled int
			emitted bool
		}
		groups := map[string]*groupState{}
		taskCache := map[string]store.Task{}
		getTask := func(id string) (store.Task, bool) {
			if t, ok := taskCache[id]; ok {
				return t, true
			}
			t, err := d.store.Task(id)
			if err != nil {
				return store.Task{}, false
			}
			taskCache[id] = t
			return t, true
		}
		var soleGroup string
		multiSource := false
		for _, m := range msgs {
			// 托管 origin 任务终态通过讨论投递结果，绝不走 PTY/Stop hook 注入协调者终端（防跨单串台 B1）；
			// 纯本地子任务保留常规 question 提醒通道，仅屏蔽 done/exit。
			if origin, oerr := d.store.TaskOrigin(m.TaskID); oerr == nil {
				if !origin.LocalOnly || m.Kind == "done" || m.Kind == "exit" {
					continue
				}
			}
			if m.Kind == "done" {
				if t, ok := getTask(m.TaskID); ok && t.Group != "" {
					gs := groups[t.Group]
					if gs == nil {
						gts, _ := d.store.Tasks(store.TaskFilter{Coordinator: &terminalID, Group: t.Group})
						gs = &groupState{total: len(gts)}
						for _, gt := range gts {
							if gt.Status == store.TaskRunning {
								gs.running++
							} else {
								gs.settled++
							}
						}
						groups[t.Group] = gs
					}
					if gs.total > 1 {
						// 同组仍有 worker 在跑时暂缓合并提醒，等全组终态再一次性通知；提问与异常退出不受限。
						if gs.running > 0 {
							continue
						}
						ids = append(ids, m.ID)
						if !gs.emitted {
							gs.emitted = true
							notes = append(notes, fmt.Sprintf("group %s (%d/%d settled)", t.Group, gs.settled, gs.total))
							if soleGroup == "" && !multiSource {
								soleGroup = t.Group
							} else if soleGroup != t.Group {
								multiSource = true
							}
						}
						continue
					}
				}
			}
			if t, ok := getTask(m.TaskID); ok && t.Group != "" {
				if soleGroup == "" && !multiSource {
					soleGroup = t.Group
				} else if soleGroup != t.Group {
					multiSource = true
				}
			} else {
				multiSource = true
			}
			ids = append(ids, m.ID)
			switch m.Kind {
			case "done":
				status := "finished"
				if m.Outcome == store.TaskFailed {
					status = "failed"
				} else if t, ok := getTask(m.TaskID); m.Outcome == "" && ok && t.Status == store.TaskFailed {
					status = "failed"
				}
				notes = append(notes, m.TaskID+" "+status)
			case "question":
				notes = append(notes, m.TaskID+" asked a question")
			case "exit":
				notes = append(notes, m.TaskID+"'s worker exited")
			}
		}
		if len(notes) > 0 {
			if len(notes) > 3 {
				notes = append(notes[:3], fmt.Sprintf("%d more", len(notes)-3))
			}
			cmdHint := "posse task inbox"
			if soleGroup != "" && !multiSource {
				cmdHint = "posse task inbox --group " + soleGroup
			}
			text = "Posse: " + strings.Join(notes, ", ") + ". Run `" + cmdHint + "` to read."
			return nudgeBatch{text: text, ids: ids}
		}
	}
	ts, _ := d.store.Tasks(store.TaskFilter{Worker: terminalID, Running: true})
	var (
		nativeParts    []string
		nativeIDs      []string
		nativeTaskIDs  []string
		nativeExecIDs  []string
		regularTaskIDs []string
	)
	for _, t := range ts {
		msgs, _ := d.store.Inbox(store.Inbox{TaskID: t.ID, Unread: true, Unnudged: true})
		if len(msgs) == 0 {
			continue
		}
		var (
			regularIDs  []string
			hasNativeIn bool
		)
		for _, m := range msgs {
			if m.Kind == store.MsgKindNativePrompt {
				if !viaHook && strings.TrimSpace(m.Body) != "" {
					nativeParts = append(nativeParts, strings.TrimSpace(m.Body))
					nativeIDs = append(nativeIDs, m.ID)
					hasNativeIn = true
				}
				continue
			}
			if !nativeOnly {
				regularIDs = append(regularIDs, m.ID)
			}
		}
		if hasNativeIn {
			nativeTaskIDs = append(nativeTaskIDs, t.ID)
			if t.DiscussionID != "" {
				if x, err := d.store.ActiveExecutionForTask(t.ID); err == nil && x.ID != "" {
					nativeExecIDs = append(nativeExecIDs, x.ID)
				}
			}
		}
		if len(regularIDs) == 0 {
			continue
		}
		ids = append(ids, regularIDs...)
		regularTaskIDs = append(regularTaskIDs, t.ID)
		text = fmt.Sprintf("Posse: your coordinator sent a message for task %s. Run `posse task check %s`.", t.ID, t.ID)
		if t.DiscussionID != "" {
			// 讨论任务的 check 要带当前轮次；没有进行中的轮次时让它去领取，不给会被拒的命令
			text = fmt.Sprintf("Posse: discussion message for task %s. Run `posse discussion pending %s`.", t.ID, t.ID)
			if x, err := d.store.ActiveExecutionForTask(t.ID); err == nil {
				text = fmt.Sprintf("Posse: discussion message for task %s, execution %s. Run `posse task check %s --execution %s`.", t.ID, x.ID, t.ID, x.ID)
			}
		}
	}
	if text == "" && len(nativeParts) > 0 {
		return nudgeBatch{
			text:          strings.Join(nativeParts, "\n\n"),
			ids:           nativeIDs,
			isNative:      true,
			workerTaskIDs: nativeTaskIDs,
			workerExecIDs: nativeExecIDs,
		}
	}
	return nudgeBatch{text: text, ids: ids, workerTaskIDs: regularTaskIDs}
}

// takeNudge 取走给这个终端的提醒并记为已提醒，返回它涵盖的消息（供 hook 调用，自动跳过 native_prompt）。
func (d *Daemon) takeNudge(terminalID string) (string, []string) {
	b := d.takeNudgeBatch(terminalID, true, false)
	return b.text, b.ids
}

// takeNudgeFor 取走给这个终端的提醒并记为已提醒，并标明是否原生用户提示。
func (d *Daemon) takeNudgeFor(terminalID string, viaHook, nativeOnly bool) (string, []string, bool) {
	b := d.takeNudgeBatch(terminalID, viaHook, nativeOnly)
	return b.text, b.ids, b.isNative
}

func (d *Daemon) takeNudgeBatch(terminalID string, viaHook, nativeOnly bool) nudgeBatch {
	d.nudgeMu.Lock()
	b := d.nudgeBatchFor(terminalID, viaHook, nativeOnly)
	if b.text != "" {
		d.store.MarkNudged(b.ids, time.Now())
	}
	d.nudgeMu.Unlock()
	// 原生机器人终端收到系统提醒（如 LocalOnly 子任务 taskAsk）时记录去重摘要，
	// 防止反向同步把系统提醒文本和内部协调回复误写成房主发言污染聊天窗。
	if b.text != "" && !b.isNative && len(b.ids) > 0 {
		b.nudgeDigestKey = d.recordNativeSyncNudgeDigest(terminalID, b.text, b.ids[0])
	}
	return b
}

// stopDeliveryGrace 是本轮结束时交了提醒后，等 agent 接着做（发出下一个 hook 事件）的时间。测试里改短。
var stopDeliveryGrace = 90 * time.Second

// checkStopDelivery 在交了提醒的 Stop 之后 stopDeliveryGrace 调用：这期间没再收到进展性 hook 事件，
// 说明 agent 没接着做（回应没送到、或它没理会），把提醒退回去，状态记回空闲并还原原后台等待标记，由 deliver 往终端里打字。
func (d *Daemon) checkStopDelivery(s *session, gen, seq uint64, ids []string, bgWait bool) {
	s.mu.Lock()
	quiet := s.hookSeq == seq && (gen == 0 || s.agentGen == gen)
	s.mu.Unlock()
	if !quiet || !s.Running() || d.stopping.Load() {
		return
	}
	d.store.UnmarkNudged(ids)
	if len(ids) > 0 && d.store != nil {
		_ = d.store.DeleteNativeSyncDigestsByExec("nudge:" + ids[0])
	}
	st := s.Agent()
	st.Status, st.At = agent.StatusIdle, time.Now()
	st.BackgroundWait = bgWait
	d.setAgentFor(s, st, gen)
}

// --- worktree 改动与合并

type workspaceDiffResult struct {
	Workspace string `json:"workspace"`
	Branch    string `json:"branch"`
	Base      string `json:"base"`
	gitx.Changes
	Repos []repoChanges `json:"repos,omitempty"` // 多仓库的 worktree：各仓库的改动，上面是合计
}

func (d *Daemon) worktreeOf(sel string) (store.Workspace, store.Project, error) {
	w, err := d.workspace(sel)
	if err != nil {
		return w, store.Project{}, err
	}
	if w.Kind != "worktree" {
		return w, store.Project{}, rpc.Errorf(rpc.CodeBadRequest, "workspace %s is not a git worktree", d.workspaceLabel(w))
	}
	p, err := d.store.FindProject(w.ProjectID)
	return w, p, err
}

func (d *Daemon) workspaceDiff(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[workspaceSel](raw)
	if err != nil {
		return nil, err
	}
	w, _, err := d.worktreeOf(p.Workspace)
	if err != nil {
		return nil, err
	}
	if len(w.Repos) > 0 {
		repos, sum := diffRepos(ctx, w)
		return workspaceDiffResult{Workspace: d.workspaceLabel(w), Branch: w.Branch, Changes: sum, Repos: repos}, nil
	}
	c, err := gitx.DiffSummary(ctx, w.Path, w.BaseRef)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
	}
	return workspaceDiffResult{Workspace: d.workspaceLabel(w), Branch: w.Branch, Base: w.BaseRef, Changes: c}, nil
}

type workspaceMergeParams struct {
	Workspace string `json:"workspace"`
	Cleanup   bool   `json:"cleanup,omitempty"`
}

type workspaceMergeResult struct {
	Merged       string   `json:"merged"`
	Into         string   `json:"into,omitempty"`
	Repos        []string `json:"repos,omitempty"`
	Cleaned      bool     `json:"cleaned,omitempty"`
	CleanupError string   `json:"cleanupError,omitempty"`
	Left         string   `json:"left,omitempty"`
}

// workspaceMerge 把 worktree 的分支合进项目目录；要求两边已跟踪的文件都没有未提交的改动、
// 分支有新提交、项目目录正好在基准分支上。传 cleanup=true 时在合入后以非强制方式清理
// worktree 与已合入分支，清理受阻（运行中终端、未跟踪文件、未合入保护）只跳过并回报原因，绝不回滚合入。
func (d *Daemon) workspaceMerge(ctx context.Context, raw json.RawMessage) (any, error) {
	return workspaceRPCOp(d, ctx, raw, func(ctx context.Context, p workspaceMergeParams) (any, error) {
		return d.workspaceMergeRun(ctx, p)
	})
}

func (d *Daemon) workspaceMergeRun(ctx context.Context, p workspaceMergeParams) (any, error) {
	res, wsID, err := d.mergeWorktreeLocked(ctx, p.Workspace)
	if err != nil {
		return nil, err
	}
	if !p.Cleanup {
		return res, nil
	}
	if err := d.rejectReadOnlyPeer(ctx, "workspace.rm"); err != nil {
		res.CleanupError = rpcErrorMessage(err)
		return res, nil
	}
	rmOut, rmErr := d.workspaceRmRun(ctx, workspaceRmParams{
		Workspace:    wsID,
		Force:        false,
		DeleteBranch: true,
	})
	if rmErr != nil {
		res.CleanupError = rpcErrorMessage(rmErr)
		return res, nil
	}
	res.Cleaned = true
	if left, _ := rmOut["left"].(string); left != "" {
		res.Left = left
	}
	return res, nil
}

func (d *Daemon) mergeWorktreeLocked(ctx context.Context, sel string) (workspaceMergeResult, string, error) {
	w, proj, err := d.worktreeOf(sel)
	if err != nil {
		return workspaceMergeResult{}, "", err
	}
	state, release, err := d.lockProjectWrite(ctx, proj.ID, nil, false)
	if err != nil {
		return workspaceMergeResult{}, "", err
	}
	defer release()
	w, err = state.workspace(w.ID)
	if err != nil {
		return workspaceMergeResult{}, "", err
	}
	proj = state.project
	if len(w.Repos) > 0 {
		res, err := d.mergeRepos(ctx, w)
		if err == nil {
			d.markOwnedScheduleRunReadByWorkspace(w.ID)
		}
		return res, w.ID, err
	}
	c, err := gitx.DiffSummary(ctx, w.Path, w.BaseRef)
	if err != nil {
		return workspaceMergeResult{}, "", rpc.Errorf(rpc.CodeConflict, "%v", err)
	}
	if c.Dirty {
		return workspaceMergeResult{}, "", rpc.Errorf(rpc.CodeConflict, "worktree %s has uncommitted changes; commit them first", w.Name)
	}
	if c.Commits == 0 {
		msg := fmt.Sprintf("nothing to merge: %s has no commits since %s", w.Branch, w.BaseRef)
		if c.Untracked > 0 {
			msg += fmt.Sprintf(" (%d untracked files are not committed)", c.Untracked)
		}
		return workspaceMergeResult{}, "", rpc.Errorf(rpc.CodeConflict, "%s", msg)
	}
	if cur, ok := gitx.HeadMatchesRef(ctx, proj.Path, w.BaseRef); !ok {
		return workspaceMergeResult{}, "", rpc.Errorf(rpc.CodeConflict, "project directory is on branch %s, not %s; switch it before merging", cur, w.BaseRef)
	}
	// 未跟踪文件和合入的文件撞名时 git 会拒绝合并，由下面的还原兜底
	if out, err := gitx.DirtyTracked(ctx, proj.Path); err != nil || out != "" {
		return workspaceMergeResult{}, "", rpc.Errorf(rpc.CodeConflict, "project directory has uncommitted changes; commit or stash them first")
	}
	if err := gitx.Merge(ctx, proj.Path, w.Branch); err != nil {
		return workspaceMergeResult{}, "", rpc.Errorf(rpc.CodeConflict, "merge failed and was rolled back: %v", err)
	}
	d.markOwnedScheduleRunReadByWorkspace(w.ID)
	return workspaceMergeResult{Merged: w.Branch, Into: w.BaseRef}, w.ID, nil
}
