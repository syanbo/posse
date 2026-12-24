//go:build darwin

package iossim

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	dtuhidProbeTimeout       = 1500 * time.Millisecond
	dtuhidFlushTimeout       = 250 * time.Millisecond
	dtuhidCloseTimeout       = 300 * time.Millisecond
	dtuhidTouchMaxIdle       = 3 * time.Second
	dtuhidCanvasTouchMaxIdle = 60 * time.Second
)

type dtuhidXPCAPI struct {
	epCreate4Sim   func(uint32) uintptr
	connFromEP     func(uintptr) uintptr
	connEnableSim  func(uintptr)
	connSetQueue   func(uintptr, uintptr)
	connSetHandler func(uintptr, objc.Block)
	connActivate   func(uintptr)
	connCancel     func(uintptr)
	connSend       func(uintptr, uintptr)
	connSendReply  func(uintptr, uintptr, uintptr, objc.Block)
	xpcRelease     func(uintptr)
	xpcRetain      func(uintptr) uintptr
	xpcCopyDesc    func(uintptr) unsafe.Pointer
	dictCreate     func(uintptr, uintptr, uintptr) uintptr
	dictSetStr     func(uintptr, *byte, *byte)
	dictSetBool    func(uintptr, *byte, bool)
	dictSetUint64  func(uintptr, *byte, uint64)
	dictSetDouble  func(uintptr, *byte, float64)
	dictSetData    func(uintptr, *byte, unsafe.Pointer, uintptr)
	dictSetValue   func(uintptr, *byte, uintptr)
	cFree          func(unsafe.Pointer)
	machTaskSelf   func() uint32
	machPortDeall  func(uint32, uint32) int32
	xpcErrInvalid  uintptr
	xpcErrInterr   uintptr
}

var loadDTUHIDXPC = sync.OnceValues(func() (*dtuhidXPCAPI, error) {
	h, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("dlopen libSystem: %w", err)
	}
	// 所有可选/私有符号必须通过 Dlsym 弱绑定，绝不用遇到缺失符号会 panic 的 RegisterLibFunc。
	bind := func(fptr any, name string) error {
		sym, derr := purego.Dlsym(h, name)
		if derr != nil {
			return fmt.Errorf("dlsym %s: %w", name, derr)
		}
		purego.RegisterFunc(fptr, sym)
		return nil
	}
	dataSym := func(name string) (uintptr, error) {
		sym, derr := purego.Dlsym(h, name)
		if derr != nil {
			return 0, fmt.Errorf("dlsym data %s: %w", name, derr)
		}
		return sym, nil
	}

	x := &dtuhidXPCAPI{}
	for _, fn := range []struct {
		ptr  any
		name string
	}{
		{&x.epCreate4Sim, "xpc_endpoint_create_mach_port_4sim"},
		{&x.connFromEP, "xpc_connection_create_from_endpoint"},
		{&x.connEnableSim, "xpc_connection_enable_sim2host_4sim"},
		{&x.connSetQueue, "xpc_connection_set_target_queue"},
		{&x.connSetHandler, "xpc_connection_set_event_handler"},
		{&x.connActivate, "xpc_connection_activate"},
		{&x.connCancel, "xpc_connection_cancel"},
		{&x.connSend, "xpc_connection_send_message"},
		{&x.connSendReply, "xpc_connection_send_message_with_reply"},
		{&x.xpcRelease, "xpc_release"},
		{&x.xpcRetain, "xpc_retain"},
		{&x.xpcCopyDesc, "xpc_copy_description"},
		{&x.dictCreate, "xpc_dictionary_create"},
		{&x.dictSetStr, "xpc_dictionary_set_string"},
		{&x.dictSetBool, "xpc_dictionary_set_bool"},
		{&x.dictSetUint64, "xpc_dictionary_set_uint64"},
		{&x.dictSetDouble, "xpc_dictionary_set_double"},
		{&x.dictSetData, "xpc_dictionary_set_data"},
		{&x.dictSetValue, "xpc_dictionary_set_value"},
		{&x.cFree, "free"},
		{&x.machTaskSelf, "mach_task_self"},
		{&x.machPortDeall, "mach_port_deallocate"},
	} {
		if err := bind(fn.ptr, fn.name); err != nil {
			return nil, err
		}
	}
	var derr error
	if x.xpcErrInvalid, derr = dataSym("_xpc_error_connection_invalid"); derr != nil {
		return nil, derr
	}
	if x.xpcErrInterr, derr = dataSym("_xpc_error_connection_interrupted"); derr != nil {
		return nil, derr
	}
	return x, nil
})

