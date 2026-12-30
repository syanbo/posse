package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/nativechat"
	"posse/internal/rpc"
	"posse/internal/store"
)

// discProgress 是活跃执行（仅本机拥有）的实时进度，随 discussion.show 带出，不落盘、不推进讨论版本。
type discProgress struct {
	Phase          string `json:"phase,omitempty"`          // 屏幕状态行，如 "Puzzling… (1m 54s · ↓ 9.5k tokens)"
	Tool           string `json:"tool,omitempty"`           // hooks 上报的当前工具名
	ToolInput      string `json:"toolInput,omitempty"`      // 工具一行摘要
	Subagents      int    `json:"subagents,omitempty"`      // 后台子 agent 数量
	Events         int    `json:"events,omitempty"`         // 本轮已记录的过程事件数
	Draft          string `json:"draft,omitempty"`          // 原生会话模式本轮实时流式草稿
	Waiting        bool   `json:"waiting,omitempty"`        // worker 终端正处于非挂起权限审批的等待交互态
	WaitingMessage string `json:"waitingMessage,omitempty"` // 终端等待原因或提问摘要
}

type discStatusCache struct {
	lastOutput time.Time
	checkedAt  time.Time
	phase      string
}

type discTraceLiveCache struct {
	at    time.Time
	sum   store.ExecTraceSummary
	count int
}

type discTraceState struct {
	mu       sync.Mutex
	status   map[string]discStatusCache     // workerID → 屏幕状态行缓存
	liveRes  map[string]discTraceLiveCache  // execID → 进行中实时扫描缓存（1 秒）
	drafters map[string]*nativechat.Drafter // execID → 原生会话屏幕草稿提取器
}

const (
	discStatusThrottle = 500 * time.Millisecond
	discTraceLiveTTL   = time.Second
)

// discProgressFor 收集当前讨论里本机拥有的活跃轮次的实时进度。
func (d *Daemon) discProgressFor(xs []store.Execution) map[string]discProgress {
	var out map[string]discProgress
	for _, x := range xs {
		if !store.ExecActive(x.State) || !d.mine(x.Owner) || x.Worker == "" {
			continue
		}
		s := d.liveSession(x.Worker)
		if s == nil || !s.Running() {
			continue
		}
		a := s.Agent()
		// 首次拉起的 worker 可能在 BindWorker 时还没拿到 TranscriptPath，这里趁轮询顺手补记锚点路径
		if a.TranscriptPath != "" || a.SessionID != "" {
			d.ensureTracePath(x.ID, s.agentName(), a.SessionID, a.TranscriptPath)
		}
		var p discProgress
		p.Tool = a.ToolName
		p.ToolInput = trimOneLine(a.ToolInput, 80)
		p.Subagents = len(a.Subagents)
		p.Phase = d.cachedStatusLine(s)
		p.Draft = d.nativeDraftFor(x, s, a)
		if (x.State == store.ExecStarting || x.State == store.ExecRunning) && a.Status == agent.StatusWaiting && !d.perms.HasPending(x.Worker) {
			p.Waiting = true
			p.WaitingMessage = trimOneLine(waitingPromptSummary(a), 160)
		}
		if p.Tool == "" && p.Phase == "" && p.Subagents == 0 && p.Draft == "" && !p.Waiting {
			continue
		}
		if out == nil {
			out = map[string]discProgress{}
		}
		out[x.ID] = p
	}
	return out
}

// waitingPromptSummary 从终端等待态提取面向用户的简短提示：
// 优先展示 AskUserQuestion/AskQuestion/ask_user_question 的首条问题，其次展示 OSC 7501/Notification 附带的说明文案。
func waitingPromptSummary(a host.AgentState) string {
	if raw := strings.TrimSpace(a.Prompt); raw != "" {
		var q struct {
			Title     string `json:"title"`
			Questions []struct {
				Question string `json:"question"`
				Prompt   string `json:"prompt"`
				Header   string `json:"header"`
			} `json:"questions"`
			Approval struct {
				Tool    string `json:"tool"`
				Summary string `json:"summary"`
			} `json:"approval"`
		}
		if json.Unmarshal([]byte(raw), &q) == nil {
			for _, item := range q.Questions {
				txt := strings.TrimSpace(item.Question)
				if txt == "" {
					txt = strings.TrimSpace(item.Prompt)
				}
				if txt == "" {
					txt = strings.TrimSpace(item.Header)
				}
				if txt != "" {
					if len(q.Questions) > 1 {
						return txt + " (+" + strconv.Itoa(len(q.Questions)-1) + ")"
					}
					return txt
				}
			}
			if title := strings.TrimSpace(q.Title); title != "" {
				return title
			}
			if s := strings.TrimSpace(q.Approval.Summary); s != "" {
				if q.Approval.Tool != "" {
					return q.Approval.Tool + ": " + s
				}
				return s
			}
		}
	}
	msg := strings.TrimSpace(a.Message)
	if msg != "" && msg != a.ToolName {
		return msg
	}
	if a.ToolName != "" && strings.TrimSpace(a.ToolInput) != "" {
		return a.ToolName + ": " + strings.TrimSpace(a.ToolInput)
	}
	return msg
}

