package app

import (
	"context"
	"slices"

	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

var commitWriteSpec gitWriteSpec[rpc.GitCommitParams, rpc.GitCommitResult]

func init() {
	commitWriteSpec = gitWriteSpec[rpc.GitCommitParams, rpc.GitCommitResult]{
		slice:                func(a *app) *[]*targetCommitOperation { return &a.targetCommits },
		busyKind:             gitCommit,
		busySlot:             func(g *gitState) **targetCommitOperation { return &g.busyCommit },
		resultLimit:          rpc.GitCommitResultLimit,
		paramsLimit:          rpc.GitFetchParamsLimit,
		silentCancel:         true,
		reportExecErr:        true,
		queueAcrossWorktrees: true,
		finishUsesPathsCtrl:  true,
		prepare: func(c *client.Client, p rpc.GitCommitParams) (preparedGitOp[rpc.GitCommitResult], error) {
			return c.PrepareGitCommit(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitCommitParams) (rpc.DesktopOperation, *rpc.GitCommitResult, error) {
			out, err := c.GitCommitStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		storeParams: func(p rpc.GitCommitParams) rpc.GitCommitParams { return p.Metadata() },
		retained:    func(p rpc.GitCommitParams) int { return len(p.Message) },
		validParams: rpc.ValidGitCommitParams,
		inputsMatch: func(_ *app, target gitOperationTarget, p rpc.GitCommitParams) bool {
			return commitInputsMatch(target.repository, p)
		},
		// 已知拒绝交还批次收尾，未知结果保留说明和勾选直到原操作有终态。
		onRejected: func(a *app, s *targetCommitOperation) {
			if !s.acknowledged && s.request.current() && a.pathsControls() && s.completed != nil {
				s.completed(rpc.GitCommitResult{Target: s.params, Status: rpc.GitFetchFailed})
			}
		},
		onFinish: func(a *app, s *targetCommitOperation, out rpc.GitCommitResult, _ appRequest, m locales.Messages, _ *filesView, g *gitState) {
			if s.err != "" {
				a.err = m.GitOperationFailed(s.what, s.err)
			}
			if s.completed != nil {
				s.completed(out)
				s.completed = nil
			}
			a.refreshRepo(g)
		},
		recordSlot: func(rec *gitOpRecord, s *targetCommitOperation) { rec.commit = s },
	}
}

func (a *app) commitFor(g *gitState) *targetCommitOperation     { return commitWriteSpec.findFor(a, g) }
func (a *app) holdCommit(s *targetCommitOperation, g *gitState) { commitWriteSpec.hold(a, s, g) }
func (a *app) releaseCommit(s *targetCommitOperation)           { commitWriteSpec.release(a, s) }
func (a *app) reserveCommit(retained int) bool                  { return commitWriteSpec.reserve(a, retained) }
func (a *app) commitWritable(v *filesView, g *gitState) bool {
	return commitWriteSpec.writable(a, v, g)
}
func (a *app) commitRejected(s *targetCommitOperation) { commitWriteSpec.reject(a, s) }
func (a *app) queryCommit(m locales.Messages, s *targetCommitOperation) {
	commitWriteSpec.query(a, m, s)
}
func (a *app) cancelCommit(m locales.Messages, s *targetCommitOperation) {
	commitWriteSpec.cancel(a, m, s)
}
func (a *app) commitOperationState(s *targetCommitOperation) { commitWriteSpec.operationState(a, s) }
func (a *app) commitConsole(project string) []gitOpRecord    { return commitWriteSpec.console(a, project) }
func (a *app) commitConsoleRow(s *targetCommitOperation, day string) {
	commitWriteSpec.consoleRow(a, s, day, nil)
}

func (a *app) commitInputsCurrent(target gitOperationTarget, p rpc.GitCommitParams) bool {
	return commitWriteSpec.inputsCurrent(a, target, p)
}

func commitInputsMatch(g *gitState, p rpc.GitCommitParams) bool {
	if g.status == nil || g.status.Commit != p.Head || g.status.IndexID != p.IndexID {
		return false
	}
	for _, item := range p.Paths {
		i := slices.IndexFunc(g.status.Entries, func(e gitx.Entry) bool { return e.Path == item.Entry.Path })
		if i < 0 || rpc.GitPathCategory(g.status.Entries[i]) != rpc.GitPathCategory(item.Entry) || g.status.Entries[i].Orig != item.Entry.Orig {
			return false
		}
	}
	return true
}

// 确认后仍核对点击时的状态和 diff，不用新缓存替换原前提。
func (a *app) startTargetCommit(m locales.Messages, target gitOperationTarget, what string, p rpc.GitCommitParams, check func() bool, completed func(rpc.GitCommitResult)) {
	commitWriteSpec.start(a, m, target, what, p, check, completed)
}

func (a *app) commitAfterQueue(m locales.Messages, target gitOperationTarget, what string, p rpc.GitCommitParams, check func() bool, completed func(rpc.GitCommitResult)) {
	commitWriteSpec.afterQueue(a, m, target, what, p, check, completed)
}

func (a *app) executeCommit(m locales.Messages, target gitOperationTarget, what string, p rpc.GitCommitParams, completed func(rpc.GitCommitResult)) {
	commitWriteSpec.execute(a, m, target, what, p, completed)
}

func (a *app) finishCommit(s *targetCommitOperation, out rpc.GitCommitResult, r appRequest, m locales.Messages) {
	commitWriteSpec.finish(a, s, out, r, m)
}
