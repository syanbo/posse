package app

import (
	"cmp"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
	"posse/locales"
)

const (
	discChatEstimatedRowH = 140
	discAutoLoadOlderPx   = 400
	discAutoLoadOlderRows = 4
	discStreamTopPad      = 32
)

type discScrollCmd struct {
	seq         uint64
	holdPlace   bool
	scrollEnd   bool
	revealRow   int
	revealAlign style.Alignment
	smooth      bool
}

// discFeedState 承载单个持久化讨论消息流共享的响应式交互状态（高亮、跨分块悬停与波浪时间线导轨区间），
// 仅在 discMessagesPersistent 挂载期创建一次，不触发整列表重建。
type discFeedState struct {
	flashSel        *ui.Selector[string]
	hoverMsgSig     *ui.Signal[string]
	hoverMsgSel     *ui.Selector[string]
	hoverCounts     map[string]int
	turnIndexOf     func(string) int
	visibleTurnsSig *ui.Signal[chatVisibleTurnRange]
	activeTurnSig   *ui.Signal[string]
}

// bindHover 将消息行（含超长回复的首块与所有 msg_md 续块）绑定到共享悬停选择器：
// 引用计数防止指针跨分块移动时闪烁；清理阶段经 c.Post 延迟归零，杜绝 OnCleanup 内同步写信号触发 WriteInOwnedScope。
func (fs *discFeedState) bindHover(el ui.Element, msgID string) {
	if fs == nil || fs.hoverMsgSig == nil || msgID == "" || !el.Valid() {
		return
	}
	c := ui.Current()
	elemHovered := false
	pickOther := func() string {
		for id, cnt := range fs.hoverCounts {
			if cnt > 0 {
				return id
			}
		}
		return ""
	}
	el.OnHover(func(in bool) {
		if in == elemHovered {
			return
		}
		elemHovered = in
		if fs.hoverCounts == nil {
			fs.hoverCounts = map[string]int{}
		}
		if in {
			fs.hoverCounts[msgID]++
			if fs.hoverMsgSig.Peek() != msgID {
				fs.hoverMsgSig.Set(msgID)
			}
			return
		}
		if fs.hoverCounts[msgID] > 1 {
			fs.hoverCounts[msgID]--
			return
		}
		delete(fs.hoverCounts, msgID)
		if fs.hoverMsgSig.Peek() == msgID {
			fs.hoverMsgSig.Set(pickOther())
		}
	})
	ui.OnCleanup(func() {
		if !elemHovered {
			return
		}
		elemHovered = false
		if fs.hoverCounts[msgID] > 1 {
			fs.hoverCounts[msgID]--
			return
		}
		delete(fs.hoverCounts, msgID)
		if fs.hoverMsgSig.Peek() != msgID {
			return
		}
		if c != nil {
			c.Post(func() {
				if fs.hoverCounts[msgID] <= 0 && fs.hoverMsgSig.Peek() == msgID {
					fs.hoverMsgSig.Set(pickOther())
				}
			})
		}
	})
}

type discEmptyKind uint8

const (
	discEmptyNone discEmptyKind = iota
	discEmptyFilter
	discEmptyDirectBot
	discEmptyGeneric
)

type discEmptyState struct {
	kind     discEmptyKind
	text     string
	botID    string
	botName  string
	botAgent string
}

func (a *app) discEmptyStateFor(m locales.Messages, b *discBoard, d *discDetail) discEmptyState {
	if b.filter[d.key] != "" && len(d.msgs) > 0 {
		return discEmptyState{kind: discEmptyFilter, text: m.DiscFilterEmpty()}
	}
	if a.discIsDirect1on1(d) {
		a.ensureRolesLoaded()
		botID := d.effectiveBotID()
		var botName, botAgent string
		if botID != "" {
			if r := a.findGlobalRole(botID); r != nil {
				botName = strings.TrimSpace(r.Name)
				botAgent = strings.TrimSpace(r.Agent)
			}
		}
		if active := activeMembers(d); len(active) == 1 {
			if botID == "" {
				botID = active[0].BotID
			}
			if botName == "" {
				botName = strings.TrimSpace(active[0].Name)
			}
			if botAgent == "" {
				botAgent = strings.TrimSpace(active[0].Agent)
			}
		}
		if botName == "" {
			botName = strings.TrimSpace(cmp.Or(d.info.Title, agentTitle(botAgent)))
		}
		if botID != "" || botName != "" || botAgent != "" {
			return discEmptyState{
				kind:     discEmptyDirectBot,
				botID:    botID,
				botName:  botName,
				botAgent: botAgent,
			}
		}
	}
	return discEmptyState{kind: discEmptyGeneric, text: m.DiscNoMessagesHint()}
}

func discTimelineMessageTitle(it discListItem) string {
	msg := it.msg
	if msg.Card != nil {
		return oneLine(cmp.Or(strings.TrimSpace(msg.Card.Title), strings.TrimSpace(msg.Card.Subtitle), firstCleanLine(msg.Card.Body), strings.TrimSpace(msg.AuthorName)))
	}
	if it.turnHeader != nil && strings.TrimSpace(it.turnHeader.Title) != "" {
		return oneLine(it.turnHeader.Title)
	}
	pf := parseFeishuDisplayBody(msg.Body)
	return oneLine(cmp.Or(pf.Body, msg.Body))
}

func isDiscTimelineMarkerItem(it discListItem) bool {
	if it.kind != "msg" {
		return false
	}
	if it.turnHeader != nil {
		return !it.turnHeader.Silent
	}
	if it.hasTurnHeader {
		return true
	}
	if it.msg.Card != nil {
		return true
	}
	if it.msg.Kind == "user" {
		if _, isSub := isManagedSubtaskMessage(it.msg); !isSub {
			return true
		}
	}
	return false
}

// buildDiscTurnOrder 构建当前消息流中全部时间线节点（轮次触发消息 + 外部飞书卡片）到 1-based 序号的映射，
// 不依赖主题色，供滚动监听实时计算可见轮次闭区间。
func buildDiscTurnOrder(items []discListItem) map[string]int {
	order := map[string]int{}
	idx := 0
	for _, it := range items {
		if !isDiscTimelineMarkerItem(it) {
			continue
		}
		if discTimelineMessageTitle(it) == "" {
			continue
		}
		idx++
		order[it.msg.ID] = idx
	}
	return order
}

// extractDiscTurnMarkers 从当前讨论虚拟列表投影出右侧波浪时间线导轨节点（含回复摘要与飞书卡片语义色点）。
func extractDiscTurnMarkers(items []discListItem, th *ui.Theme, p palette) ([]chatTurnMarker, map[string]int) {
	var turns []chatTurnMarker
	var lengths []int
	var rawReplies []string
	order := map[string]int{}
	turnIdxToMarker := map[int]int{}
	idx := 0

	for _, it := range items {
		if it.kind != "msg" {
			continue
		}
		msg := it.msg
		if isDiscTimelineMarkerItem(it) {
			txt := discTimelineMessageTitle(it)
			if txt == "" {
				continue
			}
			idx++
			order[msg.ID] = idx
			preview := txt
			if r := []rune(preview); len(r) > 48 {
				preview = string(r[:48]) + "…"
			}
			title := txt
			if r := []rune(title); len(r) > 160 {
				title = string(r[:160]) + "…"
			}
			var hiCol style.Color
			if msg.Card != nil {
				hiCol = discExternalCardTone(th, p, msg.Card.HeaderColor).dot
			}
			turns = append(turns, chatTurnMarker{
				Index:          idx,
				MsgID:          msg.ID,
				Preview:        preview,
				Title:          title,
				AtUnixNano:     msg.CreatedAt.UnixNano(),
				HighlightColor: hiCol,
			})
			if it.turnIdx >= 0 && (it.hasTurnHeader || it.turnHeader != nil) {
				turnIdxToMarker[it.turnIdx] = len(turns) - 1
			}
			lengths = append(lengths, len(txt))
			rawCard := ""
			if msg.Card != nil {
				rawCard = strings.TrimSpace(cmp.Or(msg.Card.Subtitle, msg.Card.Body))
			}
			rawReplies = append(rawReplies, rawCard)
			continue
		}
		if len(turns) == 0 {
			continue
		}
		if msg.Kind == "reply" || msg.Kind == "question" || msg.Kind == "delegate" {
			raw := strings.TrimSpace(msg.Body)
			if raw == "" {
				continue
			}
			reply := oneLine(raw)
			target := len(turns) - 1
			if it.turnIdx >= 0 {
				if mi, ok := turnIdxToMarker[it.turnIdx]; ok {
					target = mi
				}
			}
			lengths[target] += len(reply)
			if rawReplies[target] == "" {
				rawReplies[target] = raw
			} else if len(rawReplies[target]) < 480 {
				rawReplies[target] += "\n" + raw
			}
			if turns[target].ReplyPreview == "" {
				if r := []rune(reply); len(r) > 84 {
					reply = string(r[:84]) + "…"
				}
				turns[target].ReplyPreview = reply
			}
		}
	}
	if len(turns) < chatTimelineMinTurns {
		return nil, order
	}
	var maxLog float64
	for _, n := range lengths {
		if l := math.Log1p(float64(max(n, 1))); l > maxLog {
			maxLog = l
		}
	}
	for i := range turns {
		if maxLog > 0 {
			turns[i].Weight = float32(math.Log1p(float64(max(lengths[i], 1))) / maxLog)
		}
		if rawReplies[i] != "" {
			turns[i].ReplyLines, turns[i].ReplyTruncated = extractChatReplyPreviewLines(rawReplies[i])
		}
	}
	if len(turns) <= chatTimelineMaxDots {
		return turns, order
	}
	out := make([]chatTurnMarker, 0, chatTimelineMaxDots)
	step := float64(len(turns)-1) / float64(chatTimelineMaxDots-1)
	for i := 0; i < chatTimelineMaxDots; i++ {
		pos := int(float64(i)*step + 0.5)
		if pos >= len(turns) {
			pos = len(turns) - 1
		}
		out = append(out, turns[pos])
	}
	return out, order
}

