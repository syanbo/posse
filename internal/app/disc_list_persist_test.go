package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/rpc"
)

// TestDiscListPersistsAcrossLoadOlderAndPreparsesMarkdown 验证：
// 1. loadOlder 开始（b.older=true）与返回追加旧页后，d.listEl 始终为同一指针实例（不销毁重建）；
// 2. b.older 翻转时仅刷新分页按钮文案，已挂载历史行零重造；
// 3. loadOlder 返回前插 50 条旧消息后，原视口内已挂载行零重造，HoldPlace + reveal 保持视口锚点不跳底；
// 4. loadPage 后台 goroutine 已为新页 Markdown 消息预填 d.md/d.mdBody。
func TestDiscListPersistsAcrossLoadOlderAndPreparsesMarkdown(t *testing.T) {
	release := make(chan struct{})
	olderHandler := func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		before := int64(p["before"].(float64))
		<-release
		from := max(int64(1), before-discPage)
		v := discView{
			Discussion: discSummary{Key: p["discussion"].(string), Status: "active"},
			More:       from > 1,
			Live:       map[string]string{},
		}
		for i := from; i < before; i++ {
			if i%2 == 0 {
				v.Messages = append(v.Messages, discMessage{
					ID: fmt.Sprintf("m%d", i), Seq: i, Kind: "reply",
					AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
					Body:      fmt.Sprintf("## 历史报告 %d\n\n| 指标 | 数值 |\n| --- | --- |\n| 耗时 | `%dms` |\n", i, i),
					CreatedAt: time.Now(),
				})
			} else {
				v.Messages = append(v.Messages, discMessage{
					ID: fmt.Sprintf("m%d", i), Seq: i, Kind: "user",
					Body:      fmt.Sprintf("history prompt %d", i),
					CreatedAt: time.Now(),
				})
			}
		}
		return v, nil
	}

	a, tt, x, y := scrollTester(t, map[string]rpc.Handler{"discussion.show": olderHandler})
	d := a.disc.d
	for i := range d.msgs {
		m := &d.msgs[i]
		m.Seq += 140
		m.ID = fmt.Sprintf("m%d", m.Seq)
		m.Body = fmt.Sprintf("anchor message %d", m.Seq)
	}
	d.info.MsgSeq = 200
	a.markDirty()
	settle(tt)

	// 滚到顶部露出「加载更早的消息」与原首条消息 m141
	for range 20 {
		tt.Scroll(ui.Point{X: x, Y: y}, 0, -1000)
		tt.Frame()
	}
	settle(tt)
	s := d.scrollState()
	if s.Y() != 0 || d.follow {
		t.Fatalf("expected at top before loadOlder: Y=%v follow=%v", s.Y(), d.follow)
	}
	origList := d.listEl
	if origList == nil || !origList.Valid() {
		t.Fatal("expected mounted listEl before loadOlder")
	}

	built := map[string]int{}
	a.disc.onDiscRowBuild = func(key string) { built[key]++ }
	defer func() { a.disc.onDiscRowBuild = nil }()

	// 1. 点击「加载更早的消息」：b.older 翻为 true，列表实例不变，按钮切为「加载中…」，零消息行重造
	if err := tt.Click(L().DiscLoadOlder()); err != nil {
		t.Fatalf("click load older: %v", err)
	}
	tt.Frame()
	if !a.disc.older {
		t.Fatal("expected b.older=true while loadOlder in flight")
	}
	if d.listEl != origList {
		t.Fatal("listEl was destroyed and recreated when b.older flipped to true")
	}
	if !tt.HasText(L().CommonLoading()) {
		t.Fatalf("expected loading button text while b.older=true; texts=%v", tt.Texts())
	}
	if len(built) != 0 {
		t.Fatalf("expected 0 row rebuilds when b.older flipped to true, got %v", built)
	}

	// 2. 放行后台分页响应：追加 m91..m140
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || d.msgs[0].Seq == 141) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)

	if d.msgs[0].Seq != 91 {
		t.Fatalf("expected first seq=91 after loadOlder, got %d", d.msgs[0].Seq)
	}
	if d.listEl != origList {
		t.Fatal("listEl was destroyed and recreated after loadOlder returned")
	}
	// 原先已在视口内的 m141..m145 不应被重造
	for seq := 141; seq <= 145; seq++ {
		k := fmt.Sprintf("m%d", seq)
		if built[k] > 0 {
			t.Fatalf("already-mounted row %s was rebuilt %d times on loadOlder (all built=%v)", k, built[k], built)
		}
	}
	// 视口锚点留在原首条消息 m141，绝不跳回底部
	if d.follow || s.Y() >= s.MaxY()-4 {
		t.Fatalf("loadOlder broke HoldPlace anchor: Y=%v MaxY=%v follow=%v", s.Y(), s.MaxY(), d.follow)
	}
	if r, ok := tt.Find("anchor message 141"); !ok || r.Y < 0 || r.Y > 800 {
		t.Fatalf("previous top message m141 not kept in viewport: ok=%v rect=%+v", ok, r)
	}
	// 后台预解析 Markdown 已写入 d.md / d.mdBody（含尚未滚入视口的 m92）
	if blocks := d.md["m92"]; len(blocks) == 0 || d.mdBody["m92"] == "" {
		t.Fatalf("expected background pre-parsed markdown for offscreen older reply m92, got len=%d body=%q", len(blocks), d.mdBody["m92"])
	}
}

