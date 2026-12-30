package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/term"
)

// newDiscDaemon 是带讨论的测试常驻进程：成员的 worker 是 /bin/cat，冒充 agent。
func newDiscDaemon(t *testing.T) (*Daemon, store.Workspace, store.Discussion) {
	t.Helper()
	d, w := newTestDaemon(t)
	var mu sync.Mutex
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		mu.Lock()
		defer mu.Unlock()
		// 调用方持有交接读锁：用不加锁的拉起
		s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, name, 100, 20, store.Terminal{}, env...)
		if err == nil {
			// 冒充 agent 启动完停在输入框
			d.setAgent(s, term.AgentState{Status: agent.StatusWorking})
		}
		return s, err
	}
	disc := call(t, d.discCreate, map[string]any{"title": "design", "workspace": w.ID}).(store.Discussion)
	return d, w, disc
}

func callErr(h func(context.Context, json.RawMessage) (any, error), params map[string]any) (any, error) {
	raw, _ := json.Marshal(params)
	return h(context.Background(), raw)
}

func addMember(t *testing.T, d *Daemon, disc store.Discussion, name, ag string) store.Member {
	t.Helper()
	return call(t, d.discMemberAdd, map[string]any{"discussion": disc.Key, "name": name, "agent": ag}).(store.Member)
}

func postTo(t *testing.T, d *Daemon, disc store.Discussion, body, target, client string) discPostResult {
	t.Helper()
	return call(t, d.discPost, map[string]any{"discussion": disc.Key, "body": body, "target": target, "clientId": client}).(discPostResult)
}

func waitExec(t *testing.T, d *Daemon, id string, states ...string) store.Execution {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var x store.Execution
	for time.Now().Before(deadline) {
		d.dispatchAll()
		x, _ = d.store.Execution(id)
		for _, s := range states {
			if x.State == s {
				return x
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("execution %s is %s (%s), want %v", id, x.State, x.Reason, states)
	return x
}

// readAll 模拟 worker 读完上下文：一页一页读，读到就确认。
func readAll(t *testing.T, d *Daemon, x store.Execution) string {
	t.Helper()
	var b strings.Builder
	cursor := 0
	for {
		page := call(t, d.discRead, map[string]any{"execution": x.ID, "cursor": cursor, "caller": x.Worker}).(store.ContextPage)
		b.WriteString(page.Text)
		call(t, d.discAck, map[string]any{"execution": x.ID, "from": page.From, "to": page.To, "caller": x.Worker})
		if page.Complete {
			return b.String()
		}
		cursor = page.To
	}
}

func TestDiscussionRoundTrip(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	if !strings.Contains(disc.Key, "/d_") || len(strings.SplitN(disc.Key, "/", 2)[0]) != 64 {
		t.Fatalf("room key %q", disc.Key)
	}
	a := addMember(t, d, disc, "Alice", "claude")
	b := addMember(t, d, disc, "Bob", "codex")

	// 普通发言不唤醒任何人
	plain := postTo(t, d, disc, "just thinking out loud", "", "c0")
	if plain.Execution != nil {
		t.Fatal("plain message created an execution")
	}
	d.dispatchAll()
	if ts, _ := d.store.Tasks(store.TaskFilter{}); len(ts) != 0 {
		t.Fatalf("plain message started %d workers", len(ts))
	}

	// @A 只执行 A；重复点发送不重复执行
	r1 := postTo(t, d, disc, "please review the plan", a.ID, "c1")
	again := postTo(t, d, disc, "please review the plan", a.ID, "c1")
	if !again.Duplicate || again.Execution.ID != r1.Execution.ID {
		t.Fatalf("duplicate send: %+v", again)
	}
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	task, _ := d.store.Task(x1.TaskID)
	if task.DiscussionID != disc.Key || task.Coordinator != "" || task.Worker != x1.Worker {
		t.Fatalf("task %+v", task)
	}
	if !strings.Contains(task.Spec, "--execution "+x1.ID) || strings.Contains(task.Spec, "please review the plan") {
		t.Fatalf("prompt should name the execution and not carry the request:\n%s", task.Spec)
	}
	if ts, _ := d.store.Tasks(store.TaskFilter{}); len(ts) != 1 {
		t.Fatalf("%d workers for one request", len(ts))
	}

	// 别人的终端读不了；缺 execution、错误的 execution、没读完都不能汇报
	if _, err := callErr(d.discRead, map[string]any{"execution": x1.ID, "caller": "t_other"}); err == nil {
		t.Fatal("other terminal read the context")
	}
	if _, err := callErr(d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "body": "x"}); err == nil || !strings.Contains(err.Error(), "--execution") {
		t.Fatalf("done without execution: %v", err)
	}
	if _, err := callErr(d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "execution": x1.ID, "body": "x"}); err == nil || !strings.Contains(err.Error(), "not read") {
		t.Fatalf("done before reading: %v", err)
	}
	ctxText := readAll(t, d, x1)
	if !strings.Contains(ctxText, "please review the plan") || !strings.Contains(ctxText, "just thinking out loud") {
		t.Fatalf("context:\n%s", ctxText)
	}
	if _, err := callErr(d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "execution": "x_wrong", "body": "x"}); err == nil {
		t.Fatal("done with a wrong execution")
	}
	if _, err := callErr(d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "execution": x1.ID, "summary": "only summary"}); err == nil {
		t.Fatal("done without a body")
	}
	call(t, d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "execution": x1.ID, "body": "## Review\nLooks good, two nits.", "summary": "looks good"})
	x1 = waitExec(t, d, x1.ID, store.ExecDone)
	reply, _ := d.store.DiscMessage(x1.Reply)
	if reply.Body != "## Review\nLooks good, two nits." || reply.AuthorName != "Alice" {
		t.Fatalf("reply %+v", reply)
	}

	// 引用 A 的回复交给 B：B 的上下文里有引用和共同历史
	r2 := call(t, d.discPost, map[string]any{"discussion": disc.Key, "body": "check Alice's nits", "target": b.ID, "quote": reply.ID}).(discPostResult)
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	if x2.TaskID == x1.TaskID {
		t.Fatal("B reused A's worker")
	}
	bText := readAll(t, d, x2)
	if !strings.Contains(bText, "## Quoted message") || !strings.Contains(bText, "Looks good, two nits.") {
		t.Fatalf("B context:\n%s", bText)
	}
	// 迟到的 A 第一轮汇报不能结束 B，也不能再结束 A
	if _, err := callErr(d.taskDone, map[string]any{"task": task.ID, "caller": task.Worker, "execution": x1.ID, "body": "late"}); err == nil {
		t.Fatal("late report accepted")
	}
	// 未读不受 worker 读取影响：讨论里没有任何读标记，ui.json 里记（这里只确认消息照常在）
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 100)
	if len(msgs) != 4 {
		t.Fatalf("%d messages", len(msgs))
	}
}

// 同一成员连发两条：严格顺序，上一轮 done 之后还要等 worker 空闲才派下一轮；各自一条回复。
func TestDiscussionSerialPerMember(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r1 := postTo(t, d, disc, "first", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	// 第一轮已经开始之后再发第二条：连着发的会并成一轮（TestDiscussionMergesBurst），这里要的是排队
	r2 := postTo(t, d, disc, "second", a.ID, "")
	d.dispatchAll()
	if x, _ := d.store.Execution(r2.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("second started while first runs: %s", x.State)
	}
	readAll(t, d, x1)
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "one"})
	s := d.liveSession(x1.Worker)
	d.dispatchAll()
	if x, _ := d.store.Execution(r2.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("dispatched before the worker went idle: %s", x.State)
	}
	// task.send 不能绕过讨论队列
	if _, err := callErr(d.taskSend, map[string]any{"task": x1.TaskID, "body": "sneak"}); err == nil {
		t.Fatal("task.send on a discussion task")
	}
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle})
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	if x2.TaskID != x1.TaskID || x2.Worker != x1.Worker {
		t.Fatal("second round did not reuse the worker")
	}
	// 提醒带上新的 execution
	waitScreen(t, s, "--execution "+x2.ID)
	if _, err := callErr(d.taskCheck, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID}); err == nil {
		t.Fatal("check with the previous execution")
	}
	notes := call(t, d.taskCheck, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x2.ID}).([]store.Message)
	if len(notes) != 1 || !strings.Contains(notes[0].Body, x2.ID) {
		t.Fatalf("notes %+v", notes)
	}
	text := readAll(t, d, x2)
	if strings.Contains(text, "first") {
		t.Fatalf("second round got already received messages:\n%s", text)
	}
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x2.ID, "body": "two"})
	waitExec(t, d, x2.ID, store.ExecDone)
	var replies int
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 100)
	for _, m := range msgs {
		if m.Kind == store.DiscReply {
			replies++
		}
	}
	if replies != 2 {
		t.Fatalf("%d replies", replies)
	}
}

