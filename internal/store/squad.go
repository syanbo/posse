package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// squadSchema 持久化小队模板：把多个全局角色打包成可复用的协作组合，一键拉群协作。
const squadSchema = `
CREATE TABLE IF NOT EXISTS role_squads (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT 'free',
	role_ids TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS role_squads_name_nocase ON role_squads(LOWER(name));
`

// 小队协作模式：自由协作、流水线接力、并行对比。
const (
	SquadModeFree     = "free"
	SquadModePipeline = "pipeline"
	SquadModeParallel = "parallel"
)

// Squad 表示一组打包好的全局角色协作模板。
type Squad struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Mode        string    `json:"mode"` // free | pipeline | parallel
	RoleIDs     []string  `json:"roleIds"`
	LeadRoleID  string    `json:"leadRoleId,omitempty"`  // 可选：牵头角色 ID（须在 RoleIDs 中）
	AutoHandoff bool      `json:"autoHandoff,omitempty"` // 可选：流水线模式下第 k 棒完成后自动交给第 k+1 棒
	SortOrder   int       `json:"sortOrder,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

var (
	ErrSquadNameEmpty = errors.New("squad name is required")
	ErrSquadNameTaken = errors.New("squad name already exists")
)

const squadCols = `id,name,description,mode,role_ids,lead_role_id,auto_handoff,sort_order,created_at,updated_at`

func scanSquad(row interface{ Scan(...any) error }) (Squad, error) {
	var sq Squad
	var roleIDsJSON string
	var autoHandoff int
	var created, updated int64
	err := row.Scan(
		&sq.ID, &sq.Name, &sq.Description, &sq.Mode, &roleIDsJSON, &sq.LeadRoleID, &autoHandoff, &sq.SortOrder, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return sq, ErrNotFound
	}
	if err != nil {
		return sq, err
	}
	sq.AutoHandoff = autoHandoff != 0
	if sq.Mode == "" {
		sq.Mode = SquadModeFree
	}
	if roleIDsJSON != "" {
		_ = json.Unmarshal([]byte(roleIDsJSON), &sq.RoleIDs)
	}
	if sq.RoleIDs == nil {
		sq.RoleIDs = []string{}
	}
	sq.CreatedAt = fromMS(created)
	sq.UpdatedAt = fromMS(updated)
	return sq, nil
}

// Squads 按排序序号与创建时间列出全部小队模板。
func (s *Store) Squads() ([]Squad, error) {
	return s.SquadsContext(context.Background())
}

func (s *Store) SquadsContext(ctx context.Context) ([]Squad, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT `+squadCols+` FROM role_squads ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, created_at, LOWER(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Squad, 0)
	for rows.Next() {
		sq, err := scanSquad(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sq)
	}
	return out, rows.Err()
}

// Squad 按 ID 查询单个小队模板。
func (s *Store) Squad(id string) (Squad, error) {
	return scanSquad(s.reader().QueryRow(`SELECT `+squadCols+` FROM role_squads WHERE id=?`, id))
}

// FindSquad 按 ID 优先、其次大小写不敏感的名称查找小队模板。
func (s *Store) FindSquad(sel string) (Squad, error) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return Squad{}, ErrNotFound
	}
	return scanSquad(s.reader().QueryRow(`SELECT `+squadCols+` FROM role_squads WHERE id=? OR LOWER(name)=LOWER(?) ORDER BY CASE WHEN id=? THEN 0 ELSE 1 END LIMIT 1`, sel, sel, sel))
}

// SaveSquad 新建（ID 为空）或更新（ID 非空且须已存在）小队模板；同名冲突返回 ErrSquadNameTaken。
func (s *Store) SaveSquad(sq Squad) (Squad, error) {
	sq.Name = strings.TrimSpace(sq.Name)
	if sq.Name == "" {
		return Squad{}, ErrSquadNameEmpty
	}
	if sq.Mode == "" {
		sq.Mode = SquadModeFree
	}
	if sq.RoleIDs == nil {
		sq.RoleIDs = []string{}
	}
	now := time.Now()
	var roleIDsJSON string
	if len(sq.RoleIDs) > 0 {
		b, _ := json.Marshal(sq.RoleIDs)
		roleIDsJSON = string(b)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Squad{}, err
	}
	defer tx.Rollback()

	var conflictID string
	err = tx.QueryRow(`SELECT id FROM role_squads WHERE LOWER(name)=LOWER(?) AND id!=? LIMIT 1`, sq.Name, sq.ID).Scan(&conflictID)
	if err == nil {
		return Squad{}, ErrSquadNameTaken
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Squad{}, err
	}

	if sq.ID == "" {
		sq.ID = NewID("squad_")
		if sq.CreatedAt.IsZero() {
			sq.CreatedAt = now
		}
		sq.UpdatedAt = now
		if sq.SortOrder <= 0 {
			var maxOrder int
			_ = tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM role_squads`).Scan(&maxOrder)
			sq.SortOrder = maxOrder + 1
		}
		_, err = tx.Exec(`INSERT INTO role_squads(`+squadCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			sq.ID, sq.Name, sq.Description, sq.Mode, roleIDsJSON, sq.LeadRoleID, boolInt(sq.AutoHandoff), sq.SortOrder, ms(sq.CreatedAt), ms(sq.UpdatedAt))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return Squad{}, ErrSquadNameTaken
			}
			return Squad{}, err
		}
	} else {
		var existingCreated int64
		var existingOrder int
		err = tx.QueryRow(`SELECT created_at, sort_order FROM role_squads WHERE id=?`, sq.ID).Scan(&existingCreated, &existingOrder)
		if errors.Is(err, sql.ErrNoRows) {
			return Squad{}, ErrNotFound
		}
		if err != nil {
			return Squad{}, err
		}
		sq.CreatedAt = fromMS(existingCreated)
		if sq.SortOrder <= 0 {
			sq.SortOrder = existingOrder
		}
		sq.UpdatedAt = now
		_, err = tx.Exec(`UPDATE role_squads SET name=?, description=?, mode=?, role_ids=?, lead_role_id=?, auto_handoff=?, sort_order=?, updated_at=? WHERE id=?`,
			sq.Name, sq.Description, sq.Mode, roleIDsJSON, sq.LeadRoleID, boolInt(sq.AutoHandoff), sq.SortOrder, ms(sq.UpdatedAt), sq.ID)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return Squad{}, ErrSquadNameTaken
			}
			return Squad{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return Squad{}, err
	}
	return sq, nil
}

// DeleteSquad 删除指定 ID 的小队模板；不存在时返回 ErrNotFound。
func (s *Store) DeleteSquad(id string) error {
	res, err := s.db.Exec(`DELETE FROM role_squads WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RoleSquadUsage 描述一个全局角色在某个小队模板中的引用情况。
type RoleSquadUsage struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	IsLead bool   `json:"isLead,omitempty"`
}

// SquadsReferencingRole 列出包含指定全局角色的所有小队模板。
func (s *Store) SquadsReferencingRole(roleID string) ([]RoleSquadUsage, error) {
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return nil, nil
	}
	squads, err := s.Squads()
	if err != nil {
		return nil, err
	}
	var out []RoleSquadUsage
	for _, sq := range squads {
		matched := false
		for _, rid := range sq.RoleIDs {
			if rid == roleID {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		out = append(out, RoleSquadUsage{
			ID:     sq.ID,
			Name:   sq.Name,
			Mode:   sq.Mode,
			IsLead: sq.LeadRoleID == roleID,
		})
	}
	return out, nil
}
