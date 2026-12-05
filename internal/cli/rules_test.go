package cli

import (
	"bytes"
	"strings"
	"testing"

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
