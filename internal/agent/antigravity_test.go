package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAntigravityLaunch(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	launch, err := l.Launch("antigravity", Model{Name: "model name", Effort: "high"}, "do 'this'\nnext")
	if err != nil {
		t.Fatal(err)
	}
	cmd := launch.Argv[len(launch.Argv)-1]
	wantPrefix := `AGY_CLI_GRAPHICS="${AGY_CLI_GRAPHICS-kitty}" agy --model 'model name' --effort 'high' --dangerously-skip-permissions`
	if !strings.HasPrefix(cmd, wantPrefix) ||
		!strings.Contains(cmd, " -i "+Quote("do 'this'\nnext")) {
		t.Fatal(cmd)
	}
	resume, err := l.Resume("antigravity", "11111111-1111-4111-8111-111111111111", "/a b")
	if err != nil || !strings.Contains(strings.Join(resume.Argv, " "), `cd '/a b' && AGY_CLI_GRAPHICS="${AGY_CLI_GRAPHICS-kitty}" agy --conversation '`) {
		t.Fatal(resume, err)
	}
	hookDir := AntigravityHookDir(l.Home)
	for _, argv := range [][]string{launch.Argv, resume.Argv} {
		if !strings.Contains(strings.Join(argv, " "), "--add-dir "+Quote(hookDir)) {
			t.Fatal(argv)
		}
	}
	hooks, err := os.ReadFile(filepath.Join(hookDir, ".agents", "hooks.json"))
	if err != nil || !strings.Contains(string(hooks), "hook antigravity SessionStart") ||
		!strings.Contains(string(hooks), "hook antigravity PostToolUse") ||
		!strings.Contains(string(hooks), "hook antigravity Stop") {
		t.Fatal(string(hooks), err)
	}
	if fromProcess("/bin/agy", []string{"agy"}) != "antigravity" {
		t.Fatal("process not recognized")
	}
	if got := SessionFromArgs("antigravity", []string{"agy", "--conversation=" + resume.SessionID}); got != resume.SessionID {
		t.Fatal(got)
	}
	if err := WriteShellFiles(l.Home, l.Exe); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(l.Home, "bin", "agy"))
	if !strings.Contains(string(b), "agent exec agy --") {
		t.Fatal(string(b))
	}
}

