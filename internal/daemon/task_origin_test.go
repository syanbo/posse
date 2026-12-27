package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/store"
)

func TestManagedDispatchLifecycleAndGuards(t *testing.T) {
	oldMax := maxDispatchedTasksPerDiscussion
	oldGrace := originWorkerReclaimGrace
	oldTimeout := discStuckExecTimeout
	maxDispatchedTasksPerDiscussion = 2
	originWorkerReclaimGrace = 80 * time.Millisecond
	discStuckExecTimeout = 80 * time.Millisecond
	t.Cleanup(func() {
		maxDispatchedTasksPerDiscussion = oldMax
		originWorkerReclaimGrace = oldGrace
		discStuckExecTimeout = oldTimeout
	})

	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	// 准备主会话（ask）与只读子角色（readonly）以及非法写角色（ask）
	coordBot, err := d.store.SaveBot(store.Bot{
		Name: "猎荒者主控", Agent: "antigravity", Permission: store.BotPermAsk, DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	roBot, err := d.store.SaveBot(store.Bot{
		Name: "猎荒者·排查员", Agent: "antigravity", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	askBot, err := d.store.SaveBot(store.Bot{
		Name: "非只读角色", Agent: "antigravity", Permission: store.BotPermAsk, DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	openRaw, err := d.roleChatOpen(context.Background(), mustJSON(map[string]any{"id": coordBot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	// 绑定活跃飞书群，验证 H1（origin_result 卡状态与 ThreadID 继承）及 H2（replyTo 归属校验）
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_triage", BotID: "lbot_1", ChatID: "oc_triage", ChatType: "group",
		DiscussionKey: disc.Key, MemberID: member.ID, WorkspaceID: w1.ID, Active: true,
	}); err != nil {
		t.Fatal(err)
	}

	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: coordBot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		return s, nil
	}
	// 注入假 agy 可执行文件，让 taskStartRun 走真实 startAgentLockedValidatedWithRole 全链路
	fakeBin := t.TempDir()
	fakeAgy := filepath.Join(fakeBin, "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "[Feishu chat_id=oc_triage message_id=om_alert_1]\n新报障 20261224-001",
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "[Feishu chat_id=oc_triage message_id=om_alert_2]\n新报障 20261224-002",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, err := d.store.Member(member.ID)
	if err != nil || m.Worker == "" {
		t.Fatalf("missing coordinator worker: m=%+v err=%v", m, err)
	}
	coordWorker := m.Worker

	// 给主会话活跃 exec 记一条带 ThreadID 的飞书执行卡，测试缺省 replyTo 与 ThreadID 继承
	activeExes, _ := d.store.ActiveExecutions()
	if len(activeExes) == 0 {
		t.Fatal("expected active coordinator exec")
	}
	_ = d.store.SaveLarkCard(store.LarkCard{
		Kind: "exec", RefID: activeExes[0].ID, BotID: "lbot_1", ChatID: "oc_triage",
		ReplyTo: "om_alert_1", ThreadID: "omt_thread_1", DiscussionKey: disc.Key, Status: "active",
	})

	// 1. 拒绝派给非 readonly 角色
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: askBot.Name, Spec: "bad role",
	}); err == nil {
		t.Fatal("expected managed dispatch to reject non-readonly target role")
	}

	// 2. 拒绝带 --worktree 或 --workspace 越界参数，拒绝非法格式或跨群 replyTo（H2）
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, Worktree: "evil", Spec: "bad worktree",
	}); err == nil {
		t.Fatal("expected managed dispatch to reject worktree override")
	}
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, ReplyTo: "--as=user", Spec: "cli injection",
	}); err == nil {
		t.Fatal("expected managed dispatch to reject flag-like replyTo")
	}
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, ReplyTo: "om_foreign_chat_999", Spec: "cross chat",
	}); err == nil {
		t.Fatal("expected managed dispatch to reject replyTo not belonging to discussion")
	}

	// 3. 派发 2 个只读子任务成功（第 1 个省略 ReplyTo 自动继承 om_alert_1 + omt_thread_1），第 3 个被并发上限拦截
	res1, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, Title: "单1", Spec: "查单1",
	})
	if err != nil {
		t.Fatalf("dispatch 1 failed: %v", err)
	}
	t1ID := res1.(taskInfo).ID
	t1Worker := res1.(taskInfo).Worker
	o1, err := d.store.TaskOrigin(t1ID)
	if err != nil || o1.ReplyTo != "om_alert_1" || o1.ThreadID != "omt_thread_1" {
		t.Fatalf("expected inherited replyTo/threadID on origin 1, got %+v err=%v", o1, err)
	}

	res2, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, ReplyTo: "om_alert_2", Title: "单2", Spec: "查单2",
	})
	if err != nil {
		t.Fatalf("dispatch 2 failed: %v", err)
	}
	t2ID := res2.(taskInfo).ID
	t2Worker := res2.(taskInfo).Worker

	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, ReplyTo: "om_alert_1", Title: "单3", Spec: "查单3",
	}); err == nil {
		t.Fatal("expected 3rd concurrent dispatch to be blocked by limit 2")
	}

	// H7 回归：托管只读子任务调用 taskAsk 必须直接拒绝（禁止掉进静默黑洞）
	if _, err := d.taskAsk(context.Background(), mustJSON(map[string]any{
		"task": t1ID, "caller": t1Worker, "question": "要补充什么？",
	})); err == nil {
		t.Fatal("expected taskAsk to reject managed origin subtask")
	}

	// B4 回归：只读子终端不得越权关闭或指挥同讨论其他子任务
	if _, err := d.taskClose(context.Background(), mustJSON(map[string]any{
		"task": t2ID, "caller": t1Worker,
	})); err == nil {
		t.Fatal("expected read-only subtask worker to be denied taskClose on sibling task")
	}

	// 4. 在途子任务属于前序轮次（x1），而当前正在跑另一轮（x2）时：
	//    StopExecution(x2) 释放挂起审批、保留主会话终端与前序子任务 t1/t2，且把 x2 记为 stopped（而非 interrupted）
	readAll(t, d, activeExes[0])
	if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
		"task": m.TaskID, "caller": coordWorker, "execution": activeExes[0].ID, "body": "已派单给排查员",
	})); err != nil {
		t.Fatalf("finish coordinator round 1: %v", err)
	}
	if s := d.liveSession(coordWorker); s != nil {
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	}
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "顺便帮我查另一条问题",
	})); err != nil {
		t.Fatalf("post round 2: %v", err)
	}
	d.dispatchAll()
	activeExes2, _ := d.store.ActiveExecutions()
	if len(activeExes2) == 0 || activeExes2[0].ID == activeExes[0].ID {
		t.Fatalf("expected second coordinator exec to become active, got %+v", activeExes2)
	}
	if s := d.liveSession(coordWorker); s != nil {
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	}
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, func() {})
	holdDone := make(chan struct{})
	holdPayload := mustJSON(map[string]any{
		"toolCall": map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "rm -rf /tmp/x"}},
	})
	go func() {
		defer close(holdDone)
		_ = d.perms.Hold(context.Background(), coordWorker, "antigravity", holdPayload, nil, nil)
	}()
	deadlinePerm := time.Now().Add(time.Second)
	for time.Now().Before(deadlinePerm) && !d.perms.HasPending(coordWorker) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := (larkHost{d: d}).StopExecution(activeExes2[0].ID); err != nil {
		t.Fatalf("StopExecution: %v", err)
	}
	select {
	case <-holdDone:
	case <-time.After(time.Second):
		t.Fatal("StopExecution must cancel pending permission holds on preserved coordinator terminal")
	}
	if s := d.liveSession(coordWorker); s == nil || !s.Running() {
		t.Fatal("StopExecution must preserve coordinator terminal while other rounds' managed subtasks are running")
	}
	if stoppedX2, err := d.store.Execution(activeExes2[0].ID); err != nil || stoppedX2.State != store.ExecStopped {
		t.Fatalf("StopExecution keep-worker must record ExecStopped (not interrupted), got %+v err=%v", stoppedX2, err)
	}
	if t1Still, err := d.store.Task(t1ID); err != nil || t1Still.Status != store.TaskRunning {
		t.Fatalf("stopping round 2 must not cancel round 1 subtask t1, got %+v err=%v", t1Still, err)
	}

	// 5. 两个子任务先后完成（B3 回归）：各自投递独立 exec，绝不被 mergeFollowers 合并，且卡片状态为 origin_result（H1）
	if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
		"task": t1ID, "caller": t1Worker, "summary": "单1已定位根因", "report": "/tmp/r1.md",
	})); err != nil {
		t.Fatalf("taskDone t1: %v", err)
	}
	if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
		"task": t2ID, "caller": t2Worker, "summary": "单2已定位根因", "report": "/tmp/r2.md",
	})); err != nil {
		t.Fatalf("taskDone t2: %v", err)
	}
	d.nudgeMu.Lock()
	nudge, _, _ := d.nudgeTextFor(coordWorker, true, false)
	d.nudgeMu.Unlock()
	if nudge != "" {
		t.Fatalf("origin task done must not leak into Stop hook nudge, got %q", nudge)
	}

	// 校验两个回传 exec 的卡片状态都是 origin_result，且认领第一条时第二条不被合并为 ExecMerged
	exes, _ := d.store.Executions(disc.Key)
	var resExecs []store.Execution
	for _, ex := range exes {
		if cid := d.store.DiscMessageClientID(ex.Message); cid == "origin-result-"+t1ID+"-done" || cid == "origin-result-"+t2ID+"-done" {
			resExecs = append(resExecs, ex)
			card, cerr := d.store.LarkCard("exec", ex.ID)
			if cerr != nil || card.Status != "origin_result" {
				t.Fatalf("expected origin_result lark card for %s, got %+v err=%v", ex.ID, card, cerr)
			}
		}
	}
	if len(resExecs) != 2 {
		t.Fatalf("expected 2 independent origin-result executions, got %d", len(resExecs))
	}
	// 认领第一条 origin-result，确认第二条仍保持 queued 而非 merged（B3 核心验证）
	if _, claimed, err := d.store.ClaimExecution(store.ClaimInput{
		Exec:   resExecs[0].ID,
		TaskID: m.TaskID,
		Reuse:  true,
		Note:   store.Message{ID: store.NewID("m_"), TaskID: m.TaskID, Kind: store.MsgKindNativePrompt, Body: "claim", CreatedAt: time.Now()},
		Render: func(store.ContextSource) (string, []store.ContextEnd) { return "ctx", nil },
		At:     time.Now(),
	}); err != nil || !claimed {
		t.Fatalf("ClaimExecution origin-result 1: claimed=%v err=%v", claimed, err)
	}
	ex2Fresh, err := d.store.Execution(resExecs[1].ID)
	if err != nil || ex2Fresh.State != store.ExecQueued {
		t.Fatalf("second origin-result must not be merged by mergeFollowers, got state=%q err=%v", ex2Fresh.State, err)
	}

	// 等待子终端宽限自动回收
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if s := d.liveSession(t1Worker); s == nil || !s.Running() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if s := d.liveSession(t1Worker); s != nil && s.Running() {
		t.Fatal("expected origin subtask worker terminal to be auto-reclaimed after grace period")
	}

	// 6. 新派发一个子任务用于测试超时熔断与 /new 重置清理（H7）
	res3, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, ReplyTo: "om_alert_1", Title: "单3超时", Spec: "查单3",
	})
	if err != nil {
		t.Fatalf("dispatch 3 failed: %v", err)
	}
	t3ID := res3.(taskInfo).ID
	time.Sleep(discStuckExecTimeout + 30*time.Millisecond)
	d.sweepStuckOriginTasks()
	t3, err := d.store.Task(t3ID)
	if err != nil || t3.Status != store.TaskFailed {
		t.Fatalf("expected stuck origin task t3 failed by timeout, got %+v err=%v", t3, err)
	}

	// 7. 派发第 4 个子任务，测试 /new ResetBinding 同步终止在途子任务并关闭子终端（H7）
	res4, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: coordWorker, Dispatch: true, Role: roBot.Name, ReplyTo: "om_alert_1", Title: "单4重置", Spec: "查单4",
	})
	if err != nil {
		t.Fatalf("dispatch 4 failed: %v", err)
	}
	t4ID := res4.(taskInfo).ID
	t4Worker := res4.(taskInfo).Worker
	if _, err := (larkHost{d: d}).ResetBinding("lbot_1", "oc_triage"); err != nil {
		t.Fatalf("ResetBinding: %v", err)
	}
	t4, err := d.store.Task(t4ID)
	if err != nil || t4.Status != store.TaskStopped {
		t.Fatalf("expected ResetBinding to stop running origin task t4, got %+v err=%v", t4, err)
	}
	if s := d.liveSession(t4Worker); s != nil && s.Running() {
		t.Fatal("expected ResetBinding to close origin task t4 worker terminal")
	}
}

