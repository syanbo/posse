package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Schedule 定义一条持久化的后台定时任务。
type Schedule struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Enabled        bool       `json:"enabled"`
	Expr           string     `json:"expr"` // 5 段 Cron 或预设名
	Timezone       string     `json:"timezone,omitempty"`
	GraceMinutes   int        `json:"graceMinutes"`            // 休眠唤醒宽限分钟数；0 表示不补跑，默认 30
	OverlapPolicy  string     `json:"overlapPolicy"`           // skip | queue | cancel_prev
	PrecheckCmd    string     `json:"precheckCmd,omitempty"`   // 定时触发前门控 Shell；0 执行，1 记 skipped_precheck，其它退出码或超时记 failed
	PrecheckSec    int        `json:"precheckSec"`             // Precheck 超时秒数，默认 60
	ProjectID      string     `json:"projectId"`               // 所属项目 ID
	WorkspaceID    string     `json:"workspaceId,omitempty"`   // existing 模式目标工作区，或 new-per-run 参考工作区
	WorkspaceMode  string     `json:"workspaceMode"`           // new-per-run | existing
	SessionMode    string     `json:"sessionMode"`             // new | reuse（仅 existing 且非 shell 生效）
	SessionWorker  string     `json:"sessionWorker,omitempty"` // 当前复用锚定的 worker 终端 ID
	SessionRuns    int        `json:"sessionRuns,omitempty"`   // 当前复用会话已连续运行的次数
	BaseBranch     string     `json:"baseBranch,omitempty"`    // new-per-run 基准分支
	KeepWorktrees  int        `json:"keepWorktrees"`           // new-per-run 自动保留最近 N 份临时 worktree，默认 3
	Agent          string     `json:"agent"`                   // claude | codex | grok | antigravity | shell
	BotID          string     `json:"botId,omitempty"`         // 可选：绑定的全局机器人 ID（与 shell 互斥）
	Model          string     `json:"model,omitempty"`         // 可选模型覆写
	Effort         string     `json:"effort,omitempty"`        // 可选思考深度
	Fast           *bool      `json:"fast,omitempty"`          // 可选快速模式
	Permission     string     `json:"permission"`              // readonly | ask | skip
	Sandbox        string     `json:"sandbox,omitempty"`       // "" 派生 | readonly | workspace | host
	Prompt         string     `json:"prompt"`                  // 自包含任务指令
	TimeoutSec     int        `json:"timeoutSec"`              // 单次运行硬超时秒数，默认 900
	UseMemory      bool       `json:"useMemory"`               // 是否挂载 $POSSE_HOME/schedules/<id>/memory.md
	NotifyDesktop  bool       `json:"notifyDesktop"`           // 桌面端通知与角标
	NotifyMobile   bool       `json:"notifyMobile"`            // 手机 APNs 推送
	NotifyLarkBot  string     `json:"notifyLarkBot,omitempty"` // 飞书机器人 ID（可选）
	NotifyLarkChat string     `json:"notifyLarkChat,omitempty"`
	SortOrder      int        `json:"sortOrder,omitempty"` // 自定义展示顺序（>0 表示已手动排序）
	NextRunAt      *time.Time `json:"nextRunAt,omitempty"`
	LastRunAt      *time.Time `json:"lastRunAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// ScheduleRun 是某条定时任务的一次执行记录（包含门控跳过与休眠错过）。
type ScheduleRun struct {
	ID             string     `json:"id"`
	ScheduleID     string     `json:"scheduleId"`
	TriggerKind    string     `json:"triggerKind"` // cron | catchup | manual | test
	ScheduledAt    time.Time  `json:"scheduledAt"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	EndedAt        *time.Time `json:"endedAt,omitempty"`
	Status         string     `json:"status"` // queued | prechecking | skipped_precheck | running | needs_review | silent_ok | failed | timed_out | missed | lost
	TaskID         string     `json:"taskId,omitempty"`
	WorkspaceID    string     `json:"workspaceId,omitempty"`
	OwnedWorkspace bool       `json:"ownedWorkspace,omitempty"` // 仅 true 表示本次 run 专属新建的 worktree，才允许自动清理
	PrecheckExit   *int       `json:"precheckExit,omitempty"`
	PrecheckOut    string     `json:"precheckOut,omitempty"`
	Summary        string     `json:"summary,omitempty"`
	Report         string     `json:"report,omitempty"`
	Unread         bool       `json:"unread"`
	CreatedAt      time.Time  `json:"createdAt"`
}

const (
	ScheduleAgentShell = "shell"

	ScheduleOverlapSkip       = "skip"
	ScheduleOverlapQueue      = "queue"
	ScheduleOverlapCancelPrev = "cancel_prev"

	ScheduleWSNewPerRun = "new-per-run"
	ScheduleWSExisting  = "existing"

	ScheduleSessionNew   = "new"
	ScheduleSessionReuse = "reuse"

	SchedulePermReadOnly = "readonly"
	SchedulePermAsk      = "ask"
	SchedulePermSkip     = "skip"

	ScheduleTriggerCron    = "cron"
	ScheduleTriggerCatchup = "catchup"
	ScheduleTriggerManual  = "manual"
	ScheduleTriggerTest    = "test"

	ScheduleRunQueued          = "queued"
	ScheduleRunPrechecking     = "prechecking"
	ScheduleRunSkippedPrecheck = "skipped_precheck"
	ScheduleRunRunning         = "running"
	ScheduleRunNeedsReview     = "needs_review"
	ScheduleRunSilentOK        = "silent_ok"
	ScheduleRunFailed          = "failed"
	ScheduleRunTimedOut        = "timed_out"
	ScheduleRunMissed          = "missed"
	ScheduleRunLost            = "lost"
)

