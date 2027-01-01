package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/battery"
	"posse/internal/cheatsheet"
	"posse/internal/desk"
	"posse/internal/gitx"
	"posse/internal/host"
	"posse/internal/mobile"
	"posse/internal/procmem"
	"posse/internal/rpc"
	"posse/internal/snippets"
	"posse/internal/store"
	"posse/internal/usage"
)

// mobileHost 把常驻进程的项目、工作区和终端交给手机服务。
type mobileHost struct{ d *Daemon }

var daemonHostBattery = battery.NewReader()

func (h mobileHost) HostBattery() *mobile.HostBattery {
	st := daemonHostBattery.Current()
	if st == nil {
		return nil
	}
	return &mobile.HostBattery{
		Percent:  st.Percent,
		Plugged:  st.Plugged,
		Charging: st.Charging,
	}
}

func (h mobileHost) HostMeta() mobile.HostMeta {
	return buildMobileHostMeta(runtime.GOOS, runtime.GOARCH, Edition, h.d.runtime != "", Version, Commit)
}

func (h mobileHost) HostInfo(ctx context.Context) (mobile.HostInfo, error) {
	d := h.d
	d.mu.Lock()
	total := len(d.terms)
	running := 0
	for _, s := range d.terms {
		if s.Running() {
			running++
		}
	}
	started := d.started
	d.mu.Unlock()

	info := mobile.HostInfo{
		Version:          Version,
		Commit:           Commit,
		Build:            Build,
		Platform:         runtime.GOOS,
		Arch:             runtime.GOARCH,
		Edition:          Edition,
		Managed:          Edition == "headless" && d.runtime != "",
		Pid:              os.Getpid(),
		Home:             d.cfg.Home,
		Terminals:        total,
		RunningTerminals: running,
		DaemonMemoryKB:   int64(procmem.Footprint(os.Getpid()) >> 10),
		Battery:          h.HostBattery(),
	}
	if !started.IsZero() {
		info.StartedAt = started.UnixMilli()
	}
	actx, acancel := context.WithTimeout(ctx, 5*time.Second)
	st, err := d.queryAutostartStatus(actx)
	acancel()
	if err != nil {
		info.AutostartError = err.Error()
	} else {
		info.Autostart = &st
	}
	return info, nil
}

func (h mobileHost) HostMemory(ctx context.Context, expanded []string) (rpc.DaemonMemoryResult, error) {
	return h.d.queryDaemonMemory(ctx, expanded)
}

func (h mobileHost) SetHostAutostart(ctx context.Context, enabled bool) (rpc.AutostartStatus, error) {
	return h.d.applyAutostartSet(ctx, enabled)
}

func (h mobileHost) ListRemoteHosts(context.Context) ([]mobile.RemoteHostSummary, error) {
	return h.d.listRemoteHosts()
}

func (h mobileHost) StartRemotePair(ownerKey, deviceID, hostID string) (*mobile.RemotePairStream, error) {
	return h.d.startRemotePair(ownerKey, deviceID, hostID)
}

func (h mobileHost) AttachRemotePair(jobID, ownerKey string) (*mobile.RemotePairStream, error) {
	return h.d.attachRemotePair(jobID, ownerKey)
}

func (h mobileHost) ReplyRemoteAuth(jobID, ownerKey, promptID string, accepted bool, answer string) error {
	return h.d.replyRemoteAuth(jobID, ownerKey, promptID, accepted, answer)
}

func (h mobileHost) CancelRemotePair(jobID, ownerKey string) error {
	return h.d.cancelRemotePair(jobID, ownerKey)
}

func (h mobileHost) EnsureChat(ctx context.Context, name string) (string, error) {
	loc, err := h.d.ensureChatWorkspace(ctx, "", false, name)
	if err != nil {
		return "", err
	}
	return loc.WorkspaceID, nil
}

func (h mobileHost) TerminalCheatsheet(ctx context.Context, terminalID, agentName string) (cheatsheet.TerminalInfo, error) {
	return h.d.terminalCheatsheetInfo(ctx, terminalID, agentName)
}

