package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	hostProxyMaxEntries    = 4
	hostProxyIdleTTL       = 5 * time.Minute
	hostProxyHeartbeatFreq = 25 * time.Second
)

type hostProxyEntry struct {
	hostID      string
	host        remote.Host
	session     *remote.Session
	desktop     rpc.DesktopIdentity
	seq         atomic.Uint64
	lastUsed    time.Time
	stopBeat    context.CancelFunc
	releaseOnce sync.Once
}

func (e *hostProxyEntry) close() {
	e.releaseOnce.Do(func() {
		if e.stopBeat != nil {
			e.stopBeat()
		}
		if e.session != nil {
			if e.desktop.ClientID != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = rpc.Call(ctx, e.session.Socket, "desktop.release", e.desktop, nil)
				cancel()
			}
			e.session.Close()
		}
	})
}

// hostProxyPool 在本机常驻进程内维护跨主机 CLI 代理连接池：
// 统一复用连接、强制以 Concurrent 模式持租约、本机按 peerPID 门控只读/worker 写操作，
// 并确保 SSH 与 Direct QUIC 遵循同一份 desktop.call 白名单。
type hostProxyPool struct {
	mu      sync.Mutex
	closed  bool
	entries map[string]*hostProxyEntry
	// connectFn 供单测注入无网络假远端；为空时走 remote.Connect。
	connectFn func(ctx context.Context, h remote.Host, opts remote.Options) (*remote.Session, error)
}

func (p *hostProxyPool) Close() {
	p.mu.Lock()
	p.closed = true
	old := p.entries
	p.entries = nil
	p.mu.Unlock()
	for _, e := range old {
		e.close()
	}
}

func (p *hostProxyPool) evict(hostID string, target *hostProxyEntry) {
	p.mu.Lock()
	if cur, ok := p.entries[hostID]; ok && (target == nil || cur == target) {
		delete(p.entries, hostID)
		p.mu.Unlock()
		cur.close()
		return
	}
	p.mu.Unlock()
}

func (p *hostProxyPool) getOrConnect(ctx context.Context, home string, h remote.Host) (*hostProxyEntry, error) {
	now := time.Now()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down")
	}
	if p.entries == nil {
		p.entries = map[string]*hostProxyEntry{}
	}
	// 先回收过期的空闲条目
	var expired []*hostProxyEntry
	for id, e := range p.entries {
		if now.Sub(e.lastUsed) > hostProxyIdleTTL {
			delete(p.entries, id)
			expired = append(expired, e)
		}
	}
	if cur, ok := p.entries[h.ID]; ok {
		if cur.host.SameConnection(h) && isSessionAlive(cur.session) {
			cur.lastUsed = now
			p.mu.Unlock()
			for _, ex := range expired {
				ex.close()
			}
			return cur, nil
		}
		delete(p.entries, h.ID)
		expired = append(expired, cur)
	}
	connectFn := p.connectFn
	p.mu.Unlock()
	for _, ex := range expired {
		ex.close()
	}
	if connectFn == nil {
		connectFn = remote.Connect
	}

	opts := remote.Options{
		LocalHome: home,
		Required:  []string{"rpc.v1"},
		// 后台代理由本机 daemon 发起，绝不交互式阻塞等待 SSH 口令，认证失败直接返回 host_auth_required
		Prompt: nil,
	}
	s, err := connectFn(ctx, h, opts)
	if err != nil {
		return nil, classifyHostConnectError(err)
	}
	if !slices.Contains(s.Info.Features, "desktop.concurrent.v1") {
		s.Close()
		return nil, rpc.Errorf(rpc.CodeHostUnreachable, "remote host %q does not support concurrent desktop sessions (desktop.concurrent.v1)", h.Name)
	}
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	cid := "proxy_" + hex.EncodeToString(buf[:])
	var st rpc.DesktopState
	if err := rpc.Call(ctx, s.Socket, "desktop.take", rpc.DesktopRequest{
		InstanceID: s.Info.InstanceID,
		ClientID:   cid,
		Label:      "posse-host-proxy",
		Concurrent: true,
	}, &st); err != nil {
		s.Close()
		return nil, classifyHostCallError(err)
	}

	hbCtx, hbCancel := context.WithCancel(context.Background())
	entry := &hostProxyEntry{
		hostID:   h.ID,
		host:     h,
		session:  s,
		desktop:  st.Identity(cid),
		lastUsed: time.Now(),
		stopBeat: hbCancel,
	}

	go func() {
		tick := time.NewTicker(hostProxyHeartbeatFreq)
		defer tick.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-tick.C:
				hctx, cancel := context.WithTimeout(hbCtx, 5*time.Second)
				err := rpc.Call(hctx, entry.session.Socket, "desktop.heartbeat", entry.desktop, nil)
				cancel()
				if err != nil {
					p.evict(entry.hostID, entry)
					return
				}
			}
		}
	}()

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		entry.close()
		return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down")
	}
	var evicted []*hostProxyEntry
	if prev, ok := p.entries[h.ID]; ok {
		evicted = append(evicted, prev)
	}
	p.entries[h.ID] = entry
	for len(p.entries) > hostProxyMaxEntries {
		var oldestID string
		var oldest *hostProxyEntry
		for id, cand := range p.entries {
			if id == h.ID {
				continue
			}
			if oldest == nil || cand.lastUsed.Before(oldest.lastUsed) {
				oldestID, oldest = id, cand
			}
		}
		if oldest == nil {
			break
		}
		delete(p.entries, oldestID)
		evicted = append(evicted, oldest)
	}
	p.mu.Unlock()
	for _, ev := range evicted {
		ev.close()
	}
	return entry, nil
}

