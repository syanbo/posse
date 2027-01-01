package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/internal/store"
	"posse/internal/term"
)

const (
	chatContextCacheTTL       = 30 * time.Second
	claudeContextTimeout      = 12 * time.Second
	claudeContextStrictRetry  = 5 * time.Second
	claudeContextUsageRequest = `{"type":"control_request","request_id":"posse-ctx","request":{"subtype":"get_context_usage"}}` + "\n"
)

type cachedChatContext struct {
	key     string
	result  rpc.SessionChatContextResult
	expires time.Time
}

type inflightChatContext struct {
	done   chan struct{}
	cancel context.CancelFunc
	result rpc.SessionChatContextResult
}

type chatContextState struct {
	mu       sync.Mutex
	closed   bool
	cache    map[string]cachedChatContext
	inflight map[string]*inflightChatContext
}

func (d *Daemon) closeChatContext() {
	s := &d.chatCtx
	s.mu.Lock()
	s.closed = true
	for k, c := range s.inflight {
		c.cancel()
		delete(s.inflight, k)
	}
	s.mu.Unlock()
}

// sessionChatContext 返回活跃对话终端的上下文窗口构成明细：
//   - Claude 优先调用原生 `get_context_usage` 控制协议（带 `--no-session-persistence`，只读不修改会话文件），
//     拿回 Messages / System tools / System prompt / MCP tools / Skills / MCP server instructions / Memory files /
//     Autocompact buffer / Free space / Deferred 分项与可展开明细清单；失败时回退为真实已用/总窗口 + 本机清单。
//   - Codex / Antigravity / Grok / OpenCode 展示真实上报或会话文件已用/总窗口，以及本机实际加载的 MCP / 记忆文件 / 技能清单，
//     绝不编造细项 token 数值。
func (d *Daemon) sessionChatContext(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p rpc.SessionChatContextParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	discSel := strings.TrimSpace(p.Discussion)
	memSel := strings.TrimSpace(p.Member)
	if tid == "" && discSel == "" && memSel == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
	}
	var s *session
	if tid != "" {
		s = d.liveSession(tid)
		if s == nil && discSel == "" && memSel == "" {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
		}
	}

	var (
		cacheSlot    string
		ag           string
		sid          string
		cwd          string
		model        string
		resolvedPath string
		agyDir       string
		agyDirs      []string
		agyMemBD     history.ContextBreakdown
		agyMemOK     bool
	)
	if s == nil {
		// 机器人空闲回收无存活终端时，允许通过 discussion + member 回退解析成员原生会话日志。
		var m store.Member
		var err error
		if memSel != "" {
			m, err = d.memberSel(memSel)
			if err != nil {
				return nil, err
			}
			if discSel != "" {
				disc, derr := d.discussion(discSel)
				if derr != nil {
					return nil, derr
				}
				if m.Discussion != disc.Key {
					return nil, rpc.Errorf(rpc.CodeNotFound, "member %s not in discussion", m.ID)
				}
			}
		} else {
			disc, derr := d.discussion(discSel)
			if derr != nil {
				return nil, derr
			}
			targetID, terr := d.defaultDirectBotTarget(ctx, disc)
			if terr != nil {
				return nil, terr
			}
			if targetID == "" {
				return nil, rpc.Errorf(rpc.CodeNotFound, "member required for discussion %s", disc.Key)
			}
			m, err = d.memberSel(targetID)
			if err != nil {
				return nil, err
			}
		}
		if m.Worker != "" {
			if live := d.liveSession(m.Worker); live != nil && live.Running() {
				s = live
				tid = live.ID
			}
		}
		if s == nil {
			cacheSlot = "member:" + m.ID
			ag = agent.NormalizeName(cmp.Or(m.NativeAgent, m.Agent))
			sid = strings.TrimSpace(m.NativeSessionID)
			model = strings.TrimSpace(m.Model)
			cwd = strings.TrimSpace(m.NativeCWD)
			if cwd == "" && m.WorkspaceID != "" {
				if w, werr := d.store.Workspace(m.WorkspaceID); werr == nil {
					cwd = w.Path
				}
			}
			resolvedPath = cmp.Or(strings.TrimSpace(m.NativeTranscriptPath), history.TranscriptPathIn(d.agentDataHome(), ag, sid, ""))
			if resolvedPath == "" && sid != "" && ag != "" {
				if idx, ierr := d.historyIndex(); ierr == nil && idx != nil {
					qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
					hs, ferr := idx.FindAgentSession(qctx, ag, sid)
					cancel()
					if ferr == nil && hs.Path != "" {
						resolvedPath = hs.Path
					}
				}
			}
			if ag == "" || (sid == "" && resolvedPath == "") {
				return rpc.SessionChatContextResult{Terminal: tid, Agent: ag, SessionID: sid, Model: model}, nil
			}
			if model == "" && resolvedPath != "" {
				if liveMeta := history.ReadSessionLiveMeta(ag, resolvedPath); liveMeta.Model != "" {
					model = liveMeta.Model
				}
			}
		}
	}
	if s != nil {
		cacheSlot = tid
		var tpath string
		ag, sid, tpath = d.terminalChatTarget(ctx, s, false)
		if ag == "" {
			return rpc.SessionChatContextResult{Terminal: tid}, nil
		}
		var modelReported bool
		s.mu.Lock()
		cwd = cmp.Or(s.saved.cwd, s.Dir)
		model = s.model
		modelReported = s.modelReported
		agyDir = s.agyDir
		agyDirs = slices.Clone(s.agyDirs)
		s.mu.Unlock()
		if cwd == "" {
			if w, err := d.store.Workspace(s.WorkspaceID); err == nil {
				cwd = w.Path
			}
		}
		if !modelReported || model == "" {
			if repModel, _ := d.liveReportedModel(ag, s.ID); repModel != "" {
				norm := agent.NormalizeResumeModel(ag, repModel, "", nil)
				model = cmp.Or(norm.Name, repModel)
			}
		}
		resolvedPath = cmp.Or(tpath, history.TranscriptPathIn(d.agentDataHome(), ag, sid, s.Agent().TranscriptPath))
		if ag == "antigravity" {
			agyMemBD, agyMemOK = s.antigravityReportedContext(sid)
		}
	}
	stamp := chatContextStamp(resolvedPath)
	if ag == "grok" {
		if gStamp := history.GrokSessionDBStamp(d.agentDataHome(), sid, resolvedPath); gStamp != "" {
			stamp = stamp + "|grok:" + gStamp
		}
	}
	if agyMemOK {
		stamp = fmt.Sprintf("%s|agy:%d:%d:%d", stamp, agyMemBD.Used, agyMemBD.Window, agyMemBD.Percent())
	}
	live := s != nil && s.Running()
	cacheKey := fmt.Sprintf("%s|%t|%s|%s|%s", cacheSlot, live, ag, sid, stamp)

	return d.getOrComputeChatContext(ctx, cacheSlot, cacheKey, p.Refresh, func(fetchCtx context.Context) rpc.SessionChatContextResult {
		return d.computeSessionChatContext(fetchCtx, tid, live, ag, sid, cwd, resolvedPath, model, agyDir, agyDirs, agyMemBD, agyMemOK)
	})
}

