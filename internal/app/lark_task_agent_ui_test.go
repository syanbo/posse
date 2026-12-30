package app

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestLarkTaskAgentStateInfoAndBotState(t *testing.T) {
	ran := false
	tt := newTester(func() {
		ran = true
		m := L()
		_, p := curPalette()

		offBot := lark.BotConfig{ID: "lb_1", Enabled: true}
		if lbl, col := larkTaskAgentStateInfo(m, offBot, lark.BotStatus{}, p); lbl != m.LarkTaskAgentStateOff() || col != style.Palette.TextMuted {
			t.Errorf("off state: got (%q, %v)", lbl, col)
		}

		onBot := lark.BotConfig{
			ID:        "lb_1",
			Enabled:   true,
			TaskAgent: &lark.TaskAgentConfig{Enabled: true, Registered: true},
		}

		// 任务智能体启用时，整应用就绪态必须同时满足 TaskReady。
		if lbl, _, _ := larkBotStateInfo(m, onBot, lark.BotStatus{MsgReady: true, CardReady: true, TaskReady: false}, p); lbl != m.LarkStateConnecting() {
			t.Errorf("bot state without TaskReady: got %q, want %q", lbl, m.LarkStateConnecting())
		}
		if lbl, _, _ := larkBotStateInfo(m, onBot, lark.BotStatus{MsgReady: true, CardReady: true, TaskReady: true}, p); lbl != m.LarkStateReady() {
			t.Errorf("bot state with TaskReady: got %q, want %q", lbl, m.LarkStateReady())
		}

		cases := []struct {
			state string
			want  string
		}{
			{lark.TaskAgentStateReady, m.LarkTaskAgentStateReady()},
			{lark.TaskAgentStateNotRegistered, m.LarkTaskAgentStateNotRegistered()},
			{lark.TaskAgentStateScopeMissing, m.LarkTaskAgentStateScopeMissing()},
			{lark.TaskAgentStateError, m.LarkTaskAgentStateError()},
			{lark.TaskAgentStateDisabled, m.LarkTaskAgentStateOff()},
		}
		for _, tc := range cases {
			lbl, _ := larkTaskAgentStateInfo(m, onBot, lark.BotStatus{TaskAgentState: tc.state}, p)
			if lbl != tc.want {
				t.Errorf("state %q: got %q, want %q", tc.state, lbl, tc.want)
			}
		}
	}, 200, 100)
	tt.Frame()
	if !ran {
		t.Fatal("view did not run")
	}
}

