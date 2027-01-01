// Package store 持久化项目、工作区和终端记录。终端的运行态在内存里，
// 这里只留元数据，常驻进程重启后据此标记失联的终端。
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrWorkerManaged = errors.New("worker is managed by discussion")
	ErrWorkerBusy    = errors.New("worker has active task or schedule run")
)

type Store struct {
	db     *sql.DB
	readDB *sql.DB // WAL 独立只读连接池（query_only=1），隔离写事务阻塞与高频轮询查询
	// self 是本机安装身份的指纹（局域网协作分本机和别人的 Agent）；首次建讨论、加入时才生成，所以会在运行中设上
	self atomic.Pointer[string]
}

func (s *Store) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// SetSelf 记下本机安装身份；没有身份（还没建过讨论）时为空。
func (s *Store) SetSelf(fp string) { s.self.Store(&fp) }

// Self 是 SetSelf 记下的本机身份。
func (s *Store) Self() string {
	if p := s.self.Load(); p != nil {
		return *p
	}
	return ""
}

type Project struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Path           string    `json:"path"`
	Kind           string    `json:"kind"` // folder | git
	SetupScript    string    `json:"setupScript,omitempty"`
	SetupTrustHash string    `json:"setupTrustHash,omitempty"` // 已由用户明确信任的仓库 .posse/worktree-setup SHA-256
	SingleRepo     bool      `json:"singleRepo,omitempty"`     // 关掉"识别多个 Git 仓库"，只认项目目录所在的仓库；存成关掉，旧常驻进程不带这个字段时照默认的开着
	SortOrder      int       `json:"sortOrder,omitempty"`      // 侧栏项目排序序号（从 1 起，0 表示未手动排过序，按名称排在末尾）
	CreatedAt      time.Time `json:"createdAt"`
}

