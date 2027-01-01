package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/sandbox"
	"posse/internal/store"
)

type terminalInfo struct {
	ID              string           `json:"id"`
	WorkspaceID     string           `json:"workspaceId"`
	Title           string           `json:"title,omitempty"`
	SessionTitle    string           `json:"sessionTitle,omitempty"`  // 退出或未恢复时保留的显式会话标题，优先级高于任务标题
	FallbackTitle   string           `json:"fallbackTitle,omitempty"` // 退出或恢复 shell 时保留的兜底标题，优先级低于任务标题
	Name            string           `json:"name,omitempty"`          // 用户给标签起的名字
	Command         []string         `json:"command"`
	Dir             string           `json:"dir"`
	Agent           string           `json:"agent,omitempty"`
	BotID           string           `json:"botId,omitempty"`       // 以全局机器人启动的独立终端归属机器人 ID
	ExitedAgent     string           `json:"exitedAgent,omitempty"` // 退出回 shell 后保留的上次 agent 名，供界面继续显示原图标
	SessionID       string           `json:"sessionId,omitempty"`   // 休眠或未恢复时保留的会话 ID（复制会话 ID / 引用用）
	AgentState      *host.AgentState `json:"agentState,omitempty"`
	AntigravityDir  string           `json:"antigravityDir,omitempty"`
	AntigravityDirs []string         `json:"antigravityDirs,omitempty"`
	Running         bool             `json:"running"`
	ExitCode        *int             `json:"exitCode,omitempty"`
	Pid             int              `json:"pid"`
	Cols            int              `json:"cols"`
	Rows            int              `json:"rows"`
	CreatedAt       time.Time        `json:"createdAt"`
	LastOutputAt    time.Time        `json:"lastOutputAt"`
	IdleMs          int64            `json:"idleMs"`
	WaitingTasks    bool             `json:"waitingTasks,omitempty"`   // 里面的 agent 正阻塞在 posse task wait 上
	PhoneSized      bool             `json:"phoneSized,omitempty"`     // 手机正看着，终端按手机的尺寸排版
	SizeOwnerKind   string           `json:"sizeOwnerKind,omitempty"`  // 当前尺寸主权方类型：phone | desktop
	SizeOwnerID     string           `json:"sizeOwnerId,omitempty"`    // 当前尺寸主权方标识（桌面为 ClientID）
	SizeOwnerLabel  string           `json:"sizeOwnerLabel,omitempty"` // 当前尺寸主权方展示名（如主机名）
	// Lost 是上一个常驻进程留下、还没恢复的终端（restore.go）：没有进程，接入或操作它时才拉起
	Lost bool `json:"lost,omitempty"`
	// Pinned 是已固定在侧栏的 Agent 会话；Parked 是用户主动关闭标签后留在侧栏的休眠态
	Pinned bool `json:"pinned,omitempty"`
	Parked bool `json:"parked,omitempty"`
	// RunGen 是本次运行代次；同 ID 终端被恢复出新实例时递增，供界面判断是否需要重连。
	RunGen int64 `json:"runGen,omitempty"`
	// Unread 是本轮完成了还没看（unread.go）
	Unread bool `json:"unread,omitempty"`
	// CanUndoTurn / CanRedoTurn 暴露该终端是否存在可撤回/可重做的 Agent 轮次隐式快照（兼容旧版客户端）。
	CanUndoTurn   bool   `json:"canUndoTurn,omitempty"`
	CanRedoTurn   bool   `json:"canRedoTurn,omitempty"`
	LastTurnFiles int    `json:"lastTurnFiles,omitempty"`
	RedoTurnFiles int    `json:"redoTurnFiles,omitempty"`
	UndoTurnSeq   uint64 `json:"undoTurnSeq,omitempty"`
	RedoTurnSeq   uint64 `json:"redoTurnSeq,omitempty"`
	// Lark 表示该终端属于当前活跃飞书绑定讨论的 worker
	Lark bool `json:"lark,omitempty"`
	// DiscussionID / DiscussionTitle / MemberName 标识该终端由哪个群聊（讨论）及成员托管，供工作区折叠与回跳。
	DiscussionID        string `json:"discussionId,omitempty"`
	DiscussionTitle     string `json:"discussionTitle,omitempty"`
	MemberName          string `json:"memberName,omitempty"`
	Permission          string `json:"permission,omitempty"`          // 活跃 Agent 终端的当前权限档位（ask | skip | readonly）
	CanDetachToWritable bool   `json:"canDetachToWritable,omitempty"` // 只读托管终端是否允许人类显式脱离并热重启为可写个人会话
}

func (d *Daemon) larkTerminalIDs() map[string]bool {
	if d.store == nil {
		return nil
	}
	ids, err := d.store.LarkTerminalIDs()
	if err != nil {
		return nil
	}
	return ids
}

func (d *Daemon) discussionTerminals() map[string]store.DiscussionTerminalMeta {
	return d.discussionTerminalsContext(context.Background())
}

func (d *Daemon) discussionTerminalsContext(ctx context.Context) map[string]store.DiscussionTerminalMeta {
	if d.store == nil {
		return nil
	}
	m, err := d.store.DiscussionTerminalsContext(ctx)
	if err != nil {
		return nil
	}
	return m
}

func (d *Daemon) discussionTerminalMeta(id string) store.DiscussionTerminalMeta {
	if d.store == nil || id == "" {
		return store.DiscussionTerminalMeta{}
	}
	meta, _ := d.store.DiscussionTerminal(id)
	return meta
}

// busyWorkerSnapshot 延迟批量缓存存在活跃任务或定时任务轮次的 worker ID：
// 无只读非讨论终端时零查库；存在多个时整次列表请求只查一次只读连接池；查库失败时按 fail-closed 视为忙碌。
type busyWorkerSnapshot struct {
	loaded bool
	failed bool
	busy   map[string]bool
}

func (b *busyWorkerSnapshot) isBusy(ctx context.Context, d *Daemon, workerID string) bool {
	if workerID == "" || d.store == nil {
		return false
	}
	if !b.loaded {
		b.loaded = true
		m, err := d.store.ActiveBusyWorkersContext(ctx)
		if err != nil {
			b.failed = true
			return true
		}
		b.busy = m
	}
	if b.failed {
		return true
	}
	return b.busy[workerID]
}

func (d *Daemon) terminalInfo(s *session) terminalInfo {
	return d.terminalInfoWithMeta(s, d.discussionTerminalMeta(s.ID))
}

func (d *Daemon) terminalInfoWithMeta(s *session, meta store.DiscussionTerminalMeta) terminalInfo {
	return d.terminalInfoWithMetaBusy(context.Background(), s, meta, nil)
}

func (d *Daemon) terminalInfoWithMetaBusy(ctx context.Context, s *session, meta store.DiscussionTerminalMeta, busy *busyWorkerSnapshot) terminalInfo {
	cols, rows := s.Size()
	v := s.snapshotView()
	owner := s.SizeOwner()
	info := terminalInfo{
		ID: s.ID, WorkspaceID: s.WorkspaceID, Title: v.ptyTitle, Name: v.name, Command: s.Command, Dir: s.Dir,
		Agent: v.agent, BotID: s.BotID, Running: s.Running(), Pid: s.Pid(), Cols: cols, Rows: rows,
		CreatedAt: s.CreatedAt, LastOutputAt: s.LastOutput(), IdleMs: time.Since(s.LastOutput()).Milliseconds(),
		WaitingTasks: d.waitingTasks(s.ID), PhoneSized: s.SizeHeld(),
		SizeOwnerKind: owner.Kind, SizeOwnerID: owner.Key, SizeOwnerLabel: owner.Label,
		Pinned: v.pinned, RunGen: s.runGen, Lark: meta.LarkActive,
		CanUndoTurn: v.turnSnap.canUndo, CanRedoTurn: v.turnSnap.canRedo,
		LastTurnFiles: v.turnSnap.undoFiles, RedoTurnFiles: v.turnSnap.redoFiles,
		UndoTurnSeq: v.turnSnap.undoSeq, RedoTurnSeq: v.turnSnap.redoSeq,
		DiscussionID: meta.DiscussionID, DiscussionTitle: meta.DiscussionTitle, MemberName: meta.MemberName,
	}
	// agent 退出后终端退回普通 shell，最后的状态和会话信息不再给出去，界面、手机都按 shell 显示。
	// 续接的 codex、cursor 第一轮对话前只有会话 ID、没有状态，也要给出去：技能与工具等面板凭它找会话文件
	if (v.state.Status != "" || v.state.SessionID != "") && info.Agent != "" {
		st := v.state
		info.AgentState = &st
		info.Unread = st.Status == agent.StatusIdle && v.unread
	}
	if info.Agent == "" {
		info.ExitedAgent = v.exitedAgent
		info.SessionTitle = v.exitedSessionTitle
		info.FallbackTitle = v.exitedTitle
	} else {
		info.Title = v.confirmedTitle
		info.FallbackTitle = v.confirmedTitle
	}
	if info.Agent == "antigravity" {
		info.AntigravityDir, info.AntigravityDirs = v.agyDir, v.agyDirs
	}
	if info.Running && info.Agent != "" {
		s.mu.Lock()
		perm := strings.TrimSpace(s.permission)
		s.mu.Unlock()
		info.Permission = perm
		if perm == agent.PermissionReadOnly && meta.DiscussionID == "" && !s.discWorker.Load() {
			if busy != nil {
				info.CanDetachToWritable = !busy.isBusy(ctx, d, s.ID)
			} else {
				info.CanDetachToWritable, _ = d.terminalCanDetachToWritable(s)
			}
		}
	}
	if !info.Running {
		code := s.ExitCode()
		info.ExitCode = &code
	}
	return info
}

// startAgentValidated 供已在建工作区前做过快速能力预检的入口调用，请求内复用预检结果，避免 setup 期间目录刷新造成 worktree 残留。
func (d *Daemon) startAgentValidated(w store.Workspace, name string, model agent.Model, prompt string, cols, rows int, env ...string) (*session, error) {
	return d.startAgentWith(d.launchTerminal, w, "", name, model, prompt, cols, rows, false, env...)
}

// startAgentInWithBot 启动 agent 并记录独立终端归属的全局机器人 ID；dir 不为空时在这个目录启动（聊天工作区的子文件夹），否则在工作区目录。
func (d *Daemon) startAgentInWithBot(w store.Workspace, dir, name string, model agent.Model, prompt string, cols, rows int, botID string, env ...string) (*session, error) {
	return d.startAgentWithBot(d.launchTerminal, w, dir, name, model, prompt, cols, rows, true, botID, env...)
}

// startAgentLocked 启动 agent，调用方已经持有 handoff.startMu 的读锁（读锁不可重入）。
func (d *Daemon) startAgentLocked(w store.Workspace, dir, name string, model agent.Model, prompt string, cols, rows int, env ...string) (*session, error) {
	return d.startAgentWith(d.launchTerminalLocked, w, dir, name, model, prompt, cols, rows, true, env...)
}

// startAgentLockedWithBot 同 startAgentLocked，并记录终端归属的全局机器人 ID。
func (d *Daemon) startAgentLockedWithBot(w store.Workspace, dir, name string, model agent.Model, prompt string, cols, rows int, botID string, env ...string) (*session, error) {
	return d.startAgentWithBot(d.launchTerminalLocked, w, dir, name, model, prompt, cols, rows, true, botID, env...)
}

