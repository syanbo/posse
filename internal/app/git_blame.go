package app

import (
	"context"
	"slices"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (bd *blameDoc) cancelTargetBlame() {
	if bd.repository == nil {
		return
	}
	bd.read.stop()
	bd.resume = bd.resume || bd.loading
	bd.loading = false
	if bd.sel != nil {
		bd.sel.read.stop()
		bd.sel.loading = false
	}
}

func (d *fileDoc) closeBlame() {
	if d.blame != nil {
		d.blame.cancelTargetBlame()
		d.blame = nil
	}
}

func (a *app) targetBlameCurrent(r appRequest, v *filesView, d *fileDoc, bd *blameDoc, g *gitState) bool {
	return a.targetGitCurrent(r, v) && slices.Contains(v.docs, d) && d.blame == bd && v.repoAt(bd.root) == g && bd.repository == g && d.path == bd.path
}

func (a *app) loadTargetBlame(v *filesView, d *fileDoc) {
	if !a.targetGitSession(v) || !slices.Contains(v.docs, d) || d.blame == nil {
		return
	}
	bd := d.blame
	g := v.repoAt(bd.root)
	if g == nil {
		bd.err, bd.request, bd.resume = errtext.Text(errRepoGone), a.request(), false
		return
	}
	if bd.repository != g {
		bd.cancelTargetBlame()
		bd.repository = g
		bd.lines, bd.sel, bd.loaded = nil, nil, false
	}
	r, identity := a.request(), g.identity
	bd.request, bd.loading, bd.resume = r, true, false
	runRepoRead(a, &bd.read, r, g, identity,
		func(ctx context.Context) (rpc.GitBlameResult, error) {
			return r.client.GitBlame(ctx, rpc.GitBlameParams{Path: g.repo, Expected: identity, File: bd.rel})
		},
		func() { bd.loading = false },
		func() bool { return a.targetBlameCurrent(r, v, d, bd, g) },
		func(err error) { bd.err = errtext.Text(err); a.err = bd.err },
		func(out rpc.GitBlameResult) gitx.RepositoryIdentity { return out.Identity },
		func(out rpc.GitBlameResult) {
			bd.lines, bd.loaded, bd.err = out.Lines, true, ""
			bd.hits, bd.hitQ = nil, ""
			if bd.sel != nil && !slices.ContainsFunc(out.Lines, func(l gitx.BlameLine) bool { return l.Hash == bd.sel.info.Hash }) {
				bd.sel.read.stop()
				bd.sel = nil
			}
		},
	)
}

func (a *app) resumeTargetBlame(v *filesView, d *fileDoc) {
	bd := d.blame
	if !a.targetGitReady() {
		bd.cancelTargetBlame()
		return
	}
	if !a.targetGitSession(v) {
		return
	}
	if bd.request.app != nil && !bd.request.current() {
		bd.cancelTargetBlame()
		bd.resume = true
	}
	g := v.repoAt(bd.root)
	if !bd.loading && (bd.resume || g != nil && bd.repository != g || bd.err == "" && !bd.loaded) {
		a.loadTargetBlame(v, d)
	}
	if cv := bd.sel; cv != nil && !cv.loading && cv.files == nil && cv.err == "" {
		a.loadTargetBlameCommit(v, d, cv.info)
	}
}

func (a *app) loadTargetBlameCommit(v *filesView, d *fileDoc, ci gitx.CommitInfo) {
	if !a.targetGitSession(v) || !slices.Contains(v.docs, d) || d.blame == nil {
		return
	}
	bd := d.blame
	g := v.repoAt(bd.root)
	if g == nil || bd.repository != g {
		return
	}
	a.loadTargetCommitView(g, bd.root, &bd.sel, ci, nil, func(r appRequest) bool {
		return a.targetBlameCurrent(r, v, d, bd, g)
	}, false)
}
