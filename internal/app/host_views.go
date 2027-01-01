package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/remote"
)

const localHostID = "local"

func newHostApp(c *client.Client, home string) *app {
	a := &app{
		c: c, home: home, state: loadUIState(home),
		activeTerm: map[string]string{}, sectionsOpen: map[string]*bool{},
		lastStatus: map[string]string{}, fontSize: defaultFontSize,
		pollWake: make(chan struct{}, 1),
	}
	a.selected, a.revealSel = a.state.Selected, true
	if a.selected == settingsBoardID {
		a.selected = a.state.LastWorkspace
	}
	if a.selected != "" && !isBoard(a.selected) {
		a.revealKeepWS = a.state.Selected
	}
	a.lastWS = a.state.LastWorkspace
	a.disc.panel = !a.state.DiscPanelHidden
	a.groupChatsOpenPtr()
	reserveSavedWebIDs(a.state.Files)
	if !c.Remote {
		a.permission, a.disabled, a.agentOrder = agent.PermissionMode(c.Home), agent.Disabled(c.Home), agent.Order(c.Home)
		a.restoreAll, a.historyRecall, a.chatDir, a.worktreeDir = agent.RestoreAll(c.Home), agent.HistoryRecall(c.Home), agent.ChatDir(c.Home), agent.WorktreeDir(c.Home)
	}
	a.syncInlineImagesAtom()
	return a
}

func (v *hostViews) forHost(h *hostSession, c *client.Client) *app {
	if a := v.all[h.id]; a != nil {
		return a
	}
	a := newHostApp(c, hostUIHome(v.local.home, h.id))
	a.host = h
	v.add(h.id, a)
	return a
}

// hostViews 持有稳定的视图对象，不搬运 app 里的锁、编辑器缓冲区和后台队列。
// 只有 active 供轮询线程读取，其余成员及切换都由界面线程操作。
type suspendedRemoteHost struct {
	id   string
	host remote.Host
}

type hostViews struct {
	local           *app
	target          *app // 当前选择的工作区主机，临时进入本机设备页面时保留。
	suspendedRemote *suspendedRemoteHost
	all             map[string]*app
	order           []string
	activeSig       *ui.Signal[string]
	active          atomic.Pointer[app]
}

func newHostViews(local *app) *hostViews {
	v := &hostViews{local: local, target: local, all: map[string]*app{localHostID: local}, order: []string{localHostID}}
	local.views, local.viewID = v, localHostID
	local.sshAuth = &sshAuthentication{wake: func() { local.update(func() {}) }}
	v.active.Store(local)
	return v
}

// 主机配置 ID 不作为路径片段，避免重命名、分隔符或大小写文件系统合并状态目录。
func hostUIHome(home, id string) string {
	if home == "" || id == localHostID {
		return home
	}
	return filepath.Join(home, "host-ui", fmt.Sprintf("%x", sha256.Sum256([]byte(id))))
}

func (v *hostViews) add(id string, a *app) bool {
	if id == "" || a == nil || a.views != nil || v.all[id] != nil {
		return false
	}
	a.views, a.viewID, a.win = v, id, v.local.win
	a.home = hostUIHome(v.local.home, id)
	v.all[id] = a
	v.order = append(v.order, id)
	v.copyPreferences(a)
	return true
}

func (a *app) windowOwner() *app {
	if a.views != nil {
		return a.views.local
	}
	return a
}

func (a *app) displayed() *app {
	if a.views != nil {
		return a.views.active.Load()
	}
	return a
}

func (v *hostViews) ensureActiveSig() *ui.Signal[string] {
	if v.activeSig == nil {
		id := localHostID
		if cur := v.active.Load(); cur != nil && cur.viewID != "" {
			id = cur.viewID
		}
		v.activeSig = ui.NewSignal(id)
	}
	return v.activeSig
}

func (v *hostViews) build() {
	sig := v.ensureActiveSig()
	ui.Watch(func() uint64 {
		cur := v.active.Load()
		if cur == nil {
			return 0
		}
		return cur.sigs.track()
	}, func(_, _ uint64) {
		v.local.dirtyCount.Store(int32(len(v.dirtyDocs())))
	})
	ui.DynamicOn(sig.Get, func(id string) {
		a := v.all[id]
		if a == nil {
			a = v.active.Load()
		}
		if a == nil {
			return
		}
		a.build()
		v.local.dirtyCount.Store(int32(len(v.dirtyDocs())))
	})
}

