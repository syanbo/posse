package daemon

import (
	"log"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
)

// agent 经 OSC 7501 报的状态（Claude、Codex、Grok、Antigravity 都会报；Claude、Grok、Antigravity 要先收到探测的应答，term 里应答）。
// 报过之后这个 agent 的状态以它为准：hooks 只在事件发生时才有，Esc 中断、本轮出错这类没有事件的情况靠它补；
// Claude 收到应答后不再把状态写进标题，标题兜底也就用不上了。hooks 仍然提供会话 ID、答题卡和审批、子 agent、退出。

// Event 记成这两个：oscStopped 是主线程停下（idle、done、error），子 agent 还在跑时算 Parked
const (
	eventOSC        = "osc"
	eventOSCStopped = "osc-stop"

	// Antigravity 写出计划产物后即便回合已回到空输入框，仍会保留 OSC blocked ("Approve plan")；
	// 满足屏幕与静默条件时降回空闲，单独记事件名以便与正常 OSC 区分。
	antigravityApprovePlanMsg       = "Approve plan"
	eventAntigravityApprovePlanIdle = "antigravity-approve-plan-idle"

	// 新工作区启动期（尚未收到 hook 且未开聊）屏幕卡在交互式目录信任确认框时的状态事件。
	eventTrustPrompt      = "trust-prompt"
	eventTrustPromptClear = "trust-prompt-clear"
	trustPromptMessage    = "Trust this workspace"
)

// antigravityApprovePlanQuiet 是未挂载 Stop hook 的 Antigravity 会话报 OSC blocked ("Approve plan") 后，
// 等待收尾输出和界面稳定再判定回空闲的静默窗口；antigravityStopGrace 是 Stop hook 到随后的 OSC 之间的关联窗口。
var (
	antigravityApprovePlanQuiet = 3 * time.Second
	antigravityStopGrace        = 3 * time.Second
)

// oscAgent 是报告者对应的 agent 名，认不出的不改 agent 状态。
func oscAgent(app string) string {
	switch app {
	case "antigravity":
		return "antigravity"
	case "claude-code":
		return "claude"
	case "codex":
		return "codex"
	// 2.x（与 Cursor 合并后）报 grok，1.x 报 grok-build
	case "grok", "grok-build":
		return "grok"
	}
	return ""
}

// oscStatus 把 7501 的状态折成 posse 的。done、error 都是这一轮停下了，按空闲算，没看过的由 noteStatus 记成未读。
func oscStatus(state string) string {
	switch state {
	case "working":
		return agent.StatusWorking
	case "blocked":
		return agent.StatusWaiting
	}
	return agent.StatusIdle
}

