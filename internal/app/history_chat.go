package app

import (
	"cmp"
	"context"
	"errors"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/history"
)

const (
	historyChatInitialLimit    = 200
	historyChatInitialUnits    = 80
	historyChatInitialMaxRaw   = 800
	historyChatSearchHitLimit  = 800
	historyChatLoadOlderLimit  = 120
	historyChatLoadOlderUnits  = 60
	historyChatLoadOlderMaxRaw = 600
	historyHitSnippetProbeRune = 80
)

func (d *historyDetail) closeChatView() {
	if d == nil {
		return
	}
	if d.chatLoadCancel != nil {
		d.chatLoadCancel()
		d.chatLoadCancel = nil
	}
	d.chatLoadReq++
	d.chatLoadingOlder = false
	d.chatOlderErr = ""
	d.chatOlderRetryAt = time.Time{}
	if d.chatView == nil {
		return
	}
	cv := d.chatView
	if cv.copiedStop != nil {
		cv.copiedStop()
		cv.copiedStop = nil
	}
	if cv.flashStop != nil {
		cv.flashStop()
		cv.flashStop = nil
	}
	cv.closeChatImages()
	d.chatView = nil
}

// applyReload 在后台轮询/索引刷新时判断会话内容是否实质变化：
// 未变化时仅原地刷新元信息（Terminal/Context/Title），完整保留已前插旧页、折叠态与 ⌘F 查找栏。
func (d *historyDetail) applyReload(next *historyDetail) bool {
	if d == nil || next == nil || sessionKey(d.Session) != sessionKey(next.Session) {
		return false
	}
	if len(d.ChatMessages) == 0 || len(next.ChatMessages) == 0 {
		return false
	}
	sameTail := next.ChatEnd == d.ChatEnd &&
		len(next.Messages) == len(d.Messages) &&
		next.Session.UpdatedAt.Equal(d.Session.UpdatedAt)
	if !sameTail {
		return false
	}
	d.Terminal = next.Terminal
	d.Context = next.Context
	d.Session = next.Session
	next.closeImages()
	return true
}

// mergeReloadFrom 在后台刷新发现同一会话确有尾部新增消息时，合并保留用户此前已前插的早期历史消息、
// 折叠状态与页内 ⌘F 查找状态，避免 15 秒轮询打断阅读。
func (d *historyDetail) mergeReloadFrom(prev *historyDetail) {
	if d == nil || prev == nil {
		return
	}
	d.inheritChatState(prev)
	if len(prev.ChatMessages) == 0 || len(d.ChatMessages) == 0 {
		return
	}
	inNew := make(map[string]struct{}, len(d.ChatMessages))
	for _, m := range d.ChatMessages {
		inNew[m.ID] = struct{}{}
	}
	var earlier []history.ChatMessage
	for _, m := range prev.ChatMessages {
		if _, exists := inNew[m.ID]; exists {
			break
		}
		earlier = append(earlier, m)
	}
	if len(earlier) > 0 {
		d.ChatMessages = append(earlier, d.ChatMessages...)
		d.ChatBefore = prev.ChatBefore
		d.ChatHasMore = prev.ChatHasMore
		d.chatPrependSeq = prev.chatPrependSeq + 1
	}
}

// inheritChatState 在后台索引刷新重读同一历史会话时，保留用户已展开的步骤组、单步详情、改动文件卡与查找栏状态。
func (d *historyDetail) inheritChatState(prev *historyDetail) {
	if d == nil || prev == nil {
		return
	}
	d.opened, d.openedV = prev.opened, prev.openedV
	if prev.chatView == nil {
		return
	}
	cv := prev.chatView
	d.savedChatOpened = cv.opened
	d.savedChatToolOpened = cv.toolOpened
	d.savedChatChangedOpen = cv.changedOpen
	d.savedChatChangedFileOpen = cv.changedFileOpen
	d.savedChatFindOpen = cv.findOpen
	d.savedChatFindQuery = cv.findQuery
	d.savedChatFindCur = cv.findCur
	d.savedChatFindFocused = cv.findFocused || (cv.findInputEl != nil && cv.findInputEl.Valid() && cv.findInputEl.Focused())
}