// startAgentLockedValidatedWithBot 同 startAgentLocked，供 taskStart 在已做过前置预检后复用并记录全局机器人 ID，避免并发刷新留下 worktree。
func (d *Daemon) startAgentLockedValidatedWithBot(w store.Workspace, dir, name string, model agent.Model, prompt string, cols, rows int, botID string, env ...string) (*session, error) {
	return d.startAgentWithBot(d.launchTerminalLocked, w, dir, name, model, prompt, cols, rows, false, botID, env...)
}

type launchFunc func(w store.Workspace, argv []string, agentName string, cols, rows int, revive store.Terminal, extraEnv ...string) (*session, error)

// validateLaunchConfig 在建工作区、建 worktree 或拉起 PTY 之前无副作用地校验 agent 与模型/档位/快速模式配置。
func (d *Daemon) validateLaunchConfig(name string, model agent.Model, prompt string) error {
	return d.validateLaunchConfigWith(name, model, prompt, true)
}

func (d *Daemon) validateLaunchConfigWith(name string, model agent.Model, prompt string, checkCatalogFast bool) error {
	if err := d.checkEnabled(name); err != nil {
		return err
	}
	if err := d.launcher.ValidateLaunch(name, model, prompt); err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	if checkCatalogFast && model.Fast != nil && *model.Fast {
		if cat, ok := d.cachedAgentModels(name); ok {
			if err := agent.ValidateFastWithCatalog(name, model, &cat); err != nil {
				return rpc.Errorf(rpc.CodeBadRequest, "%v", err)
			}
		}
	}
	return nil
}

func (d *Daemon) startAgentWith(launch launchFunc, w store.Workspace, dir, name string, model agent.Model, prompt string, cols, rows int, checkCatalogFast bool, env ...string) (*session, error) {
	return d.startAgentWithBot(launch, w, dir, name, model, prompt, cols, rows, checkCatalogFast, "", env...)
}

func (d *Daemon) startAgentWithBot(launch launchFunc, w store.Workspace, dir, name string, model agent.Model, prompt string, cols, rows int, checkCatalogFast bool, botID string, env ...string) (*session, error) {
	name = agent.NormalizeName(name)
	if err := d.validateLaunchConfigWith(name, model, prompt, checkCatalogFast); err != nil {
		return nil, err
	}
	l, err := d.launcher.Launch(name, model, prompt)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	norm := agent.NormalizeResumeModel(name, model.Name, model.Effort, model.Fast)
	initPerm := strings.TrimSpace(model.Permission)
	if initPerm == "" {
		initPerm = agent.PermissionMode(d.cfg.Home)
	}
	s, err := launch(w, l.Argv, name, cols, rows, store.Terminal{Cwd: dir, BotID: botID, Model: norm.Name, Effort: norm.Effort, Fast: norm.Fast, Permission: initPerm}, env...)
	if err != nil {
		return nil, err
	}
	if l.SessionID != "" {
		s.SetAgent(host.AgentState{Status: agent.StatusStarting, SessionID: l.SessionID, At: time.Now()})
		d.saveResume(s, false)
	}
	return s, nil
}

func validateTerminalDir(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return rpc.Errorf(rpc.CodeNotFound, "directory %s no longer exists", dir)
		case errors.Is(err, syscall.ENOTDIR):
			return rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", dir)
		case errors.Is(err, fs.ErrPermission):
			return rpc.Errorf(rpc.CodePermissionDenied, "no permission to access %s", dir)
		default:
			return err
		}
	}
	if !info.IsDir() {
		return rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", dir)
	}
	// os.Stat 只验证上级目录穿透权限，目标目录缺少进入权限（x）时 chdir 才会 EACCES。
	if err := unix.Access(dir, unix.X_OK); err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return rpc.Errorf(rpc.CodeNotFound, "directory %s no longer exists", dir)
		case errors.Is(err, syscall.ENOTDIR):
			return rpc.Errorf(rpc.CodeBadRequest, "%s is not a directory", dir)
		case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EACCES):
			return rpc.Errorf(rpc.CodePermissionDenied, "no permission to access %s", dir)
		}
	}
	return nil
}

func (d *Daemon) startTerminal(w store.Workspace, argv []string, agentName string, cols, rows int, extraEnv ...string) (*session, error) {
	return d.launchTerminal(w, argv, agentName, cols, rows, store.Terminal{}, extraEnv...)
}

// launchTerminal 拉起终端；revive.ID 不为空时是恢复上一个常驻进程留下的终端，沿用它的 ID、目录、名字和创建时间。
// 新终端的 revive 只带 Cwd：在工作区下面的这个目录启动。
func (d *Daemon) launchTerminal(w store.Workspace, argv []string, agentName string, cols, rows int, revive store.Terminal, extraEnv ...string) (*session, error) {
	d.handoff.startMu.RLock()
	defer d.handoff.startMu.RUnlock()
	return d.launchTerminalLocked(w, argv, agentName, cols, rows, revive, extraEnv...)
}

// launchParkedTerminal 启动用于恢复固定休眠会话的真实 PTY，登记本代次候选会话给 hook 路由后再放行执行，
// 确认目标 CLI 实际启动成功后才提交数据库与内存状态；失败时撤销候选路由并释放临时 PTY，原休眠记录保持不变。
func (d *Daemon) launchParkedTerminal(ctx context.Context, w store.Workspace, launchArgv, storeArgv []string, agentName string, cols, rows int, revive store.Terminal, receipt *parkedResumeReceipt, extraEnv ...string) (*session, error) {
	d.handoff.startMu.RLock()
	defer d.handoff.startMu.RUnlock()
	return d.launchTerminalWithReceiptLocked(ctx, w, launchArgv, storeArgv, agentName, cols, rows, revive, receipt, extraEnv...)
}

// launchTerminalLocked 是 launchTerminal 去掉加锁：调用方持有 handoff.startMu 的读锁，
// 把拉起之后的登记（讨论 worker 的任务绑定）也放进同一段，交接取终端快照时不会只拿到终端没有任务。
func (d *Daemon) launchTerminalLocked(w store.Workspace, argv []string, agentName string, cols, rows int, revive store.Terminal, extraEnv ...string) (*session, error) {
	return d.launchTerminalWithReceiptLocked(context.Background(), w, argv, argv, agentName, cols, rows, revive, nil, extraEnv...)
}

