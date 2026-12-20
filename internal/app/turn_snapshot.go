package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

const (
	turnRestoreTimeout      = 20 * time.Second
	maxTurnConflictShownCnt = 6
)

func turnUndoMenuLabel(l locales.Messages, files int) string {
	switch {
	case files == 1:
		return l.TurnUndoOneFile()
	case files > 1:
		return l.TurnUndoFiles(fmt.Sprint(files))
	default:
		return l.TurnUndo()
	}
}

func turnRedoMenuLabel(l locales.Messages, files int) string {
	switch {
	case files == 1:
		return l.TurnRedoOneFile()
	case files > 1:
		return l.TurnRedoFiles(fmt.Sprint(files))
	default:
		return l.TurnRedo()
	}
}

func turnRestoreToastTitle(l locales.Messages, redo bool, files int) string {
	if redo {
		if files <= 1 {
			return l.TurnRedoDoneOne()
		}
		return l.TurnRedoDone(fmt.Sprint(files))
	}
	if files <= 1 {
		return l.TurnUndoDoneOne()
	}
	return l.TurnUndoDone(fmt.Sprint(files))
}

func isTurnAgentActive(term terminalInfo) bool {
	if term.AgentState == nil {
		return false
	}
	return term.AgentState.Status == agent.StatusWorking || term.AgentState.Status == agent.StatusWaiting
}

// turnSnapshotMenuItems 在侧栏会话右键菜单与标签右键菜单中按需渲染撤回/重做入口。
func (a *app) turnSnapshotMenuItems(l locales.Messages, m *popMenu, term terminalInfo) bool {
	return a.turnSnapshotMenuItemsWithAccess(l, m, term, a.request().canWrite())
}

// turnSnapshotMenuItemsWithAccess 使用调用方固定的 canWrite 快照渲染撤回/重做入口：
// 无可用快照、只读查看态或休眠/未恢复终端时自动隐藏；Agent 运行中或正在恢复时置灰防误触。
func (a *app) turnSnapshotMenuItemsWithAccess(l locales.Messages, m *popMenu, term terminalInfo, canWrite bool) bool {
	if term.Parked || term.Lost || !canWrite {
		return false
	}
	if !term.CanUndoTurn && !term.CanRedoTurn {
		return false
	}
	disabled := a.turnRestoring[term.ID] || isTurnAgentActive(term)
	shown := false
	if term.CanUndoTurn {
		if m.Item(turnUndoMenuLabel(l, term.LastTurnFiles)).Icon(iconRollback).Disabled(disabled).Chosen() {
			a.runTurnRestore(term, false, false, term.UndoTurnSeq)
		}
		shown = true
	}
	if term.CanRedoTurn {
		if m.Item(turnRedoMenuLabel(l, term.RedoTurnFiles)).Icon(iconRedo).Disabled(disabled).Chosen() {
			a.runTurnRestore(term, true, false, term.RedoTurnSeq)
		}
		shown = true
	}
	return shown
}

func (a *app) runTurnRestore(term terminalInfo, redo, force bool, seq uint64) {
	q := a.request()
	if !q.canWrite() || term.ID == "" {
		return
	}
	if a.turnRestoring == nil {
		a.turnRestoring = map[string]bool{}
	}
	if a.turnRestoring[term.ID] {
		return
	}
	a.turnRestoring[term.ID] = true
	a.markDirty()

	method := "terminal.turnUndo"
	if redo {
		method = "terminal.turnRedo"
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), turnRestoreTimeout)
		defer cancel()
		var res rpc.TerminalTurnRestoreResult
		err := q.invoke(ctx, method, rpc.TerminalTurnRestoreParams{
			Terminal: term.ID,
			Seq:      seq,
			Force:    force,
		}, &res)
		// 始终在主线程清理 turnRestoring，避免请求在途切换主机或控制换代导致永久置灰锁死。
		a.update(func() {
			delete(a.turnRestoring, term.ID)
			if !q.current() {
				return
			}
			if err != nil {
				var re *rpc.Error
				if !force && errors.As(err, &re) && re.Code == rpc.CodeConflict {
					var data rpc.TurnSnapshotConflictData
					if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) == nil && data.Kind == rpc.TurnConflictWorktreeModified {
						targetSeq := seq
						if data.Seq != 0 {
							targetSeq = data.Seq
						}
						a.confirmTurnRestoreConflict(q, term, redo, targetSeq, re, data)
						return
					}
				}
				a.err = errtext.Text(err)
				return
			}
			a.finishTurnRestoreSuccess(term.WorkspaceID, redo, res)
		})
	}()
}

