package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/mobile"
	"posse/internal/remote"
	"posse/internal/rpc"
)

const (
	maxConcurrentRemotePairs = 2
	remotePairDetachGrace    = 20 * time.Second
	remotePairAuthTimeout    = 20 * time.Second
	remotePairStageTimeout   = 45 * time.Second
	remotePairTotalTimeout   = 3 * time.Minute
	remotePairRestartRetry   = 250 * time.Millisecond
	remotePairRestartWindow  = 8 * time.Second
	remotePairStatusTimeout  = 2 * time.Second
	remotePairCloseWait      = 3 * time.Second
	remotePairEventBuf       = 32
)

type remotePairConnector func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error)

type remotePairManager struct {
	mu      sync.Mutex
	closed  bool
	jobs    map[string]*remotePairJob
	byHost  map[string]*remotePairJob
	wg      sync.WaitGroup
	connect remotePairConnector // nil 时默认使用 remote.Connect，测试可注入

	detachGrace   time.Duration
	authTimeout   time.Duration
	stageTimeout  time.Duration
	totalTimeout  time.Duration
	restartRetry  time.Duration
	restartWindow time.Duration
}

type authAnswer struct {
	accepted bool
	answer   string
}

type pendingAuthPrompt struct {
	id    string
	kind  string
	text  string
	reply chan authAnswer
}

type remotePairSub struct {
	gen    uint64
	ch     chan mobile.RemotePairEvent
	closed bool
}

func (s *remotePairSub) pushLocked(ev mobile.RemotePairEvent) {
	if s == nil || s.closed {
		return
	}
	select {
	case s.ch <- ev:
	default:
		// 队列满时仅丢弃非关键进度帧；终态与认证提示通过腾出最旧一帧确保入队。
		if ev.Type == "stage" {
			return
		}
		select {
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (s *remotePairSub) closeLocked() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	close(s.ch)
}

type remotePairJob struct {
	mgr      *remotePairManager
	id       string
	ownerKey string
	deviceID string
	host     remote.Host

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu           sync.Mutex
	stage        string
	progress     float64
	activePrompt *pendingAuthPrompt
	listenerGen  uint64
	sub          *remotePairSub
	detachTimer  *time.Timer
	retainTimer  *time.Timer
	canceled     bool
	shutdown     bool
	finished     bool
	terminal     *mobile.RemotePairEvent // 单消费者短期保留，直到手机流确认写成功（AckTerminal）或宽限期到期才清零并摘除
}

func newPairID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func (m *remotePairManager) grace() time.Duration {
	if m.detachGrace > 0 {
		return m.detachGrace
	}
	return remotePairDetachGrace
}

func (m *remotePairManager) authWatchdogTimeout() time.Duration {
	if m.authTimeout > 0 {
		return m.authTimeout
	}
	return remotePairAuthTimeout
}

func (m *remotePairManager) stageWatchdogTimeout() time.Duration {
	if m.stageTimeout > 0 {
		return m.stageTimeout
	}
	return remotePairStageTimeout
}

func (m *remotePairManager) jobTotalTimeout() time.Duration {
	if m.totalTimeout > 0 {
		return m.totalTimeout
	}
	return remotePairTotalTimeout
}

func (m *remotePairManager) retryInterval() time.Duration {
	if m.restartRetry > 0 {
		return m.restartRetry
	}
	return remotePairRestartRetry
}

func (m *remotePairManager) retryWindow() time.Duration {
	if m.restartWindow > 0 {
		return m.restartWindow
	}
	return remotePairRestartWindow
}

// listRemoteHosts 只读加载主 Mac hosts.json、按本机 ui.json 的 hostOrder 排序并附带经 ConnHash 校验的远端公钥映射。
func (d *Daemon) listRemoteHosts() ([]mobile.RemoteHostSummary, error) {
	hosts, err := remote.Load(d.cfg.Home)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return []mobile.RemoteHostSummary{}, nil
	}
	order := loadUIHostOrder(d.cfg.Home)
	if len(order) > 0 {
		rank := make(map[string]int, len(order))
		for i, id := range order {
			rank[id] = i
		}
		slices.SortStableFunc(hosts, func(a, b remote.Host) int {
			ra, oka := rank[a.ID]
			rb, okb := rank[b.ID]
			switch {
			case oka && okb:
				return ra - rb
			case oka:
				return -1
			case okb:
				return 1
			default:
				return 0
			}
		})
	}
	keys := remote.LoadMobileKeys(d.cfg.Home, hosts)
	out := make([]mobile.RemoteHostSummary, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, mobile.RemoteHostSummary{
			ID:              h.ID,
			Name:            h.Name,
			Target:          h.Target,
			User:            h.User,
			Port:            h.Port,
			Icon:            h.Icon,
			Avatar:          h.Avatar,
			RemotePublicKey: keys[h.ID],
		})
	}
	return out, nil
}

