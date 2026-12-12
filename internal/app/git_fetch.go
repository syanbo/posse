package app

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/client"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

const targetFetchBytes = 4 << 20

func findTargetFetch(a *app, g *gitState) *targetFetch {
	autoKey := ""
	if g.v != nil {
		if w := a.workspace(g.v.wsID); w != nil {
			autoKey = fetchKey(w.ProjectID, fetchRel(w, g.repo))
		}
	}
	for i := len(a.targetFetches) - 1; i >= 0; i-- {
		s := a.targetFetches[i]
		if s.automatic && s.autoKey != "" && s.autoKey == autoKey || s.params.Expected.Root == g.identity.Root || s.params.Expected.Root == g.repo || g.identity.CommonDir != "" && s.params.Expected.CommonDir == g.identity.CommonDir {
			return s
		}
	}
	return nil
}

var fetchWriteSpec gitWriteSpec[rpc.GitFetchParams, rpc.GitFetchResult]

func init() {
	fetchWriteSpec = gitWriteSpec[rpc.GitFetchParams, rpc.GitFetchResult]{
		slice:       func(a *app) *[]*targetFetch { return &a.targetFetches },
		resultLimit: rpc.GitFetchResultLimit,
		paramsLimit: rpc.GitFetchParamsLimit,
		includeRef:  true,
		defaultWhat: "Fetch",
		prepare: func(c *client.Client, p rpc.GitFetchParams) (preparedGitOp[rpc.GitFetchResult], error) {
			return c.PrepareGitFetch(p)
		},
		status: func(ctx context.Context, c *client.Client, ref rpc.DesktopOperationRef, p rpc.GitFetchParams) (rpc.DesktopOperation, *rpc.GitFetchResult, error) {
			out, err := c.GitFetchStatus(ctx, ref, p)
			return out.Operation, out.Result, err
		},
		findForFn: findTargetFetch,
		releaseFn: func(a *app, s *targetFetch) { a.releaseAutoFetch(s) },
		findFinishRepo: func(a *app, s *targetFetch, v *filesView) *gitState {
			if findTargetFetch(a, &gitState{repo: s.params.Expected.Root, identity: s.params.Expected}) != s || v.git.identity != s.params.Expected {
				return nil
			}
			return v.git
		},
		onFinish: func(a *app, s *targetFetch, out rpc.GitFetchResult, _ appRequest, m locales.Messages, v *filesView, _ *gitState) {
			a.refreshFetch(s, v)
			if out.Status == rpc.GitFetchSucceeded && s.request.current() && !s.automatic {
				a.notify(m.BranchFetched(), "", nil)
			}
		},
		recordSlot:  func(rec *gitOpRecord, s *targetFetch) { rec.target = s },
		capacityErr: func(m locales.Messages) string { return m.FetchCapacity() },
	}
}

func (a *app) typedFetch() bool {
	r := a.request()
	return r.host != nil || a.remoteHost() || r.client != nil && r.client.Desktop != nil
}

func (a *app) fetchFor(g *gitState) *targetFetch { return fetchWriteSpec.findFor(a, g) }

func (a *app) fetchWritable(v *filesView) bool {
	r := a.request()
	if r.host != nil && !a.remoteHost() && (v.repos.request.app == nil || !v.repos.request.current()) {
		return false
	}
	return r.current() && r.client != nil && r.client.Desktop != nil && (r.host == nil || r.snapshot.Controlled) && a.files[v.wsID] == v && v.repos.scanned && v.git.identity.Root != "" && v.repoAt(v.git.repo) == v.git && v.git.repo != ""
}

