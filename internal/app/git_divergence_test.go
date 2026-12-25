package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func targetDivergenceFixture(t *testing.T) (*app, *hostControlFixture, *filesView, *fileDoc, *ui.Tester) {
	t.Helper()
	a, f, v, d, tt := targetBlameFixture(t)
	a.workspaces[0].Kind, a.workspaces[0].BaseRef = "worktree", "base-main"
	id := v.git.identity
	wrapDesktopMethod(t, f, "git.divergence", false, func(_ rpc.DesktopCall, q rpc.GitDivergenceParams) (any, error) {
		if q.Path != id.Root || q.Expected != id {
			return nil, rpc.Errorf(rpc.CodeConflict, "repository changed")
		}
		out := rpc.GitDivergenceResult{Identity: id, BaseRef: q.BaseRef, DivergenceRead: gitx.DivergenceRead{
			Head: targetLogCommit(0).Hash, Base: targetLogCommit(2000).Hash, Ahead: 1, Behind: 2,
			Prediction: gitx.DivergenceCompleted, Conflicts: []string{"src/conflict.go"}, Baseline: strings.Repeat("b", 64),
		}}
		if q.PreviousBaseline == out.Baseline {
			out.DivergenceRead = gitx.DivergenceRead{Head: out.Head, Base: out.Base, Baseline: out.Baseline, Unchanged: true}
		}
		return out, nil
	})
	a.openFilesPanel(&a.workspaces[0], sideChanges)
	return a, f, v, d, tt
}

func waitTargetBase(t *testing.T, v *filesView, tt *ui.Tester) *targetBaseState {
	t.Helper()
	until(t, tt, "target base comparison", func() bool {
		return v.git.baseTrack != nil && v.git.baseTrack.track.baseOK && !v.git.baseTrack.track.poll.busy
	})
	s := v.git.baseTrack
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if s.track.baseErr != "" {
		t.Fatal(s.track.baseErr)
	}
	return s
}

func TestTargetGitDivergenceProduction(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		t.Run(map[bool]string{false: "viewer", true: "controlled"}[controlled], func(t *testing.T) {
			a, _, v, d, tt := targetDivergenceFixture(t)
			if controlled {
				takeRequestTestControl(t, a)
			}
			d.ed.Buffer.Set("unsaved base draft")
			buffer := d.ed.Buffer
			v.ch.message = "unsent commit message"
			s := waitTargetBase(t, v, tt)
			m := locales.In("zh-Hans")
			if s.track.ahead != 2 || s.track.behind != 1 || s.track.base.Ahead != 1 || s.track.base.Behind != 2 {
				t.Fatal("upstream and base counts mixed")
			}
			for _, want := range []string{m.BranchRelativeTo("base-main"), m.BranchConflictCount(1)} {
				if !tt.HasText(want) {
					t.Fatal("missing base row", want, tt.Texts())
				}
			}
			for _, label := range []string{m.BranchSync(), m.GitMerge()} {
				if tt.HasText(label) != controlled {
					t.Fatal("base control visibility", label, tt.Texts())
				}
			}
			if !controlled {
				for _, run := range []func(){func() { a.syncBase(appL(), &a.workspaces[0], false) }, func() { a.syncBase(appL(), &a.workspaces[0], true) }, func() { a.askMergeWorkspace(appL(), v.wsID) }, func() { a.askMergeRepos(appL(), v.wsID) }} {
					run()
					if a.err != "" || a.confirmDo != nil || v.git.busy != "" {
						t.Fatal("viewer prepared write", a.err)
					}
				}
			}
			if d.ed.Buffer != buffer || buffer.String() != "unsaved base draft" || v.ch.message != "unsent commit message" {
				t.Fatal("base comparison replaced drafts")
			}
		})
	}
}

