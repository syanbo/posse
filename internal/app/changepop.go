package app

import (
	"context"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/gitx"
)

// changePop 是编辑器行号旁改动标记（相对 HEAD）点开的卡片，照 WebStorm 的 gutter 弹窗排成一行：
// 上一处 / 下一处、回滚这一处、看这个文件的 diff、复制改之前的内容、只提交这一处，下面是改之前的内容。
// 回滚改的是编辑器里的内容，和 ⌥⌘Z 一样可以撤销，保存后才写回磁盘。
type changePop struct {
	index   int
	message string // "提交此更改"的提交信息
	opened  bool   // 已经画过一帧：打开它的那次点击在卡片外面（色条上），不能当成点外面关掉
}

// changePopMax 是卡片里最多显示几行改之前的内容。
const changePopMax = 14

func (a *app) changePopup(w *workspace, v *filesView, d *fileDoc) {
	c := ui.Current()
	cp := d.change
	if cp == nil {
		return
	}
	chs := d.ed.Changes()
	if cp.index < 0 || cp.index >= len(chs) {
		d.change = nil
		return
	}
	ch := chs[cp.index]
	// 卡片贴在这一处最后一行下面；只删了行的地方贴在删除位置那一行下面。随编辑器滚动
	last := ch.NewStart
	if ch.NewEnd > ch.NewStart {
		last = ch.NewEnd - 1
	}
	t := c.Theme()
	// TODO(mygo 1.0): .Top(d.ed.LineBottom(last) + 2) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Top(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	panel := floating(ui.Column().Key("change-pop").Style(s.Position(s.Absolute), s.Top(d.ed.LineBottom(last)+2), s.Left(36), s.Width(560), s.Padding(6), s.Gap(6)))
	panel.Children(func() {
		ui.Row().Style(s.Gap(2), s.Align(s.Center)).Children(func() {
			step := func(i int) {
				if i < 0 || i >= len(chs) {
					return
				}
				cp.index = i
				d.ed.ScrollTo(chs[i].NewStart)
			}
			pressable(iconButtonSized(iconArrowUp, L().GitPreviousChange(), compactBox(), smallIcon())).OnClick(func() {
				step(cp.index - 1)
			})
			pressable(iconButtonSized(iconArrowDown, L().GitNextChange(), compactBox(), smallIcon())).OnClick(func() {
				step(cp.index + 1)
			})
			ui.Text(L().GitChangePosition(cp.index+1, len(chs))).Style(s.FontSize(fsSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted), s.Padding(0, 6), s.NoShrink(true))
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if !d.ed.ReadOnly && pressable(iconButtonSized(iconRollback, a.withKey(L().GitRollbackHunk(), "editor.revertHunk"), compactBox(), smallIcon())).Clicked() {
				d.ed.RevertChange(cp.index)
				d.change = nil
			}
			g, rel := v.relIn(d.path)
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if g != nil && pressable(iconButtonSized(iconDiff, L().GitShowDiff(), compactBox(), smallIcon())).Clicked() {
				d.change = nil
				a.openDiff(w, diffSpec{root: g.repo, rel: rel, oldRev: "HEAD"}, nil, true)
			}
			copyOld := pressable(iconButtonSized(iconCopy, L().GitCopyBefore(), compactBox(), smallIcon()))
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if ch.Old == "" {
				copyOld.Disabled(true)
			} else if copyOld.Clicked() {
				c.WriteClipboard(ch.Old)
				d.change = nil
			}
			if rel != "" && a.pathsControls() && a.request().mayWrite() {
				a.commitChangeInput(v, d, cp, rel, ch)
			}
			// TODO(mygo 1.0): this handler changes d.change, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			pressable(iconButtonSized(iconClose, L().GitCloseEscape(), compactBox(), smallIcon())).OnClick(func() {
				d.change = nil
			})
		})
		// 改之前的内容：删掉或改掉的行，淡红底；只新增了行时说明一句
		box := ui.Column().Style(s.Radius(rControl), s.Background(soft(t, s.Palette.Danger)), s.Padding(6, 12))
		box.Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ch.Old == "" {
				ui.Text(L().GitAddedLines(ch.NewEnd-ch.NewStart)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				return
			}
			lines := strings.Split(ch.Old, "\n")
			more := 0
			if len(lines) > changePopMax {
				more, lines = len(lines)-changePopMax, lines[:changePopMax]
			}
			// TODO(mygo 1.0): .FontSize(a.editorSize) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Font(fontStack(a.editorFamily, editorFontFamily)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Font(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(strings.Join(lines, "\n")).Style(s.FontSize(a.editorSize), s.Font(fontStack(a.editorFamily, editorFontFamily)), s.LineHeight(1.45)).Selectable()
			if more > 0 {
				ui.Text(L().GitMoreLines(more)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(4, 0, 0, 0))
			}
		})
	})
	// 焦点还在编辑器里，Esc 在窗口这一级接（卡片开着时才注册，不抢编辑器平时的 Esc）
	// TODO(mygo 1.0): PressedOutside() is gone: run the code in .OnPressOutside(func() { … })
	outside := panel.PressedOutside() && cp.opened
	cp.opened = true
	// TODO(mygo 1.0): c.Shortcut is gone: use ui.Shortcut(mods, key, func() { … })
	if outside || c.Shortcut(0, ui.KeyEscape) {
		d.change = nil
	}
}

