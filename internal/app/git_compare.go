package app

import (
	"context"
	"slices"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (cd *compareDoc) cancelTargetCompare() {
	if cd.repository == nil {
		return
	}
	cd.read.stop()
	cd.resume = cd.resume || cd.loading
	cd.loading = false
	if cd.commit != nil {
		cd.commit.read.stop()
		cd.commit.loading = false
	}
}

func (a *app) targetCompareCurrent(r appRequest, v *filesView, d *fileDoc, cd *compareDoc, g *gitState) bool {
	return a.targetGitCurrent(r, v) && slices.Contains(v.docs, d) && d.comp == cd && v.repoAt(cd.root) == g && cd.repository == g
}

func (a *app) loadTargetCompare(v *filesView, d *fileDoc) {
	if !a.targetGitSession(v) || !slices.Contains(v.docs, d) || d.comp == nil || d.comp.files {
		return
	}
	cd := d.comp
	g := v.repoAt(cd.root)
	if g == nil {
		cd.err, cd.request, cd.resume = errtext.Text(errRepoGone), a.request(), false
		return
	}
	if cd.repository != g {
		cd.cancelTargetCompare()
		cd.repository = g
		cd.onlyOther, cd.onlyCur, cd.commit, cd.picked = nil, nil, nil, nil
		cd.otherOID, cd.curOID = "", ""
		cd.moreOther, cd.moreCur, cd.loaded = false, false, false
	}
	r, identity, other, cur := a.request(), g.identity, cd.other, cd.cur
	cd.request, cd.loading, cd.resume = r, true, false
	runRepoRead(a, &cd.read, r, g, identity,
		func(ctx context.Context) (rpc.GitCompareResult, error) {
			return r.client.GitCompare(ctx, rpc.GitCompareParams{Path: g.repo, Expected: identity, Current: cur, Other: other, Limit: 1000})
		},
		func() { cd.loading = false },
		func() bool { return a.targetCompareCurrent(r, v, d, cd, g) && cd.other == other && cd.cur == cur },
		func(err error) { cd.err = errtext.Text(err); a.err = cd.err },
		func(out rpc.GitCompareResult) gitx.RepositoryIdentity { return out.Identity },
		func(out rpc.GitCompareResult) {
			prevOther, prevCur := cd.otherOID, cd.curOID
			cd.onlyOther, cd.onlyCur = out.OnlyOther, out.OnlyCurrent
			cd.otherOID, cd.curOID = out.OtherOID, out.CurrentOID
			cd.moreOther, cd.moreCur = out.MoreOther, out.MoreCurrent
			cd.loaded, cd.err, d.kind = true, "", docCompare
			contains := func(hash string) bool {
				has := func(ci gitx.CommitInfo) bool { return ci.Hash == hash }
				return slices.ContainsFunc(cd.onlyOther, has) || slices.ContainsFunc(cd.onlyCur, has)
			}
			cd.picked = slices.DeleteFunc(cd.picked, func(h string) bool { return !contains(h) })
			if cd.commit != nil && len(cd.commit.commits) <= 1 && !contains(cd.commit.info.Hash) {
				moved := cd.commit.info.Hash == prevOther && cd.otherOID != prevOther || cd.commit.info.Hash == prevCur && cd.curOID != prevCur
				if !moved {
					cd.commit.read.stop()
					cd.commit = nil
				}
			}
			a.followCompareDiffs(v, d, prevOther, prevCur)
		},
	)
}

func (a *app) resumeTargetCompare(v *filesView, d *fileDoc) {
	cd := d.comp
	if !a.targetGitReady() {
		cd.cancelTargetCompare()
		return
	}
	if !a.targetGitSession(v) {
		return
	}
	if cd.request.app != nil && !cd.request.current() {
		cd.cancelTargetCompare()
		cd.resume = true
	}
	g := v.repoAt(cd.root)
	if !cd.loading && (cd.resume || g != nil && cd.repository != g || cd.err == "" && !cd.loaded) {
		a.loadCompare(v, d)
	}
	if cv := cd.commit; cv != nil && !cv.loading && cv.files == nil && cv.err == "" {
		if len(cv.commits) > 1 {
			a.loadTargetCompareCommits(v, d, cv.commits, cv.info)
		} else {
			a.loadTargetCompareCommit(v, d, cv.info)
		}
	}
}

func (a *app) swapTargetCompare(v *filesView, d *fileDoc) {
	cd := d.comp
	pending := cd.loading || cd.resume
	cd.cancelTargetCompare()
	cd.other, cd.cur = cd.cur, cd.other
	cd.otherOID, cd.curOID = cd.curOID, cd.otherOID
	cd.onlyOther, cd.onlyCur = cd.onlyCur, cd.onlyOther
	cd.moreOther, cd.moreCur = cd.moreCur, cd.moreOther
	cd.listOther, cd.listCur = cd.listCur, cd.listOther
	cd.queryOther, cd.queryCur = cd.queryCur, cd.queryOther
	d.path = compareKey(cd.root, cd.other, cd.cur, false)
	if pending {
		a.loadTargetCompare(v, d)
	}
}

// followTargetCompareDiff 把远端比较里开着的、对着旧顶端的 diff 换成新顶端里的同一个文件。
func (a *app) followTargetCompareDiff(v *filesView, d *fileDoc, doc *fileDoc, info gitx.CommitInfo, prev string) {
	if !a.targetGitSession(v) || !slices.Contains(v.docs, d) || d.comp == nil || doc.diff == nil {
		return
	}
	cd := d.comp
	g, w := v.repoAt(cd.root), a.workspace(v.wsID)
	if g == nil || cd.repository != g || w == nil {
		return
	}
	r, identity, rel := a.request(), g.identity, doc.diff.rel
	prevOther, prevCur := "", ""
	if info.Hash == cd.otherOID {
		prevOther = prev
	} else {
		prevCur = prev
	}
	runTargetCall(a,
		func(ctx context.Context) (rpc.GitCommitFilesResult, error) {
			return r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: info.Hash})
		},
		func(out rpc.GitCommitFilesResult, err error) {
			if !a.targetCompareCurrent(r, v, d, cd, g) || !diffStillOpen(v, doc, prev, rel) || g.identity != identity || err != nil || !a.targetGitIdentity(g, out.Identity) {
				return
			}
			if info.Hash != cd.otherOID && info.Hash != cd.curOID {
				a.followCompareDiffs(v, d, prevOther, prevCur)
				return
			}
			base := out.DiffBase
			cv := &commitView{root: cd.root, info: out.Commit, files: out.Files, diffBase: &base}
			specs := cv.diffSpecs()
			for _, s := range specs {
				if s.rel == rel {
					a.reopenDiff(w, v, s, specs, true)
					return
				}
			}
			spec := diffSpec{root: cd.root, rel: rel, oldRev: cd.cur, newRev: cd.other, label: cd.other}
			if info.Hash == cd.curOID {
				spec.oldRev, spec.newRev, spec.label = cd.other, cd.cur, cd.cur
			}
			a.reopenDiff(w, v, spec, []diffSpec{spec}, true)
		},
	)
}

