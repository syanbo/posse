package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	DiscQueueStateQueued    = "queued"
	DiscQueueStatePromoting = "promoting"
	DiscQueueStateRecalled  = "recalled"
	DiscQueueStatePromoted  = "promoted"

	// DiscQueuePauseUserStop 表示房主主动停止当前轮次时自动暂停本讨论预发送队列。
	DiscQueuePauseUserStop = "user_stop"
	// DiscQueuePauseSendFailed 表示调度器自动提升预发送项失败时暂停队列并保留原条目。
	DiscQueuePauseSendFailed = "send_failed"

	// DiscQueueRecallTTL 是召回附件原地复用租约与已提升幂等键墓碑的有效期（24 小时）。
	DiscQueueRecallTTL = 24 * time.Hour
)

// DiscQueuedMessage 是讨论尚未落入 disc_messages 的持久化预发送队列项（含 24h 召回租约与幂等墓碑状态）。
type DiscQueuedMessage struct {
	ID            string       `json:"id"`
	Discussion    string       `json:"discussion"`
	ClientID      string       `json:"clientId,omitempty"`
	Target        string       `json:"target,omitempty"`
	Body          string       `json:"body"`
	Quote         string       `json:"quote,omitempty"`
	Attachments   []Attachment `json:"attachments,omitempty"`
	SyncToLark    bool         `json:"syncToLark,omitempty"`
	State         string       `json:"state"`
	RecalledToken string       `json:"recalledToken,omitempty"`
	RecalledAt    *time.Time   `json:"recalledAt,omitempty"`
	SortOrder     int64        `json:"sortOrder,omitempty"`
	CreatedAt     time.Time    `json:"createdAt"`
}

// RecalledAttachmentRef 引用一条仍处于有效租约期内的召回草稿附件，用于桌面与移动端免重传原地复用。
type RecalledAttachmentRef struct {
	Token        string `json:"token"`
	AttachmentID string `json:"attachmentId"`
}

// EnqueueDiscMessageInput 描述写入 disc_queued_messages 的纯数据入参（附件文件须在事务外先落盘）。
type EnqueueDiscMessageInput struct {
	Discussion          string
	ClientID            string
	Target              string
	Body                string
	Quote               string
	Attachments         []Attachment
	RecalledAttachments []RecalledAttachmentRef // 可选：事务内原子复核召回租约仍存活且未过期
	SyncToLark          bool
	At                  time.Time
}

// PromoteDiscQueuedInput 描述原子弹出预发送项并提升为正式消息的入参。
type PromoteDiscQueuedInput struct {
	Discussion      string
	QueueID         string
	ResolvedTarget  string // 队列项 target 为空时回退使用的默认目标成员 ID
	FrontOfQueue    bool   // true 时将生成执行的 QueueOrder 置于成员当前 pending 最小值之前
	RequireUnpaused bool   // true 时在事务内要求 discussions.queue_paused == 0，防止与软停竞态抢跑
	FromPromoting   bool   // true 时要求目标条目处于 sendNow 预占态 state='promoting'
	At              time.Time
}

// PromoteDiscQueuedResult 返回原子提升后的正式消息、初始执行及队列剩余状态。
type PromoteDiscQueuedResult struct {
	Draft          DiscQueuedMessage
	Message        DiscMessage
	Executions     []Execution
	RemainingCount int
	QueuePaused    bool
	WasEmptyBefore bool
}

const discQueueCols = `id,discussion,client_id,target,body,quote,attachments_json,sync_to_lark,state,recalled_token,recalled_at,sort_order,created_at`

func scanDiscQueuedMessage(row interface{ Scan(...any) error }) (DiscQueuedMessage, error) {
	var q DiscQueuedMessage
	var attsRaw string
	var syncLark int
	var recalledAt, createdAt int64
	err := row.Scan(
		&q.ID, &q.Discussion, &q.ClientID, &q.Target, &q.Body, &q.Quote,
		&attsRaw, &syncLark, &q.State, &q.RecalledToken, &recalledAt, &q.SortOrder, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return q, ErrNotFound
	}
	if err != nil {
		return q, err
	}
	if attsRaw != "" && attsRaw != "[]" {
		_ = json.Unmarshal([]byte(attsRaw), &q.Attachments)
	}
	q.SyncToLark = syncLark != 0
	if recalledAt > 0 {
		t := fromMS(recalledAt)
		q.RecalledAt = &t
	}
	q.CreatedAt = fromMS(createdAt)
	return q, nil
}

func newRecallToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "rt_" + hex.EncodeToString(b)
}

func discQueuePromotedClientID(queueID string) string {
	return "discq-" + queueID
}

