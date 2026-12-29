package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/store"
)

type fakeClient struct {
	mu            sync.Mutex
	sent          []fakeCardCall
	repliedTexts  []fakeTextCall
	patched       []fakeCardCall
	patchErr      error
	patchHook     func(ctx context.Context, cardMsgID, cardJSON string) error
	replyHook     func(ctx context.Context, msgID string, inThread bool, cardJSON string) error
	files         []string
	nextID        int
	fetchedMsgs   map[string]FetchedMessage
	recentMsgs    []FetchedMessage
	threadMsgs    []FetchedMessage
	recentCalls   int
	threadCalls   int
	getMsgCalls   int
	downloadCalls []string
}

type fakeCardCall struct {
	profile  string
	target   string
	inThread bool
	cardJSON string
}

type fakeTextCall struct {
	profile  string
	target   string
	inThread bool
	text     string
}

func (f *fakeClient) Profiles(context.Context) ([]ProfileInfo, error) {
	return []ProfileInfo{{Name: "bot-a", AppID: "cli_a", Brand: "feishu", Active: true}}, nil
}

func (f *fakeClient) OwnerOpenID(context.Context, string) (string, error) {
	return "ou_owner", nil
}

func (f *fakeClient) Consume(ctx context.Context, _, _ string, onReady func(), _ func([]byte)) error {
	if onReady != nil {
		onReady()
	}
	<-ctx.Done()
	return nil
}

func (f *fakeClient) SendCard(_ context.Context, profile, chatID, cardJSON string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.sent = append(f.sent, fakeCardCall{profile: profile, target: chatID, cardJSON: cardJSON})
	return "om_card_" + string(rune('0'+f.nextID)), nil
}

func (f *fakeClient) ReplyCard(ctx context.Context, profile, msgID string, inThread bool, cardJSON string) (string, error) {
	f.mu.Lock()
	hook := f.replyHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, msgID, inThread, cardJSON); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.sent = append(f.sent, fakeCardCall{profile: profile, target: msgID, inThread: inThread, cardJSON: cardJSON})
	return "om_reply_" + string(rune('0'+f.nextID)), nil
}

func (f *fakeClient) ReplyText(_ context.Context, profile, msgID string, inThread bool, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.repliedTexts = append(f.repliedTexts, fakeTextCall{profile: profile, target: msgID, inThread: inThread, text: text})
	return "om_text_" + string(rune('0'+f.nextID)), nil
}

func (f *fakeClient) PatchCard(ctx context.Context, profile, cardMsgID, cardJSON string) error {
	f.mu.Lock()
	hook := f.patchHook
	patchErr := f.patchErr
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, cardMsgID, cardJSON); err != nil {
			return err
		}
	} else if patchErr != nil {
		return patchErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patched = append(f.patched, fakeCardCall{profile: profile, target: cardMsgID, cardJSON: cardJSON})
	return nil
}

func (f *fakeClient) SendFile(_ context.Context, _, _, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, path)
	return nil
}

func (f *fakeClient) DownloadResource(_ context.Context, _, msgID, fileKey, _, outDir string) (string, error) {
	f.mu.Lock()
	f.downloadCalls = append(f.downloadCalls, msgID+":"+fileKey)
	f.mu.Unlock()
	if outDir == "" || fileKey == "" {
		return "", nil
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(outDir, filepath.Base(fileKey))
	if err := os.WriteFile(p, []byte("fake-"+fileKey), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

func (f *fakeClient) GetMessage(_ context.Context, _, messageID, downloadDir string) (FetchedMessage, error) {
	f.mu.Lock()
	f.getMsgCalls++
	m, ok := f.fetchedMsgs[messageID]
	f.mu.Unlock()
	if !ok {
		return FetchedMessage{}, store.ErrNotFound
	}
	if downloadDir != "" {
		for i := range m.Resources {
			if m.Resources[i].LocalPath != "" && !filepath.IsAbs(m.Resources[i].LocalPath) {
				p := filepath.Join(downloadDir, m.Resources[i].LocalPath)
				_ = os.MkdirAll(filepath.Dir(p), 0o700)
				_ = os.WriteFile(p, []byte("fake-image"), 0o600)
				m.Resources[i].LocalPath = p
			}
		}
	}
	return m, nil
}

func (f *fakeClient) ListRecentMessages(_ context.Context, _, _ string, _ int) ([]FetchedMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recentCalls++
	return append([]FetchedMessage(nil), f.recentMsgs...), nil
}

func (f *fakeClient) ListRecentThreadMessages(_ context.Context, _, _ string, _ int) ([]FetchedMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threadCalls++
	return append([]FetchedMessage(nil), f.threadMsgs...), nil
}

type fakeHost struct {
	mu                 sync.Mutex
	bindings           map[string]store.LarkBinding
	cards              map[string]store.LarkCard
	events             map[string]bool
	posted             []string
	postedAtts         [][]string
	answered           map[string]string
	stopped            []string
	retried            []string
	decided            map[string]string
	switched           string
	switchedWS         string
	execSnaps          map[string]ExecSnap
	termBinding        map[string]store.LarkBinding
	nextExecID         string
	nextExecStat       string
	questions          map[string]QuestionSnap
	matchesRole        func(BotConfig, string, string) bool
	lastBody           string
	lastMeta           string
	lastOwner          bool
	lastActionSourceID string
	replies            map[string]string
	postErr            error
	postActionErr      error
	postActionHook     func(binding store.LarkBinding, sourceExecID, body string, isOwner bool) ([]string, error)
	termExec           map[string]string
	nextBindingSeq     int
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		bindings:    map[string]store.LarkBinding{},
		cards:       map[string]store.LarkCard{},
		events:      map[string]bool{},
		answered:    map[string]string{},
		decided:     map[string]string{},
		execSnaps:   map[string]ExecSnap{},
		termBinding: map[string]store.LarkBinding{},
		questions:   map[string]QuestionSnap{},
	}
}

func (h *fakeHost) bkey(bot, chat string) string { return bot + "|" + chat }
func (h *fakeHost) EnabledAgents() []string      { return []string{"antigravity", "claude", "codex"} }
func (h *fakeHost) Workspaces() []WorkspaceRef {
	return []WorkspaceRef{{ID: "w_works", Label: "Works/main", Path: "/Works"}, {ID: "w_posse", Label: "posse/main", Path: "/posse"}}
}

func (h *fakeHost) EnsureDiscussion(bot BotConfig, chatID, chatType, _ string, isOwner bool) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := h.bkey(bot.ID, chatID)
	if b, ok := h.bindings[k]; ok && b.Active {
		return b, nil
	}
	h.nextBindingSeq++
	b := store.LarkBinding{
		ID: fmt.Sprintf("lb_%d", h.nextBindingSeq), BotID: bot.ID, ChatID: chatID, ChatType: chatType,
		DiscussionKey: "self/d_" + chatID, MemberID: "mb_1", WorkspaceID: bot.WorkspaceID,
		Agent: bot.Agent, PermissionMode: bot.PermissionMode, Active: true, IsOwner: isOwner,
	}
	h.bindings[k] = b
	return b, nil
}

func (h *fakeHost) ActiveBinding(botID, chatID string) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, ok := h.bindings[h.bkey(botID, chatID)]
	if !ok {
		return store.LarkBinding{}, store.ErrNotFound
	}
	return b, nil
}

func (h *fakeHost) BindingByDiscussion(discKey string) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, b := range h.bindings {
		if b.DiscussionKey == discKey {
			return b, nil
		}
	}
	return store.LarkBinding{}, store.ErrNotFound
}

func (h *fakeHost) BindingByTerminal(termID string) (store.LarkBinding, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, ok := h.termBinding[termID]
	return b, ok
}

func (h *fakeHost) SwitchAgent(b store.LarkBinding, agentName, _ string) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b.Agent = agentName
	h.switched = agentName
	h.bindings[h.bkey(b.BotID, b.ChatID)] = b
	return b, nil
}

func (h *fakeHost) SwitchWorkspace(b store.LarkBinding, query string) (store.LarkBinding, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b.WorkspaceID = query
	h.switchedWS = query
	h.bindings[h.bkey(b.BotID, b.ChatID)] = b
	return b, nil
}

func (h *fakeHost) ResetBinding(botID, chatID string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.bindings, h.bkey(botID, chatID))
	return false, nil
}

func (h *fakeHost) ResolveBot(sel string) (string, string, error) {
	if strings.EqualFold(sel, "QA") {
		return "role_qa", "QA", nil
	}
	return "", "", errors.New("bot not found")
}

func (h *fakeHost) BotNames() []string { return []string{"QA"} }

func (h *fakeHost) ExecutionForTerminal(termID string) (ExecSnap, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id, ok := h.termExec[termID]
	if !ok {
		return ExecSnap{}, false
	}
	snap, ok := h.execSnaps[id]
	return snap, ok
}

func (h *fakeHost) SyncTarget(discKey, execID string, _ bool) (store.LarkBinding, string, string, bool) {
	b, err := h.BindingByDiscussion(discKey)
	if err != nil {
		return store.LarkBinding{}, "", "", false
	}
	h.mu.Lock()
	c, ok := h.cards["exec:"+execID]
	h.mu.Unlock()
	if ok {
		return b, c.ReplyTo, c.ThreadID, true
	}
	return b, "", "", true
}

func (h *fakeHost) PostFromLark(b store.LarkBinding, body, metaHeader string, atts []string, isOwner bool) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.postErr != nil {
		return nil, h.postErr
	}
	h.posted = append(h.posted, metaHeader+"\n"+body)
	h.lastBody = body
	h.lastMeta = metaHeader
	h.lastOwner = isOwner
	h.postedAtts = append(h.postedAtts, append([]string(nil), atts...))
	now := time.Now()
	id := "x_1"
	if h.nextExecID != "" {
		id = h.nextExecID
	}
	st := "running"
	if h.nextExecStat != "" {
		st = h.nextExecStat
	}
	h.execSnaps[id] = ExecSnap{ID: id, Discussion: b.DiscussionKey, Agent: b.Agent, Workspace: "Works/main", State: st, StartedAt: &now}
	return []string{id}, nil
}

func (h *fakeHost) PostResultAction(b store.LarkBinding, sourceExecID, body, metaHeader string, isOwner bool) ([]string, error) {
	h.mu.Lock()
	hook := h.postActionHook
	h.mu.Unlock()
	if hook != nil {
		if ids, err := hook(b, sourceExecID, body, isOwner); err != nil || len(ids) > 0 {
			return ids, err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.postActionErr != nil {
		return nil, h.postActionErr
	}
	h.posted = append(h.posted, metaHeader+"\n"+body)
	h.lastBody = body
	h.lastMeta = metaHeader
	h.lastOwner = isOwner
	h.lastActionSourceID = sourceExecID
	now := time.Now()
	id := "x_next"
	if h.nextExecID != "" {
		id = h.nextExecID
	}
	st := "running"
	if h.nextExecStat != "" {
		st = h.nextExecStat
	}
	h.execSnaps[id] = ExecSnap{ID: id, Discussion: b.DiscussionKey, Agent: b.Agent, Workspace: "Works/main", State: st, StartedAt: &now}
	return []string{id}, nil
}

func (h *fakeHost) ExecutionReply(execID string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.replies == nil {
		return "", false
	}
	body, ok := h.replies[execID]
	return body, ok
}

func (h *fakeHost) ClaimResultAction(execID, acted string) (bool, store.LarkCard, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.cards["result:"+execID]
	if !ok {
		return false, store.LarkCard{}, store.ErrNotFound
	}
	if c.ActedAction != "" {
		return false, c, nil
	}
	c.ActedAction = acted
	h.cards["result:"+execID] = c
	return true, c, nil
}

func (h *fakeHost) ResetResultAction(execID, acted string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.cards["result:"+execID]
	if ok && c.ActedAction == acted {
		c.ActedAction = ""
		h.cards["result:"+execID] = c
	}
	return nil
}

func (h *fakeHost) MatchesBotOrMember(bot BotConfig, chatID, text string) bool {
	if h.matchesRole != nil {
		return h.matchesRole(bot, chatID, text)
	}
	return false
}

func (h *fakeHost) AnswerQuestion(qID, body string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answered[qID] = body
	return nil
}

func (h *fakeHost) StopExecution(execID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = append(h.stopped, execID)
	return nil
}

func (h *fakeHost) RetryExecution(execID string) (string, error) {
	h.mu.Lock()
	h.retried = append(h.retried, execID)
	h.mu.Unlock()
	return "x_retry", nil
}
func (h *fakeHost) DecidePermission(permID, behavior, _ string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.decided[permID] = behavior
	return true
}
func (h *fakeHost) ExecutionSnapshot(execID string) (ExecSnap, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.execSnaps[execID]
	return s, ok
}
func (h *fakeHost) ActiveExecutionFor(discKey string) (ExecSnap, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var fallback ExecSnap
	var found bool
	for _, s := range h.execSnaps {
		if s.Discussion != discKey || !isActiveExecState(s.State) {
			continue
		}
		if s.State == "running" {
			return s, true
		}
		fallback = s
		found = true
	}
	return fallback, found
}
func (h *fakeHost) SaveCard(c store.LarkCard) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cards[c.Kind+":"+c.RefID] = c
	return nil
}
func (h *fakeHost) GetCard(kind, refID string) (store.LarkCard, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.cards[kind+":"+refID]
	if !ok {
		return store.LarkCard{}, store.ErrNotFound
	}
	return c, nil
}
func (h *fakeHost) CardByMessageID(cardMsgID string) (store.LarkCard, error) {
	if cardMsgID == "" {
		return store.LarkCard{}, store.ErrNotFound
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.cards {
		if c.CardMsgID == cardMsgID {
			return c, nil
		}
	}
	return store.LarkCard{}, store.ErrNotFound
}
func (h *fakeHost) QuestionSnapshot(questionID string) (QuestionSnap, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.questions == nil {
		return QuestionSnap{}, false
	}
	q, ok := h.questions[questionID]
	if ok && q.Answer == "" {
		q.Answer = h.answered[questionID]
	}
	return q, ok
}
func (h *fakeHost) MarkEvent(botID, eventKey string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := botID + ":" + eventKey
	if h.events[k] {
		return false, nil
	}
	h.events[k] = true
	return true, nil
}

func (h *fakeHost) MarkBindingContext(bindingID, msgID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, b := range h.bindings {
		if b.ID == bindingID {
			b.LastCtxMsgID = msgID
			h.bindings[k] = b
			return nil
		}
	}
	return nil
}

func TestGatewayMessageSecurityCommandsAndReverseSync(t *testing.T) {
	fc := &fakeClient{}
	fh := newFakeHost()
	bot := NormalizeBot(BotConfig{
		ID: "lbot_1", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk,
		TriggerPolicy: TriggerSelf,
	})
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. 同事在群里 @ 机器人被 self 策略拦截；主人在群里 @ 别的同事也不应触发本机器人
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_other", ChatID: "oc_grp1", ChatType: "group",
		SenderID: "ou_colleague", Content: "@Works Triage check", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_other_mention", ChatID: "oc_grp1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Alice 帮我看下这个接口", Mentions: []MessageMention{{ID: "ou_alice", Name: "Alice"}},
	})
	if len(fh.posted) != 0 {
		t.Fatalf("colleague message or @other mention should be ignored, posted=%v", fh.posted)
	}

	// 2. 主人在群里 @ 机器人触发排查，并按 message_id 去重
	ev := MessageEvent{
		MessageID: "om_1", ChatID: "oc_grp1", ChatType: "group", ParentID: "om_parent",
		SenderID: "ou_owner", Content: "@Works Triage 查一下 20261124-001",
		Mentions: []MessageMention{{Name: "Works Triage"}},
	}
	gw.HandleMessage(context.Background(), bot, ev)
	gw.HandleMessage(context.Background(), bot, ev) // 重复事件忽略
	if len(fh.posted) != 1 || !strings.Contains(fh.posted[0], "chat_id=oc_grp1") || !strings.Contains(fh.posted[0], "parent_id=om_parent") {
		t.Fatalf("unexpected posted payload: %v", fh.posted)
	}
	if len(fc.sent) != 1 || !strings.Contains(fc.sent[0].cardJSON, `"schema":"2.0"`) {
		t.Fatalf("expected initial Card 2.0 progress reply, got %+v", fc.sent)
	}

	// 3. 群聊反向同步边界：桌面端内部追问不刷到同事群，只有 Agent 最终回复同步回群
	beforeSend := len(fc.sent)
	gw.OnDesktopUserMessage("self/d_oc_grp1", "internal follow-up from desktop")
	if len(fc.sent) != beforeSend {
		t.Fatalf("group chat should NOT mirror desktop internal user prompts")
	}

	// 单聊（p2p）双向全同步：桌面发的消息会同步到飞书单聊
	_, _ = fh.EnsureDiscussion(bot, "oc_p2p", "p2p", "dm", true)
	gw.OnDesktopUserMessage("self/d_oc_p2p", "desktop prompt in p2p")
	if len(fc.sent) != beforeSend+1 {
		t.Fatalf("p2p chat SHOULD mirror desktop user prompt")
	}

	// 4. 命令切换 Agent（/agent codex）
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_cmd", ChatID: "oc_grp1", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage /agent codex",
		Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if fh.switched != "codex" {
		t.Fatalf("expected agent switch to codex, got %q", fh.switched)
	}

	// 5. 权限审批与停止按钮强校验：同事点无效，主人点生效
	fh.termBinding["t_1"] = store.LarkBinding{BotID: bot.ID, ChatID: "oc_grp1", DiscussionKey: "self/d_oc_grp1", PermissionMode: PermAsk}
	if !gw.WatchPermission(PermNotice{ID: "perm_1", TerminalID: "t_1", Agent: "antigravity", Tool: "run_command", Summary: "rm -rf /tmp/x"}) {
		t.Fatal("WatchPermission should accept active ask binding")
	}
	allowVal, _ := json.Marshal(map[string]string{"action": "perm_allow", "botId": bot.ID, "permId": "perm_1"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{EventID: "ev_colleague", OperatorID: "ou_colleague", ActionValue: string(allowVal)})
	if fh.decided["perm_1"] != "" {
		t.Fatal("colleague must NOT be able to approve permission")
	}
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{EventID: "ev_owner", OperatorID: "ou_owner", ActionValue: string(allowVal)})
	if fh.decided["perm_1"] != "allow" {
		t.Fatalf("owner approval should decide allow, got %q", fh.decided["perm_1"])
	}
	gw.PermissionResolved("perm_1", "allow", "feishu")
	deadline := time.Now().Add(time.Second)
	for {
		fc.mu.Lock()
		n := len(fc.patched)
		fc.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected resolved permission card patch")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 6. 问答卡片表单提交
	gw.OnQuestion("self/d_oc_grp1", "x_1", "q_1", "antigravity", "Which env?", []string{"prod", "staging"}, false)
	qCard, err := fh.GetCard("question", "q_1")
	if err != nil {
		t.Fatal(err)
	}
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_form", OperatorID: "ou_owner", MessageID: qCard.CardMsgID,
		FormValue: `{"answer_text":"canary"}`,
	})
	if fh.answered["q_1"] != "canary" {
		t.Fatalf("expected form answer canary, got %q", fh.answered["q_1"])
	}

	// 7. 执行完成：中间已有审批/问答卡插队，继续原地更新原进度卡为完整结果，并在底部发轻量文本引用提醒
	sentBeforeFinish := len(fc.sent)
	patchedBeforeFinish := len(fc.patched)
	repliedBeforeFinish := len(fc.repliedTexts)
	gw.OnExecFinished("self/d_oc_grp1", "x_1", "done", "Root cause: null pointer in login.")
	if len(fc.patched) != patchedBeforeFinish+1 {
		t.Fatalf("expected progress card to be patched in place with full result, got %d patches", len(fc.patched)-patchedBeforeFinish)
	}
	lastPatched := fc.patched[len(fc.patched)-1]
	if !strings.Contains(lastPatched.cardJSON, "null pointer in login") {
		t.Fatalf("progress card should contain full result body: %+v", lastPatched)
	}
	if len(fc.sent) != sentBeforeFinish {
		t.Fatalf("expected no duplicate result card at bottom, got %d new sends", len(fc.sent)-sentBeforeFinish)
	}
	if len(fc.repliedTexts) != repliedBeforeFinish+1 {
		t.Fatalf("expected lightweight quote notice at bottom, got %d text replies", len(fc.repliedTexts)-repliedBeforeFinish)
	}
	lastNotice := fc.repliedTexts[len(fc.repliedTexts)-1]
	if lastNotice.target != lastPatched.target || lastNotice.text == "" {
		t.Fatalf("unexpected interleaved quote notice: %+v (want target %q)", lastNotice, lastPatched.target)
	}
}

