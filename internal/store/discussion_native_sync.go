package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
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

// NativeSyncUserDigestWindow 控制未消费 user 摘要在关联轮次结束后仍可参与去重匹配的短窗口，
// 防止残留的孤立 user 摘要跨小时误吞同文终端直输（如「继续」）；测试可临时覆盖。
var NativeSyncUserDigestWindow = 5 * time.Minute

// NativeSyncDigestRecord 是持久化在 disc_native_sync_digests 中的一条已注入/已定稿去重摘要。
type NativeSyncDigestRecord struct {
	ID        int64
	MemberID  string
	Role      string
	Digest    string
	AltDigest string
	ExecID    string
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

var (
	grokCleanUserQueryRe  = regexp.MustCompile(`(?s)<user_query>(.*?)</user_query>`)
	grokCleanImageFilesRe = regexp.MustCompile(`(?s)<image_files>.*?</image_files>`)
	grokCleanUserInfoRe   = regexp.MustCompile(`(?s)<user_info>.*?</user_info>`)
	grokCleanRulesRe      = regexp.MustCompile(`(?s)<rules>.*?</rules>`)
	grokCleanAgentsMDRe   = regexp.MustCompile(`(?s)<agents_md>.*?</agents_md>`)
	grokCleanTimestampRe  = regexp.MustCompile(`^\s*(?:\[\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}[^\]]*\]|\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)\s*`)
)

// CleanGrokSyncUserText 清洗 Grok chat_history.jsonl 用户文本：
// 有 <user_query> 时取内部正文；无包裹时仅精确剥离成对的 <image_files>/<user_info>/<rules>/<agents_md> 块标签与行首时间戳，
// 绝不因正文提及单个标签字面量而误清空整条用户消息。
func CleanGrokSyncUserText(raw string) string {
	if m := grokCleanUserQueryRe.FindStringSubmatch(raw); len(m) == 2 {
		inner := strings.TrimSpace(m[1])
		if strings.Contains(inner, "<image_files>") {
			inner = strings.TrimSpace(grokCleanTimestampRe.ReplaceAllString(grokCleanImageFilesRe.ReplaceAllString(inner, ""), ""))
		}
		return inner
	}
	cleaned := grokCleanImageFilesRe.ReplaceAllString(raw, "")
	cleaned = grokCleanUserInfoRe.ReplaceAllString(cleaned, "")
	cleaned = grokCleanRulesRe.ReplaceAllString(cleaned, "")
	cleaned = grokCleanAgentsMDRe.ReplaceAllString(cleaned, "")
	cleaned = grokCleanTimestampRe.ReplaceAllString(cleaned, "")
	return strings.TrimSpace(cleaned)
}

// StripUserAttachedImagePaths 按 history.extractUserAttachedImagePaths 同口径剥离消息开头独立成行的本地图片路径
// 及行内 posse-paste-* 临时图片路径，确保含贴图的 Posse 注入提示与回读文本计算出的摘要一致。
func StripUserAttachedImagePaths(text string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	outLines := make([]string, 0, len(lines))
	strippedAny := false
	atLeading := true
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if !atLeading {
				outLines = append(outLines, line)
			}
			continue
		}
		toks := splitSyncShellPathTokens(line)
		if atLeading && len(toks) > 0 {
			allImages := true
			for _, tok := range toks {
				if _, ok := isSyncLocalImagePath(tok.val); !ok {
					allImages = false
					break
				}
			}
			if allImages {
				strippedAny = true
				continue
			}
		}
		if strings.Contains(line, "posse-paste-") {
			var kept []string
			extracted := false
			for _, tok := range toks {
				if p, ok := isSyncLocalImagePath(tok.val); ok && strings.HasPrefix(filepath.Base(p), "posse-paste-") {
					extracted = true
					continue
				}
				kept = append(kept, tok.raw)
			}
			if extracted {
				strippedAny = true
				if len(kept) > 0 {
					outLines = append(outLines, strings.Join(kept, " "))
					atLeading = false
				}
				continue
			}
		}
		atLeading = false
		outLines = append(outLines, line)
	}
	if !strippedAny {
		return text
	}
	return strings.TrimSpace(strings.Join(outLines, "\n"))
}

