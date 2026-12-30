package app

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
)

// recentView 是右侧历史面板的状态：当前项目的最近会话与项目内搜索。
type recentView struct {
	key      string // 结果对应的项目，变了就重新查
	sessions []history.Session
	loaded   bool
	poll     panelPoll
	gen      uint64 // 最近一次加载对应的 daemon.HistoryGen，后台索引推进时立刻刷新
	listReq  int
	previews map[string]recentPreview // 键是 agent:会话 ID

	agent       int // 0 为全部，对应 historyAgents
	query       string
	querySig    *ui.Signal[string] // 持久化搜索信号，避免局部重建破坏 textEdit.carry 与中文 IME 预编辑
	resQuery    string
	resAgent    int
	hits        []history.Hit
	anyWord     bool
	searchErr   string
	searching   bool
	searchStale bool
	searchReq   int
	askedAt     time.Time
}

// recentPreview 是会话卡片上的一段聊天内容：最后一条回复，没有回复时是最后一句提问。
type recentPreview struct {
	at   time.Time // 取的时候会话的 UpdatedAt，会话更新了才重取
	user bool
	text string
}

// sessionKey 按会话文件认会话：同一个 ID 可能是几个不同的会话（见 history.FindPath）。
func sessionKey(s history.Session) string {
	if s.Path != "" {
		return s.Path
	}
	return s.Agent + ":" + s.ID
}

// sessionPreview 用 history.show 取会话末尾几条消息（不含工具），挑出要显示的那段。
func (a *app) sessionPreview(req appRequest, s history.Session) recentPreview {
	var d struct {
		Messages []history.Message `json:"messages"`
	}
	p := recentPreview{at: s.UpdatedAt}
	ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
	err := req.invoke(ctx, "history.show", map[string]any{"session": s.ID, "path": s.Path, "tail": 6, "tools": false}, &d)
	cancel()
	if err != nil {
		return p
	}
	for i := len(d.Messages) - 1; i >= 0; i-- {
		m := d.Messages[i]
		text := oneLine(m.Text)
		if text == "" {
			continue
		}
		if m.Role == "assistant" {
			p.user, p.text = false, text
			break
		}
		if m.Role == "user" && p.text == "" {
			p.user, p.text = true, text
		}
	}
	if r := []rune(p.text); len(r) > 240 {
		p.text = string(r[:240])
	}
	return p
}

// recentRefresh 是面板开着时多久重新查一次；历史索引本身最多 15 秒更新一次。
const recentRefresh = 15 * time.Second

const recentLimit = 50

// recentSearchLoadingDelay 控制搜索加载态的延迟出现时间，避免 400ms 内完成的搜索闪烁动画。
const recentSearchLoadingDelay = 400 * time.Millisecond

// projectDirs 返回项目主目录及各个 worktree 目录去重后的顶层列表。
func (a *app) projectDirs(w *workspace) []string {
	var dirs []string
	for _, x := range a.byProject[w.ProjectID] {
		dirs = append(dirs, x.Path)
	}
	if len(dirs) == 0 && w.Path != "" {
		dirs = []string{w.Path}
	}
	return topDirs(dirs)
}

func (r *recentView) ensureQuerySig() *ui.Signal[string] {
	if r.querySig == nil {
		r.querySig = ui.NewSignal(r.query)
	}
	return r.querySig
}

// recentTarget 描述右侧历史面板的查询范围：可按项目目录、单个机器人或全部机器人筛选。
type recentTarget struct {
	key        string
	dirs       []string
	botID      string
	botOnly    bool
	keepFilter bool // 同一机器人历史页内切范围时保留当前搜索词与 Agent 筛选
}

func (a *app) projectRecentTarget(w *workspace) recentTarget {
	if w == nil {
		return recentTarget{}
	}
	return recentTarget{key: w.ProjectID, dirs: a.projectDirs(w)}
}