func loadUIHostOrder(home string) []string {
	b, err := os.ReadFile(filepath.Join(home, "ui.json"))
	if err != nil {
		return nil
	}
	var st struct {
		HostOrder []string `json:"hostOrder"`
	}
	if json.Unmarshal(b, &st) != nil {
		return nil
	}
	return st.HostOrder
}

func (d *Daemon) startRemotePair(ownerKey, deviceID, hostID string) (*mobile.RemotePairStream, error) {
	h, err := remote.Find(d.cfg.Home, hostID)
	if err != nil || h.ID != hostID {
		return nil, mobile.ErrorfRemote("not_found", "remote host not found")
	}

	m := &d.remotePairs
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	if m.jobs == nil {
		m.jobs = map[string]*remotePairJob{}
		m.byHost = map[string]*remotePairJob{}
	}
	if existing := m.byHost[h.ID]; existing != nil {
		m.mu.Unlock()
		return nil, mobile.ErrorfRemote("busy", "another pairing for this host is already in progress")
	}
	activeRunning := 0
	for _, j := range m.byHost {
		if j != nil {
			activeRunning++
		}
	}
	if activeRunning >= maxConcurrentRemotePairs {
		m.mu.Unlock()
		return nil, mobile.ErrorfRemote("busy", "too many remote pairing operations in progress; retry shortly")
	}

	ctx, cancel := context.WithTimeout(context.Background(), m.jobTotalTimeout())
	sub := &remotePairSub{
		gen: 1,
		ch:  make(chan mobile.RemotePairEvent, remotePairEventBuf),
	}
	job := &remotePairJob{
		mgr:         m,
		id:          newPairID("rp_"),
		ownerKey:    ownerKey,
		deviceID:    deviceID,
		host:        h,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		stage:       string(remote.StageAuth),
		listenerGen: 1,
		sub:         sub,
	}
	// 在启动作业 goroutine 前把 started 排入首帧，保证任何实时事件都不会超车。
	sub.pushLocked(mobile.RemotePairEvent{
		Type:     "started",
		JobID:    job.id,
		HostID:   h.ID,
		HostName: h.Name,
	})
	m.jobs[job.id] = job
	m.byHost[h.ID] = job
	m.wg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.wg.Done()
		d.runRemotePairJob(job)
	}()

	gen := uint64(1)
	return &mobile.RemotePairStream{
		JobID:       job.id,
		Events:      sub.ch,
		Done:        job.done,
		AckTerminal: func() { job.ackTerminal(gen) },
		Detach:      func() { job.detach(gen) },
	}, nil
}

