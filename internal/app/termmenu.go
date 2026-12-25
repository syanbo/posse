package app

import (
	"bytes"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/locales"
)

// termMenuState 是打开终端右键菜单瞬间固定下来的单帧快照，
// 保证 popMenu 同帧双遍构建（收集项与执行点击）的项数、位置与禁用态完全一致，不被后台轮询漂移错位。
type termMenuState struct {
	id         string
	readOnly   bool
	sel        string
	w          *workspace
	term       *terminalInfo
	canWrite   bool
	splitShown bool
}

func (a *app) captureTermMenuState(v *termView, id string) termMenuState {
	readOnly, sel := false, ""
	if v != nil && v.term != nil {
		readOnly, sel = v.term.ReadOnly(), v.term.Selection()
	}
	w, t := a.findTerminal(id)
	var wCopy *workspace
	if w != nil {
		wc := *w
		wCopy = &wc
	}
	var tCopy *terminalInfo
	if t != nil {
		tc := *t
		if t.AgentState != nil {
			as := *t.AgentState
			tc.AgentState = &as
		}
		tCopy = &tc
	}
	return termMenuState{
		id:         id,
		readOnly:   readOnly,
		sel:        sel,
		w:          wCopy,
		term:       tCopy,
		canWrite:   a.request().canWrite(),
		splitShown: a.splitShown(),
	}
}

// termMenu 是终端内容区的右键菜单（照 Orca 的终端菜单），换掉终端插件自带的英文菜单：
// 清屏和 ⌘K 一样由常驻进程清，关闭和 ⌘W 一样先问；分栏和快捷键一样从右键的这一格分出去。
func (a *app) termMenu(lm locales.Messages, m *popMenu, v *termView, id string) {
	if v.term == nil {
		return
	}
	a.termMenuWithState(lm, m, v, a.captureTermMenuState(v, id))
}

// termMenuSnapshot 使用单帧固定的 readOnly/sel 快照构建右键菜单。
func (a *app) termMenuSnapshot(lm locales.Messages, m *popMenu, v *termView, id string, readOnly bool, sel string) {
	if v.term == nil {
		return
	}
	st := a.captureTermMenuState(v, id)
	st.readOnly = readOnly
	st.sel = sel
	a.termMenuWithState(lm, m, v, st)
}

