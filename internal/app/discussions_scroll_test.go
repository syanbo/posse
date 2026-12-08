package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/rpc"
)

// scrollTester 是停在底部的 60 条消息、窗口 1200×800，返回指针放在消息区上的坐标。
func scrollTester(t *testing.T, extra ...map[string]rpc.Handler) (*app, *ui.Tester, float32, float32) {
	t.Helper()
	a, tt, _ := discTester(t, extra...)
	d := a.disc.d
	d.msgs = nil
	for i := 1; i <= 60; i++ {
		d.msgs = append(d.msgs, discMessage{ID: fmt.Sprintf("p%d", i), Seq: int64(i), Kind: "user", Body: fmt.Sprintf("scroll message %d", i), CreatedAt: time.Now()})
	}
	d.info.MsgSeq = 60
	d.more, d.moreAfter = true, false
	a.disc.panel, a.disc.quote, a.disc.targets = false, "", nil
	a.disc.stickBottom()
	tt.SetSize(1200, 800)
	for range 4 {
		tt.Frame()
	}
	s := &a.disc.d.scroll
	if s.MaxY <= 0 || s.Y != s.MaxY || !a.disc.d.follow {
		t.Fatalf("not at the bottom: Y=%v MaxY=%v follow=%v", s.Y, s.MaxY, a.disc.d.follow)
	}
	r, ok := tt.Find("scroll message 58")
	if !ok {
		t.Fatal("message not shown")
	}
	return a, tt, r.X + r.W/2, r.Y + r.H/2
}

// 新来一条消息（增量）。
func arrive(a *app, seq int64) {
	d := a.disc.d
	v := discView{Discussion: d.info, Delta: true, Live: map[string]string{},
		Messages: []discMessage{{ID: fmt.Sprintf("p%d", seq), Seq: seq, Kind: "user", Body: fmt.Sprintf("scroll message %d", seq), CreatedAt: time.Now()}}}
	v.Discussion.Rev, v.Discussion.MsgSeq = d.rev+1, seq
	a.applyDiscussions(&discPoll{view: &v, key: d.key, since: d.rev, gen: a.discGen()})
}

