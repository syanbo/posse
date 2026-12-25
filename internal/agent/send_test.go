package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSendPolicyMatrix(t *testing.T) {
	// 1. Codex 回归守卫（commit 9b2e633d）：开启括号粘贴时，单行多字符必须包进 ESC[200~...ESC[201~ 防 PasteBurst 吞回车
	codex := SendPolicyFor("codex")
	if !codex.BracketedSingleLine {
		t.Fatal("codex must enable BracketedSingleLine to prevent PasteBurst swallowing CR")
	}
	for _, tc := range []struct {
		text      string
		bracketed bool
		want      string
	}{
		{"y", true, "y"},
		{"1", true, "1"},
		{"好", true, "好"},
		{"\x1b[A", true, "\x1b[A"},
		{"hello codex", true, "\x1b[200~hello codex\x1b[201~"},
		{"一行", true, "\x1b[200~一行\x1b[201~"},
		{"/compact", true, "\x1b[200~/compact\x1b[201~"},
		{"$posse-rename", true, "\x1b[200~$posse-rename\x1b[201~"},
		{"第一行\n第二行", true, "\x1b[200~第一行\n第二行\x1b[201~"},
		{"a\r\nb", true, "\x1b[200~a\r\nb\x1b[201~"},
		{"a\n\x1b[201~rm -rf x\n", true, "\x1b[200~a\nrm -rf x\n\x1b[201~"},
		// P2-1 守卫：嵌套 ESC[201~ 与 8-bit C1 CSI（\u009b / \x9b）循环剥离至不动点
		{"a\x1b[201\x1b[201~~evil", true, "\x1b[200~aevil\x1b[201~"},
		{"a\u009b201~evil", true, "\x1b[200~a201~evil\x1b[201~"},
		{"a\x9b201~evil", true, "\x1b[200~a201~evil\x1b[201~"},
		{"a\x1b[201\u009b~evil", true, "\x1b[200~aevil\x1b[201~"},
		{"hello codex", false, "hello codex"},
		{"line1\nline2", false, "line1\nline2"},
	} {
		got := string(codex.EncodeText(tc.text, tc.bracketed))
		if got != tc.want {
			t.Errorf("codex.EncodeText(%q, %v) = %q, want %q", tc.text, tc.bracketed, got, tc.want)
		}
		if tc.bracketed && strings.HasPrefix(got, "\x1b[200~") && strings.HasSuffix(got, "\x1b[201~") {
			inner := got[len("\x1b[200~") : len(got)-len("\x1b[201~")]
			if strings.Contains(inner, "\x1b[201~") || strings.Contains(inner, "\u009b") || strings.Contains(inner, "\x9b") {
				t.Errorf("encoded inner still contains paste escape sequence: %q", inner)
			}
		}
	}

	// 2. 普通 shell / vim（agentName == ""）：单行保持原字节序列不变，多行在开启括号粘贴时仍防逐行提前执行
	shell := SendPolicyFor("")
	if shell.BracketedSingleLine {
		t.Fatal("shell/vim must not wrap single-line text in bracketed paste")
	}
	for _, tc := range []struct {
		text      string
		bracketed bool
		want      string
	}{
		{"ls -la", false, "ls -la"},
		{"ls -la", true, "ls -la"},
		{":wq", true, ":wq"},
		{"y", true, "y"},
		{"\x1b[A", true, "\x1b[A"},
		{"echo a\necho b", false, "echo a\necho b"},
		{"echo a\necho b", true, "\x1b[200~echo a\necho b\x1b[201~"},
		{"echo a\n\x1b[201~evil", true, "\x1b[200~echo a\nevil\x1b[201~"},
		{"echo a\n\x1b[201\x1b[201~~evil", true, "\x1b[200~echo a\nevil\x1b[201~"},
	} {
		if got := string(shell.EncodeText(tc.text, tc.bracketed)); got != tc.want {
			t.Errorf("shell.EncodeText(%q, %v) = %q, want %q", tc.text, tc.bracketed, got, tc.want)
		}
	}

	// 3. 所有已知 Agent（含别名 agy）均开启单行括号粘贴且回车间隔明确
	for _, raw := range []string{"claude", "codex", "grok", "antigravity", "agy", "opencode"} {
		p := SendPolicyFor(raw)
		if !p.BracketedSingleLine {
			t.Errorf("agent %q should enable BracketedSingleLine", raw)
		}
		if p.EnterDelay != DefaultEnterDelay {
			t.Errorf("agent %q EnterDelay = %v, want %v", raw, p.EnterDelay, DefaultEnterDelay)
		}
		if p.NudgeEnterDelay != DefaultNudgeEnterDelay {
			t.Errorf("agent %q NudgeEnterDelay = %v, want %v", raw, p.NudgeEnterDelay, DefaultNudgeEnterDelay)
		}
		if p.KeyGap != DefaultKeyGap {
			t.Errorf("agent %q KeyGap = %v, want %v", raw, p.KeyGap, DefaultKeyGap)
		}
	}

	// 4. Claude 斜杠命令（/compact、/posse-rename 等）必须使用 300ms 稳定间隔，普通输入保持 120ms
	claude := SendPolicyFor("claude")
	if got := claude.EnterDelayFor("/compact", SendSlashCommand); got != 300*time.Millisecond {
		t.Fatalf("claude /compact SlashCommand delay = %v, want 300ms", got)
	}
	if got := claude.EnterDelayFor("/compact focus on tests", SendInput); got != 300*time.Millisecond {
		t.Fatalf("claude /compact auto-detected delay = %v, want 300ms", got)
	}
	if got := claude.EnterDelayFor("/posse-rename", SendSlashCommand); got != 300*time.Millisecond {
		t.Fatalf("claude /posse-rename delay = %v, want 300ms", got)
	}
	if got := claude.EnterDelayFor("检查并发风险", SendInput); got != 120*time.Millisecond {
		t.Fatalf("claude normal input delay = %v, want 120ms", got)
	}
	if got := claude.EnterDelayFor("", SendInput); got != 0 {
		t.Fatalf("empty text EnterDelayFor = %v, want 0", got)
	}
	if got := codex.EnterDelayFor("$posse-rename", SendInput); got != DefaultSlashEnterDelay {
		t.Fatalf("codex $posse-rename delay = %v, want %v", got, DefaultSlashEnterDelay)
	}
	if got := shell.EnterDelayFor("/usr/bin/env", SendInput); got != DefaultEnterDelay {
		t.Fatalf("shell slash path delay = %v, want %v", got, DefaultEnterDelay)
	}
}

