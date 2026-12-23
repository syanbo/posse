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
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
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
	if got := doc.Hooks["PreToolUse"][0].Matcher; got != claudeAskTool {
		t.Fatalf("PreToolUse matcher = %q, want %q", got, claudeAskTool)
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

	// 3b. PreToolUse 识别 Cursor 预设工具名 AskQuestion（含 camelCase toolName/toolInput）并透传答题卡 Prompt
	askPayload := json.RawMessage(`{"sessionId":"sid-g1","toolName":"AskQuestion","toolInput":{"questions":[{"question":"选哪个?"}]}}`)
	st, ok = MapEvent("grok", "PreToolUse", askPayload)
	if !ok || st.Status != StatusWaiting || st.ToolName != "AskQuestion" || st.Prompt != `{"questions":[{"question":"选哪个?"}]}` {
		t.Fatalf("PreToolUse AskQuestion mapped = %+v, ok=%v", st, ok)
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
