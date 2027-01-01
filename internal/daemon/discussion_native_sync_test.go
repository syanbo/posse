package daemon

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/lark"
	"posse/internal/store"
)

func attachTestLarkGateway(t *testing.T, d *Daemon, w store.Workspace, disc store.Discussion, member store.Member, chatType string, isOwner bool) *nativeLarkTestClient {
	t.Helper()
	fc := &nativeLarkTestClient{}
	botCfg := lark.BotConfig{
		ID:            "lbot_sync_" + chatType,
		Name:          "SyncLarkBot",
		Profile:       "ops",
		Enabled:       true,
		WorkspaceID:   w.ID,
		Agent:         member.Agent,
		DiscussionKey: disc.Key,
		TriggerPolicy: lark.TriggerGroup,
	}
	gw := lark.NewGateway(d.cfg.Home, fc, larkHost{d: d})
	gw.Reload(lark.Config{OwnerOpenID: "ou_owner", Bots: []lark.BotConfig{botCfg}})
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()

	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID:            "lb_sync_" + chatType,
		BotID:         botCfg.ID,
		ChatID:        "oc_" + chatType + "_1",
		ChatType:      chatType,
		DiscussionKey: disc.Key,
		MemberID:      member.ID,
		WorkspaceID:   w.ID,
		Agent:         member.Agent,
		Active:        true,
		IsOwner:       isOwner,
	}); err != nil {
		t.Fatalf("SaveLarkBinding(%s): %v", chatType, err)
	}
	return fc
}