// 触控板、滚轮离开底部之后留在原处，新消息不把人拉走，给「N 条新消息」。
func TestDiscussionScrollLeavesBottom(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	s := &a.disc.d.scroll
	bottom := s.MaxY
	tt.Scroll(x, y, 0, -300)
	settle(tt)
	if s.Y > bottom-250 || a.disc.d.follow {
		t.Fatalf("trackpad scroll was pulled back: Y=%v of %v follow=%v", s.Y, bottom, a.disc.d.follow)
	}
	tt.Wheel(x, y, 0, -300)
	tt.Advance(time.Second)
	settle(tt)
	if s.Y > bottom-550 {
		t.Fatalf("wheel did not move further up: Y=%v", s.Y)
	}
	at := s.Y
	arrive(a, 61)
	settle(tt)
	if s.Y != at || a.disc.d.follow {
		t.Fatalf("new message moved the reader: Y=%v want %v follow=%v", s.Y, at, a.disc.d.follow)
	}
	if !tt.HasText("1 条新消息") {
		t.Fatalf("no new-message pill; texts %v", tt.Texts())
	}
	// 点胶囊回到底部，接着跟随
	if err := tt.Click("1 条新消息"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	settle(tt)
	if s.Y != s.MaxY || !a.disc.d.follow {
		t.Fatalf("pill did not return to the bottom: Y=%v MaxY=%v follow=%v", s.Y, s.MaxY, a.disc.d.follow)
	}
}

// 停在底部时第一下就是鼠标滚轮：滚轮分帧缓出，事件后的第一帧还没动多少（无头测试里一点没动），
// 那一帧照常跟随也不能把这一格滚轮清掉。
func TestDiscussionScrollWheelFromBottom(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	s := &a.disc.d.scroll
	bottom := s.MaxY
	tt.Wheel(x, y, 0, -300)
	tt.Advance(time.Second)
	settle(tt)
	if s.Y > bottom-250 || a.disc.d.follow {
		t.Fatalf("wheel from the bottom was swallowed: Y=%v of %v follow=%v", s.Y, bottom, a.disc.d.follow)
	}
}

// 触控板慢慢滚，每帧只动几像素，也能离开底部。
func TestDiscussionScrollSlowTrackpad(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	s := &a.disc.d.scroll
	bottom := s.MaxY
	for range 8 {
		tt.Scroll(x, y, 0, -3)
	}
	if s.Y != bottom-24 || a.disc.d.follow {
		t.Fatalf("slow trackpad was pulled back: Y=%v of %v follow=%v", s.Y, bottom, a.disc.d.follow)
	}
}

// 停在底部时新消息照常跟上。
func TestDiscussionScrollFollowsAtBottom(t *testing.T) {
	a, tt, _, _ := scrollTester(t)
	s := &a.disc.d.scroll
	old := s.MaxY
	arrive(a, 61)
	settle(tt)
	if s.MaxY <= old || s.Y != s.MaxY || !a.disc.d.follow {
		t.Fatalf("did not follow: Y=%v MaxY=%v (was %v) follow=%v", s.Y, s.MaxY, old, a.disc.d.follow)
	}
}

// 往上翻着时主动回到底部：发出消息、跳到最新、整页换上都回到底部并接着跟随。
func TestDiscussionScrollReturnsToBottom(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	up := func() {
		tt.Scroll(x, y, 0, -600)
		settle(tt)
		if a.disc.d.scroll.Y >= a.disc.d.scroll.MaxY-4 {
			t.Fatalf("could not scroll up: Y=%v MaxY=%v", a.disc.d.scroll.Y, a.disc.d.scroll.MaxY)
		}
	}
	up()
	a.disc.text = "hello"
	tt.Frame()
	if err := tt.Click("发送"); err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, cond func() bool) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: Y=%v MaxY=%v follow=%v", what, a.disc.d.scroll.Y, a.disc.d.scroll.MaxY, a.disc.d.follow)
	}
	waitFor("send returns to the bottom", func() bool { return !a.disc.sending && a.disc.d.scroll.Y == a.disc.d.scroll.MaxY && a.disc.d.follow })

	up()
	a.jumpLatest()
	settle(tt)
	if a.disc.d.scroll.Y != a.disc.d.scroll.MaxY || !a.disc.d.follow {
		t.Fatalf("jump to latest: Y=%v MaxY=%v", a.disc.d.scroll.Y, a.disc.d.scroll.MaxY)
	}

	up()
	full := discView{Discussion: a.disc.d.info, Messages: a.disc.d.msgs, More: true, Live: map[string]string{}}
	full.Discussion.Rev = a.disc.d.rev + 1
	a.applyDiscussions(&discPoll{view: &full, key: a.disc.d.key, gen: a.discGen()})
	settle(tt)
	if a.disc.d.scroll.Y != a.disc.d.scroll.MaxY || !a.disc.d.follow {
		t.Fatalf("full page did not return to the bottom: Y=%v MaxY=%v", a.disc.d.scroll.Y, a.disc.d.scroll.MaxY)
	}
}

