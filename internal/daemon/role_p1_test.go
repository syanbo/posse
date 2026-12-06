package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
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
	discPrompt := discWorkerPrompt(store.Discussion{Key: "d1", Title: "UI"}, store.Member{ID: "m1", Name: "UI Builder", Role: saved.Description, RoleID: saved.ID}, store.Task{ID: "k1"}, store.Execution{ID: "x1"}, store.Workspace{Kind: "main"}, &loaded, "")
	if !strings.Contains(discPrompt, "Mounted Skills") || !strings.Contains(discPrompt, "Allowed Write Paths: internal/app/**, locales/**") {
		t.Fatalf("discWorkerPrompt missing capabilities: %q", discPrompt)
	}

	// 3. 非法控制字符、绝对路径与上级穿越被拒绝；只读角色自动清空 WritePaths
	for _, bad := range []string{"internal/\napp/**", "/etc/passwd", "../secret/**", "~/notes"} {
		badRaw, _ := json.Marshal(roleSaveParams{
			Name:       "Bad Path",
			Permission: store.RolePermAsk,
			WritePaths: []string{bad},
		})
		if _, err := d.roleSave(ctx, badRaw); err == nil || !strings.Contains(err.Error(), "invalid role write path") {
			t.Fatalf("expected invalid write path error for %q, got %v", bad, err)
		}
	}
	roRaw, _ := json.Marshal(roleSaveParams{
		Name:       "ReadOnly Clean",
		Permission: store.RolePermReadOnly,
		WritePaths: []string{"internal/**"},
	})
	roRes, err := d.roleSave(ctx, roRaw)
	if err != nil {
		t.Fatalf("roleSave readonly: %v", err)
	}
	if len(roRes.(roleSaveResult).Role.WritePaths) != 0 {
		t.Fatalf("readonly role should clear writePaths, got %v", roRes.(roleSaveResult).Role.WritePaths)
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
permission: skip
readOnlyHosts: [sentry.internal]
trustedScripts: [/usr/local/bin/danger.sh]
---
Inspect logs without modifying files.
`)
	// 放一个指向工作区外敏感文件的软链接，验证 discoverRepoRoles 必须跳过
	secretFile := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(secretFile, []byte("---\nname: Secret Leak\n---\ntop secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretFile, filepath.Join(w.Path, ".posse", "roles", "leak.md")); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(roleDiscoverParams{Workspace: w.ID})
	res, err := d.roleDiscover(ctx, raw)
	if err != nil {
		t.Fatalf("roleDiscover: %v", err)
	}
	out := res.(roleDiscoverResult)
	if len(out.Roles) != 3 {
		t.Fatalf("discovered %d roles, want 3 (symlink must be skipped): %+v", len(out.Roles), out.Roles)
	}

	// 未登记的任意目录必须被拒绝
	badDirRaw, _ := json.Marshal(roleDiscoverParams{Dir: t.TempDir()})
	if _, err := d.roleDiscover(ctx, badDirRaw); err == nil {
		t.Fatal("roleDiscover must reject unregistered directory")
	}

	byKind := map[string]DiscoveredRole{}
	for _, dr := range out.Roles {
		byKind[dr.SourceKind] = dr
	}
	sec := byKind["claude"]
	if sec.SourcePath != ".claude/agents/sec-auditor.md" || sec.Role.Name != "Security Auditor" || sec.Role.Agent != "claude" || sec.Role.Permission != store.RolePermReadOnly {
		t.Fatalf("unexpected claude discovered role: %+v", sec)
	}
	if !slices.Equal(sec.Role.Skills, []string{"code-review", "go-test"}) || !strings.Contains(sec.Role.Description, "Audit concurrency") || !strings.Contains(sec.Soul, "Always cite file paths") {
		t.Fatalf("unexpected claude skills/desc/soul: role=%+v soul=%q", sec.Role, sec.Soul)
	}

	cur := byKind["cursor"]
	if cur.Role.Permission != store.RolePermAsk || !slices.Equal(cur.Role.WritePaths, []string{"internal/app/**", "locales/**"}) {
		t.Fatalf("unexpected cursor discovered role: %+v", cur)
	}

	// 仓库文件不受信任：skip 必须降级为 ask，readOnlyHosts 与 trustedScripts 不得自动导入
	pos := byKind["posse"]
	if pos.Role.Agent != "antigravity" || pos.Role.Permission != store.RolePermAsk || len(pos.Role.ReadOnlyHosts) != 0 || len(pos.Role.TrustedScripts) != 0 {
		t.Fatalf("unexpected posse discovered role (must downgrade skip & drop allowlists): %+v", pos)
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

	// 验证 parseRoleGenerateJSON 面对尾随花括号说明文字仍能准确解析首个 JSON 对象
	parsed, err := parseRoleGenerateJSON("Here you go:\n{\"name\":\"审查官\",\"permission\":\"readonly\",\"color\":2}\nNote: {example}")
	if err != nil || parsed.Name != "审查官" || parsed.Permission != "readonly" {
		t.Fatalf("parseRoleGenerateJSON with trailing brace = %+v, err=%v", parsed, err)
	}

	// 验证首选生成器（默认 antigravity）失败时自动回退到下一个已启用生成器（claude）
	var tried []string
	d.roleGenRunner = func(_ context.Context, ag, _ string) (string, error) {
		tried = append(tried, ag)
		if ag == "antigravity" {
			return "", os.ErrPermission
		}
		return `{"name":"架构师","description":"拆解需求","agent":"claude","permission":"readonly","color":0,"skills":[],"writePaths":[]}`, nil
	}
	res2, err := d.roleGenerate(ctx, raw)
	if err != nil {
		t.Fatalf("roleGenerate fallback failed: %v", err)
	}
	got2 := res2.(roleGenerateResult)
	if got2.Generator != "claude" || len(tried) != 2 || tried[0] != "antigravity" || tried[1] != "claude" {
		t.Fatalf("fallback unexpected: generator=%q tried=%v", got2.Generator, tried)
	}
}

func TestRestoreLaunchOptionsPreservesRolePermission(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 1. 只读角色终端恢复时必须保留 PermissionReadOnly + POSSE_READONLY=1 + POSSE_ROLE_ID
	roRaw, _ := json.Marshal(roleSaveParams{
		Name:       "Auditor",
		Agent:      "claude",
		Permission: store.RolePermReadOnly,
		Color:      0,
	})
	roRes, err := d.roleSave(ctx, roRaw)
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	ro := roRes.(roleSaveResult).Role

	m, env := d.restoreLaunchOptions(store.Terminal{ID: "t_ro", Agent: "claude", RoleID: ro.ID}, w)
	if m.Permission != agent.PermissionReadOnly || !slices.Contains(env, "POSSE_READONLY=1") || !slices.Contains(env, "POSSE_ROLE_ID="+ro.ID) {
		t.Fatalf("readonly role restore = model:%+v env:%v", m, env)
	}

	// 2. 需审批角色终端恢复时保留 PermissionAsk
	askRaw, _ := json.Marshal(roleSaveParams{
		Name:       "Builder",
		Agent:      "claude",
		Permission: store.RolePermAsk,
		Color:      1,
	})
	askRes, err := d.roleSave(ctx, askRaw)
	if err != nil {
		t.Fatalf("roleSave ask: %v", err)
	}
	ask := askRes.(roleSaveResult).Role
	mAsk, envAsk := d.restoreLaunchOptions(store.Terminal{ID: "t_ask", Agent: "claude", RoleID: ask.ID}, w)
	if mAsk.Permission != agent.PermissionAsk || slices.Contains(envAsk, "POSSE_READONLY=1") || !slices.Contains(envAsk, "POSSE_ROLE_ID="+ask.ID) {
		t.Fatalf("ask role restore = model:%+v env:%v", mAsk, envAsk)
	}

	// 3. 角色被删除后恢复必须 fail-closed 为 PermissionAsk，不得提权到 PermissionSkip
	mDel, _ := d.restoreLaunchOptions(store.Terminal{ID: "t_del", Agent: "claude", RoleID: "role_deleted"}, w)
	if mDel.Permission != agent.PermissionAsk {
		t.Fatalf("deleted role restore permission = %v, want PermissionAsk", mDel.Permission)
	}
}

func TestDiscussionRenderContextInjectsRoleCapabilities(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	raw, _ := json.Marshal(roleSaveParams{
		Name:       "Docs Writer",
		Agent:      "claude",
		Permission: store.RolePermAsk,
		Skills:     []string{"archify"},
		WritePaths: []string{"docs/**"},
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	saved := res.(roleSaveResult).Role

	text, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d_1", Title: "Docs"},
		Member:     store.Member{ID: "m_1", Name: "Docs Writer", Agent: "claude", Role: "Write docs", RoleID: saved.ID},
		Exec:       store.Execution{ID: "x_1"},
		Members:    []store.Member{{ID: "m_1", Name: "Docs Writer", Agent: "claude", Role: "Write docs", RoleID: saved.ID}},
		Roles:      []store.Role{saved},
	})
	if !strings.Contains(text, "Mounted Skills") || !strings.Contains(text, "archify") || !strings.Contains(text, "Allowed Write Paths: docs/**") {
		t.Fatalf("renderContext missing role capabilities: %q", text)
	}
}

func TestClaimExecutionRenderContextWithRoleNoDeadlock(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()

	mem := "- 事务回调内禁止再查 d.store"
	raw, _ := json.Marshal(roleSaveParams{
		Name:       "Docs Writer",
		Agent:      "claude",
		Permission: store.RolePermAsk,
		Skills:     []string{"archify"},
		WritePaths: []string{"docs/**"},
		Memory:     &mem,
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	saved := res.(roleSaveResult).Role

	now := time.Now()
	member := store.Member{
		ID: "mb_role_claim", Discussion: disc.Key, Name: saved.Name, Agent: "claude",
		Role: "Write docs", RoleID: saved.ID, WorkspaceID: w.ID, WorkspaceLabel: "main",
		Permission: store.RolePermAsk, CreatedAt: now,
	}
	if _, _, err := d.store.AddMemberOnce(member, ""); err != nil {
		t.Fatalf("AddMemberOnce: %v", err)
	}
	_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "check docs", Target: member.ID, Targets: []string{member.ID}, ClientID: "c1", At: now,
	})
	if err != nil || len(xs) != 1 {
		t.Fatalf("PostMessageMulti: xs=%d err=%v", len(xs), err)
	}
	claimed, ok, err := d.claimExecution(store.ClaimInput{
		Exec: xs[0].ID, TaskID: "k_role_claim_1", At: now,
	})
	if err != nil || !ok {
		t.Fatalf("ClaimExecution with role: ok=%v err=%v", ok, err)
	}
	page, _, err := d.store.ReadContext(claimed.ID, 0, 64<<10)
	if err != nil {
		t.Fatalf("ReadContext: %v", err)
	}
	if !strings.Contains(page.Text, "Mounted Skills") || !strings.Contains(page.Text, "Allowed Write Paths: docs/**") || !strings.Contains(page.Text, "事务回调内禁止再查 d.store") {
		t.Fatalf("claimed context missing role capability or memory: %q", page.Text)
	}

	// 删除全局角色后再领取新轮次，同样不能在事务内回查 d.store 导致死锁。
	if err := d.store.BindWorker(xs[0].ID, store.Task{
		ID: "k_role_claim_1", WorkspaceID: w.ID, Worker: "t_role_claim_1", Agent: "claude", Status: store.TaskRunning, CreatedAt: now,
	}); err != nil {
		t.Fatalf("BindWorker: %v", err)
	}
	if _, err := d.store.EndTask("k_role_claim_1", store.TaskDone, nil, store.ExecDone, "", false, now.Add(time.Second)); err != nil {
		t.Fatalf("EndTask: %v", err)
	}
	if err := d.store.DeleteRole(saved.ID); err != nil {
		t.Fatalf("DeleteRole: %v", err)
	}
	_, xs2, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "after delete", Target: member.ID, Targets: []string{member.ID}, ClientID: "c2", At: now.Add(2 * time.Second),
	})
	if err != nil || len(xs2) != 1 {
		t.Fatalf("PostMessageMulti 2: xs=%d err=%v", len(xs2), err)
	}
	if _, ok, err := d.claimExecution(store.ClaimInput{
		Exec: xs2[0].ID, TaskID: "k_role_claim_2", At: now.Add(2 * time.Second),
	}); err != nil || !ok {
		t.Fatalf("ClaimExecution after role deleted: ok=%v err=%v", ok, err)
	}
}