func TestLarkTaskAgentCardRenderRegisterAndInlineEdit(t *testing.T) {
	var mu sync.Mutex
	var regBotID string
	var savedBot lark.BotConfig
	var saveCount int
	syncOn := true
	initialBots := []lark.BotConfig{
		{
			ID:          "lb_keke",
			Name:        "Keke",
			Profile:     "cli_keke",
			Enabled:     true,
			TargetBotID: "r_dm",
			WorkspaceID: "ws_1",
			TaskAgent: &lark.TaskAgentConfig{
				Enabled:           true,
				TargetBotID:       "r_task",
				TrustPolicy:       lark.TaskTrustOwnerOnly,
				MaxPermission:     lark.PermReadOnly,
				SyncSteps:         &syncOn,
				AckComment:        true,
				AllowFileDelivery: true,
				Registered:        false,
			},
		},
		{
			ID:           "lb_user",
			Name:         "个人分身",
			Profile:      "cli_user",
			IdentityMode: lark.IdentityUser,
			Enabled:      true,
		},
	}
	a, tt0, _ := discTester(t, map[string]rpc.Handler{
		"lark.task_agent.register": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				BotID string `json:"botId"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			regBotID = p.BotID
			mu.Unlock()
			return map[string]any{"botId": p.BotID, "registered": true}, nil
		},
		"lark.bots.save": func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Bot lark.BotConfig `json:"bot"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			savedBot = p.Bot
			saveCount++
			mu.Unlock()
			return p.Bot, nil
		},
		"lark.bots.list": func(_ context.Context, _ json.RawMessage) (any, error) {
			mu.Lock()
			bots := append([]lark.BotConfig(nil), initialBots...)
			mu.Unlock()
			return map[string]any{"revision": 2, "bots": bots, "statuses": []lark.BotStatus{}}, nil
		},
		"lark.drafts.list": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"drafts": []lark.UserDraft{}}, nil
		},
		"lark.profiles": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"profiles": []lark.ProfileInfo{}}, nil
		},
	})

	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_dm", Name: "默认助手", Agent: "antigravity", Permission: store.BotPermReadOnly},
		{ID: "r_task", Name: "任务专家", Agent: "codex", Permission: store.BotPermReadOnly},
	}
	a.workspaces = []workspace{{ID: "ws_1", Label: "posse", Path: "/tmp/posse"}}
	a.lark = larkUIState{
		loaded:        true,
		loadedAt:      time.Now(),
		owner:         "ou_owner_1",
		selectedBotID: "lb_keke",
		bots:          append([]lark.BotConfig(nil), initialBots...),
		statuses: map[string]lark.BotStatus{
			"lb_keke": {
				ID:             "lb_keke",
				Running:        true,
				MsgReady:       true,
				CardReady:      true,
				TaskReady:      false,
				TaskAgentState: lark.TaskAgentStateNotRegistered,
			},
		},
	}
	a.openRolesWindowToLark("lb_keke")

	m := L()
	tt := newTester(func() {
		ui.DynamicOn(func() uint64 { return a.sigs.rolesSig().Get() }, func(_ uint64) {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.rolesDetailLarkPane(m)
			})
		})
	}, 760, 960)
	tt.Frame()

	for _, want := range []string{
		m.LarkTaskAgentTitle(),
		m.LarkTaskAgentStateNotRegistered(),
		m.LarkTaskAgentUnregisteredBadge(),
		m.LarkTaskAgentRegister(),
		"任务专家",
		m.LarkTaskAgentPermReadOnly(),
		m.LarkTaskAgentSyncSteps(),
		m.LarkTaskAgentAckComment(),
		m.LarkTaskAgentAllowFileDelivery(),
	} {
		if !tt.HasText(want) {
			t.Fatalf("missing expected task agent card text %q; got: %v", want, tt.Texts())
		}
	}

	// 点击「注册到飞书任务」触发 lark.task_agent.register RPC。
	if err := tt.Click(m.LarkTaskAgentRegister()); err != nil {
		t.Fatalf("click register button: %v", err)
	}
	for range 50 {
		tt0.Frame()
		tt.Frame()
		mu.Lock()
		got := regBotID
		mu.Unlock()
		if got != "" && a.lark.taskActing == "" && !a.lark.loading {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	gotReg := regBotID
	mu.Unlock()
	if gotReg != "lb_keke" {
		t.Fatalf("expected register RPC for lb_keke, got %q", gotReg)
	}

	// 打开内联编辑并选择「按审批确认」，未配置专属审批群时必须提示且阻止保存。
	a.openLarkTaskAgentEditor(a.lark.bots[0])
	a.lark.taskDraft.MaxPermission = lark.PermAsk
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText(m.LarkTaskAgentApprovalRequiredHint()) {
		t.Fatalf("expected approval-chat required hint when MaxPermission=ask without approvalChatId; got: %v", tt.Texts())
	}
	if tt.HasText(m.LarkSave()) {
		t.Fatalf("expected Save button hidden when ask lacks approvalChatId")
	}

	// 配置专属审批群并标记已注册后，保存应调用 lark.bots.save 且保留最新 Registered 态。
	a.lark.bots[0].ApprovalChatID = "oc_approval_1"
	a.lark.bots[0].TaskAgent.Registered = true
	a.markRolesDirty()
	tt.Frame()
	if !tt.HasText(m.LarkSave()) {
		t.Fatalf("expected Save button visible once approvalChatId is set; got: %v", tt.Texts())
	}
	if err := tt.Click(m.LarkSave()); err != nil {
		t.Fatalf("click save button: %v", err)
	}
	for range 50 {
		tt0.Frame()
		tt.Frame()
		mu.Lock()
		cnt := saveCount
		mu.Unlock()
		if cnt > 0 && !a.lark.saving {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	gotSaveCount := saveCount
	gotSavedBot := savedBot
	mu.Unlock()
	if gotSaveCount != 1 {
		t.Fatalf("expected 1 lark.bots.save call, got %d", gotSaveCount)
	}
	if gotSavedBot.TaskAgent == nil || gotSavedBot.TaskAgent.MaxPermission != lark.PermAsk || !gotSavedBot.TaskAgent.Registered {
		t.Fatalf("unexpected saved taskAgent: %+v", gotSavedBot.TaskAgent)
	}

	// 个人飞书分身不应展示任务智能体配置卡。
	a.lark.selectedBotID = "lb_user"
	a.closeLarkTaskAgentEditor()
	a.markRolesDirty()
	tt.Frame()
	if tt.HasText(m.LarkTaskAgentTitle()) {
		t.Fatalf("user-mode bot must not render Feishu Task Agent card")
	}
}

func TestLarkTaskSessionSidebarInspectorAndComposer(t *testing.T) {
	a, _, _ := discTester(t)
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{ID: "r_dm", Name: "默认单聊官", Agent: "antigravity", Permission: store.BotPermReadOnly},
		{ID: "r_task", Name: "任务排查官", Agent: "codex", Permission: store.BotPermReadOnly},
	}
	a.lark = larkUIState{
		loaded: true,
		bots: []lark.BotConfig{
			{
				ID:          "lb_keke",
				Name:        "Keke",
				Profile:     "cli_keke",
				Enabled:     true,
				TargetBotID: "r_dm",
				TaskAgent: &lark.TaskAgentConfig{
					Enabled:     true,
					TargetBotID: "r_task",
				},
			},
		},
	}

	taskSummary := discSummary{
		Key:          "fp/task_1",
		Title:        "排查支付超时告警",
		Status:       "active",
		Lark:         true,
		LarkBotID:    "lb_keke",
		LarkChatID:   "task:t_guid_1",
		LarkChatType: "task",
		LarkChatName: "不应覆盖任务标题",
		CreatedAt:    time.Now(),
	}

	// 1. 侧栏归属应使用 TaskAgent.TargetBotID 而非应用默认 TargetBotID。
	if ownerID := a.larkSessionOwnerBotID(taskSummary); ownerID != "r_task" {
		t.Fatalf("larkSessionOwnerBotID(task): got %q, want r_task", ownerID)
	}

	// 2. 展示标题保持任务摘要，不按群名称逻辑覆盖。
	if got := a.discDisplayTitle(taskSummary); got != "排查支付超时告警" {
		t.Fatalf("discDisplayTitle(task): got %q, want 排查支付超时告警", got)
	}
	d := &discDetail{
		key:  taskSummary.Key,
		info: taskSummary,
		members: []discMember{
			{ID: "m1", BotID: "r_task", Name: "任务排查官", Agent: "codex", Permission: store.BotPermReadOnly},
		},
	}
	if got := a.discDetailTitle(d); got != "排查支付超时告警" {
		t.Fatalf("discDetailTitle(task): got %q, want 排查支付超时告警", got)
	}

	m := L()
	// 3. 侧栏子行显示紧凑「任务」徽章（左侧已有飞书图标，不再重复「飞书」二字）。
	rowTester := newTester(func() {
		a.botLarkSubRow(m, taskSummary, false)
	}, 320, 80)
	rowTester.Frame()
	if !rowTester.HasText("排查支付超时告警") || !rowTester.HasText(m.BotsLarkTaskShortBadge()) {
		t.Fatalf("sidebar task row missing title or short badge: %v", rowTester.Texts())
	}
	// 左侧飞书图标的辅助标签保留「飞书任务」，右侧徽章文字已缩短为「任务」
	if shortRect, ok := rowTester.Find(m.BotsLarkTaskShortBadge()); !ok || shortRect.X <= 40 {
		t.Fatalf("expected short task badge %q on right side of row, got rect=%+v ok=%v texts=%v", m.BotsLarkTaskShortBadge(), shortRect, ok, rowTester.Texts())
	}

	// 3.5 飞书任务会话的回合分隔线不重复渲染多余的「飞书任务」来源标签。
	a.disc.sel = d.key
	a.disc.d = d
	divTester := newTester(func() {
		a.discTurnDividerRowLive(d, discTurnSummary{
			Key: "turn-1", Index: 1, FromLark: true, StatusKind: "done", StatusText: m.CommonDone(), CreatedAt: time.Now(),
		}, nil)
	}, 480, 48)
	divTester.Frame()
	if divTester.HasText(m.BotsLarkTaskBadge()) || divTester.HasText(m.DiscLarkSource()) {
		t.Fatalf("task discussion turn divider should not render redundant lark source tag: %v", divTester.Texts())
	}

	// 4. 右侧检查器显示「Keke · 飞书任务」且将 skip 权限收敛展示为「只读」。
	d.members[0].Permission = store.BotPermSkip
	inspTester := newTester(func() {
		a.discBotInspectorEnv(d, &d.members[0], &a.roles.list[1], false)
	}, 360, 480)
	inspTester.Frame()
	wantChannel := "Keke · " + m.BotsLarkTaskBadge()
	if !inspTester.HasText(wantChannel) {
		t.Fatalf("inspector missing %q; got: %v", wantChannel, inspTester.Texts())
	}
	if !inspTester.HasText(m.BotsPermReadOnly()) {
		t.Fatalf("inspector should clamp skip to read-only badge %q; got: %v", m.BotsPermReadOnly(), inspTester.Texts())
	}
	if got := discLarkSourceLabel(m, "task"); got != m.BotsLarkTaskBadge() {
		t.Fatalf("discLarkSourceLabel(task): got %q, want %q", got, m.BotsLarkTaskBadge())
	}
	if got := discLarkSourceLabel(m, "group"); got != m.DiscLarkSource() {
		t.Fatalf("discLarkSourceLabel(group): got %q, want %q", got, m.DiscLarkSource())
	}

	// 5. 输入区显示本地协作提示，且不展示群聊同步按钮。
	a.disc.sel = d.key
	a.disc.d = d
	compTester := newTester(func() {
		a.discComposer(d)
	}, 640, 220)
	compTester.Frame()
	if !compTester.HasText(m.DiscLarkTaskLocalHint()) {
		t.Fatalf("composer missing task local hint %q; got: %v", m.DiscLarkTaskLocalHint(), compTester.Texts())
	}
	if compTester.HasText(m.DiscLarkSendLocal()) || compTester.HasText(m.DiscLarkSendGroup()) {
		t.Fatalf("task composer should not render group sync button: %v", compTester.Texts())
	}
}

func TestLarkTaskAgentDoubleClickRegisterAndSwitchBotGuard(t *testing.T) {
	gate := make(chan struct{})
	var regCalls atomic.Int32
	bots := []lark.BotConfig{
		{ID: "lb_keke", Name: "Keke", Profile: "cli_keke", Enabled: true, TaskAgent: &lark.TaskAgentConfig{Enabled: true}},
		{ID: "lb_other", Name: "Other", Profile: "cli_other", Enabled: true},
	}
	a, tt0, _ := discTester(t, map[string]rpc.Handler{
		"lark.task_agent.register": func(_ context.Context, raw json.RawMessage) (any, error) {
			regCalls.Add(1)
			<-gate
			return map[string]any{"botId": "lb_keke", "registered": true}, nil
		},
		"lark.bots.list": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"revision": 2, "bots": bots, "statuses": []lark.BotStatus{}}, nil
		},
		"lark.drafts.list": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"drafts": []lark.UserDraft{}}, nil
		},
		"lark.profiles": func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"profiles": []lark.ProfileInfo{}}, nil
		},
	})
	a.lark = larkUIState{
		loaded:        true,
		loadedAt:      time.Now(),
		selectedBotID: "lb_keke",
		bots:          append([]lark.BotConfig(nil), bots...),
		statuses:      map[string]lark.BotStatus{},
	}

	// 连点两次注册按钮，在首个 RPC 未返回前必须去重为 1 次调用。
	a.registerLarkTaskAgent("lb_keke")
	a.registerLarkTaskAgent("lb_keke")
	time.Sleep(20 * time.Millisecond)
	if got := regCalls.Load(); got != 1 {
		close(gate)
		t.Fatalf("expected double-click register to fire only 1 RPC, got %d", got)
	}
	close(gate)
	for range 30 {
		tt0.Frame()
		if a.lark.taskActing == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 编辑中途切到另一个应用时，内联编辑器必须关闭且不串改下一个应用。
	a.openLarkTaskAgentEditor(a.lark.bots[0])
	if a.lark.taskEditBotID != "lb_keke" {
		t.Fatalf("expected taskEditBotID=lb_keke, got %q", a.lark.taskEditBotID)
	}
	a.openLarkBotEditor(a.lark.bots[1])
	if a.lark.taskEditBotID != "" {
		t.Fatalf("opening bot editor must close task agent editor, got %q", a.lark.taskEditBotID)
	}
}

