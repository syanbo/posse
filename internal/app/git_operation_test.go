package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func gitOpDoneFixture[R any](ref rpc.DesktopOperationRef, method string, out R) rpc.DesktopOperation {
	raw, _ := json.Marshal(out)
	return rpc.DesktopOperation{DesktopOperationRef: ref, Method: method, State: "done", StartedAt: 1, FinishedAt: 2, Result: raw}
}

func gitOpStatusError(status, msg string) *rpc.Error {
	code := map[string]string{
		rpc.GitFetchFailed:   rpc.CodeInternal,
		rpc.GitFetchCanceled: "canceled",
		rpc.GitFetchTimedOut: rpc.CodeTimeout,
		rpc.GitFetchConflict: rpc.CodeConflict,
	}[status]
	if code == "" {
		return nil
	}
	return rpc.Errorf(code, "%s", msg)
}

func interceptDesktopCall(f *hostControlFixture, fn func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error)) {
	f.mu.Lock()
	normal := f.desktopCall
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		return fn(ctx, p, normal)
	}
	f.mu.Unlock()
}

func wrapDesktopMethod[P any](t *testing.T, f *hostControlFixture, method string, requireSeq bool, handler func(rpc.DesktopCall, P) (any, error)) {
	t.Helper()
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		if p.Method != method {
			return next(ctx, p)
		}
		var q P
		if err := json.Unmarshal(p.Params, &q); err != nil {
			return nil, err
		}
		if requireSeq && p.Sequence == 0 {
			t.Error("missing sequence")
		}
		return handler(p, q)
	})
}

func setOperationHandlers(f *hostControlFixture, op func(rpc.DesktopOperationRef) (any, error), cancel func(rpc.DesktopOperationCancel) (any, error)) {
	f.mu.Lock()
	if op != nil {
		f.operation = op
	}
	if cancel != nil {
		f.cancelOperation = cancel
	}
	f.mu.Unlock()
}

func reconnectAndTakeControl(t *testing.T, a *app) rpc.DesktopIdentity {
	t.Helper()
	old := a.request().client
	a.host.detach()
	a.runPending()
	if err := a.host.connect(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	takeRequestTestControl(t, a)
	return *a.request().client.Desktop
}

func setupLocalGitRepo(t *testing.T, name, email string, withOrigin bool) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f := localDesktopFixture(t)
	connectLocalDesktop(t, a)
	v, _, _ := localDesktopRepo(t, a, f)
	gitRun(t, v.root, "config", "user.name", name)
	gitRun(t, v.root, "config", "user.email", email)
	gitRun(t, v.root, "add", ".")
	gitRun(t, v.root, "commit", "-qm", "initial")
	if withOrigin {
		gitRun(t, v.root, "remote", "add", "origin", v.root)
		gitRun(t, v.root, "config", "branch.main.remote", "origin")
		gitRun(t, v.root, "config", "branch.main.merge", "refs/heads/main")
		gitRun(t, v.root, "update-ref", "refs/remotes/origin/main", "HEAD")
	} else {
		os.WriteFile(filepath.Join(v.root, "new"), []byte("new"), 0600)
	}
	a.scanRepos(v)
	pumpSaves(t, []*app{a}, func() bool { return v.repos.scanned && !v.repos.scanning })
	if withOrigin {
		a.loadBranches(v.git)
		pumpSaves(t, []*app{a}, func() bool { return !v.git.branches.loading })
	}
	var err error
	v.git.status, err = gitx.ReadStatus(t.Context(), v.root)
	if err != nil {
		t.Fatal(err)
	}
	return a, f, v
}

func withPreviewThemes(t *testing.T, fn func(dark bool, theme string)) {
	t.Helper()
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		theme := "light"
		if dark {
			theme = "dark"
		}
		fn(dark, theme)
	}
}

func attachRemotePreviewApp(t *testing.T, a *app) *app {
	t.Helper()
	p := previewApp(t)
	p.host, p.viewID = a.host, "remote"
	p.workspaces, p.projects, p.selected, p.files = a.workspaces, a.projects, a.selected, a.files
	p.indexWorkspaces()
	p.activeTerm = map[string]string{}
	return p
}

type desktopGate struct {
	entered, release, returned chan struct{}
	calls                      atomic.Int32
	once                       sync.Once
}

func (g *desktopGate) unblock() { g.once.Do(func() { close(g.release) }) }

func (g *desktopGate) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("desktop call did not enter")
	}
}