func (h mobileHost) SnippetsRev() int64 {
	return h.d.snippetsRevision()
}

func (h mobileHost) SnippetsList(locale string) snippets.ListResult {
	return h.d.snippetsListData(locale)
}

func (h mobileHost) SnippetsSave(locale, id, title, text string, pinned bool) (snippets.MutateResult, error) {
	return h.d.snippetsSaveData(locale, id, title, text, pinned)
}

func (h mobileHost) SnippetsDelete(locale, id string) (snippets.MutateResult, error) {
	return h.d.snippetsDeleteData(locale, id)
}

func (h mobileHost) SnippetsReorder(locale string, ids []string, pinnedIDs []string, hasPinned bool) (snippets.MutateResult, error) {
	return h.d.snippetsReorderData(locale, ids, pinnedIDs, hasPinned)
}

func buildMobileHostMeta(goos, goarch, edition string, managed bool, version, commit string) mobile.HostMeta {
	isManaged := edition == "headless" && managed
	features := rpc.RemoteFeatures(goos, edition)
	caps := make([]string, 0, 8)
	if slices.Contains(features, "desk.v1") {
		caps = append(caps, "desk")
	}
	if slices.Contains(features, "memory.v1") {
		caps = append(caps, "memory")
	}
	if slices.Contains(features, "models.v1") {
		caps = append(caps, "models")
	}
	if slices.Contains(features, "terminal.pin.v1") {
		caps = append(caps, "pin")
	}
	caps = append(caps, "rename")
	if slices.Contains(features, "terminal.restart.v1") {
		caps = append(caps, "restart")
	}
	if slices.Contains(features, "autostart.v1") {
		caps = append(caps, "autostart")
	}
	if isManaged && slices.Contains(features, "autostart.write.v1") {
		caps = append(caps, "autostartWrite")
	}
	caps = append(caps, "chatQueue", "chatExtras")
	return mobile.HostMeta{
		Platform:     goos,
		Arch:         goarch,
		Edition:      edition,
		Managed:      isManaged,
		Version:      version,
		Commit:       commit,
		Capabilities: caps,
	}
}

// startMobile 打开手机服务；已经配对过手机时立刻监听。端口可用 POSSE_MOBILE_PORT 改（端到端测试用，免得和日常的冲突），
// 开发包不设时用 devMobilePort。
// newMobile 读手机配置，还不监听：交接过来时端口还在旧进程手里。
func (d *Daemon) newMobile() {
	port := mobile.DefaultPort
	if runningDevBundle() {
		port = devMobilePort
	}
	if v, err := strconv.Atoi(os.Getenv("POSSE_MOBILE_PORT")); err == nil {
		port = v
	}
	m, err := mobile.New(d.cfg.Home, mobileHost{d}, port)
	if err != nil {
		log.Printf("mobile: %v", err)
		return
	}
	m.SetQUIC(mobile.QUICOptions{
		Relay:            d.deskRelay,
		ListenOut:        desk.ListenPhysical,
		Tailscale:        daemonTSProvider{d},
		DesktopCert:      d.directCert(),
		AllowDesktopPeer: d.directAllowPeer,
		HasDesktopPeers:  d.directHasPeers,
		OnDesktopConn:    d.serveDesktopQUIC,
	})
	d.mobile = m
}

func (d *Daemon) startMobile() {
	d.startTailscale()
	if d.mobile != nil {
		if err := d.mobile.Start(); err != nil {
			log.Printf("%v", err)
		}
	}
	d.mobileReady.Store(true)
}

