package app

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/lark"
	"posse/internal/store"
)

func TestPreviewLarkSetupWizard(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		a.openRolesWindowToLark("")
		a.roles.loaded = true
		a.roles.list = []store.Bot{
			{ID: "r_claude_ro", Name: "Claude 只读答疑", Agent: "claude", Permission: store.BotPermReadOnly},
			{ID: "r_codex_ro", Name: "Codex 编码助手", Agent: "codex", Permission: store.BotPermReadOnly},
		}
		a.lark.loaded = true
		a.lark.bots = []lark.BotConfig{
			{ID: "lbot_keke", Name: "Keke", Profile: "keke-bot", OwnerOpenID: "ou_keke_ns_01", Enabled: true},
		}
		a.lark.statuses = map[string]lark.BotStatus{
			"lbot_keke": {ID: "lbot_keke", Running: true, MsgReady: true, CardReady: true},
		}

		// Step 1: 环境检测 + 团队共享应用导入（含片段面板）
		a.lark.setup = larkSetupState{
			open:         true,
			gen:          1,
			step:         1,
			doctorLoaded: true,
			doctor: lark.SetupDoctorResult{
				NodeReady:      true,
				NodeVersion:    "v22.22.0",
				LarkCLIReady:   true,
				LarkCLIVersion: "lark-cli version 1.0.102",
				Profiles: []lark.SetupProfileReport{
					{ProfileInfo: lark.ProfileInfo{Name: "keke-bot", AppID: "cli_keke_01"}},
				},
			},
			snippetOpen:       true,
			snippetText:       `{"kind":"posse-lark-profile-v1","profileName":"team-ash","appId":"cli_team_001"}`,
			profileName:       "team-ash",
			appID:             "cli_team_001",
			strictProfileUser: true,
		}
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-setup-step1-"+suffix+".png")

		// Step 2: 精准 --scope 授权等待 + 备选二维码
		qrImg, err := qrImage("https://open.feishu.cn/auth?code=PREVIEW")
		if err != nil {
			t.Fatal(err)
		}
		a.lark.setup.importDone = true
		a.lark.setup.step = 2
		a.lark.setup.authState = larkSetupAuthWaiting
		a.lark.setup.authURL = "https://open.feishu.cn/auth?code=PREVIEW"
		a.lark.setup.authUserCode = "DEMO-9K2P"
		a.lark.setup.showQR = true
		a.lark.setup.authQR = ui.NewBitmap(qrImg)
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-setup-step2-"+suffix+".png")

		// Step 3: 真实会话选择 + Codex 外部只读拦截 + 安全修正按钮
		a.lark.setup.authState = larkSetupAuthDone
		a.lark.setup.authOwnerID = "ou_ash_ns_02"
		a.lark.setup.draftBotID = "lbot_ash"
		a.lark.setup.step = 3
		a.lark.setup.roleMode = 0
		a.lark.setup.newRoleName = "Codex 个人分身"
		a.lark.setup.newRoleAgent = "codex"
		a.lark.setup.newRolePerm = store.BotPermReadOnly
		a.lark.setup.outboundMode = lark.OutboundDraft
		a.lark.chatListLoaded = true
		a.lark.chatList = []lark.ChatInfo{
			{ChatID: "oc_fe_01", Name: "研发部前端联调群", ChatType: "group"},
			{ChatID: "oc_p2p_02", Name: "许鹏", ChatType: "p2p"},
		}
		a.lark.setup.selectedChatID = "oc_fe_01"
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-setup-step3-"+suffix+".png")

		// Phase 2A: 个人连接授权失效横幅 + 内联更新 App Secret
		a.closeLarkSetupWizard()
		a.lark.profiles = []lark.ProfileInfo{
			{Name: "team-ash", AppID: "cli_team_001"},
			{Name: "keke-bot", AppID: "cli_keke_01"},
		}
		a.lark.bots = []lark.BotConfig{
			{ID: "lbot_ash", Name: "ASH", Profile: "team-ash", IdentityMode: lark.IdentityUser, OwnerOpenID: "ou_ash_ns_02", Enabled: true},
			{ID: "lbot_keke", Name: "Keke", Profile: "keke-bot", OwnerOpenID: "ou_keke_ns_01", Enabled: true},
		}
		a.lark.statuses = map[string]lark.BotStatus{
			"lbot_ash":  {ID: "lbot_ash", Running: true, NeedsReauth: true, LastError: "need_user_authorization"},
			"lbot_keke": {ID: "lbot_keke", Running: true, MsgReady: true, CardReady: true, TestCardVerified: true},
		}
		a.lark.selectedBotID = "lbot_ash"
		a.lark.setup.rotateBotID = "lbot_ash"
		a.lark.setup.rotateProfile = "team-ash"
		a.lark.setup.rotateAppID = "cli_team_001"
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-phase2-reauth-"+suffix+".png")

		// Phase 2B: Bot 连接与回调验收卡
		a.lark.setup.rotateBotID = ""
		a.lark.selectedBotID = "lbot_keke"
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-phase2-bot-verify-"+suffix+".png")

		// Phase 3: 个人分身详情页口吻卡 + 隐私确认采样学习弹窗
		a.lark.selectedBotID = "lbot_ash"
		a.lark.styleLoadedAt = time.Now()
		a.lark.styleStatus = lark.StyleStatus{
			StylePath:       "~/.config/stop-slop-zh/chat-style.md",
			StyleExists:     true,
			RuleCount:       11,
			StopSlopReady:   true,
			StopSlopVersion: "stop-slop 1.28.2",
			SkillReady:      true,
		}
		a.lark.styleUI = larkStyleUIState{
			learnOpen:    true,
			learnGen:     1,
			learnBotID:   "lbot_ash",
			learnBotName: "ASH",
			learnRoleID:  "r_claude_ro",
			learnResult: lark.StyleSampleResult{
				BotID:              "lbot_ash",
				Profile:            "team-ash",
				StylePath:          "~/.config/stop-slop-zh/chat-style.md",
				ScannedChats:       2,
				ExcludedProxyCount: 4,
				Samples: []lark.StyleSamplePair{
					{ID: "s1", Scene: "group", PeerText: "测试环境 [URL] 能切了吗？", MyReply: "先别切 只测了预发布"},
					{ID: "s2", Scene: "p2p", PeerText: "周会改到周五下午行吗", MyReply: "行"},
				},
			},
			learnSelected: map[string]bool{"s1": true, "s2": true},
		}
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-phase3-style-learn-"+suffix+".png")

		// Bot Guided Setup Step 1, Step 2 & Step 3 预览
		a.closeLarkStyleLearn()
		a.lark.setup = larkSetupState{
			open:         true,
			botMode:      true,
			gen:          2,
			step:         1,
			doctorLoaded: true,
			doctor: lark.SetupDoctorResult{
				NodeReady:      true,
				NodeVersion:    "v22.22.0",
				LarkCLIReady:   true,
				LarkCLIVersion: "lark-cli version 1.0.102",
				Profiles: []lark.SetupProfileReport{
					{ProfileInfo: lark.ProfileInfo{Name: "keke-bot", AppID: "cli_keke_01"}},
				},
			},
			importDone:       true,
			importReused:     true,
			profileName:      "keke-bot",
			appID:            "cli_keke_01",
			botName:          "Keke 研发助手",
			botRoleID:        "r_claude_ro",
			botTriggerPolicy: lark.TriggerSelf,
		}
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-bot-setup-step1-"+suffix+".png")

		a.lark.setup.step = 2
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-bot-setup-step2-"+suffix+".png")

		a.lark.setup.step = 3
		a.lark.setup.botSavedID = "lbot_keke"
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 960), "lark-bot-setup-step3-"+suffix+".png")
	}
}

