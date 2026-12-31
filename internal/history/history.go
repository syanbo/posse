// Package history 把各 agent 的会话记录增量索引进 SQLite，提供全文搜索。
// 索引只读各 agent 的会话文件，不写回；索引库是可以随时删掉重建的派生数据。
package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("session not found")

// Agents 是支持索引的 agent，顺序即界面里的筛选顺序。
var Agents = []string{"antigravity", "claude", "codex", "grok", "opencode"}

const supportedAgentsSQL = "'claude','codex','grok','antigravity','opencode'"

type Session struct {
	Agent     string       `json:"agent"`
	ID        string       `json:"id"` // agent 自己的会话 ID，恢复会话时用它
	Title     string       `json:"title"`
	Cwd       string       `json:"cwd,omitempty"`
	Branch    string       `json:"branch,omitempty"`
	CreatedAt time.Time    `json:"createdAt,omitzero"`
	UpdatedAt time.Time    `json:"updatedAt"`
	Messages  int          `json:"messages"`
	Path      string       `json:"path"`             // 会话文件；分成几段的是最新的一段
	Model     string       `json:"model,omitempty"`  // 最近一次回复用的模型
	Effort    string       `json:"effort,omitempty"` // 最近一次回合使用的思考深度
	LastMsg   *PreviewLine `json:"lastMsg,omitempty"`
	PrevMsg   *PreviewLine `json:"prevMsg,omitempty"`
	// Parent 是父会话的 ID。子会话挂在父会话下面，不单独占列表的一行
	Parent string `json:"parent,omitempty"`
	// Children 是直接派生出来的子会话，只有列表查询填它
	Children []Session `json:"children,omitempty"`
	// Parts 是分成几段的会话的全部文件，从早到晚；只有一段时为空。只有 Find 填它
	Parts []string `json:"parts,omitempty"`
}

