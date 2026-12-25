package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/locales"
)

const (
	snippetsFileName       = "snippets.json"
	snippetsBackupFileName = "snippets.json.bak"
	snippetsPopWidth       = 420
)

type promptSnippet struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	Text  string `json:"text"`
}

type snippetsFile struct {
	Version int             `json:"version"`
	Items   []promptSnippet `json:"items"`
}

// snippetsState 保存常用提示词片段列表及底栏浮层状态，挂载在 windowOwner 上供本机多窗口与远端主机视图共用。
type snippetsState struct {
	loaded      bool
	fromDefault bool
	corrupt     bool
	loadErr     string
	defaultTag  string
	items       []promptSnippet
	open        bool
	openSig     *ui.Signal[bool]
	managing    bool
	editing     bool
	editingSig  *ui.Signal[bool]
	rev         *ui.Signal[uint64]
	query       string
	querySig    *ui.Signal[string]
	hl          int
	needScroll  bool
	scroll      ui.ScrollState
	editID      string
	titleSig    *ui.Signal[string]
	textSig     *ui.Signal[string]
	focusEdit   bool
	focusQuery  bool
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
	if st.rev == nil {
		st.rev = ui.NewSignal(uint64(0))
	}
	return st.rev
}

func (st *snippetsState) bump() {
	if st.rev != nil {
		st.rev.Update(func(n uint64) uint64 { return n + 1 })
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
}

func newSnippetID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return "sn_" + hex.EncodeToString(buf[:])
}

func defaultPromptSnippets(l locales.Messages) []promptSnippet {
	return []promptSnippet{
		{
			ID:    "default_review",
			Title: l.SnippetsDefaultReviewTitle(),
			Text:  l.SnippetsDefaultReviewText(),
		},
		{
			ID:    "default_restate",
			Title: l.SnippetsDefaultRestateTitle(),
			Text:  l.SnippetsDefaultRestateText(),
		},
		{
			ID:    "default_summary",
			Title: l.SnippetsDefaultSummaryTitle(),
			Text:  l.SnippetsDefaultSummaryText(),
		},
	}
}

func snippetsPath(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, snippetsFileName)
}

func snippetsBackupPath(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, snippetsBackupFileName)
}

func loadPromptSnippets(home string, l locales.Messages) []promptSnippet {
	items, _, _ := loadPromptSnippetsDetail(home, l)
	return items
}

func loadPromptSnippetsWithSource(home string, l locales.Messages) ([]promptSnippet, bool) {
	items, fromDefault, _ := loadPromptSnippetsDetail(home, l)
	return items, fromDefault
}

func loadPromptSnippetsDetail(home string, l locales.Messages) ([]promptSnippet, bool, error) {
	path := snippetsPath(home)
	if path == "" {
		return defaultPromptSnippets(l), true, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultPromptSnippets(l), true, nil
		}
		return nil, false, err
	}
	var f snippetsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, false, err
	}
	out := make([]promptSnippet, 0, len(f.Items))
	seen := map[string]bool{}
	for _, it := range f.Items {
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue
		}
		id := strings.TrimSpace(it.ID)
		if id == "" || seen[id] {
			id = newSnippetID()
		}
		seen[id] = true
		out = append(out, promptSnippet{
			ID:    id,
			Title: strings.TrimSpace(it.Title),
			Text:  text,
		})
	}
	return out, false, nil
}

