package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"posse/internal/agent"
)

type execModelSnap struct {
	model  string
	effort string
	frozen bool
}

// liveReportedModel 仅在终端前台进程与当前会话 ID 均与最近一次 statusline 上报一致时返回实时模型与档位，防止跨进程/跨会话串味。
func (d *Daemon) liveReportedModel(agentName, workerTermID string) (model, effort string) {
	if workerTermID == "" || !strings.EqualFold(strings.TrimSpace(agentName), "antigravity") {
		return "", ""
	}
	s := d.liveSession(workerTermID)
	if s == nil || !s.Running() {
		return "", ""
	}
	pg := s.Foreground()
	curSID := strings.TrimSpace(s.Agent().SessionID)
	s.agyReportMu.Lock()
	if s.agyReportPG > 0 && s.agyReportPG == pg && (curSID == "" || s.agyReportSID == curSID) {
		model = strings.TrimSpace(s.agyReportModel)
		effort = strings.TrimSpace(s.agyReportEffort)
	}
	s.agyReportMu.Unlock()
	return model, effort
}

func (d *Daemon) recordExecModel(execID, model, effort string) {
	if execID == "" || model == "" {
		return
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.execModels == nil {
		d.lark.execModels = map[string]execModelSnap{}
	}
	if cur, ok := d.lark.execModels[execID]; ok && cur.frozen {
		return
	}
	if len(d.lark.execModels) >= 200 {
		for k := range d.lark.execModels {
			delete(d.lark.execModels, k)
			if len(d.lark.execModels) < 150 {
				break
			}
		}
	}
	d.lark.execModels[execID] = execModelSnap{model: model, effort: effort}
}

func (d *Daemon) frozenExecModel(execID string) (model, effort string, ok bool) {
	if execID == "" {
		return "", "", false
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	v, ok := d.lark.execModels[execID]
	return v.model, v.effort, ok && v.model != ""
}

func (d *Daemon) freezeExecModel(execID, agentName, workerTermID string) {
	if execID == "" {
		return
	}
	d.lark.mu.Lock()
	if cur, ok := d.lark.execModels[execID]; ok && cur.frozen {
		d.lark.mu.Unlock()
		return
	}
	d.lark.mu.Unlock()

	m, e := d.liveReportedModel(agentName, workerTermID)

	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.execModels == nil {
		d.lark.execModels = map[string]execModelSnap{}
	}
	if cur, ok := d.lark.execModels[execID]; ok && cur.frozen {
		return
	}
	if m != "" {
		d.lark.execModels[execID] = execModelSnap{model: m, effort: e, frozen: true}
		return
	}
	if cur, ok := d.lark.execModels[execID]; ok && cur.model != "" {
		cur.frozen = true
		d.lark.execModels[execID] = cur
	}
}

func (d *Daemon) configuredModelForTerminal(termID string) (model, effort string) {
	if termID == "" {
		return "", ""
	}
	execFound := false
	if xs, err := d.store.ActiveExecutions(); err == nil {
		for _, x := range xs {
			if x.Worker == termID {
				execFound = true
				model, effort = x.Model, x.Effort
				if model == "" && effort == "" {
					if m, merr := d.store.Member(x.Member); merr == nil && (m.Agent == "" || m.Agent == x.Agent) {
						model = m.Model
						effort = m.Effort
					}
				}
				break
			}
		}
	}
	if !execFound {
		if b, ok := (larkHost{d: d}).BindingByTerminal(termID); ok {
			memberAgent := b.Agent
			memberFound := false
			if m, err := d.store.Member(b.MemberID); err == nil {
				memberFound = true
				if m.Agent != "" {
					memberAgent = m.Agent
				}
				if model == "" && effort == "" {
					model = m.Model
					effort = m.Effort
				}
			}
			if !memberFound && model == "" && effort == "" {
				if gw := d.larkGateway(); gw != nil {
					for _, bot := range gw.Config().Bots {
						if bot.ID == b.BotID {
							effBot, _ := bot.EffectiveForChat(b.ChatID)
							if memberAgent == "" || effBot.Agent == memberAgent {
								model = effBot.Model
								effort = effBot.Effort
							}
							break
						}
					}
				}
			}
		}
	}
	return model, effort
}

// resolveLarkModel 按「本轮实时/冻结上报 > 显式配置 > 本机默认配置」的顺序解析飞书卡片显示的模型与思考档位。
// 一旦拿到实时或冻结上报的模型名，直接以该上报的 (model, effort) 为准（即使 effort 为空也不跨模型拼接旧启动档位）。
func (d *Daemon) resolveLarkModel(execID, agentName, cfgModel, cfgEffort, workerTermID string, active bool) (model, effort string) {
	if active {
		if m, e := d.liveReportedModel(agentName, workerTermID); m != "" {
			d.recordExecModel(execID, m, e)
			return m, e
		}
	} else if m, e, ok := d.frozenExecModel(execID); ok && m != "" {
		return m, e
	}
	model = strings.TrimSpace(cfgModel)
	effort = strings.TrimSpace(cfgEffort)
	if model == "" || effort == "" {
		defModel, defEffort := readDefaultAgentModel(d.agentDataHome(), agentName, model)
		if model == "" {
			model = defModel
		}
		if effort == "" && defEffort != "" {
			effort = defEffort
		}
	}
	return model, effort
}

// readDefaultAgentModel 读取各 agent 本机默认配置中的模型与思考档位，仅作未显式指定且尚未收到实时上报时的兜底。
func readDefaultAgentModel(homeDir, agentName, explicitModel string) (model, effort string) {
	if homeDir == "" {
		return "", ""
	}
	explicitModel = strings.TrimSpace(explicitModel)
	switch strings.ToLower(strings.TrimSpace(agentName)) {
	case "antigravity":
		raw, err := os.ReadFile(filepath.Join(homeDir, ".gemini", "antigravity-cli", "settings.json"))
		if err != nil {
			return "", ""
		}
		var cfg struct {
			Model  string `json:"model"`
			Effort string `json:"effort"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			return "", ""
		}
		defModel := strings.TrimSpace(cfg.Model)
		defEffort := strings.TrimSpace(cfg.Effort)
		if explicitModel != "" && defModel != "" && !strings.EqualFold(explicitModel, defModel) {
			return defModel, ""
		}
		return defModel, defEffort
	case "codex":
		codexDir := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexDir == "" {
			codexDir = filepath.Join(homeDir, ".codex")
		}
		var cfg struct {
			Model                string `toml:"model"`
			ModelReasoningEffort string `toml:"model_reasoning_effort"`
		}
		if _, err := toml.DecodeFile(filepath.Join(codexDir, "config.toml"), &cfg); err != nil {
			return "", ""
		}
		model = strings.TrimSpace(cfg.Model)
		effort = strings.TrimSpace(cfg.ModelReasoningEffort)
		if explicitModel != "" && model != "" && !strings.EqualFold(explicitModel, model) {
			return model, ""
		}
		return model, effort
	case "claude":
		claudeDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if claudeDir == "" {
			claudeDir = filepath.Join(homeDir, ".claude")
		}
		raw, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
		if err != nil {
			return "", ""
		}
		var cfg struct {
			Model         string `json:"model"`
			EffortLevel   string `json:"effortLevel"`
			ModelSettings map[string]struct {
				EffortLevel string `json:"effortLevel"`
			} `json:"modelSettings"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			return "", ""
		}
		model = strings.TrimSpace(cfg.Model)
		target := explicitModel
		if target == "" {
			target = model
		}
		if target != "" {
			if ms, ok := cfg.ModelSettings[target]; ok && strings.TrimSpace(ms.EffortLevel) != "" {
				effort = strings.TrimSpace(ms.EffortLevel)
			}
		}
		if effort == "" && (explicitModel == "" || model == "" || strings.EqualFold(explicitModel, model)) {
			effort = strings.TrimSpace(cfg.EffortLevel)
		}
		return model, effort
	case "opencode":
		defModel, defEffort := agent.ReadOpenCodeDefaultModel(agent.OpenCodeConfigDir(homeDir))
		if explicitModel != "" && defModel != "" && !strings.EqualFold(explicitModel, defModel) {
			return defModel, ""
		}
		return defModel, defEffort
	default:
		return "", ""
	}
}
