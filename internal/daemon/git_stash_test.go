package daemon

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func stashParams(t *testing.T, base rpc.GitFetchParams, action, oid string) rpc.GitStashParams {
	t.Helper()
	p := rpc.GitStashParams{GitFetchParams: base, Action: action, OID: oid}
	if action != rpc.GitStashDrop {
		st, err := gitx.ReadStatus(t.Context(), base.Expected.Root)
		gitMust(t, err)
		p.Head, p.IndexID = st.Commit, st.IndexID
		if action == rpc.GitStashPush {
			p.Entries, p.MessageHash = st.Entries, rpc.GitCommitHash(nil)
		}
	}
	return p
}

func stashSeed(t *testing.T, root, path, value string) string {
	t.Helper()
	gitWriteFile(t, root, path, value)
	readGit(t, root, "add", "--", path)
	readGit(t, root, "stash", "push", "--include-untracked", "-m", value)
	return readGit(t, root, "rev-parse", "stash@{0}")
}

func TestDesktopGitStashOIDMoves(t *testing.T) {
	for _, action := range []string{rpc.GitStashApply, rpc.GitStashPop, rpc.GitStashDrop} {
		for _, mode := range []string{"moved", "missing", "duplicate", "rev-changed"} {
			t.Run(action+"/"+mode, func(t *testing.T) {
				if mode != "rev-changed" {
					t.Parallel()
				}
				_, socket, owner, base := gitWriteFixture(t, true)
				root := base.Expected.Root
				oid := stashSeed(t, root, "a.txt", "original\n")
				p := stashParams(t, base, action, oid)
				newOID := stashSeed(t, root, "new", "new stash\n")
				switch mode {
				case "missing":
					readGit(t, root, "stash", "drop", "stash@{1}")
				case "duplicate":
					readGit(t, root, "stash", "store", "-m", "duplicate", oid)
				case "rev-changed":
					gitReadWrapper(t, `case " $* " in *' rev-parse --verify --end-of-options stash@{'*) printf '%s\n' 1111111111111111111111111111111111111111; exit 0;; esac`)
				}
				out := gitWriteRPC[rpc.GitStashResult](t, socket, owner, 1, "git.stash", p)
				if mode != "moved" {
					assertGitConflict(t, out.Status, out.Started, out.Logs)
					if list, err := gitx.Stashes(t.Context(), root); err != nil || !slices.ContainsFunc(list, func(s gitx.Stash) bool { return s.Hash == newOID }) {
						t.Fatal("new stash removed", list, err)
					}
					return
				}
				want := []string{"stash", action}
				if action != rpc.GitStashDrop {
					want = append(want, "--index")
				}
				want = append(want, "stash@{1}")
				if out.Status != rpc.GitFetchSucceeded || !out.Started || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, want) || readGit(t, root, "rev-parse", "stash@{0}") != newOID {
					t.Fatal(out)
				}
				if list, err := gitx.Stashes(t.Context(), root); err != nil || slices.ContainsFunc(list, func(s gitx.Stash) bool { return s.Hash == oid }) != (action == rpc.GitStashApply) || (action != rpc.GitStashDrop && readGit(t, root, "show", ":a.txt") != "original") {
					t.Fatal(list, err)
				}
			})
		}
	}
}