func (a *app) loadTargetCompareCommit(v *filesView, d *fileDoc, ci gitx.CommitInfo) {
	if !a.targetGitSession(v) || !slices.Contains(v.docs, d) || d.comp == nil {
		return
	}
	cd := d.comp
	g := v.repoAt(cd.root)
	if g == nil || cd.repository != g {
		return
	}
	a.loadTargetCommitView(g, cd.root, &cd.commit, ci, nil, func(r appRequest) bool {
		return a.targetCompareCurrent(r, v, d, cd, g)
	}, false)
}

func (a *app) loadTargetCompareCommits(v *filesView, d *fileDoc, commits []gitx.CommitInfo, focus gitx.CommitInfo) {
	if !a.targetGitSession(v) || !slices.Contains(v.docs, d) || d.comp == nil {
		return
	}
	cd := d.comp
	g := v.repoAt(cd.root)
	if g == nil || cd.repository != g {
		return
	}
	if cd.commit != nil {
		cd.commit.read.stop()
	}
	ordered := slices.Clone(commits)
	cv := &commitView{root: cd.root, info: focus, commits: ordered, loading: true}
	cd.commit = cv
	r, identity := a.request(), g.identity
	type multiOut struct {
		identity gitx.RepositoryIdentity
		commits  []gitx.CommitInfo
		files    [][]gitx.FileChange
		bases    []string
	}
	runRepoRead(a, &cv.read, r, g, identity,
		func(ctx context.Context) (multiOut, error) {
			res := multiOut{
				commits: make([]gitx.CommitInfo, len(ordered)),
				files:   make([][]gitx.FileChange, len(ordered)),
				bases:   make([]string, len(ordered)),
			}
			for i, c := range ordered {
				out, err := r.client.GitCommitFiles(ctx, rpc.GitCommitFilesParams{Path: g.repo, Expected: identity, Hash: c.Hash})
				if err != nil {
					return multiOut{}, err
				}
				if res.identity == (gitx.RepositoryIdentity{}) {
					res.identity = out.Identity
				} else if out.Identity != res.identity {
					return multiOut{}, rpc.Errorf(rpc.CodeConflict, "repository identity changed")
				}
				res.commits[i] = out.Commit
				res.files[i] = out.Files
				res.bases[i] = out.DiffBase
			}
			return res, nil
		},
		func() { cv.loading = false },
		func() bool { return a.targetCompareCurrent(r, v, d, cd, g) && cd.commit == cv },
		func(err error) { cv.err = errtext.Text(err); a.err = cv.err },
		func(out multiOut) gitx.RepositoryIdentity { return out.identity },
		func(out multiOut) {
			contiguous := commitsContiguous(out.commits)
			files, specs := mergeMultiCommitFiles(cd.root, out.commits, out.files, out.bases, contiguous)
			cv.commits = out.commits
			cv.files = files
			cv.multiSpecs = specs
			cv.err = ""
		},
	)
}
