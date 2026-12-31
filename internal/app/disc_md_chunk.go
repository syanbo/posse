package app

import (
	"hash/maphash"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

const (
	// discFeedRowGap 替代 ui.List 统一 Gap(12)，使同消息内连续分块行之间可精确贴合为 0px 接缝。
	discFeedRowGap = 12
	// discMDVirtThreshold 触发超长 Markdown 块级虚拟化的最小排版权重阈值（估算 text-layout 单元数）。
	// 普通短/中消息（含小列表或单张常规表格）低于等于此阈值，保持单行渲染与完整跨段拖选体验。
	discMDVirtThreshold = 16
	// discMDChunkMaxWeight 单个虚拟化分块的目标排版权重上限，确保单分块首次入屏 CoreText 排版远低于 16ms。
	discMDChunkMaxWeight = 8
)

// discMDGapKind 描述分块消息相邻 chunk 之间的语义块间距，与 mdView.page / mdView.list 规则一一对应。
type discMDGapKind uint8

const (
	discMDGapNone discMDGapKind = iota
	discMDGapListItem
	discMDGapRule
	discMDGapPara
	discMDGapHeading
)

// discMDChunk 是长 Markdown 消息经块切分器生成的一个独立虚拟列表分块。
type discMDChunk struct {
	blocks []mdBlock
	topGap discMDGapKind
	sig    uint64
}

// mdGapBetweenBlocks 返回两个相邻顶层块在 mdView.page 中的间距类型（标题前 > 分隔线旁 > 普通块）。
func mdGapBetweenBlocks(prev, next mdBlock) discMDGapKind {
	if next.kind == mdHeading {
		return discMDGapHeading
	}
	if next.kind == mdRule || prev.kind == mdRule {
		return discMDGapRule
	}
	return discMDGapPara
}

// mdBlockWeight 估算单个 mdBlock 首次入屏排版时产生的 text-layout/shaping 单元权重。
func mdBlockWeight(b mdBlock) int {
	switch b.kind {
	case mdPara:
		w := 1
		totalBytes := 0
		for _, in := range b.inlines {
			totalBytes += len(in.text)
		}
		if totalBytes > 600 {
			w += totalBytes / 600
		}
		return w
	case mdHeading, mdRule:
		return 1
	case mdCode:
		lines := strings.Count(b.code, "\n") + 1
		w := 2 + lines/8
		if len(b.code) > 800 {
			w = max(w, 2+len(b.code)/400)
		}
		return w
	case mdTable:
		cells := 0
		for _, row := range b.rows {
			cells += len(row)
		}
		return max(2, cells)
	case mdQuote:
		w := 0
		if b.alert != alertNone {
			w++
		}
		for _, sub := range b.blocks {
			w += mdBlockWeight(sub)
		}
		return max(1, w)
	case mdList:
		w := 0
		for _, it := range b.items {
			w += mdListItemWeight(b.ordered, it)
		}
		return max(1, w)
	case mdMeta:
		return max(1, len(b.meta)*2)
	default:
		w := 1
		for _, sub := range b.blocks {
			w += mdBlockWeight(sub)
		}
		return w
	}
}

func mdListItemWeight(ordered bool, it mdItem) int {
	w := 0
	if ordered {
		// 有序列表每项额外渲染一个 ui.Text 序号标记。
		w++
	}
	for _, sub := range it.blocks {
		w += mdBlockWeight(sub)
	}
	return max(1, w)
}

func mdBlocksWeight(blocks []mdBlock) int {
	total := 0
	for _, b := range blocks {
		total += mdBlockWeight(b)
	}
	return total
}

// splitMDBlocks 将超过复杂度阈值的 Markdown 块序列切分为多个紧凑 chunk：
//   - 低于阈值或切分后不足 2 块时返回 nil（沿用单行渲染）；
//   - 超大顶层 mdList 按项拆成连续子 mdList，保持 ordered、递进 start 与统一序号栏宽（minMarkerChars）；
//   - 超大表格与长代码块保持原子语义，不拆破单表或单代码块。
func splitMDBlocks(blocks []mdBlock) []discMDChunk {
	if len(blocks) == 0 || mdBlocksWeight(blocks) <= discMDVirtThreshold {
		return nil
	}
	var chunks []discMDChunk
	var cur []mdBlock
	curWeight := 0
	curGap := discMDGapNone
	var prevBlock mdBlock
	hasPrev := false

	flush := func() {
		if len(cur) == 0 {
			return
		}
		chunks = append(chunks, discMDChunk{
			blocks: cur,
			topGap: curGap,
			sig:    hashMDBlocks(cur),
		})
		cur = nil
		curWeight = 0
		curGap = discMDGapNone
	}

	for _, b := range blocks {
		w := mdBlockWeight(b)
		gap := discMDGapNone
		if hasPrev {
			gap = mdGapBetweenBlocks(prevBlock, b)
		}

		// 超大顶层列表按项拆段：跨 chunk 延续时用 discMDGapListItem（gapEm(4)），并统一序号栏宽。
		if b.kind == mdList && len(b.items) > 1 && w > discMDChunkMaxWeight {
			minMarker := b.minMarkerChars
			if b.ordered {
				for idx := range b.items {
					minMarker = max(minMarker, len(listNumber(b.start+idx, 0))+1)
				}
			}
			j := 0
			firstSeg := true
			for j < len(b.items) {
				firstW := mdListItemWeight(b.ordered, b.items[j])
				if len(cur) > 0 && (curWeight >= discMDChunkMaxWeight || curWeight+firstW > discMDChunkMaxWeight) {
					flush()
					if firstSeg {
						curGap = gap
					} else {
						curGap = discMDGapListItem
					}
				} else if len(cur) == 0 {
					if firstSeg {
						curGap = gap
					} else {
						curGap = discMDGapListItem
					}
				}
				segStart := j
				for j < len(b.items) {
					iw := mdListItemWeight(b.ordered, b.items[j])
					if j > segStart && curWeight+iw > discMDChunkMaxWeight {
						break
					}
					curWeight += iw
					j++
				}
				sub := b
				sub.items = b.items[segStart:j]
				sub.start = b.start + segStart
				sub.minMarkerChars = minMarker
				cur = append(cur, sub)
				prevBlock = sub
				hasPrev = true
				firstSeg = false
				if j < len(b.items) {
					flush()
				}
			}
			continue
		}

		if len(cur) > 0 && (curWeight >= discMDChunkMaxWeight || curWeight+w > discMDChunkMaxWeight || (b.kind == mdHeading && curWeight >= discMDChunkMaxWeight-1)) {
			flush()
			curGap = gap
		} else if len(cur) == 0 {
			curGap = gap
		}
		cur = append(cur, b)
		curWeight += w
		prevBlock = b
		hasPrev = true
	}
	flush()

	if len(chunks) <= 1 {
		return nil
	}
	return chunks
}

func hashMDBlocks(blocks []mdBlock) uint64 {
	h := discHashOffset64
	mixMDBlocks(&h, blocks)
	return h
}

func mixMDBlocks(h *uint64, blocks []mdBlock) {
	discHashU64(h, uint64(len(blocks)))
	for i := range blocks {
		b := &blocks[i]
		discHashU64(h, uint64(b.kind))
		discHashU64(h, uint64(b.level))
		discHashBool(h, b.ordered)
		discHashU64(h, uint64(b.start))
		discHashU64(h, uint64(b.minMarkerChars))
		discHashStr(h, b.lang)
		discHashStr(h, b.code)
		discHashU64(h, uint64(b.alert))
		discHashStr(h, b.alertTitle)
		discHashBool(h, b.alertInline)
		discHashU64(h, uint64(b.textAlign))
		mixMDInlines(h, b.inlines)
		if len(b.blocks) > 0 {
			mixMDBlocks(h, b.blocks)
		}
		if len(b.items) > 0 {
			discHashU64(h, uint64(len(b.items)))
			for j := range b.items {
				discHashU64(h, uint64(b.items[j].check))
				mixMDBlocks(h, b.items[j].blocks)
			}
		}
		if len(b.rows) > 0 {
			discHashU64(h, uint64(len(b.rows)))
			for r := range b.rows {
				discHashU64(h, uint64(len(b.rows[r])))
				for c := range b.rows[r] {
					mixMDInlines(h, b.rows[r][c])
				}
			}
			for _, al := range b.align {
				discHashU64(h, uint64(al))
			}
		}
		if len(b.meta) > 0 {
			discHashU64(h, uint64(len(b.meta)))
			for j := range b.meta {
				discHashU64(h, uint64(b.meta[j].depth))
				discHashStr(h, b.meta[j].key)
				discHashStr(h, b.meta[j].value)
			}
		}
	}
}

func mixMDInlines(h *uint64, ins []mdInline) {
	discHashU64(h, uint64(len(ins)))
	for i := range ins {
		discHashStr(h, ins[i].text)
		discHashU64(h, uint64(ins[i].style))
		discHashStr(h, ins[i].url)
	}
}

// isMessageStreaming 报告该消息关联的执行是否仍在活跃运行或待执行，流式写入期间保持单行动态渲染。
// delegate 消息落库即定稿，其 msg.Execution 指向下游被委派成员的执行而非自身正文流式写入，不视作流式。
func (d *discDetail) isMessageStreaming(msg discMessage) bool {
	if d == nil || len(d.execs) == 0 || msg.Kind != "reply" {
		return false
	}
	if msg.Execution != "" {
		if x, ok := d.execs[msg.Execution]; ok && x.Message != msg.ID && (store.ExecActive(x.State) || store.ExecPending(x.State)) {
			return true
		}
	}
	d.ensureExecIndex()
	if execID := d.execByReply[msg.ID]; execID != "" {
		if x, ok := d.execs[execID]; ok && x.Message != msg.ID && (store.ExecActive(x.State) || store.ExecPending(x.State)) {
			return true
		}
	}
	return false
}

// discShouldChunkMessage 报告一条消息是否满足块级虚拟化前置条件：
// 仅对无外部卡片、非流式且有正文的 reply / delegate 生效。
func discShouldChunkMessage(d *discDetail, msg discMessage) bool {
	if d == nil || d.disableMDChunk {
		return false
	}
	if msg.Card != nil {
		return false
	}
	if msg.Kind != "reply" && msg.Kind != "delegate" {
		return false
	}
	if strings.TrimSpace(msg.Body) == "" {
		return false
	}
	if d.isMessageStreaming(msg) {
		return false
	}
	return true
}

// cachedMarkdownChunks 返回消息的虚拟化分块结果并按正文缓存；不满足阈值或不足 2 块时返回 nil。
func (d *discDetail) cachedMarkdownChunks(id, raw string) []discMDChunk {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	// 少于 3 个换行符的短消息最多 1-4 块，跳过离屏解析开销。
	if strings.Count(trimmed, "\n") < 3 {
		return nil
	}
	if d == nil || id == "" {
		return splitMDBlocks(parseMarkdown(trimmed))
	}
	if d.mdChunks != nil && d.mdBody != nil && d.mdBody[id] == trimmed {
		if chunks, ok := d.mdChunks[id]; ok {
			return chunks
		}
	}
	blocks := d.cachedMarkdown(id, trimmed)
	chunks := splitMDBlocks(blocks)
	if d.mdChunks == nil {
		d.mdChunks = map[string][]discMDChunk{}
	}
	d.mdChunks[id] = chunks
	return chunks
}

// appendDiscFeedItem 将单条消息投影进虚拟列表项切片：超长非流式 Markdown 拆为首行（保留 msg.ID）+ 续行（msg_md）。
func appendDiscFeedItem(d *discDetail, out []discListItem, it discListItem) []discListItem {
	if it.kind != "msg" || !discShouldChunkMessage(d, it.msg) {
		return append(out, it)
	}
	chunks := d.cachedMarkdownChunks(it.msg.ID, it.msg.Body)
	if len(chunks) <= 1 {
		return append(out, it)
	}
	first := it
	first.mdChunkIdx = 0
	first.mdChunkCount = len(chunks)
	first.mdBlocks = chunks[0].blocks
	first.mdChunkSig = chunks[0].sig
	out = append(out, first)
	for i := 1; i < len(chunks); i++ {
		out = append(out, discListItem{
			kind:         "msg_md",
			msg:          it.msg,
			turnIdx:      it.turnIdx,
			mdChunkIdx:   i,
			mdChunkCount: len(chunks),
			mdBlocks:     chunks[i].blocks,
			mdTopGap:     chunks[i].topGap,
			mdChunkSig:   chunks[i].sig,
		})
	}
	return out
}

// discMessageMDChunkRowLive 渲染超长 Markdown 回复的续行分块（idx >= 1）：
// 与首行完全同缩进、同卡片边界、同 flashSel 同步高亮与同右键菜单，末块承接报告/附件/回复尾注或委派执行卡。
func (a *app) discMessageMDChunkRowLive(d *discDetail, it discListItem, flashSel *ui.Selector[string]) {
	t, p := curPalette()
	b := &a.disc
	msg := it.msg
	archived := !d.writable()
	isLast := it.mdChunkIdx == it.mdChunkCount-1

	rowPadBottom := float32(0)
	rowRadius := style.Radius(0)
	if isLast {
		rowPadBottom = 4
		rowRadius = style.Radius(0, 0, rControl, rControl)
	}
	row := ui.Row().Key(discListItemKey(it)).Style(
		style.Gap(12), style.Align(style.Start),
		style.Padding(0, discMessagePadX, rowPadBottom, discMessagePadX),
		rowRadius,
	)
	if flashSel != nil {
		msgID := msg.ID
		markColor := p.mark
		row.Style(style.Background(func() style.Color {
			if flashSel.Is(msgID) {
				return markColor
			}
			return style.Transparent
		}))
	} else if b.flash == msg.ID {
		row.Style(style.Background(p.mark))
	}

	mv := a.withMDPreviewHooks(mdView{size: a.mdSize(), thinRule: true, mentions: a.discMentionHighlight(d, t, p, true)}, "", nil)
	topGap := mv.chunkGap(it.mdTopGap)
	cardPadBottom := float32(0)
	cardRadius := style.Radius(0)
	cardBorder := style.BorderWidth(0, hairline, 0, hairline)
	if isLast {
		cardPadBottom = 12
		cardRadius = style.Radius(0, 0, rCard, rCard)
		cardBorder = style.BorderWidth(0, hairline, hairline, hairline)
	}

	row.Children(func() {
		// 左侧与首行头像等宽占位，保证卡片左缘像素级对齐。
		ui.Box().Style(style.Width(tileMedium()), style.NoShrink(true))
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MaxWidth(style.Percent(82)), style.MinWidth(0)).Children(func() {
			ui.Column().Style(style.MaxWidth(discLeftCardMaxW()), style.MinWidth(0), style.Gap(6)).Children(func() {
				ui.Column().Style(
					style.Gap(8), style.Padding(topGap, 16, cardPadBottom, 16), cardRadius,
					style.Background(p.card), cardBorder, style.BorderColor(p.line),
					style.MinWidth(0),
				).Children(func() {
					bodyEl := ui.Column().Key("body-md-" + discListItemKey(it)).Selectable()
					bodyEl.Children(func() {
						mv.page(it.mdBlocks)
					})
					a.discMessageContextMenu(bodyEl, d, msg, archived)
					if isLast {
						a.discMessageTailChips(d, msg)
						if msg.Kind == "reply" {
							a.discReplyFooter(d, msg)
						}
					}
				})
				if isLast && msg.Kind == "delegate" {
					if xs := d.execsFor(msg.ID, msg.targetList()); len(xs) > 0 {
						ui.Column().Style(style.Gap(6)).Children(func() {
							for _, x := range xs {
								a.execCard(d, x, len(xs) > 1)
							}
						})
					}
				}
			})
		})
	})
	a.discMessageContextMenu(row, d, msg, archived)
}

// discFeedBodySeed 为非流式 reply/delegate 正文全量零分配哈希提供进程内稳定种子，
// 确保等长中段正文更新 100% 触发 discFeedHash 失效与分块重切分，且不影响流式消息热路径。
var discFeedBodySeed = maphash.MakeSeed()

func discFeedBodyHash(h *uint64, body string) {
	discHashU64(h, uint64(len(body)))
	discHashU64(h, maphash.String(discFeedBodySeed, body))
}

func discHashF32(h *uint64, v float32) {
	discHashU64(h, uint64(math.Float32bits(v)))
}
