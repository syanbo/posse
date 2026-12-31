package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

type fakeChatQueueServer struct {
	mu      sync.Mutex
	queue   rpc.SessionChatQueueState
	seq     int
	sentMsg []string
	sentNow []string
	resumed int
	stopped int
}

func writeTestPNG(t *testing.T, dir, name string, c color.RGBA) string {
	t.Helper()
	p := filepath.Join(dir, name)
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	return p
}

func startFakeChatQueueServer(t *testing.T) (string, *fakeChatQueueServer) {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "posse-cq-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "cq.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
	})
	fs := &fakeChatQueueServer{}
	srv := rpc.NewServer()
	srv.Handle("session.chat.page", func(_ context.Context, raw json.RawMessage) (any, error) {
		return rpc.SessionChatPageResult{
			Terminal:  "t1",
			Agent:     "claude",
			SessionID: "sid-q-ui",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "正在执行构建任务"}}},
				{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "收到，正在处理中"}}},
			},
			EndOffset: 100,
		}, nil
	})
	srv.HandleStream("session.chat.subscribe", func(sctx context.Context, _ json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
		initBytes, _ := json.Marshal(rpc.SessionChatSubscribeInit{Subscribed: true, Terminal: "t1", Agent: "claude", SessionID: "sid-q-ui"})
		_, _ = conn.Write(append(initBytes, '\n'))
		tick, _ := json.Marshal(rpc.SessionChatFrame{Type: rpc.ChatFrameTick, SessionID: "sid-q-ui", EndOffset: 100})
		_, _ = conn.Write(append(tick, '\n'))
		<-sctx.Done()
		return nil
	})
	srv.Handle("session.chat.send", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatSendParams
		_ = json.Unmarshal(raw, &p)
		fs.mu.Lock()
		if p.Text == "" && !p.Enter && len(p.Keys) > 0 {
			fs.stopped++
			if len(fs.queue.Items) > 0 {
				fs.queue.Paused = true
				fs.queue.PauseReason = "stopped"
			}
		} else if p.Text != "" && p.Enter {
			fs.sentMsg = append(fs.sentMsg, p.Text)
		}
		fs.mu.Unlock()
		return rpc.SessionChatSendResult{Terminal: p.Terminal, Sent: true, SessionID: "sid-q-ui"}, nil
	})
	srv.Handle("session.chat.queue.enqueue", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatQueueEnqueueParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		fs.seq++
		id := fmt.Sprintf("q-%d", fs.seq)
		it := rpc.SessionChatQueueItem{
			ID:          id,
			Text:        p.Text,
			Caption:     p.Caption,
			RawText:     p.RawText,
			Cites:       slices.Clone(p.Cites),
			Attachments: slices.Clone(p.Attachments),
			CreatedAtMs: time.Now().UnixMilli(),
		}
		fs.queue.Items = append(fs.queue.Items, it)
		return rpc.SessionChatQueueResult{Terminal: p.Terminal, ItemID: id, Queue: cloneChatQueueState(fs.queue)}, nil
	})
	srv.Handle("session.chat.queue.remove", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatQueueRemoveParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		idx := slices.IndexFunc(fs.queue.Items, func(it rpc.SessionChatQueueItem) bool { return it.ID == p.ItemID })
		if idx < 0 {
			return nil, rpc.Errorf(rpc.CodeNotFound, "not found")
		}
		var removed *rpc.SessionChatQueueItem
		if p.AttachmentIndex == nil {
			cp := fs.queue.Items[idx]
			removed = &cp
			fs.queue.Items = slices.Delete(fs.queue.Items, idx, idx+1)
		} else {
			ai := *p.AttachmentIndex
			it := &fs.queue.Items[idx]
			it.Attachments = slices.Delete(it.Attachments, ai, ai+1)
			if strings.TrimSpace(it.RawText) == "" && len(it.Attachments) == 0 {
				cp := *it
				removed = &cp
				fs.queue.Items = slices.Delete(fs.queue.Items, idx, idx+1)
			}
		}
		if len(fs.queue.Items) == 0 {
			fs.queue.Paused = false
			fs.queue.PauseReason = ""
		}
		return rpc.SessionChatQueueResult{Terminal: p.Terminal, ItemID: p.ItemID, Removed: removed, Queue: cloneChatQueueState(fs.queue)}, nil
	})
	srv.Handle("session.chat.queue.sendNow", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatQueueSendNowParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		idx := slices.IndexFunc(fs.queue.Items, func(it rpc.SessionChatQueueItem) bool { return it.ID == p.ItemID })
		if idx < 0 {
			return nil, rpc.Errorf(rpc.CodeNotFound, "not found")
		}
		fs.sentNow = append(fs.sentNow, fs.queue.Items[idx].RawText)
		fs.queue.Items = slices.Delete(fs.queue.Items, idx, idx+1)
		if len(fs.queue.Items) == 0 {
			fs.queue.Paused = false
			fs.queue.PauseReason = ""
		}
		return rpc.SessionChatQueueResult{Terminal: p.Terminal, ItemID: p.ItemID, Queue: cloneChatQueueState(fs.queue)}, nil
	})
	srv.Handle("session.chat.queue.resume", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatQueueResumeParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		fs.mu.Lock()
		defer fs.mu.Unlock()
		fs.resumed++
		fs.queue.Paused = false
		fs.queue.PauseReason = ""
		return rpc.SessionChatQueueResult{Terminal: p.Terminal, Queue: cloneChatQueueState(fs.queue)}, nil
	})
	go srv.Serve(ctx, ln)
	return sock, fs
}

