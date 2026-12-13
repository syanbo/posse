package daemon

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/lark"
	"posse/internal/store"
)

type nativeLarkTestClient struct {
	mu      sync.Mutex
	sent    []string
	patched []string
	nextID  int
}

func (c *nativeLarkTestClient) Profiles(context.Context) ([]lark.ProfileInfo, error) {
	return []lark.ProfileInfo{{Name: "ops", AppID: "cli_ops", Brand: "feishu", Active: true}}, nil
}
func (c *nativeLarkTestClient) OwnerOpenID(context.Context, string) (string, error) {
	return "ou_owner", nil
}
func (c *nativeLarkTestClient) Consume(ctx context.Context, _, _ string, onReady func(), _ func([]byte)) error {
	if onReady != nil {
		onReady()
	}
	<-ctx.Done()
	return nil
}
func (c *nativeLarkTestClient) SendCard(_ context.Context, _, _, cardJSON string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	c.sent = append(c.sent, cardJSON)
	return "om_sent_" + string(rune('0'+c.nextID)), nil
}
func (c *nativeLarkTestClient) ReplyCard(_ context.Context, _, _ string, _ bool, cardJSON string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	c.sent = append(c.sent, cardJSON)
	return "om_reply_" + string(rune('0'+c.nextID)), nil
}
func (c *nativeLarkTestClient) ReplyText(_ context.Context, _, _ string, _ bool, _ string) (string, error) {
	return "om_txt_1", nil
}
func (c *nativeLarkTestClient) PatchCard(_ context.Context, _, _, cardJSON string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.patched = append(c.patched, cardJSON)
	return nil
}
func (c *nativeLarkTestClient) SendFile(_ context.Context, _, _, _ string) error { return nil }
func (c *nativeLarkTestClient) DownloadResource(_ context.Context, _, _, _, _, _ string) (string, error) {
	return "", nil
}

// TestNativeBotStartPromptLarkHintOnlyWhenBound 验证仅当讨论已绑定飞书时才注入 posse-lark 尾块说明，不污染纯桌面会话。
func TestNativeBotStartPromptLarkHintOnlyWhenBound(t *testing.T) {
	disc := store.Discussion{Key: "self/d1", Title: "报障排查"}
	m := store.Member{ID: "mb1", Name: "猎荒者", Agent: "antigravity"}
	w := store.Workspace{ID: "w1", Path: "/tmp/w1"}
	src := store.ContextSource{Request: store.DiscMessage{Body: "排查 20261213-2417"}}

	plain := nativeBotStartPrompt(disc, m, src, w, nil, "", "", false)
	if strings.Contains(plain, "posse-lark") {
		t.Fatalf("non-lark native prompt must not include posse-lark hint: %s", plain)
	}
	bound := nativeBotStartPrompt(disc, m, src, w, nil, "", "", true)
	if !strings.Contains(bound, "posse-lark") || !strings.Contains(bound, "lark-cli") {
		t.Fatalf("lark-bound native prompt missing posse-lark directive hint: %s", bound)
	}
}

