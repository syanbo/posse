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

func TestAppendRoleMemoryRefusesOverwriteOnUnreadableOrOversizedFile(t *testing.T) {
	d, _ := newTestDaemon(t)

	// 1. 文件超过 16 KiB 上限时，append 必须报错且逐字节保留原文件不覆盖
	oversizedID := "bot_oversized"
	oversizedPath, ok := d.roleMemoryPath(oversizedID)
	if !ok {
		t.Fatal("invalid oversized role id")
	}
	if err := os.MkdirAll(filepath.Dir(oversizedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	origOversized := strings.Repeat("- 保留历史记忆条目\n", 1000) // > 16 KiB
	if len(origOversized) <= maxRoleMemoryBytes {
		t.Fatalf("test fixture must exceed %d bytes, got %d", maxRoleMemoryBytes, len(origOversized))
	}
	if err := os.WriteFile(oversizedPath, []byte(origOversized), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.appendRoleMemory(oversizedID, "新增条目"); err == nil {
		t.Fatal("expected appendRoleMemory to fail on oversized MEMORY.md")
	}
	gotOversized, err := os.ReadFile(oversizedPath)
	if err != nil {
		t.Fatalf("read oversized MEMORY.md after failed append: %v", err)
	}
	if string(gotOversized) != origOversized {
		t.Fatalf("oversized MEMORY.md was modified/overwritten (len %d vs %d)", len(gotOversized), len(origOversized))
	}

	// 2. 文件存在但不可读（chmod 0000）时，append 必须报错且不覆盖原文件
	if os.Geteuid() != 0 {
		unreadableID := "bot_unreadable"
		unreadablePath, ok := d.roleMemoryPath(unreadableID)
		if !ok {
			t.Fatal("invalid unreadable role id")
		}
		if err := os.MkdirAll(filepath.Dir(unreadablePath), 0o700); err != nil {
			t.Fatal(err)
		}
		origUnreadable := "- 不可读但必须保留的原记忆\n"
		if err := os.WriteFile(unreadablePath, []byte(origUnreadable), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unreadablePath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadablePath, 0o600) })

		if _, _, err := d.appendRoleMemory(unreadableID, "新增条目"); err == nil {
			t.Fatal("expected appendRoleMemory to fail on unreadable MEMORY.md")
		}
		if err := os.Chmod(unreadablePath, 0o600); err != nil {
			t.Fatal(err)
		}
		gotUnreadable, err := os.ReadFile(unreadablePath)
		if err != nil {
			t.Fatalf("read unreadable MEMORY.md after failed append: %v", err)
		}
		if string(gotUnreadable) != origUnreadable {
			t.Fatalf("unreadable MEMORY.md was overwritten: got %q, want %q", string(gotUnreadable), origUnreadable)
		}
	}

	// 3. 文件不存在时正常新建，后续重复追加保持幂等去重
	freshID := "bot_fresh"
	got, _, err := d.appendRoleMemory(freshID, "首条记忆")
	if err != nil {
		t.Fatalf("appendRoleMemory(fresh): %v", err)
	}
	if got != "- 首条记忆" {
		t.Fatalf("fresh append got %q, want %q", got, "- 首条记忆")
	}
	got2, _, err := d.appendRoleMemory(freshID, "首条记忆")
	if err != nil {
		t.Fatalf("appendRoleMemory(dedup): %v", err)
	}
	if got2 != "- 首条记忆" {
		t.Fatalf("dedup append got %q, want %q", got2, "- 首条记忆")
	}
}