// EnqueueDiscMessage 纯 SQL 写入预发送队列项，支持同讨论内非空 client_id 幂等去重（含 queued/promoting/promoted），
// 事务内原子复核 recalledAttachments 租约有效性，并推进讨论版本号。
func (s *Store) EnqueueDiscMessage(in EnqueueDiscMessageInput) (item DiscQueuedMessage, dup bool, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		clientID := strings.TrimSpace(in.ClientID)
		if clientID != "" {
			old, qerr := scanDiscQueuedMessage(tx.QueryRow(
				`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND client_id=?`,
				in.Discussion, clientID,
			))
			if qerr == nil {
				if old.State == DiscQueueStateQueued || old.State == DiscQueueStatePromoting || old.State == DiscQueueStatePromoted {
					item, dup = old, true
					return nil
				}
				return fmt.Errorf("%w: queued message was already %s", ErrConflict, old.State)
			}
			if !errors.Is(qerr, ErrNotFound) {
				return qerr
			}
		}
		if err := activeDiscussion(tx, in.Discussion); err != nil {
			return err
		}
		at := in.At
		if at.IsZero() {
			at = time.Now()
		}
		if len(in.RecalledAttachments) > 0 {
			if err := verifyRecalledAttachmentsTx(tx, in.Discussion, in.RecalledAttachments, at); err != nil {
				return err
			}
		}
		if in.Quote != "" {
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_messages WHERE id=? AND discussion=?`, in.Quote, in.Discussion).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("%w: quoted message", ErrNotFound)
			}
		}
		target := strings.TrimSpace(in.Target)
		if target != "" {
			m, merr := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=? AND discussion=?`, target, in.Discussion))
			if merr != nil {
				return merr
			}
			if m.RemovedAt != nil {
				return ErrMemberGone
			}
		}
		var nextSort int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) + 1 FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting')`, in.Discussion).Scan(&nextSort); err != nil {
			return err
		}
		attsJSON := "[]"
		if len(in.Attachments) > 0 {
			b, merr := json.Marshal(in.Attachments)
			if merr != nil {
				return merr
			}
			attsJSON = string(b)
		}
		id := NewID("dq_") + NewID("")
		if _, err := tx.Exec(
			`INSERT INTO disc_queued_messages(id,discussion,client_id,target,body,quote,attachments_json,sync_to_lark,state,recalled_token,recalled_at,sort_order,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, in.Discussion, clientID, target, in.Body, in.Quote, attsJSON, boolInt(in.SyncToLark),
			DiscQueueStateQueued, "", 0, nextSort, ms(at),
		); err != nil {
			if isUnique(err) {
				return fmt.Errorf("%w: duplicate queued message", ErrConflict)
			}
			return err
		}
		if _, err := bump(tx, in.Discussion); err != nil {
			return err
		}
		item, err = scanDiscQueuedMessage(tx.QueryRow(`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=?`, id))
		return err
	})
	return item, dup, err
}

// ListQueuedDiscMessages 返回讨论当前所有处于 queued 状态的预发送项（按 sort_order、created_at 升序）。
func (s *Store) ListQueuedDiscMessages(discussion string) ([]DiscQueuedMessage, error) {
	return collect(s.reader(), scanDiscQueuedMessage,
		`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND state='queued' ORDER BY sort_order ASC, created_at ASC, rowid ASC`,
		discussion,
	)
}

// DiscQueueSnapshot 在同一只读快照事务中同步读取讨论的排队列表与最新暂停状态，消除并发提升带来的瞬态撕裂。
func (s *Store) DiscQueueSnapshot(ctx context.Context, discussion string) (drafts []DiscQueuedMessage, paused bool, reason, pauseErr string, err error) {
	rtx, err := s.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, "", "", err
	}
	defer rtx.Rollback()

	var pausedInt int
	if err := rtx.QueryRowContext(ctx, `SELECT queue_paused, queue_pause_reason, queue_pause_error FROM discussions WHERE key=?`, discussion).
		Scan(&pausedInt, &reason, &pauseErr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, "", "", ErrNotFound
		}
		return nil, false, "", "", err
	}
	drafts, err = collectContext(ctx, rtx, scanDiscQueuedMessage,
		`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND state='queued' ORDER BY sort_order ASC, created_at ASC, rowid ASC`,
		discussion,
	)
	if err != nil {
		return nil, false, "", "", err
	}
	return drafts, pausedInt != 0, reason, pauseErr, nil
}

// DiscQueuedMessage 按 ID 读取一条预发送记录（不限 state）。
func (s *Store) DiscQueuedMessage(id string) (DiscQueuedMessage, error) {
	return scanDiscQueuedMessage(s.reader().QueryRow(`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=?`, id))
}

// DiscQueuedMessageByClientID 按讨论与客户端幂等键查询预发送记录。
func (s *Store) DiscQueuedMessageByClientID(discussion, clientID string) (DiscQueuedMessage, error) {
	if clientID == "" {
		return DiscQueuedMessage{}, ErrNotFound
	}
	return scanDiscQueuedMessage(s.reader().QueryRow(
		`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND client_id=?`,
		discussion, clientID,
	))
}

// DiscQueuedMessageByRecallToken 按讨论与召回租约令牌查询召回记录。
func (s *Store) DiscQueuedMessageByRecallToken(discussion, token string) (DiscQueuedMessage, error) {
	token = strings.TrimSpace(token)
	if discussion == "" || token == "" {
		return DiscQueuedMessage{}, ErrNotFound
	}
	return scanDiscQueuedMessage(s.reader().QueryRow(
		`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND state='recalled' AND recalled_token=?`,
		discussion, token,
	))
}

// DefaultQueueTargetMemberID 返回讨论下空 target 预发送项唯一归属的默认成员 ID，与 defaultDirectBotTarget 口径严格一致。
func (s *Store) DefaultQueueTargetMemberID(discussion string) (string, error) {
	return defaultEmptyTargetMemberIDTx(s.reader(), discussion)
}

// EarliestQueuedDiscMessageForMember 返回指定成员在某讨论下最早的一条 queued 预发送项。
// includeEmptyTarget 为 true 时同时匹配 target=” 的默认路由条目（仅限默认成员）。
func (s *Store) EarliestQueuedDiscMessageForMember(discussion, memberID string, includeEmptyTarget bool) (DiscQueuedMessage, error) {
	if includeEmptyTarget {
		return scanDiscQueuedMessage(s.reader().QueryRow(
			`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND state='queued' AND (target=? OR target='') ORDER BY sort_order ASC, created_at ASC, rowid ASC LIMIT 1`,
			discussion, memberID,
		))
	}
	return scanDiscQueuedMessage(s.reader().QueryRow(
		`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND state='queued' AND target=? ORDER BY sort_order ASC, created_at ASC, rowid ASC LIMIT 1`,
		discussion, memberID,
	))
}

// BeginPromoteDiscQueuedMessage 在 sendNow 停止前序轮次前，将 queued 项原子 CAS 预占为 state='promoting'，
// 防止停前序耗时窗口内被并发 recall/remove 或重复 sendNow 抢走同一草稿。
func (s *Store) BeginPromoteDiscQueuedMessage(discussion, id string) (DiscQueuedMessage, error) {
	var out DiscQueuedMessage
	err := s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, discussion); err != nil {
			return err
		}
		q, qerr := scanDiscQueuedMessage(tx.QueryRow(
			`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=? AND discussion=?`,
			id, discussion,
		))
		if errors.Is(qerr, ErrNotFound) {
			var promoted int
			if tx.QueryRow(`SELECT 1 FROM disc_messages WHERE discussion=? AND client_id=? LIMIT 1`, discussion, discQueuePromotedClientID(id)).Scan(&promoted) == nil && promoted == 1 {
				return fmt.Errorf("%w: queued message already promoted", ErrConflict)
			}
			return ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		if q.State != DiscQueueStateQueued {
			return fmt.Errorf("%w: queued message is %s", ErrConflict, q.State)
		}
		res, uerr := tx.Exec(`UPDATE disc_queued_messages SET state=? WHERE id=? AND discussion=? AND state='queued'`, DiscQueueStatePromoting, id, discussion)
		if uerr != nil {
			return uerr
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: queued message state changed", ErrConflict)
		}
		q.State = DiscQueueStatePromoting
		out = q
		return nil
	})
	return out, err
}

// AbortPromoteDiscQueuedMessage 在 sendNow 停前序失败或中止时将预占的 promoting 项回滚回 queued。
func (s *Store) AbortPromoteDiscQueuedMessage(discussion, id string) error {
	return s.withTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE disc_queued_messages SET state=? WHERE id=? AND discussion=? AND state=?`,
			DiscQueueStateQueued, id, discussion, DiscQueueStatePromoting)
		return err
	})
}

