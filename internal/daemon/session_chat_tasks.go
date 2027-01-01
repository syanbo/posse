package daemon

import (
	"cmp"
	"context"
	"fmt"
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
	maxSessionChatTasks           = 64
	maxChatTaskCmdRunes           = 600
	chatTaskTreeMaxDepth          = 4
	chatTaskTreeMaxNodes          = 32
	chatTaskRecentWindow          = 10 * time.Minute
	sessionTaskScanTTL            = 750 * time.Millisecond
	workerTaskTreeCacheTTL        = time.Second
	maxWorkerTaskTreeCacheEntries = 128
)

type cachedWorkerTaskTree struct {
	version   uint64
	fetchedAt time.Time
	nodes     []workerTaskNode
}

type workerTaskNode struct {
	Task     store.Task
	ParentID string
	Depth    int
}

// sessionChatTasks 返回活跃终端的后台任务与多级派发树快照，供 session.chat.subscribe 与 discShow 共享。
// 内部通过 s.taskScanMu（锁序严格在 s.mu 外层）和短 TTL 缓存避免多端并发轮询重复扫盘。
func (d *Daemon) sessionChatTasks(ctx context.Context, s *session) rpc.SessionChatTasksState {
	return d.sessionChatTasksWithHint(ctx, s, "", "", "", nil)
}

func (d *Daemon) sessionChatTasksWithHint(ctx context.Context, s *session, hintAgent, hintSID, hintPath string, extraRootTaskIDs []string) rpc.SessionChatTasksState {
	now := time.Now()
	if s != nil && s.Running() {
		ag, sid, scanned := d.scanSessionChatTasksCached(ctx, s, hintAgent, hintSID, hintPath)
		nodes := d.collectWorkerTaskTree(ctx, s.ID, extraRootTaskIDs, now)
		return buildSessionChatTasksTree(s, ag, sid, scanned, nodes, now)
	}
	if len(extraRootTaskIDs) == 0 {
		return rpc.SessionChatTasksState{}
	}
	nodes := d.collectWorkerTaskTree(ctx, "", extraRootTaskIDs, now)
	return buildSessionChatTasksTree(nil, "", "", nil, nodes, now)
}

// scanSessionChatTasksCached 在 s.taskScanMu 保护下执行增量扫盘与 750ms TTL 缓存：
// 严格先短暂持 s.mu 读取会话元数据并释放，再执行文件系统 stat/read，绝不持 s.mu 做磁盘 I/O。
func (d *Daemon) scanSessionChatTasksCached(ctx context.Context, s *session, hintAgent, hintSID, hintPath string) (ag, sid string, scanned []history.ChatTask) {
	s.taskScanMu.Lock()
	defer s.taskScanMu.Unlock()

	curAg, curSID, curPath := d.terminalChatTarget(ctx, s, true)
	ag = cmp.Or(curAg, agent.NormalizeName(hintAgent))
	sid = cmp.Or(curSID, strings.TrimSpace(hintSID))
	tpath := cmp.Or(curPath, strings.TrimSpace(hintPath))
	if tpath == "" && ag != "" && sid != "" {
		tpath = history.TranscriptPathIn(d.agentDataHome(), ag, sid, "")
	}
	lastOut := s.LastOutput()
	stamp := chatContextStamp(tpath)
	now := time.Now()

	if ag == s.taskScanAgent && sid == s.taskScanSID && tpath == s.taskScanPath &&
		stamp == s.taskScanStamp && !s.taskScanAt.IsZero() &&
		lastOut.Equal(s.taskScanLastOut) && now.Sub(s.taskScanAt) < sessionTaskScanTTL {
		return ag, sid, slices.Clone(s.taskScanSnapshot)
	}

	if s.taskScanner == nil {
		s.taskScanner = history.NewChatTaskScanner(ag, tpath)
	} else if s.taskScanAgent != ag || (tpath != "" && s.taskScanner.Path() != tpath) || (tpath == "" && s.taskScanner.Path() != "") {
		s.taskScanner.Reset(ag, tpath)
	}
	if tpath != "" {
		_ = s.taskScanner.Sync(tpath)
	}
	snap := s.taskScanner.Snapshot()
	s.taskScanAgent = ag
	s.taskScanSID = sid
	s.taskScanPath = tpath
	s.taskScanStamp = stamp
	s.taskScanLastOut = lastOut
	s.taskScanAt = now
	s.taskScanSnapshot = snap
	return ag, sid, slices.Clone(snap)
}

