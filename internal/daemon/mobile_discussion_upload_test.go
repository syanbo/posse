package daemon

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/store"
)

func readMobileDiscAttachmentAll(t *testing.T, d *Daemon, device, discKey, msgID, attID string) []byte {
	t.Helper()
	var buf bytes.Buffer
	for {
		part := mustMobileDisc(t, d, device, "attachment.read", map[string]any{
			"discussion": discKey,
			"message":    msgID,
			"attachment": attID,
			"offset":     buf.Len(),
		})
		chunk := part["content"].([]byte)
		buf.Write(chunk)
		size := int(part["size"].(int64))
		if buf.Len() >= size {
			return buf.Bytes()
		}
		if len(chunk) == 0 {
			t.Fatalf("stalled attachment read at %d/%d", buf.Len(), size)
		}
	}
}

func TestMobileDiscussionUploadStatusAndCrossDeviceReject(t *testing.T) {
	d, _, _ := newDiscDaemon(t)
	staged := mustMobileDisc(t, d, "phone-a", "upload.begin", map[string]any{
		"name": "report.bin",
		"size": 10,
	})["staged"].(string)

	st0 := mustMobileDisc(t, d, "phone-a", "upload.status", map[string]any{"staged": staged})
	if st0["offset"].(int64) != 0 || st0["size"].(int64) != 10 || st0["ready"].(bool) {
		t.Fatalf("unexpected initial status: %+v", st0)
	}

	mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  0,
		"content": []byte("abcd"),
	})
	st1 := mustMobileDisc(t, d, "phone-a", "upload.status", map[string]any{"staged": staged})
	if st1["offset"].(int64) != 4 || st1["ready"].(bool) {
		t.Fatalf("unexpected partial status: %+v", st1)
	}

	// 跨设备查询、续传、提交均直接拒绝
	for _, method := range []string{"upload.status", "upload.chunk", "upload.commit"} {
		params := map[string]any{"staged": staged}
		if method == "upload.chunk" {
			params["offset"] = 4
			params["content"] = []byte("efghij")
		}
		_, err := mobileDiscCall(d, "phone-b", method, params)
		re, ok := err.(*rpc.Error)
		if !ok || re.Code != "upload_expired" {
			t.Fatalf("cross-device %s got err=%v, want upload_expired", method, err)
		}
	}

	// 补传剩余字节并提交，提交支持幂等重放
	mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  4,
		"content": []byte("efghij"),
	})
	c1 := mustMobileDisc(t, d, "phone-a", "upload.commit", map[string]any{"staged": staged})
	c2 := mustMobileDisc(t, d, "phone-a", "upload.commit", map[string]any{"staged": staged})
	if c1["staged"] != staged || c2["staged"] != staged || c2["size"].(int64) != 10 {
		t.Fatalf("commit not idempotent: %+v vs %+v", c1, c2)
	}
	st2 := mustMobileDisc(t, d, "phone-a", "upload.status", map[string]any{"staged": staged})
	if st2["offset"].(int64) != 10 || !st2["ready"].(bool) {
		t.Fatalf("unexpected committed status: %+v", st2)
	}
}

func TestMobileDiscussionUploadResumeSHA256(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	raw := make([]byte, 600<<10) // 600 KiB，跨 3 个 256 KiB 分片
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	wantSHA := sha256.Sum256(raw)

	staged := mustMobileDisc(t, d, "phone-a", "upload.begin", map[string]any{
		"name": "payload.bin",
		"size": len(raw),
	})["staged"].(string)

	// 先发第一片（256 KiB）与第二片前半段（100 KiB），模拟中途断线
	part1 := 256 << 10
	part2 := 100 << 10
	mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  0,
		"content": raw[:part1],
	})
	mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  part1,
		"content": raw[part1 : part1+part2],
	})

	// 恢复后先查询服务端已落盘 offset，再从断点续传剩余字节
	st := mustMobileDisc(t, d, "phone-a", "upload.status", map[string]any{"staged": staged})
	offset := int(st["offset"].(int64))
	if offset != part1+part2 {
		t.Fatalf("status offset = %d, want %d", offset, part1+part2)
	}
	for offset < len(raw) {
		end := min(offset+(256<<10), len(raw))
		mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
			"staged":  staged,
			"offset":  offset,
			"content": raw[offset:end],
		})
		offset = end
	}
	mustMobileDisc(t, d, "phone-a", "upload.commit", map[string]any{"staged": staged})

	// 发送消息并按原 clientId 重放（模拟 post 响应丢失），确认不产生重复消息且附件 SHA-256 一致
	postParams := map[string]any{
		"discussion":  disc.Key,
		"body":        "resumed upload",
		"clientId":    "resume-client-id-1",
		"attachments": []any{map[string]any{"staged": staged}},
	}
	res := mustMobileDisc(t, d, "phone-a", "post", postParams)
	dup := mustMobileDisc(t, d, "phone-a", "post", postParams)
	if dup["duplicate"] != true {
		t.Fatalf("expected duplicate=true on post replay, got %+v", dup)
	}

	msg := res["message"].(map[string]any)
	att := msg["attachments"].([]any)[0].(map[string]any)
	got := readMobileDiscAttachmentAll(t, d, "phone-a", disc.Key, msg["id"].(string), att["id"].(string))
	if gotSHA := sha256.Sum256(got); gotSHA != wantSHA {
		t.Fatalf("resumed attachment sha256 mismatch: got %x, want %x", gotSHA, wantSHA)
	}
}

