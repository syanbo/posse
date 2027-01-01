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
	"posse/internal/cheatsheet"
	"posse/internal/history"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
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
// 6. 已落库的外部飞书 ExecQueued 不进入底部排队托盘，仅保留在正文消息流中（保留「排队中 / 中止前序并执行 / 取消」）。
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

	// 6. 暂停态（send_failed 展示失败原因）+「继续发送」胶囊调 resume + → 调 sendNow + 🗑 调 remove；
	// 已落库的外部飞书 ExecQueued 仅留正文消息流，不重复混入底部排队托盘，且草稿清空后托盘隐藏。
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
		ID: "m_lark_q", Seq: 2, Kind: "user", AuthorName: "飞书同事", AuthorID: "lark:ou_peer", Body: "飞书外部排队项",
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
	// 飞书外部排队项仅在正文消息流出现一次，不重复出现在底部托盘；托盘内仅有 2 条本地草稿（各带 → 与 ✎）
	if n := countText(tt, "飞书外部排队项"); n != 1 {
		t.Fatalf("external Feishu ExecQueued should appear once (in feed only, not duplicated in tray), got %d; texts=%v", n, tt.Texts())
	}
	if editCount := countText(tt, m.ChatQueueEditRecall()); editCount != 2 {
		t.Fatalf("expected 2 edit buttons for 2 queued drafts, got %d", editCount)
	}
	if snCount := countText(tt, m.ChatQueueSendNow()); snCount != 2 {
		t.Fatalf("expected 2 sendNow buttons for 2 queued drafts, got %d", snCount)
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
	until(t, tt, "dq_b removed and tray hidden", func() bool {
		a.runPending()
		tt.Frame()
		return len(a.disc.d.queuedDrafts) == 0 && !tt.HasText(m.ChatQueueTitle())
	})

	// 即使仍存在 ExecQueued，底部排队托盘也保持隐藏；正文消息流中的「中止前序并执行」与「取消」完好可用
	if tt.HasText(m.ChatQueueSendNow()) || tt.HasText(m.ChatQueueRemove()) {
		t.Fatalf("queue tray action buttons leaked when queuedDrafts is empty; texts=%v", tt.Texts())
	}
	if !tt.HasText(m.DiscExecQueued()) || !tt.HasText(m.DiscInterruptPrev()) {
		t.Fatalf("feed ExecQueued card missing queued state or interrupt_prev button; texts=%v", tt.Texts())
	}
	if err := tt.Click(m.DiscInterruptPrev()); err != nil {
		t.Fatalf("click feed interrupt_prev: %v", err)
	}
	ipParams := waitCall(t, tt, f, "discussion.interrupt_prev")
	if ipParams["execution"] != "x_lark_q" || ipParams["prevExec"] != "x_run" {
		t.Fatalf("unexpected feed interrupt_prev params: %+v", ipParams)
	}
	if err := tt.Click(m.CommonCancel()); err != nil {
		t.Fatalf("click feed cancel: %v", err)
	}
	cancelParams := waitCall(t, tt, f, "discussion.cancel")
	if cancelParams["execution"] != "x_lark_q" {
		t.Fatalf("unexpected feed cancel params: %+v", cancelParams)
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

// TestDiscussionPermKeyGatingLightboxContextAndFocus 回归覆盖 P1-2：
// 1. 打开排队图片 Lightbox 时按 ←/→ 正常翻图且按 ←/→/Enter/1–4 绝不误批挂起权限；
// 2. 打开上下文浮卡或终端速览浮层时按 1–4/Enter/↑/↓ 绝不误批权限；
// 3. 焦点落在非输入区按钮（非 col / 非 disc-input）时按 1–4/Enter 绝不误批权限；
// 4. 回到空 disc-input 且无浮层时按 1 正常批准权限。
func TestDiscussionPermKeyGatingLightboxContextAndFocus(t *testing.T) {
	var mu sync.Mutex
	var decidedCalls []map[string]any
	a, tt, f, room, dir := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.permission.decide": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			decidedCalls = append(decidedCalls, p)
			mu.Unlock()
			return rpc.PermissionDecideResult{Decided: true}, nil
		},
		"session.chat.context": func(_ context.Context, _ json.RawMessage) (any, error) {
			pct := 30
			return rpc.SessionChatContextResult{Known: true, TotalTokens: 60000, MaxTokens: 200000, Percent: &pct}, nil
		},
		"terminal.read": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"lines": []string{"ready"}}, nil
		},
	})

	imgRel1 := filepath.Join(store.AttachmentDir("d_local_1"), "a_lb1", "lb1.png")
	imgRel2 := filepath.Join(store.AttachmentDir("d_local_1"), "a_lb2", "lb2.png")
	for _, rel := range []string{imgRel1, imgRel2} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, makeTinyTestPNG(t, color.RGBA{R: 120, G: 80, B: 200, A: 255}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pct := 30
	a.disc.d.perms = []discPerm{{
		ID:                 "perm_gate_1",
		ExecID:             "x_run",
		Worker:             "t_bot_1",
		Member:             "mb_dev",
		Agent:              "claude",
		Tool:               "Bash",
		Summary:            "rm -rf /tmp/x",
		AllowRoundEligible: true,
		CreatedAt:          time.Now(),
	}}
	a.disc.d.queuedDrafts = []store.DiscQueuedMessage{{
		ID:         "dq_lb",
		Discussion: room,
		Body:       "带双图排队项",
		State:      store.DiscQueueStateQueued,
		Attachments: []store.Attachment{
			{ID: "a_lb1", Name: "lb1.png", Path: imgRel1, Type: "image/png", Size: 64},
			{ID: "a_lb2", Name: "lb2.png", Path: imgRel2, Type: "image/png", Size: 64},
		},
	}}
	a.disc.d.memberContext = map[string]rpc.SessionChatContextBrief{
		"mb_dev": {Known: true, Used: 60000, Window: 200000, Percent: &pct, Agent: "claude"},
	}
	a.markDiscDirty()
	settle(tt)

	ds := a.discDockFor(room)
	countDecided := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(decidedCalls)
	}

	// 1. 打开 Lightbox：←/→ 必须驱动图片翻页，1–4 / Enter 绝不能触发权限审批
	if err := tt.Click("lb1.png"); err != nil {
		t.Fatalf("open queue lightbox: %v", err)
	}
	settle(tt)
	if !ds.lightbox.open || ds.lightbox.index != 0 {
		t.Fatalf("expected lightbox open at 0, got open=%v idx=%d", ds.lightbox.open, ds.lightbox.index)
	}
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if ds.lightbox.index != 1 {
		t.Fatalf("KeyRight in lightbox was hijacked, index=%d want 1", ds.lightbox.index)
	}
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if ds.lightbox.index != 0 {
		t.Fatalf("KeyLeft in lightbox was hijacked, index=%d want 0", ds.lightbox.index)
	}
	for _, k := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4} {
		tt.Key(0, k)
		tt.Frame()
	}
	// 直接验证 Lightbox 打开态下 Enter / 方向键 / 1–4 均被 handleDiscPermKey 拒绝对话审批
	for _, k := range []ui.Key{ui.KeyEnter, ui.KeyLeft, ui.KeyRight, ui.KeyUp, ui.KeyDown, ui.Key1} {
		if a.handleDiscPermKey(room, a.disc.d, ds, k, 0) {
			t.Fatalf("handleDiscPermKey unexpectedly consumed key %v while lightbox open", k)
		}
	}
	// 若焦点仍在 Lightbox 内按 Enter，也不得误批权限
	tt.Key(0, ui.KeyEnter)
	settle(tt)
	if countDecided() != 0 {
		t.Fatalf("keys inside lightbox triggered permission decide: %+v", decidedCalls)
	}
	ds.closeLightbox()
	if a.selected != discTabKey(room) {
		a.openDiscTab(room)
	}
	settle(tt)

	// 2. 打开上下文构成浮卡：1–4 / Enter 不得误批权限
	if err := tt.Click("60K"); err != nil {
		t.Fatalf("open context popover: %v", err)
	}
	settle(tt)
	if !ds.ctxOpen {
		t.Fatal("expected context popover open")
	}
	for _, k := range []ui.Key{ui.Key1, ui.KeyEnter, ui.KeyDown} {
		tt.Key(0, k)
		tt.Frame()
	}
	settle(tt)
	if countDecided() != 0 {
		t.Fatalf("keys while context popover open triggered permission decide: %+v", decidedCalls)
	}
	ds.closeContextPop()
	settle(tt)

	// 3. 打开终端速览浮层：1–4 / Enter 不得误批权限
	a.openDiscTermPeek(room, "w1", "t_bot_1", ds)
	settle(tt)
	for _, k := range []ui.Key{ui.Key1, ui.KeyEnter} {
		tt.Key(0, k)
		tt.Frame()
	}
	settle(tt)
	if countDecided() != 0 {
		t.Fatalf("keys while termPeek open triggered permission decide: %+v", decidedCalls)
	}
	a.closeDiscTermPeek(ds)
	settle(tt)

	// 4. 焦点位于面板内可聚焦的子按钮（产生首个步骤后 execCard 交棒露出「打开终端」ui.Button，非 col 自身且非 disc-input）时，
	// 冒泡到 col.OnKey 的 1–4 / 方向键绝不得触发快捷审批（验证 permFocusAllowed 焦点白名单）。
	a.disc.d.progress = map[string]discProgress{
		"x_run": {Tool: "Bash"},
	}
	a.markDiscDirty()
	settle(tt)
	if err := tt.Focus(L().DiscOpenTerminal()); err == nil {
		tt.Frame()
		if !tt.Focused(L().DiscOpenTerminal()) {
			t.Fatal("DiscOpenTerminal button did not actually receive focus")
		}
		for _, k := range []ui.Key{ui.Key1, ui.Key2, ui.KeyDown} {
			tt.Key(0, k)
			tt.Frame()
		}
		settle(tt)
		if countDecided() != 0 {
			t.Fatalf("keys while focused on non-composer button triggered permission decide: %+v", decidedCalls)
		}
	} else {
		t.Fatalf("could not focus non-composer button to verify permFocusAllowed: %v", err)
	}

	// 5. 回到空 disc-input 且无浮层遮挡时，按 1 正常批准
	ds.inputEl.Focus()
	tt.Frame()
	tt.Key(0, ui.Key1)
	waitCall(t, tt, f, "discussion.permission.decide")
	if countDecided() != 1 {
		t.Fatalf("expected 1 valid permission decide from empty focused input, got %d", countDecided())
	}
}

