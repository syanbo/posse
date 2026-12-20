package gitx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	// snapshotDefaultTimeout 限制单次隐式快照命令超时，避免超大或异常仓库拖慢主流程。
	snapshotDefaultTimeout = 10 * time.Second
	// snapshotMaxFiles 限制可做隐式快照的仓库工作区文件数上限（已追踪 + 非忽略未追踪），超限自动跳过。
	snapshotMaxFiles = 50000
)

var (
	// ErrNotGitRepo 表示目标目录不在 Git 工作树内。
	ErrNotGitRepo = errors.New("not a git repository")
	// ErrSnapshotSkipped 表示因仓库正在执行合并/变基、过大或索引繁忙而跳过隐式快照。
	ErrSnapshotSkipped = errors.New("worktree snapshot skipped")
	// ErrSnapshotConflict 表示当前工作区内容与预期快照不一致（存在后续手工或外部改动）。
	ErrSnapshotConflict = errors.New("worktree changed since last turn")
	// ErrSnapshotMissing 表示目标快照树对象在仓库对象库中已不存在或无效。
	ErrSnapshotMissing = errors.New("worktree snapshot is no longer available in this repository")
	// ErrGitOpInProgress 表示仓库正处于 merge/rebase/cherry-pick/revert/bisect 状态。
	ErrGitOpInProgress = errors.New("cannot restore worktree while a Git operation is in progress")
)

// SnapshotFileChange 描述两个工作区快照树之间单个文件的增删改差异。
type SnapshotFileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"` // "A" 新增、"M" 修改、"D" 删除
}

// SnapshotConflictError 在 !force 且当前工作区与预期快照不一致时返回，携带差异文件列表。
type SnapshotConflictError struct {
	ExpectedTree string
	CurrentTree  string
	Changes      []SnapshotFileChange
}

func (e *SnapshotConflictError) Error() string {
	if len(e.Changes) > 0 {
		return fmt.Sprintf("worktree was modified after the last turn (%d file(s)); force restore will overwrite your manual edits", len(e.Changes))
	}
	return "worktree was modified after the last turn; force restore will overwrite your manual edits"
}

func (e *SnapshotConflictError) Is(target error) bool {
	return target == ErrSnapshotConflict
}

// snapshotEnv 生成无交互、无 trace2 污染、可选替换 GIT_INDEX_FILE 的子进程环境变量。
func snapshotEnv(base []string, indexFile string) []string {
	out := make([]string, 0, len(base)+5)
	for _, kv := range base {
		if strings.HasPrefix(kv, "GIT_INDEX_FILE=") ||
			strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") ||
			strings.HasPrefix(kv, "GIT_OPTIONAL_LOCKS=") ||
			strings.HasPrefix(kv, "GIT_TRACE2_EVENT=") ||
			strings.HasPrefix(kv, "LC_ALL=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_TRACE2_EVENT=0", "LC_ALL=C")
	if indexFile != "" {
		out = append(out, "GIT_INDEX_FILE="+indexFile)
	}
	return out
}

func snapshotContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, snapshotDefaultTimeout)
}

func runSnapGit(ctx context.Context, dir, indexFile string, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := snapshotContext(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = time.Second
	cmd.Env = snapshotEnv(os.Environ(), indexFile)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if (ctx.Err() != nil || err != nil) && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), &Error{Args: args, Msg: msg}
	}
	return out.Bytes(), nil
}

// resolveSnapshotRepo 解析 dir 对应的 Git 工作树根目录与 .git 目录；非工作树返回 ErrNotGitRepo。
func resolveSnapshotRepo(ctx context.Context, dir string) (topLevel, gitDir string, err error) {
	if dir == "" {
		return "", "", ErrNotGitRepo
	}
	if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
		return "", "", ErrNotGitRepo
	}
	out, err := runSnapGit(ctx, dir, "", nil, "rev-parse", "--is-inside-work-tree", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return "", "", ErrNotGitRepo
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "true" {
		return "", "", ErrNotGitRepo
	}
	topLevel = strings.TrimSpace(lines[1])
	gitDir = strings.TrimSpace(lines[2])
	if topLevel == "" || gitDir == "" {
		return "", "", ErrNotGitRepo
	}
	return topLevel, gitDir, nil
}

