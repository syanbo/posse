package app

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/files"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func testSolidBitmap(w, h int, col color.RGBA) *ui.Bitmap {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, col)
		}
	}
	return ui.NewBitmap(img)
}

func TestChatWidgetsStandaloneZeroUntrackedAndCallbackIsolation(t *testing.T) {
	m := locales.In("zh-Hans")
	bm := testSolidBitmap(32, 32, color.RGBA{R: 70, G: 130, B: 210, A: 255})

	revSig := ui.NewSignal[uint64](0)
	bump := func() { revSig.Set(revSig.Peek() + 1) }

	working := false
	hasInput := true
	submitCount := 0
	stopCount := 0

	queueCollapsed := false
	queuePaused := true
	queueResumed := 0
	queueSendNowID := ""
	queueRemovedID := ""
	queueThumbOpened := ""

	draftOpenedIdx := -1
	draftRemovedIdx := -1

	permExpanded := false
	permPeekCount := 0
	permDecided := ""

	todoCollapsed := false
	todoDismissed := 0

	ctxOpenSig := ui.NewSignal(false)
	ctxAnimated := false
	ctxRefreshed := 0
	ctxToggledSec := ""
	ctxCompacted := 0

	mediaOpenSig := ui.NewSignal(false)
	mediaZoom := 100
	mediaNavDelta := 0
	mediaClosed := 0

	railVisSig := ui.NewSignal(chatVisibleTurnRange{firstID: "m1", lastID: "m1"})
	railActiveSig := ui.NewSignal("m1")
	railJumpedID := ""

	textSig := ui.NewSignal("初始文本")
	var areaEl *ui.TextAreaElement

	tt := newTester(func() {
		c := ui.Current()
		ui.Dynamic(func() {
			_ = currentTheme(c)
			_ = reduceMotion(c)
			ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				type viewKey struct {
					rev          uint64
					theme        *ui.Theme
					reduceMotion bool
					locale       string
				}
				ui.DynamicOn(func() viewKey {
					return viewKey{
						rev:          revSig.Get(),
						theme:        currentTheme(c),
						reduceMotion: reduceMotion(c),
						locale:       clockLocale(c.Locale(), c.Region().Get().HourCycle),
					}
				}, func(k viewKey) {
					msg := locales.In(k.locale)
					ui.Column().Style(style.Width(style.Fill), style.Padding(16), style.Gap(12)).Children(func() {
						// 1. 圆形 ↑ 与红方块 ■ 动作组
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							chatCircleActionButtons(chatCircleActionButtonsConfig{
								Working:      working,
								CanWrite:     true,
								HasInput:     hasInput,
								Theme:        k.theme,
								ReduceMotion: k.reduceMotion,
								Msg:          &msg,
								OnStop:       func() { stopCount++ },
								OnSubmit:     func() { submitCount++ },
							})
						})

						// 2. 行内「正在处理」状态条
						chatInlineWorkingStrip(chatInlineWorkingConfig{
							Status:       agent.StatusWorking,
							StatusLine:   func() string { return "正在执行单测" },
							Theme:        k.theme,
							ReduceMotion: k.reduceMotion,
							Msg:          &msg,
						})

						// 3. 排队消息独立托盘（带可选来源轻标、故意省略 OnEdit 验证按回调隐藏编辑钮）
						chatQueueTrayView(chatQueueTrayConfig{
							Items: []chatQueueTrayItem{
								{
									ID:        "q1",
									SourceTag: "飞书",
									Summary:   "排查登录回调超时",
									Thumbs: []chatQueueTrayThumb{
										{Bitmap: bm, Label: "t1"},
										{Bitmap: bm, Label: "t2"},
										{Bitmap: bm, Label: "t3"},
										{Bitmap: bm, Label: "t4"},
									},
								},
							},
							Paused:    queuePaused,
							Collapsed: queueCollapsed,
							CanWrite:  true,
							MaxWidth:  720,
							Theme:     k.theme,
							Msg:       &msg,
							OnToggleCollapse: func() {
								queueCollapsed = !queueCollapsed
								bump()
							},
							OnResume: func() {
								queueResumed++
								queuePaused = false
								bump()
							},
							OnOpenThumb: func(itemID string, pos, imgIdx int) {
								queueThumbOpened = itemID + ":" + string(rune('0'+imgIdx))
							},
							OnSendNow: func(itemID string) { queueSendNowID = itemID },
							OnRemove:  func(itemID string) { queueRemovedID = itemID },
						})

						// 4. 待发附件条（48×48 图片缩略图 + 非图片文件胶囊）
						chatDraftImagesStrip(chatDraftImagesStripConfig{
							Items: []chatDraftAttachmentItem{
								{ID: "img1", Path: "/tmp/a.png", Name: "a.png", IsImage: true, Thumb: bm},
								{ID: "doc1", Path: "/tmp/spec.md", Name: "spec.md", IsImage: false},
							},
							Theme: k.theme,
							Msg:   &msg,
							OnOpen: func(imgIdx int, _ chatDraftAttachmentItem) {
								draftOpenedIdx = imgIdx
							},
							OnRemove: func(idx int, _ chatDraftAttachmentItem) {
								draftRemovedIdx = idx
							},
						})

						// 5. 底部停靠垂直编号权限审批卡
						chatPermissionDock(chatPermissionDockConfig{
							Items: []chatPermissionItem{
								{
									ID:                 "p1",
									Tool:               "Bash",
									Summary:            "go test ./internal/app",
									Workspace:          "/tmp/ws",
									AllowRoundEligible: true,
									RuleLabel:          "Bash: go test *",
									BlockedSegments:    []string{"rm -rf /tmp/x"},
									Expanded:           permExpanded,
								},
							},
							CanWrite:        true,
							PrimaryFocusIdx: 0,
							MaxWidth:        720,
							Theme:           k.theme,
							Msg:             &msg,
							OnPeekTerminal:  func(_ string) { permPeekCount++ },
							OnToggleFold: func(_ string, next bool) {
								permExpanded = next
								bump()
							},
							OnDecide: func(permID, behavior string) { permDecided = permID + ":" + behavior },
						})

						// 6. 可折叠 Todo 条
						chatTodoBarView(chatTodoBarConfig{
							Items: []history.TodoItem{
								{Content: "抽离共享组件", Status: "completed"},
								{Content: "补齐回归单测", Status: "in_progress"},
							},
							Collapsed:    todoCollapsed,
							MaxWidth:     720,
							Theme:        k.theme,
							ReduceMotion: k.reduceMotion,
							Msg:          &msg,
							OnToggle: func() {
								todoCollapsed = !todoCollapsed
								bump()
							},
							OnDismiss: func() { todoDismissed++ },
						})

						// 7. 上下文指针表盘 + 构成浮卡外壳
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							chatContextGaugeControl(chatContextGaugeConfig{
								Known:    true,
								Used:     48000,
								Window:   200000,
								Pct:      24,
								HasPct:   true,
								Open:     ctxOpenSig.Peek(),
								Animated: &ctxAnimated,
								Theme:    k.theme,
								Msg:      &msg,
								OnToggle: func() {
									ctxOpenSig.Set(!ctxOpenSig.Peek())
									bump()
								},
								OnDismiss: func() {
									ctxOpenSig.Set(false)
									bump()
								},
								PopoverOpen: ctxOpenSig.Get,
								ReadBreakdown: func() chatContextBreakdownState {
									return chatContextBreakdownState{
										Known:           true,
										HasData:         true,
										Detailed:        true,
										Used:            48000,
										MaxTokens:       200000,
										Percent:         24,
										HasPercent:      true,
										SupportsCompact: true,
										Categories: []rpc.SessionChatContextCategory{
											{ID: "messages", Name: "Messages", Tokens: 32000, Kind: "used"},
										},
										Sections: []rpc.SessionChatContextSection{
											{ID: "tools", Name: "Tools", Count: 2, Tokens: 16000, Items: []rpc.SessionChatContextItem{{Name: "bash", Tokens: 16000}}},
										},
										ExpandedSections: map[string]bool{"tools": false},
									}
								},
								OnRefresh:       func() { ctxRefreshed++ },
								OnToggleSection: func(secID string) { ctxToggledSec = secID },
								OnCompact:       func() { ctxCompacted++ },
							})
						})

						// 8. 光标置尾写入辅助目标输入框
						ta := ui.TextArea(textSig)
						ta.Style(style.Width(320), style.Height(48))
						areaEl = ta
					})
				})
			})

			// 9. 右侧时间线导轨（含抽象 HighlightColor）
			chatTimelineRailView(chatTimelineRailConfig{
				Turns: []chatTurnMarker{
					{
						Index:          1,
						MsgID:          "m1",
						Title:          "第一轮问题",
						Preview:        "第一轮问题",
						HighlightColor: style.Palette.Accent,
						ReplyLines:     []chatTimelineReplyLine{{Kind: chatReplyLineBody, Text: "第一轮回复摘要"}},
					},
					{
						Index:   2,
						MsgID:   "m2",
						Title:   "第二轮问题",
						Preview: "第二轮问题",
					},
				},
				VisibleTurnsSig: railVisSig,
				ActiveTurnSig:   railActiveSig,
				Theme:           currentTheme(c),
				Msg:             &m,
				OnJump:          func(msgID string) { railJumpedID = msgID },
			})

			// 10. 无状态媒体大图浮层 Chrome
			chatMediaOverlayShell(chatMediaOverlayShellConfig{
				OpenSig:     mediaOpenSig,
				BackdropKey: "test-media-backdrop",
				PanelKey:    "test-media-panel",
				Body: func() {
					type mKey struct {
						rev    uint64
						theme  *ui.Theme
						locale string
					}
					ui.DynamicOn(func() mKey {
						return mKey{
							rev:    revSig.Get(),
							theme:  currentTheme(c),
							locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
						}
					}, func(k mKey) {
						msg := locales.In(k.locale)
						chatMediaOverlayChrome(chatMediaOverlayChromeConfig{
							WinW:  1000,
							WinH:  760,
							Theme: k.theme,
							Msg:   &msg,
							Zoom: &chatMediaZoomControls{
								Percent:     mediaZoom,
								OnZoomOut:   func() { mediaZoom -= 25; bump() },
								OnZoomIn:    func() { mediaZoom += 25; bump() },
								OnZoomReset: func() { mediaZoom = 100; bump() },
							},
							Nav: &chatMediaOverlayNav{
								OnPrev: func() { mediaNavDelta = -1 },
								OnNext: func() { mediaNavDelta = 1 },
							},
							OnClose: func() {
								mediaClosed++
								mediaOpenSig.Set(false)
							},
							FooterDockLeft: func() {
								ui.Text("media-meta-left")
							},
							FooterDockRight: func() {
								ui.Text("media-meta-right")
							},
						})
					})
				},
			})
		})
	}, 1100, 920)
	settle(tt)

	// 1) 验证发送/停止回调注入
	if err := tt.Click(m.ChatComposerSend()); err != nil {
		t.Fatalf("click standalone send: %v", err)
	}
	if submitCount != 1 {
		t.Fatalf("submitCount = %d, want 1", submitCount)
	}
	working = true
	bump()
	settle(tt)
	if err := tt.Click(m.ChatComposerStop()); err != nil {
		t.Fatalf("click standalone stop: %v", err)
	}
	if stopCount != 1 {
		t.Fatalf("stopCount = %d, want 1", stopCount)
	}

	// 2) 验证行内处理态文案
	if !tt.HasText(m.ChatStatusProcessing() + " · 正在执行单测") {
		t.Fatalf("missing inline working strip text, texts=%v", tt.Texts())
	}

	// 3) 验证排队托盘来源轻标、按回调隐藏编辑钮、+1 徽章、继续发送、立即发送与删除
	if !tt.HasText("飞书") {
		t.Fatal("expected optional queue SourceTag '飞书' visible")
	}
	if _, hasEdit := tt.Find(m.ChatQueueEditRecall()); hasEdit {
		t.Fatal("expected edit button hidden when OnEdit callback is nil")
	}
	if err := tt.Click("+1"); err != nil {
		t.Fatalf("click queue +1 badge: %v", err)
	}
	if queueThumbOpened != "q1:3" {
		t.Fatalf("queueThumbOpened = %q, want q1:3", queueThumbOpened)
	}
	if err := tt.Click(m.ChatQueueResume()); err != nil {
		t.Fatalf("click queue resume: %v", err)
	}
	if queueResumed != 1 {
		t.Fatalf("queueResumed = %d, want 1", queueResumed)
	}
	if err := tt.Click(m.ChatQueueSendNow()); err != nil {
		t.Fatalf("click queue send now: %v", err)
	}
	if queueSendNowID != "q1" {
		t.Fatalf("queueSendNowID = %q, want q1", queueSendNowID)
	}
	if err := tt.Click(m.ChatQueueRemove()); err != nil {
		t.Fatalf("click queue remove: %v", err)
	}
	if queueRemovedID != "q1" {
		t.Fatalf("queueRemovedID = %q, want q1", queueRemovedID)
	}

	// 4) 验证草稿附件条：点右上角删除钮绝不触发打开大图，点缩略图中心才打开大图
	if !tt.HasText("spec.md") {
		t.Fatal("expected non-image file pill 'spec.md' visible")
	}
	if err := tt.Click(m.CommonRemove()); err != nil {
		t.Fatalf("click draft image remove button: %v", err)
	}
	if draftRemovedIdx != 0 || draftOpenedIdx != -1 {
		t.Fatalf("clicking remove button must isolate from open: removed=%d opened=%d", draftRemovedIdx, draftOpenedIdx)
	}
	if err := tt.Click(m.ChatLightboxTitle()); err != nil {
		t.Fatalf("click draft image open area: %v", err)
	}
	if draftOpenedIdx != 0 {
		t.Fatalf("draftOpenedIdx = %d, want 0", draftOpenedIdx)
	}

	// 5) 验证权限审批卡回调（含快捷拒批、终端速览、编号审批与阻断告警）
	if !tt.HasText(m.ChatPermTitle("Bash")) || !tt.HasText(m.ChatPermKeyHint(4)) {
		t.Fatalf("permission dock missing title or key hint")
	}
	if err := tt.Click(m.ChatPeekTerminal()); err != nil {
		t.Fatalf("click permission peek terminal: %v", err)
	}
	if permPeekCount != 1 {
		t.Fatalf("permPeekCount = %d, want 1", permPeekCount)
	}
	if err := tt.Click(m.ChatPermAllow()); err != nil {
		t.Fatalf("click permission allow once: %v", err)
	}
	if permDecided != "p1:allow" {
		t.Fatalf("permDecided = %q, want p1:allow", permDecided)
	}

	// 6) 验证上下文表盘与弹出构成浮卡
	ctxLabel := m.ChatModelContextUsage("48K", "200K", 24)
	if err := tt.Click(ctxLabel); err != nil {
		t.Fatalf("open context gauge popover: %v", err)
	}
	settle(tt)
	if !tt.HasText(m.ChatContextTitle()) || !tt.HasText(m.ChatContextCompactSession()) {
		t.Fatalf("context breakdown popover did not open, texts=%v", tt.Texts())
	}
	if err := tt.Click(m.CommonRefresh()); err != nil {
		t.Fatalf("click context refresh: %v", err)
	}
	if err := tt.Click("Tools"); err != nil {
		t.Fatalf("click context section toggle: %v", err)
	}
	if err := tt.Click(m.ChatContextCompactSession()); err != nil {
		t.Fatalf("click context compact: %v", err)
	}
	if ctxRefreshed != 1 || ctxToggledSec != "tools" || ctxCompacted != 1 {
		t.Fatalf("context callbacks mismatch: refresh=%d sec=%q compact=%d", ctxRefreshed, ctxToggledSec, ctxCompacted)
	}
	ctxOpenSig.Set(false)
	bump()
	settle(tt)

	// 7) 验证时间线导轨点击跳转与悬停预览
	turn1Label := m.ChatTimelineTurnLabel(1, "第一轮问题")
	if err := tt.Hover(turn1Label); err != nil {
		t.Fatalf("hover timeline turn 1: %v", err)
	}
	settle(tt)
	if !tt.HasText("第一轮回复摘要") {
		t.Fatal("expected timeline hover preview reply summary visible")
	}
	if err := tt.Click(turn1Label); err != nil {
		t.Fatalf("click timeline turn 1: %v", err)
	}
	if railJumpedID != "m1" {
		t.Fatalf("railJumpedID = %q, want m1", railJumpedID)
	}

	// 8) 验证 setTextAreaTextAtEnd 将光标置于末尾，紧接着输入追加到末尾而非开头
	setTextAreaTextAtEnd(areaEl, textSig, "改写后的草稿", true)
	settle(tt)
	tt.Type("!")
	settle(tt)
	if got := textSig.Peek(); got != "改写后的草稿!" {
		t.Fatalf("setTextAreaTextAtEnd + Type = %q, want %q", got, "改写后的草稿!")
	}

	// 9) 验证无状态媒体 Chrome 缩放、翻页与关闭
	mediaOpenSig.Set(true)
	settle(tt)
	if !tt.HasText("media-meta-left") || !tt.HasText("media-meta-right") || !tt.HasText("100%") {
		t.Fatalf("media chrome missing expected dock/zoom elements, texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ImagesZoomIn()); err != nil {
		t.Fatalf("click media zoom in: %v", err)
	}
	if mediaZoom != 125 {
		t.Fatalf("mediaZoom = %d, want 125", mediaZoom)
	}
	if err := tt.Click(m.ChatLightboxNext()); err != nil {
		t.Fatalf("click media next: %v", err)
	}
	if mediaNavDelta != 1 {
		t.Fatalf("mediaNavDelta = %d, want 1", mediaNavDelta)
	}
	if err := tt.Click(m.CommonClose()); err != nil {
		t.Fatalf("click media close: %v", err)
	}
	settle(tt)
	if mediaClosed != 1 || mediaOpenSig.Peek() {
		t.Fatalf("media overlay did not close cleanly: closed=%d open=%v", mediaClosed, mediaOpenSig.Peek())
	}

	// 10) 在上下文浮卡、时间线悬停预览浮卡与媒体大图浮层同时打开态下切换深浅色与语言，
	// 严格断言零未追踪 reactive read（不豁免 app_signal.go）。
	ctxOpenSig.Set(true)
	bump()
	settle(tt)
	if err := tt.Hover(turn1Label); err != nil {
		t.Fatalf("re-hover timeline turn 1 before theme toggle: %v", err)
	}
	settle(tt)
	mediaOpenSig.Set(true)
	settle(tt)
	tt.SetDark(true)
	settle(tt)
	tt.SetLocale("en")
	settle(tt)
	tt.SetDark(false)
	settle(tt)
	tt.SetLocale("zh-Hans")
	settle(tt)
	mediaOpenSig.Set(false)
	ctxOpenSig.Set(false)
	bump()
	settle(tt)
	if untracked := tt.Untracked(); len(untracked) > 0 {
		t.Fatalf("chat_widgets primitives produced untracked reactive reads (zero exemption): %v", untracked)
	}
}

