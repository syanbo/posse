package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"posse/internal/store"
)

func TestRoleRPCs(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 初始为空
	rawList, err := d.roleList(ctx, nil)
	if err != nil {
		t.Fatalf("roleList: %v", err)
	}
	listMap := rawList.(map[string]any)
	if got := listMap["roles"].([]store.Role); len(got) != 0 {
		t.Fatalf("initial roles = %d, want 0", len(got))
	}

	// 导入预设（幂等）
	res1, err := d.rolePresets(ctx, nil)
	if err != nil {
		t.Fatalf("rolePresets: %v", err)
	}
	m1 := res1.(map[string]any)
	if added := m1["added"].([]store.Role); len(added) != 4 {
		t.Fatalf("added presets = %d, want 4", len(added))
	}
	res2, err := d.rolePresets(ctx, nil)
	if err != nil {
		t.Fatalf("second rolePresets: %v", err)
	}
	if added := res2.(map[string]any)["added"].([]store.Role); len(added) != 0 {
		t.Fatalf("second presets added = %d, want 0", len(added))
	}

	// 自定义保存与名称冲突检查
	saveBytes, _ := json.Marshal(roleSaveParams{
		Name:        "Ops Helper",
		Description: "Investigate incidents",
		Agent:       "antigravity",
		Model:       "gemini-4-neon",
		Effort:      "high",
		Permission:  store.RolePermReadOnly,
		Color:       5,
	})
	savedAny, err := d.roleSave(ctx, saveBytes)
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	saved := savedAny.(store.Role)
	if saved.ID == "" || saved.Permission != store.RolePermReadOnly {
		t.Fatalf("unexpected saved role: %+v", saved)
	}

	// 大小写不敏感重名被拒绝
	dupBytes, _ := json.Marshal(roleSaveParams{Name: "ops helper", Permission: store.RolePermAsk})
	if _, err := d.roleSave(ctx, dupBytes); err == nil {
		t.Fatal("expected duplicate role name error")
	}

	// 非法权限被拒绝
	badPerm, _ := json.Marshal(roleSaveParams{Name: "Bad", Permission: "root"})
	if _, err := d.roleSave(ctx, badPerm); err == nil {
		t.Fatal("expected invalid permission error")
	}

	// 按名字查询
	getBytes, _ := json.Marshal(map[string]string{"role": "OPS HELPER"})
	gotAny, err := d.roleGet(ctx, getBytes)
	if err != nil || gotAny.(store.Role).ID != saved.ID {
		t.Fatalf("roleGet = %+v, err=%v", gotAny, err)
	}

	// 删除
	delBytes, _ := json.Marshal(map[string]string{"id": saved.ID})
	if _, err := d.roleDelete(ctx, delBytes); err != nil {
		t.Fatalf("roleDelete: %v", err)
	}
	if _, err := d.roleGet(ctx, getBytes); err == nil {
		t.Fatal("expected not found after delete")
	}
}
