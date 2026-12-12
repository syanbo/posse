package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func commitParams(t *testing.T, base rpc.GitFetchParams, action string, names ...string) rpc.GitCommitParams {
	t.Helper()
	st, err := gitx.ReadStatus(t.Context(), base.Expected.Root)
	gitMust(t, err)
	p := rpc.GitCommitParams{GitFetchParams: base, Action: action, Head: st.Commit, IndexID: st.IndexID, Message: "subject\n\nbody", MessageHash: rpc.GitCommitHash([]byte("subject\n\nbody"))}
	for _, name := range names {
		i := slices.IndexFunc(st.Entries, func(e gitx.Entry) bool { return e.Path == name })
		if i < 0 {
			t.Fatalf("entry missing %s: %+v", name, st)
		}
		e := st.Entries[i]
		v, err := files.ReadVersion(t.Context(), filepath.Join(base.Expected.Root, e.Path))
		gitMust(t, err)
		item := rpc.GitPath{Entry: e, Version: &v}
		if e.Orig != "" {
			ov, err := files.ReadVersion(t.Context(), filepath.Join(base.Expected.Root, e.Orig))
			gitMust(t, err)
			item.OrigVersion = &ov
		}
		p.Paths = append(p.Paths, item)
		if e.Untracked && action == rpc.GitCommitPaths {
			p.Add = append(p.Add, e.Path)
		}
	}
	return p
}

func TestDesktopGitCommitPaths(t *testing.T) {
	for _, mode := range []string{"partial", "literal", "new", "new-not-added", "amend", "missing", "unborn", "rename"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, mode != "unborn")
			root := base.Expected.Root
			if mode == "unborn" {
				readGit(t, root, "rm", "--cached", "a.txt")
			}
			gitWriteFile(t, root, "a.txt", "selected\n")
			gitWriteFile(t, root, "other", "staged\n")
			readGit(t, root, "add", "other")
			names := []string{"a.txt"}
			switch mode {
			case "literal":
				gitWriteFile(t, root, "[x]*", "literal")
				gitWriteFile(t, root, "xxx", "wild")
				names = []string{"[x]*"}
			case "new", "new-not-added":
				gitWriteFile(t, root, "new", "new")
				names = []string{"new"}
			case "amend":
				names = nil
			case "missing":
				gitMust(t, os.Remove(filepath.Join(root, "a.txt")))
			case "rename":
				readGit(t, root, "restore", "--worktree", "a.txt")
				readGit(t, root, "mv", "a.txt", "renamed")
				names = []string{"renamed"}
			}
			p := commitParams(t, base, rpc.GitCommitPaths, names...)
			p.Amend = mode == "amend"
			if mode == "new-not-added" {
				p.Add = nil
			}
			before := readGit(t, root, "ls-files", "-s", "--", "other")
			out := gitWriteRPC[rpc.GitCommitResult](t, socket, owner, 1, "git.commit", p)
			if mode == "new-not-added" {
				if out.Status != rpc.GitFetchFailed || !out.Started || readGit(t, root, "ls-files", "--", "new") != "" {
					t.Fatal("unlisted new file added", out)
				}
				return
			}
			if out.Status != rpc.GitFetchSucceeded || !out.Started || out.Target.Message != "" || len(out.Target.Data) > 0 || readGit(t, root, "ls-tree", "HEAD", "--", "other") != "" || before != readGit(t, root, "ls-files", "-s", "--", "other") || !reflect.DeepEqual(gitCmdArgs(out.Logs), rpc.GitCommitCommands(p)) || readGit(t, root, "log", "-1", "--format=%B") != "subject\n\nbody" {
				t.Fatalf("commit %+v", out)
			}
			if (mode == "amend" && readGit(t, root, "show", "HEAD:a.txt") != "base") ||
				(mode == "literal" && (readGit(t, root, "ls-tree", "HEAD", "--", "xxx") != "" || readGit(t, root, "show", "HEAD:[x]*") != "literal")) ||
				(mode == "missing" && readGit(t, root, "ls-tree", "HEAD", "--", "a.txt") != "") ||
				(mode == "rename" && (readGit(t, root, "ls-tree", "HEAD", "--", "a.txt") != "" || readGit(t, root, "show", "HEAD:renamed") != "base")) {
				t.Fatalf("commit %s mismatch", mode)
			}
		})
	}
}

