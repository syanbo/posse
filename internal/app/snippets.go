package app

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/snippets"
	"posse/locales"
)

const (
	snippetsFileName       = snippets.FileName
	snippetsBackupFileName = snippets.BackupFileName
	snippetsPopWidth       = 420
)

type promptSnippet = snippets.Item

// snippetsState 保存常用提示词片段列表及底栏浮层状态，挂载在 windowOwner 上供本机多窗口与远端主机视图共用。
type snippetsState struct {
	loaded          bool
	fromDefault     bool
	corrupt         bool
	loadErr         string
	defaultTag      string
	rev             int64
	seenDaemonRev   atomic.Int64
	fetching        bool
	saving          bool
	items           []promptSnippet
	open            bool
	openSig         *ui.Signal[bool]
	managing        bool
	editing         bool
	editingSig      *ui.Signal[bool]
	uiRev           *ui.Signal[uint64]
	query           string
	querySig        *ui.Signal[string]
	hl              int
	confirmDeleteID string
	needScroll      bool
	scroll          ui.ScrollState
	editID          string
	titleSig        *ui.Signal[string]
	textSig         *ui.Signal[string]
	pinnedSig       *ui.Signal[bool]
	focusEdit       bool
	focusQuery      bool
}

func (st *snippetsState) ensureOpenSig() *ui.Signal[bool] {
	if st.openSig == nil {
		st.openSig = ui.NewSignal(st.open)
	}
	return st.openSig
}

func (st *snippetsState) setOpen(open bool) {
	st.open = open
	if !open {
		st.managing = false
		st.setEditing(false)
		st.editID = ""
		st.confirmDeleteID = ""
		st.saving = false
	}
	if st.openSig != nil && st.openSig.Peek() != open {
		st.openSig.Set(open)
	}
}

func (st *snippetsState) ensureEditingSig() *ui.Signal[bool] {
	if st.editingSig == nil {
		st.editingSig = ui.NewSignal(st.editing)
	}
	return st.editingSig
}

func (st *snippetsState) setEditing(editing bool) {
	st.editing = editing
	if st.editingSig != nil && st.editingSig.Peek() != editing {
		st.editingSig.Set(editing)
	}
}

func (st *snippetsState) ensureRev() *ui.Signal[uint64] {
	if st.uiRev == nil {
		st.uiRev = ui.NewSignal(uint64(0))
	}
	return st.uiRev
}

