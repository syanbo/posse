package app

import (
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/gitx"
	"posse/locales"
)

// 单个文件的历史，照 WebStorm 的"历史记录"：左边是改过这个文件的提交（作者、时间、提交信息、标签），
// 右边是选中提交里这个文件的 diff（父提交对比这个提交，根提交的旧一边是空的），默认上下合并显示。
// 不跟踪重命名：只列当前路径的提交。

// fileHistory 是文件历史里选中的提交和它的 diff，挂在 logDoc 上。
type fileHistory struct {
	read              gitRead
	loading, resolved bool
	err               string
	sel               string   // 选中的提交
	diff              *fileDoc // 选中提交里这个文件的 diff，和 diff 标签共用 loadDiff、diffView
	// 换提交时沿用的排版和忽略空白
	layout     editor.DiffLayout
	ignoreWS   bool
	listScroll *ui.ScrollState
}

func (h *fileHistory) ensureList() *ui.ScrollState {
	if h.listScroll == nil {
		h.listScroll = ui.NewScrollState()
	}
	return h.listScroll
}

func (a *app) fileHistoryView(w *workspace, v *filesView, d *fileDoc) {
	ld := d.log
	if ld.hist == nil {
		ld.hist = &fileHistory{layout: editor.DiffUnified, ignoreWS: true}
	}
	h := ld.hist
	// 还没选或者选中的提交不在列表里（筛选、刷新过）：选第一个
	if len(ld.commits) > 0 && !containsCommit(ld.commits, h.sel) {
		a.selectHistory(v, d, ld.commits[0])
	}
	ui.Row().Style(s.Grow(1), s.Align(s.Stretch)).Children(func() {
		ui.Column().Style(s.Width(460), s.NoShrink(true)).Children(func() { a.historyList(w, v, d) })
		vline()
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() { a.historyDiff(v, d) })
	})
}

func containsCommit(cs []gitx.CommitInfo, hash string) bool {
	for _, c := range cs {
		if c.Hash == hash {
			return true
		}
	}
	return false
}

// selectHistory 选中一个提交，在后台读它对这个文件的 diff。
func (a *app) selectHistory(v *filesView, d *fileDoc, ci gitx.CommitInfo) {
	h := d.log.hist
	if old := h.diff; old != nil && old.diff != nil {
		h.layout, h.ignoreWS = old.diff.state.Layout, old.diff.state.IgnoreWhitespace
		if v.remote {
			old.cancelGitContent()
		}
	}
	h.sel = ci.Hash
	parent := ""
	if len(ci.Parents) > 0 {
		parent = ci.Parents[0]
	}
	spec := diffSpec{root: d.log.root, rel: d.log.filter.Path, oldRev: parent, newRev: ci.Hash}
	df := &diffDoc{diffSpec: spec, first: true}
	df.state = editor.DiffState{Layout: h.layout, IgnoreWhitespace: h.ignoreWS, ExpandUnchanged: a.state.DiffExpandUnchanged}
	hd := &fileDoc{fileDocument: &fileDocument{path: "history:" + ci.Hash + ":" + spec.rel, started: true}, diff: df}
	if v.remote {
		a.loadTargetHistory(v, d, ci, hd)
		return
	}
	h.diff = hd
	a.loadDiff(v, h.diff)
}