func appendLineFile(t *testing.T, path, line string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func createFakeAgentBins(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	for _, bin := range []string{"claude", "codex", "agy", "grok", "opencode"} {
		p := filepath.Join(binDir, bin)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
}

// TestNativeBotAutoLocalTaskOriginAndZeroLarkOutbound 验证：
// 1. 活跃原生机器人终端调用 taskStart（不传 --dispatch）自动登记纯本地 TaskOrigin（LocalOnly=true, ReplyTo=""）；
// 2. 子任务 done / failed / stopped（taskClose）均经 deliverOriginTaskResult 落本地托管回传卡并派发本地轮次唤醒机器人；
// 3. 无论讨论绑定飞书群（group）还是主人飞书单聊（p2p IsOwner=true），上述全链路对飞书零外发（零发卡、零刷新）；
// 4. 显式 --dispatch 既有语义、并发上限与飞书发卡路径完全不受影响。
func TestNativeBotAutoLocalTaskOriginAndZeroLarkOutbound(t *testing.T) {
	oldMax := maxDispatchedTasksPerDiscussion
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	maxDispatchedTasksPerDiscussion = 1
	discIdleInterruptGrace = 15 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	t.Cleanup(func() {
		maxDispatchedTasksPerDiscussion = oldMax
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
	})
	createFakeAgentBins(t)

	for _, tc := range []struct {
		name     string
		chatType string
		isOwner  bool
	}{
		{name: "feishu_group_bound", chatType: "group", isOwner: false},
		{name: "feishu_p2p_owner_bound", chatType: "p2p", isOwner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, w := newTestDaemon(t)
			d.launcher.Home = d.cfg.Home
			d.disc.settle = 0

			coordBot, err := d.store.SaveBot(store.Bot{
				Name: "NativeCoord", Agent: "claude", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID,
			})
			if err != nil {
				t.Fatal(err)
			}
			roBot, err := d.store.SaveBot(store.Bot{
				Name: "ReadOnlyScout", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID,
			})
			if err != nil {
				t.Fatal(err)
			}

			openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": coordBot.ID}))
			if err != nil {
				t.Fatal(err)
			}
			disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
			member := openRaw.(map[string]any)["member"].(store.Member)
			fc := attachTestLarkGateway(t, d, w, disc, member, tc.chatType, tc.isOwner)

			transcript := filepath.Join(t.TempDir(), "coord.jsonl")
			const coordSID = "sid-coord-local"
			d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
				s, err := d.launchTerminalLocked(ws, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: ws.Path, BotID: coordBot.ID}, env...)
				if err != nil {
					return nil, err
				}
				s.SetAgent(host.AgentState{
					Status:         agent.StatusIdle,
					SessionID:      coordSID,
					TranscriptPath: transcript,
					At:             time.Now(),
				})
				return s, nil
			}

			// 启动原生机器人主控终端（直接走 store 落初始轮次，避免 discPost 在 p2p 下本身触发一次桌面同步卡影响计数基线）
			_, initExecs, _, err := d.store.PostMessageMulti(store.PostInput{
				Discussion: disc.Key, Body: "准备开工", Target: member.ID, Targets: []string{member.ID},
				ClientID: "init-1", At: time.Now(),
			})
			if err != nil || len(initExecs) != 1 {
				t.Fatalf("PostMessageMulti init: %v", err)
			}
			d.dispatchAll()
			mCur, err := d.store.Member(member.ID)
			if err != nil || mCur.Worker == "" {
				t.Fatalf("coordinator worker not bound: %+v err=%v", mCur, err)
			}
			coordWorker := mCur.Worker
			coordSess := d.liveSession(coordWorker)
			// 结算首轮让协调者进入空闲态，随后测试纯本地子任务唤醒
			if _, err := d.store.FinishExecution(store.FinishInput{
				RoundCheck: store.RoundCheck{TaskID: mCur.TaskID, Exec: initExecs[0].ID, Worker: coordWorker},
				Body:       "已就绪",
				Summary:    "已就绪",
				TaskMsg:    store.Message{ID: store.NewID("m_"), TaskID: mCur.TaskID, Kind: "done", Body: "已就绪", Outcome: store.TaskDone, CreatedAt: time.Now()},
				At:         time.Now(),
				SkipAck:    true,
			}); err != nil {
				t.Fatalf("FinishExecution init: %v", err)
			}
			coordSess.resetDiscussionTurn()
			coordSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: coordSID, TranscriptPath: transcript, At: time.Now()})

			// 清空计数基线
			fc.mu.Lock()
			fc.sent = nil
			fc.patched = nil
			fc.mu.Unlock()

			// 1. 原生机器人终端调用 taskStart（不传 --dispatch），自动登记 LocalOnly=true 的 TaskOrigin
			res1, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: coordWorker, Agent: "claude", Title: "本地子任务-成功", Spec: "跑测试",
			})
			if err != nil {
				t.Fatalf("local taskStart #1: %v", err)
			}
			t1 := res1.(taskInfo)
			o1, err := d.store.TaskOrigin(t1.ID)
			if err != nil || !o1.LocalOnly || o1.ReplyTo != "" || o1.DiscussionKey != disc.Key || o1.MemberID != member.ID {
				t.Fatalf("expected auto local TaskOrigin, got %+v err=%v", o1, err)
			}

			// 2. 再启两个非 --dispatch 子任务（分别测 failed 与 stopped），同时验证不占 --dispatch 并发配额（上限=1）
			res2, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: coordWorker, Agent: "claude", Title: "本地子任务-失败", Spec: "编译检查",
			})
			if err != nil {
				t.Fatalf("local taskStart #2: %v", err)
			}
			t2 := res2.(taskInfo)
			res3, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: coordWorker, Agent: "claude", Title: "本地子任务-停止", Spec: "长扫描",
			})
			if err != nil {
				t.Fatalf("local taskStart #3: %v", err)
			}
			t3 := res3.(taskInfo)

			// 飞书侧视图必须彻底屏蔽 LocalOnly 子任务
			h := larkHost{d: d}
			if got := h.RunningTasksForDiscussion(disc.Key); len(got) != 0 {
				t.Fatalf("RunningTasksForDiscussion leaked local tasks: %+v", got)
			}
			if _, ok := h.OriginTaskByID(t1.ID); ok {
				t.Fatalf("OriginTaskByID must hide LocalOnly task %s", t1.ID)
			}

			// 3a. t1 done -> 落本地托管回传卡 + 派发本地执行 + 原生机器人定稿回复 -> 零飞书外发
			if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
				"task": t1.ID, "caller": t1.Worker, "summary": "全部单测通过",
			})); err != nil {
				t.Fatalf("taskDone t1: %v", err)
			}
			d.dispatchAll()

			activeAfterT1, _ := d.store.ActiveExecutions()
			if len(activeAfterT1) != 1 {
				t.Fatalf("expected 1 active local wakeup exec after t1 done, got %+v", activeAfterT1)
			}
			localExec1 := activeAfterT1[0]
			if !d.isLocalOnlyExec(localExec1.ID) {
				t.Fatalf("expected isLocalOnlyExec(%s)=true", localExec1.ID)
			}
			if _, _, _, ok := h.SyncTarget(disc.Key, localExec1.ID, false); ok {
				t.Fatalf("SyncTarget must return false for local-only exec %s even under %s", localExec1.ID, tc.chatType)
			}
			// 模拟原生机器人定稿回复该本地唤醒轮次
			if !d.finalizeNativeBotRound(coordSess, disc, store.Task{ID: mCur.TaskID}, localExec1, "收到，单测已全部通过。") {
				t.Fatalf("finalizeNativeBotRound failed for localExec1")
			}

			// 3b. t2 failed -> 落本地托管回传卡
			if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
				"task": t2.ID, "caller": t2.Worker, "summary": "编译失败", "failed": true,
			})); err != nil {
				t.Fatalf("taskDone t2(failed): %v", err)
			}

			// 3c. t3 stopped（用户通过 taskClose 停止）-> 落本地托管回传卡
			if _, err := d.taskClose(context.Background(), mustJSON(map[string]any{
				"task": t3.ID,
			})); err != nil {
				t.Fatalf("taskClose t3: %v", err)
			}

			// 检查 3 条本地托管回传卡均已落库且 client_id 带 origin-local- 前缀、无 lark_cards 记录
			msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
			foundDone, foundFailed, foundStopped := false, false, false
			for _, msg := range msgs {
				if msg.ClientID == "origin-local-"+t1.ID+"-done" && strings.Contains(msg.Body, "[Managed subtask "+t1.ID+" done]") {
					foundDone = true
				}
				if msg.ClientID == "origin-local-"+t2.ID+"-failed" && strings.Contains(msg.Body, "[Managed subtask "+t2.ID+" failed]") {
					foundFailed = true
				}
				if msg.ClientID == "origin-local-"+t3.ID+"-stopped" && strings.Contains(msg.Body, "[Managed subtask "+t3.ID+" stopped]") {
					foundStopped = true
				}
			}
			if !foundDone || !foundFailed || !foundStopped {
				t.Fatalf("missing local origin cards: done=%v failed=%v stopped=%v", foundDone, foundFailed, foundStopped)
			}
			if _, err := d.store.LarkCard("exec", localExec1.ID); err == nil {
				t.Fatalf("local-only exec %s must not save lark_card", localExec1.ID)
			}

			// 3b & 3c. 确认 failed 与 stopped 的本地唤醒轮次同样被 isLocalOnlyExec 隔离，结算后依然零飞书外发
			for _, label := range []string{"failed-wakeup", "stopped-wakeup"} {
				coordSess.resetDiscussionTurn()
				coordSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: coordSID, TranscriptPath: transcript, At: time.Now()})
				d.dispatchAll()
				activeLoop, _ := d.store.ActiveExecutions()
				if len(activeLoop) != 1 {
					t.Fatalf("%s: expected 1 active local wakeup exec, got %+v", label, activeLoop)
				}
				if !d.isLocalOnlyExec(activeLoop[0].ID) {
					t.Fatalf("%s: expected isLocalOnlyExec(%s)=true", label, activeLoop[0].ID)
				}
				if _, _, _, ok := h.SyncTarget(disc.Key, activeLoop[0].ID, false); ok {
					t.Fatalf("%s: SyncTarget must return false for local-only exec %s", label, activeLoop[0].ID)
				}
				if !d.finalizeNativeBotRound(coordSess, disc, store.Task{ID: mCur.TaskID}, activeLoop[0], "已处理 "+label) {
					t.Fatalf("%s: finalizeNativeBotRound failed", label)
				}
			}

			// 异步 goroutine 稍等后断言飞书零外发
			time.Sleep(40 * time.Millisecond)
			fc.mu.Lock()
			sentCount := len(fc.sent)
			patchedCount := len(fc.patched)
			fc.mu.Unlock()
			if sentCount != 0 || patchedCount != 0 {
				t.Fatalf("expected ZERO Feishu outbound for local-only subtasks under %s, got sent=%d patched=%d", tc.chatType, sentCount, patchedCount)
			}

			// 4. 验证显式 --dispatch 既有语义完全不受影响：
			//    发起一条飞书轮次并进入 active，验证在额外 LocalOnly 子任务并存时仍可正常派 1 个（上限=1）、第 2 个被上限拦截，且 LocalOnly=false + SyncTarget=true
			_, feishuExecs, _, err := d.store.PostMessageMulti(store.PostInput{
				Discussion: disc.Key, Body: "[Feishu chat_id=oc_group_1 message_id=om_req_1]\n排查线上告警",
				Target: member.ID, Targets: []string{member.ID}, ClientID: "lark-req-1", At: time.Now(),
			})
			if err != nil || len(feishuExecs) != 1 {
				t.Fatalf("PostMessageMulti feishu req: %v", err)
			}
			_ = d.store.SaveLarkCard(store.LarkCard{
				Kind: "exec", RefID: feishuExecs[0].ID, BotID: "lbot_sync_" + tc.chatType,
				ChatID: "oc_" + tc.chatType + "_1", ReplyTo: "om_req_1", DiscussionKey: disc.Key, Status: "active",
			})
			coordSess.resetDiscussionTurn()
			coordSess.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: coordSID, TranscriptPath: transcript, At: time.Now()})
			d.dispatchAll()

			// 再开 1 个 LocalOnly 子任务，验证它不挤占 --dispatch 并发配额（上限=1）
			if _, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: coordWorker, Agent: "claude", Title: "额外本地子任务", Spec: "local parallel",
			}); err != nil {
				t.Fatalf("local taskStart while active: %v", err)
			}

			dispRes, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: coordWorker, Dispatch: true, Bot: roBot.Name, Title: "飞书托管排查", Spec: "只读排查",
			})
			if err != nil {
				t.Fatalf("explicit --dispatch failed: %v", err)
			}
			dispTask := dispRes.(taskInfo)
			dispOrig, err := d.store.TaskOrigin(dispTask.ID)
			if err != nil || dispOrig.LocalOnly || dispOrig.ReplyTo != "om_req_1" {
				t.Fatalf("explicit --dispatch origin mismatch: %+v err=%v", dispOrig, err)
			}
			// 第 2 个显式 --dispatch 必须触发并发上限（1/1）
			if _, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: coordWorker, Dispatch: true, Bot: roBot.Name, Title: "超限排查", Spec: "should block",
			}); err == nil {
				t.Fatal("expected 2nd explicit --dispatch to be blocked by limit=1")
			}
			// 显式 --dispatch 完成时写入 origin-result- 并登记 lark_card(origin_result) 且 SyncTarget=true
			if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
				"task": dispTask.ID, "caller": dispTask.Worker, "summary": "已定位根因",
			})); err != nil {
				t.Fatalf("taskDone dispTask: %v", err)
			}
			allExecs, _ := d.store.Executions(disc.Key)
			foundManagedCard := false
			for _, ex := range allExecs {
				if d.store.DiscMessageClientID(ex.Message) == "origin-result-"+dispTask.ID+"-done" {
					if card, cerr := d.store.LarkCard("exec", ex.ID); cerr == nil && card.Status == "origin_result" && card.ReplyTo == "om_req_1" {
						if _, _, _, ok := h.SyncTarget(disc.Key, ex.ID, false); ok {
							foundManagedCard = true
						}
					}
				}
			}
			if !foundManagedCard {
				t.Fatal("expected explicit --dispatch result to register origin_result lark_card and pass SyncTarget")
			}
		})
	}
}

