package daemon

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/chatfeed"
	"posse/internal/history"
	"posse/internal/nativechat"
	"posse/internal/rpc"
)

const (
	sessionChatDefaultLimit = 60
	sessionChatMaxLimit     = 400
	sessionChatMaxUnits     = 240
	sessionChatMaxBudgetRaw = 1600
	sessionChatPollInterval = 350 * time.Millisecond
	sessionChatPollMax      = 5 * time.Second
	sessionChatLiveThrottle = 250 * time.Millisecond
	sessionChatTickInterval = 10 * time.Second
	sessionChatWriteTimeout = 10 * time.Second
	sessionChatStopMaxWait  = 8 * time.Second
	sessionChatStopRetry    = 2500 * time.Millisecond
	sessionChatStopPoll     = 200 * time.Millisecond
)

// sessionChatWakeCoalesce 是桌面端 session.chat.subscribe 对高频 PTY 输出 wake 的突发合并防抖窗口；测试可调短。
var sessionChatWakeCoalesce = 100 * time.Millisecond

func clampChatPageBudget(units, maxRaw int, alignTurn bool) history.ChatPageBudget {
	if units <= 0 {
		return history.ChatPageBudget{}
	}
	if units > sessionChatMaxUnits {
		units = sessionChatMaxUnits
	}
	if maxRaw <= 0 {
		maxRaw = max(units*10, 400)
	}
	if maxRaw > sessionChatMaxBudgetRaw {
		maxRaw = sessionChatMaxBudgetRaw
	}
	return history.ChatPageBudget{
		Units:     units,
		StepCap:   history.DefaultChatStepCap,
		MaxRaw:    maxRaw,
		AlignTurn: alignTurn,
	}
}

// terminalChatSessionID 返回终端当前可用于对话流与发送校验的权威会话 ID（与手机端同源）：
// Antigravity 走前台进程唯一会话锁，其余 Agent 读当前 AgentState.SessionID。
func (d *Daemon) terminalChatSessionID(s *session) string {
	if s == nil || !s.Running() {
		return ""
	}
	switch s.agentName() {
	case "":
		return ""
	case "antigravity":
		return d.antigravityPresenceSessionID(s.Foreground())
	}
	return s.Agent().SessionID
}

// terminalQueueSessionID 返回终端用于排队元数据校验（enqueue/remove/resume）的归属会话 ID：
// Antigravity 运行前台工具子命令时前台不是自身，按 agentPg 会话锁并回退 AgentState.SessionID，避免误报 409。
func (d *Daemon) terminalQueueSessionID(s *session) string {
	if s == nil || !s.Running() {
		return ""
	}
	switch s.agentName() {
	case "":
		return ""
	case "antigravity":
		if sid := d.antigravityPresenceSessionID(s.Foreground()); sid != "" {
			return sid
		}
		s.mu.Lock()
		pg := s.agentPg
		s.mu.Unlock()
		if pg > 0 {
			if sid := d.antigravityPresenceSessionID(pg); sid != "" {
				return sid
			}
		}
		return s.Agent().SessionID
	}
	return s.Agent().SessionID
}

func (d *Daemon) terminalChatTarget(ctx context.Context, s *session, skipLookup bool) (agentName, sessionID, transcriptPath string) {
	if s == nil {
		return "", "", ""
	}
	ag := agent.NormalizeName(s.agentName())
	if ag == "" {
		return "", "", ""
	}
	st := s.Agent()
	var sid string
	if ag == "antigravity" {
		// 读路径优先取前台唯一会话锁；执行前台工具命令期间临时无锁时回退 st.SessionID，避免误报 no_agent_session。
		sid = d.antigravityPresenceSessionID(s.Foreground())
		if sid == "" {
			sid = st.SessionID
		}
		if sid != "" {
			if st.TranscriptPath != "" && st.SessionID == sid {
				return ag, sid, st.TranscriptPath
			}
			return ag, sid, history.AntigravityTranscriptPath(d.agentDataHome(), sid)
		}
		return ag, "", ""
	}
	sid = d.terminalChatSessionID(s)
	if sid == "" {
		sid = st.SessionID
	}
	tpath := st.TranscriptPath
	if st.SessionID != "" && sid != "" && st.SessionID != sid {
		tpath = ""
	}
	if tpath == "" && sid != "" && !skipLookup {
		tpath = history.TranscriptPathIn(d.agentDataHome(), ag, sid, "")
		if tpath == "" {
			if idx, err := d.historyIndex(); err == nil && idx != nil {
				qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
				hs, findErr := idx.FindAgentSession(qctx, ag, sid)
				cancel()
				if findErr == nil && hs.Path != "" {
					tpath = hs.Path
				}
			}
		}
	}
	return ag, sid, tpath
}