// computeDiscVisibleTurnRange 根据讨论虚拟列表当前可见半开区间 [first, last) 与贴底态，
// 计算视口内可见的轮次闭区间 [firstID, lastID]，供右侧波浪时间线导轨静止态区间高亮。
func computeDiscVisibleTurnRange(items []discListItem, turnOrder map[string]int, first, last int, atEnd bool) chatVisibleTurnRange {
	n := len(items)
	if n == 0 || len(turnOrder) == 0 {
		return chatVisibleTurnRange{}
	}
	markerAt := func(i int) string {
		if items[i].kind == "msg" && turnOrder[items[i].msg.ID] > 0 {
			return items[i].msg.ID
		}
		return ""
	}
	findBack := func(from int) string {
		if from >= n {
			from = n - 1
		}
		for i := from; i >= 0; i-- {
			if id := markerAt(i); id != "" {
				return id
			}
		}
		return ""
	}
	findForward := func(from int) string {
		if from < 0 {
			from = 0
		}
		for i := from; i < n; i++ {
			if id := markerAt(i); id != "" {
				return id
			}
		}
		return ""
	}
	if first == 0 && last == 0 {
		if atEnd {
			id := findBack(n - 1)
			return chatVisibleTurnRange{firstID: id, lastID: id}
		}
		id := findForward(0)
		return chatVisibleTurnRange{firstID: id, lastID: id}
	}
	if first < 0 {
		first = 0
	}
	if first >= n {
		first = n - 1
	}
	lastIdx := last - 1
	if lastIdx < first {
		lastIdx = first
	}
	if lastIdx >= n {
		lastIdx = n - 1
	}
	firstID := findBack(first)
	if firstID == "" {
		firstID = findForward(first)
	}
	var lastID string
	if atEnd {
		lastID = findBack(n - 1)
	} else {
		lastID = findBack(lastIdx)
	}
	if lastID == "" {
		lastID = firstID
	}
	if firstID == "" {
		firstID = lastID
	}
	return chatVisibleTurnRange{firstID: firstID, lastID: lastID}
}

