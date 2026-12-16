package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/locales"
)

// 随处搜索（照 WebStorm 的双击 Shift）：一个弹框分"所有""文件""符号""操作""文本"几页，⇥ 换页。
// ⌘P 打开在"文件"页（原来的快速打开），⇧⌘A 打开在"操作"页。

const (
	quickAll = iota
	quickFiles
	quickSymbols
	quickActions
	quickText
	quickTabs
)

// quickOpen 是随处搜索弹框的状态。
type quickOpen struct {
	open    bool
	ws      string
	tab     int
	query   string
	sel     int
	matches []files.Match
	key     string      // matches 对应的查询
	list    *files.List // matches 对应的清单
	moved   bool        // 这一帧用方向键换了选中项，要滚到它
	// all 开着「包括非项目条目」：文件页改用 allList（被 git 忽略的也列，后台现列，关弹框就放掉）
	all        bool
	allList    *files.List
	allCancel  context.CancelFunc
	allListing bool
	// 文本页（和"所有"页的文本一组）：全文检索的前 quickTextMax 条，按文件栏检索限定的目录搜
	text quickTextSearch
	// 符号页（和"所有"页的符号一组）：按名字找声明，typesOnly 只要类型（WebStorm 的"类"页）
	sym       quickSymSearch
	typesOnly bool
}

type quickSymSearch struct {
	request appRequest
	key     string // syms 对应的查询（查询词、只看类型、限定的目录）
	gen     int
	cancel  context.CancelFunc
	running bool
	syms    []files.Symbol
	err     string
}

// quickTextMax 是随处搜索里全文检索最多列的条数，看全部到文件栏的检索页。
const quickTextMax = 50

type quickTextSearch struct {
	request appRequest
	key     string // hits 对应的查询（检索词和限定的目录）
	gen     int
	cancel  context.CancelFunc
	running bool
	hits    []files.Hit
	more    bool // 不止 quickTextMax 条
	err     string
}

// openQuick 打开随处搜索到 tab 页，清单不新鲜就重列；选中文件后才切到文件标签。
func (a *app) openQuick(w *workspace, tab int) {
	if w == nil {
		return
	}
	if w.ID == chatVirtualID {
		a.withRealWorkspace(appL(), w, func(cw *workspace) {
			a.openQuick(cw, tab)
		})
		return
	}
	v := a.filesFor(w)
	a.closeQuick()
	a.quick = quickOpen{open: true, ws: w.ID, tab: tab}
	a.refreshList(v, false, nil)
	a.markDirty()
}

// nextQuickGen 给弹框里的一次文本、符号检索编号。整个窗口共用一个、只增不减：关掉重开弹框时状态清空，
// 各自从 0 数的话，旧弹框排在队列里的结果会对上新弹框的编号。
func (a *app) nextQuickGen() int {
	a.quickGen++
	return a.quickGen
}

func (a *app) closeQuick() {
	if a.quick.allCancel != nil {
		a.quick.allCancel()
	}
	if a.quick.text.cancel != nil {
		a.quick.text.cancel()
	}
	if a.quick.sym.cancel != nil {
		a.quick.sym.cancel()
	}
	a.quick.text, a.quick.sym = quickTextSearch{}, quickSymSearch{}
	a.quick.open, a.quick.allList, a.quick.allCancel = false, nil, nil
}

// paletteAction 是"操作"页的一条：id 是 keymap 里的键（名字和按键都从那里取），run 直接做这件事。
// 只收不依赖焦点、当前视图的窗口级操作：依赖焦点的（终端、编辑器里的键）弹框关掉后焦点已经换了，做了也没效果。
type paletteAction struct {
	id  string
	ok  func(a *app, w *workspace) bool // 为 nil 时总能用
	run func(a *app, m locales.Messages, w *workspace)
}