// setupNativeBotTestEnv 启动带存活原生机器人 worker 的测试环境（支持不同 agent 与自定义 transcript 路径）。
func setupNativeBotTestEnv(t *testing.T, agentName, sid, transcript string) (*Daemon, store.Workspace, store.Discussion, store.Member, *session) {
	t.Helper()
	d, w := newTestDaemon(t)
	d.disc.settle = 0
	bot, err := d.store.SaveBot(store.Bot{
		Name: "SyncBot-" + agentName, Agent: agentName, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatalf("SaveBot: %v", err)
	}
	openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(ws, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: ws.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		s.SetAgent(host.AgentState{
			Status:         agent.StatusIdle,
			SessionID:      sid,
			TranscriptPath: transcript,
			At:             time.Now(),
		})
		return s, nil
	}

	// 启动 worker 并快速结清首条初始化轮次，留下存活空闲 worker
	_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "初始化会话", Target: member.ID, Targets: []string{member.ID},
		ClientID: "boot-init-1", At: time.Now(),
	})
	if err != nil || len(xs) != 1 {
		t.Fatalf("PostMessageMulti boot: %v", err)
	}
	d.dispatchAll()
	m, err := d.store.Member(member.ID)
	if err != nil || m.Worker == "" {
		t.Fatalf("worker not bound: %+v err=%v", m, err)
	}
	s := d.liveSession(m.Worker)
	if s == nil {
		t.Fatal("missing live worker session")
	}
	if _, err := d.store.FinishExecution(store.FinishInput{
		RoundCheck: store.RoundCheck{TaskID: m.TaskID, Exec: xs[0].ID, Worker: s.ID},
		Body:       "初始化完成",
		Summary:    "初始化完成",
		TaskMsg:    store.Message{ID: store.NewID("m_"), TaskID: m.TaskID, Kind: "done", Body: "初始化完成", Outcome: store.TaskDone, CreatedAt: time.Now()},
		At:         time.Now(),
		SkipAck:    true,
	}); err != nil {
		t.Fatalf("FinishExecution boot: %v", err)
	}
	s.resetDiscussionTurn()
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: sid, TranscriptPath: transcript, At: time.Now()})
	// 清理首轮初始化产生的测试辅助 digest，使测试从干净基线开始
	_, _ = d.store.InsertLocalSyncedTurns(store.InsertLocalSyncedTurnsInput{
		Discussion: disc.Key, MemberID: m.ID, SessionID: "", TurnKey: "", Offset: 0,
		ConsumeDigests: []store.NativeSyncDigestMatch{
			{Role: store.NativeSyncRoleUser, Digest: store.NativeSyncDigest("初始化会话")},
		},
		At: time.Now(),
	})
	m, _ = d.store.Member(member.ID)
	return d, w, disc, m, s
}

// TestNativeBotTerminalDirectInputSyncAndZeroLarkOutbound 验证：
// 用户在原生机器人终端直接输入一轮对话（含中间工具步骤与最终纯文本回复）->
// 1. 自动回写 DiscUser + 最终 DiscReply（过滤掉工具前导过程播报）；
// 2. 绝不创建 disc_executions（dispatchAll 后无自触发死循环）；
// 3. 即使绑定主人飞书 p2p 单聊也零飞书外发。
func TestNativeBotTerminalDirectInputSyncAndZeroLarkOutbound(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "claude-direct.jsonl")
	const sid = "claude-sid-direct-1"
	d, w, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)
	fc := attachTestLarkGateway(t, d, w, disc, m, "p2p", true)

	// 先建立空基线
	d.syncNativeBotSessions()

	execsBefore, _ := d.store.Executions(disc.Key)
	revBefore := func() int64 { dd, _ := d.store.Discussion(disc.Key); return dd.Rev }()

	// 1. 用户在终端直输问题并进入 working 态，中间先产出 tool_use 前导语 + tool_result
	s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: sid, TranscriptPath: transcript, At: time.Now()})
	appendLineFile(t, transcript, `{"type":"user","uuid":"u-dir-1","timestamp":"2026-12-30T10:00:00Z","message":{"role":"user","content":"帮我查一下端口配置"}}`)
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-pre-1","timestamp":"2026-12-30T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"我先读一下配置文件..."},{"type":"tool_use","id":"call_1","name":"Read","input":{"path":"config.go"}}]}}`)
	appendLineFile(t, transcript, `{"type":"user","uuid":"t-res-1","timestamp":"2026-12-30T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"port=6789"}]}}`)
	d.syncNativeBotSessionFor(m, s, true)

	// 此时仅用户问题已落盘，中间工具前导语绝不能提前当回复写入
	msgsMid, _ := d.store.DiscMessages(disc.Key, 0, 50)
	var midUsers, midReplies []string
	for _, msg := range msgsMid {
		if strings.HasPrefix(msg.ClientID, store.NativeSyncClientPrefix) {
			if msg.Kind == store.DiscUser {
				midUsers = append(midUsers, msg.Body)
			} else if msg.Kind == store.DiscReply {
				midReplies = append(midReplies, msg.Body)
			}
		}
	}
	if len(midUsers) != 1 || midUsers[0] != "帮我查一下端口配置" || len(midReplies) != 0 {
		t.Fatalf("while working expected [user] and 0 replies, got users=%v replies=%v", midUsers, midReplies)
	}

	// 2. Agent 写出最终答复并回到 idle
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-fin-1","timestamp":"2026-12-30T10:00:03Z","message":{"role":"assistant","content":[{"type":"text","text":"默认监听端口是 6789。"}]}}`)
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sid, TranscriptPath: transcript, At: time.Now()})
	d.syncNativeBotSessionFor(m, s, true)

	// 再次同步与 dispatchAll 确认零重复、零自触发死循环
	d.syncNativeBotSessionFor(m, s, true)
	d.dispatchAll()

	msgsAfter, _ := d.store.DiscMessages(disc.Key, 0, 50)
	var syncedUsers, syncedReplies []string
	for _, msg := range msgsAfter {
		if strings.HasPrefix(msg.ClientID, store.NativeSyncClientPrefix) {
			if msg.Kind == store.DiscUser {
				syncedUsers = append(syncedUsers, msg.Body)
			} else if msg.Kind == store.DiscReply {
				syncedReplies = append(syncedReplies, msg.Body)
			}
		}
	}
	if len(syncedUsers) != 1 || syncedUsers[0] != "帮我查一下端口配置" {
		t.Fatalf("synced users = %v, want [帮我查一下端口配置]", syncedUsers)
	}
	if len(syncedReplies) != 1 || syncedReplies[0] != "默认监听端口是 6789。" {
		t.Fatalf("synced replies = %v, want [默认监听端口是 6789。]", syncedReplies)
	}
	execsAfter, _ := d.store.Executions(disc.Key)
	if len(execsAfter) != len(execsBefore) {
		t.Fatalf("reverse sync must not create disc_executions: before=%d after=%d", len(execsBefore), len(execsAfter))
	}
	if dd, _ := d.store.Discussion(disc.Key); dd.Rev <= revBefore {
		t.Fatalf("expected discussion rev bumped: %d -> %d", revBefore, dd.Rev)
	}

	time.Sleep(30 * time.Millisecond)
	fc.mu.Lock()
	sent, patched := len(fc.sent), len(fc.patched)
	fc.mu.Unlock()
	if sent != 0 || patched != 0 {
		t.Fatalf("terminal direct sync must not emit Feishu messages even on p2p owner DM: sent=%d patched=%d", sent, patched)
	}
}

