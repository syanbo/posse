package lark

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/store"
)

type fakeReactionClient struct {
	*fakeClient
	reactions    []string
	reactionErr  error
	reactionHook func(ctx context.Context, msgID, emojiType string) error
	replyTextErr error
	sentTexts    []fakeTextCall
	sendTextErr  error
}

func newFakeReactionClient() *fakeReactionClient {
	return &fakeReactionClient{fakeClient: &fakeClient{}}
}

func (f *fakeReactionClient) AddReaction(ctx context.Context, _, messageID, emojiType string) error {
	f.mu.Lock()
	hook := f.reactionHook
	err := f.reactionErr
	f.mu.Unlock()
	if hook != nil {
		if herr := hook(ctx, messageID, emojiType); herr != nil {
			return herr
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil {
		return err
	}
	f.reactions = append(f.reactions, messageID+":"+emojiType)
	return nil
}

func (f *fakeReactionClient) ReplyText(ctx context.Context, profile, msgID string, inThread bool, text string) (string, error) {
	f.mu.Lock()
	err := f.replyTextErr
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return f.fakeClient.ReplyText(ctx, profile, msgID, inThread, text)
}

func (f *fakeReactionClient) SendText(_ context.Context, profile, chatID, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendTextErr != nil {
		return "", f.sendTextErr
	}
	f.nextID++
	f.sentTexts = append(f.sentTexts, fakeTextCall{profile: profile, target: chatID, text: text})
	return "om_send_text_" + string(rune('0'+f.nextID)), nil
}

func newLightweightTestGateway(t *testing.T, fc Client, fh Host, bot BotConfig) *Gateway {
	t.Helper()
	gw := NewGateway(t.TempDir(), fc, fh)
	gw.Reload(Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}})
	gw.mu.Lock()
	gw.runners[bot.ID] = &botRunner{
		cfg:    bot,
		cancel: func() {},
		ident:  BotIdentity{BotOpenID: "ou_bot", BotAppID: "cli_a", BotAppName: "Keke"},
	}
	gw.mu.Unlock()
	t.Cleanup(gw.Stop)
	return gw
}