// 预分配常用 C 字符串映射表，高频 60Hz 触控路径直接查表免分配。
var xpcCStringTable = map[string][]byte{
	"messageType":              cStringBytes("messageType"),
	"isBarrier":                cStringBytes("isBarrier"),
	"featureIdentifier":        cStringBytes("featureIdentifier"),
	"payload":                  cStringBytes("payload"),
	"pointOne":                 cStringBytes("pointOne"),
	"pointTwo":                 cStringBytes("pointTwo"),
	"x":                        cStringBytes("x"),
	"y":                        cStringBytes("y"),
	"eventType":                cStringBytes("eventType"),
	"edge":                     cStringBytes("edge"),
	"target":                   cStringBytes("target"),
	"usagePage":                cStringBytes("usagePage"),
	"usage":                    cStringBytes("usage"),
	"usageCode":                cStringBytes("usageCode"),
	"version":                  cStringBytes("version"),
	"data":                     cStringBytes("data"),
	"state":                    cStringBytes("state"),
	dtuhidServiceDigitizer:     cStringBytes(dtuhidServiceDigitizer),
	dtuhidServiceVendorDefined: cStringBytes(dtuhidServiceVendorDefined),
	dtuhidMsgDigitizer:         cStringBytes(dtuhidMsgDigitizer),
	dtuhidMsgButton:            cStringBytes(dtuhidMsgButton),
	dtuhidMsgKeyboard:          cStringBytes(dtuhidMsgKeyboard),
	dtuhidMsgConfigure:         cStringBytes(dtuhidMsgConfigure),
	dtuhidMsgVendorDefined:     cStringBytes(dtuhidMsgVendorDefined),
}

func cStringBytes(s string) []byte {
	return append([]byte(s), 0)
}

func xpcCString(s string) *byte {
	if b, ok := xpcCStringTable[s]; ok {
		return &b[0]
	}
	b := cStringBytes(s)
	return &b[0]
}

func machPortValid(port uint32) bool {
	return port != 0 && port != 0xFFFFFFFF
}

// dtuhidTransport 通过模拟器内 dtuhidd 的 XPC 服务发送原生触控、硬件按键与键盘事件。
// 并发契约：
//   - 所有发送路径与触点状态规划（contacts.Plan）均在 sendMu 内原子执行（固定锁序 sendMu → contacts.mu），绝不 dispatch_sync 到 cbQueue；
//   - cbQueue 仅运行 XPC event handler / reply 回调，回调内严禁获取任何 Go 锁（MarkInterrupted 仅为原子置位），只做原子状态更新与非阻塞 channel 通知。
type dtuhidTransport struct {
	api *simAPI
	x   *dtuhidXPCAPI

	conn     uintptr
	cbQueue  uintptr
	evBlock  objc.Block
	contacts contactTracker

	sendMu           sync.Mutex
	closed           atomic.Bool
	broken           atomic.Bool
	skipFlushOnClose atomic.Bool
	invDone          chan struct{}
	invOnce          sync.Once
	lastErrMu        sync.Mutex
	lastErr          string

	staleCbMu      sync.Mutex
	onStaleRelease func(digitizerOwner)

	watchdogStop chan struct{}
	watchdogOnce sync.Once
}

