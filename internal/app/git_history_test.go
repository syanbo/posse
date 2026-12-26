package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func historyResultFixture(p rpc.GitHistoryParams, status string) rpc.GitHistoryResult {
	common := fetchResultFixture(p.GitFetchParams, status)
	out := rpc.GitHistoryResult{Target: p.Metadata(), Status: common.Status, Started: common.Started, Error: common.Error, Logs: common.Logs}
	args := []string{"-c", "commit.cleanup=whitespace", "-c", "rebase.abbreviateCommands=false", "rebase", "-i", "--autostash", "--no-autosquash", "--root"}
	if p.Action == rpc.GitHistoryReset {
		args = []string{"reset", "--" + p.Mode, p.OID}
	}
	if p.Action == rpc.GitHistoryReword && p.OID == p.Head {
		args = []string{"commit", "--amend", "--only", "-F", "-"}
	}
	if len(out.Logs) > 0 {
		out.Logs[0].Op, out.Logs[0].Args = "history", args
	}
	return out
}

func historyAppFixture(t *testing.T, controlled bool, handler func(rpc.GitHistoryParams) (any, error)) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f, v := integrateAppFixture(t, controlled, func(rpc.GitIntegrateParams) (any, error) { t.Error("unexpected integrate"); return nil, nil })
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		switch p.Method {
		case "git.history":
			var q rpc.GitHistoryParams
			json.Unmarshal(p.Params, &q)
			return handler(q)
		case "git.remotesContaining":
			var q rpc.GitRemotesContainingParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitRemotesContainingResult{Identity: q.Expected, OID: q.OID, Remotes: []string{}}, nil
		case "git.commitFiles":
			var q rpc.GitCommitFilesParams
			json.Unmarshal(p.Params, &q)
			if !q.FullMessage {
				t.Error("missing body flag")
			}
			return rpc.GitCommitFilesResult{Identity: q.Expected, Commit: gitx.CommitInfo{Hash: q.Hash, Subject: "subject"}, Files: []gitx.FileChange{}, FullMessage: "subject\n\nbody"}, nil
		}
		return next(ctx, p)
	})
	return a, f, v
}

func historyInfo(v *filesView) gitx.CommitInfo {
	return gitx.CommitInfo{Hash: v.git.status.Commit, Parents: []string{strings.Repeat("b", 40)}, Subject: "subject"}
}

func invokeHistory(a *app, v *filesView, action string) {
	mode := ""
	if action == rpc.GitHistoryReset {
		mode = "soft"
	}
	a.historyAction(appL(), &a.workspaces[0], v, v.git, historyInfo(v), action, mode)
}

var historyWriteContract = targetWriteContract[rpc.GitHistoryParams, rpc.GitHistoryResult]{
	method:      "git.history",
	spec:        &historyWriteSpec,
	resultFor:   historyResultFixture,
	busySlot:    func(g *gitState) *targetHistoryOperation { return g.busyHistory },
	checkCommon: true,
}

func TestTargetGitHistoryActions(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		for _, action := range []string{"reset", "reword", "squash", "drop"} {
			t.Run(map[bool]string{true: "control", false: "viewer"}[controlled]+"/"+action, func(t *testing.T) {
				var calls, reads atomic.Int32
				a, f, v := historyAppFixture(t, controlled, func(p rpc.GitHistoryParams) (any, error) {
					calls.Add(1)
					if p.Action != action || p.Head != strings.Repeat("a", 40) || p.Current != "main" {
						t.Error(p)
					}
					return historyResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
					if p.Method == "git.remotesContaining" || p.Method == "git.commitFiles" {
						reads.Add(1)
					}
					return next(ctx, p)
				})
				invokeHistory(a, v, action)
				if !controlled {
					if calls.Load() != 0 || reads.Load() != 0 || a.confirmDo != nil || a.promptDlg != nil || a.err != "" {
						t.Fatal("viewer acted")
					}
					return
				}
				if action == "drop" {
					pumpSaves(t, []*app{a}, func() bool { return a.confirmDo != nil })
					a.confirmDo()
					a.runPending()
				}
				if action == "reword" || action == "squash" {
					pumpSaves(t, []*app{a}, func() bool { return a.promptDlg != nil || a.err != "" })
					if a.promptDlg == nil {
						t.Fatal(a.err)
					}
					a.promptDlg.do("new message", false)
				}
				pumpSaves(t, []*app{a}, func() bool { return len(a.targetHistories) == 1 && a.targetHistories[0].done })
				if calls.Load() != 1 || a.err != "" || v.git.busy != "" {
					t.Fatal("action failed", calls.Load(), a.err)
				}
			})
		}
	}
}

