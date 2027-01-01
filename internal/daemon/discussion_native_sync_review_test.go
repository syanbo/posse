package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/lark"
	"posse/internal/store"
)

func (c *nativeLarkTestClient) sentCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

func attachTestLarkGatewayWithConfig(t *testing.T, d *Daemon, w store.Workspace, disc store.Discussion, member store.Member, chatType string, isOwner bool, approvalChatID string) (*nativeLarkTestClient, store.LarkBinding) {
	t.Helper()
	fc := &nativeLarkTestClient{}
	botCfg := lark.BotConfig{
		ID:             "lbot_rev_" + chatType,
		Name:           "RevLarkBot",
		Profile:        "ops",
		Enabled:        true,
		WorkspaceID:    w.ID,
		Agent:          member.Agent,
		DiscussionKey:  disc.Key,
		PermissionMode: lark.PermAsk,
		TriggerPolicy:  lark.TriggerGroup,
		ApprovalChatID: approvalChatID,
	}
	cfg := lark.Config{OwnerOpenID: "ou_owner", Bots: []lark.BotConfig{botCfg}}
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		t.Fatalf("lark.SaveConfig: %v", err)
	}
	gw := lark.NewGateway(d.cfg.Home, fc, larkHost{d: d})
	gw.Reload(cfg)
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()

	binding := store.LarkBinding{
		ID:             "lb_rev_" + chatType,
		BotID:          botCfg.ID,
		ChatID:         "oc_" + chatType + "_rev",
		ChatType:       chatType,
		DiscussionKey:  disc.Key,
		MemberID:       member.ID,
		WorkspaceID:    w.ID,
		Agent:          member.Agent,
		PermissionMode: lark.PermAsk,
		Active:         true,
		IsOwner:        isOwner,
	}
	if err := d.store.SaveLarkBinding(binding); err != nil {
		t.Fatalf("SaveLarkBinding(%s): %v", chatType, err)
	}
	return fc, binding
}

// TestNativeBotWatchPermissionZeroLarkOutboundOnDirectTurn 回归 P0-1：
// 绑定飞书群或主人 p2p 单聊的 ask 原生机器人处于空闲态（终端直输回合，req.ExecID == ""）触发权限审批时，
// larkPermAdapter.WatchPermission 必须返回 false 且对飞书零发卡（即使配置了专属审批群 ApprovalChatID）；
// 群聊桌面发起轮次（无专属审批群）与纯本地子任务唤醒轮次同样不外发飞书，飞书发起轮次仍正常发审批卡。
func TestNativeBotWatchPermissionZeroLarkOutboundOnDirectTurn(t *testing.T) {
	for _, tc := range []struct {
		name           string
		chatType       string
		isOwner        bool
		approvalChatID string
	}{
		{name: "group_no_inbox", chatType: "group", isOwner: false, approvalChatID: ""},
		{name: "group_with_inbox", chatType: "group", isOwner: false, approvalChatID: "oc_approval_inbox"},
		{name: "p2p_owner", chatType: "p2p", isOwner: true, approvalChatID: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transcript := filepath.Join(t.TempDir(), "perm.jsonl")
			d, w, disc, m, s := setupNativeBotTestEnv(t, "claude", "sid-perm-"+tc.name, transcript)
			m.Permission = store.BotPermAsk
			if _, err := d.store.UpdateMember(m); err != nil {
				t.Fatalf("UpdateMember: %v", err)
			}
			m, _ = d.store.Member(m.ID)
			fc, binding := attachTestLarkGatewayWithConfig(t, d, w, disc, m, tc.chatType, tc.isOwner, tc.approvalChatID)
			adapter := larkPermAdapter{d: d}

			// 1. 终端直输回合（无活跃 Execution，ExecID == ""）：无论 group/p2p/专属审批群一律拦截
			watched := adapter.WatchPermission(PermRequest{
				ID:         "perm_direct_1",
				ExecID:     "",
				TerminalID: s.ID,
				Agent:      "claude",
				Workspace:  w.Path,
				Tool:       "Bash",
				Summary:    "rm -rf /tmp/private-local-cmd",
				Trust:      store.TrustOwner,
			})
			if watched || fc.sentCount() != 0 {
				t.Fatalf("direct terminal turn (ExecID='') must NOT send Feishu approval card: watched=%v sent=%d", watched, fc.sentCount())
			}

			// 2. 纯本地子任务唤醒轮次（origin-local-*）：同样一律拦截（即使配置了专属审批群）
			_, localXs, _, err := d.store.PostMessageMulti(store.PostInput{
				Discussion: disc.Key, Body: "[Managed subtask k_loc done]", Target: m.ID, Targets: []string{m.ID},
				ClientID: "origin-local-k_loc-done", At: time.Now(),
			})
			if err != nil || len(localXs) != 1 {
				t.Fatalf("PostMessageMulti local: %v", err)
			}
			watchedLocal := adapter.WatchPermission(PermRequest{
				ID:         "perm_local_exec",
				ExecID:     localXs[0].ID,
				TerminalID: s.ID,
				Agent:      "claude",
				Workspace:  w.Path,
				Tool:       "Bash",
				Summary:    "git status",
				Trust:      store.TrustOwner,
			})
			if watchedLocal || fc.sentCount() != 0 {
				t.Fatalf("local-only wakeup exec must NOT send Feishu approval card: watched=%v sent=%d", watchedLocal, fc.sentCount())
			}

			// 3. 群聊无专属审批群时：桌面发起轮次不得外发审批卡；飞书发起轮次（带 lark_card）正常发卡
			if tc.chatType == "group" && tc.approvalChatID == "" {
				_, deskXs, _, err := d.store.PostMessageMulti(store.PostInput{
					Discussion: disc.Key, Body: "桌面提问", Target: m.ID, Targets: []string{m.ID},
					ClientID: "desk-perm-1", At: time.Now(),
				})
				if err != nil || len(deskXs) != 1 {
					t.Fatalf("PostMessageMulti desk: %v", err)
				}
				if adapter.WatchPermission(PermRequest{
					ID: "perm_desk", ExecID: deskXs[0].ID, TerminalID: s.ID, Agent: "claude", Tool: "Bash", Summary: "ls",
				}) || fc.sentCount() != 0 {
					t.Fatalf("desktop turn in group without approval inbox must NOT send Feishu card, sent=%d", fc.sentCount())
				}

				_, feishuXs, _, err := d.store.PostMessageMulti(store.PostInput{
					Discussion: disc.Key, Body: "飞书提问", Target: m.ID, Targets: []string{m.ID},
					ClientID: "lark-perm-1", At: time.Now(),
				})
				if err != nil || len(feishuXs) != 1 {
					t.Fatalf("PostMessageMulti lark: %v", err)
				}
				if err := d.store.SaveLarkCard(store.LarkCard{
					Kind: "exec", RefID: feishuXs[0].ID, BotID: binding.BotID, ChatID: binding.ChatID,
					DiscussionKey: disc.Key, Status: "running",
				}); err != nil {
					t.Fatalf("SaveLarkCard: %v", err)
				}
				if !adapter.WatchPermission(PermRequest{
					ID: "perm_feishu", ExecID: feishuXs[0].ID, TerminalID: s.ID, Agent: "claude", Tool: "Bash", Summary: "go test",
				}) || fc.sentCount() != 1 {
					t.Fatalf("feishu-origin turn must send Feishu approval card, sent=%d", fc.sentCount())
				}
			}
		})
	}
}

