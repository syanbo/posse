package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func updateResultFixture(p rpc.GitUpdateParams, status string) rpc.GitUpdateResult {
	common := fetchResultFixture(p.GitFetchParams, status)
	out := rpc.GitUpdateResult{Target: p, Status: common.Status, Started: common.Started, Error: common.Error, Logs: common.Logs}
	if len(out.Logs) > 0 {
		args := []string{"pull", "--rebase", "--autostash"}
		if !p.Current {
			remote, branch, _ := strings.Cut(p.Upstream, "/")
			args = []string{"fetch", remote, branch + ":refs/heads/" + p.Branch}
		}
		out.Logs[0].Op, out.Logs[0].Args = "update", args
	}
	return out
}

func updateBranchesFixture() []gitx.Branch {
	return []gitx.Branch{{Name: "target-main", OID: strings.Repeat("b", 40), Upstream: "origin/target-main", Current: true}, {Name: "other", OID: strings.Repeat("c", 40), Upstream: "origin/other"}}
}

func updateFixture(t *testing.T, controlled bool, handler func(rpc.GitUpdateParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
	t.Helper()
	a, f, v, _, tt := targetBlameFixture(t)
	if controlled {
		takeRequestTestControl(t, a)
	}
	id := v.git.identity
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		switch p.Method {
		case "git.status":
			out, err := next(ctx, p)
			if result, ok := out.(rpc.GitStatusResult); ok {
				result.Stashes = append(result.Stashes, gitx.Stash{Hash: strings.Repeat("d", 40), Message: "autostash"})
				out = result
			}
			return out, err
		case "git.branches":
			return rpc.GitBranchesResult{Identity: id, Branches: updateBranchesFixture()}, nil
		case "git.update":
			var q rpc.GitUpdateParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			if p.Sequence == 0 {
				t.Error("missing sequence")
			}
			return handler(q)
		}
		return next(ctx, p)
	})
	w := &a.workspaces[0]
	a.fetchAt = map[string]time.Time{fetchKey(w.ProjectID, fetchRel(w, v.git.repo)): time.Now()}
	a.openBranches(w)
	until(t, tt, "update branches", func() bool {
		return len(v.git.branches.list) == 2 && v.git.branches.list[0].Upstream != "" && !v.git.branches.loading
	})
	return a, f, v, tt
}

var updateWriteContract = targetWriteContract[rpc.GitUpdateParams, rpc.GitUpdateResult]{
	method:      "git.update",
	spec:        &updateWriteSpec,
	resultFor:   updateResultFixture,
	busySlot:    func(g *gitState) *targetUpdateOperation { return g.busyUpdate },
	afterCancel: true,
	commitMsg:   "after update",
}

func TestTargetGitUpdateProduction(t *testing.T) {
	for _, mode := range []string{"viewer", "current", "other", "autostash"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			var target rpc.GitUpdateParams
			a, _, v, tt := updateFixture(t, mode != "viewer", func(p rpc.GitUpdateParams) (any, error) {
				calls.Add(1)
				target = p
				out := updateResultFixture(p, rpc.GitFetchSucceeded)
				out.Incoming = 2
				if mode == "autostash" {
					out.Autostash = &gitx.AutostashLeft{Stash: strings.Repeat("d", 40), Conflicts: true}
				}
				return out, nil
			})
			b := v.git.branches.list[0]
			if mode == "other" {
				b = v.git.branches.list[1]
			}
			switch mode {
			case "current", "viewer":
				if err := tt.Click(locales.In("zh-Hans").BranchUpdateProject()); err != nil {
					t.Fatal(err)
				}
			case "other":
				if err := tt.Click(b.Name); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if err := tt.Click(locales.In("zh-Hans").BranchUpdate()); err != nil {
					t.Fatal(err)
				}
			default:
				a.updateBranch(appL(), v, appL().BranchUpdate(), b)
			}
			if mode == "viewer" {
				tt.Frame()
				if calls.Load() != 0 || len(a.targetUpdates) != 0 {
					t.Fatal("viewer sent update")
				}
				return
			}
			until(t, tt, "update done", func() bool { return len(a.targetUpdates) == 1 && a.targetUpdates[0].done })
			s := a.targetUpdates[0]
			want := strings.Repeat("a", 40)
			if mode == "other" {
				want = b.OID
			}
			if calls.Load() != 1 || s.result == nil || target.BranchOID != want || target.Branch != b.Name || target.Upstream != b.Upstream || target.Current != b.Current || target.Expected != v.git.identity {
				t.Fatalf("target %+v result %+v", target, s)
			}
			if mode == "autostash" {
				if v.git.autostash != strings.Repeat("d", 40) || !v.git.autostashConflicts || v.side != sideChanges {
					t.Fatalf("old autostash presentation lost: hash=%s conflicts=%v side=%v texts=%v", v.git.autostash, v.git.autostashConflicts, v.side, tt.Texts())
				}
			} else if !tt.HasText(appL().BranchPulled(b.Name, 2)) && !tt.HasText(locales.In("zh-Hans").BranchPulled(b.Name, 2)) {
				t.Fatalf("success count lost: %v", tt.Texts())
			}
			for _, what := range []string{"Checkout", "Merge", "Rebase", "Delete"} {
				a.gitDo(appL(), v.git, what, func(context.Context, string) error { t.Error("remote closure ran"); return nil })
				assertRemoteFileUnsupported(t, a.err, "git.write")
				if len(v.git.queue) != 0 {
					t.Fatal("unsupported operation queued")
				}
			}
		})
	}
}

