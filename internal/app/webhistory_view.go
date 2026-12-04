package app

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func htmlDocTitle(d *fileDoc) string {
	if d == nil || d.kind != docText || d.ed.Buffer == nil {
		return ""
	}
	return extractHTMLTitle(d.ed.Buffer.String())
}

// starIconButton 画工具栏或列表行里的星标切换按钮：已星标用实心强调色，未星标用描边次要色。
func starIconButton(c *ui.Context, key string, starred bool, tip string) bool {
	t := c.Theme()
	svg := iconStar
	fg := t.TextMuted
	if starred {
		svg = iconStarFilled
		fg = t.Accent
	}
	b := ui.Box(c.Key(key)).Size(compactBox(), compactBox()).Radius(rRow).Center().Shrink(0).
		Role(ui.RoleButton).Label(tip).Tooltip(tip)
	bg := ui.Transparent
	if b.Hovered() {
		bg = colors(t).wash
		if !starred {
			fg = t.Text
		}
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(c, svg).FontSize(smallIcon()).TextColor(fg)
	})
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
func (a *app) webStartView(c *ui.Context, w *workspace, d *fileDoc, starred, recent []webHistoryEntry, activeKey string) {
	t := c.Theme()
	m := L(c)
	wd := d.web
	if len(a.webHistory().entries) == 0 {
		ui.Column(c.Key("web-empty")).Grow(1).Center().Gap(8).Padding(24).Background(colors(t).canvas).Children(func() {
			ui.Icon(c, iconGlobe).FontSize(fsPage).TextColor(t.TextMuted)
			ui.Text(c, m.WebEmptyHint()).FontSize(fsBody).TextColor(t.TextMuted)
		})
		return
	}
	ui.Column(c.Key("web-empty")).Grow(1).Shrink(1).Background(colors(t).canvas).Children(func() {
		ui.Scroll(c.Key("web-home-scroll")).Grow(1).Shrink(1).Children(func() {
			ui.Column(c).WidthPercent(100).AlignItems(ui.Center).Padding(20, 24).Children(func() {
				ui.Column(c).WidthPercent(100).MaxWidth(sz(720)).Gap(16).Children(func() {
					// 顶行：类型筛选 + 清空未星标历史
					ui.Row(c.Key("web-home-bar")).AlignItems(ui.Center).Gap(8).Children(func() {
						if segmentedTight(c, &wd.homeFilter, m.WebHistoryFilterLabel(), m.CommonAll(), m.WebHistoryFilterWeb(), m.WebHistoryFilterHTML()) {
							wd.homeSel = 0
							wd.homeMoved = false
						}
						ui.Spacer(c)
						if a.hasUnstarredWebHistory() {
							clearBtn := ui.Row(c.Key("web-home-clear")).Height(sz(28)).Padding(0, 8).Radius(rRow).AlignItems(ui.Center).
								Role(ui.RoleButton).Label(m.WebHistoryClear())
							bg := ui.Transparent
							fg := t.TextMuted
							if clearBtn.Hovered() {
								bg = colors(t).wash
								fg = t.Text
							}
							clearBtn.Background(clearBtn.AnimateColor("bg", bg, hover))
							clearBtn.Children(func() {
								ui.Text(c, m.WebHistoryClear()).FontSize(fsSmall).TextColor(fg)
							})
							if pressable(clearBtn).Clicked() {
								a.confirm(m.WebHistoryClearTitle(), m.WebHistoryClearBody(), m.WebHistoryClearConfirm(), func() {
									a.clearUnstarredWebHistory()
								})
							}
						}
					})

					if len(starred) == 0 && len(recent) == 0 {
						card := elevCard(c, ui.Column(c.Key("web-home-nomatch")).WidthPercent(100).Padding(24).Gap(6).
							Radius(rCard).Background(colors(t).card).AlignItems(ui.Center))
						card.Children(func() {
							if strings.TrimSpace(wd.addr) != "" {
								ui.Text(c, m.WebHistoryNoMatch()).FontSize(fsBody).TextColor(t.TextMuted)
								if link := webAddress(wd.addr); link != "" {
									ui.Text(c, m.WebHistoryEnterToOpen(link)).FontSize(fsSmall).Font(monoFont).TextColor(colors(t).faint)
								}
							} else {
								ui.Text(c, m.WebHistoryFilterEmpty()).FontSize(fsBody).TextColor(t.TextMuted)
							}
						})
						return
					}

					if len(starred) > 0 {
						a.webHistorySection(c, w, d, "starred", iconStarFilled, t.Accent, m.WebHistoryStarred(), starred, activeKey)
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
							a.webHistorySection(c, w, d, "group-"+g.id, nil, ui.Transparent, dayGroupText(m, g.id), g.entries, activeKey)
						}
					}
				})
			})
		})
	})
	wd.homeMoved = false
}