// 每个未决操作预留最大响应空间；只回收完成或明确处置的历史。
func (a *app) reserveFetch() bool { return fetchWriteSpec.reserve(a, 0) }
func (a *app) reserveFetchWithin(maxItems, maxBytes int) bool {
	return fetchWriteSpec.reserveWithin(a, maxItems, maxBytes, 0)
}
func (a *app) finishFetch(s *targetFetch, out rpc.GitFetchResult, r appRequest, m locales.Messages) {
	fetchWriteSpec.finish(a, s, out, r, m)
}
func (a *app) queryFetch(m locales.Messages, s *targetFetch)  { fetchWriteSpec.query(a, m, s) }
func (a *app) cancelFetch(m locales.Messages, s *targetFetch) { fetchWriteSpec.cancel(a, m, s) }
func (a *app) fetchConsole(project string) []gitOpRecord      { return fetchWriteSpec.console(a, project) }
func (a *app) fetchConsoleRow(s *targetFetch, day string) {
	fetchWriteSpec.consoleRow(a, s, day, func() { a.fetchState(s, a.files[s.params.WorkspaceID]) })
}

func (a *app) startFetch(m locales.Messages, w *workspace, v *filesView) {
	fixed := *w
	w = &fixed
	current := a.workspace(w.ID)
	if current == nil || current.Path != w.Path || v.wsID != w.ID {
		return
	}
	if !a.typedFetch() {
		a.gitDoKind(m, v.git, gitFetch, "Fetch", func(ctx context.Context, root string) error { return gitx.Fetch(ctx, root) }, func() { a.notify(m.BranchFetched(), "", nil) })
		return
	}
	if !a.fetchWritable(v) || !a.request().mayWrite() || v.git.busy != "" {
		return
	}
	target := a.gitTarget(w, v, v.git)
	if !target.writable() {
		return
	}
	if fetchWriteSpec.confirmPending(a, m, v.git, m.FetchNewTitle(), m.FetchNewAction(), true, target.writable, func() {
		a.startFetch(m, w, v)
	}) {
		return
	}
	a.startTargetFetch(m, target, false)
}

func (a *app) startTargetFetch(m locales.Messages, target gitOperationTarget, automatic bool) *targetFetch {
	if !target.current() || target.request.host != nil && !target.request.snapshot.Controlled {
		return nil
	}
	return fetchWriteSpec.run(a, m, target, "Fetch", target.params, nil, gitExecHooks[rpc.GitFetchParams, rpc.GitFetchResult]{
		quiet:  automatic,
		initOp: func(s *targetFetch) { s.automatic = automatic },
		onStale: func(s *targetFetch) {
			if s.automatic && a.fetchAt[s.autoKey] == s.at {
				delete(a.fetchAt, s.autoKey)
			}
		},
		onExecErr: func(s *targetFetch, err error) bool {
			var re *rpc.Error
			if s.automatic && errors.As(err, &re) && re.Code == rpc.CodeBusy {
				a.skipAutoFetch(s)
				return true
			}
			return false
		},
	})
}

// 常驻进程交接或其他写入占着时服务没有接受这次 Fetch：不留失败记录，稍后再试。
func (a *app) skipAutoFetch(s *targetFetch) {
	s.done = true
	a.targetFetches = slices.DeleteFunc(a.targetFetches, func(x *targetFetch) bool { return x == s })
	a.releaseAutoFetch(s)
	if s.autoKey == "" {
		return
	}
	if a.fetchAt[s.autoKey] == s.at {
		delete(a.fetchAt, s.autoKey)
	}
	if a.fetchRetry == nil {
		a.fetchRetry = map[string]time.Time{}
	}
	a.fetchRetry[s.autoKey] = time.Now().Add(autoFetchBusyRetry)
}

func (a *app) refreshFetch(s *targetFetch, v *filesView) {
	if !a.targetGitReady() || a.files[v.wsID] != v {
		return
	}
	a.refreshGit(v)
	a.refsChanged(s.project)
}

// hideFetchBusy 在 Fetch 按钮已经转圈（或状态行写着结果未知）时不再画一条 Fetch 忙碌行。
// 上一次 Fetch 已经有结果、仓库却仍被占着时要留着忙碌行，否则按钮是灰的却看不出原因。
func (a *app) hideFetchBusy(g *gitState) bool {
	if g.busyKind != gitFetch || len(g.queue) > 0 {
		return false
	}
	if !a.typedFetch() {
		return true
	}
	s := a.fetchFor(g)
	return s != nil && s.pending() && s.result == nil
}

