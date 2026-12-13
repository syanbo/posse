package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanTraceRangeAndClassify(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	round1 := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-11-24T08:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"Read","input":{"file_path":"/Users/demo/repo/a/b/old.go"}}]}}`,
		`{"type":"user","timestamp":"2026-11-24T08:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]}}`,
	}, "\n") + "\n"
	round2 := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-11-24T08:01:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"c2","name":"Read","input":{"file_path":"/Users/demo/repo/internal/store/discussion.go"}}]}}`,
		`{"type":"assistant","timestamp":"2026-11-24T08:01:02Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"c3","name":"Read","input":{"file_path":"/Users/demo/repo/internal/store/discussion.go"}}]}}`,
		`{"type":"assistant","timestamp":"2026-11-24T08:01:03Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"c4","name":"Bash","input":{"command":"go test ./internal/store"}}]}}`,
		`{"type":"user","timestamp":"2026-11-24T08:01:04Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c4","is_error":true,"content":"fail"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-24T08:01:05Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"c5","name":"mcp__github__get_issue","input":{"id":"42"}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(round1+round2), 0o600); err != nil {
		t.Fatal(err)
	}

	// 只扫第 2 轮偏移范围：不能混入第 1 轮的 old.go
	start := int64(len(round1))
	sum, count, next, err := ScanTrace("claude", "s1", path, start, 0)
	if err != nil {
		t.Fatal(err)
	}
	if count != 4 || next != int64(len(round1)+len(round2)) {
		t.Fatalf("count=%d next=%d want 4, %d", count, next, len(round1)+len(round2))
	}
	if sum.Tools != 2 || sum.Commands != 1 || sum.MCP != 1 {
		t.Fatalf("counts %+v", sum)
	}
	if len(sum.Events) != 3 {
		t.Fatalf("merged events %+v", sum.Events)
	}
	if sum.Events[0].Name != "Read" || sum.Events[0].Count != 2 || sum.Events[0].Detail != "internal/store/discussion.go" {
		t.Fatalf("event[0] %+v", sum.Events[0])
	}
	if sum.Events[1].Kind != "cli" || !sum.Events[1].Failed || sum.Events[1].Detail != "go test ./internal/store" {
		t.Fatalf("event[1] %+v", sum.Events[1])
	}
	if sum.Events[2].Kind != "mcp" || sum.Events[2].Name != "github · get_issue" || sum.Events[2].Detail != "42" {
		t.Fatalf("event[2] %+v", sum.Events[2])
	}
}

func TestScanTraceCodexAndGrokNoFalsePassAndUnconfirmedWrite(t *testing.T) {
	dir := t.TempDir()

	// 1. Codex: 非零退出码标 failed，显式 exit_code=0 标 passed，无退出码元数据标 unknown（绝不伪造 passed），
	//    且未收到回执的 apply_patch 不归属到 Files。
	codexPath := filepath.Join(dir, "codex.jsonl")
	codexLines := []string{
		`{"timestamp":"2026-12-13T08:00:01Z","type":"response_item","payload":{"type":"function_call","call_id":"k1","name":"exec_command","arguments":"{\"cmd\":\"go test ./internal/store\"}"}}`,
		`{"timestamp":"2026-12-13T08:00:02Z","type":"response_item","payload":{"type":"function_call_output","call_id":"k1","output":"Wall time: 0.1 seconds\nProcess exited with code 1\nOutput:\nFAIL"}}`,
		`{"timestamp":"2026-12-13T08:00:03Z","type":"response_item","payload":{"type":"function_call","call_id":"k2","name":"exec_command","arguments":"{\"cmd\":\"go test ./internal/history\"}"}}`,
		`{"timestamp":"2026-12-13T08:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"k2","output":"{\"output\":\"ok\",\"metadata\":{\"exit_code\":0}}"}}`,
		`{"timestamp":"2026-12-13T08:00:05Z","type":"response_item","payload":{"type":"function_call","call_id":"k3","name":"exec_command","arguments":"{\"cmd\":\"pytest tests/\"}"}}`,
		`{"timestamp":"2026-12-13T08:00:06Z","type":"response_item","payload":{"type":"function_call_output","call_id":"k3","output":"1 failed in 0.2s"}}`,
		`{"timestamp":"2026-12-13T08:00:07Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"k4","name":"apply_patch","input":"*** Update File: confirmed.go\n"}}`,
		`{"timestamp":"2026-12-13T08:00:08Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"k4","output":"Success. Updated the following files:\nM confirmed.go"}}`,
		`{"timestamp":"2026-12-13T08:00:09Z","type":"response_item","payload":{"type":"custom_tool_call","call_id":"k5","name":"apply_patch","input":"*** Update File: unconfirmed.go\n"}}`,
	}
	if err := os.WriteFile(codexPath, []byte(strings.Join(codexLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	codexSum, _, _, err := ScanTrace("codex", "s-codex", codexPath, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(codexSum.Tests) != 3 {
		t.Fatalf("codex tests=%+v want 3", codexSum.Tests)
	}
	if codexSum.Tests[0].Status != "failed" || codexSum.Tests[1].Status != "passed" || codexSum.Tests[2].Status != "unknown" {
		t.Fatalf("codex test statuses=%+v want [failed, passed, unknown]", codexSum.Tests)
	}
	if len(codexSum.Files) != 1 || codexSum.Files[0].Path != "confirmed.go" {
		t.Fatalf("codex files=%+v want only confirmed.go", codexSum.Files)
	}

	// 2. Grok updates.jsonl: failed 标 failed，completed 不伪造 passed（标 unknown）。
	grokDir := filepath.Join(dir, "grok")
	if err := os.MkdirAll(grokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	grokPath := filepath.Join(grokDir, "updates.jsonl")
	grokLines := []string{
		`{"timestamp":1790000101,"params":{"update":{"sessionUpdate":"tool_call","toolCallId":"g1","title":"bash","rawInput":{"command":"go test ./..."}}}}`,
		`{"timestamp":1790000102,"params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"g1","status":"failed","content":[{"type":"content","content":{"type":"text","text":"exit 1"}}]}}}`,
		`{"timestamp":1790000103,"params":{"update":{"sessionUpdate":"tool_call","toolCallId":"g2","title":"bash","rawInput":{"command":"pytest tests/"}}}}`,
		`{"timestamp":1790000104,"params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"g2","status":"completed","content":[{"type":"content","content":{"type":"text","text":"1 failed"}}]}}}`,
	}
	if err := os.WriteFile(grokPath, []byte(strings.Join(grokLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	grokSum, _, _, err := ScanTrace("grok", "s-grok", grokPath, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(grokSum.Tests) != 2 {
		t.Fatalf("grok tests=%+v want 2", grokSum.Tests)
	}
	if grokSum.Tests[0].Status != "failed" || grokSum.Tests[1].Status != "unknown" {
		t.Fatalf("grok test statuses=%+v want [failed, unknown]", grokSum.Tests)
	}
}

func TestIsTestRunnerCommandShellParsing(t *testing.T) {
	cases := []struct {
		cmd  string
		want bool
	}{
		{`git commit -m "fix go test"`, false},
		{`echo 'pytest tests/'`, false},
		{`rg "go test" internal/`, false},
		{`cd /tmp/pytest_dir && ls`, false},
		{`command -v pytest`, false},
		{`cd /tmp/pytest_dir && pytest`, true},
		{`env -u GIT_TRACE2_EVENT CGO_ENABLED=0 go test ./internal/...`, true},
		{`time fvm flutter test`, true},
		{`FOO=1 npm run test`, true},
		{`python3 -m unittest discover`, true},
		{`/bin/zsh -lc 'cd /repo && cargo test'`, true},
	}
	for _, tc := range cases {
		if got := isTestRunnerCommand(tc.cmd); got != tc.want {
			t.Errorf("isTestRunnerCommand(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}