// getOrComputeChatContext 为活跃终端、讨论成员与离线会话提供统一的短缓存与 singleflight 合并。
// refresh=true 仅跳过已落定缓存，仍复用同 key 正在执行中的 inflight 探针，防止并发刷出多棵 CLI 子进程树或覆盖取消句柄。
func (d *Daemon) getOrComputeChatContext(
	ctx context.Context,
	cacheSlot, cacheKey string,
	refresh bool,
	compute func(context.Context) rpc.SessionChatContextResult,
) (rpc.SessionChatContextResult, error) {
	d.chatCtx.mu.Lock()
	if !refresh {
		if cached, ok := d.chatCtx.cache[cacheSlot]; ok && cached.key == cacheKey && time.Now().Before(cached.expires) {
			res := cached.result
			d.chatCtx.mu.Unlock()
			return res, nil
		}
	}
	if call := d.chatCtx.inflight[cacheKey]; call != nil {
		d.chatCtx.mu.Unlock()
		select {
		case <-call.done:
			return call.result, nil
		case <-ctx.Done():
			return rpc.SessionChatContextResult{}, ctx.Err()
		}
	}
	if d.chatCtx.closed {
		d.chatCtx.mu.Unlock()
		return rpc.SessionChatContextResult{}, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down")
	}
	if d.chatCtx.inflight == nil {
		d.chatCtx.inflight = map[string]*inflightChatContext{}
	}
	fetchCtx, cancel := context.WithTimeout(context.Background(), claudeContextTimeout+claudeContextStrictRetry+2*time.Second)
	call := &inflightChatContext{done: make(chan struct{}), cancel: cancel}
	d.chatCtx.inflight[cacheKey] = call
	d.chatCtx.mu.Unlock()

	go func() {
		defer cancel()
		res := compute(fetchCtx)
		call.result = res
		close(call.done)

		d.chatCtx.mu.Lock()
		if d.chatCtx.inflight[cacheKey] == call {
			delete(d.chatCtx.inflight, cacheKey)
		}
		if !d.chatCtx.closed {
			if d.chatCtx.cache == nil {
				d.chatCtx.cache = map[string]cachedChatContext{}
			}
			d.chatCtx.cache[cacheSlot] = cachedChatContext{
				key:     cacheKey,
				result:  res,
				expires: time.Now().Add(chatContextCacheTTL),
			}
		}
		d.chatCtx.mu.Unlock()
	}()

	select {
	case <-call.done:
		return call.result, nil
	case <-ctx.Done():
		return rpc.SessionChatContextResult{}, ctx.Err()
	}
}

func chatContextStamp(path string) string {
	if path == "" {
		return ""
	}
	if db, _, ok := history.OpenCodeSource(path); ok {
		path = db
	}
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}

func (d *Daemon) computeSessionChatContext(ctx context.Context, tid string, live bool, ag, sid, cwd, transcriptPath, model, agyDir string, agyDirs []string, agyMemBD history.ContextBreakdown, agyMemOK bool) rpc.SessionChatContextResult {
	home := d.agentDataHome()
	// 仅在终端存活时允许调用 claude -p --resume 控制协议探针；离线成员回退直接走纯磁盘只读解析，避免拉起子进程与全量 MCP。
	if ag == "claude" && live {
		if res, ok := d.queryClaudeContextUsage(ctx, tid, sid, cwd, transcriptPath, home); ok {
			return res
		}
	}
	if ag == "grok" {
		if res, ok := d.buildGrokChatContext(ctx, tid, sid, cwd, transcriptPath, model, home, agyDir, agyDirs); ok {
			return res
		}
	}
	return d.buildFallbackChatContext(ctx, tid, ag, sid, cwd, transcriptPath, model, home, agyDir, agyDirs, agyMemBD, agyMemOK)
}

