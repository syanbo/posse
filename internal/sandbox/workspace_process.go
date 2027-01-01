package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"posse/internal/agent"
)

// WorkspaceProcessSpec 描述工作区沙箱档（skip/ask + sandbox=workspace）下
// 对 Claude / Antigravity 整进程施加操作系统级写隔离所需的参数。
// 与只读沙箱（Spec）不同：工作区进程需要连模型 API、连 possed.sock 并维护自身会话日志，
// 因此核心边界是全盘默认禁写 + 精确放行工作区与受控运行时子目录 + 二次禁写持久化提权点。
type WorkspaceProcessSpec struct {
	Agent           string   // "claude" 或 "antigravity"
	Home            string   // 宿主机用户主目录
	PosseHome       string   // Posse 数据目录（默认 ~/.posse，严格禁写）
	WorkspaceDir    string   // 当前工作区根目录（可写）
	ScratchDir      string   // 本终端独占临时目录（TMPDIR / shell 与构建缓存落点，替代放行整个 /tmp）
	ExtraWriteRoots []string // 额外受控可写目录（如项目 .posse 笔记目录）
	DenyWrite       []string // 额外显式禁写路径
}

// SupportsWorkspaceProcessAgent 报告该引擎是否由 Posse 外层工作区进程沙箱包裹。
// Codex 使用自身原生 -s workspace-write Seatbelt，不重复包裹。
func SupportsWorkspaceProcessAgent(agentName string) bool {
	switch agent.NormalizeName(agentName) {
	case "claude", "antigravity":
		return true
	default:
		return false
	}
}

// ResolveGitWorktreeWritePaths 在 wsDir 是 git worktree（.git 为指向 worktrees/<name> 的普通文件）时，
// 返回 git commit / add / branch 等正常操作所需的最小可写元数据目录与文件（绝不包含 hooks 或 config）。
// 若 .git 文件指向伪造目录或敏感目录，一律忽略（fail-closed）。
func ResolveGitWorktreeWritePaths(wsDir, home string) (subpaths []string, literals []string) {
	wsReal, err := ResolveRealPath(wsDir)
	if err != nil {
		return nil, nil
	}
	dotGit := filepath.Join(wsReal, ".git")
	fi, err := os.Lstat(dotGit)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, nil
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil || len(raw) == 0 || len(raw) > 4096 {
		return nil, nil
	}
	line := strings.TrimSpace(string(raw))
	const prefix = "gitdir:"
	if !strings.HasPrefix(strings.ToLower(line), prefix) {
		return nil, nil
	}
	gitDirRaw := strings.TrimSpace(line[len(prefix):])
	if gitDirRaw == "" {
		return nil, nil
	}
	if !filepath.IsAbs(gitDirRaw) {
		gitDirRaw = filepath.Join(wsReal, gitDirRaw)
	}
	gitDir, err := ResolveRealPath(gitDirRaw)
	if err != nil {
		return nil, nil
	}
	if !isPlausibleGitWorktreeDir(gitDir, home) {
		return nil, nil
	}
	commonRawBytes, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil || len(commonRawBytes) == 0 || len(commonRawBytes) > 4096 {
		return nil, nil
	}
	commonRaw := strings.TrimSpace(string(commonRawBytes))
	if !filepath.IsAbs(commonRaw) {
		commonRaw = filepath.Join(gitDir, commonRaw)
	}
	commonDir, err := ResolveRealPath(commonRaw)
	if err != nil {
		return nil, nil
	}
	if !isPlausibleGitCommonDir(commonDir, home) {
		return nil, nil
	}
	// gitDir 必须是 commonDir/worktrees/<name> 的直接子目录，防伪造 .git 文件把任意目录放进写白名单。
	wtParent := filepath.Join(commonDir, "worktrees")
	if filepath.Dir(gitDir) != wtParent {
		return nil, nil
	}

	subpaths = append(subpaths,
		gitDir,
		filepath.Join(commonDir, "objects"),
		filepath.Join(commonDir, "refs"),
		filepath.Join(commonDir, "logs"),
	)
	literals = append(literals,
		filepath.Join(commonDir, "packed-refs"),
		filepath.Join(commonDir, "packed-refs.lock"),
		filepath.Join(commonDir, "FETCH_HEAD"),
		filepath.Join(commonDir, "ORIG_HEAD"),
	)
	return subpaths, literals
}