func (d *Daemon) attachRemotePair(jobID, ownerKey string) (*mobile.RemotePairStream, error) {
	m := &d.remotePairs
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	job := m.jobs[jobID]
	m.mu.Unlock()
	if job == nil || job.ownerKey != ownerKey {
		return nil, mobile.ErrorfRemote("not_found", "remote pairing job not found")
	}

	job.mu.Lock()
	if job.shutdown {
		job.mu.Unlock()
		return nil, mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	if job.canceled || (job.finished && job.terminal == nil) {
		job.mu.Unlock()
		return nil, mobile.ErrorfRemote("not_found", "remote pairing job not found")
	}
	if job.detachTimer != nil {
		job.detachTimer.Stop()
		job.detachTimer = nil
	}
	// 已产出的终态在被新流成功写出（AckTerminal）前继续保留，并刷新宽限期防止刚接回即过期。
	if job.finished && job.terminal != nil {
		if job.retainTimer != nil {
			job.retainTimer.Stop()
		}
		job.retainTimer = time.AfterFunc(m.grace(), func() { job.expireTerminal() })
	}
	if job.sub != nil {
		job.sub.closeLocked()
	}
	job.listenerGen++
	gen := job.listenerGen
	sub := &remotePairSub{
		gen: gen,
		ch:  make(chan mobile.RemotePairEvent, remotePairEventBuf),
	}
	// 在持锁状态下原子排入快照帧（started 严格居首，若存在活跃提示附带 promptId 便于手机端保留输入），再挂入 job.sub。
	var activePID string
	if !job.finished && job.activePrompt != nil {
		activePID = job.activePrompt.id
	}
	sub.pushLocked(mobile.RemotePairEvent{
		Type:     "started",
		JobID:    job.id,
		HostID:   job.host.ID,
		HostName: job.host.Name,
		PromptID: activePID,
	})
	if job.finished {
		sub.pushLocked(*job.terminal)
	} else {
		if job.stage != "" {
			sub.pushLocked(mobile.RemotePairEvent{
				Type:     "stage",
				JobID:    job.id,
				Stage:    job.stage,
				Progress: job.progress,
			})
		}
		if job.activePrompt != nil {
			sub.pushLocked(mobile.RemotePairEvent{
				Type:     "prompt",
				JobID:    job.id,
				PromptID: job.activePrompt.id,
				Kind:     job.activePrompt.kind,
				Text:     job.activePrompt.text,
			})
		}
	}
	job.sub = sub
	job.mu.Unlock()

	return &mobile.RemotePairStream{
		JobID:       job.id,
		Events:      sub.ch,
		Done:        job.done,
		AckTerminal: func() { job.ackTerminal(gen) },
		Detach:      func() { job.detach(gen) },
	}, nil
}

func (d *Daemon) replyRemoteAuth(jobID, ownerKey, promptID string, accepted bool, answer string) error {
	m := &d.remotePairs
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	job := m.jobs[jobID]
	m.mu.Unlock()
	if job == nil || job.ownerKey != ownerKey {
		return mobile.ErrorfRemote("not_found", "remote pairing job not found")
	}

	job.mu.Lock()
	if job.shutdown {
		job.mu.Unlock()
		return mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	p := job.activePrompt
	if p == nil || p.id != promptID {
		job.mu.Unlock()
		return mobile.ErrorfRemote("conflict", "authentication prompt is no longer active")
	}
	if p.kind == "notify" {
		// 硬件安全密钥触摸通知不接受客户端代答，必须等待 SSH 自身结束并触发 promptDismiss。
		job.mu.Unlock()
		return mobile.ErrorfRemote("conflict", "authentication prompt does not accept input")
	}
	// 一次性消费，防止重复提交
	job.activePrompt = nil
	job.mu.Unlock()

	select {
	case p.reply <- authAnswer{accepted: accepted, answer: answer}:
		return nil
	default:
		return mobile.ErrorfRemote("conflict", "authentication prompt is no longer active")
	}
}

func (d *Daemon) cancelRemotePair(jobID, ownerKey string) error {
	m := &d.remotePairs
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	job := m.jobs[jobID]
	m.mu.Unlock()
	if job == nil || job.ownerKey != ownerKey {
		return mobile.ErrorfRemote("not_found", "remote pairing job not found")
	}
	job.mu.Lock()
	if job.shutdown {
		job.mu.Unlock()
		return mobile.ErrorfRemote("restarting", "daemon is shutting down")
	}
	if job.detachTimer != nil {
		job.detachTimer.Stop()
		job.detachTimer = nil
	}
	if job.retainTimer != nil {
		job.retainTimer.Stop()
		job.retainTimer = nil
	}
	job.canceled = true
	job.terminal = nil
	alreadyFinished := job.finished
	if alreadyFinished && job.sub != nil {
		job.sub.closeLocked()
		job.sub = nil
	}
	job.mu.Unlock()
	if alreadyFinished {
		m.removeJob(job)
		return nil
	}
	job.cancel()
	return nil
}

// Close 在 daemon 退出/交接时冻结全部远程配对作业、通知活跃流 restarting 并同步等待 SSH 进程组回收。
func (m *remotePairManager) Close() {
	m.mu.Lock()
	m.closed = true
	jobs := make([]*remotePairJob, 0, len(m.jobs))
	for _, j := range m.jobs {
		jobs = append(jobs, j)
	}
	m.mu.Unlock()

	for _, j := range jobs {
		j.mu.Lock()
		if j.detachTimer != nil {
			j.detachTimer.Stop()
			j.detachTimer = nil
		}
		if j.retainTimer != nil {
			j.retainTimer.Stop()
			j.retainTimer = nil
		}
		j.shutdown = true
		j.terminal = nil
		alreadyFinished := j.finished
		if !alreadyFinished && j.sub != nil {
			j.sub.pushLocked(mobile.RemotePairEvent{
				Type:    "error",
				JobID:   j.id,
				Code:    "restarting",
				Message: "daemon is shutting down",
			})
			j.sub.closeLocked()
			j.sub = nil
		} else if j.sub != nil {
			j.sub.closeLocked()
			j.sub = nil
		}
		j.mu.Unlock()
		if alreadyFinished {
			m.removeJob(j)
		}
		j.cancel()
	}

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(remotePairCloseWait):
		log.Printf("mobile remote pair: timed out waiting for SSH cleanup on shutdown")
	}
}

func (m *remotePairManager) releaseHostSlot(job *remotePairJob) {
	m.mu.Lock()
	if m.byHost[job.host.ID] == job {
		delete(m.byHost, job.host.ID)
	}
	m.mu.Unlock()
}

func (m *remotePairManager) removeJob(job *remotePairJob) {
	m.mu.Lock()
	if m.byHost[job.host.ID] == job {
		delete(m.byHost, job.host.ID)
	}
	if m.jobs[job.id] == job {
		delete(m.jobs, job.id)
	}
	m.mu.Unlock()
}

func (j *remotePairJob) isCanceled() bool {
	j.mu.Lock()
	c := j.canceled || j.shutdown
	j.mu.Unlock()
	return c
}

func (j *remotePairJob) ackTerminal(_ uint64) {
	j.mu.Lock()
	if j.terminal == nil {
		j.mu.Unlock()
		return
	}
	j.terminal = nil
	if j.retainTimer != nil {
		j.retainTimer.Stop()
		j.retainTimer = nil
	}
	j.mu.Unlock()
	j.mgr.removeJob(j)
}

func (j *remotePairJob) expireTerminal() {
	j.mu.Lock()
	j.terminal = nil
	j.retainTimer = nil
	if j.sub != nil {
		j.sub.closeLocked()
		j.sub = nil
	}
	j.mu.Unlock()
	j.mgr.removeJob(j)
}

func (j *remotePairJob) detach(gen uint64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.listenerGen != gen {
		return
	}
	if j.sub != nil && j.sub.gen == gen {
		j.sub.closeLocked()
		j.sub = nil
	}
	if j.finished || j.canceled || j.shutdown {
		return
	}
	if j.detachTimer != nil {
		j.detachTimer.Stop()
	}
	grace := j.mgr.grace()
	j.detachTimer = time.AfterFunc(grace, func() {
		j.onDetachTimeout(gen)
	})
}

func (j *remotePairJob) onDetachTimeout(gen uint64) {
	j.mu.Lock()
	// 严格核对代次：若定时器触发同时已有新流接回，绝不误杀新连接。
	if j.listenerGen != gen || j.sub != nil || j.finished || j.canceled || j.shutdown {
		j.mu.Unlock()
		return
	}
	j.canceled = true
	j.detachTimer = nil
	j.mu.Unlock()
	j.cancel()
}

func (j *remotePairJob) emit(ev mobile.RemotePairEvent) {
	j.mu.Lock()
	if j.finished || j.canceled || j.shutdown {
		j.mu.Unlock()
		return
	}
	if ev.Type == "stage" {
		j.stage = ev.Stage
		j.progress = ev.Progress
	}
	j.sub.pushLocked(ev)
	j.mu.Unlock()
}

func (j *remotePairJob) finish(ev mobile.RemotePairEvent) {
	j.mgr.releaseHostSlot(j)

	j.mu.Lock()
	if j.finished {
		j.mu.Unlock()
		return
	}
	if j.detachTimer != nil {
		j.detachTimer.Stop()
		j.detachTimer = nil
	}
	j.finished = true
	j.activePrompt = nil

	if j.shutdown {
		j.terminal = nil
		if j.sub != nil {
			j.sub.closeLocked()
			j.sub = nil
		}
		j.mu.Unlock()
		j.mgr.removeJob(j)
		close(j.done)
		return
	}
	if j.canceled {
		// 取消与完成竞态时以取消为准，绝不发布已签发凭据，并立即清理作业索引。
		ev = mobile.RemotePairEvent{
			Type:    "error",
			JobID:   j.id,
			Code:    "canceled",
			Message: "remote pairing cancelled",
		}
		j.terminal = nil
		if j.sub != nil {
			j.sub.pushLocked(ev)
			j.sub.closeLocked()
			j.sub = nil
		}
		j.mu.Unlock()
		j.mgr.removeJob(j)
		close(j.done)
		return
	}

	// 无论当前是否有监听者，先暂存终态并启动回收定时器；仅在流泵确认写流成功（AckTerminal）或到期后才清除。
	cp := ev
	j.terminal = &cp
	grace := j.mgr.grace()
	j.retainTimer = time.AfterFunc(grace, func() {
		j.expireTerminal()
	})
	if j.sub != nil {
		j.sub.pushLocked(ev)
	}
	j.mu.Unlock()
	close(j.done)
}

func (d *Daemon) runRemotePairJob(job *remotePairJob) {
	defer job.cancel()
	m := &d.remotePairs
	connect := m.connect
	if connect == nil {
		connect = remote.Connect
	}

	// 分阶段看门狗：认证无交互 20 秒超时，进入探测/启动/握手/签发等非交互阶段受 45 秒时限约束，整项作业受 3 分钟总时限约束。
	connCtx, connCancel := context.WithCancel(job.ctx)
	defer connCancel()
	var watchTimeoutKind atomic.Int32 // 1=auth_timeout, 2=stage_timeout
	var watchMu sync.Mutex
	var watchTimer *time.Timer
	stopWatch := func() {
		watchMu.Lock()
		if watchTimer != nil {
			watchTimer.Stop()
			watchTimer = nil
		}
		watchMu.Unlock()
	}
	armWatch := func(dur time.Duration, kind int32) {
		watchMu.Lock()
		if watchTimer != nil {
			watchTimer.Stop()
		}
		watchTimer = time.AfterFunc(dur, func() {
			watchTimeoutKind.CompareAndSwap(0, kind)
			connCancel()
		})
		watchMu.Unlock()
	}
	armWatch(m.authWatchdogTimeout(), 1)
	defer stopWatch()

	opts := remote.Options{
		Start:              true,
		AutoInstall:        false,
		DisableAutoUpgrade: true,
		LocalHome:          d.cfg.Home,
		Required:           []string{"rpc.v1"},
		Env:                remote.DaemonSSHEnv(connCtx),
		Progress: func(stage remote.Stage, pct float64) {
			if stage != remote.StageAuth {
				armWatch(m.stageWatchdogTimeout(), 2)
			}
			job.emit(mobile.RemotePairEvent{
				Type:     "stage",
				JobID:    job.id,
				Stage:    string(stage),
				Progress: pct,
			})
		},
		Prompt: func(pctx context.Context, p remote.Prompt) (string, error) {
			// 等待用户输入或硬件触摸期间暂停非交互看门狗（仍受作业 3 分钟总时限保护）。
			stopWatch()
			kind := "secret"
			if p.Notify {
				kind = "notify"
			} else if p.Confirm {
				kind = "confirm"
			}
			pid := newPairID("pr_")
			prompt := &pendingAuthPrompt{
				id:    pid,
				kind:  kind,
				text:  p.Text,
				reply: make(chan authAnswer, 1),
			}
			job.mu.Lock()
			if job.canceled || job.shutdown || job.finished {
				job.mu.Unlock()
				return "", context.Canceled
			}
			job.activePrompt = prompt
			job.sub.pushLocked(mobile.RemotePairEvent{
				Type:     "prompt",
				JobID:    job.id,
				PromptID: pid,
				Kind:     kind,
				Text:     p.Text,
			})
			job.mu.Unlock()

			defer func() {
				job.mu.Lock()
				if job.activePrompt == prompt {
					job.activePrompt = nil
				}
				if !job.canceled && !job.shutdown && !job.finished {
					job.sub.pushLocked(mobile.RemotePairEvent{
						Type:     "promptDismiss",
						JobID:    job.id,
						PromptID: pid,
					})
				}
				job.mu.Unlock()
				if connCtx.Err() == nil && !job.isCanceled() {
					armWatch(m.stageWatchdogTimeout(), 2)
				}
			}()

			if p.Notify {
				<-pctx.Done()
				return "", pctx.Err()
			}
			select {
			case ans := <-prompt.reply:
				if !ans.accepted {
					return "", errors.New("SSH authentication cancelled")
				}
				if p.Confirm {
					return "yes", nil
				}
				return ans.answer, nil
			case <-pctx.Done():
				return "", pctx.Err()
			}
		},
	}

	sess, err := connect(connCtx, job.host, opts)
	if err != nil {
		stopWatch()
		code, msg := classifyRemotePairError(err, watchTimeoutKind.Load(), job.isCanceled(), job.ctx.Err())
		// 审计日志仅记录本地分类码与阶段，不写入原始 SSH stderr 或外部报错原文，杜绝凭据或私密参数进日志。
		log.Printf("mobile remote pair: device=%s host=%s stage=ssh status=failed code=%s", job.deviceID, job.host.ID, code)
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    code,
			Message: msg,
		})
		return
	}
	defer sess.Close()

	info := sess.CurrentInfo()
	armWatch(m.stageWatchdogTimeout(), 2)
	job.emit(mobile.RemotePairEvent{
		Type:  "stage",
		JobID: job.id,
		Stage: "pairing",
	})

	supportsQuicPair := slices.Contains(info.Features, "mobile.pair.quic.v1")
	pairReq := map[string]any{"rotate": false}
	if supportsQuicPair {
		pairReq = map[string]any{"dedicated": true, "includeQuic": true}
	}

	pairInfo, err := callRemoteMobilePair(connCtx, sess.Socket, pairReq, m.retryInterval(), m.retryWindow())
	if err != nil {
		stopWatch()
		sess.Close()
		code, msg := classifyRemotePairError(err, watchTimeoutKind.Load(), job.isCanceled(), job.ctx.Err())
		log.Printf("mobile remote pair: device=%s host=%s remoteInstance=%s stage=pair status=failed code=%s", job.deviceID, job.host.ID, info.InstanceID, code)
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    code,
			Message: msg,
		})
		return
	}

	// 只读白名单查询远端外网通道摘要；tailscale.status 结构体绝不包含 AuthURL，杜绝凭据透传。
	var relaySt struct {
		Configured bool   `json:"configured"`
		State      string `json:"state"`
	}
	if connCtx.Err() == nil && !job.isCanceled() {
		rctx, rcancel := context.WithTimeout(connCtx, remotePairStatusTimeout)
		_ = rpc.Call(rctx, sess.Socket, "relay.status", nil, &relaySt)
		rcancel()
	}

	var tsSt struct {
		Enabled bool   `json:"enabled"`
		State   string `json:"state"`
		IP      string `json:"ip"`
	}
	if connCtx.Err() == nil && !job.isCanceled() {
		tctx, tcancel := context.WithTimeout(connCtx, remotePairStatusTimeout)
		_ = rpc.Call(tctx, sess.Socket, "tailscale.status", nil, &tsSt)
		tcancel()
	}

	// 拿到结果立刻释放 SSH 隧道，绝不长期挂着 SSH master。
	stopWatch()
	sess.Close()

	// 取消优先于完成：若期间收到取消或关停，绝不落盘公钥也绝不发布凭据。
	if job.isCanceled() || job.ctx.Err() != nil {
		code, msg := classifyRemotePairError(job.ctx.Err(), watchTimeoutKind.Load(), job.isCanceled(), job.ctx.Err())
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    code,
			Message: msg,
		})
		return
	}

	pubKey, reason := validateRemotePairInfo(pairInfo)
	if reason != "" {
		log.Printf("mobile remote pair: device=%s host=%s remoteInstance=%s status=invalid_response reason=%s", job.deviceID, job.host.ID, info.InstanceID, reason)
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    "failed",
			Message: "remote host returned an invalid pairing response",
		})
		return
	}

	// 交付前再次核对主 Mac hosts.json 中该主机仍存在且连接指纹一致，防止作业期间改址把旧机凭据挂到新目标下。
	curHost, findErr := remote.Find(d.cfg.Home, job.host.ID)
	if findErr != nil || curHost.ID != job.host.ID || !curHost.SameConnection(job.host) {
		log.Printf("mobile remote pair: device=%s host=%s status=conflict reason=host_changed", job.deviceID, job.host.ID)
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    "conflict",
			Message: "remote host configuration changed; refresh and retry",
		})
		return
	}

	if err := remote.SaveMobileKeyContext(job.ctx, d.cfg.Home, job.host, pubKey); err != nil {
		if errors.Is(err, remote.ErrMobileKeyHostChanged) {
			log.Printf("mobile remote pair: device=%s host=%s status=conflict reason=host_changed_during_save", job.deviceID, job.host.ID)
			job.finish(mobile.RemotePairEvent{
				Type:    "error",
				JobID:   job.id,
				Code:    "conflict",
				Message: "remote host configuration changed; refresh and retry",
			})
			return
		}
		log.Printf("mobile remote pair: save host mobile key %s: %v", job.host.ID, err)
	}
	// 锁超时或其他非变更错误跳过落盘时，仍在发布凭据前做一次最终主机指纹复核，杜绝持锁期间改址交付旧凭据。
	if curHost, findErr := remote.Find(d.cfg.Home, job.host.ID); findErr != nil || curHost.ID != job.host.ID || !curHost.SameConnection(job.host) {
		log.Printf("mobile remote pair: device=%s host=%s status=conflict reason=host_changed_final", job.deviceID, job.host.ID)
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    "conflict",
			Message: "remote host configuration changed; refresh and retry",
		})
		return
	}
	if job.isCanceled() || job.ctx.Err() != nil {
		job.finish(mobile.RemotePairEvent{
			Type:    "error",
			JobID:   job.id,
			Code:    "canceled",
			Message: "remote pairing cancelled",
		})
		return
	}

	log.Printf("mobile remote pair: device=%s host=%s remoteInstance=%s legacy=%v status=ok", job.deviceID, job.host.ID, info.InstanceID, !supportsQuicPair)
	job.finish(mobile.RemotePairEvent{
		Type:            "paired",
		JobID:           job.id,
		HostID:          job.host.ID,
		HostName:        job.host.Name,
		RemotePublicKey: pubKey,
		PairCode:        strings.TrimSpace(pairInfo.Code),
		Endpoint:        strings.TrimSpace(pairInfo.Endpoint),
		Endpoints:       pairInfo.Endpoints,
		Quic:            pairInfo.Quic,
		QuicError:       pairInfo.QuicError,
		RelayError:      pairInfo.RelayError,
		LegacyPair:      !supportsQuicPair,
		Platform:        info.Platform,
		Arch:            info.Arch,
		Edition:         info.Edition,
		Managed:         info.Managed,
		Version:         info.Version,
		TailscaleState:  tsSt.State,
		TailscaleIP:     tsSt.IP,
		RelayConfigured: relaySt.Configured,
		RelayState:      relaySt.State,
	})
}