func (h mobileHost) State() mobile.State {
	d := h.d
	var st mobile.State
	ps, err := d.store.Projects()
	if err != nil {
		return st
	}
	projectPath := map[string]string{}
	for _, p := range ps {
		st.Projects = append(st.Projects, mobile.Project{ID: p.ID, Name: p.Name, Path: p.Path, SingleRepo: p.SingleRepo})
		projectPath[p.ID] = filepath.Clean(p.Path)
	}
	ws, err := d.store.Workspaces("")
	if err != nil {
		return st
	}
	byWS := d.sessionsByWorkspace()
	lost := d.lostByWorkspace()
	var termIDs []string
	for _, ss := range byWS {
		for _, s := range ss {
			if s.Running() {
				termIDs = append(termIDs, s.ID)
			}
		}
	}
	for _, ts := range lost {
		for _, t := range ts {
			termIDs = append(termIDs, t.ID)
		}
	}
	workerTitles, workerCoords, workerTasks, _ := d.store.WorkerTaskMeta(termIDs)
	var schedByTask map[string]string
	if len(workerTasks) > 0 {
		taskIDs := make([]string, 0, len(workerTasks))
		for _, tid := range workerTasks {
			if tid != "" {
				taskIDs = append(taskIDs, tid)
			}
		}
		if len(taskIDs) > 0 {
			schedByTask, _ = d.store.ScheduleIDsByTasks(taskIDs)
		}
	}
	discMeta := d.discussionTerminals()
	larkIDs := d.larkTerminalIDs()
	// 和桌面侧栏一样：有进行中的任务、又阻塞在 posse task wait 上或停着，是在等派出去的任务
	coordinating := map[string]bool{}
	if ts, err := d.store.Tasks(store.TaskFilter{Running: true}); err == nil {
		for _, t := range ts {
			if t.Coordinator != "" {
				coordinating[t.Coordinator] = true
			}
		}
	}
	chatDir := resolveChatLocation(d.cfg.Home, ws).Path
	for _, w := range ws {
		// 数据库里的分支只在建工作区时记一次，main 工作区切分支后就过时了；和界面一样以 HEAD 为准
		// 多仓库的 worktree 工作区根目录不是仓库（HeadRef 会往上找到别的仓库），分支用记下的那个
		var head string
		var detached bool
		if len(w.Repos) == 0 {
			head, detached = gitx.HeadRef(w.Path)
		}
		if head != "" {
			w.Branch = head
		}
		mw := mobile.Workspace{
			ID: w.ID, ProjectID: w.ProjectID, Name: w.Name, Path: w.Path, Kind: w.Kind, Branch: w.Branch, CreatedAt: w.CreatedAt,
			Chat: w.Kind == "main" && chatDir != "" && samePath(w.Path, chatDir),
		}
		if p, ok := projectPath[w.ProjectID]; ok && w.Kind == "folder" && filepath.Clean(w.Path) != p {
			mw.Attached = true
			if !detached {
				mw.Shown = head
			}
		}
		seen := make(map[string]bool, len(byWS[w.ID]))
		for _, s := range byWS[w.ID] {
			// 手机上只显示还在运行的终端：退出的终端没有输出可看，订阅会立刻结束
			if !s.Running() {
				continue
			}
			seen[s.ID] = true
			v := s.snapshotView()
			a := v.state
			title := mobileTerminalTitle(v, workerTitles[s.ID])
			term := mobile.Terminal{
				ID: s.ID, Title: title, CustomName: v.name, Agent: v.agent,
				Running: true, CreatedAt: s.CreatedAt, LastOutput: s.LastOutput(),
				Tasks:        coordinating[s.ID] && (d.waitingTasks(s.ID) || (v.agent != "" && a.Status == agent.StatusIdle)),
				Pinned:       v.pinned,
				Lark:         larkIDs[s.ID],
				Coordinator:  workerCoords[s.ID],
				TaskID:       workerTasks[s.ID],
				TaskTitle:    workerTitles[s.ID],
				DiscussionID: discMeta[s.ID].DiscussionID,
				BotID:        s.BotID,
				ScheduleID:   schedByTask[workerTasks[s.ID]],
			}
			// 与桌面 terminalInfoWithMeta 对齐：仅在终端仍运行 agent 时透出状态与会话 ID，
			// 避免 agent 退出回普通 shell 后继续暴露上一轮的残留 SessionID。
			if v.agent != "" {
				term.Status = a.Status
				term.StatusAt = a.At
				term.Message = a.Message
				term.SessionID = a.SessionID
				term.TranscriptPath = a.TranscriptPath
				term.ToolName = a.ToolName
				term.ToolInput = a.ToolInput
				term.Prompt = a.Prompt
				term.Unread = a.Status == agent.StatusIdle && v.unread
				term.BackgroundWait = a.Status == agent.StatusIdle && a.BackgroundWait
			}
			mw.Terminals = append(mw.Terminals, term)
		}
		// 还没恢复或已固定休眠的终端也列出来，按 ID 去重；lost 点开时拉起，parked 须经 terminal.resume 显式唤醒。
		for _, t := range lost[w.ID] {
			if seen[t.ID] {
				continue
			}
			seen[t.ID] = true
			title := cmp.Or(t.Title, t.SessionTitle, workerTitles[t.ID], lostFallback(t), t.Agent, "shell")
			mw.Terminals = append(mw.Terminals, mobile.Terminal{
				ID: t.ID, Title: title, CustomName: t.Title, Agent: t.Agent, SessionID: t.SessionID, CreatedAt: t.CreatedAt,
				Lost: t.State == "lost", Pinned: t.Pinned, Parked: t.State == "parked", Lark: larkIDs[t.ID],
				Coordinator: workerCoords[t.ID], TaskID: workerTasks[t.ID], DiscussionID: discMeta[t.ID].DiscussionID,
			})
		}
		if len(lost[w.ID]) > 0 {
			slices.SortStableFunc(mw.Terminals, func(a, b mobile.Terminal) int { return a.CreatedAt.Compare(b.CreatedAt) })
		}
		st.Workspaces = append(st.Workspaces, mw)
	}
	return st
}