var paletteActions = []paletteAction{
	{id: "newTerminal", run: func(a *app, _ locales.Messages, w *workspace) { a.startTerminal(w.ID, "") }},
	{id: "newWeb", run: func(a *app, _ locales.Messages, w *workspace) { a.openNewWeb(w) }},
	{id: "newWorkspace", run: func(a *app, _ locales.Messages, _ *workspace) { a.openNewWorkspace() }},
	{id: "newChat", run: func(a *app, m locales.Messages, _ *workspace) { a.openChat(m, true) }},
	{id: "settings", run: func(a *app, _ locales.Messages, _ *workspace) { a.openSettings() }},
	{id: "switchTheme", run: func(a *app, _ locales.Messages, _ *workspace) { a.openThemePicker(themePickerHostMain) }},
	{id: "toggleSidebar", run: func(a *app, _ locales.Messages, _ *workspace) { a.toggleSidebar() }},
	{id: "screenSaver", ok: func(a *app, _ *workspace) bool { return a.windowOwner().ssIsDarwin() },
		run: func(a *app, _ locales.Messages, _ *workspace) { a.windowOwner().startScreenSaver() }},
	{id: "switchHost", ok: func(a *app, _ *workspace) bool { return a.views != nil },
		run: func(a *app, _ locales.Messages, _ *workspace) { a.openHostMenu() }},
	{id: "filesPanel", run: func(a *app, m locales.Messages, w *workspace) {
		if a.filesPanelOpen() {
			a.closeFilesPanel()
		} else {
			a.withRealWorkspace(m, w, func(cw *workspace) {
				a.openFilesPanel(cw, a.filesFor(cw).side)
			})
		}
	}},
	{id: "fileTree", run: func(a *app, _ locales.Messages, w *workspace) { a.toggleFilesPanel(w, sideFiles) }},
	{id: "searchFiles", run: func(a *app, _ locales.Messages, w *workspace) { a.searchIn(w, "") }},
	{id: "revealFile", ok: func(a *app, w *workspace) bool { v := a.filesFor(w); return revealable(v, v.cur) },
		run: func(a *app, _ locales.Messages, w *workspace) { a.revealCurrent(w) }},
	{id: "changes", run: func(a *app, _ locales.Messages, w *workspace) { a.toggleFilesPanel(w, sideChanges) }},
	{id: "gitLog", ok: func(a *app, w *workspace) bool { return a.gitBranch(w) != "" },
		run: func(a *app, _ locales.Messages, w *workspace) { a.toggleLogPanel(w) }},
	{id: "push", ok: func(a *app, w *workspace) bool { return a.gitBranch(w) != "" },
		run: func(a *app, m locales.Messages, w *workspace) { a.openPush(m, w) }},
	{id: "newBranch", ok: func(a *app, w *workspace) bool { return a.gitBranch(w) != "" },
		run: func(a *app, m locales.Messages, w *workspace) { a.askNewBranch(m, w, a.filesFor(w), "") }},
}

// actionLabel 是操作在 keymap 里的名字。
func actionLabel(m locales.Messages, id string) string {
	for _, k := range posseKeys {
		if k.id == id {
			return k.label(m)
		}
	}
	return id
}

// matchActions 找名字里含有查询的每个词的操作（不分大小写），按表里的顺序；名字以查询开头的排前面。
func (a *app) matchActions(m locales.Messages, w *workspace, query string) []paletteAction {
	words := strings.Fields(strings.ToLower(query))
	var head, rest []paletteAction
	for _, p := range paletteActions {
		if p.ok != nil && !p.ok(a, w) {
			continue
		}
		label := strings.ToLower(actionLabel(m, p.id))
		if !allOf(words, func(s string) bool { return strings.Contains(label, s) }) {
			continue
		}
		if len(words) > 0 && strings.HasPrefix(label, words[0]) {
			head = append(head, p)
		} else {
			rest = append(rest, p)
		}
	}
	return append(head, rest...)
}

func allOf[T any](xs []T, f func(T) bool) bool {
	for _, x := range xs {
		if !f(x) {
			return false
		}
	}
	return true
}

// quickItem 是弹框列表里的一行：文件、操作、文本命中，或"所有"页里一组的标题（不能选，tab 是"更多"换到的页）。
type quickItem struct {
	file   *files.Match
	act    *paletteAction
	hit    *files.Hit
	sym    *files.Symbol
	header string
	tab    int
}

