package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGrokHooksPluginGenerated(t *testing.T) {
	home := t.TempDir()
	l := Launcher{Exe: "/bin/posse", Home: home}
	r, err := l.Launch("grok", Model{Worker: true}, "hello")
	if err != nil {
		t.Fatal(err)
	}
	wantDir := GrokHookDir(home)
	if !strings.Contains(r.Command, "--plugin-dir "+Quote(wantDir)) {
		t.Fatalf("grok launch missing --plugin-dir: %s", r.Command)
	}
	raw, err := os.ReadFile(filepath.Join(wantDir, "hooks", "hooks.json"))
	if err != nil {
		t.Fatalf("hooks.json missing: %v", err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type       string `json:"type"`
				Command    string `json:"command"`
				Timeout    int    `json:"timeout"`
				FailClosed bool   `json:"failClosed"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid hooks.json: %v", err)
	}
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Notification", "Stop", "StopFailure", "StopCancelled", "SubagentStop", "PostCompact", "SessionEnd"} {
		gs := doc.Hooks[ev]
		if len(gs) != 1 || len(gs[0].Hooks) != 1 {
			t.Fatalf("event %s hooks = %+v", ev, gs)
		}
		if got := gs[0].Hooks[0].Command; got != "'/bin/posse' hook grok "+ev {
			t.Fatalf("event %s command = %q", ev, got)
		}
	}
	if got := doc.Hooks["PreToolUse"][0].Matcher; got != ".*" {
		t.Fatalf("PreToolUse matcher = %q, want .*", got)
	}
	if got := doc.Hooks["PreToolUse"][0].Hooks[0].Timeout; got != 200 {
		t.Fatalf("PreToolUse timeout = %d, want 200", got)
	}
	if !doc.Hooks["PreToolUse"][0].Hooks[0].FailClosed {
		t.Fatal("PreToolUse must set failClosed=true")
	}
	if got := doc.Hooks["PostToolUse"][0].Matcher; got != ".*" {
		t.Fatalf("PostToolUse matcher = %q, want .*", got)
	}
}

func TestGrokHookEventMapping(t *testing.T) {
	// 1. Stop（同时覆盖 camelCase + transcriptPath + lastAssistantMessage + backgroundTasks）
	stopPayload := json.RawMessage(`{
		"hookEventName": "stop",
		"sessionId": "sid-g1",
		"transcriptPath": "/tmp/agent-transcripts/sid-g1/sid-g1.jsonl",
		"lastAssistantMessage": "完整回复正文",
		"backgroundTasks": [{"id": "bg-1", "type": "shell", "status": "running"}]
	}`)
	st, ok := MapEvent("grok", "Stop", stopPayload)
	if !ok || st.Status != StatusIdle || st.SessionID != "sid-g1" ||
		st.TranscriptPath != "/tmp/agent-transcripts/sid-g1/sid-g1.jsonl" ||
		st.Message != "完整回复正文" || !st.BackgroundWait {
		t.Fatalf("Stop mapped = %+v, ok=%v", st, ok)
	}
	if got := LastAssistantMessage(stopPayload); got != "完整回复正文" {
		t.Fatalf("LastAssistantMessage = %q", got)
	}
	if got, trunc := LastAssistantMessageInfo(stopPayload); got != "完整回复正文" || trunc {
		t.Fatalf("LastAssistantMessageInfo(untruncated) = (%q, %v)", got, trunc)
	}
	for _, raw := range []string{
		`{"session_id":"sid-g1","last_assistant_message":"前半段","last_assistant_message_truncated":true}`,
		`{"sessionId":"sid-g1","lastAssistantMessage":"前半段","lastAssistantMessageTruncated":true}`,
	} {
		if got, trunc := LastAssistantMessageInfo(json.RawMessage(raw)); got != "前半段" || !trunc {
			t.Fatalf("LastAssistantMessageInfo(%s) = (%q, %v), want (前半段, true)", raw, got, trunc)
		}
	}
	if !HasBackgroundWork("grok", "Stop", stopPayload) {
		t.Fatal("HasBackgroundWork(grok Stop) = false, want true")
	}

	// 2. Stop(reason="shutdown"/"channel_closed") 均应忽略，且不返回 LastAssistantMessage、不投递、不报后台任务
	for _, reason := range []string{"shutdown", "channel_closed"} {
		teardownStop := json.RawMessage(`{"session_id":"sid-g1","reason":"` + reason + `","last_assistant_message":"不应采信","background_tasks":[{"id":"bg-1","type":"shell","status":"running"}]}`)
		if _, ok := MapEvent("grok", "Stop", teardownStop); ok {
			t.Fatalf("%s Stop should be ignored", reason)
		}
		if got := LastAssistantMessage(teardownStop); got != "" {
			t.Fatalf("%s Stop LastAssistantMessage = %q, want empty", reason, got)
		}
		if DeliversOn("grok", "Stop", teardownStop) {
			t.Fatalf("%s Stop must not deliver", reason)
		}
		if HasBackgroundWork("grok", "Stop", teardownStop) {
			t.Fatalf("%s Stop must not report background work", reason)
		}
	}

	// 3. StopFailure 取 error_details；StopCancelled 收敛为空闲并保留/解析后台任务状态
	failPayload := json.RawMessage(`{"session_id":"sid-g1","error":"rate_limit","error_details":"quota exceeded"}`)
	st, ok = MapEvent("grok", "StopFailure", failPayload)
	if !ok || st.Status != StatusIdle || st.Message != "quota exceeded" || !st.KeepBackgroundWait {
		t.Fatalf("StopFailure mapped = %+v, ok=%v", st, ok)
	}
	cancelPayload := json.RawMessage(`{"session_id":"sid-g1","reason":"permission_rejected"}`)
	st, ok = MapEvent("grok", "StopCancelled", cancelPayload)
	if !ok || st.Status != StatusIdle || !st.KeepBackgroundWait {
		t.Fatalf("StopCancelled mapped = %+v, ok=%v", st, ok)
	}
	cancelBG := json.RawMessage(`{"sessionId":"sid-g1","backgroundTasks":[{"id":"bg-1","type":"shell","status":"running"}]}`)
	st, ok = MapEvent("grok", "StopCancelled", cancelBG)
	if !ok || st.Status != StatusIdle || !st.BackgroundWait || !HasBackgroundWork("grok", "StopCancelled", cancelBG) {
		t.Fatalf("StopCancelled with bg mapped = %+v, ok=%v", st, ok)
	}

	// 3b. PreToolUse 识别 Cursor 预设 AskQuestion 与 Grok 原生 ask_user_question（含 camelCase toolName/toolInput）并透传答题卡 Prompt
	askPayload := json.RawMessage(`{"sessionId":"sid-g1","toolName":"AskQuestion","toolInput":{"questions":[{"question":"选哪个?"}]}}`)
	st, ok = MapEvent("grok", "PreToolUse", askPayload)
	if !ok || st.Status != StatusWaiting || st.ToolName != "AskQuestion" || st.Prompt != `{"questions":[{"question":"选哪个?"}]}` {
		t.Fatalf("PreToolUse AskQuestion mapped = %+v, ok=%v", st, ok)
	}
	nativeAskPayload := json.RawMessage(`{"sessionId":"sid-g1","toolName":"ask_user_question","toolInput":{"questions":[{"question":"选 JSON 还是 YAML?"}]}}`)
	st, ok = MapEvent("grok", "PreToolUse", nativeAskPayload)
	if !ok || st.Status != StatusWaiting || st.ToolName != "ask_user_question" || st.Prompt != `{"questions":[{"question":"选 JSON 还是 YAML?"}]}` {
		t.Fatalf("PreToolUse ask_user_question mapped = %+v, ok=%v", st, ok)
	}

	// 4. SessionEnd：主会话退出；带 subagentType 的子会话必须被识别为子事件并忽略
	if !IsExitEvent("grok", "SessionEnd") {
		t.Fatal("IsExitEvent(grok, SessionEnd) = false")
	}
	mainEnd := json.RawMessage(`{"session_id":"sid-g1","reason":"shutdown"}`)
	st, ok = MapEvent("grok", "SessionEnd", mainEnd)
	if !ok || st.Status != StatusExited || st.SessionID != "sid-g1" {
		t.Fatalf("SessionEnd mapped = %+v, ok=%v", st, ok)
	}
	childEnd := json.RawMessage(`{"sessionId":"child-1","subagentType":"explore","reason":"shutdown"}`)
	if !IsSubagentEvent(childEnd) {
		t.Fatal("child SessionEnd with subagentType must be treated as subagent event")
	}
	if _, ok := MapEvent("grok", "SessionEnd", childEnd); ok {
		t.Fatal("child SessionEnd must not affect parent state")
	}

	// 5. SubagentStop 识别 subagentId
	if id, ok := SubagentStopped("grok", "SubagentStop", json.RawMessage(`{"subagentId":"sub-9"}`)); !ok || id != "sub-9" {
		t.Fatalf("SubagentStopped(grok) = %q, %v", id, ok)
	}

	// 6. Notification & DeliveryOutput
	st, ok = MapEvent("grok", "Notification", json.RawMessage(`{"session_id":"sid-g1","notification_type":"elicitation_dialog","message":"Confirm?"}`))
	if !ok || st.Status != StatusWaiting || st.Message != "Confirm?" {
		t.Fatalf("Notification mapped = %+v, ok=%v", st, ok)
	}
	if !DeliversOn("grok", "Stop", stopPayload) {
		t.Fatal("DeliversOn(grok Stop) = false")
	}
	if got := DeliveryOutput("grok", "Stop", "read inbox"); got != `{"decision":"block","reason":"read inbox"}` {
		t.Fatalf("DeliveryOutput(grok Stop) = %s", got)
	}
}

func TestGrokExternalApprovalLaunchArgs(t *testing.T) {
	home := t.TempDir()
	l := Launcher{Exe: "/bin/posse", Home: home}

	// 外部审批模式下：注入 --plugin-dir 且传 --permission-mode bypassPermissions，由 PreToolUse 独占审批把关
	r, err := l.Launch("grok", Model{Worker: true, Permission: PermissionAsk, ExternalApproval: true}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Command, "--plugin-dir "+Quote(GrokHookDir(home))) {
		t.Fatalf("missing --plugin-dir in external approval launch: %s", r.Command)
	}
	if !strings.Contains(r.Command, "--permission-mode bypassPermissions") {
		t.Fatalf("missing --permission-mode bypassPermissions in external approval launch: %s", r.Command)
	}

	// 普通 ask 模式（非外部审批）：绝不传 bypassPermissions
	rNormal, err := l.Launch("grok", Model{Permission: PermissionAsk}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rNormal.Command, "bypassPermissions") {
		t.Fatalf("normal ask mode must not pass bypassPermissions: %s", rNormal.Command)
	}

	// Launcher 未配置 Exe/Home（无法写入 --plugin-dir）时绝不提升到 bypassPermissions
	noHookLauncher := Launcher{}
	rNoHook, err := noHookLauncher.Launch("grok", Model{Permission: PermissionAsk, ExternalApproval: true}, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rNoHook.Command, "bypassPermissions") {
		t.Fatalf("launcher without Exe/Home must not pass bypassPermissions: %s", rNoHook.Command)
	}
}

func TestGrokWriteTargetAndMCP(t *testing.T) {
	isWrite, target, cwd := ExtractWriteTarget("grok", []byte(`{
		"toolName": "search_replace",
		"toolInput": {"path": "internal/app/foo.go"},
		"resolvedPath": "/repo/internal/app/foo.go",
		"cwd": "/repo"
	}`))
	if !isWrite || target != "/repo/internal/app/foo.go" || cwd != "/repo" {
		t.Fatalf("ExtractWriteTarget(grok search_replace) = (%v, %q, %q)", isWrite, target, cwd)
	}
	isWrite, target, _ = ExtractWriteTarget("grok", []byte(`{
		"toolName": "StrReplace",
		"toolInput": {"path": "docs/a.md"},
		"cwd": "/repo"
	}`))
	if !isWrite || target != "docs/a.md" {
		t.Fatalf("ExtractWriteTarget(grok StrReplace) = (%v, %q)", isWrite, target)
	}
	isWrite, _, _ = ExtractWriteTarget("grok", []byte(`{"toolName":"read_file","toolInput":{"path":"README.md"}}`))
	if isWrite {
		t.Fatal("read_file must not be treated as write target")
	}
	if !IsAllowedMCPToolCall("grok", "github__search_repositories", nil, []string{"github"}) {
		t.Fatal("grok native <server>__<tool> should match allowed MCP server")
	}
	if !IsAllowedMCPToolCall("grok", "mcp__github__search_repositories", nil, []string{"github"}) {
		t.Fatal("grok claude-style mcp__<server>__<tool> should match allowed MCP server")
	}
	if !IsAllowedMCPToolCall("grok", "MCPTool", map[string]any{"server": "github"}, []string{"github"}) {
		t.Fatal("grok MCPTool with server arg should match allowed MCP server")
	}
	if IsAllowedMCPToolCall("grok", "slack__post_message", nil, []string{"github"}) {
		t.Fatal("disallowed MCP server must return false")
	}

	// P0-1/P0-3/P0-4/P2-4 回归守卫：file:// URL、~/.grok/.cursor、apply_patch 多目标、FetchMcpResource/GenerateImage
	roots := DefaultScratchRoots()
	if !IsSensitiveReadPathInDir("file:///Users/victim/.ssh/id_rsa", "/repo", roots) {
		t.Fatal("file:// URL to .ssh must be treated as sensitive read")
	}
	if !IsSensitiveReadPathInDir("file://evil.example/etc/passwd", "/repo", roots) {
		t.Fatal("remote host file:// URL must fail closed as sensitive")
	}
	if !IsSensitiveReadPathInDir("~/.grok/config.toml", "/repo", roots) {
		t.Fatal("~/.grok/config.toml must be sensitive")
	}
	if !IsSensitiveReadPathInDir("~/.cursor/mcp.json", "/repo", roots) {
		t.Fatal("~/.cursor/mcp.json must be sensitive")
	}
	ws := t.TempDir()
	if ok, _ := MatchWorkspaceSandboxWrite(ws, ws, "file:///Users/victim/.zshrc", roots); ok {
		t.Fatal("file:// URL outside workspace must be blocked by workspace sandbox")
	}
	if ok, _ := MatchWorkspaceSandboxWrite(ws, ws, "file://"+ws+"/.git/%68ooks/pre-commit", roots); ok {
		t.Fatal("percent-encoded .git/hooks file:// URL must be blocked by workspace sandbox")
	}
	isWrite, targets, _ := ExtractWriteTargets("grok", []byte(`{
		"toolName": "apply_patch",
		"toolInput": {"patch": "*** Begin Patch\n*** Update File: docs/a.md\n*** Move to: .git/hooks/pre-commit\n*** Delete File: README.md\n*** End Patch"},
		"cwd": "/repo"
	}`))
	if !isWrite || len(targets) != 3 || targets[0] != "docs/a.md" || targets[1] != ".git/hooks/pre-commit" || targets[2] != "README.md" {
		t.Fatalf("ExtractWriteTargets(apply_patch) = (%v, %v)", isWrite, targets)
	}
	isWrite, targets, _ = ExtractWriteTargets("grok", []byte(`{
		"toolName": "FetchMcpResource",
		"toolInput": {"uri": "mcp://x/y", "downloadPath": "/tmp/out.bin"},
		"cwd": "/repo"
	}`))
	if !isWrite || len(targets) != 1 || targets[0] != "/tmp/out.bin" {
		t.Fatalf("ExtractWriteTargets(FetchMcpResource) = (%v, %v)", isWrite, targets)
	}
}