func (d *Daemon) onProgramStatus(id string, ps host.ProgramStatus) {
	d.mu.Lock()
	s := d.terms[id]
	d.mu.Unlock()
	if s == nil {
		return
	}
	name, gen := d.foregroundGen(s)
	if name == "" || oscAgent(ps.App) != name {
		return
	}
	if ps.State == "clear" {
		s.mu.Lock()
		if s.agent == name && s.agentGen == gen {
			s.setOSCLocked("", "", "")
			s.oscTurn = false
			s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
			s.agyBackgroundBusy, s.agyBusyAt = false, time.Time{}
			s.agyPlanFromWorking = false
			s.agyPlanCleared = true
			s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
			s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
			if s.Agent().BackgroundWait {
				now := time.Now()
				_, nextBG, changed := s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
					if !cur.BackgroundWait {
						return cur, false
					}
					st := cur
					st.BackgroundWait = false
					if st.Status == agent.StatusIdle {
						st.At = now
					}
					return st, true
				})
				if changed && nextBG.Status == agent.StatusIdle {
					s.noteIdleLocked(now)
				}
			}
		}
		s.mu.Unlock()
		return
	}
	rawStatus := oscStatus(ps.State)
	isAgy := name == "antigravity"
	isApprovePlan := isAgy && rawStatus == agent.StatusWaiting && strings.TrimSpace(ps.Msg) == antigravityApprovePlanMsg

	var (
		prev, next     host.AgentState
		ok             bool
		unmarkIDs      []string
		armPlanCheck   bool
		needDeliverNow bool
	)

	at := time.Now()
	s.mu.Lock()
	if s.agent != name || s.agentGen != gen {
		s.mu.Unlock()
		return
	}
	prevOSC, prevMsg := s.setOSCLocked(name, rawStatus, ps.Msg)
	s.agyPlanCleared = false

	// Antigravity 区分「计划提示（Approve plan）」与「其他真正阻塞」，跨类别切换时不能按同状态去重。
	prevWasPlan := isAgy && prevOSC == agent.StatusWaiting && strings.TrimSpace(prevMsg) == antigravityApprovePlanMsg
	crossBlockedKind := isAgy && rawStatus == agent.StatusWaiting && prevOSC == agent.StatusWaiting && prevWasPlan != isApprovePlan

	hasFreshStop := isAgy && s.agyStoppedGen == gen && !s.agyStoppedAt.IsZero() && time.Since(s.agyStoppedAt) <= antigravityStopGrace
	hasPendingDelivery := isAgy && len(s.agyDelivery.IDs) > 0 && s.agyDelivery.gen == gen

	// 若此前冷启动阶段收到的 working 被 oscTurnBegun 门控忽略，现在一轮已正式开启，不能按同态去重。
	allowIgnoredWorking := rawStatus == agent.StatusWorking && s.oscWorkingIgnored && s.oscTurnBegunLocked()
	if prevOSC == rawStatus && !crossBlockedKind && !allowIgnoredWorking {
		// Approve plan 已折算/降回空闲后重发继续忽略；若此前有未消费的 Stop/待确认续跑则继续流转处理。
		if !(isApprovePlan && (hasFreshStop || hasPendingDelivery)) {
			s.mu.Unlock()
			return
		}
	}

	// Stop 返回 continue 后的待确认提醒：若 agy 直接停下（idle/done/error 或 Approve plan），说明未续跑，立刻退回 nudged_at 补发；
	// 若进入真正阻塞（提问/授权/信任），说明续跑已推进到交互步骤，结清待确认记录。
	stoppedByDeliveryFail := false
	deliveryBGWait := false
	if hasPendingDelivery {
		switch {
		case rawStatus == agent.StatusIdle || isApprovePlan:
			unmarkIDs = s.agyDelivery.IDs
			deliveryBGWait = s.agyDelivery.BGWait
			s.agyDelivery = antigravityStopDelivery{}
			stoppedByDeliveryFail = true
		case rawStatus == agent.StatusWaiting:
			s.agyDelivery = antigravityStopDelivery{}
		}
	}

	approvePlanStopped := false
	stoppedNormal := false
	stoppedBG := false
	switch {
	case isApprovePlan:
		if hasFreshStop || stoppedByDeliveryFail {
			approvePlanStopped = true
			stoppedNormal = s.agyStoppedNormal || stoppedByDeliveryFail
			stoppedBG = s.agyStoppedBG || (stoppedByDeliveryFail && deliveryBGWait)
			s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
		}
	default:
		// 任何非 Approve plan 的 OSC（working、done/idle/error、真实 blocked）立即作废旧 Stop 标记。
		s.agyStoppedAt, s.agyStoppedGen, s.agyStoppedNormal, s.agyStoppedBG = time.Time{}, 0, false, false
		s.agyBackgroundBusy, s.agyBusyAt = false, time.Time{}
		s.agyPlanFromWorking = false
	}

	status := rawStatus
	if approvePlanStopped {
		status = agent.StatusIdle
	}
	// 一轮的开始以 hook 或键入为准（见 oscTurnBegun）：Codex 启动时会先报两秒工作中，当成一轮的话刚开的终端就成了未读、还会推送
	turnBegun := s.oscTurnBegunLocked()
	if status == agent.StatusWorking && !turnBegun {
		s.oscWorkingIgnored = true
		s.mu.Unlock()
		if len(unmarkIDs) > 0 {
			d.store.UnmarkNudged(unmarkIDs)
		}
		return
	}
	s.oscWorkingIgnored = false

	wantBG := false
	switch {
	case status == agent.StatusIdle && approvePlanStopped:
		wantBG = stoppedBG
	case status == agent.StatusIdle && stoppedByDeliveryFail && deliveryBGWait:
		// 续跑失败走普通 done：仅当最新 statusLine 仍确认存在后台任务且无子 agent 时保留后台等待。
		wantBG = s.agyTaskCount > 0 && s.agyRunningSubagents == 0
	case status == agent.StatusIdle && (name == "claude" || name == "grok"):
		curSID := s.Agent().SessionID
		if s.claudePendingBGWait && (s.claudePendingBGWaitSID == "" || curSID == "" || s.claudePendingBGWaitSID == curSID) {
			wantBG = true
		}
		s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
	default:
		s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
		if status == agent.StatusWorking || status == agent.StatusWaiting {
			s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
		}
	}

	prev, next, ok = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
		replacingTrustPrompt := cur.Status == agent.StatusWaiting && cur.Event == eventTrustPrompt && status == agent.StatusWaiting
		if cur.Status == status && cur.BackgroundWait == wantBG && !((crossBlockedKind || replacingTrustPrompt) && status == agent.StatusWaiting) {
			return cur, false
		}
		st := cur
		st.Status, st.At = status, at
		st.Event = eventOSC
		st.BackgroundWait = wantBG
		// 等待时的说明和提问载荷在离开等待或被新 OSC 等待覆盖后均不再成立；空闲时沿用的是 Stop 带来的最后一条回复
		if cur.Status == agent.StatusWaiting {
			st.Message = ""
			st.ToolName = ""
			st.ToolInput = ""
			st.Prompt = ""
		}
		switch status {
		case agent.StatusIdle:
			if approvePlanStopped {
				st.Event = eventAntigravityApprovePlanIdle
			} else {
				st.Event = eventOSCStopped
			}
		case agent.StatusWorking:
			st.Message = ""
		case agent.StatusWaiting:
			// hook 已经记了等待时留着它的说明和卡片；7501 先到时用它的说明（Claude 提问时是问题和选项）
			st.Message = ps.Msg
		}
		return keepWorking(st, cur), true
	})
	if ok {
		switch {
		case isApprovePlan && next.Status == agent.StatusWaiting:
			// 仅首次从 working 进入 Approve plan 时记下前态，供反序 Stop 或屏幕兜底保留完成副作用。
			if prev.Status == agent.StatusWorking {
				s.agyPlanFromWorking = true
			} else if crossBlockedKind {
				s.agyPlanFromWorking = false
			}
			armPlanCheck = !s.agyBackgroundBusy
		case approvePlanStopped && next.Status == agent.StatusIdle:
			if stoppedNormal && prev.Status == agent.StatusWaiting && s.agyPlanFromWorking {
				prev.Status = agent.StatusWorking
			}
			s.agyPlanFromWorking = false
		default:
			s.agyPlanFromWorking = false
		}
	} else if len(unmarkIDs) > 0 && s.Agent().Status == agent.StatusIdle {
		needDeliverNow = true
	}
	s.mu.Unlock()

	if len(unmarkIDs) > 0 {
		d.store.UnmarkNudged(unmarkIDs)
	}
	if ok {
		if prev.Status != next.Status || next.Status == agent.StatusWaiting {
			// 本轮尚未开启前收到的 OSC blocked（如 Antigravity 冷启动瞬态 "Sign in required" 或首次目录信任提示）
			// 仍保持界面 waiting 提示，但不计入 lastBusyAt，避免紧随其后的 idle 触发「未汇报就停止」误杀。
			d.afterAgentWithBusy(s, prev, next, next.Status != agent.StatusWaiting || turnBegun)
		} else if len(unmarkIDs) > 0 && next.Status == agent.StatusIdle {
			go d.deliver(s.ID)
		}
		if armPlanCheck {
			time.AfterFunc(antigravityApprovePlanQuiet, func() { d.checkAntigravityApprovePlanIdle(s) })
		}
	} else if needDeliverNow {
		go d.deliver(s.ID)
	}
}