func TestGatewayParentExpansionAndGroupContext(t *testing.T) {
	parentMsg := FetchedMessage{
		MessageID:  "om_parent_err",
		MsgType:    "post",
		CreateTime: "2026-11-24 22:10",
		Content:    "Android 710 login crash stacktrace",
	}
	parentMsg.Sender.Name = "Alice"
	parentMsg.Resources = append(parentMsg.Resources, struct {
		Key       string `json:"key"`
		Type      string `json:"type"`
		LocalPath string `json:"local_path"`
		Error     bool   `json:"error"`
	}{Key: "img_1", Type: "image", LocalPath: "lark-im-resources/crash.png"})

	mOld := FetchedMessage{MessageID: "om_hist_1", CreateTime: "2026-11-24 22:08", Content: "First user report"}
	mOld.Sender.Name = "Bob"
	mDel := FetchedMessage{MessageID: "om_hist_del", CreateTime: "2026-11-24 22:09", Content: "recalled", Deleted: true}
	mMid := FetchedMessage{MessageID: "om_hist_2", CreateTime: "2026-11-24 22:11", Content: "Reproduced on Xiaomi 14"}
	mMid.Sender.Name = "Carol"
	mCur := FetchedMessage{MessageID: "om_trigger_ctx", CreateTime: "2026-11-24 22:12", Content: "@Works Triage"}
	mCur.Sender.Name = "Owner"

	fc := &fakeClient{
		fetchedMsgs: map[string]FetchedMessage{"om_parent_err": parentMsg},
		// API returns desc (newest first)
		recentMsgs: []FetchedMessage{mCur, mMid, parentMsg, mDel, mOld},
	}
	fh := newFakeHost()

	// 1. GroupContextCount == 0: expands quoted parent (including bare @bot reply with empty text) without calling ListRecentMessages
	botOff := NormalizeBot(BotConfig{
		ID: "lbot_off", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", TriggerPolicy: TriggerSelf, GroupContextCount: 0,
	})
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{botOff}})

	gw.HandleMessage(context.Background(), botOff, MessageEvent{
		MessageID: "om_bare_reply", ChatID: "oc_grp1", ChatType: "group", ParentID: "om_parent_err",
		SenderID: "ou_owner", Content: "@Works Triage", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if fc.recentCalls != 0 {
		t.Fatalf("expected 0 recent list calls when GroupContextCount=0, got %d", fc.recentCalls)
	}
	if len(fh.posted) != 1 || !strings.Contains(fh.posted[0], "[Quoted message om_parent_err · Alice · 2026-11-24 22:10]") ||
		!strings.Contains(fh.posted[0], "Android 710 login crash stacktrace") {
		t.Fatalf("expected expanded quoted parent in posted body, got %v", fh.posted)
	}
	if len(fh.postedAtts) != 1 || len(fh.postedAtts[0]) != 1 || !strings.HasSuffix(fh.postedAtts[0][0], "crash.png") {
		t.Fatalf("expected parent image attachment passed to PostFromLark, got %v", fh.postedAtts)
	}

	// 2. GroupContextCount == 10: attaches chronological recent messages, skipping current msg, deleted msg, and already-expanded parent
	botOn := NormalizeBot(BotConfig{
		ID: "lbot_on", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", TriggerPolicy: TriggerSelf, GroupContextCount: 10,
	})
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{botOn}})
	gw.HandleMessage(context.Background(), botOn, MessageEvent{
		MessageID: "om_trigger_ctx", ChatID: "oc_grp1", ChatType: "group", ParentID: "om_parent_err",
		SenderID: "ou_owner", Content: "@Works Triage check this", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if fc.recentCalls != 1 {
		t.Fatalf("expected 1 recent list call when GroupContextCount=10, got %d", fc.recentCalls)
	}
	got := fh.posted[1]
	idxOld := strings.Index(got, "Bob: First user report")
	idxMid := strings.Index(got, "Carol: Reproduced on Xiaomi 14")
	idxQuoted := strings.Index(got, "[Quoted message om_parent_err")
	if idxOld < 0 || idxMid < 0 || idxQuoted < 0 || !(idxOld < idxMid && idxMid < idxQuoted) {
		t.Fatalf("expected chronological recent messages before quoted block, got:\n%s", got)
	}
	if strings.Contains(got, "recalled") {
		t.Fatalf("deleted message should be excluded: %s", got)
	}
	if strings.Count(got, "Android 710 login crash stacktrace") != 1 {
		t.Fatalf("parent message should not be duplicated in recent group context: %s", got)
	}
}

func TestGatewayGroupContextIncrementalAndNoMentionSkip(t *testing.T) {
	// 1. 免 @ 群未显式覆写 GroupContextCount 时自动跳过拉取；显式覆写时正常生效
	ctxTen := 10
	bot := NormalizeBot(BotConfig{
		ID:                "lbot_inc",
		Name:              "Works Triage",
		Profile:           "bot-a",
		Enabled:           true,
		WorkspaceID:       "w_works",
		Agent:             "antigravity",
		TriggerPolicy:     TriggerGroup,
		GroupContextCount: 20,
		Chats: []ChatOverride{
			{ChatID: "oc_nm_inherit", NoMention: true},
			{ChatID: "oc_nm_explicit", NoMention: true, GroupContextCount: &ctxTen},
		},
	})
	if eff, nm := bot.EffectiveForChat("oc_nm_inherit"); !nm || eff.GroupContextCount != 0 {
		t.Fatalf("no-mention inherit should skip group context, got nm=%v count=%d", nm, eff.GroupContextCount)
	}
	if eff, nm := bot.EffectiveForChat("oc_nm_explicit"); !nm || eff.GroupContextCount != 10 {
		t.Fatalf("no-mention explicit override should keep count=10, got nm=%v count=%d", nm, eff.GroupContextCount)
	}

	fc := &fakeIdentityClient{
		ident: BotIdentity{BotOpenID: "ou_self_bot", BotAppID: "cli_self_bot", BotAppName: "Works Triage"},
		fakeClient: fakeClient{
			recentMsgs: []FetchedMessage{
				{MessageID: "om_nm_1", CreateTime: "10:01", Content: "ping"},
				{MessageID: "om_nm_0", CreateTime: "10:00", Content: "earlier noise"},
			},
		},
	}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.runners[bot.ID] = &botRunner{cfg: bot}

	// 免 @ 继承默认：不调用 ListRecentMessages，也不注入 earlier noise
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_nm_1", ChatID: "oc_nm_inherit", ChatType: "group",
		SenderID: "ou_owner", Content: "ping",
	})
	if fc.recentCalls != 0 {
		t.Fatalf("expected 0 recent list calls for no-mention inherited group, got %d", fc.recentCalls)
	}
	if strings.Contains(fh.lastMeta, "earlier noise") {
		t.Fatalf("unexpected recent context in no-mention inherited group: %s", fh.lastMeta)
	}

	// 2. 需 @ 普通群：连续多轮只拉上次进 Posse 之后未入库的增量消息
	m1 := FetchedMessage{MessageID: "om_1", CreateTime: "10:00", Content: "user hit 502"}
	m1.Sender.Name = "Bob"
	m2 := FetchedMessage{MessageID: "om_2", CreateTime: "10:01", Content: "also happens on iOS"}
	m2.Sender.Name = "Carol"
	mTrig1 := FetchedMessage{MessageID: "om_t1", CreateTime: "10:02", Content: "@Works Triage check"}
	mTrig1.Sender.Name = "Owner"

	fc.recentMsgs = []FetchedMessage{mTrig1, m2, m1}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t1", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage check", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if !strings.Contains(fh.lastMeta, "user hit 502") || !strings.Contains(fh.lastMeta, "also happens on iOS") {
		t.Fatalf("round 1 should include m1 and m2, got:\n%s", fh.lastMeta)
	}

	// 第 2 轮：中间有本网关发出的卡片、本机器人文本回复，以及 2 条同事新消息
	_ = fh.SaveCard(store.LarkCard{Kind: "result", RefID: "x_r1", BotID: bot.ID, ChatID: "oc_norm", CardMsgID: "om_bot_card"})
	mBotCard := FetchedMessage{MessageID: "om_bot_card", MsgType: "interactive", CreateTime: "10:03", Content: `{"title":"Works Triage"}`}
	mBotSelf := FetchedMessage{MessageID: "om_bot_self", CreateTime: "10:03", Content: "bot echo text"}
	mBotSelf.Sender.ID = "ou_self_bot"
	m3 := FetchedMessage{MessageID: "om_3", CreateTime: "10:04", Content: "trace id is tr_999"}
	m3.Sender.Name = "Dave"
	mTrig2 := FetchedMessage{MessageID: "om_t2", CreateTime: "10:05", Content: "@Works Triage follow up"}
	mTrig2.Sender.Name = "Owner"

	fc.recentMsgs = []FetchedMessage{mTrig2, m3, mBotSelf, mBotCard, mTrig1, m2, m1}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t2", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage follow up", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if !strings.Contains(fh.lastMeta, "trace id is tr_999") {
		t.Fatalf("round 2 should include new message m3, got:\n%s", fh.lastMeta)
	}
	for _, forbidden := range []string{"user hit 502", "also happens on iOS", "bot echo text", "[Card] Works Triage"} {
		if strings.Contains(fh.lastMeta, forbidden) {
			t.Fatalf("round 2 should not repeat %q, got:\n%s", forbidden, fh.lastMeta)
		}
	}

	// 第 3 轮：中间只有本机器人回复，没有任何新群消息 -> 不附带 Recent group messages
	mBotReply2 := FetchedMessage{MessageID: "om_bot_r2", CreateTime: "10:06", Content: "done"}
	mBotReply2.Sender.ID = "ou_self_bot"
	mTrig3 := FetchedMessage{MessageID: "om_t3", CreateTime: "10:07", Content: "@Works Triage thanks"}
	fc.recentMsgs = []FetchedMessage{mTrig3, mBotReply2, mTrig2, m3, mTrig1, m2, m1}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t3", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage thanks", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if strings.Contains(fh.lastMeta, "[Recent group messages") {
		t.Fatalf("round 3 with no new group messages should omit recent context block, got:\n%s", fh.lastMeta)
	}

	// 第 4 轮：上轮水位 om_t3 被撤回（Deleted=true），其后有新消息 m4 -> 依然在 om_t3 处准确截断
	mTrig3Deleted := mTrig3
	mTrig3Deleted.Deleted = true
	m4 := FetchedMessage{MessageID: "om_4", CreateTime: "10:08", Content: "new alert after recall"}
	m4.Sender.Name = "Eve"
	mTrig4 := FetchedMessage{MessageID: "om_t4", CreateTime: "10:09", Content: "@Works Triage check"}
	fc.recentMsgs = []FetchedMessage{mTrig4, m4, mTrig3Deleted, mTrig2, m3, m1}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t4", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage check", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if !strings.Contains(fh.lastMeta, "new alert after recall") {
		t.Fatalf("round 4 should include m4, got:\n%s", fh.lastMeta)
	}
	if strings.Contains(fh.lastMeta, "trace id is tr_999") || strings.Contains(fh.lastMeta, "user hit 502") {
		t.Fatalf("round 4 should stop at deleted watermark om_t3, got:\n%s", fh.lastMeta)
	}

	// 5. PostFromLark 失败时不推进水位，下一轮重试仍能补齐未入库消息
	m5 := FetchedMessage{MessageID: "om_5", CreateTime: "10:10", Content: "unsent context before error"}
	m5.Sender.Name = "Frank"
	mTrig5Fail := FetchedMessage{MessageID: "om_t5_fail", CreateTime: "10:11", Content: "@Works Triage fail"}
	fc.recentMsgs = []FetchedMessage{mTrig5Fail, m5, mTrig4, m4}
	fh.postErr = errors.New("temporary post failure")
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t5_fail", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage fail", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	fh.postErr = nil
	mTrig5OK := FetchedMessage{MessageID: "om_t5_ok", CreateTime: "10:12", Content: "@Works Triage retry"}
	fc.recentMsgs = []FetchedMessage{mTrig5OK, mTrig5Fail, m5, mTrig4, m4}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t5_ok", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage retry", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if !strings.Contains(fh.lastMeta, "unsent context before error") {
		t.Fatalf("retry after failed PostFromLark should still include m5, got:\n%s", fh.lastMeta)
	}
	if strings.Contains(fh.lastMeta, "new alert after recall") {
		t.Fatalf("retry should still stop at om_t4 watermark, got:\n%s", fh.lastMeta)
	}

	// 6. 模拟重启：全新 Gateway 实例（空内存 ctxIngested），通过持久化 LastCtxMsgID 依然只拉增量
	gwRestart := NewGateway(t.TempDir(), fc, fh)
	gwRestart.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	m6 := FetchedMessage{MessageID: "om_6", CreateTime: "10:13", Content: "after restart msg"}
	m6.Sender.Name = "Grace"
	mTrig6 := FetchedMessage{MessageID: "om_t6", CreateTime: "10:14", Content: "@Works Triage after restart"}
	fc.recentMsgs = []FetchedMessage{mTrig6, m6, mTrig5OK, m5, mTrig4}
	gwRestart.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t6", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage after restart", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if !strings.Contains(fh.lastMeta, "after restart msg") {
		t.Fatalf("post-restart round should include m6, got:\n%s", fh.lastMeta)
	}
	if strings.Contains(fh.lastMeta, "unsent context before error") {
		t.Fatalf("post-restart round should stop at persisted LastCtxMsgID om_t5_ok, got:\n%s", fh.lastMeta)
	}

	// 7. /new 重置绑定后开启新讨论，水位清零，首轮正常拉取近期群消息
	gwRestart.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_cmd_new", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage /new", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	mTrig7 := FetchedMessage{MessageID: "om_t7", CreateTime: "10:15", Content: "@Works Triage fresh start"}
	fc.recentMsgs = []FetchedMessage{mTrig7, m6, m5}
	gwRestart.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_t7", ChatID: "oc_norm", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage fresh start", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	if !strings.Contains(fh.lastMeta, "after restart msg") || !strings.Contains(fh.lastMeta, "unsent context before error") {
		t.Fatalf("first round after /new should fetch full recent context, got:\n%s", fh.lastMeta)
	}

	// 8. 防抖合并同发送者多条消息时，同批次合并的前置消息不会被重复带入近期上下文，且水位推进到最新消息
	gwDeb := NewGateway(t.TempDir(), fc, fh)
	gwDeb.debounceWindow = 15 * time.Millisecond
	gwDeb.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gwDeb.runners[bot.ID] = &botRunner{cfg: bot}
	mBeforeDeb := FetchedMessage{MessageID: "om_deb_prev", CreateTime: "10:20", Content: "context before debounce"}
	mBeforeDeb.Sender.Name = "Henry"
	mDeb1 := FetchedMessage{MessageID: "om_deb_1", CreateTime: "10:21", Content: "@Works Triage line one"}
	mDeb1.Sender.Name = "Owner"
	mDeb2 := FetchedMessage{MessageID: "om_deb_2", CreateTime: "10:21", Content: "@Works Triage line two"}
	mDeb2.Sender.Name = "Owner"
	fc.recentMsgs = []FetchedMessage{mDeb2, mDeb1, mBeforeDeb}
	gwDeb.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_deb_1", ChatID: "oc_deb", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage line one", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	gwDeb.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_deb_2", ChatID: "oc_deb", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage line two", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		fh.mu.Lock()
		gotBody := fh.lastBody
		gotMeta := fh.lastMeta
		fh.mu.Unlock()
		if gotBody == "line one\nline two" {
			if !strings.Contains(gotMeta, "context before debounce") {
				t.Fatalf("debounced batch should include earlier group context, got:\n%s", gotMeta)
			}
			if strings.Contains(gotMeta, "line one") || strings.Contains(gotMeta, "line two") {
				t.Fatalf("debounced batch should not duplicate merged messages in recent context, got:\n%s", gotMeta)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for debounced group context dispatch; lastBody=%q", fh.lastBody)
}

func TestGatewayNoMentionAllowlistAndPerChatAllowedUsers(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID:                "lbot_nm_allow",
		Name:              "Keke",
		Profile:           "cli_keke",
		Enabled:           true,
		WorkspaceID:       "w_works",
		Agent:             "antigravity",
		TriggerPolicy:     TriggerAllowlist,
		AllowedUsers:      []string{"ou_app_only"},
		GroupContextCount: 10,
		Chats: []ChatOverride{
			{
				// 方案 A/C 核心场景：全群可 @，但只有主人 + ou_vip + cli_bitable 可免 @
				ChatID:             "oc_triage",
				Name:               "报障排查",
				TriggerPolicy:      TriggerGroup,
				NoMentionPolicy:    NoMentionAllowlist,
				NoMentionAllowlist: []string{"ou_vip", "cli_bitable"},
			},
			{
				// 按群独立覆写触发白名单 + 全员免 @
				ChatID:          "oc_strict",
				Name:            "严控群",
				TriggerPolicy:   TriggerAllowlist,
				AllowedUsers:    []string{"ou_grp_only", "cli_alert_bot"},
				NoMentionPolicy: NoMentionAll,
			},
		},
	})

	// 仅白名单免 @ 时，不自动把 GroupContextCount 清零（因为非白名单消息不进会话）
	if eff, nm := bot.EffectiveForChat("oc_triage"); !nm || eff.EffectiveNoMentionPolicy() != NoMentionAllowlist || eff.GroupContextCount != 10 {
		t.Fatalf("oc_triage effective = (nm=%v policy=%q ctx=%d), want (true, allowlist, 10)", nm, eff.EffectiveNoMentionPolicy(), eff.GroupContextCount)
	}
	if eff, nm := bot.EffectiveForChat("oc_strict"); !nm || eff.EffectiveNoMentionPolicy() != NoMentionAll || eff.GroupContextCount != 0 {
		t.Fatalf("oc_strict effective = (nm=%v policy=%q ctx=%d), want (true, all, 0)", nm, eff.EffectiveNoMentionPolicy(), eff.GroupContextCount)
	}

	fc := &fakeIdentityClient{
		ident: BotIdentity{BotOpenID: "ou_keke_bot", BotAppID: "cli_keke", BotAppName: "Keke"},
		fakeClient: fakeClient{
			fetchedMsgs: map[string]FetchedMessage{
				"om_bot_ok": {
					MessageID: "om_bot_ok",
					MsgType:   "interactive",
					Content:   "<card title=\"报障通知\">崩溃详情</card>",
					Sender:    FetchedSender{ID: "cli_bitable", OpenBotID: "ou_bitable_bot", Name: "多维表格助手", SenderType: "app"},
				},
				"om_bot_other": {
					MessageID: "om_bot_other",
					MsgType:   "interactive",
					Content:   "<card title=\"考勤提醒\">记得打卡</card>",
					Sender:    FetchedSender{ID: "cli_attendance", Name: "考勤助手", SenderType: "app"},
				},
				"om_strict_bot": {
					MessageID: "om_strict_bot",
					MsgType:   "interactive",
					Content:   "<card title=\"P0告警\">延迟飙升</card>",
					Sender:    FetchedSender{ID: "cli_alert_bot", Name: "告警机器人", SenderType: "app"},
				},
			},
		},
	}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.runners[bot.ID] = &botRunner{cfg: bot, ident: fc.ident}

	// 1. oc_triage：非白名单同事未 @ 闲聊 -> 忽略
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_chat_1", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_colleague", Content: "中午吃啥",
	})
	if len(fh.posted) != 0 {
		t.Fatalf("non-allowlisted colleague without @ should be ignored, posted=%d", len(fh.posted))
	}

	// 2. oc_triage：非白名单同事显式 @Keke -> 正常放行
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_chat_2", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_colleague", Content: "@Keke 帮我看下日志",
		Mentions: []MessageMention{{ID: "ou_keke_bot", Name: "Keke"}},
	})
	if len(fh.posted) != 1 || fh.lastBody != "帮我看下日志" {
		t.Fatalf("non-allowlisted colleague with @ should trigger, posted=%d lastBody=%q", len(fh.posted), fh.lastBody)
	}

	// 3. oc_triage：免 @ 白名单同事 ou_vip 未 @ -> 放行进入静默自主判断
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_chat_3", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_vip", Content: "线上登录接口报错 500",
	})
	if len(fh.posted) != 2 || !strings.Contains(fh.lastMeta, "[Auto-triage]") {
		t.Fatalf("allowlisted user without @ should enter silent triage, posted=%d meta=%q", len(fh.posted), fh.lastMeta)
	}

	// 4. oc_triage：外部机器人事件只带 ou_bitable_bot（或空），经 GetMessage 拿到 cli_bitable 命中白名单 -> 放行、仅调 1 次 GetMessage，并立刻发进度卡
	beforeGet := fc.getMsgCalls
	beforeSent := len(fc.sent)
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_ok", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_bitable_bot", SenderType: "bot", MessageType: "interactive",
		Content: `{"header":{"title":{"content":"报障通知"}}}`,
	})
	if len(fh.posted) != 3 || !strings.Contains(fh.lastBody, "崩溃详情") {
		t.Fatalf("allowlisted bot matched via GetMessage app_id should trigger, posted=%d body=%q", len(fh.posted), fh.lastBody)
	}
	if strings.Contains(fh.lastMeta, "[Auto-triage]") {
		t.Fatalf("explicitly allowlisted external bot should not enter silent auto-triage, meta=%q", fh.lastMeta)
	}
	if len(fc.sent) != beforeSent+1 || fc.sent[len(fc.sent)-1].target != "om_bot_ok" {
		t.Fatalf("explicitly allowlisted external bot should immediately send progress card replying to om_bot_ok, sent=%+v", fc.sent[beforeSent:])
	}
	if fc.getMsgCalls-beforeGet != 1 {
		t.Fatalf("expected prefetched GetMessage reused without duplicate call, got %d calls", fc.getMsgCalls-beforeGet)
	}

	// 5. oc_triage：未在免 @ 白名单内的其他外部机器人 -> 拦截
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_other", ChatID: "oc_triage", ChatType: "group",
		SenderID: "", SenderType: "app", MessageType: "interactive",
		Content: `{"header":{"title":{"content":"考勤提醒"}}}`,
	})
	if len(fh.posted) != 3 {
		t.Fatalf("non-allowlisted external bot should be ignored, posted=%d", len(fh.posted))
	}

	// 6. oc_strict：群级 AllowedUsers 覆写应用级 AllowedUsers
	//    ou_app_only 在群级覆写后被拒；ou_grp_only 放行；缺少 ev.SenderID 的 cli_alert_bot 经 GetMessage 放行
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_strict_deny", ChatID: "oc_strict", ChatType: "group",
		SenderID: "ou_app_only", Content: "@Keke hello",
		Mentions: []MessageMention{{ID: "ou_keke_bot", Name: "Keke"}},
	})
	if len(fh.posted) != 3 {
		t.Fatalf("app-level user should be denied when group overrides AllowedUsers, posted=%d", len(fh.posted))
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_strict_ok", ChatID: "oc_strict", ChatType: "group",
		SenderID: "ou_grp_only", Content: "查下状态",
	})
	if len(fh.posted) != 4 {
		t.Fatalf("group-level allowlisted user should trigger, posted=%d", len(fh.posted))
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_strict_bot", ChatID: "oc_strict", ChatType: "group",
		SenderID: "", SenderType: "app", MessageType: "interactive",
		Content: `{"header":{"title":{"content":"P0告警"}}}`,
	})
	if len(fh.posted) != 5 || !strings.Contains(fh.lastBody, "延迟飙升") {
		t.Fatalf("group-level allowlisted bot with empty event sender_id should trigger via GetMessage, posted=%d body=%q", len(fh.posted), fh.lastBody)
	}
}

func TestParseChatMembersIncludesBotsAndUsers(t *testing.T) {
	raw := []byte(`{
		"ok": true,
		"data": {
			"bots": [
				{"app_id": "cli_keke", "member_id": "ou_keke", "name": "Keke"},
				{"app_id": "cli_bitable", "member_id": "ou_bitable", "name": "多维表格助手"}
			],
			"users": [
				{"member_id": "ou_alice", "name": "钟颖"}
			]
		}
	}`)
	got, err := parseChatMembers(raw)
	if err != nil {
		t.Fatalf("parseChatMembers: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3: %+v", len(got), got)
	}
	if got[1].ID != "cli_bitable" || got[1].AltID != "ou_bitable" || got[1].Name != "多维表格助手" || got[1].SenderType != "app" {
		t.Fatalf("unexpected bot member: %+v", got[1])
	}
	if got[2].ID != "ou_alice" || got[2].Name != "钟颖" || got[2].SenderType != "user" {
		t.Fatalf("unexpected user member: %+v", got[2])
	}
}

