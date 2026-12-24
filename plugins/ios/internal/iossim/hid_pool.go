package iossim

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultHIDPoolIdleTTL     = 90 * time.Second
	defaultHIDOpenNegCacheTTL = 3 * time.Second
)

type hidTransportOpener func(ctx context.Context, tc Toolchain, udid string, mode HIDTransportMode) (primary hidSender, legacy hidSender, status HIDStatus, err error)
type legacyHIDOpener func(tc Toolchain, udid string) (hidSender, error)

type staleReleaseRegistrar interface {
	SetOnStaleRelease(func(digitizerOwner))
}

type hidPoolEntry struct {
	udid       string
	tc         Toolchain
	gen        uint64
	primary    hidSender
	legacyMu   sync.Mutex
	legacy     hidSender
	legacyTry  bool
	legacyOpen legacyHIDOpener
	status     HIDStatus
	arbiter    *digitizerArbiter
	refs       int
	lastUsedAt time.Time
	evicted    atomic.Bool
	display    DisplayInfo
	displayAt  time.Time
}

func (e *hidPoolEntry) ensureLegacy() hidSender {
	e.legacyMu.Lock()
	defer e.legacyMu.Unlock()
	if e.legacy != nil && e.legacy.Healthy() {
		return e.legacy
	}
	if e.legacyTry || e.legacyOpen == nil || e.evicted.Load() {
		return e.legacy
	}
	e.legacyTry = true
	leg, err := e.legacyOpen(e.tc, e.udid)
	if err == nil && leg != nil {
		e.legacy = leg
	}
	return e.legacy
}

func (e *hidPoolEntry) takeLegacy() hidSender {
	e.legacyMu.Lock()
	leg := e.legacy
	e.legacy = nil
	e.legacyMu.Unlock()
	return leg
}

// HIDLease 表示一次从 HIDPool 借出的带引用计数租约，使用完毕必须调用 Release。
type HIDLease struct {
	pool  *HIDPool
	entry *hidPoolEntry
	gen   uint64
	once  sync.Once
}

// Valid 报告当前租约是否仍指向未被驱逐的原始代次条目（Evict/重启后立即变 false）。
func (l *HIDLease) Valid() bool {
	if l == nil || l.entry == nil {
		return false
	}
	return !l.entry.evicted.Load() && l.entry.gen == l.gen
}

func (l *HIDLease) Kind() HIDTransportKind {
	if l == nil || l.entry == nil || l.entry.primary == nil {
		return HIDTransportNone
	}
	return l.entry.primary.Kind()
}

func (l *HIDLease) Status() HIDStatus {
	if l == nil || l.entry == nil {
		return HIDStatus{}
	}
	return l.entry.status
}

func (l *HIDLease) PrimarySender() hidSender {
	if l == nil || l.entry == nil {
		return nil
	}
	return l.entry.primary
}

func (l *HIDLease) SenderForDisplay(disp DisplayInfo) hidSender {
	if l == nil || l.entry == nil {
		return nil
	}
	if disp.DisplayID > 0 && !disp.Primary && l.entry.primary != nil && l.entry.primary.Kind() == HIDTransportDTUHID {
		if leg := l.entry.ensureLegacy(); leg != nil {
			return leg
		}
	}
	return l.entry.primary
}

func (l *HIDLease) Arbiter() *digitizerArbiter {
	if l == nil || l.entry == nil {
		return nil
	}
	return l.entry.arbiter
}

// Release 归还租约；若条目已被驱逐且引用归零，立即关闭底层连接。
func (l *HIDLease) Release() {
	if l == nil || l.pool == nil || l.entry == nil {
		return
	}
	l.once.Do(func() {
		l.pool.releaseEntry(l.entry)
	})
}

type negCacheEntry struct {
	until time.Time
	err   error
}

type displayCacheEntry struct {
	disp DisplayInfo
	at   time.Time
}