func TestChatQueueTrayActionsAndLightbox(t *testing.T) {
	sock, fs := startFakeChatQueueServer(t)
	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID:          "t1",
		WorkspaceID: w.ID,
		Agent:       "claude",
		Title:       "Claude",
		Running:     true,
		AgentState:  &agentState{Status: agent.StatusWorking, SessionID: "sid-q-ui"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 820)
	tt.SetDark(true)
	settle(tt)

	a.setCardMode("t1", true)
	shotDir := os.Getenv("POSSE_QUEUE_SHOT_DIR")
	snap := func(name string) {
		if shotDir != "" {
			saveCardPNG(t, tt, filepath.Join(shotDir, name))
		}
	}

	waitCard(t, a, tt, "chat loaded with inline processing and stop button", func() bool {
		_, stopOK := tt.Find(m.ChatComposerStop())
		_, enqOK := tt.Find(m.ChatComposerEnqueue())
		return tt.HasText(m.ChatStatusProcessing()) && stopOK && !enqOK
	})
	snap("01_dark_working_inline_stop.png")

	cv := a.cardViews["t1"]
	imgDir := t.TempDir()
	img1 := writeTestPNG(t, imgDir, "shot1.png", color.RGBA{R: 220, G: 80, B: 80, A: 255})
	img2 := writeTestPNG(t, imgDir, "shot2.png", color.RGBA{R: 80, G: 180, B: 90, A: 255})
	img3 := writeTestPNG(t, imgDir, "shot3.png", color.RGBA{R: 70, G: 120, B: 220, A: 255})
	img4 := writeTestPNG(t, imgDir, "shot4.png", color.RGBA{R: 220, G: 180, B: 60, A: 255})

	// 1. 运行态输入文本 + 4 张图 -> 右下角同时出现停止与入队按钮，点击入队进入排队托盘
	cv.comp.text = "检查这四张截图的布局"
	cv.comp.textSig.Set("检查这四张截图的布局")
	cv.comp.atts = []chatAttachment{
		{ID: "a1", Path: img1, Name: "shot1.png", IsImage: true, OnTarget: true},
		{ID: "a2", Path: img2, Name: "shot2.png", IsImage: true, OnTarget: true},
		{ID: "a3", Path: img3, Name: "shot3.png", IsImage: true, OnTarget: true},
		{ID: "a4", Path: img4, Name: "shot4.png", IsImage: true, OnTarget: true},
	}
	cv.bumpComp()
	waitCard(t, a, tt, "stop and enqueue side-by-side", func() bool {
		_, stopOK := tt.Find(m.ChatComposerStop())
		_, enqOK := tt.Find(m.ChatComposerEnqueue())
		return stopOK && enqOK
	})
	if err := tt.Click(m.ChatComposerEnqueue()); err != nil {
		t.Fatalf("click enqueue 1: %v", err)
	}
	waitCard(t, a, tt, "queued item 1 with +1 badge visible", func() bool {
		return tt.HasText(m.ChatQueueTitle()) && tt.HasText("检查这四张截图的布局") && tt.HasText("+1")
	})

	// 再入队第 2 条纯文本消息
	cv.comp.text = "顺便跑一下 go test"
	cv.comp.textSig.Set("顺便跑一下 go test")
	cv.bumpComp()
	a.submitChatComposer("t1", cv)
	waitCard(t, a, tt, "queued item 2 visible", func() bool {
		return tt.HasText("顺便跑一下 go test") && tt.HasText("2")
	})
	// 等待缩略图解码完成并在输入框保留草稿以展示停止+入队双钮
	cv.comp.text = "第三条待发草稿"
	cv.comp.textSig.Set("第三条待发草稿")
	cv.bumpComp()
	waitCard(t, a, tt, "queue thumbnails decoded", func() bool {
		return len(cv.queueThumbs) >= 3 && cv.queueThumbs[img1] != nil
	})
	settle(tt)
	snap("02_dark_queue_tray_thumbs.png")
	cv.comp.text = ""
	cv.comp.textSig.Set("")
	cv.bumpComp()
	settle(tt)

	// 2. 折叠与展开排队托盘
	if err := tt.Click(m.ChatQueueToggleCollapse()); err != nil {
		t.Fatalf("collapse queue tray: %v", err)
	}
	settle(tt)
	if tt.HasText("检查这四张截图的布局") {
		t.Fatal("queue rows should hide when collapsed")
	}
	if err := tt.Click(m.ChatQueueToggleCollapse()); err != nil {
		t.Fatalf("expand queue tray: %v", err)
	}
	settle(tt)
	if !tt.HasText("检查这四张截图的布局") {
		t.Fatal("queue rows should reappear when expanded")
	}

	// 3. 点击排队行里的 +1 徽章打开共享 Lightbox（落到第 4 张），翻页并从该条移出此图
	if err := tt.Click("+1"); err != nil {
		t.Fatalf("click +1 badge: %v", err)
	}
	waitCard(t, a, tt, "lightbox opened at 4 / 4 with 4th strip thumb decoded", func() bool {
		return tt.HasText("4 / 4") && tt.HasText("shot4.png") && tt.HasText(m.ChatLightboxQueueSource(1)) &&
			cv.lightbox.fullBitmap != nil && cv.queueThumbs[img4] != nil
	})
	settle(tt)
	snap("03_dark_lightbox.png")
	if err := tt.Click(m.ChatLightboxPrev()); err != nil {
		t.Fatalf("click lightbox prev: %v", err)
	}
	waitCard(t, a, tt, "lightbox moved to 3 / 4", func() bool {
		return tt.HasText("3 / 4") && tt.HasText("shot3.png")
	})
	if err := tt.Click(m.ChatLightboxRemoveImage()); err != nil {
		t.Fatalf("click lightbox remove image: %v", err)
	}
	waitCard(t, a, tt, "lightbox updated to 3 images and +1 gone", func() bool {
		return tt.HasText("3 / 3") && !tt.HasText("+1")
	})
	if err := tt.Click(m.CommonClose()); err != nil {
		t.Fatalf("close lightbox: %v", err)
	}
	settle(tt)
	if cv.lightbox.open {
		t.Fatal("lightbox should close after clicking close button")
	}

	// 4. 点停止按钮后，若服务端推送暂停态则展示「继续发送」，点击恢复
	if err := tt.Click(m.ChatComposerStop()); err != nil {
		t.Fatalf("click stop button: %v", err)
	}
	waitCard(t, a, tt, "stop rpc sent", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return fs.stopped == 1
	})
	fs.mu.Lock()
	pausedSnap := cloneChatQueueState(fs.queue)
	fs.mu.Unlock()
	cv.store.ApplyQueue(pausedSnap)
	waitCard(t, a, tt, "paused queue shows resume button", func() bool {
		return tt.HasText(m.ChatQueueResume()) && tt.HasText(m.ChatQueueSubtitlePaused())
	})
	settle(tt)
	snap("04_dark_paused_queue.png")
	tt.SetDark(false)
	settle(tt)
	snap("05_light_paused_queue.png")
	tt.SetDark(true)
	settle(tt)
	if err := tt.Click(m.ChatQueueResume()); err != nil {
		t.Fatalf("click resume queue: %v", err)
	}
	waitCard(t, a, tt, "queue resumed", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return fs.resumed == 1 && !tt.HasText(m.ChatQueueResume())
	})

	// 5. 召回第 1 条到输入框编辑（同时保留输入框里已有草稿，并还原图片进附件托盘）
	cv.comp.text = "已有草稿"
	cv.comp.textSig.Set("已有草稿")
	cv.bumpComp()
	settle(tt)
	if err := tt.Click(m.ChatQueueEditRecall()); err != nil {
		t.Fatalf("click edit recall: %v", err)
	}
	waitCard(t, a, tt, "recalled item merged with draft and attachments restored", func() bool {
		return strings.Contains(cv.comp.text, "检查这四张截图的布局") &&
			strings.Contains(cv.comp.text, "已有草稿") &&
			len(cv.comp.atts) == 3
	})

	// 点击输入框附件图打开共享 Lightbox（输入区待发模式），再点击移出此图
	if err := tt.Click(m.ChatLightboxTitle()); err != nil {
		t.Fatalf("click draft attachment thumbnail: %v", err)
	}
	waitCard(t, a, tt, "draft lightbox opened", func() bool {
		return tt.HasText(m.ChatLightboxDraftSource()) && tt.HasText("1 / 3")
	})
	if err := tt.Click(m.ChatLightboxRemoveImage()); err != nil {
		t.Fatalf("remove draft image from lightbox: %v", err)
	}
	waitCard(t, a, tt, "draft attachment removed to 2", func() bool {
		return len(cv.comp.atts) == 2 && tt.HasText("1 / 2")
	})
	if err := tt.Click(m.CommonClose()); err != nil {
		t.Fatalf("close draft lightbox: %v", err)
	}
	settle(tt)

	// 6. 立即发送剩余的「顺便跑一下 go test」
	if err := tt.Click(m.ChatQueueSendNow()); err != nil {
		t.Fatalf("click send now: %v", err)
	}
	waitCard(t, a, tt, "send now executed and tray hidden", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.sentNow) == 1 && fs.sentNow[0] == "顺便跑一下 go test" && !tt.HasText(m.ChatQueueTitle())
	})

	// 7. 零 Untracked 信号读取
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_chat_queue.go") ||
			strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_composer.go") ||
			strings.Contains(loc, "session_chat_overlays.go") {
			t.Fatalf("unexpected untracked signal read: %s", loc)
		}
	}
}