// RecoverPromotingDiscQueuedMessages 在常驻进程启动对账时自愈因异常退出残留的 state='promoting' 草稿，
// 将其回滚回 queued，防止草稿永久卡死在不可见状态。
func (s *Store) RecoverPromotingDiscQueuedMessages() (int64, error) {
	var recovered int64
	err := s.withTx(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT DISTINCT discussion FROM disc_queued_messages WHERE state=?`, DiscQueueStatePromoting)
		if err != nil {
			return err
		}
		var discs []string
		for rows.Next() {
			var k string
			if serr := rows.Scan(&k); serr != nil {
				rows.Close()
				return serr
			}
			discs = append(discs, k)
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return rerr
		}
		rows.Close()
		if len(discs) == 0 {
			return nil
		}
		res, err := tx.Exec(`UPDATE disc_queued_messages SET state=? WHERE state=?`, DiscQueueStateQueued, DiscQueueStatePromoting)
		if err != nil {
			return err
		}
		recovered, _ = res.RowsAffected()
		for _, k := range discs {
			_, _ = bump(tx, k)
		}
		return nil
	})
	return recovered, err
}

// RecallDiscQueuedMessage 原子将 queued 项转为 state='recalled' 并签发 24h 召回令牌；
// 若已被调度器或 sendNow 预占/提升为正式消息（或已非 queued），返回 ErrConflict。
func (s *Store) RecallDiscQueuedMessage(discussion, id string, at time.Time) (DiscQueuedMessage, error) {
	var out DiscQueuedMessage
	err := s.withTx(func(tx *sql.Tx) error {
		q, qerr := scanDiscQueuedMessage(tx.QueryRow(
			`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=? AND discussion=?`,
			id, discussion,
		))
		if errors.Is(qerr, ErrNotFound) {
			var promoted int
			if tx.QueryRow(`SELECT 1 FROM disc_messages WHERE discussion=? AND client_id=? LIMIT 1`, discussion, discQueuePromotedClientID(id)).Scan(&promoted) == nil && promoted == 1 {
				return fmt.Errorf("%w: queued message already promoted", ErrConflict)
			}
			return ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		if q.State != DiscQueueStateQueued {
			return fmt.Errorf("%w: queued message is already %s", ErrConflict, q.State)
		}
		if at.IsZero() {
			at = time.Now()
		}
		tok := newRecallToken()
		res, uerr := tx.Exec(
			`UPDATE disc_queued_messages SET state=?, recalled_token=?, recalled_at=? WHERE id=? AND discussion=? AND state='queued'`,
			DiscQueueStateRecalled, tok, ms(at), id, discussion,
		)
		if uerr != nil {
			return uerr
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: queued message already promoted", ErrConflict)
		}
		if err := clearDiscQueuePausedIfEmptyTx(tx, discussion); err != nil {
			return err
		}
		if _, err := bump(tx, discussion); err != nil {
			return err
		}
		out, uerr = scanDiscQueuedMessage(tx.QueryRow(`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=?`, id))
		return uerr
	})
	return out, err
}

// RemoveDiscQueuedMessage 移除整条 queued 预发送项，或在 attachmentID 非空时仅移出该条中的单张附件
// （若移出后正文与附件均为空则自动删除整条）。返回被移除/更新后的条目及不再被任何消息或队列引用的附件 ID。
func (s *Store) RemoveDiscQueuedMessage(discussion, id, attachmentID string) (removed *DiscQueuedMessage, deleteAttIDs []string, err error) {
	attachmentID = strings.TrimSpace(attachmentID)
	err = s.withTx(func(tx *sql.Tx) error {
		q, qerr := scanDiscQueuedMessage(tx.QueryRow(
			`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=? AND discussion=?`,
			id, discussion,
		))
		if errors.Is(qerr, ErrNotFound) {
			var promoted int
			if tx.QueryRow(`SELECT 1 FROM disc_messages WHERE discussion=? AND client_id=? LIMIT 1`, discussion, discQueuePromotedClientID(id)).Scan(&promoted) == nil && promoted == 1 {
				return fmt.Errorf("%w: queued message already promoted", ErrConflict)
			}
			return ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		if q.State != DiscQueueStateQueued {
			return fmt.Errorf("%w: queued message is %s", ErrConflict, q.State)
		}

		var candidates []string
		if attachmentID == "" {
			for _, a := range q.Attachments {
				if a.ID != "" {
					candidates = append(candidates, a.ID)
				}
			}
			res, derr := tx.Exec(`DELETE FROM disc_queued_messages WHERE id=? AND discussion=? AND state='queued'`, id, discussion)
			if derr != nil {
				return derr
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrConflict
			}
			cp := q
			removed = &cp
		} else {
			idx := slices.IndexFunc(q.Attachments, func(a Attachment) bool { return a.ID == attachmentID })
			if idx < 0 {
				return fmt.Errorf("%w: attachment %s", ErrNotFound, attachmentID)
			}
			candidates = append(candidates, q.Attachments[idx].ID)
			nextAtts := slices.Delete(slices.Clone(q.Attachments), idx, idx+1)
			if strings.TrimSpace(q.Body) == "" && len(nextAtts) == 0 {
				res, derr := tx.Exec(`DELETE FROM disc_queued_messages WHERE id=? AND discussion=? AND state='queued'`, id, discussion)
				if derr != nil {
					return derr
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return ErrConflict
				}
				cp := q
				cp.Attachments = nil
				removed = &cp
			} else {
				raw := "[]"
				if len(nextAtts) > 0 {
					b, merr := json.Marshal(nextAtts)
					if merr != nil {
						return merr
					}
					raw = string(b)
				}
				if _, uerr := tx.Exec(`UPDATE disc_queued_messages SET attachments_json=? WHERE id=? AND discussion=? AND state='queued'`, raw, id, discussion); uerr != nil {
					return uerr
				}
				cp := q
				cp.Attachments = nextAtts
				removed = &cp
			}
		}
		if err := clearDiscQueuePausedIfEmptyTx(tx, discussion); err != nil {
			return err
		}
		if deleteAttIDs, err = unreferencedAttachmentIDsTx(tx, discussion, candidates); err != nil {
			return err
		}
		_, err = bump(tx, discussion)
		return err
	})
	return removed, deleteAttIDs, err
}

// SetDiscQueuePaused 设置或清除讨论的预发送队列暂停状态并推进讨论版本号。
func (s *Store) SetDiscQueuePaused(discussion string, paused bool, reason, pauseErr string) error {
	return s.withTx(func(tx *sql.Tx) error {
		d, err := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, discussion))
		if err != nil {
			return err
		}
		if d.Status != DiscussionActive {
			return ErrArchived
		}
		if !paused {
			reason, pauseErr = "", ""
		}
		if d.QueuePaused == paused && d.QueuePauseReason == reason && d.QueuePauseError == pauseErr {
			return nil
		}
		if _, err := tx.Exec(`UPDATE discussions SET queue_paused=?, queue_pause_reason=?, queue_pause_error=? WHERE key=?`,
			boolInt(paused), reason, pauseErr, discussion); err != nil {
			return err
		}
		_, err = bump(tx, discussion)
		return err
	})
}

// ResumeDiscQueue 解除讨论预发送队列的暂停状态并清空暂停原因与错误信息。
func (s *Store) ResumeDiscQueue(discussion string) error {
	return s.SetDiscQueuePaused(discussion, false, "", "")
}

// PromoteDiscQueuedMessage 在单个纯 SQL 写事务内校验并弹出指定预发送项，
// 调用 postMessageMultiTx 写入正式消息与初始执行（带不可合并 "discq-" 前缀与可选置顶 QueueOrder）。
// 带非空 client_id 的项转为 state='promoted' 墓碑（清空 attachments_json，沿用 24h TTL 回收）以保障提升后弱网重试幂等；
// 若弹出后队列仍有余项则保留原本的 queue_paused 状态，仅当队列变空时清零 queue_paused。
func (s *Store) PromoteDiscQueuedMessage(in PromoteDiscQueuedInput) (PromoteDiscQueuedResult, error) {
	var res PromoteDiscQueuedResult
	err := s.withTx(func(tx *sql.Tx) error {
		d, derr := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, in.Discussion))
		if derr != nil {
			return derr
		}
		if d.Status != DiscussionActive {
			return ErrArchived
		}
		if in.RequireUnpaused && d.QueuePaused {
			return fmt.Errorf("%w: discussion queue is paused", ErrConflict)
		}
		q, qerr := scanDiscQueuedMessage(tx.QueryRow(
			`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE id=? AND discussion=?`,
			in.QueueID, in.Discussion,
		))
		if errors.Is(qerr, ErrNotFound) {
			var promoted int
			if tx.QueryRow(`SELECT 1 FROM disc_messages WHERE discussion=? AND client_id=? LIMIT 1`, in.Discussion, discQueuePromotedClientID(in.QueueID)).Scan(&promoted) == nil && promoted == 1 {
				return fmt.Errorf("%w: queued message already promoted", ErrConflict)
			}
			return ErrNotFound
		}
		if qerr != nil {
			return qerr
		}
		wantState := DiscQueueStateQueued
		if in.FromPromoting {
			wantState = DiscQueueStatePromoting
		}
		if q.State != wantState {
			return fmt.Errorf("%w: queued message is %s", ErrConflict, q.State)
		}
		at := in.At
		if at.IsZero() {
			at = time.Now()
		}
		// 先将当前行置为 promoted（带 client_id 留作 24h 幂等墓碑）或删除（无 client_id），
		// 确保后续 frontMemberQueueOrderTx 计算剩余 queued 草稿最小时间时不包含本条。
		var chgRes sql.Result
		var chgErr error
		if q.ClientID != "" {
			chgRes, chgErr = tx.Exec(
				`UPDATE disc_queued_messages SET state=?, attachments_json='[]', recalled_token='', recalled_at=? WHERE id=? AND discussion=? AND state=?`,
				DiscQueueStatePromoted, ms(at), q.ID, in.Discussion, wantState,
			)
		} else {
			chgRes, chgErr = tx.Exec(`DELETE FROM disc_queued_messages WHERE id=? AND discussion=? AND state=?`, q.ID, in.Discussion, wantState)
		}
		if chgErr != nil {
			return chgErr
		}
		if n, _ := chgRes.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: queued message already promoted", ErrConflict)
		}
		target := cmp.Or(strings.TrimSpace(q.Target), strings.TrimSpace(in.ResolvedTarget))
		msg, execs, _, perr := postMessageMultiTx(tx, PostInput{
			Discussion:   in.Discussion,
			ClientID:     discQueuePromotedClientID(q.ID),
			Body:         q.Body,
			Quote:        q.Quote,
			Target:       target,
			Attachments:  q.Attachments,
			At:           at,
			FrontOfQueue: in.FrontOfQueue,
		})
		if perr != nil {
			return perr
		}
		var remaining int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting')`, in.Discussion).Scan(&remaining); err != nil {
			return err
		}
		paused := d.QueuePaused
		if remaining == 0 && (d.QueuePaused || d.QueuePauseReason != "" || d.QueuePauseError != "") {
			if _, err := tx.Exec(`UPDATE discussions SET queue_paused=0, queue_pause_reason='', queue_pause_error='' WHERE key=?`, in.Discussion); err != nil {
				return err
			}
			paused = false
		}
		res = PromoteDiscQueuedResult{
			Draft:          q,
			Message:        msg,
			Executions:     execs,
			RemainingCount: remaining,
			QueuePaused:    paused,
			WasEmptyBefore: d.MsgSeq == 0,
		}
		return nil
	})
	return res, err
}