func isAntigravityApprovePlanWaiting(st host.AgentState) bool {
	return st.Status == agent.StatusWaiting &&
		st.Event == eventOSC &&
		strings.TrimSpace(st.Message) == antigravityApprovePlanMsg
}

// checkAntigravityApprovePlanIdle 仅作未收到 Stop hook 的兜底：当 Antigravity 报 OSC blocked ("Approve plan") 后
// 回合已结束、屏幕底部停在空输入框且可见标准产物提示条，静默满窗口后降回空闲并借 afterAgent 补发未提醒的任务消息。
func (d *Daemon) checkAntigravityApprovePlanIdle(s *session) {
	if s == nil || d.stopping.Load() || d.handoff.active() || !s.Running() {
		return
	}
	s.mu.Lock()
	curAgent, gen := s.agent, s.agentGen
	bgBusy, cleared := s.agyBackgroundBusy, s.agyPlanCleared
	oscApp, oscSt, oscMsg := s.osc, s.oscStatus, s.oscMsg
	s.mu.Unlock()
	if curAgent != "antigravity" || bgBusy || cleared {
		return
	}
	if oscApp != "" && (oscApp != "antigravity" || oscSt != agent.StatusWaiting || strings.TrimSpace(oscMsg) != antigravityApprovePlanMsg) {
		return
	}
	st := s.Agent()
	if !isAntigravityApprovePlanWaiting(st) {
		return
	}
	now := time.Now()
	if !st.At.IsZero() && now.Sub(st.At) < antigravityApprovePlanQuiet {
		return
	}
	lastOut := s.LastOutput()
	if !lastOut.IsZero() && now.Sub(lastOut) < antigravityApprovePlanQuiet {
		return
	}
	lastIn := s.LastInput()
	if !agent.AntigravityApprovePlanIdlePrompt(s.Screen()) {
		return
	}
	// 写回前复查交接态、键入与输出时间戳，避免读屏与改状态之间刚发生交接、键入或新输出。
	if d.handoff.active() || !s.LastInput().Equal(lastIn) || !s.LastOutput().Equal(lastOut) {
		return
	}
	if curOut := s.LastOutput(); !curOut.IsZero() && time.Since(curOut) < antigravityApprovePlanQuiet {
		return
	}

	var prev, next host.AgentState
	var ok bool
	var unmarkIDs []string
	s.mu.Lock()
	if s.agent == "antigravity" && s.agentGen == gen && !s.agyBackgroundBusy && !s.agyPlanCleared &&
		(s.osc == "" || (s.osc == "antigravity" && s.oscStatus == agent.StatusWaiting && strings.TrimSpace(s.oscMsg) == antigravityApprovePlanMsg)) {
		fromWorking := s.agyPlanFromWorking
		prev, next, ok = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
			if !isAntigravityApprovePlanWaiting(cur) || !cur.At.Equal(st.At) {
				return cur, false
			}
			idle := cur
			idle.Status, idle.Event, idle.At = agent.StatusIdle, eventAntigravityApprovePlanIdle, time.Now()
			idle.Message, idle.ToolName, idle.ToolInput, idle.Prompt = "", "", "", ""
			return keepWorking(idle, cur), true
		})
		if ok {
			s.agyPlanFromWorking = false
			if fromWorking {
				prev.Status = agent.StatusWorking
			}
			if len(s.agyDelivery.IDs) > 0 && s.agyDelivery.gen == gen {
				unmarkIDs = s.agyDelivery.IDs
				s.agyDelivery = antigravityStopDelivery{}
			}
		}
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	if len(unmarkIDs) > 0 {
		d.store.UnmarkNudged(unmarkIDs)
	}
	log.Printf("terminal %s: antigravity approve-plan idle fallback", s.ID)
	d.afterAgent(s, prev, next)
}