// TestDiscussionSplitPaneUnfocusedRecallAndInactiveComposer 回归覆盖 P1-3 与 Nit-1：
// 1. 分屏非焦点且 b.drafts 为 nil/无键的房间点 ✎ 召回，不丢失正文/quote/syncToLark/recalledAtts 并自动切焦置尾；
// 2. discComposerInactive 响应式刷新草稿清空与仅附件摘要；
// 3. 并发召回触发附件上限（Nit-1）时保留 ds.composerErr 告警不被末尾清空抹掉。
func TestDiscussionSplitPaneUnfocusedRecallAndInactiveComposer(t *testing.T) {
	var recallResp store.DiscQueuedMessage
	var recallMu sync.Mutex
	var onRecall func()

	a, tt, f, roomA, _ := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.queue.recall": func(_ context.Context, raw json.RawMessage) (any, error) {
			recallMu.Lock()
			item := recallResp
			hook := onRecall
			recallMu.Unlock()
			if hook != nil {
				hook()
			}
			return map[string]any{
				"discussion":    item.Discussion,
				"recalledToken": "tok_split_99",
				"item":          item,
				"queuedDrafts":  []any{},
			}, nil
		},
	})

	roomB := "room_other_focus"
	infoB := discSummary{Key: roomB, Title: "另一会话", Status: "active", BotID: "b_dev", CreatedAt: time.Now()}
	dB := &discDetail{
		key:  roomB,
		info: infoB,
		members: []discMember{{
			ID: "mb_b", Discussion: roomB, Name: "搭档 B", Agent: "claude", BotID: "b_dev",
		}},
		execs: map[string]discExec{},
		md:    map[string][]mdBlock{},
	}
	a.disc.list = append(a.disc.list, infoB)
	a.disc.details[roomB] = dB
	a.disc.d.queuedDrafts = []store.DiscQueuedMessage{{
		ID:         "dq_unfocused",
		Discussion: roomA,
		Body:       "分屏召回正文",
		Quote:      "m1",
		SyncToLark: true,
		State:      store.DiscQueueStateQueued,
		Attachments: []store.Attachment{
			{ID: "a_split_1", Name: "doc.txt", Path: "doc.txt", Type: "text/plain", Size: 12},
		},
	}}
	recallMu.Lock()
	recallResp = a.disc.d.queuedDrafts[0]
	recallMu.Unlock()

	// 将焦点切到 roomB 并先完成一次帧切换（卸载 roomA 的活跃输入卡），再清空 drafts 模拟分屏首次召回
	a.openDiscTab(roomB)
	settle(tt)
	a.disc.drafts = nil

	dsA := a.discDockFor(roomA)
	a.recallDiscQueueItem(roomA, dsA, "dq_unfocused")
	waitCall(t, tt, f, "discussion.queue.recall")
	until(t, tt, "unfocused room recall focused & restored draft", func() bool {
		a.runPending()
		tt.Frame()
		return a.disc.sel == roomA && a.disc.text == "分屏召回正文" && len(a.disc.recalledAtts) == 1 &&
			dsA.inputEl != nil && dsA.inputEl.Valid() && dsA.inputEl.Focused()
	})
	tt.Frame()
	if a.disc.quote != "m1" || !a.disc.syncToLark || a.disc.recalledAtts[0].Token != "tok_split_99" || a.disc.recalledAtts[0].AttachmentID != "a_split_1" {
		t.Fatalf("unfocused recall lost metadata: quote=%q sync=%v recalled=%+v", a.disc.quote, a.disc.syncToLark, a.disc.recalledAtts)
	}
	// 光标应置于召回正文末尾
	tt.Type("!")
	tt.Frame()
	if a.disc.text != "分屏召回正文!" {
		t.Fatalf("recalled unfocused room cursor not at end: got %q", a.disc.text)
	}

	// Nit-1：召回 RPC 期间并发超限（已有 10 张本地附件，服务端返回新附件）必须保留超限错误提示不被抹掉
	a.disc.text = ""
	a.disc.recalledAtts = nil
	a.disc.atts = make([]string, discMaxDraftAttachments-1)
	for i := range a.disc.atts {
		a.disc.atts[i] = filepath.Join(t.TempDir(), "f.txt")
	}
	a.disc.d.queuedDrafts = []store.DiscQueuedMessage{{
		ID:         "dq_overflow",
		Discussion: roomA,
		Body:       "超限测试",
		State:      store.DiscQueueStateQueued,
		Attachments: []store.Attachment{
			{ID: "a_ok", Name: "ok.txt", Path: "ok.txt", Type: "text/plain", Size: 8},
		},
	}}
	recallMu.Lock()
	recallResp = store.DiscQueuedMessage{
		ID:         "dq_overflow",
		Discussion: roomA,
		Body:       "超限测试",
		State:      store.DiscQueueStateQueued,
		Attachments: []store.Attachment{
			{ID: "a_ok", Name: "ok.txt", Path: "ok.txt", Type: "text/plain", Size: 8},
			{ID: "a_over", Name: "over.txt", Path: "over.txt", Type: "text/plain", Size: 8},
		},
	}
	recallMu.Unlock()
	a.recallDiscQueueItem(roomA, dsA, "dq_overflow")
	until(t, tt, "overflow recall preserved composerErr", func() bool {
		a.runPending()
		tt.Frame()
		return !dsA.isQueueBusy("dq_overflow") && a.disc.text == "超限测试"
	})
	wantErr := appL().DiscTooManyAttachments(discMaxDraftAttachments)
	if dsA.composerErr != wantErr {
		t.Fatalf("Nit-1 regression: composerErr = %q, want %q", dsA.composerErr, wantErr)
	}

	// P1-3 后半：验证 discComposerInactive 响应式刷新草稿清空与仅附件数量摘要
	a2 := previewApp(t)
	dInactive := &discDetail{
		key:  "room_inactive",
		info: discSummary{Key: "room_inactive", Status: "active", BotID: "b_dev"},
		members: []discMember{{
			ID: "mb_1", Discussion: "room_inactive", Name: "研发搭档", Agent: "claude", BotID: "b_dev",
		}},
		execs: map[string]discExec{},
		md:    map[string][]mdBlock{},
	}
	a2.disc.sel = "room_active_other"
	a2.disc.details = map[string]*discDetail{"room_inactive": dInactive}
	a2.disc.drafts = map[string]discDraft{
		"room_inactive": {discDraftContent: discDraftContent{text: "旧非焦点草稿"}},
	}
	tt2 := newTester(func() { a2.discComposerInactive(dInactive) }, 900, 300)
	settle(tt2)
	if !tt2.HasText("旧非焦点草稿") {
		t.Fatalf("inactive composer missing initial draft; texts=%v", tt2.Texts())
	}
	// 后台更新为仅含 2 个附件（无正文）-> 必须响应式显示附件数量摘要
	a2.disc.editDraft("room_inactive", func(dr *discDraft) {
		dr.text = ""
		dr.recalledAtts = []discRecalledAttachment{
			{Token: "t1", AttachmentID: "a1", Name: "1.png"},
			{Token: "t1", AttachmentID: "a2", Name: "2.png"},
		}
	})
	a2.discDockFor("room_inactive").bumpComp()
	tt2.Frame()
	if tt2.HasText("旧非焦点草稿") || !tt2.HasText(L().ChatQueueAttachmentsCount(2)) {
		t.Fatalf("inactive composer did not reactively show attachment summary; texts=%v", tt2.Texts())
	}
	// 清空后回到 placeholder
	a2.disc.editDraft("room_inactive", func(dr *discDraft) {
		dr.recalledAtts = nil
	})
	a2.discDockFor("room_inactive").bumpComp()
	tt2.Frame()
	if !tt2.HasText(L().DiscPlaceholderTo("研发搭档")) {
		t.Fatalf("inactive composer did not clear back to placeholder; texts=%v", tt2.Texts())
	}
}

