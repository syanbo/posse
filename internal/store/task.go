package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Task 是派给一个 worker agent 的任务。派发方（coordinator）是另一个 agent 的终端，
// 为空表示由用户在界面或 posse 终端之外派发。
type Task struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Spec        string `json:"spec"`
	Coordinator string `json:"coordinator,omitempty"`
	WorkspaceID string `json:"workspaceId"`
	Worker      string `json:"worker"`
	Agent       string `json:"agent,omitempty"`
	BotID       string `json:"botId,omitempty"`      // 可选：派发时绑定的全局机器人 ID
	Permission  string `json:"permission,omitempty"` // 启动时的权限快照（readonly | ask | skip），供角色删除后重启/恢复防提权
	Sandbox     string `json:"sandbox,omitempty"`    // 启动时的沙箱边界快照（readonly | workspace | host），供重启/恢复防放宽
	Model       string `json:"model,omitempty"`      // 模型、思考深度与快速模式，为空是 agent 自己的默认设置
	Effort      string `json:"effort,omitempty"`
	Fast        *bool  `json:"fast,omitempty"`
	Group       string `json:"group,omitempty"` // 同一次派发给多个 agent 的任务共用
	// DiscussionID 是讨论成员专用 worker 的任务所属的讨论（roomKey），普通任务为空。
	// 不放进 Coordinator：那是派发方终端，讨论任务的派发方是用户
	DiscussionID string     `json:"discussionId,omitempty"`
	Status       string     `json:"status"` // running | done | failed | stopped | exited | lost
	Summary      string     `json:"summary,omitempty"`
	Report       string     `json:"report,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	EndedAt      *time.Time `json:"endedAt,omitempty"`
}

// Message 是任务双方之间的一条消息。question、done、exit 发给派发方，answer、note 发给 worker。
type Message struct {
	ID        string     `json:"id"`
	TaskID    string     `json:"taskId"`
	Kind      string     `json:"kind"`
	Body      string     `json:"body"`
	ReplyTo   string     `json:"replyTo,omitempty"`
	Outcome   string     `json:"outcome,omitempty"` // done 消息汇报时的结果（done、failed）：任务重新打开后它的状态会变
	CreatedAt time.Time  `json:"createdAt"`
	ReadAt    *time.Time `json:"readAt,omitempty"`
}

const (
	TaskRunning = "running"
	TaskDone    = "done"
	TaskFailed  = "failed"
	TaskStopped = "stopped"
	TaskExited  = "exited"
	TaskLost    = "lost"
)

// ToCoordinator 判断这类消息的收件方是不是派发方。
func ToCoordinator(kind string) bool {
	return kind == "question" || kind == "done" || kind == "exit"
}

const taskSchema = `
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL,
	spec TEXT NOT NULL,
	coordinator TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL,
	worker TEXT NOT NULL,
	agent TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	grp TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	report TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	ended_at INTEGER
);
CREATE INDEX IF NOT EXISTS tasks_coordinator ON tasks(coordinator);
CREATE INDEX IF NOT EXISTS tasks_worker ON tasks(worker);
CREATE INDEX IF NOT EXISTS tasks_created_at ON tasks(created_at);
CREATE TABLE IF NOT EXISTS messages (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	body TEXT NOT NULL,
	reply_to TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	read_at INTEGER,
	nudged_at INTEGER
);
CREATE INDEX IF NOT EXISTS messages_task ON messages(task_id);
CREATE INDEX IF NOT EXISTS messages_reply ON messages(reply_to);
CREATE TABLE IF NOT EXISTS task_origins (
	task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
	discussion_key TEXT NOT NULL,
	member_id TEXT NOT NULL,
	origin_exec TEXT NOT NULL DEFAULT '',
	reply_to TEXT NOT NULL DEFAULT '',
	thread_id TEXT NOT NULL DEFAULT '',
	quote_msg_id TEXT NOT NULL DEFAULT '',
	retry_of TEXT NOT NULL DEFAULT '',
	trust TEXT NOT NULL DEFAULT '',
	caller_open_id TEXT NOT NULL DEFAULT '',
	stopped_by TEXT NOT NULL DEFAULT '',
	stopped_by_name TEXT NOT NULL DEFAULT '',
	retried_by TEXT NOT NULL DEFAULT '',
	retried_by_name TEXT NOT NULL DEFAULT '',
	coord_notified_at INTEGER,
	coord_notified_exec TEXT NOT NULL DEFAULT '',
	local_only INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS task_origins_disc ON task_origins(discussion_key);
`

// TaskOrigin 记录由讨论主会话通过 --dispatch 派出的托管只读子任务归属。
// 归属绑定在 discussion_key + member_id 上而非易逝终端 ID，防止主会话重启/停止后子任务变孤儿。
type TaskOrigin struct {
	TaskID            string     `json:"taskId"`
	DiscussionKey     string     `json:"discussionKey"`
	MemberID          string     `json:"memberId"`
	OriginExec        string     `json:"originExec,omitempty"`
	ReplyTo           string     `json:"replyTo,omitempty"`
	ThreadID          string     `json:"threadId,omitempty"`
	QuoteMsgID        string     `json:"quoteMsgId,omitempty"`
	RetryOf           string     `json:"retryOf,omitempty"`
	Trust             string     `json:"trust,omitempty"`
	CallerOpenID      string     `json:"callerOpenId,omitempty"`
	StoppedBy         string     `json:"stoppedBy,omitempty"`
	StoppedByName     string     `json:"stoppedByName,omitempty"`
	RetriedBy         string     `json:"retriedBy,omitempty"`
	RetriedByName     string     `json:"retriedByName,omitempty"`
	CoordNotifiedAt   *time.Time `json:"coordNotifiedAt,omitempty"`
	CoordNotifiedExec string     `json:"coordNotifiedExec,omitempty"`
	// LocalOnly 标记由原生机器人未传 --dispatch 自动登记的纯本地托管子任务，严禁触发任何飞书外发或占用 --dispatch 并发配额。
	LocalOnly bool      `json:"localOnly,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// OriginTaskUpdate 描述托管子任务尚未同步给协调者的状态变更（被用户停止，或被重试生成新任务）。
type OriginTaskUpdate struct {
	TaskID        string
	Title         string
	Status        string
	Summary       string
	RetryOf       string
	StoppedBy     string
	StoppedByName string
	RetriedBy     string
	RetriedByName string
	CreatedAt     time.Time
	EndedAt       *time.Time
}

const taskOriginCols = `o.task_id,o.discussion_key,o.member_id,o.origin_exec,o.reply_to,o.thread_id,o.quote_msg_id,o.retry_of,o.trust,o.caller_open_id,o.stopped_by,o.stopped_by_name,o.retried_by,o.retried_by_name,o.coord_notified_at,o.coord_notified_exec,o.local_only,o.created_at`

func scanTaskOrigin(row interface{ Scan(...any) error }) (TaskOrigin, error) {
	var o TaskOrigin
	var created int64
	var notified sql.NullInt64
	var localOnly int
	err := row.Scan(
		&o.TaskID, &o.DiscussionKey, &o.MemberID, &o.OriginExec, &o.ReplyTo, &o.ThreadID, &o.QuoteMsgID,
		&o.RetryOf, &o.Trust, &o.CallerOpenID, &o.StoppedBy, &o.StoppedByName, &o.RetriedBy, &o.RetriedByName, &notified, &o.CoordNotifiedExec, &localOnly, &created,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	o.LocalOnly = localOnly != 0
	o.CreatedAt = fromMS(created)
	if notified.Valid {
		t := fromMS(notified.Int64)
		o.CoordNotifiedAt = &t
	}
	return o, err
}

func saveTaskOrigin(db execer, o TaskOrigin) error {
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now()
	}
	var notified any
	if o.CoordNotifiedAt != nil {
		notified = ms(*o.CoordNotifiedAt)
	}
	_, err := db.Exec(
		`INSERT INTO task_origins(task_id,discussion_key,member_id,origin_exec,reply_to,thread_id,quote_msg_id,retry_of,trust,caller_open_id,stopped_by,stopped_by_name,retried_by,retried_by_name,coord_notified_at,coord_notified_exec,local_only,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(task_id) DO UPDATE SET discussion_key=excluded.discussion_key, member_id=excluded.member_id, origin_exec=excluded.origin_exec, reply_to=excluded.reply_to, thread_id=excluded.thread_id, quote_msg_id=excluded.quote_msg_id, retry_of=excluded.retry_of, trust=excluded.trust, caller_open_id=excluded.caller_open_id, stopped_by=excluded.stopped_by, stopped_by_name=excluded.stopped_by_name, retried_by=excluded.retried_by, retried_by_name=excluded.retried_by_name, coord_notified_at=excluded.coord_notified_at, coord_notified_exec=excluded.coord_notified_exec, local_only=excluded.local_only`,
		o.TaskID, o.DiscussionKey, o.MemberID, o.OriginExec, o.ReplyTo, o.ThreadID, o.QuoteMsgID, o.RetryOf, o.Trust, o.CallerOpenID, o.StoppedBy, o.StoppedByName, o.RetriedBy, o.RetriedByName, notified, o.CoordNotifiedExec, boolInt(o.LocalOnly), ms(o.CreatedAt),
	)
	if err != nil && o.RetryOf != "" && strings.Contains(err.Error(), "task_origins.retry_of") {
		return ErrRetried
	}
	return err
}

func (s *Store) SaveTaskOrigin(o TaskOrigin) error { return saveTaskOrigin(s.db, o) }

// DeleteTaskOrigin 删除指定任务的托管归属记录（用于 taskStartGroup 启动半途回滚，避免遗留虚假停止注记）。
func (s *Store) DeleteTaskOrigin(taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM task_origins WHERE task_id=?`, taskID)
		return err
	})
}

// UpdateTaskCoordinator 更新运行中任务的协调者终端 ID（用于原生机器人 worker 轮换后恢复 LocalOnly 子任务提问投递）。
func (s *Store) UpdateTaskCoordinator(taskID, coordinator string) error {
	taskID = strings.TrimSpace(taskID)
	coordinator = strings.TrimSpace(coordinator)
	if taskID == "" || coordinator == "" {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET coordinator=? WHERE id=? AND status='running'`, coordinator, taskID)
		return err
	})
}