func openDTUHIDTransport(ctx context.Context, api *simAPI, simDev objc.ID) (*dtuhidTransport, error) {
	if simDev == 0 {
		return nil, errors.New("dtuhid: nil SimDevice")
	}
	x, err := loadDTUHIDXPC()
	if err != nil {
		return nil, fmt.Errorf("dtuhid symbols unavailable: %w", err)
	}

	var port uint32
	var nsErr objc.ID
	api.withPool(func() {
		port = objc.Send[uint32](
			simDev,
			objc.RegisterName("lookup:error:"),
			api.nsString(dtuhidServiceDigitizer),
			unsafe.Pointer(&nsErr),
		)
	})
	if !machPortValid(port) {
		return nil, fmt.Errorf("dtuhid lookup %s failed: %s", dtuhidServiceDigitizer, errString(nsErr))
	}

	ep := x.epCreate4Sim(port)
	if ep == 0 {
		// 仅在 endpoint 创建失败时才手动释放 send right；成功路径由 endpoint 接管。
		_ = x.machPortDeall(x.machTaskSelf(), port)
		return nil, errors.New("dtuhid: xpc_endpoint_create_mach_port_4sim returned nil")
	}
	conn := x.connFromEP(ep)
	x.xpcRelease(ep)
	if conn == 0 {
		return nil, errors.New("dtuhid: xpc_connection_create_from_endpoint returned nil")
	}
	x.connEnableSim(conn)

	qName := cStringBytes("posse.iossim.dtuhid")
	q := api.queueCreate(unsafe.Pointer(&qName[0]), 0)
	if q == 0 {
		// 避免对未激活的 XPC 连接直接 release：先激活再取消。
		x.connActivate(conn)
		x.connCancel(conn)
		x.xpcRelease(conn)
		return nil, errors.New("dtuhid: dispatch_queue_create failed")
	}

	tr := &dtuhidTransport{
		api:          api,
		x:            x,
		conn:         conn,
		cbQueue:      q,
		invDone:      make(chan struct{}),
		watchdogStop: make(chan struct{}),
	}

	tr.evBlock = objc.NewBlock(func(_ objc.Block, ev uintptr) {
		defer func() { _ = recover() }()
		if ev == x.xpcErrInvalid {
			tr.broken.Store(true)
			tr.contacts.MarkInterrupted()
			tr.invOnce.Do(func() { close(tr.invDone) })
			return
		}
		if ev == x.xpcErrInterr {
			// dtuhidd 因压力回收或重启退出时服务端会自动重置手势态，且原 XPC 连接可由 launchd 自动拉起复用。
			tr.contacts.MarkInterrupted()
			return
		}
	})

	x.connSetQueue(conn, q)
	x.connSetHandler(conn, tr.evBlock)
	x.connActivate(conn)

	if err := tr.probeBarrier(ctx, dtuhidProbeTimeout); err != nil {
		tr.recordErr(err)
		// 探活已失败时跳过 Close 里的 250ms flush 等待，避免放大同步建连阻塞。
		tr.skipFlushOnClose.Store(true)
		_ = tr.Close()
		return nil, err
	}

	go tr.runStuckTouchWatchdog()
	return tr, nil
}

func (tr *dtuhidTransport) SetOnStaleRelease(fn func(digitizerOwner)) {
	tr.staleCbMu.Lock()
	tr.onStaleRelease = fn
	tr.staleCbMu.Unlock()
}

func (tr *dtuhidTransport) Kind() HIDTransportKind { return HIDTransportDTUHID }

func (tr *dtuhidTransport) Healthy() bool {
	return !tr.closed.Load() && !tr.broken.Load()
}

func (tr *dtuhidTransport) LastError() string {
	tr.lastErrMu.Lock()
	defer tr.lastErrMu.Unlock()
	return tr.lastErr
}

func (tr *dtuhidTransport) recordErr(err error) {
	if err == nil {
		return
	}
	tr.lastErrMu.Lock()
	tr.lastErr = err.Error()
	tr.lastErrMu.Unlock()
}