func TestGatewayLightweightGroupAndDMRoundTrip(t *testing.T) {
	fc := newFakeReactionClient()
	fh := newFakeHost()
	bot := BotConfig{
		ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
		Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		ExternalDM: &ExternalDMConfig{
			Policy:       ExternalDMAllowlist,
			AllowedUsers: []string{"ou_colleague"},
			WorkspaceID:  "w_works",
		},
	}
	gw := newLightweightTestGateway(t, fc, fh, bot)

	// 1. 群聊 @Keke 简短调侃：贴 Typing 表情（不撤回），0 张进度卡，长思考+流式草稿不升卡，结束直发纯文本。
	fh.nextExecID = "x_grp_1"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_grp_1", ChatID: "oc_grp1", ChatType: "group",
		SenderID: "ou_owner", Content: "@_user_1 让你干活磨磨唧唧的",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
	})
	if len(fc.reactions) != 1 || fc.reactions[0] != "om_grp_1:Typing" {
		t.Fatalf("expected Typing reaction on om_grp_1, got %+v", fc.reactions)
	}
	if len(fc.sent) != 0 {
		t.Fatalf("lightweight mode must not pre-send progress card, sent=%+v", fc.sent)
	}
	if c, err := fh.GetCard("exec", "x_grp_1"); err != nil || c.Status != "lightweight" || c.CardMsgID != "" {
		t.Fatalf("expected lightweight exec card record, got %+v err=%v", c, err)
	}

	// 长时间思考 + 流式出字 + Posse 控制命令均不得升进度卡
	longAgo := time.Now().Add(-5 * time.Minute)
	fh.execSnaps["x_grp_1"] = ExecSnap{
		ID: "x_grp_1", Discussion: "self/d_oc_grp1", Agent: "antigravity",
		State: "running", StartedAt: &longAgo,
		Tool: "bash", ToolInput: "posse discussion read self/d_oc_grp1",
		Draft: "冤枉，顶嘴又不用拉大文件、逐帧解码，当然 11 秒就回完了。",
	}
	gw.tickProgress(context.Background())
	if len(fc.sent) != 0 {
		t.Fatalf("thinking duration, draft text, or posse control tool must not promote progress card, sent=%+v", fc.sent)
	}

	// 完成后直接引用原消息发纯文本，不发卡片
	replyText := "冤枉，顶嘴又不用拉大文件、逐帧解码，当然 11 秒就回完了。"
	gw.OnExecFinished("self/d_oc_grp1", "x_grp_1", "done", replyText)
	if len(fc.sent) != 0 || len(fc.patched) != 0 {
		t.Fatalf("expected zero cards for lightweight plain reply, sent=%d patched=%d", len(fc.sent), len(fc.patched))
	}
	if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].target != "om_grp_1" || fc.repliedTexts[0].inThread || fc.repliedTexts[0].text != replyText {
		t.Fatalf("expected plain ReplyText quoting om_grp_1, got %+v", fc.repliedTexts)
	}

	// 2. 主人 1:1 单聊同样默认生效轻量模式
	fh.nextExecID = "x_dm_owner"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_dm_1", ChatID: "oc_dm_owner", ChatType: "p2p",
		SenderID: "ou_owner", Content: "在吗",
	})
	if len(fc.reactions) != 2 || fc.reactions[1] != "om_dm_1:Typing" {
		t.Fatalf("expected Typing reaction on owner DM, got %+v", fc.reactions)
	}
	if len(fc.sent) != 0 {
		t.Fatalf("owner DM lightweight mode must not pre-send progress card, sent=%+v", fc.sent)
	}
	gw.OnExecFinished("self/d_oc_dm_owner", "x_dm_owner", "done", "在的，什么事？")
	if len(fc.sent) != 0 || len(fc.repliedTexts) != 2 || fc.repliedTexts[1].target != "om_dm_1" || fc.repliedTexts[1].text != "在的，什么事？" {
		t.Fatalf("expected owner DM plain reply without card, sent=%d texts=%+v", len(fc.sent), fc.repliedTexts)
	}

	// 3. 外部同事 1:1 单聊同样默认生效轻量模式
	fh.nextExecID = "x_dm_ext"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_dm_ext", ChatID: "oc_dm_ext", ChatType: "p2p",
		SenderID: "ou_colleague", Content: "元旦放几天",
	})
	if len(fc.reactions) != 3 || fc.reactions[2] != "om_dm_ext:Typing" {
		t.Fatalf("expected Typing reaction on external DM, got %+v", fc.reactions)
	}
	gw.OnExecFinished("self/d_oc_dm_ext", "x_dm_ext", "done", "按法定放三天。")
	if len(fc.sent) != 0 || len(fc.repliedTexts) != 3 || fc.repliedTexts[2].target != "om_dm_ext" {
		t.Fatalf("expected external DM plain reply without card, sent=%d texts=%+v", len(fc.sent), fc.repliedTexts)
	}

	// 4. 话题内回复保留 inThread
	fh.nextExecID = "x_thread_1"
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		MessageID: "om_th_1", ChatID: "oc_grp1", ChatType: "group",
		ThreadID: "omt_1", RootID: "om_root_1",
		SenderID: "ou_owner", Content: "@_user_1 收到没",
		Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
	})
	gw.OnExecFinished("self/d_oc_grp1", "x_thread_1", "done", "收到啦。")
	if len(fc.repliedTexts) != 4 || !fc.repliedTexts[3].inThread || fc.repliedTexts[3].target != "om_th_1" {
		t.Fatalf("expected in-thread plain reply, got %+v", fc.repliedTexts[3])
	}
}

