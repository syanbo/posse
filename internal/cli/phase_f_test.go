package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPhaseFLocalAssetsCLI(t *testing.T) {
	// 严格隔离 HOME，确保 skill posse-install / memory / instructions 测试绝不触碰宿主机真实目录
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	posseHome := filepath.Join(fakeHome, ".posse-test")
	projDir := filepath.Join(fakeHome, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. agent skill posse-status & posse-install & agent skill list
	code, out, errOut := runCLI(t, posseHome, "agent", "skill", "posse-status", "--json")
	if code != 0 {
		t.Fatalf("agent skill posse-status failed (%d): %s %s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, posseHome, "agent", "skill", "posse-install", "--no-claude", "--json")
	if code != 0 {
		t.Fatalf("agent skill posse-install failed (%d): %s %s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, posseHome, "agent", "skill", "list", "--dir", projDir, "--json")
	if code != 0 || !strings.Contains(out, "posse-tasks") {
		t.Fatalf("agent skill list expected posse-tasks (%d): out=%s err=%s", code, out, errOut)
	}

	// 2. agent mcp list (只读扫描)
	mcpCfg := filepath.Join(fakeHome, ".claude.json")
	if err := os.WriteFile(mcpCfg, []byte(`{"mcpServers":{"demo":{"type":"stdio","command":"/bin/echo","args":["hi"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, posseHome, "agent", "mcp", "list", "--dir", projDir, "--json")
	if code != 0 || !strings.Contains(out, `"demo"`) {
		t.Fatalf("agent mcp list failed (%d): out=%s err=%s", code, out, errOut)
	}

	// 3. agent memory create / list / read
	code, out, errOut = runCLI(t, posseHome, "agent", "memory", "create", "--agent", "claude", "--slug", "build-notes", "--desc", "build rules", "--dir", projDir, "--json")
	if code != 0 {
		t.Fatalf("agent memory create failed (%d): out=%s err=%s", code, out, errOut)
	}
	var env struct {
		OK     bool              `json:"ok"`
		Result map[string]string `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || !env.OK || env.Result["path"] == "" {
		t.Fatalf("invalid memory create json: %s", out)
	}
	memPath := env.Result["path"]
	code, out, errOut = runCLI(t, posseHome, "agent", "memory", "list", "--dir", projDir, "--json")
	if code != 0 || !strings.Contains(out, "build-notes") {
		t.Fatalf("agent memory list failed (%d): out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, posseHome, "agent", "memory", "read", memPath, "--dir", projDir, "--json")
	if code != 0 || !strings.Contains(out, "build rules") {
		t.Fatalf("agent memory read failed (%d): out=%s err=%s", code, out, errOut)
	}

	// 4. agent instructions create / list / read
	code, out, errOut = runCLI(t, posseHome, "agent", "instructions", "create", "--kind", "agents_md", "--dir", projDir, "--json")
	if code != 0 {
		t.Fatalf("agent instructions create failed (%d): out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, posseHome, "agent", "instructions", "list", "--dir", projDir, "--json")
	if code != 0 || !strings.Contains(out, "AGENTS.md") {
		t.Fatalf("agent instructions list failed (%d): out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, posseHome, "agent", "instructions", "read", filepath.Join(projDir, "AGENTS.md"), "--dir", projDir, "--json")
	if code != 0 {
		t.Fatalf("agent instructions read failed (%d): out=%s err=%s", code, out, errOut)
	}

	// 5. 错误路径校验
	for _, bad := range [][]string{
		{"agent", "memory", "create"},
		{"agent", "memory", "read"},
		{"agent", "instructions", "create"},
		{"agent", "instructions", "read", "/nonexistent/file.md", "--dir", projDir},
	} {
		if code, _, _ := runCLI(t, posseHome, bad...); code == 0 {
			t.Fatalf("expected non-zero exit for %v", bad)
		}
	}
}
