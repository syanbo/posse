// Package gitx 调用系统 git，保证行为与命令行一致。
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"posse/internal/spawn"
)

func run(ctx context.Context, dir string, args ...string) (string, error) {
	if ctx.Value(readLimitKey{}) != nil {
		out, err := runRead(ctx, dir, nil, nil, args...)
		return strings.TrimSpace(string(out)), err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// 工作区操作也要连同 Git 子进程一起取消，关闭存储前不能留下仍在执行的脚本。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	var runErr error
	defer func() {
		if (ctx.Err() != nil || runErr != nil) && cmd.Process != nil {
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
	// 禁止 git 弹出交互式凭据提示，否则常驻进程会挂住
	// 窗口从 Posse 终端里拉起时会继承终端的 GIT_TRACE2_EVENT：自己的命令另有记录，不再报给操作记录
	// 输出和报错要按英文解析（shortstat、not fully merged）
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_TRACE2_EVENT=0", "LC_ALL=C")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	rec := traceStart(ctx, dir, args)
	runErr = spawn.Run(ctx, cmd)
	if runErr != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = runErr.Error()
		}
		traceEnd(rec, out.Bytes(), errb.Bytes(), msg, false)
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	traceEnd(rec, out.Bytes(), errb.Bytes(), "", false)
	return strings.TrimSpace(out.String()), nil
}

// TopLevel 返回 dir 所在仓库的根目录；不是 git 仓库时返回空串。
func TopLevel(ctx context.Context, dir string) string {
	out, err := run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return out
}

// CommonDir 返回 dir 所在仓库的公共 .git 目录（绝对路径）：同一仓库的各个 worktree 返回同一个；不是 git 仓库时返回空串。
func CommonDir(ctx context.Context, dir string) string {
	out, err := run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(out); err == nil {
		return r
	}
	return out
}

// PruneWorktrees 清掉目录已经不在的 worktree 记录：不清的话分支还算检出在那里，检出、删除都被挡住。
func PruneWorktrees(ctx context.Context, repo string) error {
	_, err := runRaw(ctx, repo, nil, nil, "worktree", "prune")
	return err
}

// RepairWorktree 修好挪过地方的 worktree 和仓库之间的互相指向：dirs 是挪了的 worktree；
// 不给时是仓库本身挪了，修所有 worktree 指回来的链接。不修的话 git 以为 worktree 没了，prune 会清掉它的记录。
func RepairWorktree(ctx context.Context, repo string, dirs ...string) error {
	_, err := run(ctx, repo, append([]string{"worktree", "repair"}, dirs...)...)
	return err
}

func CurrentBranch(ctx context.Context, dir string) (string, error) {
	return run(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
}

// ResolveBaseRef 规范化新建 worktree 的基准引用：省略、传入 HEAD/@ 或工作树相对引用时，
// 优先返回主仓当前分支名（省略/HEAD/@ 且非游离态），否则在主仓解析为具体提交 SHA，
// 避免在 worktree 里存成相对引用导致 diff/merge 与自身比较恒为 0 或偏移。
func ResolveBaseRef(ctx context.Context, repo, base string) string {
	b := strings.TrimSpace(base)
	if b == "" || b == "HEAD" || b == "@" {
		if cur, err := CurrentBranch(ctx, repo); err == nil && cur != "" && cur != "HEAD" {
			return cur
		}
		if sha, err := run(ctx, repo, "rev-parse", "--verify", "HEAD"); err == nil && sha != "" {
			return sha
		}
		return b
	}
	if isWorktreeRelativeRef(b) {
		if sha, err := run(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", b+"^{commit}"); err == nil && sha != "" {
			return sha
		}
	}
	return b
}

func isWorktreeRelativeRef(ref string) bool {
	if ref == "FETCH_HEAD" || ref == "ORIG_HEAD" || ref == "MERGE_HEAD" {
		return true
	}
	if strings.HasPrefix(ref, "HEAD~") || strings.HasPrefix(ref, "HEAD^") ||
		strings.HasPrefix(ref, "@~") || strings.HasPrefix(ref, "@^") ||
		strings.Contains(ref, "@{") {
		return true
	}
	return false
}

// HeadMatchesRef 报告 dir 当前是否正位于可合入 baseRef 的状态：
//   - 若 dir 检出了分支，必须精确匹配 baseRef；
//   - 若 dir 处于 detached HEAD，则 baseRef 不得是本地分支名（防误合入游离 HEAD 而不推进目标分支），
//     且 baseRef 提交必须是当前游离 HEAD（或其祖先，支持同源多个 worktree 连续合入）。
func HeadMatchesRef(ctx context.Context, dir, baseRef string) (string, bool) {
	cur, err := CurrentBranch(ctx, dir)
	if err != nil {
		return "", false
	}
	if cur != "HEAD" {
		return cur, cur == baseRef
	}
	headSHA, err := run(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil || headSHA == "" {
		return cur, false
	}
	if baseRef == "" || baseRef == "HEAD" || baseRef == "@" || BranchExists(ctx, dir, baseRef) {
		return "detached HEAD (" + shortSHA(headSHA) + ")", false
	}
	if headSHA == baseRef {
		return headSHA, true
	}
	targetSHA, err := run(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", baseRef+"^{commit}")
	if err != nil || targetSHA == "" {
		return "detached HEAD (" + shortSHA(headSHA) + ")", false
	}
	if targetSHA == headSHA {
		return headSHA, true
	}
	if _, err := run(ctx, dir, "merge-base", "--is-ancestor", targetSHA, headSHA); err == nil {
		return headSHA, true
	}
	return "detached HEAD (" + shortSHA(headSHA) + ")", false
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func BranchExists(ctx context.Context, repo, branch string) bool {
	_, err := run(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// AddWorktree 在 dir 新建 worktree：分支不存在时从 base 创建，存在则直接检出。
func AddWorktree(ctx context.Context, repo, dir, branch, base string) error {
	if BranchExists(ctx, repo, branch) {
		_, err := run(ctx, repo, "worktree", "add", dir, branch)
		return err
	}
	args := []string{"worktree", "add", "-b", branch, dir}
	if base != "" {
		args = append(args, base)
	}
	_, err := run(ctx, repo, args...)
	return err
}

func RemoveWorktree(ctx context.Context, repo, dir string, force bool) error {
	args := []string{"worktree", "remove", dir}
	if force {
		args = append(args, "--force")
	}
	_, err := run(ctx, repo, args...)
	return err
}

func DeleteBranch(ctx context.Context, repo, branch string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := run(ctx, repo, "branch", flag, branch)
	return err
}

// CanDeleteBranch 在移除 worktree 前预检分支是否允许删除，避免先删目录再删分支失败而遗留僵尸工作区。
func CanDeleteBranch(ctx context.Context, repo, branch, removingWorktree string, force bool) error {
	if branch == "" || !BranchExists(ctx, repo, branch) {
		return nil
	}
	// 分支若仍在其它 worktree（含主仓）检出，即使 -D 也会失败。
	raw, err := runRaw(ctx, repo, nil, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	remNorm := normalizeWorktreePath(removingWorktree)
	wantField := "branch refs/heads/" + branch
	var curPath string
	for _, field := range strings.Split(string(raw), "\x00") {
		if p, ok := strings.CutPrefix(field, "worktree "); ok {
			curPath = p
		} else if field == wantField && curPath != "" {
			if remNorm == "" || normalizeWorktreePath(curPath) != remNorm {
				return fmt.Errorf("branch %q is checked out at %s", branch, curPath)
			}
		} else if field == "" {
			curPath = ""
		}
	}
	if force {
		return nil
	}
	ref := "refs/heads/" + branch
	// 与 git branch -d 规则严格对齐：若分支配置了可解析的 @{upstream}，仅以该上游为合并基准；否则以主仓 HEAD 为基准。
	if up, err := run(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", branch+"@{upstream}"); err == nil && up != "" {
		if _, err := run(ctx, repo, "merge-base", "--is-ancestor", ref, up); err == nil {
			return nil
		}
		return fmt.Errorf("branch %q is not fully merged to its upstream; pass force to delete it", branch)
	}
	if _, err := run(ctx, repo, "merge-base", "--is-ancestor", ref, "HEAD"); err == nil {
		return nil
	}
	return fmt.Errorf("branch %q is not fully merged; pass force to delete it", branch)
}

func normalizeWorktreePath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	// 叶目录已提前删除时向上回溯最近的已存在祖先解析父级软链（如 macOS /tmp -> /private/tmp）。
	cur := p
	var suffix []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(suffix))
			parts = append(parts, real)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

// Dirty 返回未提交改动（含未跟踪文件）的 porcelain 输出，干净时为空。
func Dirty(ctx context.Context, dir string) (string, error) {
	return run(ctx, dir, "status", "--porcelain")
}

// DirtyTracked 只看已跟踪文件的改动；合并只取已提交的内容，未跟踪文件不影响合并结果。
func DirtyTracked(ctx context.Context, dir string) (string, error) {
	return run(ctx, dir, "status", "--porcelain", "--untracked-files=no")
}

// Changes 是 worktree 相对分叉点的改动，包含未提交的部分。
type Changes struct {
	Commits    int  `json:"commits"` // 分叉点之后的提交数
	Files      int  `json:"files"`
	Insertions int  `json:"insertions"`
	Deletions  int  `json:"deletions"`
	Untracked  int  `json:"untracked"`
	Dirty      bool `json:"dirty"` // 已跟踪文件有未提交的改动
}

// DiffSummary 统计 dir 的 HEAD 和工作区相对 base 分叉点的改动；base 之后新增的提交不算在内。
func DiffSummary(ctx context.Context, dir, base string) (Changes, error) {
	var c Changes
	mb, err := run(ctx, dir, "merge-base", base, "HEAD")
	if err != nil {
		return c, err
	}
	if n, err := run(ctx, dir, "rev-list", "--count", mb+"..HEAD"); err == nil {
		fmt.Sscan(n, &c.Commits)
	}
	stat, err := run(ctx, dir, "diff", "--shortstat", mb)
	if err != nil {
		return c, err
	}
	c.Files, c.Insertions, c.Deletions = parseShortStat(stat)
	// -uall -z 逐个列出未跟踪文件且不做引号转义，避免含中文或换行符的路径被误拆分
	if entries, err := DirtyEntries(ctx, dir); err == nil {
		for _, e := range entries {
			if e.Code == "??" {
				c.Untracked++
			} else {
				c.Dirty = true
			}
		}
	}
	return c, nil
}

// parseShortStat 解析 " 3 files changed, 10 insertions(+), 2 deletions(-)"。
func parseShortStat(s string) (files, ins, del int) {
	for _, part := range strings.Split(s, ",") {
		var n int
		var word string
		if _, err := fmt.Sscan(strings.TrimSpace(part), &n, &word); err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(word, "file"):
			files = n
		case strings.HasPrefix(word, "insertion"):
			ins = n
		case strings.HasPrefix(word, "deletion"):
			del = n
		}
	}
	return
}

// Merge 在 repo 当前分支上以 merge commit 合入 branch；冲突时还原，仓库保持合并前的样子。
func Merge(ctx context.Context, repo, branch string) error {
	_, err := run(ctx, repo, "merge", "--no-ff", "--no-edit", branch)
	if err != nil {
		run(context.WithoutCancel(ctx), repo, "merge", "--abort")
	}
	return err
}

// CheckedOutAt 是 repo 的哪个 worktree（含主 worktree）检出了 branch，没有时为空。
func CheckedOutAt(ctx context.Context, repo, branch string) string {
	out, err := run(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	dir := ""
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			dir = p
		} else if line == "branch refs/heads/"+branch {
			return dir
		}
	}
	return ""
}

// DirtyEntry 是 git status --porcelain=v1 -z -uall 解析出的一条未转义变更记录。
type DirtyEntry struct {
	Code     string // 2 字节 XY 状态码（如 "??"、" M"、"R "）
	Path     string // 相对仓库根的原始路径（不带引号或八进制转义）
	OrigPath string // 重命名或复制时的源路径，其余情况为空
}

// Format 返回适合展示在错误信息里的 porcelain 文本行。
func (e DirtyEntry) Format() string {
	if e.OrigPath != "" {
		return e.Code + " " + e.OrigPath + " -> " + e.Path
	}
	return e.Code + " " + e.Path
}

// DirtyEntries 返回未提交改动（含逐条未跟踪文件）的结构化清单，路径保留原始字节不做引号转义。
func DirtyEntries(ctx context.Context, dir string) ([]DirtyEntry, error) {
	raw, err := runRaw(ctx, dir, nil, nil, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, err
	}
	return parseDirtyEntries(raw), nil
}

func parseDirtyEntries(raw []byte) []DirtyEntry {
	if len(raw) == 0 {
		return nil
	}
	fields := strings.Split(string(raw), "\x00")
	var out []DirtyEntry
	for i := 0; i < len(fields); i++ {
		rec := fields[i]
		if len(rec) < 4 || rec[2] != ' ' {
			continue
		}
		e := DirtyEntry{Code: rec[:2], Path: rec[3:]}
		if e.Code[0] == 'R' || e.Code[0] == 'C' || e.Code[1] == 'R' || e.Code[1] == 'C' {
			if i+1 < len(fields) {
				e.OrigPath = fields[i+1]
				i++
			}
		}
		out = append(out, e)
	}
	return out
}

// UnmergedCommits 返回 target（为空时为 HEAD）相对 base 尚未合入的提交数；无法核实时返回错误。
func UnmergedCommits(ctx context.Context, dir, base, target string) (int, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return 0, fmt.Errorf("base ref required")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		target = "HEAD"
	}
	if strings.HasPrefix(base, "-") || strings.HasPrefix(target, "-") {
		return 0, fmt.Errorf("invalid ref")
	}
	out, err := run(ctx, dir, "rev-list", "--count", base+".."+target, "--")
	if err != nil {
		return 0, err
	}
	var n int
	if _, err := fmt.Sscan(out, &n); err != nil {
		return 0, err
	}
	return n, nil
}
