package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"posse/internal/agent"
	"posse/internal/chatfeed"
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

func assertErrNoHostPath(t *testing.T, err error, forbidden ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	msg := err.Error()
	for _, needle := range forbidden {
		if needle != "" && strings.Contains(msg, needle) {
			t.Fatalf("error leaked host path %q: %s", needle, msg)
		}
	}
	if strings.ContainsAny(msg, `/\`) {
		t.Fatalf("error message contains path separator: %s", msg)
	}
}

func uploadStagedForMobileChat(t *testing.T, h mobileHost, device, name string, data []byte) string {
	t.Helper()
	ctx := context.Background()
	beginRaw, _ := json.Marshal(map[string]any{"name": name, "size": len(data)})
	begunAny, err := h.SessionChatQueueRPC(ctx, device, "session.chat.upload.begin", beginRaw)
	if err != nil {
		t.Fatalf("upload.begin(%s): %v", name, err)
	}
	staged := begunAny.(map[string]any)["staged"].(string)
	chunkRaw, _ := json.Marshal(map[string]any{"staged": staged, "offset": 0, "content": data})
	if _, err := h.SessionChatQueueRPC(ctx, device, "session.chat.upload.chunk", chunkRaw); err != nil {
		t.Fatalf("upload.chunk(%s): %v", name, err)
	}
	commitRaw, _ := json.Marshal(map[string]any{"staged": staged})
	if _, err := h.SessionChatQueueRPC(ctx, device, "session.chat.upload.commit", commitRaw); err != nil {
		t.Fatalf("upload.commit(%s): %v", name, err)
	}
	return staged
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

	// 1. 拒绝入参携带宿主机 path（顶层、attachments[].path、attachments[].path=null 与未知嵌套键均拦截，Nit-1）。
	for _, raw := range []string{
		`{"terminal":"` + s.ID + `","rawText":"hi","path":"/etc/passwd"}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","attachments":[{"path":"/etc/passwd","isImage":true}]}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","attachments":[{"path":null,"staged":"u_00000000000000000000000000000000"}]}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","attachments":[{"staged":"u_00000000000000000000000000000000","extra":1}]}`,
		`{"terminal":"` + s.ID + `","rawText":"hi","caller":"t_fake"}`,
	} {
		_, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(raw))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("enqueue(%s) = %v, want bad_request", raw, err)
		}
	}
	// session.chat.upload.begin 同样拒绝未知字段。
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.upload.begin", json.RawMessage(`{"name":"a.png","size":1,"extra":true}`)); err == nil {
		t.Fatal("upload.begin with unknown field should fail")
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
	attOut := res.Queue.Items[0].Attachments[0]
	imgRef := attOut.ImageRef
	if imgRef == "" || attOut.Handle != imgRef || attOut.Name != "identity.png" {
		t.Fatalf("missing handle/imageRef or name: %+v", attOut)
	}

	// 验证附件落盘在专有 chat-queue-uploads 目录而非公共 t 目录（P0-2）。
	snapRaw := s.chatQueue.snapshot()
	diskPath := snapRaw.Items[0].Attachments[0].Path
	if !strings.Contains(diskPath, filepath.Join(d.cfg.Home, mobileChatQueueUploadDir)) {
		t.Fatalf("expected mobile queue upload under chat-queue-uploads, got %s", diskPath)
	}
	// 将目录 mtime 回拨 25 小时并跑 cleanMobileChatQueueUploads，在队附件绝不被误删（P0-2）。
	oldTime := time.Now().Add(-25 * time.Hour)
	_ = os.Chtimes(filepath.Dir(diskPath), oldTime, oldTime)
	d.cleanMobileChatQueueUploads()
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("in-queue attachment was deleted after 25h: %v", err)
	}

	// 同 requestId 重试（即使 staged 已被清理）必须幂等命中去重，不报 upload_expired。
	dupAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", enqReq)
	if err != nil {
		t.Fatalf("dedup retry failed: %v", err)
	}
	if dupRes := dupAny.(mobile.ChatQueueResult); !dupRes.Deduplicated || dupRes.ItemID != res.ItemID {
		t.Fatalf("expected deduplicated=true with itemId=%s, got %+v", res.ItemID, dupRes)
	}

	// Nit-1：不带 staged 的纯文本 requestId 去重同样回填 itemId。
	plainReq := json.RawMessage(`{"terminal":"` + s.ID + `","rawText":"plain dedup","requestId":"req-plain-1","expectedSessionId":"sid-q1"}`)
	p1Any, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", plainReq)
	if err != nil {
		t.Fatal(err)
	}
	p1 := p1Any.(mobile.ChatQueueResult)
	p2Any, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", plainReq)
	if err != nil {
		t.Fatal(err)
	}
	p2 := p2Any.(mobile.ChatQueueResult)
	if !p2.Deduplicated || p2.ItemID != p1.ItemID || p2.ItemID == "" {
		t.Fatalf("plain dedup missing itemId: p1=%+v p2=%+v", p1, p2)
	}
	// 删除纯文本条以免干扰后续断言。
	_, _ = h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", json.RawMessage(`{"terminal":"`+s.ID+`","itemId":"`+p1.ItemID+`"}`))

	// 3. session.chat.image 严格作用域绑定与路径拒绝测试。
	imgRes, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+imgRef+`","terminal":"`+s.ID+`","maxPx":160}`))
	if err != nil {
		t.Fatalf("session.chat.image valid: %v", err)
	}
	if imgRes.Width != 320 || imgRes.Height != 200 || len(imgRes.Data) == 0 {
		t.Fatalf("unexpected image preview: %dx%d len=%d", imgRes.Width, imgRes.Height, len(imgRes.Data))
	}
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

	// 4. 召回编辑（remove + skipCleanup:true）返回安全 handle/imageRef 且零路径，随后可免重传重新入队。
	rmRaw, _ := json.Marshal(map[string]any{
		"terminal": s.ID, "itemId": res.ItemID, "skipCleanup": true, "expectedSessionId": "sid-q1",
	})
	rmAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", rmRaw)
	if err != nil {
		t.Fatalf("queue.remove: %v", err)
	}
	rmRes := rmAny.(mobile.ChatQueueResult)
	assertNoHostPathLeak(t, rmRes, d.cfg.Home, w.Path, os.TempDir())
	if rmRes.Removed == nil || len(rmRes.Removed.Attachments) != 1 || rmRes.Removed.Attachments[0].Handle != imgRef {
		t.Fatalf("unexpected removed item: %+v", rmRes.Removed)
	}
	// 跨终端禁止借用该 handle 重新入队。
	crossReenq, _ := json.Marshal(map[string]any{
		"terminal": other.ID, "rawText": "steal",
		"attachments": []map[string]any{{"handle": imgRef, "name": "identity.png", "isImage": true}},
	})
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", crossReenq); err == nil {
		t.Fatal("cross-terminal handle enqueue should be rejected")
	}
	// 同终端可免重传重新入队。
	reenq, _ := json.Marshal(map[string]any{
		"terminal": s.ID, "rawText": "edited text", "expectedSessionId": "sid-q1",
		"attachments": []map[string]any{{"handle": imgRef, "name": "identity.png", "isImage": true}},
	})
	reenqAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", reenq)
	if err != nil {
		t.Fatalf("re-enqueue with handle: %v", err)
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

	// 7. staged 文件被掉包为符号链接时必须被拒绝且不泄露路径。
	symStage := uploadStagedForMobileChat(t, h, "phone-a", "evil.png", []byte("abcd"))
	stageRoot, _ := d.mobileStage("phone-a")
	dataFile := filepath.Join(stageRoot, symStage, "data")
	_ = os.Remove(dataFile)
	if err := os.Symlink("/etc/hosts", dataFile); err != nil {
		t.Fatal(err)
	}
	_, err = h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(`{"terminal":"`+s.ID+`","rawText":"sym","attachments":[{"staged":"`+symStage+`","isImage":true}]}`))
	assertErrNoHostPath(t, err, d.cfg.Home, stageRoot)
}

