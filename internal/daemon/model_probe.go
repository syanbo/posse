package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"posse/internal/agent"
	"posse/internal/history"
)

type execModelSnap struct {
	model     string
	effort    string
	ctxPct    int
	hasCtxPct bool
	frozen    bool
	seq       uint64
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

// liveSessionContextPct 采样 worker 终端当前会话的上下文占用百分比（0-100）。
// alive 表示 worker 终端当前仍存活，便于调用方区分「会话明确无有效读数（如刚压缩）」与「终端已先退出」。
// 优先采用官方上报读数（明确未知/刚压缩时不回退旧记录），其次从会话文件解析，
// Antigravity 在 Stop hook 早于 statusLine 落盘的短暂窗口内回退到同进程同会话内存缓存。
func (d *Daemon) liveSessionContextPct(agentName, workerTermID string) (pct int, ok bool, alive bool) {
	if workerTermID == "" {
		return 0, false, false
	}
	s := d.liveSession(workerTermID)
	if s == nil || !s.Running() {
		return 0, false, false
	}
	ag := agent.NormalizeName(s.agentName())
	if ag == "" {
		ag = agent.NormalizeName(agentName)
	}
	a := s.Agent()
	sid := strings.TrimSpace(a.SessionID)
	path := history.TranscriptPath(ag, sid, a.TranscriptPath)
	if sid != "" {
		if ctx, rok := history.ReadReportedContext(d.cfg.Home, ag, sid, path); rok {
			if ctx.ReportedPercent != nil || ctx.Window > 0 {
				return ctx.Percent(), true, true
			}
			return 0, false, true
		}
	}
	if path != "" {
		s.mu.Lock()
		model := s.model
		s.mu.Unlock()
		if ctx, cok := history.ReadContext(ag, path, model); cok && (ctx.ReportedPercent != nil || ctx.Window > 0) {
			return ctx.Percent(), true, true
		}
	}
	if ag == "antigravity" {
		pg := s.Foreground()
		s.agyReportMu.Lock()
		cachedPct, cachedOK := s.agyReportCtxPct, s.agyReportPG > 0 && s.agyReportPG == pg && (sid == "" || s.agyReportSID == sid) && s.agyReportHasCtxPct
		s.agyReportMu.Unlock()
		if cachedOK {
			return cachedPct, true, true
		}
	}
	return 0, false, true
}

// pruneExecModelsLocked 仅在新增 key 且达到上限时触发：优先按最老 seq 淘汰已冻结项，保护在途与刚冻结待发卡记录。
func (d *Daemon) pruneExecModelsLocked() {
	const maxEntries = 200
	const targetEntries = 150
	if len(d.lark.execModels) < maxEntries {
		return
	}
	type entry struct {
		id     string
		seq    uint64
		frozen bool
	}
	items := make([]entry, 0, len(d.lark.execModels))
	for k, v := range d.lark.execModels {
		items = append(items, entry{id: k, seq: v.seq, frozen: v.frozen})
	}
	slices.SortFunc(items, func(a, b entry) int {
		if a.frozen != b.frozen {
			if a.frozen {
				return -1
			}
			return 1
		}
		if a.seq < b.seq {
			return -1
		}
		if a.seq > b.seq {
			return 1
		}
		return 0
	})
	for _, it := range items {
		if len(d.lark.execModels) < targetEntries {
			break
		}
		delete(d.lark.execModels, it.id)
	}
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
	cur, exists := d.lark.execModels[execID]
	if cur.frozen {
		return
	}
	if !exists {
		d.pruneExecModelsLocked()
	}
	d.lark.execModelSeq++
	cur.model = model
	cur.effort = effort
	cur.seq = d.lark.execModelSeq
	d.lark.execModels[execID] = cur
}

func (d *Daemon) recordExecContextPct(execID string, pct int) {
	if execID == "" {
		return
	}
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.execModels == nil {
		d.lark.execModels = map[string]execModelSnap{}
	}
	cur, exists := d.lark.execModels[execID]
	if cur.frozen {
		return
	}
	if !exists {
		d.pruneExecModelsLocked()
	}
	d.lark.execModelSeq++
	cur.ctxPct = pct
	cur.hasCtxPct = true
	cur.seq = d.lark.execModelSeq
	d.lark.execModels[execID] = cur
}

func (d *Daemon) clearExecContextPct(execID string) {
	if execID == "" {
		return
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	cur, exists := d.lark.execModels[execID]
	if !exists || cur.frozen || !cur.hasCtxPct {
		return
	}
	d.lark.execModelSeq++
	cur.ctxPct = 0
	cur.hasCtxPct = false
	cur.seq = d.lark.execModelSeq
	d.lark.execModels[execID] = cur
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

func (d *Daemon) frozenExecContextPct(execID string) (int, bool) {
	if execID == "" {
		return 0, false
	}
	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	v, ok := d.lark.execModels[execID]
	return v.ctxPct, ok && v.hasCtxPct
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
	ctxPct, hasCtx, alive := d.liveSessionContextPct(agentName, workerTermID)

	d.lark.mu.Lock()
	defer d.lark.mu.Unlock()
	if d.lark.execModels == nil {
		d.lark.execModels = map[string]execModelSnap{}
	}
	cur, exists := d.lark.execModels[execID]
	if exists && cur.frozen {
		return
	}
	if !exists {
		d.pruneExecModelsLocked()
	}
	if m != "" {
		cur.model = m
		cur.effort = e
	}
	if hasCtx {
		cur.ctxPct = ctxPct
		cur.hasCtxPct = true
	} else if alive {
		// 终端仍存活但当前明确无有效上下文读数（如刚压缩）：必须清除活跃期残留旧值，避免结果卡回退压缩前百分比。
		cur.ctxPct = 0
		cur.hasCtxPct = false
	}
	// 首次冻结即封口（包含终态未知这一事实），防止 discKick 复用 worker 后二次调用串入下一轮数据。
	d.lark.execModelSeq++
	cur.frozen = true
	cur.seq = d.lark.execModelSeq
	d.lark.execModels[execID] = cur
}

func (d *Daemon) resolveLarkContextPct(execID, agentName, workerTermID string, active bool) *int {
	if active {
		pct, ok, alive := d.liveSessionContextPct(agentName, workerTermID)
		if ok {
			d.recordExecContextPct(execID, pct)
			return &pct
		}
		if alive {
			d.clearExecContextPct(execID)
			return nil
		}
		if cached, cok := d.frozenExecContextPct(execID); cok {
			return &cached
		}
		return nil
	}
	if pct, ok := d.frozenExecContextPct(execID); ok {
		return &pct
	}
	return nil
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