func (d *historyDetail) ensureChatView(a *app, scroll *ui.ScrollState) *sessionCardView {
	if d.chatView == nil {
		if scroll == nil {
			scroll = ui.NewScrollState()
		}
		cv := &sessionCardView{
			readOnly:        true,
			historyDetail:   d,
			opened:          d.savedChatOpened,
			toolOpened:      d.savedChatToolOpened,
			changedOpen:     d.savedChatChangedOpen,
			changedFileOpen: d.savedChatChangedFileOpen,
			findOpen:        d.savedChatFindOpen,
			findQuery:       d.savedChatFindQuery,
			findCur:         d.savedChatFindCur,
			findFocused:     d.savedChatFindFocused,
			findAnimated:    d.savedChatFindOpen,
			historyHitSeq:   -1,
			scroll:          scroll,
			revSig:          ui.NewSignal[uint64](0),
			copiedSig:       ui.NewSignal(""),
			atEndSig:        ui.NewSignal(false),
			activeTurnSig:   ui.NewSignal(""),
			findOpenSig:     ui.NewSignal(d.savedChatFindOpen),
			findFocusSig:    ui.NewSignal[uint64](0),
			findSig:         ui.NewSignal[uint64](0),
		}
		cv.onLoadOlder = func(manual bool) {
			d.loadOlderChat(a, manual)
		}
		d.savedChatOpened = nil
		d.savedChatToolOpened = nil
		d.savedChatChangedOpen = nil
		d.savedChatChangedFileOpen = nil
		d.savedChatFindOpen = false
		d.savedChatFindQuery = ""
		d.savedChatFindCur = 0
		d.savedChatFindFocused = false
		d.chatView = cv
		if cv.findOpen && strings.TrimSpace(cv.findQuery) != "" {
			d.ensureChatModel(cv)
			a.recomputeChatFind(cv, false, false)
		}
	}
	cv := d.chatView
	cv.historyDetail = d
	if scroll != nil {
		cv.scroll = scroll
	}
	return cv
}

func (d *historyDetail) loadOlderChat(a *app, manual bool) {
	if d == nil || !d.ChatHasMore || d.chatLoadingOlder || d.ChatBefore <= 0 {
		return
	}
	if !manual && !d.chatOlderRetryAt.IsZero() && time.Now().Before(d.chatOlderRetryAt) {
		return
	}
	r := d.request
	if r.app == nil {
		r = a.request()
	}
	if !r.current() || r.client == nil {
		return
	}
	if d.chatLoadCancel != nil {
		d.chatLoadCancel()
		d.chatLoadCancel = nil
	}
	if manual {
		d.chatOlderRetryAt = time.Time{}
	}
	d.chatLoadingOlder = true
	d.chatOlderErr = ""
	d.chatLoadReq++
	reqID := d.chatLoadReq
	before := d.ChatBefore
	sess := d.Session
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	d.chatLoadCancel = cancel
	if d.chatView != nil {
		d.chatView.notifyDirty(a)
	}

	go func() {
		var res historyDetail
		err := r.invoke(ctx, "history.show", map[string]any{
			"session":       sess.ID,
			"path":          sess.Path,
			"chat":          true,
			"chatLimit":     historyChatLoadOlderLimit,
			"chatUnits":     historyChatLoadOlderUnits,
			"chatMaxRaw":    historyChatLoadOlderMaxRaw,
			"chatAlignTurn": true,
			"chatBefore":    before,
		}, &res)
		cancel()
		r.update(func() {
			if d.chatLoadReq != reqID {
				return
			}
			d.chatLoadCancel = nil
			d.chatLoadingOlder = false
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					d.chatOlderErr = errtext.Text(err)
					d.chatOlderRetryAt = time.Now().Add(chatOlderFailBackoff)
					a.err = d.chatOlderErr
				}
				if d.chatView != nil {
					d.chatView.notifyDirty(a)
				}
				return
			}
			d.chatOlderErr = ""
			d.chatOlderRetryAt = time.Time{}
			anchorID := ""
			if len(d.ChatMessages) > 0 {
				anchorID = d.ChatMessages[0].ID
			}
			if len(res.ChatMessages) > 0 {
				seen := make(map[string]struct{}, len(d.ChatMessages))
				for _, m := range d.ChatMessages {
					seen[m.ID] = struct{}{}
				}
				prefix := make([]history.ChatMessage, 0, len(res.ChatMessages))
				for _, m := range res.ChatMessages {
					if _, dup := seen[m.ID]; !dup {
						prefix = append(prefix, m)
					}
				}
				if len(prefix) > 0 {
					d.ChatMessages = append(prefix, d.ChatMessages...)
					d.chatPrependSeq++
				}
			}
			d.ChatBefore = res.ChatBefore
			d.ChatHasMore = res.ChatHasMore && res.ChatBefore > 0 && res.ChatBefore < before
			if d.chatView != nil {
				if anchorID != "" {
					d.chatView.pendingAnchorMsgID = anchorID
					d.chatView.pendingPrependManual = manual
				}
				// 重建模型、子会话映射与搜索命中高亮，使新拉入的早期轮次立即获得命中与子会话挂接。
				d.ensureChatModel(d.chatView)
				if d.chatView.findOpen {
					a.recomputeChatFind(d.chatView, false, false)
					d.chatView.bumpFind()
				}
				d.chatView.notifyDirty(a)
			}
		})
	}()
}