// discMessagesPersistent 将消息虚拟列表持久化挂载在当前讨论详情实例上：
// 同一讨论内翻页、新消息到达、b.older 翻转、d.follow 翻转、b.flash/b.quote 变更均只通过响应式信号增量更新，
// 不销毁重建 ui.List，复用已挂载行节点与测宽缓存。
func (a *app) discMessagesPersistent(d *discDetail, isVisible func() bool, discHold *dragHoldState, discHoldSig *ui.Signal[uint64]) {
	c := ui.Current()
	m := L()
	b := &a.disc
	s := d.scrollState()

	olderSig := ui.NewSignal(d.loadingOlder)
	olderErrSig := ui.NewSignal(d.olderErr)
	newerSig := ui.NewSignal(d.loadingNewer)
	newerErrSig := ui.NewSignal(d.newerErr)
	flashSig := ui.NewSignal("")
	flashSel := ui.NewSelector(flashSig)
	hoverMsgSig := ui.NewSignal("")
	hoverMsgSel := ui.NewSelector(hoverMsgSig)
	moreAfterSig := ui.NewSignal(d.moreAfter)
	unreadAfterSig := ui.NewSignal(countAfter(d.msgs, d.seen))
	turnIndexSig := ui.NewSignal(uint64(0))
	turnIndices := map[string]int{}
	turnIndexOf := func(key string) int {
		turnIndexSig.Get()
		return turnIndices[key]
	}
	visibleTurnsSig := ui.NewSignal(chatVisibleTurnRange{})
	activeTurnSig := ui.NewSignal("")
	railRevSig := ui.NewSignal(uint64(0))
	railCountSig := ui.NewSignal(0)

	feed := &discFeedState{
		flashSel:        flashSel,
		hoverMsgSig:     hoverMsgSig,
		hoverMsgSel:     hoverMsgSel,
		hoverCounts:     map[string]int{},
		turnIndexOf:     turnIndexOf,
		visibleTurnsSig: visibleTurnsSig,
		activeTurnSig:   activeTurnSig,
	}

	itemByKey := map[string]discListItem{}
	itemIdxByKey := map[string]int{}
	var curItems []discListItem
	var curRows []discListRow
	var curTurnOrder map[string]int
	var lastFeedHash uint64
	var hasFeedHash bool

	type discListSlotKey struct {
		hasRows  bool
		resetGen uint64
	}
	rowsSig := ui.NewSignalFunc([]discListRow(nil), nil)
	listSlotSig := ui.NewSignal(discListSlotKey{})
	var listResetGen uint64
	emptyStateSig := ui.NewSignal(discEmptyState{})
	filterBarSig := ui.NewSignal(discFilterBarKey{})
	scrollCmdSig := ui.NewSignal(discScrollCmd{revealRow: -1})
	var nextCmdSeq uint64
	var appliedCmdSeq uint64
	var localFlash string
	var localFlashAt time.Time
	var cancelFlashTimer func()
	var cancelLocalFlashTimer func()
	ui.OnCleanup(func() {
		if cancelFlashTimer != nil {
			cancelFlashTimer()
			cancelFlashTimer = nil
		}
		if cancelLocalFlashTimer != nil {
			cancelLocalFlashTimer()
			cancelLocalFlashTimer = nil
		}
	})

	var box ui.Element

	syncVisibleTurns := func(first, last int, atEnd bool) {
		r := computeDiscVisibleTurnRange(curItems, curTurnOrder, first, last, atEnd)
		if r.firstID == "" && r.lastID == "" {
			return
		}
		activeID := r.firstID
		if atEnd && r.lastID != "" {
			activeID = r.lastID
		}
		if activeID != "" && activeTurnSig.Peek() != activeID {
			activeTurnSig.Set(activeID)
		}
		if visibleTurnsSig.Peek() != r {
			visibleTurnsSig.Set(r)
		}
	}

	// expandHiddenReveal 若跳转目标藏在未展开的旁听/静默折叠胶囊内，自动展开对应分组并返回 true。
	expandHiddenReveal := func(items []discListItem, revealID string) bool {
		if revealID == "" {
			return false
		}
		var expandID string
		for _, it := range items {
			if it.kind == "msg" && it.msg.ID == revealID {
				return false
			}
			if it.kind == "chatter_group" {
				for _, cm := range it.chatter.Msgs {
					if cm.ID == revealID {
						expandID = it.chatter.ID
						break
					}
				}
			} else if it.kind == "silent_group" {
				for _, mid := range it.silentGroup.MsgIDs {
					if mid == revealID {
						expandID = it.silentGroup.ID
						break
					}
				}
			}
		}
		if expandID != "" && !b.chatterExpanded[expandID] {
			if b.chatterExpanded == nil {
				b.chatterExpanded = map[string]bool{}
			}
			b.chatterExpanded[expandID] = true
			return true
		}
		return false
	}

	syncFeed := func(initial bool) {
		isCurrent := b.d != nil && b.d.key == d.key
		if isCurrent && box.Valid() {
			b.view = box.Bounds()
		}

		// 1. 跳转高亮状态（O(1) 选择器局部变色，不重建列表与行；房间内波浪导轨跳转独立使用 localFlash，不污染跨房间 b.flash）
		activeGlobal := ""
		if isCurrent && b.flash != "" {
			if time.Since(b.flashAt) > 2*time.Second {
				b.flash = ""
			} else {
				activeGlobal = b.flash
			}
		}
		activeLocal := ""
		if localFlash != "" {
			if time.Since(localFlashAt) > 2*time.Second {
				localFlash = ""
			} else {
				activeLocal = localFlash
			}
		}
		activeFlash := cmp.Or(activeGlobal, activeLocal)
		if initial {
			flashSig = ui.NewSignal(activeFlash)
			flashSel = ui.NewSelector(flashSig)
			feed.flashSel = flashSel
		} else {
			flashSig.Set(activeFlash)
		}
		if activeGlobal != "" {
			if cancelFlashTimer == nil {
				cancelFlashTimer = afterUI(time.Second, func() {
					cancelFlashTimer = nil
					a.markDiscDirty()
				})
			}
		} else if cancelFlashTimer != nil {
			cancelFlashTimer()
			cancelFlashTimer = nil
		}

		// 2. 分页加载态（严格按当前房间 d 隔离，不与其他分屏房间串态，也不重建列表与消息行）
		if !initial {
			olderSig.Set(d.loadingOlder)
			olderErrSig.Set(d.olderErr)
			newerSig.Set(d.loadingNewer)
			newerErrSig.Set(d.newerErr)
		}

		// 3. 吸底跟随与已读推进
		scroll0 := ui.Untrack(func() [2]bool {
			my, y := s.MaxY(), s.Y()
			return [2]bool{my <= 0 || y >= my-4, my <= 0 || y >= my-0.5}
		})
		atBottom0, atEnd0 := scroll0[0], scroll0[1]
		last := discLastMsgSeq(d)
		targetSeq := discLatestSeq(d)
		followEnd := false
		if initial {
			if d.listReady {
				if d.pendingScrollEnd && !d.moreAfter {
					d.follow = true
				} else if !atEnd0 {
					d.follow = false
				} else if !d.moreAfter {
					d.follow = true
				}
				followEnd = !d.moreAfter && d.follow
			} else {
				followEnd = d.follow && !d.moreAfter
				if !atEnd0 {
					d.follow = false
					followEnd = false
				}
			}
		} else {
			followEnd = !d.moreAfter && (d.follow || d.pendingScrollEnd)
		}
		visible0 := isVisible == nil || ui.Untrack(isVisible)
		if visible0 && (atBottom0 || followEnd) && targetSeq > 0 && !d.moreAfter {
			if last > 0 {
				d.seen = max(d.seen, last)
			}
			if isCurrent && a.discWindowFocused() {
				a.markDiscRead(d.key, targetSeq)
			}
		}

		if initial {
			moreAfterSig = ui.NewSignal(d.moreAfter)
			unreadAfterSig = ui.NewSignal(countAfter(d.msgs, d.seen))
		} else {
			moreAfterSig.Set(d.moreAfter)
			unreadAfterSig.Set(countAfter(d.msgs, d.seen))
		}

		// 4. 仅在消息流结构变化（或 reveal 需自动展开分组）时重投影行数据，纯流式正文与无关状态直接跳过
		a.discThumbs.wanted = 0
		feedHash := a.discFeedHash(d)
		needRebuild := initial || !hasFeedHash || feedHash != lastFeedHash
		rowsChanged := false
		if !needRebuild && isCurrent && b.reveal != "" {
			if idx, ok := itemIdxByKey[b.reveal]; !ok || idx >= len(curItems) || curItems[idx].kind != "msg" {
				if expandHiddenReveal(curItems, b.reveal) {
					needRebuild = true
				}
			}
		}
		if needRebuild {
			items, turns := buildDiscFeedItems(d, b.filter[d.key], b.chatterExpanded)
			if isCurrent && b.reveal != "" && expandHiddenReveal(items, b.reveal) {
				items, turns = buildDiscFeedItems(d, b.filter[d.key], b.chatterExpanded)
				feedHash = a.discFeedHash(d)
			}

			// 同步回合序号索引：仅在已有回合序号前移（如 loadOlder 前插旧页）时唤醒 #N 文本，不重建消息行
			turnIdxChanged := false
			if len(turns) == 0 {
				if len(turnIndices) > 0 {
					clear(turnIndices)
					turnIdxChanged = true
				}
			} else {
				seenTurn := make(map[string]bool, len(turns))
				for _, t := range turns {
					seenTurn[t.Key] = true
					if prev, ok := turnIndices[t.Key]; ok && prev != t.Index {
						turnIdxChanged = true
					}
					turnIndices[t.Key] = t.Index
				}
				for k := range turnIndices {
					if !seenTurn[k] {
						delete(turnIndices, k)
					}
				}
			}
			if turnIdxChanged && !initial {
				turnIndexSig.Update(func(n uint64) uint64 { return n + 1 })
			}

			rows := make([]discListRow, len(items))
			for i, it := range items {
				rows[i] = discListRow{key: discListItemKey(it), sig: a.discListRowSig(d, it)}
			}

			// 若前后两批内容行完全无交集（如整页切换或互斥筛选），重置列表以清空旧内容的高度估计缓存；
			// 正常翻页（loadOlder/loadNewer）、增量新消息与局部展开均保留公共行键，持久化复用同一 ui.List。
			disjointContent := false
			if !initial && len(curRows) > 0 && len(rows) > 0 {
				hadContent, hasContent, overlap := false, false, false
				for _, r := range curRows {
					if r.key != "newer" {
						hadContent = true
						break
					}
				}
				if hadContent {
					for _, r := range rows {
						if r.key == "newer" {
							continue
						}
						hasContent = true
						if _, ok := itemByKey[r.key]; ok {
							overlap = true
							break
						}
					}
					disjointContent = hasContent && !overlap
				}
			}

			clear(itemByKey)
			clear(itemIdxByKey)
			for i, it := range items {
				k := rows[i].key
				itemByKey[k] = it
				itemIdxByKey[k] = i
			}
			rowsChanged = initial || !slices.Equal(curRows, rows)
			curItems = items
			curRows = rows
			curTurnOrder = buildDiscTurnOrder(items)
			lastFeedHash = feedHash
			hasFeedHash = true

			fb := discFilterBarState(d, b.filter[d.key], turns)
			emptySt := a.discEmptyStateFor(m, b, d)
			if initial {
				filterBarSig = ui.NewSignal(fb)
				emptyStateSig = ui.NewSignal(emptySt)
				rowsSig = ui.NewSignalFunc(rows, nil)
				listSlotSig = ui.NewSignal(discListSlotKey{hasRows: len(rows) > 0, resetGen: listResetGen})
				railCountSig = ui.NewSignal(len(curTurnOrder))
				initRange := computeDiscVisibleTurnRange(curItems, curTurnOrder, 0, 0, followEnd)
				initActive := initRange.firstID
				if followEnd && initRange.lastID != "" {
					initActive = initRange.lastID
				}
				visibleTurnsSig = ui.NewSignal(initRange)
				activeTurnSig = ui.NewSignal(initActive)
				feed.visibleTurnsSig = visibleTurnsSig
				feed.activeTurnSig = activeTurnSig
			} else {
				filterBarSig.Set(fb)
				emptyStateSig.Set(emptySt)
				railCountSig.Set(len(curTurnOrder))
				if rowsChanged {
					rowsSig.Set(rows)
					railRevSig.Update(func(n uint64) uint64 { return n + 1 })
				}
				if disjointContent {
					listResetGen++
				}
				listSlotSig.Set(discListSlotKey{hasRows: len(rows) > 0, resetGen: listResetGen})
				if d.listEl != nil && d.listEl.Valid() {
					vis := ui.Untrack(func() [2]int {
						f, l := d.listEl.Visible()
						return [2]int{f, l}
					})
					atEnd := ui.Untrack(d.listEl.AtEnd)
					syncVisibleTurns(vis[0], vis[1], atEnd)
				} else {
					syncVisibleTurns(0, 0, followEnd)
				}
			}
		}

		// 5. 生成滚动控制命令（HoldPlace / ScrollTo / ScrollToEnd），确保在 ui.List.setItems 之后生效
		wantHold := d.pendingHoldPlace
		if wantHold {
			d.pendingHoldPlace = false
		}
		wantScrollEnd := false
		if initial {
			wantScrollEnd = followEnd || d.pendingScrollEnd
		} else if !d.moreAfter && (d.pendingScrollEnd || (followEnd && rowsChanged && !wantHold)) {
			wantScrollEnd = true
		}
		if d.pendingScrollEnd {
			d.pendingScrollEnd = false
		}
		revealRow, revealAlign := -1, style.Start
		if isCurrent && b.reveal != "" {
			if idx, ok := itemIdxByKey[b.reveal]; ok && idx < len(curItems) && curItems[idx].kind == "msg" {
				revealRow = idx
			}
			if revealRow >= 0 {
				if b.flash == b.reveal {
					revealAlign = style.Center
				}
				b.revealed = b.reveal
				wantScrollEnd = false
			}
			// 无论当前筛选是否命中，均清掉一次性 b.reveal，避免切回「全部」时滞留脏跳转。
			b.reveal = ""
		}
		if top := d.pendingManualOlderReveal; top != "" {
			d.pendingManualOlderReveal = ""
			// 手动点击顶部「加载更早的消息」且停在顶边时，温和露出紧邻原首行上方的一条新消息，
			// 保持原首行仍留在视口内，且不展开折叠旁听/静默组。
			if revealRow < 0 && b.filter[d.key] == "" {
				if idx, ok := itemIdxByKey[top]; ok && idx > 0 && ui.Untrack(s.Y) <= 24 && ui.Untrack(s.MaxY) > 2 {
					revealRow = idx - 1
					revealAlign = style.Start
					wantScrollEnd = false
				}
			}
		}
		if initial {
			nextCmdSeq++
			scrollCmdSig = ui.NewSignal(discScrollCmd{
				seq:         nextCmdSeq,
				holdPlace:   wantHold || (!wantScrollEnd && revealRow < 0),
				scrollEnd:   wantScrollEnd,
				revealRow:   revealRow,
				revealAlign: revealAlign,
			})
		} else if wantHold || wantScrollEnd || revealRow >= 0 {
			if wantScrollEnd {
				d.follow = true
				s.ScrollTo(0, math.MaxFloat32)
			}
			nextCmdSeq++
			scrollCmdSig.Set(discScrollCmd{
				seq:         nextCmdSeq,
				holdPlace:   wantHold,
				scrollEnd:   wantScrollEnd,
				revealRow:   revealRow,
				revealAlign: revealAlign,
			})
		}
	}

	syncFeed(true)

	// 监听 discSig 与右键菜单保护信号，在菜单关闭且数据变化时增量同步持久化列表。
	syncReady := false
	ui.Watch(func() [2]uint64 {
		var hold uint64
		if discHoldSig != nil {
			hold = discHoldSig.Get()
		}
		return [2]uint64{a.sigs.discSig().Get(), hold}
	}, func(_, _ [2]uint64) {
		if !syncReady {
			syncReady = true
			return
		}
		if discHold != nil && discHold.active() {
			return
		}
		syncFeed(false)
	})

	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.DynamicOn(filterBarSig.Get, func(st discFilterBarKey) {
			a.discTurnFilterBarState(d, st)
		})
		box = ui.Box().Style(style.Grow(1), style.MinHeight(0))
		if b.d != nil && b.d.key == d.key {
			b.view = box.Bounds()
		}
		boxSize := box.Size()
		ui.Watch(boxSize.Get, func(_, _ ui.Size) {
			if b.d != nil && b.d.key == d.key {
				b.view = box.Bounds()
			}
		})
		triggerAutoOlder := func() {
			if !d.more || d.pagingBusy() || d.listEl == nil || !d.listEl.Valid() {
				return
			}
			if ui.Untrack(s.MaxY) <= 2 {
				d.holdPlace()
				d.listEl.HoldPlace()
			}
			a.loadOlderAuto(d.key)
			a.markDiscDirty()
		}
		box.Children(func() {
			ui.DynamicOn(listSlotSig.Get, func(slot discListSlotKey) {
				if !slot.hasRows {
					d.listEl = nil
					// 空态不绑定列表的 ScrollState，避免把非空态保存的锚点与偏移覆写归零。
					type emptyRenderKey struct {
						state  discEmptyState
						theme  *ui.Theme
						locale string
					}
					ui.DynamicOn(func() emptyRenderKey {
						return emptyRenderKey{
							state:  emptyStateSig.Get(),
							theme:  currentTheme(c),
							locale: c.Locale(),
						}
					}, func(k emptyRenderKey) {
						switch k.state.kind {
						case discEmptyDirectBot:
							// 模式一（1:1 机器人直聊）极简空态：居中展示机器人头像与名称，去掉多余副标题与提示文案。
							ui.Box().Key("disc-empty-minimal").Style(
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Padding(24),
							).Children(func() {
								ui.Column().Style(style.Align(style.Center), style.Gap(12), style.MaxWidth(380)).Children(func() {
									a.memberRoleAvatar(k.state.botID, k.state.botAgent, tileLarge())
									if k.state.botName != "" {
										titleText(k.state.botName, fsTitle)
									}
								})
							})
						case discEmptyFilter, discEmptyGeneric:
							if k.state.text == "" {
								return
							}
							ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
								a.transcriptColumn(func() {
									ui.Column().Style(style.Padding(16, 0), style.Gap(12)).Children(func() {
										bodyText(k.state.text, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
									})
								})
							})
						}
					})
					if isVisible != nil {
						ui.Watch(isVisible, func(vis, _ bool) {
							if vis && !d.moreAfter {
								if curTarget := discLatestSeq(d); curTarget > 0 && b.d != nil && b.d.key == d.key && a.discWindowFocused() {
									a.markDiscRead(d.key, curTarget)
								}
							}
						})
					}
					return
				}

				menuHold := discHold
				if menuHold == nil {
					menuHold = activeMenuHold()
				}
				listEl := ui.List(rowsSig, discListRowKey, func(r discListRow, _ ui.ListRow) {
					it, ok := itemByKey[r.key]
					if !ok {
						return
					}
					if b.onDiscRowBuild != nil {
						b.onDiscRowBuild(r.key)
					}
					withMenuHold(menuHold, func() {
						if it.kind == "msg_md" {
							a.discMessageMDChunkRowLive(d, it, feed)
							return
						}
						// 以行顶 12px 内边距替代 ui.List 统一 Gap(12)，保证同消息内 msg + msg_md 续块 0px 贴合无缝。
						ui.Box().Style(style.Padding(discFeedRowGap, 0, 0, 0)).Children(func() {
							switch it.kind {
							case "newer":
								a.transcriptColumn(func() {
									discLoadPageRowLive("newer", m.DiscLoadNewer(), newerSig.Get, newerErrSig.Get, func() { a.loadNewer(d.key); a.markDiscDirty() })
								})
							case "chatter_group":
								a.discChatterGroupRow(it.chatter)
							case "silent_group":
								a.discSilentGroupRow(it.silentGroup)
							case "exec_left":
								a.discAgentExecRow(d, it.msg, it.execs)
							default:
								a.discMessageRowItemLive(d, it, feed)
							}
						})
					})
				}).EstimatedRowHeight(discChatEstimatedRowH).
					NearStart(discAutoLoadOlderRows).NearStartPx(discAutoLoadOlderPx).StartReached(func(int) {
					triggerAutoOlder()
				}).
					NearEnd(4).EndReached(func(int) {
					if d.moreAfter && !d.pagingBusy() {
						a.loadNewerAuto(d.key)
						a.markDiscDirty()
					}
				})
				topPad := max(float32(discStreamTopPad), 6+sz(24)+4) - discFeedRowGap
				// 当右侧波浪导轨显示且视口宽度不足以同时容纳 760pt 版心与 30pt 导轨热区（< transcriptWidth+76）时，
				// 为消息流补充 16pt 右内边距，确保导轨绝不遮挡房主悬停菜单或表格右上按钮。
				railRightInset := func() float32 {
					if railCountSig.Get() < chatTimelineMinTurns {
						return 0
					}
					w := boxSize.Get().Width
					if w <= 0 || w < discCardNarrowBreak() || w >= a.transcriptWidth()+76 {
						return 0
					}
					return 16
				}
				listEl.Style(
					style.Width(style.Fill),
					style.Height(style.Fill),
					style.PaddingTop(topPad),
					style.PaddingBottom(24),
					style.PaddingLeft(0),
					style.PaddingRight(railRightInset),
				)

				// 仅消费尚未执行的新命令；listSlotSig 重建列表时不重放历史 revealRow / holdPlace。
				initCmd := discScrollCmd{revealRow: -1}
				if pending := scrollCmdSig.Peek(); pending.seq > appliedCmdSeq {
					initCmd = pending
					appliedCmdSeq = pending.seq
				}
				wantInitialScrollEnd := initCmd.scrollEnd || (!d.moreAfter && d.follow && initCmd.revealRow < 0 && !initCmd.holdPlace)
				if wantInitialScrollEnd {
					// 先把 ScrollState 的恢复意图指到底部，防止 TrackScroll 按旧行锚点拉回旧位置。
					s.ScrollTo(0, math.MaxFloat32)
				}
				// 持久列表始终开启 FollowEnd 以便用户滚回底部后自动恢复跟随；非吸底初态立即 HoldPlace 暂停跟随。
				listEl.FollowEnd()
				if !wantInitialScrollEnd {
					listEl.HoldPlace()
				}
				listEl.TrackScroll(s)
				d.listEl = listEl
				d.listReady = true
				ui.OnCleanup(func() {
					if d.listEl == listEl {
						d.listEl = nil
					}
				})

				pendingFirstAlign := wantInitialScrollEnd || initCmd.revealRow >= 0
				scrollingToEnd := wantInitialScrollEnd
				firstRevealRow, firstRevealAlign := initCmd.revealRow, initCmd.revealAlign
				if initCmd.holdPlace {
					listEl.HoldPlace()
				}
				if initCmd.revealRow >= 0 {
					listEl.ScrollTo(initCmd.revealRow, initCmd.revealAlign)
				} else if wantInitialScrollEnd {
					listEl.ScrollToEnd()
				}
				if pendingFirstAlign {
					// 首帧呈现后 ScrollState.want 已清零；补做一次精确行锚点对齐，确保未测高长回复或远距离跳转一次到位。
					listSz := listEl.Size()
					ui.Watch(listSz.Get, func(sz, _ ui.Size) {
						if !pendingFirstAlign || sz.Height <= 0 || !listEl.Valid() {
							return
						}
						pendingFirstAlign = false
						if firstRevealRow >= 0 {
							listEl.ScrollTo(firstRevealRow, firstRevealAlign)
						} else if d.follow && !d.moreAfter {
							listEl.ScrollToEnd()
						}
					})
				}

				// 在 ui.List 之后注册滚动命令监听：同一轮 flush 内 ui.List 先通过 bindItems 更新行数，
				// 再执行 HoldPlace / ScrollTo / ScrollToEnd，保证目标行索引与末尾行完全同步。
				ui.Watch(scrollCmdSig.Get, func(cmd, _ discScrollCmd) {
					if cmd.seq <= appliedCmdSeq || !listEl.Valid() {
						return
					}
					appliedCmdSeq = cmd.seq
					pendingFirstAlign = false
					if cmd.holdPlace {
						scrollingToEnd = false
						listEl.HoldPlace()
					}
					if cmd.revealRow >= 0 {
						scrollingToEnd = false
						if cmd.smooth && !reduceMotion(c) {
							listEl.ScrollTo(cmd.revealRow, cmd.revealAlign, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
						} else {
							listEl.ScrollTo(cmd.revealRow, cmd.revealAlign)
						}
					} else if cmd.scrollEnd && !d.moreAfter {
						scrollingToEnd = true
						listEl.ScrollToEnd()
					}
				})

				// 独立的滚动状态监听：用 ui.Watch 在非 owned 作用域同步 d.follow、波浪导轨可见区间、未读气泡与已读序号，
				// 既不触发列表重建，也避免在 Effect 内调用 markDirty 产生 WriteInOwnedScope 违规。
				type scrollSnap struct {
					y, my     float32
					listAtEnd bool
					visible   bool
				}
				ui.Watch(func() scrollSnap {
					vis := isVisible == nil || isVisible()
					return scrollSnap{y: s.Y(), my: s.MaxY(), listAtEnd: listEl.AtEnd(), visible: vis}
				}, func(cur, _ scrollSnap) {
					atBottom := cur.my <= 0 || cur.y >= cur.my-4
					atEnd := cur.my <= 0 || cur.y >= cur.my-0.5
					if scrollingToEnd && ((atEnd && cur.listAtEnd) || !atBottom) {
						scrollingToEnd = false
					}
					if (d.pendingScrollEnd || (wantInitialScrollEnd && pendingFirstAlign) || scrollingToEnd) && !d.moreAfter {
						d.follow = true
					} else if !atEnd || !cur.listAtEnd {
						d.follow = false
					} else if !d.moreAfter {
						d.follow = true
					}
					if listEl.Valid() {
						vis := ui.Untrack(func() [2]int {
							f, l := listEl.Visible()
							return [2]int{f, l}
						})
						syncVisibleTurns(vis[0], vis[1], cur.listAtEnd)
					}
					curTarget := discLatestSeq(d)
					if cur.visible && atBottom && curTarget > 0 && !d.moreAfter {
						if curLast := discLastMsgSeq(d); curLast > 0 {
							d.seen = max(d.seen, curLast)
							unreadAfterSig.Set(countAfter(d.msgs, d.seen))
						}
						if b.d != nil && b.d.key == d.key && a.discWindowFocused() {
							a.markDiscRead(d.key, curTarget)
						}
					}
				})
			})

			// 顶部静默历史预加载状态胶囊：仅在拉取中或拉取失败重试时短时出现，不渲染常驻「加载更早消息」悬浮钮。
			type discOlderKey struct {
				show    bool
				loading bool
				errMsg  string
				theme   *ui.Theme
				locale  string
			}
			ui.DynamicOn(func() discOlderKey {
				if !listSlotSig.Get().hasRows {
					return discOlderKey{theme: currentTheme(c), locale: c.Locale()}
				}
				loading := olderSig.Get()
				errMsg := olderErrSig.Get()
				if !loading && errMsg == "" {
					return discOlderKey{theme: currentTheme(c), locale: c.Locale()}
				}
				y, my := s.Y(), s.MaxY()
				nearErr := my <= 2 || y <= discAutoLoadOlderPx
				if !nearErr && d.listEl != nil && d.listEl.Valid() {
					first, _ := d.listEl.Visible()
					nearErr = first <= discAutoLoadOlderRows
				}
				return discOlderKey{
					show:    loading || (errMsg != "" && nearErr),
					loading: loading,
					errMsg:  errMsg,
					theme:   currentTheme(c),
					locale:  c.Locale(),
				}
			}, func(k discOlderKey) {
				if !k.show {
					return
				}
				p := colors(k.theme)
				om := locales.In(k.locale)
				triggerRetry := func() {
					d.holdPlace()
					if d.listEl != nil && d.listEl.Valid() {
						d.listEl.HoldPlace()
					}
					a.loadOlder(d.key)
					a.markDiscDirty()
				}
				ui.Box().Key("disc-load-older-overlay").Style(
					style.Position(style.Absolute),
					style.Top(6),
					style.Left(0),
					style.Right(0),
					style.Align(style.Center),
				).PassThrough(true).Children(func() {
					h := sz(24)
					if k.loading {
						pill := ui.Row().Key("disc-load-older-loading").Style(
							style.Height(h),
							style.Padding(0, 12),
							style.Gap(6),
							style.Radius(full(h)),
							style.Background(p.raised),
							style.BorderWidth(hairline),
							style.BorderColor(p.line),
							style.Align(style.Center),
						)
						elevFloat(pill)
						pill.Children(func() {
							hexSpinner(fsSmall, style.Palette.Accent, om.CommonLoading())
							smallText(om.CommonLoading(), style.Palette.TextMuted, style.SingleLine(true))
						})
						return
					}
					btn := ui.Row().Key("disc-load-older-retry").Style(
						style.Height(h),
						style.Padding(0, 12),
						style.Gap(6),
						style.Radius(full(h)),
						style.Background(p.raised),
						style.BorderWidth(hairline),
						style.BorderColor(p.line),
						style.Hover(style.Background(p.wash)),
						hoverColorTransition,
						style.Align(style.Center),
					).Role(ui.RoleButton).Label(om.CommonRetry()).Tooltip(k.errMsg)
					elevFloat(btn)
					btn.Children(func() {
						styledIcon(iconRefresh, fsSmall, style.Palette.Danger)
						smallText(om.CommonRetry(), style.Palette.Danger, style.SingleLine(true))
					})
					pressable(btn).OnClick(triggerRetry)
				})
			})

			// 右侧无边框波浪时间线导轨（窄分屏自动隐藏；与活跃会话 / 历史会话共用 chatTimelineRailView，零未追踪读取）。
			type discRailKey struct {
				count     int
				sig       uint64
				tooNarrow bool
				theme     *ui.Theme
				locale    string
			}
			ui.DynamicOn(func() discRailKey {
				railRevSig.Get()
				slot := listSlotSig.Get()
				w := boxSize.Get().Width
				th := currentTheme(c)
				k := discRailKey{
					tooNarrow: w > 0 && w < discCardNarrowBreak(),
					theme:     th,
					locale:    clockLocale(c.Locale(), c.Region().Get().HourCycle),
				}
				if k.tooNarrow || !slot.hasRows || len(curItems) == 0 {
					return k
				}
				turns, _ := extractDiscTurnMarkers(curItems, th, colors(th))
				k.count = len(turns)
				if k.count >= chatTimelineMinTurns {
					k.sig = chatTimelineFingerprint(turns)
				}
				return k
			}, func(k discRailKey) {
				if k.tooNarrow || k.count < chatTimelineMinTurns || len(curItems) == 0 {
					return
				}
				turns, turnOrder := extractDiscTurnMarkers(curItems, k.theme, colors(k.theme))
				if len(turns) < chatTimelineMinTurns {
					return
				}
				rm := locales.In(k.locale)
				chatTimelineRailView(chatTimelineRailConfig{
					Turns:           turns,
					TurnOrder:       turnOrder,
					VisibleTurnsSig: visibleTurnsSig,
					ActiveTurnSig:   activeTurnSig,
					Right:           func() float32 { return float32(findBarRight - sessionColGap) },
					Top:             func() float32 { return 16 },
					Bottom:          chatTimelineRailBottom,
					Theme:           k.theme,
					Msg:             &rm,
					OnJump: func(msgID string) {
						idx, ok := itemIdxByKey[msgID]
						if !ok || idx < 0 || idx >= len(curItems) {
							return
						}
						d.follow = false
						localFlash = msgID
						localFlashAt = time.Now()
						flashSig.Set(msgID)
						if cancelLocalFlashTimer != nil {
							cancelLocalFlashTimer()
						}
						cancelLocalFlashTimer = afterUI(2*time.Second, func() {
							cancelLocalFlashTimer = nil
							if localFlash == msgID && time.Since(localFlashAt) >= 2*time.Second {
								localFlash = ""
								next := ""
								if b.d != nil && b.d.key == d.key && b.flash != "" && time.Since(b.flashAt) <= 2*time.Second {
									next = b.flash
								}
								flashSig.Set(next)
							}
						})
						nextCmdSeq++
						scrollCmdSig.Set(discScrollCmd{
							seq:         nextCmdSeq,
							holdPlace:   true,
							revealRow:   idx,
							revealAlign: style.Start,
							smooth:      true,
						})
					},
				})
			})

			ui.DynamicOn(moreAfterSig.Get, func(moreAfter bool) {
				if moreAfter {
					// 看着更早的一段：新消息没接上来，给回到最新的入口
					discFloatingPill("latest-pill", m.DiscJumpLatest(), false, func() { a.jumpLatest() })
					return
				}
				ui.Show(func() bool {
					n := unreadAfterSig.Get()
					y, my := s.Y(), s.MaxY()
					return n > 0 && !(my <= 0 || y >= my-4)
				}, func() {
					discFloatingPillLive("new-pill", func() string { return m.DiscNewMessages(unreadAfterSig.Get()) }, true, func() {
						// 虚拟列表底部可能存在未测高的长消息，直接通过 list.ScrollToEnd 按末尾行锚点精确落底并恢复跟随。
						d.follow = true
						d.pendingScrollEnd = true
						s.ScrollTo(0, math.MaxFloat32)
						if d.listEl != nil && d.listEl.Valid() {
							d.listEl.ScrollToEnd()
						}
						if curLast := discLastMsgSeq(d); curLast > 0 {
							d.seen = max(d.seen, curLast)
							unreadAfterSig.Set(countAfter(d.msgs, d.seen))
						}
						if b.d != nil && b.d.key == d.key && !d.moreAfter && a.discWindowFocused() {
							a.markDiscRead(d.key, discLatestSeq(d))
						}
						a.markDiscDirty()
					})
				})
			})
		})
	})
}

