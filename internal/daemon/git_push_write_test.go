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
	"posse/internal/store"
	"posse/internal/writecoord"
)

func pushWriteFixture(t *testing.T) (*Daemon, store.Workspace, string, rpc.DesktopIdentity, rpc.GitPushParams, string) {
	t.Helper()
	d, w, socket, owner, target, _ := gitRemoteFixture(t)
	readGit(t, w.Path, "fetch", "-q")
	readGit(t, w.Path, "reset", "--hard", "-q", "origin/main")
	before := readGit(t, w.Path, "rev-parse", "HEAD")
	readGit(t, w.Path, "commit", "--allow-empty", "-qm", "local change")
	return d, w, socket, owner, pushWritePreviewParams(t, target), before
}

func pushWritePreviewParams(t *testing.T, target rpc.GitFetchParams) rpc.GitPushParams {
	t.Helper()
	preview, err := gitx.ReadPushPreviewChecked(gitx.WithReadLimit(t.Context(), rpc.GitReadLimit), target.Expected.Root, "main", 500)
	gitMust(t, err)
	return rpc.GitPushParams{GitFetchParams: target, Branch: preview.Plan.Branch, Remote: preview.Plan.Remote, RemoteBranch: preview.Plan.RemoteBranch, Baseline: preview.Baseline, BranchOID: preview.BranchOID, TrackingRef: preview.TrackingRef, TrackingOID: preview.TrackingOID, TrackingMissing: preview.TrackingMissing}
}

func pushRemoteOID(t *testing.T, root string) string {
	t.Helper()
	return readGit(t, readGit(t, root, "remote", "get-url", "origin"), "rev-parse", "refs/heads/main")
}

func TestDesktopGitPushWrite(t *testing.T) {
	_, w, socket, owner, p, _ := pushWriteFixture(t)
	readGit(t, w.Path, "tag", "-a", "release", "-m", "release")
	p = pushWritePreviewParams(t, p.GitFetchParams)
	p.Tags = true
	req := gitDesktopCall(owner, 1, "git.push", p)
	out := gitWriteRPC[rpc.GitPushResult](t, socket, owner, 1, "git.push", p)
	if out.Status != rpc.GitFetchSucceeded || !out.Started || out.Error != nil || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"push", "--set-upstream", "--follow-tags", "origin", "refs/heads/main:refs/heads/main"}) || pushRemoteOID(t, w.Path) != p.BranchOID {
		t.Fatalf("push %+v", out)
	}
	readGit(t, readGit(t, w.Path, "remote", "get-url", "origin"), "rev-parse", "refs/tags/release")
	assertGitCached(t, socket, owner, 1, out, &req)
}

func TestDesktopGitPushWriteChanged(t *testing.T) {
	cases := map[string]func(*testing.T, *Daemon, store.Workspace, *rpc.GitPushParams, string){
		"branch": func(t *testing.T, _ *Daemon, w store.Workspace, _ *rpc.GitPushParams, _ string) {
			readGit(t, w.Path, "commit", "--allow-empty", "-qm", "changed")
		},
		"tracking": func(t *testing.T, _ *Daemon, w store.Workspace, p *rpc.GitPushParams, _ string) {
			readGit(t, w.Path, "update-ref", p.TrackingRef, p.BranchOID)
		},
		"missing": func(t *testing.T, _ *Daemon, w store.Workspace, p *rpc.GitPushParams, _ string) {
			readGit(t, w.Path, "update-ref", "-d", p.TrackingRef)
		},
		"remote": func(t *testing.T, _ *Daemon, w store.Workspace, _ *rpc.GitPushParams, _ string) {
			readGit(t, w.Path, "remote", "add", "fork", t.TempDir())
			readGit(t, w.Path, "config", "remote.pushDefault", "fork")
		},
		"remote-branch": func(t *testing.T, _ *Daemon, w store.Workspace, _ *rpc.GitPushParams, _ string) {
			readGit(t, w.Path, "config", "branch.main.remote", "origin")
			readGit(t, w.Path, "config", "branch.main.merge", "refs/heads/other")
		},
		"baseline": func(_ *testing.T, _ *Daemon, _ store.Workspace, p *rpc.GitPushParams, _ string) {
			p.Baseline = strings.Repeat("a", 64)
		},
		"oid": func(_ *testing.T, _ *Daemon, _ store.Workspace, p *rpc.GitPushParams, before string) {
			p.BranchOID = before
		},
		"tracking-ref": func(_ *testing.T, _ *Daemon, _ store.Workspace, p *rpc.GitPushParams, _ string) {
			p.RemoteBranch, p.TrackingRef = "other", "refs/remotes/origin/other"
		},
		"tracking-oid": func(_ *testing.T, _ *Daemon, _ store.Workspace, p *rpc.GitPushParams, _ string) {
			p.TrackingOID = p.BranchOID
		},
		"tracking-missing": func(_ *testing.T, _ *Daemon, _ store.Workspace, p *rpc.GitPushParams, _ string) {
			p.TrackingMissing, p.TrackingOID = true, ""
		},
		"workspace": func(t *testing.T, d *Daemon, w store.Workspace, _ *rpc.GitPushParams, _ string) {
			gitMust(t, d.store.SetWorkspacePath(w.ID, t.TempDir(), ""))
		},
		"identity": func(_ *testing.T, _ *Daemon, _ store.Workspace, p *rpc.GitPushParams, _ string) {
			p.Expected.RootInode++
		},
	}
	for mode, mutate := range cases {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			d, w, socket, owner, p, before := pushWriteFixture(t)
			mutate(t, d, w, &p, before)
			out := gitWriteRPC[rpc.GitPushResult](t, socket, owner, 1, "git.push", p)
			assertGitConflict(t, out.Status, out.Started, out.Logs)
			if pushRemoteOID(t, w.Path) != before {
				t.Fatal("stale preview pushed")
			}
		})
	}
}