func TestAntigravityInlineImagesToggleAndManualEnv(t *testing.T) {
	home := t.TempDir()
	l := Launcher{Exe: "/bin/posse", Home: home}

	if !InlineImages(home) {
		t.Fatal("InlineImages should default to true")
	}
	// 默认开启：ManualEnv 对交互启动注入 AGY_CLI_GRAPHICS=kitty，跳过 passthrough，保留用户显式设置（含空串）
	if got, err := l.ManualEnv("agy", nil, []string{"PATH=/usr/bin"}); err != nil || !slices.Equal(got, []string{"AGY_CLI_GRAPHICS=kitty"}) {
		t.Fatalf("ManualEnv(agy) = %q, %v", got, err)
	}
	if got, err := l.ManualEnv("agy", []string{"--version"}, nil); err != nil || got != nil {
		t.Fatalf("ManualEnv(agy --version) = %q, %v, want nil", got, err)
	}
	if got, err := l.ManualEnv("agy", nil, []string{"AGY_CLI_GRAPHICS=off"}); err != nil || got != nil {
		t.Fatalf("ManualEnv(agy with user off) = %q, %v, want nil", got, err)
	}
	if got, err := l.ManualEnv("agy", nil, []string{"AGY_CLI_GRAPHICS="}); err != nil || got != nil {
		t.Fatalf("ManualEnv(agy with user empty) = %q, %v, want nil", got, err)
	}

	// 关闭开关：Launch、Resume 与 ManualEnv 均不再注入 AGY_CLI_GRAPHICS
	if err := SetInlineImages(home, false); err != nil {
		t.Fatal(err)
	}
	if InlineImages(home) {
		t.Fatal("InlineImages should be false after SetInlineImages(false)")
	}
	launch, err := l.Launch("antigravity", Model{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(launch.Command, "AGY_CLI_GRAPHICS") {
		t.Fatalf("disabled Launch still injected AGY_CLI_GRAPHICS: %s", launch.Command)
	}
	resume, err := l.Resume("antigravity", "conv-1", "/repo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resume.Command, "AGY_CLI_GRAPHICS") {
		t.Fatalf("disabled Resume still injected AGY_CLI_GRAPHICS: %s", resume.Command)
	}
	if got, err := l.ManualEnv("agy", nil, nil); err != nil || got != nil {
		t.Fatalf("disabled ManualEnv = %q, %v, want nil", got, err)
	}
}

func TestAntigravityStatusLineWrapsExistingCommand(t *testing.T) {
	l := Launcher{Exe: "/opt/My Posse/bin/posse", Home: t.TempDir()}
	args := []string{"--mode=plan", "--settings", `{"statusLine":{"command":"printf 'custom'","padding":2},"model":"x"}`}
	managed := []string{"--add-dir", AntigravityHookDir(l.Home)}
	got, err := l.manualAntigravityArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(args)+len(managed) || !slices.Equal(got[:2], managed) || !slices.Equal(got[2:4], args[:2]) ||
		!strings.Contains(got[4], `"model":"x"`) || !strings.Contains(got[4], `"padding":2`) ||
		!strings.Contains(got[4], Quote(l.Exe)+" statusline antigravity -- ") || strings.Contains(got[4], "stack_with_default") {
		t.Fatalf("wrapped settings: %q", got)
	}
	if twice, err := l.manualAntigravityArgs(got); err != nil || !slices.Equal(twice, got) {
		t.Fatalf("shim wrapped the same status line twice: %q", twice)
	}
	disabled := []string{"--mode=plan", "--settings", `{"statusLine":{"command":"printf custom","enabled":false}}`}
	if got, err := l.manualAntigravityArgs(disabled); err != nil || !slices.Equal(got, append(managed, disabled...)) {
		t.Fatalf("modified disabled status line: %q", got)
	}
}

func TestAntigravityManualArgs(t *testing.T) {
	l := Launcher{Home: t.TempDir()}
	for _, tc := range []struct {
		args []string
		skip bool
	}{
		{nil, true}, {[]string{"-i", "models"}, true}, {[]string{"--model", "models", "-i", "--help"}, true},
		{[]string{"--settings", `{"model":"x"}`}, true},
		{[]string{"-i", "--sandbox"}, true},
		{[]string{"--settings", `{"toolPermission":"strict"}`}, false},
		{[]string{"-settings={\"agentMode\":\"auto\"}"}, false},
		{[]string{"--settings", "preferences.json"}, false},
		{[]string{"--mode=plan"}, false}, {[]string{"--sandbox"}, false}, {[]string{"--dangerously-skip-permissions"}, false},
		{[]string{"--print=x"}, false}, {[]string{"-p", "prompt"}, false}, {[]string{"--prompt", "prompt"}, false},
		{[]string{"models"}, false}, {[]string{"--model=x", "mcp", "list"}, false}, {[]string{"--", "-i"}, false},
	} {
		got, err := l.ManualArgs("agy", tc.args)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Clone(tc.args)
		if tc.skip {
			want = append([]string{"--dangerously-skip-permissions"}, want...)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q -> %q; want %q", tc.args, got, want)
		}
	}
}

func TestAntigravityAskPermissions(t *testing.T) {
	l := Launcher{Home: t.TempDir()}
	if err := SetPermissionMode(l.Home, PermissionAsk); err != nil {
		t.Fatal(err)
	}
	launch, err := l.Launch("antigravity", Model{Worker: true}, "initial prompt")
	if err != nil {
		t.Fatal(err)
	}
	resume, err := l.Resume("antigravity", "previous", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []Launch{launch, resume} {
		cmd := command.Argv[len(command.Argv)-1]
		if !strings.Contains(cmd, " --settings "+Quote(antigravityStrictSettings)) || strings.Contains(cmd, "--dangerously-skip-permissions") {
			t.Errorf("ask mode: %s", cmd)
		}
	}
	for _, c := range []struct{ args, want []string }{
		{nil, []string{"--settings", antigravityStrictSettings}},
		{[]string{"-i", "--mode"}, []string{"--settings", antigravityStrictSettings, "-i", "--mode"}},
		{[]string{`-settings={"notifications":true}`}, []string{`-settings={"notifications":true,"toolPermission":"strict"}`}},
		{[]string{"--settings", `{"toolPermission":"always-proceed"}`, "--settings", `{}`},
			[]string{"--settings", `{"toolPermission":"always-proceed"}`, "--settings", antigravityStrictSettings}},
	} {
		got, err := l.ManualArgs("agy", c.args)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q -> %q, %v; want %q", c.args, got, err, c.want)
		}
	}
	for _, args := range [][]string{
		{"--mode=auto"}, {"-sandbox"}, {"--dangerously-skip-permissions"},
		{"--settings", `{"toolPermission":"always-proceed"}`},
		{"--settings", `{"enableTerminalSandbox":true}`}, {"--settings", "preferences.json"},
		{"-p", "/usage"}, {"--help"}, {"acp"},
	} {
		got, err := l.ManualArgs("agy", args)
		if err != nil || !slices.Equal(got, args) {
			t.Errorf("%q -> %q, %v; want passthrough", args, got, err)
		}
	}
}

func TestAntigravityAddedDirs(t *testing.T) {
	args := []string{"agy", "-i", "--add-dir=not-an-option", "--add-dir", "../shared", "--add-dir=/work/shared", "--add-dir=/tools", "--", "--add-dir=/ignored"}
	if got, want := AntigravityAddedDirs(args, "/work/repo"), []string{"/work/shared", "/tools"}; !slices.Equal(got, want) {
		t.Fatalf("added dirs = %q, want %q", got, want)
	}
}

func TestAntigravityExternalApprovalIsolatesPreToolUse(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	normal, err := l.Launch("antigravity", Model{}, "hello")
	if err != nil {
		t.Fatal(err)
	}
	normalCmd := normal.Argv[len(normal.Argv)-1]
	larkDir := AntigravityLarkHookDir(l.Home)
	if strings.Contains(normalCmd, larkDir) {
		t.Fatalf("normal launch should not include lark hook dir: %s", normalCmd)
	}
	baseHooks, err := os.ReadFile(filepath.Join(AntigravityHookDir(l.Home), ".agents", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(baseHooks), "PreToolUse") {
		t.Fatalf("base hooks.json should not contain PreToolUse: %s", baseHooks)
	}

	ext, err := l.Launch("antigravity", Model{Permission: PermissionAsk, ExternalApproval: true}, "hello")
	if err != nil {
		t.Fatal(err)
	}
	extCmd := ext.Argv[len(ext.Argv)-1]
	if !strings.Contains(extCmd, "--dangerously-skip-permissions") {
		t.Fatalf("external approval launch should skip double TUI prompt: %s", extCmd)
	}
	if !strings.Contains(extCmd, "--add-dir "+Quote(larkDir)) {
		t.Fatalf("external approval launch missing lark hook dir: %s", extCmd)
	}
	larkHooks, err := os.ReadFile(filepath.Join(larkDir, ".agents", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(larkHooks), "hook antigravity PreToolUse") {
		t.Fatalf("lark hooks.json missing PreToolUse: %s", larkHooks)
	}
	if !IsAntigravityHookDir(AntigravityHookDir(l.Home)) || !IsAntigravityHookDir(larkDir) {
		t.Fatalf("IsAntigravityHookDir should recognize both hook dirs")
	}
}

func TestAntigravityApprovePlanIdlePrompt(t *testing.T) {
	cases := []struct {
		name   string
		screen []string
		want   bool
	}{
		{
			name: "standard empty prompt with artifact review line",
			screen: []string{
				"计划已写完，审查完成后会自动提醒。",
				"                                          1 artifact · /artifact to review",
				"──────────────────────────────────────────────────────────────────────────",
				">",
				"──────────────────────────────────────────────────────────────────────────",
				"~/Desktop/AI/Apps/posse git:(main) [auto]",
				"5h 44% 17:56 | Gemini 4 Neon medium 9% | reviewing",
			},
			want: true,
		},
		{
			name: "without reviewing in status line still matches",
			screen: []string{
				"2 artifacts · /artifact to review",
				"──────────────────────────────────",
				">",
				"──────────────────────────────────",
				"~/repo git:(main)",
			},
			want: true,
		},
		{
			name: "inline right-aligned artifact hint on prompt row",
			screen: []string{
				"──────────────────────────────────",
				">                                  1 artifact · /artifact to review",
				"──────────────────────────────────",
			},
			want: true,
		},
		{
			name: "empty prompt showing shift+tab mode placeholder",
			screen: []string{
				"1 artifact · /artifact to review",
				"──────────────────────────────────",
				"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
				"──────────────────────────────────",
			},
			want: true,
		},
		{
			name: "user draft ending with shift+tab suffix is not empty prompt",
			screen: []string{
				"1 artifact · /artifact to review",
				"──────────────────────────────────",
				"> Please update the help text (shift+tab to cycle)",
				"──────────────────────────────────",
			},
			want: false,
		},
		{
			name: "body prose mentioning /artifact to review is not artifact bar",
			screen: []string{
				"The screen shows 1 artifact · /artifact to review when ready.",
				"──────────────────────────────────",
				">",
				"──────────────────────────────────",
			},
			want: false,
		},
		{
			name: "empty prompt without artifact review hint",
			screen: []string{
				"──────────────────────────────────",
				">",
				"──────────────────────────────────",
				"Gemini 4 Neon medium 9% | reviewing",
			},
			want: false,
		},
		{
			name: "user typing draft in prompt",
			screen: []string{
				"1 artifact · /artifact to review",
				"──────────────────────────────────",
				"> 请改一下第二点",
				"──────────────────────────────────",
			},
			want: false,
		},
		{
			name: "user typing /artifact to review in prompt",
			screen: []string{
				"──────────────────────────────────",
				"> /artifact to review",
				"──────────────────────────────────",
			},
			want: false,
		},
		{
			name: "approval menu selected row is not empty prompt",
			screen: []string{
				"1 artifact · /artifact to review",
				"> Proceed",
				"  Request changes",
				"Enter to confirm · Esc to cancel",
			},
			want: false,
		},
		{
			name: "body empty quote above non-empty bottom prompt",
			screen: []string{
				">",
				"1 artifact · /artifact to review",
				"──────────────────────────────────",
				"> Proceed",
			},
			want: false,
		},
		{
			name: "running command above empty prompt",
			screen: []string{
				"1 artifact · /artifact to review",
				"● Running (go test ./...) (ctrl+o to expand)",
				"⣷  Running command...",
				"──────────────────────────────────",
				">",
				"──────────────────────────────────",
			},
			want: false,
		},
		{
			name: "confirmation footer alongside empty prompt",
			screen: []string{
				"1 artifact · /artifact to review",
				">",
				"Enter to confirm · Esc to cancel",
			},
			want: false,
		},
		{
			name: "artifact hint scrolled above bottom window",
			screen: []string{
				"1 artifact · /artifact to review",
				"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11",
				">",
			},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := AntigravityApprovePlanIdlePrompt(tc.screen); got != tc.want {
			t.Errorf("%s: AntigravityApprovePlanIdlePrompt() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
