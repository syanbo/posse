package daemon

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	maxSessionChatTasks = 64
	maxChatTaskCmdRunes = 600
)

// buildSessionChatTasks 合并会话日志增量扫描结果、实时 statusLine / Stop hook 快照与本终端派发的运行中 posse task worker，
// 与终端内 /tasks 口径一致：仅保留当前运行中的后台任务，防止已结束的普通超时命令与手动杀掉的任务残留挂屏。
func buildSessionChatTasks(s *session, ag, sid string, scanned []history.ChatTask, workers []store.Task) rpc.SessionChatTasksState {
	items := make([]rpc.SessionChatTask, 0, len(scanned)+len(workers))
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

	var cur host.AgentState
	var agySeen, clSeen bool
	var agySID, clSID string
	var agyAt, clAt time.Time
	var agyTaskCount, agyRunningSubs int
	var agySubs []antigravitySubagentInfo
	var clTasks []agent.BackgroundTask

	if s != nil {
		// 在同一 session.mu 临界区内读取终端状态与 statusLine/Hook 快照（遵循 session.mu -> Terminal.mu 锁序），防止跨锁撕裂。
		s.mu.Lock()
		if s.Terminal != nil {
			cur = s.Agent()
		}
		agySeen = s.agyStatuslineSeen
		agySID = s.agyStatuslineSID
		agyAt = s.agyStatuslineAt
		agyTaskCount = s.agyTaskCount
		agyRunningSubs = s.agyRunningSubagents
		agySubs = slices.Clone(s.agySubagents)
		clSeen = s.claudeBGTasksSeen
		clSID = s.claudeBGTasksSID
		clAt = s.claudeBGTasksAt
		clTasks = slices.Clone(s.claudeBGTasks)
		s.mu.Unlock()
	}

	agentMinRunning := 0
	switch ag {
	case "antigravity":
		if s != nil && agySeen && chatTaskSessionMatches(sid, agySID) {
			agyAtMs := agyAt.UnixMilli()
			reconcileBeforeMs := agyAt.Add(-antigravityStatuslineClearQuiet).UnixMilli()
			idleNoBG := cur.Status == agent.StatusIdle && !cur.BackgroundWait

			subStatusByID := make(map[string]string, len(agySubs))
			// 先对齐 statusLine 上报的 subagents 状态；仅当 statusLine 晚于日志终态时间时才保留其运行态。
			for _, sub := range agySubs {
				st := normalizeChatTaskStatus(sub.Status)
				if sub.ID == "" {
					continue
				}
				subStatusByID[sub.ID] = st
				if idx, ok := byID[sub.ID]; ok {
					if st == "running" {
						if items[idx].Status == "running" || (items[idx].EndedAtMs > 0 && agyAtMs > items[idx].EndedAtMs) {
							items[idx].Status = "running"
						}
					} else {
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

			// 仅对早于 statusLine 防抖窗口的任务执行收口；除了归零清场，也处理 /tasks 手动杀掉部分任务后计数下降的场景。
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
			} else {
				var oldNonSub []int
				for i := range items {
					if items[i].Status != "running" || items[i].Kind == "subagent" {
						continue
					}
					if items[i].StartedAtMs == 0 || items[i].StartedAtMs <= reconcileBeforeMs {
						oldNonSub = append(oldNonSub, i)
					}
				}
				if excess := len(oldNonSub) - agyTaskCount; excess > 0 {
					slices.SortStableFunc(oldNonSub, func(a, b int) int {
						if items[a].StartedAtMs != items[b].StartedAtMs {
							if items[a].StartedAtMs < items[b].StartedAtMs {
								return -1
							}
							return 1
						}
						return strings.Compare(items[a].ID, items[b].ID)
					})
					for _, idx := range oldNonSub[:excess] {
						items[idx].Status = "stopped"
						if items[idx].EndedAtMs == 0 && agyAtMs > 0 {
							items[idx].EndedAtMs = agyAtMs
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
			} else {
				var oldSubs []int
				for i := range items {
					if items[i].Status != "running" || items[i].Kind != "subagent" {
						continue
					}
					if items[i].StartedAtMs == 0 || items[i].StartedAtMs <= reconcileBeforeMs {
						oldSubs = append(oldSubs, i)
					}
				}
				if excess := len(oldSubs) - agyRunningSubs; excess > 0 {
					// 优先收口不在实时 subagents 运行列表中的旧子代理，再按最早启动顺序收口。
					slices.SortStableFunc(oldSubs, func(a, b int) int {
						aLive := subStatusByID[items[a].ID] == "running"
						bLive := subStatusByID[items[b].ID] == "running"
						if aLive != bLive {
							if !aLive {
								return -1
							}
							return 1
						}
						if items[a].StartedAtMs != items[b].StartedAtMs {
							if items[a].StartedAtMs < items[b].StartedAtMs {
								return -1
							}
							return 1
						}
						return strings.Compare(items[a].ID, items[b].ID)
					})
					for _, idx := range oldSubs[:excess] {
						items[idx].Status = "completed"
						if items[idx].EndedAtMs == 0 && agyAtMs > 0 {
							items[idx].EndedAtMs = agyAtMs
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
			agentMinRunning = max(runningNonSub, agyTaskCount) + max(runningSub, agyRunningSubs)
		}

	case "claude", "grok":
		if s != nil && clSeen && chatTaskSessionMatches(sid, clSID) {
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

	// 合并本会话派发出去且仍在运行的 posse task worker（跨全 Agent 生效）。
	workerRunning := 0
	for _, wt := range workers {
		if wt.Status != store.TaskRunning || strings.TrimSpace(wt.ID) == "" {
			continue
		}
		var startedAtMs int64
		if !wt.CreatedAt.IsZero() {
			startedAtMs = wt.CreatedAt.UnixMilli()
		}
		items = append(items, rpc.SessionChatTask{
			ID:          "worker:" + wt.ID,
			Kind:        "worker",
			Status:      "running",
			Command:     clipChatTaskField(formatWorkerChatTaskCommand(wt)),
			Description: clipChatTaskField(wt.ID),
			TerminalID:  wt.Worker,
			StartedAtMs: startedAtMs,
		})
		workerRunning++
	}

	return finalizeSessionChatTasks(items, agentMinRunning+workerRunning)
}

func formatWorkerChatTaskCommand(wt store.Task) string {
	title := cmp.Or(strings.TrimSpace(wt.Title), strings.TrimSpace(wt.Spec), wt.ID)
	meta := strings.TrimSpace(wt.Agent)
	if m := strings.TrimSpace(wt.Model); m != "" {
		if meta != "" {
			meta += " · " + m
		} else {
			meta = m
		}
	}
	if meta != "" && title != "" && meta != title {
		return meta + " · " + title
	}
	return cmp.Or(title, meta)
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
	// 与终端 /tasks 保持一致：只收录当前仍在运行中的后台任务与派发 worker，已结束的历史命令不留在列表中。
	active := make([]rpc.SessionChatTask, 0, len(items))
	for _, it := range items {
		if it.Status == "running" {
			active = append(active, it)
		}
	}
	slices.SortStableFunc(active, func(a, b rpc.SessionChatTask) int {
		if a.StartedAtMs != b.StartedAtMs {
			if a.StartedAtMs > b.StartedAtMs {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(active) > maxSessionChatTasks {
		active = active[:maxSessionChatTasks]
	}
	running := len(active)
	if minRunning > running {
		running = minRunning
	}
	if running == 0 {
		return rpc.SessionChatTasksState{}
	}
	return rpc.SessionChatTasksState{
		RunningCount: running,
		Items:        active,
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
	case "worker":
		return "worker"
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
