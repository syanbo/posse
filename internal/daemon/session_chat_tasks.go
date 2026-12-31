package daemon

import (
	"cmp"
	"slices"
	"strings"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
)

const (
	maxSessionChatTasks = 64
	maxChatTaskCmdRunes = 600
)

// buildSessionChatTasks 合并会话日志增量扫描结果与实时 statusLine / Stop hook 快照，
// 防止手动 /tasks 杀进程或服务重启后残留僵尸运行态，同时确保运行中计数以实时信号为下界。
func buildSessionChatTasks(s *session, ag, sid string, scanned []history.ChatTask) rpc.SessionChatTasksState {
	items := make([]rpc.SessionChatTask, 0, len(scanned))
	byID := make(map[string]int, len(scanned))
	for _, t := range scanned {
		item := rpc.SessionChatTask{
			ID:          t.ID,
			Kind:        normalizeChatTaskKind(t.Kind),
			Status:      normalizeChatTaskStatus(t.Status),
			Command:     clipChatTaskField(t.Command),
			Description: clipChatTaskField(t.Description),
			StartedAtMs: t.StartedAtMs,
			EndedAtMs:   t.EndedAtMs,
		}
		if t.ExitCode != nil {
			code := *t.ExitCode
			item.ExitCode = &code
		}
		byID[item.ID] = len(items)
		items = append(items, item)
	}

	if s == nil {
		return finalizeSessionChatTasks(items, 0)
	}

	// 在同一 session.mu 临界区内读取终端状态与 statusLine/Hook 快照（遵循 session.mu -> Terminal.mu 锁序），防止跨锁撕裂。
	var cur host.AgentState
	s.mu.Lock()
	if s.Terminal != nil {
		cur = s.Agent()
	}
	agySeen := s.agyStatuslineSeen
	agySID := s.agyStatuslineSID
	agyAt := s.agyStatuslineAt
	agyTaskCount := s.agyTaskCount
	agyRunningSubs := s.agyRunningSubagents
	agySubs := slices.Clone(s.agySubagents)
	clSeen := s.claudeBGTasksSeen
	clSID := s.claudeBGTasksSID
	clAt := s.claudeBGTasksAt
	clTasks := slices.Clone(s.claudeBGTasks)
	s.mu.Unlock()

	minRunning := 0
	switch ag {
	case "antigravity":
		if agySeen && chatTaskSessionMatches(sid, agySID) {
			// 先对齐 statusLine 上报的 subagents 状态，日志已落盘终态时不让旧快照回退为 running。
			for _, sub := range agySubs {
				st := normalizeChatTaskStatus(sub.Status)
				if sub.ID != "" {
					if idx, ok := byID[sub.ID]; ok {
						if items[idx].Status == "running" || st != "running" {
							items[idx].Status = st
						}
						if items[idx].Description == "" && sub.Role != "" {
							items[idx].Description = clipChatTaskField(sub.Role)
						}
						if items[idx].Command == "" && sub.Role != "" {
							items[idx].Command = clipChatTaskField(sub.Role)
						}
					} else if st == "running" {
						byID[sub.ID] = len(items)
						items = append(items, rpc.SessionChatTask{
							ID:          sub.ID,
							Kind:        "subagent",
							Status:      "running",
							Command:     clipChatTaskField(cmp.Or(sub.Role, sub.ID)),
							Description: clipChatTaskField(sub.Role),
						})
					}
				}
			}
			// 仅对早于 statusLine 防抖窗口的任务执行清零收口；idleNoBG 也要求快照时间不早于任务启动时间，避免旧快照误杀新任务。
			agyAtMs := agyAt.UnixMilli()
			reconcileBeforeMs := agyAt.Add(-antigravityStatuslineClearQuiet).UnixMilli()
			idleNoBG := cur.Status == agent.StatusIdle && !cur.BackgroundWait
			if agyTaskCount == 0 {
				for i := range items {
					if items[i].Status != "running" || items[i].Kind == "subagent" {
						continue
					}
					started := items[i].StartedAtMs
					if started == 0 || started <= reconcileBeforeMs || (idleNoBG && agyAtMs >= started) {
						items[i].Status = "stopped"
						if items[i].EndedAtMs == 0 && agyAtMs > 0 {
							items[i].EndedAtMs = agyAtMs
						}
					}
				}
			}
			if agyRunningSubs == 0 {
				for i := range items {
					if items[i].Status != "running" || items[i].Kind != "subagent" {
						continue
					}
					started := items[i].StartedAtMs
					if started == 0 || started <= reconcileBeforeMs || (idleNoBG && agyAtMs >= started) {
						items[i].Status = "completed"
						if items[i].EndedAtMs == 0 && agyAtMs > 0 {
							items[i].EndedAtMs = agyAtMs
						}
					}
				}
			}
			runningNonSub, runningSub := 0, 0
			for _, it := range items {
				if it.Status != "running" {
					continue
				}
				if it.Kind == "subagent" {
					runningSub++
				} else {
					runningNonSub++
				}
			}
			minRunning = max(runningNonSub, agyTaskCount) + max(runningSub, agyRunningSubs)
		}

	case "claude", "grok":
		if clSeen && chatTaskSessionMatches(sid, clSID) {
			hookRunning := make(map[string]bool, len(clTasks))
			for _, ht := range clTasks {
				st := normalizeChatTaskStatus(ht.Status)
				kind := normalizeChatTaskKind(ht.Type)
				idx, ok := byID[ht.ID]
				// session_crons 固定带 "cron:" 前缀，而日志 CronCreate 落盘的是裸 ID；按裸 ID 关联同一条定时任务防重复。
				if !ok {
					if rawID, cut := strings.CutPrefix(ht.ID, "cron:"); cut {
						if cand, exists := byID[rawID]; exists && items[cand].Kind == "cron" {
							idx, ok = cand, true
						}
					}
				}
				if ok {
					if st == "running" {
						hookRunning[items[idx].ID] = true
					}
					// 日志已确认进入终态（如本轮中途结束或 Esc 中断）时，不用上一轮 Stop 的旧 running 复活它。
					if items[idx].Status == "running" || st != "running" {
						items[idx].Status = st
					}
					if items[idx].Kind == "" || items[idx].Kind == "unknown" {
						items[idx].Kind = kind
					}
					if items[idx].Command == "" {
						items[idx].Command = clipChatTaskField(cmp.Or(ht.Command, ht.Description))
					}
					if items[idx].Description == "" {
						items[idx].Description = clipChatTaskField(ht.Description)
					}
				} else {
					if st == "running" {
						hookRunning[ht.ID] = true
					}
					byID[ht.ID] = len(items)
					items = append(items, rpc.SessionChatTask{
						ID:          ht.ID,
						Kind:        kind,
						Status:      st,
						Command:     clipChatTaskField(cmp.Or(ht.Command, ht.Description, ht.ID)),
						Description: clipChatTaskField(ht.Description),
					})
				}
			}
			// 早于本次 Stop 快照启动但不在快照运行列表中的任务视为已停止。
			clAtMs := clAt.UnixMilli()
			for i := range items {
				if items[i].Status != "running" || hookRunning[items[i].ID] {
					continue
				}
				if items[i].StartedAtMs == 0 || items[i].StartedAtMs <= clAtMs {
					items[i].Status = "stopped"
					if items[i].EndedAtMs == 0 && clAtMs > 0 {
						items[i].EndedAtMs = clAtMs
					}
				}
			}
		}
	}

	return finalizeSessionChatTasks(items, minRunning)
}