func (d *historyDetail) ensureChatModel(cv *sessionCardView) (*chatTranscriptModel, []history.Message) {
	cacheKey := chatModelCacheKey{
		gen:        int(d.imageReq),
		prependSeq: d.chatPrependSeq,
		endOffset:  d.ChatEnd,
		msgCount:   len(d.ChatMessages),
		turnActive: false,
	}
	if cv.chatModel == nil || cv.chatModelKey != cacheKey {
		st := chatStoreState{
			Agent:          d.Session.Agent,
			SessionID:      d.Session.ID,
			TranscriptPath: d.Session.Path,
			Messages:       d.ChatMessages,
			BeforeOffset:   d.ChatBefore,
			EndOffset:      d.ChatEnd,
			HasMore:        d.ChatHasMore,
		}
		cv.chatModel = buildChatTranscriptModel(&st, false)
		cv.chatModelKey = cacheKey
		cv.historySubagents, d.unmatchedSubagents = mapHistorySubagents(d, cv.chatModel)
	}
	cv.historyHitRowID = resolveHistoryHitRow(d, cv.chatModel, cv.historyHitSeq, cv.historyQueryWords)
	return cv.chatModel, d.unmatchedSubagents
}

func earliestLoadedChatNano(msgs []history.ChatMessage) int64 {
	var earliest int64
	for _, m := range msgs {
		if m.Timestamp != nil && *m.Timestamp > 0 {
			ns := *m.Timestamp * int64(time.Millisecond)
			if earliest == 0 || ns < earliest {
				earliest = ns
			}
		}
	}
	return earliest
}

// mapHistorySubagents 将 SQLite 索引里的子会话引用（Child/ChildPath）挂接到对应的步骤组，
// 未在当前已加载页找到对应步骤组的子会话通过返回值动态渲染在顶部，避免错挂到尾页无关步骤组。
func mapHistorySubagents(d *historyDetail, model *chatTranscriptModel) (map[string][]history.Message, []history.Message) {
	if d == nil || model == nil {
		return nil, nil
	}
	seenPath := map[string]bool{}
	var subs []history.Message
	for _, m := range d.Messages {
		if m.ChildPath == "" || seenPath[m.ChildPath] {
			continue
		}
		seenPath[m.ChildPath] = true
		subs = append(subs, m)
	}
	if len(subs) == 0 {
		return nil, nil
	}
	var groups []*chatStepGroup
	for _, n := range model.Nodes {
		if n.IsSteps && n.Group != nil {
			groups = append(groups, n.Group)
		}
	}
	if len(groups) == 0 {
		return nil, subs
	}

	earliestNano := earliestLoadedChatNano(d.ChatMessages)
	mapped := map[string][]history.Message{}
	claimed := map[string]bool{}
	var unmatched []history.Message
	for _, sub := range subs {
		target := matchSubagentGroup(d, sub, groups, earliestNano, claimed)
		if target != nil {
			mapped[target.ID] = append(mapped[target.ID], sub)
			claimed[target.ID] = true
		} else {
			unmatched = append(unmatched, sub)
		}
	}
	return mapped, unmatched
}

