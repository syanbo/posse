package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/writecoord"
)

func TestDesktopGitBranchCommands(t *testing.T) {
	for _, mode := range []string{"local", "remote-local", "track", "noop", "revision", "create", "create-switch", "detached-create", "rename", "rename-current", "delete-remote", "delete-plus"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			_, w, socket, owner, base, _ := gitRemoteFixture(t)
			oid := readGit(t, w.Path, "rev-parse", "HEAD")
			readGit(t, w.Path, "branch", "topic")
			readGit(t, w.Path, "update-ref", "refs/remotes/origin/topic", oid)
			p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "topic", BranchOID: oid}
			want := []string{"switch", "topic"}
			switch mode {
			case "remote-local":
				p.Remote, p.Branch, p.LocalOID = true, "origin/topic", oid
			case "track":
				readGit(t, w.Path, "branch", "-d", "topic")
				p.Remote, p.Branch, want = true, "origin/topic", []string{"switch", "--track", "origin/topic"}
			case "noop":
				p.Branch, want = "main", nil
			case "revision":
				readGit(t, w.Path, "tag", "release")
				p, want = rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchRevision, Revision: "release", RevisionOID: oid}, []string{"switch", "--detach", oid}
			case "create", "create-switch", "detached-create":
				if mode == "detached-create" {
					readGit(t, w.Path, "switch", "--detach", oid)
				}
				p = rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCreate, Branch: "new", FromOID: oid, Checkout: mode == "create-switch"}
				want = []string{"branch", "new", oid}
				if p.Checkout {
					want = []string{"switch", "-c", "new", oid}
				}
			case "rename", "rename-current":
				old := "topic"
				if mode == "rename-current" {
					old = "main"
				}
				p, want = rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchRename, Branch: old, NewBranch: "renamed", BranchOID: oid}, []string{"branch", "-m", old, "renamed"}
			case "delete-remote", "delete-plus":
				name := "topic"
				if mode == "delete-plus" {
					name = "+main"
					readGit(t, w.Path, "branch", name)
				}
				readGit(t, w.Path, "push", "origin", "refs/heads/"+name+":refs/heads/"+name)
				p.Action, p.Remote, p.Branch = rpc.GitBranchDelete, true, "origin/"+name
				want = []string{"push", "--force-with-lease=refs/heads/" + name + ":" + oid, "origin", "--delete", name}
			}
			out := gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 1, "git.branch", p)
			if out.Status != rpc.GitFetchSucceeded || out.OID != oid || out.Unmerged || out.Error != nil {
				t.Fatalf("branch %+v", out)
			}
			if want == nil && (out.Started || len(out.Logs) != 0) || want != nil && (!out.Started || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, want)) {
				t.Fatalf("command %+v want %q", out, want)
			}
			if p.Action == rpc.GitBranchDelete {
				if refs := readGit(t, readGit(t, w.Path, "remote", "get-url", "origin"), "for-each-ref", "--format=%(refname)", "refs/heads/"+gitx.LocalOf(p.Branch)); refs != "" {
					t.Fatal("remote branch retained", refs)
				}
			}
			assertGitCached(t, socket, owner, 1, out, nil)
		})
	}
}

