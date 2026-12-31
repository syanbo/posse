package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/files"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func testPNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

type fakeChatImgDaemon struct {
	mu           sync.Mutex
	imgFn        func(rpc.SessionChatImageParams) (rpc.SessionChatImageResult, error)
	histFn       func(map[string]any) (historyDetail, error)
	resRangeFn   func(rpc.FileResourceRangeParams) (rpc.FileRangeResult, error)
	resVerFn     func(rpc.FileResourceVersionParams) (files.Version, error)
	imgCalls     []rpc.SessionChatImageParams
	resRangeHits int
}

func startFakeChatImgDaemon(t *testing.T, d *fakeChatImgDaemon) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-chatimg-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")

	s := rpc.NewServer()
	s.Handle("session.chat.image", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatImageParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.imgCalls = append(d.imgCalls, p)
		fn := d.imgFn
		d.mu.Unlock()
		if fn == nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "missing handler")
		}
		return fn(p)
	})
	s.Handle("history.show", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		d.mu.Lock()
		fn := d.histFn
		d.mu.Unlock()
		if fn == nil {
			return historyDetail{}, nil
		}
		return fn(p)
	})
	s.Handle("files.resourceRange", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p rpc.FileResourceRangeParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.resRangeHits++
		fn := d.resRangeFn
		d.mu.Unlock()
		if fn == nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "missing resourceRange handler")
		}
		return fn(p)
	})
	s.Handle("files.resourceVersion", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p rpc.FileResourceVersionParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		d.mu.Lock()
		fn := d.resVerFn
		d.mu.Unlock()
		if fn == nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "missing resourceVersion handler")
		}
		return fn(p)
	})
	s.Handle("desktop.call", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var dc rpc.DesktopCall
		if err := rpc.Decode(raw, &dc); err != nil {
			return nil, err
		}
		h, ok := s.Handler(dc.Method)
		if !ok {
			return nil, rpc.Errorf(rpc.CodeUnknown, "unknown method %s", dc.Method)
		}
		return h(ctx, dc.Params)
	})

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})
	go s.Serve(ctx, ln)
	return &client.Client{Socket: sock, Home: dir}
}

