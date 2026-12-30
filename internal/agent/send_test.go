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
	"unicode/utf8"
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
		// P2-1 守卫：嵌套 ESC[201~ 与 8-bit C1 CSI（\u009b / 孤立非法 \x9b）循环剥离至不动点
		{"a\x1b[201\x1b[201~~evil", true, "\x1b[200~aevil\x1b[201~"},
		{"a\u009b201~evil", true, "\x1b[200~a201~evil\x1b[201~"},
		{"a\x9b201~evil", true, "\x1b[200~a201~evil\x1b[201~"},
		{"a\x1b[201\u009b~evil", true, "\x1b[200~aevil\x1b[201~"},
		{"a\x1b[201\x9b~evil", true, "\x1b[200~aevil\x1b[201~"},
		// UTF-8 续字节 0x9B 守卫：不能破坏含 0x9B 续字节的合法中文、全角标点与 4 字节 emoji
		{"回填一下", true, "\x1b[200~回填一下\x1b[201~"},
		{"回填卡住了吧  你看下记录", true, "\x1b[200~回填卡住了吧  你看下记录\x1b[201~"},
		{"确认回填：原因定位；进度直接相关（图片/国家/团队/提供）🛁", true, "\x1b[200~确认回填：原因定位；进度直接相关（图片/国家/团队/提供）🛁\x1b[201~"},
		{"回填\u009b201~；因\x9b201~国\x1b[201\x9b~进", true, "\x1b[200~回填201~；因201~国进\x1b[201~"},
		{"hello codex", false, "hello codex"},
		{"line1\nline2", false, "line1\nline2"},
	} {
		got := string(codex.EncodeText(tc.text, tc.bracketed))
		if got != tc.want {
			t.Errorf("codex.EncodeText(%q, %v) = %q, want %q", tc.text, tc.bracketed, got, tc.want)
		}
		if utf8.ValidString(tc.text) && !utf8.ValidString(got) {
			t.Errorf("codex.EncodeText(%q, %v) corrupted valid UTF-8: %x", tc.text, tc.bracketed, []byte(got))
		}
		if tc.bracketed && strings.HasPrefix(got, "\x1b[200~") && strings.HasSuffix(got, "\x1b[201~") {
			inner := got[len("\x1b[200~") : len(got)-len("\x1b[201~")]
			if strings.Contains(inner, "\x1b") || strings.ContainsRune(inner, '\u009b') || hasStrayByte9B(inner) {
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

func hasStrayByte9B(s string) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 && s[i] == 0x9b {
			return true
		}
		i += size
	}
	return false
}

// 回归守卫：UTF-8 合法多字节字符的续字节经常包含 0x9B（CJK 常用区有 643 个字，含「回/因/进/直/目/相/图/国」及全角「；」），
// stripBracketedPasteEnd 必须按 UTF-8 rune 识别 U+009B 与孤立非法字节 0x9B，绝不能破坏合法中文或 emoji。
func TestStripBracketedPasteEndPreservesUTF8Continuation9B(t *testing.T) {
	p := SendPolicyFor("antigravity")
	checked := 0
	for cp := rune(0x4e00); cp <= 0x9fff; cp++ {
		s := string(cp)
		if strings.IndexByte(s, 0x9b) < 0 {
			continue
		}
		checked++
		in := s + "测试"
		got := string(p.EncodeText(in, true))
		want := "\x1b[200~" + in + "\x1b[201~"
		if got != want {
			t.Fatalf("EncodeText corrupted CJK U+%04X (%s): got %x, want %x", cp, s, []byte(got), []byte(want))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("EncodeText produced invalid UTF-8 for U+%04X (%s): %x", cp, s, []byte(got))
		}
	}
	if checked < 600 {
		t.Fatalf("expected >=600 CJK chars with 0x9b continuation byte, checked %d", checked)
	}

	// 覆盖全角标点与 4 字节 emoji，并混入真实 C1 CSI / 孤立非法 0x9B / 嵌套 ESC[201~ / 非 0x9B 截断非法 UTF-8
	mixed := "回填；原因\u009b201~进度\x9b201~🛁\x1b[201\x9b~\x1b[201\u009b~完成"
	want := "\x1b[200~回填；原因201~进度201~🛁完成\x1b[201~"
	got := string(p.EncodeText(mixed, true))
	if got != want {
		t.Fatalf("EncodeText(mixed) = %q, want %q", got, want)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("EncodeText(mixed) produced invalid UTF-8: %x", []byte(got))
	}

	// 任意上游截断引入的其他非法 UTF-8 字节也必须收敛为合法 UTF-8（U+FFFD），不得透传给 TUI 导致整段吞输入
	truncated := "前置\xe5\x9e后置\xff\x1b[201~继续"
	gotTrunc := string(p.EncodeText(truncated, true))
	wantTrunc := "\x1b[200~前置\uFFFD\uFFFD后置\uFFFD继续\x1b[201~"
	if gotTrunc != wantTrunc {
		t.Fatalf("EncodeText(truncated) = %q, want %q", gotTrunc, wantTrunc)
	}
	if !utf8.ValidString(gotTrunc) {
		t.Fatalf("EncodeText(truncated) produced invalid UTF-8: %x", []byte(gotTrunc))
	}

	// VT500 CSI 201~ 变体（前导零/子参数/DEL/NUL）必须清除所有 ESC，防止提前闭合括号粘贴
	for _, variant := range []string{
		"a\x1b[0201~evil",
		"a\x1b[201;~evil",
		"a\x1b[20\x7f1~evil",
		"a\x1b[20\x001~evil",
	} {
		gotVar := string(p.EncodeText(variant, true))
		inner := strings.TrimSuffix(strings.TrimPrefix(gotVar, "\x1b[200~"), "\x1b[201~")
		if strings.Contains(inner, "\x1b") {
			t.Fatalf("EncodeText(%q) leaked ESC inside paste body: %q", variant, inner)
		}
	}

	// 后台投递 EncodeNudgeText 不得把单行前导 ESC 当交互按键裸写，必须剥离 ESC 与非法 UTF-8 并包裹括号粘贴
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"\x1b[Z回填一下", "\x1b[200~[Z回填一下\x1b[201~"},
		{"\x1b[Z\x9b201~", "\x1b[200~[Z201~\x1b[201~"},
		{"\x1b", ""},
	} {
		gotNudge := string(p.EncodeNudgeText(tc.in, true))
		if gotNudge != tc.want {
			t.Fatalf("EncodeNudgeText(%q, true) = %q, want %q", tc.in, gotNudge, tc.want)
		}
		if gotNudge != "" && !utf8.ValidString(gotNudge) {
			t.Fatalf("EncodeNudgeText(%q, true) produced invalid UTF-8", tc.in)
		}
	}
}

