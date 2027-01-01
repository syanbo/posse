package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/store"
)

func initMergeCleanupRepo(t *testing.T, dir string) func(string, ...string) string {
	t.Helper()
	git := func(work string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=a@b", "-c", "user.name=a"}, args...)...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, work, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(dir, "init", "-q", "-b", "main")
	git(dir, "add", ".")
	git(dir, "commit", "-q", "-m", "init")
	return git
}

func TestWorkspaceMergeCleanupSingleRepo(t *testing.T) {
	ctx := context.Background()

	t.Run("clean_and_idle_removes_worktree_and_branch", func(t *testing.T) {
		d, _ := newTestDaemon(t)
		repo := filepath.Join(d.cfg.Home, "src", "app")
		git := initMergeCleanupRepo(t, repo)

		proj := store.Project{ID: store.NewID("p_"), Name: "app", Path: repo, Kind: "git", CreatedAt: time.Now()}
		if err := d.store.AddProject(proj); err != nil {
			t.Fatal(err)
		}
		w, _, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "feat-clean", Mode: "worktree", Base: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Path, "ok.txt"), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(w.Path, "add", "ok.txt")
		git(w.Path, "commit", "-q", "-m", "add ok")

		raw, _ := json.Marshal(map[string]any{"workspace": w.ID, "cleanup": true})
		outAny, err := d.workspaceMerge(ctx, raw)
		if err != nil {
			t.Fatalf("workspaceMerge: %v", err)
		}
		res := outAny.(workspaceMergeResult)
		if res.Merged != w.Branch || res.Into != "main" || !res.Cleaned || res.CleanupError != "" {
			t.Fatalf("unexpected result: %+v", res)
		}
		if _, err := os.Stat(filepath.Join(repo, "ok.txt")); err != nil {
			t.Fatalf("merged file missing in main repo: %v", err)
		}
		if _, err := os.Stat(w.Path); !os.IsNotExist(err) {
			t.Fatalf("worktree directory still exists: %v", err)
		}
		if _, err := d.store.Workspace(w.ID); err == nil {
			t.Fatal("workspace record should be deleted")
		}
		if gitx.BranchExists(ctx, repo, w.Branch) {
			t.Fatalf("merged branch %s should be deleted", w.Branch)
		}
	})

	t.Run("skips_cleanup_when_terminal_running_without_rolling_back_merge", func(t *testing.T) {
		d, _ := newTestDaemon(t)
		repo := filepath.Join(d.cfg.Home, "src", "app-term")
		git := initMergeCleanupRepo(t, repo)

		proj := store.Project{ID: store.NewID("p_"), Name: "app-term", Path: repo, Kind: "git", CreatedAt: time.Now()}
		if err := d.store.AddProject(proj); err != nil {
			t.Fatal(err)
		}
		w, _, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "feat-term", Mode: "worktree", Base: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Path, "term.txt"), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(w.Path, "add", "term.txt")
		git(w.Path, "commit", "-q", "-m", "add term")

		// 挂载一个正在运行的终端，验证 cleanup 安全跳过且绝不回滚合入。
		stub := &sendStubTerm{running: true}
		d.mu.Lock()
		d.terms["t_live"] = &session{Terminal: stub, ID: "t_live", WorkspaceID: w.ID}
		d.mu.Unlock()

		raw, _ := json.Marshal(map[string]any{"workspace": w.ID, "cleanup": true})
		outAny, err := d.workspaceMerge(ctx, raw)
		if err != nil {
			t.Fatalf("merge must succeed even when cleanup is skipped: %v", err)
		}
		res := outAny.(workspaceMergeResult)
		if res.Merged != w.Branch || res.Into != "main" || res.Cleaned || !strings.Contains(res.CleanupError, "running terminals") || strings.HasPrefix(res.CleanupError, "conflict:") {
			t.Fatalf("unexpected result: %+v", res)
		}
		if zh := errtext.MessageIn("zh", res.CleanupError); !strings.Contains(zh, "终端在运行") {
			t.Fatalf("CleanupError should translate via errtext, got %q from %q", zh, res.CleanupError)
		}
		if _, err := os.Stat(filepath.Join(repo, "term.txt")); err != nil {
			t.Fatalf("merged file must stay in main repo: %v", err)
		}
		if _, err := os.Stat(w.Path); err != nil {
			t.Fatalf("worktree directory must remain intact: %v", err)
		}
		if _, err := d.store.Workspace(w.ID); err != nil {
			t.Fatalf("workspace record must remain: %v", err)
		}
		if !gitx.BranchExists(ctx, repo, w.Branch) {
			t.Fatalf("branch %s must remain when cleanup is skipped", w.Branch)
		}
	})

	t.Run("skips_cleanup_when_untracked_file_exists_without_rolling_back_merge", func(t *testing.T) {
		d, _ := newTestDaemon(t)
		repo := filepath.Join(d.cfg.Home, "src", "app-untracked")
		git := initMergeCleanupRepo(t, repo)

		proj := store.Project{ID: store.NewID("p_"), Name: "app-untracked", Path: repo, Kind: "git", CreatedAt: time.Now()}
		if err := d.store.AddProject(proj); err != nil {
			t.Fatal(err)
		}
		w, _, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "feat-dirty", Mode: "worktree", Base: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Path, "done.txt"), []byte("done\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(w.Path, "add", "done.txt")
		git(w.Path, "commit", "-q", "-m", "add done")
		if err := os.WriteFile(filepath.Join(w.Path, "scratch.log"), []byte("keep me\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		raw, _ := json.Marshal(map[string]any{"workspace": w.ID, "cleanup": true})
		outAny, err := d.workspaceMerge(ctx, raw)
		if err != nil {
			t.Fatalf("merge must succeed even with untracked file: %v", err)
		}
		res := outAny.(workspaceMergeResult)
		if res.Cleaned || !strings.Contains(res.CleanupError, "uncommitted changes") || strings.HasPrefix(res.CleanupError, "conflict:") {
			t.Fatalf("expected cleanup skipped for untracked file, got %+v", res)
		}
		if zh := errtext.MessageIn("zh", res.CleanupError); !strings.Contains(zh, "未提交的改动") {
			t.Fatalf("CleanupError should translate via errtext, got %q from %q", zh, res.CleanupError)
		}
		if _, err := os.Stat(filepath.Join(repo, "done.txt")); err != nil {
			t.Fatalf("merged commit missing in main repo: %v", err)
		}
		if b, err := os.ReadFile(filepath.Join(w.Path, "scratch.log")); err != nil || string(b) != "keep me\n" {
			t.Fatalf("untracked file must be preserved: err=%v content=%q", err, string(b))
		}
	})
}

func TestWorkspaceMergeCleanupMultiRepo(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()
	proj := filepath.Join(d.cfg.Home, "src", "multi")
	gitA := initMergeCleanupRepo(t, filepath.Join(proj, "a"))
	_ = initMergeCleanupRepo(t, filepath.Join(proj, "b"))

	p := store.Project{ID: store.NewID("p_"), Name: "multi", Path: proj, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(p); err != nil {
		t.Fatal(err)
	}
	w, _, err := d.createWorkspace(ctx, p, workspaceCreateParams{Name: "feat-multi", Repos: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "a", "x.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitA(filepath.Join(w.Path, "a"), "add", "x.txt")
	gitA(filepath.Join(w.Path, "a"), "commit", "-q", "-m", "add x")
	// 放一个仓库外的额外文件，验证非强制清理会删掉各仓库 worktree 与分支并保留非空外层目录。
	if err := os.WriteFile(filepath.Join(w.Path, "notes.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{"workspace": w.ID, "cleanup": true})
	outAny, err := d.workspaceMerge(ctx, raw)
	if err != nil {
		t.Fatalf("multi-repo workspaceMerge: %v", err)
	}
	res := outAny.(workspaceMergeResult)
	if res.Merged != "feat-multi" || len(res.Repos) != 1 || res.Repos[0] != "a" || !res.Cleaned || res.CleanupError != "" || res.Left != w.Path {
		t.Fatalf("unexpected multi-repo result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(proj, "a", "x.txt")); err != nil {
		t.Fatalf("merged file missing in repo a: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.Path, "notes.txt")); err != nil {
		t.Fatalf("extra non-repo file should be kept: %v", err)
	}
	if gitx.BranchExists(ctx, filepath.Join(proj, "a"), "feat-multi") || gitx.BranchExists(ctx, filepath.Join(proj, "b"), "feat-multi") {
		t.Fatal("merged multi-repo branches should be deleted")
	}
}
