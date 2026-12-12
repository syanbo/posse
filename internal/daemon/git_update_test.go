package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/writecoord"
)

func updateParams(t *testing.T, target rpc.GitFetchParams, name string) rpc.GitUpdateParams {
	t.Helper()
	branches, err := gitx.Branches(t.Context(), target.Expected.Root)
	gitMust(t, err)
	for _, b := range branches {
		if !b.Remote && b.Name == name {
			return rpc.GitUpdateParams{GitFetchParams: target, Branch: b.Name, BranchOID: b.OID, Upstream: b.Upstream, Current: b.Current}
		}
	}
	t.Fatal("missing branch")
	return rpc.GitUpdateParams{}
}

func TestDesktopGitUpdateCurrentAndScenarios(t *testing.T) {
	for _, mode := range []string{"clean-autostash", "autostash-conflict", "rebase-conflict"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			_, w, socket, owner, target, _ := gitRemoteFixture(t)
			readGit(t, w.Path, "branch", "--set-upstream-to=origin/main", "main")
			readGit(t, w.Path, "config", "user.name", "Update test")
			readGit(t, w.Path, "config", "user.email", "update@example.invalid")
			seed := filepath.Join(t.TempDir(), "seed")
			readGit(t, w.Path, "clone", "-q", "-b", "main", readGit(t, w.Path, "remote", "get-url", "origin"), seed)
			gitWriteFile(t, seed, "a.txt", "remote\n")
			readGit(t, seed, "commit", "-qam", "remote file")
			readGit(t, seed, "push", "-q", "origin", "main")
			remote := readGit(t, seed, "rev-parse", "HEAD")
			// 已存在的 autostash 必须保留，不能误认成这次遗留。
			gitWriteFile(t, w.Path, "a.txt", "old stash\n")
			readGit(t, w.Path, "stash", "push", "-qm", "old")
			old := readGit(t, w.Path, "rev-parse", "stash@{0}")
			readGit(t, w.Path, "stash", "store", "-m", "autostash", old)
			switch mode {
			case "clean-autostash":
				gitCommitFile(t, w.Path, "local.txt", "local commit\n")
				gitWriteFile(t, w.Path, "local.txt", "dirty\n")
			case "autostash-conflict":
				gitWriteFile(t, w.Path, "a.txt", "dirty\n")
			case "rebase-conflict":
				gitWriteFile(t, w.Path, "a.txt", "local commit\n")
				readGit(t, w.Path, "commit", "-qam", "local commit")
			}
			p := updateParams(t, target, "main")
			out := gitWriteRPC[rpc.GitUpdateResult](t, socket, owner, 1, "git.update", p)
			if !out.Started || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"pull", "--rebase", "--autostash"}) {
				t.Fatalf("update %+v", out)
			}
			switch mode {
			case "clean-autostash":
				if out.Status != rpc.GitFetchSucceeded || out.Autostash != nil || out.Incoming != 2 || readGit(t, w.Path, "rev-parse", "HEAD^") != remote || readGit(t, w.Path, "log", "-1", "--format=%s") != "local commit" || readGit(t, w.Path, "rev-parse", "stash@{0}") != old || gitReadFile(t, w.Path, "local.txt") != "dirty\n" {
					t.Fatalf("clean %+v", out)
				}
			case "autostash-conflict":
				if out.Status != rpc.GitFetchSucceeded || out.Error != nil || out.Autostash == nil || !out.Autostash.Conflicts || out.Autostash.Stash == old || out.Autostash.Stash != readGit(t, w.Path, "rev-parse", "stash@{0}") || readGit(t, w.Path, "rev-parse", "HEAD") != remote || readGit(t, w.Path, "diff", "--name-only", "--diff-filter=U") != "a.txt" {
					t.Fatalf("autostash %+v", out)
				}
			case "rebase-conflict":
				if _, err := os.Stat(filepath.Join(p.Expected.GitDir, "rebase-merge")); err != nil || out.Status != rpc.GitFetchFailed || out.Autostash != nil || readGit(t, w.Path, "diff", "--name-only", "--diff-filter=U") != "a.txt" {
					t.Fatalf("rebase %+v", out)
				}
			}
			assertGitCached(t, socket, owner, 1, out, nil)
		})
	}
	for _, diverged := range []bool{false, true} {
		t.Run(map[bool]string{false: "fast-forward", true: "diverged"}[diverged], func(t *testing.T) {
			t.Parallel()
			_, w, socket, owner, target, latest := gitRemoteFixture(t)
			readGit(t, w.Path, "branch", "--set-upstream-to=origin/main", "main")
			if diverged {
				readGit(t, w.Path, "commit", "--allow-empty", "-qm", "local")
			}
			before := readGit(t, w.Path, "rev-parse", "main")
			readGit(t, w.Path, "switch", "-qc", "other")
			out := gitWriteRPC[rpc.GitUpdateResult](t, socket, owner, 1, "git.update", updateParams(t, target, "main"))
			want, status := latest, rpc.GitFetchSucceeded
			if diverged {
				want, status = before, rpc.GitFetchFailed
			}
			if !out.Started || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"fetch", "origin", "main:refs/heads/main"}) || out.Status != status || readGit(t, w.Path, "rev-parse", "main") != want || readGit(t, w.Path, "branch", "--show-current") != "other" || (!diverged && out.Incoming != 1) {
				t.Fatalf("other %+v", out)
			}
		})
	}
	t.Run("plus-branch", func(t *testing.T) {
		t.Parallel()
		_, w, socket, owner, target, latest := gitRemoteFixture(t)
		readGit(t, readGit(t, w.Path, "remote", "get-url", "origin"), "update-ref", "refs/heads/+main", latest)
		readGit(t, w.Path, "update-ref", "refs/remotes/origin/+main", "HEAD")
		readGit(t, w.Path, "branch", "--set-upstream-to=origin/+main", "main")
		readGit(t, w.Path, "commit", "--allow-empty", "-qm", "local divergence")
		before := readGit(t, w.Path, "rev-parse", "main")
		readGit(t, w.Path, "switch", "-qc", "other")
		if out := gitWriteRPC[rpc.GitUpdateResult](t, socket, owner, 1, "git.update", updateParams(t, target, "main")); out.Status != rpc.GitFetchFailed || !out.Started || readGit(t, w.Path, "rev-parse", "main") != before || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"fetch", "origin", "refs/heads/+main:refs/heads/main"}) {
			t.Fatalf("plus branch forced update: %+v", out)
		}
	})
	t.Run("lock-queued", func(t *testing.T) {
		t.Parallel()
		d, w, socket, owner, target, _ := gitRemoteFixture(t)
		readGit(t, w.Path, "branch", "--set-upstream-to=origin/main", "main")
		p := updateParams(t, target, "main")
		release, err := d.writes.Acquire(t.Context(), writecoord.Scope{Keys: []string{"git:" + resourceKey(p.Expected.CommonDir)}})
		gitMust(t, err)
		defer release()
		out := runGitQueuedWrite[rpc.GitUpdateResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.update", p), release, false, func() {
			readGit(t, w.Path, "commit", "--allow-empty", "-qm", "changed while queued")
		})
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
	t.Run("no-upstream", func(t *testing.T) {
		t.Parallel()
		_, _, socket, owner, target, _ := gitRemoteFixture(t)
		if out := gitWriteRPC[rpc.GitUpdateResult](t, socket, owner, 1, "git.update", updateParams(t, target, "main")); out.Status != rpc.GitFetchFailed || out.Started || out.Error == nil || !strings.Contains(out.Error.Message, gitx.ErrNoUpstream.Error()) {
			t.Fatalf("no upstream %+v", out)
		}
	})
}