func (d *Daemon) launchTerminalWithReceiptLocked(ctx context.Context, w store.Workspace, argv, storeArgv []string, agentName string, cols, rows int, revive store.Terminal, receipt *parkedResumeReceipt, extraEnv ...string) (*session, error) {
	agentName = agent.NormalizeName(agentName)
	if d.exiting.Load() {
		return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down; retry")
	}
	if d.handoff.active() {
		return nil, rpc.Errorf(rpc.CodeConflict, "daemon is handing off to a new version, try again")
	}
	id, dir := store.NewID("t_"), w.Path
	if revive.ID != "" {
		id = revive.ID
	}
	if revive.Cwd != "" {
		dir = revive.Cwd
	}
	if err := validateTerminalDir(dir); err != nil {
		return nil, err
	}
	env := append([]string{
		"POSSE_HOME=" + d.cfg.Home,
		"POSSE_SOCKET=" + SocketPath(d.cfg.Home),
		"POSSE_TERMINAL_ID=" + id,
		"POSSE_WORKSPACE_ID=" + w.ID,
		"POSSE_WORKSPACE_PATH=" + w.Path,
	}, extraEnv...)
	if agentName != "" {
		env = append(env, "POSSE_AGENT="+agentName)
	}
	if revive.BotID != "" {
		if !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "POSSE_BOT_ID=") }) {
			env = append(env, "POSSE_BOT_ID="+revive.BotID)
		}
	}
	env = append(env, d.notesEnv(w)...)
	env = append(env, gitTraceEnv(d.cfg.Home)...)
	if err := d.shellFiles(); err == nil {
		env = append(env, agent.ShellEnv(d.cfg.Home, argv[0], d.userZdotdir)...)
	}
	// 本地终端在 Start 返回前就可能开始读 PTY 并触发 OnTitle；在回调到达瞬间记录前台进程身份，
	// 登记前暂存到 earlyTitles，等 d.terms[id] 注册完毕后按到达顺序校验发出者再应用，
	// 既不丢真实 agent 的首条启动 OSC，也不把登录 shell exec 之前的标题误归给随后启动的 agent。
	type earlyTitle struct {
		title  string
		sender titleSender
	}
	var earlyMu sync.Mutex
	var earlyTitles []earlyTitle
	var metaQ []titleSender
	var titleReady bool
	onTitleMeta := func(_ string, _ string, fg int) {
		found := ""
		if fg > 0 {
			found, _ = agent.OfProcess(fg)
		}
		earlyMu.Lock()
		metaQ = append(metaQ, titleSender{known: true, pg: fg, agent: found})
		earlyMu.Unlock()
	}
	onStartTitle := func(tid, title string) {
		earlyMu.Lock()
		var sender titleSender
		if len(metaQ) > 0 {
			sender = metaQ[0]
			metaQ = metaQ[1:]
		}
		if !titleReady {
			if !sender.known {
				// 无法在到达瞬间确认来源的早期标题不冒充为 agent 标题。
				sender = titleSender{known: true}
			}
			earlyTitles = append(earlyTitles, earlyTitle{title: title, sender: sender})
			earlyMu.Unlock()
			return
		}
		earlyMu.Unlock()
		d.onTitleWithSender(tid, title, sender)
	}
	runGen := int64(1)
	if revive.ID != "" {
		runGen = revive.RunGen + 1
		if runGen < 1 {
			runGen = 1
		}
	}
	origDir := dir
	if revive.ID != "" && revive.Dir != "" {
		origDir = revive.Dir
	}
	env = append(env, "POSSE_TERMINAL_GEN="+strconv.FormatInt(runGen, 10))
	if len(storeArgv) == 0 {
		storeArgv = argv
	}
	if receipt != nil {
		env = append(env,
			"POSSE_RESUME_DIR="+receipt.dir,
			"POSSE_RESUME_READY="+receipt.readyPath,
			"POSSE_RESUME_START="+receipt.startPath,
			"POSSE_RESUME_EXIT="+receipt.exitPath,
			"POSSE_RESUME_TOKEN="+receipt.token,
		)
	}
	execArgv := argv
	var wsCacheDir string
	workspaceSandboxed := false
	if shouldWrapWorkspaceProcess(agentName, env, execArgv) {
		wrapped, cacheDir, wenv, werr := d.wrapWorkspaceProcess(ctx, id, agentName, w, dir, env, receipt, execArgv)
		if werr != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "workspace sandbox unavailable: %v", werr)
		}
		execArgv = wrapped
		wsCacheDir = cacheDir
		env = wenv
		workspaceSandboxed = true
	}
	var earlyStatuses []host.ProgramStatus
	ptyExited := make(chan struct{})
	var exitOnce sync.Once
	var committed, exitDelivered atomic.Bool
	var exitedCode atomic.Int64
	if receipt == nil {
		committed.Store(true)
	}
	deliverExit := func(code int) {
		if exitDelivered.CompareAndSwap(false, true) {
			d.onExitGen(id, runGen, code)
		}
	}
	onExit := func(_ string, code int) {
		if wsCacheDir != "" {
			_ = os.RemoveAll(wsCacheDir)
		}
		exitedCode.Store(int64(code))
		exitOnce.Do(func() { close(ptyExited) })
		if committed.Load() {
			deliverExit(code)
		}
	}
	var pendingRef atomic.Pointer[pendingResume]
	onProgramStatus := d.onProgramStatus
	if receipt != nil {
		onProgramStatus = func(tid string, ps host.ProgramStatus) {
			if p := pendingRef.Load(); p != nil && oscAgent(ps.App) == agentName {
				if _, started := p.execPID(); started {
					p.markHookArrived()
				}
			}
			earlyMu.Lock()
			if !titleReady {
				earlyStatuses = append(earlyStatuses, ps)
				earlyMu.Unlock()
				return
			}
			earlyMu.Unlock()
			d.onProgramStatus(tid, ps)
		}
	}
	t, err := d.terminalHost().Start(host.StartOptions{
		ID: id, WorkspaceID: w.ID, Dir: dir, Command: execArgv, Env: env,
		Cols: cols, Rows: rows, Scrollback: d.cfg.Scrollback, CreatedAt: revive.CreatedAt,
		OnTitle: onStartTitle, OnTitleMeta: onTitleMeta, OnExit: onExit, OnProgramStatus: onProgramStatus, Colors: d.window.current(),
		ImageLimit: d.kittyImageLimitPtr(),
	})
	if err != nil {
		if wsCacheDir != "" {
			_ = os.RemoveAll(wsCacheDir)
		}
		// 仅在目录本身于预检后失效时改写报错，避免把 shell 缺失误报成目录问题。
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOTDIR) {
			if dirErr := validateTerminalDir(dir); dirErr != nil {
				return nil, dirErr
			}
		}
		return nil, err
	}
	info := t.Info()
	var agentGen uint64
	if agentName != "" {
		agentGen = 1
	}
	var grokName, agentTitle, exitedSessionTitle, exitedTitle string
	var savedFallback, savedSessionTitle string
	fallback := lostFallback(revive)
	if revive.ID != "" {
		if agentName == "" {
			exitedSessionTitle, exitedTitle = revive.SessionTitle, fallback
			savedFallback, savedSessionTitle = fallback, revive.SessionTitle
		} else if revive.SessionID != "" {
			savedFallback, savedSessionTitle = fallback, revive.SessionTitle
			if fallback != "" && fallback != agentName {
				if agentName == "grok" {
					grokName = fallback
				} else {
					agentTitle = fallback
				}
			}
		}
	}
	cmd := info.Command
	var resumeToken string
	if receipt != nil {
		cmd = storeArgv
		resumeToken = receipt.token
	} else if workspaceSandboxed {
		cmd = storeArgv
	}
	var initModel, initEffort, initPerm string
	var initFast *bool
	if agentName != "" {
		norm := agent.NormalizeResumeModel(agentName, revive.Model, revive.Effort, revive.Fast)
		initModel, initEffort, initFast = norm.Name, norm.Effort, norm.Fast
		initPerm = strings.TrimSpace(revive.Permission)
		if initPerm == "" {
			initPerm = agent.PermissionMode(d.cfg.Home)
		}
	}
	isTaskWorker := slices.ContainsFunc(extraEnv, func(kv string) bool {
		return strings.HasPrefix(kv, "POSSE_TASK_ID=")
	})
	initSandbox := envLastValue(env, "POSSE_SANDBOX")
	if envLastValue(env, "POSSE_READONLY") == "1" {
		initSandbox = agent.SandboxReadOnly
	} else if workspaceSandboxed {
		initSandbox = agent.SandboxWorkspace
	}
	s := &session{Terminal: t, ID: info.ID, WorkspaceID: info.WorkspaceID, BotID: revive.BotID, sandbox: initSandbox, taskWorker: isTaskWorker, Dir: info.Dir, origDir: origDir, Command: cmd, CreatedAt: info.CreatedAt, runGen: runGen, resumeToken: resumeToken,
		agent: agentName, agentGen: agentGen, model: initModel, effort: initEffort, fast: cloneBoolPtr(initFast), permission: initPerm, hooked: agentName != "", name: revive.Title, pinned: revive.Pinned,
		grokName: grokName, agentTitle: agentTitle, exitedSessionTitle: exitedSessionTitle, exitedTitle: exitedTitle,
		runtime: d.runtime}
	s.chatQueue.setOwner(d.cfg.Home, func() { d.revokeMobileQueueRecallLeases(s.ID) })
	var pending *pendingResume
	if receipt != nil {
		applyRestoredAgentState(s, agentName, receipt.restored)
		pending = &pendingResume{session: s, token: receipt.token, startPath: receipt.startPath, hookArrived: make(chan struct{})}
		pendingRef.Store(pending)
		d.mu.Lock()
		if d.pending == nil {
			d.pending = map[string]*pendingResume{}
		}
		d.pending[id] = pending
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			if d.pending[id] == pending {
				delete(d.pending, id)
			}
			d.mu.Unlock()
		}()
		// 候选会话已就绪可供 hook 路由，放行 Shell 执行目标 CLI。
		if _, err := receipt.readyFile.Write([]byte("go\n")); err != nil {
			t.Close(time.Second)
			return nil, rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session: %v", err)
		}
		if err := waitResumeReceipt(ctx, d.exitDone(), pending, receipt.exitPath, ptyExited, agentName); err != nil {
			t.Close(time.Second)
			return nil, err
		}
	}
	s.resumeMu.Lock()
	d.mu.Lock()
	prev := d.terms[id]
	d.terms[id] = s
	if pending != nil && d.pending[id] == pending {
		delete(d.pending, id)
	}
	d.mu.Unlock()
	if revive.ID != "" {
		var ok bool
		if revive.State == "restart" {
			ok, err = d.store.RestartTerminalGen(id, revive.RunGen, runGen, resumeToken, storeArgv, agentName, revive.SessionID, dir, savedFallback, savedSessionTitle, initModel, initEffort, initFast)
		} else {
			fromState := revive.State
			if fromState == "" {
				fromState = "lost"
			}
			ok, err = d.store.ReviveTerminalGen(id, fromState, runGen, resumeToken, storeArgv, agentName, revive.SessionID, dir, savedFallback, savedSessionTitle, initModel, initEffort, initFast)
		}
		if err != nil || !ok {
			s.resumeMu.Unlock()
			t.Close(time.Second)
			d.mu.Lock()
			if d.terms[id] == s {
				if prev != nil {
					d.terms[id] = prev
				} else {
					delete(d.terms, id)
				}
			}
			d.mu.Unlock()
			if err != nil {
				return nil, err
			}
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal state changed; refresh and try again")
		}
	} else {
		err = d.store.AddTerminal(store.Terminal{ID: id, WorkspaceID: w.ID, Command: storeArgv, Agent: agentName, BotID: revive.BotID, Model: initModel, Effort: initEffort, Fast: initFast, Permission: revive.Permission, Cwd: dir, Dir: origDir, RunGen: runGen, State: "running", CreatedAt: info.CreatedAt})
	}
	if err != nil {
		log.Printf("terminal %s: record: %v", id, err)
	} else {
		s.mu.Lock()
		s.saved = resumeRec{agent: agentName, sid: revive.SessionID, model: initModel, effort: initEffort, fast: fastToState(initFast), cwd: dir, label: savedFallback, sessionTitle: savedSessionTitle}
		s.savedGen = agentGen
		s.savedSet = true
		s.mu.Unlock()
	}
	s.resumeMu.Unlock()
	// 新运行代次会话挂载完成后立即清空该终端 ID 的旧发送去重缓存，覆盖重启与休眠唤醒换代。
	d.sendDedup.DropTerminal(id)
	if d.mobile != nil {
		d.mobile.DropTerminalSendDedup(id)
	}
	if receipt != nil {
		committed.Store(true)
		select {
		case <-pending.hookArrived:
			// 候选期内已收到启动 hook 时补写一次元数据，确保新上报的会话字段落库。
			d.saveResume(s, false)
		default:
		}
		select {
		case <-ptyExited:
			deliverExit(int(exitedCode.Load()))
		default:
		}
	}
	if prev != nil && prev != s {
		// 替换自然退出的同 ID 旧实例后立即释放其 PTY、终端内核与残留接入连接。
		prev.Close(0)
	}
	for {
		earlyMu.Lock()
		if len(earlyTitles) == 0 && len(earlyStatuses) == 0 {
			titleReady = true
			earlyMu.Unlock()
			break
		}
		batch := earlyTitles
		earlyTitles = nil
		statusBatch := earlyStatuses
		earlyStatuses = nil
		earlyMu.Unlock()
		for _, item := range batch {
			d.onTitleWithSender(id, item.title, item.sender)
		}
		for _, ps := range statusBatch {
			d.onProgramStatus(id, ps)
		}
	}
	return s, nil
}

type titleSender struct {
	known bool
	pg    int
	agent string
}

func (d *Daemon) onTitle(id, title string) {
	d.onTitleWithSender(id, title, titleSender{})
}

func (d *Daemon) onTitleWithSender(id, title string, sender titleSender) {
	d.mu.Lock()
	s := d.terms[id]
	d.mu.Unlock()
	if s == nil {
		return
	}
	d.checkAgentGone(s)
	// agent 启动时会设标题，在这里顺便看前台换没换成别的 agent
	name, gen := d.foregroundGen(s)
	if name == "" {
		return
	}
	fgIsAgent := false
	if sender.known {
		fgIsAgent = sender.agent != "" && sender.agent == name && s.matchesSenderPg(name, gen, sender.pg)
	} else if pg := s.Foreground(); pg > 0 {
		found, _ := agent.OfProcess(pg)
		fgIsAgent = found == name
	}
	if name == "grok" {
		go d.grokUsage(false)
		if fgIsAgent {
			if n, ok := agent.GrokName(title); ok && (n != "" || strings.TrimSpace(title) != "") {
				s.mu.Lock()
				if s.agent == name && s.agentGen == gen && (!sender.known || s.agentPg == 0 || s.agentPg == sender.pg) {
					s.grokName = n
				}
				s.mu.Unlock()
			}
		}
	} else if fgIsAgent && agent.BareTitle(title) != "" {
		s.mu.Lock()
		if s.agent == name && s.agentGen == gen && (!sender.known || s.agentPg == 0 || s.agentPg == sender.pg) {
			s.agentTitle = title
		}
		s.mu.Unlock()
	}
	if sender.known && !fgIsAgent {
		return
	}
	// 报过 7501 的 agent 只从标题里看等待（Claude 这时也不往标题里写状态了）
	if s.oscActive() {
		d.titleWaiting(s, name, gen, title)
		return
	}
	status := agent.TitleStatus
	if !s.isHooked() {
		status = agent.TitleOnlyStatus
	}
	if st, ok := status(name, title, s.Agent().Status); ok {
		d.setAgentFor(s, host.AgentState{Status: st, Event: "title", At: time.Now()}, gen)
	}
}

// foreground 看前台换没换成别的 agent，换了就重置 agent 状态，返回终端里的 agent。
func (d *Daemon) foreground(s *session) string {
	name, _ := d.foregroundGen(s)
	return name
}

func (d *Daemon) foregroundGen(s *session) (string, uint64) {
	name, _, _, _, gen := s.detectAgent()
	return name, gen
}