func (tr *dtuhidTransport) runStuckTouchWatchdog() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-tr.watchdogStop:
			return
		case now := <-ticker.C:
			if tr.closed.Load() || tr.broken.Load() {
				return
			}
			var releasedOwner digitizerOwner
			tr.sendMu.Lock()
			if !tr.closed.Load() && !tr.broken.Load() {
				if stale := tr.contacts.ReleaseIfStale(now, dtuhidTouchMaxIdle, dtuhidCanvasTouchMaxIdle); stale != nil {
					tr.sendWireLocked(buildDTUHIDDigitizerWire(stale.Action, stale.P1, stale.P2))
					releasedOwner = stale.Owner
				}
			}
			tr.sendMu.Unlock()

			if releasedOwner != ownerNone {
				tr.staleCbMu.Lock()
				cb := tr.onStaleRelease
				tr.staleCbMu.Unlock()
				if cb != nil {
					cb(releasedOwner)
				}
			}
		}
	}
}

func (tr *dtuhidTransport) buildXPCDict(fields []wireField) uintptr {
	d := tr.x.dictCreate(0, 0, 0)
	for _, f := range fields {
		k := xpcCString(f.Key)
		switch f.Kind {
		case wireUint64:
			tr.x.dictSetUint64(d, k, f.U64)
		case wireDouble:
			tr.x.dictSetDouble(d, k, f.F64)
		case wireString:
			tr.x.dictSetStr(d, k, xpcCString(f.Str))
		case wireBool:
			tr.x.dictSetBool(d, k, f.Bool)
		case wireBytes:
			var ptr unsafe.Pointer
			if len(f.Bytes) > 0 {
				ptr = unsafe.Pointer(&f.Bytes[0])
			}
			tr.x.dictSetData(d, k, ptr, uintptr(len(f.Bytes)))
		case wireDict:
			sub := tr.buildXPCDict(f.Dict)
			tr.x.dictSetValue(d, k, sub)
			tr.x.xpcRelease(sub)
		}
	}
	return d
}

func (tr *dtuhidTransport) buildXPCEnvelope(msg dtuhidWireMessage) uintptr {
	env := tr.x.dictCreate(0, 0, 0)
	tr.x.dictSetStr(env, xpcCString("messageType"), xpcCString(msg.MessageType))
	tr.x.dictSetBool(env, xpcCString("isBarrier"), msg.IsBarrier)
	tr.x.dictSetStr(env, xpcCString("featureIdentifier"), xpcCString(msg.FeatureIdentifier))
	payload := tr.buildXPCDict(msg.Payload)
	tr.x.dictSetValue(env, xpcCString("payload"), payload)
	tr.x.xpcRelease(payload)
	return env
}

func (tr *dtuhidTransport) sendWireLocked(msg dtuhidWireMessage) {
	env := tr.buildXPCEnvelope(msg)
	tr.x.connSend(tr.conn, env)
	tr.x.xpcRelease(env)
}

func (tr *dtuhidTransport) probeBarrier(ctx context.Context, timeout time.Duration) error {
	if tr.closed.Load() || tr.broken.Load() {
		return errors.New("dtuhid connection is closed or invalid")
	}
	if timeout <= 0 {
		timeout = dtuhidProbeTimeout
	}
	env := tr.buildXPCEnvelope(buildDTUHIDConfigureBarrierWire())
	defer tr.x.xpcRelease(env)

	type barrierResult struct {
		err error
	}
	ch := make(chan barrierResult, 1)
	var timedOut atomic.Bool
	replyBlk := objc.NewBlock(func(_ objc.Block, reply uintptr) {
		defer func() { _ = recover() }()
		if timedOut.Load() {
			return
		}
		var rerr error
		if reply == tr.x.xpcErrInvalid {
			tr.broken.Store(true)
			rerr = errors.New("dtuhid connection invalidated during barrier")
		} else if reply == tr.x.xpcErrInterr {
			rerr = errors.New("dtuhid connection interrupted during barrier")
		}
		select {
		case ch <- barrierResult{err: rerr}:
		default:
		}
	})
	defer replyBlk.Release()

	tr.sendMu.Lock()
	if tr.closed.Load() || tr.broken.Load() {
		tr.sendMu.Unlock()
		return errors.New("dtuhid connection is closed or invalid")
	}
	tr.x.connSendReply(tr.conn, env, tr.cbQueue, replyBlk)
	tr.sendMu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.err
	case <-ctx.Done():
		timedOut.Store(true)
		return ctx.Err()
	case <-timer.C:
		timedOut.Store(true)
		return fmt.Errorf("dtuhid barrier timeout after %v", timeout)
	}
}

