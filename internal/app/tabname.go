package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/errtext"
	"posse/internal/rpc"
	"posse/internal/skills"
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
	a.markDirty()
}

// skillRenameCommand 返回触发自带 posse-rename 技能的命令（Codex 用 $，其余 agent 用 /）。
func skillRenameCommand(agentName string) string {
	prefix := "/"
	if sheet, ok := cheatsheet.For(agent.NormalizeName(agentName), ""); ok && sheet.SkillPrefix != "" {
		prefix = sheet.SkillPrefix
	}
	return prefix + skills.RenameSkill
}

func canSkillRename(term terminalInfo, canWrite bool) bool {
	return canWrite && term.Agent != "" && term.Running && !term.Parked && !term.Lost
}

// canSkillRenameTerm 在基础终端状态之外，结合 posse-rename 技能的启停与同步状态决定是否展示右键重命名项（策略 1：未启用/缺失时隐藏）。
func (a *app) canSkillRenameTerm(term terminalInfo, canWrite bool) bool {
	if !canSkillRename(term, canWrite) {
		return false
	}
	return a.posseRenameAvailable(term.Agent)
}

// posseRenameAvailable 报告当前会话 Agent 是否具备可用的 posse-rename 技能。
// 远端主机不按本机目录隐藏；用户自建同名（Taken）仍保持可用；显式关闭或已确认缺失时隐藏。
func (a *app) posseRenameAvailable(agentName string) bool {
	if a.remoteHost() {
		return true
	}
	owner := a.windowOwner()
	if slices.Contains(owner.posseSkills.st.Taken, skills.RenameSkill) {
		return true
	}
	if owner.posseSkillDisabled(skills.RenameSkill) {
		return false
	}
	if !owner.posseSkills.read {
		return true
	}
	if slices.Contains(owner.posseSkills.st.Missing, skills.RenameSkill) {
		return false
	}
	if agent.NormalizeName(agentName) == "claude" && owner.state.PosseSyncClaudeOff && homeDir != "" && !skills.HasSkillForAgent(homeDir, skills.RenameSkill, "claude") {
		return false
	}
	return true
}

type pendingSkillRename struct {
	request  appRequest
	messages locales.Messages
	termID   string
	agent    string
	runGen   int64
	cmd      string
	created  time.Time
}

func termViewPasteReady(tv *termView) bool {
	return tv != nil && tv.term != nil && !tv.term.ReadOnly() &&
		(tv.conn == nil || tv.painted || time.Since(tv.attached) >= 300*time.Millisecond)
}

// activeDiscTermView 返回当前正在机器人/讨论会话页顶栏激活展示的内嵌终端视图。
func (a *app) activeDiscTermView(termID string) *termView {
	if termID == "" {
		return nil
	}
	roomKey := a.activeDiscKey()
	if roomKey == "" {
		return nil
	}
	sub, ok := a.activeDiscSubTab(a.disc.tabStates[roomKey])
	if !ok || sub.termID != termID {
		return nil
	}
	return a.disc.termViews[termID]
}

// skillTargetViewLive 报告目标终端视图当前仍挂载在工作区分栏或活跃的机器人/讨论会话终端子标签上且代次有效。
func (a *app) skillTargetViewLive(tv *termView) bool {
	if tv == nil || tv.term == nil || !tv.current() {
		return false
	}
	if a.live(tv) {
		return true
	}
	return tv.id != "" && a.activeDiscTermView(tv.id) == tv
}

func (a *app) focusSkillTargetView(tv *termView) {
	if tv != nil && tv.id != "" && a.disc.termViews[tv.id] == tv {
		a.disc.focusTermID = tv.id
		a.markDiscDirty()
		return
	}
	a.focusTerm = true
}

func (a *app) readySkillTargetView(termID string) *termView {
	for _, tv := range a.panes {
		if tv != nil && tv.id == termID && a.live(tv) && termViewPasteReady(tv) {
			return tv
		}
	}
	if tv := a.activeDiscTermView(termID); tv != nil && a.skillTargetViewLive(tv) && termViewPasteReady(tv) {
		return tv
	}
	return nil
}

