package lark

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"posse/internal/store"
)

// commandExtHost 在 fakeHost 基础上实现所有飞书扩展指令接口，用于单测全覆盖。
type commandExtHost struct {
	*fakeHost

	botRefs      []BotRef
	models       []ModelRef
	memberModels map[string][2]string
	lastSwitch   string
	compactCalls []string
	compactErr   error
	statusExtras StatusExtras
	runningTasks []RunningTaskRef
	queuedItems  []QueuedExecRef
	clearedCount int
	latestExecID string
	latestState  string
	latestFound  bool
	overrides    map[string]*ChatOverride
	mutateCalls  int
}

func newCommandExtHost() *commandExtHost {
	return &commandExtHost{
		fakeHost:     newFakeHost(),
		memberModels: map[string][2]string{},
		overrides:    map[string]*ChatOverride{},
	}
}

func (h *commandExtHost) BotRefs() []BotRef { return h.botRefs }

func (h *commandExtHost) BotNames() []string {
	out := make([]string, 0, len(h.botRefs))
	for _, b := range h.botRefs {
		out = append(out, b.Name)
	}
	return out
}

func (h *commandExtHost) ResolveBot(sel string) (string, string, error) {
	for _, b := range h.botRefs {
		if b.ID == sel || b.Name == sel {
			return b.ID, b.Name, nil
		}
	}
	return "", "", errors.New("bot not found")
}

func (h *commandExtHost) MutateChatOverride(botID, chatID string, mutate func(*ChatOverride)) (BotConfig, error) {
	h.mutateCalls++
	ov := h.overrides[chatID]
	if ov == nil {
		ov = &ChatOverride{ChatID: chatID}
		h.overrides[chatID] = ov
	}
	mutate(ov)
	return BotConfig{ID: botID}, nil
}

func (h *commandExtHost) MemberModel(memberID string) (string, string, bool) {
	v, ok := h.memberModels[memberID]
	return v[0], v[1], ok
}

func (h *commandExtHost) ListAgentModels(_ context.Context, _ string) []ModelRef {
	return h.models
}

func (h *commandExtHost) SwitchModel(b store.LarkBinding, model, effort string, effortOnly bool) (string, string, error) {
	cur := h.memberModels[b.MemberID]
	if effortOnly {
		model = cur[0]
	}
	h.memberModels[b.MemberID] = [2]string{model, effort}
	h.lastSwitch = model + "|" + effort
	return model, effort, nil
}

func (h *commandExtHost) CompactSession(_ store.LarkBinding, instructions string) error {
	if h.compactErr != nil {
		return h.compactErr
	}
	h.compactCalls = append(h.compactCalls, instructions)
	return nil
}

func (h *commandExtHost) StatusExtras(_ store.LarkBinding) StatusExtras {
	return h.statusExtras
}

func (h *commandExtHost) RunningTasksForDiscussion(_ string) []RunningTaskRef {
	return h.runningTasks
}

func (h *commandExtHost) StopRunningTasksForBinding(_ store.LarkBinding, _, _ string) (int, error) {
	n := len(h.runningTasks)
	h.runningTasks = nil
	return n, nil
}

func (h *commandExtHost) QueuedExecutions(_ store.LarkBinding) []QueuedExecRef {
	return h.queuedItems
}

func (h *commandExtHost) ClearQueuedExecutions(_ store.LarkBinding) (int, error) {
	n := len(h.queuedItems)
	h.clearedCount += n
	h.queuedItems = nil
	return n, nil
}

func (h *commandExtHost) LatestExecutionForMember(_, _ string) (string, string, bool) {
	return h.latestExecID, h.latestState, h.latestFound
}

func (h *commandExtHost) RetryExecution(execID string) (string, error) {
	newID, err := h.fakeHost.RetryExecution(execID)
	if err == nil && newID != "" {
		h.mu.Lock()
		h.execSnaps[newID] = ExecSnap{ID: newID, Discussion: "self/d_ops", Agent: "claude", Workspace: "Works/main", State: store.ExecQueued}
		h.mu.Unlock()
	}
	return newID, err
}

