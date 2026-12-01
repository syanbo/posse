package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestReorderProjects(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	for _, p := range []Project{
		{ID: "p_a", Name: "alpha", Path: "/tmp/a", Kind: "folder", CreatedAt: now},
		{ID: "p_b", Name: "Beta", Path: "/tmp/b", Kind: "folder", CreatedAt: now},
		{ID: "p_c", Name: "gamma", Path: "/tmp/c", Kind: "folder", CreatedAt: now},
	} {
		if err := s.AddProject(p); err != nil {
			t.Fatal(err)
		}
	}

	// 未排过序时按不区分大小写名称排
	ps, err := s.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 || ps[0].ID != "p_a" || ps[1].ID != "p_b" || ps[2].ID != "p_c" {
		t.Fatalf("initial order = %+v", ps)
	}

	// 重排（带重复与未知 ID，且漏掉 p_a 应自动续排在末尾）
	if err := s.ReorderProjects([]string{"p_c", "unknown", "p_c", "p_b"}); err != nil {
		t.Fatal(err)
	}
	ps, err = s.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 || ps[0].ID != "p_c" || ps[1].ID != "p_b" || ps[2].ID != "p_a" {
		t.Fatalf("reordered = %+v", ps)
	}
	if ps[0].SortOrder != 1 || ps[1].SortOrder != 2 || ps[2].SortOrder != 3 {
		t.Fatalf("sort orders = %d,%d,%d", ps[0].SortOrder, ps[1].SortOrder, ps[2].SortOrder)
	}

	// 新加项目 sort_order=0 排在已排项目后面
	if err := s.AddProject(Project{ID: "p_d", Name: "aaa", Path: "/tmp/d", Kind: "folder", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	ps, err = s.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 4 || ps[0].ID != "p_c" || ps[1].ID != "p_b" || ps[2].ID != "p_a" || ps[3].ID != "p_d" {
		t.Fatalf("after add = %+v", ps)
	}
}
