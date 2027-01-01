package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
)

// 后台显式暂停与断链分离的默认宽限时长（单测可通过 d.desk.pauseGrace / detachGrace 覆盖）。
const (
	deskPauseGrace  = 60 * time.Second
	deskDetachGrace = 20 * time.Second
)

func (d *Daemon) deskPauseGraceDuration() time.Duration {
	if d.desk.pauseGrace > 0 {
		return d.desk.pauseGrace
	}
	return deskPauseGrace
}

func (d *Daemon) deskDetachGraceDuration() time.Duration {
	if d.desk.detachGrace > 0 {
		return d.desk.detachGrace
	}
	return deskDetachGrace
}

const deskResumeTokenBytes = 32

// deskAttachSink 为单次连接挂接提供有界、按类合并最新状态的异步事件出口：
// 避免同步写半开连接卡住 cast 读帧循环或 shieldNotifyMu。
type deskAttachSink struct {
	notify func(mobile.DeskEvent)
	mu     sync.Mutex
	wake   chan struct{}
	closed atomic.Bool

	hasDisplays bool
	displays    mobile.DeskEvent
	hasLocked   bool
	lockedState string
	hasAccess   bool
	accessState string
	hasShield   bool
	shieldState string
	other       []mobile.DeskEvent
	hasEnd      bool
	endReason   string
}

func newDeskAttachSink(notify func(mobile.DeskEvent)) *deskAttachSink {
	s := &deskAttachSink{
		notify: notify,
		wake:   make(chan struct{}, 1),
	}
	go s.run()
	return s
}

func (s *deskAttachSink) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *deskAttachSink) send(ev mobile.DeskEvent) {
	if s == nil || s.notify == nil {
		return
	}
	if ev.Type == "end" {
		s.closeWithEnd(ev.Reason)
		return
	}
	if s.closed.Load() {
		return
	}
	s.mu.Lock()
	if s.hasEnd {
		s.mu.Unlock()
		return
	}
	switch ev.Type {
	case "displays":
		s.hasDisplays = true
		s.displays = ev
	case "state":
		switch ev.State {
		case "locked", "unlocked":
			s.hasLocked = true
			s.lockedState = ev.State
		case "accessibility", "no_accessibility":
			s.hasAccess = true
			s.accessState = ev.State
		case "shielded", "unshielded":
			s.hasShield = true
			s.shieldState = ev.State
		default:
			if len(s.other) < 16 {
				s.other = append(s.other, ev)
			}
		}
	default:
		if len(s.other) < 16 {
			s.other = append(s.other, ev)
		}
	}
	s.mu.Unlock()
	s.signal()
}

// closeWithEnd 以 atomic.Bool CAS 保证单次挂接最多发送一次 end 并退出写协程。
func (s *deskAttachSink) closeWithEnd(reason string) {
	if s == nil || s.notify == nil {
		return
	}
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	s.hasEnd = true
	s.endReason = reason
	s.mu.Unlock()
	s.signal()
}

// discard 在挂接尚未生效便失败时静默退出写协程，不向调用方发送多余 end 事件。
func (s *deskAttachSink) discard() {
	if s == nil {
		return
	}
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	s.hasEnd = true
	s.endReason = ""
	s.mu.Unlock()
	s.signal()
}

func (s *deskAttachSink) run() {
	for range s.wake {
		for {
			ev, isEnd, silent, ok := s.next()
			if !ok {
				break
			}
			if !silent {
				s.notify(ev)
			}
			if isEnd {
				return
			}
		}
	}
}

func (s *deskAttachSink) next() (mobile.DeskEvent, bool, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasDisplays {
		ev := s.displays
		s.hasDisplays = false
		return ev, false, false, true
	}
	if s.hasLocked {
		st := s.lockedState
		s.hasLocked = false
		return mobile.DeskEvent{Type: "state", State: st}, false, false, true
	}
	if s.hasAccess {
		st := s.accessState
		s.hasAccess = false
		return mobile.DeskEvent{Type: "state", State: st}, false, false, true
	}
	if s.hasShield {
		st := s.shieldState
		s.hasShield = false
		return mobile.DeskEvent{Type: "state", State: st}, false, false, true
	}
	if len(s.other) > 0 {
		ev := s.other[0]
		s.other = s.other[1:]
		return ev, false, false, true
	}
	if s.hasEnd {
		reason := s.endReason
		s.hasEnd = false
		return mobile.DeskEvent{Type: "end", Reason: reason}, true, reason == "", true
	}
	return mobile.DeskEvent{}, false, false, false
}

