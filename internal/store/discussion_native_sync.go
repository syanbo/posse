package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	NativeSyncRoleUser      = "user"
	NativeSyncRoleAssistant = "assistant"
	NativeSyncClientPrefix  = "nsync-"

	nativeSyncDigestMaxPerMember = 256
	nativeSyncDigestTTL          = 24 * time.Hour
)

// NativeSyncDigestRecord 是持久化在 disc_native_sync_digests 中的一条已注入/已定稿去重摘要。
type NativeSyncDigestRecord struct {
	ID        int64
	MemberID  string
	Role      string
	Digest    string
	AltDigest string
	CreatedAt time.Time
}

// NativeSyncDigestMatch 描述反向同步本拍已匹配、需在同一写事务中消费的一条摘要。
type NativeSyncDigestMatch struct {
	Role   string
	Digest string
}

// LocalSyncedTurn 表示从原生机器人终端直接输入并反向同步回本地讨论流的一条消息。
type LocalSyncedTurn struct {
	Role      string // "user" | "assistant"
	Body      string
	ClientID  string // 必填，须以 "nsync-" 开头保证幂等
	CreatedAt time.Time
}

// InsertLocalSyncedTurnsInput 是 Store.InsertLocalSyncedTurns 的纯 SQL 批量入参。
type InsertLocalSyncedTurnsInput struct {
	Discussion     string
	MemberID       string
	SessionID      string
	TurnKey        string
	Offset         int64
	Turns          []LocalSyncedTurn
	ConsumeDigests []NativeSyncDigestMatch
	At             time.Time
}

// InsertLocalSyncedTurnsResult 返回实际新插入的本地讨论消息与幂等跳过条数。
type InsertLocalSyncedTurnsResult struct {
	Inserted []DiscMessage
	Skipped  int
}