func TestGatewayOnExecFinishedInPlaceVsInterleaved(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID: "lbot_1", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk,
		TriggerPolicy: TriggerSelf,
	})

	// 1. 中间没有任何新消息：直接原地更新到进度卡，不新开结果卡
	t.Run("in place when no interleaved message", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q1", ChatID: "oc_p2p", ChatType: "p2p",
			SenderID: "ou_owner", Content: "这些改动的作者是谁",
		})
		if len(fc.sent) != 1 {
			t.Fatalf("expected 1 progress card, got %d", len(fc.sent))
		}
		gw.OnExecFinished("self/d_oc_p2p", "x_1", "done", "作者是 xukai")
		if len(fc.sent) != 1 || len(fc.repliedTexts) != 0 {
			t.Fatalf("expected NO new result card or notice when no interleaved message, got sent=%d texts=%+v", len(fc.sent), fc.repliedTexts)
		}
		if len(fc.patched) != 1 || fc.patched[0].target != "om_reply_1" || !strings.Contains(fc.patched[0].cardJSON, "作者是 xukai") {
			t.Fatalf("expected progress card patched in place with result body, got %+v", fc.patched)
		}
	})

	// 2. 群聊主聊天流（含普通引用回复）默认直接引用回复在主聊天流；主聊天流插话才触发底部轻量引用提醒，话题内闲聊不打断主聊天流进度卡
	t.Run("in place with quote notice when group main stream message interleaved", func(t *testing.T) {
		fc := &fakeClient{recentMsgs: []FetchedMessage{{MessageID: "om_reply_1"}}}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		// 即使是对主聊天流消息的普通引用回复（有 RootID/ParentID 但无 ThreadID），也保持直接回复主聊天流，不建话题
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q2", ChatID: "oc_grp", ChatType: "group", ParentID: "om_prev", RootID: "om_prev",
			SenderID: "ou_owner", Content: "@Works Triage 查一下", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		if len(fc.sent) != 1 || fc.sent[0].inThread || fc.sent[0].target != "om_q2" {
			t.Fatalf("expected group main-stream progress card replied outside thread of om_q2, got %+v", fc.sent)
		}
		// 别的话题内闲聊不打断主聊天流进度卡
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_chatter_thread", ChatID: "oc_grp", ChatType: "group", RootID: "om_other", ThreadID: "omt_other",
			SenderID: "ou_colleague", Content: "话题里聊别的",
		})
		// 主聊天流里的同事发言才算插队
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_chatter_main", ChatID: "oc_grp", ChatType: "group",
			SenderID: "ou_colleague", Content: "顺便问下下午开会吗",
		})
		gw.OnExecFinished("self/d_oc_grp", "x_1", "done", "已查明原因")
		if len(fc.patched) != 1 || fc.patched[0].target != "om_reply_1" || !strings.Contains(fc.patched[0].cardJSON, "已查明原因") {
			t.Fatalf("expected progress card patched in place with result body, got %+v", fc.patched)
		}
		if len(fc.sent) != 1 {
			t.Fatalf("expected no duplicate result card at bottom, got %+v", fc.sent)
		}
		if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].target != "om_reply_1" || fc.repliedTexts[0].inThread || fc.repliedTexts[0].text == "" {
			t.Fatalf("expected main-stream lightweight quote notice replying to progress card, got %+v", fc.repliedTexts)
		}
	})

	// 2b. 用户在飞书话题内发言时，回复留在原话题内且不拆分群聊绑定；主聊天流闲聊不打断话题内进度卡，同话题插话才触发话题内提醒
	t.Run("group thread messages stay in original topic without splitting binding", func(t *testing.T) {
		fc := &fakeClient{threadMsgs: []FetchedMessage{{MessageID: "om_reply_1"}}}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_topic_a", ChatID: "oc_shared_grp", ChatType: "group", RootID: "om_root_a", ThreadID: "omt_a",
			SenderID: "ou_owner", Content: "@Works Triage 看下问题 A", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		// 主聊天流普通发言（以及主聊天流对根消息的普通引用）都不打断话题 A
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_main_noise", ChatID: "oc_shared_grp", ChatType: "group", RootID: "om_root_a",
			SenderID: "ou_colleague", Content: "中午吃什么",
		})
		gw.OnExecFinished("self/d_oc_shared_grp", "x_1", "done", "A 结论")
		if len(fc.repliedTexts) != 0 {
			t.Fatalf("main stream chatter must not interleave topic reply, got notices=%+v", fc.repliedTexts)
		}
		// 第二个话题（以及主聊天流发言）共用同一个群绑定，且各自回到发起位置
		fh.mu.Lock()
		fh.nextExecID = "x_2"
		fh.mu.Unlock()
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_topic_b", ChatID: "oc_shared_grp", ChatType: "group", RootID: "om_root_b", ThreadID: "omt_b",
			SenderID: "ou_owner", Content: "@Works Triage 看下问题 B", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_topic_b_chatter", ChatID: "oc_shared_grp", ChatType: "group", RootID: "om_root_b", ThreadID: "omt_b",
			SenderID: "ou_colleague", Content: "补充一点上下文",
		})
		gw.OnExecFinished("self/d_oc_shared_grp", "x_2", "done", "B 结论")
		if len(fh.bindings) != 1 {
			t.Fatalf("expected one shared group binding across topics, got %d (%+v)", len(fh.bindings), fh.bindings)
		}
		if len(fc.sent) != 2 || !fc.sent[0].inThread || fc.sent[0].target != "om_topic_a" || !fc.sent[1].inThread || fc.sent[1].target != "om_topic_b" {
			t.Fatalf("expected thread messages to reply in their own topics, sent=%+v", fc.sent)
		}
		if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].target != "om_reply_2" || !fc.repliedTexts[0].inThread {
			t.Fatalf("expected in-thread quote notice when same topic interleaved, notices=%+v", fc.repliedTexts)
		}
	})

	// 3. 本地未收到插队事件，但远端最新消息已不是进度卡：兜底识别插队，原地更新原卡 + 底部发轻量引用提醒
	t.Run("in place with quote notice when remote latest message differs", func(t *testing.T) {
		fc := &fakeClient{
			recentMsgs: []FetchedMessage{{MessageID: "om_newer_msg"}},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q3", ChatID: "oc_grp2", ChatType: "group",
			SenderID: "ou_owner", Content: "@Works Triage 查一下", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		gw.OnExecFinished("self/d_oc_grp2", "x_1", "done", "远端检测到插队")
		if len(fc.patched) != 1 || !strings.Contains(fc.patched[0].cardJSON, "远端检测到插队") {
			t.Fatalf("expected progress card patched in place, got %+v", fc.patched)
		}
		if len(fc.sent) != 1 {
			t.Fatalf("expected no new result card when remote latest message differs, got %+v", fc.sent)
		}
		if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].target != "om_reply_1" || fc.repliedTexts[0].inThread {
			t.Fatalf("expected main-stream lightweight quote notice when remote latest message differs, got %+v", fc.repliedTexts)
		}
	})

	// 4. 远端最新消息仍是进度卡（且跳过已撤回消息）：原地更新且不发引用提醒
	t.Run("in place when remote latest non-deleted message matches progress card", func(t *testing.T) {
		fc := &fakeClient{
			recentMsgs: []FetchedMessage{
				{MessageID: "om_recalled", Deleted: true},
				{MessageID: "om_reply_1"},
			},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q4", ChatID: "oc_p2p2", ChatType: "p2p",
			SenderID: "ou_owner", Content: "查一下",
		})
		gw.OnExecFinished("self/d_oc_p2p2", "x_1", "done", "直接更新")
		if len(fc.sent) != 1 || len(fc.repliedTexts) != 0 || len(fc.patched) != 1 || !strings.Contains(fc.patched[0].cardJSON, "直接更新") {
			t.Fatalf("expected in-place patch without quote notice when latest non-deleted message matches progress card, sent=%d texts=%+v patched=%+v", len(fc.sent), fc.repliedTexts, fc.patched)
		}
	})

	// 5. 原地 PatchCard 失败时自动降级发送新结果卡
	t.Run("fallback to new card when in-place patch fails", func(t *testing.T) {
		fc := &fakeClient{patchErr: errors.New("patch failed")}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q5", ChatID: "oc_p2p3", ChatType: "p2p",
			SenderID: "ou_owner", Content: "查一下",
		})
		gw.OnExecFinished("self/d_oc_p2p3", "x_1", "done", "降级发送结果")
		if len(fc.sent) != 2 || !strings.Contains(fc.sent[1].cardJSON, "降级发送结果") {
			t.Fatalf("expected fallback new result card on patch error, got %+v", fc.sent)
		}
	})

	// 6. 在途 tickProgress 补丁不得覆写 OnExecFinished 的最终结果卡
	t.Run("in-flight progress patch cannot overwrite final result", func(t *testing.T) {
		tickStarted := make(chan struct{})
		releaseTick := make(chan struct{})
		fc := &fakeClient{
			patchHook: func(_ context.Context, _, cardJSON string) error {
				if strings.Contains(cardJSON, "exec_stop") {
					select {
					case <-tickStarted:
					default:
						close(tickStarted)
					}
					<-releaseTick
				}
				return nil
			},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q6", ChatID: "oc_p2p4", ChatType: "p2p",
			SenderID: "ou_owner", Content: "查一下并发",
		})
		// 修改 snapshot 触发 tickProgress 真正发出 PatchCard
		fh.mu.Lock()
		snap := fh.execSnaps["x_1"]
		snap.Tool = "grep"
		fh.execSnaps["x_1"] = snap
		fh.mu.Unlock()

		tickDone := make(chan struct{})
		go func() {
			defer close(tickDone)
			gw.tickProgress(context.Background())
		}()
		<-tickStarted

		finishDone := make(chan struct{})
		go func() {
			defer close(finishDone)
			gw.OnExecFinished("self/d_oc_p2p4", "x_1", "done", "最终唯一结果")
		}()
		time.Sleep(30 * time.Millisecond)
		close(releaseTick)
		<-tickDone
		<-finishDone

		fc.mu.Lock()
		defer fc.mu.Unlock()
		if len(fc.patched) < 2 {
			t.Fatalf("expected both tick and final patches, got %d", len(fc.patched))
		}
		last := fc.patched[len(fc.patched)-1]
		if !strings.Contains(last.cardJSON, "最终唯一结果") {
			t.Fatalf("final patch must be the result card, got: %s", last.cardJSON)
		}
	})

	// 7. 原地补丁超时后，降级发送新结果卡仍拥有独立未过期上下文
	t.Run("fallback reply keeps fresh context after in-place patch timeout", func(t *testing.T) {
		var replyCtxErr error
		fc := &fakeClient{
			patchHook: func(_ context.Context, _, _ string) error {
				return context.DeadlineExceeded
			},
			replyHook: func(ctx context.Context, _ string, _ bool, _ string) error {
				replyCtxErr = ctx.Err()
				return nil
			},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q7", ChatID: "oc_p2p5", ChatType: "p2p",
			SenderID: "ou_owner", Content: "查一下超时降级",
		})
		gw.OnExecFinished("self/d_oc_p2p5", "x_1", "done", "超时降级结果")
		if replyCtxErr != nil {
			t.Fatalf("expected fresh context for fallback reply, got %v", replyCtxErr)
		}
		if len(fc.sent) != 2 || !strings.Contains(fc.sent[1].cardJSON, "超时降级结果") {
			t.Fatalf("expected fallback result card sent, got %+v", fc.sent)
		}
	})

	// 8. 群聊重试保留原失败卡、新建同话题进度卡，完成时按话题列表检查最新消息并原地更新新卡
	t.Run("group retry preserves thread scope", func(t *testing.T) {
		threadBot := NormalizeBot(BotConfig{
			ID: "lbot_t", Name: "Works Triage", Profile: "bot-a", Enabled: true,
			WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk,
			TriggerPolicy: TriggerSelf,
		})
		fc := &fakeClient{
			threadMsgs: []FetchedMessage{{MessageID: "om_reply_2"}},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{threadBot}})

		gw.HandleMessage(context.Background(), threadBot, MessageEvent{
			MessageID: "om_t1", ChatID: "oc_grp_t", ChatType: "group", ThreadID: "omt_1",
			SenderID: "ou_owner", Content: "@Works Triage 查话题", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		now := time.Now()
		fh.mu.Lock()
		fh.execSnaps["x_retry"] = ExecSnap{ID: "x_retry", Discussion: "self/d_oc_grp_t", Agent: "antigravity", Workspace: "Works/main", State: "running", StartedAt: &now}
		fh.mu.Unlock()

		retryVal, _ := json.Marshal(map[string]string{"action": "exec_retry", "botId": threadBot.ID, "execId": "x_1"})
		gw.HandleCardAction(context.Background(), threadBot, CardActionEvent{
			EventID: "ev_retry_1", OperatorID: "ou_owner", ChatID: "oc_grp_t", MessageID: "om_reply_1", ActionValue: string(retryVal),
		})
		gw.OnExecFinished("self/d_oc_grp_t", "x_retry", "done", "话题重试完成")
		if fc.threadCalls == 0 {
			t.Fatalf("expected thread fetcher to be consulted for thread retry")
		}
		if len(fc.sent) != 2 || !fc.sent[1].inThread {
			t.Fatalf("expected retry to send a new in-thread progress card preserving original card, sent=%+v", fc.sent)
		}
		if len(fc.patched) == 0 || fc.patched[len(fc.patched)-1].target != "om_reply_2" || !strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, "话题重试完成") {
			t.Fatalf("expected retry result patched onto new card om_reply_2, patched=%+v", fc.patched)
		}
	})

	// 8b. 群聊主聊天流重试继续发在主聊天流（不变成话题）
	t.Run("group main stream retry stays outside thread", func(t *testing.T) {
		fc := &fakeClient{
			recentMsgs: []FetchedMessage{{MessageID: "om_reply_2"}},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_m1", ChatID: "oc_grp_m", ChatType: "group",
			SenderID: "ou_owner", Content: "@Works Triage 主流查一下", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		gw.OnExecFinished("self/d_oc_grp_m", "x_1", "failed", "临时出错")
		now := time.Now()
		fh.mu.Lock()
		fh.execSnaps["x_retry"] = ExecSnap{ID: "x_retry", Discussion: "self/d_oc_grp_m", Agent: "antigravity", Workspace: "Works/main", State: "running", StartedAt: &now}
		fh.mu.Unlock()

		retryVal, _ := json.Marshal(map[string]string{"action": "exec_retry", "botId": bot.ID, "execId": "x_1"})
		gw.HandleCardAction(context.Background(), bot, CardActionEvent{
			EventID: "ev_retry_main", OperatorID: "ou_owner", ChatID: "oc_grp_m", MessageID: "om_reply_1", ActionValue: string(retryVal),
		})
		gw.OnExecFinished("self/d_oc_grp_m", "x_retry", "done", "主流重试完成")
		if fc.threadCalls != 0 {
			t.Fatalf("main stream retry must not query thread messages, threadCalls=%d", fc.threadCalls)
		}
		if len(fc.sent) != 2 || fc.sent[1].inThread || fc.sent[1].target != "om_m1" {
			t.Fatalf("expected main-stream retry card outside thread replying to om_m1, sent=%+v", fc.sent)
		}
	})

	// 9. 空正文手动停止时若 PatchCard 失败，降级发送新结果卡，不留僵尸停止按钮
	t.Run("manual stop patch failure falls back to new card", func(t *testing.T) {
		fc := &fakeClient{patchErr: errors.New("patch timeout")}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q9", ChatID: "oc_p2p9", ChatType: "p2p",
			SenderID: "ou_owner", Content: "查一下",
		})
		gw.OnExecFinished("self/d_oc_p2p9", "x_1", "stopped", "stopped by the user")
		if len(fc.sent) != 2 {
			t.Fatalf("expected fallback result card when stopped patch fails, got %+v", fc.sent)
		}
	})

	// 10. interrupted 结局插队时引用提醒与失败卡分类保持一致
	t.Run("interrupted outcome uses failure quote notice", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q10", ChatID: "oc_grp10", ChatType: "group",
			SenderID: "ou_owner", Content: "@Works Triage 查一下", Mentions: []MessageMention{{Name: "Works Triage"}},
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_chatter10", ChatID: "oc_grp10", ChatType: "group",
			SenderID: "ou_colleague", Content: "插一句话",
		})
		gw.OnExecFinished("self/d_oc_grp10", "x_1", "interrupted", "执行中断")
		if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].inThread || fc.repliedTexts[0].text != tr("Execution failed — tap the quote above for details")+" — 查一下" {
			t.Fatalf("expected failure quote notice for interrupted outcome, got %+v", fc.repliedTexts)
		}
	})
}

func TestGatewayP2PStagedAttachments(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID: "lbot_1", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk,
		TriggerPolicy: TriggerSelf,
	})

	t.Run("file then reply instruction merges once without duplicate parent fetch", func(t *testing.T) {
		fc := &fakeClient{
			fetchedMsgs: map[string]FetchedMessage{
				"om_file_1": {MessageID: "om_file_1", MsgType: "file", Content: "[file] helper.zip"},
			},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		// 1. 单聊先发纯文件：只暂存并回暂存卡，不触发执行也不提前下载
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID:   "om_file_1",
			ChatID:      "oc_p2p_1",
			ChatType:    "p2p",
			SenderID:    "ou_owner",
			MessageType: "file",
			RawContent:  json.RawMessage(`{"file_key":"file_k1","file_name":"helper-2.1.10.zip"}`),
		})
		if len(fh.posted) != 0 {
			t.Fatalf("standalone file in p2p must not trigger execution immediately, posted=%v", fh.posted)
		}
		if len(fc.downloadCalls) != 0 {
			t.Fatalf("standalone file should defer download until submission, downloads=%v", fc.downloadCalls)
		}
		if len(fc.sent) != 1 || !strings.Contains(fc.sent[0].cardJSON, "helper-2.1.10.zip") || !strings.Contains(fc.sent[0].cardJSON, "staged_send") {
			t.Fatalf("expected staged attachment card with filename and actions, got %+v", fc.sent)
		}

		// 2. 紧接着引用回复该文件下达指令：合并附件、保留原始文件名、不重复拉取父消息、收拢暂存卡
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID:   "om_text_1",
			ParentID:    "om_file_1",
			ChatID:      "oc_p2p_1",
			ChatType:    "p2p",
			SenderID:    "ou_owner",
			MessageType: "text",
			Content:     "Analyze the plugin mechanism",
		})
		if len(fh.posted) != 1 || !strings.Contains(fh.posted[0], "Analyze the plugin mechanism") {
			t.Fatalf("expected single merged post, got %v", fh.posted)
		}
		if len(fh.postedAtts) != 1 || len(fh.postedAtts[0]) != 1 || filepath.Base(fh.postedAtts[0][0]) != "helper-2.1.10.zip" {
			t.Fatalf("expected attachment preserving original filename, got %+v", fh.postedAtts)
		}
		if fc.getMsgCalls != 0 {
			t.Fatalf("parent file already covered by staged batch should not be re-fetched, getMsgCalls=%d", fc.getMsgCalls)
		}
		if len(fc.patched) != 1 || strings.Contains(fc.patched[0].cardJSON, "staged_send") {
			t.Fatalf("expected staged card to be closed after submission, patched=%+v", fc.patched)
		}
	})

	t.Run("multiple attachments patch one card, slash command preserves staged, plain text merges all", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_f1", ChatID: "oc_p2p_2", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "file", RawContent: json.RawMessage(`{"file_key":"fk_a","file_name":"crash.log"}`),
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_img1", ChatID: "oc_p2p_2", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "image", RawContent: json.RawMessage(`{"image_key":"ik_b"}`),
		})
		if len(fc.sent) != 1 {
			t.Fatalf("second attachment should patch existing staged card instead of spamming, sent=%d", len(fc.sent))
		}
		if len(fc.patched) != 1 || !strings.Contains(fc.patched[0].cardJSON, "crash.log") {
			t.Fatalf("expected staged card patch containing crash.log, patched=%+v", fc.patched)
		}

		// /status 不消费暂存附件
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_status", ChatID: "oc_p2p_2", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "/status",
		})
		if len(fh.posted) != 0 {
			t.Fatalf("/status should not submit staged attachments")
		}

		// 直接发文字指令（不引用回复）合并全部 2 个附件
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_go", ChatID: "oc_p2p_2", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Compare log and screenshot",
		})
		if len(fh.posted) != 1 || len(fh.postedAtts[0]) != 2 {
			t.Fatalf("expected 2 merged attachments, posted=%d atts=%+v", len(fh.posted), fh.postedAtts)
		}
		if filepath.Base(fh.postedAtts[0][0]) != "crash.log" || filepath.Base(fh.postedAtts[0][1]) != "ik_b" {
			t.Fatalf("unexpected merged attachment names: %+v", fh.postedAtts[0])
		}
	})

	t.Run("send now button submits staged attachments in place", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_img_only", ChatID: "oc_p2p_3", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "image", RawContent: json.RawMessage(`{"image_key":"ik_only"}`),
		})
		// 提取 batchId
		var batchID string
		gw.mu.Lock()
		for _, b := range gw.staged {
			batchID = b.id
		}
		gw.mu.Unlock()
		if batchID == "" {
			t.Fatal("expected staged batch to exist")
		}

		sendVal, _ := json.Marshal(map[string]string{"action": "staged_send", "botId": bot.ID, "batchId": batchID})
		gw.HandleCardAction(context.Background(), bot, CardActionEvent{
			EventID: "ev_send_now", OperatorID: "ou_owner", ChatID: "oc_p2p_3",
			MessageID: "om_reply_1", ActionValue: string(sendVal),
		})
		if len(fh.posted) != 1 || len(fh.postedAtts[0]) != 1 {
			t.Fatalf("expected staged_send to post 1 attachment, posted=%d atts=%+v", len(fh.posted), fh.postedAtts)
		}
		if len(fc.patched) != 1 || !strings.Contains(fc.patched[0].cardJSON, "exec_stop") {
			t.Fatalf("expected staged card to be patched into progress card, patched=%+v", fc.patched)
		}
	})

	t.Run("cancel button and TTL expiry prevent stale merge", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		now := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.nowFn = func() time.Time { return now }
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		// 1. 取消按钮清空暂存
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_c1", ChatID: "oc_p2p_4", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "file", RawContent: json.RawMessage(`{"file_key":"fk_c1","file_name":"wrong.zip"}`),
		})
		var batchID string
		gw.mu.Lock()
		for _, b := range gw.staged {
			batchID = b.id
		}
		gw.mu.Unlock()
		cancelVal, _ := json.Marshal(map[string]string{"action": "staged_cancel", "botId": bot.ID, "batchId": batchID})
		gw.HandleCardAction(context.Background(), bot, CardActionEvent{
			EventID: "ev_cancel_1", OperatorID: "ou_owner", ChatID: "oc_p2p_4",
			MessageID: "om_reply_1", ActionValue: string(cancelVal),
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_t1", ChatID: "oc_p2p_4", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Normal question",
		})
		if len(fh.posted) != 1 || len(fh.postedAtts[0]) != 0 {
			t.Fatalf("cancelled attachment must not be merged, atts=%+v", fh.postedAtts)
		}

		// 2. 超过 TTL 后自动过期，不合并到后续消息
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_exp1", ChatID: "oc_p2p_4", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "file", RawContent: json.RawMessage(`{"file_key":"fk_exp","file_name":"old.zip"}`),
		})
		now = now.Add(pendingAttachTTL + time.Minute)
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_t2", ChatID: "oc_p2p_4", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Later unrelated question",
		})
		if len(fh.posted) != 2 || len(fh.postedAtts[1]) != 0 {
			t.Fatalf("expired attachment must not be merged, atts=%+v", fh.postedAtts)
		}
	})

	t.Run("concurrent stage and immediate text leaves no orphan card", func(t *testing.T) {
		replyEntered := make(chan struct{})
		releaseReply := make(chan struct{})
		fc := &fakeClient{}
		fc.replyHook = func(_ context.Context, msgID string, _ bool, _ string) error {
			if msgID == "om_race_file" {
				close(replyEntered)
				<-releaseReply
			}
			return nil
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			gw.HandleMessage(context.Background(), bot, MessageEvent{
				MessageID: "om_race_file", ChatID: "oc_p2p_race", ChatType: "p2p", SenderID: "ou_owner",
				MessageType: "file", RawContent: json.RawMessage(`"{\"file_key\":\"fk_race\",\"file_name\":\"race.zip\"}"`),
			})
		}()
		<-replyEntered

		// 文件暂存卡尚未返回时，文字消息到达并消费该暂存批次
		textDone := make(chan struct{})
		go func() {
			defer close(textDone)
			gw.HandleMessage(context.Background(), bot, MessageEvent{
				MessageID: "om_race_txt", ParentID: "om_race_file", ChatID: "oc_p2p_race", ChatType: "p2p", SenderID: "ou_owner",
				MessageType: "text", Content: "Analyze race.zip",
			})
		}()
		// 放行第一次 ReplyCard，closeStagedCard 应等 cardMu 拿到 cardMsgID 后将其收拢
		close(releaseReply)
		wg.Wait()
		<-textDone

		if len(fh.posted) != 1 || len(fh.postedAtts[0]) != 1 || filepath.Base(fh.postedAtts[0][0]) != "race.zip" {
			t.Fatalf("expected double-encoded JSON raw_content to merge with filename race.zip, posted=%v atts=%+v", fh.posted, fh.postedAtts)
		}
		if len(fc.patched) == 0 || strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, "staged_send") {
			t.Fatalf("expected staged card to be closed after race, patched=%+v", fc.patched)
		}
	})

	t.Run("fallback to GetMessage when event lacks file_key and stale button closes card", func(t *testing.T) {
		fc := &fakeClient{
			fetchedMsgs: map[string]FetchedMessage{
				"om_nokey": {
					MessageID: "om_nokey",
					MsgType:   "file",
					Content:   "[file] dump.bin",
					Resources: []struct {
						Key       string `json:"key"`
						Type      string `json:"type"`
						LocalPath string `json:"local_path"`
						Error     bool   `json:"error"`
					}{{Key: "fk_mget", Type: "file", LocalPath: "dump.bin"}},
				},
			},
		}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

		// 仅含渲染文本、无 raw_content/file_key 时也应暂存，提交时通过 GetMessage 拉取
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_nokey", ChatID: "oc_p2p_5", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "file", Content: "[file] dump.bin",
		})
		if len(fh.posted) != 0 {
			t.Fatalf("file without raw_content should still stage instead of running immediately")
		}
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_nokey_go", ChatID: "oc_p2p_5", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Inspect it",
		})
		if len(fh.posted) != 1 || len(fh.postedAtts[0]) != 1 || filepath.Base(fh.postedAtts[0][0]) != "dump.bin" {
			t.Fatalf("expected GetMessage fallback attachment dump.bin, atts=%+v", fh.postedAtts)
		}

		// 重启后内存暂存丢失时，点击旧卡片按钮应能收拢旧卡
		patchedBefore := len(fc.patched)
		staleVal, _ := json.Marshal(map[string]string{"action": "staged_send", "botId": bot.ID, "batchId": "sb_missing"})
		gw.HandleCardAction(context.Background(), bot, CardActionEvent{
			EventID: "ev_stale_btn", OperatorID: "ou_owner", ChatID: "oc_p2p_5",
			MessageID: "om_old_staged_card", ActionValue: string(staleVal),
		})
		if len(fc.patched) != patchedBefore+1 || strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, "staged_send") {
			t.Fatalf("expected stale staged card button to close old card, patched=%+v", fc.patched)
		}
	})
}

