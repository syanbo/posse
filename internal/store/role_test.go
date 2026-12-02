package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func TestRolesCRUDAndReorder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	r1, err := s.SaveRole(Role{
		Name:           "Architect",
		Description:    "Design systems and plans",
		Agent:          "claude",
		Model:          "claude-opus-5-5",
		Effort:         "high",
		Permission:     RolePermReadOnly,
		Color:          1,
		ReadOnlyHosts:  []string{"sentry.example.com"},
		TrustedScripts: []string{"/usr/local/bin/diag.sh"},
	})
	if err != nil {
		t.Fatalf("SaveRole r1: %v", err)
	}
	if r1.ID == "" || r1.SortOrder != 1 {
		t.Fatalf("unexpected r1: %+v", r1)
	}

	// 同名（忽略大小写）禁止重复
	if _, err := s.SaveRole(Role{Name: "architect", Permission: RolePermAsk}); !errors.Is(err, ErrRoleNameTaken) {
		t.Fatalf("duplicate name err = %v, want ErrRoleNameTaken", err)
	}

	r2, err := s.SaveRole(Role{
		Name:       "Backend",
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

	// FindRole 支持 ID 和忽略大小写名称
	found, err := s.FindRole("ARCHITECT")
	if err != nil || found.ID != r1.ID || !slices.Equal(found.ReadOnlyHosts, []string{"sentry.example.com"}) {
		t.Fatalf("FindRole = %+v, err=%v", found, err)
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
