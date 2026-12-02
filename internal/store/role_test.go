package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRolesCRUDAndReorder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	// 准备项目和工作区，验证删除项目/工作区时自动清空角色的默认工作区引用
	if err := s.AddProject(Project{ID: "p1", Name: "Demo", Path: "/tmp/demo", Kind: "folder", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspace(Workspace{ID: "w1", ProjectID: "p1", Name: "main", Path: "/tmp/demo", Kind: "main", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	// 空名称拒绝
	if _, err := s.SaveRole(Role{Name: "   "}); !errors.Is(err, ErrRoleNameEmpty) {
		t.Fatalf("empty name err = %v, want ErrRoleNameEmpty", err)
	}

	// 负数 Color 安全归一化
	r1, err := s.SaveRole(Role{
		Name:               "Architect",
		Description:        "Design systems and plans",
		Agent:              "claude",
		Model:              "claude-opus-5-5",
		Effort:             "high",
		Permission:         RolePermReadOnly,
		Color:              -1,
		DefaultWorkspaceID: "w1",
		ReadOnlyHosts:      []string{"sentry.example.com"},
		TrustedScripts:     []string{"/usr/local/bin/diag.sh"},
	})
	if err != nil {
		t.Fatalf("SaveRole r1: %v", err)
	}
	if r1.ID == "" || r1.SortOrder != 1 || r1.Color != 5 {
		t.Fatalf("unexpected r1: %+v", r1)
	}

	// 不存在的非空 ID 禁止直接插入
	if _, err := s.SaveRole(Role{ID: "role_missing", Name: "Ghost"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing ID err = %v, want ErrNotFound", err)
	}

	// 同名（忽略大小写）禁止重复
	if _, err := s.SaveRole(Role{Name: "architect", Permission: RolePermAsk}); !errors.Is(err, ErrRoleNameTaken) {
		t.Fatalf("duplicate name err = %v, want ErrRoleNameTaken", err)
	}

	r2, err := s.SaveRole(Role{
		Name:       r1.ID, // 故意用 r1 的 ID 作名称，验证 FindRole 精确匹配 ID 优先
		Agent:      "codex",
		Permission: RolePermAsk,
		Color:      2,
	})
	if err != nil {
		t.Fatalf("SaveRole r2: %v", err)
	}
	if r2.SortOrder != 2 {
		t.Fatalf("r2.SortOrder = %d, want 2", r2.SortOrder)
	}

	// FindRole 精确 ID 优先，也支持忽略大小写名称
	foundByID, err := s.FindRole(r1.ID)
	if err != nil || foundByID.ID != r1.ID {
		t.Fatalf("FindRole(r1.ID) = %+v, err=%v", foundByID, err)
	}
	foundByName, err := s.FindRole("ARCHITECT")
	if err != nil || foundByName.ID != r1.ID || !slices.Equal(foundByName.ReadOnlyHosts, []string{"sentry.example.com"}) {
		t.Fatalf("FindRole(ARCHITECT) = %+v, err=%v", foundByName, err)
	}

	// 删除工作区后自动清空角色默认工作区
	if err := s.DeleteWorkspace("w1"); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	afterDelWS, err := s.Role(r1.ID)
	if err != nil || afterDelWS.DefaultWorkspaceID != "" {
		t.Fatalf("DefaultWorkspaceID after DeleteWorkspace = %q, err=%v", afterDelWS.DefaultWorkspaceID, err)
	}

	// 更新保留 CreatedAt 和 SortOrder
	r1Updated, err := s.SaveRole(Role{
		ID:          r1.ID,
		Name:        "System Architect",
		Description: "Updated",
		Agent:       "claude",
		Permission:  RolePermReadOnly,
		Color:       3,
	})
	if err != nil {
		t.Fatalf("update r1: %v", err)
	}
	if r1Updated.SortOrder != r1.SortOrder || r1Updated.CreatedAt.UnixMilli() != r1.CreatedAt.UnixMilli() {
		t.Fatalf("update lost metadata: got %+v, orig %+v", r1Updated, r1)
	}

	// 重排顺序
	if err := s.ReorderRoles([]string{r2.ID, r1.ID}); err != nil {
		t.Fatalf("ReorderRoles: %v", err)
	}
	list, err := s.Roles()
	if err != nil || len(list) != 2 || list[0].ID != r2.ID || list[1].ID != r1.ID {
		t.Fatalf("Roles after reorder = %+v, err=%v", list, err)
	}

	// 删除
	if err := s.DeleteRole(r1.ID); err != nil {
		t.Fatalf("DeleteRole: %v", err)
	}
	if err := s.DeleteRole(r1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteRole = %v, want ErrNotFound", err)
	}
}