// HIDPool 按 UDID 复用常驻的模拟器 HID 连接（投屏画布与无头 CLI 共享），带租约保护与空闲自动回收。
type HIDPool struct {
	opener     hidTransportOpener
	legacyOpen legacyHIDOpener
	idleTTL    time.Duration
	negTTL     time.Duration
	nowFn      func() time.Time

	mu       sync.Mutex
	mode     HIDTransportMode
	nextGen  uint64
	entries  map[string]*hidPoolEntry
	displays map[string]displayCacheEntry
	status   map[string]HIDStatus
	negCache map[string]negCacheEntry
	closed   bool
	stopCh   chan struct{}
}

// NewHIDPool 创建默认按 UDID 复用连接的 HID 连接池。
func NewHIDPool() *HIDPool {
	return newHIDPoolWithOpeners(openHIDTransport, openLegacyIndigoForDevice, defaultHIDPoolIdleTTL, defaultHIDOpenNegCacheTTL, time.Now)
}

func newHIDPoolWithOpener(opener hidTransportOpener, idleTTL time.Duration, nowFn func() time.Time) *HIDPool {
	return newHIDPoolWithOpeners(opener, nil, idleTTL, defaultHIDOpenNegCacheTTL, nowFn)
}

func newHIDPoolWithOpeners(opener hidTransportOpener, legacyOpen legacyHIDOpener, idleTTL, negTTL time.Duration, nowFn func() time.Time) *HIDPool {
	if idleTTL <= 0 {
		idleTTL = defaultHIDPoolIdleTTL
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	p := &HIDPool{
		opener:     opener,
		legacyOpen: legacyOpen,
		idleTTL:    idleTTL,
		negTTL:     negTTL,
		nowFn:      nowFn,
		mode:       HIDModeAuto,
		entries:    map[string]*hidPoolEntry{},
		displays:   map[string]displayCacheEntry{},
		status:     map[string]HIDStatus{},
		negCache:   map[string]negCacheEntry{},
		stopCh:     make(chan struct{}),
	}
	go p.reapLoop()
	return p
}

// SetMode 更新插件配置的 HID 通道模式；模式变更时驱逐已有连接并异步关闭空闲条目。
func (p *HIDPool) SetMode(mode HIDTransportMode) {
	if p == nil {
		return
	}
	var toClose []*hidPoolEntry
	p.mu.Lock()
	if p.mode != mode {
		p.mode = mode
		clear(p.negCache)
		for k, ent := range p.entries {
			ent.evicted.Store(true)
			delete(p.entries, k)
			if ent.refs == 0 {
				toClose = append(toClose, ent)
			}
		}
	}
	p.mu.Unlock()
	for _, ent := range toClose {
		go closePoolEntry(ent)
	}
}

func normSimUDID(udid string) string {
	return strings.ToUpper(strings.TrimSpace(udid))
}

// Acquire 为指定 UDID 获取带租约的 HID 连接；若已有健康条目直接复用，否则在锁外建立新连接。
func (p *HIDPool) Acquire(ctx context.Context, tc Toolchain, udid string) (*HIDLease, error) {
	if p == nil {
		return nil, ErrUnavailable
	}
	key := normSimUDID(udid)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("hid pool is closed")
	}
	if ent, ok := p.entries[key]; ok && !ent.evicted.Load() && ent.primary != nil && ent.primary.Healthy() {
		ent.refs++
		ent.lastUsedAt = p.nowFn()
		lease := &HIDLease{pool: p, entry: ent, gen: ent.gen}
		p.mu.Unlock()
		return lease, nil
	}
	// 短暂负缓存：设备无响应建连失败后在 negTTL 内快速返回，避免 60Hz 输入路径重复 1.5s 阻塞。
	if nc, ok := p.negCache[key]; ok && p.nowFn().Before(nc.until) {
		p.mu.Unlock()
		return nil, nc.err
	}
	// 旧条目不健康则摘除，待归零关闭。
	var stale *hidPoolEntry
	if ent, ok := p.entries[key]; ok {
		ent.evicted.Store(true)
		delete(p.entries, key)
		if ent.refs == 0 {
			stale = ent
		}
	}
	mode := EffectiveHIDTransportMode(p.mode)
	p.mu.Unlock()

	if stale != nil {
		go closePoolEntry(stale)
	}

	primary, legacy, st, err := p.opener(ctx, tc, udid, mode)
	if err != nil {
		p.mu.Lock()
		st.CoreSimulatorVersion = tc.CoreSimulatorVersion
		if st.LastError == "" {
			st.LastError = err.Error()
		}
		p.status[key] = st
		if p.negTTL > 0 {
			p.negCache[key] = negCacheEntry{until: p.nowFn().Add(p.negTTL), err: err}
		}
		p.mu.Unlock()
		return nil, err
	}
	st.CoreSimulatorVersion = tc.CoreSimulatorVersion

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		closeSenders(primary, legacy)
		return nil, errors.New("hid pool is closed")
	}
	delete(p.negCache, key)
	// 若并发已经有另一协程建好健康条目，复用已存在的并关闭本次多余建连。
	if exist, ok := p.entries[key]; ok && !exist.evicted.Load() && exist.primary != nil && exist.primary.Healthy() {
		exist.refs++
		exist.lastUsedAt = p.nowFn()
		lease := &HIDLease{pool: p, entry: exist, gen: exist.gen}
		p.mu.Unlock()
		closeSenders(primary, legacy)
		return lease, nil
	}
	p.nextGen++
	arb := newDigitizerArbiter()
	if reg, ok := primary.(staleReleaseRegistrar); ok {
		reg.SetOnStaleRelease(arb.Release)
	}
	ent := &hidPoolEntry{
		udid:       key,
		tc:         tc,
		gen:        p.nextGen,
		primary:    primary,
		legacy:     legacy,
		legacyOpen: p.legacyOpen,
		status:     st,
		arbiter:    arb,
		refs:       1,
		lastUsedAt: p.nowFn(),
	}
	p.entries[key] = ent
	p.status[key] = st
	lease := &HIDLease{pool: p, entry: ent, gen: ent.gen}
	p.mu.Unlock()
	return lease, nil
}

