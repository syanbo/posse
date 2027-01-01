package app

import (
	"hash/maphash"
	"math"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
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

// chunkPos 标识机器人消息分块在整条消息中的相对位置，用于统一驱动首块、中块与末块的外框与圆角拼合。
type chunkPos uint8

const (
	chunkSingle chunkPos = iota // 未拆分单行消息
	chunkFirst                  // 分块首行（idx == 0）
	chunkMiddle                 // 分块中间行（0 < idx < count-1）
	chunkLast                   // 分块末行（idx == count-1）
)

// discBotChrome 描述机器人消息容器在 1:1 直聊（无框全宽）与飞书群方案 A（p.botCard 细线无缝卡片）下的统一几何与外观。
type discBotChrome struct {
	hasCardFrame bool
	rowPadTop    float32
	rowPadBottom float32
	rowRadius    style.Attr
	cardPadTop   float32
	cardPadX     float32
	cardPadBot   float32
	cardRadius   style.Attr
	cardBg       style.Color
	cardBorder   style.Attr
	cardBorderC  style.Color
}

// discBotChunkChrome 统一计算首块（discMessageRowChunkLive）与续块（discMessageMDChunkRowLive）的外观参数：
//   - 1:1 模式无外框铺满 760pt 版心；
//   - 飞书群方案 A 首/中/末块无缝拼合 p.botCard 背景、hairline 边框与上/无/下圆角（块间零双边框、零额外缝隙）。
func discBotChunkChrome(isDirect1on1 bool, pos chunkPos) discBotChrome {
	var p palette
	if ui.InWindow() {
		_, p = curPalette()
	} else {
		p = colors(posseTheme(false))
	}
	var ch discBotChrome
	switch pos {
	case chunkSingle:
		ch.rowPadTop, ch.rowPadBottom = 4, 4
		ch.rowRadius = style.Radius(rControl)
	case chunkFirst:
		ch.rowPadTop, ch.rowPadBottom = 4, 0
		ch.rowRadius = style.Radius(rControl, rControl, 0, 0)
	case chunkMiddle:
		ch.rowPadTop, ch.rowPadBottom = 0, 0
		ch.rowRadius = style.Radius(0)
	case chunkLast:
		ch.rowPadTop, ch.rowPadBottom = 0, 4
		ch.rowRadius = style.Radius(0, 0, rControl, rControl)
	}
	if isDirect1on1 {
		ch.hasCardFrame = false
		ch.cardPadX = 2
		ch.cardBg = style.Transparent
		ch.cardBorder = style.BorderWidth(0)
		ch.cardBorderC = style.Transparent
		ch.cardRadius = style.Radius(0)
		switch pos {
		case chunkSingle:
			ch.cardPadTop, ch.cardPadBot = 4, 4
		case chunkFirst:
			ch.cardPadTop, ch.cardPadBot = 4, 0
		case chunkMiddle:
			ch.cardPadTop, ch.cardPadBot = 0, 0
		case chunkLast:
			ch.cardPadTop, ch.cardPadBot = 0, 4
		}
		return ch
	}

	ch.hasCardFrame = true
	ch.cardPadX = 16
	ch.cardBg = p.botCard
	ch.cardBorderC = p.line
	switch pos {
	case chunkSingle:
		ch.cardPadTop, ch.cardPadBot = 12, 12
		ch.cardRadius = style.Radius(rCard)
		ch.cardBorder = style.BorderWidth(hairline)
	case chunkFirst:
		ch.cardPadTop, ch.cardPadBot = 12, 0
		ch.cardRadius = style.Radius(rCard, rCard, 0, 0)
		ch.cardBorder = style.BorderWidth(hairline, hairline, 0, hairline)
	case chunkMiddle:
		ch.cardPadTop, ch.cardPadBot = 0, 0
		ch.cardRadius = style.Radius(0)
		ch.cardBorder = style.BorderWidth(0, hairline, 0, hairline)
	case chunkLast:
		ch.cardPadTop, ch.cardPadBot = 0, 12
		ch.cardRadius = style.Radius(0, 0, rCard, rCard)
		ch.cardBorder = style.BorderWidth(0, hairline, hairline, hairline)
	}
	return ch
}

// discMarkdownBaseDir 返回讨论消息解析相对文件路径时的本机基准目录，严格通过 windowOwner() 查找本机工作区。
func (a *app) discMarkdownBaseDir(d *discDetail, msg discMessage) string {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if d == nil {
		return ""
	}
	if msg.Execution != "" {
		if x, ok := d.execs[msg.Execution]; ok && x.WorkspaceID != "" {
			if w := owner.workspace(x.WorkspaceID); w != nil && w.Path != "" {
				return w.Path
			}
		}
	}
	if msg.AuthorMember != "" {
		if mem := d.member(msg.AuthorMember); mem != nil && mem.WorkspaceID != "" {
			if w := owner.workspace(mem.WorkspaceID); w != nil && w.Path != "" {
				return w.Path
			}
		}
	}
	if d.info.WorkspaceID != "" {
		if w := owner.workspace(d.info.WorkspaceID); w != nil && w.Path != "" {
			return w.Path
		}
	}
	return owner.discAttachmentRoot(d)
}

func resolveDiscLocalPath(baseDir, relOrAbs string) string {
	p := strings.TrimSpace(relOrAbs)
	if p == "" {
		return ""
	}
	if p == "~" && homeDir != "" {
		p = homeDir
	} else if strings.HasPrefix(p, "~/") && homeDir != "" {
		p = filepath.Join(homeDir, p[2:])
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if baseDir == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(baseDir, p))
}

func (a *app) openDiscMarkdownPath(abs string, line int) {
	owner := a.activateLocalOwnerView()
	if owner == nil {
		return
	}
	owner.openChangedChatFileFor("", nil, abs, line)
}

// discMarkdownTaskLink 构造讨论/机器人上下文的本机 k_[0-9a-f]{8} 任务芯片点击回调：
// 始终查本机 windowOwner().task，点击时切回本机宿主并强制 LocalFS=true 与 discussionRequest()，绝不泄漏到远端主机。
func (a *app) discMarkdownTaskLink() func(string) func() {
	if a == nil {
		return nil
	}
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	return chatTaskLinkFrom(owner.task, func(taskID string) {
		loc := a.activateLocalOwnerView()
		if loc == nil {
			return
		}
		q := loc.discussionRequest()
		loc.openChatTaskWith(taskID, chatTaskOpenOptions{
			LocalFS: true,
			Invoke:  q.invoke,
			Update:  q.update,
		})
	})
}

// discMarkdownView 构造带有完整本机文件芯片、目录判断、外链、本机任务号芯片、准确版心宽与全套放大预览钩子的 mdView。
func (a *app) discMarkdownView(d *discDetail, msg discMessage, size float32, availW float32, mentions *discMentionHighlight) mdView {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	baseDir := a.discMarkdownBaseDir(d, msg)
	var availFn func() float32
	if availW > 0 {
		w := availW
		availFn = func() float32 { return w }
	}
	mv := mdView{
		size:       size,
		thinRule:   true,
		mentions:   mentions,
		availWidth: availFn,
		fileLink: func(target string) func() {
			relOrAbs, line, ok := parseChatFileLinkTarget(target)
			if !ok {
				return nil
			}
			abs := resolveDiscLocalPath(baseDir, relOrAbs)
			if abs == "" {
				return nil
			}
			if exists, _ := owner.localChatPathInfo(abs); !exists {
				return nil
			}
			return func() {
				a.openDiscMarkdownPath(abs, line)
			}
		},
		codeFileLink: func(raw string) (string, func()) {
			if !looksLikeChatCodeFilePath(raw) {
				return "", nil
			}
			relOrAbs, line, ok := parseChatFileLinkTarget(raw)
			if !ok {
				return "", nil
			}
			abs := resolveDiscLocalPath(baseDir, relOrAbs)
			if abs == "" {
				return "", nil
			}
			exists, isDir := owner.localChatPathInfo(abs)
			if !exists {
				return "", nil
			}
			iconPath := abs
			if isDir && !strings.HasSuffix(iconPath, "/") {
				iconPath += "/"
			}
			return iconPath, func() {
				a.openDiscMarkdownPath(abs, line)
			}
		},
		pathIsDir: func(target string) bool {
			relOrAbs, _, ok := parseChatFileLinkTarget(target)
			if !ok {
				return false
			}
			abs := resolveDiscLocalPath(baseDir, relOrAbs)
			if abs == "" {
				return false
			}
			_, isDir := owner.localChatPathInfo(abs)
			return isDir
		},
		webLink: func(rawURL string) {
			safe := safeExternalCardURL(rawURL)
			if safe == "" {
				return
			}
			if c := a.uiContext(); c != nil {
				c.OpenURL(safe)
			} else {
				_ = mygo.Shell.OpenExternal(safe)
			}
		},
		taskLink: a.discMarkdownTaskLink(),
	}
	mv = a.withMDPreviewHooks(mv, "", nil)
	mv.openImage = func(src ui.ImageSource, label string, info imageInfo, absPath string) {
		var openTab func()
		if absPath != "" {
			p := absPath
			openTab = func() { a.openDiscMarkdownPath(p, 0) }
		}
		a.openInlineImageLightbox(src, label, info, absPath, openTab)
	}
	return mv
}

// discMessageMDChunkRowLive 渲染超长 Markdown 回复的续行分块（idx >= 1）：
// 由 discBotChunkChrome 与首块保持完全同版心、同外框无缝拼合、同 flashSel 同步高亮、跨块 hoverMsgSel 点亮末块悬停图标栏与同右键菜单。
func (a *app) discMessageMDChunkRowLive(d *discDetail, it discListItem, feed *discFeedState) {
	t, p := curPalette()
	b := &a.disc
	msg := it.msg
	archived := !d.writable()
	isLast := it.mdChunkIdx == it.mdChunkCount-1
	isDirect1on1 := a.discIsDirect1on1(d)
	pos := chunkMiddle
	if isLast {
		pos = chunkLast
	}
	chrome := discBotChunkChrome(isDirect1on1, pos)
	availW := max(a.transcriptWidth()-2*chrome.cardPadX, 0)
	mv := a.discMarkdownView(d, msg, a.mdSize(), availW, a.discMentionHighlight(d, t, p, true))
	topGap := mv.chunkGap(it.mdTopGap)

	a.transcriptColumn(func() {
		row := ui.Column().Key(discListItemKey(it)).Style(
			style.Width(style.Fill),
			style.Padding(chrome.rowPadTop, 0, chrome.rowPadBottom, 0),
			chrome.rowRadius,
			style.MinWidth(0),
		)
		if feed != nil && feed.flashSel != nil {
			msgID := msg.ID
			markColor := p.mark
			row.Style(style.Background(func() style.Color {
				if feed.flashSel.Is(msgID) {
					return markColor
				}
				return style.Transparent
			}))
		} else if b.flash == msg.ID {
			row.Style(style.Background(p.mark))
		}
		feed.bindHover(row, msg.ID)

		row.Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.Gap(8),
				style.Padding(topGap, chrome.cardPadX, chrome.cardPadBot, chrome.cardPadX),
				chrome.cardRadius,
				style.Background(chrome.cardBg),
				chrome.cardBorder,
				style.BorderColor(chrome.cardBorderC),
				style.MinWidth(0),
			).Children(func() {
				bodyEl := ui.Column().Key("body-md-"+discListItemKey(it)).Style(style.Width(style.Fill), style.MinWidth(0)).Selectable()
				bodyEl.Children(func() {
					mv.page(it.mdBlocks)
				})
				a.discMessageContextMenu(bodyEl, d, msg, archived)
				if isLast {
					a.discReplyDeliverables(d, msg)
					a.discMessageTailChips(d, msg)
				}
			})
			if isLast {
				a.discBotTailOutsideCard(row, d, msg, isDirect1on1, archived, feed)
				if msg.Kind == "delegate" {
					if xs := d.execsFor(msg.ID, msg.targetList()); len(xs) > 0 {
						ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Margin(6, 0, 0, 0)).Children(func() {
							for _, x := range xs {
								a.execCard(d, x, len(xs) > 1)
							}
						})
					}
				}
			}
		})
		a.discMessageContextMenu(row, d, msg, archived)
	})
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