// mobileTerminalTitle 算出手机上显示的终端标签名：用户改的名优先，其次会话标题、任务标题，
// agent 退出回 shell 后保留退出前的名称而不突然退回 "shell"。入参 v 已在同一临界区内采集，不出现跨代际撕裂。
func mobileTerminalTitle(v sessionView, workerTitle string) string {
	if v.name != "" {
		return v.name
	}
	if v.agent != "" {
		switch {
		case v.state.Title != "":
			return v.state.Title
		case workerTitle != "":
			return workerTitle
		}
		if v.agent == "grok" {
			if v.confirmedTitle != "" {
				return v.confirmedTitle
			}
			return "grok"
		}
		return v.confirmedTitle
	}
	if v.exitedSessionTitle != "" {
		return v.exitedSessionTitle
	}
	if workerTitle != "" {
		return workerTitle
	}
	if v.exitedTitle != "" {
		return v.exitedTitle
	}
	return v.ptyTitle
}

// mobileTerminal 包装宿主的终端句柄，使手机端真实键入/发消息时自动同步清除关联定时运行的未读红点。
type mobileTerminal struct {
	host.Terminal
	d *Daemon
	s *session
}

func (m mobileTerminal) pauseQueueBeforeInterrupt(data []byte) {
	if isTerminalQueryReply(data) || m.s == nil {
		return
	}
	if intr, _ := classifyTerminalUserInput(data); intr && !m.s.chatQueue.isInFlight() {
		m.s.chatQueue.pauseIfNonEmpty("stopped", "")
	}
}

func (m mobileTerminal) Send(data []byte) error {
	m.pauseQueueBeforeInterrupt(data)
	before := m.Terminal.LastInput()
	err := m.Terminal.Send(data)
	if err == nil && !m.Terminal.LastInput().Equal(before) && !isTerminalQueryReply(data) {
		m.d.noteTerminalUserInput(m.s, data)
		m.d.noteScheduleWorkerInput(m.s, false)
	}
	return err
}

func (m mobileTerminal) SendContext(ctx context.Context, data []byte) error {
	m.pauseQueueBeforeInterrupt(data)
	before := m.Terminal.LastInput()
	err := m.Terminal.SendContext(ctx, data)
	if err == nil && !m.Terminal.LastInput().Equal(before) && !isTerminalQueryReply(data) {
		m.d.noteTerminalUserInput(m.s, data)
		m.d.noteScheduleWorkerInput(m.s, false)
	}
	return err
}