func validateRemotePairInfo(info mobile.PairInfo) (pubKey string, reason string) {
	code := strings.TrimSpace(info.Code)
	if code == "" {
		return "", "empty_code"
	}
	codePub := remote.PublicKeyFromOfferCode(code)
	if !remote.ValidMobilePublicKey(codePub) {
		return "", "invalid_code_pubkey"
	}
	topPub := strings.TrimSpace(info.PublicKey)
	if topPub != "" {
		if !remote.ValidMobilePublicKey(topPub) {
			return "", "invalid_top_pubkey"
		}
		if topPub != codePub {
			return "", "pubkey_mismatch"
		}
	}
	ep := strings.TrimSpace(info.Endpoint)
	if ep == "" {
		return "", "empty_endpoint"
	}
	if ep == mobile.RelayPlaceholderEndpoint {
		hasTS := info.Quic != nil && strings.TrimSpace(info.Quic.TSHost) != ""
		hasRelay := info.Quic != nil && strings.TrimSpace(info.Quic.Relay) != "" && len(info.Quic.RelayToken) > 0
		if !hasTS && !hasRelay {
			return "", "missing_route"
		}
	}
	return codePub, ""
}

func callRemoteMobilePair(ctx context.Context, socket string, params map[string]any, interval, window time.Duration) (mobile.PairInfo, error) {
	deadline := time.Now().Add(window)
	callCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		var out mobile.PairInfo
		err := rpc.Call(callCtx, socket, "mobile.pair", params, &out)
		if err == nil {
			return out, nil
		}
		var re *rpc.Error
		if errors.As(err, &re) {
			if re.Code == rpc.CodeRestarting {
				if time.Until(deadline) <= interval {
					return mobile.PairInfo{}, err
				}
				timer := time.NewTimer(interval)
				select {
				case <-callCtx.Done():
					timer.Stop()
					if ctx.Err() != nil {
						return mobile.PairInfo{}, ctx.Err()
					}
					return mobile.PairInfo{}, err
				case <-timer.C:
					continue
				}
			}
			if re.Code == rpc.CodeUnknown {
				return mobile.PairInfo{}, rpc.Errorf(rpc.CodeUnknown, "remote Posse version is too old for mobile pairing; update it first")
			}
		}
		return mobile.PairInfo{}, err
	}
}

