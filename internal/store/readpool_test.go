package store

import (
	"context"
	"errors"
	"path/filepath"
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
	if _, err := s.SaveRole(Role{Name: "Reviewer", Agent: "claude", Permission: RolePermReadOnly}); err != nil {
		t.Fatal(err)
	}
	disc := Discussion{Key: "host/d_1", Host: "host", LocalID: "d_1", Title: "Arch", ProjectID: proj.ID, WorkspaceID: ws.ID, CreatedAt: now}
	if _, err := s.CreateDiscussion(disc, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSchedule(Schedule{
		ID: "sc_1", Name: "Daily", ProjectID: proj.ID, WorkspaceID: ws.ID, WorkspaceMode: "existing",
		Expr: "0 9 * * *", Agent: "claude", Prompt: "check", Permission: RolePermReadOnly, TimeoutSec: 60, CreatedAt: now, UpdatedAt: now,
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
	if roles, err := s.RolesContext(qctx); err != nil || len(roles) != 1 {
		t.Fatalf("RolesContext while write tx open: len=%d err=%v", len(roles), err)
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
