package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/locales"
)

func dot(color style.Color) ui.Element {
	return ui.Box().Style(style.Width(6), style.Height(6), style.Radius(full(6)), style.Background(color), style.NoShrink(true))
}

// --- 文件树

func (a *app) treeView(w *workspace, v *filesView) {
	rows := v.tree.Rows()
	if len(rows) == 0 {
		msg := L().FilesEmptyFolder()
		if !v.tree.Loaded(v.root) {
			msg = L().CommonLoading()
		}
		mutedText(msg, style.Padding(12, 16))
		return
	}
	curPath := ""
	if v.cur != nil {
		curPath = v.cur.path
	}
	if sel := v.treeSelected(); sel != "" {
		curPath = sel
	}
	if v.reveal != "" && v.cur != v.revealCur {
		v.reveal = ""
	}
	revealIdx := -1
	if v.reveal != "" {
		curPath = v.reveal
		if v.revealScroll {
			if i := slices.IndexFunc(rows, func(r files.Row) bool { return r.Path == v.reveal }); i >= 0 {
				revealIdx = i
				v.revealScroll = false
			}
		}
	}
	modified := map[string]bool{}
	for _, d := range v.docs {
		if d.isModified() {
			modified[d.path] = true
		}
	}
	marks := v.treeMarks()
	// 外面包一层能聚焦的：点过文件树后焦点在它上面，⇧⌘F 凭此判断是在文件树上按的
	menuHold := activeMenuHold()
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false).Ref(&v.treeRef).Children(func() {
		list := ui.List(rows, func(r files.Row) string { return r.Path }, func(r files.Row, _ ui.ListRow) {
			withMenuHold(menuHold, func() {
				ignored := v.list.Ignored(r.Path, r.Dir)
				row := fileTreeRow(r, v.tree.Expanded(r.Path), r.Path == curPath, func(name ui.Element) {
					if mark, ok := marks[r.Path]; ok && !ignored {
						name.Style(style.TextColor(letterColor(mark)))
						if !r.Dir {
							name.Tooltip(gitStatusText(L(), mark))
						}
					}
					if ignored {
						name.Style(style.TextColor(style.Palette.TextMuted))
					}
					if modified[r.Path] {
						dot(style.Palette.Accent).Tooltip(L().FilesUnsavedTip())
					}
				})
				if ignored {
					row.Style(ui.LiveOpacity(0.7))
				}
				row.OnClick(func() {
					v.reveal = ""
					if r.Dir {
						a.toggleDir(v, r.Path)
						v.treeSel, v.treeSelDir, v.treeSelCur = r.Path, r.Dir, v.cur
						a.markFilesUIDirty(v)
						return
					}
					a.previewFile(w, r.Path)
					// 点文件会换当前文件，选中行记在换过之后，免得马上被当成"当前文件换了"
					v.treeSel, v.treeSelDir, v.treeSelCur = r.Path, r.Dir, v.cur
					a.markDirty()
				})
				row.OnPointer(func(ev ui.PointerEvent) {
					if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks == 2 && !r.Dir {
						v.reveal = ""
						a.openFile(w, r.Path, 0, [2]int{})
						v.treeSel, v.treeSelDir, v.treeSelCur = r.Path, r.Dir, v.cur
						a.markDirty()
					}
				})
				a.pathMenu(row, w, v, r.Path, r.Dir)
				if !a.remoteHost() {
					a.dragPath(row, r.Path)
				}
			})
		}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
		list.Element.TrackScroll(&v.treeScroll)
		if revealIdx >= 0 {
			list.ScrollTo(revealIdx, style.Center)
		}
	})
}

