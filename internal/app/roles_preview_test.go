package app

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/rpc"
	"posse/internal/store"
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
	a.selected = rolesBoardID
	a.roles.loaded = true
	a.roles.list = samplePreviewRoles()
	// 负数 Color 渲染不应 panic
	a.roles.list[0].Color = -3
	tt := newPreviewTesterSize(a, false, 1180, 760)
	if !tt.HasText("架构师") || !tt.HasText("审查官") || !tt.HasText("只读") {
		t.Fatal("roles board did not render expected role cards")
	}
	if err := tt.Click("新建角色"); err != nil {
		t.Fatalf("click new role: %v", err)
	}
	if !a.roles.form.open || !tt.HasText("权限模式") {
		t.Fatal("role editor modal did not open")
	}
}

func TestRolesEditorPreservesAllowlistsAndResolvesCursorVariant(t *testing.T) {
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
		"cursor": {
			Agent:  "cursor",
			Source: "cli",
			Models: []agent.ModelOption{
				{
					ID: "gpt-5.4", Label: "GPT 5.4",
					Efforts: []string{"medium", "high"},
					Variants: []agent.ModelVariant{
						{ID: "gpt-5.4", Effort: "medium"},
						{ID: "gpt-5.4-high", Effort: "high"},
					},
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

	// 2. 选择 Cursor 模型 + high 档位时，保存必须经 resolvedPrefModel 反查真实变体 ID
	mu.Lock()
	savedParams = nil
	mu.Unlock()
	a.openRoleEditor(&r)
	a.roles.form.agent = "cursor"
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
	if got2["model"] != "gpt-5.4-high" || got2["effort"] != "" {
		t.Fatalf("cursor variant not resolved: model=%v effort=%v", got2["model"], got2["effort"])
	}
}

func TestRolesEmptyAndErrorStates(t *testing.T) {
	a := previewApp(t)
	a.selected = rolesBoardID
	a.roles.loaded = true
	a.roles.err = "boom"
	tt := newPreviewTesterSize(a, false, 1100, 700)
	if tt.HasText("还没有角色") {
		t.Fatal("error state must not show empty state card")
	}
	if !tt.HasText("重试") {
		t.Fatal("error state should offer retry button")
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
		a.selected = rolesBoardID
		a.roles.loaded = true
		a.roles.list = samplePreviewRoles()
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 760), "roles-grid-"+suffix+".png")

		// 编辑弹窗预览
		a.modelCatalogs = map[string]agent.ModelList{
			"antigravity": {
				Agent:  "antigravity",
				Source: "cli",
				Models: []agent.ModelOption{
					{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high"}},
				},
			},
		}
		editRole := a.roles.list[4]
		a.openRoleEditor(&editRole)
		savePNG(t, newPreviewTesterSize(a, dark, 1200, 760), "roles-editor-"+suffix+".png")

		// 空状态预览
		aEmpty := previewApp(t)
		aEmpty.selected = rolesBoardID
		aEmpty.roles.loaded = true
		aEmpty.roles.list = nil
		savePNG(t, newPreviewTesterSize(aEmpty, dark, 1200, 760), "roles-empty-"+suffix+".png")
	}
}