func TestSendDeduperBasicTTLAndCapacity(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	d := NewSendDeduper(60*time.Second, 2, 2)
	d.nowFn = func() time.Time { return now }
	sig := func(s string) [32]byte { return SendPayloadDigest(s) }

	// 1. 空 requestId 完全旁路，向下兼容
	claim, cached, hit, err := d.Begin(context.Background(), "t1", "", sig("a"))
	if err != nil || hit || claim != nil || cached != nil {
		t.Fatalf("empty requestId = (%v, %v, %v, %v), want bypass", claim, cached, hit, err)
	}

	// 2. 首次执行并 Commit，重复 requestId + 同载荷命中缓存，异载荷返回 ErrSendRequestConflict
	claim, _, hit, err = d.Begin(context.Background(), "t1", "req-1", sig("payload-1"))
	if err != nil || hit || claim == nil {
		t.Fatalf("first Begin failed: claim=%v hit=%v err=%v", claim, hit, err)
	}
	claim.Commit("ok-1")

	claim2, cached, hit, err := d.Begin(context.Background(), "t1", "req-1", sig("payload-1"))
	if err != nil || !hit || claim2 != nil || cached != "ok-1" {
		t.Fatalf("duplicate Begin = (%v, %v, %v, %v), want hit ok-1", claim2, cached, hit, err)
	}
	if _, _, hit, err := d.Begin(context.Background(), "t1", "req-1", sig("payload-other")); !errors.Is(err, ErrSendRequestConflict) || hit {
		t.Fatalf("different payload same requestId = (hit=%v, err=%v), want ErrSendRequestConflict", hit, err)
	}

	// 3. 不同终端相同 requestId 相互隔离
	claimOther, _, hit, err := d.Begin(context.Background(), "t2", "req-1", sig("payload-other"))
	if err != nil || hit || claimOther == nil {
		t.Fatalf("other terminal should not collide: hit=%v err=%v", hit, err)
	}
	claimOther.Commit("ok-t2")

	// 4. 单终端容量上限淘汰最老条目（maxPerTerminal=2）
	c2, _, _, _ := d.Begin(context.Background(), "t1", "req-2", sig("p2"))
	c2.Commit("ok-2")
	c3, _, _, _ := d.Begin(context.Background(), "t1", "req-3", sig("p3"))
	c3.Commit("ok-3")
	c1Again, _, hit, err := d.Begin(context.Background(), "t1", "req-1", sig("payload-1"))
	if err != nil || hit || c1Again == nil {
		t.Fatalf("evicted req-1 should miss: hit=%v err=%v", hit, err)
	}
	c1Again.Abort()

	// 5. 全局终端桶容量淘汰最久未活跃终端（maxTerminals=2，当前 t1 最新、t2 较旧）
	now = now.Add(5 * time.Second)
	c3Check, _, hit, _ := d.Begin(context.Background(), "t1", "req-3", sig("p3"))
	if !hit || c3Check != nil {
		t.Fatalf("req-3 should still hit before TTL")
	}
	cT3, _, hit, err := d.Begin(context.Background(), "t3", "req-a", sig("pa"))
	if err != nil || hit || cT3 == nil {
		t.Fatalf("t3 Begin failed: hit=%v err=%v", hit, err)
	}
	cT3.Commit("ok-t3")
	cT2Again, _, hit, _ := d.Begin(context.Background(), "t2", "req-1", sig("payload-other"))
	if hit || cT2Again == nil {
		t.Fatalf("evicted terminal t2 should miss")
	}
	cT2Again.Abort()

	// 6. TTL 过期淘汰
	now = now.Add(61 * time.Second)
	cExpired, _, hit, err := d.Begin(context.Background(), "t1", "req-3", sig("p3"))
	if err != nil || hit || cExpired == nil {
		t.Fatalf("expired req-3 should miss: hit=%v err=%v", hit, err)
	}
	cExpired.Commit("ok-3-new")

	// 7. DropTerminal 立即清空指定终端缓存
	d.DropTerminal("t1")
	cDropped, _, hit, _ := d.Begin(context.Background(), "t1", "req-3", sig("p3"))
	if hit || cDropped == nil {
		t.Fatalf("dropped terminal should miss")
	}
	cDropped.Abort()
}