// TestNativeBotColdStartDeferredSessionIDSyncsGraceWindowTurn 回归 P1-1：
// Codex / Antigravity 冷启动拉起瞬间 SessionID == ""，首轮运行中途才上报真实 SessionID，
// 用户在首轮定稿 2s 宽限窗口内直接在终端输入第 2 轮对话 ->
// 1. 首轮 Posse 提问/回复经摘要去重绝不双写；
// 2. 紧跟的第 2 轮终端直输必须完整同步入库，绝不被当作历史基线误吞（同时覆盖 Layer 1 锚定与 Layer 2 兜底切分）。
func TestNativeBotColdStartDeferredSessionIDSyncsGraceWindowTurn(t *testing.T) {
	t.Run("codex_late_session_id_anchored_mid_round", func(t *testing.T) {
		d, w := newTestDaemon(t)
		d.disc.settle = 0
		bot, err := d.store.SaveBot(store.Bot{Name: "CodexCold", Agent: "codex", DefaultWorkspaceID: w.ID})
		if err != nil {
			t.Fatal(err)
		}
		openRaw, err := d.botChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
		if err != nil {
			t.Fatal(err)
		}
		disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
		member := openRaw.(map[string]any)["member"].(store.Member)

		transcript := filepath.Join(t.TempDir(), "rollout-cold.jsonl")
		const lateSID = "codex-late-sid-001"

		// 模拟真实 Codex 冷启动：launch 返回时 SessionID == ""
		d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
			s, err := d.launchTerminalLocked(ws, []string{"/bin/sh"}, name, 80, 24, store.Terminal{Cwd: ws.Path, BotID: bot.ID}, env...)
			if err != nil {
				return nil, err
			}
			s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "", At: time.Now()})
			return s, nil
		}

		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "冷启动首轮问题", Target: member.ID, Targets: []string{member.ID},
			ClientID: "cold-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatalf("PostMessageMulti: %v", err)
		}
		d.dispatchAll()

		m, _ := d.store.Member(member.ID)
		s := d.liveSession(m.Worker)
		if s == nil {
			t.Fatal("missing worker session")
		}
		// 此时尚无 SessionID，NativeSyncSessionID 仍为空
		if m.NativeSyncSessionID != "" {
			t.Fatalf("expected empty NativeSyncSessionID before sid discovered, got %q", m.NativeSyncSessionID)
		}

		// 首轮运行期间 Codex 落盘 Turn 1 并上报真实 SessionID -> syncMemberNativeSession 必须立刻锚定冷启游标
		appendLineFile(t, transcript, `{"timestamp":"2026-12-30T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"冷启动首轮问题"}}`)
		appendLineFile(t, transcript, `{"timestamp":"2026-12-30T10:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"冷启动首轮答复"}}`)
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: lateSID, TranscriptPath: transcript, At: time.Now()})
		d.syncMemberNativeSession(s)

		mAnchored, _ := d.store.Member(m.ID)
		if mAnchored.NativeSyncSessionID != lateSID {
			t.Fatalf("expected NativeSyncSessionID anchored to %s, got %+v", lateSID, mAnchored)
		}

		// 首轮 CLI 刚回到提示符（尚未走完 2s 定稿宽限），用户立刻在终端直接键入第 2 轮并得到答复
		appendLineFile(t, transcript, `{"timestamp":"2026-12-30T10:00:03Z","type":"event_msg","payload":{"type":"user_message","message":"2秒窗口内的终端直输"}}`)
		appendLineFile(t, transcript, `{"timestamp":"2026-12-30T10:00:04Z","type":"event_msg","payload":{"type":"agent_message","message":"直输答复不能被吞"}}`)

		// 首轮随后通过 finalizeNativeBotRound 定稿，再触发反向同步
		if !d.finalizeNativeBotRound(s, disc, store.Task{ID: m.TaskID}, xs[0], "冷启动首轮答复") {
			t.Fatal("finalizeNativeBotRound failed")
		}
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: lateSID, TranscriptPath: transcript, At: time.Now()})
		d.syncNativeBotSessionFor(mAnchored, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "2秒窗口内的终端直输" || synced[1].Body != "直输答复不能被吞" {
			t.Fatalf("expected Turn 2 synced and Turn 1 deduped, got %+v", synced)
		}
	})

	t.Run("antigravity_layer2_baseline_split_when_sid_never_synced_mid_round", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "transcript_full.jsonl")
		const sid = "agy-cold-fallback-sid"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "antigravity", sid, transcript)

		// 模拟 m.NativeSyncSessionID 仍为空且存在冷启动 Posse 轮次摘要，同时文件里已紧跟一条终端直输
		now := time.Now()
		if err := d.store.RecordNativeSyncDigest(m.ID, store.NativeSyncRoleUser, store.NativeSyncDigest("AGY 冷启动首问"), "", "x_agy_1", now); err != nil {
			t.Fatal(err)
		}
		if err := d.store.RecordNativeSyncDigest(m.ID, store.NativeSyncRoleAssistant, store.NativeSyncDigest("AGY 冷启动首答"), "", "x_agy_1", now); err != nil {
			t.Fatal(err)
		}
		appendLineFile(t, transcript, `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-30T10:00:00Z","content":"<USER_REQUEST>AGY 冷启动首问</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-30T10:00:01Z","content":"AGY 冷启动首答"}`)
		appendLineFile(t, transcript, `{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-30T10:00:02Z","content":"<USER_REQUEST>AGY 窗口内终端直输</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-30T10:00:03Z","content":"AGY 窗口内直输答复"}`)

		d.syncNativeBotSessionFor(m, s, true)
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "AGY 窗口内终端直输" || synced[1].Body != "AGY 窗口内直输答复" {
			t.Fatalf("layer2 cold baseline split should sync Turn 2 without dumping Turn 1, got %+v", synced)
		}
	})
}

