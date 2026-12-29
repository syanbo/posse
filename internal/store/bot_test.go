package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestBotsCRUDAndReorder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	// 准备项目和工作区，验证删除项目/工作区时自动清空机器人的默认工作区引用
	if err := s.AddProject(Project{ID: "p1", Name: "Demo", Path: "/tmp/demo", Kind: "folder", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspace(Workspace{ID: "w1", ProjectID: "p1", Name: "main", Path: "/tmp/demo", Kind: "main", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	// 空名称拒绝
	if _, err := s.SaveBot(Bot{Name: "   "}); !errors.Is(err, ErrBotNameEmpty) {
		t.Fatalf("empty name err = %v, want ErrBotNameEmpty", err)
	}

	// 负数 Color 安全归一化
	b1, err := s.SaveBot(Bot{
		Name:               "Architect",
		Description:        "Design systems and plans",
		Agent:              "claude",
		Model:              "claude-opus-5-5",
		Effort:             "high",
		Permission:         BotPermReadOnly,
		Color:              -1,
		DefaultWorkspaceID: "w1",
		ReadOnlyHosts:      []string{"sentry.example.com"},
		TrustedScripts:     []string{"/usr/local/bin/diag.sh"},
		AllowedMCPServers:  []string{"analytics-lab"},
	})
	if err != nil {
		t.Fatalf("SaveBot b1: %v", err)
	}
	if b1.ID == "" || b1.SortOrder != 1 || b1.Color != 5 {
		t.Fatalf("unexpected b1: %+v", b1)
	}

	// 不存在的非空 ID 禁止直接插入
	if _, err := s.SaveBot(Bot{ID: "bot_missing", Name: "Ghost"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing ID err = %v, want ErrNotFound", err)
	}

	// 同名（忽略大小写）禁止重复
	if _, err := s.SaveBot(Bot{Name: "architect", Permission: BotPermAsk}); !errors.Is(err, ErrBotNameTaken) {
		t.Fatalf("duplicate name err = %v, want ErrBotNameTaken", err)
	}

	b2, err := s.SaveBot(Bot{
		Name:       b1.ID, // 故意用 b1 的 ID 作名称，验证 FindBot 精确匹配 ID 优先
		Agent:      "codex",
		Permission: BotPermAsk,
		Color:      2,
	})
	if err != nil {
		t.Fatalf("SaveBot b2: %v", err)
	}
	if b2.SortOrder != 2 {
		t.Fatalf("b2.SortOrder = %d, want 2", b2.SortOrder)
	}

	// FindBot 精确 ID 优先，也支持忽略大小写名称
	foundByID, err := s.FindBot(b1.ID)
	if err != nil || foundByID.ID != b1.ID {
		t.Fatalf("FindBot(b1.ID) = %+v, err=%v", foundByID, err)
	}
	foundByName, err := s.FindBot("ARCHITECT")
	if err != nil || foundByName.ID != b1.ID || !slices.Equal(foundByName.ReadOnlyHosts, []string{"sentry.example.com"}) || !slices.Equal(foundByName.AllowedMCPServers, []string{"analytics-lab"}) {
		t.Fatalf("FindBot(ARCHITECT) = %+v, err=%v", foundByName, err)
	}

	// 删除工作区后自动清空机器人默认工作区
	if err := s.DeleteWorkspace("w1"); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	afterDelWS, err := s.Bot(b1.ID)
	if err != nil || afterDelWS.DefaultWorkspaceID != "" {
		t.Fatalf("DefaultWorkspaceID after DeleteWorkspace = %q, err=%v", afterDelWS.DefaultWorkspaceID, err)
	}

	// 更新保留 CreatedAt 和 SortOrder
	b1Updated, err := s.SaveBot(Bot{
		ID:          b1.ID,
		Name:        "System Architect",
		Description: "Updated",
		Agent:       "claude",
		Permission:  BotPermReadOnly,
		Color:       3,
	})
	if err != nil {
		t.Fatalf("update b1: %v", err)
	}
	if b1Updated.SortOrder != b1.SortOrder || b1Updated.CreatedAt.UnixMilli() != b1.CreatedAt.UnixMilli() {
		t.Fatalf("update lost metadata: got %+v, orig %+v", b1Updated, b1)
	}

	// 重排顺序
	if err := s.ReorderBots([]string{b2.ID, b1.ID}); err != nil {
		t.Fatalf("ReorderBots: %v", err)
	}
	list, err := s.Bots()
	if err != nil || len(list) != 2 || list[0].ID != b2.ID || list[1].ID != b1.ID {
		t.Fatalf("Bots after reorder = %+v, err=%v", list, err)
	}

	// 删除
	if err := s.DeleteBot(b1.ID); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}
	if err := s.DeleteBot(b1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteBot = %v, want ErrNotFound", err)
	}
}

func TestInsertBotWithPresetIDAndConflict(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	presetID := NewID("bot_")
	b1, err := s.InsertBot(Bot{
		ID:                presetID,
		Name:              "Reviewer",
		Agent:             "codex",
		Permission:        BotPermReadOnly,
		Color:             2,
		ReadOnlyHosts:     []string{"api.github.com"},
		AllowedMCPServers: []string{"github"},
	})
	if err != nil {
		t.Fatalf("InsertBot b1: %v", err)
	}
	if b1.ID != presetID || b1.SortOrder != 1 {
		t.Fatalf("unexpected b1: %+v", b1)
	}
	// 同名忽略大小写冲突
	if _, err := s.InsertBot(Bot{ID: NewID("bot_"), Name: "reviewer"}); !errors.Is(err, ErrBotNameTaken) {
		t.Fatalf("duplicate InsertBot err = %v, want ErrBotNameTaken", err)
	}
	// 空名拒绝
	if _, err := s.InsertBot(Bot{ID: NewID("bot_"), Name: "   "}); !errors.Is(err, ErrBotNameEmpty) {
		t.Fatalf("empty name InsertBot err = %v, want ErrBotNameEmpty", err)
	}
}