func (d *Daemon) cachedStatusLine(s *session) string {
	lastOut := s.LastOutput()
	now := time.Now()
	d.disc.trace.mu.Lock()
	if d.disc.trace.status == nil {
		d.disc.trace.status = map[string]discStatusCache{}
	}
	c, ok := d.disc.trace.status[s.ID]
	if ok && (c.lastOutput.Equal(lastOut) || now.Sub(c.checkedAt) < discStatusThrottle) {
		d.disc.trace.mu.Unlock()
		return c.phase
	}
	d.disc.trace.mu.Unlock()

	phase := agent.ParseStatusLine(s.Screen())

	d.disc.trace.mu.Lock()
	d.disc.trace.status[s.ID] = discStatusCache{lastOutput: lastOut, checkedAt: now, phase: phase}
	d.disc.trace.mu.Unlock()
	return phase
}

func trimOneLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func (d *Daemon) ensureTracePath(execID, agentName, sessionID, reported string) {
	if d.store == nil || execID == "" {
		return
	}
	t, err := d.store.ExecTrace(execID)
	if err == nil && t.TranscriptPath != "" {
		return
	}
	path := history.TranscriptPath(agentName, sessionID, reported)
	if path == "" && sessionID == "" {
		return
	}
	d.store.SaveExecTraceAnchor(execID, agentName, sessionID, path, t.StartOffset, time.Now())
}

// recordTraceStart 在一轮开始时记下会话文件与当前字节偏移：复用 worker 时精确定位本轮起点，新 worker 从 0 开始。
func (d *Daemon) recordTraceStart(execID, worker string, reuse bool) {
	d.recordTraceStartWithFallback(execID, worker, reuse, "", "", "")
}

func (d *Daemon) recordTraceStartWithFallback(execID, worker string, reuse bool, fallbackAgent, fallbackSID, fallbackPath string) {
	if d.store == nil || execID == "" {
		return
	}
	agentName, sessionID, reported := fallbackAgent, fallbackSID, fallbackPath
	if s := d.liveSession(worker); s != nil {
		a := s.Agent()
		if n := s.agentName(); n != "" {
			agentName = n
		}
		if a.SessionID != "" {
			sessionID = a.SessionID
		}
		if a.TranscriptPath != "" {
			reported = a.TranscriptPath
		}
	}
	path := history.TranscriptPath(agentName, sessionID, reported)
	var offset int64
	if reuse && path != "" {
		if db, sid, ok := history.OpenCodeSource(path); ok {
			offset = history.OpenCodeEndOffset(db, sid)
		} else if st, err := os.Stat(path); err == nil {
			offset = st.Size()
		}
	}
	d.store.SaveExecTraceAnchor(execID, agentName, sessionID, path, offset, time.Now())
}

// finalizeTraceAsync 在一轮结束（完成、失败、停止、中断）后异步扫描本轮偏移区间并固化精简摘要。
func (d *Daemon) finalizeTraceAsync(execID, worker string) {
	d.dropNativeDrafter(execID)
	if d.store == nil || execID == "" {
		return
	}
	var agentName, sessionID, reported, workDir string
	if s := d.liveSession(worker); s != nil {
		a := s.Agent()
		agentName, sessionID, reported, workDir = s.agentName(), a.SessionID, a.TranscriptPath, s.Dir
	}
	go func() {
		t, err := d.store.ExecTrace(execID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return
		}
		if agentName == "" {
			agentName = t.Agent
		}
		if sessionID == "" {
			sessionID = t.SessionID
		}
		if reported == "" {
			reported = t.TranscriptPath
		}
		if x, err := d.store.Execution(execID); err == nil {
			if agentName == "" {
				agentName = x.Agent
			}
			if workDir == "" {
				workDir = d.execWorkDir(x)
			}
		}
		path := history.TranscriptPath(agentName, sessionID, reported)
		if path == "" {
			return
		}
		sum, count, endOff, err := history.ScanTrace(agentName, sessionID, path, t.StartOffset, 0)
		if err != nil {
			return
		}
		stSum := toStoreTrace(sum, workDir)
		if err := d.store.FinalizeExecTrace(execID, agentName, sessionID, path, endOff, stSum, count, time.Now()); err == nil && traceHasDeliverable(stSum, count) {
			d.taskNotify()
		}
	}()
}