// buildGrokChatContext 从 Grok agent-host session.sqlite 最新根快照读取实时窗口占用与 8 项原生分类 token，
// 按 Grok 自动压缩阈值（默认 85%）计算预留与可用空间，并附带本机已启用 MCP / 记忆 / 技能折叠清单。
func (d *Daemon) buildGrokChatContext(ctx context.Context, tid, sid, cwd, transcriptPath, model, home, agyDir string, agyDirs []string) (rpc.SessionChatContextResult, bool) {
	u, ok := history.ReadGrokContextUsage(home, sid, transcriptPath)
	if !ok || u.Used <= 0 || u.Window <= 0 {
		return rpc.SessionChatContextResult{}, false
	}
	pct := u.Percent()
	out := rpc.SessionChatContextResult{
		Terminal:    tid,
		Agent:       "grok",
		SessionID:   sid,
		Model:       model,
		Known:       true,
		Detailed:    len(u.Categories) > 0,
		TotalTokens: u.Used,
		MaxTokens:   u.Window,
		Percent:     &pct,
	}
	pctPtr := func(tok int) *float64 {
		v := math.Round(float64(tok)*1000/float64(u.Window)) / 10
		return &v
	}

	if len(u.Categories) > 0 {
		order := map[string]int{
			"messages":                10,
			"summarized_conversation": 15,
			"system_tools":            20,
			"system_prompt":           30,
			"mcp_tools":               40,
			"skills":                  50,
			"rules":                   60,
			"custom_agents":           70,
		}
		for _, cat := range u.Categories {
			if cat.Tokens <= 0 {
				continue
			}
			id, name := mapGrokContextCategory(cat.ID, cat.Name)
			out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
				ID:      id,
				Name:    name,
				Tokens:  cat.Tokens,
				Percent: pctPtr(cat.Tokens),
				Kind:    "used",
			})
		}
		slices.SortStableFunc(out.Categories, func(a, b rpc.SessionChatContextCategory) int {
			ra := contextCategoryRank(a, order)
			rb := contextCategoryRank(b, order)
			if ra != rb {
				return cmp.Compare(ra, rb)
			}
			return cmp.Compare(b.Tokens, a.Tokens)
		})
	} else {
		out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
			ID:      "messages",
			Name:    "Messages",
			Tokens:  u.Used,
			Percent: pctPtr(u.Used),
			Kind:    "used",
		})
	}

	acPct := history.GrokAutoCompactThresholdPercent(home)
	if acPct > 0 && acPct < 100 {
		threshold := u.Window * acPct / 100
		buffer := max(0, u.Window-threshold)
		free := max(0, threshold-u.Used)
		out.AutoCompactEnabled = true
		out.AutoCompactThreshold = threshold
		out.AutoCompactRemaining = free
		if buffer > 0 {
			out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
				ID:      "autocompact_buffer",
				Name:    "Autocompact buffer",
				Tokens:  buffer,
				Percent: pctPtr(buffer),
				Kind:    "buffer",
			})
		}
		out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
			ID:      "free_space",
			Name:    "Free space",
			Tokens:  free,
			Percent: pctPtr(free),
			Kind:    "free",
		})
	} else {
		free := max(0, u.Window-u.Used)
		out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
			ID:      "free_space",
			Name:    "Free space",
			Tokens:  free,
			Percent: pctPtr(free),
			Kind:    "free",
		})
	}

	d.appendLocalContextSections(ctx, &out, "grok", home, cwd, agyDir, agyDirs)
	return out, true
}

func mapGrokContextCategory(rawID, rawName string) (id, name string) {
	switch strings.ToLower(strings.TrimSpace(rawID)) {
	case "conversation":
		return "messages", "Messages"
	case "summarized_conversation":
		return "summarized_conversation", "Summarized conversation"
	case "tools":
		return "system_tools", "System tools"
	case "system_prompt":
		return "system_prompt", "System prompt"
	case "mcp":
		return "mcp_tools", "MCP tools"
	case "skills":
		return "skills", "Skills"
	case "rules":
		return "rules", "Rules"
	case "subagents":
		return "custom_agents", "Custom agents"
	default:
		return normalizeContextCategoryID(rawID, rawName, false), cmp.Or(strings.TrimSpace(rawName), strings.TrimSpace(rawID))
	}
}

// reconcileContextPercent 统一上下文百分比口径：当上游同时给出 used、window 与 reportedPercent，
// 但 reportedPercent 因混入未公开预留开销而与 used/window 偏差超过 1 个百分点时（如 Antigravity），
// 改用 used/window 的真实占比，避免顶部「已用 6%」与分项「2.0% + 可用空间 98.0%」互相矛盾。
func reconcileContextPercent(c history.Context) (int, bool) {
	if c.Window > 0 && c.Used > 0 {
		calc := float64(c.Used) * 100 / float64(c.Window)
		if c.ReportedPercent != nil && math.Abs(*c.ReportedPercent-calc) <= 1.0 {
			return c.Percent(), true
		}
		return min(100, (c.Used*100+c.Window/2)/c.Window), true
	}
	if c.ReportedPercent != nil || c.Window > 0 {
		return c.Percent(), true
	}
	return 0, false
}

