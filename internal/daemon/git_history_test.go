package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func historyParams(t *testing.T, base rpc.GitFetchParams, action, oid string) rpc.GitHistoryParams {
	t.Helper()
	st, err := gitx.ReadStatusChecked(t.Context(), base.Expected.Root)
	gitMust(t, err)
	p := rpc.GitHistoryParams{GitFetchParams: base, Action: action, OID: oid, Head: st.Commit, Current: st.Head}
	if action == rpc.GitHistoryReset {
		p.Mode = "soft"
	}
	if action == rpc.GitHistoryReword || action == rpc.GitHistorySquash {
		p.Message = "new subject\n\nfull message\n#123"
		p.MessageHash = rpc.GitCommitHash([]byte(p.Message))
	}
	return p
}

func TestDesktopGitHistoryPreconditions(t *testing.T) {
	for _, action := range []string{"reset", "reword", "squash", "drop"} {
		for _, change := range []string{"head", "oid", "current", "identity", "registration", "merge", "rebase", "cherry-pick", "revert", "detached"} {
			t.Run(action+"/"+change, func(t *testing.T) {
				t.Parallel()
				d, socket, owner, base := gitWriteFixture(t, true)
				root := base.Expected.Root
				oid := gitCommitFile(t, root, "two", "second")
				p := historyParams(t, base, action, oid)
				switch change {
				case "head":
					gitCommitFile(t, root, "three", "third")
				case "oid":
					p.OID = strings.Repeat("f", 40)
				case "current":
					readGit(t, root, "switch", "-c", "other")
				case "detached":
					readGit(t, root, "checkout", "--detach")
					p.Current = ""
					gitCommitFile(t, root, "three", "third")
				case "identity":
					p.Expected.RootInode++
				case "registration":
					gitMust(t, d.store.SetWorkspacePath(base.WorkspaceID, t.TempDir(), ""))
				default:
					marker := map[string]string{"merge": "MERGE_HEAD", "rebase": "rebase-merge", "cherry-pick": "CHERRY_PICK_HEAD", "revert": "REVERT_HEAD"}[change]
					if change == "rebase" {
						os.Mkdir(filepath.Join(base.Expected.GitDir, marker), 0700)
					} else {
						gitWriteFile(t, base.Expected.GitDir, marker, oid)
					}
				}
				before := readGit(t, root, "rev-parse", "HEAD")
				out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 1, "git.history", p)
				assertGitConflict(t, out.Status, out.Started, out.Logs)
				if readGit(t, root, "rev-parse", "HEAD") != before {
					t.Fatal("precondition changed HEAD")
				}
			})
		}
	}
}

