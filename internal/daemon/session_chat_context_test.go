package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestParseClaudeContextUsage(t *testing.T) {
	pretty := `{
		"type": "control_response",
		"response": {
			"subtype": "success",
			"request_id": "posse-ctx",
			"response": {
				"categories": [
					{"id": "system_prompt", "name": "System prompt", "tokens": 12300, "kind": "used"},
					{"id": "system_tools", "name": "System tools", "tokens": 13200, "kind": "used"},
					{"id": "system_tools_deferred", "name": "System tools (deferred)", "tokens": 7700, "isDeferred": true, "kind": "deferred"},
					{"id": "mcp_tools", "name": "MCP tools", "tokens": 8700, "kind": "used"},
					{"id": "mcp_tools_deferred", "name": "MCP tools (deferred)", "tokens": 66600, "isDeferred": true, "kind": "deferred"},
					{"id": "mcp_server_instructions", "name": "MCP server instructions", "tokens": 1900, "kind": "used"},
					{"id": "memory_files", "name": "Memory files", "tokens": 1300, "kind": "used"},
					{"id": "skills", "name": "Skills", "tokens": 2000, "kind": "used"},
					{"id": "messages", "name": "Messages", "tokens": 84200, "kind": "used"},
					{"id": "autocompact_buffer", "name": "Autocompact buffer", "tokens": 33000, "kind": "buffer"},
					{"id": "free_space", "name": "Free space", "tokens": 43400, "kind": "free"}
				],
				"totalTokens": 123100,
				"maxTokens": 200000,
				"percentage": 61.55,
				"model": "claude-opus-4-6",
				"autoCompactThreshold": 166500,
				"isAutoCompactEnabled": true,
				"memoryFiles": [
					{"path": "/repo/CLAUDE.md", "type": "Project", "tokens": 900},
					{"path": "/home/.claude/CLAUDE.md", "type": "User", "tokens": 400}
				],
				"mcpTools": [
					{"name": "mcp__github__list_issues", "serverName": "github", "tokens": 4500, "isLoaded": true},
					{"name": "mcp__slack__post_message", "serverName": "slack", "tokens": 4200, "isLoaded": true},
					{"name": "mcp__huge__search", "serverName": "huge", "tokens": 66600, "isDeferred": true}
				],
				"skills": {
					"totalSkills": 72,
					"includedSkills": 72,
					"tokens": 2000,
					"skillFrontmatter": [
						{"name": "posse-verify", "source": "project", "path": "/repo/.agents/skills/posse-verify/SKILL.md", "tokens": 120},
						{"name": "stop-slop-zh", "source": "userSettings", "path": "/home/.agents/skills/stop-slop-zh/SKILL.md", "tokens": 200}
					]
				}
			}
		}
	}`
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(pretty)); err != nil {
		t.Fatal(err)
	}
	stdout := `{"type":"system","subtype":"ui_invalidate"}` + "\n" + compact.String() + "\n"

	got, ok := ParseClaudeContextUsage(stdout)
	if !ok {
		t.Fatal("ParseClaudeContextUsage returned ok=false")
	}
	if !got.Known || !got.Detailed || got.TotalTokens != 123100 || got.MaxTokens != 200000 {
		t.Fatalf("unexpected totals: %+v", got)
	}
	if got.Percent == nil || *got.Percent != 62 {
		t.Fatalf("percent = %v, want 62", got.Percent)
	}
	if !got.AutoCompactEnabled || got.AutoCompactThreshold != 166500 || got.AutoCompactRemaining != 43400 {
		t.Fatalf("autocompact = enabled:%v thr:%d rem:%d", got.AutoCompactEnabled, got.AutoCompactThreshold, got.AutoCompactRemaining)
	}
	if len(got.Categories) != 11 {
		t.Fatalf("categories len = %d, want 11: %+v", len(got.Categories), got.Categories)
	}
	// 验证首项为 Messages，延迟加载项不计算百分比（Percent == nil）
	if got.Categories[0].ID != "messages" || got.Categories[0].Percent == nil || *got.Categories[0].Percent != 42.1 {
		t.Fatalf("first category = %+v, want messages 42.1%%", got.Categories[0])
	}
	for _, cat := range got.Categories {
		if cat.Kind == "deferred" && cat.Percent != nil {
			t.Fatalf("deferred category %q should have nil Percent, got %v", cat.ID, *cat.Percent)
		}
	}
	// 验证折叠分组：mcp_tools(2)、memory_files(2)、skills(72)、mcp_tools_deferred(1)
	wantSecs := map[string]int{
		"mcp_tools":          2,
		"memory_files":       2,
		"skills":             72,
		"mcp_tools_deferred": 1,
	}
	if len(got.Sections) != len(wantSecs) {
		t.Fatalf("sections = %+v, want %d sections", got.Sections, len(wantSecs))
	}
	for _, sec := range got.Sections {
		if want, ok := wantSecs[sec.ID]; !ok || sec.Count != want {
			t.Fatalf("section %q count = %d, want %d", sec.ID, sec.Count, want)
		}
	}
	// 技能应按 token 降序排列
	if got.Sections[2].Items[0].Name != "stop-slop-zh" {
		t.Fatalf("skills not sorted by tokens desc: %+v", got.Sections[2].Items)
	}
}