func (d *Daemon) queryClaudeContextUsage(ctx context.Context, tid, sid, cwd, transcriptPath, home string) (rpc.SessionChatContextResult, bool) {
	d.agents.mu.Lock()
	path := d.agents.path
	d.agents.mu.Unlock()
	if path == "" {
		path = os.Getenv("PATH")
	}
	exe := agent.LookPathAfter(agent.Command["claude"], path, agent.ShimDir(d.cfg.Home))
	if exe == "" {
		return rpc.SessionChatContextResult{}, false
	}

	canResume := sid != "" && transcriptPath != ""
	if canResume {
		if fi, err := os.Stat(transcriptPath); err != nil || fi.Size() == 0 {
			canResume = false
		}
	}
	buildArgs := func(strictMCP bool) []string {
		args := []string{"-p", "--no-session-persistence", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
		if canResume {
			args = append(args, "--resume", sid)
		}
		if strictMCP {
			args = append(args, "--strict-mcp-config")
		}
		args = append(args, "--settings", `{"disableAllHooks":true}`)
		return args
	}

	run := func(timeout time.Duration, strictMCP bool) (string, string, error) {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return runContextCmd(rctx, exe, buildArgs(strictMCP), cwd, path, home, claudeContextUsageRequest)
	}

	out, stderr, err := run(claudeContextTimeout, false)
	if err == nil {
		if res, ok := ParseClaudeContextUsage(out); ok {
			res.Terminal = tid
			res.Agent = "claude"
			if res.SessionID == "" {
				res.SessionID = sid
			}
			return res, true
		}
	}
	// 全量 MCP 初始化超时或失败时，退回 --strict-mcp-config 快速重试一次，避免单个慢 MCP 拖垮整个上下文面板。
	if ctx.Err() == nil && !strings.Contains(stderr+"\n"+out, agent.ClaudeEnterpriseMCPRefusal) {
		out2, _, err2 := run(claudeContextStrictRetry, true)
		if err2 == nil {
			if res, ok := ParseClaudeContextUsage(out2); ok {
				res.Terminal = tid
				res.Agent = "claude"
				if res.SessionID == "" {
					res.SessionID = sid
				}
				return res, true
			}
		}
	}
	return rpc.SessionChatContextResult{}, false
}

func runContextCmd(ctx context.Context, exe string, args []string, cwd, path, home, stdin string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if cwd != "" {
		if fi, statErr := os.Stat(cwd); statErr == nil && fi.IsDir() {
			cmd.Dir = cwd
		}
	}
	if cmd.Dir == "" {
		cmd.Dir = os.TempDir()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
	env := term.Environ(nil)
	if path != "" {
		env = setEnvVar(env, "PATH", path)
	}
	if home != "" {
		env = setEnvVar(env, "HOME", home)
	}
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	if cmd.Process != nil && (ctx.Err() != nil || err != nil) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return outBuf.String(), errBuf.String(), ctx.Err()
	}
	return outBuf.String(), errBuf.String(), err
}

// ParseClaudeContextUsage 解析 Claude Code `get_context_usage` 控制协议输出，映射为统一分项结构与可展开清单。
func ParseClaudeContextUsage(stdout string) (rpc.SessionChatContextResult, bool) {
	type rawCategory struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Tokens     int    `json:"tokens"`
		Kind       string `json:"kind"`
		IsDeferred bool   `json:"isDeferred"`
	}
	type rawMemory struct {
		Path   string `json:"path"`
		Type   string `json:"type"`
		Tokens int    `json:"tokens"`
	}
	type rawMCPTool struct {
		Name       string `json:"name"`
		ServerName string `json:"serverName"`
		Tokens     int    `json:"tokens"`
		IsLoaded   *bool  `json:"isLoaded"`
		IsDeferred bool   `json:"isDeferred"`
		Deferred   bool   `json:"deferred"`
	}
	type rawMCPInstruction struct {
		ServerName string `json:"serverName"`
		Name       string `json:"name"`
		Tokens     int    `json:"tokens"`
	}
	type rawSkill struct {
		Name   string `json:"name"`
		Source string `json:"source"`
		Path   string `json:"path"`
		Tokens int    `json:"tokens"`
	}
	type rawAgent struct {
		Name      string `json:"name"`
		AgentType string `json:"agentType"`
		Source    string `json:"source"`
		Tokens    int    `json:"tokens"`
	}
	type rawDeferredBuiltin struct {
		Name   string `json:"name"`
		Tokens int    `json:"tokens"`
	}
	type rawResp struct {
		Categories           []rawCategory        `json:"categories"`
		TotalTokens          int                  `json:"totalTokens"`
		MaxTokens            int                  `json:"maxTokens"`
		RawMaxTokens         int                  `json:"rawMaxTokens"`
		Percentage           *float64             `json:"percentage"`
		Model                string               `json:"model"`
		AutoCompactThreshold int                  `json:"autoCompactThreshold"`
		IsAutoCompactEnabled bool                 `json:"isAutoCompactEnabled"`
		MemoryFiles          []rawMemory          `json:"memoryFiles"`
		MCPTools             []rawMCPTool         `json:"mcpTools"`
		MCPInstructions      []rawMCPInstruction  `json:"mcpInstructions"`
		Agents               []rawAgent           `json:"agents"`
		DeferredBuiltinTools []rawDeferredBuiltin `json:"deferredBuiltinTools"`
		Skills               *struct {
			TotalSkills      int        `json:"totalSkills"`
			IncludedSkills   int        `json:"includedSkills"`
			Tokens           int        `json:"tokens"`
			SkillFrontmatter []rawSkill `json:"skillFrontmatter"`
		} `json:"skills"`
	}

	var parsed *rawResp
	for _, rawLine := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"control_response"`) {
			continue
		}
		var env struct {
			Type     string `json:"type"`
			Response struct {
				Subtype  string   `json:"subtype"`
				Response *rawResp `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &env) != nil {
			continue
		}
		if env.Type == "control_response" && env.Response.Subtype == "success" && env.Response.Response != nil {
			parsed = env.Response.Response
			break
		}
	}
	if parsed == nil || (parsed.MaxTokens <= 0 && parsed.TotalTokens <= 0 && len(parsed.Categories) == 0) {
		return rpc.SessionChatContextResult{}, false
	}

	maxTok := parsed.MaxTokens
	if maxTok <= 0 {
		maxTok = parsed.RawMaxTokens
	}
	var pct *int
	if parsed.Percentage != nil {
		v := min(100, max(0, int(math.Round(*parsed.Percentage))))
		pct = &v
	} else if maxTok > 0 {
		v := min(100, (parsed.TotalTokens*100+maxTok/2)/maxTok)
		pct = &v
	}

	out := rpc.SessionChatContextResult{
		Known:                true,
		Detailed:             true,
		Model:                strings.TrimSpace(parsed.Model),
		TotalTokens:          parsed.TotalTokens,
		MaxTokens:            maxTok,
		Percent:              pct,
		AutoCompactEnabled:   parsed.IsAutoCompactEnabled,
		AutoCompactThreshold: parsed.AutoCompactThreshold,
	}
	if parsed.IsAutoCompactEnabled && parsed.AutoCompactThreshold > 0 {
		out.AutoCompactRemaining = max(0, parsed.AutoCompactThreshold-parsed.TotalTokens)
	}

	// 统一归一化分类 ID 与展示顺序（Messages 在最前，其余按使用项 → 预留/空闲 → 延迟加载项分组）。
	order := map[string]int{
		"messages":              10,
		"system_tools":          20,
		"system_prompt":         30,
		"mcp_tools":             40,
		"skills":                50,
		"mcp_instructions":      60,
		"memory_files":          70,
		"custom_agents":         80,
		"slash_commands":        85,
		"autocompact_buffer":    200,
		"free_space":            210,
		"mcp_tools_deferred":    300,
		"system_tools_deferred": 310,
	}
	for _, cat := range parsed.Categories {
		id := normalizeContextCategoryID(cat.ID, cat.Name, cat.IsDeferred)
		kind := strings.ToLower(strings.TrimSpace(cat.Kind))
		if cat.IsDeferred || strings.HasSuffix(id, "_deferred") {
			kind = "deferred"
		} else if kind == "" {
			switch id {
			case "autocompact_buffer":
				kind = "buffer"
			case "free_space":
				kind = "free"
			default:
				kind = "used"
			}
		}
		if cat.Tokens <= 0 && kind != "free" {
			continue
		}
		var catPct *float64
		if kind != "deferred" && maxTok > 0 {
			v := math.Round(float64(cat.Tokens)*1000/float64(maxTok)) / 10
			catPct = &v
		}
		out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
			ID:      id,
			Name:    cmp.Or(strings.TrimSpace(cat.Name), id),
			Tokens:  cat.Tokens,
			Percent: catPct,
			Kind:    kind,
		})
	}
	slices.SortStableFunc(out.Categories, func(a, b rpc.SessionChatContextCategory) int {
		ka, kb := contextCategoryRank(a, order), contextCategoryRank(b, order)
		if ka != kb {
			return ka - kb
		}
		return 0
	})

	// 组装底部可展开清单：MCP tools、Memory files、Skills、MCP tools (deferred)、System tools (deferred)。
	var loadedMCP, deferredMCP []rpc.SessionChatContextItem
	var loadedMCPTok, deferredMCPTok int
	for _, t := range parsed.MCPTools {
		isDef := t.IsDeferred || t.Deferred || (t.IsLoaded != nil && !*t.IsLoaded)
		item := rpc.SessionChatContextItem{
			Name:   strings.TrimSpace(t.Name),
			Detail: strings.TrimSpace(t.ServerName),
			Tokens: t.Tokens,
		}
		if item.Name == "" {
			continue
		}
		if isDef {
			deferredMCP = append(deferredMCP, item)
			deferredMCPTok += t.Tokens
		} else {
			loadedMCP = append(loadedMCP, item)
			loadedMCPTok += t.Tokens
		}
	}
	sortContextItemsDesc(loadedMCP)
	sortContextItemsDesc(deferredMCP)
	if len(loadedMCP) > 0 {
		out.Sections = append(out.Sections, rpc.SessionChatContextSection{
			ID: "mcp_tools", Name: "MCP tools", Count: len(loadedMCP), Tokens: loadedMCPTok, Items: loadedMCP,
		})
	}

	if len(parsed.MemoryFiles) > 0 {
		items := make([]rpc.SessionChatContextItem, 0, len(parsed.MemoryFiles))
		total := 0
		for _, mf := range parsed.MemoryFiles {
			if strings.TrimSpace(mf.Path) == "" {
				continue
			}
			items = append(items, rpc.SessionChatContextItem{
				Name:   shortenContextPath(mf.Path),
				Detail: strings.TrimSpace(mf.Path),
				Tokens: mf.Tokens,
				Source: strings.TrimSpace(mf.Type),
			})
			total += mf.Tokens
		}
		if len(items) > 0 {
			out.Sections = append(out.Sections, rpc.SessionChatContextSection{
				ID: "memory_files", Name: "Memory files", Count: len(items), Tokens: total, Items: items,
			})
		}
	}

	if parsed.Skills != nil && (parsed.Skills.TotalSkills > 0 || len(parsed.Skills.SkillFrontmatter) > 0) {
		items := make([]rpc.SessionChatContextItem, 0, len(parsed.Skills.SkillFrontmatter))
		for _, sk := range parsed.Skills.SkillFrontmatter {
			if strings.TrimSpace(sk.Name) == "" {
				continue
			}
			items = append(items, rpc.SessionChatContextItem{
				Name:   strings.TrimSpace(sk.Name),
				Detail: shortenContextPath(sk.Path),
				Tokens: sk.Tokens,
				Source: strings.TrimSpace(sk.Source),
			})
		}
		sortContextItemsDesc(items)
		count := parsed.Skills.TotalSkills
		if count < len(items) {
			count = len(items)
		}
		if count > 0 {
			out.Sections = append(out.Sections, rpc.SessionChatContextSection{
				ID: "skills", Name: "Skills", Count: count, Tokens: parsed.Skills.Tokens, Items: items,
			})
		}
	}

	if len(deferredMCP) > 0 {
		out.Sections = append(out.Sections, rpc.SessionChatContextSection{
			ID: "mcp_tools_deferred", Name: "MCP tools (deferred)", Count: len(deferredMCP), Tokens: deferredMCPTok, Items: deferredMCP,
		})
	}

	if len(parsed.DeferredBuiltinTools) > 0 {
		items := make([]rpc.SessionChatContextItem, 0, len(parsed.DeferredBuiltinTools))
		total := 0
		for _, bt := range parsed.DeferredBuiltinTools {
			if strings.TrimSpace(bt.Name) == "" {
				continue
			}
			items = append(items, rpc.SessionChatContextItem{Name: strings.TrimSpace(bt.Name), Tokens: bt.Tokens})
			total += bt.Tokens
		}
		sortContextItemsDesc(items)
		if len(items) > 0 {
			out.Sections = append(out.Sections, rpc.SessionChatContextSection{
				ID: "system_tools_deferred", Name: "System tools (deferred)", Count: len(items), Tokens: total, Items: items,
			})
		}
	}

	return out, true
}

