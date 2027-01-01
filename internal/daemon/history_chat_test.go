package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestHistoryShowChatStructuredAndPagination(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	t.Cleanup(d.closeHistory)
	ctx := context.Background()

	sid := "hist-chat-m7-001"
	cwdJSON, _ := json.Marshal(resolvePath(w.Path))
	p := filepath.Join(home, ".claude", "projects", "-posse", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:00Z","message":{"role":"user","content":"第一轮提问：检查 go.mod"}}`,
		`{"type":"assistant","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:05Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"先读取 go.mod 内容"},{"type":"tool_use","id":"call_1","name":"Read","input":{"file_path":"go.mod"}}]}}`,
		`{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:06Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"module posse\ngo 1.27.4"}]}}`,
		`{"type":"assistant","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:12Z","message":{"role":"assistant","content":[{"type":"text","text":"第一轮完成：模块名是 posse。"}]}}`,
		`{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:01:00Z","message":{"role":"user","content":"第二轮提问：修改 demo.go"}}`,
		`{"type":"assistant","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:01:08Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"call_2","name":"Edit","input":{"file_path":"demo.go","old_string":"return 1","new_string":"return 2"}}]}}`,
		`{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:01:09Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2","content":"edited"}]}}`,
		`{"type":"assistant","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:01:15Z","message":{"role":"assistant","content":[{"type":"text","text":"第二轮完成：已把返回值改为 2。"}]}}`,
	}
	body := ""
	for _, ln := range lines {
		body += ln + "\n"
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	d.refreshHistory(ctx, true, historyWait)

	// 1. 首次打开历史会话：chat:true + chatLimit:3 返回尾页结构化块与翻页偏移，同时保留 SQLite Messages 兼容。
	raw1, _ := json.Marshal(historyShowParams{
		Session:   sid,
		Path:      p,
		Context:   true,
		Chat:      true,
		ChatLimit: 3,
	})
	out1, err := d.historyShow(ctx, raw1)
	if err != nil {
		t.Fatalf("historyShow(chat=true) failed: %v", err)
	}
	res1, ok := out1.(historyShowResult)
	if !ok {
		t.Fatalf("unexpected result type %T", out1)
	}
	if len(res1.Messages) == 0 {
		t.Fatal("expected SQLite Messages preserved on initial chat show")
	}
	if len(res1.ChatMessages) != 3 {
		t.Fatalf("expected 3 tail ChatMessages, got %d", len(res1.ChatMessages))
	}
	if !res1.ChatHasMore || res1.ChatBefore <= 0 {
		t.Fatalf("expected ChatHasMore=true and ChatBefore>0, got hasMore=%v before=%d", res1.ChatHasMore, res1.ChatBefore)
	}
	foundEdit := false
	for _, m := range res1.ChatMessages {
		for _, b := range m.Blocks {
			if b.Type == "tool-call" && b.Name == "Edit" {
				foundEdit = true
			}
		}
	}
	if !foundEdit {
		t.Fatalf("expected structured Edit tool-call block in tail ChatMessages: %+v", res1.ChatMessages)
	}

	// 2. 向上翻旧页：传 chatBefore 仅返回更早结构化消息，不再重复查 SQLite Messages。
	raw2, _ := json.Marshal(historyShowParams{
		Session:    sid,
		Path:       p,
		Chat:       true,
		ChatLimit:  20,
		ChatBefore: res1.ChatBefore,
	})
	out2, err := d.historyShow(ctx, raw2)
	if err != nil {
		t.Fatalf("historyShow(chatBefore) failed: %v", err)
	}
	res2 := out2.(historyShowResult)
	if len(res2.Messages) != 0 {
		t.Fatalf("older page should skip SQLite Messages, got %d", len(res2.Messages))
	}
	if len(res2.ChatMessages) == 0 || res2.ChatHasMore {
		t.Fatalf("expected remaining earlier ChatMessages with hasMore=false, got len=%d hasMore=%v", len(res2.ChatMessages), res2.ChatHasMore)
	}
	foundReasoning := false
	for _, m := range res2.ChatMessages {
		for _, b := range m.Blocks {
			if b.Type == "reasoning" {
				foundReasoning = true
			}
		}
	}
	if !foundReasoning {
		t.Fatalf("expected reasoning block in earlier ChatMessages: %+v", res2.ChatMessages)
	}

	// 2b. 传入越界 chatBefore（大于文件长度）时返回空页且 HasMore=false，不回绕重读文件尾。
	rawOversized, _ := json.Marshal(historyShowParams{
		Session:    sid,
		Path:       p,
		Chat:       true,
		ChatLimit:  20,
		ChatBefore: 99999999,
	})
	outOver, err := d.historyShow(ctx, rawOversized)
	if err != nil {
		t.Fatalf("historyShow(oversized chatBefore) failed: %v", err)
	}
	resOver := outOver.(historyShowResult)
	if len(resOver.ChatMessages) != 0 || resOver.ChatHasMore {
		t.Fatalf("oversized chatBefore should return empty page without wrapping, got len=%d hasMore=%v", len(resOver.ChatMessages), resOver.ChatHasMore)
	}

	// 2c. 多段 Codex 复合游标编解码往返一致，且跨段边界 off==0（从该段末尾起读）严格单调递减。
	cur := encodeMultiPartCursor(3, 123456)
	if pi, off, ok := decodeMultiPartCursor(cur); !ok || pi != 3 || off != 123456 {
		t.Fatalf("decodeMultiPartCursor = (%d, %d, %v), want (3, 123456, true)", pi, off, ok)
	}
	tailCur := encodeMultiPartCursor(1, 0)
	if pi, off, ok := decodeMultiPartCursor(tailCur); !ok || pi != 1 || off != 0 {
		t.Fatalf("decodeMultiPartCursor(tail) = (%d, %d, %v), want (1, 0, true)", pi, off, ok)
	}
	midCur := encodeMultiPartCursor(1, 8192)
	prevTail := encodeMultiPartCursor(0, 0)
	prevMid := encodeMultiPartCursor(0, 1024)
	if !(cur > tailCur && tailCur > midCur && midCur > prevTail && prevTail > prevMid) {
		t.Fatalf("multi-part cursors not strictly monotonic: cur=%d tail1=%d mid1=%d tail0=%d mid0=%d",
			cur, tailCur, midCur, prevTail, prevMid)
	}

	// 3. 原始会话文件已被删除时，chat:true 不报错，静默省略 ChatMessages 并返回 SQLite Messages 供旧视图回退。
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	out3, err := d.historyShow(ctx, raw1)
	if err != nil {
		t.Fatalf("historyShow after transcript removal should degrade gracefully, got err=%v", err)
	}
	res3 := out3.(historyShowResult)
	if len(res3.ChatMessages) != 0 {
		t.Fatalf("expected empty ChatMessages after transcript removal, got %d", len(res3.ChatMessages))
	}
	if len(res3.Messages) == 0 {
		t.Fatal("expected SQLite Messages still returned for legacy fallback")
	}

	// 4. 权限门禁仍生效：托管受限角色终端调用 history.show(chat=true / chatBefore) 必须被拒绝。
	bot, err := d.store.SaveBot(store.Bot{Name: "Reviewer", Agent: "claude", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	d.handoff.startMu.RLock()
	roleSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "", 100, 20, store.Terminal{BotID: bot.ID})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launchTerminalLocked: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{roleSess}, time.Second) })
	for _, raw := range []json.RawMessage{raw1, raw2} {
		_, err := d.historyShow(rpc.WithPeerPID(ctx, roleSess.Pid()), raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("expected restricted bot terminal permission_denied, got %v", err)
		}
	}
}