func TestHelpDynamicPermissionsAndContext(t *testing.T) {
	fc := &fakeClient{}
	fh := newCommandExtHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_member"},
		Chats: []ChatOverride{
			{ChatID: "oc_managed", TargetBotID: "role_mark", TriggerPolicy: TriggerAllowlist, AllowedUsers: []string{"ou_member"}},
			{ChatID: "oc_plain", TriggerPolicy: TriggerAllowlist, AllowedUsers: []string{"ou_member"}},
		},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. Owner 在托管给全局机器人的群里：显示管理组，隐藏 /agent，显示 /mention
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_h1", ChatID: "oc_managed", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /help", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, "/compact") || !strings.Contains(last, "/model") || !strings.Contains(last, "/mention") || strings.Contains(last, "`/agent [name]`") {
		t.Fatalf("owner managed group /help unexpected: %s", last)
	}

	// 2. Owner 在未托管群里：显示 /agent
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_h2", ChatID: "oc_plain", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /help", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last = fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, "`/agent [name]`") {
		t.Fatalf("owner plain group /help should include /agent: %s", last)
	}

	// 3. Owner 私聊：隐藏 /mention
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_h3", ChatID: "oc_p2p", ChatType: "p2p",
		SenderID: "ou_owner", Content: "/help",
	})
	last = fc.sent[len(fc.sent)-1].cardJSON
	if strings.Contains(last, "/mention") {
		t.Fatalf("p2p /help must not include /mention: %s", last)
	}

	// 4. 有触发权的普通成员：只看常用指令，不含管理指令
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_h4", ChatID: "oc_plain", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /help", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last = fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, "/stop") || !strings.Contains(last, "/tasks") || !strings.Contains(last, "/retry") || !strings.Contains(last, "/queue") {
		t.Fatalf("authorized member /help missing common commands: %s", last)
	}
	if strings.Contains(last, "/compact") || strings.Contains(last, "/bot") || strings.Contains(last, "/new") {
		t.Fatalf("authorized member /help must not expose admin commands: %s", last)
	}
}

func TestStatusExtrasAndMentionAllowlistProtection(t *testing.T) {
	fc := &fakeClient{}
	fh := newCommandExtHost()
	pct := 42
	fh.statusExtras = StatusExtras{ContextPct: &pct, QueuedCount: 2, RunningTasks: 1}
	fh.bindings[fh.bkey("b1", "oc_triage")] = store.LarkBinding{
		BotID: "b1", ChatID: "oc_triage", ChatType: "group",
		DiscussionKey: "self/d_triage", MemberID: "m_1", Agent: "antigravity", WorkspaceID: "w_1",
	}
	fh.memberModels["m_1"] = [2]string{"gemini-4-neon", "high"}
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerGroup,
		Chats: []ChatOverride{
			{
				ChatID:             "oc_triage",
				NoMention:          true,
				NoMentionPolicy:    NoMentionAllowlist,
				NoMentionAllowlist: []string{"cli_base_bot"},
			},
			{ChatID: "oc_no_al"},
		},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. /status 展示白名单免 @、上下文 42%、队列 2、子任务 1
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_s1", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /status", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last := fc.sent[len(fc.sent)-1].cardJSON
	for _, want := range []string{tr("Allowlist (no @)"), "42%", "2 " + tr("queued"), "1 " + tr("running")} {
		if !strings.Contains(last, want) {
			t.Fatalf("/status missing %q: %s", want, last)
		}
	}

	// 2. /mention off 保留白名单并给切回提示
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_m1", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /mention off", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last = fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, "/mention allowlist") {
		t.Fatalf("/mention off on allowlist group should tip /mention allowlist: %s", last)
	}
	if ov := fh.overrides["oc_triage"]; ov == nil || ov.NoMentionPolicy != NoMentionAll {
		t.Fatalf("expected NoMentionAll, got %+v", ov)
	}

	// 3. /mention allowlist 切回白名单免 @；无白名单群拒绝切换
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_m2", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /mention allowlist", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if ov := fh.overrides["oc_triage"]; ov == nil || ov.NoMentionPolicy != NoMentionAllowlist {
		t.Fatalf("expected NoMentionAllowlist restored, got %+v", ov)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_m3", ChatID: "oc_no_al", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /mention allowlist", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last = fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, tr("No no-mention allowlist configured for this group; add entries in Posse first.")) {
		t.Fatalf("group without allowlist should reject /mention allowlist: %s", last)
	}
}

