package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stashResultFixture(p rpc.GitStashParams, status string) rpc.GitStashResult {
	out := rpc.GitStashResult{Target: p.Metadata(), Status: status, Started: status != rpc.GitFetchConflict, Logs: []gitx.Run{}}
	if status != rpc.GitFetchSucceeded {
		code := rpc.CodeInternal
		switch status {
		case rpc.GitFetchConflict:
			code = rpc.CodeConflict
		case rpc.GitFetchCanceled:
			code = "canceled"
		case rpc.GitFetchTimedOut:
			code = rpc.CodeTimeout
		}
		out.Error = rpc.Errorf(code, "test result")
	}
	if out.Started {
		args := []string{"stash", p.Action}
		if p.Action == rpc.GitStashPush {
			args = append(args, "--include-untracked")
			if p.MessageHash != rpc.GitCommitHash(nil) {
				args = append(args, "-m", "[message omitted]")
			}
		} else {
			if p.Action != rpc.GitStashDrop {
				args = append(args, "--index")
			}
			args = append(args, "stash@{1}")
		}
		out.Logs = append(out.Logs, gitx.Run{ID: 1, OpID: 1, Op: "stash", Dir: p.Expected.Root, Args: args, Start: time.Now(), Done: true})
	}
	return out
}
func stashDoneFixture(ref rpc.DesktopOperationRef, out rpc.GitStashResult) rpc.DesktopOperation {
	raw, _ := json.Marshal(out)
	return rpc.DesktopOperation{DesktopOperationRef: ref, Method: "git.stash", State: "done", StartedAt: 1, FinishedAt: 2, Result: raw}
}
func stashAppFixture(t *testing.T, controlled bool, handler func(rpc.GitStashParams) (any, error)) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f, v := commitAppFixture(t, controlled, func(rpc.GitCommitParams) (any, error) { t.Error("unexpected commit"); return nil, nil })
	v.git.stashes = []gitx.Stash{{Ref: "stash@{0}", Hash: strings.Repeat("c", 40), Message: "On other: saved changes", Branch: "other", When: time.Now()}}
	stashes := slices.Clone(v.git.stashes)
	f.mu.Lock()
	normal := f.desktopCall
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "git.stash" {
			var q rpc.GitStashParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			return handler(q)
		}
		out, err := normal(ctx, p)
		if p.Method == "git.status" && err == nil {
			result := out.(rpc.GitStatusResult)
			result.Stashes = slices.Clone(stashes)
			return result, nil
		}
		return out, err
	}
	f.mu.Unlock()
	return a, f, v
}
func TestTargetGitStashViewer(t *testing.T) {
	var calls atomic.Int32
	a, _, v := stashAppFixture(t, false, func(p rpc.GitStashParams) (any, error) {
		calls.Add(1)
		return stashResultFixture(p, rpc.GitFetchSucceeded), nil
	})
	g := v.git
	s := g.stashes[0]
	g.autostash, g.autostashConflicts = s.Hash, true
	a.stashPush(appL(), v, g)
	a.stashTake(appL(), v, g, s, rpc.GitStashApply, "Apply", "other", nil)
	a.stashDrop(appL(), v, g, s, false)
	a.stashDrop(appL(), v, g, s, true)
	tt := newTester(func(c *ui.Context) { a.stashRow(c, v, g, s); a.autostashBanner(c, v, g) }, 640, 320)
	tt.Frame()
	if err := tt.Click(s.Message); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.RightClick(s.Message); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("saved changes") || tt.HasText(locales.In("zh-Hans").GitStashPop()) || tt.HasText(locales.In("zh-Hans").GitStashApply()) || tt.HasText(locales.In("zh-Hans").GitStashDeleteEllipsis()) || tt.HasText(locales.In("zh-Hans").CommonDeleteEllipsis()) || calls.Load() != 0 || a.err != "" || a.confirmDo != nil || a.promptDlg != nil {
		t.Fatal("viewer invoked stash", tt.Texts(), a.err)
	}
}