// TC-A01 + TC-A06：活跃 B 面本机与远端模式渲染已删 /tmp 的内嵌图（图在文字上方）、多图方格与居中大图浮层（2560 + Esc 释放）。
func TestChatImageRenderOrderGridAndLightbox(t *testing.T) {
	pngA := testPNGBytes(t, 200, 120, color.RGBA{R: 30, G: 140, B: 220, A: 255})
	pngB := testPNGBytes(t, 160, 160, color.RGBA{R: 220, G: 90, B: 40, A: 255})
	srv := &fakeChatImgDaemon{
		imgFn: func(p rpc.SessionChatImageParams) (rpc.SessionChatImageResult, error) {
			switch p.Ref {
			case "hmac-img-a":
				return rpc.SessionChatImageResult{Data: pngA, Mime: "image/png", Width: 1600, Height: 900}, nil
			case "hmac-img-b":
				return rpc.SessionChatImageResult{Data: pngB, Mime: "image/png", Width: 800, Height: 800}, nil
			default:
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "not found")
			}
		},
	}
	cli := startFakeChatImgDaemon(t, srv)

	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote"
		}
		t.Run(name, func(t *testing.T) {
			srv.mu.Lock()
			srv.imgCalls = nil
			srv.mu.Unlock()

			a := previewApp(t)
			cCopy := *cli
			if remote {
				cCopy.Remote = true
				cCopy.Desktop = &rpc.DesktopIdentity{ClientID: "d1", InstanceID: "inst-1", Epoch: 1}
				a.remoteInfo = &rpc.RemoteInfo{
					InstanceID: "inst-1",
					Features:   []string{"session.chat.v1", "session.chat.image.v1"},
				}
			}
			a.c = &cCopy

			ts := time.Now().UnixMilli()
			msgs := []history.ChatMessage{
				{
					ID:        "u-single",
					Role:      "user",
					Timestamp: &ts,
					Blocks: []history.ChatBlock{
						{
							Type:     "image-ref",
							Path:     "/nonexistent/deleted-paste-1.png",
							Embedded: &history.ChatImageEmbed{LineOffset: 0, ImageIndex: 0, LineHash: "h1", Scope: "top"},
							ImageRef: "hmac-img-a",
						},
						{Type: "text", Text: "/tmp/posse-paste-99.png\n[Image #1] 这个mcp 帮我清理一下"},
					},
				},
				{
					ID:        "u-grid",
					Role:      "user",
					Timestamp: &ts,
					Blocks: []history.ChatBlock{
						{Type: "image-ref", Path: "/nonexistent/pic1.png", Embedded: &history.ChatImageEmbed{LineOffset: 10, ImageIndex: 0, LineHash: "h2"}, ImageRef: "hmac-img-a"},
						{Type: "image-ref", Path: "/nonexistent/pic2.png", Embedded: &history.ChatImageEmbed{LineOffset: 10, ImageIndex: 1, LineHash: "h2"}, ImageRef: "hmac-img-b"},
						{Type: "text", Text: "[Image #1] [Image #2]"},
					},
				},
			}
			cv := a.ensureCardView("t1")
			cv.store = newChatStore("t1", func() *client.Client { return &cCopy })
			cv.store.state = chatStoreState{
				Phase:     chatPhaseReady,
				Agent:     "codex",
				SessionID: "sid-img",
				Messages:  msgs,
			}

			tt := newTester(func() {
				a.bindWindowCtx(ui.Current())
				a.runPending()
				rows := a.buildChatStoreRows("t1", cv, currentTheme(ui.Current()), ui.Current().Locale())
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					for _, row := range rows {
						a.renderChatStoreRow("t1", cv, row)
					}
					ui.Dynamic(func() {
						a.sigs.track()
						a.discImageDialog()
					})
				})
			}, 960, 720)

			// 等待缩略图请求完成并渲染出位图。
			until(t, tt, "chat images loaded", func() bool {
				srv.mu.Lock()
				n := len(srv.imgCalls)
				srv.mu.Unlock()
				if n < 2 || cv.chatRefImgs == nil {
					return false
				}
				cv.chatRefImgs.mu.Lock()
				defer cv.chatRefImgs.mu.Unlock()
				loaded := 0
				for _, e := range cv.chatRefImgs.m {
					if e.src != nil {
						loaded++
					}
				}
				return loaded >= 2
			})

			// 验证预览请求参数为 maxPx=1200。
			srv.mu.Lock()
			for _, call := range srv.imgCalls {
				if call.MaxPx != chatImagePreviewMaxPx {
					srv.mu.Unlock()
					t.Fatalf("preview maxPx = %d, want %d", call.MaxPx, chatImagePreviewMaxPx)
				}
			}
			srv.mu.Unlock()

			// 验证展示正文剥离了 /tmp/posse-paste-99.png，保留混排正文，且隐藏纯图消息的 [Image #1] [Image #2]。
			if tt.HasText("posse-paste-99.png") {
				t.Fatal("temp paste path leaked into rendered user bubble")
			}
			if !tt.HasText("[Image #1] 这个mcp 帮我清理一下") {
				t.Fatal("mixed text missing from rendered user bubble")
			}
			if tt.HasText("[Image #1] [Image #2]") {
				t.Fatal("pure-image [Image #1] [Image #2] placeholder should be hidden")
			}
			// 验证多图方格角标 #1、#2 出现。
			if !tt.HasText("#1") || !tt.HasText("#2") {
				t.Fatal("multi-image grid missing #1/#2 badges")
			}
			// 验证用户气泡内图片位于文字上方。
			imgRect, okImg := tt.Find("deleted-paste-1.png")
			txtRect, okTxt := tt.Find("[Image #1] 这个mcp 帮我清理一下")
			if !okImg || !okTxt {
				t.Fatalf("find failed: img=%v txt=%v", okImg, okTxt)
			}
			if imgRect.Y >= txtRect.Y {
				t.Fatalf("user bubble image should be above text: imgY=%.1f txtY=%.1f", imgRect.Y, txtRect.Y)
			}

			// TC-A06：点击单图弹出统一居中大图浮层（请求 maxPx=2560），Esc 关闭并立刻释放位图。
			if err := tt.Click("deleted-paste-1.png"); err != nil {
				t.Fatalf("click image: %v", err)
			}
			until(t, tt, "lightbox loaded", func() bool {
				return a.discView.open && a.discView.bm != nil && a.discView.size == image.Pt(1600, 900)
			})
			srv.mu.Lock()
			sawLightbox := false
			for _, call := range srv.imgCalls {
				if call.Ref == "hmac-img-a" && call.MaxPx == chatImageLightboxMaxPx {
					sawLightbox = true
				}
			}
			srv.mu.Unlock()
			if !sawLightbox {
				t.Fatal("lightbox did not request session.chat.image with maxPx=2560")
			}
			if !tt.HasText("1600 × 900") {
				t.Fatal("lightbox missing original image dimensions 1600 × 900")
			}
			tt.Key(0, ui.KeyEscape)
			settle(tt)
			if a.discView.open || a.discView.bm != nil {
				t.Fatalf("Esc did not close and release lightbox bitmap: open=%v bm=%v", a.discView.open, a.discView.bm != nil)
			}
			cv.closeChatImages()
		})
	}
}

