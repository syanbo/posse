package app

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func integrateResultFixture(p rpc.GitIntegrateParams, status string) rpc.GitIntegrateResult {
	common := fetchResultFixture(p.GitFetchParams, status)
	out := rpc.GitIntegrateResult{Target: p, Status: common.Status, Started: common.Started, Error: common.Error, Logs: common.Logs}
	if len(out.Logs) > 0 {
		out.Logs[0].Op, out.Logs[0].Args = "integrate", rpc.GitIntegrateArgs(p)
	}
	return out
}

func integrateAppFixture(t *testing.T, controlled bool, handler func(rpc.GitIntegrateParams) (any, error)) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f, v := commitAppFixture(t, controlled, func(rpc.GitCommitParams) (any, error) { t.Error("unexpected commit"); return nil, nil })
	g := v.git
	g.status.Head = "main"
	g.branches.list = []gitx.Branch{{Name: "main", OID: g.status.Commit, Current: true}, {Name: "topic", OID: strings.Repeat("c", 40)}}
	wrapDesktopMethod(t, f, "git.integrate", true, func(_ rpc.DesktopCall, q rpc.GitIntegrateParams) (any, error) { return handler(q) })
	return a, f, v
}

func invokeIntegrate(a *app, v *filesView, action string) {
	w, g := &a.workspaces[0], v.git
	switch action {
	case "merge", "rebase", "checkout-rebase":
		a.integrateBranch(appL(), w, v, g.branches.list[1], g.branches.list[0], action)
	case "cherry-pick", "revert":
		a.integrateCommits(appL(), w, v, g, action, []string{strings.Repeat("c", 40)})
	default:
		a.integrateProgress(appL(), w, v, g, action, g.status.Operation)
	}
}

var integrateWriteContract = targetWriteContract[rpc.GitIntegrateParams, rpc.GitIntegrateResult]{
	method:      "git.integrate",
	spec:        &integrateWriteSpec,
	resultFor:   integrateResultFixture,
	busySlot:    func(g *gitState) *targetIntegrateOperation { return g.busyIntegrate },
	checkCommon: true,
}

func TestTargetGitIntegrateActions(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		for _, action := range []string{"merge", "rebase", "checkout-rebase", "cherry-pick", "revert", "continue", "skip", "abort"} {
			t.Run(map[bool]string{false: "viewer", true: "control"}[controlled]+"/"+action, func(t *testing.T) {
				var calls atomic.Int32
				a, _, v := integrateAppFixture(t, controlled, func(p rpc.GitIntegrateParams) (any, error) {
					calls.Add(1)
					if p.Action != action || p.Head != strings.Repeat("a", 40) || p.Current != "main" {
						t.Error("wrong inputs", p)
					}
					return integrateResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				if action == "continue" || action == "skip" || action == "abort" {
					v.git.status.Operation = "cherry-pick"
				}
				invokeIntegrate(a, v, action)
				if !controlled {
					if calls.Load() != 0 || a.err != "" || a.confirmDo != nil || len(a.targetIntegrations) != 0 {
						t.Fatal("viewer called integration", a.err)
					}
					return
				}
				if action == "abort" {
					if a.confirmDo == nil {
						t.Fatal("missing abort confirmation")
					}
					a.confirmDo()
					a.runPending()
				} else if a.confirmDo != nil {
					t.Fatal("unnecessary confirmation")
				}
				pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].done })
				if calls.Load() != 1 || a.err != "" || v.git.busy != "" {
					t.Fatal("action failed", calls.Load(), a.err)
				}
			})
		}
	}
}

