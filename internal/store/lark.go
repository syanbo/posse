package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxResultActions、MaxResultActionLen 是飞书结果卡最多附带的快捷操作按钮数及单个按钮文案长度上限。
const (
	MaxResultActions   = 3
	MaxResultActionLen = 60
)

// NormalizeResultActions 规范化并校验结果卡快捷操作按钮文案：去空白、去重，超过数量或长度上限时报错。
func NormalizeResultActions(in []string) ([]string, error) {
	var out []string
	for _, a := range in {
		a = strings.Join(strings.Fields(a), " ")
		if a == "" || slices.Contains(out, a) {
			continue
		}
		if strings.HasPrefix(a, "__posse_") {
			return nil, fmt.Errorf("action label %q uses a reserved prefix", a)
		}
		if utf8.RuneCountInString(a) > MaxResultActionLen {
			return nil, fmt.Errorf("an action label is longer than %d characters; keep action buttons short", MaxResultActionLen)
		}
		out = append(out, a)
	}
	if len(out) > MaxResultActions {
		return nil, fmt.Errorf("at most %d actions per reply", MaxResultActions)
	}
	return out, nil
}

// larkSchema 是本机私有的飞书机器人绑定、卡片关联与事件去重表（不进入局域网讨论同步）。
// 已取消「按话题隔离」：thread_key 列只为兼容旧库保留，打开库时自动停用旧的话题绑定（聊天记录保留在原群聊里）。
const larkSchema = `
CREATE TABLE IF NOT EXISTS lark_bindings (
	id TEXT PRIMARY KEY,
	bot_id TEXT NOT NULL,
	chat_id TEXT NOT NULL,
	chat_type TEXT NOT NULL DEFAULT '',
	thread_key TEXT NOT NULL DEFAULT '',
	discussion_key TEXT NOT NULL,
	member_id TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	permission_mode TEXT NOT NULL DEFAULT '',
	active INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS lark_bindings_active ON lark_bindings(bot_id, chat_id, thread_key) WHERE active = 1;
CREATE INDEX IF NOT EXISTS lark_bindings_disc ON lark_bindings(discussion_key);
UPDATE lark_bindings SET active=0 WHERE thread_key!='' AND active=1;

CREATE TABLE IF NOT EXISTS lark_cards (
	kind TEXT NOT NULL,
	ref_id TEXT NOT NULL,
	bot_id TEXT NOT NULL,
	chat_id TEXT NOT NULL,
	reply_to TEXT NOT NULL DEFAULT '',
	thread_id TEXT NOT NULL DEFAULT '',
	card_msg_id TEXT NOT NULL,
	discussion_key TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	actions TEXT NOT NULL DEFAULT '',
	acted_action TEXT NOT NULL DEFAULT '',
	card_spec TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (kind, ref_id)
);
CREATE INDEX IF NOT EXISTS lark_cards_msg ON lark_cards(card_msg_id);

CREATE TABLE IF NOT EXISTS lark_events (
	bot_id TEXT NOT NULL,
	event_key TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (bot_id, event_key)
);

CREATE TABLE IF NOT EXISTS lark_watermarks (
	bot_id TEXT NOT NULL,
	chat_id TEXT NOT NULL,
	last_seen_ms INTEGER NOT NULL,
	PRIMARY KEY (bot_id, chat_id)
);

CREATE TABLE IF NOT EXISTS lark_perm_requests (
	perm_id TEXT PRIMARY KEY,
	exec_id TEXT NOT NULL DEFAULT '',
	bot_id TEXT NOT NULL DEFAULT '',
	origin_chat_id TEXT NOT NULL DEFAULT '',
	origin_chat_name TEXT NOT NULL DEFAULT '',
	caller_open_id TEXT NOT NULL DEFAULT '',
	trust TEXT NOT NULL DEFAULT '',
	agent_name TEXT NOT NULL DEFAULT '',
	ws_label TEXT NOT NULL DEFAULT '',
	work_dir TEXT NOT NULL DEFAULT '',
	tool TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	blocked_segments TEXT NOT NULL DEFAULT '',
	rule_label TEXT NOT NULL DEFAULT '',
	allow_round INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'waiting',
	decided_by TEXT NOT NULL DEFAULT '',
	decided_source TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS lark_perm_deliveries (
	perm_id TEXT NOT NULL,
	delivery_chat_id TEXT NOT NULL DEFAULT '',
	card_msg_id TEXT NOT NULL,
	approver_open_id TEXT NOT NULL DEFAULT '',
	patch_state TEXT NOT NULL DEFAULT 'sent',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (perm_id, card_msg_id)
);
CREATE INDEX IF NOT EXISTS lark_perm_deliveries_msg ON lark_perm_deliveries(card_msg_id);

CREATE TABLE IF NOT EXISTS lark_rate_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	bot_id TEXT NOT NULL,
	caller_open_id TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS lark_rate_events_lookup ON lark_rate_events(bot_id, caller_open_id, created_at);

CREATE TABLE IF NOT EXISTS lark_task_runs (
	bot_id TEXT NOT NULL,
	task_guid TEXT NOT NULL,
	discussion_key TEXT NOT NULL,
	creator_open_id TEXT NOT NULL DEFAULT '',
	trust TEXT NOT NULL DEFAULT 'owner',
	state TEXT NOT NULL DEFAULT 'received',
	current_exec_id TEXT NOT NULL DEFAULT '',
	pending_question_id TEXT NOT NULL DEFAULT '',
	question_comment_id TEXT NOT NULL DEFAULT '',
	last_comment_id TEXT NOT NULL DEFAULT '',
	own_comment_ids TEXT NOT NULL DEFAULT '',
	step_seq INTEGER NOT NULL DEFAULT 0,
	step_count INTEGER NOT NULL DEFAULT 0,
	result_applied INTEGER NOT NULL DEFAULT 0,
	applied_output_keys TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (bot_id, task_guid)
);
CREATE INDEX IF NOT EXISTS lark_task_runs_disc ON lark_task_runs(discussion_key);
CREATE INDEX IF NOT EXISTS lark_task_runs_state ON lark_task_runs(state);
`