func (a *app) webHistorySection(c *ui.Context, w *workspace, d *fileDoc, key string, titleIcon *ui.SVG, titleIconColor ui.Color, heading string, entries []webHistoryEntry, activeKey string) {
	t := c.Theme()
	ui.Column(c.Key("wh-sec-" + key)).WidthPercent(100).Gap(6).Children(func() {
		ui.Row(c).Padding(0, 6).Gap(6).AlignItems(ui.Center).Children(func() {
			if titleIcon != nil {
				ui.Icon(c, titleIcon).FontSize(fsSmall).TextColor(titleIconColor).Shrink(0)
			}
			ui.Text(c, heading).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
			ui.Text(c, strconv.Itoa(len(entries))).FontSize(fsSmall).FontFeatures("tnum").TextColor(colors(t).faint)
		})
		card := elevCard(c, ui.Column(c).WidthPercent(100).Padding(6).Gap(2).Radius(rCard).Background(colors(t).card))
		card.Children(func() {
			for _, e := range entries {
				a.webHistoryRow(c, w, d, e, e.Key == activeKey)
			}
		})
	})
}

func (a *app) webHistoryRow(c *ui.Context, w *workspace, d *fileDoc, e webHistoryEntry, selected bool) {
	t := c.Theme()
	m := L(c)
	title := e.displayTitle(m)
	missing := e.Path != "" && a.webHistoryPathMissing(e.Path)
	row := ui.Row(c.Key("wh-row-"+e.Key)).WidthPercent(100).Padding(8, 12).Gap(12).Radius(rRow).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(title)
	selectedBg(c, row, selected)
	hovered := row.Hovered()
	if selected && d.web != nil && d.web.homeMoved {
		row.ScrollIntoView()
	}
	actClicked := false
	row.Children(func() {
		if e.Path != "" {
			fileGlyph(c, e.Path, iconSize)
		} else {
			ui.Icon(c, iconGlobe).FontSize(iconSize).TextColor(t.TextMuted).Shrink(0)
		}
		ui.Column(c).Grow(1).Shrink(1).Gap(2).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				titleColor := t.Text
				if missing {
					titleColor = t.TextMuted
				}
				ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium).TextColor(titleColor).SingleLine().Shrink(1)
				if e.Project != "" {
					ui.Text(c, e.Project).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(0)
				}
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, e.displaySubtitle()).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine().Shrink(1)
				if missing {
					ui.Text(c, m.WebHistoryFileMissing()).FontSize(fsSmall).TextColor(t.Danger).SingleLine().Shrink(0)
				}
			})
		})
		ui.Row(c).Gap(4).AlignItems(ui.Center).Shrink(0).Children(func() {
			ui.Text(c, ago(m, e.VisitedAt)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine().Shrink(0)
			if e.Starred || hovered || selected {
				starTip := m.WebHistoryStar()
				if e.Starred {
					starTip = m.WebHistoryUnstar()
				}
				if starIconButton(c, "wh-star-"+e.Key, e.Starred, starTip) {
					a.toggleWebHistoryStarByKey(e.Key)
					actClicked = true
				}
			}
			if hovered || selected {
				if pressable(iconButtonSized(c.Key("wh-del-"+e.Key), iconClose, m.WebHistoryRemove(), compactBox(), smallIcon())).Clicked() {
					a.removeWebHistory(e.Key)
					actClicked = true
				}
			}
		})
	})
	if row.Clicked() && !actClicked {
		a.openWebHistoryEntry(w, d, e, "")
	}
	contextMenu(c, row, func(pm *popMenu) {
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
