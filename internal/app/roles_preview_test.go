package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/lark"
	"posse/internal/roleavatar"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

func samplePreviewRoles() []store.Role {
	return []store.Role{
		{
			ID:          "role_arch",
			Name:        "架构师",
			Description: "理清需求、拆解方案与边界风险，输出清晰可执行的实施计划，不直接改动文件。",
			Agent:       "claude",
			Model:       "claude-opus-5-5",
			Effort:      "high",
			Permission:  store.RolePermReadOnly,
			Color:       0,
		},
		{
			ID:          "role_fe",
			Name:        "前端",
			Description: "负责页面布局、交互细节与视觉实现，遵循项目既有设计规范。",
			Agent:       "claude",
			Model:       "claude-opus-5-5",
			Effort:      "medium",
			Permission:  store.RolePermAsk,
			Color:       1,
		},
		{
			ID:          "role_be",
			Name:        "后端",
			Description: "负责数据模型、接口契约、并发安全与核心逻辑实现，并补齐单元测试。",
			Agent:       "codex",
			Model:       "gpt-6.2-sol",
			Effort:      "high",
			Permission:  store.RolePermAsk,
			Color:       2,
		},
		{
			ID:          "role_rev",
			Name:        "审查官",
			Description: "把关代码变更、边界条件、安全隐患与测试覆盖，只提审查结论不直接改文件。",
			Agent:       "codex",
			Model:       "gpt-6.2-sol",
			Effort:      "high",
			Permission:  store.RolePermReadOnly,
			Color:       3,
		},
		{
			ID:                 "role_ops",
			Name:               "Works 排查助手",
			Description:        "优先排查线上报障，只读定位代码与日志，给出结论与回复话术。",
			Agent:              "antigravity",
			Model:              "gemini-4-neon",
			Effort:             "medium",
			Permission:         store.RolePermReadOnly,
			Color:              5,
			DefaultWorkspaceID: "w1",
		},
		{
			ID:          "role_idea",
			Name:        "点子王",
			Description: "发散产品与交互思路，输出差异化备选方案，不直接改代码。",
			Agent:       "antigravity",
			Model:       "gemini-4-neon",
			Effort:      "medium",
			Permission:  store.RolePermSkip,
			Color:       4,
		},
	}
}

func TestRolesBoardRenderAndModal(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	// 负数 Color 渲染不应 panic
	a.roles.list[0].Color = -3
	a.openRolesManageModal()
	tt := newPreviewTesterSize(a, false, 1180, 760)
	if !tt.HasText("架构师") || !tt.HasText("审查官") || !tt.HasText("只读") {
		t.Fatal("roles modal did not render expected role cards")
	}
	// 角色计数只出现在顶栏一次，不与底栏重复
	countHits := 0
	for _, info := range tt.AccessAll() {
		if info.Name == "6 位角色" {
			countHits++
		}
	}
	if countHits != 1 {
		t.Fatalf("role count appeared %d times in manage modal, want 1", countHits)
	}
	// 非整除列数（3 张卡片排 2 列：2 + 1）时，第二行首卡须与第一行首卡严格左右对齐
	a3 := previewApp(t)
	a3.selected = "w1"
	a3.roles.loaded = true
	a3.roles.list = samplePreviewRoles()[:3]
	a3.openRolesManageModal()
	tt3 := newPreviewTesterSize(a3, false, 1200, 760)
	t0, ok0 := tt3.Find("架构师")
	t2, ok2 := tt3.Find("后端")
	if !ok0 || !ok2 || t0.X != t2.X {
		t.Fatalf("second row left misaligned: row1=%+v(%v) row2=%+v(%v)", t0, ok0, t2, ok2)
	}
	var delXs []float32
	for _, info := range tt3.AccessAll() {
		if info.Name == "删除" {
			delXs = append(delXs, info.Bounds.X)
		}
	}
	if len(delXs) != 3 || delXs[0] != delXs[2] {
		t.Fatalf("second row right edge misaligned: delete button Xs = %v", delXs)
	}
	if err := tt.Click("新建角色"); err != nil {
		t.Fatalf("click new role: %v", err)
	}
	if !a.roles.modal.open || !a.roles.modal.editing || !tt.HasText("权限模式") {
		t.Fatal("role editor view did not open inside modal")
	}
}