// TestNativeBotGrokHookToHistoryBridgeAndStopSlotIdempotency 回归 P1-2、P2-4（Grok 无 prompt_index 压缩）与 P2-6（>32KB 截断保留 + 有界 FIFO）。
func TestNativeBotGrokHookToHistoryBridgeAndStopSlotIdempotency(t *testing.T) {
	t.Run("hook_to_chat_history_bridge_across_restart", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-bridge-sid-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, "")

		// 1. 初始无 chat_history.jsonl：建立 hook 基线并同步第 1 轮
		d.syncNativeBotSessionFor(m, s, true)
		t1 := time.Now()
		s.mu.Lock()
		s.noteGrokPromptLocked("hook 模式第 1 问", t1)
		s.noteStopReplyLocked("hook 模式第 1 答", false, t1.Add(time.Second))
		s.mu.Unlock()
		d.syncNativeBotSessionFor(m, s, true)

		msgs1, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if synced := filterSyncedMsgs(msgs1); len(synced) != 2 || synced[0].Body != "hook 模式第 1 问" || synced[1].Body != "hook 模式第 1 答" {
			t.Fatalf("hook Turn 1 mismatch: %+v", synced)
		}

		// 2. 模拟进程重启后 chat_history.jsonl 首次落盘（同时含第 1 轮与新增第 2 轮）
		d.dropNativeBotSync(m.ID)
		histPath := filepath.Join(tmpHome, ".grok", "sessions", "proj", sid, "chat_history.jsonl")
		appendLineFile(t, histPath, `{"type":"user","prompt_index":1,"content":"hook 模式第 1 问"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"hook 模式第 1 答"}`)
		appendLineFile(t, histPath, `{"type":"user","prompt_index":2,"content":"落盘后的第 2 问"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"落盘后的第 2 答"}`)

		mFresh, _ := d.store.Member(m.ID)
		d.syncNativeBotSessionFor(mFresh, s, true)
		msgs2, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced2 := filterSyncedMsgs(msgs2)
		if len(synced2) != 4 || synced2[2].Body != "落盘后的第 2 问" || synced2[3].Body != "落盘后的第 2 答" {
			t.Fatalf("hook->history bridge expected 4 synced msgs (no Turn 1 dup, Turn 2 synced), got %+v", synced2)
		}
	})

	t.Run("stop_snapshot_then_late_multi_segment_flush_zero_double_write", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-slot-sid-1"
		histPath := filepath.Join(tmpHome, ".grok", "sessions", "proj", sid, "chat_history.jsonl")
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, histPath)

		// 建立空基线
		if err := os.MkdirAll(filepath.Dir(histPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(histPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		d.syncNativeBotSessionFor(m, s, true)

		// chat_history.jsonl 先刷出 user，尚未刷出 assistant；此时 Stop hook 先带回末段正文闭合槽位
		appendLineFile(t, histPath, `{"type":"user","prompt_index":1,"content":"多段回复槽位测试"}`)
		s.mu.Lock()
		s.noteStopReplyLocked("第二段终态正文", false, time.Now())
		s.mu.Unlock()
		d.syncNativeBotSessionFor(m, s, true)

		msgs1, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if synced := filterSyncedMsgs(msgs1); len(synced) != 2 || synced[1].Body != "第二段终态正文" {
			t.Fatalf("expected Stop snapshot to close Turn 1, got %+v", synced)
		}

		// 随后 chat_history.jsonl 补刷两段 assistant 拼接出 "第一段说明\n\n第二段终态正文" -> 命中同一槽位键绝不双写
		appendLineFile(t, histPath, `{"type":"assistant","content":"第一段说明"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"第二段终态正文"}`)
		d.syncNativeBotSessionFor(m, s, true)

		msgs2, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if synced := filterSyncedMsgs(msgs2); len(synced) != 2 {
			t.Fatalf("late multi-segment flush must NOT double-write assistant reply, got %d: %+v", len(synced), synced)
		}
	})

	t.Run("no_prompt_index_head_trim_compaction", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-nopidx-sid-1"
		histPath := filepath.Join(tmpHome, ".grok", "sessions", "proj", sid, "chat_history.jsonl")
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, histPath)

		appendLineFile(t, histPath, `{"type":"user","content":"旧问题一"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"旧答复一"}`)
		appendLineFile(t, histPath, `{"type":"user","content":"旧问题二"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"旧答复二"}`)
		d.syncNativeBotSessionFor(m, s, true)

		// 头部裁剪掉"旧问题一"并追加"压缩后新问"（无 prompt_index，所有 Ordinal 整体前移）
		compacted := strings.Join([]string{
			`{"type":"user","content":"旧问题二"}`,
			`{"type":"assistant","content":"旧答复二"}`,
			`{"type":"user","content":"无索引压缩后新问"}`,
			`{"type":"assistant","content":"无索引压缩后新答"}`,
		}, "\n") + "\n"
		if err := os.WriteFile(histPath, []byte(compacted), 0o600); err != nil {
			t.Fatal(err)
		}
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "无索引压缩后新问" || synced[1].Body != "无索引压缩后新答" {
			t.Fatalf("no-prompt_index head-trim compaction should sync new turn cleanly, got %+v", synced)
		}
	})

	t.Run("hook_only_fifo_burst_and_truncated_stop_preserved", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-fifo-trunc-sid"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, "")
		d.syncNativeBotSessionFor(m, s, true)

		// 在单次同步前极快连发两轮 hook，其中第 2 轮 Stop 超过 32KB 标记 truncated=true
		base := time.Now()
		s.mu.Lock()
		s.noteGrokPromptLocked("连发问题 1", base)
		s.noteStopReplyLocked("连发答复 1", false, base.Add(10*time.Millisecond))
		s.noteGrokPromptLocked("连发问题 2", base.Add(20*time.Millisecond))
		s.noteStopReplyLocked("超长截断答复正文", true, base.Add(30*time.Millisecond))
		s.mu.Unlock()

		d.syncNativeBotSessionFor(m, s, true)
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 4 {
			t.Fatalf("expected 4 FIFO synced msgs, got %d: %+v", len(synced), synced)
		}
		if synced[0].Body != "连发问题 1" || synced[1].Body != "连发答复 1" ||
			synced[2].Body != "连发问题 2" || synced[3].Body != "超长截断答复正文"+nativeSyncTruncatedSuffix {
			t.Fatalf("unexpected FIFO/truncated synced bodies: %+v", synced)
		}
	})

	t.Run("hook_only_soft_stop_does_not_lock_in_posse_turn_and_preserves_out_of_window_events", func(t *testing.T) {
		oldGrace := discIdleInterruptGrace
		discIdleInterruptGrace = 20 * time.Millisecond
		t.Cleanup(func() { discIdleInterruptGrace = oldGrace })

		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-softstop-window-sid"
		d, w, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, "")
		d.syncNativeBotSessionFor(m, s, true)

		// 挂一条归属其他轮次的在途子任务，使 Grok 在 stopActiveExecution 时命中软停分支（hasOtherRunningOrigins=true）。
		bgSub := store.Task{
			ID: "k_other_round_bg", Title: "bg", Spec: "bg",
			Coordinator: s.ID, WorkspaceID: w.ID, Worker: "t_bg_other",
			Agent: "claude", Status: store.TaskRunning, CreatedAt: time.Now(),
		}
		if err := d.store.AddTaskWithOrigin(bgSub, &store.TaskOrigin{
			TaskID: bgSub.ID, DiscussionKey: disc.Key, MemberID: m.ID,
			OriginExec: "x_earlier_round", Trust: store.TrustOwner, LocalOnly: true, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}

		// 1. 轮前到达且尚未被同步的终端直输事件（时间戳早于下一轮 Posse roundStart）必须被保留
		preAt := time.Now()
		s.mu.Lock()
		s.noteGrokPromptLocked("轮前直输提问", preAt)
		s.noteStopReplyLocked("轮前直输答复", false, preAt.Add(time.Millisecond))
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)

		// 2. 派发一轮 Posse 请求，在轮内收到带 prompt 的 UserPromptSubmit 与截断 Stop 后被用户软停（stopActiveExecution）
		_ = s.Send([]byte(" "))
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "Posse 注入后被软停", Target: m.ID, Targets: []string{m.ID},
			ClientID: "grok-p1r1-stop-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatal(err)
		}
		d.dispatchAll()
		xActive, _ := d.store.Execution(xs[0].ID)
		if pending, _ := d.store.Inbox(store.Inbox{TaskID: xActive.TaskID, Unread: true, Unnudged: true}); len(pending) > 0 {
			ids := make([]string, len(pending))
			for i, pm := range pending {
				ids[i] = pm.ID
			}
			d.store.MarkNudged(ids, time.Now())
		}
		inRoundAt := time.Now()
		s.noteBusy(inRoundAt)
		s.mu.Lock()
		s.noteGrokPromptLocked("Posse 注入后被软停", inRoundAt)
		s.noteStopReplyLocked("软停前截断半截回复", true, inRoundAt.Add(time.Millisecond))
		s.mu.Unlock()
		time.Sleep(2 * time.Millisecond)

		if err := d.stopActiveExecution(context.Background(), xActive, stopExecOptions{mode: stopExecUser, skipKick: true}); err != nil {
			t.Fatalf("stopActiveExecution soft-stop: %v", err)
		}
		if xAfter, _ := d.store.Execution(xActive.ID); xAfter.State != store.ExecStopped {
			t.Fatalf("expected ExecStopped, got %+v", xAfter)
		}
		if !s.Running() {
			t.Fatal("expected soft-stop to keep worker alive")
		}
		// 本轮 user 摘要必须已被清理
		if digs, _ := d.store.ListNativeSyncDigests(m.ID, time.Now()); len(digs) != 0 {
			t.Fatalf("expected Grok hook-only user digest cleared on soft-stop, got %+v", digs)
		}

		// 同步一次：仅同步轮前未同步的直输回合；本轮 Posse prompt 与截断 Stop 已被双队列裁剪，entry.inPosseTurn 不锁死
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: sid, At: time.Now()})
		d.syncNativeBotSessionFor(m, s, true)
		msgsMid, _ := d.store.DiscMessages(disc.Key, 0, 50)
		syncedMid := filterSyncedMsgs(msgsMid)
		if len(syncedMid) != 2 || syncedMid[0].Body != "轮前直输提问" || syncedMid[1].Body != "轮前直输答复" {
			t.Fatalf("expected only pre-round manual turn preserved and soft-stopped round events pruned, got %+v", syncedMid)
		}

		// 3. 紧接着用户在终端直接输入且 Grok UserPromptSubmit 不带 prompt 字段，仅回报 Stop 回复 -> 绝不能被残留 inPosseTurn 误吞
		postAt := time.Now()
		s.mu.Lock()
		s.noteStopReplyLocked("软停后的无 prompt 终端直输回复", false, postAt)
		s.mu.Unlock()
		d.syncNativeBotSessionFor(m, s, true)

		msgsAfter, _ := d.store.DiscMessages(disc.Key, 0, 50)
		syncedAfter := filterSyncedMsgs(msgsAfter)
		if len(syncedAfter) != 3 || syncedAfter[2].Body != "软停后的无 prompt 终端直输回复" {
			t.Fatalf("post-stop manual Stop reply without prompt must NOT be swallowed by inPosseTurn, got %+v", syncedAfter)
		}

		// 4. 再覆盖一次中断分支（checkDiscWorkerIdle）双队列裁剪，确保后续无 prompt Stop 同样不被误吞
		_ = s.Send([]byte(" "))
		_, xs2, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "Posse 注入后被中断", Target: m.ID, Targets: []string{m.ID},
			ClientID: "grok-p1r1-intr-2", At: time.Now(),
		})
		if err != nil || len(xs2) != 1 {
			t.Fatal(err)
		}
		d.dispatchAll()
		x2, _ := d.store.Execution(xs2[0].ID)
		if pending, _ := d.store.Inbox(store.Inbox{TaskID: x2.TaskID, Unread: true, Unnudged: true}); len(pending) > 0 {
			ids := make([]string, len(pending))
			for i, pm := range pending {
				ids[i] = pm.ID
			}
			d.store.MarkNudged(ids, time.Now())
		}
		intrInRoundAt := time.Now()
		s.noteBusy(intrInRoundAt)
		s.mu.Lock()
		s.noteGrokPromptLocked("Posse 注入后被中断", intrInRoundAt)
		s.mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		s.noteInterrupt(time.Now())
		s.SetAgent(host.AgentState{Status: agent.StatusIdle, Event: "Interrupt", SessionID: sid, At: time.Now()})
		idleAt := s.noteIdle(time.Now())
		time.Sleep(discIdleInterruptGrace + 15*time.Millisecond)
		d.checkDiscWorkerIdle(s, 0, idleAt)
		if x2After, _ := d.store.Execution(x2.ID); x2After.State != store.ExecInterrupted {
			t.Fatalf("expected ExecInterrupted, got %+v", x2After)
		}
		d.syncNativeBotSessionFor(m, s, true)

		s.mu.Lock()
		s.noteStopReplyLocked("中断后的无 prompt 终端直输回复", false, time.Now())
		s.mu.Unlock()
		d.syncNativeBotSessionFor(m, s, true)

		msgsFinal, _ := d.store.DiscMessages(disc.Key, 0, 50)
		syncedFinal := filterSyncedMsgs(msgsFinal)
		if len(syncedFinal) != 4 || syncedFinal[3].Body != "中断后的无 prompt 终端直输回复" {
			t.Fatalf("post-interrupt manual Stop reply without prompt must NOT be swallowed, got %+v", syncedFinal)
		}
	})
}

