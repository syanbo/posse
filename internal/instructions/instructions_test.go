package instructions

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/skills"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanDedupSymlinksAndScopes(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	sub := filepath.Join(repo, "packages", "web")
	writeFile(t, filepath.Join(repo, ".git"), "gitdir: /tmp/fake\n")

	// 全局统一源 ~/.agents/AGENTS.md，被 4 家软链指向同一真实文件
	master := filepath.Join(home, ".agents", "AGENTS.md")
	writeFile(t, master, "# Global rules\nline 2\n")
	for _, link := range []string{
		filepath.Join(home, ".claude", "CLAUDE.md"),
		filepath.Join(home, ".codex", "AGENTS.md"),
		filepath.Join(home, ".grok", "AGENTS.md"),
		filepath.Join(home, ".gemini", "config", "AGENTS.md"),
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(master, link); err != nil {
			t.Fatal(err)
		}
	}
	// OpenCode 全局 AGENTS.md
	ocDir := filepath.Join(home, ".config", "opencode")
	writeFile(t, filepath.Join(ocDir, "AGENTS.md"), "# OpenCode global\n")

	// 项目根与子目录的指令和规则
	writeFile(t, filepath.Join(repo, "AGENTS.md"), "# Repo rules\n")
	writeFile(t, filepath.Join(sub, "CLAUDE.local.md"), "# Local override\n")
	writeFile(t, filepath.Join(repo, ".claude", "rules", "style.md"), "# Style\n")
	writeFile(t, filepath.Join(repo, ".agents", "rules", "safety.md"), "# Safety\n")
	// Codex 命令审批规则不应混进 Prompt 指令
	writeFile(t, filepath.Join(home, ".codex", "rules", "default.rules"), "allow\n")

	cat := Scan(Options{
		Home:              home,
		Dir:               sub,
		CodexHome:         filepath.Join(home, ".codex"),
		OpenCodeConfigDir: ocDir,
	})

	byName := map[string]Entry{}
	for _, e := range cat.Entries {
		key := string(e.Scope) + ":" + e.Name
		byName[key] = e
	}

	// 全局软链应合并成一条，且 4 家都标记为 On
	gMaster, ok := byName["global:AGENTS.md"]
	if !ok {
		// global 里有 ~/.agents/AGENTS.md 与 opencode/AGENTS.md 两条，按 Real 精确查
		t.Fatalf("missing global AGENTS.md in %+v", cat.Entries)
	}
	_ = gMaster
	realMaster, _ := filepath.EvalSymlinks(master)
	idx := slices.IndexFunc(cat.Entries, func(e Entry) bool { return e.Real == realMaster })
	if idx < 0 {
		t.Fatalf("merged master not found: %+v", cat.Entries)
	}
	merged := cat.Entries[idx]
	for _, ag := range []skills.Agent{skills.Claude, skills.Codex, skills.Grok, skills.Antigravity} {
		if merged.Agents[ag].State != skills.On {
			t.Errorf("master agent %s state = %v, want On", ag, merged.Agents[ag].State)
		}
	}
	if merged.Agents[skills.OpenCode].State != skills.Unseen {
		t.Errorf("master opencode state = %v, want Unseen", merged.Agents[skills.OpenCode].State)
	}
	if merged.Lines != 2 {
		t.Errorf("master lines = %d, want 2", merged.Lines)
	}

	// 确认项目级排在全局之前，且子目录 depth=0 排在仓库根 depth=2 之前
	firstGlobal := slices.IndexFunc(cat.Entries, func(e Entry) bool { return e.Scope == ScopeGlobal })
	if firstGlobal <= 0 {
		t.Fatalf("expected project entries before global, got %+v", cat.Entries)
	}
	if cat.Entries[0].Name != "CLAUDE.local.md" || cat.Entries[0].Depth != 0 {
		t.Errorf("first entry = %+v, want sub/CLAUDE.local.md depth 0", cat.Entries[0])
	}

	// 确认 default.rules 不在结果中
	for _, e := range cat.Entries {
		if strings.HasSuffix(e.Path, ".rules") {
			t.Errorf("codex .rules should be excluded: %s", e.Path)
		}
	}
}

func TestScanGrokCompatAndExtraDirs(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	extra := filepath.Join(home, "team-rules")
	writeFile(t, filepath.Join(repo, ".git"), "")
	writeFile(t, filepath.Join(home, ".grok", "config.toml"), `
[paths]
extra_rule_dirs = ["~/team-rules"]

[compat.claude]
rules = false
agents = false
`)
	writeFile(t, filepath.Join(extra, "team.md"), "# Team\n")
	writeFile(t, filepath.Join(repo, ".claude", "rules", "only-claude.md"), "# Claude only\n")

	cat := Scan(Options{Home: home, Dir: repo, CodexHome: filepath.Join(home, ".codex"), OpenCodeConfigDir: filepath.Join(home, ".config", "opencode")})

	var foundTeam, foundClaude bool
	for _, e := range cat.Entries {
		switch e.Name {
		case "team.md":
			foundTeam = true
			if e.Scope != ScopeGlobal || e.Agents[skills.Grok].State != skills.On {
				t.Errorf("team.md entry = %+v", e)
			}
		case "only-claude.md":
			foundClaude = true
			if e.Agents[skills.Claude].State != skills.On || e.Agents[skills.Grok].State != skills.Unseen {
				t.Errorf("only-claude.md should only be On for Claude when grok compat.claude.rules=false: %+v", e)
			}
		}
	}
	if !foundTeam || !foundClaude {
		t.Fatalf("missing expected entries: team=%v claude=%v", foundTeam, foundClaude)
	}
}