func isSessionAlive(s *remote.Session) bool {
	if s == nil {
		return false
	}
	if done := s.Done(); done != nil {
		select {
		case <-done:
			return false
		default:
		}
	}
	return s.Socket != ""
}

// hostCallAllowed 检查目标方法是否允许经由 host.call 代理到远端：
// 严格限定在 rpc.DesktopMethod 白名单内，且额外排除敏感/本机专属方法。
func hostCallAllowed(method string) (write, allowed bool) {
	switch method {
	case "mobile.pair", "workspace.current", "wol.relay", "server.autostart.set", "desk.openSettings",
		"plugin.setHold", "plugin.reclaim", "plugin.surfaceInput", "plugin.surfaceAction", "plugin.surfaceViewers",
		"permission.decide", "session.chat.page", "session.chat.pending", "session.chat.send", "session.chat.context", "session.chat.permission":
		return false, false
	}
	if strings.HasPrefix(method, "desk.watch.") {
		return false, false
	}
	return rpc.DesktopMethod(method)
}

// stripLocalCaller 剥离 params 中的本机 caller 字段，避免本机 POSSE_TERMINAL_ID 串入远端身份判定。
func stripLocalCaller(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	if _, has := obj["caller"]; !has {
		return raw
	}
	delete(obj, "caller")
	cleaned, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return cleaned
}

func classifyHostConnectError(err error) error {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "permission denied") ||
		strings.Contains(msg, "authentication") ||
		strings.Contains(msg, "passphrase") ||
		strings.Contains(msg, "host key verification") ||
		strings.Contains(msg, "publickey") {
		return rpc.Errorf(rpc.CodeHostAuthRequired, "%v", err)
	}
	return rpc.Errorf(rpc.CodeHostUnreachable, "%v", err)
}

func classifyHostCallError(err error) error {
	var re *rpc.Error
	if errors.As(err, &re) {
		if re.Code == rpc.CodeUnknown && strings.Contains(re.Message, "not available through the desktop connection") {
			return rpc.Errorf(rpc.CodeMethodNotRemote, "%s", re.Message)
		}
		return re
	}
	if errors.Is(err, rpc.ErrNoResponse) {
		return rpc.Errorf(rpc.CodeHostUnreachable, "%v", err)
	}
	return rpc.Errorf(rpc.CodeHostUnreachable, "%v", err)
}

type hostCallParams struct {
	Host   string          `json:"host"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	Caller string          `json:"caller,omitempty"`
}

// hostCall 由本机常驻进程代表 CLI 将请求经 desktop.call 白名单安全转发至指定远端主机。
func (d *Daemon) hostCall(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeRPC[hostCallParams](raw)
	if err != nil {
		return nil, err
	}
	hostSel := strings.TrimSpace(p.Host)
	method := strings.TrimSpace(p.Method)
	if hostSel == "" || method == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "host and method are required")
	}
	write, allowed := hostCallAllowed(method)
	if !allowed {
		return nil, rpc.Errorf(rpc.CodeMethodNotRemote, "method %q is not available through --host", method)
	}
	if strings.HasPrefix(method, "history.") || strings.HasPrefix(method, "session.chat.") {
		if err := d.authorizeTerminalHistoryCaller(ctx, p.Caller); err != nil {
			return nil, err
		}
	}
	// 本机写门禁：识别调用方只读会话或受限/角色终端，在发往远端前即拦截写操作
	if write {
		if method == "project.trust_setup" {
			if err := d.deskRejectTerminalPeer(ctx, method); err != nil {
				return nil, err
			}
		}
		info, rerr := d.resolveBotCaller(ctx, p.Caller)
		if rerr != nil {
			return nil, rerr
		}
		if info.IsReadOnly {
			return nil, rpc.Errorf(rpc.CodePermissionDenied, "read-only session cannot execute remote write %q", method)
		}
		if info.Trust == store.TrustExternal || info.IsWorker || info.IsLark || info.IsSchedule || info.BotID != "" {
			return nil, rpc.Errorf(rpc.CodePermissionDenied, "worker terminal %s cannot execute remote write %q", info.TerminalID, method)
		}
	}

	h, err := remote.Find(d.cfg.Home, hostSel)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "remote host %q not found: %v", hostSel, err)
	}
	entry, err := d.hostProxy.getOrConnect(ctx, d.cfg.Home, h)
	if err != nil {
		return nil, err
	}

	req := rpc.DesktopCall{
		Desktop: entry.desktop,
		Method:  method,
		Params:  stripLocalCaller(p.Params),
	}
	if write {
		req.Sequence = entry.seq.Add(1)
	}

	var result json.RawMessage
	err = rpc.Call(ctx, entry.session.Socket, "desktop.call", req, &result)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			if re.Code == rpc.CodeReadOnly {
				d.hostProxy.evict(h.ID, entry)
			}
			// 写操作遇到 outcome_unknown 绝不自动重试，原样返回给调用方
			if write && re.Code == rpc.CodeOutcomeUnknown {
				return nil, re
			}
			return nil, classifyHostCallError(re)
		}
		d.hostProxy.evict(h.ID, entry)
		if write && errors.Is(err, rpc.ErrNoResponse) {
			return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "connection closed during remote write %q; outcome is unknown", method)
		}
		return nil, fmt.Errorf("%w", classifyHostCallError(err))
	}
	if len(result) == 0 {
		return json.RawMessage("null"), nil
	}
	return result, nil
}