func TestDesktopGitHistoryOperations(t *testing.T) {
	for _, mode := range []string{"soft", "mixed", "hard"} {
		t.Run("reset/"+mode, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			old := readGit(t, root, "rev-parse", "HEAD")
			gitCommitFile(t, root, "a.txt", "committed")
			gitWriteFile(t, root, "a.txt", "staged")
			readGit(t, root, "add", "a.txt")
			gitWriteFile(t, root, "a.txt", "unstaged")
			p := historyParams(t, base, "reset", old)
			p.Mode = mode
			out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 1, "git.history", p)
			if out.Status != rpc.GitFetchSucceeded || !out.Started || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"reset", "--" + mode, old}) || readGit(t, root, "rev-parse", "HEAD") != old {
				t.Fatal(out)
			}
			data, index := gitReadFile(t, root, "a.txt"), readGit(t, root, "show", ":a.txt")
			if (mode == "soft" && (index != "staged" || data != "unstaged")) || (mode == "mixed" && (index == "staged" || data != "unstaged")) || (mode == "hard" && (data == "unstaged" || index == "staged")) {
				t.Fatalf("reset %s unexpected state: index=%q worktree=%q", mode, index, data)
			}
		})
	}
	for _, head := range []bool{true, false} {
		for _, hookFails := range []bool{false, true} {
			t.Run("reword/"+map[bool]string{true: "head", false: "old"}[head]+map[bool]string{true: "-hook", false: "-ok"}[hookFails], func(t *testing.T) {
				t.Parallel()
				_, socket, owner, base := gitWriteFixture(t, true)
				root := base.Expected.Root
				oid := gitCommitFile(t, root, "second", "second")
				if !head {
					gitCommitFile(t, root, "third", "third")
				}
				p := historyParams(t, base, "reword", oid)
				if hookFails {
					gitMust(t, os.WriteFile(filepath.Join(base.Expected.GitDir, "hooks", "commit-msg"), []byte("#!/bin/sh\necho hook-refused >&2\nexit 1\n"), 0700))
				}
				out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 1, "git.history", p)
				if !out.Started || len(out.Logs) != 1 || (head && !slices.Equal(out.Logs[0].Args, []string{"commit", "--amend", "--only", "-F", "-"})) || (!head && !slices.Contains(out.Logs[0].Args, "--autostash")) {
					t.Fatal(out)
				}
				if hookFails {
					if out.Status != rpc.GitFetchFailed || (head && readGit(t, root, "rev-parse", "HEAD") != p.Head) {
						t.Fatal(out)
					}
					if !head {
						if st, _ := gitx.ReadStatus(t.Context(), root); st.Operation != "rebase" {
							t.Fatal("rebase was aborted")
						}
					}
					return
				}
				target := "HEAD"
				if !head {
					target = "HEAD^"
				}
				encoded, _ := json.Marshal(out)
				if out.Status != rpc.GitFetchSucceeded || readGit(t, root, "show", "-s", "--format=%B", target) != p.Message || strings.Contains(string(encoded), "full message") || strings.Contains(string(encoded), "new subject") {
					t.Fatalf("reword %+v", out)
				}
			})
		}
	}
	for _, action := range []string{"reword", "squash", "drop"} {
		t.Run("rewrite/"+action, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			rootOID := readGit(t, root, "rev-parse", "HEAD")
			if action == "squash" {
				out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 1, "git.history", historyParams(t, base, action, rootOID))
				assertGitConflict(t, out.Status, out.Started, out.Logs)
				if !strings.Contains(out.Error.Message, "this is the first commit; there is no earlier commit to squash into") {
					t.Fatal(out)
				}
			}
			oid := gitCommitFile(t, root, "second", "second")
			gitCommitFile(t, root, "third", "third")
			if out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 2, "git.history", historyParams(t, base, action, oid)); out.Status != rpc.GitFetchSucceeded {
				t.Fatal(out)
			}
			if (action == "drop" || action == "squash") && readGit(t, root, "rev-list", "--count", "HEAD") != "2" {
				t.Fatal("commit count wrong")
			}
			if action == "drop" {
				if _, err := os.Stat(filepath.Join(root, "second")); !os.IsNotExist(err) {
					t.Fatal("dropped change remains")
				}
			}
			current := readGit(t, root, "rev-parse", "HEAD")
			readGit(t, root, "switch", "-c", "side")
			gitCommitFile(t, root, "side", "side")
			readGit(t, root, "switch", "main")
			readGit(t, root, "merge", "--no-ff", "--no-edit", "side")
			out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 3, "git.history", historyParams(t, base, action, current))
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			readGit(t, root, "switch", "-c", "unrelated", rootOID)
			outside := gitCommitFile(t, root, "outside", "outside")
			readGit(t, root, "switch", "main")
			out = gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 4, "git.history", historyParams(t, base, action, outside))
			assertGitConflict(t, out.Status, out.Started, out.Logs)
		})
	}
	for _, action := range []string{"reset", "reword", "squash", "drop"} {
		t.Run("remote-confirm/"+action, func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			oid := gitCommitFile(t, root, "second", "second")
			readGit(t, root, "update-ref", "refs/remotes/origin/main", oid)
			readGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			p := historyParams(t, base, action, oid)
			p.Remotes = []string{"origin/main"}
			out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 1, "git.history", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			p.Confirmed = true
			readGit(t, root, "update-ref", "refs/remotes/origin/other", oid)
			out = gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 2, "git.history", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			p.Remotes = append(p.Remotes, "origin/other")
			if out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 3, "git.history", p); out.Status != rpc.GitFetchSucceeded {
				t.Fatal(out)
			}
		})
	}
	t.Run("autostash-amend-read-and-validation", func(t *testing.T) {
		t.Parallel()
		// autostash 冲突保留为成功结果。
		_, s1, o1, b1 := gitWriteFixture(t, true)
		oid1 := gitCommitFile(t, b1.Expected.Root, "a.txt", "second\n")
		gitCommitFile(t, b1.Expected.Root, "third", "third")
		gitWriteFile(t, b1.Expected.Root, "a.txt", "local\n")
		if out := gitWriteRPC[rpc.GitHistoryResult](t, s1, o1, 1, "git.history", historyParams(t, b1, "drop", oid1)); out.Status != rpc.GitFetchSucceeded || out.Autostash == nil || !out.Autostash.Conflicts || out.Autostash.Stash != readGit(t, b1.Expected.Root, "rev-parse", "stash@{0}") {
			t.Fatal("autostash treated as failure", out)
		}
		// amend 保留暂存区。
		_, s2, o2, b2 := gitWriteFixture(t, true)
		p2 := historyParams(t, b2, "reword", readGit(t, b2.Expected.Root, "rev-parse", "HEAD"))
		gitWriteFile(t, b2.Expected.Root, "staged", "staged")
		readGit(t, b2.Expected.Root, "add", "staged")
		if out := gitWriteRPC[rpc.GitHistoryResult](t, s2, o2, 1, "git.history", p2); out.Status != rpc.GitFetchSucceeded || readGit(t, b2.Expected.Root, "diff", "--cached", "--name-only") != "staged" || readGit(t, b2.Expected.Root, "ls-tree", "--name-only", "HEAD", "staged") != "" {
			t.Fatal("amend consumed staged content", out)
		}
		// remotesContaining、fullMessage 与参数校验。
		_, s3, o3, b3 := gitWriteFixture(t, true)
		root := b3.Expected.Root
		oid := gitCommitFile(t, root, "second", "subject\n\nbody")
		readGit(t, root, "update-ref", "refs/remotes/origin/main", oid)
		readGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		viewer := o3
		viewer.ClientID = "viewer"
		var remotes rpc.GitRemotesContainingResult
		if err := mediaTestCall(t.Context(), s3, viewer, "git.remotesContaining", rpc.GitRemotesContainingParams{Path: root, Expected: b3.Expected, OID: oid}, &remotes); err != nil || !slices.Equal(remotes.Remotes, []string{"origin/main"}) {
			t.Fatal(remotes, err)
		}
		gitCommitFile(t, root, "third", "third")
		var detail rpc.GitCommitFilesResult
		if err := mediaTestCall(t.Context(), s3, viewer, "git.commitFiles", rpc.GitCommitFilesParams{Path: root, Expected: b3.Expected, Hash: oid, FullMessage: true}, &detail); err != nil || detail.FullMessage != "subject\n\nbody" {
			t.Fatal("non-HEAD body", detail, err)
		}
		var muts []func(*rpc.GitHistoryParams)
		for _, val := range []string{"", " \n", "nul\x00message", strings.Repeat("x", rpc.GitCommitMessageLimit+1)} {
			muts = append(muts, func(q *rpc.GitHistoryParams) { q.Message, q.MessageHash = val, rpc.GitCommitHash([]byte(val)) })
		}
		assertGitBadParams(t, s3, o3, "git.history", historyParams(t, b3, "reword", oid), muts...)
	})
	t.Run("lock-recheck", func(t *testing.T) {
		t.Parallel()
		d, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		p := historyParams(t, base, "reset", readGit(t, root, "rev-parse", "HEAD"))
		release, err := d.lockFetchTarget(t.Context(), base)
		gitMust(t, err)
		defer release()
		out := runGitQueuedWrite[rpc.GitHistoryResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.history", p), release, false, func() {
			gitCommitFile(t, root, "later", "later")
		})
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
}