func testBlobOID(data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func TestTargetGitStashDetail(t *testing.T) {
	baseOID := strings.Repeat("1", 40)
	indexOID := strings.Repeat("2", 40)
	untrackedOID := strings.Repeat("3", 40)
	stashOID := strings.Repeat("c", 40)
	oldData := []byte("old\n")
	oldBlobOID := testBlobOID(oldData)
	a, f, v := stashAppFixture(t, false, func(p rpc.GitStashParams) (any, error) {
		t.Error("unexpected stash write")
		return nil, nil
	})
	var secondEntered, releaseSecond chan struct{}
	var secondFinished atomic.Bool
	var fileCalls atomic.Int32
	f.mu.Lock()
	normal := f.desktopCall
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "git.commitFiles":
			var q rpc.GitCommitFilesParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			switch q.Hash {
			case stashOID:
				return rpc.GitCommitFilesResult{
					Identity: q.Expected,
					Commit:   gitx.CommitInfo{Hash: stashOID, Parents: []string{baseOID, indexOID, untrackedOID}},
					DiffBase: baseOID,
					Files:    []gitx.FileChange{{Path: "src/app.go", Status: 'M'}, {Path: "x", Status: 'D'}},
				}, nil
			case untrackedOID:
				if secondEntered != nil {
					close(secondEntered)
					<-releaseSecond
					secondFinished.Store(true)
				}
				return rpc.GitCommitFilesResult{
					Identity: q.Expected,
					Commit:   gitx.CommitInfo{Hash: untrackedOID},
					Files:    []gitx.FileChange{{Path: "shell/reinforce.sh", Status: 'A'}},
				}, nil
			}
		case "git.file":
			var q rpc.GitFileParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			fileCalls.Add(1)
			if q.File == "x" && q.Revision == stashOID {
				t.Errorf("deleted stash file should not read newRev %s", q.Revision)
			}
			return rpc.GitFileResult{
				Identity: q.Expected,
				File:     gitx.FileVersion{Source: q.Source, Revision: q.Revision, Commit: q.Revision, Path: q.File, OID: oldBlobOID, Size: int64(len(oldData))},
			}, nil
		case "git.blobRange":
			var q rpc.GitBlobRangeParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitBlobRangeResult{Identity: q.Expected, OID: q.OID, Size: int64(len(oldData)), Offset: q.Offset, Data: oldData, EOF: true}, nil
		}
		return normal(ctx, p)
	}
	f.mu.Unlock()

	g := v.git
	s := g.stashes[0]
	a.selectStash(v, g, s)
	pumpSaves(t, []*app{a}, func() bool { return v.ch.stash != nil && v.ch.stash.loaded })
	sd := v.ch.stash
	if sd.base != baseOID || sd.untrackedRev != untrackedOID || len(sd.tracked) != 2 || sd.tracked[0].Path != "src/app.go" || len(sd.untracked) != 1 || sd.untracked[0].Path != "shell/reinforce.sh" {
		t.Fatalf("unexpected target stash detail: %+v", sd)
	}
	specs := sd.diffSpecs()
	if len(specs) != 3 || specs[0].oldRev != baseOID || specs[0].newRev != stashOID || !specs[1].newMissing || specs[2].oldRev != "" || specs[2].newRev != untrackedOID || specs[2].stashHash != stashOID {
		t.Fatalf("unexpected target stash diff specs: %+v", specs)
	}
	// 删除项走目标读取时只读旧侧，不读新侧（避免文件转目录时触发 ErrFileNotBlob）
	a.openDiff(&a.workspaces[0], specs[1], specs, true)
	pumpSaves(t, []*app{a}, func() bool { return v.cur != nil && v.cur.diff != nil && v.cur.diff.loaded })
	if fileCalls.Load() != 1 || v.cur.diff.state.Old.String() != "old\n" || v.cur.diff.state.New.String() != "" {
		t.Fatalf("unexpected target deleted diff: calls=%d kind=%v err=%q", fileCalls.Load(), v.cur.kind, v.cur.err)
	}

	// 验证在途第二个 git.commitFiles（stash^3）会在 cancelGitReads 时立即取消并丢弃迟到的旧回复
	v.ch.clearStash()
	secondEntered, releaseSecond = make(chan struct{}), make(chan struct{})
	a.selectStash(v, g, s)
	waitConnectionEvent(t, secondEntered)
	staleSD := v.ch.stash
	oldSeq := staleSD.read.seq
	v.cancelGitReads()
	if v.ch.stash != nil || staleSD.read.seq == oldSeq || staleSD.loading {
		t.Fatalf("cancelGitReads did not stop in-flight stash detail: stash=%v seq=%d/%d loading=%v", v.ch.stash, staleSD.read.seq, oldSeq, staleSD.loading)
	}
	close(releaseSecond)
	pumpSaves(t, []*app{a}, func() bool { return secondFinished.Load() })
	if v.ch.stash != nil || staleSD.loaded || len(staleSD.untracked) != 0 {
		t.Fatalf("stale second git.commitFiles reply was not discarded: stash=%v loaded=%v untracked=%+v", v.ch.stash, staleSD.loaded, staleSD.untracked)
	}
}