func (a *app) termMenuWithState(lm locales.Messages, m *popMenu, v *termView, st termMenuState) {
	if v.term == nil {
		return
	}
	if m.Item(lm.CommonCopy()).Icon(iconCopy).Shortcut(ui.Cmd, ui.KeyC).Disabled(st.sel == "").Chosen() {
		writeTextClipboard(st.sel)
		v.copySeq.Add(1)
	}
	if strings.Contains(st.sel, "\n") {
		if m.Item(lm.TermCopySingleLine()).Icon(iconCopy).Keys(a.keyText("termCopySingleLine")).Chosen() {
			writeTextClipboard(joinSelectionSingleLine(st.sel))
			v.copySeq.Add(1)
		}
	}
	if st.sel != "" {
		rawClean := sanitizeForTerminal(st.sel)
		sendDisabled := st.readOnly || !st.canWrite || rawClean == ""
		if m.Item(lm.TermInsertSelection()).Icon(iconTerminal).Disabled(sendDisabled).Chosen() {
			a.applyTermSelection(lm, v, st, rawClean, false)
		}
		if m.Item(lm.TermSendSelection()).Icon(iconArrowRight).Disabled(sendDisabled).Chosen() {
			a.applyTermSelection(lm, v, st, rawClean, true)
		}
	}
	if m.Item(lm.CommonPaste()).Icon(iconPaste).Shortcut(ui.Cmd, ui.KeyV).Disabled(st.readOnly).Chosen() {
		v.term.PasteClipboard()
	}
	if m.Item(lm.CommonSelectAll()).Icon(iconSelectAll).Shortcut(ui.Cmd, ui.KeyA).Chosen() {
		v.term.SelectAll()
	}
	if st.w != nil {
		m.Separator()
		if m.Item(lm.KeysSplitRightLabel()).Icon(iconSplitRight).Keys(a.keyText("splitRight")).Chosen() {
			if w := a.workspace(st.w.ID); w != nil {
				a.splitFrom(w, v, sideRight)
			}
		}
		if m.Item(lm.KeysSplitDownLabel()).Icon(iconSplitDown).Keys(a.keyText("splitDown")).Chosen() {
			if w := a.workspace(st.w.ID); w != nil {
				a.splitFrom(w, v, sideBottom)
			}
		}
		if st.splitShown && m.Item(lm.TabMergePanes()).Icon(iconPane).Keys(a.keyText("closeSplit")).Chosen() {
			if w := a.workspace(st.w.ID); w != nil {
				a.mergeColumns(w)
			}
		}
	}
	if st.term != nil {
		m.Separator()
		if a.turnSnapshotMenuItemsWithAccess(lm, m, *st.term, st.canWrite) {
			m.Separator()
		}
		if m.Item(lm.TabRename()).Icon(iconPencil).Chosen() {
			a.startRename(lm, *st.term)
		}
		if a.canSkillRenameTerm(*st.term, st.canWrite) && !st.readOnly {
			if m.Item(lm.TabRenameWithSkill(skillRenameCommand(st.term.Agent))).Icon(iconSkill).Chosen() {
				a.renameWithSkill(lm, *st.term)
			}
		}
		menuCopyItem(m, lm.TabCopyTerminalId(), st.term.ID)
		if sid := sessionID(*st.term); sid != "" {
			menuCopyItem(m, lm.TermCopySessionId(), sid)
		}
	}
	m.Separator()
	if m.Item(lm.TermClear()).Icon(iconEraser).Disabled(st.readOnly).Keys(a.keyText("termClear")).Chosen() {
		a.clearTerminal(lm, v, st.id)
	}
	if st.term != nil {
		m.Separator()
		if m.Item(lm.TermClose()).Icon(iconClose).Danger().Keys(a.keyText("closeTab")).Chosen() {
			a.askClose(lm, *st.term)
		}
	}
}

// canWriteTermSelection 复核当前请求与目标终端视图仍可安全写入：
// 视图仍挂载且连接可用、非只读，且目标终端 ID、运行代次未变更；
// checkWaiting 为真时拦截处于等待审批态的 Agent，避免误发回车提交审批。
func (a *app) canWriteTermSelection(lm locales.Messages, req appRequest, v *termView, termID string, wantGen int64, hadTerm, checkWaiting bool) bool {
	if !req.canWrite() || !a.skillTargetViewLive(v) || !snippetTermViewUsable(v) || v.term.ReadOnly() {
		return false
	}
	if termID != "" && v.id != "" && v.id != termID {
		return false
	}
	if termID != "" {
		_, ti := a.findTerminal(termID)
		if ti == nil {
			return !hadTerm
		}
		if !snippetTermInfoLive(ti) {
			return false
		}
		if wantGen != 0 && ti.RunGen != wantGen {
			return false
		}
		if checkWaiting && ti.Agent != "" && ti.AgentState != nil && ti.AgentState.Status == agent.StatusWaiting {
			a.err = lm.CheatsheetAgentWaiting(agentTitle(ti.Agent))
			a.markDirty()
			return false
		}
	}
	return true
}

// focusTermMenuView 将焦点回到右键菜单对应的终端（兼容工作区分栏与讨论内嵌终端）。
func (a *app) focusTermMenuView(v *termView, wsID string) {
	if v != nil && v.id != "" && a.disc.termViews[v.id] == v {
		a.disc.focusTermID = v.id
		a.markDiscDirty()
		return
	}
	if col := slices.Index(a.panes[:], v); col >= 0 && a.splitShown() && col != a.pane {
		if ws := a.workspace(wsID); ws != nil {
			a.focusColumn(ws, col, false)
		}
	}
	a.focusTerm = true
	a.markDirty()
}

