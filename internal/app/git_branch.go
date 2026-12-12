package app

import (
	"context"

	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

var branchWriteSpec = gitWriteSpec[rpc.GitBranchParams, rpc.GitBranchResult]{
	slice:            func(a *app) *[]*targetBranchOperation { return &a.targetBranches },
	busyKind:         gitBranch,
	busySlot:         func(g *gitState) **targetBranchOperation { return &g.busyBranch },
	resultLimit:      rpc.GitBranchResultLimit,
	paramsLimit:      rpc.GitBranchParamsLimit,
	reportExecErr:    true,
	markDirtyConfirm: true,
	prepare: func(c *client.Client, p rpc.GitBranchParams) (preparedGitOp[rpc.GitBranchResult], error) {
		return c.PrepareGitBranch(p)
	},
	status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitBranchParams) (rpc.DesktopOperation, *rpc.GitBranchResult, error) {
		out, err := c.GitBranchStatus(ctx, ref, p)
		return out.Operation, out.Result, err
	},
	validParams: rpc.ValidGitBranchParams,
	inputsMatch: func(_ *app, target gitOperationTarget, p rpc.GitBranchParams) bool {
		return branchInputsMatch(target.repository, p)
	},
	statusText: func(m locales.Messages, s *targetBranchOperation) string {
		if s.result != nil && s.result.Unmerged {
			return m.BranchUnmergedTitle(s.params.Branch)
		}
		return ""
	},
	recordSlot: func(rec *gitOpRecord, s *targetBranchOperation) { rec.branch = s },
}

func init() {
	branchWriteSpec.onFinish = func(a *app, s *targetBranchOperation, out rpc.GitBranchResult, _ appRequest, m locales.Messages, v *filesView, _ *gitState) {
		a.refreshGit(v)
		a.refsChanged(s.project)
		if s.err != "" {
			a.err = m.GitOperationFailed(s.what, s.err)
		}
		if out.Unmerged {
			p := s.params
			p.Force = true
			a.confirm(m.BranchUnmergedTitle(p.Branch), m.BranchUnmergedBody(), m.BranchForceDelete(), func() {
				a.update(func() { a.startTargetBranch(m, s.target, m.BranchForceDeleteOperation(), p, nil) })
			})
		} else if out.Status == rpc.GitFetchSucceeded && s.params.Action == rpc.GitBranchDelete && !s.params.Remote {
			a.notify(m.BranchDeleted(s.params.Branch), m.CommonRestore(), func() {
				p := rpc.GitBranchParams{GitFetchParams: s.params.GitFetchParams, Action: rpc.GitBranchCreate, Branch: s.params.Branch, FromOID: out.OID}
				a.startTargetBranch(m, s.target, m.BranchRestore(), p, nil)
			})
		}
	}
}

func (a *app) branchFor(g *gitState) *targetBranchOperation     { return branchWriteSpec.findFor(a, g) }
func (a *app) holdBranch(s *targetBranchOperation, g *gitState) { branchWriteSpec.hold(a, s, g) }
func (a *app) releaseBranch(s *targetBranchOperation)           { branchWriteSpec.release(a, s) }
func (a *app) reserveBranch() bool                              { return branchWriteSpec.reserve(a, 0) }
func (a *app) branchWritable(v *filesView, g *gitState) bool {
	return branchWriteSpec.writable(a, v, g)
}
func (a *app) queryBranch(m locales.Messages, s *targetBranchOperation) {
	branchWriteSpec.query(a, m, s)
}
func (a *app) cancelBranch(m locales.Messages, s *targetBranchOperation) {
	branchWriteSpec.cancel(a, m, s)
}
func (a *app) branchOperationState(s *targetBranchOperation) { branchWriteSpec.operationState(a, s) }
func (a *app) branchConsole(project string) []gitOpRecord    { return branchWriteSpec.console(a, project) }
func (a *app) branchConsoleRow(s *targetBranchOperation, day string) {
	branchWriteSpec.consoleRow(a, s, day, nil)
}
func (a *app) branchControls() bool { return a.targetWriteControls() }

func (a *app) branchInputsCurrent(target gitOperationTarget, p rpc.GitBranchParams) bool {
	return branchWriteSpec.inputsCurrent(a, target, p)
}

