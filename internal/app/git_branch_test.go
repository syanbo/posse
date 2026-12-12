package app

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/locales"
)

func branchResultFixture(p rpc.GitBranchParams, status string) rpc.GitBranchResult {
	common := fetchResultFixture(p.GitFetchParams, status)
	out := rpc.GitBranchResult{Target: p, Status: common.Status, Started: common.Started, Error: common.Error, Logs: common.Logs}
	oid := p.BranchOID
	switch {
	case p.Action == rpc.GitBranchCreate:
		oid = p.FromOID
	case p.Action == rpc.GitBranchRevision:
		oid = p.RevisionOID
	case p.Action == rpc.GitBranchCheckout && p.LocalOID != "":
		oid = p.LocalOID
	}
	if status == rpc.GitFetchSucceeded {
		out.OID = oid
	}
	if len(out.Logs) > 0 {
		out.Logs[0].Op, out.Logs[0].Args = "branch", rpc.GitBranchArgs(p, oid)
	}
	return out
}

func branchFixture(t *testing.T, controlled bool, handler func(rpc.GitBranchParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
	t.Helper()
	a, f, v, tt := updateFixture(t, controlled, func(rpc.GitUpdateParams) (any, error) { t.Error("branch invoked update"); return nil, nil })
	wrapDesktopMethod(t, f, "git.branch", true, func(_ rpc.DesktopCall, q rpc.GitBranchParams) (any, error) { return handler(q) })
	return a, f, v, tt
}

var branchWriteContract = targetWriteContract[rpc.GitBranchParams, rpc.GitBranchResult]{
	method:      "git.branch",
	spec:        &branchWriteSpec,
	resultFor:   branchResultFixture,
	busySlot:    func(g *gitState) *targetBranchOperation { return g.busyBranch },
	afterCancel: true,
	commitMsg:   "after branch",
}

func TestTargetGitBranchProduction(t *testing.T) {
	for _, mode := range []string{"viewer", "checkout", "new", "new-switch", "rename", "revision", "head-revision", "current", "worktree"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			var received rpc.GitBranchParams
			a, _, v, tt := branchFixture(t, mode != "viewer", func(p rpc.GitBranchParams) (any, error) {
				calls.Add(1)
				received = p
				return branchResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			w := &a.workspaces[0]
			switch mode {
			case "viewer":
				a.err = ""
				a.checkoutBranch(appL(), w, v, v.git.branches.list[1])
				a.askNewBranch(appL(), w, v, "")
				a.askRenameBranch(appL(), w, v, v.git.branches.list[1])
				a.askWorktreeFrom(appL(), w, "other")
				a.attachWorktree(appL(), w, "/target/ext")
				a.askCheckoutRevision(appL(), w, v)
				a.checkoutCommit(appL(), w, v, v.git, strings.Repeat("c", 40))
				a.askDeleteBranch(appL(), v, v.git.branches.list[1])
				if a.promptDlg != nil || a.confirmDo != nil || a.err != "" {
					t.Fatal("viewer prepared action or error")
				}
			case "current":
				a.checkoutBranch(appL(), w, v, v.git.branches.list[0])
			case "worktree":
				other := *w
				other.ID, other.Path, other.Name = "other-workspace", "/target/other", "other"
				a.workspaces = append(a.workspaces, other)
				a.indexWorkspaces()
				b := v.git.branches.list[1]
				b.Worktree = other.Path
				a.checkoutBranch(appL(), &a.workspaces[0], v, b)
				if a.selected != other.ID {
					t.Fatal("did not switch workspace")
				}
			case "new", "new-switch":
				a.askNewBranch(appL(), w, v, "")
				if a.promptDlg == nil || calls.Load() != 0 {
					t.Fatal("prompt missing or sent early")
				}
				prompt := a.promptDlg
				a.promptDlg = nil
				prompt.do("created", mode == "new-switch")
			case "rename":
				a.askRenameBranch(appL(), w, v, v.git.branches.list[1])
				if a.promptDlg == nil || calls.Load() != 0 {
					t.Fatal("rename prompt missing or sent early")
				}
				prompt := a.promptDlg
				a.promptDlg = nil
				prompt.do("renamed", false)
			case "revision":
				a.checkoutCommit(appL(), w, v, v.git, strings.Repeat("c", 40))
			case "head-revision":
				a.askCheckoutRevision(appL(), w, v)
				prompt := a.promptDlg
				a.promptDlg = nil
				prompt.do("HEAD", false)
			default:
				a.checkoutBranch(appL(), w, v, v.git.branches.list[1])
			}
			if mode == "viewer" || mode == "current" || mode == "worktree" {
				tt.Frame()
				if calls.Load() != 0 || len(a.targetBranches) != 0 {
					t.Fatal("no-op sent")
				}
				return
			}
			until(t, tt, "branch done", func() bool { return len(a.targetBranches) == 1 && a.targetBranches[0].done })
			if calls.Load() != 1 || a.err != "" || len(a.toasts) != 0 || v.git.busy != "" {
				t.Fatalf("result %s calls=%d", a.err, calls.Load())
			}
			if received.Expected != v.git.identity || received.WorkspaceID != v.wsID || received.Action == rpc.GitBranchCreate && received.FromOID != strings.Repeat("a", 40) || mode == "head-revision" && received.RevisionOID != strings.Repeat("a", 40) {
				t.Fatalf("target %+v", received)
			}
		})
	}
}

func TestTargetGitBranchExpiredConfirmation(t *testing.T) {
	for _, action := range []string{"checkout", "new", "revision", "delete-remote"} {
		for _, change := range []string{"oid", "control", "repository", "workspace"} {
			t.Run(action+"/"+change, func(t *testing.T) {
				var calls atomic.Int32
				a, _, v, _ := branchFixture(t, true, func(p rpc.GitBranchParams) (any, error) {
					calls.Add(1)
					return branchResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				a.workspaces[0].Terminals = []terminalInfo{{Agent: "codex", Running: true, AgentState: &agentState{Status: agent.StatusWorking}}}
				a.indexWorkspaces()
				w, b := &a.workspaces[0], v.git.branches.list[1]
				switch action {
				case "checkout":
					a.checkoutBranch(appL(), w, v, b)
				case "new":
					a.askNewBranch(appL(), w, v, "")
					p := a.promptDlg
					a.promptDlg = nil
					p.do("created", true)
				case "revision":
					a.askCheckoutRevision(appL(), w, v)
					p := a.promptDlg
					a.promptDlg = nil
					p.do("other", false)
				case "delete-remote":
					b.Remote, b.Name = true, "origin/other"
					v.git.branches.list = append(v.git.branches.list, b)
					a.askDeleteBranch(appL(), v, b)
				}
				if a.confirmDo == nil || calls.Load() != 0 {
					t.Fatal("confirmation missing")
				}
				confirm := a.confirmDo
				switch change {
				case "oid":
					if action == "new" {
						cp := *v.git.status
						cp.Commit = strings.Repeat("d", 40)
						v.git.status = &cp
					} else {
						v.git.branches.list[len(v.git.branches.list)-1].OID = strings.Repeat("d", 40)
					}
				case "control":
					takeRequestTestControl(t, a)
				case "repository":
					v.git.identity.RootInode++
				case "workspace":
					a.workspaces[0].Path += "-changed"
				}
				confirm()
				a.runPending()
				if calls.Load() != 0 || len(a.targetBranches) != 0 {
					t.Fatal("stale confirmation sent")
				}
			})
		}
	}
}

func TestTargetGitBranchDeleteConfirmationRestore(t *testing.T) {
	var calls atomic.Int32
	a, _, v, tt := branchFixture(t, true, func(p rpc.GitBranchParams) (any, error) {
		n := calls.Add(1)
		out := branchResultFixture(p, rpc.GitFetchSucceeded)
		switch n {
		case 1:
			if p.Action != rpc.GitBranchDelete || p.Force {
				t.Error("initial delete")
			}
			out.Unmerged, out.Started, out.OID = true, false, ""
			out.Logs[0].Err = "branch not fully merged"
		case 2:
			if !p.Force || p.BranchOID != strings.Repeat("c", 40) {
				t.Error("force lost oid")
			}
		case 3:
			if p.Action != rpc.GitBranchCreate || p.Checkout || p.FromOID != strings.Repeat("c", 40) {
				t.Error("restore lost oid")
			}
		}
		return out, nil
	})
	a.askDeleteBranch(appL(), v, v.git.branches.list[1])
	until(t, tt, "unmerged", func() bool { return a.confirmDo != nil })
	if a.err != "" || len(a.toasts) != 0 || !a.targetBranches[0].result.Unmerged || a.targetBranches[0].result.Started {
		t.Fatal("unmerged reported failure")
	}
	a.confirming = false
	a.confirmDo()
	a.runPending()
	until(t, tt, "delete toast", func() bool { return tt.HasText(appL().BranchDeleted("other")) })
	if calls.Load() != 2 {
		t.Fatal("delete count")
	}
	if err := tt.Click(appL().CommonRestore()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "restore", func() bool { return len(a.targetBranches) == 3 && a.targetBranches[2].done })
	if calls.Load() != 3 || a.err != "" {
		t.Fatal("restore did not finish", a.err)
	}
}

func TestTargetGitBranchUnknown(t *testing.T) {
	runTargetUnknownNewOpContract(t, branchWriteContract,
		func(t *testing.T, h func(rpc.DesktopCall, rpc.GitBranchParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
			return branchFixture(t, true, func(p rpc.GitBranchParams) (any, error) { return h(rpc.DesktopCall{}, p) })
		},
		func(a *app, v *filesView, _ *ui.Tester) {
			a.checkoutBranch(appL(), &a.workspaces[0], v, v.git.branches.list[1])
		},
		func(t *testing.T, a *app, tt *ui.Tester) {
			if err := tt.Click(a.confirmVerb); err != nil {
				t.Fatal(err)
			}
		},
		func(t *testing.T, a *app, v *filesView, tt *ui.Tester, _, _ *targetBranchOperation) {
			openFetchConsole(t, a, v, tt)
			if !tt.HasText(locales.In("zh-Hans").FetchQuery()) {
				t.Fatal("closed popup cannot query branch")
			}
		},
	)
}

func TestTargetGitBranchDisconnectAndCancel(t *testing.T) {
	runTargetDisconnectCancelContract(t, branchWriteContract,
		func(t *testing.T, h func(rpc.DesktopCall, rpc.GitBranchParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
			return branchFixture(t, true, func(p rpc.GitBranchParams) (any, error) { return h(rpc.DesktopCall{}, p) })
		},
		func(a *app, v *filesView, _ *ui.Tester) {
			a.checkoutBranch(appL(), &a.workspaces[0], v, v.git.branches.list[1])
		},
		func(a *app, v *filesView) { a.checkoutBranch(appL(), &a.workspaces[0], v, v.git.branches.list[1]) },
		func(a *app, _ *filesView, _ *ui.Tester, s *targetBranchOperation) { a.cancelBranch(appL(), s) },
		func(a *app) { a.branchPop = nil },
		func(a *app, _ *filesView) bool { return a.targetGitReady() },
		nil,
	)
}

func TestLocalDesktopBranchQueuesGit(t *testing.T) {
	runLocalDesktopQueueContract(t, branchWriteContract, true,
		func(t *testing.T, a *app, v *filesView) {
			gitRun(t, v.root, "branch", "other")
			a.loadBranches(v.git)
			pumpSaves(t, []*app{a}, func() bool { return !v.git.branches.loading })
		},
		func(a *app, v *filesView) { a.checkoutBranch(appL(), &a.workspaces[0], v, v.git.branches.list[1]) },
	)
}

func TestPreviewTargetGitBranch(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		for _, mode := range []string{"viewer", "controlled", "unknown"} {
			t.Run(mode+"-"+theme, func(t *testing.T) {
				a, _, v, tt := branchFixture(t, mode != "viewer", func(p rpc.GitBranchParams) (any, error) {
					return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "response lost")
				})
				if mode == "unknown" {
					target := a.gitTarget(&a.workspaces[0], v, v.git)
					s := &targetBranchOperation{target: target, params: branchParams(target, v.git.branches.list[1], rpc.GitBranchCheckout), project: target.project, workspace: target.workspace, request: target.request, unknown: true, what: appL().BranchCheckout(), at: time.Now(), ref: rpc.DesktopOperationRef{Desktop: *a.request().client.Desktop, Sequence: 1}}
					a.targetBranches = append(a.targetBranches, s)
					a.holdBranch(s, v.git)
					openFetchConsole(t, a, v, tt)
				}
				savePNG(t, newPreviewTester(a, dark), "git-branch-"+mode+"-"+theme+".png")
			})
		}
	})
}

func TestTargetGitBranchKeyboardAndMenus(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		t.Run(map[bool]string{false: "viewer", true: "controlled"}[controlled], func(t *testing.T) {
			var calls atomic.Int32
			a, _, _, tt := branchFixture(t, controlled, func(p rpc.GitBranchParams) (any, error) {
				calls.Add(1)
				return branchResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			tt.Frame()
			m := locales.In("zh-Hans")
			if tt.HasText(m.BranchNewEllipsis()) != controlled || tt.HasText(m.BranchCheckoutRevisionEllipsis()) != controlled {
				t.Fatalf("wrong action visibility controlled=%v writable=%v texts=%v", controlled, a.branchControls(), tt.Texts())
			}
			if err := tt.Click("other"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			for _, label := range []string{m.BranchCheckout(), m.BranchNewFrom("other"), m.BranchRenameEllipsis(), m.BranchNewWorkspaceFrom("other"), m.CommonDelete(), m.BranchCheckoutRebaseOnto("target-main"), m.BranchMergeInto("other", "target-main"), m.BranchRebaseOnto("target-main", "other")} {
				if tt.HasText(label) != controlled {
					t.Fatal("wrong menu visibility", label)
				}
			}
			if !tt.HasText(m.BranchShowInLog()) || tt.HasText(m.BranchRevealWorktree()) || tt.HasText(m.BranchCopyWorktreePath()) {
				t.Fatal("wrong static menu visibility")
			}
			tt.Key(0, ui.KeyEscape)
			tt.Frame()
			a.openBranches(&a.workspaces[0])
			tt.Frame()
			if err := tt.Click(m.BranchSearch()); err != nil {
				t.Fatal(err)
			}
			tt.Type("other")
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			if controlled {
				until(t, tt, "keyboard checkout", func() bool { return len(a.targetBranches) == 1 && a.targetBranches[0].done })
			}
			if calls.Load() != map[bool]int32{false: 0, true: 1}[controlled] || a.err != "" {
				t.Fatal("keyboard routing", a.err)
			}
		})
	}
}

func TestLocalDesktopBranchNewWaitsForQueue(t *testing.T) {
	runLocalDesktopUnknownConfirmQueueContract(t, branchWriteContract,
		func(t *testing.T, a *app, v *filesView) {
			gitRun(t, v.root, "branch", "other")
			a.loadBranches(v.git)
			pumpSaves(t, []*app{a}, func() bool { return !v.git.branches.loading })
		},
		func(a *app, v *filesView) { a.checkoutBranch(appL(), &a.workspaces[0], v, gitxBranch(v, "other")) },
	)
}

func TestLegacyBranchActions(t *testing.T) {
	a := previewApp(t)
	root := branchWorkspace(t, a)
	w := &a.workspaces[0]
	w.Terminals = nil
	a.indexWorkspaces()
	tt := newTester(a.build, 1200, 760)
	a.openBranches(w)
	v := a.files[w.ID]
	until(t, tt, "legacy branches", func() bool { return v.git.branches.list != nil })
	if a.typedFetch() {
		t.Fatal("fixture has desktop identity")
	}
	a.checkoutBranch(appL(), w, v, gitxBranch(v, "feat"))
	until(t, tt, "legacy checkout", func() bool { return v.git.busy == "" && gitRun(t, root, "branch", "--show-current") == "feat" })
	oid := gitRun(t, root, "rev-parse", "HEAD")
	a.checkoutCommit(appL(), w, v, v.git, oid)
	until(t, tt, "legacy revision", func() bool { return v.git.busy == "" && gitRun(t, root, "branch", "--show-current") == "" })
	a.askNewBranch(appL(), w, v, oid)
	prompt := a.promptDlg
	a.promptDlg = nil
	prompt.do("legacy-created", false)
	until(t, tt, "legacy create", func() bool { return v.git.busy == "" && gitRun(t, root, "branch", "--list", "legacy-created") != "" })
	a.loadBranches(v.git)
	until(t, tt, "created listed", func() bool { return gitxBranch(v, "legacy-created").Name != "" })
	a.askDeleteBranch(appL(), v, gitxBranch(v, "legacy-created"))
	until(t, tt, "legacy deleted", func() bool { return v.git.busy == "" && gitRun(t, root, "branch", "--list", "legacy-created") == "" })
	if len(a.targetBranches) != 0 {
		t.Fatal("legacy branch used RPC")
	}
}
