package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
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
	a.disc.panel, a.disc.quote = false, ""
	a.disc.stickBottom()
	a.markDirty()
	tt.Resize(1200, 800)
	for range 4 {
		tt.Frame()
	}
	s := a.disc.d.scrollState()
	if s.MaxY() <= 0 || s.Y() != s.MaxY() || !a.disc.d.follow {
		t.Fatalf("not at the bottom: Y=%v MaxY=%v follow=%v", s.Y(), s.MaxY(), a.disc.d.follow)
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
	s := a.disc.d.scrollState()
	bottom := s.MaxY()
	tt.Scroll(ui.Point{X: x, Y: y}, 0, -300)
	settle(tt)
	if s.Y() > bottom-250 || a.disc.d.follow {
		t.Fatalf("trackpad scroll was pulled back: Y=%v of %v follow=%v", s.Y(), bottom, a.disc.d.follow)
	}
	tt.Wheel(ui.Point{X: x, Y: y}, 0, -300, false, 0)
	tt.Advance(time.Second)
	settle(tt)
	if s.Y() > bottom-550 {
		t.Fatalf("wheel did not move further up: Y=%v", s.Y())
	}
	at := s.Y()
	arrive(a, 61)
	settle(tt)
	if s.Y() != at || a.disc.d.follow {
		t.Fatalf("new message moved the reader: Y=%v want %v follow=%v", s.Y(), at, a.disc.d.follow)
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
	if s.Y() != s.MaxY() || !a.disc.d.follow {
		t.Fatalf("pill did not return to the bottom: Y=%v MaxY=%v follow=%v", s.Y(), s.MaxY(), a.disc.d.follow)
	}
}

// 停在底部时第一下就是鼠标滚轮：滚轮分帧缓出，事件后的第一帧还没动多少（无头测试里一点没动），
// 那一帧照常跟随也不能把这一格滚轮清掉。
func TestDiscussionScrollWheelFromBottom(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	s := a.disc.d.scrollState()
	bottom := s.MaxY()
	tt.Wheel(ui.Point{X: x, Y: y}, 0, -300, false, 0)
	tt.Advance(time.Second)
	settle(tt)
	if s.Y() > bottom-250 || a.disc.d.follow {
		t.Fatalf("wheel from the bottom was swallowed: Y=%v of %v follow=%v", s.Y(), bottom, a.disc.d.follow)
	}
}

// 触控板慢慢滚，每帧只动几像素，也能离开底部。
func TestDiscussionScrollSlowTrackpad(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	s := a.disc.d.scrollState()
	bottom := s.MaxY()
	for range 8 {
		tt.Scroll(ui.Point{X: x, Y: y}, 0, -3)
	}
	if s.Y() != bottom-24 || a.disc.d.follow {
		t.Fatalf("slow trackpad was pulled back: Y=%v of %v follow=%v", s.Y(), bottom, a.disc.d.follow)
	}
}

// 停在底部时新消息照常跟上。
func TestDiscussionScrollFollowsAtBottom(t *testing.T) {
	a, tt, _, _ := scrollTester(t)
	s := a.disc.d.scrollState()
	old := s.MaxY()
	arrive(a, 61)
	settle(tt)
	if s.MaxY() <= old || s.Y() != s.MaxY() || !a.disc.d.follow {
		t.Fatalf("did not follow: Y=%v MaxY=%v (was %v) follow=%v", s.Y(), s.MaxY(), old, a.disc.d.follow)
	}
}

// 往上翻着时主动回到底部：发出消息、跳到最新、整页换上都回到底部并接着跟随。
func TestDiscussionScrollReturnsToBottom(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	up := func() {
		tt.Scroll(ui.Point{X: x, Y: y}, 0, -600)
		settle(tt)
		s := a.disc.d.scrollState()
		if s.Y() >= s.MaxY()-4 {
			t.Fatalf("could not scroll up: Y=%v MaxY=%v", s.Y(), s.MaxY())
		}
	}
	up()
	a.disc.text = "hello"
	a.markDirty()
	tt.Frame()
	if err := tt.Click("发送"); err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, cond func() bool) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			tt.Frame()
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		s := a.disc.d.scrollState()
		t.Fatalf("%s: Y=%v MaxY=%v follow=%v", what, s.Y(), s.MaxY(), a.disc.d.follow)
	}
	waitFor("send returns to the bottom", func() bool {
		s := a.disc.d.scrollState()
		return !a.disc.sending && s.Y() == s.MaxY() && a.disc.d.follow
	})

	up()
	a.jumpLatest()
	settle(tt)
	if s := a.disc.d.scrollState(); s.Y() != s.MaxY() || !a.disc.d.follow {
		t.Fatalf("jump to latest: Y=%v MaxY=%v", s.Y(), s.MaxY())
	}

	up()
	full := discView{Discussion: a.disc.d.info, Messages: a.disc.d.msgs, More: true, Live: map[string]string{}}
	full.Discussion.Rev = a.disc.d.rev + 1
	a.applyDiscussions(&discPoll{view: &full, key: a.disc.d.key, gen: a.discGen()})
	settle(tt)
	if s := a.disc.d.scrollState(); s.Y() != s.MaxY() || !a.disc.d.follow {
		t.Fatalf("full page did not return to the bottom: Y=%v MaxY=%v", s.Y(), s.MaxY())
	}
}

