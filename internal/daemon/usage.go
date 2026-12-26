package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/netproxy"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/internal/term"
	"posse/internal/usage"
)

// 套餐用量：agent 运行时顺带更新；Codex 在启动和打开用量详情时也主动查询。
//   - Claude：posse statusline 经 usage.report 报上 statusLine 的输入；Stop 时和 statusLine 上报时（至少隔 claudeCacheEvery）
//     看一眼 Claude 自己的缓存（~/.claude.json）：看 /usage 只更新缓存、不触发 Stop，之后 statusLine 会跑
//   - Codex：Stop、PostToolUse 时读会话文件末尾的 rate_limits；启动、Stop 和打开详情时
//     直接查 ChatGPT 的额度及重置卡，至少隔 codexAskEvery
//   - Grok：标题变化时增量读 1.x 的日志；用 cursor.com 账号登录的 2.x 在启动和标题变化时向 Cursor 查一次，
//     至少隔 grokCloudEvery
//   - Antigravity：检测到 agy 时和回合完成后用 agy /usage 查询，至少隔 antigravityEvery
//   - 界面点刷新（usage.refresh）时各家都马上取一次，不管间隔
//   - 设置页整个关掉（usage.json 的 off）后以上都不做，读数也不给界面和手机；
//     设置里关掉的 agent（agents.json 的 disabled）同样不读不查、不给读数，重新打开时像启动时一样取一次
const (
	grokCloudEvery   = 5 * time.Minute
	claudeCacheEvery = 5 * time.Second
	codexAskEvery    = time.Minute
	grokEvery        = 3 * time.Second
	codexEvery       = 5 * time.Second
	antigravityEvery = 5 * time.Minute
)

type antigravityAuthSnap struct {
	exists  bool
	path    string
	mod     time.Time
	size    int64
	account string
}

func sameAntigravityAuthSnap(a, b antigravityAuthSnap) bool {
	return a.exists == b.exists &&
		a.path == b.path &&
		a.mod.Equal(b.mod) &&
		a.size == b.size &&
		strings.EqualFold(a.account, b.account)
}

type usageState struct {
	store *usage.Store // 测试里为空
	grok  *usage.GrokLog
	http  *http.Client

	mu                      sync.Mutex
	grokAt                  time.Time
	codexAt                 map[string]time.Time // 按会话文件
	claudeMod               time.Time            // 上次读 Claude 缓存时文件的修改时间
	claudeAt                time.Time            // statusLine 上报时上次看缓存的时间
	claudeAccount           string
	claudePlan              string
	grokCloudAt             time.Time
	grokCloudBusy           bool
	codexAskAt              time.Time
	codexPending            chan struct{}
	codexError              string
	antigravityAt           time.Time
	antigravityPending      chan struct{}
	antigravityAuthCached   bool
	antigravityAuthSnap     antigravityAuthSnap
	antigravityLiveAccount  string              // agy 实际认证生效的邮箱（优先于未更新的本地旧凭据文件）
	antigravityLiveAt       time.Time           // 确认运行态账号的时间戳
	antigravityLiveFileSnap antigravityAuthSnap // 确认运行态账号时本地凭据文件的快照
	disabled                []string            // 上次给界面读数时关掉的 agent，用来认出重新打开的
}

// usageStatus 随 daemon.status 给界面。
type usageStatus struct {
	Usages             []usage.Usage `json:"usages"`
	Off                bool          `json:"off"`
	GrokCloudOff       bool          `json:"cursorOff"` // 键名沿用合并前的 cursorOff
	CodexOff           bool          `json:"codexOff"`
	CodexError         string        `json:"codexError,omitempty"`
	CodexReading       bool          `json:"codexReading,omitempty"`
	AntigravityReading bool          `json:"antigravityReading,omitempty"`
}

func (d *Daemon) openUsage() {
	d.usage.store = usage.Open(d.cfg.Home)
	d.usage.grok = usage.NewGrokLog(usage.GrokLogPath())
	d.usage.http = &http.Client{Timeout: 15 * time.Second, Transport: netproxy.Transport()}
	d.usage.codexAt = map[string]time.Time{}
	go d.usageStart()
}

