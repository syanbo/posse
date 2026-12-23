package app

import (
	"slices"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/store"
)

// TestBotUnreadClearedInSidebarAfterDiscDirtyDetailLoad 验证点开有未读的机器人会话、
// 仅收到局部 discussion.show（走 markDiscDirty 而非 markDirty）后，侧栏未读数字立即归零且无 WriteInOwnedScope 违规。
func TestBotUnreadClearedInSidebarAfterDiscDirtyDetailLoad(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.focused.Store(true)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "bot_1", Name: "小助手", Agent: "claude"}}
	sum := discSummary{
		Key:       "fp/bot_1",
		Title:     "小助手",
		BotID:     "bot_1",
		Status:    "active",
		MsgSeq:    5,
		Changed:   5,
		CreatedAt: time.Now(),
		Last:      &discMessage{ID: "m5", Seq: 5, Kind: "reply", AuthorName: "小助手", Body: "已处理完毕", CreatedAt: time.Now()},
	}
	a.disc.list = []discSummary{sum}
	a.discLoaded = true
	a.state.DiscRead = map[string]int64{"fp/bot_1": 2}
	a.selected = a.workspaces[0].ID
	*a.groupChatsOpenPtr() = true
	*a.botTreeOpenPtr("bot_1") = true

	tt := newPreviewTester(a, true)
	if !slices.Contains(tt.Texts(), "3") {
		t.Fatalf("expected unread badge '3' in sidebar before opening bot chat; texts=%v", tt.Texts())
	}

	// 点击侧栏打开机器人会话，此时详情尚未到达
	a.openDiscTab("fp/bot_1")
	settle(tt)
	ownedBefore := len(tt.OwnedWrites())

	// 模拟后台轮询只返回 discussion.show（list 未变化，applyDiscussions 仅走 markDiscDirty）
	v := discView{
		Discussion: sum,
		Messages: []discMessage{
			{ID: "m5", Seq: 5, Kind: "reply", AuthorName: "小助手", Body: "已处理完毕", CreatedAt: time.Now()},
		},
		Live: map[string]string{},
	}
	a.applyDiscussions(&discPoll{view: &v, key: "fp/bot_1", since: 0, gen: a.discGen()})
	settle(tt)

	if got := a.state.DiscRead["fp/bot_1"]; got != 5 {
		t.Fatalf("DiscRead[fp/bot_1] = %d, want 5", got)
	}
	if _, unread := a.discCounts(); unread != 0 {
		t.Fatalf("discCounts unread = %d, want 0", unread)
	}
	if slices.Contains(tt.Texts(), "3") {
		t.Fatalf("stale unread count '3' remained in sidebar after markDiscRead; texts=%v", tt.Texts())
	}
	if delta := tt.OwnedWrites()[ownedBefore:]; len(delta) != 0 {
		t.Fatalf("unexpected reactive owned writes during markDiscRead: %v", delta)
	}
}