func TestDesktopGitUpdateChanged(t *testing.T) {
	cases := map[string]func(*testing.T, string, *rpc.GitUpdateParams){
		"oid": func(t *testing.T, root string, _ *rpc.GitUpdateParams) {
			readGit(t, root, "commit", "--allow-empty", "-qm", "changed")
		},
		"head": func(t *testing.T, root string, _ *rpc.GitUpdateParams) { readGit(t, root, "switch", "-qc", "other") },
		"upstream": func(t *testing.T, root string, _ *rpc.GitUpdateParams) {
			readGit(t, root, "config", "branch.main.merge", "refs/heads/other")
		},
		"other-head": func(t *testing.T, root string, _ *rpc.GitUpdateParams) { readGit(t, root, "switch", "-q", "main") },
		"other-oid":  func(_ *testing.T, _ string, p *rpc.GitUpdateParams) { p.BranchOID = strings.Repeat("a", 40) },
		"worktree": func(t *testing.T, root string, _ *rpc.GitUpdateParams) {
			readGit(t, root, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "main")
		},
		"workspace": func(_ *testing.T, _ string, p *rpc.GitUpdateParams) { p.WorkspacePath += "-changed" },
		"identity":  func(_ *testing.T, _ string, p *rpc.GitUpdateParams) { p.Expected.RootInode++ },
		"deleted": func(t *testing.T, root string, _ *rpc.GitUpdateParams) {
			readGit(t, root, "switch", "-qc", "other")
			readGit(t, root, "branch", "-D", "main")
		},
	}
	for mode, mutate := range cases {
		t.Run(mode, func(t *testing.T) {
			_, w, socket, owner, target, _ := gitRemoteFixture(t)
			readGit(t, w.Path, "branch", "--set-upstream-to=origin/main", "main")
			if strings.HasPrefix(mode, "other-") || mode == "worktree" {
				readGit(t, w.Path, "switch", "-qc", "other")
			}
			p := updateParams(t, target, "main")
			mutate(t, w.Path, &p)
			gitReadWrapper(t, `case " $* " in *" pull "*|*" fetch "*) echo forbidden >&2; exit 91;; esac`)
			out := gitWriteRPC[rpc.GitUpdateResult](t, socket, owner, 1, "git.update", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
		})
	}
}