type syncShellPathToken struct {
	raw string
	val string
}

func splitSyncShellPathTokens(line string) []syncShellPathToken {
	var out []syncShellPathToken
	for i := 0; i < len(line); {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r') {
			i++
		}
		if i >= len(line) {
			break
		}
		start := i
		var quote byte
		var b strings.Builder
		for i < len(line) {
			ch := line[i]
			if quote != 0 {
				if ch == '\\' && quote == '"' && i+1 < len(line) {
					i++
					b.WriteByte(line[i])
				} else if ch == quote {
					quote = 0
				} else {
					b.WriteByte(ch)
				}
				i++
				continue
			}
			if ch == ' ' || ch == '\t' || ch == '\r' {
				break
			}
			if ch == '\'' || ch == '"' {
				quote = ch
				i++
				continue
			}
			if ch == '\\' && i+1 < len(line) {
				i++
				b.WriteByte(line[i])
				i++
				continue
			}
			b.WriteByte(ch)
			i++
		}
		out = append(out, syncShellPathToken{raw: line[start:i], val: b.String()})
	}
	return out
}

func isSyncLocalImagePath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", false
	}
	if strings.HasPrefix(p, "file://") {
		if u, err := url.Parse(p); err == nil && u.Scheme == "file" && u.Path != "" {
			p = u.Path
		}
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "", false
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return p, true
	default:
		return "", false
	}
}

// NativeSyncCleanUserText 返回指定 Agent 回读 transcript 时的同口径清洗后用户正文。
func NativeSyncCleanUserText(agentName, raw string) string {
	cleaned := StripUserAttachedImagePaths(raw)
	if strings.EqualFold(strings.TrimSpace(agentName), "grok") {
		cleaned = CleanGrokSyncUserText(cleaned)
	}
	return cleaned
}

// NativeSyncUserDigestPair 为 Posse 注入给原生机器人的用户提示生成主/备双摘要，
// 覆盖冷启动完整提示 vs 内层用户文本、贴图路径剥离以及 Grok 时间戳/系统标签清洗。
func NativeSyncUserDigestPair(agentName, primary, alt string) (digest, altDigest string) {
	cleanPrimary := NativeSyncCleanUserText(agentName, primary)
	if strings.TrimSpace(alt) != "" {
		d1 := NativeSyncDigest(cleanPrimary)
		if d1 == "" {
			d1 = NativeSyncDigest(primary)
		}
		d2 := NativeSyncDigest(NativeSyncCleanUserText(agentName, alt))
		if d2 == "" {
			d2 = NativeSyncDigest(alt)
		}
		if d2 == d1 {
			d2 = ""
		}
		return d1, d2
	}
	d1 := NativeSyncDigest(primary)
	d2 := NativeSyncDigest(cleanPrimary)
	if d1 == "" {
		return d2, ""
	}
	if d2 == d1 {
		d2 = ""
	}
	return d1, d2
}

// RecordNativeSyncDigest 持久化一条原生机器人已注入请求或已定稿回复的规范化摘要，并在同事务内按 TTL 与每成员容量上限裁剪。
func (s *Store) RecordNativeSyncDigest(memberID, role, digest, altDigest, execID string, at time.Time) error {
	memberID = strings.TrimSpace(memberID)
	role = strings.TrimSpace(role)
	digest = strings.TrimSpace(digest)
	altDigest = strings.TrimSpace(altDigest)
	execID = strings.TrimSpace(execID)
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
		return recordNativeSyncDigestTx(tx, memberID, role, digest, altDigest, execID, at)
	})
}

