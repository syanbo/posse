package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func makeTinyTestPNG(t *testing.T, col color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.SetRGBA(x, y, col)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupPhase3BotFixture(t *testing.T, handlers map[string]rpc.Handler) (*app, *ui.Tester, *fakeDaemon, string, string) {
	t.Helper()
	f, c := startFakeDaemon(t, handlers)
	a := previewApp(t)
	previewDiscussion(a)
	a.c = c
	dir := t.TempDir()
	room := a.disc.d.key
	a.roles.loaded = true
	a.roles.list = []store.Bot{{
		ID:                 "b_dev",
		Name:               "研发搭档",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: "w1",
	}}
	info := discSummary{
		Key:          room,
		LocalID:      "d_local_1",
		Title:        "研发搭档直聊",
		ProjectID:    "p_tmp",
		ProjectPath:  dir,
		WorkspaceID:  "w1",
		Status:       "active",
		MsgSeq:       2,
		BotID:        "b_dev",
		Lark:         true,
		LarkChatType: "group",
		CreatedAt:    time.Now().Add(-time.Hour),
		Members:      1,
	}
	a.projects = append(a.projects, project{ID: "p_tmp", Name: "Tmp", Path: dir})
	a.disc.list = []discSummary{info}
	a.disc.sel = room
	a.disc.panel = false
	a.disc.quote = ""
	a.disc.answerQ = ""
	a.disc.text = ""
	a.disc.atts = nil
	a.disc.recalledAtts = nil
	a.disc.d = &discDetail{
		key:  room,
		info: info,
		members: []discMember{{
			ID:             "mb_dev",
			Discussion:     room,
			Name:           "研发搭档",
			Agent:          "claude",
			BotID:          "b_dev",
			Permission:     store.BotPermAsk,
			WorkspaceID:    "w1",
			WorkspaceLabel: "App/main",
			Worker:         "t_bot_1",
			TaskID:         "k_aaaa1111",
		}},
		msgs: []discMessage{
			{ID: "m1", Seq: 1, Kind: "user", Body: "检查一下代码", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_run", CreatedAt: time.Now().Add(-2 * time.Minute)},
		},
		execs: map[string]discExec{
			"x_run": {
				ID: "x_run", Member: "mb_dev", Message: "m1", State: "running",
				Agent: "claude", Worker: "t_bot_1", TaskID: "k_aaaa1111", WorkspaceID: "w1", Terminal: true,
				CreatedAt: time.Now().Add(-2 * time.Minute),
			},
		},
		live:   map[string]string{"t_bot_1": agent.StatusWorking},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	a.disc.details = map[string]*discDetail{room: a.disc.d}
	a.openDiscTab(room)
	tt := newTester(a.build, 1360, 960)
	settle(tt)
	return a, tt, f, room, dir
}

// TestDiscussionPreSendQueueFullFlow 覆盖机器人预发送队列端到端交互：
// 1. 忙碌时发消息走 discussion.queue.enqueue（带 clientId/quote/syncToLark/attachments）且无输入仅显红方块 ■、有输入并排 ■ + ↑；
// 2. ✎ 召回传规范 id、将正文光标置尾并保留 recalledAttachments，在 48×48 缩略图条可见，重发时透传 recalledAttachments 免重传；
// 3. → 立即发送调 sendNow、🗑 整条/单图移除调 remove（单图传 attachmentId）；
// 4. 暂停态「继续发送」胶囊调 resume，send_failed 展示失败原因；
// 5. 点击 ■ 无确认弹窗直接调 discussion.stop；
// 6. 外部飞书 ExecQueued 带来源轻标、无 ✎ 召回钮，保留插队与取消能力。
func TestDiscussionPreSendQueueFullFlow(t *testing.T) {
	var mu sync.Mutex
	var calls []fakeCall
	record := func(method string, raw json.RawMessage) map[string]any {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		calls = append(calls, fakeCall{method: method, params: p})
		mu.Unlock()
		return p
	}

	var room string
	var dir string
	var imgRel1, imgRel2 string
	var queueState []store.DiscQueuedMessage
	var paused bool
	var pauseReason, pauseErr string

	snapshotResp := func(discKey string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{
			"discussion":       discKey,
			"queuedDrafts":     queueState,
			"queuePaused":      paused,
			"queuePauseReason": pauseReason,
			"queuePauseError":  pauseErr,
		}
	}

	a, tt, f, roomKey, tmpDir := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.queue.enqueue": func(_ context.Context, raw json.RawMessage) (any, error) {
			p := record("discussion.queue.enqueue", raw)
			body, _ := p["body"].(string)
			mu.Lock()
			item := store.DiscQueuedMessage{
				ID:         "dq_new_1",
				Discussion: room,
				Body:       body,
				State:      store.DiscQueueStateQueued,
				Attachments: []store.Attachment{
					{ID: "a_img1", Name: "pic1.png", Path: imgRel1, Type: "image/png", Size: 64},
					{ID: "a_img2", Name: "pic2.png", Path: imgRel2, Type: "image/png", Size: 64},
				},
			}
			queueState = append(queueState, item)
			mu.Unlock()
			return snapshotResp(room), nil
		},
		"discussion.queue.recall": func(_ context.Context, raw json.RawMessage) (any, error) {
			p := record("discussion.queue.recall", raw)
			id, _ := p["id"].(string)
			mu.Lock()
			var recalled store.DiscQueuedMessage
			var rest []store.DiscQueuedMessage
			for _, it := range queueState {
				if it.ID == id {
					recalled = it
				} else {
					rest = append(rest, it)
				}
			}
			queueState = rest
			mu.Unlock()
			res := snapshotResp(room)
			res["item"] = recalled
			res["recalledToken"] = "tok_recall_42"
			return res, nil
		},
		"discussion.queue.remove": func(_ context.Context, raw json.RawMessage) (any, error) {
			p := record("discussion.queue.remove", raw)
			id, _ := p["id"].(string)
			attID, _ := p["attachmentId"].(string)
			mu.Lock()
			var rest []store.DiscQueuedMessage
			for _, it := range queueState {
				if it.ID != id {
					rest = append(rest, it)
					continue
				}
				if attID != "" {
					var kept []store.Attachment
					for _, a0 := range it.Attachments {
						if a0.ID != attID {
							kept = append(kept, a0)
						}
					}
					it.Attachments = kept
					if len(it.Attachments) > 0 || it.Body != "" {
						rest = append(rest, it)
					}
				}
			}
			queueState = rest
			mu.Unlock()
			return snapshotResp(room), nil
		},
		"discussion.queue.sendNow": func(_ context.Context, raw json.RawMessage) (any, error) {
			p := record("discussion.queue.sendNow", raw)
			id, _ := p["id"].(string)
			mu.Lock()
			var rest []store.DiscQueuedMessage
			for _, it := range queueState {
				if it.ID != id {
					rest = append(rest, it)
				}
			}
			queueState = rest
			mu.Unlock()
			return snapshotResp(room), nil
		},
		"discussion.queue.resume": func(_ context.Context, raw json.RawMessage) (any, error) {
			record("discussion.queue.resume", raw)
			mu.Lock()
			paused = false
			pauseReason = ""
			pauseErr = ""
			mu.Unlock()
			return snapshotResp(room), nil
		},
		"discussion.stop": func(_ context.Context, raw json.RawMessage) (any, error) {
			record("discussion.stop", raw)
			return map[string]any{"state": "stopped"}, nil
		},
		"discussion.interrupt_prev": func(_ context.Context, raw json.RawMessage) (any, error) {
			record("discussion.interrupt_prev", raw)
			return map[string]any{"state": "queued"}, nil
		},
	})
	room = roomKey
	dir = tmpDir
	imgRel1 = filepath.Join(store.AttachmentDir("d_local_1"), "a_img1", "pic1.png")
	imgRel2 = filepath.Join(store.AttachmentDir("d_local_1"), "a_img2", "pic2.png")
	for _, rel := range []string{imgRel1, imgRel2} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, makeTinyTestPNG(t, color.RGBA{R: 60, G: 140, B: 220, A: 255}), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	m := L()
	// 1. 忙碌态空输入：只显示红方块停止钮 ■，不显示发送/入队按钮
	if _, ok := tt.Find(m.ChatComposerStop()); !ok {
		t.Fatalf("busy empty composer should show Stop button; texts=%v", tt.Texts())
	}
	if _, ok := tt.Find(m.ChatComposerEnqueue()); ok {
		t.Fatal("busy empty composer must not show enqueue button")
	}

	// 2. 点击 ■ 必须无确认弹窗直接发 discussion.stop
	if err := tt.Click(m.ChatComposerStop()); err != nil {
		t.Fatalf("click stop button: %v", err)
	}
	waitCall(t, tt, f, "discussion.stop")
	if a.confirming {
		t.Fatal("clicking stop button popped confirmation modal; expected direct soft stop")
	}
	until(t, tt, "stop finished", func() bool {
		a.runPending()
		return !a.discDockFor(room).stopping
	})

	// 3. 忙碌态输入文字 + 勾选引用 + 开启同步飞书 -> 红方块 ■ 与入队 ↑ 并排显示，点击入队调 discussion.queue.enqueue
	a.quoteDiscMessage(a.disc.d, a.disc.d.msgs[0])
	a.disc.syncToLark = true
	a.discDockFor(room).bumpComp()
	tt.Frame()
	if err := tt.Click(m.DiscQueuePlaceholder("研发搭档")); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("第二轮排查方案")
	tt.Frame()
	if _, stopOK := tt.Find(m.ChatComposerStop()); !stopOK {
		t.Fatal("busy non-empty composer missing Stop button")
	}
	if _, enqOK := tt.Find(m.ChatComposerEnqueue()); !enqOK {
		t.Fatal("busy non-empty composer missing Enqueue button")
	}
	if err := tt.Click(m.ChatComposerEnqueue()); err != nil {
		t.Fatalf("click enqueue: %v", err)
	}
	enqParams := waitCall(t, tt, f, "discussion.queue.enqueue")
	if enqParams["body"] != "第二轮排查方案" || enqParams["quote"] != "m1" || enqParams["syncToLark"] != true || enqParams["clientId"] == "" {
		t.Fatalf("unexpected enqueue params: %+v", enqParams)
	}
	until(t, tt, "queued draft appeared in tray", func() bool {
		a.runPending()
		tt.Frame()
		return len(a.disc.d.queuedDrafts) == 1 && tt.HasText("排队消息") && tt.HasText("第二轮排查方案")
	})

	// 4. 点开排队缩略图进入 Lightbox 并单删 1 张图 -> discussion.queue.remove(id, attachmentId)
	if err := tt.Click("pic1.png"); err != nil {
		t.Fatalf("click queue thumb to open lightbox: %v; texts=%v", err, tt.Texts())
	}
	settle(tt)
	if !tt.HasText(m.ChatLightboxRemoveImage()) {
		t.Fatalf("queue lightbox did not open; texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ChatLightboxRemoveImage()); err != nil {
		t.Fatalf("click remove image in lightbox: %v", err)
	}
	rmAttParams := waitCall(t, tt, f, "discussion.queue.remove")
	if rmAttParams["id"] != "dq_new_1" || rmAttParams["attachmentId"] != "a_img1" {
		t.Fatalf("unexpected single-attachment remove params: %+v", rmAttParams)
	}
	until(t, tt, "remaining attachment synced", func() bool {
		a.runPending()
		tt.Frame()
		return len(a.disc.d.queuedDrafts) == 1 && len(a.disc.d.queuedDrafts[0].Attachments) == 1
	})
	a.discDockFor(room).closeLightbox()
	settle(tt)

	// 5. 点击 ✎ 召回 -> 调 discussion.queue.recall(id)，正文回填且光标置尾、recalledAtts 装入 48×48 缩略图条，免重传再次入队
	if err := tt.Click(m.ChatQueueEditRecall()); err != nil {
		t.Fatalf("click recall button: %v", err)
	}
	recallParams := waitCall(t, tt, f, "discussion.queue.recall")
	if recallParams["id"] != "dq_new_1" {
		t.Fatalf("unexpected recall params: %+v", recallParams)
	}
	until(t, tt, "recalled draft restored", func() bool {
		a.runPending()
		tt.Frame()
		return a.disc.text == "第二轮排查方案" && len(a.disc.recalledAtts) == 1 && a.disc.recalledAtts[0].Token == "tok_recall_42"
	})
	ds := a.discDockFor(room)
	if !ds.inputEl.Focused() {
		t.Fatal("recall did not focus disc-input")
	}
	// 直接继续打字应追加在末尾（证明光标置尾）
	tt.Type("补充")
	tt.Frame()
	if a.disc.text != "第二轮排查方案补充" {
		t.Fatalf("expected recalled cursor at end, got %q", a.disc.text)
	}

	// 机器人空闲时重新提交：走 discussion.post 并透传 recalledAttachments（不复制 attachments）
	a.disc.d.execs = map[string]discExec{}
	a.disc.d.queuedDrafts = nil
	a.disc.d.queuePaused = false
	a.markDiscDirty()
	tt.Frame()
	if err := tt.Click(m.ChatComposerSend()); err != nil {
		t.Fatalf("click send after recall: %v", err)
	}
	postParams := waitCall(t, tt, f, "discussion.post")
	rawRec, ok := postParams["recalledAttachments"].([]any)
	if !ok || len(rawRec) != 1 {
		t.Fatalf("expected recalledAttachments in discussion.post, got %+v", postParams)
	}
	recMap, _ := rawRec[0].(map[string]any)
	if recMap["token"] != "tok_recall_42" || recMap["attachmentId"] != "a_img2" {
		t.Fatalf("unexpected recalledAttachment ref: %+v", recMap)
	}
	if _, hasRawAtts := postParams["attachments"]; hasRawAtts {
		t.Fatalf("recalled-only resend must not re-upload raw attachments: %+v", postParams)
	}
	until(t, tt, "post cleared draft", func() bool {
		a.runPending()
		return a.disc.text == "" && len(a.disc.recalledAtts) == 0
	})

	// 6. 暂停态（send_failed 展示失败原因）+「继续发送」胶囊调 resume + → 调 sendNow + 🗑 调 remove + 外部飞书 ExecQueued 兼容
	mu.Lock()
	queueState = []store.DiscQueuedMessage{
		{ID: "dq_a", Discussion: room, Body: "待发甲", State: store.DiscQueueStateQueued},
		{ID: "dq_b", Discussion: room, Body: "待发乙", State: store.DiscQueueStateQueued},
	}
	paused = true
	pauseReason = store.DiscQueuePauseSendFailed
	pauseErr = "disk full"
	mu.Unlock()
	a.disc.d.queuedDrafts = append([]store.DiscQueuedMessage(nil), queueState...)
	a.disc.d.queuePaused = true
	a.disc.d.queuePauseReason = store.DiscQueuePauseSendFailed
	a.disc.d.queuePauseError = "disk full"
	a.disc.d.msgs = append(a.disc.d.msgs, discMessage{
		ID: "m_lark_q", Seq: 2, Kind: "user", AuthorName: "飞书同事", AuthorID: "ou_peer", Body: "飞书外部排队项",
		Target: "mb_dev", Execution: "x_lark_q", CreatedAt: time.Now(),
	})
	a.disc.d.execs = map[string]discExec{
		"x_run":    {ID: "x_run", Member: "mb_dev", Message: "m1", State: "running", Worker: "t_bot_1", CreatedAt: time.Now().Add(-time.Minute)},
		"x_lark_q": {ID: "x_lark_q", Member: "mb_dev", Message: "m_lark_q", State: "queued", CreatedAt: time.Now()},
	}
	a.markDiscDirty()
	settle(tt)

	if !tt.HasText("disk full") || !tt.HasText(m.ChatQueueResume()) {
		t.Fatalf("paused send_failed tray missing error or resume pill; texts=%v", tt.Texts())
	}
	if !tt.HasText("飞书外部排队项") || !tt.HasText(m.DiscLarkSource()) {
		t.Fatalf("external Feishu ExecQueued missing from queue tray or missing source badge; texts=%v", tt.Texts())
	}
	// 2 条预发送草稿有 ✎，1 条外部飞书 ExecQueued 不显示 ✎ -> ✎ 计数恰为 2
	if editCount := countText(tt, m.ChatQueueEditRecall()); editCount != 2 {
		t.Fatalf("expected 2 edit buttons (none for external ExecQueued), got %d", editCount)
	}

	// 点击「继续发送」-> discussion.queue.resume
	if err := tt.Click(m.ChatQueueResume()); err != nil {
		t.Fatalf("click resume pill: %v", err)
	}
	waitCall(t, tt, f, "discussion.queue.resume")
	until(t, tt, "queue unpaused", func() bool {
		a.runPending()
		tt.Frame()
		return !a.disc.d.queuePaused
	})

	// 点击首条 → -> discussion.queue.sendNow
	if err := tt.Click(m.ChatQueueSendNow()); err != nil {
		t.Fatalf("click sendNow: %v", err)
	}
	snParams := waitCall(t, tt, f, "discussion.queue.sendNow")
	if snParams["id"] != "dq_a" {
		t.Fatalf("unexpected sendNow params: %+v", snParams)
	}
	until(t, tt, "dq_a removed after sendNow", func() bool {
		a.runPending()
		tt.Frame()
		return len(a.disc.d.queuedDrafts) == 1 && a.disc.d.queuedDrafts[0].ID == "dq_b"
	})

	// 点击剩余草稿 🗑 -> discussion.queue.remove（不带 attachmentId 删整条）
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	if err := tt.Click(m.ChatQueueRemove()); err != nil {
		t.Fatalf("click remove draft: %v", err)
	}
	rmDraft := waitCall(t, tt, f, "discussion.queue.remove")
	if rmDraft["id"] != "dq_b" || rmDraft["attachmentId"] != nil {
		t.Fatalf("unexpected whole-item remove params: %+v", rmDraft)
	}
	until(t, tt, "dq_b removed", func() bool {
		a.runPending()
		tt.Frame()
		return len(a.disc.d.queuedDrafts) == 0
	})

	// 外部飞书 ExecQueued 的 → 调 discussion.interrupt_prev，完成后 🗑 调 discussion.cancel
	if err := tt.Click(m.ChatQueueSendNow()); err != nil {
		t.Fatalf("click external queued preempt: %v", err)
	}
	ipParams := waitCall(t, tt, f, "discussion.interrupt_prev")
	if ipParams["execution"] != "x_lark_q" || ipParams["prevExec"] != "x_run" {
		t.Fatalf("unexpected external interrupt_prev params: %+v", ipParams)
	}
	until(t, tt, "external preempt settled", func() bool {
		a.runPending()
		tt.Frame()
		return !a.discDockFor(room).isQueueBusy(discQueueExecIDPrefix + "x_lark_q")
	})
	if err := tt.Click(m.ChatQueueRemove()); err != nil {
		t.Fatalf("click external queued cancel: %v", err)
	}
	cancelParams := waitCall(t, tt, f, "discussion.cancel")
	if cancelParams["execution"] != "x_lark_q" {
		t.Fatalf("unexpected external cancel params: %+v", cancelParams)
	}
}

// TestDiscussionEnqueueHotUpgradeFallback 验证热升级降级：当常驻进程返回 method_not_found / unknown_method 时，
// 普通文本/新附件自动优雅回退到 discussion.post；含 recalledAttachments 时绝不静默丢图。
func TestDiscussionEnqueueHotUpgradeFallback(t *testing.T) {
	a, tt, f, room, _ := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.queue.enqueue": func(_ context.Context, _ json.RawMessage) (any, error) {
			return nil, rpc.Errorf("method_not_found", "unknown method discussion.queue.enqueue")
		},
	})

	// 1. 忙碌态纯文本 -> enqueue 返回 method_not_found 后回退 discussion.post
	a.disc.text = "热升级兼容消息"
	a.discDockFor(room).textSig.Set("热升级兼容消息")
	a.discDockFor(room).bumpComp()
	tt.Frame()
	if err := tt.Click(L().ChatComposerEnqueue()); err != nil {
		t.Fatalf("click enqueue for fallback: %v", err)
	}
	p := waitCall(t, tt, f, "discussion.post")
	if p["body"] != "热升级兼容消息" {
		t.Fatalf("fallback discussion.post body = %v, want 热升级兼容消息", p["body"])
	}
	until(t, tt, "fallback cleared draft", func() bool {
		a.runPending()
		return a.disc.text == ""
	})

	// 2. 含召回附件时绝不降级吞掉附件，应保留草稿并展示错误
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	a.disc.text = "带召回附件"
	a.disc.recalledAtts = []discRecalledAttachment{{Token: "tok_x", AttachmentID: "a_x", Name: "x.txt", Path: "x.txt"}}
	a.discDockFor(room).textSig.Set("带召回附件")
	a.discDockFor(room).bumpComp()
	tt.Frame()
	if err := tt.Click(L().ChatComposerEnqueue()); err != nil {
		t.Fatalf("click enqueue with recalled att: %v", err)
	}
	waitCall(t, tt, f, "discussion.queue.enqueue")
	until(t, tt, "recalled enqueue error surfaced", func() bool {
		a.runPending()
		return !a.disc.sending && a.discDockFor(room).composerErr != ""
	})
	if _, posted := f.find("discussion.post"); posted {
		t.Fatal("recalledAttachments enqueue must not fall back to discussion.post")
	}
}