func TestGatewayLightweightPromotesOnHeavySignals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(fh *fakeHost, execID string)
	}{
		{
			name: "substantive tool",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "running", Tool: "bash", ToolInput: "rg -n foo internal/",
				}
			},
		},
		{
			name: "compound shell command with posse prefix",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "running", Tool: "bash", ToolInput: "posse discussion read self/d_oc_grp1 && ls",
				}
			},
		},
		{
			name: "trace count positive",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "running", TraceCount: 1,
				}
			},
		},
		{
			name: "held state",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: store.ExecHeld,
				}
			},
		},
		{
			name: "blocked state",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: store.ExecBlocked,
				}
			},
		},
		{
			name: "pending approval",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "waiting", PendingApproval: true,
				}
			},
		},
		{
			name: "subagents spawned",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "running", Subagents: 1,
				}
			},
		},
		{
			name: "queued behind active execution",
			setup: func(fh *fakeHost, execID string) {
				fh.execSnaps["x_running_prev"] = ExecSnap{
					ID: "x_running_prev", Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "running",
				}
				fh.execSnaps[execID] = ExecSnap{
					ID: execID, Discussion: "self/d_oc_grp1", Agent: "antigravity",
					State: "queued",
				}
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFakeReactionClient()
			fh := newFakeHost()
			bot := BotConfig{
				ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
				Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
			}
			gw := newLightweightTestGateway(t, fc, fh, bot)

			execID := "x_heavy_" + string(rune('a'+i))
			msgID := "om_heavy_" + string(rune('a'+i))
			fh.nextExecID = execID
			gw.HandleMessage(context.Background(), bot, MessageEvent{
				MessageID: msgID, ChatID: "oc_grp1", ChatType: "group",
				SenderID: "ou_owner", Content: "@_user_1 帮我查下日志",
				Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
			})
			if len(fc.sent) != 0 {
				t.Fatalf("expected no initial card, got %+v", fc.sent)
			}

			tc.setup(fh, execID)
			gw.tickProgress(context.Background())
			if len(fc.sent) != 1 || fc.sent[0].target != msgID {
				t.Fatalf("expected promoted progress card replying to %s, got %+v", msgID, fc.sent)
			}
			if c, err := fh.GetCard("exec", execID); err != nil || c.Status != "active" || c.CardMsgID == "" {
				t.Fatalf("expected active card status after promotion, got %+v err=%v", c, err)
			}

			// 升卡后终态原地刷新进度卡，不走纯文本
			gw.OnExecFinished("self/d_oc_grp1", execID, "done", "查完了，没问题。")
			if len(fc.patched) != 1 || !strings.Contains(fc.patched[0].cardJSON, "查完了，没问题。") {
				t.Fatalf("expected promoted progress card patched in place, patched=%+v", fc.patched)
			}
			if len(fc.repliedTexts) != 0 {
				t.Fatalf("promoted execution must not send plain text reply, texts=%+v", fc.repliedTexts)
			}
		})
	}
}