// LookupRecalledAttachments 校验并返回仍处于 24h 租约期内的召回附件元数据快照（纯只读查询，在事务外做磁盘复核使用）。
func (s *Store) LookupRecalledAttachments(discussion string, refs []RecalledAttachmentRef, now time.Time) ([]Attachment, error) {
	return lookupRecalledAttachmentsQuerier(s.reader(), discussion, refs, now)
}

func verifyRecalledAttachmentsTx(tx querier, discussion string, refs []RecalledAttachmentRef, now time.Time) error {
	_, err := lookupRecalledAttachmentsQuerier(tx, discussion, refs, now)
	return err
}

func lookupRecalledAttachmentsQuerier(q querier, discussion string, refs []RecalledAttachmentRef, now time.Time) ([]Attachment, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	byToken := make(map[string]DiscQueuedMessage, len(refs))
	out := make([]Attachment, 0, len(refs))
	seenAtt := make(map[string]bool, len(refs))
	for _, ref := range refs {
		tok := strings.TrimSpace(ref.Token)
		attID := strings.TrimSpace(ref.AttachmentID)
		if tok == "" || attID == "" {
			return nil, fmt.Errorf("%w: invalid recalled attachment reference", ErrNotFound)
		}
		rec, ok := byToken[tok]
		if !ok {
			var err error
			rec, err = scanDiscQueuedMessage(q.QueryRow(
				`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=? AND state='recalled' AND recalled_token=?`,
				discussion, tok,
			))
			if err != nil {
				return nil, err
			}
			if rec.RecalledAt == nil || now.Sub(*rec.RecalledAt) > DiscQueueRecallTTL {
				return nil, fmt.Errorf("%w: recalled attachment lease expired", ErrNotFound)
			}
			byToken[tok] = rec
		}
		idx := slices.IndexFunc(rec.Attachments, func(a Attachment) bool { return a.ID == attID })
		if idx < 0 {
			return nil, fmt.Errorf("%w: recalled attachment %s not found", ErrNotFound, attID)
		}
		if seenAtt[attID] {
			continue
		}
		seenAtt[attID] = true
		out = append(out, rec.Attachments[idx])
	}
	return out, nil
}