// usageStart 读取本地记录并补查 Codex、Grok 在线额度，常驻进程启动和设置里重新打开时各做一次。
func (d *Daemon) usageStart() {
	if !d.usageOn() {
		return
	}
	d.claudeCacheUsage()
	d.codexLatest()
	d.syncAntigravityAccount(false)
	go d.codexAsk(context.Background(), false)
	go d.antigravityAsk(context.Background(), false)
	d.grokUsage(true)
	// Grok 2.x 本地没有用量，不查就要等到下次用 Grok 才有
	d.grokCloudUsage(false)
}

// readAntigravityAuthSnap 读取 agy 本地 OAuth 凭据快照，按路径、修改时间与大小缓存以减少重复读盘。
// 返回值幂等，不依赖一次性 changed 标志，避免并发调用消费掉文件变更信号。
func (d *Daemon) readAntigravityAuthSnap() antigravityAuthSnap {
	home := d.agentDataHome()
	path := usage.AntigravityAuthPath(home)
	if path == "" {
		return antigravityAuthSnap{}
	}
	fi, err := os.Stat(path)
	if err != nil {
		snap := antigravityAuthSnap{path: path}
		d.usage.mu.Lock()
		d.usage.antigravityAuthCached = true
		d.usage.antigravityAuthSnap = snap
		d.usage.mu.Unlock()
		return snap
	}
	d.usage.mu.Lock()
	if d.usage.antigravityAuthCached && d.usage.antigravityAuthSnap.exists &&
		d.usage.antigravityAuthSnap.path == path &&
		d.usage.antigravityAuthSnap.mod.Equal(fi.ModTime()) &&
		d.usage.antigravityAuthSnap.size == fi.Size() {
		snap := d.usage.antigravityAuthSnap
		d.usage.mu.Unlock()
		return snap
	}
	d.usage.mu.Unlock()

	account := usage.AntigravityAccount(home)
	snap := antigravityAuthSnap{
		exists:  true,
		path:    path,
		mod:     fi.ModTime(),
		size:    fi.Size(),
		account: account,
	}
	d.usage.mu.Lock()
	d.usage.antigravityAuthCached = true
	d.usage.antigravityAuthSnap = snap
	d.usage.mu.Unlock()
	return snap
}

// recordAntigravityLiveAccount 记录 agy 实际查询日志确认的当前生效账号及其基准文件快照。
func (d *Daemon) recordAntigravityLiveAccount(account string, at time.Time, fileSnap antigravityAuthSnap) {
	account = strings.TrimSpace(account)
	if account == "" {
		return
	}
	d.usage.mu.Lock()
	d.usage.antigravityLiveAccount = account
	d.usage.antigravityLiveAt = at
	d.usage.antigravityLiveFileSnap = fileSnap
	d.usage.mu.Unlock()
}

// activeAntigravityAccount 返回当前应生效的 Antigravity 账号：
// 若本地 OAuth 凭据文件在确认运行态账号之后被新建或改写（包括切回旧文件原账号、先删后建），
// 立即以最新文件为准并清空过期运行态缓存；否则优先采用 agy 实际认证确认的运行态账号，
// 冷启动阶段也避免用修改时间早于最近读数的陈旧凭据文件覆盖 usage.json 中已确认的真实账号。
func (d *Daemon) activeAntigravityAccount() string {
	snap := d.readAntigravityAuthSnap()
	d.usage.mu.Lock()
	live := d.usage.antigravityLiveAccount
	liveAt := d.usage.antigravityLiveAt
	liveFileSnap := d.usage.antigravityLiveFileSnap
	if live != "" && snap.exists && snap.account != "" {
		fileUpdatedSinceLive := !sameAntigravityAuthSnap(snap, liveFileSnap) || snap.mod.After(liveAt)
		if fileUpdatedSinceLive {
			d.usage.antigravityLiveAccount = ""
			d.usage.antigravityLiveAt = time.Time{}
			d.usage.antigravityLiveFileSnap = antigravityAuthSnap{}
			d.usage.mu.Unlock()
			return snap.account
		}
	}
	d.usage.mu.Unlock()
	if live != "" {
		return live
	}
	if snap.exists && snap.account != "" && d.usage.store != nil {
		if storedAccount, updatedAt := d.usage.store.AccountMeta("antigravity"); storedAccount != "" &&
			!strings.EqualFold(storedAccount, snap.account) && updatedAt > 0 && snap.mod.UnixMilli() <= updatedAt {
			return storedAccount
		}
	}
	return snap.account
}

