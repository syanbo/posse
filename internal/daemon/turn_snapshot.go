package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/procmem"
	"posse/internal/rpc"
)

const (
	// maxTurnSnapshots 限制单个终端最多保留的近期轮次快照数量（undo/redo 栈各自有界）。
	maxTurnSnapshots = 10
	// maxTurnSnapshotQueue 限制单个终端待执行的异步快照任务队列长度，防止异常状态高频抖动堆积。
	maxTurnSnapshotQueue = 32
	// maxTurnSnapshotFiles 限制单条快照保留的文件路径明细上限，FileCount 仍记录真实总数。
	maxTurnSnapshotFiles = 200
	// maxTurnConflictFiles 限制冲突错误附加数据中最多携带的文件路径数。
	maxTurnConflictFiles = 20
	// turnSnapshotCaptureTimeout 限制单次后台捕获快照的超时，避免大仓库长期占住串行队列。
	turnSnapshotCaptureTimeout = 10 * time.Second
	// turnSnapshotRestoreTimeout 限制单次恢复写盘的最长时间，避免经 desktop.call 继承过长 deadline。
	turnSnapshotRestoreTimeout = 15 * time.Second
	// turnSnapshotWaitTimeout 限制查询/撤回前等待在途快照排空的最长时间。
	turnSnapshotWaitTimeout = 8 * time.Second
	// turnSnapshotHandoffWaitTimeout 限制热交接与重启前排空在途快照的短超时。
	turnSnapshotHandoffWaitTimeout = 2 * time.Second
)

type turnSnapKind uint8

const (
	turnSnapBefore turnSnapKind = iota + 1
	turnSnapAfter
)

type turnSnapTask struct {
	kind turnSnapKind
	seq  uint64
	dir  string
	at   time.Time
}

type pendingTurnSnap struct {
	Seq       uint64    `json:"seq"`
	Dir       string    `json:"dir"`
	Before    string    `json:"before"`
	StartedAt time.Time `json:"startedAt,omitempty"`
}

// turnSnapState 保存单个终端的 Turn 级隐式快照状态机与有界 undo/redo 栈（由 session.mu 保护）。
type turnSnapState struct {
	seq       uint64
	activeSeq uint64
	pending   *pendingTurnSnap
	undo      []rpc.TurnSnapshot
	redo      []rpc.TurnSnapshot

	queue      []turnSnapTask
	running    bool
	closed     bool
	idleCh     chan struct{}
	taskCancel context.CancelFunc
}

type turnSnapSummary struct {
	canUndo   bool
	canRedo   bool
	undoFiles int
	redoFiles int
	undoSeq   uint64
	redoSeq   uint64
}

func (st *turnSnapState) summary() turnSnapSummary {
	var out turnSnapSummary
	if n := len(st.undo); n > 0 {
		out.canUndo = true
		out.undoFiles = st.undo[n-1].FileCount
		out.undoSeq = st.undo[n-1].Seq
	}
	if n := len(st.redo); n > 0 {
		out.canRedo = true
		out.redoFiles = st.redo[n-1].FileCount
		out.redoSeq = st.redo[n-1].Seq
	}
	return out
}