func branchInputsMatch(g *gitState, p rpc.GitBranchParams) bool {
	if p.Action == rpc.GitBranchRevision && p.RevisionOID != "" && branchSource(g, p.Revision) != p.RevisionOID {
		return false
	}
	if p.Action == rpc.GitBranchCheckout || p.Action == rpc.GitBranchDelete || p.Action == rpc.GitBranchRename {
		found := false
		for _, b := range g.branches.list {
			if !b.Remote && p.Action == rpc.GitBranchRename && b.Name == p.NewBranch {
				return false
			}
			if b.Name == p.Branch && b.Remote == p.Remote {
				if b.OID != p.BranchOID || !b.Remote && p.Action == rpc.GitBranchDelete && (b.Current || b.Worktree != "") || p.Action == rpc.GitBranchRename && !b.Current && b.Worktree != "" {
					return false
				}
				found = true
			}
		}
		if !found {
			return false
		}
		if p.Remote && p.Action == rpc.GitBranchCheckout {
			localOID := ""
			for _, b := range g.branches.list {
				if !b.Remote && b.Name == gitx.LocalOf(p.Branch) {
					localOID = b.OID
				}
			}
			if localOID != p.LocalOID {
				return false
			}
		}
	}
	return true
}

// check 绑定新建起点等仅在窗口可见的输入；确认后不可用新缓存替换点击时的版本。
func (a *app) startTargetBranch(m locales.Messages, target gitOperationTarget, what string, p rpc.GitBranchParams, check func() bool) {
	if !a.branchInputsCurrent(target, p) || check != nil && !check() {
		return
	}
	send := func() { branchWriteSpec.start(a, m, target, what, p, check, nil) }
	if p.Action == rpc.GitBranchCheckout || p.Action == rpc.GitBranchRevision || p.Action == rpc.GitBranchCreate && p.Checkout {
		if w := a.workspace(target.params.WorkspaceID); w != nil {
			a.guardAgent(m, w, what, send)
		}
	} else {
		send()
	}
}

func (a *app) branchAfterQueue(m locales.Messages, target gitOperationTarget, what string, p rpc.GitBranchParams, check func() bool) {
	branchWriteSpec.afterQueue(a, m, target, what, p, check, nil)
}

func (a *app) executeBranch(m locales.Messages, target gitOperationTarget, what string, p rpc.GitBranchParams) {
	branchWriteSpec.execute(a, m, target, what, p, nil)
}

func (a *app) finishBranch(s *targetBranchOperation, out rpc.GitBranchResult, r appRequest, m locales.Messages) {
	branchWriteSpec.finish(a, s, out, r, m)
}

func branchParams(target gitOperationTarget, b gitx.Branch, action string) rpc.GitBranchParams {
	p := rpc.GitBranchParams{GitFetchParams: target.params, Action: action, Branch: b.Name, BranchOID: b.OID, Remote: b.Remote}
	if b.Remote && action == rpc.GitBranchCheckout {
		for _, local := range target.repository.branches.list {
			if !local.Remote && local.Name == gitx.LocalOf(b.Name) {
				p.LocalOID = local.OID
			}
		}
	}
	return p
}

// 起点只从已显示的提交读取；没有输入时固定此刻 HEAD，包含分离 HEAD。
func branchSource(g *gitState, from string) string {
	if from == "" || from == "HEAD" {
		if g.status != nil {
			return g.status.Commit
		}
		return ""
	}
	if rpc.ValidGitBranchOID(from) {
		return from
	}
	for _, b := range g.branches.list {
		if b.Name == from || branchRef(b) == from {
			return b.OID
		}
	}
	return ""
}

func (a *app) askCheckoutRevision(m locales.Messages, w *workspace, v *filesView) {
	if !a.branchControls() {
		return
	}
	g := v.git
	target := a.gitTarget(w, v, g)
	a.prompt(promptReq{title: m.BranchCheckoutRevision(), placeholder: m.BranchRevisionPlaceholder(), verb: m.BranchCheckout(), do: func(rev string, _ bool) {
		if a.typedFetch() {
			p := rpc.GitBranchParams{GitFetchParams: target.params, Action: rpc.GitBranchRevision, Revision: rev, RevisionOID: branchSource(g, rev)}
			a.startTargetBranch(m, target, m.BranchCheckout(), p, nil)
			return
		}
		a.guardAgent(m, w, m.BranchCheckout(), func() {
			a.gitDo(m, g, m.BranchCheckout(), func(ctx context.Context, root string) error { return gitx.CheckoutRevision(ctx, root, rev) })
		})
	}})
}