// syncAntigravityAccount 同步 Antigravity 当前活跃账号；若检测到切号且允许刷新，立即触发一次强制查询。
func (d *Daemon) syncAntigravityAccount(triggerRefresh bool) string {
	if !d.usageAgentOn("antigravity") {
		return ""
	}
	account := d.activeAntigravityAccount()
	if account == "" {
		return ""
	}
	if d.usage.store.SyncAntigravityAccount(account) && triggerRefresh {
		go d.antigravityAsk(context.Background(), true)
	}
	return account
}

func (d *Daemon) antigravityAsk(ctx context.Context, force bool) {
	d.antigravityAskInner(ctx, force, true)
}

func (d *Daemon) antigravityAskInner(ctx context.Context, force, allowResync bool) {
	if !d.usageAgentOn("antigravity") || ctx.Err() != nil {
		return
	}
	d.agents.mu.Lock()
	path := d.agents.path
	d.agents.mu.Unlock()
	if path == "" {
		path = os.Getenv("PATH")
	}
	executable := agent.LookPathAfter(agent.Command["antigravity"], path, agent.ShimDir(d.cfg.Home))
	if executable == "" {
		return
	}
	s := &d.usage
	s.mu.Lock()
	done := s.antigravityPending
	if done == nil {
		if !force && time.Since(s.antigravityAt) < antigravityEvery {
			s.mu.Unlock()
			return
		}
		done = make(chan struct{})
		s.antigravityAt, s.antigravityPending = time.Now(), done
		go func() {
			startSnap := d.readAntigravityAuthSnap()
			baseAccount := d.activeAntigravityAccount()
			fileSwitched := func() bool {
				cur := d.readAntigravityAuthSnap()
				return !sameAntigravityAuthSnap(cur, startSnap) && cur.exists && cur.account != ""
			}
			// 放宽至 30s 与 codex/grok 一致，避免网络波动时 12s 刚到就被 SIGKILL。
			queryCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			env := term.Environ(nil)
			u, usageLogAccount, err := usage.FetchAntigravityAccount(queryCtx, executable, env, time.Now())
			cancel()
			resolvedAccount := baseAccount
			if !fileSwitched() && usageLogAccount != "" {
				resolvedAccount = usageLogAccount
				d.recordAntigravityLiveAccount(usageLogAccount, time.Now(), startSnap)
			}
			if err != nil {
				log.Printf("antigravity usage: %v", err)
				if d.usageAgentOn("antigravity") && !fileSwitched() && usageLogAccount != "" {
					s.store.SyncAntigravityAccount(usageLogAccount)
				}
			} else if d.usageAgentOn("antigravity") && !fileSwitched() {
				u.Account = cmp.Or(u.Account, resolvedAccount)
				if u.Account != "" {
					resolvedAccount = u.Account
				}
				u.UpdatedAt = time.Now().UnixMilli()
				s.store.Update(u)
			}
			creditsSwitched := false
			if d.usageAgentOn("antigravity") && !fileSwitched() {
				creditsCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				credits, credAccount, err := usage.FetchAntigravityCreditsAccount(creditsCtx, executable, env, time.Now())
				cancel()
				if err != nil {
					log.Printf("antigravity credits: %v", err)
				} else if d.usageAgentOn("antigravity") && !fileSwitched() {
					// 仅当同轮 /usage 与 /credits 均从日志明确识别出不同账号时，才判定中途发生钥匙串切号。
					if usageLogAccount != "" && credAccount != "" && !strings.EqualFold(usageLogAccount, credAccount) {
						d.recordAntigravityLiveAccount(credAccount, time.Now(), startSnap)
						creditsSwitched = true
					} else {
						targetAccount := cmp.Or(credAccount, resolvedAccount)
						if credAccount != "" {
							d.recordAntigravityLiveAccount(credAccount, time.Now(), startSnap)
							if usageLogAccount == "" {
								s.store.SyncAntigravityAccount(credAccount)
							}
						}
						s.store.UpdateAntigravityCreditsFor(targetAccount, credits)
					}
				}
			}
			resync := allowResync && (fileSwitched() || creditsSwitched)
			s.mu.Lock()
			s.antigravityPending = nil
			close(done)
			s.mu.Unlock()
			// 查询过程中如果用户再次切号，最多立即补查一次，避免停留在空白占位或出现自激循环。
			if resync && d.usageAgentOn("antigravity") {
				d.syncAntigravityAccount(false)
				go d.antigravityAskInner(context.Background(), true, false)
			}
		}()
	}
	s.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// usageOn 是要不要读取套餐用量：测试里没有 store，用户也可以在设置里整个关掉。
func (d *Daemon) usageOn() bool {
	return d.usage.store != nil && !d.usage.store.Off()
}

// usageAgentOn 是要不要读取 name 的用量：设置里关掉的 agent 不读不查。
func (d *Daemon) usageAgentOn(name string) bool {
	return d.usageOn() && !slices.Contains(agent.Disabled(d.cfg.Home), name)
}

func (d *Daemon) usageStatus() *usageStatus { return d.usageSnapshot(true) }

func (d *Daemon) usageSnapshot(refresh bool) *usageStatus {
	if d.usage.store == nil {
		return nil
	}
	if d.usage.store.Off() {
		return &usageStatus{Usages: []usage.Usage{}, Off: true, GrokCloudOff: d.usage.store.GrokCloudOff(), CodexOff: d.usage.store.CodexOff()}
	}
	off := agent.Disabled(d.cfg.Home)
	if refresh {
		d.usage.mu.Lock()
		reopened := slices.ContainsFunc(d.usage.disabled, func(n string) bool { return !slices.Contains(off, n) })
		d.usage.disabled = off
		if reopened {
			// 关着时什么都没读，Claude 缓存的修改时间要重新比
			d.usage.claudeMod = time.Time{}
		}
		d.usage.mu.Unlock()
		if reopened {
			go d.usageStart()
		}
	}
	d.syncAntigravityAccount(refresh)
	d.usage.mu.Lock()
	codexError, codexReading := d.usage.codexError, d.usage.codexPending != nil
	antigravityReading := d.usage.antigravityPending != nil
	d.usage.mu.Unlock()
	installed := d.installedAgents()
	if slices.Contains(off, "codex") || d.usage.store.CodexOff() || (installed != nil && !slices.Contains(installed, "codex")) {
		codexError, codexReading = "", false
	}
	if slices.Contains(off, "antigravity") || (installed != nil && !slices.Contains(installed, "antigravity")) {
		antigravityReading = false
	}
	list := slices.DeleteFunc(d.usage.store.List(time.Now()), func(u usage.Usage) bool { return slices.Contains(off, u.Agent) })
	sortUsagesByOrder(list, loadUIUsageOrder(d.cfg.Home))
	return &usageStatus{Usages: list, GrokCloudOff: d.usage.store.GrokCloudOff(), CodexOff: d.usage.store.CodexOff(), CodexError: codexError, CodexReading: codexReading, AntigravityReading: antigravityReading}
}

// loadUIUsageOrder 只读加载本机 ui.json 里桌面端拖动保存的 usageOrder，供手机端与 CLI 同步套餐展示顺序。
func loadUIUsageOrder(home string) []string {
	if home == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(home, "ui.json"))
	if err != nil {
		return nil
	}
	var st struct {
		UsageOrder []string `json:"usageOrder"`
	}
	if json.Unmarshal(b, &st) != nil {
		return nil
	}
	return st.UsageOrder
}