func TestTargetGitDivergencePredictionStates(t *testing.T) {
	states := []string{gitx.DivergenceAttributes, gitx.DivergenceConfig, gitx.DivergenceSubmodule, gitx.DivergenceShallow, gitx.DivergenceMultipleBases, gitx.DivergenceUnrelated, gitx.DivergenceLimit, gitx.DivergenceGit, "clear", "not-needed"}
	for _, reason := range states {
		t.Run(reason, func(t *testing.T) {
			a, f, v, _, tt := targetDivergenceFixture(t)
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				out, err := next(ctx, p)
				if err != nil || p.Method != "git.divergence" {
					return out, err
				}
				d := out.(rpc.GitDivergenceResult)
				d.Conflicts = []string{}
				d.Prediction, d.Reason = gitx.DivergenceUnavailable, reason
				if reason == "clear" {
					d.Prediction, d.Reason = gitx.DivergenceCompleted, ""
				} else if reason == "not-needed" {
					d.Prediction, d.Reason, d.Ahead = gitx.DivergenceNotNeeded, "", 0
				}
				return d, nil
			})
			v.git.cancelTargetBase()
			v.git.baseTrack = nil
			a.markDirty()
			s := waitTargetBase(t, v, tt)
			m := locales.In("zh-Hans")
			switch reason {
			case "clear":
				if !tt.HasText(m.BranchPredictionClear()) {
					t.Fatal("confirmed result missing")
				}
			case "not-needed":
				if tt.HasText(m.BranchPredictionClear()) {
					t.Fatal("unneeded prediction described as completed")
				}
			default:
				if !tt.HasText(m.BranchPredictionUnavailable(reason)) || tt.HasText(m.BranchPredictionClear()) || tt.HasText(m.CompareNoDifference()) {
					t.Fatal("unavailable prediction presented as clear", tt.Texts())
				}
				if !strings.Contains(baseTip(m, "base-main", &s.track), m.BranchPredictionUnavailable(reason)) {
					t.Fatal("branch tooltip omitted unavailable reason")
				}
			}
		})
	}
}

func TestTargetGitDivergenceUnchangedAndRetry(t *testing.T) {
	a, f, v, _, tt := targetDivergenceFixture(t)
	s := waitTargetBase(t, v, tt)
	var calls atomic.Int32
	var fail, badOID atomic.Bool
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		if p.Method != "git.divergence" {
			return next(ctx, p)
		}
		calls.Add(1)
		var q rpc.GitDivergenceParams
		json.Unmarshal(p.Params, &q)
		if q.PreviousBaseline != s.result.Baseline {
			t.Errorf("poll lost previous baseline %q", q.PreviousBaseline)
		}
		if fail.Load() {
			return nil, rpc.Errorf(rpc.CodeConflict, "references changed")
		}
		out, err := next(ctx, p)
		if err != nil {
			return nil, err
		}
		d := out.(rpc.GitDivergenceResult)
		if badOID.Load() {
			d.Head = targetLogCommit(42).Hash
		}
		return d, nil
	})
	s.track.poll.at = time.Time{}
	until(t, tt, "unchanged poll", func() bool { return calls.Load() == 1 && !s.track.poll.busy })
	if s.track.base.Ahead != 1 || s.track.base.Behind != 2 || len(s.track.base.Conflicts) != 1 || s.track.basePrediction != gitx.DivergenceCompleted {
		t.Fatal("unchanged zeroed cached prediction")
	}
	for range 5 {
		tt.Frame()
	}
	if calls.Load() != 1 {
		t.Fatal("base comparison polled every frame")
	}
	fail.Store(true)
	a.loadTargetBase(&a.workspaces[0], v, v.git)
	until(t, tt, "base error", func() bool { return !s.track.poll.busy && s.track.baseErr != "" })
	s.track.poll.at = time.Time{}
	for range 5 {
		tt.Frame()
	}
	if calls.Load() != 2 || !s.track.baseOK || !tt.HasText(locales.In("zh-Hans").BranchConflictCount(1)) {
		t.Fatal("base failure lost data or retried")
	}
	fail.Store(false)
	badOID.Store(true)
	if err := tt.Click(locales.In("zh-Hans").BranchRefreshBase()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "invalid unchanged rejected", func() bool { return calls.Load() == 3 && !s.track.poll.busy })
	if s.track.baseErr == "" || s.result.Head != targetLogCommit(0).Hash {
		t.Fatal("unchanged with wrong OID accepted")
	}
	badOID.Store(false)
	if err := tt.Click(locales.In("zh-Hans").BranchRefreshBase()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "base retry", func() bool { return calls.Load() == 4 && !s.track.poll.busy && s.track.baseErr == "" })
}

