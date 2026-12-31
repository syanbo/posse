package agent

import "testing"

func TestSwitchSpecFor(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		sp, ok := SwitchSpecFor("claude")
		if !ok || !sp.SupportsModel || !sp.SupportsEffort || !sp.SupportsCompact || sp.TerminalOnly {
			t.Fatalf("unexpected claude spec: %+v ok=%v", sp, ok)
		}
		if got := sp.ModelCommand("claude-opus-4-6", "high"); got != "/model claude-opus-4-6" {
			t.Fatalf("claude ModelCommand = %q", got)
		}
		if got := sp.EffortCommand("claude-opus-4-6", "max"); got != "/effort max" {
			t.Fatalf("claude EffortCommand = %q", got)
		}
		if got := sp.EffortCommand("", "auto"); got != "/effort auto" {
			t.Fatalf("claude auto EffortCommand = %q", got)
		}
	})

	t.Run("codex", func(t *testing.T) {
		sp, ok := SwitchSpecFor("codex")
		if !ok || !sp.CombinedEffort || !sp.SupportsModel || !sp.SupportsEffort || !sp.SupportsCompact {
			t.Fatalf("unexpected codex spec: %+v ok=%v", sp, ok)
		}
		if got := sp.ModelCommand("gpt-5.4", ""); got != "/model gpt-5.4" {
			t.Fatalf("codex model only = %q", got)
		}
		if got := sp.ModelCommand("gpt-5.4", "xhigh"); got != "/model gpt-5.4 --reasoning=xhigh" {
			t.Fatalf("codex model+effort = %q", got)
		}
		if got := sp.EffortCommand("", "high"); got != "" {
			t.Fatalf("codex effort without model = %q, want empty", got)
		}
	})

	t.Run("antigravity_and_grok", func(t *testing.T) {
		for _, tc := range []struct {
			in, name string
		}{
			{"agy", "antigravity"},
			{"antigravity", "antigravity"},
			{"grok", "grok"},
			{"cursor", "grok"},
		} {
			sp, ok := SwitchSpecFor(tc.in)
			if !ok || sp.Agent != tc.name || !sp.SupportsModel || !sp.SupportsEffort || !sp.SupportsCompact {
				t.Fatalf("SwitchSpecFor(%q) = %+v ok=%v", tc.in, sp, ok)
			}
			if got := sp.ModelCommand("m1", ""); got != "/model m1" {
				t.Fatalf("%s ModelCommand = %q", tc.in, got)
			}
			if got := sp.EffortCommand("m1", "HIGH"); got != "/effort high" {
				t.Fatalf("%s EffortCommand = %q", tc.in, got)
			}
		}
	})

	t.Run("opencode", func(t *testing.T) {
		sp, ok := SwitchSpecFor("opencode")
		if !ok || !sp.TerminalOnly || sp.SupportsModel || !sp.SupportsCompact {
			t.Fatalf("unexpected opencode spec: %+v ok=%v", sp, ok)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		if _, ok := SwitchSpecFor("shell"); ok {
			t.Fatal("expected shell to be unsupported")
		}
	})
}