// ScheduleRunActive 报告一次执行是否仍在排队、门控或运行中。
func ScheduleRunActive(status string) bool {
	return status == ScheduleRunQueued || status == ScheduleRunPrechecking || status == ScheduleRunRunning
}

// ScheduleRunInFlight 报告一次执行是否正在占用门控或运行槽位（不含 queued）。
func ScheduleRunInFlight(status string) bool {
	return status == ScheduleRunPrechecking || status == ScheduleRunRunning
}

// ScheduleRunCanMarkUnread 报告一次执行是否处于可审阅终态（允许重新标为未读）。
func ScheduleRunCanMarkUnread(status string) bool {
	switch status {
	case ScheduleRunNeedsReview, ScheduleRunFailed, ScheduleRunTimedOut, ScheduleRunLost:
		return true
	default:
		return false
	}
}

const scheduleSchema = `
CREATE TABLE IF NOT EXISTS schedules (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 0,
	expr TEXT NOT NULL,
	timezone TEXT NOT NULL DEFAULT '',
	grace_minutes INTEGER NOT NULL DEFAULT 30,
	overlap_policy TEXT NOT NULL DEFAULT 'skip',
	precheck_cmd TEXT NOT NULL DEFAULT '',
	precheck_sec INTEGER NOT NULL DEFAULT 60,
	project_id TEXT NOT NULL,
	workspace_id TEXT NOT NULL DEFAULT '',
	workspace_mode TEXT NOT NULL DEFAULT 'new-per-run',
	session_mode TEXT NOT NULL DEFAULT 'new',
	session_worker TEXT NOT NULL DEFAULT '',
	session_runs INTEGER NOT NULL DEFAULT 0,
	base_branch TEXT NOT NULL DEFAULT '',
	keep_worktrees INTEGER NOT NULL DEFAULT 3,
	agent TEXT NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	fast INTEGER,
	permission TEXT NOT NULL DEFAULT 'readonly',
	sandbox TEXT NOT NULL DEFAULT '',
	prompt TEXT NOT NULL,
	timeout_sec INTEGER NOT NULL DEFAULT 900,
	use_memory INTEGER NOT NULL DEFAULT 1,
	notify_desktop INTEGER NOT NULL DEFAULT 1,
	notify_mobile INTEGER NOT NULL DEFAULT 1,
	notify_lark_bot TEXT NOT NULL DEFAULT '',
	notify_lark_chat TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	next_run_at INTEGER,
	last_run_at INTEGER,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS schedule_runs (
	id TEXT PRIMARY KEY,
	schedule_id TEXT NOT NULL REFERENCES schedules(id) ON DELETE CASCADE,
	trigger_kind TEXT NOT NULL,
	scheduled_at INTEGER NOT NULL,
	started_at INTEGER,
	ended_at INTEGER,
	status TEXT NOT NULL,
	task_id TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	owned_workspace INTEGER NOT NULL DEFAULT 0,
	precheck_exit INTEGER,
	precheck_out TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	report TEXT NOT NULL DEFAULT '',
	unread INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS schedule_runs_auto_slot ON schedule_runs(schedule_id, scheduled_at) WHERE trigger_kind IN ('cron','catchup');
CREATE INDEX IF NOT EXISTS schedule_runs_sched ON schedule_runs(schedule_id, scheduled_at DESC);
CREATE INDEX IF NOT EXISTS schedule_runs_task ON schedule_runs(task_id);
CREATE INDEX IF NOT EXISTS schedule_runs_ws ON schedule_runs(workspace_id);
CREATE INDEX IF NOT EXISTS schedule_runs_status ON schedule_runs(status);
CREATE INDEX IF NOT EXISTS schedule_runs_unread_task ON schedule_runs(task_id) WHERE unread=1;
`

const scheduleCols = `id,name,enabled,expr,timezone,grace_minutes,overlap_policy,precheck_cmd,precheck_sec,project_id,workspace_id,workspace_mode,session_mode,session_worker,session_runs,base_branch,keep_worktrees,agent,bot_id,model,effort,fast,permission,sandbox,prompt,timeout_sec,use_memory,notify_desktop,notify_mobile,notify_lark_bot,notify_lark_chat,sort_order,next_run_at,last_run_at,created_at,updated_at`

const scheduleRunCols = `id,schedule_id,trigger_kind,scheduled_at,started_at,ended_at,status,task_id,workspace_id,owned_workspace,precheck_exit,precheck_out,summary,report,unread,created_at`

