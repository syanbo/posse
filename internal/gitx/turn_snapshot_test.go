package gitx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func initSnapTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init", "-b", "main")
	runTestGit(t, dir, "config", "user.email", "test@posse.local")
	runTestGit(t, dir, "config", "user.name", "Posse Test")
	writeTestFile(t, dir, ".gitignore", "node_modules/\nbuild/\nbin/\n.env\n")
	writeTestFile(t, dir, "keep.txt", "initial-keep\n")
	writeTestFile(t, dir, "modify.txt", "v1\n")
	writeTestFile(t, dir, "delete.txt", "will-be-deleted\n")
	writeTestFile(t, dir, "prior-dirty.txt", "committed\n")
	runTestGit(t, dir, "add", "-A")
	runTestGit(t, dir, "commit", "-m", "initial")
	return dir
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = snapshotEnv(os.Environ(), "")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func writeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func readRealIndex(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	if err != nil {
		t.Fatalf("read .git/index: %v", err)
	}
	return b
}

func TestTurnSnapshotCaptureDiffRestoreAndSafety(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := initSnapTestRepo(t)

	// 准备「本轮开始前」的用户已有工作区状态：
	// 1. 已暂存的改动（验证真实 .git/index 绝不被污染）
	writeTestFile(t, dir, "keep.txt", "staged-by-user\n")
	runTestGit(t, dir, "add", "keep.txt")
	// 2. 未暂存的已有改动（验证本轮撤回不会丢失先前未提交改动）
	writeTestFile(t, dir, "prior-dirty.txt", "user-prior-uncommitted\n")
	// 3. 先前已存在的未追踪文件
	writeTestFile(t, dir, "prior-untracked.txt", "user-notes\n")
	// 4. .gitignore 忽略的构建产物与敏感文件
	writeTestFile(t, dir, ".env", "SECRET=keep-me\n")
	writeTestFile(t, dir, "node_modules/pkg/index.js", "module.exports = 1;\n")
	writeTestFile(t, dir, "build/out.bin", "binary-artifact")
	writeTestFile(t, dir, "bin/posse", "compiled-binary")

	headBefore := runTestGit(t, dir, "rev-parse", "HEAD")
	indexBefore := readRealIndex(t, dir)

	// 捕获本轮开始前快照
	beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatalf("CaptureWorktreeSnapshot(before): %v", err)
	}
	if !bytes.Equal(indexBefore, readRealIndex(t, dir)) {
		t.Fatal("CaptureWorktreeSnapshot modified real .git/index")
	}

	// 模拟 Agent 在本轮中的改动：修改、删除、新建未追踪文件（含嵌套子目录），同时更新一个被忽略文件
	writeTestFile(t, dir, "modify.txt", "v2-by-agent\n")
	if err := os.Remove(filepath.Join(dir, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "added/sub/new.go", "package sub\n")
	writeTestFile(t, dir, "added/root.txt", "new-root\n")
	// 模拟构建工具写入被忽略目录，验证被忽略文件既不进快照也不在撤回时被删除
	writeTestFile(t, dir, "build/fresh.o", "obj")

	afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatalf("CaptureWorktreeSnapshot(after): %v", err)
	}
	if afterTree == beforeTree {
		t.Fatal("expected afterTree != beforeTree")
	}

	// 校验 DiffSnapshots 准确列出增/删/改，且不包含被忽略文件
	changes, err := DiffSnapshots(ctx, dir, beforeTree, afterTree)
	if err != nil {
		t.Fatalf("DiffSnapshots: %v", err)
	}
	want := map[string]string{
		"added/root.txt":   "A",
		"added/sub/new.go": "A",
		"delete.txt":       "D",
		"modify.txt":       "M",
	}
	if len(changes) != len(want) {
		t.Fatalf("DiffSnapshots got %+v, want %v", changes, want)
	}
	for _, ch := range changes {
		if want[ch.Path] != ch.Status {
			t.Fatalf("unexpected diff item %+v, want status %q", ch, want[ch.Path])
		}
	}

	// 执行 Undo：恢复到 beforeTree
	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false); err != nil {
		t.Fatalf("RestoreWorktreeSnapshot(undo): %v", err)
	}

	// 验证本轮改动已完整撤回
	if got := readTestFile(t, dir, "modify.txt"); got != "v1\n" {
		t.Fatalf("modify.txt = %q, want v1", got)
	}
	if got := readTestFile(t, dir, "delete.txt"); got != "will-be-deleted\n" {
		t.Fatalf("delete.txt = %q, want restored content", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "added/sub/new.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("added/sub/new.go should be removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "added")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty dir added/ should be pruned, err=%v", err)
	}

	// 验证先前未提交改动与先前未追踪文件完好保留
	if got := readTestFile(t, dir, "keep.txt"); got != "staged-by-user\n" {
		t.Fatalf("keep.txt = %q, want staged-by-user", got)
	}
	if got := readTestFile(t, dir, "prior-dirty.txt"); got != "user-prior-uncommitted\n" {
		t.Fatalf("prior-dirty.txt = %q, want user-prior-uncommitted", got)
	}
	if got := readTestFile(t, dir, "prior-untracked.txt"); got != "user-notes\n" {
		t.Fatalf("prior-untracked.txt = %q, want user-notes", got)
	}

	// 验证所有 .gitignore 忽略文件完好保留（含本轮期间产生的忽略文件）
	for rel, expected := range map[string]string{
		".env":                      "SECRET=keep-me\n",
		"node_modules/pkg/index.js": "module.exports = 1;\n",
		"build/out.bin":             "binary-artifact",
		"build/fresh.o":             "obj",
		"bin/posse":                 "compiled-binary",
	} {
		if got := readTestFile(t, dir, rel); got != expected {
			t.Fatalf("ignored file %s = %q, want %q", rel, got, expected)
		}
	}

	// 验证绝不污染真实 .git/index、git stash 与 HEAD
	if !bytes.Equal(indexBefore, readRealIndex(t, dir)) {
		t.Fatal("RestoreWorktreeSnapshot modified real .git/index")
	}
	if stashOut := runTestGit(t, dir, "stash", "list"); stashOut != "" {
		t.Fatalf("unexpected git stash entries: %q", stashOut)
	}
	if headAfter := runTestGit(t, dir, "rev-parse", "HEAD"); headAfter != headBefore {
		t.Fatalf("HEAD changed: %q -> %q", headBefore, headAfter)
	}

	// 执行 Redo：恢复到 afterTree
	if err := RestoreWorktreeSnapshot(ctx, dir, afterTree, beforeTree, false); err != nil {
		t.Fatalf("RestoreWorktreeSnapshot(redo): %v", err)
	}
	if got := readTestFile(t, dir, "modify.txt"); got != "v2-by-agent\n" {
		t.Fatalf("redo modify.txt = %q, want v2-by-agent", got)
	}
	if got := readTestFile(t, dir, "added/sub/new.go"); got != "package sub\n" {
		t.Fatalf("redo added/sub/new.go = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "delete.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("redo delete.txt should be deleted again, err=%v", err)
	}
	if !bytes.Equal(indexBefore, readRealIndex(t, dir)) {
		t.Fatal("Redo modified real .git/index")
	}
}

func TestTurnSnapshotConflictAndForceRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := initSnapTestRepo(t)

	beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "modify.txt", "agent-change\n")
	afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	// 用户在 Agent 停下后手工修改了文件
	writeTestFile(t, dir, "modify.txt", "user-manual-edit\n")
	writeTestFile(t, dir, "manual-extra.txt", "handwritten\n")

	// force=false 必须返回结构化冲突错误，且绝不覆盖用户手改内容
	err = RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false)
	if !errors.Is(err, ErrSnapshotConflict) {
		t.Fatalf("expected ErrSnapshotConflict, got %v", err)
	}
	var conflictErr *SnapshotConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected *SnapshotConflictError, got %T", err)
	}
	if len(conflictErr.Changes) != 2 {
		t.Fatalf("expected 2 conflicting files, got %+v", conflictErr.Changes)
	}
	if got := readTestFile(t, dir, "modify.txt"); got != "user-manual-edit\n" {
		t.Fatalf("conflict must not overwrite modify.txt, got %q", got)
	}
	if got := readTestFile(t, dir, "manual-extra.txt"); got != "handwritten\n" {
		t.Fatalf("conflict must not delete manual-extra.txt, got %q", got)
	}

	// force=true 强制恢复至 beforeTree
	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, true); err != nil {
		t.Fatalf("force restore failed: %v", err)
	}
	if got := readTestFile(t, dir, "modify.txt"); got != "v1\n" {
		t.Fatalf("force restore modify.txt = %q, want v1", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "manual-extra.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("force restore should remove manual-extra.txt, err=%v", err)
	}
}

func TestTurnSnapshotNonGitAndGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 非 git 目录返回 ErrNotGitRepo
	nonGit := t.TempDir()
	if _, err := CaptureWorktreeSnapshot(ctx, nonGit); !errors.Is(err, ErrNotGitRepo) {
		t.Fatalf("non-git CaptureWorktreeSnapshot = %v, want ErrNotGitRepo", err)
	}
	if err := RestoreWorktreeSnapshot(ctx, nonGit, "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "", false); !errors.Is(err, ErrNotGitRepo) {
		t.Fatalf("non-git RestoreWorktreeSnapshot = %v, want ErrNotGitRepo", err)
	}

	// 存在 MERGE_HEAD 时跳过快照并拒绝恢复
	dir := initSnapTestRepo(t)
	mergeHead := filepath.Join(dir, ".git", "MERGE_HEAD")
	if err := os.WriteFile(mergeHead, []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureWorktreeSnapshot(ctx, dir); !errors.Is(err, ErrSnapshotSkipped) {
		t.Fatalf("during merge CaptureWorktreeSnapshot = %v, want ErrSnapshotSkipped", err)
	}
	if err := RestoreWorktreeSnapshot(ctx, dir, "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "", true); !errors.Is(err, ErrGitOpInProgress) {
		t.Fatalf("during merge RestoreWorktreeSnapshot = %v, want ErrGitOpInProgress", err)
	}
	_ = os.Remove(mergeHead)

	// 超大仓库文件数上限保护
	if _, err := captureWorktreeSnapshotWithLimit(ctx, dir, 2); !errors.Is(err, ErrSnapshotSkipped) {
		t.Fatalf("over file limit CaptureWorktreeSnapshot = %v, want ErrSnapshotSkipped", err)
	}
}

func TestTurnSnapshotIgnoredFileInsideNewDirPreserved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := initSnapTestRepo(t)

	beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	// Agent 新建目录并在里面放了源码，同时该目录内也有一个 .gitignore 忽略文件
	writeTestFile(t, dir, "gen/code.go", "package gen\n")
	writeTestFile(t, dir, "gen/.env", "LOCAL=1\n")

	afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gen/code.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gen/code.go should be removed, err=%v", err)
	}
	if got := readTestFile(t, dir, "gen/.env"); got != "LOCAL=1\n" {
		t.Fatalf("gen/.env must be preserved, got %q", got)
	}
}

func TestTurnSnapshotGitignoreChangePreservesIgnoredFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := initSnapTestRepo(t)
	writeTestFile(t, dir, ".env", "API_KEY=do-not-delete\n")

	beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	// 场景 1：本轮 Agent 删除了 .gitignore，导致 .env 进入 afterTree
	if err := os.Remove(filepath.Join(dir, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	// 撤回必须恢复 .gitignore，且绝不能物理删除用户原有的 .env
	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false); err != nil {
		t.Fatalf("restore after deleting .gitignore: %v", err)
	}
	if got := readTestFile(t, dir, ".env"); got != "API_KEY=do-not-delete\n" {
		t.Fatalf(".env was lost or altered: %q", got)
	}
	if got := readTestFile(t, dir, ".gitignore"); !bytes.Contains([]byte(got), []byte(".env")) {
		t.Fatalf(".gitignore was not restored: %q", got)
	}

	// 场景 2：本轮 Agent 改坏 .gitignore（移除 .env 规则）并同时新建了普通文件 extra.txt
	writeTestFile(t, dir, ".gitignore", "node_modules/\nbuild/\nbin/\n")
	writeTestFile(t, dir, "extra.txt", "agent-created\n")
	afterTree2, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree2, false); err != nil {
		t.Fatalf("restore after editing .gitignore: %v", err)
	}
	if got := readTestFile(t, dir, ".env"); got != "API_KEY=do-not-delete\n" {
		t.Fatalf(".env must survive .gitignore edit undo, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "extra.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("extra.txt should be deleted on undo, err=%v", err)
	}
}

func TestTurnSnapshotDirFileConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("file replaced by empty directory tree", func(t *testing.T) {
		dir := initSnapTestRepo(t)
		writeTestFile(t, dir, "foo", "original-file\n")
		beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}

		// 删文件 foo 并创建空嵌套目录 foo/sub/
		if err := os.Remove(filepath.Join(dir, "foo")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "foo", "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}

		if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false); err != nil {
			t.Fatalf("undo file->empty dir failed: %v", err)
		}
		if got := readTestFile(t, dir, "foo"); got != "original-file\n" {
			t.Fatalf("foo = %q, want original-file", got)
		}
	})

	t.Run("file replaced by directory with ignored file blocks cleanly before mutating disk", func(t *testing.T) {
		dir := initSnapTestRepo(t)
		writeTestFile(t, dir, ".gitignore", "node_modules/\nbuild/\nbin/\n.env\n*.o\n")
		writeTestFile(t, dir, "foo", "original-file\n")
		beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.Remove(filepath.Join(dir, "foo")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, dir, "foo/bar.go", "package foo\n")
		writeTestFile(t, dir, "foo/cache.o", "ignored-obj")
		afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}

		err = RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false)
		if !errors.Is(err, ErrRestorePathBlocked) {
			t.Fatalf("expected ErrRestorePathBlocked, got %v", err)
		}
		// 预检拦截必须发生在修改磁盘之前：foo/bar.go 和 foo/cache.o 均应完好保留
		if got := readTestFile(t, dir, "foo/bar.go"); got != "package foo\n" {
			t.Fatalf("preflight should not have deleted foo/bar.go: %q", got)
		}
		if got := readTestFile(t, dir, "foo/cache.o"); got != "ignored-obj" {
			t.Fatalf("preflight should not have deleted foo/cache.o: %q", got)
		}
	})

	t.Run("file and directory swap without ignored files", func(t *testing.T) {
		dir := initSnapTestRepo(t)
		writeTestFile(t, dir, "swap", "file-content\n")
		beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.Remove(filepath.Join(dir, "swap")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, dir, "swap/nested.txt", "nested\n")
		afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}

		if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false); err != nil {
			t.Fatalf("undo swap failed: %v", err)
		}
		if got := readTestFile(t, dir, "swap"); got != "file-content\n" {
			t.Fatalf("swap = %q, want file-content", got)
		}
		if err := RestoreWorktreeSnapshot(ctx, dir, afterTree, beforeTree, false); err != nil {
			t.Fatalf("redo swap failed: %v", err)
		}
		if got := readTestFile(t, dir, "swap/nested.txt"); got != "nested\n" {
			t.Fatalf("swap/nested.txt = %q, want nested", got)
		}
	})
}

