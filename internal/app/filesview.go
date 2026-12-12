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
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(rows) == 0 {
		msg := L().FilesEmptyFolder()
		if !v.tree.Loaded(v.root) {
			msg = L().CommonLoading()
		}
		ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 16))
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
	if v.reveal != "" {
		curPath = v.reveal
		if v.revealScroll {
			if i := slices.IndexFunc(rows, func(r files.Row) bool { return r.Path == v.reveal }); i >= 0 {
				v.treeList.ScrollTo(i, style.Center)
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
	v.treeList.Key = func(i int) any { return rows[i].Path }
	// 外面包一层能聚焦的：点过文件树后焦点在它上面，⇧⌘F 凭此判断是在文件树上按的
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false).Ref(&v.treeRef).Children(func() {
		// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
		ui.List(&v.treeList, len(rows), func(i int) {
			r := rows[i]
			ignored := v.list.Ignored(r.Path, r.Dir)
			row := fileTreeRow(r, v.tree.Expanded(r.Path), r.Path == curPath, func(name ui.Element) {
				if mark, ok := marks[r.Path]; ok && !ignored {
					// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
					name.TextColor(letterColor(mark))
					if !r.Dir {
						name.Tooltip(gitStatusText(L(), mark))
					}
				}
				if ignored {
					// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
					name.TextColor(style.Palette.TextMuted)
				}
				if modified[r.Path] {
					dot(style.Palette.Accent).Tooltip(L().FilesUnsavedTip())
				}
			})
			if ignored {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				row.Style(ui.LiveOpacity(0.7))
			}
			// TODO(mygo 1.0): this handler changes v.reveal, v.treeSel, v.treeSelDir, v.treeSelCur, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			row.OnClick(func() {
				v.reveal = ""
				// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
				switch {
				case r.Dir:
					a.toggleDir(v, r.Path)
				case row.DoubleClicked():
					a.openFile(w, r.Path, 0, [2]int{})
				default:
					a.previewFile(w, r.Path)
				}
				// 点文件会换当前文件，选中行记在换过之后，免得马上被当成"当前文件换了"
				v.treeSel, v.treeSelDir, v.treeSelCur = r.Path, r.Dir, v.cur
			})
			a.pathMenu(row, w, v, r.Path, r.Dir)
			if !a.remoteHost() {
				a.dragPath(row, r.Path)
			}
		}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
	})
}