func TestChatTasksBarViewDepthIndentAndWorkerEndedCapsule(t *testing.T) {
	m := locales.In("zh-Hans")
	now := time.Now()
	exit1 := 1

	// 1. 验证多级派发树 Depth * 12pt 缩进几何位置精确递增
	items := []chatTaskItemView{
		{ID: "root-0", Kind: "worker", Status: "running", Depth: 0, Command: "depth-0-task"},
		{ID: "child-1", Kind: "worker", Status: "running", Depth: 1, Command: "depth-1-task"},
		{ID: "grand-2", Kind: "subagent", Status: "running", Depth: 2, Command: "depth-2-task"},
	}
	clickedID := ""
	ttDepth := newTester(func() {
		c := ui.Current()
		ui.DynamicOn(func() *ui.Theme {
			return currentTheme(c)
		}, func(th *ui.Theme) {
			ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
				chatTasksBarView(chatTasksBarConfig{
					RunningCount: 3,
					Items:        items,
					Now:          now,
					Collapsed:    false,
					Theme:        th,
					Msg:          &m,
					OnClickItem:  func(it chatTaskItemView) { clickedID = it.ID },
				})
			})
		})
	}, 900, 360)
	settle(ttDepth)

	r0, ok0 := ttDepth.Find("depth-0-task")
	r1, ok1 := ttDepth.Find("depth-1-task")
	r2, ok2 := ttDepth.Find("depth-2-task")
	if !ok0 || !ok1 || !ok2 {
		t.Fatalf("missing depth task rows: ok=(%v,%v,%v) texts=%v", ok0, ok1, ok2, ttDepth.Texts())
	}
	if diff1 := r1.X - r0.X; math.Abs(float64(diff1-12)) > 0.5 {
		t.Fatalf("depth 1 indent = %.2fpt, want 12pt (r0.X=%.2f r1.X=%.2f)", diff1, r0.X, r1.X)
	}
	if diff2 := r2.X - r1.X; math.Abs(float64(diff2-12)) > 0.5 {
		t.Fatalf("depth 2 indent = %.2fpt, want 12pt (r1.X=%.2f r2.X=%.2f)", diff2, r1.X, r2.X)
	}
	if err := ttDepth.Click("depth-2-task"); err != nil {
		t.Fatalf("click depth-2-task: %v", err)
	}
	if clickedID != "grand-2" {
		t.Fatalf("clickedID = %q, want grand-2", clickedID)
	}
	if untracked := ttDepth.Untracked(); len(untracked) > 0 {
		t.Fatalf("chatTasksBarView untracked reads: %v", untracked)
	}

	// 2. 验证过滤与留存策略：
	// - 普通已结束 shell 任务与超过 10 分钟的已结束 worker 自动退场；
	// - 10 分钟内已结束 worker 与失败任务保留在完成胶囊中。
	plainEnded := []chatTaskItemView{
		{ID: "sh-done", Kind: "shell", Status: "completed", EndedAtMs: now.Add(-10 * time.Second).UnixMilli()},
		{ID: "wk-old", Kind: "worker", Status: "completed", EndedAtMs: now.Add(-11 * time.Minute).UnixMilli()},
	}
	if got := chatFilterVisibleTasks(plainEnded, now); len(got) != 0 {
		t.Fatalf("plain completed shell & expired worker should be filtered out, got %+v", got)
	}
	retained := []chatTaskItemView{
		{ID: "wk-recent", Kind: "worker", Status: "completed", Command: "codex-worker", EndedAtMs: now.Add(-30 * time.Second).UnixMilli()},
		{ID: "sh-fail", Kind: "shell", Status: "failed", Command: "go test", ExitCode: &exit1, EndedAtMs: now.Add(-5 * time.Second).UnixMilli()},
		{ID: "sh-ok", Kind: "shell", Status: "completed", Command: "echo ok", EndedAtMs: now.Add(-5 * time.Second).UnixMilli()},
	}
	vis := chatFilterVisibleTasks(retained, now)
	if len(vis) != 2 || vis[0].ID != "wk-recent" || vis[1].ID != "sh-fail" {
		t.Fatalf("unexpected retained ended tasks: %+v", vis)
	}

	// 3. 集成验证 a.chatTasksBar：运行中展开 → worker 全部结束后自动折起保留单行完成胶囊（带 × 关闭钮），而非瞬间卸载。
	a, cv, _ := setupFooterControlsApp(t, "claude", agent.StatusWorking, &rpc.SessionChatMeta{
		Agent:  "claude",
		Status: agent.StatusWorking,
	}, nil)
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 1,
			Items: []rpc.SessionChatTask{
				{ID: "k_1122aabb", Kind: "worker", Status: "running", Command: "实施共享组件"},
			},
		}
	})
	a.markCardViewDirty()
	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
				a.chatTasksBar(c, "t1", cv)
			})
		})
	}, 900, 320)
	settle(tt)

	// 先手动展开
	if err := tt.Click(m.ChatTasksRunningSummary(1) + " · 实施共享组件"); err != nil {
		t.Fatalf("expand running worker bar: %v", err)
	}
	settle(tt)
	if cv.bgTasksCollapsed {
		t.Fatal("expected tasks bar expanded before worker ends")
	}

	// worker 结束（RunningCount=0）：必须自动折起并保留单行完成胶囊与关闭钮
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 0,
			Items: []rpc.SessionChatTask{
				{ID: "k_1122aabb", Kind: "worker", Status: "completed", Command: "实施共享组件", EndedAtMs: time.Now().UnixMilli()},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if !cv.bgTasksCollapsed {
		t.Fatal("expected tasks bar auto-collapsed when worker ends")
	}
	wantSummary := m.ChatTasksAllEnded(1) + " · 实施共享组件"
	if !tt.HasText(wantSummary) || !tt.HasText(m.ChatTasksEndedBadge(1)) {
		t.Fatalf("expected completed worker capsule visible, want %q / %q, texts=%v", wantSummary, m.ChatTasksEndedBadge(1), tt.Texts())
	}
	if _, ok := tt.Find(m.ChatTasksDismiss()); !ok {
		t.Fatal("expected dismiss × button on completed worker capsule")
	}

	// 点击 × 关闭完成胶囊后隐藏
	if err := tt.Click(m.ChatTasksDismiss()); err != nil {
		t.Fatalf("dismiss completed worker capsule: %v", err)
	}
	settle(tt)
	if tt.HasText(wantSummary) {
		t.Fatal("completed worker capsule should hide after clicking dismiss")
	}
}