// TestDiscussionQueueTrayDraftsOnlyAndNoExecDuplication 回归覆盖 P2-4 与 Nit-2：
//  1. Nit-2：isFirstPendingForMember 与 discSortedPendingExecs 优先按 QueueOrder 判定队首（供正文与检查器回合页签使用）；
//  2. 底部「排队消息」托盘仅展示未落库的 d.queuedDrafts，绝不混入已落库的 ExecQueued（也不受 queuePaused 影响）；
//  3. Lightbox queuePos 仅按 d.queuedDrafts 顺序编号；
//  4. sendNow 推进后若新消息仍处于 ExecQueued 等待前序收敛，仅出现在正文消息流与检查器排队区而不滞留托盘首行，
//     剩余暂停草稿仍保留在托盘；当 d.queuedDrafts 清空后即使存在 ExecQueued 托盘也完全隐藏。
func TestDiscussionQueueTrayDraftsOnlyAndNoExecDuplication(t *testing.T) {
	base := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	a, tt, _, room, _ := setupPhase3BotFixture(t, nil)
	d := a.disc.d
	d.msgs = []discMessage{
		{ID: "m1", Seq: 1, Kind: "user", Body: "运行中任务", Target: "mb_dev", TargetName: "研发搭档", Execution: "x_run", CreatedAt: base},
		{ID: "m_mid", Seq: 2, Kind: "user", AuthorID: "lark:ou_peer", AuthorName: "同事", Body: "飞书消息B", Target: "mb_dev", Execution: "x_mid", CreatedAt: base.Add(15 * time.Second)},
		{ID: "m_top", Seq: 3, Kind: "user", AuthorID: "lark:ou_peer", AuthorName: "同事", Body: "飞书置顶A", Target: "mb_dev", Execution: "x_top", CreatedAt: base.Add(30 * time.Second)},
	}
	d.execs = map[string]discExec{
		"x_run": {ID: "x_run", Member: "mb_dev", Message: "m1", State: "running", Worker: "t_bot_1", CreatedAt: base},
		"x_mid": {ID: "x_mid", Member: "mb_dev", Message: "m_mid", State: "queued", CreatedAt: base.Add(15 * time.Second)},
		"x_top": {ID: "x_top", Member: "mb_dev", Message: "m_top", State: "queued", CreatedAt: base.Add(30 * time.Second), QueueOrder: base.Add(10 * time.Second).UnixMilli()},
	}
	d.queuedDrafts = []store.DiscQueuedMessage{
		{ID: "dq_first", Discussion: room, Body: "待推首条草稿", State: store.DiscQueueStateQueued, CreatedAt: base.Add(5 * time.Second),
			Attachments: []store.Attachment{{ID: "a_1", Name: "e.png", Path: "e.png", Type: "image/png"}}},
		{ID: "dq_second", Discussion: room, Body: "剩余暂停草稿", State: store.DiscQueueStateQueued, CreatedAt: base.Add(25 * time.Second),
			Attachments: []store.Attachment{{ID: "a_2", Name: "l.png", Path: "l.png", Type: "image/png"}}},
	}
	d.queuePaused = true
	d.queuePauseReason = store.DiscQueuePauseUserStop

	// 1. Nit-2：x_top 的 QueueOrder (10s) 早于 x_mid 的 CreatedAt (15s)，应为成员首条待执行
	if !d.isFirstPendingForMember("mb_dev", "x_top") || d.isFirstPendingForMember("mb_dev", "x_mid") {
		t.Fatalf("Nit-2 regression: isFirstPendingForMember did not prioritize QueueOrder")
	}
	_, _, sortedQueued := discSortedPendingExecs(d)
	if len(sortedQueued) != 2 || sortedQueued[0].ID != "x_top" || sortedQueued[1].ID != "x_mid" {
		t.Fatalf("discSortedPendingExecs order = %+v, want [x_top, x_mid]", sortedQueued)
	}

	// 2. Lightbox queuePos 仅按 d.queuedDrafts 顺序编号（不受 ExecQueued 与 queuePaused 偏移）
	ds := a.discDockFor(room)
	ds.lightbox.source = discLightboxQueue
	ds.lightbox.itemID = "dq_first"
	if _, pos := a.resolveDiscLightboxImages(room, d, ds); pos != 1 {
		t.Fatalf("lightbox queuePos for dq_first = %d, want 1", pos)
	}
	ds.lightbox.itemID = "dq_second"
	if _, pos := a.resolveDiscLightboxImages(room, d, ds); pos != 2 {
		t.Fatalf("lightbox queuePos for dq_second = %d, want 2", pos)
	}
	ds.closeLightbox()

	// 3. 独立排队托盘仅渲染 2 条本地草稿，绝不混入外部 ExecQueued（飞书置顶A / 飞书消息B）
	trayTT := newTester(func() { a.discQueueTray(ui.Current(), room, ds) }, 900, 480)
	settle(trayTT)
	m := L()
	if !trayTT.HasText("待推首条草稿") || !trayTT.HasText("剩余暂停草稿") {
		t.Fatalf("tray missing local queued drafts; texts=%v", trayTT.Texts())
	}
	if trayTT.HasText("飞书置顶A") || trayTT.HasText("飞书消息B") {
		t.Fatalf("tray must not duplicate ExecQueued items; texts=%v", trayTT.Texts())
	}
	if snCount := countText(trayTT, m.ChatQueueSendNow()); snCount != 2 {
		t.Fatalf("expected 2 sendNow buttons in tray, got %d", snCount)
	}

	// 4. 模拟点击 sendNow 推进 dq_first：它离开 d.queuedDrafts 并落库进入正文区处于 ExecQueued 等待前序收敛，
	// 剩余暂停草稿 dq_second 留在已暂停托盘中。
	d.queuedDrafts = d.queuedDrafts[1:]
	d.msgs = append(d.msgs, discMessage{
		ID: "m_promoted", Seq: 4, Kind: "user", Body: "待推首条草稿",
		Target: "mb_dev", TargetName: "研发搭档", Execution: "x_promoted", CreatedAt: base.Add(35 * time.Second),
	})
	d.execs["x_promoted"] = discExec{
		ID: "x_promoted", Member: "mb_dev", Message: "m_promoted", State: "queued",
		CreatedAt: base.Add(35 * time.Second), QueueOrder: base.Add(1 * time.Second).UnixMilli(),
	}
	a.disc.panel = true
	a.setDiscInspectorTab(room, "turns")
	a.markDiscDirty()
	settle(trayTT)
	settle(tt)

	// 托盘内彻底移除「待推首条草稿」，仅保留「剩余暂停草稿」与暂停标题
	if trayTT.HasText("待推首条草稿") {
		t.Fatalf("sendNow-promoted ExecQueued must leave queue tray; tray texts=%v", trayTT.Texts())
	}
	if !trayTT.HasText("剩余暂停草稿") || !trayTT.HasText(m.ChatQueueSubtitlePaused()) {
		t.Fatalf("remaining paused draft missing from queue tray; tray texts=%v", trayTT.Texts())
	}
	// 全窗口视图中：「待推首条草稿」仅在正文区保留排队态与「中止前序并执行 / 取消」，检查器「回合」页签排队区完好
	if !tt.HasText("待推首条草稿") || !tt.HasText(m.DiscExecQueued()) || !tt.HasText(m.DiscInterruptPrev()) {
		t.Fatalf("promoted ExecQueued missing in message feed; texts=%v", tt.Texts())
	}
	if !tt.HasText(m.DiscTaskBarQueued(3)) {
		t.Fatalf("inspector turns tab missing queued section (3 queued); texts=%v", tt.Texts())
	}
	// 关闭右侧检查器后再校验正文 + 托盘整体：「待推首条草稿」全局仅出现一次（绝不在托盘重复）
	a.disc.panel = false
	a.markDiscDirty()
	settle(tt)
	if n := countText(tt, "待推首条草稿"); n != 1 {
		t.Fatalf("sendNow-promoted message appeared %d times across feed+tray, want 1; texts=%v", n, tt.Texts())
	}
	if !tt.HasText("剩余暂停草稿") {
		t.Fatalf("remaining paused draft missing in full room view; texts=%v", tt.Texts())
	}

	// 5. 清空全部本地草稿后（即使仍有 ExecQueued 且 queuePaused 为真），底部排队托盘必须完全隐藏
	d.queuedDrafts = nil
	a.markDiscDirty()
	settle(trayTT)
	settle(tt)
	if trayTT.HasText(m.ChatQueueTitle()) || tt.HasText(m.ChatQueueTitle()) {
		t.Fatalf("queue tray must stay hidden when queuedDrafts is empty; tray=%v room=%v", trayTT.Texts(), tt.Texts())
	}
	if !tt.HasText("待推首条草稿") || !tt.HasText(m.DiscExecQueued()) {
		t.Fatalf("ExecQueued in message feed disappeared after hiding empty tray; texts=%v", tt.Texts())
	}
}