func TestLocalDesktopStashDetailTargetRead(t *testing.T) {
	a, f := localDesktopFixture(t)
	connectLocalDesktop(t, a)
	v, _, _ := localDesktopRepo(t, a, f)
	baseOID := strings.Repeat("1", 40)
	indexOID := strings.Repeat("2", 40)
	untrackedOID := strings.Repeat("3", 40)
	stashOID := strings.Repeat("d", 40)
	hiData := []byte("hi\n")
	hiBlobOID := testBlobOID(hiData)
	a.scanRepos(v)
	pumpSaves(t, []*app{a}, func() bool { return v.repos.scanned && !v.repos.scanning })
	g := v.git
	g.stashes = []gitx.Stash{{Ref: "stash@{0}", Hash: stashOID, Message: "On main: local target stash", Branch: "main", When: time.Now()}}

	var commitCalls, fileCalls atomic.Int32
	f.mu.Lock()
	normal := f.desktopCall
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "git.commitFiles":
			commitCalls.Add(1)
			var q rpc.GitCommitFilesParams
			json.Unmarshal(p.Params, &q)
			if q.Hash == stashOID {
				return rpc.GitCommitFilesResult{
					Identity: q.Expected,
					Commit:   gitx.CommitInfo{Hash: stashOID, Parents: []string{baseOID, indexOID, untrackedOID}},
					DiffBase: baseOID,
					Files:    []gitx.FileChange{{Path: "main.go", Status: 'M'}},
				}, nil
			}
			return rpc.GitCommitFilesResult{
				Identity: q.Expected,
				Commit:   gitx.CommitInfo{Hash: untrackedOID},
				Files:    []gitx.FileChange{{Path: "new.txt", Status: 'A'}},
			}, nil
		case "git.file":
			fileCalls.Add(1)
			var q rpc.GitFileParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitFileResult{
				Identity: q.Expected,
				File:     gitx.FileVersion{Source: q.Source, Revision: q.Revision, Commit: q.Revision, Path: q.File, OID: hiBlobOID, Size: int64(len(hiData))},
			}, nil
		case "git.blobRange":
			var q rpc.GitBlobRangeParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitBlobRangeResult{Identity: q.Expected, OID: q.OID, Size: int64(len(hiData)), Offset: q.Offset, Data: hiData, EOF: true}, nil
		}
		return normal(ctx, p)
	}
	f.mu.Unlock()

	a.selectStash(v, g, g.stashes[0])
	pumpSaves(t, []*app{a}, func() bool { return v.ch.stash != nil && v.ch.stash.loaded })
	if commitCalls.Load() != 2 || len(v.ch.stash.tracked) != 1 || len(v.ch.stash.untracked) != 1 {
		t.Fatalf("local desktop should read stash via git.commitFiles: calls=%d stash=%+v", commitCalls.Load(), v.ch.stash)
	}
	specs := v.ch.stash.diffSpecs()
	a.openDiff(&a.workspaces[0], specs[0], specs, true)
	pumpSaves(t, []*app{a}, func() bool { return v.cur != nil && v.cur.diff != nil && v.cur.diff.loaded })
	if fileCalls.Load() != 2 {
		t.Fatalf("local desktop stash diff should read blobs via git.file: calls=%d", fileCalls.Load())
	}
}

