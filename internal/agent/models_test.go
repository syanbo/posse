package agent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseAntigravityModels(t *testing.T) {
	raw := `Fetching available models...
gemini-4-neon-high	Gemini 4 Neon (High)
gemini-4-neon-xhigh	Gemini 4 Neon (XHigh)
gemini-4-neon-medium	Gemini 4 Neon (Medium)
gemini-4-neon-low	Gemini 4 Neon (Low)
gemini-4-carbon-medium	Gemini 4 Carbon (Medium)
gemini-4-carbon-high	Gemini 4 Carbon (High)
gemini-4-carbon-low	Gemini 4 Carbon (Low)
gemini-pro-orchestrator-neon	Orchestrator (Neon)
gpt-oss-120b-medium	GPT-OSS 120B (Medium)
`
	got := ParseAntigravityModels(raw)
	if len(got) != 4 {
		t.Fatalf("got %d models, want 4: %+v", len(got), got)
	}
	if got[0].ID != "gemini-4-neon" || got[0].Label != "Gemini 4 Neon" ||
		!slices.Equal(got[0].Efforts, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("unexpected neon: %+v", got[0])
	}
	if got[1].ID != "gemini-4-carbon" || got[1].Label != "Gemini 4 Carbon" ||
		!slices.Equal(got[1].Efforts, []string{"low", "medium", "high"}) {
		t.Fatalf("unexpected carbon: %+v", got[1])
	}
	if got[2].ID != "gemini-pro-orchestrator-neon" || got[2].Label != "Orchestrator (Neon)" || len(got[2].Efforts) != 0 {
		t.Fatalf("unexpected orchestrator: %+v", got[2])
	}
	if got[3].ID != "gpt-oss-120b" || got[3].Label != "GPT-OSS 120B" ||
		!slices.Equal(got[3].Efforts, []string{"medium"}) {
		t.Fatalf("unexpected gpt-oss: %+v", got[3])
	}
}

func TestSplitAntigravityModelEffort(t *testing.T) {
	base, ef, ok := SplitAntigravityModelEffort("gemini-4-neon-xhigh")
	if !ok || base != "gemini-4-neon" || ef != "xhigh" {
		t.Fatalf("got (%q, %q, %v)", base, ef, ok)
	}
	base, ef, ok = SplitAntigravityModelEffort("gemini-pro-orchestrator-neon")
	if ok || base != "gemini-pro-orchestrator-neon" || ef != "" {
		t.Fatalf("expected no split, got (%q, %q, %v)", base, ef, ok)
	}
}

func TestParseGrokModels(t *testing.T) {
	raw := "You are not authenticated.\n\nDefault model: grok-4.7\n\nAvailable models:\n  * grok-4.7 (default)\n    grok-4.6\n"
	got := ParseGrokModels(raw)
	if len(got) != 2 {
		t.Fatalf("got %d models, want 2: %+v", len(got), got)
	}
	if got[0].ID != "grok-4.7" || !got[0].Default {
		t.Fatalf("unexpected default grok model: %+v", got[0])
	}
	if got[1].ID != "grok-4.6" || got[1].Default {
		t.Fatalf("unexpected second grok model: %+v", got[1])
	}
}

func TestParseGrokModelsUnified(t *testing.T) {
	raw := "You are logged in with cursor.com.\n\nDefault model: grok-4.7\n\nAvailable models:\n  - default\n  * grok-4.7 (default)\n  - grok-4.6\n  - claude-opus-5-5\n"
	got := ParseGrokModels(raw)
	if len(got) != 4 {
		t.Fatalf("got %d models, want 4: %+v", len(got), got)
	}
	if got[0].ID != "default" || got[0].Label != "Auto" || len(got[0].Efforts) != 0 || got[0].Default {
		t.Fatalf("unexpected auto entry: %+v", got[0])
	}
	if got[1].ID != "grok-4.7" || !got[1].Default {
		t.Fatalf("unexpected default model: %+v", got[1])
	}
	if got[2].ID != "grok-4.6" || got[3].ID != "claude-opus-5-5" || got[2].Default {
		t.Fatalf("dash prefix should be stripped: %+v", got[2:])
	}
}