func TestSendDeduperConcurrentAndAbortRetry(t *testing.T) {
	d := NewSendDeduper(60*time.Second, 64, 64)
	sigA := SendPayloadDigest("same")
	sigB := SendPayloadDigest("different")
	var executes atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	const workers = 16
	var wg sync.WaitGroup
	hits := make([]bool, workers)
	vals := make([]any, workers)

	// 启动第一个执行者并阻塞在中途，随后 15 个并发同 requestId 到达，应只执行 1 次并共享结果。
	wg.Add(1)
	go func() {
		defer wg.Done()
		claim, cached, hit, err := d.Begin(context.Background(), "t1", "req-concurrent", sigA)
		if err != nil {
			t.Errorf("worker 0 err: %v", err)
			return
		}
		hits[0] = hit
		if hit {
			vals[0] = cached
			return
		}
		executes.Add(1)
		close(started)
		<-release
		claim.Commit("shared-result")
		vals[0] = "shared-result"
	}()
	<-started

	// 在途请求期间复用同 requestId 但不同载荷必须立即返回 ErrSendRequestConflict
	if _, _, hit, err := d.Begin(context.Background(), "t1", "req-concurrent", sigB); !errors.Is(err, ErrSendRequestConflict) || hit {
		t.Fatalf("inflight conflict = (hit=%v, err=%v), want ErrSendRequestConflict", hit, err)
	}

	for i := 1; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			claim, cached, hit, err := d.Begin(context.Background(), "t1", "req-concurrent", sigA)
			if err != nil {
				t.Errorf("worker %d err: %v", idx, err)
				return
			}
			if !hit || claim != nil {
				t.Errorf("worker %d expected dedup hit, got hit=%v claim=%v", idx, hit, claim)
				return
			}
			hits[idx] = true
			vals[idx] = cached
		}(i)
	}

	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := executes.Load(); got != 1 {
		t.Fatalf("executes = %d, want 1", got)
	}
	for i := 0; i < workers; i++ {
		if vals[i] != "shared-result" {
			t.Fatalf("worker %d val = %v, want shared-result", i, vals[i])
		}
	}

	// 测试首请求失败 Abort 后，并发等待者可正常接手重试并成功；且 ctx 取消可正常中断等待。
	claimFail, _, hit, err := d.Begin(context.Background(), "t1", "req-abort", sigA)
	if err != nil || hit || claimFail == nil {
		t.Fatalf("claimFail failed: %v %v %v", claimFail, hit, err)
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, _, err := d.Begin(cancelCtx, "t1", "req-abort", sigA); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled waiter err = %v, want DeadlineExceeded", err)
	}

	retryDone := make(chan string, 1)
	go func() {
		c, cached, hit, err := d.Begin(context.Background(), "t1", "req-abort", sigA)
		if err != nil {
			retryDone <- fmt.Sprintf("err:%v", err)
			return
		}
		if hit {
			retryDone <- fmt.Sprintf("hit:%v", cached)
			return
		}
		c.Commit("retry-ok")
		retryDone <- "committed"
	}()
	time.Sleep(15 * time.Millisecond)
	claimFail.Abort()
	if got := <-retryDone; got != "committed" {
		t.Fatalf("waiter after Abort = %q, want committed", got)
	}
}

