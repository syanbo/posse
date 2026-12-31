package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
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
		{"grok", "bypassPermissions", []string{"--yolo"}},
		{"grok", "bypassPermissions", []string{"--always-approve"}},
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

func TestAgentOrderDefaultAndCustom(t *testing.T) {
	if len(Known) == 0 || Known[0] != "antigravity" {
		t.Fatalf("Known[0] = %v, want antigravity first", Known)
	}
	home := t.TempDir()
	if got := Order(home); got != nil {
		t.Fatalf("initial Order = %v, want nil", got)
	}
	if err := SetOrder(home, []string{"codex", "antigravity", "unknown", "codex"}); err != nil {
		t.Fatalf("SetOrder: %v", err)
	}
	want := []string{"codex", "antigravity", "claude", "grok", "opencode"}
	if got := Order(home); !slices.Equal(got, want) {
		t.Fatalf("Order = %v, want %v", got, want)
	}
	if got := SortByOrder(home, []string{"claude", "antigravity", "codex"}); !slices.Equal(got, []string{"codex", "antigravity", "claude"}) {
		t.Fatalf("SortByOrder = %v", got)
	}
	if SortByOrder(home, nil) != nil {
		t.Fatal("SortByOrder(nil) must stay nil")
	}
	// 恢复到与 Known 相同顺序时清空持久化字段
	if err := SetOrder(home, Known); err != nil {
		t.Fatalf("reset SetOrder: %v", err)
	}
	if got := Order(home); got != nil {
		t.Fatalf("reset Order = %v, want nil", got)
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
	if SupportsHardReadOnly("grok") {
		t.Fatal("grok must not report hard read-only support")
	}
	if !SupportsExternalReadOnly("claude") || !SupportsExternalReadOnly("antigravity") {
		t.Fatal("expected claude and antigravity to support external read-only")
	}
	if SupportsExternalReadOnly("codex") || SupportsExternalReadOnly("grok") {
		t.Fatal("codex and grok must not report external read-only support")
	}
	// 非空非法权限值必须 fail-closed 到只读，绝不回退到全局 skip
	if got := l.permissionArgsForModel("codex", Model{Permission: "unknown-mode"}); len(got) == 0 || got[0] != "-s" {
		t.Fatalf("unknown permission must fail-closed to codex read-only args, got %v", got)
	}
	if got := l.permissionArgsForModel("claude", Model{Permission: "unknown-mode"}); len(got) == 0 || got[0] != "--disallowedTools" {
		t.Fatalf("unknown permission must fail-closed to claude read-only args, got %v", got)
	}

	// Codex: -s read-only -a never + --add-dir notes
	r, err := l.Launch("codex", Model{Permission: PermissionReadOnly, NotesDir: "/tmp/proj/.posse/discussions"}, "review")
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.Argv[len(r.Argv)-1]
	if strings.Contains(cmd, "dangerously") || !strings.Contains(cmd, "-s read-only -a never") || !strings.Contains(cmd, "--add-dir '/tmp/proj/.posse/discussions'") {
		t.Fatalf("codex readonly cmd unexpected: %q", cmd)
	}

	// Claude: --disallowedTools Edit,MultiEdit,NotebookEdit（保留 Write 给 PreToolUse 校验）且使用独立只读 settings（PreToolUse matcher="*"）
	r, err = l.Launch("claude", Model{Permission: PermissionReadOnly}, "review")
	if err != nil {
		t.Fatal(err)
	}
	cmd = r.Argv[len(r.Argv)-1]
	roSettings := filepath.Join(home, "claude-hooks-readonly.json")
	if strings.Contains(cmd, "dangerously") || !strings.Contains(cmd, "--disallowedTools Edit,MultiEdit,NotebookEdit") || !strings.Contains(cmd, roSettings) {
		t.Fatalf("claude readonly cmd unexpected: %q", cmd)
	}
	raw, err := os.ReadFile(roSettings)
	if err != nil {
		t.Fatalf("claude readonly settings missing: %v", err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Hooks["PreToolUse"]) == 0 || doc.Hooks["PreToolUse"][0].Matcher != "*" {
		t.Fatalf("claude readonly PreToolUse matcher = %+v, want '*'", doc.Hooks["PreToolUse"])
	}

	// Antigravity: 挂载独立全工具拦截目录 .posse-antigravity-readonly-hooks（matcher=".*"）且被 IsAntigravityHookDir 识别
	r, err = l.Launch("antigravity", Model{Permission: PermissionReadOnly}, "review")
	if err != nil {
		t.Fatal(err)
	}
	cmd = r.Argv[len(r.Argv)-1]
	roDir := AntigravityReadOnlyHookDir(home)
	if !strings.Contains(cmd, roDir) || strings.Contains(cmd, AntigravityLarkHookDir(home)) {
		t.Fatalf("antigravity readonly hook dir unexpected: %q", cmd)
	}
	if !IsAntigravityHookDir(roDir) {
		t.Fatalf("IsAntigravityHookDir(%q) = false, want true", roDir)
	}
	agyHooksRaw, err := os.ReadFile(filepath.Join(roDir, ".agents", "hooks.json"))
	if err != nil {
		t.Fatalf("antigravity readonly hooks.json missing: %v", err)
	}
	if !strings.Contains(string(agyHooksRaw), `"matcher": ".*"`) {
		t.Fatalf("antigravity readonly hooks matcher not wildcard: %s", agyHooksRaw)
	}

	// ResumeWithModel 同样完整保留只读硬隔离参数，绝不退回全局 skip
	for _, name := range []string{"claude", "codex", "antigravity"} {
		res, err := l.ResumeWithModel(name, "sid-1", "", Model{Permission: PermissionReadOnly, NotesDir: "/tmp/proj/.posse/discussions"})
		if err != nil {
			t.Fatal(err)
		}
		rcmd := res.Argv[len(res.Argv)-1]
		switch name {
		case "claude":
			if strings.Contains(rcmd, "dangerously") || !strings.Contains(rcmd, roSettings) || !strings.Contains(rcmd, "--disallowedTools Edit,MultiEdit,NotebookEdit") {
				t.Fatalf("claude readonly resume unexpected: %q", rcmd)
			}
		case "codex":
			if strings.Contains(rcmd, "dangerously") || !strings.Contains(rcmd, "-s read-only -a never") {
				t.Fatalf("codex readonly resume unexpected: %q", rcmd)
			}
		case "antigravity":
			if !strings.Contains(rcmd, roDir) {
				t.Fatalf("antigravity readonly resume missing roDir: %q", rcmd)
			}
		}
	}

	// Grok: 绝不回退 bypassPermissions
	for name, bad := range map[string]string{"grok": "bypassPermissions"} {
		r, err = l.Launch(name, Model{Permission: PermissionReadOnly}, "review")
		if err != nil {
			t.Fatal(err)
		}
		if cmd := r.Argv[len(r.Argv)-1]; strings.Contains(cmd, bad) {
			t.Fatalf("%s readonly leaked skip flag %q: %q", name, bad, cmd)
		}
	}
}

func TestEffectivePolicyAndWorkspaceSandbox(t *testing.T) {
	// 1. ValidatePermissionSandbox 校验合法与矛盾组合
	for _, okCase := range [][2]string{
		{PermissionReadOnly, ""},
		{PermissionReadOnly, SandboxReadOnly},
		{PermissionAsk, ""},
		{PermissionAsk, SandboxReadOnly},
		{PermissionAsk, SandboxWorkspace},
		{PermissionAsk, SandboxHost},
		{PermissionSkip, ""},
		{PermissionSkip, SandboxWorkspace},
		{PermissionSkip, SandboxHost},
	} {
		if err := ValidatePermissionSandbox(okCase[0], okCase[1]); err != nil {
			t.Errorf("ValidatePermissionSandbox(%q, %q) unexpected err: %v", okCase[0], okCase[1], err)
		}
	}
	for _, badCase := range [][2]string{
		{PermissionReadOnly, SandboxWorkspace},
		{PermissionReadOnly, SandboxHost},
		{PermissionSkip, SandboxReadOnly},
		{PermissionAsk, "container"},
	} {
		if err := ValidatePermissionSandbox(badCase[0], badCase[1]); err == nil {
			t.Errorf("ValidatePermissionSandbox(%q, %q) = nil, want error", badCase[0], badCase[1])
		}
	}

	// 2. EffectivePolicy 单一计算点：单调收紧与未知值 fail-closed
	if got := EffectivePolicy(PermissionSkip, "", "", "", ""); got != (Policy{PermissionSkip, SandboxHost}) {
		t.Fatalf("skip default = %+v", got)
	}
	if got := EffectivePolicy(PermissionSkip, SandboxWorkspace, "", "", ""); got != (Policy{PermissionSkip, SandboxWorkspace}) {
		t.Fatalf("skip+workspace = %+v", got)
	}
	if got := EffectivePolicy(PermissionSkip, SandboxHost, PermissionAsk, SandboxWorkspace, ""); got != (Policy{PermissionAsk, SandboxWorkspace}) {
		t.Fatalf("capped ask+workspace = %+v", got)
	}
	if got := EffectivePolicy(PermissionSkip, SandboxWorkspace, PermissionReadOnly, "", ""); got != (Policy{PermissionReadOnly, SandboxReadOnly}) {
		t.Fatalf("capped readonly = %+v", got)
	}
	if got := EffectivePolicy(PermissionSkip, SandboxHost, "", SandboxReadOnly, ""); got != (Policy{PermissionReadOnly, SandboxReadOnly}) {
		t.Fatalf("skip capped by minSandbox=readonly must tighten to readonly, got %+v", got)
	}
	if got := EffectivePolicy("bogus", "bogus", "", "", ""); got != (Policy{PermissionReadOnly, SandboxReadOnly}) {
		t.Fatalf("unknown values must fail-closed to readonly, got %+v", got)
	}

	// 3. Codex workspace 沙箱参数（绝不带 --dangerously-bypass-approvals-and-sandbox）与 Antigravity --no-server
	home := t.TempDir()
	l := Launcher{Exe: "/bin/posse", Home: home}
	rCodexSkip, err := l.Launch("codex", Model{Permission: PermissionSkip, Sandbox: SandboxWorkspace}, "fix bug")
	if err != nil {
		t.Fatal(err)
	}
	codexCmd := rCodexSkip.Argv[len(rCodexSkip.Argv)-1]
	if strings.Contains(codexCmd, "dangerously") || !strings.Contains(codexCmd, "-s workspace-write -a never") {
		t.Fatalf("codex skip+workspace cmd = %q", codexCmd)
	}
	rCodexAsk, err := l.Launch("codex", Model{Permission: PermissionAsk, Sandbox: SandboxWorkspace}, "fix bug")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := rCodexAsk.Argv[len(rCodexAsk.Argv)-1]; !strings.Contains(cmd, "-s workspace-write -a on-request") {
		t.Fatalf("codex ask+workspace cmd = %q", cmd)
	}
	rAgy, err := l.Launch("antigravity", Model{Permission: PermissionSkip, Sandbox: SandboxWorkspace}, "fix bug")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := rAgy.Argv[len(rAgy.Argv)-1]; !strings.Contains(cmd, "--no-server") {
		t.Fatalf("antigravity workspace cmd missing --no-server: %q", cmd)
	}

	// 4. MatchWorkspaceSandboxWrite：允许工作区内普通文件与受控笔记，拒绝工作区外、.git/hooks、.git/config 与软链逃逸
	ws := t.TempDir()
	outside := t.TempDir()
	notes := filepath.Join(t.TempDir(), ".posse")
	_ = os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, "sub", ".git", "hooks"), 0o755)
	_ = os.MkdirAll(filepath.Join(notes, "discussions", "m1"), 0o700)
	escapeLink := filepath.Join(ws, "escape.txt")
	_ = os.Symlink(filepath.Join(outside, "target.txt"), escapeLink)
	roots := ScratchRoots{NotesDir: notes}

	if ok, _ := MatchWorkspaceSandboxWrite(ws, ws, filepath.Join(ws, "main.go"), roots); !ok {
		t.Fatal("expected workspace file write allowed")
	}
	if ok, _ := MatchWorkspaceSandboxWrite(ws, ws, filepath.Join(notes, "discussions", "m1", "reply.md"), roots); !ok {
		t.Fatal("expected controlled discussion notes write allowed")
	}
	for _, denied := range []string{
		filepath.Join(outside, "evil.txt"),
		filepath.Join(ws, ".git", "hooks", "pre-commit"),
		filepath.Join(ws, ".git", "config"),
		filepath.Join(ws, "sub", ".git", "hooks", "post-checkout"),
		filepath.Join(ws, "sub", ".git", "config"),
		escapeLink,
	} {
		if ok, _ := MatchWorkspaceSandboxWrite(ws, ws, denied, roots); ok {
			t.Errorf("MatchWorkspaceSandboxWrite unexpectedly allowed %q", denied)
		}
	}
}