// StopOriginTask 在单个 SQLite 事务内原子结算运行中的托管子任务为 stopped，
// 并同步写入停止操作人与协调者通知标记，消除 FinishTask 与 MarkTaskOriginStopped 分两步写库的竞态窗口。
func (s *Store) StopOriginTask(taskID, summary, actorID, actorName string, markNotified bool, at time.Time) (bool, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return false, nil
	}
	changed := false
	err := s.withTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`UPDATE tasks SET status=?, summary=?, report='', ended_at=? WHERE id=? AND status='running'`,
			TaskStopped, summary, ms(at), taskID,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return nil
		}
		changed = true
		var notified any
		if markNotified {
			notified = ms(at)
		}
		_, err = tx.Exec(
			`UPDATE task_origins SET stopped_by=?, stopped_by_name=?, coord_notified_at=?, coord_notified_exec='' WHERE task_id=?`,
			strings.TrimSpace(actorID), strings.TrimSpace(actorName), notified, taskID,
		)
		return err
	})
	return changed, err
}

// MarkTaskOriginStopped 记录托管子任务的停止操作人并清除协调者同步标记，确保协调者下一轮能感知停止状态。
func (s *Store) MarkTaskOriginStopped(taskID, actorID, actorName string) error {
	if strings.TrimSpace(taskID) == "" {
		return nil
	}
	_, err := s.db.Exec(
		`UPDATE task_origins SET stopped_by=?, stopped_by_name=?, coord_notified_at=NULL, coord_notified_exec='' WHERE task_id=?`,
		strings.TrimSpace(actorID), strings.TrimSpace(actorName), strings.TrimSpace(taskID),
	)
	return err
}