// deskSession 代表一次与单条传输连接解耦的远程桌面采集会话（两维状态：Attached/Detached × Streaming/Paused + Closing）。
type deskSession struct {
	gen       uint64
	deviceID  string
	viewer    string
	codec     string
	runCtx    context.Context
	runCancel context.CancelFunc
	doneCh    chan struct{}
	routes    *desk.Routes
	control   io.Writer
	baseReady mobile.DeskReady

	// castCtrlMu 独立串行化锁外 CastControl 指令下发（绝不与 d.desk.mu 嵌套持锁，遵守 PM-009 锁序）。
	castCtrlMu   sync.Mutex
	latestCastOp atomic.Uint64

	// 以下字段由 d.desk.mu 保护
	castCtrl         *desk.CastControl
	castOpSeq        uint64
	attachGen        uint64
	attached         bool
	paused           bool
	closing          bool
	unsubscribed     bool
	pauseEpoch       uint64
	graceTimer       *time.Timer
	resumeToken      []byte
	sink             *deskAttachSink
	attachCancel     context.CancelFunc
	lastDisplays     *desk.Displays
	hasAccessibility bool
	noAccessibility  bool
}

func newResumeToken() []byte {
	tok := make([]byte, deskResumeTokenBytes)
	_, _ = rand.Read(tok)
	return tok
}