// SnapshotRepoRoot 返回 dir 所属单仓库的工作树根目录；非 Git 目录返回空串。
func SnapshotRepoRoot(ctx context.Context, dir string) string {
	top, _, err := resolveSnapshotRepo(ctx, dir)
	if err != nil {
		return ""
	}
	return top
}

// hasOngoingGitOp 检查 .git 目录下是否存在正在进行的合并、变基、遴选、回退或二分操作。
func hasOngoingGitOp(gitDir string) bool {
	markers := []string{
		"MERGE_HEAD",
		"REBASE_HEAD",
		"CHERRY_PICK_HEAD",
		"REVERT_HEAD",
		"BISECT_LOG",
		"rebase-merge",
		"rebase-apply",
	}
	for _, m := range markers {
		if _, err := os.Stat(filepath.Join(gitDir, m)); err == nil {
			return true
		}
	}
	return false
}

// checkSnapshotFileLimit 流式检查工作区非忽略文件总数是否超过阈值，超限时提前中止子进程防止大仓库卡顿。
func checkSnapshotFileLimit(ctx context.Context, topLevel string, limit int) error {
	ctx, cancel := snapshotContext(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Dir = topLevel
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = time.Second
	cmd.Env = snapshotEnv(os.Environ(), "")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ErrSnapshotSkipped
	}
	if err := cmd.Start(); err != nil {
		return ErrSnapshotSkipped
	}
	count := 0
	exceeded := false
	reader := bufio.NewReaderSize(stdout, 32*1024)
	for {
		_, rerr := reader.ReadSlice(0)
		if rerr == nil {
			count++
			if count > limit {
				exceeded = true
				break
			}
			continue
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			// 超长路径继续读完当前条目直至 NUL
			continue
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		break
	}
	if exceeded {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		_ = cmd.Wait()
		return ErrSnapshotSkipped
	}
	if err := cmd.Wait(); err != nil {
		return ErrSnapshotSkipped
	}
	return nil
}

// copyRealIndex 只读复制真实 .git/index 到临时索引路径，以复用 stat 缓存并保留已强行跟踪的被忽略文件；
// 全程不写真实索引。若不存在真实索引或正在被锁，跳过复制并返回是否已复制。
func copyRealIndex(gitDir, tmpIdx string) (copied bool, locked bool) {
	if _, err := os.Stat(filepath.Join(gitDir, "index.lock")); err == nil {
		return false, true
	}
	src, err := os.Open(filepath.Join(gitDir, "index"))
	if err != nil {
		return false, false
	}
	defer src.Close()
	dst, err := os.OpenFile(tmpIdx, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return false, false
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmpIdx)
		return false, false
	}
	return true, false
}

// CaptureWorktreeSnapshot 使用独立临时 GIT_INDEX_FILE 捕获工作区完整快照树 SHA：
// 包含已修改、已删除与新建未追踪（非 .gitignore）文件，绝不修改真实 .git/index、git stash 或 HEAD。
func CaptureWorktreeSnapshot(ctx context.Context, dir string) (string, error) {
	return captureWorktreeSnapshotWithLimit(ctx, dir, snapshotMaxFiles)
}