// TC-A02：只读历史视图常规轮询命中 applyReload 同尾短路保留图片缓存；daemon handoff 使旧 request 失效后不短路且无缝继续拉图。
func TestChatImageHistoryReloadAndHandoffRecovery(t *testing.T) {
	pngData := testPNGBytes(t, 80, 60, color.RGBA{R: 50, G: 180, B: 90, A: 255})
	t0 := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	ts := t0.UnixMilli()
	sess := history.Session{Agent: "claude", ID: "hist-handoff-1", Path: "/tmp/hist-handoff-1.jsonl", UpdatedAt: t0}

	srv := &fakeChatImgDaemon{
		histFn: func(p map[string]any) (historyDetail, error) {
			return historyDetail{
				Session:  sess,
				Messages: []history.Message{{Seq: 0, Role: "user", At: t0, Text: "看图"}},
				ChatMessages: []history.ChatMessage{
					{
						ID:        "u1",
						Role:      "user",
						Timestamp: &ts,
						Blocks: []history.ChatBlock{
							{Type: "image-ref", Path: "/tmp/gone.png", Embedded: &history.ChatImageEmbed{LineOffset: 0, LineHash: "h1"}, ImageRef: "persisted-ref-1"},
							{Type: "text", Text: "看图"},
						},
					},
				},
				ChatEnd: 500,
			}, nil
		},
		imgFn: func(p rpc.SessionChatImageParams) (rpc.SessionChatImageResult, error) {
			if p.Ref == "persisted-ref-1" {
				return rpc.SessionChatImageResult{Data: pngData, Mime: "image/png", Width: 80, Height: 60}, nil
			}
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "unknown ref")
		},
	}
	cli := startFakeChatImgDaemon(t, srv)

	a := previewApp(t)
	a.c = cli
	a.selected = historyBoardID

	key := sessionKey(sess)
	a.history.sel = key
	a.fetchSessionDetail(sess, key, false)

	tt := newTester(func() {
		a.bindWindowCtx(ui.Current())
		ui.Dynamic(func() {
			a.sigs.track()
			a.runPending()
			if a.history.detail != nil {
				d := a.history.detail
				cv := d.ensureChatView(a, ui.NewScrollState())
				rows := a.buildHistoryChatRows(d, cv, currentTheme(ui.Current()), ui.Current().Locale(), d.imageReq)
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					for _, row := range rows {
						a.renderChatStoreRow("", cv, row)
					}
				})
			}
		})
	}, 900, 640)

	until(t, tt, "history image loaded", func() bool {
		d := a.history.detail
		if d == nil || d.chatView == nil || d.chatView.chatRefImgs == nil {
			return false
		}
		d.chatView.chatRefImgs.mu.Lock()
		defer d.chatView.chatRefImgs.mu.Unlock()
		for _, e := range d.chatView.chatRefImgs.m {
			if e.src != nil {
				return true
			}
		}
		return false
	})

	// 1. 常规 15s 轮询（request 仍有效）命中 applyReload 同尾短路，不清空已有图片缓存。
	beforeImgs := a.history.detail.chatView.chatRefImgs
	sameCopy := *a.history.detail
	sameCopy.chatView = nil
	sameCopy.imgs = nil
	if !a.history.detail.applyReload(&sameCopy) {
		t.Fatal("normal unchanged reload should still short-circuit via applyReload")
	}
	if a.history.detail.chatView.chatRefImgs != beforeImgs {
		t.Fatal("normal applyReload must preserve existing chatRefImgs cache")
	}

	// 2. 模拟 daemon handoff 使原 historyDetail.request 失效：
	//    applyReload 禁止短路，同时 chatImageRefLoader 改用活跃 a.request() 无缝重连并继续渲染持久化句柄图片。
	a.viewGeneration.Add(1)
	if a.history.detail.applyReload(&sameCopy) {
		t.Fatal("applyReload must not short-circuit when detail.request is stale after daemon handoff")
	}
	a.markDirty()
	until(t, tt, "chatRefImgs seamlessly rebuilt with live request after handoff", func() bool {
		d := a.history.detail
		if d == nil || d.chatView == nil || d.chatView.chatRefImgs == nil || d.chatView.chatRefImgs == beforeImgs {
			return false
		}
		d.chatView.chatRefImgs.mu.Lock()
		defer d.chatView.chatRefImgs.mu.Unlock()
		for _, e := range d.chatView.chatRefImgs.m {
			if e.src != nil {
				return true
			}
		}
		return false
	})
	a.history.detail.closeImages()
}