// 向上滚动逼近顶部时自动预加载更早一页：新的一页无缝前插，原来视野内的消息不跳底也不重建。
func TestDiscussionScrollLoadOlderKeepsAnchor(t *testing.T) {
	a, tt, x, y := scrollTester(t, map[string]rpc.Handler{"discussion.show": msgPages(200)})
	s := a.disc.d.scrollState()
	// 消息 p1..p60 在 msgPages 里对应序号 1..60，把它们挪到 141..200 好往前翻
	for i := range a.disc.d.msgs {
		m := &a.disc.d.msgs[i]
		m.Seq += 140
		m.ID = fmt.Sprintf("m%d", m.Seq)
	}
	a.markDirty()
	settle(tt)
	// 持续上滚逼近顶部，自动预加载应无缝触发，无需手动点击「加载更早的消息」
	for range 20 {
		tt.Scroll(ui.Point{X: x, Y: y}, 0, -600)
		tt.Frame()
		a.runPending()
		if a.disc.older || a.disc.d.msgs[0].Seq < 141 {
			break
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || a.disc.d.msgs[0].Seq == 141) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)
	if a.disc.d.msgs[0].Seq >= 141 {
		t.Fatalf("older page not auto-loaded on upward scroll: first %d", a.disc.d.msgs[0].Seq)
	}
	if a.disc.d.follow || s.Y() >= s.MaxY()-4 {
		t.Fatalf("jumped to the bottom after loading older: Y=%v MaxY=%v", s.Y(), s.MaxY())
	}
	if s.Y() <= 0 {
		t.Fatalf("expected non-zero shifted Y keeping viewport anchor after prepend, got Y=%v", s.Y())
	}
}

