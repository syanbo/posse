package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/cliinstall"
	"posse/internal/errtext"
	"posse/internal/rpc"
)

// previewBoardID 是外部独立文件的临时预览页面 ID：不进左侧全局导航、不写入 ui.json。
const previewBoardID = "preview"

type openSource int

const (
	openSourceCLI openSource = iota
	openSourceOSFile
	openSourceOSURL
)

type pendingOpenEntry struct {
	items  []cliinstall.OpenItem
	source openSource
	focus  bool
}

type appOpenParams struct {
	Items []cliinstall.OpenItem `json:"items"`
	Focus bool                  `json:"focus"`
}

type appOpenItemResult struct {
	Path        string `json:"path"`
	Kind        string `json:"kind"` // "project", "workspace", "file", "preview"
	ProjectID   string `json:"projectId,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Created     bool   `json:"created,omitempty"`
}

type appOpenResult struct {
	Results []appOpenItemResult `json:"results"`
}

// --- CLI 安装与设置卡片

func (a *app) cliOptions() cliinstall.Options {
	owner := a.windowOwner()
	if owner.cliInstallOpts != nil {
		return owner.cliInstallOpts()
	}
	return cliinstall.Options{}
}

func (a *app) refreshCLIInfo() {
	owner := a.windowOwner()
	owner.cliInfo = cliinstall.Inspect(owner.cliOptions())
	owner.cliInfoLoaded = true
}

func (a *app) installCLICommand(showDialog bool) {
	owner := a.windowOwner()
	shown := owner.displayed()
	info, err := cliinstall.Install(owner.cliOptions())
	owner.cliInfo = info
	owner.cliInfoLoaded = true
	if err != nil {
		shown.err = errtext.Text(err)
		return
	}
	if !showDialog {
		return
	}
	m := appL()
	dir := shortPath(filepath.Dir(info.LinkPath))
	body := m.CliInstalledBody(info.Command)
	if !info.DirInPATH {
		body += "\n\n" + m.CliInstalledPathHint(dir)
	}
	shown.confirm(m.CliInstalledTitle(info.Command, dir), body, m.CommonOk(), nil)
}

func (a *app) uninstallCLICommand() {
	owner := a.windowOwner()
	shown := owner.displayed()
	err := cliinstall.Uninstall(owner.cliOptions())
	owner.refreshCLIInfo()
	if err != nil {
		shown.err = errtext.Text(err)
	}
}

func (a *app) cliSettings() {
	c := ui.Current()
	owner := a.windowOwner()
	if !owner.cliInfoLoaded {
		owner.refreshCLIInfo()
	}
	info := owner.cliInfo
	t := c.Theme()
	m := L()
	linkText := shortPath(info.LinkPath)
	settingsCard(m.SettingsCLITitle(), "", func() {
		var status string
		statusColor := s.Palette.TextMuted
		switch info.State {
		case cliinstall.StateInstalled:
			status = m.SettingsCLIInstalled(linkText)
			statusColor = colors(t).sage
		case cliinstall.StateOutdated:
			status = m.SettingsCLIOutdated(linkText)
			statusColor = colors(t).honey
		case cliinstall.StateConflict:
			status = m.SettingsCLIConflict(linkText)
			statusColor = s.Palette.Danger
		default:
			status = m.SettingsCLINotInstalled(linkText)
		}
		settingsRow(status, func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					pressable(textButton(m.SettingsCLIUninstall())).OnClick(func() {
						owner.uninstallCLICommand()
					})
				}
				label := m.SettingsCLIInstall()
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					label = m.SettingsCLIReinstall()
				}
				pressable(accentButton(label)).Disabled(info.State == cliinstall.StateConflict).OnClick(func() {
					owner.installCLICommand(true)
				})
			})
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if info.State == cliinstall.StateInstalled && !info.DirInPATH {
			ui.Text(m.CliInstalledPathHint(shortPath(filepath.Dir(info.LinkPath)))).Style(s.FontSize(fsSmall), s.TextColor(statusColor), s.LineHeight(1.45))
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if info.OtherInPATH != "" {
			ui.Text(m.SettingsCLIOtherInPATH(shortPath(info.OtherInPATH))).Style(s.FontSize(fsSmall), s.Font(monoFont), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45))
		}
		ui.Text(m.SettingsCLIUsage(info.Command)).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5))
	})
}

// --- 临时预览板

func (a *app) previewView() *filesView {
	if a.preview == nil {
		a.preview = &filesView{wsID: previewBoardID}
	}
	return a.preview
}

// activeFilesView 返回当前激活的文件视图：支持常规工作区文件标签与外部临时预览板。
func (a *app) activeFilesView(w *workspace) *filesView {
	if a.selected == previewBoardID {
		return a.preview
	}
	if a.filesActive(w) {
		return a.filesFor(w)
	}
	return nil
}

// openPreviewFile 在非持久化的临时预览板打开外部文件，不创建项目、不写入 ui.json。
func (a *app) openPreviewFile(path string, line int, span [2]int) {
	path = filepath.Clean(path)
	if a.selected != "" && a.selected != chatVirtualID && !isBoard(a.selected) && !isDiscKey(a.selected) && a.workspace(a.selected) != nil {
		a.lastWS = a.selected
	}
	v := a.previewView()
	var d *fileDoc
	for _, x := range v.docs {
		if x.path == path {
			d = x
			break
		}
	}
	if d == nil {
		d = newFileDoc(path)
		v.insertDoc(d)
	}
	v.cur = d
	d.focus = true
	if !a.remoteHost() && isHTML(path) {
		a.recordLocalHTMLHistoryVisit(path, htmlDocTitle(d), nil)
	}
	if line > 0 {
		d.gotoLine, d.gotoSpan, d.preview = line, span, false
		d.mdScroll.X, d.mdScroll.Y = 0, 0
	}
	if !d.started && d.kind == docLoading {
		a.loadDoc(d)
	}
	a.selected = previewBoardID
	a.revealSel = true
}

func (a *app) stepPreviewTab(delta int) {
	if a.preview == nil || len(a.preview.docs) <= 1 {
		return
	}
	i := slices.Index(a.preview.docs, a.preview.cur)
	if i < 0 {
		i = 0
	}
	next := (i + delta + len(a.preview.docs)) % len(a.preview.docs)
	a.preview.cur = a.preview.docs[next]
	a.preview.cur.focus = true
}

func (a *app) closePreviewBoard() {
	if a.preview == nil || len(a.preview.docs) == 0 {
		a.closeBoard()
		return
	}
	a.closeDocs(a.preview, slices.Clone(a.preview.docs))
}

func (a *app) previewBoard() {
	c := ui.Current()
	m := L()
	v := a.preview
	if v != nil && len(v.docs) > 0 && a.windowShown() {
		if v.poll.due(filesPollEvery) {
			a.pollFiles(v)
		}
	}
	bar := a.band(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if v == nil || len(v.docs) == 0 {
			titleText(m.PreviewBoardTitle(), fsTitle)
			ui.Spacer()
		} else {
			fadeHorizontalEdges(
				ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Grow(1), s.Shrink(1), s.Basis(0), s.MinWidth(0), s.Height(sz(28)), s.AlignSelf(s.Center)).Key("preview-tabs").TrackScroll(&a.previewScroll).
					Scrollbars(false),
				&a.previewScroll, colors(c.Theme()).band,
			).Children(func() {
				ui.Row().Style(s.Gap(2), s.Align(s.Center)).Children(func() {
					for _, d := range v.docs {
						active := d == v.cur
						// TODO(mygo 1.0): documentTab no longer takes a context: give the key to the element it makes with .Key
						row, closed := a.documentTab(d, "", shortPath(d.path), active)
						row.Role(ui.RoleTab).Checked(active)
						if closed || row.MiddleClicked() {
							a.closeDoc(v, d)
						}
						contextMenu(row, func(pm *popMenu) { a.docTabMenu(pm, v, d) })
						if row.Clicked() && !active {
							v.cur = d
							d.focus = true
						}
					}
				})
			})
		}
		pressable(iconButton(iconClose, m.CommonClose())).OnClick(func() {
			a.closePreviewBoard()
		})
	})
	a.tabFileDrop(bar, nil, -1)
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if v == nil || v.cur == nil {
		t := c.Theme()
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(12)).Children(func() {
			tile(iconFile, 48, colors(t).tint, s.Palette.Accent)
			titleText(m.PreviewBoardEmpty(), fsTitle)
		})
		return
	}
	if !v.cur.started && v.cur.kind == docLoading {
		a.loadDoc(v.cur)
	}
	a.docFocusPane = true
	defer func() { a.docFocusPane = false }()
	var panel ui.Element
	// TODO(mygo 1.0): .Background(colors(c.Theme()).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	panel = ui.Column().Key("preview-body").Style(s.Grow(1), s.MinHeight(0), s.Background(colors(c.Theme()).card))
	panel.Children(func() {
		a.docArea(nil, v, v.cur, panel)
	})
}

// tabFileDrop 让工作区标签栏和临时预览顶栏接住外部拖入的普通文件并直接打开预览（如 .js/.png/.md）。
// 拖到工作区外的文件标记为 ephemeral，不写入 ui.json；文件夹给出提示，不与侧栏拖入目录和终端拖入贴路径冲突。
func (a *app) tabFileDrop(bar ui.Element, w *workspace, col int) {
	// TODO(mygo 1.0): FileDragOver() is gone: use .OnFileDragOver(func(over bool) { … })
	if bar.FileDragOver() && !a.remoteHost() && (w == nil || w.ID != chatVirtualID) {
		accent := s.Palette.Accent
		bar.DrawOver(func(p *ui.Painter, r ui.Rect) {
			p.Border(ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}, accent, 2, rControl)
		})
	}
	// TODO(mygo 1.0): DroppedFiles() is gone: use .OnFileDrop(func(files []string) { … })
	dropped := bar.DroppedFiles()
	if len(dropped) == 0 {
		return
	}
	l := L()
	if a.remoteHost() {
		a.err = l.TabDropRemoteUnsupported()
		return
	}
	if w != nil && w.ID == chatVirtualID {
		return
	}
	var regular []string
	for _, raw := range dropped {
		p := filepath.Clean(raw)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode().IsRegular() {
			regular = append(regular, p)
		}
	}
	if len(regular) == 0 {
		a.err = l.TabDropNotFile()
		return
	}
	if w == nil {
		for _, p := range regular {
			a.openPreviewFile(p, 0, [2]int{})
		}
		return
	}
	if a.splitShown() && col >= 0 && col != a.pane {
		a.focusColumn(w, col, false)
	}
	v := a.filesFor(w)
	for _, p := range regular {
		existed := false
		for _, x := range v.docs {
			if x.path == p {
				existed = true
				break
			}
		}
		a.openFile(w, p, 0, [2]int{})
		// 外部拖进来的非工作区文件不持久化到 ui.json，重开窗口后不残留。
		if !existed && v.cur != nil && v.cur.path == p {
			if _, inside := relInside(v.root, p); !inside {
				v.cur.ephemeral = true
				a.saveFilesState(v)
			}
		}
	}
}

// --- 外部打开（CLI app.open / OnOpenFile / OnOpenURL 统一收口）

func (a *app) isOpenReady() bool {
	if !a.loaded {
		return false
	}
	if a.host != nil && !a.host.snapshot().Connected {
		return false
	}
	return true
}

func (a *app) ensureOpenReadyChan() chan struct{} {
	a.openMu.Lock()
	defer a.openMu.Unlock()
	if a.openReady == nil {
		a.openReady = make(chan struct{})
	}
	return a.openReady
}

func (a *app) resetOpenReady() {
	a.openMu.Lock()
	defer a.openMu.Unlock()
	if a.openReady != nil {
		select {
		case <-a.openReady:
			a.openReady = make(chan struct{})
		default:
		}
	}
}

func (a *app) notifyOpenReady() {
	if !a.isOpenReady() {
		return
	}
	a.openMu.Lock()
	if a.openReady == nil {
		a.openReady = make(chan struct{})
	}
	select {
	case <-a.openReady:
	default:
		close(a.openReady)
	}
	pending := a.pendingOpens
	a.pendingOpens = nil
	a.openMu.Unlock()

	if len(pending) > 0 {
		go func() {
			for _, entry := range pending {
				a.runExternalOpen(entry.items, entry.source, entry.focus)
			}
		}()
	}
}

func (a *app) waitOpenReady(ctx context.Context) error {
	for {
		var ready bool
		err := a.onMain(ctx, func() {
			ready = a.isOpenReady()
		})
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		ch := a.ensureOpenReadyChan()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (a *app) handleOSOpenFile(path string) {
	if path == "" || strings.ContainsRune(path, 0) {
		return
	}
	a.enqueueExternalOpen([]cliinstall.OpenItem{{Path: filepath.Clean(path)}}, openSourceOSFile, true)
}

func (a *app) handleOSOpenURL(raw string) {
	userHome, _ := os.UserHomeDir()
	items, err := cliinstall.ParseOpenURL(raw, userHome)
	if err != nil {
		a.reportExternalOpenErr(err)
		return
	}
	a.enqueueExternalOpen(items, openSourceOSURL, true)
}

func (a *app) enqueueExternalOpen(items []cliinstall.OpenItem, source openSource, focus bool) {
	local := a.windowOwner()
	local.openMu.Lock()
	canRunNow := local.win != nil && local.isOpenReady()
	if !canRunNow {
		local.pendingOpens = append(local.pendingOpens, pendingOpenEntry{items: items, source: source, focus: focus})
	}
	local.openMu.Unlock()
	if canRunNow {
		go local.runExternalOpen(items, source, focus)
	}
}

func (a *app) reportExternalOpenErr(err error) {
	if err == nil {
		return
	}
	local := a.windowOwner()
	if local.win != nil {
		local.win.Update(func() { local.displayed().err = errtext.Text(err) })
	}
}

func (a *app) runExternalOpen(items []cliinstall.OpenItem, source openSource, focus bool) {
	ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
	defer cancel()
	if _, err := a.openExternalItems(ctx, items, source, focus); err != nil {
		a.reportExternalOpenErr(err)
	}
}

func (a *app) ctlOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p appOpenParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Items) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "path required")
	}
	return a.openExternalItems(ctx, p.Items, openSourceCLI, p.Focus)
}

func (a *app) openExternalItems(ctx context.Context, items []cliinstall.OpenItem, source openSource, focus bool) (appOpenResult, error) {
	local := a.windowOwner()
	var blocked bool
	var needSwitchLocal bool
	if err := local.onMain(ctx, func() {
		if local.screenSaverBlocking() {
			blocked = true
			return
		}
		if local.views != nil && (local.views.active.Load() != local || local.views.target != local) {
			needSwitchLocal = true
			if local.host != nil {
				local.host.prepareLocalReturn()
			}
			local.resetOpenReady()
			local.views.activate(localHostID)
			local.wakePoll()
		}
	}); err != nil {
		return appOpenResult{}, err
	}
	if blocked {
		return appOpenResult{}, rpc.Errorf(rpc.CodePermissionDenied, "screen saver is active")
	}
	if needSwitchLocal || !local.isOpenReady() {
		if err := local.waitOpenReady(ctx); err != nil {
			return appOpenResult{}, err
		}
	}

	out := appOpenResult{Results: make([]appOpenItemResult, 0, len(items))}
	for _, item := range items {
		res, err := local.openOneExternalItem(ctx, item, source)
		if err != nil {
			return out, err
		}
		out.Results = append(out.Results, res)
	}

	if focus {
		_ = local.onMain(ctx, func() {
			if local.screenSaverBlocking() || local.win == nil {
				return
			}
			local.win.Show()
			local.win.Focus()
		})
	}
	return out, nil
}

func (a *app) openOneExternalItem(ctx context.Context, item cliinstall.OpenItem, source openSource) (appOpenItemResult, error) {
	if item.Path == "" || strings.ContainsRune(item.Path, 0) {
		return appOpenItemResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid path")
	}
	path := filepath.Clean(item.Path)
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return appOpenItemResult{}, rpc.Errorf(rpc.CodeNotFound, "path not found: %s", path)
		}
		return appOpenItemResult{}, err
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() {
		return appOpenItemResult{}, rpc.Errorf(rpc.CodeBadRequest, "unsupported file type (must be a folder or regular file): %s", path)
	}

	if fi.IsDir() {
		return a.openExternalDir(ctx, path, source)
	}
	return a.openExternalFile(ctx, path, item.Line, item.Col)
}

func (a *app) openExternalDir(ctx context.Context, dir string, source openSource) (appOpenItemResult, error) {
	var matched appOpenItemResult
	var found bool
	var r appRequest
	var canWrite bool
	if err := a.onMain(ctx, func() {
		if ws, ok := findWorkspaceByDir(a.workspaces, dir); ok {
			a.selected = ws.ID
			a.revealSel = true
			matched = appOpenItemResult{Path: dir, Kind: "workspace", ProjectID: ws.ProjectID, WorkspaceID: ws.ID}
			found = true
			return
		}
		if pr := a.projectAt(dir); pr != nil {
			a.showProject(pr.ID)
			wsID := ""
			if ws := a.byProject[pr.ID]; len(ws) > 0 {
				wsID = ws[0].ID
			}
			matched = appOpenItemResult{Path: dir, Kind: "project", ProjectID: pr.ID, WorkspaceID: wsID}
			found = true
			return
		}
		r = a.request()
		canWrite = r.canWrite()
	}); err != nil {
		return appOpenItemResult{}, err
	}
	if found {
		return matched, nil
	}
	if !canWrite {
		return appOpenItemResult{}, rpc.Errorf(rpc.CodeReadOnly, "desktop control is no longer held")
	}
	// 来自外部网页或 URL Scheme 的未登记目录先经确认弹窗授权再添加，防止恶意链接静默加项目。
	if source == openSourceOSURL {
		err := a.onMain(ctx, func() {
			m := appL()
			shown := a.displayed()
			shown.confirm(m.OpenURLAddProjectConfirm(shortPath(dir)), m.OpenURLAddProjectBody(), m.SidebarDropProjectAdd(), func() {
				go func() {
					addCtx, cancel := context.WithTimeout(a.windowContext(), 15*time.Second)
					defer cancel()
					if _, addErr := a.addAndShowExternalProject(addCtx, r, dir); addErr != nil {
						a.reportExternalOpenErr(addErr)
					}
				}()
			})
		})
		return appOpenItemResult{Path: dir, Kind: "project"}, err
	}
	return a.addAndShowExternalProject(ctx, r, dir)
}

func (a *app) addAndShowExternalProject(ctx context.Context, r appRequest, dir string) (appOpenItemResult, error) {
	var added struct {
		ID string `json:"id"`
	}
	err := r.invoke(ctx, "project.add", map[string]any{"path": dir}, &added)
	if isProjectNameErr(err) {
		tried := map[string]bool{strings.ToLower(filepath.Base(dir)): true}
		for range 3 {
			cand := nextLarkProjectName(dir, tried)
			tried[strings.ToLower(cand)] = true
			err = r.invoke(ctx, "project.add", map[string]any{"path": dir, "name": cand}, &added)
			if err == nil || !isProjectNameErr(err) {
				break
			}
		}
	}
	created := err == nil
	if err != nil && !isProjectAlreadyAddedErr(err) {
		return appOpenItemResult{}, err
	}

	var freshProjects []project
	var freshWorkspaces []workspace
	if err := r.invoke(ctx, "project.list", nil, &freshProjects); err != nil {
		return appOpenItemResult{}, err
	}
	if err := r.invoke(ctx, "workspace.list", nil, &freshWorkspaces); err != nil {
		return appOpenItemResult{}, err
	}
	ws, ok := findWorkspaceForAddedProject(freshWorkspaces, added.ID, dir)
	if !ok {
		return appOpenItemResult{}, errors.New("workspace not found after adding project")
	}
	if err := a.onMain(ctx, func() {
		a.projects = freshProjects
		a.workspaces = freshWorkspaces
		a.indexWorkspaces()
		for _, p := range freshProjects {
			if a.sectionsOpen[p.ID] == nil {
				open := true
				a.sectionsOpen[p.ID] = &open
			}
		}
		a.selected = ws.ID
		a.revealSel = true
	}); err != nil {
		return appOpenItemResult{}, err
	}
	go r.refresh()
	return appOpenItemResult{Path: dir, Kind: "project", ProjectID: ws.ProjectID, WorkspaceID: ws.ID, Created: created}, nil
}

func (a *app) openExternalFile(ctx context.Context, path string, line, col int) (appOpenItemResult, error) {
	span := [2]int{}
	if col > 0 {
		span = [2]int{col - 1, col - 1}
	}
	var res appOpenItemResult
	err := a.onMain(ctx, func() {
		res = a.openLocalFile(path, line, span)
	})
	return res, err
}

// openLocalFile 在主线程打开一个本机文件：命中已有工作区则切过去打开文件标签，否则进入非持久化临时预览板。
func (a *app) openLocalFile(path string, line int, span [2]int) appOpenItemResult {
	path = filepath.Clean(path)
	if w := a.workspaceForFile(path); w != nil {
		a.selected = w.ID
		a.revealSel = true
		a.openFile(w, path, line, span)
		return appOpenItemResult{Path: path, Kind: "file", ProjectID: w.ProjectID, WorkspaceID: w.ID}
	}
	a.openPreviewFile(path, line, span)
	return appOpenItemResult{Path: path, Kind: "preview"}
}

// workspaceForFile 按最长规范前缀匹配包含 filePath 的本机工作区（嵌套目录/worktree 优先最具体的工作区）。
func (a *app) workspaceForFile(filePath string) *workspace {
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Clean(r)
		}
		return filepath.Clean(p)
	}
	target := real(filePath)
	var best *workspace
	bestLen := -1
	for i := range a.workspaces {
		w := &a.workspaces[i]
		if w.Path == "" {
			continue
		}
		root := real(w.Path)
		if _, ok := relInside(root, target); !ok {
			continue
		}
		if len(root) > bestLen || (len(root) == bestLen && w.Kind == "main") {
			best = w
			bestLen = len(root)
		}
	}
	return best
}