func TestParseCodexModelsCache(t *testing.T) {
	raw := `{
  "models": [
    {
      "slug": "gpt-6.2-sol",
      "display_name": "GPT-6.2-Sol",
      "default_reasoning_level": "medium",
      "supported_reasoning_levels": [{"effort": "low"}, {"effort": "medium"}, {"effort": "high"}],
      "visibility": "list"
    },
    {
      "slug": "gpt-reserve",
      "display_name": "GPT-Reserve",
      "default_reasoning_level": "medium",
      "supported_reasoning_levels": [{"effort": "medium"}],
      "visibility": "hide"
    }
  ]
}`
	got, err := ParseCodexModelsCache([]byte(raw))
	if err != nil {
		t.Fatalf("ParseCodexModelsCache: %v", err)
	}
	if len(got) != 1 || got[0].ID != "gpt-6.2-sol" || got[0].DefaultEffort != "medium" ||
		!slices.Equal(got[0].Efforts, []string{"low", "medium", "high"}) {
		t.Fatalf("unexpected codex models: %+v", got)
	}
}

func TestClaudeModels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"claude-opus-5-5","effortLevel":"high"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ClaudeModels(t.TempDir())
	if got.Source != "static" || len(got.Models) != 5 {
		t.Fatalf("unexpected claude list: %+v", got)
	}
	if got.Models[0].ID != "claude-opus-5-5" || !got.Models[0].Default || got.Models[0].DefaultEffort != "high" {
		t.Fatalf("custom default model should be prepended: %+v", got.Models[0])
	}
}

func TestValidateModel(t *testing.T) {
	if err := ValidateModel("antigravity", Model{Name: "gemini-4-neon", Effort: "high"}); err != nil {
		t.Fatalf("antigravity should pass: %v", err)
	}
	if err := ValidateModel("claude", Model{Name: "opus", Effort: "max"}); err != nil {
		t.Fatalf("claude should pass: %v", err)
	}
	fastOn := true
	if err := ValidateModel("grok", Model{Name: "grok-4.7", Fast: &fastOn}); err != nil {
		t.Fatalf("grok with fast should pass: %v", err)
	}
	if err := ValidateModel("grok", Model{Fast: &fastOn}); err == nil {
		t.Fatalf("grok fast without a model should fail")
	}
	if err := ValidateModel("grok", Model{Name: "grok-4.7[fast=false]", Fast: &fastOn}); err == nil {
		t.Fatalf("grok fast twice should fail")
	}
	if err := ValidateModel("antigravity", Model{Name: "gemini-4-neon", Fast: &fastOn}); err == nil {
		t.Fatalf("antigravity with fast should fail")
	}
}