// NormalizeNativeSyncText 规范化原生终端与 Posse 注入/定稿正文的换行与空白差异，用于去重摘要与无 UUID 幂等键计算。
func NormalizeNativeSyncText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// NativeSyncDigest 计算规范化正文的 SHA-256 十六进制摘要；空正文返回空串。
func NativeSyncDigest(s string) string {
	norm := NormalizeNativeSyncText(s)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// RecordNativeSyncDigest 持久化一条原生机器人已注入请求或已定稿回复的规范化摘要，并在同事务内按 TTL 与每成员容量上限裁剪。
func (s *Store) RecordNativeSyncDigest(memberID, role, digest, altDigest string, at time.Time) error {
	memberID = strings.TrimSpace(memberID)
	role = strings.TrimSpace(role)
	digest = strings.TrimSpace(digest)
	altDigest = strings.TrimSpace(altDigest)
	if memberID == "" || role == "" || (digest == "" && altDigest == "") {
		return nil
	}
	if digest == "" {
		digest, altDigest = altDigest, ""
	}
	if altDigest == digest {
		altDigest = ""
	}
	if at.IsZero() {
		at = time.Now()
	}
	return s.withTx(func(tx *sql.Tx) error {
		return recordNativeSyncDigestTx(tx, memberID, role, digest, altDigest, at)
	})
}

func recordNativeSyncDigestTx(tx querier, memberID, role, digest, altDigest string, at time.Time) error {
	memberID = strings.TrimSpace(memberID)
	role = strings.TrimSpace(role)
	digest = strings.TrimSpace(digest)
	altDigest = strings.TrimSpace(altDigest)
	if memberID == "" || role == "" || (digest == "" && altDigest == "") {
		return nil
	}
	if digest == "" {
		digest, altDigest = altDigest, ""
	}
	if altDigest == digest {
		altDigest = ""
	}
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := tx.Exec(
		`INSERT INTO disc_native_sync_digests(member_id, role, digest, alt_digest, created_at) VALUES(?,?,?,?,?)`,
		memberID, role, digest, altDigest, ms(at),
	); err != nil {
		return err
	}
	cutoff := ms(at.Add(-nativeSyncDigestTTL))
	if _, err := tx.Exec(
		`DELETE FROM disc_native_sync_digests WHERE member_id=? AND created_at < ?`,
		memberID, cutoff,
	); err != nil {
		return err
	}
	_, err := tx.Exec(
		`DELETE FROM disc_native_sync_digests
		 WHERE member_id=? AND id NOT IN (
		   SELECT id FROM disc_native_sync_digests WHERE member_id=? ORDER BY id DESC LIMIT ?
		 )`,
		memberID, memberID, nativeSyncDigestMaxPerMember,
	)
	return err
}

// ListNativeSyncDigests 按插入顺序返回该成员当前未消费的去重摘要列表（自动过滤已过 TTL 的旧行）。
func (s *Store) ListNativeSyncDigests(memberID string, now time.Time) ([]NativeSyncDigestRecord, error) {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := ms(now.Add(-nativeSyncDigestTTL))
	rows, err := s.reader().Query(
		`SELECT id, member_id, role, digest, alt_digest, created_at
		 FROM disc_native_sync_digests
		 WHERE member_id=? AND created_at >= ?
		 ORDER BY id ASC`,
		memberID, cutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NativeSyncDigestRecord
	for rows.Next() {
		var r NativeSyncDigestRecord
		var created int64
		if err := rows.Scan(&r.ID, &r.MemberID, &r.Role, &r.Digest, &r.AltDigest, &created); err != nil {
			return nil, err
		}
		r.CreatedAt = fromMS(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// MemberHasActiveExecution 报告该成员当前是否存在 starting/running/waiting 状态的 Posse 执行轮次。
func (s *Store) MemberHasActiveExecution(memberID string) (bool, error) {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" {
		return false, nil
	}
	var one int
	err := s.reader().QueryRow(
		`SELECT 1 FROM disc_executions WHERE member=? AND state IN `+inList(activeStates)+` LIMIT 1`,
		memberID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ExistingDiscMessageClientIDs 批量检查一组 client_id 中哪些已存在于该讨论的 disc_messages 中。
func (s *Store) ExistingDiscMessageClientIDs(discKey string, clientIDs []string) (map[string]bool, error) {
	out := make(map[string]bool)
	if discKey == "" || len(clientIDs) == 0 {
		return out, nil
	}
	uniq := make([]string, 0, len(clientIDs))
	seen := make(map[string]bool, len(clientIDs))
	for _, cid := range clientIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" || seen[cid] {
			continue
		}
		seen[cid] = true
		uniq = append(uniq, cid)
	}
	for start := 0; start < len(uniq); start += 400 {
		batch := uniq[start:min(start+400, len(uniq))]
		args := make([]any, 0, len(batch)+1)
		args = append(args, discKey)
		for _, cid := range batch {
			args = append(args, cid)
		}
		rows, err := s.reader().Query(
			`SELECT client_id FROM disc_messages WHERE discussion=? AND client_id IN (?`+strings.Repeat(",?", len(batch)-1)+`)`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var cid string
			if serr := rows.Scan(&cid); serr != nil {
				rows.Close()
				return nil, serr
			}
			out[cid] = true
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return nil, rerr
		}
		rows.Close()
	}
	return out, nil
}

// UpdateMemberNativeSyncCursor 仅更新成员的原生终端反向同步三元游标，不推进讨论 rev。
func (s *Store) UpdateMemberNativeSyncCursor(memberID, sessionID, turnKey string, offset int64) error {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" {
		return nil
	}
	if offset < 0 {
		offset = 0
	}
	_, err := s.db.Exec(
		`UPDATE disc_members
		 SET native_sync_session_id=?, native_sync_turn_key=?, native_sync_offset=?
		 WHERE id=? AND removed_at IS NULL`,
		strings.TrimSpace(sessionID), strings.TrimSpace(turnKey), offset, memberID,
	)
	return err
}

// InsertLocalSyncedTurns 在单个纯 SQL 事务内幂等写入从原生机器人终端同步回来的本地消息，
// 消费已匹配的 Posse 注入/定稿摘要，并推进成员三元游标与 recv_seq；
// 绝不创建 disc_executions（防自触发死循环），且与飞书外发物理隔离。
func (s *Store) InsertLocalSyncedTurns(in InsertLocalSyncedTurnsInput) (InsertLocalSyncedTurnsResult, error) {
	var res InsertLocalSyncedTurnsResult
	if strings.TrimSpace(in.Discussion) == "" || strings.TrimSpace(in.MemberID) == "" {
		return res, fmt.Errorf("%w: discussion and member required", ErrConflict)
	}
	if in.Offset < 0 {
		in.Offset = 0
	}
	now := in.At
	if now.IsZero() {
		now = time.Now()
	}
	err := s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, in.Discussion); err != nil {
			return err
		}
		d, err := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, in.Discussion))
		if err != nil {
			return err
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, in.MemberID))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil {
			return ErrMemberGone
		}
		if m.Discussion != in.Discussion {
			return fmt.Errorf("%w: member does not belong to discussion", ErrNotFound)
		}

		for _, cd := range in.ConsumeDigests {
			dig := strings.TrimSpace(cd.Digest)
			role := strings.TrimSpace(cd.Role)
			if dig == "" || role == "" {
				continue
			}
			if _, err := tx.Exec(
				`DELETE FROM disc_native_sync_digests
				 WHERE id = (
				   SELECT id FROM disc_native_sync_digests
				   WHERE member_id=? AND role=? AND (digest=? OR alt_digest=?)
				   ORDER BY id ASC LIMIT 1
				 )`,
				m.ID, role, dig, dig,
			); err != nil {
				return err
			}
		}

		var rev int64
		bumped := false
		var maxSeq int64
		for _, turn := range in.Turns {
			cid := strings.TrimSpace(turn.ClientID)
			if cid == "" || !strings.HasPrefix(cid, NativeSyncClientPrefix) {
				return fmt.Errorf("%w: synced turn client_id must start with %s", ErrConflict, NativeSyncClientPrefix)
			}
			body := strings.TrimSpace(turn.Body)
			if body == "" {
				res.Skipped++
				continue
			}
			var existingID string
			qerr := tx.QueryRow(`SELECT id FROM disc_messages WHERE discussion=? AND client_id=?`, in.Discussion, cid).Scan(&existingID)
			if qerr == nil {
				res.Skipped++
				continue
			}
			if !errors.Is(qerr, sql.ErrNoRows) {
				return qerr
			}

			if !bumped {
				rev, err = bump(tx, in.Discussion)
				if err != nil {
					return err
				}
				bumped = true
			}
			at := turn.CreatedAt
			if at.IsZero() {
				at = now
			}
			var msg DiscMessage
			switch strings.ToLower(strings.TrimSpace(turn.Role)) {
			case NativeSyncRoleUser:
				msg = DiscMessage{
					ID:         NewID("dm_") + NewID(""),
					Discussion: in.Discussion,
					Kind:       DiscUser,
					Body:       body,
					Target:     m.ID,
					TargetName: m.Name,
					ClientID:   cid,
					Rev:        rev,
					CreatedAt:  at,
					AuthorID:   d.Host,
				}
			case NativeSyncRoleAssistant:
				msg = DiscMessage{
					ID:           NewID("dm_") + NewID(""),
					Discussion:   in.Discussion,
					Kind:         DiscReply,
					AuthorMember: m.ID,
					AuthorName:   m.Name,
					AuthorAgent:  m.Agent,
					Body:         body,
					Outcome:      TaskDone,
					ClientID:     cid,
					Rev:          rev,
					CreatedAt:    at,
				}
			default:
				return fmt.Errorf("%w: invalid synced turn role %q", ErrConflict, turn.Role)
			}
			if err := insertDiscMessage(tx, &msg); err != nil {
				return err
			}
			if msg.Seq > maxSeq {
				maxSeq = msg.Seq
			}
			res.Inserted = append(res.Inserted, msg)
		}

		_, err = tx.Exec(
			`UPDATE disc_members
			 SET native_sync_session_id=?,
			     native_sync_turn_key=?,
			     native_sync_offset=?,
			     recv_seq=CASE WHEN ? > recv_seq THEN ? ELSE recv_seq END
			 WHERE id=? AND removed_at IS NULL`,
			strings.TrimSpace(in.SessionID), strings.TrimSpace(in.TurnKey), in.Offset, maxSeq, maxSeq, m.ID,
		)
		return err
	})
	return res, err
}