func TestBotPickerAndModelCommands(t *testing.T) {
	fc := &fakeClient{}
	fh := newCommandExtHost()
	fh.botRefs = []BotRef{
		{ID: "role_mark", Name: "猎荒者 · 马克"},
		{ID: "bot_feixue", Name: "猎荒者 · 飞雪"},
	}
	fh.models = []ModelRef{
		{ID: "gemini-4-neon", Label: "Gemini Neon", Efforts: []string{"low", "medium", "high"}, Default: true},
		{ID: "gemini-4-carbon", Label: "Gemini Carbon", Efforts: []string{"low", "medium", "high"}},
	}
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerGroup,
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. /bot 无参数弹按钮选择卡片，点击 switch_bot 生效，非 Owner 点击被拒
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_b1", ChatID: "oc_g1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /bot", Mentions: []MessageMention{{Name: "Keke"}},
	})
	card := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(card, `"action":"switch_bot"`) || !strings.Contains(card, "猎荒者 · 马克") {
		t.Fatalf("/bot picker missing buttons: %s", card)
	}
	prevMutates := fh.mutateCalls
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_b_nonowner", ChatID: "oc_g1", MessageID: "om_card_b", OperatorID: "ou_other",
		ActionValue: `{"action":"switch_bot","botId":"b1","chatId":"oc_g1","targetBotId":"role_mark"}`,
	})
	if fh.mutateCalls != prevMutates {
		t.Fatal("non-owner switch_bot must be ignored")
	}
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_b_owner", ChatID: "oc_g1", MessageID: "om_card_b", OperatorID: "ou_owner",
		ActionValue: `{"action":"switch_bot","botId":"b1","chatId":"oc_g1","targetBotId":"role_mark"}`,
	})
	if fh.overrides["oc_g1"].TargetBotID != "role_mark" {
		t.Fatalf("switch_bot did not update TargetBotID: %+v", fh.overrides["oc_g1"])
	}

	// 2. /model 无参数弹模型+档位卡片；单参数切 effort；双参数切 model+effort；卡片按钮切换
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_mod1", ChatID: "oc_g1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /model", Mentions: []MessageMention{{Name: "Keke"}},
	})
	mcard := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(mcard, `"action":"switch_model"`) || !strings.Contains(mcard, `"action":"switch_effort"`) {
		t.Fatalf("/model picker missing model/effort buttons: %s", mcard)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_mod2", ChatID: "oc_g1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /model gemini-4-carbon high", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if fh.lastSwitch != "gemini-4-carbon|high" {
		t.Fatalf("/model model+effort switch = %q", fh.lastSwitch)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_mod3", ChatID: "oc_g1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /model medium", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if fh.lastSwitch != "gemini-4-carbon|medium" {
		t.Fatalf("/model effort-only switch = %q, want gemini-4-carbon|medium", fh.lastSwitch)
	}
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_m_btn", ChatID: "oc_g1", MessageID: "om_card_m", OperatorID: "ou_owner",
		ActionValue: `{"action":"switch_effort","botId":"b1","chatId":"oc_g1","effort":"low"}`,
	})
	if fh.lastSwitch != "gemini-4-carbon|low" {
		t.Fatalf("switch_effort button = %q, want gemini-4-carbon|low", fh.lastSwitch)
	}
	// /model 超过 2 个参数返回用法提示而非静默忽略
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_mod_extra", ChatID: "oc_g1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /model gemini-4-carbon high extra", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("Usage: `/model [name] [effort]` or `/model default`")) {
		t.Fatalf("/model with >2 args should return usage hint: %s", fc.sent[len(fc.sent)-1].cardJSON)
	}
	// BuildBotPickerCard 展示应用默认继承名与已删除机器人 ID 回退
	inhCard := BuildBotPickerCard("b1", "Keke", "oc_g1", "", "role_mark", fh.botRefs)
	if !strings.Contains(inhCard, "猎荒者 · 马克") {
		t.Fatalf("BuildBotPickerCard inherited label missing app default bot name: %s", inhCard)
	}
	delCard := BuildBotPickerCard("b1", "Keke", "oc_g1", "role_deleted", "", fh.botRefs)
	if !strings.Contains(delCard, "role_deleted") {
		t.Fatalf("BuildBotPickerCard deleted bot should fall back to ID: %s", delCard)
	}
}

