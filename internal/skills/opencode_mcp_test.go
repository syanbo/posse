package skills

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestScanOpenCodeSkillsAndMCP(t *testing.T) {
	h := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	// OpenCode 用户级技能与项目级技能
	skill(t, filepath.Join(h, ".config", "opencode", "skills", "oc-only"), "oc-only", "")
	repo := filepath.Join(t.TempDir(), "repo")
	write(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	skill(t, filepath.Join(repo, ".opencode", "skills", "oc-proj"), "oc-proj", "")

	cat := Scan(Options{Home: h, Dir: repo})
	if got := states(find(t, cat, "oc-only", ScopeUser)); got != [NumAgents]State{Unseen, Unseen, Unseen, Unseen, On} {
		t.Fatalf("oc-only states = %v", got)
	}
	if got := states(find(t, cat, "oc-proj", ScopeProject)); got != [NumAgents]State{Unseen, Unseen, Unseen, Unseen, On} {
		t.Fatalf("oc-proj states = %v", got)
	}

	// OpenCode opencode.jsonc 的 mcp.servers（含 JSONC 注释、尾逗号、enabled=false）
	write(t, filepath.Join(h, ".config", "opencode", "opencode.jsonc"), `{
		// OpenCode v2 MCP 配置
		"mcp": {
			"servers": {
				"playwright": {
					"type": "local",
					"command": ["npx", "@playwright/mcp@latest"],
					"environment": {"HEADLESS": "1"},
				},
				"disabled-remote": {
					"type": "remote",
					"url": "https://mcp.example.com/sse",
					"headers": {"Authorization": "Bearer x"},
					"enabled": false,
				},
			},
		},
	}`)

	// 项目级 opencode.jsonc：新增项目 MCP，同时仅用 enabled=false 禁用用户级 playwright
	write(t, filepath.Join(repo, "opencode.jsonc"), `{
		// 项目 MCP
		"mcp": {
			"proj-mcp": {
				"type": "local",
				"command": ["echo", "ok"]
			},
			"playwright": {
				"enabled": false
			}
		}
	}`)

	mcat := ScanMCP(context.Background(), MCPOptions{Home: h, Dir: repo})
	findSrv := func(name string) MCPServer {
		for _, s := range mcat.Servers {
			if s.Name == name {
				return s
			}
		}
		t.Fatalf("missing MCP server %s in %+v", name, mcat.Servers)
		return MCPServer{}
	}
	pw := findSrv("playwright")
	if pw.Agents[OpenCode].State != Off || len(pw.Defs) != 1 || pw.Defs[0].Command != "npx" || !slices.Equal(pw.Defs[0].EnvKeys, []string{"HEADLESS"}) {
		t.Fatalf("playwright project disable override = %+v", pw)
	}
	rem := findSrv("disabled-remote")
	if rem.Agents[OpenCode].State != Off || len(rem.Defs) != 1 || rem.Defs[0].URL != "https://mcp.example.com/sse" {
		t.Fatalf("disabled-remote = %+v", rem)
	}
	pm := findSrv("proj-mcp")
	if pm.Agents[OpenCode].State != On || len(pm.Defs) != 1 || pm.Defs[0].Command != "echo" {
		t.Fatalf("proj-mcp = %+v", pm)
	}
}
