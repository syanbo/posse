package daemon

import (
	"bytes"
	"cmp"
	"context"
	"errors"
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

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/host"
	"posse/internal/procmem"
	"posse/internal/rpc"
	"posse/internal/store"
)

// 重启电脑或常驻进程之后恢复终端：上一个进程托管的终端在库里记成 lost，界面、手机照常列出（Lost），
// 第一次接入或操作时按记下的 agent、会话和目录重新拉起，ID、名字、标签顺序不变。设置里打开
// "重启后恢复全部终端"（agent.RestoreAll）时常驻进程一启动就全部拉起。

// resumeRec 是恢复一个终端要用的信息，存在 terminals 的 agent、session_id、model、effort、fast、cwd、label、session_title。
// sessionTitle 是显式会话标题（优先级高于任务标题），label 是退出前或终端的兜底标题，重启后还没恢复时照它们显示。
type resumeRec struct {
	agent, sid, model, effort, cwd, label, sessionTitle string
	fast                                                int8 // 0=nil, 1=false, 2=true
}

func fastToState(b *bool) int8 {
	if b == nil {
		return 0
	}
	if *b {
		return 2
	}
	return 1
}

func fastFromState(v int8) *bool {
	switch v {
	case 1:
		f := false
		return &f
	case 2:
		t := true
		return &t
	default:
		return nil
	}
}

func cloneBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// setReportedModel 经 statusLine 更新当前活跃会话的真实模型与思考深度；
// 仅在终端当前 agent 与会话 ID 一致时更新，防止跨进程或切会话串味。
func (s *session) setReportedModel(agentName, sessionID, model, effort string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agent != agentName {
		return false
	}
	if sessionID != "" {
		if cur := s.Agent().SessionID; cur != "" && cur != sessionID {
			return false
		}
	}
	if s.model == model && s.effort == effort && s.modelReported {
		return false
	}
	s.model, s.effort, s.modelReported = model, effort, true
	return true
}

// resumeSettle 是 agent 退出后等多久才把它从记录上摘掉：关机时 agent 和常驻进程差不多同时收到
// SIGTERM，agent 先退出的话不能把要续接的会话清掉，等这一会儿常驻进程已经在退出了（exiting）。
var resumeSettle = 5 * time.Second

// saveResume 记下 s 现在的 agent、会话和前台程序所在的目录，和库里的不同才写。
// settled 为真是 resumeSettle 之后的复查，这时 agent 不在了才摘。
func (d *Daemon) saveResume(s *session, settled bool) {
	_ = d.saveResumeFor(s, settled, 0)
}

func (d *Daemon) saveResumeErr(s *session, settled bool) error {
	return d.saveResumeFor(s, settled, 0)
}

func (d *Daemon) saveResumeSettled(s *session, timerGen uint64) {
	_ = d.saveResumeFor(s, true, timerGen)
}

func (d *Daemon) saveResumeFor(s *session, settled bool, timerGen uint64) error {
	s.resumeMu.Lock()
	defer s.resumeMu.Unlock()
	for attempt := 0; attempt < 4; attempt++ {
		if d.exiting.Load() || !s.Running() {
			if timerGen != 0 {
				s.mu.Lock()
				if s.settleGen == timerGen {
					s.settleGen = 0
				}
				s.mu.Unlock()
			}
			return nil
		}
		// 在同一 session.mu 临界区内采集 agent、代际、会话态与标题（session.mu → Terminal.mu），
		// 避免把旧 agent 的会话 ID 或标题拼到刚启动的新 agent 上。
		s.mu.Lock()
		gen := s.agentGen
		if timerGen != 0 {
			if s.settleGen == timerGen {
				s.settleGen = 0
			}
			if gen != timerGen {
				s.mu.Unlock()
				return nil
			}
		}
		agentName := s.agent
		curModel, curEffort, curFast := s.model, s.effort, fastToState(s.fast)
		confirmed := s.confirmedAgentTitleLocked()
		exitedSession, exitedTitle := s.exitedSessionTitle, s.exitedTitle
		st := s.Agent()
		curTitle := s.Title()
		s.mu.Unlock()

		pid := s.Foreground()
		if pid <= 0 {
			pid = s.Pid()
		}
		cwd := procmem.Cwd(pid)

		s.mu.Lock()
		if s.agentGen != gen {
			// 探测前台目录期间 agent 已切换，重试重新采集同一代际的快照。
			if timerGen != 0 {
				if s.settleGen == timerGen {
					s.settleGen = 0
				}
				s.mu.Unlock()
				return nil
			}
			s.mu.Unlock()
			continue
		}
		rec := resumeRec{agent: agentName, cwd: cwd}
		if rec.agent != "" {
			rec.sid, rec.sessionTitle = st.SessionID, st.Title
			rec.model, rec.effort, rec.fast = curModel, curEffort, curFast
			if confirmed != "" && confirmed != rec.agent {
				rec.label = confirmed
			}
			s.settleGen = 0
		} else {
			rec.sessionTitle = exitedSession
			if exitedTitle != "" {
				rec.label = exitedTitle
			} else {
				rec.label = agent.BareTitle(curTitle)
			}
		}
		if rec.cwd == "" {
			rec.cwd = s.saved.cwd
		}
		sameInstance := s.savedGen == gen && rec.agent == s.saved.agent && (rec.sid == "" || s.saved.sid == "" || rec.sid == s.saved.sid)
		if sameInstance {
			if rec.sessionTitle == "" {
				rec.sessionTitle = s.saved.sessionTitle
			}
			if rec.label == "" {
				// 刚恢复、agent 还没设标题时先沿用同一实例之前的名字
				rec.label = s.saved.label
			}
			if rec.sid == "" {
				// 会话 ID 要等第一个 hook 才有，中间被标题、进程检查重置成空时不丢掉同一实例已经记下的
				rec.sid = s.saved.sid
			}
			if rec.model == "" && rec.effort == "" && rec.fast == 0 {
				rec.model, rec.effort, rec.fast = s.saved.model, s.saved.effort, s.saved.fast
			}
		}
		if s.savedSet && rec == s.saved && s.savedGen == gen {
			if settled && timerGen == 0 && s.settleGen == gen {
				s.settleGen = 0
			}
			s.mu.Unlock()
			return nil
		}
		if rec.agent == "" && s.saved.agent != "" {
			// 已固定的会话在 agent 退出回 shell 后保留上次的 agent/session 快照，关闭标签后仍可恢复原会话。
			if s.pinned {
				if settled && s.settleGen == gen {
					s.settleGen = 0
				}
				s.mu.Unlock()
				return nil
			}
			if !settled {
				if s.settleGen != gen {
					s.settleGen = gen
					time.AfterFunc(resumeSettle, func() { d.saveResumeSettled(s, gen) })
				}
				s.mu.Unlock()
				return nil
			}
		}
		if settled && s.settleGen == gen {
			s.settleGen = 0
		}
		s.mu.Unlock()

		// 按运行代次与 running 状态条件更新，防止旧进程挂起后的迟到写库覆写已恢复的新一代会话元数据。
		ok, err := d.store.SetTerminalResumeModelGen(s.ID, s.runGen, rec.agent, rec.sid, rec.cwd, rec.label, rec.sessionTitle, rec.model, rec.effort, fastFromState(rec.fast))
		if err != nil {
			log.Printf("terminal %s: record resume: %v", s.ID, err)
			return err
		}
		if !ok {
			return nil
		}
		s.mu.Lock()
		// s.saved 反映数据库里当前实际落盘的值；写库期间若发生代际切换，继续补写最新一代。
		s.saved, s.savedGen, s.savedSet = rec, gen, true
		changed := s.agentGen != gen
		s.mu.Unlock()
		if !changed || timerGen != 0 {
			return nil
		}
	}
	return nil
}

