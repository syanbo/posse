package ioscond

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"posse/plugins/ios/internal/iosdevice"
)

const (
	// SlowNetworkConditionID 是 Apple DTConditionInducerSupportService 提供的网络弱网条件类型标识。
	SlowNetworkConditionID = "SlowNetworkCondition"

	legacyDTServiceHub = "com.apple.instruments.remoteserver.DVTSecureSocketProxy"
)

// PresetSpec 描述 Posse 面向用户/Agent 暴露的 iOS 弱网预设及其对应的 Apple ConditionInducer 档案。
type PresetSpec struct {
	ID          string   `json:"id"`
	Aliases     []string `json:"aliases,omitempty"`
	ProfileID   string   `json:"profileId"`
	ProfileName string   `json:"profileName"`
	DownKBps    int      `json:"downKBps,omitempty"`
	UpKBps      int      `json:"upKBps,omitempty"`
	LatencyMs   int      `json:"latencyMs,omitempty"`
	DropPct     int      `json:"dropPct,omitempty"`
	DNSDelayMs  int      `json:"dnsDelayMs,omitempty"`
	Offline     bool     `json:"offline,omitempty"`
}

// ConditionProfile 表示设备上报的一条可选 ConditionInducer 档案。
type ConditionProfile struct {
	Identifier  string `json:"identifier"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConditionType 表示设备上报的一类系统条件（如 SlowNetworkCondition、ThermalCondition）。
type ConditionType struct {
	Identifier    string             `json:"identifier"`
	Name          string             `json:"name"`
	IsActive      bool               `json:"isActive"`
	ActiveProfile string             `json:"activeProfile,omitempty"`
	IsDestructive bool               `json:"isDestructive,omitempty"`
	IsInternal    bool               `json:"isInternal,omitempty"`
	Profiles      []ConditionProfile `json:"profiles,omitempty"`
}

// Status 描述指定 USB iPhone 当前生效的内核级弱网状态。
type Status struct {
	Active      bool   `json:"active"`
	Preset      string `json:"preset,omitempty"`
	ProfileID   string `json:"profileId,omitempty"`
	ProfileName string `json:"profileName,omitempty"`
	DownKBps    int    `json:"downKBps,omitempty"`
	UpKBps      int    `json:"upKBps,omitempty"`
	LatencyMs   int    `json:"latencyMs,omitempty"`
	DropPct     int    `json:"dropPct,omitempty"`
	DNSDelayMs  int    `json:"dnsDelayMs,omitempty"`
	Offline     bool   `json:"offline,omitempty"`
	FromUI      bool   `json:"fromUI,omitempty"`
}

var builtinPresets = []PresetSpec{
	{
		ID:          "4g_weak",
		Aliases:     []string{"4g", "dsl", "4g-weak"},
		ProfileID:   "SlowNetworkDSL",
		ProfileName: "DSL Network",
		DownKBps:    250,
		UpKBps:      32,
		LatencyMs:   5,
	},
	{
		ID:          "3g",
		ProfileID:   "SlowNetwork3GAverage",
		ProfileName: "3G Network - average",
		DownKBps:    98,
		UpKBps:      41,
		LatencyMs:   100,
	},
	{
		ID:          "edge",
		ProfileID:   "SlowNetworkEdgeBad",
		ProfileName: "Edge Network - poor",
		DownKBps:    30,
		UpKBps:      25,
		LatencyMs:   400,
		DropPct:     1,
	},
	{
		ID:          "2g",
		ProfileID:   "SlowNetwork2GRural",
		ProfileName: "2G Network - poor",
		DownKBps:    3,
		UpKBps:      2,
		LatencyMs:   650,
		DropPct:     2,
	},
	{
		ID:          "jitter",
		Aliases:     []string{"very_bad", "very-bad", "bad"},
		ProfileID:   "SlowNetworkVeryBadNetwork",
		ProfileName: "Very poor network",
		DownKBps:    125,
		UpKBps:      125,
		LatencyMs:   500,
		DropPct:     10,
	},
	{
		ID:          "dns",
		Aliases:     []string{"high_latency_dns", "high-latency-dns"},
		ProfileID:   "SlowNetworkHighLatencyDNS",
		ProfileName: "High Latency DNS",
		DNSDelayMs:  3000,
	},
	{
		ID:          "offline",
		Aliases:     []string{"100pct", "loss", "blackhole"},
		ProfileID:   "SlowNetwork100PctLoss",
		ProfileName: "100% packet loss",
		DropPct:     100,
		Offline:     true,
	},
}

// BuiltinPresets 返回所有内置弱网预设的副本。
func BuiltinPresets() []PresetSpec {
	out := make([]PresetSpec, len(builtinPresets))
	for i, p := range builtinPresets {
		cp := p
		if len(p.Aliases) > 0 {
			cp.Aliases = append([]string(nil), p.Aliases...)
		}
		out[i] = cp
	}
	return out
}

// ResolvePreset 将用户输入（预设名、别名或原生 SlowNetwork* 档案 ID）解析为目标规格；
// 若输入为关闭指令（off/none/disable/stop），返回 isOff=true。
func ResolvePreset(raw string) (PresetSpec, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return PresetSpec{}, false, errors.New("throttle preset is required (use off, 4g_weak, 3g, edge, 2g, jitter, dns, offline, or a SlowNetwork* profile ID)")
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "off", "none", "disable", "disabled", "stop", "reset":
		return PresetSpec{ID: "off"}, true, nil
	}
	for _, p := range builtinPresets {
		if lower == p.ID || strings.EqualFold(trimmed, p.ProfileID) {
			return p, false, nil
		}
		for _, alias := range p.Aliases {
			if lower == alias {
				return p, false, nil
			}
		}
	}
	// 允许透传任意原生 SlowNetwork* 档案 ID（如 SlowNetworkLTE、SlowNetwork3G、SlowNetwork2GUrban）。
	if strings.HasPrefix(trimmed, "SlowNetwork") && len(trimmed) > len("SlowNetwork") {
		return PresetSpec{
			ID:          trimmed,
			ProfileID:   trimmed,
			ProfileName: trimmed,
		}, false, nil
	}
	return PresetSpec{}, false, fmt.Errorf("unknown iOS throttle preset %q (available: off, 4g_weak, 3g, edge, 2g, jitter, dns, offline, or SlowNetwork* profile ID)", raw)
}

func presetForProfileID(profileID string) (PresetSpec, bool) {
	for _, p := range builtinPresets {
		if strings.EqualFold(p.ProfileID, profileID) {
			return p, true
		}
	}
	return PresetSpec{}, false
}

type condSession interface {
	List(ctx context.Context) ([]ConditionType, error)
	Enable(ctx context.Context, conditionID, profileID string) error
	Disable(ctx context.Context, conditionID string) error
	Closed() <-chan struct{}
	Close() error
}

type dtxCondSession struct {
	dtx   *dtxClient
	stack *uv6Stack
	ch    uint32
}

func (s *dtxCondSession) List(ctx context.Context) ([]ConditionType, error) {
	resp, err := s.dtx.call(ctx, s.ch, "availableConditionInducers", nil)
	if err != nil {
		return nil, err
	}
	if len(resp.Payload) == 0 {
		return nil, errors.New("empty ConditionInducer response")
	}
	return decodeCondTypes(resp.Payload[0])
}

func (s *dtxCondSession) Enable(ctx context.Context, conditionID, profileID string) error {
	var aux dtxAuxBuilder
	if err := aux.addArchived(conditionID); err != nil {
		return err
	}
	if err := aux.addArchived(profileID); err != nil {
		return err
	}
	_, err := s.dtx.call(ctx, s.ch, "enableConditionWithIdentifier:profileIdentifier:", &aux)
	return err
}

func (s *dtxCondSession) Disable(ctx context.Context, conditionID string) error {
	var aux dtxAuxBuilder
	if err := aux.addArchived(conditionID); err != nil {
		return err
	}
	_, err := s.dtx.call(ctx, s.ch, "disableConditionWithIdentifier:", &aux)
	return err
}

func (s *dtxCondSession) Closed() <-chan struct{} {
	return s.dtx.Closed()
}

func (s *dtxCondSession) Close() error {
	var firstErr error
	if s.dtx != nil {
		if err := s.dtx.Close(); err != nil {
			firstErr = err
		}
	}
	if s.stack != nil {
		if err := s.stack.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// connectConditionInducer 建立到设备 ConditionInducer 服务的 DTX 会话：
// iOS 17+ 优先走 CoreDeviceProxy + CDTunnel + 用户态 IPv6/TCP + RemoteXPC RSD；
// iOS 14–16 不存在 CoreDeviceProxy 时自动回退到经典 lockdownd DVTSecureSocketProxy。
func connectConditionInducer(ctx context.Context, udid string) (condSession, error) {
	const condCh uint32 = 1
	rawConn, err := iosdevice.StartLockdownService(ctx, udid, coreDeviceProxyService)
	if err != nil {
		if strings.Contains(err.Error(), "InvalidService") {
			legacyConn, lerr := iosdevice.StartLockdownService(ctx, udid, legacyDTServiceHub)
			if lerr != nil {
				return nil, fmt.Errorf("connect iOS ConditionInducer (%s fallback): %w", legacyDTServiceHub, lerr)
			}
			dtx := newDTXClient(legacyConn)
			stopLegacy := context.AfterFunc(ctx, func() { _ = legacyConn.Close() })
			rerr := dtx.requestChannel(ctx, condCh, conditionInducerChan)
			stopLegacy()
			if rerr != nil {
				_ = dtx.Close()
				return nil, fmt.Errorf("open ConditionInducer channel (legacy): %w", rerr)
			}
			return &dtxCondSession{dtx: dtx, ch: condCh}, nil
		}
		return nil, fmt.Errorf("connect iOS CoreDeviceProxy (ensure device is unlocked with Developer Mode enabled): %w", err)
	}

	stopCD := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	_ = rawConn.SetDeadline(time.Now().Add(10 * time.Second))
	params, err := exchangeCDTunnel(rawConn)
	_ = rawConn.SetDeadline(time.Time{})
	stopCD()
	if err != nil {
		_ = rawConn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}

	stack, err := newUV6Stack(rawConn, params.ClientParameters.Address, params.ServerAddress, params.ClientParameters.Mtu)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}

	rsdConn, err := stack.Dial(ctx, params.ServerRSDPort)
	if err != nil {
		_ = stack.Close()
		return nil, fmt.Errorf("dial iOS RSD port %d: %w", params.ServerRSDPort, err)
	}
	stopRSD := context.AfterFunc(ctx, func() { _ = stack.Close() })
	services, err := rsdHandshake(rsdConn)
	stopRSD()
	if err != nil {
		_ = stack.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("iOS RSD handshake: %w", err)
	}

	dtPort := services[dtServiceHubName]
	if dtPort == 0 {
		dtPort = services[dtServiceHubName+".shim.remote"]
	}
	if dtPort == 0 {
		_ = stack.Close()
		return nil, fmt.Errorf("%s not exposed by device (ensure Developer Disk Image is mounted and Developer Mode is enabled)", dtServiceHubName)
	}

	dtConn, err := stack.Dial(ctx, dtPort)
	if err != nil {
		_ = stack.Close()
		return nil, fmt.Errorf("dial %s on port %d: %w", dtServiceHubName, dtPort, err)
	}
	dtx := newDTXClient(dtConn)
	stopReq := context.AfterFunc(ctx, func() { _ = stack.Close() })
	reqErr := dtx.requestChannel(ctx, condCh, conditionInducerChan)
	stopReq()
	if reqErr != nil {
		_ = dtx.Close()
		_ = stack.Close()
		return nil, fmt.Errorf("open ConditionInducer channel: %w", reqErr)
	}
	return &dtxCondSession{dtx: dtx, stack: stack, ch: condCh}, nil
}

type activeDeviceSession struct {
	key    string
	udid   string
	sess   condSession
	status Status
}

// Manager 管理多台 USB iPhone 的 ConditionInducer 持久连接：
// iOS 将弱网条件生命周期绑定到 DTX 连接上，因此保持连接即保持限速，断开连接或进程退出即由 iOS 内核自动恢复网络。
type Manager struct {
	dial     func(ctx context.Context, udid string) (condSession, error)
	onChange func(udid string, st Status)

	mu       sync.Mutex
	stopGen  uint64
	sessions map[string]*activeDeviceSession
	opLocks  map[string]*sync.Mutex
}

// NewManager 创建一个新的 iOS 弱网条件管理器。
func NewManager(onChange func(udid string, st Status)) *Manager {
	return &Manager{
		dial:     connectConditionInducer,
		onChange: onChange,
		sessions: make(map[string]*activeDeviceSession),
		opLocks:  make(map[string]*sync.Mutex),
	}
}

func (m *Manager) deviceLock(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.opLocks[key]
	if !ok {
		l = &sync.Mutex{}
		m.opLocks[key] = l
	}
	return l
}

func (m *Manager) notify(udid string, st Status) {
	if m.onChange != nil {
		m.onChange(udid, st)
	}
}

// Status 返回本进程已知的设备弱网状态（零 I/O）。
func (m *Manager) Status(udid string) Status {
	key := iosdevice.NormalizeUDID(udid)
	m.mu.Lock()
	defer m.mu.Unlock()
	if ds := m.sessions[key]; ds != nil {
		return ds.status
	}
	return Status{}
}

// List 查询设备上全部可用的 ConditionInducer 条件类型与档案列表；若已有持久会话则直接复用。
func (m *Manager) List(ctx context.Context, udid string) ([]ConditionType, error) {
	key := iosdevice.NormalizeUDID(udid)
	opMu := m.deviceLock(key)
	opMu.Lock()

	var evicted bool
	m.mu.Lock()
	existing := m.sessions[key]
	m.mu.Unlock()
	if existing != nil && !isSessionClosed(existing.sess) {
		conds, err := existing.sess.List(ctx)
		if err == nil {
			opMu.Unlock()
			return conds, nil
		}
		// 仅因调用方取消/超时打断只读 List 时，绝不误杀设备正在生效的弱网会话。
		if ctx.Err() != nil && !isSessionClosed(existing.sess) {
			opMu.Unlock()
			return nil, err
		}
		evicted = m.evictSession(key, existing)
	} else if existing != nil {
		evicted = m.evictSession(key, existing)
	}

	sess, err := m.dial(ctx, udid)
	if err != nil {
		opMu.Unlock()
		if evicted {
			m.notify(udid, Status{})
		}
		return nil, err
	}
	conds, listErr := sess.List(ctx)
	_ = sess.Close()
	opMu.Unlock()
	if evicted {
		m.notify(udid, Status{})
	}
	return conds, listErr
}

// Enable 在目标 USB iPhone 上启用指定弱网预设（或原生 SlowNetwork* 档案 ID）；
// 若 presetOrProfile 为 off，则关闭弱网并释放隧道。
func (m *Manager) Enable(ctx context.Context, udid, presetOrProfile string, fromUI bool) (Status, error) {
	spec, isOff, err := ResolvePreset(presetOrProfile)
	if err != nil {
		return Status{}, err
	}
	if isOff {
		return m.Disable(ctx, udid, false)
	}

	key := iosdevice.NormalizeUDID(udid)
	opMu := m.deviceLock(key)
	opMu.Lock()
	st, notifyClear, err := m.enableLocked(ctx, key, udid, spec, fromUI)
	opMu.Unlock()

	if err != nil {
		if notifyClear {
			m.notify(udid, Status{})
		}
		return Status{}, err
	}
	m.notify(udid, st)
	return st, nil
}

func (m *Manager) enableLocked(ctx context.Context, key, udid string, spec PresetSpec, fromUI bool) (Status, bool, error) {
	var (
		ds          *activeDeviceSession
		created     bool
		notifyClear bool
	)

	m.mu.Lock()
	gen := m.stopGen
	existing := m.sessions[key]
	m.mu.Unlock()

	if existing != nil && !isSessionClosed(existing.sess) {
		ds = existing
	} else if existing != nil {
		if m.evictSession(key, existing) {
			notifyClear = true
		}
	}

	// 最多尝试一次：若复用的长连接刚好过期，则关闭重建再执行。
	for attempt := 0; attempt < 2; attempt++ {
		if ds == nil {
			sess, err := m.dial(ctx, udid)
			if err != nil {
				return Status{}, notifyClear, err
			}
			ds = &activeDeviceSession{
				key:  key,
				udid: udid,
				sess: sess,
			}
			created = true
		}

		conds, err := ds.sess.List(ctx)
		if err != nil {
			if ctx.Err() != nil && !created && !isSessionClosed(ds.sess) {
				return Status{}, notifyClear, err
			}
			if !created && attempt == 0 {
				if m.evictSession(key, ds) {
					notifyClear = true
				}
				ds = nil
				continue
			}
			if created {
				_ = ds.sess.Close()
			} else if m.evictSession(key, ds) {
				notifyClear = true
			}
			return Status{}, notifyClear, fmt.Errorf("query iOS ConditionInducer: %w", err)
		}

		netCond, prof, err := matchSlowNetworkProfile(conds, spec.ProfileID)
		if err != nil {
			if created {
				_ = ds.sess.Close()
			}
			return Status{}, notifyClear, err
		}

		// 若目标档案已由当前持久会话生效，直接更新来源标记即可，免去先关再开造成的短暂网络抖动。
		if !created && netCond.IsActive && strings.EqualFold(netCond.ActiveProfile, prof.Identifier) {
			st := buildStatus(spec, prof, fromUI)
			m.mu.Lock()
			if m.stopGen != gen || m.sessions[key] != ds || isSessionClosed(ds.sess) {
				m.mu.Unlock()
				return Status{}, notifyClear, errors.New("iOS ConditionInducer session closed during update")
			}
			ds.status = st
			m.mu.Unlock()
			return st, false, nil
		}

		// iOS ConditionInducer 不允许在已有活跃条件时直接切换到新档案（会报 NSCode=3），必须先显式禁用。
		disabledExisting := false
		if netCond.IsActive {
			if err := ds.sess.Disable(ctx, SlowNetworkConditionID); err != nil {
				if created {
					_ = ds.sess.Close()
				}
				return Status{}, notifyClear, fmt.Errorf("disable previous iOS condition before switch: %w", err)
			}
			disabledExisting = !created
		}

		if err := ds.sess.Enable(ctx, SlowNetworkConditionID, prof.Identifier); err != nil {
			if created {
				_ = ds.sess.Close()
			} else if disabledExisting {
				// 旧条件已在设备上被关闭，必须同步驱逐会话并通知 UI 恢复关闭态。
				if m.evictSession(key, ds) {
					notifyClear = true
				}
			}
			return Status{}, notifyClear, fmt.Errorf("enable iOS condition %s: %w", prof.Identifier, err)
		}

		st := buildStatus(spec, prof, fromUI)
		m.mu.Lock()
		if m.stopGen != gen || isSessionClosed(ds.sess) || (!created && m.sessions[key] != ds) {
			m.mu.Unlock()
			if created {
				_ = ds.sess.Close()
			}
			return Status{}, notifyClear, errors.New("iOS ConditionInducer session closed before activation completed")
		}
		ds.status = st
		m.sessions[key] = ds
		m.mu.Unlock()
		if created {
			go m.watchSession(ds)
		}
		return st, false, nil
	}
	return Status{}, notifyClear, errors.New("failed to establish iOS ConditionInducer session")
}

// Disable 关闭目标 USB iPhone 上的弱网模拟并断开持久化 DTX 隧道。
// 当 onlyIfFromUI 为 true 时（例如用户关闭投屏窗口），仅停止由界面开启的弱网，保留 CLI/Agent 开启的弱网。
func (m *Manager) Disable(ctx context.Context, udid string, onlyIfFromUI bool) (Status, error) {
	key := iosdevice.NormalizeUDID(udid)
	opMu := m.deviceLock(key)
	opMu.Lock()

	m.mu.Lock()
	ds := m.sessions[key]
	m.mu.Unlock()

	if ds != nil {
		if onlyIfFromUI && !ds.status.FromUI {
			st := ds.status
			opMu.Unlock()
			return st, nil
		}
		if !isSessionClosed(ds.sess) {
			dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = ds.sess.Disable(dctx, SlowNetworkConditionID)
			cancel()
		}
		m.evictSession(key, ds)
		opMu.Unlock()
		m.notify(udid, Status{})
		return Status{}, nil
	}

	if onlyIfFromUI {
		opMu.Unlock()
		return Status{}, nil
	}

	// 即使本进程未持有会话，显式执行 off 时也顺手检查并关闭设备上残留的 SlowNetworkCondition。
	sess, err := m.dial(ctx, udid)
	if err != nil {
		opMu.Unlock()
		return Status{}, err
	}
	conds, err := sess.List(ctx)
	if err != nil {
		_ = sess.Close()
		opMu.Unlock()
		return Status{}, err
	}
	for _, ct := range conds {
		if ct.Identifier == SlowNetworkConditionID && ct.IsActive {
			if err := sess.Disable(ctx, SlowNetworkConditionID); err != nil {
				_ = sess.Close()
				opMu.Unlock()
				return Status{}, err
			}
			break
		}
	}
	_ = sess.Close()
	opMu.Unlock()
	m.notify(udid, Status{})
	return Status{}, nil
}

// StopAll 在插件退出或停止所有会话时主动关闭全部设备上的弱网条件并释放隧道。
func (m *Manager) StopAll(ctx context.Context) {
	m.mu.Lock()
	m.stopGen++
	list := make([]*activeDeviceSession, 0, len(m.sessions))
	for k, ds := range m.sessions {
		list = append(list, ds)
		delete(m.sessions, k)
	}
	m.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	for _, ds := range list {
		if ds == nil || ds.sess == nil {
			continue
		}
		if !isSessionClosed(ds.sess) {
			dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = ds.sess.Disable(dctx, SlowNetworkConditionID)
			cancel()
		}
		_ = ds.sess.Close()
		m.notify(ds.udid, Status{})
	}
}

func (m *Manager) evictSession(key string, ds *activeDeviceSession) bool {
	m.mu.Lock()
	removed := false
	if m.sessions[key] == ds {
		delete(m.sessions, key)
		removed = true
	}
	m.mu.Unlock()
	if ds != nil && ds.sess != nil {
		_ = ds.sess.Close()
	}
	return removed
}

func (m *Manager) watchSession(ds *activeDeviceSession) {
	<-ds.sess.Closed()
	m.mu.Lock()
	removed := false
	if m.sessions[ds.key] == ds {
		delete(m.sessions, ds.key)
		removed = true
	}
	m.mu.Unlock()
	_ = ds.sess.Close()
	if removed {
		m.notify(ds.udid, Status{})
	}
}

func isSessionClosed(sess condSession) bool {
	if sess == nil {
		return true
	}
	select {
	case <-sess.Closed():
		return true
	default:
		return false
	}
}

func matchSlowNetworkProfile(conds []ConditionType, wantProfileID string) (ConditionType, ConditionProfile, error) {
	for _, ct := range conds {
		if ct.Identifier != SlowNetworkConditionID {
			continue
		}
		for _, p := range ct.Profiles {
			if strings.EqualFold(p.Identifier, wantProfileID) {
				return ct, p, nil
			}
		}
		return ct, ConditionProfile{}, fmt.Errorf("profile %q not available on this iOS device (run `posse ios throttle list` to inspect supported profiles)", wantProfileID)
	}
	return ConditionType{}, ConditionProfile{}, fmt.Errorf("%s is not available on this iOS device", SlowNetworkConditionID)
}

func buildStatus(spec PresetSpec, prof ConditionProfile, fromUI bool) Status {
	if matched, ok := presetForProfileID(prof.Identifier); ok {
		spec = matched
	}
	st := Status{
		Active:      true,
		Preset:      spec.ID,
		ProfileID:   prof.Identifier,
		ProfileName: prof.Name,
		DownKBps:    spec.DownKBps,
		UpKBps:      spec.UpKBps,
		LatencyMs:   spec.LatencyMs,
		DropPct:     spec.DropPct,
		DNSDelayMs:  spec.DNSDelayMs,
		Offline:     spec.Offline,
		FromUI:      fromUI,
	}
	if st.ProfileName == "" {
		st.ProfileName = spec.ProfileName
	}
	// 对透传的原生 SlowNetwork* 档案，从设备返回的 Description 中补全带宽/延迟/丢包规格。
	if st.DownKBps == 0 && st.UpKBps == 0 && st.LatencyMs == 0 && st.DropPct == 0 && st.DNSDelayMs == 0 && !st.Offline {
		parsed := parseProfileMetrics(prof.Description)
		st.DownKBps = parsed.DownKBps
		st.UpKBps = parsed.UpKBps
		st.LatencyMs = parsed.LatencyMs
		st.DropPct = parsed.DropPct
		st.DNSDelayMs = parsed.DNSDelayMs
		st.Offline = parsed.Offline
	}
	return st
}

var (
	reDownMbps = regexp.MustCompile(`(?i)Downlink Bandwidth:\s*([0-9.]+)\s*Mbps`)
	reUpMbps   = regexp.MustCompile(`(?i)Uplink Bandwidth:\s*([0-9.]+)\s*Mbps`)
	reDownLat  = regexp.MustCompile(`(?i)Downlink Latency:\s*([0-9.]+)\s*ms`)
	reDownLoss = regexp.MustCompile(`(?i)Downlink Packet Loss Ratio:\s*([0-9.]+)%`)
	reDNSDelay = regexp.MustCompile(`(?i)DNS Delay:\s*([0-9.]+)\s*ms`)
)

func parseProfileMetrics(desc string) PresetSpec {
	var spec PresetSpec
	if m := reDownMbps.FindStringSubmatch(desc); len(m) == 2 {
		if mbps, err := strconv.ParseFloat(m[1], 64); err == nil && mbps > 0 {
			spec.DownKBps = int(math.Round(mbps * 125))
		}
	}
	if m := reUpMbps.FindStringSubmatch(desc); len(m) == 2 {
		if mbps, err := strconv.ParseFloat(m[1], 64); err == nil && mbps > 0 {
			spec.UpKBps = int(math.Round(mbps * 125))
		}
	}
	if m := reDownLat.FindStringSubmatch(desc); len(m) == 2 {
		if ms, err := strconv.ParseFloat(m[1], 64); err == nil {
			spec.LatencyMs = int(math.Round(ms))
		}
	}
	if m := reDownLoss.FindStringSubmatch(desc); len(m) == 2 {
		if pct, err := strconv.ParseFloat(m[1], 64); err == nil {
			spec.DropPct = int(math.Round(pct))
			if pct >= 99.9 {
				spec.Offline = true
			}
		}
	}
	if m := reDNSDelay.FindStringSubmatch(desc); len(m) == 2 {
		if ms, err := strconv.ParseFloat(m[1], 64); err == nil {
			spec.DNSDelayMs = int(math.Round(ms))
		}
	}
	return spec
}

func decodeCondTypes(raw any) ([]ConditionType, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("unexpected availableConditionInducers payload %T", raw)
	}
	out := make([]ConditionType, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ct := ConditionType{
			Identifier:    asPlistStr(m["identifier"]),
			Name:          asPlistStr(m["name"]),
			IsActive:      asPlistBool(m["isActive"]),
			ActiveProfile: asPlistStr(m["activeProfile"]),
			IsDestructive: asPlistBool(m["isDestructive"]),
			IsInternal:    asPlistBool(m["isInternal"]),
		}
		if ps, ok := m["profiles"].([]any); ok {
			for _, pi := range ps {
				pm, ok := pi.(map[string]any)
				if !ok {
					continue
				}
				ct.Profiles = append(ct.Profiles, ConditionProfile{
					Identifier:  asPlistStr(pm["identifier"]),
					Name:        asPlistStr(pm["name"]),
					Description: asPlistStr(pm["description"]),
				})
			}
		}
		out = append(out, ct)
	}
	return out, nil
}

func asPlistStr(v any) string {
	s, ok := v.(string)
	if !ok || s == "$null" {
		return ""
	}
	return s
}

func asPlistBool(v any) bool {
	b, _ := v.(bool)
	return b
}
