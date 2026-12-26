package store

import (
	"database/sql"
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

func TestMigrateLegacyRolesToBots(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	// 构造旧版数据库：含 roles 表及 tasks/schedules/terminals/disc_members/discussions 旧列名
	_, err = rawDB.Exec(`
		CREATE TABLE roles (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			agent TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', effort TEXT NOT NULL DEFAULT '',
			permission TEXT NOT NULL DEFAULT 'ask', color INTEGER NOT NULL DEFAULT 0,
			avatar TEXT NOT NULL DEFAULT '', default_workspace_id TEXT NOT NULL DEFAULT '',
			readonly_hosts TEXT NOT NULL DEFAULT '', trusted_scripts TEXT NOT NULL DEFAULT '',
			skills TEXT NOT NULL DEFAULT '', write_paths TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
		);
		CREATE UNIQUE INDEX roles_name_nocase ON roles(LOWER(name));
		INSERT INTO roles(id,name,description,agent,permission,color,sort_order,created_at,updated_at)
			VALUES('role_legacy1','Legacy Bot','Old desc','claude','readonly',2,1,?,?);
		CREATE TABLE discussions (
			key TEXT PRIMARY KEY, host TEXT NOT NULL, local_id TEXT NOT NULL, title TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL DEFAULT '', project_name TEXT NOT NULL DEFAULT '',
			project_path TEXT NOT NULL DEFAULT '', workspace_id TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'active',
			rev INTEGER NOT NULL DEFAULT 0, msg_seq INTEGER NOT NULL DEFAULT 0, changed INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL, archived_at INTEGER, bot_role_id TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO discussions(key,host,local_id,title,status,created_at,bot_role_id)
			VALUES('self/d_old','self','d_old','Legacy Bot','active',?,'role_legacy1');
		CREATE TABLE disc_members (
			id TEXT PRIMARY KEY, discussion TEXT NOT NULL, name TEXT NOT NULL, role TEXT NOT NULL DEFAULT '',
			agent TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', effort TEXT NOT NULL DEFAULT '',
			workspace_id TEXT NOT NULL DEFAULT '', workspace_label TEXT NOT NULL DEFAULT '', config_version INTEGER NOT NULL DEFAULT 1,
			task_id TEXT NOT NULL DEFAULT '', worker TEXT NOT NULL DEFAULT '', worker_config INTEGER NOT NULL DEFAULT 0,
			paused TEXT NOT NULL DEFAULT '', recv_seq INTEGER NOT NULL DEFAULT 0, removed_at INTEGER,
			rev INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, owner TEXT NOT NULL DEFAULT '',
			generation INTEGER NOT NULL DEFAULT 0, role_id TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO disc_members(id,discussion,name,agent,created_at,role_id)
			VALUES('mb_old','self/d_old','Legacy Bot','claude',?,'role_legacy1');
	`, now, now, now, now)
	if err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer s.Close()

	bot, err := s.Bot("role_legacy1")
	if err != nil || bot.Name != "Legacy Bot" || bot.Permission != BotPermReadOnly {
		t.Fatalf("migrated bot = %+v, err=%v", bot, err)
	}
	dm, err := s.ActiveBotChat("role_legacy1")
	if err != nil || dm.Key != "self/d_old" || dm.BotID != "role_legacy1" {
		t.Fatalf("migrated ActiveBotChat = %+v, err=%v", dm, err)
	}
	m, err := s.Member("mb_old")
	if err != nil || m.BotID != "role_legacy1" {
		t.Fatalf("migrated member = %+v, err=%v", m, err)
	}
}
