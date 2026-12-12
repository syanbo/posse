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

func pathsParams(t *testing.T, base rpc.GitFetchParams, action string, names ...string) rpc.GitPathsParams {
	t.Helper()
	st, err := gitx.ReadStatus(t.Context(), base.Expected.Root)
	gitMust(t, err)
	p := rpc.GitPathsParams{GitFetchParams: base, Action: action, Head: st.Commit}
	for _, name := range names {
		found := false
		for _, e := range st.Entries {
			if e.Path != name {
				continue
			}
			found = true
			item := rpc.GitPath{Entry: e}
			if action == rpc.GitPathsRollback || action == rpc.GitPathsTake || action == rpc.GitPathsWrite {
				v, err := files.ReadVersion(t.Context(), filepath.Join(base.Expected.Root, e.Path))
				gitMust(t, err)
				item.Version = &v
				if e.Orig != "" {
					ov, err := files.ReadVersion(t.Context(), filepath.Join(base.Expected.Root, e.Orig))
					gitMust(t, err)
					item.OrigVersion = &ov
				}
			}
			if action == rpc.GitPathsRollback {
				if e.Untracked || e.X == 'A' {
					p.Remove = append(p.Remove, item)
				} else {
					p.Restore = append(p.Restore, item)
				}
			} else {
				p.Paths = append(p.Paths, item)
			}
		}
		if !found {
			t.Fatalf("missing status entry %s: %+v", name, st)
		}
	}
	return p
}

func TestDesktopGitPathsCommands(t *testing.T) {
	for _, mode := range []string{"stage", "unstage", "unborn", "restore", "rename", "remove", "ours", "theirs", "resolve", "write"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, mode != "unborn")
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "changed\n")
			var p rpc.GitPathsParams
			var want [][]string
			switch mode {
			case "stage":
				gitWriteFile(t, root, "[new]*.txt", "new")
				p, want = pathsParams(t, base, rpc.GitPathsStage, "[new]*.txt"), [][]string{{"add", "-A", "--", ":(literal)[new]*.txt"}}
			case "unstage", "unborn":
				readGit(t, root, "add", "a.txt")
				p, want = pathsParams(t, base, rpc.GitPathsUnstage, "a.txt"), [][]string{{"restore", "--staged", "--", ":(literal)a.txt"}}
				if mode == "unborn" {
					want = [][]string{{"rm", "--cached", "-r", "-q", "--", ":(literal)a.txt"}}
				}
			case "restore", "rename":
				path := "a.txt"
				if mode == "rename" {
					readGit(t, root, "restore", "--worktree", "a.txt")
					readGit(t, root, "mv", "a.txt", "b.txt")
					path = "b.txt"
				}
				p, want = pathsParams(t, base, rpc.GitPathsRollback, path), [][]string{{"restore", "--source=HEAD", "--staged", "--worktree", "--", ":(literal)" + path}}
				if mode == "rename" {
					want[0] = append(want[0], ":(literal)a.txt")
				}
			case "remove":
				gitWriteFile(t, root, "[new]*.txt", "new")
				p, want = pathsParams(t, base, rpc.GitPathsRollback, "[new]*.txt"), [][]string{{"rm", "--cached", "-q", "--ignore-unmatch", "--", ":(literal)[new]*.txt"}}
			case "ours", "theirs", "resolve":
				readGit(t, root, "commit", "-qam", "ours")
				readGit(t, root, "switch", "-c", "other", "HEAD~1")
				gitWriteFile(t, root, "a.txt", "theirs\n")
				readGit(t, root, "commit", "-qam", "theirs")
				readGit(t, root, "switch", "main")
				_, _ = gitx.PathsBounded(t.Context(), root, []string{"merge", "other"})
				action := rpc.GitPathsTake
				if mode == "resolve" {
					action = rpc.GitPathsResolve
				}
				p = pathsParams(t, base, action, "a.txt")
				p.Ours = mode == "ours"
				side := "--theirs"
				if p.Ours {
					side = "--ours"
				}
				want = [][]string{{"checkout", side, "--", ":(literal)a.txt"}, {"add", "--", ":(literal)a.txt"}}
				if mode == "resolve" {
					want = [][]string{{"add", "-A", "--", ":(literal)a.txt"}}
				}
			case "write":
				p = pathsParams(t, base, rpc.GitPathsWrite, "a.txt")
				p.Data = []byte("partial\n")
				p.Hash = rpc.GitCommitHash(p.Data)
			}
			out := gitWriteRPC[rpc.GitPathsResult](t, socket, owner, 1, "git.paths", p)
			if out.Status != rpc.GitFetchSucceeded || !out.Started || out.Error != nil || !reflect.DeepEqual(gitCmdArgs(out.Logs), want) {
				t.Fatalf("result %+v want %q", out, want)
			}
			if mode == "remove" {
				if _, err := os.Stat(filepath.Join(root, "[new]*.txt")); !os.IsNotExist(err) {
					t.Fatal("new file retained")
				}
			}
			if mode == "write" && (gitReadFile(t, root, "a.txt") != "partial\n" || out.Version == nil || out.Version.Hash != p.Hash || len(out.Target.Data) != 0) {
				t.Fatal("write result", out)
			}
		})
	}
	t.Run("rollback-groups", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		gitWriteFile(t, root, "a.txt", "changed\n")
		gitWriteFile(t, root, "added", "added")
		readGit(t, root, "add", "added")
		gitWriteFile(t, root, "new", "new")
		p := pathsParams(t, base, rpc.GitPathsRollback, "a.txt", "new")
		p.Unstage = pathsParams(t, base, rpc.GitPathsUnstage, "added").Paths
		out := gitWriteRPC[rpc.GitPathsResult](t, socket, owner, 1, "git.paths", p)
		want := [][]string{{"restore", "--source=HEAD", "--staged", "--worktree", "--", ":(literal)a.txt"}, {"restore", "--staged", "--", ":(literal)added"}, {"rm", "--cached", "-q", "--ignore-unmatch", "--", ":(literal)new"}}
		if out.Status != rpc.GitFetchSucceeded || !reflect.DeepEqual(gitCmdArgs(out.Logs), want) || gitReadFile(t, root, "added") != "added" || readGit(t, root, "ls-files", "added") != "" {
			t.Fatalf("ordered rollback %+v", out)
		}
	})
}

