package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func integrateParams(t *testing.T, base rpc.GitFetchParams, action, branch string, oids ...string) rpc.GitIntegrateParams {
	t.Helper()
	st, err := gitx.ReadStatusChecked(t.Context(), base.Expected.Root)
	gitMust(t, err)
	p := rpc.GitIntegrateParams{GitFetchParams: base, Action: action, Head: st.Commit, Current: st.Head, OIDs: oids}
	if branch != "" {
		p.Branch, p.BranchOID = branch, readGit(t, base.Expected.Root, "rev-parse", "refs/heads/"+branch)
	}
	if action == rpc.GitIntegrateContinue || action == rpc.GitIntegrateSkip || action == rpc.GitIntegrateAbort {
		p.Operation = st.Operation
	}
	if action == rpc.GitIntegrateContinue {
		p.IndexID = st.IndexID
	}
	return p
}

func requireIntegrateCmd(t *testing.T, out rpc.GitIntegrateResult, args ...string) {
	t.Helper()
	if !out.Started || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, args) {
		t.Fatalf("command mismatch: %+v want %q", out, args)
	}
}

func TestDesktopGitIntegratePreconditions(t *testing.T) {
	for _, action := range []string{rpc.GitIntegrateMerge, rpc.GitIntegrateRebase, rpc.GitIntegrateCheckoutRebase} {
		for _, change := range []string{"target", "head", "current", "identity", "registration", "remote"} {
			if action == rpc.GitIntegrateCheckoutRebase && change == "remote" {
				continue
			}
			t.Run(action+"/"+change, func(t *testing.T) {
				t.Parallel()
				d, socket, owner, base := gitWriteFixture(t, true)
				root := base.Expected.Root
				readGit(t, root, "branch", "topic")
				p := integrateParams(t, base, action, "topic")
				switch change {
				case "target":
					readGit(t, root, "switch", "topic")
					gitCommitFile(t, root, "topic", "new")
					readGit(t, root, "switch", "main")
				case "head":
					gitCommitFile(t, root, "new", "new")
				case "current":
					readGit(t, root, "switch", "-c", "other")
				case "identity":
					p.Expected.RootInode++
				case "registration":
					gitMust(t, d.store.SetWorkspacePath(base.WorkspaceID, t.TempDir(), ""))
				case "remote":
					p.Remote, p.Branch = true, "origin/topic"
					readGit(t, root, "update-ref", "refs/remotes/origin/topic", p.Head)
					readGit(t, root, "update-ref", "refs/remotes/origin/topic", gitCommitFile(t, root, "later", "later"))
					readGit(t, root, "reset", "--hard", p.Head)
				}
				before := readGit(t, root, "rev-parse", "HEAD")
				out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", p)
				assertGitConflict(t, out.Status, out.Started, out.Logs)
				if readGit(t, root, "rev-parse", "HEAD") != before {
					t.Fatal("changed HEAD")
				}
			})
		}
	}
}

