package app

import (
	"context"
	"os"

	"github.com/egoist/mygo/ui/editor"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func (d *fileDoc) cancelGitContent() {
	if d.comp != nil {
		d.comp.cancelTargetCompare()
	}
	if d.blame != nil {
		d.blame.cancelTargetBlame()
	}
	d.headRead.stop()
	d.headLoading, d.headFor = false, ""
	if df := d.diff; df != nil {
		df.read.stop()
		df.contentSeq++
		df.loading, df.loaded, df.comparing = false, false, false
	}
}

func (a *app) targetContentCurrent(r appRequest, v *filesView, g *gitState, d *fileDoc, identity gitx.RepositoryIdentity) bool {
	return a.targetGitCurrent(r, v) && v.ownsGitContent(d) && v.repoAt(g.repo) == g && g.identity == identity
}

func (a *app) loadTargetHead(v *filesView, d *fileDoc) {
	if !a.targetGitSession(v) || d.kind != docText || d.ed.Buffer == nil || !v.ownsGitContent(d) {
		return
	}
	g, rel := v.relIn(d.path)
	if g == nil || g.status == nil {
		return
	}
	commit := g.status.Commit
	if commit == "" {
		d.headRead.stop()
		d.headLoading = false
		d.headFor, d.headBuf, d.ed.DiffBase = "", nil, nil
		return
	}
	if d.headLoading && d.headFor == commit {
		return
	}
	r, identity := a.request(), g.identity
	path, loadSeq, buffer := d.path, d.loadSeq, d.ed.Buffer
	d.headFor, d.headLoading = commit, true
	params := rpc.GitFileParams{Path: g.repo, Expected: identity, File: rel, Source: gitx.FileCommit, Revision: commit}
	type headResult struct {
		out  rpc.GitFileResult
		data []byte
	}
	runGitReadWith(a, &d.headRead, r, func() {},
		func(ctx context.Context) (headResult, error) {
			out, data, err := r.client.ReadGitFile(ctx, params)
			return headResult{out, data}, err
		},
		func(res headResult, err error) {
			d.headLoading = false
			if !a.targetContentCurrent(r, v, g, d, identity) || d.path != path || d.loadSeq != loadSeq || d.ed.Buffer != buffer || d.kind != docText || g.status == nil || g.status.Commit != commit {
				d.headFor = ""
				return
			}
			if err != nil {
				d.headFor = ""
				a.err = errtext.Text(err)
				a.markDirty()
				return
			}
			if res.out.File.Missing || files.IsBinary(res.data) {
				if d.headBuf != nil || d.ed.DiffBase != nil {
					d.headBuf, d.ed.DiffBase = nil, nil
					d.ed.Refresh()
					if d.change != nil {
						a.markDirty()
					}
				}
				return
			}
			d.headBuf = editor.NewBuffer(string(res.data))
			d.ed.DiffBase = d.headBuf
			d.ed.Refresh()
			if d.change != nil {
				a.markDirty()
			}
		},
	)
}

func targetRevision(ctx context.Context, r appRequest, root string, identity gitx.RepositoryIdentity, rev, path string) ([]byte, bool, error) {
	if rev == "" {
		return nil, false, nil
	}
	p := rpc.GitFileParams{Path: root, Expected: identity, File: path, Source: gitx.FileCommit, Revision: rev}
	if rev == ":" {
		p.Source, p.Revision = gitx.FileIndex, ""
	}
	out, data, err := r.client.ReadGitFile(ctx, p)
	return data, err == nil && !out.File.Missing, err
}

func (a *app) loadTargetDiff(v *filesView, d *fileDoc) {
	if d.diff == nil || !v.ownsGitContent(d) {
		return
	}
	if a.remoteHost() {
		if !a.targetGitSession(v) {
			return
		}
	} else if !a.targetGitReady() || a.files[v.wsID] != v {
		return
	}
	df := d.diff
	df.contentSeq++
	df.comparing = false
	g := v.repoAt(df.root)
	if g == nil {
		d.kind, d.err = docError, errtext.Text(errRepoGone)
		return
	}
	r, identity := a.request(), g.identity
	df.loading = true
	spec, ignore, force := df.diffSpec, df.state.IgnoreWhitespace, df.force
	type diffLoad struct {
		old, nw             []byte
		stamp               files.Stamp
		images              [2]diffImage
		isImage, tooLarge   bool
		lines               [2]int
		cmp                 *editor.DiffComparison
		sameBytes, sameText bool
	}
	runGitRead(a, &df.read, r,
		func(ctx context.Context) (diffLoad, error) {
			var res diffLoad
			oldPath := spec.rel
			if spec.orig != "" {
				oldPath = spec.orig
			}
			var err error
			oldExists, newExists := false, true
			if spec.worktreeBase != nil {
				res.old, res.nw, oldExists, newExists, res.stamp, err = readWorktreeDiff(ctx, r, spec, identity)
			} else {
				res.old, oldExists, err = targetRevision(ctx, r, spec.root, identity, spec.oldRev, oldPath)
				if err == nil {
					switch {
					case spec.newMissing:
						newExists = false
					case spec.worktree():
						res.nw, res.stamp, err = r.client.ReadResource(ctx, spec.root, spec.rel, files.MaxSize)
						if os.IsNotExist(err) {
							err, newExists, res.stamp = nil, false, files.Stamp{Missing: true}
						}
						// 工作树读取也是同一次比较的一部分，不能越过仓库替换。
						if err == nil {
							_, err = r.client.GitFile(ctx, rpc.GitFileParams{Path: spec.root, Expected: identity, File: spec.rel, Source: gitx.FileCommit, Revision: "HEAD"})
						}
					default:
						res.nw, newExists, err = targetRevision(ctx, r, spec.root, identity, spec.newRev, spec.rel)
					}
				}
			}
			if err == nil {
				err = ctx.Err()
			}
			if err != nil {
				return res, err
			}
			res.isImage = isImagePath(spec.rel)
			if base := spec.worktreeBase; base != nil && (base.file.Kind == "gitlink" || base.file.Kind == "symlink" || base.file.BaseMode == "160000" || base.file.BaseMode == "120000") {
				res.isImage = false
			}
			if res.isImage {
				res.images = [2]diffImage{loadDiffImage(res.old, oldExists), loadDiffImage(res.nw, newExists)}
				return res, nil
			}
			res.tooLarge = !force && max(len(res.old), len(res.nw)) > diffMaxSize
			if res.tooLarge {
				res.lines = [2]int{lineCount(res.old), lineCount(res.nw)}
				return res, nil
			}
			if !files.IsBinary(res.old) && !files.IsBinary(res.nw) {
				res.sameBytes, res.sameText = diffBytesSame(res.old, res.nw, oldExists, newExists)
				res.cmp = editor.CompareTexts(string(res.old), string(res.nw), ignore)
			}
			return res, nil
		},
		func(res diffLoad, err error) {
			df.loading, df.comparing = false, false
			if !a.targetContentCurrent(r, v, g, d, identity) || d.diff != df || df.diffSpec != spec {
				return
			}
			if err != nil {
				// HEAD 已经更新，不能只靠工作树戳来触发失败后的重试。
				df.retry = spec.worktreeBase == nil
				a.err = errtext.Text(err)
				if spec.worktreeBase != nil {
					df.compareErr = a.err
				}
				if !df.loaded {
					d.kind, d.err = docError, a.err
				}
				return
			}
			df.loaded, df.retry, df.stamp = true, false, res.stamp
			df.bytesChecked, df.sameBytes, df.sameText = false, false, false
			d.err = ""
			if res.tooLarge {
				df.sizes, df.lines, d.kind = [2]int{len(res.old), len(res.nw)}, res.lines, docTooLarge
				return
			}
			if res.isImage {
				df.binary, df.images, d.kind = true, res.images, docImageDiff
				return
			}
			if files.IsBinary(res.old) || files.IsBinary(res.nw) {
				df.binary, d.kind = true, docBinary
				return
			}
			df.binary = false
			df.bytesChecked, df.sameBytes, df.sameText = true, res.sameBytes, res.sameText
			lang := editor.LanguageFor(spec.rel)
			if df.state.Old == nil {
				df.state.Old, df.state.New = editor.NewBuffer(string(res.old)), editor.NewBuffer(string(res.nw))
				df.state.Old.SetLanguage(lang)
				df.state.New.SetLanguage(lang)
			} else {
				df.state.Old.Reset(string(res.old))
				df.state.New.Reset(string(res.nw))
			}
			// 比较期间用户切换了忽略空白时，由 DiffState 按当前选项重算。
			if res.cmp != nil && df.state.IgnoreWhitespace == ignore {
				df.state.UseComparison(res.cmp)
			}
			if len(res.old)+len(res.nw) > diffAheadSize {
				trackBigDiff(df)
				releaseMemorySoon()
			}
			d.kind = docDiff
			clampHunk(df)
		},
	)
}

func (a *app) reloadTargetDiff(v *filesView, d *fileDoc) {
	df := d.diff
	if df.loading || df.worktreeBase != nil && (df.compareErr != "" || !df.drawn) {
		return
	}
	if !df.loaded || df.retry || !df.worktree() && (!df.fixedRevs() || df.newRev == ":") {
		a.loadTargetDiff(v, d)
		return
	}
	if df.worktreeBase != nil {
		a.pollWorktreeDiff(v, d)
		return
	}
	if !df.worktree() || !a.targetGitSession(v) {
		return
	}
	g := v.repoAt(df.root)
	if g == nil {
		return
	}
	r, identity, path := a.request(), g.identity, df.abs()
	df.loading = true
	runGitRead(a, &df.read, r,
		func(ctx context.Context) ([]rpc.FileStatResult, error) { return r.fileStats(ctx, []string{path}) },
		func(stats []rpc.FileStatResult, err error) {
			df.loading = false
			if !a.targetContentCurrent(r, v, g, d, identity) || d.diff != df {
				return
			}
			if err == nil {
				err = filePathError(path, stats[0].Error)
			}
			if err != nil {
				a.err = errtext.Text(err)
				return
			}
			if !stats[0].Stamp.Same(df.stamp) {
				a.loadTargetDiff(v, d)
			}
		},
	)
}

func (a *app) targetGitChanged(g *gitState, old *gitx.Status) {
	v := g.v
	headMoved := old != nil && old.Commit != g.status.Commit
	for _, d := range v.docs {
		switch {
		case d.diff != nil && d.diff.root == g.repo:
			if headMoved && !d.diff.fixedRevs() {
				a.loadTargetDiff(v, d)
			} else {
				a.reloadTargetDiff(v, d)
			}
		case d.kind == docText && v.repoFor(d.path) == g && (headMoved || d.headFor != g.status.Commit):
			a.loadTargetHead(v, d)
			if headMoved && d.blame != nil {
				a.reloadBlame(v, d)
			}
		}
	}
}