func TestLarkSetupWizardGatingSnippetAndCodexSafetyGuard(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("")
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_codex_ro", Name: "Codex RO", Agent: "codex", Permission: store.BotPermReadOnly},
		{ID: "r_claude_ro", Name: "Claude RO", Agent: "claude", Permission: store.BotPermReadOnly},
	}
	a.lark.loaded = true

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 960)
	if err := tt.Click("添加个人"); err != nil {
		t.Fatalf("click add personal feishu: %v", err)
	}
	tt.Frame()
	if !a.lark.setup.open || a.lark.setup.step != 1 {
		t.Fatalf("expected setup wizard open at step 1, got open=%v step=%d", a.lark.setup.open, a.lark.setup.step)
	}

	// 未完成第 1 步时点击第 2 / 第 3 步禁止跳步
	if err := tt.Click("2. 精确授权"); err == nil {
		tt.Frame()
	}
	if a.lark.setup.step != 1 {
		t.Fatalf("step skipping must be blocked, got step=%d", a.lark.setup.step)
	}

	// 团队配置片段：含 secret 被拒绝，合法片段填入表单
	a.lark.setup.snippetText = `{"profileName":"ash","appId":"cli_1","appSecret":"bad"}`
	a.applyLarkSetupSnippet()
	if a.lark.setup.snippetErr == "" {
		t.Fatal("expected error when snippet includes appSecret")
	}
	a.lark.setup.snippetText = `{"kind":"posse-lark-profile-v1","profileName":"team-ash","appId":"cli_team_001"}`
	a.applyLarkSetupSnippet()
	if a.lark.setup.snippetErr != "" || a.lark.setup.profileName != "team-ash" || a.lark.setup.appID != "cli_team_001" {
		t.Fatalf("unexpected snippet apply state: err=%q prof=%q app=%q", a.lark.setup.snippetErr, a.lark.setup.profileName, a.lark.setup.appID)
	}

	// 进入第 2 步验证 ScopeCheckErr Fail-Closed（不得标绿、不得解锁第 3 步）
	a.lark.setup.doctor = lark.SetupDoctorResult{
		NodeReady:    true,
		LarkCLIReady: true,
		StyleStatus:  lark.StyleStatus{StopSlopReady: false},
	}
	a.lark.setup.doctorLoaded = true
	a.lark.setup.importDone = true
	a.lark.setup.step = 2
	a.lark.setup.authState = larkSetupAuthDone
	a.lark.setup.scopeCheckErr = "auth check failed"
	a.lark.setup.draftBotID = "lbot_draft_1"
	a.markRolesDirty()
	tt.Frame()
	if a.setupStep2Done() || a.setupMaxUnlockedStep() >= 3 {
		t.Fatalf("ScopeCheckErr must fail closed and block step 3 (done=%v max=%d)", a.setupStep2Done(), a.setupMaxUnlockedStep())
	}

	// 清除 ScopeCheckErr 进入第 3 步验证 Codex 安全守卫（拦截 readonly、skip、host 沙箱与 auto，且不提供 skip 提权快捷按钮）
	a.lark.setup.scopeCheckErr = ""
	a.lark.setup.step = 3
	a.lark.setup.roleMode = 0
	a.lark.setup.newRoleAgent = "codex"
	a.lark.setup.newRolePerm = store.BotPermReadOnly
	a.lark.setup.outboundMode = lark.OutboundDraft
	a.lark.chatListLoaded = true
	a.lark.chatList = []lark.ChatInfo{{ChatID: "oc_1", Name: "联调群", ChatType: "group"}}
	a.markRolesDirty()
	tt.Frame()

	guard := a.setupRoleGuard()
	if !guard.codexROBlocked || !guard.blocked {
		t.Fatalf("expected Codex readonly blocked in step 3, got %+v", guard)
	}
	if tt.HasText("skip + workspace") {
		t.Fatal("must not offer skip + workspace privilege escalation fix button")
	}

	// 复用已有 Codex skip 或 host 沙箱角色也必须被拦截（P0-2）
	a.roles.list = append(a.roles.list, store.Bot{ID: "r_codex_skip", Name: "Codex Skip", Agent: "codex", Permission: store.BotPermSkip})
	a.lark.setup.roleMode = 1
	a.lark.setup.existingRoleID = "r_codex_skip"
	a.markRolesDirty()
	tt.Frame()
	if g := a.setupRoleGuard(); !g.codexUnsafeBlocked || !g.blocked {
		t.Fatalf("expected existing Codex skip role blocked, got %+v", g)
	}

	// 点击「改用 Codex 审批 + 草稿」切换到安全组合（ask + workspace + draft）
	if err := tt.Click("改用 Codex 审批 + 草稿"); err != nil {
		t.Fatalf("click codex safe fix: %v", err)
	}
	tt.Frame()
	guard = a.setupRoleGuard()
	if guard.blocked || a.lark.setup.newRolePerm != store.BotPermAsk || a.lark.setup.outboundMode != lark.OutboundDraft {
		t.Fatalf("expected unblocked ask+draft after safe fix, got guard=%+v perm=%q out=%q", guard, a.lark.setup.newRolePerm, a.lark.setup.outboundMode)
	}

	// 切换出站为全自动直发：Codex 再次拦截 + 展示 stop-slop fail-closed 提示
	a.lark.setup.outboundMode = lark.OutboundAuto
	a.markRolesDirty()
	tt.Frame()
	guard = a.setupRoleGuard()
	if !guard.codexAutoBlocked || !guard.autoNoStopSlop || !guard.blocked {
		t.Fatalf("expected codex auto blocked and missing stop-slop warning, got %+v", guard)
	}

	// 关闭角色管理窗必须连带关闭向导并清空明文密钥（P1-2）
	a.lark.setup.appSecret = "temporary-secret"
	a.lark.setup.rotateSecret = "temporary-rotate"
	a.resetRolesWindowClosedState()
	if a.lark.setup.open || a.lark.setup.appSecret != "" || a.lark.setup.rotateSecret != "" {
		t.Fatalf("expected window close to close wizard and wipe secrets, got open=%v sec=%q rot=%q", a.lark.setup.open, a.lark.setup.appSecret, a.lark.setup.rotateSecret)
	}
}