func (h mobileHost) wrapTerminal(s *session) host.Terminal {
	if s == nil {
		return nil
	}
	return mobileTerminal{Terminal: s.Terminal, d: h.d, s: s}
}

// Terminal 只给托管着的终端：手机的会话流每 500ms 按会话 ID 找一次终端，经 d.session 会把还没恢复的拉起来。
func (h mobileHost) Terminal(id string) host.Terminal {
	return h.wrapTerminal(h.d.liveSession(id))
}

func (h mobileHost) TerminalAgent(id string) string {
	return h.d.liveTerminalAgent(h.d.liveSession(id))
}

func (h mobileHost) TerminalSessionID(id string) string {
	s := h.d.liveSession(id)
	if s == nil || !s.Running() {
		return ""
	}
	switch s.agentName() {
	case "":
		return ""
	case "antigravity":
		// PTY 的输入交给前台进程。在它持有唯一会话锁时才允许对话写入。
		return h.d.antigravityPresenceSessionID(s.Foreground())
	}
	return s.Agent().SessionID
}

// SessionTerminal 和从 State 里按会话 ID 找选到同一个：按工作区的顺序、工作区里按终端开的先后，
// 只看还在运行的。只查一次工作区列表，不读各工作区的 HEAD、不查任务。
func (h mobileHost) SessionTerminal(agentName, sessionID string) host.Terminal {
	ws, err := h.d.store.Workspaces("")
	if err != nil {
		return nil
	}
	byWS := h.d.sessionsByWorkspace()
	for _, w := range ws {
		for _, s := range byWS[w.ID] {
			if s.Running() && s.Agent().SessionID == sessionID && (agentName == "" || s.agentName() == agentName) {
				return h.wrapTerminal(s)
			}
		}
	}
	return nil
}

func (h mobileHost) Restore(id string) host.Terminal {
	s, err := h.d.session(id)
	if err != nil {
		log.Printf("mobile: restore %s: %v", id, err)
		return nil
	}
	return h.wrapTerminal(s)
}

func (h mobileHost) View(id string) func() {
	if s := h.d.liveSession(id); s != nil {
		h.d.markScheduleRunReadByWorker(id)
		stop := s.view()
		var once sync.Once
		return func() {
			once.Do(func() {
				stop()
				h.d.markScheduleRunReadByWorker(id)
			})
		}
	}
	return func() {}
}

func (h mobileHost) CreateTerminal(workspaceID, agentName string, model agent.Model, prompt, command string) (string, error) {
	w, err := h.d.workspace(workspaceID)
	if err != nil {
		return "", err
	}
	var s *session
	if agentName != "" {
		s, err = h.d.startUserAgent(w, agentName, model, prompt, 0, 0)
	} else {
		s, err = h.d.startTerminal(w, agent.ShellArgv(command), "", 0, 0)
	}
	if err != nil {
		return "", err
	}
	return s.ID, nil
}

func (h mobileHost) AgentModels(ctx context.Context, agentName string, refresh bool) agent.ModelList {
	return h.d.fetchAgentModels(ctx, agent.NormalizeName(agentName), refresh)
}

func (h mobileHost) CloseTerminal(id string) error {
	_, err := h.d.closeTerminalRPC(context.Background(), id, 2*time.Second, false)
	return err
}

func (h mobileHost) ParkTerminal(id string) error {
	_, err := h.d.closeTerminalRPC(context.Background(), id, 2*time.Second, true)
	return err
}

func (h mobileHost) ResumeTerminal(id string) error {
	_, err := h.d.resumeParkedTerminal(h.d.daemonCtx(), id, 0, 0)
	return err
}

func (h mobileHost) PinTerminal(id string, pinned, ifNotParked bool) error {
	_, err := h.d.pinTerminal(context.Background(), id, pinned, ifNotParked)
	return err
}