func TestCreateInstructionTemplates(t *testing.T) {
	dir := t.TempDir()

	p, err := Create(dir, KindAgentsMD, "")
	if err != nil {
		t.Fatalf("Create AGENTS.md: %v", err)
	}
	if p != filepath.Join(dir, "AGENTS.md") {
		t.Fatalf("path = %q", p)
	}
	// 重复创建应返回 ExistsError，不覆盖
	if _, err := Create(dir, KindAgentsMD, ""); !errors.As(err, new(ExistsError)) {
		t.Fatalf("duplicate Create error = %v, want ExistsError", err)
	}

	// 规则文件自动补 .md，且大写 .MD 归一为 .md 不出现双后缀
	rp, err := Create(dir, KindClaudeRule, "code-style")
	if err != nil {
		t.Fatalf("Create claude rule: %v", err)
	}
	if rp != filepath.Join(dir, ".claude", "rules", "code-style.md") {
		t.Fatalf("rule path = %q", rp)
	}
	upper, err := Create(dir, KindGrokRule, "STYLE.MD")
	if err != nil {
		t.Fatalf("Create upper .MD rule: %v", err)
	}
	if upper != filepath.Join(dir, ".grok", "rules", "STYLE.md") {
		t.Fatalf("upper rule path = %q, want STYLE.md", upper)
	}

	// 拒绝路径穿越和非法名称
	for _, bad := range []string{"", "../escape", "a/b", ".hidden"} {
		if _, err := Create(dir, KindGrokRule, bad); err == nil {
			t.Errorf("Create(%q) should fail", bad)
		}
	}
}

func TestScanRecursiveRulesOpenCodeJSONCAndOverrideShadow(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	sub := filepath.Join(repo, "apps", "web")
	writeFile(t, filepath.Join(repo, ".git"), "")

	// 嵌套规则目录与 Antigravity _agents 目录
	writeFile(t, filepath.Join(repo, ".claude", "rules", "frontend", "react.md"), "# React\n")
	writeFile(t, filepath.Join(repo, "_agents", "rules", "deploy.md"), "# Deploy\n")

	// 同目录 AGENTS.override.md 遮蔽 Codex 对 AGENTS.md 的读取
	writeFile(t, filepath.Join(repo, "AGENTS.md"), "# Base\n")
	writeFile(t, filepath.Join(repo, "AGENTS.override.md"), "# Override\n")

	// 仓库根 opencode.jsonc（含注释、尾逗号、** 递归通配，以及引用全局文件不吞并全局分组）
	globalMaster := filepath.Join(home, ".agents", "AGENTS.md")
	writeFile(t, globalMaster, "# Global\n")
	writeFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "")
	_ = os.Remove(filepath.Join(home, ".claude", "CLAUDE.md"))
	if err := os.Symlink(globalMaster, filepath.Join(home, ".claude", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "docs", "nested", "guide.md"), "# Guide\n")
	writeFile(t, filepath.Join(repo, "opencode.jsonc"), `{
  // comment
  "instructions": [
    "docs/**/*.md",
    "~/.agents/AGENTS.md",
  ],
}`)

	cat := Scan(Options{Home: home, Dir: sub})
	realMaster, _ := filepath.EvalSymlinks(globalMaster)
	var gotNestedClaude, gotAgyUnderscore, gotGuide, gotShadow, gotGlobalMaster bool
	for _, e := range cat.Entries {
		switch {
		case e.Name == "react.md" && e.Agents[skills.Claude].State == skills.On:
			gotNestedClaude = true
		case e.Name == "deploy.md" && e.Agents[skills.Antigravity].State == skills.On:
			gotAgyUnderscore = true
		case e.Name == "guide.md" && e.Scope == ScopeProject && e.Agents[skills.OpenCode].State == skills.On:
			gotGuide = true
		case e.Name == "AGENTS.md" && e.Scope == ScopeProject && e.Agents[skills.Codex].State == skills.Shadowed:
			gotShadow = true
		case e.Real == realMaster && e.Scope == ScopeGlobal && e.Agents[skills.OpenCode].State == skills.On && e.Agents[skills.Claude].State == skills.On:
			gotGlobalMaster = true
		}
	}
	if !gotNestedClaude || !gotAgyUnderscore || !gotGuide || !gotShadow || !gotGlobalMaster {
		t.Fatalf("missing expected results: nested=%v agy=%v guide=%v shadow=%v globalMaster=%v\nentries=%+v",
			gotNestedClaude, gotAgyUnderscore, gotGuide, gotShadow, gotGlobalMaster, cat.Entries)
	}
}