func TestChatQueueReviewRegressions(t *testing.T) {
	sock, fs := startFakeChatQueueServer(t)
	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID:          "t1",
		WorkspaceID: w.ID,
		Agent:       "claude",
		Title:       "Claude",
		Running:     true,
		AgentState:  &agentState{Status: agent.StatusWorking, SessionID: "sid-q-ui"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 820)
	settle(tt)
	a.setCardMode("t1", true)
	waitCard(t, a, tt, "chat loaded", func() bool {
		return tt.HasText(m.ChatStatusProcessing())
	})
	cv := a.cardViews["t1"]

	// 1. P0-1: 服务端返回带 OwnedLocal=true 的非临时用户文件，召回编辑后再从输入框或 Lightbox 移出绝不能删除用户文件
	userDir := t.TempDir()
	precious := writeTestPNG(t, userDir, "precious.png", color.RGBA{R: 200, G: 60, B: 60, A: 255})
	extra1 := writeTestPNG(t, userDir, "extra1.png", color.RGBA{R: 60, G: 200, B: 60, A: 255})
	fs.mu.Lock()
	fs.seq++
	fs.queue.Items = []rpc.SessionChatQueueItem{{
		ID:      "q-precious",
		RawText: "含用户原图",
		Caption: "含用户原图",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: precious, Name: "precious.png", IsImage: true, OwnedLocal: true, OnTarget: true},
		},
	}}
	snapPrecious := cloneChatQueueState(fs.queue)
	fs.mu.Unlock()
	cv.store.ApplyQueue(snapPrecious)
	waitCard(t, a, tt, "precious item visible", func() bool {
		return tt.HasText("含用户原图")
	})

	// P2-4: 输入框已有 8 张附件时召回含新附件的排队条，必须先拦截报错而不删除服务端条目
	for i := range maxChatAttachments {
		cv.comp.atts = append(cv.comp.atts, chatAttachment{ID: fmt.Sprintf("full-%d", i), Path: fmt.Sprintf("/tmp/full-%d.png", i), IsImage: true})
	}
	cv.bumpComp()
	a.recallChatQueueItem("t1", cv, "q-precious")
	settle(tt)
	if !strings.Contains(cv.comp.err, "8") {
		t.Fatalf("expected max attachment error, got %q", cv.comp.err)
	}
	fs.mu.Lock()
	stillThere := len(fs.queue.Items) == 1
	fs.mu.Unlock()
	if !stillThere {
		t.Fatal("over-limit recall must NOT delete server queue item")
	}

	// 清空输入框附件后正常召回，再经 Lightbox 移出：用户原图绝不能被删除
	cv.comp.atts = nil
	cv.comp.err = ""
	cv.bumpComp()
	a.recallChatQueueItem("t1", cv, "q-precious")
	waitCard(t, a, tt, "precious recalled into composer", func() bool {
		return len(cv.comp.atts) == 1 && cv.comp.atts[0].Path == precious
	})
	if cv.comp.atts[0].OwnedLocal {
		t.Fatal("non-temp user file must have OwnedLocal=false after recall")
	}
	a.openChatDraftLightbox("t1", cv, 0)
	waitCard(t, a, tt, "draft lightbox opened for precious", func() bool {
		return cv.lightbox.open && tt.HasText("precious.png")
	})
	if err := tt.Click(m.ChatLightboxRemoveImage()); err != nil {
		t.Fatalf("remove precious from lightbox: %v", err)
	}
	settle(tt)
	if _, err := os.Stat(precious); err != nil {
		t.Fatalf("user file must NEVER be deleted when removed from composer/lightbox: %v", err)
	}

	// 2. P2-5: Lightbox 预览期间外部流帧移除当前图且仍有余图时，自动夹紧下标并加载下一张高清图
	fs.mu.Lock()
	fs.queue.Items = []rpc.SessionChatQueueItem{{
		ID:      "q-ext",
		RawText: "双图外部变更",
		Caption: "双图外部变更",
		Attachments: []rpc.SessionChatQueueAttachment{
			{Path: precious, Name: "precious.png", IsImage: true, OnTarget: true},
			{Path: extra1, Name: "extra1.png", IsImage: true, OnTarget: true},
		},
	}}
	snapExt := cloneChatQueueState(fs.queue)
	fs.mu.Unlock()
	cv.store.ApplyQueue(snapExt)
	settle(tt)
	a.openChatQueueLightbox("t1", cv, "q-ext", 1, 1)
	waitCard(t, a, tt, "lightbox loaded extra1", func() bool {
		return cv.lightbox.fullPath == extra1 && cv.lightbox.fullBitmap != nil
	})
	// 外部把第 2 张删掉，只剩第 1 张 precious
	fs.mu.Lock()
	fs.queue.Items[0].Attachments = fs.queue.Items[0].Attachments[:1]
	snapExt2 := cloneChatQueueState(fs.queue)
	fs.mu.Unlock()
	cv.store.ApplyQueue(snapExt2)
	waitCard(t, a, tt, "lightbox clamped index and reloaded precious", func() bool {
		return cv.lightbox.open && cv.lightbox.index == 0 && cv.lightbox.fullPath == precious && cv.lightbox.fullBitmap != nil
	})
	cv.closeLightbox()

	// 3. P2-4: pauseCardView 释放排队缩略图缓存
	cv.queueThumbs = map[string]*ui.Bitmap{precious: cv.lightbox.fullBitmap}
	a.pauseCardView("t1")
	if len(cv.queueThumbs) != 0 {
		t.Fatal("pauseCardView must clear cv.queueThumbs")
	}

	// 4. P1-5: 远端主机仅有 session.chat.v1 而无 session.chat.queue.v1 时，canUseChatQueue 为 false 且回退直发
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"session.chat.v1"}}
	if a.canUseChatQueue() {
		t.Fatal("canUseChatQueue must be false without session.chat.queue.v1")
	}
	if a.chatShouldQueueSubmit("t1", cv) {
		t.Fatal("chatShouldQueueSubmit must be false on legacy remote host")
	}
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"session.chat.v1", "session.chat.queue.v1"}}
	if !a.canUseChatQueue() {
		t.Fatal("canUseChatQueue must be true when session.chat.queue.v1 is advertised")
	}
}