// commitChangeInput 是卡片里的"提交此更改"：写好提交信息回车，只把这一处提交上去，文件里别的改动不动。
// 提交的是编辑器里这一处的内容，所以有没保存的改动时先保存；合并、rebase 进行中不做。
func (a *app) commitChangeInput(v *filesView, d *fileDoc, cp *changePop, rel string, ch editor.BaseChange) {
	if !a.pathsControls() {
		return
	}
	g := v.repoFor(d.path)
	if g == nil {
		return
	}
	placeholder := L().GitCommitChange()
	blocked := ""
	switch {
	case d.headBuf == nil:
		blocked = L().GitFileAbsent()
	case d.isModified():
		blocked = L().GitSaveBeforeCommit()
	case g.status != nil && g.status.Operation != "":
		blocked = L().GitCommitOperationHint()
	}
	if blocked != "" {
		placeholder = blocked
	}
	ui.Column().Style(s.Grow(1), s.Shrink(1), s.Padding(0, 4)).Children(func() {
		in := fieldInput(&cp.message, placeholder)
		if blocked != "" {
			in.Disabled(true)
			return
		}
		msg := strings.TrimSpace(cp.message)
		// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
		if !in.Submitted() || msg == "" || g.pending(gitCommit) && !(a.typedFetch() && a.commitWritable(v, g)) {
			return
		}
		content := changeContent(d.headBuf.String(), d.ed.Buffer.String(), ch)
		m := L()
		if a.typedFetch() {
			a.targetCommitChange(m, v, d, cp, rel, []byte(content), msg)
			return
		}
		a.gitDoKind(m, g, gitCommit, m.GitCommitButton(), func(ctx context.Context, root string) error {
			return gitx.CommitChange(ctx, root, rel, []byte(content), msg)
		}, func() {
			if d.change == cp {
				d.change = nil
			}
			a.notify(m.GitChangeCommitted(msg), "", nil)
		})
	})
}

// changeContent 是 HEAD 的内容只换上这一处改动后的样子：基准的 OldStart 到 OldEnd 行换成编辑器里的
// NewStart 到 NewEnd 行，别的改动不带上。
func changeContent(base, buf string, ch editor.BaseChange) string {
	old, cur := strings.SplitAfter(base, "\n"), strings.SplitAfter(buf, "\n")
	clamp := func(lines []string, i int) int { return max(0, min(i, len(lines))) }
	var b strings.Builder
	for _, l := range old[:clamp(old, ch.OldStart)] {
		b.WriteString(l)
	}
	for _, l := range cur[clamp(cur, ch.NewStart):clamp(cur, ch.NewEnd)] {
		b.WriteString(l)
	}
	for _, l := range old[clamp(old, ch.OldEnd):] {
		b.WriteString(l)
	}
	return b.String()
}