func (st *snippetsState) bump() {
	if st.uiRev != nil {
		st.uiRev.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (st *snippetsState) ensureQuerySig() *ui.Signal[string] {
	if st.querySig == nil {
		st.querySig = ui.NewSignal(st.query)
	}
	return st.querySig
}

func (st *snippetsState) ensureEditSigs() {
	if st.titleSig == nil {
		st.titleSig = ui.NewSignal("")
	}
	if st.textSig == nil {
		st.textSig = ui.NewSignal("")
	}
	if st.pinnedSig == nil {
		st.pinnedSig = ui.NewSignal(false)
	}
}

func defaultPromptSnippets(l locales.Messages) []promptSnippet {
	return snippets.DefaultItems(l)
}

func loadPromptSnippets(home string, l locales.Messages) []promptSnippet {
	items, _, _, _ := snippets.LoadDetail(home, l)
	return items
}

func (a *app) snippetsOwner() *snippetsState {
	return &a.windowOwner().snippets
}

// localSnippetsClient 返回本机常驻进程客户端（远端主机视图仍读写本机个人片段库）。
func (a *app) localSnippetsClient() *client.Client {
	owner := a.windowOwner()
	if owner == nil || owner.c == nil || owner.c.Remote {
		return nil
	}
	return owner.c
}

func (a *app) snippetsLocale() string {
	if ui.InWindow() {
		if loc := ui.Current().Locale(); loc != "" {
			return loc
		}
	}
	if L().SnippetsTitle() == "Snippets" {
		return "en"
	}
	return "zh-Hans"
}

func (a *app) ensureSnippetsLoaded(l locales.Messages) *snippetsState {
	st := a.snippetsOwner()
	if !st.loaded {
		items, rev, fromDefault, err := snippets.LoadDetail(a.windowOwner().home, l)
		st.items = items
		st.rev = rev
		st.seenDaemonRev.Store(rev)
		st.fromDefault = fromDefault
		st.defaultTag = l.SnippetsDefaultReviewTitle()
		st.loaded = true
		if err != nil {
			st.corrupt = true
			st.loadErr = snippetsFileName + ": " + err.Error()
		} else {
			st.corrupt = false
			st.loadErr = ""
		}
	} else if st.fromDefault && st.defaultTag != l.SnippetsDefaultReviewTitle() {
		st.items = defaultPromptSnippets(l)
		st.defaultTag = l.SnippetsDefaultReviewTitle()
	}
	return st
}

// noteSnippetsRevFromPoll 在轮询协程中检测到本机常驻进程片段版本号变化时触发静默拉取，只推进局部 uiRev，不调全局 markDirty。
func (a *app) noteSnippetsRevFromPoll(daemonRev int64) {
	if daemonRev <= 0 {
		return
	}
	owner := a.windowOwner()
	st := &owner.snippets
	if st.seenDaemonRev.Load() == daemonRev {
		return
	}
	st.seenDaemonRev.Store(daemonRev)
	owner.update(func() {
		owner.refreshSnippetsFromDaemon()
	})
}

func (a *app) refreshSnippetsFromDaemon() {
	c := a.localSnippetsClient()
	if c == nil {
		return
	}
	owner := a.windowOwner()
	st := &owner.snippets
	if st.fetching {
		return
	}
	st.fetching = true
	loc := a.snippetsLocale()
	go func() {
		ctx, cancel := context.WithTimeout(owner.windowContext(), 3*time.Second)
		var res snippets.ListResult
		err := c.Call(ctx, "snippets.list", map[string]any{"locale": loc}, &res)
		cancel()
		owner.update(func() {
			st.fetching = false
			if err != nil {
				return
			}
			a.applySnippetsListResult(st, res)
		})
	}()
}

func (a *app) applySnippetsListResult(st *snippetsState, res snippets.ListResult) {
	prevID := ""
	if filtered := filterPromptSnippets(st.items, st.query); st.hl >= 0 && st.hl < len(filtered) {
		prevID = filtered[st.hl].ID
	}
	st.items = snippets.NormalizeOrder(res.Items)
	st.rev = res.Rev
	st.seenDaemonRev.Store(res.Rev)
	st.fromDefault = res.FromDefault
	st.corrupt = res.Corrupt
	st.loadErr = res.LoadErr
	st.loaded = true
	st.defaultTag = L().SnippetsDefaultReviewTitle()
	if st.confirmDeleteID != "" && !slices.ContainsFunc(st.items, func(it promptSnippet) bool { return it.ID == st.confirmDeleteID }) {
		st.confirmDeleteID = ""
	}
	if prevID != "" {
		filtered := filterPromptSnippets(st.items, st.query)
		if idx := slices.IndexFunc(filtered, func(it promptSnippet) bool { return it.ID == prevID }); idx >= 0 {
			st.hl = idx
		}
	}
	st.bump()
}

func (a *app) closeSnippets() {
	st := a.snippetsOwner()
	if !st.open && !st.editing {
		return
	}
	st.setOpen(false)
}

// toggleSnippets 开关底栏左下角的常用片段浮层，供底栏按钮、全局快捷键（⌘;）与命令面板共用。
func (a *app) toggleSnippets() {
	st := a.ensureSnippetsLoaded(L())
	if st.open {
		a.closeSnippets()
		a.markDirty()
		return
	}
	// 与分支弹窗、右侧抽屉、活跃会话底栏浮层、设备浮层及讨论室上下文浮层互斥
	a.branchPop = nil
	if a.state.RightPanel != "" {
		a.state.RightPanel = ""
		a.saveState()
	}
	for _, cv := range a.cardViews {
		if cv != nil && cv.comp.openPop != chatPopNone {
			cv.closeFooterPop()
		}
	}
	owner := a.windowOwner()
	if owner.pluginDev.popOpen {
		owner.pluginDev.popOpen = false
		owner.markDeviceDirty()
	}
	for _, ds := range owner.disc.dockStates {
		if ds != nil && ds.ctxOpen {
			ds.closeContextPop()
		}
	}
	if a != owner {
		for _, ds := range a.disc.dockStates {
			if ds != nil && ds.ctxOpen {
				ds.closeContextPop()
			}
		}
	}
	if st.corrupt {
		st.loaded = false
	}
	st = a.ensureSnippetsLoaded(L())
	if st.loadErr != "" {
		a.err = st.loadErr
	}
	st.setEditing(false)
	st.editID = ""
	st.confirmDeleteID = ""
	st.query = ""
	if st.querySig != nil {
		st.querySig.Set("")
	}
	st.hl = 0
	st.scroll = ui.ScrollState{}
	st.needScroll = false
	st.focusQuery = true
	st.setOpen(true)
	st.bump()
	a.refreshSnippetsFromDaemon()
	a.markDirty()
}

func (a *app) persistSnippetsLocal(st *snippetsState) bool {
	home := a.windowOwner().home
	if st.corrupt {
		if err := snippets.BackupCorrupt(home); err != nil {
			a.err = err.Error()
			a.markDirty()
			return false
		}
	}
	nextRev := st.rev + 1
	if err := snippets.Save(home, nextRev, st.items); err != nil {
		a.err = err.Error()
		a.markDirty()
		return false
	}
	st.rev = nextRev
	st.seenDaemonRev.Store(nextRev)
	st.corrupt = false
	st.loadErr = ""
	return true
}

func (a *app) startEditSnippet(it *promptSnippet) {
	st := a.ensureSnippetsLoaded(L())
	st.ensureEditSigs()
	st.confirmDeleteID = ""
	if it != nil {
		st.editID = it.ID
		st.titleSig.Set(it.Title)
		st.textSig.Set(it.Text)
		st.pinnedSig.Set(it.Pinned)
	} else {
		st.editID = ""
		st.titleSig.Set("")
		st.textSig.Set("")
		st.pinnedSig.Set(false)
	}
	st.focusEdit = true
	st.setEditing(true)
	st.bump()
}

func (a *app) cancelEditSnippet() {
	st := a.snippetsOwner()
	st.editID = ""
	st.saving = false
	st.focusQuery = true
	st.setEditing(false)
	st.bump()
}

func (a *app) saveEditSnippet() bool {
	st := a.ensureSnippetsLoaded(L())
	st.ensureEditSigs()
	if st.saving {
		return false
	}
	title := strings.TrimSpace(st.titleSig.Peek())
	text := strings.TrimSpace(st.textSig.Peek())
	pinned := st.pinnedSig.Peek()
	if text == "" {
		return false
	}

	if c := a.localSnippetsClient(); c != nil {
		owner := a.windowOwner()
		editID := st.editID
		loc := a.snippetsLocale()
		st.saving = true
		st.bump()
		go func() {
			ctx, cancel := context.WithTimeout(owner.windowContext(), 5*time.Second)
			var res snippets.MutateResult
			err := c.Call(ctx, "snippets.save", map[string]any{
				"id":     editID,
				"title":  title,
				"text":   text,
				"pinned": pinned,
				"locale": loc,
			}, &res)
			cancel()
			owner.update(func() {
				st.saving = false
				if err != nil {
					owner.err = err.Error()
					st.bump()
					owner.markDirty()
					return
				}
				st.items = snippets.NormalizeOrder(res.Items)
				st.rev = res.Rev
				st.seenDaemonRev.Store(res.Rev)
				st.fromDefault = false
				st.corrupt = false
				st.loadErr = ""
				st.editID = ""
				st.hl = 0
				if res.Item != nil {
					if idx := slices.IndexFunc(filterPromptSnippets(st.items, st.query), func(it promptSnippet) bool { return it.ID == res.Item.ID }); idx >= 0 {
						st.hl = idx
					}
				}
				st.scroll = ui.ScrollState{}
				st.needScroll = true
				st.focusQuery = true
				st.setEditing(false)
				st.bump()
			})
		}()
		return true
	}

	// 离线/无常驻进程（如纯 UI 单元测试）直接原子写盘
	prevItems := slices.Clone(st.items)
	prevFromDefault := st.fromDefault
	nextItems, saved, err := snippets.Upsert(st.items, st.fromDefault, st.editID, title, text, pinned)
	if err != nil {
		a.err = err.Error()
		a.markDirty()
		return false
	}
	st.items = nextItems
	st.fromDefault = false
	if !a.persistSnippetsLocal(st) {
		st.items = prevItems
		st.fromDefault = prevFromDefault
		return false
	}
	st.editID = ""
	st.hl = 0
	if idx := slices.IndexFunc(filterPromptSnippets(st.items, st.query), func(it promptSnippet) bool { return it.ID == saved.ID }); idx >= 0 {
		st.hl = idx
	}
	st.scroll = ui.ScrollState{}
	st.needScroll = true
	st.focusQuery = true
	st.setEditing(false)
	st.bump()
	return true
}

func (a *app) togglePinSnippet(id string) {
	st := a.ensureSnippetsLoaded(L())
	idx := slices.IndexFunc(st.items, func(it promptSnippet) bool { return it.ID == id })
	if idx < 0 {
		return
	}
	it := st.items[idx]
	nextPinned := !it.Pinned
	st.confirmDeleteID = ""

	if c := a.localSnippetsClient(); c != nil {
		owner := a.windowOwner()
		loc := a.snippetsLocale()
		go func() {
			ctx, cancel := context.WithTimeout(owner.windowContext(), 5*time.Second)
			var res snippets.MutateResult
			err := c.Call(ctx, "snippets.save", map[string]any{
				"id":     it.ID,
				"title":  it.Title,
				"text":   it.Text,
				"pinned": nextPinned,
				"locale": loc,
			}, &res)
			cancel()
			owner.update(func() {
				if err != nil {
					owner.err = err.Error()
					owner.markDirty()
					return
				}
				st.items = snippets.NormalizeOrder(res.Items)
				st.rev = res.Rev
				st.seenDaemonRev.Store(res.Rev)
				st.fromDefault = false
				if pos := slices.IndexFunc(filterPromptSnippets(st.items, st.query), func(x promptSnippet) bool { return x.ID == it.ID }); pos >= 0 {
					st.hl = pos
					st.needScroll = true
				}
				st.bump()
			})
		}()
		return
	}

	prevItems := slices.Clone(st.items)
	prevFromDefault := st.fromDefault
	nextItems, _, err := snippets.Upsert(st.items, st.fromDefault, it.ID, it.Title, it.Text, nextPinned)
	if err != nil {
		return
	}
	st.items = nextItems
	st.fromDefault = false
	if !a.persistSnippetsLocal(st) {
		st.items = prevItems
		st.fromDefault = prevFromDefault
		return
	}
	if pos := slices.IndexFunc(filterPromptSnippets(st.items, st.query), func(x promptSnippet) bool { return x.ID == it.ID }); pos >= 0 {
		st.hl = pos
		st.needScroll = true
	}
	st.bump()
}

func (a *app) moveSnippet(id string, delta int) {
	st := a.ensureSnippetsLoaded(L())
	st.confirmDeleteID = ""
	nextItems, ok := snippets.Move(st.items, id, delta)
	if !ok {
		return
	}
	if c := a.localSnippetsClient(); c != nil {
		owner := a.windowOwner()
		loc := a.snippetsLocale()
		ids := make([]string, len(nextItems))
		for i, it := range nextItems {
			ids[i] = it.ID
		}
		go func() {
			ctx, cancel := context.WithTimeout(owner.windowContext(), 5*time.Second)
			var res snippets.MutateResult
			err := c.Call(ctx, "snippets.reorder", map[string]any{
				"ids":    ids,
				"locale": loc,
			}, &res)
			cancel()
			owner.update(func() {
				if err != nil {
					owner.err = err.Error()
					owner.markDirty()
					return
				}
				st.items = snippets.NormalizeOrder(res.Items)
				st.rev = res.Rev
				st.seenDaemonRev.Store(res.Rev)
				st.fromDefault = false
				if pos := slices.IndexFunc(filterPromptSnippets(st.items, st.query), func(x promptSnippet) bool { return x.ID == id }); pos >= 0 {
					st.hl = pos
					st.needScroll = true
				}
				st.bump()
			})
		}()
		return
	}

	prevItems := slices.Clone(st.items)
	prevFromDefault := st.fromDefault
	st.items = nextItems
	st.fromDefault = false
	if !a.persistSnippetsLocal(st) {
		st.items = prevItems
		st.fromDefault = prevFromDefault
		return
	}
	if pos := slices.IndexFunc(filterPromptSnippets(st.items, st.query), func(x promptSnippet) bool { return x.ID == id }); pos >= 0 {
		st.hl = pos
		st.needScroll = true
	}
	st.bump()
}

func (a *app) deleteSnippet(id string) {
	st := a.ensureSnippetsLoaded(L())
	st.confirmDeleteID = ""

	if c := a.localSnippetsClient(); c != nil {
		owner := a.windowOwner()
		loc := a.snippetsLocale()
		go func() {
			ctx, cancel := context.WithTimeout(owner.windowContext(), 5*time.Second)
			var res snippets.MutateResult
			err := c.Call(ctx, "snippets.delete", map[string]any{
				"id":     id,
				"locale": loc,
			}, &res)
			cancel()
			owner.update(func() {
				if err != nil {
					owner.err = err.Error()
					owner.markDirty()
					return
				}
				st.items = snippets.NormalizeOrder(res.Items)
				st.rev = res.Rev
				st.seenDaemonRev.Store(res.Rev)
				st.fromDefault = false
				if st.hl >= len(st.items) {
					st.hl = max(0, len(st.items)-1)
				}
				st.focusQuery = true
				st.bump()
			})
		}()
		return
	}

	prevItems := slices.Clone(st.items)
	prevFromDefault := st.fromDefault
	st.items, _ = snippets.Delete(st.items, id)
	st.fromDefault = false
	if !a.persistSnippetsLocal(st) {
		st.items = prevItems
		st.fromDefault = prevFromDefault
		return
	}
	if st.hl >= len(st.items) {
		st.hl = max(0, len(st.items)-1)
	}
	st.focusQuery = true
	st.bump()
}

func filterPromptSnippets(items []promptSnippet, query string) []promptSnippet {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return items
	}
	out := make([]promptSnippet, 0, len(items))
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Title), q) || strings.Contains(strings.ToLower(it.Text), q) {
			out = append(out, it)
		}
	}
	return out
}