func TestGatewayLightweightQuestionAndCardContentFallbacks(t *testing.T) {
	newEnv := func(t *testing.T) (*fakeReactionClient, *fakeHost, *Gateway, BotConfig) {
		fc := newFakeReactionClient()
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)
		return fc, fh, gw, bot
	}

	cardCases := []struct {
		name    string
		outcome string
		body    string
		actions []string
	}{
		{name: "long body over 400 runes", outcome: "done", body: strings.Repeat("字", 401)},
		{name: "markdown heading", outcome: "done", body: "## 排查结论\n一切正常"},
		{name: "fenced code block", outcome: "done", body: "命令如下：\n```sh\ngo test ./...\n```"},
		{name: "tilde fenced code block", outcome: "done", body: "命令如下：\n~~~sh\ngo test ./...\n~~~"},
		{name: "blockquote", outcome: "done", body: "> 注意：这里有引用"},
		{name: "markdown table", outcome: "done", body: "| 项 | 值 |\n| --- | --- |\n| A | 1 |"},
		{name: "short gfm table", outcome: "done", body: "| 项 | 值 |\n| - | - |\n| A | 1 |"},
		{name: "markdown bold", outcome: "done", body: "**原因**：缓存未失效。"},
		{name: "markdown bold with inner asterisk", outcome: "done", body: "注意 **a*b** 的优先级。"},
		{name: "markdown link", outcome: "done", body: "详情见 [设计文档](https://example.com/doc)。"},
		{name: "markdown file link", outcome: "done", body: "见 [gateway.go](file:///tmp/gateway.go)。"},
		{name: "three bullet items", outcome: "done", body: "三点原因：\n- 第一点\n- 第二点\n- 第三点"},
		{name: "three ordered items", outcome: "done", body: "步骤：\n1. 拉代码\n2. 跑测试\n3. 合入"},
		{name: "mixed three list items", outcome: "done", body: "要点：\n- 一\n+ 二\n1. 三"},
		{name: "posse-lark custom card", outcome: "done", body: "摘要\n\n```posse-lark\n{\"card\":{\"schema\":\"2.0\",\"body\":{\"elements\":[{\"tag\":\"markdown\",\"content\":\"ok\"}]}}}\n```"},
		{name: "result action buttons", outcome: "done", body: "已准备好，要回填吗？", actions: []string{"确认回填"}},
		{name: "failed outcome", outcome: "failed", body: "执行失败：连接超时"},
	}

	for i, tc := range cardCases {
		t.Run(tc.name, func(t *testing.T) {
			fc, fh, gw, bot := newEnv(t)
			execID := "x_cc_" + string(rune('a'+i))
			msgID := "om_cc_" + string(rune('a'+i))
			fh.nextExecID = execID
			gw.HandleMessage(context.Background(), bot, MessageEvent{
				MessageID: msgID, ChatID: "oc_grp1", ChatType: "group",
				SenderID: "ou_owner", Content: "@_user_1 看看这个",
				Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
			})
			gw.OnExecFinished("self/d_oc_grp1", execID, tc.outcome, tc.body, tc.actions...)
			if len(fc.repliedTexts) != 0 || len(fc.sentTexts) != 0 {
				t.Fatalf("expected card instead of plain text, replied=%+v sentTexts=%+v", fc.repliedTexts, fc.sentTexts)
			}
			if len(fc.sent) != 1 || !strings.Contains(fc.sent[0].cardJSON, `"schema":"2.0"`) {
				t.Fatalf("expected result card sent, got %+v", fc.sent)
			}
		})
	}

	t.Run("plain text edge cases stay plain text", func(t *testing.T) {
		plainCases := []struct {
			name string
			body string
		}{
			{name: "exact 400 runes", body: strings.Repeat("字", 400)},
			{name: "inline code and math exponent", body: "跑 `go test` 没问题，算一下 2**3 + 4**5 = 1032。"},
			{name: "two short bullet items", body: "两件事：\n- 先合 PR\n- 再发灰度"},
		}
		for _, tc := range plainCases {
			if !canSendPlainTextReply(tc.body, "", nil, nil) {
				t.Errorf("%s: expected canSendPlainTextReply=true", tc.name)
			}
		}
		if canSendPlainTextReply("已派发子任务", "", nil, []OriginTaskRef{{ID: "k_1", Status: "running"}}) {
			t.Fatal("DispatchedTasks must force card output")
		}
	})

	t.Run("OnQuestion clears lightweight, prevents tickProgress triage corruption, and survives restart", func(t *testing.T) {
		fc, fh, gw, bot := newEnv(t)
		fh.nextExecID = "x_q_1"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_q_1", ChatID: "oc_grp1", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 帮我发版",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		gw.OnQuestion("self/d_oc_grp1", "x_q_1", "q_1", "antigravity", "发哪个环境？", []string{"staging", "prod"}, false)

		// 1. 持久化状态必须已从 lightweight 切换为 active
		if c, err := fh.GetCard("exec", "x_q_1"); err != nil || c.Status != "active" {
			t.Fatalf("expected exec card status=active after OnQuestion, got %+v err=%v", c, err)
		}

		// 2. 随后 tickProgress 观测到流式草稿时，绝不能落入 silentTriage 分支补卡或写 active_triage
		fh.execSnaps["x_q_1"] = ExecSnap{
			ID: "x_q_1", Discussion: "self/d_oc_grp1", Agent: "antigravity",
			State: "running", Draft: "正在发布 staging 环境...",
		}
		gw.tickProgress(context.Background())
		if len(fc.sent) != 1 {
			t.Fatalf("tickProgress after OnQuestion must not send extra progress card, sent=%d", len(fc.sent))
		}
		if c, err := fh.GetCard("exec", "x_q_1"); err != nil || c.Status == "active_triage" {
			t.Fatalf("OnQuestion must not corrupt exec card into active_triage, got %+v err=%v", c, err)
		}

		// 3. 模拟常驻进程重启（清空内存 activeCards）：结束时依然必须发结果卡而非纯文本
		gw.mu.Lock()
		delete(gw.activeCards, "x_q_1")
		gw.mu.Unlock()
		gw.OnExecFinished("self/d_oc_grp1", "x_q_1", "done", "已发布完成。")
		if len(fc.repliedTexts) != 0 {
			t.Fatalf("round with interactive question must finish with card even after restart, texts=%+v", fc.repliedTexts)
		}
		if len(fc.sent) != 2 {
			t.Fatalf("expected question card + result card, got %d cards", len(fc.sent))
		}
	})
}

