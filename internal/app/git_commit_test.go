package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui/editor"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/locales"
)

func commitResultFixture(p rpc.GitCommitParams, status string) rpc.GitCommitResult {
	out := rpc.GitCommitResult{Target: p.Metadata(), Status: status, Started: status != rpc.GitFetchConflict, Error: gitOpStatusError(status, "test result"), Logs: []gitx.Run{}}
	if out.Started {
		commands := rpc.GitCommitCommands(p)
		if p.Action == rpc.GitCommitChange {
			commands = [][]string{{"commit", "-q", "-F", "-"}}
		}
		for i, args := range commands {
			out.Logs = append(out.Logs, gitx.Run{ID: int64(i + 1), OpID: 1, Op: "commit", Dir: p.Expected.Root, Args: args, Start: time.Now(), Done: true})
		}
	}
	return out
}

func commitAppFixture(t *testing.T, controlled bool, handler func(rpc.GitCommitParams) (any, error)) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f, v := pathsAppFixture(t, controlled, func(rpc.GitPathsParams) (any, error) { t.Error("unexpected paths write"); return nil, nil })
	v.git.status.IndexID = strings.Repeat("b", 64)
	id := v.git.identity
	interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
		switch p.Method {
		case "git.commit":
			var q rpc.GitCommitParams
			if err := json.Unmarshal(p.Params, &q); err != nil {
				return nil, err
			}
			if p.Sequence == 0 {
				t.Error("missing sequence")
			}
			return handler(q)
		case "files.version":
			var q rpc.FileVersionParams
			json.Unmarshal(p.Params, &q)
			return fileSaveVersion(q.Path, "clicked"), nil
		case "git.status":
			var q rpc.GitStatusParams
			json.Unmarshal(p.Params, &q)
			identity := id
			identity.Root = q.Path
			identity.GitDir = filepath.Join(q.Path, ".git")
			identity.CommonDir = identity.GitDir
			return rpc.GitStatusResult{Identity: identity, Status: &gitx.Status{Commit: strings.Repeat("a", 40), IndexID: strings.Repeat("b", 64), Entries: []gitx.Entry{{Path: "same.txt", X: '.', Y: 'M'}}}, LastMessage: "old subject\n\ncomplete body"}, nil
		}
		return next(ctx, p)
	})
	return a, f, v
}

var commitWriteContract = targetWriteContract[rpc.GitCommitParams, rpc.GitCommitResult]{
	method:    "git.commit",
	spec:      &commitWriteSpec,
	resultFor: commitResultFixture,
	busySlot:  func(g *gitState) *targetCommitOperation { return g.busyCommit },
}

func TestTargetGitCommitBatch(t *testing.T) {
	for _, mode := range []string{"success", "one-failed", "amend", "viewer", "shared-common"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			a, _, v := commitAppFixture(t, mode != "viewer", func(p rpc.GitCommitParams) (any, error) {
				calls.Add(1)
				if p.Message != "same subject\n\nsame body" || p.Head != strings.Repeat("a", 40) || p.IndexID != strings.Repeat("b", 64) || !rpc.ValidGitCommitParams(p) {
					t.Error("wrong clicked params", p)
				}
				state := rpc.GitFetchSucceeded
				if mode == "one-failed" && strings.HasSuffix(p.Expected.Root, "second") {
					state = rpc.GitFetchFailed
				}
				return commitResultFixture(p, state), nil
			})
			first := v.git
			second := &gitState{v: v, repo: filepath.Join(v.root, "second"), identity: first.identity, status: &gitx.Status{Commit: first.status.Commit, IndexID: first.status.IndexID, Entries: append([]gitx.Entry{}, first.status.Entries...)}}
			second.identity.Root = second.repo
			second.identity.GitDir = filepath.Join(second.repo, ".git")
			second.identity.CommonDir = second.identity.GitDir
			if mode == "shared-common" {
				second.identity.CommonDir = first.identity.CommonDir
			}
			first.picks, second.picks = map[string]bool{"same.txt": true}, map[string]bool{"same.txt": true}
			v.repos.list = append(v.repos.list, second)
			v.ch.message, v.ch.amend = "same subject\n\nsame body", mode == "amend"
			a.commit(appL(), v)
			if mode == "viewer" || mode == "amend" {
				if calls.Load() != 0 || len(a.targetCommits) != 0 || mode == "viewer" && a.err != "" || mode == "amend" && a.err != appL().GitAmendOneRepo() {
					t.Fatal("forbidden commit guard", a.err)
				}
				return
			}
			pumpSaves(t, []*app{a}, func() bool { return len(a.targetCommits) == 2 && a.targetCommits[0].done && a.targetCommits[1].done })
			if calls.Load() != 2 {
				t.Fatal("not one commit per repository", calls.Load())
			}
			if mode == "one-failed" {
				if v.ch.message == "" || len(first.picks) != 0 || !second.picks["same.txt"] {
					t.Fatal("batch failure cleared input or failed picks")
				}
			} else if v.ch.message != "" || v.ch.amend || len(first.picks) != 0 || len(second.picks) != 0 {
				t.Fatal("successful batch not cleared")
			}
		})
	}
}

