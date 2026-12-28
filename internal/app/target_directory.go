package app

import (
	"context"
	"errors"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/files"
	"posse/internal/rpc"
	"posse/locales"
)

type targetDirectory struct {
	request           appRequest
	title, verb, host string
	input, path       string
	entries           []files.Entry
	fallbacks         []string
	loaded, loading   bool
	err               error
	seq               uint64
	browseSeq         uint64
	createSeq         uint64
	cancel            context.CancelFunc
	browseTimer       *time.Timer
	done              func(string)
	scroll            ui.ScrollState

	newOpen  bool
	newName  string
	newErr   string
	creating bool
}

// chooseTargetDirectory 可从后台调用；打开和后续状态变更都排到窗口线程。
func (r appRequest) chooseTargetDirectory(title, verb, start string, done func(string)) {
	r.chooseTargetDirectoryWithFallbacks(title, verb, start, nil, done)
}

func (r appRequest) chooseTargetDirectoryWithFallbacks(title, verb, start string, fallbacks []string, done func(string)) {
	r.update(func() {
		if r.client == nil || !r.client.Remote || r.client.Desktop == nil || !r.mayWrite() {
			return
		}
		r.app.closeTargetDirectory()
		if !path.IsAbs(start) {
			start = "/"
		}
		host := r.snapshot.HostID
		if name := r.app.hostName(appL()); name != "" {
			host = name
		} else if r.host != nil && r.host.label != "" {
			host = r.host.label
		}
		d := &targetDirectory{
			request:   r,
			title:     title,
			verb:      verb,
			host:      host,
			fallbacks: slices.Clone(fallbacks),
			done:      done,
		}
		r.app.targetDir = d
		d.loadWithInput(start, "", true)
	})
}

func (a *app) closeTargetDirectory() {
	if d := a.targetDir; d != nil {
		d.seq++
		d.stopBrowseTimer()
		if d.cancel != nil {
			d.cancel()
			d.cancel = nil
		}
		d.done = nil
		a.targetDir = nil
	}
}

func (d *targetDirectory) stopBrowseTimer() {
	d.browseSeq++
	if d.browseTimer != nil {
		d.browseTimer.Stop()
		d.browseTimer = nil
	}
}

func (d *targetDirectory) current() bool {
	return d.request.current() && d.request.app.targetDir == d
}

func (d *targetDirectory) inputMatchesLoadedPath() bool {
	return d.input == d.path || (d.path != "/" && d.input == d.path+"/")
}

func (d *targetDirectory) canSelect() bool {
	return d.current() && d.request.snapshot.Controlled && d.loaded && !d.loading && !d.creating && d.err == nil && d.inputMatchesLoadedPath()
}

func (d *targetDirectory) canCreateDir() bool {
	return d.current() && d.request.snapshot.Controlled && d.loaded && !d.loading && !d.creating && d.err == nil && d.browseTimer == nil && d.inputMatchesLoadedPath()
}

func (d *targetDirectory) selectDirectory() {
	if !d.canSelect() || !d.request.mayWrite() {
		return
	}
	r, done, selected := d.request, d.done, d.path
	r.app.closeTargetDirectory()
	if done != nil {
		go func() {
			if r.current() && r.mayWrite() {
				done(selected)
			}
		}()
	}
}

func (d *targetDirectory) load(next string) {
	d.loadWithInput(next, "", false)
}

func (d *targetDirectory) loadWithInput(next, displayInput string, keepFallbacks bool) {
	if !d.current() || !d.request.mayWrite() || d.creating {
		return
	}
	d.stopBrowseTimer()
	if d.cancel != nil {
		d.cancel()
	}
	if !keepFallbacks {
		d.fallbacks = nil
	}
	d.seq++
	seq := d.seq
	d.path = next
	if displayInput != "" {
		d.input = displayInput
	} else {
		d.input = next
	}
	d.loaded, d.loading, d.err = false, true, nil
	d.entries = nil
	d.scroll.ScrollTo(0, 0)
	d.cancel = nil
	d.newOpen, d.newName, d.newErr = false, "", ""
	if !path.IsAbs(next) || strings.ContainsRune(next, '\x00') {
		d.loading = false
		d.err = errors.New("file path must be absolute and contain no NUL")
		return
	}
	ctx, cancel := context.WithTimeout(d.request.app.windowContext(), 30*time.Second)
	d.cancel = cancel
	r := d.request
	go func() {
		defer cancel()
		results, err := r.readDirectories(ctx, []string{next})
		var entries []files.Entry
		if err == nil {
			if len(results) != 1 || results[0].Path != next {
				err = errors.New("invalid directory listing response")
			} else {
				item := results[0]
				err = filePathError(next, item.Error)
				if err == nil && item.Stamp.Missing {
					err = &os.PathError{Op: "read", Path: next, Err: os.ErrNotExist}
				}
				if err == nil && !item.Stamp.Mode.IsDir() {
					err = errors.New("invalid directory listing response")
				}
				for _, entry := range item.Entries {
					if entry.Dir && targetDirectoryName(entry.Name) {
						entries = append(entries, entry)
					}
				}
			}
		}
		r.update(func() {
			if !d.current() || seq != d.seq {
				return
			}
			d.cancel = nil
			if err != nil && len(d.fallbacks) > 0 && isFallbackDirectoryError(err) {
				fb := d.fallbacks[0]
				d.fallbacks = d.fallbacks[1:]
				d.loadWithInput(fb, "", true)
				return
			}
			d.fallbacks = nil
			d.loading, d.loaded, d.err = false, err == nil, err
			if err == nil {
				d.entries = entries
			}
		})
	}()
}

