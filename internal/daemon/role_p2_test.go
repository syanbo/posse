package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/store"
)

func TestRoleLongTermMemoryAndPromptInjection(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 新建角色时可直接附带长期记忆，并落盘到 $POSSE_HOME/role-memory/<id>.md
	initMem := "- 优先使用 style.go 里的间距常量\n- 严禁修改 ~/.posse"
	raw, _ := json.Marshal(roleSaveParams{
		Name:       "UI Reviewer",
		Agent:      "claude",
		Permission: store.RolePermReadOnly,
		Color:      3,
		Memory:     &initMem,
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave with memory: %v", err)
	}
	saved := res.(roleSaveResult).Role

	memPath := filepath.Join(d.cfg.Home, "roles", saved.ID, "MEMORY.md")
	if _, err := os.Stat(memPath); err != nil {
		t.Fatalf("memory file missing at %s: %v", memPath, err)
	}

	// 2. role.memory.get 与 roleBrief / renderContext 注入
	getRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID})
	gotAny, err := d.roleMemoryGet(ctx, getRaw)
	if err != nil {
		t.Fatalf("roleMemoryGet: %v", err)
	}
	got := gotAny.(roleMemoryResult)
	if !strings.Contains(got.Content, "style.go") || got.Bytes == 0 {
		t.Fatalf("unexpected memory get: %+v", got)
	}

	brief := d.roleBrief(saved.ID)
	if !strings.Contains(brief, "Role Long-Term Memory") || !strings.Contains(brief, "style.go") {
		t.Fatalf("roleBrief missing long-term memory: %q", brief)
	}

	discText, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d_mem", Title: "Review"},
		Member:     store.Member{ID: "m_1", Name: saved.Name, Agent: "claude", Role: "Review", RoleID: saved.ID},
		Exec:       store.Execution{ID: "x_1"},
		Members:    []store.Member{{ID: "m_1", Name: saved.Name, Agent: "claude", Role: "Review", RoleID: saved.ID}},
		Roles:      []store.Role{saved},
		RoleMemory: d.roleMemorySection(saved.ID),
	})
	if !strings.Contains(discText, "Role Long-Term Memory") || !strings.Contains(discText, "严禁修改 ~/.posse") {
		t.Fatalf("renderContext missing long-term memory: %q", discText)
	}

	// 3. role.memory.set 更新与清空（清空应删文件）
	setRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID, Content: "- 新规则：检查并发锁序"})
	setAny, err := d.roleMemorySet(ctx, setRaw)
	if err != nil {
		t.Fatalf("roleMemorySet: %v", err)
	}
	if setAny.(roleMemoryResult).Content != "- 新规则：检查并发锁序" {
		t.Fatalf("unexpected updated memory: %+v", setAny)
	}

	clearRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID, Content: "   "})
	if _, err := d.roleMemorySet(ctx, clearRaw); err != nil {
		t.Fatalf("roleMemorySet clear: %v", err)
	}
	if _, err := os.Stat(memPath); !os.IsNotExist(err) {
		t.Fatalf("clearing memory should remove file, stat err=%v", err)
	}

	// 4. 删除角色时同步清理记忆文件；超长记忆被拒绝
	_, _, err = d.writeRoleMemory(saved.ID, "- to be deleted")
	if err != nil {
		t.Fatalf("writeRoleMemory: %v", err)
	}
	tooLongRaw, _ := json.Marshal(roleMemoryParams{ID: saved.ID, Content: strings.Repeat("a", maxRoleMemoryBytes+10)})
	if _, err := d.roleMemorySet(ctx, tooLongRaw); err == nil || !strings.Contains(err.Error(), "role memory is too long") {
		t.Fatalf("expected too long error, got %v", err)
	}
	delRaw, _ := json.Marshal(map[string]string{"id": saved.ID})
	if _, err := d.roleDelete(ctx, delRaw); err != nil {
		t.Fatalf("roleDelete: %v", err)
	}
	if _, err := os.Stat(memPath); !os.IsNotExist(err) {
		t.Fatalf("deleting role should remove memory file, stat err=%v", err)
	}
}

func TestSquadPresetsCRUDAndLaunch(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 先导入 4 个推荐角色
	if _, err := d.rolePresets(ctx, nil); err != nil {
		t.Fatalf("rolePresets: %v", err)
	}

	// 1. 导入推荐小队（幂等）
	p1Any, err := d.squadPresets(ctx, nil)
	if err != nil {
		t.Fatalf("squadPresets 1: %v", err)
	}
	p1 := p1Any.(map[string]any)
	added1 := p1["added"].([]store.Squad)
	if len(added1) != 2 {
		t.Fatalf("squadPresets added %d, want 2: %+v", len(added1), added1)
	}
	p2Any, err := d.squadPresets(ctx, nil)
	if err != nil {
		t.Fatalf("squadPresets 2: %v", err)
	}
	if len(p2Any.(map[string]any)["added"].([]store.Squad)) != 0 {
		t.Fatalf("second squadPresets should be idempotent")
	}

	// 2. 新建自定义小队并测试同名冲突
	roles, _ := d.store.Roles()
	saveRaw, _ := json.Marshal(squadSaveParams{
		Name:        "Core Trio",
		Description: "Plan, code, review.",
		Mode:        store.SquadModePipeline,
		RoleIDs:     []string{roles[0].ID, roles[1].ID, roles[3].ID},
	})
	savedAny, err := d.squadSave(ctx, saveRaw)
	if err != nil {
		t.Fatalf("squadSave: %v", err)
	}
	sq := savedAny.(store.Squad)
	if sq.ID == "" || sq.Mode != store.SquadModePipeline || len(sq.RoleIDs) != 3 {
		t.Fatalf("unexpected saved squad: %+v", sq)
	}
	if _, err := d.squadSave(ctx, saveRaw); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected duplicate squad name error, got %v", err)
	}

	// 3. 一键拉群：创建讨论并自动拉入全部小队角色
	launchRaw, _ := json.Marshal(squadLaunchParams{
		ID:        sq.ID,
		Workspace: w.ID,
	})
	launchAny, err := d.squadLaunch(ctx, launchRaw)
	if err != nil {
		t.Fatalf("squadLaunch: %v", err)
	}
	launched := launchAny.(squadLaunchResult)
	if launched.Discussion.Key == "" || launched.Discussion.Title != "Core Trio" || !strings.Contains(launched.Discussion.Description, "Pipeline") {
		t.Fatalf("unexpected launched discussion: %+v", launched.Discussion)
	}
	if len(launched.Members) != 3 {
		t.Fatalf("launched members = %d, want 3: %+v", len(launched.Members), launched.Members)
	}
	gotRoleIDs := []string{launched.Members[0].RoleID, launched.Members[1].RoleID, launched.Members[2].RoleID}
	if !slices.Equal(gotRoleIDs, sq.RoleIDs) {
		t.Fatalf("launched member roleIDs = %v, want %v", gotRoleIDs, sq.RoleIDs)
	}

	// 4. 删除小队
	delRaw, _ := json.Marshal(map[string]string{"id": sq.ID})
	if _, err := d.squadDelete(ctx, delRaw); err != nil {
		t.Fatalf("squadDelete: %v", err)
	}
	listAny, _ := d.squadList(ctx, nil)
	if len(listAny.(map[string]any)["squads"].([]store.Squad)) != 2 {
		t.Fatalf("expected 2 remaining preset squads after delete")
	}
}
