package daemon

import (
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
	"posse/internal/usage"
)

const antigravityReportFresh = 5 * time.Second

// antigravityStopDelivery 记录 Antigravity Stop hook 返回 decision:"continue" 后的待确认任务提醒。
// 在确认 agy 确实接住续跑前，若 RPC 回应丢失或 agy 未续跑而停下，按此记录回退 nudged_at 并交由普通 deliver 补发。
type antigravityStopDelivery struct {
	IDs       []string  `json:"ids,omitempty"`
	SessionID string    `json:"sessionId,omitempty"`
	At        time.Time `json:"at,omitempty"`
	gen       uint64
	token     uint64
}

func (s *session) resetAntigravityTransientLocked() {
	s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal = time.Time{}, 0, false
	s.agyBackgroundBusy = false
	s.agyPlanFromWorking = false
	s.agyPlanCleared = false
	s.agyDelivery = antigravityStopDelivery{}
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
	PlanTier string                                  `json:"plan_tier"`
	Quota    map[string]usage.AntigravityStatusQuota `json:"quota"`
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
	s := d.liveSession(p.Terminal)
	if s == nil || !s.Running() || d.foreground(s) != "antigravity" {
		return nil, nil
	}
	s.agyReportMu.Lock()
	defer s.agyReportMu.Unlock()
	if ctx.Err() != nil {
		return nil, nil
	}
	pg := s.Foreground()
	name, _ := agent.OfProcess(pg)
	if name != "antigravity" || pg == s.agyReportPG && !p.At.After(s.agyReportAt) {
		return nil, nil
	}
	id := history.AntigravityOpenSession(d.agentDataHome(), procmem.OpenFiles(pg))
	if id != p.Payload.Session {
		return nil, nil
	}
	if d.usageAgentOn("antigravity") {
		if len(p.Payload.Quota) > 0 {
			d.usage.store.UpdateAntigravityStatusQuota(p.Payload.Quota, p.At)
		}
		if plan := strings.TrimSpace(p.Payload.PlanTier); plan != "" {
			d.usage.store.UpdateAntigravityStatusPlan(plan, p.At)
		}
	}
	if id == "" {
		return nil, nil
	}
	title := strings.TrimSpace(p.Payload.Title)
	if pg != s.agyReportPG || id != s.agyReportSID {
		s.agyReportModel = ""
		s.agyReportEffort = ""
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
		if u := w.Current; u != nil {
			value.Used = u.Input + u.CacheCreate + u.CacheRead
			if w.Window > 0 && w.Percent != nil && *w.Percent >= 0 && *w.Percent <= 100 {
				value.Window, value.ReportedPercent = w.Window, w.Percent
			}
		}
		if err := history.ReportAntigravityContext(d.cfg.Home, id, path, value, p.At); err != nil {
			log.Printf("save Antigravity context: %v", err)
		}
	}
	return nil, nil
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
	case "PostToolUse":
		s.mu.Lock()
		s.hookSeq++
		if s.agent == "antigravity" && (s.agyDelivery.SessionID == "" || s.agyDelivery.SessionID == payload.Session) {
			s.agyDelivery = antigravityStopDelivery{}
		}
		s.mu.Unlock()
		d.noteWrites(s, "antigravity", payload.Session, agent.ToolWrites(p.Agent, p.Event, p.Payload))
	case "Stop":
		return d.antigravityStopHook(s, payload.Session, payload.TerminationReason, payload.FullyIdle)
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
		d.refreshHistory(ctx, false, 500*time.Millisecond)
		if brief, err := d.indexedAntigravityBrief(ctx, dir, payload.Session); err == nil {
			return hookEventResult{Brief: brief}
		}
	}
	return hookEventResult{}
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
//  1. 显式 fullyIdle=false 时标记后台任务仍在跑，不续跑且抑制屏幕兜底；
//  2. 正常结束（NO_TOOL_CALL）且显式 fullyIdle=true 时优先把待提醒的任务消息经 decision:"continue" 交给本轮续跑；
//  3. 其他已确认终止且显式 fullyIdle=true（或无待提醒的正常结束）记录回合刚结束，让紧随其后的 Approve plan 直接按空闲落盘；
//     若 Approve plan 碰巧先到，在同一把锁内立即降回空闲并补发提醒。
func (d *Daemon) antigravityStopHook(s *session, sid, reason string, fullyIdle *bool) hookEventResult {
	name, gen := d.foregroundGen(s)
	if name != "antigravity" {
		return hookEventResult{}
	}
	explicitIdle := fullyIdle != nil && *fullyIdle
	explicitBusy := fullyIdle != nil && !*fullyIdle
	normalStop := reason == "NO_TOOL_CALL"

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
	if explicitBusy {
		s.agyBackgroundBusy = true
		s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal = time.Time{}, 0, false
		s.mu.Unlock()
		return hookEventResult{}
	}
	s.agyBackgroundBusy = false
	s.mu.Unlock()

	if normalStop && explicitIdle {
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
				gen:       gen,
				token:     s.agyDeliveryToken,
			}
			s.agyDelivery = del
			s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal = time.Time{}, 0, false
			s.mu.Unlock()
			d.scheduleAntigravityStopDeliveryCheck(s, del)
			return hookEventResult{Deliver: text}
		}
	}

	if !explicitIdle || !isAntigravityKnownStopReason(reason) {
		return hookEventResult{}
	}

	var prev, next host.AgentState
	var changed bool
	s.mu.Lock()
	if s.agent == "antigravity" && s.agentGen == gen {
		s.agyStoppedAt = time.Now()
		s.agyStoppedGen = gen
		s.agyStoppedNormal = normalStop
		// 若 OSC blocked ("Approve plan") 碰巧比 Stop 先到，在同一临界区内立即降回空闲并消费标记。
		if !s.agyPlanCleared && isAntigravityApprovePlanWaiting(s.Agent()) {
			fromWorking := s.agyPlanFromWorking
			prev, next, changed = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if !isAntigravityApprovePlanWaiting(cur) {
					return cur, false
				}
				idle := cur
				idle.Status, idle.Event, idle.At = agent.StatusIdle, eventAntigravityApprovePlanIdle, time.Now()
				idle.Message, idle.ToolName, idle.ToolInput, idle.Prompt = "", "", "", ""
				return keepWorking(idle, cur), true
			})
			if changed {
				s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal = time.Time{}, 0, false
				s.agyPlanFromWorking = false
				if normalStop && fromWorking {
					prev.Status = agent.StatusWorking
				}
			}
		}
	}
	s.mu.Unlock()
	if changed {
		d.afterAgent(s, prev, next)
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
	defer s.mu.Unlock()
	if s.agent != "antigravity" {
		return
	}
	if s.Agent().SessionID != sid {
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