// TestNativeBotLocalOriginTaskAskNudgeDedupAndRotationRecovery 回归 P1-3：
// 1. LocalOnly 子任务 taskAsk 经 PTY/Stop hook 注入的提醒文本必须自动登记去重摘要，绝不污染聊天窗；
// 2. 协调者旧终端轮换至新存活 worker 时，taskAsk 自动迁转 Coordinator 并重投提醒；
// 3. 协调者空闲回收无存活 worker 时，taskAsk 经纯本地唤醒消息（origin-local-...-ask-...）拉起 --resume 且零飞书外发。
func TestNativeBotLocalOriginTaskAskNudgeDedupAndRotationRecovery(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "ask-dedup.jsonl")
	const sid = "claude-ask-sid-1"
	d, w, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)
	fc := attachTestLarkGateway(t, d, w, disc, m, "p2p", true)
	d.syncNativeBotSessionFor(m, s, true)

	// 创建一条 LocalOnly 子任务
	subTask := store.Task{
		ID: "k_ask_local_1", Title: "子任务提问测试", Spec: "work",
		Coordinator: s.ID, WorkspaceID: w.ID, Worker: "t_sub_ask_1",
		Agent: "claude", Status: store.TaskRunning, CreatedAt: time.Now(),
	}
	origin := store.TaskOrigin{
		TaskID: subTask.ID, DiscussionKey: disc.Key, MemberID: m.ID,
		Trust: store.TrustOwner, LocalOnly: true, CreatedAt: time.Now(),
	}
	if err := d.store.AddTaskWithOrigin(subTask, &origin); err != nil {
		t.Fatalf("AddTaskWithOrigin: %v", err)
	}

	// 1. 存活协调者收到 taskAsk 提醒 -> takeNudgeBatch 自动登记去重摘要 -> transcript 出现提醒与内部协调回复时不污染聊天窗
	q1 := store.Message{ID: store.NewID("m_"), TaskID: subTask.ID, Kind: "question", Body: "用哪个端口？", CreatedAt: time.Now()}
	if err := d.store.AddMessage(q1); err != nil {
		t.Fatal(err)
	}
	batch := d.takeNudgeBatch(s.ID, false, false)
	if batch.text == "" || batch.nudgeDigestKey == "" {
		t.Fatalf("expected non-empty nudge batch with digest key, got %+v", batch)
	}
	appendLineFile(t, transcript, fmt.Sprintf(`{"type":"user","uuid":"u-nudge-1","timestamp":"2026-12-30T10:10:00Z","message":{"role":"user","content":%q}}`, batch.text))
	appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-nudge-1","timestamp":"2026-12-30T10:10:02Z","message":{"role":"assistant","content":[{"type":"text","text":"我已通过 posse task reply 回复子任务使用 8080 端口。"}]}}`)
	d.syncNativeBotSessionFor(m, s, true)

	msgsAfterNudge, _ := d.store.DiscMessages(disc.Key, 0, 50)
	if synced := filterSyncedMsgs(msgsAfterNudge); len(synced) != 0 {
		t.Fatalf("taskAsk system nudge & internal reply must NOT pollute chat window, got %+v", synced)
	}

	// 2. 协调者终端空闲回收（无存活终端）-> ReleaseWorker 后触发 notifyLocalOriginTaskQuestion，走纯本地唤醒拉起 --resume 且零飞书外发
	d.destroyTerminal(s.ID, time.Second)
	if _, err := d.store.ReleaseWorker(m.ID, true); err != nil {
		t.Fatalf("ReleaseWorker: %v", err)
	}
	q2 := store.Message{ID: store.NewID("m_"), TaskID: subTask.ID, Kind: "question", Body: "回收后该选 A 还是 B？", CreatedAt: time.Now()}
	if err := d.store.AddMessage(q2); err != nil {
		t.Fatal(err)
	}
	d.notifyLocalOriginTaskQuestion(subTask, origin, q2)

	msgsWake, _ := d.store.DiscMessages(disc.Key, 0, 50)
	wantCID := "origin-local-" + subTask.ID + "-ask-" + q2.ID
	foundWake := false
	for _, msg := range msgsWake {
		if msg.ClientID == wantCID && strings.Contains(msg.Body, "posse task reply "+q2.ID) {
			foundWake = true
		}
	}
	if !foundWake {
		t.Fatalf("expected pure-local ask wakeup message %s when coordinator reclaimed, got %+v", wantCID, msgsWake)
	}
	execs, _ := d.store.Executions(disc.Key)
	for _, ex := range execs {
		if d.store.DiscMessageClientID(ex.Message) == wantCID && !d.isLocalOnlyExec(ex.ID) {
			t.Fatalf("ask wakeup exec %s must satisfy isLocalOnlyExec", ex.ID)
		}
	}
	if fc.sentCount() != 0 {
		t.Fatalf("local ask wakeup must emit 0 Feishu outbound messages, got %d", fc.sentCount())
	}

	// 3. 协调者有新存活 worker 时迁转 Coordinator：重新绑定新 worker 后触发 notifyLocalOriginTaskQuestion
	subTask2 := store.Task{
		ID: "k_ask_rot_2", Title: "轮换测试", Spec: "work",
		Coordinator: "t_dead_old_coord", WorkspaceID: w.ID, Worker: "t_sub_rot_2",
		Agent: "claude", Status: store.TaskRunning, CreatedAt: time.Now(),
	}
	origin2 := store.TaskOrigin{
		TaskID: subTask2.ID, DiscussionKey: disc.Key, MemberID: m.ID,
		Trust: store.TrustOwner, LocalOnly: true, CreatedAt: time.Now(),
	}
	if err := d.store.AddTaskWithOrigin(subTask2, &origin2); err != nil {
		t.Fatal(err)
	}
	// 让新轮次绑定新存活 worker
	d.dispatchAll()
	mRot, _ := d.store.Member(m.ID)
	if mRot.Worker == "" || d.liveSession(mRot.Worker) == nil {
		t.Fatalf("expected new live worker after dispatchAll, got %+v", mRot)
	}
	q3 := store.Message{ID: store.NewID("m_"), TaskID: subTask2.ID, Kind: "question", Body: "轮换后提问", CreatedAt: time.Now()}
	if err := d.store.AddMessage(q3); err != nil {
		t.Fatal(err)
	}
	d.notifyLocalOriginTaskQuestion(subTask2, origin2, q3)
	tRot, err := d.store.Task(subTask2.ID)
	if err != nil || tRot.Coordinator != mRot.Worker {
		t.Fatalf("expected Task.Coordinator rotated to %s, got %+v err=%v", mRot.Worker, tRot, err)
	}
}