func TestGatewayTextDebounceAndStageCoalescing(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID: "lbot_1", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk,
		TriggerPolicy: TriggerSelf,
	})

	t.Run("rapid text messages coalesce into one turn with staged file", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 40 * time.Millisecond
		gw.debounceMax = 300 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		// 先发一个纯文件进入暂存，再连发两句文字
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_df1", ChatID: "oc_p2p_deb", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "file", RawContent: json.RawMessage(`{"file_key":"fk_deb","file_name":"trace.log"}`),
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_dt1", ParentID: "om_df1", ChatID: "oc_p2p_deb", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "First line",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_dt2", ChatID: "oc_p2p_deb", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Second line",
		})

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			fc.mu.Lock()
			sentN := len(fc.sent)
			fc.mu.Unlock()
			if sentN >= 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		fh.mu.Lock()
		posted := append([]string(nil), fh.posted...)
		atts := append([][]string(nil), fh.postedAtts...)
		fh.mu.Unlock()
		if len(posted) != 1 || !strings.Contains(posted[0], "First line\nSecond line") || !strings.Contains(posted[0], "parent_id=om_df1") {
			t.Fatalf("expected coalesced prompt preserving first parent_id, got %v", posted)
		}
		if len(atts) != 1 || len(atts[0]) != 1 || filepath.Base(atts[0][0]) != "trace.log" {
			t.Fatalf("expected staged trace.log merged with debounced text, got %+v", atts)
		}
		fc.mu.Lock()
		lastSent := fc.sent[len(fc.sent)-1]
		fc.mu.Unlock()
		if lastSent.target != "om_dt2" {
			t.Fatalf("expected progress card replying to latest message om_dt2, got %q", lastSent.target)
		}
	})

	t.Run("distinct parent replies do not coalesce in debounce window", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 40 * time.Millisecond
		gw.debounceMax = 300 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_rep_1", ParentID: "om_inc_1", ChatID: "oc_p2p_rep", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "查第一条报障",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_rep_2", ParentID: "om_inc_2", ChatID: "oc_p2p_rep", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "查第二条报障",
		})

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			fh.mu.Lock()
			n := len(fh.posted)
			fh.mu.Unlock()
			if n >= 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		fh.mu.Lock()
		posted := append([]string(nil), fh.posted...)
		fh.mu.Unlock()
		if len(posted) != 2 || !strings.Contains(posted[0], "parent_id=om_inc_1") || !strings.Contains(posted[1], "parent_id=om_inc_2") {
			t.Fatalf("distinct parent replies must dispatch separately in order, got %v", posted)
		}
	})

	t.Run("slash /new cancels pending debounced text", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 60 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_cancel_t1", ChatID: "oc_p2p_deb2", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Abort me",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_cancel_new", ChatID: "oc_p2p_deb2", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "/new",
		})
		time.Sleep(120 * time.Millisecond)

		fh.mu.Lock()
		n := len(fh.posted)
		fh.mu.Unlock()
		if n != 0 {
			t.Fatalf("expected /new to cancel pending debounced text, posted=%d", n)
		}
	})

	t.Run("non-debounceable post message prepends pending debounced text in order", func(t *testing.T) {
		fc := &fakeClient{}
		fh := newFakeHost()
		gw := NewGateway(t.TempDir(), fc, fh)
		gw.debounceWindow = 80 * time.Millisecond
		gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
		defer gw.Stop()

		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_ord_1", ChatID: "oc_p2p_deb3", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "text", Content: "Context line",
		})
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_ord_2", ChatID: "oc_p2p_deb3", ChatType: "p2p", SenderID: "ou_owner",
			MessageType: "post", Content: "Rich post body",
		})
		time.Sleep(120 * time.Millisecond)

		fh.mu.Lock()
		posted := append([]string(nil), fh.posted...)
		fh.mu.Unlock()
		if len(posted) != 1 || !strings.Contains(posted[0], "Context line\nRich post body") {
			t.Fatalf("expected post message to prepend pending text in order, got %v", posted)
		}
	})
}

func TestGatewayQueuedInterruptPrevious(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID: "lbot_1", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk,
		TriggerPolicy: TriggerSelf,
	})
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 先建立已有讨论与正在运行的前序轮次 x_prev
	_, _ = fh.EnsureDiscussion(bot, "oc_p2p_q", "p2p", "dm", true)
	now := time.Now()
	fh.mu.Lock()
	fh.execSnaps["x_prev"] = ExecSnap{ID: "x_prev", Discussion: "self/d_oc_p2p_q", Agent: "antigravity", Workspace: "Works/main", State: "running", StartedAt: &now}
	fh.nextExecID = "x_2"
	fh.nextExecStat = "queued"
	fh.mu.Unlock()

	// 新消息进入排队态，初始进度卡应展示「中止前序并执行」按钮
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q_new", ChatID: "oc_p2p_q", ChatType: "p2p", SenderID: "ou_owner",
		MessageType: "text", Content: "Urgent new task",
	})
	if len(fc.sent) != 1 || !strings.Contains(fc.sent[0].cardJSON, "exec_interrupt_prev") {
		t.Fatalf("expected queued card to show interrupt-previous button, sent=%+v", fc.sent)
	}

	// 同事点击无权中止前序
	intVal, _ := json.Marshal(map[string]string{"action": "exec_interrupt_prev", "botId": bot.ID, "execId": "x_2"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_int_colleague", OperatorID: "ou_colleague", ChatID: "oc_p2p_q", ActionValue: string(intVal),
	})
	if len(fh.stopped) != 0 {
		t.Fatalf("colleague must not interrupt previous execution, stopped=%v", fh.stopped)
	}

	// 主人点击后中止前序轮次 x_prev
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_int_owner", OperatorID: "ou_owner", ChatID: "oc_p2p_q", ActionValue: string(intVal),
	})
	if len(fh.stopped) != 1 || fh.stopped[0] != "x_prev" {
		t.Fatalf("expected owner click to stop x_prev, stopped=%v", fh.stopped)
	}

	// 前序停止、x_2 开始运行后，tickProgress 应自动移除「中止前序并执行」按钮
	fh.mu.Lock()
	fh.execSnaps["x_prev"] = ExecSnap{ID: "x_prev", Discussion: "self/d_oc_p2p_q", Agent: "antigravity", Workspace: "Works/main", State: "stopped"}
	fh.execSnaps["x_2"] = ExecSnap{ID: "x_2", Discussion: "self/d_oc_p2p_q", Agent: "antigravity", Workspace: "Works/main", State: "running", StartedAt: &now}
	fh.mu.Unlock()
	gw.tickProgress(context.Background())
	if len(fc.patched) == 0 || strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, "exec_interrupt_prev") {
		t.Fatalf("expected interrupt-previous button to disappear once running, patched=%+v", fc.patched)
	}
}

type fakeChatOverrideHost struct {
	*fakeHost
	mutated []ChatOverride
}

func (h *fakeChatOverrideHost) MutateChatOverride(botID, chatID string, mutate func(*ChatOverride)) (BotConfig, error) {
	ov := ChatOverride{ChatID: chatID}
	mutate(&ov)
	ov = NormalizeChatOverride(ov)
	h.mutated = append(h.mutated, ov)
	return BotConfig{ID: botID, Chats: []ChatOverride{ov}}, nil
}

func TestGatewayChatOverridesAndSecurity(t *testing.T) {
	customRole := "Focus on Posse development"
	emptyRole := ""
	bot := NormalizeBot(BotConfig{
		ID: "lbot_1", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", Model: "gemini-4", Effort: "high",
		PermissionMode: PermAsk, TriggerPolicy: TriggerSelf,
		Role: "Default Works triage role",
		Chats: []ChatOverride{
			{
				ChatID: "oc_private", Name: "Posse Dev", WorkspaceID: "w_posse",
				Agent: "codex", Role: &customRole, PermissionMode: PermSkip, NoMention: true,
			},
			{
				ChatID: "oc_open_grp", Name: "Team Helper", Role: &emptyRole,
				TriggerPolicy: TriggerGroup, NoMention: true,
			},
		},
	})

	// 1. EffectiveForChat 继承/覆写/无角色/切换 Agent 清空 Model&Effort
	eff, noMention := bot.EffectiveForChat("oc_private")
	if !noMention || eff.Name != "Posse Dev" || eff.WorkspaceID != "w_posse" || eff.Agent != "codex" ||
		eff.Model != "" || eff.Effort != "" || eff.Role != customRole || eff.PermissionMode != PermSkip {
		t.Fatalf("unexpected effective config for oc_private: noMention=%v eff=%+v", noMention, eff)
	}
	effOpen, noMentionOpen := bot.EffectiveForChat("oc_open_grp")
	if !noMentionOpen || effOpen.Role != "" || effOpen.Agent != "antigravity" || effOpen.Model != "gemini-4" {
		t.Fatalf("unexpected effective config for oc_open_grp: noMention=%v eff=%+v", noMentionOpen, effOpen)
	}

	// 2. 免 @ 私有群：无需 @ 直发消息、纯附件走暂存合并、@ 他人不抢话、卡片标题不重复带上群名称
	fc := &fakeClient{}
	fh := &fakeChatOverrideHost{fakeHost: newFakeHost()}
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{cfg: bot, ident: BotIdentity{BotOpenID: "ou_bot_real", BotAppName: "Works Triage"}}
	gw.mu.Unlock()

	// 显式 @ 同事（即使同事名字碰巧与分身名相同）必须忽略
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_other_colleague", ChatID: "oc_private", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "@Posse Dev please check",
		Mentions: []MessageMention{{ID: "ou_colleague_same_name", Name: "Posse Dev"}},
	})
	if len(fh.posted) != 0 {
		t.Fatalf("mentioning colleague by ID in noMention group must be ignored, posted=%v", fh.posted)
	}

	// 免 @ 私有群先发文件 -> 暂存不抢跑，再直接发文字 -> 合并执行且卡片标题使用机器人应用名（不重复拼接群名 Posse Dev）
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_priv_file", ChatID: "oc_private", ChatType: "group", SenderID: "ou_owner",
		MessageType: "file", RawContent: json.RawMessage(`{"file_key":"fk_priv","file_name":"spec.md"}`),
	})
	if len(fh.posted) != 0 {
		t.Fatalf("standalone file in noMention group should stage, posted=%v", fh.posted)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_priv_txt", ChatID: "oc_private", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "Review this spec",
	})
	if len(fh.posted) != 1 || len(fh.postedAtts[0]) != 1 || filepath.Base(fh.postedAtts[0][0]) != "spec.md" {
		t.Fatalf("expected merged file + text in noMention group, posted=%v atts=%+v", fh.posted, fh.postedAtts)
	}
	lastCard := fc.sent[len(fc.sent)-1].cardJSON
	if !strings.Contains(lastCard, "Works Triage") || strings.Contains(lastCard, "Posse Dev") {
		t.Fatalf("expected progress card title to use bot name without redundant group name, got %s", lastCard)
	}

	// 3. 安全边界：全群可触发的群里，非主人仍不能执行管理类斜杠命令 /agent /ws /new /mention /role
	for _, cmd := range []string{"/agent codex", "/ws w_posse", "/new", "/mention on", "/role hack"} {
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_nonowner_" + cmd, ChatID: "oc_open_grp", ChatType: "group", SenderID: "ou_colleague",
			MessageType: "text", Content: cmd,
		})
	}
	if fh.switched != "" || fh.switchedWS != "" || len(fh.mutated) != 0 {
		t.Fatalf("non-owner must not execute privileged slash commands, switched=%q ws=%q mutated=%+v", fh.switched, fh.switchedWS, fh.mutated)
	}
	// 但具备触发权的群成员可执行 /stop 止损（不会静默吞掉）
	sentBeforeStop := len(fc.sent)
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_nonowner_stop", ChatID: "oc_open_grp", ChatType: "group", SenderID: "ou_colleague",
		MessageType: "text", Content: "/stop",
	})
	if len(fc.sent) <= sentBeforeStop {
		t.Fatalf("expected authorized group member /stop to reply instead of silent drop")
	}

	// 4. 主人在群内执行 /mention off 与 /role <角色名> 成功写入；未知角色不写
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_owner_mention", ChatID: "oc_open_grp", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "/mention off",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_owner_role", ChatID: "oc_open_grp", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "/role qa",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_owner_role_bad", ChatID: "oc_open_grp", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "/role nobody",
	})
	if len(fh.mutated) != 2 || !fh.mutated[0].NoMention || fh.mutated[1].TargetBotID != "role_qa" {
		t.Fatalf("expected owner /mention off and /role qa mutations, got %+v", fh.mutated)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_owner_role_inherit", ChatID: "oc_open_grp", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "/role inherit",
	})
	if len(fh.mutated) != 3 || fh.mutated[2].TargetBotID != "" {
		t.Fatalf("expected /role inherit to clear chat role, got %+v", fh.mutated)
	}

	// 5. parseBotChats 解析真实 +chat-list 输出
	res, err := parseBotChats([]byte(`{"ok":true,"data":{"chats":[{"chat_id":"oc_1","name":"Group A"},{"chat_id":"oc_1","name":"Dup"},{"chat_id":"oc_2","name":""}],"has_more":true}}`))
	if err != nil || !res.HasMore || len(res.Chats) != 2 || res.Chats[0].Name != "Group A" || res.Chats[1].Name != "oc_2" {
		t.Fatalf("unexpected parseBotChats result: %+v err=%v", res, err)
	}

	// 6. 仅文本事件：句中 @同事 不抢话；@OpsSupport 不误匹配名为 Ops 的机器人
	opsBot := NormalizeBot(BotConfig{ID: "lbot_ops", Name: "Ops", Profile: "bot-ops", Enabled: true})
	if isMentioningBot(opsBot, BotIdentity{BotAppName: "Ops"}, MessageEvent{Content: "@OpsSupport help"}) {
		t.Fatalf("@OpsSupport must not match bot named Ops")
	}
	if !isMentioningOthersOnly(bot, BotIdentity{BotAppName: "Works Triage"}, MessageEvent{Content: "Thanks, @Alice please check"}) {
		t.Fatalf("mid-sentence @Alice without Mentions array must be treated as mentioning others")
	}
	if isMentioningOthersOnly(bot, BotIdentity{BotAppName: "Works Triage"}, MessageEvent{Content: "email test@example.com please check"}) {
		t.Fatalf("email address must not be treated as @mention")
	}

	// 7. 删除机器人后，待防抖文本消息必须丢弃，不得沿用旧快照派发
	fcDel := &fakeClient{}
	fhDel := newFakeHost()
	gwDel := NewGateway(t.TempDir(), fcDel, fhDel)
	gwDel.debounceWindow = 50 * time.Millisecond
	gwDel.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gwDel.Stop()
	gwDel.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_del_1", ChatID: "oc_private", ChatType: "group", SenderID: "ou_owner",
		MessageType: "text", Content: "Should drop after bot deleted",
	})
	gwDel.Reload(Config{OwnerOpenID: "ou_owner", Bots: nil})
	time.Sleep(100 * time.Millisecond)
	fhDel.mu.Lock()
	delPosted := len(fhDel.posted)
	fhDel.mu.Unlock()
	if delPosted != 0 {
		t.Fatalf("debounced text must be dropped when bot is deleted, posted=%d", delPosted)
	}

	// 8. 旧选择器卡在无活跃绑定时不重建失效绑定，改为过期提示
	staleSwitchVal, _ := json.Marshal(map[string]string{"action": "switch_ws", "botId": bot.ID, "chatId": "oc_expired_chat", "workspaceId": "w_posse"})
	patchedBefore := len(fc.patched)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_stale_sw", OperatorID: "ou_owner", ChatID: "oc_expired_chat", MessageID: "om_picker_old", ActionValue: string(staleSwitchVal),
	})
	if len(fc.patched) != patchedBefore+1 || fh.switchedWS != "" {
		t.Fatalf("stale picker must expire without creating binding, switchedWS=%q patched=%+v", fh.switchedWS, fc.patched)
	}
}

type fakeIdentityClient struct {
	fakeClient
	mu    sync.Mutex
	calls int
	ident BotIdentity
	err   error
	block chan struct{}
}

func (f *fakeIdentityClient) BotIdentity(ctx context.Context, _ string) (BotIdentity, error) {
	f.mu.Lock()
	f.calls++
	blk := f.block
	ident, err := f.ident, f.err
	f.mu.Unlock()
	if blk != nil {
		select {
		case <-blk:
		case <-ctx.Done():
			return BotIdentity{}, ctx.Err()
		}
	}
	return ident, err
}

