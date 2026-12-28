package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// botSchema 持久化本机全局机器人库：供 1:1 直聊、飞书应用路由、终端启动与 CLI 复用。
const botSchema = `
CREATE TABLE IF NOT EXISTS bots (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	permission TEXT NOT NULL DEFAULT 'ask',
	sandbox TEXT NOT NULL DEFAULT '',
	color INTEGER NOT NULL DEFAULT 0,
	avatar TEXT NOT NULL DEFAULT '',
	default_workspace_id TEXT NOT NULL DEFAULT '',
	readonly_hosts TEXT NOT NULL DEFAULT '',
	trusted_scripts TEXT NOT NULL DEFAULT '',
	write_paths TEXT NOT NULL DEFAULT '',
	allowed_mcp_servers TEXT NOT NULL DEFAULT '',
	allowed_plugins TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS bots_name_nocase ON bots(LOWER(name));
`

// 机器人权限档位与色标档数（与桌面端 6 档数据色一一对应）。
const (
	BotPermReadOnly = "readonly" // 只读：只允许安全只读排查，拒绝修改文件/写命令
	BotPermAsk      = "ask"      // 逐项审批：写操作与敏感工具走确认
	BotPermSkip     = "skip"     // 自动执行：跳过工具审批
	BotColorCount   = 6          // 色标索引范围 0..5
)

// NormalizeBotColor 把色标索引安全归一化到 0..BotColorCount-1，避免负数或越界索引。
func NormalizeBotColor(c int) int {
	m := c % BotColorCount
	if m < 0 {
		m += BotColorCount
	}
	return m
}