func clonePendingTurnSnap(in *pendingTurnSnap) *pendingTurnSnap {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneTurnSnapshot(in rpc.TurnSnapshot) rpc.TurnSnapshot {
	out := in
	out.Files = slices.Clone(in.Files)
	return out
}

func cloneTurnSnapshots(in []rpc.TurnSnapshot) []rpc.TurnSnapshot {
	if len(in) == 0 {
		return nil
	}
	out := make([]rpc.TurnSnapshot, len(in))
	for i := range in {
		out[i] = cloneTurnSnapshot(in[i])
	}
	return out
}

// resetActiveTurnSnapLocked 清除未完成轮次的挂起状态（用于 agent 崩溃或实例切换），不抹除历史 undo/redo 栈。
func (s *session) resetActiveTurnSnapLocked() {
	s.turnSnap.activeSeq = 0
	s.turnSnap.pending = nil
}

// closeTurnSnapshots 标记终端已关闭：丢弃未执行的排队快照任务并取消在途 Git 子进程，防止关闭后继续访问目录。
func (s *session) closeTurnSnapshots() {
	s.mu.Lock()
	s.turnSnap.closed = true
	s.turnSnap.activeSeq = 0
	s.turnSnap.pending = nil
	s.turnSnap.queue = nil
	cancel := s.turnSnap.taskCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// exportTurnSnapHistory 导出已完成的历史快照栈，供 terminal.restart 迁移到新 session 实例。
func (s *session) exportTurnSnapHistory() (seq uint64, undo, redo []rpc.TurnSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnSnap.seq, cloneTurnSnapshots(s.turnSnap.undo), cloneTurnSnapshots(s.turnSnap.redo)
}

// importTurnSnapHistory 在重启后的新 session 上继承历史快照栈。
func (s *session) importTurnSnapHistory(seq uint64, undo, redo []rpc.TurnSnapshot) {
	s.mu.Lock()
	s.turnSnap.seq = seq
	s.turnSnap.undo = cloneTurnSnapshots(undo)
	s.turnSnap.redo = cloneTurnSnapshots(redo)
	s.mu.Unlock()
}

// enqueueTurnSnapshotLocked 在持有 s.mu 时根据 agent 状态迁移向串行队列排入 before/after 快照任务。
// 返回 true 表示调用方应在释放 s.mu 后拉起该终端的串行快照 worker。
func (s *session) enqueueTurnSnapshotLocked(prev, next string, now time.Time) bool {
	if s.Dir == "" || s.turnSnap.closed {
		return false
	}
	prevActive := prev == agent.StatusWorking || prev == agent.StatusWaiting
	nextActive := next == agent.StatusWorking || next == agent.StatusWaiting

	var task turnSnapTask
	switch {
	case nextActive && !prevActive:
		s.turnSnap.seq++
		s.turnSnap.activeSeq = s.turnSnap.seq
		task = turnSnapTask{kind: turnSnapBefore, seq: s.turnSnap.activeSeq, dir: s.Dir, at: now}
	case next == agent.StatusIdle && prevActive:
		if s.turnSnap.activeSeq == 0 {
			return false
		}
		seq := s.turnSnap.activeSeq
		s.turnSnap.activeSeq = 0
		task = turnSnapTask{kind: turnSnapAfter, seq: seq, dir: s.Dir, at: now}
	case next == agent.StatusExited:
		s.resetActiveTurnSnapLocked()
		return false
	default:
		return false
	}

	if len(s.turnSnap.queue) >= maxTurnSnapshotQueue {
		// 丢弃最旧未执行任务以保队列有界；已对齐序号机制会自动忽略不成对的残留项。
		s.turnSnap.queue = s.turnSnap.queue[1:]
	}
	s.turnSnap.queue = append(s.turnSnap.queue, task)
	if s.turnSnap.running {
		return false
	}
	s.turnSnap.running = true
	s.turnSnap.idleCh = make(chan struct{})
	return true
}

func (s *session) runTurnSnapshotWorker() {
	for {
		s.mu.Lock()
		if s.turnSnap.closed || len(s.turnSnap.queue) == 0 {
			s.turnSnap.queue = nil
			s.turnSnap.running = false
			if s.turnSnap.idleCh != nil {
				close(s.turnSnap.idleCh)
				s.turnSnap.idleCh = nil
			}
			s.mu.Unlock()
			return
		}
		task := s.turnSnap.queue[0]
		s.turnSnap.queue = s.turnSnap.queue[1:]
		if len(s.turnSnap.queue) == 0 {
			s.turnSnap.queue = nil
		}
		s.mu.Unlock()

		s.execTurnSnapshotTask(task)
	}
}

// resolveTurnSnapshotRepo 优先从终端当前前台/Agent 实时工作目录解析 Git 仓库根，
// 支持多仓库文件夹工作区或用户在 shell 中 cd 到子仓库后再启动 Agent；若不可用则回退 s.Dir。
func (s *session) resolveTurnSnapshotRepo(ctx context.Context, fallbackDir string) string {
	candidates := make([]string, 0, 5)
	addCand := func(d string) {
		if d != "" && !slices.Contains(candidates, d) {
			candidates = append(candidates, d)
		}
	}

	s.mu.Lock()
	agyDir := s.agyDir
	savedCwd := s.saved.cwd
	s.mu.Unlock()

	addCand(agyDir)
	if s.Terminal != nil {
		if fg := s.Foreground(); fg > 0 {
			addCand(procmem.Cwd(fg))
		}
		if pid := s.Pid(); pid > 0 {
			addCand(procmem.Cwd(pid))
		}
	}
	addCand(savedCwd)
	addCand(fallbackDir)

	for _, dir := range candidates {
		if root := gitx.SnapshotRepoRoot(ctx, dir); root != "" {
			return root
		}
	}
	return ""
}

func (s *session) execTurnSnapshotTask(task turnSnapTask) {
	// 串行化同一终端的 Git 快照与恢复 IO；绝不在持有 s.mu 时获取 turnSnapOpMu。
	s.turnSnapOpMu.Lock()
	defer s.turnSnapOpMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), turnSnapshotCaptureTimeout)
	s.mu.Lock()
	if s.turnSnap.closed {
		s.mu.Unlock()
		cancel()
		return
	}
	s.turnSnap.taskCancel = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.turnSnap.taskCancel = nil
		s.mu.Unlock()
		cancel()
	}()

	switch task.kind {
	case turnSnapBefore:
		root := s.resolveTurnSnapshotRepo(ctx, task.dir)
		if root == "" {
			s.mu.Lock()
			s.turnSnap.pending = nil
			s.mu.Unlock()
			return
		}
		tree, err := gitx.CaptureWorktreeSnapshot(ctx, root)
		if err != nil {
			s.mu.Lock()
			s.turnSnap.pending = nil
			s.mu.Unlock()
			return
		}
		s.mu.Lock()
		if !s.turnSnap.closed {
			s.turnSnap.pending = &pendingTurnSnap{
				Seq:       task.seq,
				Dir:       root,
				Before:    tree,
				StartedAt: task.at,
			}
		}
		s.mu.Unlock()

	case turnSnapAfter:
		s.mu.Lock()
		pend := s.turnSnap.pending
		s.turnSnap.pending = nil
		s.mu.Unlock()
		if pend == nil || pend.Seq != task.seq || pend.Before == "" || pend.Dir == "" {
			return
		}
		afterTree, err := gitx.CaptureWorktreeSnapshot(ctx, pend.Dir)
		if err != nil || afterTree == "" || afterTree == pend.Before {
			return
		}
		changes, err := gitx.DiffSnapshots(ctx, pend.Dir, pend.Before, afterTree)
		if err != nil || len(changes) == 0 {
			return
		}
		files := toRPCTurnFiles(changes, maxTurnSnapshotFiles)
		snap := rpc.TurnSnapshot{
			Seq:        pend.Seq,
			Dir:        pend.Dir,
			BeforeTree: pend.Before,
			AfterTree:  afterTree,
			Files:      files,
			FileCount:  len(changes),
			StartedAt:  pend.StartedAt,
			FinishedAt: task.at,
		}
		s.mu.Lock()
		if !s.turnSnap.closed {
			s.turnSnap.undo = appendBoundedTurnSnapshot(s.turnSnap.undo, snap)
			// 新一轮产生真实改动后，旧的 redo 分支不再有效，立即清空。
			s.turnSnap.redo = nil
		}
		s.mu.Unlock()
	}
}

