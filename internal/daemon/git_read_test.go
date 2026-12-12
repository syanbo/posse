package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func TestDesktopGitRead(t *testing.T) {
	_, c := gitReadClient(t)
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "unborn", true: "committed"}[commit], func(t *testing.T) {
			root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), commit)
			if commit {
				readGit(t, root, "tag", "v1")
				readGit(t, root, "switch", "-qc", "topic")
				readGit(t, root, "switch", "-q", "main")
				gitWriteFile(t, root, "a.txt", "stash\n")
				readGit(t, root, "stash", "push", "-qm", "saved")
				gitWriteFile(t, root, "a.txt", "base\nmore\n")
			}
			found, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: root, SingleRepo: true})
			if err != nil || len(found.Repos) != 1 {
				t.Fatalf("discover: %+v %v", found, err)
			}
			st, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: root, Full: true})
			if err != nil || st.Status == nil || st.Status.Head != "main" || st.Head["a.txt"].Added != 1 || st.Identity != found.Repos[0].Identity || (commit && len(st.Stashes) != 1) {
				t.Fatalf("status: %+v %v", st, err)
			}
			branches, err := c.GitBranches(t.Context(), rpc.GitBranchesParams{Path: root})
			gitMust(t, err)
			if (commit && (len(branches.Branches) != 2 || len(branches.Tags) != 1 || len(branches.Recent) != 2)) || (!commit && (len(branches.Branches) != 0 || len(branches.Recent) != 0)) {
				t.Fatalf("branches: %+v", branches)
			}
		})
	}
}

func TestDesktopGitDiscoverAliases(t *testing.T) {
	_, c := gitReadClient(t)
	base := t.TempDir()
	root := readGitRepo(t, filepath.Join(base, "source"), true)
	readGitRepo(t, filepath.Join(root, "nested"), true)
	worktree := filepath.Join(base, "worktree")
	readGit(t, root, "worktree", "add", "-qb", "other", worktree)
	space := filepath.Join(base, "space")
	gitMust(t, os.Mkdir(space, 0700))
	for _, name := range []string{"first", "second"} {
		gitMust(t, os.Symlink(root, filepath.Join(space, name)))
	}
	found, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: space})
	if err != nil || len(found.Repos) != 2 {
		t.Fatalf("nested/alias discovery: %+v %v", found, err)
	}
	for _, repo := range found.Repos {
		if len(repo.Aliases) != 1 || !strings.HasPrefix(repo.Root, space+"/") || repo.Identity.Root != repo.Real {
			t.Fatalf("aliases: %+v", repo)
		}
	}
	if one, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: filepath.Join(space, "first"), SingleRepo: true}); err != nil || len(one.Repos) != 1 {
		t.Fatalf("single: %+v %v", one, err)
	}
	a, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: root})
	gitMust(t, err)
	b, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: worktree})
	gitMust(t, err)
	if a.Identity.CommonDir != b.Identity.CommonDir || a.Identity.GitDir == b.Identity.GitDir || a.Identity.Root == b.Identity.Root {
		t.Fatalf("worktree identities: %+v %+v", a.Identity, b.Identity)
	}
}

func TestDesktopGitReadFailuresReplacementLimitsAndCancel(t *testing.T) {
	d, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	for _, stage := range []string{"diff", "stash", "reflog"} {
		t.Run(stage, func(t *testing.T) {
			gitReadWrapper(t, `case " $* " in *" `+stage+` "*) printf 'permission denied in query\n' >&2; exit 128;; esac`)
			var err error
			if stage == "reflog" {
				_, err = c.GitBranches(t.Context(), rpc.GitBranchesParams{Path: root})
			} else {
				_, err = c.GitStatus(t.Context(), rpc.GitStatusParams{Path: root, Full: true})
			}
			if err == nil || !strings.Contains(err.Error(), "permission denied in query") {
				t.Fatalf("lost %s failure: %v", stage, err)
			}
		})
	}
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run("limit-"+stream, func(t *testing.T) {
			redirect := ""
			if stream == "stderr" {
				redirect = " >&2"
			}
			gitReadWrapper(t, `case " $* " in *" status "*) /bin/dd if=/dev/zero bs=1048576 count=5`+redirect+` 2>/dev/null; exit 0;; esac`)
			if _, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: root}); err == nil || !strings.Contains(err.Error(), gitx.ErrReadLimit.Error()) {
				t.Fatalf("%s limit: %v", stream, err)
			}
		})
	}
	t.Run("bounded-error", func(t *testing.T) {
		gitReadWrapper(t, `case " $* " in *" status "*) /bin/dd if=/dev/zero bs=1048576 count=1 >&2 2>/dev/null; exit 128;; esac`)
		if _, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: root}); err == nil || len(err.Error()) > 9<<10 {
			t.Fatalf("unbounded error reply: %v", err)
		}
	})
	if _, err := gitReadResult(t.Context(), map[string]string{"data": strings.Repeat("\x00", rpc.GitReadLimit/2)}); err == nil {
		t.Fatal("JSON expansion bypassed limit")
	}
	t.Run("replacement", func(t *testing.T) {
		base := t.TempDir()
		r1 := readGitRepo(t, filepath.Join(base, "repo"), true)
		r2 := readGitRepo(t, filepath.Join(base, "next"), true)
		i1, err := os.Stat(r1)
		gitMust(t, err)
		i2, err := os.Stat(r2)
		gitMust(t, err)
		if i1.Size() != i2.Size() {
			t.Fatal("replacement directory size differs")
		}
		gitMust(t, os.Chtimes(r2, i1.ModTime(), i1.ModTime()))
		before, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: r1})
		gitMust(t, err)
		t.Setenv("READ_ROOT", r1)
		t.Setenv("READ_NEXT", r2)
		t.Setenv("READ_OLD", filepath.Join(base, "old"))
		runGitWrapperConflict(t, c, "git.status", rpc.GitStatusParams{Path: r1}, "status", `/bin/mv "$READ_ROOT" "$READ_OLD"; /bin/mv "$READ_NEXT" "$READ_ROOT"`)
		if after, err := gitx.RepositoryIdentityChecked(t.Context(), r1); err != nil || before.Identity.RootInode == after.RootInode {
			t.Fatalf("root was not replaced: %+v %v", after, err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		assertGitReadCancel(t, c, "status", "", rpc.GitStatusParams{Path: root}, d.gitStatus)
		ctx2, cancel2 := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel2()
		if _, err := c.GitStatus(ctx2, rpc.GitStatusParams{Path: root}); err == nil {
			t.Fatal("cancelled RPC succeeded")
		}
	})
	plain := t.TempDir()
	if found, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: plain}); err != nil || len(found.Repos) != 0 {
		t.Fatalf("ordinary folder: %+v %v", found, err)
	}
	if _, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: plain}); err == nil {
		t.Fatal("nonrepository status succeeded")
	}
	gitWriteFile(t, root, ".git/HEAD", "broken HEAD\n")
	if _, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: root}); err == nil {
		t.Fatal("corrupt repository hidden")
	}
	if _, err := c.GitStatus(t.Context(), rpc.GitStatusParams{Path: root, Full: true}); err == nil {
		t.Fatal("corrupt status succeeded")
	}
	if _, err := c.GitBranches(t.Context(), rpc.GitBranchesParams{Path: root}); err == nil {
		t.Fatal("corrupt branches succeeded")
	}
}
