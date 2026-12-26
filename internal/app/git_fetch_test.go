package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func fetchResultFixture(p rpc.GitFetchParams, status string) rpc.GitFetchResult {
	out := rpc.GitFetchResult{Target: p, Status: status, Started: status != rpc.GitFetchConflict, Error: gitOpStatusError(status, "target fetch failed"), Logs: []gitx.Run{}}
	if out.Started {
		log := gitx.Run{ID: 1, OpID: 1, Op: "fetch", Dir: p.Expected.Root, Args: []string{"fetch", "--all"}, Start: time.Now(), Took: time.Millisecond, Done: true, Out: "target fetch output"}
		if out.Error != nil {
			log.Err = out.Error.Message
		}
		log.Canceled = status == rpc.GitFetchCanceled
		out.Logs = []gitx.Run{log}
	}
	return out
}

func fetchDoneFixture(ref rpc.DesktopOperationRef, out rpc.GitFetchResult) rpc.DesktopOperation {
	return gitOpDoneFixture(ref, "git.fetch", out)
}

func fetchFixture(t *testing.T, controlled bool, handler func(rpc.DesktopCall, rpc.GitFetchParams) (any, error)) (*app, *hostControlFixture, *filesView, *fileDoc, *ui.Tester) {
	t.Helper()
	a, f, v, d, tt := targetBlameFixture(t)
	// 这里验收手动入口；自动入口单独用分支按钮和可见性测试。
	a.fetchAt = map[string]time.Time{a.workspaces[0].ProjectID: time.Now()}
	if controlled {
		takeRequestTestControl(t, a)
	}
	wrapDesktopMethod(t, f, "git.fetch", false, handler)
	a.openBranches(&a.workspaces[0])
	until(t, tt, "fetch branch button", func() bool { return v.repos.scanned && tt.HasText(locales.In("zh-Hans").FetchManual()) })
	return a, f, v, d, tt
}

func clickFetch(t *testing.T, tt *ui.Tester) {
	t.Helper()
	label := locales.In("zh-Hans").FetchManual()
	if !tt.HasText(label) {
		label = locales.In("zh-Hans").BranchFetchTip()
	}
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
}

func openFetchConsole(t *testing.T, a *app, v *filesView, tt *ui.Tester) {
	t.Helper()
	a.branchPop = nil
	a.openLog(&a.workspaces[0], "", "")
	until(t, tt, "console tab", func() bool { return tt.HasText(locales.In("zh-Hans").GitConsoleTitle()) })
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if err := tt.Click(locales.In("zh-Hans").GitConsoleTitle()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "console selected", func() bool { return v.console })
}

var fetchWriteContract = targetWriteContract[rpc.GitFetchParams, rpc.GitFetchResult]{
	method:    "git.fetch",
	spec:      &fetchWriteSpec,
	resultFor: fetchResultFixture,
}

func TestTargetGitFetchProduction(t *testing.T) {
	for _, status := range []string{"viewer", rpc.GitFetchSucceeded, rpc.GitFetchFailed, rpc.GitFetchCanceled, rpc.GitFetchTimedOut, rpc.GitFetchConflict} {
		t.Run(status, func(t *testing.T) {
			var calls atomic.Int32
			var target rpc.GitFetchParams
			a, _, v, d, tt := fetchFixture(t, status != "viewer", func(_ rpc.DesktopCall, q rpc.GitFetchParams) (any, error) {
				calls.Add(1)
				target = q
				return fetchResultFixture(q, status), nil
			})
			d.ed.Buffer.Set("unsaved fetch draft")
			buf := d.ed.Buffer
			v.ch.message = "uncommitted message"
			clickFetch(t, tt)
			if status == "viewer" {
				a.startFetch(appL(), &a.workspaces[0], v)
				if calls.Load() != 0 || len(a.targetFetches) != 0 {
					t.Fatal("viewer sent Fetch")
				}
				return
			}
			until(t, tt, "typed fetch complete", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].done })
			s := a.targetFetches[0]
			if s.result == nil || s.result.Status != status || target.Expected != v.git.identity || target.WorkspaceID != "w" || target.WorkspacePath != a.workspaces[0].Path || calls.Load() != 1 {
				t.Fatalf("wrong target or result: %+v %s", target, s.err)
			}
			m := locales.In("zh-Hans")
			if tt.HasText(m.FetchResult(status)) != (status != rpc.GitFetchSucceeded) {
				t.Fatal("wrong result line", tt.Texts())
			}
			if status != rpc.GitFetchSucceeded && status != rpc.GitFetchConflict && !tt.HasText(m.FetchPartial()) {
				t.Fatal("partial update omitted")
			}
			if d.ed.Buffer != buf || buf.String() != "unsaved fetch draft" || v.ch.message != "uncommitted message" || len(a.gitRuns) != 0 || a.consoleLines != 0 {
				t.Fatal("fetch changed drafts or local history")
			}
			a.gitDoKind(appL(), v.git, gitFetch, "Fetch", func(context.Context, string) error { t.Error("remote closure ran"); return nil }, nil)
			assertRemoteFileUnsupported(t, a.err, "git.write")
			a.autoFetch(&a.workspaces[0], v.git.repo, &trackInfo{})
			if calls.Load() != 1 {
				t.Fatal("automatic fetch ran")
			}
		})
	}
}