func TestMarkdownTaskLinkWordBoundariesAndRemoteHost(t *testing.T) {
	known := map[string]bool{
		"k_1234abcd": true,
		"k_a0b1c2d3": true,
	}
	var clicked []string
	mv := mdView{
		size: 14,
		taskLink: func(taskID string) func() {
			if !known[taskID] {
				return nil
			}
			id := taskID
			return func() { clicked = append(clicked, id) }
		},
	}

	cases := []struct {
		name      string
		src       string
		wantTasks []string
		wantKinds []mdLinkKind // 非空时校验解析出的非 mdLinkNone 链接类型
	}{
		{
			name:      "plain_word_boundary",
			src:       "查看任务 k_1234abcd 和 (k_a0b1c2d3) 的结果",
			wantTasks: []string{"k_1234abcd", "k_a0b1c2d3"},
		},
		{
			name:      "cjk_and_punctuation",
			src:       "派给任务k_1234abcd处理，完成后核对k_a0b1c2d3。",
			wantTasks: []string{"k_1234abcd", "k_a0b1c2d3"},
		},
		{
			name:      "inline_code_and_command",
			src:       "执行 `posse task show k_1234abcd` 或核对 `k_a0b1c2d3`。",
			wantTasks: []string{"k_1234abcd", "k_a0b1c2d3"},
		},
		{
			name:      "reject_prefix_suffix_long_hex_and_case",
			src:       "pk_1234abcd _k_1234abcd -k_1234abcd 9k_1234abcd k_1234abcde k_1234abcd_1 k_1234abcd-x k_1234ABCD k_1234abcg k_1234abc",
			wantTasks: nil,
		},
		{
			name:      "reject_urls",
			src:       "见 https://example.com/tasks/k_1234abcd 和 `https://example.com/?t=k_1234abcd` 与 `www.example.com/k_1234abcd` 与 `mailto:k_1234abcd@example.com` 与 github.com/org/repo/tree/k_1234abcd",
			wantTasks: nil,
		},
		{
			name:      "reject_paths_env_vars_and_extensions",
			src:       "报告写入 .posse/tasks/k_1234abcd/report.md 与 `$POSSE_NOTES/tasks/k_1234abcd/report.md` 与 `/Users/demo/tasks/k_1234abcd/report.md` 与 k_1234abcd.md 与 k_1234abcd.json 与 `C:\\tasks\\k_1234abcd\\report.md`",
			wantTasks: nil,
		},
		{
			name:      "reject_cross_inline_word_and_paired_underscore",
			src:       "词内强调 p**k_1234abcd**e 以及成对下划线 变量 _k_1234abcd 与 foo_ 目录 和 变量 _bar 与 k_a0b1c2d3_ 目录",
			wantTasks: nil,
		},
		{
			name:      "accept_sentence_period_and_markdown_styles",
			src:       "完成 k_1234abcd. 下一步核对 **k_a0b1c2d3** 与 *k_1234abcd* 与 ~~k_a0b1c2d3~~ 以及句子末尾 k_1234abcd.",
			wantTasks: []string{"k_1234abcd", "k_a0b1c2d3", "k_1234abcd", "k_a0b1c2d3", "k_1234abcd"},
		},
		{
			name:      "explicit_markdown_link_not_hijacked",
			src:       "外部链接 [k_1234abcd](https://example.com/doc)",
			wantTasks: nil,
			wantKinds: []mdLinkKind{mdLinkWeb},
		},
		{
			name:      "unknown_task_id_stays_plain",
			src:       "未注册任务 k_deadbeef 不应升级为芯片",
			wantTasks: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bs := parseMarkdown(tc.src)
			if len(bs) == 0 {
				t.Fatalf("parseMarkdown(%q) returned empty blocks", tc.src)
			}
			ins, links, _ := mv.resolveInlineNodes(bs[0].inlines)
			var gotTasks []string
			var gotKinds []mdLinkKind
			for i, lk := range links {
				if lk.kind != mdLinkNone {
					gotKinds = append(gotKinds, lk.kind)
				}
				if lk.kind == mdLinkTask {
					gotTasks = append(gotTasks, ins[i].text)
				}
			}
			if !slices.Equal(gotTasks, tc.wantTasks) {
				t.Fatalf("task chips = %v, want %v (ins=%+v)", gotTasks, tc.wantTasks, ins)
			}
			if len(tc.wantKinds) > 0 && !slices.Equal(gotKinds, tc.wantKinds) {
				t.Fatalf("link kinds = %v, want %v", gotKinds, tc.wantKinds)
			}
		})
	}

	// 验证 remoteHost() 下 codeFileLink 自动关闭，但 taskLink 独立保留且正常命中
	a := previewApp(t)
	a.viewID = "remote-mac"
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"session.chat.v1"}}
	a.tasks = []taskInfo{{ID: "k_1234abcd", Title: "远端任务", Status: "done"}}
	a.indexTasks()
	if !a.remoteHost() {
		t.Fatal("expected a.remoteHost() == true")
	}
	if fn := a.chatMarkdownCodeFileLinkFor("t1", nil); fn != nil {
		t.Fatal("codeFileLink should be nil on remoteHost")
	}
	tl := a.chatMarkdownTaskLinkFor("t1", nil)
	if tl == nil {
		t.Fatal("chatMarkdownTaskLinkFor must stay non-nil on remoteHost")
	}
	if open := tl("k_1234abcd"); open == nil {
		t.Fatal("chatMarkdownTaskLinkFor failed to resolve known task on remoteHost")
	}
	if open := tl("k_00000000"); open != nil {
		t.Fatal("chatMarkdownTaskLinkFor should return nil for unknown task")
	}
	hl := a.historyMarkdownTaskLink(nil)
	if hl == nil || hl("k_1234abcd") == nil {
		t.Fatal("historyMarkdownTaskLink must stay active on remoteHost")
	}
}