func (a *app) canMountSkillTarget(ti terminalInfo) bool {
	return a.isOpenTab(ti) || (!a.remoteHost() && isHiddenDiscWorker(ti)) || a.activeDiscTermView(ti.ID) != nil
}

// sendSkillCommandToView 通过已接入的 termView 按统一发送策略粘贴技能命令并延迟回车提交：
// 与 daemon terminal.send 一致，避免 TUI 把紧随粘贴后的回车吞成换行或留在补全态。
func (a *app) sendSkillCommandToView(tv *termView, cmd string) bool {
	r := a.request()
	if !a.skillTargetViewLive(tv) || tv.term == nil || tv.term.ReadOnly() || !r.mayWrite() {
		return false
	}
	agentName := ""
	if tv.id != "" {
		if _, ti := a.findTerminal(tv.id); ti != nil {
			agentName = ti.Agent
		}
	}
	a.pasteAndSubmitTermView(tv, agentName, cmd, agent.SendSlashCommand, true,
		func() { a.focusSkillTargetView(tv) },
		func() bool { return a.skillTargetViewLive(tv) && tv.term != nil && !tv.term.ReadOnly() && r.canWrite() },
	)
	return true
}

func (a *app) canCommitSkillEnter(r appRequest, tv *termView, termID, wantAgent string, wantGen int64, m locales.Messages) bool {
	if !r.canWrite() || !a.skillTargetViewLive(tv) || tv.term == nil || tv.term.ReadOnly() {
		return false
	}
	_, ti := a.findTerminal(termID)
	if ti == nil || !canSkillRename(*ti, true) {
		return false
	}
	if wantAgent != "" && agent.NormalizeName(ti.Agent) != agent.NormalizeName(wantAgent) {
		return false
	}
	if wantGen != 0 && ti.RunGen != 0 && ti.RunGen != wantGen {
		return false
	}
	if ti.AgentState != nil && ti.AgentState.Status == agent.StatusWaiting {
		a.err = m.CheatsheetAgentWaiting(agentTitle(ti.Agent))
		a.markDirty()
		return false
	}
	return true
}

func (a *app) sendAgentSkillToView(r appRequest, tv *termView, termID, wantAgent string, wantGen int64, cmd string, m locales.Messages) bool {
	if !r.mayWrite() || !a.canCommitSkillEnter(r, tv, termID, wantAgent, wantGen, m) {
		return false
	}
	a.pasteAndSubmitTermView(tv, wantAgent, cmd, agent.SendSlashCommand, true,
		func() { a.focusSkillTargetView(tv) },
		func() bool { return a.canCommitSkillEnter(r, tv, termID, wantAgent, wantGen, m) },
	)
	return true
}