func TestRolesEditorPreservesAllowlistsAndSavesGrokModel(t *testing.T) {
	var mu sync.Mutex
	var savedParams map[string]any
	srv := rpc.NewServer()
	srv.Handle("role.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedParams = m
		mu.Unlock()
		return store.Role{ID: "role_ops", Name: "Ops"}, nil
	})
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []store.Role{}}, nil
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

	// 1. 编辑含只读白名单的空 Agent 角色：空 Agent 必须保留，白名单不能被静默清空
	r := store.Role{
		ID:                 "role_ops",
		Name:               "Ops",
		Agent:              "",
		Permission:         store.RolePermReadOnly,
		DefaultWorkspaceID: "w_deleted",
		ReadOnlyHosts:      []string{"sentry.example.com"},
		TrustedScripts:     []string{"/usr/local/bin/diag.sh"},
	}
	a.openRoleEditor(&r)
	if a.roles.form.agent != "" {
		t.Fatalf("empty agent was overwritten to %q", a.roles.form.agent)
	}
	if a.roles.form.wsID != "" {
		t.Fatalf("deleted workspace was not cleared: %q", a.roles.form.wsID)
	}
	a.saveRoleForm()
	got1 := waitSaved()
	if got1 == nil {
		t.Fatal("role.save was not called")
	}
	if !waitIdle() {
		t.Fatal("first save callback did not finish")
	}
	rawHosts, _ := json.Marshal(got1["readOnlyHosts"])
	var gotHosts []string
	_ = json.Unmarshal(rawHosts, &gotHosts)
	if !slices.Equal(gotHosts, []string{"sentry.example.com"}) {
		t.Fatalf("readOnlyHosts lost on save: %v", got1["readOnlyHosts"])
	}

	// 2. 选择 Grok 模型 + high 档位时，保存必须透传 model 与 effort
	mu.Lock()
	savedParams = nil
	mu.Unlock()
	a.openRoleEditor(&r)
	a.roles.form.agent = "grok"
	a.roles.form.model = "gpt-5.4"
	a.roles.form.effort = "high"
	a.roles.form.modelDirty = true
	a.saveRoleForm()
	got2 := waitSaved()
	if got2 == nil {
		t.Fatal("second role.save was not called")
	}
	if !waitIdle() {
		t.Fatal("second save callback did not finish")
	}
	if got2["model"] != "gpt-5.4" || got2["effort"] != "high" {
		t.Fatalf("grok model/effort not saved: model=%v effort=%v", got2["model"], got2["effort"])
	}
}

func TestRolesEmptyAndErrorStates(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.err = "boom"
	a.openRolesManageModal()
	tt := newPreviewTesterSize(a, false, 1100, 700)
	if tt.HasText("还没有角色") {
		t.Fatal("error state must not show empty state card")
	}
	if !tt.HasText("重试") {
		t.Fatal("error state should offer retry button")
	}
}

// installPreviewRoleAvatar 在测试 POSSE_HOME 写入一张带透明底的几何徽章 PNG 作为角色自定义头像，返回摘要。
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
	data, err := roleavatar.NormalizeImage(img)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := roleavatar.Save(a.home, data)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestRolesEditorAvatarSaveRemoveAndSVG(t *testing.T) {
	// 1. 验证 PNG 与 SVG 文件均可归一化为带透明底的 PNG
	dir := t.TempDir()
	svgPath := filepath.Join(dir, "badge.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle cx="32" cy="32" r="20" fill="#d97757"/></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	svgPNG, err := normalizeRoleAvatarFile(svgPath)
	if err != nil {
		t.Fatalf("normalizeRoleAvatarFile(svg): %v", err)
	}
	dec, format, err := image.Decode(bytes.NewReader(svgPNG))
	if err != nil || format != "png" {
		t.Fatalf("svg normalized decode = %s err=%v", format, err)
	}
	if _, _, _, a := dec.At(0, 0).RGBA(); a != 0 {
		t.Fatalf("svg corner alpha = %d, want 0 (transparent)", a)
	}

	// 2. 编辑器保留原头像、复制继承头像、提交 avatarData 与点击移除后提交 avatarRemove
	var mu sync.Mutex
	var savedParams map[string]any
	srv := rpc.NewServer()
	srv.Handle("role.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedParams = m
		mu.Unlock()
		return store.Role{ID: "role_arch", Name: "架构师"}, nil
	})
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []store.Role{}}, nil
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

	sha := installPreviewRoleAvatar(t, a, color.NRGBA{R: 56, G: 132, B: 220, A: 255}, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	orig := store.Role{ID: "role_arch", Name: "架构师", Permission: store.RolePermReadOnly, Color: 0, Avatar: sha}

	// 复制角色应继承原头像
	a.duplicateRole(locales.In("zh-Hans"), orig)
	if a.roles.form.avatar != sha {
		t.Fatalf("duplicateRole avatar = %q, want %q", a.roles.form.avatar, sha)
	}
	a.closeRolesModal()

	// 编辑后传新图 avatarData
	a.openRoleEditor(&orig)
	a.roles.form.avatarData = svgPNG
	a.saveRoleForm()
	got1 := waitSaved()
	if got1 == nil || got1["avatarData"] == nil || !waitIdle() {
		t.Fatalf("expected avatarData in save params, got %+v", got1)
	}

	// 点击移除头像按钮后应提交 avatarRemove=true
	mu.Lock()
	savedParams = nil
	mu.Unlock()
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = []store.Role{orig}
	a.openRoleEditor(&orig)
	tt := newPreviewTesterSize(a, false, 1180, 760)
	if err := tt.Click("移除头像"); err != nil {
		t.Fatalf("click remove avatar: %v", err)
	}
	if !a.roles.form.avatarRemove {
		t.Fatal("avatarRemove should be true after clicking 移除头像")
	}
	a.saveRoleForm()
	got2 := waitSaved()
	if got2 == nil || got2["avatarRemove"] != true || !waitIdle() {
		t.Fatalf("expected avatarRemove=true, got %+v", got2)
	}
}

