package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/term"
)

const (
	agentModelsCacheTTL    = 10 * time.Minute
	agentModelsErrCacheTTL = 30 * time.Second
	agentModelsFetchWait   = 15 * time.Second
)

type cachedModelList struct {
	list    agent.ModelList
	expires time.Time
}

type inflightModelFetch struct {
	done       chan struct{}
	cancel     context.CancelFunc
	waiters    int
	background bool
	gen        uint64
	refresh    bool
	res        agent.ModelList
}

type agentModelsState struct {
	mu              sync.Mutex
	saveMu          sync.Mutex
	loaded          bool
	closed          bool
	cache           map[string]cachedModelList
	lastGood        map[string]agent.ModelList
	cacheGen        map[string]uint64
	nextGen         map[string]uint64
	inflight        map[string]*inflightModelFetch
	inflightRefresh map[string]*inflightModelFetch
}

func isStaticModelFallback(name string, list agent.ModelList) bool {
	return name == "claude" && list.Source == "static"
}

// closeModels 在常驻进程退出或交接时取消全部在途模型查询并禁止后续写盘，避免跨代覆盖 models.json。
func (d *Daemon) closeModels() {
	s := &d.models
	s.mu.Lock()
	s.closed = true
	for name, c := range s.inflight {
		c.cancel()
		delete(s.inflight, name)
	}
	for name, c := range s.inflightRefresh {
		c.cancel()
		delete(s.inflightRefresh, name)
	}
	s.mu.Unlock()
}

func (d *Daemon) modelsFilePath() string {
	if d.cfg.Home == "" {
		return ""
	}
	return filepath.Join(d.cfg.Home, "models.json")
}

// loadLastGoodLocked 首次访问时从 $POSSE_HOME/models.json 载入上次成功目录，
// 让常驻进程重启或无损交接后首次点开菜单也能立刻展示可用模型，同时在后台静默刷新。
func (d *Daemon) loadLastGoodLocked() {
	s := &d.models
	if s.loaded {
		return
	}
	s.loaded = true
	path := d.modelsFilePath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var saved map[string]agent.ModelList
	if err := json.Unmarshal(data, &saved); err != nil {
		return
	}
	for k, v := range saved {
		rawKey := strings.ToLower(strings.TrimSpace(k))
		if rawKey == "cursor" || rawKey == "cursor-agent" || rawKey == "cursoragent" {
			continue
		}
		name := agent.NormalizeName(k)
		if name == "" || v.Error != "" || isStaticModelFallback(name, v) || len(v.Models) == 0 {
			continue
		}
		// 跳过升级前旧版 `grok models` 落盘的扁平 CLI 列表，避免冷启动首查盖住结构化的 models_cache.json。
		if name == "grok" && v.Source != "cache" {
			continue
		}
		if s.lastGood == nil {
			s.lastGood = map[string]agent.ModelList{}
		}
		if _, exists := s.lastGood[name]; !exists {
			v.Agent = name
			s.lastGood[name] = v
		}
	}
}