// P0-2 + P1-2 + P1-4 回归：非图片附件召回复用、单删纯图末图零路径泄露、skipCleanup=false 立即清盘与重放拦截、同句柄多份隔离、24h 租约过期回收。
func TestMobileChatQueueNonImageRecallSingleDeleteAndLifecycle(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", `printf '\033[?2004hREADY\n'; cat`}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	waitScreen(t, s, "READY")
	s.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-life"})

	// 1. P0-2：非图片附件（notes.txt）签发 Handle（ImageRef 为空），session.chat.image 拒绝文本文件，召回后可凭 Handle 重入队。
	txtStaged := uploadStagedForMobileChat(t, h, "phone-a", "notes.txt", []byte("important spec"))
	enqTxtAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"see notes","expectedSessionId":"sid-life","attachments":[{"staged":"`+txtStaged+`","name":"notes.txt","isImage":false}]}`,
	))
	if err != nil {
		t.Fatalf("enqueue non-image: %v", err)
	}
	enqTxt := enqTxtAny.(mobile.ChatQueueResult)
	assertNoHostPathLeak(t, enqTxt, d.cfg.Home, w.Path)
	txtAtt := enqTxt.Queue.Items[0].Attachments[0]
	if txtAtt.Handle == "" || txtAtt.ImageRef != "" || txtAtt.IsImage {
		t.Fatalf("unexpected non-image attachment metadata: %+v", txtAtt)
	}
	// session.chat.image 必须拒绝非图片文件，绝不泄露文本内容。
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+txtAtt.Handle+`","terminal":"`+s.ID+`"}`)); err == nil {
		t.Fatal("session.chat.image must reject non-image queue attachment")
	}
	// 召回编辑（skipCleanup=true）后凭 handle 重新入队。
	recallTxtAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", json.RawMessage(
		`{"terminal":"`+s.ID+`","itemId":"`+enqTxt.ItemID+`","skipCleanup":true,"expectedSessionId":"sid-life"}`,
	))
	if err != nil {
		t.Fatalf("recall non-image: %v", err)
	}
	recallTxt := recallTxtAny.(mobile.ChatQueueResult)
	if recallTxt.Removed == nil || recallTxt.Removed.Attachments[0].Handle != txtAtt.Handle {
		t.Fatalf("recalled non-image missing handle: %+v", recallTxt.Removed)
	}
	reenqTxtAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"edited notes","expectedSessionId":"sid-life","attachments":[{"handle":"`+txtAtt.Handle+`","name":"notes.txt","isImage":false}]}`,
	))
	if err != nil {
		t.Fatalf("re-enqueue non-image with handle: %v", err)
	}
	reenqTxt := reenqTxtAny.(mobile.ChatQueueResult)

	// 2. P1-4：同句柄再提交一份时自动拷贝到独立 q_<16hex> 目录，删第一条不影响第二条磁盘文件。
	dupItemAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"second copy","expectedSessionId":"sid-life","attachments":[{"handle":"`+txtAtt.Handle+`","name":"notes.txt","isImage":false}]}`,
	))
	if err != nil {
		t.Fatalf("enqueue second copy from in-queue handle: %v", err)
	}
	dupItem := dupItemAny.(mobile.ChatQueueResult)
	snapTwo := s.chatQueue.snapshot()
	if len(snapTwo.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(snapTwo.Items))
	}
	path1 := snapTwo.Items[0].Attachments[0].Path
	path2 := snapTwo.Items[1].Attachments[0].Path
	if path1 == path2 {
		t.Fatalf("duplicate handle enqueue must isolate into separate directories: %s", path1)
	}
	// 删除第一条（skipCleanup=false）：立即删除 path1 目录，不影响 path2；已删句柄禁止重放。
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", json.RawMessage(
		`{"terminal":"`+s.ID+`","itemId":"`+reenqTxt.ItemID+`","skipCleanup":false,"expectedSessionId":"sid-life"}`,
	)); err != nil {
		t.Fatalf("remove first item: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path1)); !os.IsNotExist(err) {
		t.Fatalf("removed queue attachment dir still exists: %s", filepath.Dir(path1))
	}
	if _, err := os.Stat(path2); err != nil {
		t.Fatalf("second item file was unexpectedly deleted: %v", err)
	}
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"replay deleted","expectedSessionId":"sid-life","attachments":[{"handle":"`+txtAtt.Handle+`","name":"notes.txt","isImage":false}]}`,
	)); err == nil {
		t.Fatal("replaying removed handle must be rejected")
	}
	_, _ = h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", json.RawMessage(
		`{"terminal":"`+s.ID+`","itemId":"`+dupItem.ItemID+`","skipCleanup":false,"expectedSessionId":"sid-life"}`,
	))

	// 3. P1-2：纯图消息单删最后一张附件（attachmentIndex=0），removed.rawText 与 caption 绝不回退 it.Text 泄露路径。
	imgStaged := uploadStagedForMobileChat(t, h, "phone-a", "only.png", makeTestPNGBytes(t, 64, 64))
	imgOnlyAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","expectedSessionId":"sid-life","attachments":[{"staged":"`+imgStaged+`","name":"only.png","isImage":true}]}`,
	))
	if err != nil {
		t.Fatalf("enqueue image-only: %v", err)
	}
	imgOnly := imgOnlyAny.(mobile.ChatQueueResult)
	imgOnlyHandle := imgOnly.Queue.Items[0].Attachments[0].Handle
	imgOnlyPath := s.chatQueue.snapshot().Items[0].Attachments[0].Path

	rmSingleAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", json.RawMessage(
		`{"terminal":"`+s.ID+`","itemId":"`+imgOnly.ItemID+`","attachmentIndex":0,"expectedSessionId":"sid-life"}`,
	))
	if err != nil {
		t.Fatalf("remove single last attachment: %v", err)
	}
	rmSingle := rmSingleAny.(mobile.ChatQueueResult)
	assertNoHostPathLeak(t, rmSingle, d.cfg.Home, w.Path, imgOnlyPath)
	if rmSingle.Removed == nil || rmSingle.Removed.RawText != "" || rmSingle.Removed.Caption != "" {
		t.Fatalf("single-attachment removal leaked text/caption: %+v", rmSingle.Removed)
	}
	// 确认磁盘文件已立即清除，且旧 imageRef 不能再读取。
	if _, err := os.Stat(filepath.Dir(imgOnlyPath)); !os.IsNotExist(err) {
		t.Fatalf("single-attachment removal did not delete dir: %s", filepath.Dir(imgOnlyPath))
	}
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+imgOnlyHandle+`","terminal":"`+s.ID+`"}`)); err == nil {
		t.Fatal("deleted queue image handle must be rejected by session.chat.image")
	}

	// 4. P1-4：召回租约超过 24h 后自动失效并被 cleanMobileChatQueueUploads 清理。
	expStaged := uploadStagedForMobileChat(t, h, "phone-a", "expire.png", makeTestPNGBytes(t, 32, 32))
	expEnqAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"will expire","expectedSessionId":"sid-life","attachments":[{"staged":"`+expStaged+`","name":"expire.png","isImage":true}]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	expEnq := expEnqAny.(mobile.ChatQueueResult)
	expHandle := expEnq.Queue.Items[0].Attachments[0].Handle
	expPath := s.chatQueue.snapshot().Items[0].Attachments[0].Path
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.remove", json.RawMessage(
		`{"terminal":"`+s.ID+`","itemId":"`+expEnq.ItemID+`","skipCleanup":true,"expectedSessionId":"sid-life"}`,
	)); err != nil {
		t.Fatal(err)
	}
	origNow := mobileChatQueueNow
	t.Cleanup(func() { mobileChatQueueNow = origNow })
	mobileChatQueueNow = func() time.Time { return time.Now().Add(25 * time.Hour) }
	d.cleanMobileChatQueueUploads()
	if _, err := os.Stat(filepath.Dir(expPath)); !os.IsNotExist(err) {
		t.Fatalf("expired recall dir was not reaped: %s", filepath.Dir(expPath))
	}
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+expHandle+`","terminal":"`+s.ID+`"}`)); err == nil {
		t.Fatal("expired recall handle must be rejected")
	}
}