// fetchSpinner 是 Fetch 进行中时代替 Fetch 按钮的转圈，点一下取消。
func fetchSpinner(onClick func()) {
	m := L()
	spin := ui.Row().Key("fetching").Style(style.Width(buttonBox()), style.Height(buttonBox()), style.NoShrink(true), style.Justify(style.Center), style.Align(style.Center)).Role(ui.RoleButton).Label(m.BranchCancelFetch()).Tooltip(m.BranchFetchingTip())
	spin.Children(func() { hexSpinner(iconSize, style.Palette.Accent, m.BranchFetching()) })
	spin.OnClick(onClick)
}

func (a *app) fetchButton(w *workspace, v *filesView) {
	g, m := v.git, L()
	if !a.typedFetch() {
		if g.busyKind == gitFetch {
			fetchSpinner(func() {
				if g.cancel != nil {
					g.cancel()
					a.markDirty()
				}
			})
			return
		}
		pressable(iconButtonSized(iconFetch, m.BranchFetchTip(), buttonBox(), iconSize)).Disabled(g.busy != "").OnClick(func() {
			a.startFetch(m, w, v)
			a.markDirty()
		})
		return
	}
	s := a.fetchFor(g)
	// 结果未知时不转圈：按钮留给「发起新 Fetch」的确认，查询和核对在状态行里
	if s != nil && s.pending() && !s.unknown {
		fetchSpinner(func() {
			r := a.request()
			if a.targetGitReady() && (r.host == nil || r.snapshot.Controlled) && !s.checking && !s.canceling && !s.cancelRequested {
				a.cancelFetch(m, s)
				a.markDirty()
			}
		})
		return
	}
	blocked := !a.fetchWritable(v) || g.busy != "" || s != nil && s.pending() && (!s.unknown || s.checking || s.canceling)
	pressable(iconButtonSized(iconFetch, m.FetchManual(), buttonBox(), iconSize)).Disabled(blocked).OnClick(func() {
		a.startFetch(m, w, v)
		a.markDirty()
	})
}

func (a *app) fetchStatus(v *filesView) {
	if !a.typedFetch() {
		return
	}
	if s := a.fetchFor(v.git); s != nil {
		a.fetchState(s, v)
	}
}

// fetchState 只在需要用户处理时画状态行：结果未知、失败或只更新了一部分、报错。
// 进行中由 Fetch 按钮转圈表示，成功不留字。
func (a *app) fetchState(s *targetFetch, v *filesView) {
	m := L()
	partial := s.result != nil && s.result.Started && s.result.Status != rpc.GitFetchSucceeded
	failed := s.result != nil && s.result.Status != rpc.GitFetchSucceeded || s.done && s.result == nil
	unknown := s.pending() && s.unknown
	if !failed && !unknown && s.err == "" {
		return
	}
	ui.Column().Key("fetch-status").Style(style.Padding(4, 12), style.Gap(4)).Children(func() {
		switch {
		case s.result != nil:
			ui.Text(m.FetchResult(s.result.Status)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		case s.done:
			ui.Text(m.CommonFailed()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		case unknown:
			ui.Text(m.FetchUnknown()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
		if partial {
			ui.Text(m.FetchPartial()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
		if s.err != "" {
			ui.Text(s.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		}
		if unknown || partial {
			ui.Row().Style(style.Gap(4)).Children(func() {
				if unknown {
					ui.Button(m.FetchQuery()).Disabled(!a.targetGitReady() || s.checking || s.canceling).OnClick(func() {
						a.queryFetch(m, s)
						a.markDirty()
					})
				}
				ui.Button(m.FetchRefresh()).Disabled(!a.targetGitReady() || v == nil).OnClick(func() {
					a.refreshFetch(s, v)
					a.markDirty()
				})
				r := a.request()
				if unknown {
					ui.Button(m.BranchCancelFetch()).Disabled(!a.targetGitReady() || r.host != nil && !r.snapshot.Controlled || s.checking || s.canceling).OnClick(func() {
						a.cancelFetch(m, s)
						a.markDirty()
					})
				}
			})
		}
	})
}