// sessionChatPage 提供纯分页会话消息读取：支持最新页、before 向上翻页以及 since 增量追平。
// 仅返回分页内容与偏移，不混合实时草稿/状态行/权限列表（实时态走 session.chat.subscribe）。
func (d *Daemon) sessionChatPage(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p rpc.SessionChatPageParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
	}
	s := d.liveSession(tid)
	if s == nil {
		return rpc.SessionChatPageResult{
			Terminal: tid,
			Unavailable: &rpc.SessionChatUnavailable{
				Code:    rpc.ChatUnavailableTerminalNotFound,
				Message: "terminal not found",
			},
		}, nil
	}
	ag, sid, tpath := d.terminalChatTarget(ctx, s, false)
	if ag == "" || (sid == "" && tpath == "") {
		return rpc.SessionChatPageResult{
			Terminal: tid,
			Agent:    ag,
			Unavailable: &rpc.SessionChatUnavailable{
				Code:    rpc.ChatUnavailableNoAgentSession,
				Message: "no active agent session for this terminal",
			},
		}, nil
	}
	if !slices.Contains(history.Agents, ag) {
		return rpc.SessionChatPageResult{
			Terminal:  tid,
			Agent:     ag,
			SessionID: sid,
			Unavailable: &rpc.SessionChatUnavailable{
				Code:    rpc.ChatUnavailableUnsupportedAgent,
				Message: "agent transcript is not supported",
			},
		}, nil
	}

	limit := p.Limit
	if limit <= 0 {
		limit = sessionChatDefaultLimit
	}
	if limit > sessionChatMaxLimit {
		limit = sessionChatMaxLimit
	}
	budget := clampChatPageBudget(p.Units, p.MaxRaw, p.AlignTurn)

	// 若请求携带 since 且未要求翻旧页，优先尝试行首增量追平；不可追平时回退整页最新消息并标记 Replaced=true。
	if p.Before <= 0 && p.Since > 0 {
		page, ok, err := history.ReadChatSince(ag, sid, tpath, p.Since, 2000, 32<<20)
		if err != nil {
			if errors.Is(err, history.ErrChatNotFound) {
				return rpc.SessionChatPageResult{
					Terminal:       tid,
					Agent:          ag,
					SessionID:      sid,
					TranscriptPath: tpath,
					Unavailable: &rpc.SessionChatUnavailable{
						Code:    rpc.ChatUnavailableTranscriptNotFound,
						Message: "transcript not found",
					},
				}, nil
			}
			return rpc.SessionChatPageResult{
				Terminal:       tid,
				Agent:          ag,
				SessionID:      sid,
				TranscriptPath: tpath,
				Unavailable: &rpc.SessionChatUnavailable{
					Code:    rpc.ChatUnavailableReadFailed,
					Message: err.Error(),
				},
			}, nil
		}
		if ok {
			d.signChatMessages(ag, sid, tpath, page.Messages)
			return rpc.SessionChatPageResult{
				Terminal:       tid,
				Agent:          ag,
				SessionID:      sid,
				TranscriptPath: tpath,
				Messages:       page.Messages,
				BeforeOffset:   page.BeforeOffset,
				EndOffset:      page.EndOffset,
				HasMore:        page.HasMore,
				Replaced:       false,
			}, nil
		}
		// 无法按偏移增量追平（例如偏移不对齐、OpenCode/Grok/zst 或 Antigravity 回退）：整页替换。
		tail, err := history.ReadChatTailBudget(ag, sid, tpath, limit, 0, budget)
		if err != nil {
			return sessionChatPageError(tid, ag, sid, tpath, err), nil
		}
		d.signChatMessages(ag, sid, tpath, tail.Messages)
		return rpc.SessionChatPageResult{
			Terminal:       tid,
			Agent:          ag,
			SessionID:      sid,
			TranscriptPath: tpath,
			Messages:       tail.Messages,
			BeforeOffset:   tail.BeforeOffset,
			EndOffset:      tail.EndOffset,
			HasMore:        tail.HasMore,
			Replaced:       true,
		}, nil
	}

	page, err := history.ReadChatTailBudget(ag, sid, tpath, limit, p.Before, budget)
	if err != nil {
		return sessionChatPageError(tid, ag, sid, tpath, err), nil
	}
	d.signChatMessages(ag, sid, tpath, page.Messages)
	return rpc.SessionChatPageResult{
		Terminal:       tid,
		Agent:          ag,
		SessionID:      sid,
		TranscriptPath: tpath,
		Messages:       page.Messages,
		BeforeOffset:   page.BeforeOffset,
		EndOffset:      page.EndOffset,
		HasMore:        page.HasMore,
	}, nil
}

func sessionChatPageError(tid, ag, sid, tpath string, err error) rpc.SessionChatPageResult {
	code := rpc.ChatUnavailableReadFailed
	if errors.Is(err, history.ErrChatNotFound) {
		code = rpc.ChatUnavailableTranscriptNotFound
	}
	return rpc.SessionChatPageResult{
		Terminal:       tid,
		Agent:          ag,
		SessionID:      sid,
		TranscriptPath: tpath,
		Unavailable: &rpc.SessionChatUnavailable{
			Code:    code,
			Message: err.Error(),
		},
	}
}

