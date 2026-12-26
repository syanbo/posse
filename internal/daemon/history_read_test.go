package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

// TC-04: 验证 Antigravity 空 cwd 目录补全可被 history.search/list 命中，且按 PeerPID 自动跳过当前终端自身会话。
func TestHistorySearchAntigravityDirAndSkipSelf(t *testing.T) {
	d, w := newTestDaemon(t)
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	t.Cleanup(d.closeHistory)
	ctx := context.Background()

	agyKnown := "11111111-1111-4111-8111-111111111111"
	agyOther := "22222222-2222-4222-8222-222222222222"
	claudeSelf := "33333333-3333-4333-8333-333333333333"

	base := history.AntigravityBase(home)
	hookURI := url.URL{Scheme: "file", Path: agent.AntigravityHookDir(t.TempDir())}
	summaries := map[string]any{}
	for _, id := range []string{agyKnown, agyOther} {
		summaries[id] = map[string]any{
			"summary": map[string]any{
				"ID":            id,
				"Title":         "Agy reconnect note",
				"WorkspaceURIs": []string{hookURI.String()},
			},
		}
		p := filepath.Join(base, "brain", id, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		line := `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-20T07:00:00Z","content":"排查断线重连 targetkeyword"}` + "\n"
		if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	metaBytes, _ := json.Marshal(map[string]any{"conversations": summaries})
	metaPath := filepath.Join(base, "cache", "conversation_metadata.json")
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 写入当前终端自身正在运行的 Claude 会话（同目录、同样包含 targetkeyword）
	cwdJSON, _ := json.Marshal(resolvePath(w.Path))
	claudePath := filepath.Join(home, ".claude", "projects", "-work", claudeSelf+".jsonl")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o700); err != nil {
		t.Fatal(err)
	}
	claudeBody := `{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + claudeSelf + `","timestamp":"2026-12-20T08:00:00Z","message":{"role":"user","content":"当前会话也在搜 targetkeyword"}}` + "\n"
	if err := os.WriteFile(claudePath, []byte(claudeBody), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := d.store.RememberAntigravityDir(agyKnown, resolvePath(w.Path)); err != nil {
		t.Fatal(err)
	}
	if err := d.store.RememberAntigravityDir(agyOther, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.historyIndexNow(ctx, json.RawMessage(`{"wait":true}`)); err != nil {
		t.Fatal(err)
	}

	d.handoff.startMu.RLock()
	selfSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch personal terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{selfSess}, time.Second) })
	selfSess.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
		cur.SessionID = claudeSelf
		return cur, true
	})

	peerCtx := rpc.WithPeerPID(ctx, selfSess.Pid())
	rawSearch, _ := json.Marshal(map[string]any{
		"query": "targetkeyword",
		"cwd":   resolvePath(w.Path),
	})
	// 默认关闭时，个人终端调用 history.search 也应被拒绝
	if _, err := d.historySearch(peerCtx, rawSearch); err == nil {
		t.Fatal("expected history.search from terminal peer to be denied when HistoryRecall is off")
	}
	if err := agent.SetHistoryRecall(d.cfg.Home, true); err != nil {
		t.Fatal(err)
	}
	res, err := d.historySearch(peerCtx, rawSearch)
	if err != nil {
		t.Fatalf("historySearch: %v", err)
	}
	hits := res.(historySearchResult).Hits
	if len(hits) != 1 || hits[0].ID != agyKnown {
		t.Fatalf("hits = %+v, want only Antigravity session %s (excluding self %s and other %s)", hits, agyKnown, claudeSelf, agyOther)
	}
}