func TestTargetGitHistoryExpiredConfirmation(t *testing.T) {
	for _, change := range []string{"none", "head", "branch", "identity", "control", "disconnect"} {
		t.Run(change, func(t *testing.T) {
			var calls atomic.Int32
			a, _, v := historyAppFixture(t, true, func(p rpc.GitHistoryParams) (any, error) {
				calls.Add(1)
				return historyResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			a.workspaces[0].Terminals = []terminalInfo{{Agent: "codex", Running: true, AgentState: &agentState{Status: agent.StatusWorking}}}
			a.indexWorkspaces()
			invokeHistory(a, v, "reset")
			pumpSaves(t, []*app{a}, func() bool { return a.confirmDo != nil })
			send := a.confirmDo
			switch change {
			case "head":
				v.git.status.Commit = strings.Repeat("c", 40)
			case "branch":
				v.git.status.Head = "other"
			case "identity":
				v.git.identity.RootInode++
			case "control":
				a.host.mu.Lock()
				a.host.current.Controlled = false
				a.host.mu.Unlock()
			case "disconnect":
				a.host.detach()
			}
			send()
			a.runPending()
			if change == "none" {
				pumpSaves(t, []*app{a}, func() bool { return len(a.targetHistories) == 1 && a.targetHistories[0].done })
				if calls.Load() != 1 {
					t.Fatal("not sent")
				}
			} else if calls.Load() != 0 || len(a.targetHistories) != 0 {
				t.Fatal("stale confirmation sent")
			}
		})
	}
}

func TestTargetGitHistoryUnknownCancelQuery(t *testing.T) {
	runTargetUnknownCancelQueryContract(t, historyWriteContract,
		func(t *testing.T, h func(rpc.GitHistoryParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return historyAppFixture(t, true, h)
		},
		func(a *app, v *filesView) { invokeHistory(a, v, "reset") },
		nil,
	)
}

func TestLocalDesktopHistoryUnknownConfirmationQueue(t *testing.T) {
	runLocalDesktopUnknownConfirmQueueContract(t, historyWriteContract, nil, func(a *app, v *filesView) {
		g := v.git
		target := a.gitTarget(&a.workspaces[0], v, g)
		p := rpc.GitHistoryParams{GitFetchParams: target.params, Action: rpc.GitHistoryReset, Mode: "soft", OID: g.status.Commit, Head: g.status.Commit, Current: g.status.Head}
		a.startTargetHistory(appL(), target, "History", p, nil, nil)
	})
}

func TestTargetGitHistoryRediscoveryHold(t *testing.T) {
	runTargetRediscoveryHoldContract(t, historyWriteContract,
		func(t *testing.T, h func(rpc.GitHistoryParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return historyAppFixture(t, true, h)
		},
		func(a *app, v *filesView) { invokeHistory(a, v, "reset") },
	)
}

func TestLocalDesktopHistoryRediscoveryHold(t *testing.T) {
	runLocalRediscoveryHoldContract(t, historyWriteContract, func(g *gitState) *targetHistoryOperation {
		return &targetHistoryOperation{params: rpc.GitHistoryParams{GitFetchParams: rpc.GitFetchParams{Expected: g.identity}}, unknown: true, what: "History"}
	})
}

func TestTargetGitHistoryProductionMenu(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		t.Run(map[bool]string{true: "control", false: "viewer"}[controlled], func(t *testing.T) {
			a, _, v := historyAppFixture(t, controlled, func(rpc.GitHistoryParams) (any, error) { t.Error("menu sent without click"); return nil, nil })
			d := &fileDoc{fileDocument: &fileDocument{}, log: &logDoc{root: v.git.repo}}
			ci := historyInfo(v)
			tt := newTester(func() {
				menuButton(ui.Button("Open"), func(menu *popMenu) { a.commitMenu(menu, &a.workspaces[0], v, d, ci) })
			}, 900, 600)
			tt.Frame()
			if err := tt.Click("Open"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			m := locales.In("zh-Hans")
			for _, label := range []string{m.LogResetHere(), m.LogRewordEllipsis(), m.LogSquashEllipsis(), m.LogDropEllipsis()} {
				if tt.HasText(label) != controlled {
					t.Fatal("history menu visibility", label, tt.Texts())
				}
			}
		})
	}
}

func TestPreviewTargetHistoryAndMerge(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		for _, controlled := range []bool{false, true} {
			a, _, v, _, tt := targetDivergenceFixture(t)
			if controlled {
				takeRequestTestControl(t, a)
			}
			waitTargetBase(t, v, tt)
			preview := newPreviewTester(a, dark)
			if preview.HasText(locales.In("zh-Hans").BranchSync()) != controlled {
				t.Fatal("wrong sync visibility")
			}
			savePNG(t, preview, "git-history-base-"+map[bool]string{true: "control", false: "viewer"}[controlled]+"-"+theme+".png")
		}
		a, _, v := historyAppFixture(t, true, func(rpc.GitHistoryParams) (any, error) { return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost") })
		invokeHistory(a, v, "reset")
		pumpSaves(t, []*app{a}, func() bool { return len(a.targetHistories) == 1 && a.targetHistories[0].unknown })
		tt := newTester(func() { a.gitConsole(&a.workspaces[0], v) }, 900, 500)
		tt.SetDark(dark)
		tt.Frame()
		if !tt.HasText(locales.In("zh-Hans").FetchQuery()) || !tt.HasText(locales.In("zh-Hans").CommonCancel()) {
			t.Fatal("missing unknown controls")
		}
		savePNG(t, tt, "git-history-unknown-"+theme+".png")
	})
}