// sessionChatSubscribe 建立单个终端的实时增量会话流（NDJSON 行帧）：
// - 严格复用 attach.go 的 MF-2A-1 身份校验与 authorizeTerminalHistoryAccess 历史门禁；
// - 仅 controlled 身份可向 permissionHub 注册为桌面审批端；
// - 全部读盘、屏幕采样、锁读取与帧写出均严格在任何 daemon 锁之外执行，写帧带超时。
func (d *Daemon) sessionChatSubscribe(ctx context.Context, raw json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.subscribe"); err != nil {
		return err
	}
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return err
	}
	var p rpc.SessionChatSubscribeParams
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" {
		return rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
	}
	// MF-2A-1：免 SSH 多流 QUIC 直连及缺乏有效 PeerPID 的非本机连接严禁走 Desktop==nil 裸连。
	if p.Desktop == nil {
		_, isDirect := directPeerFingerprint(ctx)
		peerPID, hasPID := rpc.PeerPID(ctx)
		if isDirect || !hasPID || peerPID <= 0 {
			return rpc.Errorf(rpc.CodeReadOnly, "desktop identity is required for non-local session.chat.subscribe")
		}
	}

	// 校验桌面租约与只读/受控身份，并接入租约吊销通道（绝不在持锁期间执行 I/O）
	c := &d.desktop
	c.mu.Lock()
	c.expireLocked()
	if p.Desktop == nil && (c.owner != "" || len(c.concurrent) > 0) {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeReadOnly, "desktop control is held by another client")
	}
	if p.Desktop != nil && (p.Desktop.InstanceID != d.instanceID || p.Desktop.ClientID == "") {
		c.mu.Unlock()
		return rpc.Errorf(rpc.CodeConflict, "daemon instance changed; reconnect before subscribing")
	}
	legacy, sess := d.desktopSessionLocked(p.Desktop)
	controlled := p.Desktop == nil || legacy || sess != nil
	changed := c.changed
	if sess != nil {
		changed = sess.changed
	}
	var writer *desktopWriter
	if controlled {
		writer = &desktopWriter{close: func() { _ = conn.Close() }}
		if sess != nil {
			if sess.writers == nil {
				sess.writers = map[*desktopWriter]struct{}{}
			}
			sess.writers[writer] = struct{}{}
		} else {
			if c.writers == nil {
				c.writers = map[*desktopWriter]struct{}{}
			}
			c.writers[writer] = struct{}{}
		}
	}
	c.mu.Unlock()
	if writer != nil {
		defer func() {
			c.mu.Lock()
			if sess != nil {
				delete(sess.writers, writer)
			} else {
				delete(c.writers, writer)
			}
			c.mu.Unlock()
		}()
	}

	s := d.liveSession(tid)
	if s == nil {
		return rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
	}

	ag, sid, tpath := d.terminalChatTarget(ctx, s, false)
	rpc.WriteResult(conn, rpc.SessionChatSubscribeInit{
		Subscribed: true,
		Terminal:   tid,
		Agent:      ag,
		SessionID:  sid,
		ReadOnly:   !controlled,
	})
	_ = conn.SetWriteDeadline(time.Time{})

	// 监控对端断开，及时结束读盘循环避免泄漏 goroutine。
	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()

	// 仅 controlled 身份登记为桌面审批端（并在流关闭时自动注销，释放孤立审批等待）。
	if controlled {
		unregisterApprover := d.perms.RegisterChatApprover(tid)
		defer unregisterApprover()
	}
	permCh, unsubPerm := d.perms.SubscribeTerminal(tid)
	defer unsubPerm()

	writeFrame := func(frame rpc.SessionChatFrame) error {
		b, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		_ = conn.SetWriteDeadline(time.Now().Add(sessionChatWriteTimeout))
		_, err = conn.Write(b)
		return err
	}

	limit := p.Limit
	if limit <= 0 {
		limit = sessionChatDefaultLimit
	}
	if limit > sessionChatMaxLimit {
		limit = sessionChatMaxLimit
	}
	budget := clampChatPageBudget(p.Units, p.MaxRaw, p.AlignTurn)

	// 客户端若提供了目标 sessionId 且与当前终端实际 sessionId 不一致，立刻通知 session_changed 重载。
	if p.SessionID != "" && sid != "" && p.SessionID != sid {
		_ = writeFrame(rpc.SessionChatFrame{
			Type:           rpc.ChatFrameSessionChanged,
			SessionID:      sid,
			TranscriptPath: tpath,
		})
		return nil
	}

	follower := chatfeed.New(chatfeed.Config{
		Agent:          ag,
		SessionID:      sid,
		TranscriptPath: tpath,
		Limit:          limit,
		Budget:         budget,
		InitialFrom:    p.From,
		Poll:           sessionChatPollInterval,
		PollMax:        sessionChatPollMax,
	})

	drafter := nativechat.NewDrafter(ag)
	var (
		lastStatusLine string
		lastDraft      string
		lastDraftSent  bool
		lastLiveAt     time.Time
		liveRecheck    <-chan time.Time
		lastPermsJSON  string
		lastQueueJSON  string
		lastMetaJSON   string
		lastTodosJSON  string
		lastTasksJSON  string
		queueCh        <-chan struct{}
		lastTickAt     = time.Now()
		followedSID    = sid
		followedAgent  = ag
	)

	sendLive := func(cur *session) error {
		if cur == nil || !cur.Running() {
			if lastStatusLine != "" || (lastDraftSent && lastDraft != "") {
				lastStatusLine = ""
				lastDraft = ""
				lastDraftSent = false
				return writeFrame(rpc.SessionChatFrame{
					Type:      rpc.ChatFrameLive,
					DraftMode: "clear",
				})
			}
			return nil
		}
		if wait := sessionChatLiveThrottle - time.Since(lastLiveAt); wait > 0 {
			if liveRecheck == nil {
				liveRecheck = time.After(wait)
			}
			return nil
		}
		liveRecheck = nil
		lastLiveAt = time.Now()

		curAg := agent.NormalizeName(cur.agentName())
		var screen []string
		working := false
		if curAg == "antigravity" {
			if cur.Agent().Status == agent.StatusWorking && d.terminalChatSessionID(cur) == followedSID && followedSID != "" {
				screen = cur.Screen()
				working = cur.Agent().Status == agent.StatusWorking && d.terminalChatSessionID(cur) == followedSID
				if !working {
					screen = nil
				}
			}
		} else {
			screen = cur.Screen()
		}
		nextStatus := agent.ParseStatusLine(screen)
		nextDraft := lastDraft
		draftMode := ""
		draftPayload := ""
		draftChanged := false
		if drafter != nil {
			cols, _ := cur.Size()
			if curAg != "antigravity" {
				working = cur.Agent().Status == agent.StatusWorking || nextStatus != ""
			}
			if text, changed := drafter.Next(screen, cols, working); changed {
				draftChanged = true
				if text == "" {
					draftMode = "clear"
					draftPayload = ""
					lastDraftSent = false
				} else if lastDraftSent && lastDraft != "" && strings.HasPrefix(text, lastDraft) {
					draftMode = "append"
					draftPayload = text[len(lastDraft):]
					lastDraftSent = true
				} else {
					draftMode = "replace"
					draftPayload = text
					lastDraftSent = true
				}
				nextDraft = text
			}
		}
		statusChanged := nextStatus != lastStatusLine
		if !statusChanged && !draftChanged {
			return nil
		}
		lastStatusLine = nextStatus
		lastDraft = nextDraft
		return writeFrame(rpc.SessionChatFrame{
			Type:       rpc.ChatFrameLive,
			StatusLine: nextStatus,
			Draft:      draftPayload,
			DraftMode:  draftMode,
		})
	}

	sendPerms := func() error {
		pending := d.perms.AllPending(tid)
		out := make([]rpc.SessionChatPerm, 0, len(pending))
		for _, pr := range pending {
			out = append(out, rpc.SessionChatPerm{
				ID:                 pr.ID,
				TerminalID:         pr.TerminalID,
				Agent:              pr.Agent,
				Tool:               pr.Tool,
				Summary:            pr.Summary,
				FullCommand:        pr.FullCommand,
				Workspace:          pr.Workspace,
				BlockedSegments:    slices.Clone(pr.BlockedSegments),
				RuleLabel:          pr.RuleLabel,
				AllowRoundEligible: pr.AllowRoundEligible && !pr.RoundDangerous,
				CreatedAtMs:        pr.CreatedAt.UnixMilli(),
			})
		}
		sigBytes, _ := json.Marshal(out)
		sig := string(sigBytes)
		if sig == lastPermsJSON {
			return nil
		}
		lastPermsJSON = sig
		return writeFrame(rpc.SessionChatFrame{
			Type:        rpc.ChatFramePermissions,
			Permissions: out,
		})
	}

	sendQueue := func(cur *session) error {
		var q rpc.SessionChatQueueState
		if cur != nil {
			q, queueCh = cur.chatQueue.snapshotAndWatch()
		} else {
			queueCh = nil
		}
		sigBytes, _ := json.Marshal(q)
		sig := string(sigBytes)
		if sig == lastQueueJSON {
			return nil
		}
		lastQueueJSON = sig
		return writeFrame(rpc.SessionChatFrame{
			Type:  rpc.ChatFrameQueue,
			Queue: &q,
		})
	}

	sendMeta := func(cur *session) error {
		meta := d.buildSessionChatMeta(cur, followedAgent, followedSID, follower.Path())
		sigBytes, _ := json.Marshal(meta)
		sig := string(sigBytes)
		if sig == lastMetaJSON {
			return nil
		}
		lastMetaJSON = sig
		return writeFrame(rpc.SessionChatFrame{
			Type: rpc.ChatFrameMeta,
			Meta: &meta,
		})
	}

	sendTodosFrom := func(msgs []history.ChatMessage, clearIfAbsent bool) error {
		todos, ok := history.ExtractTodosFromMessages(msgs)
		if !ok {
			if !clearIfAbsent || lastTodosJSON == "" || lastTodosJSON == "[]" {
				return nil
			}
			todos = []history.TodoItem{}
		}
		sigBytes, _ := json.Marshal(todos)
		sig := string(sigBytes)
		if sig == lastTodosJSON {
			return nil
		}
		lastTodosJSON = sig
		return writeFrame(rpc.SessionChatFrame{
			Type:  rpc.ChatFrameTodos,
			Todos: todos,
		})
	}

	sendTasks := func(cur *session) error {
		if followedAgent == "" {
			return nil
		}
		tasks := d.sessionChatTasksWithHint(ctx, cur, followedAgent, followedSID, follower.Path(), nil)
		sigBytes, _ := json.Marshal(tasks)
		sig := string(sigBytes)
		// 仅对全新订阅（From <= 0）抑制首个空帧；断线/切标签续接（From > 0）必须下发空帧以清掉客户端缓存的旧任务。
		if p.From <= 0 && lastTasksJSON == "" && tasks.RunningCount == 0 && len(tasks.Items) == 0 {
			lastTasksJSON = sig
			return nil
		}
		if sig == lastTasksJSON {
			return nil
		}
		lastTasksJSON = sig
		return writeFrame(rpc.SessionChatFrame{
			Type:  rpc.ChatFrameTasks,
			Tasks: &tasks,
		})
	}

	// 握手后立刻发送首个 tick 帧，告知客户端服务端支持 tick 心跳与当前偏移。
	if err := writeFrame(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameTick,
		SessionID: followedSID,
		EndOffset: follower.Offset(),
	}); err != nil {
		return nil
	}

	// 客户端带 From > 0 续接时，Follower 不会重发首帧快照；此处读一次尾部初始化 Drafter 基准与既有 Todos。
	if p.From > 0 && followedAgent != "" && (followedSID != "" || follower.Path() != "") {
		if page, err := history.ReadChatTailBudget(followedAgent, followedSID, follower.Path(), limit, 0, budget); err == nil && len(page.Messages) > 0 {
			if drafter != nil {
				drafter.Note(page.Messages)
			}
			if err := sendTodosFrom(page.Messages, false); err != nil {
				return nil
			}
		}
	}

	var lastLookupFailAt time.Time
	var lastLookupSID string
	runTick := func() (time.Duration, bool) {
		cur := d.liveSession(tid)
		if cur == nil {
			_ = writeFrame(rpc.SessionChatFrame{
				Type: rpc.ChatFrameUnavailable,
				Unavailable: &rpc.SessionChatUnavailable{
					Code:    rpc.ChatUnavailableTerminalNotFound,
					Message: "terminal closed",
				},
			})
			return 0, false
		}
		// 先跳过磁盘 glob/SQLite 回退探测读轻量元信息；仅在尚未锁定路径且超过 1s 负缓存节流时才回退查找。
		curAg, curSID, curPath := d.terminalChatTarget(ctx, cur, true)
		if curPath == "" && curSID != "" && (curSID != followedSID || follower.Path() == "") {
			if curSID != lastLookupSID || time.Since(lastLookupFailAt) >= time.Second {
				curAg, curSID, curPath = d.terminalChatTarget(ctx, cur, false)
				if curPath == "" {
					lastLookupSID = curSID
					lastLookupFailAt = time.Now()
				} else {
					lastLookupSID = ""
					lastLookupFailAt = time.Time{}
				}
			}
		}
		// 同终端内切换会话、切换 Agent 或 Agent 退出回纯 shell（仅在 curAg 清空时触发，不误伤 Antigravity 前台工具子命令）
		if (curSID != "" && followedSID != "" && curSID != followedSID) ||
			(curAg != "" && followedAgent != "" && curAg != followedAgent) ||
			(followedAgent != "" && curAg == "") {
			_ = writeFrame(rpc.SessionChatFrame{
				Type:           rpc.ChatFrameSessionChanged,
				SessionID:      curSID,
				TranscriptPath: curPath,
			})
			return 0, false
		}
		if followedSID == "" && curSID != "" {
			followedSID = curSID
			followedAgent = curAg
			follower.ResetSession(curAg, curSID, curPath)
			drafter = nativechat.NewDrafter(curAg)
		} else if curPath != "" {
			follower.UpdateHint(curPath)
		}

		wait := sessionChatPollInterval
		if followedAgent != "" && (followedSID != "" || follower.Path() != "") {
			res := follower.Tick()
			wait = res.Wait
			switch res.Kind {
			case chatfeed.KindSnapshot:
				d.signChatMessages(followedAgent, followedSID, follower.Path(), res.Messages)
				if drafter != nil {
					drafter.Note(res.Messages)
				}
				if err := writeFrame(rpc.SessionChatFrame{
					Type:           rpc.ChatFrameSnapshot,
					SessionID:      followedSID,
					TranscriptPath: follower.Path(),
					Messages:       res.Messages,
					BeforeOffset:   res.BeforeOffset,
					EndOffset:      res.EndOffset,
					HasMore:        res.HasMore,
				}); err != nil {
					return 0, false
				}
				lastTickAt = time.Now()
				if err := sendTodosFrom(res.Messages, false); err != nil {
					return 0, false
				}
			case chatfeed.KindReplacement:
				d.signChatMessages(followedAgent, followedSID, follower.Path(), res.Messages)
				if drafter != nil {
					drafter.Note(res.Messages)
				}
				if err := writeFrame(rpc.SessionChatFrame{
					Type:           rpc.ChatFrameReplace,
					SessionID:      followedSID,
					TranscriptPath: follower.Path(),
					Messages:       res.Messages,
					BeforeOffset:   res.BeforeOffset,
					EndOffset:      res.EndOffset,
					HasMore:        res.HasMore,
				}); err != nil {
					return 0, false
				}
				lastTickAt = time.Now()
				if err := sendTodosFrom(res.Messages, true); err != nil {
					return 0, false
				}
			case chatfeed.KindAppended:
				d.signChatMessages(followedAgent, followedSID, follower.Path(), res.Messages)
				if drafter != nil {
					drafter.Note(res.Messages)
				}
				if err := writeFrame(rpc.SessionChatFrame{
					Type:      rpc.ChatFrameItems,
					SessionID: followedSID,
					Messages:  res.Messages,
					EndOffset: res.EndOffset,
				}); err != nil {
					return 0, false
				}
				lastTickAt = time.Now()
				if err := sendTodosFrom(res.Messages, false); err != nil {
					return 0, false
				}
			case chatfeed.KindError:
				if err := writeFrame(rpc.SessionChatFrame{
					Type:  rpc.ChatFrameError,
					Error: res.Err.Error(),
				}); err != nil {
					return 0, false
				}
			}
		}

		if err := sendLive(cur); err != nil {
			return 0, false
		}
		if err := sendPerms(); err != nil {
			return 0, false
		}
		if err := sendQueue(cur); err != nil {
			return 0, false
		}
		if err := sendMeta(cur); err != nil {
			return 0, false
		}
		if err := sendTasks(cur); err != nil {
			return 0, false
		}
		if time.Since(lastTickAt) >= sessionChatTickInterval {
			lastTickAt = time.Now()
			if err := writeFrame(rpc.SessionChatFrame{
				Type:      rpc.ChatFrameTick,
				SessionID: followedSID,
				EndOffset: follower.Offset(),
			}); err != nil {
				return 0, false
			}
		}
		return wait, true
	}

	var lastObservedStatus string
	var lastTickRun time.Time
	updateTickMeta := func() {
		lastTickRun = time.Now()
		if cur := d.liveSession(tid); cur != nil {
			lastObservedStatus = cur.Agent().Status
		} else {
			lastObservedStatus = ""
		}
	}

	wait, ok := runTick()
	if !ok {
		return nil
	}
	updateTickMeta()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var wakeTimer *time.Timer
	var wakeC <-chan time.Time
	stopWakeTimer := func() {
		if wakeTimer != nil {
			if !wakeTimer.Stop() {
				select {
				case <-wakeTimer.C:
				default:
				}
			}
			wakeTimer = nil
		}
		wakeC = nil
	}
	defer stopWakeTimer()
	exiting := d.exitDone()

	for {
		var wake <-chan struct{}
		// 突发合并窗口已挂定时器期间不再监听 cur.Changed()，避免高频 PTY 输出空转忙等。
		if wakeC == nil {
			if cur := d.liveSession(tid); cur != nil {
				wake = cur.Changed()
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-exiting:
			return nil
		case <-changed:
			return nil
		case <-peerClosed:
			return nil
		case <-permCh:
			if err := sendPerms(); err != nil {
				return nil
			}
		case <-queueCh:
			if err := sendQueue(d.liveSession(tid)); err != nil {
				return nil
			}
		case <-liveRecheck:
			liveRecheck = nil
			if err := sendLive(d.liveSession(tid)); err != nil {
				return nil
			}
		case <-wake:
			cur := d.liveSession(tid)
			statusChanged := cur == nil || cur.Agent().Status != lastObservedStatus
			coalesce := sessionChatWakeCoalesce
			sinceLast := time.Since(lastTickRun)
			// 终端关闭、状态切换（如发送后进入 working 或回合完成回到 idle）以及静默后首拍立即响应，
			// 同状态高频流式输出合并到短防抖窗口，消除高频重复扫盘与查库。
			if statusChanged || coalesce <= 0 || sinceLast >= coalesce {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				wait, ok = runTick()
				if !ok {
					return nil
				}
				updateTickMeta()
				timer.Reset(wait)
			} else {
				wakeTimer = time.NewTimer(coalesce - sinceLast)
				wakeC = wakeTimer.C
			}
		case <-wakeC:
			wakeTimer = nil
			wakeC = nil
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			wait, ok = runTick()
			if !ok {
				return nil
			}
			updateTickMeta()
			timer.Reset(wait)
		case <-timer.C:
			stopWakeTimer()
			wait, ok = runTick()
			if !ok {
				return nil
			}
			updateTickMeta()
			timer.Reset(wait)
		}
	}
}

