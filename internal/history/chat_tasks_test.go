package history

import (
	"os"
	"path/filepath"
	"testing"
)

func TestChatTaskScannerAntigravityLifecycleAndRewind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")

	lines := []string{
		`{"step_index":10,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:33:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"npm run dev -- --force\"","IsDaemon":"true","toolSummary":"\"Start web dev server\""}},{"name":"schedule","args":{"DurationSeconds":"60","Prompt":"\"Check server health\""}},{"name":"invoke_subagent","args":{"Role":"\"Auth Reviewer\"","TypeName":"\"research\"","Prompt":"\"Check auth flow\""}}]}`,
		`{"step_index":11,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T13:33:01Z","content":"Created At: 2026-12-31T21:33:01+08:00\nTool is running as a background task with task id: conv-1/task-11\nTask Description: npm run dev -- --force"}`,
		`{"step_index":12,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T13:33:02Z","content":"Created At: 2026-12-31T21:33:02+08:00\nTool is running as a background task with task id: conv-1/task-12\nTask Description: Timer: 1m, Prompt: Check server health"}`,
		`{"step_index":13,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:33:03Z","content":"Created the following subagent:\n{\n  \"conversationId\": \"sub-99\"\n}"}`,
	}
	writeTaskLines(t, path, lines)

	sc := NewChatTaskScanner("antigravity", path)
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync 1: %v", err)
	}
	snap := sc.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("got %d tasks, want 3: %+v", len(snap), snap)
	}
	byID := map[string]ChatTask{}
	for _, it := range snap {
		byID[it.ID] = it
	}
	if byID["conv-1/task-11"].Kind != "daemon" || byID["conv-1/task-11"].Status != "running" || byID["conv-1/task-11"].Command != "npm run dev -- --force" {
		t.Fatalf("unexpected daemon task: %+v", byID["conv-1/task-11"])
	}
	if byID["conv-1/task-12"].Kind != "cron" || byID["conv-1/task-12"].Status != "running" {
		t.Fatalf("unexpected cron task: %+v", byID["conv-1/task-12"])
	}
	if byID["sub-99"].Kind != "subagent" || byID["sub-99"].Status != "running" {
		t.Fatalf("unexpected subagent task: %+v", byID["sub-99"])
	}

	// 增量追加完成与取消记录
	appendTaskLines(t, path, []string{
		`{"step_index":14,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T13:34:00Z","content":"<SYSTEM_MESSAGE>Task id \"conv-1/task-11\" finished with result:\nCommand exited with code 1.\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":15,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:34:10Z","tool_calls":[{"name":"manage_task","args":{"Action":"\"kill\"","TaskId":"\"conv-1/task-12\""}}]}`,
		`{"step_index":16,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:34:11Z","content":"Task \"conv-1/task-12\" cancelled."}`,
	})
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync 2: %v", err)
	}
	snap = sc.Snapshot()
	byID = map[string]ChatTask{}
	for _, it := range snap {
		byID[it.ID] = it
	}
	if byID["conv-1/task-11"].Status != "failed" || byID["conv-1/task-11"].ExitCode == nil || *byID["conv-1/task-11"].ExitCode != 1 {
		t.Fatalf("expected failed exit 1, got %+v", byID["conv-1/task-11"])
	}
	if byID["conv-1/task-12"].Status != "stopped" {
		t.Fatalf("expected stopped cron task, got %+v", byID["conv-1/task-12"])
	}
	if snap[0].ID != "sub-99" {
		t.Fatalf("running task must sort first, got %+v", snap)
	}

	// 追加全停通知
	appendTaskLines(t, path, []string{
		`{"step_index":17,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T13:35:00Z","content":"[Notice] All your subagents and background tasks have been stopped."}`,
	})
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync 3: %v", err)
	}
	for _, it := range sc.Snapshot() {
		if it.Status == "running" {
			t.Fatalf("expected no running tasks after stop notice: %+v", it)
		}
	}

	// 1) 追加式 step_index 分支回退（不截断文件）：不能无限递归，且废弃分支里的任务必须被清除。
	appendTaskLines(t, path, []string{
		`{"step_index":11,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:36:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./...\""}}]}`,
		`{"step_index":12,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T13:36:01Z","content":"Tool is running as a background task with task id: conv-1/task-new\nTask Description: go test ./..."}`,
	})
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync append rewind: %v", err)
	}
	snap = sc.Snapshot()
	if len(snap) != 1 || snap[0].ID != "conv-1/task-new" || snap[0].Kind != "shell" {
		t.Fatalf("unexpected snapshot after append rewind: %+v", snap)
	}

	// 2) 全新扫描器冷启动读取历史上含追加式回退的日志，同样只保留活跃分支任务且不栈溢出。
	cold := NewChatTaskScanner("antigravity", path)
	if err := cold.Sync(path); err != nil {
		t.Fatalf("cold Sync rewound file: %v", err)
	}
	coldSnap := cold.Snapshot()
	if len(coldSnap) != 1 || coldSnap[0].ID != "conv-1/task-new" {
		t.Fatalf("unexpected cold snapshot on rewound file: %+v", coldSnap)
	}
}