// TestNativeBotUndeliveredPosseDigestCleanupAndGrokHookOnlyCleanup 回归 P1-4：
// 1. 软停在投递前（native_prompt 未提醒 / 未接单）清理 exec_id 摘要，后续终端直输同文「继续」完整同步；
// 2. failUnacceptedDelivery 中止未接单轮次清理 exec_id 摘要，后续终端直输同文「继续」完整同步；
// 3. Grok 2.x 无 chat_history.jsonl 且未带 prompt 的轮次结算后仅清 user 摘要保留 assistant 摘要。
func TestNativeBotUndeliveredPosseDigestCleanupAndGrokHookOnlyCleanup(t *testing.T) {
	t.Run("soft_stop_before_delivery_and_fail_unaccepted_delivery", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "undelivered.jsonl")
		const sid = "claude-undeliv-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)
		d.syncNativeBotSessionFor(m, s, true)

		// 阻止 deliver 在 5s nudgeQuiet 内立即取走消息，准确模拟“在投递前用户点击软停”
		_ = s.Send([]byte(" "))
		_, xs1, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "继续", Target: m.ID, Targets: []string{m.ID},
			ClientID: "undeliv-stop-1", At: time.Now(),
		})
		if err != nil || len(xs1) != 1 {
			t.Fatalf("post: %v", err)
		}
		d.dispatchAll()
		x1, _ := d.store.Execution(xs1[0].ID)
		if err := d.stopActiveExecution(context.Background(), x1, stopExecOptions{mode: stopExecUser, skipKick: true}); err != nil {
			t.Fatalf("stopActiveExecution: %v", err)
		}
		if digs, _ := d.store.ListNativeSyncDigests(m.ID, time.Now()); len(digs) != 0 {
			t.Fatalf("soft-stop before delivery must delete pre-written user digest, left=%+v", digs)
		}

		// 随后用户直接在终端输入「继续」-> 必须完整同步提问与答复，绝不被误吞
		appendLineFile(t, transcript, `{"type":"user","uuid":"u-manual-1","timestamp":"2026-12-30T10:20:00Z","message":{"role":"user","content":"继续"}}`)
		appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-manual-1","timestamp":"2026-12-30T10:20:01Z","message":{"role":"assistant","content":[{"type":"text","text":"好的，这是手动继续的新答复。"}]}}`)
		d.syncNativeBotSessionFor(m, s, true)

		msgs1, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced1 := filterSyncedMsgs(msgs1)
		if len(synced1) != 2 || synced1[0].Body != "继续" || synced1[1].Body != "好的，这是手动继续的新答复。" {
			t.Fatalf("manual '继续' after undelivered soft-stop must sync cleanly, got %+v", synced1)
		}

		// 模拟 failUnacceptedDelivery：轮次未接单被中止后同样必须清摘要
		_ = s.Send([]byte(" "))
		_, xs2, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "继续", Target: m.ID, Targets: []string{m.ID},
			ClientID: "undeliv-fail-2", At: time.Now(),
		})
		if err != nil || len(xs2) != 1 {
			t.Fatalf("post2: %v", err)
		}
		d.dispatchAll()
		x2, _ := d.store.Execution(xs2[0].ID)
		d.failUnacceptedDelivery(s, deliverConfirmSpec{
			terminalID:    s.ID,
			agentName:     "claude",
			workerTaskIDs: []string{x2.TaskID},
		})
		if digs, _ := d.store.ListNativeSyncDigests(m.ID, time.Now()); len(digs) != 0 {
			t.Fatalf("failUnacceptedDelivery must delete pre-written user digest, left=%+v", digs)
		}
	})

	t.Run("grok_hook_only_no_prompt_cleans_user_digest_keeps_assistant", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-clean-user-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, "")
		d.syncNativeBotSessionFor(m, s, true)

		_ = s.Send([]byte(" "))
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "继续", Target: m.ID, Targets: []string{m.ID},
			ClientID: "grok-posse-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatalf("post: %v", err)
		}
		d.dispatchAll()
		xActive, _ := d.store.Execution(xs[0].ID)
		if !d.finalizeNativeBotRound(s, disc, store.Task{ID: xActive.TaskID}, xActive, "Grok Posse 回复") {
			t.Fatal("finalizeNativeBotRound failed")
		}
		// user 摘要应已清理，assistant 摘要仍保留用于去重本轮 Stop hook
		digs, _ := d.store.ListNativeSyncDigests(m.ID, time.Now())
		if len(digs) != 1 || digs[0].Role != store.NativeSyncRoleAssistant {
			t.Fatalf("expected only assistant digest remaining for Grok hook-only, got %+v", digs)
		}
		// 消费完本轮 Stop 回复（零双写）后，终端直输「继续」与回复必须正常同步
		t1 := time.Now()
		s.mu.Lock()
		s.noteStopReplyLocked("Grok Posse 回复", false, t1)
		s.mu.Unlock()
		d.syncNativeBotSessionFor(m, s, true)

		s.mu.Lock()
		s.noteGrokPromptLocked("继续", t1.Add(time.Second))
		s.noteStopReplyLocked("手动继续的 Grok 答复", false, t1.Add(2*time.Second))
		s.mu.Unlock()
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "继续" || synced[1].Body != "手动继续的 Grok 答复" {
			t.Fatalf("manual '继续' in Grok hook-only must sync cleanly, got %+v", synced)
		}
	})
}