func TestMarkdownTaskLinkDocFindOffsetAndTableWidth(t *testing.T) {
	clicked := ""
	taskHook := func(id string) func() {
		if id == "k_1234abcd" {
			return func() { clicked = id }
		}
		return nil
	}

	// 1. 验证 mdInlinePlainText 与 U+FFFC 占位对齐 + docFind（⌘F）在任务芯片前后与芯片内零错位
	src := "前置目标 k_1234abcd 后置目标"
	bs := parseMarkdown(src)
	mvPlain := mdView{size: 14, taskLink: taskHook}
	ins, links, hasLink := mvPlain.resolveInlineNodes(bs[0].inlines)
	if !hasLink {
		t.Fatal("expected taskLink resolved in paragraph")
	}
	gotPlain := mdInlinePlainText(ins, links, hasLink)
	wantPlain := "前置目标 \uFFFC 后置目标"
	if gotPlain != wantPlain {
		t.Fatalf("mdInlinePlainText = %q, want %q", gotPlain, wantPlain)
	}

	dfOuter := &docFind{open: true, query: "目标", cur: 1}
	dfChip := &docFind{open: true, query: "k_1234abcd", cur: 0}
	ttFind := newTester(func() {
		c := ui.Current()
		th := currentTheme(c)
		dfOuter.total = 0
		dfChip.total = 0
		ui.Column().Style(style.Width(style.Fill), style.Padding(16), style.Gap(8)).Children(func() {
			mdView{size: 14, theme: th, taskLink: taskHook, find: dfOuter, words: dfOuter.words()}.page(parseMarkdown(src))
			mdView{size: 14, theme: th, taskLink: taskHook, find: dfChip, words: dfChip.words()}.page(parseMarkdown(src))
		})
	}, 760, 220)
	settle(ttFind)
	if dfOuter.total != 2 {
		t.Fatalf("docFind around task chip counted %d matches, want 2", dfOuter.total)
	}
	if dfChip.total != 1 {
		t.Fatalf("docFind inside task chip counted %d matches, want 1", dfChip.total)
	}

	// 2. 验证表格内任务芯片的 cellLinksExtraWidth 与列宽测量补偿（同块切换 taskLink 亦自动重测）
	tableSrc := "| 任务号 | 说明 |\n| --- | --- |\n| k_1234abcd | 检查列宽 |"
	tblBlocks := parseMarkdown(tableSrc)
	if len(tblBlocks) != 1 || tblBlocks[0].kind != mdTable {
		t.Fatalf("expected single mdTable block, got %+v", tblBlocks)
	}
	var minNoTask, maxNoTask, minWithTask, maxWithTask float32
	withTask := false
	rev := ui.NewSignal[uint64](0)
	ttTbl := newTester(func() {
		c := ui.Current()
		th := currentTheme(c)
		ui.DynamicOn(rev.Get, func(_ uint64) {
			v := mdView{size: 14, theme: th}
			if withTask {
				v.taskLink = taskHook
			}
			ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
				v.page(tblBlocks)
			})
			if withTask {
				minWithTask = tblBlocks[0].size.min[0]
				maxWithTask = tblBlocks[0].size.max[0]
			} else {
				minNoTask = tblBlocks[0].size.min[0]
				maxNoTask = tblBlocks[0].size.max[0]
			}
		})
	}, 640, 200)
	settle(ttTbl)

	withTask = true
	rev.Set(1)
	settle(ttTbl)

	wantExtra := mdView{size: 14}.cellLinksExtraWidth([]mdResolvedLink{{kind: mdLinkTask}})
	if wantExtra <= 0 {
		t.Fatalf("cellLinksExtraWidth(mdLinkTask) = %.2f, want > 0", wantExtra)
	}
	if minWithTask <= minNoTask || maxWithTask <= maxNoTask {
		t.Fatalf("table column width did not compensate task chip: min %.2f->%.2f max %.2f->%.2f", minNoTask, minWithTask, maxNoTask, maxWithTask)
	}
	if err := ttTbl.Click("k_1234abcd"); err != nil {
		t.Fatalf("click task chip inside table cell: %v", err)
	}
	if clicked != "k_1234abcd" {
		t.Fatalf("table task chip click = %q, want k_1234abcd", clicked)
	}
}