func matchSubagentGroup(d *historyDetail, sub history.Message, groups []*chatStepGroup, earliestNano int64, claimed map[string]bool) *chatStepGroup {
	idKey := sub.Child
	shortKey := idKey
	if len(shortKey) > 8 {
		shortKey = shortKey[:8]
	}
	// 1. 优先按子会话 ID 或前 8 位在工具入参/输出中精确配对。
	if shortKey != "" {
		for _, g := range groups {
			for _, it := range g.Items {
				if it.Kind != "tool" {
					continue
				}
				if strings.Contains(it.Output, shortKey) || strings.Contains(it.InputRaw, shortKey) || strings.Contains(it.Summary, shortKey) {
					return g
				}
			}
		}
	}
	// 若子会话时间明显早于当前已加载首条消息，属于尚未翻出的早期轮次，交由顶部兜底条展示。
	if d.ChatHasMore && !sub.At.IsZero() && earliestNano != 0 && sub.At.UnixNano() < earliestNano-int64(30*time.Second) {
		return nil
	}
	// 2. 其次在含 agent 类别工具的步骤组里按 2 分钟窗口内时间最近配对。
	const maxMatchDelta = int64(2 * time.Minute)
	var bestAgent *chatStepGroup
	bestAgentDist := maxMatchDelta + 1
	subNano := sub.At.UnixNano()
	var singleUnclaimedAgent *chatStepGroup
	unclaimedAgentCount := 0
	for _, g := range groups {
		hasAgentTool := false
		var gNano int64
		for _, it := range g.Items {
			if it.Kind == "tool" && chatToolCategory(it.ToolName) == "agent" {
				hasAgentTool = true
				if it.AtUnixNano != 0 {
					gNano = it.AtUnixNano
				}
			}
		}
		if !hasAgentTool {
			continue
		}
		if !claimed[g.ID] {
			unclaimedAgentCount++
			singleUnclaimedAgent = g
		}
		if !sub.At.IsZero() && gNano != 0 {
			if dist := absInt64(gNano - subNano); dist <= maxMatchDelta && dist < bestAgentDist {
				bestAgentDist = dist
				bestAgent = g
			}
		}
	}
	if bestAgent != nil {
		return bestAgent
	}
	// 无时间戳且全会话已加载完、且仅剩一个未认领的 agent 步骤组时才安全挂接。
	if !d.ChatHasMore && unclaimedAgentCount == 1 && singleUnclaimedAgent != nil {
		return singleUnclaimedAgent
	}
	return nil
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// resolveHistoryHitRow 将历史搜索结果的 SQLite hitSeq 与查询词定位到结构化对话模型里的目标行 ID。
func resolveHistoryHitRow(d *historyDetail, model *chatTranscriptModel, hitSeq int, words []string) string {
	if d == nil || model == nil || (hitSeq < 0 && len(words) == 0) {
		return ""
	}
	var hitMsg *history.Message
	if hitSeq >= 0 {
		for i := range d.Messages {
			if d.Messages[i].Seq == hitSeq {
				hitMsg = &d.Messages[i]
				break
			}
		}
	}
	earliestNano := earliestLoadedChatNano(d.ChatMessages)
	hitOutsideTail := hitMsg != nil && d.ChatHasMore && !hitMsg.At.IsZero() && earliestNano != 0 &&
		hitMsg.At.UnixNano() < earliestNano-int64(30*time.Second)

	if hitMsg != nil {
		rawText := strings.TrimSpace(hitMsg.Text)
		needle := strings.ToLower(clipRunesPlain(rawText, historyHitSnippetProbeRune))
		shortNeedle := strings.ToLower(clipRunesPlain(rawText, 16))
		bestID := ""
		bestScore := 0
		bestDist := int64(1<<62 - 1)
		hitNano := hitMsg.At.UnixNano()
		wantStep := hitMsg.Role == "tool" || hitMsg.Role == "reasoning"

		matchTextScore := func(hay string) int {
			if hay == "" {
				return 0
			}
			low := strings.ToLower(hay)
			if needle != "" && strings.Contains(low, needle) {
				return 4
			}
			if shortNeedle != "" && len([]rune(shortNeedle)) >= 6 && strings.Contains(low, shortNeedle) {
				return 3
			}
			if !hitOutsideTail && len(words) > 0 && containsAnyWord(low, words) {
				return 2
			}
			return 0
		}

		for _, node := range model.Nodes {
			score := 0
			var nodeNano int64
			var rowID string
			if node.IsSteps && node.Group != nil {
				rowID = node.Group.ID
				for _, it := range node.Group.Items {
					if nodeNano == 0 && it.AtUnixNano != 0 {
						nodeNano = it.AtUnixNano
					}
					if s := max(matchTextScore(it.Text), max(matchTextScore(it.Summary), max(matchTextScore(it.Output), matchTextScore(it.InputRaw)))); s > score {
						score = s
						if it.AtUnixNano != 0 {
							nodeNano = it.AtUnixNano
						}
					}
				}
				if wantStep {
					if score > 0 {
						score++
					} else if !hitOutsideTail && !hitMsg.At.IsZero() && nodeNano != 0 && absInt64(nodeNano-hitNano) <= int64(5*time.Second) {
						score = 1
					}
				}
			} else {
				rowID = node.Entry.id
				nodeNano = node.Entry.atUnixNano
				score = matchTextScore(node.Entry.text)
				if !wantStep && node.Entry.role == hitMsg.Role {
					if score > 0 {
						score++
					} else if !hitOutsideTail && !hitMsg.At.IsZero() && nodeNano != 0 && absInt64(nodeNano-hitNano) <= int64(5*time.Second) {
						score = 1
					}
				}
			}
			if score == 0 {
				continue
			}
			dist := int64(0)
			if !hitMsg.At.IsZero() && nodeNano != 0 {
				dist = absInt64(nodeNano - hitNano)
			}
			if score > bestScore || (score == bestScore && dist < bestDist) {
				bestScore = score
				bestDist = dist
				bestID = rowID
			}
		}
		if hitOutsideTail && bestScore < 4 {
			// 目标命中明显早于当前已加载尾页，避免用宽泛关键词误高亮尾页无关消息。
			return ""
		}
		if bestID != "" {
			return bestID
		}
	}
	// 仅在没有明确早于尾页的 hitMsg 时，按搜索词退回定位首个含查询词的节点。
	if !hitOutsideTail && len(words) > 0 {
		for _, node := range model.Nodes {
			if node.IsSteps && node.Group != nil {
				for _, it := range node.Group.Items {
					if containsAnyWord(it.Text+"\n"+it.Summary+"\n"+it.Output, words) {
						return node.Group.ID
					}
				}
				continue
			}
			if containsAnyWord(node.Entry.text, words) {
				return node.Entry.id
			}
		}
	}
	return ""
}

func clipRunesPlain(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func containsAnyWord(text string, words []string) bool {
	if len(words) == 0 || text == "" {
		return false
	}
	low := strings.ToLower(text)
	for _, w := range words {
		if w != "" && strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func (a *app) historyChatPaneIdx(d *historyDetail) (paneIdx int, rightmost bool) {
	if d == nil || a.selected == historyBoardID || a.selected == "" {
		return -1, false
	}
	w := a.workspace(a.selected)
	if w == nil {
		return -1, false
	}
	if a.previewingParked(w) != nil && a.parkedPreview.detail == d {
		col := a.parkedPreviewCol(w)
		if col >= 0 && col < len(a.cols) {
			return col, a.cols[col].right
		}
		return -1, false
	}
	if col := a.colOf(docKey(&fileDoc{fileDocument: &fileDocument{path: historyDocPath(d.Session)}})); col >= 0 && col < len(a.cols) {
		return col, a.cols[col].right
	}
	return -1, false
}

// renderHistoryChatTranscript 用新版结构化对话视图渲染只读历史会话（全局历史、工作区历史标签、休眠预览共用）。
func (a *app) renderHistoryChatTranscript(pane ui.Element, d *historyDetail, scroll *ui.ScrollState, placed *bool, hitSeq int, query string, imageReq uint64) {
	c := ui.Current()
	_, p := curPalette()
	cv := d.ensureChatView(a, scroll)
	words := queryWords(query)
	cv.historyQueryWords = words
	cv.historyHitSeq = hitSeq
	d.ensureChatModel(cv)
	hitRowID := cv.historyHitRowID
	paneIdx, rightmost := a.historyChatPaneIdx(d)
	isWorkspaceSurface := a.selected != historyBoardID

	pane.Style(style.Grow(1), style.Shrink(1), style.Overflow(style.Clip)).Children(func() {
		// 顶部未配对子会话兜底条订阅 cv.trackView，加载早期页配对成功后自动收起。
		ui.DynamicOn(func() uint64 {
			cv.trackView(a)
			_, unmatched := d.ensureChatModel(cv)
			return historySubagentSig(unmatched)
		}, func(sig uint64) {
			if sig == 0 {
				return
			}
			_, unmatched := d.ensureChatModel(cv)
			if len(unmatched) == 0 {
				return
			}
			a.transcriptColumn(func() {
				ui.Row().Style(style.Padding(8, 0, 0, 0), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					a.subagentButtons(d.Session, unmatched)
				})
			})
		})

		stage := ui.Box().Key("hist-chat-stage:"+sessionKey(d.Session)).Style(
			style.Grow(1),
			style.MinHeight(0),
			style.Width(style.Fill),
			style.Overflow(style.Clip),
		).Focusable().FocusRing(false)
		cv.paneEl = stage
		ui.OnCleanup(func() {
			if cv.paneEl == stage {
				cv.paneEl = ui.Element{}
			}
		})

		inFocusedPane := func() bool {
			if isWorkspaceSurface {
				return paneIdx < 0 || paneIdx == a.pane
			}
			return stage.Valid() && stage.FocusWithin()
		}

		if isWorkspaceSurface {
			// 工作区历史标签 / 讨论室子标签 / 休眠预览对齐活跃 B 面注册窗口级 ⌘F/⌘G/⇧⌘G，打开后无需先点正文即可直按 ⌘F。
			a.bindShortcut("editor.find", func() {
				if inFocusedPane() && !a.focusInOtherPane() {
					a.openChatFind(cv)
				}
			})
			ui.DynamicOn(func() bool {
				return cv.findOpenSig != nil && cv.findOpenSig.Get()
			}, func(open bool) {
				if !open {
					return
				}
				a.bindShortcut("editor.findNext", func() {
					if inFocusedPane() && !a.focusInOtherPane() {
						a.stepChatFind(cv, 1)
					}
				})
				a.bindShortcut("editor.findPrevious", func() {
					if inFocusedPane() && !a.focusInOtherPane() {
						a.stepChatFind(cv, -1)
					}
				})
			})
		} else {
			// 全局历史页：焦点在正文内按 ⌘F 打开页内查找；已在页内查找框聚焦时再按 ⌘F 则切回左侧全局搜索框。
			a.bindShortcutIn(stage, "editor.find", func() {
				if cv.findOpen && cv.findInputEl != nil && cv.findInputEl.Valid() && cv.findInputEl.Focused() {
					if a.state.SidebarHidden {
						a.toggleSidebar()
					}
					a.history.focusSearch = true
					a.markDirty()
					return
				}
				a.openChatFind(cv)
			})
			a.bindShortcutIn(stage, "editor.findNext", func() {
				if cv.findOpen {
					a.stepChatFind(cv, 1)
				}
			})
			a.bindShortcutIn(stage, "editor.findPrevious", func() {
				if cv.findOpen {
					a.stepChatFind(cv, -1)
				}
			})
		}
		stage.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Key == ui.KeyEscape && ev.Mods == 0 && cv.findOpen {
				a.closeChatFind(cv)
				return true
			}
			return false
		})

		stage.Children(func() {
			var lastRows []cardTranscriptRow
			rowsFn := func() []cardTranscriptRow {
				cv.trackView(a)
				th := currentTheme(c)
				loc := c.Locale()
				lastRows = a.buildHistoryChatRows(d, cv, th, loc, imageReq)
				return lastRows
			}
			list := ui.List(rowsFn, func(it cardTranscriptRow) cardTranscriptKey {
				return cardTranscriptKey{id: it.id, kind: it.kind}
			}, func(it cardTranscriptRow, _ ui.ListRow) {
				if it.kind == cardRowLoadOlder {
					a.chatLoadOlderRow(cv, it.loadingOlder)
					return
				}
				a.renderChatStoreRow("", cv, it)
			}).EstimatedRowHeight(cardChatEstimatedRowH).Style(
				style.Width(style.Fill),
				style.Height(style.Fill),
				style.Padding(cardStreamTopPad, 0, cardStreamBottomPad, 0),
				style.Gap(12),
			)
			list.TrackScroll(cv.scroll)
			fadeEdges(list.Element, cv.scroll, p.card)
			cv.listEl = list
			ui.OnCleanup(func() {
				if cv.listEl == list {
					cv.listEl = nil
				}
			})

			updateActiveTurn := func() {
				if cv.activeTurnSig == nil || len(lastRows) == 0 || !list.Valid() {
					return
				}
				first, _ := list.Visible()
				if first < 0 {
					first = 0
				}
				if first >= len(lastRows) {
					first = len(lastRows) - 1
				}
				turnID := ""
				for i := first; i >= 0; i-- {
					if lastRows[i].kind == cardRowEntry && lastRows[i].role == "user" {
						turnID = lastRows[i].msgID
						break
					}
				}
				if turnID == "" {
					for i := first + 1; i < len(lastRows); i++ {
						if lastRows[i].kind == cardRowEntry && lastRows[i].role == "user" {
							turnID = lastRows[i].msgID
							break
						}
					}
				}
				if turnID != "" && cv.activeTurnSig.Peek() != turnID {
					cv.activeTurnSig.Set(turnID)
				}
			}

			scrollAnim := func() []ui.Animation {
				if reduceMotion(c) {
					return nil
				}
				return []ui.Animation{{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}}
			}

			if placed != nil && !*placed {
				*placed = true
				rows := a.buildHistoryChatRows(d, cv, currentTheme(c), c.Locale(), imageReq)
				targetIdx := 0
				targetAlign := style.Start
				if hitRowID != "" {
					if idx := slices.IndexFunc(rows, func(r cardTranscriptRow) bool {
						return r.kind != cardRowLoadOlder && r.id == hitRowID
					}); idx >= 0 {
						targetIdx = idx
						targetAlign = style.Center
					}
				}
				list.ScrollTo(targetIdx, targetAlign)
			}

			userScrolledUp := false
			stage.OnScroll(func(ev ui.ScrollEvent) bool {
				if ev.DY < 0 {
					userScrolledUp = true
					if list.Valid() && d.ChatHasMore && !d.chatLoadingOlder {
						maxY := ui.Untrack(func() float32 { return cv.scroll.MaxY() })
						y := ui.Untrack(func() float32 { return cv.scroll.Y() })
						if maxY <= 2 || y <= 24 {
							d.loadOlderChat(a, false)
						}
					}
				} else if ev.DY > 0 {
					userScrolledUp = false
				}
				return false
			})

			ui.Watch(func() uint64 { return cv.trackView(a) }, func(_, _ uint64) {
				if !list.Valid() {
					return
				}
				updateActiveTurn()
				if rowID := cv.pendingScrollRowID; rowID != "" {
					cv.pendingScrollRowID = ""
					align := cv.pendingScrollAlign
					idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
						return r.kind != cardRowLoadOlder && r.id == rowID
					})
					if idx >= 0 {
						userScrolledUp = false
						list.HoldPlace()
						list.ScrollTo(idx, align, scrollAnim()...)
					}
				}
				if scrollID := cv.pendingScrollMsgID; scrollID != "" {
					cv.pendingScrollMsgID = ""
					idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
						return r.kind != cardRowLoadOlder && r.msgID == scrollID
					})
					if idx >= 0 {
						userScrolledUp = false
						list.HoldPlace()
						list.ScrollTo(idx, style.Start, scrollAnim()...)
					}
				}
				if anchorID := cv.pendingAnchorMsgID; anchorID != "" {
					manual := cv.pendingPrependManual
					cv.pendingAnchorMsgID = ""
					cv.pendingPrependManual = false
					if manual {
						userScrolledUp = false
						idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
							return r.kind != cardRowLoadOlder && r.msgID == anchorID
						})
						if idx > 0 && ui.Untrack(func() float32 { return cv.scroll.Y() }) <= 24 && ui.Untrack(func() float32 { return cv.scroll.MaxY() }) > 2 {
							reveal := chatManualPrependRevealIdx(lastRows, idx)
							list.HoldPlace()
							list.ScrollTo(reveal, style.Start, scrollAnim()...)
						}
					} else if userScrolledUp && d.ChatHasMore && !d.chatLoadingOlder {
						y := ui.Untrack(func() float32 { return cv.scroll.Y() })
						maxY := ui.Untrack(func() float32 { return cv.scroll.MaxY() })
						if maxY > 2 && y < 200 {
							d.loadOlderChat(a, false)
						}
					}
				}
			})

			ui.Watch(func() float32 { return cv.scroll.Y() }, func(y, prevY float32) {
				updateActiveTurn()
				if !userScrolledUp || y >= prevY || !list.Valid() || !d.ChatHasMore || d.chatLoadingOlder {
					return
				}
				if ui.Untrack(func() float32 { return cv.scroll.MaxY() }) <= 2 {
					return
				}
				first, _ := list.Visible()
				if first <= cardAutoLoadOlderRows || y < cardAutoLoadOlderPx {
					d.loadOlderChat(a, false)
				}
			})

			a.chatLoadOlderOverlay(c, cv)
			a.chatTimelineRail(c, cv, rightmost)
			a.chatFindBar(c, "", cv, paneIdx, inFocusedPane)
		})
	})
}