// sessionChatTodos 在 s.taskScanMu 保护下轻量读取终端日志尾部最新任务清单（带 750ms TTL 缓存），供 discShow 与手机端会话流共享。
func (d *Daemon) sessionChatTodos(ctx context.Context, s *session) []history.TodoItem {
	return d.sessionChatTodosWithHint(ctx, s, "", "", "")
}

func (d *Daemon) sessionChatTodosWithHint(ctx context.Context, s *session, hintAgent, hintSID, hintPath string) []history.TodoItem {
	if s == nil || !s.Running() {
		return nil
	}
	s.taskScanMu.Lock()
	defer s.taskScanMu.Unlock()

	curAg, curSID, curPath := d.terminalChatTarget(ctx, s, true)
	ag := cmp.Or(curAg, agent.NormalizeName(hintAgent))
	sid := cmp.Or(curSID, strings.TrimSpace(hintSID))
	tpath := cmp.Or(curPath, strings.TrimSpace(hintPath))
	if tpath == "" && ag != "" && sid != "" {
		tpath = history.TranscriptPathIn(d.agentDataHome(), ag, sid, "")
	}
	if ag == "" || (sid == "" && tpath == "") {
		return nil
	}
	lastOut := s.LastOutput()
	stamp := chatContextStamp(tpath)
	now := time.Now()
	if tpath == s.todoScanPath && stamp == s.todoScanStamp && !s.todoScanAt.IsZero() &&
		lastOut.Equal(s.todoScanLastOut) && now.Sub(s.todoScanAt) < sessionTaskScanTTL {
		return slices.Clone(s.todoScanCache)
	}
	var todos []history.TodoItem
	if page, err := history.ReadChatTailBudget(ag, sid, tpath, 40, 0, history.ChatPageBudget{}); err == nil && len(page.Messages) > 0 {
		if got, ok := history.ExtractTodosFromMessages(page.Messages); ok {
			todos = got
		}
	}
	s.todoScanPath = tpath
	s.todoScanStamp = stamp
	s.todoScanLastOut = lastOut
	s.todoScanAt = now
	s.todoScanCache = todos
	return slices.Clone(todos)
}