func snippetDisplayTitle(it promptSnippet) string {
	if t := strings.TrimSpace(it.Title); t != "" {
		return t
	}
	line, _, _ := strings.Cut(strings.TrimSpace(it.Text), "\n")
	return strings.TrimSpace(line)
}

func snippetDisplayPreview(it promptSnippet) string {
	text := strings.TrimSpace(it.Text)
	if strings.TrimSpace(it.Title) == "" {
		_, rest, ok := strings.Cut(text, "\n")
		if !ok {
			return ""
		}
		text = strings.TrimSpace(rest)
	}
	return strings.ReplaceAll(text, "\n", " ")
}

type snippetTargetKind uint8

const (
	snippetTargetNone snippetTargetKind = iota
	snippetTargetTerminal
	snippetTargetChat
	snippetTargetDiscussion
)

type snippetTarget struct {
	kind       snippetTargetKind
	view       *termView
	card       *sessionCardView
	info       *terminalInfo
	ws         *workspace
	col        int
	disc       bool
	discKey    string
	discDetail *discDetail
	syncToLark bool
}

func snippetTermInfoLive(ti *terminalInfo) bool {
	return ti != nil && ti.Running && !ti.Parked && !ti.Lost
}

func snippetTermViewUsable(tv *termView) bool {
	if tv == nil || tv.term == nil {
		return false
	}
	if tv.conn != nil {
		if exited, _ := tv.conn.Exited(); exited || tv.conn.OpenErr() != nil {
			return false
		}
	}
	return true
}

