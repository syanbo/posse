package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIThemeListSetAndImport(t *testing.T) {
	home := t.TempDir()
	// 预先在 ui.json 放一个无关字段，验证 theme set 必须完整保留其他 UI 设置
	if err := os.WriteFile(filepath.Join(home, "ui.json"), []byte(`{"uiFontSize":15}`), 0o644); err != nil {
		t.Fatal(err)
	}

	runCLI := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		e := &env{home: home, socket: filepath.Join(home, "none.sock"), out: &out, errOut: &errBuf}
		// 直接经 cmd 路由函数执行（与 parse/json 保持一致）
		for _, arg := range args {
			if arg == "--json" {
				e.json = true
			}
		}
		var clean []string
		for _, a := range args {
			if a != "--json" {
				clean = append(clean, a)
			}
		}
		var err error
		switch clean[0] + " " + clean[1] {
		case "theme list":
			err = cmdThemeList(e, clean[2:])
		case "theme set":
			err = cmdThemeSet(e, clean[2:])
		case "theme import":
			err = cmdThemeImport(e, clean[2:])
		case "theme export":
			err = cmdThemeExport(e, clean[2:])
		default:
			t.Fatalf("unexpected command %v", clean)
		}
		return out.String(), err
	}

	// 1. theme list --json
	out, err := runCLI("theme", "list", "--json")
	if err != nil {
		t.Fatalf("theme list: %v", err)
	}
	var listResp struct {
		OK     bool `json:"ok"`
		Result struct {
			Active cliThemeState   `json:"active"`
			Themes []cliThemeEntry `json:"themes"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &listResp); err != nil || !listResp.OK || len(listResp.Result.Themes) < 14 {
		t.Fatalf("unexpected theme list output: err=%v out=%s", err, out)
	}

	// 2. theme set merino --mode dark --accent #2F81F7
	if _, err := runCLI("theme", "set", "merino", "--mode", "dark", "--accent", "#2F81F7"); err != nil {
		t.Fatalf("theme set merino: %v", err)
	}
	raw, err := readUIStateRaw(home)
	if err != nil {
		t.Fatal(err)
	}
	if raw["uiFontSize"] != float64(15) {
		t.Fatalf("unrelated ui.json field was lost: %+v", raw)
	}
	if raw["theme"] != "dark" || raw["themeLight"] != "merino-light" || raw["themeDark"] != "merino-dark" || raw["themeAccent"] != "#2F81F7" {
		t.Fatalf("unexpected ui.json after theme set: %+v", raw)
	}

	// 3. theme import Ghostty 文件并 --apply
	src := filepath.Join(t.TempDir(), "Solar Night")
	ghostty := "background = #0b1220\nforeground = #dce6f5\ncursor-color = #38bdf8\n"
	if err := os.WriteFile(src, []byte(ghostty), 0o644); err != nil {
		t.Fatal(err)
	}
	impOut, err := runCLI("theme", "import", src, "--apply", "--json")
	if err != nil {
		t.Fatalf("theme import: %v", err)
	}
	if !strings.Contains(impOut, "imported.solar-night:solar-night") {
		t.Fatalf("unexpected import json: %s", impOut)
	}
	raw, err = readUIStateRaw(home)
	if err != nil {
		t.Fatal(err)
	}
	if raw["themeDark"] != "imported.solar-night:solar-night" || raw["themeLight"] != "imported.solar-night:solar-night" {
		t.Fatalf("expected imported dark theme applied to both slots, got %+v", raw)
	}

	// 4. 多余位置参数与全透明强调色必须被拒绝
	if _, err := runCLI("theme", "set", "merino", "dark"); err == nil {
		t.Fatalf("expected extra positional argument error")
	}
	if _, err := runCLI("theme", "set", "--accent", "#2F81F700"); err == nil {
		t.Fatalf("expected transparent accent error")
	}

	// 5. Phase 3 标志：窗口材质、窗格密度、压暗非聚焦分栏与 Claude Code 主题同步
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	claudeSettings := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(claudeSettings, []byte("{\"theme\":\"dark\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI("theme", "set", "--mode", "light", "--material", "glass", "--density", "comfortable", "--inactive-dim", "true", "--sync-claude", "true"); err != nil {
		t.Fatalf("theme set phase3 flags: %v", err)
	}
	raw, err = readUIStateRaw(home)
	if err != nil {
		t.Fatal(err)
	}
	if raw["themeMaterial"] != "glass" || raw["paneDensity"] != "comfortable" || raw["inactivePaneDim"] != true || raw["themeSyncClaude"] != true {
		t.Fatalf("unexpected phase3 ui.json: %+v", raw)
	}
	// 此时前面导入的 solar-night 是 AlwaysDark（light==dark），应同步为 dark-ansi。
	cb, err := os.ReadFile(claudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cb), `"dark-ansi"`) {
		t.Fatalf("expected dark-ansi for AlwaysDark theme, got %s", string(cb))
	}
	// 切回双模主题 + 浅色应同步为 light-ansi；离线导入深色并 --apply 应同步为 dark-ansi。
	if _, err := runCLI("theme", "set", "merino", "--mode", "light"); err != nil {
		t.Fatalf("theme set merino light: %v", err)
	}
	cb, _ = os.ReadFile(claudeSettings)
	if !strings.Contains(string(cb), `"light-ansi"`) {
		t.Fatalf("expected light-ansi after switching to dual-mode light, got %s", string(cb))
	}
	ghosttyDark2 := filepath.Join(t.TempDir(), "Nightfall")
	if err := os.WriteFile(ghosttyDark2, []byte("background = #0c1018\nforeground = #d8e0ef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI("theme", "import", "--apply", ghosttyDark2); err != nil {
		t.Fatalf("theme import --apply offline sync: %v", err)
	}
	cb, _ = os.ReadFile(claudeSettings)
	if !strings.Contains(string(cb), `"dark-ansi"`) {
		t.Fatalf("expected dark-ansi after offline import --apply dark theme, got %s", string(cb))
	}
	// 手动修改 Claude settings 后触发冲突，JSON 应回报 claudeSyncStatus=conflict 且不覆盖；--force-sync-claude 可强制同步。
	if err := os.WriteFile(claudeSettings, []byte("{\"theme\":\"dark-daltonized\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflictJSON, err := runCLI("theme", "set", "merino", "--mode", "light", "--json")
	if err != nil {
		t.Fatalf("theme set on conflict: %v", err)
	}
	if !strings.Contains(conflictJSON, `"claudeSyncStatus":"conflict"`) {
		t.Fatalf("expected claudeSyncStatus conflict in json, got %s", conflictJSON)
	}
	cb, _ = os.ReadFile(claudeSettings)
	if !strings.Contains(string(cb), `"dark-daltonized"`) {
		t.Fatalf("conflict should not overwrite manual claude theme, got %s", string(cb))
	}
	if _, err := runCLI("theme", "set", "merino", "--mode", "light", "--force-sync-claude"); err != nil {
		t.Fatalf("theme set --force-sync-claude: %v", err)
	}
	cb, _ = os.ReadFile(claudeSettings)
	if !strings.Contains(string(cb), `"light-ansi"`) {
		t.Fatalf("expected light-ansi after --force-sync-claude, got %s", string(cb))
	}
	// 关闭同步后应还原回最早原始值 "dark"。
	if _, err := runCLI("theme", "set", "--sync-claude", "false", "--material", "solid", "--density", "compact", "--inactive-dim", "false"); err != nil {
		t.Fatalf("theme reset phase3 flags: %v", err)
	}
	cb, _ = os.ReadFile(claudeSettings)
	if !strings.Contains(string(cb), `"dark"`) || strings.Contains(string(cb), `"light-ansi"`) {
		t.Fatalf("expected original claude theme restored on disable, got %s", string(cb))
	}
	if _, err := runCLI("theme", "set", "--material", "bogus"); err == nil {
		t.Fatalf("expected invalid material error")
	}
	if _, err := runCLI("theme", "set", "--density", "bogus"); err == nil {
		t.Fatalf("expected invalid density error")
	}

	// 6. theme export：支持导出自定义/导入主题到文件、导出内置主题到 stdout，并可重新导入。
	exportFile := filepath.Join(t.TempDir(), "solar-export.json")
	expJSON, err := runCLI("theme", "export", "imported.solar-night:solar-night", "--out", exportFile, "--json")
	if err != nil {
		t.Fatalf("theme export --out: %v", err)
	}
	if !strings.Contains(expJSON, `"name":"Solar Night"`) || !strings.Contains(expJSON, exportFile) {
		t.Fatalf("unexpected theme export json: %s", expJSON)
	}
	stdoutExport, err := runCLI("theme", "export", "grok-bot", "--appearance", "dark")
	if err != nil {
		t.Fatalf("theme export grok-bot stdout: %v", err)
	}
	if !strings.Contains(stdoutExport, `"#161616"`) || !strings.Contains(stdoutExport, `"#4D9BFF"`) {
		t.Fatalf("unexpected grok-bot dark export json: %s", stdoutExport)
	}
	if _, err := runCLI("theme", "import", exportFile, "--name", "Solar Reimported"); err != nil {
		t.Fatalf("re-import exported theme via CLI: %v", err)
	}
}
