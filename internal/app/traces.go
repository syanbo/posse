package app

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/locales"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 痕迹：agent 在工作区外留下的文件和目录，常驻进程记账（trace.list），这里列出来清理。
// 删工作区时一起列出这个工作区的，项目的右键菜单「清理 agent 痕迹…」列出整个项目的。
// 新建的目录和文件可以勾选移到废纸篓（默认勾上，留下它的终端还开着的除外），自建的 worktree 走 git worktree remove（默认不勾），
// 改过的已有文件和配置只列出来，不给删。

type traceItem struct {
	Path       string    `json:"path"`
	Kind       string    `json:"kind"`
	Repo       string    `json:"repo"`
	TerminalID string    `json:"terminalId"`
	Agent      string    `json:"agent"`
	At         time.Time `json:"at"`
	IsDir      bool      `json:"isDir"`
	Running    bool      `json:"running"`
}

func (t traceItem) removable() bool { return t.Kind == "created" || t.Kind == "worktree" }

type traceRow struct {
	traceItem
	checked bool
	size    int64 // -1 是还没算完
}

type tracesView struct {
	open  bool
	title string
	body  string
	verb  string
	rows  []traceRow
	// do 在确认后调用（后台），先做自己的事（比如删工作区），返回 false 时不再清理痕迹
	do func() bool
}

// fetchTraces 取痕迹；常驻进程是旧版本、没有这个接口时当作没有，不报错。
func (a *app) fetchTraces(params map[string]any) []traceItem {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var items []traceItem
	if err := a.c.Call(ctx, "trace.list", params, &items); err != nil {
		return nil
	}
	return items
}

// openTraces 打开痕迹对话框，并在后台算各项的大小。
func (a *app) openTraces(title, body, verb string, items []traceItem, keepRunning bool, do func() bool) {
	rows := make([]traceRow, len(items))
	for i, it := range items {
		// 删工作区时它的终端都会关掉，正在运行的也默认勾上
		rows[i] = traceRow{traceItem: it, size: -1, checked: it.Kind == "created" && (!it.Running || !keepRunning)}
	}
	a.traces = tracesView{open: true, title: title, body: body, verb: verb, rows: rows, do: do}
	for i, r := range rows {
		go func() {
			n := pathSize(r.Path)
			a.update(func() {
				if i < len(a.traces.rows) && a.traces.rows[i].Path == r.Path {
					a.traces.rows[i].size = n
				}
			})
		}()
	}
}

// pathSize 是文件或整个目录的大小；目录太大时最多数 5 秒。
func pathSize(path string) int64 {
	var n int64
	deadline := time.Now().Add(5 * time.Second)
	filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if time.Now().After(deadline) {
			return filepath.SkipAll
		}
		if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// askRemoveWorkspace 删工作区前查一下它的痕迹：有就换成带勾选的确认框，没有照旧。
func (a *app) askRemoveWorkspace(m locales.Messages, w workspace) {
	r := a.request()
	if !r.canWrite() {
		return
	}
	if w.Kind == "worktree" && !w.Missing && a.repoGone(w) {
		a.askRemoveOrphan(m, w)
		return
	}
	body := m.TracesRemoveBody()
	if w.Kind == "worktree" {
		body = m.TracesRemoveWorktreeBody()
	}
	name := a.workspaceTitle(m, &w)
	title := m.TracesRemoveTitle(name)
	remove := func() bool {
		if !r.current() || !r.mayWrite() {
			return false
		}
		if r.client != nil && r.client.Desktop != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := r.client.Call(ctx, "workspace.rm", map[string]any{
				"workspace":      w.ID,
				"force":          w.Kind != "worktree",
				"closeTerminals": true,
			}, nil)
			cancel()
			if err != nil {
				msg := err.Error()
				r.update(func() {
					switch {
					case strings.Contains(msg, "uncommitted changes"):
						a.err = m.TracesRemoveDirty(name)
					case strings.Contains(msg, "no longer exists; pass force to remove the workspace anyway"):
						a.askRemoveOrphan(m, w)
					default:
						a.err = errtext.Text(err)
					}
				})
				return false
			}
			r.refresh()
			return true
		}
		// 无桌面身份的旧测试窗口保留原路径
		if w.Kind == "worktree" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			var out string
			var err error
			if len(w.Repos) > 0 {
				var info struct{ Dirty *bool }
				if err = a.c.Call(ctx, "workspace.show", map[string]any{"workspace": w.ID}, &info); err == nil && info.Dirty != nil && *info.Dirty {
					out = "dirty"
				}
			} else {
				out, err = gitx.Dirty(ctx, w.Path)
			}
			cancel()
			if err == nil && out != "" {
				r.update(func() { a.err = m.TracesRemoveDirty(name) })
				return false
			}
			if err != nil && len(w.Repos) > 0 {
				r.update(func() { a.err = errtext.Text(err) })
				return false
			}
			for _, t := range w.Terminals {
				if t.Running {
					r.call("terminal.close", map[string]any{"terminal": t.ID}, nil, 10*time.Second)
				}
			}
		}
		err := r.call("workspace.rm", map[string]any{"workspace": w.ID, "force": w.Kind != "worktree"}, nil, 30*time.Second)
		r.refresh()
		return err == nil
	}
	if a.remoteHost() {
		a.confirm(title, body, m.CommonDelete(), func() { remove() })
		return
	}
	go func() {
		items := a.fetchTraces(map[string]any{"workspace": w.ID})
		r.update(func() {
			if len(items) == 0 {
				a.confirm(title, body, m.CommonDelete(), func() { remove() })
				return
			}
			a.openTraces(title, body+"\n\n"+m.TracesLeftBehindRemove(), m.CommonDelete(), items, false, remove)
		})
	}()
}