func TestDesktopGitIntegrateMergeAndFlows(t *testing.T) {
	t.Run("merge-continue", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		head, topic := gitMakeConflict(t, root)
		out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", integrateParams(t, base, rpc.GitIntegrateMerge, "topic"))
		requireIntegrateCmd(t, out, "merge", "--no-edit", "--", "topic")
		if st, _ := gitx.ReadStatusChecked(t.Context(), root); out.Status != rpc.GitFetchFailed || st.Operation != "merge" || !slices.ContainsFunc(st.Entries, func(e gitx.Entry) bool { return e.Conflict }) {
			t.Fatal("merge aborted", out, st)
		}
		p := integrateParams(t, base, rpc.GitIntegrateContinue, "")
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 2, "git.integrate", p)
		assertGitConflict(t, out.Status, out.Started, out.Logs)
		gitWriteFile(t, root, "a.txt", "resolved\n")
		readGit(t, root, "add", "a.txt")
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 3, "git.integrate", p)
		assertGitConflict(t, out.Status, out.Started, out.Logs)
		p = integrateParams(t, base, rpc.GitIntegrateContinue, "")
		message := gitReadFile(t, base.Expected.GitDir, "MERGE_MSG")
		hook := filepath.Join(base.Expected.GitDir, "hooks", "pre-commit")
		gitMust(t, os.WriteFile(hook, []byte("#!/bin/sh\necho hook-refused >&2\nexit 1\n"), 0700))
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 4, "git.integrate", p)
		requireIntegrateCmd(t, out, "commit", "-F", "-")
		if st, _ := gitx.ReadStatusChecked(t.Context(), root); out.Status != rpc.GitFetchFailed || st.Operation != "merge" || st.Commit != head {
			t.Fatal("hook failure aborted merge", out, st)
		}
		os.Remove(hook)
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 5, "git.integrate", p)
		requireIntegrateCmd(t, out, "commit", "-F", "-")
		if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "show", "-s", "--format=%P", "HEAD") != head+" "+topic || readGit(t, root, "show", "-s", "--format=%B", "HEAD") != strings.TrimSpace(message) {
			t.Fatal("lost merge parents or MERGE_MSG", out)
		}
	})
	for _, tc := range []struct {
		name  string
		value string
	}{
		{name: "missing", value: "missing"},
		{name: "empty", value: ""},
		{name: "whitespace", value: " \n"},
		{name: "nul", value: "x\x00y"},
		{name: "invalid-utf8", value: string([]byte{0xff})},
		{name: "over-limit", value: strings.Repeat("x", rpc.GitCommitMessageLimit+1)},
	} {
		t.Run("merge-msg-"+tc.name, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitMakeConflict(t, root)
			gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", integrateParams(t, base, rpc.GitIntegrateMerge, "topic"))
			gitWriteFile(t, root, "a.txt", "resolved")
			readGit(t, root, "add", "a.txt")
			file := filepath.Join(base.Expected.GitDir, "MERGE_MSG")
			if tc.value == "missing" {
				os.Remove(file)
			} else {
				gitMust(t, os.WriteFile(file, []byte(tc.value), 0600))
			}
			out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 2, "git.integrate", integrateParams(t, base, rpc.GitIntegrateContinue, ""))
			assertGitConflict(t, out.Status, out.Started, out.Logs)
		})
	}
	for _, mode := range []string{"normal", "occupied", "detached", "same"} {
		t.Run("checkout-rebase/"+mode, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "switch", "-c", "topic")
			gitCommitFile(t, root, "topic", "topic")
			readGit(t, root, "switch", "main")
			head := gitCommitFile(t, root, "main", "main")
			if mode == "detached" {
				readGit(t, root, "switch", "--detach", head)
			}
			p := integrateParams(t, base, rpc.GitIntegrateCheckoutRebase, "topic")
			if mode == "occupied" {
				readGit(t, root, "worktree", "add", filepath.Join(t.TempDir(), "other"), "topic")
			}
			if mode == "same" {
				p.Action, p.Branch, p.BranchOID = rpc.GitIntegrateRebase, "main", head
			}
			out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", p)
			if mode == "occupied" || mode == "same" {
				assertGitConflict(t, out.Status, out.Started, out.Logs)
				if readGit(t, root, "branch", "--show-current") != "main" || readGit(t, root, "rev-parse", "HEAD") != head {
					t.Fatal("switched occupied branch")
				}
				return
			}
			cur := "main"
			if mode == "detached" {
				cur = "HEAD"
			}
			requireIntegrateCmd(t, out, "rebase", cur, "topic")
			if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "branch", "--show-current") != "topic" || readGit(t, root, "rev-parse", "HEAD^") != head {
				t.Fatal(out)
			}
		})
	}
	for _, conflict := range []bool{false, true} {
		t.Run("cherry-pick/"+map[bool]string{false: "ordered", true: "continue"}[conflict], func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "switch", "-c", "topic")
			first := gitCommitFile(t, root, "a.txt", "first\n")
			path := "a.txt"
			if conflict {
				path = "second"
			}
			second := gitCommitFile(t, root, path, "second\n")
			readGit(t, root, "switch", "main")
			if conflict {
				gitCommitFile(t, root, "a.txt", "main\n")
			}
			p := integrateParams(t, base, rpc.GitIntegrateCherryPick, "", first, second)
			out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", p)
			requireIntegrateCmd(t, out, "cherry-pick", first, second)
			if conflict {
				if st, _ := gitx.ReadStatusChecked(t.Context(), root); out.Status != rpc.GitFetchFailed || st.Operation != "cherry-pick" || readGit(t, root, "rev-parse", "HEAD") != p.Head {
					t.Fatal("pick did not stop", out, st)
				}
				if _, err := os.Stat(filepath.Join(root, "second")); !os.IsNotExist(err) {
					t.Fatal("second commit applied early")
				}
				gitWriteFile(t, root, "a.txt", "resolved\n")
				readGit(t, root, "add", "a.txt")
				out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 2, "git.integrate", integrateParams(t, base, rpc.GitIntegrateContinue, ""))
				requireIntegrateCmd(t, out, "cherry-pick", "--continue")
			}
			if out.Status != rpc.GitFetchSucceeded || gitReadFile(t, root, path) != "second\n" || readGit(t, root, "rev-list", "--count", p.Head+"..HEAD") != "2" {
				t.Fatal("sequence lost", out)
			}
		})
	}
	t.Run("revert-skip-abort", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		head, _ := gitMakeConflict(t, root)
		gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", integrateParams(t, base, rpc.GitIntegrateMerge, "topic"))
		out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 2, "git.integrate", integrateParams(t, base, rpc.GitIntegrateSkip, ""))
		assertGitConflict(t, out.Status, out.Started, out.Logs)
		p := integrateParams(t, base, rpc.GitIntegrateAbort, "")
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 3, "git.integrate", p)
		requireIntegrateCmd(t, out, "merge", "--abort")
		if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "rev-parse", "HEAD") != head {
			t.Fatal(out)
		}
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 4, "git.integrate", p)
		assertGitConflict(t, out.Status, out.Started, out.Logs)
		changed := gitCommitFile(t, root, "a.txt", "changed\n")
		gitCommitFile(t, root, "a.txt", "later\n")
		out = gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 5, "git.integrate", integrateParams(t, base, rpc.GitIntegrateRevert, "", changed))
		requireIntegrateCmd(t, out, "revert", "--no-edit", changed)
		if st, _ := gitx.ReadStatusChecked(t.Context(), root); out.Status != rpc.GitFetchFailed || st.Operation != "revert" {
			t.Fatal("revert aborted", out, st)
		}
	})
	for _, operation := range []string{"rebase", "cherry-pick", "revert"} {
		for _, action := range []string{"continue", "skip", "abort"} {
			if operation == "revert" && action == "skip" {
				continue
			}
			t.Run("progress/"+operation+"/"+action, func(t *testing.T) {
				t.Parallel()
				_, socket, owner, base := gitWriteFixture(t, true)
				root := base.Expected.Root
				head, topic := gitMakeConflict(t, root)
				var p rpc.GitIntegrateParams
				switch operation {
				case "rebase":
					p = integrateParams(t, base, operation, "topic")
				case "cherry-pick":
					p = integrateParams(t, base, operation, "", topic)
				case "revert":
					gitCommitFile(t, root, "a.txt", "later")
					p = integrateParams(t, base, operation, "", head)
					head = p.Head
				}
				if out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", p); out.Status != rpc.GitFetchFailed {
					t.Fatal("expected conflict", out)
				}
				if action == "continue" {
					gitWriteFile(t, root, "a.txt", "resolved")
					readGit(t, root, "add", "a.txt")
				}
				p = integrateParams(t, base, action, "")
				if action == "skip" {
					gitWriteFile(t, root, "unrelated", "index changed")
					readGit(t, root, "add", "unrelated")
				}
				out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 2, "git.integrate", p)
				requireIntegrateCmd(t, out, operation, "--"+action)
				if out.Status != rpc.GitFetchSucceeded || (action == "abort" && readGit(t, root, "rev-parse", "HEAD") != head) {
					t.Fatal(out)
				}
			})
		}
	}
	for _, action := range []string{"merge", "rebase"} {
		t.Run("remote-refs/"+action, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "switch", "-c", "topic")
			topic := gitCommitFile(t, root, "topic", "topic")
			readGit(t, root, "switch", "main")
			readGit(t, root, "update-ref", "refs/remotes/origin/topic", topic)
			p := integrateParams(t, base, action, "")
			p.Branch, p.BranchOID, p.Remote = "origin/topic", topic, true
			out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", p)
			want := []string{"rebase", "origin/topic"}
			if action == "merge" {
				want = []string{"merge", "--no-edit", "--", "origin/topic"}
			}
			requireIntegrateCmd(t, out, want...)
			if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "rev-parse", "HEAD") != topic {
				t.Fatal(out)
			}
		})
	}
	for _, current := range []bool{false, true} {
		t.Run("shadowed/"+map[bool]string{true: "current", false: "target"}[current], func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			original := readGit(t, root, "rev-parse", "HEAD")
			readGit(t, root, "switch", "-c", "topic")
			gitCommitFile(t, root, "topic", "topic")
			readGit(t, root, "switch", "main")
			gitCommitFile(t, root, "main", "main")
			action, name := rpc.GitIntegrateMerge, "topic"
			if current {
				action, name = rpc.GitIntegrateCheckoutRebase, "main"
			}
			readGit(t, root, "tag", name, original)
			out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 1, "git.integrate", integrateParams(t, base, action, "topic"))
			assertGitConflict(t, out.Status, out.Started, out.Logs)
		})
	}
	t.Run("validation", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		readGit(t, root, "branch", "topic")
		p := integrateParams(t, base, rpc.GitIntegrateMerge, "topic")
		assertGitBadParams(t, socket, owner, "git.integrate", p,
			func(q *rpc.GitIntegrateParams) { q.Branch = "--abort" },
			func(q *rpc.GitIntegrateParams) { q.Branch = "main..topic" },
			func(q *rpc.GitIntegrateParams) { q.Action = "reset" },
			func(q *rpc.GitIntegrateParams) { q.Head = "HEAD" },
			func(q *rpc.GitIntegrateParams) {
				*q = integrateParams(t, base, rpc.GitIntegrateCherryPick, "")
				q.OIDs = slices.Repeat([]string{q.Head}, 501)
			},
		)
		out := gitWriteRPC[rpc.GitIntegrateResult](t, socket, owner, 20, "git.integrate", integrateParams(t, base, rpc.GitIntegrateCherryPick, "", readGit(t, root, "rev-parse", "HEAD:a.txt")))
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
	t.Run("locks", func(t *testing.T) {
		t.Parallel()
		for _, cross := range []bool{false, true} {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "branch", "topic")
			target := base
			if cross {
				target = gitAddWorktreeWorkspace(t, d, base, "integrate-other", "other")
			}
			release, err := d.lockFetchTarget(t.Context(), base)
			gitMust(t, err)
			out := runGitQueuedWrite[rpc.GitIntegrateResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.integrate", integrateParams(t, target, rpc.GitIntegrateMerge, "topic")), release, true, func() {
				oid := gitCommitFile(t, root, "later", "later")
				if cross {
					readGit(t, root, "update-ref", "refs/heads/topic", oid)
				}
			})
			assertGitConflict(t, out.Status, out.Started, out.Logs)
		}
	})
}