// CachedDisplay 返回近 maxAge 内缓存的活跃屏信息，避免无头 CLI 重复执行 simctl/devicectl。
// 独立于 HID 连接条目维护，确保纯只读 observe 也能命中缓存。
func (p *HIDPool) CachedDisplay(udid string, maxAge time.Duration) (DisplayInfo, bool) {
	if p == nil {
		return DisplayInfo{}, false
	}
	key := normSimUDID(udid)
	p.mu.Lock()
	defer p.mu.Unlock()
	if dc, ok := p.displays[key]; ok && dc.disp.Width > 0 && dc.disp.Height > 0 {
		if maxAge <= 0 || p.nowFn().Sub(dc.at) <= maxAge {
			return dc.disp, true
		}
	}
	ent, ok := p.entries[key]
	if !ok || ent.display.Width <= 0 || ent.display.Height <= 0 {
		return DisplayInfo{}, false
	}
	if maxAge > 0 && p.nowFn().Sub(ent.displayAt) > maxAge {
		return DisplayInfo{}, false
	}
	return ent.display, true
}

// UpdateDisplay 更新缓存的活跃屏幕信息（供投屏 Session 回调或无头刷新后写入）。
func (p *HIDPool) UpdateDisplay(udid string, disp DisplayInfo) {
	if p == nil || disp.Width <= 0 || disp.Height <= 0 {
		return
	}
	key := normSimUDID(udid)
	p.mu.Lock()
	now := p.nowFn()
	if !p.closed {
		p.displays[key] = displayCacheEntry{disp: disp, at: now}
	}
	if ent, ok := p.entries[key]; ok {
		ent.display = disp
		ent.displayAt = now
	}
	p.mu.Unlock()
}

// InvalidateDisplay 使缓存的屏幕方向失效（旋转、切屏后调用）。
func (p *HIDPool) InvalidateDisplay(udid string) {
	if p == nil {
		return
	}
	key := normSimUDID(udid)
	p.mu.Lock()
	delete(p.displays, key)
	if ent, ok := p.entries[key]; ok {
		ent.displayAt = time.Time{}
	}
	p.mu.Unlock()
}

