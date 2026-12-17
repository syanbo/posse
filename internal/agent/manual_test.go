package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestManualArgs(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	SetPermissionMode(l.Home, PermissionAsk)
	settings := filepath.Join(l.Home, "claude-hooks.json")
	for _, c := range []struct {
		cmd    string
		args   []string
		hooked bool
	}{
		{"claude", nil, true},
		{"claude", []string{"--resume", "sid"}, true},
		{"claude", []string{"修一下 mcp 的报错"}, true},
		{"claude", []string{"-p", "hi"}, false},
		{"claude", []string{"mcp", "list"}, false},
		{"claude", []string{"--version"}, false},
		{"codex", []string{"resume", "sid"}, true},
		{"codex", []string{"exec", "do it"}, false},
		{"codex", []string{"login"}, false},
		{"grok", nil, true},
		{"grok", []string{"-p", "x"}, false},
		{"grok", []string{"whoami"}, false},
	} {
		got, err := l.ManualArgs(c.cmd, c.args)
		if err != nil {
			t.Fatal(err)
		}
		hooked := len(got) > len(c.args)
		if hooked != c.hooked || !slices.Equal(got[len(got)-len(c.args):], c.args) {
			t.Errorf("%s %q -> %q", c.cmd, c.args, got)
		}
	}
	got, _ := l.ManualArgs("claude", []string{"-c"})
	if !slices.Equal(got, []string{"--settings", settings, "--append-system-prompt", notesHint, "-c"}) {
		t.Errorf("claude -c -> %q", got)
	}
	// 用户自己给了系统提示时不追加
	got, _ = l.ManualArgs("claude", []string{"--append-system-prompt", "mine"})
	if !slices.Equal(got, []string{"--settings", settings, "--append-system-prompt", "mine"}) {
		t.Errorf("claude --append-system-prompt -> %q", got)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Error("claude settings not written")
	}
	// grok 新会话补 --session-id 与 --plugin-dir；自己指定会话时只补 --plugin-dir，自己指定 --plugin-dir 时不重复注入
	grokDir := GrokHookDir(l.Home)
	got, _ = l.ManualArgs("grok", nil)
	if len(got) != 4 || got[0] != "--session-id" || SessionFromArgs("grok", append([]string{"grok"}, got...)) != got[1] ||
		got[2] != "--plugin-dir" || got[3] != grokDir {
		t.Errorf("grok -> %q", got)
	}
	for _, args := range [][]string{{"-r", "a1b2"}, {"--resume"}, {"-c"}, {"--session-id=x"}} {
		want := append([]string{"--plugin-dir", grokDir}, args...)
		if got, _ := l.ManualArgs("grok", args); !slices.Equal(got, want) {
			t.Errorf("grok %q -> %q, want %q", args, got, want)
		}
	}
	// 用户自带其他 --plugin-dir 时与 Posse hook 目录并存；仅当已显式传入 Posse hook 目录时跳过重复注入
	if got, _ := l.ManualArgs("grok", []string{"-c", "--plugin-dir", "/custom"}); !slices.Equal(got, []string{"--plugin-dir", grokDir, "-c", "--plugin-dir", "/custom"}) {
		t.Errorf("grok with custom --plugin-dir -> %q", got)
	}
	for _, args := range [][]string{{"-c", "--plugin-dir", grokDir}, {"-c", "--plugin-dir=" + grokDir}} {
		if got, _ := l.ManualArgs("grok", args); !slices.Equal(got, args) {
			t.Errorf("grok with posse --plugin-dir %q -> %q", args, got)
		}
	}
	for _, args := range [][]string{{"sessions", "list"}, {"-p", "hi"}, {"models"}, {"about"}, {"generate-rule"}, {"rule"}, {"--prompt-file", "p.txt"}, {"--prompt-file=p.txt"}, {"--prompt-json"}, {"--single=true"}} {
		if got, _ := l.ManualArgs("grok", args); !slices.Equal(got, args) {
			t.Errorf("grok %q -> %q", args, got)
		}
	}
	// -- 之后的选项样字符串属于提示词，不应误触发 passthrough
	if got, _ := l.ManualArgs("grok", []string{"-c", "--", "--version"}); !slices.Equal(got, []string{"--plugin-dir", grokDir, "-c", "--", "--version"}) {
		t.Errorf("grok after -- -> %q", got)
	}
	got, _ = l.ManualArgs("codex", nil)
	if len(got) < 2 || got[0] != "-c" || !strings.HasPrefix(got[1], "hooks.") {
		t.Errorf("codex -> %q", got)
	}
}

func TestShellFiles(t *testing.T) {
	home := t.TempDir()
	if err := WriteShellFiles(home, "/Applications/Posse.app/Contents/MacOS/Posse"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(ShimDir(home), "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "exec '/Applications/Posse.app/Contents/MacOS/Posse' agent exec claude -- \"$@\""; !strings.Contains(string(b), want) {
		t.Errorf("shim %q", b)
	}
	for _, cmd := range []string{"grok", "agent"} {
		if _, err := os.Stat(filepath.Join(ShimDir(home), cmd)); err != nil {
			t.Errorf("%s shim missing", cmd)
		}
	}
	if _, err := os.Stat(filepath.Join(ZshDir(home), ".zshenv")); err != nil {
		t.Error(".zshenv missing")
	}
	if env := ShellEnv(home, "/bin/bash", ""); env != nil {
		t.Errorf("bash env %q", env)
	}
	if env := ShellEnv(home, "/bin/zsh", "/u/z"); !slices.Contains(env, "ZDOTDIR="+ZshDir(home)) || !slices.Contains(env, "POSSE_USER_ZDOTDIR=/u/z") {
		t.Errorf("zsh env %q", env)
	}
}

func TestLookPathAfter(t *testing.T) {
	shims, real := t.TempDir(), t.TempDir()
	for _, d := range []string{shims, real} {
		os.WriteFile(filepath.Join(d, "claude"), []byte("#!/bin/sh\n"), 0o755)
	}
	path := shims + string(filepath.ListSeparator) + real
	if got := LookPathAfter("claude", path, shims); got != filepath.Join(real, "claude") {
		t.Errorf("found %q", got)
	}
	if got := LookPathAfter("nope", path, shims); got != "" {
		t.Errorf("found %q", got)
	}
}