func TestCompactTasksRetryAndQueueCommands(t *testing.T) {
	fc := &fakeClient{}
	fh := newCommandExtHost()
	binding := store.LarkBinding{
		BotID: "b1", ChatID: "oc_ops", ChatType: "group",
		DiscussionKey: "self/d_ops", MemberID: "m_ops", Agent: "claude", WorkspaceID: "w_1",
	}
	fh.bindings[fh.bkey("b1", "oc_ops")] = binding
	fh.runningTasks = []RunningTaskRef{
		{ID: "k_sub1", Title: "报障 20261224-001", Agent: "antigravity", Model: "gemini-4-neon", CreatedAt: time.Now().Add(-90 * time.Second)},
	}
	fh.queuedItems = []QueuedExecRef{
		{ID: "x_q1", State: store.ExecQueued, CreatedAt: time.Now().Add(-30 * time.Second), Snippet: "排查一下登录报错"},
	}
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "p1", Enabled: true,
		Agent: "claude", WorkspaceID: "w_1",
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_member"},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. /compact 空闲成功，非 Owner 忽略
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_c0", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /compact keep logs", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.compactCalls) != 0 {
		t.Fatal("non-owner /compact must be ignored")
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_c1", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /compact keep logs", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.compactCalls) != 1 || fh.compactCalls[0] != "keep logs" {
		t.Fatalf("compactCalls = %v", fh.compactCalls)
	}

	// 2. /tasks 展示在途子任务；未授权成员拒绝；空闲态 /stop 可停掉后台在途子任务
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t1", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /tasks", Mentions: []MessageMention{{Name: "Keke"}},
	})
	last := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(last, "k_sub1") || !strings.Contains(last, "报障 20261224-001") {
		t.Fatalf("/tasks output unexpected: %s", last)
	}
	sentBefore := len(fc.sent)
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t2", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_stranger", Content: "@Keke /tasks", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fc.sent) != sentBefore {
		t.Fatalf("unauthorized stranger /tasks must be silently dropped, got: %s", fc.sent[len(fc.sent)-1].cardJSON)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_stop_bg", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /stop", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.runningTasks) != 0 || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("Stopped running background subtasks")) {
		t.Fatalf("idle /stop should stop running background subtasks, got tasks=%v card=%s", fh.runningTasks, fc.sent[len(fc.sent)-1].cardJSON)
	}

	// 3. /queue 查看排队；非 Owner /queue clear 拒绝；Owner /queue clear 清空
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q1", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /queue", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, "x_q1") || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, "排查一下登录报错") {
		t.Fatalf("/queue output unexpected: %s", fc.sent[len(fc.sent)-1].cardJSON)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q2", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /queue clear", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if fh.clearedCount != 0 {
		t.Fatal("non-owner must not clear queue")
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q3", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_owner", Content: "@Keke /queue clear", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if fh.clearedCount != 1 {
		t.Fatalf("expected 1 cleared queued round, got %d", fh.clearedCount)
	}

	// 4. /retry：上一轮 done 时拒绝；上一轮 failed 时触发重试并挂进度卡
	fh.latestExecID, fh.latestState, fh.latestFound = "x_done1", store.ExecDone, true
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_r1", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /retry", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.retried) != 0 || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("The last round already succeeded; nothing to retry.")) {
		t.Fatalf("/retry on succeeded round should refuse: %s", fc.sent[len(fc.sent)-1].cardJSON)
	}
	fh.latestExecID, fh.latestState, fh.latestFound = "x_fail1", store.ExecFailed, true
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_r2", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /retry", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.retried) != 1 || fh.retried[0] != "x_fail1" {
		t.Fatalf("expected retry of x_fail1, got %v", fh.retried)
	}
	if _, ok := gw.activeCards["x_retry"]; !ok {
		t.Fatal("expected /retry to attach active progress card for x_retry")
	}
	// 已有活跃执行（x_retry 在排队）时再次 /retry 应提示等待或先 /stop
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_r3", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /retry", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.retried) != 1 || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("An active round is running; wait for it to finish or run `/stop` first.")) {
		t.Fatalf("/retry while active should refuse: %s", fc.sent[len(fc.sent)-1].cardJSON)
	}
	// ActiveExecutionFor 为空但 LatestExecutionForMember 为 queued 时，不应误报「上一轮已正常完成」
	delete(fh.execSnaps, "x_retry")
	fh.latestExecID, fh.latestState, fh.latestFound = "x_pending1", store.ExecQueued, true
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_r4", ChatID: "oc_ops", ChatType: "group",
		SenderID: "ou_member", Content: "@Keke /retry", Mentions: []MessageMention{{Name: "Keke"}},
	})
	if len(fh.retried) != 1 || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, tr("An active round is running; wait for it to finish or run `/stop` first.")) {
		t.Fatalf("/retry with queued latest exec must not claim succeeded: %s", fc.sent[len(fc.sent)-1].cardJSON)
	}
}
