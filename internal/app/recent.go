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

// pollRecent 在主线程调用：换了项目就重新查，到点了在后台刷新。
func (a *app) pollRecent(w *workspace) {
	r := &a.recent
	key := w.ProjectID
	if r.key != key {
		*r = recentView{key: key, gen: a.daemon.HistoryGen}
	}
	if a.daemon.HistoryGen != 0 && r.gen != a.daemon.HistoryGen && !r.poll.busy {
		r.gen = a.daemon.HistoryGen
		r.poll.at = time.Time{}
	}
	if !r.poll.due(recentRefresh) {
		return
	}
	r.listReq++
	req := r.listReq
	reqSnap := a.request()
	agentIdx := r.agent
	agentName := historyAgents[agentIdx]
	dirs := a.projectDirs(w)
	cached := r.previews
	go func() {
		var all []history.Session
		var firstErr error
		for _, dir := range dirs {
			var res struct {
				Sessions []history.Session `json:"sessions"`
			}
			params := map[string]any{"cwd": dir, "limit": recentLimit, "staleOk": true}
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
				continue
			}
			all = append(all, res.Sessions...)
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
	r := &a.recent
	q := strings.TrimSpace(r.query)
	if q == "" {
		r.searchReq++
		r.resQuery, r.resAgent, r.hits, r.anyWord, r.searchErr, r.searching, r.searchStale, r.askedAt = "", r.agent, nil, false, "", false, false, time.Time{}
		return
	}
	r.searchReq++
	req := r.searchReq
	reqSnap := a.request()
	key := w.ProjectID
	agentIdx := r.agent
	agentName := historyAgents[agentIdx]
	dirs := a.projectDirs(w)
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
		for _, dir := range dirs {
			var res struct {
				Hits []history.Hit `json:"hits"`
				Any  bool          `json:"any"`
			}
			params := map[string]any{"cwd": dir, "query": q, "limit": recentLimit, "staleOk": true}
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
				continue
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

// recentAgentMenu 是项目历史搜索框右侧的按 agent 筛选漏斗，样式与全局历史页一致。
func (a *app) recentAgentMenu(w *workspace) {
	r := &a.recent
	m := L()
	tip := m.HistoryFilterByAgent()
	if r.agent > 0 && r.agent < len(historyAgents) {
		tip = historyAgentLabel(m, historyAgents[r.agent])
	}
	b := toggleIconBox("recent-agent", iconFilter, tip, r.agent > 0, compactBox(), fsBody, rRow)
	menuButton(b, func(menu *popMenu) {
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
				a.pollRecent(w)
				if strings.TrimSpace(r.query) != "" {
					a.searchRecent(w, 0)
				}
			}
		}
	})
}

// recentList 是文件栏的"历史"页：当前项目的会话，支持项目内搜索与按 agent 筛选，点一个在当前工作区顶部标签栏里直接查看。
func (a *app) recentList(w *workspace) {
	c := ui.Current()
	m := L()
	a.pollRecent(w)
	r := &a.recent
	prevQuery := r.query
	ui.Row().Style(style.Padding(8, 8, 4, 8), style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			in, cleared := clearableField(&r.query, m.HistorySearchLabel())
			in.Label(m.HistorySearchLabel())
			if in.Shortcut(0, ui.KeyEscape) {
				r.query = ""
				cleared = true
			}
			if cleared {
				a.searchRecent(w, 0)
			}
		})
		a.recentAgentMenu(w)
	})
	if r.query != prevQuery {
		a.searchRecent(w, 180*time.Millisecond)
	} else if r.searchStale && strings.TrimSpace(r.query) != "" {
		a.searchRecent(w, 0)
	}
	q := strings.TrimSpace(r.query)
	agentFilter := historyAgents[r.agent]
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(4, 8, 16, 8), style.Gap(2)).Children(func() {
			if q != "" {
				if r.searchErr != "" {
					usageNote(m.HistoryQueryFailed(r.searchErr))
					return
				}
				matched := r.resQuery == q && r.resAgent == r.agent
				if r.searching && !matched {
					if wait := time.Until(r.askedAt.Add(300 * time.Millisecond)); wait > 0 {
						// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
						c.After(wait)
					} else {
						usageNote(m.HistorySearching())
						return
					}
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
}

func (a *app) recentSessionCard(w *workspace, s history.Session, hit *history.Hit) {
	c := ui.Current()
	t, m := c.Theme(), L()
	title := cmp.Or(oneLine(s.Title), s.ID)
	key := sessionKey(s)
	// 不用 RoleButton 包裹整行，避免 macOS 无障碍树折叠内部的继续和删除按钮。
	row := ui.Row().Key(key).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Start)).Label(title)
	rowBg := selectedColor(row, a.activeHistoryKey(w) == key)
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	row.Background(rowBg)
	playClicked, trashClicked := false, false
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
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if canWrite && row.Hovered() {
					// TODO(mygo 1.0): this handler changes playClicked, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					pressable(playButton()).OnClick(func() {
						playClicked = true
						a.resumeSessionWith(m, s, func() {
							a.closeHistoryDocsByKey(sessionKey(s))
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
						})
					})
				} else {
					ui.Text(ago(m, s.UpdatedAt)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true)).Tooltip(m.AppDateTime(s.UpdatedAt.Local()))
				}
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
				if history.IsCursorIDEChat(s.Path) {
					tip = m.CommonDelete()
				}
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if canWrite && row.Hovered() && slices.Contains(agent.Known, s.Agent) && hoverTrashOverlay(colors(t).band, rowBg, tip) {
					trashClicked = true
					a.trashListedSession(m, s)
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
		}
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if !playClicked && !trashClicked && row.Clicked() {
		// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
		a.openHistoryTab(w, s, hit, a.recent.resQuery, !row.DoubleClicked())
	}
}

// playButton 是卡片上"在 Posse 里继续"的小按钮：强调色底、白色播放图标，悬停时颜色加深。
func playButton() ui.Element {
	b := ui.Box().Style(style.Width(miniBox()+2), style.Height(miniBox()), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Label(L().RecentContinue()).Tooltip(L().RecentContinue()).Role(ui.RoleButton)
	bg := style.Palette.Accent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg = style.Palette.AccentHover
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() { ui.Icon(iconPlay).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.AccentText)) })
	return b
}