func TestLarkRolePickerShowsAndSelects(t *testing.T) {
	a := previewApp(t)
	a.openSettingsRoute(settingsRouteLark)
	sha := installPreviewRoleAvatar(t, a, color.NRGBA{R: 217, G: 119, B: 87, A: 255}, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	a.roles.loaded = true
	a.roles.list = []store.Role{
		{ID: "r_triage", Name: "Works 排查官", Agent: "antigravity", Permission: store.RolePermReadOnly, Color: 0, Avatar: sha},
		{ID: "r_review", Name: "代码审查官", Agent: "codex", Permission: store.RolePermReadOnly, Color: 3},
	}
	a.lark = larkUIState{
		loaded:   true,
		editing:  true,
		draft:    lark.BotConfig{ID: "lbot_1", Name: "Bot", Profile: "p1"},
		statuses: map[string]lark.BotStatus{},
	}
	tt := newSettingsPreviewTesterSize(a, false, settingsWindowWidth, 860)
	if err := tt.Click("未绑定角色（自定义）"); err != nil {
		t.Fatalf("open lark role menu: %v", err)
	}
	if err := tt.Click("Works 排查官"); err != nil {
		t.Fatalf("pick role from menu: %v", err)
	}
	if a.lark.draft.RoleID != "r_triage" {
		t.Fatalf("draft.RoleID = %q, want r_triage", a.lark.draft.RoleID)
	}
	if a.roles.modal.open {
		t.Fatal("single-select role modal should close after picking a role")
	}
}

func TestRolesUnifiedModalNavigationSearchAndInlineEdit(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	tt := newPreviewTesterSize(a, false, 1200, 760)

	// 点击左侧全局导航「角色」直接打开统一弹框，不切换当前工作区
	if err := tt.Click("角色"); err != nil {
		t.Fatalf("click nav roles: %v", err)
	}
	if !a.roles.modal.open || a.roles.modal.mode != roleModalManage || a.roles.modal.host != roleModalHostMain {
		t.Fatalf("unexpected modal state: %+v", a.roles.modal)
	}
	if a.selected != "w1" {
		t.Fatalf("selected switched away from workspace: got %q", a.selected)
	}

	// 按权限与关键词过滤
	a.roles.modal.permFilter = 1 // 只读
	a.roles.modal.search = "审查"
	tt.Frame()
	if !tt.HasText("审查官") || tt.HasText("前端") {
		t.Fatal("modal filter did not narrow roles as expected")
	}
	a.roles.modal.permFilter = 0
	a.roles.modal.search = ""
	tt.Frame()

	// 点击新建进入弹框内二级编辑态
	if err := tt.Click("新建角色"); err != nil {
		t.Fatalf("click new role in modal: %v", err)
	}
	if !a.roles.modal.open || !a.roles.modal.editing {
		t.Fatalf("expected inline editing in modal, open=%v editing=%v", a.roles.modal.open, a.roles.modal.editing)
	}
	if err := tt.Click("返回列表"); err != nil {
		t.Fatalf("click back to list: %v", err)
	}
	if a.roles.modal.editing || !a.roles.modal.open {
		t.Fatalf("expected return to modal list, editing=%v open=%v", a.roles.modal.editing, a.roles.modal.open)
	}
}

func TestRolesUnifiedModalInlineCreateAutoSelects(t *testing.T) {
	srv := rpc.NewServer()
	srv.Handle("role.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Name       string `json:"name"`
			Permission string `json:"permission"`
			Color      int    `json:"color"`
		}
		_ = json.Unmarshal(raw, &p)
		return store.Role{ID: "role_sec_new", Name: p.Name, Permission: p.Permission, Color: p.Color}, nil
	})
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []store.Role{{ID: "role_sec_new", Name: "安全审计", Permission: store.RolePermAsk}}}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.openSettingsRoute(settingsRouteLark)
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()[:2]
	a.lark = larkUIState{
		loaded:   true,
		editing:  true,
		draft:    lark.BotConfig{ID: "lbot_1", Name: "Bot", Profile: "p1"},
		statuses: map[string]lark.BotStatus{},
	}

	tt := newSettingsPreviewTesterSize(a, false, settingsWindowWidth, 860)
	if err := tt.Click("未绑定角色（自定义）"); err != nil {
		t.Fatalf("open lark role modal: %v", err)
	}
	if !a.roles.modal.open || a.roles.modal.host != roleModalHostSettings || a.roles.modal.mode != roleModalSingle {
		t.Fatalf("expected settings single modal, got %+v", a.roles.modal)
	}
	if err := tt.Click("新建角色"); err != nil {
		t.Fatalf("open inline create in lark role modal: %v", err)
	}
	a.roles.form.name = "安全审计"
	tt.Frame()
	if err := tt.Click("创建并选中"); err != nil {
		t.Fatalf("click create and select: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.roles.form.busy && !a.roles.modal.open {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.roles.modal.open {
		t.Fatal("single-select modal did not close after inline create")
	}
	if a.lark.draft.RoleID != "role_sec_new" {
		t.Fatalf("draft.RoleID = %q, want role_sec_new", a.lark.draft.RoleID)
	}

	// 多选模式：新建后自动勾中并停留在列表等待确认
	var confirmed []string
	a.openRolesMultiModal("选择接收角色", []string{"role_arch"}, 4, func(ids []string) {
		confirmed = ids
	})
	a.openRoleEditor(nil)
	a.roles.form.name = "安全审计"
	a.saveRoleForm()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.roles.form.busy && !a.roles.modal.editing {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.roles.modal.open || a.roles.modal.editing {
		t.Fatalf("multi-select modal should return to list after inline create: %+v", a.roles.modal)
	}
	if !slices.Contains(a.roles.modal.selected, "role_sec_new") {
		t.Fatalf("newly created role not auto-checked in multi-select: %v", a.roles.modal.selected)
	}
	ttMain := newPreviewTesterSize(a, false, 1200, 760)
	if err := ttMain.Click("确定"); err != nil {
		t.Fatalf("confirm multi-select: %v", err)
	}
	if !slices.Contains(confirmed, "role_arch") || !slices.Contains(confirmed, "role_sec_new") {
		t.Fatalf("confirmed = %v, want role_arch and role_sec_new", confirmed)
	}
}

func TestRolesPresetsButtonVisibilityAndNotice(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.roles.loaded = true
	// 4 个英文内置推荐角色均已存在时，顶栏不再显示「导入推荐角色」
	a.roles.list = []store.Role{
		{ID: "r1", Name: "Architect", Permission: store.RolePermReadOnly, Color: 0},
		{ID: "r2", Name: "Frontend", Permission: store.RolePermAsk, Color: 1},
		{ID: "r3", Name: "Backend", Permission: store.RolePermAsk, Color: 2},
		{ID: "r4", Name: "Reviewer", Permission: store.RolePermReadOnly, Color: 3},
	}
	a.openRolesManageModal()
	tt := newPreviewTesterSize(a, false, 1200, 760)
	if tt.HasText("导入推荐角色") {
		t.Fatal("import presets button should hide when all starter presets already exist")
	}
	// 删除其中一个后按钮重新出现
	a.roles.list = a.roles.list[:3]
	tt.Frame()
	if !tt.HasText("导入推荐角色") {
		t.Fatal("import presets button should show when a starter preset is missing")
	}
}

func TestRolesModalResizablePersistsAndSwitchesColumns(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.selected = "w1"
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	a.openRolesManageModal()

	// 1. 默认宽度 680 时为 2 列：第 1、2 张卡同行，第 3 张在第二行
	tt := newPreviewTesterSize(a, false, 1360, 820)
	r0, ok0 := tt.Find("架构师")
	r1, ok1 := tt.Find("前端")
	r2, ok2 := tt.Find("后端")
	if !ok0 || !ok1 || !ok2 || r0.Y != r1.Y || r2.Y <= r0.Y {
		t.Fatalf("expected 2 columns by default: r0=%+v r1=%+v r2=%+v", r0, r1, r2)
	}

	// 2. 拖拽弹框右边缘把手向右拉宽（中心 x=680，默认宽 sz(680)，右边缘抓手 Right(-22) 宽 8 落在 center+modalW/2+14..+22）
	gripX := float32(1360)/2 + sz(680)/2 + 18
	gripY := float32(410)
	tt.Press(gripX, gripY)
	tt.Move(gripX+140, gripY)
	tt.Release(gripX+140, gripY)
	if a.state.RoleModalWidth < sz(900) {
		t.Fatalf("RoleModalWidth = %v, want >= %v after dragging right grip", a.state.RoleModalWidth, sz(900))
	}

	// 3. 拉宽后自动切为 3 列：前 3 张卡（架构师、前端、后端）在同一行
	tt.Frame()
	r0, _ = tt.Find("架构师")
	r1, _ = tt.Find("前端")
	r2, _ = tt.Find("后端")
	if r0.Y != r1.Y || r1.Y != r2.Y {
		t.Fatalf("expected 3 columns after widening: r0=%+v r1=%+v r2=%+v", r0, r1, r2)
	}
}

func TestRolesLiveUsageAndQuickLaunchTarget(t *testing.T) {
	var mu sync.Mutex
	var created []map[string]any
	srv := rpc.NewServer()
	srv.Handle("terminal.create", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		created = append(created, p)
		mu.Unlock()
		return terminalInfo{ID: "t_role_new", WorkspaceID: p["workspace"].(string), Agent: "claude", RoleID: p["roleId"].(string), Running: true}, nil
	})
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": samplePreviewRoles()}, nil
	})
	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"bots": []lark.BotConfig{}}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	a.lark.loaded = true
	a.lark.bots = []lark.BotConfig{
		{ID: "bot_ops", Name: "值班分身", RoleID: "role_ops"},
		{ID: "bot_rev", Name: "评审机器人", Chats: []lark.ChatOverride{{ChatID: "oc_1", RoleID: "role_rev"}}},
	}
	a.disc.list = []discSummary{
		{Key: "d_active", Title: "需求评审", Status: "active", MemberList: []discMemberBrief{{ID: "m1", RoleID: "role_arch"}, {ID: "m2", RoleID: "role_rev"}}},
		{Key: "d_arch", Title: "旧群聊", Status: "archived", MemberList: []discMemberBrief{{ID: "m3", RoleID: "role_arch"}}},
	}
	// w1 放一个运行中的 role_arch 终端和一个已退出终端，核对只计运行中数量且标签回退显示角色名
	a.workspaces[0].Terminals = append(a.workspaces[0].Terminals,
		terminalInfo{ID: "t_arch_live", WorkspaceID: a.workspaces[0].ID, Agent: "claude", RoleID: "role_arch", Running: true},
		terminalInfo{ID: "t_arch_done", WorkspaceID: a.workspaces[0].ID, Agent: "claude", RoleID: "role_arch", Running: false},
	)
	if gotName, _ := a.terminalDisplay(locales.In("zh-Hans"), terminalInfo{ID: "t_arch_live", Agent: "claude", RoleID: "role_arch", Running: true}); gotName != "架构师" {
		t.Fatalf("terminalDisplay(role) name = %q, want 架构师", gotName)
	}

	// 核对活状态统计：role_arch 1 终端 + 1 活跃群聊（忽略已归档群聊与已退出终端）；role_ops 1 飞书机器人；role_rev 1 飞书群分身 + 1 群聊
	if u := a.roleLiveUsage("role_arch"); u.termCount != 1 || u.discCount != 1 || len(u.larkBots) != 0 {
		t.Fatalf("role_arch usage = %+v", u)
	}
	if u := a.roleLiveUsage("role_ops"); len(u.larkBots) != 1 || u.larkBots[0] != "值班分身" {
		t.Fatalf("role_ops usage = %+v", u)
	}
	if u := a.roleLiveUsage("role_rev"); len(u.larkBots) != 1 || u.larkBots[0] != "评审机器人" || u.discCount != 1 {
		t.Fatalf("role_rev usage = %+v", u)
	}

	// 目标工作区优先「当前所在工作区」：当前选在 w2 时，即便 role_ops 配了 DefaultWorkspaceID=w1，仍应落到 w2
	w1, w2 := a.workspaces[0], a.workspaces[1]
	a.selected = w2.ID
	if got := a.roleLaunchTargetWorkspace(nil, a.roles.list[4]); got == nil || got.ID != w2.ID {
		t.Fatalf("target when viewing w2 = %+v, want %s", got, w2.ID)
	}
	// 不在工作区视图时，回退到角色默认工作区 w1
	a.selected = ""
	if got := a.roleLaunchTargetWorkspace(nil, a.roles.list[4]); got == nil || got.ID != w1.ID {
		t.Fatalf("target when outside workspace = %+v, want %s", got, w1.ID)
	}
	// 弹框顶栏手动切过目标工作区时，以顶栏选择为准
	if got := a.roleLaunchTargetWorkspace(&roleModalState{launchWSID: w1.ID}, a.roles.list[0]); got == nil || got.ID != w1.ID {
		t.Fatalf("target with explicit launchWSID = %+v, want %s", got, w1.ID)
	}

	// 在弹框里点击一键启动按钮：顶栏直接外显目标项目/工作区、渲染活状态，并向当前工作区 w2 发 terminal.create(roleId)
	a.selected = w2.ID
	a.openRolesManageModal()
	tt := newPreviewTesterSize(a, false, 1200, 760)
	wantWSLabel := a.workspaceLabel(locales.In("zh-Hans"), w2)
	if !tt.HasText(wantWSLabel) || !tt.HasText("值班分身") || !tt.HasText("1 个终端") || !tt.HasText("1 个群聊") {
		t.Fatalf("role modal missing target workspace %q or live status badges", wantWSLabel)
	}
	wantTip := locales.In("zh-Hans").RolesStartInWorkspace(wantWSLabel)
	if err := tt.Click(wantTip); err != nil {
		t.Fatalf("click quick launch %q: %v", wantTip, err)
	}
	if a.roles.modal.open {
		t.Fatal("role modal should close after clicking quick launch")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(created)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(created) == 0 || created[0]["workspace"] != w2.ID || created[0]["roleId"] != "role_arch" {
		t.Fatalf("created = %+v, want workspace=%s roleId=role_arch", created, w2.ID)
	}
}