// TestDiscussionHistoryPagingPreservesRealtimeFields 验证历史翻页（before/after/around）绝不覆盖清空
// 已有的 queuedDrafts / queuePaused / memberTasks / memberTodos / memberContext，而全量/增量轮询正常更新。
func TestDiscussionHistoryPagingPreservesRealtimeFields(t *testing.T) {
	var room string
	a, tt, f, roomKey, _ := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.show": func(_ context.Context, raw json.RawMessage) (any, error) {
			// 模拟后端历史翻页跳过顶层实时字段扫描，返回零值/nil
			return discView{
				Discussion: discSummary{Key: room, Status: "active", MsgSeq: 20},
				Messages:   []discMessage{{ID: "m_hist", Seq: 5, Kind: "user", Body: "历史旧消息", CreatedAt: time.Now().Add(-time.Hour)}},
				Live:       map[string]string{"t_bot_1": agent.StatusWorking},
			}, nil
		},
	})
	room = roomKey
	pct := 42
	d := a.disc.d
	d.msgs = []discMessage{{ID: "m_cur", Seq: 10, Kind: "user", Body: "当前消息", CreatedAt: time.Now()}}
	d.more = true
	d.moreAfter = true
	d.queuedDrafts = []store.DiscQueuedMessage{{ID: "dq_keep", Discussion: room, Body: "保留排队", State: store.DiscQueueStateQueued}}
	d.queuePaused = true
	d.queuePauseReason = store.DiscQueuePauseUserStop
	d.queuePauseError = "err_keep"
	d.memberTasks = map[string]rpc.SessionChatTasksState{
		"mb_dev": {RunningCount: 1, Items: []rpc.SessionChatTask{{ID: "worker:k_1111aaaa", Kind: "worker", Status: "running"}}},
	}
	d.memberTodos = map[string][]history.TodoItem{
		"mb_dev": {{Content: "保持 Todo", Status: "in_progress"}},
	}
	d.memberContext = map[string]rpc.SessionChatContextBrief{
		"mb_dev": {Known: true, Used: 84000, Window: 200000, Percent: &pct},
	}

	for _, mode := range []string{"older", "newer", "around"} {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		switch mode {
		case "older":
			a.loadOlder(room)
		case "newer":
			a.loadNewer(room)
		case "around":
			a.loadPage(room, "around", map[string]any{"around": int64(5)}, "")
		}
		waitCall(t, tt, f, "discussion.show")
		until(t, tt, "paging finished "+mode, func() bool {
			a.runPending()
			return !a.disc.d.pagingBusy()
		})
		if len(d.queuedDrafts) != 1 || d.queuedDrafts[0].ID != "dq_keep" ||
			!d.queuePaused || d.queuePauseReason != store.DiscQueuePauseUserStop || d.queuePauseError != "err_keep" ||
			len(d.memberTasks["mb_dev"].Items) != 1 || len(d.memberTodos["mb_dev"]) != 1 || !d.memberContext["mb_dev"].Known {
			t.Fatalf("history paging (%s) clobbered realtime fields: drafts=%+v paused=%v tasks=%+v todos=%+v ctx=%+v",
				mode, d.queuedDrafts, d.queuePaused, d.memberTasks, d.memberTodos, d.memberContext)
		}
	}

	// since > 0 增量轮询则正常更新顶层实时字段
	newPct := 55
	delta := discView{
		Discussion:  d.info,
		Delta:       true,
		Live:        map[string]string{"t_bot_1": agent.StatusWorking},
		QueuePaused: false,
		MemberContext: map[string]rpc.SessionChatContextBrief{
			"mb_dev": {Known: true, Used: 110000, Window: 200000, Percent: &newPct},
		},
	}
	a.applyDiscussions(&discPoll{view: &delta, key: room, since: d.rev, gen: a.discGen()})
	if d.queuePaused || len(d.queuedDrafts) != 0 || d.memberContext["mb_dev"].Used != 110000 {
		t.Fatalf("delta poll did not update top-level realtime fields: drafts=%+v paused=%v ctx=%+v", d.queuedDrafts, d.queuePaused, d.memberContext)
	}
}

