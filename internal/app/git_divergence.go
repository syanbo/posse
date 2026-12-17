package app

import (
	"context"
	"path/filepath"

	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

type targetBaseState struct {
	track         trackInfo
	read          gitRead
	request       appRequest
	ref           string
	result        gitx.DivergenceRead
	baseline      string
	drawn, resume bool
}

func (g *gitState) cancelTargetBase() {
	if s := g.baseTrack; s != nil {
		s.read.stop()
		s.track.poll.busy, s.baseline, s.resume = false, "", true
	}
}

func baseRepository(w *workspace, v *filesView) bool {
	if !hasBase(w) || v.git.repo == "" {
		return false
	}
	if v.remote {
		return v.realRoot != "" && filepath.Clean(v.git.identity.Root) == filepath.Clean(v.realRoot)
	}
	return filepath.Clean(v.git.repo) == filepath.Clean(v.root)
}

func (a *app) pollTargetTrack(w *workspace) *trackInfo {
	v := a.filesFor(w)
	_, active, filesVisible := a.activeWorkspacePoll(w.ID)
	a.pollReposMode(v, !(active && filesVisible))
	g := v.git
	tr := &trackInfo{}
	if baseRepository(w, v) {
		s := g.baseTrack
		if s == nil || s.ref != w.BaseRef {
			g.cancelTargetBase()
			s = &targetBaseState{ref: w.BaseRef}
			g.baseTrack = s
		}
		tr = &s.track
		s.drawn = true
		if !a.targetGitReady() {
			g.cancelTargetBase()
		} else if v.repos.scanned {
			if s.request.app != nil && !s.request.current() {
				g.cancelTargetBase()
			}
			wsID := w.ID
			onDue := func() {
				if curW, ok, _ := a.activeWorkspacePoll(wsID); ok {
					a.pollTargetTrack(curW)
				}
			}
			if !tr.poll.busy && (s.resume || tr.baseErr == "") && (s.resume || tr.poll.dueCallback(a.uiContext(), trackRefresh, onDue)) {
				a.loadTargetBase(w, v, g)
			}
		}
	}
	if st := g.status; st != nil {
		tr.ahead, tr.behind = st.Ahead, st.Behind
	}
	a.autoFetch(w, g.repo, tr)
	return tr
}

func (a *app) targetBaseCurrent(r appRequest, v *filesView, g *gitState, s *targetBaseState) bool {
	w := a.workspace(v.wsID)
	return a.targetGitCurrent(r, v) && v.git == g && v.repoAt(g.repo) == g && g.baseTrack == s && w != nil && w.BaseRef == s.ref && baseRepository(w, v)
}

func (a *app) loadTargetBase(w *workspace, v *filesView, g *gitState) {
	if !a.targetGitSession(v) || !v.repos.scanned || !baseRepository(w, v) || v.git != g || g.baseTrack == nil {
		return
	}
	s := g.baseTrack
	r, id, base, previous, old := a.request(), g.identity, s.ref, s.baseline, s.result
	s.request, s.resume, s.track.poll.busy = r, false, true
	var ctxUI *ui.Context
	if ui.InWindow() {
		ctxUI = ui.Current()
	} else {
		ctxUI = a.sigs.postCtx.Load()
	}
	runGitReadWith(a, &s.read, r, func() {},
		func(ctx context.Context) (rpc.GitDivergenceResult, error) {
			return r.client.GitDivergence(ctx, rpc.GitDivergenceParams{Path: g.repo, Expected: id, BaseRef: base, PreviousBaseline: previous})
		},
		func(out rpc.GitDivergenceResult, err error) {
			s.track.poll.done()
			if !a.targetBaseCurrent(r, v, g, s) {
				a.markFilesDirty()
				return
			}
			if g.identity != id {
				// 仓库身份在请求途中有换代且当前基准仍有效：直接按新身份补发一次比较，不依赖 UI 重绘间接拉起。
				if curW := a.workspace(v.wsID); curW != nil {
					a.loadTargetBase(curW, v, g)
				}
				return
			}
			if err == nil && out.Unchanged && (!s.track.baseOK || previous == "" || out.Baseline != previous || out.Head != old.Head || out.Base != old.Base) {
				err = gitx.ErrDivergenceOutput
			}
			if err != nil {
				s.track.baseErr = errtext.Text(err)
				a.err = s.track.baseErr
				a.markDirty()
				return
			}
			if !a.targetGitIdentity(g, out.Identity) {
				return
			}
			changed := !s.track.baseOK || s.track.baseErr != "" || !out.Unchanged
			if !out.Unchanged {
				s.result = out.DivergenceRead
				s.track.base = gitx.Divergence{Head: out.Head, Base: out.Base, Ahead: out.Ahead, Behind: out.Behind, Conflicts: out.Conflicts}
				s.track.basePrediction, s.track.baseReason = out.Prediction, out.Reason
			}
			s.baseline, s.track.baseOK, s.track.baseErr = out.Baseline, true, ""
			if !changed {
				if _, ok, _ := a.activeWorkspacePoll(v.wsID); ok {
					if ctxUI == nil {
						ctxUI = a.sigs.postCtx.Load()
					}
					s.track.poll.schedule(ctxUI, trackRefresh, func() {
						if curW, stillActive, _ := a.activeWorkspacePoll(v.wsID); stillActive {
							a.pollTargetTrack(curW)
						}
					})
				}
				return
			}
			if a.branchPop != nil && a.branchPop.ws == v.wsID {
				a.markDirty()
			} else {
				a.markFilesDirty()
			}
		},
	)
}