// MarkTaskOriginCoordNotified 标记托管子任务的生命周期变更已同步给协调者，避免重复注入上下文。
func (s *Store) MarkTaskOriginCoordNotified(taskID string, at time.Time) error {
	if strings.TrimSpace(taskID) == "" {
		return nil
	}
	_, err := s.db.Exec(
		`UPDATE task_origins SET coord_notified_at=? WHERE task_id=? AND coord_notified_at IS NULL`,
		ms(at), strings.TrimSpace(taskID),
	)
	return err
}

// AddTaskWithOrigin 在单个 SQLite 事务内原子写入任务与托管归属记录，
// 消除子进程瞬时退出触发 workerGone 时尚未写入 task_origins 的跨事务窗口。
func (s *Store) AddTaskWithOrigin(t Task, origin *TaskOrigin) error {
	if origin == nil {
		return addTask(s.db, t)
	}
	return s.withTx(func(tx *sql.Tx) error {
		if err := addTask(tx, t); err != nil {
			return err
		}
		o := *origin
		o.TaskID = t.ID
		return saveTaskOrigin(tx, o)
	})
}

func (s *Store) TaskOrigin(taskID string) (TaskOrigin, error) {
	return scanTaskOrigin(s.reader().QueryRow(
		`SELECT `+taskOriginCols+` FROM task_origins o WHERE o.task_id=?`,
		taskID,
	))
}

// HasRetriedOrigin 判断指定托管子任务是否已有持久化重试派生任务，重启/热交接后依然生效。
func (s *Store) HasRetriedOrigin(taskID string) bool {
	if taskID == "" {
		return false
	}
	var one int
	return s.reader().QueryRow(`SELECT 1 FROM task_origins WHERE retry_of=? LIMIT 1`, taskID).Scan(&one) == nil
}