// TestDiscListPersistsAcrossAppendFollowQuoteAndFlash 验证：
// 新消息到达（吸底态与离底态）、脱离吸底（d.follow 翻转）、b.quote 变更、b.flash 高亮与过期均不销毁重建 d.listEl，
// 且未变动的历史行零重造。
func TestDiscListPersistsAcrossAppendFollowQuoteAndFlash(t *testing.T) {
	a, tt, x, y := scrollTester(t)
	d := a.disc.d
	origList := d.listEl
	if origList == nil || !origList.Valid() {
		t.Fatal("expected mounted listEl")
	}

	built := map[string]int{}
	a.disc.onDiscRowBuild = func(key string) { built[key]++ }
	defer func() { a.disc.onDiscRowBuild = nil }()

	// 1. 吸底态到达新消息 p61：不重建 listEl，已挂载行 p58..p60 不重造，仅新行 p61 构建一次且继续吸底
	arrive(a, 61)
	settle(tt)
	if d.listEl != origList {
		t.Fatal("listEl recreated on follow-bottom append")
	}
	if !d.follow || d.scrollState().Y() != d.scrollState().MaxY() {
		t.Fatalf("expected stay at bottom after append: Y=%v MaxY=%v follow=%v", d.scrollState().Y(), d.scrollState().MaxY(), d.follow)
	}
	if built["p61"] != 1 {
		t.Fatalf("expected new row p61 built once, got %d (built=%v)", built["p61"], built)
	}
	for _, oldKey := range []string{"p58", "p59", "p60"} {
		if built[oldKey] > 0 {
			t.Fatalf("existing row %s rebuilt on append: %d", oldKey, built[oldKey])
		}
	}

	// 2. b.quote 变更（右键引用）与 b.flash 变更/过期：零 listEl 重建、零行重造
	clear(built)
	a.disc.quote = "p60"
	a.markDiscDirty()
	tt.Frame()
	if d.listEl != origList {
		t.Fatal("listEl recreated when b.quote changed")
	}
	if len(built) != 0 {
		t.Fatalf("expected 0 row rebuilds when b.quote changed, got %v", built)
	}

	a.disc.flash = "p60"
	a.disc.flashAt = time.Now()
	a.markDiscDirty()
	tt.Frame()
	if d.listEl != origList {
		t.Fatal("listEl recreated when b.flash activated")
	}
	if len(built) != 0 {
		t.Fatalf("expected 0 row rebuilds when b.flash activated, got %v", built)
	}
	a.disc.flashAt = time.Now().Add(-3 * time.Second)
	a.markDiscDirty()
	tt.Frame()
	if a.disc.flash != "" {
		t.Fatalf("expected expired b.flash cleared, got %q", a.disc.flash)
	}
	if d.listEl != origList {
		t.Fatal("listEl recreated when b.flash expired")
	}
	if len(built) != 0 {
		t.Fatalf("expected 0 row rebuilds when b.flash expired, got %v", built)
	}

	// 3. 上滚脱离吸底（d.follow 翻为 false）再到达新消息 p62：listEl 不重建、不拉回底部、浮出新消息胶囊
	tt.Scroll(ui.Point{X: x, Y: y}, 0, -400)
	settle(tt)
	if d.follow {
		t.Fatal("expected d.follow=false after scrolling up")
	}
	if d.listEl != origList {
		t.Fatal("listEl recreated when d.follow flipped to false")
	}
	clear(built)
	atY := d.scrollState().Y()
	arrive(a, 62)
	settle(tt)
	if d.listEl != origList {
		t.Fatal("listEl recreated on off-bottom append")
	}
	if d.follow || d.scrollState().Y() != atY {
		t.Fatalf("off-bottom reader was moved on new message: Y=%v want %v follow=%v", d.scrollState().Y(), atY, d.follow)
	}
	if !tt.HasText("1 条新消息") {
		t.Fatalf("expected new-message pill; texts=%v", tt.Texts())
	}
	if len(built) != 0 {
		t.Fatalf("expected 0 visible row rebuilds on offscreen bottom append, got %v", built)
	}
}

