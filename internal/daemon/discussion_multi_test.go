package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/internal/term"
)

// 两个独立单聊共用同一工作区目录时，后一个自动 held 等确认；切到不同目录时并行启动。
func TestDiscussionSameDirConcurrentHoldAndParallelSeparateDir(t *testing.T) {
	d, w, discA := newDiscDaemon(t)
	discB := createTestDisc(t, d, "bot-b", w)
	a := addMember(t, d, discA, "Alice", "claude")
	b := addMember(t, d, discB, "Bob", "codex")

	// 共用同一工作区目录：Alice 先启动，Bob 进入 held
	ra := postTo(t, d, discA, "evaluate A", a.ID, "c-same-dir-a")
	xa := waitExec(t, d, ra.Execution.ID, store.ExecRunning)
	rb := postTo(t, d, discB, "evaluate B", b.ID, "c-same-dir-b")
	xb := waitExec(t, d, rb.Execution.ID, store.ExecHeld)
	if !strings.HasPrefix(xb.Reason, "concurrent:") {
		t.Fatalf("expected concurrent hold, got %q", xb.Reason)
	}

	// 读取 Alice 的上下文
	page := call(t, d.discRead, map[string]any{"execution": xa.ID, "caller": xa.Worker}).(store.ContextPage)
	if !strings.Contains(page.Text, "to @Alice") {
		t.Fatalf("expected target in context, got:\n%s", page.Text)
	}

	// 不同目录（新建独立目录工作区给 Carol）：两者并行进入 running
	dir2 := t.TempDir()
	w2 := store.Workspace{ID: store.NewID("w_"), ProjectID: w.ProjectID, Name: "other", Path: dir2, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(w2); err != nil {
		t.Fatal(err)
	}
	discC := createTestDisc(t, d, "bot-c", w2)
	c := addMemberWith(t, d, discC, store.Member{Name: "Carol", Agent: "codex", WorkspaceID: w2.ID})
	// 先把 Alice 汇报完成、Bob 取消，清空占用
	call(t, d.discAck, map[string]any{"execution": xa.ID, "from": 0, "to": page.Total, "caller": xa.Worker})
	call(t, d.taskDone, map[string]any{"task": xa.TaskID, "execution": xa.ID, "body": "alice done", "caller": xa.Worker})
	call(t, d.discCancel, map[string]any{"execution": xb.ID})
	// Alice 的 worker 设回 idle 才能接下一轮
	if s := d.liveSession(xa.Worker); s != nil {
		d.setAgent(s, term.AgentState{Status: agent.StatusIdle})
	}

	rA2 := postTo(t, d, discA, "parallel run A", a.ID, "c-parallel-a")
	rC2 := postTo(t, d, discC, "parallel run C", c.ID, "c-parallel-c")
	waitExec(t, d, rA2.Execution.ID, store.ExecRunning)
	waitExec(t, d, rC2.Execution.ID, store.ExecRunning)
}

// 实时进度（discView.Progress）和按轮次切分的过程摘要（discussion.execution.trace）。
func TestDiscussionProgressAndTrace(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")

	// 准备模拟会话文件，写入第 1 轮之前的旧记录和本轮记录
	trPath := filepath.Join(t.TempDir(), "s1.jsonl")
	pre := `{"type":"assistant","timestamp":"2026-11-24T08:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"old","name":"Read","input":{"file_path":"/tmp/old.go"}}]}}` + "\n"
	if err := os.WriteFile(trPath, []byte(pre), 0o600); err != nil {
		t.Fatal(err)
	}

	r1 := postTo(t, d, disc, "round one", a.ID, "c-r1")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	s := d.liveSession(x1.Worker)
	if s == nil {
		t.Fatal("missing worker session")
	}
	d.setAgent(s, term.AgentState{
		Status:         agent.StatusWaiting,
		SessionID:      "s1",
		TranscriptPath: trPath,
		ToolName:       "Bash",
		ToolInput:      "go test ./internal/store",
		Prompt:         `{"approval":{"tool":"Bash","summary":"go test ./internal/store"}}`,
		Subagents:      []string{"sub1"},
	})

	// discShow 带出本机活跃执行的实时进度
	v := call(t, d.discShow, map[string]any{"discussion": disc.Key, "limit": 20}).(discView)
	p, ok := v.Progress[x1.ID]
	if !ok || p.Tool != "Bash" || p.ToolInput != "go test ./internal/store" || p.Subagents != 1 {
		t.Fatalf("unexpected progress: %+v", v.Progress)
	}

	// 完成第 1 轮后开启第 2 轮，并往会话文件追加第 2 轮的工具调用
	page1 := call(t, d.discRead, map[string]any{"execution": x1.ID, "caller": x1.Worker}).(store.ContextPage)
	call(t, d.discAck, map[string]any{"execution": x1.ID, "from": 0, "to": page1.Total, "caller": x1.Worker})
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "execution": x1.ID, "body": "done 1", "caller": x1.Worker})
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, SessionID: "s1", TranscriptPath: trPath, Subagents: []string{}})

	r2 := postTo(t, d, disc, "round two", a.ID, "c-r2")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	round2Line := `{"type":"assistant","timestamp":"2026-11-24T08:05:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"c2","name":"Bash","input":{"command":"go vet ./..."}}]}}` + "\n"
	f, err := os.OpenFile(trPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(round2Line)
	f.Close()

	// 第 2 轮进行中查过程：按复用 worker 记录的 start_offset 切分，只看到第 2 轮的 go vet，不混入第 1 轮的 old.go
	tr := call(t, d.discExecTrace, map[string]any{"execution": x2.ID}).(store.ExecTrace)
	if tr.EventCount != 1 || len(tr.Summary.Events) != 1 || tr.Summary.Events[0].Detail != "go vet ./..." {
		t.Fatalf("round 2 live trace: %+v", tr)
	}

	// 第 2 轮完成后异步固化，discShow 返回 TraceCount
	page2 := call(t, d.discRead, map[string]any{"execution": x2.ID, "caller": x2.Worker}).(store.ContextPage)
	call(t, d.discAck, map[string]any{"execution": x2.ID, "from": 0, "to": page2.Total, "caller": x2.Worker})
	call(t, d.taskDone, map[string]any{"task": x2.TaskID, "execution": x2.ID, "body": "done 2", "caller": x2.Worker})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := d.store.ExecTrace(x2.ID); err == nil && got.Finalized && got.EventCount == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	v2 := call(t, d.discShow, map[string]any{"discussion": disc.Key, "limit": 20}).(discView)
	foundCount := 0
	for _, x := range v2.Executions {
		if x.ID == x2.ID {
			foundCount = x.TraceCount
		}
	}
	if foundCount != 1 {
		t.Fatalf("expected finalized traceCount=1 in discShow, got %d", foundCount)
	}
}
