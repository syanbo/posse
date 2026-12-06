package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

// historySearchLimit 是搜索最多取的会话数。列表不截断：侧栏只画看得到的行，
// 一行只有标题、目录和时间，查询在出结果前已经扫过全部会话。
const historySearchLimit = 200

// historyBoardID 是侧栏里"历史"一项的 ID。
const historyBoardID = "history"

// historyAgents 与界面上的筛选下标一一对应，0 是全部（固定下标避免拖动排序时错选当前筛选）。
var historyAgents = append([]string{""}, history.Agents...)

// historyAgentOrder 返回按设置自定义顺序排好的历史页 agent 列表。
func (a *app) historyAgentOrder() []string {
	order := a.agentOrder
	if len(order) == 0 {
		if owner := a.windowOwner(); owner != nil {
			order = owner.agentOrder
		}
	}
	return agent.ApplyOrder(history.Agents, order)
}

func historyAgentLabel(m locales.Messages, ag string) string {
	if ag == "" {
		return m.CommonAll()
	}
	return agentTitle(ag)
}

type historyStatus struct {
	Sessions int              `json:"sessions"`
	Messages int              `json:"messages"`
	ByAgent  map[string]int   `json:"byAgent"`
	Indexing bool             `json:"indexing"`
	Progress history.Progress `json:"progress"`
	Error    string           `json:"error"`
}

type historyDetail struct {
	Session  history.Session   `json:"session"`
	Messages []history.Message `json:"messages"`
	Terminal string            `json:"terminal"`

	Context  *history.Context  `json:"context,omitempty"`
	md       map[int][]mdBlock // 消息序号 → 解析好的 Markdown
	imgs     *mdImages
	request  appRequest
	imageReq uint64
	// items 是要列出的行，itemsKey 是算它时的条件（是否全显示工具、命中序号、展开了哪些工具组）
	items    []transcriptItem
	itemsKey string
	opened   map[int]bool // 展开了的工具组，键是组里第一条的序号
	openedV  int          // opened 每变一次加一
}

// transcriptItem 是对话里的一行：一条消息，或折成一行的一串连续工具调用。
type transcriptItem struct {
	msg   history.Message
	tools []history.Message
}

// visible 返回要列出的行：连续的思考折成一行，点开才展开。全显示工具时工具逐条列出；
// 否则连续的工具调用折成一行"工具调用 N 次"，点开的组和命中的那条照常列出。结果缓存在会话上。
func (d *historyDetail) visible(tools bool, hitSeq int) []transcriptItem {
	key := fmt.Sprint(tools, hitSeq, d.openedV)
	if d.items != nil && key == d.itemsKey {
		return d.items
	}
	d.items, d.itemsKey = d.items[:0], key
	for i := 0; i < len(d.Messages); i++ {
		m := d.Messages[i]
		if m.Role == "reasoning" {
			j := i
			for j < len(d.Messages) && d.Messages[j].Role == "reasoning" {
				j++
			}
			run := d.Messages[i:j]
			hit := slices.ContainsFunc(run, func(t history.Message) bool { return t.Seq == hitSeq })
			d.items = append(d.items, transcriptItem{msg: run[0], tools: run})
			if d.opened[run[0].Seq] || hit {
				for _, t := range run {
					d.items = append(d.items, transcriptItem{msg: t})
				}
			}
			i = j - 1
			continue
		}
		if m.Role != "tool" || tools {
			d.items = append(d.items, transcriptItem{msg: m})
			continue
		}
		j := i
		for j < len(d.Messages) && d.Messages[j].Role == "tool" {
			j++
		}
		run := d.Messages[i:j]
		hit := slices.ContainsFunc(run, func(t history.Message) bool { return t.Seq == hitSeq })
		if d.opened[run[0].Seq] || hit {
			d.items = append(d.items, transcriptItem{msg: run[0], tools: run})
			for _, t := range run {
				d.items = append(d.items, transcriptItem{msg: t})
			}
		} else {
			d.items = append(d.items, transcriptItem{msg: run[0], tools: run})
		}
		i = j - 1
	}
	return d.items
}

// historyView 是历史页的状态。界面线程读写；req 和 want 由 mu 保护，供请求协程核对自己是否过期。
type historyView struct {
	query       string
	focusSearch bool // 下一帧侧栏里的搜索框要拿焦点
	agent       int
	sessions    []history.Session // 没有搜索词时：最近的会话
	groups      []string          // 与 sessions 对应的分组：按时间分组时是 dayGroup 的代号，否则是文件夹（空串是不知道目录的会话）
	// folderOf 不为空时按文件夹分组，返回会话目录归到的组名
	folderOf func(cwd string) string
	// groupOpen 是点过的分组展开与否；没点过的只有第一组展开
	groupOpen map[string]bool
	// childOpen 是点过的父会话子会话展开与否；未点过的默认收起
	childOpen     map[string]bool
	hits          []history.Hit // 有搜索词时
	anyWord       bool          // 没有同时含所有词的结果，列出的是含任一词的
	status        historyStatus
	syncRequest   *appRequest
	syncManual    bool      // 用户主动点击了同步按钮，期间不延迟隐藏转圈
	indexingSince time.Time // 后台静默索引首次出现的时间，短于 400ms 不闪“正在索引”
	loaded        bool
	sel           string // 选中的会话（sessionKey）
	hitSeq        int    // 从搜索结果打开时命中的消息序号，-1 表示没有
	placed        bool   // 打开会话后是否已经定位过
	detail        *historyDetail
	detailReq     uint64 // 同一会话再次打开也只接收最后一次详情请求。
	tools         bool   // 显示工具调用
	list          ui.ListState
	// resQuery、resAgent 是列表上这份结果对应的查询条件：新结果回来之前照旧显示它，
	// 不至于一敲字就闪出"没有找到"；换了条件的结果回来时列表回到顶部
	resQuery     string
	resAgent     int
	askedAt      time.Time // 最近一次请求发出（防抖结束）的时间
	failed       string    // 最近一次请求的错误
	messages     ui.ListState
	resumePicker *historyResumePicker

	mu      sync.Mutex
	req     int // 列表请求的序号，只采用最新一次的结果
	wQuery  string
	wAgent  int
	visible bool
	fetched time.Time
	// inflight 是正在等的列表请求数：定时刷新只在没有在途请求时发，慢的时候不一秒叠一个
	inflight int
	// indexGen 是常驻进程索引做完的次数，appliedGen 是列表已经按它刷新过的次数。
	indexGen   uint64
	appliedGen uint64
}

// setSessions 换上新的会话列表，顺便分好组：分组要比较日期或目录，不放在每帧里做。
// 按文件夹分组时同一组的排在一起，组按其中最近的会话排先后；组内都是最近的在前。
// 先后和按天分组都看整棵树最近的更新时间（父会话旧、子会话新时跟子会话走），行上显示的仍是各自的时间。
func (h *historyView) setSessions(ss []history.Session) {
	ss = slices.Clone(ss)
	// 换分组方式时传进来的是上一次排过的列表，先排回按时间
	history.SortByLatest(ss)
	groups := make([]string, len(ss))
	for i, s := range ss {
		if h.folderOf != nil {
			groups[i] = h.folderOf(s.Cwd)
		} else {
			groups[i] = dayGroup(s.Latest())
		}
	}
	if h.folderOf != nil {
		rank := map[string]int{}
		for _, g := range groups {
			if _, ok := rank[g]; !ok {
				rank[g] = len(rank)
			}
		}
		idx := make([]int, len(ss))
		for i := range idx {
			idx[i] = i
		}
		slices.SortStableFunc(idx, func(i, j int) int { return rank[groups[i]] - rank[groups[j]] })
		sorted, sortedGroups := make([]history.Session, len(ss)), make([]string, len(ss))
		for k, i := range idx {
			sorted[k], sortedGroups[k] = ss[i], groups[i]
		}
		ss, groups = sorted, sortedGroups
	}
	if len(ss) == 0 {
		ss, groups = nil, nil
	}
	h.sessions, h.groups = ss, groups
}

// setHistoryGrouping 按设置换分组方式（时间或文件夹），列表上已有的会话原地重新分组。
func (a *app) setHistoryGrouping() {
	h := &a.history
	h.folderOf = nil
	if a.state.HistoryByFolder {
		h.folderOf = a.folderGroup
	}
	h.groupOpen = nil
	h.setSessions(h.sessions)
}