// applyTermSelection 将终端选中文本经清理与粘贴规则处理后填入当前终端；send 为真时额外发回车提交。
// 直接走 terminal.Paste 以避免改写系统剪贴板；窗口态下按统一发送策略延迟发回车，避免 TUI 的括号粘贴吞掉回车。
func (a *app) applyTermSelection(lm locales.Messages, v *termView, st termMenuState, rawClean string, send bool) {
	if rawClean == "" {
		return
	}
	req := a.request()
	if !req.mayWrite() {
		return
	}
	termID := st.id
	if termID == "" && v != nil {
		termID = v.id
	}
	hadTerm := st.term != nil
	var wantGen int64
	var agentName string
	if st.term != nil {
		wantGen = st.term.RunGen
		agentName = st.term.Agent
	}
	if !a.canWriteTermSelection(lm, req, v, termID, wantGen, hadTerm, send) {
		return
	}
	// 快照未携带运行代次或最新 Agent 身份时补取最新值，供延迟发送回车前复核。
	if termID != "" {
		if _, liveTerm := a.findTerminal(termID); liveTerm != nil {
			hadTerm = true
			if wantGen == 0 {
				wantGen = liveTerm.RunGen
			}
			agentName = liveTerm.Agent
		}
	}
	pasteText := prepareSnippetPasteText(v, rawClean)
	if pasteText == "" {
		return
	}
	wsID := ""
	if st.w != nil {
		wsID = st.w.ID
	}
	a.pasteAndSubmitTermView(v, agentName, pasteText, agent.SendInput, send,
		func() { a.focusTermMenuView(v, wsID) },
		func() bool { return a.canWriteTermSelection(lm, req, v, termID, wantGen, hadTerm, true) },
	)
}

// writeClipboard 写剪贴板：菜单的回调里拿不到 ui.Context。
func writeClipboard(s string) { mygo.Clipboard.Write(transfer.TextData(s)) }

// writeTextClipboard 允许单测拦截剪贴板写入，避免改写本机系统剪贴板。
var writeTextClipboard = writeClipboard

// joinSelectionSingleLine 将终端跨行选区合并为单行：
// 每行去掉首尾空白；连续无空格的折断 URL 或路径无缝拼接，其余去掉行尾续行反斜杠后以单个空格拼接。
func joinSelectionSingleLine(sel string) string {
	rawLines := strings.Split(strings.ReplaceAll(sel, "\r\n", "\n"), "\n")
	parts := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	contiguous := true
	for _, p := range parts {
		if strings.ContainsAny(p, " \t") {
			contiguous = false
			break
		}
	}
	if contiguous {
		joined := strings.Join(parts, "")
		if looksLikeBrokenWebURL(parts, joined) || looksLikeBrokenPath(parts) {
			return joined
		}
	}
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte(' ')
		}
		if i < len(parts)-1 {
			p = trimShellContinuation(p)
		}
		b.WriteString(p)
	}
	return b.String()
}

func isSingleLineWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// looksLikeBrokenWebURL 判断无空格多行分段是否为被折断的同一条 HTTP/HTTPS URL：
// 拒绝多条独立 URL、命令行操作符续行，以及非 URL 分隔符后的参数旗标续行。
func looksLikeBrokenWebURL(parts []string, joined string) bool {
	if !strings.HasPrefix(parts[0], "http://") && !strings.HasPrefix(parts[0], "https://") {
		return false
	}
	if !isSingleLineWebURL(joined) {
		return false
	}
	for i := 1; i < len(parts); i++ {
		p := parts[i]
		if strings.Contains(p, "://") {
			return false
		}
		if strings.HasPrefix(p, "&&") || strings.HasPrefix(p, "||") || strings.HasPrefix(p, "|") || strings.HasPrefix(p, ";") {
			return false
		}
		if strings.HasPrefix(p, "-") {
			prev := parts[i-1]
			last := prev[len(prev)-1]
			if last != '/' && last != '?' && last != '&' && last != '=' {
				return false
			}
		}
	}
	return true
}

