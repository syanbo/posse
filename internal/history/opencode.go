package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
)

// ErrOpenCodeBusy 表示 opencode.db 正被写锁占用，单会话删除未完成。
var ErrOpenCodeBusy = errors.New("OpenCode is using its database; try again shortly")

var opencodeSessionIDRe = regexp.MustCompile(`^ses_[A-Za-z0-9_-]{4,}$`)

// OpenCodeSessionPath 构造 OpenCode 单条会话的虚拟索引路径：<dbPath>#<sessionID>。
func OpenCodeSessionPath(dbPath, sessionID string) string {
	if dbPath == "" || sessionID == "" {
		return ""
	}
	return dbPath + "#" + sessionID
}

// OpenCodeSource 从虚拟路径反解出 opencode.db 路径和会话 ID。
func OpenCodeSource(path string) (dbPath, sessionID string, ok bool) {
	db, id, found := strings.Cut(path, "#")
	if !found || db == "" || !strings.HasSuffix(db, ".db") || !opencodeSessionIDRe.MatchString(id) {
		return "", "", false
	}
	return db, id, true
}

// IsOpenCodeChat 报告 path 是否是 opencode.db 里的会话虚拟路径。
func IsOpenCodeChat(path string) bool {
	_, _, ok := OpenCodeSource(path)
	return ok
}

func openSQLiteRO(path string, busyMs int) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	if busyMs <= 0 {
		busyMs = 500
	}
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "busy_timeout("+strconv.Itoa(busyMs)+")")
	q.Add("_pragma", "temp_store(2)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func openOpenCodeWrite(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	u.RawQuery = "mode=rw&_pragma=busy_timeout(8000)&_pragma=foreign_keys(ON)&_txlock=immediate"
	return sql.Open("sqlite", u.String())
}

type cachedOpenCodeCatalog struct {
	updated int64
	catalog map[string]agent.OpenCodeModelMeta
}

var (
	opencodeCatalogMu    sync.Mutex
	opencodeCatalogCache = map[string]cachedOpenCodeCatalog{}
)

// LoadOpenCodeCatalog 从 opencode.db 的 kv 表只读加载 models-dev:vN:catalog 模型元信息（按库路径与 time_updated 缓存）。
func LoadOpenCodeCatalog(dbPath string) map[string]agent.OpenCodeModelMeta {
	if strings.TrimSpace(dbPath) == "" {
		return nil
	}
	db, err := openSQLiteRO(dbPath, 300)
	if err != nil {
		return nil
	}
	defer db.Close()
	return loadOpenCodeCatalogFromDB(db, dbPath)
}

func loadOpenCodeCatalogFromDB(db *sql.DB, dbPath string) map[string]agent.OpenCodeModelMeta {
	var updated int64
	err := db.QueryRow(`SELECT time_updated FROM kv WHERE key LIKE 'models-dev:%:catalog' AND key NOT LIKE '%:meta' ORDER BY time_updated DESC LIMIT 1`).Scan(&updated)
	if err != nil {
		return nil
	}
	key := filepath.Clean(dbPath)
	opencodeCatalogMu.Lock()
	if cached, ok := opencodeCatalogCache[key]; ok && cached.updated == updated {
		opencodeCatalogMu.Unlock()
		return cached.catalog
	}
	opencodeCatalogMu.Unlock()

	var raw string
	err = db.QueryRow(`SELECT value FROM kv WHERE key LIKE 'models-dev:%:catalog' AND key NOT LIKE '%:meta' ORDER BY time_updated DESC LIMIT 1`).Scan(&raw)
	if err != nil || raw == "" {
		return nil
	}
	cat := agent.ParseOpenCodeCatalogKV([]byte(raw))
	opencodeCatalogMu.Lock()
	opencodeCatalogCache[key] = cachedOpenCodeCatalog{updated: updated, catalog: cat}
	opencodeCatalogMu.Unlock()
	return cat
}

func opencodeDBPathForHome(home string) string {
	if p := strings.TrimSpace(os.Getenv("OPENCODE_DB")); p != "" {
		return p
	}
	userHome, _ := os.UserHomeDir()
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && (home == "" || filepath.Clean(home) == filepath.Clean(userHome)) {
		return filepath.Join(xdg, "opencode", "opencode.db")
	}
	return filepath.Join(home, ".local", "share", "opencode", "opencode.db")
}