const (
	discHashOffset64 uint64 = 14695981039346656037
	discHashPrime64  uint64 = 1099511628211
)

func discHashU64(h *uint64, v uint64) {
	*h ^= v
	*h *= discHashPrime64
}

func discHashStr(h *uint64, s string) {
	discHashU64(h, uint64(len(s)))
	for i := 0; i < len(s); i++ {
		*h ^= uint64(s[i])
		*h *= discHashPrime64
	}
}

func discHashBool(h *uint64, v bool) {
	if v {
		discHashU64(h, 1)
	} else {
		discHashU64(h, 0)
	}
}

func discHashTimePtr(h *uint64, t *time.Time) {
	if t == nil {
		discHashU64(h, 0)
		return
	}
	discHashU64(h, 1)
	discHashU64(h, uint64(t.UnixNano()))
}

func discHashBoolMapXor(h *uint64, m map[string]bool) {
	discHashU64(h, uint64(len(m)))
	var acc uint64
	for k, on := range m {
		if !on {
			continue
		}
		kh := discHashOffset64
		for i := 0; i < len(k); i++ {
			kh = (kh ^ uint64(k[i])) * discHashPrime64
		}
		acc ^= kh
	}
	discHashU64(h, acc)
}

func discHashStrMapXor(h *uint64, m map[string]string) {
	discHashU64(h, uint64(len(m)))
	var acc uint64
	for k, v := range m {
		kh := discHashOffset64
		for i := 0; i < len(k); i++ {
			kh = (kh ^ uint64(k[i])) * discHashPrime64
		}
		kh = (kh ^ uint64(len(v))) * discHashPrime64
		for i := 0; i < len(v); i++ {
			kh = (kh ^ uint64(v[i])) * discHashPrime64
		}
		acc ^= kh
	}
	discHashU64(h, acc)
}

