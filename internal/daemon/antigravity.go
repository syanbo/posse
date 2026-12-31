package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/procmem"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/usage"
)

const antigravityReportFresh = 5 * time.Second

// antigravityStatuslineClearQuiet 是 statusLine 报后台任务清零后用于避开 Stop 前夕在途子进程的防抖窗口。测试里可改短。
var antigravityStatuslineClearQuiet = 300 * time.Millisecond

// antigravityStopDelivery 记录 Antigravity Stop hook 返回 decision:"continue" 后的待确认任务提醒。
// 在确认 agy 确实接住续跑前，若 RPC 回应丢失或 agy 未续跑而停下，按此记录回退 nudged_at 并交由普通 deliver 补发。
type antigravityStopDelivery struct {
	IDs       []string  `json:"ids,omitempty"`
	SessionID string    `json:"sessionId,omitempty"`
	At        time.Time `json:"at,omitempty"`
	BGWait    bool      `json:"bgWait,omitempty"`
	gen       uint64
	token     uint64
}

func (s *session) resetAntigravityTransientLocked() {
	s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
	s.agyBackgroundBusy, s.agyBusyAt = false, time.Time{}
	s.agyPlanFromWorking = false
	s.agyPlanCleared = false
	s.agyDelivery = antigravityStopDelivery{}
	s.agyPreInvocationSeen = false
	s.agyTurnAt = time.Time{}
	s.agyStatuslineSeen, s.agyStatuslinePG, s.agyStatuslineSID, s.agyStatuslineAt = false, 0, "", time.Time{}
	s.agyStatuslineClearToken++
	s.agyTaskCount, s.agyRunningSubagents = 0, 0
	s.agySubagents = nil
}

type antigravitySubagentInfo struct {
	ID     string
	Role   string
	Status string
}

type antigravityStatus struct {
	Product string `json:"product"`
	Session string `json:"conversation_id"`
	Title   string `json:"conversation_title"`
	Model   *struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		Effort      string `json:"effort"`
	} `json:"model"`
	Context *struct {
		Window  int      `json:"context_window_size"`
		Percent *float64 `json:"used_percentage"`
		Current *struct {
			Input       int `json:"input_tokens"`
			CacheCreate int `json:"cache_creation_input_tokens"`
			CacheRead   int `json:"cache_read_input_tokens"`
		} `json:"current_usage"`
	} `json:"context_window"`
	PlanTier   string                                  `json:"plan_tier"`
	Email      string                                  `json:"email"`
	Quota      map[string]usage.AntigravityStatusQuota `json:"quota"`
	AgentState string                                  `json:"agent_state"`
	TaskCount  int                                     `json:"task_count"`
	Subagents  []struct {
		ID             string `json:"id"`
		ConversationID string `json:"conversation_id"`
		Role           string `json:"role"`
		Name           string `json:"name"`
		Status         string `json:"status"`
	} `json:"subagents"`
}

