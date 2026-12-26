package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/store"
)

func gitMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func readGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TRACE2_EVENT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, b, err)
	}
	return strings.TrimSpace(string(b))
}

func readGitRepo(t *testing.T, root string, commit bool) string {
	t.Helper()
	gitMust(t, os.MkdirAll(root, 0700))
	readGit(t, root, "init", "-q", "-b", "main")
	gitWriteFile(t, root, "a.txt", "base\n")
	readGit(t, root, "add", "a.txt")
	if commit {
		readGit(t, root, "commit", "-qm", "base")
	}
	return root
}

func gitWriteFile(t *testing.T, root, rel, data string) {
	t.Helper()
	p := filepath.Join(root, rel)
	gitMust(t, os.MkdirAll(filepath.Dir(p), 0700))
	gitMust(t, os.WriteFile(p, []byte(data), 0600))
}

func gitReadFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(root, rel))
	return string(b)
}

func gitCommitFile(t *testing.T, root, rel, val string) string {
	t.Helper()
	gitWriteFile(t, root, rel, val)
	readGit(t, root, "add", "--", rel)
	readGit(t, root, "commit", "-qm", val)
	return readGit(t, root, "rev-parse", "HEAD")
}

func gitMakeConflict(t *testing.T, root string) (string, string) {
	t.Helper()
	readGit(t, root, "switch", "-c", "topic")
	topic := gitCommitFile(t, root, "a.txt", "topic\n")
	readGit(t, root, "switch", "main")
	return gitCommitFile(t, root, "a.txt", "main\n"), topic
}

func gitID(t *testing.T, root string) rpc.GitRepositoryIdentity {
	t.Helper()
	id, err := gitx.RepositoryIdentityChecked(gitx.WithReadLimit(t.Context(), rpc.GitReadLimit), root)
	gitMust(t, err)
	return id
}

func gitCmdArgs(logs []gitx.Run) [][]string {
	var out [][]string
	for _, r := range logs {
		out = append(out, r.Args)
	}
	return out
}

func gitReadWrapper(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	gitMust(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script+"\nexec /usr/bin/git \"$@\"\n"), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

type gitReadTestClient struct {
	Socket  string
	Desktop *rpc.DesktopIdentity
}

func (c *gitReadTestClient) GitDiscover(ctx context.Context, p rpc.GitDiscoverParams) (out rpc.GitDiscoverResult, err error) {
	return out, mediaTestCall(ctx, c.Socket, *c.Desktop, "git.discover", p, &out)
}
func (c *gitReadTestClient) GitStatus(ctx context.Context, p rpc.GitStatusParams) (out rpc.GitStatusResult, err error) {
	return out, mediaTestCall(ctx, c.Socket, *c.Desktop, "git.status", p, &out)
}
func (c *gitReadTestClient) GitBranches(ctx context.Context, p rpc.GitBranchesParams) (out rpc.GitBranchesResult, err error) {
	return out, mediaTestCall(ctx, c.Socket, *c.Desktop, "git.branches", p, &out)
}

func gitReadClient(t *testing.T) (*Daemon, *gitReadTestClient) {
	t.Helper()
	d, _ := newTestDaemon(t)
	return d, &gitReadTestClient{Socket: desktopServer(t, d), Desktop: &rpc.DesktopIdentity{InstanceID: d.instanceID, ClientID: "viewer", Epoch: 999}}
}

func gitReadRPC[R any](t *testing.T, c *gitReadTestClient, method string, p any) (R, error) {
	t.Helper()
	var out R
	return out, mediaTestCall(t.Context(), c.Socket, *c.Desktop, method, p, &out)
}

func gitFileTestParams(t *testing.T, c *gitReadTestClient, root string) rpc.GitFileParams {
	t.Helper()
	r, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: root, SingleRepo: true})
	if err != nil || len(r.Repos) != 1 {
		t.Fatalf("discover: %+v %v", r, err)
	}
	return rpc.GitFileParams{Path: root, Expected: r.Repos[0].Identity, File: "a.txt", Source: gitx.FileCommit, Revision: "HEAD"}
}