func TestReadOnlyEnvScrubPrefix(t *testing.T) {
	home := t.TempDir()
	l := Launcher{Exe: "/bin/posse", Home: home}

	// 1. 默认只读终端清洗高危凭据变量，但未配置 sandbox-upstreams.json 时暂保留 SENTRY_AUTH_TOKEN 兼容旧配置
	r, err := l.Launch("claude", Model{Permission: PermissionReadOnly}, "check")
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.Argv[len(r.Argv)-1]
	if !strings.Contains(cmd, "unset ") || !strings.Contains(cmd, "XAGENT_TOKEN") || !strings.Contains(cmd, "SSH_AUTH_SOCK") {
		t.Fatalf("readonly launch missing env scrub: %q", cmd)
	}
	if strings.Contains(cmd, "SENTRY_AUTH_TOKEN") {
		t.Fatalf("SENTRY_AUTH_TOKEN should not be scrubbed before sandbox-upstreams.json is configured: %q", cmd)
	}

	// 2. 配置 sandbox-upstreams.json 后，只读终端连同 SENTRY_AUTH_TOKEN 与 GITLAB_TOKEN 一并清洗（Launch 与 Resume 均生效）
	upstreams := `{"sentry":{"baseUrl":"https://sentry.corp.example.com","token":"sntrys_123456"},"gitlab":{"baseUrl":"https://gitlab.corp.example.com","token":"glpat_123456"}}`
	if err := os.WriteFile(filepath.Join(home, "sandbox-upstreams.json"), []byte(upstreams), 0o600); err != nil {
		t.Fatal(err)
	}
	r2, err := l.Launch("antigravity", Model{Permission: PermissionReadOnly}, "check")
	if err != nil {
		t.Fatal(err)
	}
	cmd2 := r2.Argv[len(r2.Argv)-1]
	if !strings.Contains(cmd2, "SENTRY_AUTH_TOKEN") || !strings.Contains(cmd2, "GITLAB_TOKEN") || !strings.Contains(cmd2, "GITLAB_PRIVATE_TOKEN") {
		t.Fatalf("readonly launch with sandbox-upstreams.json must scrub sentry/gitlab tokens: %q", cmd2)
	}
	r3, err := l.ResumeWithModel("claude", "sid-1", "", Model{Permission: PermissionReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if cmd3 := r3.Argv[len(r3.Argv)-1]; !strings.Contains(cmd3, "SENTRY_AUTH_TOKEN") || !strings.Contains(cmd3, "XAGENT_TOKEN") {
		t.Fatalf("readonly resume missing env scrub: %q", cmd3)
	}
}