func TestTargetGitCommitViewerAndAmend(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		t.Run(map[bool]string{true: "control", false: "viewer"}[controlled], func(t *testing.T) {
			var calls, reads atomic.Int32
			a, f, v := commitAppFixture(t, controlled, func(p rpc.GitCommitParams) (any, error) {
				calls.Add(1)
				return commitResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				reads.Add(1)
				return next(ctx, p)
			})
			a.setAmend(v, true)
			if controlled {
				pumpSaves(t, []*app{a}, func() bool { return v.ch.message != "" })
				if v.ch.message != "old subject\n\ncomplete body" || reads.Load() != 1 {
					t.Fatal("message not target full body")
				}
			}
			if a.err != "" || v.ch.amend != controlled || !controlled && reads.Load() != 0 {
				t.Fatal("amend guard", a.err)
			}
			tt := newTester(func() { a.commitBox(v) }, 640, 300)
			tt.Frame()
			if tt.HasText(locales.In("zh-Hans").GitAmend()) != controlled {
				t.Fatal("commit box visibility")
			}
			if !controlled {
				v.ch.message = "keep"
				a.commit(appL(), v)
				a.targetCommitChange(appL(), v, &fileDoc{fileDocument: &fileDocument{}}, &changePop{}, "same.txt", []byte("x"), "message")
				if reads.Load() != 0 || calls.Load() != 0 || a.err != "" {
					t.Fatal("viewer invoked RPC")
				}
			}
		})
	}
}

func TestTargetGitCommitChangeGuard(t *testing.T) {
	for _, modified := range []bool{false, true} {
		t.Run(map[bool]string{true: "unsaved", false: "saved"}[modified], func(t *testing.T) {
			var calls atomic.Int32
			a, _, v := commitAppFixture(t, true, func(p rpc.GitCommitParams) (any, error) {
				calls.Add(1)
				if p.Action != rpc.GitCommitChange || string(p.Data) != "partial\n" || p.Path != "same.txt" {
					t.Error("change bytes lost", p)
				}
				return commitResultFixture(p, rpc.GitFetchSucceeded), nil
			})
			cp := &changePop{}
			d := &fileDoc{fileDocument: &fileDocument{path: filepath.Join(v.root, "same.txt"), kind: docText}, headFor: v.git.status.Commit, headBuf: editor.NewBuffer("base\n"), ed: editor.State{Buffer: editor.NewBuffer("working\n")}, change: cp}
			v.docs = []*fileDoc{d}
			if modified {
				d.ed.Buffer.Set("unsaved\n")
			}
			a.targetCommitChange(appL(), v, d, cp, "same.txt", []byte("partial\n"), "subject")
			if modified {
				tt := newTester(func() { a.commitChangeInput(v, d, cp, "same.txt", editor.BaseChange{}) }, 640, 120)
				tt.Frame()
				if calls.Load() != 0 || !tt.HasText(locales.In("zh-Hans").GitSaveBeforeCommit()) {
					t.Fatal("unsaved change not blocked")
				}
				return
			}
			pumpSaves(t, []*app{a}, func() bool { return len(a.targetCommits) == 1 && a.targetCommits[0].done })
			if calls.Load() != 1 || d.change != nil || d.ed.Buffer.String() != "working\n" {
				t.Fatal("single change result")
			}
		})
	}
}

func TestTargetGitCommitUnknownCancelQuery(t *testing.T) {
	runTargetUnknownCancelQueryContract(t, commitWriteContract,
		func(t *testing.T, h func(rpc.GitCommitParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return commitAppFixture(t, true, h)
		},
		func(a *app, v *filesView) {
			v.ch.message = "keep on disconnect"
			a.commit(appL(), v)
		},
		func(t *testing.T, _ *app, v *filesView, _ *targetCommitOperation) {
			if v.ch.message != "keep on disconnect" {
				t.Fatal("query cleared disconnected input")
			}
		},
	)
}

func TestPreviewTargetGitCommit(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		for _, controlled := range []bool{false, true} {
			mode := map[bool]string{true: "control", false: "viewer"}[controlled]
			t.Run(mode+"-"+theme, func(t *testing.T) {
				a, _, v := commitAppFixture(t, controlled, func(p rpc.GitCommitParams) (any, error) { return commitResultFixture(p, rpc.GitFetchSucceeded), nil })
				v.ch.message = "fix: preserve staged changes"
				a.openFilesPanel(&a.workspaces[0], sideChanges)
				v.side = sideChanges
				savePNG(t, newPreviewTester(a, dark), "git-commit-"+mode+"-"+theme+".png")
			})
		}
	})
}

func localCommitTrigger(a *app, v *filesView) {
	g := v.git
	target := a.gitTarget(&a.workspaces[0], v, g)
	p := rpc.GitCommitParams{GitFetchParams: target.params, Action: rpc.GitCommitPaths, Head: g.status.Commit, IndexID: g.status.IndexID, Message: "subject", MessageHash: rpc.GitCommitHash([]byte("subject")), Amend: true}
	a.startTargetCommit(appL(), target, "Commit", p, nil, nil)
}

func TestLocalDesktopCommitQueue(t *testing.T) {
	runLocalDesktopQueueContract(t, commitWriteContract, false, nil, localCommitTrigger)
}

func TestLocalDesktopCommitUnknownConfirmationQueue(t *testing.T) {
	runLocalDesktopUnknownConfirmQueueContract(t, commitWriteContract, nil, localCommitTrigger)
}