func TestTargetGitUpdateExpiredAgentConfirmation(t *testing.T) {
	for _, change := range []string{"oid", "head", "upstream", "control", "repository", "workspace"} {
		t.Run(change, func(t *testing.T) {
			var calls atomic.Int32
			a, _, v, _ := updateFixture(t, true, func(p rpc.GitUpdateParams) (any, error) {
				calls.Add(1)
				return updateResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			a.workspaces[0].Terminals = []terminalInfo{{Agent: "codex", Running: true, AgentState: &agentState{Status: agent.StatusWorking}}}
			a.indexWorkspaces()
			a.updateBranch(appL(), v, appL().BranchUpdateProject(), v.git.branches.list[0])
			if a.confirmDo == nil || calls.Load() != 0 {
				t.Fatal("agent confirmation missing")
			}
			confirm := a.confirmDo
			switch change {
			case "oid":
				cp := *v.git.status
				cp.Commit = strings.Repeat("d", 40)
				v.git.status = &cp
			case "head":
				cp := *v.git.status
				cp.Head = "other"
				v.git.status = &cp
			case "upstream":
				v.git.branches.list[0].Upstream = "origin/other"
			case "control":
				takeRequestTestControl(t, a)
			case "repository":
				v.git.identity.RootInode++
			case "workspace":
				a.workspaces[0].Path += "-moved"
			}
			confirm()
			a.runPending()
			if calls.Load() != 0 || len(a.targetUpdates) != 0 {
				t.Fatal("stale confirmation sent update")
			}
		})
	}
}

func TestTargetGitUpdateUnknown(t *testing.T) {
	runTargetUnknownNewOpContract(t, updateWriteContract,
		func(t *testing.T, h func(rpc.DesktopCall, rpc.GitUpdateParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
			return updateFixture(t, true, func(p rpc.GitUpdateParams) (any, error) { return h(rpc.DesktopCall{}, p) })
		},
		func(a *app, v *filesView, _ *ui.Tester) {
			a.updateBranch(appL(), v, appL().BranchUpdateProject(), v.git.branches.list[0])
		},
		func(t *testing.T, a *app, tt *ui.Tester) {
			if err := tt.Click(a.confirmVerb); err != nil {
				t.Fatal(err)
			}
		},
		func(t *testing.T, a *app, v *filesView, tt *ui.Tester, _, _ *targetUpdateOperation) {
			openFetchConsole(t, a, v, tt)
			if !tt.HasText(locales.In("zh-Hans").FetchQuery()) {
				t.Fatal("closed popup cannot query update")
			}
		},
	)
}

func TestTargetGitUpdateDisconnectAndCancel(t *testing.T) {
	runTargetDisconnectCancelContract(t, updateWriteContract,
		func(t *testing.T, h func(rpc.DesktopCall, rpc.GitUpdateParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
			return updateFixture(t, true, func(p rpc.GitUpdateParams) (any, error) { return h(rpc.DesktopCall{}, p) })
		},
		func(a *app, v *filesView, _ *ui.Tester) {
			a.updateBranch(appL(), v, appL().BranchUpdateProject(), v.git.branches.list[0])
		},
		func(a *app, v *filesView) {
			a.updateBranch(appL(), v, appL().BranchUpdateProject(), v.git.branches.list[0])
		},
		func(a *app, _ *filesView, _ *ui.Tester, s *targetUpdateOperation) { a.cancelUpdate(appL(), s) },
		func(a *app) { a.branchPop = nil },
		func(a *app, _ *filesView) bool { return a.targetGitReady() },
		nil,
	)
}

func TestLocalDesktopUpdateQueuesGit(t *testing.T) {
	runLocalDesktopQueueContract(t, updateWriteContract, true, nil, func(a *app, v *filesView) {
		a.updateBranch(appL(), v, appL().BranchUpdateProject(), v.git.branches.list[0])
	})
}

func TestTargetGitUpdateDetachedAutostash(t *testing.T) {
	entered, finish := make(chan struct{}), make(chan struct{})
	defer close(finish)
	a, _, v, tt := updateFixture(t, true, func(p rpc.GitUpdateParams) (any, error) {
		close(entered)
		<-finish
		out := updateResultFixture(p, rpc.GitFetchSucceeded)
		out.Autostash = &gitx.AutostashLeft{Stash: strings.Repeat("d", 40), Conflicts: true}
		return out, nil
	})
	a.updateBranch(appL(), v, appL().BranchUpdateProject(), v.git.branches.list[0])
	waitConnectionEvent(t, entered)
	s := a.targetUpdates[0]
	a.host.detach()
	a.branchPop = nil
	oldSide := v.side
	finish <- struct{}{}
	until(t, tt, "detached autostash", func() bool { return s.done })
	if s.result == nil || s.result.Autostash == nil || v.git.autostash != s.result.Autostash.Stash || !v.git.autostashConflicts || v.side != oldSide || len(a.toasts) != 0 {
		t.Fatal("detached result lost autostash or changed visible page")
	}
}