// looksLikeBrokenPath 判断无空格多行分段是否为被折断的同一条文件路径：
// 首段须在末尾 '/' 之外另含 '/'（或以 ./、../、~/ 开头），避免误把目录列表或双绝对路径粘连。
func looksLikeBrokenPath(parts []string) bool {
	first := parts[0]
	if !strings.HasSuffix(first, "/") || strings.HasPrefix(first, "-") {
		return false
	}
	hasParentSlash := strings.Contains(first[:len(first)-1], "/")
	if !hasParentSlash && !strings.HasPrefix(first, "./") && !strings.HasPrefix(first, "../") && !strings.HasPrefix(first, "~/") {
		return false
	}
	for i := 1; i < len(parts); i++ {
		p := parts[i]
		if strings.HasPrefix(p, "-") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, "://") {
			return false
		}
		if i < len(parts)-1 && !strings.HasSuffix(p, "/") {
			return false
		}
	}
	return true
}

// trimShellContinuation 去掉 shell 行尾显式续行反斜杠（空白后跟奇数个反斜杠时裁掉末尾 1 个）。
func trimShellContinuation(p string) string {
	nSlash := 0
	for nSlash < len(p) && p[len(p)-1-nSlash] == '\\' {
		nSlash++
	}
	if nSlash%2 != 1 || nSlash == len(p) {
		return p
	}
	before := p[len(p)-1-nSlash]
	if before != ' ' && before != '\t' {
		return p
	}
	trimmed := p[:len(p)-1]
	if nSlash == 1 {
		trimmed = strings.TrimRight(trimmed, " \t")
	}
	return trimmed
}

// pathDrag 是拖到终端上贴入路径的东西：文件栏里的文件或目录（path），或图片面板里的一张图（image，
// 工具调用里的截图要放下时先写成临时文件，所以带整项）。只用这一种类型：mygo 的一个元素只认一种拖放类型，
// 后登记的会盖掉先登记的。
type pathDrag struct {
	hostID string
	path   string
	image  *imageItem
}

// dragPath 让文件栏里的一行可以拖到终端上贴入路径。文件栏滑进来的途中不能拖：
// 行在不动的指针下面移动，mygo 会把这一下点击当成拖动。
func (a *app) dragPath(row ui.Element, path string) {
	if a.filesPanelShown >= 1 {
		row.Drag(pathDrag{hostID: a.viewID, path: path})
	}
}

// termDrop 让终端区接住从访达和文件栏拖来的文件，把路径贴进终端；拖到上面时画一圈强调色的框。
func (a *app) termDrop(area ui.Element, v *termView, agent string) {
	fileOver := ui.NewSignal(false)
	innerOver := ui.NewSignal(false)
	area.OnFileDragOver(func(over bool) {
		fileOver.Set(over)
		area.Repaint()
	})
	area.OnDragOver(func(_ pathDrag, over bool) {
		innerOver.Set(over)
		area.Repaint()
	})
	area.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if (!fileOver.Peek() && !innerOver.Peek()) || v.term == nil || v.term.ReadOnly() {
			return
		}
		p.Border(ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}, style.Palette.Accent, 2, 8)
	})
	area.OnDrop(func(d pathDrag, _ ui.Point) {
		innerOver.Set(false)
		area.Repaint()
		if !a.live(v) || v.term == nil || v.term.ReadOnly() {
			return
		}
		if d.image != nil {
			a.withImagePath(*d.image, func(path string) error {
				if a.live(v) && v.term != nil && !v.term.ReadOnly() {
					sendPieces(v.term, dropPieces([]string{path}, agent))
					a.focusTerm = true
					a.markDirty()
				}
				return nil
			})
		} else if d.path != "" && d.hostID == a.viewID {
			sendPieces(v.term, dropPieces([]string{d.path}, agent))
			a.focusTerm = true
			a.markDirty()
		}
	})
	area.OnFileDrop(func(dropped []string) {
		fileOver.Set(false)
		area.Repaint()
		if len(dropped) > 0 {
			a.pasteFiles(v, dropped, agent)
			a.markDirty()
		}
	})
}

