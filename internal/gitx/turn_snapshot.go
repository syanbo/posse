package gitx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"posse/internal/spawn"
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
	// ErrRestorePathBlocked 表示磁盘上存在含忽略文件的同名目录或类型冲突节点，无法在不破坏未追踪/忽略内容的前提下恢复。
	ErrRestorePathBlocked = errors.New("cannot restore worktree path due to conflicting file or directory")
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
		return fmt.Sprintf("worktree was modified after the last turn (%d file(s))", len(e.Changes))
	}
	return "worktree was modified after the last turn"
}

func (e *SnapshotConflictError) Is(target error) bool {
	return target == ErrSnapshotConflict
}

// RestorePathBlockedError 在恢复前预检发现磁盘节点阻塞（如同名目录下存在被忽略文件、或符号链接父目录）时返回。
type RestorePathBlockedError struct {
	Path string
}

func (e *RestorePathBlockedError) Error() string {
	return fmt.Sprintf("cannot restore %s because a conflicting file or directory exists", e.Path)
}

func (e *RestorePathBlockedError) Is(target error) bool {
	return target == ErrRestorePathBlocked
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

// snapshotContext 始终将单条 Git 命令超时收紧到 snapshotDefaultTimeout 以内，
// 避免经 desktop.call 继承 10 分钟长 deadline 导致异常仓库长期卡锁。
func snapshotContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if dl, hasDeadline := ctx.Deadline(); hasDeadline && time.Until(dl) <= snapshotDefaultTimeout {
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
	err := spawn.Run(ctx, cmd)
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
// 全程不写真实索引。检测到瞬时 index.lock 时做短退避重试，避免偶发并发锁丢失整轮快照。
func copyRealIndex(ctx context.Context, gitDir, tmpIdx string) (copied bool, locked bool) {
	lockPath := filepath.Join(gitDir, "index.lock")
	backoffs := []time.Duration{15 * time.Millisecond, 35 * time.Millisecond, 75 * time.Millisecond}
	for i := 0; i <= len(backoffs); i++ {
		if _, err := os.Stat(lockPath); err != nil {
			break
		}
		if i == len(backoffs) {
			return false, true
		}
		select {
		case <-ctx.Done():
			return false, true
		case <-time.After(backoffs[i]):
		}
	}
	src, err := os.Open(filepath.Join(gitDir, "index"))
	if err != nil {
		return false, false
	}
	defer src.Close()
	srcInfo, statErr := src.Stat()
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
	// 必须保留真实 .git/index 的原始 mtime；否则新创建临时索引更新的 mtime 会绕过 Git 的 racy-git 检测，
	// 导致同一秒内修改的同字节数文件跳过重新 hash。
	if statErr == nil {
		_ = os.Chtimes(tmpIdx, srcInfo.ModTime(), srcInfo.ModTime())
	} else {
		_ = os.Chtimes(tmpIdx, time.Unix(0, 0), time.Unix(0, 0))
	}
	return true, false
}

// seedTempIndexFromHEAD 在未能复制真实索引时，若仓库存在 HEAD 提交则先以 HEAD 初始化临时索引，
// 确保通过 `git add -f` 已提交追踪的被忽略文件不会在空索引重建时被遗漏。
func seedTempIndexFromHEAD(ctx context.Context, topLevel, tmpIdx string) {
	if _, err := runSnapGit(ctx, topLevel, "", nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return
	}
	_, _ = runSnapGit(ctx, topLevel, tmpIdx, nil, "read-tree", "HEAD")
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

	copied, locked := copyRealIndex(ctx, gitDir, tmpIdx)
	if locked {
		return "", ErrSnapshotSkipped
	}
	if !copied {
		seedTempIndexFromHEAD(ctx, topLevel, tmpIdx)
	}

	addWorktree := func() error {
		_, aerr := runSnapGit(ctx, topLevel, tmpIdx, nil, "add", "-A", "--", ".")
		if aerr != nil && strings.Contains(aerr.Error(), "does not have a commit checked out") {
			// 存在未忽略且尚无 commit 的嵌套空 Git 仓库时优雅跳过，避免误报内部错误。
			return ErrSnapshotSkipped
		}
		return aerr
	}

	if err := addWorktree(); err != nil {
		if copied && !errors.Is(err, ErrSnapshotSkipped) {
			// 若只读复制的索引恰好遇到并发写入或异常，清空临时索引并以 HEAD 兜底重试，仍绝不触碰真实索引。
			_ = os.Remove(tmpIdx)
			seedTempIndexFromHEAD(ctx, topLevel, tmpIdx)
			if err2 := addWorktree(); err2 != nil {
				return "", err2
			}
		} else {
			return "", err
		}
	}

	out, err := runSnapGit(ctx, topLevel, tmpIdx, nil, "write-tree")
	if err != nil {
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

// diffTreesRaw 比较两棵快照树的实质文件差异，统一过滤子模块 gitlink（mode 160000），
// 保证 DiffSnapshots、冲突检测与 RestoreWorktreeSnapshot 对子模块语义完全一致。
func diffTreesRaw(ctx context.Context, topLevel, fromTree, toTree string) ([]rawTreeDiff, error) {
	if fromTree == "" || toTree == "" || fromTree == toTree {
		return nil, nil
	}
	out, err := runSnapGit(ctx, topLevel, "", nil, "diff-tree", "-r", "--no-renames", "--raw", "-z", fromTree, toTree)
	if err != nil {
		return nil, err
	}
	all := parseRawDiffTree(out)
	filtered := all[:0]
	for _, item := range all {
		if item.oldMode == "160000" || item.newMode == "160000" {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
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

func rawDiffsToChanges(raw []rawTreeDiff) []SnapshotFileChange {
	if len(raw) == 0 {
		return nil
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
	return changes
}

// DiffSnapshots 汇总两个工作区快照树之间的增/删/改文件列表（自动过滤子模块 gitlink）。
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
	return rawDiffsToChanges(raw), nil
}

func isGitignoreRelPath(rel string) bool {
	return rel == ".gitignore" || strings.HasSuffix(rel, "/.gitignore")
}

// RestoreWorktreeSnapshot 将工作区精确恢复到 targetTree 对应的文件状态：
// - 若 !force 且 expectedCurrentTree 非空，先校验当前工作区快照与 expectedCurrentTree 是否存在实质文件差异，不一致则返回 *SnapshotConflictError。
// - 动手改盘前对所有目标路径执行类型/符号链接/同名目录预检，避免半途失败损坏工作区。
// - 若两棵树间包含 .gitignore 变更，先恢复 .gitignore 再剔除目标规则下被忽略的未追踪待删文件，绝不误删磁盘原有被忽略文件。
// - 全程使用独立临时 GIT_INDEX_FILE，绝不修改真实 .git/index 或 git stash。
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
		conflictRaw, derr := diffTreesRaw(ctx, topLevel, expectedCurrentTree, currentTree)
		if derr == nil && len(conflictRaw) > 0 {
			return &SnapshotConflictError{
				ExpectedTree: expectedCurrentTree,
				CurrentTree:  currentTree,
				Changes:      rawDiffsToChanges(conflictRaw),
			}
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
	var toRemoveTypeChange []string
	var toCheckout []string
	gitignoreChanged := false

	for _, d := range diffs {
		if !isSafeWorktreeRelPath(d.path) {
			continue
		}
		if isGitignoreRelPath(d.path) {
			gitignoreChanged = true
		}
		switch d.status {
		case "D":
			toRemove = append(toRemove, d.path)
		case "T":
			// 文件类型变更（如普通文件与符号链接互换）必须先删旧节点再检出目标节点。
			toRemoveTypeChange = append(toRemoveTypeChange, d.path)
			toCheckout = append(toCheckout, d.path)
		case "A", "M":
			toCheckout = append(toCheckout, d.path)
		}
	}

	allRemovals := append(slices.Clone(toRemove), toRemoveTypeChange...)

	// 0. 写盘前预检：校验父路径非符号链接、检查同名目录（D-F 冲突）是否可安全清空，避免改一半报错。
	cleanableDirs, err := preflightRestorePaths(topLevel, allRemovals, toCheckout)
	if err != nil {
		return err
	}

	// 准备独立临时 GIT_INDEX_FILE（若存在需要检出的文件）
	var tmpIdx string
	if len(toCheckout) > 0 {
		tmpDir, err := os.MkdirTemp("", "posse-turn-restore-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpDir)
		tmpIdx = filepath.Join(tmpDir, "index")
		if _, err := runSnapGit(ctx, topLevel, tmpIdx, nil, "read-tree", targetTree); err != nil {
			return err
		}
	}

	// 1. 若 .gitignore 本身在两棵快照树间有变更，先恢复 .gitignore，再过滤掉在目标规则下被忽略的未追踪待删文件，
	//    防止本轮误删/改坏 .gitignore 后执行撤回时物理删除用户原有的 .env 等被忽略文件。
	if gitignoreChanged {
		var remainRemove []string
		for _, rel := range toRemove {
			if isGitignoreRelPath(rel) {
				if err := removeWorktreeFile(topLevel, rel); err != nil {
					return err
				}
				continue
			}
			remainRemove = append(remainRemove, rel)
		}
		toRemove = remainRemove

		var giCheckout, remainCheckout []string
		for _, rel := range toCheckout {
			if isGitignoreRelPath(rel) {
				giCheckout = append(giCheckout, rel)
			} else {
				remainCheckout = append(remainCheckout, rel)
			}
		}
		if len(giCheckout) > 0 {
			if err := checkoutFromTempIndex(ctx, topLevel, tmpIdx, giCheckout); err != nil {
				return err
			}
		}
		toCheckout = remainCheckout

		if len(toRemove) > 0 {
			toRemove = filterOutTargetIgnoredUntracked(ctx, topLevel, toRemove)
		}
	}

	// 2. 移除新增文件与类型变更旧节点，并清理变空的父目录。
	for _, rel := range toRemove {
		if err := removeWorktreeFile(topLevel, rel); err != nil {
			return err
		}
	}
	for _, rel := range toRemoveTypeChange {
		if err := removeWorktreeFile(topLevel, rel); err != nil {
			return err
		}
	}

	// 3. 清理预检确认可安全移除的同名空目录树（如本轮删文件后新建空目录 foo/sub/，撤回需恢复文件 foo）。
	for _, dirRel := range cleanableDirs {
		if err := removeEmptyDirTree(topLevel, dirRel); err != nil {
			return err
		}
	}

	// 4. 从独立临时索引检出需要恢复/新增的文件，全程不触碰真实 .git/index。
	if len(toCheckout) > 0 {
		if err := checkoutFromTempIndex(ctx, topLevel, tmpIdx, toCheckout); err != nil {
			return err
		}
	}
	return nil
}

func checkoutFromTempIndex(ctx context.Context, topLevel, tmpIdx string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	var stdin bytes.Buffer
	for _, p := range sorted {
		stdin.WriteString(p)
		stdin.WriteByte(0)
	}
	_, err := runSnapGit(ctx, topLevel, tmpIdx, stdin.Bytes(), "checkout-index", "-f", "--stdin", "-z")
	return err
}

func removeWorktreeFile(topLevel, rel string) error {
	if err := verifyNoSymlinkParent(topLevel, rel); err != nil {
		return err
	}
	abs := filepath.Join(topLevel, filepath.FromSlash(rel))
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", rel, err)
	}
	pruneEmptyParents(topLevel, filepath.Dir(abs))
	return nil
}

// filterOutTargetIgnoredUntracked 在目标 .gitignore 已恢复到工作区后，剔除未在真实索引追踪且被目标规则忽略的待删文件。
func filterOutTargetIgnoredUntracked(ctx context.Context, topLevel string, candidates []string) []string {
	tracked := map[string]bool{}
	if out, err := runSnapGit(ctx, topLevel, "", nil, "ls-files", "-z"); err == nil {
		for _, p := range bytes.Split(out, []byte{0}) {
			if len(p) > 0 {
				tracked[string(p)] = true
			}
		}
	}
	var untracked []string
	for _, rel := range candidates {
		if !tracked[rel] {
			untracked = append(untracked, rel)
		}
	}
	if len(untracked) == 0 {
		return candidates
	}
	var stdin bytes.Buffer
	for _, rel := range untracked {
		stdin.WriteString(rel)
		stdin.WriteByte(0)
	}
	// git check-ignore 命中返回 0、无命中返回 1，两种情况下 stdout 都精确列出被忽略路径。
	out, _ := runSnapGit(ctx, topLevel, "", stdin.Bytes(), "check-ignore", "--no-index", "-z", "--stdin")
	ignored := map[string]bool{}
	for _, p := range bytes.Split(out, []byte{0}) {
		if len(p) > 0 {
			ignored[string(p)] = true
		}
	}
	if len(ignored) == 0 {
		return candidates
	}
	kept := make([]string, 0, len(candidates))
	for _, rel := range candidates {
		if !ignored[rel] {
			kept = append(kept, rel)
		}
	}
	return kept
}

// preflightRestorePaths 在修改磁盘前统一预检：
// 1. 待删除路径的所有父目录必须均为真实目录（杜绝符号链接穿越删除）；
// 2. 待检出路径若在磁盘上为同名目录，必须仅包含空目录与即将删除的文件（若含忽略文件则立即阻断，绝不半途删文件）；
// 3. 待检出路径的祖先分量若为文件/符号链接且不在待删集合中，立即阻断。
func preflightRestorePaths(topLevel string, allRemovals, toCheckout []string) ([]string, error) {
	removeSet := make(map[string]bool, len(allRemovals))
	for _, rel := range allRemovals {
		if err := verifyNoSymlinkParent(topLevel, rel); err != nil {
			return nil, err
		}
		removeSet[rel] = true
	}

	var cleanableDirs []string
	seenDir := map[string]bool{}

	for _, rel := range toCheckout {
		// 检查祖先分量不能被未待删的文件/符号链接阻挡
		parts := strings.Split(rel, "/")
		for i := 1; i < len(parts); i++ {
			ancRel := strings.Join(parts[:i], "/")
			ancAbs := filepath.Join(topLevel, filepath.FromSlash(ancRel))
			info, err := os.Lstat(ancAbs)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					break
				}
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				if !removeSet[ancRel] {
					return nil, &RestorePathBlockedError{Path: ancRel}
				}
			}
		}

		// 检查目标文件位置本身是否为磁盘上的同名目录（D-F 冲突）
		abs := filepath.Join(topLevel, filepath.FromSlash(rel))
		info, err := os.Lstat(abs)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return nil, err
		}
		if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			if !dirContainsOnlyRemovable(topLevel, abs, removeSet) {
				return nil, &RestorePathBlockedError{Path: rel}
			}
			if !seenDir[rel] {
				seenDir[rel] = true
				cleanableDirs = append(cleanableDirs, rel)
			}
		}
	}
	return cleanableDirs, nil
}

// verifyNoSymlinkParent 从 topLevel 逐级 Lstat 校验 rel 的所有父目录分量均为真实目录，拒绝符号链接穿越。
func verifyNoSymlinkParent(topLevel, rel string) error {
	parts := strings.Split(rel, "/")
	cur := topLevel
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return &RestorePathBlockedError{Path: strings.Join(parts[:i+1], "/")}
		}
	}
	return nil
}

// dirContainsOnlyRemovable 检查目录 abs 下是否仅包含空目录或 removeSet 中计划移除的文件。
func dirContainsOnlyRemovable(topLevel, dirAbs string, removeSet map[string]bool) bool {
	ok := true
	err := filepath.WalkDir(dirAbs, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			ok = false
			return fs.SkipAll
		}
		if path == dirAbs {
			return nil
		}
		if d.Type()&os.ModeSymlink == 0 && d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(topLevel, path)
		if rerr != nil {
			ok = false
			return fs.SkipAll
		}
		if !removeSet[filepath.ToSlash(rel)] {
			ok = false
			return fs.SkipAll
		}
		return nil
	})
	return err == nil && ok
}

// removeEmptyDirTree 自底向上移除全为空目录的子树，若遇到任何非空目录立即报错绝不强删文件。
func removeEmptyDirTree(topLevel, dirRel string) error {
	if err := verifyNoSymlinkParent(topLevel, dirRel); err != nil {
		return err
	}
	rootAbs := filepath.Join(topLevel, filepath.FromSlash(dirRel))
	info, err := os.Lstat(rootAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	var dirs []string
	if err := filepath.WalkDir(rootAbs, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.Type()&os.ModeSymlink == 0 && d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		return &RestorePathBlockedError{Path: dirRel}
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Remove(dirs[i]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return &RestorePathBlockedError{Path: dirRel}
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
