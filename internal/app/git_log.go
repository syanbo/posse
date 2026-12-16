package app

import (
	"context"
	"slices"
	"strings"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (ld *logDoc) cancelTargetLog() {
	ld.read.stop()
	ld.gen++
	ld.filterGen++
	ld.resume = ld.resume || ld.loading || ld.filterPending
	ld.loading = false
	if ld.commit != nil {
		ld.commit.read.stop()
		ld.commit.loading = false
	}
	if ld.hist != nil {
		ld.hist.read.stop()
		ld.hist.loading = false
		if ld.hist.diff != nil {
			ld.hist.diff.cancelGitContent()
		}
	}
}

func (v *filesView) cancelTargetLogs() {
	for _, d := range v.logs {
		d.log.cancelTargetLog()
	}
	v.logOpening = false
}

func (v *filesView) ownsGitContent(d *fileDoc) bool {
	if v.push != nil && v.push.detail == d || slices.Contains(v.docs, d) {
		return true
	}
	for _, log := range v.logs {
		if log.log.hist != nil && log.log.hist.diff == d {
			return true
		}
	}
	return false
}

func (a *app) targetLogCurrent(r appRequest, v *filesView, d *fileDoc, g *gitState) bool {
	return a.targetGitCurrent(r, v) && slices.Contains(v.logs, d) && d.log.root == g.repo && v.repoAt(g.repo) == g && d.log.repository == g
}

func (a *app) readTargetLog(v *filesView, d *fileDoc, more bool, limit int, follow bool) {
	if !a.targetGitSession(v) || !slices.Contains(v.logs, d) {
		return
	}
	ld := d.log
	g := v.repoAt(ld.root)
	if g == nil {
		ld.err, d.kind = errtext.Text(errRepoGone), docLog
		return
	}
	if ld.repository != g {
		ld.cancelTargetLog()
		ld.repository = g
		ld.commits, ld.graph, ld.commit, ld.picked, ld.anchor, ld.hist = nil, nil, nil, nil, "", nil
		ld.baseline, ld.nextSkip, ld.more = "", 0, false
		more = false
	}
	if ld.resume && ld.filterPending {
		ld.filter.Text, ld.filter.Author = ld.text, ld.author
		ld.filterPending = false
		// 这次是把没读完的筛选套上，不是引用变了。refsChanged 也会进这里，不能跟着跳到新列表第一条。
		follow = false
	}
	f := ld.filter
	f.Branches = slices.Clone(f.Branches)
	if ld.head {
		f.Branches = []string{"HEAD"}
		if g.status != nil && g.status.Head != "" {
			f.Branches = []string{"refs/heads/" + g.status.Head}
		}
	}
	// 旧列表在筛选失败后仍显示，不能把新条件的下一页接到旧条件上。
	if more && (ld.baseline == "" || !sameLogFilter(f, ld.loadedFilter)) {
		more = false
	}
	r, identity := a.request(), g.identity
	ld.gen++
	gen := ld.gen
	ld.loading, ld.resume = true, false
	skip, baseline := 0, ""
	if more {
		skip, baseline = ld.nextSkip, ld.baseline
	}
	params := rpc.GitLogParams{Path: g.repo, Expected: identity, Filter: f, Skip: skip, Limit: min(limit, 1000), Baseline: baseline}
	type logBatch struct {
		commits []gitx.CommitInfo
		out     rpc.GitLogResult
	}
	runGitRead(a, &ld.read, r,
		func(ctx context.Context) (logBatch, error) {
			var batch logBatch
			// 刷新已展开的多页时整批成功才替换，任何一页失败都保留旧列表。
			for {
				out, err := r.client.GitLog(ctx, params)
				if err != nil {
					return batch, err
				}
				batch.out = out
				batch.commits = append(batch.commits, out.Commits...)
				if more || !out.HasMore || len(batch.commits) >= limit {
					return batch, nil
				}
				params.Skip, params.Baseline, params.Limit = out.NextSkip, out.Baseline, min(limit-len(batch.commits), 1000)
			}
		},
		func(batch logBatch, err error) {
			if ld.gen != gen {
				return
			}
			ld.loading = false
			if !a.targetLogCurrent(r, v, d, g) || g.identity != identity {
				ld.again = false
				return
			}
			if a.logCatchUp(v, d) {
				return
			}
			d.kind = docLog
			if err != nil {
				ld.err = errtext.Text(err)
				a.err = ld.err
				return
			}
			out := batch.out
			if !a.targetGitIdentity(g, out.Identity) {
				return
			}
			ld.err, ld.head = "", false
			ld.filter.Branches, ld.loadedFilter = f.Branches, f
			ld.baseline, ld.nextSkip, ld.more = out.Baseline, out.NextSkip, out.HasMore
			prevTip := ""
			if !more && len(ld.commits) > 0 {
				prevTip = ld.commits[0].Hash
			}
			if more {
				ld.commits = append(ld.commits, batch.commits...)
			} else {
				ld.commits = batch.commits
			}
			ld.graph = nil
			if f.Author == "" && strings.TrimSpace(f.Text) == "" && f.Path == "" {
				ld.graph = buildGraph(ld.commits)
			}
			if ld.hist != nil && !containsCommit(ld.commits, ld.hist.sel) {
				ld.hist.read.stop()
				ld.hist.loading, ld.hist.resolved, ld.hist.err = false, false, ""
				if ld.hist.diff != nil {
					ld.hist.diff.cancelGitContent()
				}
				ld.hist.sel, ld.hist.diff = "", nil
			}
			if ld.commit != nil && len(ld.commit.commits) > 1 {
				a.reconcileMultiSelection(ld.root, ld.commits, &ld.picked, &ld.anchor, &ld.commit)
			} else if ld.commit != nil && !containsCommit(ld.commits, ld.commit.info.Hash) {
				ld.commit.read.stop()
				ld.commit, ld.picked, ld.anchor = nil, nil, ""
			}
			if follow {
				a.followLogTip(v, d, prevTip)
			}
			if ld.jump != "" && more {
				a.jumpToCommit(v, d, ld.jump)
			} else {
				ld.jump = ""
			}
		},
	)
}

// followTargetDiffTip 把远端开着的、对着旧顶端提交的 diff 换成新提交里的同一个文件。
func (a *app) followTargetDiffTip(v *filesView, src, doc *fileDoc, info gitx.CommitInfo, prev string) {
	if !a.targetGitSession(v) || doc.diff == nil {
		return
	}
	g, w := v.repoAt(doc.diff.root), a.workspace(v.wsID)
	if g == nil || w == nil {
		return
	}
	r, identity, rel, root := a.request(), g.identity, doc.diff.rel, doc.diff.root
	runTargetCall(a,
		func(ctx context.Context) (rpc.GitCommitFilesResult, error) {
			return r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: info.Hash})
		},
		func(out rpc.GitCommitFilesResult, err error) {
			if !diffStillOpen(v, doc, prev, rel) || g.identity != identity || err != nil || !a.targetGitIdentity(g, out.Identity) {
				return
			}
			if src != nil && slices.Contains(v.logs, src) && src.log != nil && len(src.log.commits) > 0 && src.log.commits[0].Hash != info.Hash {
				a.followLogTip(v, src, prev)
				return
			}
			base := out.DiffBase
			cv := &commitView{root: root, info: out.Commit, files: out.Files, diffBase: &base}
			specs := cv.diffSpecs()
			for _, s := range specs {
				if s.rel == rel {
					a.reopenDiff(w, v, s, specs, true)
					return
				}
			}
		},
	)
}

