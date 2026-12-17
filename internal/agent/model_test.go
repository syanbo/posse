package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchModel(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	cases := []struct {
		agent string
		m     Model
		want  string
	}{
		{"claude", Model{Name: "opus", Effort: "high"}, "--model 'opus' --effort 'high'"},
		{"codex", Model{Name: "gpt-5.5", Effort: "xhigh"}, `--model 'gpt-5.5' -c 'model_reasoning_effort="xhigh"'`},
		{"grok", Model{Effort: "low"}, "--reasoning-effort 'low'"},
		{"cursor", Model{Name: "claude-opus-4-8", Effort: "high"}, "grok --session-id"},
	}
	for _, c := range cases {
		r, err := l.Launch(c.agent, c.m, "do it")
		if err != nil {
			t.Fatal(err)
		}
		cmd := strings.Join(r.Argv, " ")
		if !strings.Contains(cmd, c.want) {
			t.Errorf("%s: %s lacks %s", c.agent, cmd, c.want)
		}
	}
	// 不指定时不加参数，沿用 agent 自己的默认设置
	r, _ := l.Launch("claude", Model{}, "")
	if cmd := strings.Join(r.Argv, " "); strings.Contains(cmd, "--model") || strings.Contains(cmd, "--effort") {
		t.Errorf("default launch has model args: %s", cmd)
	}
}

