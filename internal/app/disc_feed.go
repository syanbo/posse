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
}

func discEmptyText(m locales.Messages, b *discBoard, d *discDetail) string {
	if b.filter[d.key] != "" && len(d.msgs) > 0 {
		return m.DiscFilterEmpty()
	}
	if d.effectiveBotID() == "" || len(activeMembers(d)) > 1 {
		return m.DiscNoMessagesHint()
	}
	return ""
}

// discMessagesPersistent 将消息虚拟列表持久化挂载在当前讨论详情实例上：
// 同一讨论内翻页、新消息到达、b.older 翻转、d.follow 翻转、b.flash/b.quote 变更均只通过响应式信号增量更新，
// 不销毁重建 ui.List，复用已挂载行节点与测宽缓存。
func (a *app) discMessagesPersistent(d *discDetail, isVisible func() bool, discHold *dragHoldState, discHoldSig *ui.Signal[uint64]) {
	m := L()
	b := &a.disc
	s := d.scrollState()
	const inset = discContentInset - discMessagePadX

	olderSig := ui.NewSignal(b.older)
	olderErrSig := ui.NewSignal("")
	moreSig := ui.NewSignal(d.more)
	flashSig := ui.NewSignal("")
	flashSel := ui.NewSelector(flashSig)
	moreAfterSig := ui.NewSignal(d.moreAfter)
	unreadAfterSig := ui.NewSignal(countAfter(d.msgs, d.seen))
	turnIndexSig := ui.NewSignal(uint64(0))
	turnIndices := map[string]int{}
	turnIndexOf := func(key string) int {
		turnIndexSig.Get()
		return turnIndices[key]
	}

	itemByKey := map[string]discListItem{}
	itemIdxByKey := map[string]int{}
	var curItems []discListItem
	var curRows []discListRow
	var lastFeedHash uint64
	var hasFeedHash bool

	type discListSlotKey struct {
		hasRows  bool
		resetGen uint64
	}
	rowsSig := ui.NewSignalFunc([]discListRow(nil), nil)
	listSlotSig := ui.NewSignal(discListSlotKey{})
	var listResetGen uint64
	emptyTextSig := ui.NewSignal("")
	filterBarSig := ui.NewSignal(discFilterBarKey{})
	scrollCmdSig := ui.NewSignal(discScrollCmd{revealRow: -1})
	var nextCmdSeq uint64
	var appliedCmdSeq uint64
	var cancelFlashTimer func()
	ui.OnCleanup(func() {
		if cancelFlashTimer != nil {
			cancelFlashTimer()
			cancelFlashTimer = nil
		}
	})

	var box ui.Element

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

		// 1. 跳转高亮状态（O(1) 选择器局部变色，不重建列表与行）
		activeFlash := ""
		if isCurrent && b.flash != "" {
			if time.Since(b.flashAt) > 2*time.Second {
				b.flash = ""
			} else {
				activeFlash = b.flash
			}
		}
		if initial {
			flashSig = ui.NewSignal(activeFlash)
			flashSel = ui.NewSelector(flashSig)
		} else {
			flashSig.Set(activeFlash)
		}
		if activeFlash != "" {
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

		// 2. 分页加载态与更早页可用态（仅刷新悬浮胶囊与底部 newer 按钮行，不重建列表与消息行）
		curOlderErr := ""
		if b.olderErrKey == d.key {
			curOlderErr = b.olderErr
		}
		if initial {
			olderErrSig = ui.NewSignal(curOlderErr)
			moreSig = ui.NewSignal(d.more)
		} else {
			olderSig.Set(b.older)
			olderErrSig.Set(curOlderErr)
			moreSig.Set(d.more)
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
					if r.key != "older" && r.key != "newer" {
						hadContent = true
						break
					}
				}
				if hadContent {
					for _, r := range rows {
						if r.key == "older" || r.key == "newer" {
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
			lastFeedHash = feedHash
			hasFeedHash = true

			fb := discFilterBarState(d, b.filter[d.key], turns)
			emptyTxt := discEmptyText(m, b, d)
			if initial {
				filterBarSig = ui.NewSignal(fb)
				emptyTextSig = ui.NewSignal(emptyTxt)
				rowsSig = ui.NewSignalFunc(rows, nil)
				listSlotSig = ui.NewSignal(discListSlotKey{hasRows: len(rows) > 0, resetGen: listResetGen})
			} else {
				filterBarSig.Set(fb)
				emptyTextSig.Set(emptyTxt)
				if rowsChanged {
					rowsSig.Set(rows)
				}
				if disjointContent {
					listResetGen++
				}
				listSlotSig.Set(discListSlotKey{hasRows: len(rows) > 0, resetGen: listResetGen})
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
				b.reveal, b.revealed = "", b.reveal
				wantScrollEnd = false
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
		userScrolledUp := false
		triggerAutoOlder := func() {
			if !d.more || b.older || d.listEl == nil || !d.listEl.Valid() {
				return
			}
			if ui.Untrack(s.MaxY) <= 2 {
				d.holdPlace()
				d.listEl.HoldPlace()
			}
			a.loadOlderAuto(d.key)
			a.markDiscDirty()
		}
		box.OnScroll(func(ev ui.ScrollEvent) bool {
			if ev.DY < 0 {
				userScrolledUp = true
				if d.more && !b.older && d.listEl != nil && d.listEl.Valid() {
					maxY := ui.Untrack(s.MaxY)
					y := ui.Untrack(s.Y)
					if maxY <= 2 || y <= 24 {
						triggerAutoOlder()
					}
				}
			} else if ev.DY > 0 {
				userScrolledUp = false
			}
			return false
		})
		box.Children(func() {
			ui.DynamicOn(listSlotSig.Get, func(slot discListSlotKey) {
				if !slot.hasRows {
					d.listEl = nil
					// 空态不绑定列表的 ScrollState，避免把非空态保存的锚点与偏移覆写归零。
					ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
						ui.DynamicOn(emptyTextSig.Get, func(emptyText string) {
							if emptyText != "" {
								ui.Column().Style(style.Padding(12, inset, 16, inset), style.Gap(16)).Children(func() {
									bodyText(emptyText, style.Padding(0, discMessagePadX), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
								})
							}
						})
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
							a.discMessageMDChunkRowLive(d, it, flashSel)
							return
						}
						// 以行顶 12px 内边距替代 ui.List 统一 Gap(12)，保证同消息内 msg + msg_md 续块 0px 贴合无缝。
						ui.Box().Style(style.Padding(discFeedRowGap, 0, 0, 0)).Children(func() {
							switch it.kind {
							case "newer":
								discLoadPageRowLive("newer", m.DiscLoadNewer(), olderSig.Get, func() { a.loadNewer(d.key); a.markDiscDirty() })
							case "chatter_group":
								a.discChatterGroupRow(it.chatter)
							case "silent_group":
								a.discSilentGroupRow(it.silentGroup)
							case "exec_left":
								a.discAgentExecRow(d, it.msg, it.execs)
							default:
								a.discMessageRowItemLive(d, it, flashSel, turnIndexOf)
							}
						})
					})
				}).EstimatedRowHeight(discChatEstimatedRowH).NearEnd(4).EndReached(func(int) {
					if d.moreAfter && !b.older {
						a.loadNewerAuto(d.key)
						a.markDiscDirty()
					}
				})
				listEl.Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(discStreamTopPad-discFeedRowGap, inset, 24, inset))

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
						userScrolledUp = false
						scrollingToEnd = false
						listEl.ScrollTo(cmd.revealRow, cmd.revealAlign)
					} else if cmd.scrollEnd && !d.moreAfter {
						userScrolledUp = false
						scrollingToEnd = true
						listEl.ScrollToEnd()
					}
				})

				// 独立的滚动状态监听：用 ui.Watch 在非 owned 作用域同步 d.follow、未读气泡、已读序号与顶部自动预加载，
				// 既不触发列表重建，也避免在 Effect 内调用 markDirty 产生 WriteInOwnedScope 违规。
				type scrollSnap struct {
					y, my     float32
					listAtEnd bool
					visible   bool
				}
				ui.Watch(func() scrollSnap {
					vis := isVisible == nil || isVisible()
					return scrollSnap{y: s.Y(), my: s.MaxY(), listAtEnd: listEl.AtEnd(), visible: vis}
				}, func(cur, prev scrollSnap) {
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
					if userScrolledUp && cur.y < prev.y && cur.my > 2 && !cur.listAtEnd && d.more && !b.older && listEl.Valid() {
						first, _ := listEl.Visible()
						if first <= discAutoLoadOlderRows || cur.y < discAutoLoadOlderPx {
							triggerAutoOlder()
						}
					}
				})
			})

			// 顶部悬浮「加载更早的消息 / 加载中 / 重试」胶囊：不占 ui.List 的 rows[0]，保证 v.anchorKey 永锚在真实消息行上。
			type discOlderKey struct {
				show    bool
				loading bool
				errMsg  string
				theme   *ui.Theme
				locale  string
			}
			ui.DynamicOn(func() discOlderKey {
				c := ui.Current()
				if !listSlotSig.Get().hasRows {
					return discOlderKey{theme: currentTheme(c), locale: c.Locale()}
				}
				loading := olderSig.Get()
				errMsg := olderErrSig.Get()
				more := moreSig.Get()
				if !more && !loading && errMsg == "" {
					return discOlderKey{theme: currentTheme(c), locale: c.Locale()}
				}
				y, my := s.Y(), s.MaxY()
				nearTop := my <= 2 || y <= 24
				nearErr := my <= 2 || y <= discAutoLoadOlderPx
				if !nearErr && d.listEl != nil && d.listEl.Valid() {
					first, _ := d.listEl.Visible()
					nearErr = first <= discAutoLoadOlderRows
				}
				return discOlderKey{
					show:    loading || (errMsg != "" && nearErr) || (more && nearTop),
					loading: loading,
					errMsg:  errMsg,
					theme:   currentTheme(c),
					locale:  c.Locale(),
				}
			}, func(k discOlderKey) {
				if !k.show {
					return
				}
				_, p := curPalette()
				triggerManual := func() {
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
					switch {
					case k.loading:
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
							hexSpinner(fsSmall, style.Palette.Accent, m.CommonLoading())
							smallText(m.CommonLoading(), style.Palette.TextMuted, style.SingleLine(true))
						})
					case k.errMsg != "":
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
						).Role(ui.RoleButton).Label(m.CommonRetry()).Tooltip(k.errMsg)
						elevFloat(btn)
						btn.Children(func() {
							styledIcon(iconRefresh, fsSmall, style.Palette.Danger)
							smallText(m.CommonRetry(), style.Palette.Danger, style.SingleLine(true))
						})
						pressable(btn).OnClick(triggerManual)
					default:
						btn := ui.Row().Key("older").Style(
							style.Height(h),
							style.Padding(0, 12),
							style.Gap(4),
							style.Radius(full(h)),
							style.Background(p.raised),
							style.BorderWidth(hairline),
							style.BorderColor(p.line),
							style.Hover(style.Background(p.wash)),
							hoverColorTransition,
							style.Align(style.Center),
						).Role(ui.RoleButton).Label(m.DiscLoadOlder())
						elevFloat(btn)
						btn.Children(func() {
							smallText(m.DiscLoadOlder(), style.Palette.TextMuted, style.SingleLine(true))
						})
						pressable(btn).OnClick(triggerManual)
					}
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

// discFeedHash 计算消息区行投影所需的最小结构指纹（零堆分配），
// 显式排除 b.older、b.flash、b.quote、d.follow 与纯流式正文内容，供持久化列表快速跳过无意义重投影。
func (a *app) discFeedHash(d *discDetail) uint64 {
	h := discHashOffset64
	b := &a.disc
	discHashStr(&h, d.key)
	discHashStr(&h, d.info.Status)
	discHashStr(&h, d.info.BotID)
	discHashStr(&h, a.selfID(d))
	discHashStr(&h, a.selfName(d))
	discHashStr(&h, d.info.WorkspaceID)
	a.mixDiscWorkspaceSig(&h, d.info.WorkspaceID)
	if owner := a.rolesOwner(); owner != nil {
		discHashBool(&h, owner.roles.loaded)
	} else {
		discHashBool(&h, false)
	}
	discHashBool(&h, d.info.Lark)
	discHashStr(&h, d.info.LarkChatType)
	discHashStr(&h, d.info.LarkChatName)
	discHashBool(&h, d.more)
	discHashBool(&h, d.moreAfter)
	discHashBool(&h, b.sending)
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
	case "older", "newer":
		// loading 状态由 olderSig 响应式驱动，按钮行本身无需随 b.older 翻转重建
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
		discHashU64(&h, uint64(len(it.execs)))
		for _, x := range it.execs {
			a.mixDiscExecRowSig(&h, d, x, true)
		}
		return h
	case "msg_md":
		msg := it.msg
		isLast := it.mdChunkIdx == it.mdChunkCount-1
		discHashStr(&h, msg.ID)
		discHashStr(&h, msg.Kind)
		discHashBool(&h, d.writable())
		discHashF32(&h, a.mdSize())
		discHashU64(&h, uint64(it.mdChunkIdx))
		discHashU64(&h, uint64(it.mdChunkCount))
		discHashU64(&h, uint64(it.mdTopGap))
		discHashU64(&h, it.mdChunkSig)
		if strings.ContainsAny(msg.Body, "@＠") {
			discHashU64(&h, d.mentionNamesHash(cmp.Or(a.selfID(d), d.info.Host), strings.TrimSpace(a.selfName(d))))
		}
		if isLast {
			a.mixDiscMessageTailSig(&h, d, msg)
		}
		return h
	}

	msg := it.msg
	splitFirst := it.mdChunkCount > 1
	discHashStr(&h, msg.ID)
	discHashU64(&h, uint64(msg.Seq))
	discHashStr(&h, msg.Kind)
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
