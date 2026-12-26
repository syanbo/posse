package history

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseSinceAndSinceBranchFilters(t *testing.T) {
	ref := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		raw  string
		want time.Time
	}{
		{"", time.Time{}},
		{"12h", ref.Add(-12 * time.Hour)},
		{"7d", ref.Add(-7 * 24 * time.Hour)},
		{"2w", ref.Add(-14 * 24 * time.Hour)},
		{"2026-12-20", time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)},
		{"2026-12-21T10:30:00Z", time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)},
	} {
		got, err := ParseSince(tc.raw, ref)
		if err != nil {
			t.Fatalf("ParseSince(%q): %v", tc.raw, err)
		}
		if !got.Equal(tc.want) {
			t.Fatalf("ParseSince(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	for _, bad := range []string{"0d", "-3d", "0h", "-10m", "not-a-date", "2026/12/20"} {
		if _, err := ParseSince(bad, ref); err == nil {
			t.Errorf("ParseSince(%q) expected error, got nil", bad)
		}
	}

	// 验证 --since 与 --branch 对单文件会话及 Codex 分段会话（旧段命中词、新段更新时间达标）的过滤准确性
	home := t.TempDir()
	oldClaude := "11111111-aaaa-4111-8111-111111111111"
	newClaude := "22222222-bbbb-4222-8222-222222222222"
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-posse", oldClaude+".jsonl"),
		`{"type":"user","cwd":"/work/posse","gitBranch":"legacy-v1","sessionId":"`+oldClaude+`","timestamp":"2026-11-15T10:00:00Z","message":{"role":"user","content":"legacy migrationkeyword old_col"}}`,
	)
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-posse", newClaude+".jsonl"),
		`{"type":"user","cwd":"/work/posse","gitBranch":"feat-scent","sessionId":"`+newClaude+`","timestamp":"2026-12-25T10:00:00Z","message":{"role":"user","content":"updated migrationkeyword new_col"}}`,
	)

	day1 := filepath.Join(home, ".codex", "sessions", "2026", "11", "10")
	day2 := filepath.Join(home, ".codex", "sessions", "2026", "12", "26")
	cxMeta := func(ts, br, extra string) string {
		return `{"timestamp":"` + ts + `","type":"session_meta","payload":{"id":"cx_span","cwd":"/work/posse","git":{"branch":"` + br + `"},"timestamp":"` + ts + `","source":"cli","thread_source":"user","history_mode":"paginated"` + extra + `}}`
	}
	cxMsg := func(ts, kind, text string) string {
		return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"item_completed","item":{"type":"` + kind + `","content":[{"type":"text","text":"` + text + `"}]}}}`
	}
	writeFile(t, filepath.Join(day1, "rollout-2026-11-10T09-00-00-cx_span.jsonl"),
		cxMeta("2026-11-10T09:00:00Z", "feat-scent", ""),
		cxMsg("2026-11-10T09:00:01Z", "UserMessage", "part1 migrationkeyword in november"),
	)
	writeFile(t, filepath.Join(day2, "rollout-2026-12-26T09-00-00-cx_span_p2.jsonl"),
		cxMeta("2026-12-26T09:00:00Z", "feat-scent", `,"history_base":{"thread_id":"cx_span","end_ordinal_exclusive":2}`),
		cxMsg("2026-12-26T09:00:01Z", "AgentMessage", "part2 followup today"),
	)
	// 另造一个 11 月有消息、12-26 仅有空 session_meta（messages=0）的 Codex 会话：不应因空续写段混入 --since 7d
	writeFile(t, filepath.Join(day1, "rollout-2026-11-10T08-00-00-cx_empty_tail.jsonl"),
		`{"timestamp":"2026-11-10T08:00:00Z","type":"session_meta","payload":{"id":"cx_empty_tail","cwd":"/work/posse","git":{"branch":"old-br"},"timestamp":"2026-11-10T08:00:00Z","source":"cli","thread_source":"user","history_mode":"paginated"}}`,
		cxMsg("2026-11-10T08:00:01Z", "UserMessage", "stale migrationkeyword before empty tail"),
	)
	writeFile(t, filepath.Join(day2, "rollout-2026-12-26T10-00-00-cx_empty_tail_p2.jsonl"),
		`{"timestamp":"2026-12-26T10:00:00Z","type":"session_meta","payload":{"id":"cx_empty_tail","cwd":"/work/posse","git":{"branch":"feat-scent"},"timestamp":"2026-12-26T10:00:00Z","source":"cli","thread_source":"user","history_mode":"paginated","history_base":{"thread_id":"cx_empty_tail","end_ordinal_exclusive":2}}}`,
	)

	x := openIndex(t)
	update(t, x, home)
	ctx := context.Background()

	since7d, _ := ParseSince("7d", ref)
	// --since 7d：剔除 11 月的 oldClaude，但保留最新段在 12-26 的 Codex 跨月会话（即使关键词在 11 月首段）
	hits := search(t, x, "migrationkeyword", SearchOptions{
		ListOptions: ListOptions{Since: since7d},
		Now:         ref,
	})
	if len(hits) != 2 {
		t.Fatalf("since 7d hits = %v, want [cx_span, %s]", ids(hits), newClaude)
	}
	for _, h := range hits {
		if h.ID == oldClaude {
			t.Fatalf("old session %s must be excluded by --since 7d", oldClaude)
		}
	}

	// --branch feat-scent：仅命中 feat-scent 分支的两个会话
	branchSessions, err := x.Sessions(ctx, ListOptions{Branch: "feat-scent"})
	if err != nil || len(branchSessions) != 2 {
		t.Fatalf("Sessions(Branch=feat-scent) = %+v, err=%v; want 2", branchSessions, err)
	}
}

func TestSearchRecencyDecayVsLexicalPrecision(t *testing.T) {
	home := t.TempDir()
	ref := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)

	// 场景 A（CL-Bench 迁移复现）：28 天前的旧会话提到 schema_price 2 次，昨天迁移后的新会话提到 1 次 -> 新会话必须排第 1
	oldSchema := "aaaaaaaa-0001-4000-8000-000000000001"
	newSchema := "aaaaaaaa-0002-4000-8000-000000000002"
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-cl", oldSchema+".jsonl"),
		`{"type":"user","cwd":"/work/cl","sessionId":"`+oldSchema+`","timestamp":"2026-11-28T10:00:00Z","message":{"role":"user","content":"query schema_price from prc_usd"}}`,
		`{"type":"assistant","timestamp":"2026-11-28T10:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"verified schema_price uses prc_usd"}]}}`,
	)
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-cl", newSchema+".jsonl"),
		`{"type":"user","cwd":"/work/cl","sessionId":"`+newSchema+`","timestamp":"2026-12-25T15:00:00Z","message":{"role":"user","content":"migrated schema_price to prc_v2 cents"}}`,
	)

	// 场景 B（跨月精确冷门事实保真）：120 天前的会话精确匹配多词 + 标题，不因时间衰减被弱相关新会话反转
	oldExact := "bbbbbbbb-0001-4000-8000-000000000001"
	newWeak := "bbbbbbbb-0002-4000-8000-000000000002"
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-cl", oldExact+".jsonl"),
		`{"type":"user","cwd":"/work/cl","sessionId":"`+oldExact+`","timestamp":"2026-08-28T09:00:00Z","message":{"role":"user","content":"bluebottle_latte alfama_tram early_pickup rule"}}`,
		`{"type":"assistant","timestamp":"2026-08-28T09:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"saved bluebottle_latte alfama_tram early_pickup preference"}]}}`,
		`{"type":"ai-title","aiTitle":"bluebottle_latte alfama_tram early_pickup","sessionId":"`+oldExact+`"}`,
	)
	padding := strings.Repeat("filler words unrelated to coffee ", 80)
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-cl", newWeak+".jsonl"),
		`{"type":"user","cwd":"/work/cl","sessionId":"`+newWeak+`","timestamp":"2026-12-26T17:00:00Z","message":{"role":"user","content":"`+padding+`bluebottle_latte alfama_tram early_pickup"}}`,
	)

	// 场景 C（防陈旧浅标题压死近期深度讨论）：30 天前仅标题和 1 句顺带提及 widgetcore，今天 20 条深度排查 widgetcore -> 今天排第 1
	staleTitle := "cccccccc-0001-4000-8000-000000000001"
	freshDeep := "cccccccc-0002-4000-8000-000000000002"
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-cl", staleTitle+".jsonl"),
		`{"type":"user","cwd":"/work/cl","sessionId":"`+staleTitle+`","timestamp":"2026-11-26T09:00:00Z","message":{"role":"user","content":"briefly touch widgetcore once `+padding+`"}}`,
		`{"type":"ai-title","aiTitle":"widgetcore note","sessionId":"`+staleTitle+`"}`,
	)
	var deepLines []string
	for i := 0; i < 20; i++ {
		ts := fmt.Sprintf("2026-12-26T16:%02d:00Z", i)
		if i == 0 {
			deepLines = append(deepLines, `{"type":"user","cwd":"/work/cl","sessionId":"`+freshDeep+`","timestamp":"`+ts+`","message":{"role":"user","content":"widgetcore root cause widgetcore fix"}}`)
		} else {
			deepLines = append(deepLines, `{"type":"user","timestamp":"`+ts+`","message":{"role":"user","content":"widgetcore verification step"}}`)
		}
	}
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-cl", freshDeep+".jsonl"), deepLines...)

	x := openIndex(t)
	update(t, x, home)

	hitsA := search(t, x, "schema_price", SearchOptions{Now: ref})
	if len(hitsA) != 2 || hitsA[0].ID != newSchema {
		t.Fatalf("Case A (post-migration recency): got %v, want %s first", ids(hitsA), newSchema)
	}

	hitsB := search(t, x, "bluebottle_latte alfama_tram early_pickup", SearchOptions{Now: ref})
	if len(hitsB) != 2 || hitsB[0].ID != oldExact {
		t.Fatalf("Case B (strong lexical needle preservation): got %v, want %s first", ids(hitsB), oldExact)
	}

	hitsC := search(t, x, "widgetcore", SearchOptions{Now: ref})
	if len(hitsC) != 2 || hitsC[0].ID != freshDeep {
		t.Fatalf("Case C (stale shallow title vs fresh deep session): got %v, want %s first", ids(hitsC), freshDeep)
	}
}