func TestGatewayLightweightResilienceAndConfigOverrides(t *testing.T) {
	t.Run("reaction error falls back to immediate progress card", func(t *testing.T) {
		fc := newFakeReactionClient()
		fc.reactionErr = errors.New("missing scope im:message.reactions:write_only")
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)

		fh.nextExecID = "x_fb_1"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_fb_1", ChatID: "oc_grp1", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 你好",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		if len(fc.sent) != 1 {
			t.Fatalf("expected immediate progress card fallback when AddReaction fails, sent=%+v", fc.sent)
		}
	})

	t.Run("ReplyText failure falls back to SendText then card", func(t *testing.T) {
		fc := newFakeReactionClient()
		fc.replyTextErr = errors.New("message recalled")
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)

		fh.nextExecID = "x_st_1"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_st_1", ChatID: "oc_grp1", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 在吗",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		gw.OnExecFinished("self/d_oc_grp1", "x_st_1", "done", "在的。")
		if len(fc.sentTexts) != 1 || fc.sentTexts[0].target != "oc_grp1" || fc.sentTexts[0].text != "在的。" {
			t.Fatalf("expected SendText fallback when ReplyText fails, sentTexts=%+v", fc.sentTexts)
		}
		if len(fc.sent) != 0 {
			t.Fatalf("expected no card when SendText fallback succeeded, sent=%+v", fc.sent)
		}

		// 若 SendText 也失败，必须兜底发结果卡避免丢消息
		fc.sendTextErr = errors.New("text send failed")
		fh.nextExecID = "x_st_2"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_st_2", ChatID: "oc_grp1", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 还在吗",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		gw.OnExecFinished("self/d_oc_grp1", "x_st_2", "done", "还在。")
		if len(fc.sent) != 1 || !strings.Contains(fc.sent[0].cardJSON, "还在。") {
			t.Fatalf("expected result card fallback when both ReplyText and SendText fail, sent=%+v", fc.sent)
		}
	})

	t.Run("restart recovery with persisted lightweight status", func(t *testing.T) {
		fc := newFakeReactionClient()
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)
		b, _ := fh.EnsureDiscussion(bot, "oc_grp1", "group", "", true)
		_ = fh.SaveCard(store.LarkCard{
			Kind: "exec", RefID: "x_restart_1", BotID: bot.ID, ChatID: "oc_grp1",
			ReplyTo: "om_restart_1", DiscussionKey: b.DiscussionKey, Status: "lightweight",
		})
		gw.OnExecFinished(b.DiscussionKey, "x_restart_1", "done", "重启后依然直发纯文本。")
		if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].target != "om_restart_1" || len(fc.sent) != 0 {
			t.Fatalf("expected persisted lightweight round to reply plain text after restart, texts=%+v sent=%+v", fc.repliedTexts, fc.sent)
		}
	})

	t.Run("replyStyle card override disables lightweight", func(t *testing.T) {
		fc := newFakeReactionClient()
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
			GroupDefaults: &GroupDefaultsConfig{ReplyStyle: ReplyStyleCard},
			Chats: []ChatOverride{
				{ChatID: "oc_auto", ReplyStyle: ReplyStyleAuto},
			},
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)

		// 未覆写群继承 groupDefaults=card -> 立即发进度卡且不贴表情
		fh.nextExecID = "x_card_grp"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_card_grp", ChatID: "oc_card", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 走卡片",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		if len(fc.reactions) != 0 || len(fc.sent) != 1 {
			t.Fatalf("expected card mode with 0 reactions and 1 progress card, reactions=%+v sent=%+v", fc.reactions, fc.sent)
		}

		// 显式覆写 auto 的群走轻量模式
		fh.nextExecID = "x_auto_grp"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_auto_grp", ChatID: "oc_auto", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 走轻量",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		if len(fc.reactions) != 1 || fc.reactions[0] != "om_auto_grp:Typing" || len(fc.sent) != 1 {
			t.Fatalf("expected chat override auto to use lightweight mode, reactions=%+v sent=%+v", fc.reactions, fc.sent)
		}

		// 非法 replyStyle 被校验拒绝（含 ValidateChatOverride 与 ValidateEffectiveBot）
		bad := bot
		bad.ReplyStyle = "invalid"
		if err := ValidateEffectiveBot(bad); err == nil {
			t.Fatal("expected ValidateEffectiveBot to reject invalid replyStyle")
		}
		if err := ValidateChatOverride(ChatOverride{ChatID: "oc_1", ReplyStyle: "cards"}); err == nil {
			t.Fatal("expected ValidateChatOverride to reject invalid replyStyle")
		}

		// Bot 级 replyStyle=card 关闭主人单聊与外部单聊的轻量模式
		cardBot := BotConfig{
			ID: "b_card", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", ReplyStyle: " CARD ",
		}
		norm := NormalizeBot(cardBot)
		if norm.ReplyStyle != ReplyStyleCard || norm.UseLightweightReply() {
			t.Fatalf("expected normalized card replyStyle, got %q", norm.ReplyStyle)
		}
		if eff, allowed, _ := norm.EffectiveForP2P("ou_owner", "ou_owner"); !allowed || eff.UseLightweightReply() {
			t.Fatalf("expected owner DM to honor bot replyStyle=card, allowed=%v lightweight=%v", allowed, eff.UseLightweightReply())
		}
	})

	t.Run("fast finish during AddReaction does not drop reply or leak zombie card", func(t *testing.T) {
		fc := newFakeReactionClient()
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)
		fh.nextExecID = "x_fast_1"

		// 在 AddReaction 阻塞期间，执行已经抢先完成并调用 OnExecFinished，随后 AddReaction 返回失败
		fc.reactionHook = func(_ context.Context, _, _ string) error {
			gw.OnExecFinished("self/d_oc_grp1", "x_fast_1", "done", "秒回测试。")
			return errors.New("reaction api timeout")
		}
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_fast_1", ChatID: "oc_grp1", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 秒回",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		if len(fc.repliedTexts) != 1 || fc.repliedTexts[0].text != "秒回测试。" {
			t.Fatalf("fast reply during AddReaction must not be dropped, texts=%+v", fc.repliedTexts)
		}
		if len(fc.sent) != 0 {
			t.Fatalf("failed AddReaction after fast finish must not emit zombie progress card, sent=%+v", fc.sent)
		}
	})

	t.Run("concurrent thread promotion fallback and interleaved reads stay race-free", func(t *testing.T) {
		fc := newFakeReactionClient()
		// 强制 ReplyCard 失败以触发 SendCard 降级（改写 inThread/topic/rootID）
		fc.replyHook = func(_ context.Context, _ string, _ bool, _ string) error {
			return errors.New("reply failed")
		}
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)
		fh.nextExecID = "x_race_1"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_race_1", ChatID: "oc_grp1", ChatType: "group",
			ThreadID: "omt_race", RootID: "om_root_race",
			SenderID: "ou_owner", Content: "@_user_1 并发测试",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		fh.execSnaps["x_race_1"] = ExecSnap{
			ID: "x_race_1", Discussion: "self/d_oc_grp1", Agent: "antigravity",
			State: "running", Tool: "bash", ToolInput: "ls -la",
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			gw.tickProgress(context.Background())
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				gw.markChatInterleaved("oc_grp1", "omt_race", "om_root_race", "")
			}
		}()
		wg.Wait()
		if len(fc.sent) != 1 {
			t.Fatalf("expected fallback SendCard promotion, sent=%d", len(fc.sent))
		}
	})

	t.Run("ExecMerged closes unpromoted lightweight silently", func(t *testing.T) {
		fc := newFakeReactionClient()
		fh := newFakeHost()
		bot := BotConfig{
			ID: "b1", Name: "Keke", Profile: "bot-a", Enabled: true,
			Agent: "antigravity", WorkspaceID: "w_works", TriggerPolicy: TriggerGroup,
		}
		gw := newLightweightTestGateway(t, fc, fh, bot)
		fh.nextExecID = "x_merged_1"
		gw.HandleMessage(context.Background(), bot, MessageEvent{
			MessageID: "om_merged_1", ChatID: "oc_grp1", ChatType: "group",
			SenderID: "ou_owner", Content: "@_user_1 第一句",
			Mentions: []MessageMention{{Key: "@_user_1", ID: "ou_bot", Name: "Keke"}},
		})
		fh.execSnaps["x_merged_1"] = ExecSnap{
			ID: "x_merged_1", Discussion: "self/d_oc_grp1", Agent: "antigravity",
			State: store.ExecMerged,
		}
		gw.tickProgress(context.Background())
		if len(fc.sent) != 0 || len(fc.patched) != 0 {
			t.Fatalf("merged unpromoted lightweight round must stay silent, sent=%d patched=%d", len(fc.sent), len(fc.patched))
		}
		if c, err := fh.GetCard("exec", "x_merged_1"); err != nil || c.Status != store.ExecMerged {
			t.Fatalf("expected merged card status, got %+v err=%v", c, err)
		}
	})
}