// TestBotUnreadClearedOnClickWhenOnSubTabOrScrolledUp 验证停在子 Tab 或滚离底部时，
// 点击侧栏有未读的机器人会话行会切回主「对话」Tab / 滚回最新底部并消除未读。
func TestBotUnreadClearedOnClickWhenOnSubTabOrScrolledUp(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.focused.Store(true)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "bot_1", Name: "小助手", Agent: "claude"}}
	sum := discSummary{
		Key:       "fp/bot_1",
		Title:     "排障会话",
		BotID:     "bot_1",
		Status:    "active",
		MsgSeq:    4,
		Changed:   4,
		CreatedAt: time.Now(),
		Last:      &discMessage{ID: "m4", Seq: 4, Kind: "reply", AuthorName: "小助手", Body: "新回复", CreatedAt: time.Now()},
	}
	a.disc.list = []discSummary{sum}
	a.discLoaded = true
	a.state.DiscRead = map[string]int64{"fp/bot_1": 2}
	a.disc.details = map[string]*discDetail{
		"fp/bot_1": {
			key:  "fp/bot_1",
			info: sum,
			msgs: []discMessage{
				{ID: "m4", Seq: 4, Kind: "reply", AuthorName: "小助手", Body: "新回复", CreatedAt: time.Now()},
			},
			execs:  map[string]discExec{},
			md:     map[string][]mdBlock{},
			follow: true,
		},
	}

	// 场景 1：已在当前会话但停留在终端子 Tab，此时有未读 → 点击侧栏行应切回主「对话」Tab 并消未读
	a.selected = discTabKey("fp/bot_1")
	a.disc.sel = "fp/bot_1"
	a.disc.d = a.disc.details["fp/bot_1"]
	*a.groupChatsOpenPtr() = true
	*a.botTreeOpenPtr("bot_1") = true
	st := a.discTabsFor("fp/bot_1")
	st.tabs = []discSubTab{{key: discTermTabKey("t_bot"), termID: "t_bot", wsID: a.workspaces[0].ID}}
	st.active = discTermTabKey("t_bot")

	tt := newPreviewTester(a, true)
	a.openDiscTab("fp/bot_1")
	settle(tt)
	if st.active != "" {
		t.Fatalf("expected active tab reset to main chat when unread exists, got %q", st.active)
	}
	if a.state.DiscRead["fp/bot_1"] != 4 {
		t.Fatalf("DiscRead = %d, want 4", a.state.DiscRead["fp/bot_1"])
	}

	// 场景 2：在主对话 Tab 向上滚离底部并来了新消息 → 点击侧栏行应滚回底部并消未读
	d := a.disc.d
	d.follow = false
	d.listReady = true
	sum.MsgSeq = 6
	sum.Last = &discMessage{ID: "m6", Seq: 6, Kind: "reply", AuthorName: "小助手", Body: "最新消息", CreatedAt: time.Now()}
	a.disc.list[0] = sum
	d.info = sum
	d.msgs = append(d.msgs, *sum.Last)

	a.openDiscTab("fp/bot_1")
	settle(tt)
	if !d.follow {
		t.Fatal("expected clicking sidebar row to restore follow at bottom")
	}
	if a.state.DiscRead["fp/bot_1"] != 6 {
		t.Fatalf("DiscRead after scroll-back click = %d, want 6", a.state.DiscRead["fp/bot_1"])
	}

	// 场景 3：从工作区切回一个上次停在子 Tab 的会话 → 默认回到主「对话」Tab
	st.active = discTermTabKey("t_bot")
	a.selected = a.workspaces[0].ID
	a.openDiscTab("fp/bot_1")
	if st.active != "" {
		t.Fatalf("expected switching from workspace to return to main chat tab, got %q", st.active)
	}
}

// TestBotUnreadRecheckOnWindowFocus 验证失焦期间到达的机器人未读在窗口重新聚焦时立刻复检清除，
// 且无未读时 recheckFocusedRead 不触发无谓全量重绘。
func TestBotUnreadRecheckOnWindowFocus(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.focused.Store(false)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "bot_1", Name: "小助手", Agent: "claude"}}
	sum := discSummary{
		Key:       "fp/bot_1",
		Title:     "小助手",
		BotID:     "bot_1",
		Status:    "active",
		MsgSeq:    6,
		Changed:   6,
		CreatedAt: time.Now(),
		Last:      &discMessage{ID: "m6", Seq: 6, Kind: "reply", AuthorName: "小助手", Body: "完成", CreatedAt: time.Now()},
	}
	a.disc.list = []discSummary{sum}
	a.discLoaded = true
	a.state.DiscRead = map[string]int64{"fp/bot_1": 4}
	a.disc.d = &discDetail{
		key:    "fp/bot_1",
		info:   sum,
		msgs:   []discMessage{*sum.Last},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	a.disc.sel = "fp/bot_1"
	a.selected = discTabKey("fp/bot_1")

	tt := newPreviewTester(a, true)
	if a.state.DiscRead["fp/bot_1"] != 4 {
		t.Fatalf("unfocused window should not mark read: got %d", a.state.DiscRead["fp/bot_1"])
	}

	// 切回窗口焦点：立刻推进已读并刷新侧栏
	a.focused.Store(true)
	a.recheckFocusedRead()
	settle(tt)
	if a.state.DiscRead["fp/bot_1"] != 6 {
		t.Fatalf("DiscRead after refocus = %d, want 6", a.state.DiscRead["fp/bot_1"])
	}

	// 再次切回窗口且已无未读：零重建（frameSeq 不变）
	before := a.frameSeq
	a.recheckFocusedRead()
	tt.Frame()
	if a.frameSeq != before {
		t.Fatalf("recheckFocusedRead without unread triggered unnecessary rebuild: frameSeq %d -> %d", before, a.frameSeq)
	}
}