func blockFirstDesktopCall(t *testing.T, f *hostControlFixture, method string) *desktopGate {
	t.Helper()
	g := &desktopGate{entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	t.Cleanup(g.unblock)
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		if p.Method == method && g.calls.Add(1) == 1 {
			out, err := next(ctx, p)
			close(g.entered)
			<-g.release
			close(g.returned)
			return out, err
		}
		return next(ctx, p)
	})
	return g
}

func failDesktopMethod(f *hostControlFixture, method string, err error) (*atomic.Int32, *atomic.Bool) {
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		if p.Method == method {
			calls.Add(1)
			if fail.Load() {
				return nil, err
			}
		}
		return next(ctx, p)
	})
	return &calls, &fail
}

// targetWriteContract 封装通用写入状态机契约测试所需的操作钩子。
type targetWriteContract[P, R any] struct {
	method      string
	spec        *gitWriteSpec[P, R]
	resultFor   func(P, string) R
	busySlot    func(*gitState) *targetGitOp[P, R]
	checkCommon bool
	afterCancel bool
	commitMsg   string
}

func runTargetUnknownNewOpContract[P, R any](
	t *testing.T,
	c targetWriteContract[P, R],
	setup func(*testing.T, func(rpc.DesktopCall, P) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester),
	trigger func(*app, *filesView, *ui.Tester),
	clickConfirm func(*testing.T, *app, *ui.Tester),
	afterOldDone func(*testing.T, *app, *filesView, *ui.Tester, *targetGitOp[P, R], *targetGitOp[P, R]),
) {
	t.Helper()
	var calls, queries atomic.Int32
	a, f, v, tt := setup(t, func(_ rpc.DesktopCall, _ P) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "response lost")
	})
	list := c.spec.slice(a)
	trigger(a, v, tt)
	until(t, tt, "unknown op", func() bool { return len(*list) == 1 && (*list)[0].unknown })
	old := (*list)[0]
	setOperationHandlers(f, func(ref rpc.DesktopOperationRef) (any, error) {
		queries.Add(1)
		if ref != old.ref {
			t.Error("query changed ref")
		}
		return rpc.DesktopOperation{DesktopOperationRef: ref, State: "unknown"}, nil
	}, nil)
	c.spec.query(a, appL(), old)
	until(t, tt, "query original", func() bool { return !old.checking })
	if queries.Load() != 1 || calls.Load() != 1 || (c.busySlot != nil && c.busySlot(v.git) != old) {
		t.Fatal("unknown resent or released")
	}
	trigger(a, v, tt)
	tt.Frame()
	if a.confirmDo == nil || calls.Load() != 1 {
		t.Fatal("new op did not require confirmation")
	}
	clickConfirm(t, a, tt)
	until(t, tt, "new op", func() bool { return len(*list) == 2 && (*list)[1].unknown })
	next := (*list)[1]
	if next.ref == old.ref || !old.acknowledged || calls.Load() != 2 {
		t.Fatal("new reference missing")
	}
	setOperationHandlers(f, func(ref rpc.DesktopOperationRef) (any, error) {
		return gitOpDoneFixture(ref, c.method, c.resultFor(old.params, rpc.GitFetchSucceeded)), nil
	}, nil)
	a.toasts = nil
	c.spec.query(a, appL(), old)
	until(t, tt, "old result", func() bool { return old.done })
	if !next.pending() || next.result != nil || len(a.toasts) != 0 || (c.busySlot != nil && c.busySlot(v.git) != next) {
		t.Fatal("old result resolved new op")
	}
	if afterOldDone != nil {
		afterOldDone(t, a, v, tt, old, next)
	}
}