// fileTreeRow 统一项目和技能文件树的缩进、箭头、图标和选中底色。
func fileTreeRow(r files.Row, expanded, selected bool, decorate func(ui.Element)) ui.Element {
	t := curTheme()
	row := ui.Row().Key(r.Path).Style(style.Height(sz(24)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 6+float32(r.Depth)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(r.Name)
	selectedBg(row, selected)
	row.Children(func() {
		if r.Dir {
			turn := float32(0)
			if expanded {
				turn = 90
			}
			styledIcon(iconChevron, fsSmall, style.Palette.TextMuted, style.Rotate(turn))
			icon, color := dirIcon(t, r.Name)
			if r.Link != "" {
				icon, color = iconFolderLink, style.Palette.Accent
			}
			styledIcon(icon, iconSize, color)
		} else {
			ui.Box().Style(style.Width(12), style.NoShrink(true))
			if r.Link != "" {
				styledIcon(iconFileLink, iconSize, style.Palette.TextMuted)
			} else {
				fileGlyph(r.Name, iconSize)
			}
		}
		name := bodyText(r.Name, style.SingleLine(true), style.Shrink(1), style.Grow(1))
		if decorate != nil {
			decorate(name)
		}
	})
	if r.Link != "" {
		link := r.Link
		if link == files.LinkUnreadable {
			link = errtext.Message(link)
		}
		row.Tooltip(L().FilesSymlinkTip(link))
	}
	return row
}

// pathMenu 是文件树和检索结果里一行的右键菜单；在 git 仓库里的文件多了文件历史和 Annotate。
func (a *app) pathMenu(e ui.Element, w *workspace, v *filesView, path string, dir bool) {
	contextMenu(e, func(m *popMenu) {
		menuCopyItem(m, L().CommonCopyPath(), path)
		if rel, ok := relInside(v.root, path); ok {
			menuCopyItem(m, L().FilesCopyRelativePath(), rel)
		}
		m.Separator()
		if !a.remoteHost() {
			menuRevealItem(m, path)
		}
		if !a.remoteHost() && m.Item(L().FilesOpenWithDefaultApp()).Chosen() {
			if err := mygo.Shell.OpenPath(path); err != nil {
				a.err = errtext.Text(err)
			}
		}
		if a.remoteHost() {
			if dir {
				if m.Item(L().FilesUpload()).Icon(iconArrowUp).Disabled(v.transfer != nil || !a.request().saveAllowed()).Chosen() {
					a.chooseUpload(L(), v, path)
				}
				if m.Item(L().FilesUploadFolder()).Icon(iconArrowUp).Disabled(v.transfer != nil || !a.request().saveAllowed()).Chosen() {
					a.chooseUploadFolder(L(), v, path)
				}
				if m.Item(L().FilesDownloadFolder()).Icon(iconArrowDown).Disabled(v.transfer != nil).Chosen() {
					a.chooseDownloadFolder(L(), v, path)
				}
			} else {
				if m.Item(L().FilesDownload()).Icon(iconArrowDown).Disabled(v.transfer != nil).Chosen() {
					a.chooseDownload(L(), v, path, false)
				}
				if m.Item(L().FilesOpenCopy()).Disabled(v.transfer != nil).Chosen() {
					a.chooseDownload(L(), v, path, true)
				}
			}
		}
		if dir && m.Item(L().FilesFindInDir()).Icon(iconSearch).Keys(a.keyText("searchFiles")).Chosen() {
			a.searchIn(w, path)
		}
		if !dir {
			a.gitFileMenu(L(), m, w, v, path)
		}
		m.Separator()
		if m.Item(L().CommonDeleteEllipsis()).Icon(iconTrash).Danger().Chosen() {
			a.askTrashPath(L(), v, path, dir)
		}
	})
}

// askTrashPath 确认后把文件或目录移到废纸篓（能找回，所以不分有没有被 git 跟踪）。
// 打开着的、没有未保存改动的文件跟着关掉；有改动的留着，显示已删除，免得丢掉改动。
func (a *app) askTrashPath(m locales.Messages, v *filesView, path string, dir bool) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	a.confirmSeq++
	seq := a.confirmSeq
	name := filepath.Base(path)
	body := ""
	if dir {
		body = m.FilesTrashDirBody()
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		entry, err := r.fileEntry(ctx, path)
		cancel()
		r.update(func() {
			if a.confirmSeq != seq {
				return
			}
			if err != nil {
				a.err = m.TrashMoveError(errtext.Text(err))
				return
			}
			a.confirm(m.FilesTrashConfirm(name), body, m.CommonMoveToTrash(), func() {
				r.trashEntry(m, v, path, dir, entry)
			})
		})
	}()
}

// forgetTrashed 收拾移走的路径：关掉其中没有未保存改动的文件，快速打开的清单下次重列，
// 有检索结果就重新检索（菜单也在检索结果上）；文件树由轮询发现目录变了再重读。
func (a *app) forgetTrashed(v *filesView, path string, dir bool) {
	var gone []*fileDoc
	for _, d := range v.docs {
		if !d.virtual() && !d.needsSave() && (d.path == path || dir && inDir(d.path, path)) {
			gone = append(gone, d)
		}
	}
	a.dropDocs(v, gone)
	a.invalidateList(v)
	if len(v.search.hits) > 0 {
		a.startSearch(v, 0)
	}
}

// --- 检索

// treeSelected 返回文件树里点选的那一行；点选之后当前文件换了就不算了。
func (v *filesView) treeSelected() string {
	if v.treeSel != "" && v.cur != v.treeSelCur {
		v.treeSel = ""
	}
	return v.treeSel
}

// scopeChip 是检索限定的目录：文件夹图标、目录名和 ×，点 × 时调用 onClear 回到整个工作区。
func scopeChip(dir string, onClear func()) {
	_, p := curPalette()
	chip := ui.Row().Key("search-scope").Style(style.Height(sz(22)), style.Padding(0, 2, 0, 6), style.Gap(2), style.Radius(rRow), style.Background(p.tint), style.Align(style.Center), style.Shrink(1), style.MinWidth(0))
	chip.Children(func() {
		styledIcon(iconFolder, fsSmall, style.Palette.TextMuted)
		ui.Text(L().FilesSearchScope(dir)).Style(style.FontSize(fsSmall), style.SingleLine(true), style.Shrink(1), style.Margin(0, 0, 2*cjkLift, 0))
		btn := iconButtonSized(iconClose, L().FilesSearchScopeClear(), miniBox(), fsSmall).Key("scope-clear").Style(style.NoShrink(true))
		if onClear != nil {
			btn.OnClick(onClear)
		}
	})
	chip.Tooltip(dir)
}

// searchView 是文件页：顶上检索框，框里有字时列检索结果，没字时是文件树。
func (a *app) searchView(w *workspace, v *filesView) {
	_, p := curPalette()
	s := &v.search
	filtered := s.query.Include != "" || s.query.Exclude != ""
	ui.Column().Style(style.Padding(0, 12, 8, 12), style.Gap(6), style.NoShrink(true)).Children(func() {
		// 大小写、正则、筛选常驻在框里的右端（照 WebStorm），输入前就能设，也不多占一行
		in := syncFieldBox(&s.query.Text, L().FilesSearchPlaceholder(), 0, true, func() {
			toggleChipPad("Aa", L().FilesMatchCase(), s.query.MatchCase, 5).OnClick(func() {
				s.query.MatchCase = !s.query.MatchCase
				a.startSearch(v, 0)
				a.markFilesUIDirty(v)
			})
			toggleChipPad(".*", L().FilesRegex(), s.query.Regex, 5).OnClick(func() {
				s.query.Regex = !s.query.Regex
				a.startSearch(v, 0)
				a.markFilesUIDirty(v)
			})
			ic := iconFilter
			if s.showFilter || filtered {
				ic = iconFilterFilled
			}
			toggleIconBox("search-filter", ic, L().FilesFilterTip(), s.showFilter || filtered, sz(22), smallIcon(), rSmall).OnClick(func() {
				s.showFilter = !s.showFilter
				a.markFilesUIDirty(v)
			})
		}, func() {
			a.startSearch(v, 0)
			a.markFilesUIDirty(v)
		})
		if s.focus {
			in.Focus()
			s.focus = false
		}
		in.OnShortcut(0, ui.KeyEscape, func() {
			if s.query.Text != "" {
				a.clearSearch(v)
				a.markFilesUIDirty(v)
			}
		})
		in.OnChange(func() {
			// 重建检索框后保持焦点，避免连续打字丢字符
			s.focus = true
			// 清空了马上回到文件树，不等防抖
			delay := 200 * time.Millisecond
			if !s.active() {
				delay = 0
			}
			a.startSearch(v, delay)
			a.markFilesUIDirty(v)
		})
		in.OnSubmit(func() {
			a.startSearch(v, 0)
			a.markFilesUIDirty(v)
		})
		// 限定了目录时框下面一行是范围
		if s.query.Dir != "" {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				scopeChip(filepath.ToSlash(s.query.Dir), func() {
					s.query.Dir = ""
					a.startSearch(v, 0)
					a.markFilesUIDirty(v)
				})
			})
		}
		if s.showFilter {
			inc := syncFieldBox(&s.query.Include, L().FilesIncludePlaceholder(), 0, false, nil)
			inc.Element.Key("search-include")
			inc.OnChange(func() {
				a.startSearch(v, 300*time.Millisecond)
				a.markFilesUIDirty(v)
			})
			exc := syncFieldBox(&s.query.Exclude, L().FilesExcludePlaceholder(), 0, false, nil)
			exc.Element.Key("search-exclude")
			exc.OnChange(func() {
				a.startSearch(v, 300*time.Millisecond)
				a.markFilesUIDirty(v)
			})
		}
		if msg := searchStatus(L(), s); msg != "" {
			color := style.Palette.TextMuted
			if s.err != "" {
				color = style.Palette.Danger
			}
			smallText(msg, color, style.LineHeight(1.4), style.Padding(2, 2, 0, 2))
		}
	})
	if !s.active() {
		a.treeView(w, v)
		return
	}
	if len(s.rows) == 0 {
		return
	}
	rows, hits := s.rows, s.hits
	menuHold := activeMenuHold()
	list := ui.List(rows, func(r searchRow) [2]int {
		h := 0
		if r.header {
			h = 1
		}
		return [2]int{r.hit, h}
	}, func(r searchRow, rowInfo ui.ListRow) {
		withMenuHold(menuHold, func() {
			h := hits[r.hit]
			abs := filepath.Join(v.root, h.Path)
			if r.header {
				row := ui.Row().Style(style.Padding(8, 12, 4, 16), style.Gap(6), style.Align(style.Center))
				row.Children(func() {
					fileGlyph(h.Path, iconSize)
					bodyText(filepath.Base(h.Path), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
					if dir := filepath.Dir(h.Path); dir != "." {
						mutedText(dir, style.Font(monoFont), style.SingleLine(true), style.Shrink(1))
					}
					ui.Spacer()
					mutedText(fmt.Sprint(r.count), style.FontFeatures("tnum"), style.NoShrink(true))
				})
				a.pathMenu(row, w, v, abs, false)
				return
			}
			row := ui.Row().Key(rowInfo.Index()).Style(style.Margin(2, 6, 0, 6), style.Padding(4, 8, 4, 8), style.Gap(8), style.Radius(rRow), style.Align(style.Start)).Role(ui.RoleButton)
			selectedBg(row, false)
			text, spans := trimHit(h)
			row.Children(func() {
				mutedText(fmt.Sprint(h.Line+1), style.FontFeatures("tnum"), style.Width(sz(30)), style.NoShrink(true), style.TextAlign(style.End))
				ui.Spans(markSpans(text, spans, ui.Span{Style: style.Of(style.Font(monoFont), style.FontSize(fsSmall))}, p.mark)).Style(style.SingleLine(true), style.Shrink(1))
			})
			row.OnClick(func() {
				var span [2]int
				if len(h.Spans) > 0 {
					span = h.Spans[0]
				}
				a.openFile(w, abs, h.Line+1, span)
				a.markDirty()
			})
		})
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
	list.Element.TrackScroll(&s.scroll)
}

// trimHit 去掉命中行开头的缩进，命中范围跟着挪。
func trimHit(h files.Hit) (string, [][2]int) {
	text := strings.TrimLeft(h.Text, " \t")
	shift := len(h.Text) - len(text)
	spans := make([][2]int, 0, len(h.Spans))
	for _, s := range h.Spans {
		if s[0] >= shift {
			spans = append(spans, [2]int{s[0] - shift, s[1] - shift})
		}
	}
	return text, spans
}

func searchStatus(m locales.Messages, s *fileSearch) string {
	switch {
	case s.badRegex:
		return m.FilesBadRegex(s.err)
	case s.err != "":
		return s.err
	case strings.TrimSpace(s.query.Text) == "":
		return ""
	case s.running && len(s.hits) == 0:
		return m.FilesSearching()
	case !s.running && len(s.hits) == 0:
		return m.FilesNoResults()
	}
	files := 0
	for _, r := range s.rows {
		if r.header {
			files++
		}
	}
	switch {
	case s.truncated:
		return m.FilesSearchCountTruncated(files, len(s.hits))
	case s.running:
		return m.FilesSearchCountRunning(files, len(s.hits))
	}
	return m.FilesSearchCount(files, len(s.hits))
}

// toggleChip 是检索选项的小开关，开着时垫强调色淡底。
func toggleChip(label, tip string, on bool) ui.Element {
	return toggleChipPad(label, tip, on, 8)
}

// toggleChipPad 是 toggleChip，两侧留白自定（放进输入框里的收窄些）。
func toggleChipPad(label, tip string, on bool, pad float32) ui.Element {
	_, p := curPalette()
	a11y := tip
	if a11y == "" {
		a11y = label
	}
	b := ui.Box().Key("chip-"+label).Style(style.Height(sz(22)), style.Padding(0, pad), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer)).
		Role(ui.RoleButton).Label(a11y).Checked(on)
	if tip != "" {
		b.Tooltip(tip)
	}
	if on {
		b.Style(style.Background(p.tint), style.TextColor(style.Palette.Accent), hoverColorTransition)
	} else {
		b.Style(
			style.Background(style.Transparent),
			style.TextColor(style.Palette.TextMuted),
			style.Hover(style.Background(style.Palette.SurfaceHover), style.TextColor(style.Palette.Text)),
			hoverColorTransition,
		)
	}
	b.Children(func() { ui.Text(label).Style(style.FontSize(fsSmall)) })
	return b
}

// docEditorBindings 在编辑器自定义键位基础上，让出需由窗口优先接管的快捷键（如 ⌘L 开关文件栏），
// 除非用户已显式将该按键改绑给某个编辑器命令。
func (a *app) docEditorBindings() []editor.Binding {
	base := a.editorBindings()
	var out []editor.Binding
	for _, id := range []string{"filesPanel", "commit", "push", "toggleSnippets"} {
		for _, kc := range a.keysFor(id) {
			if kc.thenKey != 0 {
				continue
			}
			taken := false
			for _, b := range base {
				if b.Mods == kc.mods && b.Key == kc.key && b.ThenKey == 0 && b.Command != editor.NoCommand {
					taken = true
					break
				}
			}
			if !taken {
				if out == nil {
					out = slices.Clone(base)
				}
				out = append(out, editor.Binding{Mods: kc.mods, Key: kc.key, Command: editor.NoCommand})
			}
		}
	}
	if out == nil {
		return base
	}
	return out
}

// --- 打开的文件

// docArea 画一格里打开的文件 d。文件树、检索和改动在右边的文件栏里。
func isPlainCodeEditorDoc(d *fileDoc) bool {
	return d != nil && d.hist == nil && d.web == nil && d.comp == nil && d.diff == nil &&
		d.kind == docText && d.blame == nil && !d.mdPreview() && !d.htmlPreview() && !d.svgPreview()
}

func (a *app) isLiveMarkdownDoc(d *fileDoc) bool {
	return d != nil && d.hist == nil && d.web == nil && d.comp == nil && d.diff == nil &&
		d.kind == docText && d.ed.Buffer != nil && d.blame == nil && d.mdPreview() && !d.mdReadOnly && a.canEditDoc(d)
}

func (a *app) isReadOnlyMarkdownDoc(d *fileDoc) bool {
	return d != nil && d.hist == nil && d.web == nil && d.comp == nil && d.diff == nil &&
		d.kind == docText && d.ed.Buffer != nil && d.blame == nil && d.mdPreview() && (d.mdReadOnly || !a.canEditDoc(d))
}

func isDiffEditorDoc(d *fileDoc) bool {
	return d != nil && d.hist == nil && d.web == nil && d.comp == nil && d.diff != nil && d.kind == docDiff
}

// docPaneView 是工作区与群聊文件/Diff 标签共用的内容承载器。
func (a *app) docPaneView(wsID, activeKey string, scope ui.Element, isFocusedPane func() bool, resolveWS func() *workspace) {
	a.docPaneViewWith(scope, isFocusedPane, func() (*workspace, *filesView, *fileDoc) {
		curW := resolveWS()
		if curW == nil {
			return nil, nil, nil
		}
		v := a.filesFor(curW)
		d := a.docByKey(curW, activeKey)
		return curW, v, d
	})
}

// docPaneViewWith 将纯代码编辑、Markdown 实时编辑与 Diff 双栏编辑器稳定挂载在独立结构键内，
// 避免后台轮询或无关 markDirty 重建编辑器导致光标/输入法/拖拽抖动与整页重排；
// 工作区、讨论页与临时预览板共用同一隔离骨架，顶栏、横幅、改动气泡与跳转提示各自在独立 reactive 槽内刷新。
func (a *app) docPaneViewWith(scope ui.Element, isFocusedPane func() bool, resolve func() (*workspace, *filesView, *fileDoc)) {
	c := ui.Current()
	// 在持久外层 scope 上仅注册一次查找快捷键分发：无论焦点因 Tab 或切标签落在外层 scope 还是内层视图，
	// 非焦点分栏格的 ⌘F/⌘G/⇧⌘G 均无死区，且不会在每次 markDirty 重建时向 scope 链式累积闭包。
	if scope != (ui.Element{}) {
		scope.OnKey(func(k ui.KeyEvent) bool {
			if a.keyRec != nil {
				return false
			}
			_, _, dNow := resolve()
			if dNow == nil || (!dNow.mdPreview() && dNow.blame == nil) {
				return false
			}
			if k.Mods == 0 && dNow.mdLive.ref.Focused() {
				return false
			}
			f := &dNow.find
			switch {
			case a.keyIs("editor.find", k.Mods, k.Key):
				f.open, f.focus, f.scroll = true, true, true
				a.markDirty()
				return true
			case f.open && a.keyIs("editor.findNext", k.Mods, k.Key):
				f.step(1)
				a.markDirty()
				return true
			case f.open && a.keyIs("editor.findPrevious", k.Mods, k.Key):
				f.step(-1)
				a.markDirty()
				return true
			}
			return false
		})
	}
	type docPaneKey struct {
		mode       string // "editor" | "mdlive" | "mdpreview" | "diff" | "other"
		doc        *fileDoc
		path       string
		buf        *editor.Buffer
		diff       *diffDoc
		diffLayout editor.DiffLayout
		diffOld    *editor.Buffer
		diffNew    *editor.Buffer
		font       editor.Font
		lineHeight float32
		boldWeight int
		mdSize     float32
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() docPaneKey {
		a.sigs.track()
		_, _, d := resolve()
		if isPlainCodeEditorDoc(d) {
			d.syncEditorFromLive()
			return docPaneKey{
				mode:       "editor",
				doc:        d,
				path:       d.path,
				buf:        d.ed.Buffer,
				font:       a.editorFont(),
				lineHeight: a.state.EditorLineHeight,
				boldWeight: a.editorBoldWeight(),
				theme:      curTheme(),
				locale:     c.Locale(),
			}
		}
		if a.isLiveMarkdownDoc(d) {
			return docPaneKey{
				mode:   "mdlive",
				doc:    d,
				path:   d.path,
				buf:    d.ed.Buffer,
				mdSize: a.mdSize(),
				theme:  curTheme(),
				locale: c.Locale(),
			}
		}
		if a.isReadOnlyMarkdownDoc(d) {
			d.syncEditorFromLive()
			return docPaneKey{
				mode:   "mdpreview",
				doc:    d,
				path:   d.path,
				buf:    d.ed.Buffer,
				mdSize: a.mdSize(),
				theme:  curTheme(),
				locale: c.Locale(),
			}
		}
		if isDiffEditorDoc(d) {
			return docPaneKey{
				mode:       "diff",
				doc:        d,
				path:       d.path,
				diff:       d.diff,
				diffLayout: d.diff.state.Layout,
				diffOld:    d.diff.state.Old,
				diffNew:    d.diff.state.New,
				font:       a.editorFont(),
				lineHeight: a.state.EditorLineHeight,
				boldWeight: a.editorBoldWeight(),
				theme:      curTheme(),
				locale:     c.Locale(),
			}
		}
		return docPaneKey{mode: "other"}
	}, func(k docPaneKey) {
		if k.mode == "mdlive" {
			curW, v, d := resolve()
			if v == nil || d == nil {
				a.filesEmpty()
				return
			}
			a.reactive(func() {
				a.sigs.filesSig().Get()
				wNow, vNow, dNow := resolve()
				if vNow == nil || dNow == nil {
					return
				}
				a.docBar(wNow, vNow, dNow)
				a.docBanner(dNow)
			})
			d.ed.ReadOnly = false
			if isFocusedPane() {
				v.cur = d
			}
			a.watchDocEditorVersion(c, d)
			a.markdownLiveViewWith(curW, d, scope, k.theme, locales.In(k.locale), isFocusedPane)
			if d.focus && isFocusedPane() {
				d.focus = false
				scope.Focus()
			}
			ui.Watch(a.sigs.track, func(_, _ uint64) {
				_, vNow, dNow := resolve()
				if dNow != d {
					return
				}
				if isFocusedPane() && vNow != nil {
					vNow.cur = d
				}
				if d.focus && isFocusedPane() {
					d.focus = false
					scope.Focus()
				}
			})
			ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
				_, _, dNow := resolve()
				if dNow != d || !d.focus || !isFocusedPane() {
					return
				}
				d.focus = false
				scope.Focus()
			})
			return
		}
		if k.mode == "mdpreview" {
			curW, v, d := resolve()
			if v == nil || d == nil {
				a.filesEmpty()
				return
			}
			a.reactive(func() {
				a.sigs.filesSig().Get()
				wNow, vNow, dNow := resolve()
				if vNow == nil || dNow == nil {
					return
				}
				a.docBar(wNow, vNow, dNow)
				a.docBanner(dNow)
			})
			d.ed.ReadOnly = !a.canEditDoc(d)
			if isFocusedPane() {
				v.cur = d
			}
			a.watchDocEditorVersion(c, d)
			a.markdownPreviewWith(curW, d, scope, k.theme, locales.In(k.locale), isFocusedPane)
			if d.focus && isFocusedPane() {
				d.focus = false
				scope.Focus()
			}
			ui.Watch(a.sigs.track, func(_, _ uint64) {
				_, vNow, dNow := resolve()
				if dNow != d {
					return
				}
				d.ed.ReadOnly = !a.canEditDoc(d)
				if isFocusedPane() && vNow != nil {
					vNow.cur = d
				}
				if d.focus && isFocusedPane() {
					d.focus = false
					scope.Focus()
				}
			})
			ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
				_, _, dNow := resolve()
				if dNow != d || !d.focus || !isFocusedPane() {
					return
				}
				d.focus = false
				scope.Focus()
			})
			return
		}
		if k.mode == "diff" {
			_, v, d := resolve()
			if v == nil || d == nil || d.diff == nil {
				a.filesEmpty()
				return
			}
			df := d.diff
			saveSplit := func() {
				if s := df.state.Split; !df.state.SplitDragging && s != 0 && s != a.state.DiffSplit {
					a.state.DiffSplit = s
					a.saveState()
				}
			}
			a.reactive(func() {
				a.sigs.filesSig().Get()
				wNow, vNow, dNow := resolve()
				if vNow == nil || dNow == nil || dNow.diff == nil {
					return
				}
				if vNow.remote && dNow.diff.worktreeBase != nil {
					dNow.diff.drawn = true
					if !dNow.diff.loaded && !dNow.diff.loading && dNow.diff.compareErr == "" && a.targetGitReady() {
						a.loadTargetDiff(vNow, dNow)
					}
				}
				a.diffBar(wNow, vNow, dNow)
				if dNow.diff.compareErr != "" && dNow.diff.loaded {
					smallText(dNow.diff.compareErr, style.Palette.Danger, style.Padding(6, 16))
				}
			})
			a.syncDiffState(v, d, k.theme.Dark)
			if isFocusedPane() {
				v.cur = d
			}
			el := editor.DiffView(&df.state).Key(d.path).Style(style.Grow(1))
			ui.OnCleanup(saveSplit)
			a.reactive(func() {
				_, vNow, dNow := resolve()
				if vNow == nil || dNow == nil || dNow.diff == nil {
					return
				}
				diffHint(dNow.diff)
			})
			d.shown++
			elSize := el.Size()
			applyJump := func() {
				if !df.jumped && elSize.Peek().Height > 0 {
					diffJump(df)
				}
			}
			ui.Watch(elSize.Get, func(sz, _ ui.Size) {
				if sz.Height > 0 && !df.jumped {
					diffJump(df)
				}
			})
			applyJump()
			if d.focus && isFocusedPane() {
				d.focus = false
				scope.Focus()
			}
			ui.Watch(a.sigs.track, func(_, _ uint64) {
				_, vNow, dNow := resolve()
				if vNow == nil || dNow != d || dNow.diff != df {
					return
				}
				a.syncDiffState(vNow, dNow, k.theme.Dark)
				saveSplit()
				if isFocusedPane() {
					vNow.cur = d
				}
				if d.focus && isFocusedPane() {
					d.focus = false
					scope.Focus()
				}
				applyJump()
			})
			ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
				_, _, dNow := resolve()
				if dNow != d || !d.focus || !isFocusedPane() {
					return
				}
				d.focus = false
				scope.Focus()
			})
			return
		}
		if k.mode != "editor" {
			_, _, mountedDoc := resolve()
			if mountedDoc != nil && mountedDoc.hist != nil {
				ui.OnCleanup(func() {
					mountedDoc.hist.infoOpen = false
				})
			}
			a.reactive(func() {
				curW, v, d := resolve()
				if v == nil || d == nil {
					a.filesEmpty()
					return
				}
				if d.kind == docLoading && !d.started {
					d.started = true
					a.loadDoc(d)
				}
				focused := isFocusedPane()
				if focused {
					v.cur = d
				}
				a.docFocusPane = focused
				a.docArea(curW, v, d, scope)
				if d.focus && focused {
					d.focus = false
					scope.Focus()
				}
			})
			ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
				_, _, dNow := resolve()
				if dNow != nil && dNow.focus && isFocusedPane() {
					dNow.focus = false
					scope.Focus()
				}
			})
			return
		}
		curW, v, d := resolve()
		if v == nil || d == nil {
			a.filesEmpty()
			return
		}
		a.reactive(func() {
			a.sigs.filesSig().Get()
			wNow, vNow, dNow := resolve()
			if vNow == nil || dNow == nil {
				return
			}
			a.docBar(wNow, vNow, dNow)
			a.docBanner(dNow)
		})
		syncEditorOpts := func(wNow *workspace, vNow *filesView) {
			d.ed.ReadOnly = !a.canEditDoc(d)
			d.syncEditorFromLive()
			d.ed.Font, d.ed.LineHeight, d.ed.BoldWeight = a.editorFont(), a.state.EditorLineHeight, a.editorBoldWeight()
			d.ed.Theme = editorTheme(k.theme.Dark)
			d.ed.Bindings = a.docEditorBindings()
			d.ed.OnChangeClick = func(i int, _ float32) {
				d.change = &changePop{index: i}
				a.markDirty()
			}
			m := locales.In(k.locale)
			d.ed.OnInput = func(ev editor.InputEvent) bool {
				// macOS 上 ⌥⇧F 若落到窗口快捷键会被 leavesToText 放行给输入法插入 Ï；在编辑器输入前先拦截。
				if ev.Kind == editor.InputKeyDown && a.keyRec == nil && isJSON(d.path) && a.keyIs("formatJSON", ev.Mods, ev.Key) {
					a.formatJSON(m, d)
					a.markDirty()
					return true
				}
				return false
			}
			d.ed.OnDefinition = func(off int) {
				if wLive, vLive, _ := resolve(); vLive != nil {
					a.goToDefinition(m, wLive, vLive, d, off)
					a.markDirty()
				}
			}
			d.ed.LinkAt = func(off int) (int, int) { return linkRange(d, off) }
			d.ed.Refresh()
			if isFocusedPane() && vNow != nil {
				vNow.cur = d
			}
		}
		syncEditorOpts(curW, v)
		a.watchDocEditorVersion(c, d)
		var el ui.Element
		ui.Box().Style(style.Grow(1)).OnFocusLeave(func() { a.autoSaveDocOnBlur(d) }).Children(func() {
			el = editor.View(&d.ed).Key("ed:"+d.path).Ref(&d.edRef).Style(style.Width(style.Fill), style.Height(style.Fill))
			if d.shown == 0 && isFocusedPane() && !ui.Untrack(c.ModalOpen) && !ui.Untrack(a.filesPanelRef.FocusWithin) && !v.search.focus && !d.find.open {
				el.AutoFocus()
			}
			if d.focus && isFocusedPane() {
				if !ui.Untrack(c.ModalOpen) {
					el.Focus()
				}
				d.focus = false
			}
			a.reactive(func() {
				a.sigs.filesSig().Get()
				wNow, vNow, dNow := resolve()
				if vNow == nil || dNow == nil {
					return
				}
				a.changePopup(wNow, vNow, dNow)
				if vNow.def.running && vNow.def.doc == dNow {
					fadeHint("doc-hint", L().FilesFindingDefinition(vNow.def.word), time.Time{}, 12)
				} else {
					fadeHint("doc-hint", dNow.hint, dNow.hintAt, 12)
				}
			})
		})
		d.shown++
		elSize := el.Size()
		applyGoto := func() {
			if d.gotoLine > 0 && elSize.Peek().Height > 0 {
				gotoLine(d)
				d.ed.Refresh()
			}
		}
		ui.Watch(elSize.Get, func(sz, _ ui.Size) {
			if sz.Height > 0 && d.gotoLine > 0 {
				gotoLine(d)
				d.ed.Refresh()
			}
		})
		applyGoto()
		ui.Watch(a.sigs.track, func(_, _ uint64) {
			wNow, vNow, dNow := resolve()
			if vNow == nil || dNow != d {
				return
			}
			syncEditorOpts(wNow, vNow)
			if d.focus && isFocusedPane() {
				if !c.ModalOpen() {
					el.Focus()
				}
				d.focus = false
			}
			applyGoto()
		})
		// 会话顶栏重复点击已激活文件标签仅推进 discSig：在此原地消费聚焦请求，不重建编辑器也不遗留悬空 focus。
		ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
			_, _, dNow := resolve()
			if dNow != d || !d.focus || !isFocusedPane() {
				return
			}
			if !c.ModalOpen() {
				el.Focus()
			}
			d.focus = false
		})
	})
}