// OpenCodeEndOffset 返回会话当前最后一条消息之后的起始偏移（供讨论/机器人复用 worker 时锚定本轮边界）。
func OpenCodeEndOffset(dbPath, sessionID string) int64 {
	db, err := openSQLiteRO(dbPath, 300)
	if err != nil {
		return 0
	}
	defer db.Close()
	var maxSeq int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(seq), -1) FROM session_message WHERE session_id = ?`, sessionID).Scan(&maxSeq); err != nil || maxSeq < 0 {
		return 0
	}
	return (maxSeq + 1) * 2
}

// updateOpenCodeDB 将 opencode.db 中的 session_v2 会话增量索引进 Posse 历史库。
func (x *Index) updateOpenCodeDB(ctx context.Context, roots Roots, known map[string]knownFile, seen map[string]bool, redo bool) (done bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	dbPath := opencodeDBPathForHome(roots.Home)
	fi, err := os.Stat(dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		markOpenCodeKnown(known, seen, dbPath)
		return false, nil
	}
	// 只看主库与 -wal，排除 -shm（只读打开会更新 -shm 的 mtime，避免无限重扫）
	stamp := cursorDBStamp(dbPath)
	var have string
	err = x.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, "opencode-db").Scan(&have)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	if have == stamp && !redo {
		markOpenCodeKnown(known, seen, dbPath)
		return true, nil
	}
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		markOpenCodeKnown(known, seen, dbPath)
		return false, nil
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `
		SELECT s.id, COALESCE(s.parent_id,''), COALESCE(s.directory,''), COALESCE(s.title,''),
		       COALESCE(s.model,''), s.time_created, s.time_updated,
		       (SELECT COUNT(*) FROM session_message m WHERE m.session_id = s.id),
		       (SELECT COALESCE(MAX(m.time_updated), 0) FROM session_message m WHERE m.session_id = s.id),
		       (SELECT COUNT(*) FROM session_part p WHERE p.session_id = s.id),
		       (SELECT COALESCE(MAX(p.time_updated), 0) FROM session_part p WHERE p.session_id = s.id)
		FROM session_v2 s
		WHERE s.time_archived IS NULL
	`)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		markOpenCodeKnown(known, seen, dbPath)
		return false, nil
	}
	defer rows.Close()

	type sesRow struct {
		id, parentID, dir, title, modelJSON string
		created, updated                    int64
		msgCount, msgMaxUpd                 int64
		partCount, partMaxUpd               int64
		sum                                 []byte
	}
	var list []sesRow
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var r sesRow
		if err := rows.Scan(&r.id, &r.parentID, &r.dir, &r.title, &r.modelJSON, &r.created, &r.updated, &r.msgCount, &r.msgMaxUpd, &r.partCount, &r.partMaxUpd); err != nil {
			markOpenCodeKnown(known, seen, dbPath)
			return false, nil
		}
		if !opencodeSessionIDRe.MatchString(r.id) {
			continue
		}
		h := sha256.New()
		for _, field := range []string{
			r.id, r.title, r.dir, r.modelJSON,
			strconv.FormatInt(r.updated, 10),
			strconv.FormatInt(r.msgCount, 10),
			strconv.FormatInt(r.msgMaxUpd, 10),
			strconv.FormatInt(r.partCount, 10),
			strconv.FormatInt(r.partMaxUpd, 10),
		} {
			_, _ = h.Write([]byte(field))
			_, _ = h.Write([]byte{0})
		}
		r.sum = h.Sum(nil)
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return false, err
		}
		markOpenCodeKnown(known, seen, dbPath)
		return false, nil
	}

	size, mtime := fi.Size(), fi.ModTime().UnixNano()
	for _, r := range list {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		vpath := OpenCodeSessionPath(dbPath, r.id)
		if k := known[vpath]; k.id != 0 && !redo && bytes.Equal(k.tail, r.sum) {
			seen[vpath] = true
			continue
		}
		msgs, st, err := opencodeSessionMessages(ctx, db, r.id, r.dir, r.title, r.modelJSON, r.created, r.updated)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			markOpenCodeKnown(known, seen, dbPath)
			return false, nil
		}
		if len(msgs) == 0 {
			continue
		}
		st.SessionID = r.id
		st.Parent = cleanParent(r.parentID, r.id)
		if err := x.save(ctx, source{agent: "opencode", transcript: vpath}, known[vpath], true, st, msgs, size, mtime, size, r.sum, 0); err != nil {
			return false, err
		}
		seen[vpath] = true
	}
	_, err = x.db.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES('opencode-db',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, stamp)
	return err == nil, err
}

func markOpenCodeKnown(known map[string]knownFile, seen map[string]bool, dbPath string) {
	prefix := dbPath + "#"
	for p := range known {
		if strings.HasPrefix(p, prefix) {
			seen[p] = true
		}
	}
}

type opencodeModelSpec struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant"`
}