// copiedFiles 是剪贴板里复制的文件：只有文件、或者文本只是这些文件的名字（访达复制文件时的样子）。
// 文本是别的内容（编辑器、邮件里连着附件复制的一段字）时返回 nil，照常粘贴文本。
func copiedFiles(d transfer.Data) []string {
	paths, _ := d.Files()
	if len(paths) == 0 {
		return nil
	}
	text, _ := d.Read(transfer.Text)
	if len(bytes.TrimSpace(text)) == 0 {
		return paths
	}
	names := strings.FieldsFunc(string(text), func(r rune) bool { return r == '\n' || r == '\r' })
	if len(names) != len(paths) {
		return nil
	}
	for i, n := range names {
		if strings.TrimSpace(n) != filepath.Base(paths[i]) {
			return nil
		}
	}
	return paths
}

// sendPieces 把 dropPieces 的结果送进终端：拖进来的文件和粘贴的访达文件共用。
func sendPieces(term *terminal.Terminal, pieces []dropPiece) {
	for _, p := range pieces {
		if p.paste {
			term.Paste(p.text)
		} else {
			term.Send([]byte(p.text))
		}
	}
}

// dropPiece 是拖进终端的一段输入：paste 为真时按粘贴发（程序开了括号粘贴就带上标记），否则当作键入。
type dropPiece struct {
	text  string
	paste bool
}

// dropPieces 照 Orca 把拖进来的路径变成输入：agent 认得出的图片按粘贴发，当成附件（pastedImage），
// 路径里没有特殊字符时原样发，有空格等字符时用反斜杠转义（路径里有单引号时，Claude、Grok 认不出单引号括起来的写法），
// shell 里仍是一个参数。其他文件加单引号后当作键入，后面带一个空格。两张原样的图片之间不加空格，否则空格会留在 agent 的输入框里。
func dropPieces(paths []string, agent string) []dropPiece {
	var out []dropPiece
	for i, p := range paths {
		if !pastedImage(agent, p) {
			out = append(out, dropPiece{text: shellQuote(p) + " "})
			continue
		}
		text := shellEscape(p)
		out = append(out, dropPiece{text: text, paste: true})
		if i+1 < len(paths) && !(shellSafe(p) && pastedImage(agent, paths[i+1]) && shellSafe(paths[i+1])) {
			out = append(out, dropPiece{text: " "})
		}
	}
	return out
}

// imageExts 是粘贴路径时 agent 除了 png、jpg、gif、webp 以外还当成图片附件的扩展名，Claude 只认这四种。
var imageExts = map[string][]string{
	"codex": {".tif", ".tiff"},
	"grok":  {".tif", ".tiff", ".bmp"},
}

// pastedImage 判断路径按图片粘贴。
func pastedImage(agent, p string) bool {
	return isImagePath(p) || slices.Contains(imageExts[agent], strings.ToLower(filepath.Ext(p)))
}

var shellSafeRe = regexp.MustCompile(`^[a-zA-Z0-9_./@:%+=,-]+$`)

func shellSafe(p string) bool { return shellSafeRe.MatchString(p) }

// shellEscape 给 ASCII 特殊字符前加反斜杠，中文等非 ASCII 字符在 shell 里不特殊，原样留着。
func shellEscape(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r < 0x80 && !shellSafe(string(r)) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// shellQuote 给路径加单引号，没有特殊字符时原样返回。
func shellQuote(p string) string {
	if shellSafe(p) {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