func (a *app) mixDiscRoleSig(h *uint64, roleID string) {
	if roleID == "" {
		discHashBool(h, false)
		return
	}
	r := a.findGlobalRole(roleID)
	discHashBool(h, r != nil)
	if r != nil {
		discHashStr(h, r.Name)
		discHashStr(h, r.Avatar)
		discHashU64(h, uint64(r.Color))
	}
}

func (a *app) mixDiscWorkspaceSig(h *uint64, wsID string) {
	if wsID == "" {
		discHashBool(h, false)
		return
	}
	w := a.workspace(wsID)
	discHashBool(h, w != nil)
	if w != nil {
		discHashStr(h, w.Label)
		discHashStr(h, w.Branch)
		discHashStr(h, w.Path)
	}
}

func mixDiscDeliverableSig(h *uint64, deliv *store.ExecTraceDeliverable) {
	discHashBool(h, deliv != nil)
	if deliv == nil {
		return
	}
	discHashU64(h, uint64(len(deliv.Files)))
	for i := range deliv.Files {
		discHashStr(h, deliv.Files[i].Path)
	}
	discHashU64(h, uint64(len(deliv.Tests)))
	for i := range deliv.Tests {
		discHashStr(h, deliv.Tests[i].Status)
		discHashStr(h, deliv.Tests[i].Command)
	}
}