func gitWriteFixture(t *testing.T, commit bool) (*Daemon, string, rpc.DesktopIdentity, rpc.GitFetchParams) {
	t.Helper()
	d, w := newTestDaemon(t)
	root := readGitRepo(t, t.TempDir(), commit)
	gitMust(t, d.store.SetWorkspacePath(w.ID, root, ""))
	project, err := d.store.FindProject(w.ProjectID)
	gitMust(t, err)
	project.Path = root
	gitMust(t, d.store.UpdateProject(project))
	return d, desktopServer(t, d), desktopTakeTest(t, d, "owner"), rpc.GitFetchParams{WorkspaceID: w.ID, WorkspacePath: root, Expected: gitID(t, root)}
}

func gitRemoteFixture(t *testing.T) (*Daemon, store.Workspace, string, rpc.DesktopIdentity, rpc.GitFetchParams, string) {
	t.Helper()
	d, w := newTestDaemon(t)
	readGitRepo(t, w.Path, true)
	bare := filepath.Join(t.TempDir(), "remote.git")
	readGit(t, w.Path, "init", "--bare", "-q", bare)
	readGit(t, w.Path, "remote", "add", "origin", bare)
	readGit(t, w.Path, "push", "-q", "origin", "main")
	seed := filepath.Join(t.TempDir(), "seed")
	readGit(t, w.Path, "clone", "-q", "-b", "main", bare, seed)
	readGit(t, seed, "commit", "--allow-empty", "-qm", "remote change")
	readGit(t, seed, "push", "-q", "origin", "main")
	return d, w, desktopServer(t, d), desktopTakeTest(t, d, "owner"), rpc.GitFetchParams{WorkspaceID: w.ID, WorkspacePath: w.Path, Expected: gitID(t, w.Path)}, readGit(t, seed, "rev-parse", "HEAD")
}

func gitAddWorktreeWorkspace(t *testing.T, d *Daemon, base rpc.GitFetchParams, id, branch string) rpc.GitFetchParams {
	t.Helper()
	otherRoot := filepath.Join(t.TempDir(), branch)
	readGit(t, base.Expected.Root, "worktree", "add", "-b", branch, otherRoot)
	w, err := d.store.Workspace(base.WorkspaceID)
	gitMust(t, err)
	other := store.Workspace{ID: id, ProjectID: w.ProjectID, Name: branch, Path: otherRoot, Kind: "folder"}
	gitMust(t, d.store.AddWorkspace(other))
	return rpc.GitFetchParams{WorkspaceID: other.ID, WorkspacePath: other.Path, Expected: gitID(t, otherRoot)}
}

func gitDesktopCall(owner rpc.DesktopIdentity, seq uint64, method string, p any) rpc.DesktopCall {
	raw, _ := json.Marshal(p)
	return rpc.DesktopCall{Desktop: owner, Sequence: seq, Method: method, Params: raw}
}

func gitWriteRPC[R any](t *testing.T, socket string, owner rpc.DesktopIdentity, seq uint64, method string, p any) R {
	t.Helper()
	var out R
	gitMust(t, rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(owner, seq, method, p), &out))
	return out
}

func assertGitConflict(t *testing.T, status string, started bool, logs []gitx.Run) {
	t.Helper()
	if status != rpc.GitFetchConflict || started || len(logs) != 0 {
		t.Fatalf("expected conflict, got status=%q started=%v logs=%d", status, started, len(logs))
	}
}

func assertGitCached[R any](t *testing.T, socket string, owner rpc.DesktopIdentity, seq uint64, want R, replay *rpc.DesktopCall) {
	t.Helper()
	op := desktopStatusRPC(t, socket, rpc.DesktopOperationRef{Desktop: owner, Sequence: seq})
	var cached R
	if op.State != "done" || op.Error != nil || json.Unmarshal(op.Result, &cached) != nil || !reflect.DeepEqual(cached, want) {
		t.Fatalf("cached outcome mismatch: %+v", op)
	}
	if replay != nil {
		var again R
		if err := rpc.Call(t.Context(), socket, "desktop.call", *replay, &again); err != nil || !reflect.DeepEqual(again, want) {
			t.Fatalf("duplicate replay mismatch: %+v %v", again, err)
		}
	}
}