// folderGroup 是按文件夹分组时会话归到的组：目录在哪个项目里（含它的 worktree）就是那个项目，
// 都不在就用目录名。
func (a *app) folderGroup(cwd string) string {
	if cwd == "" {
		return ""
	}
	name, best := "", -1
	match := func(root, label string) {
		if root != "" && len(root) > best && (cwd == root || strings.HasPrefix(cwd, strings.TrimSuffix(root, "/")+"/")) {
			name, best = label, len(root)
		}
	}
	chatPath := a.chatPath()
	cleanChat := ""
	if chatPath != "" {
		cleanChat = filepath.Clean(chatPath)
	}
	chatProjectID := ""
	if cw := a.chatWorkspace(); cw != nil {
		chatProjectID = cw.ProjectID
	}
	chatLabel := appL().ChatTitle()
	for _, p := range a.projects {
		label := p.Name
		if cleanChat != "" && filepath.Clean(p.Path) == cleanChat {
			label = chatLabel
		}
		match(p.Path, label)
	}
	for _, w := range a.workspaces {
		label := w.Project
		if chatProjectID != "" && w.ProjectID == chatProjectID {
			label = chatLabel
		}
		match(w.Path, label)
	}
	if chatPath != "" {
		match(chatPath, chatLabel)
	}
	if name == "" {
		name = filepath.Base(cwd)
	}
	return name
}

// pending 报告搜索框或筛选已经变了、对应的结果还没回来：列表上仍是上一次的结果。
func (h *historyView) pending() bool {
	return h.loaded && (h.resQuery != strings.TrimSpace(h.query) || h.resAgent != h.agent)
}

func (h *historyView) want() (query string, agent int, req int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wQuery, h.wAgent, h.req
}

// --- 数据

func (h *historyView) showIndexing(c *ui.Context) bool {
	if !h.status.Indexing || h.failed != "" {
		return false
	}
	if h.syncManual || h.indexingSince.IsZero() {
		return true
	}
	if wait := time.Until(h.indexingSince.Add(400 * time.Millisecond)); wait > 0 {
		if c != nil {
			c.After(wait)
		}
		return false
	}
	return true
}

func (h *historyView) syncBusy() bool {
	return (h.syncRequest != nil && h.syncRequest.current()) || h.showIndexing(nil)
}

func (a *app) syncHistory() {
	h, r := &a.history, a.request()
	if !r.canWrite() || !a.supportsTargetFeature("history.index.v1") || h.syncBusy() {
		return
	}
	h.syncRequest = &r
	h.syncManual = true
	go func() {
		var status historyStatus
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		defer cancel()
		// 只请求启动增量索引，进度和完成由当前查询跟随，窗口不用占着一个长请求。
		err := r.invoke(ctx, "history.index", nil, &status)
		r.update(func() {
			if h.syncRequest != &r {
				return
			}
			h.syncRequest = nil
			if err != nil {
				h.syncManual = false
				a.err = errtext.Text(err)
				return
			}
			h.status, h.failed = status, ""
			if !status.Indexing {
				h.syncManual = false
				h.indexingSince = time.Time{}
				a.reloadOpenDetail()
			}
			a.searchHistory(0)
		})
	}()
}

// searchHistory 在界面线程调用，记下当前的查询条件，停顿 delay 后再请求，免得每敲一个字都查一次。
func (a *app) searchHistory(delay time.Duration) {
	h := &a.history
	h.mu.Lock()
	h.wQuery, h.wAgent = h.query, h.agent
	h.req++
	req := h.req
	h.mu.Unlock()
	h.askedAt = time.Now().Add(delay)
	r := a.request()
	time.AfterFunc(delay, func() { r.fetchHistory(req) })
}

func (r appRequest) fetchHistory(req int) { r.fetchHistoryMode(req, true) }

func (r appRequest) fetchHistoryMode(req int, staleOK bool) {
	a := r.app
	h := &a.history
	query, agentIdx, cur := h.want()
	if req != cur || !r.current() || r.client == nil {
		return
	}
	query = strings.TrimSpace(query)
	limit := 0 // 列表要全部会话，分组条数才和顶上的总计一致
	if query != "" {
		limit = historySearchLimit
	}
	// 交互式打开/筛选/搜索传 staleOk 先出结果再由 historyGen 静默跟进；后台 15 秒周期刷新不传，避免反复闪“正在索引”。
	params := map[string]any{"query": query, "agent": historyAgents[agentIdx], "limit": limit}
	if staleOK {
		params["staleOk"] = true
	}
	var res struct {
		Sessions []history.Session `json:"sessions"`
		Hits     []history.Hit     `json:"hits"`
		Any      bool              `json:"any"`
		Status   historyStatus     `json:"status"`
	}
	method := "history.list"
	if params["query"] != "" {
		method = "history.search"
	}
	// 报错写在历史页里（failed），不经 a.call 再弹一遍错误条：定时刷新失败时错误条不会每 15 秒重弹
	h.mu.Lock()
	h.inflight++
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	err := r.invoke(ctx, method, params, &res)
	cancel()
	h.mu.Lock()
	h.inflight--
	stale := req != h.req || !r.current()
	if !stale {
		h.fetched = time.Now()
	}
	h.mu.Unlock()
	if stale {
		return
	}
	r.update(func() {
		// 网络结束到主线程应用之间仍可能开始新搜索，错误和成功都要再次核对序号。
		_, _, current := h.want()
		if req != current {
			return
		}
		if err != nil {
			h.failed = errtext.Text(err)
			return
		}
		if h.status.Indexing && !res.Status.Indexing {
			a.reloadOpenDetail()
		}
		if res.Status.Indexing {
			if h.indexingSince.IsZero() {
				h.indexingSince = time.Now()
			}
		} else {
			h.indexingSince = time.Time{}
			h.syncManual = false
		}
		h.loaded, h.failed = true, ""
		h.status, h.anyWord = res.Status, res.Any
		// 列表按会话 ID 保持滚动位置，定期刷新时有用；换了搜索词或筛选就该从第一条看起
		if q := params["query"].(string); q != h.resQuery || agentIdx != h.resAgent {
			h.resQuery, h.resAgent = q, agentIdx
			h.list.ScrollTo(0, ui.Start)
		}
		if method == "history.list" {
			h.setSessions(res.Sessions)
			h.hits = nil
		} else {
			h.hits = res.Hits
			h.setSessions(nil)
		}
		// 首次建索引时每隔一会儿再查一次，结果随索引进度补全
		if res.Status.Indexing {
			a.searchHistory(2 * time.Second)
		}
	})
}

// historyTick 由轮询协程调用。历史页开着时，索引做完（indexGen 变了）就刷新；
// 15 秒仍刷新一次，目录监视漏了事件时列表还能跟上。
func (a *app) historyTick() {
	h := &a.history
	h.mu.Lock()
	genChanged := h.indexGen != 0 && h.indexGen != h.appliedGen
	due := h.visible && h.inflight == 0 && (time.Since(h.fetched) > 15*time.Second || genChanged)
	req := h.req
	if due {
		if genChanged {
			h.appliedGen = h.indexGen
		}
		// 轮询协程不碰界面状态，沿用上次的查询条件
		h.req++
		req = h.req
	}
	h.mu.Unlock()
	if !due {
		return
	}
	r := a.request()
	// 后台周期刷新时页面已有数据，不传 staleOk，让百毫秒级增量更新直接完结，避免反复闪“正在索引”。
	go r.fetchHistoryMode(req, false)
	r.update(func() { a.reloadOpenDetail() })
}

// historyGroupSwitch 选会话列表按时间还是按文件夹分组，记在 ui.json。
func (a *app) historyGroupSwitch(c *ui.Context) {
	sel := 0
	if a.state.HistoryByFolder {
		sel = 1
	}
	if segmented(c, &sel, L(c).HistoryGroupBy(), L(c).HistoryGroupByTime(), L(c).HistoryGroupByFolder()) {
		a.state.HistoryByFolder = sel == 1
		a.saveState()
		a.setHistoryGrouping()
		a.history.list.ScrollTo(0, ui.Start)
	}
}

// releaseHistory 放掉历史页的列表和打开的会话；还在路上的请求作废。
func (a *app) releaseHistory() {
	h := &a.history
	h.mu.Lock()
	h.req++
	h.mu.Unlock()
	h.detailReq++
	h.syncRequest = nil
	h.syncManual = false
	h.indexingSince = time.Time{}
	h.status = historyStatus{}
	h.detail.closeImages()
	h.sessions, h.groups, h.hits, h.detail = nil, nil, nil, nil
	h.sel, h.loaded, h.placed, h.askedAt = "", false, false, time.Time{}
	h.list, h.messages = ui.ListState{}, ui.ListState{}
}

func (a *app) setHistoryVisible(v bool) {
	h := &a.history
	h.mu.Lock()
	opened := v && !h.visible
	h.visible = v
	h.mu.Unlock()
	if !v {
		h.syncRequest = nil
		h.syncManual = false
		h.detail.closeImages()
	}
	if opened {
		if h.detail != nil && h.detail.request.app != nil && !h.detail.request.current() {
			a.selectSession(h.detail.Session, h.hitSeq)
		}
		a.setHistoryGrouping()
		a.searchHistory(0)
	}
}