func (a *app) watchDocEditorVersion(c *ui.Context, d *fileDoc) {
	if d == nil || d.ed.Buffer == nil {
		return
	}
	// 监听编辑器缓冲区版本变化：仅在未保存态/预览态翻转或改动浮卡打开时异步投递整窗刷新，
	// 避免每次敲字重建整窗；分栏 Markdown 预览由各自局部监听 ed.Version 同步。
	// 使用共享字段 d.reportedMod 而非局部闭包变量，避免保存/重载（不递增 Buffer.version）后二次编辑漏发脏标与关窗提醒。
	first := true
	d.reportedMod = d.isModified()
	lastPreview := d.isPreview()
	ui.Watch(d.ed.Version, func(_, _ uint64) {
		if first {
			first = false
			return
		}
		d.notifyBufEdit()
		nowMod := d.isModified()
		nowPreview := d.isPreview()
		if nowMod != d.reportedMod || nowPreview != lastPreview || d.change != nil {
			d.reportedMod, lastPreview = nowMod, nowPreview
			c.Post(a.markDirty)
		}
		if d.anyViewComposing() {
			d.cancelAutoSave()
		} else if nowMod {
			a.scheduleAutoSave(d)
		} else {
			d.cancelAutoSave()
		}
	})
}

func (a *app) docArea(w *workspace, v *filesView, d *fileDoc, scope ui.Element) {
	c := ui.Current()
	d.ed.ReadOnly = !a.canEditDoc(d)
	a.watchDocEditorVersion(c, d)
	d.syncEditorFromLive()
	if d.hist != nil {
		a.historyDocView(w, v, d)
		return
	}
	if d.web != nil {
		if d.web.dormant {
			_ = a.mountWebView(w, d, false)
		}
		if d.web.view == nil && (d.web.url != "" || d.web.loading) {
			a.docMessage(v, d, d.errText(L()))
		} else {
			a.webView(w, d)
		}
		return
	}
	if v.remote && d.comp != nil {
		a.compareView(w, v, d)
		return
	}
	// diff 读的时候 diff 栏照样画，连按 F7 换文件时不闪
	if d.kind == docLoading && d.diff == nil {
		mutedText(L().CommonLoading(), style.Padding(16, 16))
		return
	}
	if d.comp != nil {
		if d.kind == docCompare {
			a.compareView(w, v, d)
		} else {
			a.docMessage(v, d, d.errText(L()))
		}
		return
	}
	if d.diff != nil {
		if v.remote && d.diff.worktreeBase != nil {
			d.diff.drawn = true
			if !d.diff.loaded && !d.diff.loading && d.diff.compareErr == "" && a.targetGitReady() {
				a.loadTargetDiff(v, d)
			}
		}
		a.diffBar(w, v, d)
		if d.diff.compareErr != "" && d.diff.loaded {
			smallText(d.diff.compareErr, style.Palette.Danger, style.Padding(6, 16))
		}
		switch d.kind {
		case docLoading:
			mutedText(diffLoadingText(L(), d.diff), style.Padding(16, 16))
		case docDiff:
			a.diffView(v, d)
		case docImageDiff:
			imageDiffView(d)
		case docBinary:
			a.docMessage(v, d, L().FilesBinaryNoDiff())
		case docTooLarge:
			a.tooLargeDiffView(v, d)
		default:
			a.docMessage(v, d, d.errText(L()))
		}
		diffHint(d.diff)
		return
	}
	a.docBar(w, v, d)
	a.docBanner(d)
	switch d.kind {
	case docText:
		// Annotate 开着时在这个标签里显示逐行作者，关掉回到编辑器
		if d.blame != nil {
			a.blameView(w, v, d, scope)
			return
		}
		if d.mdPreview() {
			if !d.mdReadOnly && a.canEditDoc(d) {
				a.markdownLiveView(w, d, scope)
			} else {
				a.markdownPreview(w, d, scope)
			}
			return
		}
		if d.htmlPreview() {
			a.htmlPreview(w, v, d)
			return
		}
		if d.svgPreview() {
			a.svgDocView(v, d)
			return
		}
		d.ed.Font, d.ed.LineHeight, d.ed.BoldWeight = a.editorFont(), a.state.EditorLineHeight, a.editorBoldWeight()
		d.ed.Theme = editorTheme(c.Theme().Dark)
		d.ed.Bindings = a.docEditorBindings()
		d.ed.OnChangeClick = func(i int, _ float32) {
			d.change = &changePop{index: i}
			a.markDirty()
		}
		// 界面语言在这一帧里取好：回调是按键时才调的，那时 c 已经不在构建里，取到的是英文
		m := L()
		d.ed.OnInput = func(ev editor.InputEvent) bool {
			if ev.Kind == editor.InputKeyDown && a.keyRec == nil && isJSON(d.path) && a.keyIs("formatJSON", ev.Mods, ev.Key) {
				a.formatJSON(m, d)
				a.markDirty()
				return true
			}
			return false
		}
		d.ed.OnDefinition = func(off int) {
			a.goToDefinition(m, w, v, d, off)
			a.markDirty()
		}
		d.ed.LinkAt = func(off int) (int, int) { return linkRange(d, off) }
		d.ed.Refresh()
		// 包一层：改动卡片按行的位置浮在编辑器上面
		var el ui.Element
		ui.Box().Style(style.Grow(1)).OnFocusLeave(func() { a.autoSaveDocOnBlur(d) }).Children(func() {
			el = editor.View(&d.ed).Key("ed:"+d.path).Ref(&d.edRef).Style(style.Width(style.Fill), style.Height(style.Fill))
			// 分栏时只有焦点格首次出现时自动拿焦点：别的格的编辑器一出现就拿走焦点，焦点格会跟着换过去；
			// 有模态对话框盖在上面或焦点在文件栏/查找栏时绝不抢回焦点（1.0 保留式下每次 markDirty 都会重建此处）。
			if d.shown == 0 && a.docFocusPane && !ui.Untrack(c.ModalOpen) && !ui.Untrack(a.filesPanelRef.FocusWithin) && !v.search.focus && !d.find.open {
				el.AutoFocus()
			}
			if d.focus {
				if !ui.Untrack(c.ModalOpen) {
					el.Focus()
				}
				d.focus = false
			}
			a.changePopup(w, v, d)
			if v.def.running && v.def.doc == d {
				fadeHint("doc-hint", L().FilesFindingDefinition(v.def.word), time.Time{}, 12)
			} else {
				fadeHint("doc-hint", d.hint, d.hintAt, 12)
			}
		})
		d.shown++
		elSize := el.Size()
		if d.gotoLine > 0 && elSize.Peek().Height > 0 {
			gotoLine(d)
			d.ed.Refresh()
		}
		ui.Watch(elSize.Get, func(sz, _ ui.Size) {
			if sz.Height > 0 && d.gotoLine > 0 {
				gotoLine(d)
				d.ed.Refresh()
			}
		})
	case docImage:
		a.imageDocView(d)
	case docVideo:
		a.videoDocView(d)
	case docBinary:
		a.docMessage(v, d, L().FilesBinaryNoContent())
	case docTooLarge:
		if d.imgInfo.w > 0 {
			a.docMessage(v, d, L().FilesImageTooLarge(d.imgInfo.w, d.imgInfo.h))
		} else {
			a.docMessage(v, d, L().FilesTooLarge(files.MaxSize>>20))
		}
	case docError:
		a.docMessage(v, d, d.errText(L()))
	}
}

