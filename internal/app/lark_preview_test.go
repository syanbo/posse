package app

import (
	"image/color"
	"os"
	"testing"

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
		a.openSettingsRoute(settingsRouteLark)
		a.roles.loaded = true
		triageAvatar := installPreviewRoleAvatar(t, a, color.NRGBA{R: 62, G: 142, B: 208, A: 255}, color.NRGBA{R: 240, G: 248, B: 255, A: 255})
		a.roles.list = []store.Role{
			{ID: "r_triage", Name: "Works 排查官", Description: "只读定位线上报障与日志，给出结论与回复话术。", Agent: "antigravity", Model: "gemini-4-neon", Effort: "medium", Permission: store.RolePermReadOnly, Color: 0, Avatar: triageAvatar},
			{ID: "r_review", Name: "代码审查官", Description: "专注 Posse 仓库开发与代码审查。", Agent: "codex", Model: "gpt-6.2-sol", Effort: "high", Permission: store.RolePermReadOnly, Color: 3},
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
					Enabled: true, RoleID: "r_triage", WorkspaceID: "w7", Agent: "antigravity",
					PermissionMode: lark.PermAsk, TriggerPolicy: lark.TriggerSelf,
					GroupContextCount: 20,
					Chats: []lark.ChatOverride{
						{ChatID: "oc_posse_dev_1234", Name: "Posse 开发助手", RoleID: "r_review", DiscussionKey: "fp/d_posse", WorkspaceID: "w1", NoMention: true},
						{ChatID: "oc_daily_5678", Name: "日报机器人", NoMention: true},
					},
				},
			},
			statuses: map[string]lark.BotStatus{
				"lbot_works": {ID: "lbot_works", Running: true, MsgReady: true, CardReady: true},
			},
			chatEditing:    true,
			chatEditIsNew:  true,
			chatBotID:      "lbot_works",
			chatListBotID:  "lbot_works",
			chatListLoaded: true,
			chatList: []lark.ChatInfo{
				{ChatID: "oc_posse_dev_1234", Name: "Posse 开发助手"},
				{ChatID: "oc_daily_5678", Name: "日报机器人"},
				{ChatID: "oc_reverse_9999", Name: "外挂逆向分析"},
			},
			chatDraft: lark.ChatOverride{
				ChatID: "oc_reverse_9999", Name: "外挂逆向分析", RoleID: "r_triage", DiscussionKey: "fp/d_posse", WorkspaceID: "w7", NoMention: true,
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
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, 980), "settings-lark-"+suffix+".png")

		// 真实设置窗口尺寸（880x650）下打开统一角色选择弹框（单选列表态 & 二级编辑态）
		a.openRolesSingleModal(roleModalHostSettings, "选择绑定角色", true, "未绑定角色（自定义）", "r_triage", nil)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "settings-lark-role-modal-"+suffix+".png")
		a.openRoleEditor(nil)
		a.roles.form.name = "值班排查"
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "settings-lark-role-edit-"+suffix+".png")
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