// fileTreeRow 统一项目和技能文件树的缩进、箭头、图标和选中底色。
func fileTreeRow(r files.Row, expanded, selected bool, decorate func(ui.Element)) ui.Element {
	c := ui.Current()
	t := c.Theme()
	// TODO(mygo 1.0): .Padding(6 + float32(r.Depth)*treeIndent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key(r.Path).Style(style.Height(sz(24)), style.Margin(2, 6, 0, 6), style.Padding(0, 8, 0, 6+float32(r.Depth)*treeIndent), style.Gap(6), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(r.Name)
	selectedBg(row, selected)
	row.Children(func() {
		if r.Dir {
			turn := float32(0)
			if expanded {
				turn = 90
			}
			// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true)).Rotate(turn)
			icon, color := dirIcon(t, r.Name)
			if r.Link != "" {
				icon, color = iconFolderLink, style.Palette.Accent
			}
			// TODO(mygo 1.0): .TextColor(color) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(icon).Style(style.FontSize(iconSize), style.TextColor(color), style.NoShrink(true))
		} else {
			ui.Box().Style(style.Width(12), style.NoShrink(true))
			if r.Link != "" {
				ui.Icon(iconFileLink).Style(style.FontSize(iconSize), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			} else {
				fileGlyph(r.Name, iconSize)
			}
		}
		name := ui.Text(r.Name).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1), style.Grow(1))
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
	c := ui.Current()
	contextMenu(e, func(m *popMenu) {
		if m.Item(L().CommonCopyPath()).Chosen() {
			c.WriteClipboard(path)
		}
		if rel, ok := relInside(v.root, path); ok && m.Item(L().FilesCopyRelativePath()).Chosen() {
			c.WriteClipboard(rel)
		}
		m.Separator()
		if !a.remoteHost() && m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			mygo.Shell.ShowItemInFolder(path)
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
	body := m.FilesTrashBody()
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

// scopeChip 是检索限定的目录：文件夹图标、目录名和 ×，点了返回 true（回到整个工作区）。
func scopeChip(dir string) bool {
	c := ui.Current()
	t := c.Theme()
	// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	chip := ui.Row().Key("search-scope").Style(style.Height(sz(22)), style.Padding(0, 2, 0, 6), style.Gap(2), style.Radius(rRow), style.Background(colors(t).tint), style.Align(style.Center), style.Shrink(1), style.MinWidth(0))
	clicked := false
	chip.Children(func() {
		ui.Icon(iconFolder).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		ui.Text(L().FilesSearchScope(dir)).Style(style.FontSize(fsSmall), style.SingleLine(true), style.Shrink(1), style.Margin(0, 0, 2*cjkLift, 0))
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		clicked = iconButtonSized(iconClose, L().FilesSearchScopeClear(), miniBox(), fsSmall).Style(style.NoShrink(true)).Clicked()
	})
	chip.Tooltip(dir)
	return clicked
}

// searchView 是文件页：顶上检索框，框里有字时列检索结果，没字时是文件树。
func (a *app) searchView(w *workspace, v *filesView) {
	c := ui.Current()
	t := c.Theme()
	s := &v.search
	filtered := s.query.Include != "" || s.query.Exclude != ""
	ui.Column().Style(style.Padding(0, 12, 8, 12), style.Gap(6), style.NoShrink(true)).Children(func() {
		// 大小写、正则、筛选常驻在框里的右端（照 WebStorm），输入前就能设，也不多占一行
		in, cleared := searchField(&s.query.Text, L().FilesSearchPlaceholder(), func() {
			if toggleChipPad("Aa", L().FilesMatchCase(), s.query.MatchCase, 5) {
				s.query.MatchCase = !s.query.MatchCase
				a.startSearch(v, 0)
			}
			if toggleChipPad(".*", L().FilesRegex(), s.query.Regex, 5) {
				s.query.Regex = !s.query.Regex
				a.startSearch(v, 0)
			}
			if toggleIconButtonSized("search-filter", iconFilter, L().FilesFilterTip(), s.showFilter || filtered, sz(22), smallIcon(), rSmall) {
				s.showFilter = !s.showFilter
			}
		})
		if s.focus {
			in.Focus()
			s.focus = false
		}
		switch {
		case cleared:
			a.startSearch(v, 0)
		case s.query.Text != "" && in.Shortcut(0, ui.KeyEscape):
			a.clearSearch(v)
		case in.Changed():
			// 清空了马上回到文件树，不等防抖
			delay := 200 * time.Millisecond
			if !s.active() {
				delay = 0
			}
			a.startSearch(v, delay)
		case in.Submitted():
			a.startSearch(v, 0)
		}
		// 限定了目录时框下面一行是范围
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if s.query.Dir != "" {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				if scopeChip(filepath.ToSlash(s.query.Dir)) {
					s.query.Dir = ""
					a.startSearch(v, 0)
				}
			})
		}
		if s.showFilter {
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			if fieldInput(&s.query.Include, L().FilesIncludePlaceholder()).Changed() {
				a.startSearch(v, 300*time.Millisecond)
			}
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			if fieldInput(&s.query.Exclude, L().FilesExcludePlaceholder()).Changed() {
				a.startSearch(v, 300*time.Millisecond)
			}
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if msg := searchStatus(L(), s); msg != "" {
			color := style.Palette.TextMuted
			if s.err != "" {
				color = style.Palette.Danger
			}
			ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(color), style.LineHeight(1.4), style.Padding(2, 2, 0, 2))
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
	s.list.Key = func(i int) any { return [2]any{rows[i].hit, rows[i].header} }
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	ui.List(&s.list, len(rows), func(i int) {
		r := rows[i]
		h := hits[r.hit]
		abs := filepath.Join(v.root, h.Path)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if r.header {
			row := ui.Row().Style(style.Padding(8, 12, 4, 16), style.Gap(6), style.Align(style.Center))
			row.Children(func() {
				fileGlyph(h.Path, iconSize)
				ui.Text(filepath.Base(h.Path)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
				if dir := filepath.Dir(h.Path); dir != "." {
					ui.Text(dir).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
				}
				ui.Spacer()
				ui.Text(fmt.Sprint(r.count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			})
			a.pathMenu(row, w, v, abs, false)
			return
		}
		row := ui.Row().Key(i).Style(style.Margin(2, 6, 0, 6), style.Padding(4, 8, 4, 8), style.Gap(8), style.Radius(rRow), style.Align(style.Start)).Role(ui.RoleButton)
		selectedBg(row, false)
		text, spans := trimHit(h)
		row.Children(func() {
			ui.Text(fmt.Sprint(h.Line+1)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.Width(sz(30)), style.NoShrink(true), style.TextAlign(style.End))
			ui.Spans(markSpans(text, spans, ui.Span{Style: style.Of(style.Font(monoFont), style.FontSize(fsSmall))}, colors(t).mark)).Style(style.SingleLine(true), style.Shrink(1))
		})
		row.OnClick(func() {
			var span [2]int
			if len(h.Spans) > 0 {
				span = h.Spans[0]
			}
			a.openFile(w, abs, h.Line+1, span)
		})
	}).Style(style.Grow(1), style.Padding(0, 0, 8, 0))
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

// toggleChip 是检索选项的小开关，开着时垫强调色淡底；返回这一帧是否被点了。
func toggleChip(label, tip string, on bool) bool {
	return toggleChipPad(label, tip, on, 8)
}

// toggleChipPad 是 toggleChip，两侧留白自定（放进输入框里的收窄些）。
func toggleChipPad(label, tip string, on bool, pad float32) bool {
	c := ui.Current()
	t := c.Theme()
	b := ui.Box().Key("chip-"+label).Style(style.Height(sz(22)), style.Padding(0, pad), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleButton).Label(tip).Tooltip(tip).Checked(on)
	bg, fg := style.Transparent, style.Palette.TextMuted
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case on:
		bg, fg = colors(t).tint, style.Palette.Accent
	case b.Hovered():
		bg, fg = style.Palette.SurfaceHover, style.Palette.Text
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() { ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(fg)) })
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	return b.Clicked()
}

// --- 打开的文件

// docArea 画一格里打开的文件 d。文件树、检索和改动在右边的文件栏里。
func (a *app) docArea(w *workspace, v *filesView, d *fileDoc, scope ui.Element) {
	c := ui.Current()
	d.ed.ReadOnly = !a.canEditDoc(d)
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
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if d.kind == docLoading && d.diff == nil {
		ui.Text(L().CommonLoading()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(16, 16))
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
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if d.diff != nil {
		if v.remote && d.diff.worktreeBase != nil {
			d.diff.drawn = true
			if !d.diff.loaded && !d.diff.loading && d.diff.compareErr == "" && a.targetGitReady() {
				a.loadTargetDiff(v, d)
			}
		}
		a.diffBar(w, v, d)
		if d.diff.compareErr != "" && d.diff.loaded {
			ui.Text(d.diff.compareErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger), style.Padding(6, 16))
		}
		switch d.kind {
		case docLoading:
			ui.Text(diffLoadingText(L(), d.diff)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(16, 16))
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
	// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
		d.ed.Font, d.ed.LineHeight, d.ed.BoldWeight = a.editorFont(), a.state.EditorLineHeight, a.editorBoldWeight()
		d.ed.Theme = editorTheme(c.Theme().Dark)
		d.ed.Bindings = a.editorBindings()
		d.ed.OnChangeClick = func(i int, _ float32) { d.change = &changePop{index: i} }
		// 界面语言在这一帧里取好：回调是按键时才调的，那时 c 已经不在构建里，取到的是英文
		m := L()
		d.ed.OnDefinition = func(off int) { a.goToDefinition(m, w, v, d, off) }
		d.ed.LinkAt = func(off int) (int, int) { return linkRange(d, off) }
		// 包一层：改动卡片按行的位置浮在编辑器上面
		ui.Box().Style(style.Grow(1)).Children(func() {
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			el := editor.View(c.Key("ed:"+d.path), &d.ed).Ref(&d.edRef).Fill()
			// 分栏时只有焦点格自动拿焦点：别的格的编辑器一出现就拿走焦点，焦点格会跟着换过去
			if a.docFocusPane {
				el.AutoFocus()
			}
			if d.focus {
				el.Focus()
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
		if d.gotoLine > 0 {
			// 编辑器第一帧还没有尺寸，跳行要等它排过版
			if d.shown < 2 {
				// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
				c.AnimationFrame()
			} else {
				gotoLine(d)
			}
		}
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
	c := ui.Current()
	t := c.Theme()
	ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Gap(12)).Children(func() {
		tile(iconFile, 48, colors(t).tint, style.Palette.Accent)
		titleText(L().FilesEmptyTitle(), fsTitle)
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
	c := ui.Current()
	row := ui.Row().Style(style.Height(sz(28)), style.Padding(0, 4, 0, 8), style.Gap(6), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center)).Role(ui.RoleButton).Label(label)
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	switch {
	case active:
		bg = style.Palette.SurfacePressed
	case row.Hovered():
		bg = colors(c.Theme()).wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	return row.Background(row.AnimateColor("bg", bg, hover))
}

func (a *app) documentTab(d *fileDoc, detail, tip string, active bool) (ui.Element, bool) {
	c := ui.Current()
	t := c.Theme()
	row := documentTabRow(d.name(L()), active).Tooltip(tip)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered, closeClicked := row.Hovered(), false
	modified := d.isModified()
	row.Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.hist != nil {
			agentTile(d.hist.currentSession().Agent, smallIcon())
		} else {
			svg, color := docIcon(t, d)
			// TODO(mygo 1.0): .TextColor(color) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(svg).Style(style.FontSize(smallIcon()), style.TextColor(color), style.NoShrink(true))
		}
		name := ui.Text(d.name(L())).Style(style.FontSize(fsSmall), style.SingleLine(true), style.MaxWidth(180))
		tabText(name, active)
		if d.isPreview() {
			// TODO(mygo 1.0): .Italic is an attribute now: put s.Italic(true) in the element's Style, given a signal or a function of the state
			name.Italic()
		}
		if d.deleted {
			// TODO(mygo 1.0): .Strikethrough is an attribute now: put s.Strikethrough(true) in the element's Style, given a signal or a function of the state
			name.Strikethrough()
		}
		if detail != "" {
			ui.Text(detail).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MaxWidth(100))
		}
		// 未保存时显示圆点，指上去换成关闭按钮，和常见编辑器一样
		btn := ui.Box().Key("close").Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Role(ui.RoleButton).Label(L().FilesCloseFile()).Tooltip(a.withKey(L().CommonClose(), "closeTab"))
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if btn.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			btn.Background(style.Palette.SurfacePressed)
		}
		btn.Children(func() {
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch {
			case modified && !hovered:
				dot(style.Palette.Accent)
			case active || hovered:
				ui.Icon(iconClose).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			}
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if (active || hovered) && btn.Clicked() {
			closeClicked = true
		}
	})
	return row, closeClicked
}

// docTab 是第 i 格标签栏里的一个文件，样子和终端标签一样；active 是这格选中的，focused 表示这格是焦点格。
func (a *app) docTab(w *workspace, v *filesView, d *fileDoc, detail string, i int, active, focused bool) {
	tip := shortPath(d.path)
	if d.web != nil {
		tip = d.web.url
	} else if d.hist != nil {
		tip = d.hist.tooltip()
	}
	// TODO(mygo 1.0): documentTab no longer takes a context: give the key to the element it makes with .Key
	row, closed := a.documentTab(d, detail, tip, active)
	a.revealTab(row, i, docKey(d), active)
	if active && focused && a.splitShown() {
		tabMark(row)
	}
	if closed {
		a.closeDoc(v, d)
	}
	// 双击预览标签让它常驻
	if d.transient && row.DoubleClicked() {
		d.transient = false
	}
	if row.MiddleClicked() {
		a.closeDoc(v, d)
	}
	contextMenu(row, func(m *popMenu) { a.docTabMenu(m, v, d) })
	a.reorderableTab(row, w, docKey(d), i)
	if row.Clicked() && !(active && focused) {
		prev := a.currentKey(w)
		if i == a.parkedPreviewCol(w) {
			a.clearParkedPreview()
		}
		a.selectKey(w, docKey(d), true)
		a.rememberTabReturn(w, docKey(d), prev)
	}
}

// docTabMenu 是文件标签的右键菜单（照 Orca）：关闭这个、其他的、右边的、全部文件，复制路径和在访达中显示。
// 有未保存的文件时先问一次。
func (a *app) docTabMenu(m *popMenu, v *filesView, d *fileDoc) {
	c := ui.Current()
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
	if m.Item(L().CommonCopyPath()).Chosen() {
		c.WriteClipboard(d.path)
	}
	// 别的工作区里的文件只给绝对路径：相对这里的 ../.. 路径贴给 agent 只会让它找错
	if rel, ok := relInside(v.root, d.path); ok && m.Item(L().FilesCopyRelativePath()).Chosen() {
		c.WriteClipboard(rel)
	}
	if !a.remoteHost() && m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
		mygo.Shell.ShowItemInFolder(d.path)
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
	ui.Row().Style(style.Height(sz(30)), style.NoShrink(true), style.Padding(0, 8, 0, 16), style.Gap(4), style.Align(style.Center)).Children(func() {
		ui.Text(rel).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1)).Selectable()
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.readOnly {
			ui.Text(L().FilesReadOnly()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Palette.Surface), style.NoShrink(true)).
				Tooltip(L().FilesReadOnlyTip(files.ReadOnlySize >> 20))
		}
		ui.Spacer()
		if d.kind == docImage {
			a.imageBar(d)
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
				if starIconButton("html-star", starred, tip) {
					a.toggleLocalHTMLStar(d.path, htmlDocTitle(d), w)
				}
			}
			if isMarkdown(d.path) && a.canEditDoc(d) {
				a.mdModeSwitch(d)
			} else {
				// HTML 与只读 Markdown 保留预览与源码两态切换
				icon, label := iconEye, L().CommonPreview()
				if d.preview {
					icon, label = iconCode, L().FilesViewSource()
				}
				// TODO(mygo 1.0): this handler changes d.preview, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(iconButtonSized(icon, label, compactBox(), smallIcon())).OnClick(func() {
					d.preview = !d.preview
				})
			}
		}
		if d.kind == docText && a.canEditDoc(d) && d.blame == nil && isJSON(d.path) {
			pressable(iconButtonSized(iconBraces, a.withKey(L().FilesFormatJSON(), "formatJSON"), compactBox(), smallIcon())).OnClick(func() {
				a.formatJSON(L(), d)
			})
		}
		if d.kind == docText && a.canEditDoc(d) && d.needsSave() {
			pressable(iconButtonSized(iconSave, a.withKey(L().CommonSave(), "save"), compactBox(), smallIcon())).Disabled(d.save != nil && d.save.busy).OnClick(func() {
				a.saveDoc(L(), d, nil)
			})
		}
		if g, rel := v.relIn(d.path); d.kind == docText && g != nil {
			pressable(iconButtonSized(iconHistory, L().FilesFileHistory(), compactBox(), smallIcon())).OnClick(func() {
				a.openLogIn(w, g, "", rel)
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if d.blame != nil {
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if v.remote && pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), compactBox(), smallIcon())).Disabled(d.blame.loading).Clicked() {
					a.loadTargetBlame(v, d)
				}
				pressable(textButton(L().FilesCloseAnnotate())).OnClick(func() {
					d.closeBlame()
				})
			} else if pressable(iconButtonSized(iconBlame, L().FilesAnnotateTip(), compactBox(), smallIcon())).Clicked() {
				a.openBlame(L(), w, v, d.path)
			}
			if e := g.entry(d.path); e != nil && !e.Conflict && a.pathsControls() {
				pressable(iconButtonSized(iconRollback, L().FilesRollbackFile(), compactBox(), smallIcon())).OnClick(func() {
					a.rollbackDoc(v, d)
				})
			}
		}
		if revealable(v, d) {
			pressable(iconButtonSized(iconLocate, a.withKey(L().FilesRevealInTree(), "revealFile"), compactBox(), smallIcon())).OnClick(func() {
				a.revealCurrent(w)
			})
		}
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if !a.remoteHost() && pressable(iconButtonSized(iconFolder, L().CommonRevealInFinder(), compactBox(), smallIcon())).Clicked() {
			mygo.Shell.ShowItemInFolder(d.path)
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
			// TODO(mygo 1.0): this handler changes d.conflict, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			pressable(textButton(L().FilesKeepMine())).OnClick(func() {
				d.conflict = false
			})
			pressable(accentButton(L().FilesUseDisk())).OnClick(func() {
				a.reloadDoc(d)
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
		ui.Text(msg).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
		// diff、日志这些不是磁盘上的文件（路径是 diff:…、log:…），没有可打开的
		if filepath.IsAbs(d.path) && (d.kind != docError || !d.deleted) {
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if a.remoteHost() {
				pressable(textButton(L().FilesOpenCopy())).Disabled(v == nil || v.transfer != nil).OnClick(func() {
					a.chooseDownload(L(), v, d.path, true)
				})
			} else if pressable(textButton(L().FilesOpenWithDefaultApp())).Clicked() {
				mygo.Shell.OpenPath(d.path)
			}
		}
	})
}

// finding 报告 docFind 的查找栏开着、正显示在 Markdown 预览或 Annotate 上。
func (d *fileDoc) finding() bool {
	return d.find.open && (d.mdPreview() || d.diff == nil && d.comp == nil && d.kind == docText && d.blame != nil)
}

// mdPreview 报告这个文件处于 Markdown 渲染态（实时编辑或纯预览）：搭界面和 ⌘= 调哪个字号都按它。
func (d *fileDoc) mdPreview() bool {
	return d.kind == docText && d.diff == nil && d.comp == nil && d.blame == nil && d.preview && isMarkdown(d.path)
}

// mdModeSwitch 画 Markdown 文件顶栏的三态分段切换：源码 / 预览 / 实时编辑。
func (a *app) mdModeSwitch(d *fileDoc) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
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
	// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key("md-mode").Style(style.Padding(2), style.Gap(2), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for _, it := range items {
			btn := ui.Box().Key(it.key).Style(style.Width(miniBox()), style.Height(miniBox()), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
				Role(ui.RoleButton).Label(it.label).Tooltip(it.label).Checked(it.active)
			bg, fg := style.Transparent, style.Palette.TextMuted
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			switch {
			case it.active:
				bg, fg = p.tint, style.Palette.Accent
			case btn.Hovered():
				bg, fg = p.wash, style.Palette.Text
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
			btn.Background(btn.AnimateColor("bg", bg, hover))
			btn.Children(func() { ui.Icon(it.icon).Style(style.FontSize(smallIcon()), style.TextColor(fg)) })
			btn.OnClick(func() {
				it.apply()
			})
		}
	})
}

// htmlPreview 报告这个文件显示成网页预览。
func (d *fileDoc) htmlPreview() bool {
	return d.kind == docText && d.diff == nil && d.comp == nil && d.blame == nil && d.preview && isHTML(d.path)
}

// hasPreview 报告文件有预览（Markdown、网页），打开时默认显示预览。
func hasPreview(path string) bool { return isMarkdown(path) || isHTML(path) }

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
	m := L()
	wsPath := ""
	if w != nil {
		wsPath = w.Path
	}
	a.markdownFileView(d, scope, mdView{
		imgs: a.docImages(d, wsPath),
		wiki: func(target string) { a.openWiki(m, w, d.path, target) },
	})
}

func (a *app) markdownFileView(d *fileDoc, scope ui.Element, view mdView) {
	if v := d.ed.Buffer.Version(); d.md == nil || v != d.mdVer {
		d.md, d.mdVer = parseMarkdownDoc(d.ed.Buffer.String()), v
	}
	f := &d.find
	f.shortcuts(a, scope)
	view.find, view.size = f, a.mdSize()
	ui.Box().Style(style.Grow(1)).Children(func() {
		f.begin()
		ui.ScrollView().Key("md:"+d.path).Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(&d.mdScroll).Children(func() {
			ui.Row().Style(style.Padding(20, 24, 32, 24), style.Justify(style.Center)).Children(func() {
				// TODO(mygo 1.0): .MaxWidth(820 * view.size / defaultEditorFontSize) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MaxWidth(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MaxWidth(820*view.size/defaultEditorFontSize)).Selectable().Children(func() { view.page(d.md) })
			})
		})
		f.end()
		f.bar(a, scope)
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

// quickRow 是快速打开的一条结果：文件名在前，目录在后，命中的字母铺底色。返回是否被点了。
func quickRow(m files.Match, selected, reveal bool) bool {
	c := ui.Current()
	t := c.Theme()
	row := ui.Row().Key(m.Path).Style(style.Height(sz(30)), style.Margin(2, 0, 0, 0), style.Padding(0, 12), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Label(m.Path)
	selectedBg(row, selected)
	if selected && reveal {
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		row.ScrollIntoView()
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
	mark := colors(t).mark
	row.Children(func() {
		fileGlyph(m.Path, fsBody)
		ui.Spans(markSpans(m.Path[base:], nameMarks, ui.Span{Style: style.FontSize(fsBody)}, mark)).Style(style.SingleLine(true), style.NoShrink(true))
		if base > 0 {
			dir := m.Path[:base-1]
			ui.Spans(markSpans(dir, clampMarks(dirMarks, len(dir)), ui.Span{Style: style.Of(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))}, mark)).Style(style.SingleLine(true), style.Shrink(1))
		}
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
	return row.Clicked()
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