func TestTargetGitStashConfirmation(t *testing.T) {
	for _, action := range []string{rpc.GitStashPush, rpc.GitStashApply, rpc.GitStashPop, rpc.GitStashDrop} {
		for _, change := range []string{"none", "head", "index", "entries", "missing", "disconnect"} {
			t.Run(action+"/"+change, func(t *testing.T) {
				var calls atomic.Int32
				a, _, v := stashAppFixture(t, true, func(p rpc.GitStashParams) (any, error) {
					calls.Add(1)
					if p.Action != action || p.Action != rpc.GitStashPush && p.OID != strings.Repeat("c", 40) || strings.Contains(p.OID, "stash@") {
						t.Error("wrong stash identity", p)
					}
					return stashResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				g := v.git
				s := g.stashes[0]
				var send func()
				switch action {
				case rpc.GitStashPush:
					a.stashPush(appL(), v, g)
					if a.promptDlg == nil || !a.promptDlg.optional {
						t.Fatal("missing optional prompt")
					}
					prompt := a.promptDlg
					send = func() { prompt.do("", false) }
				case rpc.GitStashDrop:
					a.stashDrop(appL(), v, g, s, false)
					send = a.confirmDo
				default:
					a.stashTake(appL(), v, g, s, action, "Take", "other", nil)
					send = a.confirmDo
				}
				if send == nil || calls.Load() != 0 {
					t.Fatal("confirmation missing")
				}
				switch change {
				case "head":
					g.status.Commit = strings.Repeat("d", 40)
				case "index":
					g.status.IndexID = strings.Repeat("d", 64)
				case "entries":
					g.status.Entries = append(g.status.Entries, gitx.Entry{Path: "later", X: '?', Y: '?', Untracked: true})
				case "missing":
					g.stashes = nil
				case "disconnect":
					a.host.detach()
					a.runPending()
				}
				send()
				a.runPending()
				allowed := change == "none" || action == rpc.GitStashDrop && (change == "head" || change == "index" || change == "entries") || action == rpc.GitStashPush && change == "missing" || (action == rpc.GitStashApply || action == rpc.GitStashPop) && change == "entries"
				if allowed {
					pumpSaves(t, []*app{a}, func() bool { return len(a.targetStashes) == 1 && a.targetStashes[0].done })
					if calls.Load() != 1 {
						t.Fatal("operation not sent")
					}
				} else if len(a.targetStashes) != 0 || calls.Load() != 0 || a.err != "" {
					t.Fatal("expired confirmation sent", a.err)
				}
			})
		}
	}
}

func TestTargetGitStashUnknownCancelQuery(t *testing.T) {
	var calls, cancels atomic.Int32
	a, f, v := stashAppFixture(t, true, func(rpc.GitStashParams) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost response")
	})
	g := v.git
	oid := g.stashes[0].Hash
	g.autostash, g.autostashSeen = oid, true
	a.stashDrop(appL(), v, g, g.stashes[0], true)
	a.confirmDo()
	a.runPending()
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetStashes) == 1 && a.targetStashes[0].unknown })
	s := a.targetStashes[0]
	params := s.params
	other := &gitState{v: v, repo: g.repo + "/other", identity: g.identity}
	other.identity.Root, other.identity.GitDir = other.repo, other.repo+"/.git"
	v.repos.list = append(v.repos.list, other)
	a.gitNext(other)
	if g.busyStash != s || other.busyStash != s {
		t.Fatal("unknown did not hold common-dir")
	}
	old := a.request().client
	a.host.detach()
	a.runPending()
	if err := a.host.connect(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	takeRequestTestControl(t, a)
	current := *a.request().client.Desktop
	f.mu.Lock()
	f.cancelOperation = func(p rpc.DesktopOperationCancel) (any, error) {
		cancels.Add(1)
		if p.Operation != s.ref || p.Desktop != current {
			t.Error("wrong cancel identity/ref")
		}
		return rpc.DesktopOperation{DesktopOperationRef: s.ref, Method: "git.stash", State: "running", StartedAt: 1}, nil
	}
	f.operation = func(ref rpc.DesktopOperationRef) (any, error) {
		if ref != s.ref {
			t.Error("query changed ref")
		}
		return stashDoneFixture(ref, stashResultFixture(params, rpc.GitFetchSucceeded)), nil
	}
	f.mu.Unlock()
	a.cancelStash(appL(), s)
	pumpSaves(t, []*app{a}, func() bool { return !s.canceling })
	if s.done || g.busyStash != s || other.busyStash != s || cancels.Load() != 1 {
		t.Fatal("cancel receipt completed stash")
	}
	a.queryStash(appL(), s)
	pumpSaves(t, []*app{a}, func() bool { return s.done })
	g.stashes = nil
	tt := newTester(func(c *ui.Context) { a.autostashBanner(c, v, g) }, 640, 200)
	tt.Frame()
	if calls.Load() != 1 || g.busy != "" || other.busy != "" || g.autostash != oid || !reflect.DeepEqual(params, s.params) {
		t.Fatal("query resent or cleared disconnected banner")
	}
}

