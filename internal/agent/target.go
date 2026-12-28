package agent

import (
	"fmt"
	"slices"
	"strings"
)

// TargetSpec 表示一次多模型批量派单中的单个目标：agent 名及可选的模型、思考深度与快速模式覆盖。
type TargetSpec struct {
	Agent string `json:"agent"`
	Model
}

// knownTargetEfforts 是各家 agent 常见的思考深度档位名，用于区分 OpenCode 的 provider/model 与末尾 /effort。
var knownTargetEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

// ParseTargets 解析逗号分隔的目标列表（方括号内的逗号不切分，兼容 Grok 的 [context=256k,fast=true]）。
func ParseTargets(raw string) ([]TargetSpec, error) {
	parts, err := splitTargetList(raw)
	if err != nil {
		return nil, err
	}
	out := make([]TargetSpec, 0, len(parts))
	for _, part := range parts {
		spec, err := ParseTarget(part)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

// ParseTarget 解析单个目标规格，格式：agent[:model][/effort][+fast|-fast]（如 agy:carbon/high、codex:gpt-5.5/high+fast、opencode:openai/gpt-5/high）。
func ParseTarget(raw string) (TargetSpec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return TargetSpec{}, fmt.Errorf("empty agent target")
	}
	var fast *bool
	if !strings.HasSuffix(s, "]") {
		switch {
		case strings.HasSuffix(s, "+fast"):
			v := true
			fast = &v
			s = strings.TrimSpace(strings.TrimSuffix(s, "+fast"))
		case strings.HasSuffix(s, "-fast"):
			v := false
			fast = &v
			s = strings.TrimSpace(strings.TrimSuffix(s, "-fast"))
		}
	}
	var agentPart, modelPart, effort string
	if before, after, hasColon := strings.Cut(s, ":"); hasColon {
		agentPart = strings.TrimSpace(before)
		rest := strings.TrimSpace(after)
		if rest == "" || strings.HasPrefix(rest, "/") {
			return TargetSpec{}, fmt.Errorf("missing model name in target %q", raw)
		}
		name := NormalizeName(agentPart)
		modelPart, effort = splitTrailingEffort(rest, name == "opencode")
		if strings.TrimSpace(modelPart) == "" {
			return TargetSpec{}, fmt.Errorf("missing model name in target %q", raw)
		}
	} else {
		left, ef := splitTrailingEffort(s, false)
		agentPart = strings.TrimSpace(left)
		effort = ef
	}
	name := NormalizeName(agentPart)
	if !slices.Contains(Known, name) {
		return TargetSpec{}, fmt.Errorf("unknown agent %q in target %q (known: %s)", agentPart, raw, strings.Join(Known, ", "))
	}
	return TargetSpec{
		Agent: name,
		Model: Model{
			Name:   strings.TrimSpace(modelPart),
			Effort: effort,
			Fast:   fast,
		},
	}, nil
}

// splitTrailingEffort 仅在最后一段 /<effort> 命中已知思考档位时拆出 effort。
// opencodeOnlySlash=true 时（OpenCode provider/model），仅在前段仍含 "/" 时才拆分末尾档位，避免把 mistral/medium 误拆成无 provider 的非法模型。
func splitTrailingEffort(s string, opencodeRequireSlash bool) (base, effort string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	idx := strings.LastIndex(s, "/")
	if idx <= 0 || idx == len(s)-1 {
		return s, ""
	}
	// 末尾 / 在方括号内时不拆分
	if strings.LastIndex(s, "[") > idx || strings.Index(s[idx:], "]") >= 0 {
		return s, ""
	}
	if opencodeRequireSlash && !strings.Contains(s[:idx], "/") {
		return s, ""
	}
	cand := strings.ToLower(strings.TrimSpace(s[idx+1:]))
	if slices.Contains(knownTargetEfforts, cand) {
		return strings.TrimSpace(s[:idx]), cand
	}
	return s, ""
}

func splitTargetList(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("agents list required")
	}
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			if depth == 0 {
				return nil, fmt.Errorf("unmatched ']' in agents list %q", raw)
			}
			depth--
		case ',':
			if depth == 0 {
				seg := strings.TrimSpace(s[start:i])
				if seg == "" {
					return nil, fmt.Errorf("empty entry in agents list %q", raw)
				}
				out = append(out, seg)
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("unclosed '[' in agents list %q", raw)
	}
	last := strings.TrimSpace(s[start:])
	if last == "" {
		return nil, fmt.Errorf("empty entry in agents list %q", raw)
	}
	out = append(out, last)
	return out, nil
}