func (tr *dtuhidTransport) Touch(action TouchAction, owner digitizerOwner, p1 NormPoint, p2 *NormPoint, disp DisplayInfo) error {
	if tr.closed.Load() || tr.broken.Load() {
		return errors.New("dtuhid connection is unavailable")
	}
	if disp.DisplayID > 0 && !disp.Primary {
		return ErrNonPrimaryUnsupported
	}
	// Plan 与 send 在同一把 sendMu 内原子执行，消除多并发发送者导致的线序错乱。
	tr.sendMu.Lock()
	defer tr.sendMu.Unlock()
	if tr.closed.Load() || tr.broken.Load() {
		return errors.New("dtuhid connection is unavailable")
	}
	steps := tr.contacts.Plan(action, owner, p1, p2, disp, time.Now())
	for _, st := range steps {
		tr.sendWireLocked(buildDTUHIDDigitizerWire(st.Action, st.P1, st.P2))
	}
	return nil
}

// ReleaseActive 在会话关闭或异常收尾时立即抬起残留触点，避免 iOS 侧假手指持续按住。
func (tr *dtuhidTransport) ReleaseActive() error {
	tr.sendMu.Lock()
	defer tr.sendMu.Unlock()
	if tr.closed.Load() || tr.broken.Load() {
		return nil
	}
	if active := tr.contacts.ReleaseIfActive(); active != nil {
		tr.sendWireLocked(buildDTUHIDDigitizerWire(active.Action, active.P1, active.P2))
	}
	return nil
}

func (tr *dtuhidTransport) Button(ctx context.Context, kind ButtonKind, count int) error {
	if count <= 0 {
		count = 1
	}
	code, err := dtuhidButtonUsageCode(kind)
	if err != nil {
		return err
	}
	for i := range count {
		if i > 0 {
			if err := sleepWithCtx(ctx, 60*time.Millisecond); err != nil {
				return err
			}
		}
		tr.sendMu.Lock()
		if tr.closed.Load() || tr.broken.Load() {
			tr.sendMu.Unlock()
			return errors.New("dtuhid connection is unavailable")
		}
		tr.sendWireLocked(buildDTUHIDButtonWire(code, dtuhidButtonStateDown))
		tr.sendMu.Unlock()

		waitErr := sleepWithCtx(ctx, 35*time.Millisecond)

		tr.sendMu.Lock()
		if !tr.closed.Load() && !tr.broken.Load() {
			tr.sendWireLocked(buildDTUHIDButtonWire(code, dtuhidButtonStateUp))
		}
		tr.sendMu.Unlock()
		if waitErr != nil {
			return waitErr
		}
	}
	return nil
}

func (tr *dtuhidTransport) KeyChord(ctx context.Context, mods []uint32, usage uint32) error {
	pressed := make([]uint32, 0, len(mods)+1)
	releaseAll := func() {
		for i := len(pressed) - 1; i >= 0; i-- {
			tr.sendMu.Lock()
			if !tr.closed.Load() && !tr.broken.Load() {
				tr.sendWireLocked(buildDTUHIDKeyboardWire(uint64(pressed[i]), dtuhidButtonStateUp))
			}
			tr.sendMu.Unlock()
			if i > 0 {
				time.Sleep(15 * time.Millisecond)
			}
		}
	}

	for _, m := range mods {
		tr.sendMu.Lock()
		if tr.closed.Load() || tr.broken.Load() {
			tr.sendMu.Unlock()
			releaseAll()
			return errors.New("dtuhid connection is unavailable")
		}
		tr.sendWireLocked(buildDTUHIDKeyboardWire(uint64(m), dtuhidButtonStateDown))
		tr.sendMu.Unlock()
		pressed = append(pressed, m)
		if err := sleepWithCtx(ctx, 15*time.Millisecond); err != nil {
			releaseAll()
			return err
		}
	}

	tr.sendMu.Lock()
	if tr.closed.Load() || tr.broken.Load() {
		tr.sendMu.Unlock()
		releaseAll()
		return errors.New("dtuhid connection is unavailable")
	}
	tr.sendWireLocked(buildDTUHIDKeyboardWire(uint64(usage), dtuhidButtonStateDown))
	tr.sendMu.Unlock()
	pressed = append(pressed, usage)

	waitErr := sleepWithCtx(ctx, 25*time.Millisecond)
	releaseAll()
	return waitErr
}