func TestMobileDiscussionUploadActiveRenewalAndOrphanCleanup(t *testing.T) {
	d, _, _ := newDiscDaemon(t)
	now := time.Now().Truncate(time.Second)
	origNow := mobileStageNow
	mobileStageNow = func() time.Time { return now }
	t.Cleanup(func() { mobileStageNow = origNow })

	staged := mustMobileDisc(t, d, "phone-a", "upload.begin", map[string]any{
		"name": "slow.bin",
		"size": 10,
	})["staged"].(string)
	mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  0,
		"content": []byte("hello"),
	})

	// 1. 距创建 1h30m（已超旧 1h 硬过期，但未超新 2h TTL）时续传，触发活跃续期
	now = now.Add(90 * time.Minute)
	root, _ := d.mobileStage("phone-a")
	cleanMobileStages(root)
	mustMobileDisc(t, d, "phone-a", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  5,
		"content": []byte("world"),
	})

	// 2. 再过 1h30m（距创建已 3h > 2h，但距最近写入 1h30m <= 2h），仍有效且不被清理
	now = now.Add(90 * time.Minute)
	cleanMobileStages(root)
	st := mustMobileDisc(t, d, "phone-a", "upload.status", map[string]any{"staged": staged})
	if st["offset"].(int64) != 10 {
		t.Fatalf("renewed stage lost: %+v", st)
	}
	mustMobileDisc(t, d, "phone-a", "upload.commit", map[string]any{"staged": staged})

	// 3. 创建无主损坏暂存目录（缺 meta.json），超过 2h 无活跃后与过期正常暂存一起自动清理
	orphanDir := filepath.Join(root, "u_0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(orphanDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(orphanDir, now, now); err != nil {
		t.Fatal(err)
	}

	now = now.Add(2*time.Hour + time.Minute)
	cleanMobileStages(root)

	if _, err := os.Stat(filepath.Join(root, staged)); !os.IsNotExist(err) {
		t.Fatalf("expired stage still exists: %v", err)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("expired orphan dir still exists: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("empty device staging root was not removed: %v", err)
	}
	_, err := mobileDiscCall(d, "phone-a", "upload.status", map[string]any{"staged": staged})
	if re, ok := err.(*rpc.Error); !ok || re.Code != "upload_expired" {
		t.Fatalf("expected upload_expired after idle TTL, got %v", err)
	}
}

func TestMobileDiscussionUploadResumeAcrossDaemonRestart(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "hv-restart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	openAt := func(initWorkspace bool) (*Daemon, *store.Store, store.Workspace) {
		st, err := store.Open(filepath.Join(home, "posse.db"))
		if err != nil {
			t.Fatal(err)
		}
		d := &Daemon{cfg: Config{Home: home, Scrollback: 1 << 20}, store: st, terms: map[string]*session{}, tchanged: make(chan struct{})}
		var w store.Workspace
		if initWorkspace {
			p := store.Project{ID: store.NewID("p_"), Name: "proj", Path: home, Kind: "folder", CreatedAt: time.Now()}
			w = store.Workspace{ID: store.NewID("w_"), ProjectID: p.ID, Name: "main", Path: home, Kind: "main", CreatedAt: time.Now()}
			if err := st.AddProject(p); err != nil {
				t.Fatal(err)
			}
			if err := st.AddWorkspace(w); err != nil {
				t.Fatal(err)
			}
		}
		return d, st, w
	}

	raw := bytes.Repeat([]byte("posse-resume-"), 30000) // ~390 KiB
	wantSHA := sha256.Sum256(raw)
	split := 200 << 10

	// 1. 第一个常驻进程实例接收前半部分分片后停机
	d1, st1, w := openAt(true)
	disc := call(t, d1.discCreate, map[string]any{"title": "restart", "workspace": w.ID}).(store.Discussion)
	staged := mustMobileDisc(t, d1, "phone-restart", "upload.begin", map[string]any{
		"name": "restart.bin",
		"size": len(raw),
	})["staged"].(string)
	mustMobileDisc(t, d1, "phone-restart", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  0,
		"content": raw[:split],
	})
	d1.closeAll()
	st1.Close()

	// 2. 重启新的常驻进程实例（同 home 目录），查询 offset 并从断点续传完毕
	d2, st2, _ := openAt(false)
	t.Cleanup(func() {
		d2.closeAll()
		st2.Close()
	})
	st := mustMobileDisc(t, d2, "phone-restart", "upload.status", map[string]any{"staged": staged})
	if st["offset"].(int64) != int64(split) || st["ready"].(bool) {
		t.Fatalf("status after restart = %+v, want offset=%d ready=false", st, split)
	}
	mustMobileDisc(t, d2, "phone-restart", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  split,
		"content": raw[split:],
	})
	mustMobileDisc(t, d2, "phone-restart", "upload.commit", map[string]any{"staged": staged})

	res := mustMobileDisc(t, d2, "phone-restart", "post", map[string]any{
		"discussion":  disc.Key,
		"body":        "after restart",
		"clientId":    "restart-post-1",
		"attachments": []any{map[string]any{"staged": staged}},
	})
	msg := res["message"].(map[string]any)
	att := msg["attachments"].([]any)[0].(map[string]any)
	got := readMobileDiscAttachmentAll(t, d2, "phone-restart", disc.Key, msg["id"].(string), att["id"].(string))
	if gotSHA := sha256.Sum256(got); gotSHA != wantSHA {
		t.Fatalf("sha256 mismatch after daemon restart: got %x, want %x", gotSHA, wantSHA)
	}
}