// syncQuickSymbols 让符号搜索跟上查询：变了就取消旧的，停顿 150ms 后在后台现查（files.FindSymbols，不建索引）。
func (a *app) syncQuickSymbols(v *filesView, query string, typesOnly bool) {
	s := &a.quick.sym
	dir := v.search.query.Dir
	key := fmt.Sprint(dir, "\x00", typesOnly, "\x00", query)
	if s.key == key && (s.request.app == nil || s.request.current()) {
		return
	}
	s.key = key
	gen := a.nextQuickGen()
	s.gen = gen
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.syms, s.err, s.running = nil, "", false
	if strings.TrimSpace(query) == "" {
		return
	}
	if a.remoteHost() {
		a.startTargetQuickSymbols(v, files.SymbolQuery{Text: query, TypesOnly: typesOnly, Dir: dir}, gen)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.running = cancel, true
	q := files.SymbolQuery{Text: query, TypesOnly: typesOnly, Dir: dir}
	time.AfterFunc(150*time.Millisecond, func() {
		a.update(func() {
			if a.quick.sym.gen != gen {
				return
			}
			a.refreshList(v, false, func() {
				if a.quick.sym.gen != gen {
					return
				}
				if v.list == nil {
					a.quick.sym.running = false
					return
				}
				l, overlay := v.list, editorOverlay(v)
				go func() {
					var err error
					var syms []files.Symbol
					l, err = files.ScopedList(ctx, l, q.Dir)
					if err == nil {
						syms, _, err = files.FindSymbols(ctx, l, overlay, q)
					}
					a.update(func() {
						s := &a.quick.sym
						if s.gen != gen {
							return
						}
						s.running, s.syms = false, syms
						if err != nil && ctx.Err() == nil {
							s.err = errtext.Text(err)
						}
					})
				}()
			})
		})
	})
}

// syncQuickText 让文本检索跟上查询：变了就取消旧的，停顿 150ms 后在后台重搜，攒够 quickTextMax 条就停。
func (a *app) syncQuickText(v *filesView, query string) {
	t := &a.quick.text
	dir := v.search.query.Dir
	key := dir + "\x00" + query
	if t.key == key && (t.request.app == nil || t.request.current()) {
		return
	}
	t.key = key
	gen := a.nextQuickGen()
	t.gen = gen
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	t.hits, t.more, t.err, t.running = nil, false, "", false
	if strings.TrimSpace(query) == "" {
		return
	}
	if a.remoteHost() {
		a.startTargetQuickText(v, files.Query{Text: query, Dir: dir}, gen)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel, t.running = cancel, true
	q := files.Query{Text: query, Dir: dir}
	time.AfterFunc(150*time.Millisecond, func() {
		a.update(func() {
			if a.quick.text.gen != gen {
				return
			}
			a.refreshList(v, false, func() {
				if a.quick.text.gen != gen {
					return
				}
				if v.list == nil {
					a.quick.text.running = false
					return
				}
				l, overlay := v.list, editorOverlay(v)
				go func() {
					var err error
					l, err = files.ScopedList(ctx, l, q.Dir)
					if err == nil {
						_, err = files.Search(ctx, l, q, overlay, func(hs []files.Hit) {
							a.update(func() {
								t := &a.quick.text
								if t.gen != gen {
									return
								}
								t.hits = append(t.hits, hs...)
								if len(t.hits) > quickTextMax {
									t.hits, t.more = t.hits[:quickTextMax], true
									cancel()
								}
							})
						})
					}
					a.update(func() {
						t := &a.quick.text
						if t.gen != gen {
							return
						}
						t.running = false
						if err != nil && ctx.Err() == nil {
							t.err = errtext.Text(err)
						}
					})
				}()
			})
		})
	})
}

// recentMatches 是查询为空时文件页先列的最近打开的文件（还在清单里的），后面接清单顺序的。
func recentMatches(v *filesView, l *files.List, limit int) []files.Match {
	var out []files.Match
	seen := map[string]bool{}
	for _, p := range v.recent {
		rel, ok := relInside(v.root, p)
		if !ok || seen[rel] {
			continue
		}
		if _, found := slices.BinarySearch(l.Files, rel); !found {
			continue
		}
		seen[rel] = true
		out = append(out, files.Match{Path: rel})
		if len(out) == limit {
			return out
		}
	}
	for _, m := range files.Fuzzy(l.Files, "", limit) {
		if len(out) == limit {
			break
		}
		if !seen[m.Path] {
			out = append(out, m)
		}
	}
	return out
}

func (a *app) quickDialog() {
	q := &a.quick
	if ui.InWindow() && a.sigs.postCtx.Load() == nil {
		a.bindWindowCtx(ui.Current())
	}
	openSig := a.dialogOpenCondSig(func() bool {
		if !q.open {
			return false
		}
		if a.workspace(q.ws) == nil {
			a.closeQuick()
			return false
		}
		return true
	}, func() {
		a.closeQuick()
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("quick-dialog").Style(style.MaxWidth(style.Percent(100)))
		m := L()
		tabSig := ui.NewSignal(q.tab)
		querySig := ui.NewSignal(q.query)
		quickRev := ui.NewSignal(uint64(0))
		bumpQuick := func() { quickRev.Update(func(n uint64) uint64 { return n + 1 }) }

		var pickCount int
		var submitPick func(int)

		ui.Watch(a.sigs.track, func(_, _ uint64) {
			if !q.open {
				return
			}
			changed := false
			if tabSig.Peek() != q.tab {
				tabSig.Set(q.tab)
				changed = true
			}
			if querySig.Peek() != q.query {
				querySig.Set(q.query)
				changed = true
			}
			if changed {
				bumpQuick()
			}
		})

		ui.Column().Style(style.Width(600), style.MaxWidth(style.Percent(100)), style.Shrink(1), style.MinHeight(0), style.Gap(8)).Children(func() {
			// 顶栏分页与右侧开关独立常驻：切 Tab 或条件芯片显隐都不重建分段条，也不抢搜索框焦点。
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				segmentedSigKeepFocus(tabSig, m.QuickTitle(), m.QuickTabAll(), m.QuickTabFiles(), m.QuickTabSymbols(), m.QuickTabActions(), m.QuickTabText()).Key("quick-tabs").OnChange(func() {
					q.tab, q.sel = tabSig.Peek(), 0
					bumpQuick()
				})
				ui.Spacer()
				ui.Dynamic(func() {
					a.sigs.track()
					quickRev.Get()
					tab := tabSig.Get()
					w := a.workspace(q.ws)
					if w == nil {
						return
					}
					v := a.filesFor(w)
					if tab == quickAll || tab == quickFiles {
						toggleChip(m.QuickIncludeIgnored(), m.QuickIncludeIgnoredTip(), q.all).KeepFocus().OnClick(func() {
							a.toggleQuickAll(v)
							bumpQuick()
						})
					}
					if tab == quickSymbols {
						toggleChip(m.QuickTypesOnly(), m.QuickTypesOnlyTip(), q.typesOnly).KeepFocus().OnClick(func() {
							q.typesOnly, q.sel = !q.typesOnly, 0
							bumpQuick()
						})
					}
				})
			})

			placeholderFn := func() string {
				switch tabSig.Get() {
				case quickFiles:
					return m.FilesQuickOpenPlaceholder()
				case quickActions:
					return m.QuickPlaceholderActions()
				case quickText:
					return m.FilesSearchPlaceholder()
				case quickSymbols:
					return m.QuickPlaceholderSymbols()
				default:
					return m.QuickPlaceholderAll()
				}
			}
			in := fieldBox(querySig, &q.query, "", 0, 0, true, nil, func() {
				bumpQuick()
			})
			in.Placeholder(placeholderFn)
			in.Element.Key("quick-search").Label(placeholderFn)
			in.Focus()
			in.AutoFocus()
			in.OnChange(func() {
				q.query = querySig.Peek()
				bumpQuick()
			})
			in.OnShortcut(0, ui.KeyTab, func() {
				q.tab, q.sel = (q.tab+1)%quickTabs, 0
				tabSig.Set(q.tab)
				bumpQuick()
			})
			in.OnShortcut(ui.Shift, ui.KeyTab, func() {
				q.tab, q.sel = (q.tab+quickTabs-1)%quickTabs, 0
				tabSig.Set(q.tab)
				bumpQuick()
			})
			in.OnShortcut(0, ui.KeyDown, func() {
				if pickCount > 0 {
					q.sel, q.moved = (q.sel+1)%pickCount, true
					bumpQuick()
				}
			})
			in.OnShortcut(0, ui.KeyUp, func() {
				if pickCount > 0 {
					q.sel, q.moved = (q.sel+pickCount-1)%pickCount, true
					bumpQuick()
				}
			})
			in.OnSubmit(func() {
				if submitPick != nil {
					submitPick(q.sel)
				}
			})

			ui.Dynamic(func() {
				a.sigs.track()
				quickRev.Get()
				tabSig.Get()
				querySig.Get()
				if !q.open {
					return
				}
				w := a.workspace(q.ws)
				if w == nil {
					return
				}
				v := a.filesFor(w)
				a.reportListErr(v)
				m := L()

				// 文件：路径:行号 跳行；allList 还没列好时先用项目清单
				path, line := files.SplitLine(q.query)
				l := v.list
				if q.all && q.allList != nil {
					l = q.allList
				}
				wantFiles := q.tab == quickAll || q.tab == quickFiles
				if wantFiles && l != nil && (q.list != l || q.key != path) {
					if path == "" {
						q.matches = recentMatches(v, l, 50)
					} else {
						q.matches = files.Fuzzy(l.Files, path, 50)
					}
					q.key, q.list, q.sel = path, l, 0
				}
				var items []quickItem
				addFiles := func(n int) {
					for i := range min(n, len(q.matches)) {
						items = append(items, quickItem{file: &q.matches[i]})
					}
				}
				acts := []paletteAction(nil)
				if q.tab == quickAll || q.tab == quickActions {
					acts = a.matchActions(m, w, q.query)
				}
				if q.tab == quickAll || q.tab == quickText {
					a.syncQuickText(v, q.query)
				}
				if q.tab == quickAll || q.tab == quickSymbols {
					// "所有"页里的符号一组不分类型，只看类型是符号页自己的开关
					a.syncQuickSymbols(v, path, q.typesOnly && q.tab == quickSymbols)
				}
				syms := q.sym.syms
				addSyms := func(n int) {
					for i := range min(n, len(syms)) {
						items = append(items, quickItem{sym: &syms[i]})
					}
				}
				hits := q.text.hits
				addHits := func(n int) {
					for i := range min(n, len(hits)) {
						items = append(items, quickItem{hit: &hits[i]})
					}
				}
				addActs := func(n int) {
					for i := range min(n, len(acts)) {
						items = append(items, quickItem{act: &acts[i]})
					}
				}
				switch q.tab {
				case quickFiles:
					addFiles(50)
				case quickActions:
					addActs(len(acts))
				case quickText:
					addHits(quickTextMax)
				case quickSymbols:
					addSyms(len(syms))
				default:
					// 每组只列前几条，标题点了换到那一页看全部
					if len(q.matches) > 0 {
						items = append(items, quickItem{header: m.QuickTabFiles(), tab: quickFiles})
						addFiles(5)
					}
					if len(syms) > 0 {
						items = append(items, quickItem{header: m.QuickTabSymbols(), tab: quickSymbols})
						addSyms(5)
					}
					if len(acts) > 0 {
						items = append(items, quickItem{header: m.QuickTabActions(), tab: quickActions})
						addActs(5)
					}
					if len(hits) > 0 {
						items = append(items, quickItem{header: m.QuickTabText(), tab: quickText})
						addHits(5)
					}
				}
				var pickable []int
				for i, it := range items {
					if it.header == "" {
						pickable = append(pickable, i)
					}
				}
				n := len(pickable)
				q.sel = min(q.sel, max(n-1, 0))
				pickCount = n
				submitPick = func(idx int) {
					if idx < 0 || idx >= n {
						return
					}
					q.sel = idx
					it := items[pickable[q.sel]]
					root := v.root
					if l != nil {
						root = l.Root
					}
					openSig.Set(false)
					a.closeQuick()
					switch {
					case it.file != nil:
						a.openFile(w, filepath.Join(root, it.file.Path), line, [2]int{})
					case it.hit != nil:
						var span [2]int
						if len(it.hit.Spans) > 0 {
							span = it.hit.Spans[0]
						}
						a.openFile(w, filepath.Join(v.root, it.hit.Path), it.hit.Line+1, span)
					case it.sym != nil:
						a.openFile(w, filepath.Join(v.root, it.sym.Path), it.sym.Line+1, it.sym.Span)
					default:
						it.act.run(a, m, w)
					}
					a.markDirty()
				}
				switch {
				case q.tab != quickActions && l == nil && v.listing && !(a.remoteHost() && (q.tab == quickText || q.tab == quickSymbols || q.tab == quickAll)):
					ui.Text(m.FilesListing()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
				case q.tab == quickText && q.text.err != "":
					ui.Text(q.text.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.Padding(4, 2))
				case q.tab == quickText && strings.TrimSpace(q.query) == "":
					ui.Text(m.QuickTextHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
				case q.tab == quickSymbols && q.sym.err != "":
					ui.Text(q.sym.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.Padding(4, 2))
				case q.tab == quickSymbols && strings.TrimSpace(q.query) == "":
					ui.Text(m.QuickSymbolsHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
				case n == 0 && (q.sym.running && (q.tab == quickSymbols || q.tab == quickAll) || q.text.running && (q.tab == quickText || q.tab == quickAll)):
					ui.Text(m.FilesSearching()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
				case n == 0:
					ui.Text(m.FilesNoMatches()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
				default:
					c := ui.Current()
					ui.ScrollView().TrackScroll(a.scrollSlot("quick", fmt.Sprint(q.tab, ":", q.query))).Style(style.Shrink(1), style.MinHeight(0), style.MaxHeight(func() float32 {
						wh := c.Size().Get().Height
						return max(sz(140), min(float32(420), wh-sz(220)))
					})).Children(func() {
						ui.Column().Style(style.Gap(2)).Children(func() {
							k := 0
							for i, it := range items {
								if it.header != "" {
									targetTab := it.tab
									quickHeader(it.header, func() {
										q.tab, q.sel = targetTab, 0
										tabSig.Set(q.tab)
										bumpQuick()
										in.Focus()
									})
									continue
								}
								selected := k < n && pickable[k] == i && k == q.sel
								idx := k
								var row ui.Element
								switch {
								case it.file != nil:
									row = quickRow(*it.file, selected, q.moved)
								case it.hit != nil:
									row = quickHitRow(*it.hit, selected, q.moved)
								case it.sym != nil:
									row = quickSymRow(*it.sym, strings.TrimSpace(path), selected, q.moved)
								default:
									row = a.actionRow(m, *it.act, selected, q.moved)
								}
								row.OnClick(func() {
									submitPick(idx)
								})
								k++
							}
						})
					})
				}
				q.moved = false
				// 底下一行是选中文件的完整路径；文本页右边是"在文件栏中查看全部"，交给文件栏的检索
				showAll := q.tab == quickText && strings.TrimSpace(q.query) != ""
				if n > 0 || showAll {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(0, 4)).Children(func() {
						footer := ""
						if n > 0 {
							switch it := items[pickable[q.sel]]; {
							case it.file != nil && l != nil:
								footer = shortPath(filepath.Join(l.Root, it.file.Path))
							case it.hit != nil:
								footer = shortPath(filepath.Join(v.root, it.hit.Path))
							case it.sym != nil:
								footer = shortPath(filepath.Join(v.root, it.sym.Path))
							}
						}
						if dir := v.search.query.Dir; showAll && dir != "" && footer == "" {
							footer = m.FilesSearchScope(filepath.ToSlash(dir))
						}
						ui.Text(footer).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
						ui.Spacer()
						if showAll {
							label := m.QuickTextShowAll()
							if q.text.more {
								label = m.QuickTextShowAllMore(quickTextMax)
							}
							ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.NoShrink(true)).Role(ui.RoleButton).OnClick(func() {
								query := q.query
								openSig.Set(false)
								a.closeQuick()
								a.searchText(w, query)
								a.markDirty()
							})
						}
					})
				}
			})
		})
	})
}

// toggleQuickAll 开关「包括非项目条目」：打开时在后台遍历整个工作区（被忽略的也列），列好前先用项目清单。
func (a *app) toggleQuickAll(v *filesView) {
	q := &a.quick
	q.all = !q.all
	if !q.all {
		if q.allCancel != nil {
			q.allCancel()
		}
		q.allList, q.allCancel, q.allListing = nil, nil, false
		return
	}
	if q.allList != nil || q.allListing {
		return
	}
	r := a.request()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	q.allCancel, q.allListing = cancel, true
	root := v.root
	go func() {
		l, err := r.listFiles(ctx, root, nil, false, true)
		a.update(func() {
			defer cancel()
			if ctx.Err() == context.Canceled || !r.current() || !a.quick.open || a.quick.ws != v.wsID || !a.quick.all {
				return
			}
			a.quick.allListing = false
			if err != nil {
				a.err = errtext.Text(err)
			} else {
				a.quick.allList = l
			}
		})
	}()
}

// quickHeader 是"所有"页里一组的标题，右边"更多"点了换到那一页。
func quickHeader(title string, onMore func()) {
	ui.Row().Key("head-"+title).Style(style.Padding(6, 12, 2, 12), style.Align(style.Center)).Children(func() {
		ui.Text(title).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		ui.Spacer()
		more := ui.Text(L().QuickMore()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent)).Role(ui.RoleButton).KeepFocus()
		if onMore != nil {
			more.OnClick(onMore)
		}
	})
}

// actionRow 是"操作"页的一行：名字在左，快捷键在右。
func (a *app) actionRow(m locales.Messages, p paletteAction, selected, reveal bool) ui.Element {
	label := actionLabel(m, p.id)
	row := ui.Row().Key("act-"+p.id).Style(style.Height(sz(30)), style.Margin(2, 0, 0, 0), style.Padding(0, 12), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(label)
	selectedBg(row, selected)
	if selected && reveal {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
	}
	row.Children(func() {
		ui.Text(label).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1))
		ui.Spacer()
		if k := a.keyText(p.id); k != "" {
			ui.Text(k).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
		}
	})
	return row
}

// searchText 把随处搜索里的检索词交给文件栏的检索框，看全部命中：和弹框里一样按字面、不分大小写，限定的目录照旧。
func (a *app) searchText(w *workspace, query string) {
	v := a.openFilesPanel(w, sideFiles)
	v.search.query.Text, v.search.query.Regex, v.search.query.MatchCase = query, false, false
	v.search.focus = true
	a.startSearch(v, 0)
}

// quickHitRow 是文本页的一条命中：命中的那一行在左（缩进去掉），文件名和行号在右。
func quickHitRow(h files.Hit, selected, reveal bool) ui.Element {
	c := ui.Current()
	t := currentTheme(c)
	row := ui.Row().Key(fmt.Sprint(h.Path, ":", h.Line)).Style(style.Height(sz(30)), style.Margin(2, 0, 0, 0), style.Padding(0, 12), style.Gap(12), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(h.Text)
	selectedBg(row, selected)
	if selected && reveal {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
	}
	text, spans := trimHit(h)
	row.Children(func() {
		ui.Spans(markSpans(text, spans, ui.Span{Style: style.Of(style.Font(monoFont), style.FontSize(fsSmall))}, colors(t).mark)).Style(style.SingleLine(true), style.Shrink(1), style.Grow(1))
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			fileGlyph(h.Path, fsBody)
			ui.Textf("%s:%d", filepath.Base(h.Path), h.Line+1).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		})
	})
	return row
}