// 悬停在他人回复和自己发的长气泡消息上时，不再弹出悬浮操作条（引用与标关键统一收进右键菜单），
// 吸底状态下消息位置与滚动偏移零变化。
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
	a.markDirty()
	// 展开右侧详情栏，保持消息区较窄（约 500px），放大自己消息被挤窄的风险
	tt.Resize(1100, 720)
	tt.Advance(500 * time.Millisecond)
	settle(tt)
	s := d.scrollState()
	if s.MaxY() <= 0 || !d.follow {
		t.Fatalf("expected scrollable bottom-following list: Y=%v MaxY=%v follow=%v", s.Y(), s.MaxY(), d.follow)
	}

	replyBefore, ok := tt.Find("agent reply body anchor")
	if !ok {
		t.Fatal("agent reply not visible")
	}
	ownBefore, ok := tt.Find(longOwn)
	if !ok {
		t.Fatal("long own message not visible")
	}
	scrollYBefore, maxYBefore := s.Y(), s.MaxY()

	// 1. 悬停在他人/Agent 消息（包含底边附近）：在固定高度预留位原位显示悬停图标栏且布局零跳动
	for _, pt := range [][2]float32{
		{replyBefore.X + 20, replyBefore.Y + replyBefore.H/2},
		{replyBefore.X + 20, replyBefore.Y + replyBefore.H - 1},
	} {
		tt.MoveTo(ui.Point{X: pt[0], Y: pt[1]})
		for range 4 {
			tt.Frame()
		}
		if !tt.HasText("引用") {
			t.Fatalf("expected fixed-height hover action bar for agent reply at %v", pt)
		}
		replyAfter, _ := tt.Find("agent reply body anchor")
		ownAfter, _ := tt.Find(longOwn)
		if replyAfter != replyBefore || ownAfter != ownBefore || s.Y() != scrollYBefore || s.MaxY() != maxYBefore {
			t.Fatalf("layout shifted on agent reply hover: reply %+v->%+v own %+v->%+v scroll (%v,%v)->(%v,%v)",
				replyBefore, replyAfter, ownBefore, ownAfter, scrollYBefore, maxYBefore, s.Y(), s.MaxY())
		}
	}

	// 2. 悬停在自己发的超长气泡消息上：原位显示悬停图标栏且气泡宽度/高度与滚动位置零变化
	tt.MoveTo(ownBefore.Center())
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("引用") {
		t.Fatal("expected fixed-height hover action bar for own message")
	}
	ownAfter, _ := tt.Find(longOwn)
	replyAfter, _ := tt.Find("agent reply body anchor")
	if ownAfter != ownBefore || replyAfter != replyBefore || s.Y() != scrollYBefore || s.MaxY() != maxYBefore {
		t.Fatalf("layout shifted on own long message hover: own %+v->%+v reply %+v->%+v scroll (%v,%v)->(%v,%v)",
			ownBefore, ownAfter, replyBefore, replyAfter, scrollYBefore, maxYBefore, s.Y(), s.MaxY())
	}

	// 3. 移出消息区域后悬停图标栏收起且布局依然零跳动
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	for range 4 {
		tt.Frame()
	}
	if tt.HasText("引用") {
		t.Fatal("expected hover action bar hidden after pointer leaves")
	}
	ownAfter, _ = tt.Find(longOwn)
	replyAfter, _ = tt.Find("agent reply body anchor")
	if ownAfter != ownBefore || replyAfter != replyBefore || s.Y() != scrollYBefore || s.MaxY() != maxYBefore {
		t.Fatalf("layout shifted after leaving hover: own %+v->%+v reply %+v->%+v scroll (%v,%v)->(%v,%v)",
			ownBefore, ownAfter, replyBefore, replyAfter, scrollYBefore, maxYBefore, s.Y(), s.MaxY())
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
	a.markDirty()
	tt.Resize(1200, 720)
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
	s := d.scrollState()
	if !d.follow || s.Y() < s.MaxY()-0.5 || !tt.HasText("底部终结锚点") || tt.HasText("1 条新消息") {
		t.Fatalf("new-message pill stopped halfway on tall unmeasured reply: Y=%v MaxY=%v follow=%v hasTail=%v hasPill=%v",
			s.Y(), s.MaxY(), d.follow, tt.HasText("底部终结锚点"), tt.HasText("1 条新消息"))
	}
}