func isFallbackDirectoryError(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission)
}

func targetDirectoryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func (d *targetDirectory) enter(name string) {
	if !d.loaded || d.loading || d.creating || d.err != nil || !targetDirectoryName(name) {
		return
	}
	for _, entry := range d.entries {
		if entry.Name == name {
			// Join 会提前消掉 link/..；这里把路径原样交给目标文件系统解析。
			d.load(strings.TrimRight(d.path, "/") + "/" + name)
			return
		}
	}
}

func targetDirectoryParent(value string) string {
	value = strings.TrimRight(value, "/")
	if i := strings.LastIndexByte(value, '/'); i > 0 {
		return value[:i]
	}
	return "/"
}

// filterQuery 返回当前输入框在 d.path 目录下对应的子文件夹过滤词。
func (d *targetDirectory) filterQuery() string {
	in := d.input
	if in == "" || in == d.path {
		return ""
	}
	if !path.IsAbs(in) {
		return strings.TrimSpace(in)
	}
	if strings.HasSuffix(in, "/") {
		return ""
	}
	base := strings.TrimRight(d.path, "/")
	prefix := base + "/"
	if base == "" {
		prefix = "/"
	}
	if strings.HasPrefix(in, prefix) {
		rest := in[len(prefix):]
		if !strings.ContainsRune(rest, '/') {
			return rest
		}
	}
	return ""
}

// visibleEntries 按输入过滤词筛选并排序当前目录子文件夹：前缀匹配优先，其次子串，最后模糊匹配。
func (d *targetDirectory) visibleEntries() []files.Entry {
	q := strings.ToLower(strings.TrimSpace(d.filterQuery()))
	if q == "" {
		return d.entries
	}
	var prefixMatch, containsMatch, fuzzyMatch []files.Entry
	for _, e := range d.entries {
		low := strings.ToLower(e.Name)
		switch {
		case strings.HasPrefix(low, q):
			prefixMatch = append(prefixMatch, e)
		case strings.Contains(low, q):
			containsMatch = append(containsMatch, e)
		case fuzzySubsequence(low, q):
			fuzzyMatch = append(fuzzyMatch, e)
		}
	}
	out := make([]files.Entry, 0, len(prefixMatch)+len(containsMatch)+len(fuzzyMatch))
	out = append(out, prefixMatch...)
	out = append(out, containsMatch...)
	out = append(out, fuzzyMatch...)
	return out
}

func fuzzySubsequence(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	nr := []rune(needle)
	i := 0
	for _, r := range haystack {
		if r == nr[i] {
			i++
			if i == len(nr) {
				return true
			}
		}
	}
	return false
}

const targetDirectoryBrowseDebounce = 150 * time.Millisecond