// TestDiscussionEnvBarMenuHoldAndHashDeps 回归覆盖 P1-5：
// 1. discEnvBarHash 感知 lark.revision、飞书策略变更、工作区/项目元数据与活跃 exec 字段变更；
// 2. 环境配置下拉菜单打开期间（discHold 激活），后台轮询更新 mem.Worker / modelCatalogRev / lark.revision 绝不销毁重建并关闭打开中的菜单；
// 3. 关闭菜单后，新的策略裁剪立即刷新生效。
func TestDiscussionEnvBarMenuHoldAndHashDeps(t *testing.T) {
	a, tt, _, _, _ := setupPhase3BotFixture(t, nil)
	d := a.disc.d
	d.info.Lark = true
	d.info.LarkBotID = "lb_env"
	d.info.LarkChatType = "group"
	d.info.LarkChatID = "oc_grp_env"
	a.lark.bots = []lark.BotConfig{{
		ID:            "lb_env",
		Name:          "EnvBot",
		GroupDefaults: &lark.GroupDefaultsConfig{MaxPermission: lark.PermAsk},
	}}
	mem := &d.members[0]
	role := &a.roles.list[0]

	h0 := a.discEnvBarHash(d, mem, role)
	a.lark.revision++
	hRev := a.discEnvBarHash(d, mem, role)
	if hRev == h0 {
		t.Fatal("discEnvBarHash did not change when a.lark.revision incremented")
	}
	a.workspaces[0].Branch = "feat/new-branch"
	hWS := a.discEnvBarHash(d, mem, role)
	if hWS == hRev {
		t.Fatal("discEnvBarHash did not change when workspace branch changed")
	}
	a.projects[0].Name = "RenamedProject"
	hProj := a.discEnvBarHash(d, mem, role)
	if hProj == hWS {
		t.Fatal("discEnvBarHash did not change when project name changed")
	}
	xRun := d.execs["x_run"]
	xRun.Model = "claude-opus-4-6"
	d.execs["x_run"] = xRun
	hExec := a.discEnvBarHash(d, mem, role)
	if hExec == hProj {
		t.Fatal("discEnvBarHash did not change when active exec model changed")
	}

	a.markDiscDirty()
	settle(tt)

	// 点击权限下拉菜单打开弹出层
	m := L()
	if err := tt.Click(m.BotsPermAsk()); err != nil {
		t.Fatalf("open env permission menu: %v; texts=%v", err, tt.Texts())
	}
	settle(tt)
	if !tt.HasText(m.BotsPermReadOnly()) {
		t.Fatalf("permission dropdown menu did not open; texts=%v", tt.Texts())
	}

	// 菜单打开期间模拟后台轮询更新 mem.Worker、modelCatalogRev 与 lark.revision -> discHold 必须护住菜单不关闭
	d.members[0].Worker = "t_bot_polled_2"
	d.members[0].TaskID = "k_polled_2"
	a.modelCatalogRev++
	a.lark.revision++
	a.lark.bots[0].GroupDefaults.MaxPermission = lark.PermReadOnly
	a.markDiscDirty()
	tt.Frame()
	if menuItems := tt.Menu(); len(menuItems) == 0 && !tt.HasText(m.BotsPermReadOnly()) {
		t.Fatalf("background poll destroyed open env dropdown menu (discHold missing); menu=%v texts=%v", menuItems, tt.Texts())
	}

	// 按 Esc 关闭菜单后，leftEnvKey 应立即补刷并呈现新的只读上限标签
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if !tt.HasText(m.BotsPermReadOnly()) {
		t.Fatalf("env bar did not refresh to clamped read-only after menu closed; texts=%v", tt.Texts())
	}
}

