package app

import (
	"context"
	"slices"

	"posse/internal/client"
	"posse/internal/rpc"
	"posse/locales"
)

var stashWriteSpec gitWriteSpec[rpc.GitStashParams, rpc.GitStashResult]

func init() {
	stashWriteSpec = gitWriteSpec[rpc.GitStashParams, rpc.GitStashResult]{
		slice:                func(a *app) *[]*targetStashOperation { return &a.targetStashes },
		busyKind:             gitStash,
		busySlot:             func(g *gitState) **targetStashOperation { return &g.busyStash },
		resultLimit:          rpc.GitStashResultLimit,
		paramsLimit:          rpc.GitFetchParamsLimit,
		silentCancel:         true,
		reportExecErr:        true,
		queueAcrossWorktrees: true,
		finishUsesPathsCtrl:  true,
		prepare: func(c *client.Client, p rpc.GitStashParams) (preparedGitOp[rpc.GitStashResult], error) {
			return c.PrepareGitStash(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitStashParams) (rpc.DesktopOperation, *rpc.GitStashResult, error) {
			out, err := c.GitStashStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		storeParams: func(p rpc.GitStashParams) rpc.GitStashParams { return p.Metadata() },
		retained:    func(p rpc.GitStashParams) int { return len(p.Message) },
		validParams: rpc.ValidGitStashParams,
		inputsMatch: func(_ *app, target gitOperationTarget, p rpc.GitStashParams) bool {
			return stashInputsMatch(target.repository, p)
		},
		onFinish: func(a *app, s *targetStashOperation, out rpc.GitStashResult, _ appRequest, m locales.Messages, _ *filesView, g *gitState) {
			if s.err != "" {
				a.err = m.GitOperationFailed(s.what, s.err)
			}
			if out.Status != rpc.GitFetchSucceeded {
				return
			}
			if s.params.Action == rpc.GitStashPop || s.params.Action == rpc.GitStashDrop {
				for _, view := range a.files {
					for _, repo := range view.repos.list {
						if s.matchesRepository(repo) && repo.autostash == s.params.OID {
							repo.autostash = ""
						}
					}
				}
			}
			if s.completed != nil {
				s.completed(out)
				s.completed = nil
			}
			a.refreshRepo(g)
		},
		recordSlot: func(rec *gitOpRecord, s *targetStashOperation) { rec.stash = s },
	}
}

func (a *app) stashFor(g *gitState) *targetStashOperation             { return stashWriteSpec.findFor(a, g) }
func (a *app) holdStash(s *targetStashOperation, g *gitState)         { stashWriteSpec.hold(a, s, g) }
func (a *app) releaseStash(s *targetStashOperation)                   { stashWriteSpec.release(a, s) }
func (a *app) reserveStash(retained int) bool                         { return stashWriteSpec.reserve(a, retained) }
func (a *app) stashWritable(v *filesView, g *gitState) bool           { return stashWriteSpec.writable(a, v, g) }
func (a *app) stashRejected(s *targetStashOperation)                  { stashWriteSpec.reject(a, s) }
func (a *app) queryStash(m locales.Messages, s *targetStashOperation) { stashWriteSpec.query(a, m, s) }
func (a *app) cancelStash(m locales.Messages, s *targetStashOperation) {
	stashWriteSpec.cancel(a, m, s)
}
func (a *app) stashOperationState(s *targetStashOperation) { stashWriteSpec.operationState(a, s) }
func (a *app) stashConsole(project string) []gitOpRecord   { return stashWriteSpec.console(a, project) }
func (a *app) stashConsoleRow(s *targetStashOperation, day string) {
	stashWriteSpec.consoleRow(a, s, day, nil)
}

func (a *app) stashInputsCurrent(target gitOperationTarget, p rpc.GitStashParams) bool {
	return stashWriteSpec.inputsCurrent(a, target, p)
}

func stashInputsMatch(g *gitState, p rpc.GitStashParams) bool {
	if p.Action != rpc.GitStashDrop && (g.status == nil || g.status.Commit != p.Head || g.status.IndexID != p.IndexID) {
		return false
	}
	if p.Action == rpc.GitStashPush {
		return slices.Equal(g.status.Entries, p.Entries)
	}
	count := 0
	for _, s := range g.stashes {
		if s.Hash == p.OID {
			count++
		}
	}
	return count == 1
}

// 确认后仍核对点击时的 OID 和状态，不用新缓存替换原前提。
func (a *app) startTargetStash(m locales.Messages, target gitOperationTarget, what string, p rpc.GitStashParams, check func() bool, completed func(rpc.GitStashResult)) {
	stashWriteSpec.start(a, m, target, what, p, check, completed)
}

func (a *app) stashAfterQueue(m locales.Messages, target gitOperationTarget, what string, p rpc.GitStashParams, check func() bool, completed func(rpc.GitStashResult)) {
	stashWriteSpec.afterQueue(a, m, target, what, p, check, completed)
}

func (a *app) executeStash(m locales.Messages, target gitOperationTarget, what string, p rpc.GitStashParams, completed func(rpc.GitStashResult)) {
	stashWriteSpec.execute(a, m, target, what, p, completed)
}

func (a *app) finishStash(s *targetStashOperation, out rpc.GitStashResult, r appRequest, m locales.Messages) {
	stashWriteSpec.finish(a, s, out, r, m)
}
