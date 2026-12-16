package app

import (
	"context"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (ps *pushState) clearDetail() {
	// 代数只增不减。清回 0 之后下一次又从 1 开始，路上的旧回调会对上新代数，把新的跟随清掉。
	ps.followFrom = ""
	if ps.detail != nil {
		ps.detail.cancelGitContent()
		ps.detail = nil
	}
}

func (ps *pushState) cancelTargetPush() {
	if !ps.remote {
		return
	}
	ps.read.stop()
	ps.resume = ps.resume || ps.loading || ps.waiting
	ps.loading, ps.waiting = false, false
	if ps.commit != nil {
		ps.commit.read.stop()
		ps.commit.loading = false
	}
	if ps.detail != nil {
		ps.detail.cancelGitContent()
	}
}

func (ps *pushState) invalidateTargetPush() {
	ps.cancelTargetPush()
	ps.clearDetail()
	ps.commit, ps.picked, ps.anchor, ps.preview, ps.plan, ps.loaded = nil, nil, "", nil, gitx.PushPlan{}, false
	ps.resume = true
}

func (a *app) closePush(ps *pushState) {
	ps.cancelTargetPush()
	ps.clearDetail()
	if ps.view != nil && ps.view.push == ps {
		ps.view.push = nil
	}
	if a.push == ps {
		a.push = nil
	}
}

func (a *app) openTargetPush(w *workspace, branch string) {
	if !a.targetGitReady() {
		a.targetFileUnsupported("git.pushPreview")
		return
	}
	if a.push != nil {
		a.closePush(a.push)
	}
	v := a.filesFor(w)
	ps := &pushState{ws: w.ID, branch: branch, followHead: branch == "", remote: true, view: v}
	a.push, v.push = ps, ps
	a.pushBox.reset()
	a.prepareTargetPush(ps)
}

func (a *app) prepareTargetPush(ps *pushState) {
	v := ps.view
	if a.push != ps || !a.targetGitSession(v) {
		return
	}
	r := a.request()
	ps.request, ps.waiting = r, true
	a.withRepos(v, func() {
		if a.push != ps || v.push != ps || !ps.waiting || !r.current() {
			return
		}
		ps.waiting = false
		if ps.root == "" {
			ps.root = v.git.repo
			if ps.root == "" {
				ps.err, ps.resume = errtext.Text(errRepoGone), false
				return
			}
		}
		a.loadTargetPush(ps)
	})
}

func (a *app) targetPushCurrent(r appRequest, ps *pushState, g *gitState) bool {
	v := ps.view
	return a.push == ps && a.targetGitCurrent(r, v) && v.push == ps && v.repoAt(ps.root) == g && ps.repository == g
}

func (a *app) loadTargetPush(ps *pushState) {
	v := ps.view
	if a.push != ps || !a.targetGitSession(v) || v.push != ps {
		return
	}
	if ps.root == "" || !v.repos.scanned {
		a.prepareTargetPush(ps)
		return
	}
	g := v.repoAt(ps.root)
	if g == nil || g.repo == "" {
		ps.invalidateTargetPush()
		ps.repository = nil
		ps.err, ps.resume, ps.request = errtext.Text(errRepoGone), false, a.request()
		return
	}
	if ps.repository != g {
		ps.invalidateTargetPush()
		ps.repository = g
	}
	r, identity, branch, follow := a.request(), g.identity, ps.branch, ps.followHead
	ps.request, ps.loading, ps.resume = r, true, false
	type pushFetchOut struct {
		out             rpc.GitPushPreviewResult
		branch          string
		detached        bool
		changedIdentity *gitx.RepositoryIdentity
	}
	runGitRead(a, &ps.read, r,
		func(ctx context.Context) (pushFetchOut, error) {
			res := pushFetchOut{branch: branch}
			if follow {
				status, err := r.client.GitStatus(ctx, rpc.GitStatusParams{Path: g.repo})
				if err != nil {
					return res, err
				}
				if status.Identity != identity {
					res.changedIdentity = &status.Identity
					return res, gitx.ErrRepositoryChanged
				}
				res.branch = status.Status.Head
				res.detached = res.branch == ""
				if res.detached {
					return res, nil
				}
			}
			out, err := r.client.GitPushPreview(ctx, rpc.GitPushPreviewParams{Path: g.repo, Expected: identity, Branch: res.branch, Limit: 500})
			res.out = out
			return res, err
		},
		func(res pushFetchOut, err error) {
			ps.loading = false
			if !a.targetPushCurrent(r, ps, g) || g.identity != identity || ps.pushing {
				return
			}
			if res.changedIdentity != nil {
				a.targetGitIdentity(g, *res.changedIdentity)
				return
			}
			if res.branch != ps.branch {
				ps.clearDetail()
				if ps.commit != nil {
					ps.commit.read.stop()
				}
				ps.plan, ps.preview, ps.commit, ps.picked, ps.anchor, ps.loaded = gitx.PushPlan{}, nil, nil, nil, "", false
				ps.branch = res.branch
			}
			if res.detached {
				ps.err = appL().CompareDetachedPush()
				return
			}
			if err != nil {
				ps.err = errtext.Text(err)
				a.err = ps.err
				return
			}
			out := res.out
			if !a.targetGitIdentity(g, out.Identity) {
				return
			}
			prevTip := ""
			if len(ps.plan.Commits) > 0 {
				prevTip = ps.plan.Commits[0].Hash
			}
			if ps.preview != nil && pushTargetChanged(ps.preview, ps.plan, out.PushPreviewRead) {
				ps.clearDetail()
				if ps.commit != nil {
					ps.commit.read.stop()
				}
				ps.commit, ps.picked, ps.anchor = nil, nil, ""
			}
			ps.preview, ps.plan, ps.loaded, ps.err = &out.PushPreviewRead, out.Plan, true, ""
			ps.previewIdentity = out.Identity
			a.followPushTip(ps, prevTip)
		},
	)
}

// pushTargetChanged 是推送目标变了（远端、跟踪分支或它的提交），本地分支自己往前走不算。
// 预览基线把全部引用都算进去，只看它的话本地顶端一动就会把详情清掉，跟随就走不到。
func pushTargetChanged(prev *gitx.PushPreviewRead, plan gitx.PushPlan, next gitx.PushPreviewRead) bool {
	return plan.Remote != next.Plan.Remote || plan.RemoteBranch != next.Plan.RemoteBranch || prev.TrackingRef != next.TrackingRef || prev.TrackingOID != next.TrackingOID || prev.TrackingMissing != next.TrackingMissing
}

func (a *app) resumeTargetPush(ps *pushState) {
	if !a.targetGitReady() {
		ps.cancelTargetPush()
		ps.resume = true
		return
	}
	if ps.request.app != nil && !ps.request.current() {
		ps.cancelTargetPush()
		ps.resume = true
	}
	if !a.targetGitSession(ps.view) {
		return
	}
	ps.request = a.request()
	if ps.waiting {
		if !ps.view.repos.scanning && !ps.view.repos.scanned {
			ps.waiting, ps.resume, ps.err = false, false, a.err
		}
		return
	}
	if ps.root == "" {
		if !ps.waiting && ps.err == "" {
			a.prepareTargetPush(ps)
		}
		return
	}
	if !ps.loading && (ps.resume || ps.repository != ps.view.repoAt(ps.root) || !ps.loaded && ps.err == "") {
		a.loadTargetPush(ps)
	}
	if cv := ps.commit; cv != nil && !cv.loading && cv.files == nil && cv.err == "" {
		if len(cv.commits) > 1 {
			a.loadTargetPushCommits(ps, cv.commits, cv.info)
		} else {
			a.loadTargetPushCommit(ps, cv.info)
		}
	}
	if d := ps.detail; d != nil && !d.diff.loading && !d.diff.loaded && d.err == "" {
		a.loadDiff(ps.view, d)
	}
}

func (a *app) loadTargetPushCommit(ps *pushState, ci gitx.CommitInfo) {
	v := ps.view
	if a.push != ps || !a.targetGitSession(v) || v.push != ps || ps.repository != v.repoAt(ps.root) {
		return
	}
	g := ps.repository
	a.loadTargetCommitView(g, ps.root, &ps.commit, ci, ps.clearDetail, func(r appRequest) bool {
		return a.targetPushCurrent(r, ps, g)
	}, false)
}

func (a *app) loadTargetPushCommits(ps *pushState, commits []gitx.CommitInfo, focus gitx.CommitInfo) {
	v := ps.view
	if a.push != ps || !a.targetGitSession(v) || v.push != ps || ps.repository != v.repoAt(ps.root) {
		return
	}
	g := ps.repository
	a.loadTargetCommitsView(g, ps.root, &ps.commit, commits, focus, ps.clearDetail, func(r appRequest) bool {
		return a.targetPushCurrent(r, ps, g)
	})
}

// retargetTargetPushDetail 把远端推送预览右边的 diff 换成新提交里的同一个文件。
func (a *app) retargetTargetPushDetail(ps *pushState, v *filesView, info gitx.CommitInfo, rel string) {
	if !a.targetGitSession(v) || a.push != ps || v.push != ps {
		return
	}
	g := v.repoAt(ps.root)
	if g == nil || ps.repository != g {
		return
	}
	r, identity := a.request(), g.identity
	prev := ""
	if ps.detail != nil && ps.detail.diff != nil {
		prev = ps.detail.diff.newRev
	}
	ps.followGen++
	gen, seq := ps.followGen, ps.read.seq
	ps.followFrom = prev
	runTargetCall(a,
		func(ctx context.Context) (rpc.GitCommitFilesResult, error) {
			return r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: info.Hash})
		},
		func(out rpc.GitCommitFilesResult, err error) {
			if a.push != ps || ps.followGen != gen {
				return
			}
			if ps.pushing || ps.followFrom != prev || g.identity != identity || ps.detail == nil || ps.detail.diff == nil || ps.detail.diff.rel != rel || ps.detail.diff.newRev != prev {
				ps.followFrom = ""
				return
			}
			if ps.read.seq != seq {
				return
			}
			ps.followFrom = ""
			if err != nil || !a.targetGitIdentity(g, out.Identity) {
				return
			}
			base := out.DiffBase
			ps.commit = &commitView{info: out.Commit, root: ps.root, files: out.Files, diffBase: &base}
			ps.picked, ps.anchor = nil, out.Commit.Hash
			for i, f := range out.Files {
				if f.Path == rel {
					a.pushShow(v, ps, i, true)
					return
				}
			}
			ps.clearDetail()
		},
	)
}
