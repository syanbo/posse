package app

import (
	"context"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/client"
	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

var pushWriteSpec gitWriteSpec[rpc.GitPushParams, rpc.GitPushResult]

func init() {
	pushWriteSpec = gitWriteSpec[rpc.GitPushParams, rpc.GitPushResult]{
		slice:       func(a *app) *[]*targetPushOperation { return &a.targetPushes },
		busyKind:    gitPush,
		busySlot:    func(g *gitState) **targetPushOperation { return &g.busyPush },
		resultLimit: rpc.GitPushResultLimit,
		paramsLimit: rpc.GitPushParamsLimit,
		defaultWhat: "Push",
		prepare: func(c *client.Client, p rpc.GitPushParams) (preparedGitOp[rpc.GitPushResult], error) {
			return c.PrepareGitPush(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitPushParams) (rpc.DesktopOperation, *rpc.GitPushResult, error) {
			out, err := c.GitPushStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		onResultErr: func(m locales.Messages, s *targetPushOperation, out rpc.GitPushResult) string {
			errText := ""
			if out.Error != nil {
				errText = errtext.Text(out.Error)
			}
			if out.Rejected {
				if s.params.Force {
					return m.CompareForceRejected()
				}
				return m.ComparePushRejected()
			}
			return errText
		},
		onFinish: func(a *app, s *targetPushOperation, out rpc.GitPushResult, _ appRequest, m locales.Messages, v *filesView, g *gitState) {
			a.refreshGit(v)
			if ps := a.push; ps != nil && ps.repository == g && out.Status == rpc.GitFetchSucceeded && ps.preview != nil && s.params.Matches(*ps.preview) {
				ps.pushing = false
				a.closePush(ps)
			}
			a.refsChanged(s.project)
			if ps := a.push; ps != nil && ps.repository == g {
				ps.pushing = false
			}
			if out.Status == rpc.GitFetchSucceeded && s.request.current() {
				msg := m.ComparePushedTo(s.params.Remote + "/" + s.params.RemoteBranch)
				if s.commits > 0 {
					msg = m.ComparePushed(s.commits, s.params.Remote+"/"+s.params.RemoteBranch)
				}
				a.notify(msg, "", nil)
			}
		},
		onQueryDoneErr: func(a *app, s *targetPushOperation) {
			if ps := a.push; ps != nil && !ps.pushing && ps.repository != nil && s.matchesRepository(ps.repository) {
				a.reloadPushIfOpen(ps)
			}
		},
		recordSlot:  func(rec *gitOpRecord, s *targetPushOperation) { rec.push = s },
		statusText:  pushStatusText,
		partialText: func(m locales.Messages) string { return m.PushPartial() },
		cancelLabel: func(m locales.Messages) string { return m.PushCancel() },
		capacityErr: func(m locales.Messages) string { return m.PushCapacity() },
	}
}

func (a *app) pushFor(g *gitState) *targetPushOperation              { return pushWriteSpec.findFor(a, g) }
func (a *app) holdPush(s *targetPushOperation, g *gitState)          { pushWriteSpec.hold(a, s, g) }
func (a *app) releasePush(s *targetPushOperation)                    { pushWriteSpec.release(a, s) }
func (a *app) reservePush() bool                                     { return pushWriteSpec.reserve(a, 0) }
func (a *app) queryPush(m locales.Messages, s *targetPushOperation)  { pushWriteSpec.query(a, m, s) }
func (a *app) cancelPush(m locales.Messages, s *targetPushOperation) { pushWriteSpec.cancel(a, m, s) }
func (a *app) pushOperationState(s *targetPushOperation)             { pushWriteSpec.operationState(a, s) }
func (a *app) pushConsole(project string) []gitOpRecord              { return pushWriteSpec.console(a, project) }
func (a *app) pushConsoleRow(s *targetPushOperation, day string) {
	pushWriteSpec.consoleRow(a, s, day, nil)
}

func (a *app) pushWritable(ps *pushState) bool {
	if ps == nil || !ps.remote || !ps.loaded || ps.preview == nil || ps.loading || ps.waiting || ps.resume || ps.err != "" || ps.pushing || ps.repository == nil || ps.view == nil || ps.request.app == nil {
		return false
	}
	v, g := ps.view, ps.repository
	if !a.targetPushCurrent(ps.request, ps, g) || ps.request.host != nil && !ps.request.snapshot.Controlled || ps.request.client == nil || ps.request.client.Desktop == nil || !v.repos.scanned || v.repos.request.app == nil || !v.repos.request.current() || g.identity.Root == "" || g.identity != ps.previewIdentity {
		return false
	}
	return pushWriteSpec.repoWritable(a, g)
}

func pushParams(target rpc.GitFetchParams, preview gitx.PushPreviewRead, force, tags bool) rpc.GitPushParams {
	return rpc.GitPushParams{GitFetchParams: target, Branch: preview.Plan.Branch, Remote: preview.Plan.Remote, RemoteBranch: preview.Plan.RemoteBranch, Baseline: preview.Baseline, BranchOID: preview.BranchOID, TrackingRef: preview.TrackingRef, TrackingOID: preview.TrackingOID, TrackingMissing: preview.TrackingMissing, Force: force, Tags: tags}
}

func (a *app) startPush(m locales.Messages, ps *pushState, force bool) {
	if !a.pushWritable(ps) {
		return
	}
	w := a.workspace(ps.ws)
	if w == nil {
		return
	}
	target := a.gitTarget(w, ps.view, ps.repository)
	p := pushParams(target.params, *ps.preview, force, ps.tags)
	seq := ps.read.seq
	current := func() bool {
		return target.writable() && a.pushWritable(ps) && ps.read.seq == seq && p.Matches(*ps.preview) && p.Tags == ps.tags
	}
	send := func() {
		if !current() {
			return
		}
		if pushWriteSpec.confirmPending(a, m, ps.repository, m.PushNewTitle(), m.PushNewAction(), true, current, func() {
			a.executePush(m, ps, target, p)
		}) {
			return
		}
		a.executePush(m, ps, target, p)
	}
	if force {
		a.confirm(m.CompareForcePushConfirm(p.Branch), m.CompareForcePushBody(p.Remote+"/"+p.RemoteBranch), m.CompareForcePush(), func() { a.update(send) })
		a.markDirty()
	} else {
		send()
	}
}

func (a *app) executePush(m locales.Messages, ps *pushState, target gitOperationTarget, p rpc.GitPushParams) {
	if !target.writable() || !a.pushWritable(ps) {
		return
	}
	pushWriteSpec.run(a, m, target, "Push", p, nil, gitExecHooks[rpc.GitPushParams, rpc.GitPushResult]{
		initOp: func(s *targetPushOperation) {
			s.commits = len(ps.preview.Plan.Commits)
			ps.pushing = true
		},
		onStale: func(_ *targetPushOperation) {
			ps.pushing = false
			a.reloadPushIfOpen(ps)
		},
		onReply: func(s *targetPushOperation, stale bool) {
			ps.pushing = false
			if stale && s.done && !s.unknown {
				a.reloadPushIfOpen(ps)
			}
		},
		// 结果未知时不补读：补读会把预览标成加载中，另开推送的确认框出不来。
		onDoneErr: func(_ *targetPushOperation) { a.reloadPushIfOpen(ps) },
	})
}

func (a *app) finishPush(s *targetPushOperation, out rpc.GitPushResult, r appRequest, m locales.Messages) {
	pushWriteSpec.finish(a, s, out, r, m)
}

func pushStatusText(m locales.Messages, s *targetPushOperation) string {
	switch {
	case s.result != nil:
		return m.PushResult(s.result.Status)
	case s.done:
		return m.CommonFailed()
	case s.unknown:
		return m.PushUnknown()
	case s.cancelRequested:
		return m.FetchCancelRequested()
	default:
		return m.PushRunning()
	}
}

// pushOperationBar 把进行中的推送状态放进对话框底部那一排，不在列表上面另起一行。
func (a *app) pushOperationBar(s *targetPushOperation) {
	m := L()
	ui.Text(pushStatusText(m, s)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
	if s.result != nil && s.result.Started && s.result.Status != rpc.GitFetchSucceeded {
		ui.Text(m.PushPartial()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
	}
	if s.err != "" {
		ui.Text(s.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.SingleLine(true), style.Shrink(1))
	}
	if s.done {
		return
	}
	r := a.request()
	pressable(textButton(m.FetchQuery())).Disabled(!a.targetGitReady() || s.checking || s.canceling).OnClick(func() {
		a.queryPush(m, s)
		a.markDirty()
	})
	pressable(textButton(m.PushCancel())).Disabled(!a.targetGitReady() || r.host != nil && !r.snapshot.Controlled || s.checking || s.canceling || !s.pending()).OnClick(func() {
		a.cancelPush(m, s)
		a.markDirty()
	})
}