// memberContextBrief 返回讨论成员的轻量上下文窗口占用摘要（不拉起子进程探针）：
// 存活 worker 走 s.taskScanMu 短 TTL 缓存；空闲回收无存活 worker 时回退读取 m.NativeTranscriptPath 尾部缓存。
func (d *Daemon) memberContextBrief(ctx context.Context, m store.Member, s *session) *rpc.SessionChatContextBrief {
	if s != nil && s.Running() {
		s.taskScanMu.Lock()
		defer s.taskScanMu.Unlock()

		ag, sid, tpath := d.terminalChatTarget(ctx, s, true)
		if ag == "" {
			return nil
		}
		s.mu.Lock()
		launchModel := strings.TrimSpace(s.model)
		reported := s.modelReported
		s.mu.Unlock()

		model := launchModel
		if !reported || model == "" {
			if repModel, _ := d.liveReportedModel(ag, s.ID); repModel != "" {
				norm := agent.NormalizeResumeModel(ag, repModel, "", nil)
				model = cmp.Or(norm.Name, repModel)
			}
		}
		if model == "" {
			model = strings.TrimSpace(m.Model)
		}
		resolvedPath := cmp.Or(tpath, history.TranscriptPathIn(d.agentDataHome(), ag, sid, s.Agent().TranscriptPath))
		lastOut := s.LastOutput()
		stamp := chatContextStamp(resolvedPath)
		if ag == "grok" {
			if gStamp := history.GrokSessionDBStamp(d.agentDataHome(), sid, resolvedPath); gStamp != "" {
				stamp = stamp + "|grok:" + gStamp
			}
		}
		if ag == "antigravity" {
			if memBD, memOK := s.antigravityReportedContext(sid); memOK {
				stamp = fmt.Sprintf("%s|agy:%d:%d:%d", stamp, memBD.Used, memBD.Window, memBD.Percent())
			}
		}
		now := time.Now()
		if resolvedPath == s.ctxBriefPath && stamp == s.ctxBriefStamp && !s.ctxBriefAt.IsZero() &&
			lastOut.Equal(s.ctxBriefLastOut) && now.Sub(s.ctxBriefAt) < sessionTaskScanTTL {
			return cloneContextBrief(s.ctxBriefCache)
		}
		if model == "" && resolvedPath != "" {
			if liveMeta := history.ReadSessionLiveMeta(ag, resolvedPath); liveMeta.Model != "" {
				model = liveMeta.Model
			}
		}
		brief := d.readLightweightContextBrief(ag, sid, resolvedPath, model, s)
		s.ctxBriefPath = resolvedPath
		s.ctxBriefStamp = stamp
		s.ctxBriefLastOut = lastOut
		s.ctxBriefAt = now
		s.ctxBriefCache = brief
		return cloneContextBrief(brief)
	}

	ag := agent.NormalizeName(cmp.Or(m.NativeAgent, m.Agent))
	sid := strings.TrimSpace(m.NativeSessionID)
	tpath := strings.TrimSpace(m.NativeTranscriptPath)
	if ag == "" || (sid == "" && tpath == "") {
		return nil
	}
	resolvedPath := cmp.Or(tpath, history.TranscriptPathIn(d.agentDataHome(), ag, sid, ""))
	if sid == "" && resolvedPath == "" {
		return nil
	}
	stamp := chatContextStamp(resolvedPath)
	if ag == "grok" {
		if gStamp := history.GrokSessionDBStamp(d.agentDataHome(), sid, resolvedPath); gStamp != "" {
			stamp = stamp + "|grok:" + gStamp
		}
	}
	now := time.Now()

	d.disc.memberCtxMu.Lock()
	if cached, ok := d.disc.memberCtxCache[m.ID]; ok && cached.path == resolvedPath && cached.stamp == stamp && now.Sub(cached.checkedAt) < discTraceLiveTTL {
		out := cloneContextBrief(cached.brief)
		d.disc.memberCtxMu.Unlock()
		return out
	}
	d.disc.memberCtxMu.Unlock()

	model := strings.TrimSpace(m.Model)
	if model == "" && resolvedPath != "" {
		if liveMeta := history.ReadSessionLiveMeta(ag, resolvedPath); liveMeta.Model != "" {
			model = liveMeta.Model
		}
	}
	brief := d.readLightweightContextBrief(ag, sid, resolvedPath, model, nil)

	d.disc.memberCtxMu.Lock()
	if d.disc.memberCtxCache == nil {
		d.disc.memberCtxCache = map[string]discMemberCtxCache{}
	}
	d.disc.memberCtxCache[m.ID] = discMemberCtxCache{
		path:      resolvedPath,
		stamp:     stamp,
		checkedAt: now,
		brief:     brief,
	}
	d.disc.memberCtxMu.Unlock()
	return cloneContextBrief(brief)
}

func (d *Daemon) readLightweightContextBrief(ag, sid, resolvedPath, model string, s *session) *rpc.SessionChatContextBrief {
	if sid == "" && resolvedPath == "" {
		return nil
	}
	c, ok := history.ReadReportedContext(d.cfg.Home, ag, sid, resolvedPath)
	if !ok && ag == "antigravity" && s != nil {
		if memBD, memOK := s.antigravityReportedContext(sid); memOK {
			c, ok = memBD.Context, true
		}
	}
	if !ok && ag == "grok" {
		if u, uok := history.ReadGrokContextUsage(d.agentDataHome(), sid, resolvedPath); uok {
			c, ok = u.Context, true
		}
	}
	if !ok && resolvedPath != "" {
		c, ok = history.ReadContext(ag, resolvedPath, model)
	}
	if !ok || (c.ReportedPercent == nil && c.Window <= 0 && c.Used <= 0) {
		return nil
	}
	var pct *int
	if v, hasPct := reconcileContextPercent(c); hasPct {
		pct = &v
	}
	return &rpc.SessionChatContextBrief{
		Known:     true,
		Used:      c.Used,
		Window:    c.Window,
		Percent:   pct,
		Model:     model,
		Agent:     ag,
		SessionID: sid,
	}
}

