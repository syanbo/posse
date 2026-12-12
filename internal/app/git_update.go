package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

// 已发送操作归主机所有，关闭弹窗和连接换代都不取消它。
type targetUpdateOperation struct {
	ref                                  rpc.DesktopOperationRef
	params                               rpc.GitUpdateParams
	project, workspace                   string
	request                              appRequest
	at                                   time.Time
	what                                 string
	repos                                []*gitState
	result                               *rpc.GitUpdateResult
	err                                  string
	unknown, done, acknowledged          bool
	checking, canceling, cancelRequested bool
}

func (s *targetUpdateOperation) pending() bool { return !s.done && !s.acknowledged }
func (s *targetUpdateOperation) key() string {
	return fmt.Sprintf("update:%s:%s:%d:%d", s.ref.Desktop.ClientID, s.ref.Desktop.InstanceID, s.ref.Desktop.Epoch, s.ref.Sequence)
}
func (a *app) updateFor(g *gitState) *targetUpdateOperation {
	if g == nil {
		return nil
	}
	for i := len(a.targetUpdates) - 1; i >= 0; i-- {
		s := a.targetUpdates[i]
		if s.matchesRepository(g) {
			return s
		}
	}
	return nil
}

func (s *targetUpdateOperation) matchesRepository(g *gitState) bool {
	return s.params.Expected == g.identity || s.params.Expected.CommonDir != "" && s.params.Expected.CommonDir == g.identity.CommonDir
}

func (a *app) holdUpdate(s *targetUpdateOperation, g *gitState) {
	if s.pending() && g.busy == "" && !slices.Contains(s.repos, g) {
		g.busy, g.busyKind, g.busyUpdate, g.updateBranch = s.what, gitUpdate, s, s.params.Branch
		g.cancel = func() { a.cancelUpdate(appL(), s) }
		s.repos = append(s.repos, g)
	}
}