func TestChatTaskClickNavigationLiveWorkerReportAndSessionFallback(t *testing.T) {
	wsDir := t.TempDir()
	reportPath := filepath.Join(wsDir, "task-report.md")
	if err := os.WriteFile(reportPath, []byte("# Report\nAll checks passed.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(wsDir, "worker-transcript.jsonl")
	if err := os.WriteFile(transcriptPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var showCalls []string
	_, cli := startFakeDaemon(t, map[string]rpc.Handler{
		"task.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Task string `json:"task"`
			}
			_ = json.Unmarshal(raw, &p)
			showCalls = append(showCalls, p.Task)
			switch p.Task {
			case "k_2222bbbb":
				return map[string]any{
					"id":          "k_2222bbbb",
					"title":       "带报告任务",
					"workspaceId": "w1",
					"status":      "done",
					"report":      reportPath,
				}, nil
			case "k_3333cccc":
				return map[string]any{
					"id":              "k_3333cccc",
					"title":           "历史会话任务",
					"workspaceId":     "w1",
					"agent":           "codex",
					"status":          "done",
					"nativeSessionId": "sess-hist-3333",
					"transcriptPath":  transcriptPath,
				}, nil
			case "k_4444dddd":
				return map[string]any{
					"id":          "k_4444dddd",
					"title":       "无报告无会话任务",
					"workspaceId": "w1",
					"status":      "done",
				}, nil
			default:
				return nil, os.ErrNotExist
			}
		},
	})

	a := previewApp(t)
	a.c = cli
	a.roles.loaded = true
	a.lark.loaded = true
	w := &a.workspaces[0]
	w.ID = "w1"
	w.Path = wsDir
	w.Terminals = []terminalInfo{
		{ID: "t-main", WorkspaceID: "w1", Agent: "claude", Title: "Main", Running: true, Dir: wsDir},
		{ID: "t-worker-live", WorkspaceID: "w1", Agent: "codex", Title: "LiveWorker", Running: true, Dir: wsDir},
	}
	a.tasks = []taskInfo{
		{ID: "k_1111aaaa", Title: "存活任务", Worker: "t-worker-live", Status: "running"},
		{ID: "k_2222bbbb", Title: "报告任务", Worker: "t-gone-2", Status: "done"},
		{ID: "k_3333cccc", Title: "历史任务", Worker: "t-gone-3", Status: "done"},
		{ID: "k_4444dddd", Title: "降级任务", Worker: "t-gone-4", Status: "done"},
	}
	a.indexWorkspaces()
	a.indexTasks()
	a.selected = "w1"
	a.activeTerm["w1"] = "t-main"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1100, 720)
	settle(tt)

	// 1) 存活 worker 终端：直接切到 worker 终端，不触发 task.show RPC
	a.openChatTaskByID("t-main", nil, "k_1111aaaa")
	settle(tt)
	if a.activeTerm["w1"] != "t-worker-live" {
		t.Fatalf("live worker jump failed: activeTerm=%q, want t-worker-live", a.activeTerm["w1"])
	}
	if len(showCalls) != 0 {
		t.Fatalf("live worker jump should not invoke task.show, got %v", showCalls)
	}

	// 2) 已结束且含 Report：异步调一次 task.show 并直接打开报告文件标签
	a.openChatTaskByID("t-main", nil, "k_2222bbbb")
	waitCard(t, a, tt, "report file tab opened", func() bool {
		v := a.files["w1"]
		return v != nil && slices.ContainsFunc(v.docs, func(d *fileDoc) bool { return d.path == reportPath })
	})
	if len(showCalls) != 1 || showCalls[0] != "k_2222bbbb" {
		t.Fatalf("expected single task.show for k_2222bbbb, got %v", showCalls)
	}

	// 3) 已结束无 Report 但含 NativeSessionID/TranscriptPath：打开历史会话标签
	a.openChatTaskByID("t-main", nil, "k_3333cccc")
	wantHistPath := historyDocPath(history.Session{Agent: "codex", ID: "sess-hist-3333", Path: transcriptPath})
	waitCard(t, a, tt, "history tab opened for ended worker", func() bool {
		v := a.files["w1"]
		return v != nil && slices.ContainsFunc(v.docs, func(d *fileDoc) bool { return d.path == wantHistPath })
	})

	// 4) 已结束且无 Report / 无会话字段（兼容未升级后端）：优雅展示本地化提示
	a.err = ""
	a.openChatTaskByID("t-main", nil, "k_4444dddd")
	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "graceful fallback notice shown", func() bool {
		return a.err == m.ChatTaskNoReportOrSession("k_4444dddd")
	})

	// 5) 验证活跃会话与历史会话的 taskLink 接入都能解析已知任务
	if open := a.chatMarkdownTaskLinkFor("t-main", nil)("k_1111aaaa"); open == nil {
		t.Fatal("active chat taskLink did not resolve k_1111aaaa")
	}
	if open := a.historyMarkdownTaskLink(nil)("k_1111aaaa"); open == nil {
		t.Fatal("history taskLink did not resolve k_1111aaaa")
	}
}

