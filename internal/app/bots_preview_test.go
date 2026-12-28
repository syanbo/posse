package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/botavatar"
	"posse/internal/client"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

func samplePreviewRoles() []store.Bot {
	return []store.Bot{
		{
			ID:          "role_arch",
			Name:        "架构师",
			Description: "理清需求、拆解方案与边界风险，输出清晰可执行的实施计划。",
			Agent:       "claude",
			Model:       "claude-opus-5-5",
			Effort:      "high",
			Permission:  store.BotPermReadOnly,
			Color:       0,
		},
		{
			ID:          "role_fe",
			Name:        "前端",
			Description: "负责页面布局、交互细节与视觉实现，遵循项目既有设计规范。",
			Agent:       "claude",
			Model:       "claude-opus-5-5",
			Effort:      "medium",
			Permission:  store.BotPermAsk,
			Color:       1,
		},
		{
			ID:          "role_be",
			Name:        "后端",
			Description: "负责数据模型、接口契约、并发安全与核心逻辑实现。",
			Agent:       "codex",
			Model:       "gpt-6.2-sol",
			Effort:      "high",
			Permission:  store.BotPermAsk,
			Color:       2,
		},
		{
			ID:          "role_rev",
			Name:        "审查官",
			Description: "把关代码变更、边界条件与安全隐患，只提审查结论不改文件。",
			Agent:       "codex",
			Model:       "gpt-6.2-sol",
			Effort:      "high",
			Permission:  store.BotPermReadOnly,
			Color:       3,
		},
		{
			ID:                 "role_ops",
			Name:               "Works 排查助手",
			Description:        "优先排查线上报障，只读定位代码与日志。",
			Agent:              "antigravity",
			Model:              "gemini-4-neon",
			Effort:             "medium",
			Permission:         store.BotPermReadOnly,
			Color:              5,
			DefaultWorkspaceID: "w1",
		},
		{
			ID:          "role_idea",
			Name:        "点子王",
			Description: "发散产品与交互思路，输出差异化备选方案。",
			Agent:       "antigravity",
			Model:       "gemini-4-neon",
			Effort:      "medium",
			Permission:  store.BotPermSkip,
			Color:       4,
		},
	}
}