// TestNativeBotSyncPasteImageAndGrokLiteralTagDedup 回归 P1-5：
// 1. 含 posse-paste-* 图片路径的 Posse 消息经 history 剥离图片路径后仍凭 altDigest 精确去重，零双写；
// 2. Grok 以时间戳开头的 Posse 消息零双写；终端正文讨论 <agents_md>/<rules>/<user_info> 字面量不被误清空或串轮。
func TestNativeBotSyncPasteImageAndGrokLiteralTagDedup(t *testing.T) {
	t.Run("claude_paste_image_path_dedup", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "paste.jsonl")
		const sid = "claude-paste-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)
		d.syncNativeBotSessionFor(m, s, true)

		pasteBody := "/tmp/posse-paste-20261230.png\n看下这个报错"
		_ = s.Send([]byte(" "))
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: pasteBody, Target: m.ID, Targets: []string{m.ID},
			ClientID: "paste-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatal(err)
		}
		d.dispatchAll()
		xActive, _ := d.store.Execution(xs[0].ID)
		if !d.finalizeNativeBotRound(s, disc, store.Task{ID: xActive.TaskID}, xActive, "这是空指针问题。") {
			t.Fatal("finalize failed")
		}
		// history 解析 Claude transcript 时会剥离 /tmp/posse-paste-*.png，仅余 "看下这个报错"
		appendLineFile(t, transcript, fmt.Sprintf(`{"type":"user","uuid":"u-paste","timestamp":"2026-12-30T10:30:00Z","message":{"role":"user","content":%q}}`, pasteBody))
		appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-paste","timestamp":"2026-12-30T10:30:01Z","message":{"role":"assistant","content":[{"type":"text","text":"这是空指针问题。"}]}}`)
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if synced := filterSyncedMsgs(msgs); len(synced) != 0 {
			t.Fatalf("paste-image Posse turn must not double-write, got %+v", synced)
		}
	})

	t.Run("grok_timestamp_dedup_and_literal_tag_no_smear", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-tag-1"
		histPath := filepath.Join(tmpHome, ".grok", "sessions", "proj", sid, "chat_history.jsonl")
		if err := os.MkdirAll(filepath.Dir(histPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(histPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		d, _, disc, m, s := setupNativeBotTestEnv(t, "grok", sid, histPath)
		d.syncNativeBotSessionFor(m, s, true)

		// 1. 以时间戳开头的 Posse 消息 -> 零双写
		tsPrompt := "2026-12-30 10:00:00 panic in main"
		_ = s.Send([]byte(" "))
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: tsPrompt, Target: m.ID, Targets: []string{m.ID},
			ClientID: "grok-ts-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatal(err)
		}
		d.dispatchAll()
		xActive, _ := d.store.Execution(xs[0].ID)
		if !d.finalizeNativeBotRound(s, disc, store.Task{ID: xActive.TaskID}, xActive, "堆栈定位完成。") {
			t.Fatal("finalize failed")
		}
		appendLineFile(t, histPath, fmt.Sprintf(`{"type":"user","prompt_index":1,"content":%q}`, tsPrompt))
		appendLineFile(t, histPath, `{"type":"assistant","content":"堆栈定位完成。"}`)

		// 2. 随后用户在终端直输讨论 <agents_md> 与 <rules> 字面量 -> 必须作为独立回合完整保留，绝不误清空或串进上一轮
		tagQ := "请说明 <agents_md> 和 <rules> 的加载顺序"
		appendLineFile(t, histPath, fmt.Sprintf(`{"type":"user","prompt_index":2,"content":%q}`, tagQ))
		appendLineFile(t, histPath, `{"type":"assistant","content":"按目录层级自顶向下加载。"}`)

		d.syncNativeBotSessionFor(m, s, true)
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != tagQ || synced[1].Body != "按目录层级自顶向下加载。" {
			t.Fatalf("expected timestamp Posse deduped & literal-tag manual turn preserved, got %+v", synced)
		}
	})
}

// TestNativeBotIdleThrottleAndGrokFileStatCache 回归 P2-2：
// 1. 静止空闲成员反复巡检不重复调用 resolveNativeSyncTarget（零 FD 枚举 / 零 Glob）；
// 2. Grok 忙碌态下 chat_history.jsonl 未变时命中 stat 缓存跳过全文件重读解析。
func TestNativeBotIdleThrottleAndGrokFileStatCache(t *testing.T) {
	t.Run("idle_member_skips_target_resolve", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		d, _, _, _, _ := setupNativeBotTestEnv(t, "grok", "grok-idle-1", "")

		// 首拍建立基线
		d.syncNativeBotSessions()
		baseCalls := d.disc.nativeSync.targetResolveCalls.Load()
		if baseCalls == 0 {
			t.Fatal("expected initial targetResolveCalls > 0")
		}
		// 连续 5 次空闲巡检必须全部命中前置节流，零额外 resolveNativeSyncTarget 调用
		for i := 0; i < 5; i++ {
			d.syncNativeBotSessions()
		}
		if got := d.disc.nativeSync.targetResolveCalls.Load(); got != baseCalls {
			t.Fatalf("idle scans must skip resolveNativeSyncTarget: before=%d after=%d", baseCalls, got)
		}
	})

	t.Run("grok_busy_unchanged_file_skips_reread", func(t *testing.T) {
		tmpHome := t.TempDir()
		t.Setenv("HOME", tmpHome)
		const sid = "grok-cache-1"
		histPath := filepath.Join(tmpHome, ".grok", "sessions", "proj", sid, "chat_history.jsonl")
		appendLineFile(t, histPath, `{"type":"user","prompt_index":1,"content":"缓存测试"}`)
		appendLineFile(t, histPath, `{"type":"assistant","content":"ok"}`)
		d, _, _, m, s := setupNativeBotTestEnv(t, "grok", sid, histPath)

		d.syncNativeBotSessionFor(m, s, true)
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: sid, TranscriptPath: histPath, At: time.Now()})
		// 切到 busy 后首拍读一次并缓存 (path, size, mtime, busy=true)
		d.syncNativeBotSessionFor(m, s, true)
		readsAfterBusy1 := d.disc.nativeSync.grokHistoryReadCalls.Load()
		// 连续 4 次忙碌态巡检且文件未变：零全量重读
		for i := 0; i < 4; i++ {
			d.syncNativeBotSessionFor(m, s, true)
		}
		if got := d.disc.nativeSync.grokHistoryReadCalls.Load(); got != readsAfterBusy1 {
			t.Fatalf("unchanged Grok chat_history.jsonl during busy must hit stat cache: before=%d after=%d", readsAfterBusy1, got)
		}
		// 文件追加新行后立即失效并重读
		appendLineFile(t, histPath, `{"type":"user","prompt_index":2,"content":"新写入触发失效"}`)
		d.syncNativeBotSessionFor(m, s, true)
		if got := d.disc.nativeSync.grokHistoryReadCalls.Load(); got != readsAfterBusy1+1 {
			t.Fatalf("modified Grok file must invalidate stat cache: want %d got %d", readsAfterBusy1+1, got)
		}
	})
}

