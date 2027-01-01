package app

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/rpc"
)

// make8KLongMarkdownReport 构造与真机「报障排查 / Keke助理」同量级（~8 KB）的富 Markdown 排查报告，
// 包含多级标题、25 项长无序列表、20 项长有序列表、35 行代码块、6×4 汇总表格与分隔线。
func make8KLongMarkdownReport(tag string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s 线上慢帧排查总结\n\n", tag)
	fmt.Fprintf(&sb, "本次对 %s 对应的长讨论与高频消息链路完成全量采集与火焰图分析，定位到超长 Markdown 回复首次入屏时的同步排版尖刺。\n\n", tag)
	sb.WriteString("以下为逐项核查的核心链路与采样结论，涵盖虚拟列表行投影、文本排版缓存与滚动锚点稳定性：\n\n")
	sb.WriteString("---\n\n")
	sb.WriteString("### 一、无序排查明细（25 项）\n\n")
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&sb, "- [%s-B%02d] 检查节点 `disc_feed_item_%02d` 在视口入屏帧的 CoreText shaping 次数与行高缓存命中率，确认未出现全表重建，同时记录单块文本换行跨度与字形缓存复用比例（实测样本次数 %d）。\n", tag, i, i, 120+i*7)
	}
	sb.WriteString("\n### 二、关键指标对比表\n\n")
	sb.WriteString("| 阶段 | 采样点 | 改前耗时 | 改后目标 |\n")
	sb.WriteString("| --- | --- | ---: | ---: |\n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&sb, "| Phase-%d | `%s/stage_%d` | `%d.4 ms` | `< 8.0 ms` |\n", i, tag, i, 54+i*6)
	}
	sb.WriteString("\n### 三、修复步骤清单（20 项）\n\n")
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&sb, "%d. [%s-O%02d] 对顶层超长 Markdown 块执行按权重切分并验证有序列表序号连续递进与栏宽对齐，确保滚动切入时每帧仅挂载视口附近分块并维持右键菜单与高亮同步。\n", i, tag, i)
	}
	sb.WriteString("\n### 四、核心采样代码片段\n\n")
	sb.WriteString("```go\n")
	fmt.Fprintf(&sb, "func sampleFrame_%s(rows []int) (total int) {\n", strings.ReplaceAll(tag, "-", "_"))
	for i := 1; i <= 32; i++ {
		fmt.Fprintf(&sb, "\tif len(rows) > %d { total += rows[%d] * %d } // 统计分段排版单元权重 #%02d\n", i, i%4, i+1, i)
	}
	sb.WriteString("\treturn total\n")
	sb.WriteString("}\n```\n\n")
	fmt.Fprintf(&sb, "### 五、最终交付结论\n\n已完成 %s 块级虚拟化与回归校验，所有历史交互语义（跳转、高亮、复制、引用、翻页锚定）均保持完全一致。\n", tag)
	return sb.String()
}

// TestDiscMDChunkThresholdAndSplitting 验证：
//  1. 普通短/中 reply 不拆分（仍为 1 行，mdChunkCount == 0）；
//  2. 8 KB 超长 reply（含 25 项无序列表、20 项有序列表、表格、代码块、分隔线）正确拆分为多 chunk，
//     首行保留既有键 msg.ID，续行键为 "msg-md:<id>:<idx>"；
//  3. 超大有序列表（含 105 项跨 1..100+）拆段后 start 严格连续递进、所有分段 minMarkerChars 完全一致，
//     且相邻分段顶距为 discMDGapListItem（gapEm(4)）；表格与代码块保持原子不拆破。
func TestDiscMDChunkThresholdAndSplitting(t *testing.T) {
	now := time.Now()
	longBody := make8KLongMarkdownReport("RPT1")
	if len(longBody) < 6000 {
		t.Fatalf("expected ~8KB report, got %d bytes", len(longBody))
	}

	// 额外构造包含 105 项的超大有序列表，验证跨越 9->10 与 99->100 时序号连续且栏宽一致。
	var bigOrd strings.Builder
	bigOrd.WriteString("## 105 项有序清单\n\n")
	for i := 1; i <= 105; i++ {
		fmt.Fprintf(&bigOrd, "%d. 有序检查项 #%d\n", i, i)
	}

	shortBody := "## 简短结论\n\n已完成定位：\n\n1. 修复了空态判断\n2. 补充了单测\n\n无其他风险。"
	d := &discDetail{
		key:     "fp/d_chunk",
		info:    discSummary{Key: "fp/d_chunk", Status: "active", MsgSeq: 4},
		members: []discMember{{ID: "mb1", Name: "Keke", Agent: "claude"}},
		msgs: []discMessage{
			{ID: "u1", Seq: 1, Kind: "user", Body: "发一份完整排查报告", Target: "mb1", Execution: "x1", CreatedAt: now},
			{ID: "r_short", Seq: 2, Kind: "reply", AuthorMember: "mb1", AuthorName: "Keke", AuthorAgent: "claude", Execution: "x1", Body: shortBody, CreatedAt: now},
			{ID: "r_long", Seq: 3, Kind: "reply", AuthorMember: "mb1", AuthorName: "Keke", AuthorAgent: "claude", Execution: "x2", Body: longBody, CreatedAt: now},
			{ID: "r_ord105", Seq: 4, Kind: "reply", AuthorMember: "mb1", AuthorName: "Keke", AuthorAgent: "claude", Execution: "x3", Body: bigOrd.String(), CreatedAt: now},
		},
		execs: map[string]discExec{
			"x1": {ID: "x1", Member: "mb1", Message: "u1", State: "done", Reply: "r_short"},
			"x2": {ID: "x2", Member: "mb1", Message: "u1", State: "done", Reply: "r_long"},
			"x3": {ID: "x3", Member: "mb1", Message: "u1", State: "done", Reply: "r_ord105"},
		},
		md: map[string][]mdBlock{},
	}

	items, _ := buildDiscFeedItems(d, "", nil)

	// 1. 短消息不拆分
	shortCount := 0
	for _, it := range items {
		if it.msg.ID == "r_short" {
			shortCount++
			if it.kind != "msg" || it.mdChunkCount != 0 || discListItemKey(it) != "r_short" {
				t.Fatalf("short reply should stay unsplit single row, got %+v", it)
			}
		}
	}
	if shortCount != 1 {
		t.Fatalf("expected 1 row for r_short, got %d", shortCount)
	}

	// 2. 8 KB 长报告拆分为多 chunk，首行键仍为 msg.ID，续行键为 msg-md:<id>:<idx>
	var longItems []discListItem
	for _, it := range items {
		if it.msg.ID == "r_long" {
			longItems = append(longItems, it)
		}
	}
	if len(longItems) < 6 {
		t.Fatalf("expected 8KB report split into >= 6 chunks, got %d", len(longItems))
	}
	if longItems[0].kind != "msg" || discListItemKey(longItems[0]) != "r_long" || longItems[0].mdChunkIdx != 0 {
		t.Fatalf("first chunk must preserve kind=msg and key=r_long, got kind=%q key=%q idx=%d",
			longItems[0].kind, discListItemKey(longItems[0]), longItems[0].mdChunkIdx)
	}
	sawListContGap := false
	sawHeadingGap := false
	sawTableAtomic := 0
	sawCodeAtomic := 0
	ordSeq := 1
	ordMarker := -1
	for i, it := range longItems {
		if it.mdChunkCount != len(longItems) || it.mdChunkIdx != i {
			t.Fatalf("chunk %d metadata mismatch: idx=%d count=%d want=%d", i, it.mdChunkIdx, it.mdChunkCount, len(longItems))
		}
		if i > 0 {
			wantKey := fmt.Sprintf("msg-md:r_long:%d", i)
			if it.kind != "msg_md" || discListItemKey(it) != wantKey {
				t.Fatalf("continuation chunk %d kind/key mismatch: kind=%q key=%q want=%q", i, it.kind, discListItemKey(it), wantKey)
			}
			if it.mdTopGap == discMDGapListItem {
				sawListContGap = true
			}
			if it.mdTopGap == discMDGapHeading {
				sawHeadingGap = true
			}
		}
		for _, bl := range it.mdBlocks {
			switch bl.kind {
			case mdTable:
				sawTableAtomic++
				if len(bl.rows) != 6 {
					t.Fatalf("table must stay intact with 6 rows, got %d", len(bl.rows))
				}
			case mdCode:
				sawCodeAtomic++
				if !strings.Contains(bl.code, "return total") {
					t.Fatalf("code block was unexpectedly split: %q", bl.code)
				}
			case mdList:
				if bl.ordered {
					if bl.start != ordSeq {
						t.Fatalf("ordered sub-list start = %d, want %d", bl.start, ordSeq)
					}
					if ordMarker < 0 {
						ordMarker = bl.minMarkerChars
					} else if bl.minMarkerChars != ordMarker {
						t.Fatalf("inconsistent ordered minMarkerChars: got %d want %d", bl.minMarkerChars, ordMarker)
					}
					ordSeq += len(bl.items)
				}
			}
		}
	}
	if ordSeq != 21 {
		t.Fatalf("ordered list items lost/duplicated: ended at %d want 21", ordSeq)
	}
	if !sawListContGap || !sawHeadingGap {
		t.Fatalf("expected both list-continuation gap and heading gap across chunks: listCont=%v heading=%v", sawListContGap, sawHeadingGap)
	}
	if sawTableAtomic != 1 || sawCodeAtomic != 1 {
		t.Fatalf("expected 1 atomic table and 1 atomic code block, got table=%d code=%d", sawTableAtomic, sawCodeAtomic)
	}

	// 3. 105 项有序列表跨越 100. 时，每段 minMarkerChars 均为 len("105")+1 == 4，且序号 1..105 连续无断层
	nextStart := 1
	ord105Segs := 0
	for _, it := range items {
		if it.msg.ID != "r_ord105" {
			continue
		}
		for _, bl := range it.mdBlocks {
			if bl.kind == mdList && bl.ordered {
				ord105Segs++
				if bl.start != nextStart {
					t.Fatalf("r_ord105 sub-list start = %d, want %d", bl.start, nextStart)
				}
				if bl.minMarkerChars != 4 {
					t.Fatalf("r_ord105 sub-list minMarkerChars = %d, want 4 (for 105.)", bl.minMarkerChars)
				}
				nextStart += len(bl.items)
			}
		}
	}
	if nextStart != 106 || ord105Segs < 10 {
		t.Fatalf("r_ord105 expected >=10 sub-lists covering 1..105, got segs=%d end=%d", ord105Segs, nextStart)
	}
}