// TC-A03：本机图文、远端图文（ImagePaths 为空但 ImageCount > 0）与纯图多张的 [Image #N] 乐观对账与展示正文清洗。
func TestChatSendingReconcileImageTagsAndRemote(t *testing.T) {
	ts := time.Now().UnixMilli()

	// 1. 本机图文：[Image #1] 帮我看看 + 1 image-ref 精准核销。
	s1 := newChatStore("t1", nil)
	t.Cleanup(s1.Close)
	idLocal := s1.SendWithAttachments("/tmp/posse-paste-1.png\n帮我看看", "帮我看看", "r1", []string{"/tmp/posse-paste-1.png"})
	s1.mu.Lock()
	matched := s1.reconcileArrivalsLocked(&s1.state, []chatUserArrival{{id: "u-local", text: "[Image #1] 帮我看看", imgCount: 1}})
	s1.mu.Unlock()
	if st1 := s1.State(); matched != 1 || len(st1.Sending) != 0 || st1.ShownAs("u-local") != idLocal {
		t.Fatalf("local image+text reconcile failed: matched=%d sending=%+v shownAs=%q", matched, st1.Sending, st1.ShownAs("u-local"))
	}

	// 2. 远端图文：ImagePaths 为空但 ImageCount==1，同样精准核销。
	s2 := newChatStore("t2", nil)
	t.Cleanup(s2.Close)
	idRemote := s2.SendWithAttachmentsCount("/remote/posse-paste-1.png\n帮我看看", "帮我看看", "r2", nil, 1)
	s2.mu.Lock()
	matched = s2.reconcileArrivalsLocked(&s2.state, []chatUserArrival{{id: "u-remote", text: "[Image #1] 帮我看看", imgCount: 1}})
	s2.mu.Unlock()
	if st2 := s2.State(); matched != 1 || len(st2.Sending) != 0 || st2.ShownAs("u-remote") != idRemote {
		t.Fatalf("remote image+text reconcile failed: matched=%d sending=%+v shownAs=%q", matched, st2.Sending, st2.ShownAs("u-remote"))
	}

	// 3. 纯图多张：Caption 为空，落盘为 [Image #1] [Image #2] + 2 image-ref 精准核销。
	s3 := newChatStore("t3", nil)
	t.Cleanup(s3.Close)
	idPure := s3.SendWithAttachmentsCount("/tmp/posse-paste-1.png /tmp/posse-paste-2.png", "", "r3", []string{"/tmp/posse-paste-1.png", "/tmp/posse-paste-2.png"}, 2)
	s3.mu.Lock()
	matched = s3.reconcileArrivalsLocked(&s3.state, []chatUserArrival{{id: "u-pure", text: "[Image #1] [Image #2]", imgCount: 2}})
	s3.mu.Unlock()
	if st3 := s3.State(); matched != 1 || len(st3.Sending) != 0 || st3.ShownAs("u-pure") != idPure {
		t.Fatalf("pure multi-image reconcile failed: matched=%d sending=%+v shownAs=%q", matched, st3.Sending, st3.ShownAs("u-pure"))
	}

	// 4. 反向断言：不同正文带图消息不得误核销；纯图张数不一致也不得误核销（P1-5）。
	s4 := newChatStore("t4", nil)
	t.Cleanup(s4.Close)
	_ = s4.SendWithAttachmentsCount("/tmp/posse-paste-1.png\n帮我看看", "帮我看看", "r4", nil, 1)
	s4.mu.Lock()
	matched = s4.reconcileArrivalsLocked(&s4.state, []chatUserArrival{{id: "u-other", text: "[Image #1] 另一件事", imgCount: 1}})
	s4.mu.Unlock()
	if matched != 0 || len(s4.State().Sending) != 1 {
		t.Fatalf("unrelated message falsely reconciled: matched=%d sending=%+v", matched, s4.State().Sending)
	}
	s5 := newChatStore("t5", nil)
	t.Cleanup(s5.Close)
	_ = s5.SendWithAttachmentsCount("/tmp/posse-paste-1.png /tmp/posse-paste-2.png", "", "r5", nil, 2)
	s5.mu.Lock()
	matched = s5.reconcileArrivalsLocked(&s5.state, []chatUserArrival{{id: "u-one", text: "[Image #1]", imgCount: 1}})
	s5.mu.Unlock()
	if matched != 0 || len(s5.State().Sending) != 1 {
		t.Fatalf("2-image pure send falsely reconciled by 1-image arrival: matched=%d", matched)
	}

	// 5. chatUserDisplayText 与含转义空格粘贴路径剥离验证（P1-5）。
	if got := chatUserDisplayText("[Image #1] [Image #2]", true); got != "" {
		t.Fatalf("pure image tags should hide, got %q", got)
	}
	if got := chatUserDisplayText("/tmp/posse-paste-1.png /tmp/posse-paste-2.png\n对比这两张图", true); got != "对比这两张图" {
		t.Fatalf("paste paths should be stripped, got %q", got)
	}
	if got := chatUserDisplayText(`/Users/John\ Doe/tmp/posse-paste-1.png '/Users/Jane Doe/posse-paste-2.png'`+"\n看下这张", true); got != "看下这张" {
		t.Fatalf("escaped-space and quoted paste paths should be stripped, got %q", got)
	}
	if got := chatImageCaptionKey(`/Users/John\ Doe/tmp/posse-paste-1.png 帮我看看`); got != "帮我看看" {
		t.Fatalf("chatImageCaptionKey failed on escaped-space paste path: %q", got)
	}
	if got := chatUserDisplayText("[Image #1] 这个mcp 帮我清理一下", true); got != "[Image #1] 这个mcp 帮我清理一下" {
		t.Fatalf("mixed text should be kept, got %q", got)
	}
	_ = ts
}