func cloneContextBrief(b *rpc.SessionChatContextBrief) *rpc.SessionChatContextBrief {
	if b == nil {
		return nil
	}
	cp := *b
	if b.Percent != nil {
		v := *b.Percent
		cp.Percent = &v
	}
	return &cp
}

func workerTaskTreeCacheKey(rootCoord string, extraRootTaskIDs []string) string {
	if len(extraRootTaskIDs) == 0 {
		return rootCoord
	}
	sorted := slices.Clone(extraRootTaskIDs)
	slices.Sort(sorted)
	return rootCoord + "\x00" + strings.Join(sorted, ",")
}

// collectWorkerTaskTree 以受控 BFS 展开派发树（批量 IN 查询命中 tasks_coordinator 索引）：
// 深度上限 4（Depth 0..3）、节点上限 32、visited 防环、保留运行中与 10 分钟内终态（done/failed/stopped）任务，
// 支持额外根任务 ID 集合并入 task_origins，确保主机器人 worker 休眠回收后子任务树仍可见。
// 内部按 taskVersion + 短 TTL 缓存结果，消除流式订阅高频重复 SQLite BFS 查询。
func (d *Daemon) collectWorkerTaskTree(ctx context.Context, rootCoord string, extraRootTaskIDs []string, now time.Time) []workerTaskNode {
	if d.store == nil || (rootCoord == "" && len(extraRootTaskIDs) == 0) {
		return nil
	}
	ver := d.taskVersion.Load()
	cacheKey := workerTaskTreeCacheKey(rootCoord, extraRootTaskIDs)
	d.workerTreeMu.Lock()
	if cached, ok := d.workerTreeCache[cacheKey]; ok && cached.version == ver {
		if delta := now.Sub(cached.fetchedAt); delta >= 0 && delta < workerTaskTreeCacheTTL {
			out := slices.Clone(cached.nodes)
			d.workerTreeMu.Unlock()
			return out
		}
	}
	d.workerTreeMu.Unlock()

	d.workerTreeDBQueries.Add(1)
	cutoff := now.Add(-chatTaskRecentWindow)
	visitedTask := map[string]bool{}
	visitedCoord := map[string]bool{}
	if rootCoord != "" {
		visitedCoord[rootCoord] = true
	}

	var allNodes []workerTaskNode
	var frontier []workerTaskNode

	addNode := func(t store.Task, parentID string, depth int) {
		if strings.TrimSpace(t.ID) == "" || visitedTask[t.ID] || len(allNodes) >= chatTaskTreeMaxNodes {
			return
		}
		visitedTask[t.ID] = true
		node := workerTaskNode{Task: t, ParentID: parentID, Depth: depth}
		allNodes = append(allNodes, node)
		frontier = append(frontier, node)
	}

	if rootCoord != "" {
		if ts, err := d.store.TasksByCoordinatorsRecentContext(ctx, []string{rootCoord}, cutoff); err == nil {
			for _, t := range ts {
				addNode(t, "", 0)
			}
		}
	}
	if len(extraRootTaskIDs) > 0 && len(allNodes) < chatTaskTreeMaxNodes {
		if ts, err := d.store.TasksByIDsRecentContext(ctx, extraRootTaskIDs, cutoff); err == nil {
			for _, t := range ts {
				addNode(t, "", 0)
			}
		}
	}

	for depth := 1; depth < chatTaskTreeMaxDepth && len(frontier) > 0 && len(allNodes) < chatTaskTreeMaxNodes; depth++ {
		coordIDs := make([]string, 0, len(frontier))
		parentByCoord := make(map[string]store.Task, len(frontier))
		for _, node := range frontier {
			w := strings.TrimSpace(node.Task.Worker)
			if w == "" || visitedCoord[w] {
				continue
			}
			if prev, exists := parentByCoord[w]; exists {
				// 同一终端先后跑过多个任务时优先挂到运行中或最新创建的父任务下。
				if prev.Status != store.TaskRunning && (node.Task.Status == store.TaskRunning || node.Task.CreatedAt.After(prev.CreatedAt)) {
					parentByCoord[w] = node.Task
				}
				continue
			}
			parentByCoord[w] = node.Task
			coordIDs = append(coordIDs, w)
		}
		if len(coordIDs) == 0 {
			break
		}
		for _, w := range coordIDs {
			visitedCoord[w] = true
		}
		children, err := d.store.TasksByCoordinatorsRecentContext(ctx, coordIDs, cutoff)
		if err != nil || len(children) == 0 {
			break
		}
		nextFrontier := make([]workerTaskNode, 0, len(children))
		for _, ct := range children {
			if strings.TrimSpace(ct.ID) == "" || visitedTask[ct.ID] || len(allNodes) >= chatTaskTreeMaxNodes {
				continue
			}
			parentTask, ok := parentByCoord[ct.Coordinator]
			if !ok {
				continue
			}
			visitedTask[ct.ID] = true
			node := workerTaskNode{
				Task:     ct,
				ParentID: "worker:" + parentTask.ID,
				Depth:    depth,
			}
			allNodes = append(allNodes, node)
			nextFrontier = append(nextFrontier, node)
		}
		frontier = nextFrontier
	}

	ordered := orderWorkerTreePreOrder(allNodes)
	d.workerTreeMu.Lock()
	if d.workerTreeCache == nil {
		d.workerTreeCache = make(map[string]cachedWorkerTaskTree)
	} else if len(d.workerTreeCache) >= maxWorkerTaskTreeCacheEntries {
		clear(d.workerTreeCache)
	}
	d.workerTreeCache[cacheKey] = cachedWorkerTaskTree{
		version:   ver,
		fetchedAt: now,
		nodes:     slices.Clone(ordered),
	}
	d.workerTreeMu.Unlock()
	return ordered
}

