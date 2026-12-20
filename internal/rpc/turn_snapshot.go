package rpc

import "time"

// TurnConflictWorktreeModified 标识工作区在上一轮之后被手工修改导致的冲突（允许用户确认后以 Force=true 覆盖）。
const TurnConflictWorktreeModified = "worktree_modified"

// TurnSnapshotFile 描述单轮 Agent 对话在工作区中变更的一个文件。
type TurnSnapshotFile struct {
	Path   string `json:"path"`
	Status string `json:"status"` // "A" 新增、"M" 修改、"D" 删除
}

// TurnSnapshot 描述一轮产生真实工作区文件改动的 Agent 对话快照。
type TurnSnapshot struct {
	Seq        uint64             `json:"seq"`
	Dir        string             `json:"dir"`
	BeforeTree string             `json:"beforeTree"`
	AfterTree  string             `json:"afterTree"`
	Files      []TurnSnapshotFile `json:"files,omitempty"`
	FileCount  int                `json:"fileCount"`
	StartedAt  time.Time          `json:"startedAt,omitempty"`
	FinishedAt time.Time          `json:"finishedAt,omitempty"`
}

// TerminalTurnSnapshotsParams 是 terminal.turnSnapshots 的请求参数。
type TerminalTurnSnapshotsParams struct {
	Terminal string `json:"terminal"`
}

// TerminalTurnSnapshotsResult 是 terminal.turnSnapshots 的返回结果。
type TerminalTurnSnapshotsResult struct {
	Terminal string         `json:"terminal"`
	Undo     []TurnSnapshot `json:"undo"`
	Redo     []TurnSnapshot `json:"redo"`
}

// TerminalTurnRestoreParams 是 terminal.turnUndo 与 terminal.turnRedo 的请求参数。
// Seq 非零时要求服务端当前栈顶快照序号与之匹配，避免并发或新轮次完成后强制覆盖错误轮次。
type TerminalTurnRestoreParams struct {
	Terminal string `json:"terminal"`
	Seq      uint64 `json:"seq,omitempty"`
	Force    bool   `json:"force,omitempty"`
}

// TerminalTurnRestoreResult 是 terminal.turnUndo 与 terminal.turnRedo 的返回结果。
type TerminalTurnRestoreResult struct {
	Terminal      string             `json:"terminal"`
	Snapshot      TurnSnapshot       `json:"snapshot"`
	Files         []TurnSnapshotFile `json:"files,omitempty"`
	CanUndoTurn   bool               `json:"canUndoTurn"`
	CanRedoTurn   bool               `json:"canRedoTurn"`
	LastTurnFiles int                `json:"lastTurnFiles"`
	RedoTurnFiles int                `json:"redoTurnFiles"`
	UndoTurnSeq   uint64             `json:"undoTurnSeq,omitempty"`
	RedoTurnSeq   uint64             `json:"redoTurnSeq,omitempty"`
}

// TurnSnapshotConflictData 是发生手改冲突时挂在 rpc.Error.Data 里的结构化冲突上下文。
type TurnSnapshotConflictData struct {
	Kind  string             `json:"kind,omitempty"`
	Seq   uint64             `json:"seq,omitempty"`
	Files []TurnSnapshotFile `json:"files,omitempty"`
}