func TestMobileDiscussionUploadHandoffGate(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	staged := mustMobileDisc(t, d, "phone-gate", "upload.begin", map[string]any{
		"name": "gate.bin",
		"size": 4,
	})["staged"].(string)
	mustMobileDisc(t, d, "phone-gate", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  0,
		"content": []byte("test"),
	})
	mustMobileDisc(t, d, "phone-gate", "upload.commit", map[string]any{"staged": staged})

	checkAllBusy := func(phase string) {
		t.Helper()
		cases := []struct {
			method string
			params map[string]any
		}{
			{"upload.begin", map[string]any{"name": "next.bin", "size": 2}},
			{"upload.status", map[string]any{"staged": staged}},
			{"upload.chunk", map[string]any{"staged": staged, "offset": 0, "content": []byte("t")}},
			{"upload.commit", map[string]any{"staged": staged}},
			{"upload.abort", map[string]any{"staged": staged}},
			{"post", map[string]any{
				"discussion":  disc.Key,
				"body":        "during handoff",
				"clientId":    "handoff-" + phase,
				"attachments": []any{map[string]any{"staged": staged}},
			}},
		}
		for _, tc := range cases {
			_, err := mobileDiscCall(d, "phone-gate", tc.method, tc.params)
			re, ok := err.(*rpc.Error)
			if !ok || re.Code != rpc.CodeBusy {
				t.Fatalf("%s: %s got err=%v, want %s", phase, tc.method, err, rpc.CodeBusy)
			}
		}
	}

	// 1. 交接写封锁（desktop.blocked=true）期间，上传全流程与带附件发帖均须返回 busy
	d.desktop.mu.Lock()
	d.desktop.blocked = true
	d.desktop.mu.Unlock()
	checkAllBusy("desktop-blocked")
	d.desktop.mu.Lock()
	d.desktop.blocked = false
	d.desktop.mu.Unlock()

	// 2. 新进程交接后尚未拿到 possed.lock（waitLock=true）期间同样返回 busy，防跨代竞态
	d.disc.waitLock.Store(true)
	checkAllBusy("wait-lock")
	d.disc.waitLock.Store(false)

	// 3. 交接结束后暂存未被误删，可直接查询并发帖成功
	st := mustMobileDisc(t, d, "phone-gate", "upload.status", map[string]any{"staged": staged})
	if st["ready"] != true || st["offset"].(int64) != 4 {
		t.Fatalf("stage damaged after handoff gate: %+v", st)
	}
	res := mustMobileDisc(t, d, "phone-gate", "post", map[string]any{
		"discussion":  disc.Key,
		"body":        "after handoff",
		"clientId":    "handoff-recovered",
		"attachments": []any{map[string]any{"staged": staged}},
	})
	if res["message"] == nil {
		t.Fatalf("post after handoff failed: %+v", res)
	}
}