// gotoLine 跳到文档要去的行，并选中命中的文字。
func gotoLine(d *fileDoc) {
	snap := d.ed.Buffer.Snapshot()
	line := min(d.gotoLine-1, snap.LineCount()-1)
	d.ed.GoTo(editor.Pos{Line: line})
	if s := d.gotoSpan; s[1] > s[0] {
		start := snap.LineStart(line)
		end := min(start+s[1], snap.LineEnd(line))
		d.ed.Select(min(start+s[0], end), end)
	} else if s[0] > 0 {
		// 只给了列（跳回定义跳转之前的位置）：光标放到那一列
		off := min(snap.LineStart(line)+s[0], snap.LineEnd(line))
		d.ed.Select(off, off)
	}
	d.gotoLine, d.gotoSpan = 0, [2]int{}
}

func (a *app) filesEmpty() {
	emptyStateKubai(kubai.FolderOpen(), L().FilesEmptyTitle(), "", func() {
		ui.Row().Style(style.Gap(12)).Children(func() {
			shortcutHint(a.keyText("quickOpen"), L().FilesQuickOpenHint())
			shortcutHint(a.keyText("searchFiles"), L().FilesSearchHint())
			shortcutHint(a.keyText("filesPanel"), L().FilesPanelHint())
		})
	})
}

