// Package aibrands 内置精简的 16 枚 P0 高频 AI 厂商标（源自 @lobehub/icons-static-svg v1.107.0，MIT），
// 提供统一的品牌目录、SVG 字节读取与按模型 ID/提供商自动匹配能力，与手机端 mobile/lib/ui/aibrands.dart 保持一致。
package aibrands

import (
	"embed"
	"strings"
)

//go:embed assets/*.svg
var assetsFS embed.FS

// Brand 描述一枚内置 AI 厂商标及其单色/彩色变体可用性。
type Brand struct {
	Slug     string
	Name     string
	HasColor bool
}

var catalog = []Brand{
	{Slug: "claude", Name: "Claude", HasColor: true},
	{Slug: "openai", Name: "OpenAI", HasColor: false},
	{Slug: "codex", Name: "Codex", HasColor: true},
	{Slug: "grok", Name: "Grok", HasColor: false},
	{Slug: "antigravity", Name: "Antigravity", HasColor: false},
	{Slug: "gemini", Name: "Gemini", HasColor: true},
	{Slug: "opencode", Name: "OpenCode", HasColor: false},
	{Slug: "anthropic", Name: "Anthropic", HasColor: false},
	{Slug: "google", Name: "Google", HasColor: true},
	{Slug: "deepseek", Name: "DeepSeek", HasColor: true},
	{Slug: "qwen", Name: "Qwen", HasColor: true},
	{Slug: "kimi", Name: "Kimi", HasColor: true},
	{Slug: "doubao", Name: "Doubao", HasColor: true},
	{Slug: "openrouter", Name: "OpenRouter", HasColor: true},
	{Slug: "ollama", Name: "Ollama", HasColor: false},
	{Slug: "mcp", Name: "MCP", HasColor: false},
}

var bySlug map[string]Brand

func init() {
	bySlug = make(map[string]Brand, len(catalog))
	for _, b := range catalog {
		bySlug[b.Slug] = b
	}
}

// All 返回全部 16 枚内置 AI 厂商标（副本切片，避免调用方修改内部表）。
func All() []Brand {
	out := make([]Brand, len(catalog))
	copy(out, catalog)
	return out
}

// Lookup 按 slug 查找品牌条目。
func Lookup(slug string) (Brand, bool) {
	b, ok := bySlug[strings.ToLower(strings.TrimSpace(slug))]
	return b, ok
}

// SVGBytes 读取指定品牌的 SVG 源码；color 为 true 且该品牌无彩色变体时自动回退到单色版。
func SVGBytes(slug string, color bool) ([]byte, bool) {
	b, ok := Lookup(slug)
	if !ok {
		return nil, false
	}
	name := b.Slug + ".svg"
	if color && b.HasColor {
		name = b.Slug + "-color.svg"
	}
	raw, err := assetsFS.ReadFile("assets/" + name)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// MatchModel 根据 agent 名称、模型 ID（可含 provider/model 前缀）与展示名推断对应的 AI 厂商标。
// 优先匹配模型自身的品牌家族（例如 openrouter/qwen/qwen3-coder 命中 qwen），其次按 provider 前缀匹配，
// 无法明确归类时返回 false，避免对未知自定义模型误贴标。
// 匹配规则与手机端 mobile/lib/ui/aibrands.dart 的 AiBrands.matchModel 保持一致。
func MatchModel(agentName, modelID, modelLabel string) (Brand, bool) {
	id := strings.ToLower(strings.TrimSpace(modelID))
	label := strings.ToLower(strings.TrimSpace(modelLabel))
	if id == "" && label == "" {
		return Brand{}, false
	}

	provider, rest, hasSlash := strings.Cut(id, "/")
	modelPart := id
	if hasSlash && rest != "" {
		modelPart = rest
	}

	// 1. 先按模型主体（不含顶层 provider）识别具体模型家族
	if slug := matchModelTokens(splitTokens(modelPart + " " + label)); slug != "" {
		return Lookup(slug)
	}

	// 2. 再按顶层 provider 前缀识别托管平台或网关
	if hasSlash {
		if slug := matchProvider(provider); slug != "" {
			return Lookup(slug)
		}
	}

	// 3. Claude 家族常见短别名（如 opus / sonnet / haiku）在无显式前缀时归到 claude
	if normAgent := strings.ToLower(strings.TrimSpace(agentName)); normAgent == "claude" {
		if hasClaudeTierToken(splitTokens(modelPart + " " + label)) {
			return Lookup("claude")
		}
	}

	return Brand{}, false
}

func splitTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
}

