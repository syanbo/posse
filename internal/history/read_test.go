package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func intPtr(v int) *int { return &v }

// TC-01: 验证 --around 与 --from/--to 角色白名单过滤（始终排除 reasoning）、保留跳号与非法参数校验。
func TestReadRoleFilterAndValidation(t *testing.T) {
	home := t.TempDir()
	sid := "11111111-1111-4111-8111-111111111111"
	claudeFile := filepath.Join(home, ".claude", "projects", "-work-read", sid+".jsonl")
	// 构造 8 条入库消息：
	// 0:user, 1:reasoning, 2:assistant, 3:tool(use), 4:tool(result), 5:reasoning, 6:assistant, 7:user
	writeFile(t, claudeFile,
		`{"type":"user","cwd":"/work/read","sessionId":"`+sid+`","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"msg0 user start"}}`,
		`{"type":"assistant","timestamp":"2026-12-01T10:00:01Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"msg1 hidden reasoning"},{"type":"text","text":"msg2 assistant check"},{"type":"tool_use","name":"Bash","input":{"command":"echo ECONNRESET"}}]}}`,
		`{"type":"user","timestamp":"2026-12-01T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","content":"msg4 tool output ECONNRESET"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-01T10:00:03Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"msg5 second reasoning"},{"type":"text","text":"msg6 assistant conclusion"}]}}`,
		`{"type":"user","timestamp":"2026-12-01T10:00:04Z","message":{"role":"user","content":"msg7 user confirm"}}`,
	)

	x := openIndex(t)
	update(t, x, home)
	ctx := context.Background()

	s, err := x.Find(ctx, sid)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if s.Messages != 8 {
		t.Fatalf("s.Messages = %d, want 8", s.Messages)
	}

	// 1. 默认不带 --tools：--around 2 --before 1 --after 2 只返回 user/assistant [0, 2, 6, 7]，保留原始 seq 跳号
	got, err := x.Read(ctx, s, ReadOptions{Around: intPtr(2), Before: 1, After: 2})
	if err != nil {
		t.Fatalf("Read around 2: %v", err)
	}
	if got.Total != 8 || got.AnchorHidden || got.Truncated {
		t.Fatalf("unexpected meta: %+v", got)
	}
	var seqs []int
	for _, m := range got.Messages {
		if m.Role == "reasoning" || m.Role == "tool" {
			t.Fatalf("unexpected role %q in default read: %+v", m.Role, m)
		}
		seqs = append(seqs, m.Seq)
	}
	if !reflect.DeepEqual(seqs, []int{0, 2, 6, 7}) {
		t.Fatalf("around seqs = %v, want [0 2 6 7]", seqs)
	}

	// 2. 带 --tools 读 --from 0 --to 6：返回 [0, 2, 3, 4, 6]，仍排除 1 和 5 (reasoning)
	withTools, err := x.Read(ctx, s, ReadOptions{From: intPtr(0), To: intPtr(6), Tools: true})
	if err != nil {
		t.Fatalf("Read range with tools: %v", err)
	}
	var toolSeqs []int
	for _, m := range withTools.Messages {
		if m.Role == "reasoning" {
			t.Fatalf("reasoning leaked into Read: %+v", m)
		}
		toolSeqs = append(toolSeqs, m.Seq)
	}
	if !reflect.DeepEqual(toolSeqs, []int{0, 2, 3, 4, 6}) {
		t.Fatalf("range with tools seqs = %v, want [0 2 3 4 6]", toolSeqs)
	}

	// 3. 参数互斥、负值、反向区间与越界错误校验
	badOpts := []ReadOptions{
		{},
		{Around: intPtr(2), From: intPtr(0), To: intPtr(3)},
		{Around: intPtr(-1), Before: 1, After: 1},
		{Around: intPtr(2), Before: -1, After: 1},
		{Around: intPtr(8), Before: 1, After: 1},
		{From: intPtr(0)},
		{From: intPtr(5), To: intPtr(2)},
		{From: intPtr(-1), To: intPtr(2)},
		{From: intPtr(8), To: intPtr(10)},
	}
	for i, bo := range badOpts {
		if _, err := x.Read(ctx, s, bo); !errors.Is(err, ErrInvalidRange) {
			t.Errorf("case %d (%+v): err = %v, want ErrInvalidRange", i, bo, err)
		}
	}
}