func appendBoundedTurnSnapshot(stack []rpc.TurnSnapshot, snap rpc.TurnSnapshot) []rpc.TurnSnapshot {
	stack = append(stack, snap)
	if len(stack) > maxTurnSnapshots {
		stack = slices.Clone(stack[len(stack)-maxTurnSnapshots:])
	}
	return stack
}

func toRPCTurnFiles(changes []gitx.SnapshotFileChange, limit int) []rpc.TurnSnapshotFile {
	if len(changes) == 0 {
		return nil
	}
	n := len(changes)
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]rpc.TurnSnapshotFile, n)
	for i := 0; i < n; i++ {
		out[i] = rpc.TurnSnapshotFile{
			Path:   changes[i].Path,
			Status: changes[i].Status,
		}
	}
	return out
}

// waitTurnSnapshots 等待当前终端已排队的异步快照任务处理完毕，保证用户刚看到轮次完成即可查到/撤回。
func (s *session) waitTurnSnapshots(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	wctx, cancel := context.WithTimeout(ctx, turnSnapshotWaitTimeout)
	defer cancel()
	for {
		s.mu.Lock()
		ch := s.turnSnap.idleCh
		running := s.turnSnap.running
		s.mu.Unlock()
		if !running || ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-wctx.Done():
			return wctx.Err()
		}
	}
}