// PreviewLine 是会话卡片预览里的一条精简对话内容（只保留 user / assistant，压缩为单行）。
type PreviewLine struct {
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`
}

type Message struct {
	Seq  int       `json:"seq"`
	Role string    `json:"role"` // user | assistant | tool
	Text string    `json:"text"`
	At   time.Time `json:"at,omitzero"`
	// Child 是这次工具调用派出去的子会话，只有读父会话正文时填
	Child     string `json:"child,omitempty"`
	ChildPath string `json:"childPath,omitempty"`
}

// Hit 是一个命中的会话，带上最相关的一条消息的摘要。
type Hit struct {
	Session
	Matches int       `json:"matches"` // 会话里命中的消息数
	Role    string    `json:"role"`
	Seq     int       `json:"seq"`
	At      time.Time `json:"at,omitzero"`
	Snippet string    `json:"snippet"`
	Spans   []Span    `json:"spans,omitempty"`
}

type Index struct {
	db          *sql.DB
	codex       codexTitles       // 更新索引时读过的 codex 会话名
	grokParents map[string]string // 更新索引时读过的 Grok 子会话登记
}

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	agent TEXT NOT NULL,
	session_id TEXT NOT NULL,
	path TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL DEFAULT '',
	first_prompt TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	messages INTEGER NOT NULL DEFAULT 0,
	-- 增量读取的进度：offset 之前的内容已入库；tail 是 offset 前的最后一段字节，
	-- 对不上说明文件被改写，要整份重读；state 是解析器跨批次要记住的东西
	size INTEGER NOT NULL DEFAULT 0,
	mtime INTEGER NOT NULL DEFAULT 0,
	offset INTEGER NOT NULL DEFAULT 0,
	tail BLOB,
	state TEXT NOT NULL DEFAULT '',
	-- 元数据旁路文件（grok 的 summary.json）的 mtime
	meta_mtime INTEGER NOT NULL DEFAULT 0,
	-- 父会话的 session_id。空字符串是顶层会话
	parent TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS sessions_sid ON sessions(session_id);
CREATE INDEX IF NOT EXISTS sessions_updated ON sessions(updated_at);
CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY,
	session INTEGER NOT NULL,
	seq INTEGER NOT NULL,
	role TEXT NOT NULL,
	at INTEGER NOT NULL DEFAULT 0,
	text TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS messages_session ON messages(session, seq);
-- 不存原文（原文在 messages 里），索引的是 splitCJK 处理过的文本。
-- 每条消息只填自己角色那一列，列权重让用户说的话比工具输出更相关
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
	user, assistant, tool, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 2'
);
INSERT INTO messages_fts(messages_fts, rank) VALUES('rank', 'bm25(4.0, 2.0, 1.0)');
-- 会话标题（没有标题时是第一句话），rowid 是 sessions.id
CREATE VIRTUAL TABLE IF NOT EXISTS titles_fts USING fts5(
	title, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 2'
);
`

// schemaVersion 变化时清空重建：索引是派生数据，重建比迁移简单可靠。只改了某一家的解析规则改 parserVersions。
const schemaVersion = "6"

// Open 打开索引供更新用，版本不对时清空重建。
func Open(path string) (*Index, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=cache_size(-4000)&_pragma=synchronous(NORMAL)&_pragma=temp_store(2)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	x := &Index{db: db}
	if err := x.migrate(false); err != nil {
		db.Close()
		return nil, fmt.Errorf("open history index: %w", err)
	}
	return x, nil
}

// ErrStale 表示索引是另一个版本的 posse 建的。常驻进程跨应用升级继续运行，
// 只读的一方不迁移，免得新旧两个版本轮流清空重建。
var ErrStale = errors.New("the history index was built by a different posse version; restart the daemon (posse daemon stop)")

// OpenReader 打开索引只做查询，不建表、不迁移；索引还不存在时查询返回空结果。
// SQLite 的分配器不把内存还给系统，页缓存给小些，查询速度不受影响（页面在系统文件缓存里）。
func OpenReader(path string) (*Index, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=cache_size(-500)&_pragma=query_only(1)&_pragma=temp_store(2)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Index{db: db}, nil
}

func (x *Index) Close() error { return x.db.Close() }

// ready 检查索引能否查询：还没建好返回 false，版本不对返回 ErrStale。
func (x *Index) ready(ctx context.Context) (bool, error) {
	var v string
	err := x.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema'`).Scan(&v)
	switch {
	case err != nil && (errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no such table")):
		return false, nil
	case err != nil:
		return false, err
	case v != schemaVersion:
		return false, ErrStale
	}
	return true, nil
}

// Reset 清空索引，下次更新整份重建。在原文件上重建表而不删文件，别的进程开着的连接也能看到新内容。
func (x *Index) Reset() error { return x.migrate(true) }

func (x *Index) migrate(force bool) error {
	if !force {
		if ok, _ := x.ready(context.Background()); ok {
			return nil
		}
	}
	// 常驻进程和索引子进程可能同时打开新库，用写事务串行化，进来后再确认一次版本
	conn, err := x.db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	commit := false
	defer func() {
		if !commit {
			conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	var v string
	if !force && conn.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema'`).Scan(&v) == nil && v == schemaVersion {
		return nil
	}
	for _, t := range []string{"titles_fts", "messages_fts", "messages", "sessions", "meta"} {
		if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+t); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES('schema',?)`, schemaVersion); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	commit = true
	return nil
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

// groupKeyOf 按 agent 规则构造会话合并键，第二列叫 gkey。
// Codex 新格式（history_mode=paginated）的会话会分成几个文件（同一 session_id 合并为一个会话），
// 别家同一个 ID 的不同文件是不同会话，按 path 区分。
func groupKeyOf(alias string) string {
	return alias + `agent AS agent, CASE ` + alias + `agent WHEN 'codex' THEN ` + alias + `session_id ELSE ` + alias + `path END AS gkey`
}

type ListOptions struct {
	Agent            string
	Cwd              string    // 只列这个目录（含子目录）里的会话
	Since            time.Time // 可选：只列最后更新时间不早于该时刻的会话
	Branch           string    // 可选：只列记录了该 Git 分支的会话
	SessionIDs       []string  // 可选：仅包含这些原生会话 ID（与 Paths 取并集）
	Paths            []string  // 可选：仅包含这些 transcript 文件路径（与 SessionIDs 取并集）
	Limit            int
	AntigravityIDs   []string
	ExcludeAgent     string
	ExcludeSessionID string
	ExcludePath      string
	ExcludeCwd       string
}

// ParseSince 解析 --since 时间过滤参数，支持正相对时长（如 12h、7d、2w）、本地日期 YYYY-MM-DD 或 RFC3339。
func ParseSince(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	lower := strings.ToLower(s)
	if len(lower) >= 2 && (strings.HasSuffix(lower, "d") || strings.HasSuffix(lower, "w")) {
		unit := 24 * time.Hour
		if strings.HasSuffix(lower, "w") {
			unit = 7 * 24 * time.Hour
		}
		if n, err := strconv.Atoi(lower[:len(lower)-1]); err == nil && n > 0 && n <= 36500 {
			return now.Add(-time.Duration(n) * unit), nil
		}
	}
	if d, err := time.ParseDuration(lower); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid since filter %q (use duration like 24h/7d/2w, YYYY-MM-DD, or RFC3339)", raw)
}

func pathMatchTargets(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	cleaned := strings.TrimRight(filepath.Clean(raw), "/")
	if cleaned == "" || cleaned == "." {
		trimmed := strings.TrimRight(raw, "/")
		if trimmed == "" {
			return nil
		}
		return []string{trimmed}
	}
	var out []string
	add := func(p string) {
		p = strings.TrimRight(filepath.Clean(p), "/")
		if p != "" && p != "." && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	add(cleaned)
	if target, err := os.Readlink(cleaned); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cleaned), target)
		}
		add(target)
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		resolvedClean := strings.TrimRight(filepath.Clean(resolved), "/")
		add(resolvedClean)
		for _, prefix := range []string{"/private/var/", "/private/tmp/"} {
			if strings.HasPrefix(resolvedClean, prefix) {
				short := strings.TrimPrefix(resolvedClean, "/private")
				if sr, serr := filepath.EvalSymlinks(short); serr == nil && strings.TrimRight(filepath.Clean(sr), "/") == resolvedClean {
					add(short)
				}
			}
		}
	}
	return out
}

func cwdSQLMatch(alias, raw string) (string, []any) {
	targets := pathMatchTargets(raw)
	if len(targets) == 0 {
		return "", nil
	}
	var clauses []string
	var args []any
	for _, cwd := range targets {
		clauses = append(clauses, alias+"cwd = ? OR "+alias+"cwd LIKE ? ESCAPE '\\'")
		args = append(args, cwd, likeEscape(cwd)+"/%")
	}
	return strings.Join(clauses, " OR "), args
}

func (o ListOptions) where(alias string) (string, []any) {
	var where []string
	var args []any
	// 没有任何消息的会话（只开了没说话）不列出来
	where = append(where, alias+"messages > 0")
	if o.Agent != "" {
		where = append(where, alias+"agent = ?")
		args = append(args, o.Agent)
	} else {
		where = append(where, alias+"agent IN ("+supportedAgentsSQL+")")
	}
	if o.ExcludeAgent != "" && (o.ExcludeSessionID != "" || o.ExcludePath != "") {
		if o.ExcludeAgent != "codex" && o.ExcludePath != "" {
			for _, p := range pathMatchTargets(o.ExcludePath) {
				where = append(where, "NOT ("+alias+"agent = ? AND "+alias+"path = ?)")
				args = append(args, o.ExcludeAgent, p)
			}
			if o.ExcludeSessionID != "" {
				if cwdMatch, cwdArgs := cwdSQLMatch(alias, o.ExcludeCwd); cwdMatch != "" {
					where = append(where, "NOT ("+alias+"agent = ? AND "+alias+"parent = ? AND (("+alias+"agent = 'antigravity' AND "+alias+"cwd = '') OR "+cwdMatch+"))")
					args = append(append(args, o.ExcludeAgent, o.ExcludeSessionID), cwdArgs...)
				} else {
					where = append(where, "NOT ("+alias+"agent = ? AND "+alias+"parent = ?)")
					args = append(args, o.ExcludeAgent, o.ExcludeSessionID)
				}
			}
		} else if o.ExcludeSessionID != "" {
			if o.ExcludeAgent != "codex" {
				if cwdMatch, cwdArgs := cwdSQLMatch(alias, o.ExcludeCwd); cwdMatch != "" {
					where = append(where, "NOT ("+alias+"agent = ? AND ("+alias+"session_id = ? OR "+alias+"parent = ?) AND (("+alias+"agent = 'antigravity' AND "+alias+"cwd = '') OR "+cwdMatch+"))")
					args = append(append(args, o.ExcludeAgent, o.ExcludeSessionID, o.ExcludeSessionID), cwdArgs...)
				} else {
					where = append(where, "NOT ("+alias+"agent = ? AND ("+alias+"session_id = ? OR "+alias+"parent = ?))")
					args = append(args, o.ExcludeAgent, o.ExcludeSessionID, o.ExcludeSessionID)
				}
			} else {
				where = append(where, "NOT ("+alias+"agent = ? AND ("+alias+"session_id = ? OR "+alias+"parent = ?))")
				args = append(args, o.ExcludeAgent, o.ExcludeSessionID, o.ExcludeSessionID)
			}
		}
	}
	if o.Cwd != "" {
		match, cwdArgs := cwdSQLMatch(alias, o.Cwd)
		args = append(args, cwdArgs...)
		if len(o.AntigravityIDs) != 0 {
			ids, _ := json.Marshal(o.AntigravityIDs)
			match += " OR (" + alias + "agent='antigravity' AND " + alias + "cwd='' AND (" + alias + "session_id IN (SELECT value FROM json_each(?)) OR " + alias + "parent IN (SELECT value FROM json_each(?))))"
			args = append(args, string(ids), string(ids))
		}
		where = append(where, "("+match+")")
	}
	if !o.Since.IsZero() {
		sinceMS := ms(o.Since)
		where = append(where, "(("+alias+"agent = 'codex' AND "+alias+"session_id IN (SELECT session_id FROM sessions WHERE agent = 'codex' AND messages > 0 AND updated_at >= ?)) OR ("+alias+"agent <> 'codex' AND "+alias+"updated_at >= ?))")
		args = append(args, sinceMS, sinceMS)
	}
	if branch := strings.TrimSpace(o.Branch); branch != "" {
		where = append(where, "(("+alias+"agent = 'codex' AND "+alias+"session_id IN (SELECT session_id FROM sessions WHERE agent = 'codex' AND messages > 0 AND branch = ?)) OR ("+alias+"agent <> 'codex' AND "+alias+"branch = ?))")
		args = append(args, branch, branch)
	}
	if len(o.SessionIDs) != 0 || len(o.Paths) != 0 {
		var parts []string
		if len(o.SessionIDs) != 0 {
			ids, _ := json.Marshal(o.SessionIDs)
			// 同时放行 parent 命中的子代理（subagent）会话，避免机器人维度丢失子代理树与检索命中。
			parts = append(parts, "("+alias+"session_id IN (SELECT value FROM json_each(?)) OR "+alias+"parent IN (SELECT value FROM json_each(?)))")
			args = append(args, string(ids), string(ids))
		}
		if len(o.Paths) != 0 {
			paths, _ := json.Marshal(o.Paths)
			parts = append(parts, alias+"path IN (SELECT value FROM json_each(?))")
			args = append(args, string(paths))
		}
		where = append(where, "("+strings.Join(parts, " OR ")+")")
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// part 是分成几段的会话里的一段，offset 是它的消息序号在整个会话里要加的数。
type part struct {
	id     int64
	path   string
	offset int
	count  int
}

// parts 按从早到晚列出 s 的各段；只有一段时返回 nil。
func (x *Index) parts(ctx context.Context, s Session) ([]part, error) {
	if s.Agent != "codex" {
		return nil, nil
	}
	rows, err := x.db.QueryContext(ctx, `SELECT s.id, s.path, COALESCE((SELECT MAX(seq) + 1 FROM messages WHERE session = s.id), 0)
		FROM sessions s WHERE agent = ? AND session_id = ? ORDER BY created_at, id`, s.Agent, s.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []part
	offset := 0
	for rows.Next() {
		var p part
		var n int
		if err := rows.Scan(&p.id, &p.path, &n); err != nil {
			return nil, err
		}
		p.offset = offset
		p.count = n
		offset += n
		out = append(out, p)
	}
	if len(out) < 2 {
		return nil, rows.Err()
	}
	return out, rows.Err()
}

// ChatPartPaths 返回拆分存储的多段会话文件路径（按时间正序）；单文件会话返回 nil。
func (x *Index) ChatPartPaths(ctx context.Context, s Session) ([]string, error) {
	ps, err := x.parts(ctx, s)
	if err != nil || len(ps) < 2 {
		return nil, err
	}
	paths := make([]string, 0, len(ps))
	for _, p := range ps {
		if p.path != "" {
			paths = append(paths, p.path)
		}
	}
	if len(paths) < 2 {
		return nil, nil
	}
	return paths, nil
}

// Sessions 列出会话，子会话挂在父会话下。顶层按整棵树最近的更新时间排（Session.Latest），
// Limit 截的是顶层：截掉的父会话连同子会话一起不出现。
func (x *Index) Sessions(ctx context.Context, o ListOptions) ([]Session, error) {
	if ok, err := x.ready(ctx); !ok {
		return nil, err
	}
	out, err := x.nested(ctx, o)
	if err != nil {
		return nil, err
	}
	if o.Limit > 0 && len(out) > o.Limit {
		out = out[:o.Limit]
	}
	return out, nil
}

type sessionStateView struct {
	Model   string       `json:"model"`
	Effort  string       `json:"effort"`
	LastMsg *PreviewLine `json:"lastMsg"`
	PrevMsg *PreviewLine `json:"prevMsg"`
}

func applySessionState(s *Session, raw string) {
	if raw == "" {
		return
	}
	var st sessionStateView
	if json.Unmarshal([]byte(raw), &st) != nil {
		return
	}
	s.Model, s.Effort = st.Model, st.Effort
	if st.LastMsg != nil && st.LastMsg.Text != "" {
		s.LastMsg = st.LastMsg
	}
	if st.PrevMsg != nil && st.PrevMsg.Text != "" {
		s.PrevMsg = st.PrevMsg
	}
}

// queryMergedSessions 查出满足 where 的会话并合并 Codex 分段：
// 避免在 SQLite 里跑多层窗口函数、相关子查询和 6 次 json_extract。
func (x *Index) queryMergedSessions(ctx context.Context, where string, args []any) ([]Session, error) {
	q := `SELECT id, agent, session_id, title, first_prompt, cwd, branch, created_at, updated_at, messages, path, parent, state
		FROM sessions` + where + ` ORDER BY updated_at DESC, id DESC`
	rows, err := x.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	type item struct {
		s          Session
		first      string
		earliestAt int64
		earliestID int64
	}
	var items []item
	codexIdx := map[string]int{}
	hasCodex := false
	for rows.Next() {
		var id, created, updated int64
		var s Session
		var first, state string
		if err := rows.Scan(&id, &s.Agent, &s.ID, &s.Title, &first, &s.Cwd, &s.Branch, &created, &updated, &s.Messages, &s.Path, &s.Parent, &state); err != nil {
			rows.Close()
			return nil, err
		}
		if s.Agent == "codex" {
			hasCodex = true
			if idx, ok := codexIdx[s.ID]; ok {
				it := &items[idx]
				it.s.Messages += s.Messages
				if created < it.earliestAt || (created == it.earliestAt && id < it.earliestID) {
					it.earliestAt, it.earliestID = created, id
					it.first = first
				}
				continue
			}
			codexIdx[s.ID] = len(items)
		}
		applySessionState(&s, state)
		s.UpdatedAt = fromMS(updated)
		items = append(items, item{s: s, first: first, earliestAt: created, earliestID: id})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Codex 子线程续写的段可能不带父线程（且首段可能无消息未进 where），统一补全同会话任一段的 parent。
	if hasCodex {
		var prows *sql.Rows
		if len(codexIdx) == 1 {
			var onlySID string
			for sid := range codexIdx {
				onlySID = sid
			}
			prows, err = x.db.QueryContext(ctx, `SELECT session_id, MAX(parent) FROM sessions WHERE agent = 'codex' AND session_id = ? AND parent != '' GROUP BY session_id`, onlySID)
		} else {
			prows, err = x.db.QueryContext(ctx, `SELECT session_id, MAX(parent) FROM sessions WHERE agent = 'codex' AND parent != '' GROUP BY session_id`)
		}
		if err != nil {
			return nil, err
		}
		for prows.Next() {
			var sid, parent string
			if err := prows.Scan(&sid, &parent); err != nil {
				prows.Close()
				return nil, err
			}
			if idx, ok := codexIdx[sid]; ok {
				items[idx].s.Parent = parent
			}
		}
		prows.Close()
		if err := prows.Err(); err != nil {
			return nil, err
		}
	}
	out := make([]Session, len(items))
	for i := range items {
		s := items[i].s
		if s.Title == "" {
			s.Title = items[i].first
		}
		s.CreatedAt = fromMS(items[i].earliestAt)
		out[i] = s
	}
	return out, nil
}

// nested 是 o 筛出的全部会话挂好父子关系，不截断。
func (x *Index) nested(ctx context.Context, o ListOptions) ([]Session, error) {
	where, args := o.where("")
	out, err := x.queryMergedSessions(ctx, where, args)
	if err != nil {
		return nil, err
	}
	return nestSessions(out), nil
}

// Find 按会话 ID 或其前缀查找；前缀对应多个会话时报错列出候选。
func (x *Index) Find(ctx context.Context, id string) (Session, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Session{}, ErrNotFound
	}
	if ok, err := x.ready(ctx); !ok {
		if err == nil {
			err = ErrNotFound
		}
		return Session{}, err
	}
	found, err := x.queryMergedSessions(ctx,
		` WHERE agent IN (`+supportedAgentsSQL+`) AND (session_id = ? OR session_id LIKE ? ESCAPE '\')`,
		[]any{id, likeEscape(id) + "%"})
	if err != nil {
		return Session{}, err
	}
	slices.SortStableFunc(found, func(a, b Session) int {
		aExact, bExact := a.ID == id, b.ID == id
		if aExact != bExact {
			if aExact {
				return -1
			}
			return 1
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	if len(found) > 6 {
		found = found[:6]
	}
	switch {
	case len(found) == 0:
		return Session{}, ErrNotFound
	case found[0].ID == id || len(found) == 1:
		return x.withParts(ctx, found[0])
	}
	var ids []string
	for _, s := range found {
		ids = append(ids, s.Agent+" "+s.ID)
	}
	return Session{}, fmt.Errorf("session %q is ambiguous: %s", id, strings.Join(ids, ", "))
}

// FindAgentSession 按明确的 agent 与完整会话 ID 精确查找最新记录，供恢复终端兜底读取模型与思考深度。
func (x *Index) FindAgentSession(ctx context.Context, agentName, id string) (Session, error) {
	agentName = strings.TrimSpace(agentName)
	id = strings.TrimSpace(id)
	if agentName == "" || id == "" {
		return Session{}, ErrNotFound
	}
	if ok, err := x.ready(ctx); !ok {
		if err == nil {
			err = ErrNotFound
		}
		return Session{}, err
	}
	found, err := x.queryMergedSessions(ctx, ` WHERE agent = ? AND session_id = ?`, []any{agentName, id})
	if err != nil {
		return Session{}, err
	}
	if len(found) == 0 {
		return Session{}, ErrNotFound
	}
	return found[0], nil
}

// FindPath 返回包含这个会话文件的会话：同一个 ID 有几个不同会话时（见 groupKey）用它定位。
func (x *Index) FindPath(ctx context.Context, path string) (Session, error) {
	if ok, err := x.ready(ctx); !ok {
		if err == nil {
			err = ErrNotFound
		}
		return Session{}, err
	}
	var agentName, sid, title, first, cwd, branch, p, parent, state string
	var created, updated int64
	var messages int
	err := x.db.QueryRowContext(ctx, `SELECT agent, session_id, title, first_prompt, cwd, branch, created_at, updated_at, messages, path, parent, state
		FROM sessions WHERE path = ?`, path).Scan(
		&agentName, &sid, &title, &first, &cwd, &branch, &created, &updated, &messages, &p, &parent, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	if agentName == "codex" {
		mergedList, err := x.queryMergedSessions(ctx, ` WHERE agent = 'codex' AND session_id = ?`, []any{sid})
		if err != nil {
			return Session{}, err
		}
		if len(mergedList) == 0 || mergedList[0].Messages <= 0 {
			return Session{}, ErrNotFound
		}
		return x.withParts(ctx, mergedList[0])
	}
	if messages <= 0 {
		return Session{}, ErrNotFound
	}
	s := Session{
		Agent: agentName, ID: sid, Title: title, Cwd: cwd, Branch: branch,
		CreatedAt: fromMS(created), UpdatedAt: fromMS(updated), Messages: messages, Path: p, Parent: parent,
	}
	if s.Title == "" {
		s.Title = first
	}
	applySessionState(&s, state)
	return s, nil
}

// withParts 给分成几段的会话填上 Parts。
func (x *Index) withParts(ctx context.Context, s Session) (Session, error) {
	ps, err := x.parts(ctx, s)
	for _, p := range ps {
		s.Parts = append(s.Parts, p.path)
	}
	return s, err
}

// TranscriptOptions 筛选 Transcript 返回的消息，零值是全部。
type TranscriptOptions struct {
	Tail    int  // 只要最后几条
	NoTools bool // 不要工具调用和输出
}

// Transcript 按顺序返回会话的已索引消息。
func (x *Index) Transcript(ctx context.Context, s Session, o TranscriptOptions) ([]Message, error) {
	where := ""
	if o.NoTools {
		where = " AND m.role <> 'tool'"
	}
	limit := -1
	if o.Tail > 0 {
		limit = o.Tail
	}
	ps, err := x.parts(ctx, s)
	if err != nil {
		return nil, err
	}
	if ps != nil {
		// 分成几段的会话按段接起来，序号顺延
		var out []Message
		for _, p := range ps {
			rows, err := x.db.QueryContext(ctx, `SELECT m.seq, m.role, m.at, m.text FROM messages m WHERE m.session = ?`+where+` ORDER BY m.seq`, p.id)
			if err != nil {
				return nil, err
			}
			msgs, err := scanMessages(rows)
			if err != nil {
				return nil, err
			}
			for i := range msgs {
				msgs[i].Seq += p.offset
			}
			out = append(out, msgs...)
		}
		if limit >= 0 && len(out) > limit {
			out = out[len(out)-limit:]
		}
		return x.withChildren(ctx, s, out)
	}
	rows, err := x.db.QueryContext(ctx, `SELECT seq, role, at, text FROM (
		SELECT m.seq, m.role, m.at, m.text FROM messages m JOIN sessions s ON s.id = m.session
		WHERE s.path = ?`+where+` ORDER BY m.seq DESC LIMIT ?
	) ORDER BY seq`, s.Path, limit)
	if err != nil {
		return nil, err
	}
	msgs, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	return x.withChildren(ctx, s, msgs)
}

func (x *Index) withChildren(ctx context.Context, s Session, msgs []Message) ([]Message, error) {
	children, err := x.childRefs(ctx, s)
	if err != nil || len(children) == 0 {
		return msgs, err
	}
	linkChildMessages(msgs, children)
	return msgs, nil
}

func scanMessages(rows *sql.Rows) ([]Message, error) {
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var at int64
		if err := rows.Scan(&m.Seq, &m.Role, &at, &m.Text); err != nil {
			return nil, err
		}
		m.At = fromMS(at)
		out = append(out, m)
	}
	return out, rows.Err()
}

type SearchOptions struct {
	ListOptions
	Role string    // 只搜某一类消息：user | assistant | tool
	Now  time.Time // 可选：测试注入的当前参考时刻，零值时取 time.Now()
}

// Search 全文搜索，每个会话一条结果。结合 FTS5 词法相关度、标题命中加权（-4.0）与对数时间衰减（1.2*ln(1+age/1.5d)）排序，
// 既让重构后的近期会话优先浮出，又保留强词法精确命中的跨月召回。没有消息同时含所有词时退而返回含任一词的结果，any 为真。
func (x *Index) Search(ctx context.Context, query string, o SearchOptions) (hits []Hit, any bool, err error) {
	terms := parseTerms(query)
	if len(terms) == 0 {
		return nil, false, nil
	}
	if ok, err := x.ready(ctx); !ok {
		return nil, false, err
	}
	hits, err = x.search(ctx, terms, matchExpr(terms), o)
	if err != nil || len(hits) > 0 || len(terms) < 2 {
		return hits, false, err
	}
	hits, err = x.search(ctx, terms, anyExpr(terms), o)
	return hits, len(hits) > 0, err
}

func (x *Index) search(ctx context.Context, terms []term, match string, o SearchOptions) ([]Hit, error) {
	limit := o.Limit
	if limit <= 0 {
		limit = 50
	}
	where, args := o.where("s.")
	msgWhere, msgArgs := where, append([]any{}, args...)
	if o.Role != "" {
		msgWhere += " AND m.role = ?"
		msgArgs = append(msgArgs, o.Role)
	}
	// 指定了消息角色时标题不参与匹配
	// 结果按合并后的会话（groupKey）算：分成几段的会话只出一条
	titled := `SELECT DISTINCT ` + groupKeyOf("s.") + ` FROM titles_fts JOIN sessions s ON s.id = titles_fts.rowid WHERE titles_fts MATCH ?`
	if o.Role != "" {
		titled = `SELECT '' AS agent, '' AS gkey WHERE ? IS NULL`
	}
	listWhere, listArgs := o.where("")
	// 第一步只对 FTS 命中的候选会话按索引查出排序与摘要元数据，不对全表 sessions 跑窗口函数。
	q := `WITH hits AS (
		SELECT m.id, ` + groupKeyOf("s.") + `, m.seq, m.role, m.at, f.rank AS rank, s.path
		FROM messages_fts f JOIN messages m ON m.id = f.rowid JOIN sessions s ON s.id = m.session
		` + msgWhere + ` AND messages_fts MATCH ?
	), best AS (
		-- 会话按最相关的一条排序；摘要优先取对话里的那条，没有才用工具输出
		SELECT agent, gkey, id, seq, role, at, best_rank AS rank, n, path FROM (
			SELECT *, MIN(rank) OVER w AS best_rank, COUNT(*) OVER w AS n,
				ROW_NUMBER() OVER (PARTITION BY agent, gkey ORDER BY role = 'tool', rank) AS pick
			FROM hits WINDOW w AS (PARTITION BY agent, gkey)
		) WHERE pick = 1
	), titled AS (` + titled + `
	), cand AS (
		SELECT agent, gkey FROM best UNION SELECT agent, gkey FROM titled
	), sess_meta AS (
		SELECT c.agent, c.gkey, MAX(s.updated_at) AS updated_at, COUNT(*) AS parts
		FROM cand c JOIN sessions s ON c.agent = 'codex' AND s.agent = 'codex' AND s.session_id = c.gkey
		` + where + `
		GROUP BY c.agent, c.gkey
		UNION ALL
		SELECT c.agent, c.gkey, s.updated_at AS updated_at, 1 AS parts
		FROM cand c JOIN sessions s ON c.agent <> 'codex' AND s.agent = c.agent AND s.path = c.gkey
		` + where + `
	)
	SELECT c.agent, c.gkey, COALESCE(b.n, 0), COALESCE(b.role, ''), COALESCE(b.seq, 0), COALESCE(b.at, 0),
		COALESCE(m.text, ''), t.agent IS NOT NULL AS title_hit, COALESCE(b.path, ''), sm.parts
	FROM cand c JOIN sess_meta sm ON sm.agent = c.agent AND sm.gkey = c.gkey
	LEFT JOIN best b ON b.agent = c.agent AND b.gkey = c.gkey
	LEFT JOIN messages m ON m.id = b.id
	LEFT JOIN titled t ON t.agent = c.agent AND t.gkey = c.gkey
	ORDER BY (
		CASE WHEN COALESCE(b.n, 0) > 0 THEN b.rank - 0.5 * ln(b.n) ELSE -10.0 END
		- CASE WHEN t.agent IS NOT NULL THEN 4.0 ELSE 0.0 END
		+ CASE WHEN sm.updated_at > 0 AND sm.updated_at < ? THEN 1.2 * ln(1.0 + (? - sm.updated_at) / 129600000.0) ELSE 0.0 END
	) ASC, sm.updated_at DESC LIMIT ?`
	nowMS := ms(o.Now)
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	all := append(msgArgs, match, match)
	all = append(all, args...)
	all = append(all, args...)
	all = append(all, nowMS, nowMS, limit)
	rows, err := x.db.QueryContext(ctx, q, all...)
	if err != nil {
		return nil, err
	}
	type rawHit struct {
		agent, gkey string
		matches     int
		role        string
		seq         int
		at          int64
		text        string
		titleHit    bool
		hitPath     string
		nparts      int
	}
	var rawHits []rawHit
	var codexIDs, otherPaths []string
	for rows.Next() {
		var r rawHit
		if err := rows.Scan(&r.agent, &r.gkey, &r.matches, &r.role, &r.seq, &r.at, &r.text, &r.titleHit, &r.hitPath, &r.nparts); err != nil {
			rows.Close()
			return nil, err
		}
		if r.agent == "codex" {
			codexIDs = append(codexIDs, r.gkey)
		} else {
			otherPaths = append(otherPaths, r.gkey)
		}
		rawHits = append(rawHits, r)
	}
	// 索引只有一个连接，补查会话详情与 Parts 之前先关掉结果集
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(rawHits) == 0 {
		return nil, nil
	}
	// 第二步只对最终 Top limit 候选加载并合并完整会话元数据。
	var conds []string
	candArgs := append([]any{}, listArgs...)
	if len(codexIDs) > 0 {
		b, _ := json.Marshal(codexIDs)
		conds = append(conds, `(agent = 'codex' AND session_id IN (SELECT value FROM json_each(?)))`)
		candArgs = append(candArgs, string(b))
	}
	if len(otherPaths) > 0 {
		b, _ := json.Marshal(otherPaths)
		conds = append(conds, `(agent <> 'codex' AND path IN (SELECT value FROM json_each(?)))`)
		candArgs = append(candArgs, string(b))
	}
	sessList, err := x.queryMergedSessions(ctx, listWhere+` AND (`+strings.Join(conds, " OR ")+`)`, candArgs)
	if err != nil {
		return nil, err
	}
	type sessKey struct{ agent, gkey string }
	byKey := make(map[sessKey]Session, len(sessList))
	for _, s := range sessList {
		gk := s.Path
		if s.Agent == "codex" {
			gk = s.ID
		}
		byKey[sessKey{s.Agent, gk}] = s
	}
	ns := needles(terms)
	var out []Hit
	type partHit struct {
		i    int
		path string
	}
	var partHits []partHit
	for _, r := range rawHits {
		s, ok := byKey[sessKey{r.agent, r.gkey}]
		if !ok {
			continue
		}
		h := Hit{
			Session: s,
			Matches: r.matches,
			Role:    r.role,
			Seq:     r.seq,
			At:      fromMS(r.at),
		}
		if r.nparts > 1 && r.hitPath != "" {
			partHits = append(partHits, partHit{len(out), r.hitPath})
		}
		text := r.text
		if text == "" {
			// 只有标题命中
			h.Role, text = "title", s.Title
		}
		h.Snippet, h.Spans = snippet(text, ns, 120)
		out = append(out, h)
	}
	for _, ph := range partHits {
		// 命中的序号是那一段里的，换成整个会话里的
		ps, err := x.parts(ctx, out[ph.i].Session)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			if p.path == ph.path {
				out[ph.i].Seq += p.offset
			}
		}
	}
	return out, nil
}

// Stats 是索引规模，给状态栏和 CLI 显示。
type Stats struct {
	Sessions  int            `json:"sessions"`
	Messages  int            `json:"messages"`
	ByAgent   map[string]int `json:"byAgent"`
	IndexedAt time.Time      `json:"indexedAt,omitzero"`
}

// StatsStamp 返回能识别索引内容变化的轻量指纹，供调用方按需缓存 Stats。
func (x *Index) StatsStamp(ctx context.Context) (string, error) {
	if ok, err := x.ready(ctx); !ok {
		return "", err
	}
	var at string
	var rows, msgs int64
	err := x.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM meta WHERE key='indexed_at'), ''), COUNT(*), COALESCE(SUM(messages), 0) FROM sessions`).Scan(&at, &rows, &msgs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s|%d|%d", at, rows, msgs), nil
}

// StatsFrom 直接用已经查好的全量顶层会话汇总规模，避免 history.list 重复扫描数据库。
func (x *Index) StatsFrom(ctx context.Context, roots []Session) (Stats, error) {
	st := Stats{ByAgent: map[string]int{}}
	if ok, err := x.ready(ctx); !ok {
		return st, err
	}
	for _, s := range roots {
		st.ByAgent[s.Agent]++
		st.Sessions++
		st.Messages += s.Messages
	}
	var at string
	if x.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='indexed_at'`).Scan(&at) == nil {
		st.IndexedAt, _ = time.Parse(time.RFC3339Nano, at)
	}
	return st, nil
}

func (x *Index) Stats(ctx context.Context) (Stats, error) {
	st := Stats{ByAgent: map[string]int{}}
	if ok, err := x.ready(ctx); !ok {
		return st, err
	}
	// 和列表同一套父子关系：挂在父会话下的不另算一条，会话数等于列表的顶层条数
	roots, err := x.nested(ctx, ListOptions{})
	if err != nil {
		return st, err
	}
	return x.StatsFrom(ctx, roots)
}