func TestLarkPhase2ReauthRotateAndBotVerifyDetailUI(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("lbot_ash")
	a.roles.loaded = true
	a.lark.loaded = true
	a.lark.profiles = []lark.ProfileInfo{
		{Name: "ash", AppID: "cli_ash_1", Brand: "lark"},
		{Name: "keke", AppID: "cli_keke_1", Brand: "feishu"},
	}
	a.lark.bots = []lark.BotConfig{
		{ID: "lbot_ash", Name: "ASH", Profile: "ash", IdentityMode: lark.IdentityUser, OwnerOpenID: "ou_ash_1", Enabled: true},
		{ID: "lbot_keke", Name: "Keke", Profile: "keke", OwnerOpenID: "ou_keke_1", Enabled: true},
	}
	a.lark.statuses = map[string]lark.BotStatus{
		"lbot_ash":  {ID: "lbot_ash", Running: true, NeedsReauth: true, LastError: "need_user_authorization"},
		"lbot_keke": {ID: "lbot_keke", Running: true, MsgReady: true, CardReady: true, TestCardVerified: true},
	}

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 960)
	if !tt.HasText("需要重新授权") || !tt.HasText("一键重新授权") || !tt.HasText("更新 App Secret") {
		t.Fatalf("expected Phase 2 reauth banner and actions on user detail page: %v", tt.Texts())
	}
	// 验证内联轮换保留国际版 brand=lark（P2-2）
	a.openLarkRotateSecret(a.lark.bots[0])
	if a.lark.setup.rotateBrand != "lark" {
		t.Fatalf("expected rotateBrand=lark preserved, got %q", a.lark.setup.rotateBrand)
	}
	a.lark.setup.rotateSecret = "sec-temp"
	a.lark.setup.testCardErr = "stale-error"
	tt.Frame()
	// 切换左栏连接时清理 rotateSecret 与 testCardErr（P2-4）
	if err := tt.Click("Keke"); err != nil {
		r, ok := tt.Find("Keke")
		t.Fatalf("switch to Keke (rect=%+v ok=%v): %v", r, ok, err)
	}
	tt.Frame()
	if a.lark.setup.rotateSecret != "" || a.lark.setup.rotateBotID != "" || a.lark.setup.testCardErr != "" {
		t.Fatalf("expected sidebar switch to clear rotateSecret/testCardErr, got sec=%q id=%q err=%q", a.lark.setup.rotateSecret, a.lark.setup.rotateBotID, a.lark.setup.testCardErr)
	}
	if !tt.HasText("连接与回调验收") || !tt.HasText("已回传验证") {
		t.Fatalf("expected Bot detail verification card: %v", tt.Texts())
	}

	// 切回 ASH 点击「一键重新授权」进入 reauthOnly 模式并展示「完成」按钮（P1-1）
	if err := tt.Click("ASH"); err != nil {
		t.Fatalf("switch back to ASH: %v", err)
	}
	tt.Frame()
	if err := tt.Click("一键重新授权"); err != nil {
		t.Fatalf("click reauth now: %v", err)
	}
	tt.Frame()
	if !a.lark.setup.open || !a.lark.setup.reauthOnly || a.lark.setup.step != 2 || a.lark.setup.profileName != "ash" {
		t.Fatalf("expected reauthOnly wizard at step 2 for ash, got open=%v reauthOnly=%v step=%d prof=%q", a.lark.setup.open, a.lark.setup.reauthOnly, a.lark.setup.step, a.lark.setup.profileName)
	}
	a.lark.setup.authState = larkSetupAuthDone
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText("完成") || tt.HasText("上一步") {
		t.Fatalf("expected reauthOnly Done button without Prev, texts=%v", tt.Texts())
	}
	if err := tt.Click("完成"); err != nil {
		t.Fatalf("click Done in reauthOnly: %v", err)
	}
	tt.Frame()
	if a.lark.setup.open {
		t.Fatal("expected Done button to close reauth wizard")
	}
}