// chatTaskSessionMatches 严格匹配会话 ID：禁止 sid 为空时误吞入非空旧会话快照。
func chatTaskSessionMatches(sid, snapSID string) bool {
	if sid == "" {
		return snapSID == ""
	}
	return snapSID == "" || snapSID == sid
}

func clipChatTaskField(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if len(s) <= maxChatTaskCmdRunes {
		return s
	}
	r := []rune(s)
	if len(r) > maxChatTaskCmdRunes {
		return string(r[:maxChatTaskCmdRunes]) + "…"
	}
	return s
}

func finalizeSessionChatTasks(items []rpc.SessionChatTask, minRunning int) rpc.SessionChatTasksState {
	slices.SortStableFunc(items, func(a, b rpc.SessionChatTask) int {
		ar := a.Status == "running"
		br := b.Status == "running"
		if ar != br {
			if ar {
				return -1
			}
			return 1
		}
		if a.StartedAtMs != b.StartedAtMs {
			if a.StartedAtMs > b.StartedAtMs {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(items) > maxSessionChatTasks {
		items = items[:maxSessionChatTasks]
	}
	running := 0
	for _, it := range items {
		if it.Status == "running" {
			running++
		}
	}
	if minRunning > running {
		running = minRunning
	}
	return rpc.SessionChatTasksState{
		RunningCount: running,
		Items:        items,
	}
}

func normalizeChatTaskKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "shell", "bash", "command":
		return "shell"
	case "daemon":
		return "daemon"
	case "cron", "schedule", "timer":
		return "cron"
	case "subagent", "agent", "teammate", "workflow":
		return "subagent"
	case "monitor":
		return "monitor"
	default:
		return "unknown"
	}
}

func normalizeChatTaskStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running", "in_progress", "pending", "active":
		return "running"
	case "failed", "error":
		return "failed"
	case "stopped", "killed", "cancelled", "canceled":
		return "stopped"
	default:
		return "completed"
	}
}
