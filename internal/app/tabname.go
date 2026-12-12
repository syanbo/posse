package app

import (
	"context"
	"errors"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/locales"
)

type termNameBase struct {
	Agent     string `json:"agent,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Title     string `json:"title,omitempty"`
}

func termNameOrigin(t terminalInfo) termNameBase {
	base := termNameBase{Agent: t.Agent}
	if t.AgentState != nil {
		base.SessionID, base.Title = t.AgentState.SessionID, t.AgentState.Title
	}
	return base
}

// defaultTaskTitle 只在终端尚未被显式命名（手动名或会话标题）时用任务标题兜底。
func (a *app) defaultTaskTitle(term terminalInfo) string {
	if term.Name != "" || sessionTitleOf(term) != "" {
		return ""
	}
	return a.workerTitle[term.ID]
}

// terminalDisplay 统一算出侧栏、标签栏和改名框共用的名称与副标题：
// 优先级与手机一致：手动名 > 会话标题 > 任务标题 > 终端标题 / agent 名 / 默认「终端」。
func (a *app) terminalDisplay(m locales.Messages, term terminalInfo) (string, string) {
	name, detail := fullLabel(m, term)
	if term.BotID != "" && term.Name == "" {
		if role := a.findGlobalRole(term.BotID); role != nil {
			name = role.Name
		}
	}
	exited := !term.Running && !term.Lost && !term.Parked
	if title := a.defaultTaskTitle(term); title != "" {
		if term.Agent == "" {
			name = title
		} else if !exited {
			detail = title
		}
	}
	return name, detail
}

// startRename 让终端标签原地变成输入框，填上现在显示的名字。
func (a *app) startRename(m locales.Messages, term terminalInfo) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	a.renameRequest = r
	name, detail := a.terminalDisplay(m, term)
	// 退出的终端 detail 是"已退出"，不是标题，不拿来当名字
	exited := !term.Running && !term.Lost && !term.Parked
	switch {
	case term.Name != "":
		name = term.Name
	case detail != "" && !exited:
		name = detail
	}
	a.renaming, a.renameText = term.ID, name
}

// renameInput 是改名时标签里的输入框：回车或点别处保存，Esc 取消；清空等于恢复默认名称。
func (a *app) renameInput(term terminalInfo) {
	// TODO(mygo 1.0): ui.TextInputBase takes a signal in 1.0, not a pointer: keep a.renameText in a *ui.Signal and pass it
	in := ui.TextInputBase(&a.renameText).Label(L().TabRenameLabel()).Style(s.FontSize(fsSmall), s.MinWidth(120), s.Grow(1))
	// 终端视图出现时会自动聚焦（切回这个标签、重新接入），没点别处就把焦点拿回来
	if !in.Focused() {
		// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
		in.Focus()
	}
	// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
	// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
	// TODO(mygo 1.0): PressedOutside() is gone: run the code in .OnPressOutside(func() { … })
	switch {
	case in.Shortcut(0, ui.KeyEscape):
		a.renaming = ""
	case in.Submitted(), in.PressedOutside():
		// 点了别处也保存，和访达改名一样
		a.finishRename(L(), term)
	}
}

func (a *app) finishRename(m locales.Messages, term terminalInfo) {
	a.renaming = ""
	name := strings.TrimSpace(a.renameText)
	// 和默认显示的一样就不记，之后会话标题变了还能跟着变
	if def, detail := fullLabel(m, terminalInfo{ID: term.ID, Title: term.Title, SessionTitle: term.SessionTitle, FallbackTitle: term.FallbackTitle, Agent: term.Agent, AgentState: term.AgentState, Running: true}); term.Name == "" && (name == def || name == detail || name == a.defaultTaskTitle(term)) {
		return
	}
	r := a.renameRequest
	if r.app == nil {
		r = a.request()
	}
	r.renameTerminal(term.ID, name)
}

// renameTerminal 记下终端标签的名字，name 为空时恢复默认（会话标题或终端标题）。
// 名字由常驻进程记着，手机上也显示；无控制身份的旧本机连接保留 ui.json 的本地覆盖。
func (a *app) renameTerminal(id, name string) {
	a.request().renameTerminal(id, name)
}

func (r appRequest) renameTerminal(id, name string) {
	if !r.mayWrite() {
		return
	}
	a := r.app
	if r.host != nil {
		r.sendTermName(id, name)
		return
	}
	if a.state.TermNames == nil {
		a.state.TermNames = map[string]string{}
	}
	a.state.TermNames[id] = name
	if a.state.TermNameBases == nil {
		a.state.TermNameBases = map[string]termNameBase{}
	}
	a.state.TermNameBases[id] = termNameBase{}
	if _, t := a.findTerminal(id); t != nil {
		a.state.TermNameBases[id] = termNameOrigin(*t)
		t.Name = name
	}
	a.saveState()
	r.sendTermName(id, name)
}

// syncTermName 在每次轮询时调用：还没交给常驻进程的名字先显示本地的，常驻进程报上来的一样了就不再记着。
func (a *app) syncTermName(t *terminalInfo) {
	// 带控制身份的写入只发一次，旧 ui.json 中的待交名字不能在换身份后自动覆盖目标。
	if a.host != nil {
		return
	}
	name, ok := a.state.TermNames[t.ID]
	if !ok {
		return
	}
	if t.Name == name {
		a.ackTermName(t.ID, name)
		return
	}
	// 待交的名字可能因为断线留到下一轮；后来明确设置的会话标题优先，不能重发旧名字盖回去。
	if base, ok := a.state.TermNameBases[t.ID]; ok && t.Name == "" && t.AgentState != nil && t.AgentState.Title != "" && base != termNameOrigin(*t) {
		a.ackTermName(t.ID, name)
		return
	}
	t.Name = name
	if sent, ok := a.nameSent[t.ID]; !ok || sent != name {
		a.sendTermName(t.ID, name)
	}
}

// ackTermName 收到成功回复就撤下本地覆盖：下一次轮询前会话可能又被命令改名，
// 不能一直等常驻进程报回旧名字。较早请求的回复不能清掉后来输入的新名字。
func (a *app) ackTermName(id, name string) {
	if pending, ok := a.state.TermNames[id]; ok && pending == name {
		delete(a.state.TermNames, id)
		delete(a.state.TermNameBases, id)
		delete(a.nameSent, id)
		a.saveState()
	}
}

// confirmTermName 等在途轮询先提交界面更新，再撤掉本地覆盖。
// refreshMu 同时保证后续轮询在成功回复之后取数，不会用旧结果把名字改回去。
func (r appRequest) confirmTermName(id, name string) {
	a := r.app
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	r.update(func() {
		if r.host == nil {
			a.ackTermName(id, name)
		} else {
			delete(a.state.TermNames, id)
			delete(a.state.TermNameBases, id)
			delete(a.nameSent, id)
			a.saveState()
		}
	})
}

type termNameRequest struct {
	request  appRequest
	id, name string
}

// 无控制身份的旧本机连接保留名称迁移与重试；带身份的连接等待确认，失败不自动重发。
func (a *app) sendTermName(id, name string) { a.request().sendTermName(id, name) }

func (r appRequest) sendTermName(id, name string) {
	if !r.mayWrite() {
		return
	}
	a := r.app
	if r.host == nil {
		if a.nameSent == nil {
			a.nameSent = map[string]string{}
		}
		a.nameSent[id] = name
	}
	if r.client == nil {
		return
	}
	a.renameOnce.Do(func() {
		a.renameQ = make(chan termNameRequest, 64)
		go a.renameWorker(a.renameQ)
	})
	select {
	case a.renameQ <- termNameRequest{r, id, name}:
	default:
		if r.host == nil {
			delete(a.nameSent, id)
		} else {
			a.err = errtext.Text(errors.New("too many pending terminal name changes; retry after they finish"))
		}
	}
}

// 排队时固定身份，既保证连着改两次的顺序，也不让旧队列借用重连后的控制权。
func (a *app) renameWorker(q <-chan termNameRequest) {
	for {
		var job termNameRequest
		select {
		case <-a.windowContext().Done():
			return
		case next, ok := <-q:
			if !ok {
				return
			}
			job = next
		}
		r, id, name := job.request, job.id, job.name
		ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
		err := r.invoke(ctx, "terminal.rename", map[string]any{"terminal": id, "name": name}, nil)
		cancel()
		if err == nil {
			r.confirmTermName(id, name)
			r.refresh()
			continue
		}
		if r.host != nil {
			r.update(func() { a.err = errtext.Text(err) })
			continue
		}
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
			continue
		}
		r.update(func() {
			if a.nameSent[id] == name {
				delete(a.nameSent, id)
			}
		})
	}
}