func TestTargetGitStashCompletion(t *testing.T) {
	for _, mode := range []string{"success", "failure", "disconnect", "lost-control", "closed-dialog"} {
		t.Run(mode, func(t *testing.T) {
			entered, gate := make(chan struct{}), make(chan struct{})
			defer close(gate)
			var refreshes atomic.Int32
			a, f, v := stashAppFixture(t, true, func(p rpc.GitStashParams) (any, error) {
				close(entered)
				<-gate
				status := rpc.GitFetchSucceeded
				if mode == "failure" {
					status = rpc.GitFetchFailed
				}
				return stashResultFixture(p, status), nil
			})
			g := v.git
			oid := g.stashes[0].Hash
			g.autostash = oid
			f.mu.Lock()
			normal := f.desktopCall
			f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
				if p.Method == "git.status" {
					refreshes.Add(1)
				}
				return normal(ctx, p)
			}
			f.mu.Unlock()
			a.stashDrop(appL(), v, g, g.stashes[0], true)
			a.confirmDo()
			a.runPending()
			waitConnectionEvent(t, entered)
			s := a.targetStashes[0]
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
				pumpSaves(t, []*app{a}, func() bool { return refreshes.Load() == 1 })
				if g.autostash != "" {
					t.Fatal("successful banner not cleared")
				}
			} else if g.autostash != oid || refreshes.Load() != 0 {
				t.Fatal("late or failed result changed view")
			}
		})
	}
}

func TestTargetGitStashOwnerHost(t *testing.T) {
	a, _, v := stashAppFixture(t, true, func(rpc.GitStashParams) (any, error) { t.Fatal("unexpected stash"); return nil, nil })
	owner := workspace{ID: "other-workspace", ProjectID: a.workspaces[0].ProjectID, Branch: "other"}
	a.workspaces = append(a.workspaces, owner)
	a.byProject[owner.ProjectID] = append(a.byProject[owner.ProjectID], owner)
	if got := a.stashOwner(v, "other"); got == nil || got.ID != owner.ID {
		t.Fatal("same-host workspace missing")
	}
	v.remote = false
	if a.stashOwner(v, "other") != nil {
		t.Fatal("cross-host workspace offered")
	}
}

func TestTargetGitStashUnknownQueueRechecks(t *testing.T) {
	var calls atomic.Int32
	a, _, v := stashAppFixture(t, true, func(rpc.GitStashParams) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost")
	})
	g := v.git
	target, p, ok := a.stashParams(v, g, rpc.GitStashPush, "")
	if !ok {
		t.Fatal("missing stash target")
	}
	a.startTargetStash(appL(), target, "Stash", p, nil, nil)
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetStashes) == 1 && a.targetStashes[0].unknown })
	s := a.targetStashes[0]
	// ready 回调只在原队列出队后运行，模拟旧操作更新了索引状态。
	g.queue = append(g.queue, gitOp{ready: func() { g.status.IndexID = strings.Repeat("e", 64) }})
	a.startTargetStash(appL(), target, "Stash", p, nil, nil)
	if a.confirmDo == nil {
		t.Fatal("unknown lacked confirmation")
	}
	a.confirmDo()
	a.runPending()
	if !s.acknowledged || calls.Load() != 1 || len(a.targetStashes) != 1 || len(g.queue) != 0 || g.busy != "" {
		t.Fatal("stale stash sent after queued change")
	}
}