func writeAtomicFile0600(path string, data []byte) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func backupCorruptPromptSnippets(home string) error {
	src := snippetsPath(home)
	dst := snippetsBackupPath(home)
	if src == "" || dst == "" {
		return nil
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return writeAtomicFile0600(dst, raw)
}

func savePromptSnippets(home string, items []promptSnippet) error {
	path := snippetsPath(home)
	if path == "" {
		return nil
	}
	if items == nil {
		items = []promptSnippet{}
	}
	data, err := json.MarshalIndent(snippetsFile{Version: 1, Items: items}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeAtomicFile0600(path, data)
}

func (a *app) snippetsOwner() *snippetsState {
	return &a.windowOwner().snippets
}

func (a *app) ensureSnippetsLoaded(l locales.Messages) *snippetsState {
	st := a.snippetsOwner()
	if !st.loaded {
		var err error
		st.items, st.fromDefault, err = loadPromptSnippetsDetail(a.windowOwner().home, l)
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
	// 与分支弹窗和右侧抽屉互斥
	a.branchPop = nil
	if a.state.RightPanel != "" {
		a.state.RightPanel = ""
		a.saveState()
	}
	if st.corrupt {
		st.loaded = false
	}
	st = a.ensureSnippetsLoaded(L())
	if st.loadErr != "" {
		a.err = st.loadErr
	}
	st.managing = false
	st.setEditing(false)
	st.editID = ""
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
	a.markDirty()
}

func (a *app) persistSnippets(st *snippetsState) bool {
	home := a.windowOwner().home
	if st.corrupt {
		if err := backupCorruptPromptSnippets(home); err != nil {
			a.err = err.Error()
			a.markDirty()
			return false
		}
	}
	if err := savePromptSnippets(home, st.items); err != nil {
		a.err = err.Error()
		a.markDirty()
		return false
	}
	st.corrupt = false
	st.loadErr = ""
	return true
}

func (a *app) startEditSnippet(it *promptSnippet) {
	st := a.ensureSnippetsLoaded(L())
	st.ensureEditSigs()
	if it != nil {
		st.editID = it.ID
		st.titleSig.Set(it.Title)
		st.textSig.Set(it.Text)
	} else {
		st.editID = ""
		st.titleSig.Set("")
		st.textSig.Set("")
	}
	st.focusEdit = true
	st.setEditing(true)
	st.bump()
}

func (a *app) cancelEditSnippet() {
	st := a.snippetsOwner()
	st.editID = ""
	st.focusQuery = true
	st.setEditing(false)
	st.bump()
}

func (a *app) saveEditSnippet() bool {
	st := a.ensureSnippetsLoaded(L())
	st.ensureEditSigs()
	title := strings.TrimSpace(st.titleSig.Peek())
	text := strings.TrimSpace(st.textSig.Peek())
	if text == "" {
		return false
	}
	prevItems := slices.Clone(st.items)
	prevFromDefault := st.fromDefault
	if st.editID == "" {
		st.items = append([]promptSnippet{{
			ID:    newSnippetID(),
			Title: title,
			Text:  text,
		}}, st.items...)
	} else {
		updated := false
		for i := range st.items {
			if st.items[i].ID == st.editID {
				st.items[i].Title = title
				st.items[i].Text = text
				updated = true
				break
			}
		}
		if !updated {
			st.items = append([]promptSnippet{{
				ID:    st.editID,
				Title: title,
				Text:  text,
			}}, st.items...)
		}
	}
	st.fromDefault = false
	if !a.persistSnippets(st) {
		st.items = prevItems
		st.fromDefault = prevFromDefault
		return false
	}
	st.editID = ""
	st.hl = 0
	st.scroll = ui.ScrollState{}
	st.needScroll = true
	st.focusQuery = true
	st.setEditing(false)
	st.bump()
	return true
}

func (a *app) deleteSnippet(id string) {
	st := a.ensureSnippetsLoaded(L())
	prevItems := slices.Clone(st.items)
	prevFromDefault := st.fromDefault
	for i := range st.items {
		if st.items[i].ID == id {
			st.items = append(st.items[:i], st.items[i+1:]...)
			break
		}
	}
	st.fromDefault = false
	if !a.persistSnippets(st) {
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

type snippetTarget struct {
	view *termView
	info *terminalInfo
	ws   *workspace
	col  int
	disc bool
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
	return req.canWrite() &&
		t.view != nil &&
		snippetTermViewUsable(t.view) &&
		!t.view.term.ReadOnly() &&
		snippetTermInfoLive(t.info)
}

func (a *app) resolveSnippetTarget() snippetTarget {
	if roomKey := a.activeDiscKey(); roomKey != "" {
		sub, ok := a.activeDiscSubTab(a.disc.tabStates[roomKey])
		if !ok || sub.termID == "" {
			return snippetTarget{col: -1, disc: true}
		}
		w, ti := a.findTerminal(sub.termID)
		if !snippetTermInfoLive(ti) {
			return snippetTarget{info: ti, ws: w, col: -1, disc: true}
		}
		if tv := a.activeDiscTermView(ti.ID); tv != nil && a.skillTargetViewLive(tv) && snippetTermViewUsable(tv) {
			return snippetTarget{view: tv, info: ti, ws: w, col: -1, disc: true}
		}
		return snippetTarget{info: ti, ws: w, col: -1, disc: true}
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
		if a.pane >= 0 && a.pane < len(a.panes) {
			if tv := a.panes[a.pane]; tv != nil && tv.id == cur.ID && a.live(tv) && snippetTermViewUsable(tv) {
				return snippetTarget{view: tv, info: cur, ws: w, col: a.pane}
			}
		}
		for i, tv := range a.panes {
			if tv != nil && tv.id == cur.ID && a.live(tv) && snippetTermViewUsable(tv) {
				return snippetTarget{view: tv, info: cur, ws: w, col: i}
			}
		}
	}
	// 分栏焦点停在文档或网页标签、原 activeTerm 未挂载时，回退到其他分栏当前可见的存活终端。
	for i, tv := range a.panes {
		if tv == nil || !a.live(tv) || !snippetTermViewUsable(tv) {
			continue
		}
		for j := range w.Terminals {
			ti := &w.Terminals[j]
			if ti.ID == tv.id && a.isOpenTab(*ti) && snippetTermInfoLive(ti) {
				return snippetTarget{view: tv, info: ti, ws: w, col: i}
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

// applySnippet 将片段填入当前焦点终端；send 为真时额外发回车提交。
// 统一走 termView 通道兼容远端主机与讨论内嵌终端；普通 shell 直接发送前弹确认框防误执行命令，agent 等待审批态拦截发送。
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
	tv := target.view
	term := target.info
	if !send {
		a.closeSnippets()
		tv.term.Paste(prepareSnippetPasteText(tv, rawClean))
		a.focusSnippetTarget(tv, target.ws, term.ID, target.col, target.disc)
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
		tv.term.Paste(prepareSnippetPasteText(tv, rawClean))
		col := -1
		if !disc {
			col = slices.Index(a.panes[:], tv)
		}
		a.focusSnippetTarget(tv, w, liveTerm.ID, col, disc)
		if ui.InWindow() {
			afterUI(120*time.Millisecond, func() {
				if !req.canWrite() {
					return
				}
				if _, _, ok := a.canCommitSnippetTarget(m, tv, termID, wantGen, requireAgent, true); ok {
					tv.term.Send([]byte("\r"))
				}
			})
		} else {
			tv.term.Send([]byte("\r"))
		}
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

	root := ui.Column().Style(s.Gap(6)).OverlayShortcut(0, ui.KeyEscape, func() {
		if st.managing {
			st.managing = false
			st.bump()
			return
		}
		a.closeSnippets()
		a.markDirty()
	})
	root.Children(func() {
		// 顶栏搜索框保持稳定挂载，不放入下方列表 Dynamic，避免键入或后台状态刷新时销毁重建输入框打断 IME 组合态。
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
				searchIn.OnShortcut(0, ui.KeyDown, func() {
					a.ensureSnippetsLoaded(L())
					filtered := filterPromptSnippets(st.items, st.query)
					if len(filtered) > 0 {
						cur := st.hl
						if cur < 0 {
							cur = 0
						}
						st.hl = min(cur+1, len(filtered)-1)
						st.needScroll = true
						st.bump()
					}
				})
				searchIn.OnShortcut(0, ui.KeyUp, func() {
					a.ensureSnippetsLoaded(L())
					filtered := filterPromptSnippets(st.items, st.query)
					if len(filtered) > 0 {
						st.hl = max(st.hl-1, 0)
						st.needScroll = true
						st.bump()
					}
				})
				searchIn.OnShortcut(ui.Cmd, ui.KeyEnter, func() {
					if st.managing {
						return
					}
					l := L()
					a.ensureSnippetsLoaded(l)
					if !a.resolveSnippetTarget().canDeliver(a.request()) {
						return
					}
					filtered := filterPromptSnippets(st.items, st.query)
					if st.hl >= 0 && st.hl < len(filtered) {
						a.applySnippet(l, filtered[st.hl], true)
					}
				})
				searchIn.OnSubmit(func() {
					l := L()
					a.ensureSnippetsLoaded(l)
					filtered := filterPromptSnippets(st.items, st.query)
					if st.hl < 0 || st.hl >= len(filtered) {
						return
					}
					if st.managing {
						a.startEditSnippet(&filtered[st.hl])
						return
					}
					if !a.resolveSnippetTarget().canDeliver(a.request()) {
						return
					}
					a.applySnippet(l, filtered[st.hl], false)
				})
			})
			ui.Dynamic(func() {
				rev.Get()
				if ui.InWindow() {
					_ = currentTheme(ui.Current())
					_ = ui.Current().Locale()
				}
				l := L()
				ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
					compactIconButton(iconPlus, l.SnippetsNew()).Key("snippets-new").OnClick(func() {
						a.startEditSnippet(nil)
					})
					if st.managing {
						compactTintButton(l.SnippetsBack()).Key("snippets-manage").OnClick(func() {
							st.managing = false
							st.bump()
						})
					} else {
						compactButton(l.SnippetsManage()).Key("snippets-manage").OnClick(func() {
							st.managing = true
							st.bump()
						})
					}
				})
			})
		})

		ui.Dynamic(func() {
			rev.Get()
			a.sigs.statusSig().Get()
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
			canDeliver := a.resolveSnippetTarget().canDeliver(a.request())
			filtered := filterPromptSnippets(st.items, st.query)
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
				if strings.TrimSpace(st.query) != "" {
					msg = l.SnippetsNoMatch()
				} else if st.loadErr != "" {
					msg = st.loadErr
					msgColor = s.Palette.Danger
				}
				ui.Column().Style(s.Padding(20, 8), s.Align(s.Center), s.Gap(4)).Children(func() {
					ui.Text(msg).Style(s.FontSize(fsSmall), s.TextColor(msgColor))
				})
				return
			}

			ui.ScrollView().TrackScroll(&st.scroll).Style(s.Grow(1), s.Shrink(1), s.MaxHeight(460)).Children(func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					for i, item := range filtered {
						it := item
						idx := i
						title := snippetDisplayTitle(it)
						preview := snippetDisplayPreview(it)
						row := ui.Row().Key(it.ID).Style(
							s.Padding(4, 8),
							s.Gap(8),
							s.Radius(rRow),
							s.Align(s.Center),
							s.Hover(s.Background(p.wash)),
							hoverColorTransition,
						)
						if idx == st.hl {
							row.Style(s.Background(p.wash))
							if st.needScroll {
								st.needScroll = false
								row.ScrollIntoView(ui.ScrollIntoViewOptions{})
							}
						}
						row.Children(func() {
							ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Tooltip(it.Text).TooltipPlacement(ui.Placement{Side: ui.SideTop, Align: s.Start, Offset: 6}).Children(func() {
								ui.Text(title).Style(
									s.FontSize(fsBody),
									s.FontWeight(s.Weight(fwMedium)),
									s.SingleLine(true),
								)
								if preview != "" {
									ui.Text(preview).Style(
										s.FontSize(fsSmall),
										s.TextColor(s.Palette.TextMuted),
										s.SingleLine(true),
									)
								}
							})
							ui.Row().Style(s.Gap(4), s.Align(s.Center), s.NoShrink(true)).Children(func() {
								if st.managing {
									compactButton(l.SnippetsEdit()).Key("snippet-edit-" + it.ID).OnClick(func() {
										a.startEditSnippet(&it)
									})
									compactDangerButton(l.SnippetsDelete()).Key("snippet-delete-" + it.ID).OnClick(func() {
										a.deleteSnippet(it.ID)
										if searchIn != nil {
											searchIn.Focus()
										}
									})
									return
								}
								insertBtn := compactButton(l.SnippetsInsert()).Key("snippet-insert-" + it.ID).Disabled(!canDeliver)
								insertBtn.OnClick(func() {
									a.applySnippet(l, it, false)
								})
								sendBtn := compactTintButton(l.SnippetsSend()).Key("snippet-send-" + it.ID).Disabled(!canDeliver)
								sendBtn.OnClick(func() {
									a.applySnippet(l, it, true)
								})
							})
						})
					}
				})
			})

			if !st.managing && !canDeliver {
				hline().Style(s.Margin(2, 0))
				mutedText(l.SnippetsNoTerminal(), s.FontSize(fsSmall), s.Padding(2, 4))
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

	root := ui.Column().Style(s.Gap(8)).OverlayShortcut(0, ui.KeyEscape, func() {
		a.cancelEditSnippet()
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
			bodyIn := fieldAreaSig(st.textSig, "", 120)
			bodyIn.Placeholder(bodyPlaceholderFn)
			bodyIn.Element.Key("snippets-edit-body").Label(bodyPlaceholderFn)
			bodyIn.OnSubmit(func() {
				a.saveEditSnippet()
			})
		})
		ui.Dynamic(func() {
			if ui.InWindow() {
				_ = currentTheme(ui.Current())
				_ = ui.Current().Locale()
			}
			l := L()
			empty := strings.TrimSpace(st.textSig.Get()) == ""
			ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Align(s.Center)).Children(func() {
				textButton(l.CommonCancel()).Key("snippets-edit-cancel").OnClick(func() {
					a.cancelEditSnippet()
				})
				accentButton(l.CommonSave()).Key("snippets-edit-save").Disabled(empty).OnClick(func() {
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
