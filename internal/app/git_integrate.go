package app

import (
	"context"
	"slices"

	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

var integrateWriteSpec gitWriteSpec[rpc.GitIntegrateParams, rpc.GitIntegrateResult]

func init() {
	integrateWriteSpec = gitWriteSpec[rpc.GitIntegrateParams, rpc.GitIntegrateResult]{
		slice:                func(a *app) *[]*targetIntegrateOperation { return &a.targetIntegrations },
		busyKind:             gitIntegrate,
		busySlot:             func(g *gitState) **targetIntegrateOperation { return &g.busyIntegrate },
		resultLimit:          rpc.GitIntegrateResultLimit,
		paramsLimit:          rpc.GitIntegrateParamsLimit,
		silentCancel:         true,
		reportExecErr:        true,
		queueAcrossWorktrees: true,
		finishUsesPathsCtrl:  true,
		prepare: func(c *client.Client, p rpc.GitIntegrateParams) (preparedGitOp[rpc.GitIntegrateResult], error) {
			return c.PrepareGitIntegrate(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitIntegrateParams) (rpc.DesktopOperation, *rpc.GitIntegrateResult, error) {
			out, err := c.GitIntegrateStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		validParams: rpc.ValidGitIntegrateParams,
		inputsMatch: func(a *app, target gitOperationTarget, p rpc.GitIntegrateParams) bool {
			return a.integrateTargetInputsMatch(target, p)
		},
		onFinish: func(a *app, s *targetIntegrateOperation, out rpc.GitIntegrateResult, _ appRequest, m locales.Messages, _ *filesView, g *gitState) {
			if s.target.syncBase {
				a.finishSyncIntegrate(m, s, out, g)
				return
			}
			if s.err != "" {
				a.err = m.GitOperationFailed(s.what, s.err)
			}
			if out.Status != rpc.GitFetchSucceeded {
				return
			}
			if s.completed != nil {
				s.completed(out)
				s.completed = nil
			}
			a.refreshRepo(g)
			a.refsChanged(s.project)
		},
		statusText: func(_ locales.Messages, s *targetIntegrateOperation) string {
			if s.stopped {
				return s.what
			}
			return ""
		},
		recordSlot: func(rec *gitOpRecord, s *targetIntegrateOperation) { rec.integrate = s },
	}
}

func (a *app) integrateFor(g *gitState) *targetIntegrateOperation {
	return integrateWriteSpec.findFor(a, g)
}
func (a *app) holdIntegrate(s *targetIntegrateOperation, g *gitState) {
	integrateWriteSpec.hold(a, s, g)
}
func (a *app) releaseIntegrate(s *targetIntegrateOperation) { integrateWriteSpec.release(a, s) }
func (a *app) reserveIntegrate() bool                       { return integrateWriteSpec.reserve(a, 0) }
func (a *app) integrateWritable(v *filesView, g *gitState) bool {
	return integrateWriteSpec.writable(a, v, g)
}
func (a *app) integrateRejected(s *targetIntegrateOperation) { integrateWriteSpec.reject(a, s) }
func (a *app) queryIntegrate(m locales.Messages, s *targetIntegrateOperation) {
	integrateWriteSpec.query(a, m, s)
}
func (a *app) cancelIntegrate(m locales.Messages, s *targetIntegrateOperation) {
	integrateWriteSpec.cancel(a, m, s)
}
func (a *app) integrateOperationState(s *targetIntegrateOperation) {
	integrateWriteSpec.operationState(a, s)
}
func (a *app) integrateConsole(project string) []gitOpRecord {
	return integrateWriteSpec.console(a, project)
}
func (a *app) integrateConsoleRow(s *targetIntegrateOperation, day string) {
	integrateWriteSpec.consoleRow(a, s, day, nil)
}

func (a *app) integrateInputsCurrent(target gitOperationTarget, p rpc.GitIntegrateParams) bool {
	return integrateWriteSpec.inputsCurrent(a, target, p)
}

func (a *app) integrateTargetInputsMatch(target gitOperationTarget, p rpc.GitIntegrateParams) bool {
	if target.syncBase {
		return a.syncInputsMatch(target, p)
	}
	return integrateInputsMatch(target.repository, p)
}

func integrateInputsMatch(g *gitState, p rpc.GitIntegrateParams) bool {
	if g.status == nil || g.status.Commit != p.Head || g.status.Head != p.Current {
		return false
	}
	switch p.Action {
	case rpc.GitIntegrateMerge, rpc.GitIntegrateRebase, rpc.GitIntegrateCheckoutRebase:
		if g.status.Operation != "" {
			return false
		}
		return slices.ContainsFunc(g.branches.list, func(b gitx.Branch) bool { return b.Name == p.Branch && b.Remote == p.Remote && b.OID == p.BranchOID })
	case rpc.GitIntegrateContinue, rpc.GitIntegrateSkip, rpc.GitIntegrateAbort:
		return g.status.Operation == p.Operation && (p.Action != rpc.GitIntegrateContinue || g.status.IndexID == p.IndexID && !slices.ContainsFunc(g.status.Entries, func(e gitx.Entry) bool { return e.Conflict }))
	default:
		return g.status.Operation == ""
	}
}

// 确认后仍核对点击时的 OID 和状态，不用新缓存替换原前提。
func (a *app) startTargetIntegrate(m locales.Messages, target gitOperationTarget, what string, p rpc.GitIntegrateParams, check func() bool, completed func(rpc.GitIntegrateResult)) {
	p.OIDs = slices.Clone(p.OIDs)
	integrateWriteSpec.start(a, m, target, what, p, check, completed)
}

func (a *app) integrateAfterQueue(m locales.Messages, target gitOperationTarget, what string, p rpc.GitIntegrateParams, check func() bool, completed func(rpc.GitIntegrateResult)) {
	integrateWriteSpec.afterQueue(a, m, target, what, p, check, completed)
}

func (a *app) executeIntegrate(m locales.Messages, target gitOperationTarget, what string, p rpc.GitIntegrateParams, completed func(rpc.GitIntegrateResult)) {
	integrateWriteSpec.execute(a, m, target, what, p, completed)
}

func (a *app) finishIntegrate(s *targetIntegrateOperation, out rpc.GitIntegrateResult, r appRequest, m locales.Messages) {
	integrateWriteSpec.finish(a, s, out, r, m)
}
