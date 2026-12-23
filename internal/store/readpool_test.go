package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestReadPoolUnblockedDuringWriteTx 验证单写连接被未提交写事务占满时，独立只读连接池上的高频查询仍可毫秒级返回，且 query_only 与 Context 取消均生效。
func TestReadPoolUnblockedDuringWriteTx(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	proj := Project{ID: "p_1", Name: "demo", Path: "/tmp/demo", Kind: "git", CreatedAt: now}
	if err := s.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	ws := Workspace{ID: "w_1", ProjectID: proj.ID, Name: "main", Path: "/tmp/demo", Kind: "main", CreatedAt: now}
	if err := s.AddWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTerminal(Terminal{ID: "t_lost", WorkspaceID: ws.ID, Command: []string{"sh"}, State: "lost", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBot(Bot{Name: "Reviewer", Agent: "claude", Permission: BotPermReadOnly}); err != nil {
		t.Fatal(err)
	}
	disc := Discussion{Key: "host/d_1", Host: "host", LocalID: "d_1", Title: "Arch", ProjectID: proj.ID, WorkspaceID: ws.ID, CreatedAt: now}
	if _, err := s.CreateDiscussion(disc, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSchedule(Schedule{
		ID: "sc_1", Name: "Daily", ProjectID: proj.ID, WorkspaceID: ws.ID, WorkspaceMode: "existing",
		Expr: "0 9 * * *", Agent: "claude", Prompt: "check", Permission: BotPermReadOnly, TimeoutSec: 60, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{ID: "k_1", Title: "check", WorkspaceID: ws.ID, Agent: "claude", Status: TaskRunning, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if s.readDB == nil || s.readDB == s.db {
		t.Fatal("expected file-backed Store to open a dedicated readDB pool")
	}
	if _, err := s.readDB.Exec(`DELETE FROM projects`); err == nil {
		t.Fatal("expected query_only(1) on readDB to reject writes")
	}

	// 占满唯一写连接并进入 IMMEDIATE/写锁态，模拟慢写事务占住 s.db
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO projects(id,name,path,kind,setup_script,single_repo,created_at) VALUES('p_uncommitted','pending','/tmp/pending','folder','',0,?)`, ms(now)); err != nil {
		t.Fatal(err)
	}

	qctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()

	if ps, err := s.ProjectsContext(qctx); err != nil || len(ps) != 1 {
		t.Fatalf("ProjectsContext while write tx open: len=%d err=%v", len(ps), err)
	}
	if wsList, err := s.WorkspacesContext(qctx, ""); err != nil || len(wsList) != 1 {
		t.Fatalf("WorkspacesContext while write tx open: len=%d err=%v", len(wsList), err)
	}
	if dorm, err := s.DormantTerminalsContext(qctx, ""); err != nil || len(dorm) != 1 {
		t.Fatalf("DormantTerminalsContext while write tx open: len=%d err=%v", len(dorm), err)
	}
	if bots, err := s.BotsContext(qctx); err != nil || len(bots) != 1 {
		t.Fatalf("BotsContext while write tx open: len=%d err=%v", len(bots), err)
	}
	if sums, err := s.DiscussionSummariesContext(qctx); err != nil || len(sums) != 1 {
		t.Fatalf("DiscussionSummariesContext while write tx open: len=%d err=%v", len(sums), err)
	}
	if scs, err := s.SchedulesContext(qctx); err != nil || len(scs) != 1 {
		t.Fatalf("SchedulesContext while write tx open: len=%d err=%v", len(scs), err)
	}
	if ts, err := s.TasksContext(qctx, TaskFilter{}); err != nil || len(ts) != 1 {
		t.Fatalf("TasksContext while write tx open: len=%d err=%v", len(ts), err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("read pool queries took too long under active write tx: %s", elapsed)
	}

	canceledCtx, stopNow := context.WithCancel(context.Background())
	stopNow()
	if _, err := s.ProjectsContext(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on canceled context, got %v", err)
	}
}

func TestMemoryStoreSharesSingleDB(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.readDB != s.db {
		t.Fatal("expected :memory: Store to share db and readDB")
	}
	p := Project{ID: "p_mem", Name: "mem", Path: "/mem", Kind: "folder", CreatedAt: time.Now()}
	if err := s.AddProject(p); err != nil {
		t.Fatal(err)
	}
	ps, err := s.Projects()
	if err != nil || len(ps) != 1 || ps[0].ID != "p_mem" {
		t.Fatalf("Projects on :memory: store = %v, err=%v", ps, err)
	}
}

func explainPlan(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN " + query)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// TestSQLiteTempStoreAndTaskIndexes 守卫写入/只读连接池的 temp_store=MEMORY、tasks 排序与讨论索引及分批查询。
func TestSQLiteTempStoreAndTaskIndexes(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 校验主连接与只读连接池的 4 条并发连接均已开启 temp_store=2（MEMORY），避免排序临时表落盘。
	var ts int
	if err := s.db.QueryRow(`PRAGMA temp_store`).Scan(&ts); err != nil || ts != 2 {
		t.Fatalf("db PRAGMA temp_store = %d, err=%v, want 2", ts, err)
	}
	conns := make([]*sql.Conn, 4)
	for i := range conns {
		c, err := s.readDB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		if err := c.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&ts); err != nil || ts != 2 {
			t.Fatalf("readDB conn[%d] PRAGMA temp_store = %d, err=%v, want 2", i, ts, err)
		}
	}
	for _, c := range conns {
		c.Close()
	}

	// 校验高频 tasks 排序查询走 tasks_created_at 索引且不产生 USE TEMP B-TREE。
	for _, q := range []string{
		`SELECT ` + taskCols + ` FROM tasks ORDER BY created_at, rowid`,
		`SELECT id,title,coordinator,worker,status,discussion_id FROM tasks ORDER BY created_at, rowid`,
	} {
		plan := explainPlan(t, s.readDB, q)
		if !strings.Contains(plan, "USING INDEX tasks_created_at") || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("unexpected plan for %s:\n%s", q, plan)
		}
	}

	// 校验 DiscussionTerminalsContext 对 tasks 使用部分索引 tasks_discussion，不退化为全表扫描。
	discPlan := explainPlan(t, s.readDB, `
		SELECT t.worker, t.discussion_id, COALESCE(d.title, ''), COALESCE(m.name, '')
		FROM tasks t
		LEFT JOIN discussions d ON d.key = t.discussion_id
		LEFT JOIN disc_members m ON m.task_id = t.id AND m.discussion = t.discussion_id
		WHERE t.worker != '' AND t.discussion_id != ''`)
	if !strings.Contains(discPlan, "USING INDEX tasks_discussion") {
		t.Fatalf("DiscussionTerminals tasks branch should use tasks_discussion:\n%s", discPlan)
	}

	// 校验 TaskSummariesContext 排序与字段口径同 TasksContext 一致，且 ScheduleIDsByTasksContext 支持 >500 批查。
	now := time.Now().Truncate(time.Millisecond)
	proj := Project{ID: "p_1", Name: "demo", Path: "/tmp/demo", Kind: "folder", CreatedAt: now}
	if err := s.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	ws := Workspace{ID: "w_1", ProjectID: proj.ID, Name: "main", Path: "/tmp/demo", Kind: "main", CreatedAt: now}
	if err := s.AddWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSchedule(Schedule{
		ID: "sc_batch", Name: "Batch", ProjectID: proj.ID, WorkspaceID: ws.ID, WorkspaceMode: "existing",
		Expr: "0 9 * * *", Agent: "claude", Prompt: "check", Permission: BotPermReadOnly, TimeoutSec: 60, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{
		ID: "k_b", Title: "second", Spec: strings.Repeat("x", 1024), Coordinator: "t_c",
		WorkspaceID: ws.ID, Worker: "t_w2", Status: TaskDone, DiscussionID: "host/d_1", CreatedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{
		ID: "k_a", Title: "first", Spec: strings.Repeat("y", 1024),
		WorkspaceID: ws.ID, Worker: "t_w1", Status: TaskRunning, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	sums, err := s.TaskSummariesContext(ctx, TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 2 || sums[0].ID != "k_a" || sums[1].ID != "k_b" || sums[1].Coordinator != "t_c" || sums[1].DiscussionID != "host/d_1" {
		t.Fatalf("TaskSummariesContext = %+v", sums)
	}

	if _, err := s.AddScheduleRun(ScheduleRun{
		ID: "sr_1", ScheduleID: "sc_batch", TriggerKind: ScheduleTriggerManual,
		ScheduledAt: now, Status: ScheduleRunRunning, TaskID: "k_target_550", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 600)
	for i := range ids {
		ids[i] = fmt.Sprintf("k_dummy_%d", i)
	}
	ids[550] = "k_target_550"
	gotSched, err := s.ScheduleIDsByTasksContext(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if gotSched["k_target_550"] != "sc_batch" {
		t.Fatalf("ScheduleIDsByTasksContext batched lookup = %v, want sc_batch", gotSched)
	}
}