func TestRolesP1CapabilitiesRepoDiscoverAndAIGenerate(t *testing.T) {
	var mu sync.Mutex
	var savedParams map[string]any
	srv := rpc.NewServer()
	srv.Handle("role.discover", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"roles": []roleDiscovered{
				{
					SourceKind: "claude",
					SourcePath: ".claude/agents/sec-auditor.md",
					Role: store.Role{
						Name:        "Security Auditor",
						Description: "Audit concurrency and auth boundaries.",
						Agent:       "claude",
						Permission:  store.RolePermReadOnly,
						Color:       3,
						Skills:      []string{"code-review"},
					},
				},
			},
		}, nil
	})
	srv.Handle("role.generate", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"generator": "claude",
			"role": store.Role{
				Name:        "并发审查官",
				Description: "专注 Go 并发与锁安全排查，只提结论不改文件。",
				Agent:       "codex",
				Permission:  store.RolePermReadOnly,
				Color:       3,
				Skills:      []string{"code-review"},
			},
		}, nil
	})
	srv.Handle("role.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedParams = m
		mu.Unlock()
		return store.Role{ID: "role_imported", Name: m["name"].(string), Permission: store.RolePermReadOnly}, nil
	})
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": samplePreviewRoles()}, nil
	})
	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"bots": []lark.BotConfig{}}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.selected = a.workspaces[0].ID
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()[:2]
	a.roles.skillsLoaded = true
	a.roles.skillsDir = a.workspaces[0].Path
	a.roles.skillOptions = []roleSkillOption{
		{Name: "ui-design", Desc: "遵循设计规范"},
		{Name: "code-review", Desc: "边界与并发审查"},
	}
	a.openRolesManageModal()

	// 1. 仓库发现：等待 role.discover 返回并在弹框展示仓库卡片 + 来源筛选
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if a.roles.repoLoaded && len(a.roles.repoRoles) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tt := newPreviewTesterSize(a, false, 1200, 760)
	// 切到「仓库」来源筛选，确保仓库发现卡片直接展示在首行可见区
	if err := tt.Click("仓库 1"); err != nil {
		t.Fatalf("click repo source filter: %v", err)
	}
	if !tt.HasText("Security Auditor") || !tt.HasText(".claude/agents/sec-auditor.md") || !tt.HasText("转存本机") {
		t.Fatalf("discovered repo role card missing in modal: texts=%v", tt.Texts())
	}

	// 2. 点击「转存本机」通过 role.save 落库并带上 skills
	if err := tt.Click("转存本机"); err != nil {
		t.Fatalf("click import repo role: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		mu.Lock()
		done := savedParams != nil && !a.roles.busy
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	gotSaved := savedParams
	mu.Unlock()
	if gotSaved == nil || gotSaved["name"] != "Security Auditor" {
		t.Fatalf("repo import save params = %+v", gotSaved)
	}

	// 3. 新建态：一句话 AI 生成填充表单，再切到「能力与边界」勾选技能与添加可写路径
	a.openRoleEditor(nil)
	a.roles.form.aiPrompt = "专注 Go 并发审查"
	tt.Frame()
	if err := tt.Click("AI 生成"); err != nil {
		t.Fatalf("click AI generate: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		if !a.roles.form.aiBusy && a.roles.form.name != "" {
			break
		}
	}
	if a.roles.form.name != "并发审查官" || a.roles.form.permIdx != 0 || !slices.Equal(a.roles.form.skills, []string{"code-review"}) {
		t.Fatalf("AI generated form unexpected: name=%q permIdx=%d skills=%v", a.roles.form.name, a.roles.form.permIdx, a.roles.form.skills)
	}

	// 切到「能力与边界」页：勾选 ui-design 技能
	a.roles.form.tab = 1
	a.roles.form.permIdx = 1 // 需审批，显示文件可写路径编辑框
	tt.Frame()
	if err := tt.Click("ui-design"); err != nil {
		t.Fatalf("toggle skill ui-design: %v", err)
	}
	if !slices.Contains(a.roles.form.skills, "ui-design") {
		t.Fatalf("skill ui-design was not mounted: %v", a.roles.form.skills)
	}
	a.roles.form.newWritePath = "internal/app/**"
	tt.Frame()
	if err := tt.Click("添加"); err != nil {
		t.Fatalf("click add write path: %v", err)
	}
	if !slices.Contains(a.roles.form.writePaths, "internal/app/**") {
		t.Fatalf("write path not added: %v", a.roles.form.writePaths)
	}

	// 4. 保存前自动刷入未点「添加」的输入框草稿，且切到只读时清空 writePaths
	mu.Lock()
	savedParams = nil
	mu.Unlock()
	a.roles.form.newWritePath = "locales/**"
	a.roles.form.newHost = "docs.example.com"
	a.roles.form.newScript = "/usr/local/bin/lint.sh"
	a.saveRoleForm()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		mu.Lock()
		done := savedParams != nil && !a.roles.form.busy
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	flushed := savedParams
	mu.Unlock()
	rawWP, _ := json.Marshal(flushed["writePaths"])
	var gotWP []string
	_ = json.Unmarshal(rawWP, &gotWP)
	if !slices.Contains(gotWP, "locales/**") {
		t.Fatalf("unadded newWritePath draft was not flushed on save: %v", gotWP)
	}
}

func TestRolesP2MemoryTabAndSquadsLaunch(t *testing.T) {
	var mu sync.Mutex
	var savedRoleParams map[string]any
	var savedSquadParams map[string]any
	var launchedSquad map[string]any

	srv := rpc.NewServer()
	srv.Handle("role.memory.get", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"id": "role_arch", "content": "- 先画调用链再改代码", "bytes": 28}, nil
	})
	srv.Handle("role.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedRoleParams = m
		mu.Unlock()
		return store.Role{ID: "role_arch", Name: "架构师", Permission: store.RolePermReadOnly}, nil
	})
	srv.Handle("role.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": samplePreviewRoles()}, nil
	})
	srv.Handle("squad.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"squads": []store.Squad{
			{ID: "squad_pipe", Name: "开发交付小队", Description: "拆解→实现→审查", Mode: store.SquadModePipeline, RoleIDs: []string{"role_arch", "role_be", "role_rev"}},
		}}, nil
	})
	srv.Handle("squad.save", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		savedSquadParams = m
		mu.Unlock()
		return store.Squad{ID: "squad_new", Name: m["name"].(string), Mode: m["mode"].(string), RoleIDs: []string{"role_arch", "role_rev"}}, nil
	})
	srv.Handle("squad.launch", func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		launchedSquad = m
		mu.Unlock()
		return map[string]any{"discussion": store.Discussion{Key: "d_squad_1", Title: "开发交付小队"}}, nil
	})
	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"bots": []lark.BotConfig{}}, nil
	})
	srv.Handle("role.discover", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"roles": []roleDiscovered{}}, nil
	})
	sock := startAppTestRPC(t, srv)

	a := previewApp(t)
	a.c = &client.Client{Socket: sock}
	a.selected = a.workspaces[0].ID
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	a.openRolesManageModal()

	// 1. 切到「小队」页签：显示小队卡片，并测试新建小队与一键拉群
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		if a.roles.squadsLoaded && len(a.roles.squads) == 1 {
			break
		}
	}
	tt := newPreviewTesterSize(a, false, 1200, 760)
	if err := tt.Click("小队"); err != nil {
		t.Fatalf("click squads tab: %v", err)
	}
	if !tt.HasText("开发交付小队") || !tt.HasText("一键拉群") {
		t.Fatalf("squad card missing in squads tab: texts=%v", tt.Texts())
	}

	// 新建小队并勾选两个角色
	if err := tt.Click("新建小队"); err != nil {
		t.Fatalf("click new squad: %v", err)
	}
	a.roles.squadForm.name = "双模型审查"
	tt.Frame()
	if err := tt.Click("架构师"); err != nil {
		t.Fatalf("pick role 架构师: %v", err)
	}
	if err := tt.Click("审查官"); err != nil {
		t.Fatalf("pick role 审查官: %v", err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("save squad: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		mu.Lock()
		done := savedSquadParams != nil && !a.roles.squadForm.busy
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	gotSq := savedSquadParams
	mu.Unlock()
	if gotSq == nil || gotSq["name"] != "双模型审查" {
		t.Fatalf("squad.save params = %+v", gotSq)
	}

	// 一键拉群
	tt.Frame()
	if err := tt.Click("一键拉群"); err != nil {
		t.Fatalf("click launch squad: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		mu.Lock()
		done := launchedSquad != nil && !a.roles.busy
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	gotLaunch := launchedSquad
	mu.Unlock()
	if gotLaunch == nil || gotLaunch["id"] != "squad_pipe" || gotLaunch["workspace"] != a.workspaces[0].ID {
		t.Fatalf("squad.launch params = %+v", gotLaunch)
	}

	// 2. 编辑角色第三页签「记忆」：异步加载已有记忆，快速追加草稿在保存时自动合并提交
	editR := a.roles.list[0]
	a.openRoleEditor(&editR)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		if a.roles.form.memoryLoaded {
			break
		}
	}
	if a.roles.form.memory != "- 先画调用链再改代码" {
		t.Fatalf("loaded role memory = %q", a.roles.form.memory)
	}
	a.roles.form.tab = 2
	a.roles.form.memoryQuick = "避免硬编码间距"
	a.saveRoleForm()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		a.runPending()
		mu.Lock()
		done := savedRoleParams != nil && !a.roles.form.busy
		mu.Unlock()
		if done {
			break
		}
	}
	mu.Lock()
	gotRole := savedRoleParams
	mu.Unlock()
	memStr, _ := gotRole["memory"].(string)
	if !strings.Contains(memStr, "先画调用链再改代码") || !strings.Contains(memStr, "- 避免硬编码间距") {
		t.Fatalf("saved memory = %q", memStr)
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
		// 前两个角色配自定义透明圆形头像，其余保持圆形色标首字，并补充活状态数据方便对照视觉效果
		a.roles.list[0].Avatar = installPreviewRoleAvatar(t, a, color.NRGBA{R: 217, G: 119, B: 87, A: 255}, color.NRGBA{R: 255, G: 248, B: 240, A: 255})
		a.roles.list[4].Avatar = installPreviewRoleAvatar(t, a, color.NRGBA{R: 62, G: 142, B: 208, A: 255}, color.NRGBA{R: 240, G: 248, B: 255, A: 255})
		a.lark.loaded = true
		a.lark.bots = []lark.BotConfig{
			{ID: "bot_ops", Name: "值班分身", RoleID: "role_ops"},
			{ID: "bot_rev", Name: "评审机器人", RoleID: "role_rev"},
		}
		a.disc.list = []discSummary{
			{Key: "d_1", Title: "需求评审", Status: "active", MemberList: []discMemberBrief{{ID: "m1", RoleID: "role_arch"}, {ID: "m2", RoleID: "role_rev"}}},
		}
		a.workspaces[0].Terminals = append(a.workspaces[0].Terminals,
			terminalInfo{ID: "t_arch_live", WorkspaceID: a.workspaces[0].ID, Agent: "claude", RoleID: "role_arch", Running: true},
		)
		a.roles.list[0].Skills = []string{"archify", "code-review"}
		a.roles.list[1].Skills = []string{"ui-design"}
		a.roles.list[1].WritePaths = []string{"internal/app/**", "locales/**"}
		a.roles.repoLoaded = true
		a.roles.repoWSID = a.selected
		a.roles.repoRoles = []roleDiscovered{
			{
				SourceKind: "claude",
				SourcePath: ".claude/agents/security-auditor.md",
				Role: store.Role{
					Name:        "Security Auditor",
					Description: "Audit concurrency, signing, and TCC boundaries without modifying files.",
					Agent:       "claude",
					Permission:  store.RolePermReadOnly,
					Color:       4,
					Skills:      []string{"code-review"},
				},
			},
		}
		a.roles.skillsLoaded = true
		a.roles.skillsDir = a.workspaces[0].Path
		a.roles.skillOptions = []roleSkillOption{
			{Name: "ui-design", Desc: "遵循 docs/design.md 颜色、字号与间距规范"},
			{Name: "code-review", Desc: "检查边界条件、并发锁与回归清单"},
			{Name: "go-test", Desc: "Go 单元测试与竞态检查"},
			{Name: "lark-doc", Desc: "读取与同步飞书需求文档"},
		}
		a.openRolesManageModal()
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 760), "roles-grid-"+suffix+".png")

		// 编辑弹窗预览（基础页含自定义圆形头像 + 能力与边界页）
		a.modelCatalogs = map[string]agent.ModelList{
			"antigravity": {
				Agent:  "antigravity",
				Source: "cli",
				Models: []agent.ModelOption{
					{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high"}},
				},
			},
		}
		editRole := a.roles.list[1]
		editRole.ReadOnlyHosts = []string{"docs.example.com"}
		a.openRoleEditor(&editRole)
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 820), "roles-editor-"+suffix+".png")
		a.roles.form.tab = 1
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 820), "roles-editor-caps-"+suffix+".png")
		a.roles.form.tab = 2
		a.roles.form.memoryLoaded = true
		a.roles.form.memory = "- 间距与字号严格使用 style.go 常量\n- 卡片使用浅底色块，不叠加外框描边\n- 改完界面必须跑 TestSpacingScale 与离屏预览"
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 820), "roles-editor-memory-"+suffix+".png")

		// 小队列表与小队编辑预览
		a.roles.modal.editing = false
		a.roles.squadsLoaded = true
		a.roles.squads = []store.Squad{
			{
				ID:          "squad_pipe",
				Name:        "开发交付小队",
				Description: "按需求拆解、实现落地与代码审查的顺序接力协作。",
				Mode:        store.SquadModePipeline,
				RoleIDs:     []string{"role_arch", "role_fe", "role_rev"},
			},
			{
				ID:          "squad_rev",
				Name:        "双模型交叉审查",
				Description: "两位角色并行独立审查方案或代码改动，交叉补齐盲区。",
				Mode:        store.SquadModeParallel,
				RoleIDs:     []string{"role_arch", "role_rev"},
			},
		}
		a.roles.modal.viewTab = 1
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 760), "roles-squads-"+suffix+".png")
		a.openSquadEditor(&a.roles.squads[0])
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 820), "roles-squad-editor-"+suffix+".png")

		// 空状态预览
		aEmpty := previewApp(t)
		aEmpty.selected = "w1"
		aEmpty.roles.loaded = true
		aEmpty.roles.list = nil
		aEmpty.openRolesManageModal()
		savePNG(t, newPreviewTesterSize(aEmpty, dark, 1200, 760), "roles-empty-"+suffix+".png")

		// 群聊同步角色圆形头像预览（侧栏叠放头像、消息气泡、右栏成员列表、输入框接收者芯片）
		aGC := previewApp(t)
		previewDiscussion(aGC)
		aGC.roles.loaded = true
		aGC.roles.list = samplePreviewRoles()
		archAvatar := installPreviewRoleAvatar(t, aGC, color.NRGBA{R: 217, G: 119, B: 87, A: 255}, color.NRGBA{R: 255, G: 248, B: 240, A: 255})
		aGC.roles.list[0].Avatar = archAvatar
		if len(aGC.disc.list) > 0 && len(aGC.disc.list[0].MemberList) >= 2 {
			aGC.disc.list[0].MemberList[0].RoleID = "role_arch"
			aGC.disc.list[0].MemberList[0].Color = 0
			aGC.disc.list[0].MemberList[0].Avatar = archAvatar
			aGC.disc.list[0].MemberList[1].RoleID = "role_rev"
			aGC.disc.list[0].MemberList[1].Color = 3
		}
		if aGC.disc.d != nil && len(aGC.disc.d.members) >= 2 {
			aGC.disc.d.members[0].RoleID = "role_arch"
			aGC.disc.d.members[1].RoleID = "role_rev"
			aGC.disc.targets = []string{aGC.disc.d.members[0].ID, "role_fe"}
		}
		aGC.selected = discTabKey(aGC.disc.list[0].Key)
		aGC.disc.panel = true
		savePNG(t, newPreviewTesterSize(aGC, dark, 1320, 800), "roles-groupchat-"+suffix+".png")

		// 统一角色弹框预览：多选模式（盖在群聊上）+ 弹框内二级新建视图
		aGC.openRolesMultiModal("选择接收角色", []string{"role_arch", "role_rev"}, 4, nil)
		savePNG(t, newPreviewTesterSize(aGC, dark, 1200, 780), "roles-modal-multi-"+suffix+".png")

		aGC.openRoleEditor(nil)
		aGC.roles.form.name = "安全审计"
		savePNG(t, newPreviewTesterSize(aGC, dark, 1200, 780), "roles-modal-edit-"+suffix+".png")
	}
}
