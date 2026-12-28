package agent

import "testing"

func TestParseTargets(t *testing.T) {
	tTrue, tFalse := true, false
	cases := []struct {
		raw  string
		want []TargetSpec
	}{
		{
			raw: "agy:carbon/high,grok:grok-4.7[context=256k,fast=true]/high",
			want: []TargetSpec{
				{Agent: "antigravity", Model: Model{Name: "carbon", Effort: "high"}},
				{Agent: "grok", Model: Model{Name: "grok-4.7[context=256k,fast=true]", Effort: "high"}},
			},
		},
		{
			raw: "opencode:openai/gpt-5,opencode:openai/gpt-5/high,opencode:mistral/medium,codex:gpt-5.5/ultra+fast,codex/ultra,claude/medium-fast",
			want: []TargetSpec{
				{Agent: "opencode", Model: Model{Name: "openai/gpt-5"}},
				{Agent: "opencode", Model: Model{Name: "openai/gpt-5", Effort: "high"}},
				{Agent: "opencode", Model: Model{Name: "mistral/medium"}},
				{Agent: "codex", Model: Model{Name: "gpt-5.5", Effort: "ultra", Fast: &tTrue}},
				{Agent: "codex", Model: Model{Effort: "ultra"}},
				{Agent: "claude", Model: Model{Effort: "medium", Fast: &tFalse}},
			},
		},
	}
	for _, tc := range cases {
		got, err := ParseTargets(tc.raw)
		if err != nil {
			t.Fatalf("ParseTargets(%q): %v", tc.raw, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("ParseTargets(%q) len=%d, want %d", tc.raw, len(got), len(tc.want))
		}
		for i := range got {
			w := tc.want[i]
			g := got[i]
			if g.Agent != w.Agent || g.Name != w.Name || g.Effort != w.Effort || (g.Fast == nil) != (w.Fast == nil) || (g.Fast != nil && *g.Fast != *w.Fast) {
				t.Fatalf("ParseTargets(%q)[%d] = %+v, want %+v", tc.raw, i, g, w)
			}
		}
	}

	for _, bad := range []string{"", "agy,,codex", "unknown:m", "agy,", "agy:", "claude:+fast", "codex:/high", "grok:grok-4.7[context=256k,agy:carbon/high", "grok:a]b"} {
		if _, err := ParseTargets(bad); err == nil {
			t.Fatalf("ParseTargets(%q) succeeded, want error", bad)
		}
	}
}