func TestEncodeChatMessageSafety(t *testing.T) {
	p := SendPolicyFor("claude")

	// 非括号粘贴模式也必须清洗 ESC、0x9B 与非法 UTF-8，且保留合法中文续字节 0x9B（回、因、；）
	got, err := p.EncodeChatMessage("回填；原因\x1b[31m\u009b201~完成", false)
	if err != nil {
		t.Fatalf("single line non-bracketed failed: %v", err)
	}
	if want := "回填；原因[31m201~完成"; string(got) != want {
		t.Fatalf("EncodeChatMessage(single, false) = %q, want %q", string(got), want)
	}
	if !utf8.Valid(got) {
		t.Fatalf("EncodeChatMessage produced invalid UTF-8: %x", got)
	}

	// 非括号粘贴模式必须拒绝多行消息（包含 \n、\r\n 或孤立 \r）
	for _, multi := range []string{"line1\nline2", "line1\r\nline2", "line1\rline2"} {
		if _, err := p.EncodeChatMessage(multi, false); !errors.Is(err, ErrMultilineNoBracketedPaste) {
			t.Fatalf("EncodeChatMessage(%q, false) err = %v, want ErrMultilineNoBracketedPaste", multi, err)
		}
	}

	// 括号粘贴模式允许并规范化多行消息，且清洗嵌入的 ESC[201~ 与 ESC
	gotMulti, err := p.EncodeChatMessage("第一行\r\n第二行\x1b[201~\x1b[Z结束", true)
	if err != nil {
		t.Fatalf("multiline bracketed failed: %v", err)
	}
	if want := "\x1b[200~第一行\n第二行[Z结束\x1b[201~"; string(gotMulti) != want {
		t.Fatalf("EncodeChatMessage(multi, true) = %q, want %q", string(gotMulti), want)
	}
	if !utf8.Valid(gotMulti) {
		t.Fatalf("EncodeChatMessage(multi, true) produced invalid UTF-8: %x", gotMulti)
	}

	// 纯控制字符（含 C0 Ctrl+C / Ctrl+D / DEL）清洗后为空串，并保留合法 \t 与 \n
	for _, ctl := range []string{"\x1b", "\x03", "\x04", "\x7f", "\x1b\x03\x04"} {
		if gotEmpty, err := p.EncodeChatMessage(ctl, false); err != nil || len(gotEmpty) != 0 {
			t.Fatalf("EncodeChatMessage(%q, false) = (%q, %v), want empty nil", ctl, string(gotEmpty), err)
		}
	}
	if gotTab, err := p.EncodeChatMessage("a\t\x03b", false); err != nil || string(gotTab) != "a\tb" {
		t.Fatalf("EncodeChatMessage tab+C0 = (%q, %v), want a\\tb", string(gotTab), err)
	}
}

func TestSendPolicyStopKey(t *testing.T) {
	grok := SendPolicyFor("grok")
	if grok.StopKeyName() != "Ctrl-C" || string(grok.StopKeyBytes()) != "\x03" {
		t.Fatalf("grok stop key = (%q, %x), want (Ctrl-C, 03)", grok.StopKeyName(), grok.StopKeyBytes())
	}
	for _, name := range []string{"", "claude", "codex", "antigravity", "opencode"} {
		p := SendPolicyFor(name)
		if p.StopKeyName() != "Escape" || string(p.StopKeyBytes()) != "\x1b" {
			t.Fatalf("%q stop key = (%q, %x), want (Escape, 1b)", name, p.StopKeyName(), p.StopKeyBytes())
		}
	}
}