func TestGroupMentionByAppIDAndBotIdentityLazyRefresh(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID:            "lbot_cli",
		Name:          "Works Triage",
		Profile:       "cli_a945f8f32b38dcd4",
		Enabled:       true,
		WorkspaceID:   "w_works",
		Agent:         "antigravity",
		TriggerPolicy: TriggerGroup,
	})

	// 1. 已知 BotAppID 时，mentions[].id 为 cli_... 精确命中本机器人（即使本地配置名不同）
	if !isMentioningBot(bot, BotIdentity{BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"}, MessageEvent{
		Content:  "@Feishu CLI hello",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "cli_a945f8f32b38dcd4", Name: "Feishu CLI"}},
	}) {
		t.Fatalf("expected cli_ mention matching BotAppID to trigger")
	}

	// 2. 群内另一个机器人（cli_other）必须忽略，即使同名
	if isMentioningBot(bot, BotIdentity{BotOpenID: "ou_self", BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"}, MessageEvent{
		Content:  "@Feishu CLI hello",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "cli_other_bot", Name: "Feishu CLI"}},
	}) {
		t.Fatalf("mention of another bot appId must be ignored")
	}

	// 3. 仅有 BotAppID、BotOpenID 临时为空时：遇 ou_ 仍可按 BotAppName 回退，遇 cli_other 仍严格拒绝；
	//    混合 mentions（同时 @ 同名的 cli_other 和无关的 ou_colleague）不得因 ou_ 命名空间未知而放行 cli_other。
	partial := BotIdentity{BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"}
	if !isMentioningBot(bot, partial, MessageEvent{
		Content:  "@Feishu CLI hello",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_self", Name: "Feishu CLI"}},
	}) {
		t.Fatalf("partial identity without BotOpenID should fall back to BotAppName for ou_ mentions")
	}
	if isMentioningBot(bot, partial, MessageEvent{
		Content:  "@Feishu CLI hello",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "cli_other_bot", Name: "Feishu CLI"}},
	}) {
		t.Fatalf("partial identity with BotAppID must still reject other cli_ mentions")
	}
	if isMentioningBot(bot, partial, MessageEvent{
		Content: "@Feishu CLI @Alice hello",
		Mentions: []MessageMention{
			{Key: "@_user_1", ID: "cli_other_bot", Name: "Feishu CLI"},
			{Key: "@_user_2", ID: "ou_colleague", Name: "Alice"},
		},
	}) {
		t.Fatalf("mixed mentions must keep per-mention known-ID veto and not fall back cli_other by name")
	}

	// 4. 并发刷新 singleflight：两条群消息并发到达时只调 1 次 BotIdentity，且双方都等待刷新结果并命中；
	//    sender_type=bot 被忽略；reply_to 归一化到 ParentID。
	release := make(chan struct{})
	fc := &fakeIdentityClient{
		ident: BotIdentity{BotOpenID: "ou_bot_real", BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"},
		block: release,
	}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{cfg: bot, cancel: func() {}, identTriedAt: time.Now().Add(-time.Minute)}
	gw.mu.Unlock()

	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_from_other_bot", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_other_bot", SenderType: "bot",
		MessageType: "text", Content: "@Feishu CLI ping",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot_real", Name: "Feishu CLI"}},
	})
	if len(fh.posted) != 0 {
		t.Fatalf("messages from sender_type=bot must be ignored, posted=%v", fh.posted)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_from_user_1", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_owner", SenderType: "user",
			ReplyTo:     "om_parent_1",
			MessageType: "text", Content: "@Feishu CLI check 710",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot_real", Name: "Feishu CLI"}},
		})
	}()
	go func() {
		defer wg.Done()
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_from_user_2", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_owner", SenderType: "user",
			MessageType: "text", Content: "@Feishu CLI check 711",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot_real", Name: "Feishu CLI"}},
		})
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	fh.mu.Lock()
	postedCopy := append([]string(nil), fh.posted...)
	fh.mu.Unlock()
	if len(postedCopy) != 2 {
		t.Fatalf("expected both concurrent group mentions to wait for singleflight refresh and post, got %d: %v", len(postedCopy), postedCopy)
	}
	foundParent := false
	for _, p := range postedCopy {
		if strings.Contains(p, "parent_id=om_parent_1") {
			foundParent = true
		}
	}
	if !foundParent {
		t.Fatalf("expected reply_to normalized into parent_id=om_parent_1, posted=%v", postedCopy)
	}
	if fc.calls != 1 {
		t.Fatalf("expected singleflight BotIdentity refresh to call once, got %d", fc.calls)
	}

	// 5. 换 Profile 后，带着旧 Profile 的事件必须被拒绝，不得借用新 runner 的身份执行
	newBot := bot
	newBot.Profile = "cli_new_profile"
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{newBot}})
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{
		cfg:    newBot,
		cancel: func() {},
		ident:  BotIdentity{BotOpenID: "ou_new_bot", BotAppID: "cli_new_profile", BotAppName: "New Bot"},
	}
	gw.mu.Unlock()
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_stale_profile", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_owner", SenderType: "user",
		MessageType: "text", Content: "@New Bot stale",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_new_bot", Name: "New Bot"}},
	})
	fh.mu.Lock()
	afterStale := len(fh.posted)
	fh.mu.Unlock()
	if afterStale != 2 {
		t.Fatalf("stale event with old profile must be rejected after reload, posted=%d", afterStale)
	}

	// 6. 阻塞刷新期间修改 OwnerOpenID 或删除/换 Profile：等待返回后按最新配置拒绝旧主人与防抖批次
	relOwner := make(chan struct{})
	fcOwner := &fakeIdentityClient{
		ident: BotIdentity{BotOpenID: "ou_bot_real", BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"},
		block: relOwner,
	}
	fhOwner := newFakeHost()
	gwOwner := NewGateway(t.TempDir(), fcOwner, fhOwner)
	selfBot := bot
	selfBot.TriggerPolicy = TriggerSelf
	gwOwner.Reload(Config{OwnerOpenID: "ou_old_owner", Bots: []BotConfig{selfBot}})
	gwOwner.mu.Lock()
	gwOwner.runners[selfBot.ID] = &botRunner{cfg: selfBot, cancel: func() {}, identTriedAt: time.Now().Add(-time.Minute)}
	gwOwner.mu.Unlock()

	doneOwner := make(chan struct{})
	go func() {
		defer close(doneOwner)
		gwOwner.HandleMessage(context.Background(), selfBot, MessageEvent{
			MessageID: "om_old_owner_cmd", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_old_owner", SenderType: "user",
			MessageType: "text", Content: "@Feishu CLI check",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot_real", Name: "Feishu CLI"}},
		})
	}()
	time.Sleep(20 * time.Millisecond)
	gwOwner.Reload(Config{OwnerOpenID: "ou_new_owner", Bots: []BotConfig{selfBot}})
	close(relOwner)
	<-doneOwner
	fhOwner.mu.Lock()
	if len(fhOwner.posted) != 0 {
		fhOwner.mu.Unlock()
		t.Fatalf("old owner must be rejected when OwnerOpenID changes during identity refresh")
	}
	fhOwner.mu.Unlock()

	// 7. 身份暂时失败（或仅获 AppID、缺 OpenID）时，一次性投递的合法 ou_ @ 会在身份恢复后自动延迟重判并执行，无需外部重投
	fcRetry := &fakeIdentityClient{ident: BotIdentity{BotAppID: "cli_a945f8f32b38dcd4"}}
	fhRetry := newFakeHost()
	gwRetry := NewGateway(t.TempDir(), fcRetry, fhRetry)
	gwRetry.identityRetryDelay = 15 * time.Millisecond
	gwRetry.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gwRetry.mu.Lock()
	gwRetry.runners[bot.ID] = &botRunner{cfg: bot, cancel: func() {}}
	gwRetry.mu.Unlock()

	retryCtx, retryCancel := context.WithCancel(context.Background())
	defer retryCancel()
	retryEv := MessageEvent{
		MessageID: "om_once_only_1", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_owner", SenderType: "user",
		MessageType: "text", Content: "@Feishu CLI retry me",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot_real", Name: "Feishu CLI"}},
	}
	// 只投递一次：首次因缺少 BotOpenID 与 BotAppName 无法确定，进入有界延迟重判
	gwRetry.HandleMessage(retryCtx, bot, retryEv)
	fhRetry.mu.Lock()
	initialPosted := len(fhRetry.posted)
	fhRetry.mu.Unlock()
	if initialPosted != 0 {
		t.Fatalf("expected initial delivery with partial identity to defer, posted=%d", initialPosted)
	}
	// 随后身份接口恢复，无需再次调用 HandleMessage，后台重判自动命中并派发
	fcRetry.mu.Lock()
	fcRetry.ident = BotIdentity{BotOpenID: "ou_bot_real", BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"}
	fcRetry.mu.Unlock()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		fhRetry.mu.Lock()
		n := len(fhRetry.posted)
		fhRetry.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fhRetry.mu.Lock()
	retryPosted := len(fhRetry.posted)
	fhRetry.mu.Unlock()
	if retryPosted != 1 {
		t.Fatalf("expected single-delivery message to succeed automatically after identity recovers, posted=%d", retryPosted)
	}

	// 8. 防抖 flush 在阻塞刷新身份期间被换 Profile，返回后必须丢弃旧批次
	relFlush := make(chan struct{})
	fcFlush := &fakeIdentityClient{
		ident: BotIdentity{BotOpenID: "ou_bot_real", BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"},
		block: relFlush,
	}
	fhFlush := newFakeHost()
	gwFlush := NewGateway(t.TempDir(), fcFlush, fhFlush)
	gwFlush.debounceWindow = 10 * time.Millisecond
	gwFlush.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gwFlush.mu.Lock()
	gwFlush.runners[bot.ID] = &botRunner{
		cfg:          bot,
		cancel:       func() {},
		ident:        BotIdentity{BotAppID: "cli_a945f8f32b38dcd4", BotAppName: "Feishu CLI"},
		identTriedAt: time.Now(), // 入队时不触发刷新
	}
	gwFlush.mu.Unlock()

	gwFlush.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_deb_reload", ChatID: "oc_grp", ChatType: "group", SenderID: "ou_owner", SenderType: "user",
		MessageType: "text", Content: "@Feishu CLI debounced",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "cli_a945f8f32b38dcd4", Name: "Feishu CLI"}},
	})
	gwFlush.mu.Lock()
	gwFlush.runners[bot.ID].identTriedAt = time.Now().Add(-time.Minute) // 到期 flush 时触发阻塞刷新
	gwFlush.mu.Unlock()
	time.Sleep(35 * time.Millisecond)
	reloadedBot := bot
	reloadedBot.Profile = "cli_other_profile"
	gwFlush.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{reloadedBot}})
	close(relFlush)
	time.Sleep(30 * time.Millisecond)
	fhFlush.mu.Lock()
	if len(fhFlush.posted) != 0 {
		fhFlush.mu.Unlock()
		t.Fatalf("debounced flush must drop batch when profile changes during identity refresh")
	}
	fhFlush.mu.Unlock()
}

func TestFormatModelLabel(t *testing.T) {
	cases := []struct {
		agent, model, effort, want string
	}{
		{"antigravity", "", "", "antigravity"},
		{"antigravity", "", "high", "antigravity (high)"},
		{"antigravity", "Gemini 4 Neon (Medium)", "", "Gemini 4 Neon (Medium)"},
		{"antigravity", "Gemini 4 Neon (Medium)", "medium", "Gemini 4 Neon (Medium)"},
		{"antigravity", "Gemini 4 Neon (Medium)", "high", "Gemini 4 Neon (high)"},
		{"codex", "gpt-6.2-sol", "high", "gpt-6.2-sol (high)"},
		{"codex", "gpt-6.2-sol (Ultra)", "ultra", "gpt-6.2-sol (Ultra)"},
		{"claude", "claude-opus-4-8 (1M context)", "xhigh", "claude-opus-4-8 (xhigh)"},
	}
	for _, tc := range cases {
		if got := FormatModelLabel(tc.agent, tc.model, tc.effort); got != tc.want {
			t.Errorf("FormatModelLabel(%q, %q, %q) = %q, want %q", tc.agent, tc.model, tc.effort, got, tc.want)
		}
	}
}

func TestQuestionCardLayoutAndMultiForm(t *testing.T) {
	// 1. 单选短选项横排（column_set），长选项或多于 3 项自动转纵向全宽按钮
	shortCard := BuildQuestionCard("b1", "Bot", "agy", "q_short", "Deploy?", []string{"prod", "staging"}, false, "")
	if !strings.Contains(shortCard, `"tag":"column_set"`) || !strings.Contains(shortCard, `"type":"primary_filled"`) {
		t.Fatalf("short choices should render horizontal buttonRow with primary_filled: %s", shortCard)
	}
	longChoices := []string{"A 宋保 | 历史同问题处理人", "B 翁杰杰 | 近90天该仓高频提交", "不分配"}
	stackedCard := BuildQuestionCard("b1", "Bot", "agy", "q_long", "Assign who?", longChoices, false, "")
	if strings.Contains(stackedCard, `"tag":"column_set"`) {
		t.Fatalf("long choices should stack vertically without column_set: %s", stackedCard)
	}
	if !strings.Contains(stackedCard, `"width":"fill"`) || strings.Contains(stackedCard, `"type":"primary_filled"`) {
		t.Fatalf("stacked choices should use full-width default buttons: %s", stackedCard)
	}

	// 2. 多选卡片：form 内嵌 checker（无删除线）+ 非必填 input + 统一提交按钮
	multiCard := BuildQuestionCard("b1", "Bot", "agy", "q_multi", "Assign who?", longChoices, true, "")
	for _, want := range []string{`"tag":"checker"`, `"name":"choice_0"`, `"show_strikethrough":false`, `"required":false`, `"form_action_type":"submit"`} {
		if !strings.Contains(multiCard, want) {
			t.Fatalf("multi card missing %s: %s", want, multiCard)
		}
	}

	// 3. 已答态多行答案换行渲染，避免破坏 Markdown 列表
	answeredCard := BuildQuestionCard("b1", "Bot", "agy", "q_multi", "Assign who?", longChoices, true, "- A\n- B")
	if !strings.Contains(answeredCard, `:**\n- A\n- B`) {
		t.Fatalf("multiline answered card should put newline before list: %s", answeredCard)
	}

	// 4. 网关回调：全空拦截、勾选多项+附言、嵌套 form_value + "true" 字符串、热交接清空 qCards 后兜底恢复与幂等收拢
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := NormalizeBot(BotConfig{ID: "b1", Name: "Bot", Profile: "p1", Agent: "antigravity", Enabled: true, TriggerPolicy: TriggerSelf})
	gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}
	_, _ = fh.EnsureDiscussion(bot, "oc_grp1", "group", "grp", true)

	gw.OnQuestion("self/d_oc_grp1", "x_1", "q_m1", "antigravity", "Assign who?", longChoices, true)
	qCard, err := fh.GetCard("question", "q_m1")
	if err != nil {
		t.Fatal(err)
	}
	fh.questions["q_m1"] = QuestionSnap{
		Discussion: "self/d_oc_grp1", Execution: "x_1", Agent: "antigravity",
		Body: "Assign who?", Choices: longChoices, Multi: true,
	}

	// 4a. 全空提交应被忽略
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_empty", OperatorID: "ou_owner", MessageID: qCard.CardMsgID,
		FormValue: `{"choice_0":false,"choice_1":false,"answer_text":"   "}`,
	})
	if fh.answered["q_m1"] != "" {
		t.Fatalf("empty multi form should be ignored, got %q", fh.answered["q_m1"])
	}

	// 4b. 模拟 daemon handoff 清空内存 qCards，并发送嵌套 form_value + 字符串 "true" + 附言
	gw.mu.Lock()
	delete(gw.qCards, "q_m1")
	gw.mu.Unlock()
	patchedBefore := len(fc.patched)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_multi_ok", OperatorID: "ou_owner", MessageID: qCard.CardMsgID,
		FormValue: `{"answer_form_q_m1":{"choice_0":"true","choice_1":true,"answer_text":"明天中午前"}}`,
	})
	wantAns := "- A 宋保 | 历史同问题处理人\n- B 翁杰杰 | 近90天该仓高频提交\n\n明天中午前"
	if fh.answered["q_m1"] != wantAns {
		t.Fatalf("multi form answer = %q, want %q", fh.answered["q_m1"], wantAns)
	}
	if len(fc.patched) != patchedBefore+1 {
		t.Fatalf("expected 1 card patch after handoff fallback, got %d", len(fc.patched)-patchedBefore)
	}
	if updated, _ := fh.GetCard("question", "q_m1"); updated.Status != "answered" {
		t.Fatalf("expected lark_cards status=answered, got %q", updated.Status)
	}
	// 重复调用 OnQuestionAnswered 不应触发第二次 PatchCard
	gw.OnQuestionAnswered("q_m1", wantAns)
	if len(fc.patched) != patchedBefore+1 {
		t.Fatalf("expected idempotent OnQuestionAnswered, got %d patches", len(fc.patched)-patchedBefore)
	}

	// 4c. 勾选了越界索引时绝不静默只交附言
	gw.OnQuestion("self/d_oc_grp1", "x_1", "q_m2", "antigravity", "Pick?", []string{"A", "B"}, true)
	qCard2, _ := fh.GetCard("question", "q_m2")
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_oob", OperatorID: "ou_owner", MessageID: qCard2.CardMsgID,
		FormValue: `{"choice_9":true,"answer_text":"should not submit alone"}`,
	})
	if fh.answered["q_m2"] != "" {
		t.Fatalf("out-of-range choice should abort instead of submitting note only, got %q", fh.answered["q_m2"])
	}

	// 4d. 负索引、错误嵌套表单名、单选表单带 choice_ 均拒绝提交；BOM 附言与 Dart trim 一致
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_neg", OperatorID: "ou_owner", MessageID: qCard2.CardMsgID,
		FormValue: `{"choice_-1":true,"answer_text":"should not submit"}`,
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_wrong_form", OperatorID: "ou_owner", MessageID: qCard2.CardMsgID,
		FormValue: `{"other_form":{"choice_0":true}}`,
	})
	if fh.answered["q_m2"] != "" {
		t.Fatalf("malformed form_value should be rejected, got %q", fh.answered["q_m2"])
	}
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_bom", OperatorID: "ou_owner", MessageID: qCard2.CardMsgID,
		FormValue: `{"choice_0":true,"answer_text":"\uFEFF  "}`,
	})
	if fh.answered["q_m2"] != "A" {
		t.Fatalf("BOM-only note should trim to empty and return single choice, got %q", fh.answered["q_m2"])
	}

	gw.OnQuestion("self/d_oc_grp1", "x_1", "q_single", "antigravity", "Single?", []string{"X", "Y"}, false)
	qCardSingle, _ := fh.GetCard("question", "q_single")
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_single_choice_field", OperatorID: "ou_owner", MessageID: qCardSingle.CardMsgID,
		FormValue: `{"choice_0":true,"answer_text":"note"}`,
	})
	if fh.answered["q_single"] != "" {
		t.Fatalf("single-choice form must reject choice_ fields, got %q", fh.answered["q_single"])
	}

	// 5. 先答后发：答案早于发卡到达时，OnQuestion 落库后应立即补刷收拢
	fh.questions["q_early"] = QuestionSnap{
		Discussion: "self/d_oc_grp1", Execution: "x_1", Agent: "antigravity",
		Body: "Early?", Choices: []string{"A", "B"}, Multi: true, Answer: "A",
	}
	gw.OnQuestionAnswered("q_early", "A") // 卡片尚未发，不锁死
	patchesBeforeEarly := len(fc.patched)
	gw.OnQuestion("self/d_oc_grp1", "x_1", "q_early", "antigravity", "Early?", []string{"A", "B"}, true)
	if len(fc.patched) != patchesBeforeEarly+1 {
		t.Fatalf("expected immediate patch when answered before card saved, got %d", len(fc.patched)-patchesBeforeEarly)
	}
	if c, _ := fh.GetCard("question", "q_early"); c.Status != "answered" {
		t.Fatalf("expected early-answered card status=answered, got %q", c.Status)
	}

	// 6. Patch 首次失败后保留 waiting 状态，后续补刷可重试成功
	gw.OnQuestion("self/d_oc_grp1", "x_1", "q_retry_patch", "antigravity", "Retry?", []string{"A", "B"}, true)
	fc.mu.Lock()
	fc.patchErr = context.DeadlineExceeded
	fc.mu.Unlock()
	gw.OnQuestionAnswered("q_retry_patch", "B")
	if c, _ := fh.GetCard("question", "q_retry_patch"); c.Status != "waiting" {
		t.Fatalf("failed patch must keep waiting status, got %q", c.Status)
	}
	fc.mu.Lock()
	fc.patchErr = nil
	patchesBeforeRetry := len(fc.patched)
	fc.mu.Unlock()
	gw.OnQuestionAnswered("q_retry_patch", "B")
	if len(fc.patched) != patchesBeforeRetry+1 {
		t.Fatalf("expected retry patch to succeed, got %d", len(fc.patched)-patchesBeforeRetry)
	}
	if c, _ := fh.GetCard("question", "q_retry_patch"); c.Status != "answered" {
		t.Fatalf("expected retried card status=answered, got %q", c.Status)
	}
}

// TestGatewayRoleMentionAndContext 验证真实 Gateway.HandleMessage 入口：
// 1. 免 @ 群发 "@QA check logs" 不被 isMentioningOthersOnly 丢弃，也不被 stripLeadingMentions 剥掉 "@QA"；
// 2. 开启 GroupContextCount 时，上下文拼入 metaHeader 而非 body 前缀，PostFromLark 收到纯净 "@QA check logs"。
func TestGatewayRoleMentionAndContext(t *testing.T) {
	home := t.TempDir()
	ctxThree := 3
	bot := BotConfig{
		ID:                "bot_1",
		Name:              "PosseBot",
		Profile:           "default",
		Enabled:           true,
		WorkspaceID:       "w_default",
		Agent:             "claude",
		Model:             "sonnet",
		TriggerPolicy:     TriggerGroup,
		GroupContextCount: 3,
		Chats: []ChatOverride{{
			ChatID:            "oc_grp_ro",
			NoMention:         true,
			GroupContextCount: &ctxThree,
		}},
	}
	prevMsg := FetchedMessage{MessageID: "om_prev", MsgType: "text", Content: "earlier discussion"}
	prevMsg.Sender.ID = "ou_alice"
	prevMsg.Sender.Name = "Alice"
	fc := &fakeClient{recentMsgs: []FetchedMessage{prevMsg}}
	fh := newFakeHost()
	fh.matchesRole = func(_ BotConfig, _, text string) bool {
		return strings.HasPrefix(strings.TrimSpace(text), "@QA")
	}
	gw := NewGateway(home, fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 免 @ 群直接发 "@QA check regression logs"（无飞书通讯录 Mentions）
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_role_1",
		ChatID:    "oc_grp_ro",
		ChatType:  "group",
		SenderID:  "ou_owner",
		Content:   "@QA check regression logs",
	})
	if fh.lastBody != "@QA check regression logs" {
		t.Fatalf("PostFromLark body = %q, want %q", fh.lastBody, "@QA check regression logs")
	}
	if !strings.Contains(fh.lastMeta, "earlier discussion") {
		t.Fatalf("expected group context in metaHeader, got %q", fh.lastMeta)
	}
	if !fh.lastOwner {
		t.Fatal("expected isOwner=true for owner sender")
	}

	// 需 @ 群发 "@PosseBot @QA check logs"：仅剥离 @PosseBot，保留 @QA
	botMention := bot
	botMention.Chats = nil
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{botMention}})
	gw.HandleMessage(context.Background(), botMention, MessageEvent{
		MessageID: "om_role_2",
		ChatID:    "oc_grp_need_at",
		ChatType:  "group",
		SenderID:  "ou_colleague",
		Content:   "@PosseBot @QA inspect panic",
		Mentions:  []MessageMention{{Key: "@_user_1", Name: "PosseBot"}},
	})
	if fh.lastBody != "@QA inspect panic" {
		t.Fatalf("PostFromLark body after stripping bot mention = %q, want %q", fh.lastBody, "@QA inspect panic")
	}
	if fh.lastOwner {
		t.Fatal("expected isOwner=false for non-owner colleague")
	}
}

// 群里两个角色并行时，审批卡和提问卡各自跟随发起那一轮的位置：主聊天流发在主聊天流，话题内发在原话题，互不串位。
func TestGatewayPermissionAndQuestionFollowWorkerLocation(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID: "lbot_p", Name: "Works Triage", Profile: "bot-a", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity", PermissionMode: PermAsk, TriggerPolicy: TriggerSelf,
	})
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// A 发起在群主聊天流
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_a", ChatID: "oc_par", ChatType: "group",
		SenderID: "ou_owner", Content: "@Works Triage A", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	// B 发起在飞书话题 omt_b 内
	fh.mu.Lock()
	fh.nextExecID = "x_2"
	fh.mu.Unlock()
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_b", ChatID: "oc_par", ChatType: "group", RootID: "om_root_b", ThreadID: "omt_b",
		SenderID: "ou_owner", Content: "@Works Triage B", Mentions: []MessageMention{{Name: "Works Triage"}},
	})
	b, _ := fh.ActiveBinding(bot.ID, "oc_par")
	fh.mu.Lock()
	fh.termBinding["t_a"] = b
	fh.termBinding["t_b"] = b
	fh.termExec = map[string]string{"t_a": "x_1", "t_b": "x_2"}
	fh.mu.Unlock()

	// A 的审批卡和提问卡都留在主聊天流（inThread=false）
	if !gw.WatchPermission(PermNotice{ID: "perm_a", TerminalID: "t_a", Agent: "antigravity", Tool: "run_command", Summary: "rm a"}) {
		t.Fatal("expected permission card for A")
	}
	if last := fc.sent[len(fc.sent)-1]; last.inThread || last.target != "om_a" {
		t.Fatalf("permission card for main-stream round should stay outside thread of om_a, got %+v", last)
	}
	gw.OnQuestion(b.DiscussionKey, "x_1", "q_a", "antigravity", "主聊天流提问", []string{"是", "否"}, false)
	if last := fc.sent[len(fc.sent)-1]; last.inThread || last.target != "om_a" {
		t.Fatalf("question card for main-stream round should stay outside thread of om_a, got %+v", last)
	}

	// B 的审批卡和提问卡都留在话题 omt_b 内（inThread=true）
	if !gw.WatchPermission(PermNotice{ID: "perm_b", TerminalID: "t_b", Agent: "antigravity", Tool: "run_command", Summary: "rm b"}) {
		t.Fatal("expected permission card for B")
	}
	if last := fc.sent[len(fc.sent)-1]; !last.inThread || last.target != "om_b" {
		t.Fatalf("permission card for thread round should reply in topic of om_b, got %+v", last)
	}
	gw.OnQuestion(b.DiscussionKey, "x_2", "q_b", "antigravity", "话题内提问", []string{"是", "否"}, false)
	if last := fc.sent[len(fc.sent)-1]; !last.inThread || last.target != "om_b" {
		t.Fatalf("question card for thread round should reply in topic of om_b, got %+v", last)
	}
}