// Status 查询某台模拟器最近一次协商的 HID 状态。
func (p *HIDPool) Status(udid string) HIDStatus {
	if p == nil {
		return HIDStatus{}
	}
	key := normSimUDID(udid)
	p.mu.Lock()
	defer p.mu.Unlock()
	if ent, ok := p.entries[key]; ok && ent.primary != nil {
		st := ent.status
		if le := ent.primary.LastError(); le != "" {
			st.LastError = le
		}
		return st
	}
	return p.status[key]
}

// Evict 驱逐指定 UDID 的缓存连接并清掉负缓存（模拟器 boot / shutdown / 重启时调用）。
func (p *HIDPool) Evict(udid string) {
	if p == nil {
		return
	}
	key := normSimUDID(udid)
	var toClose *hidPoolEntry
	p.mu.Lock()
	delete(p.negCache, key)
	delete(p.displays, key)
	if ent, ok := p.entries[key]; ok {
		ent.evicted.Store(true)
		delete(p.entries, key)
		if ent.refs == 0 {
			toClose = ent
		}
	}
	p.mu.Unlock()
	invalidateSimDeviceCache(udid)
	if toClose != nil {
		closePoolEntry(toClose)
	}
}

// EvictIdle 驱逐当前没有活跃租约的条目（例如 surface.stopAllStreams）。
func (p *HIDPool) EvictIdle() {
	if p == nil {
		return
	}
	var toClose []*hidPoolEntry
	p.mu.Lock()
	for k, ent := range p.entries {
		if ent.refs == 0 {
			ent.evicted.Store(true)
			delete(p.entries, k)
			toClose = append(toClose, ent)
		}
	}
	p.mu.Unlock()
	for _, ent := range toClose {
		closePoolEntry(ent)
	}
}

// CloseAll 关闭连接池中全部条目，并在 maxWait 内并发完成清理。
func (p *HIDPool) CloseAll(maxWait time.Duration) {
	if p == nil {
		return
	}
	var toClose []*hidPoolEntry
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.stopCh)
	}
	clear(p.negCache)
	clear(p.displays)
	for k, ent := range p.entries {
		ent.evicted.Store(true)
		delete(p.entries, k)
		toClose = append(toClose, ent)
	}
	p.mu.Unlock()
	clearSimDeviceCache()
	if len(toClose) == 0 {
		return
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, ent := range toClose {
			wg.Add(1)
			go func(e *hidPoolEntry) {
				defer wg.Done()
				closePoolEntry(e)
			}(ent)
		}
		wg.Wait()
		close(done)
	}()
	if maxWait <= 0 {
		<-done
		return
	}
	select {
	case <-done:
	case <-time.After(maxWait):
	}
}

func (p *HIDPool) releaseEntry(ent *hidPoolEntry) {
	var shouldClose bool
	p.mu.Lock()
	if ent.refs > 0 {
		ent.refs--
	}
	ent.lastUsedAt = p.nowFn()
	if ent.refs == 0 && (ent.evicted.Load() || p.closed) {
		shouldClose = true
	}
	p.mu.Unlock()
	if shouldClose {
		closePoolEntry(ent)
	}
}

func (p *HIDPool) reapLoop() {
	interval := min(15*time.Second, max(time.Second, p.idleTTL/3))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.reapOnce()
		}
	}
}

func (p *HIDPool) reapOnce() {
	now := p.nowFn()
	var toClose []*hidPoolEntry
	p.mu.Lock()
	for k, ent := range p.entries {
		if ent.refs == 0 && now.Sub(ent.lastUsedAt) >= p.idleTTL {
			ent.evicted.Store(true)
			delete(p.entries, k)
			toClose = append(toClose, ent)
		}
	}
	p.mu.Unlock()
	for _, ent := range toClose {
		closePoolEntry(ent)
	}
}

func closePoolEntry(ent *hidPoolEntry) {
	if ent == nil {
		return
	}
	closeSenders(ent.primary, ent.takeLegacy())
}

func closeSenders(primary, legacy hidSender) {
	if primary != nil {
		_ = primary.Close()
	}
	if legacy != nil && legacy != primary {
		_ = legacy.Close()
	}
}
