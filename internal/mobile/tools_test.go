package mobile

import (
	"os"
	"path/filepath"
	"testing"
)

// 技能与工具：没声明 posse.tools.v1 的连接看不到；会话文件还没出现时 found 为 false，
// 出现后统计到 MCP 调用，再列时只读新增的部分。
func TestSessionTools(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "s1.jsonl")
	_, p := newDirPhone(t, "")
	args := map[string]any{"agent": "claude", "sessionId": "posse-tools-test-missing", "transcriptPath": transcript}
	if hidden := p.next(p.call("session.tools", args)); hidden["ok"] != false {
		t.Fatalf("orca connection saw session.tools: %v", hidden)
	}
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.tools.v1"},
	})))
	if got := result(t, p.next(p.call("session.tools", args))); got["found"] != false {
		t.Fatalf("before transcript: %v", got)
	}

	line := `{"type":"assistant","timestamp":"2026-10-16T08:00:00.000Z","message":{"content":[{"type":"tool_use","name":"mcp__iphone-use__phone_tap","input":{}}]}}` + "\n"
	os.WriteFile(transcript, []byte(line), 0o644)
	got := result(t, p.next(p.call("session.tools", args)))
	mcp, _ := got["mcp"].([]any)
	events, _ := got["events"].([]any)
	if got["found"] != true || len(mcp) != 1 || len(events) != 1 {
		t.Fatalf("after transcript: %v", got)
	}
	if m := mcp[0].(map[string]any); m["server"] != "iphone-use" || m["count"] != float64(1) {
		t.Fatalf("mcp %v", m)
	}

	f, _ := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(line)
	f.Close()
	got = result(t, p.next(p.call("session.tools", args)))
	if m := got["mcp"].([]any)[0].(map[string]any); m["count"] != float64(2) {
		t.Fatalf("incremental %v", m)
	}
}

func TestSessionToolsIncludesWebAndSearches(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "web-only.jsonl")
	lines := `{"type":"assistant","timestamp":"2026-12-26T08:00:00.000Z","message":{"content":[{"type":"tool_use","name":"WebSearch","input":{"query":"posse remote"}}]}` + "}\n" +
		`{"type":"assistant","timestamp":"2026-12-26T08:00:02.000Z","message":{"content":[{"type":"tool_use","name":"WebFetch","input":{"url":"https://docs.example.com/guide"}}]}` + "}\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	_, p := newDirPhone(t, "")
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.tools.v1"},
	})))
	args := map[string]any{"agent": "claude", "sessionId": "posse-tools-web-test", "transcriptPath": transcript}
	got := result(t, p.next(p.call("session.tools", args)))

	if got["found"] != true {
		t.Fatalf("found = %v, want true", got["found"])
	}
	if got["searches"] != float64(1) {
		t.Fatalf("searches = %v, want 1 (full=%v)", got["searches"], got)
	}
	web, _ := got["web"].([]any)
	if len(web) != 1 {
		t.Fatalf("web = %v, want 1 host entry", got["web"])
	}
	entry := web[0].(map[string]any)
	if entry["host"] != "docs.example.com" || entry["count"] != float64(1) {
		t.Fatalf("web[0] = %v", entry)
	}
}