func (d *Daemon) onExitGen(id string, runGen int64, code int) {
	if d.plugins != nil {
		d.cancelActivePluginCLIByTerminal(id)
	}
	// 交接期间旧进程不处理退出：成功了由新进程盯着，失败了恢复时补上
	if d.handoff.deferExit(id, runGen, code) {
		return
	}
	// 聊天文件夹按启动时的目录认：shell 后来 cd 去的目录可能是别的聊天的。用户关掉的终端已经不在列表里，由 closeSession 清理
	var dir string
	var pinned bool
	if s := d.liveSession(id); s != nil && s.runGen == runGen {
		if s.restarting.Load() {
			return
		}
		dir = cmp.Or(s.origDir, s.Dir)
		pinned = s.isPinned()
	}
	// 常驻进程退出时关掉的终端留着记录，下次启动后恢复。关机时直接跑命令（不在交互式 shell 里）的终端
	// 可能比常驻进程先收到 SIGTERM 退出，等 resumeSettle 再记，这期间常驻进程开始退出就留着
	time.AfterFunc(resumeSettle, func() {
		if d.exiting.Load() {
			return
		}
		unlock := d.lockTerminal(id)
		defer unlock()
		if d.exiting.Load() {
			return
		}
		if s := d.liveSession(id); s != nil {
			if s.runGen != runGen {
				// 该 ID 已恢复出更新一代的进程，旧进程的延迟退出绝不覆写新记录。
				return
			}
			if s.isPinned() {
				pinned = true
				if s.agentName() != "" || s.savedAgent() != "" {
					// 已固定的 Agent 会话自然退出后暂存为 parked：保留记录以防冷重启被清理，
					// 用户随后关闭标签时仍可平滑收进侧栏，且不会删掉聊天目录。
					ok, err := d.store.ParkRunningTerminal(id, runGen)
					if err != nil {
						log.Printf("terminal %s: park after natural exit: %v", id, err)
					} else if ok {
						d.markParkedChanged()
					}
					return
				}
			}
		}
		// 仅更新同一运行代次且仍为 running 的记录，避免覆盖已转为 parked/lost 或新恢复的实例。
		changed, err := d.store.ExitTerminalIfRunningGen(id, runGen)
		if err != nil {
			log.Printf("terminal %s: record exit: %v", id, err)
		}
		if changed && !pinned {
			d.dropChatFolder(id, dir)
		}
	})
	d.workerGone(id, fmt.Sprintf("worker terminal exited (code %d) before reporting", code))
	d.refreshAwake()
	go d.collectRuntimes(id)
}

type terminalCreateParams struct {
	Workspace   string   `json:"workspace"`
	RequireChat bool     `json:"requireChat,omitempty"`
	Command     []string `json:"command"`
	Agent       string   `json:"agent"`
	BotID       string   `json:"botId,omitempty"`
	agent.Model
	Prompt string `json:"prompt"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

func (d *Daemon) terminalCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if info, err := d.resolveBotCaller(ctx, ""); err != nil {
		return nil, err
	} else if info.Trust == store.TrustExternal || info.IsReadOnly || info.IsWorker || info.IsLark || info.IsSchedule || info.BotID != "" {
		return nil, rpc.Errorf(rpc.CodePermissionDenied, "restricted or read-only terminal cannot create terminals")
	}
	var p terminalCreateParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	p.Agent = agent.NormalizeName(p.Agent)
	p.BotID = strings.TrimSpace(p.BotID)
	w, err := d.workspace(p.Workspace)
	if err != nil {
		return nil, err
	}
	if p.RequireChat && (w.Kind != "main" || !samePath(w.Path, d.chatDir())) {
		return nil, rpc.Errorf(rpc.CodeConflict, "chat directory changed; refresh before starting a chat")
	}
	var s *session
	switch {
	case p.BotID != "" && len(p.Command) > 0:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "bot and command are exclusive")
	case p.BotID != "":
		bot, rerr := d.store.FindBot(p.BotID)
		if errors.Is(rerr, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "bot %q not found", p.BotID)
		}
		if rerr != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "load bot: %v", rerr)
		}
		ag := p.Agent
		if ag == "" {
			ag = agent.NormalizeName(bot.Agent)
		}
		if ag == "" {
			cands := d.enabledAgents()
			if cands == nil {
				cands = agent.WithoutDisabled(d.cfg.Home, agent.Known)
			}
			for _, cand := range cands {
				if agent.CanJoinDiscussion(cand) {
					ag = cand
					break
				}
			}
		}
		if ag == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "no enabled agent available for bot")
		}
		model := p.Model
		if model.IsZero() && (bot.Agent == "" || ag == agent.NormalizeName(bot.Agent)) {
			model.Name = bot.Model
			model.Effort = bot.Effort
		}
		extraEnv := []string{"POSSE_BOT_ID=" + bot.ID}
		eff := agent.EffectivePolicy(bot.Permission, bot.Sandbox, "", "", "")
		model.Permission = eff.Permission
		model.Sandbox = eff.Sandbox
		if eff.Permission == agent.PermissionReadOnly {
			extraEnv = append(extraEnv, "POSSE_READONLY=1")
		}
		extraEnv = append(extraEnv, "POSSE_SANDBOX="+eff.Sandbox)
		if ag == "grok" || ag == "opencode" {
			model.BotBrief = d.botBrief(bot.ID)
		}
		s, err = d.startUserAgentWithBot(w, ag, model, p.Prompt, p.Cols, p.Rows, bot.ID, extraEnv...)
	case p.Agent != "" && len(p.Command) > 0:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "agent and command are exclusive")
	case p.Agent == "" && !p.Model.IsZero():
		return nil, rpc.Errorf(rpc.CodeBadRequest, "model, effort, and fast mode require agent")
	case p.Agent != "":
		s, err = d.startUserAgent(w, p.Agent, p.Model, p.Prompt, p.Cols, p.Rows)
	case len(p.Command) > 0:
		s, err = d.startTerminal(w, p.Command, "", p.Cols, p.Rows)
	default:
		s, err = d.startTerminal(w, agent.ShellArgv(""), "", p.Cols, p.Rows)
	}
	if err != nil {
		return nil, err
	}
	return d.terminalInfo(s), nil
}

type terminalListParams struct {
	Workspace string `json:"workspace"`
}

func (d *Daemon) terminalList(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalListParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	wid := ""
	if p.Workspace != "" {
		w, err := d.workspace(p.Workspace)
		if err != nil {
			return nil, err
		}
		wid = w.ID
	}
	lost, err := d.lostOnlyInContext(ctx, wid)
	if err != nil {
		return nil, err
	}
	return d.terminalInfosWithMeta(ctx, d.sessionsIn(wid), lost, d.discussionTerminalsContext(ctx), nil), nil
}

type terminalSel struct {
	Terminal string `json:"terminal"`
}

type terminalShowResult struct {
	terminalInfo
	Workspace string   `json:"workspace"`
	Screen    []string `json:"screen"`
}

func (d *Daemon) terminalShow(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalSel
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	res := terminalShowResult{terminalInfo: d.terminalInfo(s), Screen: s.Screen()}
	if w, err := d.store.Workspace(s.WorkspaceID); err == nil {
		res.Workspace = d.workspaceLabel(w)
	}
	return res, nil
}

type terminalReadParams struct {
	Terminal string `json:"terminal"`
	Lines    int    `json:"lines"`
	Screen   bool   `json:"screen"`
}

type terminalReadResult struct {
	Terminal   string   `json:"terminal"`
	Running    bool     `json:"running"`
	TotalLines int      `json:"totalLines"`
	Lines      []string `json:"lines"`
}

func (d *Daemon) terminalRead(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalReadParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	var lines []string
	if p.Screen {
		lines = s.Screen()
	} else {
		lines = s.Lines()
	}
	total := len(lines)
	if p.Lines <= 0 {
		p.Lines = 60
	}
	if !p.Screen && len(lines) > p.Lines {
		lines = lines[len(lines)-p.Lines:]
	}
	return terminalReadResult{Terminal: s.ID, Running: s.Running(), TotalLines: total, Lines: lines}, nil
}

type terminalSendParams struct {
	Terminal  string   `json:"terminal"`
	Text      string   `json:"text"`
	Enter     bool     `json:"enter"`
	Keys      []string `json:"keys"`
	RequestID string   `json:"requestId,omitempty"`
}

var keyBytes = map[string]string{
	"enter": "\r", "return": "\r", "tab": "\t", "shift-tab": "\x1b[Z", "esc": "\x1b", "escape": "\x1b",
	"backspace": "\x7f", "space": " ", "up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D",
	"home": "\x1b[H", "end": "\x1b[F", "pageup": "\x1b[5~", "pagedown": "\x1b[6~",
	"ctrl-c": "\x03", "ctrl-d": "\x04", "ctrl-l": "\x0c", "ctrl-u": "\x15", "ctrl-z": "\x1a",
}

// cursorKeysApp 把方向键、Home、End 换成光标键应用模式下的编码（ESC [ A → ESC O A）。
func cursorKeysApp(b string) string {
	if len(b) == 3 && b[:2] == "\x1b[" && strings.IndexByte("ABCDHF", b[2]) >= 0 {
		return "\x1bO" + b[2:]
	}
	return b
}

// liveTerminalAgent 返回终端当前真实运行的前台 Agent 名：先核对旧 Agent 是否已退出，
// 当前未绑定 Agent 时再通过前台进程组即时识别在 shell 中手动启动的 Agent。
func (d *Daemon) liveTerminalAgent(s *session) string {
	if s == nil || !s.Running() {
		return ""
	}
	d.checkAgentGone(s)
	if name := s.agentName(); name != "" {
		return name
	}
	return d.foreground(s)
}

func (d *Daemon) terminalSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalSendParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	reqID := strings.TrimSpace(p.RequestID)
	if len(reqID) > agent.MaxSendRequestIDLen {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "requestId too long")
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	if err := d.mustRunning(s); err != nil {
		return nil, err
	}
	var keys []string
	app := len(p.Keys) > 0 && s.CursorKeysApp()
	for _, k := range p.Keys {
		b, ok := keyBytes[strings.ToLower(k)]
		if !ok {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown key %q", k)
		}
		if app {
			b = cursorKeysApp(b)
		}
		keys = append(keys, b)
	}
	var claim *agent.SendDedupClaim
	if reqID != "" {
		digest := agent.SendPayloadDigest(struct {
			Terminal string
			Text     string
			Enter    bool
			Keys     []string
		}{s.ID, p.Text, p.Enter, p.Keys})
		var hit bool
		claim, _, hit, err = d.sendDedup.Begin(ctx, s.ID, reqID, digest)
		if err != nil {
			if errors.Is(err, agent.ErrSendRequestConflict) {
				return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
			}
			return nil, err
		}
		if hit {
			return map[string]any{"terminal": s.ID, "sent": true, "deduplicated": true}, nil
		}
		defer claim.Abort()
	}
	policy := agent.SendPolicyFor(d.liveTerminalAgent(s))
	if p.Text != "" {
		payload := policy.EncodeText(p.Text, s.BracketedPaste())
		if err := s.SendContext(ctx, payload); err != nil {
			return nil, err
		}
		d.noteTerminalUserInput(s, payload)
	}
	if p.Enter {
		if p.Text != "" {
			if delay := policy.EnterDelayFor(p.Text, agent.SendInput); delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
		}
		keys = append(keys, "\r")
	}
	for _, k := range keys {
		if err := s.SendContext(ctx, []byte(k)); err != nil {
			return nil, err
		}
		d.noteTerminalUserInput(s, []byte(k))
	}
	if claim != nil {
		claim.Commit(true)
	}
	if p.Text != "" || p.Enter || len(keys) > 0 {
		d.markScheduleRunReadByWorker(s.ID)
	}
	return map[string]any{"terminal": s.ID, "sent": true}, nil
}

type terminalWaitParams struct {
	Terminal  string `json:"terminal"`
	For       string `json:"for"` // exit | idle | text | status
	IdleMs    int    `json:"idleMs"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	TimeoutMs int    `json:"timeoutMs"`
}

type terminalWaitResult struct {
	Matched  bool         `json:"matched"`
	For      string       `json:"for"`
	Terminal terminalInfo `json:"terminal"`
}