// TestNativeBotPosseInjectedDedupAllTerminalStates 验证 Posse 注入回合在 done / stopped / interrupted 三种终态下，
// 均经摘要去重只推进三元游标、绝不双写（含 posse-lark 剥离与晚刷盘竞态），且后续终端直输回合仍可正常同步。
func TestNativeBotPosseInjectedDedupAllTerminalStates(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	oldWaits := nativeReplyRetryWaits
	oldSoft := discSoftStopFallbackTimeout
	discIdleInterruptGrace = 15 * time.Millisecond
	nativeReplyRetryWaits = []time.Duration{5 * time.Millisecond}
	discSoftStopFallbackTimeout = 500 * time.Millisecond
	t.Cleanup(func() {
		discIdleInterruptGrace = oldGrace
		nativeReplyRetryWaits = oldWaits
		discSoftStopFallbackTimeout = oldSoft
	})

	transcript := filepath.Join(t.TempDir(), "claude-dedup.jsonl")
	const sid = "claude-sid-dedup-1"
	d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)

	// 先建立已对齐基线
	appendLineFile(t, transcript, `{"type":"user","uuid":"u-base","timestamp":"2026-12-30T10:00:00Z","message":{"role":"user","content":"旧基线消息"}}`)
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-base","timestamp":"2026-12-30T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"旧基线答复"}]}}`)
	d.syncNativeBotSessionFor(m, s, true)

	countSynced := func() (users, replies int) {
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 100)
		for _, msg := range msgs {
			if strings.HasPrefix(msg.ClientID, store.NativeSyncClientPrefix) {
				if msg.Kind == store.DiscUser {
					users++
				} else if msg.Kind == store.DiscReply {
					replies++
				}
			}
		}
		return
	}

	// --- 终态 1: done（含 posse-lark 尾块剥离 + 定稿后延迟落盘）---
	_, xs1, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "Posse 注入轮次 1", Target: m.ID, Targets: []string{m.ID},
		ClientID: "posse-r1", At: time.Now(),
	})
	if err != nil || len(xs1) != 1 {
		t.Fatalf("post r1: %v", err)
	}
	d.dispatchAll()
	rawReply1 := "这是正式答复。\n\n```posse-lark\n{\"actions\":[\"继续\"]}\n```"
	if !d.finalizeNativeBotRound(s, disc, store.Task{ID: m.TaskID}, xs1[0], rawReply1) {
		t.Fatal("finalizeNativeBotRound r1 failed")
	}
	// 模拟 CLI 在定稿后才将 user + 原始含 posse-lark 尾块的 assistant 刷盘
	appendLineFile(t, transcript, `{"type":"user","uuid":"u-p1","timestamp":"2026-12-30T10:01:00Z","message":{"role":"user","content":"Posse 注入轮次 1"}}`)
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-p1","timestamp":"2026-12-30T10:01:01Z","message":{"role":"assistant","content":[{"type":"text","text":"这是正式答复。\n\n`+"```"+`posse-lark\n{\"actions\":[\"继续\"]}\n`+"```"+`"}]}}`)
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: sid, TranscriptPath: transcript, At: time.Now()})
	d.syncNativeBotSessionFor(m, s, true)

	if u, r := countSynced(); u != 0 || r != 0 {
		t.Fatalf("done round must not double-write, got synced users=%d replies=%d", u, r)
	}

	// --- 终态 2: stopped（用户软停，transcript 中已有注入 user 与半截 assistant）---
	_, xs2, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "Posse 注入轮次 2（将软停）", Target: m.ID, Targets: []string{m.ID},
		ClientID: "posse-r2", At: time.Now(),
	})
	if err != nil || len(xs2) != 1 {
		t.Fatalf("post r2: %v", err)
	}
	d.dispatchAll()
	x2Active, err := d.store.Execution(xs2[0].ID)
	if err != nil || x2Active.State != store.ExecRunning {
		t.Fatalf("expected x2 running, got %+v err=%v", x2Active, err)
	}
	// 标记提示已送达且终端已进入本轮工作态，准确模拟“已接单并在生成半截回复期间被用户软停”。
	if pending, _ := d.store.Inbox(store.Inbox{TaskID: x2Active.TaskID, Unread: true, Unnudged: true}); len(pending) > 0 {
		ids := make([]string, len(pending))
		for i, pm := range pending {
			ids[i] = pm.ID
		}
		d.store.MarkNudged(ids, time.Now())
	}
	s.noteBusy(time.Now())
	appendLineFile(t, transcript, `{"type":"user","uuid":"u-p2","timestamp":"2026-12-30T10:02:00Z","message":{"role":"user","content":"Posse 注入轮次 2（将软停）"}}`)
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-p2","timestamp":"2026-12-30T10:02:01Z","message":{"role":"assistant","content":[{"type":"text","text":"只写了一半就被软停的回复..."}]}}`)
	if err := d.stopActiveExecution(context.Background(), x2Active, stopExecOptions{mode: stopExecUser, pauseLocalQueue: true, skipKick: true}); err != nil {
		t.Fatalf("stopActiveExecution r2: %v", err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: sid, TranscriptPath: transcript, At: time.Now()})
	d.syncNativeBotSessionFor(m, s, true)

	if u, r := countSynced(); u != 0 || r != 0 {
		t.Fatalf("stopped round must not double-write, got synced users=%d replies=%d", u, r)
	}

	// --- 终态 3: interrupted（终端内 Esc 中断，transcript 中已有注入 user 与半截 assistant）---
	_, xs3, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "Posse 注入轮次 3（将中断）", Target: m.ID, Targets: []string{m.ID},
		ClientID: "posse-r3", At: time.Now(),
	})
	if err != nil || len(xs3) != 1 {
		t.Fatalf("post r3: %v", err)
	}
	d.dispatchAll()
	appendLineFile(t, transcript, `{"type":"user","uuid":"u-p3","timestamp":"2026-12-30T10:03:00Z","message":{"role":"user","content":"Posse 注入轮次 3（将中断）"}}`)
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-p3","timestamp":"2026-12-30T10:03:01Z","message":{"role":"assistant","content":[{"type":"text","text":"中断前输出的半截内容"}]}}`)
	s.noteBusy(time.Now())
	time.Sleep(5 * time.Millisecond)
	intrAt := time.Now()
	s.noteInterrupt(intrAt)
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Interrupt", SessionID: sid, TranscriptPath: transcript, At: intrAt})
	s.noteIdle(intrAt)
	time.Sleep(discIdleInterruptGrace + 10*time.Millisecond)
	d.checkDiscWorkerIdle(s, 0, intrAt)
	if x3After, _ := d.store.Execution(xs3[0].ID); x3After.State != store.ExecInterrupted {
		t.Fatalf("expected x3 interrupted, got %+v", x3After)
	}
	d.syncNativeBotSessionFor(m, s, true)

	if u, r := countSynced(); u != 0 || r != 0 {
		t.Fatalf("interrupted round must not double-write, got synced users=%d replies=%d", u, r)
	}

	// --- 随后用户在终端真正直输一轮：必须正常同步 ---
	appendLineFile(t, transcript, `{"type":"user","uuid":"u-real","timestamp":"2026-12-30T10:04:00Z","message":{"role":"user","content":"现在我在终端直接问一句"}}`)
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-real","timestamp":"2026-12-30T10:04:01Z","message":{"role":"assistant","content":[{"type":"text","text":"收到你的终端直输。"}]}}`)
	d.syncNativeBotSessionFor(m, s, true)

	if u, r := countSynced(); u != 1 || r != 1 {
		t.Fatalf("subsequent manual terminal turn should sync [1 user, 1 reply], got users=%d replies=%d", u, r)
	}
}