// onInputChanged 在用户输入或修改路径时实时筛选当前目录，并在路径切换到其他父目录时防抖加载对应目录：
// 1. 仍在当前目录内输入（如 /Users/pur/Desktop/fl）或输入纯关键词（如 fl）时，0ms 内存实时过滤；
// 2. 路径以 / 结尾且指向其他目录，或编辑后父目录变化（如退格到 /Users/pur/Doc）时，150ms 防抖自动加载父目录并联动筛选；
// 3. 连续键入完整路径后直接回车，submitInput 会取消防抖并只发一次目标请求。
func (d *targetDirectory) onInputChanged() {
	if d.creating {
		return
	}
	d.fallbacks = nil
	d.scroll.ScrollTo(0, 0)
	d.stopBrowseTimer()
	in := d.input
	if !path.IsAbs(in) || strings.ContainsRune(in, '\x00') {
		return
	}
	curNorm := strings.TrimRight(d.path, "/")
	if curNorm == "" {
		curNorm = "/"
	}
	var targetDir string
	if strings.HasSuffix(in, "/") {
		targetDir = strings.TrimRight(in, "/")
		if targetDir == "" {
			targetDir = "/"
		}
	} else {
		if in == d.path {
			return
		}
		targetDir = targetDirectoryParent(in)
	}
	if targetDir == curNorm {
		return
	}
	seq := d.seq
	bseq := d.browseSeq
	wantInput := in
	r := d.request
	d.browseTimer = time.AfterFunc(targetDirectoryBrowseDebounce, func() {
		r.update(func() {
			if !d.current() || seq != d.seq || bseq != d.browseSeq || d.input != wantInput || d.creating {
				return
			}
			d.browseTimer = nil
			d.loadWithInput(targetDir, wantInput, false)
		})
	})
}

func (d *targetDirectory) submitInput() {
	if d.creating {
		return
	}
	d.stopBrowseTimer()
	// 明确输入了绝对路径时优先按原路径打开，绝不替换成模糊匹配的另一个目录；
	// 仅在输入纯关键字（非绝对路径）时，回车进入精确或唯一匹配的子目录。
	if path.IsAbs(d.input) {
		target := d.input
		if target != "/" {
			target = strings.TrimRight(target, "/")
		}
		d.load(target)
		return
	}
	if q := d.filterQuery(); q != "" {
		if vis := d.visibleEntries(); len(vis) > 0 {
			if strings.EqualFold(vis[0].Name, q) || len(vis) == 1 {
				d.enter(vis[0].Name)
			}
		}
	}
}

func (d *targetDirectory) createFolder(m locales.Messages) {
	if !d.canCreateDir() || !d.request.mayWrite() {
		return
	}
	name := strings.TrimSpace(d.newName)
	if !targetDirectoryName(name) {
		d.newErr = m.TargetDirectoryInvalidName()
		return
	}
	fullPath := strings.TrimRight(d.path, "/") + "/" + name
	d.creating = true
	d.newErr = ""
	d.createSeq++
	cseq := d.createSeq
	seq := d.seq
	r := d.request
	go func() {
		ctx, cancel := context.WithTimeout(r.app.windowContext(), 15*time.Second)
		defer cancel()
		err := r.invoke(ctx, "files.mkdir", rpc.FileMkdirParams{Path: fullPath}, nil)
		r.update(func() {
			if !d.current() || cseq != d.createSeq {
				return
			}
			d.creating = false
			if seq != d.seq {
				return
			}
			if err != nil {
				d.newErr = errtext.Text(err)
				return
			}
			d.newOpen, d.newName, d.newErr = false, "", ""
			d.load(fullPath)
		})
	}()
}

func (a *app) targetDirectoryDialog() {
	sig := a.sigs.ensure()
	if a.sigs.subsumedByActive(sig) {
		a.targetDirectoryDialogBody()
		return
	}
	// 不调用 bindWindowCtx，避免无窗口独立单测把内存桩 RPC 回调抢先通过 c.Post 消费掉 pending 队列。
	ui.Dynamic(func() {
		sig.Get()
		if ui.InWindow() {
			c := ui.Current()
			_ = currentTheme(c)
			_ = reduceMotion(c)
			_ = c.Locale()
		}
		prevSig := a.sigs.reactiveSig
		a.sigs.reactiveSig = sig
		a.sigs.inBuild++
		defer func() {
			a.sigs.inBuild--
			a.sigs.reactiveSig = prevSig
		}()
		a.targetDirectoryDialogBody()
	})
}