// 滚到顶上点「加载更早的消息」：新的一页接在前面，原来最上面那条留在视野里，不跳到底部。
func TestDiscussionScrollLoadOlderKeepsAnchor(t *testing.T) {
	a, tt, x, y := scrollTester(t, map[string]rpc.Handler{"discussion.show": msgPages(200)})
	s := &a.disc.d.scroll
	// 消息 p1..p60 在 msgPages 里对应序号 1..60，把它们挪到 141..200 好往前翻
	for i := range a.disc.d.msgs {
		m := &a.disc.d.msgs[i]
		m.Seq += 140
		m.ID = fmt.Sprintf("m%d", m.Seq)
	}
	settle(tt)
	for range 20 {
		tt.Scroll(x, y, 0, -1000)
		tt.Frame()
	}
	settle(tt)
	if s.Y != 0 || a.disc.d.follow {
		t.Fatalf("not at the top: Y=%v follow=%v", s.Y, a.disc.d.follow)
	}
	if err := tt.Click("加载更早的消息"); err != nil {
		t.Fatalf("load older not reachable: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || a.disc.d.msgs[0].Seq == 141) {
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)
	if a.disc.d.msgs[0].Seq >= 141 {
		t.Fatalf("older page not loaded: first %d", a.disc.d.msgs[0].Seq)
	}
	if a.disc.d.follow || s.Y >= s.MaxY-4 {
		t.Fatalf("jumped to the bottom after loading older: Y=%v MaxY=%v", s.Y, s.MaxY)
	}
	r, ok := tt.Find("scroll message 1")
	if !ok || r.Y < 0 || r.Y > 800 {
		t.Fatalf("previous top message not kept in view: %+v %v", r, ok)
	}
}

// 悬停在他人回复和自己发的长气泡消息上时，悬浮操作条绝对定位，不能撑高行高或挤窄气泡，
// 吸底状态下消息位置与滚动偏移零变化，指针移到操作条按钮上不闪退。
func TestDiscussionHoverActionsNoLayoutJitter(t *testing.T) {
	a, tt, _ := discTester(t)
	d := a.disc.d
	d.msgs = nil
	now := time.Now()
	for i := 1; i <= 24; i++ {
		d.msgs = append(d.msgs, discMessage{
			ID: fmt.Sprintf("pad%d", i), Seq: int64(i), Kind: "reply",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Body: fmt.Sprintf("padding reply %d", i), CreatedAt: now,
		})
	}
	longOwn := "这是一条用于验证窄窗下悬停操作条不会挤压气泡导致重新折行和剧烈抖动的超长自己消息。" + strings.Repeat("继续补充一段细节说明，确保气泡占满八成最大宽度。", 4)
	d.msgs = append(d.msgs,
		discMessage{
			ID: "agent_reply", Seq: 25, Kind: "reply",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Body: "agent reply body anchor", CreatedAt: now,
		},
		discMessage{
			ID: "own_long", Seq: 26, Kind: "user",
			Target: "mb1", TargetName: "Claude 方案",
			Body: longOwn, CreatedAt: now,
		},
	)
	d.info.MsgSeq = 26
	d.more, d.moreAfter = false, false
	a.disc.panel = true
	a.disc.stickBottom()
	// 展开右侧详情栏，保持消息区较窄（约 500px），放大自己消息被挤窄的风险
	tt.SetSize(1100, 720)
	tt.Advance(500 * time.Millisecond)
	settle(tt)
	s := &d.scroll
	if s.MaxY <= 0 || !d.follow {
		t.Fatalf("expected scrollable bottom-following list: Y=%v MaxY=%v follow=%v", s.Y, s.MaxY, d.follow)
	}

	replyBefore, ok := tt.Find("agent reply body anchor")
	if !ok {
		t.Fatal("agent reply not visible")
	}
	ownBefore, ok := tt.Find(longOwn)
	if !ok {
		t.Fatal("long own message not visible")
	}
	scrollYBefore, maxYBefore := s.Y, s.MaxY

	// 1. 悬停在他人/Agent 消息（包含底边附近），重复出帧验证零跳动
	for _, pt := range [][2]float32{
		{replyBefore.X + 20, replyBefore.Y + replyBefore.H/2},
		{replyBefore.X + 20, replyBefore.Y + replyBefore.H - 1},
	} {
		tt.Move(pt[0], pt[1])
		for range 4 {
			tt.Frame()
		}
		if !tt.HasText("引用") {
			t.Fatalf("hover actions missing for agent reply at %v; reply=%+v own=%+v texts=%v", pt, replyBefore, ownBefore, tt.Texts())
		}
		replyAfter, _ := tt.Find("agent reply body anchor")
		ownAfter, _ := tt.Find(longOwn)
		if replyAfter != replyBefore || ownAfter != ownBefore || s.Y != scrollYBefore || s.MaxY != maxYBefore {
			t.Fatalf("layout shifted on agent reply hover: reply %+v->%+v own %+v->%+v scroll (%v,%v)->(%v,%v)",
				replyBefore, replyAfter, ownBefore, ownAfter, scrollYBefore, maxYBefore, s.Y, s.MaxY)
		}
	}
	// 指针移到悬浮操作条的「引用」按钮上，按钮不能闪退
	quoteRect, ok := tt.Find("引用")
	if !ok {
		t.Fatal("quote button missing")
	}
	tt.Move(quoteRect.X+quoteRect.W/2, quoteRect.Y+quoteRect.H/2)
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("引用") {
		t.Fatal("hover actions disappeared when moving pointer onto quote button")
	}

	// 2. 悬停在自己发的超长气泡消息上，气泡宽度/高度与滚动位置必须零变化
	tt.Move(ownBefore.X+ownBefore.W/2, ownBefore.Y+ownBefore.H/2)
	for range 4 {
		tt.Frame()
	}
	quoteRect, ok = tt.Find("引用")
	if !ok {
		t.Fatal("hover actions missing for own message")
	}
	ownAfter, _ := tt.Find(longOwn)
	replyAfter, _ := tt.Find("agent reply body anchor")
	if ownAfter != ownBefore || replyAfter != replyBefore || s.Y != scrollYBefore || s.MaxY != maxYBefore {
		t.Fatalf("layout shifted on own long message hover: own %+v->%+v reply %+v->%+v scroll (%v,%v)->(%v,%v)",
			ownBefore, ownAfter, replyBefore, replyAfter, scrollYBefore, maxYBefore, s.Y, s.MaxY)
	}
	// 移入自己消息的操作条并点击引用，验证交互正常
	if err := tt.Click("引用"); err != nil {
		t.Fatalf("click quote on own message: %v", err)
	}
	tt.Frame()
	if a.disc.quote != "own_long" {
		t.Fatalf("quote = %q, want own_long", a.disc.quote)
	}
}

// 长对话只构建视口附近的消息，不把几百条历史 Markdown 一次性全量挂载到 UI 树。
func TestDiscussionMessagesVirtualized(t *testing.T) {
	a, tt, _ := discTester(t)
	d := a.disc.d
	d.msgs = nil
	d.execs = map[string]discExec{}
	now := time.Now()
	for i := 1; i <= 300; i++ {
		id := fmt.Sprintf("v%d", i)
		d.msgs = append(d.msgs, discMessage{
			ID: id, Seq: int64(i), Kind: "reply",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Body:      fmt.Sprintf("## 第 %d 条\n\n这是第 %d 条虚拟列表验证消息。", i, i),
			CreatedAt: now,
		})
	}
	d.info.MsgSeq = 300
	d.more, d.moreAfter = false, false
	a.disc.panel = false
	a.disc.stickBottom()
	tt.SetSize(1200, 720)
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("这是第 300 条虚拟列表验证消息。") {
		t.Fatal("latest message not visible at bottom")
	}
	if tt.HasText("这是第 1 条虚拟列表验证消息。") {
		t.Fatal("far offscreen first message should not be built by virtualized list")
	}
	// 跳转到远处的第 1 条消息，虚拟列表应将其滚入视口
	a.discJump(d, "v1", 1)
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("这是第 1 条虚拟列表验证消息。") {
		t.Fatal("jumped first message not visible")
	}
	if tt.HasText("这是第 300 条虚拟列表验证消息。") {
		t.Fatal("far offscreen last message should be virtualized out after jump")
	}
	// 停在顶部短消息处时，底部新来一条很长的未测高 Markdown 回复，点击「1 条新消息」胶囊必须一步精确落底
	longTail := "## 长回复\n\n" + strings.Repeat("- 这是一条非常长的底部 Markdown 分析要点，确保远高于平均估算行高。\n", 40) + "\n底部终结锚点"
	v := discView{Discussion: d.info, Delta: true, Live: map[string]string{},
		Messages: []discMessage{{ID: "v301", Seq: 301, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Body: longTail, CreatedAt: now}}}
	v.Discussion.Rev, v.Discussion.MsgSeq = d.rev+1, 301
	a.applyDiscussions(&discPoll{view: &v, key: d.key, since: d.rev, gen: a.discGen()})
	settle(tt)
	if !tt.HasText("1 条新消息") {
		t.Fatalf("new-message pill missing after long reply arrived; texts=%v", tt.Texts())
	}
	if err := tt.Click("1 条新消息"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !d.follow || d.scroll.Y < d.scroll.MaxY-0.5 || !tt.HasText("底部终结锚点") || tt.HasText("1 条新消息") {
		t.Fatalf("new-message pill stopped halfway on tall unmeasured reply: Y=%v MaxY=%v follow=%v hasTail=%v hasPill=%v",
			d.scroll.Y, d.scroll.MaxY, d.follow, tt.HasText("底部终结锚点"), tt.HasText("1 条新消息"))
	}
}