// PurgeExpiredRecalledDiscMessages 清理早于 cutoff 的过期召回租约行与已提升幂等墓碑行，
// 按讨论返回可从磁盘安全删除的未引用附件 ID 列表。
func (s *Store) PurgeExpiredRecalledDiscMessages(cutoff time.Time) (map[string][]string, error) {
	var cleanup map[string][]string
	err := s.withTx(func(tx *sql.Tx) error {
		expired, qerr := collect(tx, scanDiscQueuedMessage,
			`SELECT `+discQueueCols+` FROM disc_queued_messages WHERE state IN ('recalled','promoted') AND recalled_at > 0 AND recalled_at < ?`,
			ms(cutoff),
		)
		if qerr != nil || len(expired) == 0 {
			return qerr
		}
		byDisc := map[string][]string{}
		for _, q := range expired {
			if _, derr := tx.Exec(`DELETE FROM disc_queued_messages WHERE id=? AND state IN ('recalled','promoted')`, q.ID); derr != nil {
				return derr
			}
			for _, a := range q.Attachments {
				if a.ID != "" {
					byDisc[q.Discussion] = append(byDisc[q.Discussion], a.ID)
				}
			}
		}
		for discKey, cands := range byDisc {
			unref, uerr := unreferencedAttachmentIDsTx(tx, discKey, cands)
			if uerr != nil {
				return uerr
			}
			if len(unref) > 0 {
				if cleanup == nil {
					cleanup = map[string][]string{}
				}
				cleanup[discKey] = unref
			}
		}
		return nil
	})
	return cleanup, err
}