func TestChatTaskScannerAntigravityNoFalsePositivesAndMultiDoneScope(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	writeTaskLines(t, path, []string{
		// read_file 读到含关键字的源码，以及同步 DONE 的 run_command 打印关键字，均不得伪造后台任务。
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:30:00Z","tool_calls":[{"name":"read_file","args":{"Path":"\"chat_tasks.go\""}},{"name":"run_command","args":{"CommandLine":"\"rg background task\""}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:30:01Z","content":"Tool is running as a background task with task id: fake-1\nTask Description: fake"}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:30:02Z","content":"Command exited with code 0.\nTool is running as a background task with task id: fake-2"}`,
		// 两条真实后台任务在同一条 SYSTEM_MESSAGE 中结束，退出码不得串用。
		`{"step_index":10,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:31:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"cmd-ok\""}},{"name":"run_command","args":{"CommandLine":"\"cmd-fail\""}}]}`,
		`{"step_index":11,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T13:31:01Z","content":"Tool is running as a background task with task id: conv/t-ok\nTask Description: cmd-ok"}`,
		`{"step_index":12,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T13:31:02Z","content":"Tool is running as a background task with task id: conv/t-fail\nTask Description: cmd-fail"}`,
		`{"step_index":15,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T13:32:00Z","content":"Task id \"conv/t-ok\" finished with result:\nCommand exited with code 0.\n\nTask id \"conv/t-fail\" finished with result:\nCommand exited with code 2."}`,
	})
	sc := NewChatTaskScanner("antigravity", path)
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	snap := sc.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("got %d tasks, want 2 (no false positives): %+v", len(snap), snap)
	}
	byID := map[string]ChatTask{}
	for _, it := range snap {
		byID[it.ID] = it
	}
	if byID["conv/t-ok"].Status != "completed" || byID["conv/t-ok"].ExitCode == nil || *byID["conv/t-ok"].ExitCode != 0 {
		t.Fatalf("t-ok wrong exit scope: %+v", byID["conv/t-ok"])
	}
	if byID["conv/t-fail"].Status != "failed" || byID["conv/t-fail"].ExitCode == nil || *byID["conv/t-fail"].ExitCode != 2 {
		t.Fatalf("t-fail wrong exit scope: %+v", byID["conv/t-fail"])
	}
}

func TestChatTaskScannerClaudeLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	lines := []string{
		`{"type":"assistant","timestamp":"2026-12-31T13:33:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu-1","name":"Bash","input":{"command":"npm run dev","description":"Dev server","run_in_background":true}},{"type":"tool_use","id":"tu-denied","name":"Bash","input":{"command":"rm -rf /tmp/x","run_in_background":true}}]}}`,
		`{"type":"user","timestamp":"2026-12-31T13:33:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-1","content":"Started background task_id: bg-1"},{"type":"tool_result","tool_use_id":"tu-denied","is_error":true,"content":"Permission denied"}]}}`,
	}
	writeTaskLines(t, path, lines)
	sc := NewChatTaskScanner("claude", path)
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync 1: %v", err)
	}
	snap := sc.Snapshot()
	if len(snap) != 1 || snap[0].ID != "bg-1" || snap[0].Status != "running" || snap[0].Command != "npm run dev" {
		t.Fatalf("unexpected claude running task (denied tool_result must be ignored): %+v", snap)
	}

	appendTaskLines(t, path, []string{
		`{"type":"user","timestamp":"2026-12-31T13:34:00Z","message":{"role":"user","content":"<task-notification><task-id>bg-1</task-id><status>completed</status></task-notification>"}}`,
	})
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync 2: %v", err)
	}
	snap = sc.Snapshot()
	if len(snap) != 1 || snap[0].Status != "completed" {
		t.Fatalf("expected completed task, got %+v", snap)
	}
}

