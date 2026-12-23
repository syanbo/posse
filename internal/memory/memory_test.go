package memory

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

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

func TestEncodeClaudePath(t *testing.T) {
	cases := map[string]string{
		"/Users/dengbo/Desktop/AI/Apps/posse": "-Users-dengbo-Desktop-AI-Apps-posse",
		"/Users/dengbo/.config/rex":           "-Users-dengbo--config-rex",
		"/Users/dengbo/Desktop/Works/app_av4": "-Users-dengbo-Desktop-Works-app-av4",
		"/Users/x/项目/app":                     "-Users-x----app",
		"/Users/x/😀/app":                      "-Users-x----app", // 代理对占 2 个 UTF-16 码元
	}
	for in, want := range cases {
		if got := EncodeClaudePath(in); got != want {
			t.Errorf("EncodeClaudePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScanClaudeGrokAndCodex(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "posse")
	writeFile(t, filepath.Join(repo, ".git", "config"), "[remote \"origin\"]\n\turl = git@github.com:syanbo/posse.git\n")

	// 1. Claude 项目记忆（worktree 通过 .git 文件指回主仓也能找到）
	wt := filepath.Join(t.TempDir(), "posse-wt")
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt1")+"\n")
	writeFile(t, filepath.Join(repo, ".git", "worktrees", "wt1", "commondir"), "../..\n")

	claudeMem := filepath.Join(home, ".claude", "projects", EncodeClaudePath(repo), "memory")
	writeFile(t, filepath.Join(claudeMem, "MEMORY.md"), "- [UI Taste](feedback-ui.md)\n")
	writeFile(t, filepath.Join(claudeMem, "feedback-ui.md"), "---\nname: UI Taste\ndescription: Keep layout restrained\ntype: feedback\n---\nDetails\n")

	// 2. Grok memory-v2（工作区 repo_key 匹配 + _inbox 只读 + 全局）
	writeFile(t, filepath.Join(home, ".grok", "config.toml"), "[memory_v2]\nenabled = true\n")
	grokWS := filepath.Join(home, ".grok", "memory-v2", "workspaces", "posse-819404b7")
	writeFile(t, filepath.Join(grokWS, "MEMORY.md"), "# Generated index\n")
	writeFile(t, filepath.Join(grokWS, "topics", "daemon-home.md"), "# Posse daemon home\nHow POSSE_HOME is resolved.\n")
	writeFile(t, filepath.Join(grokWS, "observations", "_inbox", "obs-1.md"), "# Pending obs\nWait for dream.\n")
	initGrokStateDB(t, filepath.Join(grokWS, "memory_state.sqlite"), "syanbo/posse")

	grokGlobal := filepath.Join(home, ".grok", "memory-v2", "global")
	writeFile(t, filepath.Join(grokGlobal, "topics", "user-lang.md"), "# Language\nAlways answer in Chinese.\n")

	// 3. Codex memories_2.sqlite（自动选高版本）只读条目
	codexDir := filepath.Join(home, ".codex")
	initCodexDB(t, filepath.Join(codexDir, "memories_1.sqlite"), "old-note")
	initCodexDB(t, filepath.Join(codexDir, "memories_2.sqlite"), "codex-note")

	cat := Scan(Options{Home: home, Dir: wt, CodexHome: codexDir})
	if cat.GrokEnabled == nil || !*cat.GrokEnabled {
		t.Fatalf("GrokEnabled = %v, want true", cat.GrokEnabled)
	}
	if cat.ClaudeMemoryDir != claudeMem {
		t.Errorf("ClaudeMemoryDir = %q, want %q", cat.ClaudeMemoryDir, claudeMem)
	}
	if cat.GrokWorkspaceDir != grokWS {
		t.Errorf("GrokWorkspaceDir = %q, want %q", cat.GrokWorkspaceDir, grokWS)
	}

	var gotClaudeIdx, gotClaudeTopic, gotGrokIdx, gotGrokTopic, gotGrokInboxRO, gotGrokGlobal, gotCodex bool
	for _, e := range cat.Entries {
		switch {
		case e.Agent == skills.Claude && e.IsIndex:
			gotClaudeIdx = true
		case e.Agent == skills.Claude && e.Title == "UI Taste" && e.Kind == TypeFeedback && e.Description == "Keep layout restrained":
			gotClaudeTopic = true
		case e.Agent == skills.Grok && e.Scope == ScopeProject && e.IsIndex && e.ReadOnly:
			gotGrokIdx = true
		case e.Agent == skills.Grok && e.Scope == ScopeProject && e.Title == "Posse daemon home" && !e.ReadOnly:
			gotGrokTopic = true
		case e.Agent == skills.Grok && e.Scope == ScopeProject && e.Kind == "inbox" && e.ReadOnly:
			gotGrokInboxRO = true
		case e.Agent == skills.Grok && e.Scope == ScopeGlobal && e.Title == "Language":
			gotGrokGlobal = true
		case e.Agent == skills.Codex && e.ReadOnly && e.Title == "codex-note" && e.Content != "":
			gotCodex = true
		}
	}
	if !gotClaudeIdx || !gotClaudeTopic || !gotGrokIdx || !gotGrokTopic || !gotGrokInboxRO || !gotGrokGlobal || !gotCodex {
		t.Fatalf("missing expected memory entries: claudeIdx=%v claudeTopic=%v grokIdx=%v grokTopic=%v grokInboxRO=%v grokGlobal=%v codex=%v\nall=%+v",
			gotClaudeIdx, gotClaudeTopic, gotGrokIdx, gotGrokTopic, gotGrokInboxRO, gotGrokGlobal, gotCodex, cat.Entries)
	}
	// Targets 应包含 Claude 项目、Grok 项目、Grok 全局共 3 个
	if len(cat.Targets) != 3 {
		t.Fatalf("Targets = %+v, want 3 targets", cat.Targets)
	}
}

func TestSubmoduleGitOriginRepoKey(t *testing.T) {
	root := t.TempDir()
	modGitDir := filepath.Join(root, ".git", "modules", "sub")
	subDir := filepath.Join(root, "sub")
	writeFile(t, filepath.Join(modGitDir, "config"), "[remote \"origin\"]\n\turl = https://github.com/org/sub-repo.git/\n")
	writeFile(t, filepath.Join(subDir, ".git"), "gitdir: ../.git/modules/sub\n")

	if got := gitOriginRepoKey(subDir); got != "org/sub-repo" {
		t.Fatalf("gitOriginRepoKey(submodule) = %q, want org/sub-repo", got)
	}
}

func TestCreateAndRemoveClaudeAndGrokMemory(t *testing.T) {
	dir := t.TempDir()

	// Claude 新建：含引号和 - 前缀的摘要经 CreateClaude -> Scan 往返应保持一致；大写 .MD 不产生双后缀
	wantDesc := `- check "go vet": always`
	p, err := CreateClaude(dir, "BUILD-RULES.MD", TypeFeedback, wantDesc)
	if err != nil {
		t.Fatalf("CreateClaude: %v", err)
	}
	if filepath.Base(p) != "feedback-BUILD-RULES.md" {
		t.Fatalf("filename = %q", filepath.Base(p))
	}
	if _, err := CreateClaude(dir, "BUILD-RULES", TypeFeedback, "dup"); !errors.As(err, new(ExistsError)) {
		t.Fatalf("duplicate CreateClaude err = %v, want ExistsError", err)
	}

	scanned := scanClaudeDir(dir, false)
	var foundDesc string
	for _, e := range scanned {
		if e.Path == p {
			foundDesc = e.Description
		}
	}
	if foundDesc != wantDesc {
		t.Fatalf("round-trip description = %q, want %q", foundDesc, wantDesc)
	}

	// 验证 RemoveClaudeIndexLink 精确匹配：兼容 ./ 与标题，不误删备注行里括号提到同名文件的条目
	writeFile(t, filepath.Join(dir, "MEMORY.md"), strings.Join([]string{
		"- [Build](./feedback-BUILD-RULES.md \"title\") — main entry",
		"- [Other](feedback-other.md) — supersedes (feedback-BUILD-RULES.md)",
	}, "\n")+"\n")
	if err := RemoveClaudeIndexLink(dir, "feedback-BUILD-RULES.md"); err != nil {
		t.Fatalf("RemoveClaudeIndexLink: %v", err)
	}
	idxData, _ := os.ReadFile(filepath.Join(dir, "MEMORY.md"))
	if strings.Contains(string(idxData), "./feedback-BUILD-RULES.md") {
		t.Fatalf("MEMORY.md still contains removed link: %q", string(idxData))
	}
	if !strings.Contains(string(idxData), "feedback-other.md") {
		t.Fatalf("MEMORY.md falsely removed unrelated note line: %q", string(idxData))
	}

	// Grok topics 新建不碰 MEMORY.md，且大写 .MD 归一
	grokTopics := filepath.Join(t.TempDir(), "topics")
	gp, err := CreateGrok(grokTopics, "DEPLOY.MD", "Release flow notes")
	if err != nil {
		t.Fatalf("CreateGrok: %v", err)
	}
	if filepath.Base(gp) != "DEPLOY.md" {
		t.Fatalf("grok filename = %q", filepath.Base(gp))
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(grokTopics), "MEMORY.md")); !os.IsNotExist(err) {
		t.Fatalf("CreateGrok should not create or touch MEMORY.md")
	}
}

func initGrokStateDB(t *testing.T, dbPath, repoKey string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE memory_v2_server_store (id INTEGER PRIMARY KEY CHECK (id = 1), repo_key TEXT NOT NULL); INSERT INTO memory_v2_server_store (id, repo_key) VALUES (1, ?);`, repoKey); err != nil {
		t.Fatal(err)
	}
}

func initCodexDB(t *testing.T, dbPath, slug string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE stage1_outputs (thread_id TEXT PRIMARY KEY, source_updated_at INTEGER NOT NULL, raw_memory TEXT NOT NULL, rollout_summary TEXT NOT NULL, rollout_slug TEXT, generated_at INTEGER NOT NULL);
		INSERT INTO stage1_outputs VALUES ('th_1', 1700000000, 'Remember to check phys_footprint', 'Footprint guidance', ?, 1700000000);`, slug); err != nil {
		t.Fatal(err)
	}
}