func TestHideFetchBusyOnlyWhilePending(t *testing.T) {
	a := &app{host: newHostSession(localHostID, "window")}
	g := &gitState{repo: "repo", identity: gitx.RepositoryIdentity{Root: "repo"}, busy: "Fetch", busyKind: gitFetch}
	s := &targetFetch{params: rpc.GitFetchParams{Expected: gitx.RepositoryIdentity{Root: "repo"}}}
	a.targetFetches = []*targetFetch{s}
	if !a.hideFetchBusy(g) {
		t.Fatal("in-progress fetch showed a second busy line")
	}
	g.queue = []gitOp{{}}
	if a.hideFetchBusy(g) {
		t.Fatal("queued operation hid the busy line")
	}
	g.queue = nil
	s.result, s.done = &rpc.GitFetchResult{Status: rpc.GitFetchSucceeded}, true
	if a.hideFetchBusy(g) {
		t.Fatal("completed fetch hid why the button stays disabled")
	}
	if !(&app{}).hideFetchBusy(g) {
		t.Fatal("legacy fetch busy line was not hidden")
	}
}

func TestTargetGitFetchUnknownAndNewOperation(t *testing.T) {
	var calls atomic.Int32
	a, f, v, _, tt := fetchFixture(t, true, func(_ rpc.DesktopCall, _ rpc.GitFetchParams) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "response lost")
	})
	clickFetch(t, tt)
	until(t, tt, "unknown fetch", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].unknown })
	old := a.targetFetches[0]
	setOperationHandlers(f, func(ref rpc.DesktopOperationRef) (any, error) {
		if ref != old.ref {
			t.Error("query changed ref")
		}
		return rpc.DesktopOperation{DesktopOperationRef: ref, State: "unknown"}, nil
	}, nil)
	m := locales.In("zh-Hans")
	if err := tt.Click(m.FetchQuery()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "unknown queried", func() bool { return !old.checking })
	if err := tt.Click(m.FetchRefresh()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "current state refreshed", func() bool { return a.fetchWritable(v) })
	if !old.pending() || !old.unknown || calls.Load() != 1 {
		t.Fatal("read resolved or resent unknown operation")
	}
	clickFetch(t, tt)
	tt.Frame()
	if a.confirmDo == nil || calls.Load() != 1 || !tt.HasText(m.FetchNewBody()) {
		t.Fatal("new fetch missing explicit confirmation")
	}
	if err := tt.Click(m.FetchNewAction()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "new operation unknown", func() bool { return len(a.targetFetches) == 2 && a.targetFetches[1].unknown })
	next := a.targetFetches[1]
	if next.ref == old.ref || !old.acknowledged || calls.Load() != 2 {
		t.Fatal("new operation reused old ref")
	}
	setOperationHandlers(f, func(ref rpc.DesktopOperationRef) (any, error) {
		return fetchDoneFixture(ref, fetchResultFixture(old.params, rpc.GitFetchSucceeded)), nil
	}, nil)
	a.toasts = nil
	a.queryFetch(appL(), old)
	until(t, tt, "old archived", func() bool { return old.done })
	if !next.pending() || a.fetchFor(v.git) != next || next.result != nil || len(a.toasts) != 0 {
		t.Fatal("late old result affected new operation")
	}
	if ops := a.fetchConsole("p"); len(ops) != 2 || ops[0].target != old || len(ops[1].runs) != 0 {
		t.Fatal("late log assigned to new operation")
	}
}