func TestLarkPhase3StyleCardAndPrivacyLearnModal(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("lbot_ash")
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_claude", Name: "Claude 助手", Agent: "claude", Permission: store.BotPermReadOnly},
	}
	a.lark.loaded = true
	a.lark.styleLoadedAt = time.Now()
	a.lark.styleStatus = lark.StyleStatus{
		StylePath:       "/tmp/chat-style.md",
		StyleExists:     false,
		StopSlopReady:   false,
		SkillReady:      false,
		SkillInstallCmd: lark.StopSlopSkillInstallCmd,
	}
	a.lark.bots = []lark.BotConfig{
		{ID: "lbot_ash", Name: "ASH", Profile: "ash", IdentityMode: lark.IdentityUser, OwnerOpenID: "ou_ash_1", Enabled: true},
	}

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 960)
	// 详情页复用口吻与 stop-slop 卡片，未安装时展示创建空骨架、技能安装命令与采样入口
	if !tt.HasText("创建空骨架") || !tt.HasText("stop-slop-zh 技能") || !tt.HasText("从本人发言学习口吻") {
		t.Fatalf("expected Phase 3 style card controls on personal detail page: %v", tt.Texts())
	}

	// 打开采样学习弹窗并注入采样结果验证隐私说明与样本勾选切换
	if err := tt.Click("从本人发言学习口吻"); err != nil {
		t.Fatalf("click learn style: %v", err)
	}
	tt.Frame()
	if !a.lark.styleUI.learnOpen {
		t.Fatal("expected style learn modal open")
	}
	a.lark.styleUI.learnLoading = false
	a.lark.styleUI.learnResult = lark.StyleSampleResult{
		BotID:              "lbot_ash",
		StylePath:          "/tmp/chat-style.md",
		ScannedChats:       1,
		ExcludedProxyCount: 3,
		Samples: []lark.StyleSamplePair{
			{ID: "s1", Scene: "group", PeerText: "能切环境了吗", MyReply: "先别切"},
			{ID: "s2", Scene: "p2p", PeerText: "明天发版？", MyReply: "嗯 等回归过"},
		},
	}
	a.lark.styleUI.learnSelected = map[string]bool{"s1": true, "s2": true}
	a.markRolesDirty()
	tt.Frame()

	if !tt.HasText("自动排除 3 条代发消息") || !tt.HasText("确认样本并打开学习会话") {
		t.Fatalf("expected privacy stats and confirm button in learn modal: %v", tt.Texts())
	}
	if len(a.selectedLarkStyleSamples()) != 2 {
		t.Fatalf("expected 2 selected samples, got %d", len(a.selectedLarkStyleSamples()))
	}
	// 关闭角色管理窗自动关闭口吻学习弹窗
	a.resetRolesWindowClosedState()
	if a.lark.styleUI.learnOpen {
		t.Fatal("expected window close to close style learn modal")
	}
}

