package app

import (
	"context"
	"encoding/json"
	"os"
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

func pathsResultFixture(p rpc.GitPathsParams, status string) rpc.GitPathsResult {
	out := rpc.GitPathsResult{Target: p.Metadata(), Status: status, Started: status != rpc.GitFetchConflict, Error: gitOpStatusError(status, "test result"), Logs: []gitx.Run{}}
	if out.Started {
		for i, args := range rpc.GitPathsCommands(p) {
			out.Logs = append(out.Logs, gitx.Run{ID: int64(i + 1), OpID: 1, Op: "paths", Dir: p.Expected.Root, Args: args, Start: time.Now(), Done: true})
		}
	}
	if p.Action == rpc.GitPathsWrite && status == rpc.GitFetchSucceeded {
		v := *p.Paths[0].Version
		v.Hash = p.Hash
		v.Stamp.Ino++
		out.Version = &v
	}
	return out
}

func pathsAppFixture(t *testing.T, controlled bool, handler func(rpc.GitPathsParams) (any, error)) (*app, *hostControlFixture, *filesView) {
	t.Helper()
	a, f, v, _ := remoteGitFixture(t)
	preview := previewApp(t)
	preview.host, preview.viewID = a.host, "remote"
	preview.workspaces, preview.projects, preview.selected, preview.files = a.workspaces, a.projects, a.selected, a.files
	preview.indexWorkspaces()
	preview.activeTerm = map[string]string{}
	a = preview
	if controlled {
		takeRequestTestControl(t, a)
	}
	g := discoverTargetGit(t, a, v)
	g.status = &gitx.Status{Commit: strings.Repeat("a", 40), Entries: []gitx.Entry{{Path: "same.txt", X: '.', Y: 'M'}}}
	wrapDesktopMethod(t, f, "git.paths", true, func(_ rpc.DesktopCall, q rpc.GitPathsParams) (any, error) { return handler(q) })
	return a, f, v
}

var pathsWriteContract = targetWriteContract[rpc.GitPathsParams, rpc.GitPathsResult]{
	method:    "git.paths",
	spec:      &pathsWriteSpec,
	resultFor: pathsResultFixture,
	busySlot:  func(g *gitState) *targetPathsOperation { return g.busyPaths },
}

func TestTargetGitPathsActions(t *testing.T) {
	for _, controlled := range []bool{false, true} {
		for _, action := range []string{rpc.GitPathsStage, rpc.GitPathsResolve, rpc.GitPathsTake, rpc.GitPathsUnstage, rpc.GitPathsRollback} {
			t.Run(action+map[bool]string{true: "-control", false: "-viewer"}[controlled], func(t *testing.T) {
				var calls atomic.Int32
				a, _, v := pathsAppFixture(t, controlled, func(p rpc.GitPathsParams) (any, error) {
					calls.Add(1)
					if p.Action != action {
						t.Errorf("action %s", p.Action)
					}
					return pathsResultFixture(p, rpc.GitFetchSucceeded), nil
				})
				g := v.git
				e := gitx.Entry{Path: "same.txt", X: '.', Y: 'M'}
				switch action {
				case rpc.GitPathsStage:
					e.Untracked, e.X, e.Y = true, '?', '?'
				case rpc.GitPathsResolve, rpc.GitPathsTake:
					e.Conflict, e.X, e.Y = true, 'U', 'U'
				case rpc.GitPathsUnstage:
					e.X = 'M'
				}
				g.status.Entries = []gitx.Entry{e}
				before, _ := os.ReadFile(filepath.Join(v.root, "same.txt"))
				if action == rpc.GitPathsRollback {
					a.openRollback(v)
					if a.rollback.open != controlled || calls.Load() != 0 || a.err != "" {
						t.Fatal("rollback confirmation guard", a.err)
					}
					if controlled {
						tt := newTester(func() { a.runPending(); a.rollbackDialog() }, 800, 600)
						tt.Frame()
						if err := tt.Click(locales.In("zh-Hans").RollbackFilesButton(1)); err != nil {
							t.Fatal(err)
						}
					}
				} else {
					a.pathAction(appL(), g, action, action, e, action == rpc.GitPathsTake)
				}
				if controlled {
					pumpSaves(t, []*app{a}, func() bool { return len(a.targetPaths) == 1 && a.targetPaths[0].done })
					if calls.Load() != 1 {
						t.Fatal("write call count", calls.Load(), a.err)
					}
				} else {
					a.runPending()
					if calls.Load() != 0 || len(a.targetPaths) != 0 || a.err != "" {
						t.Fatal("viewer wrote", a.err)
					}
				}
				if after, _ := os.ReadFile(filepath.Join(v.root, "same.txt")); string(before) != string(after) {
					t.Fatal("remote path touched local disk")
				}
			})
		}
	}
}

func TestTargetGitPathsHunk(t *testing.T) {
	for _, mode := range []string{"success", "conflict", "rpc-reject", "stamp", "viewer", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			a, f, v, g, d := targetContentDiffFixture(t)
			if mode != "viewer" {
				takeRequestTestControl(t, a)
			}
			g.status.Entries = []gitx.Entry{{Path: "same.txt", X: '.', Y: 'M'}}
			df := d.diff
			old, stamp := df.state.New.String(), df.stamp
			version := fileSaveVersion("/target/same.txt", old)
			version.Stamp = stamp
			var writes, versions atomic.Int32
			var written atomic.Bool
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			interceptDesktopCall(f, func(ctx context.Context, p rpc.DesktopCall, next func(context.Context, rpc.DesktopCall) (any, error)) (any, error) {
				switch p.Method {
				case "files.stat":
					if written.Load() {
						var q rpc.FilePathsParams
						json.Unmarshal(p.Params, &q)
						newStamp := stamp
						newStamp.Ino++
						return []rpc.FileStatResult{{Path: q.Paths[0], Stamp: newStamp}}, nil
					}
				case "files.version":
					versions.Add(1)
					ver := version
					if mode == "stamp" {
						ver.Stamp.Ino++
					}
					return ver, nil
				case "git.paths":
					writes.Add(1)
					if mode == "rpc-reject" {
						return nil, rpc.Errorf(rpc.CodeConflict, "rejected request")
					}
					var q rpc.GitPathsParams
					json.Unmarshal(p.Params, &q)
					if q.Action != rpc.GitPathsWrite || string(q.Data) != "before\n" || q.Paths[0].Version == nil || !q.Paths[0].Version.Same(version) {
						t.Errorf("write %+v", q)
					}
					if mode == "disconnect" {
						close(entered)
						<-release
					}
					status := rpc.GitFetchSucceeded
					if mode == "conflict" {
						status = rpc.GitFetchConflict
					}
					if status == rpc.GitFetchSucceeded {
						written.Store(true)
					}
					return pathsResultFixture(q, status), nil
				}
				return next(ctx, p)
			})
			// 编辑器缓冲区与逐段回滚各自保存版本，不能顺便把旧缓冲区标成已保存。
			ed := &fileDoc{fileDocument: &fileDocument{path: df.abs(), kind: docText, baseVersion: version, base: stamp}, ed: editor.State{Buffer: editor.NewBuffer(old)}}
			v.docs = append(v.docs, ed)
			a.revertHunk(appL(), v, d, 0)
			switch mode {
			case "viewer":
				a.runPending()
				if writes.Load() != 0 || versions.Load() != 0 || a.err != "" {
					t.Fatal("viewer sent hunk operation")
				}
			case "stamp":
				pumpSaves(t, []*app{a}, func() bool { return a.err != "" })
				if writes.Load() != 0 {
					t.Fatal("changed stamp sent")
				}
			case "disconnect":
				pumpSaves(t, []*app{a}, func() bool { return len(a.targetPaths) > 0 })
				waitConnectionEvent(t, entered)
				a.host.detach()
				a.runPending()
				release <- struct{}{}
				pumpSaves(t, []*app{a}, func() bool { return a.targetPaths[0].done })
				if df.state.New.String() != old {
					t.Fatal("disconnected response changed diff")
				}
			default:
				pumpSaves(t, []*app{a}, func() bool { return len(a.targetPaths) > 0 && a.targetPaths[0].done })
				if writes.Load() != 1 || a.targetPaths[0].unknown {
					t.Fatal("hunk count", a.err)
				}
				if mode == "success" {
					if df.state.New.String() != "before\n" || df.stamp.Ino != stamp.Ino+1 {
						t.Fatalf("successful hunk text=%q stamp=%+v want=%+v kind=%v seq=%d result=%+v err=%s", df.state.New.String(), df.stamp, stamp, d.kind, df.contentSeq, a.targetPaths[0].result, a.err)
					}
				} else {
					if df.state.New.String() != old {
						t.Fatal("rejected hunk retained")
					}
					pumpSaves(t, []*app{a}, func() bool { return !df.loading })
				}
			}
			if !ed.baseVersion.Same(version) || ed.ed.Buffer.String() != old {
				t.Fatal("editor marked saved by hunk")
			}
		})
	}
}

