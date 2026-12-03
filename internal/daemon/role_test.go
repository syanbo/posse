package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"posse/internal/errtext"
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

	// 导入预设（幂等且二次返回非 nil 空切片）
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
	added2 := res2.(map[string]any)["added"].([]store.Role)
	if added2 == nil || len(added2) != 0 {
		t.Fatalf("second presets added = %#v, want non-nil empty slice", added2)
	}
	// 跨语言预设去重：无论先按系统语言还是先按英文/中文导入，再按另一语言导入都不会重复插入 8 个
	crossPresets, _ := json.Marshal(map[string]any{
		"roles": []roleSaveParams{
			{Name: errtext.MessageIn(errtext.ZH, "Architect"), Permission: store.RolePermReadOnly, Color: 0},
			{Name: "Architect", Permission: store.RolePermReadOnly, Color: 0},
			{Name: errtext.MessageIn(errtext.ZH, "Reviewer"), Permission: store.RolePermReadOnly, Color: 3},
			{Name: "Reviewer", Permission: store.RolePermReadOnly, Color: 3},
		},
	})
	resCross, err := d.rolePresets(ctx, crossPresets)
	if err != nil {
		t.Fatalf("cross-locale rolePresets: %v", err)
	}
	if addedCross := resCross.(map[string]any)["added"].([]store.Role); len(addedCross) != 0 {
		t.Fatalf("cross-locale presets duplicated: added %+v", addedCross)
	}

	// 预设校验失败不应半截写入
	badPreset, _ := json.Marshal(map[string]any{
		"roles": []roleSaveParams{
			{Name: "GoodTmp", Permission: store.RolePermAsk, Color: 0},
			{Name: "BadTmp", Permission: "invalid", Color: 0},
		},
	})
	if _, err := d.rolePresets(ctx, badPreset); err == nil {
		t.Fatal("expected error for invalid preset batch")
	}
	if _, err := d.store.FindRole("GoodTmp"); err == nil {
		t.Fatal("failed preset batch wrote partial role")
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
	saved := savedAny.(roleSaveResult).Role
	if saved.ID == "" || saved.Permission != store.RolePermReadOnly {
		t.Fatalf("unexpected saved role: %+v", saved)
	}

	// 校验边界：重名、非法权限、越界/负数色标、超 4000 字节描述、不存在 ID 更新
	for name, p := range map[string]roleSaveParams{
		"dup":        {Name: "ops helper", Permission: store.RolePermAsk},
		"bad-perm":   {Name: "BadPerm", Permission: "root"},
		"neg-color":  {Name: "NegColor", Permission: store.RolePermAsk, Color: -1},
		"big-color":  {Name: "BigColor", Permission: store.RolePermAsk, Color: 6},
		"long-desc":  {Name: "LongDesc", Description: strings.Repeat("中", 1400), Permission: store.RolePermAsk},
		"missing-id": {ID: "role_nope", Name: "MissingID", Permission: store.RolePermAsk},
	} {
		b, _ := json.Marshal(p)
		if _, err := d.roleSave(ctx, b); err == nil {
			t.Fatalf("case %s: expected error, got nil", name)
		}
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