func TestTargetGitStashConsole(t *testing.T) {
	a, _, v := stashAppFixture(t, true, func(rpc.GitStashParams) (any, error) { return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost") })
	target, p, ok := a.stashParams(v, v.git, rpc.GitStashPush, "")
	if !ok {
		t.Fatal("missing stash target")
	}
	a.startTargetStash(appL(), target, appL().GitStash(), p, nil, nil)
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetStashes) == 1 && a.targetStashes[0].unknown })
	tt := newTester(func(c *ui.Context) { a.gitConsole(c, &a.workspaces[0], v) }, 800, 500)
	tt.Frame()
	if !tt.HasText(locales.In("zh-Hans").FetchQuery()) || !tt.HasText(locales.In("zh-Hans").CommonCancel()) || tt.HasText(locales.In("zh-Hans").FetchConsoleScope()) {
		t.Fatal("stash console missing recovery controls", tt.Texts())
	}
}

func TestPreviewTargetGitStash(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		for _, controlled := range []bool{false, true} {
			a, _, v := stashAppFixture(t, controlled, func(p rpc.GitStashParams) (any, error) { return stashResultFixture(p, rpc.GitFetchSucceeded), nil })
			a.openFilesPanel(&a.workspaces[0], sideChanges)
			v.side, v.ch.tab = sideChanges, 1
			v.git.autostash, v.git.autostashConflicts = v.git.stashes[0].Hash, true
			tt := newPreviewTester(a, dark)
			if !tt.HasText("saved changes") {
				t.Fatal("preview missing stash")
			}
			savePNG(t, tt, "git-stash-"+map[bool]string{true: "control", false: "viewer"}[controlled]+map[bool]string{true: "-dark", false: "-light"}[dark]+".png")
		}
	}
}