// Bot 是一个全局可复用的 Agent 机器人定义。
type Bot struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Description        string    `json:"description,omitempty"`
	Agent              string    `json:"agent,omitempty"`
	Model              string    `json:"model,omitempty"`
	Effort             string    `json:"effort,omitempty"`
	Permission         string    `json:"permission"`        // readonly | ask | skip
	Sandbox            string    `json:"sandbox,omitempty"` // "" 派生自 permission | readonly | workspace | host
	Color              int       `json:"color"`             // 0..5 调色板索引
	Avatar             string    `json:"avatar,omitempty"`
	DefaultWorkspaceID string    `json:"defaultWorkspaceId,omitempty"`
	ReadOnlyHosts      []string  `json:"readOnlyHosts,omitempty"`
	TrustedScripts     []string  `json:"trustedScripts,omitempty"`
	WritePaths         []string  `json:"writePaths,omitempty"`
	AllowedMCPServers  []string  `json:"allowedMcpServers,omitempty"`
	AllowedPlugins     []string  `json:"allowedPlugins,omitempty"`
	SortOrder          int       `json:"sortOrder,omitempty"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

var (
	ErrBotNameEmpty = errors.New("bot name is required")
	ErrBotNameTaken = errors.New("bot name already exists")
)

const botCols = `id,name,description,agent,model,effort,permission,sandbox,color,avatar,default_workspace_id,readonly_hosts,trusted_scripts,write_paths,allowed_mcp_servers,allowed_plugins,sort_order,created_at,updated_at`

func scanBot(row interface{ Scan(...any) error }) (Bot, error) {
	var b Bot
	var hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON string
	var created, updated int64
	err := row.Scan(
		&b.ID, &b.Name, &b.Description, &b.Agent, &b.Model, &b.Effort,
		&b.Permission, &b.Sandbox, &b.Color, &b.Avatar, &b.DefaultWorkspaceID,
		&hostsJSON, &scriptsJSON, &writePathsJSON, &mcpJSON, &pluginsJSON, &b.SortOrder, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, err
	}
	b.Color = NormalizeBotColor(b.Color)
	if hostsJSON != "" {
		_ = json.Unmarshal([]byte(hostsJSON), &b.ReadOnlyHosts)
	}
	if scriptsJSON != "" {
		_ = json.Unmarshal([]byte(scriptsJSON), &b.TrustedScripts)
	}
	if writePathsJSON != "" {
		_ = json.Unmarshal([]byte(writePathsJSON), &b.WritePaths)
	}
	if mcpJSON != "" {
		_ = json.Unmarshal([]byte(mcpJSON), &b.AllowedMCPServers)
	}
	if pluginsJSON != "" {
		_ = json.Unmarshal([]byte(pluginsJSON), &b.AllowedPlugins)
	}
	b.CreatedAt = fromMS(created)
	b.UpdatedAt = fromMS(updated)
	return b, nil
}

// migrateRolesToBots 将旧版 roles 表与 role_id / bot_role_id 列在单事务内无损迁移到 bots / bot_id。
func migrateRolesToBots(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	tableCols := func(table string) (map[string]bool, error) {
		rows, err := tx.Query(`PRAGMA table_info(` + table + `)`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		cols := map[string]bool{}
		for rows.Next() {
			var cid, notnull, pk int
			var name, ctype string
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				return nil, err
			}
			cols[name] = true
		}
		return cols, rows.Err()
	}

	// 1. 迁移旧 roles 表数据到 bots 并清理旧表与旧索引
	var legacyExists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='roles'`).Scan(&legacyExists); err != nil {
		return err
	}
	if legacyExists > 0 {
		oldCols, err := tableCols("roles")
		if err != nil {
			return err
		}
		newCols, err := tableCols("bots")
		if err != nil {
			return err
		}
		var shared []string
		for _, col := range strings.Split(botCols, ",") {
			if oldCols[col] && newCols[col] {
				shared = append(shared, col)
			}
		}
		if len(shared) > 0 {
			list := strings.Join(shared, ",")
			if _, err := tx.Exec(`INSERT OR IGNORE INTO bots(` + list + `) SELECT ` + list + ` FROM roles`); err != nil {
				return fmt.Errorf("copy roles to bots: %w", err)
			}
		}
		if _, err := tx.Exec(`DROP INDEX IF EXISTS roles_name_nocase; DROP TABLE roles;`); err != nil {
			return fmt.Errorf("drop legacy roles table: %w", err)
		}
	}

	// 2. 先清理可能引用旧列名的旧索引，再原子重命名旧列
	if _, err := tx.Exec(`DROP INDEX IF EXISTS disc_members_role; DROP INDEX IF EXISTS discussions_bot_role;`); err != nil {
		return err
	}
	renames := [][3]string{
		{"tasks", "role_id", "bot_id"},
		{"schedules", "role_id", "bot_id"},
		{"terminals", "role_id", "bot_id"},
		{"disc_members", "role_id", "bot_id"},
		{"discussions", "bot_role_id", "bot_id"},
		{"role_squads", "role_ids", "bot_ids"},
		{"role_squads", "lead_role_id", "lead_bot_id"},
	}
	for _, r := range renames {
		table, oldCol, newCol := r[0], r[1], r[2]
		cols, err := tableCols(table)
		if err != nil {
			return err
		}
		if !cols[oldCol] {
			continue
		}
		if !cols[newCol] {
			if _, err := tx.Exec(`ALTER TABLE ` + table + ` RENAME COLUMN ` + oldCol + ` TO ` + newCol); err != nil {
				return fmt.Errorf("rename %s.%s -> %s: %w", table, oldCol, newCol, err)
			}
		} else {
			if _, err := tx.Exec(`UPDATE ` + table + ` SET ` + newCol + `=` + oldCol + ` WHERE ` + newCol + `='' AND ` + oldCol + `!='';`); err != nil {
				return fmt.Errorf("merge %s.%s -> %s: %w", table, oldCol, newCol, err)
			}
		}
	}
	return tx.Commit()
}

// Bots 按排序序号与创建时间列出全部全局机器人。
func (s *Store) Bots() ([]Bot, error) {
	return s.BotsContext(context.Background())
}