func normalizeContextCategoryID(rawID, rawName string, deferred bool) string {
	id := strings.ToLower(strings.TrimSpace(rawID))
	if id != "" {
		switch id {
		case "mcp_server_instructions":
			return "mcp_instructions"
		case "deferred_mcp_tools":
			return "mcp_tools_deferred"
		case "deferred_system_tools":
			return "system_tools_deferred"
		}
		return id
	}
	name := strings.ToLower(strings.TrimSpace(rawName))
	switch {
	case strings.Contains(name, "message"):
		return "messages"
	case strings.Contains(name, "system tool") && (deferred || strings.Contains(name, "deferred")):
		return "system_tools_deferred"
	case strings.Contains(name, "system tool"):
		return "system_tools"
	case strings.Contains(name, "system prompt"):
		return "system_prompt"
	case strings.Contains(name, "mcp") && strings.Contains(name, "instruction"):
		return "mcp_instructions"
	case strings.Contains(name, "mcp") && (deferred || strings.Contains(name, "deferred")):
		return "mcp_tools_deferred"
	case strings.Contains(name, "mcp"):
		return "mcp_tools"
	case strings.Contains(name, "memory"):
		return "memory_files"
	case strings.Contains(name, "skill"):
		return "skills"
	case strings.Contains(name, "autocompact") || strings.Contains(name, "auto-compact"):
		return "autocompact_buffer"
	case strings.Contains(name, "free"):
		return "free_space"
	default:
		return strings.ReplaceAll(name, " ", "_")
	}
}