func TestDesktopGitIntegrateCancelDoesNotAbort(t *testing.T) {
	for _, cancelOp := range []bool{false, true} {
		t.Run(map[bool]string{false: "disconnect", true: "cancel"}[cancelOp], func(t *testing.T) {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "switch", "-c", "topic")
			gitCommitFile(t, root, "topic", "topic")
			readGit(t, root, "switch", "main")
			head := gitCommitFile(t, root, "main", "main")
			started, gate, aborts := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "gate"), filepath.Join(t.TempDir(), "aborts")
			t.Setenv("INTEGRATE_STARTED", started)
			t.Setenv("INTEGRATE_GATE", gate)
			t.Setenv("INTEGRATE_ABORTS", aborts)
			gitMust(t, os.WriteFile(filepath.Join(base.Expected.GitDir, "hooks", "pre-merge-commit"), []byte("#!/bin/sh\ntouch \"$INTEGRATE_STARTED\"\nwhile test ! -f \"$INTEGRATE_GATE\"; do sleep 0.01; done\n"), 0700))
			gitReadWrapper(t, `case "$1:$2" in merge:--abort) touch "$INTEGRATE_ABORTS";; esac`)
			out := runGitDisconnectTakeover[rpc.GitIntegrateResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.integrate", integrateParams(t, base, rpc.GitIntegrateMerge, "topic")), started, gate, cancelOp)
			if _, err := os.Stat(aborts); !os.IsNotExist(err) {
				t.Fatal("cancel invoked abort")
			}
			if !out.Started || (cancelOp && (out.Status != rpc.GitFetchCanceled || readGit(t, root, "rev-parse", "HEAD") != head)) || (!cancelOp && out.Status != rpc.GitFetchSucceeded) {
				t.Fatal(out)
			}
		})
	}
}