func TestTargetGitPathsUnknownQueryAndCancel(t *testing.T) {
	var completed atomic.Int32
	runTargetUnknownCancelQueryContract(t, pathsWriteContract,
		func(t *testing.T, h func(rpc.GitPathsParams) (any, error)) (*app, *hostControlFixture, *filesView) {
			return pathsAppFixture(t, true, h)
		},
		func(a *app, v *filesView) {
			g := v.git
			e := gitx.Entry{Path: "same.txt", Untracked: true, X: '?', Y: '?'}
			g.status.Entries = []gitx.Entry{e}
			target := a.gitTarget(&a.workspaces[0], v, g)
			p := rpc.GitPathsParams{GitFetchParams: target.params, Action: rpc.GitPathsStage, Head: g.status.Commit, Paths: []rpc.GitPath{{Entry: e}}}
			a.startTargetPaths(appL(), target, "Stage", p, nil, func(rpc.GitPathsResult) { completed.Add(1) })
		},
		func(t *testing.T, a *app, v *filesView, s *targetPathsOperation) {
			tt := newTester(func() { a.gitConsole(&a.workspaces[0], v) }, 800, 600)
			tt.Frame()
			if v.consoleLast != s.key() || completed.Load() != 0 {
				t.Fatal("console key or disconnected callback wrong")
			}
		},
	)
}