// TestDiscussionAutoPreloadOlderNewerAndRetry 验证讨论流三项增强：
// 1. 向上滚动预加载失败时浮出「重试」胶囊并遵守退避，不反复刷请求；手动点击「重试」立刻清退避并成功前插；
// 2. 处于历史窗口（moreAfter=true）时，向下滚动逼近末尾经 NearEnd/EndReached 自动加载更新的一页。
func TestDiscussionAutoPreloadOlderNewerAndRetry(t *testing.T) {
	prevBackoff := chatOlderFailBackoff
	chatOlderFailBackoff = 5 * time.Second
	t.Cleanup(func() { chatOlderFailBackoff = prevBackoff })

	var olderCalls, newerCalls atomic.Int32
	var failOlder atomic.Bool
	failOlder.Store(true)

	handler := func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		v := discView{
			Discussion: discSummary{Key: p["discussion"].(string), Status: "active"},
			Live:       map[string]string{},
		}
		if b, ok := p["before"].(float64); ok && b > 0 {
			olderCalls.Add(1)
			if failOlder.Load() {
				return nil, errors.New("boom older")
			}
			before := int64(b)
			from := max(int64(1), before-20)
			for i := from; i < before; i++ {
				v.Messages = append(v.Messages, discMessage{
					ID: fmt.Sprintf("m%d", i), Seq: i, Kind: "user",
					Body: fmt.Sprintf("older msg %d", i), CreatedAt: time.Now(),
				})
			}
			v.More = from > 1
			return v, nil
		}
		if af, ok := p["after"].(float64); ok && af > 0 {
			newerCalls.Add(1)
			after := int64(af)
			for i := after + 1; i <= after+10; i++ {
				v.Messages = append(v.Messages, discMessage{
					ID: fmt.Sprintf("m%d", i), Seq: i, Kind: "user",
					Body: fmt.Sprintf("newer msg %d", i), CreatedAt: time.Now(),
				})
			}
			v.MoreAfter = false
			return v, nil
		}
		return v, nil
	}

	a, tt, x, y := scrollTester(t, map[string]rpc.Handler{"discussion.show": handler})
	d := a.disc.d
	for i := range d.msgs {
		m := &d.msgs[i]
		m.Seq += 100
		m.ID = fmt.Sprintf("m%d", m.Seq)
		m.Body = fmt.Sprintf("mid msg %d", m.Seq)
	}
	d.info.MsgSeq = 170
	d.more, d.moreAfter = true, true
	a.markDirty()
	settle(tt)

	// 1. 向上滚动触发自动预加载并遭遇失败：展示「重试」胶囊，且退避期内再滚不重复发 RPC
	for range 20 {
		tt.Scroll(ui.Point{X: x, Y: y}, 0, -600)
		tt.Frame()
		a.runPending()
		if olderCalls.Load() > 0 && !a.disc.older {
			break
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || olderCalls.Load() == 0) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)
	if olderCalls.Load() != 1 {
		t.Fatalf("expected 1 failed auto loadOlder call, got %d", olderCalls.Load())
	}
	if !tt.HasText(L().CommonRetry()) {
		t.Fatalf("expected floating Retry pill after loadOlder failure; texts=%v", tt.Texts())
	}
	// 退避期内再次上滚不应重发
	tt.Scroll(ui.Point{X: x, Y: y}, 0, -200)
	settle(tt)
	if olderCalls.Load() != 1 {
		t.Fatalf("expected backoff to suppress auto retry, got %d calls", olderCalls.Load())
	}
	// 手动点击「重试」立刻清退避并成功加载旧页
	failOlder.Store(false)
	if err := tt.Click(L().CommonRetry()); err != nil {
		t.Fatalf("click Retry pill: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || d.msgs[0].Seq >= 101) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)
	if olderCalls.Load() != 2 || d.msgs[0].Seq != 81 {
		t.Fatalf("manual Retry did not load older page: calls=%d firstSeq=%d", olderCalls.Load(), d.msgs[0].Seq)
	}

	// 2. 跳到列表近底后向下滚，触发 NearEnd/EndReached 自动加载 newer 页
	d.holdPlace()
	d.listEl.HoldPlace()
	d.listEl.ScrollTo(len(d.msgs)-10, style.Start)
	settle(tt)
	for range 12 {
		tt.Scroll(ui.Point{X: x, Y: y}, 0, 400)
		tt.Frame()
		a.runPending()
		if newerCalls.Load() > 0 && !a.disc.older {
			break
		}
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || d.moreAfter) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)
	if newerCalls.Load() == 0 || d.moreAfter || d.msgs[len(d.msgs)-1].Seq != 170 {
		t.Fatalf("downward scroll did not auto-load newer page: calls=%d moreAfter=%v lastSeq=%d",
			newerCalls.Load(), d.moreAfter, d.msgs[len(d.msgs)-1].Seq)
	}
}