// terminalTurnSnapshots 是只读 RPC：返回指定终端的可撤回/可重做轮次列表与文件摘要。
func (d *Daemon) terminalTurnSnapshots(ctx context.Context, raw json.RawMessage) (any, error) {
	var p rpc.TerminalTurnSnapshotsParams
	if err := rpc.Decode(raw, &p); err != nil || p.Terminal == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal turn snapshot parameters")
	}
	s := d.liveSession(p.Terminal)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", p.Terminal)
	}
	_ = s.waitTurnSnapshots(ctx)

	s.mu.Lock()
	undo := cloneTurnSnapshots(s.turnSnap.undo)
	redo := cloneTurnSnapshots(s.turnSnap.redo)
	var pend *pendingTurnSnap
	if s.turnSnap.activeSeq != 0 && s.turnSnap.pending != nil && s.turnSnap.pending.Seq == s.turnSnap.activeSeq {
		pend = clonePendingTurnSnap(s.turnSnap.pending)
	}
	s.mu.Unlock()

	var active *rpc.TurnSnapshotActive
	if pend != nil && pend.Dir != "" && pend.Before != "" {
		qctx, qcancel := context.WithTimeout(ctx, turnSnapshotCaptureTimeout)
		curTree, err := gitx.CaptureWorktreeSnapshot(qctx, pend.Dir)
		var changes []gitx.SnapshotFileChange
		if err == nil && curTree != "" && curTree != pend.Before {
			changes, _ = gitx.DiffSnapshots(qctx, pend.Dir, pend.Before, curTree)
		}
		qcancel()
		active = &rpc.TurnSnapshotActive{
			Seq:       pend.Seq,
			Dir:       pend.Dir,
			Files:     toRPCTurnFiles(changes, maxTurnSnapshotFiles),
			FileCount: len(changes),
			StartedAt: pend.StartedAt,
		}
	}

	if undo == nil {
		undo = []rpc.TurnSnapshot{}
	}
	if redo == nil {
		redo = []rpc.TurnSnapshot{}
	}
	return rpc.TerminalTurnSnapshotsResult{
		Terminal:   s.ID,
		ActiveTurn: active,
		Undo:       undo,
		Redo:       redo,
	}, nil
}

// terminalTurnUndo 撤回指定终端最近一轮 Agent 工作区改动，并将该轮移入 redo 栈。
func (d *Daemon) terminalTurnUndo(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.terminalTurnRestore(ctx, raw, false)
}

// terminalTurnRedo 重做指定终端最近撤回的一轮 Agent 工作区改动，并将该轮移回 undo 栈。
func (d *Daemon) terminalTurnRedo(ctx context.Context, raw json.RawMessage) (any, error) {
	return d.terminalTurnRestore(ctx, raw, true)
}

func (s *session) isTurnActiveLocked() bool {
	if s.turnSnap.activeSeq != 0 {
		return true
	}
	if s.Terminal != nil {
		st := s.Agent().Status
		if st == agent.StatusWorking || st == agent.StatusWaiting {
			return true
		}
	}
	return false
}