// TC-05 & TC-06: 验证顶层个人终端放行、各类托管 Worker 硬拒绝（含空 Caller 派单与 task clear 后防脱壳）以及过期索引零阻塞直读。
func TestHistoryReadAuthorizationAndNoRefreshBlock(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	home := t.TempDir()
	d.cfg.HistoryRoots = &history.Roots{Home: home}
	t.Cleanup(d.closeHistory)
	ctx := context.Background()

	sid := "55555555-5555-4555-8555-555555555555"
	cwdJSON, _ := json.Marshal(resolvePath(w.Path))
	p := filepath.Join(home, ".claude", "projects", "-work", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","cwd":` + string(cwdJSON) + `,"sessionId":"` + sid + `","timestamp":"2026-12-21T10:00:00Z","message":{"role":"user","content":"用 devicectl 覆盖安装避免清配对"}}` + "\n" +
		`{"type":"assistant","timestamp":"2026-12-21T10:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"internal thought"},{"type":"text","text":"好的，已记录命令参数。"}]}}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.historyIndexNow(ctx, json.RawMessage(`{"wait":true}`)); err != nil {
		t.Fatal(err)
	}

	launch := func(rev store.Terminal, extraEnv ...string) *session {
		t.Helper()
		d.handoff.startMu.RLock()
		s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "", 100, 20, rev, extraEnv...)
		d.handoff.startMu.RUnlock()
		if err != nil {
			t.Fatalf("launchTerminalLocked: %v", err)
		}
		t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })
		return s
	}

	personalSess := launch(store.Terminal{})

	bot, err := d.store.SaveBot(store.Bot{Name: "Reviewer", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleSess := launch(store.Terminal{BotID: bot.ID})

	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "DiscWorker",
		Agent:       "claude",
		WorkspaceID: w.ID,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, discExecs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key,
		Body:       "hello member",
		Target:     mid,
		Targets:    []string{mid},
		At:         time.Now(),
	})
	if err != nil || len(discExecs) != 1 {
		t.Fatalf("PostMessageMulti: execs=%v err=%v", discExecs, err)
	}
	d.discKick()
	runningExec := waitExec(t, d, discExecs[0].ID, store.ExecRunning)
	discSess := d.liveSession(runningExec.Worker)
	if discSess == nil || discSess.Pid() <= 0 {
		t.Fatalf("expected live discussion worker session for %s", runningExec.Worker)
	}

	larkSess := launch(store.Terminal{})
	if err := d.store.AddTask(store.Task{
		ID: "k_lark_1", Title: "lark", Spec: "s", WorkspaceID: w.ID,
		Worker: larkSess.ID, DiscussionID: disc.Key, Status: store.TaskRunning, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_hist_1", BotID: "lbot_1", ChatID: "oc_hist_1", ChatType: "group",
		DiscussionKey: disc.Key, WorkspaceID: w.ID, Agent: "claude", Active: true,
	}); err != nil {
		t.Fatal(err)
	}

	schedSess := launch(store.Terminal{})
	now := time.Now()
	sc := store.Schedule{
		ID:            "sc_hist_iso",
		Name:          "Nightly",
		Expr:          "0 9 * * *",
		ProjectID:     w.ProjectID,
		WorkspaceID:   w.ID,
		WorkspaceMode: store.ScheduleWSExisting,
		SessionMode:   store.ScheduleSessionNew,
		OverlapPolicy: store.ScheduleOverlapSkip,
		Agent:         "claude",
		Permission:    store.SchedulePermReadOnly,
		Prompt:        "check",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := d.store.AddSchedule(sc); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(store.Task{ID: "k_sched_1", Title: "sched", Spec: "s", WorkspaceID: w.ID, Worker: schedSess.ID, Status: store.TaskRunning, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.AddScheduleRun(store.ScheduleRun{
		ID: "sr_1", ScheduleID: sc.ID, TriggerKind: store.ScheduleTriggerManual,
		ScheduledAt: now, Status: store.ScheduleRunRunning, TaskID: "k_sched_1", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	readRaw, _ := json.Marshal(map[string]any{"session": sid, "around": 0})
	showRaw, _ := json.Marshal(map[string]any{"session": sid})
	searchRaw, _ := json.Marshal(map[string]any{"query": "devicectl"})
	listRaw, _ := json.Marshal(map[string]any{"limit": 5})
	briefRaw, _ := json.Marshal(map[string]any{"cwd": resolvePath(w.Path)})

	allHistoryRPCs := []struct {
		name string
		fn   func(context.Context, json.RawMessage) (any, error)
		raw  json.RawMessage
	}{
		{"history.read", d.historyRead, readRaw},
		{"history.show", d.historyShow, showRaw},
		{"history.search", d.historySearch, searchRaw},
		{"history.list", d.historyList, listRaw},
		{"history.brief", d.historyBrief, briefRaw},
	}

	// 0. 默认关闭门禁：托管个人终端调用全部 history.* 均返回 permission_denied（杜绝退回调 history.show）；桌面/非托管调用不受影响
	if agent.HistoryRecall(d.cfg.Home) {
		t.Fatal("HistoryRecall must default to false")
	}
	for _, rpcCase := range allHistoryRPCs {
		if _, err := rpcCase.fn(rpc.WithPeerPID(ctx, personalSess.Pid()), rpcCase.raw); err == nil {
			t.Fatalf("expected %s from personal terminal to be denied when HistoryRecall is off", rpcCase.name)
		} else if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("disabled %s err = %v, want permission_denied", rpcCase.name, err)
		}
	}
	// 非托管本机调用（模拟桌面窗口 / 管理端）在开关关闭时仍可正常浏览
	if _, err := d.historyShow(rpc.WithPeerPID(ctx, os.Getpid()), showRaw); err != nil {
		t.Fatalf("expected desktop/non-terminal history.show to remain available when HistoryRecall is off: %v", err)
	}

	// 开启设置开关后无需重启立即生效，但 SessionStart 依然零主动注入目录简报（仅角色终端注入 SOUL）
	if err := agent.SetHistoryRecall(d.cfg.Home, true); err != nil {
		t.Fatalf("SetHistoryRecall(true): %v", err)
	}
	if got := d.sessionBrief(ctx, personalSess, hookEventParams{Agent: "claude", Event: "SessionStart", Payload: json.RawMessage(`{"source":"startup"}`)}); got != "" {
		t.Fatalf("expected sessionBrief to stay empty for personal terminal (no push summary), got %q", got)
	}

	// 1. TC-06: 故意将 lastRun 拨回 2 分钟前并挂载更新计数钩子，验证个人终端与本机非终端进程放行且 0 次触发索引更新
	var updateCount atomic.Int32
	d.history.mu.Lock()
	d.history.lastRun = time.Now().Add(-2 * time.Minute)
	d.history.onUpdate = func() { updateCount.Add(1) }
	d.history.mu.Unlock()
	t.Cleanup(func() {
		d.history.mu.Lock()
		d.history.onUpdate = nil
		d.history.mu.Unlock()
	})

	for _, okCtx := range []context.Context{
		rpc.WithPeerPID(ctx, os.Getpid()),
		rpc.WithPeerPID(ctx, personalSess.Pid()),
	} {
		got, err := d.historyRead(okCtx, readRaw)
		if err != nil {
			t.Fatalf("expected personal/GUI caller to read history: %v", err)
		}
		rr := got.(historyReadResult)
		if len(rr.Messages) != 2 || rr.Messages[0].Seq != 0 || rr.Messages[1].Seq != 2 {
			t.Fatalf("unexpected read messages (reasoning at seq 1 must be excluded): %+v", rr.Messages)
		}
	}
	if n := updateCount.Load(); n != 0 {
		t.Fatalf("history.read triggered %d index updates on stale lastRun, want 0", n)
	}

	// 2. TC-05 常规受限终端：即使开关开启，角色终端、讨论成员、飞书终端、定时任务调用全部 history.*（含 history.show）均须被拒绝
	for _, tc := range []struct {
		name string
		pid  int
	}{
		{"role-bound terminal", roleSess.Pid()},
		{"discussion member worker", discSess.Pid()},
		{"lark-bound worker", larkSess.Pid()},
		{"schedule worker", schedSess.Pid()},
	} {
		for _, rpcCase := range allHistoryRPCs {
			_, err := rpcCase.fn(rpc.WithPeerPID(ctx, tc.pid), rpcCase.raw)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
				t.Fatalf("%s %s = %v, want permission_denied", tc.name, rpcCase.name, err)
			}
		}
	}

	// 3. TC-05 清空环境变量派单负例：roleSess 不传 caller 调用 task.start，Coordinator 仍须强制绑定 roleSess.ID，且子 worker 被拒绝
	startRaw, _ := json.Marshal(map[string]any{
		"caller":    "",
		"workspace": w.ID,
		"command":   []string{"/bin/cat"},
		"spec":      "subtask without caller env",
	})
	started, err := d.taskStart(rpc.WithPeerPID(ctx, roleSess.Pid()), startRaw)
	if err != nil {
		t.Fatalf("taskStart from roleSess: %v", err)
	}
	ti := started.(taskInfo)
	if ti.Coordinator != roleSess.ID {
		t.Fatalf("Task.Coordinator = %q, want PeerPID caller %q", ti.Coordinator, roleSess.ID)
	}
	subSess := d.liveSession(ti.Worker)
	if subSess == nil {
		t.Fatalf("expected live worker session %s", ti.Worker)
	}
	t.Cleanup(func() { d.destroyTerminal(subSess.ID, time.Second) })

	if _, err := d.historyRead(rpc.WithPeerPID(ctx, subSess.Pid()), readRaw); err == nil {
		t.Fatal("subtask worker must not access history.read")
	} else if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("subtask history.read = %v, want permission_denied", err)
	}

	// 4. TC-05 task done + task clear 防脱壳负例：任务标记 done 后执行 task.clear，只要子终端仍存活，任务记录必须保留且继续拒绝 history.read
	doneRaw, _ := json.Marshal(map[string]any{
		"task":    ti.ID,
		"caller":  subSess.ID,
		"summary": "done but still alive",
	})
	if _, err := d.taskDone(rpc.WithPeerPID(ctx, subSess.Pid()), doneRaw); err != nil {
		t.Fatalf("taskDone: %v", err)
	}
	if _, err := d.taskClear(ctx, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("taskClear while worker running: %v", err)
	}
	if _, err := d.store.Task(ti.ID); err != nil {
		t.Fatalf("expected running worker's ended task %s to survive taskClear: %v", ti.ID, err)
	}
	if _, err := d.historyRead(rpc.WithPeerPID(ctx, subSess.Pid()), readRaw); err == nil {
		t.Fatal("surviving worker after task.clear must still be denied history.read")
	} else if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("surviving worker history.read = %v, want permission_denied", err)
	}

	// 关闭子终端后再执行 task.clear，已完成任务应正常被清理
	d.destroyTerminal(subSess.ID, time.Second)
	clearedRes, err := d.taskClear(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("taskClear after worker closed: %v", err)
	}
	if clearedRes.(map[string]int64)["removed"] < 1 {
		t.Fatalf("expected closed worker task to be removed, got %v", clearedRes)
	}
}