func (d *Daemon) execWorkDir(x store.Execution) string {
	if d.store == nil {
		return ""
	}
	wsID := x.WorkspaceID
	if wsID == "" && x.Discussion != "" {
		if disc, err := d.store.Discussion(x.Discussion); err == nil {
			wsID = disc.WorkspaceID
		}
	}
	if wsID != "" {
		if w, err := d.store.Workspace(wsID); err == nil && w.Path != "" {
			return w.Path
		}
	}
	if s := d.liveSession(x.Worker); s != nil {
		return s.Dir
	}
	return ""
}

func toStoreTrace(in history.TraceSummary, workDir string) store.ExecTraceSummary {
	out := store.ExecTraceSummary{
		Tools: in.Tools, Commands: in.Commands, Skills: in.Skills, MCP: in.MCP, Web: in.Web, Failed: in.Failed,
	}
	if len(in.Events) > 0 {
		out.Events = make([]store.ExecTraceEvent, len(in.Events))
		for i, e := range in.Events {
			out.Events[i] = store.ExecTraceEvent{
				At: e.At, Kind: e.Kind, Name: e.Name, Detail: e.Detail, Count: e.Count, Failed: e.Failed,
			}
		}
	}
	if len(in.Files) > 0 {
		seen := map[string]int{}
		cleanRoot := ""
		if workDir != "" {
			cleanRoot = evalPathSymlinks(workDir)
		}
		for _, f := range in.Files {
			rel, ok := normalizeExecTracePath(f.Path, cleanRoot)
			if !ok {
				continue
			}
			if idx, exists := seen[rel]; exists {
				out.Files[idx].Op = f.Op
				continue
			}
			seen[rel] = len(out.Files)
			out.Files = append(out.Files, store.ExecTraceFile{Path: rel, Op: f.Op})
		}
	}
	if len(in.Tests) > 0 {
		out.Tests = make([]store.ExecTraceTest, len(in.Tests))
		for i, t := range in.Tests {
			out.Tests[i] = store.ExecTraceTest{Command: t.Command, Status: t.Status}
		}
	}
	return out
}

func traceHasDeliverable(sum store.ExecTraceSummary, count int) bool {
	return count > 0 || len(sum.Files) > 0 || len(sum.Tests) > 0 ||
		sum.Tools > 0 || sum.Commands > 0 || sum.Skills > 0 || sum.MCP > 0 || sum.Web > 0 || sum.Failed > 0
}

// evalPathSymlinks 解析路径（含尚未创建或已删除文件的最近祖先目录）上的软链，
// 消除 macOS 下 /tmp 与 /private/tmp、/var 与 /private/var 等价前缀差异。
func evalPathSymlinks(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

// normalizeExecTracePath 仅保留可明确归属于本轮执行工作区的相对路径，过滤工作区外部与 .posse 内部文件。
func normalizeExecTracePath(raw, workDir string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", false
	}
	if filepath.IsAbs(p) {
		if workDir == "" {
			return "", false
		}
		rel, err := filepath.Rel(evalPathSymlinks(workDir), evalPathSymlinks(p))
		if err != nil {
			return "", false
		}
		p = rel
	} else {
		p = filepath.Clean(p)
	}
	p = filepath.ToSlash(p)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return "", false
	}
	if p == ".posse" || strings.HasPrefix(p, ".posse/") {
		return "", false
	}
	return p, true
}