// lostFallback 取出恢复记录里的兜底标题（不包含显式会话标题，旧版记录只有 label 时照旧回退）。
func lostFallback(t store.Terminal) string {
	if t.FallbackTitle != "" {
		return t.FallbackTitle
	}
	if t.SessionTitle == "" {
		return t.Label
	}
	return ""
}

// lostOnlyInContext 只返回重启待恢复的终端（不含用户主动关闭的固定休眠项）。
// lost 仅在常驻进程启动时生成、运行中只减不增，查到一次空之后用 noLost 缓存避免重复查库。
func (d *Daemon) lostOnlyInContext(ctx context.Context, workspaceID string) ([]store.Terminal, error) {
	if d.noLost.Load() {
		return nil, nil
	}
	ts, err := d.store.LostTerminalsContext(ctx, workspaceID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		log.Printf("lost terminals: %v", err)
		return nil, nil
	}
	if len(ts) == 0 && workspaceID == "" {
		d.noLost.Store(true)
	}
	return ts, nil
}

// parkedIn 返回已固定休眠的终端，用 parkedGen 防止空查询覆盖并发新写入的休眠记录。
func (d *Daemon) parkedIn(workspaceID string) []store.Terminal {
	ts, _ := d.parkedInContext(context.Background(), workspaceID)
	return ts
}

func (d *Daemon) parkedInContext(ctx context.Context, workspaceID string) ([]store.Terminal, error) {
	d.parkedMu.Lock()
	if d.noParked {
		d.parkedMu.Unlock()
		return nil, nil
	}
	gen := d.parkedGen
	d.parkedMu.Unlock()
	ts, err := d.store.ParkedTerminalsContext(ctx, workspaceID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		log.Printf("parked terminals: %v", err)
		return nil, nil
	}
	if len(ts) == 0 && workspaceID == "" {
		d.parkedMu.Lock()
		if d.parkedGen == gen {
			d.noParked = true
		}
		d.parkedMu.Unlock()
	}
	return ts, nil
}

// lostIn 是工作区里还没恢复（lost）和已固定休眠（parked）的终端，workspaceID 为空时是全部。
func (d *Daemon) lostIn(workspaceID string) []store.Terminal {
	ts, _ := d.lostInContext(context.Background(), workspaceID)
	return ts
}