// TestFinalizeNativeBotRoundRichCardAndActions 验证原生单机器人回合支持通过 ```posse-lark 同时输出富组件 2.0 卡片与底部「确认回填」按钮，
// 且桌面讨论消息仅存剥离尾块后的干净 Markdown，飞书端原地刷新富卡片并持久化 CardSpec/Actions。
func TestFinalizeNativeBotRoundRichCardAndActions(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	h := larkHost{d: d}

	botCfg := lark.BotConfig{
		ID:            "b_hunter",
		Name:          "猎荒者",
		Profile:       "ops",
		Enabled:       true,
		WorkspaceID:   w.ID,
		Agent:         "antigravity",
		DiscussionKey: disc.Key,
		TriggerPolicy: lark.TriggerGroup,
	}
	fc := &nativeLarkTestClient{}
	gw := lark.NewGateway(d.cfg.Home, fc, h)
	gw.Reload(lark.Config{OwnerOpenID: "ou_owner", Bots: []lark.BotConfig{botCfg}})
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()

	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID:            "lb_1",
		BotID:         botCfg.ID,
		ChatID:        "oc_triage",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		WorkspaceID:   w.ID,
		Agent:         "antigravity",
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}

	memberID, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "猎荒者",
		Agent:       "antigravity",
		WorkspaceID: w.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, execs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key,
		Body:       "排查 20261213-2417",
		Target:     memberID,
		Targets:    []string{memberID},
		ClientID:   "c-native-rich",
		At:         time.Now(),
	})
	if err != nil || len(execs) != 1 {
		t.Fatalf("PostMessageMulti failed: err=%v execs=%d", err, len(execs))
	}
	taskID := store.NewID("k_")
	x, ok, err := d.claimExecution(store.ClaimInput{Exec: execs[0].ID, TaskID: taskID, At: time.Now()})
	if err != nil || !ok {
		t.Fatalf("claimExecution failed: ok=%v err=%v", ok, err)
	}
	taskObj := store.Task{
		ID:           taskID,
		Title:        "triage",
		WorkspaceID:  w.ID,
		Agent:        "antigravity",
		Worker:       "t_native_1",
		Status:       store.TaskRunning,
		DiscussionID: disc.Key,
		CreatedAt:    time.Now(),
	}
	if err := d.store.BindWorker(x.ID, taskObj); err != nil {
		t.Fatal(err)
	}
	// 预先登记一条进行中的进度卡，验证终态会原地刷新该卡而非补发双卡
	if err := d.store.SaveLarkCard(store.LarkCard{
		Kind:          "exec",
		RefID:         x.ID,
		BotID:         botCfg.ID,
		ChatID:        "oc_triage",
		ReplyTo:       "om_user_1",
		CardMsgID:     "om_prog_1",
		DiscussionKey: disc.Key,
		Status:        "running",
	}); err != nil {
		t.Fatal(err)
	}

	rawReply := strings.TrimSpace(`
已完成 20261213-2417 排查：命中旧缓存锁等待，建议回填记录。

` + "```posse-lark" + `
{
  "card": {
    "schema": "2.0",
    "header": {
      "title": {"tag": "plain_text", "content": "报障排查 · 20261213-2417"},
      "template": "orange"
    },
    "body": {
      "elements": [
        {
          "tag": "column_set",
          "columns": [
            {"tag": "column", "width": "weighted", "weight": 1, "elements": [{"tag": "markdown", "content": "**单号**\n20261213-2417"}]},
            {"tag": "column", "width": "weighted", "weight": 1, "elements": [{"tag": "markdown", "content": "**结论**\n缓存锁等待"}]}
          ]
        },
        {
          "tag": "collapsible_panel",
          "header": {"title": {"tag": "plain_text", "content": "日志证据"}},
          "elements": [{"tag": "markdown", "content": "trace_id=abc123"}]
        }
      ]
    }
  },
  "actions": ["确认回填", "暂不回填"]
}
` + "```")

	s := &session{ID: taskObj.Worker}
	if ok := d.finalizeNativeBotRound(s, disc, taskObj, x, rawReply); !ok {
		t.Fatal("finalizeNativeBotRound returned false")
	}

	// 1. 桌面讨论消息正文必须已剥离 posse-lark 块，不含原始 JSON
	replyBody, ok := h.ExecutionReply(x.ID)
	if !ok {
		t.Fatal("ExecutionReply missing after finalizeNativeBotRound")
	}
	if strings.Contains(replyBody, "posse-lark") || strings.Contains(replyBody, "collapsible_panel") {
		t.Fatalf("desktop discussion reply must not contain raw posse-lark JSON: %q", replyBody)
	}
	if !strings.Contains(replyBody, "已完成 20261213-2417 排查") {
		t.Fatalf("unexpected cleaned desktop reply: %q", replyBody)
	}

	// 2. 等待异步网关原地刷新进度卡，验证富组件 2.0 + 底部「确认回填」按钮 + 持久化
	deadline := time.Now().Add(3 * time.Second)
	var patchedCard string
	for time.Now().Before(deadline) {
		fc.mu.Lock()
		if len(fc.patched) > 0 {
			patchedCard = fc.patched[len(fc.patched)-1]
		}
		fc.mu.Unlock()
		if patchedCard != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if patchedCard == "" {
		t.Fatal("timed out waiting for lark PatchCard after finalizeNativeBotRound")
	}
	fc.mu.Lock()
	sentCount := len(fc.sent)
	fc.mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("expected zero duplicate cards when patching in place, sent=%d", sentCount)
	}
	if !strings.Contains(patchedCard, `"template":"orange"`) ||
		!strings.Contains(patchedCard, `"tag":"collapsible_panel"`) ||
		!strings.Contains(patchedCard, `"action":"result_action"`) ||
		!strings.Contains(patchedCard, "确认回填") {
		t.Fatalf("patched card missing rich components or action button: %s", patchedCard)
	}

	savedCard, err := d.store.LarkCard("result", x.ID)
	if err != nil {
		t.Fatalf("expected persisted result card in store: %v", err)
	}
	if len(savedCard.Actions) != 2 || savedCard.Actions[0] != "确认回填" || savedCard.CardSpec == "" {
		t.Fatalf("unexpected persisted result card: %+v", savedCard)
	}
}
