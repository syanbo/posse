package app

import (
	"image/color"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

func TestPreviewLarkSettings(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		a.openRolesWindowToLark("lbot_works")
		a.roles.loaded = true
		triageAvatar := installPreviewRoleAvatar(t, a, color.NRGBA{R: 62, G: 142, B: 208, A: 255}, color.NRGBA{R: 240, G: 248, B: 255, A: 255})
		a.roles.list = []store.Bot{
			{ID: "r_triage", Name: "Works 排查官", Description: "只读定位线上报障与日志，给出结论与回复话术。", Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium", Permission: store.BotPermReadOnly, Color: 0, Avatar: triageAvatar},
			{ID: "r_review", Name: "代码审查官", Description: "专注 Posse 仓库开发与代码审查。", Agent: "codex", Model: "gpt-6.2-sol", Effort: "high", Permission: store.BotPermReadOnly, Color: 3},
		}
		a.disc.list = []discSummary{
			{Key: "fp/d_posse", Title: "Posse 架构迭代", Status: "active", Lark: true},
		}
		a.lark = larkUIState{
			loaded: true,
			owner:  "ou_bd37ce5c61504b94bbb6499cd7b1b6bf",
			profiles: []lark.ProfileInfo{
				{Name: "cli_a945f8f32b38dcd4", AppID: "cli_a945f8f32b38dcd4", Brand: "feishu", Active: true, User: "Owner"},
			},
			bots: []lark.BotConfig{
				{
					ID: "lbot_works", Name: "Works 排查助手", Profile: "cli_a945f8f32b38dcd4",
					Enabled: true, TargetBotID: "r_triage", WorkspaceID: "w7", Agent: "antigravity",
					PermissionMode: lark.PermAsk, TriggerPolicy: lark.TriggerSelf,
					GroupContextCount: 20,
					Chats: []lark.ChatOverride{
						{ChatID: "oc_posse_dev_1234", Name: "Posse 开发助手", TargetBotID: "r_review", DiscussionKey: "fp/d_posse", WorkspaceID: "w1", NoMention: true},
						{ChatID: "oc_daily_5678", Name: "日报机器人", NoMention: true},
					},
				},
			},
			statuses: map[string]lark.BotStatus{
				"lbot_works": {ID: "lbot_works", Running: true, MsgReady: true, CardReady: true},
			},
			chatEditing:       true,
			chatEditOriginTab: 1,
			chatEditIsNew:     true,
			chatBotID:         "lbot_works",
			chatListBotID:     "lbot_works",
			chatListLoaded:    true,
			chatList: []lark.ChatInfo{
				{ChatID: "oc_posse_dev_1234", Name: "Posse 开发助手"},
				{ChatID: "oc_daily_5678", Name: "日报机器人"},
				{ChatID: "oc_reverse_9999", Name: "外挂逆向分析"},
			},
			chatDraft: lark.ChatOverride{
				ChatID:             "oc_reverse_9999",
				Name:               "外挂逆向分析",
				TargetBotID:        "r_triage",
				DiscussionKey:      "fp/d_posse",
				WorkspaceID:        "w7",
				TriggerPolicy:      lark.TriggerGroup,
				NoMention:          true,
				NoMentionPolicy:    lark.NoMentionAllowlist,
				NoMentionAllowlist: []string{"cli_bitable_001"},
			},
			chatSendersBotID:  "lbot_works",
			chatSendersChatID: "oc_reverse_9999",
			chatSendersLoaded: true,
			chatSenders: []lark.ChatSender{
				{ID: "cli_bitable_001", Name: "多维表格助手", SenderType: "app"},
				{ID: "ou_alice_001", Name: "钟颖", SenderType: "user"},
				{ID: "ou_bob_002", Name: "张三", SenderType: "user"},
			},
		}
		a.modelCatalogs = map[string]agent.ModelList{
			"antigravity": {
				Agent:  "antigravity",
				Source: "cli",
				Models: []agent.ModelOption{
					{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
					{ID: "claude-opus-5-5", Label: "Claude Opus 5.5", Efforts: []string{"low", "medium", "high"}},
				},
				Efforts: []string{"low", "medium", "high", "xhigh", "max"},
			},
		}
		a.lark.selectedBotID = "lbot_works"
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 1080), "settings-lark-"+suffix+".png")
	}
}

