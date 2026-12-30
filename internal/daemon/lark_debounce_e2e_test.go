package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"posse/internal/lark"
	"posse/internal/store"
)

type debounceE2EClient struct {
	daemonTestUserClient
	members []lark.ChatSender
}

func (c *debounceE2EClient) ListChatMembers(context.Context, string, string) ([]lark.ChatSender, error) {
	return c.members, nil
}

// TestLarkDebounceProductionDefaultsEndToEnd 用真实 Daemon + SQLite + larkHost + Gateway.Start 默认窗口，
// 端到端模拟免 @ 群在活跃执行期间连续收到纯表情、主人发言与多位同事连发消息的完整合并与唤醒链路。
func TestLarkDebounceProductionDefaultsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real-clock debounce end-to-end test in -short mode")
	}

	d, w, disc := newDiscDaemon(t)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "咖啡",
		Agent:       "claude",
		WorkspaceID: w.ID,
		Permission:  store.BotPermReadOnly,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatalf("add member: %v", err)
	}

	bot := lark.NormalizeBot(lark.BotConfig{
		ID:            "lbot_coffee",
		Name:          "咖啡",
		Profile:       "coffee",
		Enabled:       true,
		Agent:         "claude",
		WorkspaceID:   w.ID,
		DiscussionKey: disc.Key,
		TriggerPolicy: lark.TriggerGroup,
		Chats: []lark.ChatOverride{
			{
				ChatID:           "oc_coffee_grp",
				DiscussionKey:    disc.Key,
				TriggerPolicy:    lark.TriggerGroup,
				NoMention:        true,
				NoMentionPolicy:  lark.NoMentionAll,
				SyncGroupChatter: true,
			},
		},
	})

	cli := &debounceE2EClient{
		daemonTestUserClient: daemonTestUserClient{ownerID: "ou_owner"},
		members: []lark.ChatSender{
			{ID: "ou_owner", Name: "邓博"},
			{ID: "ou_xiejian", Name: "谢建"},
			{ID: "ou_wangwu", Name: "王五"},
		},
	}
	host := larkHost{d: d}
	gw := lark.NewGateway(d.cfg.Home, cli, host)
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		gw.Stop()
	}()
	gw.Start(ctx, lark.Config{
		OwnerOpenID: "ou_owner",
		Bots:        []lark.BotConfig{bot},
	})

	// 预先建立飞书群绑定并启动第 0 轮活跃执行，使会话处于真实“忙”态
	binding := store.LarkBinding{
		ID:            "lb_coffee",
		BotID:         bot.ID,
		ChatID:        "oc_coffee_grp",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      mid,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
	}
	if err := d.store.SaveLarkBinding(binding); err != nil {
		t.Fatalf("SaveLarkBinding: %v", err)
	}
	initIDs, err := host.PostFromLarkCaller(binding, "初始任务执行中", "[Feishu]", nil, nil, true, "ou_owner", "", "邓博")
	if err != nil || len(initIDs) != 1 {
		t.Fatalf("start active round: ids=%v err=%v", initIDs, err)
	}
	activeExec := waitExec(t, d, initIDs[0], store.ExecRunning)

	// 1. 忙态下依次涌入：纯表情 + 主人发言 + 谢建引用回复 + 2s 后谢建补发 + 王五接话
	gw.HandleMessage(ctx, bot, lark.MessageEvent{
		MessageID: "om_e2e_emoji", ChatID: "oc_coffee_grp", ChatType: "group",
		SenderID: "ou_xiejian", MessageType: "text", Content: "[泣不成声]",
	})
	gw.HandleMessage(ctx, bot, lark.MessageEvent{
		MessageID: "om_e2e_owner", ChatID: "oc_coffee_grp", ChatType: "group",
		SenderID: "ou_owner", MessageType: "text", Content: "然后他就想办法搞好了",
	})
	gw.HandleMessage(ctx, bot, lark.MessageEvent{
		MessageID: "om_e2e_xj1", ParentID: "om_e2e_owner", ChatID: "oc_coffee_grp", ChatType: "group",
		SenderID: "ou_xiejian", MessageType: "text", Content: "@邓博 倒也没有，异曲同工",
	})
	// 等待 2.2s（已超过默认 1.5s 普通防抖窗），验证忙时攒批仍稳稳拦截，不拆轮、不进队列
	time.Sleep(2200 * time.Millisecond)
	gw.HandleMessage(ctx, bot, lark.MessageEvent{
		MessageID: "om_e2e_xj2", ChatID: "oc_coffee_grp", ChatType: "group",
		SenderID: "ou_xiejian", MessageType: "text", Content: "让输出的里面不要包含这种细节就行了",
	})
	gw.HandleMessage(ctx, bot, lark.MessageEvent{
		MessageID: "om_e2e_ww1", ChatID: "oc_coffee_grp", ChatType: "group",
		SenderID: "ou_wangwu", MessageType: "text", Content: "确实，这样清爽很多",
	})

	// 再静默 5.2s（已超过免 @ 群 5s 闲时静默窗，但小于 15s 忙时窗口）：
	// 此时队列仍应只有初始的 1 个 running 轮次，绝未刷出多余排队项
	time.Sleep(5200 * time.Millisecond)
	qBefore, err := d.store.MemberQueue(mid)
	if err != nil {
		t.Fatal(err)
	}
	if len(qBefore) != 1 || qBefore[0].ID != activeExec.ID {
		t.Fatalf("expected busy session to keep queue clean (only active exec), got %+v", qBefore)
	}

	// 2. 结束当前活跃轮次：Daemon 通过真实 larkOnExecFinished 唤醒网关，应立即提前刷出（远早于 15s 忙时上限）
	stopAt := time.Now()
	if err := host.StopExecution(activeExec.ID); err != nil {
		t.Fatalf("StopExecution: %v", err)
	}

	var newExecs []store.Execution
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		all, err := d.store.Executions(disc.Key)
		if err != nil {
			t.Fatal(err)
		}
		newExecs = newExecs[:0]
		for _, x := range all {
			if x.ID != activeExec.ID {
				newExecs = append(newExecs, x)
			}
		}
		if len(newExecs) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if elapsed := time.Since(stopAt); elapsed > 2*time.Second {
		t.Fatalf("expected immediate flush after active round finished, took %v", elapsed)
	}
	if len(newExecs) != 2 {
		t.Fatalf("expected 2 merged executions (1 owner + 1 multi-colleague batch), got %d: %+v", len(newExecs), newExecs)
	}

	// 3. 核查真实 SQLite 中的消息与信任级别
	var ownerFound, groupFound bool
	for _, x := range newExecs {
		msg, err := d.store.DiscMessage(x.Message)
		if err != nil {
			t.Fatal(err)
		}
		switch x.Trust {
		case store.TrustOwner:
			ownerFound = true
			if x.CallerOpenID != "ou_owner" || msg.AuthorName != "邓博" || !strings.Contains(msg.Body, "然后他就想办法搞好了") {
				t.Fatalf("unexpected owner execution/message: exec=%+v msg=%+v", x, msg)
			}
		case store.TrustExternal:
			groupFound = true
			if msg.AuthorID != "lark:member" || msg.AuthorName != "谢建, 王五" {
				t.Fatalf("unexpected multi-sender message author: id=%q name=%q", msg.AuthorID, msg.AuthorName)
			}
			for _, want := range []string{
				"[Batched group messages: 3 consecutive messages from 2 participants",
				"parent_id=om_e2e_owner",
				"[谢建] @邓博 倒也没有，异曲同工",
				"[谢建] 让输出的里面不要包含这种细节就行了",
				"[王五] 确实，这样清爽很多",
			} {
				if !strings.Contains(msg.Body, want) {
					t.Fatalf("merged colleague message missing %q, got:\n%s", want, msg.Body)
				}
			}
		default:
			t.Fatalf("unexpected trust %q on exec %+v", x.Trust, x)
		}
	}
	if !ownerFound || !groupFound {
		t.Fatalf("expected both owner and external merged executions, ownerFound=%v groupFound=%v", ownerFound, groupFound)
	}

	// 确认纯表情 [泣不成声] 仅落库为 chatter，未生成 execution
	msgs, err := d.store.DiscMessages(disc.Key, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	chatterFound := false
	for _, m := range msgs {
		if m.Body == "[泣不成声]" && strings.Contains(m.ClientID, "lark-chatter-") && m.Execution == "" && m.Target == "" {
			chatterFound = true
			break
		}
	}
	if !chatterFound {
		t.Fatalf("expected pure emoji [泣不成声] recorded only as lark-chatter, msgs=%+v", msgs)
	}
}