func orderWorkerTreePreOrder(nodes []workerTaskNode) []workerTaskNode {
	if len(nodes) <= 1 {
		return nodes
	}
	byID := make(map[string]workerTaskNode, len(nodes))
	for _, n := range nodes {
		byID["worker:"+n.Task.ID] = n
	}
	var roots []workerTaskNode
	children := make(map[string][]workerTaskNode, len(nodes))
	for _, n := range nodes {
		if n.ParentID == "" {
			roots = append(roots, n)
			continue
		}
		if _, ok := byID[n.ParentID]; !ok {
			roots = append(roots, n)
			continue
		}
		children[n.ParentID] = append(children[n.ParentID], n)
	}
	sortSiblings := func(list []workerTaskNode) {
		slices.SortStableFunc(list, func(a, b workerTaskNode) int {
			ar := a.Task.Status == store.TaskRunning
			br := b.Task.Status == store.TaskRunning
			if ar != br {
				if ar {
					return -1
				}
				return 1
			}
			if !a.Task.CreatedAt.Equal(b.Task.CreatedAt) {
				if a.Task.CreatedAt.After(b.Task.CreatedAt) {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Task.ID, b.Task.ID)
		})
	}
	sortSiblings(roots)
	for k := range children {
		sortSiblings(children[k])
	}
	out := make([]workerTaskNode, 0, len(nodes))
	emitted := make(map[string]bool, len(nodes))
	var visit func(n workerTaskNode)
	visit = func(n workerTaskNode) {
		key := "worker:" + n.Task.ID
		if emitted[key] {
			return
		}
		emitted[key] = true
		out = append(out, n)
		for _, ch := range children[key] {
			visit(ch)
		}
	}
	for _, r := range roots {
		visit(r)
	}
	// 兜底：避免极端情况下孤立环节点丢失。
	for _, n := range nodes {
		visit(n)
	}
	return out
}

// buildSessionChatTasks 兼容旧单层 worker 入参，内部统一委派给 buildSessionChatTasksTree。
func buildSessionChatTasks(s *session, ag, sid string, scanned []history.ChatTask, workers []store.Task) rpc.SessionChatTasksState {
	nodes := make([]workerTaskNode, 0, len(workers))
	for _, wt := range workers {
		nodes = append(nodes, workerTaskNode{Task: wt, Depth: 0})
	}
	return buildSessionChatTasksTree(s, ag, sid, scanned, nodes, time.Now())
}

// buildSessionChatTasksTree 合并会话日志增量扫描结果、实时 statusLine / Stop hook 快照与多级 posse task worker 树：
// - 非 worker 后台任务仅保留当前运行中项（与终端 /tasks 一致）；
// - 派发 worker 保留运行中以及最近 10 分钟内终态（done/failed/stopped）项，供前端展示结果与一键跳转；
// - RunningCount 始终只统计运行中任务数。
func buildSessionChatTasksTree(s *session, ag, sid string, scanned []history.ChatTask, workers []workerTaskNode, now time.Time) rpc.SessionChatTasksState {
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

	// 合并多级派发树中的 posse task worker（保留运行中与 10 分钟内 done/failed/stopped 终态）。
	cutoff := now.Add(-chatTaskRecentWindow)
	workerItems := make([]rpc.SessionChatTask, 0, len(workers))
	workerRunning := 0
	for _, node := range workers {
		wt := node.Task
		if strings.TrimSpace(wt.ID) == "" {
			continue
		}
		var status string
		switch wt.Status {
		case store.TaskRunning:
			status = "running"
		case store.TaskDone:
			if wt.EndedAt == nil || wt.EndedAt.Before(cutoff) {
				continue
			}
			status = "completed"
		case store.TaskFailed:
			if wt.EndedAt == nil || wt.EndedAt.Before(cutoff) {
				continue
			}
			status = "failed"
		case store.TaskStopped:
			if wt.EndedAt == nil || wt.EndedAt.Before(cutoff) {
				continue
			}
			status = "stopped"
		default:
			continue
		}
		var startedAtMs, endedAtMs int64
		if !wt.CreatedAt.IsZero() {
			startedAtMs = wt.CreatedAt.UnixMilli()
		}
		if wt.EndedAt != nil && !wt.EndedAt.IsZero() {
			endedAtMs = wt.EndedAt.UnixMilli()
		}
		workerItems = append(workerItems, rpc.SessionChatTask{
			ID:          "worker:" + wt.ID,
			Kind:        "worker",
			Status:      status,
			Command:     clipChatTaskField(formatWorkerChatTaskCommand(wt)),
			Description: clipChatTaskField(wt.ID),
			TerminalID:  wt.Worker,
			ParentID:    node.ParentID,
			Depth:       node.Depth,
			Agent:       agent.NormalizeName(wt.Agent),
			Summary:     clipChatTaskField(wt.Summary),
			Report:      strings.TrimSpace(wt.Report),
			StartedAtMs: startedAtMs,
			EndedAtMs:   endedAtMs,
		})
		if status == "running" {
			workerRunning++
		}
	}

	return finalizeSessionChatTasks(items, workerItems, agentMinRunning+workerRunning)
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

func finalizeSessionChatTasks(nonWorkerItems, workerItems []rpc.SessionChatTask, minRunning int) rpc.SessionChatTasksState {
	// 非 worker 任务与终端 /tasks 保持一致：只收录运行中项；派发 worker 保持前序树序并保留 10 分钟内终态项。
	activeNonWorker := make([]rpc.SessionChatTask, 0, len(nonWorkerItems))
	for _, it := range nonWorkerItems {
		if it.Status == "running" {
			activeNonWorker = append(activeNonWorker, it)
		}
	}
	slices.SortStableFunc(activeNonWorker, func(a, b rpc.SessionChatTask) int {
		if a.StartedAtMs != b.StartedAtMs {
			if a.StartedAtMs > b.StartedAtMs {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	combined := make([]rpc.SessionChatTask, 0, len(activeNonWorker)+len(workerItems))
	combined = append(combined, activeNonWorker...)
	combined = append(combined, workerItems...)
	if len(combined) > maxSessionChatTasks {
		combined = combined[:maxSessionChatTasks]
	}
	running := 0
	for _, it := range combined {
		if it.Status == "running" {
			running++
		}
	}
	if minRunning > running {
		running = minRunning
	}
	if running == 0 && len(combined) == 0 {
		return rpc.SessionChatTasksState{}
	}
	return rpc.SessionChatTasksState{
		RunningCount: running,
		Items:        combined,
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
