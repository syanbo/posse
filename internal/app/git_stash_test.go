package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func stashResultFixture(p rpc.GitStashParams, status string) rpc.GitStashResult {
	out := rpc.GitStashResult{Target: p.Metadata(), Status: status, Started: status != rpc.GitFetchConflict, Error: gitOpStatusError(status, "test result"), Logs: []gitx.Run{}}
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

func stashAppFixture(t *testing.T, controlled bool, handler func(rpc.GitStashParams) (any, error)) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f, v := commitAppFixture(t, controlled, func(rpc.GitCommitParams) (any, error) { t.Error("unexpected commit"); return nil, nil })
	v.git.stashes = []gitx.Stash{{Ref: "stash@{0}", Hash: strings.Repeat("c", 40), Message: "On other: saved changes", Branch: "other", When: time.Now()}}
	stashes := slices.Clone(v.git.stashes)
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		if p.Method == "git.stash" {
			var q rpc.GitStashParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			return handler(q)
		}
		out, err := next(ctx, p)
		if p.Method == "git.status" && err == nil {
			result := out.(rpc.GitStatusResult)
			result.Stashes = slices.Clone(stashes)
			return result, nil
		}
		return out, err
	})
	return a, f, v
}

var stashWriteContract = targetWriteContract[rpc.GitStashParams, rpc.GitStashResult]{
	method:      "git.stash",
	spec:        &stashWriteSpec,
	resultFor:   stashResultFixture,
	busySlot:    func(g *gitState) *targetStashOperation { return g.busyStash },
	checkCommon: true,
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
	tt := newTester(func() { a.stashRow(v, g, s); a.autostashBanner(v, g) }, 640, 320)
	tt.Frame()
	if err := tt.Click(s.Message); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.RightClick(s.Message); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	m := locales.In("zh-Hans")
	if !tt.HasText("saved changes") || tt.HasText(m.GitStashPop()) || tt.HasText(m.GitStashApply()) || tt.HasText(m.GitStashDeleteEllipsis()) || tt.HasText(m.CommonDeleteEllipsis()) || calls.Load() != 0 || a.err != "" || a.confirmDo != nil || a.promptDlg != nil {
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
	baseOID, indexOID, untrackedOID, stashOID := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("c", 40)
	oldData := []byte("old\n")
	oldBlobOID := testBlobOID(oldData)
	a, f, v := stashAppFixture(t, false, func(rpc.GitStashParams) (any, error) { t.Error("unexpected stash write"); return nil, nil })
	var secondEntered, releaseSecond chan struct{}
	var secondFinished atomic.Bool
	var fileCalls atomic.Int32
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		switch p.Method {
		case "git.commitFiles":
			var q rpc.GitCommitFilesParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			switch q.Hash {
			case stashOID:
				return rpc.GitCommitFilesResult{Identity: q.Expected, Commit: gitx.CommitInfo{Hash: stashOID, Parents: []string{baseOID, indexOID, untrackedOID}}, DiffBase: baseOID, Files: []gitx.FileChange{{Path: "src/app.go", Status: 'M'}, {Path: "x", Status: 'D'}}}, nil
			case untrackedOID:
				if secondEntered != nil {
					close(secondEntered)
					<-releaseSecond
					secondFinished.Store(true)
				}
				return rpc.GitCommitFilesResult{Identity: q.Expected, Commit: gitx.CommitInfo{Hash: untrackedOID}, Files: []gitx.FileChange{{Path: "shell/reinforce.sh", Status: 'A'}}}, nil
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
			return rpc.GitFileResult{Identity: q.Expected, File: gitx.FileVersion{Source: q.Source, Revision: q.Revision, Commit: q.Revision, Path: q.File, OID: oldBlobOID, Size: int64(len(oldData))}}, nil
		case "git.blobRange":
			var q rpc.GitBlobRangeParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitBlobRangeResult{Identity: q.Expected, OID: q.OID, Size: int64(len(oldData)), Offset: q.Offset, Data: oldData, EOF: true}, nil
		}
		return next(ctx, p)
	})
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
	a.openDiff(&a.workspaces[0], specs[1], specs, true)
	pumpSaves(t, []*app{a}, func() bool { return v.cur != nil && v.cur.diff != nil && v.cur.diff.loaded })
	if fileCalls.Load() != 1 || v.cur.diff.state.Old.String() != "old\n" || v.cur.diff.state.New.String() != "" {
		t.Fatalf("unexpected target deleted diff: calls=%d kind=%v err=%q", fileCalls.Load(), v.cur.kind, v.cur.err)
	}
	v.ch.clearStash()
	secondEntered, releaseSecond = make(chan struct{}), make(chan struct{})
	a.selectStash(v, g, s)
	waitConnectionEvent(t, secondEntered)
	staleSD := v.ch.stash
	oldSeq := staleSD.read.seq
	v.cancelGitReads()
	if v.ch.stash != nil || staleSD.read.seq == oldSeq || staleSD.loading {
		t.Fatalf("cancelGitReads did not stop in-flight stash detail")
	}
	close(releaseSecond)
	pumpSaves(t, []*app{a}, func() bool { return secondFinished.Load() })
	if v.ch.stash != nil || staleSD.loaded || len(staleSD.untracked) != 0 {
		t.Fatalf("stale second git.commitFiles reply was not discarded")
	}
}