func TestChatTaskScannerAntigravityOneShotTimerSubagentAndWorkflow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	writeTaskLines(t, path, []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T14:38:48Z","tool_calls":[{"name":"schedule","args":{"DurationSeconds":"12","Prompt":"\"Check once\""}},{"name":"schedule","args":{"CronExpression":"\"*/5 * * * *\"","Prompt":"\"Check recurring\""}},{"name":"invoke_subagent","args":{"Role":"\"Designer\"","TypeName":"\"research\""}},{"name":"run_workflow","args":{"Description":"\"Batch audit\""}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T14:38:48Z","content":"Tool is running as a background task with task id: conv/task-2\nTask Description: Timer: 12s, Prompt: Check once"}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T14:38:49Z","content":"Tool is running as a background task with task id: conv/task-3\nTask Description: Cron: */5 * * * *, Prompt: Check recurring"}`,
		`{"step_index":4,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"2026-12-31T14:38:50Z","content":"Created the following subagent:\n{\n  \"conversationId\": \"sub-2672\"\n}"}`,
		`{"step_index":5,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T14:38:51Z","content":"Tool is running as a background task with task id: conv/task-5\nTask Description: Workflow: Batch audit"}`,
		// 一次性定时器到期、周期 cron 首次触发、子代理回传结果：一次性和子代理应收口为 completed，周期 cron 保持 running。
		`{"step_index":6,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T14:39:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-31T14:39:00Z sender=conv/task-2 priority=MESSAGE_PRIORITY_HIGH content=Check once\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":7,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T14:40:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-31T14:40:00Z sender=conv/task-3 priority=MESSAGE_PRIORITY_HIGH content=Check recurring\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":8,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T14:41:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-31T14:41:00Z sender=sub-2672 priority=MESSAGE_PRIORITY_HIGH content=done\n</SYSTEM_MESSAGE>"}`,
	})
	sc := NewChatTaskScanner("antigravity", path)
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	byID := map[string]ChatTask{}
	for _, it := range sc.Snapshot() {
		byID[it.ID] = it
	}
	if byID["conv/task-2"].Status != "completed" {
		t.Fatalf("one-shot timer should complete on sender message: %+v", byID["conv/task-2"])
	}
	if byID["conv/task-3"].Status != "running" {
		t.Fatalf("recurring cron should remain running on trigger message: %+v", byID["conv/task-3"])
	}
	if byID["sub-2672"].Status != "completed" {
		t.Fatalf("subagent should complete on sender reply: %+v", byID["sub-2672"])
	}
	if byID["conv/task-5"].Status != "running" || byID["conv/task-5"].Kind != "shell" || byID["conv/task-5"].Command != "Batch audit" {
		t.Fatalf("workflow should be tracked as running shell task: %+v", byID["conv/task-5"])
	}

	// 复用已有子代理发送 send_message 时状态应回到 running，再次收到 sender 回复后收敛为 completed 且 EndedAtMs 推进。
	appendTaskLines(t, path, []string{
		`{"step_index":9,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T14:42:00Z","tool_calls":[{"name":"send_message","args":{"Recipient":"\"sub-2672\"","Message":"\"follow up\""}}]}`,
	})
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync send_message: %v", err)
	}
	byID = map[string]ChatTask{}
	for _, it := range sc.Snapshot() {
		byID[it.ID] = it
	}
	if byID["sub-2672"].Status != "running" || byID["sub-2672"].EndedAtMs != 0 {
		t.Fatalf("reused subagent should resume running: %+v", byID["sub-2672"])
	}
	appendTaskLines(t, path, []string{
		`{"step_index":10,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T14:43:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-31T14:43:00Z sender=sub-2672 priority=MESSAGE_PRIORITY_HIGH content=done2\n</SYSTEM_MESSAGE>"}`,
	})
	if err := sc.Sync(path); err != nil {
		t.Fatalf("Sync subagent reply 2: %v", err)
	}
	byID = map[string]ChatTask{}
	for _, it := range sc.Snapshot() {
		byID[it.ID] = it
	}
	if byID["sub-2672"].Status != "completed" || byID["sub-2672"].EndedAtMs == 0 {
		t.Fatalf("reused subagent should complete with updated EndedAtMs: %+v", byID["sub-2672"])
	}
}

func writeTaskLines(t *testing.T, path string, lines []string) {
	t.Helper()
	var data []byte
	for _, l := range lines {
		data = append(data, l...)
		data = append(data, '\n')
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTaskLines(t *testing.T, path string, lines []string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}