// P1-1 + P1-3 回归：伪造 agent="queue"、大小写别名、跨会话冒签、空 refSID 跨 /clear 串用、错误消息零路径泄露。
func TestMobileSignChatMessagesDomainSeparationAndErrorSanitization(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	imgDir := t.TempDir()
	imgFile := filepath.Join(imgDir, "diagram.png")
	if err := os.WriteFile(imgFile, makeTestPNGBytes(t, 64, 48), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. P1-3：agent="queue" 绝不签发任何句柄，且 ResolveChatTranscriptPath 直接拒绝。
	if _, ok := h.ResolveChatTranscriptPath(ctx, "queue", "t_1:sid_1", imgFile); ok {
		t.Fatal("ResolveChatTranscriptPath must reject agent=queue")
	}
	spoofMsgs := []history.ChatMessage{{ID: "m0", Role: "user", Blocks: []history.ChatBlock{{Type: "image-ref", Path: imgFile}}}}
	h.SignChatMessages("queue", "t_1:sid_1", "", spoofMsgs)
	if spoofMsgs[0].Blocks[0].ImageRef != "" {
		t.Fatalf("SignChatMessages unexpectedly signed agent=queue: %+v", spoofMsgs[0].Blocks[0])
	}

	// 2. P1-3：大小写别名 agent="Claude" 归一化后签发成功，且 session.chat.image 正常读取。
	msgs := []history.ChatMessage{{ID: "m1", Role: "user", Blocks: []history.ChatBlock{{Type: "image-ref", Path: imgFile}}}}
	h.SignChatMessages("Claude", "sid-img-1", "", msgs)
	b := msgs[0].Blocks[0]
	if b.ImageRef == "" || b.Path != "diagram.png" {
		t.Fatalf("SignChatMessages(Claude) failed: %+v", b)
	}
	imgRes, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","agent":"claude","sessionId":"sid-img-1","maxPx":64}`))
	if err != nil || imgRes.Width != 64 || imgRes.Height != 48 {
		t.Fatalf("transcript image with normalized agent failed: res=%+v err=%v", imgRes, err)
	}

	// 3. P1-3：密码学域分离——合法的历史消息 imageRef 绝不能充当排队句柄入队。
	s, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-img-1"})
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"inject","attachments":[{"imageRef":"`+b.ImageRef+`","isImage":true}]}`,
	)); err == nil {
		t.Fatal("transcript imageRef must not be accepted as a queue handle")
	}

	// 4. P1-3：空 refSID 排队句柄在终端切到新会话（/clear 或 /resume）后必须严格失配拒绝。
	sEmpty, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	sEmpty.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: ""})
	st0 := uploadStagedForMobileChat(t, h, "phone-a", "early.png", makeTestPNGBytes(t, 32, 32))
	earlyAny, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+sEmpty.ID+`","rawText":"early","attachments":[{"staged":"`+st0+`","isImage":true}]}`,
	))
	if err != nil {
		t.Fatalf("enqueue before sessionId: %v", err)
	}
	earlyHandle := earlyAny.(mobile.ChatQueueResult).Queue.Items[0].Attachments[0].Handle
	// 终端切入新会话 sid-new：严格 refSID == curSID 校验必须拒绝旧的空 refSID 句柄。
	sEmpty.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-new"})
	if _, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+earlyHandle+`","terminal":"`+sEmpty.ID+`"}`)); err == nil {
		t.Fatal("empty-refSID queue handle must be rejected after terminal obtains sid-new")
	}
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+sEmpty.ID+`","rawText":"reuse","attachments":[{"handle":"`+earlyHandle+`","isImage":true}]}`,
	)); err == nil {
		t.Fatal("empty-refSID queue handle must not be reusable after terminal obtains sid-new")
	}

	// 5. P1-3：跨会话指定他人 transcriptPath 必须被 ResolveChatTranscriptPath 拒绝。
	dataHome := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: dataHome}
	sidA := "aaaaaaaa-1111-4222-8333-444444444444"
	pathA := filepath.Join(dataHome, ".claude", "projects", "-p", sidA+".jsonl")
	_ = os.MkdirAll(filepath.Dir(pathA), 0o755)
	_ = os.WriteFile(pathA, []byte("{}\n"), 0o600)
	if _, ok := h.ResolveChatTranscriptPath(ctx, "claude", "bbbbbbbb-1111-4222-8333-444444444444", pathA); ok {
		t.Fatal("ResolveChatTranscriptPath must reject cross-session transcriptPath")
	}
	if got, ok := h.ResolveChatTranscriptPath(ctx, "Claude", sidA, ""); !ok || got != pathA {
		t.Fatalf("ResolveChatTranscriptPath valid = (%q, %v), want (%q, true)", got, ok, pathA)
	}

	// 6. P1-1：删除底层图片后调用 session.chat.image，错误消息绝不能包含宿主机绝对路径。
	_ = os.Remove(imgFile)
	_, err = h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+b.ImageRef+`","agent":"claude","sessionId":"sid-img-1"}`))
	assertErrNoHostPath(t, err, imgDir, imgFile, d.cfg.Home)
}