// selectSession 打开一个会话。按会话文件认：同一个 ID 可能是几个不同的会话（见 history.FindPath）。
func (a *app) selectSession(sess history.Session, seq int) {
	h := &a.history
	key := sessionKey(sess)
	h.detail.closeImages()
	h.sel, h.hitSeq, h.placed = key, seq, false
	if h.detail != nil && sessionKey(h.detail.Session) != key {
		h.detail = nil
	}
	h.detailReq++
	req, r := h.detailReq, a.request()
	go func() {
		var d historyDetail
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		err := r.invoke(ctx, "history.show", map[string]any{"session": sess.ID, "path": sess.Path, "context": true}, &d)
		cancel()
		if err == nil && d.Context == nil && !r.client.Remote {
			// 旧本机服务端没有上下文字段；远端即使缺字段也不能按其路径读本机文件。
			value, _ := history.ReadContext(d.Session.Agent, d.Session.Path, d.Session.Model)
			d.Context = &value
		}
		r.update(func() {
			if h.sel != key || h.detailReq != req {
				return
			}
			if err != nil {
				a.err = errtext.Text(err)
				return
			}
			h.detail.closeImages()
			d.request, d.imageReq = r, req
			h.detail = &d
		})
	}()
}

// reloadOpenDetail 在索引更新后重读打开着的会话，展开状态和滚动位置留着。
func (a *app) reloadOpenDetail() {
	h := &a.history
	if h.detail == nil || h.sel == "" {
		return
	}
	sess := h.detail.Session
	key := h.sel
	h.detailReq++
	req, r := h.detailReq, a.request()
	go func() {
		var d historyDetail
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		err := r.invoke(ctx, "history.show", map[string]any{"session": sess.ID, "path": sess.Path, "context": true}, &d)
		cancel()
		if err == nil && d.Context == nil && !r.client.Remote {
			value, _ := history.ReadContext(d.Session.Agent, d.Session.Path, d.Session.Model)
			d.Context = &value
		}
		r.update(func() {
			if h.sel != key || h.detailReq != req || h.detail == nil {
				return
			}
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeNotFound {
					h.detail.closeImages()
					h.sel, h.detail = "", nil
				}
				return
			}
			d.opened, d.openedV = h.detail.opened, h.detail.openedV
			d.request, d.imageReq = r, req
			h.detail.closeImages()
			h.detail = &d
		})
	}()
}

// resumeSessionWith 在 posse 里继续会话；会话目录不在任何工作区时，问一句再把目录加成项目。
func (a *app) resumeSessionWith(m locales.Messages, s history.Session, onResumed func()) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	r.resumeSession(m, s, "", onResumed)
}

func (r appRequest) resumeSession(m locales.Messages, s history.Session, workspaceID string, onResumed func()) {
	a := r.app
	go func() {
		var t struct {
			ID          string `json:"id"`
			WorkspaceID string `json:"workspaceId"`
		}
		ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
		err := r.invoke(ctx, "history.resume", map[string]any{"session": s.ID, "path": s.Path, "workspace": workspaceID, "cols": 120, "rows": 36}, &t)
		cancel()
		var re *rpc.Error
		if workspaceID == "" && errors.As(err, &re) && (re.Code == rpc.CodeWorkspaceRequired ||
			(re.Code == rpc.CodeBadRequest && s.Cwd == "" && strings.HasPrefix(re.Message, "the session has no recorded directory"))) {
			r.update(func() {
				a.history.resumePicker = &historyResumePicker{request: r, session: s, onResumed: onResumed}
			})
			return
		}
		if errors.As(err, &re) && re.Code == rpc.CodeNotFound && s.Cwd != "" && strings.Contains(re.Message, "no workspace contains") {
			r.update(func() {
				a.confirm(m.HistoryAddProjectConfirm(shortPath(s.Cwd)),
					m.HistoryAddProjectBody(),
					m.HistoryAddAndContinue(), func() {
						go func() {
							if r.call("project.add", map[string]any{"path": s.Cwd}, nil, 10*time.Second) != nil {
								return
							}
							r.refresh()
							r.resumeSession(m, s, "", onResumed)
						}()
					})
			})
			return
		}
		// 目录不在工作区里时只问要不要加成项目，不同时在错误条上报一遍；其余的报错照常上错误条
		if err != nil {
			r.update(func() { a.err = errtext.Text(err) })
		}
		r.refresh()
		if err == nil {
			r.update(func() {
				if onResumed != nil {
					onResumed()
				}
				a.openTerminal(t.WorkspaceID, t.ID)
			})
		}
	}()
}

type historyResumePicker struct {
	request   appRequest
	session   history.Session
	onResumed func()
}

func (a *app) historyResumeDialog(c *ui.Context) {
	p := a.history.resumePicker
	if p == nil {
		return
	}
	open := p.request.canWrite()
	m, t := L(c), c.Theme()
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(sz(440)).Gap(12).Children(func() {
			titleText(c, m.HistoryChooseWorkspace(), fsTitle)
			ui.Scroll(c).MaxHeight(sz(320)).Children(func() {
				ui.Column(c).Gap(4).Children(func() {
					any := false
					for _, w := range a.workspaces {
						if w.Missing || a.isChat(w.ID) {
							continue
						}
						any = true
						icon := func() { ui.Icon(c, iconFolder).FontSize(iconSize).TextColor(t.TextMuted) }
						if a.navRowAt(c, "history-resume:"+w.ID, false, icon, a.workspaceTitle(m, &w), shortPath(w.Path), "", nil).Clicked() {
							open = false
							p.request.resumeSession(m, p.session, w.ID, p.onResumed)
						}
					}
					if !any {
						ui.Text(c, m.HistoryNoWorkspace()).FontSize(fsSmall).TextColor(t.TextMuted)
					}
				})
			})
			ui.Row(c).Justify(ui.End).Children(func() {
				if pressable(textButton(c, m.CommonCancel())).Clicked() {
					open = false
				}
			})
		})
	})
	if !open {
		a.history.resumePicker = nil
	}
}

// ago 是会话最后使用的时间，写成"20 分钟前"；分档和 elapsed 一样。
func ago(m locales.Messages, t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return m.AppJustNow()
	case d < time.Hour:
		return m.AppMinutesAgo(int(d.Minutes()))
	case d < 48*time.Hour:
		return m.AppHoursAgo(int(d.Hours()))
	}
	return m.AppDaysAgo(int(d.Hours() / 24))
}

// agoInline 是嵌在句子里的 ago（"Connected just now"）：英文的"刚刚"在句中要小写。
func agoInline(m locales.Messages, t time.Time) string {
	if time.Since(t) < time.Minute {
		return m.AppJustNowInline()
	}
	return ago(m, t)
}