// TestDiscussionDockStackTodoTasksPermContext 覆盖底部停靠区严格顺序与全部组件能力：
// 1. Todo 栏渲染与展开；
// 2. 多级 chatTasksBar（Depth 0/1/2 缩进、存活 worker 跳本机终端、已结束 worker 经本机 task.show 开报告/历史、完成胶囊 × 关闭）；
// 3. 垂直编号 chatPermissionDock（AllowRoundEligible 1–4 选项、BlockedSegments 危险段高亮、快捷键直选、右上终端速览）；
// 4. 离线/空闲回收机器人 228.5° 上下文表盘（读取 memberContext，点击经本机调用 session.chat.context 弹出构成浮卡）。
func TestDiscussionDockStackTodoTasksPermContext(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "subtask-report.md")
	if err := os.WriteFile(reportPath, []byte("# 子任务报告\n\n一切正常"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ctxCallParams map[string]any
	var permCallParams map[string]any
	var mu sync.Mutex

	a, tt, f, room, _ := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.permission.decide": func(_ context.Context, raw json.RawMessage) (any, error) {
			mu.Lock()
			_ = json.Unmarshal(raw, &permCallParams)
			mu.Unlock()
			return rpc.PermissionDecideResult{Decided: true}, nil
		},
		"terminal.read": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"lines": []string{"$ git push --force", "Allow? [y/N]"}}, nil
		},
		"task.show": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{
				"id":          "k_2222bbbb",
				"workspaceId": "w1",
				"status":      "done",
				"report":      reportPath,
			}, nil
		},
		"session.chat.context": func(_ context.Context, raw json.RawMessage) (any, error) {
			mu.Lock()
			_ = json.Unmarshal(raw, &ctxCallParams)
			mu.Unlock()
			pct := 36
			catPct := 24.5
			return rpc.SessionChatContextResult{
				Agent:       "claude",
				SessionID:   "sess_offline_1",
				Known:       true,
				Detailed:    true,
				TotalTokens: 72000,
				MaxTokens:   200000,
				Percent:     &pct,
				Categories: []rpc.SessionChatContextCategory{
					{ID: "messages", Name: "Messages", Tokens: 49000, Percent: &catPct, Kind: "used"},
				},
			}, nil
		},
	})

	// 模拟离线空闲回收的机器人（Worker == ""，TaskID == ""），同时挂接 Todo、多级任务树、待审批权限与上下文读数
	a.disc.d.members[0].Worker = ""
	a.disc.d.members[0].TaskID = ""
	w1 := a.workspace("w1")
	w1.Terminals = append(w1.Terminals, terminalInfo{
		ID: "t_sub_live", WorkspaceID: "w1", Agent: "codex", Title: "子任务终端", Running: true,
	})
	a.indexWorkspaces()

	nowMs := time.Now().UnixMilli()
	pct := 36
	a.disc.d.memberTodos = map[string][]history.TodoItem{
		"mb_dev": {
			{Content: "拉取阶段 2A 字段", Status: "completed"},
			{Content: "验证停靠区顺序", Status: "in_progress", ActiveForm: "正在验证停靠区顺序"},
		},
	}
	a.disc.d.memberTasks = map[string]rpc.SessionChatTasksState{
		"mb_dev": {
			RunningCount: 1,
			Items: []rpc.SessionChatTask{
				{ID: "worker:k_1111aaaa", Kind: "worker", Status: "running", Depth: 0, Command: "一级派发任务", TerminalID: "t_sub_live", StartedAtMs: nowMs - 5000},
				{ID: "worker:k_2222bbbb", Kind: "worker", Status: "completed", Depth: 1, Command: "二级已结束任务", StartedAtMs: nowMs - 4000, EndedAtMs: nowMs - 1000},
			},
		},
	}
	a.disc.d.perms = []discPerm{{
		ID:                 "perm_v1",
		ExecID:             "x_run",
		Worker:             "t_bot_1",
		Member:             "mb_dev",
		Agent:              "claude",
		Tool:               "Bash",
		Summary:            "rm -rf /tmp/demo",
		FullCommand:        "cd /tmp\nrm -rf /tmp/demo",
		Workspace:          "/tmp",
		BlockedSegments:    []string{"rm -rf"},
		RuleLabel:          "Bash: rm",
		AllowRoundEligible: true,
		CreatedAt:          time.Now(),
	}}
	a.disc.d.memberContext = map[string]rpc.SessionChatContextBrief{
		"mb_dev": {Known: true, Used: 72000, Window: 200000, Percent: &pct, Agent: "claude", SessionID: "sess_offline_1"},
	}
	a.disc.d.queuedDrafts = []store.DiscQueuedMessage{
		{ID: "dq_order", Discussion: room, Body: "排队顺序校验", State: store.DiscQueueStateQueued},
	}
	a.markDiscDirty()
	settle(tt)

	m := L()
	// 1. 验证垂直顺序：Todo < Tasks < Perm < QueueTray < Composer
	todoRect, okTodo := tt.Find("正在验证停靠区顺序")
	tasksRect, okTasks := tt.Find(m.ChatTasksRunningBadge(1))
	permRect, okPerm := tt.Find(m.ChatPermTitle("Bash"))
	queueRect, okQueue := tt.Find(m.ChatQueueTitle())
	compRect, okComp := tt.Find(m.DiscQueuePlaceholder("研发搭档"))
	if !okTodo || !okTasks || !okPerm || !okQueue || !okComp {
		t.Fatalf("missing dock sections: todo=%v tasks=%v perm=%v queue=%v comp=%v texts=%v",
			okTodo, okTasks, okPerm, okQueue, okComp, tt.Texts())
	}
	if !(todoRect.Y < tasksRect.Y && tasksRect.Y < permRect.Y && permRect.Y < queueRect.Y && queueRect.Y < compRect.Y) {
		t.Fatalf("dock vertical order mismatch: todo=%.1f tasks=%.1f perm=%.1f queue=%.1f comp=%.1f",
			todoRect.Y, tasksRect.Y, permRect.Y, queueRect.Y, compRect.Y)
	}

	// 2. 验证垂直编号权限卡：1-4 选项含「本轮允许」、危险段高亮、右上终端速览
	for _, want := range []string{m.ChatPermAllow(), m.ChatPermAllowRound(), m.DiscPermAllowSession(), m.ChatPermDeny(), "rm -rf"} {
		if !tt.HasText(want) {
			t.Fatalf("permission dock missing %q; texts=%v", want, tt.Texts())
		}
	}
	if err := tt.Click(m.ChatPeekTerminal()); err != nil {
		t.Fatalf("click peek terminal: %v", err)
	}
	waitCall(t, tt, f, "terminal.read")
	until(t, tt, "term peek lines loaded", func() bool {
		a.runPending()
		tt.Frame()
		return tt.HasText("$ git push --force")
	})
	a.closeDiscTermPeek(a.discDockFor(room))
	settle(tt)

	// 输入框为空按数字键 2 快捷触发 allow_round
	a.discDockFor(room).inputEl.Focus()
	tt.Frame()
	tt.Key(0, ui.Key2)
	waitCall(t, tt, f, "discussion.permission.decide")
	mu.Lock()
	gotPerm := permCallParams
	mu.Unlock()
	if gotPerm["permId"] != "perm_v1" || gotPerm["behavior"] != "allow_round" {
		t.Fatalf("shortcut key 2 perm decide = %+v, want allow_round", gotPerm)
	}
	a.disc.d.perms = nil
	a.markDiscDirty()
	settle(tt)

	// 3. 验证离线机器人 228.5° 上下文表盘：展示 72K，点击通过本机调用 session.chat.context(discussion, member) 弹出构成浮卡
	if !tt.HasText("72K") {
		t.Fatalf("offline robot context gauge missing 72K; texts=%v", tt.Texts())
	}
	if err := tt.Click("72K"); err != nil {
		t.Fatalf("click context gauge: %v", err)
	}
	waitCall(t, tt, f, "session.chat.context")
	mu.Lock()
	gotCtx := ctxCallParams
	mu.Unlock()
	if gotCtx["discussion"] != room || gotCtx["member"] != "mb_dev" {
		t.Fatalf("unexpected session.chat.context params: %+v", gotCtx)
	}
	until(t, tt, "context breakdown popover loaded", func() bool {
		a.runPending()
		tt.Frame()
		return tt.HasText(m.ChatContextCatMessages()) && tt.HasText("24.5%")
	})
	a.discDockFor(room).closeContextPop()
	settle(tt)

	// 4. 展开多级后台任务条：验证 Depth=1 缩进大于 Depth=0，点击已结束任务调 task.show 打开报告
	if err := tt.Click(m.ChatTasksRunningBadge(1)); err != nil {
		t.Fatalf("expand tasks bar: %v", err)
	}
	settle(tt)
	r0, ok0 := tt.Find("一级派发任务")
	r1, ok1 := tt.Find("二级已结束任务")
	if !ok0 || !ok1 {
		t.Fatalf("expanded tasks bar missing items: ok0=%v ok1=%v texts=%v", ok0, ok1, tt.Texts())
	}
	if r1.X <= r0.X {
		t.Fatalf("expected Depth=1 task indented right of Depth=0: r0.X=%.1f r1.X=%.1f", r0.X, r1.X)
	}
	if err := tt.Click("二级已结束任务"); err != nil {
		t.Fatalf("click ended worker task: %v", err)
	}
	taskShowParams := waitCall(t, tt, f, "task.show")
	if taskShowParams["task"] != "k_2222bbbb" {
		t.Fatalf("unexpected task.show params: %+v", taskShowParams)
	}
	until(t, tt, "ended worker report opened", func() bool {
		a.runPending()
		tt.Frame()
		return tt.HasText("子任务报告")
	})

	// 切回机器人会话，验证点击存活 worker 跳转本机终端
	a.openDiscTab(room)
	a.setDiscActiveTab(a.discTabsFor(room), "")
	a.markDirty()
	settle(tt)
	if err := tt.Click("一级派发任务"); err != nil {
		t.Fatalf("click live worker task: %v", err)
	}
	settle(tt)
	if a.selected != "w1" {
		t.Fatalf("clicking live worker did not switch to local workspace w1, got %q", a.selected)
	}

	// 5. 切回机器人会话：Todo 全部完成后 4s 自动退场，且仅剩已结束派发 worker 时自动折起为完成胶囊支持 × 关闭
	a.openDiscTab(room)
	a.setDiscActiveTab(a.discTabsFor(room), "")
	a.markDirty()
	settle(tt)
	prevLinger := chatTodoAllDoneLinger
	chatTodoAllDoneLinger = 60 * time.Millisecond
	t.Cleanup(func() { chatTodoAllDoneLinger = prevLinger })
	a.disc.d.memberTodos["mb_dev"] = []history.TodoItem{
		{Content: "拉取阶段 2A 字段", Status: "completed"},
		{Content: "验证停靠区顺序", Status: "completed"},
	}
	a.disc.d.memberTasks["mb_dev"] = rpc.SessionChatTasksState{
		RunningCount: 0,
		Items: []rpc.SessionChatTask{
			{ID: "worker:k_2222bbbb", Kind: "worker", Status: "completed", Depth: 0, Command: "二级已结束任务", StartedAtMs: nowMs - 4000, EndedAtMs: nowMs - 1000},
		},
	}
	a.markDiscDirty()
	tt.Frame()
	if !tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected all-done todo bar visible during linger window; texts=%v", tt.Texts())
	}
	if !tt.HasText(m.ChatTasksEndedBadge(1)) {
		t.Fatalf("expected ended worker completion capsule; texts=%v", tt.Texts())
	}
	pass(tt, chatTodoAllDoneLinger+100*time.Millisecond)
	tt.Advance(350 * time.Millisecond)
	settle(tt)
	if tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected completed todo bar to auto-hide after linger; texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ChatTasksDismiss()); err != nil {
		t.Fatalf("click dismiss ended tasks capsule: %v", err)
	}
	tt.Advance(350 * time.Millisecond)
	settle(tt)
	if tt.HasText(m.ChatTasksEndedBadge(1)) {
		t.Fatalf("ended tasks capsule still visible after dismiss; texts=%v", tt.Texts())
	}
}