// TestNativeBotSyncRestartRewriteAndNoHistoryDump 验证：
//  1. 已有历史对话的会话首次启用同步只对齐基线，零历史倒灌；
//  2. 无原生 UUID 行（Codex line-<offset>）在常驻进程重启 + 文件原地重写导致字节偏移全部漂移后，
//     凭 sha256(role+"\x00"+createdAtMs+"\x00"+normalizedText) 稳定幂等键实现零重复、仅同步新增回合。
func TestNativeBotSyncRestartRewriteAndNoHistoryDump(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "rollout-codex.jsonl")
	const sid = "codex-sid-rewrite-1"
	d, _, disc, m, s := setupNativeBotTestEnv(t, "codex", sid, transcript)

	// 预先写入 2 轮旧历史（无 UUID）
	histLines := []string{
		`{"timestamp":"2026-12-30T09:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"历史旧问题 1"}}`,
		`{"timestamp":"2026-12-30T09:00:05Z","type":"event_msg","payload":{"type":"agent_message","message":"历史旧答复 1"}}`,
		`{"timestamp":"2026-12-30T09:01:00Z","type":"event_msg","payload":{"type":"user_message","message":"历史旧问题 2"}}`,
		`{"timestamp":"2026-12-30T09:01:05Z","type":"event_msg","payload":{"type":"agent_message","message":"历史旧答复 2"}}`,
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(histLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 首次同步：基线对齐，历史零倒灌
	d.syncNativeBotSessionFor(m, s, true)
	collectSynced := func() []store.DiscMessage {
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 100)
		var out []store.DiscMessage
		for _, msg := range msgs {
			if strings.HasPrefix(msg.ClientID, store.NativeSyncClientPrefix) {
				out = append(out, msg)
			}
		}
		return out
	}
	if got := collectSynced(); len(got) != 0 {
		t.Fatalf("baseline must not dump history, got %d synced messages", len(got))
	}

	// 追加第 3 轮终端直输（无 UUID）
	turn3 := []string{
		`{"timestamp":"2026-12-30T09:02:00Z","type":"event_msg","payload":{"type":"user_message","message":"直输问题 3"}}`,
		`{"timestamp":"2026-12-30T09:02:05Z","type":"event_msg","payload":{"type":"agent_message","message":"直输答复 3"}}`,
	}
	for _, ln := range turn3 {
		appendLineFile(t, transcript, ln)
	}
	d.syncNativeBotSessionFor(m, s, true)
	if got := collectSynced(); len(got) != 2 || got[0].Body != "直输问题 3" || got[1].Body != "直输答复 3" {
		t.Fatalf("expected turn 3 synced, got %+v", got)
	}

	// 模拟常驻进程重启（清空全部内存 Follower/sync state，仅保留 SQLite 持久化三元游标）
	// 同时整文件重写（前置填充元数据令所有行的字节偏移全面漂移）并追加第 4 轮
	d.dropNativeBotSync(m.ID)
	padding := `{"timestamp":"2026-12-30T08:59:59Z","type":"session_meta","payload":{"id":"` + sid + `","note":"` + strings.Repeat("pad-", 40) + `"}}`
	turn4 := []string{
		`{"timestamp":"2026-12-30T09:03:00Z","type":"event_msg","payload":{"type":"user_message","message":"重启重写后的问题 4"}}`,
		`{"timestamp":"2026-12-30T09:03:05Z","type":"event_msg","payload":{"type":"agent_message","message":"重启重写后的答复 4"}}`,
	}
	rewritten := append([]string{padding}, histLines...)
	rewritten = append(rewritten, turn3...)
	rewritten = append(rewritten, turn4...)
	if err := os.WriteFile(transcript, []byte(strings.Join(rewritten, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 重启后首次同步：零历史倒灌、零第 3 轮双写、精准同步第 4 轮
	d.syncNativeBotSessionFor(m, s, true)
	got := collectSynced()
	if len(got) != 4 {
		t.Fatalf("after restart+rewrite expected 4 synced msgs (turn3+turn4), got %d: %+v", len(got), got)
	}
	if got[2].Body != "重启重写后的问题 4" || got[3].Body != "重启重写后的答复 4" {
		t.Fatalf("unexpected turn 4 synced bodies: %q / %q", got[2].Body, got[3].Body)
	}
}

// TestNativeBotSyncMultiAgentAdapters 覆盖 OpenCode SQLite seq、Antigravity step_index 回退与前台锁抖动、
// 以及 Grok 专用 chat_history.jsonl / Stop hook 路径（明确验证绝不读取 agent-transcripts/*.jsonl）。
func TestNativeBotSyncMultiAgentAdapters(t *testing.T) {
	t.Run("opencode_sqlite_seq", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "opencode.db")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		schema := `
		CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, slug TEXT NOT NULL,
			directory TEXT NOT NULL, title TEXT, version TEXT NOT NULL, cost REAL DEFAULT 0 NOT NULL,
			tokens_input INTEGER DEFAULT 0 NOT NULL, tokens_output INTEGER DEFAULT 0 NOT NULL,
			tokens_reasoning INTEGER DEFAULT 0 NOT NULL, tokens_cache_read INTEGER DEFAULT 0 NOT NULL,
			tokens_cache_write INTEGER DEFAULT 0 NOT NULL, model TEXT, time_created INTEGER NOT NULL,
			time_updated INTEGER NOT NULL, time_archived INTEGER
		);
		CREATE TABLE session_message (
			id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL,
			time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL
		);
		CREATE TABLE session_part (
			message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
			type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL,
			data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal)
		);`
		if _, err := db.Exec(schema); err != nil {
			t.Fatal(err)
		}
		const sid = "ses_oc_sync_1"
		if _, err := db.Exec(`
			INSERT INTO session_v2(id,project_id,slug,directory,title,version,time_created,time_updated)
			VALUES(?,'p1','s','/tmp/p','OC','2.5',1700000000000,1700000010000);
			INSERT INTO session_message(id,session_id,type,seq,time_created,time_updated,data) VALUES
			('msg_old_u',?,'user',1,1700000001000,1700000001000,'{"text":"旧 OpenCode 问题","files":[]}'),
			('msg_old_a',?,'assistant',2,1700000002000,1700000002000,'{}');
			INSERT INTO session_part(message_id,session_id,ordinal,type,time_created,time_updated,data) VALUES
			('msg_old_a',?,0,'text',1700000002500,1700000002500,'{"type":"text","text":"旧 OpenCode 答复"}');
		`, sid, sid, sid, sid); err != nil {
			t.Fatal(err)
		}

		virtualPath := dbPath + "#" + sid
		d, _, disc, m, s := setupNativeBotTestEnv(t, "opencode", sid, virtualPath)

		// 首拍基线对齐，不倒灌旧 SQLite 消息
		d.syncNativeBotSessionFor(m, s, true)
		if msgs, _ := d.store.DiscMessages(disc.Key, 0, 50); countSyncedMsgs(msgs) != 0 {
			t.Fatalf("opencode baseline dumped history: %+v", msgs)
		}

		// 插入新 seq 3/4 回合
		if _, err := db.Exec(`
			INSERT INTO session_message(id,session_id,type,seq,time_created,time_updated,data) VALUES
			('msg_new_u',?,'user',3,1700000003000,1700000003000,'{"text":"OpenCode 终端直输","files":[]}'),
			('msg_new_a',?,'assistant',4,1700000004000,1700000004000,'{}');
			INSERT INTO session_part(message_id,session_id,ordinal,type,time_created,time_updated,data) VALUES
			('msg_new_a',?,0,'text',1700000004500,1700000004500,'{"type":"text","text":"OpenCode 终端答复"}');
		`, sid, sid, sid); err != nil {
			t.Fatal(err)
		}
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "OpenCode 终端直输" || synced[1].Body != "OpenCode 终端答复" {
			t.Fatalf("opencode synced = %+v", synced)
		}
	})

	t.Run("antigravity_rewind_and_lock_jitter", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "transcript_full.jsonl")
		const sid = "agy-sid-sync-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "antigravity", sid, transcript)

		// 1. 建立空基线后写入 step 0..3（两轮对话）
		d.syncNativeBotSessionFor(m, s, true)
		appendLineFile(t, transcript, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-30T10:00:00Z","content":"<USER_REQUEST>第一轮提问</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:00:01Z","content":"第一轮答复"}`)
		appendLineFile(t, transcript, `{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-30T10:00:02Z","content":"<USER_REQUEST>旧分支提问</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:00:03Z","content":"旧分支答复"}`)
		// 模拟前台锁抖动：presence 目录无当前前台锁文件，但 AgentState.SessionID 仍保留 -> 不得误重置会话
		d.syncNativeBotSessionFor(m, s, true)

		msgs1, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if got := filterSyncedMsgs(msgs1); len(got) != 4 {
			t.Fatalf("expected 4 agy msgs before rewind, got %d: %+v", len(got), got)
		}

		// 2. 追加 step_index 回退分支（回退到 step 2，写入新分支对话）
		appendLineFile(t, transcript, `{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-30T10:01:02Z","content":"<USER_REQUEST>回退后的新分支提问</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:01:03Z","content":"回退后的新分支答复"}`)
		d.syncNativeBotSessionFor(m, s, true)

		msgs2, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced2 := filterSyncedMsgs(msgs2)
		if len(synced2) != 6 {
			t.Fatalf("after agy rewind expected 6 msgs (no dup of turn 1 + new branch turn), got %d: %+v", len(synced2), synced2)
		}
		if synced2[4].Body != "回退后的新分支提问" || synced2[5].Body != "回退后的新分支答复" {
			t.Fatalf("unexpected agy rewound msgs: %q / %q", synced2[4].Body, synced2[5].Body)
		}
	})

	t.Run("grok_chat_history_never_reads_agent_transcripts", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		const sid = "grok-sid-hist-1"

		// 构造有毒的 agent-transcripts/<sid>/<sid>.jsonl（混有英文推理），并故意把它设为终端上报路径
		poisonDir := filepath.Join(fakeHome, ".cursor", "projects", "work", "agent-transcripts", sid)
		if err := os.MkdirAll(poisonDir, 0o755); err != nil {
			t.Fatal(err)
		}
		poisonPath := filepath.Join(poisonDir, sid+".jsonl")
		appendLineFile(t, poisonPath, `{"role":"user","message":{"content":[{"type":"text","text":"POISON_USER_NEVER_READ"}]}}`)
		appendLineFile(t, poisonPath, `{"role":"assistant","message":{"content":[{"type":"text","text":"ENGLISH_REASONING_LEAK_MUST_NEVER_BE_READ"}]}}`)

		// 构造干净的 ~/.grok/sessions/proj/<sid>/chat_history.jsonl（含 1 条历史基线）
		histDir := filepath.Join(fakeHome, ".grok", "sessions", "proj", sid)
		if err := os.MkdirAll(histDir, 0o755); err != nil {
			t.Fatal(err)
		}
		chatHist := filepath.Join(histDir, "chat_history.jsonl")
		appendLineFile(t, chatHist, `{"type":"user","prompt_index":1,"content":"<user_query>\n历史 Grok 提问\n</user_query>"}`)
		appendLineFile(t, chatHist, `{"type":"reasoning","summary":[{"text":"INTERNAL_REASONING_SKIP"}]}`)
		appendLineFile(t, chatHist, `{"type":"assistant","content":"历史 Grok 答复"}`)

		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, poisonPath)

		// 首拍基线对齐，历史不倒灌且绝不读 poisonPath
		d.syncNativeBotSessionFor(m, s, true)
		if msgs, _ := d.store.DiscMessages(disc.Key, 0, 50); countSyncedMsgs(msgs) != 0 {
			t.Fatalf("grok baseline must not dump history or poison transcript: %+v", msgs)
		}

		// 追加第 2 轮终端直输（含 reasoning 与 tool_calls 过程步 + 最终答复）
		appendLineFile(t, chatHist, `{"type":"user","prompt_index":2,"content":"<user_query>\nGrok 终端直输提问\n</user_query>"}`)
		appendLineFile(t, chatHist, `{"type":"reasoning","summary":[{"text":"SHOULD_BE_IGNORED_REASONING"}]}`)
		appendLineFile(t, chatHist, `{"type":"assistant","content":"先调工具看看","tool_calls":[{"id":"c1","name":"shell","arguments":"{}"}]}`)
		appendLineFile(t, chatHist, `{"type":"tool_result","tool_call_id":"c1","content":"ok"}`)
		appendLineFile(t, chatHist, `{"type":"assistant","content":"Grok 干净最终答复"}`)
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "Grok 终端直输提问" || synced[1].Body != "Grok 干净最终答复" {
			t.Fatalf("grok chat_history synced = %+v", synced)
		}
		for _, msg := range msgs {
			if strings.Contains(msg.Body, "ENGLISH_REASONING_LEAK") || strings.Contains(msg.Body, "SHOULD_BE_IGNORED_REASONING") || strings.Contains(msg.Body, "POISON_USER") {
				t.Fatalf("grok leaked forbidden content: %q", msg.Body)
			}
		}

		// 验证 chat_history.jsonl 发生压缩裁剪（删掉旧第 1 轮，仅留第 2 轮并追加第 3 轮）时零重复且精准同步第 3 轮
		compacted := strings.Join([]string{
			`{"type":"user","prompt_index":2,"content":"<user_query>\nGrok 终端直输提问\n</user_query>"}`,
			`{"type":"assistant","content":"Grok 干净最终答复"}`,
			`{"type":"user","prompt_index":3,"content":"<user_query>\n压缩后的 Grok 提问\n</user_query>"}`,
			`{"type":"assistant","content":"压缩后的 Grok 答复"}`,
		}, "\n") + "\n"
		if err := os.WriteFile(chatHist, []byte(compacted), 0o600); err != nil {
			t.Fatal(err)
		}
		d.syncNativeBotSessionFor(m, s, true)
		msgsAfterCompact, _ := d.store.DiscMessages(disc.Key, 0, 50)
		syncedAfterCompact := filterSyncedMsgs(msgsAfterCompact)
		if len(syncedAfterCompact) != 4 || syncedAfterCompact[2].Body != "压缩后的 Grok 提问" || syncedAfterCompact[3].Body != "压缩后的 Grok 答复" {
			t.Fatalf("grok compacted synced = %+v", syncedAfterCompact)
		}
	})

	t.Run("grok_stop_hook_only_never_reads_agent_transcripts", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		const sid = "grok-sid-hook-2"

		// 仅有有毒的 agent-transcripts，无 chat_history.jsonl
		poisonDir := filepath.Join(fakeHome, ".cursor", "projects", "work", "agent-transcripts", sid)
		if err := os.MkdirAll(poisonDir, 0o755); err != nil {
			t.Fatal(err)
		}
		poisonPath := filepath.Join(poisonDir, sid+".jsonl")
		appendLineFile(t, poisonPath, `{"role":"user","message":{"content":[{"type":"text","text":"POISON_HOOK_USER"}]}}`)
		appendLineFile(t, poisonPath, `{"role":"assistant","message":{"content":[{"type":"text","text":"POISON_HOOK_ENGLISH_REASONING"}]}}`)

		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, poisonPath)
		d.syncNativeBotSessionFor(m, s, true)

		// 通过真实 UserPromptSubmit + Stop hook 模拟用户在 Grok 2.x 终端直接发问并得到干净回复
		call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "grok", "event": "UserPromptSubmit",
			"payload": map[string]any{"session_id": sid, "prompt": "Grok Hook 直输问题"},
		})
		call(t, d.hookEvent, map[string]any{
			"terminalId": s.ID, "agent": "grok", "event": "Stop",
			"payload": map[string]any{
				"session_id":             sid,
				"transcript_path":        poisonPath,
				"last_assistant_message": "Grok Stop Hook 干净答复",
			},
		})
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "Grok Hook 直输问题" || synced[1].Body != "Grok Stop Hook 干净答复" {
			t.Fatalf("grok hook-only synced = %+v", synced)
		}
		for _, msg := range msgs {
			if strings.Contains(msg.Body, "POISON_HOOK") {
				t.Fatalf("grok hook-only path read agent-transcripts: %q", msg.Body)
			}
		}
	})
}