// TestDiscussionSlashLightboxReactivityAndKeyGating 回归覆盖 P2-1：
// 1. 输入 "/" 弹出斜杠浮层后，直接打开 Lightbox（保持 inputEl 焦点且不 bumpComp）必须响应式收起斜杠浮层；
// 2. 输入 "/" 时按 Shift+Down 不得被斜杠菜单拦截，裸 Down 正常移动高亮项；
// 3. termPeekOpen 打开且输入 "/" 时按 Esc 优先关闭 termPeekOpen 而非吞给斜杠菜单。
func TestDiscussionSlashLightboxReactivityAndKeyGating(t *testing.T) {
	a, tt, _, room, _ := setupPhase3BotFixture(t, nil)
	ds := a.discDockFor(room)
	ds.skillsLoaded = true
	ds.skills = []cheatsheet.Skill{{Name: "alpha", Description: "Alpha skill"}}

	imgFile := filepath.Join(t.TempDir(), "slash_lb.png")
	if err := os.WriteFile(imgFile, makeTinyTestPNG(t, color.RGBA{R: 20, G: 120, B: 220, A: 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	a.attachDiscDraftPaths(room, ds, []string{imgFile})
	settle(tt)

	ds.inputEl.Focus()
	tt.Frame()
	tt.Type("/")
	settle(tt)
	if !tt.HasText(L().ChatSlashTitle()) {
		t.Fatalf("slash popover did not appear for '/'; texts=%v", tt.Texts())
	}

	// 1. Shift+Down 不应劫持斜杠高亮，裸 Down 正常移动至下标 1
	ds.setSlashHot(0)
	tt.Key(ui.Shift, ui.KeyDown)
	tt.Frame()
	if ds.slashHot != 0 {
		t.Fatalf("Shift+Down hijacked slash menu highlight: slashHot=%d want 0", ds.slashHot)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if ds.slashHot != 1 {
		t.Fatalf("plain Down did not advance slash menu highlight: slashHot=%d want 1", ds.slashHot)
	}

	// 2. 保持 inputEl 焦点且不 bumpComp 直接打开 Lightbox -> 必须通过 ds.lightbox.openSig 响应式隐藏斜杠浮层
	a.openDiscDraftLightbox(room, a.disc.d, ds, 0)
	tt.Frame()
	if tt.HasText(L().ChatSlashTitle()) {
		t.Fatalf("slash popover stayed visible above lightbox; texts=%v", tt.Texts())
	}
	ds.closeLightbox()
	settle(tt)

	// 3. termPeekOpen 打开且输入 "/" 时按 Esc 优先关闭 termPeekOpen
	ds.termPeekOpen = true
	ds.termPeekOpenSig.Set(true)
	tt.Frame()
	ds.inputEl.Focus()
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if ds.termPeekOpen {
		t.Fatal("Esc with '/' in input failed to close termPeekOpen before slash interception")
	}
}

// TestDiscussionTermPeekThemeAndLocaleReactivity 回归覆盖 P2-2：
// 终端速览浮层打开期间切换界面语言，标题与按钮文案立即响应式刷新，不残留旧语言。
func TestDiscussionTermPeekThemeAndLocaleReactivity(t *testing.T) {
	a, tt, _, room, _ := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"terminal.read": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"lines": []string{"line-1"}}, nil
		},
	})
	tt.SetLocale("zh-Hans")
	tt.Frame()

	ds := a.discDockFor(room)
	a.openDiscTermPeek(room, "w1", "t_bot_1", ds)
	settle(tt)
	zh := locales.In("zh-Hans")
	en := locales.In("en")
	if !tt.HasText(zh.ChatPeekTerminalTitle()) || !tt.HasText(zh.CardHandleInTerminal()) {
		t.Fatalf("termPeek missing zh texts; texts=%v", tt.Texts())
	}

	// 不变动 termPeekSig，仅切换语言 -> 标题与按钮必须即时切为英文
	tt.SetLocale("en")
	tt.Frame()
	if !tt.HasText(en.ChatPeekTerminalTitle()) || !tt.HasText(en.CardHandleInTerminal()) {
		t.Fatalf("termPeek did not react to locale change; texts=%v", tt.Texts())
	}
}

