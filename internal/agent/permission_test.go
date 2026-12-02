package agent

import (
	"slices"
	"strings"
	"testing"
)

func TestPermissionArgs(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	if m := PermissionMode(l.Home); m != PermissionSkip {
		t.Fatalf("default mode %q", m)
	}
	for name, flag := range map[string]string{
		"claude": " --dangerously-skip-permissions",
		"codex":  " --dangerously-bypass-approvals-and-sandbox",
		"grok":   " --permission-mode bypassPermissions",
		"cursor": " --yolo",
	} {
		r, err := l.Launch(name, Model{}, "do it")
		if err != nil {
			t.Fatal(err)
		}
		if cmd := r.Argv[len(r.Argv)-1]; !strings.Contains(cmd, flag+" 'do it'") {
			t.Errorf("launch %s: %q", name, cmd)
		}
		r, err = l.Resume(name, "sid", "")
		if err != nil {
			t.Fatal(err)
		}
		if cmd := r.Argv[len(r.Argv)-1]; !strings.Contains(cmd, flag) {
			t.Errorf("resume %s: %q", name, cmd)
		}
	}
	// codex 的顶层参数要在 resume 子命令前面
	r, _ := l.Resume("codex", "sid", "")
	if cmd := r.Argv[len(r.Argv)-1]; !strings.Contains(cmd, " --dangerously-bypass-approvals-and-sandbox resume 'sid'") {
		t.Errorf("codex resume: %q", cmd)
	}

	got, _ := l.ManualArgs("claude", []string{"-c"})
	if !slices.Contains(got, "--dangerously-skip-permissions") {
		t.Errorf("manual claude: %q", got)
	}
	// 用户自己指定了权限时不补
	for _, c := range []struct {
		cmd, flag string
		args      []string
	}{
		{"claude", "--dangerously-skip-permissions", []string{"--permission-mode=plan"}},
		{"codex", "--dangerously-bypass-approvals-and-sandbox", []string{"-a", "never"}},
		{"codex", "--dangerously-bypass-approvals-and-sandbox", []string{"--approve-for-me"}},
		{"codex", "--dangerously-bypass-approvals-and-sandbox", []string{"--sandbox", "read-only", "resume"}},
		{"cursor-agent", "--yolo", []string{"--force"}},
	} {
		got, _ := l.ManualArgs(c.cmd, c.args)
		if n := strings.Count(strings.Join(got, " "), c.flag); n != 0 {
			t.Errorf("%s %q -> %q", c.cmd, c.args, got)
		}
	}

	if err := SetPermissionMode(l.Home, PermissionAsk); err != nil {
		t.Fatal(err)
	}
	if m := PermissionMode(l.Home); m != PermissionAsk {
		t.Fatalf("mode %q after set", m)
	}
	r, _ = l.Launch("claude", Model{}, "")
	if cmd := r.Argv[len(r.Argv)-1]; strings.Contains(cmd, "dangerously") {
		t.Errorf("ask mode still skips: %q", cmd)
	}
}

// 开关和权限档位存在同一个文件里，改一项不能冲掉另一项。
func TestSetEnabled(t *testing.T) {
	home := t.TempDir()
	if err := SetPermissionMode(home, PermissionAsk); err != nil {
		t.Fatal(err)
	}
	SetEnabled(home, "grok", false)
	SetEnabled(home, "claude", false)
	if got := Disabled(home); !slices.Equal(got, []string{"claude", "grok"}) {
		t.Fatalf("disabled = %v", got)
	}
	if PermissionMode(home) != PermissionAsk {
		t.Fatal("SetEnabled dropped permission mode")
	}
	SetPermissionMode(home, PermissionSkip)
	if got := WithoutDisabled(home, []string{"claude", "codex", "grok"}); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("WithoutDisabled = %v", got)
	}
	SetEnabled(home, "claude", true)
	if got := Disabled(home); !slices.Equal(got, []string{"grok"}) {
		t.Fatalf("after enabling claude: %v", got)
	}
	if WithoutDisabled(home, nil) != nil {
		t.Fatal("nil (still detecting) must stay nil")
	}
}

func TestPermissionReadOnlyIsolation(t *testing.T) {
	home := t.TempDir()
	// 全局模式设为 skip 时，显式 readonly 绝不能回退为 skip
	if err := SetPermissionMode(home, PermissionSkip); err != nil {
		t.Fatal(err)
	}
	l := Launcher{Exe: "/bin/posse", Home: home}

	if !SupportsHardReadOnly("claude") || !SupportsHardReadOnly("codex") || !SupportsHardReadOnly("antigravity") {
		t.Fatal("expected claude, codex, antigravity to support hard read-only")
	}
	if SupportsHardReadOnly("cursor") || SupportsHardReadOnly("grok") {
		t.Fatal("cursor and grok must not report hard read-only support")
	}

	// Codex: -s read-only + --add-dir notes
	r, err := l.Launch("codex", Model{Permission: PermissionReadOnly, NotesDir: "/tmp/proj/.posse"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.Argv[len(r.Argv)-1]
	if strings.Contains(cmd, "dangerously") || !strings.Contains(cmd, "-s read-only") || !strings.Contains(cmd, "--add-dir '/tmp/proj/.posse'") {
		t.Fatalf("codex readonly cmd unexpected: %q", cmd)
	}

	// Claude: --disallowedTools Edit,Write,NotebookEdit 且绝不跳过权限
	r, err = l.Launch("claude", Model{Permission: PermissionReadOnly}, "review")
	if err != nil {
		t.Fatal(err)
	}
	cmd = r.Argv[len(r.Argv)-1]
	if strings.Contains(cmd, "dangerously") || !strings.Contains(cmd, "--disallowedTools Edit,Write,NotebookEdit") {
		t.Fatalf("claude readonly cmd unexpected: %q", cmd)
	}

	// Antigravity: 挂载专属 PreToolUse hook 目录
	r, err = l.Launch("antigravity", Model{Permission: PermissionReadOnly}, "review")
	if err != nil {
		t.Fatal(err)
	}
	cmd = r.Argv[len(r.Argv)-1]
	if !strings.Contains(cmd, AntigravityLarkHookDir(home)) {
		t.Fatalf("antigravity readonly missing PreToolUse hook dir: %q", cmd)
	}

	// Cursor / Grok: 绝不回退 --yolo / bypassPermissions
	for name, bad := range map[string]string{"cursor": "--yolo", "grok": "bypassPermissions"} {
		r, err = l.Launch(name, Model{Permission: PermissionReadOnly}, "review")
		if err != nil {
			t.Fatal(err)
		}
		if cmd := r.Argv[len(r.Argv)-1]; strings.Contains(cmd, bad) {
			t.Fatalf("%s readonly leaked skip flag %q: %q", name, bad, cmd)
		}
	}
}