// TestDiscListRevealAutoExpandFilterEmptyAndRoomIsolation 验证：
// 1. reveal 跳转自动展开折叠在 chatter_group 里的目标消息并滚入视口，同时 listEl 保持同一实例；
// 2. 筛选切空（0 条）再切回非空正常切换空态与列表；
// 3. 切群聊（roomKey 变更）隔离各自 listEl 与滚动位置。
func TestDiscListRevealAutoExpandFilterEmptyAndRoomIsolation(t *testing.T) {
	a, tt, _ := discTester(t)
	d := a.disc.d
	d.info.Lark = true
	d.info.LarkSyncChatter = true
	now := time.Now()
	d.msgs = []discMessage{
		{ID: "c1", Seq: 1, Kind: "user", AuthorID: "lark:u1", AuthorName: "张三", Body: "[Feishu from=张三]\n旁听第一条", CreatedAt: now},
		{ID: "c2", Seq: 2, Kind: "user", AuthorID: "lark:u2", AuthorName: "李四", Body: "[Feishu from=李四]\n旁听目标消息", CreatedAt: now},
		{ID: "s1", Seq: 3, Kind: "user", AuthorID: "lark:u3", AuthorName: "王五", Target: "mb1", TargetName: "Claude 方案", Execution: "xs1", Body: "[Feishu from=王五]\n静默目标消息", CreatedAt: now},
		{ID: "s1r", Seq: 4, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "xs1", Body: "NO_REPLY", CreatedAt: now},
	}
	for i := 5; i <= 40; i++ {
		d.msgs = append(d.msgs, discMessage{
			ID: fmt.Sprintf("u%d", i), Seq: int64(i), Kind: "user",
			Body: fmt.Sprintf("普通消息 %d", i), CreatedAt: now,
		})
	}
	d.execs = map[string]discExec{
		"xs1": {ID: "xs1", Member: "mb1", Message: "s1", State: "done", Reply: "s1r", CreatedAt: now},
	}
	d.info.MsgSeq = 40
	d.more, d.moreAfter = false, false
	a.disc.chatterExpanded = nil
	a.disc.stickBottom()
	a.markDirty()
	tt.Resize(1200, 720)
	settle(tt)

	origList := d.listEl
	if origList == nil || !origList.Valid() {
		t.Fatal("expected mounted listEl")
	}

	// 1. 跳转到折叠在 chatter-c1 胶囊内的 c2：自动展开分组并滚入视口，listEl 不重建
	a.discJump(d, "c2", 2)
	settle(tt)
	if d.listEl != origList {
		t.Fatal("listEl recreated during reveal auto-expand jump")
	}
	if !a.disc.chatterExpanded["chatter-c1"] {
		t.Fatal("expected chatter-c1 auto-expanded for reveal target c2")
	}
	if !tt.HasText("旁听目标消息") {
		t.Fatalf("reveal target c2 not scrolled into view; texts=%v", tt.Texts())
	}

	// 1b. 跳转到折叠在 silent-s1 胶囊内的 s1：自动展开静默分组并滚入视口，listEl 不重建
	a.discJump(d, "s1", 3)
	settle(tt)
	if d.listEl != origList {
		t.Fatal("listEl recreated during silent_group reveal auto-expand jump")
	}
	if !a.disc.chatterExpanded["silent-s1"] {
		t.Fatal("expected silent-s1 auto-expanded for reveal target s1")
	}
	if !tt.HasText("静默目标消息") {
		t.Fatalf("reveal target s1 not scrolled into view; texts=%v", tt.Texts())
	}

	// 2. 切到「关键」筛选（无关键消息 -> 空态），再切回「全部」（恢复非空列表）
	if a.disc.filter == nil {
		a.disc.filter = map[string]string{}
	}
	a.disc.filter[d.key] = "starred"
	a.disc.uiRev++
	a.markDiscDirty()
	settle(tt)
	if d.listEl != nil {
		t.Fatal("expected nil listEl in empty filtered state")
	}
	if !tt.HasText(L().DiscFilterEmpty()) {
		t.Fatalf("expected empty filter hint %q; texts=%v", L().DiscFilterEmpty(), tt.Texts())
	}

	delete(a.disc.filter, d.key)
	a.disc.uiRev++
	a.markDiscDirty()
	settle(tt)
	if d.listEl == nil || !d.listEl.Valid() {
		t.Fatal("expected listEl restored after clearing empty filter")
	}
	if !tt.HasText("旁听目标消息") && !tt.HasText("普通消息 40") {
		t.Fatalf("expected messages visible after clearing filter; texts=%v", tt.Texts())
	}

	// 3. 切到第二个群聊 fp/d_2 再切回 fp/d_1：两房间列表实例与滚动状态互相隔离
	room1 := d.key
	room1List := d.listEl
	d2 := &discDetail{
		key:  "fp/d_2",
		info: a.disc.list[1],
		msgs: []discMessage{
			{ID: "r2m1", Seq: 1, Kind: "user", Body: "第二群聊专属消息", CreatedAt: now},
		},
		execs:  map[string]discExec{},
		md:     map[string][]mdBlock{},
		follow: true,
	}
	if a.disc.details == nil {
		a.disc.details = map[string]*discDetail{}
	}
	a.disc.details[room1] = d
	a.disc.details["fp/d_2"] = d2

	a.openDiscTab("fp/d_2")
	settle(tt)
	if !tt.HasText("第二群聊专属消息") {
		t.Fatalf("expected room 2 content after switch; texts=%v", tt.Texts())
	}
	if d2.listEl == nil || !d2.listEl.Valid() || d2.listEl == room1List {
		t.Fatal("expected isolated listEl for room 2")
	}

	a.openDiscTab(room1)
	settle(tt)
	if a.disc.d != d || d.listEl == nil || !d.listEl.Valid() || d.listEl == d2.listEl {
		t.Fatal("expected room 1 restored cleanly with its own listEl")
	}
}