func TestLocalDesktopStashDetailTargetRead(t *testing.T) {
	a, f := localDesktopFixture(t)
	connectLocalDesktop(t, a)
	v, _, _ := localDesktopRepo(t, a, f)
	baseOID, indexOID, untrackedOID, stashOID := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("d", 40)
	hiData := []byte("hi\n")
	hiBlobOID := testBlobOID(hiData)
	a.scanRepos(v)
	pumpSaves(t, []*app{a}, func() bool { return v.repos.scanned && !v.repos.scanning })
	g := v.git
	g.stashes = []gitx.Stash{{Ref: "stash@{0}", Hash: stashOID, Message: "On main: local target stash", Branch: "main", When: time.Now()}}
	var commitCalls, fileCalls atomic.Int32
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		switch p.Method {
		case "git.commitFiles":
			commitCalls.Add(1)
			var q rpc.GitCommitFilesParams
			json.Unmarshal(p.Params, &q)
			if q.Hash == stashOID {
				return rpc.GitCommitFilesResult{Identity: q.Expected, Commit: gitx.CommitInfo{Hash: stashOID, Parents: []string{baseOID, indexOID, untrackedOID}}, DiffBase: baseOID, Files: []gitx.FileChange{{Path: "main.go", Status: 'M'}}}, nil
			}
			return rpc.GitCommitFilesResult{Identity: q.Expected, Commit: gitx.CommitInfo{Hash: untrackedOID}, Files: []gitx.FileChange{{Path: "new.txt", Status: 'A'}}}, nil
		case "git.file":
			fileCalls.Add(1)
			var q rpc.GitFileParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitFileResult{Identity: q.Expected, File: gitx.FileVersion{Source: q.Source, Revision: q.Revision, Commit: q.Revision, Path: q.File, OID: hiBlobOID, Size: int64(len(hiData))}}, nil
		case "git.blobRange":
			var q rpc.GitBlobRangeParams
			json.Unmarshal(p.Params, &q)
			return rpc.GitBlobRangeResult{Identity: q.Expected, OID: q.OID, Size: int64(len(hiData)), Offset: q.Offset, Data: hiData, EOF: true}, nil
		}
		return next(ctx, p)
	})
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
	var oid string
	runTargetUnknownCancelQueryContract(t, stashWriteContract,
		func(t *testing.T, h func(rpc.GitStashParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return stashAppFixture(t, true, h)
		},
		func(a *app, v *filesView) {
			g := v.git
			oid = g.stashes[0].Hash
			g.autostash, g.autostashSeen = oid, true
			a.stashDrop(appL(), v, g, g.stashes[0], true)
			a.confirmDo()
			a.runPending()
		},
		func(t *testing.T, a *app, v *filesView, _ *targetStashOperation) {
			v.git.stashes = nil
			tt := newTester(func() { a.autostashBanner(v, v.git) }, 640, 200)
			tt.Frame()
			if v.git.autostash != oid {
				t.Fatal("query cleared disconnected banner")
			}
		},
	)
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
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				if p.Method == "git.status" {
					refreshes.Add(1)
				}
				return next(ctx, p)
			})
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
	tt := newTester(func() { a.gitConsole(&a.workspaces[0], v) }, 800, 500)
	tt.Frame()
	m := locales.In("zh-Hans")
	if !tt.HasText(m.FetchQuery()) || !tt.HasText(m.CommonCancel()) || tt.HasText(m.FetchConsoleScope()) {
		t.Fatal("stash console missing recovery controls", tt.Texts())
	}
}

func TestPreviewTargetGitStash(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		for _, controlled := range []bool{false, true} {
			a, _, v := stashAppFixture(t, controlled, func(p rpc.GitStashParams) (any, error) { return stashResultFixture(p, rpc.GitFetchSucceeded), nil })
			a.openFilesPanel(&a.workspaces[0], sideChanges)
			v.side, v.ch.tab = sideChanges, 1
			v.git.autostash, v.git.autostashConflicts = v.git.stashes[0].Hash, true
			tt := newPreviewTester(a, dark)
			if !tt.HasText("saved changes") {
				t.Fatal("preview missing stash")
			}
			savePNG(t, tt, "git-stash-"+map[bool]string{true: "control", false: "viewer"}[controlled]+"-"+theme+".png")
		}
	})
}

func TestPreviewStashDetail(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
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
		savePNG(t, newPreviewTester(a, dark), "git-stash-detail-"+theme+".png")
	})
}

func localStashTrigger(a *app, v *filesView) {
	g := v.git
	target := a.gitTarget(&a.workspaces[0], v, g)
	p := rpc.GitStashParams{GitFetchParams: target.params, Action: rpc.GitStashPush, Head: g.status.Commit, IndexID: g.status.IndexID, Entries: slices.Clone(g.status.Entries), MessageHash: rpc.GitCommitHash(nil)}
	a.startTargetStash(appL(), target, "Stash", p, nil, nil)
}

func TestLocalDesktopStashQueue(t *testing.T) {
	runLocalDesktopQueueContract(t, stashWriteContract, false, nil, localStashTrigger)
}

func TestLocalDesktopStashUnknownConfirmationQueue(t *testing.T) {
	runLocalDesktopUnknownConfirmQueueContract(t, stashWriteContract, nil, localStashTrigger)
}
