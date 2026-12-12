package app

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func htmlDocTitle(d *fileDoc) string {
	if d == nil || d.kind != docText || d.ed.Buffer == nil {
		return ""
	}
	return extractHTMLTitle(d.ed.Buffer.String())
}

// starIconButton 画工具栏或列表行里的星标切换按钮：已星标用实心强调色，未星标用描边次要色。
func starIconButton(key string, starred bool, tip string) bool {
	c := ui.Current()
	t := c.Theme()
	svg := iconStar
	fg := s.Palette.TextMuted
	if starred {
		svg = iconStarFilled
		fg = s.Palette.Accent
	}
	b := ui.Box().Key(key).Style(s.Width(compactBox()), s.Height(compactBox()), s.Radius(rRow), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).
		Role(ui.RoleButton).Label(tip).Tooltip(tip)
	bg := s.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg = colors(t).wash
		if !starred {
			fg = s.Palette.Text
		}
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(svg).Style(s.FontSize(smallIcon()), s.TextColor(fg))
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	return pressable(b).Clicked()
}

// webHomeItems 计算空白网页页在当前地址栏输入与筛选下的星标列表、最近列表、合并顺序与高亮条目下标。
func (a *app) webHomeItems(wd *webDoc) (starred, recent, flat []webHistoryEntry, activeIdx int) {
	if wd == nil {
		return nil, nil, nil, -1
	}
	if wd.addr != wd.homeLastQuery {
		wd.homeLastQuery = wd.addr
		wd.homeSel = 0
		wd.homeMoved = false
	}
	starred, recent = a.filterWebHistory(wd.addr, wd.homeFilter)
	flat = make([]webHistoryEntry, 0, len(starred)+len(recent))
	flat = append(flat, starred...)
	flat = append(flat, recent...)
	if len(flat) == 0 {
		wd.homeSel = 0
		return starred, recent, flat, -1
	}
	if wd.homeSel > len(flat) {
		wd.homeSel = len(flat)
	}
	if wd.homeSel > 0 {
		return starred, recent, flat, wd.homeSel - 1
	}
	// 输入非网址关键词时默认高亮第一条匹配结果，直接回车即可打开。
	if strings.TrimSpace(wd.addr) != "" && webAddress(wd.addr) == "" {
		return starred, recent, flat, 0
	}
	return starred, recent, flat, -1
}

// handleWebHomeKeys 在空白网页页响应地址栏的 ↑ / ↓ / Enter / Esc。
func (a *app) handleWebHomeKeys(w *workspace, d *fileDoc, in ui.Element, flat []webHistoryEntry, activeIdx *int) bool {
	wd := d.web
	// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
	// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
	switch {
	case len(flat) > 0 && in.Shortcut(0, ui.KeyDown):
		if *activeIdx < 0 {
			wd.homeSel = 1
		} else {
			wd.homeSel = min(*activeIdx+2, len(flat))
		}
		*activeIdx = wd.homeSel - 1
		wd.homeMoved = true
		return true
	case len(flat) > 0 && in.Shortcut(0, ui.KeyUp):
		switch {
		case wd.homeSel > 1:
			wd.homeSel--
			*activeIdx = wd.homeSel - 1
			wd.homeMoved = true
		case wd.homeSel == 1:
			wd.homeSel = 0
			if strings.TrimSpace(wd.addr) != "" && webAddress(wd.addr) == "" {
				*activeIdx = 0
			} else {
				*activeIdx = -1
			}
			wd.homeMoved = true
		}
		return true
	case in.Submitted():
		if *activeIdx >= 0 && *activeIdx < len(flat) {
			a.openWebHistoryEntry(w, d, flat[*activeIdx], "")
			return true
		}
		if link := webAddress(wd.addr); link != "" {
			wd.editing = false
			a.loadWeb(wd, link)
			if wd.view != nil {
				wd.view.Focus()
			}
			return true
		}
		return true
	case in.Shortcut(0, ui.KeyEscape):
		if wd.homeSel > 0 {
			wd.homeSel = 0
			wd.homeMoved = false
			return true
		}
		if wd.addr != "" {
			wd.addr = ""
			wd.homeLastQuery = ""
			wd.homeSel = 0
			wd.homeMoved = false
			return true
		}
		return true
	}
	return false
}