func TestParseClaudeListModelsAndMergeSettings(t *testing.T) {
	stdout := `{"type":"control_response","response":{"subtype":"success","request_id":"posse-models","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"],"supportsFastMode":true},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus","description":"Opus 5.5 · Best for everyday","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"],"supportsFastMode":true},{"value":"fable","resolvedModel":"claude-fable-5-2","displayName":"Fable","description":"Fable 5.2 · Hardest tasks","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"],"supportsFastMode":true},{"value":"sonnet","resolvedModel":"claude-sonnet-5-5","displayName":"Sonnet","description":"Sonnet 5.5 · Routine","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"],"supportsFastMode":false},{"value":"haiku","resolvedModel":"claude-haiku-5-5","displayName":"Haiku","description":"Haiku 5.5 · Fastest","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"]},{"value":"disabled-placeholder","displayName":"Old","disabled":true}]}}}` + "\n"
	parsed := ParseClaudeListModels(stdout)
	if len(parsed) != 4 {
		t.Fatalf("got %d models, want 4: %+v", len(parsed), parsed)
	}
	if parsed[0].ID != "claude-opus-5-5" || parsed[0].Label != "Opus 5.5" || !parsed[0].Default || !parsed[0].SupportsFast || !slices.Equal(parsed[0].Aliases, []string{"opus"}) {
		t.Fatalf("unexpected opus: %+v", parsed[0])
	}
	if parsed[2].ID != "claude-sonnet-5-5" || parsed[2].SupportsFast {
		t.Fatalf("sonnet should not support fast: %+v", parsed[2])
	}

	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	settings := `{
		"fastMode": true,
		"modelSettings": {
			"claude-opus-4-8": {"effortLevel": "xhigh"},
			"claude-fable-5-1": {"effortLevel": "high"},
			"group/codex-opus5.5": {"effortLevel": "medium"}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	merged := MergeClaudeUserSettings(parsed, t.TempDir(), "cli")
	if !merged.DefaultFast || merged.DefaultModel != "claude-opus-5-5" || !merged.SupportsFast {
		t.Fatalf("unexpected merged defaults: %+v", merged)
	}
	if len(merged.Models) != 6 {
		t.Fatalf("expected 4 live + 2 clean historical models (ignoring group/*), got %d: %+v", len(merged.Models), merged.Models)
	}
	if merged.Models[4].ID != "claude-fable-5-1" || merged.Models[4].Label != "Fable 5.1" || merged.Models[5].ID != "claude-opus-4-8" {
		t.Fatalf("historical models should be sorted desc by version: %+v", merged.Models[4:])
	}
	// 旧短别名 opus 应命中 claude-opus-5-5，且校验支持 fast / sonnet 不支持 fast
	fastOn := true
	if err := ValidateModelWithCatalog("claude", Model{Name: "opus", Effort: "max", Fast: &fastOn}, &merged); err != nil {
		t.Fatalf("alias opus with fast should pass: %v", err)
	}
	if err := ValidateModelWithCatalog("claude", Model{Name: "sonnet", Fast: &fastOn}, &merged); err == nil {
		t.Fatalf("sonnet with fast should fail catalog validation")
	}
}

func TestCodexModelsCacheAndConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	cache := `{
  "models": [
    {
      "slug": "gpt-6.2-sol",
      "display_name": "GPT-6.2-Sol",
      "default_reasoning_level": "low",
      "supported_reasoning_levels": [{"effort": "low"}, {"effort": "high"}, {"effort": "ultra"}],
      "service_tiers": [{"id": "priority", "name": "Fast"}],
      "visibility": "list"
    },
    {
      "slug": "gpt-legacy",
      "display_name": "GPT-Legacy",
      "default_reasoning_level": "medium",
      "supported_reasoning_levels": [{"effort": "medium"}],
      "additional_speed_tiers": ["fast"],
      "visibility": "list"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "model = \"gpt-6.2-sol\"\nmodel_reasoning_effort = \"high\"\nservice_tier = \"fast\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	got := CodexModels(t.TempDir())
	if got.DefaultModel != "gpt-6.2-sol" || got.DefaultEffort != "high" || !got.DefaultFast || !got.SupportsFast {
		t.Fatalf("unexpected codex defaults: %+v", got)
	}
	if len(got.Models) != 2 || !got.Models[0].Default || !got.Models[0].SupportsFast || !got.Models[1].SupportsFast {
		t.Fatalf("unexpected codex models: %+v", got.Models)
	}
}

func TestParseGrokModelsCache(t *testing.T) {
	raw := `{"models":{
	  "0001":{"name":"grok-4.7","clientDisplayName":"Grok 4.7","supportsAgent":true,"parameterDefinitions":[
	    {"id":"context","parameterType":{"enumParameter":{"values":[{"value":"256k"}]}}},
	    {"id":"reasoning_effort","parameterType":{"enumParameter":{"values":[{"value":"low"},{"value":"high"}]}}},
	    {"id":"fast","parameterType":{"booleanParameter":{"values":[{"value":"false"},{"value":"true"}]}}}]},
	  "0000":{"name":"default","clientDisplayName":"Auto","supportsAgent":true},
	  "0002":{"name":"gpt-5.5","clientDisplayName":"GPT-5.5\u200b","parameterDefinitions":[
	    {"id":"reasoning","parameterType":{"enumParameter":{"values":[{"value":"none"},{"value":"extra-high"}]}}}]},
	  "0003":{"name":"no-agent","supportsAgent":false}}}`
	got := ParseGrokModelsCache([]byte(raw))
	if len(got) != 3 || got[0].ID != "default" || got[0].Label != "Auto" || got[1].ID != "grok-4.7" || got[2].ID != "gpt-5.5" {
		t.Fatalf("unexpected order or filter: %+v", got)
	}
	if !slices.Equal(got[1].Efforts, []string{"low", "high"}) || !got[1].SupportsFast {
		t.Fatalf("grok-4.7 params: %+v", got[1])
	}
	if !slices.Equal(got[2].Efforts, []string{"none", "extra-high"}) || got[2].SupportsFast || got[2].Label != "GPT-5.5" {
		t.Fatalf("gpt-5.5 params: %+v", got[2])
	}
}

func TestGrokModelsDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GROK_HOME", home)
	os.MkdirAll(filepath.Join(home, "agent-host"), 0o755)
	os.WriteFile(filepath.Join(home, "agent-host", "models_cache.json"), []byte(`{"models":{"0":{"name":"grok-4.7","parameterDefinitions":[{"id":"fast","parameterType":{"booleanParameter":{"values":[{"value":"true"}]}}}]},"1":{"name":"grok-4.6"}}}`), 0o644)
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("[models]\ndefault = \"grok-4.7[fast=true]\"\ndefault_reasoning_effort = \"high\"\n"), 0o644)
	got := GrokModels("")
	if got.DefaultModel != "grok-4.7" || !got.DefaultFast || got.DefaultEffort != "high" || !got.SupportsFast || !got.Models[0].Default || got.Models[1].Default {
		t.Fatalf("unexpected defaults: %+v", got)
	}
}

func TestResolveLaunchModelGrokFast(t *testing.T) {
	fastOn := true
	list := ModelList{Agent: "grok", DefaultModel: "grok-4.7"}
	if got := ResolveLaunchModel("grok", list, "", "high", &fastOn); got.Name != "grok-4.7" || got.Effort != "high" || got.Fast == nil || !*got.Fast {
		t.Fatalf("fast without model should use the default model, got %+v", got)
	}
	if got := ResolveLaunchModel("grok", ModelList{}, "", "", &fastOn); !got.IsZero() {
		t.Fatalf("fast without any model should be dropped, got %+v", got)
	}
	if got := ResolveLaunchModel("grok", list, "", "", nil); !got.IsZero() {
		t.Fatalf("no overrides should stay zero, got %+v", got)
	}
}

func TestCodexDefaultFastIgnoresCacheOrder(t *testing.T) {
	mk := func(firstFast, secondFast bool) ModelList {
		dir := t.TempDir()
		t.Setenv("CODEX_HOME", dir)
		tier := func(on bool) string {
			if on {
				return `[{"id":"priority","name":"Fast"}]`
			}
			return `[]`
		}
		cache := `{"models":[
			{"slug":"model-a","display_name":"A","visibility":"list","service_tiers":` + tier(firstFast) + `},
			{"slug":"model-b","display_name":"B","visibility":"list","service_tiers":` + tier(secondFast) + `}
		]}`
		os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(cache), 0o600)
		os.WriteFile(filepath.Join(dir, "config.toml"), []byte("model = \"model-a\"\n"), 0o600)
		return CodexModels(t.TempDir())
	}
	// 默认模型不支持快速、后面模型支持快速时，list.SupportsFast 必须按默认项为 false
	if got := mk(false, true); got.SupportsFast {
		t.Fatalf("default model without fast should keep list.SupportsFast=false regardless of later models: %+v", got)
	}
	if got := mk(true, false); !got.SupportsFast {
		t.Fatalf("default model with fast should keep list.SupportsFast=true: %+v", got)
	}
}