func TestStopExecutionAndDiscStopCascadeCancelOriginSubtasks(t *testing.T) {
	d, w1 := newTestDaemon(t)
	d.disc.settle = 0

	coordBot, err := d.store.SaveBot(store.Bot{
		Name: "猎荒者主控", Agent: "antigravity", Permission: store.BotPermAsk, DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	roBot, err := d.store.SaveBot(store.Bot{
		Name: "飞雪", Agent: "antigravity", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.roleChatOpen(context.Background(), mustJSON(map[string]any{"id": coordBot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: coordBot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		return s, nil
	}
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "agy"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))

	// 场景 1：飞书 StopExecution 停止本轮时，必须同步停止本轮派出的飞雪子任务并关闭其终端
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key, "body": "查单 A",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	m, _ := d.store.Member(member.ID)
	ax1, err := d.store.ActiveExecutionForTask(m.TaskID)
	if err != nil {
		t.Fatalf("active exec 1: %v", err)
	}
	resA, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roBot.Name, Title: "报障 A", Spec: "只读排查 A",
	})
	if err != nil {
		t.Fatalf("dispatch A: %v", err)
	}
	tAID, tAWorker := resA.(taskInfo).ID, resA.(taskInfo).Worker
	if err := (larkHost{d: d}).StopExecution(ax1.ID); err != nil {
		t.Fatalf("StopExecution A: %v", err)
	}
	if tA, err := d.store.Task(tAID); err != nil || tA.Status != store.TaskStopped {
		t.Fatalf("expected StopExecution to stop same-round subtask tA, got %+v err=%v", tA, err)
	}
	if s := d.liveSession(tAWorker); s != nil && s.Running() {
		t.Fatal("expected StopExecution to close same-round subtask tA worker terminal")
	}
	if gotX1, err := d.store.Execution(ax1.ID); err != nil || gotX1.State != store.ExecStopped {
		t.Fatalf("expected x1 state=stopped, got %+v err=%v", gotX1, err)
	}

	// 场景 2：桌面端 discStop 停止本轮时，同样必须级联停止本轮派出的子任务
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key, "body": "查单 B",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	m, _ = d.store.Member(member.ID)
	ax2, err := d.store.ActiveExecutionForTask(m.TaskID)
	if err != nil {
		t.Fatalf("active exec 2: %v", err)
	}
	resB, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roBot.Name, Title: "报障 B", Spec: "只读排查 B",
	})
	if err != nil {
		t.Fatalf("dispatch B: %v", err)
	}
	tBID, tBWorker := resB.(taskInfo).ID, resB.(taskInfo).Worker
	if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": ax2.ID})); err != nil {
		t.Fatalf("discStop B: %v", err)
	}
	if tB, err := d.store.Task(tBID); err != nil || tB.Status != store.TaskStopped {
		t.Fatalf("expected discStop to stop same-round subtask tB, got %+v err=%v", tB, err)
	}
	if s := d.liveSession(tBWorker); s != nil && s.Running() {
		t.Fatal("expected discStop to close same-round subtask tB worker terminal")
	}

	// 场景 3：主会话空闲后仍有后台子任务在途时，StopRunningTasksForDiscussion 应全部停掉
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key, "body": "查单 C",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	m, _ = d.store.Member(member.ID)
	ax3, _ := d.store.ActiveExecutionForTask(m.TaskID)
	resC, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roBot.Name, Title: "报障 C", Spec: "只读排查 C",
	})
	if err != nil {
		t.Fatalf("dispatch C: %v", err)
	}
	tCID, tCWorker := resC.(taskInfo).ID, resC.(taskInfo).Worker
	readAll(t, d, ax3)
	if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
		"task": m.TaskID, "caller": m.Worker, "execution": ax3.ID, "body": "已派单给飞雪",
	})); err != nil {
		t.Fatalf("finish round C: %v", err)
	}
	// 空闲后不应允许继续托管 --dispatch，防止停止瞬间偷跑孤儿子任务
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roBot.Name, Title: "空闲派单", Spec: "应被拒绝",
	}); err == nil {
		t.Fatal("expected managed dispatch without active execution round to be rejected")
	}
	stoppedN, err := (larkHost{d: d}).StopRunningTasksForBinding(store.LarkBinding{DiscussionKey: disc.Key, MemberID: member.ID})
	if err != nil || stoppedN != 1 {
		t.Fatalf("StopRunningTasksForBinding = (%d, %v), want (1, nil)", stoppedN, err)
	}
	if tC, err := d.store.Task(tCID); err != nil || tC.Status != store.TaskStopped {
		t.Fatalf("expected idle stop to stop subtask tC, got %+v err=%v", tC, err)
	}
	if s := d.liveSession(tCWorker); s != nil && s.Running() {
		t.Fatal("expected idle stop to close subtask tC worker terminal")
	}
}