// TC-02: 验证命中 tool 隐藏锚点时不报错并返回两侧可见对话 + anchorHidden=true，以及纯标题命中 --from 0 --to 5 收敛。
func TestReadHiddenToolAnchorAndTitleHit(t *testing.T) {
	home := t.TempDir()
	sid1 := "22222222-2222-4222-8222-222222222222"
	sid2 := "33333333-3333-4333-8333-333333333333"
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-read", sid1+".jsonl"),
		`{"type":"user","cwd":"/work/read","sessionId":"`+sid1+`","timestamp":"2026-12-02T10:00:00Z","message":{"role":"user","content":"排查断线"}}`,
		`{"type":"assistant","timestamp":"2026-12-02T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"先跑一下压测脚本"},{"type":"tool_use","name":"Bash","input":{"command":"./run.sh"}}]}}`,
		`{"type":"user","timestamp":"2026-12-02T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","content":"fatal: ECONNRESET_9912"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-02T10:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"确认是对端空闲超时断开了连接"}]}}`,
	)
	// 纯标题含词、仅 2 条消息的短会话
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-read", sid2+".jsonl"),
		`{"type":"user","cwd":"/work/read","sessionId":"`+sid2+`","timestamp":"2026-12-02T11:00:00Z","message":{"role":"user","content":"第一句提问"}}`,
		`{"type":"assistant","timestamp":"2026-12-02T11:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"第一句回答"}]}}`,
		`{"type":"ai-title","aiTitle":"重连专项归档","sessionId":"`+sid2+`"}`,
	)

	x := openIndex(t)
	update(t, x, home)
	ctx := context.Background()

	// 1. 搜索报错码命中 tool 消息
	hits := search(t, x, "ECONNRESET_9912", SearchOptions{})
	if len(hits) != 1 || hits[0].Role != "tool" {
		t.Fatalf("hits = %+v, want 1 tool hit", hits)
	}
	s1, err := x.Find(ctx, sid1)
	if err != nil {
		t.Fatal(err)
	}
	// 默认不带 --tools 调 --around：返回锚点前后的可见对话 [1, 4]，且标记 AnchorHidden=true, AnchorRole="tool"
	aroundRes, err := x.Read(ctx, s1, ReadOptions{Around: intPtr(hits[0].Seq), Before: 1, After: 1})
	if err != nil {
		t.Fatalf("Read hidden tool anchor: %v", err)
	}
	if !aroundRes.AnchorHidden || aroundRes.AnchorRole != "tool" {
		t.Fatalf("expected AnchorHidden=true and AnchorRole=tool, got %+v", aroundRes)
	}
	if len(aroundRes.Messages) != 2 || aroundRes.Messages[0].Seq != 1 || aroundRes.Messages[1].Seq != 4 {
		t.Fatalf("around hidden tool messages = %+v, want seq [1, 4]", aroundRes.Messages)
	}

	// 加 --tools 再调：锚点可见，AnchorHidden=false，返回 [1, 2(或3), ...] 包含锚点本身
	withTools, err := x.Read(ctx, s1, ReadOptions{Around: intPtr(hits[0].Seq), Before: 1, After: 1, Tools: true})
	if err != nil {
		t.Fatalf("Read visible tool anchor: %v", err)
	}
	if withTools.AnchorHidden {
		t.Fatalf("expected AnchorHidden=false with Tools=true, got %+v", withTools)
	}
	foundAnchor := false
	for _, m := range withTools.Messages {
		if m.Seq == hits[0].Seq {
			foundAnchor = true
		}
	}
	if !foundAnchor {
		t.Fatalf("anchor seq %d missing when Tools=true: %+v", hits[0].Seq, withTools.Messages)
	}

	// 2. 纯标题命中，会话只有 2 条消息 (seq 0..1)，按指引读 --from 0 --to 5 应平滑收敛返回 [0, 1]
	titleHits := search(t, x, "重连专项归档", SearchOptions{})
	if len(titleHits) != 1 || titleHits[0].Role != "title" {
		t.Fatalf("titleHits = %+v, want role=title", titleHits)
	}
	s2, err := x.Find(ctx, sid2)
	if err != nil {
		t.Fatal(err)
	}
	headRes, err := x.Read(ctx, s2, ReadOptions{From: intPtr(0), To: intPtr(5)})
	if err != nil {
		t.Fatalf("Read --from 0 --to 5 on short session: %v", err)
	}
	if len(headRes.Messages) != 2 || headRes.Messages[0].Seq != 0 || headRes.Messages[1].Seq != 1 {
		t.Fatalf("short session head = %+v, want seq [0, 1]", headRes.Messages)
	}
}