func TestSessionChatContextAllowlistAndFallback(t *testing.T) {
	// 1. 核对桌面白名单与 host.call 阻断列表
	for _, tc := range []struct {
		method string
		write  bool
	}{
		{"session.chat.context", false},
		{"session.chat.permission", true},
	} {
		w, ok := rpc.DesktopMethod(tc.method)
		if !ok || w != tc.write {
			t.Fatalf("DesktopMethod(%q) = (write=%v, ok=%v), want (%v, true)", tc.method, w, ok, tc.write)
		}
		if _, allowed := hostCallAllowed(tc.method); allowed {
			t.Fatalf("hostCallAllowed(%q) must be false", tc.method)
		}
	}

	// 2. 非 Claude（Codex）回退路径：只返回真实已用/可用空间与本机发现的 AGENTS.md，不编造分项 token
	d, w := newTestDaemon(t)
	if err := os.WriteFile(filepath.Join(w.Path, "AGENTS.md"), []byte("# rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "codex", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub codex terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "codex.jsonl")
	line := `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":50000},"model_context_window":200000}}}` + "\n"
	if err := os.WriteFile(tpath, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "codex-sid-1", TranscriptPath: tpath, At: time.Now()})

	raw, _ := json.Marshal(rpc.SessionChatContextParams{Terminal: s.ID})
	// 托管终端 peer 禁用历史回溯时必须被拦截
	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())
	if _, err := d.sessionChatContext(termCtx, raw); err == nil {
		t.Fatal("expected permission_denied for terminal peer")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	resAny, err := d.sessionChatContext(context.Background(), raw)
	if err != nil {
		t.Fatalf("sessionChatContext: %v", err)
	}
	res := resAny.(rpc.SessionChatContextResult)
	if !res.Known || res.Detailed || res.TotalTokens != 50000 || res.MaxTokens != 200000 {
		t.Fatalf("unexpected codex context fallback: %+v", res)
	}
	if len(res.Categories) != 2 || res.Categories[0].ID != "messages" || res.Categories[1].ID != "free_space" || res.Categories[1].Tokens != 150000 {
		t.Fatalf("codex categories = %+v, want messages(50k) + free_space(150k)", res.Categories)
	}
	var sawMem bool
	for _, sec := range res.Sections {
		if sec.ID == "memory_files" && sec.Count >= 1 {
			sawMem = true
			for _, it := range sec.Items {
				if it.Tokens != 0 {
					t.Fatalf("fallback memory file must not fabricate tokens: %+v", it)
				}
			}
		}
	}
	if !sawMem {
		t.Fatalf("expected discovered AGENTS.md in fallback sections: %+v", res.Sections)
	}

	// Codex 带真实 last_token_usage 细项时应按互斥分项拆分，且相加严格等于 TotalTokens。
	detailedLine := `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":163594,"cached_input_tokens":162967,"cache_write_input_tokens":0,"output_tokens":114,"reasoning_output_tokens":6,"total_tokens":163708},"model_context_window":258400}}}` + "\n"
	if err := os.WriteFile(tpath, []byte(detailedLine), 0o644); err != nil {
		t.Fatal(err)
	}
	rawRefresh, _ := json.Marshal(rpc.SessionChatContextParams{Terminal: s.ID, Refresh: true})
	res2Any, err := d.sessionChatContext(context.Background(), rawRefresh)
	if err != nil {
		t.Fatalf("sessionChatContext detailed codex: %v", err)
	}
	res2 := res2Any.(rpc.SessionChatContextResult)
	if !res2.Known || res2.TotalTokens != 163708 || res2.MaxTokens != 258400 {
		t.Fatalf("codex detailed summary = %+v", res2)
	}
	gotIDs := make([]string, 0, len(res2.Categories))
	usedSum := 0
	for _, cat := range res2.Categories {
		gotIDs = append(gotIDs, cat.ID)
		if cat.Kind == "used" {
			usedSum += cat.Tokens
		}
	}
	if usedSum != 163708 {
		t.Fatalf("codex used split sum = %d, want 163708; cats=%+v", usedSum, res2.Categories)
	}
	if len(gotIDs) != 5 || gotIDs[0] != "cached_input" || gotIDs[1] != "new_input" || gotIDs[2] != "output" || gotIDs[3] != "reasoning" || gotIDs[4] != "free_space" {
		t.Fatalf("codex detailed category ids = %v", gotIDs)
	}

	// Antigravity 内存 statusLine 读数兜底：即使磁盘尚无 context report，仍可返回窗口与真实拆分。
	d.handoff.startMu.RLock()
	agySess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "antigravity", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub antigravity terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{agySess}, time.Second) })
	agySess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "agy-sid-1", At: time.Now()})
	pct := 14.0
	agySess.agyReportMu.Lock()
	agySess.agyReportSID = "agy-sid-1"
	agySess.agyReportHasCtxPct = true
	agySess.agyReportCtxPct = 14
	agySess.agyReportCtx = history.ContextBreakdown{
		Context:     history.Context{Used: 137679, Window: 1000000, ReportedPercent: &pct},
		CachedInput: 134096,
		NewInput:    3583,
	}
	agySess.agyReportMu.Unlock()
	agyRaw, _ := json.Marshal(rpc.SessionChatContextParams{Terminal: agySess.ID})
	agyResAny, err := d.sessionChatContext(context.Background(), agyRaw)
	if err != nil {
		t.Fatalf("sessionChatContext antigravity mem fallback: %v", err)
	}
	agyRes := agyResAny.(rpc.SessionChatContextResult)
	if !agyRes.Known || agyRes.TotalTokens != 137679 || agyRes.MaxTokens != 1000000 || agyRes.Percent == nil || *agyRes.Percent != 14 {
		t.Fatalf("agy mem fallback = %+v", agyRes)
	}
	if len(agyRes.Categories) != 3 || agyRes.Categories[0].ID != "cached_input" || agyRes.Categories[1].ID != "new_input" || agyRes.Categories[2].ID != "free_space" {
		t.Fatalf("agy mem categories = %+v", agyRes.Categories)
	}

	// Antigravity statusLine 上报了展示名（带括号档位）和规范模型 ID 时，buildSessionChatMeta 必须返回规范 ID，
	// 避免底栏出现 "Gemini Neon (XHigh) + XHigh" 重复且模型列表无法命中选中态。
	agySess.setReportedModel("antigravity", "agy-sid-1", "gemini-4-neon", "xhigh")
	agySess.agyReportMu.Lock()
	agySess.agyReportModel = "Gemini Neon (XHigh)"
	agySess.agyReportEffort = "xhigh"
	agySess.agyReportMu.Unlock()
	agyMeta := d.buildSessionChatMeta(agySess, "antigravity", "agy-sid-1", "")
	if agyMeta.Model != "gemini-4-neon" || agyMeta.Effort != "xhigh" || agyMeta.ModelSource != "reported" {
		t.Fatalf("agy meta model = %+v, want gemini-4-neon/xhigh/reported", agyMeta)
	}

	// Antigravity reportedPercent（5.59%）因含内部预留而与 used/window（2.03%）偏离 >1% 时，
	// 对话浮层与 meta 百分比统一回落到 used/window（2%），避免顶部 6% 与分项 2.0% 互相矛盾。
	pctDivergent := 5.5923828125
	agySess.agyReportMu.Lock()
	agySess.agyReportCtx = history.ContextBreakdown{
		Context: history.Context{Used: 21304, Window: 1048576, ReportedPercent: &pctDivergent},
	}
	agySess.agyReportMu.Unlock()
	agyDivRaw, _ := json.Marshal(rpc.SessionChatContextParams{Terminal: agySess.ID, Refresh: true})
	agyDivAny, err := d.sessionChatContext(context.Background(), agyDivRaw)
	if err != nil {
		t.Fatalf("sessionChatContext antigravity reconciled pct: %v", err)
	}
	agyDiv := agyDivAny.(rpc.SessionChatContextResult)
	if agyDiv.Percent == nil || *agyDiv.Percent != 2 {
		t.Fatalf("reconciled agy percent = %v, want 2", agyDiv.Percent)
	}
	agyDivMeta := d.buildSessionChatMeta(agySess, "antigravity", "agy-sid-1", "")
	if agyDivMeta.Context == nil || agyDivMeta.Context.Percent == nil || *agyDivMeta.Context.Percent != 2 {
		t.Fatalf("reconciled agy meta percent = %+v, want 2", agyDivMeta.Context)
	}

	// Grok agent-host session.sqlite 根快照：直接返回 Detailed=true、原生分类分项与 85% 自动压缩预留。
	grokHome := t.TempDir()
	t.Setenv("HOME", grokHome)
	grokSID := "00000000-0000-4000-8000-000000000099"
	grokDB := filepath.Join(grokHome, ".grok", "agent-host", "sessions", grokSID, "session.sqlite")
	writeDaemonTestGrokSessionDB(t, grokDB, grokSID)
	d.handoff.startMu.RLock()
	grokSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "grok", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub grok terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{grokSess}, time.Second) })
	grokSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: grokSID, TranscriptPath: grokDB, At: time.Now()})

	grokRaw, _ := json.Marshal(rpc.SessionChatContextParams{Terminal: grokSess.ID})
	grokResAny, err := d.sessionChatContext(context.Background(), grokRaw)
	if err != nil {
		t.Fatalf("sessionChatContext grok: %v", err)
	}
	grokRes := grokResAny.(rpc.SessionChatContextResult)
	if !grokRes.Known || !grokRes.Detailed || grokRes.TotalTokens != 29699 || grokRes.MaxTokens != 256000 || grokRes.Percent == nil || *grokRes.Percent != 12 {
		t.Fatalf("grok context result = %+v", grokRes)
	}
	if !grokRes.AutoCompactEnabled || grokRes.AutoCompactThreshold != 217600 || grokRes.AutoCompactRemaining != 217600-29699 {
		t.Fatalf("grok autocompact = enabled=%v thresh=%d rem=%d", grokRes.AutoCompactEnabled, grokRes.AutoCompactThreshold, grokRes.AutoCompactRemaining)
	}
	grokMeta := d.buildSessionChatMeta(grokSess, "grok", grokSID, "")
	if grokMeta.Context == nil || !grokMeta.Context.Known || grokMeta.Context.Used != 29699 || grokMeta.Context.Window != 256000 {
		t.Fatalf("grok meta context = %+v", grokMeta.Context)
	}
}