// TestNativeBotSyncSessionSwitchAndHandoffGate 验证：
// 1. /clear 切新空会话 -> 基线置空 -> 此后首轮终端直输正常同步；
// 2. /resume 切旧历史会话 -> 基线对齐尾部零历史倒灌 -> 此后新增回合正常同步；
// 3. 交接门禁（!d.canDispatch() / handoff / waitLock）期间跳过同步、零写库，门禁解除后补齐同步。
func TestNativeBotSyncSessionSwitchAndHandoffGate(t *testing.T) {
	dir := t.TempDir()
	tr1 := filepath.Join(dir, "s1.jsonl")
	tr2 := filepath.Join(dir, "s2.jsonl")
	tr3 := filepath.Join(dir, "s3.jsonl")

	d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", "sid-1", tr1)
	d.syncNativeBotSessionFor(m, s, true)

	// 1. /clear 切换到全新空会话 sid-2
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "SessionStart", SessionID: "sid-2", TranscriptPath: tr2, At: time.Now()})
	d.syncNativeBotSessionFor(m, s, true)
	if m2, _ := d.store.Member(m.ID); m2.NativeSyncSessionID != "sid-2" {
		t.Fatalf("expected /clear baseline to sid-2, got %+v", m2)
	}
	appendLineFile(t, tr2, `{"type":"user","uuid":"u-c2","timestamp":"2026-12-30T11:00:00Z","message":{"role":"user","content":"clear 后的新提问"}}`)
	appendLineFile(t, tr2, `{"type":"assistant","uuid":"a-c2","timestamp":"2026-12-30T11:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"clear 后的新答复"}]}}`)
	d.syncNativeBotSessionFor(m, s, true)

	msgsAfterClear, _ := d.store.DiscMessages(disc.Key, 0, 50)
	if synced := filterSyncedMsgs(msgsAfterClear); len(synced) != 2 || synced[0].Body != "clear 后的新提问" || synced[1].Body != "clear 后的新答复" {
		t.Fatalf("after /clear synced = %+v", synced)
	}

	// 2. /resume 切换到已有 2 轮旧历史的文件 sid-3 -> 零历史倒灌
	appendLineFile(t, tr3, `{"type":"user","uuid":"u-old1","timestamp":"2026-12-29T08:00:00Z","message":{"role":"user","content":"resume 旧历史 1"}}`)
	appendLineFile(t, tr3, `{"type":"assistant","uuid":"a-old1","timestamp":"2026-12-29T08:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"resume 旧答复 1"}]}}`)
	appendLineFile(t, tr3, `{"type":"user","uuid":"u-old2","timestamp":"2026-12-29T08:01:00Z","message":{"role":"user","content":"resume 旧历史 2"}}`)
	appendLineFile(t, tr3, `{"type":"assistant","uuid":"a-old2","timestamp":"2026-12-29T08:01:01Z","message":{"role":"assistant","content":[{"type":"text","text":"resume 旧答复 2"}]}}`)
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "SessionStart", SessionID: "sid-3", TranscriptPath: tr3, At: time.Now()})
	d.syncNativeBotSessionFor(m, s, true)

	msgsAfterResume, _ := d.store.DiscMessages(disc.Key, 0, 50)
	if synced := filterSyncedMsgs(msgsAfterResume); len(synced) != 2 {
		t.Fatalf("/resume must not dump old history, got %d synced: %+v", len(synced), synced)
	}

	// 3. 交接门禁（!d.canDispatch()）期间写入新回合 -> 必须跳过同步、不写库
	appendLineFile(t, tr3, `{"type":"user","uuid":"u-after-res","timestamp":"2026-12-30T11:05:00Z","message":{"role":"user","content":"resume 后新增提问"}}`)
	appendLineFile(t, tr3, `{"type":"assistant","uuid":"a-after-res","timestamp":"2026-12-30T11:05:01Z","message":{"role":"assistant","content":[{"type":"text","text":"resume 后新增答复"}]}}`)

	mBeforeGate, _ := d.store.Member(m.ID)
	d.disc.waitLock.Store(true)
	d.syncNativeBotSessions()
	d.syncNativeBotSessionFor(m, s, true)
	msgsDuringGate, _ := d.store.DiscMessages(disc.Key, 0, 50)
	mDuringGate, _ := d.store.Member(m.ID)
	if len(filterSyncedMsgs(msgsDuringGate)) != 2 || mDuringGate.NativeSyncTurnKey != mBeforeGate.NativeSyncTurnKey {
		t.Fatalf("handoff gate (!canDispatch) must skip sync & DB writes")
	}

	// 解除门禁后同步应立即补齐新增回合
	d.disc.waitLock.Store(false)
	d.syncNativeBotSessions()
	msgsFinal, _ := d.store.DiscMessages(disc.Key, 0, 50)
	syncedFinal := filterSyncedMsgs(msgsFinal)
	if len(syncedFinal) != 4 || syncedFinal[2].Body != "resume 后新增提问" || syncedFinal[3].Body != "resume 后新增答复" {
		t.Fatalf("after gate release expected new turn synced, got %+v", syncedFinal)
	}
}