func TestPreviewLarkTaskAgentUI(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		a.roles.loaded = true
		a.roles.list = []store.Bot{
			{ID: "r_triage", Name: "Works 排查官", Agent: "antigravity", Permission: store.BotPermReadOnly, Color: 0},
			{ID: "r_task", Name: "任务排查官", Agent: "codex", Permission: store.BotPermReadOnly, Color: 3},
		}
		syncOn := true
		a.lark = larkUIState{
			loaded:        true,
			loadedAt:      time.Now(),
			owner:         "ou_bd37ce5c61504b94bbb6499cd7b1b6bf",
			selectedBotID: "lb_keke",
			bots: []lark.BotConfig{
				{
					ID:          "lb_keke",
					Name:        "Keke",
					Profile:     "cli_a945f8f32b38dcd4",
					Enabled:     true,
					TargetBotID: "r_triage",
					WorkspaceID: "w1",
					TaskAgent: &lark.TaskAgentConfig{
						Enabled:           true,
						TargetBotID:       "r_task",
						TrustPolicy:       lark.TaskTrustOwnerOnly,
						MaxPermission:     lark.PermReadOnly,
						SyncSteps:         &syncOn,
						AckComment:        true,
						AllowFileDelivery: true,
						Registered:        true,
					},
				},
			},
			statuses: map[string]lark.BotStatus{
				"lb_keke": {
					ID:             "lb_keke",
					Running:        true,
					MsgReady:       true,
					CardReady:      true,
					TaskReady:      true,
					TaskAgentState: lark.TaskAgentStateReady,
				},
			},
		}
		a.openRolesWindowToLark("lb_keke")
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 860), "task-agent-card-"+suffix+".png")

		// 内联编辑态 + ask 缺专属审批群警示态
		a.openLarkTaskAgentEditor(a.lark.bots[0])
		a.lark.taskDraft.MaxPermission = lark.PermAsk
		a.lark.taskDraft.TrustPolicy = lark.TaskTrustAllowlist
		a.lark.taskDraft.AllowedUsers = []string{"ou_colleague_001"}
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, 920), "task-agent-edit-"+suffix+".png")
	}
}
