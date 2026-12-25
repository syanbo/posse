package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

// recordingTerminal 包装真实终端以精确记录 Inject 写入的字节序列，用于断言单次 0x1b。
type recordingTerminal struct {
	host.Terminal
	mu       sync.Mutex
	injected [][]byte
}

func (r *recordingTerminal) Inject(data []byte) error {
	cp := append([]byte(nil), data...)
	r.mu.Lock()
	r.injected = append(r.injected, cp)
	r.mu.Unlock()
	return r.Terminal.Inject(data)
}

func (r *recordingTerminal) escCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, b := range r.injected {
		n += bytes.Count(b, []byte{0x1b})
	}
	return n
}

func (r *recordingTerminal) allInjected() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []byte
	for _, b := range r.injected {
		out = append(out, b...)
	}
	return out
}

func (r *recordingTerminal) resetRecorded() {
	r.mu.Lock()
	r.injected = nil
	r.mu.Unlock()
}

func callCLIDiscStopRPC(t *testing.T, d *Daemon, execID string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-stop-rpc-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "cli.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := rpc.NewServer()
	srv.Handle("discussion.stop", d.discStop)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	defer func() {
		cancel()
		_ = ln.Close()
		<-done
	}()
	var out store.Execution
	if err := rpc.Call(context.Background(), sock, "discussion.stop", map[string]any{"execution": execID}, &out); err != nil {
		t.Fatalf("cli rpc discussion.stop: %v", err)
	}
}

// setupNativeStopHarness 创建一个原生 1:1 机器人会话（claude/codex/antigravity）并返回可观测注入字节的启动器。
func setupNativeStopHarness(t *testing.T, agentName string) (*Daemon, store.Workspace, store.Discussion, store.Member, func() []*recordingTerminal) {
	t.Helper()
	d, w := newTestDaemon(t)
	d.disc.settle = 0
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, func() {})

	bot, err := d.store.SaveBot(store.Bot{
		Name:               "Native-" + agentName,
		Agent:              agentName,
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatalf("SaveBot: %v", err)
	}
	openRaw, err := d.roleChatOpen(context.Background(), mustJSON(map[string]any{"id": bot.ID}))
	if err != nil {
		t.Fatalf("roleChatOpen: %v", err)
	}
	disc := openRaw.(map[string]any)["discussion"].(store.Discussion)
	member := openRaw.(map[string]any)["member"].(store.Member)

	var mu sync.Mutex
	var terms []*recordingTerminal
	d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(ws, []string{"/bin/cat"}, name, 80, 24, store.Terminal{Cwd: ws.Path, BotID: bot.ID}, env...)
		if err != nil {
			return nil, err
		}
		rt := &recordingTerminal{Terminal: s.Terminal}
		s.Terminal = rt
		mu.Lock()
		terms = append(terms, rt)
		mu.Unlock()
		s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		return s, nil
	}
	getTerms := func() []*recordingTerminal {
		mu.Lock()
		defer mu.Unlock()
		return append([]*recordingTerminal(nil), terms...)
	}
	return d, w, disc, member, getTerms
}