func TestTargetGitFetchExpiredConfirmation(t *testing.T) {
	for _, change := range []string{"control", "host", "repository", "workspace"} {
		t.Run(change, func(t *testing.T) {
			var calls atomic.Int32
			a, _, v, _, tt := fetchFixture(t, true, func(_ rpc.DesktopCall, _ rpc.GitFetchParams) (any, error) {
				calls.Add(1)
				return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "response lost")
			})
			clickFetch(t, tt)
			until(t, tt, "unknown", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].unknown })
			a.startFetch(appL(), &a.workspaces[0], v)
			if a.confirmDo == nil {
				t.Fatal("no confirmation")
			}
			confirm := a.confirmDo
			switch change {
			case "control":
				takeRequestTestControl(t, a)
			case "host":
				a.host.detach()
			case "repository":
				v.git.identity.RootInode++
			case "workspace":
				a.workspaces[0].Path += "-moved"
			}
			confirm()
			a.runPending()
			if calls.Load() != 1 || len(a.targetFetches) != 1 {
				t.Fatal("stale confirmation sent new operation")
			}
		})
	}
}

func TestTargetGitFetchDisconnectAndCancel(t *testing.T) {
	runTargetDisconnectCancelContract(t, fetchWriteContract,
		func(t *testing.T, h func(rpc.DesktopCall, rpc.GitFetchParams) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester) {
			a, f, v, _, tt := fetchFixture(t, true, h)
			return a, f, v, tt
		},
		func(_ *app, _ *filesView, tt *ui.Tester) { clickFetch(t, tt) },
		func(a *app, v *filesView) { a.startFetch(appL(), &a.workspaces[0], v) },
		func(_ *app, _ *filesView, tt *ui.Tester, _ *targetFetch) {
			if err := tt.Click(locales.In("zh-Hans").BranchCancelFetch()); err != nil {
				t.Fatal(err)
			}
		},
		nil,
		func(a *app, v *filesView) bool { return a.fetchWritable(v) },
		func(t *testing.T, tt *ui.Tester) {
			// 进行中只有按钮转圈，没有状态行和查询按钮
			tt.Frame()
			if tt.HasText(locales.In("zh-Hans").FetchQuery()) || tt.HasText(locales.In("zh-Hans").FetchManual()) {
				t.Fatal("running fetch showed a status row or the fetch button", tt.Texts())
			}
		},
	)
}