// renameWithSkill 向正在运行的 agent 终端发送 /posse-rename（Codex 为 $posse-rename）并提交。
// 终端未挂载在当前视图时先经 openTerminal 切过去并挂入独立的 pendingSkill，待接入就绪后统一走 termView 通道（兼容远端主机与机器人会话内嵌子标签）。
func (a *app) renameWithSkill(m locales.Messages, term terminalInfo) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	clearPendingForTerm := func(id string) {
		if a.pendingSkill != nil && a.pendingSkill.termID == id {
			a.pendingSkill = nil
		}
	}
	if term.AgentState != nil && term.AgentState.Status == agent.StatusWaiting {
		clearPendingForTerm(term.ID)
		a.err = m.CheatsheetAgentWaiting(agentTitle(term.Agent))
		a.markDirty()
		return
	}
	w, liveTerm := a.findTerminal(term.ID)
	if liveTerm == nil || !a.canSkillRenameTerm(*liveTerm, r.canWrite()) {
		clearPendingForTerm(term.ID)
		return
	}
	// 本机会话发送前做一次实时磁盘检测，防止外部手动删除 SKILL.md 后向终端发送失效命令。
	if !a.remoteHost() && a.windowOwner().posseSkills.read && homeDir != "" && !skills.HasSkillForAgent(homeDir, skills.RenameSkill, liveTerm.Agent) {
		clearPendingForTerm(term.ID)
		a.err = m.TabRenameSkillMissing()
		a.windowOwner().readPosseSkills()
		a.markDirty()
		return
	}
	if liveTerm.AgentState != nil && liveTerm.AgentState.Status == agent.StatusWaiting {
		clearPendingForTerm(liveTerm.ID)
		a.err = m.CheatsheetAgentWaiting(agentTitle(liveTerm.Agent))
		a.markDirty()
		return
	}
	cmd := skillRenameCommand(liveTerm.Agent)
	for i, tv := range a.panes {
		if tv != nil && tv.id == liveTerm.ID && a.live(tv) && termViewPasteReady(tv) {
			clearPendingForTerm(liveTerm.ID)
			if w != nil && a.splitShown() {
				a.focusColumn(w, i, false)
			}
			a.sendAgentSkillToView(r, tv, liveTerm.ID, liveTerm.Agent, liveTerm.RunGen, cmd, m)
			a.markDirty()
			return
		}
	}
	if tv := a.activeDiscTermView(liveTerm.ID); tv != nil && a.skillTargetViewLive(tv) && termViewPasteReady(tv) {
		clearPendingForTerm(liveTerm.ID)
		a.sendAgentSkillToView(r, tv, liveTerm.ID, liveTerm.Agent, liveTerm.RunGen, cmd, m)
		a.markDirty()
		return
	}
	if !a.canMountSkillTarget(*liveTerm) {
		clearPendingForTerm(liveTerm.ID)
		return
	}
	a.pendingSkill = &pendingSkillRename{
		request:  r,
		messages: m,
		termID:   liveTerm.ID,
		agent:    liveTerm.Agent,
		runGen:   liveTerm.RunGen,
		cmd:      cmd,
		created:  time.Now(),
	}
	if a.activeDiscTermView(liveTerm.ID) == nil && w != nil {
		a.openTerminal(w.ID, liveTerm.ID)
	}
	a.markDirty()
}

// flushPendingSkillRename 在切换到目标终端并完成接入握手后经 termView 投递待执行的技能重命名命令。
func (a *app) flushPendingSkillRename() {
	p := a.pendingSkill
	if p == nil {
		return
	}
	if time.Since(p.created) > 10*time.Second || !p.request.canWrite() {
		a.pendingSkill = nil
		return
	}
	_, ti := a.findTerminal(p.termID)
	if ti == nil || !canSkillRename(*ti, true) || !a.canMountSkillTarget(*ti) {
		a.pendingSkill = nil
		return
	}
	if p.agent != "" && agent.NormalizeName(ti.Agent) != agent.NormalizeName(p.agent) {
		a.pendingSkill = nil
		return
	}
	if p.runGen != 0 && ti.RunGen != 0 && ti.RunGen != p.runGen {
		a.pendingSkill = nil
		return
	}
	if ti.AgentState != nil && ti.AgentState.Status == agent.StatusWaiting {
		a.pendingSkill = nil
		a.err = p.messages.CheatsheetAgentWaiting(agentTitle(ti.Agent))
		return
	}
	if tv := a.readySkillTargetView(p.termID); tv != nil {
		a.pendingSkill = nil
		a.sendAgentSkillToView(p.request, tv, p.termID, p.agent, p.runGen, p.cmd, p.messages)
		return
	}
	if ui.InWindow() {
		afterUI(50*time.Millisecond, a.markDirty)
	}
}

// renameInput 是改名时标签里的输入框：回车或点别处保存，Esc 取消；清空等于恢复默认名称。
func (a *app) renameInput(term terminalInfo) {
	sig := ptrSignal(&a.renameText, nil)
	in := ui.TextInputBase(sig).OnSubmit(func() {
		a.finishRename(L(), term)
		a.markDirty()
	})
	in.Element.Label(L().TabRenameLabel()).Style(s.FontSize(fsSmall), s.MinWidth(120), s.Grow(1)).AutoFocus()
	in.Element.OnShortcut(0, ui.KeyEscape, func() {
		a.renaming = ""
		a.markDirty()
	})
	// 点了别处也保存，和访达改名一样
	in.Element.OnPressOutside(func() {
		a.finishRename(L(), term)
		a.markDirty()
	})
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