func TestTargetGitDivergenceRootOwnership(t *testing.T) {
	for _, kind := range []string{"symlink-root", "subdirectory", "nested"} {
		t.Run(kind, func(t *testing.T) {
			a, f, v, _, tt := targetDivergenceFixture(t)
			// 排空 fixture 打开文件栏时已发出的初始 git.divergence，再切换根目录归属并开始计数。
			waitTargetBase(t, v, tt)
			v.git.cancelTargetBase()
			v.git.baseTrack = nil
			root := v.root
			switch kind {
			case "symlink-root":
				v.root = filepath.Join(t.TempDir(), "target-only-alias")
				a.workspaces[0].Path = v.root
			case "subdirectory":
				v.realRoot = filepath.Join(root, "subdir")
			default:
				v.realRoot = filepath.Dir(root)
			}
			var calls atomic.Int32
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				if p.Method == "git.divergence" {
					calls.Add(1)
				}
				return next(ctx, p)
			})
			a.markDirty()
			if kind == "symlink-root" {
				waitTargetBase(t, v, tt)
				if calls.Load() == 0 || !tt.HasText(locales.In("zh-Hans").BranchRelativeTo("base-main")) {
					t.Fatal("valid symlink root hidden")
				}
			} else {
				for range 5 {
					tt.Frame()
				}
				if calls.Load() != 0 || tt.HasText(locales.In("zh-Hans").BranchRelativeTo("base-main")) {
					t.Fatal("non-root repository borrowed workspace base")
				}
			}
		})
	}
}

func TestTargetGitDivergenceLateAndResume(t *testing.T) {
	for _, action := range []string{"hide", "reconnect", "base-ref", "identity"} {
		t.Run(action, func(t *testing.T) {
			a, f, v, _, tt := targetDivergenceFixture(t)
			s := waitTargetBase(t, v, tt)
			gate := blockFirstDesktopCall(t, f, "git.divergence")
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				if p.Method == "git.divergence" && gate.calls.Load() >= 1 {
					var q rpc.GitDivergenceParams
					json.Unmarshal(p.Params, &q)
					if q.PreviousBaseline != "" {
						t.Errorf("resumed request reused old baseline %q", q.PreviousBaseline)
					}
				}
				return next(ctx, p)
			})
			a.loadTargetBase(&a.workspaces[0], v, v.git)
			gate.waitEntered(t)
			old, seq := a.request(), s.read.seq
			switch action {
			case "hide":
				a.selected = settingsBoardID
				a.markDirty()
				tt.Frame()
			case "reconnect":
				a.host.detach()
				a.markDirty()
				tt.Frame()
			case "base-ref":
				a.workspaces[0].BaseRef = "next-base"
				a.markDirty()
				tt.Frame()
			case "identity":
				id := v.git.identity
				id.RootInode++
				a.targetGitIdentity(v.git, id)
			}
			if s.read.seq == seq {
				t.Fatal("old base request not canceled")
			}
			if action == "hide" || action == "reconnect" {
				if !s.track.baseOK || s.baseline != "" {
					t.Fatal("cancel lost result or retained reuse baseline")
				}
				if action == "hide" {
					a.selected = v.wsID
				} else if err := a.host.connect(context.Background(), old.client); err != nil {
					t.Fatal(err)
				}
				a.markDirty()
			}
			if action != "identity" {
				until(t, tt, "resumed base query", func() bool {
					return gate.calls.Load() >= 2 && v.git.baseTrack.track.baseOK && !v.git.baseTrack.track.poll.busy
				})
			}
			gate.unblock()
			<-gate.returned
			a.runPending()
			tt.Frame()
			if action == "base-ref" && v.git.baseTrack.ref != "next-base" {
				t.Fatal("late result changed base ref")
			}
		})
	}
}

func TestTargetGitDivergenceDiscoveryRetry(t *testing.T) {
	a, f, v, _, tt := targetDivergenceFixture(t)
	_, fail := failDesktopMethod(f, "git.discover", rpc.Errorf(rpc.CodeInternal, "temporary discovery failure"))
	v.repos.scanned, v.repos.scanAt = false, time.Time{}
	until(t, tt, "discovery error shown", func() bool { return v.repos.err != "" && tt.HasText(v.repos.err) })
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	fail.Store(false)
	if err := tt.Click(locales.In("zh-Hans").CommonRefresh()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "discovery retried", func() bool { return v.repos.scanned && !v.repos.scanning && v.repos.err == "" })
	waitTargetBase(t, v, tt)
	if v.repos.err != "" || a.confirmDo != nil {
		t.Fatal("discovery error retained or prepared write")
	}
}

func TestPreviewTargetGitDivergence(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		a, _, v, _, tt := targetDivergenceFixture(t)
		s := waitTargetBase(t, v, tt)
		savePNG(t, newPreviewTester(a, dark), "remote-git-base-conflict-"+theme+".png")
		s.track.base.Conflicts = nil
		s.track.basePrediction, s.track.baseReason = gitx.DivergenceUnavailable, gitx.DivergenceAttributes
		savePNG(t, newPreviewTester(a, dark), "remote-git-base-unavailable-"+theme+".png")
	})
}