func (t snippetTarget) canDeliver(req appRequest) bool {
	switch t.kind {
	case snippetTargetTerminal:
		return req.canWrite() &&
			t.view != nil &&
			snippetTermViewUsable(t.view) &&
			!t.view.term.ReadOnly() &&
			snippetTermInfoLive(t.info)
	case snippetTargetChat:
		return req.canWrite() &&
			t.card != nil &&
			t.card.usingChatStore() &&
			snippetTermInfoLive(t.info)
	case snippetTargetDiscussion:
		return req.canWrite() && t.discDetail != nil && t.discDetail.writable()
	default:
		return false
	}
}

func (a *app) resolveSnippetTarget() snippetTarget {
	if roomKey := a.activeDiscKey(); roomKey != "" {
		sub, hasSub := a.activeDiscSubTab(a.disc.tabStates[roomKey])
		if hasSub {
			// 内嵌文档/Diff 子标签激活时主界面并非聊天输入框，禁止盲发给后台机器人。
			if sub.termID == "" {
				return snippetTarget{col: -1, disc: true}
			}
			w, ti := a.findTerminal(sub.termID)
			if !snippetTermInfoLive(ti) {
				return snippetTarget{info: ti, ws: w, col: -1, disc: true}
			}
			if tv := a.activeDiscTermView(ti.ID); tv != nil && a.skillTargetViewLive(tv) && snippetTermViewUsable(tv) {
				return snippetTarget{kind: snippetTargetTerminal, view: tv, info: ti, ws: w, col: -1, disc: true}
			}
			return snippetTarget{info: ti, ws: w, col: -1, disc: true}
		}
		// 机器人主聊天页：严格校验焦点群聊匹配且可写、当前不在发送中
		if a == a.windowOwner() && a.disc.sel == roomKey && !a.disc.sending {
			if d := a.discDetailFor(roomKey); d != nil && d.writable() {
				syncLark := d.info.Lark && d.info.LarkChatType == "group" && a.disc.syncToLark
				return snippetTarget{
					kind:       snippetTargetDiscussion,
					col:        -1,
					disc:       true,
					discKey:    roomKey,
					discDetail: d,
					syncToLark: syncLark,
				}
			}
		}
		return snippetTarget{col: -1, disc: true}
	}
	if !a.workspaceModule() {
		return snippetTarget{col: -1}
	}
	w := a.workspace(a.selected)
	if w == nil {
		return snippetTarget{col: -1}
	}
	cur := a.currentTerminal(w)
	if snippetTermInfoLive(cur) {
		// 处于带交互输入卡的 B 面对话视图时直接投递给对话输入框/队列，不再强制切回终端 PTY。
		if a.isCardMode(cur.ID) {
			if cv := a.cardViews[cur.ID]; cv != nil && cv.usingChatStore() {
				col := a.colOf(cur.ID)
				if col < 0 && a.pane >= 0 && a.pane < len(a.cols) {
					col = a.pane
				}
				return snippetTarget{kind: snippetTargetChat, card: cv, info: cur, ws: w, col: col}
			}
		}
		if a.pane >= 0 && a.pane < len(a.panes) {
			if tv := a.panes[a.pane]; tv != nil && tv.id == cur.ID && a.live(tv) && snippetTermViewUsable(tv) {
				return snippetTarget{kind: snippetTargetTerminal, view: tv, info: cur, ws: w, col: a.pane}
			}
		}
		for i, tv := range a.panes {
			if tv != nil && tv.id == cur.ID && a.live(tv) && snippetTermViewUsable(tv) {
				return snippetTarget{kind: snippetTargetTerminal, view: tv, info: cur, ws: w, col: i}
			}
		}
	}
	// 分栏焦点停在文档或网页标签、原 activeTerm 未挂载时，先找其他分栏可见的对话视图，再回退到存活终端 PTY。
	for i, col := range a.cols {
		if col.active == "" || strings.HasPrefix(col.active, "file:") || strings.HasPrefix(col.active, "web:") {
			continue
		}
		for j := range w.Terminals {
			ti := &w.Terminals[j]
			if ti.ID == col.active && a.isOpenTab(*ti) && snippetTermInfoLive(ti) && a.isCardMode(ti.ID) {
				if cv := a.cardViews[ti.ID]; cv != nil && cv.usingChatStore() {
					return snippetTarget{kind: snippetTargetChat, card: cv, info: ti, ws: w, col: i}
				}
			}
		}
	}
	for i, tv := range a.panes {
		if tv == nil || !a.live(tv) || !snippetTermViewUsable(tv) {
			continue
		}
		for j := range w.Terminals {
			ti := &w.Terminals[j]
			if ti.ID == tv.id && a.isOpenTab(*ti) && snippetTermInfoLive(ti) {
				return snippetTarget{kind: snippetTargetTerminal, view: tv, info: ti, ws: w, col: i}
			}
		}
	}
	return snippetTarget{info: cur, ws: w, col: -1}
}