// TestHiddenDiscWorkerExcludedFromBadgeNoticeSidebarAndViewing 验证未固定的机器人后台 worker：
// 1. 不计入 Dock 角标与侧栏会话列表（固定后恢复计入）；
// 2. 不触发桌面「已完成」终端通知；
// 3. activeViewedTerminal 覆盖内嵌终端子 Tab 并在切走后清零 a.viewing。
func TestHiddenDiscWorkerExcludedFromBadgeNoticeSidebarAndViewing(t *testing.T) {
	st := func(s string) *agentState { return &agentState{Status: s} }
	a := &app{lastStatus: map[string]string{}}
	a.focused.Store(true)
	hiddenUnread := terminalInfo{
		ID: "t_bot_unread", Agent: "claude", Running: true, Unread: true,
		DiscussionID: "fp/bot_1", AgentState: st(agent.StatusIdle),
	}
	hiddenWaiting := terminalInfo{
		ID: "t_bot_wait", Agent: "codex", Running: true,
		DiscussionID: "fp/bot_1", AgentState: st(agent.StatusWaiting),
	}
	pinnedBot := terminalInfo{
		ID: "t_bot_pinned", Agent: "claude", Running: true, Unread: true, Pinned: true,
		DiscussionID: "fp/bot_1", AgentState: st(agent.StatusIdle),
	}
	regular := terminalInfo{
		ID: "t_reg", Agent: "claude", Running: true, Unread: true,
		AgentState: st(agent.StatusIdle),
	}
	a.workspaces = []workspace{{
		ID:        "w1",
		Terminals: []terminalInfo{hiddenUnread, hiddenWaiting, pinnedBot, regular},
	}}

	// Dock 角标只统计 regular + pinnedBot，排除未固定机器人后台 worker
	if got := a.badgeCount(); got != 2 {
		t.Fatalf("badgeCount = %d, want 2 (regular + pinned bot worker)", got)
	}
	// sidebarSessions 同样排除未固定机器人后台 worker，消除空工作区幽灵展开箭头
	if got := sidebarSessions(a.workspaces[0].Terminals); len(got) != 2 {
		t.Fatalf("sidebarSessions len = %d, want 2", len(got))
	}

	// noticeStatus 对未固定机器人后台 worker 抑制「已完成」通知（a.win == nil 时若未抑制会在通知或焦点处触发异常）
	a.lastStatus[hiddenUnread.ID] = agent.StatusWorking
	a.noticeStatus(a.workspaces[0], hiddenUnread)
	if a.lastStatus[hiddenUnread.ID] != agent.StatusIdle {
		t.Fatalf("lastStatus = %q, want idle", a.lastStatus[hiddenUnread.ID])
	}

	// activeViewedTerminal 在机器人终端子 Tab 返回对应终端，切回主「对话」Tab 或日程板后返回 nil 并清 a.viewing
	a.selected = discTabKey("fp/bot_1")
	tabState := a.discTabsFor("fp/bot_1")
	tabState.tabs = []discSubTab{{key: discTermTabKey("t_bot_pinned"), termID: "t_bot_pinned", wsID: "w1"}}
	tabState.active = discTermTabKey("t_bot_pinned")
	a.seenFor = "t_bot_pinned" // 阻止无 daemon 环境下真发 RPC
	cur := a.activeViewedTerminal()
	if cur == nil || cur.ID != "t_bot_pinned" {
		t.Fatalf("activeViewedTerminal in disc term subtab = %+v, want t_bot_pinned", cur)
	}
	a.markRead(cur)
	if a.viewing != "t_bot_pinned" {
		t.Fatalf("viewing = %q, want t_bot_pinned", a.viewing)
	}
	tabState.active = ""
	if got := a.activeViewedTerminal(); got != nil {
		t.Fatalf("activeViewedTerminal on chat tab = %+v, want nil", got)
	}
	a.markRead(a.activeViewedTerminal())
	if a.viewing != "" {
		t.Fatalf("viewing leaked after leaving disc term subtab: %q", a.viewing)
	}
}