func TestBuildResultCardActionsAndStates(t *testing.T) {
	// 1. 普通完成无 actions 不渲染按钮
	plain, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "done", "12s", 2, "结论完成", nil, "")
	if strings.Contains(plain, `"tag":"button"`) {
		t.Fatalf("plain done card should not contain buttons: %s", plain)
	}

	// 2. 短文案操作按钮横排，首按钮 primary_filled，其余 default，idx 为字符串
	shortCard, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "done", "9m 44s", 0, "请回复确认", []string{"确认回填", "暂不回填"}, "")
	if !strings.Contains(shortCard, `"tag":"column_set"`) || !strings.Contains(shortCard, `"action":"result_action"`) ||
		!strings.Contains(shortCard, `"idx":"0"`) || !strings.Contains(shortCard, `"idx":"1"`) ||
		!strings.Contains(shortCard, `"type":"primary_filled"`) {
		t.Fatalf("unexpected short action card: %s", shortCard)
	}

	// 3. 长文案按钮自动纵向全宽排布
	longCard, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "done", "2m", 0, "请确认", []string{"确认将原因定位与解决方式回填到多维表格", "仅回填原因定位"}, "")
	if strings.Contains(longCard, `"tag":"column_set"`) || !strings.Contains(longCard, `"width":"fill"`) {
		t.Fatalf("expected stacked full-width buttons for long action labels: %s", longCard)
	}

	// 4. 已触发态移除按钮并展示已触发文案
	actedCard, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "done", "9m 44s", 0, "请回复确认", []string{"确认回填"}, "确认回填")
	if strings.Contains(actedCard, `"tag":"button"`) || !strings.Contains(actedCard, "确认回填") {
		t.Fatalf("acted card should remove buttons and display triggered action: %s", actedCard)
	}

	// 5. 归档态移除按钮并展示归档提示
	archCard, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "done", "9m 44s", 0, "请回复确认", []string{"确认回填"}, archivedActionSentinel)
	if strings.Contains(archCard, `"tag":"button"`) || strings.Contains(archCard, archivedActionSentinel) {
		t.Fatalf("archived card should remove buttons and hide internal sentinel: %s", archCard)
	}

	// 6. 失败态仍只渲染 Retry，不渲染快捷后续按钮；系统英文原因经 errtext 本地化展示
	failCard, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "failed", "5s", 0, "出错", []string{"确认回填"}, "")
	if !strings.Contains(failCard, `"action":"exec_retry"`) || strings.Contains(failCard, `"action":"result_action"`) {
		t.Fatalf("failed card should only show retry button: %s", failCard)
	}
	intrCard, _ := BuildResultCard("b1", "Bot", "agy", "Works/main", "x_1", "interrupted", "4s", 0, "worker stopped without reporting", nil, "")
	if !strings.Contains(intrCard, tr("worker stopped without reporting")) {
		t.Fatalf("interrupted card should translate known system reason: %s", intrCard)
	}
}

func TestGatewayResultActionFlowWhitelistIdempotentAndRestart(t *testing.T) {
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "报障助手", Profile: "bot-a", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_member"},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 群话题内发起提问
	fh.nextExecID = "x_1"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_q1", ChatID: "oc_grp1", ChatType: "group", RootID: "om_root1", ThreadID: "omt_1",
		SenderID: "ou_member", Content: "@报障助手 分析 20261208-2406", Mentions: []MessageMention{{Name: "报障助手"}},
	})
	fh.mu.Lock()
	fh.replies = map[string]string{"x_1": "4. 回填报障表用，请回复确认。"}
	fh.mu.Unlock()

	gw.OnExecFinished("self/d_oc_grp1", "x_1", "done", "4. 回填报障表用，请回复确认。", "确认回填", "暂不回填")
	resCard, err := fh.GetCard("result", "x_1")
	if err != nil {
		t.Fatalf("expected persisted result card: %v", err)
	}
	if len(resCard.Actions) != 2 || resCard.Actions[0] != "确认回填" {
		t.Fatalf("unexpected saved actions: %+v", resCard.Actions)
	}

	// 1. 非白名单用户点击应被忽略，不消耗按钮、不触发执行
	postedBefore := len(fh.posted)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_denied", ChatID: "oc_grp1", MessageID: resCard.CardMsgID, OperatorID: "ou_stranger",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_1","idx":"0"}`,
	})
	if len(fh.posted) != postedBefore {
		t.Fatalf("non-whitelisted user must not trigger result action")
	}
	if c, _ := fh.GetCard("result", "x_1"); c.ActedAction != "" {
		t.Fatalf("non-whitelisted click must not consume actedAction, got %q", c.ActedAction)
	}

	// 2. 模拟 Daemon 重启（新建 Gateway，内存 resultBodies 为空），白名单用户点击「确认回填」仍正常工作
	gw2 := NewGateway(t.TempDir(), fc, fh)
	gw2.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	fh.mu.Lock()
	fh.nextExecID = "x_2"
	fh.mu.Unlock()
	patchedBefore := len(fc.patched)
	sentBefore := len(fc.sent)

	gw2.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_ok", ChatID: "oc_grp1", MessageID: resCard.CardMsgID, OperatorID: "ou_member",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_1","idx":"0"}`,
	})
	if len(fh.posted) != postedBefore+1 {
		t.Fatalf("expected PostResultAction to post 1 follow-up, posted=%d", len(fh.posted))
	}
	if fh.lastBody != "确认回填" || fh.lastActionSourceID != "x_1" {
		t.Fatalf("unexpected follow-up payload: body=%q source=%q", fh.lastBody, fh.lastActionSourceID)
	}
	if !strings.Contains(fh.lastMeta, "parent_id="+resCard.CardMsgID) {
		t.Fatalf("expected parent_id of result card in metaHeader, got %q", fh.lastMeta)
	}
	// 原结果卡应原地 Patch 将按钮切换为禁用态「正在处理…」，且保留正文、不新增进度卡
	if len(fc.patched) != patchedBefore+1 {
		t.Fatalf("expected original result card patched once, got %d", len(fc.patched)-patchedBefore)
	}
	patchedCard := fc.patched[len(fc.patched)-1]
	if patchedCard.target != resCard.CardMsgID || strings.Contains(patchedCard.cardJSON, `"action":"result_action"`) ||
		!strings.Contains(patchedCard.cardJSON, `"disabled":true`) || !strings.Contains(patchedCard.cardJSON, tr("Working…")) ||
		!strings.Contains(patchedCard.cardJSON, "4. 回填报障表用，请回复确认。") || !strings.Contains(patchedCard.cardJSON, "确认回填") {
		t.Fatalf("unexpected patched working result card: %+v", patchedCard)
	}
	if len(fc.sent) != sentBefore {
		t.Fatalf("expected no extra progress card sent for inline result action, got %d", len(fc.sent)-sentBefore)
	}

	// 3. 再次点击（不同 EventID，模拟双击或他人点另一个按钮）不得重复触发
	gw2.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_dup", ChatID: "oc_grp1", MessageID: resCard.CardMsgID, OperatorID: "ou_owner",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_1","idx":"1"}`,
	})
	if len(fh.posted) != postedBefore+1 {
		t.Fatalf("second click must not trigger duplicate execution, posted=%d", len(fh.posted))
	}

	// 4. 模拟执行期间重启（新建 gw3），跟进轮次 x_2 完成后原地把原卡按钮切换为「✓ 确认回填 · 已完成」，仍不新增卡片
	gw3 := NewGateway(t.TempDir(), fc, fh)
	gw3.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	patchedBeforeDone := len(fc.patched)
	gw3.OnExecFinished("self/d_oc_grp1", "x_2", "done", "已回填三列，无需再发新卡")
	if len(fc.sent) != sentBefore {
		t.Fatalf("expected no new card sent on inline result action completion, got %d", len(fc.sent)-sentBefore)
	}
	if len(fc.patched) != patchedBeforeDone+1 {
		t.Fatalf("expected original result card patched on completion, got %d", len(fc.patched)-patchedBeforeDone)
	}
	doneCard := fc.patched[len(fc.patched)-1]
	if doneCard.target != resCard.CardMsgID || !strings.Contains(doneCard.cardJSON, `"disabled":true`) ||
		!strings.Contains(doneCard.cardJSON, "✓ 确认回填 · "+tr("Done")) || strings.Contains(doneCard.cardJSON, "已回填三列，无需再发新卡") {
		t.Fatalf("unexpected inline done result card: %+v", doneCard)
	}

	// 5. 失败场景：原地解除占领并恢复可点击按钮 + 轻提示，仍不新增卡片
	fh.mu.Lock()
	fh.nextExecID = "x_fail_src"
	fh.replies["x_fail_src"] = "待回填内容"
	fh.mu.Unlock()
	gw3.OnExecFinished("self/d_oc_grp1", "x_fail_src", "done", "待回填内容", "确认回填")
	failSrcCard, _ := fh.GetCard("result", "x_fail_src")
	fh.mu.Lock()
	fh.nextExecID = "x_fail_follow"
	fh.mu.Unlock()
	sentBeforeFail := len(fc.sent)
	gw3.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_fail_click", ChatID: "oc_grp1", MessageID: failSrcCard.CardMsgID, OperatorID: "ou_member",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_fail_src","idx":"0"}`,
	})
	gw3.OnExecFinished("self/d_oc_grp1", "x_fail_follow", "failed", "bitable timeout")
	if len(fc.sent) != sentBeforeFail {
		t.Fatalf("expected no extra card sent on inline action failure, got %d", len(fc.sent)-sentBeforeFail)
	}
	retryCard := fc.patched[len(fc.patched)-1]
	if retryCard.target != failSrcCard.CardMsgID || !strings.Contains(retryCard.cardJSON, `"action":"result_action"`) ||
		!strings.Contains(retryCard.cardJSON, tr("Action failed; tap to retry.")) {
		t.Fatalf("expected original card restored with retryable button on failure: %+v", retryCard)
	}
	if refreshed, _ := fh.GetCard("result", "x_fail_src"); refreshed.ActedAction != "" {
		t.Fatalf("expected ActedAction cleared after inline action failure, got %q", refreshed.ActedAction)
	}
}

func TestGatewayResultActionArchivedAndRollback(t *testing.T) {
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "助手", Profile: "bot-a", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerAllowlist,
		AllowedUsers:  []string{"ou_member"},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. 非归档错误（如非主人点击非默认写权限成员的结果卡）应回滚占领，允许主人随后成功触发
	fh.nextExecID = "x_perm"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_p1", ChatID: "oc_p", ChatType: "p2p", SenderID: "ou_owner", Content: "check",
	})
	fh.mu.Lock()
	fh.replies = map[string]string{"x_perm": "方案就绪，是否执行？"}
	fh.mu.Unlock()
	gw.OnExecFinished("self/d_oc_p", "x_perm", "done", "方案就绪，是否执行？", "确认执行")

	fh.mu.Lock()
	fh.postActionErr = errors.New("only the Posse owner can trigger non-readonly members other than the default one")
	fh.mu.Unlock()
	resCard, _ := fh.GetCard("result", "x_perm")
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_non_owner", ChatID: "oc_p", MessageID: resCard.CardMsgID, OperatorID: "ou_member",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_perm","idx":"0"}`,
	})
	if c, _ := fh.GetCard("result", "x_perm"); c.ActedAction != "" {
		t.Fatalf("non-archive error should roll back claim, got actedAction=%q", c.ActedAction)
	}
	// 主人再点应成功
	fh.mu.Lock()
	fh.postActionErr = nil
	fh.nextExecID = "x_perm_2"
	fh.mu.Unlock()
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_owner_ok", ChatID: "oc_p", MessageID: resCard.CardMsgID, OperatorID: "ou_owner",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_perm","idx":"0"}`,
	})
	if c, _ := fh.GetCard("result", "x_perm"); c.ActedAction != "确认执行" {
		t.Fatalf("owner click after rollback should succeed, got actedAction=%q", c.ActedAction)
	}

	// 2. /new 归档后点击旧结果卡按钮：不启动新执行、收拢按钮并回复归档提示
	fh.nextExecID = "x_arch"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_a1", ChatID: "oc_arch", ChatType: "p2p", SenderID: "ou_owner", Content: "check",
	})
	fh.mu.Lock()
	fh.replies["x_arch"] = "是否回填？"
	fh.mu.Unlock()
	gw.OnExecFinished("self/d_oc_arch", "x_arch", "done", "是否回填？", "确认回填")
	archCard, _ := fh.GetCard("result", "x_arch")
	// 模拟 /new 清除活跃绑定
	fh.mu.Lock()
	delete(fh.bindings, fh.bkey("b1", "oc_arch"))
	fh.mu.Unlock()
	postedBefore := len(fh.posted)
	sentBefore := len(fc.sent)
	patchedBefore := len(fc.patched)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_arch", ChatID: "oc_arch", MessageID: archCard.CardMsgID, OperatorID: "ou_owner",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_arch","idx":"0"}`,
	})
	if len(fh.posted) != postedBefore {
		t.Fatalf("archived card click must not post new execution")
	}
	if len(fc.patched) != patchedBefore+1 || strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, `"tag":"button"`) {
		t.Fatalf("archived card click should patch away buttons")
	}
	if len(fc.sent) != sentBefore+1 || !strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, "/new") {
		t.Fatalf("archived card click should reply archived notice")
	}
}

func TestGatewayResultActionForwardedCardAndConcurrentRollback(t *testing.T) {
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "b1", Name: "群助手", Profile: "bot-a", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_1",
		TriggerPolicy: TriggerGroup,
		AllowedChats:  []string{"oc_grp_a"},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	fh.nextExecID = "x_fwd"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_orig_q", ChatID: "oc_grp_a", ChatType: "group",
		SenderID: "ou_owner", Content: "@群助手 分析问题", Mentions: []MessageMention{{Name: "群助手"}},
	})
	longBody := strings.Repeat("详细排查内容\n", 1500) // > 18 KB，验证截断卡路径
	fh.mu.Lock()
	fh.replies = map[string]string{"x_fwd": longBody}
	fh.mu.Unlock()
	// 强制原进度卡 Patch 失败，走降级新结果卡路径 + 超长正文补发 .md 文件
	fc.patchErr = errors.New("patch timeout")
	gw.OnExecFinished("self/d_oc_grp_a", "x_fwd", "done", longBody, "确认回填")
	fc.patchErr = nil

	resCard, err := fh.GetCard("result", "x_fwd")
	if err != nil {
		t.Fatalf("expected fallback result card saved: %v", err)
	}
	filesAfterFinish := len(fc.files)
	if filesAfterFinish != 1 {
		t.Fatalf("expected 1 markdown attachment for truncated result, got %d", filesAfterFinish)
	}

	// 1. 转发到其他群/单聊点击（ev.ChatID 或 ev.MessageID 或 botId 不一致）：必须拒绝，不消耗按钮
	postedBefore := len(fh.posted)
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_fwd_chat", ChatID: "oc_other", MessageID: resCard.CardMsgID, OperatorID: "ou_outsider",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_fwd","idx":"0"}`,
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_fwd_msg", ChatID: "oc_grp_a", MessageID: "om_forwarded_copy", OperatorID: "ou_outsider",
		ActionValue: `{"action":"result_action","botId":"b1","execId":"x_fwd","idx":"0"}`,
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_bad_bot", ChatID: "oc_grp_a", MessageID: resCard.CardMsgID, OperatorID: "ou_owner",
		ActionValue: `{"action":"result_action","botId":"b_other","execId":"x_fwd","idx":"0"}`,
	})
	if len(fh.posted) != postedBefore {
		t.Fatalf("forwarded/mismatched card clicks must not trigger follow-up")
	}
	if c, _ := fh.GetCard("result", "x_fwd"); c.ActedAction != "" {
		t.Fatalf("forwarded click must not consume card, got %q", c.ActedAction)
	}

	// 2. 并发竞态回归：非主人点击在 PostResultAction 中阻塞即将被拒绝回滚期间，主人并发点击同一按钮：
	//    单卡锁必须串行化二者，主人不会看到未回滚的中间态误删按钮，且主人的点击最终成功触发 1 轮，且不重复发 .md 文件。
	inHook := make(chan struct{})
	releaseFirst := make(chan struct{})
	fh.mu.Lock()
	fh.nextExecID = "x_fwd_next"
	fh.postActionHook = func(_ store.LarkBinding, _ string, _ string, isOwner bool) ([]string, error) {
		if !isOwner {
			close(inHook)
			<-releaseFirst
			return nil, errors.New("only the Posse owner can trigger non-readonly members other than the default one")
		}
		return nil, nil
	}
	fh.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		gw.HandleCardAction(context.Background(), bot, CardActionEvent{
			EventID: "ev_race_member", ChatID: "oc_grp_a", MessageID: resCard.CardMsgID, OperatorID: "ou_member",
			ActionValue: `{"action":"result_action","botId":"b1","execId":"x_fwd","idx":"0"}`,
		})
	}()
	<-inHook
	go func() {
		defer wg.Done()
		gw.HandleCardAction(context.Background(), bot, CardActionEvent{
			EventID: "ev_race_owner", ChatID: "oc_grp_a", MessageID: resCard.CardMsgID, OperatorID: "ou_owner",
			ActionValue: `{"action":"result_action","botId":"b1","execId":"x_fwd","idx":"0"}`,
		})
	}()
	time.Sleep(30 * time.Millisecond)
	close(releaseFirst)
	wg.Wait()

	if len(fh.posted) != postedBefore+1 || !fh.lastOwner {
		t.Fatalf("expected owner concurrent click to succeed after non-owner rollback, posted=%d lastOwner=%v", len(fh.posted)-postedBefore, fh.lastOwner)
	}
	if len(fc.files) != filesAfterFinish {
		t.Fatalf("patching truncated card on click must not re-send markdown file, files=%d", len(fc.files))
	}
	if c, _ := fh.GetCard("result", "x_fwd"); c.ActedAction != "确认回填" {
		t.Fatalf("expected final actedAction=确认回填, got %q", c.ActedAction)
	}
}