func (d *Daemon) antigravityStatusline(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string            `json:"terminal"`
		At       time.Time         `json:"at"`
		Payload  antigravityStatus `json:"payload"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Payload.Product != "antigravity" || time.Since(p.At) > antigravityReportFresh || time.Until(p.At) > time.Second {
		return nil, nil
	}
	callerInfo, cerr := d.resolveBotCaller(ctx, p.Terminal)
	if cerr != nil {
		return nil, cerr
	}
	if callerInfo.FromPeerPID && callerInfo.TerminalID != "" {
		p.Terminal = callerInfo.TerminalID
	}
	s := d.liveSession(p.Terminal)
	if s == nil || !s.Running() || d.foreground(s) != "antigravity" {
		return nil, nil
	}
	_, gen := d.foregroundGen(s)
	s.agyReportMu.Lock()
	if ctx.Err() != nil {
		s.agyReportMu.Unlock()
		return nil, nil
	}
	pg := s.Foreground()
	name, _ := agent.OfProcess(pg)
	if name != "antigravity" || pg == s.agyReportPG && !p.At.After(s.agyReportAt) {
		s.agyReportMu.Unlock()
		return nil, nil
	}
	id := history.AntigravityOpenSession(d.agentDataHome(), procmem.OpenFiles(pg))
	if id != p.Payload.Session {
		s.agyReportMu.Unlock()
		return nil, nil
	}
	// 外部触发轮次仅更新本终端自身模型、上下文与子代理状态，不写宿主机全局额度与切号缓存。
	if callerInfo.Trust != store.TrustExternal && d.usageAgentOn("antigravity") {
		email := strings.TrimSpace(p.Payload.Email)
		active := d.activeAntigravityAccount()
		// 本地凭据已指向另一账号时，忽略换号前旧 agy 终端上报的额度与档位，防止回写污染新账号。
		if active == "" || email == "" || strings.EqualFold(active, email) {
			account := cmp.Or(active, email)
			switched := account != "" && d.usage.store.SyncAntigravityAccount(account)
			if switched {
				go d.antigravityAsk(context.Background(), true)
			}
			// 刚检测到凭据切号但状态栏未携带 email 时，无法确认该终端属于新账号，跳过本次额度与档位覆盖。
			if !switched || email != "" {
				if len(p.Payload.Quota) > 0 {
					d.usage.store.UpdateAntigravityStatusQuota(p.Payload.Quota, p.At)
				}
				if plan := strings.TrimSpace(p.Payload.PlanTier); plan != "" {
					d.usage.store.UpdateAntigravityStatusPlan(plan, p.At)
				}
				if account != "" {
					d.usage.store.SyncAntigravityAccount(account)
				}
			}
		}
	}
	if id == "" {
		s.agyReportMu.Unlock()
		return nil, nil
	}
	title := strings.TrimSpace(p.Payload.Title)
	if pg != s.agyReportPG || id != s.agyReportSID {
		s.agyReportModel = ""
		s.agyReportEffort = ""
		s.agyReportCtxPct = 0
		s.agyReportHasCtxPct = false
		s.agyReportCtx = history.ContextBreakdown{}
	}
	s.agyReportPG, s.agyReportAt = pg, p.At
	if title != "" {
		s.agyReportSID, s.agyReportTitle = id, title
	} else if s.agyReportSID != id {
		s.agyReportSID, s.agyReportTitle = id, ""
	}
	var reportedModel, reportedEffort string
	if p.Payload.Model != nil {
		if name := strings.TrimSpace(p.Payload.Model.DisplayName); name != "" {
			s.agyReportModel = name
		} else if mid := strings.TrimSpace(p.Payload.Model.ID); mid != "" {
			s.agyReportModel = mid
		}
		// effort 仅多档位模型上报；切换到无档位模型时必须覆盖清空旧档位，防止串拼。
		s.agyReportEffort = strings.TrimSpace(p.Payload.Model.Effort)
		if mid := strings.TrimSpace(p.Payload.Model.ID); mid != "" {
			norm := agent.NormalizeResumeModel("antigravity", mid, p.Payload.Model.Effort, nil)
			reportedModel, reportedEffort = norm.Name, norm.Effort
		}
	}
	// agy 1.5.15 的上报路径指向桌面 App 目录，CLI 日志单独存放。
	path := history.AntigravityTranscriptPath(d.agentDataHome(), id)
	applyAntigravityIdentity(s, id, title, path)
	if reportedModel != "" && s.setReportedModel("antigravity", id, reportedModel, reportedEffort) {
		go d.saveResume(s, false)
	}
	if w := p.Payload.Context; w != nil {
		var value history.Context
		var bd history.ContextBreakdown
		if u := w.Current; u != nil {
			newIn := max(0, u.Input)
			cacheWrite := max(0, u.CacheCreate)
			cached := max(0, u.CacheRead)
			value.Used = newIn + cacheWrite + cached
			if w.Window > 0 && w.Percent != nil && *w.Percent >= 0 && *w.Percent <= 100 {
				value.Window, value.ReportedPercent = w.Window, w.Percent
			}
			bd = history.ContextBreakdown{
				Context:     value,
				CachedInput: cached,
				CacheWrite:  cacheWrite,
				NewInput:    newIn,
			}
		}
		s.agyReportCtx = bd
		if value.ReportedPercent != nil || value.Window > 0 {
			s.agyReportCtxPct = value.Percent()
			s.agyReportHasCtxPct = true
		} else {
			s.agyReportCtxPct = 0
			s.agyReportHasCtxPct = false
		}
		if err := history.ReportAntigravityContext(d.cfg.Home, id, path, value, p.At); err != nil {
			log.Printf("save Antigravity context: %v", err)
		}
	}
	s.agyReportMu.Unlock()

	runningSubagents := 0
	var subs []antigravitySubagentInfo
	if len(p.Payload.Subagents) > 0 {
		subs = make([]antigravitySubagentInfo, 0, len(p.Payload.Subagents))
		for _, sub := range p.Payload.Subagents {
			st := strings.ToLower(strings.TrimSpace(sub.Status))
			if st == "running" {
				runningSubagents++
			}
			subs = append(subs, antigravitySubagentInfo{
				ID:     cmp.Or(strings.TrimSpace(sub.ConversationID), strings.TrimSpace(sub.ID)),
				Role:   cmp.Or(strings.TrimSpace(sub.Role), strings.TrimSpace(sub.Name)),
				Status: st,
			})
		}
	}
	d.updateAntigravityStatuslineState(s, gen, pg, id, p.At, p.Payload.TaskCount, runningSubagents, subs)
	return nil, nil
}

// updateAntigravityStatuslineState 在释放 agyReportMu 后独立获取 s.mu 更新后台任务/子 agent 状态，
// 避免与 antigravityStopHook 等路径形成 agyReportMu <-> s.mu 锁序反转。
func (d *Daemon) updateAntigravityStatuslineState(s *session, gen uint64, pg int, sid string, at time.Time, taskCount, runningSubagents int, subs []antigravitySubagentInfo) {
	var prev, next host.AgentState
	var notifyAfter, changed bool
	var scheduleClear bool
	var clearDelay time.Duration
	var clearToken uint64
	var clearStateAt time.Time
	var clearedIdleAt time.Time
	var clearedBGWait bool

	s.mu.Lock()
	if s.agent != "antigravity" || s.agentGen != gen || !s.Running() {
		s.mu.Unlock()
		return
	}
	// 第二阶段重新核对当前会话与单调时间，防止切会话后旧 statusLine 覆盖新会话快照。
	cur := s.Agent()
	if cur.SessionID != "" && cur.SessionID != sid {
		s.mu.Unlock()
		return
	}
	if s.agyStatuslineSeen && at.Before(s.agyStatuslineAt) {
		s.mu.Unlock()
		return
	}
	if s.agyStatuslineSeen && s.agyStatuslinePG == pg && s.agyStatuslineSID == sid && !at.After(s.agyStatuslineAt) {
		s.mu.Unlock()
		return
	}
	s.agyStatuslineSeen = true
	s.agyStatuslinePG = pg
	s.agyStatuslineSID = sid
	s.agyStatuslineAt = at
	s.agyTaskCount = taskCount
	s.agyRunningSubagents = runningSubagents
	s.agySubagents = subs
	if taskCount > 0 || runningSubagents > 0 {
		s.agyStatuslineClearToken++
	}

	switch {
	case cur.Status == agent.StatusIdle && cur.BackgroundWait && runningSubagents > 0 && !at.Before(s.agyStoppedAt):
		// 晚到的运行中子 agent 快照：立即从后台等待拉回工作中并恢复保守标记。
		s.agyBackgroundBusy, s.agyBusyAt = true, time.Now()
		s.agyStoppedBG = false
		prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
			if cur.Status != agent.StatusIdle || !cur.BackgroundWait {
				return cur, false
			}
			st := cur
			st.Status, st.Event, st.At = agent.StatusWorking, "statusline", time.Now()
			st.SessionID = cmp.Or(cur.SessionID, sid)
			st.BackgroundWait = false
			return st, true
		})
		notifyAfter = changed
	case s.agyBackgroundBusy && s.agyPreInvocationSeen && runningSubagents == 0 && taskCount > 0 &&
		(cur.Status == agent.StatusWorking || (!s.agyPlanCleared && isAntigravityApprovePlanWaiting(cur))):
		// Stop(fullyIdle=false) 先于最新 statusLine 到达（如子 agent 刚结束但定时器仍在，期间可能已出现 Approve plan）：
		// 在此收敛到后台等待，并保留原 working 的完成未读语义。
		fromWorking := cur.Status == agent.StatusWorking || s.agyPlanFromWorking
		s.agyBackgroundBusy, s.agyBusyAt = false, time.Time{}
		s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Now(), s.agentGen, true, true
		prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
			if cur.Status != agent.StatusWorking && !isAntigravityApprovePlanWaiting(cur) {
				return cur, false
			}
			idle := cur
			idle.Status, idle.Event, idle.At = agent.StatusIdle, "Stop", time.Now()
			idle.SessionID = cmp.Or(cur.SessionID, sid)
			idle.Message, idle.ToolName, idle.ToolInput, idle.Prompt = "", "", "", ""
			idle.BackgroundWait = true
			return keepWorking(idle, cur), true
		})
		if changed {
			s.agyPlanFromWorking = false
			if fromWorking {
				prev.Status = agent.StatusWorking
			}
		}
		notifyAfter = changed
	case cur.Status == agent.StatusIdle && cur.BackgroundWait && taskCount == 0 && runningSubagents == 0:
		// 后台任务/定时器在空闲时被取消或静默结束：若超出防抖窗口则立即清除；
		// 若落在防抖窗口内则预约一次到期复查，避免上游不再发第二帧导致时钟常驻。
		settleAt := cur.At.Add(antigravityStatuslineClearQuiet)
		if at.After(settleAt) {
			s.agyStoppedBG = false
			s.agyStatuslineClearToken++
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusIdle || !cur.BackgroundWait {
					return cur, false
				}
				idle := cur
				idle.BackgroundWait = false
				idle.At = at
				return idle, true
			})
			if changed {
				clearedIdleAt = s.noteIdleLocked(at)
				clearedBGWait = true
			}
		} else {
			s.agyStatuslineClearToken++
			clearToken = s.agyStatuslineClearToken
			clearStateAt = cur.At
			clearDelay = max(time.Until(settleAt), 10*time.Millisecond)
			scheduleClear = true
		}
	}
	s.mu.Unlock()
	if notifyAfter {
		d.afterAgent(s, prev, next)
	}
	if clearedBGWait {
		time.AfterFunc(discIdleInterruptGrace, func() {
			d.checkDiscWorkerIdle(s, gen, clearedIdleAt)
		})
	}
	if scheduleClear {
		time.AfterFunc(clearDelay, func() {
			d.checkAntigravityBackgroundWaitClear(s, gen, clearToken, pg, sid, clearStateAt)
		})
	}
}

func (d *Daemon) checkAntigravityBackgroundWaitClear(s *session, gen, token uint64, pg int, sid string, stateAt time.Time) {
	if s == nil || d.stopping.Load() || d.handoff.active() || !s.Running() {
		return
	}
	var clearedIdleAt time.Time
	cleared := false
	s.mu.Lock()
	if s.agent == "antigravity" && s.agentGen == gen && s.agyStatuslineClearToken == token &&
		s.agyStatuslineSeen && s.agyStatuslinePG == pg && s.agyStatuslineSID == sid &&
		s.agyTaskCount == 0 && s.agyRunningSubagents == 0 {
		cur := s.Agent()
		if cur.Status == agent.StatusIdle && cur.BackgroundWait && cur.At.Equal(stateAt) {
			now := time.Now()
			s.agyStoppedBG = false
			_, _, changed := s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusIdle || !cur.BackgroundWait || !cur.At.Equal(stateAt) {
					return cur, false
				}
				idle := cur
				idle.BackgroundWait = false
				idle.At = now
				return idle, true
			})
			if changed {
				clearedIdleAt = s.noteIdleLocked(now)
				cleared = true
			}
		}
	}
	s.mu.Unlock()
	if cleared {
		time.AfterFunc(discIdleInterruptGrace, func() {
			d.checkDiscWorkerIdle(s, gen, clearedIdleAt)
		})
	}
}

// antigravityHook 处理交接、写入与 Stop（回合结束确认及未读任务提醒续跑），其余状态继续以 OSC 和前台进程为准。
func (d *Daemon) antigravityHook(ctx context.Context, s *session, p hookEventParams) hookEventResult {
	var payload struct {
		Session           string   `json:"conversationId"`
		Workspaces        []string `json:"workspacePaths"`
		TerminationReason string   `json:"terminationReason"`
		FullyIdle         *bool    `json:"fullyIdle"`
	}
	if json.Unmarshal(p.Payload, &payload) != nil || payload.Session == "" || !s.Running() {
		return hookEventResult{}
	}
	pg := s.Foreground()
	name, args := agent.OfProcess(pg)
	if name != "antigravity" || history.AntigravityOpenSession(d.agentDataHome(), procmem.OpenFiles(pg)) != payload.Session {
		return hookEventResult{}
	}
	switch p.Event {
	case "PreInvocation":
		// 定时器/后台任务到期或用户新输入触发新一轮模型调用时毫秒级触发，负责把后台等待态拉回工作中。
		d.antigravityWakeWorking(s, payload.Session, "PreInvocation", true)
	case "PostToolUse":
		// 仅写工具受 matcher 覆盖；顺手作为唤醒兜底，但不承担 schedule 到期唤醒职责。
		d.antigravityWakeWorking(s, payload.Session, "PostToolUse", false)
		d.noteWrites(s, "antigravity", payload.Session, agent.ToolWrites(p.Agent, p.Event, p.Payload))
	case "Stop":
		return d.antigravityStopHook(s, pg, payload.Session, payload.TerminationReason, payload.FullyIdle)
	case "SessionStart":
		dir := procmem.Cwd(pg)
		if !filepath.IsAbs(dir) || filepath.Dir(dir) == dir {
			return hookEventResult{}
		}
		dir = resolvePath(dir)
		d.rememberAntigravityDir(s, payload.Session, dir)
		// agy 会先挂载 --add-dir 的目录，再等待用户信任主工作区。
		if agent.SessionFromArgs("antigravity", args) == payload.Session ||
			!slices.ContainsFunc(payload.Workspaces, func(path string) bool { return resolvePath(path) == dir }) {
			return hookEventResult{}
		}
		if botText := d.botBrief(s.BotID); botText != "" {
			return hookEventResult{Brief: botText}
		}
	}
	return hookEventResult{}
}

// antigravityWakeWorking 在主会话收到 PreInvocation 或写工具 PostToolUse 时清理旧的停止/续跑瞬态，
// 并在当前停在空闲或 Approve plan 时把状态拉回工作中；同步重置 oscStatus 防止后续 Approve plan 被 prevOSC 吞掉。
func (d *Daemon) antigravityWakeWorking(s *session, sid, event string, fromPreInvocation bool) {
	name, gen := d.foregroundGen(s)
	if name != "antigravity" {
		return
	}
	var prev, next host.AgentState
	var changed bool
	s.mu.Lock()
	if s.agent != "antigravity" || s.agentGen != gen {
		s.mu.Unlock()
		return
	}
	s.hookSeq++
	if fromPreInvocation {
		s.agyPreInvocationSeen = true
		s.agyTurnAt = time.Now()
		if s.osc == "antigravity" {
			s.oscTurn = true
		}
	}
	s.agyStatuslineClearToken++
	if s.agyDelivery.SessionID == "" || s.agyDelivery.SessionID == sid {
		s.agyDelivery = antigravityStopDelivery{}
	}
	s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
	s.agyBackgroundBusy, s.agyBusyAt = false, time.Time{}
	s.agyPlanFromWorking = false

	cur := s.Agent()
	shouldWake := fromPreInvocation && (cur.Status == "" || cur.Status == agent.StatusStarting ||
		cur.Status == agent.StatusIdle || isAntigravityApprovePlanWaiting(cur)) ||
		(!fromPreInvocation && cur.Status == agent.StatusIdle && cur.BackgroundWait)
	if shouldWake {
		if s.osc == "antigravity" {
			s.oscStatus, s.oscMsg, s.oscTurn = agent.StatusWorking, "", true
		}
		prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
			if cur.Status == agent.StatusWorking && !cur.BackgroundWait {
				return cur, false
			}
			st := cur
			st.Status, st.Event, st.At = agent.StatusWorking, event, time.Now()
			st.SessionID = cmp.Or(cur.SessionID, sid)
			st.Message, st.ToolName, st.ToolInput, st.Prompt = "", "", "", ""
			st.BackgroundWait = false
			return st, true
		})
	}
	s.mu.Unlock()
	if changed {
		d.afterAgent(s, prev, next)
	}
}

func isAntigravityKnownStopReason(reason string) bool {
	switch reason {
	case "NO_TOOL_CALL", "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS", "MAX_TOKEN_BUDGET_EXCEEDED",
		"ERROR", "USER_CANCELED", "TERMINAL_STEP_TYPE", "TERMINAL_CUSTOM_HOOK", "INJECTED_RESPONSE":
		return true
	}
	return false
}

// antigravityStopHook 处理 agy 原生 Stop hook（所有真实提问、授权、信任确认都不会触发 Stop）：
//  1. 显式 fullyIdle=false 且存在运行中子 agent（或未确认 PreInvocation/statusLine）时走保守路径：标记后台任务仍在跑，不续跑且抑制屏幕兜底；
//  2. 显式 fullyIdle=false 且已确认具备 PreInvocation 与 statusLine、无运行中子 agent（如 schedule 定时器或后台命令）时，
//     允许正常结束走 decision:"continue" 投递待提醒任务消息，无提醒时直接降回空闲并置 BackgroundWait=true；
//  3. 正常结束（NO_TOOL_CALL）且显式 fullyIdle=true 时优先把待提醒的任务消息经 decision:"continue" 交给本轮续跑；
//  4. 其他已确认终止且显式 fullyIdle=true（或无待提醒的正常结束）记录回合刚结束，让紧随其后的 Approve plan 直接按空闲落盘；
//     若 Approve plan 碰巧先到，在同一把锁内立即降回空闲并补发提醒。
func (d *Daemon) antigravityStopHook(s *session, pg int, sid, reason string, fullyIdle *bool) hookEventResult {
	name, gen := d.foregroundGen(s)
	if name != "antigravity" {
		return hookEventResult{}
	}
	explicitIdle := fullyIdle != nil && *fullyIdle
	explicitBusy := fullyIdle != nil && !*fullyIdle
	normalStop := reason == "NO_TOOL_CALL"
	knownStop := isAntigravityKnownStopReason(reason)

	s.mu.Lock()
	if s.agent != "antigravity" || s.agentGen != gen {
		s.mu.Unlock()
		return hookEventResult{}
	}
	s.hookSeq++
	// 收到本次 Stop 说明之前的续跑已经执行完毕，结清旧的待确认记录。
	if s.agyDelivery.SessionID == "" || s.agyDelivery.SessionID == sid {
		s.agyDelivery = antigravityStopDelivery{}
	}
	freshStatusline := s.agyStatuslineSeen &&
		s.agyStatuslinePG == pg && s.agyStatuslineSID == sid &&
		s.agyTaskCount > 0 &&
		(s.agyTurnAt.IsZero() || !s.agyStatuslineAt.Before(s.agyTurnAt))
	canBGWait := explicitBusy && knownStop &&
		s.agyPreInvocationSeen &&
		freshStatusline &&
		s.agyRunningSubagents == 0
	if explicitBusy && !canBGWait {
		s.agyBackgroundBusy, s.agyBusyAt = true, time.Now()
		s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
		s.mu.Unlock()
		return hookEventResult{}
	}
	s.agyBackgroundBusy, s.agyBusyAt = false, time.Time{}
	s.mu.Unlock()

	if normalStop && (explicitIdle || canBGWait) {
		if text, ids := d.takeNudge(s.ID); text != "" {
			now := time.Now()
			s.mu.Lock()
			if s.agent != "antigravity" || s.agentGen != gen || !s.Running() {
				s.mu.Unlock()
				d.store.UnmarkNudged(ids)
				return hookEventResult{}
			}
			s.agyDeliveryToken++
			del := antigravityStopDelivery{
				IDs:       ids,
				SessionID: sid,
				At:        now,
				BGWait:    canBGWait,
				gen:       gen,
				token:     s.agyDeliveryToken,
			}
			s.agyDelivery = del
			s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
			s.mu.Unlock()
			d.scheduleAntigravityStopDeliveryCheck(s, del)
			return hookEventResult{Deliver: text}
		}
	}

	if (!explicitIdle && !canBGWait) || !knownStop {
		return hookEventResult{}
	}

	var prev, next host.AgentState
	var changed, notifyAfter, clearedBGWait bool
	var clearedIdleAt time.Time
	s.mu.Lock()
	if s.agent == "antigravity" && s.agentGen == gen {
		s.agyStoppedAt = time.Now()
		s.agyStoppedGen = gen
		s.agyStoppedNormal = normalStop
		s.agyStoppedBG = canBGWait
		cur := s.Agent()
		switch {
		case canBGWait && (cur.Status == agent.StatusWorking || (!s.agyPlanCleared && isAntigravityApprovePlanWaiting(cur))):
			fromWorking := cur.Status == agent.StatusWorking || s.agyPlanFromWorking
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusWorking && !isAntigravityApprovePlanWaiting(cur) {
					return cur, false
				}
				idle := cur
				idle.Status, idle.Event, idle.At = agent.StatusIdle, "Stop", time.Now()
				idle.SessionID = cmp.Or(cur.SessionID, sid)
				idle.Message, idle.ToolName, idle.ToolInput, idle.Prompt = "", "", "", ""
				idle.BackgroundWait = true
				return keepWorking(idle, cur), true
			})
			if changed {
				s.agyPlanFromWorking = false
				if normalStop && fromWorking {
					prev.Status = agent.StatusWorking
				}
				notifyAfter = true
			}
		case canBGWait && cur.Status == agent.StatusIdle && !cur.BackgroundWait:
			// OSC done 先于带后台任务的 Stop(false) 到达：为本轮已空闲态补上后台等待标记，不重复触发完成通知。
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusIdle || cur.BackgroundWait {
					return cur, false
				}
				idle := cur
				idle.SessionID = cmp.Or(cur.SessionID, sid)
				idle.BackgroundWait = true
				return idle, true
			})
		case explicitIdle && !s.agyPlanCleared && isAntigravityApprovePlanWaiting(cur):
			// 若 OSC blocked ("Approve plan") 碰巧比 Stop 先到，在同一临界区内立即降回空闲并消费标记。
			fromWorking := s.agyPlanFromWorking
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if !isAntigravityApprovePlanWaiting(cur) {
					return cur, false
				}
				idle := cur
				idle.Status, idle.Event, idle.At = agent.StatusIdle, eventAntigravityApprovePlanIdle, time.Now()
				idle.SessionID = cmp.Or(cur.SessionID, sid)
				idle.Message, idle.ToolName, idle.ToolInput, idle.Prompt = "", "", "", ""
				idle.BackgroundWait = false
				return keepWorking(idle, cur), true
			})
			if changed {
				s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
				s.agyPlanFromWorking = false
				if normalStop && fromWorking {
					prev.Status = agent.StatusWorking
				}
				notifyAfter = true
			}
		case explicitIdle && cur.Status == agent.StatusIdle && cur.BackgroundWait:
			// 之前已处于后台等待，本次收到 fullyIdle=true：立即清掉后台等待标记并刷新空闲起点。
			now := time.Now()
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusIdle || !cur.BackgroundWait {
					return cur, false
				}
				idle := cur
				idle.Status, idle.Event, idle.At = agent.StatusIdle, "Stop", now
				idle.SessionID = cmp.Or(cur.SessionID, sid)
				idle.BackgroundWait = false
				return idle, true
			})
			if changed {
				clearedIdleAt = s.noteIdleLocked(now)
				clearedBGWait = true
			}
		case explicitIdle && !cur.BackgroundWait && (cur.Status == agent.StatusIdle || cur.Status == "" || cur.Status == agent.StatusStarting):
			// OSC 已先回空闲（或未收到 OSC / 极短回合未观测到 working）时，收到原生 Stop(fullyIdle=true) 仍收敛到 idle 并刷新空闲起点，
			// 确保讨论轮次在宽限窗口后能可靠完成原生回复定稿。
			now := time.Now()
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.BackgroundWait || (cur.Status != agent.StatusIdle && cur.Status != "" && cur.Status != agent.StatusStarting) {
					return cur, false
				}
				idle := cur
				idle.Status, idle.Event, idle.At = agent.StatusIdle, "Stop", now
				idle.SessionID = cmp.Or(cur.SessionID, sid)
				return idle, true
			})
			if changed {
				clearedIdleAt = s.noteIdleLocked(now)
				clearedBGWait = true
			}
		}
	}
	s.mu.Unlock()
	if notifyAfter {
		d.afterAgent(s, prev, next)
	}
	if clearedBGWait {
		time.AfterFunc(discIdleInterruptGrace, func() {
			d.checkDiscWorkerIdle(s, gen, clearedIdleAt)
		})
	}
	return hookEventResult{}
}

func (d *Daemon) scheduleAntigravityStopDeliveryCheck(s *session, del antigravityStopDelivery) {
	if s == nil || len(del.IDs) == 0 {
		return
	}
	base := del.At
	if lastOut := s.LastOutput(); lastOut.After(base) {
		base = lastOut
	}
	wait := stopDeliveryGrace - time.Since(base)
	if wait < 10*time.Millisecond {
		wait = 10 * time.Millisecond
	}
	token := del.token
	time.AfterFunc(wait, func() { d.checkAntigravityStopDelivery(s, token) })
}

// checkAntigravityStopDelivery 在 Stop 返回 continue 后按代际、会话和实时状态核验是否接住续跑：
// - 正在输出（如只读工具续跑）时保留待确认记录并按剩余静默时间续约，不误改状态也不提前放弃；
// - 进入真实等待、退出、换代或切会话时只结清旧记录，绝不把新状态强行改成 idle；
// - 停在 idle 或 Approve plan 或静默满窗口仍停在 working 时回退 nudged_at 并交由普通 deliver 补发。
func (d *Daemon) checkAntigravityStopDelivery(s *session, wantToken uint64) {
	if s == nil || d.stopping.Load() || d.handoff.active() || !s.Running() {
		return
	}
	var unmarkIDs []string
	var needDeliver bool
	var reschedule time.Duration
	var token uint64
	var prev, next host.AgentState
	var stateChanged bool

	s.mu.Lock()
	del := s.agyDelivery
	if len(del.IDs) == 0 || (wantToken != 0 && del.token != wantToken) {
		s.mu.Unlock()
		return
	}
	cur := s.Agent()
	if s.agent != "antigravity" || s.agentGen != del.gen ||
		(del.SessionID != "" && cur.SessionID != "" && cur.SessionID != del.SessionID) {
		s.agyDelivery = antigravityStopDelivery{}
		s.mu.Unlock()
		return
	}
	switch cur.Status {
	case agent.StatusWaiting:
		if isAntigravityApprovePlanWaiting(cur) && !s.agyPlanCleared {
			s.agyDelivery = antigravityStopDelivery{}
			fromWorking := s.agyPlanFromWorking
			s.agyPlanFromWorking = false
			unmarkIDs = del.IDs
			prev, next, stateChanged = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if !isAntigravityApprovePlanWaiting(cur) {
					return cur, false
				}
				idle := cur
				idle.Status, idle.Event, idle.At = agent.StatusIdle, eventAntigravityApprovePlanIdle, time.Now()
				idle.Message, idle.ToolName, idle.ToolInput, idle.Prompt = "", "", "", ""
				idle.BackgroundWait = del.BGWait
				return keepWorking(idle, cur), true
			})
			if stateChanged && fromWorking {
				prev.Status = agent.StatusWorking
			}
			needDeliver = !stateChanged
		} else {
			// 已进入真实阻塞（提问/授权/信任）：说明续跑已推进到交互步骤，只结清记录不改状态。
			s.agyDelivery = antigravityStopDelivery{}
		}
		s.mu.Unlock()
	case agent.StatusIdle:
		s.agyDelivery = antigravityStopDelivery{}
		unmarkIDs = del.IDs
		needDeliver = true
		s.mu.Unlock()
	case agent.StatusWorking:
		base := del.At
		if lastOut := s.LastOutput(); lastOut.After(base) {
			base = lastOut
		}
		if remain := stopDeliveryGrace - time.Since(base); remain > 0 {
			if wantToken != 0 {
				reschedule = remain
				token = del.token
			}
			s.mu.Unlock()
		} else {
			s.agyDelivery = antigravityStopDelivery{}
			unmarkIDs = del.IDs
			prev, next, stateChanged = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusWorking {
					return cur, false
				}
				idle := cur
				idle.Status, idle.At = agent.StatusIdle, time.Now()
				idle.BackgroundWait = del.BGWait
				return keepWorking(idle, cur), true
			})
			needDeliver = !stateChanged
			s.mu.Unlock()
		}
	default:
		s.agyDelivery = antigravityStopDelivery{}
		s.mu.Unlock()
	}

	if reschedule > 0 {
		time.AfterFunc(reschedule, func() { d.checkAntigravityStopDelivery(s, token) })
		return
	}
	if len(unmarkIDs) > 0 {
		d.store.UnmarkNudged(unmarkIDs)
	}
	if stateChanged {
		d.afterAgent(s, prev, next)
	} else if needDeliver {
		go d.deliver(s.ID)
	}
}

// syncAntigravity 给 agy 终端补会话 ID 和标题：agy 不能预分配会话 ID，也不写终端标题。
// 会话按 agy 进程持有的 presence 锁认，后续原生改名也一起同步。
func (d *Daemon) syncAntigravity(s *session) {
	if s.agentName() != "antigravity" || !s.Running() {
		return
	}
	s.mu.Lock()
	pg := s.agentPg
	s.mu.Unlock()
	if pg <= 0 {
		pg = s.Foreground()
	}
	if pg <= 0 {
		return
	}
	name, args := agent.OfProcess(pg)
	if name != "antigravity" {
		return
	}
	processDir := procmem.Cwd(pg)
	dir := processDir
	if dir == "" {
		dir = s.Dir
	}
	dirs := slices.DeleteFunc(agent.AntigravityAddedDirs(args, dir), agent.IsAntigravityHookDir)
	sid := history.AntigravityOpenSession(d.agentDataHome(), procmem.OpenFiles(pg))
	s.mu.Lock()
	if s.agent != "antigravity" || s.agentPg != pg && s.agentPg != 0 {
		s.mu.Unlock()
		return
	}
	s.agyDir, s.agyDirs = dir, dirs
	s.mu.Unlock()
	if sid == "" {
		return
	}
	if filepath.IsAbs(processDir) {
		d.rememberAntigravityDir(s, sid, resolvePath(processDir))
	}
	s.agyReportMu.Lock()
	covered := s.antigravityStatuslineCovers(pg, sid)
	s.agyReportMu.Unlock()
	if covered {
		return
	}
	title := history.AntigravityTitle(d.agentDataHome(), sid)
	s.agyReportMu.Lock()
	defer s.agyReportMu.Unlock()
	if s.antigravityStatuslineCovers(pg, sid) || d.antigravityPresenceSessionID(pg) != sid {
		return
	}
	applyAntigravityIdentity(s, sid, title, "")
}

// antigravityStatuslineCovers 报告当前 agy 进程与会话是否已有状态栏接管：
// 5 秒内刚上报过，或已经报过该会话的非空标题（agy 空闲时不再刷新状态栏，不回退查摘要库）。
func (s *session) antigravityStatuslineCovers(pg int, sid string) bool {
	if s.agyReportPG != pg || s.Agent().SessionID != sid {
		return false
	}
	if time.Since(s.agyReportAt) < antigravityReportFresh {
		return true
	}
	return s.agyReportSID == sid && s.agyReportTitle != ""
}

func (d *Daemon) rememberAntigravityDir(s *session, sid, dir string) {
	s.mu.Lock()
	recorded := s.agyRecordedSID == sid
	s.mu.Unlock()
	if recorded {
		return
	}
	if err := d.store.RememberAntigravityDir(sid, dir); err != nil {
		log.Printf("terminal %s: record Antigravity directory: %v", s.ID, err)
		return
	}
	s.mu.Lock()
	s.agyRecordedSID = sid
	s.mu.Unlock()
}

func applyAntigravityIdentity(s *session, sid, title, path string) {
	s.mu.Lock()
	if s.agent != "antigravity" {
		s.mu.Unlock()
		return
	}
	prevSID := s.Agent().SessionID
	if prevSID != sid {
		s.SetTitle("", sid, false)
	}
	s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
		if cur.SessionID != sid {
			return cur, false
		}
		changed := false
		if title != "" && cur.NativeTitle != title {
			// 首次看到原生标题时可能已另起过名，之后原生标题变化才覆盖它。
			if cur.Title == "" || cur.NativeTitle != "" {
				cur.Title = title
			}
			cur.NativeTitle, changed = title, true
		}
		if path != "" && cur.TranscriptPath != path {
			cur.TranscriptPath, changed = path, true
		}
		return cur, changed
	})
	s.mu.Unlock()
	if prevSID != "" && sid != "" && prevSID != sid {
		s.chatQueue.clearIfSessionChanged(sid)
	}
}

func (d *Daemon) antigravityPresenceSessionID(pg int) string {
	if pg <= 0 {
		return ""
	}
	if found, _ := agent.OfProcess(pg); found != "antigravity" {
		return ""
	}
	return history.AntigravityOpenSession(d.agentDataHome(), procmem.OpenFiles(pg))
}

// agentDataHome 是各 agent 数据目录所在的家目录，测试里跟着 HistoryRoots。
func (d *Daemon) agentDataHome() string {
	if d.cfg.HistoryRoots != nil {
		return d.cfg.HistoryRoots.Home
	}
	home, _ := os.UserHomeDir()
	return home
}