// liveExecTrace 为进行中的本机执行提供带 1 秒热缓存的实时工具轨迹，供飞书进度卡与延迟升格复用。
func (d *Daemon) liveExecTrace(x store.Execution) (store.ExecTraceSummary, int, bool) {
	if d.store == nil || !d.mine(x.Owner) {
		return store.ExecTraceSummary{}, 0, false
	}
	now := time.Now()
	d.disc.trace.mu.Lock()
	if d.disc.trace.liveRes == nil {
		d.disc.trace.liveRes = map[string]discTraceLiveCache{}
	}
	if c, ok := d.disc.trace.liveRes[x.ID]; ok && now.Sub(c.at) < discTraceLiveTTL {
		d.disc.trace.mu.Unlock()
		return c.sum, c.count, true
	}
	d.disc.trace.mu.Unlock()

	t, err := d.store.ExecTrace(x.ID)
	if err != nil {
		// 锚点尚未落库时绝不按 StartOffset=0 扫整个会话文件，防止复用长会话把上一轮历史工具误算进本轮。
		return store.ExecTraceSummary{}, 0, false
	}
	if t.Finalized {
		return t.Summary, t.EventCount, true
	}
	agentName, sessionID, reported := cmpOr(t.Agent, x.Agent), t.SessionID, t.TranscriptPath
	if s := d.liveSession(x.Worker); s != nil {
		a := s.Agent()
		agentName = cmpOr(s.agentName(), agentName)
		sessionID = cmpOr(a.SessionID, sessionID)
		reported = cmpOr(a.TranscriptPath, reported)
	}
	path := history.TranscriptPath(agentName, sessionID, reported)
	if path == "" {
		return store.ExecTraceSummary{}, 0, false
	}
	sum, count, _, err := history.ScanTrace(agentName, sessionID, path, t.StartOffset, t.EndOffset)
	if err != nil {
		return store.ExecTraceSummary{}, 0, false
	}
	stSum := toStoreTrace(sum, d.execWorkDir(x))
	d.disc.trace.mu.Lock()
	d.disc.trace.liveRes[x.ID] = discTraceLiveCache{at: now, sum: stSum, count: count}
	d.disc.trace.mu.Unlock()
	return stSum, count, true
}

// discExecTrace 返回本机拥有的某轮执行的过程摘要（进行中按起始偏移实时增量扫，结束后读已固化的快照）。
func (d *Daemon) discExecTrace(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Execution string `json:"execution"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	x, err := d.execSel(p.Execution)
	if err != nil {
		return nil, err
	}
	if !d.mine(x.Owner) {
		return nil, rpc.Errorf(rpc.CodeConflict, "execution trace is only available on the agent's computer")
	}
	t, err := d.store.ExecTrace(x.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if t.Finalized {
		return t, nil
	}
	// 进行中或尚未固化：查 1 秒热缓存，未命中则按起始偏移实时扫描
	now := time.Now()
	d.disc.trace.mu.Lock()
	if d.disc.trace.liveRes == nil {
		d.disc.trace.liveRes = map[string]discTraceLiveCache{}
	}
	if c, ok := d.disc.trace.liveRes[x.ID]; ok && now.Sub(c.at) < discTraceLiveTTL {
		d.disc.trace.mu.Unlock()
		return store.ExecTrace{ExecID: x.ID, Agent: cmpOr(t.Agent, x.Agent), SessionID: t.SessionID, Summary: c.sum, EventCount: c.count}, nil
	}
	d.disc.trace.mu.Unlock()

	agentName, sessionID, reported := cmpOr(t.Agent, x.Agent), t.SessionID, t.TranscriptPath
	if s := d.liveSession(x.Worker); s != nil {
		a := s.Agent()
		agentName = cmpOr(s.agentName(), agentName)
		sessionID = cmpOr(a.SessionID, sessionID)
		reported = cmpOr(a.TranscriptPath, reported)
	}
	path := history.TranscriptPath(agentName, sessionID, reported)
	if path == "" {
		return store.ExecTrace{ExecID: x.ID, Agent: agentName, SessionID: sessionID}, nil
	}
	sum, count, endOff, err := history.ScanTrace(agentName, sessionID, path, t.StartOffset, t.EndOffset)
	if err != nil {
		return store.ExecTrace{ExecID: x.ID, Agent: agentName, SessionID: sessionID}, nil
	}
	stSum := toStoreTrace(sum, d.execWorkDir(x))
	if !store.ExecActive(x.State) && !store.ExecPending(x.State) {
		// 已经结束但还没固化过（如老轮次或异步未落盘）：顺手固化
		if err := d.store.FinalizeExecTrace(x.ID, agentName, sessionID, path, endOff, stSum, count, now); err == nil && traceHasDeliverable(stSum, count) {
			d.taskNotify()
		}
		return store.ExecTrace{ExecID: x.ID, Agent: agentName, SessionID: sessionID, Summary: stSum, EventCount: count, Finalized: true, UpdatedAt: now}, nil
	}
	d.disc.trace.mu.Lock()
	d.disc.trace.liveRes[x.ID] = discTraceLiveCache{at: now, sum: stSum, count: count}
	d.disc.trace.mu.Unlock()
	return store.ExecTrace{ExecID: x.ID, Agent: agentName, SessionID: sessionID, Summary: stSum, EventCount: count}, nil
}
