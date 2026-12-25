package agent

import (
	"context"
	"errors"
	"fmt"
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
		{"hello codex", false, "hello codex"},
		{"line1\nline2", false, "line1\nline2"},
	} {
		if got := string(codex.EncodeText(tc.text, tc.bracketed)); got != tc.want {
			t.Errorf("codex.EncodeText(%q, %v) = %q, want %q", tc.text, tc.bracketed, got, tc.want)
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

	// 1. 空 requestId 完全旁路，向下兼容
	claim, cached, hit, err := d.Begin(context.Background(), "t1", "")
	if err != nil || hit || claim != nil || cached != nil {
		t.Fatalf("empty requestId = (%v, %v, %v, %v), want bypass", claim, cached, hit, err)
	}

	// 2. 首次执行并 Commit，重复 requestId 命中缓存且返回同一值
	claim, _, hit, err = d.Begin(context.Background(), "t1", "req-1")
	if err != nil || hit || claim == nil {
		t.Fatalf("first Begin failed: claim=%v hit=%v err=%v", claim, hit, err)
	}
	claim.Commit("ok-1")

	claim2, cached, hit, err := d.Begin(context.Background(), "t1", "req-1")
	if err != nil || !hit || claim2 != nil || cached != "ok-1" {
		t.Fatalf("duplicate Begin = (%v, %v, %v, %v), want hit ok-1", claim2, cached, hit, err)
	}

	// 3. 不同终端相同 requestId 相互隔离
	claimOther, _, hit, err := d.Begin(context.Background(), "t2", "req-1")
	if err != nil || hit || claimOther == nil {
		t.Fatalf("other terminal should not collide: hit=%v err=%v", hit, err)
	}
	claimOther.Commit("ok-t2")

	// 4. 单终端容量上限淘汰最老条目（maxPerTerminal=2）
	c2, _, _, _ := d.Begin(context.Background(), "t1", "req-2")
	c2.Commit("ok-2")
	c3, _, _, _ := d.Begin(context.Background(), "t1", "req-3")
	c3.Commit("ok-3")
	// req-1 已被淘汰，再次请求应重新执行
	c1Again, _, hit, err := d.Begin(context.Background(), "t1", "req-1")
	if err != nil || hit || c1Again == nil {
		t.Fatalf("evicted req-1 should miss: hit=%v err=%v", hit, err)
	}
	c1Again.Abort() // Abort 不污染缓存

	// 5. 全局终端桶容量淘汰最久未活跃终端（maxTerminals=2，当前 t1 最新、t2 较旧）
	now = now.Add(5 * time.Second)
	c3Check, _, hit, _ := d.Begin(context.Background(), "t1", "req-3")
	if !hit || c3Check != nil {
		t.Fatalf("req-3 should still hit before TTL")
	}
	cT3, _, hit, err := d.Begin(context.Background(), "t3", "req-a")
	if err != nil || hit || cT3 == nil {
		t.Fatalf("t3 Begin failed: hit=%v err=%v", hit, err)
	}
	cT3.Commit("ok-t3")
	// t2 应被淘汰
	cT2Again, _, hit, _ := d.Begin(context.Background(), "t2", "req-1")
	if hit || cT2Again == nil {
		t.Fatalf("evicted terminal t2 should miss")
	}
	cT2Again.Abort()

	// 6. TTL 过期淘汰
	now = now.Add(61 * time.Second)
	cExpired, _, hit, err := d.Begin(context.Background(), "t1", "req-3")
	if err != nil || hit || cExpired == nil {
		t.Fatalf("expired req-3 should miss: hit=%v err=%v", hit, err)
	}
	cExpired.Commit("ok-3-new")

	// 7. DropTerminal 立即清空指定终端缓存
	d.DropTerminal("t1")
	cDropped, _, hit, _ := d.Begin(context.Background(), "t1", "req-3")
	if hit || cDropped == nil {
		t.Fatalf("dropped terminal should miss")
	}
	cDropped.Abort()
}

func TestSendDeduperConcurrentAndAbortRetry(t *testing.T) {
	d := NewSendDeduper(60*time.Second, 64, 64)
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
		claim, cached, hit, err := d.Begin(context.Background(), "t1", "req-concurrent")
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

	for i := 1; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			claim, cached, hit, err := d.Begin(context.Background(), "t1", "req-concurrent")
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
	claimFail, _, hit, err := d.Begin(context.Background(), "t1", "req-abort")
	if err != nil || hit || claimFail == nil {
		t.Fatalf("claimFail failed: %v %v %v", claimFail, hit, err)
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, _, err := d.Begin(cancelCtx, "t1", "req-abort"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled waiter err = %v, want DeadlineExceeded", err)
	}

	retryDone := make(chan string, 1)
	go func() {
		c, cached, hit, err := d.Begin(context.Background(), "t1", "req-abort")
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
