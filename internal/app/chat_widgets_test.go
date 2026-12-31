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
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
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
					rev    uint64
					theme  *ui.Theme
					locale string
				}
				ui.DynamicOn(func() viewKey {
					return viewKey{
						rev:    revSig.Get(),
						theme:  currentTheme(c),
						locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
					}
				}, func(k viewKey) {
					msg := locales.In(k.locale)
					ui.Column().Style(style.Width(style.Fill), style.Padding(16), style.Gap(12)).Children(func() {
						// 1. 圆形 ↑ 与红方块 ■ 动作组
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							chatCircleActionButtons(chatCircleActionButtonsConfig{
								Working:  working,
								CanWrite: true,
								HasInput: hasInput,
								Msg:      &msg,
								OnStop:   func() { stopCount++ },
								OnSubmit: func() { submitCount++ },
							})
						})

						// 2. 行内「正在处理」状态条
						chatInlineWorkingStrip(chatInlineWorkingConfig{
							Status:     agent.StatusWorking,
							StatusLine: func() string { return "正在执行单测" },
							Theme:      k.theme,
							Msg:        &msg,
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
							Collapsed: todoCollapsed,
							MaxWidth:  720,
							Theme:     k.theme,
							Msg:       &msg,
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

	// 10) 切换深浅色主题并校验共享原语零未追踪 reactive read（仅允许样式底座已由外层订阅的主题/减动效辅助读取）
	tt.SetDark(true)
	settle(tt)
	tt.SetDark(false)
	settle(tt)
	for _, loc := range tt.Untracked() {
		if !strings.Contains(loc, "app_signal.go:") {
			t.Fatalf("chat_widgets primitives produced untracked reactive read: %s", loc)
		}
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
			src:       "见 https://example.com/tasks/k_1234abcd 和 `https://example.com/?t=k_1234abcd` 与 `www.example.com/k_1234abcd` 与 `mailto:k_1234abcd@example.com`",
			wantTasks: nil,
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