func parseOpenCodeModelJSON(raw string) (model, effort string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	var m opencodeModelSpec
	if json.Unmarshal([]byte(raw), &m) != nil {
		return "", ""
	}
	id := strings.TrimSpace(m.ID)
	prov := strings.TrimSpace(m.ProviderID)
	if prov != "" && id != "" {
		model = prov + "/" + id
	} else {
		model = id
	}
	vr := strings.ToLower(strings.TrimSpace(m.Variant))
	if vr != "" && vr != "default" {
		effort = vr
	}
	return model, effort
}

type opencodePartRow struct {
	ordinal int
	typ     string
	callID  string
	created int64
	data    string
}

type opencodeMsgRow struct {
	id      string
	typ     string
	seq     int64
	created int64
	data    string
	parts   []opencodePartRow
}

func loadOpenCodeMessages(ctx context.Context, db *sql.DB, sessionID string, afterSeq int64) ([]opencodeMsgRow, error) {
	mrows, err := db.QueryContext(ctx, `
		SELECT id, type, seq, time_created, data
		FROM session_message
		WHERE session_id = ? AND seq > ? AND type IN ('user','assistant')
		ORDER BY seq ASC
	`, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	var out []opencodeMsgRow
	byID := map[string]int{}
	for mrows.Next() {
		var m opencodeMsgRow
		if err := mrows.Scan(&m.id, &m.typ, &m.seq, &m.created, &m.data); err != nil {
			return nil, err
		}
		byID[m.id] = len(out)
		out = append(out, m)
	}
	if err := mrows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}

	prows, err := db.QueryContext(ctx, `
		SELECT message_id, ordinal, type, COALESCE(call_id,''), time_created, data
		FROM session_part
		WHERE session_id = ?
		ORDER BY message_id, ordinal ASC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer prows.Close()
	for prows.Next() {
		var mid string
		var p opencodePartRow
		if err := prows.Scan(&mid, &p.ordinal, &p.typ, &p.callID, &p.created, &p.data); err != nil {
			return nil, err
		}
		if idx, ok := byID[mid]; ok {
			out[idx].parts = append(out[idx].parts, p)
		}
	}
	if err := prows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type opencodeToolPartData struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State struct {
		Status  string          `json:"status"`
		Input   json.RawMessage `json:"input"`
		Output  string          `json:"output"`
		Error   json.RawMessage `json:"error"` // OpenCode v2 为 StructuredError 对象，v1 可能为字符串
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Metadata struct {
			Exit *int `json:"exit"`
		} `json:"metadata"`
	} `json:"state"`
}

func parseOpenCodeErrorText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if m := strings.TrimSpace(obj.Message); m != "" {
			return m
		}
		return strings.TrimSpace(obj.Type)
	}
	return ""
}

func (t opencodeToolPartData) outputText() string {
	if s := strings.TrimSpace(t.State.Output); s != "" {
		return s
	}
	if s := parseOpenCodeErrorText(t.State.Error); s != "" {
		return s
	}
	var parts []string
	for _, c := range t.State.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func opencodeSessionMessages(ctx context.Context, db *sql.DB, sessionID, dir, title, modelJSON string, created, updated int64) ([]Message, fileState, error) {
	rows, err := loadOpenCodeMessages(ctx, db, sessionID, -1)
	if err != nil {
		return nil, fileState{}, err
	}
	var st fileState
	st.Cwd = strings.TrimSpace(dir)
	st.Title = strings.TrimSpace(title)
	st.Created = created
	st.Updated = updated
	if st.Updated == 0 {
		st.Updated = created
	}
	st.Model, st.Effort = parseOpenCodeModelJSON(modelJSON)

	var msgs []Message
	for _, r := range rows {
		at := r.created
		if at == 0 {
			at = st.Updated
		}
		switch r.typ {
		case "user":
			var u struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(r.data), &u) == nil {
				if txt := userText(&st, strings.TrimSpace(u.Text)); txt != "" {
					msgs = append(msgs, msg("user", txt, at))
				}
			}
		case "assistant":
			var a struct {
				Model opencodeModelSpec `json:"model"`
			}
			if json.Unmarshal([]byte(r.data), &a) == nil && a.Model.ID != "" {
				if m, ef := parseOpenCodeModelJSON(mustMarshalModel(a.Model)); m != "" {
					st.Model = m
					if ef != "" {
						st.Effort = ef
					}
				}
			}
			for _, p := range r.parts {
				pat := p.created
				if pat == 0 {
					pat = at
				}
				switch p.typ {
				case "text":
					var d struct {
						Text string `json:"text"`
					}
					if json.Unmarshal([]byte(p.data), &d) == nil {
						if txt := strings.TrimSpace(d.Text); txt != "" {
							msgs = append(msgs, msg("assistant", txt, pat))
						}
					}
				case "reasoning":
					var d struct {
						Text string `json:"text"`
					}
					if json.Unmarshal([]byte(p.data), &d) == nil {
						if txt := strings.TrimSpace(d.Text); txt != "" {
							msgs = append(msgs, msg("reasoning", txt, pat))
						}
					}
				case "tool":
					var td opencodeToolPartData
					if json.Unmarshal([]byte(p.data), &td) == nil && td.Name != "" {
						if c := toolCall(td.Name, td.State.Input); c != "" {
							msgs = append(msgs, msg("tool", c, pat))
						}
						if out := td.outputText(); out != "" {
							msgs = append(msgs, msg("tool", clip(out, toolClip), pat))
						}
					}
				}
			}
		}
	}
	for i := range msgs {
		msgs[i].Seq = i
	}
	st.Seq = len(msgs)
	return msgs, st, nil
}

func mustMarshalModel(m opencodeModelSpec) string {
	b, _ := json.Marshal(m)
	return string(b)
}

type opencodeFileAttachment struct {
	Path   string `json:"path"`
	URL    string `json:"url"`
	URI    string `json:"uri"`
	Mime   string `json:"mime"`
	Name   string `json:"name"`
	Source *struct {
		Type string `json:"type"`
		URI  string `json:"uri"`
	} `json:"source"`
}

func (f opencodeFileAttachment) localPathAndURL() (localPath, remoteURL string) {
	if p := strings.TrimSpace(f.Path); p != "" {
		return p, strings.TrimSpace(f.URL)
	}
	candidates := []string{f.URI, f.URL}
	if f.Source != nil {
		candidates = append([]string{f.Source.URI}, candidates...)
	}
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.HasPrefix(raw, "file://") {
			if u, err := url.Parse(raw); err == nil && u.Path != "" {
				return u.Path, ""
			}
		}
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			remoteURL = raw
		}
	}
	return "", remoteURL
}

func opencodeRowsToChatMessages(rows []opencodeMsgRow) []ChatMessage {
	var msgs []ChatMessage
	for _, r := range rows {
		off := r.seq * 2
		switch r.typ {
		case "user":
			var u struct {
				Text  string                   `json:"text"`
				Files []opencodeFileAttachment `json:"files"`
			}
			if json.Unmarshal([]byte(r.data), &u) != nil {
				continue
			}
			var blocks []ChatBlock
			hasFileImg := false
			for _, f := range u.Files {
				if strings.HasPrefix(f.Mime, "image/") {
					p, ustr := f.localPathAndURL()
					if p != "" || ustr != "" {
						hasFileImg = true
						blocks = append(blocks, sanitizeBlock(ChatBlock{Type: "image-ref", Path: p, URL: ustr}))
					}
				}
			}
			if txt := strings.TrimSpace(u.Text); txt != "" {
				if !hasFileImg {
					for _, b := range appendUserTextBlocks(nil, txt) {
						blocks = append(blocks, sanitizeBlock(b))
					}
				} else {
					blocks = append(blocks, sanitizeBlock(ChatBlock{Type: "text", Text: txt}))
				}
			}
			if len(blocks) > 0 {
				msgs = append(msgs, ChatMessage{
					ID: r.id, Role: "user", Blocks: blocks, Timestamp: stamp(r.created), Source: "transcript", Offset: off,
				})
			}
		case "assistant":
			var blocks []ChatBlock
			var results []ChatBlock
			for _, p := range r.parts {
				switch p.typ {
				case "reasoning":
					var d struct {
						Text string `json:"text"`
					}
					if json.Unmarshal([]byte(p.data), &d) == nil && strings.TrimSpace(d.Text) != "" {
						blocks = append(blocks, sanitizeBlock(ChatBlock{Type: "reasoning", Text: strings.TrimSpace(d.Text)}))
					}
				case "text":
					var d struct {
						Text string `json:"text"`
					}
					if json.Unmarshal([]byte(p.data), &d) == nil && strings.TrimSpace(d.Text) != "" {
						blocks = append(blocks, sanitizeBlock(ChatBlock{Type: "text", Text: strings.TrimSpace(d.Text)}))
					}
				case "tool":
					var td opencodeToolPartData
					if json.Unmarshal([]byte(p.data), &td) != nil || td.Name == "" {
						continue
					}
					cid := td.ID
					if cid == "" {
						cid = p.callID
					}
					blocks = append(blocks, sanitizeBlock(ChatBlock{
						Type: "tool-call", Name: td.Name, CallID: cid, Input: grokBlockInput(td.State.Input),
					}))
					if td.State.Status == "completed" || td.State.Status == "error" {
						out := td.outputText()
						isErr := td.State.Status == "error" || (td.State.Metadata.Exit != nil && *td.State.Metadata.Exit != 0)
						rb := sanitizeBlock(ChatBlock{
							Type: "tool-result", CallID: cid, Output: out, IsError: isErr,
						})
						rb.exitCode = td.State.Metadata.Exit
						results = append(results, rb)
					}
				}
			}
			if len(blocks) > 0 {
				msgs = append(msgs, ChatMessage{
					ID: r.id, Role: "assistant", Blocks: blocks, Timestamp: stamp(r.created), Source: "transcript", Offset: off,
				})
			}
			if len(results) > 0 {
				msgs = append(msgs, ChatMessage{
					ID: r.id + "-tools", Role: "tool", Blocks: results, Timestamp: stamp(r.created), Source: "transcript", Offset: off + 1,
				})
			}
		}
	}
	return msgs
}

func readOpenCodeChat(dbPath, sessionID string, limit int, beforeOffset int64) (ChatPage, error) {
	return readOpenCodeChatBudget(dbPath, sessionID, limit, beforeOffset, ChatPageBudget{})
}

func readOpenCodeChatBudget(dbPath, sessionID string, limit int, beforeOffset int64, budget ChatPageBudget) (ChatPage, error) {
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return ChatPage{}, ErrChatNotFound
	}
	defer db.Close()
	rows, err := loadOpenCodeMessages(context.Background(), db, sessionID, -1)
	if err != nil {
		return ChatPage{}, err
	}
	if len(rows) == 0 {
		var exists int
		if err := db.QueryRow(`SELECT 1 FROM session_v2 WHERE id=?`, sessionID).Scan(&exists); err != nil {
			return ChatPage{}, ErrChatNotFound
		}
		return ChatPage{}, nil
	}
	msgs := opencodeRowsToChatMessages(rows)
	if budget.active() {
		return windowBudget(msgs, budget.normalized(), beforeOffset), nil
	}
	if limit <= 0 {
		limit = 40
	}
	return window(msgs, limit, beforeOffset), nil
}

// readOpenCodeChatNew 按 Offset（seq*2）增量拉取新增消息，返回下一次的偏移。
func readOpenCodeChatNew(dbPath, sessionID string, from int64) ([]ChatMessage, int64, error) {
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return nil, from, err
	}
	defer db.Close()
	afterSeq := int64(-1)
	if from > 0 {
		// 退回一个 seq，以便捕获同一 assistant message 刚补齐的 tool-result（off+1）
		afterSeq = (from / 2) - 1
	}
	rows, err := loadOpenCodeMessages(context.Background(), db, sessionID, afterSeq)
	if err != nil {
		return nil, from, err
	}
	all := opencodeRowsToChatMessages(rows)
	var out []ChatMessage
	next := from
	for _, m := range all {
		if m.Offset >= from {
			out = append(out, m)
			if m.Offset+1 > next {
				next = m.Offset + 1
			}
		}
	}
	return out, next, nil
}

// readOpenCodeContext 读取 OpenCode 会话最新一条带单次请求 tokens 的 assistant 消息上下文用量，
// 不回退 session_v2 跨轮累计值（防止流式期间仪表盘跳到 100%）。
func readOpenCodeContext(dbPath, sessionID, modelHint string) (Context, bool) {
	bd, ok := readOpenCodeContextBreakdown(dbPath, sessionID, modelHint)
	return bd.Context, ok
}

func readOpenCodeContextBreakdown(dbPath, sessionID, modelHint string) (ContextBreakdown, bool) {
	db, err := openSQLiteRO(dbPath, 300)
	if err != nil {
		return ContextBreakdown{}, false
	}
	defer db.Close()
	var modelJSON string
	if err := db.QueryRow(`SELECT COALESCE(model,'') FROM session_v2 WHERE id=?`, sessionID).Scan(&modelJSON); err != nil {
		return ContextBreakdown{}, false
	}
	var lastData string
	err = db.QueryRow(`
		SELECT data FROM session_message
		WHERE session_id=? AND type='assistant' AND json_extract(data, '$.tokens.input') IS NOT NULL
		ORDER BY seq DESC LIMIT 1
	`, sessionID).Scan(&lastData)
	if err != nil || lastData == "" {
		return ContextBreakdown{}, false
	}
	var m struct {
		Model  opencodeModelSpec `json:"model"`
		Tokens *struct {
			Input int `json:"input"`
			Cache struct {
				Read  int `json:"read"`
				Write int `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	}
	if json.Unmarshal([]byte(lastData), &m) != nil || m.Tokens == nil {
		return ContextBreakdown{}, false
	}
	newIn := max(0, m.Tokens.Input)
	cached := max(0, m.Tokens.Cache.Read)
	cacheWrite := max(0, m.Tokens.Cache.Write)
	used := newIn + cached + cacheWrite
	if used <= 0 {
		return ContextBreakdown{}, false
	}
	if modelHint == "" && m.Model.ID != "" {
		modelHint, _ = parseOpenCodeModelJSON(mustMarshalModel(m.Model))
	}
	if modelHint == "" {
		modelHint, _ = parseOpenCodeModelJSON(modelJSON)
	}
	if base, _, ok := agent.SplitOpenCodeModelVariant(modelHint); ok {
		modelHint = base
	}
	window := 0
	if modelHint != "" {
		if catalog := loadOpenCodeCatalogFromDB(db, dbPath); len(catalog) > 0 {
			if meta, ok := agent.LookupOpenCodeCatalogMeta(catalog, modelHint); ok && meta.ContextLimit > 0 {
				window = meta.ContextLimit
			}
		}
	}
	return ContextBreakdown{
		Context:     Context{Used: used, Window: window},
		CachedInput: cached,
		CacheWrite:  cacheWrite,
		NewInput:    newIn,
	}, true
}