// docDetail 是文件标签名字后面的小字：diff 的类型、分支比较，同名文件（names 是各名字打开了几个）带上级目录名。
func docDetail(m locales.Messages, d *fileDoc, names map[string]int) string {
	switch {
	case d.diff != nil:
		return d.diff.tabLabel(m)
	case d.comp != nil:
		return m.FilesCompareDetail()
	case d.hist != nil:
		return ""
	case names[d.name(m)] > 1:
		return filepath.Base(filepath.Dir(d.path))
	}
	return ""
}

// docIcon 是文件标签的图标：分支比较用分支图标，网页用地球，其余（包括 diff）按文件类型。
func docIcon(t *ui.Theme, d *fileDoc) (*ui.SVG, style.Color) {
	switch {
	case d.comp != nil:
		return iconBranch, t.TextMuted
	case d.web != nil:
		return iconGlobe, t.TextMuted
	}
	return fileIcon(t, d.path)
}

// documentTabRow 是项目和技能的文件标签共用的外观；点击、拖动和关闭由各自的标签栏处理。
func documentTabRow(label string, active bool) ui.Element {
	_, p := curPalette()
	row := ui.Row().Style(style.Height(sz(28)), style.Padding(0, 4, 0, 8), style.Gap(6), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(label).KeepFocus()
	if active {
		return row.Style(style.Background(style.Palette.SurfacePressed), hoverColorTransition)
	}
	return row.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition)
}