func TestLarkStyleLearnModalAnimationCloseIconAndStableLayout(t *testing.T) {
	origCopy := writeTextClipboard
	var copied string
	writeTextClipboard = func(s string) { copied = s }
	t.Cleanup(func() { writeTextClipboard = origCopy })

	a := previewApp(t)
	a.openRolesWindowToLark("lbot_ash")
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_keke", Name: "Keke", Agent: "claude", Permission: store.BotPermReadOnly},
		{ID: "r_box", Name: "AI 万宝箱", Agent: "codex", Permission: store.BotPermReadOnly},
		{ID: "r_iter", Name: "Posse 迭代", Agent: "claude", Permission: store.BotPermReadOnly},
		{ID: "r_qa", Name: "对外代码答疑", Agent: "codex", Permission: store.BotPermReadOnly},
		{ID: "r_mark", Name: "猎荒者 · 马克", Agent: "claude", Permission: store.BotPermReadOnly},
		{ID: "r_hyb", Name: "荷光者 · Hybrid", Agent: "codex", Permission: store.BotPermReadOnly},
		{ID: "r_web", Name: "荷光者 · Web", Agent: "codex", Permission: store.BotPermReadOnly},
		{ID: "r_flt", Name: "荷光者 · Flutter", Agent: "codex", Permission: store.BotPermReadOnly},
	}
	a.lark.loaded = true
	a.lark.styleLoadedAt = time.Now()
	a.lark.styleStatus = lark.StyleStatus{
		StylePath:     "/tmp/chat-style.md",
		StyleExists:   true,
		RuleCount:     11,
		StopSlopReady: true,
		SkillReady:    true,
	}
	a.lark.bots = []lark.BotConfig{
		{ID: "lbot_ash", Name: "cli_a945f8f32b38dcd4", Profile: "ash", IdentityMode: lark.IdentityUser, OwnerOpenID: "ou_ash_1", Enabled: true},
	}

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, rolesWindowHeight)
	// 卡片底部操作栏按钮应统一采用 compactButton 高度，不能出现「刷新状态」比两侧高一截。
	learnBtnR, ok1 := tt.Find("从本人发言学习口吻")
	refreshBtnR, ok2 := tt.Find("刷新状态")
	openFileBtnR, ok3 := tt.Find("打开口吻文件")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("expected style card action buttons, got ok=(%v,%v,%v)", ok1, ok2, ok3)
	}
	if learnBtnR.H != refreshBtnR.H || refreshBtnR.H != openFileBtnR.H {
		t.Fatalf("style card action buttons have mismatched heights: learn=%.1f refresh=%.1f openFile=%.1f", learnBtnR.H, refreshBtnR.H, openFileBtnR.H)
	}
	if err := tt.Click("从本人发言学习口吻"); err != nil {
		t.Fatalf("click learn style: %v", err)
	}
	// 打开弹窗后先处于加载态，并进入入场过渡动画（Translate Y > 0）
	a.lark.styleUI.learnLoading = true
	a.markLarkStyleLearnDirty()
	tt.Frame()
	enterCloseRect, ok := tt.Find("关闭")
	if !ok {
		t.Fatalf("expected top-right close icon button labeled 关闭, texts=%v", tt.Texts())
	}
	if slices.Contains(tt.Texts(), "取消") {
		t.Fatalf("expected top-right 取消 button replaced by close icon, texts=%v", tt.Texts())
	}
	tt.Advance(320 * time.Millisecond)
	tt.Frame()
	settledCloseRect, ok := tt.Find("关闭")
	if !ok {
		t.Fatal("expected close icon button after enter animation settled")
	}
	if enterCloseRect.Y <= settledCloseRect.Y {
		t.Fatalf("expected enter animation to translate dialog upward into place: enterY=%.2f settledY=%.2f", enterCloseRect.Y, settledCloseRect.Y)
	}

	maybeSavePNG := func(name string) {
		if os.Getenv("POSSE_PREVIEW_DIR") != "" {
			savePNG(t, tt, name)
		}
	}
	maybeSavePNG("lark-style-learn-loading-dark.png")

	type layoutSnapshot struct {
		closeBtn   ui.Rect
		resample   ui.Rect
		copyBtn    ui.Rect
		confirmBtn ui.Rect
	}
	capture := func(stage, copyLabel string) layoutSnapshot {
		t.Helper()
		mustFind := func(lbl string) ui.Rect {
			r, ok := tt.Find(lbl)
			if !ok {
				t.Fatalf("[%s] missing %q, texts=%v", stage, lbl, tt.Texts())
			}
			return r
		}
		return layoutSnapshot{
			closeBtn:   mustFind("关闭"),
			resample:   mustFind("重新采样"),
			copyBtn:    mustFind(copyLabel),
			confirmBtn: mustFind("确认样本并打开学习会话"),
		}
	}
	assertSameRect := func(stage, name string, want, got ui.Rect) {
		t.Helper()
		dx := want.X - got.X
		dy := want.Y - got.Y
		dw := want.W - got.W
		dh := want.H - got.H
		if dx < -0.5 || dx > 0.5 || dy < -0.5 || dy > 0.5 || dw < -0.5 || dw > 0.5 || dh < -0.5 || dh > 0.5 {
			t.Fatalf("[%s] %s shifted: want=%+v got=%+v", stage, name, want, got)
		}
	}
	assertSameLayout := func(stage string, base, got layoutSnapshot) {
		t.Helper()
		assertSameRect(stage, "closeBtn", base.closeBtn, got.closeBtn)
		assertSameRect(stage, "resample", base.resample, got.resample)
		assertSameRect(stage, "copyBtn", base.copyBtn, got.copyBtn)
		assertSameRect(stage, "confirmBtn", base.confirmBtn, got.confirmBtn)
	}

	base := capture("loading", "复制学习提示词")

	// 1. 采样完成（10 条样本）：面板与所有固定锚点坐标纹丝不动
	samples := make([]lark.StyleSamplePair, 0, 10)
	sel := make(map[string]bool, 10)
	for i := range 10 {
		id := fmt.Sprintf("s%d", i+1)
		scene := "group"
		if i%3 == 1 {
			scene = "p2p"
		}
		samples = append(samples, lark.StyleSamplePair{
			ID:       id,
			Scene:    scene,
			PeerText: fmt.Sprintf("这条是对方消息 %d，确认下进度", i+1),
			MyReply:  fmt.Sprintf("收到，第 %d 条我下午顺手看一眼，好了在群里说", i+1),
		})
		sel[id] = true
	}
	a.lark.styleUI.learnLoading = false
	a.lark.styleUI.learnResult = lark.StyleSampleResult{
		BotID:              "lbot_ash",
		StylePath:          "/tmp/chat-style.md",
		ScannedChats:       1,
		ExcludedProxyCount: 0,
		Samples:            samples,
	}
	a.lark.styleUI.learnSelected = sel
	a.markLarkStyleLearnDirty()
	tt.Frame()
	assertSameLayout("loaded", base, capture("loaded", "复制学习提示词"))
	maybeSavePNG("lark-style-learn-loaded-dark.png")

	// 2. 勾选/取消样本与切换目标角色：不重建视口也不跳动
	remakesBefore := len(tt.Remakes())
	if err := tt.Click("我：收到，第 1 条我下午顺手看一眼，好了在群里说"); err != nil {
		t.Fatalf("toggle sample 1: %v", err)
	}
	tt.Frame()
	if len(a.selectedLarkStyleSamples()) != 9 {
		t.Fatalf("expected 9 selected samples after unchecking s1, got %d", len(a.selectedLarkStyleSamples()))
	}
	if rm := tt.Remakes()[remakesBefore:]; len(rm) != 0 {
		t.Fatalf("expected zero dynamic remakes on sample checkbox toggle, got %+v", rm)
	}
	assertSameLayout("toggle-sample", base, capture("toggle-sample", "复制学习提示词"))

	remakesBefore = len(tt.Remakes())
	if err := tt.Click("AI 万宝箱"); err != nil {
		t.Fatalf("select target role: %v", err)
	}
	tt.Frame()
	if a.lark.styleUI.learnRoleID != "r_box" {
		t.Fatalf("expected learnRoleID=r_box, got %q", a.lark.styleUI.learnRoleID)
	}
	if rm := tt.Remakes()[remakesBefore:]; len(rm) != 0 {
		t.Fatalf("expected zero dynamic remakes on role switch, got %+v", rm)
	}
	assertSameLayout("select-role", base, capture("select-role", "复制学习提示词"))

	// 3. 点击复制提示词（文案切到「已复制」）：按钮位置与宽度保持稳定，且不触发重建
	remakesBefore = len(tt.Remakes())
	if err := tt.Click("复制学习提示词"); err != nil {
		t.Fatalf("click copy prompt: %v", err)
	}
	tt.Frame()
	if copied == "" {
		t.Fatal("expected copied prompt text to be non-empty")
	}
	if rm := tt.Remakes()[remakesBefore:]; len(rm) != 0 {
		t.Fatalf("expected zero dynamic remakes on copy prompt click, got %+v", rm)
	}
	assertSameLayout("copied", base, capture("copied", "已复制"))

	// 4. 触发重新采样（已有样本期间 loading=true）：保留既有列表并淡化，不折叠不跳动
	a.lark.styleUI.learnLoading = true
	a.lark.styleUI.learnCopied = false
	a.markLarkStyleLearnDirty()
	tt.Frame()
	if !tt.HasText("我：收到，第 1 条我下午顺手看一眼，好了在群里说") || !tt.HasText("正在采样本人近期回复…") {
		t.Fatalf("expected existing samples kept while resampling, texts=%v", tt.Texts())
	}
	assertSameLayout("resampling", base, capture("resampling", "复制学习提示词"))
	maybeSavePNG("lark-style-learn-resampling-dark.png")

	// 5. 错误态：错误提示显示在固定视口内，外框与工具栏/底部不跳动
	a.lark.styleUI.learnLoading = false
	a.lark.styleUI.learnErr = "飞书接口请求超时，请稍后重试"
	a.markLarkStyleLearnDirty()
	tt.Frame()
	if !tt.HasText("飞书接口请求超时，请稍后重试") {
		t.Fatalf("expected error banner inside viewport, texts=%v", tt.Texts())
	}
	assertSameLayout("error-with-samples", base, capture("error-with-samples", "复制学习提示词"))

	// 6. 空态：仍保持相同面板高度与固定锚点
	a.lark.styleUI.learnErr = ""
	a.lark.styleUI.learnResult = lark.StyleSampleResult{BotID: "lbot_ash", StylePath: "/tmp/chat-style.md"}
	a.lark.styleUI.learnSelected = map[string]bool{}
	a.markLarkStyleLearnDirty()
	tt.Frame()
	if !tt.HasText("已绑定会话中暂未采到本人手打的中文回复。") {
		t.Fatalf("expected empty notice, texts=%v", tt.Texts())
	}
	assertSameLayout("empty", base, capture("empty", "复制学习提示词"))
	maybeSavePNG("lark-style-learn-empty-dark.png")

	// 7. 点击右上角关闭图标：触发退场动画（50ms 仍在绘退场帧，动画结束后完全卸载）
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("click close icon: %v", err)
	}
	tt.Frame()
	if a.lark.styleUI.learnOpen {
		t.Fatal("expected learnOpen=false after clicking close icon")
	}
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	midExit := slices.Clone(tt.Image().Pix)
	maybeSavePNG("lark-style-learn-exiting-dark.png")
	tt.Advance(240 * time.Millisecond)
	tt.Frame()
	afterExit := slices.Clone(tt.Image().Pix)
	if bytes.Equal(midExit, afterExit) {
		t.Fatal("expected visible exit animation frame at 50ms before dialog fully unmounts")
	}
	if _, ok := tt.Find("确认样本并打开学习会话"); ok {
		t.Fatal("expected dialog unmounted after exit animation completed")
	}

	// 8. 边界破坏测试：未加载完即关闭再快速重开，以及窄短窗口（720x480）下底部按钮仍在视口内不溢出
	if err := tt.Click("从本人发言学习口吻"); err != nil {
		t.Fatalf("reopen learn style: %v", err)
	}
	a.lark.styleUI.learnLoading = true
	a.markLarkStyleLearnDirty()
	tt.Frame()
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("close while loading: %v", err)
	}
	tt.Advance(240 * time.Millisecond)
	tt.Frame()
	if a.lark.styleUI.learnOpen || a.lark.styleUI.learnLoading {
		t.Fatalf("expected clean reset after closing during load: open=%v loading=%v", a.lark.styleUI.learnOpen, a.lark.styleUI.learnLoading)
	}

	tt.Resize(720, 480)
	tt.Frame()
	if err := tt.Click("从本人发言学习口吻"); err != nil {
		t.Fatalf("open in compact window: %v", err)
	}
	tt.Advance(320 * time.Millisecond)
	tt.Frame()
	confirmR, ok := tt.Find("确认样本并打开学习会话")
	if !ok {
		t.Fatal("expected confirm button visible in 720x480 window")
	}
	if confirmR.Y+confirmR.H > 480-16 {
		t.Fatalf("confirm button overflows 720x480 window: %+v", confirmR)
	}
	closeR, ok := tt.Find("关闭")
	if !ok || closeR.X+closeR.W > 720-16 {
		t.Fatalf("close icon overflows 720x480 window: ok=%v rect=%+v", ok, closeR)
	}
}