func contextCategoryRank(c rpc.SessionChatContextCategory, order map[string]int) int {
	if r, ok := order[c.ID]; ok {
		return r
	}
	switch c.Kind {
	case "used":
		return 150
	case "buffer":
		return 205
	case "free":
		return 215
	case "deferred":
		return 350
	default:
		return 400
	}
}

func sortContextItemsDesc(items []rpc.SessionChatContextItem) {
	slices.SortStableFunc(items, func(a, b rpc.SessionChatContextItem) int {
		if a.Tokens != b.Tokens {
			return b.Tokens - a.Tokens
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

func shortenContextPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}

// antigravityReportedContext 返回常驻进程内存中缓存的最新 Antigravity statusLine 上下文读数，
// 在落盘报告尚未同步或 transcript 路径变更时兜底。
func (s *session) antigravityReportedContext(sid string) (history.ContextBreakdown, bool) {
	if s == nil {
		return history.ContextBreakdown{}, false
	}
	pg := s.Foreground()
	s.agyReportMu.Lock()
	defer s.agyReportMu.Unlock()
	if s.agyReportPG > 0 && pg > 0 && s.agyReportPG != pg {
		return history.ContextBreakdown{}, false
	}
	if sid != "" && s.agyReportSID != "" && s.agyReportSID != sid {
		return history.ContextBreakdown{}, false
	}
	bd := s.agyReportCtx
	if bd.Used > 0 || bd.Window > 0 || bd.ReportedPercent != nil {
		return bd, true
	}
	if s.agyReportHasCtxPct {
		pct := float64(s.agyReportCtxPct)
		return history.ContextBreakdown{Context: history.Context{ReportedPercent: &pct}}, true
	}
	return history.ContextBreakdown{}, false
}

// buildFallbackChatContext 为非 Claude 引擎（或 Claude 探针失败时）汇总真实可观测上下文与本机已启用清单，绝不编造分项 token。
func (d *Daemon) buildFallbackChatContext(ctx context.Context, tid, ag, sid, cwd, transcriptPath, model, home, agyDir string, agyDirs []string, agyMemBD history.ContextBreakdown, agyMemOK bool) rpc.SessionChatContextResult {
	out := rpc.SessionChatContextResult{
		Terminal:  tid,
		Agent:     ag,
		SessionID: sid,
		Model:     model,
	}
	var c history.Context
	var ok bool
	if sid != "" || transcriptPath != "" {
		c, ok = history.ReadReportedContext(d.cfg.Home, ag, sid, transcriptPath)
	}
	if !ok && ag == "antigravity" && agyMemOK {
		c, ok = agyMemBD.Context, true
	}
	var fileBD history.ContextBreakdown
	var fileOK bool
	if transcriptPath != "" {
		fileBD, fileOK = history.ReadContextBreakdown(ag, transcriptPath, model)
	}
	if !ok && fileOK {
		c, ok = fileBD.Context, true
	}

	if ok && (c.ReportedPercent != nil || c.Window > 0 || c.Used > 0) {
		out.Known = true
		out.TotalTokens = c.Used
		out.MaxTokens = c.Window
		if v, hasPct := reconcileContextPercent(c); hasPct {
			out.Percent = &v
		}
		var splitBD history.ContextBreakdown
		if ag == "antigravity" && agyMemOK && agyMemBD.HasSplit() && (c.Used == 0 || agyMemBD.Used == c.Used) {
			splitBD = agyMemBD
		} else if fileOK && fileBD.HasSplit() && c.Used > 0 && fileBD.Used == c.Used {
			splitBD = fileBD
		}

		pctPtr := func(tok int) *float64 {
			if c.Window <= 0 {
				return nil
			}
			v := math.Round(float64(tok)*1000/float64(c.Window)) / 10
			return &v
		}
		if splitBD.HasSplit() {
			addSplit := func(id, name string, tok int) {
				if tok <= 0 {
					return
				}
				out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
					ID:      id,
					Name:    name,
					Tokens:  tok,
					Percent: pctPtr(tok),
					Kind:    "used",
				})
			}
			addSplit("cached_input", "Cached input", splitBD.CachedInput)
			addSplit("cache_write", "Cache write", splitBD.CacheWrite)
			addSplit("new_input", "New input", splitBD.NewInput)
			addSplit("output", "Output", splitBD.Output)
			addSplit("reasoning", "Reasoning", splitBD.Reasoning)
		} else if c.Used > 0 {
			out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
				ID:      "messages",
				Name:    "Messages",
				Tokens:  c.Used,
				Percent: pctPtr(c.Used),
				Kind:    "used",
			})
		}
		if c.Window > 0 {
			free := max(0, c.Window-c.Used)
			out.Categories = append(out.Categories, rpc.SessionChatContextCategory{
				ID:      "free_space",
				Name:    "Free space",
				Tokens:  free,
				Percent: pctPtr(free),
				Kind:    "free",
			})
		}
	}

	d.appendLocalContextSections(ctx, &out, ag, home, cwd, agyDir, agyDirs)
	return out
}