func cloneSessionChatContext(c *rpc.SessionChatContext) *rpc.SessionChatContext {
	if c == nil {
		return nil
	}
	cp := *c
	if c.Percent != nil {
		v := *c.Percent
		cp.Percent = &v
	}
	return &cp
}

func reportedContextFileStamp(home, ag, sid string) string {
	if home == "" || sid == "" {
		return ""
	}
	key := ""
	switch ag {
	case "claude":
		key = sid
	case "antigravity":
		key = "antigravity:" + sid
	default:
		return ""
	}
	p := filepath.Join(home, "session-context", fmt.Sprintf("%x.json", sha256.Sum256([]byte(key))))
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}

func (d *Daemon) buildSessionChatMeta(s *session, ag, sid, tpath string) rpc.SessionChatMeta {
	if s == nil {
		return rpc.SessionChatMeta{Agent: ag, SessionID: sid}
	}
	st := s.Agent()
	s.mu.Lock()
	launchModel := strings.TrimSpace(s.model)
	launchEffort := strings.TrimSpace(s.effort)
	reported := s.modelReported
	s.mu.Unlock()

	resolvedPath := cmp.Or(tpath, history.TranscriptPathIn(d.agentDataHome(), ag, sid, st.TranscriptPath))
	hintModel := launchModel
	if !reported || hintModel == "" {
		if repModel, _ := d.liveReportedModel(ag, s.ID); repModel != "" {
			norm := agent.NormalizeResumeModel(ag, repModel, "", nil)
			hintModel = cmp.Or(norm.Name, repModel)
		}
	}

	// 按转录文件 mtime+size 与上下文旁路文件指纹缓存磁盘解析，避免流式输出高频重复扫盘。
	stamp := chatContextStamp(resolvedPath) + "|ag:" + ag + "|sid:" + sid
	if repStamp := reportedContextFileStamp(d.cfg.Home, ag, sid); repStamp != "" {
		stamp += "|rep:" + repStamp
	}
	if ag == "antigravity" {
		if memBD, memOK := s.antigravityReportedContext(sid); memOK {
			stamp += fmt.Sprintf("|agy:%d:%d:%d", memBD.Used, memBD.Window, memBD.Percent())
		}
	}
	if ag == "grok" {
		if gStamp := history.GrokSessionDBStamp(d.agentDataHome(), sid, resolvedPath); gStamp != "" {
			stamp += "|grok:" + gStamp
		}
	}

	var liveMeta history.SessionLiveMeta
	var ctxInfo *rpc.SessionChatContext
	cacheHit := false
	s.taskScanMu.Lock()
	if s.chatMetaValid && s.chatMetaPath == resolvedPath && s.chatMetaStamp == stamp && s.chatMetaModel == hintModel {
		liveMeta = s.chatMetaLive
		ctxInfo = cloneSessionChatContext(s.chatMetaCtx)
		cacheHit = true
	}
	if !cacheHit {
		d.chatMetaDiskReads.Add(1)
		liveMeta = history.ReadSessionLiveMeta(ag, resolvedPath)
		ctxModel := hintModel
		if ctxModel == "" {
			ctxModel = liveMeta.Model
		}
		if sid != "" || resolvedPath != "" {
			c, ok := history.ReadReportedContext(d.cfg.Home, ag, sid, resolvedPath)
			if !ok && ag == "antigravity" {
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
				c, ok = history.ReadContext(ag, resolvedPath, ctxModel)
			}
			if ok && (c.ReportedPercent != nil || c.Window > 0 || c.Used > 0) {
				var pct *int
				if v, hasPct := reconcileContextPercent(c); hasPct {
					pct = &v
				}
				ctxInfo = &rpc.SessionChatContext{
					Known:   true,
					Used:    c.Used,
					Window:  c.Window,
					Percent: pct,
				}
			}
		}
		s.chatMetaPath = resolvedPath
		s.chatMetaStamp = stamp
		s.chatMetaModel = hintModel
		s.chatMetaLive = liveMeta
		s.chatMetaCtx = cloneSessionChatContext(ctxInfo)
		s.chatMetaValid = true
	}
	s.taskScanMu.Unlock()

	model, effort, source := "", "", ""
	if reported && launchModel != "" {
		// 优先采用经 NormalizeResumeModel 归一化后的规范模型 ID（如 gemini-4-neon + xhigh），
		// 避免 agyReportModel 的展示串（如 "Gemini Neon (XHigh)"）与独立思考深度芯片重复并导致选择器无法命中。
		model, effort, source = launchModel, launchEffort, "reported"
	} else if repModel, repEffort := d.liveReportedModel(ag, s.ID); repModel != "" {
		norm := agent.NormalizeResumeModel(ag, repModel, repEffort, nil)
		model, effort, source = cmp.Or(norm.Name, repModel), cmp.Or(norm.Effort, repEffort), "reported"
	} else if liveMeta.Model != "" {
		model, effort, source = liveMeta.Model, liveMeta.Effort, "transcript"
	} else if launchModel != "" {
		model, effort, source = launchModel, launchEffort, "launch"
	}
	if effort == "" && liveMeta.Effort != "" {
		effort = liveMeta.Effort
	}
	if effort == "" && launchEffort != "" {
		effort = launchEffort
	}

	ps := d.inspectTerminalPermission(s)
	return rpc.SessionChatMeta{
		Agent:                ag,
		SessionID:            sid,
		Model:                model,
		ModelSource:          source,
		Effort:               effort,
		Status:               st.Status,
		Context:              ctxInfo,
		Bracketed:            s.BracketedPaste(),
		Permission:           ps.effective,
		PermissionLocked:     ps.locked,
		PermissionLockReason: ps.reason,
		CanDetachToWritable:  ps.canDetach,
		ObservedPermission:   liveMeta.PermissionMode,
	}
}