func (a *app) buildHistoryChatRows(d *historyDetail, cv *sessionCardView, th *ui.Theme, loc string, imageReq uint64) []cardTranscriptRow {
	model, _ := d.ensureChatModel(cv)
	if model == nil {
		return nil
	}
	words := cv.effectiveFindWords()
	findQuery := strings.Join(words, "\x00")
	findCurrentRowID := ""
	if cv.findOpen && len(cv.findMatches) > 0 && cv.findCur >= 0 && cv.findCur < len(cv.findMatches) {
		findCurrentRowID = cv.findMatches[cv.findCur].RowID
	}

	mdSz := a.mdSize()
	ag := d.Session.Agent
	sKey := sessionKey(d.Session)
	rows := make([]cardTranscriptRow, 0, len(model.Nodes))

	for _, node := range model.Nodes {
		if node.IsSteps && node.Group != nil {
			g := node.Group
			exp, chosen := cv.opened[g.ID]
			toolOpenSig := chatToolOpenFingerprint(cv, g)
			var turnEndSig uint64
			var changedOpen bool
			if end, ok := model.TurnEnds[g.ID]; ok {
				turnEndSig = chatTurnEndFingerprint(end)
				changedOpen = cv.changedOpen[end.TurnID]
				toolOpenSig ^= chatChangedFileOpenFingerprint(cv, end.TurnID, end.Files)
			}
			rows = append(rows, cardTranscriptRow{
				id:          g.ID,
				origID:      g.ID,
				msgID:       g.MsgID,
				kind:        cardRowStepGroup,
				expanded:    exp,
				opened:      chosen,
				hit:         cv.historyHitRowID != "" && cv.historyHitRowID == g.ID,
				changedOpen: changedOpen,
				stepSig:     chatStepGroupFingerprint(g),
				toolOpenSig: toolOpenSig,
				turnEndSig:  turnEndSig,
				subagentSig: historySubagentSig(cv.historySubagents[g.ID]),
				findQuery:   findQuery,
				findCurrent: findCurrentRowID != "" && findCurrentRowID == g.ID,
				agent:       ag,
				sessionKey:  sKey,
				imageReq:    imageReq,
				mdSize:      mdSz,
				theme:       th,
				locale:      loc,
			})
			continue
		}
		e := node.Entry
		flash := cv.flashMsgID != "" && e.msgID == cv.flashMsgID && time.Now().Before(cv.flashUntil)
		var turnEndSig uint64
		var changedOpen bool
		var fileOpenSig uint64
		if e.role != "user" {
			if end, ok := model.TurnEnds[e.origID]; ok {
				turnEndSig = chatTurnEndFingerprint(end)
				changedOpen = cv.changedOpen[end.TurnID]
				fileOpenSig = chatChangedFileOpenFingerprint(cv, end.TurnID, end.Files)
			}
		}
		rows = append(rows, cardTranscriptRow{
			id:          e.id,
			origID:      e.origID,
			msgID:       e.msgID,
			kind:        cardRowEntry,
			role:        e.role,
			text:        e.text,
			imagePaths:  strings.Join(e.images, "\x00"),
			atUnixNano:  e.atUnixNano,
			flash:       flash,
			hit:         cv.historyHitRowID != "" && cv.historyHitRowID == e.id,
			changedOpen: changedOpen,
			turnEndSig:  turnEndSig,
			toolOpenSig: fileOpenSig,
			findQuery:   findQuery,
			findCurrent: findCurrentRowID != "" && findCurrentRowID == e.id,
			agent:       ag,
			sessionKey:  sKey,
			imageReq:    imageReq,
			mdSize:      mdSz,
			theme:       th,
			locale:      loc,
		})
	}
	return rows
}

func historyChatParams(s history.Session, hitSeq int) map[string]any {
	limit := historyChatInitialLimit
	units := historyChatInitialUnits
	maxRaw := historyChatInitialMaxRaw
	if hitSeq >= 0 {
		limit = historyChatSearchHitLimit
		units = 0
		maxRaw = 0
	}
	params := map[string]any{
		"session":   s.ID,
		"context":   true,
		"chat":      true,
		"chatLimit": limit,
	}
	if units > 0 {
		params["chatUnits"] = units
		params["chatMaxRaw"] = maxRaw
		params["chatAlignTurn"] = true
	}
	if s.Path != "" {
		params["path"] = s.Path
	}
	return params
}

func historySubagentSig(subs []history.Message) uint64 {
	if len(subs) == 0 {
		return 0
	}
	h := fnv.New64a()
	for _, s := range subs {
		_, _ = h.Write([]byte(cmp.Or(s.ChildPath, s.Child)))
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}