func TestLarkChatEditorGroupContext(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("lbot_works")
	a.roles.loaded = true
	a.lark = larkUIState{
		loaded:        true,
		selectedBotID: "lbot_works",
		bots: []lark.BotConfig{{
			ID:                "lbot_works",
			Name:              "Works 排查助手",
			Profile:           "cli_a945f8f32b38dcd4",
			Enabled:           true,
			WorkspaceID:       "w1",
			TriggerPolicy:     lark.TriggerSelf,
			GroupContextCount: 30,
		}},
		chatEditing:       true,
		chatEditOriginTab: 1,
		chatBotID:         "lbot_works",
		chatDraft: lark.ChatOverride{
			ChatID:    "oc_triage_1",
			Name:      "报障排查",
			NoMention: true,
		},
	}

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 1080)
	if tt.HasText("继承默认") {
		t.Fatal("group persona editor should not render opaque inherit-default labels")
	}
	if !tt.HasText("群聊近期上下文") || !tt.HasText("全群免 @ 默认自动跳过拉取群聊近期上下文") {
		t.Fatal("expected group context control and no-mention skip hint in group persona editor")
	}

	if err := tt.Click("近 10 条"); err != nil {
		t.Fatalf("click 10 msgs: %v", err)
	}
	tt.Frame()
	if a.lark.chatDraft.GroupContextCount == nil || *a.lark.chatDraft.GroupContextCount != 10 {
		t.Fatalf("after clicking 10 msgs, GroupContextCount = %v, want 10", a.lark.chatDraft.GroupContextCount)
	}
	if tt.HasText("全群免 @ 默认自动跳过拉取群聊近期上下文") {
		t.Fatal("no-mention skip hint should hide once count is explicitly overridden")
	}

	// 点「近 10 条」左侧相邻的「关闭」段，验证群聊近期上下文显式覆写为 0
	if rect10, ok := tt.Find("近 10 条"); !ok {
		t.Fatal("cannot find 10 msgs segment")
	} else {
		tt.ClickAt(ui.Point{X: rect10.X - 24, Y: rect10.Y + rect10.H/2})
	}
	tt.Frame()
	if a.lark.chatDraft.GroupContextCount == nil || *a.lark.chatDraft.GroupContextCount != 0 {
		t.Fatalf("after clicking group-context off, GroupContextCount = %v, want 0", a.lark.chatDraft.GroupContextCount)
	}

	if err := tt.Click("近 30 条"); err != nil {
		t.Fatalf("click 30 msgs: %v", err)
	}
	tt.Frame()
	if a.lark.chatDraft.GroupContextCount == nil || *a.lark.chatDraft.GroupContextCount != 30 {
		t.Fatalf("after clicking 30 msgs, GroupContextCount = %v, want 30", a.lark.chatDraft.GroupContextCount)
	}

	// 切换免 @ 为「关闭」，验证三态免 @ 可正常关闭
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("click no-mention off: %v", err)
	}
	tt.Frame()
	if a.lark.chatDraft.EffectiveNoMentionPolicy() != lark.NoMentionOff {
		t.Fatalf("after clicking no-mention off, policy = %q, want off", a.lark.chatDraft.EffectiveNoMentionPolicy())
	}

	// 切换免 @ 为「仅指定白名单」并一键勾选外部机器人与群成员
	a.lark.chatSendersBotID = "lbot_works"
	a.lark.chatSendersChatID = "oc_triage_1"
	a.lark.chatSendersLoaded = true
	a.lark.chatSenders = []lark.ChatSender{
		{ID: "cli_bitable", Name: "多维表格助手", SenderType: "app"},
		{ID: "ou_alice", Name: "钟颖", SenderType: "user"},
	}
	if err := tt.Click("仅指定白名单"); err != nil {
		t.Fatalf("click no-mention allowlist: %v", err)
	}
	tt.Frame()
	if a.lark.chatDraft.NoMentionPolicy != lark.NoMentionAllowlist {
		t.Fatalf("NoMentionPolicy = %q, want allowlist", a.lark.chatDraft.NoMentionPolicy)
	}
	if !tt.HasText("多维表格助手 · 机器人") || !tt.HasText("当前触发权限为「仅自己」") {
		t.Fatal("expected bot sender chip and self-trigger warning when no-mention allowlist is selected under TriggerSelf")
	}
	if err := tt.Click("多维表格助手 · 机器人"); err != nil {
		t.Fatalf("click bot sender chip: %v", err)
	}
	tt.Frame()
	if len(a.lark.chatDraft.NoMentionAllowlist) != 1 || a.lark.chatDraft.NoMentionAllowlist[0] != "cli_bitable" {
		t.Fatalf("NoMentionAllowlist = %v, want [cli_bitable]", a.lark.chatDraft.NoMentionAllowlist)
	}
	if err := tt.Click("全群可用"); err != nil {
		t.Fatalf("click group trigger: %v", err)
	}
	tt.Frame()
	if tt.HasText("当前触发权限为「仅自己」") {
		t.Fatal("self-trigger warning should hide once trigger policy is TriggerGroup")
	}
}