func TestDesktopGitPathsPreconditionsAndValidation(t *testing.T) {
	for _, mode := range []string{"version", "missing", "head", "unborn-head", "category", "remove-version", "workspace", "identity"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			d, socket, owner, base := gitWriteFixture(t, mode != "unborn-head")
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "clicked\n")
			p := pathsParams(t, base, rpc.GitPathsRollback, "a.txt")
			switch mode {
			case "version":
				gitWriteFile(t, root, "a.txt", "newer\n")
			case "missing":
				os.Remove(filepath.Join(root, "a.txt"))
			case "head":
				readGit(t, root, "commit", "--allow-empty", "-qm", "new head")
			case "unborn-head":
				readGit(t, root, "commit", "-qm", "first")
			case "category":
				gitWriteFile(t, root, "new", "new")
				p = pathsParams(t, base, rpc.GitPathsStage, "new")
				readGit(t, root, "add", "new")
			case "remove-version":
				gitWriteFile(t, root, "new", "new")
				p = pathsParams(t, base, rpc.GitPathsRollback, "new")
				gitWriteFile(t, root, "new", "newer")
			case "workspace":
				gitMust(t, d.store.SetWorkspacePath(base.WorkspaceID, t.TempDir(), ""))
			case "identity":
				p.Expected.RootInode++
			}
			before := gitReadFile(t, root, "a.txt")
			out := gitWriteRPC[rpc.GitPathsResult](t, socket, owner, 1, "git.paths", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			if gitReadFile(t, root, "a.txt") != before || (mode == "remove-version" && gitReadFile(t, root, "new") != "newer") {
				t.Fatal("changed file overwritten or removed")
			}
		})
	}
	for _, mode := range []string{"head", "version", "checksum", "directory"} {
		t.Run("write-"+mode, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "clicked\n")
			p := pathsParams(t, base, rpc.GitPathsWrite, "a.txt")
			p.Data = []byte("reverted\n")
			p.Hash = rpc.GitCommitHash(p.Data)
			switch mode {
			case "head":
				readGit(t, root, "commit", "--allow-empty", "-qm", "changed HEAD")
			case "version":
				gitWriteFile(t, root, "a.txt", "newer\n")
			case "checksum":
				p.Hash = strings.Repeat("0", 64)
				desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(owner, 1, "git.paths", p), nil), rpc.CodeBadRequest)
				return
			case "directory":
				os.Remove(filepath.Join(root, "a.txt"))
				os.Mkdir(filepath.Join(root, "a.txt"), 0700)
			}
			out := gitWriteRPC[rpc.GitPathsResult](t, socket, owner, 1, "git.paths", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			if gitReadFile(t, root, "a.txt") == "reverted\n" {
				t.Fatal("stale hunk written")
			}
		})
	}
	t.Run("bad-paths", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		gitWriteFile(t, base.Expected.Root, "new", "new")
		orig := pathsParams(t, base, rpc.GitPathsStage, "new")
		var muts []func(*rpc.GitPathsParams)
		for _, bad := range []string{"", "/tmp/a", "../a", "a/../b", "a\\b", "a/./b"} {
			muts = append(muts, func(p *rpc.GitPathsParams) { p.Paths = slices.Clone(p.Paths); p.Paths[0].Entry.Path = bad })
		}
		assertGitBadParams(t, socket, owner, "git.paths", orig, muts...)
	})
}