func (a *app) confirmTurnRestoreConflict(q appRequest, term terminalInfo, redo bool, seq uint64, re *rpc.Error, data rpc.TurnSnapshotConflictData) {
	l := L()
	title := l.TurnUndoConflictTitle()
	if redo {
		title = l.TurnRedoConflictTitle()
	}
	reason := errtext.Text(re)
	body := l.TurnRestoreConflictBody(reason)

	if len(data.Files) > 0 {
		shown := min(len(data.Files), maxTurnConflictShownCnt)
		lines := make([]string, 0, shown+1)
		for _, f := range data.Files[:shown] {
			lines = append(lines, "• "+f.Path)
		}
		if extra := len(data.Files) - shown; extra > 0 {
			lines = append(lines, l.TurnRestoreConflictMore(fmt.Sprint(extra)))
		}
		body = l.TurnRestoreConflictFilesBody(reason, strings.Join(lines, "\n"))
	}

	a.confirm(title, body, l.TurnForceRestore(), func() {
		q.update(func() {
			a.runTurnRestore(term, redo, true, seq)
		})
	})
}

func (a *app) applyTurnRestoreResult(wsID string, res rpc.TerminalTurnRestoreResult) {
	a.err = ""
	for wi := range a.workspaces {
		for ti := range a.workspaces[wi].Terminals {
			if a.workspaces[wi].Terminals[ti].ID == res.Terminal {
				t := &a.workspaces[wi].Terminals[ti]
				t.CanUndoTurn = res.CanUndoTurn
				t.CanRedoTurn = res.CanRedoTurn
				t.LastTurnFiles = res.LastTurnFiles
				t.RedoTurnFiles = res.RedoTurnFiles
				t.UndoTurnSeq = res.UndoTurnSeq
				t.RedoTurnSeq = res.RedoTurnSeq
			}
		}
	}
	a.refreshWorkspaceAfterTurnRestore(wsID)
	a.wakePoll()
}

func (a *app) finishTurnRestoreSuccess(wsID string, redo bool, res rpc.TerminalTurnRestoreResult) {
	a.applyTurnRestoreResult(wsID, res)
	fileCount := res.Snapshot.FileCount
	if fileCount <= 0 {
		fileCount = len(res.Files)
	}
	a.toasts = append(a.toasts, ui.Toast{
		Title:   turnRestoreToastTitle(L(), redo, fileCount),
		Type:    "info",
		Timeout: 4 * time.Second,
	})
}

func (a *app) refreshWorkspaceAfterTurnRestore(wsID string) {
	if wsID == "" || a.files == nil {
		return
	}
	v := a.files[wsID]
	if v == nil {
		return
	}
	a.refreshGit(v)
	for _, g := range v.repos.list {
		if g != nil && g != v.git {
			a.refreshRepo(g)
		}
	}
	if v.tree != nil && v.dirsLoaded {
		dirs := make([]string, 0, 1+len(v.tree.Expansions()))
		if v.root != "" {
			dirs = append(dirs, v.root)
		}
		for _, d := range v.tree.Expansions() {
			if d != "" && !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
		if len(dirs) > 0 {
			a.loadDirs(v, dirs)
		}
	}
	// 统一走 pollFiles / diskChanged 刷新全部已打开文档：
	// 被删文件安全标记 d.deleted 保留缓冲区（不退化为 docError），干净文件重载，未保存文件标冲突，不受软链路径与文件数截断影响。
	a.pollFiles(v)
	// 同步刷新当前已打开的工作树 Diff 标签（兼顾本地与远端主机）。
	for _, d := range v.docs {
		if d != nil && d.diff != nil && d.diff.worktree() && d.kind != docLoading {
			a.reloadDiff(v, d)
		}
	}
}