func assertGitBadParams[P any](t *testing.T, socket string, owner rpc.DesktopIdentity, method string, base P, mutations ...func(*P)) {
	t.Helper()
	for i, mutate := range mutations {
		q := base
		mutate(&q)
		desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(owner, uint64(i+1), method, q), nil), rpc.CodeBadRequest)
	}
}

func runGitCancelWhenReady[R any](t *testing.T, d *Daemon, socket string, owner rpc.DesktopIdentity, req rpc.DesktopCall, ready string) R {
	t.Helper()
	var out R
	done := make(chan error, 1)
	go func() { done <- rpc.Call(context.Background(), socket, "desktop.call", req, &out) }()
	waitFor(t, "ready", func() bool { _, err := os.Stat(ready); return err == nil })
	desktopCancelRPC(t, socket, desktopTakeTest(t, d, "new-owner"), rpc.DesktopOperationRef{Desktop: owner, Sequence: req.Sequence})
	gitMust(t, <-done)
	return out
}

func runGitDisconnectTakeover[R any](t *testing.T, d *Daemon, socket string, owner rpc.DesktopIdentity, req rpc.DesktopCall, started, gate string, cancelOp bool) R {
	t.Helper()
	if gate != "" {
		t.Cleanup(func() { os.WriteFile(gate, nil, 0600) })
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rpc.Call(ctx, socket, "desktop.call", req, nil) }()
	waitFor(t, "operation started", func() bool { _, err := os.Stat(started); return err == nil })
	cancel()
	if err := <-done; err == nil {
		t.Fatal("response not lost")
	}
	current := desktopTakeTest(t, d, "new-owner")
	ref := rpc.DesktopOperationRef{Desktop: owner, Sequence: req.Sequence}
	if op := desktopStatusRPC(t, socket, ref); op.State != "running" {
		t.Fatalf("disconnect canceled operation: %+v", op)
	}
	if cancelOp {
		desktopCancelRPC(t, socket, current, ref)
	} else {
		gitMust(t, os.WriteFile(gate, nil, 0600))
	}
	var op rpc.DesktopOperation
	waitFor(t, "operation finished", func() bool { op = desktopStatusRPC(t, socket, ref); return op.State == "done" })
	var out R
	if op.Error != nil || json.Unmarshal(op.Result, &out) != nil {
		t.Fatalf("unexpected operation result: %+v", op)
	}
	return out
}