func TestDesktopGitHistoryCancelAndOIDChanged(t *testing.T) {
	t.Run("cancel-rebase", func(t *testing.T) {
		d, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		oid := gitCommitFile(t, root, "second", "second")
		gitCommitFile(t, root, "third", "third")
		ready := filepath.Join(t.TempDir(), "ready")
		gitMust(t, os.WriteFile(filepath.Join(base.Expected.GitDir, "hooks", "commit-msg"), []byte("#!/bin/sh\ntouch '"+ready+"'\nsleep 60\n"), 0700))
		out := runGitCancelWhenReady[rpc.GitHistoryResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.history", historyParams(t, base, "reword", oid)), ready)
		if st, _ := gitx.ReadStatus(t.Context(), root); out.Status != rpc.GitFetchCanceled || !out.Started || st.Operation != "rebase" {
			t.Fatal(out, st)
		}
		for _, run := range out.Logs {
			if slices.Contains(run.Args, "--abort") || slices.Contains(run.Args, "reset") {
				t.Fatal("cancel rolled back", out)
			}
		}
	})
	t.Run("resolved-oid-changed", func(t *testing.T) {
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		oid := readGit(t, root, "rev-parse", "HEAD")
		later := gitCommitFile(t, root, "later", "later")
		t.Setenv("HISTORY_OLD", oid)
		t.Setenv("HISTORY_NEW", later)
		gitReadWrapper(t, `case " $* " in *" rev-parse --verify --end-of-options $HISTORY_OLD^{commit} "*) printf '%s\n' "$HISTORY_NEW"; exit 0;; esac`)
		out := gitWriteRPC[rpc.GitHistoryResult](t, socket, owner, 1, "git.history", historyParams(t, base, "reset", oid))
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
}
