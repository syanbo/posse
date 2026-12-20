package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"posse/internal/agent"
	"posse/internal/gitx"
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
	// turnSnapshotWaitTimeout 限制查询/撤回前等待在途快照排空的最长时间。
	turnSnapshotWaitTimeout = 8 * time.Second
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
	seq       uint64
	dir       string
	before    string
	startedAt time.Time
}

// turnSnapState 保存单个终端的 Turn 级隐式快照状态机与有界 undo/redo 栈（由 session.mu 保护）。
type turnSnapState struct {
	seq       uint64
	activeSeq uint64
	pending   *pendingTurnSnap
	undo      []rpc.TurnSnapshot
	redo      []rpc.TurnSnapshot

	queue   []turnSnapTask
	running bool
	idleCh  chan struct{}
}

type turnSnapSummary struct {
	canUndo   bool
	canRedo   bool
	undoFiles int
	redoFiles int
}

func (st *turnSnapState) summary() turnSnapSummary {
	var out turnSnapSummary
	if n := len(st.undo); n > 0 {
		out.canUndo = true
		out.undoFiles = st.undo[n-1].FileCount
	}
	if n := len(st.redo); n > 0 {
		out.canRedo = true
		out.redoFiles = st.redo[n-1].FileCount
	}
	return out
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

// enqueueTurnSnapshotLocked 在持有 s.mu 时根据 agent 状态迁移向串行队列排入 before/after 快照任务。
// 返回 true 表示调用方应在释放 s.mu 后拉起该终端的串行快照 worker。
func (s *session) enqueueTurnSnapshotLocked(prev, next string, now time.Time) bool {
	if s.Dir == "" {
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
		s.turnSnap.activeSeq = 0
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
		if len(s.turnSnap.queue) == 0 {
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
		s.mu.Unlock()

		s.execTurnSnapshotTask(task)
	}
}

func (s *session) execTurnSnapshotTask(task turnSnapTask) {
	// 串行化同一终端的 Git 快照与恢复 IO；绝不在持有 s.mu 时获取 turnSnapOpMu。
	s.turnSnapOpMu.Lock()
	defer s.turnSnapOpMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), turnSnapshotCaptureTimeout)
	defer cancel()

	switch task.kind {
	case turnSnapBefore:
		root := gitx.SnapshotRepoRoot(ctx, task.dir)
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
		s.turnSnap.pending = &pendingTurnSnap{
			seq:       task.seq,
			dir:       root,
			before:    tree,
			startedAt: task.at,
		}
		s.mu.Unlock()

	case turnSnapAfter:
		s.mu.Lock()
		pend := s.turnSnap.pending
		s.turnSnap.pending = nil
		s.mu.Unlock()
		if pend == nil || pend.seq != task.seq || pend.before == "" || pend.dir == "" {
			return
		}
		afterTree, err := gitx.CaptureWorktreeSnapshot(ctx, pend.dir)
		if err != nil || afterTree == "" || afterTree == pend.before {
			return
		}
		changes, err := gitx.DiffSnapshots(ctx, pend.dir, pend.before, afterTree)
		if err != nil || len(changes) == 0 {
			return
		}
		files := toRPCTurnFiles(changes, maxTurnSnapshotFiles)
		snap := rpc.TurnSnapshot{
			Seq:        pend.seq,
			Dir:        pend.dir,
			BeforeTree: pend.before,
			AfterTree:  afterTree,
			Files:      files,
			FileCount:  len(changes),
			StartedAt:  pend.startedAt,
			FinishedAt: task.at,
		}
		s.mu.Lock()
		s.turnSnap.undo = appendBoundedTurnSnapshot(s.turnSnap.undo, snap)
		// 新一轮产生真实改动后，旧的 redo 分支不再有效，立即清空。
		s.turnSnap.redo = nil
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
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal not found: %s", p.Terminal)
	}
	_ = s.waitTurnSnapshots(ctx)

	s.mu.Lock()
	undo := cloneTurnSnapshots(s.turnSnap.undo)
	redo := cloneTurnSnapshots(s.turnSnap.redo)
	s.mu.Unlock()

	if undo == nil {
		undo = []rpc.TurnSnapshot{}
	}
	if redo == nil {
		redo = []rpc.TurnSnapshot{}
	}
	return rpc.TerminalTurnSnapshotsResult{
		Terminal: s.ID,
		Undo:     undo,
		Redo:     redo,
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

func (d *Daemon) terminalTurnRestore(ctx context.Context, raw json.RawMessage, redo bool) (any, error) {
	var p rpc.TerminalTurnRestoreParams
	if err := rpc.Decode(raw, &p); err != nil || p.Terminal == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal turn snapshot parameters")
	}
	s := d.liveSession(p.Terminal)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal not found: %s", p.Terminal)
	}
	if err := s.waitTurnSnapshots(ctx); err != nil {
		return nil, rpc.Errorf(rpc.CodeTimeout, "timed out waiting for turn snapshot to finish")
	}

	s.turnSnapOpMu.Lock()
	defer s.turnSnapOpMu.Unlock()

	s.mu.Lock()
	var snap rpc.TurnSnapshot
	if !redo {
		if len(s.turnSnap.undo) == 0 {
			s.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeNotFound, "no turn changes to undo")
		}
		snap = cloneTurnSnapshot(s.turnSnap.undo[len(s.turnSnap.undo)-1])
	} else {
		if len(s.turnSnap.redo) == 0 {
			s.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeNotFound, "no turn changes to redo")
		}
		snap = cloneTurnSnapshot(s.turnSnap.redo[len(s.turnSnap.redo)-1])
	}
	s.mu.Unlock()

	targetTree := snap.BeforeTree
	expectedTree := snap.AfterTree
	if redo {
		targetTree = snap.AfterTree
		expectedTree = snap.BeforeTree
	}

	if err := gitx.RestoreWorktreeSnapshot(ctx, snap.Dir, targetTree, expectedTree, p.Force); err != nil {
		return nil, mapTurnRestoreError(err)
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
	}, nil
}

func mapTurnRestoreError(err error) error {
	var conflictErr *gitx.SnapshotConflictError
	if errors.As(err, &conflictErr) {
		data, _ := json.Marshal(rpc.TurnSnapshotConflictData{
			Files: toRPCTurnFiles(conflictErr.Changes, maxTurnConflictFiles),
		})
		return &rpc.Error{
			Code:    rpc.CodeConflict,
			Message: conflictErr.Error(),
			Data:    data,
		}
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