func TestTargetGitIntegrateExpiredConfirmation(t *testing.T) {
	for _, action := range []string{"merge", "rebase", "checkout-rebase", "cherry-pick", "revert", "abort"} {
		for _, change := range []string{"none", "head", "branch", "repository", "workspace", "control", "operation", "disconnect"} {
			t.Run(action+"/"+change, func(t *testing.T) {
				var calls atomic.Int32
				a, _, v := integrateAppFixture(t, true, func(p rpc.GitIntegrateParams) (any, error) {
					calls.Add(1)
					return integrateResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				a.workspaces[0].Terminals = []terminalInfo{{Agent: "codex", Running: true, AgentState: &agentState{Status: agent.StatusWorking}}}
				a.indexWorkspaces()
				if action == "abort" {
					v.git.status.Operation = "merge"
				}
				invokeIntegrate(a, v, action)
				send := a.confirmDo
				if send == nil || calls.Load() != 0 {
					t.Fatal("missing guard or confirmation")
				}
				switch change {
				case "head":
					v.git.status.Commit = strings.Repeat("d", 40)
				case "branch":
					v.git.branches.list[1].OID = strings.Repeat("d", 40)
				case "repository":
					v.git.identity.RootInode++
				case "workspace":
					a.workspaces[0].Path += "/changed"
					a.indexWorkspaces()
				case "control":
					a.host.mu.Lock()
					a.host.current.Controlled = false
					a.host.mu.Unlock()
				case "operation":
					v.git.status.Operation = "rebase"
				case "disconnect":
					a.host.detach()
					a.runPending()
				}
				send()
				a.runPending()
				allowed := change == "none" || change == "branch" && (action == "cherry-pick" || action == "revert" || action == "abort")
				if allowed {
					pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].done })
					if calls.Load() != 1 {
						t.Fatal("not sent")
					}
				} else if calls.Load() != 0 || len(a.targetIntegrations) != 0 || a.err != "" {
					t.Fatal("expired confirmation sent", a.err)
				}
			})
		}
	}
}

func TestTargetGitIntegrateUnknownCancelQuery(t *testing.T) {
	runTargetUnknownCancelQueryContract(t, integrateWriteContract,
		func(t *testing.T, h func(rpc.GitIntegrateParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return integrateAppFixture(t, true, h)
		},
		func(a *app, v *filesView) { invokeIntegrate(a, v, "merge") },
		nil,
	)
}

func TestTargetGitIntegrateCompletion(t *testing.T) {
	for _, mode := range []string{"success", "failure", "disconnect", "lost-control", "closed-dialog"} {
		t.Run(mode, func(t *testing.T) {
			entered, gate := make(chan struct{}), make(chan struct{})
			defer close(gate)
			var refreshes, cancels atomic.Int32
			a, f, v := integrateAppFixture(t, true, func(p rpc.GitIntegrateParams) (any, error) {
				close(entered)
				<-gate
				status := rpc.GitFetchSucceeded
				if mode == "failure" {
					status = rpc.GitFetchFailed
				}
				return integrateResultFixture(p, status), nil
			})
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				if p.Method == "git.status" {
					refreshes.Add(1)
				}
				return next(ctx, p)
			})
			setOperationHandlers(f, nil, func(rpc.DesktopOperationCancel) (any, error) { cancels.Add(1); return nil, nil })
			invokeIntegrate(a, v, "merge")
			waitConnectionEvent(t, entered)
			s, originalSelected, pop := a.targetIntegrations[0], a.selected, &branchPopup{}
			a.branchPop = pop
			switch mode {
			case "disconnect":
				a.host.detach()
				a.runPending()
			case "lost-control":
				a.host.mu.Lock()
				a.host.current.Controlled = false
				a.host.mu.Unlock()
			case "closed-dialog":
				a.confirmDo, a.promptDlg = nil, nil
			}
			gate <- struct{}{}
			pumpSaves(t, []*app{a}, func() bool { return s.done })
			if mode == "success" || mode == "closed-dialog" {
				pumpSaves(t, []*app{a}, func() bool { return refreshes.Load() > 0 })
			} else if refreshes.Load() != 0 {
				t.Fatal("stale or failed completion refreshed")
			}
			if cancels.Load() != 0 || a.selected != originalSelected || a.branchPop != pop {
				t.Fatal("completion canceled or switched view")
			}
		})
	}
}

func TestTargetGitIntegrateUnknownQueueRechecks(t *testing.T) {
	var calls atomic.Int32
	a, _, v := integrateAppFixture(t, true, func(rpc.GitIntegrateParams) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost")
	})
	invokeIntegrate(a, v, "merge")
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].unknown })
	s, g := a.targetIntegrations[0], v.git
	g.queue = append(g.queue, gitOp{ready: func() { g.status.Commit = strings.Repeat("e", 40) }})
	invokeIntegrate(a, v, "merge")
	if a.confirmDo == nil {
		t.Fatal("unknown lacked confirmation")
	}
	a.confirmDo()
	a.runPending()
	if !s.acknowledged || calls.Load() != 1 || len(g.queue) != 0 || g.busy != "" {
		t.Fatal("stale operation sent after queue")
	}
}