// VendorDefined 发送厂商自定义 HID 报告（如 iPhone Duo 铰链角度 0xFF61/0x5B）。
func (tr *dtuhidTransport) VendorDefined(usagePage, usage uint16, version uint32, data []byte) error {
	if tr.closed.Load() || tr.broken.Load() {
		return errors.New("dtuhid connection is unavailable")
	}
	tr.sendMu.Lock()
	if tr.closed.Load() || tr.broken.Load() {
		tr.sendMu.Unlock()
		return errors.New("dtuhid connection is unavailable")
	}
	tr.sendWireLocked(buildDTUHIDVendorDefinedWire(usagePage, usage, version, data))
	tr.sendMu.Unlock()
	return tr.Flush()
}

// Flush 通过 barrier 确保此前异步发出的触摸/按键消息均已被 dtuhidd 消费。
func (tr *dtuhidTransport) Flush() error {
	if tr.closed.Load() || tr.broken.Load() {
		return nil
	}
	return tr.probeBarrier(context.Background(), dtuhidFlushTimeout)
}

// Close 按严格安全顺序关闭：置 closed → 无条件持 sendMu 排空在途发送者并补发抬手 → 等 barrier 落盘 → cancel → 等 INVALID 回调 → release。
func (tr *dtuhidTransport) Close() error {
	if tr.closed.Swap(true) {
		return nil
	}
	tr.watchdogOnce.Do(func() { close(tr.watchdogStop) })

	// 无条件加锁形成内存与执行屏障：所有在 closed.Swap 之前通过检查的在途发送者必已退出 sendMu。
	tr.sendMu.Lock()
	if !tr.broken.Load() {
		if active := tr.contacts.ReleaseIfActive(); active != nil {
			tr.sendWireLocked(buildDTUHIDDigitizerWire(active.Action, active.P1, active.P2))
		}
	}
	tr.sendMu.Unlock()

	if !tr.broken.Load() && !tr.skipFlushOnClose.Load() {
		// 用临时 barrier 刷新在途异步消息，避免紧接着 cancel 导致最后的 TouchUp/KeyUp 丢失。
		_ = tr.flushBeforeCancel()
	}

	tr.x.connCancel(tr.conn)
	select {
	case <-tr.invDone:
	case <-time.After(dtuhidCloseTimeout):
	}
	tr.x.xpcRelease(tr.conn)
	tr.evBlock.Release()
	tr.api.queueRelease(tr.cbQueue)
	return nil
}

func (tr *dtuhidTransport) flushBeforeCancel() error {
	env := tr.buildXPCEnvelope(buildDTUHIDConfigureBarrierWire())
	defer tr.x.xpcRelease(env)

	done := make(chan struct{}, 1)
	var timedOut atomic.Bool
	blk := objc.NewBlock(func(_ objc.Block, _ uintptr) {
		defer func() { _ = recover() }()
		if timedOut.Load() {
			return
		}
		select {
		case done <- struct{}{}:
		default:
		}
	})
	defer blk.Release()

	tr.x.connSendReply(tr.conn, env, tr.cbQueue, blk)
	timer := time.NewTimer(dtuhidFlushTimeout)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		timedOut.Store(true)
		return errors.New("dtuhid flush timeout")
	}
}

func sleepWithCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
