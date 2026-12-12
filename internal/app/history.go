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
	"github.com/egoist/mygo/style"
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

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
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

func (h *historyView) showIndexing() bool {
	c := ui.Current()
	if !h.status.Indexing || h.failed != "" {
		return false
	}
	if h.syncManual || h.indexingSince.IsZero() {
		return true
	}
	if wait := time.Until(h.indexingSince.Add(400 * time.Millisecond)); wait > 0 {
		if c != nil {
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(wait)
		}
		return false
	}
	return true
}

func (h *historyView) syncBusy() bool {
	// TODO(mygo 1.0): showIndexing reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
	return (h.syncRequest != nil && h.syncRequest.current()) || h.showIndexing()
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
			h.list.ScrollTo(0, style.Start)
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
func (a *app) historyGroupSwitch() {
	sel := 0
	if a.state.HistoryByFolder {
		sel = 1
	}
	if segmented(&sel, L().HistoryGroupBy(), L().HistoryGroupByTime(), L().HistoryGroupByFolder()) {
		a.state.HistoryByFolder = sel == 1
		a.saveState()
		a.setHistoryGrouping()
		a.history.list.ScrollTo(0, style.Start)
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
	// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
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

func (a *app) historyResumeDialog() {
	c := ui.Current()
	p := a.history.resumePicker
	if p == nil {
		return
	}
	open := p.request.canWrite()
	m, t := L(), c.Theme()
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		ui.Column().Style(style.Width(sz(440)), style.Gap(12)).Children(func() {
			titleText(m.HistoryChooseWorkspace(), fsTitle)
			ui.ScrollView().Style(style.MaxHeight(sz(320))).Children(func() {
				ui.Column().Style(style.Gap(4)).Children(func() {
					any := false
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, w := range a.workspaces {
						if w.Missing || a.isChat(w.ID) {
							continue
						}
						any = true
						icon := func() { ui.Icon(iconFolder).Style(style.FontSize(iconSize), style.TextColor(style.Palette.TextMuted)) }
						// TODO(mygo 1.0): this handler changes open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						a.navRowAt("history-resume:"+w.ID, false, icon, a.workspaceTitle(m, &w), shortPath(w.Path), "", nil).OnClick(func() {
							open = false
							p.request.resumeSession(m, p.session, w.ID, p.onResumed)
						})
					}
					if !any {
						ui.Text(m.HistoryNoWorkspace()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					}
				})
			})
			ui.Row().Style(style.Justify(style.End)).Children(func() {
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					open = false
				})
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
func sessionMessageCount(m locales.Messages, n int) {
	count := m.HistoryMessageCount(n)
	ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Label(count).Tooltip(count).Children(func() {
		ui.Icon(iconDiscussion).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		ui.Text(thousands(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
	})
}

// sessionMeta 是项目历史卡片上的消息数和最近用的模型与思考深度；常驻进程是旧版本时没有模型，只显示消息数。
func sessionMeta(s history.Session) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.MinWidth(0)).Children(func() {
		sessionMessageCount(m, s.Messages)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if label := sessionModelLabel(m, s); label != "" {
			ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(sessionModelTip(m, s))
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
func sessionPreviewWidget(m locales.Messages, s history.Session, hit *history.Hit, fallback *recentPreview) {
	ui.Column().Style(style.Height(historyPreviewHeight()), style.Justify(style.Start), style.Overflow(style.Clip)).Children(func() {
		if hit != nil && hit.Role != "title" {
			snippetText(*hit).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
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
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if prev != "" && previewLineWeight(last) <= 24 {
			ui.Text(prev).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.LineHeight(1.35), style.MinWidth(0))
			ui.Text(last).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.LineHeight(1.35), style.MinWidth(0))
			return
		}
		ui.Text(last).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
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

func (a *app) historySidebarItem() ui.Element {
	item := a.navTile(historyBoardID, iconHistory, L().HistoryTitle(), nil)
	if a.revealSel && a.selected == historyBoardID {
		// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
		item.ScrollIntoView()
		a.revealSel = false
	}
	return item
}

func (a *app) historyBoard() {
	c := ui.Current()
	h := &a.history
	// 搜索框在侧栏里：侧栏收着时按搜索键先展开，下一帧侧栏画出来再聚焦
	if a.pressed("historySearch") {
		if a.state.SidebarHidden {
			a.toggleSidebar()
		}
		h.focusSearch = true
	}
	a.band(func() {
		label := L().HistoryTitle()
		if h.sel != "" && h.detail != nil {
			s := h.detail.Session
			agentTile(s.Agent, iconSize)
			label = cmp.Or(oneLine(s.Title), s.ID, label)
		}
		titleText(label, fsTitle).Style(style.MaxLines(1), style.Shrink(1), style.MinWidth(0)).Selectable().Tooltip(label)
		ui.Spacer()
		a.closeBoardButton()
	})
	a.sessionDetail()
	// 上下方向键换选中的会话；焦点在搜索框里、列表上或哪儿都不在时都管用
	// TODO(mygo 1.0): c.Shortcut is gone: use ui.Shortcut(mods, key, func() { … })
	switch {
	case c.Shortcut(0, ui.KeyDown):
		a.stepSession(1)
	case c.Shortcut(0, ui.KeyUp):
		a.stepSession(-1)
	}
}

// historySidebar 是历史页的模块侧栏：标题行带按 agent 筛选，下面是搜索框、分组方式和会话列表。
func (a *app) historySidebar() {
	h := &a.history
	m := L()
	waiting := h.showWaiting()
	showIdx := h.showIndexing()
	a.moduleHeader(a.moduleLabel(historyBoardID, m.HistoryTitle()), func() {
		canSync := a.request().canWrite() && a.supportsTargetFeature("history.index.v1")
		busy := (canSync && h.syncRequest != nil && h.syncRequest.current()) || showIdx || waiting
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
			ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Tooltip(tip).Children(func() {
				if progress != "" {
					ui.Text(progress).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				}
				ui.Box().Style(style.Width(compactBox()), style.Height(compactBox()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
					hexSpinner(fsBody, style.Palette.TextMuted, tip)
				})
			})
		} else if canSync && pressable(iconButtonSized(iconRefresh, m.HistorySync(), compactBox(), fsBody)).Clicked() {
			a.syncHistory()
		}
		a.historyAgentMenu()
	})
	ui.Column().Style(style.Padding(0, iconBarPad(), 8, trafficLightX), style.Gap(8), style.NoShrink(true)).Children(func() {
		// 系统搜索框的占位文字固定是英文 Search，这里用普通输入框
		search := fieldInput(&h.query, m.HistorySearchPlaceholder(a.keyText("historySearch"))).Label(m.HistorySearchLabel())
		if h.focusSearch {
			h.focusSearch = false
			// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
			search.Focus()
		}
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		changed := search.Changed()
		// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
		if h.query != "" && search.Shortcut(0, ui.KeyEscape) {
			h.query, changed = "", true
		}
		if changed {
			a.searchHistory(250 * time.Millisecond)
		}
		a.historyGroupSwitch()
	})
	searching := h.resQuery != ""
	// 可以聚焦：点过列表后方向键归它
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable().FocusRing(false).Label(m.HistorySessionList()).Children(func() {
		a.historyTotals()
		a.historyNotice(searching)
		if searching {
			a.hitList()
		} else {
			a.sessionList()
		}
	})
}

// historyAgentMenu 是按 agent 筛选的漏斗，选了某一家时垫强调色淡底。
func (a *app) historyAgentMenu() {
	h := &a.history
	m := L()
	tip := m.HistoryFilterByAgent()
	if h.agent > 0 && h.agent < len(historyAgents) {
		tip = historyAgentLabel(m, historyAgents[h.agent])
	}
	b := toggleIconBox("history-agent", iconFilter, tip, h.agent > 0, compactBox(), fsBody, rRow)
	menuButton(b, func(menu *popMenu) {
		ordered := append([]string{""}, a.historyAgentOrder()...)
		for _, ag := range ordered {
			idx := slices.Index(historyAgents, ag)
			if idx < 0 {
				continue
			}
			agName := ag
			item := menu.Item(historyAgentLabel(m, agName)).Checked(h.agent == idx)
			if agName != "" {
				item.Lead(func() { agentIcon(agName, smallIcon()) })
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
func (a *app) historyTotals() {
	h := &a.history
	st := h.status
	m := L()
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
	ui.Column().Style(style.Padding(12, 20, 8, 20), style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
			ui.Text(count).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if h.resAgent == 0 || h.resQuery != "" {
				ui.Text(messages).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
			}
		})
		if h.resAgent != 0 {
			return
		}
		ui.Row().Style(style.Gap(12), style.Wrap(true)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, ag := range a.historyAgentOrder() {
				n := byAgent[ag]
				if n == 0 {
					continue
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					agentTile(ag, smallIcon())
					ui.Text(thousands(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted)).Tooltip(agentTitle(ag))
				})
			}
		})
	})
	hline().Style(style.Margin(0, 20))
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
func (a *app) cwdLink(dir string) func() {
	return func() {
		b := ui.Row().Key("cwd").Style(style.Gap(4), style.Shrink(1))
		local := !a.remoteHost()
		if local {
			b.Role(ui.RoleButton).Label(L().CommonOpenInFinder()).Tooltip(L().HistoryOpenInFinderTip(dir))
		}
		color := style.Palette.TextMuted
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if local && b.Hovered() {
			color = style.Palette.Accent
		}
		b.Children(func() {
			ui.Icon(iconFolder).Style(style.FontSize(fsBody), style.TextColor(color))
			ui.Text(shortPath(dir)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(color), style.MaxLines(1), style.Shrink(1))
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if local && b.Clicked() {
			if err := mygo.Shell.OpenPath(dir); err != nil {
				a.err = errtext.Text(err)
			}
		}
	}
}

// contextMeta 是会话最后一次请求占用的上下文比例；读不到用量的会话（grok、cursor）不显示。
func contextMeta(d *historyDetail) func() {
	if d.Context == nil || d.Context.Used <= 0 && d.Context.Window <= 0 {
		return nil
	}
	return func() {
		ctx := d.Context
		if ctx.Window <= 0 {
			ui.Text(L().HistoryContextTokens(ctx.Used)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.NoShrink(true))
			return
		}
		ui.Text(L().HistoryContext(ctx.Percent())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.NoShrink(true)).
			Tooltip(L().HistoryContextTip(ctx.Used, ctx.Window))
	}
}

// showWaiting 在请求超过 150ms 仍未返回时报告需要显示加载态，快的查询不闪。
func (h *historyView) showWaiting() bool {
	c := ui.Current()
	if !(h.pending() || (!h.loaded && !h.askedAt.IsZero())) || h.failed != "" {
		return false
	}
	if wait := time.Until(h.askedAt.Add(150 * time.Millisecond)); wait > 0 {
		if c != nil {
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(wait)
		}
		return false
	}
	return true
}

// historyNotice 是列表上方的一行说明：报错、退而求其次的结果，以及空列表时的首次加载/建索引说明。
// 已有列表时，加载与建索引状态固定展示在顶栏，不在这里插入文本顶动列表。
func (a *app) historyNotice(searching bool) {
	h := &a.history
	var msg string
	hasList := len(h.sessions) > 0 || len(h.hits) > 0
	waiting := !hasList && h.showWaiting()
	showIdx := !hasList && h.showIndexing()
	m := L()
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
	ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.4), style.Padding(12, 20, 2, 20))
}

func (a *app) sessionList() {
	c := ui.Current()
	t := c.Theme()
	h := &a.history
	if h.loaded && len(h.sessions) == 0 && !h.status.Indexing && !h.pending() {
		a.historyEmpty(L().HistoryEmptyTitle(), L().HistoryEmptyBody())
		return
	}
	// 按时间（dayGroup）或文件夹分组；默认只展开第一组，其余只列组标题和会话数
	rows := h.groupRows()
	// 列表里有"几分钟前"，界面不再每秒重建，自己约下一帧
	// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
	c.After(30 * time.Second)
	h.list.Key = func(i int) any {
		if r := rows[i]; r.session >= 0 {
			return sessionKey(h.rowSession(r))
		}
		return "group:" + rows[i].group
	}
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	fadeEdges(ui.List(&h.list, len(rows), func(i int) {
		r := rows[i]
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if r.session >= 0 {
			ui.Column().Children(func() {
				if i > 0 && rows[i-1].session >= 0 {
					hline().Style(style.Margin(0, navPad))
				}
				a.sessionRow(h.rowSession(r), nil, len(r.path))
			})
			return
		}
		open := h.isGroupOpen(r.group)
		label := cmp.Or(r.group, L().HistoryUnknownFolder())
		if h.folderOf == nil {
			label = dayGroupText(L(), r.group)
		}
		head := ui.Row().Key("group:"+r.group).Style(style.Padding(8, navPad, 4, navPad), style.Gap(4), style.Radius(rRow), style.Align(style.Center)).
			Role(ui.RoleButton).Label(label)
		head.Children(func() {
			turn := float32(0)
			if open {
				turn = 90
			}
			chev := ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
			// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.NewAnimated) or animate the element's style with ui.Animate(…) (see docs/ui/migration.md#animation)
			chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
			ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(label)
			ui.Text(fmt.Sprint(r.count)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		})
		// TODO(mygo 1.0): this handler changes h.groupOpen, h.groupOpen[r.group], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		head.OnClick(func() {
			if h.groupOpen == nil {
				h.groupOpen = map[string]bool{}
			}
			h.groupOpen[r.group] = !open
		})
	}).Style(style.Grow(1), style.Padding(4, navEnd, 8, trafficLightX-navPad), style.Gap(2)), &h.list, colors(t).side)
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

func (a *app) hitList() {
	c := ui.Current()
	h := &a.history
	if h.loaded && len(h.hits) == 0 && !h.status.Indexing && !h.pending() {
		a.historyEmpty(L().HistoryNoResults(h.resQuery), L().HistoryNoResultsBody())
		return
	}
	// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
	c.After(30 * time.Second)
	h.list.Key = func(i int) any { return sessionKey(h.hits[i].Session) }
	// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
	fadeEdges(ui.List(&h.list, len(h.hits), func(i int) {
		hit := h.hits[i]
		ui.Column().Children(func() {
			if i > 0 {
				hline().Style(style.Margin(0, navPad))
			}
			a.sessionRow(hit.Session, &hit, 0)
		})
	}).Style(style.Grow(1), style.Padding(8, navEnd, 8, trafficLightX-navPad), style.Gap(2)), &h.list, colors(c.Theme()).side)
}

func (a *app) historyEmpty(title, body string) {
	ui.Column().Style(style.Padding(24, 20), style.Gap(6)).Children(func() {
		ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)))
		ui.Text(body).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
	})
}

// hoverTrashOverlay 把删除按钮浮在卡片底行右侧并带左缘淡化渐变，悬停时不挤压模型名称也不引发文字跳动。
func hoverTrashOverlay(baseBg, rowBg style.Color, tip string) bool {
	clicked := false
	solid := rowBg.Over(baseBg)
	ui.Row().Key("trash-over").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(0), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(20), style.Height(sz(20)), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
			fadeIn(p, r, baseBg, rowBg)
		})
		ui.Box().Style(style.Width(miniBox()), style.Height(sz(20)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(r, solid, 0)
		}).Children(func() {
			// TODO(mygo 1.0): this handler changes clicked, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			iconButtonSized(iconTrash, tip, miniBox(), fsSmall).OnClick(func() {
				clicked = true
			})
		})
	})
	return clicked
}

// sessionRow 是历史列表里的定高三段卡片：顶行图标/标题/时间，中间固定两行最新消息或命中摘要，底行目录/消息数/子会话折叠/模型与思考深度及悬停删除。
func (a *app) sessionRow(s history.Session, hit *history.Hit, depth int) {
	c := ui.Current()
	t, m := c.Theme(), L()
	title := cmp.Or(oneLine(s.Title), s.ID)
	key := sessionKey(s)
	// 嵌套很深时给目录、模型和时间留出可读宽度。
	indent := min(float32(depth)*treeIndent, a.sidebarWidth()/4)
	// 不用 RoleButton 包裹整行，避免 macOS 无障碍树折叠内部的展开子会话与删除按钮。
	// TODO(mygo 1.0): .Margin(indent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Margin(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Key(key).Style(style.Margin(0, 0, 0, indent), style.Padding(8, navPad), style.Gap(8), style.Radius(rControl), style.Align(style.Start)).Label(title)
	rowBg := selectedColor(row, a.history.sel == key)
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	row.Background(rowBg)
	childClicked, trashClicked := false, false
	canWrite := a.request().canWrite()
	row.Children(func() {
		agentTip := agentTitle(s.Agent)
		if tip := sessionModelTip(m, s); tip != "" {
			agentTip += "\n" + tip
		}
		ui.Row().Style(style.Height(sz(20)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			agentIcon(s.Agent, iconSize).Tooltip(agentTip)
		})
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Height(sz(20)), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(title)
				ui.Text(ago(m, s.UpdatedAt)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true)).Tooltip(m.AppDateTime(s.UpdatedAt.Local()))
			})
			sessionPreviewWidget(m, s, hit, nil)
			ui.Row().Style(style.Height(sz(20)), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Align(style.Center)).Children(func() {
					if s.Cwd != "" {
						ui.Text(filepath.Base(shortPath(s.Cwd))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(s.Cwd)
					}
					sessionMessageCount(m, s.Messages)
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if hit == nil && len(s.Children) > 0 {
						open := a.history.childOpen[key]
						label := m.HistoryExpandChildren(len(s.Children))
						if open {
							label = m.HistoryCollapseChildren(len(s.Children))
						}
						btn := ui.Row().Key("kids").Style(style.Height(sz(18)), style.Padding(0, 4), style.Gap(2), style.Radius(rSmall), style.Align(style.Center), style.NoShrink(true)).Role(ui.RoleButton).Label(label).Tooltip(label)
						bg := style.Transparent
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if btn.Hovered() {
							bg = colors(t).wash
						}
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
						btn.Background(btn.AnimateColor("bg", bg, hover))
						btn.Children(func() {
							turn := float32(0)
							if open {
								turn = 90
							}
							chev := ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
							// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
							// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.NewAnimated) or animate the element's style with ui.Animate(…) (see docs/ui/migration.md#animation)
							chev.Rotate(chev.AnimateWith("turn", turn, 150*time.Millisecond, ui.EaseOut))
							ui.Text(fmt.Sprint(len(s.Children))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
						})
						// TODO(mygo 1.0): this handler changes childClicked, a.history.childOpen, a.history.childOpen[key], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						btn.OnClick(func() {
							childClicked = true
							if a.history.childOpen == nil {
								a.history.childOpen = map[string]bool{}
							}
							a.history.childOpen[key] = !open
						})
					}
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if modelLabel := sessionModelLabel(m, s); modelLabel != "" {
						ui.Text(modelLabel).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(sessionModelTip(m, s))
					}
				})
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if canWrite && row.Hovered() && slices.Contains(agent.Known, s.Agent) {
					tip := m.CommonMoveToTrash()
					if history.IsCursorIDEChat(s.Path) {
						tip = m.CommonDelete()
					}
					if hoverTrashOverlay(colors(t).side, rowBg, tip) {
						trashClicked = true
						a.trashListedSession(m, s)
					}
				}
			})
		})
	})
	// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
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
func snippetText(hit history.Hit) ui.Element {
	spans := []ui.Span{{Text: L().HistorySnippetRole(roleName(L(), hit.Role, hit.Agent))}}
	last := 0
	for _, sp := range hit.Spans {
		if sp.Start < last || sp.End > len(hit.Snippet) {
			continue
		}
		spans = append(spans, ui.Span{Text: hit.Snippet[last:sp.Start]}, ui.Span{Text: hit.Snippet[sp.Start:sp.End], Style: style.Of(style.TextColor(style.Palette.Text), style.FontWeight(style.Weight(fwBold)))})
		last = sp.End
	}
	spans = append(spans, ui.Span{Text: hit.Snippet[last:]})
	return ui.Spans(spans)
}

