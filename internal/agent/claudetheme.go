package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	ClaudeThemeDarkANSI  = "dark-ansi"
	ClaudeThemeLightANSI = "light-ansi"

	ClaudeSyncOK       = "ok"
	ClaudeSyncConflict = "conflict"
	ClaudeSyncDisabled = "disabled"

	claudeSyncStateFile   = "claude-theme-sync.json"
	maxClaudeSettingsSize = 4 << 20
)

// ClaudeThemeSyncState 记录同步前 Claude Code 的原始主题与 Posse 上次写入值，用于冲突检测与关闭时无损还原。
type ClaudeThemeSyncState struct {
	HasOriginal   bool   `json:"hasOriginal"`
	OriginalTheme string `json:"originalTheme,omitempty"`
	LastWritten   string `json:"lastWritten,omitempty"`
}

// ClaudeThemeSyncResult 描述一次 Claude Code 主题同步或还原的结果。
type ClaudeThemeSyncResult struct {
	Status       string `json:"status"`
	Target       string `json:"target,omitempty"`
	Current      string `json:"current,omitempty"`
	SettingsPath string `json:"settingsPath,omitempty"`
}

// ClaudeThemeForDark 返回与 Posse 当前明暗状态对应的 Claude Code ANSI 主题值，
// 使 Claude Code 自动沿用 Posse 终端的 16 色主题色板。
func ClaudeThemeForDark(dark bool) string {
	if dark {
		return ClaudeThemeDarkANSI
	}
	return ClaudeThemeLightANSI
}

// ClaudeSettingsDir 返回 Claude Code 的配置目录（优先 CLAUDE_CONFIG_DIR，回退 ~/.claude）。
func ClaudeSettingsDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("locate user home for claude settings: %w", err)
	}
	return filepath.Join(home, ".claude"), nil
}

// SyncClaudeTheme 按 Posse 当前明暗状态同步 Claude Code 主题（冲突保护：不覆盖用户手动修改）。
func SyncClaudeTheme(posseHome string, dark bool) (ClaudeThemeSyncResult, error) {
	dir, err := ClaudeSettingsDir()
	if err != nil {
		return ClaudeThemeSyncResult{}, err
	}
	return SyncClaudeThemeAt(posseHome, dir, dark)
}

// ForceSyncClaudeTheme 强制以 Posse 当前明暗状态覆盖 Claude Code 主题（保留最早备份）。
func ForceSyncClaudeTheme(posseHome string, dark bool) (ClaudeThemeSyncResult, error) {
	dir, err := ClaudeSettingsDir()
	if err != nil {
		return ClaudeThemeSyncResult{}, err
	}
	return ForceSyncClaudeThemeAt(posseHome, dir, dark)
}

// RestoreClaudeTheme 在关闭联动时还原同步前的 Claude Code 主题（若用户已手动改过则保留用户修改）。
func RestoreClaudeTheme(posseHome string) (ClaudeThemeSyncResult, error) {
	dir, err := ClaudeSettingsDir()
	if err != nil {
		return ClaudeThemeSyncResult{}, err
	}
	return RestoreClaudeThemeAt(posseHome, dir)
}

// SyncClaudeThemeAt 在指定目录执行带冲突保护的 Claude Code 主题同步。
func SyncClaudeThemeAt(posseHome, claudeDir string, dark bool) (ClaudeThemeSyncResult, error) {
	return syncClaudeThemeImpl(posseHome, claudeDir, dark, false)
}

// ForceSyncClaudeThemeAt 在指定目录强制同步 Claude Code 主题（用户显式确认覆盖冲突后调用）。
func ForceSyncClaudeThemeAt(posseHome, claudeDir string, dark bool) (ClaudeThemeSyncResult, error) {
	return syncClaudeThemeImpl(posseHome, claudeDir, dark, true)
}