func sameLogFilter(a, b gitx.LogFilter) bool {
	return a.Path == b.Path && a.Text == b.Text && a.Author == b.Author && slices.Equal(a.Branches, b.Branches)
}

func (a *app) selectTargetCommit(root string, holder **commitView, ci gitx.CommitInfo) {
	if ps := a.push; ps != nil && ps.remote && ps.root == root && &ps.commit == holder {
		a.loadTargetPushCommit(ps, ci)
		return
	}
	for _, v := range a.files {
		for _, d := range v.docs {
			if d.comp != nil && &d.comp.commit == holder && d.comp.root == root {
				a.loadTargetCompareCommit(v, d, ci)
				return
			}
			if d.blame != nil && &d.blame.sel == holder && d.blame.root == root {
				a.loadTargetBlameCommit(v, d, ci)
				return
			}
		}
		for _, d := range v.logs {
			if &d.log.commit == holder && d.log.root == root {
				a.loadTargetCommit(v, d, ci)
				return
			}
		}
	}
	a.targetFileUnsupported("git.commitFiles")
}

func (a *app) selectTargetCommits(root string, holder **commitView, commits []gitx.CommitInfo, focus gitx.CommitInfo) {
	if ps := a.push; ps != nil && ps.remote && ps.root == root && &ps.commit == holder {
		a.loadTargetPushCommits(ps, commits, focus)
		return
	}
	for _, v := range a.files {
		for _, d := range v.docs {
			if d.comp != nil && &d.comp.commit == holder && d.comp.root == root {
				a.loadTargetCompareCommits(v, d, commits, focus)
				return
			}
		}
		for _, d := range v.logs {
			if &d.log.commit == holder && d.log.root == root {
				a.loadTargetLogCommits(v, d, commits, focus)
				return
			}
		}
	}
	a.targetFileUnsupported("git.commitFiles")
}