func (d *Daemon) appendLocalContextSections(ctx context.Context, out *rpc.SessionChatContextResult, ag, home, cwd, agyDir string, agyDirs []string) {
	// 本机已配置 MCP 服务（仅读配置文件，不拉起外部健康检查子进程）
	if skAg, ok := toSkillsAgent(ag); ok {
		mcpCat := skills.ScanMCP(ctx, skills.MCPOptions{Home: home, Dir: cwd})
		var mcpItems []rpc.SessionChatContextItem
		for _, srv := range mcpCat.Servers {
			if srv.Agents[skAg].State == skills.On {
				mcpItems = append(mcpItems, rpc.SessionChatContextItem{
					Name:   srv.Name,
					Detail: shortenContextPath(srv.Agents[skAg].Via),
				})
			}
		}
		if len(mcpItems) > 0 {
			out.Sections = append(out.Sections, rpc.SessionChatContextSection{
				ID: "mcp_servers", Name: "MCP servers", Count: len(mcpItems), Items: mcpItems,
			})
		}
	}

	if memItems := discoverMemoryFiles(ag, home, cwd); len(memItems) > 0 {
		out.Sections = append(out.Sections, rpc.SessionChatContextSection{
			ID: "memory_files", Name: "Memory files", Count: len(memItems), Items: memItems,
		})
	}

	availSkills := cheatsheet.AvailableSkills(skills.Options{
		Home:            home,
		Dir:             cwd,
		AntigravityDir:  agyDir,
		AntigravityDirs: agyDirs,
	}, ag)
	if len(availSkills) > 0 {
		items := make([]rpc.SessionChatContextItem, 0, len(availSkills))
		for _, sk := range availSkills {
			items = append(items, rpc.SessionChatContextItem{
				Name:   sk.Name,
				Detail: sk.Description,
			})
		}
		out.Sections = append(out.Sections, rpc.SessionChatContextSection{
			ID: "skills", Name: "Skills", Count: len(items), Items: items,
		})
	}
}

func toSkillsAgent(name string) (skills.Agent, bool) {
	switch agent.NormalizeName(name) {
	case "claude":
		return skills.Claude, true
	case "codex":
		return skills.Codex, true
	case "grok":
		return skills.Grok, true
	case "antigravity":
		return skills.Antigravity, true
	case "opencode":
		return skills.OpenCode, true
	default:
		return 0, false
	}
}

func discoverMemoryFiles(ag, home, cwd string) []rpc.SessionChatContextItem {
	var candidates []struct {
		path   string
		source string
	}
	add := func(path, source string) {
		if path != "" {
			candidates = append(candidates, struct {
				path   string
				source string
			}{path: filepath.Clean(path), source: source})
		}
	}
	norm := agent.NormalizeName(ag)
	if home != "" {
		switch norm {
		case "claude":
			add(filepath.Join(home, ".claude", "CLAUDE.md"), "User")
		case "codex":
			add(filepath.Join(home, ".codex", "AGENTS.md"), "User")
		case "antigravity":
			add(filepath.Join(home, ".gemini", "GEMINI.md"), "User")
		case "grok":
			add(filepath.Join(home, ".grok", "AGENTS.md"), "User")
		case "opencode":
			add(filepath.Join(home, ".config", "opencode", "AGENTS.md"), "User")
		}
	}
	if cwd != "" {
		var projectNames []string
		switch norm {
		case "claude":
			projectNames = []string{"CLAUDE.md", "CLAUDE.local.md", filepath.Join(".claude", "CLAUDE.md"), filepath.Join(".claude", "CLAUDE.local.md")}
		case "antigravity":
			projectNames = []string{"AGENTS.md", "GEMINI.md"}
		default:
			projectNames = []string{"AGENTS.md", "AGENTS.override.md"}
		}
		dir := filepath.Clean(cwd)
		for depth := 0; depth < 8 && dir != "" && dir != filepath.Dir(dir); depth++ {
			for _, name := range projectNames {
				add(filepath.Join(dir, name), "Project")
			}
			if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
				break
			}
			dir = filepath.Dir(dir)
		}
	}

	seen := map[string]bool{}
	var out []rpc.SessionChatContextItem
	for _, c := range candidates {
		if seen[c.path] {
			continue
		}
		fi, err := os.Stat(c.path)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			continue
		}
		seen[c.path] = true
		out = append(out, rpc.SessionChatContextItem{
			Name:   shortenContextPath(c.path),
			Detail: c.path,
			Source: c.source,
		})
	}
	return out
}

type terminalPermState struct {
	effective    string
	locked       bool
	reason       string
	canDetach    bool
	detachReason string
}

