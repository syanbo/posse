package agent

import "strings"

// ModelSwitchSpec 描述某家 agent 在活跃对话中原地切换模型、思考深度与压缩上下文的能力。
type ModelSwitchSpec struct {
	Agent           string
	SupportsModel   bool
	SupportsEffort  bool
	SupportsCompact bool
	// CombinedEffort 为 true 表示 Codex 这类必须把模型与思考深度合并在同一条 /model 命令中发送的引擎。
	CombinedEffort bool
	// TerminalOnly 为 true 表示该引擎没有无交互参数形式的切换命令（如 OpenCode 的 /models 需在终端内选择）。
	TerminalOnly   bool
	DefaultEfforts []string
	ModelCommand   func(model, effort string) string
	EffortCommand  func(model, effort string) string
}

// SwitchSpecFor 返回某家 agent 的会话内模型/思考深度切换与压缩能力说明。
func SwitchSpecFor(agentName string) (ModelSwitchSpec, bool) {
	name := NormalizeName(agentName)
	switch name {
	case "claude":
		return ModelSwitchSpec{
			Agent:           "claude",
			SupportsModel:   true,
			SupportsEffort:  true,
			SupportsCompact: true,
			DefaultEfforts:  []string{"low", "medium", "high", "xhigh", "max", "auto"},
			ModelCommand: func(model, _ string) string {
				model = strings.TrimSpace(model)
				if model == "" {
					return ""
				}
				return "/model " + model
			},
			EffortCommand: func(_, effort string) string {
				effort = strings.ToLower(strings.TrimSpace(effort))
				if effort == "" {
					return ""
				}
				return "/effort " + effort
			},
		}, true
	case "codex":
		return ModelSwitchSpec{
			Agent:           "codex",
			SupportsModel:   true,
			SupportsEffort:  true,
			SupportsCompact: true,
			CombinedEffort:  true,
			DefaultEfforts:  []string{"low", "medium", "high", "xhigh"},
			ModelCommand:    codexSwitchCommand,
			EffortCommand:   codexSwitchCommand,
		}, true
	case "antigravity":
		return ModelSwitchSpec{
			Agent:           "antigravity",
			SupportsModel:   true,
			SupportsEffort:  true,
			SupportsCompact: true,
			DefaultEfforts:  DefaultEfforts("antigravity"),
			ModelCommand: func(model, _ string) string {
				model = strings.TrimSpace(model)
				if model == "" {
					return ""
				}
				return "/model " + model
			},
			EffortCommand: func(_, effort string) string {
				effort = strings.ToLower(strings.TrimSpace(effort))
				if effort == "" {
					return ""
				}
				return "/effort " + effort
			},
		}, true
	case "grok":
		return ModelSwitchSpec{
			Agent:           "grok",
			SupportsModel:   true,
			SupportsEffort:  true,
			SupportsCompact: true,
			DefaultEfforts:  DefaultEfforts("grok"),
			ModelCommand: func(model, _ string) string {
				model = strings.TrimSpace(model)
				if model == "" {
					return ""
				}
				return "/model " + model
			},
			EffortCommand: func(_, effort string) string {
				effort = strings.ToLower(strings.TrimSpace(effort))
				if effort == "" {
					return ""
				}
				return "/effort " + effort
			},
		}, true
	case "opencode":
		return ModelSwitchSpec{
			Agent:           "opencode",
			SupportsCompact: true,
			TerminalOnly:    true,
		}, true
	default:
		return ModelSwitchSpec{}, false
	}
}

// codexSwitchCommand 生成 Codex 无交互切换命令：带模型时拼 `/model <slug> [--reasoning=<level>]`，
// 仅改思考深度而未知当前模型时返回空串，避免把不完整命令发到终端。
func codexSwitchCommand(model, effort string) string {
	model = strings.TrimSpace(model)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if model == "" {
		return ""
	}
	if effort == "" {
		return "/model " + model
	}
	return "/model " + model + " --reasoning=" + effort
}