// TC-A04：旧远端 daemon 未声明 session.chat.image.v1 时不发起不支持的 RPC：
// 纯内嵌图显示升级提示；工作区内磁盘路径回退走 files.resourceRange 正常显示。
func TestChatImageOldRemoteDaemonDowngrade(t *testing.T) {
	pngData := testPNGBytes(t, 64, 48, color.RGBA{R: 40, G: 170, B: 120, A: 255})
	wsRoot := "/remote/ws"
	sum := sha256.Sum256(pngData)
	shotStamp := files.Stamp{Size: int64(len(pngData)), Mode: 0o644, ModTime: time.Unix(1700000000, 0)}
	srv := &fakeChatImgDaemon{
		imgFn: func(p rpc.SessionChatImageParams) (rpc.SessionChatImageResult, error) {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeUnknown, "unknown method")
		},
		resRangeFn: func(p rpc.FileResourceRangeParams) (rpc.FileRangeResult, error) {
			if p.Root == wsRoot && p.Path == "assets/shot.png" {
				return rpc.FileRangeResult{Data: pngData, Stamp: shotStamp, EOF: true}, nil
			}
			return rpc.FileRangeResult{}, rpc.Errorf(rpc.CodeNotFound, "not found")
		},
		resVerFn: func(p rpc.FileResourceVersionParams) (files.Version, error) {
			if p.Root == wsRoot && p.Path == "assets/shot.png" {
				return files.Version{
					Path:  filepath.Join(wsRoot, "assets/shot.png"),
					Stamp: shotStamp,
					Hash:  hex.EncodeToString(sum[:]),
				}, nil
			}
			return files.Version{}, rpc.Errorf(rpc.CodeNotFound, "not found")
		},
	}
	cli := startFakeChatImgDaemon(t, srv)
	cli.Remote = true
	cli.Desktop = &rpc.DesktopIdentity{ClientID: "d1", InstanceID: "inst-old", Epoch: 1}

	a := previewApp(t)
	a.c = cli
	a.workspaces[0].Path = wsRoot
	a.workspaces[0].Terminals = []terminalInfo{{ID: "t-old", WorkspaceID: a.workspaces[0].ID, Agent: "claude", Running: true}}
	a.indexWorkspaces()
	a.remoteInfo = &rpc.RemoteInfo{
		InstanceID: "inst-old",
		Features:   []string{"session.chat.v1"}, // 刻意不含 session.chat.image.v1
	}

	ts := time.Now().UnixMilli()
	cv := a.ensureCardView("t-old")
	cv.store = newChatStore("t-old", func() *client.Client { return cli })
	cv.store.state = chatStoreState{
		Phase:     chatPhaseReady,
		Agent:     "claude",
		SessionID: "sid-old",
		Messages: []history.ChatMessage{
			{
				ID:        "u1",
				Role:      "user",
				Timestamp: &ts,
				Blocks: []history.ChatBlock{
					{Type: "image-ref", Embedded: &history.ChatImageEmbed{LineOffset: 0, LineHash: "h1"}, ImageRef: "hmac-old"},
					{Type: "text", Text: "看图"},
				},
			},
			{
				ID:        "u2",
				Role:      "user",
				Timestamp: &ts,
				Blocks: []history.ChatBlock{
					{Type: "image-ref", Path: wsRoot + "/assets/shot.png", ImageRef: "hmac-old-disk"},
					{Type: "text", Text: "看工作区磁盘图"},
				},
			},
		},
	}

	wantHint := locales.In("zh-Hans").ChatImageRemoteUpgrade()
	tt := newTester(func() {
		a.runPending()
		rows := a.buildChatStoreRows("t-old", cv, currentTheme(ui.Current()), ui.Current().Locale())
		ui.Column().Children(func() {
			for _, row := range rows {
				a.renderChatStoreRow("t-old", cv, row)
			}
		})
	}, 900, 600)

	until(t, tt, "upgrade hint shown and workspace disk fallback loaded", func() bool {
		if !tt.HasText(wantHint) || cv.chatRefImgs == nil {
			return false
		}
		cv.chatRefImgs.mu.Lock()
		defer cv.chatRefImgs.mu.Unlock()
		for k, e := range cv.chatRefImgs.m {
			if decodeChatImageItem(k).Fallback == wsRoot+"/assets/shot.png" && e.src != nil {
				return true
			}
		}
		return false
	})
	srv.mu.Lock()
	calls := len(srv.imgCalls)
	resHits := srv.resRangeHits
	srv.mu.Unlock()
	if calls != 0 {
		t.Fatalf("old remote daemon should not receive session.chat.image RPC, got %d calls", calls)
	}
	if resHits == 0 {
		t.Fatal("old remote daemon workspace-inside disk image did not fall back to files.resourceRange")
	}
	cv.closeChatImages()
}