func TestChatTasksBarAndTodoBarMidTransitionNoDoubleGhost(t *testing.T) {
	m := locales.In("zh-Hans")
	a, cv, _ := setupFooterControlsApp(t, "claude", agent.StatusWorking, &rpc.SessionChatMeta{
		Agent:  "claude",
		Status: agent.StatusWorking,
	}, nil)
	cv.store.set(func(st *chatStoreState) {
		st.Todos = []history.TodoItem{
			{Content: "拆层门控", Status: "in_progress"},
			{Content: "补齐回归", Status: "pending"},
		}
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 1,
			Items: []rpc.SessionChatTask{
				{ID: "k_1122aabb", Kind: "worker", Status: "running", Command: "任务一"},
			},
		}
	})
	a.markCardViewDirty()

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			ui.Column().Style(style.Width(style.Fill), style.Padding(16), style.Gap(8)).Children(func() {
				a.chatTodoBar(c, "t1", cv)
				a.chatTasksBar(c, "t1", cv)
				ui.Text("below-bars-sentinel")
			})
		})
	}, 900, 480)
	settle(tt)

	// 1) 折叠态更新任务列表内容：推进 80ms 动效中间帧时外层 slot 不得出现双栏重影（底部哨兵 Y 与单栏一致且仅有 1 个关闭按钮）。
	belowCollapsed, ok := tt.Find("below-bars-sentinel")
	if !ok {
		t.Fatal("missing below-bars-sentinel")
	}
	taskDismissCollapsed, ok := tt.Find(m.ChatTasksDismiss())
	if !ok {
		t.Fatal("missing initial collapsed tasks dismiss button")
	}
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 2,
			Items: []rpc.SessionChatTask{
				{ID: "k_1122aabb", Kind: "worker", Status: "running", Command: "任务一"},
				{ID: "k_2233ccdd", Kind: "worker", Status: "running", Command: "任务二"},
			},
		}
	})
	a.markCardViewDirty()
	tt.Advance(80 * time.Millisecond)

	belowMidUpdate, ok := tt.Find("below-bars-sentinel")
	if !ok {
		t.Fatal("missing sentinel at 80ms mid-update")
	}
	if math.Abs(float64(belowMidUpdate.Y-belowCollapsed.Y)) > 1.5 {
		t.Fatalf("tasks bar double-ghost stacked during content update: collapsedY=%.2f mid80msY=%.2f", belowCollapsed.Y, belowMidUpdate.Y)
	}
	dismissCount := 0
	for _, txt := range tt.Texts() {
		if txt == m.ChatTasksDismiss() {
			dismissCount++
		}
	}
	if dismissCount != 1 {
		t.Fatalf("expected single tasks bar dismiss button at 80ms mid-update, got %d (texts=%v)", dismissCount, tt.Texts())
	}
	settle(tt)

	// 2) 展开后收起：80ms 中间帧顶栏位置保持原地不动，内层列表处于平滑折叠过渡，无外层双栏重影。
	if err := tt.Click(m.ChatTasksRunningSummary(2) + " · 任务一"); err != nil {
		t.Fatalf("expand tasks bar: %v", err)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	settle(tt)
	belowExpanded, _ := tt.Find("below-bars-sentinel")
	if belowExpanded.Y <= belowCollapsed.Y+16 {
		t.Fatalf("expected expanded tasks bar taller than collapsed: collapsed=%.2f expanded=%.2f", belowCollapsed.Y, belowExpanded.Y)
	}
	if err := tt.Click(m.ChatTasksRunningSummary(2) + " · 任务一"); err != nil {
		t.Fatalf("collapse tasks bar: %v", err)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Advance(80 * time.Millisecond)
	taskDismissMidCollapse, ok := tt.Find(m.ChatTasksDismiss())
	if !ok {
		t.Fatal("missing tasks dismiss button at 80ms mid-collapse")
	}
	if math.Abs(float64(taskDismissMidCollapse.Y-taskDismissCollapsed.Y)) > 1.5 {
		t.Fatalf("tasks header shifted during collapse (ghost bar above?): want %.2f got %.2f", taskDismissCollapsed.Y, taskDismissMidCollapse.Y)
	}
	belowMidCollapse, _ := tt.Find("below-bars-sentinel")
	if belowMidCollapse.Y >= belowExpanded.Y {
		t.Fatalf("expected list collapse animation shrinking height at 80ms: mid=%.2f expanded=%.2f", belowMidCollapse.Y, belowExpanded.Y)
	}
	settle(tt)

	// 2b) TodoBar 展开后收起同样在 80ms 中间帧保持单一顶栏不出现双栏重影。
	todoDismissCollapsed, ok := tt.Find(m.ChatTodoDismiss())
	if !ok {
		t.Fatal("missing initial todo dismiss button")
	}
	if err := tt.Click(m.ChatTodoProgress(0, 2)); err != nil {
		t.Fatalf("expand todo bar: %v", err)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	settle(tt)
	if err := tt.Click(m.ChatTodoProgress(0, 2)); err != nil {
		t.Fatalf("collapse todo bar: %v", err)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Advance(80 * time.Millisecond)
	todoDismissMidCollapse, ok := tt.Find(m.ChatTodoDismiss())
	if !ok {
		t.Fatal("missing todo dismiss button at 80ms mid-collapse")
	}
	if math.Abs(float64(todoDismissMidCollapse.Y-todoDismissCollapsed.Y)) > 1.5 {
		t.Fatalf("todo header shifted during collapse (ghost bar?): want %.2f got %.2f", todoDismissCollapsed.Y, todoDismissMidCollapse.Y)
	}
	settle(tt)

	// 3) 全部 worker 结束后新发消息进入 st.Sending 再回执清空：旧完成胶囊持久化关闭，不得反弹。
	endedAt := time.Now().Add(-5 * time.Second).UnixMilli()
	cv.store.set(func(st *chatStoreState) {
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 0,
			Items: []rpc.SessionChatTask{
				{ID: "k_1122aabb", Kind: "worker", Status: "completed", Command: "任务一", EndedAtMs: endedAt},
			},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	doneSummary := m.ChatTasksAllEnded(1) + " · 任务一"
	if !tt.HasText(doneSummary) {
		t.Fatalf("expected completed worker capsule visible before next turn, texts=%v", tt.Texts())
	}
	// 乐观发送进入 Sending，随后收到落盘回执清空 Sending（模拟排队/外部新发消息回执）
	cv.store.set(func(st *chatStoreState) {
		st.Sending = []chatSendingItem{{ID: "s1", Text: "下一轮问题"}}
	})
	a.markCardViewDirty()
	settle(tt)
	if tt.HasText(doneSummary) {
		t.Fatal("completed worker capsule should hide when new turn enters Sending")
	}
	cv.store.set(func(st *chatStoreState) {
		st.Sending = nil
	})
	a.markCardViewDirty()
	settle(tt)
	if tt.HasText(doneSummary) {
		t.Fatal("completed worker capsule must NOT bounce back after Sending clears")
	}

	// 4) 窄分屏深层缩进（Depth=4）下，带时间戳的后台任务行仍需为任务标题保留可读宽度。
	deepNow := time.Now()
	deepItems := []chatTaskItemView{
		{ID: "d4", Kind: "worker", Status: "running", Depth: 4, Command: "deep-narrow-readable-cmd", StartedAtMs: deepNow.UnixMilli()},
	}
	ttNarrow := newTester(func() {
		c := ui.Current()
		ui.DynamicOn(func() *ui.Theme { return currentTheme(c) }, func(th *ui.Theme) {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8)).Children(func() {
				chatTasksBarView(chatTasksBarConfig{
					RunningCount: 1,
					Items:        deepItems,
					Now:          deepNow,
					Collapsed:    false,
					Theme:        th,
					Msg:          &m,
				})
			})
		})
	}, 340, 240)
	settle(ttNarrow)
	rDeep, ok := ttNarrow.Find("deep-narrow-readable-cmd")
	if !ok || rDeep.W < 68 {
		t.Fatalf("deep depth=4 task command squeezed unreadable in 340pt split: ok=%v rect=%+v", ok, rDeep)
	}
}

func TestSetTextAreaTextAtEndIMECompositionGuard(t *testing.T) {
	textSig := ui.NewSignal("")
	var ta *ui.TextAreaElement
	tt := newTester(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
			in := ui.TextArea(textSig)
			in.Style(style.Width(320), style.Height(64))
			ta = in
		})
	}, 480, 160)
	settle(tt)

	ta.Focus()
	tt.Frame()
	tt.Compose("ceshi", 5)
	tt.Frame()
	if !ta.Composing() {
		t.Fatal("expected TextArea to enter IME composing state")
	}
	if got := textSig.Peek(); got != "" {
		t.Fatalf("uncommitted IME composition should not mutate textSig yet, got %q", got)
	}

	// textSig.Peek() == "" 与 next == "" 相等时，仍必须经 ReplaceText 清除未上屏预编辑串，不得误提交 "ceshi"。
	setTextAreaTextAtEnd(ta, textSig, "", true)
	tt.Frame()
	if ta.Composing() {
		t.Fatal("setTextAreaTextAtEnd did not clear IME composing state")
	}
	if got := textSig.Peek(); got != "" {
		t.Fatalf("uncommitted IME pinyin leaked into textSig: got %q, want empty", got)
	}
}