func isPlausibleGitWorktreeDir(dir, home string) bool {
	if isUnderProtectedBase(dir, home) {
		return false
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "commondir")); err != nil {
		return false
	}
	return true
}

func isPlausibleGitCommonDir(dir, home string) bool {
	if isUnderProtectedBase(dir, home) {
		return false
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if st, err := os.Stat(filepath.Join(dir, "objects")); err != nil || !st.IsDir() {
		return false
	}
	return true
}

func isUnderProtectedBase(target, home string) bool {
	if strings.TrimSpace(home) == "" {
		return false
	}
	realHome, err := ResolveRealPath(home)
	if err != nil {
		return true
	}
	if target == realHome || target == "/" {
		return true
	}
	for _, rel := range []string{".ssh", ".posse", ".claude", ".gemini", ".agents", "Library/LaunchAgents"} {
		base := filepath.Join(realHome, filepath.FromSlash(rel))
		if target == base || strings.HasPrefix(target, base+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// ProfileSeatbeltWorkspaceProcess 生成 Claude / Antigravity 工作区整进程写隔离的 macOS Seatbelt（SBPL）策略与 -D 参数。
// 所有路径均经 (param "KEY") + -D KEY=VALUE 传递，杜绝 SBPL 源码注入。
func ProfileSeatbeltWorkspaceProcess(s WorkspaceProcessSpec) (string, []string, error) {
	agentName := agent.NormalizeName(s.Agent)
	if !SupportsWorkspaceProcessAgent(agentName) {
		return "", nil, fmt.Errorf("workspace process sandbox does not support agent %q", s.Agent)
	}
	home, err := ResolveRealPath(s.Home)
	if err != nil {
		return "", nil, fmt.Errorf("resolve home: %w", err)
	}
	wsDir, err := ResolveRealPath(s.WorkspaceDir)
	if err != nil {
		return "", nil, fmt.Errorf("resolve workspace dir: %w", err)
	}
	if wsDir == "/" || wsDir == home {
		return "", nil, fmt.Errorf("refuse workspace sandbox on broad root %q", wsDir)
	}

	defaultPosseHome := filepath.Join(home, ".posse")
	devPosseHome := filepath.Join(home, ".posse-dev")
	var posseHome string
	if strings.TrimSpace(s.PosseHome) != "" {
		posseHome, err = ResolveRealPath(s.PosseHome)
		if err != nil {
			return "", nil, fmt.Errorf("resolve posse home: %w", err)
		}
	} else {
		posseHome = defaultPosseHome
	}
	isDefaultPosseHome := posseHome == defaultPosseHome || posseHome == devPosseHome
	inCustomManagedWorktree := !isDefaultPosseHome && isCustomPosseWorktree(wsDir, posseHome)
	for _, protectedPosseHome := range []string{defaultPosseHome, devPosseHome} {
		if wsDir == protectedPosseHome || strings.HasPrefix(wsDir, protectedPosseHome+string(filepath.Separator)) {
			return "", nil, fmt.Errorf("refuse workspace sandbox inside posse home %q", protectedPosseHome)
		}
	}
	if !inCustomManagedWorktree && (wsDir == posseHome || strings.HasPrefix(wsDir, posseHome+string(filepath.Separator))) {
		return "", nil, fmt.Errorf("refuse workspace sandbox inside posse home %q", posseHome)
	}

	writeSubpaths := []string{wsDir}
	var writeLiterals []string

	if strings.TrimSpace(s.ScratchDir) != "" {
		scReal, serr := ResolveRealPath(s.ScratchDir)
		if serr != nil {
			return "", nil, fmt.Errorf("resolve scratch dir: %w", serr)
		}
		if scReal == "/" || scReal == home || scReal == posseHome || strings.HasPrefix(scReal, posseHome+string(filepath.Separator)) {
			return "", nil, fmt.Errorf("refuse unsafe scratch dir %q", scReal)
		}
		writeSubpaths = append(writeSubpaths, scReal)
	}

	wtSubs, wtLits := ResolveGitWorktreeWritePaths(wsDir, home)
	writeSubpaths = append(writeSubpaths, wtSubs...)
	writeLiterals = append(writeLiterals, wtLits...)

	for _, extra := range s.ExtraWriteRoots {
		if strings.TrimSpace(extra) == "" {
			continue
		}
		rp, rerr := ResolveRealPath(extra)
		if rerr != nil {
			return "", nil, fmt.Errorf("resolve extra write root %q: %w", extra, rerr)
		}
		if rp == "/" || rp == home || rp == posseHome || strings.HasPrefix(rp, posseHome+string(filepath.Separator)) {
			continue
		}
		writeSubpaths = append(writeSubpaths, rp)
	}

	// 按引擎精确放行会话日志/缓存等运行时状态目录，绝不放行 settings/hooks/skills/plugins/mcp 等持久化提权点。
	switch agentName {
	case "claude":
		base := filepath.Join(home, ".claude")
		for _, sub := range []string{
			"projects", "todos", "debug", "file-history", "session-env", "sessions",
			"shell-snapshots", "tasks", "cache", "paste-cache", "plans", "backups", "state", "statsig",
		} {
			writeSubpaths = append(writeSubpaths, filepath.Join(base, sub))
		}
		writeLiterals = append(writeLiterals, filepath.Join(base, "history.jsonl"))
	case "antigravity":
		base := filepath.Join(home, ".gemini", "antigravity-cli")
		for _, sub := range []string{
			"annotations", "brain", "cache", "conversations", "crashes", "daemon",
			"implicit", "log", "media_cas", "persistent_terminals", "presence",
		} {
			writeSubpaths = append(writeSubpaths, filepath.Join(base, sub))
		}
		for _, lit := range []string{
			"history.jsonl", "cli.log", "last_check.timestamp",
			"jetski_state.pbtxt", "jetbox_summaries_proto.pb", "antigravity-oauth-token",
			"conversation_summaries.db", "conversation_summaries.db-shm",
			"conversation_summaries.db-wal", "conversation_summaries.db-journal",
		} {
			writeLiterals = append(writeLiterals, filepath.Join(base, lit))
		}
	}

	writeSubpaths, err = resolveUniquePaths(writeSubpaths)
	if err != nil {
		return "", nil, fmt.Errorf("resolve workspace write subpaths: %w", err)
	}
	writeLiterals, err = resolveUniquePaths(writeLiterals)
	if err != nil {
		return "", nil, fmt.Errorf("resolve workspace write literals: %w", err)
	}

	// 二次覆盖禁写清单（SBPL 后写规则优先）：纵深保护默认 ~/.posse、~/.posse-dev、agent 配置/hooks/skills/plugins、shell 启动脚本与 LaunchAgents。
	// 仅在显式使用非默认自定义 POSSE_HOME 且工作区位于其 $POSSE_HOME/worktrees/<proj>/<wt> 下时，
	// 不对该自定义 posseHome 加二次整目录 deny（顶层 deny file-write* 已天然锁死其非工作区路径）。
	denyWrite := []string{
		defaultPosseHome,
		devPosseHome,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".agents"),
		filepath.Join(home, "Library", "LaunchAgents"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".claude", "settings.json"),
		filepath.Join(home, ".claude", "settings.local.json"),
		filepath.Join(home, ".claude", "hooks"),
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".claude", "plugins"),
		filepath.Join(home, ".claude", "agents"),
		filepath.Join(home, ".claude", "commands"),
		filepath.Join(home, ".claude", "CLAUDE.md"),
		filepath.Join(home, ".claude", "statusline.js"),
		filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"),
		filepath.Join(home, ".gemini", "antigravity-cli", "skills"),
		filepath.Join(home, ".gemini", "antigravity-cli", "builtin"),
		filepath.Join(home, ".gemini", "antigravity-cli", "mcp"),
		filepath.Join(home, ".gemini", "antigravity-cli", "bin"),
		filepath.Join(home, ".gemini", "antigravity-cli", "statusline.js"),
		filepath.Join(home, ".gemini", "antigravity-cli", "plugin_data"),
		filepath.Join(home, ".gemini", "antigravity-cli", "updater"),
		filepath.Join(home, ".gemini", "config"),
		filepath.Join(home, ".gemini", "GEMINI.md"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".zshenv"),
		filepath.Join(home, ".zprofile"),
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".bash_profile"),
		filepath.Join(home, ".profile"),
	}
	if !inCustomManagedWorktree {
		denyWrite = append(denyWrite, posseHome)
	}
	var denyWriteLiterals []string
	// 裸仓派生的 worktree 元数据路径（如 myproj.git/worktrees/<wt>）不含 /.git/，需按参数化路径显式锁死其敏感入口。
	if len(wtSubs) > 0 {
		gitDir := wtSubs[0]
		denyWriteLiterals = append(denyWriteLiterals, gitDir)
		for _, name := range []string{
			"hooks",
			"commondir", "commondir.lock",
			"gitdir", "gitdir.lock",
			"config", "config.lock",
			"config.worktree", "config.worktree.lock",
		} {
			denyWrite = append(denyWrite, filepath.Join(gitDir, name))
		}
	}
	denyWrite = append(denyWrite, s.DenyWrite...)
	denyWrite, err = resolveUniquePaths(denyWrite)
	if err != nil {
		return "", nil, fmt.Errorf("resolve workspace deny write paths: %w", err)
	}
	denyWriteLiterals, err = resolveUniquePaths(denyWriteLiterals)
	if err != nil {
		return "", nil, fmt.Errorf("resolve workspace deny write literals: %w", err)
	}
	if len(writeSubpaths) == 0 {
		return "", nil, errors.New("workspace write subpaths must not be empty")
	}

	var params []string
	addParam := func(k, v string) {
		params = append(params, "-D", k+"="+v)
	}

	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString("(allow file-write*\n")
	for i, w := range writeSubpaths {
		k := fmt.Sprintf("WSUB%d", i)
		addParam(k, w)
		fmt.Fprintf(&b, "  (subpath (param %q))\n", k)
	}
	for i, l := range writeLiterals {
		k := fmt.Sprintf("WLIT%d", i)
		addParam(k, l)
		fmt.Fprintf(&b, "  (literal (param %q))\n", k)
	}
	b.WriteString("  (literal \"/dev/null\")\n")
	b.WriteString("  (literal \"/dev/zero\")\n")
	b.WriteString("  (literal \"/dev/ptmx\")\n")
	b.WriteString("  (literal \"/dev/tty\")\n")
	b.WriteString("  (regex #\"^/dev/ttys[0-9]+$\"))\n")

	b.WriteString("(deny file-write*\n")
	for i, dw := range denyWrite {
		k := fmt.Sprintf("DW%d", i)
		addParam(k, dw)
		fmt.Fprintf(&b, "  (subpath (param %q))\n", k)
	}
	for i, dl := range denyWriteLiterals {
		k := fmt.Sprintf("DWLIT%d", i)
		addParam(k, dl)
		fmt.Fprintf(&b, "  (literal (param %q))\n", k)
	}
	// 严禁改写或重命名任意 .git 元数据入口、git hooks 与 git config（含 worktree 与 submodule）
	writeGitProtectionSBPL(&b)
	b.WriteString(")\n")

	return b.String(), slices.Clip(params), nil
}

// isCustomPosseWorktree 报告 wsDir 是否严格位于非默认自定义 posseHome/worktrees 下的具体 worktree 目录
// （不含 worktrees 根或 posseHome 其余敏感路径）。默认 ~/.posse 与 ~/.posse-dev 已拆出独立根，不适用此豁免。
func isCustomPosseWorktree(wsDir, posseHome string) bool {
	if wsDir == "" || posseHome == "" {
		return false
	}
	wtRoot := filepath.Join(posseHome, "worktrees")
	prefix := wtRoot + string(filepath.Separator)
	return strings.HasPrefix(wsDir, prefix) && len(wsDir) > len(prefix)
}