// ReferencedAttachmentIDs 返回指定讨论中仍被正式消息或预发送/召回草稿引用的全部附件 ID 集合，供启动孤儿清扫与删盘前复核使用。
func (s *Store) ReferencedAttachmentIDs(discussion string) (map[string]bool, error) {
	return referencedAttachmentIDsQuerier(s.reader(), discussion)
}

// --- 事务内队列辅助函数（严格仅使用 tx querier，禁止触碰 Store 指针或任何外部 I/O）

func frontMemberQueueOrderTx(tx querier, discKey, memberID string, nowMS int64) (int64, error) {
	var minExec sql.NullInt64
	if err := tx.QueryRow(
		`SELECT MIN(CASE WHEN queue_order > 0 THEN queue_order ELSE created_at END) FROM disc_executions WHERE member=? AND state IN ('queued','held','blocked')`,
		memberID,
	).Scan(&minExec); err != nil {
		return 0, err
	}
	var minDraft sql.NullInt64
	if err := tx.QueryRow(
		`SELECT MIN(created_at) FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting')`,
		discKey,
	).Scan(&minDraft); err != nil {
		return 0, err
	}
	minVal := nowMS
	if minExec.Valid && minExec.Int64 > 0 && minExec.Int64 < minVal {
		minVal = minExec.Int64
	}
	if minDraft.Valid && minDraft.Int64 > 0 && minDraft.Int64 < minVal {
		minVal = minDraft.Int64
	}
	if minVal <= 1 {
		// 极罕见：若已有 pending 执行的 queue_order 已触底为 1，顺延已有项后再把置顶项放到 1，保证始终 > 0 且最先执行。
		if _, err := tx.Exec(
			`UPDATE disc_executions SET queue_order = CASE WHEN queue_order > 0 THEN queue_order + 1 ELSE created_at + 1 END WHERE member=? AND state IN ('queued','held','blocked')`,
			memberID,
		); err != nil {
			return 0, err
		}
		return 1, nil
	}
	return minVal - 1, nil
}