// activate 选择工作区主机；进入本机设备页面只调用 show，不改变工作区返回目标。
func (v *hostViews) activate(id string) bool {
	if !v.show(id) {
		return false
	}
	v.target = v.all[id]
	v.suspendedRemote = nil
	return true
}

// show 只切换显示与订阅，连接和显式接管由调用方另外发起。
// 切回原对象也换代，已经排队的旧确认不能因重新显示而恢复有效。
func (v *hostViews) show(id string) bool {
	next := v.all[id]
	if next == nil {
		return false
	}
	old := v.active.Load()
	if next == old {
		return true
	}
	// 从已连接的远端临时跳入本机设备页时记录连接配置基线，返回远端模块且配置未变时无缝重连；
	// 尚未建连成功的连接中状态不记录，主动切换或断开会清空。
	if id == localHostID && old != v.local && v.target == old && old.host != nil && !old.connecting && old.host.snapshot().Connected {
		if saved, ok := v.local.findSavedHost(old.viewID); ok {
			v.suspendedRemote = &suspendedRemoteHost{id: old.viewID, host: saved}
		}
	} else if id != localHostID {
		v.suspendedRemote = nil
	}
	keptLive := false
	if v.local.hosts != nil {
		v.local.hosts.cancelDial()
		if old != v.local && old.host != nil && old.host.snapshot().Connected {
			keptLive = v.local.hosts.background(old.viewID)
		}
	} else {
		v.local.sshAuth.cancelPending(false)
	}
	for _, files := range old.files {
		files.cancelGitReads()
	}
	old.viewGeneration.Add(1)
	old.closeTargetPreviews()
	if old.host != nil && !keptLive {
		lease := old.host.detach()
		if v.local.hosts != nil {
			v.local.hosts.release(lease)
		} else {
			go lease.release(context.Background())
		}
	}
	old.autoSaveDirtyOnBlur()
	if old.selected != chatVirtualID && !isDiscKey(old.selected) {
		old.state.Selected = old.selected
	}
	old.saveState()
	old.ensurePanes([maxColumns]string{})
	old.detachSkillRun()
	old.unsavedSeq++
	old.cancelConfirmation()
	old.confirming, old.creating, old.sched.editing, old.sched.importing, old.sched.exporting = false, false, false, false, false
	old.sched.importGen++
	old.sched.exportGen++
	old.sched.importRaw, old.sched.importErr, old.sched.importInspectKey = "", "", ""
	old.sched.exportPreview, old.sched.exportErr = nil, ""
	old.confirmDo, old.confirmAltDo = nil, nil
	old.promptDlg, old.unsaved, old.branchPop = nil, nil, nil
	old.chatPicker = nil
	old.renaming = ""
	if old.host == nil {
		old.nameSent = nil
	}
	old.closeQuick()
	old.closeSnippets()
	old.closeTargetDirectory()
	old.closeImages()
	old.closeDiscImage()
	old.closeMDPreview()
	old.closeDockedPluginSurface()
	old.setWantedSchedule("")
	old.setWantedDisc("", 0)
	old.setHistoryVisible(false)
	old.mobile.statusPopOpen = false
	old.setSkillsVisible(false)
	old.focused.Store(false)
	old.viewing, old.seenFor = "", ""
	old.pendingProjectOrder = nil
	old.sched.pendingOrder = nil
	next.viewing, next.seenFor = "", ""
	next.viewGeneration.Add(1)
	next.closeTargetPreviews()
	v.copyPreferences(next)
	next.pollDown = true
	next.pollForce.Store(true)
	next.focused.Store(v.focused())
	v.active.Store(next)
	if v.activeSig != nil {
		v.activeSig.Set(next.viewID)
	}
	next.markDirty()
	v.local.syncScreenSaverTickFlag()
	if next != v.local && v.local.hosts != nil {
		v.local.hosts.resume(next.viewID)
	}
	next.updateBadge()
	v.local.wakePoll()
	return true
}

func (v *hostViews) focused() bool {
	return v.local.windowFocused.Load()
}

func (v *hostViews) copyPreferences(a *app) {
	prevDefaultView := a.state.DefaultSessionView
	if a != v.local {
		copyWindowPreferences(&a.state, v.local.state)
	}
	a.fontSize = a.state.FontSize
	if a.fontSize == 0 {
		a.fontSize = defaultFontSize
	}
	a.termFamily, a.editorFamily = a.state.TermFont, a.state.EditorFont
	prevEditorSize := a.editorSize
	a.editorSize = editorSizeOf(a.state)
	a.locale = v.local.locale
	a.keysVer++
	a.applyTermFont()
	a.applyCopyOnSelect()
	a.applyInlineImages()
	if a.state.DefaultSessionView != prevDefaultView {
		a.markCardModeDirty()
	}
	if a.editorSize != prevEditorSize && len(a.cardViews) > 0 {
		a.markCardViewDirty()
	}
}