func (d *Daemon) saveLastGood() {
	path := d.modelsFilePath()
	if path == "" {
		return
	}
	s := &d.models
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.Lock()
	if s.closed || d.exiting.Load() || d.handoff.handedOff() {
		s.mu.Unlock()
		return
	}
	snap := make(map[string]agent.ModelList, len(s.lastGood))
	maps.Copy(snap, s.lastGood)
	s.mu.Unlock()
	if len(snap) == 0 {
		return
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(d.cfg.Home, "models-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	s.mu.Lock()
	stopped := s.closed || d.exiting.Load() || d.handoff.handedOff()
	s.mu.Unlock()
	if stopped {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
	}
}

func (d *Daemon) startModelFetchLocked(name string, isRefresh, background bool) *inflightModelFetch {
	s := &d.models
	if s.inflight == nil {
		s.inflight = map[string]*inflightModelFetch{}
	}
	if s.inflightRefresh == nil {
		s.inflightRefresh = map[string]*inflightModelFetch{}
	}
	if s.nextGen == nil {
		s.nextGen = map[string]uint64{}
	}
	if s.cacheGen == nil {
		s.cacheGen = map[string]uint64{}
	}
	fetchCtx, cancel := context.WithTimeout(context.Background(), agentModelsFetchWait)
	s.nextGen[name]++
	myGen := s.nextGen[name]
	waiters := 1
	if background {
		waiters = 0
	}
	call := &inflightModelFetch{
		done:       make(chan struct{}),
		cancel:     cancel,
		waiters:    waiters,
		background: background,
		gen:        myGen,
		refresh:    isRefresh,
	}
	if isRefresh {
		s.inflightRefresh[name] = call
	} else {
		s.inflight[name] = call
	}
	go func(c *inflightModelFetch, fctx context.Context) {
		defer c.cancel()
		res := d.queryAgentModels(fctx, name)
		savedGood := false
		s.mu.Lock()
		c.res = res
		if c.refresh {
			if s.inflightRefresh[name] == c {
				delete(s.inflightRefresh, name)
			}
		} else {
			if s.inflight[name] == c {
				delete(s.inflight, name)
			}
		}
		// 仅在未被主动取消、进程未退出且代次不落后于当前缓存时写入，避免旧查询覆盖刷新结果
		if !s.closed && !d.exiting.Load() && !d.handoff.handedOff() &&
			(fctx.Err() == nil || fctx.Err() == context.DeadlineExceeded) && c.gen >= s.cacheGen[name] {
			if s.cache == nil {
				s.cache = map[string]cachedModelList{}
			}
			staticFB := isStaticModelFallback(name, res)
			ttl := agentModelsCacheTTL
			if res.Error != "" || staticFB {
				ttl = agentModelsErrCacheTTL
			}
			s.cache[name] = cachedModelList{list: res, expires: time.Now().Add(ttl)}
			s.cacheGen[name] = c.gen
			if res.Error == "" && !staticFB && len(res.Models) > 0 {
				if s.lastGood == nil {
					s.lastGood = map[string]agent.ModelList{}
				}
				s.lastGood[name] = res
				savedGood = true
			}
		}
		close(c.done)
		s.mu.Unlock()
		if savedGood {
			d.saveLastGood()
		}
	}(call, fetchCtx)
	return call
}

// cachedAgentModels 返回缓存中的模型目录：优先未过期真实目录，否则回退最近一次成功目录；
// 若目录来自磁盘或已过期且不在错误退避期内，顺带触发非阻塞后台刷新以防配置变更后持续陈旧。
func (d *Daemon) cachedAgentModels(agentName string) (agent.ModelList, bool) {
	name := agent.NormalizeName(agentName)
	s := &d.models
	s.mu.Lock()
	defer s.mu.Unlock()
	d.loadLastGoodLocked()
	inFreshBackoff := false
	if s.cache != nil {
		if c, ok := s.cache[name]; ok && time.Now().Before(c.expires) {
			if c.list.Error == "" && !isStaticModelFallback(name, c.list) && len(c.list.Models) > 0 {
				return c.list, true
			}
			inFreshBackoff = true
			if s.lastGood != nil {
				if lg, ok := s.lastGood[name]; ok && len(lg.Models) > 0 {
					return lg, true
				}
			}
			if c.list.Error == "" && len(c.list.Models) > 0 {
				return c.list, true
			}
		}
	}
	if s.lastGood != nil {
		if lg, ok := s.lastGood[name]; ok && len(lg.Models) > 0 {
			if !inFreshBackoff && !s.closed && !d.exiting.Load() && !d.handoff.handedOff() &&
				s.inflightRefresh[name] == nil && s.inflight[name] == nil &&
				agent.CanJoinDiscussion(name) && d.checkEnabled(name) == nil && d.agentInstalled(name) {
				d.startModelFetchLocked(name, false, true)
			}
			return lg, true
		}
	}
	return agent.ModelList{}, false
}

func (d *Daemon) agentModelsRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Agent   string `json:"agent"`
		Refresh bool   `json:"refresh,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	name := agent.NormalizeName(p.Agent)
	if name == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "agent is required")
	}
	return d.fetchAgentModels(ctx, name, p.Refresh), nil
}

func (d *Daemon) fetchAgentModels(ctx context.Context, name string, refresh bool) agent.ModelList {
	if !agent.CanJoinDiscussion(name) || d.checkEnabled(name) != nil || !d.agentInstalled(name) {
		return agent.ModelList{Agent: name}
	}

	s := &d.models
	s.mu.Lock()
	d.loadLastGoodLocked()
	if s.closed {
		s.mu.Unlock()
		return agent.ModelList{Agent: name, Error: context.Canceled.Error()}
	}

	if !refresh {
		if s.cache != nil {
			if c, ok := s.cache[name]; ok && time.Now().Before(c.expires) {
				if c.list.Error != "" || isStaticModelFallback(name, c.list) {
					if lg, ok := s.lastGood[name]; ok && len(lg.Models) > 0 {
						s.mu.Unlock()
						return lg
					}
				}
				s.mu.Unlock()
				return c.list
			}
		}
		// 缓存过期或刚重启从磁盘载入 lastGood 时：立刻返回上次成功目录（零转圈），同时后台静默刷新一次。
		if lg, ok := s.lastGood[name]; ok && len(lg.Models) > 0 {
			if s.inflightRefresh[name] == nil && s.inflight[name] == nil {
				d.startModelFetchLocked(name, false, true)
			}
			s.mu.Unlock()
			return lg
		}
	}

	var call *inflightModelFetch
	if refresh {
		call = s.inflightRefresh[name]
	} else {
		// 若已有更新的刷新在进行中，普通请求直接合流到该刷新请求
		if rf := s.inflightRefresh[name]; rf != nil {
			call = rf
		} else {
			call = s.inflight[name]
		}
	}
	if call == nil {
		call = d.startModelFetchLocked(name, refresh, false)
	} else {
		call.waiters++
	}
	s.mu.Unlock()

	select {
	case <-call.done:
		return call.res
	case <-ctx.Done():
		s.mu.Lock()
		call.waiters--
		if !call.background && call.waiters <= 0 {
			// 最后一位前景等待者取消时立刻摘除该查询，防止新请求误接到已取消的查询
			if call.refresh {
				if s.inflightRefresh[name] == call {
					delete(s.inflightRefresh, name)
				}
			} else {
				if s.inflight[name] == call {
					delete(s.inflight, name)
				}
			}
			call.cancel()
		}
		s.mu.Unlock()
		return agent.ModelList{Agent: name, Error: ctx.Err().Error()}
	}
}

func (d *Daemon) queryAgentModels(ctx context.Context, name string) agent.ModelList {
	home := d.agentDataHome()
	switch name {
	case "claude":
		return d.queryClaudeModels(ctx, home)
	case "codex":
		return agent.CodexModels(home)
	case "grok":
		// 2.x 的目录缓存带每个模型的思考深度和快速模式，没有时（1.x 或还没取过）退回 `grok models`
		if list := agent.GrokModels(home); len(list.Models) > 0 {
			return list
		}
		return d.queryCLIModels(ctx, name)
	case "antigravity":
		return d.queryCLIModels(ctx, name)
	case "opencode":
		return d.queryCLIModels(ctx, name)
	default:
		return agent.ModelList{Agent: name}
	}
}

func (d *Daemon) queryClaudeModels(ctx context.Context, home string) agent.ModelList {
	d.agents.mu.Lock()
	path := d.agents.path
	d.agents.mu.Unlock()
	if path == "" {
		path = os.Getenv("PATH")
	}
	cmdName := agent.Command["claude"]
	exe := agent.LookPathAfter(cmdName, path, agent.ShimDir(d.cfg.Home))
	if exe == "" {
		return agent.ClaudeModels(home)
	}
	out, stderr, err := runModelListCmd(ctx, exe, agent.ClaudeListModelsArgs(true), path, home, agent.ClaudeListModelsStdin)
	if err != nil && ctx.Err() == nil && strings.Contains(stderr+"\n"+out, agent.ClaudeEnterpriseMCPRefusal) {
		out, stderr, err = runModelListCmd(ctx, exe, agent.ClaudeListModelsArgs(false), path, home, agent.ClaudeListModelsStdin)
	}
	// 调用方主动取消时及时返回取消错误；内部探测超时或 CLI 失败则静默回退静态别名列表，确保启动器可用
	if ctx.Err() == context.Canceled {
		return agent.ModelList{Agent: "claude", Efforts: agent.DefaultEfforts("claude"), Error: ctx.Err().Error()}
	}
	if err == nil && ctx.Err() == nil {
		if models := agent.ParseClaudeListModels(out); len(models) > 0 {
			return agent.MergeClaudeUserSettings(models, home, "cli")
		}
	}
	return agent.ClaudeModels(home)
}

func (d *Daemon) queryCLIModels(ctx context.Context, name string) agent.ModelList {
	list := agent.ModelList{
		Agent:   name,
		Efforts: agent.DefaultEfforts(name),
		Source:  "cli",
	}
	d.agents.mu.Lock()
	path := d.agents.path
	d.agents.mu.Unlock()
	if path == "" {
		path = os.Getenv("PATH")
	}
	cmdName := agent.Command[name]
	if cmdName == "" {
		list.Error = fmt.Sprintf("unknown agent %q", name)
		return list
	}
	exe := agent.LookPathAfter(cmdName, path, agent.ShimDir(d.cfg.Home))
	if exe == "" {
		list.Error = fmt.Sprintf("%s not found in PATH", cmdName)
		return list
	}

	cliArgs := []string{"models"}
	if name == "opencode" {
		// 避免查询模型时顺手拉起全局后台 opencode service
		cliArgs = []string{"models", "--standalone"}
	}
	out, stderr, err := runModelListCmd(ctx, exe, cliArgs, path, d.agentDataHome(), "")
	if err != nil {
		if ctx.Err() != nil {
			list.Error = ctx.Err().Error()
			return list
		}
		msg := compactCLIError(stderr, out, err)
		list.Error = msg
		return list
	}

	switch name {
	case "antigravity":
		list.Models = agent.ParseAntigravityModels(out)
	case "grok":
		list.Models = agent.ParseGrokModels(out)
	case "opencode":
		home := d.agentDataHome()
		catalog := history.LoadOpenCodeCatalog(agent.OpenCodeDBPath(home))
		list = agent.EnrichOpenCodeModels(agent.ParseOpenCodeModels(out), catalog, agent.OpenCodeConfigDir(home), "cli")
	}
	for _, m := range agent.DisplayModels(list) {
		if m.Default {
			list.DefaultModel = m.ID
			break
		}
	}
	if len(list.Models) == 0 {
		list.Error = "no models returned by CLI"
	}
	return list
}

func compactCLIError(stderr, stdout string, err error) string {
	raw := strings.TrimSpace(stderr)
	if raw == "" {
		raw = strings.TrimSpace(stdout)
	}
	if raw == "" {
		return err.Error()
	}
	var lines []string
	for _, l := range strings.Split(raw, "\n") {
		l = strings.TrimSpace(l)
		if l != "" {
			lines = append(lines, l)
		}
	}
	msg := strings.Join(lines, " | ")
	if len(msg) > 240 {
		msg = msg[:237] + "..."
	}
	return msg
}

func runModelListCmd(ctx context.Context, exe string, args []string, path, home, stdin string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	// 子进程另开进程组或持有管道时，最多等 500ms 即收尾返回，避免永久卡在 stdout/stderr 拷贝
	cmd.WaitDelay = 500 * time.Millisecond
	env := term.Environ(nil)
	if path != "" {
		env = setEnvVar(env, "PATH", path)
	}
	if home != "" {
		env = setEnvVar(env, "HOME", home)
	}
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	// 主进程先退出但同组子进程仍持有输出管道时，WaitDelay 触发后显式清掉同组残留进程
	if cmd.Process != nil && (ctx.Err() != nil || err != nil) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return outBuf.String(), errBuf.String(), ctx.Err()
	}
	return outBuf.String(), errBuf.String(), err
}

func setEnvVar(env []string, key, val string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + val
			return env
		}
	}
	return append(env, prefix+val)
}