func (d *Daemon) terminalWait(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalWaitParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	timeout := 10 * time.Minute
	if p.TimeoutMs > 0 {
		timeout = time.Duration(p.TimeoutMs) * time.Millisecond
	}
	idle := time.Duration(p.IdleMs) * time.Millisecond
	if idle <= 0 {
		idle = 3 * time.Second
	}
	statuses := map[string]bool{}
	for _, st := range strings.Split(p.Status, ",") {
		if st = strings.TrimSpace(st); st != "" {
			statuses[st] = true
		}
	}
	switch p.For {
	case "exit", "idle":
	case "text":
		if p.Text == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "text required")
		}
	case "status":
		if len(statuses) == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "status required (working, waiting, idle)")
		}
	default:
		return nil, rpc.Errorf(rpc.CodeBadRequest, "for must be exit, idle, text or status")
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var lastText time.Time
	for {
		changed := s.Changed()
		var tick <-chan time.Time
		matched := false
		switch p.For {
		case "exit":
			matched = !s.Running()
		case "idle":
			since := time.Since(s.LastOutput())
			// 交接期间不读 PTY，没有输出不代表空闲；等交接结束回 restarting，CLI 到新进程上接着等
			matched = (since >= idle && !d.handoff.active()) || !s.Running()
			if !matched {
				// 交接中 since 可能已超过 idle，负的等待会让循环空转
				tick = time.After(max(idle-since, 200*time.Millisecond))
			}
		case "text":
			// 全文检索有成本，输出很频繁时限制在每 200ms 一次
			if wait := 200*time.Millisecond - time.Since(lastText); wait > 0 {
				tick = time.After(wait)
				changed = nil
			} else {
				lastText = time.Now()
				matched = s.ContainsText(p.Text)
				if !matched && !s.Running() {
					return nil, rpc.Errorf(rpc.CodeConflict, "terminal exited before %q appeared", p.Text)
				}
			}
		case "status":
			matched = statuses[s.Agent().Status]
			if !matched && !s.Running() {
				return nil, rpc.Errorf(rpc.CodeConflict, "terminal exited (code %d) before status %s", s.ExitCode(), p.Status)
			}
		}
		if matched {
			return terminalWaitResult{Matched: true, For: p.For, Terminal: d.terminalInfo(s)}, nil
		}
		select {
		case <-changed:
		case <-tick:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, rpc.Errorf(rpc.CodeTimeout, "timed out after %s waiting for %s", timeout, p.For)
		}
	}
}

type terminalResizeParams struct {
	Terminal string `json:"terminal"`
	Cols     int    `json:"cols"`
	Rows     int    `json:"rows"`
}

func (d *Daemon) terminalResize(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalResizeParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	if p.Cols < 2 || p.Rows < 2 || p.Cols > 1000 || p.Rows > 500 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid size %dx%d", p.Cols, p.Rows)
	}
	s.Resize(p.Cols, p.Rows)
	return d.terminalInfo(s), nil
}

type terminalClearParams struct {
	Terminal string `json:"terminal"`
	Redraw   bool   `json:"redraw"`
}

// terminalClear 清屏并清空回滚区，见 host.Terminal.Clear。
func (d *Daemon) terminalClear(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalClearParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	if err := s.ClearContext(ctx, p.Redraw); err != nil {
		return nil, err
	}
	return d.terminalInfo(s), nil
}

const (
	copyKeyDefaultWait  = 350 * time.Millisecond
	copyKeyMaxWait      = 1000 * time.Millisecond
	copyKeyPollInterval = 15 * time.Millisecond
	copyKeyMaxDataBytes = 64
	copyKeyMaxTextBytes = 512 << 10
)

type terminalCopyKeyParams struct {
	Terminal string `json:"terminal"`
	Data     string `json:"data"`
	WaitMs   int    `json:"waitMs,omitempty"`
}

type terminalCopyKeyResult struct {
	Changed bool   `json:"changed"`
	Text    string `json:"text,omitempty"`
}

func (d *Daemon) clipboardChangeCount() (int64, bool) {
	if d.clipChangeCount != nil {
		return d.clipChangeCount()
	}
	return sysClipboardChangeCount()
}

func (d *Daemon) clipboardText(maxBytes int) (string, bool) {
	if d.clipText != nil {
		return d.clipText(maxBytes)
	}
	return sysClipboardText(maxBytes)
}

// terminalCopyKey 在发送复制快捷键前记录本机剪贴板版本号，发送后在短窗口内检测是否发生新写入，
// 仅在版本号变化时回传新文本，用于远端 macOS 上程序（如 Codex）直接写 NSPasteboard 而不发 OSC 52 的场景。
func (d *Daemon) terminalCopyKey(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalCopyKeyParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Data) == 0 || len(p.Data) > copyKeyMaxDataBytes {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid copy key sequence")
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	if err := d.mustRunning(s); err != nil {
		return nil, err
	}
	before, supported := d.clipboardChangeCount()
	if err := s.SendContext(ctx, []byte(p.Data)); err != nil {
		return nil, err
	}
	if !supported {
		return terminalCopyKeyResult{}, nil
	}
	wait := copyKeyDefaultWait
	if p.WaitMs > 0 {
		wait = min(time.Duration(p.WaitMs)*time.Millisecond, copyKeyMaxWait)
	}
	interval := d.clipPollInterval
	if interval <= 0 {
		interval = copyKeyPollInterval
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if after, ok := d.clipboardChangeCount(); ok && after != before {
			// 程序可能先 clearContents 再 setString，若瞬间读到空文本继续等待至写入完成或超时。
			if text, ok := d.clipboardText(copyKeyMaxTextBytes); ok && text != "" {
				return terminalCopyKeyResult{Changed: true, Text: text}, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return terminalCopyKeyResult{}, nil
		case <-ticker.C:
		}
	}
}

// terminalRename 记下用户给标签起的名字，空字符串恢复默认。
func (d *Daemon) terminalRename(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string `json:"terminal"`
		Name     string `json:"name"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	return d.renameTerminal(ctx, p.Terminal, p.Name)
}

func (d *Daemon) renameTerminal(ctx context.Context, id, rawName string) (any, error) {
	if id == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal id required")
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	name := strings.TrimSpace(rawName)
	// 和恢复/休眠/关闭串行，避免改名与恢复重建交错
	unlock := d.lockTerminal(id)
	defer unlock()
	s := d.liveSession(id)
	if s == nil {
		// 还没恢复或已休眠的终端只改记录，不为改名拉起它
		t, err := d.store.DormantTerminal(id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
			}
			return nil, err
		}
		if err := d.store.SetTerminalTitle(t.ID, name); err != nil {
			return nil, err
		}
		t.Title = name
		return d.lostInfo(t), nil
	}
	if err := d.setTerminalName(s, name); err != nil {
		return nil, err
	}
	return d.terminalInfo(s), nil
}

// setTerminalName 串行写库和内存，避免标签改名与会话改名交错后各留一个名字。
func (d *Daemon) setTerminalName(s *session, name string) error {
	s.nameMu.Lock()
	defer s.nameMu.Unlock()
	if err := d.store.SetTerminalTitle(s.ID, name); err != nil {
		return err
	}
	s.mu.Lock()
	s.name = name
	s.mu.Unlock()
	return nil
}

// terminalReclaimSize 让当前桌面端收回被手机或另一台电脑占着的尺寸，按本端期望尺寸重排。
func (d *Daemon) terminalReclaimSize(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string `json:"terminal"`
		Cols     int    `json:"cols,omitempty"`
		Rows     int    `json:"rows,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Cols != 0 || p.Rows != 0 {
		if p.Cols < 2 || p.Rows < 2 || p.Cols > 1000 || p.Rows > 500 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal size")
		}
	}
	s, err := d.sessionForRequest(ctx, p.Terminal)
	if err != nil {
		return nil, err
	}
	if req, ok := ctx.Value(desktopCallContext{}).(desktopRequestContext); ok && req.identity.ClientID != "" {
		d.desktop.mu.Lock()
		label := d.desktopLabelLocked(&req.identity)
		d.desktop.mu.Unlock()
		s.ReclaimSizeBy(host.DesktopClient{Key: req.identity.ClientID, Label: label}, p.Cols, p.Rows)
	} else {
		s.ReclaimSize()
	}
	return d.terminalInfo(s), nil
}

// terminalPin 固定或取消固定一个 Agent 会话；对已休眠（parked）项取消固定会彻底移除记录。
// IfNotParked 为真时，若目标在锁内已变为 parked（例如另一端刚关闭休眠），拒绝顺手删掉休眠记录。
func (d *Daemon) terminalPin(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal    string `json:"terminal"`
		Pinned      *bool  `json:"pinned"`
		IfNotParked bool   `json:"ifNotParked,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Pinned == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "pinned boolean required")
	}
	return d.pinTerminal(ctx, p.Terminal, *p.Pinned, p.IfNotParked)
}

func (d *Daemon) pinTerminal(ctx context.Context, id string, pinned, ifNotParked bool) (any, error) {
	if id == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal id required")
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	unlock := d.lockTerminal(id)
	defer unlock()
	s := d.liveSession(id)
	if s == nil {
		t, err := d.store.DormantTerminal(id)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
		}
		if pinned {
			if t.Agent == "" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "only agent sessions can be pinned")
			}
			if !t.Pinned {
				if err := d.store.SetTerminalPinned(t.ID, true); err != nil {
					return nil, err
				}
				t.Pinned = true
			}
			return d.lostInfo(t), nil
		}
		if t.State == "parked" {
			if ifNotParked {
				return nil, rpc.Errorf(rpc.CodeConflict, "terminal state changed; refresh and try again")
			}
			if err := d.store.DeleteTerminal(t.ID); err != nil {
				return nil, err
			}
			d.dropChatFolder(t.ID, cmp.Or(t.Dir, t.Cwd))
			return map[string]any{"removed": t.ID, "pinned": false}, nil
		}
		if t.Pinned {
			if err := d.store.SetTerminalPinned(t.ID, false); err != nil {
				return nil, err
			}
			t.Pinned = false
		}
		return d.lostInfo(t), nil
	}
	if !pinned && ifNotParked && !s.Running() {
		// 自然退出后已在库中对外发布为 parked 时，带 ifNotParked 的旧运行态取消固定请求不能顺手清除休眠记录。
		if _, err := d.store.ParkedTerminal(s.ID); err == nil {
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal state changed; refresh and try again")
		}
	}
	if err := d.setSessionPinned(s, pinned); err != nil {
		return nil, err
	}
	return d.terminalInfo(s), nil
}

// setSessionPinned 更新托管终端的固定状态；调用方须已持有该终端生命周期锁。
func (d *Daemon) setSessionPinned(s *session, pinned bool) error {
	if pinned {
		if s.agentName() == "" && s.savedAgent() == "" {
			return rpc.Errorf(rpc.CodeBadRequest, "only agent sessions can be pinned")
		}
		if s.Running() {
			if err := d.saveResumeErr(s, false); err != nil {
				return err
			}
		}
	}
	if err := d.store.SetTerminalPinned(s.ID, pinned); err != nil {
		return err
	}
	if !pinned && !s.Running() {
		// 自然退出后暂存为 parked 的固定标签被取消固定时，恢复为 exited，避免残留假休眠行。
		if _, err := d.store.ExitTerminalForGen(s.ID, s.runGen); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.pinned = pinned
	needResync := !pinned && s.agent == "" && s.saved.agent != ""
	s.mu.Unlock()
	if needResync {
		go d.saveResume(s, true)
	}
	return nil
}

type terminalCloseParams struct {
	Terminal string `json:"terminal"`
	GraceMs  int    `json:"graceMs"`
}

func (d *Daemon) closeTerminalRPC(ctx context.Context, id string, grace time.Duration, forcePin bool) (map[string]any, error) {
	if id == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal id required")
	}
	_, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	exitCode, found, parked, err := d.closeTerminalLockedOp(id, grace, forcePin)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
	}
	res := map[string]any{"closed": id}
	if exitCode != nil {
		res["exitCode"] = *exitCode
	}
	if parked {
		res["parked"] = true
	} else {
		d.markScheduleRunReadByWorker(id)
		d.maybePruneScheduleWorktreesByWorker(id)
	}
	return res, nil
}

// terminalPark 原子执行「固定并关闭」：把 Agent 会话固定并转为侧栏休眠；旧版 daemon 不认识此方法会安全报错。
func (d *Daemon) terminalPark(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalCloseParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	grace := 2 * time.Second
	if p.GraceMs > 0 {
		grace = time.Duration(p.GraceMs) * time.Millisecond
	}
	return d.closeTerminalRPC(ctx, p.Terminal, grace, true)
}

// terminalResume 显式唤醒一个已固定休眠的 Agent 会话；普通只读/接入接口绝不隐式唤醒。
func (d *Daemon) terminalResume(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string `json:"terminal"`
		Cols     int    `json:"cols"`
		Rows     int    `json:"rows"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, err := d.resumeParkedTerminal(ctx, p.Terminal, p.Cols, p.Rows)
	if err != nil {
		return nil, err
	}
	return d.terminalInfo(s), nil
}