// TestDiscMDChunkVisualGeometryParity 验证拆分后的长消息与未拆分版本在真实布局引擎下的像素级一致性：
// 1. 跨 chunk 的列表项间距（gapEm(4)）、标题前间距（gapEm(24)）、分隔线间距（gapEm(12)）、普通段间距（gapEm(16)）完全对齐；
// 2. 窄文本 chunk 与宽文本 chunk 保持完全相同的水平位置与宽度；
// 3. 整条消息总高度与未拆分版本误差 <= 1px。
func TestDiscMDChunkVisualGeometryParity(t *testing.T) {
	now := time.Now()
	var sb strings.Builder
	sb.WriteString("## 视觉对齐标题\n\n")
	sb.WriteString("首段正文用于校验首块与后续分块的左缘对齐。\n\n")
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&sb, "- 列表校验项 %02d：验证拆段列表相邻项间距精确为 gapEm(4)\n", i)
	}
	sb.WriteString("\n---\n\n")
	sb.WriteString("分隔线后紧跟的校验段落。\n\n")
	sb.WriteString("## 短标题\n\n")
	sb.WriteString("尾段收尾正文，用于核对整卡底部与尾注位置。\n")
	body := sb.String()

	measure := func(disableChunk bool) (rects map[string]ui.Rect) {
		a := previewApp(t)
		previewDiscussion(a)
		d := a.disc.d
		d.disableMDChunk = disableChunk
		d.execs = map[string]discExec{
			"x_vis": {ID: "x_vis", Member: "mb1", Message: "u_vis", State: "done", Model: "claude-sonnet-4", CreatedAt: now},
		}
		d.msgs = []discMessage{
			{ID: "u_vis", Seq: 1, Kind: "user", Body: "请输出对齐校验样本", Target: "mb1", Execution: "x_vis", CreatedAt: now},
			{ID: "r_vis", Seq: 2, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "x_vis", Body: body, CreatedAt: now},
		}
		d.info.MsgSeq = 2
		d.more, d.moreAfter = false, false
		a.disc.panel, a.state.SidebarHidden = false, true
		a.disc.stickBottom()

		// 使用足够高的视口一次性挂载整条消息全部块，直接比对每个文本元素的真实布局矩形。
		tt := newTester(a.build, 1200, 2600)
		settle(tt)

		probes := []string{
			"视觉对齐标题",
			"首段正文用于校验首块与后续分块的左缘对齐。",
			"列表校验项 01：验证拆段列表相邻项间距精确为 gapEm(4)",
			"列表校验项 07：验证拆段列表相邻项间距精确为 gapEm(4)",
			"列表校验项 08：验证拆段列表相邻项间距精确为 gapEm(4)",
			"列表校验项 14：验证拆段列表相邻项间距精确为 gapEm(4)",
			"分隔线后紧跟的校验段落。",
			"短标题",
			"尾段收尾正文，用于核对整卡底部与尾注位置。",
		}
		rects = make(map[string]ui.Rect, len(probes))
		for _, probe := range probes {
			r, ok := tt.Find(probe)
			if !ok {
				t.Fatalf("disableChunk=%v missing probe text %q; texts=%v", disableChunk, probe, tt.Texts())
			}
			rects[probe] = r
		}
		return rects
	}

	unsplit := measure(true)
	chunked := measure(false)

	// 校验每个关键锚点的相对 X 坐标与相对 Y 偏移完全一致（误差 <= 1px）。
	anchor := "视觉对齐标题"
	baseUnsplit := unsplit[anchor]
	baseChunked := chunked[anchor]
	for label, ru := range unsplit {
		rc := chunked[label]
		dx := math.Abs(float64((rc.X - baseChunked.X) - (ru.X - baseUnsplit.X)))
		dy := math.Abs(float64((rc.Y - baseChunked.Y) - (ru.Y - baseUnsplit.Y)))
		dw := math.Abs(float64(rc.W - ru.W))
		if dx > 1.0 || dy > 1.0 || dw > 1.0 {
			t.Fatalf("visual geometry drift at %q:\n  unsplit=%+v (rel %.1f, %.1f)\n  chunked=%+v (rel %.1f, %.1f)\n  diff=(dx=%.2f dy=%.2f dw=%.2f)",
				label, ru, ru.X-baseUnsplit.X, ru.Y-baseUnsplit.Y, rc, rc.X-baseChunked.X, rc.Y-baseChunked.Y, dx, dy, dw)
		}
	}
}