// TestNativeSyncLockFreeIOGuard 静态校验 discussion_native_sync.go：
// 1. 绝不直接锁 d.disc.mu、s.mu 或 d.mu；
// 2. 持有 d.disc.nativeSync.mu 或 d.disc.nativeSync.kickMu 期间（含嵌套闭包独立检查）绝不执行磁盘 I/O、d.store.* 调用或阻塞获取 entry.mu.Lock()。
func TestNativeSyncLockFreeIOGuard(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "discussion_native_sync.go", nil, 0)
	if err != nil {
		t.Fatalf("parse discussion_native_sync.go: %v", err)
	}
	isForbiddenDirectLock := func(call *ast.CallExpr) (string, bool) {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Lock" && sel.Sel.Name != "RLock") {
			return "", false
		}
		inner, ok := sel.X.(*ast.SelectorExpr)
		if !ok || inner.Sel.Name != "mu" {
			return "", false
		}
		if owner, ok := inner.X.(*ast.SelectorExpr); ok && owner.Sel.Name == "disc" {
			return "d.disc.mu", true
		}
		if id, ok := inner.X.(*ast.Ident); ok && (id.Name == "s" || id.Name == "d") {
			return id.Name + ".mu", true
		}
		return "", false
	}
	isManagerMuOp := func(expr ast.Expr, methods ...string) (string, bool) {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return "", false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		matched := false
		for _, m := range methods {
			if sel.Sel.Name == m {
				matched = true
				break
			}
		}
		if !matched {
			return "", false
		}
		inner, ok := sel.X.(*ast.SelectorExpr)
		if !ok || (inner.Sel.Name != "mu" && inner.Sel.Name != "kickMu") {
			return "", false
		}
		if ns, ok := inner.X.(*ast.SelectorExpr); ok && ns.Sel.Name == "nativeSync" {
			return "nativeSync." + inner.Sel.Name, true
		}
		return "", false
	}
	isBlockingEntryLock := func(call *ast.CallExpr) bool {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Lock" && sel.Sel.Name != "RLock") {
			return false
		}
		inner, ok := sel.X.(*ast.SelectorExpr)
		if !ok || inner.Sel.Name != "mu" {
			return false
		}
		id, ok := inner.X.(*ast.Ident)
		return ok && (id.Name == "e" || id.Name == "entry")
	}

	var checkBlock func(owner string, block *ast.BlockStmt)
	checkBlock = func(owner string, block *ast.BlockStmt) {
		if block == nil {
			return
		}
		heldLock := ""
		deferred := false
		for _, stmt := range block.List {
			if ds, ok := stmt.(*ast.DeferStmt); ok {
				if name, ok := isManagerMuOp(ds.Call, "Unlock", "RUnlock"); ok && heldLock == name {
					deferred = true
					continue
				}
			}
			if es, ok := stmt.(*ast.ExprStmt); ok {
				if name, ok := isManagerMuOp(es.X, "Unlock", "RUnlock"); ok && !deferred && heldLock == name {
					heldLock = ""
					continue
				}
				if name, ok := isManagerMuOp(es.X, "Lock", "RLock"); ok {
					heldLock = name
					continue
				}
			}
			ast.Inspect(stmt, func(n ast.Node) bool {
				if fl, ok := n.(*ast.FuncLit); ok {
					checkBlock(owner+"$func", fl.Body)
					return false
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name, bad := isForbiddenDirectLock(call); bad {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s must never lock %s", filepath.Base(pos.Filename), pos.Line, owner, name)
				}
				if heldLock == "" {
					return true
				}
				if isBlockingEntryLock(call) {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s calls blocking entry.mu.Lock while holding %s", filepath.Base(pos.Filename), pos.Line, owner, heldLock)
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "readGrokChatHistoryTurns" || id.Name == "resolveGrokChatHistoryPath" || id.Name == "cachedPathStatSig") {
						pos := fset.Position(call.Pos())
						t.Errorf("%s:%d: %s calls %s while holding %s", filepath.Base(pos.Filename), pos.Line, owner, id.Name, heldLock)
					}
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "os" || id.Name == "filepath" || id.Name == "history" || id.Name == "chatfeed") {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s calls %s.%s while holding %s", filepath.Base(pos.Filename), pos.Line, owner, id.Name, sel.Sel.Name, heldLock)
				}
				if xsel, ok := sel.X.(*ast.SelectorExpr); ok && xsel.Sel.Name == "store" {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s calls store.%s while holding %s", filepath.Base(pos.Filename), pos.Line, owner, sel.Sel.Name, heldLock)
				}
				if sel.Sel.Name == "Tick" || sel.Sel.Name == "Screen" || sel.Sel.Name == "Write" {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s calls .%s while holding %s", filepath.Base(pos.Filename), pos.Line, owner, sel.Sel.Name, heldLock)
				}
				return true
			})
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		checkBlock(fn.Name.Name, fn.Body)
	}
}