// TestLarkActiveExecutionAndStatusExcludeLocalOnlyWakeup 回归 P2-3：
// 飞书 ActiveExecutionForBinding、ExecutionForTerminal 与 StatusExtras.QueuedCount 均必须过滤 LocalOnly 唤醒轮次，
// 防止飞书 /stop 越界中断本机纯本地子任务汇总轮次。
func TestLarkActiveExecutionAndStatusExcludeLocalOnlyWakeup(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "p23.jsonl")
	d, w, disc, m, s := setupNativeBotTestEnv(t, "claude", "sid-p23", transcript)
	_, binding := attachTestLarkGatewayWithConfig(t, d, w, disc, m, "group", false, "")
	h := larkHost{d: d}

	// 派发第 1 条纯本地唤醒轮次（进入 running）与第 2 条排队纯本地轮次（留在 queued）
	_ = s.Send([]byte(" "))
	_, xs1, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "[Managed subtask k_1 done]", Target: m.ID, Targets: []string{m.ID},
		ClientID: "origin-local-k_1-done", At: time.Now(),
	})
	if err != nil || len(xs1) != 1 {
		t.Fatal(err)
	}
	d.dispatchAll()
	if _, _, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "[Managed subtask k_2 done]", Target: m.ID, Targets: []string{m.ID},
		ClientID: "origin-local-k_2-done", At: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	if snap, ok := h.ActiveExecutionForBinding(binding); ok {
		t.Fatalf("ActiveExecutionForBinding must exclude LocalOnly wakeup exec, got %+v", snap)
	}
	if snap, ok := h.ExecutionForTerminal(s.ID); ok {
		t.Fatalf("ExecutionForTerminal must exclude LocalOnly wakeup exec, got %+v", snap)
	}
	if extras := h.StatusExtras(binding); extras.QueuedCount != 0 {
		t.Fatalf("StatusExtras.QueuedCount must exclude LocalOnly queued execs, got %d", extras.QueuedCount)
	}
}

// TestNativeBotFollowerWideTailExpansionAndSameSecondCollision 回归 P2-4：
// 1. 单轮超 400 条工具消息后进程重启（KindSnapshot HasMore=true）：自动扩窗定位锚点，不误判重基线吞新回复；
// 2. Antigravity 秒级时间戳同秒连续两条同文「继续」消息均生成不碰撞的幂等键，重启后零重复。
func TestNativeBotFollowerWideTailExpansionAndSameSecondCollision(t *testing.T) {
	t.Run("wide_tail_over_400_tools_avoids_false_rebaseline", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "wide-tail.jsonl")
		const sid = "claude-wide-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", sid, transcript)

		// Turn 1 建立基线
		appendLineFile(t, transcript, `{"type":"user","uuid":"u-base-1","timestamp":"2026-12-30T10:00:00Z","message":{"role":"user","content":"基线问题"}}`)
		appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-base-1","timestamp":"2026-12-30T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"基线答复"}]}}`)
		d.syncNativeBotSessionFor(m, s, true)

		// Turn 2 包含 420 条工具步 + 最终答复，将 Turn 1 挤出 400 条常规尾窗
		appendLineFile(t, transcript, `{"type":"user","uuid":"u-big-2","timestamp":"2026-12-30T10:01:00Z","message":{"role":"user","content":"跑完长工具链"}}`)
		for i := 0; i < 420; i++ {
			appendLineFile(t, transcript, fmt.Sprintf(`{"type":"assistant","uuid":"t-use-%d","timestamp":"2026-12-30T10:01:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"call_%d","name":"Read","input":{}}]}}`, i, i))
		}
		appendLineFile(t, transcript, `{"type":"assistant","uuid":"a-big-2","timestamp":"2026-12-30T10:02:00Z","message":{"role":"assistant","content":[{"type":"text","text":"420 步全部执行完成。"}]}}`)

		// 模拟进程重启使 Follower 走 KindSnapshot（400 条常规尾窗不含 a-base-1）
		d.dropNativeBotSync(m.ID)
		mFresh, _ := d.store.Member(m.ID)
		d.syncNativeBotSessionFor(mFresh, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 2 || synced[0].Body != "跑完长工具链" || synced[1].Body != "420 步全部执行完成。" {
			t.Fatalf("wide tail (>400 tool msgs) must locate anchor and sync Turn 2, got %+v", synced)
		}
	})

	t.Run("antigravity_same_second_identical_messages_no_collision", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "transcript_full.jsonl")
		const sid = "agy-same-sec-1"
		d, _, disc, m, s := setupNativeBotTestEnv(t, "antigravity", sid, transcript)

		appendLineFile(t, transcript, `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-30T09:59:00Z","content":"<USER_REQUEST>基线</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-30T09:59:01Z","content":"基线答复"}`)
		d.syncNativeBotSessionFor(m, s, true)

		// 同秒连续两轮完全相同的「继续」与「好的」
		appendLineFile(t, transcript, `{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-30T10:00:00Z","content":"<USER_REQUEST>继续</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-30T10:00:00Z","content":"好的"}`)
		d.syncNativeBotSessionFor(m, s, true)

		appendLineFile(t, transcript, `{"step_index":5,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-30T10:00:00Z","content":"<USER_REQUEST>继续</USER_REQUEST>"}`)
		appendLineFile(t, transcript, `{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-30T10:00:00Z","content":"好的"}`)
		d.syncNativeBotSessionFor(m, s, true)

		msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
		synced := filterSyncedMsgs(msgs)
		if len(synced) != 4 {
			t.Fatalf("expected 4 synced msgs (2 same-second identical turns), got %d: %+v", len(synced), synced)
		}

		// 重启后再同步一次：全量快照与跨增量 Tick 产出的 #2 消歧键完全一致，零重复
		d.dropNativeBotSync(m.ID)
		mFresh, _ := d.store.Member(m.ID)
		d.syncNativeBotSessionFor(mFresh, s, true)
		msgsAfter, _ := d.store.DiscMessages(disc.Key, 0, 50)
		if len(filterSyncedMsgs(msgsAfter)) != 4 {
			t.Fatalf("restart after same-second turns must not duplicate, got %d", len(filterSyncedMsgs(msgsAfter)))
		}
	})
}

