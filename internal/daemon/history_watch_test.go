package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/history"
)

func TestHistoryPokeWhileFresh(t *testing.T) {
	d, _ := newTestDaemon(t)
	root := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: root}
	t.Cleanup(d.closeHistory)
	if d.refreshHistory(context.Background(), true, 10*time.Second) {
		t.Fatal("index timeout")
	}
	gen := d.historyGeneration()
	if gen == 0 {
		t.Fatal("generation not bumped")
	}
	d.pokeHistory()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if d.historyGeneration() > gen {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("poke did not reindex while the last run was still fresh")
}

func TestHistoryWatchStopsWhenPageCloses(t *testing.T) {
	d, _ := newTestDaemon(t)
	dir := t.TempDir()
	d.history.watchRoots = func() []string { return []string{dir} }
	t.Cleanup(d.closeHistory)
	d.noteHistoryPage()
	waitHistoryWatch(t, d, true)
	d.history.mu.Lock()
	d.history.pageUntil = time.Now().Add(-time.Second)
	d.history.mu.Unlock()
	waitHistoryWatch(t, d, false)
}

func TestHistoryPageFlagStartsWatch(t *testing.T) {
	d, _ := newTestDaemon(t)
	dir := t.TempDir()
	d.history.watchRoots = func() []string { return []string{dir} }
	t.Cleanup(d.closeHistory)
	raw, _ := json.Marshal(map[string]any{"history": true})
	res, err := d.status(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.(statusResult); !ok {
		t.Fatalf("status %T", res)
	}
	waitHistoryWatch(t, d, true)
	if _, err := d.status(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	d.history.mu.Lock()
	still := d.history.watchStop != nil
	d.history.mu.Unlock()
	if !still {
		t.Fatal("one status without the flag stopped the watch inside the grace period")
	}
}

func TestHistoryWatchIndexesWrite(t *testing.T) {
	d, _ := newTestDaemon(t)
	root := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: root}
	dir := filepath.Join(root, ".claude", "projects")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	d.history.watchRoots = func() []string { return []string{dir} }
	prev := historyWatchDebounce
	historyWatchDebounce = 50 * time.Millisecond
	t.Cleanup(func() { historyWatchDebounce = prev })
	t.Cleanup(d.closeHistory)
	d.noteHistoryPage()
	waitHistoryWatch(t, d, true)

	id := "11111111-1111-4111-8111-111111111111"
	path := filepath.Join(dir, "-work-shop", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","cwd":"/work/shop","sessionId":"` + id + `","timestamp":"2026-11-22T01:00:00Z","message":{"role":"user","content":"just written"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if d.historyGeneration() > 0 {
			idx, err := d.historyIndex()
			if err != nil {
				t.Fatal(err)
			}
			ss, err := idx.Sessions(context.Background(), history.ListOptions{Cwd: "/work/shop"})
			if err != nil {
				t.Fatal(err)
			}
			if len(ss) == 1 && ss[0].ID == id {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("watch did not index the new session (gen %d)", d.historyGeneration())
}

func TestHistoryRootsSignatureSymlinkAndCancel(t *testing.T) {
	realRoot := t.TempDir()
	linkParent := t.TempDir()
	linkRoot := filepath.Join(linkParent, "projects")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatal(err)
	}
	before, ok := historyRootsSignature(context.Background(), []string{linkRoot})
	if !ok {
		t.Fatal("initial signature canceled")
	}
	if err := os.WriteFile(filepath.Join(realRoot, "session.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, ok := historyRootsSignature(context.Background(), []string{linkRoot})
	if !ok {
		t.Fatal("second signature canceled")
	}
	if after == before {
		t.Fatal("symlinked root did not detect new jsonl file")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := historyRootsSignature(ctx, []string{linkRoot}); ok {
		t.Fatal("canceled context returned ok=true")
	}
}

func TestHistoryRootsSignaturePrunesLargeArtifacts(t *testing.T) {
	home := t.TempDir()
	brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	tx := filepath.Join(brain, "11111111-1111-4111-8111-111111111111", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(tx), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tx, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cursorProj := filepath.Join(home, ".cursor", "projects")
	curTx := filepath.Join(cursorProj, "p1", "agent-transcripts", "s1", "s1.jsonl")
	if err := os.MkdirAll(filepath.Dir(curTx), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(curTx, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	roots := []string{brain, cursorProj}
	s0, ok := historyRootsSignature(context.Background(), roots)
	if !ok {
		t.Fatal("initial signature failed")
	}
	// 无关的 steps/scratch 产物和 Cursor terminals 目录变动不应触发指纹变化。
	noise1 := filepath.Join(brain, "11111111-1111-4111-8111-111111111111", ".system_generated", "steps", "1", "output.json")
	noise2 := filepath.Join(cursorProj, "p1", "terminals", "t1.json")
	for _, p := range []string{noise1, noise2} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s1, ok := historyRootsSignature(context.Background(), roots)
	if !ok || s1 != s0 {
		t.Fatalf("noise changed signature: %v -> %v", s0, s1)
	}
	// 修改共享元数据或转录文件必须触发指纹变化。
	meta := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "conversation_metadata.json")
	if err := os.MkdirAll(filepath.Dir(meta), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, []byte(`{"conversations":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s2, ok := historyRootsSignature(context.Background(), roots)
	if !ok || s2 == s1 {
		t.Fatalf("metadata update did not change signature")
	}
	// 新增子会话文件和新会话目录必须触发指纹变化。
	sub := filepath.Join(cursorProj, "p1", "agent-transcripts", "s1", "subagents", "sub1.jsonl")
	if err := os.MkdirAll(filepath.Dir(sub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sub, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s3, ok := historyRootsSignature(context.Background(), roots)
	if !ok || s3 == s2 {
		t.Fatalf("subagent transcript did not change signature")
	}
	newBrainTx := filepath.Join(brain, "22222222-2222-4222-8222-222222222222", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(newBrainTx), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBrainTx, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s4, ok := historyRootsSignature(context.Background(), roots)
	if !ok || s4 == s3 {
		t.Fatalf("new brain session did not change signature")
	}
}

func TestHistoryListStaleOKNonBlocking(t *testing.T) {
	d, _ := newTestDaemon(t)
	root := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: root}
	t.Cleanup(d.closeHistory)
	// 放一个阻塞中的 running 通道模拟慢索引，staleOk 必须立即返回而不等 historyWait。
	blocked := make(chan struct{})
	d.history.mu.Lock()
	d.history.running = blocked
	d.history.mu.Unlock()
	t.Cleanup(func() {
		d.history.mu.Lock()
		if d.history.running == blocked {
			d.history.running = nil
		}
		d.history.mu.Unlock()
		close(blocked)
	})
	raw, _ := json.Marshal(map[string]any{"staleOk": true})
	start := time.Now()
	res, err := d.historyList(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if dt := time.Since(start); dt > 500*time.Millisecond {
		t.Fatalf("staleOk historyList blocked for %v", dt)
	}
	got, ok := res.(historyListResult)
	if !ok || !got.Status.Indexing {
		t.Fatalf("result = %#v, want Indexing=true", res)
	}
}

func waitHistoryWatch(t *testing.T, d *Daemon, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d.history.mu.Lock()
		on := d.history.watchStop != nil
		d.history.mu.Unlock()
		if on == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("watch running = %v, want %v", !want, want)
}