// TestDiscussionDockStateLifecycleAndThumbPruning 回归覆盖 P2-3：
// 1. applyDiscussions 删除未进入 details 的房间时一并停表并清理 b.dockStates；
// 2. 会话归档时停表并收起瞬态浮层（无 WriteInOwnedScope 违规）；
// 3. selectDiscussion 切走旧房间时收起 ctxOpen / termPeekOpen / lightbox；
// 4. draftThumbs 位图缓存在单删附件与 finishSend 成功后及时裁剪。
func TestDiscussionDockStateLifecycleAndThumbPruning(t *testing.T) {
	a, tt, _, roomA, _ := setupPhase3BotFixture(t, nil)

	// 1. 未进 details 的房间被删除时，applyDiscussions 必须清理 b.dockStates 并触发停表
	ghostStopped := false
	dsGhost := a.discDockFor("ghost_room_no_detail")
	dsGhost.todoAutoHideStop = func() { ghostStopped = true }
	a.applyDiscussions(&discPoll{list: &discList{Items: a.disc.list}})
	if _, exists := a.disc.dockStates["ghost_room_no_detail"]; exists || !ghostStopped {
		t.Fatalf("removed room dockState leaked: exists=%v stopped=%v", exists, ghostStopped)
	}

	// 2. selectDiscussion 切离旧房间时必须收起旧房间的瞬态浮层
	dsA := a.discDockFor(roomA)
	dsA.initLightbox()
	dsA.ctxOpen = true
	dsA.ctxOpenSig.Set(true)
	dsA.termPeekOpen = true
	dsA.termPeekOpenSig.Set(true)
	dsA.lightbox.open = true
	dsA.lightbox.openSig.Set(true)
	roomB := "room_switch_target"
	a.disc.details[roomB] = &discDetail{key: roomB, info: discSummary{Key: roomB, Status: "active"}}
	a.selectDiscussion(roomB)
	if dsA.ctxOpen || dsA.termPeekOpen || dsA.lightbox.open {
		t.Fatalf("selectDiscussion left old room overlays open: ctx=%v peek=%v lb=%v", dsA.ctxOpen, dsA.termPeekOpen, dsA.lightbox.open)
	}

	// 切回 roomA，验证 draftThumbs 在单删与 finishSend 成功后裁剪
	a.selectDiscussion(roomA)
	img1 := filepath.Join(t.TempDir(), "t1.png")
	img2 := filepath.Join(t.TempDir(), "t2.png")
	_ = os.WriteFile(img1, makeTinyTestPNG(t, color.RGBA{R: 10, G: 20, B: 30, A: 255}), 0o600)
	_ = os.WriteFile(img2, makeTinyTestPNG(t, color.RGBA{R: 40, G: 50, B: 60, A: 255}), 0o600)
	a.disc.atts = []string{img1, img2}
	dsA.draftThumbs = map[string]*ui.Bitmap{
		img1: decodeChatAttachmentThumbFile(img1),
		img2: decodeChatAttachmentThumbFile(img2),
	}
	dsA.bumpComp()
	tt.Frame()
	// 移除 img1 -> 渲染后 dsA.draftThumbs 仅保留 img2
	a.disc.atts = []string{img2}
	dsA.bumpComp()
	tt.Frame()
	if _, has1 := dsA.draftThumbs[img1]; has1 {
		t.Fatal("removed attachment thumb was not pruned from draftThumbs")
	}
	if _, has2 := dsA.draftThumbs[img2]; !has2 {
		t.Fatal("remaining attachment thumb unexpectedly pruned")
	}
	// finishSend 成功后清空全部 draftThumbs
	req := a.disc.beginSend("", "", false)
	a.disc.finishSend(roomA, req, true)
	if len(dsA.draftThumbs) != 0 {
		t.Fatalf("finishSend did not prune draftThumbs, remaining=%d", len(dsA.draftThumbs))
	}

	// 3. 房间归档时停表并收起全部瞬态浮层，且不新增任何 WriteInOwnedScope
	archStopped := false
	dsA.todoAutoHideStop = func() { archStopped = true }
	dsA.ctxOpen = true
	dsA.ctxOpenSig.Set(true)
	dsA.termPeekOpen = true
	dsA.termPeekOpenSig.Set(true)
	dsA.lightbox.open = true
	dsA.lightbox.openSig.Set(true)
	owBefore := len(tt.OwnedWrites())
	a.disc.d.info.Status = "archived"
	a.disc.list[0].Status = "archived"
	a.markDiscDirty()
	tt.Frame()
	tt.Frame()
	if !archStopped || dsA.ctxOpen || dsA.termPeekOpen || dsA.lightbox.open {
		t.Fatalf("archived room did not stop timers or close overlays: stopped=%v ctx=%v peek=%v lb=%v",
			archStopped, dsA.ctxOpen, dsA.termPeekOpen, dsA.lightbox.open)
	}
	if ow := tt.OwnedWrites()[owBefore:]; len(ow) > 0 {
		t.Fatalf("archiving room triggered WriteInOwnedScope: %v", ow)
	}
}