// sessionChatPending 核验终端底部输入框是否仍残留本次注入但未提交的文本（供乐观发送超时前复核）。
func (d *Daemon) sessionChatPending(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p rpc.SessionChatPendingParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" || strings.TrimSpace(p.Text) == "" {
		return rpc.SessionChatPendingResult{Pending: false}, nil
	}
	s := d.liveSession(tid)
	if s == nil || !s.Running() {
		return rpc.SessionChatPendingResult{Pending: false}, nil
	}
	ag := agent.NormalizeName(s.agentName())
	if !nativechat.SupportsPendingInput(ag) {
		return rpc.SessionChatPendingResult{Pending: false}, nil
	}
	screen := s.Screen()
	return rpc.SessionChatPendingResult{
		Pending: nativechat.PendingSubmittedInput(ag, screen, p.Text),
	}, nil
}

// sessionChatSend 处理桌面对话视图 Composer 的消息发送与控制键输入：
// - 拒绝托管终端子进程与非人工调用；
// - 始终使用 EncodeChatMessage 清洗控制字符并在非括号粘贴模式下拒绝多行文本；
// - 校验 expectedSessionId 并将其并入去重键，防 /clear 换会话时错发进新会话；
// - 支持 stopFirst（先发 Esc 轮询等待离开 working，上限 8s，再注入正文）。
func (d *Daemon) sessionChatSend(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.send"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p rpc.SessionChatSendParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
	}
	reqID := strings.TrimSpace(p.RequestID)
	if len(reqID) > agent.MaxSendRequestIDLen {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "requestId too long")
	}
	s := d.liveSession(tid)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
	}
	if err := d.mustRunning(s); err != nil {
		return nil, err
	}
	expectedSID := strings.TrimSpace(p.ExpectedSessionID)
	curSID := d.terminalChatSessionID(s)
	if expectedSID != "" && curSID != expectedSID {
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat before sending")
	}

	var keys []string
	appKeys := len(p.Keys) > 0 && s.CursorKeysApp()
	for _, k := range p.Keys {
		b, ok := keyBytes[strings.ToLower(k)]
		if !ok {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown key %q", k)
		}
		if appKeys {
			b = cursorKeysApp(b)
		}
		keys = append(keys, b)
	}

	policy := agent.SendPolicyFor(d.liveTerminalAgent(s))
	// 入队去重前先做纯控制字符与非 stopFirst 场景的多行预检，避免无效请求进入去重表或等待 8s stopFirst。
	if p.Text != "" {
		pre, err := policy.EncodeChatMessage(p.Text, p.StopFirst || s.BracketedPaste())
		if err != nil {
			if errors.Is(err, agent.ErrMultilineNoBracketedPaste) {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal does not support multiline paste in chat view; switch to terminal view or send a single line")
			}
			return nil, err
		}
		if len(pre) == 0 && len(keys) == 0 {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "message contains only stripped control characters")
		}
	}

	var claim *agent.SendDedupClaim
	if reqID != "" {
		dedupKey := reqID
		if expectedSID != "" {
			dedupKey = expectedSID + "\x00" + reqID
		}
		digest := agent.SendPayloadDigest(struct {
			Terminal          string
			Text              string
			Keys              []string
			Enter             bool
			StopFirst         bool
			ExpectedSessionID string
		}{s.ID, p.Text, p.Keys, p.Enter, p.StopFirst, expectedSID})
		var hit bool
		var err error
		claim, _, hit, err = d.sendDedup.Begin(ctx, s.ID, dedupKey, digest)
		if err != nil {
			if errors.Is(err, agent.ErrSendRequestConflict) {
				return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
			}
			return nil, err
		}
		if hit {
			return rpc.SessionChatSendResult{
				Terminal:     s.ID,
				Sent:         true,
				Deduplicated: true,
				SessionID:    curSID,
			}, nil
		}
		defer claim.Abort()
	}

	checkSession := func() error {
		if expectedSID != "" && d.terminalChatSessionID(s) != expectedSID {
			return rpc.Errorf(rpc.CodeConflict, "terminal session changed while sending")
		}
		return nil
	}

	// 手动下发中断键（Escape / Esc / Ctrl-C）时先暂停待发队列，避免中断刚落回 idle 就把排队消息误发出。
	bareStop := false
	if p.Text == "" && !p.Enter && len(p.Keys) > 0 {
		stopKey := strings.ToLower(policy.StopKeyName())
		for _, k := range p.Keys {
			lk := strings.ToLower(k)
			if lk == stopKey || lk == "escape" || lk == "esc" || lk == "ctrl-c" {
				bareStop = true
				s.chatQueue.pauseIfNonEmpty("stopped", "")
				break
			}
		}
	}

	// 普通消息发送与 stopFirst 须与队列自动出队/sendNow 互斥，防止并发交叉写 PTY；纯手动中断键不阻塞以便随时停下。
	var submittedAt time.Time
	if !bareStop {
		if !s.chatQueue.tryBeginInFlight() {
			return nil, rpc.Errorf(rpc.CodeBusy, "another message is currently sending")
		}
		defer func() {
			s.chatQueue.finishInFlight(submittedAt)
			if !submittedAt.IsZero() {
				d.maybeScheduleChatQueueDequeue(s)
			}
		}()
	}

	// stopFirst：参照 Alma StopForSend，先发当前 Agent 对应的中断键并等待退出 working（每隔 2.5s 重发，最多 3 次 / 上限 8s），再注入正文。
	if p.StopFirst && (s.Agent().Status == agent.StatusWorking || s.Agent().Status == agent.StatusWaiting) {
		if err := d.stopForChatSend(ctx, s, checkSession); err != nil {
			return nil, err
		}
	}

	// 在写 PTY 前记录派发时间戳，避免写入期间提前到达的 StatusWorking 落到 awaitBusyAfter 之前导致误锁。
	sendAt := time.Now()
	if err := d.deliverChatPayload(ctx, s, p.Text, keys, p.Enter, checkSession); err != nil {
		return nil, err
	}
	if p.Text != "" && p.Enter {
		submittedAt = sendAt
	}
	if claim != nil {
		claim.Commit(true)
	}
	return rpc.SessionChatSendResult{
		Terminal:  s.ID,
		Sent:      true,
		SessionID: d.terminalChatSessionID(s),
	}, nil
}

