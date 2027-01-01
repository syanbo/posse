package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/plugin"
	"posse/internal/rpc"
	"posse/locales"
)

// TestSVGLightboxEnsureSVGMediaBasisAndFitZoom：
// syncMediaDoc 构造的 SVG fileDoc 无编辑器 Buffer 但 svgParsed=true，
// ensureSVG / mediaBasis / fitZoom / setZoom / pannable 均必须正常工作。
func TestSVGLightboxEnsureSVGMediaBasisAndFitZoom(t *testing.T) {
	raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="800" height="400" viewBox="0 0 800 400"><rect width="800" height="400" fill="#2563eb"/></svg>`)
	svgDoc, err := ui.ParseSVG(raw)
	if err != nil {
		t.Fatalf("ParseSVG: %v", err)
	}
	v := &discViewer{
		open: true,
		path: "/tmp/demo.svg",
		svg:  svgDoc,
		size: image.Pt(800, 400),
		info: imageInfo{w: 800, h: 400, format: "svg", bytes: int64(len(raw)), alpha: true},
	}
	doc := v.syncMediaDoc()
	if doc == nil {
		t.Fatal("syncMediaDoc returned nil for SVG")
	}
	if doc.ed.Buffer != nil || !doc.svgParsed || !doc.svgPreview() {
		t.Fatalf("unexpected svg doc state: buf=%v svgParsed=%v svgPreview=%v", doc.ed.Buffer, doc.svgParsed, doc.svgPreview())
	}
	pic, errMsg, _ := doc.ensureSVG()
	if pic != svgDoc || errMsg != "" {
		t.Fatalf("ensureSVG = (%v, %q), want (%v, \"\")", pic, errMsg, svgDoc)
	}
	w, h, s1 := doc.mediaBasis()
	if w != 800 || h != 400 || s1 != 1 {
		t.Fatalf("mediaBasis = (%v, %v, %v), want (800, 400, 1)", w, h, s1)
	}
	doc.iv.vw, doc.iv.vh, doc.iv.dpr = 432, 232, 2
	if got := doc.fitZoom(); math.Abs(float64(got-0.5)) > 1e-4 {
		t.Fatalf("fitZoom = %v, want 0.5", got)
	}
	if got := doc.curZoom(); math.Abs(float64(got-0.5)) > 1e-4 {
		t.Fatalf("curZoom = %v, want 0.5", got)
	}
	doc.setZoom(2, 216, 116)
	if doc.iv.zoom != 2 || !doc.pannable() {
		t.Fatalf("after setZoom(2): zoom=%v pannable=%v, want 2 and true", doc.iv.zoom, doc.pannable())
	}
}

// TestPluginDeviceChipColdStartDialBackoffAndDaemonReadyRefresh：
// 冷启动阶段常驻进程尚未就绪导致 dial 失败时，不得锁死 lastRefresh 或闪出红点错误；
// 常驻进程就绪后 refreshPluginDevicesOnDaemonReady 立即拉取设备列表。
func TestPluginDeviceChipColdStartDialBackoffAndDaemonReadyRefresh(t *testing.T) {
	a := previewApp(t)
	a.loaded = false
	a.plugins.plugins = []plugin.Installed{{
		State: plugin.EntryState{Enabled: true},
		Manifest: plugin.Manifest{
			ID:          plugin.OfficialAndroid,
			Contributes: plugin.Contributes{DeviceProvider: &plugin.DeviceProviderSpec{}},
		},
	}}
	// 指向不存在的 socket 模拟冷启动 dial 失败
	a.c = &client.Client{Socket: filepath.Join(t.TempDir(), "missing-daemon.sock")}

	a.refreshPluginDevices()
	if !a.pluginDev.refreshing {
		t.Fatal("refreshPluginDevices did not start")
	}
	waitUntil(t, a, func() bool {
		return !a.pluginDev.refreshing
	}, "cold-start dial failure should finish")

	if !a.pluginDev.lastRefresh.IsZero() {
		t.Fatalf("cold-start dial error locked lastRefresh=%v", a.pluginDev.lastRefresh)
	}
	if a.pluginDev.err != "" {
		t.Fatalf("cold-start dial error flashed chip error %q while !loaded && !popOpen", a.pluginDev.err)
	}

	// 常驻进程启动就绪后切换客户端并通知就绪，必须立刻刷新拿到设备列表
	_, live := startFakeDaemon(t, map[string]rpc.Handler{
		"plugin.devices": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{
				"devices": []plugin.DeviceInfo{{
					PluginID:     plugin.OfficialAndroid,
					Platform:     "android",
					ID:           "usb-pixel-9",
					Name:         "Pixel 9",
					State:        "online",
					Connected:    true,
					Controllable: true,
				}},
			}, nil
		},
	})
	a.loaded = true
	a.c = live
	a.refreshPluginDevicesOnDaemonReady()
	waitUntil(t, a, func() bool {
		return !a.pluginDev.refreshing && len(a.pluginDev.devices) == 1 && !a.pluginDev.lastRefresh.IsZero()
	}, "daemon ready should immediately refresh plugin devices")
	if a.pluginDev.err != "" || a.pluginDev.devices[0].Name != "Pixel 9" {
		t.Fatalf("unexpected post-ready pluginDev state: err=%q devices=%+v", a.pluginDev.err, a.pluginDev.devices)
	}

	// 运行中常驻进程临时掉线产生错误后，重连就绪必须自动恢复并清空错误
	a.c = &client.Client{Socket: filepath.Join(t.TempDir(), "disconnected.sock")}
	a.refreshPluginDevices()
	waitUntil(t, a, func() bool {
		return !a.pluginDev.refreshing && a.pluginDev.err != ""
	}, "mid-session dial failure should record transient error")
	a.c = live
	a.refreshPluginDevicesOnDaemonReady()
	waitUntil(t, a, func() bool {
		return !a.pluginDev.refreshing && a.pluginDev.err == "" && len(a.pluginDev.devices) == 1
	}, "daemon reconnect should clear transient error and reload devices")
}

// TestSnippetsMutualExclusionWithOverlays：
// ⌘; 打开常用片段浮层时必须互斥关闭分支弹窗、右侧面板、对话底栏浮层、设备浮层与讨论室上下文浮层；
// 反向打开其他浮层时也必须关闭常用片段浮层。
func TestSnippetsMutualExclusionWithOverlays(t *testing.T) {
	a := previewApp(t)
	a.home = newTestHome(t)
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	a.selected = w.ID
	a.branchPop = &branchPopup{ws: w.ID}
	a.state.RightPanel = panelUsage

	cv := &sessionCardView{termID: "t1"}
	cv.initComposer("")
	cv.setFooterPop(chatPopModel)
	a.cardViews = map[string]*sessionCardView{"t1": cv}

	a.pluginDev.popOpen = true
	ds := a.discDockFor("room-mutex")
	ds.ctxOpen = true
	ds.ctxOpenSig.Set(true)

	a.toggleSnippets()
	if !a.snippetsOwner().open {
		t.Fatal("toggleSnippets did not open snippets")
	}
	if a.branchPop != nil || a.state.RightPanel != "" {
		t.Fatalf("branchPop=%v RightPanel=%q not closed", a.branchPop, a.state.RightPanel)
	}
	if cv.comp.openPop != chatPopNone || cv.comp.popSig.Peek() != chatPopNone {
		t.Fatalf("session card footer pop not closed: openPop=%v sig=%v", cv.comp.openPop, cv.comp.popSig.Peek())
	}
	if a.pluginDev.popOpen {
		t.Fatal("pluginDev.popOpen was not closed by toggleSnippets")
	}
	if ds.ctxOpen || ds.ctxOpenSig.Peek() {
		t.Fatalf("discDock ctxOpen was not closed by toggleSnippets: open=%v sig=%v", ds.ctxOpen, ds.ctxOpenSig.Peek())
	}

	// 反向：打开分支弹窗必须关闭常用片段浮层
	a.openBranches(w)
	if a.snippetsOwner().open || a.branchPop == nil {
		t.Fatalf("openBranches must close snippets: snippetsOpen=%v branchPop=%v", a.snippetsOwner().open, a.branchPop)
	}

	// 反向：在聊天底栏点击模型浮层按钮必须关闭常用片段浮层
	meta := &rpc.SessionChatMeta{Agent: "claude", SessionID: "sid-1", Model: "claude-sonnet-4-6", Permission: agent.PermissionAsk}
	a2, cv2, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, nil)
	a2.home = newTestHome(t)
	tt := newTester(renderFooterForTest(a2, cv2), 960, 720)
	settle(tt)
	a2.toggleSnippets()
	tt.Frame()
	if !a2.snippetsOwner().open {
		t.Fatal("failed to open snippets before clicking model chip")
	}
	if err := tt.Click("Sonnet 4.6"); err != nil {
		t.Fatalf("click model chip: %v", err)
	}
	settle(tt)
	if a2.snippetsOwner().open {
		t.Fatal("opening chat model popover must close snippets")
	}
	if cv2.comp.openPop != chatPopModel {
		t.Fatalf("expected chatPopModel open, got %v", cv2.comp.openPop)
	}
}

// TestSplitNonFocusedHistoryTabDoesNotHijackFindShortcut：
// 分屏下非焦点历史会话标签页不得劫持窗口级 ⌘F，焦点在左分屏活跃会话时 ⌘F 必须打开左分屏查找栏；
// 焦点切到右分屏历史标签后，⌘F 才打开历史标签查找栏。
func TestSplitNonFocusedHistoryTabDoesNotHijackFindShortcut(t *testing.T) {
	meta := &rpc.SessionChatMeta{Agent: "claude", SessionID: "sid-left", Model: "claude-sonnet-4-6", Permission: agent.PermissionAsk}
	a, cvLeft, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, nil)
	w := &a.workspaces[0]
	a.cardMode = map[string]bool{"t1": true}

	t0 := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	ts := t0.UnixMilli()
	histSess := history.Session{
		Agent: "codex", ID: "hist-right", Path: filepath.Join(w.Path, "hist-right.jsonl"),
		Title: "右侧历史会话", Cwd: w.Path, UpdatedAt: t0, Messages: 2,
	}
	histDetail := &historyDetail{
		Session: histSess,
		ChatMessages: []history.ChatMessage{
			{ID: "u1", Role: "user", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "检查右侧历史查找关键词"}}},
			{ID: "a1", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "右侧历史回复内容"}}},
		},
	}
	histDoc := newHistoryDoc(historyDocPath(histSess), histSess, -1, "", 0, false)
	histDoc.hist.loading = false
	histDoc.hist.detail = histDetail
	histDoc.hist.messages = ui.NewScrollState()

	a.cols = []colView{
		{id: "col-0", tabs: []string{"t1"}, active: "t1", left: true},
		{id: "col-1", tabs: []string{docKey(histDoc)}, active: docKey(histDoc), right: true},
	}
	a.pane = 0

	// 左侧挂载活跃卡片的窗口级查找绑定，右侧随后挂载历史对话视图（旧逻辑下后者会无条件覆盖 ⌘F 并吞掉）
	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				// 左分屏：按 session_card.go 同等逻辑注册焦点分屏查找快捷键
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
					type leftFindKey struct {
						open      bool
						focusPane bool
						keysVer   int
					}
					ui.DynamicOn(func() leftFindKey {
						a.sigs.track()
						open := cvLeft.findOpenSig != nil && cvLeft.findOpenSig.Get()
						return leftFindKey{open: open, focusPane: a.colOf("t1") == a.pane, keysVer: a.keysVer}
					}, func(k leftFindKey) {
						if !k.focusPane {
							return
						}
						a.bindShortcut("editor.find", func() {
							if !a.focusInOtherPane() {
								a.openChatFind(cvLeft)
							}
						})
					})
				})
				// 右分屏：真实调用 renderHistoryChatTranscript
				rightPane := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill))
				a.renderHistoryChatTranscript(rightPane, histDetail, histDoc.hist.messages, &histDoc.hist.placed, -1, "", 1)
			})
		})
	}, 1200, 720)
	settle(tt)

	// 焦点在左分屏（a.pane=0）按 ⌘F：必须打开左侧 cvLeft 查找，不得被右侧非焦点历史标签劫持
	tt.Key(ui.Cmd, ui.KeyF)
	settle(tt)
	if !cvLeft.findOpen {
		t.Fatal("Cmd+F while focused on left pane was hijacked by non-focused right history tab")
	}
	if histDetail.chatView != nil && histDetail.chatView.findOpen {
		t.Fatal("non-focused right history tab opened find bar when left pane was focused")
	}

	// 切换焦点到右分屏（a.pane=1）后按 ⌘F：必须打开右侧历史标签查找栏
	cvLeft.findOpen = false
	if cvLeft.findOpenSig != nil {
		cvLeft.findOpenSig.Set(false)
	}
	a.pane = 1
	a.markDirty()
	settle(tt)

	tt.Key(ui.Cmd, ui.KeyF)
	settle(tt)
	if histDetail.chatView == nil || !histDetail.chatView.findOpen {
		t.Fatal("Cmd+F did not open history find bar after focus moved to right pane")
	}
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "history_chat.go") || strings.Contains(loc, "session_card.go") {
			t.Fatalf("unexpected untracked reactive read: %s", loc)
		}
	}
}

// TestHistoryChatOnlyContractReloadSubagentsAndCount：
// 验证 chatOnly:true 请求参数、MessageCount/Subagents 解码、applyReload、mapHistorySubagents 与消息总数展示。
func TestHistoryChatOnlyContractReloadSubagentsAndCount(t *testing.T) {
	t0 := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	ts := t0.UnixMilli()
	sess := history.Session{
		Agent:     "codex",
		ID:        "sess-chat-only",
		Path:      "/tmp/sess-chat-only.jsonl",
		Title:     "超大会话 chatOnly 契约",
		UpdatedAt: t0,
		Messages:  0, // 模拟仅由 chatOnly 响应提供 MessageCount
	}

	// 1. historyChatParams 必须同时带 chat=true 与 chatOnly=true
	for _, hitSeq := range []int{-1, 42} {
		p := historyChatParams(sess, hitSeq)
		if p["chat"] != true || p["chatOnly"] != true {
			t.Fatalf("historyChatParams(hitSeq=%d) = %+v, want chat=true & chatOnly=true", hitSeq, p)
		}
	}

	// 2. 通过假常驻进程端到端验证请求载荷与 JSON 解码
	var sawChatOnly atomic.Bool
	_, cli := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(_ context.Context, raw json.RawMessage) (any, error) {
			var req struct {
				Chat     bool `json:"chat"`
				ChatOnly bool `json:"chatOnly"`
			}
			_ = json.Unmarshal(raw, &req)
			if req.Chat && req.ChatOnly {
				sawChatOnly.Store(true)
			}
			return map[string]any{
				"session":      sess,
				"messageCount": 10633,
				"subagents": []history.Message{{
					Seq:       99,
					Role:      "tool",
					Child:     "child-abc12345",
					ChildPath: "/tmp/sub-abc12345.jsonl",
					At:        t0.Add(5 * time.Second),
				}},
				"chatMessages": []history.ChatMessage{
					{ID: "u1", Role: "user", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "启动子代理检查"}}},
					{ID: "a1", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{
						{Type: "tool-call", CallID: "tc1", Name: "Agent", Input: json.RawMessage(`{"prompt":"inspect","agent":"child-abc12345"}`)},
						{Type: "tool-result", CallID: "tc1", Output: "done child-abc12345"},
						{Type: "text", Text: "子代理已完成检查。"},
					}},
				},
				"chatBeforeOffset": int64(2048),
				"chatEndOffset":    int64(8192),
				"chatHasMore":      true,
			}, nil
		},
	})
	a := previewApp(t)
	a.c = cli
	d, err := a.request().showHistory(context.Background(), sess)
	if err != nil {
		t.Fatalf("showHistory: %v", err)
	}
	if !sawChatOnly.Load() {
		t.Fatal("history.show RPC did not include chatOnly: true")
	}
	if d.Messages != nil || d.MessageCount != 10633 || len(d.Subagents) != 1 {
		t.Fatalf("unexpected chatOnly detail: msgs=%v count=%d subagents=%d", d.Messages, d.MessageCount, len(d.Subagents))
	}

	// 3. applyReload：同 MessageCount 原地短路保活状态；MessageCount 增长则判定尾部变化
	d.chatView = &sessionCardView{findOpen: true, opened: map[string]bool{"g1": true}}
	same := d
	same.Terminal = "t_live"
	same.chatView = nil
	if !d.applyReload(&same) {
		t.Fatal("applyReload should short-circuit when MessageCount & ChatEnd & UpdatedAt match")
	}
	if d.Terminal != "t_live" || !d.chatView.findOpen || !d.chatView.opened["g1"] {
		t.Fatalf("applyReload did not preserve state: term=%q findOpen=%v", d.Terminal, d.chatView.findOpen)
	}
	grown := same
	grown.MessageCount = 10634
	if d.applyReload(&grown) {
		t.Fatal("applyReload must return false when MessageCount increased (10633 -> 10634)")
	}

	// 4. mapHistorySubagents：Messages==nil 时优先使用 d.Subagents 准确挂接到对应步骤组
	model := buildChatTranscriptModel(&chatStoreState{
		Agent:    d.Session.Agent,
		Messages: d.ChatMessages,
	}, false)
	mapped, unmatched := mapHistorySubagents(&d, model)
	if len(mapped) != 1 || len(unmatched) != 0 {
		t.Fatalf("mapHistorySubagents(chatOnly) = (mapped=%d, unmatched=%d), want (1, 0)", len(mapped), len(unmatched))
	}
	// 旧常驻进程回退：Subagents 为空时回退扫描 d.Messages
	legacy := d
	legacy.Messages = legacy.Subagents
	legacy.Subagents = nil
	mappedLegacy, unmatchedLegacy := mapHistorySubagents(&legacy, model)
	if len(mappedLegacy) != 1 || len(unmatchedLegacy) != 0 {
		t.Fatalf("mapHistorySubagents(legacy fallback) = (mapped=%d, unmatched=%d), want (1, 0)", len(mappedLegacy), len(unmatchedLegacy))
	}

	// 5. 消息计数展示：MessageCount=10633 且 Session.Messages=0 时展示 10633
	if got := historyDetailMessageCount(&d, d.Session); got != 10633 {
		t.Fatalf("historyDetailMessageCount = %d, want 10633", got)
	}
	m := locales.In("zh-Hans")
	tt := newTester(func() {
		spec := a.buildHistoryDetailSpec("test-chat-only", &d, ui.NewScrollState(), nil, nil, nil)
		a.historyInfoPopover(spec)
	}, 420, 360)
	settle(tt)
	if !tt.HasText(m.HistoryMessageCount(10633)) {
		t.Fatalf("historyInfoPopover missing message count %q: texts=%v", m.HistoryMessageCount(10633), tt.Texts())
	}
}

// TestLocalMediaAndLinkPreviewMemoryLimits：
// 超过 50MB、24MP 或 50000 单边的本地图片/SVG 在读入与解码前被拦截；正常小图单次读盘解码成功。
func TestLocalMediaAndLinkPreviewMemoryLimits(t *testing.T) {
	dir := t.TempDir()
	// 稀疏 51MB 文件不占真实磁盘块，但 os.Stat 报告 51MB
	bigPNG := filepath.Join(dir, "huge51mb.png")
	if f, err := os.Create(bigPNG); err != nil {
		t.Fatal(err)
	} else {
		if err := f.Truncate(mediaMaxFileBytes + 1024); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
	}
	bigSVG := filepath.Join(dir, "huge51mb.svg")
	if f, err := os.Create(bigSVG); err != nil {
		t.Fatal(err)
	} else {
		if err := f.Truncate(mediaMaxFileBytes + 1024); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
	}

	if _, _, err := readBoundedMediaFile(bigSVG, mediaMaxFileBytes); !errors.Is(err, errImageTooLarge) {
		t.Fatalf("51MB SVG: err=%v, want errImageTooLarge", err)
	}
	if _, _, err := decodeDocImage(bigPNG); !errors.Is(err, errImageTooLarge) {
		t.Fatalf("51MB doc image: err=%v, want errImageTooLarge", err)
	}
	if _, _, err := decodeLocalLinkPreviewImage(bigPNG, 340, 340); !errors.Is(err, errImageTooLarge) {
		t.Fatalf("51MB link preview: err=%v, want errImageTooLarge", err)
	}
	if err := checkDiscSource(bigPNG); !errors.Is(err, errImageTooLarge) {
		t.Fatalf("51MB checkDiscSource: err=%v, want errImageTooLarge", err)
	}

	// 26MP (> 24<<20 = 25,165,824) 伪造头 PNG
	png26MP := filepath.Join(dir, "over24mp.png")
	if err := os.WriteFile(png26MP, pngClaiming(5100, 5100), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := decodeLocalLinkPreviewImage(png26MP, 340, 340); err == nil {
		t.Fatal("26MP link preview should be rejected")
	} else if big, ok := err.(imageTooLarge); !ok || big.w != 5100 || big.h != 5100 {
		t.Fatalf("26MP link preview err=%v, want imageTooLarge{5100, 5100}", err)
	}
	if err := checkDiscSource(png26MP); !errors.Is(err, errImageTooLarge) {
		t.Fatalf("26MP checkDiscSource: err=%v, want errImageTooLarge", err)
	}

	// 超宽极扁 50001×1 PNG（总像素未超 24MP，但单边超 50000）
	pngWide := filepath.Join(dir, "wide.png")
	if err := os.WriteFile(pngWide, pngClaiming(50001, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := decodeLocalLinkPreviewImage(pngWide, 340, 340); err == nil {
		t.Fatal("50001x1 link preview should be rejected")
	} else if _, ok := err.(imageTooLarge); !ok {
		t.Fatalf("50001x1 link preview err=%v, want imageTooLarge", err)
	}
	if err := checkDiscSource(pngWide); !errors.Is(err, errImageTooLarge) {
		t.Fatalf("50001x1 checkDiscSource: err=%v, want errImageTooLarge", err)
	}

	// 正常 40×30 PNG：链接预览与本地媒体灯箱均正常单次解码
	var buf bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	img.SetNRGBA(0, 0, color.NRGBA{R: 12, G: 34, B: 56, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	smallPNG := filepath.Join(dir, "ok.png")
	if err := os.WriteFile(smallPNG, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dec, info, err := decodeLocalLinkPreviewImage(smallPNG, 340, 340)
	if err != nil || dec == nil || info.w != 40 || info.h != 30 || info.format != "png" {
		t.Fatalf("small link preview: dec=%v info=%+v err=%v", dec != nil, info, err)
	}

	a := previewApp(t)
	a.openLocalMediaLightbox(smallPNG, func() {})
	waitUntil(t, a, func() bool {
		return !a.discView.loading && a.discView.bm != nil
	}, "openLocalMediaLightbox did not decode normal PNG")
	if a.discView.size != image.Pt(40, 30) || a.discView.err != "" {
		t.Fatalf("unexpected lightbox result: size=%v err=%q", a.discView.size, a.discView.err)
	}
	// 大于 50MB 的 SVG 打开灯箱必须直接报错而不读盘
	a.openLocalMediaLightbox(bigSVG, func() {})
	waitUntil(t, a, func() bool {
		return !a.discView.loading && a.discView.err != ""
	}, "openLocalMediaLightbox did not reject 51MB SVG")
}

// TestSnippetsEnterBlockedInManageAndConfirmDeleteStates：
// 常用片段管理态（managing）与删除确认态（confirmDeleteID!=""）下按 Enter / ⌘Enter 不得向对话或终端投递片段。
func TestSnippetsEnterBlockedInManageAndConfirmDeleteStates(t *testing.T) {
	meta := &rpc.SessionChatMeta{Agent: "claude", SessionID: "sid-snip", Permission: agent.PermissionAsk}
	a, cv, srv := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, nil)
	a.home = newTestHome(t)
	a.cardMode = map[string]bool{"t1": true}

	a.toggleSnippets()
	st := a.snippetsOwner()
	if !st.open || len(st.items) == 0 {
		t.Fatalf("snippets did not open with items: open=%v items=%d", st.open, len(st.items))
	}
	if !a.resolveSnippetTarget().canDeliver(a.request()) {
		t.Fatal("expected deliverable chat snippet target")
	}

	tt := newTester(func() {
		a.runPending()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			a.snippetsListView(st)
		})
	}, 520, 480)
	settle(tt)

	sentCount := func() int {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs)
	}

	// 1. 管理态按 Enter / ⌘Enter：禁止投递或写入草稿
	st.managing = true
	st.bump()
	settle(tt)
	tt.Key(0, ui.KeyEnter)
	tt.Key(ui.Cmd, ui.KeyEnter)
	settle(tt)
	if sentCount() != 0 || cv.comp.text != "" || !st.open {
		t.Fatalf("managing state delivered snippet on Enter: sent=%d draft=%q open=%v", sentCount(), cv.comp.text, st.open)
	}

	// 2. 删除确认态按 Enter / ⌘Enter：禁止投递或写入草稿
	st.managing = false
	st.confirmDeleteID = st.items[0].ID
	st.bump()
	settle(tt)
	tt.Key(0, ui.KeyEnter)
	tt.Key(ui.Cmd, ui.KeyEnter)
	settle(tt)
	if sentCount() != 0 || cv.comp.text != "" || !st.open {
		t.Fatalf("confirmDelete state delivered snippet on Enter: sent=%d draft=%q open=%v", sentCount(), cv.comp.text, st.open)
	}

	// 3. 正常态按 ⌘Enter：正常投递给目标对话
	st.confirmDeleteID = ""
	st.bump()
	settle(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	waitCard(t, a, tt, "normal Cmd+Enter should deliver selected snippet", func() bool {
		return sentCount() == 1
	})
}

// TestChatSlashMouseClickSyncsHighlightAndAllowsShiftArrow：
// 1. 输入 "/" 弹出斜杠补全时，Shift+↑/↓ 不得被拦截，裸 ↑/↓ 正常切换高亮；
// 2. applyChatSlashItem（鼠标点选）必须通过 setSlashHot(0) 同步视觉高亮信号。
func TestChatSlashMouseClickSyncsHighlightAndAllowsShiftArrow(t *testing.T) {
	meta := &rpc.SessionChatMeta{Agent: "claude", SessionID: "sid-slash", Permission: agent.PermissionAsk}
	a, cv, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, nil)
	cv.comp.skillsLoaded = true
	cv.comp.skills = []cheatsheet.Skill{
		{Name: "alpha", Description: "Alpha skill"},
		{Name: "beta", Description: "Beta skill"},
	}

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Justify(style.End)).Children(func() {
				a.chatComposerDock(ui.Current(), "t1", cv, false)
			})
		})
	}, 960, 720)
	settle(tt)

	if cv.comp.inputEl == nil || !cv.comp.inputEl.Valid() {
		t.Fatal("chat composer inputEl not mounted")
	}
	cv.comp.inputEl.Focus()
	tt.Frame()
	tt.Type("/")
	settle(tt)

	cv.setSlashHot(0)
	tt.Key(ui.Shift, ui.KeyDown)
	tt.Key(ui.Shift, ui.KeyUp)
	tt.Frame()
	if cv.comp.slashHot != 0 {
		t.Fatalf("Shift+Arrow hijacked slash highlight: got %d, want 0", cv.comp.slashHot)
	}

	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if cv.comp.slashHot != 1 || cv.comp.slashHotSig.Peek() != 1 {
		t.Fatalf("plain Down did not advance slash highlight: hot=%d sig=%d", cv.comp.slashHot, cv.comp.slashHotSig.Peek())
	}

	// 鼠标点选补全项：必须同步 slashHot 与 slashHotSig 回 0
	a.applyChatSlashItem("t1", cv, chatSlashItem{Insert: "/beta ", Name: "/beta"})
	if cv.comp.slashHot != 0 || cv.comp.slashHotSig.Peek() != 0 {
		t.Fatalf("applyChatSlashItem desynced slash highlight: hot=%d sig=%d", cv.comp.slashHot, cv.comp.slashHotSig.Peek())
	}
}

// TestPauseCardViewOwnerLightboxPopoverStabilityAndDiscWaitingEsc：
// 1. pauseCardView 仅关闭归属本卡片打开的灯箱，不误关另一分屏/讨论室灯箱；
// 2. 流式输出 busy 翻转与 token 用量更新不得销毁已展开的模型/上下文浮层；
// 3. 讨论室空输入框按 Esc 不得误杀 waiting 态等待用户回答的机器人，仅对 running 态触发中断。
func TestPauseCardViewOwnerLightboxPopoverStabilityAndDiscWaitingEsc(t *testing.T) {
	// 1. pauseCardView 分屏灯箱归属保护
	a := previewApp(t)
	a.cardViews = map[string]*sessionCardView{
		"t1": {termID: "t1"},
		"t2": {termID: "t2"},
	}
	a.discView.open = true
	a.discView.ownerKey = "term:t2"
	a.pauseCardView("t1")
	if !a.discView.open {
		t.Fatal("pauseCardView(t1) closed lightbox owned by t2")
	}
	a.discView.ownerKey = ""
	a.pauseCardView("t1")
	if !a.discView.open {
		t.Fatal("pauseCardView(t1) closed lightbox owned by discussion/history")
	}
	a.discView.ownerKey = "term:t1"
	a.pauseCardView("t1")
	if a.discView.open {
		t.Fatal("pauseCardView(t1) did not close its own lightbox")
	}

	// 2. 流式输出 busy 翻转与 token 用量变化下，模型与上下文浮层保活且零 UntrackedRead
	pct20 := 20
	meta := &rpc.SessionChatMeta{
		Agent:      "claude",
		SessionID:  "sid-pop",
		Model:      "claude-sonnet-4-6",
		Effort:     "medium",
		Permission: agent.PermissionAsk,
		Context:    &rpc.SessionChatContext{Known: true, Used: 40000, Window: 200000, Percent: &pct20},
	}
	aPop, cvPop, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, map[string]func(json.RawMessage) (any, error){
		"session.chat.context": func(json.RawMessage) (any, error) {
			return rpc.SessionChatContextResult{Known: true, TotalTokens: 40000, MaxTokens: 200000}, nil
		},
	})
	ttPop := newTester(renderFooterForTest(aPop, cvPop), 960, 720)
	settle(ttPop)

	if err := ttPop.Click("Sonnet 4.6"); err != nil {
		t.Fatalf("open model popover: %v", err)
	}
	settle(ttPop)
	cvPop.comp.modelQuery = "opus"
	cvPop.comp.modelQuerySig.Set("opus")
	// 翻转 busy 与 token 计数模拟流式输出
	aPop.workspaces[0].Terminals[0].AgentState.Status = agent.StatusWorking
	pct35 := 35
	cvPop.store.mu.Lock()
	cvPop.store.state.Meta.Context = &rpc.SessionChatContext{Known: true, Used: 70000, Window: 200000, Percent: &pct35}
	cvPop.store.mu.Unlock()
	aPop.markCardViewDirty()
	cvPop.bumpComp()
	ttPop.Frame()
	if cvPop.comp.openPop != chatPopModel || !ttPop.HasText("Opus 4.6") {
		t.Fatalf("model popover broke on busy/token update: openPop=%v texts=%v", cvPop.comp.openPop, ttPop.Texts())
	}

	// 打开上下文浮卡，在流式更新 token 用量时保持浮卡存活且刷新数字
	cvPop.setFooterPop(chatPopContext)
	settle(ttPop)
	pct45 := 45
	cvPop.store.mu.Lock()
	cvPop.store.state.Meta.Context = &rpc.SessionChatContext{Known: true, Used: 90000, Window: 200000, Percent: &pct45}
	cvPop.store.mu.Unlock()
	aPop.markCardViewDirty()
	cvPop.bumpComp()
	ttPop.Frame()
	if cvPop.comp.openPop != chatPopContext || !ttPop.HasText("90K") {
		t.Fatalf("context popover broke or missed live token update: openPop=%v texts=%v", cvPop.comp.openPop, ttPop.Texts())
	}
	for _, loc := range ttPop.Untracked() {
		if strings.Contains(loc, "session_chat_controls.go") || strings.Contains(loc, "chat_widgets.go") || strings.Contains(loc, "disc_dock.go") {
			t.Fatalf("footer controls produced untracked read: %s", loc)
		}
	}

	// 3. 讨论室空输入框按 Esc：waiting 态绝不触发 discussion.stop；running 态正常触发
	var stopCalls atomic.Int32
	aDisc, ttDisc, _, room, _ := setupPhase3BotFixture(t, map[string]rpc.Handler{
		"discussion.stop": func(_ context.Context, _ json.RawMessage) (any, error) {
			stopCalls.Add(1)
			return map[string]any{"ok": true}, nil
		},
	})
	ds := aDisc.discDockFor(room)
	aDisc.disc.d.execs = map[string]discExec{
		"x_wait": {ID: "x_wait", Member: "mb_dev", State: "waiting", Agent: "claude", CreatedAt: time.Now()},
	}
	aDisc.markDiscDirty()
	settle(ttDisc)

	ds.inputEl.Focus()
	ttDisc.Frame()
	ttDisc.Key(0, ui.KeyEscape)
	settle(ttDisc)
	if stopCalls.Load() != 0 {
		t.Fatalf("Esc on empty input killed waiting bot (stopCalls=%d)", stopCalls.Load())
	}

	aDisc.disc.d.execs = map[string]discExec{
		"x_run": {ID: "x_run", Member: "mb_dev", State: "running", Agent: "claude", CreatedAt: time.Now()},
	}
	aDisc.markDiscDirty()
	settle(ttDisc)
	ds.inputEl.Focus()
	ttDisc.Frame()
	ttDisc.Key(0, ui.KeyEscape)
	waitUntil(t, aDisc, func() bool { return stopCalls.Load() == 1 }, "Esc on empty input should stop running bot")
}

// TestTodoAndTasksBarReadSnapOncePerTick：
// 验证 chatTodoBarView 与 chatTasksBarView 展开可见态下，单次挂载和单次 tick 均只调用 1 次 cfg.Read()（从 7+7=14 次降至 1+1=2 次）。
func TestTodoAndTasksBarReadSnapOncePerTick(t *testing.T) {
	m := locales.In("zh-Hans")
	tick := ui.NewSignal(1)
	var todoReads, tasksReads atomic.Int32

	tt := newTester(func() {
		c := ui.Current()
		ui.Column().Style(style.Width(style.Fill), style.Padding(12), style.Gap(8)).Children(func() {
			chatTodoBarView(chatTodoBarConfig{
				Read: func() chatTodoBarSnapshot {
					v := tick.Get()
					todoReads.Add(1)
					return chatTodoBarSnapshot{
						Visible:   true,
						Sig:       uint64(100 + v),
						Items:     []history.TodoItem{{Content: "step 1", Status: "in_progress"}},
						Collapsed: false,
						Working:   true,
						MaxWidth:  760,
						Theme:     currentTheme(c),
						Locale:    c.Locale(),
						Msg:       &m,
					}
				},
			})
			chatTasksBarView(chatTasksBarConfig{
				Read: func() chatTasksBarSnapshot {
					v := tick.Get()
					tasksReads.Add(1)
					return chatTasksBarSnapshot{
						Visible:      true,
						Sig:          uint64(200 + v),
						RunningCount: 1,
						VisibleItems: []chatTaskItemView{{ID: "t-1", Kind: "shell", Status: "running", Command: "go test"}},
						Collapsed:    false,
						MaxWidth:     760,
						Theme:        currentTheme(c),
						Locale:       c.Locale(),
						Msg:          &m,
					}
				},
			})
		})
	}, 900, 480)
	settle(tt)

	// newTester 初始化后额外切一次 zh-Hans 语言，故挂载 + 切语言各触发 1 次（总计 2 次，远低于原 7×2=14 次）。
	mountTodo, mountTasks := todoReads.Load(), tasksReads.Load()
	if mountTodo > 2 || mountTasks > 2 || mountTodo < 1 || mountTasks < 1 {
		t.Fatalf("initial mount readSnap counts = (todo=%d, tasks=%d), want <= 2 each", mountTodo, mountTasks)
	}

	// 无信号变化重绘不得额外调用 readSnap
	tt.Frame()
	if todoReads.Load() != mountTodo || tasksReads.Load() != mountTasks {
		t.Fatalf("idle frame called readSnap unexpectedly: todo=%d tasks=%d", todoReads.Load()-mountTodo, tasksReads.Load()-mountTasks)
	}

	// 单次 tick 推进仅调用 1 次 todo readSnap + 1 次 tasks readSnap（总计 2 次，原 14 次）
	tick.Set(2)
	tt.Frame()
	if gotTodo, gotTasks := todoReads.Load()-mountTodo, tasksReads.Load()-mountTasks; gotTodo != 1 || gotTasks != 1 {
		t.Fatalf("single tick readSnap delta = (todo=%d, tasks=%d), want (1, 1)", gotTodo, gotTasks)
	}
	if untracked := tt.Untracked(); len(untracked) > 0 {
		t.Fatalf("memoized todo/tasks bars produced untracked reads: %v", untracked)
	}
}
