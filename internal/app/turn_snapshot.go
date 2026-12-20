package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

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

// turnSnapshotMenuItems 在侧栏会话右键菜单、标签右键菜单与终端右键菜单中按需渲染撤回/重做入口；
// 无可用快照、只读查看态或休眠/未恢复终端时自动隐藏，返回是否展示了任意一项。
func (a *app) turnSnapshotMenuItems(l locales.Messages, m *popMenu, term terminalInfo) bool {
	if term.Parked || term.Lost || !a.request().canWrite() {
		return false
	}
	if !term.CanUndoTurn && !term.CanRedoTurn {
		return false
	}
	busy := a.turnRestoring[term.ID]
	shown := false
	if term.CanUndoTurn {
		if m.Item(turnUndoMenuLabel(l, term.LastTurnFiles)).Icon(iconRollback).Disabled(busy).Chosen() {
			a.runTurnRestore(term, false, false)
		}
		shown = true
	}
	if term.CanRedoTurn {
		if m.Item(turnRedoMenuLabel(l, term.RedoTurnFiles)).Icon(iconRedo).Disabled(busy).Chosen() {
			a.runTurnRestore(term, true, false)
		}
		shown = true
	}
	return shown
}

func (a *app) runTurnRestore(term terminalInfo, redo, force bool) {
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
			Force:    force,
		}, &res)
		q.update(func() {
			delete(a.turnRestoring, term.ID)
			if err != nil {
				var re *rpc.Error
				if !force && errors.As(err, &re) && re.Code == rpc.CodeConflict {
					a.confirmTurnRestoreConflict(q, term, redo, re)
					return
				}
				a.err = errtext.Text(err)
				return
			}
			a.finishTurnRestoreSuccess(term.WorkspaceID, redo, res)
		})
	}()
}

func (a *app) confirmTurnRestoreConflict(q appRequest, term terminalInfo, redo bool, re *rpc.Error) {
	l := L()
	title := l.TurnUndoConflictTitle()
	if redo {
		title = l.TurnRedoConflictTitle()
	}
	reason := errtext.Text(re)
	body := l.TurnRestoreConflictBody(reason)

	var data rpc.TurnSnapshotConflictData
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) == nil && len(data.Files) > 0 {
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
			a.runTurnRestore(term, redo, true)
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
			}
		}
	}

	a.refreshWorkspaceAfterTurnRestore(wsID, res.Snapshot.Dir, res.Files)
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

func (a *app) refreshWorkspaceAfterTurnRestore(wsID, snapDir string, files []rpc.TurnSnapshotFile) {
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
	if snapDir != "" && len(files) > 0 {
		affected := make(map[string]bool, len(files))
		for _, f := range files {
			affected[filepath.Clean(filepath.Join(snapDir, filepath.FromSlash(f.Path)))] = true
		}
		for _, d := range v.docs {
			if d == nil || d.virtual() || d.needsSave() {
				continue
			}
			if affected[filepath.Clean(d.path)] {
				a.reloadDoc(d)
			}
		}
	}
}