func TestTargetGitIntegrateBanner(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		for _, operation := range []string{"merge", "cherry-pick", "rebase", "revert"} {
			t.Run(operation+map[bool]string{true: "control", false: "viewer"}[controlled], func(t *testing.T) {
				var calls atomic.Int32
				a, _, v := integrateAppFixture(t, controlled, func(p rpc.GitIntegrateParams) (any, error) {
					calls.Add(1)
					if p.Action != "skip" {
						t.Error("conflicting continue executed")
					}
					return integrateResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				g := v.git
				g.status.Operation, g.status.Entries = operation, []gitx.Entry{{Path: "same.txt", Conflict: true}}
				tt := newTester(func() { a.operationBanner(&a.workspaces[0], v, g) }, 700, 200)
				tt.Frame()
				m := locales.In("zh-Hans")
				if controlled {
					if !tt.HasText(m.CommonContinue()) || !tt.HasText(m.GitAbort()) {
						t.Fatal("missing controls", tt.Texts())
					}
					tt.Click(m.CommonContinue())
					tt.Frame()
					if calls.Load() != 0 {
						t.Fatal("conflicting continue sent")
					}
					if operation == "cherry-pick" || operation == "rebase" {
						if err := tt.Click(m.GitSkipCommit()); err != nil {
							t.Fatal(err)
						}
						tt.Frame()
						pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].done })
						if calls.Load() != 1 {
							t.Fatal("skip not sent")
						}
					}
				} else if slices.Contains(tt.Texts(), m.CommonContinue()) || slices.Contains(tt.Texts(), m.GitAbort()) || slices.Contains(tt.Texts(), m.GitSkipCommit()) || calls.Load() != 0 {
					t.Fatal("viewer controls", tt.Texts())
				}
			})
		}
	}
}

func TestPreviewTargetGitIntegrate(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		for _, controlled := range []bool{false, true} {
			a, f, v := integrateAppFixture(t, controlled, func(p rpc.GitIntegrateParams) (any, error) {
				return integrateResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			id := v.git.identity
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				if p.Method == "git.status" {
					return rpc.GitStatusResult{Identity: id, Status: &gitx.Status{Head: "main", Commit: strings.Repeat("a", 40), IndexID: strings.Repeat("b", 64), Operation: "cherry-pick", Entries: []gitx.Entry{{Path: "same.txt", X: 'U', Y: 'U', Conflict: true}}}}, nil
				}
				return next(ctx, p)
			})
			a.openFilesPanel(&a.workspaces[0], sideChanges)
			v.git.status.Operation, v.git.status.Entries = "cherry-pick", []gitx.Entry{{Path: "same.txt", Conflict: true}}
			tt := newPreviewTester(a, dark)
			m := locales.In("zh-Hans")
			if !tt.HasText(m.GitOperationConflicts(m.GitOpCherryPick(), 1)) || slices.Contains(tt.Texts(), m.GitAbort()) != controlled {
				t.Fatal("wrong integrate preview", tt.Texts())
			}
			savePNG(t, tt, "git-integrate-"+map[bool]string{true: "control", false: "viewer"}[controlled]+"-"+theme+".png")
		}
	})
}

func localIntegrateTrigger(a *app, v *filesView) {
	g := v.git
	target := a.gitTarget(&a.workspaces[0], v, g)
	p := rpc.GitIntegrateParams{GitFetchParams: target.params, Action: rpc.GitIntegrateRevert, Head: g.status.Commit, Current: g.status.Head, OIDs: []string{g.status.Commit}}
	a.startTargetIntegrate(appL(), target, "Integrate", p, nil, nil)
}

func TestLocalDesktopIntegrateQueue(t *testing.T) {
	runLocalDesktopQueueContract(t, integrateWriteContract, false, nil, localIntegrateTrigger)
}

func TestLocalDesktopIntegrateUnknownConfirmationQueue(t *testing.T) {
	runLocalDesktopUnknownConfirmQueueContract(t, integrateWriteContract, nil, localIntegrateTrigger)
}