func TestLarkChatEditorDialogSwitchConnectionAndCancelGuard(t *testing.T) {
	a := previewApp(t)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "role_1", Name: "Reviewer", Agent: "claude", DefaultWorkspaceID: "w1"}}
	a.openRolesWindowToRole("role_1")
	a.lark.loaded = true
	a.lark.bots = []lark.BotConfig{
		{
			ID:           "lbot_user",
			Name:         "个人号",
			Profile:      "p_user",
			Enabled:      true,
			IdentityMode: lark.IdentityUser,
		},
		{
			ID:                "lbot_app",
			Name:              "应用号",
			Profile:           "p_app",
			Enabled:           true,
			WorkspaceID:       "w1",
			TargetBotID:       "role_1",
			TriggerPolicy:     lark.TriggerGroup,
			GroupContextCount: 20,
		},
	}
	a.openLarkChatEditor("lbot_user", lark.ChatOverride{TargetBotID: "role_1"}, true)
	a.lark.chatList = []lark.ChatInfo{{ChatID: "oc_dm_peer", ChatType: "p2p", Name: "同事小王"}}
	a.lark.chatListLoaded = true
	a.lark.chatDraft.ChatID = "oc_dm_peer"
	a.lark.chatDraft.ChatType = "p2p"
	a.lark.chatDraft.Name = "同事小王"
	a.lark.chatSearch = "小王"

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 1080)
	// P1-3：在弹窗内切换目标飞书连接，必须清空上一个连接的私聊 ID/类型/列表并展开新连接默认值
	if err := tt.Click("应用号"); err != nil {
		t.Fatalf("click switch connection: %v", err)
	}
	tt.Frame()
	if a.lark.chatBotID != "lbot_app" {
		t.Fatalf("chatBotID = %q, want lbot_app", a.lark.chatBotID)
	}
	if a.lark.chatDraft.ChatID != "" || a.lark.chatDraft.ChatType != "" || a.lark.chatDraft.Name != "" {
		t.Fatalf("switching connection must clear previous chat selection: %+v", a.lark.chatDraft)
	}
	if len(a.lark.chatList) != 0 || a.lark.chatSearch != "" {
		t.Fatalf("switching connection must reset chatList and chatSearch")
	}
	if a.lark.chatDraft.GroupContextCount == nil || *a.lark.chatDraft.GroupContextCount != 20 {
		t.Fatalf("switching to lbot_app should apply its GroupContextCount=20, got %v", a.lark.chatDraft.GroupContextCount)
	}
	if a.lark.chatDraft.TriggerPolicy != lark.TriggerGroup {
		t.Fatalf("switching to lbot_app should apply its TriggerPolicy=group, got %q", a.lark.chatDraft.TriggerPolicy)
	}

	// P2-2：切到「全部可触发者（NoMentionAll）」时在用户未手动设置上下文前自动归零并显示提示
	if err := tt.Click("全部可触发者"); err != nil {
		t.Fatalf("click NoMentionAll: %v", err)
	}
	tt.Frame()
	if a.lark.chatDraft.GroupContextCount == nil || *a.lark.chatDraft.GroupContextCount != 0 {
		t.Fatalf("NoMentionAll should auto-zero GroupContextCount, got %v", a.lark.chatDraft.GroupContextCount)
	}
	if !tt.HasText("全群免 @ 默认自动跳过拉取群聊近期上下文") {
		t.Fatal("expected auto-skip group context hint in real openLarkChatEditor path")
	}

	// P2-1：保存进行中点击「取消」不得关闭弹窗
	a.lark.saving = true
	a.markDirty()
	tt.Frame()
	_ = tt.Click("取消")
	tt.Frame()
	if !a.lark.chatEditing {
		t.Fatal("cancel button must not close dialog while saving")
	}
}