func (a *app) documentTab(d *fileDoc, detail, tip string, active bool, onClose func()) ui.Element {
	t := curTheme()
	row := documentTabRow(d.name(L()), active).Tooltip(tip)
	hovered := ui.NewSignal(false)
	row.OnHover(func(in bool) { hovered.Set(in) })
	modified := d.isModified()
	row.Children(func() {
		if d.hist != nil {
			agentTile(d.hist.currentSession().Agent, smallIcon())
		} else {
			svg, color := docIcon(t, d)
			styledIcon(svg, smallIcon(), color)
		}
		name := ui.Text(d.name(L())).Style(style.FontSize(fsSmall), style.SingleLine(true), style.MaxWidth(180))
		tabText(name, active)
		if d.isPreview() {
			name.Style(style.Italic(true))
		}
		if d.deleted {
			name.Style(style.Strikethrough(true))
		}
		if detail != "" {
			mutedText(detail, style.SingleLine(true), style.MaxWidth(100))
		}
		// 未保存时显示圆点，指上去换成关闭按钮，和常见编辑器一样
		btn := ui.Box().Key("close").Style(
			style.Width(miniBox()),
			style.Height(miniBox()),
			style.Radius(rSmall),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.NoShrink(true),
			style.Background(style.Transparent),
			style.Hover(style.Background(style.Palette.SurfacePressed)),
		).Role(ui.RoleButton).Label(L().FilesCloseFile()).Tooltip(a.withKey(L().CommonClose(), "closeTab"))
		btn.Children(func() {
			ui.Dynamic(func() {
				hov := hovered.Get()
				switch {
				case modified && !hov:
					dot(style.Palette.Accent)
				case active || hov:
					styledIcon(iconClose, fsSmall, style.Palette.TextMuted)
				}
			})
		})
		btn.OnClick(func() {
			if (active || hovered.Peek()) && onClose != nil {
				onClose()
			}
		})
	})
	return row
}

// docTab 是第 i 格标签栏里的一个文件，样子和终端标签一样；active 是这格选中的，focused 表示这格是焦点格。
func (a *app) docTab(w *workspace, v *filesView, d *fileDoc, detail string, i int, active, focused bool) ui.Element {
	tip := shortPath(d.path)
	if d.web != nil {
		tip = d.web.url
	} else if d.hist != nil {
		tip = d.hist.tooltip()
	}
	row := a.documentTab(d, detail, tip, active, func() {
		a.closeDoc(v, d)
		a.markDirty()
	}).Key("tab:" + docKey(d))
	a.revealTab(row, i, docKey(d), active)
	marked := active && focused && a.splitShown()
	row.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress {
			return
		}
		// 双击预览标签让它常驻；中键关闭标签
		if ev.Button == 0 && ev.Clicks == 2 && d.transient {
			d.transient = false
			a.markDirty()
		} else if ev.Button == 2 {
			a.closeDoc(v, d)
			a.markDirty()
		}
	})
	contextMenu(row, func(m *popMenu) { a.docTabMenu(m, v, d) })
	a.reorderableTab(row, w, docKey(d), i, marked)
	row.OnClick(func() {
		if !(active && focused) {
			prev := a.currentKey(w)
			if i == a.parkedPreviewCol(w) {
				a.clearParkedPreview()
			}
			a.selectKey(w, docKey(d), true)
			a.rememberTabReturn(w, docKey(d), prev)
			a.markDirty()
		}
	})
	return row
}

// docTabMenu 是文件标签的右键菜单（照 Orca）：关闭这个、其他的、右边的、全部文件，复制路径和在访达中显示。
// 有未保存的文件时先问一次。
func (a *app) docTabMenu(m *popMenu, v *filesView, d *fileDoc) {
	i := slices.Index(v.docs, d)
	if i < 0 {
		return
	}
	if m.Item(L().CommonClose()).Keys(a.keyText("closeTab")).Chosen() {
		a.closeDoc(v, d)
	}
	others := slices.Concat(v.docs[:i], v.docs[i+1:])
	right := slices.Clone(v.docs[i+1:])
	if m.Item(L().FilesCloseOthers()).Disabled(len(others) == 0).Chosen() {
		a.closeDocsKeeping(v, others, d)
	}
	if m.Item(L().FilesCloseRight()).Disabled(len(right) == 0).Chosen() {
		a.closeDocsKeeping(v, right, d)
	}
	if m.Item(L().FilesCloseAll()).Chosen() {
		a.closeDocs(v, slices.Clone(v.docs))
	}
	if w := a.workspace(v.wsID); w != nil {
		m.Separator()
		a.columnMenu(L(), m, w, docKey(d))
	}
	if d.hist != nil {
		m.Separator()
		if m.Item(L().HistoryOpenInPage()).Icon(iconHistory).Chosen() {
			a.openSessionInHistoryBoard(d.hist.currentSession(), d.hist.hitSeq)
		}
		return
	}
	if d.virtual() {
		return
	}
	m.Separator()
	menuCopyItem(m, L().CommonCopyPath(), d.path)
	// 别的工作区里的文件只给绝对路径：相对这里的 ../.. 路径贴给 agent 只会让它找错
	if rel, ok := relInside(v.root, d.path); ok {
		menuCopyItem(m, L().FilesCopyRelativePath(), rel)
	}
	if !a.remoteHost() {
		menuRevealItem(m, d.path)
	}
}

// docBar 是文件上方的一行：相对路径和操作。
func (a *app) docBar(w *workspace, v *filesView, d *fileDoc) {
	c := ui.Current()
	rel := shortPath(d.path)
	if v != nil && v.root != "" {
		if r, err := filepath.Rel(v.root, d.path); err == nil && !strings.HasPrefix(r, "..") {
			rel = r
		}
	}
	padLeft := float32(16)
	if d.htmlPreview() {
		padLeft = 8
	}
	ui.Row().Style(style.Height(sz(30)), style.NoShrink(true), style.Padding(0, 8, 0, padLeft), style.Gap(4), style.Align(style.Center)).Children(func() {
		if d.htmlPreview() {
			pressable(iconButtonSized(iconRefresh, a.withKey(L().CommonRefresh(), "webReload"), compactBox(), smallIcon())).Key("html-reload").OnClick(func() {
				a.reloadHTMLPreview(w, v, d, false)
				a.markDirty()
			})
		}
		mutedText(rel, style.Font(monoFont), style.SingleLine(true), style.Shrink(1)).Selectable()
		if d.readOnly {
			mutedText(L().FilesReadOnly(), style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Palette.Surface), style.NoShrink(true)).
				Tooltip(L().FilesReadOnlyTip(files.ReadOnlySize >> 20))
		}
		ui.Spacer()
		if d.kind == docImage {
			a.imageBar(d)
		}
		if d.svgPreview() {
			a.svgBar(d)
		}
		if d.kind == docVideo {
			a.videoBar(v, d)
		}
		if d.kind == docText && hasPreview(d.path) {
			if !a.remoteHost() && isHTML(d.path) {
				starred := a.isLocalHTMLStarred(d.path)
				tip := L().WebHistoryStar()
				if starred {
					tip = L().WebHistoryUnstar()
				}
				starIconButton("html-star", starred, tip).OnClick(func() {
					a.toggleLocalHTMLStar(d.path, htmlDocTitle(d), w)
					a.markDirty()
				})
			}
			if isMarkdown(d.path) && a.canEditDoc(d) {
				a.mdModeSwitch(d)
			} else {
				// HTML 与只读 Markdown 保留预览与源码两态切换
				icon, label := iconEye, L().CommonPreview()
				if d.preview {
					icon, label = iconCode, L().FilesViewSource()
				}
				pressable(iconButtonSized(icon, label, compactBox(), smallIcon())).OnClick(func() {
					d.preview = !d.preview
					a.markDirty()
				})
			}
		}
		if d.kind == docText && a.canEditDoc(d) && d.blame == nil && isJSON(d.path) {
			pressable(iconButtonSized(iconBraces, a.withKey(L().FilesFormatJSON(), "formatJSON"), compactBox(), smallIcon())).OnClick(func() {
				a.formatJSON(L(), d)
				a.markDirty()
			})
		}
		if d.kind == docText && a.canEditDoc(d) && d.needsSave() {
			pressable(iconButtonSized(iconSave, a.withKey(L().CommonSave(), "save"), compactBox(), smallIcon())).Disabled(d.save != nil && d.save.busy).OnClick(func() {
				a.saveDoc(L(), d, nil)
				a.markDirty()
			})
		}
		if g, rel := v.relIn(d.path); d.kind == docText && g != nil {
			pressable(iconButtonSized(iconHistory, L().FilesFileHistory(), compactBox(), smallIcon())).OnClick(func() {
				a.openLogIn(w, g, "", rel)
				a.markDirty()
			})
			if d.blame != nil {
				if v.remote {
					pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), compactBox(), smallIcon())).Disabled(d.blame.loading).OnClick(func() {
						a.loadTargetBlame(v, d)
						a.markDirty()
					})
				}
				pressable(textButton(L().FilesCloseAnnotate())).OnClick(func() {
					d.closeBlame()
					a.markDirty()
				})
			} else {
				pressable(iconButtonSized(iconBlame, L().FilesAnnotateTip(), compactBox(), smallIcon())).OnClick(func() {
					a.openBlame(L(), w, v, d.path)
					a.markDirty()
				})
			}
			if e := g.entry(d.path); e != nil && !e.Conflict && a.pathsControls() {
				pressable(iconButtonSized(iconRollback, L().FilesRollbackFile(), compactBox(), smallIcon())).OnClick(func() {
					a.rollbackDoc(v, d)
					a.markDirty()
				})
			}
		}
		if revealable(v, d) {
			pressable(iconButtonSized(iconLocate, a.withKey(L().FilesRevealInTree(), "revealFile"), compactBox(), smallIcon())).OnClick(func() {
				a.revealCurrent(w)
				a.markDirty()
			})
		}
		if !a.remoteHost() {
			pressable(iconButtonSized(iconFolder, L().CommonRevealInFinder(), compactBox(), smallIcon())).OnClick(func() {
				mygo.Shell.ShowItemInFolder(d.path)
			})
		}
		pressable(iconButtonSized(iconCopy, L().CommonCopyPath(), compactBox(), smallIcon())).OnClick(func() {
			c.WriteClipboard(d.path)
		})
	})
}