func scanSchedule(row interface{ Scan(...any) error }) (Schedule, error) {
	var s Schedule
	var enabled, useMem, nDesk, nMob int
	var fast, nextRun, lastRun sql.NullInt64
	var created, updated int64
	err := row.Scan(
		&s.ID, &s.Name, &enabled, &s.Expr, &s.Timezone, &s.GraceMinutes, &s.OverlapPolicy,
		&s.PrecheckCmd, &s.PrecheckSec, &s.ProjectID, &s.WorkspaceID, &s.WorkspaceMode, &s.SessionMode, &s.SessionWorker, &s.SessionRuns, &s.BaseBranch, &s.KeepWorktrees,
		&s.Agent, &s.BotID, &s.Model, &s.Effort, &fast, &s.Permission, &s.Sandbox, &s.Prompt, &s.TimeoutSec,
		&useMem, &nDesk, &nMob, &s.NotifyLarkBot, &s.NotifyLarkChat, &s.SortOrder, &nextRun, &lastRun, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, err
	}
	if s.SessionMode == "" {
		s.SessionMode = ScheduleSessionNew
	}
	s.Enabled = enabled != 0
	s.UseMemory = useMem != 0
	s.NotifyDesktop = nDesk != 0
	s.NotifyMobile = nMob != 0
	if fast.Valid {
		v := fast.Int64 != 0
		s.Fast = &v
	}
	if nextRun.Valid {
		t := fromMS(nextRun.Int64)
		s.NextRunAt = &t
	}
	if lastRun.Valid {
		t := fromMS(lastRun.Int64)
		s.LastRunAt = &t
	}
	s.CreatedAt = fromMS(created)
	s.UpdatedAt = fromMS(updated)
	return s, nil
}

