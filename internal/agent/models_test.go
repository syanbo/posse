package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestParseCursorModels(t *testing.T) {
	raw := "Available models\n\nauto - Auto (default)\ngpt-5.3-codex-high - Codex 5.3 High\ngrok-4.7-low-fast - Grok 4.7  Low Fast\u200b\u200b\n"
	got := ParseCursorModels(raw)
	if len(got) != 3 {
		t.Fatalf("got %d models, want 3: %+v", len(got), got)
	}
	if !got[0].Default || got[0].ID != "auto" || len(got[0].Efforts) != 0 {
		t.Fatalf("unexpected auto: %+v", got[0])
	}
	if got[2].ID != "grok-4.7-low-fast" || got[2].Label != "Grok 4.7  Low Fast" {
		t.Fatalf("zero-width chars should be stripped: %+v", got[2])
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
	if err := ValidateModel("cursor", Model{Name: "gpt-5.3-codex-high"}); err != nil {
		t.Fatalf("cursor without effort should pass: %v", err)
	}
	if err := ValidateModel("cursor", Model{Name: "gpt-5.3-codex", Effort: "high"}); err == nil {
		t.Fatalf("cursor with effort should fail")
	}
	if err := ValidateModel("antigravity", Model{Name: "gemini-4-neon", Effort: "high"}); err != nil {
		t.Fatalf("antigravity should pass: %v", err)
	}
	if err := ValidateModel("claude", Model{Name: "opus", Effort: "max"}); err != nil {
		t.Fatalf("claude should pass: %v", err)
	}
	fastOn := true
	if err := ValidateModel("cursor", Model{Name: "gpt-5.3-codex", Fast: &fastOn}); err == nil {
		t.Fatalf("cursor with fast should fail")
	}
	if err := ValidateModel("grok", Model{Name: "grok-4.7", Fast: &fastOn}); err == nil {
		t.Fatalf("grok with fast should fail")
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

func TestGroupCursorModelsAndResolve(t *testing.T) {
	raw := strings.Join([]string{
		"Available models",
		"",
		"auto - Auto (default)",
		"gpt-5.3-codex - Codex 5.3",
		"gpt-5.3-codex-fast - Codex 5.3 Fast",
		"gpt-5.3-codex-high - Codex 5.3 High",
		"gpt-5.3-codex-high-fast - Codex 5.3 High Fast",
		"gpt-5.3-codex-extra-high - Codex 5.3 Extra High",
		"gpt-5.4-low - GPT-5.4 Low",
		"gpt-5.4-medium - GPT-5.4 Medium",
		"gpt-5.4-medium-fast - GPT-5.4 Medium Fast",
		"gpt-5.6-sol-none - GPT-5.6 Sol None",
		"gpt-5.6-sol-high - GPT-5.6 Sol High",
		"claude-opus-5-5-medium - Claude Opus 5.5 1M",
		"claude-opus-5-5-high - Claude Opus 5.5 1M High",
		"claude-opus-5-5-max - Claude Opus 5.5 1M Max",
		"claude-4.6-opus-high-thinking - Claude 4.6 Opus High Thinking",
		"claude-4.6-opus-max-thinking - Claude 4.6 Opus Max Thinking",
		"grok-4.7-low - Grok 4.7 Low",
		"grok-4.7-low-fast - Grok 4.7 Low Fast",
		"grok-4.7-high - Grok 4.7 High",
		"grok-4.7-high-fast - Grok 4.7 High Fast",
		"muse-spark-1.3-minimal - Muse Spark 1.3 Minimal",
	}, "\n")
	flat := ParseCursorModels(raw)
	groups := GroupCursorModels(flat)
	list := ModelList{Agent: "cursor", Models: flat, Groups: groups}

	// 1. claude-opus-5-5 无裸 ID，无档位词变体 claude-opus-5-5-medium 作为默认档位
	opus := FindDisplayModel(list, "claude-opus-5-5")
	if opus == nil || opus.DefaultEffort != "medium" || !slices.Equal(opus.Efforts, []string{"medium", "high", "max"}) {
		t.Fatalf("unexpected opus group: %+v", opus)
	}
	if m := ResolveLaunchModel("cursor", list, "claude-opus-5-5", "", nil); m.Name != "claude-opus-5-5-medium" || m.Effort != "" || m.Fast != nil {
		t.Fatalf("default effort should resolve to real variant, got %+v", m)
	}

	// 2. gpt-5.4 仅 medium 有 -fast，low 无 -fast
	g54 := FindDisplayModel(list, "gpt-5.4")
	if g54 == nil {
		t.Fatalf("missing gpt-5.4 group")
	}
	if OptionSupportsFast(list, g54, "low") {
		t.Fatalf("gpt-5.4 low should not support fast")
	}
	if !OptionSupportsFast(list, g54, "medium") {
		t.Fatalf("gpt-5.4 medium should support fast")
	}
	fastOn := true
	if m := ResolveLaunchModel("cursor", list, "gpt-5.4", "low", &fastOn); m.Name != "gpt-5.4-low" {
		t.Fatalf("gpt-5.4 low without fast variant must fall back to non-fast real ID, got %+v", m)
	}
	if m := ResolveLaunchModel("cursor", list, "gpt-5.4", "medium", &fastOn); m.Name != "gpt-5.4-medium-fast" {
		t.Fatalf("gpt-5.4 medium fast got %+v", m)
	}

	// 3. 倒装 -<effort>-thinking 聚到同一组且正确反查
	c46 := FindDisplayModel(list, "claude-4.6-opus-thinking")
	if c46 == nil || !slices.Equal(c46.Efforts, []string{"high", "max"}) {
		t.Fatalf("unexpected inverted thinking group: %+v", c46)
	}
	if m := ResolveLaunchModel("cursor", list, "claude-4.6-opus-thinking", "max", nil); m.Name != "claude-4.6-opus-max-thinking" {
		t.Fatalf("inverted thinking resolve got %+v", m)
	}

	// 4. -extra-high 归一为 xhigh 并反查回原始 -extra-high ID
	if m := ResolveLaunchModel("cursor", list, "gpt-5.3-codex", "xhigh", nil); m.Name != "gpt-5.3-codex-extra-high" {
		t.Fatalf("extra-high resolve got %+v", m)
	}

	// 5. 平铺 ID 反解回展示组与档位/快速态
	gid, ef, f := MatchModelSelection(list, Model{Name: "grok-4.7-high-fast"})
	if gid != "grok-4.7" || ef != "high" || f == nil || !*f {
		t.Fatalf("MatchModelSelection got (%q, %q, %v)", gid, ef, f)
	}
	// 6. 旧版平铺 ID 与未知自定义 ID 直传 ResolveLaunchModel 必须原样保留
	for _, rawID := range []string{"gpt-5.4-low", "gpt-5.4-medium-fast", "custom-model-v9"} {
		if got := ResolveLaunchModel("cursor", list, rawID, "", nil); got.Name != rawID {
			t.Fatalf("raw variant %q should be preserved, got %+v", rawID, got)
		}
	}
	// 裸 ID 同时是组 ID（gpt-5.3-codex）时，无覆写返回裸 ID，带覆写解析对应变体
	if got := ResolveLaunchModel("cursor", list, "gpt-5.3-codex", "", nil); got.Name != "gpt-5.3-codex" {
		t.Fatalf("bare group ID got %+v", got)
	}
	if got := ResolveLaunchModel("cursor", list, "gpt-5.3-codex", "high", &fastOn); got.Name != "gpt-5.3-codex-high-fast" {
		t.Fatalf("bare group ID with override got %+v", got)
	}
	// 7. Cursor 模型留空但传档位/快速覆写时，应按 DefaultModel 组解析真实变体 ID（与手机端对称）；不存在的档位自动回退组默认档位
	listWithDef := list
	listWithDef.DefaultModel = "grok-4.7"
	if got := ResolveLaunchModel("cursor", listWithDef, "", "high", &fastOn); got.Name != "grok-4.7-high-fast" {
		t.Fatalf("cursor default group with high+fast override got %+v", got)
	}
	listWithDef.DefaultModel = "gpt-5.4"
	if got := ResolveLaunchModel("cursor", listWithDef, "", "high", &fastOn); got.Name != "gpt-5.4-medium-fast" {
		t.Fatalf("cursor default group with stale effort should fall back to default effort fast variant, got %+v", got)
	}
	if got := ResolveLaunchModel("cursor", listWithDef, "", "", nil); !got.IsZero() {
		t.Fatalf("cursor default without overrides should stay zero, got %+v", got)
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