func TestGatewayNoMentionGroupBotCardAndSilentTriage(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID:            "lbot_keke",
		Name:          "Keke",
		Profile:       "cli_keke",
		Enabled:       true,
		WorkspaceID:   "w_works",
		Agent:         "antigravity",
		TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{
			{
				ChatID:        "oc_triage",
				Name:          "报障排查",
				WorkspaceID:   "w_works",
				TriggerPolicy: TriggerGroup,
				NoMention:     true,
			},
			{
				ChatID:        "oc_private",
				Name:          "私有工作群",
				WorkspaceID:   "w_works",
				TriggerPolicy: TriggerSelf,
				NoMention:     true,
			},
			{
				ChatID:        "oc_at_only",
				Name:          "需艾特群",
				WorkspaceID:   "w_works",
				TriggerPolicy: TriggerGroup,
				NoMention:     false,
			},
		},
	})

	fc := &fakeClient{
		fetchedMsgs: map[string]FetchedMessage{
			"om_alert_1": {
				MessageID: "om_alert_1",
				MsgType:   "interactive",
				Content:   "<card title=\"【捞月狗】游戏内没有显示聊天\">\n报障人：@钟颖(ou_zhong)\n平台名称：捞月狗\n</card>",
				Sender:    FetchedSender{ID: "cli_bitable", Name: "多维表格助手", SenderType: "app"},
			},
			"om_self_hidden": {
				MessageID: "om_self_hidden",
				MsgType:   "interactive",
				Content:   "<card title=\"Keke\">self echo</card>",
				Sender:    FetchedSender{ID: "cli_keke", Name: "Keke", SenderType: "app"},
			},
		},
	}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{
		cfg:   bot,
		ident: BotIdentity{BotOpenID: "ou_keke_bot", BotAppID: "cli_keke", BotAppName: "Keke"},
	}
	gw.mu.Unlock()

	// 1. 多维表格助手发的报障卡片（含 @报障人，未 @Keke）：
	//    放行进入静默自主判断，不预先发进度卡；拉取渲染后的卡片文本并保留 @钟颖；
	//    仅调 posse discussion read 时不发进度卡，出现实质工具调用后自动补发进度卡，结束后原地更新为结果卡。
	fh.nextExecID = "x_alert_1"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_alert_1",
		ChatID:      "oc_triage",
		ChatType:    "group",
		SenderID:    "ou_bitable_bot",
		SenderType:  "bot",
		MessageType: "interactive",
		Content:     `{"header":{"title":{"content":"【捞月狗】游戏内没有显示聊天"}}}`,
		Mentions:    []MessageMention{{Key: "@_user_1", ID: "ou_zhong", Name: "钟颖"}},
	})
	if len(fh.posted) != 1 {
		t.Fatalf("expected external bot card in noMention group to post, got %d", len(fh.posted))
	}
	if !strings.Contains(fh.posted[0], "报障人：@钟颖") || !strings.Contains(fh.posted[0], "sender_type=bot") ||
		!strings.Contains(fh.posted[0], "sender=多维表格助手") || !strings.Contains(fh.posted[0], "[Auto-triage]") {
		t.Fatalf("unexpected posted prompt for bot card: %s", fh.posted[0])
	}
	if len(fc.sent) != 0 {
		t.Fatalf("silent triage must not pre-send progress card, sent=%+v", fc.sent)
	}
	if c, err := fh.GetCard("exec", "x_alert_1"); err != nil || c.Status != "deferred" || c.CardMsgID != "" {
		t.Fatalf("expected deferred exec card record, got %+v err=%v", c, err)
	}

	const discKey = "self/d_oc_triage"

	// 仅在执行 posse discussion read 控制命令时，不得升格发进度卡
	fh.execSnaps["x_alert_1"] = ExecSnap{
		ID: "x_alert_1", Discussion: discKey, Agent: "antigravity", State: "running",
		Tool: "run_command", ToolInput: "posse discussion read --execution x_alert_1",
	}
	gw.tickProgress(context.Background())
	if len(fc.sent) != 0 {
		t.Fatalf("posse control tool must not trigger deferred progress card, sent=%+v", fc.sent)
	}

	// 出现实质工作工具调用 -> 自动升格补发进度卡（引用原报障卡片）
	fh.execSnaps["x_alert_1"] = ExecSnap{
		ID: "x_alert_1", Discussion: discKey, Agent: "antigravity", State: "running",
		Tool: "run_command", ToolInput: "rg ChatRoom4Tennis android/",
	}
	gw.tickProgress(context.Background())
	if len(fc.sent) != 1 || fc.sent[0].target != "om_alert_1" {
		t.Fatalf("substantive tool should promote deferred card replying to om_alert_1, sent=%+v", fc.sent)
	}
	promotedCard, err := fh.GetCard("exec", "x_alert_1")
	if err != nil || promotedCard.Status != "active_triage" || promotedCard.CardMsgID == "" {
		t.Fatalf("expected promoted active_triage card, got %+v err=%v", promotedCard, err)
	}
	promotedCardID := promotedCard.CardMsgID

	// 执行完成后原地 PatchCard 更新为排查报告
	gw.OnExecFinished(discKey, "x_alert_1", "done", "### 报障排查报告\n已定位根因。")
	if len(fc.patched) == 0 || fc.patched[len(fc.patched)-1].target != promotedCardID ||
		!strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, "已定位根因") {
		t.Fatalf("expected in-place result patch on promoted card %s, patched=%+v", promotedCardID, fc.patched)
	}

	// 2. 同事在多人免 @ 群里 @ 另一位同事闲聊 -> 进入静默自主判断，保留 @同事 文本；返回 NO_REPLY -> 全程 0 卡片
	sentBefore := len(fc.sent)
	patchedBefore := len(fc.patched)
	fh.nextExecID = "x_chat_skip"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_colleague_chat",
		ChatID:      "oc_triage",
		ChatType:    "group",
		SenderID:    "ou_alice",
		SenderType:  "user",
		MessageType: "text",
		Content:     "@Bob 这个你看下",
		Mentions:    []MessageMention{{Key: "@_user_1", ID: "ou_bob", Name: "Bob"}},
	})
	if len(fh.posted) != 2 || !strings.Contains(fh.posted[1], "@Bob 这个你看下") {
		t.Fatalf("expected colleague @other message preserved for auto-triage, posted=%v", fh.posted)
	}
	if len(fc.sent) != sentBefore {
		t.Fatalf("auto-triage colleague message must not pre-send card")
	}
	gw.OnExecFinished(discKey, "x_chat_skip", "done", "NO_REPLY: 同事间直接沟通，无需介入")
	if len(fc.sent) != sentBefore || len(fc.patched) != patchedBefore {
		t.Fatalf("NO_REPLY on deferred triage must stay completely silent, sent=%d patched=%d", len(fc.sent)-sentBefore, len(fc.patched)-patchedBefore)
	}
	if c, err := fh.GetCard("exec", "x_chat_skip"); err != nil || c.Status != "skipped" {
		t.Fatalf("expected skipped card status, got %+v err=%v", c, err)
	}

	// 3. 静默轮次未发卡时直接给出简短正文回复 -> OnExecFinished 直接发出结果卡
	fh.nextExecID = "x_direct_reply"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_short_q",
		ChatID:      "oc_triage",
		ChatType:    "group",
		SenderID:    "ou_alice",
		SenderType:  "user",
		MessageType: "text",
		Content:     "昨天那个桌球公屏 bug 是哪个类来着",
	})
	gw.OnExecFinished(discKey, "x_direct_reply", "done", "在 `ChatRoom4TennisFragment.java`。")
	if len(fc.sent) != sentBefore+1 || fc.sent[len(fc.sent)-1].target != "om_short_q" ||
		!strings.Contains(fc.sent[len(fc.sent)-1].cardJSON, "ChatRoom4TennisFragment.java") {
		t.Fatalf("expected direct result card for non-NO_REPLY answer, sent=%+v", fc.sent[sentBefore:])
	}

	// 4. 静默轮次未发卡时发生异常中断 -> 静默收尾，不向群里发打扰红卡
	sentBefore = len(fc.sent)
	fh.nextExecID = "x_silent_fail"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_idle_msg",
		ChatID:      "oc_triage",
		ChatType:    "group",
		SenderID:    "ou_alice",
		SenderType:  "user",
		MessageType: "text",
		Content:     "收到",
	})
	gw.OnExecFinished(discKey, "x_silent_fail", "interrupted", "worker stopped without reporting")
	if len(fc.sent) != sentBefore {
		t.Fatalf("unpromoted silent triage failure must not post red card to group, sent=%+v", fc.sent[sentBefore:])
	}

	// 5. 已升格发过进度卡的静默轮次，最终仍返回 NO_REPLY -> 原地收拢灰卡（移除停止按钮），不留僵尸卡
	fh.nextExecID = "x_promoted_skip"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_check_then_skip",
		ChatID:      "oc_triage",
		ChatType:    "group",
		SenderID:    "ou_alice",
		SenderType:  "user",
		MessageType: "text",
		Content:     "这个好像已经有人修了",
	})
	fh.execSnaps["x_promoted_skip"] = ExecSnap{
		ID: "x_promoted_skip", Discussion: discKey, Agent: "antigravity", State: "running",
		Tool: "read_file", ToolInput: "README.md",
	}
	gw.tickProgress(context.Background())
	promotedSkipCard, err := fh.GetCard("exec", "x_promoted_skip")
	if err != nil || promotedSkipCard.CardMsgID == "" {
		t.Fatalf("expected promoted card for x_promoted_skip, got %+v err=%v", promotedSkipCard, err)
	}
	promotedSkipID := promotedSkipCard.CardMsgID
	patchedBefore = len(fc.patched)
	gw.OnExecFinished(discKey, "x_promoted_skip", "done", "NO_REPLY")
	if len(fc.patched) != patchedBefore+1 || fc.patched[len(fc.patched)-1].target != promotedSkipID {
		t.Fatalf("promoted card ending with NO_REPLY must be closed in place, patched=%+v", fc.patched[patchedBefore:])
	}
	if !strings.Contains(fc.patched[len(fc.patched)-1].cardJSON, tr("No reply needed.")) {
		t.Fatalf("promoted card closed as skipped should explain no reply needed, got %s", fc.patched[len(fc.patched)-1].cardJSON)
	}

	// 6. 重启恢复场景（内存无 activeCards，仅 store 中保留 deferred 记录）返回 NO_REPLY 仍保持静默
	sentBefore = len(fc.sent)
	_ = fh.SaveCard(store.LarkCard{
		Kind: "exec", RefID: "x_after_restart", BotID: bot.ID, ChatID: "oc_triage",
		ReplyTo: "om_restart_src", CardMsgID: "", DiscussionKey: discKey, Status: "deferred",
	})
	gw.OnExecFinished(discKey, "x_after_restart", "done", "`NO_REPLY`")
	if len(fc.sent) != sentBefore {
		t.Fatalf("restarted deferred triage with NO_REPLY must remain silent, sent=%+v", fc.sent[sentBefore:])
	}

	// 7. 多人免 @ 群中显式 @Keke 时仍立刻发进度卡（不走 deferred）
	sentBefore = len(fc.sent)
	fh.nextExecID = "x_explicit_at"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_explicit_at",
		ChatID:      "oc_triage",
		ChatType:    "group",
		SenderID:    "ou_owner",
		SenderType:  "user",
		MessageType: "text",
		Content:     "@Keke 立即排查",
		Mentions:    []MessageMention{{Key: "@_user_1", ID: "ou_keke_bot", Name: "Keke"}},
	})
	if len(fc.sent) != sentBefore+1 || fc.sent[len(fc.sent)-1].target != "om_explicit_at" {
		t.Fatalf("explicit @bot in noMention group must immediately send progress card, sent=%+v", fc.sent[sentBefore:])
	}

	// 8. 防自循环与权限安全边界：
	postedBefore := len(fh.posted)
	sentBefore = len(fc.sent)
	// 8a. 自己发的消息（匹配 BotOpenID / BotAppID）必须拦截
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_self_oid", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_keke_bot", SenderType: "bot", MessageType: "text", Content: "self msg",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_self_aid", ChatID: "oc_triage", ChatType: "group",
		SenderID: "cli_keke", SenderType: "app", MessageType: "text", Content: "self app msg",
	})
	// 8b. 已登记在 lark_cards 中的自发卡片消息必须拦截
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: promotedCardID, ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_unknown_bot", SenderType: "bot", MessageType: "interactive", Content: `{"title":"echo"}`,
	})
	// 8c. 空 sender_id 但 GetMessage 查出是本机器人自身 ID 必须拦截
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_self_hidden", ChatID: "oc_triage", ChatType: "group",
		SenderID: "", SenderType: "app", MessageType: "interactive", Content: `{"title":"self"}`,
	})
	// 8d. 私有免 @ 群（TriggerSelf）与非免 @ 群（noMention=false）拦截外部机器人
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_priv", ChatID: "oc_private", ChatType: "group",
		SenderID: "ou_bitable_bot", SenderType: "bot", MessageType: "text", Content: "bot in private",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_at_only", ChatID: "oc_at_only", ChatType: "group",
		SenderID: "ou_bitable_bot", SenderType: "bot", MessageType: "text", Content: "@Keke ping",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_keke_bot", Name: "Keke"}},
	})
	if len(fh.posted) != postedBefore {
		t.Fatalf("blocked self/unauthorized bot messages must not post, got %d new posts: %v", len(fh.posted)-postedBefore, fh.posted[postedBefore:])
	}
	// 8e. 外部机器人发送 /status 命令不得触发斜杠命令回卡，发送纯图片不得弹附件暂存卡
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_cmd", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_bitable_bot", SenderType: "bot", MessageType: "text", Content: "/status",
	})
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_img", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_bitable_bot", SenderType: "bot", MessageType: "image",
		RawContent: json.RawMessage(`{"image_key":"img_bot_1"}`),
	})
	if len(fc.sent) != sentBefore {
		t.Fatalf("bot messages must not trigger slash command cards or attachment staging cards, sent=%+v", fc.sent[sentBefore:])
	}

	// 8f. 机器人身份完全未知时安全拒绝外部机器人消息（防重启初期自循环）
	postedBefore = len(fh.posted)
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{cfg: bot, ident: BotIdentity{}, identTriedAt: time.Now()}
	gw.mu.Unlock()
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_no_ident", ChatID: "oc_triage", ChatType: "group",
		SenderID: "ou_bitable_bot", SenderType: "bot", MessageType: "text", Content: "should wait until identity known",
	})
	if len(fh.posted) != postedBefore {
		t.Fatalf("external bot message must be dropped when own identity is unknown")
	}
}

func TestExtractInteractiveCardTextAndHelpers(t *testing.T) {
	raw := `{
		"header": {"title": {"tag": "plain_text", "content": "【朵朵兔】主播无法开麦"}},
		"elements": [
			[{"tag": "text", "text": "报障人："}, {"tag": "at", "user_name": "陈琪琪", "user_id": "ou_1"}],
			{"tag": "markdown", "content": "平台名称：朵朵兔\n版本：330"},
			{"tag": "action", "actions": [{"tag": "button", "text": {"tag": "plain_text", "content": "查看详情"}, "url": "https://example.com/rec/1"}]}
		]
	}`
	got := extractInteractiveCardText(raw)
	for _, want := range []string{"【朵朵兔】主播无法开麦", "报障人：@陈琪琪", "平台名称：朵朵兔", "[查看详情](https://example.com/rec/1)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("extractInteractiveCardText missing %q in:\n%s", want, got)
		}
	}

	for _, s := range []string{"NO_REPLY", " no_reply ", "`NO_REPLY`", "NO_REPLY.", "NO_REPLY: casual chat", "NO_REPLY：同事闲聊"} {
		if !isNoReplyBody(s) {
			t.Fatalf("isNoReplyBody(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "已支持 NO_REPLY 机制", "正常排查结果"} {
		if isNoReplyBody(s) {
			t.Fatalf("isNoReplyBody(%q) = true, want false", s)
		}
	}

	if hasSubstantiveProgress(ExecSnap{Tool: "run_command", ToolInput: "posse discussion read --execution x_1"}) {
		t.Fatalf("posse discussion read must not count as substantive progress")
	}
	if hasSubstantiveProgress(ExecSnap{Tool: "Bash", ToolInput: "posse task done k_1 --execution x_1 --body NO_REPLY"}) {
		t.Fatalf("posse task done must not count as substantive progress")
	}
	if !hasSubstantiveProgress(ExecSnap{Tool: "run_command", ToolInput: "lark-cli base +record-get"}) {
		t.Fatalf("lark-cli command must count as substantive progress")
	}
	if !hasSubstantiveProgress(ExecSnap{Tool: "read_file", ToolInput: "foo.go"}) {
		t.Fatalf("read_file must count as substantive progress")
	}
	if !hasSubstantiveProgress(ExecSnap{Subagents: 1}) {
		t.Fatalf("active subagents must count as substantive progress")
	}
	if !hasSubstantiveProgress(ExecSnap{TraceCount: 1}) {
		t.Fatalf("substantive live trace count must count as substantive progress")
	}
	if hasSubstantiveProgress(ExecSnap{Draft: "NO"}) || hasSubstantiveProgress(ExecSnap{Draft: "NO_REPLY"}) || hasSubstantiveProgress(ExecSnap{Draft: "NO_REPLY: 闲聊"}) {
		t.Fatalf("NO_REPLY prefix or body draft must not count as substantive progress")
	}
	if !hasSubstantiveProgress(ExecSnap{Draft: "已定位根因，正在核对负责人。"}) {
		t.Fatalf("non-NO_REPLY live draft must count as substantive progress")
	}

	// 进度卡携带实时流式草稿时展示正文片段，但过滤 NO_REPLY 静默标记
	withDraft := BuildProgressCardWithDraft("b1", "Architect", "Claude", "posse/main", "x_1", "running", "4s", "", "", "Thinking…", "正在分析调用链，核心在 discussion_native.go。", 0, "")
	if !strings.Contains(withDraft, "正在分析调用链，核心在 discussion_native.go。") {
		t.Fatalf("expected live draft in progress card, got %s", withDraft)
	}
	noReplyDraft := BuildProgressCardWithDraft("b1", "Architect", "Claude", "posse/main", "x_1", "running", "2s", "", "", "Thinking…", "NO_REPLY: 闲聊", 0, "")
	if strings.Contains(noReplyDraft, "NO_REPLY") {
		t.Fatalf("progress card must filter NO_REPLY draft, got %s", noReplyDraft)
	}
}

type chatListFakeClient struct {
	*fakeClient
	calls int
	chats []ChatInfo
}

func (c *chatListFakeClient) ListBotChats(_ context.Context, _ string) (ChatListResult, error) {
	c.calls++
	return ChatListResult{Chats: c.chats}, nil
}

func TestResolveDiscussionTitleHintPrefersGroupName(t *testing.T) {
	fc := &chatListFakeClient{
		fakeClient: &fakeClient{},
		chats: []ChatInfo{
			{ChatID: "oc_dynamic", Name: "研发报障总群"},
			{ChatID: "oc_unnamed", Name: "oc_unnamed"},
		},
	}
	gw := NewGateway(t.TempDir(), fc, newFakeHost())
	bot := BotConfig{
		ID:      "lbot_1",
		Name:    "猎荒者",
		Profile: "hunter",
		Chats: []ChatOverride{{
			ChatID: "oc_cfg",
			Name:   "Hybrid bibi",
		}},
	}

	// 1. 已配置飞书群名的群聊直接用群名，不触发 ListBotChats 网络拉取
	if got := gw.resolveDiscussionTitleHint(context.Background(), bot, "oc_cfg", "group", "![Image](img_v3_abc)"); got != "Hybrid bibi" {
		t.Fatalf("configured group title = %q, want Hybrid bibi", got)
	}
	if fc.calls != 0 {
		t.Fatalf("configured group should not call ListBotChats, got %d calls", fc.calls)
	}

	// 2. 未在配置里记录群名的动态群，按需拉取一次并缓存，后续直接命中缓存
	if got := gw.resolveDiscussionTitleHint(context.Background(), bot, "oc_dynamic", "group", "审查一下代码"); got != "研发报障总群" {
		t.Fatalf("dynamic group title = %q, want 研发报障总群", got)
	}
	if got := gw.CachedChatName("hunter", "oc_dynamic"); got != "研发报障总群" {
		t.Fatalf("CachedChatName = %q, want 研发报障总群", got)
	}
	if got := gw.resolveDiscussionTitleHint(context.Background(), bot, "oc_dynamic", "group", "第二条消息"); got != "研发报障总群" {
		t.Fatalf("cached dynamic group title = %q, want 研发报障总群", got)
	}
	if fc.calls != 1 {
		t.Fatalf("expected 1 cached ListBotChats call, got %d", fc.calls)
	}

	// 3. 群名缺失或单聊时回退到首条消息正文摘要
	if got := gw.resolveDiscussionTitleHint(context.Background(), bot, "oc_unnamed", "group", "审查一下代码"); got != "审查一下代码" {
		t.Fatalf("unnamed group fallback = %q, want 审查一下代码", got)
	}
	if got := gw.resolveDiscussionTitleHint(context.Background(), bot, "oc_cfg", "p2p", "私聊排查一下"); got != "私聊排查一下" {
		t.Fatalf("p2p title = %q, want 私聊排查一下", got)
	}
}

func TestGroupMemberStopAndRetryPermissions(t *testing.T) {
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID:            "lbot_1",
		Name:          "Keke",
		Profile:       "p1",
		Enabled:       true,
		TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{
			{ChatID: "oc_open", TriggerPolicy: TriggerGroup},
			{ChatID: "oc_self", TriggerPolicy: TriggerSelf},
		},
	}
	gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}

	_ = fh.SaveCard(store.LarkCard{Kind: "exec", RefID: "x_open", BotID: "lbot_1", ChatID: "oc_open", CardMsgID: "om_c1", DiscussionKey: "d_open", Status: "active"})
	_ = fh.SaveCard(store.LarkCard{Kind: "exec", RefID: "x_self", BotID: "lbot_1", ChatID: "oc_self", CardMsgID: "om_c2", DiscussionKey: "d_self", Status: "active"})

	// 1. triggerPolicy=group 群内，普通同事点击停止与重试均允许
	stopOpen, _ := json.Marshal(map[string]string{"action": "exec_stop", "execId": "x_open"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_stop_open", OperatorID: "ou_colleague", ChatID: "oc_open", MessageID: "om_c1", ActionValue: string(stopOpen),
	})
	if len(fh.stopped) != 1 || fh.stopped[0] != "x_open" {
		t.Fatalf("expected group member stop x_open, stopped=%v", fh.stopped)
	}
	retryOpen, _ := json.Marshal(map[string]string{"action": "exec_retry", "execId": "x_open"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_retry_open", OperatorID: "ou_colleague", ChatID: "oc_open", MessageID: "om_c1", ActionValue: string(retryOpen),
	})
	if len(fh.retried) != 1 || fh.retried[0] != "x_open" {
		t.Fatalf("expected group member retry x_open, retried=%v", fh.retried)
	}

	// 2. triggerPolicy=self 群内，非主人点击停止与重试均被拒绝并收到明确轻提示（不静默吞掉）
	sentBefore := len(fc.sent)
	stopSelf, _ := json.Marshal(map[string]string{"action": "exec_stop", "execId": "x_self"})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID: "ev_stop_self", OperatorID: "ou_colleague", ChatID: "oc_self", MessageID: "om_c2", ActionValue: string(stopSelf),
	})
	if len(fh.stopped) != 1 {
		t.Fatalf("unauthorized user must not stop self-only chat exec, stopped=%v", fh.stopped)
	}
	if len(fc.sent) <= sentBefore {
		t.Fatalf("expected unauthorized stop to send notice reply instead of silent drop")
	}
}

type catchupFakeClient struct {
	*fakeClient
	byChat map[string][]FetchedMessage
}

func (c *catchupFakeClient) GetMessage(_ context.Context, _, _ string, _ string) (FetchedMessage, error) {
	return FetchedMessage{}, errors.New("not found")
}

func (c *catchupFakeClient) ListRecentMessages(_ context.Context, _, chatID string, _ int) ([]FetchedMessage, error) {
	return c.byChat[chatID], nil
}

func TestReconnectCatchupMissedGroupMessages(t *testing.T) {
	base := time.Date(2026, 12, 23, 1, 10, 0, 0, time.UTC)
	oldMsgTime := base.Add(-2 * time.Hour).Format(time.RFC3339)
	missedAlertTime := base.Add(-4 * time.Minute).Format(time.RFC3339)
	alreadySeenTime := base.Add(-2 * time.Minute).Format(time.RFC3339)

	fc := &catchupFakeClient{
		fakeClient: &fakeClient{},
		byChat: map[string][]FetchedMessage{
			"oc_triage": {
				{
					MessageID: "om_seen", MsgType: "interactive", Content: "already processed",
					CreateTime: alreadySeenTime,
					Sender:     FetchedSender{ID: "cli_bitable", SenderType: "app"},
				},
				{
					MessageID: "om_missed", MsgType: "interactive", Content: "missed bitable alert",
					CreateTime: missedAlertTime,
					Sender:     FetchedSender{ID: "cli_bitable", SenderType: "app"},
				},
				{
					MessageID: "om_too_old", MsgType: "interactive", Content: "old alert before disconnect",
					CreateTime: oldMsgTime,
					Sender:     FetchedSender{ID: "cli_bitable", SenderType: "app"},
				},
			},
		},
	}
	fh := newFakeHost()
	_, _ = fh.MarkEvent("lbot_1", "msg:om_seen")

	gw := NewGateway(t.TempDir(), fc, fh)
	gw.nowFn = func() time.Time { return base }
	bot := BotConfig{
		ID:            "lbot_1",
		Name:          "Keke",
		Profile:       "p1",
		Enabled:       true,
		TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{{
			ChatID:             "oc_triage",
			TriggerPolicy:      TriggerGroup,
			NoMention:          true,
			NoMentionPolicy:    NoMentionAllowlist,
			NoMentionAllowlist: []string{"cli_bitable"},
		}},
	}
	gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}
	gw.runners["lbot_1"] = &botRunner{
		cfg:   bot,
		ident: BotIdentity{BotOpenID: "ou_keke", BotAppID: "cli_keke"},
	}
	// 模拟休眠前最后活跃水位停在 10 分钟前（H5：即使刚重连，lastSeen 距今已超过 10s 门槛，必须补拉休眠期漏单）
	gw.advanceChatWatermark("lbot_1", "oc_triage", base.Add(-10*time.Minute))

	gw.catchupMissedGroupMessages(context.Background(), bot, base, false)

	// 只补拉水位窗口内且未处理过的 om_missed，忽略过旧的 om_too_old 与已处理的 om_seen
	if len(fh.posted) != 1 || !strings.Contains(fh.posted[0], "missed bitable alert") {
		t.Fatalf("expected only missed alert to be dispatched, posted=%v", fh.posted)
	}
	// 成功后水位应推进至 base
	if wm, ok := gw.getChatWatermark("lbot_1", "oc_triage"); !ok || wm.Before(base) {
		t.Fatalf("expected watermark advanced to >= %v, got (%v, %v)", base, wm, ok)
	}
}