func (d *Daemon) lostInContext(ctx context.Context, workspaceID string) ([]store.Terminal, error) {
	lost, err := d.lostOnlyInContext(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	parked, err := d.parkedInContext(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if len(parked) == 0 {
		return lost, nil
	}
	if len(lost) == 0 {
		return parked, nil
	}
	out := make([]store.Terminal, 0, len(lost)+len(parked))
	out = append(out, lost...)
	out = append(out, parked...)
	slices.SortStableFunc(out, func(a, b store.Terminal) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

// lostByWorkspace 按工作区分组还没恢复或已固定休眠的终端。
func (d *Daemon) lostByWorkspace() map[string][]store.Terminal {
	m, _ := d.lostByWorkspaceContext(context.Background())
	return m
}

func (d *Daemon) lostByWorkspaceContext(ctx context.Context) (map[string][]store.Terminal, error) {
	ts, err := d.lostInContext(ctx, "")
	if err != nil || len(ts) == 0 {
		return nil, err
	}
	out := map[string][]store.Terminal{}
	for _, t := range ts {
		out[t.WorkspaceID] = append(out[t.WorkspaceID], t)
	}
	return out, nil
}

// terminalInfos 把托管着的和还没恢复/休眠的终端合成一个列表，按 ID 去重并按创建时间排序。
func (d *Daemon) terminalInfos(sessions []*session, lost []store.Terminal) []terminalInfo {
	return d.terminalInfosWithMeta(context.Background(), sessions, lost, d.discussionTerminals(), nil)
}

func (d *Daemon) terminalInfosWithMeta(ctx context.Context, sessions []*session, lost []store.Terminal, discTerms map[string]store.DiscussionTerminalMeta, busy *busyWorkerSnapshot) []terminalInfo {
	if busy == nil {
		busy = &busyWorkerSnapshot{}
	}
	out := make([]terminalInfo, 0, len(sessions)+len(lost))
	seen := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		seen[s.ID] = true
		out = append(out, d.terminalInfoWithMetaBusy(ctx, s, discTerms[s.ID], busy))
	}
	if len(lost) == 0 {
		return out
	}
	for _, t := range lost {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		out = append(out, d.lostInfoWithMeta(t, discTerms[t.ID]))
	}
	slices.SortStableFunc(out, func(a, b terminalInfo) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

func (d *Daemon) lostInfo(t store.Terminal) terminalInfo {
	return d.lostInfoWithMeta(t, d.discussionTerminalMeta(t.ID))
}

func (d *Daemon) lostInfoWithMeta(t store.Terminal, meta store.DiscussionTerminalMeta) terminalInfo {
	return terminalInfo{ID: t.ID, WorkspaceID: t.WorkspaceID, Title: lostFallback(t), SessionTitle: t.SessionTitle, Name: t.Title, Command: t.Command, Dir: t.Cwd,
		Agent: t.Agent, BotID: t.BotID, SessionID: t.SessionID, CreatedAt: t.CreatedAt, Lost: t.State == "lost", Pinned: t.Pinned, Parked: t.State == "parked", RunGen: t.RunGen,
		Lark: meta.LarkActive, DiscussionID: meta.DiscussionID, DiscussionTitle: meta.DiscussionTitle, MemberName: meta.MemberName}
}

// destroyTerminal 彻底结束内部 worker 终端（不转为休眠，若已在库中休眠或待恢复也一并清理）。
func (d *Daemon) destroyTerminal(id string, grace time.Duration) bool {
	if id == "" {
		return false
	}
	// 销毁终端前先唤醒并清理该终端挂起的工具权限审批与会话同类放行缓存，避免残留审批卡或等待 2s 宽限期断连。
	d.perms.CancelTerminal(id)
	unlock := d.lockTerminal(id)
	defer unlock()
	if s := d.liveSession(id); s != nil {
		_, err := d.closeSessionLocked(s, grace, false, true)
		return err == nil
	}
	t, err := d.store.DormantTerminal(id)
	if err != nil {
		return false
	}
	if err := d.store.DeleteTerminal(id); err != nil {
		log.Printf("terminal %s: delete: %v", id, err)
		return false
	}
	d.dropChatFolder(id, cmp.Or(t.Dir, t.Cwd))
	return true
}

// closeTerminalLockedOp 在单终端生命周期锁内关闭或固定休眠终端。
// 普通关闭（forcePin=false）对已处于 parked 的终端保持幂等，不删除记录也不清聊天目录；
// 只有显式取消固定（terminal.pin pinned=false）才会移除 parked 记录。
func (d *Daemon) closeTerminalLockedOp(id string, grace time.Duration, forcePin bool) (exitCode *int, found, parked bool, err error) {
	unlock := d.lockTerminal(id)
	defer unlock()
	if s := d.liveSession(id); s != nil {
		// 非休眠关闭运行中的定时任务 worker 终端时，先按用户主动停止结算任务，
		// 避免 s.Close 同步触发 workerGone 误发失败告警并误归档更早未读。
		willPark := !d.exiting.Load() && (forcePin || s.isPinned()) && (s.agentName() != "" || s.savedAgent() != "")
		if !d.exiting.Load() && !willPark {
			d.perms.CancelTerminal(s.ID)
			d.stopRunningScheduleTasksForWorker(s.ID)
			d.stopRunningOriginTasksForWorker(s.ID)
		}
		parked, err = d.closeSessionLocked(s, grace, forcePin, false)
		if err != nil {
			return nil, false, false, err
		}
		code := s.ExitCode()
		return &code, true, parked, nil
	}
	t, err := d.store.DormantTerminal(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	if t.State == "parked" {
		return nil, true, true, nil
	}
	if t.State == "lost" {
		if forcePin && t.Agent == "" {
			return nil, false, false, rpc.Errorf(rpc.CodeBadRequest, "only agent sessions can be pinned")
		}
		if (t.Pinned || forcePin) && t.Agent != "" {
			ok, err := d.store.ParkLostTerminal(t.ID)
			if err != nil {
				return nil, false, false, err
			}
			if !ok {
				return nil, false, false, rpc.Errorf(rpc.CodeConflict, "terminal state changed; refresh and try again")
			}
			d.markParkedChanged()
			return nil, true, true, nil
		}
	}
	if err := d.store.DeleteTerminal(id); err != nil {
		return nil, false, false, err
	}
	d.dropChatFolder(id, cmp.Or(t.Dir, t.Cwd))
	return nil, true, false, nil
}

// restoreTerminal 只拉起上一个常驻进程留下的 lost 终端（不唤醒用户主动关闭的 parked 休眠项）。
// agent 有会话的续接，没有会话的新开一个，关掉了的 agent 和普通终端在记下的目录开 shell。
func (d *Daemon) restoreTerminal(id string, cols, rows int) (*session, error) {
	unlock := d.lockTerminal(id)
	defer unlock()
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	if s := d.liveSession(id); s != nil {
		return s, nil
	}
	t, err := d.store.LostTerminal(id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
	} else if err != nil {
		return nil, err
	}
	w, err := d.store.Workspace(t.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(t.Cwd); t.Cwd == "" || err != nil || !fi.IsDir() {
		t.Cwd = w.Path
	}
	launchModel, extraEnv := d.restoreLaunchOptions(t, w)
	name, argv, st := d.restoreCommandWithModel(&t, launchModel)
	if name == "" {
		// 退回普通 shell 时解除讨论 worker 绑定，防止后续群聊把任务派给普通 shell。
		d.unbindRestoredWorker(t.ID)
	}
	s, err := d.launchTerminal(w, argv, name, cols, rows, t, extraEnv...)
	if err != nil {
		return nil, err
	}
	applyRestoredAgentState(s, name, st)
	log.Printf("terminal %s: restored (agent %q, session %q)", id, name, t.SessionID)
	return s, nil
}

func (d *Daemon) withTerminalRestoreLock(ctx context.Context, id string, fn func() (*session, error)) (*session, error) {
	if id == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal id required")
	}
	return withWorkspaceOp(d, ctx, func(context.Context) (*session, error) {
		unlock := d.lockTerminal(id)
		defer unlock()
		d.restoreMu.Lock()
		defer d.restoreMu.Unlock()
		return fn()
	})
}

func fallbackDir(cwd, fallback string) string {
	if fi, err := os.Stat(cwd); cwd == "" || err != nil || !fi.IsDir() {
		return fallback
	}
	return cwd
}

// resumeParkedTerminal 显式唤醒一个已固定休眠（parked）的 Agent 会话；若 Agent 不可用则报错并完整保留休眠记录，绝不退回普通 Shell。
func (d *Daemon) resumeParkedTerminal(ctx context.Context, id string, cols, rows int) (*session, error) {
	return d.withTerminalRestoreLock(ctx, id, func() (*session, error) {
		if s := d.liveSession(id); s != nil && s.Running() {
			return s, nil
		}
		t, err := d.store.ParkedTerminal(id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
		} else if err != nil {
			return nil, err
		}
		if t.Agent != "" && t.SessionID != "" {
			if existing := d.runningAgentSession(t.Agent, t.SessionID); existing != nil && existing.ID != id {
				return nil, rpc.Errorf(rpc.CodeConflict, "session is already open in another terminal")
			}
		}
		w, err := d.store.Workspace(t.WorkspaceID)
		if err != nil {
			return nil, err
		}
		t.Cwd = fallbackDir(t.Cwd, w.Path)
		launchModel, extraEnv := d.restoreLaunchOptions(t, w)
		name, launchArgv, storeArgv, st, err := d.resumeParkedCommandWithModel(&t, launchModel)
		if err != nil {
			return nil, err
		}
		tmpDir, err := os.MkdirTemp("", "posse-resume-*")
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session: %v", err)
		}
		defer os.RemoveAll(tmpDir)
		readyPath := filepath.Join(tmpDir, "ready")
		if err := syscall.Mkfifo(readyPath, 0o600); err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session: %v", err)
		}
		// O_RDWR 打开 FIFO 避免无读者时阻塞，等候选会话挂入 pending 后写 "go\n" 放行 Shell 执行 Agent。
		readyFile, err := os.OpenFile(readyPath, os.O_RDWR, 0)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session: %v", err)
		}
		defer readyFile.Close()
		receipt := &parkedResumeReceipt{
			dir:       tmpDir,
			readyPath: readyPath,
			readyFile: readyFile,
			startPath: filepath.Join(tmpDir, "start"),
			exitPath:  filepath.Join(tmpDir, "exit"),
			token:     store.NewID("r_"),
			restored:  st,
		}
		s, err := d.launchParkedTerminal(ctx, w, launchArgv, storeArgv, name, cols, rows, t, receipt, extraEnv...)
		if err != nil {
			return nil, err
		}
		log.Printf("terminal %s: resumed pinned session (agent %q, session %q)", id, name, t.SessionID)
		return s, nil
	})
}

type parkedResumeReceipt struct {
	dir       string
	readyPath string
	readyFile *os.File
	startPath string
	exitPath  string
	token     string
	restored  *host.AgentState
}

type pendingResume struct {
	session     *session
	token       string
	startPath   string
	execPIDVal  atomic.Int64
	hookOnce    sync.Once
	hookArrived chan struct{}
}

func (p *pendingResume) markHookArrived() {
	p.hookOnce.Do(func() { close(p.hookArrived) })
}

// execPID 返回新 PTY Shell 写入 exec:<pid> 后的执行 Shell PID；未进入 CLI 执行阶段时返回 (0, false)。
func (p *pendingResume) execPID() (int, bool) {
	if pid := p.execPIDVal.Load(); pid > 0 {
		return int(pid), true
	}
	v, ok := readResumeReceipt(p.startPath)
	if !ok {
		return 0, false
	}
	pidStr, ok := strings.CutPrefix(v, "exec:")
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		return 0, false
	}
	p.execPIDVal.Store(int64(pid))
	return pid, true
}

func isStartupHookEvent(agentName, event string) bool {
	switch event {
	case "SessionStart", "sessionStart":
		return true
	}
	return false
}

func (p *pendingResume) matchesHook(params hookEventParams) bool {
	// 候选恢复阶段只接受目标 Agent 的合法启动事件，且必须精确匹配本次尝试的令牌与运行代次，
	// 绝不放行缺少身份字段的旧协议 hook 或 Stop/SessionEnd 等非启动事件。
	if !isStartupHookEvent(params.Agent, params.Event) {
		return false
	}
	if cur := p.session.agentName(); cur != "" && params.Agent != "" && params.Agent != cur {
		return false
	}
	if p.token == "" || params.ResumeToken != p.token {
		return false
	}
	if params.RunGen != p.session.runGen {
		return false
	}
	// 新 PTY 尚未进入目标 CLI 执行阶段前，任何到达的 hook 都只可能是上一代残留，绝不能路由或确认本次恢复。
	execPID, started := p.execPID()
	if !started {
		return false
	}
	if params.ParentPID > 0 {
		root := p.session.Pid()
		if !isDescendantOrSamePID(root, params.ParentPID) && !isDescendantOrSamePID(execPID, params.ParentPID) {
			return false
		}
	}
	return true
}

func isDescendantOrSamePID(rootPID, targetPID int) bool {
	if rootPID <= 0 || targetPID <= 0 {
		return false
	}
	if rootPID == targetPID {
		return true
	}
	// 优先沿内核父进程链向上回溯（O(树深)），不受同级子进程数量上限影响
	cur := targetPID
	walked := false
	seenParent := map[int]bool{targetPID: true}
	for hops := 0; hops < 64; hops++ {
		ppid := procmem.Parent(cur)
		if ppid <= 0 {
			break
		}
		walked = true
		if ppid == rootPID {
			return true
		}
		if ppid <= 1 || seenParent[ppid] {
			break
		}
		seenParent[ppid] = true
		cur = ppid
	}
	// 后台子壳退出后孤儿进程会被过继给 PID 1，此时父链中断但 POSIX 会话 ID 仍等于 PTY 会话首进程 rootPID。
	if sid := procmem.SessionID(targetPID); sid > 0 && sid == rootPID {
		return true
	}
	if walked {
		return false
	}
	// 非 darwin/linux 或取不到父 PID 时的回退 BFS
	seen := map[int]bool{rootPID: true}
	queue := procmem.Children(rootPID)
	for len(queue) > 0 && len(seen) < 256 {
		pid := queue[0]
		queue = queue[1:]
		if pid == targetPID {
			return true
		}
		if seen[pid] {
			continue
		}
		seen[pid] = true
		queue = append(queue, procmem.Children(pid)...)
	}
	return false
}

// isWrapperExe 识别常见的 Shell 与脚本包装器解释器：它们仍在运行包装逻辑时，不能视作目标 CLI 已成功启动。
func isWrapperExe(exe string) bool {
	base := strings.ToLower(filepath.Base(exe))
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "csh", "tcsh", "env",
		"perl", "python", "ruby", "awk", "gawk", "mawk", "nawk", "osascript":
		return true
	}
	return strings.HasPrefix(base, "perl") || strings.HasPrefix(base, "python") || strings.HasPrefix(base, "ruby")
}

// hasConfirmedExecChild 检查本次恢复的执行 PID 本身及其后代进程树中是否已出现本身非脚本包装器的目标 Agent 进程，
// 既支持 POSIX Shell 函数直接 exec 原地替换启动 Shell，又避免把 sleep 等辅助进程误判为目标 CLI 已启动。
func hasConfirmedExecChild(execShellPID int, agentName string) bool {
	if execShellPID <= 0 || agentName == "" {
		return false
	}
	seen := map[int]bool{}
	queue := []int{execShellPID}
	for len(queue) > 0 && len(seen) < 32 {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		exe, _ := procmem.ExeArgs(pid)
		if exe != "" && !isWrapperExe(exe) {
			if name, _ := agent.OfProcess(pid); name == agentName {
				return true
			}
		}
		queue = append(queue, procmem.Children(pid)...)
	}
	return false
}

// resumeExecSettle 是确认子进程已实际切换出脚本包装器后的短暂稳定窗口；
// 若始终未收到启动确认且超过等待上限，一律按失败处理并保留原休眠记录，绝不超时误提交。
var resumeExecSettle = 100 * time.Millisecond

func applyRestoredAgentState(s *session, name string, st *host.AgentState) {
	if st == nil {
		return
	}
	s.mu.Lock()
	if s.agent == name && s.agentGen == 1 {
		cur := s.Agent()
		if cur.Status == "" && cur.SessionID == "" && cur.Title == "" && cur.Event == "" {
			s.SetAgent(*st)
		} else if st.Title != "" && cur.Title == "" && (cur.SessionID == "" || cur.SessionID == st.SessionID) {
			s.SetTitle(st.Title, st.SessionID, false)
		}
	}
	s.mu.Unlock()
}

// wrapParkedResumeScript 在真实恢复 PTY 的登录 Shell 中完成三步闭环：
// 1. 剥离 $POSSE_HOME/bin 后校验目标 CLI 存在性（找不到写 missing 并 exit 127）；
// 2. 通过 FIFO 等待常驻进程登记本代次候选会话，避免启动 hook 早于会话登记返回 not_found；
// 3. 写出 exec:<pid> 标记并直接运行目标 CLI，若实际执行失败（126/127，含解释器缺失/无权限/坏二进制）写 exit:<rc> 并退出，不退回交互式 Shell。
func wrapParkedResumeScript(agentName, shimDir, banner, agentCmd, fallback string) string {
	cmd := agent.Command[agentName]
	if cmd == "" {
		cmd = agentName
	}
	check := `if PATH="$__posse_p" command -v ` + agent.Quote(cmd) + ` >/dev/null 2>&1; then __posse_ok=1; fi`
	return `__posse_shim=` + agent.Quote(shimDir) + `; __posse_rest="$PATH:"; __posse_p=""; __posse_ok=0; ` +
		`while [ -n "$__posse_rest" ]; do __posse_d="${__posse_rest%%:*}"; __posse_rest="${__posse_rest#*:}"; ` +
		`if [ -n "$__posse_d" ] && [ "$__posse_d" != "$__posse_shim" ]; then __posse_p="${__posse_p:+$__posse_p:}$__posse_d"; fi; done; ` +
		check + `; ` +
		`if [ "$__posse_ok" != 1 ]; then printf 'missing\n' > "$POSSE_RESUME_EXIT"; exit 127; fi; ` +
		`IFS= read -r __posse_go < "$POSSE_RESUME_READY" || exit 125; ` +
		`if [ "$__posse_go" != "go" ]; then exit 125; fi; ` +
		`__posse_dir="$POSSE_RESUME_DIR"; __posse_start="$POSSE_RESUME_START"; __posse_exit="$POSSE_RESUME_EXIT"; ` +
		`unset POSSE_RESUME_DIR POSSE_RESUME_READY POSSE_RESUME_START POSSE_RESUME_EXIT __posse_shim __posse_rest __posse_d __posse_p __posse_ok __posse_go; ` +
		banner + `; ` +
		`printf 'exec:%d\n' "$$" > "$__posse_start"; ` +
		agentCmd + `; ` +
		`__posse_rc=$?; ` +
		`if [ -d "$__posse_dir" ]; then ` +
		`{ printf 'exit:%d\n' "$__posse_rc" > "$__posse_exit"; } 2>/dev/null || true; ` +
		`if [ "$__posse_rc" -eq 126 ] || [ "$__posse_rc" -eq 127 ]; then exit "$__posse_rc"; fi; ` +
		`fi; ` +
		`unset __posse_dir __posse_start __posse_exit __posse_rc; ` +
		fallback
}

func readResumeReceipt(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil || !bytes.HasSuffix(b, []byte("\n")) {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func waitResumeReceipt(ctx context.Context, daemonExiting <-chan struct{}, pending *pendingResume, exitPath string, exited <-chan struct{}, agentName string) error {
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	missingErr := func() error {
		return rpc.Errorf(rpc.CodeBadRequest, "%s is not installed", agentName)
	}
	execErr := func() error {
		return rpc.Errorf(rpc.CodeBadRequest, "cannot resume pinned session")
	}
	shuttingDownErr := func() error {
		return rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down; retry")
	}
	var confirmedAt time.Time
	var everConfirmed bool
	checkExit := func() (done bool, err error) {
		v, ok := readResumeReceipt(exitPath)
		if !ok {
			return false, nil
		}
		if v == "missing" {
			return true, missingErr()
		}
		if codeStr, ok := strings.CutPrefix(v, "exit:"); ok {
			if codeStr == "126" || codeStr == "127" {
				return true, execErr()
			}
			if codeStr != "0" && !everConfirmed {
				return true, execErr()
			}
			return true, nil
		}
		return true, execErr()
	}
	for {
		select {
		case <-daemonExiting:
			return shuttingDownErr()
		default:
		}
		if done, err := checkExit(); done {
			return err
		}
		select {
		case <-pending.hookArrived:
			return nil
		default:
		}
		if execPID, ok := pending.execPID(); ok {
			if hasConfirmedExecChild(execPID, agentName) {
				everConfirmed = true
				if confirmedAt.IsZero() {
					confirmedAt = time.Now()
				}
				if time.Since(confirmedAt) >= resumeExecSettle {
					return nil
				}
			} else {
				confirmedAt = time.Time{}
			}
		}
		select {
		case <-daemonExiting:
			return shuttingDownErr()
		case <-pending.hookArrived:
			return nil
		case <-exited:
			if done, err := checkExit(); done {
				return err
			}
			select {
			case <-pending.hookArrived:
				return nil
			default:
			}
			return execErr()
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session")
		case <-tick.C:
		}
	}
}

// resumeParkedCommandWithModel 为固定休眠项构造带启动回执校验的 Agent 续接命令与入库命令；
// 无法构造时直接返回错误，不修改记录也不退回普通 Shell。
func (d *Daemon) resumeParkedCommandWithModel(t *store.Terminal, m agent.Model) (string, []string, []string, *host.AgentState, error) {
	name := agent.NormalizeName(t.Agent)
	if name == "" {
		return "", nil, nil, nil, rpc.Errorf(rpc.CodeBadRequest, "only agent sessions can be pinned")
	}
	if err := d.checkEnabled(name); err != nil {
		return "", nil, nil, nil, err
	}
	var l agent.Launch
	var err error
	if t.SessionID != "" {
		l, err = d.launcher.ResumeWithModel(name, t.SessionID, t.Cwd, m)
	} else {
		l, err = d.launcher.Launch(name, m, "")
	}
	if err != nil {
		return "", nil, nil, nil, rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session: %v", err)
	}
	if len(l.Argv) == 0 || l.Command == "" {
		return "", nil, nil, nil, rpc.Errorf(rpc.CodeInternal, "cannot resume pinned session")
	}
	resumed := t.SessionID != ""
	sid := t.SessionID
	if sid == "" {
		sid = l.SessionID
	}
	t.SessionID = sid
	t.Model, t.Effort, t.Fast = m.Name, m.Effort, cloneBoolPtr(m.Fast)
	banner := restoreBanner()
	storeArgv := agent.ShellArgv(banner + "; " + l.Command)
	launchArgv := agent.ShellCommand(wrapParkedResumeScript(name, agent.ShimDir(d.cfg.Home), banner, l.Command, agent.ShellFallback()))
	st := &host.AgentState{Status: agent.StatusStarting, SessionID: sid, At: time.Now()}
	if name == "codex" || name == "antigravity" {
		st.Status = ""
	}
	if resumed {
		st.Title = t.SessionTitle
	} else {
		t.Label, t.FallbackTitle, t.SessionTitle = "", "", ""
	}
	return name, launchArgv, storeArgv, st, nil
}

// restoreBanner 在恢复的终端最前面打一行，说明之前的输出没有了。常驻进程没有界面语言，按用户选的语言写
// （errtext.SystemLang）；译文里不能有单引号和 %，它们会进 printf 的格式串。
func restoreBanner() string {
	return `printf '\033[2m` + errtext.MessageIn(errtext.SystemLang(), srcRestored) + `\033[0m\n'`
}

const srcRestored = "— Posse restored the previous terminal —"

func restartBanner() string {
	return `printf '\033[2m` + errtext.MessageIn(errtext.SystemLang(), srcRestarted) + `\033[0m\n'`
}

const srcRestarted = "— Posse restarted the session —"

// restartTerminal 原地快速重启终端：先保存当前会话状态并构造重启命令，再关闭旧进程树释放内存并以原 ID 重新拉起。
// 保留标签 ID、位置、自定义名称、固定状态和原始目录；已固定休眠（parked）的终端拒绝重启并提示直接打开。
func (d *Daemon) restartTerminal(ctx context.Context, id string, cols, rows int, grace time.Duration) (*session, error) {
	return d.restartTerminalWithPermission(ctx, id, cols, rows, grace, "")
}

func (d *Daemon) restartTerminalWithPermission(ctx context.Context, id string, cols, rows int, grace time.Duration, permOverride string) (*session, error) {
	return d.restartTerminalWithOptions(ctx, id, cols, rows, grace, permOverride, false)
}

func (d *Daemon) restartTerminalWithOptions(ctx context.Context, id string, cols, rows int, grace time.Duration, permOverride string, detach bool) (*session, error) {
	return d.withTerminalRestoreLock(ctx, id, func() (*session, error) {
		if s := d.liveSession(id); s != nil {
			if d.exiting.Load() {
				return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down; retry")
			}
			if d.handoff.active() {
				return nil, rpc.Errorf(rpc.CodeConflict, "daemon is handing off to a new version, try again")
			}
			if detach {
				if permOverride != agent.PermissionAsk {
					return nil, rpc.Errorf(rpc.CodeBadRequest, "detaching a read-only terminal must switch to %q first", agent.PermissionAsk)
				}
				if ok, why := d.terminalCanDetachToWritable(s); !ok {
					if why == "schedule_active" || why == "task_active" {
						return nil, rpc.Errorf(rpc.CodeBusy, "wait for the active %s to finish before switching to writable", strings.TrimSuffix(why, "_active"))
					}
					return nil, rpc.Errorf(rpc.CodePermissionDenied, "terminal cannot detach to writable (%s)", why)
				}
			}
			if s.Running() {
				if s.agentName() == "antigravity" && s.Agent().SessionID == "" {
					d.syncAntigravity(s)
				}
				if err := d.saveResumeErr(s, false); err != nil {
					return nil, err
				}
			}
			w, err := d.store.Workspace(s.WorkspaceID)
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			name := s.name
			pinned := s.pinned
			rec := s.saved
			savedSet := s.savedSet
			liveAgent := s.agent
			liveModel, liveEffort, liveFast := s.model, s.effort, fastToState(s.fast)
			livePerm := strings.TrimSpace(s.permission)
			liveState := s.Agent()
			confirmed := s.confirmedAgentTitleLocked()
			exitedSession, exitedTitle := s.exitedSessionTitle, s.exitedTitle
			s.mu.Unlock()
			if !savedSet {
				rec = resumeRec{agent: liveAgent, cwd: s.Dir}
				if liveAgent != "" {
					rec.sid, rec.sessionTitle = liveState.SessionID, liveState.Title
					rec.model, rec.effort, rec.fast = liveModel, liveEffort, liveFast
					if confirmed != "" && confirmed != liveAgent {
						rec.label = confirmed
					}
				} else {
					rec.sessionTitle, rec.label = exitedSession, exitedTitle
				}
			}
			rec.cwd = fallbackDir(rec.cwd, w.Path)
			effectivePerm := livePerm
			if permOverride != "" {
				effectivePerm = permOverride
			}
			botID := s.BotID
			if detach {
				botID = ""
			}
			revive := store.Terminal{
				ID:            s.ID,
				WorkspaceID:   s.WorkspaceID,
				Title:         name,
				Dir:           cmp.Or(s.origDir, s.Dir),
				Cwd:           rec.cwd,
				Agent:         rec.agent,
				BotID:         botID,
				SessionID:     rec.sid,
				Model:         rec.model,
				Effort:        rec.effort,
				Fast:          fastFromState(rec.fast),
				Permission:    effectivePerm,
				Label:         cmp.Or(rec.sessionTitle, rec.label),
				FallbackTitle: rec.label,
				SessionTitle:  rec.sessionTitle,
				Pinned:        pinned,
				RunGen:        s.runGen,
				State:         "restart",
				CreatedAt:     s.CreatedAt,
			}
			var launchModel agent.Model
			var extraEnv []string
			if detach {
				// 脱离只读/托管身份转为普通个人可写会话：仅继承原会话模型与续接 SessionID，不注入 POSSE_READONLY / POSSE_BOT_ID / POSSE_SCHEDULE_*。
				launchModel = d.savedOrHistoryModel(revive)
				launchModel.Permission = effectivePerm
			} else {
				launchModel, extraEnv = d.restoreLaunchOptions(revive, w)
			}
			revive.Permission = cmp.Or(launchModel.Permission, effectivePerm)
			launchAgent, argv, st, err := d.restartCommandWithModel(&revive, launchModel)
			if err != nil {
				return nil, err
			}
			curCols, curRows := s.Size()
			if cols <= 0 {
				cols = curCols
			}
			if rows <= 0 {
				rows = curRows
			}
			// 先在单事务内原子校验无并发运行中任务/定时轮次并解绑托管归属，失败则 fail-closed 中止重启（绝不关旧进程或放行可写）。
			if detach && d.store != nil {
				if derr := d.store.DetachWorkerTerminal(s.ID, effectivePerm); derr != nil {
					if errors.Is(derr, store.ErrWorkerBusy) {
						return nil, rpc.Errorf(rpc.CodeBusy, "wait for the active task or schedule to finish before switching to writable")
					}
					if errors.Is(derr, store.ErrWorkerManaged) {
						return nil, rpc.Errorf(rpc.CodePermissionDenied, "terminal is managed by discussion and cannot be detached to writable")
					}
					return nil, derr
				}
			}
			// 先排空在途快照并保存已完成的历史撤回/重做栈，避免快速重启后丢失此前轮次的撤回能力。
			wctx, wcancel := context.WithTimeout(context.Background(), turnSnapshotHandoffWaitTimeout)
			_ = s.waitTurnSnapshots(wctx)
			wcancel()
			snapSeq, snapUndo, snapRedo := s.exportTurnSnapHistory()
			queueTransfer := s.chatQueue.takeForTransfer()
			// 先停掉旧进程树，让原 agent 落盘会话并释放会话锁和内存，再以递增 runGen 启动新进程。
			s.restarting.Store(true)
			s.Close(grace)
			ns, err := d.launchTerminal(w, argv, launchAgent, cols, rows, revive, extraEnv...)
			if err != nil {
				cleanupChatQueueTransfer(queueTransfer)
				s.restarting.Store(false)
				return nil, err
			}
			if permOverride != "" && d.store != nil {
				_ = d.store.SetTerminalPermission(ns.ID, permOverride)
			}
			if detach {
				ns.taskWorker = false
				d.taskNotify()
			}
			ns.importTurnSnapHistory(snapSeq, snapUndo, snapRedo)
			ns.chatQueue.importHandoff(queueTransfer)
			applyRestoredAgentState(ns, launchAgent, st)
			log.Printf("terminal %s: restarted (agent %q, session %q, detach %v)", id, launchAgent, revive.SessionID, detach)
			return ns, nil
		}

		t, err := d.store.DormantTerminal(id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
		} else if err != nil {
			return nil, err
		}
		if t.State == "parked" {
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal is parked; resume it instead")
		}
		if t.State != "lost" {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", id)
		}
		w, err := d.store.Workspace(t.WorkspaceID)
		if err != nil {
			return nil, err
		}
		t.Cwd = fallbackDir(t.Cwd, w.Path)
		launchModel, extraEnv := d.restoreLaunchOptions(t, w)
		launchAgent, argv, st := d.restoreCommandWithModel(&t, launchModel)
		if launchAgent == "" {
			d.unbindRestoredWorker(t.ID)
		}
		ns, err := d.launchTerminal(w, argv, launchAgent, cols, rows, t, extraEnv...)
		if err != nil {
			return nil, err
		}
		applyRestoredAgentState(ns, launchAgent, st)
		log.Printf("terminal %s: restarted lost terminal (agent %q, session %q)", id, launchAgent, t.SessionID)
		return ns, nil
	})
}

// restartCommandWithModel 为快速重启构造命令：Agent 会话在关闭旧进程前完成可用性检查与命令构造，失败时不杀死原终端。
func (d *Daemon) restartCommandWithModel(t *store.Terminal, m agent.Model) (string, []string, *host.AgentState, error) {
	name := agent.NormalizeName(t.Agent)
	if name == "" {
		t.SessionID = ""
		t.Model, t.Effort, t.Fast = "", "", nil
		return "", agent.ShellArgv(restartBanner()), nil, nil
	}
	if err := d.checkEnabled(name); err != nil {
		return "", nil, nil, err
	}
	var l agent.Launch
	var err error
	if t.SessionID != "" {
		l, err = d.launcher.ResumeWithModel(name, t.SessionID, t.Cwd, m)
	} else {
		l, err = d.launcher.Launch(name, m, "")
	}
	if err != nil {
		return "", nil, nil, rpc.Errorf(rpc.CodeInternal, "cannot restart session: %v", err)
	}
	if len(l.Argv) == 0 {
		return "", nil, nil, rpc.Errorf(rpc.CodeInternal, "cannot restart session")
	}
	resumed := t.SessionID != ""
	sid := t.SessionID
	if sid == "" {
		sid = l.SessionID
	}
	t.SessionID = sid
	t.Model, t.Effort, t.Fast = m.Name, m.Effort, cloneBoolPtr(m.Fast)
	argv := slices.Clone(l.Argv)
	argv[len(argv)-1] = restartBanner() + "; " + argv[len(argv)-1]
	st := &host.AgentState{Status: agent.StatusStarting, SessionID: sid, At: time.Now()}
	if name == "codex" || name == "antigravity" {
		st.Status = ""
	}
	if resumed {
		st.Title = t.SessionTitle
	} else {
		t.Label, t.FallbackTitle, t.SessionTitle = "", "", ""
	}
	return name, argv, st, nil
}

// restoreCommandWithModel 决定恢复 t 时运行什么；t.SessionID 改成实际用的会话（新开的 agent 是新会话）。
func (d *Daemon) restoreCommandWithModel(t *store.Terminal, m agent.Model) (string, []string, *host.AgentState) {
	name := agent.NormalizeName(t.Agent)
	if name != "" && d.checkEnabled(name) == nil {
		var l agent.Launch
		var err error
		if t.SessionID != "" {
			l, err = d.launcher.ResumeWithModel(name, t.SessionID, t.Cwd, m)
		} else {
			l, err = d.launcher.Launch(name, m, "")
		}
		if err == nil && len(l.Argv) > 0 {
			resumed := t.SessionID != ""
			sid := t.SessionID
			if sid == "" {
				sid = l.SessionID
			}
			t.SessionID = sid
			t.Model, t.Effort, t.Fast = m.Name, m.Effort, cloneBoolPtr(m.Fast)
			argv := slices.Clone(l.Argv)
			argv[len(argv)-1] = restoreBanner() + "; " + argv[len(argv)-1]
			st := &host.AgentState{Status: agent.StatusStarting, SessionID: sid, At: time.Now()}
			// 同 historyResume：codex 改状态的第一个 hook 要到第一轮对话才来
			if name == "codex" || name == "antigravity" {
				st.Status = ""
			}
			if resumed {
				// 续接原会话时恢复显式会话标题；新开会话从自己的标题开始。
				st.Title = t.SessionTitle
			} else {
				t.Label, t.FallbackTitle, t.SessionTitle = "", "", ""
			}
			return name, argv, st
		}
		log.Printf("terminal %s: cannot restore %s: %v", t.ID, name, err)
	}
	t.SessionID = ""
	t.Model, t.Effort, t.Fast = "", "", nil
	return "", agent.ShellArgv(restoreBanner()), nil
}

// savedOrHistoryModel 按「终端已落盘记录 > 历史索引最近一轮记录」解析普通会话应沿用的模型配置。
func (d *Daemon) savedOrHistoryModel(t store.Terminal) agent.Model {
	if t.Agent == "" {
		return agent.Model{}
	}
	if m := agent.NormalizeResumeModel(t.Agent, t.Model, t.Effort, t.Fast); !m.IsZero() {
		return m
	}
	if t.SessionID == "" {
		return agent.Model{}
	}
	return d.lookupSessionModel(t.Agent, t.SessionID)
}

func (d *Daemon) lookupSessionModel(agentName, sessionID string) agent.Model {
	if agentName == "" || sessionID == "" {
		return agent.Model{}
	}
	idx, err := d.historyIndex()
	if err != nil {
		return agent.Model{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	s, err := idx.FindAgentSession(ctx, agentName, sessionID)
	if err != nil {
		return agent.Model{}
	}
	return agent.NormalizeResumeModel(agentName, s.Model, s.Effort, nil)
}

// restoreLaunchOptions 为恢复或原地重启组装启动参数与环境：
// 1. 绑定活跃讨论成员时继承其只读/飞书审批约束与环境变量，并优先采用成员显式配置的模型与思考深度（留空时回退会话记录）。
// 2. 绑定全局角色的独立终端继承角色权限、环境变量（POSSE_ROLE_ID / POSSE_READONLY）与模型，角色已删时降级为需审批防止提权。
// 3. 普通终端优先采用终端已落盘的模型/档位/快速模式，旧记录为空时按会话 ID 从历史索引兜底反查。
func (d *Daemon) restoreLaunchOptions(t store.Terminal, w store.Workspace) (agent.Model, []string) {
	sessionModel := d.savedOrHistoryModel(t)
	if t.ID == "" || d.store == nil {
		if t.Permission == agent.PermissionAsk || t.Permission == agent.PermissionSkip {
			sessionModel.Permission = t.Permission
		}
		return sessionModel, nil
	}
	m, err := d.store.MemberByWorker(t.ID)
	if err != nil {
		// 1. 定时任务 worker 重启/恢复时保留 Worker、定时环境变量与角色/只读边界（角色缺失时 fail-closed 降级为 readonly）
		if sc, run, serr := d.store.ScheduleByWorker(t.ID); serr == nil {
			chosen := agent.NormalizeResumeModel(t.Agent, sc.Model, sc.Effort, sc.Fast)
			perm := mapSchedulePermission(sc.Permission)
			sandbox := sc.Sandbox
			extraEnv := []string{"POSSE_SCHEDULE_ID=" + sc.ID}
			if run.ID != "" {
				extraEnv = append(extraEnv, "POSSE_SCHEDULE_RUN_ID="+run.ID)
			}
			if run.TaskID != "" {
				extraEnv = append(extraEnv, "POSSE_TASK_ID="+run.TaskID)
			}
			if sc.UseMemory {
				extraEnv = append(extraEnv, "POSSE_SCHEDULE_MEMORY="+d.scheduleMemoryPath(sc.ID))
			}
			if sc.BotID != "" {
				extraEnv = append(extraEnv, "POSSE_BOT_ID="+sc.BotID)
				if bot, rerr := d.store.Bot(sc.BotID); rerr == nil {
					// 绑定机器人时优先采用机器人最新模型/思考深度，避免沿用建定时任务时的旧快照
					if bot.Agent == "" || t.Agent == agent.NormalizeName(bot.Agent) {
						if botModel := agent.NormalizeResumeModel(t.Agent, bot.Model, bot.Effort, sc.Fast); !botModel.IsZero() {
							chosen = botModel
						}
					}
					perm = mapBotPermissionToAgent(bot.Permission)
					sandbox = bot.Sandbox
				} else {
					perm = agent.PermissionReadOnly
					sandbox = agent.SandboxReadOnly
				}
			}
			if chosen.IsZero() {
				chosen = sessionModel
			}
			eff := agent.EffectivePolicy(perm, sandbox, "", "", "")
			var notesDir string
			if eff.Permission == agent.PermissionReadOnly {
				extraEnv = append(extraEnv, "POSSE_READONLY=1")
				notesDir = d.scheduleNotesDir(w, sc.ID)
			}
			extraEnv = append(extraEnv, "POSSE_SANDBOX="+eff.Sandbox)
			return agent.Model{
				Name:       chosen.Name,
				Effort:     chosen.Effort,
				Fast:       chosen.Fast,
				Worker:     true,
				Permission: eff.Permission,
				Sandbox:    eff.Sandbox,
				NotesDir:   notesDir,
			}, extraEnv
		}
		// 2. 普通派发任务 worker 重启/恢复时保持 Worker=true 与任务权限快照，角色已删时绝不将原只读任务提权为 ask
		if task, terr := d.store.TaskByWorker(t.ID); terr == nil && task.DiscussionID == "" {
			chosen := sessionModel
			chosen.Worker = true
			extraEnv := []string{"POSSE_TASK_ID=" + task.ID}
			botID := cmp.Or(task.BotID, t.BotID)
			if botID != "" {
				extraEnv = append(extraEnv, "POSSE_BOT_ID="+botID)
				if bot, rerr := d.store.Bot(botID); rerr == nil {
					if chosen.IsZero() && (bot.Agent == "" || t.Agent == agent.NormalizeName(bot.Agent)) {
						chosen.Name = bot.Model
						chosen.Effort = bot.Effort
					}
					eff := agent.EffectivePolicy(bot.Permission, bot.Sandbox, "", "", "")
					chosen.Permission = eff.Permission
					chosen.Sandbox = eff.Sandbox
				} else if task.Permission == store.BotPermReadOnly {
					chosen.Permission = agent.PermissionReadOnly
					chosen.Sandbox = agent.SandboxReadOnly
				} else {
					chosen.Permission = agent.PermissionAsk
					if task.Sandbox != "" {
						chosen.Sandbox = agent.CapSandbox(task.Sandbox, "")
					}
				}
			} else if task.Permission == store.BotPermReadOnly {
				chosen.Permission = agent.PermissionReadOnly
				chosen.Sandbox = agent.SandboxReadOnly
			} else if task.Sandbox != "" {
				chosen.Sandbox = agent.CapSandbox(task.Sandbox, "")
			}
			if chosen.Sandbox != "" {
				extraEnv = append(extraEnv, "POSSE_SANDBOX="+chosen.Sandbox)
			}
			if chosen.Permission == agent.PermissionReadOnly {
				extraEnv = append(extraEnv, "POSSE_READONLY=1")
				chosen.NotesDir = d.taskNotesDir(w, task.ID)
			}
			return chosen, extraEnv
		}
		// 3. 绑定全局机器人的独立终端继承机器人权限、沙箱边界、环境变量（POSSE_BOT_ID / POSSE_READONLY / POSSE_SANDBOX）与模型，机器人已删时降级为需审批防止提权
		if t.BotID != "" {
			chosen := sessionModel
			extraEnv := []string{"POSSE_BOT_ID=" + t.BotID}
			if bot, rerr := d.store.Bot(t.BotID); rerr == nil {
				if chosen.IsZero() && (bot.Agent == "" || t.Agent == agent.NormalizeName(bot.Agent)) {
					chosen.Name = bot.Model
					chosen.Effort = bot.Effort
				}
				eff := agent.EffectivePolicy(bot.Permission, bot.Sandbox, "", "", "")
				chosen.Permission = eff.Permission
				chosen.Sandbox = eff.Sandbox
				if eff.Permission == agent.PermissionReadOnly {
					extraEnv = append(extraEnv, "POSSE_READONLY=1")
				}
				extraEnv = append(extraEnv, "POSSE_SANDBOX="+eff.Sandbox)
				if t.Agent == "grok" || t.Agent == "opencode" {
					chosen.BotBrief = d.botBrief(t.BotID)
				}
			} else {
				// 机器人已被删除或无法读取时按更保守的需审批降级，防止原只读/需审批终端提权到自动跳过
				chosen.Permission = agent.PermissionAsk
			}
			return chosen, extraEnv
		}
		if t.Permission == agent.PermissionAsk || t.Permission == agent.PermissionSkip {
			sessionModel.Permission = t.Permission
		}
		return sessionModel, nil
	}
	disc, err := d.store.Discussion(m.Discussion)
	if err != nil {
		return sessionModel, nil
	}
	permOverride, sandboxOverride, extApproval, notesDir, extraEnv := d.memberLaunchOptions(disc, m, w)
	// Grok 2.x 在 --resume 时沿用创建会话时的 --plugin-dir；若该成员未确认已有钩子导出的 transcript，
	// 禁止在恢复时启用 ExternalApproval（会传 --permission-mode bypassPermissions），回退 Grok 内置询问避免失守。
	if t.Agent == "grok" && extApproval && !canResumeNativeSession(m, w) {
		extApproval = false
	}
	chosen := agent.NormalizeResumeModel(t.Agent, m.Model, m.Effort, nil)
	if chosen.IsZero() {
		chosen = sessionModel
	}
	return agent.Model{
		Name:             chosen.Name,
		Effort:           chosen.Effort,
		Fast:             chosen.Fast,
		Worker:           true,
		Permission:       permOverride,
		Sandbox:          sandboxOverride,
		ExternalApproval: extApproval,
		NotesDir:         notesDir,
	}, extraEnv
}

func (d *Daemon) unbindRestoredWorker(termID string) {
	if termID == "" || d.store == nil {
		return
	}
	m, err := d.store.MemberByWorker(termID)
	if err != nil {
		return
	}
	_, _ = d.store.ReleaseWorker(m.ID, true)
}

// restoreAll 恢复上一个常驻进程留下的全部终端。
func (d *Daemon) restoreAll() {
	ts, err := d.store.LostTerminals("")
	if err != nil {
		log.Printf("restore terminals: %v", err)
		return
	}
	for _, t := range ts {
		if d.exiting.Load() {
			return
		}
		if _, err := d.restoreTerminal(t.ID, 0, 0); err != nil {
			log.Printf("terminal %s: restore: %v", t.ID, err)
		}
	}
}
