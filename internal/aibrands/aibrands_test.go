package aibrands

import (
	"bytes"
	"testing"
)

func TestCatalogCompleteAndClean(t *testing.T) {
	all := All()
	if len(all) != 16 {
		t.Fatalf("catalog size = %d, want 16", len(all))
	}
	seen := map[string]bool{}
	colorCnt := 0
	for _, b := range all {
		if seen[b.Slug] {
			t.Fatalf("duplicate slug %q", b.Slug)
		}
		seen[b.Slug] = true
		if got, ok := Lookup(b.Slug); !ok || got != b {
			t.Fatalf("Lookup(%q) = (%v, %v), want %v", b.Slug, got, ok, b)
		}
		checkSVG := func(color bool) {
			raw, ok := SVGBytes(b.Slug, color)
			if !ok || !bytes.HasPrefix(raw, []byte("<svg")) {
				t.Fatalf("SVGBytes(%q, color=%v) invalid", b.Slug, color)
			}
			for _, forbidden := range [][]byte{[]byte("<filter"), []byte("<mask"), []byte("<style"), []byte("1em"), []byte("flex:none")} {
				if bytes.Contains(raw, forbidden) {
					t.Fatalf("SVG %q (color=%v) contains forbidden %q", b.Slug, color, forbidden)
				}
			}
		}
		checkSVG(false)
		if b.HasColor {
			colorCnt++
			checkSVG(true)
		} else {
			// 无彩色版时 color=true 应自动回退到单色版
			mono, _ := SVGBytes(b.Slug, false)
			fb, ok := SVGBytes(b.Slug, true)
			if !ok || !bytes.Equal(mono, fb) {
				t.Fatalf("SVGBytes(%q, true) did not fall back to mono", b.Slug)
			}
		}
	}
	if colorCnt != 9 {
		t.Fatalf("color variants = %d, want 9", colorCnt)
	}
}

func TestMatchModelSharedVectors(t *testing.T) {
	// 与手机端 mobile/test/aibrands_test.dart 共享同一组匹配向量，确保双端行为一致。
	cases := []struct {
		agent string
		id    string
		label string
		want  string
	}{
		{"claude", "claude-opus-4-6", "Opus 4.6", "claude"},
		{"claude", "opus", "Opus", "claude"},
		{"claude", "sonnet", "Sonnet 4.6", "claude"},
		{"claude", "haiku", "Haiku", "claude"},
		{"codex", "gpt-5.4", "GPT-5.4", "openai"},
		{"codex", "gpt-5.3-codex", "GPT-5.3 Codex", "codex"},
		{"codex", "o3", "o3", "openai"},
		{"codex", "o4-mini", "o4-mini", "openai"},
		{"antigravity", "gemini-4-neon", "Gemini 4 Neon", "gemini"},
		{"antigravity", "gemini-pro-orchestrator-neon", "Orchestrator (Neon)", "gemini"},
		{"grok", "grok-4", "Grok 4", "grok"},
		{"grok", "gpt-5.4", "GPT-5.4", "openai"},
		{"opencode", "google-ai-plan/gemini-4-neon", "Gemini 4 Neon", "gemini"},
		{"opencode", "google-ai-plan/custom-preview", "Custom Preview", "google"},
		{"opencode", "anthropic/claude-sonnet-4-6", "Claude Sonnet 4.6", "claude"},
		{"opencode", "anthropic/custom-model", "Custom", "anthropic"},
		{"opencode", "opencode/deepseek-v4.1-flash-free", "DeepSeek V4.1 Flash", "deepseek"},
		{"opencode", "opencode/big-pickle", "Big Pickle", "opencode"},
		{"opencode", "openrouter/qwen/qwen3-coder", "Qwen3 Coder", "qwen"},
		{"opencode", "openrouter/auto", "Auto", "openrouter"},
		{"opencode", "ollama/llama4-scout", "Llama 4 Scout", "ollama"},
		{"opencode", "moonshot/kimi-k2", "Kimi K2", "kimi"},
		{"opencode", "volcengine/doubao-seed-code", "Doubao Seed", "doubao"},
		{"opencode", "openai/gpt-5.4", "GPT-5.4", "openai"},
		{"", "gpt4o", "GPT4o", "openai"},
		{"", "deepseekv3", "DeepSeekV3", "deepseek"},
		{"", "claude4", "Claude4", "claude"},
		{"", "grok4", "Grok4", "grok"},
		{"", "kimi2", "Kimi2", "kimi"},
		{"", "gptfoo", "GptFoo", ""},
		{"", "kimia", "Kimia", ""},
		{"", "pro1-custom", "Pro1 Custom", ""},
		{"", "my-private-model", "My Model", ""},
		{"", "", "", ""},
	}
	for _, tc := range cases {
		got, ok := MatchModel(tc.agent, tc.id, tc.label)
		if tc.want == "" {
			if ok {
				t.Errorf("MatchModel(%q, %q, %q) = %q, want no match", tc.agent, tc.id, tc.label, got.Slug)
			}
			continue
		}
		if !ok || got.Slug != tc.want {
			t.Errorf("MatchModel(%q, %q, %q) = (%q, %v), want %q", tc.agent, tc.id, tc.label, got.Slug, ok, tc.want)
		}
	}
}