// TestDiscMDChunkStreamingToFinalizedTransition 验证：
// 1. 流式运行中的超长 reply 不拆分（保持单行 DynamicOn 实时更新，流式写入期间零 feed 重投影）；
// 2. 流式结束后（State -> done）平滑切换为分块行且 d.listEl 保持同一实例：
//   - 吸底态（d.follow=true）继续贴底展示末块；
//   - 离底态（d.follow=false）保持 HoldPlace 视口锚点不跳底。
func TestDiscMDChunkStreamingToFinalizedTransition(t *testing.T) {
	now := time.Now()
	longBody := make8KLongMarkdownReport("STREAM")

	t.Run("follow_bottom_smooth_transition", func(t *testing.T) {
		a := previewApp(t)
		previewDiscussion(a)
		d := a.disc.d
		d.execs = map[string]discExec{
			"x_stream": {ID: "x_stream", Member: "mb1", Message: "u_stream", State: "running", Reply: "r_stream", CreatedAt: now},
		}
		d.msgs = []discMessage{
			{ID: "u_stream", Seq: 1, Kind: "user", Body: "开始生成长报告", Target: "mb1", Execution: "x_stream", CreatedAt: now},
			{ID: "r_stream", Seq: 2, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "x_stream", Body: longBody, CreatedAt: now},
		}
		d.info.MsgSeq = 2
		d.more, d.moreAfter = false, false
		a.disc.panel, a.state.SidebarHidden = false, true
		a.disc.stickBottom()

		tt := newTester(a.build, 1200, 760)
		settle(tt)
		origList := d.listEl
		if origList == nil || !origList.Valid() {
			t.Fatal("expected mounted listEl")
		}

		// 流式运行中：buildDiscFeedItems 不拆分 r_stream
		itemsWhileStreaming, _ := buildDiscFeedItems(d, "", nil)
		for _, it := range itemsWhileStreaming {
			if it.kind == "msg_md" {
				t.Fatalf("streaming reply must not split into msg_md rows: %+v", it)
			}
		}

		built := map[string]int{}
		a.disc.onDiscRowBuild = func(key string) { built[key]++ }
		defer func() { a.disc.onDiscRowBuild = nil }()

		// 模拟流式增量追加内容：discFeedHash 不变，零行重造，正文实时可见
		d.msgs[1].Body = longBody + "\n流式末尾增量标记-LIVE"
		a.markDiscDirty()
		tt.Frame()
		if len(built) != 0 {
			t.Fatalf("streaming body update should not rebuild list rows, got %v", built)
		}
		if !tt.HasText("流式末尾增量标记-LIVE") {
			t.Fatalf("streaming text update not rendered live")
		}

		// 流式完成：exec.State 切为 done，平滑过渡为多 chunk，listEl 不重建且仍吸底可见末尾内容
		x := d.execs["x_stream"]
		x.State = "done"
		d.execs["x_stream"] = x
		a.markDiscDirty()
		settle(tt)

		if d.listEl != origList {
			t.Fatal("listEl recreated when streaming reply finalized into chunks")
		}
		itemsAfter, _ := buildDiscFeedItems(d, "", nil)
		mdChunks := 0
		for _, it := range itemsAfter {
			if it.msg.ID == "r_stream" && it.kind == "msg_md" {
				mdChunks++
			}
		}
		if mdChunks == 0 {
			t.Fatal("expected finalized long reply to split into msg_md chunks")
		}
		s := d.scrollState()
		if !d.follow || s.Y() < s.MaxY()-2 {
			t.Fatalf("expected stay pinned at bottom after streaming->chunked transition: Y=%v MaxY=%v follow=%v", s.Y(), s.MaxY(), d.follow)
		}
		if !tt.HasText("流式末尾增量标记-LIVE") {
			t.Fatalf("final chunk text not visible at bottom after transition")
		}
	})

	t.Run("scrolled_up_hold_place_no_jump", func(t *testing.T) {
		a, tt, x, y := scrollTester(t)
		d := a.disc.d
		d.msgs = append(d.msgs, discMessage{
			ID: "r_stream_tail", Seq: 61, Kind: "reply",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Execution: "x_tail", Body: longBody, CreatedAt: now,
		})
		d.execs["x_tail"] = discExec{ID: "x_tail", Member: "mb1", Message: "p60", State: "running", Reply: "r_stream_tail", CreatedAt: now}
		d.info.MsgSeq = 61
		a.markDiscDirty()
		settle(tt)

		// 上滚到较早位置脱离吸底
		for range 8 {
			tt.Scroll(ui.Point{X: x, Y: y}, 0, -500)
			tt.Frame()
		}
		settle(tt)
		if d.follow {
			t.Fatal("expected d.follow=false after scrolling up")
		}
		origList := d.listEl
		beforeY := d.scrollState().Y()

		// 离屏底部流式消息结束转为分块：视口停在原位，绝不跳底
		ex := d.execs["x_tail"]
		ex.State = "done"
		d.execs["x_tail"] = ex
		a.markDiscDirty()
		settle(tt)

		if d.listEl != origList {
			t.Fatal("listEl recreated on offscreen streaming->chunked transition")
		}
		if d.follow || math.Abs(float64(d.scrollState().Y()-beforeY)) > 4 {
			t.Fatalf("off-bottom viewport jumped when streaming reply finalized: beforeY=%v afterY=%v follow=%v",
				beforeY, d.scrollState().Y(), d.follow)
		}
	})
}