// openWebHistoryEntry 打开历史条目：mode 为空时遵循条目的默认打开方式（本地 HTML 预览按文件标签原地替换空白页，网页在当前标签加载）。
func (a *app) openWebHistoryEntry(w *workspace, d *fileDoc, e webHistoryEntry, mode string) {
	if d == nil || d.web == nil {
		return
	}
	if mode == "" {
		mode = e.OpenMode
	}
	if e.Path != "" && a.webHistoryPathMissing(e.Path) {
		a.err = appL().WebHistoryMissingErr(filepath.Base(e.Path))
		return
	}
	if mode == webHistoryOpenPreview && e.Path != "" && isHTML(e.Path) && !a.remoteHost() && w != nil {
		a.replaceBlankWebWithHTMLPreview(w, d, e)
		return
	}
	wd := d.web
	wd.editing = false
	wd.homeSel = 0
	wd.homeMoved = false
	if wd.view == nil && a.win != nil {
		_ = a.mountWebView(w, d, false)
	}
	a.loadWeb(wd, e.URL)
	if wd.title == "" && e.Title != "" {
		wd.title = e.Title
	}
	if wd.view != nil && !wd.view.IsDestroyed() {
		wd.view.Focus()
	}
}

// replaceBlankWebWithHTMLPreview 用本地 HTML 文件预览标签替换当前空白网页标签，避免留下多余空白页。
func (a *app) replaceBlankWebWithHTMLPreview(w *workspace, webTab *fileDoc, e webHistoryEntry) {
	v := a.filesFor(w)
	path := filepath.Clean(e.Path)
	for _, existing := range v.docs {
		if existing != webTab && !existing.virtual() && existing.path == path {
			existing.preview = true
			a.clearParkedPreviewForKey(w, docKey(existing))
			a.activateExistingTabInLayout(w, docKey(existing))
			v.cur = existing
			existing.focus = true
			a.recordLocalHTMLHistoryVisit(path, cmpTitle(htmlDocTitle(existing), e.Title), w)
			a.dropDoc(v, webTab)
			a.saveFilesState(v)
			return
		}
	}
	idx := slices.Index(v.docs, webTab)
	if idx < 0 {
		a.openFile(w, path, 0, [2]int{})
		return
	}
	oldKey := docKey(webTab)
	inherited := webTab.returnKey
	a.clearParkedPreviewForKey(w, oldKey)
	closeWeb(webTab)

	nd := newFileDoc(path)
	if _, inside := relInside(v.root, path); !inside {
		nd.ephemeral = true
	}
	newKey := docKey(nd)
	a.renameColumnKey(w.ID, oldKey, newKey)
	v.docs[idx] = nd
	a.rewireTabReturn(w, oldKey, newKey)
	if inherited != "" && inherited != newKey {
		nd.returnKey = inherited
	}
	if w.ID == a.selected {
		a.blurVisibleWebView(w, newKey)
	}
	v.cur = nd
	nd.focus = true
	v.recent = slices.Insert(slices.DeleteFunc(v.recent, func(p string) bool { return p == path }), 0, path)
	v.recent = v.recent[:min(len(v.recent), 30)]
	if v.root != "" && v.tree != nil && strings.HasPrefix(path, v.root+string(filepath.Separator)) {
		a.loadDirs(v, v.tree.Reveal(path))
	}
	a.recordLocalHTMLHistoryVisit(path, e.Title, w)
	a.loadDoc(nd)
	a.saveFilesState(v)
}