func matchModelTokens(tokens []string) string {
	// Codex 专属词优先于通用 gpt/openai，使 gpt-5.3-codex 拿到专属 Codex 终端花瓣标。
	for _, tk := range tokens {
		if tk == "codex" || strings.HasPrefix(tk, "codex") {
			return "codex"
		}
	}
	for _, tk := range tokens {
		switch {
		case tk == "claude" || strings.HasPrefix(tk, "claude"):
			return "claude"
		case tk == "gemini" || strings.HasPrefix(tk, "gemini"):
			return "gemini"
		case tk == "gpt" || isPrefixedVersion(tk, "gpt") || tk == "chatgpt" || tk == "openai" || tk == "o1" || tk == "o3" || tk == "o4":
			return "openai"
		case tk == "grok" || isPrefixedVersion(tk, "grok") || tk == "xai":
			return "grok"
		case tk == "deepseek" || strings.HasPrefix(tk, "deepseek"):
			return "deepseek"
		case tk == "qwen" || strings.HasPrefix(tk, "qwen") || tk == "qwq" || tk == "tongyi":
			return "qwen"
		case tk == "kimi" || isPrefixedVersion(tk, "kimi") || tk == "moonshot":
			return "kimi"
		case tk == "doubao" || strings.HasPrefix(tk, "doubao") || tk == "bytedance":
			return "doubao"
		case tk == "antigravity":
			return "antigravity"
		}
	}
	return ""
}

func isPrefixedVersion(tk, prefix string) bool {
	return strings.HasPrefix(tk, prefix) && len(tk) > len(prefix) && tk[len(prefix)] >= '0' && tk[len(prefix)] <= '9'
}

func matchProvider(provider string) string {
	switch provider {
	case "anthropic":
		return "anthropic"
	case "claude":
		return "claude"
	case "openai":
		return "openai"
	case "codex":
		return "codex"
	case "google", "google-ai-plan", "google-vertex", "vertex":
		return "google"
	case "gemini":
		return "gemini"
	case "xai", "grok":
		return "grok"
	case "deepseek":
		return "deepseek"
	case "qwen", "dashscope", "bailian", "alibaba", "alibabacloud":
		return "qwen"
	case "kimi", "moonshot", "moonshotai":
		return "kimi"
	case "doubao", "volcengine", "ark":
		return "doubao"
	case "openrouter":
		return "openrouter"
	case "ollama":
		return "ollama"
	case "opencode":
		return "opencode"
	case "antigravity":
		return "antigravity"
	}
	if base, _, ok := strings.Cut(provider, "-"); ok && base != "" {
		switch base {
		case "google":
			return "google"
		case "anthropic":
			return "anthropic"
		case "openai":
			return "openai"
		case "deepseek":
			return "deepseek"
		case "qwen":
			return "qwen"
		case "moonshot", "kimi":
			return "kimi"
		case "doubao":
			return "doubao"
		case "openrouter":
			return "openrouter"
		case "ollama":
			return "ollama"
		}
	}
	return ""
}

func hasClaudeTierToken(tokens []string) bool {
	for _, tk := range tokens {
		switch tk {
		case "opus", "sonnet", "haiku":
			return true
		}
	}
	return false
}