// historyList 是左边的提交列表，右键菜单和日志里的一样。
func (a *app) historyList(w *workspace, v *filesView, d *fileDoc) {
	ld := d.log
	h := ld.hist
	ui.Row().Style(s.Height(sz(34)), s.NoShrink(true), s.Padding(0, 8, 0, 16), s.Gap(6), s.Align(s.Center)).Children(func() {
		fileGlyph(ld.filter.Path, fsSmall)
		ui.Text(ld.filter.Path).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1)).Tooltip(ld.filter.Path)
		ui.Spacer()
		n := L().LogCommitCount(len(ld.commits))
		if ld.more {
			n = L().LogMoreCommitCount(len(ld.commits))
		}
		ui.Text(n).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), compactBox(), smallIcon())).OnClick(func() {
			a.loadLog(v, d, false)
			a.markDirty()
		})
	})
	if ld.err != "" {
		ui.Text(ld.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.Padding(6, 16))
	}
	if len(ld.commits) == 0 {
		msg := L().LogFileEmpty()
		if ld.loading {
			msg = L().CommonLoading()
		}
		ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(12, 16))
		return
	}
	type historyRow struct {
		more   bool
		commit gitx.CommitInfo
	}
	items := make([]historyRow, 0, len(ld.commits)+1)
	for _, ci := range ld.commits {
		items = append(items, historyRow{commit: ci})
	}
	if ld.more {
		items = append(items, historyRow{more: true})
	}
	var list *ui.ListElement[historyRow, string]
	list = ui.List(items, func(it historyRow) string {
		if it.more {
			return "more"
		}
		return it.commit.Hash
	}, func(it historyRow, _ ui.ListRow) {
		if it.more {
			b := ui.Row().Key("more").Style(s.Height(sz(30)), s.Padding(0, 16), s.Gap(6), s.Align(s.Center)).Role(ui.RoleButton).Label(L().LogLoadEarlier())
			b.Children(func() {
				if ld.loading {
					hexSpinner(fsSmall, s.Palette.Accent, L().CommonLoading())
					ui.Text(L().CommonLoading()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				} else {
					ui.Text(L().LogLoadEarlier()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Accent))
				}
			})
			b.OnClick(func() {
				if !ld.loading {
					a.loadLog(v, d, true)
					a.markDirty()
				}
			})
			return
		}
		ci := it.commit
		row := ui.Row().Key(ci.Hash).Style(s.Height(sz(30)), s.Margin(2, 6, 0, 6), s.Padding(0, 8), s.Gap(8), s.Radius(rRow), s.Align(s.Center)).
			Role(ui.RoleButton).Label(ci.Subject)
		selectedBg(row, h.sel == ci.Hash)
		row.Children(func() {
			ui.Text(ci.Author).Style(s.FontSize(fsBody), s.SingleLine(true), s.Width(sz(84)), s.NoShrink(true)).Tooltip(ci.Author + " <" + ci.Email + ">")
			ui.Text(L().AppDigitsDateTime(ci.Time.Local().Format("2006/1/2"), ci.Time.Local())).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
			ui.Text(ci.Subject).Style(s.FontSize(fsBody), s.SingleLine(true), s.Shrink(1), s.Grow(1))
			for _, r := range refNames(ci.Refs) {
				if strings.Contains(ci.Refs, "tag: "+r.name) {
					ui.Row().Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
						ui.Icon(iconTag).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
						ui.Text(r.name).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
					})
				}
			}
		})
		row.OnClick(func() {
			if h.sel != ci.Hash {
				a.selectHistory(v, d, ci)
				a.markDirty()
			}
			// 行是按钮、不拿焦点；焦点给列表，↑↓ 才能接着换
			list.Focus()
		})
		contextMenu(row, func(m *popMenu) { a.commitMenu(m, w, v, d, ci) })
	}).EstimatedRowHeight(sz(32)).NearEnd(12).EndReached(func(int) {
		if ld.more && !ld.loading {
			a.loadLog(v, d, true)
			a.markDirty()
		}
	}).Style(s.Grow(1))
	list.Focusable()
	list.TrackScroll(h.ensureList())
	// ↑↓ 换选中的提交，右边跟着换成它的 diff
	stepCommit := func(delta int) {
		cur := slices.IndexFunc(ld.commits, func(x gitx.CommitInfo) bool { return x.Hash == h.sel })
		j := cur + delta
		if delta < 0 {
			j = max(cur+delta, 0)
		}
		if j >= 0 && j < len(ld.commits) && j != cur {
			a.selectHistory(v, d, ld.commits[j])
			list.ScrollTo(j, 0)
			a.markDirty()
		}
	}
	list.OnShortcut(0, ui.KeyDown, func() { stepCommit(1) })
	list.OnShortcut(0, ui.KeyUp, func() { stepCommit(-1) })
}