// TC-A05：mdimage.go PM-006 像素/单边拦截、LRU 逐出保留 w/h 尺寸、关闭释放与虚拟列表视口外零请求。
func TestMDImagesPM006GuardsLRUEvictionAndLazyLoad(t *testing.T) {
	// 1. PM-006 像素与单边上限前置拦截。
	for _, tc := range [][2]int{{7072, 7071}, {50001, 1}, {1, 50001}} {
		_, _, _, err := decodeMDImageLimit(pngClaiming(tc[0], tc[1]), "bomb.png", chatMDMaxPixels)
		if big, ok := err.(imageTooLarge); !ok || big.w != tc[0] || big.h != tc[1] {
			t.Fatalf("%dx%d: err = %v, want imageTooLarge", tc[0], tc[1], err)
		}
	}

	// 2. LRU 逐出保留 w, h 尺寸，重入可重新载入，close() 彻底清空。
	pngBytes := testPNGBytes(t, 40, 30, color.RGBA{R: 100, G: 120, B: 140, A: 255})
	l := newMDImages("", "")
	l.maxPixels = chatMDMaxPixels
	l.maxBitmaps = 3
	l.readLocal = func(src string) ([]byte, string, error) {
		return pngBytes, "image/png", nil
	}
	ttLRU := newTester(func() {
		for i := 0; i < 5; i++ {
			_ = l.get("ref:k-" + strconv.Itoa(i))
		}
	}, 400, 300)
	until(t, ttLRU, "all 5 entries completed once", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.m) < 5 {
			return false
		}
		for _, e := range l.m {
			if !e.done {
				return false
			}
		}
		return true
	})

	l.mu.Lock()
	active := l.activeBitmaps
	evictedWithDims := 0
	for _, e := range l.m {
		if e.evicted {
			if e.src != nil {
				l.mu.Unlock()
				t.Fatal("evicted entry must clear src bitmap")
			}
			if e.w != 40 || e.h != 30 {
				l.mu.Unlock()
				t.Fatalf("evicted entry lost dimensions: w=%v h=%v, want 40x30", e.w, e.h)
			}
			evictedWithDims++
		}
	}
	l.mu.Unlock()
	if active > 3 || evictedWithDims < 2 {
		t.Fatalf("LRU eviction unexpected: active=%d evictedWithDims=%d", active, evictedWithDims)
	}

	l.close()
	l.mu.Lock()
	afterActive, afterBytes := l.activeBitmaps, l.pixelBytes
	leftBitmaps := 0
	for _, e := range l.m {
		if e.src != nil {
			leftBitmaps++
		}
	}
	l.mu.Unlock()
	if leftBitmaps != 0 || afterActive != 0 || afterBytes != 0 {
		t.Fatalf("close() did not release bitmaps: left=%d active=%d bytes=%d", leftBitmaps, afterActive, afterBytes)
	}

	// 3. 虚拟列表视口外带图消息零请求：120 条消息停在底部，仅底部可见图触发 RPC，顶部第 0 条不触发。
	srv := &fakeChatImgDaemon{
		imgFn: func(p rpc.SessionChatImageParams) (rpc.SessionChatImageResult, error) {
			return rpc.SessionChatImageResult{Data: pngBytes, Mime: "image/png", Width: 40, Height: 30}, nil
		},
	}
	cli := startFakeChatImgDaemon(t, srv)
	a := previewApp(t)
	a.c = cli
	ts := time.Now().UnixMilli()
	msgs := make([]history.ChatMessage, 0, 120)
	for i := 0; i < 120; i++ {
		blocks := []history.ChatBlock{{Type: "text", Text: "message #" + strconv.Itoa(i)}}
		if i == 0 {
			blocks = append([]history.ChatBlock{{
				Type:     "image-ref",
				Embedded: &history.ChatImageEmbed{LineOffset: 0, LineHash: "top"},
				ImageRef: "offscreen-top-ref",
			}}, blocks...)
		}
		if i == 119 {
			blocks = append([]history.ChatBlock{{
				Type:     "image-ref",
				Embedded: &history.ChatImageEmbed{LineOffset: 119, LineHash: "bot"},
				ImageRef: "visible-bottom-ref",
			}}, blocks...)
		}
		msgs = append(msgs, history.ChatMessage{ID: "m-" + strconv.Itoa(i), Role: "user", Timestamp: &ts, Blocks: blocks})
	}
	cv := a.ensureCardView("t-lazy")
	cv.store = newChatStore("t-lazy", func() *client.Client { return cli })
	cv.store.state = chatStoreState{Phase: chatPhaseReady, Agent: "claude", SessionID: "sid-lazy", Messages: msgs}

	ttLazy := newTester(func() {
		a.bindWindowCtx(ui.Current())
		a.runPending()
		rowsFn := func() []cardTranscriptRow {
			return a.buildChatStoreRows("t-lazy", cv, currentTheme(ui.Current()), ui.Current().Locale())
		}
		list := ui.List(rowsFn, func(it cardTranscriptRow) cardTranscriptKey {
			return cardTranscriptKey{id: it.id, kind: it.kind}
		}, func(it cardTranscriptRow, _ ui.ListRow) {
			a.renderChatStoreRow("t-lazy", cv, it)
		}).EstimatedRowHeight(cardChatEstimatedRowH).Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
		)
		list.FollowEnd()
	}, 800, 500)

	until(t, ttLazy, "bottom visible image loaded", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		for _, c := range srv.imgCalls {
			if c.Ref == "visible-bottom-ref" {
				return true
			}
		}
		return false
	})
	settle(ttLazy)
	srv.mu.Lock()
	for _, c := range srv.imgCalls {
		if c.Ref == "offscreen-top-ref" {
			srv.mu.Unlock()
			t.Fatal("off-screen top image should not be requested while scrolled at bottom")
		}
	}
	srv.mu.Unlock()
	cv.closeChatImages()
}

