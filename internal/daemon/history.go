package daemon

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

// historyFresh 内的索引视为最新；超过后下一次查询先做一次增量更新。
const historyFresh = 15 * time.Second

// historyWait 是查询等增量更新的最长时间；首次建索引要更久，先用已有的结果返回。
const historyWait = 3 * time.Second

// historyState 管理会话历史索引。索引在子进程（posse history index）里更新：
// 首次要读几 GB 的会话文件，放在子进程里，常驻进程的内存不受影响，读完就还给系统。
type historyState struct {
	mu            sync.Mutex
	idx           *history.Index // 常驻进程只读查询用的连接
	running       chan struct{}  // 更新进行中时非空，结束时关闭
	progress      history.Progress
	lastRun       time.Time
	lastErr       string
	statsStamp    string
	statsCache    history.Stats
	pendingTitles map[liveSessionKey]string    // 刚改名时还未入库的会话标题，首轮索引入库后立刻补写并清除
	revision      uint64                       // 删除使进行中的旧索引失效，不能把旧轮完成当作已刷新。
	gen           uint64                       // 一轮索引做完就加一，历史页靠它刷新，不必每秒重查。
	again         bool                         // 这一轮还在跑时目录又有变化，做完再来一轮。
	pageUntil     time.Time                    // 历史页还开着的截止时间；过了就停掉目录监视。
	watchStop     *historyWatch                // 非空表示正在监视会话目录。
	watchRoots    func() []string              // 测试替换要监视的目录，免得盯上用户本机的会话。
	moveToTrash   func(string) (string, error) // 测试替换为隔离回收目录。
	onUpdate      func()                       // 测试钩子：记录 updateHistory 触发次数。
	// cancel 在常驻进程退出时停掉进行中的更新
	ctx    context.Context
	cancel context.CancelFunc
}

func HistoryDBPath(home string) string { return filepath.Join(home, "history.db") }

func (d *Daemon) historyIndex() (*history.Index, error) {
	h := &d.history
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.idx != nil {
		return h.idx, nil
	}
	idx, err := history.OpenReader(HistoryDBPath(d.cfg.Home))
	if err != nil {
		return nil, err
	}
	h.idx = idx
	return idx, nil
}