func (s *Store) BotsContext(ctx context.Context) ([]Bot, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT `+botCols+` FROM bots ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, created_at, LOWER(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Bot, 0)
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Bot 按 ID 查询单个机器人。
func (s *Store) Bot(id string) (Bot, error) {
	return s.BotContext(context.Background(), id)
}

func (s *Store) BotContext(ctx context.Context, id string) (Bot, error) {
	return scanBot(s.reader().QueryRowContext(ctx, `SELECT `+botCols+` FROM bots WHERE id=?`, id))
}

// FindBot 按 ID 优先、其次大小写不敏感的名称查找机器人。
func (s *Store) FindBot(sel string) (Bot, error) {
	return s.FindBotContext(context.Background(), sel)
}

func (s *Store) FindBotContext(ctx context.Context, sel string) (Bot, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return Bot{}, ErrNotFound
	}
	return scanBot(s.reader().QueryRowContext(ctx, `SELECT `+botCols+` FROM bots WHERE id=? OR LOWER(name)=LOWER(?) ORDER BY CASE WHEN id=? THEN 0 ELSE 1 END LIMIT 1`, sel, sel, sel))
}

func prepareBotForSave(b Bot) (Bot, string, string, string, string, string, error) {
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" {
		return Bot{}, "", "", "", "", "", ErrBotNameEmpty
	}
	if b.Permission == "" {
		b.Permission = BotPermAsk
	}
	b.Color = NormalizeBotColor(b.Color)
	var hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON string
	if len(b.ReadOnlyHosts) > 0 {
		raw, _ := json.Marshal(b.ReadOnlyHosts)
		hostsJSON = string(raw)
	}
	if len(b.TrustedScripts) > 0 {
		raw, _ := json.Marshal(b.TrustedScripts)
		scriptsJSON = string(raw)
	}
	if len(b.WritePaths) > 0 {
		raw, _ := json.Marshal(b.WritePaths)
		writePathsJSON = string(raw)
	}
	if len(b.AllowedMCPServers) > 0 {
		raw, _ := json.Marshal(b.AllowedMCPServers)
		mcpJSON = string(raw)
	}
	if len(b.AllowedPlugins) > 0 {
		raw, _ := json.Marshal(b.AllowedPlugins)
		pluginsJSON = string(raw)
	}
	return b, hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON, nil
}