func recordNativeSyncDigestTx(tx querier, memberID, role, digest, altDigest, execID string, at time.Time) error {
	memberID = strings.TrimSpace(memberID)
	role = strings.TrimSpace(role)
	digest = strings.TrimSpace(digest)
	altDigest = strings.TrimSpace(altDigest)
	execID = strings.TrimSpace(execID)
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
		`INSERT INTO disc_native_sync_digests(member_id, role, digest, alt_digest, exec_id, created_at) VALUES(?,?,?,?,?,?)`,
		memberID, role, digest, altDigest, execID, ms(at),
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

// DeleteNativeSyncDigestsByExec 按 exec_id 精确删除未送达/取消轮次的预写摘要，避免孤立摘要误吞后续同文直输。
func (s *Store) DeleteNativeSyncDigestsByExec(execID string) error {
	execID = strings.TrimSpace(execID)
	if execID == "" {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE exec_id=? AND exec_id != ''`, execID)
		return err
	})
}

// DeleteNativeSyncUserDigestsByExec 仅删除指定 exec_id 关联的 user 摘要（保留 assistant 摘要，供 Grok 无正文 UserPromptSubmit 结算清理）。
func (s *Store) DeleteNativeSyncUserDigestsByExec(execID string) error {
	execID = strings.TrimSpace(execID)
	if execID == "" {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE exec_id=? AND exec_id != '' AND role=?`, execID, NativeSyncRoleUser)
		return err
	})
}

// ListNativeSyncDigests 按插入顺序返回该成员当前有效未消费摘要：
// assistant 摘要保留 24h TTL；user 摘要仅在关联轮次仍活跃或轮次结束/写入后 NativeSyncUserDigestWindow 短窗口内有效，
// 防止残留孤立 user 摘要跨小时误吞同文终端直输。
func (s *Store) ListNativeSyncDigests(memberID string, now time.Time) ([]NativeSyncDigestRecord, error) {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	ttlCutoff := ms(now.Add(-nativeSyncDigestTTL))
	userWindow := NativeSyncUserDigestWindow
	if userWindow <= 0 {
		userWindow = 5 * time.Minute
	}
	userCutoff := ms(now.Add(-userWindow))
	rows, err := s.reader().Query(
		`SELECT d.id, d.member_id, d.role, d.digest, d.alt_digest, d.exec_id, d.created_at
		 FROM disc_native_sync_digests d
		 LEFT JOIN disc_executions e ON d.exec_id != '' AND e.id = d.exec_id
		 WHERE d.member_id=? AND d.created_at >= ?
		   AND (
		     d.role != ?
		     OR (e.id IS NOT NULL AND e.state IN `+inList(activeStates)+`)
		     OR COALESCE(e.ended_at, d.created_at) >= ?
		   )
		 ORDER BY d.id ASC`,
		memberID, ttlCutoff, NativeSyncRoleUser, userCutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NativeSyncDigestRecord
	for rows.Next() {
		var r NativeSyncDigestRecord
		var created int64
		if err := rows.Scan(&r.ID, &r.MemberID, &r.Role, &r.Digest, &r.AltDigest, &r.ExecID, &created); err != nil {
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

// ExistingDiscMessageClientIDs 批量检查一组 client_id 中哪些已存在于该讨论的 disc_messages 中；
// 显式携带 client_id != ” 条件确保 SQLite 命中部分覆盖索引 disc_messages_client。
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
			`SELECT client_id FROM disc_messages WHERE discussion=? AND client_id != '' AND client_id IN (?`+strings.Repeat(",?", len(batch)-1)+`)`,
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

// RecentLocalSyncedMessages 返回讨论内最近一批与指定成员相关的消息（按 seq 升序），供 Grok 从 hook 模式切入 chat_history.jsonl 时对齐已同步边界。
func (s *Store) RecentLocalSyncedMessages(discKey, memberID string, limit int) ([]DiscMessage, error) {
	if discKey == "" || memberID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 40
	}
	out, err := collect(
		s.reader(),
		scanDiscMessage,
		`SELECT `+dmsgCols+` FROM disc_messages
		 WHERE discussion=? AND (target=? OR author_member=?) AND kind IN (?,?)
		 ORDER BY seq DESC LIMIT ?`,
		discKey, memberID, memberID, DiscUser, DiscReply, limit,
	)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

// UpdateMemberNativeSyncCursor 在单写事务内校验讨论未归档后更新成员的原生终端反向同步三元游标，不推进讨论 rev。
func (s *Store) UpdateMemberNativeSyncCursor(memberID, sessionID, turnKey string, offset int64) error {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" {
		return nil
	}
	if offset < 0 {
		offset = 0
	}
	return s.withTx(func(tx *sql.Tx) error {
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, memberID))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil {
			return ErrMemberGone
		}
		if err := activeDiscussion(tx, m.Discussion); err != nil {
			return err
		}
		_, err = tx.Exec(
			`UPDATE disc_members
			 SET native_sync_session_id=?, native_sync_turn_key=?, native_sync_offset=?
			 WHERE id=? AND removed_at IS NULL`,
			strings.TrimSpace(sessionID), strings.TrimSpace(turnKey), offset, memberID,
		)
		return err
	})
}

// AnchorColdNativeSyncCursor 在冷启动新会话首次观测到 sessionID 且尚无该会话的同步游标时，
// 原子锚定空游标 (sessionID, "", 0)，避免冷启首轮定稿窗口内的终端直输被误吞为历史基线；
// 若已锚定到同一 sessionID 则保持现状不做覆盖。
func (s *Store) AnchorColdNativeSyncCursor(memberID, sessionID string) (bool, error) {
	memberID = strings.TrimSpace(memberID)
	sessionID = strings.TrimSpace(sessionID)
	if memberID == "" || sessionID == "" {
		return false, nil
	}
	anchored := false
	err := s.withTx(func(tx *sql.Tx) error {
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, memberID))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil || m.NativeSyncSessionID == sessionID {
			return nil
		}
		if err := activeDiscussion(tx, m.Discussion); err != nil {
			return err
		}
		res, err := tx.Exec(
			`UPDATE disc_members
			 SET native_sync_session_id=?, native_sync_turn_key='', native_sync_offset=0
			 WHERE id=? AND removed_at IS NULL AND native_sync_session_id != ?`,
			sessionID, memberID, sessionID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			anchored = true
		}
		return nil
	})
	return anchored, err
}