func encodeResumeToken(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func cloneDisplays(src *desk.Displays) *desk.Displays {
	if src == nil {
		return nil
	}
	cp := *src
	cp.List = slices.Clone(src.List)
	if src.Window != nil {
		w := *src.Window
		cp.Window = &w
	}
	return &cp
}

func (h mobileHost) DeskResume(ctx context.Context, req mobile.DeskResumeRequest, notify func(mobile.DeskEvent)) (mobile.DeskReady, error) {
	return h.d.deskResume(ctx, req, notify)
}

func (h mobileHost) DeskRevoke(deviceIDs []string) {
	h.d.deskRevoke(deviceIDs)
}

// deskEmitEvent 统一把采集会话事件路由到当前挂接的异步 sink（并在 mu 内更新重连补发快照）。
func (d *Daemon) deskEmitEvent(myGen uint64, ev mobile.DeskEvent) {
	d.desk.mu.Lock()
	var sink *deskAttachSink
	if d.desk.gen == myGen && d.desk.session != nil && !d.desk.session.closing {
		sink = d.desk.session.sink
		if ev.Type == "state" {
			switch ev.State {
			case "no_accessibility":
				d.desk.session.hasAccessibility = true
				d.desk.session.noAccessibility = true
			case "accessibility":
				d.desk.session.hasAccessibility = true
				d.desk.session.noAccessibility = false
			}
		}
	}
	d.desk.mu.Unlock()
	if sink != nil {
		sink.send(ev)
	}
}

func (d *Daemon) deskEmitDisplays(myGen uint64, ds desk.Displays) {
	ev := mobile.DeskEvent{Type: "displays", Current: ds.Current, Displays: ds.List, Window: ds.Window, Gone: ds.Gone}
	d.desk.mu.Lock()
	var sink *deskAttachSink
	if d.desk.gen == myGen && d.desk.session != nil && !d.desk.session.closing {
		d.desk.session.lastDisplays = cloneDisplays(&ds)
		sink = d.desk.session.sink
	}
	d.desk.mu.Unlock()
	if sink != nil {
		sink.send(ev)
	}
}

func (d *Daemon) deskSessionPaused(myGen uint64) bool {
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	s := d.desk.session
	if d.desk.gen != myGen || s == nil {
		return false
	}
	return s.paused || !s.attached
}

// deskCloseSession 将指定采集会话转入 Closing（幂等，锁外触发 runCancel）。
func (d *Daemon) deskCloseSession(s *deskSession, unsubscribed bool) {
	if s == nil {
		return
	}
	d.desk.mu.Lock()
	if s.closing {
		d.desk.mu.Unlock()
		return
	}
	s.closing = true
	if unsubscribed {
		s.unsubscribed = true
	}
	clear(s.resumeToken)
	s.resumeToken = nil
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	cancel := s.runCancel
	d.desk.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *Daemon) deskExpireGrace(s *deskSession, myGen, myAttachGen, epoch uint64) {
	d.desk.mu.Lock()
	if d.desk.gen != myGen || d.desk.session != s || s.closing || s.attachGen != myAttachGen || s.pauseEpoch != epoch {
		d.desk.mu.Unlock()
		return
	}
	// 仅在仍处于暂停或分离状态时到期关闭
	if s.attached && !s.paused {
		d.desk.mu.Unlock()
		return
	}
	s.closing = true
	s.unsubscribed = true
	clear(s.resumeToken)
	s.resumeToken = nil
	s.graceTimer = nil
	wasAttached, wasPaused := s.attached, s.paused
	cancel := s.runCancel
	d.desk.mu.Unlock()
	log.Printf("desk: %s grace expired (attached=%v paused=%v)", s.viewer, wasAttached, wasPaused)
	if cancel != nil {
		cancel()
	}
}

// deskWatchAttach 监听单次连接挂接的生命周期：
// - 有 deviceID（手机连接）：挂接结束时进入 Detached 无钥宽限态（Streaming 20s / Paused 60s），不销毁采集与虚拟屏；
// - 无 deviceID（如桌面端 desk.watch 或无设备标识调用）：沿用原有语义立即关闭会话。
func (d *Daemon) deskWatchAttach(attachCtx context.Context, s *deskSession, myAttachGen uint64) {
	select {
	case <-s.runCtx.Done():
		return
	case <-attachCtx.Done():
	}

	if s.deviceID == "" {
		d.deskCloseSession(s, true)
		return
	}

	d.desk.mu.Lock()
	if d.desk.session != s || s.closing || s.attachGen != myAttachGen {
		d.desk.mu.Unlock()
		return
	}
	s.attached = false
	oldSink := s.sink
	s.sink = nil
	s.attachCancel = nil
	if d.desk.gen == s.gen {
		d.desk.notify = nil
	}
	s.pauseEpoch++
	epoch := s.pauseEpoch
	grace := d.deskDetachGraceDuration()
	if s.paused {
		grace = d.deskPauseGraceDuration()
	}
	if s.graceTimer != nil {
		s.graceTimer.Stop()
	}
	myGen := s.gen
	s.graceTimer = time.AfterFunc(grace, func() {
		d.deskExpireGrace(s, myGen, myAttachGen, epoch)
	})
	s.castOpSeq++
	opSeq := s.castOpSeq
	s.latestCastOp.Store(opSeq)
	cc := s.castCtrl
	d.desk.mu.Unlock()

	if oldSink != nil {
		oldSink.closeWithEnd("unsubscribed")
	}
	if cc != nil {
		s.castCtrlMu.Lock()
		if s.latestCastOp.Load() == opSeq {
			_ = cc.DetachAt(opSeq)
		}
		s.castCtrlMu.Unlock()
	}
}

// deskBindReady 为指定 attachGen 构造带挂接校验的操作闭包，防止旧半开连接在迁移后继续操控会话。
func (d *Daemon) deskBindReady(s *deskSession, myAttachGen uint64, resumed bool) mobile.DeskReady {
	base := s.baseReady
	isCurrentAttach := func() bool {
		d.desk.mu.Lock()
		defer d.desk.mu.Unlock()
		return d.desk.session == s && !s.closing && s.attached && s.attachGen == myAttachGen
	}
	errEnded := func() error {
		return mobile.DeskError("session_ended", "desktop session ended")
	}

	out := base
	out.Resumed = resumed
	out.PauseGraceSec = int(d.deskPauseGraceDuration().Seconds())
	out.DetachGraceSec = int(d.deskDetachGraceDuration().Seconds())

	d.desk.mu.Lock()
	out.Shielded = len(d.desk.excludeWindows) > 0
	out.ResumeToken = encodeResumeToken(s.resumeToken)
	d.desk.mu.Unlock()

	out.Port = s.routes.Port()
	out.TSPort = s.routes.TSPort()
	if out.TSPort > 0 && d.ts != nil && d.ts.IsRunning() {
		if ip, ok := d.ts.IPv4(); ok {
			out.TSHost = ip.String()
		}
	} else {
		out.TSHost = ""
	}
	out.Relay, out.RelayToken = s.routes.Relay()

	if base.Display != nil {
		fn := base.Display
		out.Display = func(id uint32) error {
			if !isCurrentAttach() {
				return errEnded()
			}
			return fn(id)
		}
	}
	if base.Window != nil {
		fn := base.Window
		out.Window = func(id uint32) error {
			if !isCurrentAttach() {
				return errEnded()
			}
			return fn(id)
		}
	}
	if base.Windows != nil {
		fn := base.Windows
		out.Windows = func(ctx context.Context) (jsonRaw json.RawMessage, err error) {
			if !isCurrentAttach() {
				return nil, errEnded()
			}
			return fn(ctx)
		}
	}
	if base.FPS != nil {
		fn := base.FPS
		out.FPS = func(fps uint32) error {
			if !isCurrentAttach() {
				return errEnded()
			}
			return fn(fps)
		}
	}
	if base.Resolution != nil {
		fn := base.Resolution
		out.Resolution = func(ctx context.Context, value uint32) error {
			if !isCurrentAttach() {
				return errEnded()
			}
			return fn(ctx, value)
		}
	}
	if base.Shield != nil {
		fn := base.Shield
		out.Shield = func(ctx context.Context, on bool) (bool, error) {
			if !isCurrentAttach() {
				return false, errEnded()
			}
			return fn(ctx, on)
		}
	}
	if base.VirtualDisplay != nil {
		fn := base.VirtualDisplay
		out.VirtualDisplay = func(spec mobile.DeskVirtualDisplaySpec) error {
			if !isCurrentAttach() {
				return errEnded()
			}
			return fn(spec)
		}
	}
	if base.MoveActiveWindow != nil {
		fn := base.MoveActiveWindow
		out.MoveActiveWindow = func(windowID uint32) error {
			if !isCurrentAttach() {
				return errEnded()
			}
			return fn(windowID)
		}
	}
	if base.Punch != nil {
		fn := base.Punch
		out.Punch = func(ctx context.Context, phone string) (string, error) {
			if !isCurrentAttach() {
				return "", errEnded()
			}
			return fn(ctx, phone)
		}
	}
	if s.deviceID != "" {
		out.Pause = func(want bool) (bool, int, error) {
			return d.deskSetPaused(s, myAttachGen, want)
		}
		out.Unsubscribe = func() {
			d.deskUnsubscribeAttach(s, myAttachGen)
		}
	}
	return out
}

func (d *Daemon) deskUnsubscribeAttach(s *deskSession, myAttachGen uint64) {
	d.desk.mu.Lock()
	if d.desk.session != s || s.closing || s.attachGen != myAttachGen {
		d.desk.mu.Unlock()
		return
	}
	s.closing = true
	s.unsubscribed = true
	clear(s.resumeToken)
	s.resumeToken = nil
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	cancel := s.runCancel
	d.desk.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *Daemon) deskSetPaused(s *deskSession, myAttachGen uint64, want bool) (bool, int, error) {
	pauseDur := d.deskPauseGraceDuration()
	graceSec := int(pauseDur.Seconds())
	d.desk.mu.Lock()
	if d.desk.session != s || s.closing || !s.attached || s.attachGen != myAttachGen {
		d.desk.mu.Unlock()
		return false, 0, mobile.DeskError("session_ended", "desktop session ended")
	}
	s.paused = want
	s.pauseEpoch++
	epoch := s.pauseEpoch
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	if want {
		myGen := s.gen
		s.graceTimer = time.AfterFunc(pauseDur, func() {
			d.deskExpireGrace(s, myGen, myAttachGen, epoch)
		})
	}
	s.castOpSeq++
	opSeq := s.castOpSeq
	s.latestCastOp.Store(opSeq)
	cc := s.castCtrl
	var snapDisplays *desk.Displays
	var snapLocked, snapHasAccess, snapNoAccess, snapShielded bool
	var sink *deskAttachSink
	if !want {
		snapDisplays = cloneDisplays(s.lastDisplays)
		snapLocked = d.desk.locked
		snapHasAccess = s.hasAccessibility
		snapNoAccess = s.noAccessibility
		snapShielded = len(d.desk.excludeWindows) > 0
		d.desk.notifiedShielded = snapShielded
		sink = s.sink
	}
	d.desk.mu.Unlock()

	if cc != nil {
		s.castCtrlMu.Lock()
		var ctrlErr error
		if s.latestCastOp.Load() != opSeq {
			ctrlErr = desk.ErrStaleControl
		} else {
			ctrlErr = cc.SetPausedAt(opSeq, want)
		}
		s.castCtrlMu.Unlock()
		if ctrlErr != nil {
			return false, 0, mobile.DeskError("session_ended", "desktop session ended")
		}
	}
	// 解除暂停时主动补推暂停期间可能变化的 displays / locked / accessibility / shielded 最新态
	if !want && sink != nil {
		pushDeskStateSnapshot(sink, snapDisplays, snapLocked, snapHasAccess, snapNoAccess, snapShielded)
	}
	return want, graceSec, nil
}

func pushDeskStateSnapshot(sink *deskAttachSink, ds *desk.Displays, locked, hasAccess, noAccess, shielded bool) {
	if ds != nil {
		sink.send(mobile.DeskEvent{
			Type: "displays", Current: ds.Current, Displays: ds.List, Window: ds.Window, Gone: ds.Gone,
		})
	}
	if locked {
		sink.send(mobile.DeskEvent{Type: "state", State: "locked"})
	} else {
		sink.send(mobile.DeskEvent{Type: "state", State: "unlocked"})
	}
	if hasAccess {
		if noAccess {
			sink.send(mobile.DeskEvent{Type: "state", State: "no_accessibility"})
		} else {
			sink.send(mobile.DeskEvent{Type: "state", State: "accessibility"})
		}
	}
	if shielded {
		sink.send(mobile.DeskEvent{Type: "state", State: "shielded"})
	} else {
		sink.send(mobile.DeskEvent{Type: "state", State: "unshielded"})
	}
}

// deskResume 处理同设备新连接携带 resumeToken 的跨连接原地续接。
func (d *Daemon) deskResume(ctx context.Context, req mobile.DeskResumeRequest, notify func(mobile.DeskEvent)) (mobile.DeskReady, error) {
	if !deskHostSupported(runtimeGOOS(), Edition) {
		return mobile.DeskReady{}, mobile.DeskError("desk_unsupported", "remote desktop is not available on this host")
	}
	if req.DeviceID == "" || req.Token == "" {
		return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
	}
	rawToken, err := base64.StdEncoding.DecodeString(req.Token)
	if err != nil || len(rawToken) != deskResumeTokenBytes {
		return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
	}
	d.desk.takeoverMu.Lock()
	defer d.desk.takeoverMu.Unlock()
	return d.deskReattachLocked(ctx, req.DeviceID, req.Secret, req.Nonce, req.Codecs, rawToken, true, notify)
}

// deskReattachLocked 在持有 d.desk.takeoverMu 下将同设备新连接原子挂回当前活跃/暂停/分离的 deskSession。
// 不推进 d.desk.gen，不销毁子进程与虚拟屏，用新 RPC 会话密钥执行 caster.Attach 原子换钥。
func (d *Daemon) deskReattachLocked(
	ctx context.Context,
	deviceID string,
	secret, nonce []byte,
	codecs []string,
	reqToken []byte,
	requireToken bool,
	notify func(mobile.DeskEvent),
) (mobile.DeskReady, error) {
	if deviceID == "" {
		return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
	}
	toMobile, toMac, err := desk.DeriveKeys(secret, nonce)
	if err != nil {
		return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
	}
	if len(codecs) > 0 {
		if _, err := deskCodec(codecs); err != nil {
			return mobile.DeskReady{}, err
		}
	}

	attachCtx, attachCancel := context.WithCancel(ctx)
	newSink := newDeskAttachSink(notify)
	nextToken := newResumeToken()

	d.desk.mu.Lock()
	s := d.desk.session
	if s == nil || s.closing || d.desk.stopped || s.runCtx.Err() != nil || s.deviceID != deviceID {
		d.desk.mu.Unlock()
		attachCancel()
		newSink.discard()
		return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
	}
	if requireToken && (len(s.resumeToken) != deskResumeTokenBytes || subtle.ConstantTimeCompare(reqToken, s.resumeToken) != 1) {
		d.desk.mu.Unlock()
		attachCancel()
		newSink.discard()
		return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
	}
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	clear(s.resumeToken)
	s.resumeToken = nextToken
	s.attachGen++
	newAttachGen := s.attachGen
	s.pauseEpoch++
	oldSink := s.sink
	oldAttachCancel := s.attachCancel
	s.sink = newSink
	s.attachCancel = attachCancel
	s.attached = true
	s.paused = false
	d.desk.notify = newSink.send

	snapDisplays := cloneDisplays(s.lastDisplays)
	snapLocked := d.desk.locked
	snapHasAccess := s.hasAccessibility
	snapNoAccess := s.noAccessibility
	snapShielded := len(d.desk.excludeWindows) > 0
	d.desk.notifiedShielded = snapShielded
	s.castOpSeq++
	opSeq := s.castOpSeq
	s.latestCastOp.Store(opSeq)
	cc := s.castCtrl
	routes := s.routes
	d.desk.mu.Unlock()

	if oldSink != nil {
		oldSink.closeWithEnd("migrated")
	}
	if oldAttachCancel != nil {
		oldAttachCancel()
	}

	// 内置 Tailscale 在暂停期间重启过时，按需重开 UDP 监听避免下发失效 tsPort
	if routes != nil && d.ts != nil && d.ts.IsRunning() {
		routes.EnsureTS(d.ts.ListenPacket, func(addr net.Addr) bool {
			qctx, qcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer qcancel()
			return d.ts.PeerRouteByAddr(qctx, addr).IsDERP()
		})
	}
	if cc != nil {
		s.castCtrlMu.Lock()
		var attachErr error
		if s.latestCastOp.Load() != opSeq {
			attachErr = desk.ErrStaleControl
		} else {
			attachErr = cc.AttachAt(opSeq, toMobile, toMac)
		}
		s.castCtrlMu.Unlock()
		if attachErr != nil {
			// 已被更新的续接/分离操作取代时绝不误关正在服务的会话。
			if !errors.Is(attachErr, desk.ErrStaleControl) {
				d.deskCloseSession(s, false)
			}
			attachCancel()
			newSink.discard()
			return mobile.DeskReady{}, mobile.DeskError("session_ended", "desktop session ended")
		}
	}

	ready := d.deskBindReady(s, newAttachGen, true)
	go d.deskWatchAttach(attachCtx, s, newAttachGen)
	pushDeskStateSnapshot(newSink, snapDisplays, snapLocked, snapHasAccess, snapNoAccess, snapShielded)
	log.Printf("desk: %s resumed (gen=%d attachGen=%d)", s.viewer, s.gen, newAttachGen)
	return ready, nil
}

// deskRevoke 在设备被撤销配对时立即终止该设备的在保远程桌面会话（非阻塞，不取 takeoverMu）。
func (d *Daemon) deskRevoke(deviceIDs []string) {
	if len(deviceIDs) == 0 {
		return
	}
	d.desk.mu.Lock()
	s := d.desk.session
	if s == nil || s.closing || s.deviceID == "" || !slices.Contains(deviceIDs, s.deviceID) {
		d.desk.mu.Unlock()
		return
	}
	s.closing = true
	d.desk.stopped = true
	clear(s.resumeToken)
	s.resumeToken = nil
	if s.graceTimer != nil {
		s.graceTimer.Stop()
		s.graceTimer = nil
	}
	cancel := s.runCancel
	d.desk.mu.Unlock()
	if cancel != nil {
		log.Printf("desk: revoking session for device %s", s.deviceID)
		cancel()
	}
}

func runtimeGOOS() string {
	return runtime.GOOS
}

// busyErrorMsg 返回不同设备抢占时的 busy 文案，暂停态显式标注 paused。
func busyErrorMsg(viewer string, paused bool) string {
	if paused {
		return fmt.Sprintf("%s is watching this computer’s desktop (paused)", viewer)
	}
	return fmt.Sprintf("%s is watching this computer’s desktop", viewer)
}