func pauseDiscQueueIfNonEmptyTx(tx querier, discKey, reason string) (bool, error) {
	if discKey == "" {
		return false, nil
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting')`, discKey).Scan(&n); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE discussions SET queue_paused=1, queue_pause_reason=?, queue_pause_error='' WHERE key=?`, reason, discKey); err != nil {
		return false, err
	}
	return true, nil
}

func clearDiscQueuePausedIfEmptyTx(tx querier, discKey string) error {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting')`, discKey).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		_, err := tx.Exec(`UPDATE discussions SET queue_paused=0, queue_pause_reason='', queue_pause_error='' WHERE key=?`, discKey)
		return err
	}
	return nil
}

// defaultEmptyTargetMemberIDTx 解析讨论下空 target 预发送项唯一归属的默认成员 ID：
// 1. 1:1 机器人直聊（discussions.bot_id != ”）归属匹配 bot_id 的活跃成员；
// 2. 绑定飞书会话（含双绑定共享群）归属 lark_bindings(active=1) 按 updated_at DESC 的首个活跃绑定成员；
// 3. 仅有 1 名活跃成员时归属该成员；其余情况返回空串。
func defaultEmptyTargetMemberIDTx(q querier, discKey string) (string, error) {
	var discBot string
	if err := q.QueryRow(`SELECT bot_id FROM discussions WHERE key=?`, discKey).Scan(&discBot); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	rows, err := q.Query(`SELECT id, bot_id FROM disc_members WHERE discussion=? AND removed_at IS NULL ORDER BY created_at ASC, rowid ASC`, discKey)
	if err != nil {
		return "", err
	}
	type activeMember struct {
		id    string
		botID string
	}
	var active []activeMember
	activeSet := map[string]bool{}
	for rows.Next() {
		var am activeMember
		if serr := rows.Scan(&am.id, &am.botID); serr != nil {
			rows.Close()
			return "", serr
		}
		active = append(active, am)
		activeSet[am.id] = true
	}
	if rerr := rows.Err(); rerr != nil {
		rows.Close()
		return "", rerr
	}
	rows.Close()

	if discBot != "" {
		for _, am := range active {
			if am.botID == discBot {
				return am.id, nil
			}
		}
	}
	bRows, berr := q.Query(`SELECT member_id FROM lark_bindings WHERE discussion_key=? AND active=1 ORDER BY updated_at DESC, rowid DESC`, discKey)
	if berr == nil {
		defer bRows.Close()
		for bRows.Next() {
			var mid string
			if bRows.Scan(&mid) == nil && mid != "" && activeSet[mid] {
				return mid, nil
			}
		}
	}
	if len(active) == 1 {
		return active[0].id, nil
	}
	return "", nil
}