func TestPreviewStashDetail(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		a := previewApp(t)
		root := gitWorkspace(t, a)
		if err := os.MkdirAll(filepath.Join(root, "shell"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "shell", "mpaas_reinforce.sh"), []byte("#!/bin/sh\necho reinforce\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, root, "stash", "push", "--include-untracked", "-q", "-m", "mpaas")
		if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("audio draft\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, root, "stash", "push", "--include-untracked", "-q", "-m", "录音")
		tt := newTester(a.build, 1200, 760)
		v := openChanges(t, a, tt)
		v.ch.tab = 1
		until(t, tt, "stashes", func() bool { return len(v.git.stashes) == 2 })
		a.selectStash(v, v.git, v.git.stashes[1])
		until(t, tt, "stash detail", func() bool { return v.ch.stash != nil && v.ch.stash.loaded })
		specs := v.ch.stash.diffSpecs()
		a.openDiff(&a.workspaces[0], specs[0], specs, true)
		until(t, tt, "diff", func() bool { return v.cur != nil && v.cur.kind == docDiff && v.cur.diff.jumped })
		v.poll.at, v.git.poll.at = time.Now().Add(time.Hour), time.Now().Add(time.Hour)
		pt := newPreviewTester(a, dark)
		savePNG(t, pt, "git-stash-detail-"+map[bool]string{true: "dark", false: "light"}[dark]+".png")
	}
}

func TestLocalDesktopStashQueue(t *testing.T) {
	for _, state := range []string{rpc.GitFetchSucceeded, rpc.GitFetchFailed, rpc.GitFetchCanceled, rpc.GitFetchTimedOut, rpc.GitFetchConflict, "unknown"} {
		t.Run(state, func(t *testing.T) {
			a, f := localDesktopFixture(t)
			connectLocalDesktop(t, a)
			v, _, _ := localDesktopRepo(t, a, f)
			gitRun(t, v.root, "config", "user.name", "Stash test")
			gitRun(t, v.root, "config", "user.email", "stash@example.invalid")
			gitRun(t, v.root, "add", ".")
			gitRun(t, v.root, "commit", "-qm", "initial")
			os.WriteFile(filepath.Join(v.root, "new"), []byte("new"), 0600)
			a.scanRepos(v)
			pumpSaves(t, []*app{a}, func() bool { return v.repos.scanned && !v.repos.scanning })
			g := v.git
			g.status, _ = gitx.ReadStatus(t.Context(), v.root)
			target := a.gitTarget(&a.workspaces[0], v, g)
			p := rpc.GitStashParams{GitFetchParams: target.params, Action: rpc.GitStashPush, Head: g.status.Commit, IndexID: g.status.IndexID, Entries: slices.Clone(g.status.Entries), MessageHash: rpc.GitCommitHash(nil)}
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			var calls, stashs atomic.Int32
			f.mu.Lock()
			normal := f.desktopCall
			f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
				if p.Method != "git.stash" {
					return normal(ctx, p)
				}
				var q rpc.GitStashParams
				json.Unmarshal(p.Params, &q)
				calls.Add(1)
				close(entered)
				<-release
				if state == "unknown" {
					return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost")
				}
				return stashResultFixture(q, state), nil
			}
			f.mu.Unlock()
			a.startTargetStash(appL(), target, "Stash", p, nil, nil)
			waitConnectionEvent(t, entered)
			s := a.targetStashes[0]
			a.gitDo(appL(), g, "Stash", func(ctx context.Context, root string) error {
				stashs.Add(1)
				return gitx.Commit(ctx, root, "queued", false, true)
			})
			if g.busyStash != s || len(g.queue) != 1 || stashs.Load() != 0 {
				t.Fatal("stash did not hold queue")
			}
			release <- struct{}{}
			pumpSaves(t, []*app{a}, func() bool { return s.done || s.unknown })
			if state == "unknown" {
				if stashs.Load() != 0 || g.busyStash != s {
					t.Fatal("unknown released queue")
				}
				f.mu.Lock()
				f.operation = func(ref rpc.DesktopOperationRef) (any, error) {
					return stashDoneFixture(ref, stashResultFixture(s.params, rpc.GitFetchSucceeded)), nil
				}
				f.mu.Unlock()
				a.queryStash(appL(), s)
			}
			pumpSaves(t, []*app{a}, func() bool { return g.busy == "" && stashs.Load() == 1 })
			if calls.Load() != 1 || len(g.queue) != 0 {
				t.Fatal("queue replayed")
			}
		})
	}
}

func TestLocalDesktopStashUnknownConfirmationQueue(t *testing.T) {
	a, f := localDesktopFixture(t)
	connectLocalDesktop(t, a)
	v, _, _ := localDesktopRepo(t, a, f)
	gitRun(t, v.root, "config", "user.name", "Stash test")
	gitRun(t, v.root, "config", "user.email", "stash@example.invalid")
	gitRun(t, v.root, "add", ".")
	gitRun(t, v.root, "commit", "-qm", "initial")
	os.WriteFile(filepath.Join(v.root, "new"), []byte("new"), 0600)
	a.scanRepos(v)
	pumpSaves(t, []*app{a}, func() bool { return v.repos.scanned && !v.repos.scanning })
	g := v.git
	g.status, _ = gitx.ReadStatus(t.Context(), v.root)
	target := a.gitTarget(&a.workspaces[0], v, g)
	p := rpc.GitStashParams{GitFetchParams: target.params, Action: rpc.GitStashPush, Head: g.status.Commit, IndexID: g.status.IndexID, Entries: slices.Clone(g.status.Entries), MessageHash: rpc.GitCommitHash(nil)}
	var calls atomic.Int32
	f.mu.Lock()
	normal := f.desktopCall
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method != "git.stash" {
			return normal(ctx, p)
		}
		var q rpc.GitStashParams
		json.Unmarshal(p.Params, &q)
		if calls.Add(1) == 1 {
			return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost")
		}
		return stashResultFixture(q, rpc.GitFetchSucceeded), nil
	}
	f.mu.Unlock()
	a.startTargetStash(appL(), target, "Stash", p, nil, nil)
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetStashes) == 1 && a.targetStashes[0].unknown })
	old := a.targetStashes[0]
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	a.gitDo(appL(), g, "Queued Git", func(ctx context.Context, root string) error {
		close(entered)
		<-release
		_, err := gitx.ReadStatus(ctx, root)
		return err
	})
	a.startTargetStash(appL(), target, "Stash", p, nil, nil)
	if a.confirmDo == nil || calls.Load() != 1 || old.acknowledged {
		t.Fatal("unknown operation lacked confirmation")
	}
	a.confirmDo()
	a.runPending()
	waitConnectionEvent(t, entered)
	if !old.acknowledged || calls.Load() != 1 || g.busy != "Queued Git" {
		t.Fatal("new operation overtook queued Git")
	}
	release <- struct{}{}
	pumpSaves(t, []*app{a}, func() bool { return len(a.targetStashes) == 2 && a.targetStashes[1].done })
	if calls.Load() != 2 || old.ref == a.targetStashes[1].ref {
		t.Fatal("new operation reused original")
	}
}