// 问题在群里回答（任务页也走同一事务，只接受一次）；ask --resume 带着轮次接着等。
func TestDiscussionQuestion(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r := postTo(t, d, disc, "do it", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	if _, err := callErr(d.taskAsk, map[string]any{"task": x.TaskID, "caller": x.Worker, "question": "which?"}); err == nil {
		t.Fatal("ask without execution")
	}
	type res struct {
		v   any
		err error
	}
	got := make(chan res, 1)
	go func() {
		v, err := callErr(d.taskAsk, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "question": "which branch?", "timeoutMs": 5000,
			"choices": []string{"main", " main ", "", "a  new\tbranch"}})
		got <- res{v, err}
	}()
	var q store.DiscMessage
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 100)
		if last := msgs[len(msgs)-1]; last.Kind == store.DiscQuestion {
			q = last
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if q.ID == "" {
		t.Fatal("question not posted")
	}
	// 选项去掉空的、重复的，空白收成一个空格；太多、太长的被拒
	if !slices.Equal(q.Choices, []string{"main", "a new branch"}) || q.Body != "which branch?" {
		t.Fatalf("choices %q body %q", q.Choices, q.Body)
	}
	if _, err := callErr(d.taskAsk, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "question": "q",
		"choices": []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"}}); err == nil {
		t.Fatal("eleven choices accepted")
	}
	if _, err := callErr(d.taskAsk, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "question": "q",
		"choices": []string{"   "}, "multi": true}); err == nil {
		t.Fatal("multi-choice without non-empty choices accepted")
	}
	if _, err := callErr(d.taskAsk, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "question": "q",
		"choices": []string{strings.Repeat("x", store.MaxChoiceLen+1)}}); err == nil {
		t.Fatal("overlong choice accepted")
	}
	if xs, _ := d.store.Execution(x.ID); xs.State != store.ExecWaiting {
		t.Fatalf("state %s", xs.State)
	}
	// 普通群消息不是答案
	postTo(t, d, disc, "unrelated", "", "")
	var wg sync.WaitGroup
	var oks int
	var mu sync.Mutex
	for i := range 4 {
		wg.Go(func() {
			var err error
			if i%2 == 0 {
				_, err = callErr(d.discAnswer, map[string]any{"question": q.Question, "body": "main"})
			} else {
				_, err = callErr(d.taskReply, map[string]any{"message": q.Question, "body": "main"})
			}
			if err == nil {
				mu.Lock()
				oks++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if oks != 1 {
		t.Fatalf("%d answers accepted", oks)
	}
	r2 := <-got
	if r2.err != nil || r2.v.(taskAskResult).Answer != "main" {
		t.Fatalf("ask result %+v %v", r2.v, r2.err)
	}
	if xs, _ := d.store.Execution(x.ID); xs.State != store.ExecRunning {
		t.Fatalf("state after answer %s", xs.State)
	}
}

// 执行中 worker 退出：本轮中断，后续请求暂停，「重新启动并继续」后由新 worker 接着做。
func TestDiscussionWorkerExit(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r1 := postTo(t, d, disc, "one", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	r2 := postTo(t, d, disc, "two", a.ID, "")
	d.workerGone(x1.Worker, "worker agent exited before reporting")
	waitExec(t, d, x1.ID, store.ExecInterrupted)
	d.dispatchAll()
	// 排队的停在队列里（或在这期间被认成 worker 不在而受阻），都要用户重新启动
	if x, _ := d.store.Execution(r2.Execution.ID); x.State != store.ExecQueued && x.State != store.ExecBlocked {
		t.Fatalf("queued request ran after an interruption: %s", x.State)
	}
	if m, _ := d.store.Member(a.ID); m.Paused == "" {
		t.Fatal("member not paused")
	}
	// 中断后归档被挡（还有排队的）
	if _, err := callErr(d.discArchive, map[string]any{"discussion": disc.Key, "archived": true}); err == nil {
		t.Fatal("archived with a paused queue")
	}
	call(t, d.discMemberRestart, map[string]any{"member": a.ID})
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	if x2.TaskID == x1.TaskID {
		t.Fatal("restart reused the dead worker")
	}
	if old := d.liveSession(x1.Worker); old != nil {
		t.Fatal("old worker terminal still open")
	}
	// 重试中断的那一轮：另排一轮，不自动重跑
	nx := call(t, d.discRetry, map[string]any{"execution": x1.ID}).(store.Execution)
	if nx.RetryOf != x1.ID || nx.State != store.ExecQueued {
		t.Fatalf("retry %+v", nx)
	}
}

// 两轮之间 worker 被关掉（终端没了）：下一次派发受阻，等用户重新启动。
func TestDiscussionBlockedBetweenRounds(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r1 := postTo(t, d, disc, "one", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	readAll(t, d, x1)
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "ok"})
	// 终端直接关掉（不经 task close）
	d.closeSession(d.liveSession(x1.Worker), time.Second)
	r2 := postTo(t, d, disc, "two", a.ID, "")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecBlocked)
	if x2.Reason == "" {
		t.Fatal("no reason")
	}
	// 已完成的一轮不受影响
	if x, _ := d.store.Execution(x1.ID); x.State != store.ExecDone {
		t.Fatalf("done round changed to %s", x.State)
	}
	call(t, d.discMemberRestart, map[string]any{"member": a.ID})
	waitExec(t, d, r2.Execution.ID, store.ExecRunning)
}

// 停止进行中的一轮：关掉专用 worker、解开绑定，下一轮新开 worker 而不是受阻；任务页的关闭也一样。
func TestDiscussionStop(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r1 := postTo(t, d, disc, "one", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	call(t, d.discStop, map[string]any{"execution": x1.ID})
	if x, _ := d.store.Execution(x1.ID); x.State != store.ExecStopped {
		t.Fatalf("state %s", x.State)
	}
	r2 := postTo(t, d, disc, "two", a.ID, "")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	call(t, d.taskClose, map[string]any{"task": x2.TaskID})
	if x, _ := d.store.Execution(x2.ID); x.State != store.ExecStopped {
		t.Fatalf("task close: %s", x.State)
	}
	r3 := postTo(t, d, disc, "three", a.ID, "")
	waitExec(t, d, r3.Execution.ID, store.ExecRunning)
}

// 同一真实目录里有别的讨论 worker 在执行：派发前停下等确认；确认后照常，独立 worktree 不提示。
func TestDiscussionConcurrentDirectory(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	b := addMember(t, d, disc, "Bob", "codex")
	ra := postTo(t, d, disc, "edit", a.ID, "")
	waitExec(t, d, ra.Execution.ID, store.ExecRunning)
	rb := postTo(t, d, disc, "edit too", b.ID, "")
	xb := waitExec(t, d, rb.Execution.ID, store.ExecHeld)
	if !strings.HasPrefix(xb.Reason, "concurrent:Alice") {
		t.Fatalf("reason %q", xb.Reason)
	}
	call(t, d.discConfirm, map[string]any{"execution": xb.ID})
	xb = waitExec(t, d, xb.ID, store.ExecRunning)
	// B 后面的一条在 A、B 都在执行时又停下；两边都结束后不再需要确认，自动回到队列
	rb2 := postTo(t, d, disc, "later", b.ID, "")
	ra2 := postTo(t, d, disc, "later", a.ID, "")
	xa := waitExec(t, d, ra.Execution.ID, store.ExecRunning)
	readAll(t, d, xa)
	call(t, d.taskDone, map[string]any{"task": xa.TaskID, "caller": xa.Worker, "execution": xa.ID, "body": "a"})
	readAll(t, d, xb)
	call(t, d.taskDone, map[string]any{"task": xb.TaskID, "caller": xb.Worker, "execution": xb.ID, "body": "b"})
	d.setAgent(d.liveSession(xa.Worker), term.AgentState{Status: agent.StatusIdle})
	waitExec(t, d, ra2.Execution.ID, store.ExecRunning)
	if x, _ := d.store.Execution(rb2.Execution.ID); x.State != store.ExecHeld && x.State != store.ExecQueued {
		t.Fatalf("b2 %s", x.State)
	}
}

// 交接过来、还没拿到锁的新进程不派发、不对账；拿到锁后对账保留交接过来的 worker。
func TestDiscussionWaitLock(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	b := addMember(t, d, disc, "Bob", "codex")
	ra := postTo(t, d, disc, "a", a.ID, "")
	xa := waitExec(t, d, ra.Execution.ID, store.ExecRunning)
	d.disc.waitLock.Store(true)
	rb := postTo(t, d, disc, "b", b.ID, "")
	d.dispatchAll()
	if x, _ := d.store.Execution(rb.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("dispatched before the lock: %s", x.State)
	}
	// 交接期间旧进程也不派发
	d.disc.waitLock.Store(false)
	d.handoff.mu.Lock()
	d.handoff.on = true
	d.handoff.mu.Unlock()
	d.dispatchAll()
	if x, _ := d.store.Execution(rb.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("dispatched during handoff: %s", x.State)
	}
	d.handoff.mu.Lock()
	d.handoff.on = false
	d.handoff.mu.Unlock()
	d.reconcileDiscussions(false)
	if x, _ := d.store.Execution(xa.ID); x.State != store.ExecRunning {
		t.Fatalf("handed-off round was %s after reconcile", x.State)
	}
	if x, _ := d.store.Execution(rb.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("queue changed by handoff reconcile: %s", x.State)
	}
	if m, _ := d.store.Member(b.ID); m.Paused != "" {
		t.Fatal("handoff paused the queue")
	}
}

// 上下文超过一页时分页读，读不全不能汇报；读到的页才推进。
func TestDiscussionContextPaging(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	long := strings.Repeat("长消息。", 4000) // 约 48 KiB
	postTo(t, d, disc, long, "", "")
	r := postTo(t, d, disc, "summarize", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	page := call(t, d.discRead, map[string]any{"execution": x.ID, "caller": x.Worker}).(store.ContextPage)
	if page.Complete || len(page.Text) > discReadBudget {
		t.Fatalf("first page %d bytes, complete %v", len(page.Text), page.Complete)
	}
	call(t, d.discAck, map[string]any{"execution": x.ID, "from": page.From, "to": page.To, "caller": x.Worker})
	if _, err := callErr(d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "x"}); err == nil {
		t.Fatal("done after one page")
	}
	text := readAll(t, d, x)
	if !strings.Contains(text, long) {
		t.Fatal("pages lost text")
	}
	call(t, d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "x"})
}

// 附件复制成快照；超数量、超大小、读不到时报错，不假装附上。
func TestDiscussionAttachments(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	src := filepath.Join(t.TempDir(), "notes.md")
	os.WriteFile(src, []byte("# hi"), 0o644)
	r := call(t, d.discPost, map[string]any{"discussion": disc.Key, "body": "see file", "attachments": []map[string]any{{"path": src}}}).(discPostResult)
	if len(r.Message.Attachments) != 1 {
		t.Fatalf("attachments %+v", r.Message.Attachments)
	}
	att := r.Message.Attachments[0]
	abs := filepath.Join(w.Path, att.Path)
	if b, err := os.ReadFile(abs); err != nil || string(b) != "# hi" || !strings.HasPrefix(att.Path, ".posse/discussions/"+disc.LocalID+"/attachments/") {
		t.Fatalf("snapshot %s: %v", att.Path, err)
	}
	os.WriteFile(src, []byte("changed"), 0o644)
	if b, _ := os.ReadFile(abs); string(b) != "# hi" {
		t.Fatal("snapshot follows the source")
	}
	if _, err := callErr(d.discPost, map[string]any{"discussion": disc.Key, "body": "x", "attachments": []map[string]any{{"path": "/nope/missing"}}}); err == nil {
		t.Fatal("missing attachment accepted")
	}
	var many []map[string]any
	for range discMaxAttachments + 1 {
		many = append(many, map[string]any{"path": src})
	}
	if _, err := callErr(d.discPost, map[string]any{"discussion": disc.Key, "body": "x", "attachments": many}); err == nil {
		t.Fatal("too many attachments accepted")
	}
	big := filepath.Join(t.TempDir(), "big.bin")
	f, _ := os.Create(big)
	f.Truncate(discMaxAttachSize + 1)
	f.Close()
	if _, err := callErr(d.discPost, map[string]any{"discussion": disc.Key, "body": "x", "attachments": []map[string]any{{"path": big}}}); err == nil {
		t.Fatal("oversized attachment accepted")
	}
	if got := safeFileName("../../etc/passwd"); got != "passwd" {
		t.Fatalf("safe name %q", got)
	}
	// 附件丢了：上下文里标出来，历史照样在
	a := addMember(t, d, disc, "Alice", "claude")
	os.Remove(abs)
	q := call(t, d.discPost, map[string]any{"discussion": disc.Key, "body": "read it", "target": a.ID, "quote": r.Message.ID}).(discPostResult)
	x := waitExec(t, d, q.Execution.ID, store.ExecRunning)
	if text := readAll(t, d, x); !strings.Contains(text, abs+" (notes.md, 4 bytes) (missing)") {
		t.Fatalf("context:\n%s", text)
	}
}

// 归档后只读，恢复后能继续；列出已归档讨论的附件供清理。
func TestDiscussionArchive(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r := postTo(t, d, disc, "x", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	if _, err := callErr(d.discArchive, map[string]any{"discussion": disc.Key, "archived": true}); err == nil {
		t.Fatal("archived with a running request")
	}
	readAll(t, d, x)
	call(t, d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "ok"})
	call(t, d.discArchive, map[string]any{"discussion": disc.Key, "archived": true})
	for name, h := range map[string]func(context.Context, json.RawMessage) (any, error){"post": d.discPost, "member": d.discMemberAdd} {
		if _, err := callErr(h, map[string]any{"discussion": disc.Key, "body": "x", "name": "C", "agent": "claude"}); err == nil {
			t.Fatalf("%s in an archived discussion", name)
		}
	}
	// 归档不关其他终端：worker 还在
	if s := d.liveSession(x.Worker); s == nil {
		t.Fatal("archive closed the worker")
	}
	call(t, d.discAttachments, map[string]any{"discussion": disc.Key})
	call(t, d.discArchive, map[string]any{"discussion": disc.Key, "archived": false})
	postTo(t, d, disc, "back", "", "")
}

// 项目的工作区删掉：运行中的轮次经 workerGone 中断，队列因工作区不在暂停；讨论记录还在。
func TestDiscussionWorkspaceRemoved(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r := postTo(t, d, disc, "x", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	d.closeWorkspaceTerminals(w.ID)
	d.workerGone(x.Worker, "worker terminal exited (code 0) before reporting")
	waitExec(t, d, x.ID, store.ExecInterrupted)
	d.store.DeleteWorkspace(w.ID)
	r2 := postTo(t, d, disc, "y", a.ID, "")
	call(t, d.discMemberRestart, map[string]any{"member": a.ID})
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecFailed)
	if x2.Reason != "workspace was removed" {
		t.Fatalf("reason %q", x2.Reason)
	}
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 10)
	if len(msgs) != 2 {
		t.Fatalf("history lost: %d", len(msgs))
	}
}

// 普通任务不带 execution 照旧可以 ask/check/done/send（回归）。
func TestPlainTaskUnchanged(t *testing.T) {
	d, w := newTestDaemon(t)
	info := call(t, d.taskStart, map[string]any{"workspace": w.ID, "command": []string{"/bin/sh", "-c", "sleep 30"}, "spec": "x"}).(taskInfo)
	call(t, d.taskCheck, map[string]any{"task": info.ID, "caller": info.Worker})
	call(t, d.taskDone, map[string]any{"task": info.ID, "caller": info.Worker, "summary": "ok"})
	if _, err := callErr(d.taskSend, map[string]any{"task": info.ID, "body": "more"}); err != nil {
		var re *rpc.Error
		// sh 不是 agent，重开会被拒，但不是讨论的拒绝
		if !errors.As(err, &re) || strings.Contains(err.Error(), "discussion") {
			t.Fatal(err)
		}
	}
}

// 改配置：已有 worker 继续用旧配置；有排队请求时立即应用被拒；没有请求时立即应用关掉旧 worker，下一轮按新配置新开。
func TestDiscussionApplyNow(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	var models []string
	launch := d.disc.launch
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		models = append(models, m.Name)
		return launch(w, name, m, prompt, env...)
	}
	a := call(t, d.discMemberAdd, map[string]any{"discussion": disc.Key, "name": "Alice", "agent": "claude", "model": "haiku"}).(store.Member)
	r1 := postTo(t, d, disc, "one", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	readAll(t, d, x1)
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "ok"})
	// 只改配置：旧 worker 照旧
	m := call(t, d.discMemberUpdate, map[string]any{"member": a.ID, "model": "sonnet"}).(store.Member)
	if m.ConfigVersion != 2 || m.Model != "sonnet" || m.TaskID != x1.TaskID {
		t.Fatalf("member after update %+v", m)
	}
	d.setAgent(d.liveSession(x1.Worker), term.AgentState{Status: agent.StatusIdle})
	r2 := postTo(t, d, disc, "two", a.ID, "")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	if x2.Worker != x1.Worker || x2.Model != "haiku" || x2.ConfigVersion != 1 {
		t.Fatalf("reused worker should keep the old config: %+v", x2)
	}
	// 有进行中的请求：立即应用被拒
	if _, err := callErr(d.discMemberUpdate, map[string]any{"member": a.ID, "model": "opus", "applyNow": true}); err == nil {
		t.Fatal("apply now with an active request")
	}
	readAll(t, d, x2)
	call(t, d.taskDone, map[string]any{"task": x2.TaskID, "caller": x2.Worker, "execution": x2.ID, "body": "ok"})
	call(t, d.discMemberUpdate, map[string]any{"member": a.ID, "model": "opus", "applyNow": true})
	if s := d.liveSession(x1.Worker); s != nil {
		t.Fatal("old worker still open after apply now")
	}
	if mm, _ := d.store.Member(a.ID); mm.TaskID != "" || mm.Worker != "" {
		t.Fatalf("member still bound: %+v", mm)
	}
	r3 := postTo(t, d, disc, "three", a.ID, "")
	x3 := waitExec(t, d, r3.Execution.ID, store.ExecRunning)
	if x3.Worker == x1.Worker || x3.Model != "opus" || x3.ConfigVersion != 3 {
		t.Fatalf("new worker config %+v", x3)
	}
	if len(models) != 2 || models[0] != "haiku" || models[1] != "opus" {
		t.Fatalf("launched with %v", models)
	}
	// 历史里两轮记着各自的配置
	if old, _ := d.store.Execution(x1.ID); old.Model != "haiku" {
		t.Fatalf("round 1 config rewritten: %+v", old)
	}
}