func (a *app) sessionDetail() {
	c := ui.Current()
	t := c.Theme()
	h := &a.history
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if h.sel == "" {
		ui.Column().Style(style.Grow(1), style.Padding(pageGap), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			emptyCard().Style(style.MaxWidth(420), style.Padding(24), style.Gap(12)).Children(func() {
				tile(iconHistory, 48, colors(t).tint, style.Palette.Accent)
				ui.Column().Style(style.Gap(6)).Children(func() {
					titleText(L().HistoryIntroTitle(), fsPage)
					ui.Text(L().HistoryIntroBody()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				})
				if n := h.status.Sessions; n > 0 {
					ui.Text(L().HistoryIndexedCount(n)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
				}
			})
		})
		return
	}
	d := h.detail
	if d == nil {
		return
	}
	a.renderSessionDetail(d, &h.tools, &h.messages, &h.placed, h.hitSeq, h.resQuery, h.detailReq, nil, nil)
}

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// renderSessionDetail 画会话详情的元信息、操作条与消息列表，供全局历史页和工作区历史标签共用。
func (a *app) renderSessionDetail(d *historyDetail, tools *bool, list *ui.ListState, placed *bool, hitSeq int, query string, imageReq uint64, onSwitchTerminal, onResumed func()) {
	c := ui.Current()
	t := c.Theme()
	s := d.Session
	// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Style(style.Background(colors(t).card), style.Padding(12, cardPad), style.Gap(8), style.NoShrink(true)).Children(func() {
		var model, cwd, branch func()
		if label := sessionModelLabel(L(), s); label != "" {
			model = metaMono(nil, label, sessionModelTip(L(), s))
		}
		if s.Cwd != "" {
			cwd = a.cwdLink(s.Cwd)
		}
		if s.Branch != "" {
			branch = metaMono(iconBranch, s.Branch, s.Branch)
		}
		metaRow(meta(agentTitle(s.Agent)), model, cwd, branch, meta(L().AppDateTime(s.UpdatedAt.Local())), meta(L().HistoryMessageCount(s.Messages)), contextMeta(d))
		// 放不下时折行（英文），"显示工具调用"靠右
		ide := history.IsCursorIDEChat(s.Path)
		supported := slices.Contains(agent.Known, s.Agent)
		resumeCmd := resumeCommand(s)
		canWrite := a.request().canWrite()
		ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if d.Terminal != "" {
				pressable(accentButton(L().HistorySwitchToTerminal())).OnClick(func() {
					if w, _ := a.findTerminal(d.Terminal); w != nil {
						if onSwitchTerminal != nil {
							onSwitchTerminal()
						}
						a.openTerminal(w.ID, d.Terminal)
					}
				})
			} else if canWrite && supported && !ide && pressable(accentButton(L().HistoryContinueInPosse())).Tooltip(resumeCmd).Clicked() {
				a.resumeSessionWith(L(), s, onResumed)
			}
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if supported && !ide && resumeCmd != "" && pressable(textButton(L().HistoryCopyResumeCommand())).Tooltip(resumeCmd).Clicked() {
				c.WriteClipboard(resumeCmd)
			}
			pressable(textButton(L().HistoryCopyHandoff())).Tooltip(handoffText(s)).OnClick(func() {
				c.WriteClipboard(handoffText(s))
			})
			label := L().CommonMoveToTrash()
			if ide {
				label = L().CommonDelete()
			}
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if canWrite && supported && pressable(textButton(label)).Clicked() {
				a.askTrashSession(L(), d)
			}
			ui.Row().Style(style.Grow(1), style.Justify(style.End)).Children(func() {
				ui.Checkbox(tools, L().HistoryShowToolCalls())
			})
		})
	})
	hline()
	// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	a.renderTranscript(ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Background(colors(t).card)), d, *tools, list, placed, hitSeq, query, imageReq)
}

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// 历史详情和固定休眠会话预览都把对话铺满主栏，共用同一套消息列表。
func (a *app) renderTranscript(pane ui.Element, d *historyDetail, tools bool, list *ui.ListState, placed *bool, hitSeq int, query string, imageReq uint64) {
	c := ui.Current()
	t := c.Theme()
	s := d.Session
	msgs := d.visible(tools, hitSeq)
	if len(msgs) == 0 {
		pane.Children(func() {
			a.historyEmpty(L().HistoryNoMessages(), L().HistoryNoMessagesBody())
		})
		return
	}
	ns := queryWords(query)
	list.Key = func(i int) any { return [2]any{msgs[i].msg.Seq, msgs[i].tools != nil} }
	if !*placed {
		// 从搜索结果打开时定位到命中的消息，否则从第一句读起
		*placed = true
		list.ScrollTo(0, style.Start)
		for i, it := range msgs {
			if it.tools == nil && it.msg.Seq == hitSeq {
				list.ScrollTo(i, style.Center)
				break
			}
		}
	}
	// TODO(mygo 1.0): .Clip is an attribute now: put s.Overflow(s.Clip) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .Shrink is an attribute now: put s.Shrink(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
	pane.Grow(1).Shrink(1).Clip().Children(func() {
		transcript := ui.List(list, len(msgs), func(i int) {
			it := msgs[i]
			if it.tools != nil {
				expanded := i+1 < len(msgs) && msgs[i+1].tools == nil && msgs[i+1].msg.Seq == it.tools[0].Seq
				if it.msg.Role == "reasoning" {
					a.thinkRun(d, it.tools, expanded)
				} else {
					a.toolRun(d, it.tools, expanded)
				}
				return
			}
			a.messageViewOf(d, s, it.msg, ns, it.msg.Seq == hitSeq, imageReq)
		}).Style(style.Grow(1), style.Padding(cardPad-8, 0, 32, 0), style.Gap(6)) // 第一条消息自身的上内边距为 8，两者合计 cardPad。
		fadeEdges(transcript, list, colors(t).card)
	})
}