func (a *app) discAttachmentRoot(d *discDetail) string {
	root := d.info.ProjectPath
	for i := range a.projects {
		if a.projects[i].ID == d.info.ProjectID {
			root = a.projects[i].Path
			break
		}
	}
	return root
}

func mixDiscCardTaskLinks(h *uint64, owner *app, card *store.ExternalCard) {
	if card == nil || owner == nil {
		return
	}
	if strings.Contains(card.Body, "k_") {
		discHashU64(h, owner.chatTextTaskLinkSig(card.Body))
	}
	for ti := range card.Tables {
		tbl := &card.Tables[ti]
		for _, col := range tbl.Columns {
			if strings.Contains(col, "k_") {
				discHashU64(h, owner.chatTextTaskLinkSig(col))
			}
		}
		for _, row := range tbl.Rows {
			for _, cell := range row {
				if strings.Contains(cell, "k_") {
					discHashU64(h, owner.chatTextTaskLinkSig(cell))
				}
			}
		}
	}
}

// discFeedHash 计算消息区行投影所需的最小结构指纹（零堆分配），
// 显式排除 b.older、b.flash、b.quote、d.follow 与纯流式正文内容，供持久化列表快速跳过无意义重投影。
func (a *app) discFeedHash(d *discDetail) uint64 {
	h := discHashOffset64
	b := &a.disc
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	discHashStr(&h, d.key)
	discHashStr(&h, d.info.Status)
	discHashStr(&h, d.info.BotID)
	discHashStr(&h, a.selfID(d))
	discHashStr(&h, a.selfName(d))
	discHashStr(&h, d.info.WorkspaceID)
	a.mixDiscWorkspaceSig(&h, d.info.WorkspaceID)
	if rOwner := a.rolesOwner(); rOwner != nil {
		discHashBool(&h, rOwner.roles.loaded)
	} else {
		discHashBool(&h, false)
	}
	discHashBool(&h, d.info.Lark)
	discHashStr(&h, d.info.LarkBotID)
	discHashStr(&h, d.info.LarkChatType)
	discHashStr(&h, d.info.LarkChatName)
	discHashBool(&h, owner.lark.loaded)
	discHashU64(&h, uint64(len(owner.lark.bots)))
	discHashBool(&h, a.discIsDirect1on1(d))
	discHashBool(&h, d.more)
	discHashBool(&h, d.moreAfter)
	discHashBool(&h, b.sending)
	if ds := a.discDockFor(d.key); ds != nil {
		discHashBool(&h, ds.stopping)
	}
	discHashU64(&h, b.uiRev)
	discHashU64(&h, a.discThumbs.ver)
	discHashF32(&h, a.mdSize())
	discHashBool(&h, d.disableMDChunk)
	discHashStr(&h, b.filter[d.key])
	discHashBool(&h, b.showSilentTurns[d.key])
	discHashBoolMapXor(&h, b.chatterExpanded)
	discHashBoolMapXor(&h, b.draftOpen)
	discHashBoolMapXor(&h, b.subtaskOpen)
	discHashBoolMapXor(&h, b.cardPanelOpen)
	discHashBoolMapXor(&h, b.extCardFallback)
	discHashBoolMapXor(&h, b.traceOpen)
	discHashBoolMapXor(&h, b.traceBusy)
	discHashBoolMapXor(&h, b.permBusy)
	discHashBoolMapXor(&h, b.permExpanded)
	discHashStrMapXor(&h, b.permErr)
	discHashU64(&h, uint64(len(b.traceData)))
	var traceXor uint64
	for k, td := range b.traceData {
		th := discHashOffset64
		discHashStr(&th, k)
		discHashU64(&th, uint64(td.EventCount))
		discHashU64(&th, uint64(td.UpdatedAt.UnixNano()))
		discHashBool(&th, td.Finalized)
		discHashU64(&th, uint64(td.Summary.Tools))
		discHashU64(&th, uint64(td.Summary.Commands))
		discHashU64(&th, uint64(td.Summary.Skills))
		discHashU64(&th, uint64(td.Summary.MCP))
		discHashU64(&th, uint64(td.Summary.Web))
		discHashU64(&th, uint64(td.Summary.Failed))
		discHashU64(&th, uint64(len(td.Summary.Events)))
		discHashU64(&th, uint64(len(td.Summary.Files)))
		for i := range td.Summary.Files {
			discHashStr(&th, td.Summary.Files[i].Path)
		}
		discHashU64(&th, uint64(len(td.Summary.Tests)))
		for i := range td.Summary.Tests {
			discHashStr(&th, td.Summary.Tests[i].Status)
			discHashStr(&th, td.Summary.Tests[i].Command)
		}
		traceXor ^= th
	}
	discHashU64(&h, traceXor)

	attRoot := a.discAttachmentRoot(d)
	discHashU64(&h, uint64(len(d.msgs)))
	for i := range d.msgs {
		m := &d.msgs[i]
		discHashStr(&h, m.ID)
		discHashU64(&h, uint64(m.Seq))
		discHashU64(&h, uint64(m.Rev))
		discHashStr(&h, m.Kind)
		discHashStr(&h, m.AuthorID)
		discHashStr(&h, m.AuthorMember)
		discHashStr(&h, m.AuthorName)
		discHashStr(&h, m.AuthorAgent)
		discHashStr(&h, m.Outcome)
		discHashStr(&h, m.Execution)
		discHashStr(&h, m.Question)
		discHashStr(&h, m.Quote)
		discHashStr(&h, m.Report)
		discHashStr(&h, m.KeyBy)
		discHashBool(&h, strings.TrimSpace(m.Body) != "")
		if strings.Contains(m.Body, "k_") {
			discHashU64(&h, owner.chatTextTaskLinkSig(m.Body))
		}
		if (m.Kind == "reply" || m.Kind == "delegate") && m.Card == nil {
			streaming := d.isMessageStreaming(*m)
			discHashBool(&h, streaming)
			if !streaming {
				discFeedBodyHash(&h, m.Body)
			}
		}
		discHashBool(&h, m.KeyAt != nil)
		discHashBool(&h, m.Multi)
		discHashU64(&h, uint64(uintptr(unsafe.Pointer(m.Card))))
		mixDiscCardTaskLinks(&h, owner, m.Card)
		discHashU64(&h, uint64(len(m.Targets)))
		discHashU64(&h, uint64(len(m.Attachments)))
		for j := range m.Attachments {
			abs := filepath.Join(attRoot, m.Attachments[j].Path)
			discHashBool(&h, d.attachmentMissing(abs))
		}
		discHashU64(&h, uint64(len(m.Choices)))
	}
	discHashU64(&h, uint64(len(d.members)))
	for i := range d.members {
		mem := &d.members[i]
		discHashStr(&h, mem.ID)
		discHashStr(&h, mem.Name)
		discHashStr(&h, mem.Agent)
		discHashStr(&h, mem.BotID)
		a.mixDiscRoleSig(&h, mem.BotID)
		discHashStr(&h, mem.WorkspaceID)
		a.mixDiscWorkspaceSig(&h, mem.WorkspaceID)
		discHashBool(&h, mem.RemovedAt != nil)
	}
	discHashU64(&h, uint64(len(d.execs)))
	var execXor uint64
	for id, x := range d.execs {
		eh := discHashOffset64
		discHashStr(&eh, id)
		discHashStr(&eh, x.State)
		discHashStr(&eh, x.Reason)
		discHashStr(&eh, x.Reply)
		discHashStr(&eh, x.Worker)
		discHashStr(&eh, x.Model)
		discHashStr(&eh, x.Effort)
		discHashStr(&eh, x.WorkspaceID)
		a.mixDiscWorkspaceSig(&eh, x.WorkspaceID)
		discHashStr(&eh, x.WorkspaceLabel)
		discHashU64(&eh, uint64(x.TraceCount))
		discHashU64(&eh, uint64(x.QueueOrder))
		discHashU64(&eh, uint64(x.Acked))
		discHashTimePtr(&eh, x.StartedAt)
		discHashTimePtr(&eh, x.EndedAt)
		mixDiscDeliverableSig(&eh, x.Deliverable)
		discHashBool(&eh, x.Confirmed)
		discHashBool(&eh, x.Terminal)
		execXor ^= eh
	}
	discHashU64(&h, execXor)
	discHashU64(&h, uint64(len(d.progress)))
	var progXor uint64
	for id, pr := range d.progress {
		ph := discHashOffset64
		discHashStr(&ph, id)
		discHashStr(&ph, pr.Tool)
		discHashStr(&ph, pr.Phase)
		discHashStr(&ph, pr.ToolInput)
		discHashStr(&ph, pr.Draft)
		discHashU64(&ph, uint64(pr.Subagents))
		discHashU64(&ph, uint64(pr.Events))
		progXor ^= ph
	}
	discHashU64(&h, progXor)
	discHashU64(&h, uint64(len(d.perms)))
	for i := range d.perms {
		discHashStr(&h, d.perms[i].ID)
		discHashStr(&h, d.perms[i].ExecID)
		discHashStr(&h, d.perms[i].Tool)
		discHashStr(&h, d.perms[i].Summary)
	}
	discHashU64(&h, uint64(len(d.resolvedPerms)))
	for i := range d.resolvedPerms {
		discHashStr(&h, d.resolvedPerms[i].ID)
		discHashStr(&h, d.resolvedPerms[i].Worker)
		discHashStr(&h, d.resolvedPerms[i].Behavior)
		discHashStr(&h, d.resolvedPerms[i].Source)
	}
	discHashStrMapXor(&h, d.live)
	return h
}