func classifyRemotePairError(err error, watchTimeoutKind int32, canceled bool, jobCtxErr error) (code, msg string) {
	if canceled {
		return "canceled", "remote pairing cancelled"
	}
	if watchTimeoutKind == 1 {
		return "auth_timeout", "SSH authentication timed out on the host Mac; unlock the Mac or its SSH key agent and retry"
	}
	if watchTimeoutKind == 2 || errors.Is(jobCtxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return "timeout", "remote pairing timed out; check network or SSH connection and retry"
	}
	if errors.Is(jobCtxErr, context.Canceled) || errors.Is(err, context.Canceled) {
		return "canceled", "remote pairing cancelled"
	}
	var missing *remote.RemoteNotInstalledError
	if errors.As(err, &missing) {
		return "not_installed", "Posse is not installed on this remote host; connect once from the host Mac to install it"
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case rpc.CodeRestarting:
			return "restarting", "daemon is still starting mobile service; retry shortly"
		case rpc.CodeUnknown:
			return "unsupported", "remote Posse version is too old for mobile pairing; update it first"
		default:
			if known := knownRemotePairRPCMessage(re.Message); known != "" {
				return re.Code, known
			}
			return "failed", "remote host failed to create a mobile pairing code"
		}
	}
	if err != nil {
		lower := strings.ToLower(err.Error())
		switch {
		case strings.Contains(lower, "ssh authentication cancelled"):
			return "canceled", "remote pairing cancelled"
		case strings.Contains(lower, "host key verification failed") || strings.Contains(lower, "remote host identification has changed"):
			return "host_key", "SSH host key verification failed"
		case strings.Contains(lower, "permission denied"):
			return "auth_failed", "SSH authentication failed on the remote host"
		case strings.Contains(lower, "remote daemon is not running"):
			return "start_failed", "remote Posse daemon could not be started"
		case strings.Contains(lower, "remote posse discovery unavailable"):
			return "unsupported", "remote Posse version is too old for mobile pairing; update it first"
		}
	}
	return "failed", "failed to connect to the remote host over SSH"
}

func knownRemotePairRPCMessage(msg string) string {
	switch msg {
	case "daemon is still starting mobile service; retry shortly",
		"too many recent pairing attempts; wait a moment and try again",
		"too many pairing requests in progress; retry shortly",
		"pairing ticket expired before delivery; retry",
		"mobile service is shutting down",
		"remote Posse version is too old for mobile pairing; update it first":
		return msg
	default:
		return ""
	}
}