func TestDesktopGitCommitPreconditionsWholeAndChange(t *testing.T) {
	for _, mode := range []string{"head", "index", "file", "missing", "workspace", "identity"} {
		t.Run("precondition/"+mode, func(t *testing.T) {
			t.Parallel()
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "clicked\n")
			p := commitParams(t, base, rpc.GitCommitPaths, "a.txt")
			switch mode {
			case "head":
				readGit(t, root, "commit", "--allow-empty", "-qm", "new head")
			case "index":
				gitWriteFile(t, root, "other", "staged")
				readGit(t, root, "add", "other")
			case "file":
				gitWriteFile(t, root, "a.txt", "later\n")
			case "missing":
				os.Remove(filepath.Join(root, "a.txt"))
			case "workspace":
				gitMust(t, d.store.SetWorkspacePath(base.WorkspaceID, t.TempDir(), ""))
			case "identity":
				p.Expected.RootInode++
			}
			head, index, file := readGit(t, root, "rev-parse", "HEAD"), gitReadFile(t, root, ".git/index"), gitReadFile(t, root, "a.txt")
			out := gitWriteRPC[rpc.GitCommitResult](t, socket, owner, 1, "git.commit", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			if head != readGit(t, root, "rev-parse", "HEAD") || index != gitReadFile(t, root, ".git/index") || file != gitReadFile(t, root, "a.txt") {
				t.Fatal("preflight changed repository")
			}
		})
	}
	t.Run("whole", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		readGit(t, root, "switch", "-c", "other")
		gitCommitFile(t, root, "merged", "other")
		readGit(t, root, "switch", "main")
		readGit(t, root, "merge", "--no-ff", "--no-commit", "other")
		gitWriteFile(t, root, "a.txt", "resolution\n")
		out := gitWriteRPC[rpc.GitCommitResult](t, socket, owner, 1, "git.commit", commitParams(t, base, rpc.GitCommitWhole, "a.txt"))
		if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "show", "HEAD:merged") != "other" || readGit(t, root, "show", "HEAD:a.txt") != "resolution" || len(strings.Fields(readGit(t, root, "rev-list", "--parents", "-n", "1", "HEAD"))) != 3 {
			t.Fatal(out)
		}
		for _, r := range out.Logs {
			if slices.Contains(r.Args, "--only") || slices.Contains(r.Args, "-a") {
				t.Fatal(r.Args)
			}
		}
		gitWriteFile(t, root, "a.txt", "next\n")
		out = gitWriteRPC[rpc.GitCommitResult](t, socket, owner, 2, "git.commit", commitParams(t, base, rpc.GitCommitWhole, "a.txt"))
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
	for _, mode := range []string{"success", "staged", "operation", "literal", "sensitive-name"} {
		t.Run("change/"+mode, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			path := "a.txt"
			if mode == "literal" || mode == "sensitive-name" {
				path = "[x]*"
				if mode == "sensitive-name" {
					path = "token=value"
				}
				gitWriteFile(t, root, path, "base\n")
				readGit(t, root, "add", "--", ":(literal)"+path)
				readGit(t, root, "commit", "-qm", "literal")
			}
			gitWriteFile(t, root, path, "working\n")
			gitWriteFile(t, root, "other", "staged")
			readGit(t, root, "add", "other")
			if mode == "staged" {
				readGit(t, root, "add", "--", ":(literal)"+path)
			}
			if mode == "operation" {
				gitWriteFile(t, root, ".git/CHERRY_PICK_HEAD", readGit(t, root, "rev-parse", "HEAD")+"\n")
			}
			p := commitParams(t, base, rpc.GitCommitChange)
			p.Path, p.Data = path, []byte("partial\n")
			p.Hash = rpc.GitCommitHash(p.Data)
			objects, other := readGit(t, root, "count-objects", "-v"), readGit(t, root, "ls-files", "-s", "--", "other")
			out := gitWriteRPC[rpc.GitCommitResult](t, socket, owner, 1, "git.commit", p)
			if mode == "staged" || mode == "operation" {
				if out.Status != rpc.GitFetchFailed || out.Started || len(out.Logs) != 0 || objects != readGit(t, root, "count-objects", "-v") || (mode == "staged" && (out.Error == nil || out.Error.Message != gitx.ErrStagedChange.Error())) {
					t.Fatal("preflight wrote objects or wrong error", out)
				}
				return
			}
			if out.Status != rpc.GitFetchSucceeded || !out.Started || readGit(t, root, "show", "HEAD:"+path) != "partial" || readGit(t, root, "show", ":"+path) != "partial" || gitReadFile(t, root, path) != "working\n" || other != readGit(t, root, "ls-files", "-s", "--", "other") || readGit(t, root, "ls-tree", "HEAD", "--", "other") != "" {
				t.Fatal(out)
			}
		})
	}
	t.Run("validation", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		gitWriteFile(t, base.Expected.Root, "new", "new")
		orig := commitParams(t, base, rpc.GitCommitPaths, "new")
		assertGitBadParams(t, socket, owner, "git.commit", orig,
			func(p *rpc.GitCommitParams) { p.Message = " "; p.MessageHash = rpc.GitCommitHash([]byte(p.Message)) },
			func(p *rpc.GitCommitParams) {
				p.Message = strings.Repeat("x", rpc.GitCommitMessageLimit+1)
				p.MessageHash = rpc.GitCommitHash([]byte(p.Message))
			},
			func(p *rpc.GitCommitParams) { p.IndexID = "" },
			func(p *rpc.GitCommitParams) { p.Paths = slices.Clone(p.Paths); p.Paths[0].Entry.Path = "../new" },
			func(p *rpc.GitCommitParams) { p.Paths = slices.Clone(p.Paths); p.Paths[0].Entry.Path = "/tmp/new" },
		)
	})
}