// P2-1 回归：手机端在 starting 或刚落回 idle 的 150ms 出队窗口发软停键，写 PTY 前即原子暂停队列。
func TestMobileTerminalSendPausesQueueBeforeInterruptInStartingAndIdle(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	s, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	s.SetAgent(term.AgentState{Status: agent.StatusStarting, SessionID: "sid-stop"})

	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"do not send after stop","expectedSessionId":"sid-stop"}`,
	)); err != nil {
		t.Fatal(err)
	}
	mt := h.Terminal(s.ID)
	if err := mt.Send([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}
	if snap := s.chatQueue.snapshot(); !snap.Paused || snap.PauseReason != "stopped" {
		t.Fatalf("expected queue paused on Esc in starting state, got %+v", snap)
	}

	// 恢复后置 StatusIdle，发送 Ctrl+C 同样必须在写 PTY 前暂停队列。
	if _, err := h.SessionChatQueueRPC(ctx, "phone-a", "session.chat.queue.resume", json.RawMessage(
		`{"terminal":"`+s.ID+`","expectedSessionId":"sid-stop"}`,
	)); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-stop"})
	if err := mt.SendContext(ctx, []byte{0x03}); err != nil {
		t.Fatal(err)
	}
	if snap := s.chatQueue.snapshot(); !snap.Paused || snap.PauseReason != "stopped" {
		t.Fatalf("expected queue paused on Ctrl+C in idle state, got %+v", snap)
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

	d.taskNotify()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("taskNotify did not wake SessionChatTasksWatch channel")
	}

	todos := d.sessionChatTodosWithHint(ctx, coord, "claude", "sid-tree", transcript)
	if len(todos) != 2 || todos[0].Content != "Implement bridge" || todos[0].Status != "in_progress" {
		t.Fatalf("unexpected sessionChatTodosWithHint: %+v", todos)
	}
}

func TestMobileSessionChatContextOfflineNoClaudeCLIAndNoPathLeak(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake claude requires unix")
	}
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	fakeBin := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "claude-invoked")
	script := "#!/bin/sh\necho invoked > " + sentinel + "\nexit 0\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.agents.mu.Lock()
	d.agents.path = fakeBin
	d.agents.mu.Unlock()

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

	// 2. 离线 (agent, sessionId)：同样不拉起 claude CLI，且接入 d.chatCtx 缓存（P2-3）。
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
	d.chatCtx.mu.Lock()
	_, offlineCached := d.chatCtx.cache["session:claude:"+sid]
	d.chatCtx.mu.Unlock()
	if !offlineCached {
		t.Fatal("expected offline (agent,sessionId) context to populate d.chatCtx cache")
	}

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

	// 5. 活跃终端 (terminal) 与 (agent, sessionId) 同样走脱敏路径。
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

// P1-8 回归：并发 10 个 session.chat.context(refresh: true) 复用 singleflight 仅拉起 1 次 Claude CLI，
// 且 closeChatContext() 能立即取消在途子进程。
func TestMobileSessionChatContextRefreshSingleflight(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake claude requires unix")
	}
	d, w := newTestDaemon(t)
	h := mobileHost{d}

	fakeBin := t.TempDir()
	countFile := filepath.Join(t.TempDir(), "invocations")
	script := "#!/bin/sh\n" +
		"echo 1 >> " + countFile + "\n" +
		"sleep 0.25\n" +
		`printf '{"type":"control_response","response":{"subtype":"success","response":{"totalTokens":4096,"maxTokens":200000,"model":"claude-sonnet-4-6","categories":[{"id":"messages","name":"Messages","tokens":4096,"kind":"used"}]}}}\n'` + "\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d.agents.mu.Lock()
	d.agents.path = fakeBin
	d.agents.mu.Unlock()

	s, err := d.startTerminal(w, []string{"/bin/cat"}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	tpath := filepath.Join(t.TempDir(), "sf.jsonl")
	_ = os.WriteFile(tpath, []byte("{}\n"), 0o600)
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-sf", TranscriptPath: tpath})

	const n = 10
	var wg sync.WaitGroup
	var okCount atomic.Int32
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := h.SessionChatContext(context.Background(), json.RawMessage(`{"terminal":"`+s.ID+`","refresh":true}`))
			if err == nil && res.Known && res.TotalTokens == 4096 {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != n {
		t.Fatalf("expected all %d concurrent refresh calls to succeed, got %d", n, okCount.Load())
	}
	raw, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	invocations := len(strings.Split(strings.TrimSpace(string(raw)), "\n"))
	if invocations != 1 {
		t.Fatalf("expected exactly 1 Claude CLI invocation under concurrent refresh=true, got %d", invocations)
	}

	// 验证中途调用 closeChatContext() 能立即取消在途 claude 子进程并让等待中的请求尽快返回。
	startedFile := filepath.Join(t.TempDir(), "slow-started")
	slowScript := "#!/bin/sh\n" +
		"echo $$ > " + startedFile + "\n" +
		"exec sleep 30\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "claude"), []byte(slowScript), 0o755); err != nil {
		t.Fatal(err)
	}
	doneCh := make(chan error, 1)
	go func() {
		_, err := h.SessionChatContext(context.Background(), json.RawMessage(`{"terminal":"`+s.ID+`","refresh":true}`))
		doneCh <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(startedFile); err == nil && len(bytes.TrimSpace(b)) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b, err := os.ReadFile(startedFile); err != nil || len(bytes.TrimSpace(b)) == 0 {
		t.Fatal("slow fake claude subprocess did not start in time")
	}
	cancelStart := time.Now()
	d.closeChatContext()
	select {
	case <-doneCh:
		if elapsed := time.Since(cancelStart); elapsed > 3*time.Second {
			t.Fatalf("closeChatContext took too long to unblock inflight probe: %v", elapsed)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("closeChatContext did not cancel inflight claude subprocess")
	}
}

func TestMobileTaskShowAndReportReadSecurity(t *testing.T) {
	d, homeWS, _ := newDiscDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	// 使用与 $POSSE_HOME 独立的项目工作区模拟真实仓库；homeWS 则保留在 d.cfg.Home 用于验证 $POSSE_HOME 凭据隔离。
	repoDir := t.TempDir()
	proj := store.Project{ID: store.NewID("p_"), Name: "repo", Path: repoDir, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	w := store.Workspace{ID: store.NewID("w_"), ProjectID: proj.ID, Name: "main", Path: repoDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(w); err != nil {
		t.Fatal(err)
	}
	disc := createTestDisc(t, d, "design-repo", w)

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
	_, err = h.TaskReportRead(ctx, taskSymLeaf)
	assertErrNoHostPath(t, err, symLeaf, w.Path)

	// 4. 拒绝中间目录符号链接逃逸（os.OpenRoot）。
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
	_, err = h.TaskReportRead(ctx, taskSymDir)
	assertErrNoHostPath(t, err, symParent, outsideDir, w.Path)

	// 5. 拒绝越界普通文件。
	taskOutside := store.NewID("k_")
	_ = d.store.AddTask(store.Task{
		ID: taskOutside, Title: "outside", Spec: "s", WorkspaceID: w.ID, Worker: "t_x", Status: store.TaskDone, Report: outsideFile, CreatedAt: time.Now(),
	})
	_, err = h.TaskReportRead(ctx, taskOutside)
	assertErrNoHostPath(t, err, outsideFile, outsideDir)

	// 6. P1-5：拒绝工作区内与 $POSSE_HOME 中的敏感文本凭据（.env、.git/config、credentials.json、mobile.json、lark-bots.json）。
	sensitiveCases := []struct {
		name string
		path string
		wsID string
	}{
		{"dotenv", filepath.Join(w.Path, ".env"), w.ID},
		{"dotenv.local", filepath.Join(w.Path, ".env.local"), w.ID},
		{"git config", filepath.Join(w.Path, ".git", "config"), w.ID},
		{"credentials.json", filepath.Join(w.Path, "credentials.json"), w.ID},
		{"id_ed25519", filepath.Join(w.Path, "id_ed25519"), w.ID},
		{"mobile.json", filepath.Join(d.cfg.Home, "mobile.json"), homeWS.ID},
		{"lark-bots.json", filepath.Join(d.cfg.Home, "lark-bots.json"), homeWS.ID},
		{"tailscale.json", filepath.Join(d.cfg.Home, "tailscale.json"), homeWS.ID},
		{"posse home arbitrary file", filepath.Join(d.cfg.Home, "daemon-internal.txt"), homeWS.ID},
	}
	for _, tc := range sensitiveCases {
		_ = os.MkdirAll(filepath.Dir(tc.path), 0o755)
		_ = os.WriteFile(tc.path, []byte("SECRET=1\n"), 0o600)
		tid := store.NewID("k_")
		_ = d.store.AddTask(store.Task{
			ID: tid, Title: tc.name, Spec: "s", WorkspaceID: tc.wsID, Worker: "t_x", Status: store.TaskDone, Report: tc.path, CreatedAt: time.Now(),
		})
		_, err := h.TaskReportRead(ctx, tid)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("TaskReportRead(%s) = %v, want permission_denied", tc.name, err)
		}
		assertErrNoHostPath(t, err, tc.path, d.cfg.Home, w.Path)
	}

	// 7. 拒绝超大报告文件（> 2 MiB）与非 UTF-8 二进制文件。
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

	// 8. worktree 被删后仍允许读取项目根 .posse/tasks/<taskID>/ 下的持久报告，但拒绝其他路径。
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

	curDisc, _ := d.store.Discussion(disc.Key)
	delta := mustMobileDisc(t, d, "phone-1", "show", map[string]any{"discussion": disc.Key, "since": curDisc.Rev})
	assertNoHostPathLeak(t, delta, w.Path, transcript, subReport, d.cfg.Home)
	if delta["delta"] != true || len(delta["queuedDrafts"].([]any)) != 1 || len(delta["permissions"].([]any)) != 1 {
		t.Fatalf("unexpected delta discussion.show: %+v", delta)
	}
	if deltaMT := delta["memberTasks"].(map[string]any)[m.ID].(map[string]any)["items"].([]any); len(deltaMT) == 0 || deltaMT[0].(map[string]any)["hasReport"] != true {
		t.Fatalf("delta discussion.show missing memberTasks.hasReport: %+v", delta["memberTasks"])
	}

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

	if _, err := h.Discussions(ctx, "phone-1", "discussion.show", json.RawMessage(`{"discussion":"`+disc.Key+`","limit":5}`)); err != nil {
		t.Fatalf("h.Discussions(discussion.show): %v", err)
	}
}

// R2-P1-1 回归：验证 Grok 同目录双文件（updates.jsonl + chat_history.jsonl）与跨布局（agent-transcripts <-> sessions）互认、
// Grok chatfeed 流图片签名、Codex .jsonl -> .jsonl.zst 压缩翻页，以及未落盘本人规范路径放行 vs 跨会话/越界/软链逃逸拦截。
func TestMobileTranscriptPathResolutionGrokCodexAndPending(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	dataHome := t.TempDir()
	t.Setenv("HOME", dataHome)
	d.cfg.HistoryRoots = &history.Roots{Home: dataHome}

	// 1. Grok 同目录双文件（updates.jsonl + chat_history.jsonl）与流式图片签名。
	const grokSID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	grokDir := filepath.Join(dataHome, ".grok", "sessions", "%2Fwork", grokSID)
	if err := os.MkdirAll(grokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shotPath := filepath.Join(t.TempDir(), "grok-shot.png")
	pngBytes := makeTestPNGBytes(t, 48, 32)
	if err := os.WriteFile(shotPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	chatHistoryPath := filepath.Join(grokDir, "chat_history.jsonl")
	updatesPath := filepath.Join(grokDir, "updates.jsonl")
	grokUserText := "<image_files>\n1. " + shotPath + "\n</image_files>\n<user_query>look at this</user_query>"
	grokUserJSON, _ := json.Marshal(grokUserText)
	if err := os.WriteFile(chatHistoryPath, []byte(`{"role":"user","content":`+string(grokUserJSON)+`}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	updatesBody := strings.Join([]string{
		`{"timestamp":1790000100,"params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":` + string(grokUserJSON) + `},"_meta":{"promptIndex":1}}}}`,
		`{"timestamp":1790000110,"params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"got it"}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(updatesPath, []byte(updatesBody), 0o600); err != nil {
		t.Fatal(err)
	}

	resolvedGrok, ok := h.ResolveChatTranscriptPath(ctx, "grok", grokSID, updatesPath)
	if !ok || resolvedGrok != filepath.Clean(updatesPath) {
		t.Fatalf("ResolveChatTranscriptPath(grok updates.jsonl) = (%q, %v), want (%q, true)", resolvedGrok, ok, updatesPath)
	}
	pageGrok, err := history.ReadChatTailBudget("grok", grokSID, resolvedGrok, 20, 0, history.ChatPageBudget{})
	if err != nil || len(pageGrok.Messages) != 2 {
		t.Fatalf("ReadChatTailBudget(grok updates.jsonl) = (%d msgs, %v)", len(pageGrok.Messages), err)
	}
	h.SignChatMessages("grok", grokSID, resolvedGrok, pageGrok.Messages)
	var grokImgRef string
	for _, m := range pageGrok.Messages {
		for _, b := range m.Blocks {
			if b.Type == "image-ref" {
				grokImgRef = b.ImageRef
				if filepath.IsAbs(b.Path) {
					t.Fatalf("SignChatMessages leaked host path in grok block: %+v", b)
				}
			}
		}
	}
	if grokImgRef == "" {
		t.Fatalf("expected non-empty ImageRef for grok updates.jsonl readSession, got %+v", pageGrok.Messages)
	}
	if imgRes, err := h.SessionChatImage(ctx, json.RawMessage(`{"handle":"`+grokImgRef+`","agent":"grok","sessionId":"`+grokSID+`"}`)); err != nil || imgRes.Width != 48 || imgRes.Height != 32 {
		t.Fatalf("SessionChatImage(grok) = (%+v, %v)", imgRes, err)
	}

	// 验证 chatfeed.Follower 切换到 updates.jsonl 后调用 SignChatMessages 同样成功签发 ImageRef。
	follower := chatfeed.New(chatfeed.Config{Agent: "grok", SessionID: grokSID, Limit: 20})
	tickRes := follower.Tick()
	if tickRes.Kind != chatfeed.KindSnapshot || filepath.Base(follower.Path()) != "updates.jsonl" {
		t.Fatalf("expected chatfeed follower to snapshot updates.jsonl, got kind=%v path=%q", tickRes.Kind, follower.Path())
	}
	h.SignChatMessages("grok", grokSID, follower.Path(), tickRes.Messages)
	var streamImgRef string
	for _, m := range tickRes.Messages {
		for _, b := range m.Blocks {
			if b.Type == "image-ref" {
				streamImgRef = b.ImageRef
			}
		}
	}
	if streamImgRef == "" {
		t.Fatalf("expected non-empty ImageRef in grok chatStream tick, got %+v", tickRes.Messages)
	}

	// 验证 Grok 跨布局互认：agent-transcripts/<sid>/<sid>.jsonl 与 sessions/*/<sid>/{updates,chat_history}.jsonl 互认，他会话拒绝。
	grokAgentTr := filepath.Join(dataHome, ".grok", "agent-host", "projects", "p1", "agent-transcripts", grokSID, grokSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(grokAgentTr), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grokAgentTr, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := h.ResolveChatTranscriptPath(ctx, "grok", grokSID, updatesPath); !ok || got != filepath.Clean(updatesPath) {
		t.Fatalf("cross-layout grok updates.jsonl = (%q, %v), want (%q, true)", got, ok, updatesPath)
	}
	if got, ok := h.ResolveChatTranscriptPath(ctx, "grok", grokSID, chatHistoryPath); !ok || got != filepath.Clean(chatHistoryPath) {
		t.Fatalf("cross-layout grok chat_history.jsonl = (%q, %v), want (%q, true)", got, ok, chatHistoryPath)
	}
	if got, ok := h.ResolveChatTranscriptPath(ctx, "grok", grokSID, grokAgentTr); !ok || got != filepath.Clean(grokAgentTr) {
		t.Fatalf("cross-layout grok agent-transcripts = (%q, %v), want (%q, true)", got, ok, grokAgentTr)
	}
	otherGrok := filepath.Join(dataHome, ".grok", "sessions", "%2Fwork", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "updates.jsonl")
	if _, ok := h.ResolveChatTranscriptPath(ctx, "grok", grokSID, otherGrok); ok {
		t.Fatal("ResolveChatTranscriptPath must reject another grok session's updates.jsonl")
	}

	// 2. Codex .jsonl -> .jsonl.zst 压缩切换互认与翻页读取。
	const codexSID = "33333333-4444-4555-8666-777777777777"
	codexDir := filepath.Join(dataHome, ".codex", "sessions", "2027", "01", "01")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleCodexJSONL := filepath.Join(codexDir, "rollout-2027-01-01T00-00-00-"+codexSID+".jsonl")
	codexZstPath := staleCodexJSONL + ".zst"
	codexRaw := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"` + codexSID + `"}}`,
		`{"timestamp":"2027-01-01T00:00:01Z","type":"response_item","payload":{"type":"message","id":"m1","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(pngBytes) + `"},{"type":"input_text","text":"page one"}]}}`,
		`{"timestamp":"2027-01-01T00:00:02Z","type":"response_item","payload":{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"reply one"}]}}`,
	}, "\n") + "\n"
	var zstBuf bytes.Buffer
	enc, err := zstd.NewWriter(&zstBuf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Write([]byte(codexRaw)); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexZstPath, zstBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	resolvedCodex, ok := h.ResolveChatTranscriptPath(ctx, "codex", codexSID, staleCodexJSONL)
	if !ok || !sameTranscriptPath(resolvedCodex, codexZstPath) {
		t.Fatalf("ResolveChatTranscriptPath(codex stale .jsonl -> .jsonl.zst) = (%q, %v), want (%q, true)", resolvedCodex, ok, codexZstPath)
	}
	codexPage, err := history.ReadChatTailBudget("codex", codexSID, resolvedCodex, 1, 0, history.ChatPageBudget{})
	if err != nil || len(codexPage.Messages) != 1 || !codexPage.HasMore {
		t.Fatalf("ReadChatTailBudget(codex .zst tail) = (%+v, %v)", codexPage, err)
	}
	codexOlder, err := history.ReadChatTailBudget("codex", codexSID, resolvedCodex, 10, codexPage.BeforeOffset, history.ChatPageBudget{})
	if err != nil || len(codexOlder.Messages) != 1 {
		t.Fatalf("ReadChatTailBudget(codex .zst older page) = (%+v, %v)", codexOlder, err)
	}
	h.SignChatMessages("codex", codexSID, resolvedCodex, codexOlder.Messages)
	var codexImgRef string
	for _, b := range codexOlder.Messages[0].Blocks {
		if b.Type == "image-ref" {
			codexImgRef = b.ImageRef
		}
	}
	if codexImgRef == "" {
		t.Fatalf("expected embedded ImageRef from codex .jsonl.zst page, got %+v", codexOlder.Messages[0].Blocks)
	}
	otherCodex := filepath.Join(codexDir, "rollout-2027-01-01T00-00-00-99999999-4444-4555-8666-777777777777.jsonl")
	if _, ok := h.ResolveChatTranscriptPath(ctx, "codex", codexSID, otherCodex); ok {
		t.Fatal("ResolveChatTranscriptPath must reject another codex session")
	}

	// 3. 文件未落盘（authPath == ""）：本人规范路径放行返回 ("", true)，他会话/越界/软链逃逸拒绝返回 ("", false)。
	const pendingSID = "pending-sid-001"
	ownPending := filepath.Join(dataHome, ".claude", "projects", "demo-proj", pendingSID+".jsonl")
	if got, ok := h.ResolveChatTranscriptPath(ctx, "claude", pendingSID, ownPending); !ok || got != "" {
		t.Fatalf("ResolveChatTranscriptPath(uncreated own canonical claude path) = (%q, %v), want (\"\", true)", got, ok)
	}
	otherPending := filepath.Join(dataHome, ".claude", "projects", "demo-proj", "other-sid-002.jsonl")
	if _, ok := h.ResolveChatTranscriptPath(ctx, "claude", pendingSID, otherPending); ok {
		t.Fatal("ResolveChatTranscriptPath must reject uncreated other session path")
	}
	if _, ok := h.ResolveChatTranscriptPath(ctx, "claude", pendingSID, "/etc/passwd"); ok {
		t.Fatal("ResolveChatTranscriptPath must reject out-of-bounds path")
	}
	evilProj := filepath.Join(dataHome, ".claude", "projects", "evil-link")
	if err := os.MkdirAll(filepath.Dir(evilProj), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, evilProj); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.ResolveChatTranscriptPath(ctx, "claude", pendingSID, filepath.Join(evilProj, pendingSID+".jsonl")); ok {
		t.Fatal("ResolveChatTranscriptPath must reject symlink escaping agentDataHome")
	}
}