func (a *app) pollRecentTarget(target recentTarget) {
	r := &a.recent
	key := target.key
	if key == "" {
		return
	}
	if r.key != key {
		qSig := r.querySig
		var keptQuery string
		var keptAgent int
		if target.keepFilter {
			keptQuery, keptAgent = r.query, r.agent
		}
		*r = recentView{
			key:      key,
			gen:      a.daemon.HistoryGen,
			query:    keptQuery,
			querySig: qSig,
			agent:    keptAgent,
		}
		if qSig != nil && qSig.Peek() != keptQuery {
			qSig.Set(keptQuery)
		}
		if strings.TrimSpace(keptQuery) != "" {
			r.searchStale = true
		}
	}
	if a.daemon.HistoryGen != 0 && r.gen != a.daemon.HistoryGen && !r.poll.busy {
		r.gen = a.daemon.HistoryGen
		r.poll.at = time.Time{}
		if strings.TrimSpace(r.query) != "" {
			r.searchStale = true
		}
	}
	if !r.poll.due(recentRefresh) {
		return
	}
	r.listReq++
	req := r.listReq
	reqSnap := a.request()
	agentIdx := r.agent
	agentName := historyAgents[agentIdx]
	dirs := target.dirs
	botID := target.botID
	botOnly := target.botOnly
	cached := r.previews
	go func() {
		var all []history.Session
		var firstErr error
		fetchOne := func(params map[string]any) {
			var res struct {
				Sessions []history.Session `json:"sessions"`
			}
			if agentName != "" {
				params["agent"] = agentName
			}
			ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
			err := reqSnap.invoke(ctx, "history.list", params, &res)
			cancel()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			all = append(all, res.Sessions...)
		}
		if botID != "" || botOnly {
			params := map[string]any{"limit": recentLimit, "staleOk": true}
			if botID != "" {
				params["botId"] = botID
			}
			if botOnly {
				params["botOnly"] = true
			}
			fetchOne(params)
		} else {
			for _, dir := range dirs {
				fetchOne(map[string]any{"cwd": dir, "limit": recentLimit, "staleOk": true})
			}
		}
		slices.SortFunc(all, func(x, y history.Session) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
		all = slices.CompactFunc(all, func(x, y history.Session) bool { return sessionKey(x) == sessionKey(y) })
		if len(all) > recentLimit {
			all = all[:recentLimit]
		}
		// 索引已带最后两条预览时不再逐条发 history.show；旧常驻进程没有时再按缓存补查
		previews := make(map[string]recentPreview, len(all))
		var missing []history.Session
		for _, s := range all {
			if s.LastMsg != nil || s.PrevMsg != nil {
				continue
			}
			k := sessionKey(s)
			if p, ok := cached[k]; ok && p.at.Equal(s.UpdatedAt) {
				previews[k] = p
			} else {
				missing = append(missing, s)
			}
		}
		shown := maps.Clone(previews)
		stale := false
		a.update(func() {
			r := &a.recent
			if r.key != key || r.listReq != req {
				stale = true
				return
			}
			if !reqSnap.current() {
				r.poll.done()
				r.poll.at = time.Time{}
				stale = true
				return
			}
			if len(missing) == 0 {
				r.poll.done()
			}
			if firstErr != nil && len(all) == 0 {
				return
			}
			r.sessions, r.loaded, r.previews = all, true, shown
		})
		if stale || len(missing) == 0 {
			return
		}
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for _, s := range missing {
			wg.Go(func() {
				sem <- struct{}{}
				p := a.sessionPreview(reqSnap, s)
				<-sem
				mu.Lock()
				previews[sessionKey(s)] = p
				mu.Unlock()
			})
		}
		wg.Wait()
		a.update(func() {
			r := &a.recent
			if r.key != key || r.listReq != req {
				return
			}
			r.poll.done()
			if !reqSnap.current() {
				r.poll.at = time.Time{}
				return
			}
			r.previews = previews
		})
	}()
}

// searchRecent 按当前项目目录和 agent 筛选条件搜索历史会话（带防抖），结果去重后按更新时间排序。
func (a *app) searchRecent(w *workspace, delay time.Duration) {
	a.searchRecentTarget(a.projectRecentTarget(w), delay)
}

func (a *app) searchRecentTarget(target recentTarget, delay time.Duration) {
	r := &a.recent
	q := strings.TrimSpace(r.query)
	if q == "" {
		r.searchReq++
		r.resQuery, r.resAgent, r.hits, r.anyWord, r.searchErr, r.searching, r.searchStale, r.askedAt = "", r.agent, nil, false, "", false, false, time.Time{}
		return
	}
	if target.key == "" {
		return
	}
	r.searchReq++
	req := r.searchReq
	reqSnap := a.request()
	key := target.key
	agentIdx := r.agent
	agentName := historyAgents[agentIdx]
	dirs := target.dirs
	botID := target.botID
	botOnly := target.botOnly
	r.searching, r.searchStale, r.searchErr, r.askedAt = true, false, "", time.Now()
	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		if !reqSnap.current() {
			a.update(func() {
				r := &a.recent
				if r.key == key && r.searchReq == req {
					r.searching = false
				}
			})
			return
		}
		var hits []history.Hit
		seen := map[string]bool{}
		anyWord := false
		succeeded := 0
		var firstErr error
		searchOne := func(params map[string]any) {
			var res struct {
				Hits []history.Hit `json:"hits"`
				Any  bool          `json:"any"`
			}
			if agentName != "" {
				params["agent"] = agentName
			}
			ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
			err := reqSnap.invoke(ctx, "history.search", params, &res)
			cancel()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			succeeded++
			if res.Any {
				anyWord = true
			}
			for _, h := range res.Hits {
				k := sessionKey(h.Session)
				if seen[k] {
					continue
				}
				seen[k] = true
				hits = append(hits, h)
			}
		}
		if botID != "" || botOnly {
			params := map[string]any{"query": q, "limit": recentLimit, "staleOk": true}
			if botID != "" {
				params["botId"] = botID
			}
			if botOnly {
				params["botOnly"] = true
			}
			searchOne(params)
		} else {
			for _, dir := range dirs {
				searchOne(map[string]any{"cwd": dir, "query": q, "limit": recentLimit, "staleOk": true})
			}
		}
		slices.SortStableFunc(hits, func(x, y history.Hit) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
		if len(hits) > recentLimit {
			hits = hits[:recentLimit]
		}
		a.update(func() {
			r := &a.recent
			if r.key != key || r.searchReq != req {
				return
			}
			r.searching = false
			if !reqSnap.current() {
				return
			}
			if succeeded == 0 && firstErr != nil {
				r.searchErr = errtext.Text(firstErr)
				return
			}
			r.hits, r.resQuery, r.resAgent, r.anyWord, r.searchErr = hits, q, agentIdx, anyWord, ""
		})
	}()
}

// topDirs 去掉被别的目录包含的目录和重复的目录：查询本来就含子目录。
func topDirs(dirs []string) []string {
	slices.Sort(dirs)
	var out []string
	for _, d := range dirs {
		d = strings.TrimRight(d, "/")
		if d == "" {
			continue
		}
		if n := len(out); n > 0 && (d == out[n-1] || strings.HasPrefix(d, out[n-1]+"/")) {
			continue
		}
		out = append(out, d)
	}
	return out
}

func (a *app) recentFilterMenu(target recentTarget, scopeFiltered bool, scopeTip string, extraMenu func(menu *popMenu)) {
	r := &a.recent
	m := L()
	tip := cmp.Or(scopeTip, m.HistoryFilterByAgent())
	if r.agent > 0 && r.agent < len(historyAgents) {
		tip = historyAgentLabel(m, historyAgents[r.agent])
	}
	active := r.agent > 0 || scopeFiltered
	ic := iconFilter
	if active {
		ic = iconFilterFilled
	}
	b := toggleIconBox("recent-agent", ic, tip, active, compactBox(), fsBody, rRow)
	menuButton(b, func(menu *popMenu) {
		if extraMenu != nil {
			extraMenu(menu)
			menu.Separator()
		}
		ordered := append([]string{""}, a.historyAgentOrder()...)
		for _, ag := range ordered {
			idx := slices.Index(historyAgents, ag)
			if idx < 0 {
				continue
			}
			agName := ag
			item := menu.Item(historyAgentLabel(m, agName)).Checked(r.agent == idx)
			if agName != "" {
				item.Lead(func() { agentIcon(agName, smallIcon()) })
			}
			if item.Chosen() && r.agent != idx {
				r.agent = idx
				r.poll.at, r.poll.busy = time.Time{}, false
				a.pollRecentTarget(target)
				if strings.TrimSpace(r.query) != "" {
					a.searchRecentTarget(target, 0)
				}
				a.markFilesDirty()
			}
		}
	})
}

// recentList 是文件栏的"历史"页：当前项目的会话，支持项目内搜索与按 agent 筛选，点一个在当前工作区顶部标签栏里直接查看。
func (a *app) recentList(w *workspace) {
	a.recentListWithTarget(w, a.projectRecentTarget(w), false, "", nil)
}

func (a *app) recentListWithTarget(w *workspace, target recentTarget, scopeFiltered bool, scopeTip string, extraMenu func(menu *popMenu)) {
	a.setRecentVisible(true)
	ui.OnCleanup(func() { a.setRecentVisible(false) })
	m := L()
	r := &a.recent
	ui.Row().Style(style.Padding(8, 8, 4, 8), style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			sig := r.ensureQuerySig()
			in := fieldBox(sig, &r.query, m.HistorySearchLabel(), 0, 0, true, nil, func() {
				a.searchRecentTarget(target, 0)
				a.markFilesDirty()
			})
			in.OnChange(func() {
				a.searchRecentTarget(target, 180*time.Millisecond)
				a.markFilesDirty()
			})
			in.Element.Label(m.HistorySearchLabel())
			in.OnShortcut(0, ui.KeyEscape, func() {
				if r.query != "" {
					r.query = ""
					sig.Set("")
					a.searchRecentTarget(target, 0)
					a.markFilesDirty()
				}
			})
		})
		ui.Dynamic(func() {
			a.sigs.filesSig().Get()
			a.recentFilterMenu(target, scopeFiltered, scopeTip, extraMenu)
		})
	})
	ui.Dynamic(func() {
		a.sigs.filesSig().Get()
		c := ui.Current()
		m := L()
		a.runPending()
		a.pollRecentTarget(target)
		if r.searchStale && strings.TrimSpace(r.query) != "" {
			a.searchRecentTarget(target, 0)
		}
		q := strings.TrimSpace(r.query)
		agentFilter := historyAgents[r.agent]
		matched := q != "" && r.resQuery == q && r.resAgent == r.agent
		if q != "" && r.searchErr == "" && r.searching && !matched {
			if wait := time.Until(r.askedAt.Add(recentSearchLoadingDelay)); wait > 0 {
				ui.OnCleanup(c.After(wait, a.markFilesDirty))
			} else {
				ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(c)).Label(m.HistorySearching())
				})
				return
			}
		}
		ui.ScrollView().TrackScroll(a.scrollSlot("recent", target.key+":"+agentFilter+":"+q)).Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Padding(4, 12, 16, 8), style.Gap(2)).Children(func() {
				if q != "" {
					if r.searchErr != "" {
						usageNote(m.HistoryQueryFailed(r.searchErr))
						return
					}
					if r.searching && !matched {
						// 防抖或快速搜索期间若已有上一轮搜索结果，先保留显示，避免列表闪回未搜索的全量会话。
						if r.resQuery != "" {
							for i, hit := range r.hits {
								if i > 0 {
									hline().Style(style.Margin(0, 8))
								}
								a.recentSessionCard(w, hit.Session, &hit)
							}
							return
						}
					}
					if matched && len(r.hits) == 0 && !r.searching {
						usageNote(m.HistoryNoResults(q))
						return
					}
					if matched {
						if r.anyWord && len(r.hits) > 0 {
							usageNote(m.HistoryAnyWord())
						}
						for i, hit := range r.hits {
							if i > 0 {
								hline().Style(style.Margin(0, 8))
							}
							a.recentSessionCard(w, hit.Session, &hit)
						}
						return
					}
				}
				shown := r.sessions
				if agentFilter != "" {
					shown = make([]history.Session, 0, len(r.sessions))
					for _, s := range r.sessions {
						if s.Agent == agentFilter {
							shown = append(shown, s)
						}
					}
				}
				switch {
				case !r.loaded || (r.poll.busy && len(shown) == 0):
					usageNote(m.CommonLoading())
				case len(shown) == 0:
					usageNote(m.RecentEmpty())
				}
				for i, s := range shown {
					if i > 0 {
						hline().Style(style.Margin(0, 8))
					}
					a.recentSessionCard(w, s, nil)
				}
			})
		})
	})
}