// 故障注入：终端拉起之后登记失败。刚拉起的终端被关掉，这一轮记失败、队列暂停，不自动再拉起。
func TestDiscussionBindFailure(t *testing.T) {
	for _, mode := range []string{"stale", "error"} {
		t.Run(mode, func(t *testing.T) {
			d, _, disc := newDiscDaemon(t)
			launches := 0
			var started *session
			launch := d.disc.launch
			d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
				launches++
				s, err := launch(w, name, m, prompt, env...)
				started = s
				var taskID string
				for _, e := range env {
					if v, ok := strings.CutPrefix(e, "POSSE_TASK_ID="); ok {
						taskID = v
					}
				}
				switch mode {
				case "stale":
					// 拉起期间轮次被别人改掉（例如对账判成启动失败）
					xs, _ := d.store.ActiveExecutions()
					for _, x := range xs {
						d.store.StartFailed(x.ID, "worker start was interrupted", false)
					}
				case "error":
					// 任务 ID 被占：登记任务的插入失败
					d.store.AddTask(store.Task{ID: taskID, Title: "x", Spec: "x", WorkspaceID: w.ID, Worker: "t_other", Status: store.TaskDone, CreatedAt: time.Now()})
				}
				return s, err
			}
			a := addMember(t, d, disc, "Alice", "claude")
			r := postTo(t, d, disc, "go", a.ID, "")
			x := waitExec(t, d, r.Execution.ID, store.ExecFailed)
			if started == nil || d.liveSession(started.ID) != nil {
				t.Fatal("orphan worker terminal left open")
			}
			for range 5 {
				d.dispatchAll()
			}
			if launches != 1 {
				t.Fatalf("launched %d times", launches)
			}
			if mm, _ := d.store.Member(a.ID); mm.Paused == "" || mm.TaskID != "" {
				t.Fatalf("member after failed bind %+v", mm)
			}
			if x.Reason == "" {
				t.Fatal("no failure reason")
			}
		})
	}
}