// TestDiscussionLightboxOpenInBuiltInTab 回归覆盖 P2-4：
// Lightbox 点击「在标签页打开」（ChatLightboxOpenInTab）应调用内置 openChatFileTab 打开预览 Tab，而非拉起外部应用。
func TestDiscussionLightboxOpenInBuiltInTab(t *testing.T) {
	a, tt, _, room, _ := setupPhase3BotFixture(t, nil)
	ds := a.discDockFor(room)
	imgPath := filepath.Join(t.TempDir(), "builtin-preview.png")
	if err := os.WriteFile(imgPath, makeTinyTestPNG(t, color.RGBA{R: 200, G: 60, B: 60, A: 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	a.attachDiscDraftPaths(room, ds, []string{imgPath})
	settle(tt)

	a.openDiscDraftLightbox(room, a.disc.d, ds, 0)
	settle(tt)
	if !ds.lightbox.open {
		t.Fatal("draft lightbox did not open")
	}
	if err := tt.Click(L().ChatLightboxOpenInTab()); err != nil {
		t.Fatalf("click ChatLightboxOpenInTab: %v; texts=%v", err, tt.Texts())
	}
	settle(tt)
	if ds.lightbox.open {
		t.Fatal("lightbox did not close after OpenInTab")
	}
	if a.selected != previewBoardID || a.preview == nil || a.preview.cur == nil || a.preview.cur.path != filepath.Clean(imgPath) {
		t.Fatalf("OpenInTab did not open built-in preview tab: selected=%q preview=%+v", a.selected, a.preview)
	}
}

// TestDiscussionMultiMemberTodoAndContextPriority 回归覆盖 P2-5：
// 多成员讨论室中，保活暖 worker（members[0]）的已完成旧 Todo 与旧上下文不得遮蔽正在运行成员（members[1]）的活跃 Todo 与上下文。
func TestDiscussionMultiMemberTodoAndContextPriority(t *testing.T) {
	pctA, pctB := 10, 55
	d := &discDetail{
		key:  "room_multi",
		info: discSummary{Key: "room_multi", Status: "active"},
		members: []discMember{
			{ID: "mb_a", Name: "成员A", Agent: "claude"},
			{ID: "mb_b", Name: "成员B", Agent: "codex"},
		},
		execs: map[string]discExec{
			"x_b": {ID: "x_b", Member: "mb_b", State: "running", CreatedAt: time.Now()},
		},
		memberTodos: map[string][]history.TodoItem{
			"mb_a": {{Content: "A 已完成旧任务", Status: "completed"}},
			"mb_b": {{Content: "B 正在推进任务", Status: "in_progress"}},
		},
		memberContext: map[string]rpc.SessionChatContextBrief{
			"mb_a": {Known: true, Used: 20000, Window: 200000, Percent: &pctA, Agent: "claude"},
			"mb_b": {Known: true, Used: 110000, Window: 200000, Percent: &pctB, Agent: "codex"},
		},
	}

	// Tier 1：mb_b 有未完成 Todo 且有活跃执行 -> 优先选 mb_b
	todos := discSelectMemberTodos(d)
	if len(todos) != 1 || todos[0].Content != "B 正在推进任务" {
		t.Fatalf("Tier 1 multi-member todo = %+v, want mb_b active incomplete todo", todos)
	}
	mem, brief := discPrimaryContextMember(d)
	if mem == nil || mem.ID != "mb_b" || brief == nil || brief.Used != 110000 {
		t.Fatalf("multi-member primary context = (%+v, %+v), want mb_b (110000)", mem, brief)
	}

	// Tier 2：mb_b 无活跃执行但仍有未完成 Todo -> 仍优先于 mb_a 已完成旧 Todo
	d.execs = map[string]discExec{}
	todos = discSelectMemberTodos(d)
	if len(todos) != 1 || todos[0].Content != "B 正在推进任务" {
		t.Fatalf("Tier 2 multi-member todo = %+v, want mb_b incomplete todo", todos)
	}
	// 无活跃执行时上下文回退首个 Known 成员 mb_a
	mem, brief = discPrimaryContextMember(d)
	if mem == nil || mem.ID != "mb_a" || brief == nil || brief.Used != 20000 {
		t.Fatalf("fallback multi-member context = (%+v, %+v), want mb_a (20000)", mem, brief)
	}

	// Tier 3：两者均全部完成，但 mb_b 有活跃执行 -> 优先选 mb_b
	d.memberTodos["mb_b"] = []history.TodoItem{{Content: "B 刚完成任务", Status: "completed"}}
	d.execs = map[string]discExec{
		"x_b": {ID: "x_b", Member: "mb_b", State: "running", CreatedAt: time.Now()},
	}
	todos = discSelectMemberTodos(d)
	if len(todos) != 1 || todos[0].Content != "B 刚完成任务" {
		t.Fatalf("Tier 3 multi-member todo = %+v, want mb_b active exec todo", todos)
	}
}