// consumeNativeSyncDigestTx 分别走 disc_native_sync_digests_lookup 与 disc_native_sync_digests_alt 双覆盖索引
// 取最早匹配行并删除，避免 OR 条件下部分索引失效与临时 B-tree 排序。
func consumeNativeSyncDigestTx(tx querier, memberID, role, digest string) error {
	var idPrimary, idAlt int64
	if err := tx.QueryRow(
		`SELECT COALESCE(MIN(id), 0) FROM disc_native_sync_digests WHERE member_id=? AND role=? AND digest=?`,
		memberID, role, digest,
	).Scan(&idPrimary); err != nil {
		return err
	}
	if err := tx.QueryRow(
		`SELECT COALESCE(MIN(id), 0) FROM disc_native_sync_digests WHERE member_id=? AND role=? AND alt_digest != '' AND alt_digest=?`,
		memberID, role, digest,
	).Scan(&idAlt); err != nil {
		return err
	}
	targetID := idPrimary
	if idAlt > 0 && (targetID == 0 || idAlt < targetID) {
		targetID = idAlt
	}
	if targetID == 0 {
		return nil
	}
	_, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE id=?`, targetID)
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
			if err := consumeNativeSyncDigestTx(tx, m.ID, role, dig); err != nil {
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
			qerr := tx.QueryRow(`SELECT id FROM disc_messages WHERE discussion=? AND client_id != '' AND client_id=?`, in.Discussion, cid).Scan(&existingID)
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