func TestLarkBotSetupWizardFlow(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("")
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_claude", Name: "Claude 助手", Agent: "claude", Permission: store.BotPermReadOnly},
	}
	a.lark.loaded = true
	a.lark.bots = []lark.BotConfig{
		{ID: "lbot_keke", Name: "Keke", Profile: "keke-bot", OwnerOpenID: "ou_keke_1", Enabled: true},
	}
	a.lark.statuses = map[string]lark.BotStatus{
		"lbot_keke": {ID: "lbot_keke", Running: true, MsgReady: true, CardReady: true, TestCardVerified: false},
	}

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 960)
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "lark-topbar-add-closed-dark.png")
	}
	if err := tt.Click("添加"); err != nil {
		t.Fatalf("open topbar add menu: %v", err)
	}
	tt.Frame()
	if !tt.HasText("添加应用") || !tt.HasText("添加个人") {
		t.Fatalf("expected add dropdown menu items, texts=%v", tt.Texts())
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.Advance(200 * time.Millisecond)
		tt.Frame()
		savePNG(t, tt, "lark-topbar-add-menu-dark.png")
	}
	if err := tt.Click("添加应用"); err != nil {
		t.Fatalf("click add feishu app: %v", err)
	}
	tt.Frame()
	if !a.lark.setup.open || !a.lark.setup.botMode || a.lark.setup.step != 1 {
		t.Fatalf("expected bot wizard at step 1, got open=%v botMode=%v step=%d", a.lark.setup.open, a.lark.setup.botMode, a.lark.setup.step)
	}
	if !tt.HasText("飞书应用引导") || !tt.HasText("打开飞书开放平台") || !tt.HasText("高级表单") {
		t.Fatalf("expected bot step 1 controls, texts=%v", tt.Texts())
	}

	// Step 1 复用已有 profile -> 解锁 Step 2
	a.lark.setup.doctor = lark.SetupDoctorResult{
		NodeReady:    true,
		LarkCLIReady: true,
		Profiles:     []lark.SetupProfileReport{{ProfileInfo: lark.ProfileInfo{Name: "keke-bot", AppID: "cli_keke_1"}}},
	}
	a.lark.setup.doctorLoaded = true
	a.markRolesDirty()
	tt.Frame()
	if err := tt.Click("keke-bot"); err != nil {
		t.Fatalf("reuse keke-bot profile: %v", err)
	}
	tt.Frame()
	if err := tt.Click("下一步"); err != nil {
		t.Fatalf("go to bot step 2: %v", err)
	}
	tt.Frame()
	if a.lark.setup.step != 2 || !tt.HasText("飞书开放平台前置核对") || !tt.HasText("保存并启动长连接") {
		t.Fatalf("expected bot step 2 checklist and save button, step=%d texts=%v", a.lark.setup.step, tt.Texts())
	}

	// 模拟保存成功后进入 Step 3 实时长连接验收：未回传测试卡前只显示「稍后验收，先完成」，避免与主 CTA 冲突
	a.lark.setup.botSavedID = "lbot_keke"
	a.lark.setup.step = 3
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText("收消息长连接") || !tt.HasText("发测试卡片验证") || !tt.HasText("稍后验收，先完成") {
		t.Fatalf("expected bot step 3 live verification UI, texts=%v", tt.Texts())
	}
	if slices.Contains(tt.Texts(), "完成") {
		t.Fatalf("did not expect duplicate finish button before test card verified, texts=%v", tt.Texts())
	}
	// 测试卡回调确认后，切换为「已回传验证」与主按钮「完成」
	a.lark.statuses["lbot_keke"] = lark.BotStatus{ID: "lbot_keke", Running: true, MsgReady: true, CardReady: true, TestCardVerified: true}
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText("已回传验证") {
		t.Fatalf("expected verified badge after callback, texts=%v", tt.Texts())
	}
	if err := tt.Click("完成"); err != nil {
		t.Fatalf("finish bot wizard: %v", err)
	}
	tt.Frame()
	if a.lark.setup.open {
		t.Fatal("expected bot wizard closed after clicking finish")
	}
}

