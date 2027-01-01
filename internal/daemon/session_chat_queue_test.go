package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestSessionChatQueueAllowlists(t *testing.T) {
	methods := []string{
		"session.chat.queue.enqueue",
		"session.chat.queue.remove",
		"session.chat.queue.sendNow",
		"session.chat.queue.resume",
	}
	for _, m := range methods {
		w, ok := rpc.DesktopMethod(m)
		if !w || !ok {
			t.Fatalf("DesktopMethod(%q) = (%v, %v), want (true, true)", m, w, ok)
		}
		if _, allowed := hostCallAllowed(m); allowed {
			t.Fatalf("hostCallAllowed(%q) = true, want false", m)
		}
	}
}

func TestSessionChatQueueLifecyclePauseResumeSendNowAndCleanup(t *testing.T) {
	origSettle := chatQueueDequeueSettle
	chatQueueDequeueSettle = 25 * time.Millisecond
	t.Cleanup(func() { chatQueueDequeueSettle = origSettle })

	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	// 初始为 working 状态，模拟智能体运行中
	prev := host.AgentState{Status: agent.StatusWorking, SessionID: "sid-q1", At: time.Now()}
	s.SetAgent(prev)

	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())

	// 1. 终端子进程 peer 严禁入队
	badPeerRaw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "hijack", ExpectedSessionID: "sid-q1",
	})
	if _, err := d.sessionChatQueueEnqueue(termCtx, badPeerRaw); err == nil {
		t.Fatal("expected permission_denied from terminal peer")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 2. expectedSessionId 不匹配返回 conflict
	wrongSIDRaw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "wrong-sid", ExpectedSessionID: "sid-other",
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, wrongSIDRaw); err == nil {
		t.Fatal("expected conflict on mismatched expectedSessionId")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	// 3. 创建本机临时粘贴图与非临时用户文件，验证单图移出、安全回收与召回保留
	tmpImg1, err := os.CreateTemp("", "posse-paste-q1-*.png")
	if err != nil {
		t.Fatal(err)
	}
	tmpImg1Path := tmpImg1.Name()
	_ = tmpImg1.Close()
	t.Cleanup(func() { _ = os.Remove(tmpImg1Path) })

	tmpImg2, err := os.CreateTemp("", "posse-paste-q2-*.png")
	if err != nil {
		t.Fatal(err)
	}
	tmpImg2Path := tmpImg2.Name()
	_ = tmpImg2.Close()
	t.Cleanup(func() { _ = os.Remove(tmpImg2Path) })

	userFile := filepath.Join(t.TempDir(), "user-precious.png")
	if err := os.WriteFile(userFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 入队第一条（含 2 张图 + 文本）+ 校验 requestId 去重
	enq1Raw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal:          s.ID,
		RawText:           "first-item",
		Caption:           "first-item",
		ExpectedSessionID: "sid-q1",
		RequestID:         "qreq-1",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: tmpImg1Path, Name: filepath.Base(tmpImg1Path), IsImage: true, OwnedLocal: true, OnTarget: true},
			{Path: userFile, Name: "user-precious.png", IsImage: true, OwnedLocal: true, OnTarget: true},
		},
	})
	v1, err := d.sessionChatQueueEnqueue(guiCtx, enq1Raw)
	if err != nil {
		t.Fatalf("enqueue 1: %v", err)
	}
	res1 := v1.(rpc.SessionChatQueueResult)
	if len(res1.Queue.Items) != 1 || res1.Deduplicated {
		t.Fatalf("enqueue 1 result = %+v", res1)
	}
	v1Dup, err := d.sessionChatQueueEnqueue(guiCtx, enq1Raw)
	if err != nil {
		t.Fatalf("enqueue 1 dup: %v", err)
	}
	if !v1Dup.(rpc.SessionChatQueueResult).Deduplicated {
		t.Fatalf("expected deduplicated enqueue, got %+v", v1Dup)
	}

	// 移出第一条里的第 0 张图（安全临时图应被删；文本与第 1 张图保留且 Text 重建）
	idx0 := 0
	rmImgRaw, _ := json.Marshal(rpc.SessionChatQueueRemoveParams{
		Terminal:          s.ID,
		ItemID:            res1.ItemID,
		AttachmentIndex:   &idx0,
		ExpectedSessionID: "sid-q1",
	})
	vRmImg, err := d.sessionChatQueueRemove(guiCtx, rmImgRaw)
	if err != nil {
		t.Fatalf("remove single attachment: %v", err)
	}
	qAfterRm := vRmImg.(rpc.SessionChatQueueResult).Queue
	if len(qAfterRm.Items) != 1 || len(qAfterRm.Items[0].Attachments) != 1 {
		t.Fatalf("expected 1 item with 1 attachment, got %+v", qAfterRm)
	}
	if _, statErr := os.Stat(tmpImg1Path); !os.IsNotExist(statErr) {
		t.Fatalf("expected owned paste temp %s deleted, statErr=%v", tmpImg1Path, statErr)
	}
	if strings.Contains(qAfterRm.Items[0].Text, filepath.Base(tmpImg1Path)) {
		t.Fatalf("rebuilt text still contains removed attachment: %q", qAfterRm.Items[0].Text)
	}

	// 移出非临时目录文件（即便标记 OwnedLocal=true，安全护栏也绝不能删用户文件）
	rmUserRaw, _ := json.Marshal(rpc.SessionChatQueueRemoveParams{
		Terminal:          s.ID,
		ItemID:            res1.ItemID,
		AttachmentIndex:   &idx0,
		ExpectedSessionID: "sid-q1",
	})
	if _, err := d.sessionChatQueueRemove(guiCtx, rmUserRaw); err != nil {
		t.Fatalf("remove user attachment: %v", err)
	}
	if _, statErr := os.Stat(userFile); statErr != nil {
		t.Fatalf("non-temp user file must NEVER be deleted: %v", statErr)
	}

	// 入队第二条纯图消息：移出其唯一图片后整条自动移除；测试 SkipCleanup 召回保留文件
	enqImgOnlyRaw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal:          s.ID,
		ExpectedSessionID: "sid-q1",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: tmpImg2Path, Name: filepath.Base(tmpImg2Path), IsImage: true, OwnedLocal: true, OnTarget: true},
		},
	})
	vImgOnly, err := d.sessionChatQueueEnqueue(guiCtx, enqImgOnlyRaw)
	if err != nil {
		t.Fatalf("enqueue img-only: %v", err)
	}
	imgOnlyID := vImgOnly.(rpc.SessionChatQueueResult).ItemID
	recallRaw, _ := json.Marshal(rpc.SessionChatQueueRemoveParams{
		Terminal:          s.ID,
		ItemID:            imgOnlyID,
		SkipCleanup:       true,
		ExpectedSessionID: "sid-q1",
	})
	vRecall, err := d.sessionChatQueueRemove(guiCtx, recallRaw)
	if err != nil {
		t.Fatalf("recall remove: %v", err)
	}
	if vRecall.(rpc.SessionChatQueueResult).Removed == nil || len(vRecall.(rpc.SessionChatQueueResult).Removed.Attachments) != 1 {
		t.Fatalf("expected Removed item snapshot, got %+v", vRecall)
	}
	if _, statErr := os.Stat(tmpImg2Path); statErr != nil {
		t.Fatalf("SkipCleanup recall must preserve owned temp file: %v", statErr)
	}

	// 再入队一条纯图后移出唯一图片 -> 整条自动移除且清理临时图
	vImgOnly2, err := d.sessionChatQueueEnqueue(guiCtx, enqImgOnlyRaw)
	if err != nil {
		t.Fatalf("enqueue img-only 2: %v", err)
	}
	rmLastImgRaw, _ := json.Marshal(rpc.SessionChatQueueRemoveParams{
		Terminal:          s.ID,
		ItemID:            vImgOnly2.(rpc.SessionChatQueueResult).ItemID,
		AttachmentIndex:   &idx0,
		ExpectedSessionID: "sid-q1",
	})
	vRmLast, err := d.sessionChatQueueRemove(guiCtx, rmLastImgRaw)
	if err != nil {
		t.Fatalf("remove last img: %v", err)
	}
	if len(vRmLast.(rpc.SessionChatQueueResult).Queue.Items) != 1 {
		t.Fatalf("expected image-only item auto-removed, got %+v", vRmLast)
	}
	if _, statErr := os.Stat(tmpImg2Path); !os.IsNotExist(statErr) {
		t.Fatalf("expected tmpImg2 deleted on attachment remove, statErr=%v", statErr)
	}

	// 4. 再入队 second-item 与 third-item，然后下发手动 Escape 停止 -> 必须暂停队列，working->idle 不自动出队
	enq2Raw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "second-item", ExpectedSessionID: "sid-q1",
	})
	v2, err := d.sessionChatQueueEnqueue(guiCtx, enq2Raw)
	if err != nil {
		t.Fatalf("enqueue 2: %v", err)
	}
	id2 := v2.(rpc.SessionChatQueueResult).ItemID

	enq3Raw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "third-item", ExpectedSessionID: "sid-q1",
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, enq3Raw); err != nil {
		t.Fatalf("enqueue 3: %v", err)
	}

	stopRaw, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Keys: []string{"Escape"}, ExpectedSessionID: "sid-q1",
	})
	if _, err := d.sessionChatSend(guiCtx, stopRaw); err != nil {
		t.Fatalf("manual stop: %v", err)
	}
	snap := s.chatQueue.snapshot()
	if !snap.Paused || snap.PauseReason != "stopped" || len(snap.Items) != 3 {
		t.Fatalf("manual stop must pause non-empty queue, got %+v", snap)
	}

	// 触发 working -> idle，暂停期间绝不能自动发出
	idle1 := host.AgentState{Status: agent.StatusIdle, SessionID: "sid-q1", At: time.Now()}
	s.SetAgent(idle1)
	d.afterAgent(s, prev, idle1)
	time.Sleep(120 * time.Millisecond)
	if got := len(s.chatQueue.snapshot().Items); got != 3 {
		t.Fatalf("paused queue must not auto-dequeue, remaining=%d", got)
	}

	// 5. 恢复队列 -> 仅顺序出队第 1 条（first-item），第 2/3 条仍保留等待下一轮 idle
	resumeRaw, _ := json.Marshal(rpc.SessionChatQueueResumeParams{
		Terminal: s.ID, ExpectedSessionID: "sid-q1",
	})
	if _, err := d.sessionChatQueueResume(guiCtx, resumeRaw); err != nil {
		t.Fatalf("resume queue: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.chatQueue.mu.Lock()
		done := len(s.chatQueue.items) == 2 && s.chatQueue.inFlight == 0
		s.chatQueue.mu.Unlock()
		if done && strings.Contains(strings.Join(s.Screen(), "\n"), "first-item") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	snapAfterResume := s.chatQueue.snapshot()
	if len(snapAfterResume.Items) != 2 || snapAfterResume.Paused {
		t.Fatalf("expected 1 item auto-dequeued serially (2 left), got %+v", snapAfterResume)
	}
	if !strings.Contains(strings.Join(s.Screen(), "\n"), "first-item") {
		t.Fatalf("first-item not echoed on screen: %q", strings.Join(s.Screen(), "\n"))
	}

	// 6. working 状态下对 second-item 调 sendNow -> 先中断再发出，且绝不能触发 third-item 被抢发
	work2 := host.AgentState{Status: agent.StatusWorking, SessionID: "sid-q1", At: time.Now()}
	s.SetAgent(work2)
	go func() {
		time.Sleep(80 * time.Millisecond)
		idle2 := host.AgentState{Status: agent.StatusIdle, SessionID: "sid-q1", At: time.Now()}
		s.SetAgent(idle2)
		d.afterAgent(s, work2, idle2)
	}()
	sendNowRaw, _ := json.Marshal(rpc.SessionChatQueueSendNowParams{
		Terminal: s.ID, ItemID: id2, ExpectedSessionID: "sid-q1",
	})
	if _, err := d.sessionChatQueueSendNow(guiCtx, sendNowRaw); err != nil {
		t.Fatalf("sendNow: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	screen := strings.Join(s.Screen(), "\n")
	if !strings.Contains(screen, "second-item") {
		t.Fatalf("second-item not sent on sendNow, screen=%q", screen)
	}
	if strings.Contains(screen, "third-item") {
		t.Fatalf("third-item must not be prematurely dequeued during sendNow stopFirst, screen=%q", screen)
	}
	if got := len(s.chatQueue.snapshot().Items); got != 1 {
		t.Fatalf("expected 1 item (third-item) left, got %d", got)
	}

	// 7. 换会话（/clear）清空残留队列
	newSess := host.AgentState{Status: agent.StatusIdle, SessionID: "sid-q2", At: time.Now()}
	s.SetAgent(newSess)
	d.afterAgent(s, work2, newSess)
	if got := len(s.chatQueue.snapshot().Items); got != 0 {
		t.Fatalf("session change must clear queued items, got %d", got)
	}
}

func TestSessionChatQueueStreamPush(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "claude-q.jsonl")
	if err := os.WriteFile(tpath, []byte(`{"type":"user","uuid":"u1","timestamp":"2026-12-30T01:00:00Z","message":{"content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-stream", TranscriptPath: tpath, At: time.Now()})

	sock, deskID := startSessionChatServer(t, d)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var init rpc.SessionChatSubscribeInit
	conn, br, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal: s.ID,
		Desktop:  &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer conn.Close()

	// 通过 daemon 直接入队，验证订阅流实时收到 ChatFrameQueue
	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	enqRaw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "stream-queued-msg", ExpectedSessionID: "sid-stream",
	})
	go func() {
		time.Sleep(80 * time.Millisecond)
		_, _ = d.sessionChatQueueEnqueue(guiCtx, enqRaw)
	}()

	gotQueued := false
	for !gotQueued {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var frame rpc.SessionChatFrame
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatalf("unmarshal frame: %v", err)
		}
		if frame.Type == rpc.ChatFrameQueue && frame.Queue != nil && len(frame.Queue.Items) == 1 && frame.Queue.Items[0].RawText == "stream-queued-msg" {
			gotQueued = true
		}
	}
}

func TestSessionChatQueueReviewRegressions(t *testing.T) {
	origSettle := chatQueueDequeueSettle
	origGrace := chatQueueAwaitBusyGrace
	chatQueueDequeueSettle = 20 * time.Millisecond
	chatQueueAwaitBusyGrace = 2 * time.Second
	t.Cleanup(func() {
		chatQueueDequeueSettle = origSettle
		chatQueueAwaitBusyGrace = origGrace
	})

	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	// 忽略 SIGINT 并关闭 isig，避免测试发送 ctrl-c 时杀掉 stub 进程。
	s, err := d.launchTerminalLocked(w, []string{"/bin/sh", "-c", "trap '' INT; stty -isig 2>/dev/null; echo READY; exec /bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })
	readyDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(readyDeadline) {
		if strings.Contains(strings.Join(s.Screen(), "\n"), "READY") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())

	// 1. P0-1: 服务端重算 OwnedLocal，拒绝临时目录符号链接，自动接管客户端传 OwnedLocal=false 的真临时粘贴图
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-reg-1", At: time.Now()})
	realPaste, err := os.CreateTemp("", "posse-paste-reg-*.png")
	if err != nil {
		t.Fatal(err)
	}
	realPastePath := realPaste.Name()
	_ = realPaste.Close()
	t.Cleanup(func() { _ = os.Remove(realPastePath) })

	victim := filepath.Join(t.TempDir(), "victim.png")
	if err := os.WriteFile(victim, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(os.TempDir(), "posse-paste-symlink-reg.png")
	_ = os.Remove(symPath)
	if err := os.Symlink(victim, symPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(symPath) })

	enqSec, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal:          s.ID,
		RawText:           "sec-check",
		ExpectedSessionID: "sid-reg-1",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: realPastePath, IsImage: true, OwnedLocal: false, OnTarget: true},
			{Path: symPath, IsImage: true, OwnedLocal: true, OnTarget: true},
		},
	})
	vSec, err := d.sessionChatQueueEnqueue(guiCtx, enqSec)
	if err != nil {
		t.Fatalf("enqueue sec: %v", err)
	}
	secRes := vSec.(rpc.SessionChatQueueResult)
	if !secRes.Queue.Items[0].Attachments[0].OwnedLocal {
		t.Fatal("real paste temp must be marked OwnedLocal=true by server")
	}
	if secRes.Queue.Items[0].Attachments[1].OwnedLocal {
		t.Fatal("symlink in temp dir must NEVER be marked OwnedLocal=true")
	}
	rmSec, _ := json.Marshal(rpc.SessionChatQueueRemoveParams{
		Terminal: s.ID, ItemID: secRes.ItemID, ExpectedSessionID: "sid-reg-1",
	})
	if _, err := d.sessionChatQueueRemove(guiCtx, rmSec); err != nil {
		t.Fatalf("remove sec: %v", err)
	}
	if _, err := os.Stat(realPastePath); !os.IsNotExist(err) {
		t.Fatalf("real paste temp should be deleted on remove, err=%v", err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("symlink target victim must NEVER be deleted: %v", err)
	}
	if _, err := os.Lstat(symPath); err != nil {
		t.Fatalf("symlink itself must not be removed by cleanup: %v", err)
	}

	// 2. P2-6: 纯图带非空 Caption 但 RawText 为空时，移出唯一图片必须自动删除整条，不留僵尸空载荷
	realPaste2, err := os.CreateTemp("", "posse-paste-reg2-*.png")
	if err != nil {
		t.Fatal(err)
	}
	realPaste2Path := realPaste2.Name()
	_ = realPaste2.Close()
	t.Cleanup(func() { _ = os.Remove(realPaste2Path) })
	enqCapOnly, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal:          s.ID,
		Caption:           "仅展示说明",
		ExpectedSessionID: "sid-reg-1",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: realPaste2Path, IsImage: true, OnTarget: true},
		},
	})
	vCap, err := d.sessionChatQueueEnqueue(guiCtx, enqCapOnly)
	if err != nil {
		t.Fatalf("enqueue caption-only img: %v", err)
	}
	idx0 := 0
	rmCapImg, _ := json.Marshal(rpc.SessionChatQueueRemoveParams{
		Terminal: s.ID, ItemID: vCap.(rpc.SessionChatQueueResult).ItemID, AttachmentIndex: &idx0, ExpectedSessionID: "sid-reg-1",
	})
	vCapAfter, err := d.sessionChatQueueRemove(guiCtx, rmCapImg)
	if err != nil {
		t.Fatalf("remove caption-only img: %v", err)
	}
	if len(vCapAfter.(rpc.SessionChatQueueResult).Queue.Items) != 0 {
		t.Fatalf("caption-only image item must be removed when last attachment is removed, got %+v", vCapAfter)
	}

	// 3. P1-4: ctrl-c 与跨端 noteTerminalUserInput 中断键都能暂停非空队列
	enqA, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "q-one", ExpectedSessionID: "sid-reg-1",
	})
	enqB, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "q-two", ExpectedSessionID: "sid-reg-1",
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, enqA); err != nil {
		t.Fatalf("enqueue A: %v", err)
	}
	if _, err := d.sessionChatQueueEnqueue(guiCtx, enqB); err != nil {
		t.Fatalf("enqueue B: %v", err)
	}
	ctrlCRaw, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Keys: []string{"ctrl-c"}, ExpectedSessionID: "sid-reg-1",
	})
	if _, err := d.sessionChatSend(guiCtx, ctrlCRaw); err != nil {
		t.Fatalf("ctrl-c send: %v", err)
	}
	if snap := s.chatQueue.snapshot(); !snap.Paused || snap.PauseReason != "stopped" {
		t.Fatalf("ctrl-c must pause queue, got %+v", snap)
	}
	resRaw, _ := json.Marshal(rpc.SessionChatQueueResumeParams{
		Terminal: s.ID, ExpectedSessionID: "sid-reg-1",
	})
	if _, err := d.sessionChatQueueResume(guiCtx, resRaw); err != nil {
		t.Fatalf("resume: %v", err)
	}
	d.noteTerminalUserInput(s, []byte{0x1b})
	if snap := s.chatQueue.snapshot(); !snap.Paused || snap.PauseReason != "stopped" {
		t.Fatalf("cross-surface Esc via noteTerminalUserInput must pause queue, got %+v", snap)
	}

	// 4. P1-1: sendNow / 出队进行中并发 sessionChatSend 返回 CodeBusy；第 1 条刚提交、状态仍 idle 时迟到 Stop 或新入队绝不抢发第 2 条
	s.chatQueue.mu.Lock()
	s.chatQueue.inFlight = 1
	s.chatQueue.mu.Unlock()
	busySend, _ := json.Marshal(rpc.SessionChatSendParams{
		Terminal: s.ID, Text: "collide", Enter: true, ExpectedSessionID: "sid-reg-1",
	})
	if _, err := d.sessionChatSend(guiCtx, busySend); err == nil {
		t.Fatal("expected CodeBusy when inFlight > 0")
	} else {
		desktopErrorCode(t, err, rpc.CodeBusy)
	}
	s.chatQueue.mu.Lock()
	s.chatQueue.inFlight = 0
	s.chatQueue.mu.Unlock()

	// 模拟刚转 idle 并恢复队列：仅发 q-one，随后立即发迟到 Stop hook 与新入队 q-three，q-two 绝不能被抢发
	idleSt := host.AgentState{Status: agent.StatusIdle, SessionID: "sid-reg-1", At: time.Now()}
	s.SetAgent(idleSt)
	if _, err := d.sessionChatQueueResume(guiCtx, resRaw); err != nil {
		t.Fatalf("resume for serial check: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.chatQueue.mu.Lock()
		done := len(s.chatQueue.items) == 1 && s.chatQueue.inFlight == 0
		s.chatQueue.mu.Unlock()
		if done {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// 迟到 Stop hook 到达 + 新入队 q-three
	d.afterAgent(s, idleSt, host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: "sid-reg-1", At: time.Now()})
	enqC, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "q-three", ExpectedSessionID: "sid-reg-1",
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, enqC); err != nil {
		t.Fatalf("enqueue C: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if got := len(s.chatQueue.snapshot().Items); got != 2 {
		t.Fatalf("q-two must NOT be prematurely dequeued before new turn enters busy, remaining=%d", got)
	}

	// 5. P1-3: SessionEnd (exitAgentFor) 清空队列，退回裸 Shell 后入队/发送被 CodeConflict 拦截
	_, gen := s.agentIdentity()
	d.exitAgentFor(s, host.AgentState{Status: agent.StatusExited, Event: "SessionEnd", SessionID: "sid-reg-1", At: time.Now()}, gen, "sid-reg-1", true)
	if got := len(s.chatQueue.snapshot().Items); got != 0 {
		t.Fatalf("exitAgentFor must clear queue, got %d", got)
	}
	shellEnq, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: s.ID, RawText: "rm -rf /",
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, shellEnq); err == nil {
		t.Fatal("enqueue on bare shell must be rejected")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	// 6. P1-2: Antigravity 前台运行工具子命令期间队列操作不误报 409，applyAntigravityIdentity 切会话清空暂停队列
	d.handoff.startMu.RLock()
	as, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "antigravity", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch antigravity stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{as}, time.Second) })
	as.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "agy-sid-1", At: time.Now()})
	agyEnq, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: as.ID, RawText: "while-running-tool", ExpectedSessionID: "agy-sid-1",
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, agyEnq); err != nil {
		t.Fatalf("antigravity enqueue while foreground is child process should succeed: %v", err)
	}
	as.chatQueue.pauseIfNonEmpty("stopped", "")
	applyAntigravityIdentity(as, "agy-sid-2", "New Title", "")
	if snap := as.chatQueue.snapshot(); len(snap.Items) != 0 || snap.Paused {
		t.Fatalf("applyAntigravityIdentity session switch must clear paused queue, got %+v", snap)
	}

	// 7. P2-6: takeForTransfer + importHandoff 保留队列且不误删临时图
	trPaste, err := os.CreateTemp("", "posse-paste-xfer-*.png")
	if err != nil {
		t.Fatal(err)
	}
	trPastePath := trPaste.Name()
	_ = trPaste.Close()
	t.Cleanup(func() { _ = os.Remove(trPastePath) })
	as.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "agy-sid-2", At: time.Now()})
	xferEnq, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal: as.ID, RawText: "keep-across-restart", ExpectedSessionID: "agy-sid-2",
		Attachments: []rpc.SessionChatQueueAttachment{{Path: trPastePath, IsImage: true, OnTarget: true}},
	})
	if _, err := d.sessionChatQueueEnqueue(guiCtx, xferEnq); err != nil {
		t.Fatalf("enqueue xfer: %v", err)
	}
	tr := as.chatQueue.takeForTransfer()
	if _, err := os.Stat(trPastePath); err != nil {
		t.Fatalf("takeForTransfer must preserve temp image: %v", err)
	}
	var dst sessionChatQueue
	dst.importHandoff(tr)
	if snap := dst.snapshot(); len(snap.Items) != 1 || snap.Items[0].RawText != "keep-across-restart" {
		t.Fatalf("importHandoff mismatch: %+v", snap)
	}
	dst.closeAndCleanup()
	if _, err := os.Stat(trPastePath); !os.IsNotExist(err) {
		t.Fatalf("closeAndCleanup must remove transferred temp image, err=%v", err)
	}
}

func TestSessionChatQueueAttachmentTextPreservedAndAwaitBusyGraceNoStall(t *testing.T) {
	origSettle := chatQueueDequeueSettle
	origGrace := chatQueueAwaitBusyGrace
	chatQueueDequeueSettle = 15 * time.Millisecond
	chatQueueAwaitBusyGrace = 80 * time.Millisecond
	t.Cleanup(func() {
		chatQueueDequeueSettle = origSettle
		chatQueueAwaitBusyGrace = origGrace
	})

	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-att-text", At: time.Now()})

	img, err := os.CreateTemp("", "posse-paste-text-*.png")
	if err != nil {
		t.Fatal(err)
	}
	imgPath := img.Name()
	_ = img.Close()
	t.Cleanup(func() { _ = os.Remove(imgPath) })

	// 1. 带附件入队但仅填 Text（未填 RawText）：绝不能丢弃用户文字
	enqTextAtt, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal:          s.ID,
		Text:              "请帮我排查截图里的报错",
		ExpectedSessionID: "sid-att-text",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: imgPath, Name: filepath.Base(imgPath), IsImage: true, OnTarget: true},
		},
	})
	v1, err := d.sessionChatQueueEnqueue(guiCtx, enqTextAtt)
	if err != nil {
		t.Fatalf("enqueue text+att: %v", err)
	}
	item1 := v1.(rpc.SessionChatQueueResult).Queue.Items[0]
	if item1.RawText != "请帮我排查截图里的报错" || item1.Caption != "请帮我排查截图里的报错" {
		t.Fatalf("expected user text preserved in RawText/Caption, got %+v", item1)
	}
	if !strings.Contains(item1.Text, "请帮我排查截图里的报错") || !strings.Contains(item1.Text, filepath.Base(imgPath)) {
		t.Fatalf("payload missing text or attachment path: %q", item1.Text)
	}

	// 桌面端纯图入队（RawText 为空、Text 仅为附件路径串）：不应把路径重复塞进 RawText
	desktopImgOnlyPayload := buildChatQueuePayload("", nil, []rpc.SessionChatQueueAttachment{{Path: imgPath, IsImage: true}}, s.BracketedPaste())
	enqDeskImgOnly, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
		Terminal:          s.ID,
		Text:              desktopImgOnlyPayload,
		ExpectedSessionID: "sid-att-text",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: imgPath, Name: filepath.Base(imgPath), IsImage: true, OnTarget: true},
		},
	})
	vDesk, err := d.sessionChatQueueEnqueue(guiCtx, enqDeskImgOnly)
	if err != nil {
		t.Fatalf("enqueue desktop pure-image: %v", err)
	}
	deskItem := vDesk.(rpc.SessionChatQueueResult).Queue.Items[1]
	if deskItem.RawText != "" {
		t.Fatalf("desktop pure-image enqueue must keep RawText empty, got %q", deskItem.RawText)
	}
	// 清空队列再测 awaitBusyAfter 宽限到期自动唤醒，避免前面临时图干扰
	s.chatQueue.clearAndCleanup()

	// 2. 宽限期到期自动唤醒：连续排队 2 条消息，终端始终保持 idle（模拟未观察到 working 切换），
	// 第 1 条发出后第 2 条不应永久停摆，须在 awaitBusyAfter 宽限（80ms）到期后自动投递。
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-att-text", At: time.Now()})
	for _, msg := range []string{"grace-first-msg", "grace-second-msg"} {
		raw, _ := json.Marshal(rpc.SessionChatQueueEnqueueParams{
			Terminal:          s.ID,
			RawText:           msg,
			ExpectedSessionID: "sid-att-text",
		})
		if _, err := d.sessionChatQueueEnqueue(guiCtx, raw); err != nil {
			t.Fatalf("enqueue %s: %v", msg, err)
		}
	}
	prevWork := host.AgentState{Status: agent.StatusWorking, SessionID: "sid-att-text", At: time.Now()}
	idleNow := host.AgentState{Status: agent.StatusIdle, SessionID: "sid-att-text", At: time.Now()}
	s.SetAgent(idleNow)
	d.afterAgent(s, prevWork, idleNow)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		screen := strings.Join(s.Screen(), "\n")
		if len(s.chatQueue.snapshot().Items) == 0 &&
			strings.Contains(screen, "grace-first-msg") &&
			strings.Contains(screen, "grace-second-msg") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	screen := strings.Join(s.Screen(), "\n")
	if len(s.chatQueue.snapshot().Items) != 0 || !strings.Contains(screen, "grace-first-msg") || !strings.Contains(screen, "grace-second-msg") {
		t.Fatalf("queued item stalled after awaitBusyAfter grace expiry: remaining=%d screen=%q", len(s.chatQueue.snapshot().Items), screen)
	}
}