func TestParseClaudeListModelsMergesDuplicateIDsAndAliases(t *testing.T) {
	// 具体 ID 先于别名出现时，仍应合并 Aliases、Default 与 SupportsFast
	stdout := `{"type":"control_response","response":{"subtype":"success","request_id":"posse-models","response":{"models":[{"value":"default","resolvedModel":"claude-opus-5-5"},{"value":"claude-opus-5-5","displayName":"Opus 5.5"},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus","description":"Opus 5.5 · Best","supportsEffort":true,"supportedEffortLevels":["low","high"],"supportsFastMode":true}]}}}` + "\n"
	got := ParseClaudeListModels(stdout)
	if len(got) != 1 || got[0].ID != "claude-opus-5-5" || !got[0].Default || !got[0].SupportsFast || !slices.Equal(got[0].Aliases, []string{"opus"}) {
		t.Fatalf("expected merged entry with alias/default/fast: %+v", got)
	}
	// ValidateFastWithCatalog 在模型名为空时应校验默认模型是否支持快速模式
	fastOn := true
	cat := ModelList{
		Agent:        "claude",
		DefaultModel: "claude-sonnet-5-5",
		Models: []ModelOption{
			{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", Default: true, SupportsFast: false},
		},
	}
	if err := ValidateFastWithCatalog("claude", Model{Fast: &fastOn}, &cat); err == nil {
		t.Fatalf("expected default non-fast model to reject fast=true")
	}
	// 仅从 settings.json 补入的自定义默认模型与历史模型未探明快速能力，fast=true 必须放行
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"provider/custom-opus","fastMode":true,"modelSettings":{"claude-opus-4-8":{"effortLevel":"high"}}}`), 0o600)
	merged := MergeClaudeUserSettings([]ModelOption{
		{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", SupportsFast: false},
	}, t.TempDir(), "cli")
	for _, m := range []Model{{Fast: &fastOn}, {Name: "provider/custom-opus", Fast: &fastOn}, {Name: "claude-opus-4-8", Fast: &fastOn}} {
		if err := ValidateFastWithCatalog("claude", m, &merged); err != nil {
			t.Fatalf("unlisted/config-derived model %+v should allow fast=true: %v", m, err)
		}
	}
	if err := ValidateFastWithCatalog("claude", Model{Name: "claude-sonnet-5-5", Fast: &fastOn}, &merged); err == nil {
		t.Fatalf("live model known not to support fast should still be rejected")
	}
}
