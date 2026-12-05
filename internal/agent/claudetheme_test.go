package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return m
}

func TestClaudeThemeSyncLifecycleAndConflictProtection(t *testing.T) {
	posseHome := t.TempDir()
	claudeDir := t.TempDir()
	settingsPath := filepath.Join(claudeDir, "settings.json")

	// 初始存在用户原有配置与其他字段，同步必须完整保留非 theme 字段。
	initJSON := "{\n  \"theme\": \"dark\",\n  \"model\": \"claude-opus-4-6\",\n  \"env\": {\"FOO\": \"bar\"}\n}\n"
	if err := os.WriteFile(settingsPath, []byte(initJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 首次同步深色 -> dark-ansi
	res, err := SyncClaudeThemeAt(posseHome, claudeDir, true)
	if err != nil {
		t.Fatalf("SyncClaudeThemeAt dark: %v", err)
	}
	if res.Status != ClaudeSyncOK || res.Current != ClaudeThemeDarkANSI {
		t.Fatalf("unexpected result: %+v", res)
	}
	m := readJSONMap(t, settingsPath)
	if m["theme"] != ClaudeThemeDarkANSI || m["model"] != "claude-opus-4-6" {
		t.Fatalf("settings after dark sync = %+v", m)
	}

	// 2. 切换浅色 -> light-ansi
	res, err = SyncClaudeThemeAt(posseHome, claudeDir, false)
	if err != nil {
		t.Fatalf("SyncClaudeThemeAt light: %v", err)
	}
	if res.Status != ClaudeSyncOK || res.Current != ClaudeThemeLightANSI {
		t.Fatalf("unexpected light result: %+v", res)
	}
	m = readJSONMap(t, settingsPath)
	if m["theme"] != ClaudeThemeLightANSI {
		t.Fatalf("expected light-ansi, got %v", m["theme"])
	}

	// 3. 模拟用户在外部手动改成 dark-daltonized，Posse 不得静默覆盖。
	m["theme"] = "dark-daltonized"
	if err := writeJSONAtomic(settingsPath, m, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = SyncClaudeThemeAt(posseHome, claudeDir, true)
	if err != nil {
		t.Fatalf("SyncClaudeThemeAt conflict: %v", err)
	}
	if res.Status != ClaudeSyncConflict || res.Current != "dark-daltonized" || res.Target != ClaudeThemeDarkANSI {
		t.Fatalf("expected conflict, got %+v", res)
	}
	m = readJSONMap(t, settingsPath)
	if m["theme"] != "dark-daltonized" {
		t.Fatalf("conflict must not overwrite user value, got %v", m["theme"])
	}

	// 4. 用户显式强制覆盖后恢复同步，且保留最早原始备份（"dark"）。
	res, err = ForceSyncClaudeThemeAt(posseHome, claudeDir, true)
	if err != nil {
		t.Fatalf("ForceSyncClaudeThemeAt: %v", err)
	}
	if res.Status != ClaudeSyncOK || res.Current != ClaudeThemeDarkANSI {
		t.Fatalf("unexpected force result: %+v", res)
	}

	// 4b. 若用户在外部手动删除了 theme 键（恢复默认），同样视为冲突不得静默写回。
	delete(m, "theme")
	if err := writeJSONAtomic(settingsPath, m, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = SyncClaudeThemeAt(posseHome, claudeDir, false)
	if err != nil {
		t.Fatalf("SyncClaudeThemeAt deleted key: %v", err)
	}
	if res.Status != ClaudeSyncConflict || res.Current != "" {
		t.Fatalf("expected conflict on manual theme deletion, got %+v", res)
	}
	if _, err := ForceSyncClaudeThemeAt(posseHome, claudeDir, true); err != nil {
		t.Fatalf("re-force before restore: %v", err)
	}

	// 5. 关闭联动后应无损还原回最初的 "dark" 并清理状态文件。
	res, err = RestoreClaudeThemeAt(posseHome, claudeDir)
	if err != nil {
		t.Fatalf("RestoreClaudeThemeAt: %v", err)
	}
	if res.Status != ClaudeSyncDisabled || res.Current != "dark" {
		t.Fatalf("unexpected restore result: %+v", res)
	}
	m = readJSONMap(t, settingsPath)
	if m["theme"] != "dark" || m["model"] != "claude-opus-4-6" {
		t.Fatalf("expected restored original theme and preserved fields, got %+v", m)
	}
	if _, err := os.Stat(filepath.Join(posseHome, claudeSyncStateFile)); !os.IsNotExist(err) {
		t.Fatalf("expected sync state file removed, err=%v", err)
	}
}

func TestClaudeThemeSyncNoOriginalAndSymlinkRefusal(t *testing.T) {
	posseHome := t.TempDir()
	claudeDir := t.TempDir()
	settingsPath := filepath.Join(claudeDir, "settings.json")

	// 原始文件不存在时，同步会创建；关闭联动时会删除 theme 键。
	if _, err := SyncClaudeThemeAt(posseHome, claudeDir, false); err != nil {
		t.Fatalf("sync missing file: %v", err)
	}
	m := readJSONMap(t, settingsPath)
	if m["theme"] != ClaudeThemeLightANSI {
		t.Fatalf("got theme %v, want light-ansi", m["theme"])
	}
	if _, err := RestoreClaudeThemeAt(posseHome, claudeDir); err != nil {
		t.Fatalf("restore missing original: %v", err)
	}
	m = readJSONMap(t, settingsPath)
	if _, exists := m["theme"]; exists {
		t.Fatalf("expected theme key deleted on restore when absent originally, got %+v", m)
	}

	// 符号链接目标必须拒绝写入，避免跨目录越权改写。
	symDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(symDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncClaudeThemeAt(posseHome, symDir, true); err == nil {
		t.Fatalf("expected symlink settings.json to be refused")
	}

	// 损坏的 JSON 必须报错且不得覆盖原文件。
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, "settings.json")
	if err := os.WriteFile(badPath, []byte(`{invalid`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncClaudeThemeAt(posseHome, badDir, true); err == nil {
		t.Fatalf("expected malformed json to fail")
	}
	if b, _ := os.ReadFile(badPath); string(b) != `{invalid` {
		t.Fatalf("malformed file should remain untouched, got %q", string(b))
	}
}
