package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/store"
)

func TestRoleSkillsWritePathsAndPromptInjection(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 保存带 Skills 与 WritePaths 的角色并校验持久化
	raw, _ := json.Marshal(roleSaveParams{
		Name:           "UI Builder",
		Description:    "Build desktop UI cleanly.",
		Agent:          "claude",
		Permission:     store.RolePermAsk,
		Color:          1,
		Skills:         []string{"ui-design", "go-test", "ui-design"},
		WritePaths:     []string{"internal/app/**", "locales/**"},
		ReadOnlyHosts:  []string{"docs.example.com"},
		TrustedScripts: []string{"/usr/local/bin/check.sh"},
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	saved := res.(roleSaveResult).Role
	if !slices.Equal(saved.Skills, []string{"ui-design", "go-test"}) {
		t.Fatalf("saved.Skills = %v, want [ui-design go-test]", saved.Skills)
	}
	if !slices.Equal(saved.WritePaths, []string{"internal/app/**", "locales/**"}) {
		t.Fatalf("saved.WritePaths = %v", saved.WritePaths)
	}
	loaded, err := d.store.Role(saved.ID)
	if err != nil || !slices.Equal(loaded.Skills, saved.Skills) || !slices.Equal(loaded.WritePaths, saved.WritePaths) {
		t.Fatalf("loaded role = %+v, err=%v", loaded, err)
	}

	// 2. SessionStart roleBrief 与讨论 worker prompt 均注入挂载技能与可写路径
	brief := d.roleBrief(saved.ID)
	if !strings.Contains(brief, "Mounted Skills") || !strings.Contains(brief, "ui-design, go-test") || !strings.Contains(brief, "Allowed Write Paths: internal/app/**, locales/**") {
		t.Fatalf("roleBrief missing capabilities: %q", brief)
	}
	discPrompt := discWorkerPrompt(store.Discussion{Key: "d1", Title: "UI"}, store.Member{ID: "m1", Name: "UI Builder", Role: saved.Description, RoleID: saved.ID}, store.Task{ID: "k1"}, store.Execution{ID: "x1"}, store.Workspace{Kind: "main"}, &loaded)
	if !strings.Contains(discPrompt, "Mounted Skills") || !strings.Contains(discPrompt, "Allowed Write Paths: internal/app/**, locales/**") {
		t.Fatalf("discWorkerPrompt missing capabilities: %q", discPrompt)
	}

	// 3. 非法换行符被拒绝
	badRaw, _ := json.Marshal(roleSaveParams{
		Name:       "Bad Path",
		Permission: store.RolePermAsk,
		WritePaths: []string{"internal/\napp/**"},
	})
	if _, err := d.roleSave(ctx, badRaw); err == nil || !strings.Contains(err.Error(), "invalid role write path") {
		t.Fatalf("expected invalid write path error, got %v", err)
	}
}

func TestRoleDiscoverRepoFiles(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(w.Path, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".claude/agents/sec-auditor.md", `---
name: Security Auditor
description: Audit concurrency and auth boundaries.
disallowedTools: [Edit, Write]
skills:
  - code-review
  - go-test
---
Always cite file paths and line numbers.
`)
	mustWrite(".cursor/agents/ui-polisher.md", `---
name: UI Polisher
description: Polish layout spacing
writePaths: [internal/app/**, locales/**]
---
Keep components aligned with design tokens.
`)
	mustWrite(".posse/roles/triage.md", `---
name: Triage Helper
agent: antigravity
permission: readonly
readOnlyHosts: [sentry.internal]
---
Inspect logs without modifying files.
`)

	raw, _ := json.Marshal(roleDiscoverParams{Workspace: w.ID})
	res, err := d.roleDiscover(ctx, raw)
	if err != nil {
		t.Fatalf("roleDiscover: %v", err)
	}
	out := res.(roleDiscoverResult)
	if len(out.Roles) != 3 {
		t.Fatalf("discovered %d roles, want 3: %+v", len(out.Roles), out.Roles)
	}

	byKind := map[string]DiscoveredRole{}
	for _, dr := range out.Roles {
		byKind[dr.SourceKind] = dr
	}
	sec := byKind["claude"]
	if sec.SourcePath != ".claude/agents/sec-auditor.md" || sec.Role.Name != "Security Auditor" || sec.Role.Agent != "claude" || sec.Role.Permission != store.RolePermReadOnly {
		t.Fatalf("unexpected claude discovered role: %+v", sec)
	}
	if !slices.Equal(sec.Role.Skills, []string{"code-review", "go-test"}) || !strings.Contains(sec.Role.Description, "Always cite file paths") {
		t.Fatalf("unexpected claude skills/desc: %+v", sec.Role)
	}

	cur := byKind["cursor"]
	if cur.Role.Permission != store.RolePermAsk || !slices.Equal(cur.Role.WritePaths, []string{"internal/app/**", "locales/**"}) {
		t.Fatalf("unexpected cursor discovered role: %+v", cur)
	}

	pos := byKind["posse"]
	if pos.Role.Agent != "antigravity" || pos.Role.Permission != store.RolePermReadOnly || !slices.Equal(pos.Role.ReadOnlyHosts, []string{"sentry.internal"}) {
		t.Fatalf("unexpected posse discovered role: %+v", pos)
	}
}

func TestRoleGenerateWithRunner(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 空 prompt 报错
	if _, err := d.roleGenerate(ctx, []byte(`{"prompt":"  "}`)); err == nil || !strings.Contains(err.Error(), "role prompt is required") {
		t.Fatalf("expected prompt required error, got %v", err)
	}

	// 注入测试 runner：返回带 markdown 围栏的 JSON，且包含未安装技能名与只读角色的 writePaths
	d.roleGenRunner = func(_ context.Context, ag, prompt string) (string, error) {
		if !strings.Contains(prompt, "ui-design") {
			t.Fatalf("prompt missing available skills: %q", prompt)
		}
		return "```json\n" + `{
			"name": "并发审查官",
			"description": "检查 Go goroutine 与锁序安全，只提结论不改文件。",
			"agent": "codex",
			"permission": "readonly",
			"color": 3,
			"skills": ["code-review", "invented-skill"],
			"writePaths": ["internal/**"]
		}` + "\n```", nil
	}

	raw, _ := json.Marshal(roleGenerateParams{
		Prompt:          "专注 Go 并发与锁安全的代码审查官",
		AvailableSkills: []string{"ui-design", "code-review"},
		Locale:          "zh-Hans",
	})
	res, err := d.roleGenerate(ctx, raw)
	if err != nil {
		t.Fatalf("roleGenerate: %v", err)
	}
	got := res.(roleGenerateResult)
	if got.Role.Name != "并发审查官" || got.Role.Permission != store.RolePermReadOnly || got.Role.Color != 3 {
		t.Fatalf("unexpected generated role: %+v", got)
	}
	// 未安装的技能必须被过滤，只读角色的 writePaths 必须被清空
	if !slices.Equal(got.Role.Skills, []string{"code-review"}) {
		t.Fatalf("skills not filtered to installed set: %v", got.Role.Skills)
	}
	if len(got.Role.WritePaths) != 0 {
		t.Fatalf("readonly role should drop writePaths, got %v", got.Role.WritePaths)
	}
}