func TestLarkSetupWizardStableHeightUniformButtonsAndCollapsibleScopes(t *testing.T) {
	a := previewApp(t)
	a.openRolesWindowToLark("")
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_claude", Name: "Claude 助手", Agent: "claude", Permission: store.BotPermReadOnly},
		{ID: "r_codex", Name: "Codex 助手", Agent: "codex", Permission: store.BotPermAsk},
	}
	a.lark.loaded = true

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, 900)
	if err := tt.Click("添加个人"); err != nil {
		t.Fatalf("open personal setup wizard: %v", err)
	}
	a.lark.setup.doctor = lark.SetupDoctorResult{
		NodeReady:      true,
		NodeVersion:    "v22.22.0",
		LarkCLIReady:   true,
		LarkCLIVersion: "lark-cli version 1.0.102",
		Profiles:       []lark.SetupProfileReport{{ProfileInfo: lark.ProfileInfo{Name: "team-ash", AppID: "cli_team_001"}}},
	}
	a.lark.setup.doctorLoaded = true
	a.markLarkSetupDirty()
	tt.Advance(320 * time.Millisecond)
	tt.Frame()

	// 1. 顶栏为关闭图标按钮（无右上角「取消」文字按钮）
	closeR, ok := tt.Find("关闭")
	if !ok {
		t.Fatalf("expected top-right close icon button, texts=%v", tt.Texts())
	}
	if slices.Contains(tt.Texts(), "取消") {
		t.Fatalf("expected 取消 text button replaced by close icon, texts=%v", tt.Texts())
	}
	step1NextR, ok := tt.Find("下一步")
	if !ok {
		t.Fatal("expected 下一步 in step 1 footer")
	}

	near := func(a, b float32) bool {
		d := a - b
		return d >= -0.5 && d <= 0.5
	}
	// 展开 JSON 片段后弹窗高度与底栏 Y 坐标不动
	if err := tt.Click("粘贴团队配置片段"); err != nil {
		t.Fatalf("expand snippet: %v", err)
	}
	tt.Frame()
	step1ExpandedNextR, ok := tt.Find("下一步")
	if !ok {
		t.Fatal("expected 下一步 after snippet expanded")
	}
	if !near(step1ExpandedNextR.Y, step1NextR.Y) {
		t.Fatalf("step 1 footer jumped on snippet expand: before=%.2f after=%.2f", step1NextR.Y, step1ExpandedNextR.Y)
	}

	// 复用已有 profile 时隐藏冗余的禁用「写入本机钥匙串」按钮，避免与底栏「下一步」叠放
	if err := tt.Click("team-ash"); err != nil {
		t.Fatalf("reuse profile team-ash: %v", err)
	}
	tt.Frame()
	if tt.HasText("写入本机钥匙串") {
		t.Fatalf("expected redundant import button hidden when reusing existing profile, texts=%v", tt.Texts())
	}

	// 2. 切到 Step 2：底栏「上一步」与「下一步」等高且底栏 Y 坐标与 Step 1 一致
	if err := tt.Click("下一步"); err != nil {
		t.Fatalf("go to step 2: %v", err)
	}
	a.lark.setup.authState = larkSetupAuthWaiting
	a.lark.setup.authURL = "https://accounts.feishu.cn/open-apis/authen/v1/device?code=DEMO"
	a.lark.setup.authUserCode = "DEMO-9K2P"
	a.lark.setup.showQR = true
	qrImg, err := qrImage(a.lark.setup.authURL)
	if err != nil {
		t.Fatal(err)
	}
	a.lark.setup.authQR = ui.NewBitmap(qrImg)
	a.markLarkSetupDirty()
	tt.Frame()

	step2PrevR, ok1 := tt.Find("上一步")
	step2NextR, ok2 := tt.Find("下一步")
	if !ok1 || !ok2 {
		t.Fatalf("expected step 2 footer buttons, ok=(%v,%v)", ok1, ok2)
	}
	if !near(step2PrevR.H, step2NextR.H) {
		t.Fatalf("step 2 footer buttons mismatched height: prev=%.2f next=%.2f", step2PrevR.H, step2NextR.H)
	}
	if !near(step2NextR.Y, step1NextR.Y) {
		t.Fatalf("footer Y jumped between step 1 and step 2: step1=%.2f step2=%.2f", step1NextR.Y, step2NextR.Y)
	}
	// Step 2 授权操作行三按钮同高
	openBrowserR, okB := tt.Find("在浏览器中打开授权")
	hideQRR, okQ := tt.Find("收起二维码")
	cancelAuthR, okC := tt.Find("取消等待")
	if !okB || !okQ || !okC {
		t.Fatalf("expected step 2 auth action buttons, ok=(%v,%v,%v)", okB, okQ, okC)
	}
	if !near(openBrowserR.H, hideQRR.H) || !near(hideQRR.H, cancelAuthR.H) {
		t.Fatalf("step 2 auth bar heights mismatched: open=%.2f qr=%.2f cancel=%.2f", openBrowserR.H, hideQRR.H, cancelAuthR.H)
	}
	// Step 2 Scope 列表默认折叠，点「展开」后展示具体权限胶囊
	if tt.HasText("offline_access") {
		t.Fatal("expected Step 2 scope pills collapsed by default")
	}
	if err := tt.Click("展开"); err != nil {
		t.Fatalf("expand scopes: %v", err)
	}
	tt.Frame()
	if !tt.HasText("offline_access") {
		t.Fatal("expected scope pills visible after clicking 展开")
	}

	// 3. 切到 Step 3：安全修复栏两按钮同高、底栏与前两步对齐
	a.lark.setup.authState = larkSetupAuthDone
	a.lark.setup.draftBotID = "lbot_draft_1"
	a.lark.setup.step = 3
	a.lark.setup.newRoleAgent = "codex"
	a.lark.setup.newRolePerm = store.BotPermReadOnly
	a.lark.chatListLoaded = true
	a.lark.chatList = []lark.ChatInfo{{ChatID: "oc_1", Name: "联调群", ChatType: "group"}}
	a.markLarkSetupDirty()
	tt.Frame()

	fixRoR, okR := tt.Find("改用 Claude 只读")
	fixCodexR, okX := tt.Find("改用 Codex 审批 + 草稿")
	if !okR || !okX {
		t.Fatalf("expected step 3 codex guard fix buttons, ok=(%v,%v)", okR, okX)
	}
	if !near(fixRoR.H, fixCodexR.H) {
		t.Fatalf("step 3 guard fix buttons mismatched height: ro=%.2f codex=%.2f", fixRoR.H, fixCodexR.H)
	}
	step3FinishR, okF := tt.Find("保存并启用分身")
	if !okF {
		t.Fatal("expected step 3 finish button")
	}
	if !near(step3FinishR.Y, step1NextR.Y) {
		t.Fatalf("footer Y jumped in step 3: step1=%.2f step3=%.2f", step1NextR.Y, step3FinishR.Y)
	}

	// 点击右上角关闭图标正常关闭
	if closeR.W <= 0 || closeR.H <= 0 {
		t.Fatalf("invalid close icon rect: %+v", closeR)
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("click setup close icon: %v", err)
	}
	tt.Frame()
	if a.lark.setup.open {
		t.Fatal("expected setup wizard closed after clicking close icon")
	}
}