func (s *session) peekTurnSnapLocked(redo bool) (rpc.TurnSnapshot, bool) {
	if !redo {
		if len(s.turnSnap.undo) == 0 {
			return rpc.TurnSnapshot{}, false
		}
		return cloneTurnSnapshot(s.turnSnap.undo[len(s.turnSnap.undo)-1]), true
	}
	if len(s.turnSnap.redo) == 0 {
		return rpc.TurnSnapshot{}, false
	}
	return cloneTurnSnapshot(s.turnSnap.redo[len(s.turnSnap.redo)-1]), true
}

func (d *Daemon) terminalTurnRestore(ctx context.Context, raw json.RawMessage, redo bool) (any, error) {
	var p rpc.TerminalTurnRestoreParams
	if err := rpc.Decode(raw, &p); err != nil || p.Terminal == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal turn snapshot parameters")
	}
	// 桌面/远端代理通道严禁绕过运行中 Agent 保护，仅允许本机终端内 Agent 经 CLI 传入 AllowActiveSelf/Current。
	if _, isDesktop := ctx.Value(desktopCallContext{}).(desktopRequestContext); isDesktop {
		p.AllowActiveSelf = false
		p.Current = false
	}
	if redo && p.Current {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal turn snapshot parameters")
	}
	// 接入统一工作区写生命周期：拒绝只读上下文、参与热交接与退出门禁。
	opCtx, finish, err := d.beginWorkspaceOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()

	s := d.liveSession(p.Terminal)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", p.Terminal)
	}
	if err := s.waitTurnSnapshots(opCtx); err != nil {
		return nil, rpc.Errorf(rpc.CodeTimeout, "timed out waiting for turn snapshot to finish")
	}

	if !redo && p.Current {
		return d.terminalTurnUndoCurrent(opCtx, s, p)
	}

	// 预读待恢复目录以便在锁外获取工作区写协调锁，避免与 files.save / git.* / 另一终端撤回并发撕裂同一工作区。
	s.mu.Lock()
	if !p.AllowActiveSelf && s.isTurnActiveLocked() {
		s.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeBusy, "cannot restore worktree while an agent turn is in progress")
	}
	preSnap, ok := s.peekTurnSnapLocked(redo)
	s.mu.Unlock()
	if !ok {
		if !redo {
			return nil, rpc.Errorf(rpc.CodeNotFound, "no turn changes to undo")
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "no turn changes to redo")
	}
	if p.Seq != 0 && preSnap.Seq != p.Seq {
		return nil, rpc.Errorf(rpc.CodeConflict, "turn snapshot changed; refresh and try again")
	}

	releasePaths, err := d.lockWritePaths(opCtx, []string{preSnap.Dir})
	if err != nil {
		return nil, err
	}
	defer releasePaths()

	s.turnSnapOpMu.Lock()
	defer s.turnSnapOpMu.Unlock()

	s.mu.Lock()
	if !p.AllowActiveSelf && s.isTurnActiveLocked() {
		s.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeBusy, "cannot restore worktree while an agent turn is in progress")
	}
	snap, ok := s.peekTurnSnapLocked(redo)
	s.mu.Unlock()
	if !ok {
		if !redo {
			return nil, rpc.Errorf(rpc.CodeNotFound, "no turn changes to undo")
		}
		return nil, rpc.Errorf(rpc.CodeNotFound, "no turn changes to redo")
	}
	if (p.Seq != 0 && snap.Seq != p.Seq) || snap.Seq != preSnap.Seq || snap.Dir != preSnap.Dir {
		return nil, rpc.Errorf(rpc.CodeConflict, "turn snapshot changed; refresh and try again")
	}

	targetTree := snap.BeforeTree
	expectedTree := snap.AfterTree
	if redo {
		targetTree = snap.AfterTree
		expectedTree = snap.BeforeTree
	}

	rctx, rcancel := context.WithTimeout(opCtx, turnSnapshotRestoreTimeout)
	err = gitx.RestoreWorktreeSnapshot(rctx, snap.Dir, targetTree, expectedTree, p.Force)
	rcancel()
	if err != nil {
		if errors.Is(err, gitx.ErrSnapshotMissing) {
			// 对象已被外部 git gc 清除时自动弹出已失效的栈顶，防止后续操作永久死卡。
			s.mu.Lock()
			if !redo {
				if n := len(s.turnSnap.undo); n > 0 && s.turnSnap.undo[n-1].Seq == snap.Seq {
					s.turnSnap.undo = s.turnSnap.undo[:n-1]
				}
			} else {
				if n := len(s.turnSnap.redo); n > 0 && s.turnSnap.redo[n-1].Seq == snap.Seq {
					s.turnSnap.redo = s.turnSnap.redo[:n-1]
				}
			}
			s.mu.Unlock()
		}
		return nil, mapTurnRestoreError(err, snap.Seq)
	}

	s.mu.Lock()
	if !redo {
		if n := len(s.turnSnap.undo); n > 0 && s.turnSnap.undo[n-1].Seq == snap.Seq {
			s.turnSnap.undo = s.turnSnap.undo[:n-1]
			s.turnSnap.redo = appendBoundedTurnSnapshot(s.turnSnap.redo, snap)
		}
	} else {
		if n := len(s.turnSnap.redo); n > 0 && s.turnSnap.redo[n-1].Seq == snap.Seq {
			s.turnSnap.redo = s.turnSnap.redo[:n-1]
			s.turnSnap.undo = appendBoundedTurnSnapshot(s.turnSnap.undo, snap)
		}
	}
	// Agent 在当前活跃轮次中主动撤回/重做历史轮次后，同步推进本轮 beforeTree 基准，
	// 确保本轮若就此结束不会把本次撤回误算作新改动入栈，也不会清空刚刚生成的 redo 栈。
	if p.AllowActiveSelf && s.turnSnap.pending != nil && s.turnSnap.pending.Dir == snap.Dir {
		s.turnSnap.pending.Before = targetTree
	}
	sum := s.turnSnap.summary()
	s.mu.Unlock()

	return rpc.TerminalTurnRestoreResult{
		Terminal:      s.ID,
		Snapshot:      snap,
		Files:         slices.Clone(snap.Files),
		CanUndoTurn:   sum.canUndo,
		CanRedoTurn:   sum.canRedo,
		LastTurnFiles: sum.undoFiles,
		RedoTurnFiles: sum.redoFiles,
		UndoTurnSeq:   sum.undoSeq,
		RedoTurnSeq:   sum.redoSeq,
	}, nil
}

