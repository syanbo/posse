package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"posse/internal/history"
	"posse/internal/rpc"
)

func seedPagingHistoryDB(t *testing.T, dbPath string, seedFn func(db *sql.DB)) {
	t.Helper()
	idx, err := history.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	idx.Close()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedFn(db)
}

func insertSessionRow(t *testing.T, db *sql.DB, agentName, sid, path, title, cwd string, createdMS, updatedMS int64, messages int, parent, state string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO sessions(agent, session_id, path, title, first_prompt, cwd, branch, created_at, updated_at, messages, parent, state)
		VALUES (?, ?, ?, ?, '', ?, '', ?, ?, ?, ?, ?)`,
		agentName, sid, path, title, cwd, createdMS, updatedMS, messages, parent, state)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestCompactSessionPreviewRules(t *testing.T) {
	// 1) LastMsg 为空、PrevMsg 非空时应晋升 PrevMsg 为 LastMsg，不丢失预览
	s1 := history.Session{
		Agent:     "claude",
		ID:        "s1",
		CreatedAt: time.Now(),
		LastMsg:   &history.PreviewLine{Role: "assistant", Text: "   \n\t  "},
		PrevMsg:   &history.PreviewLine{Role: "user", Text: "  兜底   上一句  "},
	}
	history.CompactSessionPreview(&s1)
	if !s1.CreatedAt.IsZero() {
		t.Fatalf("expected CreatedAt cleared, got %v", s1.CreatedAt)
	}
	if s1.LastMsg == nil || s1.LastMsg.Text != "兜底 上一句" || s1.LastMsg.Role != "user" {
		t.Fatalf("expected PrevMsg promoted to LastMsg, got %+v", s1.LastMsg)
	}
	if s1.PrevMsg != nil {
		t.Fatalf("expected PrevMsg nil after promotion, got %+v", s1.PrevMsg)
	}

	// 2) LastMsg 短（weight <= 24）保留 PrevMsg 并截断到 120 rune
	longPrev := strings.Repeat("甲", 150)
	s2 := history.Session{
		Agent:   "claude",
		ID:      "s2",
		LastMsg: &history.PreviewLine{Role: "assistant", Text: "已合入"},
		PrevMsg: &history.PreviewLine{Role: "user", Text: longPrev},
		Children: []history.Session{{
			Agent:   "claude",
			ID:      "c1",
			LastMsg: &history.PreviewLine{Role: "assistant", Text: strings.Repeat("a", 150)},
			PrevMsg: &history.PreviewLine{Role: "user", Text: "should drop"},
		}},
	}
	origKids := s2.Children
	history.CompactSessionPreview(&s2)
	if s2.PrevMsg == nil || len([]rune(s2.PrevMsg.Text)) != 120 {
		t.Fatalf("expected PrevMsg kept & truncated to 120 runes, got %+v", s2.PrevMsg)
	}
	if len([]rune(s2.Children[0].LastMsg.Text)) != 120 || s2.Children[0].PrevMsg != nil {
		t.Fatalf("unexpected compacted child: %+v", s2.Children[0])
	}
	// 原 Children 切片未被原地污染
	if origKids[0].PrevMsg == nil {
		t.Fatal("CompactSessionPreview mutated original Children slice")
	}
}

func TestHistoryListCursorPagingBucketsFoldersAndValidation(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.history.lastRun = time.Now() // 跳过后台真实磁盘索引刷新
	t.Cleanup(d.closeHistory)

	t0 := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC).UnixMilli()
	t1 := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	t2 := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).UnixMilli()
	t3 := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC).UnixMilli()
	bounds := []int64{t0, t1, t2, t3}

	longState := `{"model":"claude-opus-5-5","effort":"high","lastMsg":{"role":"assistant","text":"` + strings.Repeat("很长的一段回复内容", 25) + `"},"prevMsg":{"role":"user","text":"前面的问题"}}`
	shortState := `{"lastMsg":{"role":"assistant","text":"好的"},"prevMsg":{"role":"user","text":"合并分支"}}`

	seedPagingHistoryDB(t, HistoryDBPath(d.cfg.Home), func(db *sql.DB) {
		// 桶 0（今天）：两条同毫秒并列，检验确定性排序与游标不丢不重
		sameMS := t0 + 3600_000
		insertSessionRow(t, db, "codex", "cx-tie", "/p/cx-tie-1.jsonl", "Codex part1", "/repo/a", sameMS-1000, sameMS-500, 2, "", shortState)
		insertSessionRow(t, db, "codex", "cx-tie", "/p/cx-tie-2.jsonl", "Codex part2", "/repo/a", sameMS-500, sameMS, 3, "", shortState)
		insertSessionRow(t, db, "claude", "cl-tie", "/p/cl-tie.jsonl", "Claude tie", "/repo/a", sameMS-1000, sameMS, 4, "", longState)

		// 桶 1（昨天）：父会话在 /repo/b（旧），子会话在 /repo/sub（昨天），整棵树跟子会话入桶 1，且顶层 cwd 归 /repo/b
		insertSessionRow(t, db, "claude", "parent-b", "/p/parent-b.jsonl", "Parent B", "/repo/b", t3-1000, t3-1000, 2, "", longState)
		insertSessionRow(t, db, "claude", "child-b", "/p/child-b.jsonl", "Child B", "/repo/sub", t1+1000, t1+2000, 2, "parent-b", shortState)

		// 桶 2（最近 7 天）
		insertSessionRow(t, db, "grok", "g-7d", "/p/g-7d.jsonl", "Grok 7d", "/repo/a", t2+1000, t2+2000, 2, "", longState)

		// 桶 3（最近 30 天）
		insertSessionRow(t, db, "opencode", "oc-30d", "/p/oc-30d.jsonl", "OpenCode 30d", "", t3+1000, t3+2000, 2, "", longState)

		// 桶 4（1 个月前 + updated_at == 0 零值会话）
		insertSessionRow(t, db, "antigravity", "agy-old", "/p/agy-old.jsonl", "Old Agy", "/repo/old", t3-86400_000, t3-86400_000, 2, "", longState)
		insertSessionRow(t, db, "antigravity", "agy-zero", "/p/agy-zero.jsonl", "Zero Time", "", 0, 0, 1, "", "")
	})

	ctx := context.Background()
	callList := func(params map[string]any) (historyListResult, error) {
		raw, _ := json.Marshal(params)
		out, err := d.historyList(ctx, raw)
		if err != nil {
			return historyListResult{}, err
		}
		return out.(historyListResult), nil
	}

	// 1) 全量游标分页（limit=2）走完所有 7 棵顶层树，零重复、零漏条，且零值时间在最后
	var collected []history.Session
	cursor := ""
	pages := 0
	for {
		params := map[string]any{
			"limit":          2,
			"staleOk":        true,
			"compactPreview": true,
		}
		if pages == 0 {
			params["timeBounds"] = bounds
			params["includeFolders"] = true
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		res, err := callList(params)
		if err != nil {
			t.Fatalf("page %d failed: %v", pages, err)
		}
		if pages == 0 {
			// 5 桶计数：今天 2（cl-tie, cx-tie）、昨天 1（parent-b）、7天 1（g-7d）、30天 1（oc-30d）、1个月前 2（agy-old, agy-zero）
			wantCounts := []int{2, 1, 1, 1, 2}
			if fmt.Sprint(res.TimeCounts) != fmt.Sprint(wantCounts) {
				t.Fatalf("timeCounts = %v, want %v", res.TimeCounts, wantCounts)
			}
			if res.Total != 7 {
				t.Fatalf("total = %d, want 7", res.Total)
			}
			if len(res.Folders) != 4 {
				t.Fatalf("folders = %+v, want 4 distinct root cwds", res.Folders)
			}
			// 确定性排序：/repo/a 最新
			if res.Folders[0].Cwd != "/repo/a" || res.Folders[0].Count != 3 {
				t.Fatalf("first folder = %+v, want /repo/a count=3", res.Folders[0])
			}
		}
		collected = append(collected, res.Sessions...)
		pages++
		if !res.HasMore {
			if res.NextCursor != "" {
				t.Fatalf("expected empty nextCursor when hasMore=false, got %q", res.NextCursor)
			}
			break
		}
		if res.NextCursor == "" || pages > 10 {
			t.Fatalf("invalid pagination progression: pages=%d cursor=%q", pages, res.NextCursor)
		}
		cursor = res.NextCursor
	}
	if len(collected) != 7 {
		t.Fatalf("collected %d sessions, want 7", len(collected))
	}
	// 同毫秒 claude < codex，最后一条必须是零值时间 agy-zero
	if collected[0].ID != "cl-tie" || collected[1].ID != "cx-tie" || collected[6].ID != "agy-zero" {
		t.Fatalf("unexpected order: [0]=%s [1]=%s [6]=%s", collected[0].ID, collected[1].ID, collected[6].ID)
	}
	// compactPreview 生效：cl-tie 长回复删掉 PrevMsg；cx-tie 短回复保留 PrevMsg；均省略 CreatedAt
	if collected[0].PrevMsg != nil || !collected[0].CreatedAt.IsZero() {
		t.Fatalf("expected cl-tie compacted, got prev=%+v created=%v", collected[0].PrevMsg, collected[0].CreatedAt)
	}
	if collected[1].PrevMsg == nil || collected[1].PrevMsg.Text != "合并分支" {
		t.Fatalf("expected cx-tie PrevMsg kept, got %+v", collected[1].PrevMsg)
	}

	// 2) 直接按时间窗拉取桶 4（beforeMs = t3, afterMs = 0），必须包含零值时间 agy-zero
	bucket4, err := callList(map[string]any{"beforeMs": t3, "limit": 10, "staleOk": true})
	if err != nil {
		t.Fatal(err)
	}
	if bucket4.Total != 2 || len(bucket4.Sessions) != 2 || bucket4.Sessions[0].ID != "agy-old" || bucket4.Sessions[1].ID != "agy-zero" {
		t.Fatalf("bucket4 = %+v", bucket4.Sessions)
	}

	// 3) exactCwds 支持空字符串拉取未知目录组，且父子跨目录（/repo/b + 子 /repo/sub）不拆树
	unknownGroup, err := callList(map[string]any{"exactCwds": []string{""}, "limit": 10, "staleOk": true})
	if err != nil {
		t.Fatal(err)
	}
	if unknownGroup.Total != 2 || len(unknownGroup.Sessions) != 2 {
		t.Fatalf("unknown cwd group = %+v, want 2", unknownGroup.Sessions)
	}
	bGroup, err := callList(map[string]any{"exactCwds": []string{"/repo/b"}, "limit": 10, "staleOk": true})
	if err != nil {
		t.Fatal(err)
	}
	if bGroup.Total != 1 || len(bGroup.Sessions) != 1 || len(bGroup.Sessions[0].Children) != 1 {
		t.Fatalf("parent-child cross-cwd group broken: %+v", bGroup.Sessions)
	}

	// 4) exactCwds 支持 300 项草稿目录；同时校验空数组 []、与 cwd 互斥、非法 cursor/timeBounds 返回 bad_request
	many := make([]string, 300)
	for i := range many {
		many[i] = fmt.Sprintf("/drafts/c-%d", i)
	}
	many[0] = "/repo/a"
	manyRes, err := callList(map[string]any{"exactCwds": many, "limit": 10, "staleOk": true})
	if err != nil || manyRes.Total != 3 {
		t.Fatalf("300 exactCwds failed: res=%+v err=%v", manyRes.Total, err)
	}

	for name, badParams := range map[string]map[string]any{
		"empty_exactCwds":   {"exactCwds": []string{}},
		"cwd_and_exactCwds": {"cwd": "/repo/a", "exactCwds": []string{"/repo/a"}},
		"bad_cursor":        {"cursor": "not-valid-cursor"},
		"bad_timeBounds":    {"timeBounds": []int64{100, 200, 300, 400}},
		"bad_window":        {"afterMs": t0, "beforeMs": t1},
	} {
		_, err := callList(badParams)
		var re *rpc.Error
		if err == nil || !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("%s: got err=%v, want bad_request", name, err)
		}
	}
}

func TestHistorySearchCompactPreviewPreservesSnippet(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.history.lastRun = time.Now()
	t.Cleanup(d.closeHistory)

	longState := `{"lastMsg":{"role":"assistant","text":"` + strings.Repeat("很长的一段回复内容", 25) + `"},"prevMsg":{"role":"user","text":"前面的问题"}}`
	nowMS := time.Now().UnixMilli()
	seedPagingHistoryDB(t, HistoryDBPath(d.cfg.Home), func(db *sql.DB) {
		sid := insertSessionRow(t, db, "claude", "s-hit", "/p/s-hit.jsonl", "Search Target", "/repo/a", nowMS, nowMS, 1, "", longState)
		res, err := db.Exec(`INSERT INTO messages(session, seq, role, at, text) VALUES (?, 1, 'user', ?, 'hello needlekeyword world')`, sid, nowMS)
		if err != nil {
			t.Fatal(err)
		}
		mid, _ := res.LastInsertId()
		if _, err := db.Exec(`INSERT INTO messages_fts(rowid, user, assistant, tool) VALUES (?, 'hello needlekeyword world', '', '')`, mid); err != nil {
			t.Fatal(err)
		}
	})

	raw, _ := json.Marshal(map[string]any{"query": "needlekeyword", "compactPreview": true, "staleOk": true})
	out, err := d.historySearch(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	res := out.(historySearchResult)
	if len(res.Hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(res.Hits))
	}
	h := res.Hits[0]
	if !strings.Contains(h.Snippet, "needlekeyword") || len(h.Spans) == 0 {
		t.Fatalf("snippet/spans damaged: snippet=%q spans=%+v", h.Snippet, h.Spans)
	}
	if h.PrevMsg != nil || !h.CreatedAt.IsZero() || len([]rune(h.LastMsg.Text)) != 120 {
		t.Fatalf("search compactPreview not applied: prev=%+v created=%v lastLen=%d", h.PrevMsg, h.CreatedAt, len([]rune(h.LastMsg.Text)))
	}
}

func TestLatestMSAndCursorIgnoreNegativeTimestamps(t *testing.T) {
	negTime := time.Date(1969, 12, 31, 23, 0, 0, 0, time.UTC)
	s := history.Session{Agent: "claude", ID: "pre-epoch", Path: "/p/pre.jsonl", UpdatedAt: negTime}
	if got := history.LatestMS(s); got != 0 {
		t.Fatalf("LatestMS(1969) = %d, want 0", got)
	}
	cur := encodeHistoryCursor(s)
	dec, err := decodeHistoryCursor(cur)
	if err != nil {
		t.Fatalf("decodeHistoryCursor rejected pre-epoch session cursor: %v", err)
	}
	if dec.LatestMS != 0 {
		t.Fatalf("decoded LatestMS = %d, want 0", dec.LatestMS)
	}
}