// historyDiff 是右边选中提交的 diff：上一处 / 下一处、排版、差异数，两个版本和路径，下面是 diff。
func (a *app) historyDiff(v *filesView, d *fileDoc) {
	h := d.log.hist
	if h.err != "" {
		ui.Text(h.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger), s.Padding(6, 16))
		if !h.loading {
			pressable(textButton(L().CommonRefresh())).OnClick(func() {
				a.retryTargetHistory(v, d)
				a.markDirty()
			})
		}
	}
	if h.loading {
		ui.Text(L().CommonLoading()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(6, 16))
	}
	hd := h.diff
	if hd == nil {
		return
	}
	df := hd.diff
	ui.Row().Style(s.Height(sz(34)), s.NoShrink(true), s.Padding(0, 12, 0, 6), s.Gap(4), s.Align(s.Center)).Children(func() {
		if v.remote && df.retry && !df.loading {
			pressable(iconButtonSized(iconRefresh, L().CommonRefresh(), buttonBox(), iconSize)).OnClick(func() {
				a.loadDiff(v, hd)
				a.markDirty()
			})
		}
		pressable(iconButtonSized(iconArrowUp, L().GitPreviousDifference(), buttonBox(), iconSize)).OnClick(func() {
			stepHunk(L(), df, -1)
			a.markDirty()
		})
		pressable(iconButtonSized(iconArrowDown, L().GitNextDifference(), buttonBox(), iconSize)).OnClick(func() {
			stepHunk(L(), df, 1)
			a.markDirty()
		})
		if hd.kind == docDiff {
			vline().Style(s.Height(smallIcon()), s.Margin(0, 2))
			a.diffCollapseToggle(hd)
			split := df.state.Layout == editor.DiffSplit
			toggleChip(L().GitSideBySide(), "", split).OnClick(func() {
				if df.state.Layout == editor.DiffSplit {
					df.state.Layout = editor.DiffUnified
				} else {
					df.state.Layout = editor.DiffSplit
				}
				a.markDirty()
			})
			toggleChip(L().GitIgnoreWhitespace(), "", df.state.IgnoreWhitespace).OnClick(func() {
				a.toggleIgnoreSpace(hd)
				a.markDirty()
			})
		}
		ui.Spacer()
		if hd.kind == docDiff {
			msg := L().GitNoDifferences()
			if n := len(df.state.Hunks()); n > 0 {
				msg = L().GitDifferenceCount(n)
			}
			ui.Text(msg).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
		}
	})
	// 两个版本：父提交（没有就是"新增"）和这个提交，后面是路径
	ui.Row().Style(s.NoShrink(true), s.Padding(0, 16, 6, 16), s.Gap(8), s.Align(s.Center)).Children(func() {
		old := L().GitAdded()
		if df.oldRev != "" {
			old = shortRev(L(), df.oldRev)
		}
		ui.Text(old+" → "+shortRev(L(), df.newRev)).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.NoShrink(true)).Selectable()
		ui.Text(df.rel).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
	})
	ui.Column().Style(s.Grow(1)).Children(func() {
		switch hd.kind {
		case docDiff:
			a.diffView(v, hd)
		case docImageDiff:
			imageDiffView(hd)
		case docBinary:
			a.docMessage(v, hd, L().GitBinaryDiff())
		case docError:
			a.docMessage(v, hd, hd.err)
		case docTooLarge:
			a.tooLargeDiffView(v, hd)
		default:
			ui.Text(diffLoadingText(L(), df)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(16, 16))
		}
		diffHint(df)
	})
}

// stepHunk 在 diff 里跳到上一处 / 下一处改动；到头了提示一下。
func stepHunk(m locales.Messages, df *diffDoc, dir int) {
	hunks := df.state.Hunks()
	next := df.hunk + dir
	if next < 0 || next >= len(hunks) {
		msg := m.GitLastDifference()
		if dir < 0 {
			msg = m.GitFirstDifference()
		}
		df.hint, df.hintAt = msg, time.Now()
		return
	}
	df.hunk = next
	df.state.GoToHunk(next)
	df.state.Current = next + 1
}
