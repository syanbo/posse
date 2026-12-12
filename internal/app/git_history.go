package app

import (
	"context"

	"posse/internal/client"
	"posse/internal/rpc"
	"posse/locales"
)

var historyWriteSpec gitWriteSpec[rpc.GitHistoryParams, rpc.GitHistoryResult]

func init() {
	historyWriteSpec = gitWriteSpec[rpc.GitHistoryParams, rpc.GitHistoryResult]{
		slice:                func(a *app) *[]*targetHistoryOperation { return &a.targetHistories },
		busyKind:             gitHistory,
		busySlot:             func(g *gitState) **targetHistoryOperation { return &g.busyHistory },
		resultLimit:          rpc.GitHistoryResultLimit,
		paramsLimit:          rpc.GitFetchParamsLimit,
		silentCancel:         true,
		reportExecErr:        true,
		queueAcrossWorktrees: true,
		finishUsesPathsCtrl:  true,
		prepare: func(c *client.Client, p rpc.GitHistoryParams) (preparedGitOp[rpc.GitHistoryResult], error) {
			return c.PrepareGitHistory(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitHistoryParams) (rpc.DesktopOperation, *rpc.GitHistoryResult, error) {
			out, err := c.GitHistoryStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		storeParams: func(p rpc.GitHistoryParams) rpc.GitHistoryParams { return p.Metadata() },
		retained:    func(p rpc.GitHistoryParams) int { return len(p.Message) },
		validParams: rpc.ValidGitHistoryParams,
		inputsMatch: func(_ *app, target gitOperationTarget, p rpc.GitHistoryParams) bool {
			return historyInputsMatch(target.repository, p)
		},
		onFinish: func(a *app, s *targetHistoryOperation, out rpc.GitHistoryResult, _ appRequest, m locales.Messages, _ *filesView, g *gitState) {
			if s.err != "" {
				a.err = m.GitOperationFailed(s.what, s.err)
			}
			if out.Status != rpc.GitFetchSucceeded {
				return
			}
			if out.Autostash != nil {
				a.autostashLeft(m, g, out.Autostash, len(a.toasts))
			}
			if s.completed != nil {
				s.completed(out)
				s.completed = nil
			}
			a.refreshRepo(g)
			a.refsChanged(s.project)
		},
		recordSlot: func(rec *gitOpRecord, s *targetHistoryOperation) { rec.history = s },
	}
}

func (a *app) historyFor(g *gitState) *targetHistoryOperation     { return historyWriteSpec.findFor(a, g) }
func (a *app) holdHistory(s *targetHistoryOperation, g *gitState) { historyWriteSpec.hold(a, s, g) }
func (a *app) releaseGitHistory(s *targetHistoryOperation)        { historyWriteSpec.release(a, s) }
func (a *app) reserveHistory(retained int) bool                   { return historyWriteSpec.reserve(a, retained) }
func (a *app) historyWritable(v *filesView, g *gitState) bool {
	return historyWriteSpec.writable(a, v, g)
}
func (a *app) historyRejected(s *targetHistoryOperation) { historyWriteSpec.reject(a, s) }
func (a *app) queryHistory(m locales.Messages, s *targetHistoryOperation) {
	historyWriteSpec.query(a, m, s)
}
func (a *app) cancelHistory(m locales.Messages, s *targetHistoryOperation) {
	historyWriteSpec.cancel(a, m, s)
}
func (a *app) historyOperationState(s *targetHistoryOperation) { historyWriteSpec.operationState(a, s) }
func (a *app) historyConsole(project string) []gitOpRecord {
	return historyWriteSpec.console(a, project)
}
func (a *app) historyConsoleRow(s *targetHistoryOperation, day string) {
	historyWriteSpec.consoleRow(a, s, day, nil)
}

func (a *app) historyInputsCurrent(target gitOperationTarget, p rpc.GitHistoryParams) bool {
	return historyWriteSpec.inputsCurrent(a, target, p)
}

func historyInputsMatch(g *gitState, p rpc.GitHistoryParams) bool {
	return g.status != nil && g.status.Commit == p.Head && g.status.Head == p.Current && g.status.Operation == ""
}

// 确认后仍核对点击时的 OID 和状态，不用新缓存替换原前提。
func (a *app) startTargetHistory(m locales.Messages, target gitOperationTarget, what string, p rpc.GitHistoryParams, check func() bool, completed func(rpc.GitHistoryResult)) {
	historyWriteSpec.start(a, m, target, what, p, check, completed)
}

func (a *app) historyAfterQueue(m locales.Messages, target gitOperationTarget, what string, p rpc.GitHistoryParams, check func() bool, completed func(rpc.GitHistoryResult)) {
	historyWriteSpec.afterQueue(a, m, target, what, p, check, completed)
}

func (a *app) executeHistory(m locales.Messages, target gitOperationTarget, what string, p rpc.GitHistoryParams, completed func(rpc.GitHistoryResult)) {
	historyWriteSpec.execute(a, m, target, what, p, completed)
}

func (a *app) finishHistory(s *targetHistoryOperation, out rpc.GitHistoryResult, r appRequest, m locales.Messages) {
	historyWriteSpec.finish(a, s, out, r, m)
}