// docBanner 说明文件和磁盘上的不一致：被别人改过、被删掉了。
func (a *app) docBanner(d *fileDoc) {
	var msg string
	var actions func()
	switch {
	case d.conflict:
		msg = L().FilesConflictBanner()
		actions = func() {
			pressable(textButton(L().FilesKeepMine())).OnClick(func() {
				if a.autoSaveEnabled() {
					a.saveDoc(L(), d, nil)
				} else {
					d.conflict = false
				}
				a.markDirty()
			})
			pressable(accentButton(L().FilesUseDisk())).OnClick(func() {
				a.reloadDoc(d)
				a.markDirty()
			})
		}
	case d.deleted:
		msg = L().FilesDeletedBanner()
		if d.kind == docText && a.canEditDoc(d) {
			msg = L().FilesDeletedBannerSave()
		}
	default:
		return
	}

	ui.Row().Style(style.NoShrink(true), style.Margin(0, 12, 8, 12), style.Padding(8, 8, 8, 12), style.Gap(8), style.Radius(rControl), style.Background(style.Palette.Surface), style.Align(style.Center)).Children(func() {
		ui.Text(msg).Style(style.FontSize(fsSmall), style.LineHeight(1.4), style.Grow(1), style.Shrink(1))
		if actions != nil {
			actions()
		}
	})
}

func (a *app) docMessage(v *filesView, d *fileDoc, msg string) {
	ui.Column().Style(style.Grow(1), style.AlignSelf(style.Stretch), style.Align(style.Center), style.Justify(style.Center), style.Gap(12)).Children(func() {
		bodyText(msg, style.TextColor(style.Palette.TextMuted))
		// diff、日志这些不是磁盘上的文件（路径是 diff:…、log:…），没有可打开的
		if filepath.IsAbs(d.path) && (d.kind != docError || !d.deleted) {
			if a.remoteHost() {
				pressable(textButton(L().FilesOpenCopy())).Disabled(v == nil || v.transfer != nil).OnClick(func() {
					a.chooseDownload(L(), v, d.path, true)
					a.markDirty()
				})
			} else {
				pressable(textButton(L().FilesOpenWithDefaultApp())).OnClick(func() {
					mygo.Shell.OpenPath(d.path)
				})
			}
		}
	})
}

// finding 报告 docFind 的查找栏开着（Markdown 预览/Annotate）或历史会话标签的页内查找栏开着。
func (d *fileDoc) finding() bool {
	if d.hist != nil && d.hist.detail != nil && d.hist.detail.chatView != nil && d.hist.detail.chatView.findOpen {
		return true
	}
	return d.find.open && (d.mdPreview() || d.diff == nil && d.comp == nil && d.kind == docText && d.blame != nil)
}

// mdPreview 报告这个文件处于 Markdown 渲染态（实时编辑或纯预览）：搭界面和 ⌘= 调哪个字号都按它。
func (d *fileDoc) mdPreview() bool {
	return d.kind == docText && d.diff == nil && d.comp == nil && d.blame == nil && d.preview && isMarkdown(d.path)
}

// mdModeSwitch 画 Markdown 文件顶栏的三态分段切换：源码 / 预览 / 实时编辑。
func (a *app) mdModeSwitch(d *fileDoc) {
	_, p := curPalette()
	m := L()
	items := [3]struct {
		key    string
		icon   *ui.SVG
		label  string
		active bool
		apply  func()
	}{
		{"src", iconCode, m.FilesViewSource(), !d.preview, func() { d.preview = false }},
		{"prev", iconEye, m.CommonPreview(), d.preview && d.mdReadOnly, func() { d.preview, d.mdReadOnly = true, true }},
		{"live", iconPencil, m.FilesLiveEdit(), d.preview && !d.mdReadOnly, func() { d.preview, d.mdReadOnly = true, false }},
	}
	ui.Row().Key("md-mode").Style(style.Padding(2), style.Gap(2), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		for _, it := range items {
			item := it
			btn := ui.Box().Key(item.key).Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer)).
				Role(ui.RoleButton).Label(item.label).Tooltip(item.label).Checked(item.active)
			if item.active {
				btn.Style(style.Background(p.tint), style.TextColor(style.Palette.Accent), hoverColorTransition)
			} else {
				btn.Style(
					style.Background(style.Transparent),
					style.TextColor(style.Palette.TextMuted),
					style.Hover(style.Background(p.wash), style.TextColor(style.Palette.Text)),
					hoverColorTransition,
				)
			}
			btn.Children(func() { ui.Icon(item.icon).Style(style.FontSize(smallIcon())) })
			btn.OnClick(func() {
				item.apply()
				a.markDirty()
			})
		}
	})
}

// htmlPreview 报告这个文件显示成网页预览。
func (d *fileDoc) htmlPreview() bool {
	return d.kind == docText && d.diff == nil && d.comp == nil && d.blame == nil && d.preview && isHTML(d.path)
}

// svgPreview 报告这个文件显示成 SVG 图形预览。
func (d *fileDoc) svgPreview() bool {
	return d.kind == docText && d.diff == nil && d.comp == nil && d.blame == nil && d.preview && isSVG(d.path)
}

// hasPreview 报告文件有预览（Markdown、网页、SVG），打开时默认显示预览。
func hasPreview(path string) bool { return isMarkdown(path) || isHTML(path) || isSVG(path) }

func isSVG(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".svg")
}

func isHTML(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html", ".htm", ".xhtml":
		return true
	}
	return false
}

func isMarkdown(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".mdx":
		return true
	}
	return false
}

// markdownPreview 用历史页的 Markdown 渲染显示文档，只在内容变了之后重新解析。
// 版心随字号等比放宽，放大后一行的字数不变。
func (a *app) markdownPreview(w *workspace, d *fileDoc, scope ui.Element) {
	c := ui.Current()
	a.markdownPreviewWith(w, d, scope, currentTheme(c), L(), func() bool { return a.docFocusPane })
}

// markdownPreviewWith 允许调用方在 ui.DynamicOn 隔离槽中传入已跟踪的主题与语言，
// 避免无关全局 markDirty 重建只读 Markdown 预览树导致滚动条闪现、表格首帧折行跳动与选区丢失。
func (a *app) markdownPreviewWith(w *workspace, d *fileDoc, scope ui.Element, t *ui.Theme, m locales.Messages, isFocusedPane func() bool) {
	wsPath := ""
	if w != nil {
		wsPath = w.Path
	}
	a.markdownFileViewWith(d, scope, mdView{
		theme: t,
		msg:   &m,
		wiki: func(target string) {
			a.openWiki(m, w, d.path, target)
			a.markDirty()
		},
	}, isFocusedPane, func() *mdImages {
		return a.docImages(d, wsPath)
	})
}

