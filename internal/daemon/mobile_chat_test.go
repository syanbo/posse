package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/mobile"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/term"
)

func makeTestPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func assertNoHostPathLeak(t *testing.T, v any, forbidden ...string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, needle := range forbidden {
		if needle != "" && strings.Contains(s, needle) {
			t.Fatalf("response leaked host path %q:\n%s", needle, s)
		}
	}
	for _, key := range []string{`"path":`, `"projectPath":`, `"transcriptPath":`, `"nativeTranscriptPath":`, `"nativeCwd":`, `"report":`} {
		if strings.Contains(s, key) {
			t.Fatalf("response leaked forbidden key %s:\n%s", key, s)
		}
	}
}

func TestMobileSessionChatQueueImageAndHandoffGuards(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", `printf '\033[?2004hREADY\n'; cat`}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	waitScreen(t, s, "READY")
	s.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-q1"})

	other, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	other.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-q2"})

	// 1. 拒绝入参携带宿主机 path（顶层与 attachments[].path 均拦截）。
	for _, raw := range []string{
		`{"terminal":"` + s.ID + `","rawText":"hi","path":"/etc/passwd"}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","attachments":[{"path":"/etc/passwd","isImage":true}]}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","attachments":[{"path":""}]}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","caller":"t_fake"}`,
	} {
		_, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(raw))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("enqueue(%s) = %v, want bad_request", raw, err)
		}
	}

	// 2. 通过 session.chat.upload.* 设备隔离暂存一张 PNG 图片并带图排队。
	pngBytes := makeTestPNGBytes(t, 320, 200)
	beginRaw, _ := json.Marshal(map[string]any{"name": "identity.png", "size": len(pngBytes)})
	begunAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.begin", beginRaw)
	if err != nil {
		t.Fatalf("upload.begin: %v", err)
	}
	staged := begunAny.(map[string]any)["staged"].(string)

	// 跨设备禁止消费或提交。
	commitRaw, _ := json.Marshal(map[string]any{"staged": staged})
	if _, err := h.SessionChatQueueRPC(ctx, "phone-b", "session.chat.upload.commit", commitRaw); err == nil {
		t.Fatal("cross-device upload.commit should fail")
	}

	chunkRaw, _ := json.Marshal(map[string]any{"staged": staged, "offset": 0, "content": pngBytes})
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.chunk", chunkRaw); err != nil {
		t.Fatalf("upload.chunk: %v", err)
	}
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.commit", commitRaw); err != nil {
		t.Fatalf("upload.commit: %v", err)
	}

	// 订阅队列广播通道，验证 enqueue 立即唤醒。
	initQ, watchCh, ok := h.SessionChatQueueWatch(s.ID)
	if !ok || len(initQ.Items) != 0 {
		t.Fatalf("init queue watch = (%+v, ok=%v)", initQ, ok)
	}

	enqReq, _ := json.Marshal(map[string]any{
		"terminal":          s.ID,
		"rawText":           "check screenshot",
		"cites":             []string{"prev line"},
		"expectedSessionId": "sid-q1",
		"requestId":         "req-stage-1",
		"attachments":       []map[string]any{{"staged": staged, "name": "identity.png", "isImage": true}},
	})
	// 另一设备不能使用 phone-a 的 staged 句柄。
	if _, err := h.SessionChatQueueRPC(ctx, "phone-b", "session.chat.queue.enqueue", enqReq); err == nil {
		t.Fatal("cross-device enqueue with staged upload should fail")
	}

	resAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", enqReq)
	if err != nil {
		t.Fatalf("enqueue with staged image: %v", err)
	}
	select {
	case <-watchCh:
	case <-time.After(time.Second):
		t.Fatal("enqueue did not wake SessionChatQueueWatch channel immediately")
	}

	res := resAny.(mobile.ChatQueueResult)
	assertNoHostPathLeak(t, res, d.cfg.Home, w.Path, os.TempDir())
	if len(res.Queue.Items) != 1 || len(res.Queue.Items[0].Attachments) != 1 {
		t.Fatalf("unexpected enqueue result: %+v", res)
	}
	imgRef := res.Queue.Items[0].Attachments[0].ImageRef
	if imgRef == "" || res.Queue.Items[0].Attachments[0].Name != "identity.png" {
		t.Fatalf("missing imageRef or name: %+v", res.Queue.Items[0].Attachments[0])
	}

	// 同 requestId 重试（即使 staged 已被清理）必须幂等命中去重，不报 upload_expired。
	dupAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", enqReq)
	if err != nil {
		t.Fatalf("dedup retry failed: %v", err)
	}
	if !dupAny.(mobile.ChatQueueResult).Deduplicated {
		t.Fatalf("expected deduplicated=true on retry: %+v", dupAny)
	}

	// 3. session.chat.image 严格作用域绑定与路径拒绝测试。
	imgRes, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+imgRef+`","terminal":"`+s.ID+`","maxPx":160}`))
	if err != nil {
		t.Fatalf("session.chat.image valid: %v", err)
	}
	if imgRes.Width != 320 || imgRes.Height != 200 || len(imgRes.Data) == 0 {
		t.Fatalf("unexpected image preview: %dx%d len=%d", imgRes.Width, imgRes.Height, len(imgRes.Data))
	}
	// 拒绝宿主机 path 参数、伪造句柄、缺失作用域与跨终端句柄。
	for _, bad := range []string{
		`{"path":"/etc/passwd","terminal":"` + s.ID + `"}`,
		`{"handle":"/etc/passwd","terminal":"` + s.ID + `"}`,
		`{"handle":"` + imgRef + `"}`,
		`{"handle":"` + imgRef + `","terminal":"` + other.ID + `"}`,
		`{"handle":"` + imgRef + `","terminal":"` + s.ID + `","sessionId":"sid-wrong"}`,
	} {
		if _, err := h.SessionChatImage(ctx, json.RawMessage(bad)); err == nil {
			t.Fatalf("session.chat.image(%s) unexpectedly succeeded", bad)
		}
	}

	// 4. 召回编辑（remove + skipCleanup:true）返回安全 imageRef 且零路径，随后可免重传重新入队。
	rmRaw, _ := json.Marshal(map[string]any{
		"terminal": s.ID, "itemId": res.ItemID, "skipCleanup": true, "expectedSessionId": "sid-q1",
	})
	rmAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", rmRaw)
	if err != nil {
		t.Fatalf("queue.remove: %v", err)
	}
	rmRes := rmAny.(mobile.ChatQueueResult)
	assertNoHostPathLeak(t, rmRes, d.cfg.Home, w.Path, os.TempDir())
	if rmRes.Removed == nil || len(rmRes.Removed.Attachments) != 1 || rmRes.Removed.Attachments[0].ImageRef != imgRef {
		t.Fatalf("unexpected removed item: %+v", rmRes.Removed)
	}
	// 跨终端禁止借用该 imageRef 重新入队。
	crossReenq, _ := json.Marshal(map[string]any{
		"terminal": other.ID, "rawText": "steal",
		"attachments": []map[string]any{{"imageRef": imgRef, "name": "identity.png", "isImage": true}},
	})
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", crossReenq); err == nil {
		t.Fatal("cross-terminal imageRef enqueue should be rejected")
	}
	// 同终端可免重传重新入队。
	reenq, _ := json.Marshal(map[string]any{
		"terminal": s.ID, "rawText": "edited text", "expectedSessionId": "sid-q1",
		"attachments": []map[string]any{{"imageRef": imgRef, "name": "identity.png", "isImage": true}},
	})
	reenqAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", reenq)
	if err != nil {
		t.Fatalf("re-enqueue with imageRef: %v", err)
	}
	reenqRes := reenqAny.(mobile.ChatQueueResult)
	assertNoHostPathLeak(t, reenqRes, d.cfg.Home, w.Path, os.TempDir())

	// 5. pause + resume 与 sendNow 正常流转。
	s.chatQueue.pauseIfNonEmpty("stopped", "manual stop")
	qPaused, _, _ := h.SessionChatQueueWatch(s.ID)
	if !qPaused.Paused || qPaused.PauseReason != "stopped" {
		t.Fatalf("expected paused queue, got %+v", qPaused)
	}
	resumedAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.resume", json.RawMessage(`{"terminal":"`+s.ID+`","expectedSessionId":"sid-q1"}`))
	if err != nil {
		t.Fatalf("queue.resume: %v", err)
	}
	if resumedAny.(mobile.ChatQueueResult).Queue.Paused {
		t.Fatalf("expected resumed queue, got %+v", resumedAny)
	}
	// 置 idle 后测 sendNow（不会进入 8s Esc 轮询）。
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-q1"})
	sendNowRaw, _ := json.Marshal(map[string]any{"terminal": s.ID, "itemId": reenqRes.ItemID, "expectedSessionId": "sid-q1"})
	sentAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.sendNow", sendNowRaw)
	if err != nil {
		t.Fatalf("queue.sendNow: %v", err)
	}
	assertNoHostPathLeak(t, sentAny, d.cfg.Home, w.Path, os.TempDir())
	if len(sentAny.(mobile.ChatQueueResult).Queue.Items) != 0 {
		t.Fatalf("expected empty queue after sendNow: %+v", sentAny)
	}

	// 6. 交接门禁（d.desktop.blocked 与 !d.canDispatch()）拦截所有写操作。
	checkBlocked := func(label string) {
		t.Helper()
		for _, tc := range []struct {
			method string
			body   string
		}{
			{"session.chat.queue.enqueue", `{"terminal":"` + s.ID + `","rawText":"blocked"}`},
			{"session.chat.queue.remove", `{"terminal":"` + s.ID + `","itemId":"q-1"}`},
			{"session.chat.queue.sendNow", `{"terminal":"` + s.ID + `","itemId":"q-1"}`},
			{"session.chat.queue.resume", `{"terminal":"` + s.ID + `"}`},
			{"session.chat.upload.begin", `{"name":"a.png","size":10}`},
		} {
			_, err := h.SessionChatQueueRPC(ctx, "phone-a", tc.method, json.RawMessage(tc.body))
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
				t.Fatalf("%s %s = %v, want CodeBusy", label, tc.method, err)
			}
		}
	}
	d.desktop.mu.Lock()
	d.desktop.blocked = true
	d.desktop.mu.Unlock()
	checkBlocked("desktop.blocked")
	d.desktop.mu.Lock()
	d.desktop.blocked = false
	d.desktop.mu.Unlock()

	d.stopping.Store(true)
	checkBlocked("canDispatch=false")
	d.stopping.Store(false)

	// 7. staged 文件被掉包为符号链接时必须被拒绝。
	symStageAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.begin", json.RawMessage(`{"name":"evil.png","size":4}`))
	if err != nil {
		t.Fatal(err)
	}
	symStage := symStageAny.(map[string]any)["staged"].(string)
	_, err = h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.chunk", json.RawMessage(`{"staged":"`+symStage+`","offset":0,"content":"YWJjZA=="}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.commit", json.RawMessage(`{"staged":"`+symStage+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	stageRoot, _ := d.mobileStage("phone-a")
	dataFile := filepath.Join(stageRoot, symStage, "data")
	_ = os.Remove(dataFile)
	if err := os.Symlink("/etc/hosts", dataFile); err != nil {
		t.Fatal(err)
	}
	_, err = h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(`{"terminal":"`+s.ID+`","rawText":"sym","attachments":[{"staged":"`+symStage+`","isImage":true}]}`))
	if err == nil {
		t.Fatal("symlinked staged file must be rejected")
	}
}