// askCleanTraces 是项目右键菜单的「清理 agent 痕迹…」。
func (a *app) askCleanTraces(m locales.Messages, w workspace) {
	if a.remoteHost() || !a.request().canWrite() {
		return
	}
	projectName := a.workspaceProjectTitle(m, w)
	go func() {
		items := a.fetchTraces(map[string]any{"project": w.ProjectID})
		a.update(func() {
			if len(items) == 0 {
				a.confirm(m.TracesNoneTitle(), m.TracesNoneBody(projectName), m.CommonOk(), nil)
				return
			}
			a.openTraces(m.TracesCleanTitle(projectName), m.TracesCleanBody(), m.TracesCleanButton(), items, true, nil)
		})
	}()
}

// cleanTraces 清理勾选的痕迹，清掉的从账本里去掉。
func (a *app) cleanTraces(m locales.Messages, rows []traceRow) {
	var done, failed []string
	for _, r := range rows {
		if !r.checked || !r.removable() {
			continue
		}
		var err error
		if r.Kind == "worktree" {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			repo := r.Repo
			if repo == "" {
				repo = gitx.CommonDir(ctx, r.Path)
			}
			err = gitx.RemoveWorktree(ctx, repo, r.Path, false)
			cancel()
		} else {
			err = mygo.Shell.TrashItem(r.Path)
		}
		if err != nil {
			failed = append(failed, m.TracesFailedItem(shortPath(r.Path), firstLine(errtext.Text(err))))
			continue
		}
		done = append(done, r.Path)
	}
	if len(done) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		a.c.Call(ctx, "trace.forget", map[string]any{"paths": done}, nil)
		cancel()
	}
	if len(failed) > 0 {
		a.update(func() { a.err = m.TracesCleanError(strings.Join(failed, m.TracesFailedSeparator())) })
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

var traceKindText = map[string]func(locales.Messages) string{
	"created":  locales.Messages.TracesKindCreated,
	"worktree": locales.Messages.TracesKindWorktree,
	"modified": locales.Messages.TracesKindModified,
	"config":   locales.Messages.TracesKindConfig,
}

func (a *app) tracesDialog() {
	m := L()
	v := &a.traces
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep v.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&v.open, func() {
		ui.Column().Style(style.Width(520), style.Gap(12)).Children(func() {
			titleText(v.title, fsTitle)
			ui.Text(v.body).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			ui.ScrollView().Style(style.MaxHeight(sz(320))).Children(func() {
				ui.Column().Style(style.Gap(12)).Children(func() {
					for i := range v.rows {
						a.traceRowView(&v.rows[i])
					}
				})
			})
			var picked int
			var total int64
			for _, r := range v.rows {
				if r.checked && r.removable() {
					picked++
					if r.size > 0 {
						total += r.size
					}
				}
			}
			if picked > 0 {
				ui.Text(m.TracesSelected(picked, sizeText(total))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			}
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes v.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					v.open = false
				})
				pressable(accentButton(v.verb)).OnClick(func() {
					v.open = false
					rows, do := v.rows, v.do
					go func() {
						if do != nil && !do() {
							return
						}
						a.cleanTraces(m, rows)
					}()
				})
			})
		})
	})
}

func (a *app) traceRowView(r *traceRow) {
	c := ui.Current()
	t := c.Theme()
	m := L()
	ui.Column().Key("trace:" + r.Path).Style(style.Gap(2)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			name := shortPath(r.Path)
			if r.IsDir {
				name += "/"
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if r.removable() {
				// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep r.checked in a *ui.Signal and pass it
				ui.Checkbox(&r.checked, name)
			} else {
				// TODO(mygo 1.0): .Padding(t.Space(6)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(name).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.Padding(0, 0, 0, t.Space(6)))
			}
			ui.Spacer()
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if r.size >= 0 {
				ui.Text(sizeText(r.size)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			}
			pressable(iconButtonSized(iconFolder, m.CommonRevealInFinder(), compactBox(), smallIcon())).OnClick(func() {
				mygo.Shell.ShowItemInFolder(r.Path)
			})
		})
		meta := agentTitle(r.Agent)
		if meta == "" {
			meta = m.TracesTerminal()
		}
		meta += " · " + m.AppDigitsDateTime(r.At.Local().Format("01-02"), r.At.Local())
		if kind := traceKindText[r.Kind]; kind != nil {
			meta += " · " + kind(m)
		}
		if r.Running {
			meta += " · " + m.TracesTerminalOpen()
		}
		// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Padding(t.Space(6)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Text(meta).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint), style.Padding(0, 0, 0, t.Space(6)))
	})
}

// sizeText 把字节数写成 KB、MB、GB。
func sizeText(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return byteSize(int(n))
}
