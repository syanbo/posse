package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// BotPolicyEntry 是写入 $POSSE_HOME/bot-policies.json 的单机器人安全策略快照，
// 供 CLI Hook 零 RPC 毫秒级读取，避免热交接断连误杀与存活终端策略滞后。
type BotPolicyEntry struct {
	Permission        string   `json:"permission,omitempty"`
	Sandbox           string   `json:"sandbox,omitempty"`
	WritePaths        []string `json:"writePaths,omitempty"`
	ReadOnlyHosts     []string `json:"readOnlyHosts,omitempty"`
	TrustedScripts    []string `json:"trustedScripts,omitempty"`
	AllowedMCPServers []string `json:"allowedMcpServers,omitempty"`
	AllowedPlugins    []string `json:"allowedPlugins,omitempty"`
}

type botPolicyFile struct {
	Version int                       `json:"version"`
	Bots    map[string]BotPolicyEntry `json:"bots,omitempty"`
}

// BotPoliciesPath 返回机器人策略快照文件路径（$POSSE_HOME/bot-policies.json）。
func BotPoliciesPath(home string) string {
	return filepath.Join(home, "bot-policies.json")
}

// SaveBotPolicies 原子写出全部全局机器人的安全策略快照（临时文件 + 0600 + 重命名）。
func SaveBotPolicies(home string, bots map[string]BotPolicyEntry) error {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if bots == nil {
		bots = map[string]BotPolicyEntry{}
	}
	raw, err := json.MarshalIndent(botPolicyFile{Version: 1, Bots: bots}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(home, ".bot-policies-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, BotPoliciesPath(home)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// LoadBotPolicy 从本地策略快照读取指定机器人策略；
// 文件不存在返回 (zero, false, nil)。
func LoadBotPolicy(home, botID string) (BotPolicyEntry, bool, error) {
	home = strings.TrimSpace(home)
	botID = strings.TrimSpace(botID)
	if home == "" || botID == "" {
		return BotPolicyEntry{}, false, nil
	}
	raw, err := os.ReadFile(BotPoliciesPath(home))
	if os.IsNotExist(err) {
		return BotPolicyEntry{}, false, nil
	}
	if err != nil {
		return BotPolicyEntry{}, false, err
	}
	var doc botPolicyFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return BotPolicyEntry{}, false, err
	}
	entry, ok := doc.Bots[botID]
	return entry, ok, nil
}

// ExtractWriteTarget 从 Claude、Antigravity 或 Grok 的 PreToolUse 载荷中提取文件写工具的首个目标路径与当前目录。
func ExtractWriteTarget(agentName string, payload []byte) (isWriteTool bool, targetPath, hookCwd string) {
	isWrite, targets, cwd := ExtractWriteTargets(agentName, payload)
	if !isWrite {
		return false, "", ""
	}
	if len(targets) > 0 {
		return true, targets[0], cwd
	}
	return true, "", cwd
}

// ExtractWriteTargets 提取文件写/删/补丁/落盘工具的全部目标路径（apply_patch 等单次可涉及多文件）与当前目录。
func ExtractWriteTargets(agentName string, payload []byte) (isWriteTool bool, targets []string, hookCwd string) {
	if len(payload) == 0 {
		return false, nil, ""
	}
	switch NormalizeName(agentName) {
	case "antigravity":
		var p struct {
			Cwd      string `json:"cwd"`
			ToolCall struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"toolCall"`
		}
		if json.Unmarshal(payload, &p) != nil {
			return false, nil, ""
		}
		switch p.ToolCall.Name {
		case "write_to_file", "replace_file_content", "multi_replace_file_content", "write_file", "edit_file":
			for _, key := range []string{"TargetFile", "AbsolutePath", "FilePath", "Path", "path", "file_path"} {
				if v, ok := p.ToolCall.Args[key].(string); ok && strings.TrimSpace(v) != "" {
					return true, []string{strings.TrimSpace(v)}, strings.TrimSpace(p.Cwd)
				}
			}
			return true, nil, strings.TrimSpace(p.Cwd)
		default:
			return false, nil, ""
		}
	case "claude":
		var p struct {
			ToolName  string         `json:"tool_name"`
			ToolInput map[string]any `json:"tool_input"`
			Cwd       string         `json:"cwd"`
		}
		if json.Unmarshal(payload, &p) != nil {
			return false, nil, ""
		}
		switch p.ToolName {
		case "Write", "Edit", "MultiEdit", "NotebookEdit":
			for _, key := range []string{"file_path", "notebook_path", "path", "target_file"} {
				if v, ok := p.ToolInput[key].(string); ok && strings.TrimSpace(v) != "" {
					return true, []string{strings.TrimSpace(v)}, strings.TrimSpace(p.Cwd)
				}
			}
			return true, nil, strings.TrimSpace(p.Cwd)
		default:
			return false, nil, ""
		}
	case "grok":
		var p struct {
			ToolName          string         `json:"tool_name"`
			ToolNameCamel     string         `json:"toolName"`
			ToolInput         map[string]any `json:"tool_input"`
			ToolInputCamel    map[string]any `json:"toolInput"`
			ResolvedPath      string         `json:"resolvedPath"`
			ResolvedPathSnake string         `json:"resolved_path"`
			Cwd               string         `json:"cwd"`
		}
		if json.Unmarshal(payload, &p) != nil {
			return false, nil, ""
		}
		tool := p.ToolName
		if tool == "" {
			tool = p.ToolNameCamel
		}
		input := p.ToolInput
		if len(input) == 0 {
			input = p.ToolInputCamel
		}
		cwd := strings.TrimSpace(p.Cwd)
		switch tool {
		case "apply_patch", "ApplyPatch":
			for _, key := range []string{"patch", "input", "content", "diff"} {
				if raw, ok := input[key].(string); ok && strings.TrimSpace(raw) != "" {
					if pts := ExtractApplyPatchTargets(raw); len(pts) > 0 {
						return true, pts, cwd
					}
				}
			}
			return true, nil, cwd
		case "FetchMcpResource":
			for _, key := range []string{"downloadPath", "download_path"} {
				if v, ok := input[key].(string); ok && strings.TrimSpace(v) != "" {
					return true, []string{strings.TrimSpace(v)}, cwd
				}
			}
			return false, nil, ""
		case "GenerateImage", "ImageEdit", "ImageToVideo":
			for _, key := range []string{"output_path", "outputPath", "save_path", "savePath", "file_path", "path", "target_file", "destination"} {
				if v, ok := input[key].(string); ok && strings.TrimSpace(v) != "" {
					return true, []string{strings.TrimSpace(v)}, cwd
				}
			}
			return true, nil, cwd
		case "write", "Write", "search_replace", "hashline_edit",
			"Edit", "MultiEdit", "StrReplace", "NotebookEdit", "EditNotebook", "Delete", "delete_file":
			if rp := strings.TrimSpace(p.ResolvedPath); rp != "" {
				return true, []string{rp}, cwd
			}
			if rp := strings.TrimSpace(p.ResolvedPathSnake); rp != "" {
				return true, []string{rp}, cwd
			}
			for _, key := range []string{"file_path", "path", "target_file", "target_notebook", "notebook_path", "file"} {
				if v, ok := input[key].(string); ok && strings.TrimSpace(v) != "" {
					return true, []string{strings.TrimSpace(v)}, cwd
				}
			}
			return true, nil, cwd
		default:
			return false, nil, ""
		}
	default:
		return false, nil, ""
	}
}

// ExtractApplyPatchTargets 解析 apply_patch 补丁正文中的全部文件目标（Add/Update/Delete/Move to）。
func ExtractApplyPatchTargets(patch string) []string {
	var out []string
	seen := map[string]bool{}
	prefixes := []string{
		"*** Add File:",
		"*** Update File:",
		"*** Delete File:",
		"*** Move to:",
	}
	for line := range strings.Lines(patch) {
		trimmed := strings.TrimSpace(line)
		for _, pre := range prefixes {
			if rest, ok := strings.CutPrefix(trimmed, pre); ok {
				p := strings.TrimSpace(rest)
				if p != "" && !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
				break
			}
		}
	}
	return out
}

// MatchWritePaths 校验写文件目标路径是否落在工作区内的允许 WritePaths 范围中（或 Posse 受控笔记/任务报告目录内）。
// 先规整 file:// URL 并按 hookCwd 展开相对路径，再对工作区与目标（或其最近已存在父目录）执行 EvalSymlinks，防止 .. 与软链逃逸。
func MatchWritePaths(workspaceRoot, hookCwd, targetPath string, patterns []string, roots ScratchRoots) (bool, string) {
	normTarget, ok := NormalizeLocalPath(targetPath)
	if !ok {
		return false, strings.TrimSpace(targetPath)
	}
	targetPath = strings.TrimSpace(normTarget)
	if targetPath == "" || len(patterns) == 0 {
		return false, targetPath
	}
	absTarget := targetPath
	if !filepath.IsAbs(absTarget) {
		base := strings.TrimSpace(hookCwd)
		if base == "" {
			if wd, err := os.Getwd(); err == nil {
				base = wd
			}
		}
		if base == "" {
			base = strings.TrimSpace(workspaceRoot)
		}
		if base == "" {
			return false, targetPath
		}
		absTarget = filepath.Join(base, absTarget)
	}
	absTarget = filepath.Clean(absTarget)

	// 受控放行 Posse 讨论草稿与当前任务报告目录（$POSSE_NOTES/discussions/ 与 $POSSE_NOTES/tasks/<POSSE_TASK_ID>/）
	if IsSafeDiscussionWritePath(absTarget, roots) {
		return true, absTarget
	}

	wsRoot := strings.TrimSpace(workspaceRoot)
	if wsRoot == "" || !filepath.IsAbs(wsRoot) {
		return false, absTarget
	}
	resolvedWS, ok := evalWithMissingSuffix(filepath.Clean(wsRoot))
	if !ok {
		return false, absTarget
	}
	resolvedTarget, ok := evalWithMissingSuffix(absTarget)
	if !ok {
		return false, absTarget
	}
	if !pathWithin(resolvedTarget, resolvedWS, false) {
		return false, resolvedTarget
	}
	rel, err := filepath.Rel(resolvedWS, resolvedTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false, resolvedTarget
	}
	relSlash := filepath.ToSlash(rel)
	for _, rawPat := range patterns {
		if matchWritePathGlob(relSlash, rawPat) {
			return true, resolvedTarget
		}
	}
	return false, resolvedTarget
}

// MatchWorkspaceSandboxWrite 校验 workspace 沙箱下的写文件目标路径是否严格位于工作区（或受控笔记目录）内，
// 且拒绝修改任意 .git/hooks 或 .git/config（含多仓库/子模块目录），防 Git 钩子持久化提权。
func MatchWorkspaceSandboxWrite(workspaceRoot, hookCwd, targetPath string, roots ScratchRoots) (bool, string) {
	normTarget, ok := NormalizeLocalPath(targetPath)
	if !ok {
		return false, strings.TrimSpace(targetPath)
	}
	targetPath = strings.TrimSpace(normTarget)
	if targetPath == "" {
		return false, targetPath
	}
	absTarget := targetPath
	if !filepath.IsAbs(absTarget) {
		base := strings.TrimSpace(hookCwd)
		if base == "" {
			if wd, err := os.Getwd(); err == nil {
				base = wd
			}
		}
		if base == "" {
			base = strings.TrimSpace(workspaceRoot)
		}
		if base == "" {
			return false, targetPath
		}
		absTarget = filepath.Join(base, absTarget)
	}
	absTarget = filepath.Clean(absTarget)
	if IsSafeDiscussionWritePath(absTarget, roots) {
		return true, absTarget
	}
	wsRoot := strings.TrimSpace(workspaceRoot)
	if wsRoot == "" || !filepath.IsAbs(wsRoot) {
		return false, absTarget
	}
	resolvedWS, ok := evalWithMissingSuffix(filepath.Clean(wsRoot))
	if !ok {
		return false, absTarget
	}
	resolvedTarget, ok := evalWithMissingSuffix(absTarget)
	if !ok {
		return false, absTarget
	}
	if !pathWithin(resolvedTarget, resolvedWS, false) {
		return false, resolvedTarget
	}
	rel, err := filepath.Rel(resolvedWS, resolvedTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false, resolvedTarget
	}
	if isProtectedGitMetaPath(filepath.ToSlash(rel)) {
		return false, resolvedTarget
	}
	return true, resolvedTarget
}

func isProtectedGitMetaPath(relSlash string) bool {
	s := "/" + strings.TrimPrefix(relSlash, "/")
	if strings.HasSuffix(s, "/.git/config") {
		return true
	}
	if strings.HasSuffix(s, "/.git/hooks") || strings.Contains(s, "/.git/hooks/") {
		return true
	}
	return false
}

func matchWritePathGlob(relPath, rawPattern string) bool {
	pat := strings.TrimSpace(strings.ReplaceAll(rawPattern, `\`, "/"))
	pat = strings.TrimPrefix(pat, "./")
	if pat == "" {
		return false
	}
	// 目录前缀简写（如 "docs/" 或 "internal/app/"）等价于匹配该目录下全部子路径
	if strings.HasSuffix(pat, "/") {
		return strings.HasPrefix(relPath, pat)
	}
	patSegs := strings.Split(pat, "/")
	pathSegs := strings.Split(relPath, "/")
	return matchGlobSegments(patSegs, pathSegs)
}

func matchGlobSegments(patSegs, pathSegs []string) bool {
	if len(patSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patSegs[0] == "**" {
		// ** 匹配 0 个或多个完整路径段
		if matchGlobSegments(patSegs[1:], pathSegs) {
			return true
		}
		if len(pathSegs) > 0 && matchGlobSegments(patSegs, pathSegs[1:]) {
			return true
		}
		return false
	}
	if len(pathSegs) == 0 {
		return false
	}
	matched, err := filepath.Match(patSegs[0], pathSegs[0])
	if err != nil || !matched {
		return false
	}
	return matchGlobSegments(patSegs[1:], pathSegs[1:])
}