// R2-P1-2 回归：验证排队超 6 分钟进入 inFlight 期间清理不误删、投递成功刷新 ModTime 保留 24h、
// 已投递 64 目录后空队列继续入队按最旧优先驱逐不报配额满，以及 64 活跃目录仍触发硬配额拦截。
func TestMobileChatQueueInFlightProtectionDeliveryRetentionAndQuotaEviction(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()
	h := mobileHost{d}

	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", `printf '\033[?2004hREADY\n'; cat`}, "claude", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	waitScreen(t, s, "READY")
	s.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-r2p12"})

	baseNow := time.Now().Truncate(time.Second)
	curNow := baseNow
	origNow := mobileChatQueueNow
	t.Cleanup(func() { mobileChatQueueNow = origNow })
	mobileChatQueueNow = func() time.Time { return curNow }

	uploadOne := func(name string, payload []byte) string {
		bRes, err := h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.upload.begin", json.RawMessage(fmt.Sprintf(`{"name":%q,"size":%d}`, name, len(payload))))
		if err != nil {
			t.Fatalf("upload.begin(%s): %v", name, err)
		}
		staged := bRes.(map[string]any)["staged"].(string)
		chunkRaw, _ := json.Marshal(map[string]any{"staged": staged, "offset": 0, "content": payload})
		if _, err := h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.upload.chunk", chunkRaw); err != nil {
			t.Fatalf("upload.chunk(%s): %v", name, err)
		}
		if _, err := h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.upload.commit", json.RawMessage(`{"staged":"`+staged+`"}`)); err != nil {
			t.Fatalf("upload.commit(%s): %v", name, err)
		}
		return staged
	}

	// 1. 入队后模拟排队满 6 分钟并进入 inFlight 出队在途：触发清理绝不删除该目录。
	staged1 := uploadOne("long-wait.txt", []byte("keep me alive while inFlight"))
	enqRes, err := h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"deliver later","attachments":[{"staged":"`+staged1+`","name":"long-wait.txt","isImage":false}]}`,
	))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	itemID := enqRes.(mobile.ChatQueueResult).ItemID

	s.chatQueue.mu.Lock()
	popped := cloneQueueItem(s.chatQueue.items[0])
	diskPath := popped.Attachments[0].Path
	subDir := filepath.Dir(diskPath)
	s.chatQueue.items = nil
	s.chatQueue.inFlight = 1
	s.chatQueue.inFlightPaths = collectItemAttachmentPaths(popped)
	s.chatQueue.mu.Unlock()

	oldMod := baseNow.Add(-10 * time.Minute)
	if err := os.Chtimes(subDir, oldMod, oldMod); err != nil {
		t.Fatal(err)
	}
	curNow = baseNow.Add(6 * time.Minute)
	d.cleanMobileChatQueueUploads()
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("inFlight queued attachment was prematurely deleted after 6m: %v", err)
	}
	if !s.chatQueue.hasAttachmentPath(diskPath) {
		t.Fatal("hasAttachmentPath must return true while attachment is inFlight")
	}
	if dirs := s.chatQueue.ownedUploadDirs(d.cfg.Home); len(dirs) != 1 {
		t.Fatalf("ownedUploadDirs must include inFlight dir, got %+v", dirs)
	}

	// 2. 放回队列并切到 idle 后经 sendNow 投递：验证 deliverChatQueueItem 刷新 ModTime 为当前时间并保留满 24h。
	s.chatQueue.mu.Lock()
	s.chatQueue.items = []rpc.SessionChatQueueItem{popped}
	s.chatQueue.inFlight = 0
	s.chatQueue.inFlightPaths = nil
	s.chatQueue.mu.Unlock()
	s.SetAgent(term.AgentState{Status: agent.StatusIdle, SessionID: "sid-r2p12"})

	backdated := baseNow.Add(-25 * time.Hour)
	if err := os.Chtimes(subDir, backdated, backdated); err != nil {
		t.Fatal(err)
	}
	deliverAt := baseNow.Add(30 * time.Hour)
	curNow = deliverAt
	if _, err := h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.queue.sendNow", json.RawMessage(`{"terminal":"`+s.ID+`","itemId":"`+itemID+`"}`)); err != nil {
		t.Fatalf("sendNow: %v", err)
	}
	fi, err := os.Stat(subDir)
	if err != nil {
		t.Fatalf("delivered subDir missing right after sendNow: %v", err)
	}
	if diff := fi.ModTime().Sub(deliverAt); diff < -2*time.Second || diff > 2*time.Second {
		t.Fatalf("expected delivered subDir ModTime refreshed to %v, got %v", deliverAt, fi.ModTime())
	}
	// 投递后 23 小时仍在 24h 保留期内，不得删除。
	curNow = deliverAt.Add(23 * time.Hour)
	d.cleanMobileChatQueueUploads()
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("delivered attachment deleted before 24h retention window: %v", err)
	}
	// 投递后超过 24 小时，自动清理。
	curNow = deliverAt.Add(25 * time.Hour)
	d.cleanMobileChatQueueUploads()
	if _, err := os.Stat(subDir); !os.IsNotExist(err) {
		t.Fatalf("delivered attachment should be cleaned after 24h retention, stat err=%v", err)
	}

	// 3. 已投递 64 个目录但队列为空：继续入队自动按 ModTime 最旧优先驱逐旧已投递目录，而非误报配额已满。
	s.SetAgent(term.AgentState{Status: agent.StatusWorking, SessionID: "sid-r2p12"})
	root := filepath.Join(d.cfg.Home, mobileChatQueueUploadDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	curNow = baseNow.Add(60 * time.Hour)
	var deliveredDirs []string
	for i := range mobileChatQueueMaxDirs {
		dir := filepath.Join(root, fmt.Sprintf("q_%016x", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		fpath := filepath.Join(dir, "old.txt")
		if err := os.WriteFile(fpath, []byte("delivered"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := curNow.Add(-time.Duration(mobileChatQueueMaxDirs-i) * time.Minute)
		if err := os.Chtimes(dir, mt, mt); err != nil {
			t.Fatal(err)
		}
		deliveredDirs = append(deliveredDirs, dir)
	}

	staged2 := uploadOne("fresh.txt", []byte("new payload"))
	if _, err := h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"after 64 delivered","attachments":[{"staged":"`+staged2+`","name":"fresh.txt","isImage":false}]}`,
	)); err != nil {
		t.Fatalf("enqueue with 64 delivered dirs should evict oldest delivered dir, got err: %v", err)
	}
	if _, err := os.Stat(deliveredDirs[0]); !os.IsNotExist(err) {
		t.Fatalf("oldest delivered dir %s should have been evicted, stat err=%v", deliveredDirs[0], err)
	}
	if _, err := os.Stat(deliveredDirs[len(deliveredDirs)-1]); err != nil {
		t.Fatalf("newest delivered dir should remain preserved, err=%v", err)
	}

	// 4. 若 64 个目录均为活跃受保护目录（例如有效召回租约 + 在队），则必须硬拦截返回 conflict 且不驱逐活跃目录。
	var activePaths []string
	for i := 1; i < len(deliveredDirs); i++ {
		activePaths = append(activePaths, filepath.Join(deliveredDirs[i], "old.txt"))
	}
	d.registerMobileQueueRecallLeases(s.ID, "sid-r2p12", activePaths)
	// 此时 63 个有效召回租约 + 1 个在队条目 = 64 个活跃目录，再次入队必须触发硬配额冲突。
	staged3 := uploadOne("over-active.txt", []byte("over active quota"))
	_, err = h.SessionChatQueueRPC(ctx, "phone-r2", "session.chat.queue.enqueue", json.RawMessage(
		`{"terminal":"`+s.ID+`","rawText":"should fail active quota","attachments":[{"staged":"`+staged3+`","name":"over-active.txt","isImage":false}]}`,
	))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("enqueue over 64 active dirs = %v, want conflict", err)
	}
	if _, statErr := os.Stat(deliveredDirs[1]); statErr != nil {
		t.Fatalf("active recalled dir must not be evicted on quota rejection: %v", statErr)
	}
}