func runTargetUnknownCancelQueryContract[P, R any](
	t *testing.T,
	c targetWriteContract[P, R],
	setup func(t *testing.T, handler func(P) (any, error)) (*app, *hostControlFixture, *filesView),
	trigger func(*app, *filesView),
	extraCheck func(t *testing.T, a *app, v *filesView, s *targetGitOp[P, R]),
) {
	t.Helper()
	var calls, cancels atomic.Int32
	a, f, v := setup(t, func(P) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost response")
	})
	trigger(a, v)
	list := c.spec.slice(a)
	pumpSaves(t, []*app{a}, func() bool { return len(*list) == 1 && (*list)[0].unknown })
	s := (*list)[0]
	params := s.params
	g := v.git
	var other *gitState
	if c.checkCommon {
		other = &gitState{v: v, repo: g.repo + "/other", identity: g.identity}
		other.identity.Root, other.identity.GitDir = other.repo, other.repo+"/.git"
		v.repos.list = append(v.repos.list, other)
		a.gitNext(other)
		if c.busySlot(g) != s || c.busySlot(other) != s {
			t.Fatal("unknown did not hold common-dir")
		}
	} else if c.busySlot(g) != s {
		t.Fatal("unknown released repository")
	}
	current := reconnectAndTakeControl(t, a)
	setOperationHandlers(f,
		func(ref rpc.DesktopOperationRef) (any, error) {
			if ref != s.ref {
				t.Error("query changed ref")
			}
			return gitOpDoneFixture(ref, c.method, c.resultFor(params, rpc.GitFetchSucceeded)), nil
		},
		func(p rpc.DesktopOperationCancel) (any, error) {
			cancels.Add(1)
			if p.Operation != s.ref || p.Desktop != current {
				t.Error("wrong cancel identity/ref")
			}
			return rpc.DesktopOperation{DesktopOperationRef: s.ref, Method: c.method, State: "running", StartedAt: 1}, nil
		},
	)
	c.spec.cancel(a, appL(), s)
	pumpSaves(t, []*app{a}, func() bool { return !s.canceling })
	if s.done || c.busySlot(g) != s || cancels.Load() != 1 {
		t.Fatal("cancel receipt completed operation")
	}
	c.spec.query(a, appL(), s)
	pumpSaves(t, []*app{a}, func() bool { return s.done })
	if calls.Load() != 1 || g.busy != "" || (other != nil && other.busy != "") || !reflect.DeepEqual(params, s.params) {
		t.Fatal("query resent or changed params")
	}
	if extraCheck != nil {
		extraCheck(t, a, v, s)
	}
}

func runTargetDisconnectCancelContract[P, R any](
	t *testing.T,
	c targetWriteContract[P, R],
	setup func(t *testing.T, handler func(rpc.DesktopCall, P) (any, error)) (*app, *hostControlFixture, *filesView, *ui.Tester),
	trigger func(*app, *filesView, *ui.Tester),
	retrigger func(*app, *filesView),
	clickCancel func(*app, *filesView, *ui.Tester, *targetGitOp[P, R]),
	afterStart func(*app),
	waitReady func(*app, *filesView) bool,
	beforeCancelCheck func(*testing.T, *ui.Tester),
) {
	t.Helper()
	for _, cancelState := range []string{"running", "unknown", "done"} {
		t.Run(cancelState, func(t *testing.T) {
			entered, finish := make(chan struct{}), make(chan struct{})
			defer close(finish)
			var calls, cancels atomic.Int32
			a, f, v, tt := setup(t, func(_ rpc.DesktopCall, q P) (any, error) {
				calls.Add(1)
				close(entered)
				<-finish
				return c.resultFor(q, rpc.GitFetchSucceeded), nil
			})
			trigger(a, v, tt)
			waitConnectionEvent(t, entered)
			if afterStart != nil {
				afterStart(a)
			}
			s := (*c.spec.slice(a))[0]
			oldClient := a.request().client
			a.host.detach()
			a.runPending()
			if calls.Load() != 1 || cancels.Load() != 0 || !s.pending() {
				t.Fatal("disconnect changed operation")
			}
			if err := a.host.connect(context.Background(), oldClient); err != nil {
				t.Fatal(err)
			}
			// 查看身份仍可查询，但不可取消；重新接管才用新的控制身份。
			setOperationHandlers(f, func(ref rpc.DesktopOperationRef) (any, error) {
				return rpc.DesktopOperation{DesktopOperationRef: ref, Method: c.method, State: "running", StartedAt: 1}, nil
			}, nil)
			c.spec.cancel(a, appL(), s)
			if cancels.Load() != 0 {
				t.Fatal("viewer canceled")
			}
			c.spec.query(a, appL(), s)
			until(t, tt, "running queried", func() bool { return !s.checking })
			takeRequestTestControl(t, a)
			a.markDirty()
			tt.Frame()
			current := *a.request().client.Desktop
			if current == s.ref.Desktop {
				t.Fatal("control identity not replaced")
			}
			var opHandler func(rpc.DesktopOperationRef) (any, error)
			if cancelState == "done" {
				opHandler = func(ref rpc.DesktopOperationRef) (any, error) {
					return gitOpDoneFixture(ref, c.method, c.resultFor(s.params, rpc.GitFetchCanceled)), nil
				}
			}
			setOperationHandlers(f, opHandler, func(p rpc.DesktopOperationCancel) (any, error) {
				cancels.Add(1)
				if p.Desktop != current || p.Operation != s.ref {
					t.Error("cancel borrowed old control or changed ref")
				}
				switch cancelState {
				case "unknown":
					return rpc.DesktopOperation{DesktopOperationRef: s.ref, State: "unknown"}, nil
				case "done":
					return gitOpDoneFixture(s.ref, c.method, c.resultFor(s.params, rpc.GitFetchCanceled)), nil
				default:
					return rpc.DesktopOperation{DesktopOperationRef: s.ref, Method: c.method, State: "running", StartedAt: 1}, nil
				}
			})
			until(t, tt, "reconnected ready", func() bool { return waitReady(a, v) })
			retrigger(a, v)
			if calls.Load() != 1 || a.confirmDo != nil {
				t.Fatal("running operation allowed another operation")
			}
			if beforeCancelCheck != nil {
				beforeCancelCheck(t, tt)
			}
			clickCancel(a, v, tt, s)
			until(t, tt, "cancel reply", func() bool { return cancels.Load() == 1 && !s.canceling && !s.checking })
			if cancelState == "done" {
				if !s.done || s.result == nil || gitOpResultMeta(*s.result).status != rpc.GitFetchCanceled {
					t.Fatalf("cancel result: %+v", s)
				}
			} else if s.done || !s.pending() || s.unknown != (cancelState == "unknown") {
				t.Fatal("cancel acknowledgement treated as completed")
			}
			// 迟到执行响应不能把已核对的取消改成成功，也不能通知新控制代次。
			a.toasts = nil
			finish <- struct{}{}
			until(t, tt, "original response", func() bool { return s.done })
			if len(a.toasts) != 0 || calls.Load() != 1 {
				t.Fatal("late response notified or resent")
			}
		})
	}
}