// 消息框自身有 12 的内边距，两者相加让文字和会话信息对齐。
const transcriptInset = cardPad - 12

// transcriptWidth 是对话的版心宽度：默认字号下一行四十几个汉字，随 Markdown 字号等比放宽。
func (a *app) transcriptWidth() float32 { return 680 * a.mdSize() / defaultEditorFontSize }

// thinkRun 是折起来的一段思考：点一下展开或收起。不跟着「显示工具调用」开关。
func (a *app) thinkRun(d *historyDetail, run []history.Message, expanded bool) {
	open := d.opened[run[0].Seq]
	row := ui.Row().Key("think").Style(style.Height(sz(26)), style.Margin(0, transcriptInset), style.Padding(0, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center), style.AlignSelf(style.Start)).Role(ui.RoleButton)
	selectedBg(row, false)
	row.Children(func() {
		turn := float32(0)
		if open || expanded {
			turn = 90
		}
		// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
		ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted)).Rotate(turn)
		ui.Text(L().HistoryRoleReasoning()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	})
	// TODO(mygo 1.0): this handler changes d.opened, d.opened[run[0].Seq], d.openedV, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	row.OnClick(func() {
		if d.opened == nil {
			d.opened = map[int]bool{}
		}
		if open {
			delete(d.opened, run[0].Seq)
		} else {
			d.opened[run[0].Seq] = true
		}
		d.openedV++
	})
}

