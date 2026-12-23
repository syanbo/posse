package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
		Permission: store.BotPermReadOnly,
		Color:      3,
		Memory:     &initMem,
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave with memory: %v", err)
	}
	saved := res.(roleSaveResult).Bot

	memPath := filepath.Join(d.cfg.Home, "bots", saved.ID, "MEMORY.md")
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
		Member:     store.Member{ID: "m_1", Name: saved.Name, Agent: "claude", Role: "Review", BotID: saved.ID},
		Exec:       store.Execution{ID: "x_1"},
		Members:    []store.Member{{ID: "m_1", Name: saved.Name, Agent: "claude", Role: "Review", BotID: saved.ID}},
		Bots:       []store.Bot{saved},
		BotMemory:  d.roleMemorySection(saved.ID),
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
		t.Fatalf("writeBotMemory: %v", err)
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