func scanScheduleRun(row interface{ Scan(...any) error }) (ScheduleRun, error) {
	var r ScheduleRun
	var scheduled, created int64
	var started, ended, preExit sql.NullInt64
	var ownedWS, unread int
	err := row.Scan(
		&r.ID, &r.ScheduleID, &r.TriggerKind, &scheduled, &started, &ended,
		&r.Status, &r.TaskID, &r.WorkspaceID, &ownedWS, &preExit, &r.PrecheckOut,
		&r.Summary, &r.Report, &unread, &created,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.ScheduledAt = fromMS(scheduled)
	if started.Valid {
		t := fromMS(started.Int64)
		r.StartedAt = &t
	}
	if ended.Valid {
		t := fromMS(ended.Int64)
		r.EndedAt = &t
	}
	r.OwnedWorkspace = ownedWS != 0
	if preExit.Valid {
		v := int(preExit.Int64)
		r.PrecheckExit = &v
	}
	r.Unread = unread != 0
	r.CreatedAt = fromMS(created)
	return r, nil
}

func nullableMS(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ms(*t)
}

func nullableBool(v *bool) any {
	if v == nil {
		return nil
	}
	if *v {
		return 1
	}
	return 0
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s *Store) AddSchedule(sc Schedule) error {
	sessMode := sc.SessionMode
	if sessMode == "" {
		sessMode = ScheduleSessionNew
	}
	_, err := s.db.Exec(`INSERT INTO schedules(`+scheduleCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sc.ID, sc.Name, boolInt(sc.Enabled), sc.Expr, sc.Timezone, sc.GraceMinutes, sc.OverlapPolicy,
		sc.PrecheckCmd, sc.PrecheckSec, sc.ProjectID, sc.WorkspaceID, sc.WorkspaceMode, sessMode, sc.SessionWorker, sc.SessionRuns, sc.BaseBranch, sc.KeepWorktrees,
		sc.Agent, sc.BotID, sc.Model, sc.Effort, nullableBool(sc.Fast), sc.Permission, sc.Sandbox, sc.Prompt, sc.TimeoutSec,
		boolInt(sc.UseMemory), boolInt(sc.NotifyDesktop), boolInt(sc.NotifyMobile), sc.NotifyLarkBot, sc.NotifyLarkChat, sc.SortOrder,
		nullableMS(sc.NextRunAt), nullableMS(sc.LastRunAt), ms(sc.CreatedAt), ms(sc.UpdatedAt),
	)
	return err
}

func (s *Store) UpdateSchedule(sc Schedule) error {
	sessMode := sc.SessionMode
	if sessMode == "" {
		sessMode = ScheduleSessionNew
	}
	res, err := s.db.Exec(`UPDATE schedules SET
		name=?, enabled=?, expr=?, timezone=?, grace_minutes=?, overlap_policy=?,
		precheck_cmd=?, precheck_sec=?, project_id=?, workspace_id=?, workspace_mode=?, session_mode=?, base_branch=?, keep_worktrees=?,
		agent=?, bot_id=?, model=?, effort=?, fast=?, permission=?, sandbox=?, prompt=?, timeout_sec=?,
		use_memory=?, notify_desktop=?, notify_mobile=?, notify_lark_bot=?, notify_lark_chat=?,
		next_run_at=?, last_run_at=?, updated_at=?
		WHERE id=?`,
		sc.Name, boolInt(sc.Enabled), sc.Expr, sc.Timezone, sc.GraceMinutes, sc.OverlapPolicy,
		sc.PrecheckCmd, sc.PrecheckSec, sc.ProjectID, sc.WorkspaceID, sc.WorkspaceMode, sessMode, sc.BaseBranch, sc.KeepWorktrees,
		sc.Agent, sc.BotID, sc.Model, sc.Effort, nullableBool(sc.Fast), sc.Permission, sc.Sandbox, sc.Prompt, sc.TimeoutSec,
		boolInt(sc.UseMemory), boolInt(sc.NotifyDesktop), boolInt(sc.NotifyMobile), sc.NotifyLarkBot, sc.NotifyLarkChat,
		nullableMS(sc.NextRunAt), nullableMS(sc.LastRunAt), ms(sc.UpdatedAt), sc.ID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetScheduleSession 独立更新当前复用会话的锚定终端与连续复用次数（不覆写配置或调度游标）。
func (s *Store) SetScheduleSession(id, workerID string, runs int, updatedAt time.Time) error {
	if runs < 0 {
		runs = 0
	}
	_, err := s.db.Exec(`UPDATE schedules SET session_worker=?, session_runs=?, updated_at=? WHERE id=?`,
		workerID, runs, ms(updatedAt), id)
	return err
}

// ClearScheduleSessionIfWorker 仅当当前锚定的复用终端恰好为 workerID 时清空绑定，避免误清已轮换的新终端。
func (s *Store) ClearScheduleSessionIfWorker(id, workerID string, updatedAt time.Time) error {
	if id == "" || workerID == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE schedules SET session_worker='', session_runs=0, updated_at=? WHERE id=? AND session_worker=?`,
		ms(updatedAt), id, workerID)
	return err
}

// SchedulesReferencingBot 返回所有绑定了指定全局机器人的定时任务（供删除机器人前冲突检查）。
func (s *Store) SchedulesReferencingBot(botID string) ([]Schedule, error) {
	if botID == "" {
		return nil, nil
	}
	rows, err := s.reader().Query(`SELECT `+scheduleCols+` FROM schedules WHERE bot_id=? ORDER BY created_at ASC`, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// AdvanceScheduleNext 仅推进 next_run_at（绝不覆写 last_run_at），仅供调度器或规则变更使用。
func (s *Store) AdvanceScheduleNext(id string, nextRunAt *time.Time, updatedAt time.Time) error {
	_, err := s.db.Exec(`UPDATE schedules SET next_run_at=?, updated_at=? WHERE id=?`,
		nullableMS(nextRunAt), ms(updatedAt), id)
	return err
}

// SetScheduleLastRun 仅更新最近执行时间（绝不回写 next_run_at，彻底杜绝异步执行游标回退）。
func (s *Store) SetScheduleLastRun(id string, lastRunAt time.Time, updatedAt time.Time) error {
	_, err := s.db.Exec(`UPDATE schedules SET last_run_at=?, updated_at=? WHERE id=?`,
		ms(lastRunAt), ms(updatedAt), id)
	return err
}

func (s *Store) DisableSchedulesForProject(projectID string, updatedAt time.Time) error {
	_, err := s.db.Exec(`UPDATE schedules SET enabled=0, next_run_at=NULL, updated_at=? WHERE project_id=?`,
		ms(updatedAt), projectID)
	return err
}

func (s *Store) DeleteSchedule(id string) error {
	return s.withTx(func(tx *sql.Tx) error {
		taskIDs, err := scheduleRunTaskIDsTx(tx, `SELECT DISTINCT task_id FROM schedule_runs WHERE schedule_id=? AND task_id<>''`, id)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM schedules WHERE id=?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		// 仅清理本次解绑的 schedule_runs 关联孤儿已结束任务，绝不触碰普通 posse task。
		return deleteOrphanScheduleTasksTx(tx, taskIDs)
	})
}

// PruneScheduleRuns 裁剪单条定时任务超出保留上限的旧终态记录，并在同一事务内回收本次解绑产生的孤儿已结束任务；
// 始终保留活跃、未读、关联现存专属 worktree，以及关联存活/休眠/待恢复终端的运行记录，防止丢失恢复边界。
func (s *Store) PruneScheduleRuns(scheduleID string, keep int) (int64, error) {
	if scheduleID == "" || keep <= 0 {
		return 0, nil
	}
	var pruned int64
	err := s.withTx(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, task_id FROM schedule_runs
			WHERE schedule_id=?
			  AND status NOT IN ('queued','prechecking','running')
			  AND unread=0
			  AND NOT (owned_workspace=1 AND workspace_id<>'' AND workspace_id IN (SELECT id FROM workspaces))
			  AND (task_id='' OR task_id NOT IN (
				SELECT t.id FROM tasks t
				JOIN terminals tm ON tm.id = t.worker
				WHERE tm.state IN ('running','lost','parked')
			  ))
			  AND id NOT IN (
				SELECT id FROM schedule_runs
				WHERE schedule_id=?
				ORDER BY scheduled_at DESC, created_at DESC, rowid DESC
				LIMIT ?
			  )`, scheduleID, scheduleID, keep)
		if err != nil {
			return err
		}
		var runIDs, taskIDs []string
		seenTask := map[string]bool{}
		for rows.Next() {
			var rid, tid string
			if err := rows.Scan(&rid, &tid); err != nil {
				rows.Close()
				return err
			}
			runIDs = append(runIDs, rid)
			if tid != "" && !seenTask[tid] {
				seenTask[tid] = true
				taskIDs = append(taskIDs, tid)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(runIDs) == 0 {
			return nil
		}
		for i := 0; i < len(runIDs); i += 200 {
			chunk := runIDs[i:min(len(runIDs), i+200)]
			ph := strings.Repeat("?,", len(chunk)-1) + "?"
			args := make([]any, len(chunk))
			for j, rid := range chunk {
				args[j] = rid
			}
			res, err := tx.Exec(`DELETE FROM schedule_runs WHERE id IN (`+ph+`)`, args...)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			pruned += n
		}
		if pruned == 0 {
			return nil
		}
		return deleteOrphanScheduleTasksTx(tx, taskIDs)
	})
	return pruned, err
}

func scheduleRunTaskIDsTx(tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			return nil, err
		}
		if tid != "" {
			ids = append(ids, tid)
		}
	}
	return ids, rows.Err()
}