func TestOriginResultCardFailureNotSwallowedAndActionGrantIssued(t *testing.T) {
	home := t.TempDir()
	fc := &fakeClient{}
	fh := newFakeHost()
	gw := NewGateway(home, fc, fh)
	bot := BotConfig{
		ID:            "lbot_1",
		Name:          "Keke",
		Profile:       "p1",
		Enabled:       true,
		TriggerPolicy: TriggerGroup,
		Chats:         []ChatOverride{{ChatID: "oc_triage", TriggerPolicy: TriggerGroup}},
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	binding := store.LarkBinding{
		ID: "lb_1", BotID: "lbot_1", ChatID: "oc_triage", ChatType: "group",
		DiscussionKey: "self/d_oc_triage", MemberID: "mem_1", Active: true,
	}
	fh.bindings[fh.bkey("lbot_1", "oc_triage")] = binding

	// H1 回归：托管子任务回传轮使用 status="origin_result"，异常失败时不得被当成 silentTriage 静默吞掉错误卡
	_ = fh.SaveCard(store.LarkCard{
		Kind: "exec", RefID: "x_origin_fail", BotID: "lbot_1", ChatID: "oc_triage",
		ReplyTo: "om_origin_1", DiscussionKey: "self/d_oc_triage", Status: "origin_result",
	})
	gw.OnExecFinishedWithCard("self/d_oc_triage", "x_origin_fail", "failed", "rate limit exceeded", "")
	if len(fc.sent) == 0 {
		t.Fatal("expected failed origin_result execution to send error/retry card instead of being swallowed")
	}

	// H6 回归：真实点击结果卡「确认回填」按钮应签发 0600 一次性 action_grant 并在 metaHeader 透传
	_ = fh.SaveCard(store.LarkCard{
		Kind: "result", RefID: "x_res_1", BotID: "lbot_1", ChatID: "oc_triage",
		ReplyTo: "om_origin_1", CardMsgID: "om_res_card_1", DiscussionKey: "self/d_oc_triage",
		Status: "done", Actions: []string{"确认回填"},
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID:     "ev_grant_1",
		OperatorID:  "ou_member_a",
		ChatID:      "oc_triage",
		MessageID:   "om_res_card_1",
		ActionValue: `{"action":"result_action","botId":"lbot_1","execId":"x_res_1","idx":"0"}`,
	})
	if !strings.Contains(fh.lastMeta, "action_grant=ag_") {
		t.Fatalf("expected action_grant=ag_... in metaHeader, got %q", fh.lastMeta)
	}
	entries, err := os.ReadDir(filepath.Join(home, "lark-action-grants"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 persisted action grant file, entries=%v err=%v", entries, err)
	}
}

type senderMemberClient struct {
	*fakeClient
	membersByChat map[string][]ChatSender
	memberCalls   int
}

func (c *senderMemberClient) ListChatMembers(_ context.Context, _, chatID string) ([]ChatSender, error) {
	c.memberCalls++
	return append([]ChatSender(nil), c.membersByChat[chatID]...), nil
}

type callerSenderHost struct {
	*fakeHost
	lastCallerOpenID string
	lastCallerAppID  string
	lastSenderName   string
	lastActionSender string
}

func (h *callerSenderHost) PostFromLarkCaller(b store.LarkBinding, body, metaHeader string, attachments []string, _ *store.ExternalCard, isOwner bool, callerOpenID, callerAppID, senderName string) ([]string, error) {
	h.lastCallerOpenID = callerOpenID
	h.lastCallerAppID = callerAppID
	h.lastSenderName = senderName
	return h.fakeHost.PostFromLark(b, body, metaHeader, attachments, isOwner)
}

func (h *callerSenderHost) PostResultActionCaller(b store.LarkBinding, sourceExecID, body, metaHeader string, isOwner bool, callerOpenID, _ string, senderName string) ([]string, error) {
	h.lastCallerOpenID = callerOpenID
	h.lastActionSender = senderName
	return h.fakeHost.PostResultAction(b, sourceExecID, body, metaHeader, isOwner)
}

func TestGatewayResolvesAndCachesGroupSenderNames(t *testing.T) {
	base := &fakeClient{
		fetchedMsgs: map[string]FetchedMessage{
			"om_newcomer": {
				MessageID: "om_newcomer",
				Sender:    FetchedSender{ID: "ou_newcomer", Name: "王五"},
			},
			"om_rawid": {
				MessageID: "om_rawid",
				Sender:    FetchedSender{ID: "ou_1234567890ab", Name: "ou_1234567890ab"},
			},
		},
	}
	client := &senderMemberClient{
		fakeClient: base,
		membersByChat: map[string][]ChatSender{
			"oc_grp_names": {
				{ID: "ou_owner", Name: "邓博", SenderType: "user"},
				{ID: "ou_colleague", Name: "张三", SenderType: "user"},
			},
		},
	}
	host := &callerSenderHost{fakeHost: newFakeHost()}
	bot := BotConfig{
		ID:            "lbot_names",
		Name:          "猎荒者·马克",
		Profile:       "p_names",
		Enabled:       true,
		TriggerPolicy: TriggerGroup,
		Chats:         []ChatOverride{{ChatID: "oc_grp_names", TriggerPolicy: TriggerGroup}},
	}
	gw := NewGateway(t.TempDir(), client, host)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. 群内同事首条 @ 触发一次 ListChatMembers 并缓存姓名，透传给 callerAwarePoster 与 metaHeader
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_1",
		ChatID:      "oc_grp_names",
		ChatType:    "group",
		SenderID:    "ou_colleague",
		MessageType: "text",
		Content:     "@猎荒者·马克 排查一下白屏",
		Mentions:    []MessageMention{{Name: "猎荒者·马克"}},
	})
	if host.lastSenderName != "张三" || host.lastCallerOpenID != "ou_colleague" {
		t.Fatalf("colleague sender = (%q, %q), want (张三, ou_colleague)", host.lastSenderName, host.lastCallerOpenID)
	}
	if !strings.Contains(host.lastMeta, "sender=张三") {
		t.Fatalf("expected sender=张三 in metaHeader, got %q", host.lastMeta)
	}
	if client.memberCalls != 1 {
		t.Fatalf("ListChatMembers calls = %d, want 1", client.memberCalls)
	}

	// 2. 群内主人发第二条 @ 应直接命中群成员缓存（不重复调用 ListChatMembers）
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_2",
		ChatID:      "oc_grp_names",
		ChatType:    "group",
		SenderID:    "ou_owner",
		MessageType: "text",
		Content:     "@猎荒者·马克 看下目录结构",
		Mentions:    []MessageMention{{Name: "猎荒者·马克"}},
	})
	if host.lastSenderName != "邓博" {
		t.Fatalf("owner sender = %q, want 邓博", host.lastSenderName)
	}
	if client.memberCalls != 1 {
		t.Fatalf("expected cached ListChatMembers without refetch, calls=%d", client.memberCalls)
	}

	// 3. 刚进群不在缓存里的新同事按需回退 GetMessage 拿名并缓存；裸 open_id 应被过滤为空
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_newcomer",
		ChatID:      "oc_grp_names",
		ChatType:    "group",
		SenderID:    "ou_newcomer",
		MessageType: "text",
		Content:     "@猎荒者·马克 帮看日志",
		Mentions:    []MessageMention{{Name: "猎荒者·马克"}},
	})
	if host.lastSenderName != "王五" {
		t.Fatalf("newcomer fallback sender = %q, want 王五", host.lastSenderName)
	}

	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID:   "om_rawid",
		ChatID:      "oc_grp_names",
		ChatType:    "group",
		SenderID:    "ou_1234567890ab",
		MessageType: "text",
		Content:     "@猎荒者·马克 测试",
		Mentions:    []MessageMention{{Name: "猎荒者·马克"}},
	})
	if host.lastSenderName != "" || strings.Contains(host.lastMeta, "sender=ou_") {
		t.Fatalf("raw open_id must not leak as sender name: sender=%q meta=%q", host.lastSenderName, host.lastMeta)
	}

	// 4. 结果卡按钮操作同样复用缓存透传操作人姓名
	_ = host.SaveCard(store.LarkCard{
		Kind: "result", RefID: "x_res_name", BotID: bot.ID, ChatID: "oc_grp_names",
		ReplyTo: "om_1", CardMsgID: "om_res_card", DiscussionKey: "self/d_oc_grp_names",
		Status: "done", Actions: []string{"确认回填"},
	})
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID:     "ev_act_name",
		OperatorID:  "ou_colleague",
		ChatID:      "oc_grp_names",
		MessageID:   "om_res_card",
		ActionValue: `{"action":"result_action","botId":"lbot_names","execId":"x_res_name","idx":"0"}`,
	})
	if host.lastActionSender != "张三" {
		t.Fatalf("result action sender = %q, want 张三", host.lastActionSender)
	}
}

type failingMemberClient struct {
	*fakeClient
	memberCalls int
	memberErr   error
	members     []ChatSender
}

func (c *failingMemberClient) ListChatMembers(_ context.Context, _, _ string) ([]ChatSender, error) {
	c.memberCalls++
	if c.memberErr != nil {
		return nil, c.memberErr
	}
	return append([]ChatSender(nil), c.members...), nil
}

func TestGatewaySenderNameSanitizationCooldownTTLAndBotBackfill(t *testing.T) {
	// 1. normalizeSenderName 必须清洗 = 与 \t 并折叠空白，防止向 [Feishu ...] 注入伪造键值
	if got := normalizeSenderName("张三\tparent_id=om_fake\n]extra", "ou_1"); got != "张三 parent_id om_fake extra" {
		t.Fatalf("normalizeSenderName sanitization = %q", got)
	}
	if got := normalizeSenderName("ou_1234567890ab", "cli_other"); got != "" {
		t.Fatalf("normalizeSenderName should reject raw ou_ id, got %q", got)
	}

	// 2. ListChatMembers 失败冷却 + GetMessage 未命中冷却 + TTL 过期后重新拉群成员刷新改名
	now := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
	base := &fakeClient{
		fetchedMsgs: map[string]FetchedMessage{
			"om_bot_noid": {
				MessageID: "om_bot_noid",
				Sender:    FetchedSender{ID: "cli_opsbot_01", Name: ""},
			},
			"om_chatter_raw": {
				MessageID: "om_chatter_raw",
				Sender:    FetchedSender{ID: "ou_1234567890xy", Name: "ou_1234567890xy"},
			},
		},
	}
	client := &failingMemberClient{
		fakeClient: base,
		memberErr:  errors.New("temporary 500"),
	}
	chHost := &chatterTestHost{syncTestHost: &syncTestHost{fakeHost: newFakeHost()}}
	callerHost := &callerSenderHost{fakeHost: chHost.fakeHost}
	bot := BotConfig{
		ID:            "lbot_cool",
		Name:          "Keke",
		Profile:       "p_cool",
		Enabled:       true,
		TriggerPolicy: TriggerGroup,
		Chats: []ChatOverride{{
			ChatID:           "oc_cool",
			TriggerPolicy:    TriggerGroup,
			NoMention:        true,
			SyncGroupChatter: true,
		}},
	}
	gw := NewGateway(t.TempDir(), client, callerHost)
	gw.nowFn = func() time.Time { return now }
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{
		cfg:   bot,
		ident: BotIdentity{BotOpenID: "ou_keke_bot", BotAppID: "cli_keke", BotAppName: "Keke"},
	}
	gw.mu.Unlock()

	// 首次失败触发 1 次 ListChatMembers + 1 次 GetMessage；紧接着第二条同人消息应命中两个冷却（0 新增请求）
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_miss_1", ChatID: "oc_cool", ChatType: "group",
		SenderID: "ou_mystery", MessageType: "text", Content: "@Keke 第一次",
		Mentions: []MessageMention{{Name: "Keke"}},
	})
	if client.memberCalls != 1 || base.getMsgCalls != 1 {
		t.Fatalf("first miss calls = (members=%d, getMsg=%d), want (1, 1)", client.memberCalls, base.getMsgCalls)
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_miss_2", ChatID: "oc_cool", ChatType: "group",
		SenderID: "ou_mystery", MessageType: "text", Content: "@Keke 第二次",
		Mentions: []MessageMention{{Name: "Keke"}},
	})
	if client.memberCalls != 1 || base.getMsgCalls != 1 {
		t.Fatalf("cooldown must prevent repeat calls: (members=%d, getMsg=%d)", client.memberCalls, base.getMsgCalls)
	}

	// 推进 2 分钟越过失败冷却并恢复 ListChatMembers，拿到旧名「陈旧」
	now = now.Add(2 * time.Minute)
	client.memberErr = nil
	client.members = []ChatSender{
		{ID: "ou_mystery", Name: "陈旧", SenderType: "user"},
		{ID: "cli_opsbot_01", Name: "运维助手", SenderType: "app"},
	}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_ok_1", ChatID: "oc_cool", ChatType: "group",
		SenderID: "ou_mystery", MessageType: "text", Content: "@Keke 恢复",
		Mentions: []MessageMention{{Name: "Keke"}},
	})
	if callerHost.lastSenderName != "陈旧" || client.memberCalls != 2 {
		t.Fatalf("after cooldown recovery: sender=%q memberCalls=%d", callerHost.lastSenderName, client.memberCalls)
	}

	// 3. botSender 且 ev.SenderID 为空：应复用 GetMessage 拿到的 cli_opsbot_01 回填 CallerAppID 并命中群成员缓存名「运维助手」
	beforeGet := base.getMsgCalls
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bot_noid", ChatID: "oc_cool", ChatType: "group",
		SenderID: "", SenderType: "app", MessageType: "text", Content: "告警恢复",
	})
	if callerHost.lastCallerAppID != "cli_opsbot_01" || callerHost.lastSenderName != "运维助手" {
		t.Fatalf("bot empty SenderID backfill = (appID=%q, sender=%q), want (cli_opsbot_01, 运维助手)", callerHost.lastCallerAppID, callerHost.lastSenderName)
	}
	if base.getMsgCalls-beforeGet != 1 {
		t.Fatalf("bot empty SenderID should call GetMessage once without duplicate, delta=%d", base.getMsgCalls-beforeGet)
	}

	// 4. 推进 31 分钟越过 chatMemberCacheTTL：改名后的成员应重新拉取并刷新缓存
	now = now.Add(31 * time.Minute)
	client.members = []ChatSender{{ID: "ou_mystery", Name: "陈新", SenderType: "user"}}
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_ttl_1", ChatID: "oc_cool", ChatType: "group",
		SenderID: "ou_mystery", MessageType: "text", Content: "@Keke 改名后",
		Mentions: []MessageMention{{Name: "Keke"}},
	})
	if callerHost.lastSenderName != "陈新" || client.memberCalls != 3 {
		t.Fatalf("after TTL expiry: sender=%q memberCalls=%d, want (陈新, 3)", callerHost.lastSenderName, client.memberCalls)
	}

	// 5. recordGroupChatter：禁止把裸 ou_ 写入 AuthorName，且第二次同人旁听受 senderMisses 冷却不重复调 GetMessage
	gwCh := NewGateway(t.TempDir(), client, chHost)
	gwCh.nowFn = func() time.Time { return now }
	chBot := BotConfig{
		ID: "lbot_ch", Name: "Keke", Profile: "p_ch", Enabled: true, TriggerPolicy: TriggerSelf,
		Chats: []ChatOverride{{ChatID: "oc_ch", SyncGroupChatter: true}},
	}
	chHost.bindings[chHost.bkey("lbot_ch", "oc_ch")] = store.LarkBinding{
		ID: "lb_ch", BotID: "lbot_ch", ChatID: "oc_ch", ChatType: "group", DiscussionKey: "disc_ch", Active: true,
	}
	gwCh.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{chBot}})
	beforeChGet := base.getMsgCalls
	gwCh.HandleMessage(context.Background(), chBot, MessageEvent{
		EventID: "ev_ch_1", MessageID: "om_chatter_raw", ChatID: "oc_ch", ChatType: "group",
		SenderID: "ou_1234567890xy", SenderType: "user", MessageType: "text", Content: "旁听一",
	})
	gwCh.HandleMessage(context.Background(), chBot, MessageEvent{
		EventID: "ev_ch_2", MessageID: "om_chatter_raw_2", ChatID: "oc_ch", ChatType: "group",
		SenderID: "ou_1234567890xy", SenderType: "user", MessageType: "text", Content: "旁听二",
	})
	if len(chHost.chatters) != 2 {
		t.Fatalf("expected 2 chatter messages, got %d", len(chHost.chatters))
	}
	for i, ch := range chHost.chatters {
		if strings.HasPrefix(ch.senderName, "ou_") {
			t.Fatalf("chatter[%d] leaked raw open_id as senderName: %q", i, ch.senderName)
		}
	}
	if base.getMsgCalls-beforeChGet != 1 {
		t.Fatalf("chatter senderMisses cooldown must limit GetMessage to 1 call, got %d", base.getMsgCalls-beforeChGet)
	}
}

func TestDownloadEventAttachmentsPostMediaAndSymmetricParentDebounce(t *testing.T) {
	// 1. 带内嵌图的 post 成功下载附件，纯文本 post 在 Bot 模式下不进 stageAttachment 也不触发 GetMessage
	imgFile := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(imgFile, []byte("pngdata"), 0o600); err != nil {
		t.Fatal(err)
	}
	postMsg := FetchedMessage{
		MessageID: "om_post_img", MsgType: "post", Content: "![Image](img_v3_0218j_abcdef123456)\n看图",
	}
	postMsg.Resources = append(postMsg.Resources, struct {
		Key       string `json:"key"`
		Type      string `json:"type"`
		LocalPath string `json:"local_path"`
		Error     bool   `json:"error"`
	}{Key: "img_v3_0218j_abcdef123456", Type: "image", LocalPath: imgFile})
	fc := &fakeClient{
		fetchedMsgs: map[string]FetchedMessage{"om_post_img": postMsg},
	}
	fh := newFakeHost()
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := BotConfig{
		ID: "lbot_post", Name: "Keke", Profile: "p_post", Enabled: true,
		WorkspaceID: "w_1", Agent: "claude", TriggerPolicy: TriggerSelf,
	}
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 纯文字 post 直接执行，不暂存且不查 GetMessage
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_post_txt", ChatID: "oc_p2p_post", ChatType: "p2p", SenderID: "ou_owner",
		MessageType: "post", Content: "纯文字富文本",
	})
	if len(fh.posted) != 1 || fc.getMsgCalls != 0 {
		t.Fatalf("plain text post should execute directly without GetMessage: posted=%d getMsg=%d", len(fh.posted), fc.getMsgCalls)
	}

	// 图文混排 post 自动下载附件进 PostFromLark
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_post_img", ChatID: "oc_p2p_post", ChatType: "p2p", SenderID: "ou_owner",
		MessageType: "post", Content: "![Image](img_v3_0218j_abcdef123456)\n看图",
	})
	if len(fh.posted) != 2 || len(fh.postedAtts) < 2 || len(fh.postedAtts[1]) == 0 {
		t.Fatalf("post with embedded image should download attachments: posted=%d atts=%v", len(fh.posted), fh.postedAtts)
	}

	// 2. 防抖对称合并：首条无 ParentID + 次条带 ParentID 合并为一轮并保留该 ParentID
	fhDeb := newFakeHost()
	gwDeb := NewGateway(t.TempDir(), &fakeClient{}, fhDeb)
	gwDeb.debounceWindow = 30 * time.Millisecond
	gwDeb.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	defer gwDeb.Stop()
	gwDeb.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_sym_1", ChatID: "oc_p2p_sym", ChatType: "p2p", SenderID: "ou_owner",
		MessageType: "text", Content: "先说一句",
	})
	gwDeb.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_sym_2", ParentID: "om_target_parent", ChatID: "oc_p2p_sym", ChatType: "p2p", SenderID: "ou_owner",
		MessageType: "text", Content: "补充引用",
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		fhDeb.mu.Lock()
		n := len(fhDeb.posted)
		fhDeb.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fhDeb.mu.Lock()
	posted := append([]string(nil), fhDeb.posted...)
	lastMeta := fhDeb.lastMeta
	fhDeb.mu.Unlock()
	if len(posted) != 1 || !strings.Contains(posted[0], "先说一句\n补充引用") || !strings.Contains(lastMeta, "parent_id=om_target_parent") {
		t.Fatalf("expected symmetric parent coalesce, posted=%v meta=%q", posted, lastMeta)
	}
}

func TestGatewayExplicitBareMentionDispatchesAndBackfillsReplyTo(t *testing.T) {
	videoMsg := FetchedMessage{
		MessageID:  "om_video_1",
		MsgType:    "media",
		CreateTime: "2026-12-28 13:50",
		Content:    `<video key="file_v3_demo" name="火花.mp4" duration="2s"/>`,
		Sender:     FetchedSender{ID: "ou_designer", Name: "许鹏"},
	}
	replyMissingParent := FetchedMessage{
		MessageID: "om_bare_reply_no_event_parent",
		MsgType:   "text",
		Content:   "@Keke",
		ReplyTo:   "om_video_1",
		Sender:    FetchedSender{ID: "ou_designer", Name: "许鹏"},
	}
	fc := &fakeClient{
		fetchedMsgs: map[string]FetchedMessage{
			"om_video_1":                    videoMsg,
			"om_bare_reply_no_event_parent": replyMissingParent,
		},
		recentMsgs: []FetchedMessage{videoMsg},
	}
	fh := newFakeHost()
	ctxCount := 10
	bot := NormalizeBot(BotConfig{
		ID: "lbot_media", Name: "Keke", Profile: "cli_keke", Enabled: true,
		WorkspaceID: "w_works", Agent: "antigravity",
		TriggerPolicy: TriggerGroup, GroupContextCount: 0,
		Chats: []ChatOverride{{
			ChatID:            "oc_media",
			Name:              "动效素材质检",
			TriggerPolicy:     TriggerGroup,
			GroupContextCount: &ctxCount,
		}},
	})
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})

	// 1. 先发视频再单发纯 "@Keke"（无正文、无 parent_id）：必须派发并带上近期群上下文
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bare_only", ChatID: "oc_media", ChatType: "group",
		SenderID: "ou_designer", MessageType: "text", Content: "@Keke",
		Mentions: []MessageMention{{Key: "@_user_1", Name: "Keke"}},
	})
	if len(fh.posted) != 1 || !strings.Contains(fh.lastMeta, "message_id=om_bare_only") || !strings.Contains(fh.lastMeta, "火花.mp4") {
		t.Fatalf("explicit bare @mention should dispatch with group context, posted=%d meta=%q", len(fh.posted), fh.lastMeta)
	}

	// 2. 回复视频消息只发 "@Keke"，事件未带 parent_id/reply_to：自动反查补回 parent_id 并展开引用块
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bare_reply_no_event_parent", ChatID: "oc_media", ChatType: "group",
		SenderID: "ou_designer", MessageType: "text", Content: "@Keke",
		Mentions: []MessageMention{{Key: "@_user_1", Name: "Keke"}},
	})
	if len(fh.posted) != 2 || !strings.Contains(fh.lastMeta, "parent_id=om_video_1") || !strings.Contains(fh.lastMeta, "[Quoted message om_video_1") {
		t.Fatalf("bare reply mention should backfill reply_to into parent_id, posted=%d meta=%q", len(fh.posted), fh.lastMeta)
	}

	// 3. 回复某条拉取失败的父消息只发 "@Keke"：不能因 quotedBlock 为空而静默丢弃
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_bare_reply_missing_parent", ChatID: "oc_media", ChatType: "group",
		ParentID: "om_gone_parent", SenderID: "ou_designer", MessageType: "text", Content: "@Keke",
		Mentions: []MessageMention{{Key: "@_user_1", Name: "Keke"}},
	})
	if len(fh.posted) != 3 || !strings.Contains(fh.lastMeta, "parent_id=om_gone_parent") {
		t.Fatalf("bare reply mention with unfetchable parent should still dispatch, posted=%d meta=%q", len(fh.posted), fh.lastMeta)
	}
}