// TestDiscussionSlashPopoverAndEnvBarFeishuClamp 验证 /new 斜杠浮层锚定选择置尾、剪贴板多文件粘贴与无底色环境栏飞书权限策略裁剪。
func TestDiscussionSlashPopoverAndEnvBarFeishuClamp(t *testing.T) {
	a, tt, _, room, _ := setupPhase3BotFixture(t, nil)
	ds := a.discDockFor(room)

	// 1. 输入 "/" 弹出 anchored 斜杠浮层并展示 /new，点击插入光标置尾
	ds.inputEl.Focus()
	tt.Frame()
	tt.Type("/")
	settle(tt)
	if !tt.HasText("/new") || !tt.HasText(L().ChatSlashTitle()) {
		t.Fatalf("slash popover missing /new; texts=%v", tt.Texts())
	}
	if err := tt.Click("/new"); err != nil {
		t.Fatalf("click /new slash item: %v", err)
	}
	tt.Frame()
	if a.disc.text != "/new" {
		t.Fatalf("expected /new inserted, got %q", a.disc.text)
	}

	// 2. 剪贴板多文件粘贴与 OnFileDrop 均正常挂入 48×48 附件条且不重建 TextArea
	origIn := ds.inputEl
	imgFile := filepath.Join(t.TempDir(), "shot.png")
	txtFile := filepath.Join(t.TempDir(), "notes.md")
	_ = os.WriteFile(imgFile, makeTinyTestPNG(t, color.RGBA{R: 20, G: 180, B: 90, A: 255}), 0o600)
	_ = os.WriteFile(txtFile, []byte("memo"), 0o600)
	if !a.attachDiscDraftPaths(room, ds, []string{imgFile, txtFile}) {
		t.Fatal("attachDiscDraftPaths returned false")
	}
	settle(tt)
	if ds.inputEl != origIn {
		t.Fatal("attaching files rebuilt disc-input")
	}
	if !tt.HasText("notes.md") {
		t.Fatalf("non-image file capsule missing from draft strip; texts=%v", tt.Texts())
	}

	// 3. 飞书权限策略 3 条裁剪路径（taskAgent / 群聊 EffectiveForChat / 外部 p2p allowlist）在环境栏均生效
	a.disc.d.members[0].Permission = store.BotPermSkip
	a.disc.d.members[0].Sandbox = agent.SandboxHost
	a.lark.bots = []lark.BotConfig{
		{
			ID:        "lb_task",
			Name:      "TaskBot",
			TaskAgent: &lark.TaskAgentConfig{Enabled: true, MaxPermission: lark.PermReadOnly},
		},
		{
			ID:            "lb_grp",
			Name:          "GroupBot",
			GroupDefaults: &lark.GroupDefaultsConfig{MaxPermission: lark.PermAsk},
		},
		{
			ID:         "lb_ext",
			Name:       "ExtDMBot",
			ExternalDM: &lark.ExternalDMConfig{Policy: lark.ExternalDMAllowlist, TargetBotID: "b_dev", MaxPermission: lark.PermReadOnly},
		},
	}

	// 3a. taskAgent 上限：skip -> readonly
	a.disc.d.info.Lark = true
	a.disc.d.info.LarkBotID = "lb_task"
	a.disc.d.info.LarkChatType = "task"
	a.disc.d.info.LarkChatID = "task:t1"
	clampedTask := a.resolveDiscLarkPolicy(a.disc.d, "b_dev", store.BotPermSkip, agent.SandboxHost)
	if clampedTask.perm != store.BotPermReadOnly || !discPolicyPresetBlocked(store.BotPermSkip, agent.SandboxHost, clampedTask.maxPerm, clampedTask.minSandbox) {
		t.Fatalf("taskAgent clamp failed: %+v", clampedTask)
	}

	// 3b. 群聊 EffectiveForChat 上限：skip -> ask
	a.disc.d.info.LarkBotID = "lb_grp"
	a.disc.d.info.LarkChatType = "group"
	a.disc.d.info.LarkChatID = "oc_group_1"
	clampedGrp := a.resolveDiscLarkPolicy(a.disc.d, "b_dev", store.BotPermSkip, agent.SandboxHost)
	if clampedGrp.perm != store.BotPermAsk || !discPolicyPresetBlocked(store.BotPermSkip, agent.SandboxHost, clampedGrp.maxPerm, clampedGrp.minSandbox) {
		t.Fatalf("group EffectiveForChat clamp failed: %+v", clampedGrp)
	}

	// 3c. 外部 p2p allowlist 上限：skip -> readonly
	a.disc.d.info.LarkBotID = "lb_ext"
	a.disc.d.info.LarkChatType = "p2p"
	a.disc.d.info.LarkChatID = "oc_dm_ext"
	clampedExt := a.resolveDiscLarkPolicy(a.disc.d, "b_dev", store.BotPermSkip, agent.SandboxHost)
	if clampedExt.perm != store.BotPermReadOnly || !discPolicyPresetBlocked(store.BotPermSkip, agent.SandboxHost, clampedExt.maxPerm, clampedExt.minSandbox) {
		t.Fatalf("external p2p allowlist clamp failed: %+v", clampedExt)
	}
	// 渲染环境栏确认裁剪后的「只读」标签真实展示
	a.markDiscDirty()
	settle(tt)
	if !tt.HasText(L().BotsPermReadOnly()) {
		t.Fatalf("env bar did not display clamped read-only policy label; texts=%v", tt.Texts())
	}
}

// TestChatStepGroupTaskLinkSigSequentialHash 验证阶段 1 复审微瑕修复：
// 偶数条提及相同任务号的 reasoning 项改为 FNV 顺序写入，不再因异或抵消归零。
func TestChatStepGroupTaskLinkSigSequentialHash(t *testing.T) {
	a := &app{
		tasks: []taskInfo{{ID: "k_1234abcd", Status: "running"}},
	}
	g := &chatStepGroup{
		Items: []chatStepItem{
			{Kind: "reasoning", Text: "检查子任务 k_1234abcd 进度"},
			{Kind: "reasoning", Text: "再次确认子任务 k_1234abcd 状态"},
		},
	}
	if sig := a.chatStepGroupTaskLinkSig(g); sig == 0 {
		t.Fatal("even count of identical task references cancelled to 0 (XOR bug regression)")
	}
	empty := &chatStepGroup{
		Items: []chatStepItem{{Kind: "reasoning", Text: "没有任务引用"}},
	}
	if sig := a.chatStepGroupTaskLinkSig(empty); sig != 0 {
		t.Fatalf("expected 0 when no task links match, got %x", sig)
	}
	if !strings.HasPrefix("k_1234abcd", "k_") {
		t.Fatal("unreachable")
	}
}