func (a *app) targetDirectoryDialogBody() {
	c := ui.Current()
	d := a.targetDir
	if d == nil {
		return
	}
	if !d.current() {
		a.closeTargetDirectory()
		return
	}
	openSig := ui.NewSignal(true)
	ui.Watch(openSig.Get, func(open, _ bool) {
		if !open {
			a.closeTargetDirectory()
			a.markDirty()
		}
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		m, p := L(), colors(currentTheme(c))
		ui.Column().Key(d).Style(s.Width(targetDirectoryWidth()), s.Gap(12)).Children(func() {
			titleText(d.title, fsTitle)
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(m.TargetDirectoryHost(d.host)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true))
				if d.path != "" && d.input != d.path {
					ui.Text(d.path).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
				}
			})
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				iconButton(iconArrowUp, m.TargetDirectoryParent()).Disabled(d.path == "/" || d.creating).OnClick(func() {
					d.load(targetDirectoryParent(d.path))
					a.markDirty()
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					inp := syncFieldBox(&d.input, m.TargetDirectoryPathPlaceholder(), 0, false, nil)
					inp.Element.Key("target-dir-path").Label(m.TargetDirectoryPath()).Disabled(d.creating)
					if !d.newOpen {
						inp.AutoFocus()
					}
					inp.OnChange(func() {
						d.onInputChanged()
						a.markDirty()
					})
					inp.OnSubmit(func() {
						d.submitInput()
						a.markDirty()
					})
				})
			})
			ui.Column().Style(s.Height(targetDirectoryHeight())).Children(func() {
				entries := d.visibleEntries()
				switch {
				case d.loading:
					ui.Text(m.CommonLoading()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.Padding(8))
				case d.err != nil:
					ui.Text(errtext.Text(d.err)).Style(s.FontSize(fsBody), s.TextColor(s.Palette.Danger), s.Padding(8))
				case len(d.entries) == 0:
					ui.Text(m.TargetDirectoryEmpty()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.Padding(8))
				case len(entries) == 0:
					ui.Text(m.TargetDirectoryNoMatch()).Style(s.FontSize(fsBody), s.TextColor(s.Palette.TextMuted), s.Padding(8))
				default:
					list := ui.List(entries, func(e files.Entry) string { return e.Name }, func(entry files.Entry, _ ui.ListRow) {
						row := ui.Row().Key(entry.Name).Style(s.Height(pinnedRowHeight()), s.Padding(0, 8), s.Gap(8), s.Radius(rRow), s.Align(s.Center)).Role(ui.RoleButton).Label(entry.Name)
						selectedBg(row, false)
						row.Children(func() {
							if entry.Link != "" {
								ui.Icon(iconFolderLink).Style(s.FontSize(iconSize), s.TextColor(s.Palette.Accent))
							} else {
								dirGlyph(entry.Name, iconSize)
							}
							ui.Text(entry.Name).Style(s.FontSize(fsBody), s.SingleLine(true), s.Grow(1), s.Shrink(1))
							ui.Icon(iconChevron).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
						})
						row.OnClick(func() {
							d.enter(entry.Name)
							a.markDirty()
						})
					}).Style(s.Grow(1), s.Margin(0, -dialogPad), s.Padding(0, dialogPad))
					list.Element.Key(d.seq).TrackScroll(&d.scroll)
					fadeEdges(list.Element, &d.scroll, p.raised)
				}
			})
			if d.newOpen && d.newErr != "" {
				ui.Text(d.newErr).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
			}
			// 底部操作栏固定高度，点击「新建文件夹」原地切换成名称输入与创建/取消，不增高弹窗避免居中抖动。
			ui.Row().Key("target-dir-footer").Style(s.Height(targetDirectoryFooterHeight()), s.Gap(8), s.Align(s.Center)).Children(func() {
				if d.newOpen {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ni := syncFieldBox(&d.newName, m.TargetDirectoryNewFolderPlaceholder(), 0, false, nil)
						ni.Element.Key("target-dir-new").Label(m.TargetDirectoryNewFolder()).AutoFocus()
						ni.OnChange(func() {
							d.newErr = ""
							a.markDirty()
						})
						ni.OnSubmit(func() {
							d.createFolder(m)
							a.markDirty()
						})
						ni.OnShortcut(0, ui.KeyEscape, func() {
							if !d.creating {
								d.newOpen, d.newName, d.newErr = false, "", ""
								a.markDirty()
							}
						})
					})
					confirmButton(pressable(accentButton(m.TargetDirectoryCreate()).Key("target-dir-create").Disabled(d.creating))).OnClick(func() {
						d.createFolder(m)
						a.markDirty()
					})
					confirmButton(pressable(textButton(m.CommonCancel()).Key("target-dir-cancel-new").Disabled(d.creating))).OnClick(func() {
						d.newOpen, d.newName, d.newErr = false, "", ""
						a.markDirty()
					})
					return
				}
				ui.Spacer()
				confirmButton(pressable(textButton(m.TargetDirectoryNewFolder()).Key("target-dir-new-btn").Disabled(!d.canCreateDir()))).OnClick(func() {
					d.newOpen = true
					d.newErr = ""
					a.markDirty()
				})
				confirmButton(pressable(textButton(m.CommonCancel()).Key("target-dir-cancel"))).OnClick(func() {
					openSig.Set(false)
				})
				confirmButton(pressable(accentButton(d.verb))).Disabled(!d.canSelect()).OnClick(func() {
					d.selectDirectory()
					a.markDirty()
				})
			})
		})
	})
}