func TestTargetGitFetchConsoleAndCapacity(t *testing.T) {
	a, _, v, _, tt := fetchFixture(t, true, func(_ rpc.DesktopCall, q rpc.GitFetchParams) (any, error) {
		out := fetchResultFixture(q, rpc.GitFetchSucceeded)
		out.LogsTruncated = true
		return out, nil
	})
	clickFetch(t, tt)
	until(t, tt, "fetch logs", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].done })
	s := a.targetFetches[0]
	a.gitRuns = []gitx.Run{{ID: 1, OpID: 1, Dir: v.root, Op: "local", Done: true, Start: time.Now()}, {ID: -1, Dir: v.root, Op: "terminal", Done: true, Start: time.Now()}}
	if ops := a.fetchConsole("p"); len(ops) != 1 || ops[0].key() == int64(1) || ops[0].key() == int64(-1) {
		t.Fatal("target IDs collide")
	}
	a.finishFetch(s, *s.result, a.request(), appL())
	if len(a.fetchConsole("p")) != 1 || len(a.gitRuns) != 2 {
		t.Fatal("target result duplicated logs")
	}
	openFetchConsole(t, a, v, tt)
	until(t, tt, "target console", func() bool { return tt.HasText("target fetch output") })
	m := locales.In("zh-Hans")
	if !tt.HasText(m.FetchConsoleScope()) || !tt.HasText(m.FetchLogsTruncated()) {
		t.Fatal("console scope missing", tt.Texts())
	}
	if _, err := os.Stat(filepath.Join(a.home, "git-console.jsonl")); err == nil {
		t.Fatal("target history persisted in local console")
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if err := tt.Click(m.GitConsoleClear()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(a.fetchConsole("p")) != 0 {
		t.Fatalf("clear did not hide target logs: cleared=%v at=%v texts=%v", a.state.GitConsoleClearedAt, s.at, tt.Texts())
	}
	a.targetFetches = nil
	for range targetFetchBytes / rpc.GitFetchResultLimit {
		a.targetFetches = append(a.targetFetches, &targetFetch{})
	}
	if a.reserveFetch() || len(a.targetFetches) != targetFetchBytes/rpc.GitFetchResultLimit {
		t.Fatal("capacity discarded unresolved refs")
	}
	a.targetFetches[0].done, a.targetFetches[1].done = true, true
	if !a.reserveFetch() {
		t.Fatal("finished operations still reserve maximum response space")
	}
	a.targetFetches = []*targetFetch{{done: true}, {}}
	pending := a.targetFetches[1]
	if !a.reserveFetchWithin(2, targetFetchBytes) || len(a.targetFetches) != 1 || a.targetFetches[0] != pending {
		t.Fatal("count limit discarded pending ref or retained completed history")
	}
}

func TestTargetGitFetchLateResultBudget(t *testing.T) {
	a := previewApp(t)
	budget := 2*rpc.GitFetchResultLimit + rpc.GitFetchParamsLimit + 4096
	var old []*targetFetch
	for i := range 4 {
		if !a.reserveFetchWithin(500, budget) {
			t.Fatal("could not reserve next operation")
		}
		s := &targetFetch{
			ref:          rpc.DesktopOperationRef{Desktop: rpc.DesktopIdentity{ClientID: "window", InstanceID: "daemon", Epoch: 1}, Sequence: uint64(i + 1)},
			params:       rpc.GitFetchParams{WorkspaceID: "w", WorkspacePath: "/repo", Expected: rpc.GitRepositoryIdentity{Root: "/repo", GitDir: "/repo/.git", CommonDir: "/repo/.git", RootInode: 1, GitInode: 2, CommonInode: 2}},
			unknown:      true,
			acknowledged: true,
		}
		a.targetFetches = append(a.targetFetches, s)
		old = append(old, s)
	}
	if len(a.targetFetches) >= len(old) || !a.reserveFetchWithin(500, budget) {
		t.Fatal("acknowledgement released reservation or blocked replacement")
	}
	next := &targetFetch{}
	a.targetFetches = append(a.targetFetches, next)
	for _, s := range old {
		out := fetchResultFixture(s.params, rpc.GitFetchFailed)
		text := strings.Repeat("\x01", 4<<10)
		out.Logs[0].Out, out.Logs[0].Err, out.Error.Message = text, text, text
		if raw, _ := json.Marshal(out); len(raw) > rpc.GitFetchResultLimit {
			t.Fatal("fixture exceeds response limit")
		}
		a.finishFetch(s, out, a.request(), appL())
		if slices.Contains(a.targetFetches, s) != (s.result != nil) {
			t.Fatal("late result restored evicted history or discarded retained history")
		}
	}
	used := 0
	for _, s := range a.targetFetches {
		params, _ := json.Marshal(s.params)
		used += len(params) + len(s.err) + len(s.project) + len(s.workspace) + len(s.ref.Desktop.ClientID) + len(s.ref.Desktop.InstanceID) + 1024
		if !s.done {
			used += rpc.GitFetchResultLimit
		} else {
			result, _ := json.Marshal(s.result)
			used += len(result)
		}
	}
	if used > budget || next.done || next.result != nil {
		t.Fatalf("late results changed replacement or exceeded budget: %d > %d", used, budget)
	}
}

func TestTargetGitFetchEvictedQuery(t *testing.T) {
	a, f, _, _, tt := fetchFixture(t, true, func(_ rpc.DesktopCall, _ rpc.GitFetchParams) (any, error) {
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "response lost")
	})
	clickFetch(t, tt)
	until(t, tt, "unknown fetch", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].unknown })
	old := a.targetFetches[0]
	old.acknowledged = true
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var queries atomic.Int32
	setOperationHandlers(f, func(ref rpc.DesktopOperationRef) (any, error) {
		queries.Add(1)
		close(entered)
		<-release
		return fetchDoneFixture(ref, fetchResultFixture(old.params, rpc.GitFetchSucceeded)), nil
	}, nil)
	a.queryFetch(appL(), old)
	waitConnectionEvent(t, entered)
	if !a.reserveFetchWithin(1, targetFetchBytes) || len(a.targetFetches) != 0 {
		t.Fatal("acknowledged record not reclaimed")
	}
	next := &targetFetch{params: old.params}
	a.targetFetches = append(a.targetFetches, next)
	release <- struct{}{}
	until(t, tt, "evicted query returned", func() bool { return !old.checking })
	if old.result != nil || next.done || len(a.targetFetches) != 1 || a.targetFetches[0] != next {
		t.Fatal("evicted query restored history or changed next operation")
	}
	a.queryFetch(appL(), old)
	if old.checking || queries.Load() != 1 {
		t.Fatal("evicted callback started an unreserved query")
	}
}