func (a *app) focusSnippetTarget(tv *termView, ws *workspace, termID string, col int, disc bool) {
	if termID != "" && a.isCardMode(termID) {
		a.setCardMode(termID, false)
	}
	if disc {
		a.focusSkillTargetView(tv)
		return
	}
	if ws != nil && a.splitShown() && col >= 0 && col != a.pane {
		a.focusColumn(ws, col, false)
	}
	a.focusSkillTargetView(tv)
}

func prepareSnippetPasteText(tv *termView, rawClean string) string {
	if !tv.term.BracketedPaste() && strings.Contains(rawClean, "\n") {
		return flattenTerminalLine(rawClean)
	}
	return rawClean
}

func (a *app) canCommitSnippetTarget(m locales.Messages, tv *termView, termID string, wantGen int64, requireAgent, reportErr bool) (*workspace, *terminalInfo, bool) {
	if !a.skillTargetViewLive(tv) || !snippetTermViewUsable(tv) || tv.term.ReadOnly() {
		if reportErr {
			a.err = m.SnippetsNoTerminal()
			a.markDirty()
		}
		return nil, nil, false
	}
	w, ti := a.findTerminal(termID)
	if !snippetTermInfoLive(ti) {
		if reportErr {
			a.err = m.SnippetsNoTerminal()
			a.markDirty()
		}
		return nil, nil, false
	}
	if requireAgent && ti.Agent == "" {
		if reportErr {
			a.err = m.SnippetsNoTerminal()
			a.markDirty()
		}
		return nil, nil, false
	}
	if wantGen != 0 && ti.RunGen != 0 && ti.RunGen != wantGen {
		if reportErr {
			a.err = m.SnippetsNoTerminal()
			a.markDirty()
		}
		return nil, nil, false
	}
	if ti.AgentState != nil && ti.AgentState.Status == agent.StatusWaiting {
		if reportErr {
			a.err = m.CheatsheetAgentWaiting(agentTitle(ti.Agent))
			a.markDirty()
		}
		return nil, nil, false
	}
	return w, ti, true
}

// applySnippet 将片段填入当前焦点终端或机器人对话输入框；send 为真时额外提交发送。
// 普通 shell 直接发送前弹确认框防误执行命令；开启飞书群同步的机器人对话直接发送前弹确认框防外泄；agent 等待审批态拦截发送。
func (a *app) applySnippet(m locales.Messages, item promptSnippet, send bool) {
	req := a.request()
	if !req.mayWrite() {
		a.closeSnippets()
		a.markDirty()
		return
	}
	target := a.resolveSnippetTarget()
	if !target.canDeliver(req) {
		a.closeSnippets()
		a.err = m.SnippetsNoTerminal()
		a.markDirty()
		return
	}
	rawClean := sanitizeForTerminal(item.Text)
	if rawClean == "" {
		a.closeSnippets()
		a.markDirty()
		return
	}

	if target.kind == snippetTargetChat {
		a.closeSnippets()
		if !send {
			a.insertChatSnippet(target.ws, target.info.ID, target.card, target.col, rawClean)
		} else {
			a.sendChatSnippetDirect(target.ws, target.info.ID, target.card, target.col, rawClean)
		}
		a.markDirty()
		return
	}

	if target.kind == snippetTargetDiscussion {
		d := target.discDetail
		if !send {
			a.closeSnippets()
			a.insertDiscSnippet(target.discKey, rawClean)
			a.markDirty()
			return
		}
		commitDisc := func() {
			if !req.mayWrite() {
				return
			}
			live := a.discDetailFor(target.discKey)
			if live == nil || !live.writable() || a.windowOwner().disc.sel != target.discKey {
				return
			}
			a.sendDiscSnippetDirect(live, rawClean)
			a.markDirty()
		}
		if target.syncToLark {
			a.closeSnippets()
			label := strings.TrimSpace(d.info.Title)
			if label == "" {
				label = m.GroupChatTitle()
			}
			a.confirm(
				m.SnippetsSendLarkTitle(),
				m.SnippetsSendLarkBody(label),
				m.SnippetsSend(),
				commitDisc,
			)
			a.markDirty()
			return
		}
		a.closeSnippets()
		commitDisc()
		return
	}

	tv := target.view
	term := target.info
	if !send {
		a.closeSnippets()
		a.pasteAndSubmitTermView(tv, term.Agent, prepareSnippetPasteText(tv, rawClean), agent.SendInput, false,
			func() { a.focusSnippetTarget(tv, target.ws, term.ID, target.col, target.disc) },
			nil,
		)
		a.markDirty()
		return
	}
	if term.AgentState != nil && term.AgentState.Status == agent.StatusWaiting {
		a.closeSnippets()
		a.err = m.CheatsheetAgentWaiting(agentTitle(term.Agent))
		a.markDirty()
		return
	}
	termID := term.ID
	wantGen := term.RunGen
	requireAgent := term.Agent != ""
	disc := target.disc
	commitSend := func() {
		if !req.mayWrite() {
			return
		}
		w, liveTerm, ok := a.canCommitSnippetTarget(m, tv, termID, wantGen, requireAgent, true)
		if !ok {
			return
		}
		col := -1
		if !disc {
			col = slices.Index(a.panes[:], tv)
		}
		a.pasteAndSubmitTermView(tv, liveTerm.Agent, prepareSnippetPasteText(tv, rawClean), agent.SendInput, true,
			func() { a.focusSnippetTarget(tv, w, liveTerm.ID, col, disc) },
			func() bool {
				if !req.canWrite() {
					return false
				}
				_, _, ok := a.canCommitSnippetTarget(m, tv, termID, wantGen, requireAgent, true)
				return ok
			},
		)
		a.markDirty()
	}
	if term.Agent == "" {
		a.closeSnippets()
		label := termTitle(*term)
		if label == "" {
			label = m.TermName()
		}
		a.confirm(
			m.SnippetsSendShellTitle(),
			m.SnippetsSendShellBody(label),
			m.SnippetsSend(),
			commitSend,
		)
		a.markDirty()
		return
	}
	a.closeSnippets()
	commitSend()
}

