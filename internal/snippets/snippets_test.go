package snippets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"posse/locales"
)

func TestLoadV1CompatibilityAndNormalizeOrder(t *testing.T) {
	home := t.TempDir()
	l := locales.In("zh-Hans")

	// 旧版 v1 JSON 无 pinned / rev 字段，应无损读取且 rev=1
	v1 := `{"version":1,"items":[{"id":"a","title":"A","text":"hello"},{"id":"b","text":"world"}]}`
	if err := os.WriteFile(filepath.Join(home, FileName), []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	items, rev, fromDefault, err := LoadDetail(home, l)
	if err != nil {
		t.Fatalf("LoadDetail v1: %v", err)
	}
	if fromDefault || rev != 1 || len(items) != 2 {
		t.Fatalf("got items=%+v rev=%d fromDefault=%v", items, rev, fromDefault)
	}
	if items[0].ID != "a" || items[0].Pinned || items[1].ID != "b" {
		t.Fatalf("unexpected v1 items: %+v", items)
	}

	// 置顶 b 后保存为 v2，重载后 b 应排在 a 前面
	next, updated, err := Upsert(items, false, "b", "B", "world", true)
	if err != nil {
		t.Fatalf("Upsert pin: %v", err)
	}
	if !updated.Pinned || next[0].ID != "b" || next[1].ID != "a" {
		t.Fatalf("expected pinned b first, got %+v", next)
	}
	if err := Save(home, 2, next); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, rev2, fromDefault2, err := LoadDetail(home, l)
	if err != nil {
		t.Fatalf("LoadDetail v2: %v", err)
	}
	if fromDefault2 || rev2 != 2 || len(reloaded) != 2 || reloaded[0].ID != "b" || !reloaded[0].Pinned {
		t.Fatalf("reloaded=%+v rev=%d fromDefault=%v", reloaded, rev2, fromDefault2)
	}
}

func TestUpsertRejectsMissingIDAfterPersist(t *testing.T) {
	items := []Item{{ID: "a", Title: "A", Text: "one"}}
	if _, _, err := Upsert(items, false, "deleted_id", "X", "body", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing persisted id, got %v", err)
	}
	if _, _, err := Upsert(items, false, "", "Empty", "   ", false); !errors.Is(err, ErrEmptyText) {
		t.Fatalf("expected ErrEmptyText, got %v", err)
	}
}

func TestMoveAndReorderPreservePinnedInvariant(t *testing.T) {
	items := []Item{
		{ID: "p1", Text: "p1", Pinned: true},
		{ID: "p2", Text: "p2", Pinned: true},
		{ID: "n1", Text: "n1", Pinned: false},
		{ID: "n2", Text: "n2", Pinned: false},
	}

	// 组内上移有效，跨组移动拒绝
	moved, ok := Move(items, "p2", -1)
	if !ok || moved[0].ID != "p2" || moved[1].ID != "p1" {
		t.Fatalf("move p2 up failed: ok=%v items=%+v", ok, moved)
	}
	if _, ok := Move(items, "n1", -1); ok {
		t.Fatal("move n1 across pinned boundary should fail")
	}

	// Reorder 支持并发新增条目保留在分组首位且不打乱 pinned 组在前
	reordered := Reorder(items, []string{"n2", "p2", "p1"}, nil, false)
	want := []string{"p2", "p1", "n1", "n2"}
	for i, id := range want {
		if reordered[i].ID != id {
			t.Fatalf("reordered[%d] = %s, want %s (full=%+v)", i, reordered[i].ID, id, reordered)
		}
	}

	// 跨组拖拽传 pinnedIDs 可原子更新置顶态
	crossed := Reorder(items, []string{"n2", "p1", "p2", "n1"}, []string{"n2", "p1"}, true)
	if crossed[0].ID != "n2" || !crossed[0].Pinned || crossed[2].ID != "p2" || crossed[2].Pinned {
		t.Fatalf("cross-group reorder failed: %+v", crossed)
	}
}

func TestCorruptBackupAndEmptyNoResurrect(t *testing.T) {
	home := t.TempDir()
	l := locales.In("en")

	bad := "{broken"
	if err := os.WriteFile(filepath.Join(home, FileName), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := LoadDetail(home, l); err == nil {
		t.Fatal("expected parse error for corrupt file")
	}
	if err := BackupCorrupt(home); err != nil {
		t.Fatalf("BackupCorrupt: %v", err)
	}
	bak, err := os.ReadFile(filepath.Join(home, BackupFileName))
	if err != nil || string(bak) != bad {
		t.Fatalf("backup = %q err=%v", string(bak), err)
	}

	// 清空落盘后不复活默认项
	if err := Save(home, 3, nil); err != nil {
		t.Fatalf("Save empty: %v", err)
	}
	got, rev, fromDefault, err := LoadDetail(home, l)
	if err != nil || fromDefault || rev != 3 || len(got) != 0 {
		t.Fatalf("empty reload got=%+v rev=%d fromDefault=%v err=%v", got, rev, fromDefault, err)
	}
}
