package app

import (
	"os"
	"testing"

	"posse/internal/agent"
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