func TestDesktopGitPushWriteScenarios(t *testing.T) {
	t.Run("queued-baseline", func(t *testing.T) {
		t.Parallel()
		d, w, socket, owner, p, before := pushWriteFixture(t)
		release, err := d.writes.Acquire(t.Context(), writecoord.Scope{Keys: []string{"git:" + resourceKey(p.Expected.CommonDir)}})
		gitMust(t, err)
		defer release()
		out := runGitQueuedWrite[rpc.GitPushResult](t, d, socket, owner, gitDesktopCall(owner, 1, "git.push", p), release, false, func() {
			readGit(t, w.Path, "commit", "--allow-empty", "-qm", "changed while queued")
		})
		assertGitConflict(t, out.Status, out.Started, out.Logs)
		if pushRemoteOID(t, w.Path) != before {
			t.Fatal("queued stale preview pushed")
		}
	})
	t.Run("force-includes", func(t *testing.T) {
		t.Parallel()
		_, w, socket, owner, p, _ := pushWriteFixture(t)
		other := filepath.Join(t.TempDir(), "other")
		readGit(t, w.Path, "clone", "-q", "-b", "main", readGit(t, w.Path, "remote", "get-url", "origin"), other)
		readGit(t, other, "commit", "--allow-empty", "-qm", "not integrated")
		readGit(t, other, "push", "-q", "origin", "main")
		remote := pushRemoteOID(t, w.Path)
		readGit(t, w.Path, "fetch", "-q")
		p = pushWritePreviewParams(t, p.GitFetchParams)
		p.Force = true
		out := gitWriteRPC[rpc.GitPushResult](t, socket, owner, 1, "git.push", p)
		if out.Status != rpc.GitFetchFailed || !out.Started || !out.Rejected || len(out.Logs) != 1 || !slices.Contains(out.Logs[0].Args, "--force-with-lease") || !slices.Contains(out.Logs[0].Args, "--force-if-includes") || slices.Contains(out.Logs[0].Args, "--force") || pushRemoteOID(t, w.Path) != remote {
			t.Fatalf("force %+v", out)
		}
	})
	t.Run("more-commits", func(t *testing.T) {
		t.Parallel()
		_, w, socket, owner, p, _ := pushWriteFixture(t)
		tree, tip := readGit(t, w.Path, "rev-parse", "HEAD^{tree}"), p.BranchOID
		for range 500 {
			tip = readGit(t, w.Path, "commit-tree", tree, "-p", tip, "-m", "pending")
		}
		readGit(t, w.Path, "update-ref", "refs/heads/main", tip)
		if preview, err := gitx.ReadPushPreviewChecked(gitx.WithReadLimit(t.Context(), rpc.GitReadLimit), w.Path, "main", 500); err != nil || !preview.More || len(preview.Plan.Commits) != 500 {
			t.Fatalf("preview %+v %v", preview, err)
		}
		if out := gitWriteRPC[rpc.GitPushResult](t, socket, owner, 1, "git.push", pushWritePreviewParams(t, p.GitFetchParams)); out.Status != rpc.GitFetchSucceeded || pushRemoteOID(t, w.Path) != tip {
			t.Fatalf("truncated list blocked push %+v", out)
		}
	})
	t.Run("partial-failure", func(t *testing.T) {
		t.Parallel()
		_, w, socket, owner, p, _ := pushWriteFixture(t)
		bare := readGit(t, w.Path, "remote", "get-url", "origin")
		gitMust(t, os.WriteFile(filepath.Join(bare, "hooks", "update"), []byte("#!/bin/sh\ncase \"$1\" in refs/tags/*) echo 'secret server message'; exit 1;; esac\n"), 0700))
		readGit(t, w.Path, "tag", "-a", "rejected-tag", "-m", "tag")
		p = pushWritePreviewParams(t, p.GitFetchParams)
		p.Tags = true
		out := gitWriteRPC[rpc.GitPushResult](t, socket, owner, 1, "git.push", p)
		if out.Status != rpc.GitFetchFailed || !out.Started || pushRemoteOID(t, w.Path) != p.BranchOID {
			t.Fatalf("partial %+v", out)
		}
		if raw, _ := json.Marshal(out); strings.Contains(string(raw), "secret server message") {
			t.Fatal("remote message leaked")
		}
	})
}