func TestPreviewTargetGitPaths(t *testing.T) {
	withPreviewThemes(t, func(dark bool, theme string) {
		for _, mode := range []string{"viewer", "rollback", "unknown"} {
			t.Run(mode+"-"+theme, func(t *testing.T) {
				a, _, v := pathsAppFixture(t, mode != "viewer", func(rpc.GitPathsParams) (any, error) {
					return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "lost response")
				})
				a.openFilesPanel(&a.workspaces[0], sideChanges)
				v.side = sideChanges
				switch mode {
				case "rollback":
					a.openRollback(v)
				case "unknown":
					e := gitx.Entry{Path: "same.txt", Untracked: true, X: '?', Y: '?'}
					v.git.status.Entries = []gitx.Entry{e}
					a.pathAction(appL(), v.git, locales.In("zh-Hans").GitAdd(), rpc.GitPathsStage, e, false)
					pumpSaves(t, []*app{a}, func() bool { return len(a.targetPaths) > 0 && a.targetPaths[0].unknown })
					a.openLog(&a.workspaces[0], "", "")
					v.console = true
				}
				savePNG(t, newPreviewTester(a, dark), "git-paths-"+mode+"-"+theme+".png")
			})
		}
	})
}

func localPathsTrigger(a *app, v *filesView) {
	a.pathAction(appL(), v.git, "Stage", rpc.GitPathsStage, gitx.Entry{Path: "new", X: '?', Y: '?', Untracked: true}, false)
}

func TestLocalDesktopPathsQueue(t *testing.T) {
	runLocalDesktopQueueContract(t, pathsWriteContract, false, nil, localPathsTrigger)
}

func TestLocalDesktopPathsUnknownConfirmationQueue(t *testing.T) {
	runLocalDesktopUnknownConfirmQueueContract(t, pathsWriteContract, nil, localPathsTrigger)
}