// TestDiscMDChunkContextMenuFlashRevealAndLoadOlder 验证分块长消息的完整交互不变量：
// 1. 右键菜单在任意 chunk 上点击「复制」复制整条 d.msg(id).Body，点击「引用」设置 a.disc.quote = id；
// 2. b.flash 同步高亮首行与可见续块且零行重建，2s 后干净消退；
// 3. b.reveal 精准跳转到消息首行（顶部标题与作者行）；
// 4. loadOlder 前插包含 8 KB 长报告的旧页时，d.listEl 不重建、已挂载分块零重造、视口锚定不跳动且后台预切分缓存命中。
func TestDiscMDChunkContextMenuFlashRevealAndLoadOlder(t *testing.T) {
	now := time.Now()
	longBody := make8KLongMarkdownReport("INTERACT")
	olderLongBody := make8KLongMarkdownReport("OLDER8K")

	release := make(chan struct{})
	olderHandler := func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		before := int64(p["before"].(float64))
		<-release
		from := max(int64(1), before-20)
		v := discView{
			Discussion: discSummary{Key: p["discussion"].(string), Status: "active"},
			More:       from > 1,
			Live:       map[string]string{},
		}
		for i := from; i < before; i++ {
			if i == before-2 {
				v.Messages = append(v.Messages, discMessage{
					ID: fmt.Sprintf("old_%d", i), Seq: i, Kind: "reply",
					AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
					Body: olderLongBody, CreatedAt: now,
				})
			} else {
				v.Messages = append(v.Messages, discMessage{
					ID: fmt.Sprintf("old_%d", i), Seq: i, Kind: "user",
					Body: fmt.Sprintf("历史普通消息 %d", i), CreatedAt: now,
				})
			}
		}
		return v, nil
	}

	a, tt, x, y := scrollTester(t, map[string]rpc.Handler{"discussion.show": olderHandler})
	d := a.disc.d
	d.execs = map[string]discExec{
		"x_long": {ID: "x_long", Member: "mb1", Message: "u_top", State: "done", Reply: "r_interact", Model: "claude-sonnet-4", CreatedAt: now},
	}
	d.msgs = []discMessage{
		{ID: "u_top", Seq: 101, Kind: "user", Body: "顶部触发消息", Target: "mb1", Execution: "x_long", CreatedAt: now},
		{ID: "r_interact", Seq: 102, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "x_long", Body: longBody, CreatedAt: now},
	}
	for i := 103; i <= 125; i++ {
		d.msgs = append(d.msgs, discMessage{
			ID: fmt.Sprintf("tail_%d", i), Seq: int64(i), Kind: "user",
			Body: fmt.Sprintf("后续跟进消息 %d", i), CreatedAt: now,
		})
	}
	d.info.MsgSeq = 125
	d.more, d.moreAfter = true, false
	a.disc.stickBottom()
	a.markDirty()
	settle(tt)

	origList := d.listEl
	if origList == nil || !origList.Valid() {
		t.Fatal("expected mounted listEl")
	}

	// 1. reveal + flash 精准跳到 r_interact 首行（顶部标题可见），listEl 不重建
	a.discJump(d, "r_interact", 102)
	settle(tt)
	if d.listEl != origList {
		t.Fatal("listEl recreated on reveal jump to chunked message")
	}
	if !tt.HasText("INTERACT 线上慢帧排查总结") {
		t.Fatalf("reveal did not land on chunk 0 header of r_interact; texts=%v", tt.Texts())
	}

	// 2. 拦截剪贴板，滚到中间 chunk（无序列表靠后项）验证右键复制整条正文 & 引用
	var copied string
	origCopy := writeTextClipboard
	writeTextClipboard = func(s string) { copied = s }
	t.Cleanup(func() { writeTextClipboard = origCopy })

	// 向下滚动直到续块内的 INTERACT-B15 真正进入消息区可视视口中央（排除 overscan 区被输入区遮挡的情况）。
	view := a.disc.view
	var midProbe string
	for range 12 {
		for _, tx := range tt.Texts() {
			if strings.Contains(tx, "INTERACT-B15") {
				if r, ok := tt.Find(tx); ok && r.H > 0 && r.Y >= view.Y+20 && r.Y+r.H <= view.Y+view.H-20 {
					midProbe = tx
					break
				}
			}
		}
		if midProbe != "" {
			break
		}
		tt.Scroll(ui.Point{X: x, Y: y}, 0, 220)
		tt.Frame()
	}
	settle(tt)
	if midProbe == "" {
		t.Fatalf("could not scroll continuation chunk B15 into visible viewport %+v; texts=%v", view, tt.Texts())
	}

	if err := tt.RightClick(midProbe); err != nil {
		t.Fatalf("RightClick middle chunk: %v", err)
	}
	tt.Frame()
	if err := tt.Click(L().CommonCopy()); err != nil {
		t.Fatalf("click Copy on middle chunk: %v; texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if copied != longBody {
		t.Fatalf("Copy on middle chunk copied %d bytes, want full %d bytes", len(copied), len(longBody))
	}

	if err := tt.RightClick(midProbe); err != nil {
		t.Fatalf("RightClick middle chunk for quote: %v", err)
	}
	tt.Frame()
	if err := tt.Click(L().DiscQuote()); err != nil {
		t.Fatalf("click Quote on middle chunk: %v; texts=%v", err, tt.Texts())
	}
	tt.Frame()
	if a.disc.quote != "r_interact" {
		t.Fatalf("Quote on middle chunk set quote=%q, want r_interact", a.disc.quote)
	}

	// 3. flash 高亮激活与过期：零行重建，listEl 保持同一实例
	built := map[string]int{}
	a.disc.onDiscRowBuild = func(key string) { built[key]++ }
	defer func() { a.disc.onDiscRowBuild = nil }()

	a.disc.flash = "r_interact"
	a.disc.flashAt = time.Now()
	a.markDiscDirty()
	tt.Frame()
	if d.listEl != origList || len(built) != 0 {
		t.Fatalf("flash activation rebuilt list/rows: sameList=%v built=%v", d.listEl == origList, built)
	}
	a.disc.flashAt = time.Now().Add(-3 * time.Second)
	a.markDiscDirty()
	tt.Frame()
	if a.disc.flash != "" || d.listEl != origList || len(built) != 0 {
		t.Fatalf("flash expiry failed: flash=%q sameList=%v built=%v", a.disc.flash, d.listEl == origList, built)
	}

	// 4. 跳回顶部触发静默历史加载（无常驻悬浮「加载更早的消息」按钮），验证锚定在原顶行 u_top、已挂载块零重造、后台已预切分 olderLongBody
	d.holdPlace()
	d.listEl.HoldPlace()
	d.listEl.ScrollTo(0, style.Start)
	settle(tt)
	clear(built)

	if tt.HasText("加载更早的消息") {
		t.Fatalf("expected no persistent floating load-older button at top")
	}
	d.holdPlace()
	d.listEl.HoldPlace()
	a.loadOlder(d.key)
	a.markDiscDirty()
	tt.Frame()
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (a.disc.older || d.msgs[0].Seq == 101) {
		a.runPending()
		tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	settle(tt)

	if d.listEl != origList {
		t.Fatal("listEl recreated during loadOlder with chunked messages")
	}
	if built["u_top"] > 0 || built["r_interact"] > 0 || built["msg-md:r_interact:1"] > 0 {
		t.Fatalf("already-mounted anchor/chunk rows were rebuilt on loadOlder: %v", built)
	}
	if d.follow || d.scrollState().Y() >= d.scrollState().MaxY()-4 {
		t.Fatalf("loadOlder lost HoldPlace anchor: Y=%v MaxY=%v follow=%v", d.scrollState().Y(), d.scrollState().MaxY(), d.follow)
	}
	if !tt.HasText("顶部触发消息") {
		t.Fatalf("previous top message u_top not kept in viewport after loadOlder")
	}
	// 后台预切分缓存已填充给尚未滚入视口的 old_99（8 KB 长报告）
	if chunks := d.mdChunks["old_99"]; len(chunks) < 6 {
		t.Fatalf("expected background pre-chunked mdChunks for offscreen old_99, got %d chunks", len(chunks))
	}
}

// TestDiscMDChunkDelegateWithActiveDownstreamExec 验证 P1-1：
// 超长 delegate 消息落库即定稿，即便其 msg.Execution / Targets 指向活跃运行中的下游执行，
// 仍保持块级虚拟化不退化、下游 execCard 挂载在末块，且下游执行完成后零行裂变、首/中块零重建。
func TestDiscMDChunkDelegateWithActiveDownstreamExec(t *testing.T) {
	now := time.Now()
	longBody := make8KLongMarkdownReport("DELEG")

	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	d.members = []discMember{
		{ID: "mb1", Discussion: d.key, Name: "Claude 方案", Agent: "claude"},
		{ID: "mb2", Discussion: d.key, Name: "Codex 审查", Agent: "codex"},
	}
	d.msgs = []discMessage{
		{
			ID: "deg_1", Seq: 1, Kind: "delegate",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Target: "mb2", TargetName: "Codex 审查", Execution: "x_down1",
			Targets: []discTargetRef{
				{ID: "mb2", Name: "Codex 审查", Execution: "x_down1"},
				{ID: "mb1", Name: "Claude 方案", Execution: "x_down2"},
			},
			Body:      longBody,
			CreatedAt: now,
		},
	}
	d.execs = map[string]discExec{
		"x_down1": {ID: "x_down1", Member: "mb2", Message: "deg_1", State: "running", Agent: "codex", CreatedAt: now},
		"x_down2": {ID: "x_down2", Member: "mb1", Message: "deg_1", State: "queued", Agent: "claude", CreatedAt: now.Add(time.Second)},
	}
	d.info.MsgSeq = 1
	d.more, d.moreAfter = false, false
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()

	if d.isMessageStreaming(d.msgs[0]) {
		t.Fatal("delegate message must not be treated as streaming even while downstream exec is active")
	}
	itemsBefore, _ := buildDiscFeedItems(d, "", nil)
	var chunkKeys []string
	for _, it := range itemsBefore {
		if it.msg.ID == "deg_1" {
			chunkKeys = append(chunkKeys, discListItemKey(it))
		}
	}
	if len(chunkKeys) < 6 {
		t.Fatalf("expected active-downstream delegate message split into >= 6 chunks, got %d (%v)", len(chunkKeys), chunkKeys)
	}

	// 足够高的视口挂载全部块，确认下游执行卡渲染在末块下方。
	tt := newTester(a.build, 1200, 4200)
	settle(tt)
	origList := d.listEl
	if origList == nil || !origList.Valid() {
		t.Fatal("expected mounted listEl")
	}
	if !tt.HasText(L().DiscExecQueued()) {
		t.Fatalf("expected downstream delegate execCard rendered on last chunk; texts=%v", tt.Texts())
	}

	built := map[string]int{}
	a.disc.onDiscRowBuild = func(key string) { built[key]++ }
	defer func() { a.disc.onDiscRowBuild = nil }()

	// 下游 x_down1 完成（x_down2 仍排队）：行数量不裂变，d.listEl 不重建，仅末块重建更新 execCard，首块与中间续块零重建。
	x1 := d.execs["x_down1"]
	x1.State = "done"
	d.execs["x_down1"] = x1
	a.markDiscDirty()
	settle(tt)

	if d.listEl != origList {
		t.Fatal("listEl recreated when delegate downstream exec finished")
	}
	itemsAfter, _ := buildDiscFeedItems(d, "", nil)
	if len(itemsAfter) != len(itemsBefore) {
		t.Fatalf("delegate chunk count changed on downstream completion: before=%d after=%d", len(itemsBefore), len(itemsAfter))
	}
	lastKey := chunkKeys[len(chunkKeys)-1]
	if built[lastKey] != 1 {
		t.Fatalf("expected only last chunk %s rebuilt on downstream exec update, got built=%v", lastKey, built)
	}
	for _, k := range chunkKeys[:len(chunkKeys)-1] {
		if built[k] > 0 {
			t.Fatalf("non-last delegate chunk %s unexpectedly rebuilt on downstream exec update: %v", k, built)
		}
	}
}

// TestDiscMDChunkEqualLengthMidBodyEditRefreshes 验证 P1-2：
// 无 Execution 或已定稿的分块消息在 Rev 不变的情况下发生等长中段替换（不动首/中/尾字节）时，
// discFeedHash 必然变化，触发缓存失效与续块正文即时刷新。
func TestDiscMDChunkEqualLengthMidBodyEditRefreshes(t *testing.T) {
	now := time.Now()
	bodyBefore := make8KLongMarkdownReport("EQEDIT")
	// 选一个避开首/正中/尾字节的表格单元格等长子串进行替换
	oldSeg := "60.4 ms"
	newSeg := "07.9 ms"
	idx := strings.Index(bodyBefore, oldSeg)
	if idx <= 0 || idx == len(bodyBefore)/2 || idx+len(oldSeg) >= len(bodyBefore)-1 {
		t.Fatalf("unexpected target offset %d in len=%d", idx, len(bodyBefore))
	}
	bodyAfter := bodyBefore[:idx] + newSeg + bodyBefore[idx+len(oldSeg):]
	if len(bodyAfter) != len(bodyBefore) ||
		bodyAfter[0] != bodyBefore[0] ||
		bodyAfter[len(bodyAfter)/2] != bodyBefore[len(bodyBefore)/2] ||
		bodyAfter[len(bodyAfter)-1] != bodyBefore[len(bodyBefore)-1] {
		t.Fatal("test fixture must be strictly equal-length with identical first/mid/last bytes")
	}

	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	d.execs = map[string]discExec{} // 无 Execution 绑定
	d.msgs = []discMessage{
		{
			ID: "r_eqedit", Seq: 1, Rev: 7, Kind: "reply",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Body: bodyBefore, CreatedAt: now,
		},
	}
	d.info.MsgSeq = 1
	d.more, d.moreAfter = false, false
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()

	tt := newTester(a.build, 1200, 4200)
	settle(tt)
	origList := d.listEl
	if !tt.HasText(oldSeg) {
		t.Fatalf("expected initial cell text %q rendered", oldSeg)
	}
	hashBefore := a.discFeedHash(d)

	// 原地等长替换中段正文且保持 Rev 不变
	d.msgs[0].Body = bodyAfter
	hashAfter := a.discFeedHash(d)
	if hashAfter == hashBefore {
		t.Fatal("discFeedHash did not change after equal-length mid-body edit")
	}
	a.markDiscDirty()
	settle(tt)

	if d.listEl != origList {
		t.Fatal("listEl recreated on equal-length mid-body edit")
	}
	if !tt.HasText(newSeg) || tt.HasText(oldSeg) {
		t.Fatalf("chunked markdown did not refresh equal-length mid-body edit: hasNew=%v hasOld=%v", tt.HasText(newSeg), tt.HasText(oldSeg))
	}
}

// TestDiscMDChunkStreamingViaExecByReplyFallback 验证 P2-2：
// 当 reply 消息未填 msg.Execution、仅通过 d.execs[id].Reply == msg.ID（d.execByReply）关联活跃执行时，
// 流式运行期间保持单行不拆分，执行完成并刷新索引后平滑切分为多块。
func TestDiscMDChunkStreamingViaExecByReplyFallback(t *testing.T) {
	now := time.Now()
	longBody := make8KLongMarkdownReport("BYREPLY")

	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	d.execs = map[string]discExec{
		"x_by_reply": {ID: "x_by_reply", Member: "mb1", Message: "u_br", Reply: "r_by_reply", State: "running", CreatedAt: now},
	}
	d.msgs = []discMessage{
		{ID: "u_br", Seq: 1, Kind: "user", Body: "按 Reply 字段关联执行", Target: "mb1", CreatedAt: now},
		{ID: "r_by_reply", Seq: 2, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "", Body: longBody, CreatedAt: now},
	}
	d.info.MsgSeq = 2
	d.more, d.moreAfter = false, false
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()

	if !d.isMessageStreaming(d.msgs[1]) {
		t.Fatal("expected isMessageStreaming=true via execByReply fallback when msg.Execution is empty")
	}
	tt := newTester(a.build, 1200, 760)
	settle(tt)
	origList := d.listEl
	itemsWhileRunning, _ := buildDiscFeedItems(d, "", nil)
	for _, it := range itemsWhileRunning {
		if it.kind == "msg_md" {
			t.Fatalf("reply streaming via execByReply must not split while running: %+v", it)
		}
	}

	x := d.execs["x_by_reply"]
	x.State = "done"
	d.execs["x_by_reply"] = x
	d.invalidateIndex()
	a.markDiscDirty()
	settle(tt)

	if d.listEl != origList {
		t.Fatal("listEl recreated on execByReply streaming->done transition")
	}
	if d.isMessageStreaming(d.msgs[1]) {
		t.Fatal("expected isMessageStreaming=false once execByReply exec finished")
	}
	mdChunks := 0
	itemsAfter, _ := buildDiscFeedItems(d, "", nil)
	for _, it := range itemsAfter {
		if it.msg.ID == "r_by_reply" && it.kind == "msg_md" {
			mdChunks++
		}
	}
	if mdChunks == 0 {
		t.Fatal("expected r_by_reply to split into msg_md chunks after completion")
	}
}

// TestDiscMDChunkLastChunkReportAndAttachmentThumbRelay 验证 P2-3(1)：
// 带 Report 与真实 PNG 附件的分块长消息在后台缩略图解码完成（a.discThumbs.ver++）与附件文件被删后，
// d.listEl 保持同一实例、仅末块重建刷新，首块与中间续块零重建。
func TestDiscMDChunkLastChunkReportAndAttachmentThumbRelay(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	rel := "att/chart.png"
	abs := filepath.Join(dir, rel)
	writeSmallTestPNG(t, abs, color.RGBA{R: 40, G: 160, B: 220, A: 255})

	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	d.info.ProjectID = ""
	d.info.ProjectPath = dir
	d.execs = map[string]discExec{}
	d.msgs = []discMessage{
		{
			ID: "r_att", Seq: 1, Kind: "reply",
			AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
			Body:        make8KLongMarkdownReport("ATT"),
			Report:      filepath.Join(dir, "report.md"),
			Attachments: []discAttachment{{ID: "att1", Name: "chart.png", Path: rel, Size: 128}},
			CreatedAt:   now,
		},
	}
	d.info.MsgSeq = 1
	d.more, d.moreAfter = false, false
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()

	items, _ := buildDiscFeedItems(d, "", nil)
	var chunkKeys []string
	for _, it := range items {
		if it.msg.ID == "r_att" {
			chunkKeys = append(chunkKeys, discListItemKey(it))
		}
	}
	if len(chunkKeys) < 6 {
		t.Fatalf("expected >= 6 chunks for r_att, got %d", len(chunkKeys))
	}
	lastKey := chunkKeys[len(chunkKeys)-1]

	// 先占满并发解码槽，确保首帧稳定挂载未解码占位态（避免小 PNG 在 newTester 阶段提前解完）。
	a.discThumbs.busy = discThumbBusy

	// 足够高视口同时挂载首/中/末全部块
	tt := newTester(a.build, 1200, 4200)
	settle(tt)
	origList := d.listEl
	if origList == nil || !origList.Valid() {
		t.Fatal("expected mounted listEl")
	}
	if th := a.discThumbs.m[abs]; th != nil && th.bm != nil {
		t.Fatal("expected thumbnail still undecoded while busy slots are full")
	}

	built := map[string]int{}
	a.disc.onDiscRowBuild = func(key string) { built[key]++ }
	defer func() { a.disc.onDiscRowBuild = nil }()

	// 1. 释放解码并发槽并推进 discThumbs.ver，触发真实后台 PNG 缩略图接力解码：
	//    d.listEl 保持同一实例，仅末块重建刷新，首块与中间续块零重建。
	a.discThumbs.busy = 0
	a.discThumbs.ver++
	a.markDiscDirty()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		tt.Frame()
		if th := a.discThumbs.m[abs]; th != nil && th.bm != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.runPending()
	tt.Frame()
	if th := a.discThumbs.m[abs]; th == nil || th.bm == nil {
		t.Fatalf("expected decoded PNG thumbnail for last-chunk attachment, got %+v", th)
	}
	if d.listEl != origList {
		t.Fatal("listEl recreated on last-chunk thumbnail decode")
	}
	if built[lastKey] != 1 {
		t.Fatalf("expected last chunk %s rebuilt once after thumbnail decoded, got built=%v", lastKey, built)
	}
	for _, k := range chunkKeys[:len(chunkKeys)-1] {
		if built[k] > 0 {
			t.Fatalf("non-last chunk %s unexpectedly rebuilt on thumbnail decode: %v", k, built)
		}
	}

	// 2. 删除附件文件并清 statCache：仍仅末块重建并展示缺失提示，首/中块零重建
	clear(built)
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	clear(d.statCache)
	a.markDiscDirty()
	tt.Frame()
	if d.listEl != origList {
		t.Fatal("listEl recreated on last-chunk attachment missing")
	}
	if built[lastKey] != 1 {
		t.Fatalf("expected last chunk %s rebuilt once on attachment removal, got built=%v", lastKey, built)
	}
	for _, k := range chunkKeys[:len(chunkKeys)-1] {
		if built[k] > 0 {
			t.Fatalf("non-last chunk %s unexpectedly rebuilt on attachment removal: %v", k, built)
		}
	}
	if !tt.HasText(L().DiscAttachmentMissing()) {
		t.Fatalf("expected missing attachment hint on last chunk; texts=%v", tt.Texts())
	}
}

// TestDiscMDChunkTaskListCheckboxesAcrossChunks 验证 P2-3(2)：
// 超长无序与有序任务列表（- [x] / - [ ] 与 1. [x] / 2. [ ]）跨 chunk 拆段后，
// 每项勾选态（mdItem.check）完整保留且文本左缘与未拆分版本像素对齐（<= 1px）。
func TestDiscMDChunkTaskListCheckboxesAcrossChunks(t *testing.T) {
	now := time.Now()
	var sb strings.Builder
	sb.WriteString("## 任务清单跨块验证\n\n")
	for i := 1; i <= 14; i++ {
		mark := " "
		if i%2 == 1 {
			mark = "x"
		}
		fmt.Fprintf(&sb, "- [%s] 无序任务项 #%02d：核对拆段勾选态与复选框对齐\n", mark, i)
	}
	sb.WriteString("\n### 有序任务清单\n\n")
	for i := 1; i <= 12; i++ {
		mark := " "
		if i%2 == 0 {
			mark = "x"
		}
		fmt.Fprintf(&sb, "%d. [%s] 有序任务项 #%02d：核对序号与复选框对齐\n", i, mark, i)
	}
	body := sb.String()

	// 1. 校验拆段后的 mdItem.check 完整无损
	chunks := splitMDBlocks(parseMarkdown(body))
	if len(chunks) < 4 {
		t.Fatalf("expected task list report split into >= 4 chunks, got %d", len(chunks))
	}
	var unordChecks, ordChecks []int8
	for _, ch := range chunks {
		for _, bl := range ch.blocks {
			if bl.kind != mdList {
				continue
			}
			for _, it := range bl.items {
				if bl.ordered {
					ordChecks = append(ordChecks, it.check)
				} else {
					unordChecks = append(unordChecks, it.check)
				}
			}
		}
	}
	if len(unordChecks) != 14 || len(ordChecks) != 12 {
		t.Fatalf("task item counts mismatch: unordered=%d ordered=%d", len(unordChecks), len(ordChecks))
	}
	for i, c := range unordChecks {
		want := int8(1)
		if (i+1)%2 == 1 {
			want = 2
		}
		if c != want {
			t.Fatalf("unordered task #%d check=%d want %d", i+1, c, want)
		}
	}
	for i, c := range ordChecks {
		want := int8(1)
		if (i+1)%2 == 0 {
			want = 2
		}
		if c != want {
			t.Fatalf("ordered task #%d check=%d want %d", i+1, c, want)
		}
	}

	// 2. 校验拆分 vs 未拆分渲染的水平 X 对齐与相对 Y 偏移一致（<= 1px）
	measure := func(disableChunk bool) map[string]ui.Rect {
		a := previewApp(t)
		previewDiscussion(a)
		d := a.disc.d
		d.disableMDChunk = disableChunk
		d.execs = map[string]discExec{}
		d.msgs = []discMessage{
			{ID: "r_task", Seq: 1, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Body: body, CreatedAt: now},
		}
		d.info.MsgSeq = 1
		d.more, d.moreAfter = false, false
		a.disc.panel, a.state.SidebarHidden = false, true
		a.disc.stickBottom()

		tt := newTester(a.build, 1200, 2800)
		settle(tt)
		probes := []string{
			"无序任务项 #01：核对拆段勾选态与复选框对齐",
			"无序任务项 #09：核对拆段勾选态与复选框对齐",
			"无序任务项 #14：核对拆段勾选态与复选框对齐",
			"有序任务项 #01：核对序号与复选框对齐",
			"有序任务项 #10：核对序号与复选框对齐",
			"有序任务项 #12：核对序号与复选框对齐",
		}
		out := make(map[string]ui.Rect, len(probes))
		for _, p := range probes {
			r, ok := tt.Find(p)
			if !ok {
				t.Fatalf("disableChunk=%v missing task text %q", disableChunk, p)
			}
			out[p] = r
		}
		return out
	}

	unsplit := measure(true)
	chunked := measure(false)
	anchor := "无序任务项 #01：核对拆段勾选态与复选框对齐"
	bu, bc := unsplit[anchor], chunked[anchor]
	for label, ru := range unsplit {
		rc := chunked[label]
		dx := math.Abs(float64((rc.X - bc.X) - (ru.X - bu.X)))
		dy := math.Abs(float64((rc.Y - bc.Y) - (ru.Y - bu.Y)))
		if dx > 1.0 || dy > 1.0 {
			t.Fatalf("task checkbox layout drift at %q: dx=%.2f dy=%.2f (unsplit=%+v chunked=%+v)", label, dx, dy, ru, rc)
		}
	}
}

// TestDiscMDChunkStreamingMidViewportHoldPlaceNoJump 验证 P2-3(3)：
// 当用户滚停在超长流式消息自身中段（首行已滚出视口上方、末行在视口下方）时，
// 流式结束切换为分块行后，d.listEl 保持同一实例且视口内正在阅读的文本坐标不跳动（|dy| <= 2px）。
func TestDiscMDChunkStreamingMidViewportHoldPlaceNoJump(t *testing.T) {
	now := time.Now()
	longBody := make8KLongMarkdownReport("MIDHOLD")

	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	d.execs = map[string]discExec{
		"x_mid": {ID: "x_mid", Member: "mb1", Message: "u_mid", Reply: "r_mid", State: "running", CreatedAt: now},
	}
	d.msgs = []discMessage{
		{ID: "u_mid", Seq: 1, Kind: "user", Body: "生成超长报告用于中段锚定验证", Target: "mb1", Execution: "x_mid", CreatedAt: now},
		{ID: "r_mid", Seq: 2, Kind: "reply", AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude", Execution: "x_mid", Body: longBody, CreatedAt: now},
	}
	d.info.MsgSeq = 2
	d.more, d.moreAfter = false, false
	a.disc.panel, a.state.SidebarHidden = false, true
	a.disc.stickBottom()

	tt := newTester(a.build, 1200, 760)
	settle(tt)
	view := a.disc.view
	cx, cy := view.X+view.W/2, view.Y+view.H/2
	origList := d.listEl

	// 从底部向上滚到超长流式消息自身中段，使 MIDHOLD-B15 位于视口中部，同时顶部标题滚出视口上方。
	var midText string
	var beforeRect ui.Rect
	for range 30 {
		found := false
		for _, tx := range tt.Texts() {
			if strings.Contains(tx, "MIDHOLD-B15") {
				if r, ok := tt.Find(tx); ok && r.H > 0 && r.Y >= view.Y+120 && r.Y+r.H <= view.Y+view.H-120 {
					midText = tx
					beforeRect = r
					found = true
					break
				}
			}
		}
		if found {
			break
		}
		tt.Scroll(ui.Point{X: cx, Y: cy}, 0, -200)
		tt.Frame()
	}
	settle(tt)
	if midText == "" {
		t.Fatalf("could not position MIDHOLD-B15 inside mid viewport %+v", view)
	}
	if d.follow {
		t.Fatal("expected d.follow=false while reading mid section of streaming reply")
	}
	if headerR, ok := tt.Find("MIDHOLD 线上慢帧排查总结"); ok && headerR.Y >= view.Y {
		t.Fatalf("expected message header scrolled above viewport top, got header=%+v view=%+v", headerR, view)
	}

	// 模拟流式结束：从单行平滑拆分为多块，视口中段正在阅读的文本坐标不得跳动
	x := d.execs["x_mid"]
	x.State = "done"
	d.execs["x_mid"] = x
	a.markDiscDirty()
	settle(tt)

	if d.listEl != origList {
		t.Fatal("listEl recreated when mid-viewport streaming reply finalized")
	}
	if d.follow {
		t.Fatal("mid-viewport reader unexpectedly jumped back to follow-bottom")
	}
	afterRect, ok := tt.Find(midText)
	if !ok {
		t.Fatalf("mid-viewport text %q disappeared after streaming->chunked transition", midText)
	}
	if dy := math.Abs(float64(afterRect.Y - beforeRect.Y)); dy > 2.0 {
		t.Fatalf("mid-viewport text jumped on streaming->chunked transition: beforeY=%.2f afterY=%.2f (dy=%.2f)",
			beforeRect.Y, afterRect.Y, dy)
	}
}

// BenchmarkDiscLongMarkdownScrollIn 对比 150 条长讨论中 8 KB 富 Markdown 报告（含多级标题、25 项长列表、
// 20 项有序列表、35 行代码块与 6×4 表格）首次滚入视口与连续滚动时：
// 未分块（Unsplit，单行同步排版全量 mdBlock）vs 块级虚拟化（BlockVirtualized，仅挂载视口内 chunk）的
// 单帧耗时、CoreText shaping 次数（shaped/op）、节点测量次数（measured/op）与内存分配。
func BenchmarkDiscLongMarkdownScrollIn(b *testing.B) {
	buildDisc := func(b *testing.B, disableChunk bool) (*app, *ui.Tester, float32, float32, []discMessage) {
		b.Helper()
		a := previewApp(b)
		previewDiscussion(a)
		d := a.disc.d
		d.disableMDChunk = disableChunk
		d.execs = map[string]discExec{}
		now := time.Now()
		msgs := make([]discMessage, 0, 150)
		for i := 1; i <= 150; i++ {
			if i == 130 || i == 125 || i == 120 {
				tag := fmt.Sprintf("RPT%d", i)
				msgs = append(msgs, discMessage{
					ID: fmt.Sprintf("long_%d", i), Seq: int64(i), Kind: "reply",
					AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
					Body: make8KLongMarkdownReport(tag), CreatedAt: now,
				})
			} else if i%2 == 0 {
				msgs = append(msgs, discMessage{
					ID: fmt.Sprintf("m_%d", i), Seq: int64(i), Kind: "reply",
					AuthorMember: "mb1", AuthorName: "Claude 方案", AuthorAgent: "claude",
					Body: fmt.Sprintf("第 %d 轮常规回复：已核查状态正常。", i), CreatedAt: now,
				})
			} else {
				msgs = append(msgs, discMessage{
					ID: fmt.Sprintf("m_%d", i), Seq: int64(i), Kind: "user",
					Body: fmt.Sprintf("第 %d 轮常规提问：继续跟进。", i), CreatedAt: now,
				})
			}
		}
		d.msgs = append([]discMessage(nil), msgs...)
		d.info.MsgSeq = int64(len(msgs))
		d.more, d.moreAfter = false, false
		a.disc.panel, a.state.SidebarHidden = false, true
		a.disc.stickBottom()

		tt := newTester(a.build, 1280, 800)
		for range 4 {
			tt.Frame()
		}
		r := a.disc.view
		if r.W <= 0 || r.H <= 0 {
			r = ui.Rect{X: 120, Y: 100, W: 1000, H: 600}
		}
		return a, tt, r.X + r.W/2, r.Y + r.H/2, msgs
	}

	// 1. 首次滚入视口（单帧挂载 8 KB 长报告）
	runFirstScrollIn := func(b *testing.B, disableChunk bool) {
		a, tt, _, _, baseMsgs := buildDisc(b, disableChunk)
		d := a.disc.d
		// 预先解析与切分 Markdown（模拟真实已加载页面/后台预解析后的纯入屏排版热路径）
		for _, m := range baseMsgs {
			if m.Kind == "reply" {
				_ = d.cachedMarkdown(m.ID, m.Body)
				if !disableChunk {
					_ = d.cachedMarkdownChunks(m.ID, m.Body)
				}
			}
		}
		items, _ := buildDiscFeedItems(d, "", nil)
		targetIdx := -1
		for i, it := range items {
			if it.kind == "msg" && it.msg.ID == "long_130" {
				targetIdx = i
				break
			}
		}
		if targetIdx < 0 {
			b.Fatal("target long_130 not found")
		}

		var totalShaped, totalMeasured, totalRows int64
		counting := false
		a.disc.onDiscRowBuild = func(string) {
			if counting {
				totalRows++
			}
		}
		defer func() { a.disc.onDiscRowBuild = nil }()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			counting = false
			// 回到讨论底部使 long_130 卸载出视口，并清空表格测宽缓存以复现真实首次入屏
			d.listEl.ScrollToEnd()
			for range 2 {
				tt.Frame()
			}
			for _, bl := range d.md["long_130"] {
				if bl.size != nil {
					*bl.size = mdTableSize{}
				}
			}
			before := tt.Stats()
			counting = true
			b.StartTimer()

			// 模拟单帧滚入 8 KB 长报告（挂载视口内行并同步排版）
			d.listEl.ScrollTo(targetIdx, 0)
			tt.Frame()

			b.StopTimer()
			counting = false
			after := tt.Stats()
			totalShaped += int64(after.Shaped - before.Shaped)
			totalMeasured += int64(after.Measured - before.Measured)
		}
		b.ReportMetric(float64(totalShaped)/float64(b.N), "shaped/op")
		b.ReportMetric(float64(totalMeasured)/float64(b.N), "measured/op")
		b.ReportMetric(float64(totalRows)/float64(b.N), "rows/op")
	}

	// 2. 连续向上滚动完整穿越 8 KB 长报告（从离屏远端 m_146 出发，连续 14 步滚轮穿越未挂载的 long_130，
	// 对比未分块单帧入屏尖峰 peak_shaped/frame 与块级虚拟化平滑分摊后的单帧峰值）。
	runContinuousScroll := func(b *testing.B, disableChunk bool) {
		a, tt, cx, cy, baseMsgs := buildDisc(b, disableChunk)
		d := a.disc.d
		for _, m := range baseMsgs {
			if m.Kind == "reply" {
				_ = d.cachedMarkdown(m.ID, m.Body)
				if !disableChunk {
					_ = d.cachedMarkdownChunks(m.ID, m.Body)
				}
			}
		}
		items, _ := buildDiscFeedItems(d, "", nil)
		startIdx := -1
		for i, it := range items {
			if it.kind == "msg" && it.msg.ID == "m_146" {
				startIdx = i
				break
			}
		}
		if startIdx < 0 {
			b.Fatal("start anchor m_146 not found")
		}

		var peakShaped, peakFrameNs, totalShaped, totalMeasured int64
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			// 先滚回远端 m_146（距 long_130 超过 15 行，确保 Unsplit 与 BlockVirtualized 均未预挂载 long_130）。
			d.listEl.ScrollTo(startIdx, 0)
			for range 2 {
				tt.Frame()
			}
			for _, id := range []string{"long_130", "long_125", "long_120"} {
				for _, bl := range d.md[id] {
					if bl.size != nil {
						*bl.size = mdTableSize{}
					}
				}
			}
			b.StartTimer()

			var iterPeakShaped, iterPeakNs int64
			for range 14 {
				before := tt.Stats()
				t0 := time.Now()
				tt.Scroll(ui.Point{X: cx, Y: cy}, 0, -300)
				tt.Frame()
				dt := time.Since(t0).Nanoseconds()
				after := tt.Stats()
				ds := int64(after.Shaped - before.Shaped)
				dm := int64(after.Measured - before.Measured)
				totalShaped += ds
				totalMeasured += dm
				if ds > iterPeakShaped {
					iterPeakShaped = ds
				}
				if dt > iterPeakNs {
					iterPeakNs = dt
				}
			}
			b.StopTimer()
			peakShaped += iterPeakShaped
			peakFrameNs += iterPeakNs
		}
		b.ReportMetric(float64(peakFrameNs)/float64(b.N)/1e6, "peak_ms/frame")
		b.ReportMetric(float64(peakShaped)/float64(b.N), "peak_shaped/frame")
		b.ReportMetric(float64(totalShaped)/float64(b.N), "shaped/op")
		b.ReportMetric(float64(totalMeasured)/float64(b.N), "measured/op")
	}

	b.Run("FirstScrollIn/Unsplit", func(b *testing.B) { runFirstScrollIn(b, true) })
	b.Run("FirstScrollIn/BlockVirtualized", func(b *testing.B) { runFirstScrollIn(b, false) })
	b.Run("ContinuousScroll/Unsplit", func(b *testing.B) { runContinuousScroll(b, true) })
	b.Run("ContinuousScroll/BlockVirtualized", func(b *testing.B) { runContinuousScroll(b, false) })
}