func TestHistoryShowChatOnlyContractAndFallback(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	t.Cleanup(d.closeHistory)
	ctx := context.Background()

	sid := "hist-chatonly-001"
	subID := "sub-child-12345678"
	cwdJSON, _ := json.Marshal(resolvePath(w.Path))
	projDir := filepath.Join(home, ".claude", "projects", "-posse")
	parentPath := filepath.Join(projDir, sid+".jsonl")
	subPath := filepath.Join(projDir, sid, "subagents", "agent-"+subID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(subPath), 0o700); err != nil {
		t.Fatal(err)
	}
	parentLines := []string{
		`{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:00Z","message":{"role":"user","content":"主会话第一问"}}`,
		`{"type":"assistant","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:05Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"call_sub","name":"Agent","input":{"prompt":"子代理任务 ` + subID + `"}}]}}`,
		`{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:08Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_sub","content":"agentId: ` + subID + `"}]}}`,
		`{"type":"assistant","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-30T10:00:15Z","message":{"role":"assistant","content":[{"type":"text","text":"主会话汇总完成"}]}}`,
	}
	subLines := []string{
		`{"type":"user","isSidechain":true,"cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","agentId":"` + subID + `","timestamp":"2026-12-30T10:00:06Z","message":{"role":"user","content":"子代理调研任务"}}`,
		`{"type":"assistant","isSidechain":true,"cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","agentId":"` + subID + `","timestamp":"2026-12-30T10:00:07Z","message":{"role":"assistant","content":[{"type":"text","text":"子代理结论"}]}}`,
	}
	if err := os.WriteFile(parentPath, []byte(joinLines(parentLines)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subPath, []byte(joinLines(subLines)), 0o600); err != nil {
		t.Fatal(err)
	}
	d.refreshHistory(ctx, true, historyWait)

	// 1. chat=true + chatOnly=true：仅返回结构化尾页 + messageCount + subagents，严禁下发全量 Messages
	chatOnlyRaw, _ := json.Marshal(historyShowParams{
		Session:   sid,
		Path:      parentPath,
		Context:   true,
		Chat:      true,
		ChatOnly:  true,
		ChatLimit: 2,
	})
	outAny, err := d.historyShow(ctx, chatOnlyRaw)
	if err != nil {
		t.Fatalf("historyShow(chatOnly=true): %v", err)
	}
	res := outAny.(historyShowResult)
	if len(res.Messages) != 0 {
		t.Fatalf("chatOnly=true must omit full Messages, got %d", len(res.Messages))
	}
	if res.MessageCount <= 0 || res.MessageCount != res.Session.Messages {
		t.Fatalf("MessageCount = %d, want Session.Messages (%d) > 0", res.MessageCount, res.Session.Messages)
	}
	if len(res.ChatMessages) != 2 || !res.ChatHasMore || res.ChatBefore <= 0 {
		t.Fatalf("unexpected ChatMessages page: len=%d hasMore=%v before=%d", len(res.ChatMessages), res.ChatHasMore, res.ChatBefore)
	}
	if len(res.Subagents) != 1 || res.Subagents[0].Child != subID || res.Subagents[0].ChildPath != subPath {
		t.Fatalf("unexpected Subagents: %+v, want child=%q path=%q", res.Subagents, subID, subPath)
	}
	// 验证精确 JSON 字段名契约（供 W4 桌面端消费）
	wire, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var wireObj map[string]any
	if err := json.Unmarshal(wire, &wireObj); err != nil {
		t.Fatal(err)
	}
	if _, ok := wireObj["messageCount"]; !ok {
		t.Fatalf("missing messageCount JSON key: %s", string(wire))
	}
	if _, ok := wireObj["subagents"]; !ok {
		t.Fatalf("missing subagents JSON key: %s", string(wire))
	}

	// 2. 不传 chatOnly 时 100% 保持原向后兼容行为（同时返回 Messages 与 ChatMessages）
	legacyRaw, _ := json.Marshal(historyShowParams{
		Session:   sid,
		Path:      parentPath,
		Chat:      true,
		ChatLimit: 2,
	})
	legacyAny, err := d.historyShow(ctx, legacyRaw)
	if err != nil {
		t.Fatalf("historyShow(legacy): %v", err)
	}
	legacyRes := legacyAny.(historyShowResult)
	if len(legacyRes.Messages) == 0 || len(legacyRes.ChatMessages) != 2 {
		t.Fatalf("legacy chat=true should return both Messages and ChatMessages: msgs=%d chat=%d", len(legacyRes.Messages), len(legacyRes.ChatMessages))
	}

	// 3. 原始转录文件被移除导致无结构化聊天页时，chatOnly=true 自动回退返回 SQLite 全量 Messages
	if err := os.Remove(parentPath); err != nil {
		t.Fatal(err)
	}
	fallbackAny, err := d.historyShow(ctx, chatOnlyRaw)
	if err != nil {
		t.Fatalf("historyShow(chatOnly fallback): %v", err)
	}
	fallbackRes := fallbackAny.(historyShowResult)
	if len(fallbackRes.ChatMessages) != 0 || len(fallbackRes.Messages) == 0 {
		t.Fatalf("chatOnly fallback must return SQLite Messages when chat page unavailable: chat=%d msgs=%d", len(fallbackRes.ChatMessages), len(fallbackRes.Messages))
	}
}

func joinLines(lines []string) string {
	out := ""
	for _, ln := range lines {
		out += ln + "\n"
	}
	return out
}