func (a *app) checkoutCommit(m locales.Messages, w *workspace, v *filesView, g *gitState, oid string) {
	if !a.branchControls() {
		return
	}
	if a.typedFetch() {
		target := a.gitTarget(w, v, g)
		p := rpc.GitBranchParams{GitFetchParams: target.params, Action: rpc.GitBranchRevision, Revision: oid, RevisionOID: oid}
		a.startTargetBranch(m, target, m.BranchCheckout(), p, nil)
		return
	}
	a.guardAgent(m, w, m.BranchCheckout(), func() {
		a.gitDo(m, g, m.BranchCheckout(), func(ctx context.Context, root string) error { return gitx.CheckoutRevision(ctx, root, oid) })
	})
}

func (a *app) askTargetNewBranch(m locales.Messages, w *workspace, v *filesView, from string, source ...gitx.Branch) {
	if !a.branchControls() || !a.fetchWritable(v) {
		return
	}
	target := a.gitTarget(w, v, v.git)
	oid := branchSource(v.git, from)
	check := func() bool { return branchSource(target.repository, from) == oid }
	if len(source) != 0 {
		selected := source[0]
		oid = selected.OID
		check = func() bool {
			for _, b := range target.repository.branches.list {
				if b.Name == selected.Name && b.Remote == selected.Remote {
					return b.OID == selected.OID
				}
			}
			return false
		}
	}
	title := m.BranchNew()
	if from != "" {
		title = m.BranchNewFromTitle(from)
	}
	a.prompt(promptReq{title: title, placeholder: m.BranchName(), verb: m.CommonNew(), check: m.BranchCheckoutNew(), checked: true, do: func(name string, checkout bool) {
		p := rpc.GitBranchParams{GitFetchParams: target.params, Action: rpc.GitBranchCreate, Branch: name, FromOID: oid, Checkout: checkout}
		a.startTargetBranch(m, target, m.BranchNew(), p, check)
	}})
}

func (a *app) deleteTargetBranch(m locales.Messages, v *filesView, b gitx.Branch) {
	if !a.branchControls() || !a.fetchWritable(v) {
		return
	}
	w := a.workspace(v.wsID)
	if w == nil {
		return
	}
	target := a.gitTarget(w, v, v.git)
	p := branchParams(target, b, rpc.GitBranchDelete)
	if b.Remote {
		a.confirm(m.BranchDeleteRemoteConfirm(b.Name), m.BranchDeleteRemoteBody(), m.CommonDelete(), func() {
			a.update(func() { a.startTargetBranch(m, target, m.BranchDeleteRemote(), p, nil) })
		})
	} else {
		a.startTargetBranch(m, target, m.BranchDelete(), p, nil)
	}
}

func (a *app) askRenameBranch(m locales.Messages, w *workspace, v *filesView, b gitx.Branch) {
	if b.Remote || !a.branchControls() {
		return
	}
	if a.typedFetch() {
		if !a.fetchWritable(v) {
			return
		}
		target := a.gitTarget(w, v, v.git)
		a.prompt(promptReq{title: m.BranchRenameTitle(b.Name), initial: b.Name, verb: m.BranchRename(), do: func(name string, _ bool) {
			if name == b.Name {
				return
			}
			p := branchParams(target, b, rpc.GitBranchRename)
			p.NewBranch = name
			a.startTargetBranch(m, target, m.BranchRename(), p, nil)
		}})
		return
	}
	g := v.git
	a.prompt(promptReq{title: m.BranchRenameTitle(b.Name), initial: b.Name, verb: m.BranchRename(), do: func(name string, _ bool) {
		if name == b.Name {
			return
		}
		a.gitDo(m, g, m.BranchRename(), func(ctx context.Context, root string) error { return gitx.RenameBranch(ctx, root, b.Name, name) })
	}})
}