func TestTurnSnapshotSymlinkExecModeAndSymlinkTraversalGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := initSnapTestRepo(t)

	// 准备普通文件与可执行脚本
	writeTestFile(t, dir, "node.txt", "regular\n")
	writeTestFile(t, dir, "run.sh", "#!/bin/sh\necho hi\n")
	if err := os.Chmod(filepath.Join(dir, "run.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 普通文件 <-> 符号链接互换 + 权限位 0644 -> 0755
	if err := os.Remove(filepath.Join(dir, "node.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("keep.txt", filepath.Join(dir, "node.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	afterTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	// Undo 还原普通文件与 0644 权限
	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTree, afterTree, false); err != nil {
		t.Fatalf("undo symlink/mode failed: %v", err)
	}
	info, err := os.Lstat(filepath.Join(dir, "node.txt"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("node.txt should be regular file again, info=%v err=%v", info, err)
	}
	if got := readTestFile(t, dir, "node.txt"); got != "regular\n" {
		t.Fatalf("node.txt = %q, want regular", got)
	}
	shInfo, err := os.Stat(filepath.Join(dir, "run.sh"))
	if err != nil || shInfo.Mode()&0o111 != 0 {
		t.Fatalf("run.sh should be non-executable after undo, mode=%v err=%v", shInfo.Mode(), err)
	}

	// Redo 恢复符号链接与 0755 权限
	if err := RestoreWorktreeSnapshot(ctx, dir, afterTree, beforeTree, false); err != nil {
		t.Fatalf("redo symlink/mode failed: %v", err)
	}
	target, err := os.Readlink(filepath.Join(dir, "node.txt"))
	if err != nil || target != "keep.txt" {
		t.Fatalf("node.txt should be symlink to keep.txt, got %q err=%v", target, err)
	}
	shInfo, err = os.Stat(filepath.Join(dir, "run.sh"))
	if err != nil || shInfo.Mode()&0o111 == 0 {
		t.Fatalf("run.sh should be executable after redo, mode=%v err=%v", shInfo.Mode(), err)
	}

	// 2. 符号链接父目录防穿越删除校验
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(outsideFile, []byte("precious\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := verifyNoSymlinkParent(dir, "escape/victim.txt"); !errors.Is(err, ErrRestorePathBlocked) {
		t.Fatalf("verifyNoSymlinkParent should reject symlink parent, got %v", err)
	}
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "precious\n" {
		t.Fatalf("outside file must remain untouched, got %q err=%v", string(got), err)
	}
}

func TestTurnSnapshotEmptyRepoForcedTrackedIgnoredAndSubmodule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. 无 HEAD commit 的全新空仓库
	emptyRepo := t.TempDir()
	runTestGit(t, emptyRepo, "init", "-b", "main")
	beforeEmpty, err := CaptureWorktreeSnapshot(ctx, emptyRepo)
	if err != nil {
		t.Fatalf("capture empty repo: %v", err)
	}
	writeTestFile(t, emptyRepo, "first.go", "package main\n")
	afterEmpty, err := CaptureWorktreeSnapshot(ctx, emptyRepo)
	if err != nil {
		t.Fatalf("capture empty repo after add: %v", err)
	}
	if err := RestoreWorktreeSnapshot(ctx, emptyRepo, beforeEmpty, afterEmpty, false); err != nil {
		t.Fatalf("undo in unborn repo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(emptyRepo, "first.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first.go should be removed on undo, err=%v", err)
	}
	if err := RestoreWorktreeSnapshot(ctx, emptyRepo, afterEmpty, beforeEmpty, false); err != nil {
		t.Fatalf("redo in unborn repo: %v", err)
	}
	if got := readTestFile(t, emptyRepo, "first.go"); got != "package main\n" {
		t.Fatalf("first.go after redo = %q", got)
	}

	// 2. git add -f 已提交的被忽略文件 + 瞬时 index.lock 退避重试
	dir := initSnapTestRepo(t)
	writeTestFile(t, dir, "build/forced.txt", "tracked-ignored\n")
	runTestGit(t, dir, "add", "-f", "build/forced.txt")
	runTestGit(t, dir, "commit", "-m", "add forced tracked ignored")

	// 模拟短时 index.lock（30ms 后释放），验证退避重试成功而非直接跳过
	lockFile := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lockFile, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlockDone := make(chan struct{})
	go func() {
		defer close(unlockDone)
		time.Sleep(30 * time.Millisecond)
		_ = os.Remove(lockFile)
	}()
	t.Cleanup(func() { <-unlockDone })
	beforeTracked, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatalf("expected transient index.lock backoff to succeed, got %v", err)
	}
	writeTestFile(t, dir, "modify.txt", "v-next\n")
	afterTracked, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := RestoreWorktreeSnapshot(ctx, dir, beforeTracked, afterTracked, false); err != nil {
		t.Fatalf("restore with forced tracked ignored file: %v", err)
	}
	if got := readTestFile(t, dir, "build/forced.txt"); got != "tracked-ignored\n" {
		t.Fatalf("forced tracked ignored file must remain, got %q", got)
	}

	// 3. 嵌套空 Git 仓库（无 commit）优雅跳过，不报内部错
	nestedEmpty := filepath.Join(dir, "nested-empty")
	if err := os.MkdirAll(nestedEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, nestedEmpty, "init", "-b", "main")
	if _, err := CaptureWorktreeSnapshot(ctx, dir); !errors.Is(err, ErrSnapshotSkipped) {
		t.Fatalf("nested unborn git repo should return ErrSnapshotSkipped, got %v", err)
	}
	_ = os.RemoveAll(nestedEmpty)

	// 4. 嵌套有 commit 的子仓库（gitlink 160000）：过滤对称，Undo -> Redo 不误报冲突
	sub := filepath.Join(dir, "subrepo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, sub, "init", "-b", "main")
	runTestGit(t, sub, "config", "user.email", "test@posse.local")
	runTestGit(t, sub, "config", "user.name", "Posse Test")
	writeTestFile(t, sub, "a.txt", "1\n")
	runTestGit(t, sub, "add", "-A")
	runTestGit(t, sub, "commit", "-m", "sub1")

	bSub, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatalf("capture before with nested git repo: %v", err)
	}
	// 同时推进子仓库 commit 和修改主仓库文件
	writeTestFile(t, sub, "a.txt", "2\n")
	runTestGit(t, sub, "add", "-A")
	runTestGit(t, sub, "commit", "-m", "sub2")
	writeTestFile(t, dir, "modify.txt", "main-change\n")

	aSub, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatalf("capture after with nested git repo: %v", err)
	}
	changes, err := DiffSnapshots(ctx, dir, bSub, aSub)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != "modify.txt" {
		t.Fatalf("gitlink 160000 should be filtered out from DiffSnapshots, got %+v", changes)
	}
	if err := RestoreWorktreeSnapshot(ctx, dir, bSub, aSub, false); err != nil {
		t.Fatalf("undo with gitlink change: %v", err)
	}
	// Redo 不应因为子仓库 gitlink 仍停留在 sub2 而误报冲突
	if err := RestoreWorktreeSnapshot(ctx, dir, aSub, bSub, false); err != nil {
		t.Fatalf("redo after undo with gitlink change must not false-conflict: %v", err)
	}
}

func TestTurnSnapshotSameSizeRapidRewriteRacyGit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := initSnapTestRepo(t)
	// 在同一秒内连续将 modify.txt 重写为相同字节长度（3 字节）的新内容，验证绝不被 racy-git stat cache 漏检。
	vals := []string{"v1\n", "v2\n", "v3\n", "v4\n", "v5\n"}
	prevTree, err := CaptureWorktreeSnapshot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(vals); i++ {
		writeTestFile(t, dir, "modify.txt", vals[i])
		nextTree, err := CaptureWorktreeSnapshot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if nextTree == prevTree {
			t.Fatalf("racy-git missed same-size rapid edit #%d (%q)", i, vals[i])
		}
		if err := RestoreWorktreeSnapshot(ctx, dir, prevTree, nextTree, false); err != nil {
			t.Fatalf("undo edit #%d failed: %v", i, err)
		}
		if got := readTestFile(t, dir, "modify.txt"); got != vals[i-1] {
			t.Fatalf("after undo edit #%d got %q, want %q", i, got, vals[i-1])
		}
		if err := RestoreWorktreeSnapshot(ctx, dir, nextTree, prevTree, false); err != nil {
			t.Fatalf("redo edit #%d failed: %v", i, err)
		}
		prevTree = nextTree
	}
}