// P1-1：讨论 worker 不能以用户身份发言、给别的成员排请求、回答、改成员或归档；不是 worker 的终端和终端之外照常。
func TestDiscussionWorkerCannotActAsUser(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	b := addMember(t, d, disc, "Bob", "codex")
	r := postTo(t, d, disc, "go", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	for name, c := range map[string]struct {
		h      func(context.Context, json.RawMessage) (any, error)
		params map[string]any
	}{
		"post":    {d.discPost, map[string]any{"discussion": disc.Key, "body": "Bob, do X", "target": b.ID}},
		"answer":  {d.discAnswer, map[string]any{"question": "m_x", "body": "yes"}},
		"key":     {d.discKey, map[string]any{"message": r.Message.ID, "on": true}},
		"cancel":  {d.discCancel, map[string]any{"execution": x.ID}},
		"stop":    {d.discStop, map[string]any{"execution": x.ID}},
		"member":  {d.discMemberAdd, map[string]any{"discussion": disc.Key, "name": "C", "agent": "claude"}},
		"remove":  {d.discMemberRemove, map[string]any{"member": b.ID}},
		"archive": {d.discArchive, map[string]any{"discussion": disc.Key, "archived": true}},
		"create":  {d.discCreate, map[string]any{"title": "x", "workspace": w.ID}},
	} {
		c.params["caller"] = x.Worker
		if _, err := callErr(c.h, c.params); err == nil || !strings.Contains(err.Error(), "task worker") {
			t.Errorf("%s from the worker: %v", name, err)
		}
	}
	if q, _ := d.store.MemberQueue(b.ID); len(q) != 0 {
		t.Fatalf("worker queued a request for Bob: %+v", q)
	}
	// 用户自己的终端（不是 worker）可以
	user, err := d.startTerminal(w, []string{"/bin/cat"}, "", 80, 20)
	if err != nil {
		t.Fatal(err)
	}
	call(t, d.discPost, map[string]any{"discussion": disc.Key, "body": "from my shell", "caller": user.ID})
}

// P2-1：打开讨论只带读进来那一页消息涉及的执行和没结束的执行，不全量。
func TestDiscussionShowPagesExecutions(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = discSettle
	a := addMember(t, d, disc, "Alice", "claude")
	var first store.Execution
	for i := range 4 {
		r := postTo(t, d, disc, fmt.Sprint("req ", i), a.ID, "")
		if i == 0 {
			first = *r.Execution
		}
		call(t, d.discCancel, map[string]any{"execution": r.Execution.ID})
	}
	for range 10 {
		postTo(t, d, disc, "chat", "", "")
	}
	live := postTo(t, d, disc, "now", a.ID, "")
	v := call(t, d.discShow, map[string]any{"discussion": disc.Key, "limit": 5}).(discView)
	ids := map[string]bool{}
	for _, x := range v.Executions {
		ids[x.ID] = true
	}
	if ids[first.ID] || !ids[live.Execution.ID] || len(v.Executions) != 1 {
		t.Fatalf("executions on the first page: %v", ids)
	}
	if !v.More || v.MoreAfter {
		t.Fatalf("more %v moreAfter %v", v.More, v.MoreAfter)
	}
	old := call(t, d.discShow, map[string]any{"discussion": disc.Key, "around": 2, "limit": 4}).(discView)
	if old.Messages[0].Seq != 1 || !old.MoreAfter || len(old.Executions) < 2 {
		t.Fatalf("around page: %d msgs from %d, moreAfter %v, %d execs", len(old.Messages), old.Messages[0].Seq, old.MoreAfter, len(old.Executions))
	}
	next := call(t, d.discShow, map[string]any{"discussion": disc.Key, "after": old.Messages[len(old.Messages)-1].Seq, "limit": 4}).(discView)
	if next.Messages[0].Seq != old.Messages[len(old.Messages)-1].Seq+1 {
		t.Fatalf("after page starts at %d", next.Messages[0].Seq)
	}
}

// P2-3：worker 终端的状态每次都带（不靠讨论版本），终端关了马上看得到。
func TestDiscussionLiveWorkers(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r := postTo(t, d, disc, "go", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	v := call(t, d.discShow, map[string]any{"discussion": disc.Key, "since": 1 << 40}).(discView)
	if v.Live[x.Worker] == "" || v.Live[x.Worker] == "gone" {
		t.Fatalf("live %v", v.Live)
	}
	rev := v.Discussion.Rev
	d.closeSession(d.liveSession(x.Worker), time.Second)
	v = call(t, d.discShow, map[string]any{"discussion": disc.Key, "since": rev}).(discView)
	if v.Live[x.Worker] != "gone" {
		t.Fatalf("closed worker shows %q", v.Live[x.Worker])
	}
}

// P2-4：同一轮同样内容的 task done 重跑成功（不报不是当前轮）；不同内容被拒；都不结束下一轮。
func TestDiscussionDoneRerun(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r := postTo(t, d, disc, "one", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	readAll(t, d, x)
	done := map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "answer"}
	call(t, d.taskDone, done)
	call(t, d.taskDone, done)
	d.setAgent(d.liveSession(x.Worker), term.AgentState{Status: agent.StatusIdle})
	r2 := postTo(t, d, disc, "two", a.ID, "")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	call(t, d.taskDone, done)
	if _, err := callErr(d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "changed"}); err == nil {
		t.Fatal("different body for a reported round accepted")
	}
	if cur, _ := d.store.Execution(x2.ID); cur.State != store.ExecRunning {
		t.Fatalf("round 2 is %s after round 1 reruns", cur.State)
	}
	if task, _ := d.store.Task(x.TaskID); task.Status != store.TaskRunning {
		t.Fatalf("task is %s", task.Status)
	}
	var replies int
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
	for _, m := range msgs {
		if m.Kind == store.DiscReply {
			replies++
		}
	}
	if replies != 1 {
		t.Fatalf("%d replies", replies)
	}
}

// P2-5：拉起 worker 和登记任务在同一段交接读锁里：交接（写锁）只能在登记提交之后进来，
// 拿到写锁时终端已经有任务，不会把没登记的终端交出去。
func TestDiscussionLaunchAndBindUnderStartLock(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	launch := d.disc.launch
	started, release := make(chan string, 1), make(chan struct{})
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := launch(w, name, m, prompt, env...)
		started <- s.ID
		<-release
		return s, err
	}
	a := addMember(t, d, disc, "Alice", "claude")
	postTo(t, d, disc, "go", a.ID, "")
	go d.dispatchAll()
	worker := <-started
	locked := make(chan []store.Task, 1)
	go func() {
		d.handoff.startMu.Lock()
		ts, _ := d.store.Tasks(store.TaskFilter{Worker: worker})
		d.handoff.startMu.Unlock()
		locked <- ts
	}()
	select {
	case <-locked:
		t.Fatal("handoff lock taken while the worker was launched but not bound")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if ts := <-locked; len(ts) != 1 {
		t.Fatalf("worker had %d tasks when handoff took the lock", len(ts))
	}
}

// 提醒降级：讨论任务没有进行中的轮次时，提醒指向 discussion pending，不给会被拒的 task check。
func TestDiscussionNudgeWithoutRound(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r := postTo(t, d, disc, "go", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	d.store.AddMessage(store.Message{ID: store.NewID("m_"), TaskID: x.TaskID, Kind: "note", Body: "during", CreatedAt: time.Now()})
	text, ids := d.nudgeText(x.Worker)
	d.store.MarkRead(ids, time.Now())
	if !strings.Contains(text, "--execution "+x.ID) {
		t.Fatalf("nudge during a round: %q", text)
	}
	// 轮次结束后还有一条没读的消息（比如回答晚到）
	readAll(t, d, x)
	call(t, d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "ok"})
	d.store.AddMessage(store.Message{ID: store.NewID("m_"), TaskID: x.TaskID, Kind: "note", Body: "late", CreatedAt: time.Now()})
	d.store.ReopenTask(x.TaskID)
	text, _ = d.nudgeText(x.Worker)
	if !strings.Contains(text, "posse discussion pending "+x.TaskID) {
		t.Fatalf("nudge without a round: %q", text)
	}
}

// 后台命令让 OSC 保持 working；已汇报回答的 Stop 应放行下一轮，且提醒实际送到终端。
func TestDiscussionCodexBackgroundDoesNotBlockQueue(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Codex", "codex")
	r1 := postTo(t, d, disc, "first", m.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	// 第一轮已经开始之后再发第二条：连着发的会并成一轮（TestDiscussionMergesBurst），这里要的是排队
	r2 := postTo(t, d, disc, "second", m.ID, "")
	s := d.liveSession(x1.Worker)
	s.setOSC("codex", agent.StatusWorking)
	hook := func(event, turn string) {
		call(t, d.hookEvent, map[string]any{"terminalId": s.ID, "agent": "codex", "event": event, "payload": map[string]any{"turn_id": turn}})
	}
	queued := func(id string) {
		t.Helper()
		d.dispatchAll()
		if x, _ := d.store.Execution(id); x.State != store.ExecQueued {
			t.Fatalf("premature dispatch: %+v", x)
		}
	}
	hook("UserPromptSubmit", "turn-1")
	readAll(t, d, x1)
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "one"})
	queued(r2.Execution.ID)
	hook("Stop", "old-turn")
	queued(r2.Execution.ID)
	hook("Stop", "turn-1")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	waitScreen(t, s, "--execution "+x2.ID)
	if st := s.Agent(); st.Status != agent.StatusWorking {
		t.Fatalf("background status changed: %+v", st)
	}
	r3 := postTo(t, d, disc, "third", m.ID, "")
	hook("UserPromptSubmit", "turn-2")
	readAll(t, d, x2)
	call(t, d.taskDone, map[string]any{"task": x2.TaskID, "caller": x2.Worker, "execution": x2.ID, "body": "two"})
	hook("Stop", "turn-1")
	queued(r3.Execution.ID)
	hook("Stop", "turn-2")
	x3 := waitExec(t, d, r3.Execution.ID, store.ExecRunning)
	waitScreen(t, s, "--execution "+x3.ID)
}

func TestDiscussionCodexStopBeforeReport(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Codex", "codex")
	r1 := postTo(t, d, disc, "first", m.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	// 第一轮已经开始之后再发第二条：连着发的会并成一轮（TestDiscussionMergesBurst），这里要的是排队
	r2 := postTo(t, d, disc, "second", m.ID, "")
	s := d.liveSession(x1.Worker)
	s.setOSC("codex", agent.StatusWorking)
	for _, event := range []string{"UserPromptSubmit", "Stop"} {
		call(t, d.hookEvent, map[string]any{"terminalId": s.ID, "agent": "codex", "event": event, "payload": map[string]any{"turn_id": "turn-1"}})
	}
	d.dispatchAll()
	if x, _ := d.store.Execution(r2.Execution.ID); x.State != store.ExecQueued {
		t.Fatal("Stop bypassed report")
	}
	readAll(t, d, x1)
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "one"})
	waitExec(t, d, r2.Execution.ID, store.ExecRunning)
}

func TestDiscussionCodexContinuedStop(t *testing.T) {
	s := &session{agent: "codex"}
	raw := json.RawMessage(`{"turn_id":"turn-1"}`)
	s.discussionHook("codex", "UserPromptSubmit", raw, false)
	s.discussionHook("codex", "Stop", raw, true)
	if s.discussionReady() {
		t.Fatal("continued Stop released the queue")
	}
	s.discussionHook("codex", "Stop", raw, false)
	if !s.discussionReady() {
		t.Fatal("final Stop did not release the queue")
	}
	finish, ok := s.reserveDiscussion()
	if !ok {
		t.Fatal("ready turn could not be reserved")
	}
	finish(true)
	s.discussionHook("codex", "Stop", raw, false)
	if s.discussionReady() {
		t.Fatal("duplicate Stop reused a consumed turn")
	}
	if !s.discussionDelivery() {
		t.Fatal("claimed request cannot be delivered")
	}
	s.discussionHook("codex", "UserPromptSubmit", json.RawMessage(`{"turn_id":"turn-2"}`), false)
	if s.discussionDelivery() || s.discussionReady() {
		t.Fatal("new turn inherited readiness")
	}
}

func (s *session) setOSC(name, status string) (prev string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, _ = s.setOSCLocked(name, status, "")
	return prev
}

// 汇报后用户在 worker 里自己问了一轮：那一轮结束就放行，不因它没汇报卡住队列。
func TestDiscussionCodexUserTurnAfterReport(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Codex", "codex")
	r1 := postTo(t, d, disc, "first", m.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	s := d.liveSession(x1.Worker)
	s.setOSC("codex", agent.StatusWorking)
	hook := func(event, turn string) {
		call(t, d.hookEvent, map[string]any{"terminalId": s.ID, "agent": "codex", "event": event, "payload": map[string]any{"turn_id": turn}})
	}
	hook("UserPromptSubmit", "turn-1")
	readAll(t, d, x1)
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "body": "one"})
	hook("Stop", "turn-1")
	hook("UserPromptSubmit", "user-turn")
	r2 := postTo(t, d, disc, "second", m.ID, "")
	d.dispatchAll()
	if x, _ := d.store.Execution(r2.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("dispatched during user turn: %+v", x)
	}
	hook("Stop", "user-turn")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	waitScreen(t, s, "--execution "+x2.ID)
}