// terminalTurnUndoCurrent 允许本终端内运行中的 Agent 一键撤回「本轮进行中」改坏的工作区改动，
// 精确恢复至本轮开始前的 pending.Before，并将放弃的尝试压入 redo 栈以便随时反悔；pending.Before 原值保持不变。
func (d *Daemon) terminalTurnUndoCurrent(opCtx context.Context, s *session, p rpc.TerminalTurnRestoreParams) (any, error) {
	if !p.AllowActiveSelf {
		return nil, rpc.Errorf(rpc.CodeBusy, "current turn undo is only allowed from the active terminal itself")
	}
	s.mu.Lock()
	var pend *pendingTurnSnap
	if s.turnSnap.activeSeq != 0 && s.turnSnap.pending != nil && s.turnSnap.pending.Seq == s.turnSnap.activeSeq {
		pend = clonePendingTurnSnap(s.turnSnap.pending)
	}
	s.mu.Unlock()
	if pend == nil || pend.Dir == "" || pend.Before == "" {
		return nil, rpc.Errorf(rpc.CodeNotFound, "no active turn snapshot available")
	}

	releasePaths, err := d.lockWritePaths(opCtx, []string{pend.Dir})
	if err != nil {
		return nil, err
	}
	defer releasePaths()

	s.turnSnapOpMu.Lock()
	defer s.turnSnapOpMu.Unlock()

	s.mu.Lock()
	var livePend *pendingTurnSnap
	if s.turnSnap.activeSeq != 0 && s.turnSnap.pending != nil && s.turnSnap.pending.Seq == s.turnSnap.activeSeq {
		livePend = clonePendingTurnSnap(s.turnSnap.pending)
	}
	s.mu.Unlock()
	if livePend == nil || livePend.Seq != pend.Seq || livePend.Dir != pend.Dir || livePend.Before != pend.Before {
		return nil, rpc.Errorf(rpc.CodeConflict, "turn snapshot changed; refresh and try again")
	}

	rctx, rcancel := context.WithTimeout(opCtx, turnSnapshotRestoreTimeout)
	defer rcancel()

	curTree, err := gitx.CaptureWorktreeSnapshot(rctx, livePend.Dir)
	if err != nil {
		return nil, mapTurnRestoreError(err, livePend.Seq)
	}
	changes, err := gitx.DiffSnapshots(rctx, livePend.Dir, livePend.Before, curTree)
	if err != nil {
		return nil, mapTurnRestoreError(err, livePend.Seq)
	}
	if len(changes) == 0 {
		return nil, rpc.Errorf(rpc.CodeNotFound, "no changes in the current turn to undo")
	}
	if err := gitx.RestoreWorktreeSnapshot(rctx, livePend.Dir, livePend.Before, curTree, true); err != nil {
		return nil, mapTurnRestoreError(err, livePend.Seq)
	}

	now := time.Now()
	files := toRPCTurnFiles(changes, maxTurnSnapshotFiles)
	s.mu.Lock()
	s.turnSnap.seq++
	redoSnap := rpc.TurnSnapshot{
		Seq:        s.turnSnap.seq,
		Dir:        livePend.Dir,
		BeforeTree: livePend.Before,
		AfterTree:  curTree,
		Files:      files,
		FileCount:  len(changes),
		StartedAt:  livePend.StartedAt,
		FinishedAt: now,
	}
	s.turnSnap.redo = appendBoundedTurnSnapshot(s.turnSnap.redo, redoSnap)
	sum := s.turnSnap.summary()
	s.mu.Unlock()

	return rpc.TerminalTurnRestoreResult{
		Terminal:      s.ID,
		Snapshot:      redoSnap,
		Files:         slices.Clone(files),
		CanUndoTurn:   sum.canUndo,
		CanRedoTurn:   sum.canRedo,
		LastTurnFiles: sum.undoFiles,
		RedoTurnFiles: sum.redoFiles,
		UndoTurnSeq:   sum.undoSeq,
		RedoTurnSeq:   sum.redoSeq,
	}, nil
}