// snippetsButton 是底栏最左端、Git 分支按钮之前的常用片段入口，点开左下角上浮面板。
func (a *app) snippetsButton() {
	st := a.ensureSnippetsLoaded(L())
	openSig := st.ensureOpenSig()
	ui.Watch(openSig.Get, func(on, _ bool) {
		if st.open != on {
			st.open = on
			if !on {
				st.managing = false
				st.setEditing(false)
				st.editID = ""
				st.confirmDeleteID = ""
			}
			a.markDirty()
		}
	})
	labelFn := func() string {
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return L().SnippetsTitle()
	}
	b := ui.Row().Key("snippets-btn").Style(
		s.Height(sz(24)),
		s.Padding(0, 6, 0, chipPad),
		s.Gap(4),
		s.Radius(rRow),
		s.Align(s.Center),
		s.NoShrink(true),
		s.Dynamic(func() s.Attr {
			_, p := curPalette()
			if openSig.Get() {
				return s.Background(p.tint)
			}
			return s.Of(s.Background(s.Transparent), s.Hover(s.Background(p.wash)))
		}),
		hoverColorTransition,
	)
	tooltipFn := func() string {
		a.sigs.track()
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return a.withKey(L().SnippetsTitle(), "toggleSnippets")
	}
	b.Role(ui.RoleButton).Label(labelFn).Tooltip(tooltipFn)
	b.OnHover(func(in bool) {
		a.overPanelButton = in
	})
	b.Children(func() {
		ui.Icon(iconSnippets).Style(
			s.FontSize(fsBody),
			s.NoShrink(true),
			s.TextColor(func() s.Color {
				_ = curTheme()
				if openSig.Get() {
					return s.Palette.Accent
				}
				return s.Palette.TextMuted
			}),
		)
	})
	b.OnClick(func() {
		a.toggleSnippets()
	})
	ui.PopoverBase(b, openSig, func(panel ui.Element) {
		a.snippetsPanel(floatingStatic(panel))
	}, ui.Placement{Side: ui.SideTop, Align: s.Start, Offset: 6})
}

func (a *app) snippetsPanel(panel ui.Element) {
	st := a.ensureSnippetsLoaded(L())
	modeSig := st.ensureEditingSig()
	panel.Style(s.Width(snippetsPopWidth), s.MaxHeight(540), s.Padding(8), s.Gap(6))
	ui.DynamicOn(modeSig.Get, func(editing bool) {
		a.sigs.inBuild++
		defer func() { a.sigs.inBuild-- }()
		if editing {
			a.snippetsEditView(st)
			return
		}
		a.snippetsListView(st)
	})
}