// InsertBot 插入一个全新全局机器人，支持调用方预分配 ID（为空时自动生成）；同名冲突返回 ErrBotNameTaken。
func (s *Store) InsertBot(b Bot) (Bot, error) {
	b, hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON, err := prepareBotForSave(b)
	if err != nil {
		return Bot{}, err
	}
	now := time.Now()
	b.ID = strings.TrimSpace(b.ID)
	if b.ID == "" {
		b.ID = NewID("bot_")
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now

	tx, err := s.db.Begin()
	if err != nil {
		return Bot{}, err
	}
	defer tx.Rollback()

	var conflictID string
	err = tx.QueryRow(`SELECT id FROM bots WHERE LOWER(name)=LOWER(?) LIMIT 1`, b.Name).Scan(&conflictID)
	if err == nil {
		return Bot{}, ErrBotNameTaken
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Bot{}, err
	}

	if b.SortOrder <= 0 {
		var maxOrder int
		_ = tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM bots`).Scan(&maxOrder)
		b.SortOrder = maxOrder + 1
	}
	_, err = tx.Exec(`INSERT INTO bots(`+botCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		b.ID, b.Name, b.Description, b.Agent, b.Model, b.Effort,
		b.Permission, b.Sandbox, b.Color, b.Avatar, b.DefaultWorkspaceID,
		hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON, b.SortOrder, ms(b.CreatedAt), ms(b.UpdatedAt))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Bot{}, ErrBotNameTaken
		}
		return Bot{}, err
	}
	if err := tx.Commit(); err != nil {
		return Bot{}, err
	}
	return b, nil
}

// SaveBot 新建（ID 为空）或更新（ID 非空且须已存在）全局机器人；同名冲突返回 ErrBotNameTaken。
func (s *Store) SaveBot(b Bot) (Bot, error) {
	b, hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON, err := prepareBotForSave(b)
	if err != nil {
		return Bot{}, err
	}
	now := time.Now()

	tx, err := s.db.Begin()
	if err != nil {
		return Bot{}, err
	}
	defer tx.Rollback()

	// 先查名称是否与其他机器人冲突（大小写不敏感）
	var conflictID string
	err = tx.QueryRow(`SELECT id FROM bots WHERE LOWER(name)=LOWER(?) AND id!=? LIMIT 1`, b.Name, b.ID).Scan(&conflictID)
	if err == nil {
		return Bot{}, ErrBotNameTaken
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Bot{}, err
	}

	if b.ID == "" {
		b.ID = NewID("bot_")
		if b.CreatedAt.IsZero() {
			b.CreatedAt = now
		}
		b.UpdatedAt = now
		if b.SortOrder <= 0 {
			var maxOrder int
			_ = tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM bots`).Scan(&maxOrder)
			b.SortOrder = maxOrder + 1
		}
		_, err = tx.Exec(`INSERT INTO bots(`+botCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			b.ID, b.Name, b.Description, b.Agent, b.Model, b.Effort,
			b.Permission, b.Sandbox, b.Color, b.Avatar, b.DefaultWorkspaceID,
			hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON, b.SortOrder, ms(b.CreatedAt), ms(b.UpdatedAt))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return Bot{}, ErrBotNameTaken
			}
			return Bot{}, err
		}
	} else {
		var existingCreated int64
		var existingOrder, existingColor int
		var existingAvatar string
		err = tx.QueryRow(`SELECT created_at, sort_order, color, avatar FROM bots WHERE id=?`, b.ID).Scan(&existingCreated, &existingOrder, &existingColor, &existingAvatar)
		if errors.Is(err, sql.ErrNoRows) {
			return Bot{}, ErrNotFound
		}
		if err != nil {
			return Bot{}, err
		}
		b.CreatedAt = fromMS(existingCreated)
		if b.SortOrder <= 0 {
			b.SortOrder = existingOrder
		}
		b.UpdatedAt = now
		_, err = tx.Exec(`UPDATE bots SET name=?, description=?, agent=?, model=?, effort=?, permission=?, sandbox=?, color=?, avatar=?, default_workspace_id=?, readonly_hosts=?, trusted_scripts=?, write_paths=?, allowed_mcp_servers=?, allowed_plugins=?, sort_order=?, updated_at=? WHERE id=?`,
			b.Name, b.Description, b.Agent, b.Model, b.Effort,
			b.Permission, b.Sandbox, b.Color, b.Avatar, b.DefaultWorkspaceID,
			hostsJSON, scriptsJSON, writePathsJSON, mcpJSON, pluginsJSON, b.SortOrder, ms(b.UpdatedAt), b.ID)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return Bot{}, ErrBotNameTaken
			}
			return Bot{}, err
		}
		// 仅改机器人颜色或头像不触发成员配置写回，但侧栏头像依赖这两项：若有活跃成员引用该机器人，推进讨论列表版本号。
		if b.Color != existingColor || b.Avatar != existingAvatar {
			var hasRef int
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM disc_members WHERE bot_id=? AND removed_at IS NULL)`, b.ID).Scan(&hasRef); err != nil {
				return Bot{}, err
			}
			if hasRef != 0 {
				if _, err := tx.Exec(`INSERT INTO disc_meta(k,v) VALUES('seq',1) ON CONFLICT(k) DO UPDATE SET v=v+1`); err != nil {
					return Bot{}, err
				}
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return Bot{}, err
	}
	return b, nil
}

// DeleteBot 删除指定 ID 的机器人；不存在时返回 ErrNotFound。
func (s *Store) DeleteBot(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM bots WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	var hasRef int
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM disc_members WHERE bot_id=? AND removed_at IS NULL)`, id).Scan(&hasRef); err != nil {
		return err
	}
	if hasRef != 0 {
		if _, err := tx.Exec(`INSERT INTO disc_meta(k,v) VALUES('seq',1) ON CONFLICT(k) DO UPDATE SET v=v+1`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReorderBots 原子更新机器人的展示顺序。
func (s *Store) ReorderBots(ids []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT id FROM bots ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, created_at, LOWER(name)`)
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
		if _, err := tx.Exec(`UPDATE bots SET sort_order=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BotAvatarsInUse 返回所有全局机器人正在引用的自定义头像摘要集合，供常驻进程清理孤儿头像文件。
func (s *Store) BotAvatarsInUse() (map[string]bool, error) {
	rows, err := s.reader().Query(`SELECT DISTINCT avatar FROM bots WHERE avatar!=''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out[sha] = true
	}
	return out, rows.Err()
}