// sortUsagesByOrder 按桌面端保存的顺序稳定排列各家用量，未列出的新 agent 保持原有顺序排在后面。
func sortUsagesByOrder(list []usage.Usage, order []string) {
	if len(order) == 0 || len(list) < 2 {
		return
	}
	rank := func(ag string) int {
		if i := slices.Index(order, ag); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(list, func(a, b usage.Usage) int { return rank(a.Agent) - rank(b.Agent) })
}

// usageHook 在 hook 事件之后看要不要更新用量；都在后台做，不拖慢 hook。
func (d *Daemon) usageHook(agentName, event string, payload json.RawMessage) {
	if !d.usageAgentOn(agentName) {
		return
	}
	switch {
	case agentName == "claude" && event == "Stop":
		go d.claudeCacheUsage()
	case agentName == "codex" && (event == "Stop" || event == "PostToolUse"):
		var p struct {
			TranscriptPath string `json:"transcript_path"`
		}
		json.Unmarshal(payload, &p)
		if event == "Stop" {
			go d.codexAsk(context.Background(), false)
		}
		if p.TranscriptPath == "" {
			return
		}
		d.usage.mu.Lock()
		due := event == "Stop" || time.Since(d.usage.codexAt[p.TranscriptPath]) >= codexEvery
		if due {
			// 超过间隔的项和没有一样，顺手删掉：每个 Codex 会话文件留一项，常驻进程不重启就一直攒着
			for path, at := range d.usage.codexAt {
				if time.Since(at) >= codexEvery {
					delete(d.usage.codexAt, path)
				}
			}
			d.usage.codexAt[p.TranscriptPath] = time.Now()
		}
		d.usage.mu.Unlock()
		if due {
			go func() {
				// token_count 和 hook 几乎同时写，稍等一下再读
				time.Sleep(500 * time.Millisecond)
				if u, ok := usage.CodexRollout(p.TranscriptPath); ok {
					u.Account = usage.CodexAccount(usage.CodexHome())
					d.usage.store.Update(u)
				}
			}()
		}
	}
}

// claudeCacheUsage 读 Claude 自己缓存的用量，文件没改过就不读（它有几百 KB）。
func (d *Daemon) claudeCacheUsage() {
	if !d.usageAgentOn("claude") {
		return
	}
	path := usage.ClaudeConfigPath()
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	d.usage.mu.Lock()
	same := fi.ModTime().Equal(d.usage.claudeMod)
	d.usage.claudeMod = fi.ModTime()
	d.usage.mu.Unlock()
	if same {
		return
	}
	if u, ok := usage.ClaudeCache(path); ok {
		d.usage.mu.Lock()
		d.usage.claudeAccount, d.usage.claudePlan = u.Account, u.Plan
		d.usage.mu.Unlock()
		d.usage.store.Update(u)
	} else {
		account, plan := usage.ClaudeAccountInfo(path)
		d.usage.mu.Lock()
		d.usage.claudeAccount, d.usage.claudePlan = account, plan
		d.usage.mu.Unlock()
	}
}

func (d *Daemon) claudeAccountInfo() (account, plan string) {
	path := usage.ClaudeConfigPath()
	fi, err := os.Stat(path)
	if err != nil {
		return "", ""
	}
	d.usage.mu.Lock()
	if fi.ModTime().Equal(d.usage.claudeMod) {
		account, plan = d.usage.claudeAccount, d.usage.claudePlan
		d.usage.mu.Unlock()
		return account, plan
	}
	d.usage.mu.Unlock()
	account, plan = usage.ClaudeAccountInfo(path)
	d.usage.mu.Lock()
	// 仅在不覆盖尚未读取的 cachedUsageUtilization 变更检测时缓存账号信息
	if fi.ModTime().Equal(d.usage.claudeMod) {
		d.usage.claudeAccount, d.usage.claudePlan = account, plan
	}
	d.usage.mu.Unlock()
	return account, plan
}

// grokUsage 在 grok 终端标题变化时读日志新增的部分。
// codexLatest 读 Codex 最近一个会话文件里的限额。
func (d *Daemon) codexLatest() {
	if !d.usageAgentOn("codex") {
		return
	}
	if u, ok := usage.CodexLatest(usage.CodexHome()); ok {
		d.usage.store.Update(u)
	}
}

func (d *Daemon) grokUsage(force bool) {
	if !d.usageAgentOn("grok") {
		return
	}
	d.usage.mu.Lock()
	due := force || time.Since(d.usage.grokAt) >= grokEvery
	if due {
		d.usage.grokAt = time.Now()
	}
	d.usage.mu.Unlock()
	if !due {
		return
	}
	if u, ok := d.usage.grok.Read(); ok {
		d.usage.store.Update(u)
	}
	// 标题变化时顺带查在线额度（自带间隔）；启动和刷新时调用方另外直接查
	if !force {
		go d.grokCloudUsage(false)
	}
}

// grokCloudUsage 向 Cursor 查一次 Grok（cursor.com 账号登录的 2.x）的用量。force 是用户点了刷新：不管间隔。
// 没用 cursor.com 账号登录时什么也不做，用量只来自 1.x 的日志。
func (d *Daemon) grokCloudUsage(force bool) {
	s := &d.usage
	if !d.usageAgentOn("grok") || s.store.GrokCloudOff() {
		return
	}
	s.mu.Lock()
	if s.grokCloudBusy || (!force && time.Since(s.grokCloudAt) < grokCloudEvery) {
		s.mu.Unlock()
		return
	}
	s.grokCloudBusy, s.grokCloudAt = true, time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.grokCloudBusy = false
		s.mu.Unlock()
	}()
	home, _ := os.UserHomeDir()
	token, err := usage.GrokCursorToken(agent.GrokHome(home))
	if errors.Is(err, usage.ErrGrokNoCursorSession) {
		return
	}
	if err != nil {
		log.Printf("grok usage: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	u, err := usage.FetchGrokCloud(ctx, s.http, token, time.Now())
	if err != nil {
		log.Printf("grok usage: %v", err)
		return
	}
	s.store.Update(u)
}

// codexAsk 查询 ChatGPT 的限额和重置卡。同一时刻的查询共用结果，调用方结束只停止等待，
// 不取消其他调用方正在等的查询；联网本身有超时。失败也记住尝试时间，避免打开详情后逐帧重试。
func (d *Daemon) codexAsk(ctx context.Context, force bool) {
	s := &d.usage
	if !d.usageAgentOn("codex") || s.store.CodexOff() {
		return
	}
	if !force {
		if installed := d.installedAgents(); installed != nil && !slices.Contains(installed, "codex") {
			return
		}
	}
	s.mu.Lock()
	done := s.codexPending
	if done == nil {
		if !force && time.Since(s.codexAskAt) < codexAskEvery {
			s.mu.Unlock()
			return
		}
		done = make(chan struct{})
		s.codexPending, s.codexAskAt = done, time.Now()
		go func() {
			queryCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			u, err := usage.FetchCodex(queryCtx, s.http, usage.CodexHome(), time.Now())
			// 重置卡明细失败不妨碍已取到的主额度更新，附属项保留原读数。
			s.store.Update(u)
			if err != nil {
				log.Printf("codex usage: %v", err)
			}
			s.mu.Lock()
			s.codexError = ""
			if err != nil {
				s.codexError = err.Error()
				if errors.Is(err, context.DeadlineExceeded) {
					if u.Agent == "" {
						s.codexError = "codex: usage query timed out"
					} else {
						// 已有主读数时只有重置卡明细失败。
						s.codexError = "codex: reset credits query timed out"
					}
				}
			}
			s.codexPending = nil
			close(done)
			s.mu.Unlock()
		}()
	}
	s.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

type usageReportParams struct {
	Agent    string          `json:"agent"`
	Terminal string          `json:"terminal,omitempty"`
	Payload  json.RawMessage `json:"payload"`
}

// recordClaudeStatuslineModel 从 Claude statusLine 实时同步当前终端会话的模型和思考深度，
// 供重启、固定休眠唤醒和原地重启沿用；仅在终端当前 agent 与会话 ID 匹配时更新。
func (d *Daemon) recordClaudeStatuslineModel(terminalID string, payload json.RawMessage) {
	if terminalID == "" || len(payload) == 0 {
		return
	}
	var in struct {
		SessionID string `json:"session_id"`
		Model     *struct {
			ID string `json:"id"`
		} `json:"model"`
		Effort *struct {
			Level string `json:"level"`
		} `json:"effort"`
	}
	if json.Unmarshal(payload, &in) != nil || in.Model == nil {
		return
	}
	effort := ""
	if in.Effort != nil {
		effort = in.Effort.Level
	}
	norm := agent.NormalizeResumeModel("claude", in.Model.ID, effort, nil)
	if norm.Name == "" {
		return
	}
	s := d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return
	}
	if s.setReportedModel("claude", strings.TrimSpace(in.SessionID), norm.Name, norm.Effort) {
		go d.saveResume(s, false)
	}
}

// usageReport 收 posse statusline 转来的 Claude statusLine 输入。
func (d *Daemon) usageReport(ctx context.Context, raw json.RawMessage) (any, error) {
	var p usageReportParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Agent != "claude" {
		return map[string]bool{"updated": false}, nil
	}
	callerInfo, cerr := d.resolveRoleCaller(ctx, p.Terminal)
	if cerr != nil {
		return nil, cerr
	}
	if callerInfo.FromPeerPID && callerInfo.TerminalID != "" {
		p.Terminal = callerInfo.TerminalID
	}
	if callerInfo.Trust == store.TrustExternal {
		// 外部触发轮次仅允许回写本终端当前活跃会话的模型与上下文读数，不得篡改其他会话或宿主机全局额度。
		s := d.liveSession(p.Terminal)
		if s == nil || !s.Running() {
			return map[string]bool{"updated": false}, nil
		}
		var meta struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(p.Payload, &meta) != nil {
			return map[string]bool{"updated": false}, nil
		}
		liveSID := strings.TrimSpace(s.Agent().SessionID)
		if liveSID == "" || strings.TrimSpace(meta.SessionID) != liveSID {
			return map[string]bool{"updated": false}, nil
		}
		d.recordClaudeStatuslineModel(p.Terminal, p.Payload)
		if err := history.ReportClaudeContext(d.cfg.Home, p.Payload); err != nil {
			log.Printf("save Claude context: %v", err)
		}
		return map[string]bool{"updated": false}, nil
	}
	d.recordClaudeStatuslineModel(p.Terminal, p.Payload)
	if err := history.ReportClaudeContext(d.cfg.Home, p.Payload); err != nil {
		log.Printf("save Claude context: %v", err)
	}
	if !d.usageAgentOn("claude") {
		return map[string]bool{"updated": false}, nil
	}
	u, ok := usage.ClaudeStatusLine(p.Payload, time.Now())
	if !ok {
		return map[string]bool{"updated": false}, nil
	}
	if u.Account == "" || u.Plan == "" {
		account, plan := d.claudeAccountInfo()
		if u.Account == "" {
			u.Account = account
		}
		if u.Plan == "" {
			u.Plan = plan
		}
	}
	d.usage.mu.Lock()
	due := time.Since(d.usage.claudeAt) >= claudeCacheEvery
	if due {
		d.usage.claudeAt = time.Now()
	}
	d.usage.mu.Unlock()
	if due {
		go d.claudeCacheUsage()
	}
	return map[string]bool{"updated": ok && d.usage.store.Update(u)}, nil
}

// usageRefresh 是界面上的刷新：各家都马上取一次，等都做完再回。设置页里关掉的查询照样不做；
// Claude 没有可查的接口，只能重读它自己的缓存，statusLine 的读数要等它下次运行。
func (d *Daemon) usageRefresh(ctx context.Context, raw json.RawMessage) (any, error) {
	if d.usage.store == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "usage is not available")
	}
	if d.usage.store.Off() {
		return d.usageStatus(), nil
	}
	var p struct {
		Agent string `json:"agent"`
		Force *bool  `json:"force"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	if p.Agent != "" && p.Agent != "codex" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unsupported usage agent")
	}
	force := p.Force == nil || *p.Force
	if p.Agent == "codex" {
		d.codexAsk(ctx, force)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return d.usageStatus(), nil
	}
	d.usage.mu.Lock()
	d.usage.claudeMod = time.Time{}
	d.usage.mu.Unlock()
	var wg sync.WaitGroup
	for _, f := range []func(){
		d.claudeCacheUsage,
		func() {
			d.codexLatest()
			d.codexAsk(ctx, force)
		},
		func() { d.grokUsage(true) },
		func() { d.grokCloudUsage(true) },
		func() { d.antigravityAsk(ctx, force) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d.usageStatus(), nil
}

func (d *Daemon) usageGet(ctx context.Context, raw json.RawMessage) (any, error) {
	if st := d.usageSnapshot(!isDesktopRequest(ctx)); st != nil {
		return st, nil
	}
	return usageStatus{Usages: []usage.Usage{}}, nil
}

type usageSetParams struct {
	Off          *bool `json:"off"`
	GrokCloudOff *bool `json:"cursorOff"`
	CodexOff     *bool `json:"codexOff"`
}

func (d *Daemon) usageSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var p usageSetParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if d.usage.store == nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "usage is not available")
	}
	if p.Off != nil {
		was := d.usage.store.Off()
		d.usage.store.SetOff(*p.Off)
		if was && !*p.Off {
			// 关着的时候什么都没读，重新打开时像启动时一样取一次；Claude 缓存的修改时间也要重新比
			d.usage.mu.Lock()
			d.usage.claudeMod = time.Time{}
			d.usage.mu.Unlock()
			go d.usageStart()
		}
	}
	if p.GrokCloudOff != nil {
		d.usage.store.SetGrokCloudOff(*p.GrokCloudOff)
		if !*p.GrokCloudOff {
			// 重新打开时马上查一次
			d.usage.mu.Lock()
			d.usage.grokCloudAt = time.Time{}
			d.usage.mu.Unlock()
			go d.grokCloudUsage(false)
		}
	}
	if p.CodexOff != nil {
		d.usage.store.SetCodexOff(*p.CodexOff)
	}
	return d.usageStatus(), nil
}