func TestDesktopGitStashPushPreconditionsAndValidation(t *testing.T) {
	for i, message := range []string{"", "--all\n--keep-index", "password=private-value https://person:secret@example.invalid/repo"} {
		t.Run("push/"+[]string{"empty", "flags", "credentials"}[i], func(t *testing.T) {
			t.Parallel()
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			stashSeed(t, root, "old", "old")
			gitWriteFile(t, root, "a.txt", "staged\n")
			readGit(t, root, "add", "a.txt")
			gitWriteFile(t, root, "a.txt", "working\n")
			gitWriteFile(t, root, "new", "untracked")
			p := stashParams(t, base, rpc.GitStashPush, "")
			p.Message, p.MessageHash = message, rpc.GitCommitHash([]byte(message))
			req := gitDesktopCall(owner, 1, "git.stash", p)
			out := gitWriteRPC[rpc.GitStashResult](t, socket, owner, 1, "git.stash", p)
			want := []string{"stash", "push", "--include-untracked"}
			if message != "" {
				want = append(want, "-m", "[message omitted]")
			}
			if out.Status != rpc.GitFetchSucceeded || !out.Started || out.OID != readGit(t, root, "rev-parse", "stash@{0}") || out.Target.Message != "" || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, want) || readGit(t, root, "status", "--porcelain") != "" || readGit(t, root, "show", out.OID+":a.txt") != "working" || readGit(t, root, "show", out.OID+"^2:a.txt") != "staged" || readGit(t, root, "show", out.OID+"^3:new") != "untracked" {
				t.Fatal(out)
			}
			if cached := desktopStatusRPC(t, socket, rpc.DesktopOperationRef{Desktop: owner, Sequence: 1}); strings.Contains(string(cached.Result), "private-value") || strings.Contains(string(cached.Result), "person:secret") {
				t.Fatal("message credentials retained")
			}
			assertGitCached(t, socket, owner, 1, out, &req)
		})
	}
	for _, mode := range []string{"head", "index", "entry", "order", "xy", "orig", "untracked", "conflict", "submodule", "workspace", "identity"} {
		t.Run("precondition/"+mode, func(t *testing.T) {
			t.Parallel()
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			gitWriteFile(t, root, "a.txt", "clicked\n")
			gitWriteFile(t, root, "new", "clicked\n")
			p := stashParams(t, base, rpc.GitStashPush, "")
			switch mode {
			case "head":
				readGit(t, root, "commit", "--allow-empty", "-qm", "new")
			case "index":
				readGit(t, root, "add", "a.txt")
			case "entry":
				gitWriteFile(t, root, "later", "later")
			case "order":
				slices.Reverse(p.Entries)
			case "xy":
				p.Entries[0].X = 'M'
			case "orig":
				p.Entries[0].Orig = "old"
			case "untracked":
				p.Entries[0].Untracked = !p.Entries[0].Untracked
			case "conflict":
				p.Entries[0].Conflict = true
			case "submodule":
				p.Entries[0].Submodule = true
			case "workspace":
				gitMust(t, d.store.SetWorkspacePath(base.WorkspaceID, t.TempDir(), ""))
			case "identity":
				p.Expected.RootInode++
			}
			out := gitWriteRPC[rpc.GitStashResult](t, socket, owner, 1, "git.stash", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			if readGit(t, root, "stash", "list") != "" {
				t.Fatal("stash created")
			}
		})
	}
	for _, action := range []string{rpc.GitStashApply, rpc.GitStashPop, rpc.GitStashDrop} {
		for _, mode := range []string{"head", "index"} {
			t.Run("action/"+action+"/"+mode, func(t *testing.T) {
				t.Parallel()
				_, socket, owner, base := gitWriteFixture(t, true)
				oid := stashSeed(t, base.Expected.Root, "a.txt", "saved")
				p := stashParams(t, base, action, oid)
				if mode == "head" {
					readGit(t, base.Expected.Root, "commit", "--allow-empty", "-qm", "new")
				} else {
					gitWriteFile(t, base.Expected.Root, "other", "new")
					readGit(t, base.Expected.Root, "add", "other")
				}
				out := gitWriteRPC[rpc.GitStashResult](t, socket, owner, 1, "git.stash", p)
				if action == rpc.GitStashDrop {
					if out.Status != rpc.GitFetchSucceeded || !out.Started {
						t.Fatal(out)
					}
				} else {
					assertGitConflict(t, out.Status, out.Started, out.Logs)
				}
			})
		}
	}
	t.Run("pop-conflict", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		gitWriteFile(t, root, "a.txt", "stash content\n")
		readGit(t, root, "stash", "push", "--include-untracked")
		oid := readGit(t, root, "rev-parse", "stash@{0}")
		gitWriteFile(t, root, "a.txt", "new committed content\n")
		readGit(t, root, "commit", "-am", "new")
		if out := gitWriteRPC[rpc.GitStashResult](t, socket, owner, 1, "git.stash", stashParams(t, base, rpc.GitStashPop, oid)); out.Status != rpc.GitFetchFailed || !out.Started || len(out.Logs) != 1 || readGit(t, root, "rev-parse", "stash@{0}") != oid || readGit(t, root, "status", "--porcelain") == "" {
			t.Fatal("pop conflict failed unexpectedly", out)
		}
	})
	t.Run("validation", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		gitWriteFile(t, base.Expected.Root, "new", "new")
		assertGitBadParams(t, socket, owner, "git.stash", stashParams(t, base, rpc.GitStashPush, ""),
			func(p *rpc.GitStashParams) {
				p.Message = strings.Repeat("x", rpc.GitStashMessageLimit+1)
				p.MessageHash = rpc.GitCommitHash([]byte(p.Message))
			},
			func(p *rpc.GitStashParams) {
				p.Message = "a\x00b"
				p.MessageHash = rpc.GitCommitHash([]byte(p.Message))
			},
			func(p *rpc.GitStashParams) { p.IndexID = "wrong" },
			func(p *rpc.GitStashParams) { p.Action = "clear" },
			func(p *rpc.GitStashParams) { *p = stashParams(t, base, rpc.GitStashDrop, "stash@{0}") },
		)
	})
	t.Run("shared-lock", func(t *testing.T) {
		t.Parallel()
		d, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		otherBase := gitAddWorktreeWorkspace(t, d, base, "stash-other", "other")
		oid := stashSeed(t, root, "a.txt", "original")
		release, err := d.lockFetchTarget(t.Context(), base)
		gitMust(t, err)
		defer release()
		var newOID string
		out := runGitQueuedWrite[rpc.GitStashResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.stash", stashParams(t, otherBase, rpc.GitStashDrop, oid)), release, true, func() {
			newOID = stashSeed(t, root, "new", "new")
		})
		if out.Status != rpc.GitFetchSucceeded || !out.Started || out.Logs[0].Args[2] != "stash@{1}" || readGit(t, root, "rev-parse", "stash@{0}") != newOID {
			t.Fatal(out)
		}
	})
}