// terminalRestart 原地快速重启终端：先保存最新会话信息并关闭旧进程树，再以同一 ID 续接原会话或重开 Shell。
func (d *Daemon) terminalRestart(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string `json:"terminal"`
		Cols     int    `json:"cols"`
		Rows     int    `json:"rows"`
		GraceMs  int    `json:"graceMs"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	grace := 2 * time.Second
	if p.GraceMs > 0 {
		grace = time.Duration(p.GraceMs) * time.Millisecond
	}
	s, err := d.restartTerminal(ctx, p.Terminal, p.Cols, p.Rows, grace)
	if err != nil {
		return nil, err
	}
	return d.terminalInfo(s), nil
}

func (d *Daemon) terminalClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var p terminalCloseParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	grace := 2 * time.Second
	if p.GraceMs > 0 {
		grace = time.Duration(p.GraceMs) * time.Millisecond
	}
	return d.closeTerminalRPC(ctx, p.Terminal, grace, false)
}

type hookEventParams struct {
	TerminalID  string          `json:"terminalId"`
	RunGen      int64           `json:"runGen,omitempty"`
	ResumeToken string          `json:"resumeToken,omitempty"`
	Agent       string          `json:"agent"`
	Event       string          `json:"event"`
	Payload     json.RawMessage `json:"payload"`
	ParentPID   int             `json:"parentPid"`
}

func (d *Daemon) hookSession(p hookEventParams) (*session, *pendingResume) {
	d.mu.Lock()
	pending := d.pending[p.TerminalID]
	live := d.terms[p.TerminalID]
	d.mu.Unlock()
	if pending != nil && pending.matchesHook(p) {
		return pending.session, pending
	}
	if live != nil {
		if p.RunGen > 0 && live.runGen != p.RunGen {
			return nil, nil
		}
		if p.ResumeToken != "" && live.resumeToken != p.ResumeToken {
			return nil, nil
		}
		return live, nil
	}
	return nil, nil
}

func (d *Daemon) hookEvent(ctx context.Context, raw json.RawMessage) (any, error) {
	var p hookEventParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	s, pending := d.hookSession(p)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", p.TerminalID)
	}
	if p.Agent == "antigravity" {
		if pending != nil {
			pending.markHookArrived()
		}
		return d.antigravityHook(ctx, s, p), nil
	}
	// 1. 子 agent 结束事件只交给当前匹配的主 agent 处理；其余子 agent 事件（含带 agent_id 的 SessionEnd）直接忽略，绝不认领终端。
	if id, ok := agent.SubagentStopped(p.Agent, p.Event, p.Payload); ok {
		if s.agentName() == p.Agent {
			d.subagentStopped(s, id)
		}
		return map[string]bool{"ignored": true}, nil
	}
	if agent.IsSubagentEvent(p.Payload) {
		return map[string]bool{"ignored": true}, nil
	}
	// 2. 原生退出事件（含 Cursor 小写 sessionEnd）统一校验当前 agent 与会话归属，绝不调用 markHooked 认领或重挂终端。
	isExit := agent.IsExitEvent(p.Agent, p.Event)
	st, ok := agent.MapEvent(p.Agent, p.Event, p.Payload)
	var gen uint64
	if isExit {
		var curAgent string
		curAgent, gen = s.agentIdentity()
		if curAgent == "" || curAgent != p.Agent {
			log.Printf("terminal %s: ignored %s %s (terminal is on %q)", s.ID, p.Agent, p.Event, curAgent)
			return map[string]bool{"ignored": true}, nil
		}
		if sid, cur := agent.SessionOf(p.Payload), s.Agent().SessionID; sid != "" && cur != "" && sid != cur {
			log.Printf("terminal %s: ignored %s %s of session %s (terminal is on %s)", s.ID, p.Agent, p.Event, sid, cur)
			return map[string]bool{"ignored": true}, nil
		}
	} else {
		curAgent, curGen := s.agentIdentity()
		if curAgent != "" && curAgent != p.Agent {
			d.checkAgentGone(s)
			curAgent, curGen = s.agentIdentity()
		}
		gen = curGen
		// 状态事件与实例认领分开：
		// - 已绑定同家 agent 时直接放行（支持让出前台打开编辑器或跑子命令期间上报）；
		// - 当前无 agent（shell）时允许有状态映射的事件认领；
		// - 当前已有其他 agent 时只有前台进程确认为上报方才允许切换，拒绝迟到或嵌套的异家 hook。
		switch {
		case curAgent != "" && curAgent != p.Agent:
			found := ""
			if pg := s.Foreground(); pg > 0 {
				found, _ = agent.OfProcess(pg)
			}
			if found != p.Agent || !ok {
				log.Printf("terminal %s: ignored %s %s (terminal is on %q)", s.ID, p.Agent, p.Event, curAgent)
				return map[string]bool{"ignored": true}, nil
			}
			gen = s.markHooked(p.Agent, agent.SessionOf(p.Payload))
		case curAgent == "":
			if ok {
				gen = s.markHooked(p.Agent, agent.SessionOf(p.Payload))
			}
		case ok && !s.isHooked():
			gen = s.markHooked(p.Agent, agent.SessionOf(p.Payload))
		}
	}
	isIdleNotice := (p.Agent == "claude" || p.Agent == "grok") && p.Event == "Notification" && ok && st.Status == agent.StatusIdle
	s.mu.Lock()
	if !isIdleNotice {
		// 60s idle_prompt 是纯空闲提醒而非进展信号，绝不能递增 hookSeq 误取消挂起的 Stop 续跑失败回退。
		s.hookSeq++
	}
	seq := s.hookSeq
	s.mu.Unlock()
	if pending != nil {
		pending.markHookArrived()
	}
	d.usageHook(p.Agent, p.Event, p.Payload)
	d.noteToolWrites(s, p.Agent, p.Event, p.Payload)
	if !ok {
		// Claude SessionStart(source="compact") 刻意不覆盖运行状态（ok=false），但绑定角色的终端仍需重新注入 SOUL/MEMORY。
		if brief := d.sessionBrief(ctx, s, p); brief != "" {
			return hookEventResult{AgentState: s.Agent(), Brief: brief}, nil
		}
		return map[string]bool{"ignored": true}, nil
	}
	rawBGWait := st.BackgroundWait
	hasBGWork := agent.HasBackgroundWork(p.Agent, p.Event, p.Payload)
	hookBGTasks, hasHookBGTasks := agent.ExtractBackgroundTasks(p.Agent, p.Event, p.Payload)
	st.At = time.Now()
	// Codex 结束别的会话时也报 SessionEnd，进程照样在跑：实测有它自己去结束几天前的旧会话的，还没发过消息
	// （终端还没记下会话）时也分不清是不是自己的。hook 在 Codex 退出前同步调用，等一会儿看进程还在不在再定
	if st.Status == agent.StatusExited && p.Agent == "codex" {
		sid, wantSID := st.SessionID, cmp.Or(st.SessionID, s.Agent().SessionID)
		time.AfterFunc(codexEndGrace, func() { d.codexSessionEnded(s, sid, wantSID, gen) })
		return map[string]bool{"ignored": true}, nil
	}
	// 摘掉 agent 的原因只记在这里：之后终端列表不再给 agentState，用户反馈"agent 不见了"时靠 daemon.log 查
	if st.Status == agent.StatusExited {
		log.Printf("terminal %s: %s %s ends session %s (terminal was on %s)", s.ID, p.Agent, p.Event, st.SessionID, s.Agent().SessionID)
		res := hookEventResult{}
		s.discussionHook(p.Agent, p.Event, p.Payload, false)
		res.AgentState = d.exitAgentFor(s, st, gen, st.SessionID, true)
		d.saveResume(s, false)
		res.Brief = d.sessionBrief(ctx, s, p)
		return res, nil
	}
	res := hookEventResult{}
	var deliverIDs []string
	// 任务提醒由 hook 交给 agent：不用等它空闲往终端里打字，也不会和用户的键入撞上
	if agent.DeliversOn(p.Agent, p.Event, p.Payload) {
		res.Deliver, deliverIDs = d.takeNudge(s.ID)
	}
	continued := res.Deliver != "" && agent.EndsTurn(p.Event)
	// takeNudge 之后在同一 s.mu 临界区内读取最新 OSC、更新本轮 Stop 回复缓存与 Claude/Grok 后台等待瞬态并写入终端状态，
	// 防止 takeNudge 期间刚落盘的 OSC done 被过期的 working 覆盖，也避免旧代际迟到事件污染新会话缓存。
	var prev, next host.AgentState
	var updated bool
	s.mu.Lock()
	if gen == 0 || s.agentGen == gen {
		switch {
		case p.Event == "UserPromptSubmit" || p.Event == "SessionStart" || (p.Event == "Stop" && continued):
			s.clearStopReplyLocked()
			if p.Event == "SessionStart" {
				s.clearSyncHookBuffersLocked()
			}
			if p.Agent == "grok" && p.Event == "UserPromptSubmit" {
				if prompt := extractHookUserPrompt(p.Payload); prompt != "" {
					s.noteGrokPromptLocked(prompt, st.At)
				}
			}
		case p.Event == "Stop" && !continued && len(st.Subagents) == 0:
			if lastMsg, truncated := agent.LastAssistantMessageInfo(p.Payload); lastMsg != "" {
				s.noteStopReplyLocked(lastMsg, truncated, st.At)
			}
		}
		if continued {
			st.Status = agent.StatusWorking // 交了提醒，agent 不停下，接着处理
			st.BackgroundWait = false
		} else {
			st.Status = s.preferOSCLocked(st.Status)
		}
		if (p.Agent == "claude" || p.Agent == "grok") && s.agent == p.Agent {
			curSID := cmp.Or(st.SessionID, s.Agent().SessionID)
			if s.claudeSessionBGWaitSID != "" && curSID != "" && s.claudeSessionBGWaitSID != curSID {
				s.claudeSessionBGWait, s.claudeSessionBGWaitSID = false, ""
			}
			if s.claudeBGTasksSID != "" && curSID != "" && s.claudeBGTasksSID != curSID {
				s.claudeBGTasks, s.claudeBGTasksSID, s.claudeBGTasksAt, s.claudeBGTasksSeen = nil, "", time.Time{}, false
			}
			if hasHookBGTasks {
				s.claudeBGTasks = slices.Clone(hookBGTasks)
				s.claudeBGTasksSID = curSID
				s.claudeBGTasksAt = time.Now()
				s.claudeBGTasksSeen = true
			}
			switch {
			case continued:
				// 已交由本轮续跑，切勿留下待补标记，免得上一轮残余 OSC done 误把续跑态标成后台等待。
				s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
				s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
				if p.Event == "Stop" || ((p.Event == "StopFailure" || p.Event == "StopCancelled") && !st.KeepBackgroundWait) {
					s.claudeSessionBGWait, s.claudeSessionBGWaitSID = hasBGWork, curSID
				}
			case p.Event == "Stop" || p.Event == "StopFailure" || p.Event == "StopCancelled":
				if p.Event == "Stop" || !st.KeepBackgroundWait {
					s.claudeSessionBGWait, s.claudeSessionBGWaitSID = hasBGWork, curSID
				} else if s.claudeSessionBGWait && len(st.Subagents) == 0 {
					// StopFailure/StopCancelled 未附带任务列表时，按当前会话已知的后台任务状态恢复。
					rawBGWait = true
					if st.Status == agent.StatusIdle {
						st.BackgroundWait = true
						st.KeepBackgroundWait = false
					}
				}
				switch {
				case len(st.Subagents) > 0:
					// 同时存在运行中子 agent 与定时/后台任务：子 agent 走完宽限回退时恢复后台等待。
					s.claudeParkedBGWait, s.claudeParkedBGWaitSID = hasBGWork, curSID
					s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
				case st.Status != agent.StatusIdle && rawBGWait:
					// Stop 先于 OSC done/idle 到达时 preferOSC 暂留非 idle（working 或 blocked），记下待补标记交给随后的 OSC done 落盘。
					s.claudePendingBGWait, s.claudePendingBGWaitSID = true, curSID
					s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
				case !st.KeepBackgroundWait:
					s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
					s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
				}
			case p.Event == "SessionStart":
				s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
				s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
				s.claudeSessionBGWait, s.claudeSessionBGWaitSID = false, ""
				s.claudeBGTasks, s.claudeBGTasksSID, s.claudeBGTasksAt, s.claudeBGTasksSeen = nil, "", time.Time{}, false
			case st.Status == agent.StatusWorking || st.Status == agent.StatusWaiting:
				s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
				s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
			}
		}
		prev, next, updated = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
			return keepWorking(st, cur), true
		})
	} else {
		next = s.Agent()
	}
	s.mu.Unlock()
	if continued {
		time.AfterFunc(stopDeliveryGrace, func() { d.checkStopDelivery(s, gen, seq, deliverIDs, rawBGWait) })
	}
	s.discussionHook(p.Agent, p.Event, p.Payload, res.Deliver != "")
	if updated {
		d.afterAgent(s, prev, next)
	}
	res.AgentState = next
	if p.Agent == "codex" && (p.Event == "Stop" || p.Event == "Interrupt") {
		d.discKick()
		if stoppedAt, ok := s.codexTurnStopped(); ok {
			time.AfterFunc(discIdleInterruptGrace, func() {
				d.checkDiscWorkerIdle(s, gen, stoppedAt)
			})
		}
	}
	// 会话 ID 和 agent 退出都从 hook 来；标题、进程检查发现的变化由 agentLoop 记（不在 PTY 读协程里写库）
	d.saveResume(s, false)
	// Claude 只在 UserPromptSubmit 的回应里接受改名：把待交的标题交过去，由 posse hook 写到 stdout
	if p.Agent == "claude" && p.Event == "UserPromptSubmit" {
		res.SessionTitle = s.TakeTitle()
	}
	res.Brief = d.sessionBrief(ctx, s, p)
	return res, nil
}

// codexEndGrace 是 Codex 报 SessionEnd 后等它退出的时间：真退出时前台在这之前就回到了 shell。
var codexEndGrace = 3 * time.Second

// codexSessionEnded 在 Codex 报 SessionEnd 之后复查：进程还在就不是它退出了，不摘。
func (d *Daemon) codexSessionEnded(s *session, sid, curSID string, gen uint64) {
	// 常驻进程开始退出后不动：关机时 Codex 跟着退出，记录要留着下次启动恢复；交接后终端归新进程管
	curAgent, curGen := s.agentIdentity()
	if d.exiting.Load() || !s.Running() || curAgent != "codex" || curGen != gen {
		return
	}
	if curSID != "" {
		if nowSID := s.Agent().SessionID; nowSID != "" && nowSID != curSID {
			return
		}
	}
	if s.agentStillRuns("codex") {
		log.Printf("terminal %s: codex still running after SessionEnd of session %s (terminal is on %s), keeping it", s.ID, sid, s.Agent().SessionID)
		return
	}
	log.Printf("terminal %s: codex SessionEnd ends session %s (terminal was on %s)", s.ID, sid, s.Agent().SessionID)
	// 延迟复查确认进程已经消失，shell 可能已写入自己的 OSC 标题，不再信任当前 OSC 标题。
	d.exitAgentFor(s, host.AgentState{Status: agent.StatusExited, Event: "SessionEnd", SessionID: sid, At: time.Now()}, gen, curSID, false)
	d.saveResume(s, false)
}

type hookEventResult struct {
	host.AgentState
	SessionTitle string `json:"sessionTitle,omitempty"`
	Deliver      string `json:"deliver,omitempty"` // 交给 agent 的任务提醒，posse hook 按各家的格式写到 stdout
	Brief        string `json:"brief,omitempty"`   // 新开的 Claude、Codex 在这个目录里最近几条会话
}

// hookPermission 先照常记下等待状态，再在有飞书或 Posse 手机看着这个会话时挂起等决定。
// 无人监听、桌面有人键入或超时，都返回空 behavior，hook 不干预，交回 TUI 自己弹框。
func (d *Daemon) hookPermission(ctx context.Context, raw json.RawMessage) (any, error) {
	var p hookEventParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	behavior := ""
	s, _ := d.hookSession(p)
	if s == nil {
		return map[string]any{"behavior": behavior}, nil
	}
	if st, ok := agent.MapEvent(p.Agent, p.Event, p.Payload); ok {
		st.At = time.Now()
		st.Status = s.preferOSC(st.Status)
		d.setAgent(s, st)
	}
	if (p.Agent == "claude" && p.Event == "PermissionRequest") || ((p.Agent == "antigravity" || p.Agent == "grok") && p.Event == "PreToolUse") {
		var mobileHold func(context.Context) string
		if d.mobile != nil && p.Agent == "claude" && p.Event == "PermissionRequest" {
			mobileHold = func(mctx context.Context) string {
				return d.mobile.HoldPermission(mctx, s.ID, p.Payload, s.LastInput)
			}
		}
		lastInput := s.LastInput
		if (p.Agent == "antigravity" || p.Agent == "grok") && p.Event == "PreToolUse" {
			// Antigravity / Grok 在 PreToolUse 阻塞时终端尚未弹出审批框，
			// 点击/聚焦/滚轮等窗口事件也会刷新 LastInput，不能据此误判「已在桌面终端处理」。
			lastInput = nil
		}
		behavior = d.perms.Hold(ctx, s.ID, p.Agent, p.Payload, mobileHold, lastInput)
		// 常驻进程退出打断的挂起：让 hook 到新进程上再挂一次
		if behavior == "" && ctx.Err() != nil {
			return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down; retry")
		}
		// 命中自动放行（OwnerBypass / 本轮允许 / 本会话允许）或已裁决 allow/deny 且无其他挂起审批时，
		// 立刻把本次 PermissionRequest/PreToolUse 写入的 StatusWaiting 恢复为 StatusWorking 并清掉旧 Prompt，
		// 避免 Claude 等在命令执行全程误报 LiveWaiting。
		if (behavior == "allow" || behavior == "deny") && !d.perms.HasPending(s.ID) {
			cur := s.Agent()
			if cur.Status == agent.StatusWaiting && (cur.Event == "PermissionRequest" || cur.Event == "PreToolUse") {
				next := cur
				next.Status = agent.StatusWorking
				next.Message = ""
				next.ToolName = ""
				next.ToolInput = ""
				next.Prompt = ""
				next.At = time.Now()
				d.setAgent(s, next)
			}
		}
	}
	return map[string]any{"behavior": behavior}, nil
}

// onPermHoldState 在权限审批真正进入/退出挂起等待时同步终端 AgentState：
// 使 Antigravity 等不自带等待态 hook 的 Agent 在阻塞审批期间也能触发桌面通知、手机远程推送与状态同步；
// waiting=true 返回本次是否实际将状态切入 StatusWaiting，退出挂起时仅在切入方负责恢复，避免误清提问等既有等待态。
func (d *Daemon) onPermHoldState(terminalID string, waiting bool, summary string) bool {
	s := d.liveSession(terminalID)
	if s == nil {
		return false
	}
	cur := s.Agent()
	if waiting {
		if cur.Status == agent.StatusWaiting {
			return false
		}
		next := cur
		next.Status = agent.StatusWaiting
		if summary != "" {
			next.Message = summary
		}
		next.At = time.Now()
		d.setAgent(s, next)
		return true
	}
	if cur.Status == agent.StatusWaiting && !d.perms.HasPending(terminalID) {
		next := cur
		next.Status = agent.StatusWorking
		next.Message = ""
		next.ToolName = ""
		next.ToolInput = ""
		next.Prompt = ""
		next.At = time.Now()
		d.setAgent(s, next)
		return true
	}
	return false
}

// setAgent 记录 agent 状态，并处理与任务相关的后续：空闲时投递未读消息，agent 退出时结束它的任务。
func (d *Daemon) setAgent(s *session, st host.AgentState) {
	_, gen := s.agentIdentity()
	d.setAgentFor(s, st, gen)
}

// setAgentFor 校验实例代际后再记下 agent 状态，防止上一轮 agent 的事件串扰新启动的 agent。
func (d *Daemon) setAgentFor(s *session, st host.AgentState, wantGen uint64) host.AgentState {
	if st.Status == agent.StatusExited {
		return d.exitAgentFor(s, st, wantGen, st.SessionID, true)
	}
	prev, next, ok := s.setAgentIfGen(st, wantGen)
	if !ok {
		return s.Agent()
	}
	d.afterAgent(s, prev, next)
	return next
}

func (d *Daemon) exitAgentFor(s *session, st host.AgentState, wantGen uint64, wantSID string, trustCurTitle bool) host.AgentState {
	prev, next, ok := s.clearAgentWithState(0, wantGen, wantSID, st, trustCurTitle)
	if !ok {
		return s.Agent()
	}
	s.chatQueue.clearAndCleanup()
	d.dropNativeBotSyncByWorker(s.ID)
	s.noteStatus(prev.Status, st.Status)
	if (prev.Status == agent.StatusWaiting) != (st.Status == agent.StatusWaiting) && (s.discWorker.Load() || s.taskWorker) {
		d.perms.BumpListRev()
		d.taskNotify()
	}
	d.schedulePush(s, prev.Status, st.Status)
	d.refreshAwake()
	go d.workerGone(s.ID, "worker agent exited before reporting")
	return next
}

// keepWorking：主线程停下时后台子 agent 还在跑，不算本轮完成（防休眠、terminal wait、界面和手机都按工作中）。
func keepWorking(st, cur host.AgentState) host.AgentState {
	if st.Status == agent.StatusIdle {
		subs := st.Subagents
		if subs == nil && (st.SessionID == "" || st.SessionID == cur.SessionID) {
			subs = cur.Subagents
		}
		if len(subs) > 0 {
			st.Status = agent.StatusWorking
		}
	}
	return st
}

// afterAgent 是非退出状态记下之后的后续：未读、推送、防休眠、投递提醒。
func (d *Daemon) afterAgent(s *session, prev host.AgentState, st host.AgentState) {
	d.afterAgentWithBusy(s, prev, st, true)
}

func (d *Daemon) afterAgentWithBusy(s *session, prev host.AgentState, st host.AgentState, recordBusy bool) {
	if st.SessionID != "" && prev.SessionID != "" && st.SessionID != prev.SessionID {
		s.chatQueue.clearIfSessionChanged(st.SessionID)
	}
	if st.SessionID != "" && (st.SessionID != prev.SessionID || st.TranscriptPath != prev.TranscriptPath) {
		go d.syncMemberNativeSession(s)
		if s.discWorker.Load() {
			d.kickNativeBotSync(s.ID)
		}
	}
	if s.discWorker.Load() && (st.Event == "UserPromptSubmit" || st.Event == "Stop") {
		d.kickNativeBotSync(s.ID)
	}
	if recordBusy && (st.Status == agent.StatusWorking || st.Status == agent.StatusWaiting) {
		s.noteBusy(st.At)
	}
	s.noteStatus(prev.Status, st.Status)
	// 定时任务在回合内以 silent_ok 或主动停止结案后，仅消费紧随的一次 working->idle 清除幽灵未读铃铛，
	// 避免误吞用户后续接手该终端继续人工对话产生的正常未读。
	if st.Status == agent.StatusIdle && prev.Status == agent.StatusWorking && s.consumeSchedSuppressIdle() {
		s.markRead()
	}
	if (prev.Status == agent.StatusWaiting) != (st.Status == agent.StatusWaiting) && (s.discWorker.Load() || s.taskWorker) {
		d.perms.BumpListRev()
		d.taskNotify()
	}
	d.schedulePush(s, prev.Status, st.Status)
	d.refreshAwake()
	if agent.Parked(s.Agent()) {
		go d.deliver(s.ID)
	}
	if st.Status == agent.StatusIdle {
		idleAt := s.noteIdle(st.At)
		if prev.Status == agent.StatusWorking && s.agentName() == "antigravity" {
			go d.antigravityAsk(context.Background(), false)
		}
		go d.deliver(s.ID)
		// 讨论 worker 汇报后停到输入框，下一轮这时才能派
		d.discKick()
		if s.discWorker.Load() {
			d.kickNativeBotSync(s.ID)
		}
		d.maybeScheduleChatQueueDequeue(s)
		// OSC done 若比 Stop/StopFailure/StopCancelled hook 早到，会先推入 idle 并排入旧 idleAt 定时器；
		// 随后回合结束 hook 刷新 lastIdleAt 后需补排一次复核，避免旧定时器因时间戳变化放弃而多等一轮 3s 巡检。
		stopEnded := st.Event == "Stop" || st.Event == "StopFailure" || st.Event == "StopCancelled"
		if ((prev.Status == agent.StatusWorking || prev.Status == agent.StatusWaiting) ||
			(prev.Status == agent.StatusIdle && stopEnded)) &&
			len(st.Subagents) == 0 {
			_, gen := s.agentIdentity()
			time.AfterFunc(discIdleInterruptGrace, func() {
				d.checkDiscWorkerIdle(s, gen, idleAt)
			})
		}
	}
}

// subagentStopped 划掉结束的子 agent。最后一个结束时主线程若停着，Claude 会自己开一轮处理它的结果
// （UserPromptSubmit 带着 task-notification），那一轮的 Stop 才是本轮完成；等 subagentGrace 还没有
// 新的主线程事件（子 agent 被停掉、没有新一轮）就按完成算，免得一直显示工作中。
func (d *Daemon) subagentStopped(s *session, id string) {
	s.mu.Lock()
	for i := range s.claudeBGTasks {
		if s.claudeBGTasks[i].ID == id && s.claudeBGTasks[i].Status == "running" {
			s.claudeBGTasks[i].Status = "completed"
		}
	}
	s.mu.Unlock()
	if !slices.Contains(s.Agent().Subagents, id) {
		return
	}
	st := s.DropSubagent(id)
	if len(st.Subagents) > 0 || st.Status != agent.StatusWorking {
		return
	}
	switch st.Event {
	case "Stop", "StopFailure", "StopCancelled", "title", eventOSCStopped:
	default:
		return
	}
	at := st.At
	time.AfterFunc(subagentGrace, func() {
		var prev, next host.AgentState
		var changed bool
		s.mu.Lock()
		cur := s.Agent()
		if cur.At.Equal(at) && cur.Status == agent.StatusWorking && len(cur.Subagents) == 0 {
			bgWait := s.claudeParkedBGWait && (s.claudeParkedBGWaitSID == "" || cur.SessionID == "" || s.claudeParkedBGWaitSID == cur.SessionID)
			s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
			idle := host.AgentState{Status: agent.StatusIdle, Event: cur.Event, Message: cur.Message, BackgroundWait: bgWait, At: time.Now()}
			prev, next, changed = s.UpdateAgent(func(c host.AgentState) (host.AgentState, bool) {
				if !c.At.Equal(at) || c.Status != agent.StatusWorking || len(c.Subagents) != 0 {
					return c, false
				}
				return keepWorking(idle, c), true
			})
		}
		s.mu.Unlock()
		if changed {
			d.afterAgent(s, prev, next)
		}
	})
}

// subagentGrace 是最后一个后台子 agent 结束后，等 Claude 开新一轮的时间（实测 0.1 秒内就开了）。
var subagentGrace = 20 * time.Second

// checkAgentGone 发现 agent 进程已经不在时按退出处理。
func (d *Daemon) checkAgentGone(s *session) {
	pg, gen, name := s.goneAgent()
	if pg == 0 || !s.Running() {
		return
	}
	st := host.AgentState{Status: agent.StatusExited, Event: "process", At: time.Now()}
	prev, _, ok := s.clearAgentWithState(pg, gen, "", st, false)
	if !ok {
		return
	}
	if prev.Status == agent.StatusWaiting && (s.discWorker.Load() || s.taskWorker) {
		d.perms.BumpListRev()
		d.taskNotify()
	}
	_, args := agent.OfProcess(pg)
	log.Printf("terminal %s: %s gone, process group %d is now %q", s.ID, name, pg, args)
	s.chatQueue.clearAndCleanup()
	d.dropNativeBotSyncByWorker(s.ID)
	s.markRead()
	d.refreshAwake()
	go d.workerGone(s.ID, "worker agent exited before reporting")
}

// agentLoop 定期检查各终端的 agent 还在不在：退出后 shell 不一定改标题，等不到 onTitle。顺便记下恢复用的目录。
func (d *Daemon) agentLoop(ctx context.Context) {
	tick := time.NewTicker(agentTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		d.mu.Lock()
		ss := make([]*session, 0, len(d.terms))
		for _, s := range d.terms {
			ss = append(ss, s)
		}
		d.mu.Unlock()
		for _, s := range ss {
			d.checkAgentGone(s)
			d.syncAntigravity(s)
			d.checkTrustPrompt(s)
			d.checkAntigravityApprovePlanIdle(s)
			d.checkAntigravityStopDelivery(s, 0)
			// 标题和进程检查发现的 agent 变化、shell 里换的目录在这里记下
			d.saveResume(s, false)
		}
	}
}

const agentTick = 2 * time.Second

// workspaceSandboxBackendOverride 仅用于单测注入模拟失效的沙箱后端，生产环境恒为 nil（走 sandbox.Default()）。
var (
	workspaceSandboxBackendMu       sync.RWMutex
	workspaceSandboxBackendOverride sandbox.Backend
)

func currentWorkspaceSandboxBackend() sandbox.Backend {
	workspaceSandboxBackendMu.RLock()
	defer workspaceSandboxBackendMu.RUnlock()
	return workspaceSandboxBackendOverride
}

func envLastValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return strings.TrimSpace(strings.TrimPrefix(env[i], prefix))
		}
	}
	return ""
}

func envHasKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

func shouldWrapWorkspaceProcess(agentName string, env, argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if envLastValue(env, "POSSE_READONLY") == "1" {
		return false
	}
	if !strings.EqualFold(envLastValue(env, "POSSE_SANDBOX"), agent.SandboxWorkspace) {
		return false
	}
	// Codex 使用自身原生 -s workspace-write Seatbelt，不重复包裹外层进程沙箱；
	// 其余引擎（含自定义 command 与 grok/opencode）必须进入 wrapWorkspaceProcess，无法包裹时 fail-closed 拒绝启动。
	return agent.NormalizeName(agentName) != "codex"
}

// wrapWorkspaceProcess 为工作区档（sandbox=workspace）下的 Claude / Antigravity 整进程包裹 OS 级 Seatbelt 写隔离，
// 并将交互 shell 与 Go 编译缓存重定向到终端独占临时目录，避免写 ~/.cache 或 ~/Library/Caches 触发 EPERM 报错。
func (d *Daemon) wrapWorkspaceProcess(ctx context.Context, termID, agentName string, w store.Workspace, dir string, env []string, receipt *parkedResumeReceipt, argv []string) ([]string, string, []string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(userHome) == "" {
		return nil, "", nil, fmt.Errorf("%w: resolve user home directory", sandbox.ErrUnavailable)
	}
	wsDir := strings.TrimSpace(w.Path)
	if wsDir == "" {
		wsDir = strings.TrimSpace(dir)
	}
	var extraWrites []string
	if notes := envLastValue(env, "POSSE_NOTES"); notes != "" && filepath.IsAbs(notes) {
		extraWrites = append(extraWrites, notes)
	}
	if receipt != nil && strings.TrimSpace(receipt.dir) != "" {
		extraWrites = append(extraWrites, receipt.dir)
	}

	cacheDir := filepath.Join(os.TempDir(), "posse-ws-cache", termID)
	tmpSubDir := filepath.Join(cacheDir, "tmp")
	if err := os.MkdirAll(tmpSubDir, 0o700); err != nil {
		return nil, "", nil, fmt.Errorf("create workspace sandbox cache dir: %w", err)
	}

	spec := sandbox.WorkspaceProcessSpec{
		Agent:           agentName,
		Home:            userHome,
		PosseHome:       d.cfg.Home,
		WorkspaceDir:    wsDir,
		ScratchDir:      cacheDir,
		ExtraWriteRoots: extraWrites,
	}
	wrapped, err := sandbox.WrapWorkspaceProcessArgv(ctx, currentWorkspaceSandboxBackend(), spec, argv)
	if err != nil {
		_ = os.RemoveAll(cacheDir)
		return nil, "", nil, err
	}

	wenv := append([]string(nil), env...)
	// 始终将 TMPDIR 指向本终端独占 scratch，避免写宿主机全局 /tmp 或其他会话临时目录
	wenv = append(wenv, "TMPDIR="+tmpSubDir)
	for _, kv := range [][2]string{
		{"XDG_CACHE_HOME", filepath.Join(cacheDir, "xdg")},
		{"ZSH_COMPDUMP", filepath.Join(cacheDir, ".zcompdump")},
		{"STARSHIP_CACHE", filepath.Join(cacheDir, "starship")},
		{"GOCACHE", filepath.Join(cacheDir, "go-build")},
	} {
		if !envHasKey(wenv, kv[0]) {
			wenv = append(wenv, kv[0]+"="+kv[1])
		}
	}
	return wrapped, cacheDir, wenv, nil
}