// sessionMessageCount 是卡片底行统一的气泡图标 + 消息数样式，悬停提示完整条数。
func sessionMessageCount(c *ui.Context, m locales.Messages, n int) {
	t := c.Theme()
	count := m.HistoryMessageCount(n)
	ui.Row(c).Gap(2).AlignItems(ui.Center).Shrink(0).Label(count).Tooltip(count).Children(func() {
		ui.Icon(c, iconDiscussion).FontSize(fsSmall).TextColor(t.TextMuted)
		ui.Text(c, thousands(n)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
	})
}

// sessionMeta 是项目历史卡片上的消息数和最近用的模型与思考深度；常驻进程是旧版本时没有模型，只显示消息数。
func sessionMeta(c *ui.Context, s history.Session) {
	t, m := c.Theme(), L(c)
	ui.Row(c).Gap(8).AlignItems(ui.Center).MinWidth(0).Children(func() {
		sessionMessageCount(c, m, s.Messages)
		if label := sessionModelLabel(m, s); label != "" {
			ui.Text(c, label).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(sessionModelTip(m, s))
		}
	})
}

// sessionModelLabel 把会话的模型名和思考深度拼成紧凑展示文字；模型名已自带深度词（如 Antigravity 的 Medium/High）时不重复拼。
func sessionModelLabel(m locales.Messages, s history.Session) string {
	model := shortModel(s.Model)
	eff := strings.TrimSpace(s.Effort)
	if eff == "" {
		return model
	}
	if model == "" {
		return effortLabel(m, eff)
	}
	if modelMentionsEffort(model, eff) {
		return model
	}
	return model + " " + effortLabel(m, eff)
}

func sessionModelTip(m locales.Messages, s history.Session) string {
	eff := strings.TrimSpace(s.Effort)
	switch {
	case s.Model != "" && eff != "":
		return s.Model + "\n" + effortLabel(m, eff)
	case s.Model != "":
		return s.Model
	case eff != "":
		return effortLabel(m, eff)
	}
	return ""
}

func modelMentionsEffort(model, eff string) bool {
	tokens := strings.FieldsFunc(strings.ToLower(model), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	target := strings.ToLower(strings.TrimSpace(eff))
	for _, tok := range tokens {
		if tok == target {
			return true
		}
		if target == "xhigh" && (tok == "xhigh" || tok == "extra") {
			return true
		}
	}
	return false
}

// previewLineWeight 按半角宽度估算预览文字占宽（非 ASCII 字符计 2），用于判断最后一条是否足以单独撑满一行以上。
func previewLineWeight(s string) int {
	w := 0
	for _, r := range s {
		if r < 128 {
			w++
		} else {
			w += 2
		}
	}
	return w
}

func formatPreviewLine(m locales.Messages, pl *history.PreviewLine) string {
	if pl == nil {
		return ""
	}
	text := oneLine(pl.Text)
	if text == "" {
		return ""
	}
	if pl.Role == "user" {
		return m.RecentYou(text)
	}
	return text
}

// sessionPreviewWidget 画历史卡片中间的固定两行预览区，靠上对齐：
// 搜索命中时展示高亮摘要；否则优先展示最后一条回复/提问，若最后一条较短则把前一条补在第一行、最后一条稳居第二行。
func sessionPreviewWidget(c *ui.Context, m locales.Messages, s history.Session, hit *history.Hit, fallback *recentPreview) {
	t := c.Theme()
	ui.Column(c).Height(historyPreviewHeight()).Justify(ui.Start).Clip().Children(func() {
		if hit != nil && hit.Role != "title" {
			snippetText(c, *hit).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(2).LineHeight(1.35)
			return
		}
		last := formatPreviewLine(m, s.LastMsg)
		prev := formatPreviewLine(m, s.PrevMsg)
		if last == "" && fallback != nil && fallback.text != "" {
			if fallback.user {
				last = m.RecentYou(fallback.text)
			} else {
				last = fallback.text
			}
		}
		if last == "" && prev != "" {
			last, prev = prev, ""
		}
		if last == "" {
			return
		}
		if prev != "" && previewLineWeight(last) <= 24 {
			ui.Text(c, prev).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().LineHeight(1.35).MinWidth(0)
			ui.Text(c, last).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().LineHeight(1.35).MinWidth(0)
			return
		}
		ui.Text(c, last).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(2).LineHeight(1.35)
	})
}

// shortModel 把模型 ID 写成简短的名字：claude-opus-5-5 → Opus 5.5，gpt-6-astra → GPT-6 Astra，
// grok-4.7-build → Grok 4.7。日期后缀和 build、latest 这类标记去掉。
func shortModel(id string) string {
	var words []string
	for _, w := range strings.Split(strings.ToLower(id), "-") {
		switch {
		case w == "" || w == "build" || w == "latest":
		case len(w) == 8 && strings.Trim(w, "0123456789") == "":
			// 20251001 这样的日期
		default:
			words = append(words, w)
		}
	}
	if len(words) > 1 && words[0] == "claude" {
		// claude-<家族>-<主版本>-<次版本>，旧的命名是 claude-<版本>-<家族>
		var family string
		var version []string
		for _, w := range words[1:] {
			if strings.Trim(w, "0123456789.") == "" {
				version = append(version, w)
			} else {
				family = w
			}
		}
		if family != "" {
			return strings.TrimSpace(capitalize(family) + " " + strings.Join(version, "."))
		}
	}
	out := ""
	for i, w := range words {
		switch {
		case w == "gpt":
			w = "GPT"
		case strings.Trim(w, "0123456789.") == "", len(w) > 1 && w[0] == 'o' && strings.Trim(w[1:], "0123456789") == "":
			// 版本号和 OpenAI 的 o 系列（o3、o4）保持原样
		default:
			w = capitalize(w)
		}
		// GPT 和版本号连写：gpt-6 → GPT-6
		if i > 0 && words[i-1] == "gpt" {
			out += "-" + w
		} else if out == "" {
			out = w
		} else {
			out += " " + w
		}
	}
	return out
}

func capitalize(w string) string {
	if w == "" {
		return w
	}
	return strings.ToUpper(w[:1]) + w[1:]
}

// resumeCommand 是在 posse 之外继续会话的命令，复制给用户自己用。
func resumeCommand(s history.Session) string {
	id := agent.Quote(s.ID)
	var cmd string
	switch s.Agent {
	case "claude":
		cmd = "claude --resume " + id
	case "codex":
		cmd = "codex resume " + id
	case "grok":
		cmd = "grok --resume " + id
	case "antigravity":
		cmd = "agy --conversation " + id
	default:
		return ""
	}
	if s.Cwd != "" {
		cmd = "cd " + agent.Quote(s.Cwd) + " && " + cmd
	}
	return cmd
}

// handoffText 是贴给下一个 agent 的交接：会话 ID、目录、查看命令。
func handoffText(s history.Session) string {
	var b strings.Builder
	fmt.Fprintf(&b, "session: %s\n", s.ID)
	if s.Cwd != "" {
		fmt.Fprintf(&b, "directory: %s\n", s.Cwd)
	}
	fmt.Fprintf(&b, "posse history show %s\n", s.ID)
	return b.String()
}

// --- 界面

func (a *app) historySidebarItem(c *ui.Context) ui.Element {
	item := a.navTile(c, historyBoardID, iconHistory, L(c).HistoryTitle(), nil)
	if a.revealSel && a.selected == historyBoardID {
		item.ScrollIntoView()
		a.revealSel = false
	}
	return item
}

func (a *app) historyBoard(c *ui.Context) {
	h := &a.history
	// 搜索框在侧栏里：侧栏收着时按搜索键先展开，下一帧侧栏画出来再聚焦
	if a.pressed(c, "historySearch") {
		if a.state.SidebarHidden {
			a.toggleSidebar()
		}
		h.focusSearch = true
	}
	a.band(c, func() {
		label := L(c).HistoryTitle()
		if h.sel != "" && h.detail != nil {
			s := h.detail.Session
			agentTile(c, s.Agent, iconSize)
			label = cmp.Or(oneLine(s.Title), s.ID, label)
		}
		titleText(c, label, fsTitle).MaxLines(1).Shrink(1).MinWidth(0).Selectable().Tooltip(label)
		ui.Spacer(c)
		a.closeBoardButton(c)
	})
	a.sessionDetail(c)
	// 上下方向键换选中的会话；焦点在搜索框里、列表上或哪儿都不在时都管用
	switch {
	case c.Shortcut(0, ui.KeyDown):
		a.stepSession(1)
	case c.Shortcut(0, ui.KeyUp):
		a.stepSession(-1)
	}
}

// historySidebar 是历史页的模块侧栏：标题行带按 agent 筛选，下面是搜索框、分组方式和会话列表。
func (a *app) historySidebar(c *ui.Context) {
	t := c.Theme()
	h := &a.history
	m := L(c)
	waiting := h.showWaiting(c)
	showIdx := h.showIndexing(c)
	a.moduleHeader(c, a.moduleLabel(c, historyBoardID, m.HistoryTitle()), func() {
		canSync := a.request().canWrite() && a.supportsTargetFeature("history.index.v1")
		busy := (canSync && h.syncRequest != nil && h.syncRequest.current()) || showIdx || waiting
		if busy {
			tip := m.HistoryIndexing()
			progress := ""
			if showIdx && h.status.Progress.Total > 0 {
				done, total := fmt.Sprint(h.status.Progress.Done), fmt.Sprint(h.status.Progress.Total)
				tip = m.HistoryIndexingProgress(done, total)
				progress = done + "/" + total
			} else if waiting && !showIdx {
				if strings.TrimSpace(h.query) != "" {
					tip = m.HistorySearching()
				} else {
					tip = m.HistoryLoading()
				}
			}
			// 进度与转圈固定留在顶栏行内，避免插在列表上方导致会话列表上下抖动。
			ui.Row(c).Gap(4).AlignItems(ui.Center).Shrink(0).Tooltip(tip).Children(func() {
				if progress != "" {
					ui.Text(c, progress).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine()
				}
				ui.Box(c).Size(compactBox(), compactBox()).Center().Shrink(0).Children(func() {
					hexSpinner(c, fsBody, t.TextMuted, tip)
				})
			})
		} else if canSync && pressable(iconButtonSized(c.Key("history-sync"), iconRefresh, m.HistorySync(), compactBox(), fsBody)).Clicked() {
			a.syncHistory()
		}
		a.historyAgentMenu(c)
	})
	ui.Column(c).Padding(0, iconBarPad(), 8, trafficLightX).Gap(8).Shrink(0).Children(func() {
		// 系统搜索框的占位文字固定是英文 Search，这里用普通输入框
		search := fieldInput(c, &h.query, m.HistorySearchPlaceholder(a.keyText("historySearch"))).Label(m.HistorySearchLabel())
		if h.focusSearch {
			h.focusSearch = false
			search.Focus()
		}
		changed := search.Changed()
		if h.query != "" && search.Shortcut(0, ui.KeyEscape) {
			h.query, changed = "", true
		}
		if changed {
			a.searchHistory(250 * time.Millisecond)
		}
		a.historyGroupSwitch(c)
	})
	searching := h.resQuery != ""
	// 可以聚焦：点过列表后方向键归它
	ui.Column(c).Grow(1).MinHeight(0).Focusable().FocusRing(false).Label(m.HistorySessionList()).Children(func() {
		a.historyTotals(c)
		a.historyNotice(c, searching)
		if searching {
			a.hitList(c)
		} else {
			a.sessionList(c)
		}
	})
}

// historyAgentMenu 是按 agent 筛选的漏斗，选了某一家时垫强调色淡底。
func (a *app) historyAgentMenu(c *ui.Context) {
	h := &a.history
	m := L(c)
	tip := m.HistoryFilterByAgent()
	if h.agent > 0 && h.agent < len(historyAgents) {
		tip = historyAgentLabel(m, historyAgents[h.agent])
	}
	b := toggleIconBox(c, "history-agent", iconFilter, tip, h.agent > 0, compactBox(), fsBody, rRow)
	menuButton(c, b, func(menu *popMenu) {
		ordered := append([]string{""}, a.historyAgentOrder()...)
		for _, ag := range ordered {
			idx := slices.Index(historyAgents, ag)
			if idx < 0 {
				continue
			}
			agName := ag
			item := menu.Item(historyAgentLabel(m, agName)).Checked(h.agent == idx)
			if agName != "" {
				item.Lead(func() { agentIcon(c, agName, smallIcon()) })
			}
			if item.Chosen() && h.agent != idx {
				h.agent = idx
				a.searchHistory(0)
			}
		}
	})
}

// stepSession 选中列表里看得见的下一个（step 为 1）或上一个会话，折起来的分组跳过；
// 还没选中时下键选第一个、上键选最后一个。到头了不动。
func (a *app) stepSession(step int) {
	h := &a.history
	type item struct {
		s   history.Session
		seq int
		row int // 在列表里是第几行
	}
	var items []item
	if h.resQuery != "" {
		for i, hit := range h.hits {
			seq := -1
			if hit.Role != "title" {
				seq = hit.Seq
			}
			items = append(items, item{hit.Session, seq, i})
		}
	} else {
		for i, r := range h.groupRows() {
			if r.session >= 0 {
				items = append(items, item{h.rowSession(r), -1, i})
			}
		}
	}
	if len(items) == 0 {
		return
	}
	to := 0
	if step < 0 {
		to = len(items) - 1
	}
	for i, it := range items {
		if sessionKey(it.s) == h.sel {
			to = i + step
			break
		}
	}
	if to < 0 || to >= len(items) {
		return
	}
	a.selectSession(items[to].s, items[to].seq)
	h.list.ScrollIntoView(items[to].row)
}

// historyTotals 是列表顶上的总计，跟着筛选走：平时是会话数、消息数和各 agent 的会话数；
// 搜索时是匹配的会话数、命中的消息数和各 agent 的匹配数。
func (a *app) historyTotals(c *ui.Context) {
	t := c.Theme()
	h := &a.history
	st := h.status
	m := L(c)
	sessions, messages, byAgent := st.Sessions, m.HistoryMessageCount(st.Messages), st.ByAgent
	if h.resQuery != "" {
		byAgent = map[string]int{}
		n := 0
		for _, hit := range h.hits {
			byAgent[hit.Agent]++
			n += hit.Matches
		}
		sessions, messages = len(h.hits), m.HistoryMessageHits(n)
	} else if ag := historyAgents[h.resAgent]; ag != "" {
		sessions = st.ByAgent[ag]
	}
	// 没有结果时下面的空状态已经说明了
	if sessions == 0 {
		return
	}
	count := m.HistorySessionCount(sessions)
	if h.resQuery != "" {
		count = m.HistoryMatchCount(sessions)
		if sessions >= historySearchLimit {
			// 搜索只取最相关的前 historySearchLimit 个
			count = m.HistoryTopMatches(historySearchLimit)
		}
	}
	ui.Column(c).Padding(12, 20, 8, 20).Gap(8).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, count).FontSize(fsBody).FontWeight(fwMedium).FontFeatures("tnum")
			if h.resAgent == 0 || h.resQuery != "" {
				ui.Text(c, messages).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
			}
		})
		if h.resAgent != 0 {
			return
		}
		ui.Row(c).Gap(12).Wrap().Children(func() {
			for _, ag := range a.historyAgentOrder() {
				n := byAgent[ag]
				if n == 0 {
					continue
				}
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					agentTile(c, ag, smallIcon())
					ui.Text(c, thousands(n)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Tooltip(agentTitle(ag))
				})
			}
		})
	})
	hline(c).Margin(0, 20)
}