func runGitQueuedWrite[R any](t *testing.T, d *Daemon, socket string, owner rpc.DesktopIdentity, req rpc.DesktopCall, release func(), checkBlocked bool, mutate func()) R {
	t.Helper()
	var out R
	done := make(chan error, 1)
	go func() { done <- rpc.Call(t.Context(), socket, "desktop.call", req, &out) }()
	waitFor(t, "write accepted", func() bool {
		return desktopStatusRPC(t, socket, rpc.DesktopOperationRef{Desktop: owner, Sequence: req.Sequence}).State == "running"
	})
	if checkBlocked {
		select {
		case err := <-done:
			t.Fatalf("lock bypassed: %+v %v", out, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	mutate()
	release()
	gitMust(t, <-done)
	return out
}

func assertGitSaveLockCoord[R any](t *testing.T, d *Daemon, socket string, owner rpc.DesktopIdentity, method, gitMatch, filePath string, p any, ver files.Version, saveFirst bool, checkSaveFirst func(R), checkOpFirst func(R, error)) {
	t.Helper()
	if saveFirst {
		release, err := d.lockWritePaths(t.Context(), []string{filePath})
		gitMust(t, err)
		defer release()
		checkSaveFirst(runGitQueuedWrite[R](t, d, socket, owner, gitDesktopCall(owner, 1, method, p), release, true, func() {
			gitMust(t, os.WriteFile(filePath, []byte("saved\n"), 0600))
		}))
		return
	}
	started, gate := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "gate")
	t.Setenv("SAVE_LOCK_STARTED", started)
	t.Setenv("SAVE_LOCK_GATE", gate)
	gitReadWrapper(t, `case " $* " in *" `+gitMatch+` "*) touch "$SAVE_LOCK_STARTED"; while test ! -f "$SAVE_LOCK_GATE"; do sleep 0.01; done;; esac`)
	t.Cleanup(func() { os.WriteFile(gate, nil, 0600) })
	var out R
	errs := make(chan error, 1)
	go func() {
		errs <- rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(owner, 1, method, p), &out)
	}()
	waitFor(t, "op holds locks", func() bool { _, err := os.Stat(started); return err == nil })
	saved := make(chan error, 1)
	data := []byte("old editor\n")
	go func() {
		raw, _ := json.Marshal(rpc.FileSaveParams{Path: filePath, Expected: ver, Data: data, Hash: rpc.GitCommitHash(data)})
		_, err := d.filesSave(context.WithValue(t.Context(), desktopCallContext{}, desktopRequestContext{identity: owner}), raw)
		saved <- err
	}()
	select {
	case err := <-saved:
		t.Fatal("save bypassed op lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	os.WriteFile(gate, nil, 0600)
	gitMust(t, <-errs)
	checkOpFirst(out, <-saved)
}

func runGitWrapperConflict(t *testing.T, c *gitReadTestClient, method string, p any, match, script string) {
	t.Helper()
	gitReadWrapper(t, `case " $* " in *" `+match+` "*) /usr/bin/git "$@"; rc=$?; unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE; `+script+`; exit $rc;; esac`)
	desktopErrorCode(t, mediaTestCall(t.Context(), c.Socket, *c.Desktop, method, p, nil), rpc.CodeConflict)
}

func assertGitReadCancel(t *testing.T, c *gitReadTestClient, match string, extraCheck string, p any, fn func(context.Context, json.RawMessage) (any, error)) {
	t.Helper()
	gitReadWrapper(t, `case " $* " in *" `+match+` "*) `+extraCheck+`exec /bin/sleep 20;; esac`)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	ctx = context.WithValue(ctx, desktopCallContext{}, desktopRequestContext{identity: *c.Desktop, readOnly: true})
	raw, _ := json.Marshal(p)
	if _, err := fn(ctx, raw); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel: %v", err)
	}
}

func assertGitReadReplacement(t *testing.T, c *gitReadTestClient, root, method string, p any, match string) {
	t.Helper()
	next := readGitRepo(t, filepath.Join(t.TempDir(), "next"), true)
	t.Setenv("READ_ROOT", root)
	t.Setenv("READ_NEXT", next)
	t.Setenv("READ_OLD", root+"-old")
	t.Cleanup(func() { os.RemoveAll(root + "-old") })
	runGitWrapperConflict(t, c, method, p, match, `/bin/mv "$READ_ROOT" "$READ_OLD"; /bin/mv "$READ_NEXT" "$READ_ROOT"`)
}

func TestDesktopGitReadContracts(t *testing.T) {
	d, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	id := gitFileTestParams(t, c, root).Expected
	staleID := id
	staleID.RootInode++
	oid, blobOID := readGit(t, root, "rev-parse", "HEAD"), readGit(t, root, "rev-parse", "HEAD:a.txt")
	cases := []struct {
		method            string
		fn                func(context.Context, json.RawMessage) (any, error)
		valid, bad, stale any
	}{
		{"git.discover", d.gitDiscover, rpc.GitDiscoverParams{Path: root}, rpc.GitDiscoverParams{Path: "relative"}, nil},
		{"git.status", d.gitStatus, rpc.GitStatusParams{Path: root}, rpc.GitStatusParams{Path: "/nul\x00"}, nil},
		{"git.branches", d.gitBranches, rpc.GitBranchesParams{Path: root}, rpc.GitBranchesParams{Path: "/" + strings.Repeat("x", 4096)}, nil},
		{"git.file", d.gitFile, rpc.GitFileParams{Path: root, Expected: id, File: "a.txt", Source: gitx.FileCommit, Revision: "HEAD"}, rpc.GitFileParams{Path: root, Expected: id, File: "../a", Source: gitx.FileCommit, Revision: "HEAD"}, rpc.GitFileParams{Path: root, Expected: staleID, File: "a.txt", Source: gitx.FileCommit, Revision: "HEAD"}},
		{"git.blobRange", d.gitBlobRange, rpc.GitBlobRangeParams{Path: root, Expected: id, OID: blobOID, Limit: 16}, rpc.GitBlobRangeParams{Path: root, Expected: id, OID: "bad", Limit: 16}, rpc.GitBlobRangeParams{Path: root, Expected: staleID, OID: blobOID, Limit: 16}},
		{"git.log", d.gitLog, rpc.GitLogParams{Path: root, Expected: id, Limit: 10}, rpc.GitLogParams{Path: root, Expected: id, Limit: 1001}, rpc.GitLogParams{Path: root, Expected: staleID, Limit: 10}},
		{"git.commitFiles", d.gitCommitFiles, rpc.GitCommitFilesParams{Path: root, Expected: id, Hash: oid}, rpc.GitCommitFilesParams{Path: root, Expected: id, Hash: "bad"}, rpc.GitCommitFilesParams{Path: root, Expected: staleID, Hash: oid}},
		{"git.blame", d.gitBlame, rpc.GitBlameParams{Path: root, Expected: id, File: "a.txt"}, rpc.GitBlameParams{Path: root, Expected: id, File: "../escape"}, rpc.GitBlameParams{Path: root, Expected: staleID, File: "a.txt"}},
		{"git.compare", d.gitCompare, rpc.GitCompareParams{Path: root, Expected: id, Current: "main", Other: "main", Limit: 1000}, rpc.GitCompareParams{Path: root, Expected: id, Current: "main", Other: "main", Limit: 1001}, rpc.GitCompareParams{Path: root, Expected: staleID, Current: "main", Other: "main", Limit: 1000}},
		{"git.worktreeCompare", d.gitWorktreeCompare, rpc.GitWorktreeCompareParams{Path: root, Expected: id, Revision: "HEAD"}, rpc.GitWorktreeCompareParams{Path: root, Expected: id, Revision: "--all"}, rpc.GitWorktreeCompareParams{Path: root, Expected: staleID, Revision: "HEAD"}},
		{"git.pushPreview", d.gitPushPreview, rpc.GitPushPreviewParams{Path: root, Expected: id, Branch: "main", Limit: 500}, rpc.GitPushPreviewParams{Path: root, Expected: id, Branch: "--all", Limit: 500}, rpc.GitPushPreviewParams{Path: root, Expected: staleID, Branch: "main", Limit: 500}},
		{"git.remotesContaining", d.gitRemotesContaining, rpc.GitRemotesContainingParams{Path: root, Expected: id, OID: oid}, rpc.GitRemotesContainingParams{Path: root, Expected: id, OID: "bad"}, rpc.GitRemotesContainingParams{Path: root, Expected: staleID, OID: oid}},
		{"git.divergence", d.gitDivergence, rpc.GitDivergenceParams{Path: root, Expected: id, BaseRef: "main"}, rpc.GitDivergenceParams{Path: root, Expected: id, BaseRef: "--all"}, rpc.GitDivergenceParams{Path: root, Expected: staleID, BaseRef: "main"}},
	}
	staleInst := *c.Desktop
	staleInst.InstanceID = "old-instance"
	for _, tc := range cases {
		raw, _ := json.Marshal(tc.valid)
		_, err := tc.fn(context.Background(), raw)
		desktopErrorCode(t, err, rpc.CodeReadOnly)
		desktopErrorCode(t, rpc.Call(t.Context(), c.Socket, tc.method, tc.valid, nil), rpc.CodeReadOnly)
		desktopErrorCode(t, mediaTestCall(t.Context(), c.Socket, staleInst, tc.method, tc.valid, nil), rpc.CodeConflict)
		desktopErrorCode(t, mediaTestCall(t.Context(), c.Socket, *c.Desktop, tc.method, tc.bad, nil), rpc.CodeBadRequest)
		if tc.stale != nil {
			desktopErrorCode(t, mediaTestCall(t.Context(), c.Socket, *c.Desktop, tc.method, tc.stale, nil), rpc.CodeConflict)
		}
		desktopErrorCode(t, mediaTestCall(t.Context(), c.Socket, *c.Desktop, tc.method, json.RawMessage(append(raw[:len(raw)-1], []byte(`,"unknownExtra":true}`)...)), nil), rpc.CodeBadRequest)
	}
	d.desktop.mu.Lock()
	owner := d.desktop.owner
	d.desktop.mu.Unlock()
	if owner != "" {
		t.Fatal("read acquired control")
	}
}

func TestDesktopGitWriteContracts(t *testing.T) {
	t.Run("guards", func(t *testing.T) {
		d, w, socket, owner, base, _ := gitRemoteFixture(t)
		root := w.Path
		readGit(t, root, "branch", "--set-upstream-to=origin/main", "main")
		readGit(t, root, "branch", "topic")
		oid := readGit(t, root, "rev-parse", "HEAD")
		gitWriteFile(t, root, "new", "new")
		viewer, old := owner, owner
		viewer.ClientID = "viewer"
		old.Epoch--
		seq := uint64(1)
		for _, tc := range []struct {
			method string
			p      any
			limit  int
			extras []string
		}{
			{"git.fetch", base, rpc.GitFetchParamsLimit, []string{`,"argv":["--prune"]}`}},
			{"git.push", pushWritePreviewParams(t, base), rpc.GitPushParamsLimit, []string{`,"refspec":"+main:main"}`, `,"url":"https://example.invalid"}`}},
			{"git.update", updateParams(t, base, "main"), rpc.GitUpdateParamsLimit, []string{`,"force":true}`}},
			{"git.branch", rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "main", BranchOID: oid}, rpc.GitBranchParamsLimit, nil},
			{"git.paths", pathsParams(t, base, rpc.GitPathsStage, "new"), rpc.GitPathsParamsLimit, []string{`,"argv":["--force"]}`}},
			{"git.commit", commitParams(t, base, rpc.GitCommitPaths, "new"), rpc.GitCommitParamsLimit, []string{`,"noVerify":true}`}},
			{"git.stash", stashParams(t, base, rpc.GitStashPush, ""), rpc.GitStashParamsLimit, []string{`,"ref":"stash@{0}"}`}},
			{"git.integrate", integrateParams(t, base, rpc.GitIntegrateMerge, "topic"), rpc.GitIntegrateParamsLimit, []string{`,"force":true}`}},
			{"git.history", historyParams(t, base, "reword", oid), rpc.GitHistoryParamsLimit, []string{`,"force":true}`}},
		} {
			desktopErrorCode(t, rpc.Call(t.Context(), socket, tc.method, tc.p, nil), rpc.CodeReadOnly)
			desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(viewer, 1, tc.method, tc.p), nil), rpc.CodeReadOnly)
			desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", gitDesktopCall(old, 1, tc.method, tc.p), nil), rpc.CodeReadOnly)
			over := gitDesktopCall(owner, seq, tc.method, tc.p)
			seq++
			over.Params = json.RawMessage(`{"ignored":"` + strings.Repeat("x", tc.limit) + `"}`)
			desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", over, nil), rpc.CodeBadRequest)
			if desktopOperationGet(t, d, over).State != "unknown" {
				t.Fatalf("%s oversize accepted", tc.method)
			}
			for _, extra := range tc.extras {
				bad := gitDesktopCall(owner, seq, tc.method, tc.p)
				seq++
				bad.Params = append(bad.Params[:len(bad.Params)-1], []byte(extra)...)
				desktopErrorCode(t, rpc.Call(t.Context(), socket, "desktop.call", bad, nil), rpc.CodeBadRequest)
			}
		}
	})
	setupRemoteOp := func(t *testing.T, op string) (*Daemon, string, string, rpc.DesktopIdentity, string, any, func(context.Context, json.RawMessage) (any, error), string, int, string) {
		switch op {
		case "fetch":
			d, w, s, o, p, latest := gitRemoteFixture(t)
			return d, w.Path, s, o, "git.fetch", p, d.gitFetch, "fetch", rpc.GitFetchResultLimit, latest
		case "push":
			d, w, s, o, p, _ := pushWriteFixture(t)
			return d, w.Path, s, o, "git.push", p, d.gitPush, "push", rpc.GitPushResultLimit, p.BranchOID
		case "update":
			d, w, s, o, base, latest := gitRemoteFixture(t)
			readGit(t, w.Path, "branch", "--set-upstream-to=origin/main", "main")
			return d, w.Path, s, o, "git.update", updateParams(t, base, "main"), d.gitUpdate, "pull", rpc.GitUpdateResultLimit, latest
		default:
			d, s, o, base := gitWriteFixture(t, true)
			readGit(t, base.Expected.Root, "branch", "topic")
			p := rpc.GitBranchParams{GitFetchParams: base, Action: rpc.GitBranchCheckout, Branch: "topic", BranchOID: readGit(t, base.Expected.Root, "rev-parse", "HEAD")}
			return d, base.Expected.Root, s, o, "git.branch", p, d.gitBranch, "switch", rpc.GitBranchResultLimit, ""
		}
	}
	for _, op := range []string{"fetch", "push", "update", "branch"} {
		t.Run("bounded/"+op, func(t *testing.T) {
			_, root, socket, owner, method, p, _, subcmd, limit, wantRef := setupRemoteOp(t, op)
			gitReadWrapper(t, `case " $* " in *" `+subcmd+` "*) i=0; while test $i -lt 10000; do printf 'ordinary progress\n'; i=$((i+1)); done; printf 'remote: secret server message\nFrom https://person:private-value@example.invalid/repo?key=hidden-value\n' >&2;; esac`)
			raw := gitWriteRPC[json.RawMessage](t, socket, owner, 1, method, p)
			var out rpc.GitFetchResult
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatalf("unmarshal bounded %s: %v", op, err)
			}
			if out.Status != rpc.GitFetchSucceeded || !out.LogsTruncated || len(raw) > limit {
				t.Fatalf("bounded %s: %+v (%d)", op, out, len(raw))
			}
			for _, secret := range []string{"private-value", "hidden-value", "example.invalid", "secret server message"} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("secret %q leaked in %s", secret, op)
				}
			}
			if op == "fetch" && readGit(t, root, "rev-parse", "refs/remotes/origin/main") != wantRef ||
				op == "push" && pushRemoteOID(t, root) != wantRef ||
				op == "update" && readGit(t, root, "rev-parse", "main") != wantRef {
				t.Fatalf("%s did not update ref", op)
			}
		})
	}
	for _, op := range []string{"fetch", "push", "update"} {
		t.Run("deadline/"+op, func(t *testing.T) {
			_, _, _, owner, _, p, handler, subcmd, _, _ := setupRemoteOp(t, op)
			marker := filepath.Join(t.TempDir(), "started")
			t.Setenv("GIT_TEST_STARTED", marker)
			gitReadWrapper(t, `case " $* " in *" `+subcmd+` "*) /usr/bin/touch "$GIT_TEST_STARTED"; exec /bin/sleep 30;; esac`)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, desktopCallContext{}, desktopRequestContext{identity: owner})
			raw, _ := json.Marshal(p)
			val, err := handler(ctx, raw)
			gitMust(t, err)
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("%s did not start", op)
			}
			b, _ := json.Marshal(val)
			var out rpc.GitFetchResult
			_ = json.Unmarshal(b, &out)
			if out.Status != rpc.GitFetchTimedOut || !out.Started {
				t.Fatalf("deadline %s: %+v", op, out)
			}
		})
		for _, cancelOp := range []bool{false, true} {
			t.Run("disconnect/"+op+"/"+map[bool]string{false: "finish", true: "cancel"}[cancelOp], func(t *testing.T) {
				d, _, socket, owner, method, p, _, subcmd, _, _ := setupRemoteOp(t, op)
				started, gate := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "gate")
				t.Setenv("GIT_DC_STARTED", started)
				t.Setenv("GIT_DC_GATE", gate)
				gitReadWrapper(t, `case " $* " in *" `+subcmd+` "*) /usr/bin/touch "$GIT_DC_STARTED"; while test ! -f "$GIT_DC_GATE"; do /bin/sleep 0.01; done;; esac`)
				res := runGitDisconnectTakeover[rpc.GitFetchResult](t, d, socket, owner, gitDesktopCall(owner, 1, method, p), started, gate, cancelOp)
				want := rpc.GitFetchSucceeded
				if cancelOp {
					want = rpc.GitFetchCanceled
				}
				if res.Status != want || !res.Started || len(res.Logs) != 1 || res.Logs[0].Canceled != cancelOp {
					t.Fatalf("outcome %+v", res)
				}
			})
		}
	}
}