func cmpTitle(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// webStartView 画新建空白网页标签页：无历史时展示原空态提示，有历史时展示星标与按时间分组的最近页面。
func (a *app) webStartView(w *workspace, d *fileDoc, starred, recent []webHistoryEntry, activeKey string) {
	c := ui.Current()
	t := c.Theme()
	m := L()
	wd := d.web
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(a.webHistory().entries) == 0 {
		// TODO(mygo 1.0): .Background(colors(t).canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Key("web-empty").Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(8), s.Padding(24), s.Background(colors(t).canvas)).Children(func() {
			ui.Icon(iconGlobe).Style(s.FontSize(fsPage), s.TextColor(s.Palette.TextMuted))
			ui.Text(m.WebEmptyHint()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted))
		})
		return
	}
	// TODO(mygo 1.0): .Background(colors(t).canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("web-empty").Style(s.Grow(1), s.Shrink(1), s.Background(colors(t).canvas)).Children(func() {
		ui.ScrollView().Key("web-home-scroll").Style(s.Grow(1), s.Shrink(1)).Children(func() {
			ui.Column().Style(s.Width(s.Percent(100)), s.Align(s.Center), s.Padding(20, 24)).Children(func() {
				ui.Column().Style(s.Width(s.Percent(100)), s.MaxWidth(sz(720)), s.Gap(16)).Children(func() {
					// 顶行：类型筛选 + 清空未星标历史
					ui.Row().Key("web-home-bar").Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						if segmentedTight(&wd.homeFilter, m.WebHistoryFilterLabel(), m.CommonAll(), m.WebHistoryFilterWeb(), m.WebHistoryFilterHTML()) {
							wd.homeSel = 0
							wd.homeMoved = false
						}
						ui.Spacer()
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if a.hasUnstarredWebHistory() {
							clearBtn := ui.Row().Key("web-home-clear").Style(s.Height(sz(28)), s.Padding(0, 8), s.Radius(rRow), s.Align(s.Center)).
								Role(ui.RoleButton).Label(m.WebHistoryClear())
							bg := s.Transparent
							fg := s.Palette.TextMuted
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if clearBtn.Hovered() {
								bg = colors(t).wash
								fg = s.Palette.Text
							}
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
							clearBtn.Background(clearBtn.AnimateColor("bg", bg, hover))
							clearBtn.Children(func() {
								ui.Text(m.WebHistoryClear()).Style(s.FontSize(fsSmall), s.TextColor(fg))
							})
							pressable(clearBtn).OnClick(func() {
								a.confirm(m.WebHistoryClearTitle(), m.WebHistoryClearBody(), m.WebHistoryClearConfirm(), func() {
									a.clearUnstarredWebHistory()
								})
							})
						}
					})

					if len(starred) == 0 && len(recent) == 0 {
						// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						card := elevCard(ui.Column().Key("web-home-nomatch").Style(s.Width(s.Percent(100)), s.Padding(24), s.Gap(6), s.Radius(rCard), s.Background(colors(t).card), s.Align(s.Center)))
						card.Children(func() {
							// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
							if strings.TrimSpace(wd.addr) != "" {
								ui.Text(m.WebHistoryNoMatch()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted))
								if link := webAddress(wd.addr); link != "" {
									// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Text(m.WebHistoryEnterToOpen(link)).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(colors(t).faint))
								}
							} else {
								ui.Text(m.WebHistoryFilterEmpty()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted))
							}
						})
						return
					}

					if len(starred) > 0 {
						a.webHistorySection(w, d, "starred", iconStarFilled, s.Palette.Accent, m.WebHistoryStarred(), starred, activeKey)
					}
					if len(recent) > 0 {
						type groupBucket struct {
							id      string
							entries []webHistoryEntry
						}
						var groups []groupBucket
						for _, e := range recent {
							g := dayGroup(e.VisitedAt)
							if len(groups) == 0 || groups[len(groups)-1].id != g {
								groups = append(groups, groupBucket{id: g})
							}
							groups[len(groups)-1].entries = append(groups[len(groups)-1].entries, e)
						}
						for _, g := range groups {
							a.webHistorySection(w, d, "group-"+g.id, nil, s.Transparent, dayGroupText(m, g.id), g.entries, activeKey)
						}
					}
				})
			})
		})
	})
	wd.homeMoved = false
}

func (a *app) webHistorySection(w *workspace, d *fileDoc, key string, titleIcon *ui.SVG, titleIconColor s.Color, heading string, entries []webHistoryEntry, activeKey string) {
	c := ui.Current()
	t := c.Theme()
	ui.Column().Key("wh-sec-"+key).Style(s.Width(s.Percent(100)), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Padding(0, 6), s.Gap(6), s.Align(s.Center)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if titleIcon != nil {
				ui.Icon(titleIcon).Style(s.FontSize(fsSmall), s.TextColor(titleIconColor), s.NoShrink(true))
			}
			ui.Text(heading).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.TextMuted))
			// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(strconv.Itoa(len(entries))).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(colors(t).faint))
		})
		// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		card := elevCard(ui.Column().Style(s.Width(s.Percent(100)), s.Padding(6), s.Gap(2), s.Radius(rCard), s.Background(colors(t).card)))
		card.Children(func() {
			for _, e := range entries {
				a.webHistoryRow(w, d, e, e.Key == activeKey)
			}
		})
	})
}