// deliverChatPayload 重新采样 BracketedPaste 并按当前 Agent 策略清洗编码后顺序写入 PTY 与控制键。
func (d *Daemon) deliverChatPayload(ctx context.Context, s *session, text string, keys []string, enter bool, checkSession func() error) error {
	policy := agent.SendPolicyFor(d.liveTerminalAgent(s))
	var payload []byte
	if text != "" {
		var err error
		payload, err = policy.EncodeChatMessage(text, s.BracketedPaste())
		if err != nil {
			if errors.Is(err, agent.ErrMultilineNoBracketedPaste) {
				return rpc.Errorf(rpc.CodeBadRequest, "terminal does not support multiline paste in chat view; switch to terminal view or send a single line")
			}
			return err
		}
		if len(payload) == 0 && len(keys) == 0 {
			return rpc.Errorf(rpc.CodeBadRequest, "message contains only stripped control characters")
		}
	}

	if len(payload) > 0 {
		if err := checkSession(); err != nil {
			return err
		}
		if err := s.SendContext(ctx, payload); err != nil {
			return err
		}
		d.noteTerminalUserInput(s, payload)
	}
	sendKeys := slices.Clone(keys)
	if enter {
		if len(payload) > 0 {
			if delay := policy.EnterDelayFor(text, agent.SendInput); delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				}
			}
		}
		sendKeys = append(sendKeys, "\r")
	}
	for i, k := range sendKeys {
		if i > 0 && policy.KeyGap > 0 {
			timer := time.NewTimer(policy.KeyGap)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		if err := checkSession(); err != nil {
			return err
		}
		if err := s.SendContext(ctx, []byte(k)); err != nil {
			return err
		}
		d.noteTerminalUserInput(s, []byte(k))
	}
	if len(payload) > 0 || len(sendKeys) > 0 {
		d.markScheduleRunReadByWorker(s.ID)
	}
	return nil
}

func (d *Daemon) stopForChatSend(ctx context.Context, s *session, checkSession func() error) error {
	deadline := time.Now().Add(sessionChatStopMaxWait)
	lastEsc := time.Time{}
	attempts := 0
	for {
		if err := checkSession(); err != nil {
			return err
		}
		st := s.Agent().Status
		if st != agent.StatusWorking && st != agent.StatusWaiting {
			return nil
		}
		now := time.Now()
		if !now.Before(deadline) {
			return nil
		}
		if attempts < 3 && (lastEsc.IsZero() || now.Sub(lastEsc) >= sessionChatStopRetry) {
			stopBytes := agent.SendPolicyFor(d.liveTerminalAgent(s)).StopKeyBytes()
			if err := s.SendContext(ctx, stopBytes); err != nil {
				return err
			}
			d.noteTerminalUserInput(s, stopBytes)
			lastEsc = now
			attempts++
		}
		wait := sessionChatStopPoll
		if rem := time.Until(deadline); rem < wait {
			wait = rem
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}