func writeDaemonTestGrokSessionDB(t *testing.T, dbPath, sid string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE ItemTable (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE cursorDiskKV (key TEXT PRIMARY KEY, value BLOB)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	varint := func(v uint64) []byte {
		var b []byte
		for {
			c := byte(v & 0x7f)
			v >>= 7
			if v != 0 {
				c |= 0x80
			}
			b = append(b, c)
			if v == 0 {
				return b
			}
		}
	}
	fVar := func(fn, v uint64) []byte { return append(varint((fn<<3)|0), varint(v)...) }
	fBytes := func(fn uint64, p []byte) []byte {
		return append(append(varint((fn<<3)|2), varint(uint64(len(p)))...), p...)
	}
	type gc struct {
		id, name string
		tok      uint64
	}
	var bd []byte
	bd = append(bd, fVar(1, 29699)...)
	bd = append(bd, fVar(2, 256000)...)
	for _, c := range []gc{
		{"system_prompt", "System prompt", 2168},
		{"tools", "Tool definitions", 6759},
		{"rules", "Rules", 6582},
		{"skills", "Skills", 8764},
		{"mcp", "MCP & dynamic tools", 2015},
		{"subagents", "Subagent definitions", 2773},
		{"conversation", "Conversation", 638},
	} {
		var item []byte
		item = append(item, fBytes(1, []byte(c.id))...)
		item = append(item, fBytes(2, []byte(c.name))...)
		item = append(item, fVar(3, c.tok)...)
		bd = append(bd, fBytes(3, item)...)
	}
	var f5 []byte
	f5 = append(f5, fVar(1, 29699)...)
	f5 = append(f5, fVar(2, 256000)...)
	f5 = append(f5, fBytes(3, bd)...)
	blob := fBytes(5, f5)
	if _, err := db.Exec(`INSERT INTO ItemTable (key, value) VALUES ('agentHost:sessionManifest', ?)`, `{"sessionId":"`+sid+`","latestRootBlobIdHex":"abcd01"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO cursorDiskKV (key, value) VALUES ('agentKv:blob:abcd01', ?)`, blob); err != nil {
		t.Fatal(err)
	}
}

func TestSessionChatPermissionGuardsAndSwitch(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher.Home = d.cfg.Home
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{Permission: agent.PermissionSkip})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() {
		if live := d.liveSession(s.ID); live != nil {
			d.closeSessions([]*session{live}, time.Second)
		}
	})
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-perm-1", At: time.Now()})

	// 1. 拒绝非法权限值（如试图传入 readonly）
	badRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{Terminal: s.ID, Permission: agent.PermissionReadOnly})
	if _, err := d.sessionChatPermission(context.Background(), badRaw); err == nil {
		t.Fatal("expected bad_request for readonly permission")
	} else {
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}

	// 2. 拒绝托管终端子进程
	askRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{Terminal: s.ID, Permission: agent.PermissionAsk})
	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())
	if _, err := d.sessionChatPermission(termCtx, askRaw); err == nil {
		t.Fatal("expected permission_denied for terminal peer")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 3. 工作中拒绝切换（防止杀掉在途工具调用）
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-perm-1", At: time.Now()})
	if _, err := d.sessionChatPermission(context.Background(), askRaw); err == nil {
		t.Fatal("expected busy error while terminal is working")
	} else {
		desktopErrorCode(t, err, rpc.CodeBusy)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-perm-1", At: time.Now()})

	// 4. 切换到相同档位直接返回 Restarted=false
	skipRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{Terminal: s.ID, Permission: agent.PermissionSkip})
	resAny, err := d.sessionChatPermission(context.Background(), skipRaw)
	if err != nil {
		t.Fatalf("same permission call failed: %v", err)
	}
	res := resAny.(rpc.SessionChatPermissionResult)
	if res.Permission != agent.PermissionSkip || res.Restarted {
		t.Fatalf("same permission result = %+v, want skip/restarted=false", res)
	}

	// 5. 托管机器人 / 任务 / 只读终端必须返回 permission_denied，且 buildSessionChatMeta 标为锁定
	d.handoff.startMu.RLock()
	botSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: "bot_guard", Permission: agent.PermissionReadOnly})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch bot stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{botSess}, time.Second) })
	botSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-bot-1", At: time.Now()})

	meta := d.buildSessionChatMeta(botSess, "claude", "sid-bot-1", "")
	if meta.Permission != agent.PermissionReadOnly || !meta.PermissionLocked || meta.PermissionLockReason != "bot" {
		t.Fatalf("bot meta permission = %+v, want readonly/locked/bot", meta)
	}
	botRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{Terminal: botSess.ID, Permission: agent.PermissionSkip})
	if _, err := d.sessionChatPermission(context.Background(), botRaw); err == nil {
		t.Fatal("expected permission_denied when trying to escalate bot terminal")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 6. 真实切换普通终端权限（skip -> ask）：重启原地续接并持久化到 SQLite terminals.permission
	switchAny, err := d.sessionChatPermission(context.Background(), askRaw)
	if err != nil {
		t.Fatalf("switch skip -> ask failed: %v", err)
	}
	switchRes := switchAny.(rpc.SessionChatPermissionResult)
	if switchRes.Permission != agent.PermissionAsk || !switchRes.Restarted {
		t.Fatalf("switch result = %+v, want ask/restarted=true", switchRes)
	}
	liveAfter := d.liveSession(s.ID)
	if liveAfter == nil {
		t.Fatal("expected restarted live session")
	}
	metaAfter := d.buildSessionChatMeta(liveAfter, "claude", "sid-perm-1", "")
	if metaAfter.Permission != agent.PermissionAsk || metaAfter.PermissionLocked {
		t.Fatalf("meta after switch = %+v, want ask/unlocked", metaAfter)
	}
	saved, err := d.store.TerminalResume(s.ID)
	if err != nil || saved.Permission != agent.PermissionAsk {
		t.Fatalf("persisted terminal permission = %q err=%v, want ask", saved.Permission, err)
	}
}