// deleteOrphanScheduleTasksTx 仅在给定 taskIDs 范围内清理不再被任何 schedule_runs / disc_members / 存活终端引用的已结束任务。
func deleteOrphanScheduleTasksTx(tx *sql.Tx, taskIDs []string) error {
	for i := 0; i < len(taskIDs); i += 200 {
		chunk := taskIDs[i:min(len(taskIDs), i+200)]
		ph := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, len(chunk))
		for j, tid := range chunk {
			args[j] = tid
		}
		if _, err := tx.Exec(`DELETE FROM tasks
			WHERE id IN (`+ph+`)
			  AND status!='running'
			  AND id NOT IN (SELECT task_id FROM disc_members WHERE task_id!='')
			  AND id NOT IN (SELECT task_id FROM schedule_runs WHERE task_id!='')
			  AND worker NOT IN (SELECT id FROM terminals WHERE state IN ('running','lost','parked'))`, args...); err != nil {
			return err
		}
	}
	return nil
}

// LatestScheduleRunsContext 批量取每条定时任务最新一条运行记录（走 schedule_runs_sched 索引定位，不做全表窗口扫描）；
// compact=true 时跳过 report 与 precheck_out 大文本列，供桌面每秒轮询使用。
func (s *Store) LatestScheduleRunsContext(ctx context.Context, compact bool) (map[string]ScheduleRun, error) {
	cols := scheduleRunCols
	if compact {
		cols = `id,schedule_id,trigger_kind,scheduled_at,started_at,ended_at,status,task_id,workspace_id,owned_workspace,precheck_exit,'',summary,'',unread,created_at`
	}
	rows, err := s.reader().QueryContext(ctx, `SELECT `+cols+` FROM schedule_runs WHERE id IN (
		SELECT (
			SELECT r.id FROM schedule_runs r
			WHERE r.schedule_id = s.id
			ORDER BY r.scheduled_at DESC, r.created_at DESC, r.rowid DESC
			LIMIT 1
		) FROM schedules s
	)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ScheduleRun{}
	for rows.Next() {
		r, err := scanScheduleRun(rows)
		if err != nil {
			return nil, err
		}
		out[r.ScheduleID] = r
	}
	return out, rows.Err()
}

func (s *Store) Schedule(id string) (Schedule, error) {
	return s.ScheduleContext(context.Background(), id)
}

func (s *Store) ScheduleContext(ctx context.Context, id string) (Schedule, error) {
	return scanSchedule(s.reader().QueryRowContext(ctx, `SELECT `+scheduleCols+` FROM schedules WHERE id=?`, id))
}

func (s *Store) Schedules() ([]Schedule, error) {
	return s.SchedulesContext(context.Background())
}

func (s *Store) SchedulesContext(ctx context.Context) ([]Schedule, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT `+scheduleCols+` FROM schedules ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order ASC, enabled DESC, created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// ReorderSchedules 原子更新定时任务的展示顺序：ids 中存在的任务依次编号 1..N，未列出但仍在库中的任务按现有顺序续排在末尾。
func (s *Store) ReorderSchedules(ids []string) error {
	return s.withTx(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id FROM schedules ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order ASC, enabled DESC, created_at DESC`)
		if err != nil {
			return err
		}
		var existing []string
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
				ordered = append(ordered, id)
				seen[id] = true
			}
		}
		for _, id := range existing {
			if !seen[id] {
				ordered = append(ordered, id)
			}
		}
		for i, id := range ordered {
			if _, err := tx.Exec(`UPDATE schedules SET sort_order=? WHERE id=?`, i+1, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddScheduleRun 写入一次调度记录；自动槽位命中 schedule_runs_auto_slot 唯一索引时返回 inserted=false 且不报错。
func (s *Store) AddScheduleRun(r ScheduleRun) (inserted bool, err error) {
	var preExit any
	if r.PrecheckExit != nil {
		preExit = *r.PrecheckExit
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO schedule_runs(`+scheduleRunCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.ScheduleID, r.TriggerKind, ms(r.ScheduledAt), nullableMS(r.StartedAt), nullableMS(r.EndedAt),
		r.Status, r.TaskID, r.WorkspaceID, boolInt(r.OwnedWorkspace), preExit, r.PrecheckOut, r.Summary, r.Report, boolInt(r.Unread), ms(r.CreatedAt),
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClaimQueuedScheduleRun 原子把 queued 转为 prechecking 并记下 started_at。
func (s *Store) ClaimQueuedScheduleRun(id string, startedAt time.Time) (bool, error) {
	res, err := s.db.Exec(`UPDATE schedule_runs SET status=?, started_at=? WHERE id=? AND status=?`,
		ScheduleRunPrechecking, ms(startedAt), id, ScheduleRunQueued)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkScheduleRunRunning 仅当当前仍处于 prechecking 时绑定 task_id/workspace_id 并转为 running，防止已被取消的 run 复活。
// MarkScheduleRunRunning 将处于 prechecking 的定时任务轮次原子推进为 running。
func (s *Store) MarkScheduleRunRunning(id, taskID, workspaceID string, ownedWS bool, preExit *int, preOut string) (bool, error) {
	var pe any
	if preExit != nil {
		pe = *preExit
	}
	res, err := s.db.Exec(`UPDATE schedule_runs SET status=?, task_id=?, workspace_id=?, owned_workspace=?, precheck_exit=?, precheck_out=? WHERE id=? AND status=?`,
		ScheduleRunRunning, taskID, workspaceID, boolInt(ownedWS), pe, preOut, id, ScheduleRunPrechecking)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// BindScheduleReuseTask 在单事务中原子校验「轮次仍处于 prechecking + 定时任务仍锚定该复用终端 + 终端无并发运行中任务」，
// 校验通过后一次性插入任务、推进轮次为 running 并递增 session_runs。
// 若人类刚好调用 DetachWorkerTerminal 清掉了 session_worker，则 bound=false 且 runStillPrechecking=true，调用方可无缝回退新建只读终端。
func (s *Store) BindScheduleReuseTask(scID, runID, workerID string, t Task, workspaceID string, preExit *int, preOut string, nextRuns int, updatedAt time.Time) (bound bool, runStillPrechecking bool, err error) {
	if nextRuns < 1 {
		nextRuns = 1
	}
	var pe any
	if preExit != nil {
		pe = *preExit
	}
	err = s.withTx(func(tx *sql.Tx) error {
		var runStatus string
		if qerr := tx.QueryRow(`SELECT status FROM schedule_runs WHERE id=?`, runID).Scan(&runStatus); qerr != nil {
			if errors.Is(qerr, sql.ErrNoRows) {
				return nil
			}
			return qerr
		}
		if runStatus != ScheduleRunPrechecking {
			return nil
		}
		runStillPrechecking = true

		var sessMode, sessWorker string
		if qerr := tx.QueryRow(`SELECT session_mode, session_worker FROM schedules WHERE id=?`, scID).Scan(&sessMode, &sessWorker); qerr != nil {
			if errors.Is(qerr, sql.ErrNoRows) {
				return nil
			}
			return qerr
		}
		if sessMode != ScheduleSessionReuse || sessWorker != workerID {
			return nil
		}

		var one int
		if qerr := tx.QueryRow(`SELECT 1 FROM tasks WHERE worker=? AND status=? LIMIT 1`, workerID, TaskRunning).Scan(&one); qerr == nil {
			return nil
		} else if !errors.Is(qerr, sql.ErrNoRows) {
			return qerr
		}

		if aerr := addTask(tx, t); aerr != nil {
			return aerr
		}
		res, uerr := tx.Exec(`UPDATE schedule_runs SET status=?, task_id=?, workspace_id=?, owned_workspace=0, precheck_exit=?, precheck_out=? WHERE id=? AND status=?`,
			ScheduleRunRunning, t.ID, workspaceID, pe, preOut, runID, ScheduleRunPrechecking)
		if uerr != nil {
			return uerr
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errors.New("schedule run left prechecking during reuse bind")
		}
		if _, serr := tx.Exec(`UPDATE schedules SET session_runs=?, updated_at=? WHERE id=? AND session_worker=?`,
			nextRuns, ms(updatedAt), scID, workerID); serr != nil {
			return serr
		}
		bound = true
		return nil
	})
	return bound, runStillPrechecking, err
}

// FinishScheduleRunCAS 仅当当前状态仍在 allowedFrom（非终态）时原子写入终态，保证超时、取消与正常汇报最多一人获胜。
func (s *Store) FinishScheduleRunCAS(id string, allowedFrom []string, r ScheduleRun) (bool, error) {
	if len(allowedFrom) == 0 {
		return false, nil
	}
	ph := strings.Repeat("?,", len(allowedFrom))
	ph = ph[:len(ph)-1]
	var pe any
	if r.PrecheckExit != nil {
		pe = *r.PrecheckExit
	}
	args := make([]any, 0, 10+len(allowedFrom))
	args = append(args, nullableMS(r.EndedAt), r.Status, r.TaskID, r.WorkspaceID, boolInt(r.OwnedWorkspace), pe, r.PrecheckOut, r.Summary, r.Report, boolInt(r.Unread), id)
	for _, st := range allowedFrom {
		args = append(args, st)
	}
	res, err := s.db.Exec(`UPDATE schedule_runs SET ended_at=?, status=?, task_id=CASE WHEN ?<>'' THEN ? ELSE task_id END, workspace_id=CASE WHEN ?<>'' THEN ? ELSE workspace_id END, owned_workspace=CASE WHEN ?=1 THEN 1 ELSE owned_workspace END, precheck_exit=COALESCE(?, precheck_exit), precheck_out=CASE WHEN ?<>'' THEN ? ELSE precheck_out END, summary=?, report=?, unread=? WHERE id=? AND status IN (`+ph+`)`,
		append([]any{
			nullableMS(r.EndedAt), r.Status,
			r.TaskID, r.TaskID,
			r.WorkspaceID, r.WorkspaceID,
			boolInt(r.OwnedWorkspace),
			pe,
			r.PrecheckOut, r.PrecheckOut,
			r.Summary, r.Report, boolInt(r.Unread),
			id,
		}, args[11:]...)...,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ScheduleRun(id string) (ScheduleRun, error) {
	return scanScheduleRun(s.reader().QueryRow(`SELECT `+scheduleRunCols+` FROM schedule_runs WHERE id=?`, id))
}

func (s *Store) ScheduleRunByTask(taskID string) (ScheduleRun, error) {
	return scanScheduleRun(s.reader().QueryRow(`SELECT `+scheduleRunCols+` FROM schedule_runs WHERE task_id=? ORDER BY created_at DESC, rowid DESC LIMIT 1`, taskID))
}

// ScheduleByWorker 按 worker 终端 ID 反查关联的定时任务与最近一次运行记录（供恢复/重启继承只读权限）。
func (s *Store) ScheduleByWorker(workerID string) (Schedule, ScheduleRun, error) {
	run, err := scanScheduleRun(s.reader().QueryRow(`SELECT `+scheduleRunCols+` FROM schedule_runs WHERE task_id IN (SELECT id FROM tasks WHERE worker=?) ORDER BY created_at DESC, rowid DESC LIMIT 1`, workerID))
	if err != nil {
		return Schedule{}, ScheduleRun{}, err
	}
	sc, err := s.Schedule(run.ScheduleID)
	if err != nil {
		return Schedule{}, ScheduleRun{}, err
	}
	return sc, run, nil
}

// ScheduleIDsByTasks 批量查一组 taskID 对应的 schedule_id（供任务列表标明归属与通知去重）。
func (s *Store) ScheduleIDsByTasks(taskIDs []string) (map[string]string, error) {
	return s.ScheduleIDsByTasksContext(context.Background(), taskIDs)
}

func (s *Store) ScheduleIDsByTasksContext(ctx context.Context, taskIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	for start := 0; start < len(taskIDs); start += 500 {
		batch := taskIDs[start:min(start+500, len(taskIDs))]
		ph := strings.Repeat("?,", len(batch))
		ph = ph[:len(ph)-1]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.reader().QueryContext(ctx, `SELECT task_id, schedule_id FROM schedule_runs WHERE task_id IN (`+ph+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tid, sid string
			if err := rows.Scan(&tid, &sid); err != nil {
				rows.Close()
				return nil, err
			}
			out[tid] = sid
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func (s *Store) ScheduleRuns(scheduleID string, limit int) ([]ScheduleRun, error) {
	return s.ScheduleRunsContext(context.Background(), scheduleID, limit)
}

func (s *Store) ScheduleRunsContext(ctx context.Context, scheduleID string, limit int) ([]ScheduleRun, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows *sql.Rows
	var err error
	if scheduleID != "" {
		rows, err = s.reader().QueryContext(ctx, `SELECT `+scheduleRunCols+` FROM schedule_runs WHERE schedule_id=? ORDER BY scheduled_at DESC, created_at DESC LIMIT ?`, scheduleID, limit)
	} else {
		rows, err = s.reader().QueryContext(ctx, `SELECT `+scheduleRunCols+` FROM schedule_runs ORDER BY scheduled_at DESC, created_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScheduleRun
	for rows.Next() {
		r, err := scanScheduleRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// OwnedScheduleWorkspaces 按时间倒序返回某定时任务所有 owned_workspace=1 的工作区 ID（去重、不截断）。
func (s *Store) OwnedScheduleWorkspaces(scheduleID string) ([]string, error) {
	rows, err := s.reader().Query(`SELECT workspace_id FROM schedule_runs WHERE schedule_id=? AND owned_workspace=1 AND workspace_id<>'' GROUP BY workspace_id ORDER BY MAX(created_at) DESC`, scheduleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var wsID string
		if err := rows.Scan(&wsID); err != nil {
			return nil, err
		}
		out = append(out, wsID)
	}
	return out, rows.Err()
}

// ScheduleWorkspaceBlocked 检查指定工作区是否仍有活跃的定时运行、进行中的任务，或固定/休眠终端，有则禁止自动清理。
// 未读提醒与 worktree 回收保护解耦：工作区内容是否保留由活跃状态、固定会话和 Git 改动决定，而非未读标记。
func (s *Store) ScheduleWorkspaceBlocked(workspaceID string) (bool, error) {
	var n int
	err := s.reader().QueryRow(`
		SELECT
			(SELECT count(*) FROM schedule_runs WHERE workspace_id=? AND status IN ('queued','prechecking','running'))
			+ (SELECT count(*) FROM tasks WHERE workspace_id=? AND status=?)
			+ (SELECT count(*) FROM terminals WHERE workspace_id=? AND (pinned=1 OR state='parked'))
	`, workspaceID, workspaceID, TaskRunning, workspaceID).Scan(&n)
	return n > 0, err
}

func (s *Store) ActiveScheduleRuns(scheduleID string) ([]ScheduleRun, error) {
	var rows *sql.Rows
	var err error
	if scheduleID != "" {
		rows, err = s.reader().Query(`SELECT `+scheduleRunCols+` FROM schedule_runs WHERE schedule_id=? AND status IN ('queued','prechecking','running') ORDER BY created_at ASC`, scheduleID)
	} else {
		rows, err = s.reader().Query(`SELECT ` + scheduleRunCols + ` FROM schedule_runs WHERE status IN ('queued','prechecking','running') ORDER BY created_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScheduleRun
	for rows.Next() {
		r, err := scanScheduleRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) MarkScheduleRunRead(runID string) (string, error) {
	sid, _, err := s.SetScheduleRunUnread(runID, false)
	return sid, err
}

// SetScheduleRunUnread 设置单条定时运行的未读状态，返回所属 scheduleID 与是否实际发生变更。
func (s *Store) SetScheduleRunUnread(runID string, unread bool) (string, bool, error) {
	if runID == "" {
		return "", false, nil
	}
	var sid string
	var cur int
	err := s.reader().QueryRow(`SELECT schedule_id, unread FROM schedule_runs WHERE id=?`, runID).Scan(&sid, &cur)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	want := boolInt(unread)
	if cur == want {
		return sid, false, nil
	}
	res, err := s.db.Exec(`UPDATE schedule_runs SET unread=? WHERE id=? AND unread<>?`, want, runID, want)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return sid, n > 0, nil
}

func (s *Store) MarkScheduleAllRead(scheduleID string) error {
	_, err := s.MarkScheduleAllReadChanged(scheduleID)
	return err
}

// MarkScheduleAllReadChanged 把指定定时任务的全部未读运行标为已读，并返回是否实际清除了未读。
func (s *Store) MarkScheduleAllReadChanged(scheduleID string) (bool, error) {
	res, err := s.db.Exec(`UPDATE schedule_runs SET unread=0 WHERE schedule_id=? AND unread=1`, scheduleID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkScheduleRunsReadByTask 把指定 task 关联的未读定时运行标为已读；无未读记录时仅走只读索引探测。
func (s *Store) MarkScheduleRunsReadByTask(taskID string) (string, bool, error) {
	if taskID == "" {
		return "", false, nil
	}
	var sid string
	err := s.reader().QueryRow(`SELECT schedule_id FROM schedule_runs WHERE task_id=? AND unread=1 ORDER BY created_at DESC LIMIT 1`, taskID).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	res, err := s.db.Exec(`UPDATE schedule_runs SET unread=0 WHERE task_id=? AND unread=1`, taskID)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return sid, n > 0, nil
}

// MarkScheduleRunsReadByWorker 把绑定到指定 worker 终端的未读定时运行标为已读；无未读记录时仅走只读索引探测。
func (s *Store) MarkScheduleRunsReadByWorker(workerID string) (string, bool, error) {
	if workerID == "" {
		return "", false, nil
	}
	var sid string
	err := s.reader().QueryRow(`
		SELECT sr.schedule_id
		FROM schedule_runs sr
		JOIN tasks t ON t.id = sr.task_id
		WHERE sr.unread = 1 AND t.worker = ?
		ORDER BY sr.created_at DESC
		LIMIT 1
	`, workerID).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	res, err := s.db.Exec(`
		UPDATE schedule_runs
		SET unread = 0
		WHERE unread = 1 AND task_id IN (SELECT id FROM tasks WHERE worker = ?)
	`, workerID)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return sid, n > 0, nil
}

// MarkOwnedScheduleRunsReadByWorkspace 把绑定到指定专属 worktree（owned_workspace=1）的未读定时运行标为已读。
func (s *Store) MarkOwnedScheduleRunsReadByWorkspace(workspaceID string) (string, bool, error) {
	if workspaceID == "" {
		return "", false, nil
	}
	var sid string
	err := s.reader().QueryRow(`SELECT schedule_id FROM schedule_runs WHERE workspace_id=? AND owned_workspace=1 AND unread=1 ORDER BY created_at DESC LIMIT 1`, workspaceID).Scan(&sid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	res, err := s.db.Exec(`UPDATE schedule_runs SET unread=0 WHERE workspace_id=? AND owned_workspace=1 AND unread=1`, workspaceID)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return sid, n > 0, nil
}

// ArchiveSupersededScheduleRuns 在同一定时任务产出新的未读结果时，自动归档更早的过期未读记录，
// 避免高频周期任务反复堆积未读红点；仅归档创建时间不晚于当前运行的旧记录。
func (s *Store) ArchiveSupersededScheduleRuns(scheduleID, keepRunID string, createdAt time.Time) (int64, error) {
	if scheduleID == "" || keepRunID == "" {
		return 0, nil
	}
	res, err := s.db.Exec(
		`UPDATE schedule_runs SET unread=0 WHERE schedule_id=? AND id<>? AND unread=1 AND created_at<=?`,
		scheduleID, keepRunID, ms(createdAt),
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) UnreadScheduleCounts() (map[string]int, error) {
	return s.UnreadScheduleCountsContext(context.Background())
}

func (s *Store) UnreadScheduleCountsContext(ctx context.Context) (map[string]int, error) {
	rows, err := s.reader().QueryContext(ctx, `SELECT schedule_id, count(*) FROM schedule_runs WHERE unread=1 GROUP BY schedule_id`)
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

// MarkRunningScheduleRunsLost 把上次 daemon 异常退出遗留且未随热交接保留的运行中记录标为 lost。
func (s *Store) MarkRunningScheduleRunsLost(now time.Time, keepWorkers []string) (int64, error) {
	var total int64
	res, err := s.db.Exec(`UPDATE schedule_runs SET status=?, ended_at=?, unread=1 WHERE status=?`,
		ScheduleRunLost, ms(now), ScheduleRunPrechecking)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		total += n
	}
	if len(keepWorkers) == 0 {
		res, err := s.db.Exec(`UPDATE schedule_runs SET status=?, ended_at=?, unread=1 WHERE status=?`,
			ScheduleRunLost, ms(now), ScheduleRunRunning)
		if err != nil {
			return total, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			total += n
		}
		return total, nil
	}
	ph := strings.Repeat("?,", len(keepWorkers))
	ph = ph[:len(ph)-1]
	args := make([]any, 0, len(keepWorkers)+3)
	args = append(args, ScheduleRunLost, ms(now), ScheduleRunRunning)
	for _, w := range keepWorkers {
		args = append(args, w)
	}
	res, err = s.db.Exec(`UPDATE schedule_runs SET status=?, ended_at=?, unread=1 WHERE status=? AND task_id NOT IN (SELECT id FROM tasks WHERE worker IN (`+ph+`))`, args...)
	if err != nil {
		return total, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		total += n
	}
	return total, nil
}
