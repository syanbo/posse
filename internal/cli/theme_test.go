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
}