func (s *Store) RunningTaskOriginsForDiscussion(discKey string) ([]TaskOrigin, error) {
	rows, err := s.reader().Query(
		`SELECT `+taskOriginCols+`
		 FROM task_origins o
		 JOIN tasks t ON t.id = o.task_id
		 WHERE o.discussion_key=? AND t.status=?
		 ORDER BY o.created_at ASC, o.rowid ASC`,
		discKey, TaskRunning,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskOrigin
	for rows.Next() {
		o, err := scanTaskOrigin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// TaskOriginsForExec 返回指定讨论执行轮次派出的全部托管子任务（含已结束与重试产生的任务），按创建时间与行序升序。
func (s *Store) TaskOriginsForExec(discKey, originExec string) ([]TaskOrigin, error) {
	if discKey == "" || originExec == "" {
		return nil, nil
	}
	rows, err := s.reader().Query(
		`SELECT `+taskOriginCols+`
		 FROM task_origins o
		 JOIN tasks t ON t.id = o.task_id
		 WHERE o.discussion_key=? AND o.origin_exec=?
		 ORDER BY o.created_at ASC, o.rowid ASC`,
		discKey, originExec,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskOrigin
	for rows.Next() {
		o, err := scanTaskOrigin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) AllRunningTaskOrigins() ([]TaskOrigin, error) {
	rows, err := s.reader().Query(
		`SELECT `+taskOriginCols+`
		 FROM task_origins o
		 JOIN tasks t ON t.id = o.task_id
		 WHERE t.status=?
		 ORDER BY o.created_at ASC, o.rowid ASC`,
		TaskRunning,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskOrigin
	for rows.Next() {
		o, err := scanTaskOrigin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// OriginTaskIDsForDiscussionRecentContext 返回讨论下所有运行中或近期（ended_at >= endedSince）终态（done/failed/stopped）的托管子任务 ID，
// 按 member_id 分组，供多级 BFS 任务树在主机器人 worker 休眠回收后仍完整展示托管子任务。
func (s *Store) OriginTaskIDsForDiscussionRecentContext(ctx context.Context, discKey string, endedSince time.Time) (map[string][]string, error) {
	if discKey == "" {
		return nil, nil
	}
	rows, err := s.reader().QueryContext(ctx,
		`SELECT o.member_id, o.task_id
		 FROM task_origins o
		 JOIN tasks t ON t.id = o.task_id
		 WHERE o.discussion_key = ?
		   AND (t.status = 'running' OR (t.status IN ('done','failed','stopped') AND t.ended_at >= ?))
		 ORDER BY CASE WHEN t.status = 'running' THEN 0 ELSE 1 END, t.created_at DESC, t.rowid DESC`,
		discKey, ms(endedSince),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var memberID, taskID string
		if err := rows.Scan(&memberID, &taskID); err != nil {
			return nil, err
		}
		if taskID != "" {
			out[memberID] = append(out[memberID], taskID)
		}
	}
	return out, rows.Err()
}

// TasksByCoordinatorsRecentContext 批量查询指定派发方终端集合下运行中或近期终态（done/failed/stopped）的任务，
// 命中 tasks_coordinator 索引，供多级派发树 BFS 按层批量展开。
func (s *Store) TasksByCoordinatorsRecentContext(ctx context.Context, coordinators []string, endedSince time.Time) ([]Task, error) {
	if len(coordinators) == 0 {
		return nil, nil
	}
	var out []Task
	cutoff := ms(endedSince)
	for start := 0; start < len(coordinators); start += 500 {
		batch := coordinators[start:min(start+500, len(coordinators))]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, cutoff)
		rows, err := s.reader().QueryContext(ctx,
			`SELECT `+taskCols+` FROM tasks
			 WHERE coordinator IN (?`+strings.Repeat(",?", len(batch)-1)+`)
			   AND (status = 'running' OR (status IN ('done','failed','stopped') AND ended_at >= ?))
			 ORDER BY CASE WHEN status = 'running' THEN 0 ELSE 1 END, created_at DESC, rowid DESC`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			t, serr := scanTask(rows)
			if serr != nil {
				rows.Close()
				return nil, serr
			}
			out = append(out, t)
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return nil, rerr
		}
		rows.Close()
	}
	return out, nil
}

// TasksByIDsRecentContext 批量查询指定任务 ID 集合中仍运行或近期终态（done/failed/stopped）的任务。
func (s *Store) TasksByIDsRecentContext(ctx context.Context, ids []string, endedSince time.Time) ([]Task, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []Task
	cutoff := ms(endedSince)
	for start := 0; start < len(ids); start += 500 {
		batch := ids[start:min(start+500, len(ids))]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, cutoff)
		rows, err := s.reader().QueryContext(ctx,
			`SELECT `+taskCols+` FROM tasks
			 WHERE id IN (?`+strings.Repeat(",?", len(batch)-1)+`)
			   AND (status = 'running' OR (status IN ('done','failed','stopped') AND ended_at >= ?))
			 ORDER BY CASE WHEN status = 'running' THEN 0 ELSE 1 END, created_at DESC, rowid DESC`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			t, serr := scanTask(rows)
			if serr != nil {
				rows.Close()
				return nil, serr
			}
			out = append(out, t)
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return nil, rerr
		}
		rows.Close()
	}
	return out, nil
}

// TaskSessionExactByTaskID 仅按精确 task_id 绑定读取该任务自身的原生会话锚点（disc_exec_trace -> disc_members(task_id)），
// 避免热终端切会话或复用后新旧任务发生会话串号。
func (s *Store) TaskSessionExactByTaskID(taskID string) (agentName, sessionID, transcriptPath string) {
	if taskID == "" {
		return "", "", ""
	}
	rdb := s.reader()
	var ag, sid, tpath string
	if rdb.QueryRow(
		`SELECT t.agent, t.session_id, t.transcript_path
		 FROM disc_exec_trace t
		 JOIN disc_executions x ON x.id = t.exec_id
		 WHERE x.task_id=? AND (t.session_id!='' OR t.transcript_path!='')
		 ORDER BY t.updated_at DESC LIMIT 1`,
		taskID,
	).Scan(&ag, &sid, &tpath) == nil {
		agentName = strings.TrimSpace(ag)
		sessionID = strings.TrimSpace(sid)
		transcriptPath = strings.TrimSpace(tpath)
	}
	if sessionID == "" || transcriptPath == "" {
		var mag, msid, mpath string
		if rdb.QueryRow(`SELECT native_agent, native_session_id, native_transcript_path FROM disc_members WHERE task_id=? AND task_id!='' LIMIT 1`, taskID).Scan(&mag, &msid, &mpath) == nil {
			msid = strings.TrimSpace(msid)
			if agentName == "" {
				agentName = strings.TrimSpace(mag)
			}
			if sessionID == "" {
				sessionID = msid
			}
			if transcriptPath == "" && (sessionID == "" || msid == "" || msid == sessionID) {
				transcriptPath = strings.TrimSpace(mpath)
			}
		}
	}
	return agentName, sessionID, transcriptPath
}

// TaskSessionFallbackByWorker 按 worker 终端 ID 从 terminals 与 traces 回退读取原生会话锚点，不做跨轮 disc_members 猜测。
func (s *Store) TaskSessionFallbackByWorker(workerID string) (agentName, sessionID string) {
	if workerID == "" {
		return "", ""
	}
	rdb := s.reader()
	var ag, sid string
	if rdb.QueryRow(`SELECT agent, session_id FROM terminals WHERE id=?`, workerID).Scan(&ag, &sid) == nil {
		agentName = strings.TrimSpace(ag)
		sessionID = strings.TrimSpace(sid)
	}
	if sessionID == "" {
		var tag, tsid string
		if rdb.QueryRow(`SELECT agent, session_id FROM traces WHERE terminal_id=? AND session_id!='' ORDER BY at DESC LIMIT 1`, workerID).Scan(&tag, &tsid) == nil {
			if agentName == "" {
				agentName = strings.TrimSpace(tag)
			}
			sessionID = strings.TrimSpace(tsid)
		}
	}
	return agentName, sessionID
}

// OriginResultTaskID 从托管子任务回传消息的 client_id（"origin-result-<taskID>-<status>" 或 "origin-local-<taskID>-<status>"）提取子任务 ID。
func OriginResultTaskID(clientID string) string {
	trimmed := strings.TrimSpace(clientID)
	for _, prefix := range []string{"origin-result-", "origin-local-"} {
		rest, ok := strings.CutPrefix(trimmed, prefix)
		if !ok || rest == "" {
			continue
		}
		idx := strings.LastIndex(rest, "-")
		if idx > 0 {
			return rest[:idx]
		}
	}
	return ""
}

func originResultTaskID(clientID string) string {
	return OriginResultTaskID(clientID)
}

// pendingOriginTaskUpdates 在 ClaimExecution 事务内读取该成员尚未获知的托管子任务停止或重试事件。
// skipTaskID 为当前正要交付的 origin-result 自身任务 ID（自身结果已在正文呈现，不重复注记，但一并标为已消费）。
func pendingOriginTaskUpdates(tx querier, discKey, memberID, skipTaskID string) (visible []OriginTaskUpdate, consumeIDs []string, err error) {
	if discKey == "" {
		return nil, nil, nil
	}
	rows, err := tx.Query(
		`SELECT o.task_id, t.title, t.status, t.summary, o.retry_of, o.stopped_by, o.stopped_by_name, o.retried_by, o.retried_by_name, o.created_at, t.ended_at
		 FROM task_origins o
		 JOIN tasks t ON t.id = o.task_id
		 WHERE o.discussion_key=? AND (o.member_id=? OR o.member_id='') AND o.coord_notified_at IS NULL
		   AND (t.status=? OR o.retry_of != '')
		 ORDER BY COALESCE(t.ended_at, o.created_at) ASC, o.rowid ASC`,
		discKey, memberID, TaskStopped,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u OriginTaskUpdate
		var created int64
		var ended sql.NullInt64
		if err := rows.Scan(
			&u.TaskID, &u.Title, &u.Status, &u.Summary, &u.RetryOf,
			&u.StoppedBy, &u.StoppedByName, &u.RetriedBy, &u.RetriedByName, &created, &ended,
		); err != nil {
			return nil, nil, err
		}
		u.CreatedAt = fromMS(created)
		if ended.Valid {
			t := fromMS(ended.Int64)
			u.EndedAt = &t
		}
		consumeIDs = append(consumeIDs, u.TaskID)
		if skipTaskID != "" && u.TaskID == skipTaskID {
			continue
		}
		visible = append(visible, u)
	}
	return visible, consumeIDs, rows.Err()
}

func markOriginTaskUpdatesNotified(tx execer, taskIDs []string, execID string, at time.Time) error {
	if len(taskIDs) == 0 {
		return nil
	}
	ts := ms(at)
	for _, id := range taskIDs {
		if _, err := tx.Exec(
			`UPDATE task_origins SET coord_notified_at=?, coord_notified_exec=? WHERE task_id=? AND coord_notified_at IS NULL`,
			ts, execID, id,
		); err != nil {
			return err
		}
	}
	return nil
}

// rollbackOriginTaskUpdates 在已领取的执行轮次未实际送达协调者就失败/回退入队/未接单中止时，
// 回滚该轮次消费的托管子任务状态同步标记，确保后续轮次不丢失通知。
func rollbackOriginTaskUpdates(tx execer, execID string) error {
	if strings.TrimSpace(execID) == "" {
		return nil
	}
	_, err := tx.Exec(
		`UPDATE task_origins SET coord_notified_at=NULL, coord_notified_exec='' WHERE coord_notified_exec=?`,
		execID,
	)
	return err
}

const taskCols = `id,title,spec,coordinator,workspace_id,worker,agent,bot_id,permission,sandbox,model,effort,fast,grp,status,summary,report,created_at,ended_at,discussion_id`

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var created int64
	var fast, ended sql.NullInt64
	err := row.Scan(&t.ID, &t.Title, &t.Spec, &t.Coordinator, &t.WorkspaceID, &t.Worker, &t.Agent, &t.BotID, &t.Permission, &t.Sandbox, &t.Model, &t.Effort, &fast, &t.Group,
		&t.Status, &t.Summary, &t.Report, &created, &ended, &t.DiscussionID)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	t.CreatedAt = fromMS(created)
	if fast.Valid {
		v := fast.Int64 != 0
		t.Fast = &v
	}
	if ended.Valid {
		at := fromMS(ended.Int64)
		t.EndedAt = &at
	}
	return t, err
}

func (s *Store) AddTask(t Task) error { return addTask(s.db, t) }

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func addTask(db execer, t Task) error {
	var fast any
	if t.Fast != nil {
		if *t.Fast {
			fast = 1
		} else {
			fast = 0
		}
	}
	_, err := db.Exec(`INSERT INTO tasks(`+taskCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULL,?)`,
		t.ID, t.Title, t.Spec, t.Coordinator, t.WorkspaceID, t.Worker, t.Agent, t.BotID, t.Permission, t.Sandbox, t.Model, t.Effort, fast, t.Group, t.Status, t.Summary, t.Report, ms(t.CreatedAt), t.DiscussionID)
	return err
}

func (s *Store) Task(id string) (Task, error) {
	return s.TaskContext(context.Background(), id)
}

func (s *Store) TaskContext(ctx context.Context, id string) (Task, error) {
	return scanTask(s.reader().QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE id=?`, id))
}

// TaskByWorker 返回指定 worker 终端最近一条任务（运行中优先，否则按创建时间倒序）。
func (s *Store) TaskByWorker(workerID string) (Task, error) {
	if workerID == "" {
		return Task{}, ErrNotFound
	}
	return scanTask(s.reader().QueryRow(
		`SELECT `+taskCols+` FROM tasks WHERE worker=? ORDER BY CASE WHEN status='running' THEN 0 ELSE 1 END, created_at DESC, rowid DESC LIMIT 1`,
		workerID,
	))
}

// HasActiveCoordinatorTasks 报告指定终端作为派发方是否仍有运行中的子任务（防空闲回收踢掉正在等子任务的 worker）。
func (s *Store) HasActiveCoordinatorTasks(coordinator string) (bool, error) {
	if coordinator == "" {
		return false, nil
	}
	var n int
	if err := s.reader().QueryRow(`SELECT COUNT(*) FROM tasks WHERE coordinator=? AND status='running'`, coordinator).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// TaskFilter 为空的字段不参与过滤。
type TaskFilter struct {
	Coordinator *string
	Worker      string
	Group       string
	Running     bool
}

// TaskSummary 是桌面每秒轮询所需的精简任务字段，跳过 spec/summary/report 等大文本列。
type TaskSummary struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Coordinator  string `json:"coordinator,omitempty"`
	Worker       string `json:"worker"`
	Group        string `json:"group,omitempty"`
	Status       string `json:"status"`
	DiscussionID string `json:"discussionId,omitempty"`
}

func taskFilterWhere(f TaskFilter) (string, []any) {
	var where []string
	var args []any
	if f.Coordinator != nil {
		where = append(where, "coordinator=?")
		args = append(args, *f.Coordinator)
	}
	if f.Worker != "" {
		where = append(where, "worker=?")
		args = append(args, f.Worker)
	}
	if f.Group != "" {
		where = append(where, "grp=?")
		args = append(args, f.Group)
	}
	if f.Running {
		where = append(where, "status='running'")
	}
	if len(where) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

func (s *Store) Tasks(f TaskFilter) ([]Task, error) {
	return s.TasksContext(context.Background(), f)
}

func (s *Store) TasksContext(ctx context.Context, f TaskFilter) ([]Task, error) {
	whereSQL, args := taskFilterWhere(f)
	rows, err := s.reader().QueryContext(ctx, `SELECT `+taskCols+` FROM tasks`+whereSQL+` ORDER BY created_at, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TaskSummariesContext 返回按创建时间排序的精简任务列表，供桌面轮询避免读取与序列化 spec/summary 等大列。
func (s *Store) TaskSummariesContext(ctx context.Context, f TaskFilter) ([]TaskSummary, error) {
	whereSQL, args := taskFilterWhere(f)
	rows, err := s.reader().QueryContext(ctx, `SELECT id,title,coordinator,worker,grp,status,discussion_id FROM tasks`+whereSQL+` ORDER BY created_at, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskSummary
	for rows.Next() {
		var t TaskSummary
		if err := rows.Scan(&t.ID, &t.Title, &t.Coordinator, &t.Worker, &t.Group, &t.Status, &t.DiscussionID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// WorkerTitles 返回指定终端各自最新一条任务的非空标题（按创建时间排序，后创建的覆盖先创建的）。
// WorkerTitles 返回给定终端列表中每个 worker 对应的最新非空任务标题。
func (s *Store) WorkerTitles(workers []string) (map[string]string, error) {
	titles, _, err := s.WorkerMeta(workers)
	return titles, err
}

// WorkerMeta 一次查出给定 worker 终端的最新非空任务标题与派发方终端 ID（与桌面 indexTasks 口径一致：
// 同终端后续无派发方的新任务会覆盖清掉旧派发方）。
func (s *Store) WorkerMeta(workers []string) (titles map[string]string, coords map[string]string, err error) {
	titles, coords, _, err = s.WorkerTaskMeta(workers)
	return titles, coords, err
}

// WorkerTaskMeta 一次查出给定 worker 终端的最新非空任务标题、派发方终端 ID 与关联任务 ID
// （关联任务 ID 口径与桌面 taskByWorker 一致：有进行中的取进行中任务，否则取最后一条任务）。
func (s *Store) WorkerTaskMeta(workers []string) (titles map[string]string, coords map[string]string, taskIDs map[string]string, err error) {
	if len(workers) == 0 {
		return nil, nil, nil, nil
	}
	titles = make(map[string]string, len(workers))
	coords = make(map[string]string, len(workers))
	taskIDs = make(map[string]string, len(workers))
	runningTask := make(map[string]string, len(workers))
	for start := 0; start < len(workers); start += 500 {
		batch := workers[start:min(start+500, len(workers))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, qerr := s.reader().Query(
			`SELECT worker, id, status, title, coordinator FROM tasks WHERE worker IN (?`+strings.Repeat(",?", len(batch)-1)+`) ORDER BY created_at, rowid`,
			args...,
		)
		if qerr != nil {
			return nil, nil, nil, qerr
		}
		for rows.Next() {
			var worker, id, status, title, coord string
			if serr := rows.Scan(&worker, &id, &status, &title, &coord); serr != nil {
				rows.Close()
				return nil, nil, nil, serr
			}
			if id != "" {
				taskIDs[worker] = id
				if status == string(TaskRunning) && runningTask[worker] == "" {
					runningTask[worker] = id
				}
			}
			if title != "" {
				titles[worker] = title
			}
			if coord != "" {
				coords[worker] = coord
			} else {
				delete(coords, worker)
			}
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return nil, nil, nil, rerr
		}
		rows.Close()
	}
	for worker, id := range runningTask {
		taskIDs[worker] = id
	}
	return titles, coords, taskIDs, nil
}

// FinishTask 只结束仍在运行的任务，返回是否真的改了状态；重复汇报因此不会覆盖第一次的结果。
func (s *Store) FinishTask(id, status, summary, report string, at time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE tasks SET status=?, summary=?, report=?, ended_at=? WHERE id=? AND status='running'`,
		status, summary, report, ms(at), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReopenTask 让已汇报的任务回到运行中，接着在原来的 worker 上做追加的活；返回是否真的改了状态。
func (s *Store) ReopenTask(id string) (bool, error) {
	res, err := s.db.Exec(`UPDATE tasks SET status='running', ended_at=NULL WHERE id=? AND status IN ('done','failed')`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkRunningTasksLost 在常驻进程启动时调用：worker 终端已随上一个进程结束，交接过来的 worker 除外。
func (s *Store) MarkRunningTasksLost(at time.Time, keepWorkers []string) error {
	q, args := notIn("worker", keepWorkers)
	_, err := s.db.Exec(`UPDATE tasks SET status='lost', ended_at=? WHERE status='running'`+q, append([]any{ms(at)}, args...)...)
	return err
}

// DeleteEndedTasks 清掉已结束的任务及其消息。讨论成员当前绑定的任务两轮之间是 done/failed，
// 还要接着复用，跳过；讨论历史另存在讨论表里，不随任务删掉。
func (s *Store) DeleteEndedTasks() (int64, error) {
	res, err := s.db.Exec(`DELETE FROM tasks
		WHERE status!='running'
		  AND id NOT IN (SELECT task_id FROM disc_members WHERE task_id!='')
		  AND id NOT IN (SELECT task_id FROM schedule_runs WHERE task_id!='')
		  AND worker NOT IN (SELECT id FROM terminals WHERE state IN ('running','lost','parked'))`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- messages

const messageCols = `id,task_id,kind,body,reply_to,outcome,created_at,read_at`

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var created int64
	var read sql.NullInt64
	err := row.Scan(&m.ID, &m.TaskID, &m.Kind, &m.Body, &m.ReplyTo, &m.Outcome, &created, &read)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	m.CreatedAt = fromMS(created)
	if read.Valid {
		at := fromMS(read.Int64)
		m.ReadAt = &at
	}
	return m, err
}

func (s *Store) queryMessages(q string, args ...any) ([]Message, error) {
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) AddMessage(m Message) error { return addMessage(s.db, m) }

func addMessage(db execer, m Message) error {
	_, err := db.Exec(`INSERT INTO messages(id,task_id,kind,body,reply_to,outcome,created_at) VALUES(?,?,?,?,?,?,?)`,
		m.ID, m.TaskID, m.Kind, m.Body, m.ReplyTo, m.Outcome, ms(m.CreatedAt))
	return err
}

func (s *Store) Message(id string) (Message, error) {
	return scanMessage(s.reader().QueryRow(`SELECT `+messageCols+` FROM messages WHERE id=?`, id))
}

func (s *Store) Messages(taskID string) ([]Message, error) {
	return s.queryMessages(`SELECT `+messageCols+` FROM messages WHERE task_id=? ORDER BY created_at, rowid`, taskID)
}

// Answer 返回对某个问题的回复。
func (s *Store) Answer(questionID string) (Message, error) {
	return scanMessage(s.reader().QueryRow(`SELECT `+messageCols+` FROM messages WHERE reply_to=? AND kind='answer' ORDER BY created_at LIMIT 1`, questionID))
}

// Inbox 选出一个收件方的消息：派发方按 coordinator 匹配，worker 按任务 ID 匹配。
type Inbox struct {
	Coordinator *string
	TaskID      string // worker 的收件箱
	Group       string // 按派发组过滤（仅派发方收件箱）
	Unread      bool
	Unnudged    bool
}

func (s *Store) Inbox(in Inbox) ([]Message, error) {
	q := `SELECT m.id,m.task_id,m.kind,m.body,m.reply_to,m.outcome,m.created_at,m.read_at FROM messages m JOIN tasks t ON t.id=m.task_id WHERE `
	var args []any
	if in.Coordinator != nil {
		q += `t.coordinator=? AND m.kind IN ('question','done','exit')`
		args = append(args, *in.Coordinator)
		if in.Group != "" {
			q += ` AND t.grp=?`
			args = append(args, in.Group)
		}
	} else {
		q += `t.id=? AND m.kind IN ('answer','note','native_prompt')`
		args = append(args, in.TaskID)
	}
	if in.Unread {
		q += ` AND m.read_at IS NULL`
	}
	if in.Unnudged {
		q += ` AND m.nudged_at IS NULL`
	}
	return s.queryMessages(q+` ORDER BY m.created_at, m.rowid`, args...)
}

func (s *Store) markMessages(col string, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{ms(at)}
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.Exec(`UPDATE messages SET `+col+`=? WHERE `+col+` IS NULL AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	return err
}

func (s *Store) MarkRead(ids []string, at time.Time) error { return s.markMessages("read_at", ids, at) }
func (s *Store) MarkNudged(ids []string, at time.Time) error {
	return s.markMessages("nudged_at", ids, at)
}

// UnmarkNudged 把交给 agent 却没被处理的提醒退回去，之后再提醒一次。
func (s *Store) UnmarkNudged(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	_, err := s.db.Exec(`UPDATE messages SET nudged_at=NULL WHERE id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	return err
}

// OpenQuestions 统计每个任务里还没回复的问题数。
func (s *Store) OpenQuestions() (map[string]int, error) {
	return s.OpenQuestionsContext(context.Background())
}

func (s *Store) OpenQuestionsContext(ctx context.Context) (map[string]int, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT task_id, COUNT(*) FROM messages q WHERE kind='question'
		AND NOT EXISTS (SELECT 1 FROM messages a WHERE a.reply_to=q.id AND a.kind='answer') GROUP BY task_id`)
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