// discListRowSig 计算单行渲染所依赖的精确指纹（零堆分配）：
// 仅涵盖本行实际读取的非响应式字段，保证翻页/新消息/流式更新/高亮/loading 切换时未变动的历史行零重建。
func (a *app) discListRowSig(d *discDetail, it discListItem) uint64 {
	b := &a.disc
	h := discHashOffset64
	discHashStr(&h, it.kind)
	switch it.kind {
	case "newer":
		// loading/error 状态由 newerSig/newerErrSig 响应式驱动，按钮行本身无需重建
		return h
	case "chatter_group":
		discHashStr(&h, it.chatter.ID)
		discHashU64(&h, uint64(len(it.chatter.Msgs)))
		discHashBool(&h, b.chatterExpanded[it.chatter.ID])
		return h
	case "silent_group":
		discHashStr(&h, it.silentGroup.ID)
		discHashU64(&h, uint64(len(it.silentGroup.Turns)))
		discHashBool(&h, b.chatterExpanded[it.silentGroup.ID])
		return h
	case "exec_left":
		discHashStr(&h, it.msg.ID)
		discHashBool(&h, d.writable())
		discHashBool(&h, a.discIsDirect1on1(d))
		discHashBool(&h, len(d.perms) > 0)
		if ds := a.discDockFor(d.key); ds != nil {
			discHashBool(&h, ds.stopping)
		}
		discHashU64(&h, uint64(len(it.execs)))
		for _, x := range it.execs {
			a.mixDiscExecRowSig(&h, d, x, true)
		}
		return h
	case "msg_md":
		msg := it.msg
		owner := a.windowOwner()
		if owner == nil {
			owner = a
		}
		isLast := it.mdChunkIdx == it.mdChunkCount-1
		discHashStr(&h, msg.ID)
		discHashStr(&h, msg.Kind)
		discHashBool(&h, d.writable())
		discHashBool(&h, a.discIsDirect1on1(d))
		discHashF32(&h, a.mdSize())
		discHashU64(&h, uint64(it.mdChunkIdx))
		discHashU64(&h, uint64(it.mdChunkCount))
		discHashU64(&h, uint64(it.mdTopGap))
		discHashU64(&h, it.mdChunkSig)
		if strings.Contains(msg.Body, "k_") {
			discHashU64(&h, owner.chatTextTaskLinkSig(msg.Body))
		}
		if strings.ContainsAny(msg.Body, "@＠") {
			discHashU64(&h, d.mentionNamesHash(cmp.Or(a.selfID(d), d.info.Host), strings.TrimSpace(a.selfName(d))))
		}
		if isLast {
			a.mixDiscMessageTailSig(&h, d, msg)
		}
		return h
	}

	msg := it.msg
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	splitFirst := it.mdChunkCount > 1
	discHashStr(&h, msg.ID)
	discHashU64(&h, uint64(msg.Seq))
	discHashStr(&h, msg.Kind)
	discHashBool(&h, a.discIsDirect1on1(d))
	if strings.Contains(msg.Body, "k_") {
		discHashU64(&h, owner.chatTextTaskLinkSig(msg.Body))
	}
	discHashStr(&h, msg.AuthorID)
	discHashStr(&h, msg.AuthorMember)
	discHashStr(&h, msg.AuthorName)
	discHashStr(&h, msg.AuthorAgent)
	discHashStr(&h, msg.Outcome)
	discHashStr(&h, msg.Execution)
	discHashStr(&h, msg.Question)
	discHashStr(&h, msg.Quote)
	if !splitFirst {
		discHashStr(&h, msg.Report)
	}
	discHashStr(&h, msg.KeyBy)
	discHashBool(&h, msg.KeyAt != nil)
	discHashU64(&h, uint64(msg.CreatedAt.UnixNano()))
	discHashBool(&h, msg.Multi)
	discHashBool(&h, d.writable())
	targets := msg.targetList()
	discHashBool(&h, discHideSingleTargetTag(d, msg, targets))
	discHashStr(&h, a.selfName(d))
	if strings.ContainsAny(msg.Body, "@＠") {
		discHashU64(&h, d.mentionNamesHash(cmp.Or(a.selfID(d), d.info.Host), strings.TrimSpace(a.selfName(d))))
	}
	discHashBool(&h, strings.TrimSpace(msg.Body) != "")
	discHashU64(&h, uint64(it.mdChunkCount))
	if splitFirst {
		discHashU64(&h, it.mdChunkSig)
		discHashF32(&h, a.mdSize())
	}

	discHashU64(&h, uint64(len(targets)))
	for _, t := range targets {
		discHashStr(&h, t.ID)
		discHashStr(&h, t.Name)
		discHashStr(&h, t.Execution)
	}
	discHashU64(&h, uint64(len(msg.Choices)))
	for _, ch := range msg.Choices {
		discHashStr(&h, ch)
	}
	if !splitFirst && len(msg.Attachments) > 0 {
		a.mixDiscAttachmentsSig(&h, d, msg.Attachments)
	}
	if msg.Card != nil {
		discHashU64(&h, uint64(uintptr(unsafe.Pointer(msg.Card))))
		discHashStr(&h, msg.Card.Title)
		discHashStr(&h, msg.Card.Body)
		mixDiscCardTaskLinks(&h, owner, msg.Card)
		discHashBool(&h, b.extCardFallback[msg.ID])
		for pi := range msg.Card.Panels {
			discHashBool(&h, b.cardPanelOpen[fmt.Sprint(msg.ID, ":", pi)])
		}
	}
	if notice, ok := isManagedSubtaskMessage(msg); ok {
		discHashBool(&h, true)
		discHashStr(&h, notice.Status)
		discHashStr(&h, notice.Title)
		discHashStr(&h, notice.TaskID)
		discHashStr(&h, notice.Summary)
		discHashStr(&h, notice.Report)
		discHashBool(&h, b.subtaskOpen[msg.ID])
	}
	if msg.Kind != "reply" && msg.Kind != "delegate" {
		pf := parseFeishuDisplayBody(msg.Body)
		discHashBool(&h, pf.FromFeishu)
		discHashStr(&h, pf.Sender)
		discHashBool(&h, pf.HasPersona)
		discHashBool(&h, pf.IsOwnerPersona)
		if pf.Quote != nil {
			discHashStr(&h, pf.Quote.TargetID)
			discHashStr(&h, pf.Quote.MsgID)
			discHashStr(&h, pf.Quote.Author)
			discHashStr(&h, pf.Quote.Title)
			discHashStr(&h, pf.Quote.Text)
			if msg.Quote == "" && pf.Quote.TargetID == "" && pf.Quote.MsgID != "" {
				resolvedID := resolveFeishuQuoteTarget(d, msg, pf.Quote)
				discHashStr(&h, resolvedID)
				if resolvedID != "" {
					if q := d.msg(resolvedID); q != nil {
						discHashStr(&h, q.AuthorName)
						discHashStr(&h, discQuoteSummary(q))
					}
				}
			}
		}
	}
	if it.turnHeader != nil {
		t := it.turnHeader
		// t.Index 由 turnIndexSig 响应式渲染；运行中耗时由 execDurationView 局部定时刷新，均不入行指纹。
		discHashBool(&h, true)
		discHashBool(&h, discTurnShouldShowDivider(*t))
		discHashStr(&h, t.Key)
		discHashStr(&h, t.StatusKind)
		discHashStr(&h, t.StatusText)
		if t.ActiveExec == nil || !execDurationRunning(*t.ActiveExec) {
			discHashStr(&h, t.Duration)
		}
		discHashBool(&h, t.Starred)
		discHashBool(&h, t.FromLark)
		discHashBool(&h, discTurnShowLarkTag(d, t.FromLark))
		discHashStr(&h, d.info.LarkChatType)
		discHashU64(&h, uint64(t.CreatedAt.UnixNano()))
		if t.ActiveExec != nil {
			discHashStr(&h, t.ActiveExec.ID)
			discHashStr(&h, t.ActiveExec.State)
			discHashTimePtr(&h, t.ActiveExec.StartedAt)
		}
	}
	if it.syntheticQuote != nil {
		sq := it.syntheticQuote
		discHashBool(&h, true)
		discHashStr(&h, sq.TargetID)
		discHashStr(&h, sq.Text)
		if sq.TurnKey != "" {
			discHashStr(&h, sq.TurnKey)
			discHashStr(&h, sq.TurnSender)
		} else {
			discHashStr(&h, sq.Author)
		}
	}
	if len(it.supersededDrafts) > 0 {
		discHashU64(&h, uint64(len(it.supersededDrafts)))
		discHashBool(&h, b.draftOpen[msg.ID])
		for _, dr := range it.supersededDrafts {
			discHashStr(&h, dr.ID)
		}
	}
	if msg.Quote != "" {
		if q := d.msg(msg.Quote); q != nil {
			discHashBool(&h, true)
			discHashStr(&h, q.ID)
			discHashStr(&h, q.AuthorName)
			discHashStr(&h, discQuoteSummary(q))
		} else {
			discHashBool(&h, false)
		}
	}
	if msg.AuthorMember != "" {
		if mem := d.member(msg.AuthorMember); mem != nil {
			discHashStr(&h, mem.BotID)
			discHashStr(&h, mem.Agent)
			a.mixDiscRoleSig(&h, mem.BotID)
		}
	}
	if !splitFirst {
		a.mixDiscReplyAndDelegateSig(&h, d, msg, targets)
	}
	if msg.Kind == "question" {
		ans, ok := d.answerBody(msg.Question)
		discHashBool(&h, ok)
		discHashStr(&h, ans)
		discHashStr(&h, d.execs[msg.Execution].State)
		discHashBool(&h, b.sending)
		if msg.Multi {
			if dr, ok := b.multiAnswers[msg.Question]; ok {
				for _, sel := range dr.selected {
					discHashBool(&h, sel)
				}
			}
		}
	}
	return h
}

