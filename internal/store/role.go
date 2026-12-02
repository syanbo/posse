package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// roleSchema 持久化本机全局角色库：供群聊按需 @ 召唤、飞书渠道绑定与 CLI 复用。
const roleSchema = `
CREATE TABLE IF NOT EXISTS roles (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	permission TEXT NOT NULL DEFAULT 'ask',
	color INTEGER NOT NULL DEFAULT 0,
	default_workspace_id TEXT NOT NULL DEFAULT '',
	readonly_hosts TEXT NOT NULL DEFAULT '',
	trusted_scripts TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS roles_name_nocase ON roles(LOWER(name));
`

// 角色权限档位。
const (
	RolePermReadOnly = "readonly" // 只读：只允许安全只读排查，拒绝修改文件/写命令，且免同目录写冲突
	RolePermAsk      = "ask"      // 逐项审批：写操作与敏感工具走确认
	RolePermSkip     = "skip"     // 自动执行：跳过工具审批
)

// Role 是一个全局可复用的 Agent 角色定义。
type Role struct {
	ID                 string    `json:"id"`
	Name               string    `json:"name"`
	Description        string    `json:"description,omitempty"`
	Agent              string    `json:"agent,omitempty"`
	Model              string    `json:"model,omitempty"`
	Effort             string    `json:"effort,omitempty"`
	Permission         string    `json:"permission"` // readonly | ask | skip
	Color              int       `json:"color"`      // 0..7 调色板索引
	DefaultWorkspaceID string    `json:"defaultWorkspaceId,omitempty"`
	ReadOnlyHosts      []string  `json:"readOnlyHosts,omitempty"`
	TrustedScripts     []string  `json:"trustedScripts,omitempty"`
	SortOrder          int       `json:"sortOrder,omitempty"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

var ErrRoleNameTaken = errors.New("role name already exists")

const roleCols = `id,name,description,agent,model,effort,permission,color,default_workspace_id,readonly_hosts,trusted_scripts,sort_order,created_at,updated_at`

func scanRole(row interface{ Scan(...any) error }) (Role, error) {
	var r Role
	var hostsJSON, scriptsJSON string
	var created, updated int64
	err := row.Scan(
		&r.ID, &r.Name, &r.Description, &r.Agent, &r.Model, &r.Effort,
		&r.Permission, &r.Color, &r.DefaultWorkspaceID,
		&hostsJSON, &scriptsJSON, &r.SortOrder, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if hostsJSON != "" {
		_ = json.Unmarshal([]byte(hostsJSON), &r.ReadOnlyHosts)
	}
	if scriptsJSON != "" {
		_ = json.Unmarshal([]byte(scriptsJSON), &r.TrustedScripts)
	}
	r.CreatedAt = fromMS(created)
	r.UpdatedAt = fromMS(updated)
	return r, nil
}

// Roles 按排序序号与创建时间列出全部全局角色。
func (s *Store) Roles() ([]Role, error) {
	rows, err := s.db.Query(`SELECT ` + roleCols + ` FROM roles ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, created_at, LOWER(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Role, 0)
	for rows.Next() {
		r, err := scanRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Role 按 ID 查询单个角色。
func (s *Store) Role(id string) (Role, error) {
	return scanRole(s.db.QueryRow(`SELECT `+roleCols+` FROM roles WHERE id=?`, id))
}

// FindRole 按 ID 或大小写不敏感的名称查找角色。
func (s *Store) FindRole(sel string) (Role, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return Role{}, ErrNotFound
	}
	return scanRole(s.db.QueryRow(`SELECT `+roleCols+` FROM roles WHERE id=? OR LOWER(name)=LOWER(?) LIMIT 1`, sel, sel))
}

// SaveRole 新建或更新一个全局角色；同名冲突（忽略大小写）返回 ErrRoleNameTaken。
func (s *Store) SaveRole(r Role) (Role, error) {
	now := time.Now()
	if r.Permission == "" {
		r.Permission = RolePermAsk
	}
	var hostsJSON, scriptsJSON string
	if len(r.ReadOnlyHosts) > 0 {
		b, _ := json.Marshal(r.ReadOnlyHosts)
		hostsJSON = string(b)
	}
	if len(r.TrustedScripts) > 0 {
		b, _ := json.Marshal(r.TrustedScripts)
		scriptsJSON = string(b)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Role{}, err
	}
	defer tx.Rollback()

	// 先查名称是否与其他角色冲突（大小写不敏感）
	var conflictID string
	err = tx.QueryRow(`SELECT id FROM roles WHERE LOWER(name)=LOWER(?) AND id!=? LIMIT 1`, r.Name, r.ID).Scan(&conflictID)
	if err == nil {
		return Role{}, ErrRoleNameTaken
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Role{}, err
	}

	if r.ID == "" {
		r.ID = NewID("role_")
		if r.CreatedAt.IsZero() {
			r.CreatedAt = now
		}
		r.UpdatedAt = now
		if r.SortOrder <= 0 {
			var maxOrder int
			_ = tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM roles`).Scan(&maxOrder)
			r.SortOrder = maxOrder + 1
		}
		_, err = tx.Exec(`INSERT INTO roles(`+roleCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, r.Name, r.Description, r.Agent, r.Model, r.Effort,
			r.Permission, r.Color, r.DefaultWorkspaceID,
			hostsJSON, scriptsJSON, r.SortOrder, ms(r.CreatedAt), ms(r.UpdatedAt))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return Role{}, ErrRoleNameTaken
			}
			return Role{}, err
		}
	} else {
		var existingCreated int64
		var existingOrder int
		err = tx.QueryRow(`SELECT created_at, sort_order FROM roles WHERE id=?`, r.ID).Scan(&existingCreated, &existingOrder)
		if errors.Is(err, sql.ErrNoRows) {
			if r.CreatedAt.IsZero() {
				r.CreatedAt = now
			}
			r.UpdatedAt = now
			if r.SortOrder <= 0 {
				var maxOrder int
				_ = tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM roles`).Scan(&maxOrder)
				r.SortOrder = maxOrder + 1
			}
			_, err = tx.Exec(`INSERT INTO roles(`+roleCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				r.ID, r.Name, r.Description, r.Agent, r.Model, r.Effort,
				r.Permission, r.Color, r.DefaultWorkspaceID,
				hostsJSON, scriptsJSON, r.SortOrder, ms(r.CreatedAt), ms(r.UpdatedAt))
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE") {
					return Role{}, ErrRoleNameTaken
				}
				return Role{}, err
			}
		} else if err != nil {
			return Role{}, err
		} else {
			r.CreatedAt = fromMS(existingCreated)
			if r.SortOrder <= 0 {
				r.SortOrder = existingOrder
			}
			r.UpdatedAt = now
			_, err = tx.Exec(`UPDATE roles SET name=?, description=?, agent=?, model=?, effort=?, permission=?, color=?, default_workspace_id=?, readonly_hosts=?, trusted_scripts=?, sort_order=?, updated_at=? WHERE id=?`,
				r.Name, r.Description, r.Agent, r.Model, r.Effort,
				r.Permission, r.Color, r.DefaultWorkspaceID,
				hostsJSON, scriptsJSON, r.SortOrder, ms(r.UpdatedAt), r.ID)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE") {
					return Role{}, ErrRoleNameTaken
				}
				return Role{}, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return Role{}, err
	}
	return r, nil
}

// DeleteRole 删除指定 ID 的角色；不存在时返回 ErrNotFound。
func (s *Store) DeleteRole(id string) error {
	res, err := s.db.Exec(`DELETE FROM roles WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ReorderRoles 原子更新角色的展示顺序。
func (s *Store) ReorderRoles(ids []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT id FROM roles ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, created_at, LOWER(name)`)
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
		if _, err := tx.Exec(`UPDATE roles SET sort_order=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