// opencodeCursor 跟踪单个 OpenCode 会话已发往手机端的消息摘要，捕获同一 seq 原地流式追加的 text / tool-call / tool-result；
// minOffset 记录首屏窗口左边界，避免长会话增量同步把首屏之前的旧消息误当新消息追加到底部。
type opencodeCursor struct {
	path      string
	stamp     string
	minOffset int64
	hashes    map[string][sha256.Size]byte
}

func opencodeMessageDigest(m ChatMessage) [sha256.Size]byte {
	b, _ := json.Marshal(m.Blocks)
	return sha256.Sum256(b)
}

func (c *ChatCursor) SeedOpenCode(path string, msgs []ChatMessage) {
	dbPath, _, ok := OpenCodeSource(path)
	if !ok {
		return
	}
	hashes := make(map[string][sha256.Size]byte, len(msgs))
	var minOff int64
	if len(msgs) > 0 {
		minOff = msgs[0].Offset
	}
	for _, m := range msgs {
		hashes[m.ID] = opencodeMessageDigest(m)
	}
	c.opencode = &opencodeCursor{path: path, stamp: cursorDBStamp(dbPath), minOffset: minOff, hashes: hashes}
}

func (c *ChatCursor) readOpenCodeNew(dbPath, sessionID, vpath string, from int64) ([]ChatMessage, int64, error) {
	stamp := cursorDBStamp(dbPath)
	if oc := c.opencode; oc != nil && oc.path == vpath && oc.stamp == stamp {
		return nil, from, nil
	}
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return nil, from, err
	}
	defer db.Close()
	afterSeq := int64(-1)
	if oc := c.opencode; oc != nil && oc.path == vpath && oc.minOffset > 0 {
		afterSeq = oc.minOffset/2 - 1
	} else if (c.opencode == nil || c.opencode.path != vpath) && from > 0 {
		afterSeq = from/2 - 1
	}
	rows, err := loadOpenCodeMessages(context.Background(), db, sessionID, afterSeq)
	if err != nil {
		return nil, from, err
	}
	all := opencodeRowsToChatMessages(rows)
	if c.opencode == nil || c.opencode.path != vpath {
		// 未经过 SeedOpenCode（直接调用 ReadNew）：按 from 偏移筛选，同时建立摘要缓存供后续增量复用
		hashes := make(map[string][sha256.Size]byte, len(all))
		var out []ChatMessage
		next := from
		for _, m := range all {
			if m.Offset < from {
				continue
			}
			hashes[m.ID] = opencodeMessageDigest(m)
			out = append(out, m)
			if m.Offset+1 > next {
				next = m.Offset + 1
			}
		}
		c.opencode = &opencodeCursor{path: vpath, stamp: stamp, minOffset: from, hashes: hashes}
		return out, next, nil
	}
	oc := c.opencode
	oc.stamp = stamp
	var out []ChatMessage
	next := from
	for _, m := range all {
		if m.Offset < oc.minOffset {
			continue
		}
		d := opencodeMessageDigest(m)
		if prev, seen := oc.hashes[m.ID]; !seen || prev != d {
			oc.hashes[m.ID] = d
			out = append(out, m)
		}
		if m.Offset+1 > next {
			next = m.Offset + 1
		}
	}
	return out, next, nil
}