func TestSessionChatPermissionDetachReadOnlyGuardsAndRestart(t *testing.T) {
	d, w := newTestDaemon(t)
	stubBin := t.TempDir()
	stubClaude := filepath.Join(stubBin, "claude")
	if err := os.WriteFile(stubClaude, []byte("#!/bin/sh\nexec /bin/cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// 1. 构造一条开启会话复用的只读定时任务及其运行记录 + worker 终端
	sc := store.Schedule{
		ID:          store.NewID("sc_"),
		Name:        "Weekly Audit",
		Enabled:     true,
		Expr:        "0 18 * * 5",
		Timezone:    "Asia/Shanghai",
		ProjectID:   w.ProjectID,
		WorkspaceID: w.ID,
		Agent:       "claude",
		Permission:  store.SchedulePermReadOnly,
		SessionMode: store.ScheduleSessionReuse,
		Prompt:      "audit",
	}
	if err := d.store.AddSchedule(sc); err != nil {
		t.Fatal(err)
	}
	d.handoff.startMu.RLock()
	schedSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{
		Permission: agent.PermissionReadOnly,
	})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch schedule stub terminal: %v", err)
	}
	t.Cleanup(func() {
		if cur := d.liveSession(schedSess.ID); cur != nil {
			d.closeSessions([]*session{cur}, time.Second)
		}
	})
	schedSess.taskWorker = true
	schedSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-sched-1", At: time.Now()})

	tk := store.Task{
		ID:          store.NewID("k_"),
		Title:       "[Schedule] Weekly Audit",
		WorkspaceID: w.ID,
		Worker:      schedSess.ID,
		Agent:       "claude",
		Permission:  store.BotPermReadOnly,
		Status:      store.TaskRunning,
		CreatedAt:   time.Now(),
	}
	if err := d.store.AddTask(tk); err != nil {
		t.Fatal(err)
	}
	run := store.ScheduleRun{
		ID:          store.NewID("sr_"),
		ScheduleID:  sc.ID,
		TaskID:      tk.ID,
		WorkspaceID: w.ID,
		TriggerKind: "cron",
		Status:      store.ScheduleRunRunning,
		ScheduledAt: time.Now(),
	}
	if _, err := d.store.AddScheduleRun(run); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SetScheduleSession(sc.ID, schedSess.ID, 1, time.Now()); err != nil {
		t.Fatal(err)
	}

	// 运行中的定时任务不可脱离提权（返回 busy），列表批量快照也应标记不可脱离
	if meta := d.buildSessionChatMeta(schedSess, "claude", "sid-sched-1", ""); meta.CanDetachToWritable {
		t.Fatalf("active schedule run must not be detachable: %+v", meta)
	}
	if infos := d.terminalInfosWithMeta(context.Background(), []*session{schedSess}, nil, d.discussionTerminals(), nil); len(infos) != 1 || infos[0].CanDetachToWritable {
		t.Fatalf("active schedule terminalInfosWithMeta = %+v, want CanDetachToWritable=false", infos)
	}
	detachAskRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{
		Terminal:   schedSess.ID,
		Permission: agent.PermissionAsk,
		Detach:     true,
	})
	if _, err := d.sessionChatPermission(context.Background(), detachAskRaw); err == nil {
		t.Fatal("expected busy error when detaching active schedule worker")
	} else {
		desktopErrorCode(t, err, rpc.CodeBusy)
	}

	// 2. 定时任务结束后（needs_review + task done）：允许人类显式脱离，但仍拒绝终端 PeerPID 自我提权和无 detach 参数的提权
	now := time.Now()
	if _, err := d.store.FinishTask(tk.ID, store.TaskDone, "done", "", now); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.store.FinishScheduleRunCAS(run.ID, []string{store.ScheduleRunRunning}, store.ScheduleRun{
		Status:  store.ScheduleRunNeedsReview,
		Summary: "done",
		EndedAt: &now,
		Unread:  true,
	}); err != nil || !ok {
		t.Fatalf("FinishScheduleRunCAS = (%v, %v)", ok, err)
	}
	if meta := d.buildSessionChatMeta(schedSess, "claude", "sid-sched-1", ""); !meta.PermissionLocked || !meta.CanDetachToWritable {
		t.Fatalf("finished readonly schedule meta = %+v, want locked & canDetachToWritable=true", meta)
	}
	if info := d.terminalInfo(schedSess); info.Permission != agent.PermissionReadOnly || !info.CanDetachToWritable {
		t.Fatalf("finished readonly schedule terminalInfo = %+v, want readonly & canDetachToWritable=true", info)
	}
	if infos := d.terminalInfosWithMeta(context.Background(), []*session{schedSess}, nil, d.discussionTerminals(), nil); len(infos) != 1 || !infos[0].CanDetachToWritable {
		t.Fatalf("finished readonly schedule terminalInfosWithMeta = %+v, want CanDetachToWritable=true", infos)
	}
	// 脱离只读时禁止一步直跳 skip，必须先切到 ask
	detachSkipRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{
		Terminal:   schedSess.ID,
		Permission: agent.PermissionSkip,
		Detach:     true,
	})
	if _, err := d.sessionChatPermission(context.Background(), detachSkipRaw); err == nil {
		t.Fatal("expected bad_request when trying to detach directly into skip")
	} else {
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}
	termCtx := rpc.WithPeerPID(context.Background(), schedSess.Pid())
	if _, err := d.sessionChatPermission(termCtx, detachAskRaw); err == nil {
		t.Fatal("expected permission_denied when managed terminal tries to self-detach")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}
	noDetachRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{Terminal: schedSess.ID, Permission: agent.PermissionAsk})
	if _, err := d.sessionChatPermission(context.Background(), noDetachRaw); err == nil {
		t.Fatal("expected permission_denied without explicit detach=true")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 3. 人类显式调用 detach=true：原地热重启为 ask 个人会话、解绑 schedule 复用与 task 归属，且原 schedule 仍保持 readonly
	resAny, err := d.sessionChatPermission(context.Background(), detachAskRaw)
	if err != nil {
		t.Fatalf("human detach readonly -> ask failed: %v", err)
	}
	res := resAny.(rpc.SessionChatPermissionResult)
	if res.Permission != agent.PermissionAsk || !res.Restarted || !res.Detached {
		t.Fatalf("detach result = %+v, want ask/restarted=true/detached=true", res)
	}
	after := d.liveSession(schedSess.ID)
	if after == nil {
		t.Fatal("expected restarted live session after detach")
	}
	if after.BotID != "" || after.taskWorker {
		t.Fatalf("detached session still carries managed identity: botID=%q taskWorker=%v", after.BotID, after.taskWorker)
	}
	metaAfter := d.buildSessionChatMeta(after, "claude", "sid-sched-1", "")
	if metaAfter.Permission != agent.PermissionAsk || metaAfter.PermissionLocked || metaAfter.CanDetachToWritable {
		t.Fatalf("meta after detach = %+v, want ask/unlocked/canDetach=false", metaAfter)
	}
	scAfter, err := d.store.Schedule(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if scAfter.Permission != store.SchedulePermReadOnly || scAfter.SessionWorker != "" || scAfter.SessionRuns != 0 {
		t.Fatalf("schedule after detach = %+v, want readonly and cleared SessionWorker/SessionRuns", scAfter)
	}
	if _, _, err := d.store.ScheduleByWorker(schedSess.ID); err == nil {
		t.Fatal("detached terminal must no longer resolve via ScheduleByWorker")
	}

	// 4. 讨论/飞书绑定只读成员绝不允许 detach 提权
	d.handoff.startMu.RLock()
	discSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{
		Permission: agent.PermissionReadOnly,
	})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{discSess}, time.Second) })
	discSess.discWorker.Store(true)
	discSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-disc-1", At: time.Now()})
	if meta := d.buildSessionChatMeta(discSess, "claude", "sid-disc-1", ""); meta.CanDetachToWritable {
		t.Fatalf("discussion worker must never be detachable: %+v", meta)
	}
	discDetachRaw, _ := json.Marshal(rpc.SessionChatPermissionParams{
		Terminal:   discSess.ID,
		Permission: agent.PermissionAsk,
		Detach:     true,
	})
	if _, err := d.sessionChatPermission(context.Background(), discDetachRaw); err == nil {
		t.Fatal("expected permission_denied when trying to detach discussion worker")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}
}