// thousands 把整数写成带千分位的：12345 → 12,345。
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// cwdLink 是会话目录，点一下在访达中打开。
func (a *app) cwdLink(c *ui.Context, dir string) func() {
	return func() {
		t := c.Theme()
		b := ui.Row(c.Key("cwd")).Gap(4).Shrink(1)
		local := !a.remoteHost()
		if local {
			b.Role(ui.RoleButton).Label(L(c).CommonOpenInFinder()).Tooltip(L(c).HistoryOpenInFinderTip(dir))
		}
		color := t.TextMuted
		if local && b.Hovered() {
			color = t.Accent
		}
		b.Children(func() {
			ui.Icon(c, iconFolder).FontSize(fsBody).TextColor(color)
			ui.Text(c, shortPath(dir)).FontSize(fsSmall).Font(monoFont).TextColor(color).MaxLines(1).Shrink(1)
		})
		if local && b.Clicked() {
			if err := mygo.Shell.OpenPath(dir); err != nil {
				a.err = errtext.Text(err)
			}
		}
	}
}

// contextMeta 是会话最后一次请求占用的上下文比例；读不到用量的会话（grok、cursor）不显示。
func contextMeta(c *ui.Context, d *historyDetail) func() {
	if d.Context == nil || d.Context.Used <= 0 && d.Context.Window <= 0 {
		return nil
	}
	return func() {
		ctx := d.Context
		if ctx.Window <= 0 {
			ui.Text(c, L(c).HistoryContextTokens(ctx.Used)).FontSize(fsSmall).FontFeatures("tnum").TextColor(c.Theme().TextMuted).MaxLines(1).Shrink(0)
			return
		}
		ui.Text(c, L(c).HistoryContext(ctx.Percent())).FontSize(fsSmall).FontFeatures("tnum").TextColor(c.Theme().TextMuted).MaxLines(1).Shrink(0).
			Tooltip(L(c).HistoryContextTip(ctx.Used, ctx.Window))
	}
}

// showWaiting 在请求超过 150ms 仍未返回时报告需要显示加载态，快的查询不闪。
func (h *historyView) showWaiting(c *ui.Context) bool {
	if !(h.pending() || (!h.loaded && !h.askedAt.IsZero())) || h.failed != "" {
		return false
	}
	if wait := time.Until(h.askedAt.Add(150 * time.Millisecond)); wait > 0 {
		if c != nil {
			c.After(wait)
		}
		return false
	}
	return true
}

// historyNotice 是列表上方的一行说明：报错、退而求其次的结果，以及空列表时的首次加载/建索引说明。
// 已有列表时，加载与建索引状态固定展示在顶栏，不在这里插入文本顶动列表。
func (a *app) historyNotice(c *ui.Context, searching bool) {
	t := c.Theme()
	h := &a.history
	var msg string
	hasList := len(h.sessions) > 0 || len(h.hits) > 0
	waiting := !hasList && h.showWaiting(c)
	showIdx := !hasList && h.showIndexing(c)
	m := L(c)
	switch {
	case h.failed != "":
		msg = m.HistoryQueryFailed(h.failed)
	case waiting && strings.TrimSpace(h.query) != "":
		msg = m.HistorySearching()
	case waiting:
		msg = m.HistoryLoading()
	case showIdx && h.status.Progress.Total > 0:
		msg = m.HistoryIndexingProgress(fmt.Sprint(h.status.Progress.Done), fmt.Sprint(h.status.Progress.Total))
	case showIdx:
		msg = m.HistoryIndexing()
	case h.status.Error != "":
		msg = m.HistoryIndexFailed(errtext.Message(h.status.Error))
	case searching && h.anyWord:
		msg = m.HistoryAnyWord()
	}
	if msg == "" {
		return
	}
	ui.Text(c, msg).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.4).Padding(12, 20, 2, 20)
}