// TC-V04：极窄分栏与极端纵横比（3000×400、400×3000）不撑破气泡边界。
func TestChatImageExtremeAspectRatiosAndNarrowPane(t *testing.T) {
	for _, tc := range []struct {
		name         string
		origW, origH float32
		maxW, maxH   float32
	}{
		{"ultra_wide", 3000, 400, 360, 260},
		{"ultra_tall", 400, 3000, 360, 260},
		{"narrow_pane_wide", 3000, 400, 180, 260},
		{"narrow_pane_tall", 400, 3000, 180, 260},
		{"tiny_icon", 32, 32, 360, 260},
		{"unknown_skeleton", 0, 0, 180, 260},
	} {
		w, h := chatSingleBoxSize(tc.origW, tc.origH, tc.maxW, tc.maxH)
		if w <= 0 || h <= 0 || w > tc.maxW+0.5 || h > tc.maxH+0.5 {
			t.Fatalf("%s: chatSingleBoxSize(%v,%v,%v,%v) = (%v,%v), exceeds bounds",
				tc.name, tc.origW, tc.origH, tc.maxW, tc.maxH, w, h)
		}
	}
	// P2-5：360px 与 362px 边界连续无 2 倍跳变。
	w360, _ := chatSingleBoxSize(360, 200, 360, 260)
	w362, _ := chatSingleBoxSize(362, 200, 360, 260)
	if w362-w360 < -2 || w362-w360 > 2 {
		t.Fatalf("boundary cliff between 360 and 362: w360=%v w362=%v", w360, w362)
	}
}