func (a *app) webHistoryRow(w *workspace, d *fileDoc, e webHistoryEntry, selected bool) {
	c := ui.Current()
	m := L()
	title := e.displayTitle(m)
	missing := e.Path != "" && a.webHistoryPathMissing(e.Path)
	row := ui.Row().Key("wh-row-"+e.Key).Style(s.Width(s.Percent(100)), s.Padding(8, 12), s.Gap(12), s.Radius(rRow), s.Align(s.Center)).Role(ui.RoleButton).Label(title)
	selectedBg(row, selected)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered := row.Hovered()
	if selected && d.web != nil && d.web.homeMoved {
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		row.ScrollIntoView()
	}
	actClicked := false
	row.Children(func() {
		if e.Path != "" {
			fileGlyph(e.Path, iconSize)
		} else {
			ui.Icon(iconGlobe).Style(s.FontSize(iconSize), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		}
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				titleColor := s.Palette.Text
				if missing {
					titleColor = s.Palette.TextMuted
				}
				ui.Text(title).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)), s.TextColor(titleColor), s.SingleLine(true), s.Shrink(1))
				if e.Project != "" {
					ui.Text(e.Project).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true))
				}
			})
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(e.displaySubtitle()).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if missing {
					ui.Text(m.WebHistoryFileMissing()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.SingleLine(true), s.NoShrink(true))
				}
			})
		})
		ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
			ui.Text(ago(m, e.VisitedAt)).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true))
			if e.Starred || hovered || selected {
				starTip := m.WebHistoryStar()
				if e.Starred {
					starTip = m.WebHistoryUnstar()
				}
				if starIconButton("wh-star-"+e.Key, e.Starred, starTip) {
					a.toggleWebHistoryStarByKey(e.Key)
					actClicked = true
				}
			}
			if hovered || selected {
				// TODO(mygo 1.0): this handler changes actClicked, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				pressable(iconButtonSized(iconClose, m.WebHistoryRemove(), compactBox(), smallIcon())).OnClick(func() {
					a.removeWebHistory(e.Key)
					actClicked = true
				})
			}
		})
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	if row.Clicked() && !actClicked {
		a.openWebHistoryEntry(w, d, e, "")
	}
	contextMenu(row, func(pm *popMenu) {
		if e.Path != "" && isHTML(e.Path) && !missing {
			if e.OpenMode == webHistoryOpenPreview {
				if pm.Item(m.WebHistoryOpenInWeb()).Icon(iconGlobe).Chosen() {
					a.openWebHistoryEntry(w, d, e, webHistoryOpenWeb)
				}
			} else if !a.remoteHost() {
				if pm.Item(m.WebHistoryOpenInPreview()).Icon(iconEye).Chosen() {
					a.openWebHistoryEntry(w, d, e, webHistoryOpenPreview)
				}
			}
		}
		if e.Starred {
			if pm.Item(m.WebHistoryUnstar()).Icon(iconStar).Chosen() {
				a.toggleWebHistoryStarByKey(e.Key)
			}
		} else {
			if pm.Item(m.WebHistoryStar()).Icon(iconStarFilled).Chosen() {
				a.toggleWebHistoryStarByKey(e.Key)
			}
		}
		pm.Separator()
		if e.Path != "" {
			if pm.Item(m.CommonCopyPath()).Icon(iconCopy).Chosen() {
				c.WriteClipboard(e.Path)
			}
			if !missing && pm.Item(m.CommonRevealInFinder()).Icon(iconFolder).Chosen() {
				mygo.Shell.ShowItemInFolder(e.Path)
			}
		} else {
			if pm.Item(m.LinksCopyLink()).Icon(iconCopy).Chosen() {
				c.WriteClipboard(e.URL)
			}
			if pm.Item(m.LinksOpenInBrowser()).Icon(iconOpen).Chosen() {
				c.OpenURL(e.URL)
			}
		}
		pm.Separator()
		if pm.Item(m.WebHistoryRemove()).Icon(iconTrash).Chosen() {
			a.removeWebHistory(e.Key)
		}
	})
}