func TestChatTaskLateApplyTasksUpgradesMountedRow(t *testing.T) {
	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "codex",
			SessionID: "sess-late-task",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "请派发子任务"}}},
				{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "已派发任务 k_1234abcd 执行代码审查。"}}},
			},
			EndOffset: 20,
		}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.tasks = nil
	a.indexTasks()
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.DefaultSessionView = sessionViewChat
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t1", WorkspaceID: w.ID, Agent: "codex", Title: "Main", Running: true, Dir: w.Path, AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-late-task"}},
		{ID: "t-late", WorkspaceID: w.ID, Agent: "claude", Title: "LateWorker", Running: true, Dir: w.Path},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1100, 720)
	settle(tt)
	waitCard(t, a, tt, "assistant row rendered before task arrives", func() bool {
		return tt.HasText("已派发任务 k_1234abcd 执行代码审查。")
	})
	if _, hasChip := tt.Find("k_1234abcd"); hasChip {
		t.Fatal("unknown task k_1234abcd should stay plain text before applyTasks")
	}

	// task.list 随后拉回 k_1234abcd：无需切主题或改字号，已挂载消息行精准升格为可点击芯片。
	genBefore := a.taskIDsGen
	a.applyTasks([]taskInfo{
		{ID: "k_1234abcd", Title: "晚到任务", Worker: "t-late", Status: "running"},
	})
	settle(tt)
	if a.taskIDsGen != genBefore+1 {
		t.Fatalf("taskIDsGen = %d, want %d after new task ID added", a.taskIDsGen, genBefore+1)
	}
	if err := tt.Click("k_1234abcd"); err != nil {
		t.Fatalf("upgraded task chip should be clickable without theme toggle: %v", err)
	}
	settle(tt)
	if a.activeTerm[w.ID] != "t-late" {
		t.Fatalf("clicking upgraded task chip did not jump to t-late: activeTerm=%q", a.activeTerm[w.ID])
	}

	// 仅任务状态变更（ID 集合未变）不得递增 taskIDsGen，避免高频轮询触发对话流重绘。
	genAfterAdd := a.taskIDsGen
	a.applyTasks([]taskInfo{
		{ID: "k_1234abcd", Title: "晚到任务", Worker: "t-late", Status: "done"},
	})
	if a.taskIDsGen != genAfterAdd {
		t.Fatalf("status-only applyTasks bumped taskIDsGen: %d -> %d", genAfterAdd, a.taskIDsGen)
	}
}