// TestNativeBotTaskGroupAggregateWakeupRollbackAndSoftStopIsolation 回归 P2-5：
// 1. taskStartGroup 半途失败回滚必须删除 task_origins，不向协调者注入虚假的用户停止注记；
// 2. taskStartGroup 纯本地任务组等全组结案后一次性发单条聚合回传卡（origin-local-group-<gid>）且零飞书外发；
// 3. 单轮用户软停（stopExecUser）仅取消显式 --dispatch 子任务，不误杀同轮派出的独立纯本地开发子任务。
func TestNativeBotTaskGroupAggregateWakeupRollbackAndSoftStopIsolation(t *testing.T) {
	createFakeAgentBins(t)

	t.Run("group_aggregate_single_local_wakeup", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "grp.jsonl")
		d, w, disc, m, s := setupNativeBotTestEnv(t, "claude", "sid-grp-1", transcript)
		d.launcher.Home = d.cfg.Home
		fc := attachTestLarkGateway(t, d, w, disc, m, "p2p", true)

		rawRes, err := d.taskStartGroupRun(context.Background(), taskStartGroupParams{
			Caller: s.ID,
			Title:  "并行调研",
			Spec:   "analyze module",
			Targets: []agent.TargetSpec{
				{Agent: "claude"},
				{Agent: "codex"},
			},
		})
		if err != nil {
			t.Fatalf("taskStartGroupRun: %v", err)
		}
		res := rawRes.(taskGroupStartResult)
		if len(res.Tasks) != 2 || res.Group == "" {
			t.Fatalf("unexpected group result: %+v", res)
		}
		for _, ti := range res.Tasks {
			o, oerr := d.store.TaskOrigin(ti.ID)
			if oerr != nil || !o.LocalOnly {
				t.Fatalf("group task %s expected LocalOnly origin, got %+v err=%v", ti.ID, o, oerr)
			}
		}

		// 第 1 个子任务完成：同组仍有 running 任务，暂缓唤醒（不产生任何讨论回传消息）
		if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
			"task": res.Tasks[0].ID, "caller": res.Tasks[0].Worker, "summary": "结论 A",
		})); err != nil {
			t.Fatalf("taskDone #1: %v", err)
		}
		msgsMid, _ := d.store.DiscMessages(disc.Key, 0, 50)
		for _, msg := range msgsMid {
			if strings.HasPrefix(msg.ClientID, "origin-local-") {
				t.Fatalf("must defer group wakeup while sibling still running, got %+v", msg)
			}
		}

		// 第 2 个子任务完成：全组结案，只产出 1 条聚合 origin-local-group-<gid> 消息，含全部两条结论，且零飞书外发
		if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
			"task": res.Tasks[1].ID, "caller": res.Tasks[1].Worker, "summary": "结论 B",
		})); err != nil {
			t.Fatalf("taskDone #2: %v", err)
		}
		msgsEnd, _ := d.store.DiscMessages(disc.Key, 0, 50)
		wantCID := "origin-local-group-" + res.Group
		var groupMsgs []store.DiscMessage
		for _, msg := range msgsEnd {
			if strings.HasPrefix(msg.ClientID, "origin-local-") {
				groupMsgs = append(groupMsgs, msg)
			}
		}
		if len(groupMsgs) != 1 || groupMsgs[0].ClientID != wantCID ||
			!strings.Contains(groupMsgs[0].Body, "结论 A") || !strings.Contains(groupMsgs[0].Body, "结论 B") {
			t.Fatalf("expected 1 aggregated group wakeup %s containing both summaries, got %+v", wantCID, groupMsgs)
		}
		if fc.sentCount() != 0 {
			t.Fatalf("group local wakeup must emit 0 Feishu outbound messages, got %d", fc.sentCount())
		}
	})

	t.Run("group_rollback_deletes_origin_no_fake_notice", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "grp-rb.jsonl")
		d, _, disc, m, s := setupNativeBotTestEnv(t, "claude", "sid-grp-rb", transcript)
		d.launcher.Home = d.cfg.Home
		d.launcher.Exe = "/bin/true"

		// 在 GrokHookDir 路径放置普通文件：预检全部通过，第 1 项 claude 成功建单并写 task_origins，
		// 第 2 项 grok 写 hooks 目录报 ENOTDIR 确定性触发 taskStartGroupRun.rollback()。
		if err := os.WriteFile(agent.GrokHookDir(d.launcher.Home), []byte("block-mkdir"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, err := d.taskStartGroupRun(context.Background(), taskStartGroupParams{
			Caller: s.ID,
			Title:  "回滚测试",
			Spec:   "test rollback",
			Targets: []agent.TargetSpec{
				{Agent: "claude"},
				{Agent: "grok"},
			},
		})
		if err == nil {
			t.Fatal("expected 2nd target launch failure to trigger rollback")
		}
		// 确认回滚后的任务不残留 task_origins，且不会向下一轮协调者注入虚假停止注记
		allTasks, _ := d.store.Tasks(store.TaskFilter{})
		for _, tk := range allTasks {
			if tk.Title == "回滚测试" {
				if o, oerr := d.store.TaskOrigin(tk.ID); oerr == nil {
					t.Fatalf("rolled-back task %s must not keep task_origin: %+v", tk.ID, o)
				}
			}
		}
		// 再派一轮对话，验证 context 中不含 "STOPPED by the user"
		_ = s.Send([]byte(" "))
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "回滚后的正常新问题", Target: m.ID, Targets: []string{m.ID},
			ClientID: "after-rb-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatal(err)
		}
		d.dispatchAll()
		if ctxText := d.store.ExecutionContext(xs[0].ID); strings.Contains(ctxText, "STOPPED by") {
			t.Fatalf("rolled-back group task must NOT inject fake stopped notice, got context=%q", ctxText)
		}
	})

	t.Run("soft_stop_preserves_independent_local_subtask", func(t *testing.T) {
		transcript := filepath.Join(t.TempDir(), "softstop-iso.jsonl")
		d, w, disc, m, s := setupNativeBotTestEnv(t, "claude", "sid-softstop-iso", transcript)
		d.launcher.Home = d.cfg.Home
		roBot, err := d.store.SaveBot(store.Bot{Name: "ROHelper", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
		if err != nil {
			t.Fatal(err)
		}

		// 开启一轮正在运行的对话 x1
		_ = s.Send([]byte(" "))
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: disc.Key, Body: "开始派活", Target: m.ID, Targets: []string{m.ID},
			ClientID: "softstop-round-1", At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatal(err)
		}
		d.dispatchAll()
		x1, _ := d.store.Execution(xs[0].ID)

		// 本轮同时派出 1 个纯本地后台开发子任务和 1 个显式 --dispatch 托管查询子任务
		rawLocal, err := d.taskStartRun(context.Background(), taskStartParams{
			Caller: s.ID, Agent: "claude", Title: "本地后台开发", Spec: "implement feature",
		})
		if err != nil {
			t.Fatalf("taskStartRun local: %v", err)
		}
		tLocal := rawLocal.(taskInfo)
		rawDisp, err := d.taskStartRun(context.Background(), taskStartParams{
			Caller: s.ID, Dispatch: true, Bot: roBot.Name, Title: "托管查询", Spec: "readonly check",
		})
		if err != nil {
			t.Fatalf("taskStartRun dispatch: %v", err)
		}
		tDisp := rawDisp.(taskInfo)

		// 用户软停当前轮次 x1：必须停止 --dispatch 托管子任务，同时保留独立纯本地子任务继续运行
		if err := d.stopActiveExecution(context.Background(), x1, stopExecOptions{mode: stopExecUser, skipKick: true}); err != nil {
			t.Fatalf("stopActiveExecution: %v", err)
		}
		gotDisp, _ := d.store.Task(tDisp.ID)
		gotLocal, _ := d.store.Task(tLocal.ID)
		if gotDisp.Status != store.TaskStopped {
			t.Fatalf("expected --dispatch subtask stopped on soft-stop, got %s", gotDisp.Status)
		}
		if gotLocal.Status != store.TaskRunning {
			t.Fatalf("expected independent LocalOnly subtask to stay running on single-round soft-stop, got %s", gotLocal.Status)
		}

		// 讨论归档时仍连同纯本地子任务一起清理
		d.cancelOriginTasksForDiscussion(disc.Key, "", "discussion archived")
		gotLocalAfterArchive, _ := d.store.Task(tLocal.ID)
		if gotLocalAfterArchive.Status != store.TaskStopped {
			t.Fatalf("expected LocalOnly subtask stopped on discussion archive, got %s", gotLocalAfterArchive.Status)
		}
	})
}