func TestLaunchFastMode(t *testing.T) {
	home := t.TempDir()
	l := Launcher{Exe: "/bin/posse", Home: home}
	fastTrue, fastFalse := true, false

	// Claude: fast=true 写独立 claude-hooks-fast.json 且保留 hooks，fast=false 写 claude-hooks-nofast.json，nil 不含 fastMode
	rFast, err := l.Launch("claude", Model{Name: "claude-opus-5-5", Fast: &fastTrue}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(rFast.Argv, " "); !strings.Contains(cmd, "claude-hooks-fast.json") {
		t.Fatalf("claude fast launch should use claude-hooks-fast.json: %s", cmd)
	}
	var doc map[string]any
	raw, err := os.ReadFile(filepath.Join(home, "claude-hooks-fast.json"))
	if err != nil || json.Unmarshal(raw, &doc) != nil || doc["fastMode"] != true || doc["hooks"] == nil {
		t.Fatalf("claude-hooks-fast.json unexpected: err=%v doc=%v", err, doc)
	}

	rNoFast, err := l.Launch("claude", Model{Name: "claude-opus-5-5", Fast: &fastFalse}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(rNoFast.Argv, " "); !strings.Contains(cmd, "claude-hooks-nofast.json") {
		t.Fatalf("claude no-fast launch should use claude-hooks-nofast.json: %s", cmd)
	}
	doc = nil
	raw, err = os.ReadFile(filepath.Join(home, "claude-hooks-nofast.json"))
	if err != nil || json.Unmarshal(raw, &doc) != nil || doc["fastMode"] != false || doc["hooks"] == nil {
		t.Fatalf("claude-hooks-nofast.json unexpected: err=%v doc=%v", err, doc)
	}

	// 默认启动不写 fastMode，避免压制会话内 /fast
	if _, err := l.Launch("claude", Model{}, ""); err != nil {
		t.Fatal(err)
	}
	doc = nil
	raw, err = os.ReadFile(filepath.Join(home, "claude-hooks.json"))
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("claude-hooks.json read failed: %v", err)
	}
	if _, has := doc["fastMode"]; has {
		t.Fatalf("default claude-hooks.json must not set fastMode: %v", doc)
	}

	// Codex: fast=true -> service_tier="fast", fast=false -> service_tier=""
	rcOn, err := l.Launch("codex", Model{Name: "gpt-6.2-sol", Fast: &fastTrue}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(rcOn.Argv, " "); !strings.Contains(cmd, `-c 'service_tier="fast"'`) {
		t.Fatalf("codex fast=true missing service_tier: %s", cmd)
	}
	rcOff, err := l.Launch("codex", Model{Name: "gpt-6.2-sol", Fast: &fastFalse}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(rcOff.Argv, " "); !strings.Contains(cmd, `-c 'service_tier=""'`) {
		t.Fatalf("codex fast=false missing empty service_tier override: %s", cmd)
	}

	// Grok: 快速模式写进模型名的方括号，与 --reasoning-effort 同时生效
	rg, err := l.Launch("grok", Model{Name: "grok-4.7", Effort: "low", Fast: &fastTrue}, "")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(rg.Argv, " "); !strings.Contains(cmd, "--model 'grok-4.7[fast=true]' --reasoning-effort 'low'") {
		t.Fatalf("grok fast launch unexpected: %s", cmd)
	}
	rg, _ = l.Launch("grok", Model{Name: "grok-4.7[context=256k]", Fast: &fastFalse}, "")
	if cmd := strings.Join(rg.Argv, " "); !strings.Contains(cmd, "--model 'grok-4.7[context=256k,fast=false]'") {
		t.Fatalf("grok fast should join existing params: %s", cmd)
	}

	// 没有模型时 Grok 无处写快速模式；Antigravity 不支持
	for _, ag := range []string{"grok", "antigravity"} {
		if _, err := l.Launch(ag, Model{Fast: &fastTrue}, ""); err == nil {
			t.Errorf("%s with fast=true and no model should fail", ag)
		}
	}
}

// 派出去的 Grok worker 不弹工作区信任框；用户自己开的照 Grok 的默认，第一次进目录时问。
func TestGrokWorkerTrust(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	r, err := l.Launch("grok", Model{Worker: true}, "do it")
	if err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(r.Argv, " "); !strings.Contains(cmd, "--trust") {
		t.Errorf("worker 应带 --trust：%s", cmd)
	}
	r, _ = l.Launch("grok", Model{}, "")
	if cmd := strings.Join(r.Argv, " "); strings.Contains(cmd, "--trust") {
		t.Errorf("用户自己开的不该带 --trust：%s", cmd)
	}
	r, _ = l.Launch("claude", Model{Worker: true}, "")
	if cmd := strings.Join(r.Argv, " "); strings.Contains(cmd, "--trust") {
		t.Errorf("只有 Grok 加：%s", cmd)
	}
}

func TestResumeWithModelArgs(t *testing.T) {
	l := Launcher{Exe: "/bin/posse", Home: t.TempDir()}
	SetPermissionMode(l.Home, PermissionAsk)
	fastTrue := true
	fastFalse := false

	// Antigravity: --conversation 后跟 --model / --effort
	r, err := l.ResumeWithModel("antigravity", "conv-1", "/repo", Model{Name: "gemini-4-neon", Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Command, "agy --conversation 'conv-1' --model 'gemini-4-neon' --effort 'high'") {
		t.Fatalf("antigravity resume command missing model/effort: %s", r.Command)
	}

	// Claude: --resume 带 --model / --effort 与 fastMode settings
	r, err = l.ResumeWithModel("claude", "sid-1", "/repo", Model{Name: "claude-opus-5-5", Effort: "xhigh", Fast: &fastTrue})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Command, "claude-hooks-fast.json") || !strings.Contains(r.Command, "--resume 'sid-1' --model 'claude-opus-5-5' --effort 'xhigh'") {
		t.Fatalf("claude resume command unexpected: %s", r.Command)
	}

	// Codex: --model / -c model_reasoning_effort / -c service_tier 均在 resume 子命令之前
	r, err = l.ResumeWithModel("codex", "codex-1", "/repo", Model{Name: "gpt-6.2-sol", Effort: "high", Fast: &fastFalse})
	if err != nil {
		t.Fatal(err)
	}
	iModel := strings.Index(r.Command, "--model 'gpt-6.2-sol'")
	iEffort := strings.Index(r.Command, `-c 'model_reasoning_effort="high"'`)
	iFast := strings.Index(r.Command, `-c 'service_tier=""'`)
	iResume := strings.Index(r.Command, "resume 'codex-1'")
	if iModel < 0 || iEffort < 0 || iFast < 0 || iResume < 0 || iModel > iResume || iEffort > iResume || iFast > iResume {
		t.Fatalf("codex resume command order unexpected: %s", r.Command)
	}

	// Grok: --resume 带 --plugin-dir / --model / --reasoning-effort
	grokDir := Quote(GrokHookDir(l.Home))
	r, err = l.ResumeWithModel("grok", "grok-1", "/repo", Model{Name: "grok-4.7", Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Command, "grok --resume 'grok-1' --plugin-dir "+grokDir+" --model 'grok-4.7' --reasoning-effort 'high'") {
		t.Fatalf("grok resume command unexpected: %s", r.Command)
	}

	// 旧记录里的 cursor 按 grok 恢复；Worker 时保留 --trust
	r, err = l.ResumeWithModel("cursor", "cur-1", "/repo", Model{Name: "gpt-5.4-high-fast", Worker: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Command, "grok --resume 'cur-1' --plugin-dir "+grokDir+" --trust --model 'gpt-5.4-high-fast'") {
		t.Fatalf("cursor resume command unexpected: %s", r.Command)
	}
}

func TestNormalizeResumeModel(t *testing.T) {
	fastOn := true
	// Antigravity: 拆档位后缀、清 fast
	m := NormalizeResumeModel("antigravity", "gemini-4-neon-high", "", &fastOn)
	if m.Name != "gemini-4-neon" || m.Effort != "high" || m.Fast != nil {
		t.Fatalf("antigravity normalize = %+v", m)
	}
	// Grok: 有模型时保留 fast，没有模型时去掉（无处可写）
	m = NormalizeResumeModel("grok", "grok-4.7", "high", &fastOn)
	if m.Name != "grok-4.7" || m.Effort != "high" || m.Fast == nil || !*m.Fast {
		t.Fatalf("grok normalize = %+v", m)
	}
	m = NormalizeResumeModel("cursor", "default", "high", &fastOn)
	if m.Name != "" || m.Effort != "high" || m.Fast != nil {
		t.Fatalf("grok without model should drop fast: %+v", m)
	}
	// Claude: 过滤 <synthetic>，保留正常模型与 fast
	m = NormalizeResumeModel("claude", "<synthetic>", "high", &fastOn)
	if m.Name != "" || m.Effort != "high" || m.Fast == nil || !*m.Fast {
		t.Fatalf("claude synthetic normalize = %+v", m)
	}
}