func mapTurnRestoreError(err error, seq uint64) error {
	var conflictErr *gitx.SnapshotConflictError
	if errors.As(err, &conflictErr) {
		data, _ := json.Marshal(rpc.TurnSnapshotConflictData{
			Kind:  rpc.TurnConflictWorktreeModified,
			Seq:   seq,
			Files: toRPCTurnFiles(conflictErr.Changes, maxTurnConflictFiles),
		})
		return &rpc.Error{
			Code:    rpc.CodeConflict,
			Message: conflictErr.Error(),
			Data:    data,
		}
	}
	var blockedErr *gitx.RestorePathBlockedError
	if errors.As(err, &blockedErr) {
		return rpc.Errorf(rpc.CodeConflict, "%s", blockedErr.Error())
	}
	switch {
	case errors.Is(err, gitx.ErrNotGitRepo):
		return rpc.Errorf(rpc.CodeBadRequest, "terminal turn snapshot is unavailable for this directory")
	case errors.Is(err, gitx.ErrGitOpInProgress):
		return rpc.Errorf(rpc.CodeBusy, "cannot restore worktree while a Git operation is in progress")
	case errors.Is(err, gitx.ErrSnapshotMissing):
		return rpc.Errorf(rpc.CodeNotFound, "worktree snapshot is no longer available in this repository")
	case errors.Is(err, gitx.ErrSnapshotSkipped):
		return rpc.Errorf(rpc.CodeBusy, "worktree snapshot skipped")
	default:
		return rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
}