func syncClaudeThemeImpl(posseHome, claudeDir string, dark, force bool) (ClaudeThemeSyncResult, error) {
	if strings.TrimSpace(posseHome) == "" {
		return ClaudeThemeSyncResult{}, fmt.Errorf("posse home is empty")
	}
	if strings.TrimSpace(claudeDir) == "" {
		return ClaudeThemeSyncResult{}, fmt.Errorf("claude config directory is empty")
	}
	target := ClaudeThemeForDark(dark)
	settingsPath := filepath.Join(claudeDir, "settings.json")
	res := ClaudeThemeSyncResult{Target: target, SettingsPath: settingsPath}

	raw, mode, existed, err := readClaudeSettings(settingsPath)
	if err != nil {
		return res, err
	}
	curTheme, hasCur := extractStringKey(raw, "theme")
	res.Current = curTheme

	statePath := filepath.Join(posseHome, claudeSyncStateFile)
	st, hasState, err := readClaudeSyncState(statePath)
	if err != nil {
		return res, err
	}

	if hasState && st.LastWritten != "" && !force {
		// 若用户已在外部手动修改为非 Posse 写入且非目标值的主题，或在已有配置里手动删除了 theme 键，不静默覆盖。
		if (hasCur && curTheme != st.LastWritten && curTheme != target) || (existed && !hasCur) {
			res.Status = ClaudeSyncConflict
			return res, nil
		}
	}
	if !hasState {
		st = ClaudeThemeSyncState{
			HasOriginal:   hasCur,
			OriginalTheme: curTheme,
		}
	}

	needWriteSettings := !existed || !hasCur || curTheme != target
	if needWriteSettings {
		raw["theme"] = target
		if err := writeJSONAtomic(settingsPath, raw, mode); err != nil {
			return res, fmt.Errorf("write claude settings: %w", err)
		}
	}
	if !hasState || st.LastWritten != target {
		st.LastWritten = target
		if err := writeJSONAtomic(statePath, st, 0o600); err != nil {
			return res, fmt.Errorf("write claude sync state: %w", err)
		}
	}
	res.Status = ClaudeSyncOK
	res.Current = target
	return res, nil
}

// RestoreClaudeThemeAt 在指定目录关闭联动并安全还原同步前的 Claude Code 主题。
func RestoreClaudeThemeAt(posseHome, claudeDir string) (ClaudeThemeSyncResult, error) {
	res := ClaudeThemeSyncResult{Status: ClaudeSyncDisabled}
	if strings.TrimSpace(posseHome) == "" {
		return res, nil
	}
	statePath := filepath.Join(posseHome, claudeSyncStateFile)
	st, hasState, err := readClaudeSyncState(statePath)
	if err != nil {
		return res, err
	}
	if !hasState {
		return res, nil
	}
	if strings.TrimSpace(claudeDir) != "" {
		settingsPath := filepath.Join(claudeDir, "settings.json")
		res.SettingsPath = settingsPath
		raw, mode, existed, err := readClaudeSettings(settingsPath)
		if err != nil {
			return res, err
		}
		if existed {
			curTheme, hasCur := extractStringKey(raw, "theme")
			// 仅当当前值仍为 Posse 写入时才还原，避免覆盖用户的手动配置。
			if hasCur && curTheme == st.LastWritten {
				if st.HasOriginal {
					raw["theme"] = st.OriginalTheme
					res.Current = st.OriginalTheme
				} else {
					delete(raw, "theme")
				}
				if err := writeJSONAtomic(settingsPath, raw, mode); err != nil {
					return res, fmt.Errorf("write claude settings: %w", err)
				}
			} else {
				res.Current = curTheme
			}
		}
	}
	if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
		return res, fmt.Errorf("remove claude sync state: %w", err)
	}
	return res, nil
}

func extractStringKey(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func readClaudeSettings(path string) (map[string]any, os.FileMode, bool, error) {
	mode := os.FileMode(0o600)
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, mode, false, nil
		}
		return nil, mode, false, fmt.Errorf("read claude settings: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, mode, true, fmt.Errorf("claude settings path is a symlink")
	}
	if !fi.Mode().IsRegular() {
		return nil, mode, true, fmt.Errorf("claude settings path is not a regular file")
	}
	if fi.Size() > maxClaudeSettingsSize {
		return nil, mode, true, fmt.Errorf("claude settings file too large")
	}
	if perm := fi.Mode().Perm(); perm != 0 {
		mode = perm
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, mode, true, fmt.Errorf("read claude settings: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeSettingsSize+1))
	if err != nil {
		return nil, mode, true, fmt.Errorf("read claude settings: %w", err)
	}
	if len(data) > maxClaudeSettingsSize {
		return nil, mode, true, fmt.Errorf("claude settings file too large")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, mode, true, nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, mode, true, fmt.Errorf("parse claude settings: %w", err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, mode, true, nil
}

func readClaudeSyncState(path string) (ClaudeThemeSyncState, bool, error) {
	var st ClaudeThemeSyncState
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, false, nil
		}
		return st, false, fmt.Errorf("read claude sync state: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return st, false, fmt.Errorf("claude sync state path is a symlink")
	}
	if !fi.Mode().IsRegular() {
		return st, false, fmt.Errorf("claude sync state path is not a regular file")
	}
	if fi.Size() > maxClaudeSettingsSize {
		return st, false, fmt.Errorf("claude sync state file too large")
	}
	f, err := os.Open(path)
	if err != nil {
		return st, false, fmt.Errorf("read claude sync state: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeSettingsSize+1))
	if err != nil {
		return st, false, fmt.Errorf("read claude sync state: %w", err)
	}
	if len(data) > maxClaudeSettingsSize {
		return st, false, fmt.Errorf("claude sync state file too large")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return st, false, nil
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, false, fmt.Errorf("parse claude sync state: %w", err)
	}
	return st, true, nil
}

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	f, err := os.CreateTemp(dir, ".posse-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
