package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/writecoord"
)

func TestDesktopGitFetch(t *testing.T) {
	_, w, socket, owner, p, latest := gitRemoteFixture(t)
	readGit(t, w.Path, "update-ref", "refs/remotes/origin/stale", "HEAD")
	req := gitDesktopCall(owner, 1, "git.fetch", p)
	out := gitWriteRPC[rpc.GitFetchResult](t, socket, owner, 1, "git.fetch", p)
	if out.Status != rpc.GitFetchSucceeded || !out.Started || out.Error != nil || len(out.Logs) != 1 || !slices.Equal(out.Logs[0].Args, []string{"fetch", "--all"}) || readGit(t, w.Path, "rev-parse", "refs/remotes/origin/main") != latest {
		t.Fatalf("fetch %+v", out)
	}
	readGit(t, w.Path, "rev-parse", "--verify", "refs/remotes/origin/stale")
	assertGitCached(t, socket, owner, 1, out, &req)
	req.Params = json.RawMessage(`{"workspaceID":"different"}`)
	desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", req, nil), rpc.CodeConflict)

	big := rpc.GitFetchResult{Target: p, Started: true, Logs: []gitx.Run{}}
	for i := range rpc.GitFetchLogLimit {
		big.Logs = append(big.Logs, gitx.Run{ID: int64(i + 1), Out: strings.Repeat("\x00", 32<<10), Err: strings.Repeat("\x00", 32<<10), Args: []string{"fetch", "--all"}, Dir: p.Expected.Root, Op: "fetch", OpID: 1, Start: time.Now(), Done: true})
	}
	res := finishFetch(big, nil)
	if raw, err := json.Marshal(res); err != nil || len(raw) > rpc.GitFetchResultLimit || !res.LogsTruncated || res.Status != rpc.GitFetchSucceeded {
		t.Fatalf("bounded %s %v", strconv.Itoa(len(raw)), err)
	}

	t.Run("partial-failure", func(t *testing.T) {
		_, w, socket, owner, p, latest := gitRemoteFixture(t)
		readGit(t, w.Path, "remote", "add", "broken", filepath.Join(t.TempDir(), "missing"))
		out := gitWriteRPC[rpc.GitFetchResult](t, socket, owner, 1, "git.fetch", p)
		if !out.Started || len(out.Logs) != 1 || out.Status != rpc.GitFetchFailed || out.Error == nil || out.Logs[0].Err == "" || readGit(t, w.Path, "rev-parse", "refs/remotes/origin/main") != latest {
			t.Fatalf("partial %+v", out)
		}
		if op := desktopStatusRPC(t, socket, rpc.DesktopOperationRef{Desktop: owner, Sequence: 1}); op.Error != nil || len(op.Result) > rpc.GitFetchResultLimit {
			t.Fatalf("result evicted %+v", op)
		}
	})
}

func TestDesktopGitFetchQueuedTargetChanged(t *testing.T) {
	for _, mode := range []string{"identity", "workspace", "project", "alias", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			d, w, socket, owner, p, _ := gitRemoteFixture(t)
			if mode == "alias" {
				alias := filepath.Join(t.TempDir(), "workspace")
				gitMust(t, os.Symlink(w.Path, alias))
				gitMust(t, d.store.SetWorkspacePath(w.ID, alias, ""))
				p.WorkspacePath = alias
			}
			counter := filepath.Join(t.TempDir(), "queries")
			t.Setenv("FETCH_QUERIES", counter)
			gitReadWrapper(t, `case " $* " in *" --git-common-dir "*) /usr/bin/git "$@" || exit $?; printf x >> "$FETCH_QUERIES"; exit 0;; esac`)
			_, err := d.fetchTargetSnapshot(t.Context(), p)
			gitMust(t, err)
			queries, err := os.ReadFile(counter)
			gitMust(t, err)
			gitMust(t, os.WriteFile(counter, nil, 0600))
			release, err := d.writes.Acquire(t.Context(), writecoord.Scope{Paths: []string{resourceKey(p.Expected.Root)}})
			gitMust(t, err)
			defer release()
			var out rpc.GitFetchResult
			done := make(chan error, 1)
			go func() {
				done <- rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(owner, 1, "git.fetch", p), &out)
			}()
			waitFor(t, "initial scope inspected", func() bool { b, _ := os.ReadFile(counter); return len(b) >= len(queries) })
			switch mode {
			case "identity":
				gitMust(t, os.Rename(filepath.Join(w.Path, ".git"), filepath.Join(w.Path, ".git-old")))
				readGit(t, w.Path, "init", "-q", "-b", "main")
			case "workspace":
				gitMust(t, d.store.SetWorkspacePath(w.ID, t.TempDir(), ""))
			case "project":
				project, err := d.store.FindProject(w.ProjectID)
				gitMust(t, err)
				project.SingleRepo = !project.SingleRepo
				gitMust(t, d.store.UpdateProject(project))
			case "alias":
				gitMust(t, os.Remove(p.WorkspacePath))
				gitMust(t, os.Symlink(t.TempDir(), p.WorkspacePath))
			case "cancel":
				desktopCancelRPC(t, socket, owner, rpc.DesktopOperationRef{Desktop: owner, Sequence: 1})
			}
			release()
			gitMust(t, <-done)
			want := rpc.GitFetchConflict
			if mode == "cancel" {
				want = rpc.GitFetchCanceled
			}
			if out.Status != want || out.Started || len(out.Logs) != 0 {
				t.Fatalf("queued target %+v", out)
			}
		})
	}
}

func TestFetchTargetDiscoveryAndCoordination(t *testing.T) {
	for _, mode := range []string{"parent", "multi", "alias"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			d, w := newTestDaemon(t)
			root, workspace := w.Path, w.Path
			switch mode {
			case "parent":
				workspace = filepath.Join(w.Path, "subdir")
				gitMust(t, os.Mkdir(workspace, 0700))
			case "multi":
				root = filepath.Join(w.Path, "repo")
			case "alias":
				root = filepath.Join(t.TempDir(), "repo")
				gitMust(t, os.Symlink(root, filepath.Join(w.Path, "alias")))
			}
			readGitRepo(t, root, true)
			gitMust(t, d.store.SetWorkspacePath(w.ID, workspace, ""))
			id := gitID(t, root)
			p := rpc.GitFetchParams{WorkspaceID: w.ID, WorkspacePath: workspace, Expected: id}
			release, err := d.lockFetchTarget(t.Context(), p)
			gitMust(t, err)
			defer release()
			for name, scope := range map[string]writecoord.Scope{
				"file":            {Paths: []string{resourceKey(filepath.Join(id.Root, "a.txt"))}},
				"common-dir":      {Keys: []string{"git:" + resourceKey(id.CommonDir)}},
				"project-removal": {Keys: []string{"project:" + w.ProjectID}},
			} {
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
				unblock, err := d.writes.Acquire(ctx, scope)
				cancel()
				if unblock != nil {
					unblock()
				}
				if err == nil {
					t.Fatalf("%s did not share coordination", name)
				}
			}
			release()
			raw, _ := json.Marshal(p)
			value, err := d.gitFetch(context.WithValue(t.Context(), desktopCallContext{}, desktopRequestContext{identity: desktopTakeTest(t, d, "owner")}), raw)
			gitMust(t, err)
			if out := value.(rpc.GitFetchResult); out.Status != rpc.GitFetchSucceeded {
				t.Fatalf("%s fetch %+v", mode, out)
			}
		})
	}
}