func makeRichLongDiscussionMsgs(from, to int) []discMessage {
	now := time.Now()
	out := make([]discMessage, 0, to-from+1)
	for i := from; i <= to; i++ {
		if i%2 == 0 {
			body := fmt.Sprintf(
				"### 第 %d 轮分析结果\n\n已完成关键路径核查，核心指标如下：\n\n"+
					"| 阶段 | 耗时 | 分配 | 结论 |\n"+
					"| --- | ---: | ---: | --- |\n"+
					"| layout | `%.1f ms` | `%d KB` | 正常 |\n"+
					"| paint | `0.4 ms` | `12 KB` | 正常 |\n\n"+
					"```go\nfunc step%d(n int) int { return n * 2 }\n```\n",
				i, 1.2+float64(i%7)*0.3, 64+(i%5)*16, i,
			)
			out = append(out, discMessage{
				ID: fmt.Sprintf("bench_%d", i), Seq: int64(i), Kind: "reply",
				AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
				Body: body, CreatedAt: now,
			})
		} else {
			out = append(out, discMessage{
				ID: fmt.Sprintf("bench_%d", i), Seq: int64(i), Kind: "user",
				Body: fmt.Sprintf("请继续排查第 %d 轮长讨论的滚动排版与表格测宽热点。", i), CreatedAt: now,
			})
		}
	}
	return out
}