func captureWorktreeSnapshotWithLimit(ctx context.Context, dir string, maxFiles int) (string, error) {
	topLevel, gitDir, err := resolveSnapshotRepo(ctx, dir)
	if err != nil {
		return "", err
	}
	if hasOngoingGitOp(gitDir) {
		return "", ErrSnapshotSkipped
	}
	if maxFiles > 0 {
		if err := checkSnapshotFileLimit(ctx, topLevel, maxFiles); err != nil {
			return "", err
		}
	}
	tmpDir, err := os.MkdirTemp("", "posse-turn-snap-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	tmpIdx := filepath.Join(tmpDir, "index")

	copied, locked := copyRealIndex(gitDir, tmpIdx)
	if locked {
		return "", ErrSnapshotSkipped
	}

	if _, err := runSnapGit(ctx, topLevel, tmpIdx, nil, "add", "-A", "--", "."); err != nil {
		if copied {
			// 若只读复制的索引恰好遇到并发写入或异常，清空临时索引重试一次，仍绝不触碰真实索引。
			_ = os.Remove(tmpIdx)
			if _, err2 := runSnapGit(ctx, topLevel, tmpIdx, nil, "add", "-A", "--", "."); err2 != nil {
				return "", err2
			}
		} else {
			return "", err
		}
	}

	out, err := runSnapGit(ctx, topLevel, tmpIdx, nil, "write-tree")
	if err != nil {
		// 若存在未解决冲突条目导致 write-tree 无法生成树，优雅跳过。
		if strings.Contains(err.Error(), "unmerged") {
			return "", ErrSnapshotSkipped
		}
		return "", err
	}
	tree := strings.TrimSpace(string(out))
	if !isValidObjectHash(tree) {
		return "", fmt.Errorf("unexpected git write-tree output: %q", tree)
	}
	return tree, nil
}

func isValidObjectHash(h string) bool {
	if len(h) != 40 && len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

type rawTreeDiff struct {
	oldMode string
	newMode string
	status  string // "A", "M", "D", "T"
	path    string
}

func diffTreesRaw(ctx context.Context, topLevel, fromTree, toTree string) ([]rawTreeDiff, error) {
	if fromTree == "" || toTree == "" || fromTree == toTree {
		return nil, nil
	}
	out, err := runSnapGit(ctx, topLevel, "", nil, "diff-tree", "-r", "--no-renames", "--raw", "-z", fromTree, toTree)
	if err != nil {
		return nil, err
	}
	return parseRawDiffTree(out), nil
}

// parseRawDiffTree 解析 `git diff-tree -r --no-renames --raw -z` 输出：
// 每条格式为 ":<oldMode> <newMode> <oldSHA> <newSHA> <status>\x00<path>\x00"。
func parseRawDiffTree(out []byte) []rawTreeDiff {
	if len(out) == 0 {
		return nil
	}
	parts := bytes.Split(out, []byte{0})
	var res []rawTreeDiff
	for i := 0; i+1 < len(parts); i += 2 {
		meta := string(parts[i])
		path := string(parts[i+1])
		if path == "" || !strings.HasPrefix(meta, ":") {
			continue
		}
		fields := strings.Fields(meta[1:])
		if len(fields) < 5 {
			continue
		}
		st := fields[4]
		if len(st) > 1 {
			st = st[:1]
		}
		res = append(res, rawTreeDiff{
			oldMode: fields[0],
			newMode: fields[1],
			status:  st,
			path:    path,
		})
	}
	return res
}

// DiffSnapshots 汇总两个工作区快照树之间的增/删/改文件列表。
func DiffSnapshots(ctx context.Context, dir, beforeTree, afterTree string) ([]SnapshotFileChange, error) {
	if beforeTree == "" || afterTree == "" || beforeTree == afterTree {
		return nil, nil
	}
	topLevel, _, err := resolveSnapshotRepo(ctx, dir)
	if err != nil {
		return nil, err
	}
	raw, err := diffTreesRaw(ctx, topLevel, beforeTree, afterTree)
	if err != nil {
		return nil, err
	}
	changes := make([]SnapshotFileChange, 0, len(raw))
	for _, item := range raw {
		status := item.status
		switch status {
		case "A", "D", "M":
		case "T":
			status = "M"
		default:
			status = "M"
		}
		changes = append(changes, SnapshotFileChange{
			Path:   item.path,
			Status: status,
		})
	}
	return changes, nil
}

// RestoreWorktreeSnapshot 将工作区精确恢复到 targetTree 对应的文件状态：
// - 若 !force 且 expectedCurrentTree 非空，先校验当前工作区快照是否仍等于 expectedCurrentTree，不一致则返回 *SnapshotConflictError。
// - 仅对当前快照与 targetTree 存在差异的非 gitignored 路径执行删除/检出，绝不误删 .gitignore 忽略的文件，也绝不修改真实 .git/index 或 git stash。
func RestoreWorktreeSnapshot(ctx context.Context, dir, targetTree, expectedCurrentTree string, force bool) error {
	topLevel, gitDir, err := resolveSnapshotRepo(ctx, dir)
	if err != nil {
		return err
	}
	if hasOngoingGitOp(gitDir) {
		return ErrGitOpInProgress
	}
	if !isValidObjectHash(targetTree) {
		return ErrSnapshotMissing
	}
	typeOut, err := runSnapGit(ctx, topLevel, "", nil, "cat-file", "-t", targetTree)
	if err != nil || strings.TrimSpace(string(typeOut)) != "tree" {
		return ErrSnapshotMissing
	}

	currentTree, err := CaptureWorktreeSnapshot(ctx, topLevel)
	if err != nil {
		return err
	}
	if !force && expectedCurrentTree != "" && currentTree != expectedCurrentTree {
		changes, _ := DiffSnapshots(ctx, topLevel, expectedCurrentTree, currentTree)
		return &SnapshotConflictError{
			ExpectedTree: expectedCurrentTree,
			CurrentTree:  currentTree,
			Changes:      changes,
		}
	}
	if currentTree == targetTree {
		return nil
	}

	diffs, err := diffTreesRaw(ctx, topLevel, currentTree, targetTree)
	if err != nil {
		return err
	}
	if len(diffs) == 0 {
		return nil
	}

	var toRemove []string
	var toCheckout []string
	for _, d := range diffs {
		// 跳过子模块 gitlink 条目，防止误删或破坏嵌套仓库目录。
		if d.oldMode == "160000" || d.newMode == "160000" {
			continue
		}
		if !isSafeWorktreeRelPath(d.path) {
			continue
		}
		switch d.status {
		case "D":
			toRemove = append(toRemove, d.path)
		case "T":
			// 文件类型变更（如普通文件与符号链接互换）先删除旧节点再检出目标节点。
			toRemove = append(toRemove, d.path)
			toCheckout = append(toCheckout, d.path)
		case "A", "M":
			toCheckout = append(toCheckout, d.path)
		}
	}

	// 1. 先移除在 targetTree 中不存在的新增文件（或类型变化节点），并清理因此变空的父目录。
	// 因 currentTree 严格排除 .gitignore 忽略文件，toRemove 中不会出现被忽略文件；os.Remove 也绝不删非空目录。
	for _, rel := range toRemove {
		abs := filepath.Join(topLevel, filepath.FromSlash(rel))
		if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", rel, err)
		}
		pruneEmptyParents(topLevel, filepath.Dir(abs))
	}

	// 2. 通过独立临时 GIT_INDEX_FILE 从 targetTree 检出需要恢复/新增的文件，绝不触碰真实 .git/index。
	if len(toCheckout) > 0 {
		tmpDir, err := os.MkdirTemp("", "posse-turn-restore-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpDir)
		tmpIdx := filepath.Join(tmpDir, "index")

		if _, err := runSnapGit(ctx, topLevel, tmpIdx, nil, "read-tree", targetTree); err != nil {
			return err
		}
		slices.Sort(toCheckout)
		var stdin bytes.Buffer
		for _, p := range toCheckout {
			stdin.WriteString(p)
			stdin.WriteByte(0)
		}
		if _, err := runSnapGit(ctx, topLevel, tmpIdx, stdin.Bytes(), "checkout-index", "-f", "--stdin", "-z"); err != nil {
			return err
		}
	}
	return nil
}

func isSafeWorktreeRelPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, 0) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	if clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return false
	}
	return true
}

func pruneEmptyParents(topLevel, dir string) {
	topClean := filepath.Clean(topLevel)
	cur := filepath.Clean(dir)
	for cur != topClean && cur != "." && cur != string(filepath.Separator) {
		rel, err := filepath.Rel(topClean, cur)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return
		}
		if err := os.Remove(cur); err != nil {
			// 非空目录（可能含未变文件或 .gitignore 忽略文件）直接停止向上清理。
			return
		}
		cur = filepath.Dir(cur)
	}
}