func (v *hostViews) dirtyDocs() []*fileDoc {
	var out []*fileDoc
	for _, id := range v.order {
		out = append(out, v.all[id].dirtyDocs()...)
	}
	return out
}

func (a *app) allDirtyDocs() []*fileDoc {
	if a.views != nil {
		return a.views.dirtyDocs()
	}
	return a.dirtyDocs()
}

func (a *app) documentOwner(d *fileDoc) *app {
	if a.views == nil {
		return a
	}
	for _, id := range a.views.order {
		owner := a.views.all[id]
		if owner.preview != nil && slices.Contains(owner.preview.docs, d) {
			return owner
		}
		for _, f := range owner.files {
			if slices.Contains(f.docs, d) {
				return owner
			}
		}
	}
	return nil
}

// 资源 ID、文件路径、讨论阅读位置、设备地址和更新记录留在各自上下文。
func copyWindowPreferences(dst *uiState, src uiState) {
	dst.Theme, dst.ThemeLight, dst.ThemeDark, dst.ThemeSplit, dst.ThemeAccent = src.Theme, src.ThemeLight, src.ThemeDark, src.ThemeSplit, src.ThemeAccent
	dst.ThemeMaterial, dst.PaneDensity, dst.InactivePaneDim, dst.ThemeSyncClaude = src.ThemeMaterial, src.PaneDensity, src.InactivePaneDim, src.ThemeSyncClaude
	dst.FontSize, dst.TermFont, dst.EditorFont, dst.EditorFontSize = src.FontSize, src.TermFont, src.EditorFont, src.EditorFontSize
	dst.TermWeight, dst.TermBoldWeight, dst.TermLineHeight, dst.TermSmooth = src.TermWeight, src.TermBoldWeight, src.TermLineHeight, src.TermSmooth
	dst.EditorWeight, dst.EditorBoldWeight, dst.EditorLineHeight, dst.EditorSmooth = src.EditorWeight, src.EditorBoldWeight, src.EditorLineHeight, src.EditorSmooth
	dst.AutoSave, dst.AutoSaveBlurOff, dst.AutoSaveIdleOff, dst.AutoSaveIdleSec = src.AutoSave, src.AutoSaveBlurOff, src.AutoSaveIdleOff, src.AutoSaveIdleSec
	dst.UIFontSize, dst.UIWeight, dst.UIBoldWeight, dst.UISmooth, dst.IconSize = src.UIFontSize, src.UIWeight, src.UIBoldWeight, src.UISmooth, src.IconSize
	dst.ProjectMetaHidden, dst.WorkspaceMetaHidden, dst.FilesPanelShared = src.ProjectMetaHidden, src.WorkspaceMetaHidden, src.FilesPanelShared
	dst.TermCopyOnSelect, dst.TermInlineImagesOff, dst.LinkClickOpens, dst.LinkSwapSystem = src.TermCopyOnSelect, src.TermInlineImagesOff, src.LinkClickOpens, src.LinkSwapSystem
	dst.NotifyOff, dst.BadgeOff, dst.CloseNoConfirm = src.NotifyOff, src.BadgeOff, src.CloseNoConfirm
	dst.DoubleShift, dst.SessionButtonsHidden = src.DoubleShift, src.SessionButtonsHidden
	dst.DefaultSessionView = src.DefaultSessionView
	dst.UsageRemaining, dst.UsageCompact, dst.ImageCheckerOff, dst.UsageSkillsOnly, dst.UsageWebOnly = src.UsageRemaining, src.UsageCompact, src.ImageCheckerOff, src.UsageSkillsOnly, src.UsageWebOnly
	dst.UsageOrder = slices.Clone(src.UsageOrder)
	dst.HistoryByFolder, dst.ChangesByDir, dst.GitInTabBar, dst.DiffExpandUnchanged = src.HistoryByFolder, src.ChangesByDir, src.GitInTabBar, src.DiffExpandUnchanged
	dst.NavigationOrder = slices.Clone(src.NavigationOrder)
	dst.Keys = cloneKeyBindings(src.Keys)
}

func cloneKeyBindings(src map[string][]string) map[string][]string {
	if src == nil {
		return nil
	}
	dst := make(map[string][]string, len(src))
	for id, keys := range src {
		dst[id] = slices.Clone(keys)
	}
	return dst
}