// listOpenCodeSkillSessions 列出 opencode.db 里未归档会话的 ID、最新更新时间与 part 数量，
// 供 SkillStats 做单会话级缓存比对。
type opencodeSkillSession struct {
	id      string
	updated int64
	parts   int64
}

func listOpenCodeSkillSessions(ctx context.Context, dbPath string) ([]opencodeSkillSession, error) {
	if dbPath == "" {
		return nil, nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, nil
	}
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `
		SELECT s.id,
		       CASE WHEN COALESCE(MAX(p.time_updated), 0) > s.time_updated THEN COALESCE(MAX(p.time_updated), 0) ELSE s.time_updated END,
		       COUNT(p.ordinal)
		FROM session_v2 s
		LEFT JOIN session_part p ON p.session_id = s.id
		WHERE s.time_archived IS NULL
		GROUP BY s.id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []opencodeSkillSession
	for rows.Next() {
		var r opencodeSkillSession
		if err := rows.Scan(&r.id, &r.updated, &r.parts); err != nil {
			continue
		}
		if !opencodeSessionIDRe.MatchString(r.id) {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// scanOpenCode 扫描 opencode.db 单个会话里用过的技能、MCP、CLI 命令与网址。
func (s *UsageScanner) scanOpenCode(dbPath, sessionID string) (Usage, error) {
	stamp := cursorDBStamp(dbPath)
	if stamp == s.dbStamp && s.offset > 0 {
		return s.result(), nil
	}
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return Usage{}, err
	}
	defer db.Close()
	rows, err := loadOpenCodeMessages(context.Background(), db, sessionID, -1)
	if err != nil {
		return Usage{}, err
	}
	s.reset()
	for _, r := range rows {
		if r.created > 0 {
			s.at = time.UnixMilli(r.created)
		} else {
			s.at = time.Time{}
		}
		if r.typ == "user" {
			var u struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(r.data), &u) == nil && u.Text != "" {
				for _, raw := range webURLs(u.Text) {
					s.addURL(raw, ViaUser)
				}
			}
			continue
		}
		for _, p := range r.parts {
			if p.typ != "tool" {
				continue
			}
			if p.created > 0 {
				s.at = time.UnixMilli(p.created)
			}
			var td opencodeToolPartData
			if json.Unmarshal([]byte(p.data), &td) != nil || td.Name == "" {
				continue
			}
			s.opencodeTool(td)
		}
	}
	s.offset = 1
	s.dbStamp = stamp
	return s.result(), nil
}

func (s *UsageScanner) opencodeTool(td opencodeToolPartData) {
	name := td.Name
	low := strings.ToLower(name)
	var args map[string]any
	_ = json.Unmarshal(td.State.Input, &args)

	switch low {
	case "shell", "bash":
		if cmd, _ := args["command"].(string); cmd != "" {
			s.command(cmd)
		}
	case "read", "read_file":
		for _, k := range []string{"filePath", "file_path", "path"} {
			if p, _ := args[k].(string); p != "" {
				s.skillRead(p, "")
				break
			}
		}
	case "skill":
		if sn, _ := args["id"].(string); sn != "" {
			s.addSkill(sn)
		} else if sn, _ := args["name"].(string); sn != "" {
			s.addSkill(sn)
		}
	case "webfetch", "web_fetch":
		if u, _ := args["url"].(string); u != "" {
			s.addURL(u, name)
		}
	case "websearch", "web_search":
		q, _ := args["query"].(string)
		s.addSearch(q, name)
	default:
		// OpenCode 的 MCP 工具名按双下划线分隔（mcp__server__tool 或 server__tool）
		if srv, tool, ok := splitOpenCodeMCPTool(name); ok {
			failed := td.State.Status == "error"
			if failed {
				s.addMCPFailed(srv, tool)
			} else {
				s.mcpCall("", srv, tool)
			}
			if u, _ := args["url"].(string); u != "" {
				s.addURL(u, srv+"/"+tool)
			}
		}
	}
}

func splitOpenCodeMCPTool(name string) (server, tool string, ok bool) {
	if rest, has := strings.CutPrefix(name, "mcp__"); has {
		if srv, t, found := strings.Cut(rest, "__"); found && srv != "" && t != "" {
			return srv, t, true
		}
	}
	if srv, t, found := strings.Cut(name, "__"); found && srv != "" && t != "" {
		return srv, t, true
	}
	return "", "", false
}

func (s *UsageScanner) addMCPFailed(server, tool string) {
	s.seq++
	s.tools = append(s.tools, seqEvent{n: s.seq, e: UsageEvent{At: s.at, Server: server, Tool: tool, Failed: true}})
}

// scanOpenCodeImages 扫描 opencode.db 单会话中的图片附件与工具读取的图片文件。
func (s *ImageScanner) scanOpenCode(ctx context.Context, dbPath, sessionID string) ([]ToolImage, error) {
	stamp := cursorDBStamp(dbPath)
	if stamp == s.dbStamp && s.offset > 0 {
		return s.images, nil
	}
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := loadOpenCodeMessages(ctx, db, sessionID, -1)
	if err != nil {
		return nil, err
	}
	s.images = nil
	seen := map[string]bool{}
	addDisk := func(p, toolName string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] || !isImagePath(p) {
			return
		}
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			return
		}
		seen[p] = true
		s.images = append(s.images, ToolImage{Path: p, Tool: toolName, OnDisk: true})
	}
	for _, r := range rows {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if r.typ == "user" {
			var u struct {
				Files []opencodeFileAttachment `json:"files"`
			}
			if json.Unmarshal([]byte(r.data), &u) == nil {
				for _, f := range u.Files {
					if strings.HasPrefix(f.Mime, "image/") {
						if p, _ := f.localPathAndURL(); p != "" {
							addDisk(p, "user")
						}
					}
				}
			}
			continue
		}
		for _, p := range r.parts {
			if p.typ != "tool" {
				continue
			}
			var td opencodeToolPartData
			if json.Unmarshal([]byte(p.data), &td) != nil {
				continue
			}
			var args map[string]any
			if json.Unmarshal(td.State.Input, &args) == nil {
				for _, k := range []string{"filePath", "file_path", "path"} {
					if fp, _ := args[k].(string); fp != "" {
						addDisk(fp, td.Name)
					}
				}
			}
		}
	}
	s.offset = 1
	s.dbStamp = stamp
	return s.images, nil
}

// scanOpenCodeVideos 扫描 opencode.db 单会话工具输出中出现的本地视频路径。
func (s *VideoScanner) scanOpenCode(ctx context.Context, dbPath, sessionID string) ([]ToolVideo, error) {
	stamp := cursorDBStamp(dbPath)
	if stamp == s.dbStamp && s.offset > 0 {
		return s.videos, nil
	}
	db, err := openSQLiteRO(dbPath, 500)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := loadOpenCodeMessages(ctx, db, sessionID, -1)
	if err != nil {
		return nil, err
	}
	s.videos, s.seen = nil, map[string]int{}
	for _, r := range rows {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var at time.Time
		if r.created > 0 {
			at = time.UnixMilli(r.created)
		}
		for _, p := range r.parts {
			if p.typ != "tool" {
				continue
			}
			var td opencodeToolPartData
			if json.Unmarshal([]byte(p.data), &td) != nil {
				continue
			}
			out := td.outputText()
			if out == "" {
				continue
			}
			for _, m := range videoPathRe.FindAllStringSubmatch(out, -1) {
				if len(m) >= 2 {
					s.add(m[1], at)
				}
			}
		}
	}
	s.offset = 1
	s.dbStamp = stamp
	return s.videos, nil
}

func isImagePath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".tiff", ".heic":
		return true
	}
	return false
}

// DeleteOpenCodeChat 从 opencode.db 中事务级删除单条会话（依赖外键 ON DELETE CASCADE 清理消息、分片与引用），
// 不删除整个 opencode.db，其他会话不受影响。
func DeleteOpenCodeChat(ctx context.Context, dbPath, sessionID string) error {
	if !opencodeSessionIDRe.MatchString(sessionID) {
		return errors.New("invalid OpenCode session id")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	db, err := openOpenCodeWrite(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		if cursorDBBusy(err) {
			return ErrOpenCodeBusy
		}
		return err
	}
	defer tx.Rollback()
	// 递归清理自身及任意深度的子会话（session_v2.parent_id 无自引用外键级联）
	if _, err := tx.ExecContext(ctx, `
		WITH RECURSIVE tree(id) AS (
			SELECT id FROM session_v2 WHERE id = ?
			UNION
			SELECT s.id FROM session_v2 s JOIN tree t ON s.parent_id = t.id
		)
		DELETE FROM session_v2 WHERE id IN (SELECT id FROM tree)
	`, sessionID); err != nil {
		if cursorDBBusy(err) {
			return ErrOpenCodeBusy
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		if cursorDBBusy(err) {
			return ErrOpenCodeBusy
		}
		return err
	}
	return nil
}