func (h mobileHost) RenameTerminal(id, name string) error {
	_, err := h.d.renameTerminal(context.Background(), id, name)
	return err
}

func (h mobileHost) RestartTerminal(ctx context.Context, id string) error {
	_, err := h.d.restartTerminal(ctx, id, 0, 0, 2*time.Second)
	return err
}

func (h mobileHost) Agents() []string {
	if got := h.d.enabledAgents(); got != nil {
		return got
	}
	return agent.SortByOrder(h.d.cfg.Home, agent.FallbackAgents())
}

func (h mobileHost) Usage() any {
	if st := h.d.usageStatus(); st != nil {
		return st
	}
	return usageStatus{Usages: []usage.Usage{}}
}

func (h mobileHost) RecordGit(r mobile.GitRecord) {
	rec := gitTraceRecord{Source: "mobile", Device: r.Device, Dir: r.Dir, Args: r.Args, Start: r.Start,
		TookMs: r.Took.Milliseconds(), Err: r.Err}
	if r.Err != "" {
		rec.Code = 1
	}
	if w, err := h.d.store.Workspace(r.WorkspaceID); err == nil {
		rec.Project = w.ProjectID
	}
	if h.d.gitTrace != nil {
		h.d.gitTrace.add(rec)
	}
}

func (h mobileHost) RefreshUsage(ctx context.Context, params json.RawMessage) (any, error) {
	return h.d.usageRefresh(ctx, params)
}

func (h mobileHost) History(ctx context.Context, method string, params json.RawMessage) (any, error) {
	d := h.d
	switch method {
	case "history.list":
		return d.historyList(ctx, params)
	case "history.search":
		return d.historySearch(ctx, params)
	case "history.resume":
		res, err := d.historyResume(ctx, params)
		if err != nil {
			return nil, err
		}
		r := res.(historyResumeResult)
		w, err := d.workspace(r.WorkspaceID)
		if err != nil {
			return nil, err
		}
		return mobile.ResumeResult{Terminal: r.ID, Worktree: w.ProjectID + "::" + w.ID, AlreadyOpen: r.AlreadyOpen}, nil
	}
	return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown method %s", method)
}

type mobilePairParams struct {
	Rotate      bool   `json:"rotate"`
	Address     string `json:"address"`
	Dedicated   bool   `json:"dedicated"`
	IncludeQuic bool   `json:"includeQuic"`
}

func (d *Daemon) mobilePair(ctx context.Context, raw json.RawMessage) (any, error) {
	var p mobilePairParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.IncludeQuic && !p.Dedicated {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", mobile.ErrInvalidPairOptions)
	}
	if !d.mobileReady.Load() {
		return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is still starting mobile service; retry shortly")
	}
	if d.mobile == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "mobile service unavailable, see daemon log")
	}
	info, err := d.mobile.PairWithOptions(ctx, mobile.PairOptions{
		Rotate:      p.Rotate,
		Address:     p.Address,
		Dedicated:   p.Dedicated,
		IncludeQuic: p.IncludeQuic,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if errors.Is(err, mobile.ErrInvalidPairOptions) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	return info, nil
}

func (d *Daemon) mobileDevices(ctx context.Context, _ json.RawMessage) (any, error) {
	if d.mobile == nil {
		return []mobile.Device{}, nil
	}
	out := d.mobile.Devices()
	if out == nil {
		out = []mobile.Device{}
	}
	return out, nil
}

type mobileRmParams struct {
	Device string `json:"device"`
}

func (d *Daemon) mobileRm(ctx context.Context, raw json.RawMessage) (any, error) {
	var p mobileRmParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if !d.mobileReady.Load() {
		return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is still starting mobile service; retry shortly")
	}
	if d.mobile == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "device %q not found", p.Device)
	}
	found, err := d.mobile.RemoveDevice(p.Device)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	if !found {
		return nil, rpc.Errorf(rpc.CodeNotFound, "device %q not found", p.Device)
	}
	return map[string]any{"removed": p.Device}, nil
}