func isTrustPromptEligibleStatus(cur host.AgentState) bool {
	switch cur.Status {
	case "", agent.StatusStarting:
		return true
	case agent.StatusIdle:
		return cur.Event == "" || cur.Event == "process" || cur.Event == eventOSCStopped || cur.Event == eventTrustPromptClear
	}
	return false
}

// checkTrustPrompt 在启动期（尚未收到当前实例的 hook 且尚未进入工作态）检测交互式工作区信任弹窗，
// 让卡在首次信任确认的 Antigravity / Claude / Grok / Codex 立即进入 StatusWaiting 触发侧栏徽标与通知，
// 并在弹窗消失后自动恢复空闲（交由后续 deliver 投递排队消息）。
func (d *Daemon) checkTrustPrompt(s *session) {
	if s == nil || d.stopping.Load() || d.handoff.active() || !s.Running() {
		return
	}
	name, gen := d.foregroundGen(s)
	if !agent.SupportsTrustPrompt(name) {
		return
	}

	s.mu.Lock()
	if s.agent != name || s.agentGen != gen {
		s.mu.Unlock()
		return
	}
	cur := s.Agent()
	isTrustWaiting := cur.Status == agent.StatusWaiting && cur.Event == eventTrustPrompt
	if !isTrustWaiting {
		// 一旦当前实例已收到 hook、已开启回合、曾进入工作/繁忙态，或 OSC 7501 自己已报阻塞，就不再扫描屏幕，
		// 彻底杜绝正常对话正文提及信任字样引发误报，也避免活跃会话产生多余读屏开销。
		if s.hookSeq != s.agentStartHookSeq || s.agentWorked || s.oscTurn || !s.lastBusyAt.IsZero() ||
			(s.osc == name && s.oscStatus == agent.StatusWaiting) || !isTrustPromptEligibleStatus(cur) {
			s.mu.Unlock()
			return
		}
	}
	s.mu.Unlock()

	shown := agent.WorkspaceTrustPrompt(name, s.Screen())
	if shown == isTrustWaiting {
		return
	}

	var prev, next host.AgentState
	var ok bool
	at := time.Now()
	s.mu.Lock()
	if s.agent == name && s.agentGen == gen && !d.handoff.active() {
		if shown {
			if s.hookSeq == s.agentStartHookSeq && !s.agentWorked && !s.oscTurn && s.lastBusyAt.IsZero() &&
				!(s.osc == name && s.oscStatus == agent.StatusWaiting) {
				prev, next, ok = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
					if !isTrustPromptEligibleStatus(cur) {
						return cur, false
					}
					st := cur
					st.Status = agent.StatusWaiting
					st.Event = eventTrustPrompt
					st.Message = trustPromptMessage
					st.ToolName, st.ToolInput, st.Prompt = "", "", ""
					st.At = at
					return st, true
				})
			}
		} else {
			oscActive := s.osc == name && s.oscStatus != ""
			oscSt, oscMsg := s.oscStatus, s.oscMsg
			oscTurnBegun := s.oscTurnBegunLocked()
			prev, next, ok = s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
				if cur.Status != agent.StatusWaiting || cur.Event != eventTrustPrompt {
					return cur, false
				}
				st := cur
				st.Message, st.ToolName, st.ToolInput, st.Prompt = "", "", "", ""
				st.At = at
				switch {
				case oscActive && oscSt == agent.StatusWaiting:
					st.Status, st.Event, st.Message = agent.StatusWaiting, eventOSC, oscMsg
				case oscActive && oscSt == agent.StatusWorking && oscTurnBegun:
					st.Status, st.Event = agent.StatusWorking, eventOSC
				case oscActive:
					st.Status, st.Event = agent.StatusIdle, eventOSCStopped
				default:
					st.Status, st.Event = agent.StatusIdle, eventTrustPromptClear
				}
				return keepWorking(st, cur), true
			})
		}
	}
	s.mu.Unlock()
	if ok {
		// 启动期信任确认不计入 lastBusyAt，避免讨论/任务 worker 信任完成后被误判为「未汇报就停止」。
		d.afterAgentWithBusy(s, prev, next, false)
	}
}