// toolRun 是折起来的一串工具调用：点一下展开或收起。打开子会话的按钮在这一行旁边，不放进可点的折叠条里。
func (a *app) toolRun(d *historyDetail, run []history.Message, expanded bool) {
	open := d.opened[run[0].Seq]
	ui.Row().Key("tools-line").Style(style.Margin(0, transcriptInset), style.Gap(6), style.Align(style.Center), style.AlignSelf(style.Start)).Children(func() {
		row := ui.Row().Key("tools").Style(style.Height(sz(26)), style.Padding(0, 12), style.Gap(6), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleButton)
		selectedBg(row, false)
		row.Children(func() {
			turn := float32(0)
			if open {
				turn = 90
			}
			// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted)).Rotate(turn)
			ui.Text(L().HistoryToolCalls(len(run))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		})
		// TODO(mygo 1.0): this handler changes d.opened, d.opened[run[0].Seq], d.openedV, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		row.OnClick(func() {
			if d.opened == nil {
				d.opened = map[int]bool{}
			}
			if open {
				delete(d.opened, run[0].Seq)
			} else {
				d.opened[run[0].Seq] = true
			}
			d.openedV++
		})
		if !expanded {
			a.subagentButtons(d.Session, run)
		}
	})
}

// subagentButtons 打开这次工具调用派出去的子会话。同一条只出现一次。
func (a *app) subagentButtons(parent history.Session, msgs []history.Message) {
	seen := map[string]bool{}
	for _, m := range msgs {
		if m.ChildPath == "" || seen[m.ChildPath] {
			continue
		}
		seen[m.ChildPath] = true
		child := history.Session{Agent: parent.Agent, ID: m.Child, Path: m.ChildPath}
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(L().HistoryOpenSubagent())).OnClick(func() {
			if w := a.workspace(a.selected); w != nil {
				a.openHistoryTab(w, child, nil, "", true)
			} else {
				a.selectSession(child, -1)
			}
		})
	}
}