func TestMobileDiscussionUploadStagePathCaseAndOverflow(t *testing.T) {
	d, _, _ := newDiscDaemon(t)
	root, _ := d.mobileStage("phone-case")

	// 1. stagePath 必须拒绝任何包含大写字符的 ID，防止大小写不敏感 APFS 绕过 mobileStagePins
	for _, badID := range []string{
		"u_0123456789ABCDEF0123456789abcdef",
		"U_0123456789abcdef0123456789abcdef",
	} {
		if _, err := stagePath(root, badID); err == nil {
			t.Fatalf("stagePath accepted non-lowercase id %q", badID)
		}
	}

	// 构造含字母的确定性小写暂存目录并在发送期间 pin，验证大写变体 abort 无法绕过 pin 删文件
	lowerID := "u_abcdef0123456789abcdef0123456789"
	upperID := "u_" + strings.ToUpper(lowerID[2:])
	dir := filepath.Join(root, lowerID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("pin"), 0600); err != nil {
		t.Fatal(err)
	}
	now := mobileStageNow()
	if err := writeStageMeta(dir, mobileStageMeta{Name: "pin.txt", Size: 3, Ready: true, Created: now}, now); err != nil {
		t.Fatal(err)
	}

	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := d.withMobileStages("phone-case", []string{lowerID}, func(atts []discAttachIn) (any, error) {
			close(entered)
			<-release
			_, err := os.Stat(atts[0].Path)
			return nil, err
		})
		done <- err
	}()
	<-entered

	_, err := mobileDiscCall(d, "phone-case", "upload.abort", map[string]any{"staged": upperID})
	if re, ok := err.(*rpc.Error); !ok || re.Code != "upload_expired" {
		close(release)
		t.Fatalf("uppercase abort got err=%v, want upload_expired", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("pinned stage file vanished after uppercase abort attempt: %v", err)
	}

	// 2. Offset + len 有符号溢出校验：MaxInt64 与边界超长写入均须返回 bad_request
	staged := mustMobileDisc(t, d, "phone-case", "upload.begin", map[string]any{
		"name": "overflow.bin",
		"size": 10,
	})["staged"].(string)
	for _, tc := range []struct {
		name    string
		offset  int64
		content []byte
	}{
		{"maxInt64+1", math.MaxInt64, []byte("a")},
		{"maxInt64+0", math.MaxInt64, []byte{}},
		{"maxInt64-2+4", math.MaxInt64 - 2, []byte("abcd")},
		{"pastEnd", 8, []byte("abc")},
	} {
		_, err := mobileDiscCall(d, "phone-case", "upload.chunk", map[string]any{
			"staged":  staged,
			"offset":  tc.offset,
			"content": tc.content,
		})
		if re, ok := err.(*rpc.Error); !ok || re.Code != rpc.CodeBadRequest {
			t.Fatalf("%s: got err=%v, want %s", tc.name, err, rpc.CodeBadRequest)
		}
	}

	// 0 字节文件收到非空 chunk 也必须被拒绝
	zeroStaged := mustMobileDisc(t, d, "phone-case", "upload.begin", map[string]any{
		"name": "empty.bin",
		"size": 0,
	})["staged"].(string)
	_, err = mobileDiscCall(d, "phone-case", "upload.chunk", map[string]any{
		"staged":  zeroStaged,
		"offset":  0,
		"content": []byte("x"),
	})
	if re, ok := err.(*rpc.Error); !ok || re.Code != rpc.CodeBadRequest {
		t.Fatalf("non-empty chunk on zero-size upload got err=%v, want %s", err, rpc.CodeBadRequest)
	}
}

func TestMobileDiscussionUploadStatusRenewsTTL(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	now := time.Now().Truncate(time.Second)
	origNow := mobileStageNow
	mobileStageNow = func() time.Time { return now }
	t.Cleanup(func() { mobileStageNow = origNow })

	staged := mustMobileDisc(t, d, "phone-ttl", "upload.begin", map[string]any{
		"name": "renew.txt",
		"size": 5,
	})["staged"].(string)
	mustMobileDisc(t, d, "phone-ttl", "upload.chunk", map[string]any{
		"staged":  staged,
		"offset":  0,
		"content": []byte("hello"),
	})
	mustMobileDisc(t, d, "phone-ttl", "upload.commit", map[string]any{"staged": staged})

	// 1h50m 后调用 upload.status，续期活跃时间戳
	now = now.Add(110 * time.Minute)
	st := mustMobileDisc(t, d, "phone-ttl", "upload.status", map[string]any{"staged": staged})
	if st["ready"] != true || st["offset"].(int64) != 5 {
		t.Fatalf("unexpected status before boundary: %+v", st)
	}

	// 再过 30m（距 commit 已 2h20m > 2h，但距 status 仅 30m），清理与发帖均应保留并成功
	now = now.Add(30 * time.Minute)
	root, _ := d.mobileStage("phone-ttl")
	cleanMobileStages(root)
	res := mustMobileDisc(t, d, "phone-ttl", "post", map[string]any{
		"discussion":  disc.Key,
		"body":        "after status renew",
		"clientId":    "status-renew-post",
		"attachments": []any{map[string]any{"staged": staged}},
	})
	if res["message"] == nil {
		t.Fatalf("post failed after status TTL renewal: %+v", res)
	}
}