func (a *app) sessionList(c *ui.Context) {
	t := c.Theme()
	h := &a.history
	if h.loaded && len(h.sessions) == 0 && !h.status.Indexing && !h.pending() {
		a.historyEmpty(c, L(c).HistoryEmptyTitle(), L(c).HistoryEmptyBody())
		return
	}
	// 按时间（dayGroup）或文件夹分组；默认只展开第一组，其余只列组标题和会话数
	rows := h.groupRows()
	// 列表里有"几分钟前"，界面不再每秒重建，自己约下一帧
	c.After(30 * time.Second)
	h.list.Key = func(i int) any {
		if r := rows[i]; r.session >= 0 {
			return sessionKey(h.rowSession(r))
		}
		return "group:" + rows[i].group
	}
	fadeEdges(ui.List(c, &h.list, len(rows), func(i int) {
		r := rows[i]
		if r.session >= 0 {
			ui.Column(c).Children(func() {
				if i > 0 && rows[i-1].session >= 0 {
					hline(c).Margin(0, navPad)
				}
				a.sessionRow(c, h.rowSession(r), nil, len(r.path))
			})
			return
		}
		open := h.isGroupOpen(r.group)
		label := cmp.Or(r.group, L(c).HistoryUnknownFolder())
		if h.folderOf == nil {
			label = dayGroupText(L(c), r.group)
		}
		head := ui.Row(c.Key("group:"+r.group)).Padding(8, navPad, 4, navPad).Gap(4).Radius(rRow).AlignItems(ui.Center).
			Role(ui.RoleButton).Label(label)
		head.Children(func() {
			turn := float32(0)
			if open {
				turn = 90
			}
			chev := ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(t.TextMuted)
			chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
			ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(label)
			ui.Text(c, fmt.Sprint(r.count)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).Shrink(0)
		})
		if head.Clicked() {
			if h.groupOpen == nil {
				h.groupOpen = map[string]bool{}
			}
			h.groupOpen[r.group] = !open
		}
	}).Grow(1).Padding(4, navEnd, 8, trafficLightX-navPad).Gap(2), &h.list, colors(t).side)
}

// historyRow 是会话列表的一行：分组标题（session 为 -1）或一个会话。
// path 是从这一组里的顶层会话走到子会话的下标。
type historyRow struct {
	group   string
	count   int // 分组里的顶层会话数
	session int
	path    []int
}

func (h *historyView) isGroupOpen(g string) bool {
	if open, ok := h.groupOpen[g]; ok {
		return open
	}
	return len(h.groups) > 0 && g == h.groups[0]
}

// groupRows 列出分组标题和展开的分组里的会话；含子会话的父节点默认收起，点开才列出子会话。
func (h *historyView) groupRows() []historyRow {
	var rows []historyRow
	for i := 0; i < len(h.sessions); {
		g, j := h.groups[i], i
		for j < len(h.sessions) && h.groups[j] == g {
			j++
		}
		rows = append(rows, historyRow{group: g, count: j - i, session: -1})
		if h.isGroupOpen(g) {
			for k := i; k < j; k++ {
				rows = h.appendSessionRows(rows, g, k, h.sessions[k], nil)
			}
		}
		i = j
	}
	return rows
}

func (h *historyView) appendSessionRows(rows []historyRow, group string, session int, s history.Session, path []int) []historyRow {
	rows = append(rows, historyRow{group: group, session: session, path: append([]int(nil), path...)})
	if len(s.Children) > 0 && h.childOpen[sessionKey(s)] {
		for i := range s.Children {
			next := append(append([]int(nil), path...), i)
			rows = h.appendSessionRows(rows, group, session, s.Children[i], next)
		}
	}
	return rows
}

func (h *historyView) rowSession(r historyRow) history.Session {
	s := h.sessions[r.session]
	for _, i := range r.path {
		if i < 0 || i >= len(s.Children) {
			break
		}
		s = s.Children[i]
	}
	return s
}

func (a *app) hitList(c *ui.Context) {
	h := &a.history
	if h.loaded && len(h.hits) == 0 && !h.status.Indexing && !h.pending() {
		a.historyEmpty(c, L(c).HistoryNoResults(h.resQuery), L(c).HistoryNoResultsBody())
		return
	}
	c.After(30 * time.Second)
	h.list.Key = func(i int) any { return sessionKey(h.hits[i].Session) }
	fadeEdges(ui.List(c, &h.list, len(h.hits), func(i int) {
		hit := h.hits[i]
		ui.Column(c).Children(func() {
			if i > 0 {
				hline(c).Margin(0, navPad)
			}
			a.sessionRow(c, hit.Session, &hit, 0)
		})
	}).Grow(1).Padding(8, navEnd, 8, trafficLightX-navPad).Gap(2), &h.list, colors(c.Theme()).side)
}

func (a *app) historyEmpty(c *ui.Context, title, body string) {
	t := c.Theme()
	ui.Column(c).Padding(24, 20).Gap(6).Children(func() {
		ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium)
		ui.Text(c, body).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45)
	})
}

// hoverTrashOverlay 把删除按钮浮在卡片底行右侧并带左缘淡化渐变，悬停时不挤压模型名称也不引发文字跳动。
func hoverTrashOverlay(c *ui.Context, baseBg, rowBg ui.Color, tip string) bool {
	clicked := false
	solid := rowBg.Over(baseBg)
	ui.Row(c.Key("trash-over")).Absolute().Top(0).Bottom(0).Right(0).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Width(20).Height(sz(20)).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
			fadeIn(p, r, baseBg, rowBg)
		})
		ui.Box(c).Width(miniBox()).Height(sz(20)).Center().Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(r, solid, 0)
		}).Children(func() {
			if iconButtonSized(c.Key("trash"), iconTrash, tip, miniBox(), fsSmall).Clicked() {
				clicked = true
			}
		})
	})
	return clicked
}

// sessionRow 是历史列表里的定高三段卡片：顶行图标/标题/时间，中间固定两行最新消息或命中摘要，底行目录/消息数/子会话折叠/模型与思考深度及悬停删除。
func (a *app) sessionRow(c *ui.Context, s history.Session, hit *history.Hit, depth int) {
	t, m := c.Theme(), L(c)
	title := cmp.Or(oneLine(s.Title), s.ID)
	key := sessionKey(s)
	// 嵌套很深时给目录、模型和时间留出可读宽度。
	indent := min(float32(depth)*treeIndent, a.sidebarWidth()/4)
	// 不用 RoleButton 包裹整行，避免 macOS 无障碍树折叠内部的展开子会话与删除按钮。
	row := ui.Row(c.Key(key)).Margin(0, 0, 0, indent).Padding(8, navPad).Gap(8).Radius(rControl).
		AlignItems(ui.Start).Label(title)
	rowBg := selectedColor(c, row, a.history.sel == key)
	row.Background(rowBg)
	childClicked, trashClicked := false, false
	canWrite := a.request().canWrite()
	row.Children(func() {
		agentTip := agentTitle(s.Agent)
		if tip := sessionModelTip(m, s); tip != "" {
			agentTip += "\n" + tip
		}
		ui.Row(c).Height(sz(20)).AlignItems(ui.Center).Shrink(0).Children(func() {
			agentIcon(c, s.Agent, iconSize).Tooltip(agentTip)
		})
		ui.Column(c).Gap(2).Grow(1).Shrink(1).Basis(0).MinWidth(0).Children(func() {
			ui.Row(c).Height(sz(20)).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Grow(1).Shrink(1).MinWidth(0).Tooltip(title)
				ui.Text(c, ago(m, s.UpdatedAt)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).
					SingleLine().Shrink(0).Tooltip(m.AppDateTime(s.UpdatedAt.Local()))
			})
			sessionPreviewWidget(c, m, s, hit, nil)
			ui.Row(c).Height(sz(20)).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Gap(6).Grow(1).Shrink(1).Basis(0).MinWidth(0).AlignItems(ui.Center).Children(func() {
					if s.Cwd != "" {
						ui.Text(c, filepath.Base(shortPath(s.Cwd))).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).
							SingleLine().Shrink(1).MinWidth(0).Tooltip(s.Cwd)
					}
					sessionMessageCount(c, m, s.Messages)
					if hit == nil && len(s.Children) > 0 {
						open := a.history.childOpen[key]
						label := m.HistoryExpandChildren(len(s.Children))
						if open {
							label = m.HistoryCollapseChildren(len(s.Children))
						}
						btn := ui.Row(c.Key("kids")).Height(sz(18)).Padding(0, 4).Gap(2).Radius(rSmall).AlignItems(ui.Center).
							Shrink(0).Role(ui.RoleButton).Label(label).Tooltip(label)
						bg := ui.Transparent
						if btn.Hovered() {
							bg = colors(t).wash
						}
						btn.Background(btn.AnimateColor("bg", bg, hover))
						btn.Children(func() {
							turn := float32(0)
							if open {
								turn = 90
							}
							chev := ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
							chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
							ui.Text(c, fmt.Sprint(len(s.Children))).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
						})
						if btn.Clicked() {
							childClicked = true
							if a.history.childOpen == nil {
								a.history.childOpen = map[string]bool{}
							}
							a.history.childOpen[key] = !open
						}
					}
					if modelLabel := sessionModelLabel(m, s); modelLabel != "" {
						ui.Text(c, modelLabel).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(sessionModelTip(m, s))
					}
				})
				if canWrite && row.Hovered() && slices.Contains(agent.Known, s.Agent) {
					tip := m.CommonMoveToTrash()
					if history.IsCursorIDEChat(s.Path) {
						tip = m.CommonDelete()
					}
					if hoverTrashOverlay(c, colors(t).side, rowBg, tip) {
						trashClicked = true
						a.trashListedSession(m, s)
					}
				}
			})
		})
	})
	if !childClicked && !trashClicked && row.Clicked() {
		// 已经选中的父卡片再次点击时直接切换子会话展开/收起
		if hit == nil && len(s.Children) > 0 && a.history.sel == key {
			if a.history.childOpen == nil {
				a.history.childOpen = map[string]bool{}
			}
			a.history.childOpen[key] = !a.history.childOpen[key]
			return
		}
		seq := -1
		if hit != nil && hit.Role != "title" {
			seq = hit.Seq
		}
		a.selectSession(s, seq)
	}
}