func (a *app) releaseUpdate(s *targetUpdateOperation) {
	for _, g := range s.repos {
		if g.busyUpdate == s {
			g.busy, g.busyKind, g.cancel, g.busyUpdate, g.updateBranch = "", "", nil, nil, ""
			a.gitNext(g)
		}
	}
	s.repos = nil
}
func (a *app) reserveUpdate() bool {
	for {
		used := 0
		for _, s := range a.targetUpdates {
			b, _ := json.Marshal(s.params)
			used += len(b) + len(s.err) + len(s.project) + len(s.workspace) + 1024
			if !s.done {
				used += rpc.GitUpdateResultLimit
			} else {
				b, _ = json.Marshal(s.result)
				used += len(b)
			}
		}
		if len(a.targetUpdates) < gitConsoleMax && used+rpc.GitUpdateResultLimit+rpc.GitUpdateParamsLimit+1024 <= targetFetchBytes {
			return true
		}
		i := slices.IndexFunc(a.targetUpdates, func(s *targetUpdateOperation) bool { return !s.pending() })
		if i < 0 {
			return false
		}
		a.targetUpdates = slices.Delete(a.targetUpdates, i, i+1)
	}
}
func (a *app) updateWritable(v *filesView) bool {
	if !a.fetchWritable(v) || !a.request().mayWrite() {
		return false
	}
	g, s := v.git, a.updateFor(v.git)
	for _, view := range a.files {
		for _, candidate := range view.repos.list {
			if candidate == g || candidate.identity.CommonDir != "" && candidate.identity.CommonDir == g.identity.CommonDir {
				if candidate.busy != "" && (s == nil || candidate.busyUpdate != s) {
					return false
				}
			}
		}
	}
	return s == nil || !s.pending() || s.unknown && !s.checking && !s.canceling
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
		if !a.updateInputsCurrent(target, p) {
			return
		}
		if previous := a.updateFor(v.git); previous != nil && previous.pending() {
			if !previous.unknown {
				return
			}
			a.confirm(what, m.FetchNewBody(), m.BranchUpdate(), func() {
				a.update(func() {
					if !a.updateInputsCurrent(target, p) || !previous.pending() || !previous.unknown || previous.checking || previous.canceling {
						return
					}
					previous.acknowledged = true
					a.releaseUpdate(previous)
					a.executeUpdate(m, target, what, p)
				})
			})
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
	if !a.reserveUpdate() {
		a.err = errtext.Text(errors.New("too many desktop operations are running; retry after they finish"))
		return
	}
	r := target.request
	op, err := r.client.PrepareGitUpdate(p)
	if err != nil {
		a.err = errtext.Text(err)
		return
	}
	s := &targetUpdateOperation{ref: op.Ref(), params: p, project: target.project, workspace: target.workspace, request: r, at: time.Now(), what: what}
	a.targetUpdates = append(a.targetUpdates, s)
	for _, v := range a.files {
		for _, g := range v.repos.list {
			if s.matchesRepository(g) {
				a.holdUpdate(s, g)
			}
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if !r.current() {
			a.update(func() {
				s.done = true
				a.releaseUpdate(s)
			})
			return
		}
		out, err := op.Execute(ctx)
		a.update(func() {
			if s.done || !slices.Contains(a.targetUpdates, s) {
				return
			}
			if err != nil {
				var re *rpc.Error
				s.unknown = !errors.As(err, &re) || re.Code == rpc.CodeOutcomeUnknown
				s.done, s.err = !s.unknown, errtext.Text(err)
				if r.current() {
					a.err = s.err
				}
				if s.done {
					a.releaseUpdate(s)
				}
				return
			}
			a.finishUpdate(s, out, r, m)
		})
	}()
}
func (a *app) finishUpdate(s *targetUpdateOperation, out rpc.GitUpdateResult, r appRequest, m locales.Messages) {
	if s.done || !slices.Contains(a.targetUpdates, s) {
		return
	}
	s.result, s.done, s.unknown = &out, true, false
	defer a.releaseUpdate(s)
	s.err = ""
	if out.Error != nil {
		s.err = errtext.Text(out.Error)
	}
	if s.acknowledged {
		return
	}
	v := a.files[s.params.WorkspaceID]
	if v == nil {
		return
	}
	var g *gitState
	for _, candidate := range v.repos.list {
		if candidate.identity == s.params.Expected {
			g = candidate
			break
		}
	}
	if g == nil || a.updateFor(g) != s {
		return
	}
	// 断线只抑制界面跳转；已完成操作留下的储藏仍属于原仓库，重连后继续显示。
	if left := out.Autostash; left != nil {
		g.autostash, g.autostashConflicts, g.autostashSeen = left.Stash, left.Conflicts, false
	}
	if !r.current() {
		return
	}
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
}
func (a *app) queryUpdate(m locales.Messages, s *targetUpdateOperation) {
	r := a.request()
	if !r.current() || r.client == nil || r.client.Desktop == nil || s.done || s.checking || s.canceling || !slices.Contains(a.targetUpdates, s) {
		return
	}
	s.checking = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := r.client.GitUpdateStatus(ctx, s.ref, s.params)
		a.update(func() {
			s.checking = false
			if s.done || !slices.Contains(a.targetUpdates, s) {
				return
			}
			if err != nil {
				s.err = errtext.Text(err)
				return
			}
			if out.Result != nil {
				a.finishUpdate(s, *out.Result, r, m)
				return
			}
			s.err = ""
			s.unknown = out.Operation.State == "unknown"
			if out.Operation.State == "done" && out.Operation.Error != nil {
				s.done, s.err = true, errtext.Text(out.Operation.Error)
				a.releaseUpdate(s)
			}
		})
	}()
}
func (a *app) cancelUpdate(m locales.Messages, s *targetUpdateOperation) {
	r := a.request()
	if !r.mayWrite() || r.client == nil || r.client.Desktop == nil || !s.pending() || s.checking || s.canceling || !slices.Contains(a.targetUpdates, s) {
		return
	}
	s.canceling = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := r.client.CancelDesktopOperation(ctx, s.ref)
		a.update(func() {
			s.canceling = false
			if s.done || !slices.Contains(a.targetUpdates, s) {
				return
			}
			if err != nil {
				s.err = errtext.Text(err)
				return
			}
			s.unknown, s.cancelRequested = out.State == "unknown", out.State != "unknown"
			if out.State == "done" && r.current() {
				a.queryUpdate(m, s)
			}
		})
	}()
}
func (a *app) updateOperationState(s *targetUpdateOperation) {
	c := ui.Current()
	m, t := L(), c.Theme()
	text := s.what
	switch {
	case s.result != nil:
		if s.result.Status == rpc.GitFetchSucceeded {
			text = m.CommonDone()
		} else {
			text = m.CommonFailed()
		}
	case s.done:
		text = m.CommonFailed()
	case s.unknown:
		text = errtext.Text(errors.New("desktop operation result is no longer available; inspect the current state before trying again"))
	case s.cancelRequested:
		text = m.FetchCancelRequested()
	}
	ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if s.result != nil && s.result.Started && s.result.Status != rpc.GitFetchSucceeded {
		ui.Text(m.FetchPartial()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if s.err != "" {
		ui.Text(s.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !s.done {
		ui.Row().Style(style.Gap(4)).Children(func() {
			ui.Button(m.FetchQuery()).Disabled(!a.targetGitReady() || s.checking || s.canceling).OnClick(func() {
				a.queryUpdate(m, s)
			})
			r := a.request()
			ui.Button(m.CommonCancel()).Disabled(!a.targetGitReady() || r.host != nil && !r.snapshot.Controlled || s.checking || s.canceling || !s.pending()).OnClick(func() {
				a.cancelUpdate(m, s)
			})
		})
	}
}
func (a *app) updateConsole(project string) []gitOpRecord {
	var ops []gitOpRecord
	for _, s := range a.targetUpdates {
		if s.project != project || !s.pending() && s.at.Before(a.state.GitConsoleClearedAt[project]) {
			continue
		}
		var runs []gitx.Run
		if s.result != nil {
			runs = s.result.Logs
		}
		ops = append(ops, gitOpRecord{name: s.what, runs: runs, repeat: 1, since: s.at, update: s})
	}
	return ops
}
func (a *app) updateConsoleRow(s *targetUpdateOperation, day string) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Column().Key(s.key()).Style(style.NoShrink(true)).Children(func() {
		if day != "" {
			ui.Text(day).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16, 4, 16))
		}
		ui.Column().Style(style.Margin(2, 6), style.Padding(6, 8), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(8)).Children(func() {
				ui.Text(s.what).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
				ui.Text(s.workspace).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				ui.Spacer()
				ui.Text(m.AppTimeSeconds(s.at.Local())).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			})
			ui.Text(s.params.Expected.Root).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			a.updateOperationState(s)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if s.result != nil {
				if s.result.LogsTruncated {
					ui.Text(m.FetchLogsTruncated()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				}
				for _, run := range s.result.Logs {
					gitRunRow(run)
				}
			}
		})
	})
}
