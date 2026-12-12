package app

import (
	"context"
	"slices"

	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

var pathsWriteSpec gitWriteSpec[rpc.GitPathsParams, rpc.GitPathsResult]

func init() {
	pathsWriteSpec = gitWriteSpec[rpc.GitPathsParams, rpc.GitPathsResult]{
		slice:               func(a *app) *[]*targetPathsOperation { return &a.targetPaths },
		busyKind:            gitPaths,
		busySlot:            func(g *gitState) **targetPathsOperation { return &g.busyPaths },
		resultLimit:         rpc.GitPathsResultLimit,
		paramsLimit:         rpc.GitFetchParamsLimit,
		silentCancel:        true,
		reportExecErr:       true,
		finishUsesPathsCtrl: true,
		prepare: func(c *client.Client, p rpc.GitPathsParams) (preparedGitOp[rpc.GitPathsResult], error) {
			return c.PrepareGitPaths(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitPathsParams) (rpc.DesktopOperation, *rpc.GitPathsResult, error) {
			out, err := c.GitPathsStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		storeParams: func(p rpc.GitPathsParams) rpc.GitPathsParams { return p.Metadata() },
		validParams: rpc.ValidGitPathsParams,
		inputsMatch: func(_ *app, target gitOperationTarget, p rpc.GitPathsParams) bool {
			return pathsInputsMatch(target.repository, p)
		},
		// 拒绝请求也让逐段回滚重读；整体回滚的后续动作只接受成功结果。
		onRejected: func(a *app, s *targetPathsOperation) {
			if !s.acknowledged && s.request.current() && a.pathsControls() && s.completed != nil {
				s.completed(rpc.GitPathsResult{Target: s.params, Status: rpc.GitFetchFailed})
			}
		},
		onFinish: func(a *app, s *targetPathsOperation, out rpc.GitPathsResult, _ appRequest, m locales.Messages, _ *filesView, g *gitState) {
			if s.err != "" {
				a.err = m.GitOperationFailed(s.what, s.err)
			}
			if s.completed != nil {
				s.completed(out)
				s.completed = nil
			}
			a.refreshRepo(g)
		},
		recordSlot: func(rec *gitOpRecord, s *targetPathsOperation) { rec.paths = s },
	}
}

func (a *app) pathsFor(g *gitState) *targetPathsOperation             { return pathsWriteSpec.findFor(a, g) }
func (a *app) holdPaths(s *targetPathsOperation, g *gitState)         { pathsWriteSpec.hold(a, s, g) }
func (a *app) releasePaths(s *targetPathsOperation)                   { pathsWriteSpec.release(a, s) }
func (a *app) reservePaths() bool                                     { return pathsWriteSpec.reserve(a, 0) }
func (a *app) pathsWritable(v *filesView, g *gitState) bool           { return pathsWriteSpec.writable(a, v, g) }
func (a *app) pathsRejected(s *targetPathsOperation)                  { pathsWriteSpec.reject(a, s) }
func (a *app) queryPaths(m locales.Messages, s *targetPathsOperation) { pathsWriteSpec.query(a, m, s) }
func (a *app) cancelPaths(m locales.Messages, s *targetPathsOperation) {
	pathsWriteSpec.cancel(a, m, s)
}
func (a *app) pathsOperationState(s *targetPathsOperation) { pathsWriteSpec.operationState(a, s) }
func (a *app) pathsConsole(project string) []gitOpRecord   { return pathsWriteSpec.console(a, project) }
func (a *app) pathsConsoleRow(s *targetPathsOperation, day string) {
	pathsWriteSpec.consoleRow(a, s, day, nil)
}
func (a *app) pathsControls() bool { return a.targetWriteControls() }

func (a *app) pathsInputsCurrent(target gitOperationTarget, p rpc.GitPathsParams) bool {
	return pathsWriteSpec.inputsCurrent(a, target, p)
}

func pathsInputsMatch(g *gitState, p rpc.GitPathsParams) bool {
	if g.status == nil || g.status.Commit != p.Head {
		return false
	}
	for _, item := range p.Items() {
		i := slices.IndexFunc(g.status.Entries, func(e gitx.Entry) bool { return e.Path == item.Entry.Path })
		if i < 0 || rpc.GitPathCategory(g.status.Entries[i]) != rpc.GitPathCategory(item.Entry) || g.status.Entries[i].Orig != item.Entry.Orig {
			return false
		}
	}
	return true
}

// 确认后仍核对点击时的状态和 diff，不用新缓存替换原前提。
func (a *app) startTargetPaths(m locales.Messages, target gitOperationTarget, what string, p rpc.GitPathsParams, check func() bool, completed func(rpc.GitPathsResult)) {
	pathsWriteSpec.start(a, m, target, what, p, check, completed)
}

func (a *app) pathsAfterQueue(m locales.Messages, target gitOperationTarget, what string, p rpc.GitPathsParams, check func() bool, completed func(rpc.GitPathsResult)) {
	pathsWriteSpec.afterQueue(a, m, target, what, p, check, completed)
}

func (a *app) executePaths(m locales.Messages, target gitOperationTarget, what string, p rpc.GitPathsParams, completed func(rpc.GitPathsResult)) {
	pathsWriteSpec.execute(a, m, target, what, p, completed)
}

func (a *app) finishPaths(s *targetPathsOperation, out rpc.GitPathsResult, r appRequest, m locales.Messages) {
	pathsWriteSpec.finish(a, s, out, r, m)
}
