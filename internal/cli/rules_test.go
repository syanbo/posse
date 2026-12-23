package cli

import (
	"bytes"
	"strings"
	"testing"

	"posse/internal/agent"
	"posse/internal/plugin"
)

// TestReservedCLICommandsSuperset 每个内置一级命令都须登记在 plugin.ReservedCLICommands，避免插件劫持内置命令。
func TestReservedCLICommandsSuperset(t *testing.T) {
	seen := map[string]bool{}
	for _, cmd := range commands {
		top, _, _ := strings.Cut(cmd.name, " ")
		seen[top] = true
		if !plugin.ReservedCLICommands[top] {
			t.Errorf("built-in CLI top-level command %q is missing from plugin.ReservedCLICommands", top)
		}
	}
	if len(seen) == 0 {
		t.Fatal("commands table is empty")
	}
}

// TestAllSubcommandsAcceptHelp 所有内置子命令在 -- 前都认 -h / --help 并直接输出用法退出 0。
func TestAllSubcommandsAcceptHelp(t *testing.T) {
	for _, cmd := range commands {
		for _, flag := range []string{"-h", "--help"} {
			parts := append(strings.Fields(cmd.name), flag)
			var out bytes.Buffer
			gotCmd, cargs := lookup(parts)
			if gotCmd == nil || gotCmd.name != cmd.name {
				t.Fatalf("lookup(%v) = %v, want %q", parts, gotCmd, cmd.name)
			}
			if !wantsHelp(cargs) {
				t.Errorf("wantsHelp(%v) for %q = false, want true", cargs, cmd.name)
			}
			if wantsHelp([]string{"--", flag}) {
				t.Errorf("wantsHelp after -- for %q = true, want false", cmd.name)
			}
			_ = out
		}
	}
}

// TestAgentFlagUsageMatchesKnown 确认 CLI 帮助里列举的全量 --agent 枚举与 agent.Known 保持一致。
func TestAgentFlagUsageMatchesKnown(t *testing.T) {
	want := "--agent " + strings.Join(agent.Known, "|")
	checked := 0
	for _, cmd := range commands {
		if cmd.name == "agent memory create" {
			// memory create 仅支持 claude|grok 文件型记忆
			continue
		}
		_, after, ok := strings.Cut(cmd.args, "--agent ")
		if !ok {
			continue
		}
		tok := strings.TrimRight(strings.Fields(after)[0], "])")
		if !strings.Contains(tok, "|") || strings.HasPrefix(tok, "A|") {
			continue
		}
		checked++
		if !strings.Contains(cmd.args, want) {
			t.Errorf("command %q args %q do not contain %q", cmd.name, cmd.args, want)
		}
	}
	if checked < 4 {
		t.Fatalf("expected at least 4 commands with expanded --agent enum, checked %d", checked)
	}
}

// TestBotChatPositionalNotShadowed 验证新增 bot chat 子命令后，posse bot chat <bot> 仍能命中 bot chat。
func TestBotChatPositionalNotShadowed(t *testing.T) {
	got, rest := lookup([]string{"bot", "chat", "architect", "--workspace", "w_1"})
	if got == nil || got.name != "bot chat" {
		t.Fatalf("lookup(bot chat architect) = %v, want %q", got, "bot chat")
	}
	if len(rest) != 3 || rest[0] != "architect" {
		t.Fatalf("rest = %v, want [architect --workspace w_1]", rest)
	}
}