// TestUnifiedStopNativeClaudeAndCodexSingleEscSoftStopAndReuse 验证原生 claude / codex 会话经飞书、桌面、手机、CLI 四端停止时：
// 1. 严格只向终端注入 1 次 0x1b；
// 2. 轮次结算为 stopped（不会被后续空闲复核误改写为 interrupted），挂起审批同步释放；
// 3. worker 终端与进程保留，回到空闲后下一条消息仍在原 worker（同 ID 与同 PID）上执行。
func TestUnifiedStopNativeClaudeAndCodexSingleEscSoftStopAndReuse(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	discIdleInterruptGrace = 20 * time.Millisecond
	defer func() { discIdleInterruptGrace = oldGrace }()

	clients := []struct {
		name string
		stop func(t *testing.T, d *Daemon, execID string)
	}{
		{
			name: "desktop",
			stop: func(t *testing.T, d *Daemon, execID string) {
				t.Helper()
				if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": execID})); err != nil {
					t.Fatalf("desktop discStop: %v", err)
				}
			},
		},
		{
			name: "mobile",
			stop: func(t *testing.T, d *Daemon, execID string) {
				t.Helper()
				if _, err := (mobileHost{d: d}).Discussions(context.Background(), "phone-1", "discussion.stop", mustJSON(map[string]any{"execution": execID})); err != nil {
					t.Fatalf("mobile discussion.stop: %v", err)
				}
			},
		},
		{
			name: "cli_rpc",
			stop: callCLIDiscStopRPC,
		},
		{
			name: "lark",
			stop: func(t *testing.T, d *Daemon, execID string) {
				t.Helper()
				if err := (larkHost{d: d}).StopExecution(execID); err != nil {
					t.Fatalf("lark StopExecution: %v", err)
				}
			},
		},
	}

	for _, ag := range []string{"claude", "codex"} {
		for _, cl := range clients {
			t.Run(ag+"_"+cl.name, func(t *testing.T) {
				d, _, disc, member, getTerms := setupNativeStopHarness(t, ag)

				r1 := postTo(t, d, disc, "round 1", member.ID, "")
				x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
				s1 := d.liveSession(x1.Worker)
				if s1 == nil || !s1.Running() {
					t.Fatalf("expected live worker session for %s", x1.Worker)
				}
				pid1 := s1.Pid()
				if ag == "codex" {
					s1.discussionHook("codex", "UserPromptSubmit", json.RawMessage(`{"turn_id":"turn-soft-1"}`), false)
				}

				// 挂起一条权限审批，确认软停同步释放
				holdRes := make(chan string, 1)
				go func() {
					holdRes <- d.perms.Hold(context.Background(), x1.Worker, ag,
						json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"ls"}}`), nil, nil)
				}()
				waitFor(t, "permission pending", func() bool { return d.perms.HasPending(x1.Worker) })

				cl.stop(t, d, x1.ID)

				select {
				case got := <-holdRes:
					if got != "deny" {
						t.Fatalf("pending permission resolved as %q, want deny", got)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("pending permission not cancelled by soft stop")
				}

				// 校验严格只发了 1 次 0x1b
				terms := getTerms()
				if len(terms) != 1 {
					t.Fatalf("expected 1 launched terminal, got %d", len(terms))
				}
				if esc := terms[0].escCount(); esc != 1 {
					t.Fatalf("expected exactly 1 Esc (0x1b) byte, got %d (raw=%x)", esc, terms[0].allInjected())
				}
				if raw := terms[0].allInjected(); !bytes.Equal(raw, []byte{0x1b}) {
					t.Fatalf("expected injected bytes [1b], got %x", raw)
				}

				// 校验轮次状态为 stopped 且 worker 保留绑定
				gotX1, err := d.store.Execution(x1.ID)
				if err != nil || gotX1.State != store.ExecStopped {
					t.Fatalf("x1 state = %q (err=%v), want stopped", gotX1.State, err)
				}
				gotTask, err := d.store.Task(x1.TaskID)
				if err != nil || gotTask.Status != store.TaskStopped {
					t.Fatalf("task status = %q (err=%v), want stopped", gotTask.Status, err)
				}
				mAfter, err := d.store.Member(member.ID)
				if err != nil || mAfter.Worker != x1.Worker || mAfter.TaskID != x1.TaskID {
					t.Fatalf("member binding lost after soft stop: %+v (want worker=%s task=%s)", mAfter, x1.Worker, x1.TaskID)
				}
				if cur := d.liveSession(x1.Worker); cur == nil || !cur.Running() || cur.Pid() != pid1 {
					t.Fatalf("worker process not preserved after soft stop: cur=%v", cur)
				}

				// 模拟 agent 收到单次 Esc 后退回空闲，确认不会把已 stopped 的轮次改写成 interrupted
				d.setAgent(s1, host.AgentState{Status: agent.StatusIdle, Event: "Interrupt", At: time.Now()})
				time.Sleep(discIdleInterruptGrace + 20*time.Millisecond)
				d.checkDiscWorkerIdle(s1, 0, time.Time{})
				if gotX1, _ := d.store.Execution(x1.ID); gotX1.State != store.ExecStopped {
					t.Fatalf("x1 state overwritten after idle check: %s", gotX1.State)
				}
				if !s1.discussionReady() {
					t.Fatalf("%s session not discussionReady after soft stop + idle", ag)
				}

				// 下一条消息必须在原 worker 终端与原进程上继续执行（不重新冷启动）
				r2 := postTo(t, d, disc, "round 2", member.ID, "")
				x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
				if x2.Worker != x1.Worker || x2.TaskID != x1.TaskID {
					t.Fatalf("round 2 did not reuse warm worker: got (%s,%s), want (%s,%s)", x2.Worker, x2.TaskID, x1.Worker, x1.TaskID)
				}
				if cur := d.liveSession(x2.Worker); cur == nil || cur.Pid() != pid1 {
					t.Fatalf("round 2 worker pid changed: got %v want %d", cur, pid1)
				}
				if len(getTerms()) != 1 {
					t.Fatalf("expected no cold relaunch on round 2, total launches=%d", len(getTerms()))
				}
			})
		}
	}
}

// TestUnifiedStopSoftFallbackEscalatesAfterTimeout 验证软停后若 worker 超时未回到就绪态，
// 自动解绑并硬停卡死终端，且排队中的下一轮由新 worker 顺利接手。
func TestUnifiedStopSoftFallbackEscalatesAfterTimeout(t *testing.T) {
	oldTimeout := discSoftStopFallbackTimeout
	discSoftStopFallbackTimeout = 120 * time.Millisecond
	defer func() { discSoftStopFallbackTimeout = oldTimeout }()

	d, _, disc, member, getTerms := setupNativeStopHarness(t, "claude")

	r1 := postTo(t, d, disc, "stuck round", member.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	oldWorker := x1.Worker

	if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": x1.ID})); err != nil {
		t.Fatalf("discStop: %v", err)
	}
	if esc := getTerms()[0].escCount(); esc != 1 {
		t.Fatalf("expected 1 Esc byte, got %d", esc)
	}
	// 刚软停时终端仍保活
	if s := d.liveSession(oldWorker); s == nil || !s.Running() {
		t.Fatal("expected worker alive immediately after soft stop")
	}

	// 期间再发一条排队消息：原 worker 卡死在 StatusWorking 无法接单，超时兜底必须解绑并启动新 worker 接手
	r2 := postTo(t, d, disc, "next round after stuck", member.ID, "")

	waitFor(t, "soft stop fallback destroys stuck worker", func() bool {
		return d.liveSession(oldWorker) == nil
	})
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	if x2.Worker == "" || x2.Worker == oldWorker {
		t.Fatalf("expected queued round 2 to run on fresh worker after fallback, got %q (old=%q)", x2.Worker, oldWorker)
	}
}

// TestUnifiedStopSoftFallbackGuards 验证 5 秒超时兜底的三大防误杀守卫：
// 1. 超时前已有新轮次在原 worker 上启动（即使此时 worker 又处于 working）绝不误杀；
// 2. 超时前 worker 已重启/代次 runGen 变化绝不误杀；
// 3. 超时前成员归属已变更绝不误杀。
func TestUnifiedStopSoftFallbackGuards(t *testing.T) {
	t.Run("new_round_started_before_timeout", func(t *testing.T) {
		oldTimeout := discSoftStopFallbackTimeout
		discSoftStopFallbackTimeout = 150 * time.Millisecond
		defer func() { discSoftStopFallbackTimeout = oldTimeout }()

		d, _, disc, member, _ := setupNativeStopHarness(t, "claude")

		r1 := postTo(t, d, disc, "round 1", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
		s1 := d.liveSession(x1.Worker)
		pid1 := s1.Pid()

		if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": x1.ID})); err != nil {
			t.Fatalf("discStop: %v", err)
		}
		// 快速退回空闲，立即发起并启动第 2 轮，再切回 working（模拟超时触发时正在执行新轮次）
		d.setAgent(s1, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
		r2 := postTo(t, d, disc, "round 2", member.ID, "")
		x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
		if x2.Worker != x1.Worker {
			t.Fatalf("expected round 2 on same worker %s, got %s", x1.Worker, x2.Worker)
		}
		d.setAgent(s1, host.AgentState{Status: agent.StatusWorking, At: time.Now()})

		// 等超过兜底超时窗口，确认不会误杀正在跑第 2 轮的 worker
		time.Sleep(discSoftStopFallbackTimeout + 120*time.Millisecond)
		cur := d.liveSession(x1.Worker)
		if cur == nil || !cur.Running() || cur.Pid() != pid1 {
			t.Fatalf("fallback wrongly killed worker running new round: cur=%v", cur)
		}
		if gotX2, err := d.store.Execution(x2.ID); err != nil || gotX2.State != store.ExecRunning {
			t.Fatalf("round 2 disturbed by stale soft-stop timer: %+v err=%v", gotX2, err)
		}
		if m, err := d.store.Member(member.ID); err != nil || m.Worker != x1.Worker {
			t.Fatalf("member binding disturbed by stale soft-stop timer: %+v err=%v", m, err)
		}
	})

	t.Run("rungen_changed_before_timeout", func(t *testing.T) {
		oldTimeout := discSoftStopFallbackTimeout
		discSoftStopFallbackTimeout = 150 * time.Millisecond
		defer func() { discSoftStopFallbackTimeout = oldTimeout }()

		d, w, disc, member, _ := setupNativeStopHarness(t, "claude")

		r1 := postTo(t, d, disc, "round 1", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
		s1 := d.liveSession(x1.Worker)
		oldGen := s1.runGen

		if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": x1.ID})); err != nil {
			t.Fatalf("discStop: %v", err)
		}

		// 在不改 member.Worker / member.TaskID 的情况下，模拟同一终端 ID 原地重启产生新代次 runGen+1 且仍处于 working
		fresh, err := d.startTerminal(w, []string{"/bin/cat"}, "revived", 80, 24)
		if err != nil {
			t.Fatalf("startTerminal replacement: %v", err)
		}
		t.Cleanup(func() { d.closeSession(fresh, 100*time.Millisecond) })
		fresh.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		replacement := &session{
			Terminal:    fresh.Terminal,
			ID:          x1.Worker,
			WorkspaceID: w.ID,
			Dir:         w.Path,
			CreatedAt:   time.Now(),
			runGen:      oldGen + 1,
		}
		d.mu.Lock()
		d.terms[x1.Worker] = replacement
		delete(d.terms, fresh.ID)
		d.mu.Unlock()
		s1.Close(100 * time.Millisecond)

		time.Sleep(discSoftStopFallbackTimeout + 120*time.Millisecond)
		cur := d.liveSession(x1.Worker)
		if cur != replacement || !cur.Running() || cur.runGen != oldGen+1 {
			t.Fatalf("fallback wrongly killed restarted worker with new runGen=%d: cur=%v", oldGen+1, cur)
		}
		if m, err := d.store.Member(member.ID); err != nil || m.Worker != x1.Worker {
			t.Fatalf("fallback wrongly released member bound to restarted worker: %+v err=%v", m, err)
		}
	})

	t.Run("member_ownership_changed_before_timeout", func(t *testing.T) {
		oldTimeout := discSoftStopFallbackTimeout
		discSoftStopFallbackTimeout = 150 * time.Millisecond
		defer func() { discSoftStopFallbackTimeout = oldTimeout }()

		d, _, disc, member, _ := setupNativeStopHarness(t, "claude")

		r1 := postTo(t, d, disc, "round 1", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
		oldWorker := x1.Worker
		s1 := d.liveSession(oldWorker)
		t.Cleanup(func() { d.closeSession(s1, 100*time.Millisecond) })

		if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": x1.ID})); err != nil {
			t.Fatalf("discStop: %v", err)
		}
		// 仅解绑数据库归属，保持旧终端进程继续存活，验证超时回调因归属已变绝不误杀旧终端
		if _, err := d.store.ReleaseWorker(member.ID, true); err != nil {
			t.Fatalf("ReleaseWorker: %v", err)
		}

		time.Sleep(discSoftStopFallbackTimeout + 120*time.Millisecond)
		if cur := d.liveSession(oldWorker); cur == nil || !cur.Running() {
			t.Fatal("fallback wrongly killed terminal after member ownership changed")
		}
	})
}

// TestUnifiedStopPolicyHardStopCases 验证软停分级策略中的必须硬停路径：
// 1. discInterruptPrev 抢占放行下一轮：即使是原生 claude 也必须硬停不发 Esc；
// 2. 非 claude/codex 的原生会话（如 antigravity）在无其他在途子任务时走硬停；
// 3. 成员存在待生效配置/权限轮换（ApplyPending）时必须硬停，防止旧权限 worker 残留。
func TestUnifiedStopPolicyHardStopCases(t *testing.T) {
	t.Run("interrupt_prev_hard_stops_native_claude", func(t *testing.T) {
		d, _, disc, member, getTerms := setupNativeStopHarness(t, "claude")

		r1 := postTo(t, d, disc, "slow round 1", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
		r2 := postTo(t, d, disc, "urgent round 2", member.ID, "")

		call(t, d.discInterruptPrev, map[string]any{"execution": r2.Execution.ID, "prevExec": x1.ID})

		if esc := getTerms()[0].escCount(); esc != 0 {
			t.Fatalf("discInterruptPrev must hard-stop without Esc, got %d Esc bytes", esc)
		}
		if cur := d.liveSession(x1.Worker); cur != nil && cur.Running() {
			t.Fatal("discInterruptPrev must destroy previous worker terminal")
		}
		if gotX1, _ := d.store.Execution(x1.ID); gotX1.State != store.ExecStopped {
			t.Fatalf("x1 state = %q, want stopped", gotX1.State)
		}
		x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
		if x2.Worker == "" || x2.Worker == x1.Worker {
			t.Fatalf("round 2 should run on fresh worker after interrupt_prev, got %q vs %q", x2.Worker, x1.Worker)
		}
	})

	t.Run("lark_interrupt_execution_hard_stops_native_claude", func(t *testing.T) {
		d, _, disc, member, getTerms := setupNativeStopHarness(t, "claude")

		r1 := postTo(t, d, disc, "slow lark round 1", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
		r2 := postTo(t, d, disc, "urgent lark round 2", member.ID, "")

		if err := (larkHost{d: d}).InterruptExecution(x1.ID); err != nil {
			t.Fatalf("lark InterruptExecution: %v", err)
		}
		if esc := getTerms()[0].escCount(); esc != 0 {
			t.Fatalf("lark InterruptExecution must hard-stop without Esc, got %d Esc bytes", esc)
		}
		if cur := d.liveSession(x1.Worker); cur != nil && cur.Running() {
			t.Fatal("lark InterruptExecution must destroy previous worker terminal")
		}
		if gotX1, _ := d.store.Execution(x1.ID); gotX1.State != store.ExecStopped {
			t.Fatalf("x1 state = %q, want stopped", gotX1.State)
		}
		x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
		if x2.Worker == "" || x2.Worker == x1.Worker {
			t.Fatalf("round 2 should run on fresh worker after lark InterruptExecution, got %q vs %q", x2.Worker, x1.Worker)
		}
	})

	t.Run("native_antigravity_without_other_origins_hard_stops", func(t *testing.T) {
		d, _, disc, member, getTerms := setupNativeStopHarness(t, "antigravity")

		r1 := postTo(t, d, disc, "agy round 1", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)

		if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": x1.ID})); err != nil {
			t.Fatalf("discStop: %v", err)
		}
		if esc := getTerms()[0].escCount(); esc != 0 {
			t.Fatalf("native antigravity without other origins must hard-stop, got %d Esc bytes", esc)
		}
		if cur := d.liveSession(x1.Worker); cur != nil && cur.Running() {
			t.Fatal("native antigravity worker should be destroyed on hard stop")
		}
	})

	t.Run("apply_pending_forces_hard_stop_on_native_claude", func(t *testing.T) {
		d, _, disc, member, getTerms := setupNativeStopHarness(t, "claude")

		r1 := postTo(t, d, disc, "claude round before perm tighten", member.ID, "")
		x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)

		curM, err := d.store.Member(member.ID)
		if err != nil {
			t.Fatal(err)
		}
		nextM := curM
		nextM.Permission = store.BotPermReadOnly
		nextM.ApplyPending = true
		if _, _, err := d.commitMemberConfig(curM, nextM); err != nil {
			t.Fatalf("commitMemberConfig: %v", err)
		}

		if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": x1.ID})); err != nil {
			t.Fatalf("discStop: %v", err)
		}
		if esc := getTerms()[0].escCount(); esc != 0 {
			t.Fatalf("ApplyPending member must hard-stop instead of soft-stop, got %d Esc bytes", esc)
		}
		if cur := d.liveSession(x1.Worker); cur != nil && cur.Running() {
			t.Fatal("ApplyPending worker should be destroyed so tightened permission takes effect immediately")
		}
	})
}

// TestUnifiedStopCascadeCancelOriginSubtasksFourClients 验证飞书、桌面、手机、CLI 四端统一入口：
// 1. 均保持 8e8558a8 的级联取消本轮托管子任务行为（停本轮即停本轮派出的子任务并关闭子终端）；
// 2. 存在其他轮次的在途托管子任务（hasOtherOrigins）时，四端均统一走单 Esc 软停并保留主会话终端与其他轮次子任务。
func TestUnifiedStopCascadeCancelOriginSubtasksFourClients(t *testing.T) {
	entryPoints := []struct {
		name string
		stop func(t *testing.T, d *Daemon, execID string)
	}{
		{
			name: "lark",
			stop: func(t *testing.T, d *Daemon, execID string) {
				t.Helper()
				if err := (larkHost{d: d}).StopExecution(execID); err != nil {
					t.Fatalf("lark StopExecution: %v", err)
				}
			},
		},
		{
			name: "desktop",
			stop: func(t *testing.T, d *Daemon, execID string) {
				t.Helper()
				if _, err := d.discStop(context.Background(), mustJSON(map[string]any{"execution": execID})); err != nil {
					t.Fatalf("desktop discStop: %v", err)
				}
			},
		},
		{
			name: "mobile",
			stop: func(t *testing.T, d *Daemon, execID string) {
				t.Helper()
				if _, err := (mobileHost{d: d}).Discussions(context.Background(), "phone-1", "discussion.stop", mustJSON(map[string]any{"execution": execID})); err != nil {
					t.Fatalf("mobile discussion.stop: %v", err)
				}
			},
		},
		{
			name: "cli_rpc",
			stop: callCLIDiscStopRPC,
		},
	}

	for _, ep := range entryPoints {
		t.Run(ep.name, func(t *testing.T) {
			d, w := newTestDaemon(t)
			d.disc.settle = 0

			// 主控用 antigravity（不依赖 native claude/codex 规则），专门检验四端对 hasOtherOrigins 的一致软停行为
			coordBot, err := d.store.SaveBot(store.Bot{
				Name: "主控", Agent: "antigravity", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID,
			})
			if err != nil {
				t.Fatal(err)
			}
			roBot, err := d.store.SaveBot(store.Bot{
				Name: "排查员", Agent: "antigravity", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID,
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

			var coordRT *recordingTerminal
			d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
				s, err := d.launchTerminalLocked(ws, []string{"/bin/cat"}, name, 80, 24, store.Terminal{Cwd: ws.Path, BotID: coordBot.ID}, env...)
				if err != nil {
					return nil, err
				}
				coordRT = &recordingTerminal{Terminal: s.Terminal}
				s.Terminal = coordRT
				s.SetAgent(host.AgentState{Status: agent.StatusWorking, At: time.Now()})
				return s, nil
			}
			fakeBin := t.TempDir()
			if err := os.WriteFile(filepath.Join(fakeBin, "agy"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))

			// 第 1 轮派出前序子任务 tOther 并正常汇报结束
			r1 := postTo(t, d, disc, "查单 1", member.ID, "")
			x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
			resOther, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: x1.Worker, Dispatch: true, Role: roBot.Name, Title: "前序子任务", Spec: "继续跑",
			})
			if err != nil {
				t.Fatalf("dispatch tOther: %v", err)
			}
			tOtherID := resOther.(taskInfo).ID
			tOtherWorker := resOther.(taskInfo).Worker
			t.Cleanup(func() { d.destroyTerminal(tOtherWorker, 100*time.Millisecond) })

			readAll(t, d, x1)
			if _, err := d.taskDone(context.Background(), mustJSON(map[string]any{
				"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "已派单 1",
			})); err != nil {
				t.Fatalf("finish round 1: %v", err)
			}
			d.setAgent(d.liveSession(x1.Worker), host.AgentState{Status: agent.StatusIdle, At: time.Now()})

			// 第 2 轮复用主会话终端并派出本轮子任务 tSame
			r2 := postTo(t, d, disc, "查单 2", member.ID, "")
			x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
			d.setAgent(d.liveSession(x2.Worker), host.AgentState{Status: agent.StatusWorking, At: time.Now()})
			coordRT.resetRecorded()

			resSame, err := d.taskStartRun(context.Background(), taskStartParams{
				Caller: x2.Worker, Dispatch: true, Role: roBot.Name, Title: "本轮子任务", Spec: "应随停单取消",
			})
			if err != nil {
				t.Fatalf("dispatch tSame: %v", err)
			}
			tSameID := resSame.(taskInfo).ID
			tSameWorker := resSame.(taskInfo).Worker

			// 通过当前客户端入口停止第 2 轮
			ep.stop(t, d, x2.ID)

			// 1) 本轮子任务必须被级联取消且终端关闭（8e8558a8）
			if tSame, err := d.store.Task(tSameID); err != nil || tSame.Status != store.TaskStopped {
				t.Fatalf("%s: expected same-round subtask stopped, got %+v err=%v", ep.name, tSame, err)
			}
			if s := d.liveSession(tSameWorker); s != nil && s.Running() {
				t.Fatalf("%s: expected same-round subtask worker closed", ep.name)
			}

			// 2) 前序轮次子任务不受影响
			if tOther, err := d.store.Task(tOtherID); err != nil || tOther.Status != store.TaskRunning {
				t.Fatalf("%s: expected other-round subtask kept running, got %+v err=%v", ep.name, tOther, err)
			}

			// 3) 主会话终端走单 Esc 软停保活，且第 2 轮状态为 stopped
			if gotX2, err := d.store.Execution(x2.ID); err != nil || gotX2.State != store.ExecStopped {
				t.Fatalf("%s: expected x2 state=stopped, got %+v err=%v", ep.name, gotX2, err)
			}
			if s := d.liveSession(x2.Worker); s == nil || !s.Running() {
				t.Fatalf("%s: expected coordinator terminal preserved while other-round subtask runs", ep.name)
			}
			if esc := coordRT.escCount(); esc != 1 {
				t.Fatalf("%s: expected exactly 1 Esc byte on coordinator soft stop, got %d (raw=%x)", ep.name, esc, coordRT.allInjected())
			}
		})
	}
}