// titleWaiting 是报过 7501 之后对标题仅剩的用处：Codex、Grok 等批准时标题含 Action Required，
// 万一它们的 7501 这时不报 blocked，等待也不丢。只往等待升；标题不再这样写时退回 7501 报的状态。
func (d *Daemon) titleWaiting(s *session, name string, gen uint64, title string) {
	waiting := agent.TitleWaiting(name, title)
	s.mu.Lock()
	osc := s.oscStatus
	s.mu.Unlock()
	at := time.Now()
	prev, next, ok := s.updateAgentIfGen(gen, func(cur host.AgentState) (host.AgentState, bool) {
		switch {
		case waiting && cur.Status != agent.StatusWaiting:
			// 沿用当前的：空闲时 Stop 带来的最后一条回复留着，手机的会话行不变空
			st := cur
			st.Status, st.Event, st.At = agent.StatusWaiting, "title", at
			return st, true
		case !waiting && cur.Status == agent.StatusWaiting && cur.Event == "title" && osc != agent.StatusWaiting:
			st := cur
			st.Status, st.Event, st.At = osc, eventOSC, at
			if osc == agent.StatusIdle {
				st.Event = eventOSCStopped
			}
			return keepWorking(st, cur), true
		}
		return cur, false
	})
	if ok {
		d.afterAgent(s, prev, next)
	}
}