// quickSymRow 是符号页的一条声明：名字（查询的那段铺底色）和种类在左，文件名和行号在右。
func quickSymRow(s files.Symbol, query string, selected, reveal bool) ui.Element {
	c := ui.Current()
	t := currentTheme(c)
	row := ui.Row().Key(fmt.Sprint(s.Path, ":", s.Line)).Style(style.Height(sz(30)), style.Margin(2, 0, 0, 0), style.Padding(0, 12), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(s.Name)
	selectedBg(row, selected)
	if selected && reveal {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
	}
	var marks [][2]int
	if i := strings.Index(strings.ToLower(s.Name), strings.ToLower(query)); i >= 0 && query != "" {
		marks = [][2]int{{i, i + len(query)}}
	}
	row.Children(func() {
		ui.Spans(markSpans(s.Name, marks, ui.Span{Style: style.Of(style.FontSize(fsBody), style.Font(monoFont))}, colors(t).mark)).Style(style.SingleLine(true), style.NoShrink(true))
		ui.Text(symbolKindText(L(), s.Kind)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
		ui.Spacer()
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Shrink(1)).Children(func() {
			fileGlyph(s.Path, fsBody)
			ui.Textf("%s:%d", filepath.Base(s.Path), s.Line+1).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
		})
	})
	return row
}

// symbolKindText 是声明种类的界面叫法；files 给的是代号。
func symbolKindText(m locales.Messages, kind string) string {
	switch kind {
	case "type":
		return m.QuickSymbolKindType()
	case "func":
		return m.QuickSymbolKindFunc()
	case "method":
		return m.QuickSymbolKindMethod()
	case "macro":
		return m.QuickSymbolKindMacro()
	case "mod":
		return m.QuickSymbolKindModule()
	case "field":
		return m.QuickSymbolKindField()
	}
	return m.QuickSymbolKindVar()
}