func TestDesktopGitCommitLocksCancelAndLastMessage(t *testing.T) {
	for _, saveFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "save-first", false: "commit-first"}[saveFirst], func(t *testing.T) {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "clicked\n")
			p := commitParams(t, base, rpc.GitCommitPaths, "a.txt")
			assertGitSaveLockCoord[rpc.GitCommitResult](t, d, socket, owner, "git.commit", "commit -F", filepath.Join(root, "a.txt"), p, *p.Paths[0].Version, saveFirst,
				func(out rpc.GitCommitResult) { assertGitConflict(t, out.Status, out.Started, out.Logs) },
				func(out rpc.GitCommitResult, saveErr error) {
					gitMust(t, saveErr)
					if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "show", "HEAD:a.txt") != "clicked" {
						t.Fatal("commit/save lock failed", out)
					}
				},
			)
		})
	}
	for _, cancelOp := range []bool{false, true} {
		t.Run(map[bool]string{true: "cancel", false: "hook"}[cancelOp], func(t *testing.T) {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "new", "new")
			p := commitParams(t, base, rpc.GitCommitPaths, "new")
			marker := filepath.Join(t.TempDir(), "hook")
			t.Setenv("COMMIT_STARTED", marker)
			script := "#!/bin/sh\necho rejected >&2\nexit 1\n"
			if cancelOp {
				script = "#!/bin/sh\ntouch \"$COMMIT_STARTED\"\nwhile :; do sleep 0.01; done\n"
			}
			gitMust(t, os.WriteFile(filepath.Join(root, ".git/hooks/pre-commit"), []byte(script), 0700))
			var out rpc.GitCommitResult
			if cancelOp {
				out = runGitCancelWhenReady[rpc.GitCommitResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.commit", p), marker)
				if out.Status != rpc.GitFetchCanceled {
					t.Fatal(out)
				}
			} else {
				out = gitWriteRPC[rpc.GitCommitResult](t, socket, owner, 1, "git.commit", p)
			}
			if !out.Started || out.Status == rpc.GitFetchSucceeded || readGit(t, root, "rev-parse", "HEAD") != p.Head || readGit(t, root, "show", ":new") != "new" {
				t.Fatal("failed commit reset staging", out)
			}
			for _, r := range out.Logs {
				if slices.Contains(r.Args, "reset") || slices.Contains(r.Args, "--no-verify") {
					t.Fatal("unsafe command", r.Args)
				}
			}
		})
	}
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{true: "last-message-head-changed", false: "last-message"}[changed], func(t *testing.T) {
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "commit", "--amend", "-qm", "subject\n\ncomplete body")
			marker := filepath.Join(t.TempDir(), "commands")
			t.Setenv("COMMIT_COMMANDS", marker)
			script := `case " $* " in *" log -1 --format=%B "*) printf '%s\n' "$*" >> "$COMMIT_COMMANDS";; esac`
			if changed {
				script += "\ncase \" $* \" in *\" log -1 --format=%B \"*) /usr/bin/git commit --allow-empty -qm changed;; esac"
			}
			gitReadWrapper(t, script)
			var out rpc.GitStatusResult
			err := mediaTestCall(t.Context(), socket, owner, "git.status", rpc.GitStatusParams{Path: root, LastMessage: true}, &out)
			if changed {
				desktopErrorCode(t, err, rpc.CodeConflict)
			} else if err != nil || out.LastMessage != "subject\n\ncomplete body" || out.Identity != base.Expected {
				t.Fatalf("last message %+v %v", out, err)
			}
			if b, _ := os.ReadFile(marker); string(b) != "-c core.fsmonitor=false log -1 --format=%B\n" {
				t.Fatal("wrong message read", string(b))
			}
		})
	}
}