func (a *app) snippetsListView(st *snippetsState) {
	rev := st.ensureRev()
	qSig := st.ensureQuerySig()
	var searchIn *ui.TextInputElement
	onQueryChanged := func() {
		st.query = qSig.Peek()
		st.hl = 0
		st.confirmDeleteID = ""
		st.scroll = ui.ScrollState{}
		st.needScroll = true
		st.bump()
	}
	placeholderFn := func() string {
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return L().SnippetsSearchPlaceholder()
	}

	moveSelection := func(delta int) {
		a.ensureSnippetsLoaded(L())
		filtered := filterPromptSnippets(st.items, st.query)
		if len(filtered) == 0 {
			return
		}
		cur := st.hl
		if cur < 0 {
			cur = 0
		}
		next := min(max(cur+delta, 0), len(filtered)-1)
		if next != st.hl || st.confirmDeleteID != "" {
			st.hl = next
			st.confirmDeleteID = ""
			st.needScroll = true
			st.bump()
		}
	}
	applySelected := func(send bool) {
		if st.managing || st.confirmDeleteID != "" {
			return
		}
		l := L()
		a.ensureSnippetsLoaded(l)
		if !a.resolveSnippetTarget().canDeliver(a.request()) {
			return
		}
		filtered := filterPromptSnippets(st.items, st.query)
		if st.hl >= 0 && st.hl < len(filtered) {
			a.applySnippet(l, filtered[st.hl], send)
		}
	}
	editSelected := func() {
		a.ensureSnippetsLoaded(L())
		filtered := filterPromptSnippets(st.items, st.query)
		if st.hl >= 0 && st.hl < len(filtered) {
			it := filtered[st.hl]
			a.startEditSnippet(&it)
		}
	}

	// 快捷键统一挂在浮层根容器，焦点移出搜索框后仍可拦截 Cmd+N / Cmd+E / Cmd+Enter，避免穿透到全局工作区快捷键。
	root := ui.Column().Style(s.Gap(6)).
		OverlayShortcut(0, ui.KeyEscape, func() {
			if st.confirmDeleteID != "" {
				st.confirmDeleteID = ""
				st.bump()
				return
			}
			if st.managing {
				st.managing = false
				st.bump()
				return
			}
			a.closeSnippets()
			a.markDirty()
		}).
		OverlayShortcut(ui.Cmd, ui.KeyN, func() {
			a.startEditSnippet(nil)
		}).
		OverlayShortcut(ui.Cmd, ui.KeyE, func() {
			editSelected()
		}).
		OverlayShortcut(ui.Cmd, ui.KeyEnter, func() {
			applySelected(true)
		}).
		OverlayShortcut(0, ui.KeyDown, func() {
			moveSelection(1)
		}).
		OverlayShortcut(0, ui.KeyUp, func() {
			moveSelection(-1)
		}).
		OverlayShortcut(0, ui.KeyEnter, func() {
			applySelected(false)
		})

	root.Children(func() {
		// 顶栏搜索框保持稳定挂载，不放入下方列表 Dynamic，避免键入或后台同步刷新时销毁重建打断 IME 组合态。
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
				searchIn = fieldBox(qSig, &st.query, "", 0, 0, true, nil, onQueryChanged)
				searchIn.Placeholder(placeholderFn)
				searchIn.Element.Key("snippets-search").Label(placeholderFn)
				if st.focusQuery {
					searchIn.AutoFocus()
					st.focusQuery = false
				}
				searchIn.OnChange(onQueryChanged)
				searchIn.OnShortcut(0, ui.KeyDown, func() { moveSelection(1) })
				searchIn.OnShortcut(0, ui.KeyUp, func() { moveSelection(-1) })
				searchIn.OnShortcut(ui.Cmd, ui.KeyEnter, func() { applySelected(true) })
				searchIn.OnSubmit(func() { applySelected(false) })
			})
			ui.Dynamic(func() {
				rev.Get()
				if ui.InWindow() {
					_ = currentTheme(ui.Current())
					_ = ui.Current().Locale()
				}
				l := L()
				_, p := curPalette()
				manageLabel := l.SnippetsManage()
				if st.managing {
					manageLabel = l.SnippetsExitManage()
				}
				manageBtn := quietIconButton(iconSettings, manageLabel, sz(30), smallIcon()).
					Key("snippets-manage").
					Tooltip(manageLabel).
					Checked(st.managing).
					Style(s.Radius(rControl))
				if st.managing {
					manageBtn.Style(
						s.Background(p.tint),
						s.TextColor(s.Palette.Accent),
						s.Hover(s.Background(p.tint), s.TextColor(s.Palette.Accent)),
					)
				} else {
					manageBtn.Style(
						s.Background(p.fill),
						s.TextColor(s.Palette.TextMuted),
						s.Hover(s.Background(p.fillHi), s.TextColor(s.Palette.Text)),
					)
				}
				manageBtn.OnClick(func() {
					st.managing = !st.managing
					st.confirmDeleteID = ""
					st.bump()
				})

				tip := l.SnippetsNew() + " " + shortcutText(ui.Cmd, ui.KeyN)
				addBtn := quietIconButton(iconPlus, l.SnippetsNew(), sz(30), smallIcon()).
					Key("snippets-new").
					Tooltip(tip).
					Style(
						s.Radius(rControl),
						s.Background(p.fill),
						s.TextColor(s.Palette.Accent),
						s.Hover(s.Background(p.fillHi), s.TextColor(s.Palette.Accent)),
					)
				addBtn.OnClick(func() {
					a.startEditSnippet(nil)
				})
			})
		})

		ui.Dynamic(func() {
			rev.Get()
			a.sigs.statusSig().Get()
			a.sigs.cardModeSig().Get()
			if ui.InWindow() {
				c := ui.Current()
				_ = currentTheme(c)
				_ = c.Locale()
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()

			l := L()
			a.ensureSnippetsLoaded(l)
			_, p := curPalette()
			target := a.resolveSnippetTarget()
			canDeliver := target.canDeliver(a.request())
			searching := strings.TrimSpace(st.query) != ""
			filtered := filterPromptSnippets(st.items, st.query)
			if !canDeliver {
				ui.Text(l.SnippetsNoTarget()).Style(
					s.FontSize(fsSmall),
					s.TextColor(s.Palette.TextMuted),
					s.Padding(0, 4),
				)
			}

			if len(filtered) == 0 {
				st.hl = -1
			} else if st.hl < 0 {
				st.hl = 0
			} else if st.hl >= len(filtered) {
				st.hl = len(filtered) - 1
			}

			if len(filtered) == 0 {
				msg := l.SnippetsEmpty()
				msgColor := s.Palette.TextMuted
				if searching {
					msg = l.SnippetsNoMatch()
				} else if st.loadErr != "" {
					msg = st.loadErr
					msgColor = s.Palette.Danger
				}
				ui.Column().Style(s.Padding(20, 8), s.Align(s.Center), s.Gap(4)).Children(func() {
					ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(msgColor))
				})
			} else {
				ui.ScrollView().TrackScroll(&st.scroll).Style(s.Grow(1), s.Shrink(1), s.MinHeight(0), s.MaxHeight(412), s.Margin(0, -8)).Children(func() {
					ui.Column().Style(s.Gap(2), s.Padding(0, 12, 0, 8)).Children(func() {
						for i, item := range filtered {
							it := item
							idx := i

							title := snippetDisplayTitle(it)
							preview := snippetDisplayPreview(it)
							selected := idx == st.hl
							confirming := st.confirmDeleteID == it.ID
							canMoveUp := !searching && idx > 0 && filtered[idx-1].Pinned == it.Pinned
							canMoveDown := !searching && idx+1 < len(filtered) && filtered[idx+1].Pinned == it.Pinned

							row := ui.Row().Key(it.ID).Style(
								s.Padding(6, 8),
								s.Gap(8),
								s.Radius(rRow),
								s.Align(s.Center),
								hoverColorTransition,
							)
							if selected {
								row.Style(s.Background(p.tint))
								if st.needScroll {
									st.needScroll = false
									row.ScrollIntoView(ui.ScrollIntoViewOptions{})
								}
							} else {
								row.Style(s.Background(s.Transparent), s.Hover(s.Background(p.wash)))
							}

							row.Children(func() {
								// 常态点击左侧文字区直接填入输入框/终端；管理态仅选中，避免整理时误触发填入。
								textArea := ui.Column().Key("snippet-body-"+it.ID).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2))
								textArea.OnPointer(func(ev ui.PointerEvent) {
									if ev.Kind != ui.PointerPress || ev.Button != 0 {
										return
									}
									if !st.managing && canDeliver {
										a.applySnippet(l, it, false)
										return
									}
									if st.hl != idx || st.confirmDeleteID != "" {
										st.hl = idx
										st.confirmDeleteID = ""
										st.bump()
									}
								})
								textArea.Children(func() {
									ui.Row().Style(s.Gap(4), s.Align(s.Center), s.MinWidth(0)).Children(func() {
										if it.Pinned {
											styledIcon(iconPinBadge, fsSmall, s.Palette.Accent)
										}
										titleColor := s.Palette.Text
										if selected {
											titleColor = s.Palette.Accent
										}
										ui.Text(title).Style(
											s.FontSize(fsBody),
											s.FontWeight(s.Weight(fwMedium)),
											s.TextColor(titleColor),
											s.SingleLine(true),
											s.Grow(1),
											s.Shrink(1),
											s.MinWidth(0),
										)
									})
									if preview != "" {
										ui.Text(preview).Style(
											s.FontSize(fsSmall),
											s.TextColor(s.Palette.TextMuted),
											s.MaxLines(1),
										)
									}
								})

								// 行尾动作区：开启右上角管理开关时展示置顶/排序/编辑/删除；常态仅展示「填入输入框」与「直接发送」。
								ui.Row().Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
									if st.managing {
										if confirming {
											compactDangerButton(l.SnippetsConfirmDelete()).Key("snippet-delete-confirm-" + it.ID).OnClick(func() {
												a.deleteSnippet(it.ID)
												if searchIn != nil {
													searchIn.Focus()
												}
											})
											quietIconButton(iconClose, l.CommonCancel(), compactBox(), smallIcon()).Key("snippet-delete-cancel-" + it.ID).OnClick(func() {
												st.confirmDeleteID = ""
												st.bump()
											})
											return
										}
										pinTip := l.SnippetsPin()
										pinIcon := iconPin
										if it.Pinned {
											pinTip = l.SnippetsUnpin()
											pinIcon = iconPinBadge
										}
										pinBtn := quietIconButton(pinIcon, pinTip, compactBox(), smallIcon()).Key("snippet-pin-" + it.ID)
										if it.Pinned {
											pinBtn.Style(s.TextColor(s.Palette.Accent))
										}
										pinBtn.OnClick(func() {
											a.togglePinSnippet(it.ID)
										})
										if canMoveUp {
											quietIconButton(iconUp, l.SnippetsMoveUp(), compactBox(), smallIcon()).Key("snippet-up-" + it.ID).OnClick(func() {
												a.moveSnippet(it.ID, -1)
											})
										}
										if canMoveDown {
											quietIconButton(iconDown, l.SnippetsMoveDown(), compactBox(), smallIcon()).Key("snippet-down-" + it.ID).OnClick(func() {
												a.moveSnippet(it.ID, 1)
											})
										}
										quietIconButton(iconPencil, l.SnippetsEdit(), compactBox(), smallIcon()).Key("snippet-edit-" + it.ID).OnClick(func() {
											a.startEditSnippet(&it)
										})
										quietIconButton(iconTrash, l.SnippetsDelete(), compactBox(), smallIcon()).Key("snippet-delete-" + it.ID).OnClick(func() {
											st.hl = idx
											st.confirmDeleteID = it.ID
											st.bump()
										})
										return
									}
									if canDeliver {
										insertTip := l.SnippetsInsert() + " " + shortcutText(0, ui.KeyEnter)
										insertBtn := quietIconButton(iconInsertInput, l.SnippetsInsert(), compactBox(), smallIcon()).
											Key("snippet-insert-" + it.ID).
											Tooltip(insertTip)
										insertBtn.OnClick(func() {
											a.applySnippet(l, it, false)
										})
										sendTip := l.SnippetsSend() + " " + shortcutText(ui.Cmd, ui.KeyEnter)
										sendBtn := quietIconButton(iconSend, l.SnippetsSend(), compactBox(), smallIcon()).
											Key("snippet-send-" + it.ID).
											Tooltip(sendTip).
											Style(s.TextColor(s.Palette.Accent))
										sendBtn.OnClick(func() {
											a.applySnippet(l, it, true)
										})
									}
								})
							})
						}
					})
				})
			}
		})
	})
}