func includesEmptyTargetTx(tx querier, discKey string, targets []Member) (bool, error) {
	targetSet := make(map[string]bool, len(targets))
	for _, m := range targets {
		targetSet[m.ID] = true
	}
	defID, err := defaultEmptyTargetMemberIDTx(tx, discKey)
	if err != nil {
		return false, err
	}
	if defID != "" && targetSet[defID] {
		return true, nil
	}
	rows, err := tx.Query(`SELECT id FROM disc_members WHERE discussion=? AND removed_at IS NULL`, discKey)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	activeCount := 0
	allTargeted := true
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		activeCount++
		if !targetSet[id] {
			allTargeted = false
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return activeCount <= 1 || allTargeted, nil
}

func hasQueuedMessagesForMembersTx(tx querier, discKey string, targets []Member) (bool, error) {
	if len(targets) == 0 {
		return false, nil
	}
	includeEmpty, err := includesEmptyTargetTx(tx, discKey, targets)
	if err != nil {
		return false, err
	}
	args := make([]any, 0, len(targets)+2)
	args = append(args, discKey)
	holders := make([]string, 0, len(targets)+1)
	for _, m := range targets {
		holders = append(holders, "?")
		args = append(args, m.ID)
	}
	if includeEmpty {
		holders = append(holders, "?")
		args = append(args, "")
	}
	var n int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting') AND target IN (`+strings.Join(holders, ",")+`)`,
		args...,
	).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func deleteMemberQueuedMessagesTx(tx querier, discKey string, m Member) ([]string, error) {
	return deleteMembersQueuedMessagesTx(tx, discKey, []Member{m})
}

func deleteMembersQueuedMessagesTx(tx querier, discKey string, targets []Member) ([]string, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	includeEmpty, err := includesEmptyTargetTx(tx, discKey, targets)
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(targets)+2)
	args = append(args, discKey)
	holders := make([]string, 0, len(targets)+1)
	for _, m := range targets {
		holders = append(holders, "?")
		args = append(args, m.ID)
	}
	if includeEmpty {
		holders = append(holders, "?")
		args = append(args, "")
	}
	where := `WHERE discussion=? AND target IN (` + strings.Join(holders, ",") + `)`
	qs, err := collect(tx, scanDiscQueuedMessage, `SELECT `+discQueueCols+` FROM disc_queued_messages `+where, args...)
	if err != nil {
		return nil, err
	}
	if len(qs) == 0 {
		return nil, nil
	}
	var cands []string
	for _, q := range qs {
		for _, a := range q.Attachments {
			if a.ID != "" {
				cands = append(cands, a.ID)
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM disc_queued_messages `+where, args...); err != nil {
		return nil, err
	}
	if err := clearDiscQueuePausedIfEmptyTx(tx, discKey); err != nil {
		return nil, err
	}
	return unreferencedAttachmentIDsTx(tx, discKey, cands)
}

func deleteAllDiscQueuedMessagesTx(tx querier, discKey string) ([]string, error) {
	qs, err := collect(tx, scanDiscQueuedMessage, `SELECT `+discQueueCols+` FROM disc_queued_messages WHERE discussion=?`, discKey)
	if err != nil {
		return nil, err
	}
	if len(qs) == 0 {
		return nil, nil
	}
	var cands []string
	for _, q := range qs {
		for _, a := range q.Attachments {
			if a.ID != "" {
				cands = append(cands, a.ID)
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM disc_queued_messages WHERE discussion=?`, discKey); err != nil {
		return nil, err
	}
	return unreferencedAttachmentIDsTx(tx, discKey, cands)
}

func unreferencedAttachmentIDsTx(tx querier, discKey string, candidates []string) ([]string, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	refs, err := referencedAttachmentIDsQuerier(tx, discKey)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(candidates))
	var out []string
	for _, id := range candidates {
		if id == "" || seen[id] || refs[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

func referencedAttachmentIDsQuerier(q querier, discKey string) (map[string]bool, error) {
	refs := map[string]bool{}
	collectJSON := func(query string, args ...any) error {
		rows, err := q.Query(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			if raw == "" || raw == "[]" {
				continue
			}
			var atts []Attachment
			if json.Unmarshal([]byte(raw), &atts) == nil {
				for _, a := range atts {
					if a.ID != "" {
						refs[a.ID] = true
					}
				}
			}
		}
		return rows.Err()
	}
	if err := collectJSON(`SELECT attachments FROM disc_messages WHERE discussion=? AND attachments != ''`, discKey); err != nil {
		return nil, err
	}
	if err := collectJSON(`SELECT attachments_json FROM disc_queued_messages WHERE discussion=? AND attachments_json != '' AND attachments_json != '[]'`, discKey); err != nil {
		return nil, err
	}
	return refs, nil
}