func TestTargetGitFetchSymlinkDiscovery(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "workspace-root", true: "external-repository"}[nested], func(t *testing.T) {
			var got rpc.GitFetchParams
			a, f, v, _, tt := fetchFixture(t, true, func(_ rpc.DesktopCall, q rpc.GitFetchParams) (any, error) {
				got = q
				return fetchResultFixture(q, rpc.GitFetchSucceeded), nil
			})
			id := v.git.identity
			parent := t.TempDir()
			alias := filepath.Join(parent, "linked")
			if err := os.Symlink(id.Root, alias); err != nil {
				t.Fatal(err)
			}
			path, real := alias, id.Root
			if nested {
				path, real = parent, parent
			}
			a.workspaces[0].Path, v.root = path, path
			a.fetchAt[fetchKey(a.workspaces[0].ProjectID, fetchRel(&a.workspaces[0], alias))] = time.Now()
			a.indexWorkspaces()
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				if p.Method == "git.discover" {
					return rpc.GitDiscoverResult{RealPath: real, Repos: []rpc.GitRepository{{Root: alias, Real: id.Root, Identity: id}}}, nil
				}
				return next(ctx, p)
			})
			v.repos.scanned = false
			a.scanRepos(v)
			until(t, tt, "symlink repository discovered", func() bool { return v.repos.scanned && v.git.repo == alias && v.git.real == id.Root })
			a.openBranches(&a.workspaces[0])
			until(t, tt, "symlink fetch branch button", func() bool { return v.repos.scanned && tt.HasText(locales.In("zh-Hans").FetchManual()) })
			clickFetch(t, tt)
			until(t, tt, "symlink fetch", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].done })
			if got.Expected != id || got.WorkspacePath != path || v.git.repo == id.Root || a.fetchFor(v.git) != a.targetFetches[0] {
				t.Fatalf("wrong symlink target: %+v", got)
			}
		})
	}
}

func TestManualFetchLocalCompatibility(t *testing.T) {
	a := previewApp(t)
	root := gitWorkspace(t, a)
	remote := filepath.Join(t.TempDir(), "source")
	gitRun(t, root, "clone", "-q", root, remote)
	gitRun(t, remote, "branch", "fetch-only")
	gitRun(t, root, "remote", "add", "origin", remote)
	// 抑制自动 Fetch 抢跑，确保按钮处于就绪态以测试手动点击 Fetch。
	a.fetchAt = map[string]time.Time{a.workspaces[0].ProjectID: time.Now()}
	prevTrace := gitx.Trace
	a.traceGit()
	t.Cleanup(func() { gitx.Trace = prevTrace })
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	v := openChanges(t, a, tt)
	a.openBranches(&a.workspaces[0])
	tt.Frame()
	clickFetch(t, tt)
	until(t, tt, "local fetch", func() bool { return v.git.busy == "" && len(a.gitRuns) > 0 && a.gitRuns[len(a.gitRuns)-1].Done })
	if got := gitRun(t, root, "rev-parse", "refs/remotes/origin/fetch-only"); got != gitRun(t, remote, "rev-parse", "fetch-only") {
		t.Fatal("local fetch did not update tracking ref")
	}
	if len(a.targetFetches) != 0 {
		t.Fatal("legacy local fetch used desktop operations")
	}
}

func TestPreviewTargetGitFetch(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		a, _, v, _, tt := fetchFixture(t, true, func(_ rpc.DesktopCall, _ rpc.GitFetchParams) (any, error) {
			return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "desktop operation response was lost; inspect its status before trying again")
		})
		a.workspaces[0].Project = "remote"
		a.indexWorkspaces()
		clickFetch(t, tt)
		until(t, tt, "unknown fetch preview", func() bool { return len(a.targetFetches) == 1 && a.targetFetches[0].unknown })
		savePNG(t, newPreviewTester(a, dark), "remote-git-fetch-unknown-"+theme+".png")
		s := a.targetFetches[0]
		s.unknown, s.err = false, ""
		savePNG(t, newPreviewTester(a, dark), "remote-git-fetch-running-"+theme+".png")
		out := fetchResultFixture(s.params, rpc.GitFetchTimedOut)
		out.Error.Message, out.Logs[0].Err, out.LogsTruncated = "timed out", "timed out", true
		a.finishFetch(s, out, a.request(), appL())
		openFetchConsole(t, a, v, tt)
		until(t, tt, "fetch console preview", func() bool { return tt.HasText("target fetch output") })
		savePNG(t, newPreviewTester(a, dark), "remote-git-fetch-console-"+theme+".png")
	})
}