func (a *app) loadTargetLogCommits(v *filesView, d *fileDoc, commits []gitx.CommitInfo, focus gitx.CommitInfo) {
	if !a.targetGitSession(v) || !slices.Contains(v.logs, d) {
		return
	}
	ld := d.log
	g := v.repoAt(ld.root)
	if g == nil || ld.repository != g {
		return
	}
	a.loadTargetCommitsView(g, g.repo, &ld.commit, commits, focus, nil, func(r appRequest) bool {
		return a.targetLogCurrent(r, v, d, g)
	})
}

func (a *app) loadTargetCommit(v *filesView, d *fileDoc, ci gitx.CommitInfo) {
	if !a.targetGitSession(v) || !slices.Contains(v.logs, d) {
		return
	}
	ld := d.log
	g := v.repoAt(ld.root)
	if g == nil || ld.repository != g {
		return
	}
	a.loadTargetCommitView(g, g.repo, &ld.commit, ci, nil, func(r appRequest) bool {
		return a.targetLogCurrent(r, v, d, g)
	}, true)
}

func (a *app) resumeTargetLog(v *filesView, d *fileDoc) {
	if !a.targetGitSession(v) {
		return
	}
	ld := d.log
	if ld.repository != v.repoAt(ld.root) || ld.resume || d.kind == docLoading && !ld.loading {
		// 筛选还没读完被打断时，恢复是换筛选，不是引用变了，不能跟着跳到新列表的第一条
		if ld.filterPending {
			a.loadLog(v, d, false)
		} else {
			a.reloadLog(v, d)
		}
	}
	if cv := ld.commit; cv != nil && cv.files == nil && cv.err == "" && !cv.loading {
		if len(cv.commits) > 1 {
			a.loadTargetLogCommits(v, d, cv.commits, cv.info)
		} else {
			a.loadTargetCommit(v, d, cv.info)
		}
	}
	if h := ld.hist; h != nil && !h.resolved && !h.loading && h.err == "" && h.sel != "" {
		a.retryTargetHistory(v, d)
	}
	if ld.hist != nil && ld.hist.resolved && ld.hist.diff != nil {
		if hd := ld.hist.diff; !hd.diff.loading && !hd.diff.loaded && hd.err == "" {
			a.loadDiff(v, hd)
		}
	}
}

func (cv *commitView) diffSpecs() []diffSpec {
	if cv.multiSpecs != nil {
		return cv.multiSpecs
	}
	specs := commitSpecs(cv.root, cv.info, cv.files)
	if cv.diffBase != nil {
		for i := range specs {
			if cv.files[i].Status != 'A' {
				specs[i].oldRev = *cv.diffBase
			}
		}
	}
	return specs
}

func (a *app) retryTargetHistory(v *filesView, d *fileDoc) {
	for _, ci := range d.log.commits {
		if ci.Hash == d.log.hist.sel {
			a.selectHistory(v, d, ci)
			return
		}
	}
}

func (a *app) loadTargetHistory(v *filesView, d *fileDoc, ci gitx.CommitInfo, hd *fileDoc) {
	if !a.targetGitSession(v) || !slices.Contains(v.logs, d) {
		return
	}
	ld, h := d.log, d.log.hist
	g := v.repoAt(ld.root)
	if g == nil || ld.repository != g {
		return
	}
	r, identity := a.request(), g.identity
	h.loading, h.resolved, h.err = true, false, ""
	runRepoRead(a, &h.read, r, g, identity,
		func(ctx context.Context) (rpc.GitCommitFilesResult, error) {
			return r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: ci.Hash})
		},
		func() { h.loading = false },
		func() bool { return a.targetLogCurrent(r, v, d, g) && ld.hist == h && h.sel == ci.Hash },
		func(err error) { h.err = errtext.Text(err); a.err = h.err },
		func(out rpc.GitCommitFilesResult) gitx.RepositoryIdentity { return out.Identity },
		func(out rpc.GitCommitFilesResult) {
			hd.diff.oldRev = out.DiffBase
			for _, f := range out.Files {
				if f.Path == ld.filter.Path {
					hd.diff.orig = f.Orig
					if f.Status == 'A' {
						hd.diff.oldRev = ""
					}
					break
				}
			}
			h.resolved, h.diff = true, hd
			a.loadDiff(v, hd)
		},
	)
}