func TestOriginTaskSingleStopAndRetry(t *testing.T) {
	d, w := newTestDaemon(t)
	d.disc.settle = 0

	coordBot, err := d.store.SaveBot(store.Bot{
		Name: "猎荒者主控", Agent: "antigravity", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	roBot, err := d.store.SaveBot(store.Bot{
		Name: "飞雪", Agent: "antigravity", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.roleChatOpen(context.Background(), mustJSON(map[string]any{"id": coordBot.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(ws, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: ws.Path, BotID: coordBot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		return s, nil
	}
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "agy"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))

	lh := larkHost{d: d}
	binding := store.LarkBinding{DiscussionKey: disc.Key, MemberID: member.ID}

	// 同讨论并行派发两单 A、B（各自有独立 origin_exec）
	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{"discussion": disc.Key, "body": "查单 A"})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	m, _ := d.store.Member(member.ID)
	axA, _ := d.store.ActiveExecutionForTask(m.TaskID)
	resA, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roBot.Name, Title: "报障 A", Spec: "只读排查 A",
	})
	if err != nil {
		t.Fatalf("dispatch A: %v", err)
	}
	tAID, tAWorker := resA.(taskInfo).ID, resA.(taskInfo).Worker
	readAll(t, d, axA)
	if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
		"task": m.TaskID, "caller": m.Worker, "execution": axA.ID, "body": "已派单 A",
	})); err != nil {
		t.Fatalf("finish round A: %v", err)
	}
	if s := d.liveSession(m.Worker); s != nil {
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	}

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{"discussion": disc.Key, "body": "查单 B"})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()
	m, _ = d.store.Member(member.ID)
	axB, _ := d.store.ActiveExecutionForTask(m.TaskID)
	if axB.ID == "" {
		t.Fatal("expected active exec B")
	}
	resB, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roBot.Name, Title: "报障 B", Spec: "只读排查 B",
	})
	if err != nil {
		t.Fatalf("dispatch B: %v", err)
	}
	tBID, tBWorker := resB.(taskInfo).ID, resB.(taskInfo).Worker
	readAll(t, d, axB)
	if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
		"task": m.TaskID, "caller": m.Worker, "execution": axB.ID, "body": "已派单 B",
	})); err != nil {
		t.Fatalf("finish round B: %v", err)
	}

	// 1. 即使 binding.MemberID 切换为其他成员（兼容同群 @其他成员 / /role 切换），精准停止 A 仍成功且不影响并行 B
	otherMemberBinding := store.LarkBinding{DiscussionKey: disc.Key, MemberID: "mem_other"}
	refA, stopped, err := lh.StopOriginTask(otherMemberBinding, tAID)
	if err != nil || !stopped || refA.OriginExec != axA.ID {
		t.Fatalf("StopOriginTask(A) = (%+v, %v, %v), want stopped with originExec=%s", refA, stopped, err, axA.ID)
	}
	if tA, _ := d.store.Task(tAID); tA.Status != store.TaskStopped {
		t.Fatalf("expected tA stopped, got %q", tA.Status)
	}
	if s := d.liveSession(tAWorker); s != nil && s.Running() {
		t.Fatal("expected tA worker terminal closed")
	}
	if tB, _ := d.store.Task(tBID); tB.Status != store.TaskRunning {
		t.Fatalf("expected parallel tB still running, got %q", tB.Status)
	}
	if s := d.liveSession(tBWorker); s == nil || !s.Running() {
		t.Fatal("expected parallel tB worker terminal still running")
	}

	// 2. 非主人重试 A：克隆原任务与 origin_exec 拉起全新只读子任务，强制持久化 retry_of 并降级 TrustExternal
	retriedRef, err := lh.RetryOriginTask(binding, tAID, false, "ou_colleague")
	if err != nil {
		t.Fatalf("RetryOriginTask(A): %v", err)
	}
	if retriedRef.ID == "" || retriedRef.ID == tAID || retriedRef.OriginExec != axA.ID || retriedRef.Status != store.TaskRunning {
		t.Fatalf("unexpected retriedRef: %+v", retriedRef)
	}
	newTask, _ := d.store.Task(retriedRef.ID)
	if newTask.Permission != store.BotPermReadOnly || newTask.WorkspaceID != w.ID || newTask.Title != "报障 A" {
		t.Fatalf("retried task lost security or spec snapshot: %+v", newTask)
	}
	newOrigin, oerr := d.store.TaskOrigin(retriedRef.ID)
	if oerr != nil || newOrigin.RetryOf != tAID || newOrigin.Trust != store.TrustExternal || newOrigin.CallerOpenID != "ou_colleague" {
		t.Fatalf("retried origin missing persistent retry_of or external trust downgrade: %+v err=%v", newOrigin, oerr)
	}
	if gotTrust := d.inheritWorkerTrust(newTask.Worker); gotTrust != store.TrustExternal {
		t.Fatalf("inheritWorkerTrust(retried worker) = %q, want %q", gotTrust, store.TrustExternal)
	}
	// 持久化防重：同一旧任务二次重试必须返回 store.ErrRetried
	if _, err := lh.RetryOriginTask(binding, tAID, true, "ou_owner"); !errors.Is(err, store.ErrRetried) {
		t.Fatalf("second RetryOriginTask(A) err = %v, want store.ErrRetried", err)
	}
	// OriginTasksForExec 应同时包含已标记 retried 的旧任务与最新运行任务
	execTasks := lh.OriginTasksForExec(disc.Key, axA.ID)
	if len(execTasks) != 2 || !execTasks[0].Retried || execTasks[1].ID != retriedRef.ID || execTasks[1].Status != store.TaskRunning {
		t.Fatalf("OriginTasksForExec(axA) = %+v, want [retried old, running new]", execTasks)
	}

	// 3. 角色被改成非 readonly 时，禁止通过重试提权
	if _, _, err := lh.StopOriginTask(binding, retriedRef.ID); err != nil {
		t.Fatalf("stop retriedRef: %v", err)
	}
	roBot.Permission = store.BotPermAsk
	if _, err := d.store.SaveBot(roBot); err != nil {
		t.Fatal(err)
	}
	if _, err := lh.RetryOriginTask(binding, retriedRef.ID, true, "ou_owner"); err == nil {
		t.Fatal("expected RetryOriginTask to reject non-readonly role escalation")
	}
	roBot.Permission = store.BotPermReadOnly
	_, _ = d.store.SaveBot(roBot)

	// 4. 讨论归档后禁止重试，返回 store.ErrArchived
	if err := d.store.SetArchived(disc.Key, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := lh.RetryOriginTask(binding, retriedRef.ID, true, "ou_owner"); !errors.Is(err, store.ErrArchived) {
		t.Fatalf("RetryOriginTask on archived discussion err = %v, want store.ErrArchived", err)
	}
}