func (a *app) mixDiscAttachmentsSig(h *uint64, d *discDetail, atts []discAttachment) {
	root := a.discAttachmentRoot(d)
	discHashU64(h, uint64(len(atts)))
	for _, att := range atts {
		discHashStr(h, att.ID)
		discHashStr(h, att.Name)
		discHashStr(h, att.Path)
		discHashU64(h, uint64(att.Size))
		abs := filepath.Join(root, att.Path)
		discHashBool(h, d.attachmentMissing(abs))
		if isImagePath(att.Name) {
			if th := a.discThumbs.m[abs]; th != nil {
				discHashBool(h, th.failed)
				discHashBool(h, th.bm != nil)
				discHashU64(h, uint64(math.Float32bits(th.w)))
				discHashU64(h, uint64(math.Float32bits(th.h)))
			}
		}
	}
}

func (a *app) mixDiscMessageTailSig(h *uint64, d *discDetail, msg discMessage) {
	discHashStr(h, msg.Report)
	if len(msg.Attachments) > 0 {
		a.mixDiscAttachmentsSig(h, d, msg.Attachments)
	}
	targets := msg.targetList()
	a.mixDiscReplyAndDelegateSig(h, d, msg, targets)
}

func (a *app) mixDiscReplyAndDelegateSig(h *uint64, d *discDetail, msg discMessage, targets []discTargetRef) {
	b := &a.disc
	if msg.Kind == "reply" && msg.Execution != "" {
		if x, ok := d.execs[msg.Execution]; ok {
			discHashStr(h, x.ID)
			discHashStr(h, x.State)
			discHashStr(h, x.Model)
			discHashStr(h, x.Effort)
			discHashStr(h, x.WorkspaceID)
			a.mixDiscWorkspaceSig(h, x.WorkspaceID)
			a.mixDiscWorkspaceSig(h, d.info.WorkspaceID)
			discHashStr(h, x.WorkspaceLabel)
			discHashStr(h, x.Worker)
			discHashU64(h, uint64(x.TraceCount))
			discHashTimePtr(h, x.StartedAt)
			discHashTimePtr(h, x.EndedAt)
			discHashBool(h, d.alive(x))
			mixDiscDeliverableSig(h, x.Deliverable)
			openKey := "reply-" + x.ID
			discHashBool(h, b.traceOpen[openKey])
			discHashBool(h, b.traceBusy[x.ID])
			if td, ok := b.traceData[x.ID]; ok {
				discHashU64(h, uint64(td.EventCount))
				discHashU64(h, uint64(td.UpdatedAt.UnixNano()))
				discHashBool(h, td.Finalized)
				discHashU64(h, uint64(td.Summary.Tools))
				discHashU64(h, uint64(td.Summary.Commands))
				discHashU64(h, uint64(td.Summary.Skills))
				discHashU64(h, uint64(td.Summary.MCP))
				discHashU64(h, uint64(td.Summary.Web))
				discHashU64(h, uint64(td.Summary.Failed))
				discHashU64(h, uint64(len(td.Summary.Events)))
				discHashU64(h, uint64(len(td.Summary.Files)))
				for i := range td.Summary.Files {
					discHashStr(h, td.Summary.Files[i].Path)
				}
				discHashU64(h, uint64(len(td.Summary.Tests)))
				for i := range td.Summary.Tests {
					discHashStr(h, td.Summary.Tests[i].Status)
					discHashStr(h, td.Summary.Tests[i].Command)
				}
			}
		}
	}
	if msg.Kind == "delegate" {
		xs := d.execsFor(msg.ID, targets)
		discHashU64(h, uint64(len(xs)))
		for _, x := range xs {
			a.mixDiscExecRowSig(h, d, x, false)
		}
	}
}

func (a *app) mixDiscExecRowSig(h *uint64, d *discDetail, x discExec, includeMember bool) {
	b := &a.disc
	discHashStr(h, x.ID)
	discHashStr(h, x.Member)
	discHashStr(h, x.State)
	discHashStr(h, x.Reason)
	discHashStr(h, x.Reply)
	discHashStr(h, x.Worker)
	discHashStr(h, x.Agent)
	discHashStr(h, x.Model)
	discHashStr(h, x.Effort)
	discHashStr(h, x.WorkspaceID)
	a.mixDiscWorkspaceSig(h, x.WorkspaceID)
	discHashStr(h, x.WorkspaceLabel)
	discHashStr(h, x.RetryOf)
	discHashU64(h, uint64(x.TraceCount))
	discHashU64(h, uint64(x.QueueOrder))
	discHashU64(h, uint64(x.Acked))
	discHashBool(h, x.Confirmed)
	discHashBool(h, x.Terminal)
	discHashTimePtr(h, x.StartedAt)
	discHashTimePtr(h, x.EndedAt)
	mixDiscDeliverableSig(h, x.Deliverable)
	discHashBool(h, d.alive(x))
	discHashBool(h, retried(d, x))
	discHashBool(h, d.hasVisibleReply(x.ID))
	if x.State == "queued" {
		discHashBool(h, d.isFirstPendingForMember(x.Member, x.ID))
		if prev := d.activeExecForMember(x.Member, x.ID); prev != nil {
			discHashStr(h, prev.ID)
			discHashStr(h, prev.State)
		}
	}
	if mem := d.member(x.Member); mem != nil {
		if includeMember {
			discHashStr(h, mem.Name)
			discHashStr(h, mem.Agent)
			discHashBool(h, mem.RemovedAt != nil)
		}
		discHashStr(h, mem.BotID)
		a.mixDiscRoleSig(h, mem.BotID)
	}
	if pr, ok := d.progress[x.ID]; ok {
		discHashStr(h, pr.Phase)
		discHashStr(h, pr.Tool)
		discHashStr(h, pr.ToolInput)
		discHashStr(h, pr.Draft)
		discHashU64(h, uint64(pr.Subagents))
		discHashU64(h, uint64(pr.Events))
	}
	for _, perm := range d.perms {
		if perm.ExecID != x.ID {
			continue
		}
		discHashStr(h, perm.ID)
		discHashStr(h, perm.Tool)
		discHashStr(h, perm.Summary)
		discHashStr(h, perm.FullCommand)
		discHashBool(h, b.permBusy[perm.ID])
		discHashBool(h, b.permExpanded[perm.ID])
		discHashStr(h, b.permErr[perm.ID])
	}
	if x.Worker != "" {
		for _, rp := range d.resolvedPerms {
			if rp.Worker != x.Worker {
				continue
			}
			discHashStr(h, rp.ID)
			discHashStr(h, rp.Behavior)
			discHashStr(h, rp.Source)
		}
	}
	discHashBool(h, b.traceOpen[x.ID])
	discHashBool(h, b.traceBusy[x.ID])
	if td, ok := b.traceData[x.ID]; ok {
		discHashU64(h, uint64(td.EventCount))
		discHashU64(h, uint64(td.UpdatedAt.UnixNano()))
		discHashBool(h, td.Finalized)
		discHashU64(h, uint64(td.Summary.Tools))
		discHashU64(h, uint64(td.Summary.Commands))
		discHashU64(h, uint64(td.Summary.Failed))
		discHashU64(h, uint64(len(td.Summary.Events)))
	}
}

// discBannerHash 计算消息区下方状态横幅（归档底栏、暂停横幅）所需的最小指纹，
// 使普通消息流、分页与滚动更新不触发状态横幅重建。
func (a *app) discBannerHash(roomKey string) uint64 {
	h := discHashOffset64
	d := a.discDetailFor(roomKey)
	discHashStr(&h, roomKey)
	discHashBool(&h, d != nil)
	if d == nil {
		return h
	}
	discHashStr(&h, d.info.Status)
	if d.info.Status == "archived" {
		discHashStr(&h, a.archivedReturnTarget(d))
		discHashBool(&h, a.disc.sel == d.key && a.disc.focusInput == d.key)
		return h
	}
	discHashBool(&h, d.writable())
	for _, mem := range activeMembers(d) {
		if mem.Paused == "" {
			continue
		}
		queued := 0
		for _, x := range d.execs {
			if x.Member == mem.ID && (x.State == "queued" || x.State == "blocked") {
				queued++
			}
		}
		if queued > 0 {
			discHashStr(&h, mem.ID)
			discHashStr(&h, mem.Name)
			discHashU64(&h, uint64(queued))
		}
	}
	return h
}