// TC-03: 验证 Codex 多段跨界向前补齐，以及单条 4 KiB UTF-8 字符边界截断与 30 条 / 16 KiB 总上限。
func TestReadCodexMultiPartAndByteLimits(t *testing.T) {
	home := t.TempDir()
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "03")
	meta := func(ts, extra string) string {
		return `{"timestamp":"` + ts + `","type":"session_meta","payload":{"id":"cx_multi","cwd":"/work/api","timestamp":"` + ts + `","source":"cli","thread_source":"user","history_mode":"paginated"` + extra + `}}`
	}
	codexMsg := func(ts, kind, text string) string {
		return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"item_completed","item":{"type":"` + kind + `","content":[{"type":"text","text":"` + text + `"}]}}}`
	}
	part1 := filepath.Join(day, "rollout-2026-12-03T09-00-00-cx_multi.jsonl")
	part2 := filepath.Join(day, "rollout-2026-12-03T10-00-00-cx_multi_p2.jsonl")
	writeFile(t, part1,
		meta("2026-12-03T09:00:00Z", ""),
		codexMsg("2026-12-03T09:00:01Z", "UserMessage", "p1_q0"),
		codexMsg("2026-12-03T09:00:02Z", "AgentMessage", "p1_a1"),
	)
	writeFile(t, part2,
		meta("2026-12-03T10:00:00Z", `,"history_base":{"thread_id":"cx_multi","end_ordinal_exclusive":3}`),
		codexMsg("2026-12-03T10:00:01Z", "UserMessage", "p2_q2 crossboundaryhit"),
		codexMsg("2026-12-03T10:00:02Z", "AgentMessage", "p2_a3"),
		codexMsg("2026-12-03T10:00:03Z", "UserMessage", "p2_q4"),
	)

	// 另建包含 6000 字节多字节中文 + 35 条 800 字节消息的长会话
	bigSID := "44444444-4444-4444-8444-444444444444"
	// "测" 占 3 字节 UTF-8；4096 % 3 = 1，若直接按字节硬切会切断多字节字符
	longCJK := strings.Repeat("测", 2000) // 6000 bytes
	var lines []string
	lines = append(lines, `{"type":"user","cwd":"/work/api","sessionId":"`+bigSID+`","timestamp":"2026-12-03T11:00:00Z","message":{"role":"user","content":"start big"}}`)
	lines = append(lines, `{"type":"assistant","timestamp":"2026-12-03T11:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"`+longCJK+`"}]}}`)
	chunk800 := strings.Repeat("汉", 270) // 810 bytes
	for i := 0; i < 35; i++ {
		ts := fmt.Sprintf("2026-12-03T11:01:%02dZ", i)
		lines = append(lines, `{"type":"user","timestamp":"`+ts+`","message":{"role":"user","content":"`+chunk800+`"}}`)
	}
	writeFile(t, filepath.Join(home, ".claude", "projects", "-work-api", bigSID+".jsonl"), lines...)

	x := openIndex(t)
	update(t, x, home)
	ctx := context.Background()

	// 1. Codex 跨分段边界向前补齐：命中 seq=2，--before 2 --after 1 应取出 [0, 1, 2, 3]
	hits := search(t, x, "crossboundaryhit", SearchOptions{})
	if len(hits) != 1 || hits[0].Seq != 2 {
		t.Fatalf("codex hit = %+v, want seq=2", hits)
	}
	cs, err := x.Find(ctx, "cx_multi")
	if err != nil {
		t.Fatal(err)
	}
	cRes, err := x.Read(ctx, cs, ReadOptions{Around: intPtr(2), Before: 2, After: 1})
	if err != nil {
		t.Fatalf("Read codex multi-part: %v", err)
	}
	var gotTexts []string
	for _, m := range cRes.Messages {
		gotTexts = append(gotTexts, fmt.Sprintf("%d:%s", m.Seq, m.Text))
	}
	wantTexts := []string{"0:p1_q0", "1:p1_a1", "2:p2_q2 crossboundaryhit", "3:p2_a3"}
	if !reflect.DeepEqual(gotTexts, wantTexts) {
		t.Fatalf("codex read = %v, want %v", gotTexts, wantTexts)
	}

	// 2. 单条 6000 字节多字节中文截断在 <= 4096 的完整 UTF-8 边界，且不挤掉相邻消息
	bs, err := x.Find(ctx, bigSID)
	if err != nil {
		t.Fatal(err)
	}
	bRes, err := x.Read(ctx, bs, ReadOptions{Around: intPtr(1), Before: 1, After: 1})
	if err != nil {
		t.Fatalf("Read 6KB CJK: %v", err)
	}
	if !bRes.Truncated || len(bRes.Messages) != 3 {
		t.Fatalf("expected Truncated=true and 3 messages, got len=%d truncated=%v", len(bRes.Messages), bRes.Truncated)
	}
	mid := bRes.Messages[1]
	if !mid.Truncated || len(mid.Text) > MaxReadMessageByte || len(mid.Text) != 4095 || !utf8.ValidString(mid.Text) {
		t.Fatalf("clipped CJK len=%d valid=%v trunc=%v, want len=4095 valid=true trunc=true", len(mid.Text), utf8.ValidString(mid.Text), mid.Truncated)
	}

	// 3. 连续 35 条 810 字节消息：受 16 KiB 与 30 条上限约束，总字节 <= 16384 且总条数 <= 30
	rangeRes, err := x.Read(ctx, bs, ReadOptions{From: intPtr(2), To: intPtr(36)})
	if err != nil {
		t.Fatalf("Read 35x810B range: %v", err)
	}
	totalBytes := 0
	for _, m := range rangeRes.Messages {
		totalBytes += len(m.Text)
	}
	if !rangeRes.Truncated || len(rangeRes.Messages) > MaxReadMessages || totalBytes > MaxReadTotalBytes {
		t.Fatalf("budget exceeded: count=%d bytes=%d truncated=%v", len(rangeRes.Messages), totalBytes, rangeRes.Truncated)
	}
}