type Workspace struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Kind      string `json:"kind"` // main | folder | worktree
	Branch    string `json:"branch,omitempty"`
	BaseRef   string `json:"baseRef,omitempty"`
	// Repos 是多仓库目录上的 worktree 工作区里的各个仓库；这时 Branch 是各仓库共用的分支，BaseRef 为空
	Repos     []WorkspaceRepo `json:"repos,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// WorkspaceRepo 是多仓库 worktree 工作区里的一个仓库。
type WorkspaceRepo struct {
	Path   string `json:"path"`   // 在工作区（也是在项目目录）里的相对路径，斜杠分隔
	Source string `json:"source"` // 项目里那个仓库的根目录（解析过软链），git worktree 命令在这里执行
	Base   string `json:"base"`   // 建 worktree 时从哪个分支开出来，合并时合回这里
}

type Terminal struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspaceId"`
	Title         string     `json:"title,omitempty"` // 用户给标签起的名字，空是默认（会话标题或终端标题）
	Command       []string   `json:"command"`
	Agent         string     `json:"agent,omitempty"`
	BotID         string     `json:"botId,omitempty"`         // 可选：以全局机器人启动的独立终端归属机器人 ID
	SessionID     string     `json:"sessionId,omitempty"`     // agent 的会话，重启后按它续接
	Model         string     `json:"model,omitempty"`         // 当前或最后一次会话使用的模型，重启/恢复时沿用
	Effort        string     `json:"effort,omitempty"`        // 当前或最后一次会话使用的思考深度
	Fast          *bool      `json:"fast,omitempty"`          // 启动时显式覆盖的快速模式（nil 表示沿用默认）
	Permission    string     `json:"permission,omitempty"`    // 单终端显式覆盖的权限档位（ask | skip），空串表示沿用全局或托管策略
	Cwd           string     `json:"cwd,omitempty"`           // 前台程序最后所在的目录，重启后在这里恢复
	Dir           string     `json:"dir,omitempty"`           // 启动时的原始目录（用于聊天子目录归属，不随前台 cd 改变）
	Label         string     `json:"label,omitempty"`         // 旧版可读的显示名（显式会话标题优先，否则兜底标题）
	SessionTitle  string     `json:"sessionTitle,omitempty"`  // 显式会话标题，优先级高于任务标题
	FallbackTitle string     `json:"fallbackTitle,omitempty"` // 原始兜底标题（OSC / Grok / 退出兜底），优先级低于任务标题
	Pinned        bool       `json:"pinned,omitempty"`        // 已固定在侧栏：关闭标签后停进程并保留为 parked，点击再恢复
	RunGen        int64      `json:"-"`                       // 运行代次：每次启动或恢复递增，防止旧进程退出/关闭覆盖新实例
	ResumeToken   string     `json:"-"`                       // 本次休眠恢复尝试的唯一令牌，随热交接和共享库保留
	State         string     `json:"state"`                   // running | exited | lost（重启待恢复）| parked（固定休眠）
	ExitCode      *int       `json:"exitCode,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	EndedAt       *time.Time `json:"endedAt,omitempty"`
}

// terminals 的 exit_code、ended_at 不再写也不读，列留着：交接失败时旧进程接着用新进程打开过的库、降级到旧版时，
// 旧进程记退出还写这两列，删掉的话它报 no such column，终端一直记着 running，下次启动被当成丢失恢复成新 shell。
const schema = `
CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL UNIQUE,
	path TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL,
	setup_script TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS workspaces (
	id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	path TEXT NOT NULL,
	kind TEXT NOT NULL,
	branch TEXT NOT NULL DEFAULT '',
	base_ref TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	UNIQUE(project_id, name)
);
CREATE TABLE IF NOT EXISTS terminals (
	id TEXT PRIMARY KEY,
	workspace_id TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	command TEXT NOT NULL,
	agent TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	-- unused: kept for older daemons that still write them (failed handoff, downgrade)
	exit_code INTEGER,
	created_at INTEGER NOT NULL,
	ended_at INTEGER
);
CREATE INDEX IF NOT EXISTS terminals_workspace ON terminals(workspace_id);
`

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=cache_size(-2000)&_pragma=temp_store(2)")
	if err != nil {
		return nil, err
	}
	// 单写者足够，也避免 SQLITE_BUSY
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + taskSchema + traceSchema + discussionSchema + discTraceSchema + antigravitySchema + larkSchema + botSchema + scheduleSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := addColumn(db, "workspaces", "repos", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := addColumn(db, "projects", "single_repo", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := addColumn(db, "projects", "sort_order", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := addColumn(db, "schedule_runs", "owned_workspace", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	for _, c := range [][2]string{{"projects", "setup_trust_hash"}, {"tasks", "model"}, {"tasks", "effort"}, {"tasks", "discussion_id"}, {"tasks", "bot_id"}, {"tasks", "permission"}, {"tasks", "sandbox"}, {"schedules", "bot_id"}, {"schedules", "sandbox"}, {"terminals", "bot_id"}, {"terminals", "session_id"}, {"terminals", "model"}, {"terminals", "effort"}, {"terminals", "permission"}, {"terminals", "cwd"}, {"terminals", "dir"}, {"terminals", "label"}, {"terminals", "session_title"}, {"terminals", "fallback_title"}, {"terminals", "session_title_key"}, {"terminals", "resume_token"}, {"messages", "outcome"}, {"bots", "sandbox"}, {"bots", "write_paths"}, {"bots", "allowed_mcp_servers"}, {"bots", "allowed_plugins"}} {
		if err := addColumn(db, c[0], c[1], "TEXT NOT NULL DEFAULT ''"); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	for _, c := range [][2]string{{"tasks", "fast"}, {"terminals", "fast"}} {
		if err := addColumn(db, c[0], c[1], "INTEGER"); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	for _, c := range [][3]string{
		{"terminals", "pinned", "INTEGER NOT NULL DEFAULT 0"},
		{"terminals", "run_gen", "INTEGER NOT NULL DEFAULT 0"},
		{"schedules", "session_mode", "TEXT NOT NULL DEFAULT 'new'"},
		{"schedules", "session_worker", "TEXT NOT NULL DEFAULT ''"},
		{"schedules", "session_runs", "INTEGER NOT NULL DEFAULT 0"},
		{"schedules", "sort_order", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumn(db, c[0], c[1], c[2]); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO antigravity_session_dirs(session_id,cwd) ` + antigravityTerminalDirs); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	for _, c := range [][3]string{
		{"disc_members", "owner", "TEXT NOT NULL DEFAULT ''"}, {"disc_members", "generation", "INTEGER NOT NULL DEFAULT 0"},
		{"disc_messages", "author_id", "TEXT NOT NULL DEFAULT ''"}, {"disc_messages", "key_by", "TEXT NOT NULL DEFAULT ''"},
		{"disc_executions", "owner", "TEXT NOT NULL DEFAULT ''"}, {"disc_executions", "generation", "INTEGER NOT NULL DEFAULT 0"},
		{"disc_members", "client_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_messages", "choices", "TEXT NOT NULL DEFAULT ''"},
		{"disc_executions", "root", "TEXT NOT NULL DEFAULT ''"}, {"disc_executions", "depth", "INTEGER NOT NULL DEFAULT 0"},
		{"discussions", "summary", "TEXT NOT NULL DEFAULT ''"}, {"discussions", "summary_seq", "INTEGER NOT NULL DEFAULT 0"},
		{"discussions", "summary_by", "TEXT NOT NULL DEFAULT ''"}, {"discussions", "summary_at", "INTEGER NOT NULL DEFAULT 0"},
		{"discussions", "client_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_messages", "targets", "TEXT NOT NULL DEFAULT ''"},
		{"disc_messages", "multi", "INTEGER NOT NULL DEFAULT 0"},
		{"disc_members", "bot_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "permission", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "sandbox", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "context_since_seq", "INTEGER NOT NULL DEFAULT 0"},
		{"messages", "client_id", "TEXT NOT NULL DEFAULT ''"},
		{"lark_bindings", "exclusive", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_bindings", "is_owner", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_bindings", "last_ctx_msg_id", "TEXT NOT NULL DEFAULT ''"},
		{"lark_cards", "thread_id", "TEXT NOT NULL DEFAULT ''"},
		{"lark_cards", "actions", "TEXT NOT NULL DEFAULT ''"},
		{"lark_cards", "acted_action", "TEXT NOT NULL DEFAULT ''"},
		{"lark_cards", "card_spec", "TEXT NOT NULL DEFAULT ''"},
		{"bots", "avatar", "TEXT NOT NULL DEFAULT ''"},
		{"discussions", "bot_id", "TEXT NOT NULL DEFAULT ''"},
		{"discussions", "workspace_pinned", "INTEGER NOT NULL DEFAULT 0"},
		{"discussions", "parent_key", "TEXT NOT NULL DEFAULT ''"},
		{"discussions", "queue_paused", "INTEGER NOT NULL DEFAULT 0"},
		{"discussions", "queue_pause_reason", "TEXT NOT NULL DEFAULT ''"},
		{"discussions", "queue_pause_error", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_agent", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_session_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_transcript_path", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_cwd", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_sync_session_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_sync_turn_key", "TEXT NOT NULL DEFAULT ''"},
		{"disc_members", "native_sync_offset", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumn(db, c[0], c[1], c[2]); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	// 初始执行的唯一约束改成 (message, member)，允许一条消息同时 @ 多位成员各排一轮。
	if _, err := db.Exec(`DROP INDEX IF EXISTS disc_messages_answer; DROP INDEX IF EXISTS disc_executions_request;
		CREATE UNIQUE INDEX IF NOT EXISTS disc_executions_request2 ON disc_executions(message, member) WHERE retry_of = '';
		CREATE UNIQUE INDEX IF NOT EXISTS disc_members_client ON disc_members(discussion, owner, client_id) WHERE client_id <> '';
		CREATE UNIQUE INDEX IF NOT EXISTS discussions_client ON discussions(client_id) WHERE client_id <> '';
		CREATE INDEX IF NOT EXISTS disc_members_bot ON disc_members(bot_id) WHERE bot_id != '';
		CREATE INDEX IF NOT EXISTS discussions_bot ON discussions(bot_id) WHERE bot_id != '';
		CREATE INDEX IF NOT EXISTS tasks_discussion ON tasks(discussion_id) WHERE discussion_id != '';`); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if _, err := db.Exec(`DROP TABLE IF EXISTS role_squads;
		DROP TABLE IF EXISTS collab_accepts;
		DROP TABLE IF EXISTS collab_add_workspaces;
		DROP TABLE IF EXISTS collab_events;
		DROP TABLE IF EXISTS collab_intents;
		DROP TABLE IF EXISTS collab_invites;
		DROP TABLE IF EXISTS collab_joined;
		DROP TABLE IF EXISTS collab_outbox;
		DROP TABLE IF EXISTS collab_people;
		DROP TABLE IF EXISTS collab_requests;
		DROP TABLE IF EXISTS collab_uploads;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate drop retired tables: %w", err)
	}
	if hasMirror, err := hasColumn(db, "discussions", "mirror"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate check discussions.mirror: %w", err)
	} else if hasMirror {
		if _, err := db.Exec(`
			DELETE FROM disc_exec_trace WHERE exec_id IN (SELECT id FROM disc_executions WHERE discussion IN (SELECT key FROM discussions WHERE mirror=1));
			DELETE FROM disc_executions WHERE discussion IN (SELECT key FROM discussions WHERE mirror=1);
			DELETE FROM disc_messages WHERE discussion IN (SELECT key FROM discussions WHERE mirror=1);
			DELETE FROM disc_members WHERE discussion IN (SELECT key FROM discussions WHERE mirror=1);
			DELETE FROM lark_cards WHERE discussion_key IN (SELECT key FROM discussions WHERE mirror=1);
			DELETE FROM lark_bindings WHERE discussion_key IN (SELECT key FROM discussions WHERE mirror=1);
			DELETE FROM discussions WHERE mirror=1;`); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate purge mirror discussions: %w", err)
		}
	}
	for _, c := range [][2]string{
		{"discussions", "mirror"},
		{"discussions", "shared"},
		{"discussions", "squad_mode"},
		{"discussions", "pipeline_order"},
		{"discussions", "lead_member_id"},
		{"discussions", "auto_handoff"},
		{"disc_executions", "trigger_exec"},
		{"disc_executions", "pipeline_step"},
		{"disc_messages", "mention"},
		{"disc_messages", "mention_name"},
		{"disc_members", "access"},
		{"disc_members", "own_config"},
	} {
		if err := dropColumn(db, c[0], c[1]); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate drop %s.%s: %w", c[0], c[1], err)
		}
	}
	var hasCoordNotifiedCol int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('task_origins') WHERE name='coord_notified_at'`).Scan(&hasCoordNotifiedCol); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate check task_origins.coord_notified_at: %w", err)
	}
	for _, c := range [][3]string{
		{"disc_members", "apply_pending", "INTEGER NOT NULL DEFAULT 0"},
		{"disc_executions", "queue_order", "INTEGER NOT NULL DEFAULT 0"},
		{"disc_executions", "caller_open_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_executions", "caller_app_id", "TEXT NOT NULL DEFAULT ''"},
		{"disc_executions", "trust", "TEXT NOT NULL DEFAULT ''"},
		{"disc_messages", "card_json", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "thread_id", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "retry_of", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "trust", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "caller_open_id", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "stopped_by", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "stopped_by_name", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "retried_by", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "retried_by_name", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "coord_notified_at", "INTEGER"},
		{"task_origins", "coord_notified_exec", "TEXT NOT NULL DEFAULT ''"},
		{"task_origins", "local_only", "INTEGER NOT NULL DEFAULT 0"},
		{"disc_native_sync_digests", "exec_id", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "generation", "INTEGER NOT NULL DEFAULT 1"},
		{"lark_task_runs", "app_id", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "execution_id", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "execution_created_at", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "start_accepted", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_task_runs", "stop_requested", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_task_runs", "reported_exec_state", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "pause_seq", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_task_runs", "turn_finished", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_task_runs", "pending_question_text", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "decided_terminal_state", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "confirmed_terminal_state", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "last_write_error", "TEXT NOT NULL DEFAULT ''"},
		{"lark_task_runs", "write_retry_count", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_task_runs", "next_retry_at", "INTEGER NOT NULL DEFAULT 0"},
		{"lark_task_runs", "question_comments", "TEXT NOT NULL DEFAULT ''"}} {
		if err := addColumn(db, c[0], c[1], c[2]); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	if hasCoordNotifiedCol == 0 {
		// 老库首次升级新增 coord_notified_at 时，仅将存量已结束记录记为已通知，避免把历史已停任务一次性灌进协调者下一轮上下文，
		// 同时保留升级瞬间仍在运行中的在途任务（如热交接前刚重试启动的任务）正常参与通知。
		if _, err := db.Exec(`UPDATE task_origins SET coord_notified_at = created_at WHERE coord_notified_at IS NULL AND task_id IN (SELECT id FROM tasks WHERE status != 'running')`); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate task_origins coord_notified_at: %w", err)
		}
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS task_origins_retry_of ON task_origins(retry_of) WHERE retry_of != '';
		CREATE INDEX IF NOT EXISTS disc_native_sync_digests_exec ON disc_native_sync_digests(exec_id) WHERE exec_id != '';`); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate task_origins_retry_of: %w", err)
	}
	if err := mergeCursorIntoGrok(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	readDB := db
	if !isMemorySQLitePath(path) {
		readDB, err = sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=cache_size(-2000)&_pragma=temp_store(2)")
		if err != nil {
			db.Close()
			return nil, err
		}
		readDB.SetMaxOpenConns(4)
	}
	return &Store{db: db, readDB: readDB}, nil
}

func isMemorySQLitePath(path string) bool {
	return path == ":memory:" || strings.HasPrefix(path, ":memory:") || strings.Contains(path, "mode=memory")
}

// mergeCursorIntoGrok 把记录里的 cursor 改成 grok：Cursor CLI 已与 Grok CLI 合并，Posse 只认 grok。
// 每次打开都跑一遍，交接期间旧常驻进程后写进来的也能改掉。
func mergeCursorIntoGrok(db *sql.DB) error {
	for _, c := range [][2]string{
		{"terminals", "agent"}, {"tasks", "agent"}, {"disc_members", "agent"}, {"disc_messages", "author_agent"},
		{"disc_executions", "agent"}, {"disc_exec_trace", "agent"}, {"bots", "agent"}, {"lark_bindings", "agent"}, {"traces", "agent"}, {"schedules", "agent"},
	} {
		if _, err := db.Exec(`UPDATE ` + c[0] + ` SET ` + c[1] + `='grok' WHERE ` + c[1] + `='cursor'`); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error {
	var rerr error
	if s.readDB != nil && s.readDB != s.db {
		rerr = s.readDB.Close()
	}
	if err := s.db.Close(); err != nil {
		return err
	}
	return rerr
}

// hasColumn 报告指定表当前是否包含某列。
func hasColumn(db *sql.DB, table, column string) (bool, error) {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, table, column).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// addColumn 给旧库补上后来加的列；CREATE TABLE IF NOT EXISTS 不会改已有的表。
func addColumn(db *sql.DB, table, column, decl string) error {
	ok, err := hasColumn(db, table, column)
	if err != nil || ok {
		return err
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	return err
}

// dropColumn 物理删除已退役的旧列（幂等）。
func dropColumn(db *sql.DB, table, column string) error {
	ok, err := hasColumn(db, table, column)
	if err != nil || !ok {
		return err
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` DROP COLUMN ` + column)
	return err
}

func NewID(prefix string) string {
	b := make([]byte, 4)
	rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func ms(t time.Time) int64     { return t.UnixMilli() }
func fromMS(v int64) time.Time { return time.UnixMilli(v) }

// --- projects

func (s *Store) AddProject(p Project) error {
	_, err := s.db.Exec(`INSERT INTO projects(id,name,path,kind,setup_script,setup_trust_hash,single_repo,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		p.ID, p.Name, p.Path, p.Kind, p.SetupScript, p.SetupTrustHash, p.SingleRepo, ms(p.CreatedAt))
	return err
}

func (s *Store) UpdateProject(p Project) error {
	_, err := s.db.Exec(`UPDATE projects SET name=?, kind=?, setup_script=?, setup_trust_hash=?, single_repo=? WHERE id=?`,
		p.Name, p.Kind, p.SetupScript, p.SetupTrustHash, p.SingleRepo, p.ID)
	return err
}

// SetProjectSetupTrustHash 更新项目已信任的仓库 .posse/worktree-setup 内容 SHA-256（空串表示清除信任）。
func (s *Store) SetProjectSetupTrustHash(id, hash string) error {
	_, err := s.db.Exec(`UPDATE projects SET setup_trust_hash=? WHERE id=?`, hash, id)
	return err
}

// SetProjectPath 改项目目录（目录在外面挪了地方，重新指定）。
func (s *Store) SetProjectPath(id, path string) error {
	_, err := s.db.Exec(`UPDATE projects SET path=? WHERE id=?`, path, id)
	return err
}

func (s *Store) DeleteProject(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE bots SET default_workspace_id='' WHERE default_workspace_id IN (SELECT id FROM workspaces WHERE project_id=?)`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM projects WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var created int64
	err := row.Scan(&p.ID, &p.Name, &p.Path, &p.Kind, &p.SetupScript, &p.SetupTrustHash, &p.SingleRepo, &p.SortOrder, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	p.CreatedAt = fromMS(created)
	return p, err
}

const projectCols = `id,name,path,kind,setup_script,setup_trust_hash,single_repo,sort_order,created_at`

func (s *Store) Projects() ([]Project, error) {
	return s.ProjectsContext(context.Background())
}

func (s *Store) ProjectsContext(ctx context.Context) ([]Project, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT `+projectCols+` FROM projects ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, LOWER(name), name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ReorderProjects 原子更新项目的展示顺序：ids 中存在的项目依次编号 1..N，未列出但仍在库中的项目按现有顺序续排在末尾。
func (s *Store) ReorderProjects(ids []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT id FROM projects ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, LOWER(name), name`)
	if err != nil {
		return err
	}
	existing := make([]string, 0)
	exists := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		existing = append(existing, id)
		exists[id] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	ordered := make([]string, 0, len(existing))
	seen := make(map[string]bool, len(existing))
	for _, id := range ids {
		if exists[id] && !seen[id] {
			seen[id] = true
			ordered = append(ordered, id)
		}
	}
	for _, id := range existing {
		if !seen[id] {
			ordered = append(ordered, id)
		}
	}
	for i, id := range ordered {
		if _, err := tx.Exec(`UPDATE projects SET sort_order=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FindProject 按 id、名称或路径查找。
func (s *Store) FindProject(sel string) (Project, error) {
	return s.FindProjectContext(context.Background(), sel)
}

func (s *Store) FindProjectContext(ctx context.Context, sel string) (Project, error) {
	return scanProject(s.reader().QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE id=? OR name=? OR path=? LIMIT 1`, sel, sel, sel))
}

// --- workspaces

func (s *Store) AddWorkspace(w Workspace) error {
	var repos []byte
	if len(w.Repos) > 0 {
		repos, _ = json.Marshal(w.Repos)
	}
	_, err := s.db.Exec(`INSERT INTO workspaces(id,project_id,name,path,kind,branch,base_ref,repos,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		w.ID, w.ProjectID, w.Name, w.Path, w.Kind, w.Branch, w.BaseRef, string(repos), ms(w.CreatedAt))
	return err
}

// SetWorkspacePath 改工作区的目录和分支（目录在外面挪了地方，重新指定）。
func (s *Store) SetWorkspacePath(id, path, branch string) error {
	_, err := s.db.Exec(`UPDATE workspaces SET path=?, branch=? WHERE id=?`, path, branch, id)
	return err
}

func (s *Store) DeleteWorkspace(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE bots SET default_workspace_id='' WHERE default_workspace_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM workspaces WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

const workspaceCols = `id,project_id,name,path,kind,branch,base_ref,repos,created_at`

func scanWorkspace(row interface{ Scan(...any) error }) (Workspace, error) {
	var w Workspace
	var created int64
	var repos string
	err := row.Scan(&w.ID, &w.ProjectID, &w.Name, &w.Path, &w.Kind, &w.Branch, &w.BaseRef, &repos, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return w, ErrNotFound
	}
	if repos != "" {
		json.Unmarshal([]byte(repos), &w.Repos)
	}
	w.CreatedAt = fromMS(created)
	return w, err
}

func (s *Store) Workspaces(projectID string) ([]Workspace, error) {
	return s.WorkspacesContext(context.Background(), projectID)
}

func (s *Store) WorkspacesContext(ctx context.Context, projectID string) ([]Workspace, error) {
	q := `SELECT ` + workspaceCols + ` FROM workspaces`
	var args []any
	if projectID != "" {
		q += ` WHERE project_id=?`
		args = append(args, projectID)
	}
	rows, err := s.reader().QueryContext(ctx, q+` ORDER BY created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkspaceCounts 返回每个项目的工作区数量，没有工作区的项目不在其中。
func (s *Store) WorkspaceCounts() (map[string]int, error) {
	return s.WorkspaceCountsContext(context.Background())
}

func (s *Store) WorkspaceCountsContext(ctx context.Context) (map[string]int, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT project_id, COUNT(*) FROM workspaces GROUP BY project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (s *Store) Workspace(id string) (Workspace, error) {
	return s.WorkspaceContext(context.Background(), id)
}

func (s *Store) WorkspaceContext(ctx context.Context, id string) (Workspace, error) {
	return scanWorkspace(s.reader().QueryRowContext(ctx, `SELECT `+workspaceCols+` FROM workspaces WHERE id=?`, id))
}

// FindWorkspaces 按 id、名称或 "项目/名称" 查找，名称可能重名所以返回多个。
func (s *Store) FindWorkspaces(sel string) ([]Workspace, error) {
	return s.FindWorkspacesContext(context.Background(), sel)
}

func (s *Store) FindWorkspacesContext(ctx context.Context, sel string) ([]Workspace, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT w.id,w.project_id,w.name,w.path,w.kind,w.branch,w.base_ref,w.repos,w.created_at
		FROM workspaces w JOIN projects p ON p.id=w.project_id
		WHERE w.id=? OR w.name=? OR p.name||'/'||w.name=? ORDER BY w.created_at`, sel, sel, sel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// --- terminals

func fastToSQL(b *bool) any {
	if b == nil {
		return nil
	}
	if *b {
		return 1
	}
	return 0
}

func fastFromSQL(n sql.NullInt64) *bool {
	if !n.Valid {
		return nil
	}
	v := n.Int64 != 0
	return &v
}

func (s *Store) AddTerminal(t Terminal) error {
	cmd, _ := json.Marshal(t.Command)
	dir := t.Dir
	if dir == "" {
		dir = t.Cwd
	}
	runGen := t.RunGen
	if runGen <= 0 {
		runGen = 1
	}
	_, err := s.db.Exec(`INSERT INTO terminals(id,workspace_id,title,command,agent,bot_id,session_id,model,effort,fast,permission,cwd,dir,pinned,run_gen,state,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.WorkspaceID, t.Title, string(cmd), t.Agent, t.BotID, t.SessionID, t.Model, t.Effort, fastToSQL(t.Fast), t.Permission, t.Cwd, dir, t.Pinned, runGen, t.State, ms(t.CreatedAt))
	if err == nil && t.BotID != "" && t.SessionID != "" {
		s.recordBotSessionRef(t.BotID, t.SessionID, "")
	}
	return err
}

func resumeTitleKey(agent, sessionID, label string) string {
	return agent + "\x00" + sessionID + "\x00" + label
}

// SetTerminalResume 记下重启后恢复要用的 agent、会话和目录，以及恢复前显示的会话标题与兜底名称。
// label 保留旧版显示名语义（显式会话标题优先，其次兜底标题），session_title 与 fallback_title 独立存储，
// 并经 session_title_key 绑定当前 agent/session_id/label，旧版覆盖恢复记录后新版读出会自动失效旧元数据。
func (s *Store) SetTerminalResume(id, agent, sessionID, cwd, fallback, sessionTitle string) error {
	return s.SetTerminalResumeModel(id, agent, sessionID, cwd, fallback, sessionTitle, "", "", nil)
}

// SetTerminalResumeModel 同 SetTerminalResume，同时落盘当前会话的模型、思考深度与快速模式覆盖。
func (s *Store) SetTerminalResumeModel(id, agent, sessionID, cwd, fallback, sessionTitle, model, effort string, fast *bool) error {
	displayLabel := sessionTitle
	if displayLabel == "" {
		displayLabel = fallback
	}
	var key string
	if sessionTitle != "" || fallback != "" {
		key = resumeTitleKey(agent, sessionID, displayLabel)
	}
	_, err := s.db.Exec(`UPDATE terminals SET agent=?, session_id=?, model=?, effort=?, fast=?, cwd=?, label=?, session_title=?, fallback_title=?, session_title_key=? WHERE id=?`,
		agent, sessionID, model, effort, fastToSQL(fast), cwd, displayLabel, sessionTitle, fallback, key, id)
	if err == nil && sessionID != "" {
		s.recordBotSessionRefForTerminal(id, sessionID)
	}
	return err
}

// SetTerminalResumeGen 仅在终端仍处于指定运行代次且为 running 时更新恢复元数据，防止旧进程回调覆写恢复后的新会话。
func (s *Store) SetTerminalResumeGen(id string, runGen int64, agent, sessionID, cwd, fallback, sessionTitle string) (bool, error) {
	return s.SetTerminalResumeModelGen(id, runGen, agent, sessionID, cwd, fallback, sessionTitle, "", "", nil)
}

// SetTerminalResumeModelGen 同 SetTerminalResumeGen，同时落盘当前会话的模型、思考深度与快速模式覆盖。
func (s *Store) SetTerminalResumeModelGen(id string, runGen int64, agent, sessionID, cwd, fallback, sessionTitle, model, effort string, fast *bool) (bool, error) {
	displayLabel := sessionTitle
	if displayLabel == "" {
		displayLabel = fallback
	}
	var key string
	if sessionTitle != "" || fallback != "" {
		key = resumeTitleKey(agent, sessionID, displayLabel)
	}
	res, err := s.db.Exec(`UPDATE terminals SET agent=?, session_id=?, model=?, effort=?, fast=?, cwd=?, label=?, session_title=?, fallback_title=?, session_title_key=? WHERE id=? AND run_gen=? AND state='running'`,
		agent, sessionID, model, effort, fastToSQL(fast), cwd, displayLabel, sessionTitle, fallback, key, id, runGen)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n > 0 && sessionID != "" {
		s.recordBotSessionRefForTerminal(id, sessionID)
	}
	return n > 0, err
}

// ReviveTerminal 把恢复了的终端改回运行中，并同步更新目录、标题与校验键；名字、原始目录和创建时间不变。
func (s *Store) ReviveTerminal(id string, command []string, agent, sessionID, cwd, fallback, sessionTitle string) error {
	cmd, _ := json.Marshal(command)
	displayLabel := sessionTitle
	if displayLabel == "" {
		displayLabel = fallback
	}
	var key string
	if sessionTitle != "" || fallback != "" {
		key = resumeTitleKey(agent, sessionID, displayLabel)
	}
	_, err := s.db.Exec(`UPDATE terminals SET command=?, agent=?, session_id=?, cwd=?, label=?, session_title=?, fallback_title=?, session_title_key=?, run_gen=run_gen+1, state='running' WHERE id=? AND state IN ('lost','parked')`,
		string(cmd), agent, sessionID, cwd, displayLabel, sessionTitle, fallback, key, id)
	if err == nil && sessionID != "" {
		s.recordBotSessionRefForTerminal(id, sessionID)
	}
	return err
}

// ReviveTerminalGen 按预期状态与目标代次恢复终端，防止并发恢复或重复唤醒覆盖新代次；原始目录 dir 不变。
func (s *Store) ReviveTerminalGen(id, fromState string, nextGen int64, resumeToken string, command []string, agent, sessionID, cwd, fallback, sessionTitle, model, effort string, fast *bool) (bool, error) {
	cmd, _ := json.Marshal(command)
	displayLabel := sessionTitle
	if displayLabel == "" {
		displayLabel = fallback
	}
	var key string
	if sessionTitle != "" || fallback != "" {
		key = resumeTitleKey(agent, sessionID, displayLabel)
	}
	res, err := s.db.Exec(`UPDATE terminals SET command=?, agent=?, session_id=?, model=?, effort=?, fast=?, cwd=?, label=?, session_title=?, fallback_title=?, session_title_key=?, run_gen=?, resume_token=?, state='running' WHERE id=? AND state=?`,
		string(cmd), agent, sessionID, model, effort, fastToSQL(fast), cwd, displayLabel, sessionTitle, fallback, key, nextGen, resumeToken, id, fromState)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n > 0 && sessionID != "" {
		s.recordBotSessionRefForTerminal(id, sessionID)
	}
	return n > 0, err
}

// RestartTerminalGen 按当前运行代次原地重启终端（涵盖运行中、自然退出及自然退出后暂存为 parked 的同代次标签），
// 保留名称、固定状态、原始目录和创建时间不变，并递增运行代次防止旧进程延迟退出覆盖新实例。
func (s *Store) RestartTerminalGen(id string, expectedGen, nextGen int64, resumeToken string, command []string, agent, sessionID, cwd, fallback, sessionTitle, model, effort string, fast *bool) (bool, error) {
	cmd, _ := json.Marshal(command)
	displayLabel := sessionTitle
	if displayLabel == "" {
		displayLabel = fallback
	}
	var key string
	if sessionTitle != "" || fallback != "" {
		key = resumeTitleKey(agent, sessionID, displayLabel)
	}
	res, err := s.db.Exec(`UPDATE terminals SET command=?, agent=?, session_id=?, model=?, effort=?, fast=?, cwd=?, label=?, session_title=?, fallback_title=?, session_title_key=?, run_gen=?, resume_token=?, state='running' WHERE id=? AND run_gen=? AND state IN ('running','exited','parked')`,
		string(cmd), agent, sessionID, model, effort, fastToSQL(fast), cwd, displayLabel, sessionTitle, fallback, key, nextGen, resumeToken, id, expectedGen)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n > 0 && sessionID != "" {
		s.recordBotSessionRefForTerminal(id, sessionID)
	}
	return n > 0, err
}

// SetTerminalPinned 设置终端是否固定在侧栏。
func (s *Store) SetTerminalPinned(id string, pinned bool) error {
	_, err := s.db.Exec(`UPDATE terminals SET pinned=? WHERE id=?`, pinned, id)
	return err
}

// SetTerminalPermission 持久化单个普通终端的会话权限档位覆盖（ask / skip / 空串沿用全局）。
func (s *Store) SetTerminalPermission(id, permission string) error {
	_, err := s.db.Exec(`UPDATE terminals SET permission=? WHERE id=?`, permission, id)
	return err
}

// DetachWorkerTerminal 在单事务中先校验终端不属于讨论成员且无在途任务/定时运行，
// 再解除其与已结束定时任务/任务/只读机器人的绑定并写入新权限；任何校验失败都回滚并返回明确错误（fail-closed）。
func (s *Store) DetachWorkerTerminal(workerID, permission string) error {
	if workerID == "" {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM disc_members WHERE worker=? LIMIT 1`, workerID).Scan(&one); err == nil {
			return ErrWorkerManaged
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(`SELECT 1 FROM tasks WHERE worker=? AND discussion_id!='' LIMIT 1`, workerID).Scan(&one); err == nil {
			return ErrWorkerManaged
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(`SELECT 1 FROM tasks WHERE worker=? AND status=? LIMIT 1`, workerID, TaskRunning).Scan(&one); err == nil {
			return ErrWorkerBusy
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(`SELECT 1 FROM schedule_runs WHERE status IN (?,?) AND task_id IN (SELECT id FROM tasks WHERE worker=?) LIMIT 1`,
			ScheduleRunPrechecking, ScheduleRunRunning, workerID).Scan(&one); err == nil {
			return ErrWorkerBusy
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`UPDATE schedules SET session_worker='', session_runs=0 WHERE session_worker=?`, workerID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE tasks SET worker='' WHERE worker=? AND status!=?`, workerID, TaskRunning); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE terminals SET bot_id='', permission=? WHERE id=?`, permission, workerID); err != nil {
			return err
		}
		return nil
	})
}

// ActiveBusyWorkersContext 一次性查询所有存在运行中任务或活跃定时任务轮次的 worker 终端 ID，供列表轮询避免逐终端 N+1 查库。
func (s *Store) ActiveBusyWorkersContext(ctx context.Context) (map[string]bool, error) {
	rows, err := s.reader().QueryContext(ctx, `
		SELECT worker FROM tasks WHERE worker != '' AND status = ?
		UNION
		SELECT t.worker FROM schedule_runs r
		JOIN tasks t ON t.id = r.task_id
		WHERE t.worker != '' AND r.status IN (?, ?)`,
		TaskRunning, ScheduleRunPrechecking, ScheduleRunRunning,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var worker string
		if err := rows.Scan(&worker); err != nil {
			return nil, err
		}
		if worker != "" {
			out[worker] = true
		}
	}
	return out, rows.Err()
}

// ParkRunningTerminal 把指定运行代次的终端原子转为休眠态（含自然退出后尚未关闭的同代次标签），防止旧实例覆盖已恢复的新实例。
func (s *Store) ParkRunningTerminal(id string, runGen int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE terminals SET state='parked', pinned=1 WHERE id=? AND run_gen=? AND state IN ('running','exited','lost','parked')`, id, runGen)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ParkLostTerminal 把重启待恢复的终端原子转为固定休眠态。
func (s *Store) ParkLostTerminal(id string) (bool, error) {
	res, err := s.db.Exec(`UPDATE terminals SET state='parked', pinned=1 WHERE id=? AND state='lost'`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ParkedTerminals 返回固定休眠（parked）的终端，按创建时间排序；workspaceID 为空时是全部。
func (s *Store) ParkedTerminals(workspaceID string) ([]Terminal, error) {
	return s.ParkedTerminalsContext(context.Background(), workspaceID)
}

func (s *Store) ParkedTerminalsContext(ctx context.Context, workspaceID string) ([]Terminal, error) {
	if workspaceID == "" {
		return s.restorableTerminalsContext(ctx, `t.state='parked'`, "")
	}
	return s.restorableTerminalsContext(ctx, `t.state='parked'`, ` AND t.workspace_id=?`, workspaceID)
}

func (s *Store) ParkedTerminal(id string) (Terminal, error) {
	ts, err := s.restorableTerminalsContext(context.Background(), `t.state='parked'`, ` AND t.id=?`, id)
	if err != nil {
		return Terminal{}, err
	}
	if len(ts) == 0 {
		return Terminal{}, ErrNotFound
	}
	return ts[0], nil
}

// LostTerminals 是上一个常驻进程留下、等着恢复的终端（工作区还在的），按创建时间排序；workspaceID 为空时是全部。
func (s *Store) LostTerminals(workspaceID string) ([]Terminal, error) {
	return s.LostTerminalsContext(context.Background(), workspaceID)
}

func (s *Store) LostTerminalsContext(ctx context.Context, workspaceID string) ([]Terminal, error) {
	if workspaceID == "" {
		return s.restorableTerminalsContext(ctx, `t.state='lost'`, "")
	}
	return s.restorableTerminalsContext(ctx, `t.state='lost'`, ` AND t.workspace_id=?`, workspaceID)
}

func (s *Store) LostTerminal(id string) (Terminal, error) {
	ts, err := s.restorableTerminalsContext(context.Background(), `t.state='lost'`, ` AND t.id=?`, id)
	if err != nil {
		return Terminal{}, err
	}
	if len(ts) == 0 {
		return Terminal{}, ErrNotFound
	}
	return ts[0], nil
}

// ActiveTerminalDirs 返回除 excludeID 外所有未彻底结束终端（running/lost/parked）的原始目录与恢复目录，
// 供聊天子目录清理使用，避免状态切换或自然退出等待期误删其他会话仍在引用的目录。
func (s *Store) ActiveTerminalDirs(excludeID string) ([]string, error) {
	rows, err := s.reader().Query(`SELECT dir, cwd FROM terminals WHERE id != ? AND state IN ('running','lost','parked')`, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var dir, cwd string
		if err := rows.Scan(&dir, &cwd); err != nil {
			return nil, err
		}
		if dir != "" {
			out = append(out, dir)
		}
		if cwd != "" {
			out = append(out, cwd)
		}
	}
	return out, rows.Err()
}

// DormantTerminals 返回所有未运行但可恢复的终端（重启待恢复的 lost 与固定休眠的 parked），按创建时间排序。
func (s *Store) DormantTerminals(workspaceID string) ([]Terminal, error) {
	return s.DormantTerminalsContext(context.Background(), workspaceID)
}

func (s *Store) DormantTerminalsContext(ctx context.Context, workspaceID string) ([]Terminal, error) {
	if workspaceID == "" {
		return s.restorableTerminalsContext(ctx, `t.state IN ('lost','parked')`, "")
	}
	return s.restorableTerminalsContext(ctx, `t.state IN ('lost','parked')`, ` AND t.workspace_id=?`, workspaceID)
}

func (s *Store) DormantTerminal(id string) (Terminal, error) {
	ts, err := s.restorableTerminalsContext(context.Background(), `t.state IN ('lost','parked')`, ` AND t.id=?`, id)
	if err != nil {
		return Terminal{}, err
	}
	if len(ts) == 0 {
		return Terminal{}, ErrNotFound
	}
	return ts[0], nil
}

func (s *Store) restorableTerminalsContext(ctx context.Context, stateCond, cond string, args ...any) ([]Terminal, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT t.id,t.workspace_id,t.title,t.command,t.agent,t.bot_id,t.session_id,t.model,t.effort,t.fast,t.permission,t.cwd,t.dir,t.label,t.session_title,t.fallback_title,t.session_title_key,t.pinned,t.run_gen,t.state,t.created_at FROM terminals t
		JOIN workspaces w ON w.id=t.workspace_id WHERE `+stateCond+cond+` ORDER BY t.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Terminal
	for rows.Next() {
		var t Terminal
		var cmd, titleKey string
		var fast sql.NullInt64
		var at int64
		if err := rows.Scan(&t.ID, &t.WorkspaceID, &t.Title, &cmd, &t.Agent, &t.BotID, &t.SessionID, &t.Model, &t.Effort, &fast, &t.Permission, &t.Cwd, &t.Dir, &t.Label, &t.SessionTitle, &t.FallbackTitle, &titleKey, &t.Pinned, &t.RunGen, &t.State, &at); err != nil {
			return nil, err
		}
		t.Fast = fastFromSQL(fast)
		if (t.SessionTitle != "" || t.FallbackTitle != "") && titleKey != resumeTitleKey(t.Agent, t.SessionID, t.Label) {
			t.SessionTitle, t.FallbackTitle = "", ""
		}
		json.Unmarshal([]byte(cmd), &t.Command)
		t.CreatedAt = fromMS(at)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteTerminal(id string) error {
	_, err := s.db.Exec(`DELETE FROM terminals WHERE id=?`, id)
	return err
}

func (s *Store) SetTerminalTitle(id, title string) error {
	_, err := s.db.Exec(`UPDATE terminals SET title=? WHERE id=?`, title, id)
	return err
}

// TerminalResume 读终端的名字、固定标记、原始目录、代次、恢复令牌和恢复信息（交接过来的终端用，两边共用一个数据库）。
func (s *Store) TerminalResume(id string) (Terminal, error) {
	t := Terminal{ID: id}
	var titleKey string
	var fast sql.NullInt64
	err := s.reader().QueryRow(`SELECT title,agent,bot_id,session_id,model,effort,fast,permission,cwd,dir,label,session_title,fallback_title,session_title_key,pinned,run_gen,resume_token FROM terminals WHERE id=?`, id).Scan(&t.Title, &t.Agent, &t.BotID, &t.SessionID, &t.Model, &t.Effort, &fast, &t.Permission, &t.Cwd, &t.Dir, &t.Label, &t.SessionTitle, &t.FallbackTitle, &titleKey, &t.Pinned, &t.RunGen, &t.ResumeToken)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	t.Fast = fastFromSQL(fast)
	if err == nil && (t.SessionTitle != "" || t.FallbackTitle != "") && titleKey != resumeTitleKey(t.Agent, t.SessionID, t.Label) {
		t.SessionTitle, t.FallbackTitle = "", ""
	}
	return t, err
}

func (s *Store) EndTerminal(id, state string) error {
	_, err := s.db.Exec(`UPDATE terminals SET state=? WHERE id=?`, state, id)
	return err
}

// ExitTerminalIfRunning 把还记着 running 的终端记为已退出，报告改没改（已经记过退出、lost 的不动）。
func (s *Store) ExitTerminalIfRunning(id string) (bool, error) {
	res, err := s.db.Exec(`UPDATE terminals SET state='exited' WHERE id=? AND state='running'`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ExitTerminalIfRunningGen 仅把仍处于指定运行代次且 running 的终端记为已退出，防止旧进程延迟回调覆盖已恢复的新进程。
func (s *Store) ExitTerminalIfRunningGen(id string, runGen int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE terminals SET state='exited' WHERE id=? AND state='running' AND run_gen=?`, id, runGen)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ExitTerminalForGen 把指定运行代次的终端（含自然退出后暂存为 parked 的同代次标签）记为 exited，用于取消固定或彻底销毁。
func (s *Store) ExitTerminalForGen(id string, runGen int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE terminals SET state='exited' WHERE id=? AND run_gen=? AND state IN ('running','parked')`, id, runGen)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkRunningLost 在常驻进程启动时调用：上一个进程托管的终端都已随之结束，keep 里的是交接过来的、还在运行。
func (s *Store) MarkRunningLost(keep []string) (int64, error) {
	q, args := notIn("id", keep)
	res, err := s.db.Exec(`UPDATE terminals SET state='lost' WHERE state='running'`+q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PruneTerminals 删除已结束的终端记录和工作区已经不在的记录；清理前先把机器人会话引用落盘到 bot_session_refs。
// 等着恢复的（lost）留着。
func (s *Store) PruneTerminals() error {
	now := ms(time.Now())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO bot_session_refs(bot_id, session_id, transcript_path, created_at)
		SELECT bot_id, session_id, '', ? FROM terminals
		WHERE bot_id != '' AND session_id != '' AND (state='exited' OR workspace_id NOT IN (SELECT id FROM workspaces))`, now)
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO bot_session_refs(bot_id, session_id, transcript_path, created_at)
		SELECT tk.bot_id, t.session_id, '', ? FROM tasks tk JOIN terminals t ON t.id = tk.worker
		WHERE tk.bot_id != '' AND t.session_id != '' AND (t.state='exited' OR t.workspace_id NOT IN (SELECT id FROM workspaces))`, now)
	_, err := s.db.Exec(`DELETE FROM terminals WHERE state='exited' OR workspace_id NOT IN (SELECT id FROM workspaces)`)
	return err
}

func (s *Store) DeleteEndedTerminals(workspaceID string) error {
	now := ms(time.Now())
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO bot_session_refs(bot_id, session_id, transcript_path, created_at)
		SELECT bot_id, session_id, '', ? FROM terminals
		WHERE workspace_id=? AND state!='running' AND bot_id != '' AND session_id != ''`, now, workspaceID)
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO bot_session_refs(bot_id, session_id, transcript_path, created_at)
		SELECT tk.bot_id, t.session_id, '', ? FROM tasks tk JOIN terminals t ON t.id = tk.worker
		WHERE t.workspace_id=? AND t.state!='running' AND tk.bot_id != '' AND t.session_id != ''`, now, workspaceID)
	_, err := s.db.Exec(`DELETE FROM terminals WHERE workspace_id=? AND state!='running'`, workspaceID)
	return err
}

// notIn 生成 " AND col NOT IN (?,...)" 和参数；ids 为空时什么都不加。
func notIn(col string, ids []string) (string, []any) {
	if len(ids) == 0 {
		return "", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return " AND " + col + " NOT IN (?" + strings.Repeat(",?", len(ids)-1) + ")", args
}