// inspectTerminalPermission 单次遍历返回终端生效权限、托管锁定原因及是否允许人类显式脱离为可写个人会话，
// 避免权限判定与可脱离判定各自重复查询讨论/定时任务/任务表。
func (d *Daemon) inspectTerminalPermission(s *session) terminalPermState {
	if s == nil {
		return terminalPermState{detachReason: "not_running"}
	}
	s.mu.Lock()
	perm := strings.TrimSpace(s.permission)
	s.mu.Unlock()

	running := s.Running()
	isAgent := agent.NormalizeName(s.agentName()) != ""
	isDisc := s.discWorker.Load()

	var locked bool
	var reason string
	if s.BotID != "" {
		locked, reason = true, "bot"
	} else if isDisc {
		locked, reason = true, "discussion"
	} else if s.taskWorker {
		locked, reason = true, "task"
	}

	var busyReason string
	needDetachCheck := running && isAgent && perm == agent.PermissionReadOnly && !isDisc
	if d.store != nil && (!locked || needDetachCheck) {
		if _, err := d.store.MemberByWorker(s.ID); err == nil {
			isDisc = true
			locked, reason = true, "discussion"
		} else {
			if _, run, err := d.store.ScheduleByWorker(s.ID); err == nil {
				if !locked {
					locked, reason = true, "schedule"
				}
				if store.ScheduleRunActive(run.Status) {
					busyReason = "schedule_active"
				}
			}
			if !locked || (needDetachCheck && busyReason == "") {
				if task, err := d.store.TaskByWorker(s.ID); err == nil {
					if task.DiscussionID != "" {
						isDisc = true
						locked, reason = true, "discussion"
					} else if !locked {
						locked, reason = true, "task"
					}
					if busyReason == "" && task.Status == store.TaskRunning {
						busyReason = "task_active"
					}
				}
			}
		}
	}

	if perm == agent.PermissionReadOnly {
		locked = true
		if reason == "" {
			reason = "readonly"
		}
	}
	if perm == "" {
		perm = agent.PermissionMode(d.cfg.Home)
	}

	st := terminalPermState{
		effective: perm,
		locked:    locked,
		reason:    reason,
	}
	switch {
	case !running:
		st.detachReason = "not_running"
	case !isAgent:
		st.detachReason = "not_agent"
	case !locked || perm != agent.PermissionReadOnly:
		st.detachReason = "not_readonly"
	case isDisc || reason == "discussion":
		st.detachReason = "discussion"
	case busyReason != "":
		st.detachReason = busyReason
	default:
		st.canDetach = true
	}
	return st
}

// terminalPermissionState 返回终端当前生效权限档位及是否被托管锁定（禁止通过对话底栏修改/提权）。
func (d *Daemon) terminalPermissionState(s *session) (effective string, locked bool, reason string) {
	st := d.inspectTerminalPermission(s)
	return st.effective, st.locked, st.reason
}

// terminalCanDetachToWritable 判定只读锁定终端是否允许人类显式脱离托管身份并原地热重启为可写个人会话：
// 排除活跃讨论/飞书绑定成员、执行中的定时任务和运行中的子任务，仅放行已结束的只读定时任务、已结束的只读任务、独立只读机器人或只读沙箱终端。
func (d *Daemon) terminalCanDetachToWritable(s *session) (bool, string) {
	st := d.inspectTerminalPermission(s)
	return st.canDetach, st.detachReason
}

// sessionChatPermission 切换普通活跃终端的权限档位（ask ↔ skip）并原地重启续接当前会话；
// 受托管的只读终端默认一律拒绝，仅当人类显式传入 detach=true 且目标为 ask 时，才原子脱离只读/托管身份并热重启为可写个人会话。
func (d *Daemon) sessionChatPermission(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.permission"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p rpc.SessionChatPermissionParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
	}
	want := strings.ToLower(strings.TrimSpace(p.Permission))
	if want != agent.PermissionAsk && want != agent.PermissionSkip {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "permission must be %q or %q", agent.PermissionAsk, agent.PermissionSkip)
	}
	s := d.liveSession(tid)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
	}
	if err := d.mustRunning(s); err != nil {
		return nil, err
	}
	if ag := agent.NormalizeName(s.agentName()); ag == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is not running an agent session")
	}
	ps := d.inspectTerminalPermission(s)
	detach := false
	if ps.locked {
		if !p.Detach {
			return nil, rpc.Errorf(rpc.CodePermissionDenied, "permission mode is managed (%s) and cannot be changed here", ps.reason)
		}
		if want != agent.PermissionAsk {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "detaching a read-only terminal must switch to %q first", agent.PermissionAsk)
		}
		if !ps.canDetach {
			if ps.detachReason == "schedule_active" || ps.detachReason == "task_active" {
				return nil, rpc.Errorf(rpc.CodeBusy, "wait for the active %s to finish before switching to writable", strings.TrimSuffix(ps.detachReason, "_active"))
			}
			return nil, rpc.Errorf(rpc.CodePermissionDenied, "permission mode is managed (%s) and cannot be detached to writable", cmp.Or(ps.detachReason, ps.reason))
		}
		detach = true
	}
	st := s.Agent().Status
	if st == agent.StatusWorking || st == agent.StatusWaiting {
		return nil, rpc.Errorf(rpc.CodeBusy, "wait for the current turn to finish before changing permission mode")
	}
	if !detach && ps.effective == want {
		s.mu.Lock()
		s.permission = want
		s.mu.Unlock()
		if d.store != nil {
			_ = d.store.SetTerminalPermission(s.ID, want)
		}
		return rpc.SessionChatPermissionResult{
			Terminal:   s.ID,
			Permission: want,
			Restarted:  false,
		}, nil
	}
	if _, err := d.restartTerminalWithOptions(ctx, s.ID, p.Cols, p.Rows, 2*time.Second, want, detach); err != nil {
		return nil, err
	}
	return rpc.SessionChatPermissionResult{
		Terminal:   s.ID,
		Permission: want,
		Restarted:  true,
		Detached:   detach,
	}, nil
}