func (s *session) setOSCLocked(name, status, msg string) (prev, prevMsg string) {
	if name == "" {
		prev, prevMsg = s.oscStatus, s.oscMsg
		s.osc, s.oscStatus, s.oscMsg, s.oscTurn, s.oscWorkingIgnored = "", "", "", false, false
		return prev, prevMsg
	}
	if s.osc == name && s.osc == s.agent {
		prev, prevMsg = s.oscStatus, s.oscMsg
	} else {
		// hook 或 daemon 注入已经开了一轮（如交接后或 --resume 屏幕就绪投递后首帧 OSC 才到）就保留 oscTurn
		s.oscAt = time.Now()
		s.oscTurn = s.oscTurn || s.Agent().Status == agent.StatusWorking
	}
	s.osc, s.oscStatus, s.oscMsg = name, status, msg
	return prev, prevMsg
}

// markOSCTurnBegun 标记 daemon 即将向终端注入正式输入（如讨论提示词或任务提醒），
// 放行紧随其后的 OSC 7501 working 信号，避免因 s.Inject 不更新人手 LastInput 而把本轮 working 误当冷启动抖动吞掉。
// 返回调用前的旧值，供注入失败时恢复。
func (s *session) markOSCTurnBegun() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	prev := s.oscTurn
	s.oscTurn = true
	s.mu.Unlock()
	return prev
}

func (s *session) restoreOSCTurn(prev bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.oscTurn = prev
	s.mu.Unlock()
}

// oscTurnBegunLocked 报告 7501 报的工作中能不能算数：没有 hooks 的 agent（Grok，posse 派的、没人键入也一样）只有 7501；
// 有 hooks 的、Codex 与 Antigravity 要等 hook 报过工作中，或者开始以 7501 为准之后有人往终端里输入过（Codex 与 Antigravity 冷启动时会先报短暂工作中）。
func (s *session) oscTurnBegunLocked() bool {
	// 看的是这家有没有 hooks，不是 session.hooked：posse 启动的 Grok 也记成 hooked，但永远等不到 hook；
	// Codex 与 Antigravity 不论带没带都这样，手动启动的要到第一个 hook 才记成带 hooks，没经同名脚本启动的根本没有
	needsTurn := s.agent == "codex" || s.agent == "antigravity" || s.hooked && agent.HasHooks(s.agent)
	return !needsTurn || s.oscTurn || s.LastInput().After(s.oscAt)
}

// oscActive 报告当前 agent 报过 7501。
func (s *session) oscActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.osc != "" && s.osc == s.agent
}

// preferOSC 是 hook 事件该记的状态：报过 7501 时工作中、空闲以 7501 为准。等待留给 hook（带着答题卡和审批，
// 手机要用），退出也照 hook。
func (s *session) preferOSC(status string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preferOSCLocked(status)
}

func (s *session) preferOSCLocked(status string) string {
	if s.osc == "" || s.osc != s.agent {
		return status
	}
	if status == agent.StatusWorking {
		s.oscTurn = true
	}
	// 还没开始一轮时 7501 报的工作中不算数（见 onProgramStatus），hook 照常
	if !s.oscTurnBegunLocked() {
		return status
	}
	switch status {
	case agent.StatusWorking, agent.StatusIdle:
		return s.oscStatus
	}
	return status
}