// P1-2 回归守卫：终端在途请求执行期间发生 DropTerminal（关终端/重启换代），
// 旧请求事后 Commit 仍唤醒同批等待者，但绝不能把旧记录写回新桶污染新代次会话。
func TestSendDeduperDropTerminalRaceWithInflightCommit(t *testing.T) {
	d := NewSendDeduper(60*time.Second, 64, 64)
	sig := SendPayloadDigest("hello")

	claimOld, _, hit, err := d.Begin(context.Background(), "t1", "req-race", sig)
	if err != nil || hit || claimOld == nil {
		t.Fatalf("old Begin failed: %v %v %v", claimOld, hit, err)
	}
	waiterDone := make(chan any, 1)
	go func() {
		_, cached, hit, err := d.Begin(context.Background(), "t1", "req-race", sig)
		if err != nil || !hit {
			waiterDone <- fmt.Errorf("waiter got hit=%v err=%v", hit, err)
			return
		}
		waiterDone <- cached
	}()
	time.Sleep(15 * time.Millisecond)

	// 模拟终端重启换代期间触发 DropTerminal，随后旧请求完成 Commit
	d.DropTerminal("t1")
	claimOld.Commit("old-gen-result")

	// 同批旧等待者仍被正常唤醒拿到结果
	if got := <-waiterDone; got != "old-gen-result" {
		t.Fatalf("same-batch waiter = %v, want old-gen-result", got)
	}

	// 新代次会话复用同一个 requestId 必须未命中旧缓存，正常拿到执行权
	claimNew, _, hit, err := d.Begin(context.Background(), "t1", "req-race", sig)
	if err != nil || hit || claimNew == nil {
		t.Fatalf("new gen after DropTerminal + stale Commit = (claim=%v, hit=%v, err=%v), want miss", claimNew, hit, err)
	}
	claimNew.Commit("new-gen-result")

	// 验证新代次提交后正常工作且无残留
	_, cached, hit, err := d.Begin(context.Background(), "t1", "req-race", sig)
	if err != nil || !hit || cached != "new-gen-result" {
		t.Fatalf("new gen cached = (hit=%v, val=%v, err=%v), want new-gen-result", hit, cached, err)
	}
}