func (a *app) messageViewOf(d *historyDetail, s history.Session, m history.Message, ns []string, hit bool, imageReq uint64) {
	c := ui.Current()
	t := c.Theme()
	who := roleName(L(), m.Role, s.Agent)
	whoColor := style.Palette.TextMuted
	if m.Role == "user" {
		whoColor = style.Palette.Accent
	}
	// agent 的回复不装框，直接铺开；命中搜索的那条铺一层琥珀淡底
	box := ui.Column().Style(style.Margin(0, transcriptInset), style.Padding(8, 12), style.Gap(6), style.Radius(rCard))
	switch {
	case hit:
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		box.Background(soft(t, colors(t).honey))
	case m.Role == "user":
		// 自己说的话靠右、强调色淡底，一眼和 agent 的回复分开
		// TODO(mygo 1.0): .MaxWidth is an attribute now: put s.MaxWidth(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .AlignSelf is an attribute now: put s.AlignSelf(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		box.Background(colors(t).tint).AlignSelf(style.End).MaxWidth(a.transcriptWidth() * 0.8)
	}
	box.Children(func() {
		ui.Row().Style(style.Gap(8)).Children(func() {
			ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(whoColor))
			if !m.At.IsZero() {
				ui.Text(L().AppDateTime(m.At.Local())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
			}
		})
		text := strings.TrimSpace(m.Text)
		switch m.Role {
		case "reasoning":
			highlighted(text, ns).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5)).Selectable()
		case "tool":
			highlighted(text, ns).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(8), style.LineHeight(1.5)).Selectable()
			a.subagentButtons(s, []history.Message{m})
		case "assistant":
			// agent 的回复按 Markdown 显示；用户自己打的字原样显示
			ui.Column().Selectable().Children(func() {
				mdView{words: ns, size: a.mdSize(), imgs: a.historyImagesFor(d, s, imageReq)}.page(markdownOf(d, m))
			})
		default:
			// TODO(mygo 1.0): .FontSize(a.mdSize()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			highlighted(text, ns).Style(style.FontSize(a.mdSize()), style.LineHeight(1.55)).Selectable()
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
func highlighted(text string, words []string) ui.Element {
	c := ui.Current()
	marks := markRanges(text, words)
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if len(marks) == 0 {
		return ui.Text(text)
	}
	return ui.Spans(markSpans(text, marks, ui.Span{}, colors(c.Theme()).mark))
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
