package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBotPoliciesSaveLoadAtomic(t *testing.T) {
	home := t.TempDir()
	// 文件不存在时返回 ok=false, err=nil
	if _, ok, err := LoadBotPolicy(home, "bot_1"); err != nil || ok {
		t.Fatalf("missing file: ok=%v err=%v", ok, err)
	}
	// 兼容读取旧版 role-policies.json
	if err := os.WriteFile(LegacyRolePoliciesPath(home), []byte(`{"version":1,"roles":{"role_old":{"permission":"readonly"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if old, ok, err := LoadBotPolicy(home, "role_old"); err != nil || !ok || old.Permission != "readonly" {
		t.Fatalf("legacy fallback: got=%+v ok=%v err=%v", old, ok, err)
	}
	want := map[string]BotPolicyEntry{
		"bot_fe": {
			Permission:     "ask",
			WritePaths:     []string{"internal/app/**", "locales/**"},
			ReadOnlyHosts:  []string{"api.example.com"},
			TrustedScripts: []string{"/usr/local/bin/diag.sh"},
		},
	}
	if err := SaveBotPolicies(home, want); err != nil {
		t.Fatalf("SaveBotPolicies: %v", err)
	}
	if _, err := os.Stat(LegacyRolePoliciesPath(home)); !os.IsNotExist(err) {
		t.Fatalf("expected legacy role-policies.json to be removed after save")
	}
	got, ok, err := LoadBotPolicy(home, "bot_fe")
	if err != nil || !ok {
		t.Fatalf("LoadBotPolicy: ok=%v err=%v", ok, err)
	}
	if got.Permission != "ask" || len(got.WritePaths) != 2 || got.WritePaths[0] != "internal/app/**" {
		t.Fatalf("unexpected policy: %+v", got)
	}
	if _, ok, err := LoadBotPolicy(home, "bot_missing"); err != nil || ok {
		t.Fatalf("missing bot: ok=%v err=%v", ok, err)
	}
	// 损坏文件应返回错误（触发调用方 fail-closed）
	if err := os.WriteFile(BotPoliciesPath(home), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := LoadBotPolicy(home, "bot_fe"); err == nil || ok {
		t.Fatalf("corrupt file should fail: ok=%v err=%v", ok, err)
	}
}

func TestExtractWriteTarget(t *testing.T) {
	cases := []struct {
		agent   string
		payload string
		isWrite bool
		target  string
		cwd     string
	}{
		{"claude", `{"tool_name":"Write","tool_input":{"file_path":"docs/a.md"},"cwd":"/repo"}`, true, "docs/a.md", "/repo"},
		{"claude", `{"tool_name":"Edit","tool_input":{"file_path":"/repo/x.go"}}`, true, "/repo/x.go", ""},
		{"claude", `{"tool_name":"MultiEdit","tool_input":{"file_path":"a/b.go"}}`, true, "a/b.go", ""},
		{"claude", `{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"nb/demo.ipynb"}}`, true, "nb/demo.ipynb", ""},
		{"claude", `{"tool_name":"Read","tool_input":{"file_path":"docs/a.md"}}`, false, "", ""},
		{"antigravity", `{"cwd":"/repo","toolCall":{"name":"write_to_file","args":{"TargetFile":"docs/b.md"}}}`, true, "docs/b.md", "/repo"},
		{"antigravity", `{"toolCall":{"name":"replace_file_content","args":{"TargetFile":"/repo/internal/app/x.go"}}}`, true, "/repo/internal/app/x.go", ""},
		{"antigravity", `{"toolCall":{"name":"multi_replace_file_content","args":{"TargetFile":"/repo/internal/app/y.go"}}}`, true, "/repo/internal/app/y.go", ""},
		{"antigravity", `{"toolCall":{"name":"write_file","args":{"Path":"/repo/locales/en.json"}}}`, true, "/repo/locales/en.json", ""},
		{"antigravity", `{"toolCall":{"name":"edit_file","args":{"Path":"/repo/locales/zh.json"}}}`, true, "/repo/locales/zh.json", ""},
		{"antigravity", `{"toolCall":{"name":"read_file","args":{"Path":"/repo/README.md"}}}`, false, "", ""},
	}
	for _, tc := range cases {
		isW, target, cwd := ExtractWriteTarget(tc.agent, []byte(tc.payload))
		if isW != tc.isWrite || target != tc.target || cwd != tc.cwd {
			t.Fatalf("%s %s => (%v, %q, %q), want (%v, %q, %q)", tc.agent, tc.payload, isW, target, cwd, tc.isWrite, tc.target, tc.cwd)
		}
	}
}

func TestMatchWritePathsAndSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	notes := filepath.Join(t.TempDir(), ".posse")
	if err := os.MkdirAll(filepath.Join(ws, "docs", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "internal", "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(notes, "tasks", "k_1234"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 在允许目录 docs/ 下创建指向工作区外的软链接目录与文件
	linkDir := filepath.Join(ws, "docs", "escape_dir")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(ws, "docs", "escape.md")
	if err := os.Symlink(secret, linkFile); err != nil {
		t.Fatal(err)
	}

	patterns := []string{"docs/**", "README.md", "locales/"}
	roots := ScratchRoots{NotesDir: notes, TaskID: "k_1234"}

	// 允许：工作区内命中 glob、目录简写、相对路径、受控任务报告目录
	for _, tc := range []struct {
		cwd, target string
	}{
		{ws, filepath.Join(ws, "docs", "guide.md")},
		{ws, filepath.Join(ws, "docs", "sub", "deep", "new.md")},
		{filepath.Join(ws, "docs"), "sub/rel.md"},
		{ws, "README.md"},
		{ws, filepath.Join(ws, "locales", "en.json")},
		{ws, filepath.Join(notes, "tasks", "k_1234", "report.md")},
	} {
		if ok, _ := MatchWritePaths(ws, tc.cwd, tc.target, patterns, roots); !ok {
			t.Fatalf("expected allow for cwd=%q target=%q", tc.cwd, tc.target)
		}
	}

	// 拒绝：越界目录、上级穿越、软链目录/文件逃逸、其他任务的报告目录
	for _, tc := range []struct {
		cwd, target string
	}{
		{ws, filepath.Join(ws, "internal", "daemon", "task.go")},
		{filepath.Join(ws, "docs"), "../internal/daemon/task.go"},
		{ws, filepath.Join(outside, "a.md")},
		{ws, linkFile},
		{ws, filepath.Join(linkDir, "nested", "new.md")},
		{ws, filepath.Join(notes, "tasks", "k_other", "report.md")},
	} {
		if ok, _ := MatchWritePaths(ws, tc.cwd, tc.target, patterns, roots); ok {
			t.Fatalf("expected deny for cwd=%q target=%q", tc.cwd, tc.target)
		}
	}
}

func TestReadOnlyScheduleMemoryWriteAndTaskNotes(t *testing.T) {
	notes := filepath.Join(t.TempDir(), ".posse")
	roots := ScratchRoots{NotesDir: notes, TaskID: "k_abc123", ScheduleID: "sc_reuse1"}

	if !IsSafeDiscussionWritePath(filepath.Join(notes, "tasks", "k_abc123", "summary.md"), roots) {
		t.Fatal("expected own task notes report to be allowed in readonly mode")
	}
	if IsSafeDiscussionWritePath(filepath.Join(notes, "tasks", "k_other", "summary.md"), roots) {
		t.Fatal("other task notes dir must be rejected")
	}
	if !IsSafeDiscussionWritePath(filepath.Join(notes, "schedules", "sc_reuse1", "sr_round2.md"), roots) {
		t.Fatal("expected own schedule notes report to be allowed in readonly reuse mode")
	}
	if IsSafeDiscussionWritePath(filepath.Join(notes, "schedules", "sc_other", "sr_round2.md"), roots) {
		t.Fatal("other schedule notes dir must be rejected")
	}

	t.Setenv("POSSE_SCHEDULE_ID", "")
	if IsSafeReadOnlyCommandLineWithRoots(`posse schedule memory-write --body "ok"`, roots) {
		t.Fatal("schedule memory-write without POSSE_SCHEDULE_ID must be rejected")
	}
	t.Setenv("POSSE_SCHEDULE_ID", "sc_123")
	if !IsSafeReadOnlyCommandLineWithRoots(`posse schedule memory-write --body "checked ok"`, roots) {
		t.Fatal("schedule memory-write with POSSE_SCHEDULE_ID should be allowed in readonly mode")
	}
	if IsSafeReadOnlyCommandLineWithRoots(`posse schedule memory-write --body "x" && rm -rf /`, roots) {
		t.Fatal("chained destructive command must be rejected")
	}
}
