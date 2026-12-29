package app

import (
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