func TestLarkChatEditorNarrowWindowNoOverflow(t *testing.T) {
	for _, tc := range []struct {
		locale string
		labels []string
		items  []string
	}{
		{"zh-Hans", []string{"免 @ 直接触发", "触发权限", "群聊近期上下文"}, []string{"仅指定白名单", "全群可用", "近 30 条"}},
		{"en", []string{"Direct Mode (No @ Required)", "Who Can Trigger", "Group Recent Context"}, []string{"Allowlist Only", "Anyone in Group", "30 msgs"}},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			a := previewApp(t)
			a.openRolesWindowToLark("lbot_works")
			a.roles.loaded = true
			a.lark = larkUIState{
				loaded:        true,
				selectedBotID: "lbot_works",
				bots: []lark.BotConfig{{
					ID:                "lbot_works",
					Name:              "Works",
					Profile:           "cli_a945f8f32b38dcd4",
					Enabled:           true,
					WorkspaceID:       "w1",
					TriggerPolicy:     lark.TriggerSelf,
					GroupContextCount: 30,
				}},
				chatEditing:       true,
				chatEditOriginTab: 1,
				chatBotID:         "lbot_works",
				chatDraft: lark.ChatOverride{
					ChatID:    "oc_triage_1",
					Name:      "Triage",
					NoMention: true,
				},
			}
			tt := newRolesPreviewTesterSize(a, true, rolesWindowMinWidth, 1080)
			tt.SetLocale(tc.locale)
			tt.Frame()
			if os.Getenv("POSSE_PREVIEW_DIR") != "" {
				savePNG(t, tt, "lark-narrow-"+tc.locale+".png")
			}
			for _, lbl := range tc.labels {
				r, ok := tt.Find(lbl)
				if !ok {
					t.Fatalf("missing label %q", lbl)
				}
				if r.H > 44 {
					t.Errorf("label %q squished vertically: rect=%+v", lbl, r)
				}
			}
			for _, label := range tc.items {
				r, ok := tt.Find(label)
				if !ok {
					t.Fatalf("missing segment %q", label)
				}
				// 卡片有外层 16px + 内层 12px 留白，最右一段不应越过窗口右缘
				if r.X+r.W > float32(rolesWindowMinWidth)-16 {
					t.Errorf("segment %q overflows narrow roles window (%d): rect=%+v", label, rolesWindowMinWidth, r)
				}
			}
		})
	}
}

func TestPreviewLarkSessionBadge(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		a.workspaces[0].Terminals = []terminalInfo{
			{ID: "t1", Agent: "antigravity", Title: "Posse 迭代工作任务处理", Running: true, Lark: true, AgentState: &agentState{Status: "idle", Title: "Posse 迭代工作任务处理"}},
			{ID: "t2", Agent: "claude", Title: "B站视频文字版", Running: true, AgentState: &agentState{Status: "idle", Title: "B站视频文字版"}},
			{ID: "t3", Agent: "antigravity", Title: "Phone Desktop Ferry Plan Review", Running: true, Pinned: true, Lark: true, AgentState: &agentState{Status: "working", Title: "Phone Desktop Ferry Plan Review"}},
			{ID: "t4", Agent: "codex", Title: "Works 线上报障排查", Running: true, Lark: true, AgentState: &agentState{Status: "idle", Title: "Works 线上报障排查"}},
			{ID: "t5", Agent: "antigravity", Title: "Sync Main And Review Changes", Running: true, AgentState: &agentState{Status: "idle", Title: "Sync Main And Review Changes"}},
		}
		a.indexWorkspaces()
		a.selected = "w1"
		a.activeTerm["w1"] = "t1"
		savePNG(t, newPreviewTesterSize(a, dark, 1000, 620), "lark-badge-"+suffix+".png")
	}
}