func TestDesktopGitBranchChanged(t *testing.T) {
	badOID := strings.Repeat("a", 40)
	cases := map[string]func(*testing.T, string, string, *rpc.GitBranchParams){
		"oid": func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) { p.BranchOID = badOID },
		"local-oid": func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) {
			p.Remote, p.Branch, p.LocalOID = true, "origin/topic", badOID
		},
		"local-deleted": func(t *testing.T, root, oid string, p *rpc.GitBranchParams) {
			p.Remote, p.Branch, p.LocalOID = true, "origin/topic", oid
			readGit(t, root, "branch", "-d", "topic")
		},
		"local-created": func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) { p.Remote, p.Branch = true, "origin/topic" },
		"tracking-oid": func(_ *testing.T, _, oid string, p *rpc.GitBranchParams) {
			p.Remote, p.Branch, p.LocalOID, p.BranchOID = true, "origin/topic", oid, badOID
		},
		"worktree": func(t *testing.T, root, _ string, _ *rpc.GitBranchParams) {
			readGit(t, root, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "topic")
		},
		"delete-worktree": func(t *testing.T, root, _ string, p *rpc.GitBranchParams) {
			readGit(t, root, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "topic")
			p.Action = rpc.GitBranchDelete
		},
		"rename-worktree": func(t *testing.T, root, _ string, p *rpc.GitBranchParams) {
			readGit(t, root, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "topic")
			p.Action, p.NewBranch = rpc.GitBranchRename, "renamed"
		},
		"rename-exists": func(_ *testing.T, _, oid string, p *rpc.GitBranchParams) {
			*p = rpc.GitBranchParams{GitFetchParams: p.GitFetchParams, Action: rpc.GitBranchRename, Branch: "topic", NewBranch: "main", BranchOID: oid}
		},
		"current-other-worktree": func(t *testing.T, root, _ string, p *rpc.GitBranchParams) {
			readGit(t, root, "worktree", "add", "--force", "-q", filepath.Join(t.TempDir(), "wt"), "main")
			p.Branch = "main"
		},
		"delete-current": func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) {
			p.Action, p.Branch = rpc.GitBranchDelete, "main"
		},
		"revision": func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) {
			*p = rpc.GitBranchParams{GitFetchParams: p.GitFetchParams, Action: rpc.GitBranchRevision, Revision: "main", RevisionOID: badOID}
		},
		"from": func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) {
			*p = rpc.GitBranchParams{GitFetchParams: p.GitFetchParams, Action: rpc.GitBranchCreate, Branch: "new", FromOID: badOID}
		},
		"exists": func(_ *testing.T, _, oid string, p *rpc.GitBranchParams) {
			*p = rpc.GitBranchParams{GitFetchParams: p.GitFetchParams, Action: rpc.GitBranchCreate, Branch: "topic", FromOID: oid}
		},
		"workspace":     func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) { p.WorkspacePath += "-changed" },
		"identity":      func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) { p.Expected.CommonInode++ },
		"invalid":       func(_ *testing.T, _, _ string, p *rpc.GitBranchParams) { p.Branch = "-forced" },
		"unknown-field": func(_ *testing.T, _, _ string, _ *rpc.GitBranchParams) {},
	}
	for mode, mutate := range cases {
		t.Run(mode, func(t *testing.T) {
			_, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			oid := readGit(t, root, "rev-parse", "HEAD")
			readGit(t, root, "branch", "topic")
			readGit(t, root, "update-ref", "refs/remotes/origin/topic", oid)
			p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "topic", BranchOID: oid}
			mutate(t, root, oid, &p)
			marker := filepath.Join(t.TempDir(), "write")
			t.Setenv("BRANCH_WRITE", marker)
			gitReadWrapper(t, `case " $* " in *" switch "*|*" branch "*|*" push "*) /usr/bin/touch "$BRANCH_WRITE"; exit 91;; esac`)
			req := gitDesktopCall(owner, 1, "git.branch", p)
			if mode == "unknown-field" {
				req.Params = append(req.Params[:len(req.Params)-1], []byte(`,"argv":["--force"]}`)...)
			}
			var out rpc.GitBranchResult
			gitMust(t, rpc.Call(t.Context(), socket, "desktop.call", req, &out))
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("write command executed")
			}
		})
	}
}

func TestDesktopGitBranchDeleteRestoreLeaseAndQueued(t *testing.T) {
	t.Run("delete-and-restore", func(t *testing.T) {
		t.Parallel()
		_, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		readGit(t, root, "switch", "-qc", "topic")
		readGit(t, root, "commit", "--allow-empty", "-qm", "unmerged")
		oid := readGit(t, root, "rev-parse", "HEAD")
		readGit(t, root, "switch", "main")
		p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchDelete, Branch: "topic", BranchOID: oid}
		if out := gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 1, "git.branch", p); out.Status != rpc.GitFetchSucceeded || !out.Unmerged || out.Started || out.Error != nil || out.OID != "" || readGit(t, root, "rev-parse", "topic") != oid || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"branch", "-d", "topic"}) {
			t.Fatalf("unmerged %+v", out)
		}
		p.Force = true
		out := gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 2, "git.branch", p)
		if out.Status != rpc.GitFetchSucceeded || !out.Started || out.Unmerged || out.OID != oid || !slices.Equal(out.Logs[0].Args, []string{"branch", "-D", "topic"}) || readGit(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/topic") != "" {
			t.Fatalf("forced %+v", out)
		}
		restore := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCreate, Branch: "topic", FromOID: out.OID}
		if out = gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 3, "git.branch", restore); out.Status != rpc.GitFetchSucceeded || readGit(t, root, "rev-parse", "topic") != oid || readGit(t, root, "branch", "--show-current") != "main" {
			t.Fatalf("restore %+v", out)
		}
		out = gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 4, "git.branch", restore)
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
	t.Run("remote-lease", func(t *testing.T) {
		t.Parallel()
		_, w, socket, owner, base, latest := gitRemoteFixture(t)
		before := readGit(t, w.Path, "rev-parse", "refs/remotes/origin/main")
		p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchDelete, Remote: true, Branch: "origin/main", BranchOID: before}
		if out := gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 1, "git.branch", p); out.Status != rpc.GitFetchFailed || !out.Started || readGit(t, readGit(t, w.Path, "remote", "get-url", "origin"), "rev-parse", "refs/heads/main") != latest || readGit(t, w.Path, "rev-parse", "refs/remotes/origin/main") != before {
			t.Fatalf("lease %+v", out)
		}
		p.BranchOID = latest
		out := gitWriteRPC[rpc.GitBranchResult](t, socket, owner, 2, "git.branch", p)
		assertGitConflict(t, out.Status, out.Started, out.Logs)
	})
	for _, mode := range []string{"oid", "identity", "local-missing", "local-appeared"} {
		t.Run("queued-"+mode, func(t *testing.T) {
			t.Parallel()
			d, socket, owner, base := gitWriteFixture(t, true)
			root := base.Expected.Root
			readGit(t, root, "branch", "topic")
			oid := readGit(t, root, "rev-parse", "HEAD")
			readGit(t, root, "update-ref", "refs/remotes/origin/topic", oid)
			p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "topic", BranchOID: oid}
			if strings.HasPrefix(mode, "local-") {
				p.Remote, p.Branch, p.LocalOID = true, "origin/topic", oid
				if mode == "local-appeared" {
					p.LocalOID = ""
					readGit(t, root, "branch", "-d", "topic")
				}
			}
			release, err := d.writes.Acquire(t.Context(), writecoord.Scope{Paths: []string{base.Expected.Root}})
			gitMust(t, err)
			defer release()
			out := runGitQueuedWrite[rpc.GitBranchResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.branch", p), release, false, func() {
				switch mode {
				case "oid":
					readGit(t, root, "commit", "--allow-empty", "-qm", "moved")
					readGit(t, root, "branch", "-f", "topic", "HEAD")
				case "identity":
					gitMust(t, d.store.SetWorkspacePath(base.WorkspaceID, filepath.Join(t.TempDir(), "moved"), ""))
				case "local-missing":
					readGit(t, root, "branch", "-d", "topic")
				case "local-appeared":
					readGit(t, root, "branch", "topic")
				}
			})
			assertGitConflict(t, out.Status, out.Started, out.Logs)
		})
	}
}