// Esc 中断只发 Interrupt，不发 Stop：同样算这一轮结束。
func TestDiscussionCodexInterruptReleases(t *testing.T) {
	for _, turn := range []string{"turn-1", ""} {
		s := &session{agent: "codex"}
		s.discussionHook("codex", "UserPromptSubmit", json.RawMessage(`{"turn_id":"turn-1"}`), false)
		s.discussionHook("codex", "Interrupt", json.RawMessage(`{"turn_id":"`+turn+`"}`), false)
		if !s.discussionReady() {
			t.Fatalf("Interrupt %q did not release the queue", turn)
		}
	}
	s := &session{agent: "codex"}
	s.discussionHook("codex", "UserPromptSubmit", json.RawMessage(`{"turn_id":"turn-2"}`), false)
	s.discussionHook("codex", "Interrupt", json.RawMessage(`{"turn_id":"turn-1"}`), false)
	if s.discussionReady() {
		t.Fatal("stale Interrupt released a newer turn")
	}
}

// 摘要：成员在自己的一轮里保存，之后别的成员的上下文从它开始；别的终端、worker 不能清，用户能清。
func TestDiscussionSummary(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	b := addMember(t, d, disc, "Bob", "codex")
	for i := range store.SummarySkip + 1 {
		postTo(t, d, disc, fmt.Sprint("old chat ", i), "", "")
	}
	r := postTo(t, d, disc, "summarize the discussion", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	if task, _ := d.store.Task(x.TaskID); !strings.Contains(task.Spec, "posse discussion summarize --execution "+x.ID) {
		t.Fatalf("prompt does not explain summaries:\n%s", task.Spec)
	}
	if _, err := callErr(d.discSummarize, map[string]any{"execution": x.ID, "caller": x.Worker, "body": "s"}); err == nil || !strings.Contains(err.Error(), "not read") {
		t.Fatalf("summary before reading: %v", err)
	}
	readAll(t, d, x)
	if _, err := callErr(d.discSummarize, map[string]any{"execution": x.ID, "caller": "t_other", "body": "s"}); err == nil {
		t.Fatal("another terminal saved a summary")
	}
	if _, err := callErr(d.discSummarize, map[string]any{"execution": x.ID, "caller": x.Worker, "body": strings.Repeat("x", store.MaxSummary+1)}); err == nil {
		t.Fatal("overlong summary accepted")
	}
	got := call(t, d.discSummarize, map[string]any{"execution": x.ID, "caller": x.Worker, "body": "Decided: ship on Friday.\n"}).(store.Discussion)
	if got.Summary != "Decided: ship on Friday." || got.SummaryBy != "Alice" {
		t.Fatalf("summary %+v", got)
	}
	if _, err := callErr(d.discSummaryClear, map[string]any{"discussion": disc.Key, "caller": x.Worker}); err == nil {
		t.Fatal("a worker cleared the summary")
	}
	call(t, d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "summary saved"})
	// Bob 没接收过任何消息：给摘要和补读的命令，不给摘要之前的闲聊
	r2 := postTo(t, d, disc, "what did we decide?", b.ID, "")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	text := readAll(t, d, x2)
	for _, want := range []string{"## Summary of the discussion up to #", "written by Alice", "Decided: ship on Friday.", "posse discussion read " + disc.Key + " --from", "summary saved"} {
		if !strings.Contains(text, want) {
			t.Fatalf("context lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "old chat 3") {
		t.Fatalf("context still carries messages the summary covers:\n%s", text)
	}
	if cur := call(t, d.discSummaryClear, map[string]any{"discussion": disc.Key}).(store.Discussion); cur.Summary != "" {
		t.Fatalf("summary not cleared: %+v", cur)
	}
}

// 成员 @ 成员：消息署成员的名字、为对方排一轮，对方的上下文写明来自成员；重跑同一条命令不多排；
// 别的终端、@ 自己、没读完都被拒；转到第 MaxChainDepth 层之后再转被拒，用户再 @ 是新的一条链。
func TestDiscussionMemberMention(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	b := addMember(t, d, disc, "Bob", "codex")
	r := postTo(t, d, disc, "plan and get it reviewed", a.ID, "")
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	if task, _ := d.store.Task(x.TaskID); !strings.Contains(task.Spec, "posse discussion mention --execution "+x.ID) {
		t.Fatalf("prompt does not explain mentions:\n%s", task.Spec)
	}
	mention := func(x store.Execution, to, body string) (discPostResult, error) {
		v, err := callErr(d.discMention, map[string]any{"execution": x.ID, "caller": x.Worker, "to": to, "body": body})
		if err != nil {
			return discPostResult{}, err
		}
		return v.(discPostResult), nil
	}
	if _, err := mention(x, "Bob", "review this"); err == nil || !strings.Contains(err.Error(), "not read") {
		t.Fatalf("mention before reading: %v", err)
	}
	readAll(t, d, x)
	if _, err := callErr(d.discMention, map[string]any{"execution": x.ID, "caller": "t_other", "to": "Bob", "body": "x"}); err == nil {
		t.Fatal("another terminal mentioned as Alice")
	}
	if _, err := mention(x, "Alice", "me again"); err == nil {
		t.Fatal("a member mentioned itself")
	}
	if _, err := mention(x, "Nobody", "x"); err == nil || !strings.Contains(err.Error(), "Bob") {
		t.Fatalf("unknown member: %v", err)
	}
	// worker 仍然不能以用户身份发言
	if _, err := callErr(d.discPost, map[string]any{"discussion": disc.Key, "body": "as user", "target": b.ID, "caller": x.Worker}); err == nil {
		t.Fatal("worker posted as the user")
	}
	got, err := mention(x, "@bob", "please review the plan in PLAN.md")
	if err != nil {
		t.Fatal(err)
	}
	m := got.Message
	if m.Kind != store.DiscDelegate || m.AuthorMember != a.ID || m.AuthorName != "Alice" || m.AuthorAgent != "claude" || m.Target != b.ID || got.Execution == nil ||
		got.Execution.Depth != 1 || got.Execution.Root != x.ID {
		t.Fatalf("mention %+v %+v", m, got.Execution)
	}
	again, err := mention(x, "Bob", "please review the plan in PLAN.md")
	if err != nil || !again.Duplicate || again.Execution.ID != got.Execution.ID {
		t.Fatalf("rerun: %v %+v", err, again)
	}
	// 两个成员在同一个目录：Alice 还在做，Bob 这一轮照同目录的规矩等确认（Alice 做完会自动放行），这里直接确认
	waitExec(t, d, got.Execution.ID, store.ExecHeld)
	call(t, d.discConfirm, map[string]any{"execution": got.Execution.ID})
	xb := waitExec(t, d, got.Execution.ID, store.ExecRunning)
	text := readAll(t, d, xb)
	for _, want := range []string{"comes from the member Alice, not from the user", "Alice (claude), request from a member", "please review the plan in PLAN.md"} {
		if !strings.Contains(text, want) {
			t.Fatalf("Bob's context lacks %q:\n%s", want, text)
		}
	}
	// 结束了的一轮不能再 @
	call(t, d.taskDone, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "body": "handed to Bob"})
	d.setAgent(d.liveSession(x.Worker), term.AgentState{Status: agent.StatusIdle})
	if _, err := mention(x, "Bob", "late"); err == nil {
		t.Fatal("mention from a finished round")
	}
	// Bob → Alice（第 2 层）→ Bob（第 3 层）→ 再转被拒
	cur, who := xb, "Alice"
	for depth := 2; depth <= store.MaxChainDepth; depth++ {
		next, err := mention(cur, who, fmt.Sprint("hop ", depth))
		if err != nil || next.Execution.Depth != depth || next.Execution.Root != x.ID {
			t.Fatalf("hop %d: %v %+v", depth, err, next.Execution)
		}
		call(t, d.taskDone, map[string]any{"task": cur.TaskID, "caller": cur.Worker, "execution": cur.ID, "body": "passed on"})
		d.setAgent(d.liveSession(cur.Worker), term.AgentState{Status: agent.StatusIdle})
		cur = waitExec(t, d, next.Execution.ID, store.ExecRunning)
		readAll(t, d, cur)
		if who == "Alice" {
			who = "Bob"
		} else {
			who = "Alice"
		}
	}
	if _, err := mention(cur, who, "one more"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("mention past the limit: %v", err)
	}
	call(t, d.taskDone, map[string]any{"task": cur.TaskID, "caller": cur.Worker, "execution": cur.ID, "body": "stopping here"})
	d.setAgent(d.liveSession(cur.Worker), term.AgentState{Status: agent.StatusIdle})
	// 用户再 @：新的一条链，又可以转
	r2 := postTo(t, d, disc, "go on", a.ID, "")
	x2 := waitExec(t, d, r2.Execution.ID, store.ExecRunning)
	readAll(t, d, x2)
	if n, err := mention(x2, "Bob", "fresh chain"); err != nil || n.Execution.Depth != 1 || n.Execution.Root != x2.ID {
		t.Fatalf("fresh chain: %v %+v", err, n.Execution)
	}
}

// 连着发给同一成员的几条请求并成一轮：后面的转 merged、不单独执行，上下文按顺序带上它们和中间别人说的话，
// 一条回复一并回答；重试带着并进来的；发给别的成员的、成员忙着时隔着别人请求的不并。
func TestDiscussionMergesBurst(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 300 * time.Millisecond
	a := addMember(t, d, disc, "Alice", "claude")
	r1 := postTo(t, d, disc, "first: rename the flag", a.ID, "")
	d.dispatchAll()
	if x, _ := d.store.Execution(r1.Execution.ID); x.State != store.ExecQueued {
		t.Fatalf("dispatched before the settle window: %s", x.State)
	}
	postTo(t, d, disc, "a plain remark in between", "", "")
	r2 := postTo(t, d, disc, "second: update the docs too", a.ID, "")
	r3 := postTo(t, d, disc, "third: and the changelog", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	for _, r := range []discPostResult{r2, r3} {
		if x, _ := d.store.Execution(r.Execution.ID); x.State != store.ExecMerged || x.Reason != x1.ID || x.TaskID != "" {
			t.Fatalf("follower %+v", x)
		}
	}
	if ts, _ := d.store.Tasks(store.TaskFilter{}); len(ts) != 1 {
		t.Fatalf("%d workers for one merged round", len(ts))
	}
	text := readAll(t, d, x1)
	i1, i2, i3 := strings.Index(text, "first: rename the flag"), strings.Index(text, "second: update the docs too"), strings.Index(text, "third: and the changelog")
	if i1 < 0 || i2 < i1 || i3 < i2 || !strings.Contains(text, "sent 3 requests in a row") || !strings.Contains(text, "a plain remark in between") {
		t.Fatalf("merged context:\n%s", text)
	}
	if mem, _ := d.store.Member(a.ID); mem.RecvSeq != r3.Message.Seq {
		t.Fatalf("recv %d, want %d", mem.RecvSeq, r3.Message.Seq)
	}
	// 停止后重试：并进来的跟到新的一轮上
	call(t, d.discStop, map[string]any{"execution": x1.ID})
	nx := call(t, d.discRetry, map[string]any{"execution": x1.ID}).(store.Execution)
	if x, _ := d.store.Execution(r2.Execution.ID); x.State != store.ExecMerged || x.Reason != nx.ID {
		t.Fatalf("follower after retry %+v", x)
	}
	call(t, d.discMemberRestart, map[string]any{"member": a.ID})
	xr := waitExec(t, d, nx.ID, store.ExecRunning)
	if text := readAll(t, d, xr); !strings.Contains(text, "third: and the changelog") {
		t.Fatalf("retried context lost the merged requests:\n%s", text)
	}
	// 成员忙着时又来两条：做完后这两条并成下一轮
	r4 := postTo(t, d, disc, "fourth", a.ID, "")
	r5 := postTo(t, d, disc, "fifth", a.ID, "")
	call(t, d.taskDone, map[string]any{"task": xr.TaskID, "caller": xr.Worker, "execution": xr.ID, "body": "all three done"})
	d.setAgent(d.liveSession(xr.Worker), term.AgentState{Status: agent.StatusIdle})
	x4 := waitExec(t, d, r4.Execution.ID, store.ExecRunning)
	if x, _ := d.store.Execution(r5.Execution.ID); x.State != store.ExecMerged || x.Reason != x4.ID {
		t.Fatalf("backlog follower %+v", x)
	}
}

// CLI 好用的两处：回答可以用讨论里那条问题消息的 ID（discussion show 印的那个），发请求的对象可以写成员名字。
func TestDiscussionAnswerByMessageAndPostByName(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	// 名字不分大小写、可以带 @；找不到时列出成员
	r := call(t, d.discPost, map[string]any{"discussion": disc.Key, "body": "do it", "target": "@alice"}).(discPostResult)
	if r.Message.Target != a.ID || r.Execution == nil {
		t.Fatalf("post to a member by name: %+v", r.Message)
	}
	if _, err := callErr(d.discPost, map[string]any{"discussion": disc.Key, "body": "x", "target": "nobody"}); err == nil || !strings.Contains(err.Error(), "members: Alice") {
		t.Fatalf("post to an unknown member: %v", err)
	}
	x := waitExec(t, d, r.Execution.ID, store.ExecRunning)
	got := make(chan error, 1)
	go func() {
		v, err := callErr(d.taskAsk, map[string]any{"task": x.TaskID, "caller": x.Worker, "execution": x.ID, "question": "which?", "timeoutMs": 5000})
		if err == nil && v.(taskAskResult).Answer != "main" {
			err = fmt.Errorf("answer %q", v.(taskAskResult).Answer)
		}
		got <- err
	}()
	var q store.DiscMessage
	deadline := time.Now().Add(3 * time.Second)
	for q.ID == "" && time.Now().Before(deadline) {
		msgs, _ := d.store.DiscMessages(disc.Key, 0, 100)
		if last := msgs[len(msgs)-1]; last.Kind == store.DiscQuestion {
			q = last
		}
		time.Sleep(20 * time.Millisecond)
	}
	if q.ID == "" {
		t.Fatal("question not posted")
	}
	if _, err := callErr(d.discAnswer, map[string]any{"question": r.Message.ID, "body": "x"}); err == nil || !strings.Contains(err.Error(), "not a question") {
		t.Fatalf("answering a message that is not a question: %v", err)
	}
	call(t, d.discAnswer, map[string]any{"question": q.ID, "body": "main"})
	if _, err := callErr(d.discAnswer, map[string]any{"question": q.ID, "body": "again"}); err == nil {
		t.Fatal("second answer by message id accepted")
	}
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}

// 新建讨论的应答丢了，手机用同一个请求 ID 重试：只建一个，第二次返回第一次那条；不带 ID 的照常各建各的。
func TestDiscCreateClientID(t *testing.T) {
	d, w := newTestDaemon(t)
	params := map[string]any{"title": "retry", "workspace": w.ID, "clientId": "phone-1"}
	first := call(t, d.discCreate, params).(store.Discussion)
	again := call(t, d.discCreate, params).(store.Discussion)
	if again.Key != first.Key {
		t.Fatalf("retry created %s, first was %s", again.Key, first.Key)
	}
	other := call(t, d.discCreate, map[string]any{"title": "retry", "workspace": w.ID, "clientId": "phone-2"}).(store.Discussion)
	plain1 := call(t, d.discCreate, map[string]any{"title": "plain", "workspace": w.ID}).(store.Discussion)
	plain2 := call(t, d.discCreate, map[string]any{"title": "plain", "workspace": w.ID}).(store.Discussion)
	if other.Key == first.Key || plain1.Key == plain2.Key {
		t.Fatal("different or missing request IDs must create separate discussions")
	}
	all, err := d.store.Discussions()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("%d discussions, want 4", len(all))
	}
	// 请求 ID 不出现在给客户端的讨论数据里
	raw, _ := json.Marshal(first)
	if strings.Contains(string(raw), "phone-1") {
		t.Fatalf("client id leaked: %s", raw)
	}
}

// TestDiscCreateWorktree 验证 discussion.create 支持一步新建 worktree 作为讨论默认工作区：
// 1. Git 项目传 worktree 时先建独立 worktree 并绑定到 WorkspaceID；
// 2. 相同 clientId 重试直接返回已有讨论，不重复建 worktree；
// 3. 非 Git 项目传 worktree 时拒绝创建。
func TestDiscCreateWorktree(t *testing.T) {
	d, w := newTestDaemon(t)
	gitDir := t.TempDir()
	readGitRepo(t, gitDir, true)
	added := call(t, d.projectAdd, map[string]any{"path": gitDir, "name": "gitproj"}).(projectInfo)
	mainWS, err := d.store.Workspaces(added.ID)
	if err != nil || len(mainWS) == 0 {
		t.Fatalf("main workspace missing: %v", err)
	}
	params := map[string]any{"title": "登录改造", "project": added.ID, "worktree": "feat-login", "clientId": "disc-wt-1"}
	first := call(t, d.discCreate, params).(store.Discussion)
	if first.WorkspaceID == "" || first.WorkspaceID == mainWS[0].ID {
		t.Fatalf("expected dedicated worktree workspace, got %q (main=%q)", first.WorkspaceID, mainWS[0].ID)
	}
	wt, err := d.store.Workspace(first.WorkspaceID)
	if err != nil {
		t.Fatalf("created worktree workspace missing: %v", err)
	}
	if wt.Kind != "worktree" || wt.Branch != "feat-login" {
		t.Fatalf("unexpected worktree workspace: %+v", wt)
	}

	// 同一个 clientId 重试不会报错也不重复建 worktree
	again := call(t, d.discCreate, params).(store.Discussion)
	if again.Key != first.Key || again.WorkspaceID != first.WorkspaceID {
		t.Fatalf("idempotent retry mismatch: got %+v, want %+v", again, first)
	}
	wsList, err := d.store.Workspaces(added.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(wsList) != 2 {
		t.Fatalf("workspaces count = %d, want 2 (main + feat-login)", len(wsList))
	}

	// 非 Git 项目拒绝创建 worktree
	if _, err := callErr(d.discCreate, map[string]any{"title": "非 git", "project": w.ProjectID, "worktree": "bad-wt"}); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("non-git worktree create error = %v, want not a git repository", err)
	}
}

// 用户在群聊后台终端按 Esc 中断 agent 回到空闲提示符后，进行中的轮次自动结算为 interrupted，
// 且保留活终端绑定，点重试时直接复用原 worker。
func TestDiscussionWorkerEscInterruptsAndReusesWorker(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	discIdleInterruptGrace = 40 * time.Millisecond
	t.Cleanup(func() { discIdleInterruptGrace = oldGrace })

	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "答疑助手", "antigravity")
	r1 := postTo(t, d, disc, "生成飞书文档", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	s := d.liveSession(x1.Worker)
	if s == nil {
		t.Fatal("worker session missing")
	}

	// 模拟用户在终端里按 Esc，随后 Antigravity 经 OSC 报 idle
	d.noteTerminalUserInput(s, []byte{0x1b})
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, Event: eventOSCStopped, At: time.Now()})

	got := waitExec(t, d, x1.ID, store.ExecInterrupted)
	if got.Reason != "interrupted in terminal" {
		t.Fatalf("reason = %q, want interrupted in terminal", got.Reason)
	}
	task, err := d.store.Task(x1.TaskID)
	if err != nil || task.Status != store.TaskStopped {
		t.Fatalf("task status = %q err=%v, want stopped", task.Status, err)
	}
	mem, err := d.store.Member(a.ID)
	if err != nil || mem.Paused != "" || mem.Worker != x1.Worker || mem.TaskID != x1.TaskID {
		t.Fatalf("member binding should stay alive for reuse: %+v err=%v", mem, err)
	}

	// 点击重试应直接复用原活着的 worker 终端
	retried := call(t, d.discRetry, map[string]any{"execution": x1.ID}).(store.Execution)
	x2 := waitExec(t, d, retried.ID, store.ExecRunning)
	if x2.Worker != x1.Worker || x2.TaskID != x1.TaskID {
		t.Fatalf("retry did not reuse live worker: x2=(%s,%s) x1=(%s,%s)", x2.Worker, x2.TaskID, x1.Worker, x1.TaskID)
	}
}