func TestReadOnlyCoordinatorManagedDispatchAndNoNesting(t *testing.T) {
	d, w := newTestDaemon(t)
	d.disc.settle = 0
	roCoord, err := d.store.SaveBot(store.Bot{
		Name: "只读总调度", Permission: store.BotPermReadOnly, Agent: "antigravity", DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	roWorker, err := d.store.SaveBot(store.Bot{
		Name: "只读排查员", Permission: store.BotPermReadOnly, Agent: "antigravity", DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, err := d.roleChatOpen(context.Background(), mustJSON(map[string]any{"id": roCoord.ID}))
	if err != nil {
		t.Fatal(err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	var launchedEnv []string
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		launchedEnv = slices.Clone(env)
		s, err := d.launchTerminalLocked(w, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: w.Path, BotID: roCoord.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		return s, nil
	}
	fakeBin := t.TempDir()
	fakeAgy := filepath.Join(fakeBin, "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))

	if _, err := d.discPost(context.Background(), mustJSON(map[string]any{
		"discussion": disc.Key,
		"body":       "[Feishu chat_id=oc_triage message_id=om_ro_1]\n新报障测试",
	})); err != nil {
		t.Fatal(err)
	}
	d.dispatchAll()

	m, err := d.store.Member(member.ID)
	if err != nil || m.Worker == "" {
		t.Fatalf("missing readonly coordinator worker: m=%+v err=%v", m, err)
	}
	if !slices.Contains(launchedEnv, "POSSE_DISCUSSION="+disc.Key) || !slices.Contains(launchedEnv, "POSSE_READONLY=1") {
		t.Fatalf("launched readonly coordinator missing POSSE_DISCUSSION or POSSE_READONLY: %v", launchedEnv)
	}
	// 确认恢复启动参数同样保留 POSSE_DISCUSSION 与 POSSE_READONLY=1
	if term, terr := d.store.TerminalResume(m.Worker); terr == nil {
		_, renv := d.restoreLaunchOptions(term, w)
		if !slices.Contains(renv, "POSSE_DISCUSSION="+disc.Key) || !slices.Contains(renv, "POSSE_READONLY=1") {
			t.Fatalf("restoreLaunchOptions missing POSSE_DISCUSSION or POSSE_READONLY: %v", renv)
		}
	}

	// 1. 顶层只读讨论主会话允许 --dispatch 派发只读子 worker
	res, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Dispatch: true, Role: roWorker.Name, Title: "只读单", Spec: "排查",
	})
	if err != nil {
		t.Fatalf("readonly top-level coordinator dispatch failed: %v", err)
	}
	subID := res.(taskInfo).ID
	subWorker := res.(taskInfo).Worker

	// 2. 派出的只读子 worker 严禁嵌套派单
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: subWorker, Dispatch: true, Role: roWorker.Name, Title: "嵌套", Spec: "应拒绝",
	}); err == nil {
		t.Fatal("expected dispatched child worker to be blocked from nesting managed dispatch")
	}

	// 3. 派出的只读子 worker 严禁关闭/操控自己或兄弟任务；顶层只读主调度允许管控自己派出的子任务
	if _, err := d.taskClose(context.Background(), mustJSON(map[string]any{
		"task": subID, "caller": subWorker,
	})); err == nil {
		t.Fatal("expected dispatched child worker to be blocked from closing dispatched task")
	}
	if _, err := d.taskSend(context.Background(), mustJSON(map[string]any{
		"task": subID, "caller": m.Worker, "body": "补充线索",
	})); err != nil {
		t.Fatalf("readonly top-level coordinator taskSend failed: %v", err)
	}
	if _, err := d.taskClose(context.Background(), mustJSON(map[string]any{
		"task": subID, "caller": m.Worker,
	})); err != nil {
		t.Fatalf("readonly top-level coordinator taskClose failed: %v", err)
	}

	// 4. P0-8 回归：只读会话（即使非外部触发）禁止通过非 --dispatch 的 task.start 启动命令或 skip 角色
	skipBot, err := d.store.SaveBot(store.Bot{
		Name: "高权限角色", Permission: store.BotPermSkip, Agent: "antigravity", DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Workspace: w.ID, Command: []string{"true"}, Spec: "escape cmd",
	}); err == nil {
		t.Fatal("expected read-only session non-dispatch command task to be denied")
	}
	if _, err := d.taskStartRun(context.Background(), taskStartParams{
		Caller: m.Worker, Workspace: w.ID, Role: skipBot.Name, Spec: "escape skip role",
	}); err == nil {
		t.Fatal("expected read-only session non-dispatch skip role task to be denied")
	}

	// 5. P0-2 回归：外部触发（TrustExternal）下禁止派发 Codex 只读角色
	codexRO, err := d.store.SaveBot(store.Bot{
		Name: "Codex只读排查员", Permission: store.BotPermReadOnly, Agent: "codex", DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	activeExes, _ := d.store.ActiveExecutions()
	if len(activeExes) > 0 {
		readAll(t, d, activeExes[0])
		if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
			"task": m.TaskID, "caller": m.Worker, "execution": activeExes[0].ID, "body": "完成首轮",
		})); err != nil {
			t.Fatalf("finish round 1: %v", err)
		}
		if s := d.liveSession(m.Worker); s != nil {
			s.SetAgent(host.AgentState{Status: agent.StatusIdle, At: time.Now()})
		}
	}
	extBind := store.LarkBinding{
		ID: "lb_ext_ro", BotID: "lbot_1", ChatID: "oc_ext_ro", ChatType: "group",
		DiscussionKey: disc.Key, MemberID: member.ID, WorkspaceID: w.ID, Agent: "antigravity", Active: true,
	}
	if err := d.store.SaveLarkBinding(extBind); err != nil {
		t.Fatal(err)
	}
	extIDs, err := (larkHost{d: d}).PostFromLarkCaller(extBind, "外部排查请求", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller external: ids=%v err=%v", extIDs, err)
	}
	d.dispatchAll()
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)
	if extExec.Trust != store.TrustExternal {
		t.Fatalf("expected TrustExternal, got %q", extExec.Trust)
	}
	if m2, merr := d.store.Member(member.ID); merr == nil && m2.Worker != "" {
		if _, err := d.taskStartRun(context.Background(), taskStartParams{
			Caller: m2.Worker, Dispatch: true, Role: codexRO.Name, Title: "外部Codex", Spec: "应拒绝",
		}); err == nil {
			t.Fatal("expected external read-only dispatch to codex role to be denied")
		}
	} else {
		t.Fatalf("missing coordinator worker on external round: m=%+v err=%v", m2, merr)
	}
}