func TestTargetGitIntegrateProductionMenus(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		for _, action := range []string{"merge", "rebase", "checkout-rebase", "cherry-pick", "revert"} {
			t.Run(action+map[bool]string{true: "control", false: "viewer"}[controlled], func(t *testing.T) {
				var calls atomic.Int32
				a, _, v := integrateAppFixture(t, controlled, func(p rpc.GitIntegrateParams) (any, error) {
					calls.Add(1)
					if p.Action != action {
						t.Error(p.Action)
					}
					return integrateResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				g, w := v.git, &a.workspaces[0]
				b, cur := g.branches.list[1], g.branches.list[0]
				ci := gitx.CommitInfo{Hash: b.OID, Parents: []string{cur.OID}, Subject: "topic"}
				d := &fileDoc{fileDocument: &fileDocument{}, log: &logDoc{root: g.repo}}
				tt := newTester(func() {
					menuButton(ui.Button("Open"), func(menu *popMenu) {
						if action == "cherry-pick" || action == "revert" {
							a.commitMenu(menu, w, v, d, ci)
						} else {
							a.branchMenu(menu, w, v, b, cur, "", nil, false)
						}
					})
				}, 900, 600)
				tt.Frame()
				if err := tt.Click("Open"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				m := locales.In("zh-Hans")
				label := map[string]string{"merge": m.BranchMergeInto("topic", "main"), "rebase": m.BranchRebaseOnto("main", "topic"), "checkout-rebase": m.BranchCheckoutRebaseOnto("main"), "cherry-pick": m.GitCherryPick(), "revert": m.LogRevertCommit()}[action]
				if !controlled {
					if slices.Contains(tt.Texts(), label) || calls.Load() != 0 {
						t.Fatal("viewer menu contains integration", tt.Texts())
					}
					return
				}
				if err := tt.Click(label); err != nil {
					t.Fatal(label, err, tt.Texts())
				}
				tt.Frame()
				pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].done })
				if calls.Load() != 1 {
					t.Fatal("menu did not send once")
				}
			})
		}
	}
}

func TestTargetGitIntegrateCompareOrder(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		t.Run(map[bool]string{true: "control", false: "viewer"}[controlled], func(t *testing.T) {
			older, newer := strings.Repeat("c", 40), strings.Repeat("d", 40)
			var calls atomic.Int32
			a, _, v := integrateAppFixture(t, controlled, func(p rpc.GitIntegrateParams) (any, error) {
				calls.Add(1)
				if !slices.Equal(p.OIDs, []string{older, newer}) {
					t.Error("compare changed application order", p.OIDs)
				}
				return integrateResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			cd := &compareDoc{root: v.git.repo, cur: "main", other: "topic", picked: []string{newer, older}, onlyOther: []gitx.CommitInfo{{Hash: newer}, {Hash: older}}}
			tt := newTester(func() { a.comparePick(&a.workspaces[0], v, cd) }, 640, 100)
			tt.Frame()
			label := locales.In("zh-Hans").GitCherryPick()
			if !controlled {
				if _, ok := tt.Find(label); ok {
					t.Fatal("viewer compare offered pick")
				}
				return
			}
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].done })
			if calls.Load() != 1 {
				t.Fatal("compare did not send once")
			}
		})
	}
}

func TestTargetGitIntegrateConsole(t *testing.T) {
	a, _, v := integrateAppFixture(t, true, func(rpc.GitIntegrateParams) (any, error) { return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost") })
	invokeIntegrate(a, v, "merge")
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetIntegrations) == 1 && a.targetIntegrations[0].unknown })
	tt := newTester(func() { a.gitConsole(&a.workspaces[0], v) }, 800, 500)
	tt.Frame()
	m := locales.In("zh-Hans")
	if !tt.HasText(m.FetchQuery()) || !tt.HasText(m.CommonCancel()) || tt.HasText(m.FetchConsoleScope()) {
		t.Fatal("missing recovery controls", tt.Texts())
	}
}

func TestTargetGitIntegrateRediscoveryHold(t *testing.T) {
	runTargetRediscoveryHoldContract(t, integrateWriteContract,
		func(t *testing.T, h func(rpc.GitIntegrateParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return integrateAppFixture(t, true, h)
		},
		func(a *app, v *filesView) { invokeIntegrate(a, v, "merge") },
	)
}

func TestLocalDesktopIntegrateRediscoveryHold(t *testing.T) {
	runLocalRediscoveryHoldContract(t, integrateWriteContract, func(g *gitState) *targetIntegrateOperation {
		return &targetIntegrateOperation{params: rpc.GitIntegrateParams{GitFetchParams: rpc.GitFetchParams{Expected: g.identity}}, unknown: true, what: "Merge"}
	})
}