func installPreviewRoleAvatar(t *testing.T, a *app, bg, fg color.NRGBA) string {
	t.Helper()
	if a.home == "" {
		a.home = t.TempDir()
	}
	const s = 96
	img := image.NewNRGBA(image.Rect(0, 0, s, s))
	cx, cy := float64(s)/2, float64(s)/2
	for y := range s {
		for x := range s {
			dx, dy := float64(x)+0.5-cx, float64(y)+0.5-cy
			d2 := dx*dx + dy*dy
			switch {
			case d2 <= 22*22:
				img.SetNRGBA(x, y, fg)
			case d2 <= 36*36:
				img.SetNRGBA(x, y, bg)
			default:
				img.SetNRGBA(x, y, color.NRGBA{A: 0})
			}
		}
	}
	data, err := botavatar.NormalizeImage(img)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := botavatar.Save(a.home, data)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func newRolesPreviewTesterSize(a *app, dark bool, w, h int) *ui.Tester {
	tt := newTester(a.rolesWindowView, w, h)
	tt.SetDark(dark)
	tt.SetLocale("zh-Hans")
	tt.Frame()
	return tt
}

func TestRolesWindowMasterDetailAndTabs(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	// 负数 Color 渲染不应 panic
	a.roles.list[0].Color = -3
	a.roles.repoLoaded = true
	a.roles.repoWSID = "w1"
	a.roles.repoRoles = []roleDiscovered{
		{
			SourceKind: "claude",
			SourcePath: ".claude/agents/reviewer.md",
			Role: store.Bot{
				Name:        "Repo Reviewer",
				Description: "仓库内置审查助手",
				Agent:       "claude",
				Permission:  store.BotPermReadOnly,
			},
			Soul: "# Repo Reviewer\nReview pull requests strictly.",
		},
	}

	a.openRolesWindow()
	if !a.rolesWindowOpen() {
		t.Fatal("expected roles window to be marked open")
	}
	if a.selected != "w1" {
		t.Fatalf("opening roles window changed main window workspace selection to %q", a.selected)
	}

	tt := newRolesPreviewTesterSize(a, false, rolesWindowWidth, rolesWindowHeight)
	if !tt.HasText("架构师") || !tt.HasText("审查官") || !tt.HasText("SOUL.md") || !tt.HasText("MEMORY.md") {
		t.Fatal("roles window did not render master-detail list and SOUL/MEMORY tabs")
	}
	if a.rolesWin.selectedBotID != "role_arch" {
		t.Fatalf("default selected role = %q, want role_arch", a.rolesWin.selectedBotID)
	}

	// 切换选中角色
	if err := tt.Click("审查官"); err != nil {
		t.Fatalf("click role_rev: %v", err)
	}
	tt.Frame()
	if a.rolesWin.selectedBotID != "role_rev" || a.roles.form.name != "审查官" {
		t.Fatalf("after clicking role_rev: selected=%q form.name=%q", a.rolesWin.selectedBotID, a.roles.form.name)
	}

	// 点击顶栏唯一主按钮「新建机器人」直接进入草稿编辑态
	if err := tt.Click("新建机器人"); err != nil {
		t.Fatalf("click new bot: %v", err)
	}
	tt.Frame()
	if a.rolesWin.selectedBotID != roleDraftID || !tt.HasText("草稿") {
		t.Fatalf("expected new bot draft state, got selected=%q", a.rolesWin.selectedBotID)
	}

	// 切换到「飞书应用」与「仓库发现」Tab
	a.lark.loaded = true
	a.lark.bots = []lark.BotConfig{{ID: "lbot_1", Name: "主飞书应用", Profile: "default", Enabled: true, TargetBotID: "role_arch"}}
	a.rolesWin.tab = 1
	a.ensureRolesSelection()
	a.markDirty()
	tt.Frame()
	if !tt.HasText("主飞书应用") || !tt.HasText("群分身") {
		t.Fatal("lark apps tab did not render master-detail and group routes")
	}

	a.rolesWin.tab = 2
	a.ensureRolesSelection()
	a.markDirty()
	tt.Frame()
	if !tt.HasText("Repo Reviewer") || !tt.HasText(".claude/agents/reviewer.md") {
		t.Fatal("repo tab did not render discovered repo role")
	}
}

func TestRolesWindowDirtyGuardAndLegacySoulMigration(t *testing.T) {
	srv := rpc.NewServer()
	srv.Handle("bot.detail", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &p)
		return map[string]any{
			"role":   store.Bot{ID: p.ID, Name: "旧版架构师", Description: "第一行简介\n\n## 工作准则\n1. 先看调用链"},
			"soul":   "",
			"memory": "- 项目使用 Go 1.27",
			"usage": map[string]any{
				"botId": p.ID,
				"discussions": []store.BotDiscussionUsage{
					{Key: "d1", Title: "支付链路讨论", Status: "active"},
				},
				"deleteBlockedBy": []string{"飞书机器人：告警机器人"},
			},
		}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.roles.loaded = true
	a.roles.list = []store.Bot{
		{
			ID:          "role_legacy",
			Name:        "旧版架构师",
			Description: "第一行简介\n\n## 工作准则\n1. 先看调用链",
			Agent:       "claude",
			Permission:  store.BotPermReadOnly,
		},
		{
			ID:          "role_other",
			Name:        "前端",
			Description: "负责页面交互",
			Agent:       "claude",
			Permission:  store.BotPermAsk,
		},
	}

	a.openRolesWindow()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if a.roles.form.soulLoaded {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.roles.form.soulLoaded {
		t.Fatal("role.detail did not finish loading")
	}
	// 旧多行 Description 应自动拆入 SOUL.md 并仅保留首行简介
	if !a.roles.form.legacyMigrated {
		t.Fatal("expected legacy multiline description to trigger legacyMigrated notice")
	}
	if a.roles.form.desc != "第一行简介" {
		t.Fatalf("migrated desc = %q, want %q", a.roles.form.desc, "第一行简介")
	}
	if !strings.Contains(a.roles.form.soul, "## 工作准则") {
		t.Fatalf("migrated soul = %q, want legacy body", a.roles.form.soul)
	}

	tt := newRolesPreviewTesterSize(a, false, rolesWindowWidth, rolesWindowHeight)
	if !tt.HasText("支付链路讨论") {
		t.Fatal("expected role.usage discussion chip to render")
	}

	// 改脏表单后切换角色必须弹出放弃/继续编辑确认框，不直接丢改动
	a.roles.form.name = "旧版架构师-已修改"
	if !a.rolesFormHasUnsaved() {
		t.Fatal("expected dirty role form")
	}
	switched := false
	a.guardRolesWindowLeave(func() { switched = true })
	if switched || !a.rolesWin.confirming {
		t.Fatalf("expected dirty guard confirm dialog, switched=%v confirming=%v", switched, a.rolesWin.confirming)
	}

	// 删除被飞书引用的角色时，应弹出阻断提示而不是直接发起删除
	a.rolesWin.confirming = false
	a.confirmDeleteRoleInWindow(locales.In("zh-Hans"), a.roles.list[0].ID, a.roles.list[0].Name)
	if !a.rolesWin.confirming || a.rolesWin.confirmDo != nil {
		t.Fatalf("expected delete blocker dialog with nil confirmDo, confirming=%v confirmDo=%v", a.rolesWin.confirming, a.rolesWin.confirmDo != nil)
	}
	tt.Frame()
	if !tt.HasText("飞书机器人：告警机器人") {
		t.Fatal("delete blocker dialog did not show blocking reason")
	}
}

func TestRolesEditorPreservesAllowlistsAndSavesSoulAndGrokModel(t *testing.T) {
	var mu sync.Mutex
	var savedParams map[string]any
	srv := rpc.NewServer()
	srv.Handle("bot.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedParams = m
		mu.Unlock()
		return store.Bot{ID: "role_ops", Name: "Ops"}, nil
	})
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []store.Bot{}}, nil
	})
	srv.Handle("bot.detail", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"role": store.Bot{ID: "role_ops", Name: "Ops"}, "usage": roleUsageSnapshot{BotID: "role_ops"}}, nil
	})
	sock := startAppTestRPC(t, srv)
	waitSaved := func() map[string]any {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			got := savedParams
			mu.Unlock()
			if got != nil {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	waitIdle := func() bool {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if !a.roles.form.busy {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	a.modelCatalogs = map[string]agent.ModelList{
		"grok": {
			Agent:  "grok",
			Source: "cache",
			Models: []agent.ModelOption{
				{
					ID:           "gpt-5.4",
					Label:        "GPT 5.4",
					Efforts:      []string{"medium", "high"},
					SupportsFast: true,
				},
			},
		},
	}

	// 1. 编辑含只读白名单的空 Agent 角色：空 Agent 必须保留，白名单不能被静默清空，SOUL/MEMORY 一并随 role.save 提交
	existing := store.Bot{
		ID:                "role_ops",
		Name:              "Ops",
		Description:       "只读排查",
		Permission:        store.BotPermReadOnly,
		ReadOnlyHosts:     []string{"api.example.com"},
		TrustedScripts:    []string{"scripts/diag.sh"},
		AllowedMCPServers: []string{"analytics-lab"},
	}
	a.populateRoleForm(&existing)
	a.roles.form.soul = "# Ops\nAlways cite log lines."
	a.roles.form.soulDirty = true
	a.roles.form.memory = "- prod cluster is cn-east"
	a.roles.form.memoryDirty = true
	a.saveRoleForm()
	got := waitSaved()
	if got == nil {
		t.Fatal("role.save was not called")
	}
	if !waitIdle() {
		t.Fatal("role form did not finish saving")
	}
	if got["agent"] != "" {
		t.Fatalf("empty agent was overwritten with %v", got["agent"])
	}
	if got["soul"] != "# Ops\nAlways cite log lines." {
		t.Fatalf("soul = %v, want saved soul", got["soul"])
	}
	if got["memory"] != "- prod cluster is cn-east" {
		t.Fatalf("memory = %v, want saved memory", got["memory"])
	}
	hosts, _ := got["readOnlyHosts"].([]any)
	if len(hosts) != 1 || hosts[0] != "api.example.com" {
		t.Fatalf("readOnlyHosts = %#v, want [api.example.com]", got["readOnlyHosts"])
	}
	scripts, _ := got["trustedScripts"].([]any)
	if len(scripts) != 1 || scripts[0] != "scripts/diag.sh" {
		t.Fatalf("trustedScripts = %#v, want [scripts/diag.sh]", got["trustedScripts"])
	}
	mcps, _ := got["allowedMcpServers"].([]any)
	if len(mcps) != 1 || mcps[0] != "analytics-lab" {
		t.Fatalf("allowedMcpServers = %#v, want [analytics-lab]", got["allowedMcpServers"])
	}

	// 2. Grok 角色不得保存为 readonly，应降级为 ask 且保留 model/effort
	mu.Lock()
	savedParams = nil
	mu.Unlock()
	a.startNewRoleDraftInWindow()
	a.roles.form.name = "Grok 助手"
	a.roles.form.agent = "grok"
	a.roles.form.model = "gpt-5.4"
	a.roles.form.effort = "high"
	a.roles.form.modelDirty = true
	a.roles.form.permIdx = 0 // 即使外部误置为 readonly，保存时也要降级为 ask
	a.saveRoleForm()
	got = waitSaved()
	if got == nil {
		t.Fatal("second role.save was not called")
	}
	if got["agent"] != "grok" || got["model"] != "gpt-5.4" || got["effort"] != "high" {
		t.Fatalf("grok saved payload = %#v, want agent=grok model=gpt-5.4 effort=high", got)
	}
	if got["permission"] != store.BotPermAsk {
		t.Fatalf("grok permission = %v, want %q", got["permission"], store.BotPermAsk)
	}
}

func TestRolesEditorAvatarSaveRemoveAndSVG(t *testing.T) {
	var mu sync.Mutex
	var savedParams map[string]any
	srv := rpc.NewServer()
	srv.Handle("bot.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedParams = m
		mu.Unlock()
		return store.Bot{ID: "role_arch", Name: "架构师", Avatar: "abc"}, nil
	})
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []store.Bot{}}, nil
	})
	srv.Handle("bot.detail", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"role": store.Bot{ID: "role_arch", Name: "架构师"}, "usage": roleUsageSnapshot{BotID: "role_arch"}}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.home = t.TempDir()

	// 1. 准备 PNG 图像并提交，确认 avatarData 随 role.save 发出
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.NRGBA{R: 0x3b, G: 0x82, B: 0xf6, A: 0xff})
		}
	}
	norm, err := botavatar.NormalizeImage(img)
	if err != nil || len(norm) == 0 {
		t.Fatalf("NormalizeImage: %v", err)
	}
	sha, err := botavatar.Save(a.home, norm)
	if err != nil || sha == "" {
		t.Fatalf("botavatar.Save: %v", err)
	}

	existing := samplePreviewRoles()[0]
	a.populateRoleForm(&existing)
	a.roles.form.avatarData = norm
	a.saveRoleForm()
	var gotAvatarSave map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		mu.Lock()
		got := savedParams
		mu.Unlock()
		if got != nil {
			gotAvatarSave = got
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotAvatarSave == nil {
		t.Fatal("timed out waiting for role.save with avatarData")
	}
	if gotAvatarSave["avatarData"] == nil || gotAvatarSave["avatarData"] == "" {
		t.Fatalf("expected non-empty avatarData in save payload, got %#v", gotAvatarSave)
	}

	// 2. 移除头像标志应随 role.save 发出 avatarRemove=true
	mu.Lock()
	savedParams = nil
	mu.Unlock()
	existing.Avatar = sha
	a.populateRoleForm(&existing)
	a.roles.form.avatarRemove = true
	a.saveRoleForm()
	var gotAvatarRemove map[string]any
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		mu.Lock()
		got := savedParams
		mu.Unlock()
		if got != nil {
			gotAvatarRemove = got
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotAvatarRemove == nil {
		t.Fatal("timed out waiting for role.save with avatarRemove")
	}
	if gotAvatarRemove["avatarRemove"] != true {
		t.Fatalf("expected avatarRemove=true, got %#v", gotAvatarRemove)
	}

	// 3. 确认合法 SVG 头像可通过 readAvatarImage 栅格化
	svgPath := filepath.Join(t.TempDir(), "avatar.svg")
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><circle cx="32" cy="32" r="28" fill="#10b981"/></svg>`)
	if err := os.WriteFile(svgPath, svgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	buf, err := normalizeRoleAvatarFile(svgPath)
	if err != nil || len(buf) == 0 {
		t.Fatalf("normalizeRoleAvatarFile(svg): err=%v len=%d", err, len(buf))
	}
	decoded, err := ui.DecodeBitmap(buf)
	if err != nil || decoded == nil {
		t.Fatalf("ui.DecodeBitmap(svg png): err=%v", err)
	}
	if !bytes.HasPrefix(buf, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatal("expected normalized PNG bytes for SVG role avatar")
	}
}

func TestLightweightRolePickersAcrossCallSites(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()

	// 1. 飞书应用绑定接待机器人：在 Bots 窗口飞书应用 Tab 原地弹出轻量 popMenu，点击即选即关
	a.lark.loaded = true
	a.lark.bots = []lark.BotConfig{{ID: "b1", Name: "值班应用"}}
	a.openRolesWindowToLark("b1")
	a.lark.editing = true
	a.lark.draft = lark.BotConfig{ID: "b1", Name: "值班应用"}
	ttLark := newRolesPreviewTesterSize(a, false, rolesWindowWidth, rolesWindowHeight)
	if err := ttLark.Click("未绑定机器人（自定义）"); err != nil {
		t.Fatalf("click lark roleSelectButton: %v", err)
	}
	ttLark.Frame()
	if !ttLark.HasText("架构师") || !ttLark.HasText(locales.In("zh-Hans").BotsManageMenu()) {
		t.Fatal("lark roleSelectButton did not open lightweight popover menu")
	}
	if err := ttLark.Click("架构师"); err != nil {
		t.Fatalf("choose role in lark menu: %v", err)
	}
	ttLark.Frame()
	if a.lark.draft.TargetBotID != "role_arch" {
		t.Fatalf("lark draft BotID = %q, want role_arch", a.lark.draft.TargetBotID)
	}

	// 2. 定时任务弹框中的轻量角色选择：打开菜单后选角色，且菜单开启时 Escape 不误关外层弹框
	a.sched.editing = true
	a.sched.fWorkspace = a.workspaceLabel(locales.In("zh-Hans"), a.workspaces[0])
	ttMain := newPreviewTesterSize(a, false, 1180, 760)
	if err := ttMain.Click(locales.In("zh-Hans").SchedRoleNone()); err != nil {
		t.Fatalf("click schedule roleSelectButton: %v", err)
	}
	ttMain.Frame()
	if err := ttMain.Click("前端"); err != nil {
		t.Fatalf("select role in schedule popover: %v", err)
	}
	ttMain.Frame()
	if a.sched.fBotID != "role_fe" || a.sched.fAgent != "claude" || !a.sched.editing {
		t.Fatalf("after selecting schedule role: fBotID=%q fAgent=%q editing=%v", a.sched.fBotID, a.sched.fAgent, a.sched.editing)
	}

	// 4. 群聊接收人紧凑多选 popover（roleMultiPickerDialog）
	a.sched.editing = false
	var picked []string
	a.openRoleMultiPicker("选择接收角色", []string{"role_arch"}, 2, func(ids []string) {
		picked = slices.Clone(ids)
	})
	ttMain.Frame()
	if !ttMain.HasText("选择接收角色") || !ttMain.HasText("审查官") {
		t.Fatal("roleMultiPickerDialog did not render")
	}
	if err := ttMain.Click("审查官"); err != nil {
		t.Fatalf("toggle role_rev in multi picker: %v", err)
	}
	ttMain.Frame()
	if err := ttMain.Click(locales.In("zh-Hans").BotsModalConfirm()); err != nil {
		t.Fatalf("confirm multi picker: %v", err)
	}
	ttMain.Frame()
	if !slices.Equal(picked, []string{"role_arch", "role_rev"}) {
		t.Fatalf("multi picker result = %v, want [role_arch role_rev]", picked)
	}
}

func TestRolesP1AIGenerateAndRepoImport(t *testing.T) {
	srv := rpc.NewServer()
	srv.Handle("bot.generate", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"role": store.Bot{
				Name:        "安全审查官",
				Description: "负责代码与权限边界审查",
				Agent:       "claude",
				Permission:  store.BotPermReadOnly,
				Color:       3,
			},
			"soul": "# 安全审查官\n重点核查越权、注入与敏感凭证泄露。",
		}, nil
	})
	srv.Handle("bot.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		if p["soul"] != "# Repo Reviewer\nStrict." {
			t.Errorf("importRepoRole did not forward soul, got %v", p["soul"])
		}
		return store.Bot{
			ID:          "role_imported",
			Name:        "Repo Reviewer",
			Description: "仓库内置审查助手",
			Agent:       "claude",
			Permission:  store.BotPermReadOnly,
		}, nil
	})
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"roles": []store.Bot{{ID: "role_imported", Name: "Repo Reviewer", Permission: store.BotPermReadOnly}},
		}, nil
	})
	srv.Handle("bot.detail", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"role":  store.Bot{ID: "role_imported", Name: "Repo Reviewer"},
			"soul":  "# Repo Reviewer\nStrict.",
			"usage": roleUsageSnapshot{BotID: "role_imported"},
		}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.openRolesWindow()
	a.startNewRoleDraftInWindow()
	a.roles.form.aiPrompt = "一个只读安全审查官"
	a.generateRoleFromPrompt(locales.In("zh-Hans"), "zh-Hans")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.roles.form.aiBusy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.roles.form.name != "安全审查官" || !strings.Contains(a.roles.form.soul, "越权") || !a.roles.form.soulDirty {
		t.Fatalf("AI generate did not populate form + soul: name=%q soul=%q dirty=%v", a.roles.form.name, a.roles.form.soul, a.roles.form.soulDirty)
	}

	// 导入仓库角色后自动切回「角色」Tab 并选中新导入角色
	a.rolesWin.tab = 2
	a.importRepoRole(locales.In("zh-Hans"), roleDiscovered{
		SourceKind: "claude",
		SourcePath: ".claude/agents/reviewer.md",
		Role: store.Bot{
			Name:        "Repo Reviewer",
			Description: "仓库内置审查助手",
			Agent:       "claude",
			Permission:  store.BotPermReadOnly,
		},
		Soul: "# Repo Reviewer\nStrict.",
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.roles.busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.rolesWin.tab != 0 || a.rolesWin.selectedBotID != "role_imported" {
		t.Fatalf("after importRepoRole: tab=%d selected=%q", a.rolesWin.tab, a.rolesWin.selectedBotID)
	}
}

func TestRolesDocPathOpensFolderAndTwoSectionSoulTemplate(t *testing.T) {
	zhTpl := locales.In("zh-Hans").BotsSoulTemplateBody("架构师")
	if !strings.Contains(zhTpl, "## 身份与风格") || !strings.Contains(zhTpl, "## 工作规则") {
		t.Fatalf("zh SOUL template missing 2-section headings: %q", zhTpl)
	}
	enTpl := locales.In("en").BotsSoulTemplateBody("Architect")
	if !strings.Contains(enTpl, "## Identity & Style") || !strings.Contains(enTpl, "## Working Rules") {
		t.Fatalf("en SOUL template missing 2-section headings: %q", enTpl)
	}

	a := previewApp(t)
	a.home = t.TempDir()
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	a.openRolesWindow()

	var opened string
	origOpen := openRoleDirPath
	openRoleDirPath = func(path string) error {
		opened = path
		return nil
	}
	t.Cleanup(func() { openRoleDirPath = origOpen })

	// 路径遍历 ID 必须被拒绝
	a.openRoleDir("../escape")
	if opened != "" {
		t.Fatalf("expected traversal roleID to be rejected, opened %q", opened)
	}

	a.openRoleDir("role_arch")
	wantDir := filepath.Join(a.home, "bots", "role_arch")
	if opened != wantDir {
		t.Fatalf("opened = %q, want %q", opened, wantDir)
	}
	if st, err := os.Stat(wantDir); err != nil || !st.IsDir() {
		t.Fatalf("expected role dir to exist after openRoleDir: err=%v", err)
	}
}

func TestRolesInitialLoadRetriesAfterFailure(t *testing.T) {
	var botCalls atomic.Int32
	var larkCalls atomic.Int32
	srv := rpc.NewServer()
	srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		if botCalls.Add(1) == 1 {
			return nil, errors.New("daemon restarting")
		}
		return map[string]any{"bots": samplePreviewRoles()}, nil
	})
	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		if larkCalls.Add(1) == 1 {
			return nil, errors.New("daemon restarting")
		}
		return map[string]any{
			"revision": int64(1),
			"bots":     []lark.BotConfig{{ID: "lb1", Name: "研发助手", Enabled: true}},
		}, nil
	})
	srv.Handle("lark.profiles", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.loaded = true
	a.c = &client.Client{Socket: sock}

	waitDone := func(check func() bool, desc string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if check() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	// 首次加载失败：loaded 必须保持 false 且进入退避窗口
	a.ensureRolesLoaded()
	a.ensureLarkLoaded()
	waitDone(func() bool { return !a.roles.loading && !a.lark.loading && a.roles.err != "" && a.lark.err != "" }, "initial failure callbacks")

	if a.roles.loaded {
		t.Fatal("roles.loaded must remain false after failed initial load")
	}
	if a.lark.loaded {
		t.Fatal("lark.loaded must remain false after failed initial load")
	}
	if a.rolesRetryWait() <= 0 {
		t.Fatal("expected positive rolesRetryWait after failed initial load")
	}
	if a.larkRetryWait() <= 0 {
		t.Fatal("expected positive larkRetryWait after failed initial load")
	}

	// 退避窗口内再次调用不应立即重发 RPC
	a.ensureRolesLoaded()
	a.ensureLarkLoaded()
	if botCalls.Load() != 1 || larkCalls.Load() != 1 {
		t.Fatalf("unexpected immediate retry during backoff: botCalls=%d larkCalls=%d", botCalls.Load(), larkCalls.Load())
	}

	// 退避到期后自动重试应恢复完整数据
	a.roles.retryAfter = time.Now().Add(-time.Millisecond)
	a.lark.retryAfter = time.Now().Add(-time.Millisecond)
	a.ensureRolesLoaded()
	a.ensureLarkLoaded()
	waitDone(func() bool { return a.roles.loaded && a.lark.loaded }, "retry recovery")

	if len(a.roles.list) == 0 {
		t.Fatal("expected roles.list populated after retry")
	}
	if len(a.lark.bots) != 1 || a.lark.bots[0].ID != "lb1" {
		t.Fatalf("expected lark.bots populated after retry, got %+v", a.lark.bots)
	}
	if a.roles.err != "" || a.lark.err != "" {
		t.Fatalf("expected errors cleared after retry, got roles=%q lark=%q", a.roles.err, a.lark.err)
	}
}

func TestPreviewRoles(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		a.selected = "w1"
		a.roles.loaded = true
		a.roles.list = samplePreviewRoles()
		a.rolesWin.usage = roleUsageSnapshot{
			BotID: "role_arch",
			Discussions: []store.BotDiscussionUsage{
				{Key: "d1", Title: "支付链路重构", Status: "active"},
				{Key: "d2", Title: "线上 502 排查", Status: "archived"},
				{Key: "d3", Title: "网关限流复盘", Status: "archived"},
			},
			LarkBots: []roleLarkUsageItem{
				{BotID: "lb1", BotName: "Keke", Label: "Keke / 报障排查"},
			},
		}
		a.openRolesWindow()
		a.roles.form.soul = "# 架构师\n\n## 工作准则\n1. 先梳理真实调用链与边界风险。\n2. 输出可执行、最小改动的分阶段计划。"
		a.roles.form.soulLoaded = true
		a.roles.form.savedSnap = snapshotRoleForm(&a.roles.form)
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, rolesWindowHeight), "roles-window-"+suffix+".png")

		a.startNewRoleDraftInWindow()
		savePNG(t, newRolesPreviewTesterSize(a, dark, rolesWindowWidth, rolesWindowHeight), "roles-window-draft-"+suffix+".png")
	}
}

// TestRolesWindowNameStaysInSyncAcrossDiscardDetailAndReload 覆盖机器人详情与左侧列表名称失步的 3 条路径：
// 1. 修改名字后切 Tab/关闭点「放弃」，返回机器人 Tab 不应残留旧输入也不应丢失 savedSnap；
// 2. bot.detail 异步返回前已开始改名，detail 返回不能把未保存改名吞成已保存态；
// 3. bot.list 外部刷新带来新名字时，未脏表单同步更新，已脏表单不覆盖用户编辑。
func TestRolesWindowNameStaysInSyncAcrossDiscardDetailAndReload(t *testing.T) {
	t.Run("DiscardResetsFormAndKeepsSaveWorking", func(t *testing.T) {
		a := previewApp(t)
		a.roles.loaded = true
		a.roles.list = []store.Bot{{ID: "role_feishu", Name: "飞书机器人", Agent: "antigravity", Permission: store.BotPermReadOnly}}
		a.openRolesWindow()

		tt := newRolesPreviewTesterSize(a, false, rolesWindowWidth, rolesWindowHeight)
		a.roles.form.name = "我的飞书"
		a.rolesWin.bumpForm()
		tt.Frame()
		if !a.rolesFormHasUnsaved() {
			t.Fatal("expected form to be marked unsaved after renaming")
		}

		// 切到飞书 Tab 触发未保存拦截，点击「放弃」后切回机器人 Tab
		if err := tt.Click("飞书 (0)"); err != nil {
			t.Fatalf("click lark tab: %v", err)
		}
		settle(tt)
		if !a.rolesWin.confirming {
			t.Fatal("expected discard confirmation dialog when leaving dirty role form")
		}
		if err := tt.Click(locales.In("zh-Hans").BotsDiscardVerb()); err != nil {
			t.Fatalf("click discard button: %v", err)
		}
		settle(tt)
		if err := tt.Click("机器人 (1)"); err != nil {
			t.Fatalf("click back to roles tab: %v", err)
		}
		settle(tt)

		if a.roles.form.name != "飞书机器人" {
			t.Fatalf("form.name after discard = %q, want %q", a.roles.form.name, "飞书机器人")
		}
		if a.rolesFormHasUnsaved() {
			t.Fatal("expected clean form after discarding edits")
		}
		if tt.HasText("我的飞书") {
			t.Fatalf("stale discarded name still rendered: texts=%v", tt.Texts())
		}

		// 再次编辑时，savedSnap 必须仍然有效，「保存」按钮必须重新出现
		a.roles.form.name = "我的飞书"
		a.rolesWin.bumpForm()
		tt.Frame()
		if !a.rolesFormHasUnsaved() {
			t.Fatal("expected form to detect unsaved changes again after discard")
		}
		if !tt.HasText(locales.In("zh-Hans").CommonSave()) {
			t.Fatalf("expected save button visible after re-editing, texts=%v", tt.Texts())
		}
	})

	t.Run("DetailLoadDoesNotSwallowInFlightEdit", func(t *testing.T) {
		release := make(chan struct{})
		srv := rpc.NewServer()
		srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"bots": []store.Bot{{ID: "role_feishu", Name: "飞书机器人", Agent: "antigravity", Permission: store.BotPermReadOnly}}}, nil
		})
		srv.Handle("bot.detail", func(_ context.Context, _ json.RawMessage) (any, error) {
			<-release
			return map[string]any{
				"role":   store.Bot{ID: "role_feishu", Name: "飞书机器人", Agent: "antigravity", Permission: store.BotPermReadOnly},
				"soul":   "# 飞书机器人",
				"memory": "- 记住项目",
				"usage":  roleUsageSnapshot{BotID: "role_feishu"},
			}, nil
		})
		sock := startAppTestRPC(t, srv)

		a := previewApp(t)
		a.c = &client.Client{Socket: sock}
		a.roles.loaded = true
		a.roles.list = []store.Bot{{ID: "role_feishu", Name: "飞书机器人", Agent: "antigravity", Permission: store.BotPermReadOnly}}
		a.openRolesWindow()

		// detail 返回前用户已改名
		a.roles.form.name = "我的飞书"
		if !a.rolesFormHasUnsaved() {
			t.Fatal("expected dirty form before detail finishes")
		}
		close(release)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if a.roles.form.soulLoaded {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !a.roles.form.soulLoaded {
			t.Fatal("bot.detail did not finish")
		}
		if !a.rolesFormHasUnsaved() {
			t.Fatal("bot.detail completion swallowed unsaved name edit")
		}
		if a.roles.form.soul != "# 飞书机器人" || a.roles.form.memory != "- 记住项目" {
			t.Fatalf("unexpected docs after detail load: soul=%q memory=%q", a.roles.form.soul, a.roles.form.memory)
		}
		// 用户把名字改回原值后应自动恢复干净态
		a.roles.form.name = "飞书机器人"
		if a.rolesFormHasUnsaved() {
			t.Fatal("expected clean form after reverting name back to saved value")
		}
	})

	t.Run("ListReloadSyncsCleanFormOnly", func(t *testing.T) {
		var mu sync.Mutex
		currentName := "我的飞书"
		srv := rpc.NewServer()
		srv.Handle("bot.list", func(_ context.Context, _ json.RawMessage) (any, error) {
			mu.Lock()
			name := currentName
			mu.Unlock()
			return map[string]any{"bots": []store.Bot{{ID: "role_feishu", Name: name, Agent: "antigravity", Permission: store.BotPermReadOnly}}}, nil
		})
		srv.Handle("bot.detail", func(_ context.Context, _ json.RawMessage) (any, error) {
			mu.Lock()
			name := currentName
			mu.Unlock()
			return map[string]any{
				"role":  store.Bot{ID: "role_feishu", Name: name, Agent: "antigravity", Permission: store.BotPermReadOnly},
				"usage": roleUsageSnapshot{BotID: "role_feishu"},
			}, nil
		})
		sock := startAppTestRPC(t, srv)

		a := previewApp(t)
		a.c = &client.Client{Socket: sock}
		a.roles.loaded = true
		a.roles.list = []store.Bot{{ID: "role_feishu", Name: "我的飞书", Agent: "antigravity", Permission: store.BotPermReadOnly}}
		a.openRolesWindow()
		for range 50 {
			a.runPending()
			if !a.roles.loading && a.roles.form.soulLoaded {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// 1) 表单干净时，后端列表名称变化应同步到右侧表单
		mu.Lock()
		currentName = "飞书机器人"
		mu.Unlock()
		a.loadRoles()
		for range 50 {
			a.runPending()
			if !a.roles.loading && a.roles.form.name == "飞书机器人" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if a.roles.form.name != "飞书机器人" {
			t.Fatalf("clean form did not sync from reloaded bot.list: got %q, want %q", a.roles.form.name, "飞书机器人")
		}

		// 2) 表单有未保存编辑时，外部列表刷新不能覆盖用户输入
		a.roles.form.name = "用户编辑中"
		mu.Lock()
		currentName = "服务端再改名"
		mu.Unlock()
		a.loadRoles()
		for range 50 {
			a.runPending()
			if !a.roles.loading && len(a.roles.list) == 1 && a.roles.list[0].Name == "服务端再改名" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if a.roles.form.name != "用户编辑中" || !a.rolesFormHasUnsaved() {
			t.Fatalf("dirty form was clobbered by bot.list reload: name=%q dirty=%v", a.roles.form.name, a.rolesFormHasUnsaved())
		}
	})
}

func TestRolesUsageArchivedSection(t *testing.T) {
	a := previewApp(t)
	a.roles.loaded = true
	a.roles.list = []store.Bot{{ID: "role_arch", Name: "猎荒者·马克", Agent: "antigravity", Permission: store.BotPermReadOnly}}
	a.rolesWin.usage = roleUsageSnapshot{
		BotID: "role_arch",
		Discussions: []store.BotDiscussionUsage{
			{Key: "d1", Title: "活跃报障", Status: "active"},
			{Key: "d2", Title: "历史排查 A", Status: "archived"},
			{Key: "d3", Title: "历史排查 B", Status: "archived"},
		},
		LarkBots: []roleLarkUsageItem{
			{BotID: "lb1", BotName: "Keke", Label: "Keke / 报障排查"},
		},
	}
	a.openRolesWindow()

	tt := newRolesPreviewTesterSize(a, true, rolesWindowWidth, rolesWindowHeight)
	tt.Frame()

	toggleLabel := locales.In("zh-Hans").BotsUsageArchivedChats(2)
	if !tt.HasText("活跃报障") || !tt.HasText(toggleLabel) || !tt.HasText("历史排查 A") || !tt.HasText("历史排查 B") {
		t.Fatalf("expected active and archived discussions visible initially, texts=%v", tt.Texts())
	}

	// 折叠已归档区：归档芯片隐藏，活跃芯片与折叠标题仍保留
	if err := tt.Click(toggleLabel); err != nil {
		t.Fatalf("collapse archived toggle: %v", err)
	}
	settle(tt)
	if !a.rolesWin.usageArchivedCollapsed {
		t.Fatal("expected usageArchivedCollapsed=true after first click")
	}
	if tt.HasText("历史排查 A") || tt.HasText("历史排查 B") {
		t.Fatalf("archived chips should hide when collapsed, texts=%v", tt.Texts())
	}
	if !tt.HasText("活跃报障") || !tt.HasText(toggleLabel) {
		t.Fatalf("active chip and toggle should stay visible when collapsed, texts=%v", tt.Texts())
	}

	// 再次点击展开并点击已归档芯片，应只读打开对应讨论
	if err := tt.Click(toggleLabel); err != nil {
		t.Fatalf("expand archived toggle: %v", err)
	}
	settle(tt)
	if !tt.HasText("历史排查 A") {
		t.Fatalf("archived chips should reappear after expand, texts=%v", tt.Texts())
	}
	if err := tt.Click("历史排查 A"); err != nil {
		t.Fatalf("click archived discussion chip: %v", err)
	}
	settle(tt)
	if got := a.activeDiscKey(); got != "d2" {
		t.Fatalf("clicking archived usage chip opened %q, want %q", got, "d2")
	}

	// 仅有已归档对话、无活跃引用时：不显示「暂无引用」，仍展示可折叠已归档区
	a.rolesWin.usage = roleUsageSnapshot{
		BotID: "role_arch",
		Discussions: []store.BotDiscussionUsage{
			{Key: "d9", Title: "纯历史会话", Status: "archived"},
		},
	}
	a.markRolesDirty()
	settle(tt)
	if tt.HasText(locales.In("zh-Hans").BotsUsageEmpty()) {
		t.Fatalf("archived-only usage should not show empty placeholder, texts=%v", tt.Texts())
	}
	if !tt.HasText(locales.In("zh-Hans").BotsUsageArchivedChats(1)) || !tt.HasText("纯历史会话") {
		t.Fatalf("expected archived-only toggle and chip visible, texts=%v", tt.Texts())
	}
}