// worker 未汇报直接停回空闲会结算为 interrupted；后台等待、瞬态恢复、提问等待、刚启动 SessionStart 均不误判。
func TestDiscussionWorkerIdleWithoutReportAndGuards(t *testing.T) {
	oldGrace := discIdleInterruptGrace
	discIdleInterruptGrace = 50 * time.Millisecond
	t.Cleanup(func() { discIdleInterruptGrace = oldGrace })

	d, _, disc := newDiscDaemon(t)
	a := addMember(t, d, disc, "Alice", "claude")
	r1 := postTo(t, d, disc, "first", a.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	s := d.liveSession(x1.Worker)

	// 1. BackgroundWait 为 true 时不误判
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, Event: "Stop", BackgroundWait: true, At: time.Now()})
	time.Sleep(120 * time.Millisecond)
	if cur, _ := d.store.Execution(x1.ID); cur.State != store.ExecRunning {
		t.Fatalf("background wait wrongly interrupted: %s", cur.State)
	}

	// 2. 退回 idle 后立刻又恢复 working 不误判
	d.setAgent(s, term.AgentState{Status: agent.StatusWorking, At: time.Now()})
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, Event: eventOSCStopped, At: time.Now()})
	time.Sleep(10 * time.Millisecond)
	d.setAgent(s, term.AgentState{Status: agent.StatusWorking, At: time.Now()})
	time.Sleep(120 * time.Millisecond)
	if cur, _ := d.store.Execution(x1.ID); cur.State != store.ExecRunning {
		t.Fatalf("resumed working wrongly interrupted: %s", cur.State)
	}

	// 3. 提问等回答（ExecWaiting）时不误判
	readAll(t, d, x1)
	askErr := make(chan error, 1)
	go func() {
		_, err := callErr(d.taskAsk, map[string]any{"task": x1.TaskID, "caller": x1.Worker, "execution": x1.ID, "question": "continue?", "timeoutMs": 5000})
		askErr <- err
	}()
	waitExec(t, d, x1.ID, store.ExecWaiting)
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, Event: eventOSCStopped, At: time.Now()})
	time.Sleep(120 * time.Millisecond)
	if cur, _ := d.store.Execution(x1.ID); cur.State != store.ExecWaiting {
		t.Fatalf("waiting execution wrongly changed: %s", cur.State)
	}
	// 回答问题回到 running
	msgs, _ := d.store.DiscMessages(disc.Key, 0, 50)
	var qid string
	for _, m := range msgs {
		if m.Kind == store.DiscQuestion {
			qid = m.Question
		}
	}
	call(t, d.discAnswer, map[string]any{"question": qid, "body": "yes"})
	if err := <-askErr; err != nil {
		t.Fatalf("taskAsk: %v", err)
	}
	waitExec(t, d, x1.ID, store.ExecRunning)

	// 4. 正常进入 working 后未调 posse task done 直接回到 idle -> interrupted（原因 worker stopped without reporting）
	d.setAgent(s, term.AgentState{Status: agent.StatusWorking, At: time.Now()})
	d.setAgent(s, term.AgentState{Status: agent.StatusIdle, Event: "Stop", At: time.Now()})
	got := waitExec(t, d, x1.ID, store.ExecInterrupted)
	if got.Reason != "worker stopped without reporting" {
		t.Fatalf("reason = %q, want worker stopped without reporting", got.Reason)
	}

	// 5. 新启动的 worker 仅收到 SessionStart(idle) / 初始 osc-stop / 初始 title 空闲、尚未进入 working 时，巡检兜底不能误判中断
	for _, tc := range []struct {
		name, agentName, event string
	}{
		{"Bob", "claude", "SessionStart"},
		{"AgyCold", "antigravity", eventOSCStopped},
		{"GrokCold", "grok", "title"},
	} {
		mb := addMember(t, d, disc, tc.name, tc.agentName)
		ev := tc.event
		d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
			sb, err := d.startTerminal(w, []string{"/bin/cat"}, name, 80, 20)
			if err == nil {
				d.setAgent(sb, term.AgentState{Status: agent.StatusIdle, Event: ev, At: time.Now()})
			}
			return sb, err
		}
		rx := postTo(t, d, disc, "cold start "+tc.name, mb.ID, "")
		xx := waitExec(t, d, rx.Execution.ID, store.ExecRunning)
		time.Sleep(120 * time.Millisecond)
		d.sweepIdleRunningExecutions()
		if cur, _ := d.store.Execution(xx.ID); cur.State != store.ExecRunning {
			t.Fatalf("%s cold-start %s idle wrongly interrupted: %s (%s)", tc.name, ev, cur.State, cur.Reason)
		}
		call(t, d.discStop, map[string]any{"execution": xx.ID})
	}

	// 6. Antigravity 存在后台繁忙/运行中子 agent 时不误判
	agyMem := addMember(t, d, disc, "AgyBG", "antigravity")
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		sb, err := d.startTerminal(w, []string{"/bin/cat"}, name, 80, 20)
		if err == nil {
			d.setAgent(sb, term.AgentState{Status: agent.StatusWorking, At: time.Now()})
		}
		return sb, err
	}
	ra := postTo(t, d, disc, "bg task", agyMem.ID, "")
	xa := waitExec(t, d, ra.Execution.ID, store.ExecRunning)
	sa := d.liveSession(xa.Worker)
	sa.mu.Lock()
	sa.agyRunningSubagents = 1
	sa.mu.Unlock()
	d.setAgent(sa, term.AgentState{Status: agent.StatusIdle, Event: eventOSCStopped, At: time.Now()})
	time.Sleep(120 * time.Millisecond)
	d.sweepIdleRunningExecutions()
	if cur, _ := d.store.Execution(xa.ID); cur.State != store.ExecRunning {
		t.Fatalf("antigravity running subagent wrongly interrupted: %s", cur.State)
	}
	sa.mu.Lock()
	sa.agyRunningSubagents = 0
	sa.mu.Unlock()
	call(t, d.discStop, map[string]any{"execution": xa.ID})

	// 7. Codex 仅经 OSC 退回空闲（未发 Stop/Interrupt hook）结算后必须复位 discussionTurn，重试不死锁
	codexMem := addMember(t, d, disc, "CodexOSC", "codex")
	rc := postTo(t, d, disc, "codex task", codexMem.ID, "")
	xc1 := waitExec(t, d, rc.Execution.ID, store.ExecRunning)
	sc := d.liveSession(xc1.Worker)
	sc.discussionHook("codex", "UserPromptSubmit", json.RawMessage(`{"turn_id":"turn-osc-1"}`), false)
	d.setAgent(sc, term.AgentState{Status: agent.StatusIdle, Event: eventOSCStopped, At: time.Now()})
	waitExec(t, d, xc1.ID, store.ExecInterrupted)
	if !sc.discussionReady() {
		t.Fatal("codex discussionReady still false after OSC-triggered interrupt")
	}
	rcRetry := call(t, d.discRetry, map[string]any{"execution": xc1.ID}).(store.Execution)
	xc2 := waitExec(t, d, rcRetry.ID, store.ExecRunning)
	if xc2.Worker != xc1.Worker {
		t.Fatalf("codex retry did not reuse worker: %s vs %s", xc2.Worker, xc1.Worker)
	}

	// 8. 同轮先按 Esc 纠偏、随后恢复 working 又未汇报停下，不应误报为 interrupted in terminal
	d.noteTerminalUserInput(sc, []byte{0x1b})
	d.setAgent(sc, term.AgentState{Status: agent.StatusWorking, At: time.Now()})
	d.setAgent(sc, term.AgentState{Status: agent.StatusIdle, Event: "Stop", At: time.Now()})
	gotC2 := waitExec(t, d, xc2.ID, store.ExecInterrupted)
	if gotC2.Reason != "worker stopped without reporting" {
		t.Fatalf("reason after resumed working = %q, want worker stopped without reporting", gotC2.Reason)
	}

	// 9. 输入分类器：聚焦拼包、连按 Esc、Kitty press/repeat/release、modifyOtherKeys
	for _, tc := range []struct {
		in                 string
		wantIntr, wantType bool
	}{
		{"\x1b", true, false},
		{"\x1b\x1b", true, false},
		{"\x1b[I\x1b", true, false},
		{"\x03", true, false},
		{"\x1b[27;1:1u", true, false},
		{"\x1b[27;1:2u", true, false},
		{"\x1b[99;5:1u", true, false},
		{"\x1b[27;5;99~", true, false},
		{"\x1b[27;1:3u", false, false}, // Kitty 松键释放不算打字
		{"hello", false, true},
	} {
		intr, typ := classifyTerminalUserInput([]byte(tc.in))
		if intr != tc.wantIntr || typ != tc.wantType {
			t.Fatalf("classifyTerminalUserInput(%q) = (%v,%v), want (%v,%v)", tc.in, intr, typ, tc.wantIntr, tc.wantType)
		}
	}
}