// snippetText 显示命中摘要，命中的词用正文色加粗，其余是次要色。
func snippetText(c *ui.Context, hit history.Hit) ui.Element {
	t := c.Theme()
	spans := []ui.Span{{Text: L(c).HistorySnippetRole(roleName(L(c), hit.Role, hit.Agent))}}
	last := 0
	for _, sp := range hit.Spans {
		if sp.Start < last || sp.End > len(hit.Snippet) {
			continue
		}
		spans = append(spans, ui.Span{Text: hit.Snippet[last:sp.Start]}, ui.Span{Text: hit.Snippet[sp.Start:sp.End], Color: t.Text, Weight: fwBold})
		last = sp.End
	}
	spans = append(spans, ui.Span{Text: hit.Snippet[last:]})
	return ui.RichText(c, spans...)
}

func (a *app) sessionDetail(c *ui.Context) {
	t := c.Theme()
	h := &a.history
	if h.sel == "" {
		ui.Column(c).Grow(1).Padding(pageGap).Center().Children(func() {
			emptyCard(c).MaxWidth(420).Padding(24).Gap(12).Children(func() {
				tile(c, iconHistory, 48, colors(t).tint, t.Accent)
				ui.Column(c).Gap(6).Children(func() {
					titleText(c, L(c).HistoryIntroTitle(), fsPage)
					ui.Text(c, L(c).HistoryIntroBody()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5)
				})
				if n := h.status.Sessions; n > 0 {
					ui.Text(c, L(c).HistoryIndexedCount(n)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
				}
			})
		})
		return
	}
	d := h.detail
	if d == nil {
		return
	}
	a.renderSessionDetail(c, d, &h.tools, &h.messages, &h.placed, h.hitSeq, h.resQuery, h.detailReq, nil, nil)
}

// renderSessionDetail 画会话详情的元信息、操作条与消息列表，供全局历史页和工作区历史标签共用。
func (a *app) renderSessionDetail(c *ui.Context, d *historyDetail, tools *bool, list *ui.ListState, placed *bool, hitSeq int, query string, imageReq uint64, onSwitchTerminal, onResumed func()) {
	t := c.Theme()
	s := d.Session
	ui.Column(c).Background(colors(t).card).Padding(12, cardPad).Gap(8).Shrink(0).Children(func() {
		var model, cwd, branch func()
		if label := sessionModelLabel(L(c), s); label != "" {
			model = metaMono(c, nil, label, sessionModelTip(L(c), s))
		}
		if s.Cwd != "" {
			cwd = a.cwdLink(c, s.Cwd)
		}
		if s.Branch != "" {
			branch = metaMono(c, iconBranch, s.Branch, s.Branch)
		}
		metaRow(c, meta(c, agentTitle(s.Agent)), model, cwd, branch, meta(c, L(c).AppDateTime(s.UpdatedAt.Local())), meta(c, L(c).HistoryMessageCount(s.Messages)), contextMeta(c, d))
		// 放不下时折行（英文），"显示工具调用"靠右
		ide := history.IsCursorIDEChat(s.Path)
		supported := slices.Contains(agent.Known, s.Agent)
		resumeCmd := resumeCommand(s)
		canWrite := a.request().canWrite()
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if d.Terminal != "" {
				if pressable(accentButton(c, L(c).HistorySwitchToTerminal())).Clicked() {
					if w, _ := a.findTerminal(d.Terminal); w != nil {
						if onSwitchTerminal != nil {
							onSwitchTerminal()
						}
						a.openTerminal(w.ID, d.Terminal)
					}
				}
			} else if canWrite && supported && !ide && pressable(accentButton(c, L(c).HistoryContinueInPosse())).Tooltip(resumeCmd).Clicked() {
				a.resumeSessionWith(L(c), s, onResumed)
			}
			if supported && !ide && resumeCmd != "" && pressable(textButton(c, L(c).HistoryCopyResumeCommand())).Tooltip(resumeCmd).Clicked() {
				c.WriteClipboard(resumeCmd)
			}
			if pressable(textButton(c, L(c).HistoryCopyHandoff())).Tooltip(handoffText(s)).Clicked() {
				c.WriteClipboard(handoffText(s))
			}
			label := L(c).CommonMoveToTrash()
			if ide {
				label = L(c).CommonDelete()
			}
			if canWrite && supported && pressable(textButton(c, label)).Clicked() {
				a.askTrashSession(L(c), d)
			}
			ui.Row(c).Grow(1).Justify(ui.End).Children(func() {
				ui.Checkbox(c, tools, L(c).HistoryShowToolCalls())
			})
		})
	})
	hline(c)
	a.renderTranscript(c, ui.Column(c).Grow(1).MinHeight(0).Background(colors(t).card), d, *tools, list, placed, hitSeq, query, imageReq)
}

// 历史详情和固定休眠会话预览都把对话铺满主栏，共用同一套消息列表。
func (a *app) renderTranscript(c *ui.Context, pane ui.Element, d *historyDetail, tools bool, list *ui.ListState, placed *bool, hitSeq int, query string, imageReq uint64) {
	t := c.Theme()
	s := d.Session
	msgs := d.visible(tools, hitSeq)
	if len(msgs) == 0 {
		pane.Children(func() {
			a.historyEmpty(c, L(c).HistoryNoMessages(), L(c).HistoryNoMessagesBody())
		})
		return
	}
	ns := queryWords(query)
	list.Key = func(i int) any { return [2]any{msgs[i].msg.Seq, msgs[i].tools != nil} }
	if !*placed {
		// 从搜索结果打开时定位到命中的消息，否则从第一句读起
		*placed = true
		list.ScrollTo(0, ui.Start)
		for i, it := range msgs {
			if it.tools == nil && it.msg.Seq == hitSeq {
				list.ScrollTo(i, ui.Center)
				break
			}
		}
	}
	pane.Grow(1).Shrink(1).Clip().Children(func() {
		transcript := ui.List(c, list, len(msgs), func(i int) {
			it := msgs[i]
			if it.tools != nil {
				expanded := i+1 < len(msgs) && msgs[i+1].tools == nil && msgs[i+1].msg.Seq == it.tools[0].Seq
				if it.msg.Role == "reasoning" {
					a.thinkRun(c, d, it.tools, expanded)
				} else {
					a.toolRun(c, d, it.tools, expanded)
				}
				return
			}
			a.messageViewOf(c, d, s, it.msg, ns, it.msg.Seq == hitSeq, imageReq)
		}).Grow(1).Padding(cardPad-8, 0, 32, 0).Gap(6) // 第一条消息自身的上内边距为 8，两者合计 cardPad。
		fadeEdges(transcript, list, colors(t).card)
	})
}

