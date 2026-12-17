package app

import (
	"context"
	"maps"
	"slices"
	"time"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

// 每类读取独立换代；旧回复只能结束自己的 busy，不能结束后来那轮。
type gitRead struct {
	seq    uint64
	cancel context.CancelFunc
}

func (s *gitRead) stop() {
	s.seq++
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

func (s *gitRead) start(r appRequest) (context.Context, uint64) {
	s.stop()
	ctx, cancel := context.WithTimeout(r.app.windowContext(), 30*time.Second)
	s.cancel = cancel
	// 主机身份也会在心跳线程变化；取消网络读取不等待下一次绘制。
	go func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !r.current() {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, s.seq
}

func (v *filesView) cancelRepoReads(g *gitState) {
	if v.push != nil && v.push.repository == g {
		v.push.invalidateTargetPush()
	}
	v.cancelTargetLogs()
	if v.ch.stash != nil && v.ch.stash.repo == g.repo {
		v.ch.clearStash()
	}
	for _, d := range v.docs {
		d.cancelGitContent()
	}
	g.statusRead.stop()
	g.branchRead.stop()
	g.cancelTargetBase()
}

func (v *filesView) cancelGitReads() {
	if !v.remote {
		return
	}
	if v.push != nil {
		v.push.cancelTargetPush()
	}
	v.cancelTargetLogs()
	v.ch.clearStash()
	v.repos.request = appRequest{}
	v.repos.read.stop()
	v.repos.scanning = false
	v.repos.waiting = nil
	for _, d := range v.docs {
		d.cancelGitContent()
	}
	for _, g := range v.repos.list {
		g.statusRead.stop()
		g.branchRead.stop()
		g.cancelTargetBase()
		g.poll, g.pollAgain = panelPoll{}, false
		g.branches.loading, g.branches.again = false, false
	}
}

func (a *app) targetGitReady() bool {
	r := a.request()
	return r.current() && r.client != nil && r.client.Desktop != nil
}

func (a *app) targetGitSession(v *filesView) bool {
	if !a.targetGitReady() || a.files[v.wsID] != v {
		return false
	}
	if v.repos.request.app == nil || !v.repos.request.current() {
		v.cancelGitReads()
		v.repos.request = a.request()
		v.repos.scanned = false
		v.repos.scanAt = time.Time{}
	}
	return true
}

func (a *app) targetGitCurrent(r appRequest, v *filesView) bool {
	return r.current() && a.files[v.wsID] == v
}

func (a *app) scanTargetRepos(v *filesView) {
	if !a.targetGitSession(v) || v.repos.scanning {
		return
	}
	rs, r := &v.repos, a.request()
	rs.scanning = true
	path, single := v.root, a.projectSingleRepo(v)
	runGitReadWith(a, &rs.read, r, func() {},
		func(ctx context.Context) (rpc.GitDiscoverResult, error) {
			return r.client.GitDiscover(ctx, rpc.GitDiscoverParams{Path: path, SingleRepo: single})
		},
		func(out rpc.GitDiscoverResult, err error) {
			rs.scanning = false
			if !a.targetGitCurrent(r, v) || v.root != path {
				return
			}
			rs.scanAt = time.Now()
			if err != nil {
				rs.err = errtext.Text(err)
				a.showErr(rs.err)
				a.markDirty()
				return
			}
			prev := rs.err
			rs.err = ""
			a.clearErr(prev)
			wasScanned := rs.scanned
			oldPartial, oldSingle, oldRealRoot := rs.partial, rs.single, v.realRoot
			old, oldGit := rs.list, v.git
			hadWaiting := len(rs.waiting) > 0
			metaChanged := false
			list := make([]*gitState, 0, len(out.Repos))
			for _, repo := range out.Repos {
				g := v.repoAt(repo.Root)
				if g == nil || g.identity != repo.Identity {
					g = &gitState{v: v, repo: repo.Root, identity: repo.Identity}
					metaChanged = true
				}
				if op := a.workspaceMergeFor(g); op != nil && op.pending() {
					a.holdWorkspaceMerge(op, g)
				}
				if op := a.historyFor(g); op != nil && op.pending() {
					a.holdHistory(op, g)
				}
				if op := a.integrateFor(g); op != nil && op.pending() {
					a.holdIntegrate(op, g)
				}
				if g.real != repo.Real || !slices.Equal(g.aliases, repo.Aliases) {
					metaChanged = true
				}
				g.real, g.aliases, g.marksOf = repo.Real, repo.Aliases, nil
				list = append(list, g)
			}
			for _, g := range old {
				if !slices.Contains(list, g) {
					v.cancelRepoReads(g)
				}
			}
			rs.list, rs.scanned, rs.partial, rs.single = list, true, out.Partial, single
			v.realRoot = out.RealPath
			rs.marksOf, rs.marks = nil, nil
			if len(list) == 0 {
				a.useRepo(v, rs.none)
			} else if !slices.Contains(list, v.git) {
				a.useRepo(v, a.defaultRepo(v))
			}
			waiting := rs.waiting
			rs.waiting = nil
			for _, fn := range waiting {
				fn()
			}
			if !wasScanned || metaChanged || hadWaiting || prev != "" ||
				oldPartial != rs.partial || oldSingle != rs.single || oldRealRoot != v.realRoot ||
				oldGit != v.git || !slices.Equal(old, list) {
				a.markDirty()
			} else if curW := a.workspace(v.wsID); curW != nil && !curW.Missing && a.selected == v.wsID && a.files[v.wsID] == v {
				a.tickWorkspaceRepos(v.wsID)
			}
		},
	)
}

func (a *app) targetGitIdentity(g *gitState, identity gitx.RepositoryIdentity) bool {
	if g.identity == identity {
		return true
	}
	v := g.v
	v.cancelRepoReads(g)
	next := &gitState{v: v, repo: g.repo, real: g.real, aliases: g.aliases, identity: identity}
	for i, old := range v.repos.list {
		if old == g {
			v.repos.list[i] = next
		}
	}
	if v.git == g {
		a.useRepo(v, next)
	}
	v.repos.scanned = false
	// 身份变化比已在途的发现更新；不能让那份旧列表把仓库再换回去。
	v.repos.read.stop()
	v.repos.scanning = false
	a.err = errtext.Text(gitx.ErrRepositoryChanged)
	a.scanTargetRepos(v)
	return false
}

func (a *app) pollTargetRepo(g *gitState, full bool) {
	v := g.v
	if !a.targetGitSession(v) || v.repoAt(g.repo) != g || g.repo == "" {
		g.poll.busy = false
		return
	}
	r, root, identity := a.request(), g.repo, g.identity
	g.poll.busy = true
	runRepoReadWith(a, &g.statusRead, r, func() {}, g, identity,
		func(ctx context.Context) (rpc.GitStatusResult, error) {
			return r.client.GitStatus(ctx, rpc.GitStatusParams{Path: root, Full: full})
		},
		func() {
			g.poll.done()
			g.pollLight = false
			if g.pollAgain {
				g.pollAgain = false
				g.poll.at = time.Time{}
			}
		},
		func() bool { return a.targetGitCurrent(r, v) && v.repoAt(root) == g },
		func(err error) {
			msg := errtext.Text(err)
			if g.err != msg {
				g.err = msg
				a.showErr(g.err)
				a.markDirty()
			}
			a.scheduleRepoPoll(g)
		},
		func(out rpc.GitStatusResult) gitx.RepositoryIdentity {
			prev := g.err
			g.err = ""
			if prev != "" {
				a.clearErr(prev)
				a.markDirty()
			}
			return out.Identity
		},
		func(out rpc.GitStatusResult) {
			defer a.scheduleRepoPoll(g)
			out.Status.Entries = slices.DeleteFunc(out.Status.Entries, func(e gitx.Entry) bool { return v.nestedEntry(g, e) })
			old := g.status
			oldLight := g.statusLight
			oldHead := g.head
			oldStashes := g.stashes
			statusChanged := !sameGitStatus(old, out.Status)
			headChanged := full && !maps.Equal(oldHead, out.Head)
			stashesChanged := full && !slices.Equal(oldStashes, out.Stashes)
			g.status, g.statusLight, g.upgradeDue = out.Status, !full, !full
			if full {
				g.head, g.stashes = out.Head, out.Stashes
			}
			changed := statusChanged || headChanged || stashesChanged || oldLight != g.statusLight || g.rows == nil
			if changed {
				g.rows = changeRows(g, g.status, g.stashes)
			}
			a.targetGitChanged(g, old)
			if !changed {
				return
			}
			branchChanged := old == nil || (out.Status != nil && old.Head != out.Status.Head)
			branchPopOpen := a.branchPop != nil && a.branchPop.ws == g.v.wsID
			if branchChanged || branchPopOpen {
				a.markDirty()
			} else {
				a.markFilesDirty()
			}
		},
	)
}

func (a *app) loadTargetBranches(g *gitState) {
	v := g.v
	if !a.targetGitSession(v) || v.repoAt(g.repo) != g || g.repo == "" {
		return
	}
	r, root, identity := a.request(), g.repo, g.identity
	g.branches.loading = true
	runRepoRead(a, &g.branchRead, r, g, identity,
		func(ctx context.Context) (rpc.GitBranchesResult, error) {
			return r.client.GitBranches(ctx, rpc.GitBranchesParams{Path: root})
		},
		func() { g.branches.loading = false; g.branches.at = time.Now() },
		func() bool { return a.targetGitCurrent(r, v) && v.repoAt(root) == g },
		func(err error) { a.err = errtext.Text(err) },
		func(out rpc.GitBranchesResult) gitx.RepositoryIdentity { return out.Identity },
		func(out rpc.GitBranchesResult) {
			if out.Branches == nil {
				out.Branches = []gitx.Branch{}
			}
			g.branches.list, g.branches.recent, g.branches.tags = out.Branches, out.Recent, out.Tags
		},
	)
}

func statusBranch(g *gitState) string {
	if g == nil || g.status == nil {
		return ""
	}
	if g.status.Head != "" {
		return g.status.Head
	}
	return g.status.Commit[:min(8, len(g.status.Commit))]
}

func (a *app) rejectTargetGit(g *gitState, op gitOp) bool {
	if a.remoteHost() || g.v != nil && g.v.remote {
		op.fail(a, errtext.Text(targetFileError("git.write")))
		return true
	}
	return !a.request().mayWrite()
}