// P0-1 + P0-2 + P1-2 回归：
// 1. 活跃 B 面助手回复 + 用户贴图混排，pauseCardView 切走再切回（助手先渲染）不得串用 loader 导致断图；
// 2. ui.DynamicOn 内 4 张在屏挂载图片超过 maxBitmaps=2 且混有 SVG 时绝不触发逐出-重载死循环，滑出视口后才逐出；
// 3. 切离历史页/释放历史/关闭历史标签时立刻关闭大图浮层并清空位图。
func TestChatImageReviewRegressionsLoaderIsolationPinLRUAndLightboxLifecycle(t *testing.T) {
	// --- 1. P0-1：活跃 B 面 pauseCardView 后助手先渲染、用户图仍走独立 chatRefImgs 成功加载 ---
	pngData := testPNGBytes(t, 48, 32, color.RGBA{R: 15, G: 160, B: 230, A: 255})
	srv := &fakeChatImgDaemon{
		imgFn: func(p rpc.SessionChatImageParams) (rpc.SessionChatImageResult, error) {
			if p.Ref == "hmac-after-pause" {
				return rpc.SessionChatImageResult{Data: pngData, Mime: "image/png", Width: 48, Height: 32}, nil
			}
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "missing")
		},
	}
	cli := startFakeChatImgDaemon(t, srv)
	a := previewApp(t)
	a.c = cli
	a.workspaces[0].Path = t.TempDir()
	a.workspaces[0].Terminals = []terminalInfo{{ID: "t-p01", WorkspaceID: a.workspaces[0].ID, Agent: "codex", Running: true}}
	a.indexWorkspaces()

	ts := time.Now().UnixMilli()
	cv := a.ensureCardView("t-p01")
	cv.store = newChatStore("t-p01", func() *client.Client { return cli })
	cv.store.state = chatStoreState{
		Phase:     chatPhaseReady,
		Agent:     "codex",
		SessionID: "sid-p01",
		Messages: []history.ChatMessage{
			{
				ID:        "u1",
				Role:      "user",
				Timestamp: &ts,
				Blocks: []history.ChatBlock{
					{Type: "image-ref", Path: "/nonexistent/p01.png", Embedded: &history.ChatImageEmbed{LineOffset: 0, LineHash: "h1"}, ImageRef: "hmac-after-pause"},
					{Type: "text", Text: "检查贴图"},
				},
			},
			{
				ID:        "a1",
				Role:      "assistant",
				Timestamp: &ts,
				Blocks:    []history.ChatBlock{{Type: "text", Text: "好的，已看到贴图。"}},
			},
		},
	}

	// 首次渲染：建立 chatRefImgs（chatRefImgSupports == true）。
	_ = a.chatImageRefLoader("t-p01", cv)
	if cv.chatRefImgs == nil || !cv.chatRefImgSupports {
		t.Fatal("initial chatRefImgs not created")
	}
	// 切走标签 pauseCardView 清理后，模拟切回时助手行先调用 chatImagesFor，用户行再调用 chatImageRefLoader。
	a.pauseCardView("t-p01")
	if cv.chatRefImgs != nil || cv.chatRefImgSupports {
		t.Fatal("pauseCardView did not reset chatRefImgs and chatRefImgSupports")
	}
	mdLoader := a.chatImagesFor("t-p01", cv)
	refLoader := a.chatImageRefLoader("t-p01", cv)
	if mdLoader == nil || refLoader == nil || mdLoader == refLoader {
		t.Fatalf("chatImagesFor and chatImageRefLoader must use isolated loaders: md=%p ref=%p", mdLoader, refLoader)
	}
	ttP01 := newTester(func() {
		a.bindWindowCtx(ui.Current())
		rows := a.buildChatStoreRows("t-p01", cv, currentTheme(ui.Current()), ui.Current().Locale())
		ui.Column().Children(func() {
			// 刻意先渲染助手再渲染用户贴图，复现切回列表停底的调用顺序。
			for i := len(rows) - 1; i >= 0; i-- {
				a.renderChatStoreRow("t-p01", cv, rows[i])
			}
		})
	}, 900, 600)
	until(t, ttP01, "user image loads after pauseCardView + assistant-first render", func() bool {
		cv.chatRefImgs.mu.Lock()
		defer cv.chatRefImgs.mu.Unlock()
		for _, e := range cv.chatRefImgs.m {
			if e.src != nil {
				return true
			}
		}
		return false
	})
	cv.closeChatImages()

	// --- 2. P0-2：ui.DynamicOn 内 4 张在屏挂载位图（maxBitmaps=2）+ SVG 绝不死循环，unpin 后正常逐出 ---
	var loadCalls atomic.Int32
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><rect width="16" height="16" fill="#000"/></svg>`)
	l := newMDImages("", "")
	l.maxPixels = chatMDMaxPixels
	l.maxBitmaps = 2
	l.readLocal = func(src string) ([]byte, string, error) {
		loadCalls.Add(1)
		if src == "ref:svg-badge" {
			return svgBytes, "badge.svg", nil
		}
		return pngData, "image/png", nil
	}
	showAll := ui.NewSignal(true)
	ttPin := newTester(func() {
		ui.Column().Children(func() {
			ui.Dynamic(func() {
				n := 4
				if !showAll.Get() {
					n = 1
				}
				keys := []string{"ref:p0", "ref:p1", "ref:p2", "ref:p3", "ref:svg-badge"}
				for i := 0; i < n; i++ {
					k := keys[i]
					l.pin(k)
					ui.OnCleanup(func() { l.unpin(k) })
					ui.DynamicOn(func() ui.ImageSource { return l.get(k).src }, func(ui.ImageSource) {})
				}
				l.pin("ref:svg-badge")
				ui.OnCleanup(func() { l.unpin("ref:svg-badge") })
				ui.DynamicOn(func() ui.ImageSource { return l.get("ref:svg-badge").src }, func(ui.ImageSource) {})
			})
		})
	}, 600, 400)

	until(t, ttPin, "all 4 bitmaps and 1 svg loaded once", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, k := range []string{"ref:p0", "ref:p1", "ref:p2", "ref:p3", "ref:svg-badge"} {
			if e := l.m[k]; e == nil || e.src == nil {
				return false
			}
		}
		return true
	})
	// 再跑多帧，确认在屏 pin 杜绝了逐出-重载死循环，SVG 未计入 activeBitmaps。
	for range 8 {
		ttPin.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if got := loadCalls.Load(); got != 5 {
		t.Fatalf("pinned images triggered reload loop: loadCalls=%d, want 5", got)
	}
	l.mu.Lock()
	if l.activeBitmaps != 4 {
		l.mu.Unlock()
		t.Fatalf("activeBitmaps = %d, want 4 (SVG must not count toward bitmap budget)", l.activeBitmaps)
	}
	l.mu.Unlock()

	// 滑出视口（仅留 1 张在屏）：3 张离屏位图中的超出部分立即被 LRU 逐出，且保留 w/h 尺寸。
	showAll.Set(false)
	settle(ttPin)
	l.mu.Lock()
	if l.activeBitmaps > 2 {
		l.mu.Unlock()
		t.Fatalf("unpinned off-screen bitmaps were not evicted: activeBitmaps=%d, want <= 2", l.activeBitmaps)
	}
	evictedKeptDims := false
	for _, k := range []string{"ref:p1", "ref:p2", "ref:p3"} {
		if e := l.m[k]; e != nil && e.evicted && e.src == nil && e.w == 48 && e.h == 32 {
			evictedKeptDims = true
		}
	}
	l.mu.Unlock()
	if !evictedKeptDims {
		t.Fatal("evicted off-screen entry did not retain w/h dimensions")
	}
	l.close()

	// --- 3. P1-2：切离历史页、释放历史页与关闭工作区历史标签均立即关闭统一大图浮层 ---
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	a.history.visible = true
	a.discView = discViewer{open: true, bm: bm}
	a.setHistoryVisible(false)
	if a.discView.open || a.discView.bm != nil {
		t.Fatal("setHistoryVisible(false) did not close lightbox")
	}

	a.discView = discViewer{open: true, bm: bm}
	a.releaseHistory()
	if a.discView.open || a.discView.bm != nil {
		t.Fatal("releaseHistory() did not close lightbox")
	}

	a.discView = discViewer{open: true, bm: bm}
	hdoc := &fileDoc{fileDocument: &fileDocument{}, hist: &historyDoc{
		detail: &historyDetail{request: a.request()},
	}}
	closeHistoryDoc(hdoc)
	if a.discView.open || a.discView.bm != nil {
		t.Fatal("closeHistoryDoc() did not close lightbox")
	}
}