func TestDesktopGitPathsLocksAndCancel(t *testing.T) {
	for _, saveFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "save-first", false: "rollback-first"}[saveFirst], func(t *testing.T) {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "clicked\n")
			p := pathsParams(t, base, rpc.GitPathsRollback, "a.txt")
			assertGitSaveLockCoord[rpc.GitPathsResult](t, d, socket, owner, "git.paths", "restore --source=HEAD", filepath.Join(root, "a.txt"), p, *p.Restore[0].Version, saveFirst,
				func(out rpc.GitPathsResult) { assertGitConflict(t, out.Status, out.Started, out.Logs) },
				func(out rpc.GitPathsResult, saveErr error) {
					desktopErrorCode(t, saveErr, rpc.CodeConflict)
					if out.Status != rpc.GitFetchSucceeded || gitReadFile(t, root, "a.txt") != "base\n" {
						t.Fatal("old editor overwrote rollback", out)
					}
				},
			)
		})
	}
	for _, mode := range []string{"rm-failed", "during-rm", "cancel"} {
		t.Run("delete-"+mode, func(t *testing.T) {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "changed\n")
			gitWriteFile(t, root, "new", "new")
			p := pathsParams(t, base, rpc.GitPathsRollback, "a.txt", "new")
			gate := filepath.Join(t.TempDir(), "started")
			t.Setenv("PATHS_STARTED", gate)
			switch mode {
			case "rm-failed":
				gitReadWrapper(t, `case " $* " in *" rm --cached "*) echo failed >&2; exit 1;; esac`)
			case "during-rm":
				gitReadWrapper(t, `case " $* " in *" rm --cached "*) printf newer > new; exit 0;; esac`)
			case "cancel":
				gitReadWrapper(t, `case " $* " in *" rm --cached "*) touch "$PATHS_STARTED"; while :; do sleep 0.01; done;; esac`)
			}
			var out rpc.GitPathsResult
			if mode == "cancel" {
				out = runGitCancelWhenReady[rpc.GitPathsResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.paths", p), gate)
				if out.Status != rpc.GitFetchCanceled {
					t.Fatal(out)
				}
			} else {
				out = gitWriteRPC[rpc.GitPathsResult](t, socket, owner, 1, "git.paths", p)
			}
			if !out.Started || out.Status == rpc.GitFetchSucceeded || gitReadFile(t, root, "a.txt") != "base\n" || !strings.HasPrefix(gitReadFile(t, root, "new"), "new") {
				t.Fatal("failed operation corrupted files", out)
			}
		})
	}
}