func TestClipUTF8BytesInvalidPrefixAndBoundaries(t *testing.T) {
	// 1. 前部第 10 字节含非法 UTF-8 的超长消息：不得退化截空后续正文，输出须为合法 UTF-8 且接近 4 KiB
	raw := "0123456789\xff" + strings.Repeat("a", 5000)
	got, trunc := clipUTF8Bytes(raw, MaxReadMessageByte)
	if !trunc {
		t.Fatal("expected truncated=true for 5011-byte input")
	}
	if !utf8.ValidString(got) {
		t.Fatal("expected valid UTF-8 output")
	}
	if len(got) != MaxReadMessageByte {
		t.Fatalf("len(got) = %d, want %d (must not drop text after byte 10)", len(got), MaxReadMessageByte)
	}
	if !strings.HasPrefix(got, "0123456789\ufffdaaa") {
		t.Fatalf("unexpected prefix: %q", got[:20])
	}

	// 2. 短消息含非法 UTF-8：清洗为合法 UTF-8 且 truncated=false
	short, shortTrunc := clipUTF8Bytes("ok\xfeend", MaxReadMessageByte)
	if shortTrunc || !utf8.ValidString(short) || short != "ok\ufffdend" {
		t.Fatalf("short invalid UTF-8 = (%q, %v), want (%q, false)", short, shortTrunc, "ok\ufffdend")
	}

	// 3. 临界长度消息因 1 字节非法字节替换为 3 字节 \ufffd 超出上限时，二次裁剪仍须合法且 <= maxBytes
	edge := strings.Repeat("x", MaxReadMessageByte-1) + "\xff"
	edgeGot, edgeTrunc := clipUTF8Bytes(edge, MaxReadMessageByte)
	if !edgeTrunc || !utf8.ValidString(edgeGot) || len(edgeGot) > MaxReadMessageByte {
		t.Fatalf("edge invalid UTF-8: len=%d valid=%v trunc=%v", len(edgeGot), utf8.ValidString(edgeGot), edgeTrunc)
	}
}