func TestChatTaskClickGlobalHistoryBoardAndRemoteWorktree(t *testing.T) {
	mainDir := t.TempDir()
	wtDir := t.TempDir()
	reportInMain := filepath.Join(mainDir, ".posse", "tasks", "k_5555eeee", "report.md")
	if err := os.MkdirAll(filepath.Dir(reportInMain), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportInMain, []byte("# Remote Worktree Report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingReport := filepath.Join(mainDir, ".posse", "tasks", "k_6666ffff", "missing.md")

	var remoteStatCalls atomic.Int32
	var localMu sync.Mutex
	var localInvoked []string
	_, cli := startFakeDaemon(t, map[string]rpc.Handler{
		"task.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Task string `json:"task"`
			}
			_ = json.Unmarshal(raw, &p)
			switch p.Task {
			case "k_3333cccc":
				return map[string]any{
					"id":              "k_3333cccc",
					"title":           "历史看板任务",
					"workspaceId":     "w-main",
					"agent":           "codex",
					"status":          "done",
					"nativeSessionId": "sess-board-3333",
					"transcriptPath":  filepath.Join(mainDir, "board.jsonl"),
				}, nil
			case "k_5555eeee":
				return map[string]any{
					"id":          "k_5555eeee",
					"title":       "远端 worktree 报告任务",
					"workspaceId": "w-wt",
					"agent":       "codex",
					"status":      "done",
					"report":      reportInMain,
				}, nil
			case "k_6666ffff":
				return map[string]any{
					"id":              "k_6666ffff",
					"title":           "远端已删报告回退历史",
					"workspaceId":     "w-wt",
					"agent":           "codex",
					"status":          "done",
					"report":          missingReport,
					"nativeSessionId": "sess-fallback-6666",
					"transcriptPath":  filepath.Join(mainDir, "fallback.jsonl"),
				}, nil
			default:
				return nil, os.ErrNotExist
			}
		},
		"files.stat": func(ctx context.Context, raw json.RawMessage) (any, error) {
			remoteStatCalls.Add(1)
			var p rpc.FilePathsParams
			_ = json.Unmarshal(raw, &p)
			out := make([]rpc.FileStatResult, len(p.Paths))
			for i, path := range p.Paths {
				if path == reportInMain {
					out[i] = rpc.FileStatResult{Path: path, Stamp: files.Stamp{Size: 24, Mode: 0o644}}
				} else {
					out[i] = rpc.FileStatResult{Path: path, Error: rpc.Errorf(rpc.CodeNotFound, "not found")}
				}
			}
			return out, nil
		},
	})

	a := previewApp(t)
	a.c = cli
	a.roles.loaded = true
	a.lark.loaded = true
	a.workspaces = []workspace{
		{ID: "w-main", Name: "MainRepo", Path: mainDir, Terminals: []terminalInfo{{ID: "t-main", WorkspaceID: "w-main", Running: true, Dir: mainDir}}},
		{ID: "w-wt", Name: "Worktree", Path: wtDir, Terminals: []terminalInfo{{ID: "t-wt", WorkspaceID: "w-wt", Running: true, Dir: wtDir}}},
	}
	a.indexWorkspaces()
	a.tasks = []taskInfo{
		{ID: "k_3333cccc", Title: "历史看板任务", Worker: "t-gone-3", Status: "done"},
		{ID: "k_5555eeee", Title: "远端 worktree 报告任务", Worker: "t-gone-5", Status: "done"},
		{ID: "k_6666ffff", Title: "远端已删报告回退历史", Worker: "t-gone-6", Status: "done"},
	}
	a.indexTasks()

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1100, 720)
	settle(tt)

	// 1) 全局历史看板（a.selected == historyBoardID）点击无报告任务：直接在历史看板内打开会话，不静默写后台工作区标签。
	a.selected = historyBoardID
	a.history.visible = true
	a.openChatTaskByID("", nil, "k_3333cccc")
	wantBoardSel := sessionKey(history.Session{Agent: "codex", ID: "sess-board-3333", Path: filepath.Join(mainDir, "board.jsonl")})
	waitCard(t, a, tt, "history board opened session directly", func() bool {
		return a.selected == historyBoardID && a.history.sel == wantBoardSel
	})
	if v := a.files["w-main"]; v != nil && len(v.docs) > 0 {
		t.Fatalf("history board jump should not open silent tab in w-main: %+v", v.docs)
	}

	// 2) 远端主机（a.remoteHost() == true）下，--worktree 子任务报告写回主仓 w-main：
	// 不因 w-wt 非空短路，跨工作区自动聚焦 w-main 并打开报告标签。
	a.viewID = "remote-mac"
	a.selected = "w-wt"
	a.activeTerm["w-wt"] = "t-wt"
	a.openChatTaskByID("t-wt", nil, "k_5555eeee")
	waitCard(t, a, tt, "remote worktree report focused w-main and opened", func() bool {
		v := a.files["w-main"]
		return a.selected == "w-main" && v != nil && slices.ContainsFunc(v.docs, func(d *fileDoc) bool { return d.path == reportInMain })
	})
	if remoteStatCalls.Load() == 0 {
		t.Fatal("expected remote report flow to verify existence via files.stat")
	}

	// 3) 远端报告已被删除（files.stat 返回 NotFound）：自动回退打开历史会话标签，不被失效报告阻断。
	a.selected = "w-wt"
	a.openChatTaskByID("t-wt", nil, "k_6666ffff")
	wantFallbackPath := historyDocPath(history.Session{Agent: "codex", ID: "sess-fallback-6666", Path: filepath.Join(mainDir, "fallback.jsonl")})
	waitCard(t, a, tt, "remote missing report fell back to history tab", func() bool {
		v := a.files["w-wt"]
		return v != nil && slices.ContainsFunc(v.docs, func(d *fileDoc) bool { return d.path == wantFallbackPath })
	})

	// 4) 解耦验证：即使处于 remoteHost()，通过 openChatTaskWith 显式注入本机 Invoke 与 LocalFS=true 即可完全隔离远端路由。
	a.selected = "w-main"
	a.files["w-main"].docs = nil
	a.openChatTaskWith("k_5555eeee", chatTaskOpenOptions{
		TermID:  "t-main",
		LocalFS: true,
		Invoke: func(_ context.Context, method string, _ any, out any) error {
			localMu.Lock()
			localInvoked = append(localInvoked, method)
			localMu.Unlock()
			raw, _ := json.Marshal(chatTaskShowDetail{
				ID:          "k_5555eeee",
				WorkspaceID: "w-main",
				Report:      reportInMain,
			})
			return json.Unmarshal(raw, out)
		},
		Update: func(fn func()) { a.update(fn) },
	})
	waitCard(t, a, tt, "decoupled local task open succeeded under remoteHost", func() bool {
		localMu.Lock()
		called := len(localInvoked) == 1 && localInvoked[0] == "task.show"
		localMu.Unlock()
		v := a.files["w-main"]
		return called && v != nil && slices.ContainsFunc(v.docs, func(d *fileDoc) bool { return d.path == reportInMain })
	})

	// 5) 宽表格放大浮层透传 taskLink：点击放大浮层内的任务芯片同样触发回调。
	var previewClicked string
	tbl := parseMarkdown("| 任务 | 说明 |\n| --- | --- |\n| **k_5555eeee** | 宽表放大校验 |")
	mv := a.withMDPreviewHooks(mdView{
		size: 14,
		taskLink: func(id string) func() {
			if id == "k_5555eeee" {
				return func() { previewClicked = id }
			}
			return nil
		},
	}, "t-main", nil)
	mv.openTable(tbl[0])
	settle(tt)
	if err := tt.Click("k_5555eeee"); err != nil {
		t.Fatalf("click task chip inside widened mdPreviewTable dialog: %v", err)
	}
	if previewClicked != "k_5555eeee" {
		t.Fatalf("previewClicked = %q, want k_5555eeee", previewClicked)
	}
}