func filterSyncedMsgs(msgs []store.DiscMessage) []store.DiscMessage {
	var out []store.DiscMessage
	for _, msg := range msgs {
		if strings.HasPrefix(msg.ClientID, store.NativeSyncClientPrefix) {
			out = append(out, msg)
		}
	}
	return out
}

func countSyncedMsgs(msgs []store.DiscMessage) int {
	return len(filterSyncedMsgs(msgs))
}

// TestNativeSyncCommitFailureReplaysWithoutLosingTurns 验证当 commitNativeSyncTurns 真正返回 false
// （例如交接禁写或成员存在活跃执行）时，Follower、Grok chat_history 与 Grok hook 三条路径均丢弃易失内存缓存，
// 待阻塞解除后下一次非强制同步可从 SQLite 权威游标完整重放、零丢轮次且零重复入库。
func TestNativeSyncCommitFailureReplaysWithoutLosingTurns(t *testing.T) {
	// 1. Follower 路径（Claude）：commitNativeSyncTurns 返回 false 后解锁，新轮次必须完整重放
	t.Run("follower_replay_after_commit_failure", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "claude-commit-fail.jsonl")
		const sid = "claude-sid-replay-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)

		// 建立空基线
		d.syncNativeBotSessionFor(m, s, true)

		appendLineFile(t, transcript, `{"type":"user","uuid":"u-rep-1","timestamp":"2026-12-30T11:00:00Z","message":{"role":"user","content":"阻塞期间的直输问题"}}`)
		appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-rep-1","timestamp":"2026-12-30T11:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"阻塞期间的直输答复"}]}}`)
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sid, TranscriptPath: transcript, At: time.Now()})

		// 模拟解析期间交接/停机禁写，令 commitNativeSyncTurns 真正返回 false 并触发 invalidateForReplay
		freshM, err := d.store.Member(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.stopping.Store(true)
		entry := d.getOrCreateNativeSyncEntry(m.ID)
		entry.mu.Lock()
		d.syncFollowerNativeMemberLocked(entry, disc, freshM, s, "claude", sid, transcript, false, false)
		hasPremature := entry.hasKnownKey("id:u-rep-1") || entry.hasKnownKey("id:a-rep-1")
		wasInvalidated := !entry.initialized && entry.follower == nil
		entry.mu.Unlock()
		if hasPremature || !wasInvalidated {
			t.Fatalf("failed commit must invalidate entry cache: hasPremature=%v wasInvalidated=%v", hasPremature, wasInvalidated)
		}
		msgsBlocked, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if n := countSyncedMsgs(msgsBlocked); n != 0 {
			t.Fatalf("expected 0 synced msgs while blocked, got %d", n)
		}

		// 解除门禁后再次同步（非强制路径）：必须完整重放并落库 user + assistant 两条消息
		d.stopping.Store(false)
		d.syncNativeBotSessionFor(m, s, false)
		msgsAfter, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgsAfter)
		if len(synced) != 2 || synced[0].Body != "阻塞期间的直输问题" || synced[1].Body != "阻塞期间的直输答复" {
			t.Fatalf("expected blocked turn replayed cleanly, got %+v", synced)
		}
	})

	// 2. Grok chat_history.jsonl 路径：commit 失败时重置 grokHistValid，解除后不改文件也必须重放
	t.Run("grok_history_replay_after_commit_failure", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		const sid = "grok-sid-replay-1"
		histDir := filepath.Join(fakeHome, ".grok", "sessions", "proj", sid)
		if err := os.MkdirAll(histDir, 0o755); err != nil {
			t.Fatal(err)
		}
		histPath := filepath.Join(histDir, "chat_history.jsonl")
		appendLineFile(t, histPath, `{"type":"user","prompt_index":1,"content":"<user_query>\n基线问题\n</user_query>"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"基线答复"}`)
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, histPath)

		// 建立基线
		d.syncNativeBotSessionFor(m, s, true)

		appendLineFile(t, histPath, `{"type":"user","prompt_index":2,"content":"<user_query>\nGrok 阻塞问题\n</user_query>"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"Grok 阻塞答复"}`)
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sid, TranscriptPath: histPath, At: time.Now()})

		freshM, err := d.store.Member(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.stopping.Store(true)
		entry := d.getOrCreateNativeSyncEntry(m.ID)
		entry.mu.Lock()
		d.syncGrokNativeMemberLocked(entry, disc, freshM, s, sid, histPath, false, false)
		histCached := entry.grokHistValid
		entry.mu.Unlock()
		if histCached {
			t.Fatal("failed commit must reset grokHistValid")
		}
		msgsBlocked, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if n := countSyncedMsgs(msgsBlocked); n != 0 {
			t.Fatalf("expected 0 synced msgs while blocked, got %d", n)
		}

		// 解除门禁且不改动 chat_history.jsonl：下一次非强制同步绝不能因 stat 缓存误跳过，必须重放新轮次
		d.stopping.Store(false)
		d.syncNativeBotSessionFor(m, s, false)
		msgsAfter, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgsAfter)
		if len(synced) != 2 || synced[0].Body != "Grok 阻塞问题" || synced[1].Body != "Grok 阻塞答复" {
			t.Fatalf("expected grok history turn replayed cleanly, got %+v", synced)
		}
	})

	// 3. Grok 纯 hook 队列路径：已有已消费 Posse 轮次后，新直输轮次 commit 失败重置缓存，解除后完整重放且不重复入库旧 Posse 轮次
	t.Run("grok_hook_queue_replay_after_commit_failure", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		const sid = "grok-sid-hook-replay-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, "")
		d.syncNativeBotSessionFor(m, s, true)

		// 先消费一轮 Posse 注入轮次并推进 SQLite 游标
		t0 := time.Now()
		if err := d.store.RecordNativeSyncDigest(m.ID, store.NativeSyncRoleUser, store.NativeSyncDigest("Posse 注入问题"), "", "x_posse_1", t0); err != nil {
			t.Fatal(err)
		}
		if err := d.store.RecordNativeSyncDigest(m.ID, store.NativeSyncRoleAssistant, store.NativeSyncDigest("Posse 注入答复"), "", "x_posse_1", t0); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.noteGrokPromptLocked("Posse 注入问题", t0)
		s.noteStopReplyLocked("Posse 注入答复", false, t0.Add(time.Second))
		s.mu.Unlock()
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sid, At: t0.Add(2 * time.Second)})
		d.syncNativeBotSessionFor(m, s, true)
		if msgs, _ := d.store.DiscMessages(disc.Key, 0, 50); countSyncedMsgs(msgs) != 0 {
			t.Fatalf("Posse turn should be consumed without local synced insert, got %d", countSyncedMsgs(msgs))
		}

		// 再追加一轮终端直输，并在 commit 时触发失败
		now := t0.Add(3 * time.Second)
		s.mu.Lock()
		s.noteGrokPromptLocked("Hook 阻塞问题", now)
		s.noteStopReplyLocked("Hook 阻塞答复", false, now.Add(time.Second))
		s.mu.Unlock()
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Stop", SessionID: sid, At: now.Add(2 * time.Second)})

		freshM, err := d.store.Member(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.stopping.Store(true)
		entry := d.getOrCreateNativeSyncEntry(m.ID)
		entry.mu.Lock()
		d.syncGrokNativeMemberLocked(entry, disc, freshM, s, sid, "", false, false)
		entry.mu.Unlock()
		msgsBlocked, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if n := countSyncedMsgs(msgsBlocked); n != 0 {
			t.Fatalf("expected 0 synced msgs while blocked, got %d", n)
		}

		d.stopping.Store(false)
		d.syncNativeBotSessionFor(m, s, false)
		msgsAfter, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgsAfter)
		if len(synced) != 2 || synced[0].Body != "Hook 阻塞问题" || synced[1].Body != "Hook 阻塞答复" {
			t.Fatalf("expected grok hook turn replayed cleanly without duplicating Posse turn, got %+v", synced)
		}
	})
}