func (a *app) markdownFileViewWith(d *fileDoc, scope ui.Element, view mdView, isFocusedPane func() bool, refreshImgs func() *mdImages) {
	c := ui.Current()
	f := &d.find
	view = a.withMDPreviewHooks(view, "", nil)
	view.find, view.size = f, a.mdSize()
	if refreshImgs != nil {
		view.imgs = refreshImgs()
	}
	box := ui.Box().Style(style.Grow(1)).Focusable().FocusRing(false)
	// 查找快捷键挂在随视图卸载释放的 box 上，既不向持久外层 scope 叠加闭包，
	// 也避免技能阅读器等场景关闭查找栏后焦点回到父级导致 ⌘F 死区。
	box.OnKey(func(k ui.KeyEvent) bool {
		if a.keyRec != nil {
			return false
		}
		switch {
		case a.keyIs("editor.find", k.Mods, k.Key):
			f.open, f.focus, f.scroll = true, true, true
			a.markDirty()
			return true
		case f.open && a.keyIs("editor.findNext", k.Mods, k.Key):
			f.step(1)
			a.markDirty()
			return true
		case f.open && a.keyIs("editor.findPrevious", k.Mods, k.Key):
			f.step(-1)
			a.markDirty()
			return true
		}
		return false
	})
	type findShortcutKey struct {
		open      bool
		focusPane bool
	}
	ui.DynamicOn(func() findShortcutKey {
		a.sigs.track()
		return findShortcutKey{open: f.open, focusPane: isFocusedPane != nil && isFocusedPane()}
	}, func(fk findShortcutKey) {
		if !fk.focusPane {
			return
		}
		a.bindShortcut("editor.find", func() {
			if !a.focusInOtherPane() {
				f.open, f.focus, f.scroll = true, true, true
			}
		})
		if !fk.open {
			return
		}
		a.bindShortcut("editor.findNext", func() {
			if !a.focusInOtherPane() {
				f.step(1)
			}
		})
		a.bindShortcut("editor.findPrevious", func() {
			if !a.focusInOtherPane() {
				f.step(-1)
			}
		})
	})

	type findSnap struct {
		open   bool
		query  string
		cur    int
		scroll bool
	}
	pageRev := ui.NewSignal(uint64(0))
	findStatusRev := ui.NewSignal(uint64(0))
	lastFind := findSnap{open: f.open, query: f.query, cur: f.cur, scroll: f.scroll}
	lastFindN := f.n
	lastLoadSeq := d.loadSeq
	lastImgs := d.mdImgs
	lastViewGen := a.viewGeneration.Load()

	// 稳定挂载在 DynamicOn 中时，局部感知查找状态变化与磁盘重载/图片缓存换代，不重建外层 ScrollView。
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		dirty := false
		if refreshImgs != nil {
			if curGen := a.viewGeneration.Load(); d.loadSeq != lastLoadSeq || d.mdImgs != lastImgs || curGen != lastViewGen || (a.remoteHost() && d.mdImgs != nil && !d.mdImgs.request.current()) {
				lastLoadSeq, lastViewGen = d.loadSeq, curGen
				view.imgs = refreshImgs()
				lastImgs = d.mdImgs
				dirty = true
			}
		}
		curFind := findSnap{open: f.open, query: f.query, cur: f.cur, scroll: f.scroll}
		if curFind.open != lastFind.open || (curFind.open && curFind != lastFind) {
			lastFind = curFind
			dirty = true
		}
		if d.ed.Buffer != nil && d.ed.Buffer.Version() != d.mdVer {
			dirty = true
		}
		if dirty {
			pageRev.Update(func(n uint64) uint64 { return n + 1 })
		}
	})

	box.Children(func() {
		ui.ScrollView().Key("md:"+d.path).Ref(&d.mdPreviewRef).Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(&d.mdScroll).Children(func() {
			ui.Row().Style(style.Padding(20, 24, 32, 24), style.Justify(style.Center)).Children(func() {
				col := ui.Column().Style(style.Grow(1), style.Shrink(1), style.MaxWidth(820*view.size/defaultEditorFontSize)).Selectable()
				colSize := col.Size()
				view.availWidth = func() float32 {
					if w := colSize.Peek().Width; w > 0 {
						d.mdColW = w
						return w
					}
					return d.mdColW
				}
				col.Children(func() {
					type mdPageKey struct {
						edVer   uint64
						pageRev uint64
					}
					ui.DynamicOn(func() mdPageKey {
						var edVer uint64
						if d.ed.Buffer != nil {
							_ = d.ed.Version()
							_ = d.bufRevSig().Get()
							edVer = d.ed.Buffer.Version()
						}
						return mdPageKey{edVer: edVer, pageRev: pageRev.Get()}
					}, func(mdPageKey) {
						if d.ed.Buffer != nil {
							if v := d.ed.Buffer.Version(); d.md == nil || v != d.mdVer {
								d.md, d.mdVer = parseMarkdownDoc(d.ed.Buffer.String()), v
							}
						}
						if refreshImgs != nil {
							view.imgs = refreshImgs()
							lastImgs = d.mdImgs
						}
						f.begin()
						view.page(d.md)
						f.end()
						lastFind = findSnap{open: f.open, query: f.query, cur: f.cur, scroll: f.scroll}
						if f.open && f.n != lastFindN {
							lastFindN = f.n
							c.Post(func() {
								findStatusRev.Update(func(n uint64) uint64 { return n + 1 })
							})
						} else if !f.open {
							lastFindN = f.n
						}
					})
				})
			})
		})
		// 显式建独立 ui.Dynamic 以隔离局部 findStatusRev 订阅，避免查找计数刷新扩散到外层文档视图。
		ui.Dynamic(func() {
			a.sigs.track()
			if ui.InWindow() {
				wc := ui.Current()
				_ = currentTheme(wc)
				_ = reduceMotion(wc)
				_ = wc.Locale()
			}
			if f.open {
				findStatusRev.Get()
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			f.bar(a, box)
		})
	})
}

// openWiki 打开 Markdown 里 [[名字]] 指向的文件：相对当前文件所在的目录，没写扩展名的补 .md，#后面的标题不管。
func (a *app) openWiki(m locales.Messages, w *workspace, from, target string) {
	if a.remoteHost() {
		a.openTargetWiki(m, w, from, target)
		return
	}
	name, _, _ := strings.Cut(target, "#")
	p := filepath.Join(filepath.Dir(from), name)
	if filepath.Ext(name) != ".md" {
		if _, err := os.Stat(p); err != nil {
			p += ".md"
		}
	}
	if _, err := os.Stat(p); err != nil {
		a.err = m.FilesWikiNotFound(target, p)
		return
	}
	if w == nil {
		a.openLocalFile(p, 0, [2]int{})
		return
	}
	a.openFile(w, p, 0, [2]int{})
}

// --- 快速打开

// quickRow 是快速打开的一条结果：文件名在前，目录在后，命中的字母铺底色。
func quickRow(m files.Match, selected, reveal bool) ui.Element {
	_, p := curPalette()
	row := ui.Row().Key(m.Path).Style(style.Height(sz(30)), style.Margin(2, 0, 0, 0), style.Padding(0, 12), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(m.Path)
	selectedBg(row, selected)
	if selected && reveal {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
	}
	base := strings.LastIndexByte(m.Path, filepath.Separator) + 1
	var nameMarks, dirMarks [][2]int
	for _, r := range posRanges(m.Pos) {
		if r[0] >= base {
			nameMarks = append(nameMarks, [2]int{r[0] - base, r[1] - base})
		} else {
			dirMarks = append(dirMarks, [2]int{r[0], min(r[1], max(base-1, 0))})
		}
	}
	mark := p.mark
	row.Children(func() {
		fileGlyph(m.Path, fsBody)
		ui.Spans(markSpans(m.Path[base:], nameMarks, ui.Span{Style: style.FontSize(fsBody)}, mark)).Style(style.SingleLine(true), style.NoShrink(true))
		if base > 0 {
			dir := m.Path[:base-1]
			ui.Spans(markSpans(dir, clampMarks(dirMarks, len(dir)), ui.Span{Style: style.Of(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))}, mark)).Style(style.SingleLine(true), style.Shrink(1))
		}
	})
	return row
}

// posRanges 把逐字节的命中位置合成连续的区间。
func posRanges(pos []int) [][2]int {
	var out [][2]int
	for _, p := range pos {
		if n := len(out); n > 0 && out[n-1][1] == p {
			out[n-1][1]++
		} else {
			out = append(out, [2]int{p, p + 1})
		}
	}
	return out
}

func clampMarks(ms [][2]int, n int) [][2]int {
	out := ms[:0:0]
	for _, m := range ms {
		if m[0] < n && m[1] > m[0] {
			out = append(out, [2]int{m[0], min(m[1], n)})
		}
	}
	return out
}