func TestDesktopGitStashEmptyFailureAndCancel(t *testing.T) {
	t.Run("empty-failure", func(t *testing.T) {
		_, socket, owner, base := gitWriteFixture(t, true)
		gitReadWrapper(t, `case "$1:$2" in stash:push) echo failed >&2; exit 1;; esac`)
		if out := gitWriteRPC[rpc.GitStashResult](t, socket, owner, 1, "git.stash", stashParams(t, base, rpc.GitStashPush, "")); out.Status != rpc.GitFetchFailed || !out.Started {
			t.Fatal("empty failure became success", out)
		}
	})
	for _, cancelOp := range []bool{false, true} {
		t.Run(map[bool]string{false: "disconnect", true: "cancel"}[cancelOp], func(t *testing.T) {
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			oid := stashSeed(t, root, "a.txt", "original")
			started, gate := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "gate")
			t.Setenv("STASH_STARTED", started)
			t.Setenv("STASH_GATE", gate)
			gitReadWrapper(t, `case "$1:$2" in stash:pop) touch "$STASH_STARTED"; while test ! -f "$STASH_GATE"; do sleep 0.01; done;; esac`)
			out := runGitDisconnectTakeover[rpc.GitStashResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.stash", stashParams(t, base, rpc.GitStashPop, oid)), started, gate, cancelOp)
			if !out.Started || (cancelOp && (out.Status != rpc.GitFetchCanceled || readGit(t, root, "rev-parse", "stash@{0}") != oid)) || (!cancelOp && (out.Status != rpc.GitFetchSucceeded || readGit(t, root, "stash", "list") != "")) {
				t.Fatal(out)
			}
		})
	}
}