// TestDiscCountsExcludesDeletedBotDirectChatAndCountsRequests 验证 discCounts 在机器人列表加载后
// 跳过已删除机器人的不可见非飞书直聊，保留孤儿飞书会话，并同步统计 Requests。
func TestDiscCountsExcludesDeletedBotDirectChatAndCountsRequests(t *testing.T) {
	a := &app{}
	alive := discSummary{
		Key: "fp/alive", BotID: "bot_alive", Status: "active", MsgSeq: 3, Requests: 1,
		Last: &discMessage{Kind: "reply", Seq: 3},
	}
	deleted := discSummary{
		Key: "fp/deleted", BotID: "bot_deleted", Status: "active", MsgSeq: 5, Questions: 2,
		Last: &discMessage{Kind: "reply", Seq: 5},
	}
	orphanLark := discSummary{
		Key: "fp/lark_orphan", BotID: "bot_deleted", Lark: true, Status: "active", MsgSeq: 2,
		Last: &discMessage{Kind: "reply", Seq: 2},
	}
	a.disc.list = []discSummary{alive, deleted, orphanLark}

	// roles 未加载完成前不误过滤
	q, u := a.discCounts()
	if q != 3 || u != 3 {
		t.Fatalf("before roles loaded: discCounts = (%d, %d), want (3, 3)", q, u)
	}

	// roles 加载完成后跳过已删除机器人的不可见非飞书直聊，保留存活机器人与可见孤儿飞书会话
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "bot_alive", Name: "活着"}}
	q, u = a.discCounts()
	if q != 1 || u != 2 {
		t.Fatalf("after roles loaded: discCounts = (%d, %d), want (1, 2)", q, u)
	}

	// 单机器人折叠态统计同步计入 Requests
	st := a.computeBotSidebarStats([]discSummary{alive}, nil)
	if st.questions != 1 || st.unread != 3 {
		t.Fatalf("computeBotSidebarStats = %+v, want questions=1 unread=3", st)
	}
}

// TestDiscLatestSeqAndMergePreservesFollow 验证空消息列表但 MsgSeq > 0 可推进已读，
// 且处于底部跟随态的 merge 收到新消息时保持 pendingScrollEnd。
func TestDiscLatestSeqAndMergePreservesFollow(t *testing.T) {
	d := &discDetail{
		key:    "fp/empty",
		info:   discSummary{Key: "fp/empty", MsgSeq: 7, Rev: 1},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	if got := discLatestSeq(d); got != 7 {
		t.Fatalf("discLatestSeq with empty msgs = %d, want 7", got)
	}
	d.merge(discView{
		Discussion: discSummary{Key: "fp/empty", MsgSeq: 8, Rev: 2},
		Delta:      true,
		Messages:   []discMessage{{ID: "m8", Seq: 8, Kind: "reply", Body: "长回复"}},
	})
	if !d.pendingScrollEnd {
		t.Fatal("expected merge in follow mode to keep pendingScrollEnd=true")
	}
}

// TestBotUnreadCoveredPanelClearedWhenWidened 验证窄窗下右侧详情栏叠层盖住聊天区时不误标已读
// （含 recheckFocusedRead），将窗口拉宽露出聊天区后 ui.Watch 自动感知可见性变化并消除未读。
func TestBotUnreadCoveredPanelClearedWhenWidened(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.focused.Store(true)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "bot_1", Name: "小助手", Agent: "claude"}}
	sum := discSummary{
		Key:       "fp/bot_1",
		Title:     "窄窗会话",
		BotID:     "bot_1",
		Status:    "active",
		MsgSeq:    5,
		Changed:   5,
		CreatedAt: time.Now(),
		Last:      &discMessage{ID: "m5", Seq: 5, Kind: "reply", AuthorName: "小助手", Body: "短消息", CreatedAt: time.Now()},
	}
	a.disc.list = []discSummary{sum}
	a.discLoaded = true
	a.state.DiscRead = map[string]int64{"fp/bot_1": 2}
	a.disc.d = &discDetail{
		key:    "fp/bot_1",
		info:   sum,
		msgs:   []discMessage{*sum.Last},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	a.disc.sel = "fp/bot_1"
	a.selected = discTabKey("fp/bot_1")
	a.disc.panel = true

	// 窄窗（右侧详情栏全宽覆盖聊天区）：不应提前标已读
	tt := newPreviewTesterSize(a, true, 820, 700)
	if a.state.DiscRead["fp/bot_1"] != 2 {
		t.Fatalf("narrow covered chat unexpectedly marked read: %d", a.state.DiscRead["fp/bot_1"])
	}
	a.recheckFocusedRead()
	settle(tt)
	if a.state.DiscRead["fp/bot_1"] != 2 {
		t.Fatalf("recheckFocusedRead marked covered chat read: %d", a.state.DiscRead["fp/bot_1"])
	}

	// 拉宽窗口露出聊天区：ui.Watch 订阅 metrics().covered 变化后自动推进已读
	tt.Resize(1400, 760)
	settle(tt)
	if got := a.state.DiscRead["fp/bot_1"]; got != 5 {
		t.Fatalf("DiscRead after widening window = %d, want 5", got)
	}
}