// LarkBinding 把一个飞书单聊/群/任务绑定到 Posse 里的一个讨论及当前活跃成员。
type LarkBinding struct {
	ID             string    `json:"id"`
	BotID          string    `json:"botId"`
	ChatID         string    `json:"chatId"`
	ChatType       string    `json:"chatType"` // p2p | group | task
	DiscussionKey  string    `json:"discussionKey"`
	MemberID       string    `json:"memberId,omitempty"`
	WorkspaceID    string    `json:"workspaceId,omitempty"`
	Agent          string    `json:"agent,omitempty"`
	PermissionMode string    `json:"permissionMode,omitempty"` // ask | skip
	Active         bool      `json:"active"`
	Exclusive      bool      `json:"exclusive,omitempty"`    // true 表示由飞书自动新建的专属讨论，/new 可直接归档换新
	IsOwner        bool      `json:"isOwner,omitempty"`      // true 表示本机主人发起的绑定（仅主人 p2p 允许与桌面 1:1 双向同步）
	LastCtxMsgID   string    `json:"lastCtxMsgId,omitempty"` // 该绑定最近一次已入库 Posse 讨论的飞书群消息 ID（用于群聊上下文增量拉取）
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// LarkCard 记录某次执行/提问/审批在飞书里对应的卡片消息 ID，用于节流更新与回调反查。
type LarkCard struct {
	Kind          string    `json:"kind"` // exec | result | question | perm
	RefID         string    `json:"refId"`
	BotID         string    `json:"botId"`
	ChatID        string    `json:"chatId"`
	ReplyTo       string    `json:"replyTo,omitempty"`
	ThreadID      string    `json:"threadId,omitempty"`
	CardMsgID     string    `json:"cardMsgId"`
	DiscussionKey string    `json:"discussionKey,omitempty"`
	Status        string    `json:"status,omitempty"`
	Actions       []string  `json:"actions,omitempty"`
	ActedAction   string    `json:"actedAction,omitempty"`
	CardSpec      string    `json:"cardSpec,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

const larkBindingCols = `id, bot_id, chat_id, chat_type, discussion_key, member_id, workspace_id, agent, permission_mode, active, exclusive, is_owner, last_ctx_msg_id, created_at, updated_at`

func (s *Store) ActiveLarkBinding(botID, chatID string) (LarkBinding, error) {
	return scanLarkBinding(s.reader().QueryRow(`
		SELECT `+larkBindingCols+`
		FROM lark_bindings WHERE bot_id=? AND chat_id=? AND thread_key='' AND active=1`,
		botID, chatID))
}

func (s *Store) LarkBindingByDiscussion(discKey string) (LarkBinding, error) {
	return scanLarkBinding(s.reader().QueryRow(`
		SELECT `+larkBindingCols+`
		FROM lark_bindings WHERE discussion_key=? ORDER BY active DESC, updated_at DESC LIMIT 1`,
		discKey))
}

func (s *Store) ListLarkBindings(botID string) ([]LarkBinding, error) {
	if botID != "" {
		return s.queryLarkBindings(`WHERE bot_id=? AND active=1`, botID)
	}
	return s.queryLarkBindings(`WHERE active=1`)
}

// LarkBindingsByDiscussion 是绑到该讨论的全部活跃飞书绑定（最近更新的在前）；几个飞书会话可以绑同一个群聊。
func (s *Store) LarkBindingsByDiscussion(discKey string) ([]LarkBinding, error) {
	return s.queryLarkBindings(`WHERE discussion_key=? AND active=1`, discKey)
}

func (s *Store) queryLarkBindings(where string, args ...any) ([]LarkBinding, error) {
	rows, err := s.reader().Query(`
		SELECT `+larkBindingCols+`
		FROM lark_bindings `+where+` ORDER BY updated_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LarkBinding
	for rows.Next() {
		b, err := scanLarkBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) SaveLarkBinding(b LarkBinding) error {
	if b.ID == "" {
		b.ID = NewID("lb_")
	}
	now := time.Now()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now
	act := 0
	if b.Active {
		act = 1
	}
	excl := 0
	if b.Exclusive {
		excl = 1
	}
	isOwner := 0
	if b.IsOwner {
		isOwner = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO lark_bindings(id, bot_id, chat_id, chat_type, thread_key, discussion_key, member_id, workspace_id, agent, permission_mode, active, exclusive, is_owner, last_ctx_msg_id, created_at, updated_at)
		VALUES(?,?,?,?,'',?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			member_id=excluded.member_id,
			workspace_id=excluded.workspace_id,
			agent=excluded.agent,
			permission_mode=excluded.permission_mode,
			active=excluded.active,
			exclusive=excluded.exclusive,
			is_owner=excluded.is_owner,
			last_ctx_msg_id=CASE WHEN excluded.last_ctx_msg_id!='' THEN excluded.last_ctx_msg_id ELSE lark_bindings.last_ctx_msg_id END,
			updated_at=excluded.updated_at`,
		b.ID, b.BotID, b.ChatID, b.ChatType, b.DiscussionKey, b.MemberID, b.WorkspaceID, b.Agent, b.PermissionMode, act, excl, isOwner, b.LastCtxMsgID, ms(b.CreatedAt), ms(b.UpdatedAt))
	return err
}

// UpdateLarkBindingLastCtxMsgID 推进飞书绑定的群聊上下文水位，不覆盖其他绑定字段。
func (s *Store) UpdateLarkBindingLastCtxMsgID(id, msgID string) error {
	if id == "" || msgID == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE lark_bindings SET last_ctx_msg_id=?, updated_at=? WHERE id=?`,
		msgID, ms(time.Now()), id)
	return err
}

func (s *Store) DeactivateLarkBinding(botID, chatID string) error {
	_, err := s.db.Exec(`UPDATE lark_bindings SET active=0, updated_at=? WHERE bot_id=? AND chat_id=? AND thread_key='' AND active=1`,
		ms(time.Now()), botID, chatID)
	return err
}

// DeactivateLarkBindingsByDiscussion 批量退役绑定到指定讨论的全部活跃飞书绑定（防止多绑定互相阻塞 /new）。
func (s *Store) DeactivateLarkBindingsByDiscussion(discKey string) error {
	_, err := s.db.Exec(`UPDATE lark_bindings SET active=0, updated_at=? WHERE discussion_key=? AND active=1`,
		ms(time.Now()), discKey)
	return err
}

func scanLarkBinding(row interface{ Scan(...any) error }) (LarkBinding, error) {
	var b LarkBinding
	var act, excl, isOwner int
	var created, updated int64
	err := row.Scan(&b.ID, &b.BotID, &b.ChatID, &b.ChatType, &b.DiscussionKey, &b.MemberID, &b.WorkspaceID, &b.Agent, &b.PermissionMode, &act, &excl, &isOwner, &b.LastCtxMsgID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	b.Active = act != 0
	b.Exclusive = excl != 0
	b.IsOwner = isOwner != 0
	b.CreatedAt = fromMS(created)
	b.UpdatedAt = fromMS(updated)
	return b, err
}

const larkCardCols = `kind, ref_id, bot_id, chat_id, reply_to, thread_id, card_msg_id, discussion_key, status, actions, acted_action, card_spec, updated_at`

func scanLarkCard(row interface{ Scan(...any) error }) (LarkCard, error) {
	var c LarkCard
	var actionsRaw string
	var updated int64
	err := row.Scan(&c.Kind, &c.RefID, &c.BotID, &c.ChatID, &c.ReplyTo, &c.ThreadID, &c.CardMsgID, &c.DiscussionKey, &c.Status, &actionsRaw, &c.ActedAction, &c.CardSpec, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	if actionsRaw != "" {
		_ = json.Unmarshal([]byte(actionsRaw), &c.Actions)
	}
	c.UpdatedAt = fromMS(updated)
	return c, nil
}

func (s *Store) SaveLarkCard(c LarkCard) error {
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = time.Now()
	}
	var actionsRaw string
	if len(c.Actions) > 0 {
		if b, err := json.Marshal(c.Actions); err == nil {
			actionsRaw = string(b)
		}
	}
	_, err := s.db.Exec(`
		INSERT INTO lark_cards(kind, ref_id, bot_id, chat_id, reply_to, thread_id, card_msg_id, discussion_key, status, actions, acted_action, card_spec, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(kind, ref_id) DO UPDATE SET
			reply_to=excluded.reply_to,
			thread_id=excluded.thread_id,
			card_msg_id=excluded.card_msg_id,
			status=excluded.status,
			actions=excluded.actions,
			acted_action=excluded.acted_action,
			card_spec=excluded.card_spec,
			updated_at=excluded.updated_at`,
		c.Kind, c.RefID, c.BotID, c.ChatID, c.ReplyTo, c.ThreadID, c.CardMsgID, c.DiscussionKey, c.Status, actionsRaw, c.ActedAction, c.CardSpec, ms(c.UpdatedAt))
	return err
}

func (s *Store) LarkCard(kind, refID string) (LarkCard, error) {
	return scanLarkCard(s.reader().QueryRow(`SELECT `+larkCardCols+` FROM lark_cards WHERE kind=? AND ref_id=?`, kind, refID))
}

func (s *Store) LarkCardByMessageID(cardMsgID string) (LarkCard, error) {
	if cardMsgID == "" {
		return LarkCard{}, ErrNotFound
	}
	return scanLarkCard(s.reader().QueryRow(`SELECT `+larkCardCols+` FROM lark_cards WHERE card_msg_id=? ORDER BY updated_at DESC LIMIT 1`, cardMsgID))
}

// ResolveLarkQuoteMessageID 将飞书原消息 ID（om_...）反查为同讨论内的站内 disc_messages.id，
// 先查 lark_cards（定位 Agent 回复卡/提问卡），再回退按消息正文中的 message_id= 定位人类消息，供点击引用跳转。
func (s *Store) ResolveLarkQuoteMessageID(discKey, larkMsgID string) string {
	discKey = strings.TrimSpace(discKey)
	larkMsgID = strings.TrimSpace(larkMsgID)
	if discKey == "" || larkMsgID == "" {
		return ""
	}
	r := s.reader()
	if card, err := s.LarkCardByMessageID(larkMsgID); err == nil && card.RefID != "" &&
		(card.DiscussionKey == "" || card.DiscussionKey == discKey) {
		var id string
		if card.Kind == "question" {
			_ = r.QueryRow(`SELECT id FROM disc_messages WHERE discussion=? AND question=? ORDER BY seq DESC LIMIT 1`, discKey, card.RefID).Scan(&id)
			if id != "" {
				return id
			}
		}
		_ = r.QueryRow(`SELECT id FROM disc_messages WHERE discussion=? AND execution=? AND kind='reply' ORDER BY seq DESC LIMIT 1`, discKey, card.RefID).Scan(&id)
		if id != "" {
			return id
		}
		_ = r.QueryRow(`SELECT message FROM disc_executions WHERE id=? AND discussion=? LIMIT 1`, card.RefID, discKey).Scan(&id)
		if id != "" {
			return id
		}
	}
	var id string
	_ = r.QueryRow(`SELECT id FROM disc_messages WHERE discussion=? AND body LIKE ? ORDER BY seq DESC LIMIT 1`,
		discKey, "%message_id="+larkMsgID+"%").Scan(&id)
	return id
}

// ClaimLarkResultAction 原子占领结果卡的一次性快捷操作按钮：仅当 acted_action 为空时写入并返回 true，防止并发双击或多人重复触发。
func (s *Store) ClaimLarkResultAction(execID, actedAction string) (bool, LarkCard, error) {
	if execID == "" || actedAction == "" {
		return false, LarkCard{}, nil
	}
	res, err := s.db.Exec(`UPDATE lark_cards SET acted_action=?, updated_at=? WHERE kind='result' AND ref_id=? AND acted_action=''`,
		actedAction, ms(time.Now()), execID)
	if err != nil {
		return false, LarkCard{}, err
	}
	n, _ := res.RowsAffected()
	card, cerr := s.LarkCard("result", execID)
	return n > 0, card, cerr
}

// ResetLarkResultAction 在触发跟进执行意外失败（非归档）时回滚已占领的 acted_action，使原按钮可重试。
func (s *Store) ResetLarkResultAction(execID, actedAction string) error {
	if execID == "" || actedAction == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE lark_cards SET acted_action='', updated_at=? WHERE kind='result' AND ref_id=? AND acted_action=?`,
		ms(time.Now()), execID, actedAction)
	return err
}

// MarkLarkEvent 记录事件去重键：首次返回 true，已处理过返回 false。顺手清理 7 天前的旧去重记录。
func (s *Store) MarkLarkEvent(botID, eventKey string, at time.Time) (bool, error) {
	if botID == "" || eventKey == "" {
		return false, nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO lark_events(bot_id, event_key, created_at) VALUES(?,?,?)`, botID, eventKey, ms(at))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		cutoff := at.Add(-7 * 24 * time.Hour)
		_, _ = s.db.Exec(`DELETE FROM lark_events WHERE created_at < ?`, ms(cutoff))
	}
	return n > 0, nil
}

// LarkPermRequest 持久化一次工具权限审批的来源上下文与终态，与实际投递卡片解耦，
// 保证卡片发往专属审批群或常驻进程重启后仍能按 perm_id 准确收口，不依赖点击回调的 chat_id。
type LarkPermRequest struct {
	PermID          string    `json:"permId"`
	ExecID          string    `json:"execId,omitempty"`
	BotID           string    `json:"botId,omitempty"`
	OriginChatID    string    `json:"originChatId,omitempty"`
	OriginChatName  string    `json:"originChatName,omitempty"`
	CallerOpenID    string    `json:"callerOpenId,omitempty"`
	Trust           string    `json:"trust,omitempty"`
	AgentName       string    `json:"agentName,omitempty"`
	WSLabel         string    `json:"wsLabel,omitempty"`
	WorkDir         string    `json:"workDir,omitempty"`
	Tool            string    `json:"tool,omitempty"`
	Summary         string    `json:"summary,omitempty"`
	BlockedSegments []string  `json:"blockedSegments,omitempty"`
	RuleLabel       string    `json:"ruleLabel,omitempty"`
	AllowRound      bool      `json:"allowRound,omitempty"`
	State           string    `json:"state,omitempty"` // waiting | allow | deny | timeout | cancelled
	DecidedBy       string    `json:"decidedBy,omitempty"`
	DecidedSource   string    `json:"decidedSource,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// LarkPermDelivery 记录某次审批请求实际投递到某个飞书会话的卡片消息（预留多审批人多投递扩展）。
type LarkPermDelivery struct {
	PermID         string    `json:"permId"`
	DeliveryChatID string    `json:"deliveryChatId"`
	CardMsgID      string    `json:"cardMsgId"`
	ApproverOpenID string    `json:"approverOpenId,omitempty"`
	PatchState     string    `json:"patchState,omitempty"` // sent | patched | failed
	UpdatedAt      time.Time `json:"updatedAt"`
}

const larkPermReqCols = `perm_id, exec_id, bot_id, origin_chat_id, origin_chat_name, caller_open_id, trust, agent_name, ws_label, work_dir, tool, summary, blocked_segments, rule_label, allow_round, state, decided_by, decided_source, created_at, updated_at`

func scanLarkPermRequest(row interface{ Scan(...any) error }) (LarkPermRequest, error) {
	var r LarkPermRequest
	var segsRaw string
	var allowRound int
	var created, updated int64
	err := row.Scan(&r.PermID, &r.ExecID, &r.BotID, &r.OriginChatID, &r.OriginChatName, &r.CallerOpenID, &r.Trust,
		&r.AgentName, &r.WSLabel, &r.WorkDir, &r.Tool, &r.Summary, &segsRaw, &r.RuleLabel, &allowRound,
		&r.State, &r.DecidedBy, &r.DecidedSource, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if segsRaw != "" {
		_ = json.Unmarshal([]byte(segsRaw), &r.BlockedSegments)
	}
	r.AllowRound = allowRound != 0
	r.CreatedAt = fromMS(created)
	r.UpdatedAt = fromMS(updated)
	return r, nil
}

func (s *Store) SaveLarkPermRequest(r LarkPermRequest) error {
	if strings.TrimSpace(r.PermID) == "" {
		return nil
	}
	now := time.Now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = now
	}
	if r.State == "" {
		r.State = "waiting"
	}
	segsRaw := ""
	if len(r.BlockedSegments) > 0 {
		if b, err := json.Marshal(r.BlockedSegments); err == nil {
			segsRaw = string(b)
		}
	}
	allowRound := 0
	if r.AllowRound {
		allowRound = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO lark_perm_requests(`+larkPermReqCols+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(perm_id) DO UPDATE SET
			state=excluded.state,
			decided_by=CASE WHEN excluded.decided_by!='' THEN excluded.decided_by ELSE lark_perm_requests.decided_by END,
			decided_source=CASE WHEN excluded.decided_source!='' THEN excluded.decided_source ELSE lark_perm_requests.decided_source END,
			updated_at=excluded.updated_at`,
		r.PermID, r.ExecID, r.BotID, r.OriginChatID, r.OriginChatName, r.CallerOpenID, r.Trust,
		r.AgentName, r.WSLabel, r.WorkDir, r.Tool, r.Summary, segsRaw, r.RuleLabel, allowRound,
		r.State, r.DecidedBy, r.DecidedSource, ms(r.CreatedAt), ms(r.UpdatedAt))
	return err
}

func (s *Store) GetLarkPermRequest(permID string) (LarkPermRequest, error) {
	if strings.TrimSpace(permID) == "" {
		return LarkPermRequest{}, ErrNotFound
	}
	return scanLarkPermRequest(s.reader().QueryRow(`SELECT `+larkPermReqCols+` FROM lark_perm_requests WHERE perm_id=?`, permID))
}

func (s *Store) UpdateLarkPermRequestDecision(permID, state, decidedBy, decidedSource string) error {
	if strings.TrimSpace(permID) == "" {
		return nil
	}
	_, err := s.db.Exec(`
		UPDATE lark_perm_requests
		SET state=?, decided_by=CASE WHEN ?!='' THEN ? ELSE decided_by END,
			decided_source=CASE WHEN ?!='' THEN ? ELSE decided_source END,
			updated_at=?
		WHERE perm_id=?`,
		state, decidedBy, decidedBy, decidedSource, decidedSource, ms(time.Now()), permID)
	return err
}

func (s *Store) SaveLarkPermDelivery(d LarkPermDelivery) error {
	if strings.TrimSpace(d.PermID) == "" || strings.TrimSpace(d.CardMsgID) == "" {
		return nil
	}
	if d.UpdatedAt.IsZero() {
		d.UpdatedAt = time.Now()
	}
	if d.PatchState == "" {
		d.PatchState = "sent"
	}
	_, err := s.db.Exec(`
		INSERT INTO lark_perm_deliveries(perm_id, delivery_chat_id, card_msg_id, approver_open_id, patch_state, updated_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(perm_id, card_msg_id) DO UPDATE SET
			patch_state=excluded.patch_state,
			updated_at=excluded.updated_at`,
		d.PermID, d.DeliveryChatID, d.CardMsgID, d.ApproverOpenID, d.PatchState, ms(d.UpdatedAt))
	return err
}

func (s *Store) ListLarkPermDeliveries(permID string) ([]LarkPermDelivery, error) {
	if strings.TrimSpace(permID) == "" {
		return nil, nil
	}
	rows, err := s.reader().Query(`
		SELECT perm_id, delivery_chat_id, card_msg_id, approver_open_id, patch_state, updated_at
		FROM lark_perm_deliveries WHERE perm_id=? ORDER BY updated_at ASC`, permID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LarkPermDelivery
	for rows.Next() {
		var d LarkPermDelivery
		var updated int64
		if err := rows.Scan(&d.PermID, &d.DeliveryChatID, &d.CardMsgID, &d.ApproverOpenID, &d.PatchState, &updated); err != nil {
			return nil, err
		}
		d.UpdatedAt = fromMS(updated)
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountLarkRateEvents 统计某外部调用者在 since 之后的触发次数（落库持久化，重启不清零）。
func (s *Store) CountLarkRateEvents(botID, callerOpenID string, since time.Time) (int, error) {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(callerOpenID) == "" {
		return 0, nil
	}
	var cnt int
	err := s.reader().QueryRow(`
		SELECT COUNT(*) FROM lark_rate_events
		WHERE bot_id=? AND caller_open_id=? AND created_at>=?`,
		botID, callerOpenID, ms(since)).Scan(&cnt)
	return cnt, err
}

// RecordLarkRateEvent 记录一次外部调用触发，并顺手清理 24 小时前的过期限流记录。
func (s *Store) RecordLarkRateEvent(botID, callerOpenID string, at time.Time) error {
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(callerOpenID) == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := s.db.Exec(`INSERT INTO lark_rate_events(bot_id, caller_open_id, created_at) VALUES(?,?,?)`,
		botID, callerOpenID, ms(at)); err != nil {
		return err
	}
	cutoff := at.Add(-24 * time.Hour)
	_, _ = s.db.Exec(`DELETE FROM lark_rate_events WHERE created_at < ?`, ms(cutoff))
	return nil
}

// DiscussionTerminalMeta 描述由群聊（讨论）托管的 worker 终端归属信息。
type DiscussionTerminalMeta struct {
	DiscussionID    string
	DiscussionTitle string
	MemberName      string
	LarkActive      bool
}

// DiscussionTerminals 返回所有由群聊（讨论）托管的 worker 终端元信息；
// 活跃飞书绑定（active = 1）同时标记 LarkActive=true，已退役绑定自动清除活跃飞书标记。
func (s *Store) DiscussionTerminals() (map[string]DiscussionTerminalMeta, error) {
	return s.DiscussionTerminalsContext(context.Background())
}

func (s *Store) DiscussionTerminalsContext(ctx context.Context) (map[string]DiscussionTerminalMeta, error) {
	rows, err := s.reader().QueryContext(ctx, `
		SELECT m.worker, m.discussion, COALESCE(d.title, ''), COALESCE(m.name, ''),
			EXISTS(SELECT 1 FROM lark_bindings b WHERE b.discussion_key = m.discussion AND b.active = 1)
		FROM disc_members m
		LEFT JOIN discussions d ON d.key = m.discussion
		WHERE m.worker != ''
		UNION ALL
		SELECT t.worker, t.discussion_id, COALESCE(d.title, ''), COALESCE(m.name, ''),
			EXISTS(SELECT 1 FROM lark_bindings b WHERE b.discussion_key = t.discussion_id AND b.active = 1)
		FROM tasks t
		LEFT JOIN discussions d ON d.key = t.discussion_id
		LEFT JOIN disc_members m ON m.task_id = t.id AND m.discussion = t.discussion_id
		WHERE t.worker != '' AND t.discussion_id != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]DiscussionTerminalMeta
	for rows.Next() {
		var worker string
		var meta DiscussionTerminalMeta
		var larkAct int
		if err := rows.Scan(&worker, &meta.DiscussionID, &meta.DiscussionTitle, &meta.MemberName, &larkAct); err != nil {
			return nil, err
		}
		meta.LarkActive = larkAct != 0
		if out == nil {
			out = map[string]DiscussionTerminalMeta{}
		}
		prev, exists := out[worker]
		if !exists {
			out[worker] = meta
			continue
		}
		// 优先保留带成员名/标题的记录，并合并活跃飞书状态
		if prev.MemberName == "" && meta.MemberName != "" {
			prev.MemberName = meta.MemberName
		}
		if prev.DiscussionTitle == "" && meta.DiscussionTitle != "" {
			prev.DiscussionTitle = meta.DiscussionTitle
		}
		if meta.LarkActive {
			prev.LarkActive = true
		}
		out[worker] = prev
	}
	return out, rows.Err()
}

// DiscussionTerminal 查询单个终端是否由群聊托管及其元信息。
func (s *Store) DiscussionTerminal(termID string) (DiscussionTerminalMeta, bool) {
	if termID == "" {
		return DiscussionTerminalMeta{}, false
	}
	var meta DiscussionTerminalMeta
	var larkAct int
	err := s.reader().QueryRow(`
		SELECT m.discussion, COALESCE(d.title, ''), COALESCE(m.name, ''),
			EXISTS(SELECT 1 FROM lark_bindings b WHERE b.discussion_key = m.discussion AND b.active = 1)
		FROM disc_members m
		LEFT JOIN discussions d ON d.key = m.discussion
		WHERE m.worker = ?
		UNION ALL
		SELECT t.discussion_id, COALESCE(d.title, ''), COALESCE(m.name, ''),
			EXISTS(SELECT 1 FROM lark_bindings b WHERE b.discussion_key = t.discussion_id AND b.active = 1)
		FROM tasks t
		LEFT JOIN discussions d ON d.key = t.discussion_id
		LEFT JOIN disc_members m ON m.task_id = t.id AND m.discussion = t.discussion_id
		WHERE t.worker = ? AND t.discussion_id != ''
		LIMIT 1`, termID, termID).Scan(&meta.DiscussionID, &meta.DiscussionTitle, &meta.MemberName, &larkAct)
	if err != nil {
		return DiscussionTerminalMeta{}, false
	}
	meta.LarkActive = larkAct != 0
	return meta, true
}

// LarkTerminalIDs 返回所有当前活跃（active = 1）飞书绑定讨论拉起的终端 ID。
func (s *Store) LarkTerminalIDs() (map[string]bool, error) {
	rows, err := s.reader().Query(`
		SELECT m.worker FROM disc_members m
		JOIN lark_bindings b ON b.discussion_key = m.discussion AND b.active = 1
		WHERE m.worker != ''
		UNION
		SELECT t.worker FROM tasks t
		JOIN lark_bindings b ON b.discussion_key = t.discussion_id AND b.active = 1
		WHERE t.worker != '' AND t.discussion_id != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]bool
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[id] = true
	}
	return out, rows.Err()
}

// IsLarkTerminal 判断单个终端是否属于某个当前活跃（active = 1）飞书绑定讨论的 worker。
func (s *Store) IsLarkTerminal(termID string) bool {
	if termID == "" {
		return false
	}
	var one int
	err := s.reader().QueryRow(`
		SELECT 1 FROM disc_members m
		JOIN lark_bindings b ON b.discussion_key = m.discussion AND b.active = 1
		WHERE m.worker = ?
		UNION ALL
		SELECT 1 FROM tasks t
		JOIN lark_bindings b ON b.discussion_key = t.discussion_id AND b.active = 1
		WHERE t.worker = ? AND t.discussion_id != ''
		LIMIT 1`, termID, termID).Scan(&one)
	return err == nil
}

// GetLarkWatermark 读取指定飞书机器人+会话最近一次成功处理或补拉到的事件水位时间。
func (s *Store) GetLarkWatermark(botID, chatID string) (time.Time, bool) {
	if botID == "" || chatID == "" {
		return time.Time{}, false
	}
	var lastMS int64
	if err := s.reader().QueryRow(`SELECT last_seen_ms FROM lark_watermarks WHERE bot_id=? AND chat_id=?`, botID, chatID).Scan(&lastMS); err != nil || lastMS <= 0 {
		return time.Time{}, false
	}
	return fromMS(lastMS), true
}

// AdvanceLarkWatermark 单调推进飞书机器人+会话的事件水位时间（只进不退）。
func (s *Store) AdvanceLarkWatermark(botID, chatID string, at time.Time) error {
	if botID == "" || chatID == "" || at.IsZero() {
		return nil
	}
	_, err := s.db.Exec(`
		INSERT INTO lark_watermarks(bot_id, chat_id, last_seen_ms) VALUES(?,?,?)
		ON CONFLICT(bot_id, chat_id) DO UPDATE SET last_seen_ms = CASE
			WHEN excluded.last_seen_ms > lark_watermarks.last_seen_ms THEN excluded.last_seen_ms
			ELSE lark_watermarks.last_seen_ms
		END`,
		botID, chatID, ms(at),
	)
	return err
}

// 飞书任务智能体运行态枚举。
const (
	LarkTaskRunReceived     = "received"
	LarkTaskRunRunning      = "running"
	LarkTaskRunWaitingHuman = "waiting_human"
	LarkTaskRunDone         = "done"
	LarkTaskRunFailed       = "failed"
	LarkTaskRunClosed       = "closed"
)

// LarkTaskRun 持久化一条飞书任务（task_guid）在 Posse 中的执行状态、防回环评论 ID 与幂等回写进度。
type LarkTaskRun struct {
	BotID             string    `json:"botId"`
	TaskGUID          string    `json:"taskGuid"`
	DiscussionKey     string    `json:"discussionKey"`
	CreatorOpenID     string    `json:"creatorOpenId,omitempty"`
	Trust             string    `json:"trust,omitempty"` // owner | external
	State             string    `json:"state"`           // received | running | waiting_human | done | failed | closed
	CurrentExecID     string    `json:"currentExecId,omitempty"`
	PendingQuestionID string    `json:"pendingQuestionId,omitempty"`
	QuestionCommentID string    `json:"questionCommentId,omitempty"`
	LastCommentID     string    `json:"lastCommentId,omitempty"`
	OwnCommentIDs     []string  `json:"ownCommentIds,omitempty"`
	StepSeq           int       `json:"stepSeq,omitempty"`
	StepCount         int       `json:"stepCount,omitempty"`
	ResultApplied     bool      `json:"resultApplied,omitempty"`
	AppliedOutputKeys []string  `json:"appliedOutputKeys,omitempty"`
	LastError         string    `json:"lastError,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

const larkTaskRunCols = `bot_id, task_guid, discussion_key, creator_open_id, trust, state, current_exec_id, pending_question_id, question_comment_id, last_comment_id, own_comment_ids, step_seq, step_count, result_applied, applied_output_keys, last_error, created_at, updated_at`

func scanLarkTaskRun(row interface{ Scan(...any) error }) (LarkTaskRun, error) {
	var r LarkTaskRun
	var ownJSON, appliedJSON string
	var resultApplied int
	var created, updated int64
	err := row.Scan(
		&r.BotID, &r.TaskGUID, &r.DiscussionKey, &r.CreatorOpenID, &r.Trust,
		&r.State, &r.CurrentExecID, &r.PendingQuestionID, &r.QuestionCommentID,
		&r.LastCommentID, &ownJSON, &r.StepSeq, &r.StepCount, &resultApplied,
		&appliedJSON, &r.LastError, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.ResultApplied = resultApplied != 0
	if ownJSON != "" {
		_ = json.Unmarshal([]byte(ownJSON), &r.OwnCommentIDs)
	}
	if appliedJSON != "" {
		_ = json.Unmarshal([]byte(appliedJSON), &r.AppliedOutputKeys)
	}
	r.CreatedAt = fromMS(created)
	r.UpdatedAt = fromMS(updated)
	return r, nil
}

// SaveLarkTaskRun 写入或更新一条飞书任务智能体运行态记录。
func (s *Store) SaveLarkTaskRun(r LarkTaskRun) error {
	now := time.Now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	if r.State == "" {
		r.State = LarkTaskRunReceived
	}
	if r.Trust == "" {
		r.Trust = TrustOwner
	}
	var ownJSON, appliedJSON string
	if len(r.OwnCommentIDs) > 0 {
		// 仅保留最近 200 条自身评论 ID，避免长寿任务无限膨胀
		ids := r.OwnCommentIDs
		if len(ids) > 200 {
			ids = ids[len(ids)-200:]
		}
		if b, err := json.Marshal(ids); err == nil {
			ownJSON = string(b)
		}
	}
	if len(r.AppliedOutputKeys) > 0 {
		keys := r.AppliedOutputKeys
		if len(keys) > 200 {
			keys = keys[len(keys)-200:]
		}
		if b, err := json.Marshal(keys); err == nil {
			appliedJSON = string(b)
		}
	}
	_, err := s.db.Exec(`
		INSERT INTO lark_task_runs(`+larkTaskRunCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(bot_id, task_guid) DO UPDATE SET
			discussion_key=excluded.discussion_key,
			creator_open_id=excluded.creator_open_id,
			trust=excluded.trust,
			state=excluded.state,
			current_exec_id=excluded.current_exec_id,
			pending_question_id=excluded.pending_question_id,
			question_comment_id=excluded.question_comment_id,
			last_comment_id=excluded.last_comment_id,
			own_comment_ids=excluded.own_comment_ids,
			step_seq=excluded.step_seq,
			step_count=excluded.step_count,
			result_applied=excluded.result_applied,
			applied_output_keys=excluded.applied_output_keys,
			last_error=excluded.last_error,
			updated_at=excluded.updated_at`,
		r.BotID, r.TaskGUID, r.DiscussionKey, r.CreatorOpenID, r.Trust,
		r.State, r.CurrentExecID, r.PendingQuestionID, r.QuestionCommentID,
		r.LastCommentID, ownJSON, r.StepSeq, r.StepCount, boolInt(r.ResultApplied),
		appliedJSON, r.LastError, ms(r.CreatedAt), ms(r.UpdatedAt),
	)
	return err
}

func (s *Store) LarkTaskRun(botID, taskGUID string) (LarkTaskRun, error) {
	return scanLarkTaskRun(s.reader().QueryRow(
		`SELECT `+larkTaskRunCols+` FROM lark_task_runs WHERE bot_id=? AND task_guid=?`,
		botID, taskGUID,
	))
}

func (s *Store) LarkTaskRunByDiscussion(discKey string) (LarkTaskRun, error) {
	return scanLarkTaskRun(s.reader().QueryRow(
		`SELECT `+larkTaskRunCols+` FROM lark_task_runs WHERE discussion_key=? ORDER BY updated_at DESC LIMIT 1`,
		discKey,
	))
}

func (s *Store) ListLarkTaskRunsByStates(botID string, states ...string) ([]LarkTaskRun, error) {
	if len(states) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(states))
	args := make([]any, 0, len(states)+1)
	query := `SELECT ` + larkTaskRunCols + ` FROM lark_task_runs WHERE `
	if botID != "" {
		query += `bot_id=? AND `
		args = append(args, botID)
	}
	for i, st := range states {
		placeholders[i] = "?"
		args = append(args, st)
	}
	query += `state IN (` + strings.Join(placeholders, ",") + `) ORDER BY updated_at DESC`
	rows, err := s.reader().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LarkTaskRun
	for rows.Next() {
		r, err := scanLarkTaskRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