func runLocalDesktopQueueContract[P, R any](
	t *testing.T,
	c targetWriteContract[P, R],
	withOrigin bool,
	prepareRepo func(*testing.T, *app, *filesView),
	trigger func(*app, *filesView),
) {
	t.Helper()
	for _, state := range []string{rpc.GitFetchSucceeded, rpc.GitFetchFailed, rpc.GitFetchCanceled, rpc.GitFetchTimedOut, rpc.GitFetchConflict, "unknown"} {
		t.Run(state, func(t *testing.T) {
			a, f, v := setupLocalGitRepo(t, "Op test", "op@example.invalid", withOrigin)
			if prepareRepo != nil {
				prepareRepo(t, a, v)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			var calls, queued atomic.Int32
			wrapDesktopMethod(t, f, c.method, false, func(_ rpc.DesktopCall, q P) (any, error) {
				calls.Add(1)
				close(entered)
				<-release
				if state == "unknown" {
					return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost")
				}
				return c.resultFor(q, state), nil
			})
			trigger(a, v)
			waitConnectionEvent(t, entered)
			s := (*c.spec.slice(a))[0]
			g := v.git
			msg := c.commitMsg
			if msg == "" {
				msg = "queued"
			}
			a.gitDo(appL(), g, "Commit", func(ctx context.Context, root string) error {
				queued.Add(1)
				return gitx.Commit(ctx, root, msg, false, true)
			})
			if c.busySlot(g) != s || len(g.queue) != 1 || queued.Load() != 0 {
				t.Fatal("running op did not hold queue")
			}
			release <- struct{}{}
			pumpSaves(t, []*app{a}, func() bool { return s.done || s.unknown })
			if state == "unknown" {
				if queued.Load() != 0 || c.busySlot(g) != s {
					t.Fatal("unknown released queue")
				}
				setOperationHandlers(f,
					func(ref rpc.DesktopOperationRef) (any, error) {
						if ref != s.ref {
							t.Error("changed original ref")
						}
						return gitOpDoneFixture(ref, c.method, c.resultFor(s.params, rpc.GitFetchSucceeded)), nil
					},
					func(p rpc.DesktopOperationCancel) (any, error) {
						return rpc.DesktopOperation{DesktopOperationRef: p.Operation, Method: c.method, State: "running", StartedAt: 1}, nil
					},
				)
				if c.afterCancel {
					c.spec.cancel(a, appL(), s)
					pumpSaves(t, []*app{a}, func() bool { return !s.canceling })
					if s.done || queued.Load() != 0 || c.busySlot(g) != s {
						t.Fatal("cancel acknowledgement released queue")
					}
				}
				c.spec.query(a, appL(), s)
			}
			pumpSaves(t, []*app{a}, func() bool { return g.busy == "" && queued.Load() == 1 })
			if calls.Load() != 1 || len(g.queue) != 0 || c.busySlot(g) != nil {
				t.Fatalf("queue did not resume once: %s", a.err)
			}
			if c.commitMsg != "" && gitRun(t, v.root, "log", "-1", "--format=%s") != c.commitMsg {
				t.Fatal("queued commit missing")
			}
		})
	}
}

func runLocalDesktopUnknownConfirmQueueContract[P, R any](
	t *testing.T,
	c targetWriteContract[P, R],
	prepareRepo func(*testing.T, *app, *filesView),
	trigger func(*app, *filesView),
) {
	t.Helper()
	a, f, v := setupLocalGitRepo(t, "Op test", "op@example.invalid", false)
	if prepareRepo != nil {
		prepareRepo(t, a, v)
	}
	var calls atomic.Int32
	wrapDesktopMethod(t, f, c.method, false, func(_ rpc.DesktopCall, q P) (any, error) {
		if calls.Add(1) == 1 {
			return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost")
		}
		return c.resultFor(q, rpc.GitFetchSucceeded), nil
	})
	g := v.git
	list := c.spec.slice(a)
	trigger(a, v)
	pumpSaves(t, []*app{a}, func() bool { return len(*list) == 1 && (*list)[0].unknown })
	old := (*list)[0]
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	a.gitDo(appL(), g, "Queued Git", func(ctx context.Context, root string) error {
		close(entered)
		<-release
		_, err := gitx.ReadStatus(ctx, root)
		return err
	})
	trigger(a, v)
	if a.confirmDo == nil || calls.Load() != 1 || old.acknowledged {
		t.Fatal("unknown operation lacked confirmation")
	}
	a.confirming = false
	a.confirmDo()
	a.runPending()
	waitConnectionEvent(t, entered)
	if !old.acknowledged || calls.Load() != 1 || g.busy != "Queued Git" {
		t.Fatal("new operation overtook queued Git")
	}
	release <- struct{}{}
	pumpSaves(t, []*app{a}, func() bool { return len(*list) == 2 && (*list)[1].done })
	if calls.Load() != 2 || old.ref == (*list)[1].ref {
		t.Fatal("new operation reused original")
	}
}

func runTargetRediscoveryHoldContract[P, R any](
	t *testing.T,
	c targetWriteContract[P, R],
	setup func(*testing.T, func(P) (any, error)) (*app, *hostControlFixture, *filesView),
	trigger func(*app, *filesView),
) {
	t.Helper()
	a, _, v := setup(t, func(P) (any, error) { return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost") })
	trigger(a, v)
	list := c.spec.slice(a)
	pumpSaves(t, []*app{a}, func() bool { return len(*list) == 1 && (*list)[0].unknown })
	s, old := (*list)[0], v.git
	v.repos.list = nil
	v.repos.scanned = false
	a.scanTargetRepos(v)
	pumpSaves(t, []*app{a}, func() bool { return v.repos.scanned && !v.repos.scanning })
	if v.git == old || c.busySlot(v.git) != s {
		t.Fatal("rediscovery lost pending operation")
	}
	a.stashPush(appL(), v, v.git)
	if a.promptDlg != nil || len(a.targetStashes) != 0 {
		t.Fatal("rediscovery allowed another write")
	}
	s.done = true
	c.spec.release(a, s)
	if v.git.busy != "" {
		t.Fatal("rediscovered view retained completed operation")
	}
}

func runLocalRediscoveryHoldContract[P, R any](t *testing.T, c targetWriteContract[P, R], makeOp func(*gitState) *targetGitOp[P, R]) {
	t.Helper()
	a, f := localDesktopFixture(t)
	connectLocalDesktop(t, a)
	v, _, _ := localDesktopRepo(t, a, f)
	g := v.git
	s := makeOp(g)
	list := c.spec.slice(a)
	*list = append(*list, s)
	c.spec.hold(a, s, g)
	v.repos.list = nil
	a.applyRepos(v, gitx.Discovery{RealPath: v.root, Repos: []gitx.Repo{{Root: g.repo, Real: g.real}}}, false, time.Time{}, map[string]gitx.RepositoryIdentity{g.repo: g.identity})
	if v.git == g || c.busySlot(v.git) != s {
		t.Fatal("local discovery lost pending operation")
	}
}