// 消息框自身有 12 的内边距，两者相加让文字和会话信息对齐。
const transcriptInset = cardPad - 12

// transcriptWidth 是对话的版心宽度：默认字号下一行四十几个汉字，随 Markdown 字号等比放宽。
func (a *app) transcriptWidth() float32 { return 680 * a.mdSize() / defaultEditorFontSize }

// thinkRun 是折起来的一段思考：点一下展开或收起。不跟着「显示工具调用」开关。
func (a *app) thinkRun(c *ui.Context, d *historyDetail, run []history.Message, expanded bool) {
	t := c.Theme()
	open := d.opened[run[0].Seq]
	row := ui.Row(c.Key("think")).Height(sz(26)).Margin(0, transcriptInset).Padding(0, 12).Gap(6).Radius(rControl).AlignItems(ui.Center).AlignSelf(ui.Start).Role(ui.RoleButton)
	selectedBg(c, row, false)
	row.Children(func() {
		turn := float32(0)
		if open || expanded {
			turn = 90
		}
		ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(t.TextMuted).Rotate(turn)
		ui.Text(c, L(c).HistoryRoleReasoning()).FontSize(fsSmall).TextColor(t.TextMuted)
	})
	if row.Clicked() {
		if d.opened == nil {
			d.opened = map[int]bool{}
		}
		if open {
			delete(d.opened, run[0].Seq)
		} else {
			d.opened[run[0].Seq] = true
		}
		d.openedV++
	}
}

// toolRun 是折起来的一串工具调用：点一下展开或收起。打开子会话的按钮在这一行旁边，不放进可点的折叠条里。
func (a *app) toolRun(c *ui.Context, d *historyDetail, run []history.Message, expanded bool) {
	t := c.Theme()
	open := d.opened[run[0].Seq]
	ui.Row(c.Key("tools-line")).Margin(0, transcriptInset).Gap(6).AlignItems(ui.Center).AlignSelf(ui.Start).Children(func() {
		row := ui.Row(c.Key("tools")).Height(sz(26)).Padding(0, 12).Gap(6).Radius(rControl).AlignItems(ui.Center).Role(ui.RoleButton)
		selectedBg(c, row, false)
		row.Children(func() {
			turn := float32(0)
			if open {
				turn = 90
			}
			ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(t.TextMuted).Rotate(turn)
			ui.Text(c, L(c).HistoryToolCalls(len(run))).FontSize(fsSmall).TextColor(t.TextMuted)
		})
		if row.Clicked() {
			if d.opened == nil {
				d.opened = map[int]bool{}
			}
			if open {
				delete(d.opened, run[0].Seq)
			} else {
				d.opened[run[0].Seq] = true
			}
			d.openedV++
		}
		if !expanded {
			a.subagentButtons(c, d.Session, run)
		}
	})
}

// subagentButtons 打开这次工具调用派出去的子会话。同一条只出现一次。
func (a *app) subagentButtons(c *ui.Context, parent history.Session, msgs []history.Message) {
	seen := map[string]bool{}
	for _, m := range msgs {
		if m.ChildPath == "" || seen[m.ChildPath] {
			continue
		}
		seen[m.ChildPath] = true
		child := history.Session{Agent: parent.Agent, ID: m.Child, Path: m.ChildPath}
		if pressable(textButton(c.Key(m.ChildPath), L(c).HistoryOpenSubagent())).Clicked() {
			if w := a.workspace(a.selected); w != nil {
				a.openHistoryTab(w, child, nil, "", true)
			} else {
				a.selectSession(child, -1)
			}
		}
	}
}

func (a *app) messageViewOf(c *ui.Context, d *historyDetail, s history.Session, m history.Message, ns []string, hit bool, imageReq uint64) {
	t := c.Theme()
	who := roleName(L(c), m.Role, s.Agent)
	whoColor := t.TextMuted
	if m.Role == "user" {
		whoColor = t.Accent
	}
	// agent 的回复不装框，直接铺开；命中搜索的那条铺一层琥珀淡底
	box := ui.Column(c).Margin(0, transcriptInset).Padding(8, 12).Gap(6).Radius(rCard)
	switch {
	case hit:
		box.Background(soft(t, colors(t).honey))
	case m.Role == "user":
		// 自己说的话靠右、强调色淡底，一眼和 agent 的回复分开
		box.Background(colors(t).tint).AlignSelf(ui.End).MaxWidth(a.transcriptWidth() * 0.8)
	}
	box.Children(func() {
		ui.Row(c).Gap(8).Children(func() {
			ui.Text(c, who).FontSize(fsSmall).FontWeight(fwMedium).TextColor(whoColor)
			if !m.At.IsZero() {
				ui.Text(c, L(c).AppDateTime(m.At.Local())).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted)
			}
		})
		text := strings.TrimSpace(m.Text)
		switch m.Role {
		case "reasoning":
			highlighted(c, text, ns).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5).Selectable()
		case "tool":
			highlighted(c, text, ns).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).MaxLines(8).LineHeight(1.5).Selectable()
			a.subagentButtons(c, s, []history.Message{m})
		case "assistant":
			// agent 的回复按 Markdown 显示；用户自己打的字原样显示
			ui.Column(c).Selectable().Children(func() {
				mdView{words: ns, size: a.mdSize(), imgs: a.historyImagesFor(d, s, imageReq)}.page(c, markdownOf(d, m))
			})
		default:
			highlighted(c, text, ns).FontSize(a.mdSize()).LineHeight(1.55).Selectable()
		}
	})
}

// markdownOf 返回消息解析好的 Markdown，按消息序号缓存在对应详情对象上。
func markdownOf(d *historyDetail, m history.Message) []mdBlock {
	if d.md == nil {
		d.md = map[int][]mdBlock{}
	}
	bs, ok := d.md[m.Seq]
	if !ok {
		bs = parseHistoryMarkdown(strings.TrimSpace(m.Text))
		d.md[m.Seq] = bs
	}
	return bs
}

// highlighted 把文字里出现的搜索词标上底色，方便在长消息里找到命中处。
func highlighted(c *ui.Context, text string, words []string) ui.Element {
	marks := markRanges(text, words)
	if len(marks) == 0 {
		return ui.Text(c, text)
	}
	return ui.RichText(c, markSpans(text, marks, ui.Span{}, colors(c.Theme()).mark)...)
}

// markRanges 返回 text 里搜索词出现的字节区间，按位置排好、互不重叠。
func markRanges(text string, words []string) [][2]int {
	if len(words) == 0 {
		return nil
	}
	lower := strings.ToLower(text)
	// 转小写改变了字节长度时位置对不上，干脆不标
	if len(lower) != len(text) {
		return nil
	}
	var marks [][2]int
	for _, w := range words {
		for i := 0; ; {
			j := strings.Index(lower[i:], w)
			if j < 0 {
				break
			}
			marks = append(marks, [2]int{i + j, i + j + len(w)})
			i += j + len(w)
		}
	}
	slices.SortFunc(marks, func(a, b [2]int) int { return a[0] - b[0] })
	out := marks[:0]
	last := 0
	for _, m := range marks {
		if m[0] >= last {
			out = append(out, m)
			last = m[1]
		}
	}
	return out
}

// queryWords 是搜索框里的词，小写，去掉引号。
func queryWords(q string) []string {
	return strings.Fields(strings.ToLower(strings.ReplaceAll(q, `"`, " ")))
}

// roleName 是对话里说话的一方：你、agent 的名字或工具。
func roleName(m locales.Messages, role, agent string) string {
	switch role {
	case "user":
		return m.HistoryRoleUser()
	case "assistant":
		return agentTitle(agent)
	case "tool":
		return m.HistoryRoleTool()
	case "reasoning":
		return m.HistoryRoleReasoning()
	}
	return ""
}

// 按时间分组时的组名是代号，显示时由 dayGroupText 按界面语言写：切语言不会让点过的展开状态对不上。
const (
	groupToday     = "today"
	groupYesterday = "yesterday"
	groupWeek      = "week"
	groupMonth     = "month"
	groupOlder     = "older"
)

func dayGroup(t time.Time) string {
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return groupToday
	case !t.Before(today.AddDate(0, 0, -1)):
		return groupYesterday
	case !t.Before(today.AddDate(0, 0, -7)):
		return groupWeek
	case !t.Before(today.AddDate(0, 0, -30)):
		return groupMonth
	}
	return groupOlder
}

func dayGroupText(m locales.Messages, g string) string {
	switch g {
	case groupToday:
		return m.AppToday()
	case groupYesterday:
		return m.AppYesterday()
	case groupWeek:
		return m.HistoryGroupLast7Days()
	case groupMonth:
		return m.HistoryGroupLast30Days()
	}
	return m.HistoryGroupOlder()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