func TestMobileSessionChatTasksTreeAndTodosDaemon(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	transcript := filepath.Join(t.TempDir(), "todos.jsonl")
	todoLine := `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Implement bridge","status":"in_progress","activeForm":"Implementing bridge"},{"content":"Write tests","status":"pending"}]}}]}}`
	if err := os.WriteFile(transcript, []byte(todoLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	coord, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	coord.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-tree", TranscriptPath: transcript})

	w1, err := d.startTerminal(w, []string{"/bin/cat"}, "codex", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ended := now.Add(-time.Minute)
	rootID := store.NewID("k_")
	childID := store.NewID("k_")
	reportPath := filepath.Join(w.Path, ".posse", "tasks", childID, "report.md")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, []byte("# Child Report"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := d.store.AddTask(store.Task{
		ID: rootID, Title: "Root task", Spec: "root", Coordinator: coord.ID,
		WorkspaceID: w.ID, Worker: w1.ID, Agent: "codex", Status: store.TaskRunning, CreatedAt: now.Add(-2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(store.Task{
		ID: childID, Title: "Child task", Spec: "child", Coordinator: w1.ID,
		WorkspaceID: w.ID, Worker: "t_child", Agent: "claude", Status: store.TaskRunning,
		CreatedAt: now.Add(-90 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishTask(childID, store.TaskDone, "child finished", reportPath, ended); err != nil {
		t.Fatal(err)
	}

	tasks, ch, ok := h.SessionChatTasksWatch(ctx, coord.ID, "claude", "sid-tree", transcript)
	if !ok || ch == nil {
		t.Fatalf("SessionChatTasksWatch ok=%v ch=%v", ok, ch)
	}
	assertNoHostPathLeak(t, tasks, reportPath, w.Path)
	if tasks.RunningCount != 1 || len(tasks.Items) != 2 {
		t.Fatalf("unexpected tasks tree: %+v", tasks)
	}
	if tasks.Items[0].ID != "worker:"+rootID || tasks.Items[0].Depth != 0 || tasks.Items[0].HasReport {
		t.Fatalf("unexpected root task item: %+v", tasks.Items[0])
	}
	if tasks.Items[1].ID != "worker:"+childID || tasks.Items[1].ParentID != "worker:"+rootID || tasks.Items[1].Depth != 1 || !tasks.Items[1].HasReport || tasks.Items[1].Summary != "child finished" {
		t.Fatalf("unexpected child task item: %+v", tasks.Items[1])
	}

	// 验证 taskNotify 唤醒 watch channel。
	d.taskNotify()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("taskNotify did not wake SessionChatTasksWatch channel")
	}

	todos, ok := h.SessionChatTodos(ctx, coord.ID, "claude", "sid-tree", transcript)
	if !ok || len(todos) != 2 || todos[0].Content != "Implement bridge" || todos[0].Status != "in_progress" {
		t.Fatalf("unexpected SessionChatTodos: ok=%v todos=%+v", ok, todos)
	}
}

func TestMobileSessionChatContextOfflineNoClaudeCLIAndNoPathLeak(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake claude requires unix")
	}
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	// 放一个假的 claude 脚本到 PATH，若被拉起则写哨兵文件并失败。
	fakeBin := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "claude-invoked")
	script := "#!/bin/sh\necho invoked > " + sentinel + "\nexit 0\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.agents.mu.Lock()
	d.agents.path = fakeBin
	d.agents.mu.Unlock()

	// 准备含真实 usage 的 Claude 会话日志与 CLAUDE.md 记忆文件（检验路径剥离）。
	dataHome := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: dataHome}
	memPath := filepath.Join(dataHome, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(memPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memPath, []byte("# User memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projMem := filepath.Join(w.Path, "CLAUDE.md")
	if err := os.WriteFile(projMem, []byte("# Project memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sid := "11111111-2222-4333-8444-555555555555"
	tpath := filepath.Join(dataHome, ".claude", "projects", "-proj", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(tpath), 0o755); err != nil {
		t.Fatal(err)
	}
	usageLine := `{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","message":{"model":"claude-sonnet-4-5-20250929","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1200,"cache_creation_input_tokens":300,"cache_read_input_tokens":500,"output_tokens":100}}}`
	if err := os.WriteFile(tpath, []byte(usageLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. 离线机器人成员 (discussion, member)：严格不拉起 claude CLI 且输出零宿主机路径。
	m := addMember(t, d, disc, "OfflineBot", "claude")
	if err := d.store.UpdateMemberNativeSession(m.ID, "claude", sid, tpath, w.Path); err != nil {
		t.Fatal(err)
	}
	resBot, err := h.SessionChatContext(ctx, json.RawMessage(`{"discussion":"`+disc.Key+`","member":"`+m.ID+`"}`))
	if err != nil {
		t.Fatalf("offline bot context: %v", err)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("offline bot session.chat.context spawned Claude CLI subprocess!")
	}
	if !resBot.Known || resBot.TotalTokens == 0 {
		t.Fatalf("expected known context usage from transcript, got %+v", resBot)
	}
	assertNoHostPathLeak(t, resBot, dataHome, w.Path, tpath, memPath, projMem, "~/")
	// 确认 memory_files 保留文件名而非路径，同时未破坏缓存里的原结构。
	var sawMem bool
	for _, sec := range resBot.Sections {
		if sec.ID == "memory_files" {
			sawMem = true
			for _, it := range sec.Items {
				if it.Name != "CLAUDE.md" || it.Detail != "" {
					t.Fatalf("memory file item leaked path: %+v", it)
				}
			}
		}
	}
	if !sawMem {
		t.Fatalf("expected memory_files section in %+v", resBot.Sections)
	}

	// 2. 离线 (agent, sessionId)：同样不拉起 claude CLI 且零路径泄露。
	resSess, err := h.SessionChatContext(ctx, json.RawMessage(`{"agent":"claude","sessionId":"`+sid+`"}`))
	if err != nil {
		t.Fatalf("offline (agent,sessionId) context: %v", err)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("offline (agent,sessionId) session.chat.context spawned Claude CLI subprocess!")
	}
	if !resSess.Known || resSess.TotalTokens == 0 {
		t.Fatalf("expected known offline session context, got %+v", resSess)
	}
	assertNoHostPathLeak(t, resSess, dataHome, w.Path, tpath, memPath, "~/")

	// 3. 拒绝入参传入 transcriptPath / path。
	if _, err := h.SessionChatContext(ctx, json.RawMessage(`{"agent":"claude","sessionId":"`+sid+`","transcriptPath":"`+tpath+`"}`)); err == nil {
		t.Fatal("expected session.chat.context to reject transcriptPath parameter")
	}

	// 4. 验证桌面缓存里的原始条目未被移动端路径脱敏原地篡改。
	d.chatCtx.mu.Lock()
	cached := d.chatCtx.cache["member:"+m.ID].result
	d.chatCtx.mu.Unlock()
	for _, sec := range cached.Sections {
		if sec.ID == "memory_files" && len(sec.Items) > 0 && sec.Items[0].Detail == "" {
			t.Fatalf("mobile context sanitization mutated shared d.chatCtx cache in place: %+v", sec.Items[0])
		}
	}
	// 5. 验证活跃终端 (terminal) 与 (agent, sessionId) 同样走脱敏路径。
	liveTerm, err := d.startTerminal(w, []string{"/bin/cat"}, "codex", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	codexSID := "22222222-3333-4444-8555-666666666666"
	codexPath := filepath.Join(dataHome, ".codex", "sessions", "2027", "01", "01", "rollout-2027-01-01T00-00-00-"+codexSID+".jsonl")
	_ = os.MkdirAll(filepath.Dir(codexPath), 0o755)
	codexLine := `{"timestamp":"2027-01-01T00:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":500,"cached_input_tokens":100,"output_tokens":50,"total_tokens":550},"last_token_usage":{"input_tokens":500,"cached_input_tokens":100,"output_tokens":50,"total_tokens":550},"model_context_window":200000}}}`
	if err := os.WriteFile(codexPath, []byte(codexLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveTerm.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: codexSID, TranscriptPath: codexPath})
	resLive, err := h.SessionChatContext(ctx, json.RawMessage(`{"terminal":"`+liveTerm.ID+`"}`))
	if err != nil {
		t.Fatalf("live terminal context: %v", err)
	}
	if !resLive.Known || resLive.TotalTokens != 550 {
		t.Fatalf("unexpected live codex context: %+v", resLive)
	}
	assertNoHostPathLeak(t, resLive, dataHome, w.Path, codexPath, "~/")

	resLiveBySID, err := h.SessionChatContext(ctx, json.RawMessage(`{"agent":"codex","sessionId":"`+codexSID+`"}`))
	if err != nil {
		t.Fatalf("live (agent,sessionId) context: %v", err)
	}
	if !resLiveBySID.Known || resLiveBySID.TotalTokens != 550 {
		t.Fatalf("unexpected live codex context by sessionId: %+v", resLiveBySID)
	}
	assertNoHostPathLeak(t, resLiveBySID, dataHome, w.Path, codexPath, "~/")
}

func TestMobileSignChatMessagesAndTranscriptImageScope(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	imgDir := t.TempDir()
	imgFile := filepath.Join(imgDir, "diagram.png")
	if err := os.WriteFile(imgFile, makeTestPNGBytes(t, 64, 48), 0o600); err != nil {
		t.Fatal(err)
	}
	msgs := []history.ChatMessage{{
		ID:   "m1",
		Role: "user",
		Blocks: []history.ChatBlock{{
			Type: "image-ref",
			Path: imgFile,
		}},
	}}
	h.SignChatMessages("claude", "sid-img-1", "", msgs)
	b := msgs[0].Blocks[0]
	if b.ImageRef == "" || b.Path != "diagram.png" {
		t.Fatalf("SignChatMessages did not sign or strip dir: %+v", b)
	}

	// 同 (agent, sessionId) 作用域放行。
	imgRes, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","agent":"claude","sessionId":"sid-img-1","maxPx":64}`))
	if err != nil || imgRes.Width != 64 || imgRes.Height != 48 {
		t.Fatalf("transcript image with matching session failed: res=%+v err=%v", imgRes, err)
	}
	// 跨 sessionId 或跨 agent 拒绝。
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","agent":"claude","sessionId":"sid-other"}`)); err == nil {
		t.Fatal("transcript image must reject mismatched sessionId")
	}
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","agent":"codex","sessionId":"sid-img-1"}`)); err == nil {
		t.Fatal("transcript image must reject mismatched agent")
	}

	// 活跃终端绑定匹配与失配校验。
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-img-1"})
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","terminal":"`+s.ID+`"}`)); err != nil {
		t.Fatalf("transcript image with matching live terminal failed: %v", err)
	}
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-img-2"})
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","terminal":"`+s.ID+`"}`)); err == nil {
		t.Fatal("transcript image must reject terminal after session changed")
	}
}

func TestMobileTaskShowAndReportReadSecurity(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	worker, err := d.startTerminal(w, []string{"/bin/cat"}, "codex", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	tpath := filepath.Join(t.TempDir(), "codex-sess.jsonl")
	_ = os.WriteFile(tpath, []byte("{}\n"), 0o600)
	worker.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "codex-sid-99", TranscriptPath: tpath})

	taskOK := store.NewID("k_")
	validReport := filepath.Join(w.Path, ".posse", "tasks", taskOK, "report.md")
	if err := os.MkdirAll(filepath.Dir(validReport), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validReport, []byte("# Task Report\n中文报告内容\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTaskWithOrigin(store.Task{
		ID: taskOK, Title: "Audit mobile bridge", Spec: "audit", WorkspaceID: w.ID,
		Worker: worker.ID, Agent: "codex", Status: store.TaskRunning, Summary: "in progress",
		Report: validReport, CreatedAt: time.Now(),
	}, &store.TaskOrigin{
		TaskID: taskOK, DiscussionKey: disc.Key, MemberID: "mb_1", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. task.show 返回完整安全跳转字段且零路径泄露。
	shown, err := h.TaskShow(ctx, taskOK)
	if err != nil {
		t.Fatalf("TaskShow: %v", err)
	}
	assertNoHostPathLeak(t, shown, validReport, tpath, w.Path)
	if shown.ID != taskOK || shown.WorktreeID != w.ProjectID+"::"+w.ID || shown.TerminalID != worker.ID ||
		!shown.WorkerRunning || shown.NativeSessionID != "codex-sid-99" || !shown.HasReport || shown.DiscussionKey != disc.Key {
		t.Fatalf("unexpected TaskShow result: %+v", shown)
	}

	// 2. task.report.read 安全读取工作区/项目 .posse/tasks 内的 UTF-8 报告。
	rep, err := h.TaskReportRead(ctx, taskOK)
	if err != nil {
		t.Fatalf("TaskReportRead valid: %v", err)
	}
	assertNoHostPathLeak(t, rep, validReport, w.Path)
	if rep.TaskID != taskOK || rep.Name != "report.md" || rep.Content != "# Task Report\n中文报告内容\n" {
		t.Fatalf("unexpected TaskReportRead: %+v", rep)
	}

	// 3. 拒绝叶节点符号链接。
	taskSymLeaf := store.NewID("k_")
	symLeaf := filepath.Join(w.Path, ".posse", "tasks", taskSymLeaf, "report.md")
	_ = os.MkdirAll(filepath.Dir(symLeaf), 0o755)
	if err := os.Symlink("/etc/hosts", symLeaf); err != nil {
		t.Fatal(err)
	}
	_ = d.store.AddTask(store.Task{
		ID: taskSymLeaf, Title: "sym leaf", Spec: "s", WorkspaceID: w.ID, Worker: "t_x", Status: store.TaskDone, Report: symLeaf, CreatedAt: time.Now(),
	})
	if _, err := h.TaskReportRead(ctx, taskSymLeaf); err == nil {
		t.Fatal("TaskReportRead must reject leaf symlink")
	}

	// 4. 拒绝中间目录符号链接逃逸。
	taskSymDir := store.NewID("k_")
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.md")
	_ = os.WriteFile(outsideFile, []byte("secret"), 0o600)
	symParent := filepath.Join(w.Path, ".posse", "tasks", taskSymDir)
	_ = os.MkdirAll(filepath.Dir(symParent), 0o755)
	if err := os.Symlink(outsideDir, symParent); err != nil {
		t.Fatal(err)
	}
	_ = d.store.AddTask(store.Task{
		ID: taskSymDir, Title: "sym dir", Spec: "s", WorkspaceID: w.ID, Worker: "t_x", Status: store.TaskDone, Report: filepath.Join(symParent, "secret.md"), CreatedAt: time.Now(),
	})
	if _, err := h.TaskReportRead(ctx, taskSymDir); err == nil {
		t.Fatal("TaskReportRead must reject parent symlink escape")
	}

	// 5. 拒绝越界普通文件（不在工作区、项目根或讨论根内）。
	taskOutside := store.NewID("k_")
	_ = d.store.AddTask(store.Task{
		ID: taskOutside, Title: "outside", Spec: "s", WorkspaceID: w.ID, Worker: "t_x", Status: store.TaskDone, Report: outsideFile, CreatedAt: time.Now(),
	})
	if _, err := h.TaskReportRead(ctx, taskOutside); err == nil {
		t.Fatal("TaskReportRead must reject out-of-bounds file")
	}

	// 6. 拒绝超大报告文件（> 2 MiB）与非 UTF-8 二进制文件。
	taskHuge := store.NewID("k_")
	hugePath := filepath.Join(w.Path, ".posse", "tasks", taskHuge, "huge.md")
	_ = os.MkdirAll(filepath.Dir(hugePath), 0o755)
	_ = os.WriteFile(hugePath, bytes.Repeat([]byte("a"), mobileTaskReportMaxBytes+1), 0o600)
	_ = d.store.AddTask(store.Task{
		ID: taskHuge, Title: "huge", Spec: "s", WorkspaceID: w.ID, Worker: "t_x", Status: store.TaskDone, Report: hugePath, CreatedAt: time.Now(),
	})
	if _, err := h.TaskReportRead(ctx, taskHuge); err == nil {
		t.Fatal("TaskReportRead must reject report exceeding size limit")
	}

	taskBin := store.NewID("k_")
	binPath := filepath.Join(w.Path, ".posse", "tasks", taskBin, "bin.dat")
	_ = os.MkdirAll(filepath.Dir(binPath), 0o755)
	_ = os.WriteFile(binPath, []byte{0xff, 0xfe, 0x00, 0x01}, 0o600)
	_ = d.store.AddTask(store.Task{
		ID: taskBin, Title: "bin", Spec: "s", WorkspaceID: w.ID, Worker: "t_x", Status: store.TaskDone, Report: binPath, CreatedAt: time.Now(),
	})
	if _, err := h.TaskReportRead(ctx, taskBin); err == nil {
		t.Fatal("TaskReportRead must reject binary non-UTF-8 report")
	}

	// 7. worktree 被删后仍允许读取项目根 .posse/tasks/<taskID>/ 下的持久报告，但拒绝其他路径。
	taskOrphan := store.NewID("k_")
	orphanReport := filepath.Join(w.Path, ".posse", "tasks", taskOrphan, "orphan.md")
	_ = os.MkdirAll(filepath.Dir(orphanReport), 0o755)
	_ = os.WriteFile(orphanReport, []byte("# Orphan Report\n"), 0o600)
	_ = d.store.AddTask(store.Task{
		ID: taskOrphan, Title: "orphan", Spec: "s", WorkspaceID: "w_deleted", Worker: "t_gone", Status: store.TaskDone, Report: orphanReport, CreatedAt: time.Now(),
	})
	orphanRes, err := h.TaskReportRead(ctx, taskOrphan)
	if err != nil || orphanRes.Content != "# Orphan Report\n" {
		t.Fatalf("orphan report under project .posse/tasks/<id> should be readable: res=%+v err=%v", orphanRes, err)
	}
	taskOrphanEscape := store.NewID("k_")
	_ = d.store.AddTask(store.Task{
		ID: taskOrphanEscape, Title: "orphan escape", Spec: "s", WorkspaceID: "w_deleted", Worker: "t_gone", Status: store.TaskDone, Report: validReport, CreatedAt: time.Now(),
	})
	if _, err := h.TaskReportRead(ctx, taskOrphanEscape); err == nil {
		t.Fatal("orphan task must not read another task's report directory")
	}
}

func TestMobileDiscussionShowQueueTasksAndAttachmentThumbEndToEnd(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	// 1. 准备讨论成员、真实运行中的 worker、带 TodoWrite 与 usage 的日志、带报告的托管子任务以及挂起审批卡。
	m := addMember(t, d, disc, "Keke", "claude")
	post := postTo(t, d, disc, "initial run", m.ID, "")
	exec := waitExec(t, d, post.Execution.ID, store.ExecRunning)
	worker := d.liveSession(exec.Worker)
	if worker == nil {
		t.Fatalf("expected live worker session %s", exec.Worker)
	}
	transcript := filepath.Join(t.TempDir(), "bot.jsonl")
	lines := strings.Join([]string{
		`{"type":"assistant","uuid":"a1","sessionId":"bot-sid-1","message":{"model":"claude-sonnet-4-5-20250929","role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"TodoWrite","input":{"todos":[{"content":"Check diff","status":"in_progress"}]}}],"usage":{"input_tokens":800,"output_tokens":200}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	worker.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "bot-sid-1", TranscriptPath: transcript})
	if err := d.store.UpdateMemberNativeSession(m.ID, "claude", "bot-sid-1", transcript, w.Path); err != nil {
		t.Fatal(err)
	}

	subTaskID := store.NewID("k_")
	subReport := filepath.Join(w.Path, ".posse", "tasks", subTaskID, "report.md")
	_ = os.MkdirAll(filepath.Dir(subReport), 0o755)
	_ = os.WriteFile(subReport, []byte("# Sub report"), 0o600)
	ended := time.Now().Add(-30 * time.Second)
	if err := d.store.AddTaskWithOrigin(store.Task{
		ID: subTaskID, Title: "Sub audit", Spec: "audit", Coordinator: worker.ID, WorkspaceID: w.ID,
		Worker: "t_sub", Agent: "codex", Status: store.TaskRunning,
		CreatedAt: time.Now().Add(-2 * time.Minute),
	}, &store.TaskOrigin{
		TaskID: subTaskID, DiscussionKey: disc.Key, MemberID: m.ID, CreatedAt: time.Now().Add(-2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishTask(subTaskID, store.TaskDone, "all good", subReport, ended); err != nil {
		t.Fatal(err)
	}

	// 挂起一条权限请求（带 AllowRoundEligible 与 BlockedSegments），验证 discussion.show 完整透传且脱敏。
	d.perms.mu.Lock()
	if d.perms.waits == nil {
		d.perms.waits = map[string]*permWaiter{}
	}
	d.perms.waits["perm_mob_1"] = &permWaiter{
		req: PermRequest{
			ID:                 "perm_mob_1",
			TerminalID:         worker.ID,
			ExecID:             exec.ID,
			Agent:              "claude",
			Tool:               "Bash",
			Summary:            "rm -rf build",
			FullCommand:        "rm -rf build",
			Workspace:          w.Path,
			BlockedSegments:    []string{"rm -rf build"},
			AllowRoundEligible: true,
			RoundDangerous:     false,
			CreatedAt:          time.Now(),
		},
		ch:           make(chan permOutcome, 1),
		isDiscussion: true,
	}
	d.perms.mu.Unlock()
	t.Cleanup(func() { d.perms.CancelTerminal(worker.ID) })

	// 2. 通过 mobile 链路上传图片并入队到 discussion.queue.enqueue，随后测试 attachment.thumb(queueId)、recall 与 attachment.thumb(recalledToken)。
	pngBytes := makeTestPNGBytes(t, 400, 300)
	stage := mustMobileDisc(t, d, "phone-1", "upload.begin", map[string]any{"name": "queue.png", "size": len(pngBytes)})["staged"].(string)
	mustMobileDisc(t, d, "phone-1", "upload.chunk", map[string]any{"staged": stage, "offset": 0, "content": pngBytes})
	mustMobileDisc(t, d, "phone-1", "upload.commit", map[string]any{"staged": stage})

	enq := mustMobileDisc(t, d, "phone-1", "queue.enqueue", map[string]any{
		"discussion":  disc.Key,
		"body":        "follow up",
		"target":      m.ID,
		"clientId":    "dq-mob-1",
		"attachments": []map[string]any{{"staged": stage}},
	})
	assertNoHostPathLeak(t, enq, w.Path, d.cfg.Home)
	qItem := enq["item"].(map[string]any)
	qID := qItem["id"].(string)
	attID := qItem["attachments"].([]any)[0].(map[string]any)["id"].(string)

	// 带 queueId 读取排队附件缩略图与原文件。
	thQueue := mustMobileDisc(t, d, "phone-1", "attachment.thumb", map[string]any{
		"discussion": disc.Key, "queueId": qID, "attachment": attID,
	})
	if thQueue["width"] != 400 || thQueue["height"] != 300 || len(thQueue["content"].([]byte)) == 0 {
		t.Fatalf("unexpected queue thumb: %+v", thQueue)
	}
	readQueue := mustMobileDisc(t, d, "phone-1", "attachment.read", map[string]any{
		"discussion": disc.Key, "queueId": qID, "attachment": attID,
	})
	if !bytes.Equal(readQueue["content"].([]byte), pngBytes) {
		t.Fatalf("queue attachment.read content mismatch: len=%d", len(readQueue["content"].([]byte)))
	}

	// 3. 验证 discussion.show 顶层字段（queuedDrafts, memberTasks[].hasReport, memberTodos, memberContext, permissions）且零路径泄露。
	shown := mustMobileDisc(t, d, "phone-1", "show", map[string]any{"discussion": disc.Key, "limit": 20})
	assertNoHostPathLeak(t, shown, w.Path, transcript, subReport, d.cfg.Home)

	drafts, _ := shown["queuedDrafts"].([]any)
	if len(drafts) != 1 || drafts[0].(map[string]any)["id"] != qID {
		t.Fatalf("discussion.show missing queuedDrafts: %+v", shown["queuedDrafts"])
	}
	mtMap, _ := shown["memberTasks"].(map[string]any)
	mtForMember, _ := mtMap[m.ID].(map[string]any)
	mtItems, _ := mtForMember["items"].([]any)
	if len(mtItems) == 0 {
		t.Fatalf("discussion.show missing memberTasks for %s: %+v", m.ID, shown["memberTasks"])
	}
	foundSub := false
	for _, rawIt := range mtItems {
		it := rawIt.(map[string]any)
		if it["id"] == "worker:"+subTaskID {
			foundSub = true
			if it["hasReport"] != true {
				t.Fatalf("memberTasks item missing hasReport=true: %+v", it)
			}
			if _, leaked := it["report"]; leaked {
				t.Fatalf("memberTasks item leaked report path: %+v", it)
			}
		}
	}
	if !foundSub {
		t.Fatalf("memberTasks missing subtask %s: %+v", subTaskID, mtItems)
	}

	todosMap, _ := shown["memberTodos"].(map[string]any)
	if mTodos, _ := todosMap[m.ID].([]any); len(mTodos) != 1 {
		t.Fatalf("discussion.show missing memberTodos: %+v", shown["memberTodos"])
	}
	ctxMap, _ := shown["memberContext"].(map[string]any)
	if mCtx, _ := ctxMap[m.ID].(map[string]any); mCtx == nil || mCtx["known"] != true {
		t.Fatalf("discussion.show missing memberContext: %+v", shown["memberContext"])
	}
	perms, _ := shown["permissions"].([]any)
	if len(perms) != 1 {
		t.Fatalf("discussion.show missing permissions: %+v", shown["permissions"])
	}
	permRow := perms[0].(map[string]any)
	if permRow["allowRoundEligible"] != true || len(permRow["blockedSegments"].([]any)) != 1 || filepath.IsAbs(permRow["workspace"].(string)) {
		t.Fatalf("unexpected permission row: %+v", permRow)
	}

	// 验证 since > 0 增量轮询同样返回顶层 queuedDrafts / memberTasks(hasReport) / memberTodos / memberContext / permissions 且零路径泄露。
	curDisc, _ := d.store.Discussion(disc.Key)
	delta := mustMobileDisc(t, d, "phone-1", "show", map[string]any{"discussion": disc.Key, "since": curDisc.Rev})
	assertNoHostPathLeak(t, delta, w.Path, transcript, subReport, d.cfg.Home)
	if delta["delta"] != true || len(delta["queuedDrafts"].([]any)) != 1 || len(delta["permissions"].([]any)) != 1 {
		t.Fatalf("unexpected delta discussion.show: %+v", delta)
	}
	if deltaMT := delta["memberTasks"].(map[string]any)[m.ID].(map[string]any)["items"].([]any); len(deltaMT) == 0 || deltaMT[0].(map[string]any)["hasReport"] != true {
		t.Fatalf("delta discussion.show missing memberTasks.hasReport: %+v", delta["memberTasks"])
	}

	// 4. recall + attachment.thumb(recalledToken) + 免重传重新 enqueue + resume + remove 全链路验证。
	recalled := mustMobileDisc(t, d, "phone-1", "queue.recall", map[string]any{"discussion": disc.Key, "id": qID})
	assertNoHostPathLeak(t, recalled, w.Path, d.cfg.Home)
	token := recalled["recalledToken"].(string)
	if token == "" {
		t.Fatalf("missing recalledToken: %+v", recalled)
	}
	thRecalled := mustMobileDisc(t, d, "phone-1", "attachment.thumb", map[string]any{
		"discussion": disc.Key, "recalledToken": token, "attachment": attID,
	})
	if thRecalled["width"] != 400 || thRecalled["height"] != 300 {
		t.Fatalf("unexpected recalled thumb: %+v", thRecalled)
	}
	reenq := mustMobileDisc(t, d, "phone-1", "queue.enqueue", map[string]any{
		"discussion":          disc.Key,
		"body":                "follow up edited",
		"target":              m.ID,
		"clientId":            "dq-mob-2",
		"recalledAttachments": []map[string]any{{"token": token, "attachmentId": attID}},
	})
	assertNoHostPathLeak(t, reenq, w.Path, d.cfg.Home)
	qID2 := reenq["item"].(map[string]any)["id"].(string)

	// 验证白名单一致性：所有讨论队列与附件方法均在 mobile.DiscussionMethods 中注册。
	for _, method := range []string{
		"discussion.queue.enqueue",
		"discussion.queue.recall",
		"discussion.queue.remove",
		"discussion.queue.sendNow",
		"discussion.queue.resume",
		"discussion.attachment.read",
		"discussion.attachment.thumb",
	} {
		if !mobile.IsDiscussionMethod(method) {
			t.Fatalf("%s missing from mobile.DiscussionMethods", method)
		}
	}

	resumed := mustMobileDisc(t, d, "phone-1", "queue.resume", map[string]any{"discussion": disc.Key})
	assertNoHostPathLeak(t, resumed, w.Path, d.cfg.Home)
	removed := mustMobileDisc(t, d, "phone-1", "queue.remove", map[string]any{"discussion": disc.Key, "id": qID2})
	assertNoHostPathLeak(t, removed, w.Path, d.cfg.Home)

	// 验证 queue.sendNow 也能经 mobile 桥接安全提升并零路径泄露。
	enq3 := mustMobileDisc(t, d, "phone-1", "queue.enqueue", map[string]any{
		"discussion": disc.Key,
		"body":       "urgent now",
		"target":     m.ID,
		"clientId":   "dq-mob-3",
	})
	qID3 := enq3["item"].(map[string]any)["id"].(string)
	sentNow := mustMobileDisc(t, d, "phone-1", "queue.sendNow", map[string]any{"discussion": disc.Key, "id": qID3})
	assertNoHostPathLeak(t, sentNow, w.Path, d.cfg.Home)
	if sentNow["message"].(map[string]any)["body"] != "urgent now" {
		t.Fatalf("unexpected queue.sendNow message: %+v", sentNow["message"])
	}

	// 确保 h (mobileHost) 也直接实现并通过编译校验。
	if _, err := h.Discussions(ctx, "phone-1", "discussion.show", json.RawMessage(`{"discussion":"`+disc.Key+`","limit":5}`)); err != nil {
		t.Fatalf("h.Discussions(discussion.show): %v", err)
	}
}