func (a *app) recentSessionCard(w *workspace, s history.Session, hit *history.Hit) {
	c := ui.Current()
	t, m := currentTheme(c), L()
	title := cmp.Or(oneLine(s.Title), s.ID)
	key := sessionKey(s)
	// 不用 RoleButton 包裹整行，避免 macOS 无障碍树折叠内部的继续和删除按钮。
	row := ui.Row().Key(key).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Start)).Label(title)
	selected := w != nil && a.activeHistoryKey(w) == key
	rowBg := selectedColor(row, selected)
	selectedBg(row, selected)
	rowHov := ui.NewSignal(false)
	row.OnHover(func(in bool) { rowHov.Set(in) })
	canWrite := a.request().canWrite()
	row.Children(func() {
		// 图标放在和标题行同高的格子里居中，和标题对齐
		ui.Row().Style(style.Height(sz(20)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			agentTile(s.Agent, iconSize)
		})
		// Basis(0)+MinWidth(0) 防止长标题、长预览或长模型名把右侧时间和按钮撑出卡片
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			// 固定行高，悬停时时间换成按钮也不跳
			ui.Row().Style(style.Height(sz(20)), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(title)
				// 悬停时时间换成"继续"按钮（只读查看身份不显示写入口）
				ui.Dynamic(func() {
					if canWrite && rowHov.Get() {
						pressable(playButton()).OnClick(func() {
							a.resumeSessionWith(m, s, func() {
								a.closeHistoryDocsByKey(sessionKey(s))
								if w != nil {
									if v := a.files[w.ID]; v != nil {
										var previews []*fileDoc
										for _, d := range v.docs {
											if d.hist != nil && d.isPreview() {
												previews = append(previews, d)
											}
										}
										for _, d := range previews {
											a.dropDoc(v, d)
										}
									}
								}
								a.markDirty()
							})
						})
					} else {
						ui.Text(ago(m, s.UpdatedAt)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true)).Tooltip(m.AppDateTime(s.UpdatedAt.Local()))
					}
				})
			})
			var fb *recentPreview
			if p, ok := a.recent.previews[key]; ok {
				fb = &p
			}
			sessionPreviewWidget(m, s, hit, fb)
			// 右下角悬停时有删除（移到废纸篓，只读查看身份不显示）；固定行高，按钮出现时卡片不跳
			ui.Row().Style(style.Height(sz(20)), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Align(style.Center)).Children(func() { sessionMeta(s) })
				tip := m.CommonMoveToTrash()
				if history.IsCursorIDEChat(s.Path) || history.IsOpenCodeChat(s.Path) {
					tip = m.CommonDelete()
				}
				if canWrite && slices.Contains(agent.Known, s.Agent) {
					ui.Show(rowHov.Get, func() {
						hoverBg := rowBg
						if !selected {
							hoverBg = colors(t).wash
						}
						hoverTrashOverlay(colors(t).band, hoverBg, tip, func() {
							a.trashListedSession(m, s)
							a.markDirty()
						})
					})
				}
			})
		})
	})
	contextMenu(row, func(pm *popMenu) {
		if pm.Item(m.HistoryOpenInPage()).Icon(iconHistory).Chosen() {
			seq := -1
			if hit != nil && hit.Role != "title" {
				seq = hit.Seq
			}
			a.openSessionInHistoryBoard(s, seq)
			a.markDirty()
		}
	})
	lastClicks := 1
	row.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind == ui.PointerPress && ev.Button == 0 {
			lastClicks = ev.Clicks
		}
	})
	row.OnClick(func() {
		if w != nil {
			a.openHistoryTab(w, s, hit, a.recent.resQuery, lastClicks < 2)
		} else {
			seq := -1
			if hit != nil && hit.Role != "title" {
				seq = hit.Seq
			}
			a.openSessionInHistoryBoard(s, seq)
		}
		a.markDirty()
	})
}

// playButton 是卡片上"在 Posse 里继续"的小按钮：强调色底、白色播放图标，悬停时颜色加深。
func playButton() ui.Element {
	b := ui.Box().Style(
		style.Width(miniBox()+2),
		style.Height(miniBox()),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Palette.Accent),
		style.Hover(style.Background(style.Palette.AccentHover)),
		hoverColorTransition,
	).Label(L().RecentContinue()).Tooltip(L().RecentContinue()).Role(ui.RoleButton)
	b.Children(func() { ui.Icon(iconPlay).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.AccentText)) })
	return b
}