func (d *Daemon) closeHistory() {
	h := &d.history
	h.mu.Lock()
	running := h.running
	if h.watchStop != nil {
		h.watchStop.cancel()
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Unlock()
	if running != nil {
		<-running
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		on := h.watchStop != nil
		h.mu.Unlock()
		if !on {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.idx != nil {
		h.idx.Close()
		h.idx = nil
	}
}

// refreshHistory 在索引过期时启动一次更新，最多等 wait；返回更新是否仍在进行。
func (d *Daemon) refreshHistory(ctx context.Context, force bool, wait time.Duration) bool {
	h := &d.history
	h.mu.Lock()
	done := h.running
	if done == nil && (force || time.Since(h.lastRun) > historyFresh) {
		if h.ctx == nil {
			h.ctx, h.cancel = context.WithCancel(context.Background())
		}
		done = make(chan struct{})
		h.running = done
		h.progress = history.Progress{}
		h.again = false
		go d.runHistoryUpdate(h.ctx, done, h.revision)
	} else if done != nil && force {
		h.again = true
	}
	h.mu.Unlock()
	if done == nil {
		return false
	}
	if wait <= 0 {
		select {
		case <-done:
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-done:
		return false
	case <-t.C:
		return true
	case <-ctx.Done():
		return true
	}
}

func (d *Daemon) runHistoryUpdate(ctx context.Context, done chan struct{}, revision uint64) {
	h := &d.history
	err := d.updateHistory(ctx, func(p history.Progress) {
		h.mu.Lock()
		h.progress = p
		h.mu.Unlock()
	})
	if err == nil {
		d.syncPendingTitlesToHistory(ctx)
	}
	h.mu.Lock()
	h.running = nil
	h.lastRun = time.Now()
	if h.revision != revision {
		h.lastRun = time.Time{}
	} else {
		h.gen++
	}
	again := h.again
	h.again = false
	h.lastErr = ""
	if err != nil {
		h.lastErr = err.Error()
		log.Printf("history index: %v", err)
	}
	h.mu.Unlock()
	close(done)
	if again && ctx.Err() == nil {
		d.refreshHistory(context.Background(), true, 0)
	}
}

// updateHistory 默认起子进程更新索引；测试里 cfg.HistoryRoots 非空时在进程内更新。
func (d *Daemon) updateHistory(ctx context.Context, progress func(history.Progress)) error {
	d.history.mu.Lock()
	hook := d.history.onUpdate
	d.history.mu.Unlock()
	if hook != nil {
		hook()
	}
	if d.cfg.HistoryRoots != nil {
		idx, err := history.Open(HistoryDBPath(d.cfg.Home))
		if err != nil {
			return err
		}
		defer idx.Close()
		return idx.Update(ctx, *d.cfg.HistoryRoots, progress)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.launcher.Exe, "history", "index", "--progress")
	cmd.Env = append(os.Environ(), "POSSE_HOME="+d.cfg.Home)
	d.agents.mu.Lock()
	path := d.agents.path
	d.agents.mu.Unlock()
	if path != "" {
		cmd.Env = append(cmd.Env, "PATH="+path)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		var p history.Progress
		if json.Unmarshal(sc.Bytes(), &p) == nil {
			progress(p)
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type historyStatus struct {
	history.Stats
	Indexing bool             `json:"indexing"`
	Progress history.Progress `json:"progress"`
	Error    string           `json:"error,omitempty"`
}

func (d *Daemon) historyStatus(ctx context.Context, indexing bool) historyStatus {
	return d.historyStatusFrom(ctx, indexing, nil, false)
}

func (d *Daemon) historyStatusFrom(ctx context.Context, indexing bool, roots []history.Session, haveRoots bool) historyStatus {
	st := historyStatus{Indexing: indexing}
	h := &d.history
	var statsErr error
	if idx, err := d.historyIndex(); err == nil {
		if haveRoots {
			st.Stats, statsErr = idx.StatsFrom(ctx, roots)
		} else {
			stamp, serr := idx.StatsStamp(ctx)
			if serr != nil {
				statsErr = serr
			} else if stamp != "" {
				h.mu.Lock()
				hit := h.statsStamp == stamp
				cached := h.statsCache
				h.mu.Unlock()
				if hit {
					cached.ByAgent = maps.Clone(cached.ByAgent)
					st.Stats = cached
				} else {
					computed, cerr := idx.Stats(ctx)
					statsErr = cerr
					if cerr == nil {
						st.Stats = computed
						saved := computed
						saved.ByAgent = maps.Clone(computed.ByAgent)
						h.mu.Lock()
						h.statsStamp, h.statsCache = stamp, saved
						h.mu.Unlock()
					}
				}
			} else {
				st.Stats, statsErr = idx.Stats(ctx)
			}
		}
	}
	h.mu.Lock()
	st.Progress, st.Error = h.progress, h.lastErr
	h.mu.Unlock()
	if statsErr != nil && st.Error == "" {
		st.Error = statsErr.Error()
	}
	return st
}

const (
	maxHistoryExactCwds      = 4096
	maxHistoryExactCwdsBytes = 256 << 10
)

type historyCursor struct {
	LatestMS int64  `json:"t"`
	Agent    string `json:"a"`
	ID       string `json:"i"`
	Path     string `json:"p"`
}

func encodeHistoryCursor(s history.Session) string {
	b, _ := json.Marshal(historyCursor{
		LatestMS: history.LatestMS(s),
		Agent:    s.Agent,
		ID:       s.ID,
		Path:     s.Path,
	})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeHistoryCursor(raw string) (historyCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(b) == 0 {
		return historyCursor{}, errors.New("invalid history cursor")
	}
	var c historyCursor
	if err := json.Unmarshal(b, &c); err != nil || c.LatestMS < 0 || (c.Agent == "" && c.ID == "" && c.Path == "") {
		return historyCursor{}, errors.New("invalid history cursor")
	}
	return c, nil
}

func cmpSessionToCursor(s history.Session, cur historyCursor) int {
	if c := cmp.Compare(cur.LatestMS, history.LatestMS(s)); c != 0 {
		return c
	}
	if c := strings.Compare(s.Agent, cur.Agent); c != 0 {
		return c
	}
	if c := strings.Compare(s.ID, cur.ID); c != 0 {
		return c
	}
	return strings.Compare(s.Path, cur.Path)
}

type historyQueryParams struct {
	Query          string   `json:"query"`
	Agent          string   `json:"agent"`
	Cwd            string   `json:"cwd"`
	Since          string   `json:"since,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	BotID          string   `json:"botId,omitempty"`
	BotOnly        bool     `json:"botOnly,omitempty"`
	Role           string   `json:"role"`
	Limit          int      `json:"limit"`
	StaleOK        bool     `json:"staleOk,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
	BeforeMS       int64    `json:"beforeMs,omitempty"`
	AfterMS        int64    `json:"afterMs,omitempty"`
	TimeBounds     []int64  `json:"timeBounds,omitempty"`
	IncludeFolders bool     `json:"includeFolders,omitempty"`
	ExactCwds      []string `json:"exactCwds,omitempty"`
	CompactPreview bool     `json:"compactPreview,omitempty"`

	sinceAt       time.Time
	parsedCursor  *historyCursor
	exactCwdSet   map[string]struct{}
	hasPagingOpts bool
}

func (p *historyQueryParams) validate(now time.Time) error {
	if p.Agent != "" && !contains(history.Agents, p.Agent) {
		return rpc.Errorf(rpc.CodeBadRequest, "unknown agent %q (known: %s)", p.Agent, strings.Join(history.Agents, ", "))
	}
	if p.Role != "" && !contains([]string{"user", "assistant", "tool"}, p.Role) {
		return rpc.Errorf(rpc.CodeBadRequest, "role must be user, assistant or tool")
	}
	if strings.TrimSpace(p.Since) != "" {
		t, err := history.ParseSince(p.Since, now)
		if err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "invalid since filter %q (use duration like 24h/7d/2w, YYYY-MM-DD, or RFC3339)", p.Since)
		}
		p.sinceAt = t
	}
	p.Branch = strings.TrimSpace(p.Branch)
	if p.Limit < 0 {
		return rpc.Errorf(rpc.CodeBadRequest, "limit must be non-negative")
	}
	if p.BeforeMS < 0 || p.AfterMS < 0 {
		return rpc.Errorf(rpc.CodeBadRequest, "beforeMs and afterMs must be non-negative")
	}
	if p.BeforeMS > 0 && p.AfterMS > 0 && p.AfterMS >= p.BeforeMS {
		return rpc.Errorf(rpc.CodeBadRequest, "afterMs must be less than beforeMs")
	}
	if len(p.TimeBounds) > 0 {
		if len(p.TimeBounds) != 4 ||
			p.TimeBounds[3] <= 0 ||
			p.TimeBounds[0] <= p.TimeBounds[1] ||
			p.TimeBounds[1] <= p.TimeBounds[2] ||
			p.TimeBounds[2] <= p.TimeBounds[3] {
			return rpc.Errorf(rpc.CodeBadRequest, "timeBounds must be 4 strictly decreasing positive millisecond timestamps")
		}
	}
	if p.ExactCwds != nil {
		if strings.TrimSpace(p.Cwd) != "" {
			return rpc.Errorf(rpc.CodeBadRequest, "exactCwds cannot be combined with cwd")
		}
		if len(p.ExactCwds) == 0 {
			return rpc.Errorf(rpc.CodeBadRequest, "exactCwds must not be empty")
		}
		if len(p.ExactCwds) > maxHistoryExactCwds {
			return rpc.Errorf(rpc.CodeBadRequest, "exactCwds exceeds limit (%d)", maxHistoryExactCwds)
		}
		totalBytes := 0
		set := make(map[string]struct{}, len(p.ExactCwds))
		for _, cwd := range p.ExactCwds {
			totalBytes += len(cwd)
			if totalBytes > maxHistoryExactCwdsBytes {
				return rpc.Errorf(rpc.CodeBadRequest, "exactCwds payload exceeds %d bytes", maxHistoryExactCwdsBytes)
			}
			set[cwd] = struct{}{}
		}
		p.exactCwdSet = set
	}
	if strings.TrimSpace(p.Cursor) != "" {
		cur, err := decodeHistoryCursor(p.Cursor)
		if err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
		p.parsedCursor = &cur
	}
	p.hasPagingOpts = p.parsedCursor != nil ||
		p.BeforeMS > 0 ||
		p.AfterMS > 0 ||
		len(p.TimeBounds) == 4 ||
		p.IncludeFolders ||
		p.exactCwdSet != nil ||
		p.CompactPreview
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

type historySearchResult struct {
	Hits []history.Hit `json:"hits"`
	// Any 为真表示没有结果同时含所有词，列出的是含任一词的
	Any    bool          `json:"any,omitempty"`
	Status historyStatus `json:"status"`
}

type historyFolderCount struct {
	Cwd      string    `json:"cwd"`
	Count    int       `json:"count"`
	LatestAt time.Time `json:"latestAt,omitzero"`
}

type historyListResult struct {
	Sessions   []history.Session    `json:"sessions"`
	Status     historyStatus        `json:"status"`
	Total      int                  `json:"total,omitempty"`
	HasMore    bool                 `json:"hasMore,omitempty"`
	NextCursor string               `json:"nextCursor,omitempty"`
	TimeCounts []int                `json:"timeCounts,omitempty"`
	Folders    []historyFolderCount `json:"folders,omitempty"`
}

func countHistoryTimeBuckets(roots []history.Session, bounds []int64) []int {
	counts := []int{0, 0, 0, 0, 0}
	for _, s := range roots {
		ms := history.LatestMS(s)
		switch {
		case ms >= bounds[0]:
			counts[0]++
		case ms >= bounds[1]:
			counts[1]++
		case ms >= bounds[2]:
			counts[2]++
		case ms >= bounds[3]:
			counts[3]++
		default:
			counts[4]++
		}
	}
	return counts
}

func collectHistoryFolders(roots []history.Session) []historyFolderCount {
	byCwd := make(map[string]*historyFolderCount)
	for _, s := range roots {
		latest := s.Latest()
		if fc, ok := byCwd[s.Cwd]; ok {
			fc.Count++
			if latest.After(fc.LatestAt) {
				fc.LatestAt = latest
			}
			continue
		}
		byCwd[s.Cwd] = &historyFolderCount{Cwd: s.Cwd, Count: 1, LatestAt: latest}
	}
	out := make([]historyFolderCount, 0, len(byCwd))
	for _, fc := range byCwd {
		out = append(out, *fc)
	}
	slices.SortFunc(out, func(a, b historyFolderCount) int {
		am, bm := int64(0), int64(0)
		if !a.LatestAt.IsZero() {
			if v := a.LatestAt.UnixMilli(); v > 0 {
				am = v
			}
		}
		if !b.LatestAt.IsZero() {
			if v := b.LatestAt.UnixMilli(); v > 0 {
				bm = v
			}
		}
		if c := cmp.Compare(bm, am); c != 0 {
			return c
		}
		return strings.Compare(a.Cwd, b.Cwd)
	})
	return out
}

func (d *Daemon) prepareHistoryQuery(ctx context.Context, raw json.RawMessage) (historyQueryParams, *history.Index, bool, error) {
	p, err := decodeRPC[historyQueryParams](raw)
	if err != nil {
		return historyQueryParams{}, nil, false, err
	}
	if err := p.validate(time.Now()); err != nil {
		return historyQueryParams{}, nil, false, err
	}
	wait := historyWait
	if p.StaleOK {
		wait = 0
	}
	indexing := d.refreshHistory(ctx, false, wait)
	idx, err := d.historyIndex()
	if err != nil {
		return historyQueryParams{}, nil, false, err
	}
	return p, idx, indexing, nil
}

// resolveHistoryBotFilter 解析按机器人过滤的原生会话 ID 与 transcript 路径集合。
// ok=false 表示请求了机器人筛选但该范围内暂无关联会话，调用方可直接返回空列表。
func (d *Daemon) resolveHistoryBotFilter(ctx context.Context, p historyQueryParams) (ids, paths []string, filtered, empty bool, err error) {
	if strings.TrimSpace(p.BotID) == "" && !p.BotOnly {
		return nil, nil, false, false, nil
	}
	if d.store == nil {
		return nil, nil, true, true, nil
	}
	ids, paths, err = d.store.BotSessionRefs(ctx, p.BotID, p.BotOnly)
	if err != nil {
		return nil, nil, true, false, err
	}
	return ids, paths, true, len(ids) == 0 && len(paths) == 0, nil
}

func (d *Daemon) historySearch(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	p, idx, indexing, err := d.prepareHistoryQuery(ctx, raw)
	if err != nil {
		return nil, err
	}
	botIDs, botPaths, _, botEmpty, err := d.resolveHistoryBotFilter(ctx, p)
	if err != nil {
		return nil, err
	}
	if botEmpty {
		return historySearchResult{Hits: []history.Hit{}, Status: d.historyStatus(ctx, indexing)}, nil
	}
	agyIDs, err := d.antigravityDirSessionIDs(ctx, p.Cwd)
	if err != nil {
		return nil, err
	}
	exAgent, exSID, exPath, exCwd := d.peerAgentSession(ctx)
	opts := history.SearchOptions{
		ListOptions: history.ListOptions{
			Agent:            p.Agent,
			Cwd:              p.Cwd,
			Since:            p.sinceAt,
			Branch:           p.Branch,
			SessionIDs:       botIDs,
			Paths:            botPaths,
			Limit:            p.Limit,
			AntigravityIDs:   agyIDs,
			ExcludeAgent:     exAgent,
			ExcludeSessionID: exSID,
			ExcludePath:      exPath,
			ExcludeCwd:       exCwd,
		},
		Role: p.Role,
	}
	hits, any, err := idx.Search(ctx, p.Query, opts)
	if err != nil {
		return nil, err
	}
	if hits == nil {
		hits = []history.Hit{}
	}
	d.overlayLiveHitTitles(hits)
	if p.CompactPreview {
		for i := range hits {
			history.CompactSessionPreview(&hits[i].Session)
		}
	}
	return historySearchResult{Hits: hits, Any: any, Status: d.historyStatus(ctx, indexing)}, nil
}

func (d *Daemon) historyList(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	p, idx, indexing, err := d.prepareHistoryQuery(ctx, raw)
	if err != nil {
		return nil, err
	}
	botIDs, botPaths, botFiltered, botEmpty, err := d.resolveHistoryBotFilter(ctx, p)
	if err != nil {
		return nil, err
	}
	if botEmpty {
		res := historyListResult{
			Sessions: []history.Session{},
			Status:   d.historyStatusFrom(ctx, indexing, nil, false),
		}
		if len(p.TimeBounds) == 4 {
			res.TimeCounts = []int{0, 0, 0, 0, 0}
		}
		if p.IncludeFolders {
			res.Folders = []historyFolderCount{}
		}
		return res, nil
	}
	agyIDs, err := d.antigravityDirSessionIDs(ctx, p.Cwd)
	if err != nil {
		return nil, err
	}
	// 先取当前过滤下的完整顶层父子树，用于精确汇总分组计数与稳定游标分页，避免父子跨目录或跨天拆树。
	allRoots, err := idx.Sessions(ctx, history.ListOptions{
		Agent:          p.Agent,
		Cwd:            p.Cwd,
		Since:          p.sinceAt,
		Branch:         p.Branch,
		SessionIDs:     botIDs,
		Paths:          botPaths,
		Limit:          0,
		AntigravityIDs: agyIDs,
	})
	if err != nil {
		return nil, err
	}
	if allRoots == nil {
		allRoots = []history.Session{}
	}
	haveRoots := p.Agent == "" && p.Cwd == "" && p.sinceAt.IsZero() && p.Branch == "" && !botFiltered
	res := historyListResult{
		Status: d.historyStatusFrom(ctx, indexing, allRoots, haveRoots),
	}
	if len(p.TimeBounds) == 4 {
		res.TimeCounts = countHistoryTimeBuckets(allRoots, p.TimeBounds)
	}
	if p.IncludeFolders {
		res.Folders = collectHistoryFolders(allRoots)
	}

	matched := allRoots
	if p.exactCwdSet != nil || p.BeforeMS > 0 || p.AfterMS > 0 {
		matched = make([]history.Session, 0, len(allRoots))
		for _, s := range allRoots {
			if p.exactCwdSet != nil {
				if _, ok := p.exactCwdSet[s.Cwd]; !ok {
					continue
				}
			}
			ms := history.LatestMS(s)
			if p.BeforeMS > 0 && ms >= p.BeforeMS {
				continue
			}
			if p.AfterMS > 0 && ms < p.AfterMS {
				continue
			}
			matched = append(matched, s)
		}
	}
	if p.hasPagingOpts || p.Limit > 0 {
		res.Total = len(matched)
	}

	afterCursor := matched
	if p.parsedCursor != nil {
		cur := *p.parsedCursor
		afterCursor = make([]history.Session, 0, len(matched))
		for _, s := range matched {
			if cmpSessionToCursor(s, cur) > 0 {
				afterCursor = append(afterCursor, s)
			}
		}
	}

	page := afterCursor
	if p.Limit > 0 && len(afterCursor) > p.Limit {
		page = afterCursor[:p.Limit]
		res.HasMore = true
		res.NextCursor = encodeHistoryCursor(page[len(page)-1])
	}
	// 拷贝当页切片后再做标题覆盖与预览裁剪，不污染原切片且只处理当页条数。
	out := make([]history.Session, len(page))
	copy(out, page)
	d.overlayLiveSessionTitles(out)
	if p.CompactPreview {
		for i := range out {
			history.CompactSessionPreview(&out[i])
		}
	}
	res.Sessions = out
	return res, nil
}

func (d *Daemon) historyBrief(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p struct {
		Cwd  string `json:"cwd"`
		Skip string `json:"skip"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	p.Cwd = filepath.Clean(p.Cwd)
	if !filepath.IsAbs(p.Cwd) || filepath.Dir(p.Cwd) == p.Cwd {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "history brief requires an absolute project directory")
	}
	indexing := d.refreshHistory(ctx, false, historyWait)
	brief, err := d.indexedAntigravityBrief(ctx, p.Cwd, p.Skip)
	if err != nil {
		return nil, err
	}
	return struct {
		Brief  string        `json:"brief"`
		Status historyStatus `json:"status"`
	}{Brief: brief, Status: d.historyStatus(ctx, indexing)}, nil
}

// antigravityDirSessionIDs 返回已登记在 cwd（含子目录）下的 Antigravity 会话 ID，用于补全原生摘要尚未写入目录的记录。
func (d *Daemon) antigravityDirSessionIDs(ctx context.Context, cwd string) ([]string, error) {
	if strings.TrimSpace(cwd) == "" || d.store == nil {
		return nil, nil
	}
	dirs, err := d.store.AntigravitySessionDirs(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	dirRoot := resolvePath(cwd)
	for id, dir := range dirs {
		if rel, err := filepath.Rel(dirRoot, resolvePath(dir)); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// peerAgentSession 按对端内核 PeerPID 查找当前调用终端正在运行的 Agent 会话及路径上下文。
func (d *Daemon) peerAgentSession(ctx context.Context) (agentName, sid, transcriptPath, dir string) {
	peerPID, ok := rpc.PeerPID(ctx)
	if !ok || peerPID <= 0 {
		return "", "", "", ""
	}
	for _, s := range d.sessionsIn("") {
		if s == nil || !s.Running() {
			continue
		}
		if root := s.Pid(); root > 0 && isDescendantOrSamePID(root, peerPID) {
			ag := normalizeHistoryAgent(s.agentName())
			st := s.Agent()
			id := strings.TrimSpace(st.SessionID)
			tp := strings.TrimSpace(st.TranscriptPath)
			if ag != "" && (id != "" || tp != "") {
				return ag, id, tp, strings.TrimSpace(s.Dir)
			}
			return "", "", "", ""
		}
	}
	return "", "", "", ""
}

// indexedAntigravityBrief 补上 agy 原生摘要尚未记录工作目录的会话。
func (d *Daemon) indexedAntigravityBrief(ctx context.Context, cwd, skip string) (string, error) {
	idx, err := d.historyIndex()
	if err != nil {
		return "", err
	}
	ids, err := d.antigravityDirSessionIDs(ctx, cwd)
	if err != nil {
		return "", err
	}
	return idx.Brief(ctx, cwd, skip, ids...)
}

type historyShowParams struct {
	Session string `json:"session"`
	// Path 是会话文件，有它时按文件找：同一个 ID 可能对应几个不同的会话（见 history.FindPath）
	Path string `json:"path"`
	Tail int    `json:"tail"` // 只要最后几条，0 为全部
	// Tools 为 false 时不要工具消息；界面只传 session，不传时包含
	Tools *bool `json:"tools"`
	// Context 只在详情需要时读目标会话文件，列表、删除前检查和手机查询不额外读文件。
	Context bool `json:"context"`
	// Chat 为真时同步从原会话文件解析结构化消息块（含思考、工具入参/结果、图片引用），供新版只读对话视图渲染。
	Chat          bool  `json:"chat,omitempty"`
	ChatOnly      bool  `json:"chatOnly,omitempty"`
	ChatLimit     int   `json:"chatLimit,omitempty"`
	ChatBefore    int64 `json:"chatBefore,omitempty"`
	ChatUnits     int   `json:"chatUnits,omitempty"`
	ChatMaxRaw    int   `json:"chatMaxRaw,omitempty"`
	ChatAlignTurn bool  `json:"chatAlignTurn,omitempty"`
}

type historyShowResult struct {
	Session      history.Session       `json:"session"`
	Messages     []history.Message     `json:"messages"`
	MessageCount int                   `json:"messageCount,omitempty"`
	Subagents    []history.Message     `json:"subagents,omitempty"`
	ChatMessages []history.ChatMessage `json:"chatMessages,omitempty"`
	ChatBefore   int64                 `json:"chatBeforeOffset,omitempty"`
	ChatEnd      int64                 `json:"chatEndOffset,omitempty"`
	ChatHasMore  bool                  `json:"chatHasMore,omitempty"`
	// Terminal 是正在 posse 里运行这个会话的终端
	Terminal string           `json:"terminal,omitempty"`
	Context  *history.Context `json:"context,omitempty"`
}

func (d *Daemon) findHistorySession(ctx context.Context, id string) (history.Session, error) {
	if id == "" {
		return history.Session{}, rpc.Errorf(rpc.CodeBadRequest, "session required")
	}
	idx, err := d.historyIndex()
	if err != nil {
		return history.Session{}, err
	}
	s, err := idx.Find(ctx, id)
	if errors.Is(err, history.ErrNotFound) {
		// 刚开的会话可能还没进索引
		d.refreshHistory(ctx, true, historyWait)
		s, err = idx.Find(ctx, id)
	}
	if errors.Is(err, history.ErrNotFound) {
		return s, rpc.Errorf(rpc.CodeNotFound, "session %q not found", id)
	}
	if err != nil && strings.Contains(err.Error(), "ambiguous") {
		return s, rpc.Errorf(rpc.CodeConflict, "%v", err)
	}
	return s, err
}

func (d *Daemon) findHistoryPath(ctx context.Context, path string) (history.Session, error) {
	idx, err := d.historyIndex()
	if err != nil {
		return history.Session{}, err
	}
	s, err := idx.FindPath(ctx, path)
	if errors.Is(err, history.ErrNotFound) {
		return s, rpc.Errorf(rpc.CodeNotFound, "session file %q not indexed", path)
	}
	return s, err
}

type historyReadParams struct {
	Session string `json:"session"`
	Path    string `json:"path,omitempty"`
	Around  *int   `json:"around,omitempty"`
	Before  *int   `json:"before,omitempty"`
	After   *int   `json:"after,omitempty"`
	From    *int   `json:"from,omitempty"`
	To      *int   `json:"to,omitempty"`
	Tools   bool   `json:"tools,omitempty"`
}

type historyReadResult struct {
	Session history.Session `json:"session"`
	history.ReadResult
}

func (d *Daemon) historyRecallEnabled() bool {
	return agent.HistoryRecall(d.cfg.Home)
}

// authorizeTerminalHistoryAccess 统一校验托管终端对 history.* 读取接口的访问权限：
// 1. 桌面窗口、手机端与外部非托管管理端（FromPeerPID == false 且未声明终端身份）始终放行；
// 2. 托管受限终端（任务/讨论/飞书/定时/角色 worker）一律拒绝全部历史查询，堵死借 history.show 绕过；
// 3. 托管个人终端须在「设置 › Agent › 会话历史回溯」开启后方可按需检索与回读。
func (d *Daemon) authorizeTerminalHistoryAccess(ctx context.Context) error {
	return d.authorizeTerminalHistoryCaller(ctx, "")
}

func (d *Daemon) authorizeTerminalHistoryCaller(ctx context.Context, caller string) error {
	info, err := d.resolveBotCaller(ctx, caller)
	if err != nil {
		return err
	}
	if info.Trust == store.TrustExternal || info.IsWorker || info.IsLark || info.IsSchedule || info.BotID != "" {
		return rpc.Errorf(rpc.CodePermissionDenied, "session history is only available from personal terminals")
	}
	if !info.FromPeerPID && info.TerminalID == "" {
		return nil
	}
	if !d.historyRecallEnabled() {
		return rpc.Errorf(rpc.CodePermissionDenied, "session history recall is disabled; enable it in Settings > Agent")
	}
	return nil
}

// authorizeTerminalHistoryWrite 在历史读取门禁之上进一步拒绝只读会话执行 history.resume / history.trash。
func (d *Daemon) authorizeTerminalHistoryWrite(ctx context.Context) error {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return err
	}
	info, err := d.resolveBotCaller(ctx, "")
	if err != nil {
		return err
	}
	if info.IsReadOnly {
		return rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot resume or delete session history")
	}
	return nil
}

// historyRead 按消息序号或锚点邻域受限读取当前索引快照，不触发增量索引等待。
func (d *Daemon) historyRead(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p historyReadParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	idx, err := d.historyIndex()
	if err != nil {
		return nil, err
	}
	var s history.Session
	if strings.TrimSpace(p.Path) != "" {
		s, err = idx.FindPath(ctx, strings.TrimSpace(p.Path))
		if errors.Is(err, history.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "session file %q not indexed", p.Path)
		}
	} else {
		sid := strings.TrimSpace(p.Session)
		if sid == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "session required")
		}
		s, err = idx.Find(ctx, sid)
		if errors.Is(err, history.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "session %q not found", sid)
		}
		if err != nil && strings.Contains(err.Error(), "ambiguous") {
			return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
		}
	}
	if err != nil {
		return nil, err
	}
	before, after := 3, 3
	if p.Before != nil {
		before = *p.Before
	}
	if p.After != nil {
		after = *p.After
	}
	readRes, err := idx.Read(ctx, s, history.ReadOptions{
		Around: p.Around,
		Before: before,
		After:  after,
		From:   p.From,
		To:     p.To,
		Tools:  p.Tools,
	})
	if err != nil {
		if errors.Is(err, history.ErrInvalidRange) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
		}
		if errors.Is(err, history.ErrNotFound) {
			return nil, rpc.Errorf(rpc.CodeNotFound, "session %q not found", s.ID)
		}
		return nil, err
	}
	d.overlayLiveSessionTitle(&s)
	return historyReadResult{Session: s, ReadResult: readRes}, nil
}

func (d *Daemon) historyShow(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p historyShowParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	var s history.Session
	var err error
	if p.Path != "" {
		s, err = d.findHistoryPath(ctx, p.Path)
	} else {
		s, err = d.findHistorySession(ctx, p.Session)
	}
	if err != nil {
		return nil, err
	}
	idx, _ := d.historyIndex()
	// 向上翻旧页：仅按文件偏移读取更早一页结构化消息，避免重复扫 SQLite 索引和重算上下文用量。
	budget := clampChatPageBudget(p.ChatUnits, p.ChatMaxRaw, p.ChatAlignTurn)
	if p.Chat && p.ChatBefore > 0 {
		page, chatErr := d.readHistoryChatPage(ctx, idx, s, p.ChatLimit, p.ChatBefore, budget)
		if chatErr != nil && !errors.Is(chatErr, history.ErrChatNotFound) {
			return nil, chatErr
		}
		return historyShowResult{
			Session:      s,
			ChatMessages: page.Messages,
			ChatBefore:   page.BeforeOffset,
			ChatEnd:      page.EndOffset,
			ChatHasMore:  page.HasMore,
		}, nil
	}
	// 桌面端轻量只读对话首屏（chat=true & chatOnly=true & chatBefore=0）：
	// 优先仅返回结构化尾页 + 总消息数 + 子会话引用，避免整份 SQLite Transcript JSON 载荷膨胀；
	// 若无结构化聊天页则自动回退到全量 idx.Transcript 保证旧会话兼容。
	if p.Chat && p.ChatOnly && p.ChatBefore == 0 {
		if page, chatErr := d.readHistoryChatPage(ctx, idx, s, p.ChatLimit, 0, budget); chatErr == nil && len(page.Messages) > 0 {
			d.overlayLiveSessionTitle(&s)
			res := historyShowResult{
				Session:      s,
				MessageCount: s.Messages,
				Subagents:    d.historySubagentMessages(ctx, idx, s),
				ChatMessages: page.Messages,
				ChatBefore:   page.BeforeOffset,
				ChatEnd:      page.EndOffset,
				ChatHasMore:  page.HasMore,
			}
			if p.Context {
				var value history.Context
				var ok bool
				if s.Agent == "antigravity" {
					value, ok = history.ReadReportedContext(d.cfg.Home, s.Agent, s.ID, s.Path)
				}
				if !ok {
					value, _ = history.ReadContext(s.Agent, s.Path, s.Model)
				}
				res.Context = &value
			}
			if t := d.sessionRunning(s); t != nil {
				res.Terminal = t.ID
			}
			return res, nil
		}
	}
	msgs, err := idx.Transcript(ctx, s, history.TranscriptOptions{Tail: p.Tail, NoTools: p.Tools != nil && !*p.Tools})
	if err != nil {
		return nil, err
	}
	if msgs == nil {
		msgs = []history.Message{}
	}
	d.overlayLiveSessionTitle(&s)
	res := historyShowResult{Session: s, Messages: msgs}
	if p.Chat {
		if page, chatErr := d.readHistoryChatPage(ctx, idx, s, p.ChatLimit, 0, budget); chatErr == nil && len(page.Messages) > 0 {
			res.ChatMessages = page.Messages
			res.ChatBefore = page.BeforeOffset
			res.ChatEnd = page.EndOffset
			res.ChatHasMore = page.HasMore
		}
	}
	if p.Context {
		var value history.Context
		var ok bool
		if s.Agent == "antigravity" {
			value, ok = history.ReadReportedContext(d.cfg.Home, s.Agent, s.ID, s.Path)
		}
		if !ok {
			value, _ = history.ReadContext(s.Agent, s.Path, s.Model)
		}
		// 空对象表示目标端已查过但没有用量；nil 留给不支持此字段的旧服务端。
		res.Context = &value
	}
	if t := d.sessionRunning(s); t != nil {
		res.Terminal = t.ID
	}
	return res, nil
}

// historySubagentMessages 通过只读 sessions 索引轻量提取直属子会话引用，避免在 chatOnly 首屏加载全量 messages 表。
func (d *Daemon) historySubagentMessages(ctx context.Context, idx *history.Index, s history.Session) []history.Message {
	if idx == nil || s.Agent == "" || s.ID == "" {
		return nil
	}
	roots, err := idx.Sessions(ctx, history.ListOptions{
		Agent:      s.Agent,
		SessionIDs: []string{s.ID},
	})
	if err != nil || len(roots) == 0 {
		return nil
	}
	var matched *history.Session
	for i := range roots {
		if roots[i].Path == s.Path && s.Path != "" {
			matched = &roots[i]
			break
		}
		if matched == nil && roots[i].ID == s.ID {
			matched = &roots[i]
		}
	}
	if matched == nil || len(matched.Children) == 0 {
		return nil
	}
	out := make([]history.Message, 0, len(matched.Children))
	for _, child := range matched.Children {
		if strings.TrimSpace(child.Path) == "" {
			continue
		}
		at := child.CreatedAt
		if at.IsZero() {
			at = child.UpdatedAt
		}
		out = append(out, history.Message{
			Role:      "tool",
			At:        at,
			Text:      cmp.Or(strings.TrimSpace(child.Title), child.ID),
			Child:     child.ID,
			ChildPath: child.Path,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

const (
	historyChatDefaultLimit = 200
	historyChatMaxLimit     = 2000
	// multiPartOffsetBits 将多段拆分 Codex 会话的 (partIdx+1) 编码在高位、段内字节偏移编码在低 44 位（最大 16TB），
	// 支持跨越任意数量分段向前翻页而不截断早期分段。
	multiPartOffsetBits = 44
	multiPartOffsetMask = (int64(1) << multiPartOffsetBits) - 1
)

func encodeMultiPartCursor(partIdx int, off int64) int64 {
	// off <= 0 表示「从该分段末尾起读」，编为低 44 位最大值使跨段游标严格单调递减，
	// 防止 (pi<<44)|0 小于下一跳返回的 (pi<<44)|realOffset 被客户端误判为无更多历史。
	low := multiPartOffsetMask
	if off > 0 && off < multiPartOffsetMask {
		low = off
	}
	return (int64(partIdx+1) << multiPartOffsetBits) | low
}

func decodeMultiPartCursor(cur int64) (partIdx int, off int64, ok bool) {
	hi := cur >> multiPartOffsetBits
	if hi <= 0 {
		return 0, 0, false
	}
	low := cur & multiPartOffsetMask
	if low == multiPartOffsetMask {
		low = 0
	}
	return int(hi - 1), low, true
}

func resolveHistoryPartPaths(ctx context.Context, idx *history.Index, s history.Session) []string {
	if len(s.Parts) >= 2 {
		out := make([]string, 0, len(s.Parts))
		for _, p := range s.Parts {
			if p != "" {
				out = append(out, p)
			}
		}
		if len(out) >= 2 {
			return out
		}
	}
	if idx == nil {
		return nil
	}
	paths, err := idx.ChatPartPaths(ctx, s)
	if err != nil || len(paths) < 2 {
		return nil
	}
	return paths
}

func (d *Daemon) readHistoryChatPage(ctx context.Context, idx *history.Index, s history.Session, limit int, before int64, budget history.ChatPageBudget) (history.ChatPage, error) {
	if limit <= 0 {
		limit = historyChatDefaultLimit
	}
	if limit > historyChatMaxLimit {
		limit = historyChatMaxLimit
	}
	if partPaths := resolveHistoryPartPaths(ctx, idx, s); len(partPaths) >= 2 {
		startPart := len(partPaths) - 1
		startOff := int64(0)
		if before > 0 {
			pi, off, ok := decodeMultiPartCursor(before)
			if !ok || pi < 0 || pi >= len(partPaths) {
				return history.ChatPage{}, nil
			}
			startPart, startOff = pi, off
		}
		chunks := make([][]history.ChatMessage, startPart+1)
		rem := limit
		remBudget := budget
		var nextBefore int64
		hasMore := false
		for pi := startPart; pi >= 0; pi-- {
			if budget.Units > 0 {
				if remBudget.Units <= 0 || remBudget.MaxRaw <= 0 {
					break
				}
			} else if rem <= 0 {
				break
			}
			off := int64(0)
			if pi == startPart {
				off = startOff
			}
			page, perr := history.ReadChatTailBudget(s.Agent, s.ID, partPaths[pi], rem, off, remBudget)
			if perr != nil || len(page.Messages) == 0 {
				continue
			}
			d.signChatMessages(s.Agent, s.ID, partPaths[pi], page.Messages)
			prefix := fmt.Sprintf("p%d:", pi)
			for mi := range page.Messages {
				page.Messages[mi].ID = prefix + page.Messages[mi].ID
			}
			chunks[pi] = page.Messages
			if budget.Units > 0 {
				remBudget.Units -= history.ChatVisibleUnits(page.Messages, remBudget.StepCap)
				remBudget.MaxRaw -= len(page.Messages)
			} else {
				rem -= len(page.Messages)
			}
			if page.HasMore && page.BeforeOffset > 0 {
				hasMore = true
				nextBefore = encodeMultiPartCursor(pi, page.BeforeOffset)
				break
			}
			exhausted := rem <= 0
			if budget.Units > 0 {
				exhausted = remBudget.Units <= 0 || remBudget.MaxRaw <= 0
			}
			if pi > 0 && exhausted {
				hasMore = true
				nextBefore = encodeMultiPartCursor(pi-1, 0)
			}
		}
		var combined []history.ChatMessage
		for _, ch := range chunks {
			combined = append(combined, ch...)
		}
		return history.ChatPage{
			Messages:     combined,
			BeforeOffset: nextBefore,
			HasMore:      hasMore,
		}, nil
	}
	page, err := history.ReadChatTailBudget(s.Agent, s.ID, s.Path, limit, before, budget)
	if err == nil {
		d.signChatMessages(s.Agent, s.ID, s.Path, page.Messages)
	}
	return page, err
}

// sessionRunning 找正在运行这个 agent 会话的终端，避免同一会话开两个。
func (d *Daemon) sessionRunning(s history.Session) *session {
	return d.runningAgentSession(s.Agent, s.ID)
}

func (d *Daemon) runningAgentSession(agentName, sid string) *session {
	if agentName == "" || sid == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.terms {
		if t.agentName() == agentName && t.Running() && t.Agent().SessionID == sid {
			return t
		}
	}
	return nil
}

type liveSessionKey struct {
	agent string
	sid   string
}

func normalizeHistoryAgent(name string) string {
	if name == "cursor" {
		return "grok"
	}
	return name
}

func (d *Daemon) liveOverlayTitles() map[liveSessionKey]string {
	var out map[liveSessionKey]string
	d.history.mu.Lock()
	if len(d.history.pendingTitles) > 0 {
		out = maps.Clone(d.history.pendingTitles)
	}
	d.history.mu.Unlock()
	d.mu.Lock()
	for _, t := range d.terms {
		if !t.Running() {
			continue
		}
		st := t.Agent()
		// Claude 改名后要等下一条消息才经 hook 落盘；交出前由运行态直接覆盖历史展示，
		// 已交出或已原生落盘的会话交还给索引，避免遮住之后在 agent 内部做的 /rename。
		if !st.TitlePending || st.SessionID == "" || st.Title == "" {
			continue
		}
		ag := normalizeHistoryAgent(t.agentName())
		if ag == "" {
			continue
		}
		if out == nil {
			out = map[liveSessionKey]string{}
		}
		out[liveSessionKey{agent: ag, sid: st.SessionID}] = st.Title
	}
	d.mu.Unlock()
	return out
}

func applyLiveTitle(s *history.Session, live map[liveSessionKey]string) {
	if s == nil || len(live) == 0 {
		return
	}
	if t := live[liveSessionKey{agent: normalizeHistoryAgent(s.Agent), sid: s.ID}]; t != "" {
		s.Title = t
	}
	for i := range s.Children {
		applyLiveTitle(&s.Children[i], live)
	}
}

func (d *Daemon) overlayLiveSessionTitles(ss []history.Session) {
	live := d.liveOverlayTitles()
	if len(live) == 0 {
		return
	}
	for i := range ss {
		applyLiveTitle(&ss[i], live)
	}
}

func (d *Daemon) overlayLiveHitTitles(hits []history.Hit) {
	live := d.liveOverlayTitles()
	if len(live) == 0 {
		return
	}
	for i := range hits {
		applyLiveTitle(&hits[i].Session, live)
	}
}

func (d *Daemon) overlayLiveSessionTitle(s *history.Session) {
	live := d.liveOverlayTitles()
	if len(live) == 0 {
		return
	}
	applyLiveTitle(s, live)
}

func (d *Daemon) setHistorySessionTitle(ctx context.Context, agentName, sid, title string) (bool, error) {
	dbPath := HistoryDBPath(d.cfg.Home)
	if _, err := os.Stat(dbPath); err != nil {
		return false, nil
	}
	idx, err := history.Open(dbPath)
	if err != nil {
		return false, err
	}
	defer idx.Close()
	return idx.SetSessionTitle(ctx, agentName, sid, title)
}

// syncHistorySessionTitle 在 posse session title 成功后立刻同步 history.db 并推进 HistoryGen，
// 让侧边历史与历史页不必等 15 秒刷新周期；未入库的新会话或索引并发进行时记下待补写并补一轮增量索引。
func (d *Daemon) syncHistorySessionTitle(ctx context.Context, agentName, sid, title string) {
	if sid == "" || title == "" {
		return
	}
	key := liveSessionKey{agent: normalizeHistoryAgent(agentName), sid: sid}
	updated, err := d.setHistorySessionTitle(ctx, agentName, sid, title)
	if err != nil {
		log.Printf("history set session title: %v", err)
	}
	h := &d.history
	h.mu.Lock()
	running := h.running != nil
	if !updated || running {
		if h.pendingTitles == nil {
			h.pendingTitles = map[liveSessionKey]string{}
		}
		h.pendingTitles[key] = title
	} else {
		delete(h.pendingTitles, key)
	}
	if updated || h.idx != nil {
		h.gen++
	}
	h.mu.Unlock()
	if (!updated || running) && (d.cfg.HistoryRoots != nil || d.launcher.Exe != "") {
		d.pokeHistory()
	}
}

// syncPendingTitlesToHistory 在一轮增量索引完成后，把刚改名时尚未入库或与索引并发的会话标题补写进 history.db。
func (d *Daemon) syncPendingTitlesToHistory(ctx context.Context) {
	h := &d.history
	h.mu.Lock()
	if len(h.pendingTitles) == 0 {
		h.mu.Unlock()
		return
	}
	pending := maps.Clone(h.pendingTitles)
	h.mu.Unlock()

	dbPath := HistoryDBPath(d.cfg.Home)
	if _, err := os.Stat(dbPath); err != nil {
		return
	}
	idx, err := history.Open(dbPath)
	if err != nil {
		return
	}
	defer idx.Close()

	var applied []liveSessionKey
	for k, title := range pending {
		ok, err := idx.SetSessionTitle(ctx, k.agent, k.sid, title)
		if err != nil {
			log.Printf("history sync pending title: %v", err)
			continue
		}
		if ok {
			applied = append(applied, k)
		}
	}
	if len(applied) == 0 {
		return
	}
	h.mu.Lock()
	for _, k := range applied {
		if h.pendingTitles[k] == pending[k] {
			delete(h.pendingTitles, k)
		}
	}
	h.mu.Unlock()
}

type historyResumeParams struct {
	Session   string `json:"session"`
	Path      string `json:"path"`
	Workspace string `json:"workspace"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
}

type historyResumeResult struct {
	terminalInfo
	// AlreadyOpen 为真表示会话已经在这个终端里运行，没有新开
	AlreadyOpen bool `json:"alreadyOpen,omitempty"`
}

func (d *Daemon) historyResume(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryWrite(ctx); err != nil {
		return nil, err
	}
	// 和待恢复终端、历史删除共用边界，检查运行状态后不能插入另一条恢复。
	d.restoreMu.Lock()
	locked := true
	defer func() {
		if locked {
			d.restoreMu.Unlock()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var p historyResumeParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	var s history.Session
	var err error
	if p.Path != "" {
		s, err = d.findHistoryPath(ctx, p.Path)
	} else {
		s, err = d.findHistorySession(ctx, p.Session)
	}
	if err != nil {
		return nil, err
	}
	if p.Path != "" && p.Session != "" && s.ID != p.Session {
		return nil, rpc.Errorf(rpc.CodeConflict, "session file no longer matches the selected session")
	}
	if history.IsCursorIDEChat(s.Path) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "Cursor IDE chats can't be resumed in a terminal; open them in Cursor")
	}
	if db, _, ok := history.OpenCodeSource(s.Path); ok {
		if _, err := os.Stat(db); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(s.Path); err != nil {
		return nil, err
	}
	if t := d.sessionRunning(s); t != nil {
		return historyResumeResult{terminalInfo: d.terminalInfo(t), AlreadyOpen: true}, nil
	}
	dir := s.Cwd
	fromPosse := dir == "" && s.Agent == "antigravity" && p.Workspace == ""
	if fromPosse {
		dir, err = d.store.AntigravitySessionDir(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(dir) {
			dir = ""
		}
	}
	if dir != "" {
		// 没留下文件的聊天文件夹在聊天结束时删掉了，恢复时建回来
		if _, err := os.Stat(dir); os.IsNotExist(err) && d.isChatFolder(dir) {
			os.Mkdir(dir, 0o755)
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			if !fromPosse {
				return nil, rpc.Errorf(rpc.CodeConflict, "the session's directory %s no longer exists", dir)
			}
			dir = ""
		}
	}
	var ws store.Workspace
	switch {
	case p.Workspace != "":
		ws, err = d.workspace(p.Workspace)
	case dir == "":
		err = rpc.Errorf(rpc.CodeWorkspaceRequired, "the session has no recorded directory; pass a workspace")
	default:
		// 会话目录所在的工作区；没有时由调用方决定是否把目录加成项目
		ws, err = d.currentWorkspace("", dir)
		var re *rpc.Error
		if fromPosse && errors.As(err, &re) && re.Code == rpc.CodeNotFound {
			err = rpc.Errorf(rpc.CodeWorkspaceRequired, "the session has no recorded directory; pass a workspace")
		}
	}
	if err != nil {
		return nil, err
	}
	if err := d.checkEnabled(s.Agent); err != nil {
		return nil, err
	}
	// 完成显式工作区、目录与启用校验后，若目标工作区已有同 Agent + 同会话 ID（且目录一致）的固定休眠终端，优先原地唤醒。
	if s.Agent != "" && s.ID != "" {
		if parked, perr := d.store.ParkedTerminals(ws.ID); perr == nil {
			for _, pt := range parked {
				if pt.Agent == s.Agent && pt.SessionID == s.ID && (dir == "" || pt.Cwd == "" || samePath(pt.Cwd, dir)) {
					locked = false
					d.restoreMu.Unlock()
					revived, rerr := d.resumeParkedTerminal(ctx, pt.ID, p.Cols, p.Rows)
					if rerr != nil {
						var re *rpc.Error
						if errors.As(rerr, &re) && re.Code == rpc.CodeConflict {
							if live := d.sessionRunning(s); live != nil {
								return historyResumeResult{terminalInfo: d.terminalInfo(live), AlreadyOpen: true}, nil
							}
						}
						return nil, rerr
					}
					return historyResumeResult{terminalInfo: d.terminalInfo(revived)}, nil
				}
			}
		}
	}
	launchModel := agent.NormalizeResumeModel(s.Agent, s.Model, s.Effort, nil)
	l, err := d.launcher.ResumeWithModel(s.Agent, s.ID, dir, launchModel)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	// 聊天会话回到它自己的子文件夹：关掉时按它清理，从它派出的 worker 也放进去
	var cwd string
	if d.isChatFolder(dir) {
		cwd = dir
	}
	t, err := d.launchTerminal(ws, l.Argv, s.Agent, p.Cols, p.Rows, store.Terminal{Cwd: cwd, Model: launchModel.Name, Effort: launchModel.Effort, Fast: launchModel.Fast})
	if err != nil {
		return nil, err
	}
	// 只记会话 ID 的情况：codex 改状态的第一个 hook 要到第一轮对话才来，先显示"启动中"就会一直停在那里
	st := host.AgentState{Status: agent.StatusStarting, SessionID: s.ID, At: time.Now()}
	if s.Agent == "codex" || s.Agent == "antigravity" {
		st.Status = ""
	}
	t.SetAgent(st)
	return historyResumeResult{terminalInfo: d.terminalInfo(t)}, nil
}

type historyIndexParams struct {
	// Wait 为真时等更新完成再返回
	Wait bool `json:"wait"`
}

func (d *Daemon) historyIndexNow(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	var p historyIndexParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	wait := time.Duration(0)
	if p.Wait {
		wait = 30 * time.Minute
	}
	indexing := d.refreshHistory(ctx, true, wait)
	return d.historyStatus(ctx, indexing), nil
}