func TestInsertChatSnippetAndSlashMovesCaretToEnd(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusIdle, &rpc.SessionChatMeta{
		Agent:  "antigravity",
		Status: agent.StatusIdle,
	}, nil)
	w := a.workspace(a.selected)
	a.setCardMode("t1", true)

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
				a.chatComposerDock(c, "t1", cv, true)
			})
		})
	}, 960, 320)
	settle(tt)

	// 1. 写入片段到空输入框后，紧接着打字必须追加到片段末尾，不能落在开头。
	a.insertChatSnippet(w, "t1", cv, 0, "先复述目标")
	settle(tt)
	tt.Type("再动手")
	settle(tt)
	if cv.comp.text != "先复述目标再动手" {
		t.Fatalf("after insertChatSnippet + Type, text = %q, want %q", cv.comp.text, "先复述目标再动手")
	}

	// 2. 已有草稿时再追加片段，光标同样落在整段新文本末尾。
	a.insertChatSnippet(w, "t1", cv, 0, "补充验证")
	settle(tt)
	tt.Type("!")
	settle(tt)
	want2 := "先复述目标再动手\n补充验证!"
	if cv.comp.text != want2 {
		t.Fatalf("after second insertChatSnippet + Type, text = %q, want %q", cv.comp.text, want2)
	}

	// 3. 鼠标点选斜杠补全项回填长命令时，光标必须落在完整命令末尾，不被旧短文本长度截断。
	a.applyChatSlashItem("t1", cv, chatSlashItem{Insert: "/compact ", Name: "/compact"})
	settle(tt)
	tt.Type("focus")
	settle(tt)
	if cv.comp.text != "/compact focus" {
		t.Fatalf("after applyChatSlashItem + Type, text = %q, want %q", cv.comp.text, "/compact focus")
	}
}