func TestSubagentRecallExclusionAndSymlinkCwd(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	realProjA := filepath.Join(root, "real-proj-a")
	realProjB := filepath.Join(root, "real-proj-b")
	linkProjA := filepath.Join(root, "link-proj-a")

	// 创建真实目录与指向它的软链目录
	writeFile(t, filepath.Join(realProjA, ".keep"), "")
	writeFile(t, filepath.Join(realProjB, ".keep"), "")
	if err := os.Symlink(realProjA, linkProjA); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	quoteJSON := func(v string) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	slugPath := func(dir string) string {
		resolved := dir
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			resolved = r
		}
		return strings.TrimLeft(strings.ReplaceAll(resolved, string(filepath.Separator), "-"), "-")
	}

	// 1. Antigravity 空 cwd 主会话与子代理（parent = agyMain，存于 conversation_summaries.db）
	agyMain := "aaaaaaaa-1111-4111-8111-111111111111"
	agySub := "aaaaaaaa-2222-4222-8222-222222222222"
	agyBase := AntigravityBase(home)
	writeFile(t, filepath.Join(agyBase, "brain", agyMain, ".system_generated", "logs", "transcript.jsonl"),
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-20T07:00:00Z","content":"主会话派发 subagenttoken"}`,
	)
	writeFile(t, filepath.Join(agyBase, "brain", agySub, ".system_generated", "logs", "transcript.jsonl"),
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-20T07:00:02Z","content":"子代理深挖 agysubonlytoken"}`,
	)
	sumDB, err := sql.Open("sqlite", filepath.Join(agyBase, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE conversation_summaries (conversation_id TEXT, parent_conversation_id TEXT, nesting_depth INTEGER)`,
		`CREATE TABLE conversation_parents (conversation_id TEXT, parent_id TEXT)`,
		`INSERT INTO conversation_parents VALUES ('` + agySub + `', '` + agyMain + `')`,
	} {
		if _, err := sumDB.Exec(q); err != nil {
			sumDB.Close()
			t.Fatal(err)
		}
	}
	sumDB.Close()

	// 2. Claude 主会话 + 子代理（用于验证自排除同时剔除 parent = selfID，且软链目录可命中真实目录）
	claudeSelf := "cccccccc-1111-4111-8111-111111111111"
	claudeSub := "agent-sub1"
	claudePeer := "cccccccc-3333-4333-8333-333333333333"
	writeFile(t, filepath.Join(home, ".claude", "projects", "-proj-a", claudeSelf+".jsonl"),
		`{"type":"user","cwd":`+quoteJSON(realProjA)+`,"sessionId":"`+claudeSelf+`","timestamp":"2026-12-20T08:00:00Z","message":{"role":"user","content":"self main sharedkw"}}`,
	)
	writeFile(t, filepath.Join(home, ".claude", "projects", "-proj-a", claudeSelf, "subagents", claudeSub+".jsonl"),
		`{"type":"user","cwd":`+quoteJSON(realProjA)+`,"sessionId":"`+claudeSelf+`","timestamp":"2026-12-20T08:00:01Z","message":{"role":"user","content":"self subagent sharedkw"}}`,
	)
	writeFile(t, filepath.Join(home, ".claude", "projects", "-proj-a", claudePeer+".jsonl"),
		`{"type":"user","cwd":`+quoteJSON(realProjA)+`,"sessionId":"`+claudePeer+`","timestamp":"2026-12-20T07:30:00Z","message":{"role":"user","content":"past claude sharedkw"}}`,
	)

	// 3. Grok/Cursor 同 session_id 跨目录独立会话（proj-a vs proj-b）
	dupID := "dddddddd-1111-4111-8111-111111111111"
	writeFile(t, filepath.Join(home, ".cursor", "projects", slugPath(realProjA), "agent-transcripts", dupID, dupID+".jsonl"),
		`{"role":"user","message":{"content":[{"type":"text","text":"grok in projA dupkw"}]}}`,
	)
	writeFile(t, filepath.Join(home, ".cursor", "projects", slugPath(realProjB), "agent-transcripts", dupID, dupID+".jsonl"),
		`{"role":"user","message":{"content":[{"type":"text","text":"grok in projB dupkw"}]}}`,
	)

	x := openIndex(t)
	update(t, x, home)

	// A. 用未解析软链 linkProjA 搜索 Antigravity 子代理独有词：必须能通过 parent=agyMain 召回子代理
	subHits := search(t, x, "agysubonlytoken", SearchOptions{
		ListOptions: ListOptions{Cwd: linkProjA, AntigravityIDs: []string{agyMain}},
	})
	if len(subHits) != 1 || subHits[0].ID != agySub {
		t.Fatalf("Antigravity subagent hits via symlink cwd = %+v, want [%s]", subHits, agySub)
	}

	// B. 用未解析软链 linkProjA 搜索 sharedkw 并排除 claudeSelf：应命中 claudePeer，同时排除 claudeSelf 及其子代理 claudeSub
	sharedHits := search(t, x, "sharedkw", SearchOptions{
		ListOptions: ListOptions{
			Cwd:              linkProjA,
			ExcludeAgent:     "claude",
			ExcludeSessionID: claudeSelf,
			ExcludeCwd:       linkProjA,
		},
	})
	if len(sharedHits) != 1 || sharedHits[0].ID != claudePeer {
		t.Fatalf("sharedkw hits = %+v, want only peer %s (self and self-subagent excluded)", sharedHits, claudePeer)
	}

	// C. 当前终端在 proj-a 运行 dupID 时全局搜索 dupkw：只排除 proj-a，必须保留异目录 proj-b 的同 ID 会话
	resolvedProjB := realProjB
	if r, err := filepath.EvalSymlinks(realProjB); err == nil {
		resolvedProjB = r
	}
	dupHits := search(t, x, "dupkw", SearchOptions{
		ListOptions: ListOptions{
			ExcludeAgent:     "grok",
			ExcludeSessionID: dupID,
			ExcludeCwd:       realProjA,
		},
	})
	if len(dupHits) != 1 || dupHits[0].Cwd != resolvedProjB {
		t.Fatalf("cross-dir same-ID hits = %+v, want projB (%s) session preserved", dupHits, resolvedProjB)
	}
}