// BenchmarkDiscMessagesLoadOlder 对比 120+ 条含 Markdown 表格与代码块的讨论在 loadOlder 追加旧页时，
// 改前强制整表销毁重建（ForcedRebuild）与改后持久化增量更新（Persistent）的帧耗时、内存分配与行构建次数。
func BenchmarkDiscMessagesLoadOlder(b *testing.B) {
	run := func(b *testing.B, forceRebuild bool) {
		a := previewApp(b)
		previewDiscussion(a)
		d := a.disc.d
		d.execs = map[string]discExec{}
		d.msgs = makeRichLongDiscussionMsgs(5001, 5120)
		d.info.MsgSeq = 5120
		d.more, d.moreAfter = true, false
		a.disc.panel = false
		a.disc.stickBottom()

		tt := newTester(a.build, 1280, 800)
		for range 4 {
			tt.Frame()
		}
		// 停在顶部，模拟真实点击/滚动触发 loadOlder
		d.holdPlace()
		d.listEl.ScrollTo(0, 0)
		for range 3 {
			tt.Frame()
		}

		// 预构造一批旧页（含预解析 Markdown）循环前插，确保基准纯测列表翻页更新成本
		baseMsgs := append([]discMessage(nil), d.msgs...)
		olderBatch := makeRichLongDiscussionMsgs(4951, 5000)
		preMD := make(map[string][]mdBlock, len(olderBatch))
		preBody := make(map[string]string, len(olderBatch))
		for _, m := range olderBatch {
			if m.Kind == "reply" {
				raw := strings.TrimSpace(m.Body)
				preMD[m.ID] = parseMarkdown(raw)
				preBody[m.ID] = raw
			}
		}

		var rowBuilds int64
		counting := false
		a.disc.onDiscRowBuild = func(string) {
			if counting {
				rowBuilds++
			}
		}
		defer func() { a.disc.onDiscRowBuild = nil }()

		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			// 重置回 120 条基线窗口（不计入计时）后执行一次完整的 50 条 loadOlder 翻页
			b.StopTimer()
			counting = false
			d.msgs = append(d.msgs[:0], baseMsgs...)
			d.more = true
			d.invalidateIndex()
			d.holdPlace()
			a.disc.reveal = "bench_5001"
			a.disc.revealSeq++
			a.markDiscDirty()
			tt.Frame()
			tt.Frame()
			counting = true
			b.StartTimer()

			// 1. 开始加载（b.older=true）
			a.disc.older = true
			if forceRebuild {
				d.listEpoch++
			}
			a.markDiscDirty()
			tt.Frame()

			// 2. 分页返回前插 50 条旧消息并锚定原首条消息
			a.disc.older = false
			for id, bl := range preMD {
				d.md[id] = bl
				d.mdBody[id] = preBody[id]
			}
			d.holdPlace()
			next := make([]discMessage, 0, len(olderBatch)+len(d.msgs))
			next = append(next, olderBatch...)
			next = append(next, d.msgs...)
			d.msgs = next
			d.more = i%2 == 0
			d.invalidateIndex()
			a.disc.reveal = "bench_5001"
			a.disc.revealSeq++
			if forceRebuild {
				d.listEpoch++
			}
			a.markDiscDirty()
			tt.Frame()
		}
		counting = false
		b.StopTimer()
		b.ReportMetric(float64(rowBuilds)/float64(b.N), "rows/op")
	}

	b.Run("ForcedRebuild", func(b *testing.B) { run(b, true) })
	b.Run("Persistent", func(b *testing.B) { run(b, false) })
}

// BenchmarkDiscMessagesFollowAppend 对比 120+ 条含 Markdown 表格与代码块的讨论在吸底态持续到达新消息时，
// 强制整表销毁重建（ForcedRebuild）与持久化增量更新（Persistent）的帧耗时、内存分配与行构建次数。
func BenchmarkDiscMessagesFollowAppend(b *testing.B) {
	run := func(b *testing.B, forceRebuild bool) {
		a := previewApp(b)
		previewDiscussion(a)
		d := a.disc.d
		d.execs = map[string]discExec{}
		d.msgs = makeRichLongDiscussionMsgs(1, 120)
		d.info.MsgSeq = 120
		d.more, d.moreAfter = true, false
		a.disc.panel = false
		a.disc.stickBottom()

		tt := newTester(a.build, 1280, 800)
		for range 4 {
			tt.Frame()
		}

		var rowBuilds int64
		a.disc.onDiscRowBuild = func(string) { rowBuilds++ }
		defer func() { a.disc.onDiscRowBuild = nil }()

		nextSeq := int64(121)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			seq := nextSeq
			nextSeq++
			msg := discMessage{
				ID: fmt.Sprintf("bench_%d", seq), Seq: seq, Kind: "reply",
				AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
				Body: fmt.Sprintf(
					"### 新消息 %d\n\n| 指标 | 值 |\n| --- | ---: |\n| seq | `%d` |\n| 状态 | OK |\n",
					seq, seq,
				),
				CreatedAt: time.Now(),
			}
			v := discView{
				Discussion: d.info,
				Delta:      true,
				Live:       map[string]string{},
				Messages:   []discMessage{msg},
			}
			v.Discussion.Rev = d.rev + 1
			v.Discussion.MsgSeq = seq
			a.applyDiscussions(&discPoll{view: &v, key: d.key, since: d.rev, gen: a.discGen()})
			if forceRebuild {
				d.listEpoch++
				a.markDiscDirty()
			}
			tt.Frame()
		}
		b.StopTimer()
		b.ReportMetric(float64(rowBuilds)/float64(b.N), "rows/op")
	}

	b.Run("ForcedRebuild", func(b *testing.B) { run(b, true) })
	b.Run("Persistent", func(b *testing.B) { run(b, false) })
}