// 本地群聊执行流内嵌工具权限审批（allow / allow_session / deny / 超时 fail-closed / 作用域校验）与排队卡「中止前序并执行」。
func TestDiscussionInlinePermissionAndInterruptPrev(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, d.taskNotify)
	d.perms.SetHoldStateWatcher(d.onPermHoldState)
	d.perms.timeout = 10 * time.Second
	m1 := addMember(t, d, disc, "Claude", "claude")

	// 0. 验证本地未绑飞书群聊的 memberLaunchOptions：RolePermAsk 与全局 ask 均注入 POSSE_EXTERNAL_APPROVAL=1 且不串入 POSSE_LARK_APPROVAL
	askMem := m1
	askMem.Permission = store.BotPermAsk
	perm, _, ext, _, env := d.memberLaunchOptions(disc, askMem, w)
	if perm != agent.PermissionAsk || !ext || !slices.Contains(env, "POSSE_EXTERNAL_APPROVAL=1") || slices.Contains(env, "POSSE_LARK_APPROVAL=1") {
		t.Fatalf("local RolePermAsk launch opts = (perm=%q ext=%v env=%v)", perm, ext, env)
	}
	if err := agent.SetPermissionMode(d.cfg.Home, agent.PermissionAsk); err != nil {
		t.Fatal(err)
	}
	_, _, extDefault, _, envDefault := d.memberLaunchOptions(disc, m1, w)
	if !extDefault || !slices.Contains(envDefault, "POSSE_EXTERNAL_APPROVAL=1") {
		t.Fatalf("local default+global-ask launch opts = (ext=%v env=%v)", extDefault, envDefault)
	}
	_ = agent.SetPermissionMode(d.cfg.Home, agent.PermissionSkip)

	// 1. 第一轮跑起来后，挂起一条工具权限请求，discussion.show 与 discussion.list 均应实时暴露待审批数
	r1 := postTo(t, d, disc, "check repo", m1.ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)

	listBefore := call(t, d.discList, map[string]any{}).(map[string]any)
	seqBefore := listBefore["seq"].(int64)
	if items, _ := listBefore["items"].([]store.DiscussionSummary); len(items) == 0 || items[0].PendingPerms != 0 {
		t.Fatalf("expected PendingPerms=0 before hold, got %+v", items)
	}

	holdRes := make(chan string, 1)
	go func() {
		holdRes <- d.perms.Hold(context.Background(), x1.Worker, "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil)
	}()

	var permID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		v := call(t, d.discShow, map[string]any{"discussion": disc.Key}).(discView)
		if len(v.Permissions) == 1 {
			p := v.Permissions[0]
			if p.ExecID != x1.ID || p.Worker != x1.Worker || p.Member != m1.ID || p.Tool != "Bash" || p.Summary != "go test ./..." || p.RuleLabel == "" {
				t.Fatalf("unexpected perm info: %+v", p)
			}
			permID = p.ID
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if permID == "" {
		t.Fatal("discussion.show did not expose pending permission")
	}

	// 挂起审批后：以旧 seq 作为 since 调用 discussion.list 必须因 permRev 递增而返回最新 items 与 PendingPerms=1
	listDuring := call(t, d.discList, map[string]any{"since": seqBefore}).(map[string]any)
	seqDuring := listDuring["seq"].(int64)
	if seqDuring <= seqBefore {
		t.Fatalf("discussion.list seq did not advance on pending perm: before=%d during=%d", seqBefore, seqDuring)
	}
	duringItems, _ := listDuring["items"].([]store.DiscussionSummary)
	if len(duringItems) == 0 || duringItems[0].PendingPerms != 1 {
		t.Fatalf("expected PendingPerms=1 in discussion.list during hold, got %+v", duringItems)
	}
	// Hold 挂起期间，终端状态应同步切为 StatusWaiting（驱动 Antigravity 等无等待 hook 的通知与推送）
	if s := d.liveSession(x1.Worker); s == nil || s.Agent().Status != agent.StatusWaiting {
		t.Fatalf("expected worker terminal status=waiting during hold, got %+v", s)
	}

	// 2. 通过 discussion.permission.decide 选择本会话允许同类 -> 放行并缓存规则，再次同类调用直接返回 allow
	decRes := call(t, d.discPermissionDecide, map[string]any{"permId": permID, "behavior": "allow_session"}).(map[string]any)
	if decRes["decided"] != true {
		t.Fatalf("decided = %v, want true", decRes["decided"])
	}
	select {
	case got := <-holdRes:
		if got != "allow" {
			t.Fatalf("Hold returned %q, want allow", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Hold did not unblock after allow_session")
	}
	if s := d.liveSession(x1.Worker); s != nil && s.Agent().Status == agent.StatusWaiting {
		t.Fatalf("worker terminal stayed waiting after hold decided: %+v", s.Agent())
	}
	if v := call(t, d.discShow, map[string]any{"discussion": disc.Key}).(discView); len(v.Permissions) != 0 {
		t.Fatalf("permissions still pending after decide: %+v", v.Permissions)
	}
	listAfter := call(t, d.discList, map[string]any{"since": seqDuring}).(map[string]any)
	seqAfter := listAfter["seq"].(int64)
	if seqAfter <= seqDuring {
		t.Fatalf("discussion.list seq did not advance after decide: during=%d after=%d", seqDuring, seqAfter)
	}
	if afterItems, _ := listAfter["items"].([]store.DiscussionSummary); len(afterItems) == 0 || afterItems[0].PendingPerms != 0 {
		t.Fatalf("expected PendingPerms=0 in discussion.list after decide, got %+v", afterItems)
	}
	// 模拟常驻进程重启后 permissionHub 重建（rev/epoch 归零）：旧客户端带 seqDuring 轮询不得碰撞漏刷
	var freshHub permissionHub
	dbSeqNow, err := d.store.DiscussionSeq()
	if err != nil {
		t.Fatal(err)
	}
	if freshSeq := freshHub.ListSeq(dbSeqNow + 1); freshSeq == seqDuring {
		t.Fatalf("restarted permissionHub ListSeq collided with prior epoch seq: %d", freshSeq)
	}
	if got := d.perms.Hold(context.Background(), x1.Worker, "claude",
		json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil); got != "allow" {
		t.Fatalf("cached session rule returned %q, want allow", got)
	}

	// 3. 另一类命令被拒绝（deny），非法参数报错；非群聊终端的 permId 不允许被 discussion.permission.decide 越权裁决
	rawBad, _ := json.Marshal(map[string]any{"permId": "perm_x", "behavior": "invalid"})
	if _, err := d.discPermissionDecide(context.Background(), rawBad); err == nil {
		t.Fatal("expected error for invalid permission behavior")
	}
	d.perms.mu.Lock()
	if d.perms.waits == nil {
		d.perms.waits = map[string]*permWaiter{}
	}
	d.perms.waits["perm_other_term"] = &permWaiter{req: PermRequest{ID: "perm_other_term", TerminalID: "t_non_disc"}, ch: make(chan permOutcome, 1)}
	d.perms.mu.Unlock()
	otherRes := call(t, d.discPermissionDecide, map[string]any{"permId": "perm_other_term", "behavior": "allow"}).(map[string]any)
	if otherRes["decided"] != false {
		t.Fatalf("non-discussion permission decided = %v, want false", otherRes["decided"])
	}
	d.perms.mu.Lock()
	delete(d.perms.waits, "perm_other_term")
	d.perms.mu.Unlock()

	denyRes := make(chan string, 1)
	go func() {
		denyRes <- d.perms.Hold(context.Background(), x1.Worker, "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/posse-test"}}`), nil, nil)
	}()
	var denyPermID string
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		v := call(t, d.discShow, map[string]any{"discussion": disc.Key}).(discView)
		if len(v.Permissions) == 1 {
			denyPermID = v.Permissions[0].ID
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if denyPermID == "" {
		t.Fatal("second pending permission not visible in discussion.show")
	}
	call(t, d.discPermissionDecide, map[string]any{"permId": denyPermID, "behavior": "deny"})
	select {
	case got := <-denyRes:
		if got != "deny" {
			t.Fatalf("Hold returned %q, want deny", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Hold did not unblock after deny")
	}

	// 3b. 超时未决应 fail-closed 返回 deny（不回退隐藏后台 PTY 交互框）
	d.perms.timeout = 80 * time.Millisecond
	if got := d.perms.Hold(context.Background(), x1.Worker, "claude",
		json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/posse-timeout"}}`), nil, nil); got != "deny" {
		t.Fatalf("Hold timeout returned %q, want deny", got)
	}
	d.perms.timeout = 10 * time.Second

	// 4. 同成员发两条排队请求 x2、x3：排在后面的 x3 不能越过 x2 调 interrupt_prev；排在队首的 x2 调 interrupt_prev 应取消权限、停掉 x1 并立即启动 x2
	r2 := postTo(t, d, disc, "urgent override", m1.ID, "")
	x2, err := d.store.Execution(r2.Execution.ID)
	if err != nil || x2.State != store.ExecQueued {
		t.Fatalf("x2 = %+v (err=%v), want queued", x2, err)
	}
	r3 := postTo(t, d, disc, "later queued", m1.ID, "")
	x3, err := d.store.Execution(r3.Execution.ID)
	if err != nil || x3.State != store.ExecQueued {
		t.Fatalf("x3 = %+v (err=%v), want queued", x3, err)
	}
	rawOutOfOrder, _ := json.Marshal(map[string]any{"execution": x3.ID, "prevExec": x1.ID})
	if _, err := d.discInterruptPrev(context.Background(), rawOutOfOrder); err == nil {
		t.Fatal("expected conflict calling interrupt_prev for non-head queued execution x3")
	}

	cancelRes := make(chan string, 1)
	go func() {
		cancelRes <- d.perms.Hold(context.Background(), x1.Worker, "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"curl https://example.com"}}`), nil, nil)
	}()
	deadline = time.Now().Add(3 * time.Second)
	for !d.perms.HasPending(x1.Worker) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	call(t, d.discInterruptPrev, map[string]any{"execution": x2.ID, "prevExec": x1.ID})
	select {
	case got := <-cancelRes:
		if got != "deny" {
			t.Fatalf("cancelled Hold returned %q, want deny", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending permission did not unblock when previous execution was interrupted")
	}
	waitExec(t, d, x1.ID, store.ExecStopped)
	x2Run := waitExec(t, d, x2.ID, store.ExecRunning)

	// 已进入运行态的执行再调 interrupt_prev 应报冲突
	rawNotQueued, _ := json.Marshal(map[string]any{"execution": x2.ID})
	if _, err := d.discInterruptPrev(context.Background(), rawNotQueued); err == nil {
		t.Fatal("expected error calling interrupt_prev on running execution")
	}

	// 5. 验证 destroyTerminal 统一取消挂起权限（覆盖 closeDiscWorker / taskStop / 飞书停止等全部销毁路径）
	destroyRes := make(chan string, 1)
	go func() {
		destroyRes <- d.perms.Hold(context.Background(), x2Run.Worker, "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"curl https://example.org"}}`), nil, nil)
	}()
	deadline = time.Now().Add(3 * time.Second)
	for !d.perms.HasPending(x2Run.Worker) && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	d.destroyTerminal(x2Run.Worker, time.Second)
	select {
	case got := <-destroyRes:
		if got != "deny" {
			t.Fatalf("destroyTerminal Hold returned %q, want deny", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("destroyTerminal did not cancel pending permission")
	}
	waitExec(t, d, x2Run.ID, store.ExecInterrupted)

	// 6. store.ExecutionsFor 仅传 reply 消息 ID 时也应带回已完成的执行记录（支撑请求消息滑出分页窗口时回复尾注不丢失）
	call(t, d.discMemberRestart, map[string]any{"member": m1.ID})
	r4 := postTo(t, d, disc, "reply footer lookup", m1.ID, "")
	x4 := waitExec(t, d, r4.Execution.ID, store.ExecRunning)
	readAll(t, d, x4)
	call(t, d.taskDone, map[string]any{"task": x4.TaskID, "caller": x4.Worker, "execution": x4.ID, "body": "all done"})
	x4Done := waitExec(t, d, x4.ID, store.ExecDone)
	if x4Done.Reply == "" {
		t.Fatalf("x4Done missing reply id: %+v", x4Done)
	}
	foundByReply, err := d.store.ExecutionsFor(disc.Key, []string{x4Done.Reply})
	if err != nil {
		t.Fatal(err)
	}
	matched := false
	for _, ex := range foundByReply {
		if ex.ID == x4Done.ID {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("ExecutionsFor(reply=%s) did not return %s: %+v", x4Done.Reply, x4Done.ID, foundByReply)
	}
}