func TestDesktopGitBranchCoordinationAndCancel(t *testing.T) {
	t.Run("save-coordination", func(t *testing.T) {
		d, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		readGit(t, root, "branch", "topic")
		p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "topic", BranchOID: readGit(t, root, "rev-parse", "HEAD")}
		path := filepath.Join(root, "a.txt")
		release, err := d.writes.Acquire(t.Context(), writecoord.Scope{Paths: []string{path}})
		gitMust(t, err)
		defer release()
		if out := runGitQueuedWrite[rpc.GitBranchResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.branch", p), release, true, func() {
			if readGit(t, root, "branch", "--show-current") != "main" {
				t.Fatal("checkout ran before save release")
			}
		}); out.Status != rpc.GitFetchSucceeded {
			t.Fatalf("branch %+v", out)
		}
		// checkout 执行后仍持有同一锁，保存不能越过它写入。
		started, gate := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "gate")
		t.Setenv("BRANCH_STARTED", started)
		t.Setenv("BRANCH_GATE", gate)
		gitReadWrapper(t, `case " $* " in *" switch "*) /usr/bin/git "$@" || exit $?; /usr/bin/touch "$BRANCH_STARTED"; while test ! -f "$BRANCH_GATE"; do /bin/sleep 0.01; done; exit 0;; esac`)
		t.Cleanup(func() { os.WriteFile(gate, nil, 0600) })
		p.Branch = "main"
		done := make(chan error, 1)
		var out rpc.GitBranchResult
		go func() {
			done <- rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(owner, 2, "git.branch", p), &out)
		}()
		waitFor(t, "checkout holding lock", func() bool { _, err := os.Stat(started); return err == nil })
		version, err := files.ReadVersion(t.Context(), path)
		gitMust(t, err)
		saved := make(chan error, 1)
		save := saveCall(owner, 3, saveParams(path, version, []byte("saved after checkout\n")))
		go func() { saved <- rpc.Call(t.Context(), socket, "desktop.call", save, nil) }()
		waitFor(t, "save queued", func() bool { return desktopOperationGet(t, d, save).State == "running" })
		select {
		case err := <-saved:
			t.Fatal("checkout lock did not block save", err)
		case <-time.After(100 * time.Millisecond):
		}
		if gitReadFile(t, root, "a.txt") == "saved after checkout\n" {
			t.Fatal("save crossed checkout")
		}
		os.WriteFile(gate, nil, 0600)
		gitMust(t, <-done)
		gitMust(t, <-saved)
		if gitReadFile(t, root, "a.txt") != "saved after checkout\n" {
			t.Fatal("save did not finish")
		}
	})
	t.Run("disconnect-and-cancel", func(t *testing.T) {
		d, socket, owner, base := gitWriteFixture(t, true)
		root := base.Expected.Root
		readGit(t, root, "branch", "topic")
		p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "topic", BranchOID: readGit(t, root, "rev-parse", "HEAD")}
		started := filepath.Join(t.TempDir(), "started")
		t.Setenv("BRANCH_STARTED", started)
		gitReadWrapper(t, `case " $* " in *" switch "*) /usr/bin/git "$@" || exit $?; /usr/bin/touch "$BRANCH_STARTED"; exec /bin/sleep 30;; esac`)
		out := runGitDisconnectTakeover[rpc.GitBranchResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.branch", p), started, "", true)
		if out.Status != rpc.GitFetchCanceled || !out.Started || readGit(t, root, "branch", "--show-current") != "topic" {
			t.Fatalf("cancel rolled back %+v", out)
		}
		desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.operation.cancel", rpc.DesktopOperationCancel{Desktop: owner, Operation: rpc.DesktopOperationRef{Desktop: owner, Sequence: 1}}, nil), rpc.CodeReadOnly)
	})
}
