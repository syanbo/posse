package app

import (
	"context"

	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

var updateWriteSpec gitWriteSpec[rpc.GitUpdateParams, rpc.GitUpdateResult]

func init() {
	updateWriteSpec = gitWriteSpec[rpc.GitUpdateParams, rpc.GitUpdateResult]{
		slice:         func(a *app) *[]*targetUpdateOperation { return &a.targetUpdates },
		busyKind:      gitUpdate,
		busySlot:      func(g *gitState) **targetUpdateOperation { return &g.busyUpdate },
		resultLimit:   rpc.GitUpdateResultLimit,
		paramsLimit:   rpc.GitUpdateParamsLimit,
		reportExecErr: true,
		prepare: func(c *client.Client, p rpc.GitUpdateParams) (preparedGitOp[rpc.GitUpdateResult], error) {
			return c.PrepareGitUpdate(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitUpdateParams) (rpc.DesktopOperation, *rpc.GitUpdateResult, error) {
			out, err := c.GitUpdateStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		onHold:    func(g *gitState, s *targetUpdateOperation) { g.updateBranch = s.params.Branch },
		onRelease: func(g *gitState, _ *targetUpdateOperation) { g.updateBranch = "" },
		// 断线只抑制界面跳转；已完成操作留下的储藏仍属于原仓库，重连后继续显示。
		onPreFinish: func(_ *app, _ *targetUpdateOperation, out rpc.GitUpdateResult, _ *filesView, g *gitState) {
			if left := out.Autostash; left != nil {
				g.autostash, g.autostashConflicts, g.autostashSeen = left.Stash, left.Conflicts, false
			}
		},
		onFinish: func(a *app, s *targetUpdateOperation, out rpc.GitUpdateResult, _ appRequest, m locales.Messages, v *filesView, g *gitState) {
			a.refreshGit(v)
			a.refsChanged(s.project)
			if s.err != "" {
				a.err = m.GitOperationFailed(s.what, s.err)
			}
			if out.Status == rpc.GitFetchSucceeded {
				shown := len(a.toasts)
				if s.request.current() {
					if out.Incoming == 0 {
						a.notify(m.BranchUpToDate(s.params.Branch), "", nil)
					} else {
						a.notify(m.BranchPulled(s.params.Branch, out.Incoming), "", nil)
					}
				}
				if out.Autostash != nil {
					a.autostashLeft(m, g, out.Autostash, shown)
				}
			}
		},
		recordSlot: func(rec *gitOpRecord, s *targetUpdateOperation) { rec.update = s },
	}
}

func (a *app) updateFor(g *gitState) *targetUpdateOperation     { return updateWriteSpec.findFor(a, g) }
func (a *app) holdUpdate(s *targetUpdateOperation, g *gitState) { updateWriteSpec.hold(a, s, g) }
func (a *app) releaseUpdate(s *targetUpdateOperation)           { updateWriteSpec.release(a, s) }
func (a *app) reserveUpdate() bool                              { return updateWriteSpec.reserve(a, 0) }
func (a *app) updateWritable(v *filesView) bool                 { return updateWriteSpec.writable(a, v, v.git) }
func (a *app) queryUpdate(m locales.Messages, s *targetUpdateOperation) {
	updateWriteSpec.query(a, m, s)
}
func (a *app) cancelUpdate(m locales.Messages, s *targetUpdateOperation) {
	updateWriteSpec.cancel(a, m, s)
}
func (a *app) updateOperationState(s *targetUpdateOperation) { updateWriteSpec.operationState(a, s) }
func (a *app) updateConsole(project string) []gitOpRecord    { return updateWriteSpec.console(a, project) }
func (a *app) updateConsoleRow(s *targetUpdateOperation, day string) {
	updateWriteSpec.consoleRow(a, s, day, nil)
}

func (a *app) updateInputsCurrent(target gitOperationTarget, p rpc.GitUpdateParams) bool {
	if !target.writable() || !a.updateWritable(target.view) {
		return false
	}
	g := target.repository
	for _, b := range g.branches.list {
		if b.Remote || b.Name != p.Branch {
			continue
		}
		if b.Upstream != p.Upstream || b.Current != p.Current {
			return false
		}
		if p.Current {
			return g.status != nil && g.status.Head == p.Branch && g.status.Commit == p.BranchOID
		}
		return b.OID == p.BranchOID && b.Worktree == ""
	}
	return false
}

func (a *app) startTargetUpdate(m locales.Messages, w *workspace, v *filesView, what string, b gitx.Branch) {
	if !a.updateWritable(v) || b.Remote {
		return
	}
	target := a.gitTarget(w, v, v.git)
	p := rpc.GitUpdateParams{GitFetchParams: target.params, Branch: b.Name, BranchOID: b.OID, Upstream: b.Upstream, Current: b.Current}
	if b.Current {
		if v.git.status == nil || v.git.status.Head != b.Name {
			return
		}
		p.BranchOID = v.git.status.Commit
	}
	if !rpc.ValidGitUpdateParams(p) || !a.updateInputsCurrent(target, p) {
		return
	}
	send := func() {
		current := func() bool { return a.updateInputsCurrent(target, p) }
		if !current() {
			return
		}
		if updateWriteSpec.confirmPending(a, m, v.git, what, m.BranchUpdate(), true, current, func() {
			a.executeUpdate(m, target, what, p)
		}) {
			return
		}
		a.executeUpdate(m, target, what, p)
	}
	if p.Current {
		a.guardAgent(m, w, what, send)
	} else {
		send()
	}
}

func (a *app) executeUpdate(m locales.Messages, target gitOperationTarget, what string, p rpc.GitUpdateParams) {
	if !a.updateInputsCurrent(target, p) {
		return
	}
	updateWriteSpec.run(a, m, target, what, p, nil, gitExecHooks[rpc.GitUpdateParams, rpc.GitUpdateResult]{})
}

func (a *app) finishUpdate(s *targetUpdateOperation, out rpc.GitUpdateResult, r appRequest, m locales.Messages) {
	updateWriteSpec.finish(a, s, out, r, m)
}