func (a *app) snippetsEditView(st *snippetsState) {
	st.ensureEditSigs()
	titleLabelFn := func() string {
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return L().SnippetsTitleLabel()
	}
	titlePlaceholderFn := func() string {
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return L().SnippetsTitlePlaceholder()
	}
	bodyLabelFn := func() string {
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return L().SnippetsBodyLabel()
	}
	bodyPlaceholderFn := func() string {
		if ui.InWindow() {
			_ = ui.Current().Locale()
		}
		return L().SnippetsBodyPlaceholder()
	}

	root := ui.Column().Style(s.Gap(8)).
		OverlayShortcut(0, ui.KeyEscape, func() {
			a.cancelEditSnippet()
		}).
		OverlayShortcut(ui.Cmd, ui.KeyEnter, func() {
			a.saveEditSnippet()
		})
	root.Children(func() {
		ui.Dynamic(func() {
			if ui.InWindow() {
				_ = currentTheme(ui.Current())
				_ = ui.Current().Locale()
			}
			l := L()
			heading := l.SnippetsNewTitle()
			if st.editID != "" {
				heading = l.SnippetsEditTitle()
			}
			ui.Row().Style(s.Padding(2), s.Gap(8), s.Align(s.Center)).Children(func() {
				cardTitle(heading).Style(s.Grow(1))
				quietIconButton(iconClose, l.CommonCancel(), compactBox(), smallIcon()).Key("snippets-edit-close").OnClick(func() {
					a.cancelEditSnippet()
				})
			})
		})
		ui.Column().Style(s.Gap(4)).Children(func() {
			ui.Text(titleLabelFn).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			titleIn := fieldInputSig(st.titleSig, "")
			titleIn.Placeholder(titlePlaceholderFn)
			titleIn.Element.Key("snippets-edit-title").Label(titlePlaceholderFn)
			if st.focusEdit {
				titleIn.AutoFocus()
				st.focusEdit = false
			}
			titleIn.OnShortcut(ui.Cmd, ui.KeyEnter, func() {
				a.saveEditSnippet()
			})
		})
		ui.Column().Style(s.Gap(4)).Children(func() {
			ui.Text(bodyLabelFn).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
			bodyIn := fieldAreaSig(st.textSig, "", 132)
			bodyIn.Placeholder(bodyPlaceholderFn)
			bodyIn.Element.Key("snippets-edit-body").Label(bodyPlaceholderFn)
			bodyIn.OnSubmit(func() {
				a.saveEditSnippet()
			})
		})
		ui.Dynamic(func() {
			rev := st.ensureRev()
			rev.Get()
			if ui.InWindow() {
				_ = currentTheme(ui.Current())
				_ = ui.Current().Locale()
			}
			l := L()
			empty := strings.TrimSpace(st.textSig.Get()) == ""
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Checkbox(st.pinnedSig, l.SnippetsPinToggleLabel()).Key("snippets-edit-pin").Style(s.Grow(1))
				textButton(l.CommonCancel()).Key("snippets-edit-cancel").Disabled(st.saving).OnClick(func() {
					a.cancelEditSnippet()
				})
				accentButton(l.CommonSave()).Key("snippets-edit-save").Disabled(empty || st.saving).OnClick(func() {
					a.saveEditSnippet()
				})
			})
		})
	})
}

func (a *app) snippetsToggleForTest(open bool) {
	st := a.ensureSnippetsLoaded(L())
	st.setOpen(open)
	st.bump()
}