func TestCLIClientBotReactionAndTextPayload(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "invocations.jsonl")
	scriptPath := filepath.Join(dir, "fake-lark-cli")
	script := `#!/bin/sh
stdin_data=$(cat)
python3 - "$stdin_data" "$@" <<'PY'
import json, os, sys
log_path = os.environ["FAKE_LOG"]
stdin_data = sys.argv[1]
args = sys.argv[2:]
with open(log_path, "a", encoding="utf-8") as f:
    f.write(json.dumps({"args": args, "stdin": stdin_data}, ensure_ascii=False) + "\n")
print(json.dumps({"ok": True, "data": {"message_id": "om_out_1", "reaction_id": "r_1"}}))
PY
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", logPath)

	cli := &CLIClient{Bin: scriptPath}
	ctx := context.Background()
	if err := cli.AddReaction(ctx, "bot-a", "om_src_1", DefaultWorkingEmoji); err != nil {
		t.Fatalf("AddReaction failed: %v", err)
	}
	if id, err := cli.ReplyText(ctx, "bot-a", "om_src_1", true, "@alice 收到"); err != nil || id != "om_out_1" {
		t.Fatalf("ReplyText = (%q, %v), want (om_out_1, nil)", id, err)
	}
	if id, err := cli.SendText(ctx, "bot-a", "oc_chat_1", "@bob 好的"); err != nil || id != "om_out_1" {
		t.Fatalf("SendText = (%q, %v), want (om_out_1, nil)", id, err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 CLI invocations, got %d: %s", len(lines), string(raw))
	}
	type entry struct {
		Args  []string `json:"args"`
		Stdin string   `json:"stdin"`
	}
	var calls [3]entry
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &calls[i]); err != nil {
			t.Fatalf("parse line %d: %v", i, err)
		}
	}

	// 1. AddReaction
	if got := strings.Join(calls[0].Args, " "); !strings.Contains(got, "im reactions create --as bot") || !strings.Contains(got, `"message_id":"om_src_1"`) {
		t.Fatalf("unexpected AddReaction args: %s", got)
	}
	if !strings.Contains(calls[0].Stdin, `"emoji_type":"Typing"`) {
		t.Fatalf("unexpected AddReaction body: %s", calls[0].Stdin)
	}

	// 2. ReplyText 使用 --msg-type text --content -，安全包装 @ 开头正文
	if got := strings.Join(calls[1].Args, " "); !strings.Contains(got, "im +messages-reply --as bot --message-id om_src_1 --msg-type text --content -") || !strings.Contains(got, "--reply-in-thread") {
		t.Fatalf("unexpected ReplyText args: %s", got)
	}
	if calls[1].Stdin != `{"text":"@alice 收到"}` {
		t.Fatalf("unexpected ReplyText payload: %s", calls[1].Stdin)
	}

	// 3. SendText 使用 --msg-type text --content -
	if got := strings.Join(calls[2].Args, " "); !strings.Contains(got, "im +messages-send --as bot --chat-id oc_chat_1 --msg-type text --content -") {
		t.Fatalf("unexpected SendText args: %s", got)
	}
	if calls[2].Stdin != `{"text":"@bob 好的"}` {
		t.Fatalf("unexpected SendText payload: %s", calls[2].Stdin)
	}

	// 4. 空参数校验与 ok=false 信封报错
	if err := cli.AddReaction(ctx, "bot-a", "", DefaultWorkingEmoji); err == nil {
		t.Fatal("expected error for empty messageID in AddReaction")
	}
	if _, err := cli.ReplyText(ctx, "bot-a", "", false, "hi"); err == nil {
		t.Fatal("expected error for empty messageID in ReplyText")
	}
	if _, err := cli.SendText(ctx, "bot-a", "", "hi"); err == nil {
		t.Fatal("expected error for empty chatID in SendText")
	}
	failScript := filepath.Join(dir, "fake-lark-cli-fail")
	if err := os.WriteFile(failScript, []byte("#!/bin/sh\necho '{\"ok\":false,\"error\":{\"message\":\"no reaction scope\"}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	failCLI := &CLIClient{Bin: failScript}
	if err := failCLI.AddReaction(ctx, "bot-a", "om_src_1", DefaultWorkingEmoji); err == nil || !strings.Contains(err.Error(), "no reaction scope") {
		t.Fatalf("expected AddReaction to fail on ok=false envelope, got %v", err)
	}
}
