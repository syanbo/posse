package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/desk"
	"posse/internal/deskrelay"
	"posse/internal/errtext"
	"posse/internal/mobile"
	"posse/internal/rpc"
)

// 手机看 Mac 桌面（方案见 docs/plans/phone-desktop.md）：同一时间只有一台手机在看。
// 采集在子进程里（desk.Spawn），常驻进程只转发、加密、收发 UDP，不碰 ScreenCaptureKit。

// deskStartTimeout 内子进程要交出第一帧的配置，或者说明为什么不行（没授权）。
const deskStartTimeout = 5 * time.Second

// deskRemoteUnlockWait 在手机发锁屏密码前等待本机 GUI 预垫遮罩并回传 excludeWindows 的最长耗时。
var deskRemoteUnlockWait = 120 * time.Millisecond

// deskProc 是采集子进程。测试里换成假的。
type deskProc interface {
	Frames() io.ReadCloser
	Control() io.WriteCloser
	Wait() error
	Kill() error
}

type realDeskProc struct{ p *desk.Proc }

func (r realDeskProc) Frames() io.ReadCloser   { return r.p.Frames }
func (r realDeskProc) Control() io.WriteCloser { return r.p.Control }
func (r realDeskProc) Wait() error             { return r.p.Wait() }
func (r realDeskProc) Kill() error             { return r.p.Kill() }

var deskSpawn = func(args []string) (deskProc, error) {
	p, err := desk.Spawn(args)
	if err != nil {
		return nil, err
	}
	return realDeskProc{p}, nil
}

type deskLocalEvent struct {
	Event  string `json:"event"`
	Viewer string `json:"viewer"`
	Locked bool   `json:"locked"`
	Seq    uint64 `json:"seq,omitempty"`
}

type deskSubscriber struct {
	ch chan deskLocalEvent
}

type deskState struct {
	takeoverMu sync.Mutex // 串行化启动与 Force 抢占，防并发互相踩踏

	mu             sync.Mutex
	viewer         string // 正在看的设备名字，空是没人在看
	locked         bool   // 采集子进程最近报告的 macOS 锁屏状态
	seq            uint64 // viewer/locked 变更及广播单调序号，供本机 GUI 过滤旧轮询快照
	gen            uint64 // 活跃观看会话代次，用于 Force 抢占时隔离旧清理协程
	stopped        bool   // 是桌面手机页点了停止
	runCtx         context.Context
	cancel         context.CancelFunc
	doneCh         chan struct{} // 当前代次清理协程退出时关闭
	notify         func(mobile.DeskEvent)
	session        *deskSession // 当前活跃采集会话（两维状态机与可切换事件出口）
	control        io.Writer    // 正在观看时的加锁控制管道，用于热更新排除窗口
	statsFn        func() desk.CastStats
	congestion     desk.CongestionSnapshot // 实时远程桌面链路拥塞状态，供后台大文件上传协同退让
	pacerOnce      sync.Once
	pacer          *desk.CongestionPacer
	dropDir        string                    // 仅测试可注入隔离拖拽落盘目录，空时走 ~/Downloads/Posse Drop
	revealDropFn   func(args []string) error // 仅测试可注入替代 open 命令，nil 时调用系统 open -R
	dropWaiters    map[string]chan desk.DropResult
	moveWinWaiters []chan desk.MoveWindowResult
	watch          *deskWatchActive           // 当前桌面观看端句柄（手机观看时为 nil）
	clipboard      desk.ClipboardBackend      // 仅测试可注入隔离剪贴板后端，nil 时走系统剪贴板
	dragPB         desk.DragPasteboardBackend // 仅测试可注入隔离拖拽剪贴板后端，nil 时走系统 NSPasteboardNameDrag
	// excludeWindows 是本机隐私屏保等需在整屏采集时排除的 CGWindowID，跨重启保留至窗口清除；
	// sessionExclude 是当前观看会话私有排除列表（如本机环回观看窗），随会话结束/抢占清空。
	excludeWindows     []uint32
	sessionExclude     []uint32
	excludeSeq         uint64
	excludeAppliedSeq  uint64        // 最近一次已写入 control 管道（或空闲落盘）的 excludeSeq
	excludeAckSeq      uint64        // 本机 GUI 已消费并回执的最新 deskLocalEvent.Seq，供拒绝切换时立即唤醒
	excludeAckReason   string        // 最近一次拒绝切换的原因码（如 password_required）
	excludeNotify      chan struct{} // 每次非空 excludeWindows 落管道后关闭重建，唤醒等待预垫遮罩的锁屏解锁
	shieldNotify       chan struct{} // 每次 excludeWindows 落管道或 ackSeq 推进后关闭重建，唤醒远程开关等待
	excludeWriteMu     sync.Mutex    // 串行按序向 control 下发最新排除列表，防并发倒序
	shieldNotifyMu     sync.Mutex    // 串行向观看端推送 shielded/unshielded，杜绝并发倒序状态
	notifiedShielded   bool          // 当前观看会话最近一次已推送给观看端的保护态
	subs               map[*deskSubscriber]struct{}
	outgoingWatchPeers map[string]int // 本机主动向外发起的桌面观看目标（instanceID 或 fingerprint），仅用于 desk.watch.open 防环（NH-4）
	// 最近一次知道的缺失授权：screen（屏幕录制）、accessibility（辅助功能）。只有看过一次才知道。
	missing     []string
	pauseGrace  time.Duration // 仅测试可覆盖，<= 0 时用默认 deskPauseGrace
	detachGrace time.Duration // 仅测试可覆盖，<= 0 时用默认 deskDetachGrace
}

type deskStartRequest struct {
	mobile.DeskRequest
	MaxLongEdge      int
	DirectMaxBitrate uint32
	Force            bool
	AutoVirtual      bool
	VirtualWidth     int
	VirtualHeight    int
	VirtualHiDPI     bool
	HideCursor       bool
	CaptureAudio     bool
	ExcludeWindows   []uint32 // 会话私有排除窗口（如本机环回观看窗）
}

type deskStartReady struct {
	mobile.DeskReady
	gen            uint64
	VirtualDisplay func(desk.VirtualDisplaySpec) error
	MatchMode      func(desk.MatchModeRequest) error
	RestoreMode    func(desk.RestoreModeRequest) error
	DropFiles      func(context.Context, desk.DropRequest) (desk.DropResult, error)
}

func (h mobileHost) Desk(ctx context.Context, req mobile.DeskRequest, notify func(mobile.DeskEvent)) (mobile.DeskReady, error) {
	return h.d.deskStart(ctx, req, notify)
}

// srcDefaultViewer 是没报名字的手机在看桌面时的叫法。
const srcDefaultViewer = "Phone"

func deskHostSupported(goos, edition string) bool {
	return slices.Contains(rpc.RemoteFeatures(goos, edition), "desk.v1")
}

func (d *Daemon) deskStart(ctx context.Context, req mobile.DeskRequest, notify func(mobile.DeskEvent)) (mobile.DeskReady, error) {
	res, err := d.deskStartEx(ctx, deskStartRequest{DeskRequest: req}, notify)
	if err != nil {
		return mobile.DeskReady{}, err
	}
	return res.DeskReady, nil
}

func (d *Daemon) deskStartEx(ctx context.Context, req deskStartRequest, notify func(mobile.DeskEvent)) (deskStartReady, error) {
	if !deskHostSupported(runtime.GOOS, Edition) {
		return deskStartReady{}, mobile.DeskError("desk_unsupported", "remote desktop is not available on this host")
	}
	codec, err := deskCodec(req.Codecs)
	if err != nil {
		return deskStartReady{}, err
	}
	d.desk.takeoverMu.Lock()
	defer d.desk.takeoverMu.Unlock()

	viewerName := req.Device
	if viewerName == "" {
		// 没报名字的手机：这个名字窗口和别的手机都会看到，常驻进程按用户选的语言写
		viewerName = errtext.MessageIn(errtext.SystemLang(), srcDefaultViewer)
	}

	var prevCancel context.CancelFunc
	var prevDone chan struct{}
	var prevWatch *deskWatchActive
	replacing := false

	d.desk.mu.Lock()
	// 同设备（非空 DeviceID）在会话仍活着（含暂停或分离宽限）时重新 subscribe：原地挂回原采集进程与虚拟屏，不冷重建。
	if !req.Force && req.DeviceID != "" {
		if s := d.desk.session; s != nil && !s.closing && !d.desk.stopped && s.runCtx.Err() == nil && s.deviceID == req.DeviceID {
			sameGen := s.gen
			d.desk.mu.Unlock()
			ready, err := d.deskReattachLocked(ctx, req.DeviceID, req.Secret, req.Nonce, req.Codecs, nil, false, notify)
			if err == nil {
				return deskStartReady{DeskReady: ready, gen: sameGen}, nil
			}
			// 恰好在间隙里进入 Closing：重新取锁走正常等待清理与冷启动路径
			d.desk.mu.Lock()
		}
	}
	// 旧会话已被取消、正在收尾清理时，在 takeoverMu 内等它释放再继续，避免快速重订误报 busy。
	if d.desk.viewer != "" && !req.Force && d.desk.runCtx != nil && d.desk.runCtx.Err() != nil && d.desk.doneCh != nil {
		waitDone := d.desk.doneCh
		d.desk.mu.Unlock()
		select {
		case <-waitDone:
		case <-ctx.Done():
			return deskStartReady{}, ctx.Err()
		}
		d.desk.mu.Lock()
	}
	if d.desk.viewer != "" {
		if !req.Force {
			curViewer := d.desk.viewer
			isPaused := d.desk.session != nil && d.desk.session.paused
			d.desk.mu.Unlock()
			return deskStartReady{}, mobile.DeskError("busy", busyErrorMsg(curViewer, isPaused))
		}
		// 原子代次抢占（MF-3）：推进代次，令旧清理协程按 gen 守卫抑制清空 viewer、
		// 抑制 deskAwake(false) 与抑制空 Viewer:"" 广播，防止隐私屏保误触自动重锁或闪现桌面。
		replacing = d.desk.cancel != nil
		prevCancel = d.desk.cancel
		prevDone = d.desk.doneCh
		prevWatch = d.desk.watch
		if prevSess := d.desk.session; prevSess != nil {
			prevSess.closing = true
			clear(prevSess.resumeToken)
			prevSess.resumeToken = nil
			if prevSess.graceTimer != nil {
				prevSess.graceTimer.Stop()
				prevSess.graceTimer = nil
			}
		}
		d.desk.gen++
		d.desk.runCtx = nil
		d.desk.cancel = nil
		d.desk.doneCh = nil
		d.desk.notify = nil
		d.desk.session = nil
		d.desk.control = nil
		d.desk.statsFn = nil
		d.desk.watch = nil
		d.desk.sessionExclude = nil
	}
	myGen := d.desk.gen + 1
	d.desk.gen = myGen
	d.desk.viewer = viewerName
	d.desk.stopped = false
	d.desk.sessionExclude = desk.NormalizeWindowIDs(req.ExcludeWindows)
	d.desk.mu.Unlock()

	if prevWatch != nil {
		prevWatch.cancelActiveDrop()
	}
	if prevCancel != nil {
		prevCancel()
	}
	if prevDone != nil {
		<-prevDone
	}

	ready, err := d.deskLaunch(ctx, req, codec, myGen, notify)
	if err != nil {
		d.desk.mu.Lock()
		var broadcastClear bool
		var clearSeq uint64
		if d.desk.gen == myGen {
			d.desk.viewer = ""
			d.desk.locked = false
			d.desk.runCtx = nil
			d.desk.cancel = nil
			d.desk.doneCh = nil
			d.desk.notify = nil
			d.desk.session = nil
			d.desk.control = nil
			d.desk.statsFn = nil
			d.desk.watch = nil
			d.desk.sessionExclude = nil
			if replacing {
				d.desk.seq++
				clearSeq = d.desk.seq
				broadcastClear = true
			}
		}
		d.desk.mu.Unlock()
		if broadcastClear {
			d.deskAwake(false)
			d.deskBroadcast(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: clearSeq})
		}
	}
	return ready, err
}

func (d *Daemon) deskLaunch(ctx context.Context, req deskStartRequest, codec string, myGen uint64, notify func(mobile.DeskEvent)) (deskStartReady, error) {
	maxEdge := req.MaxLongEdge
	if maxEdge <= 0 {
		maxEdge = 1920
	}
	if maxEdge > 5120 {
		maxEdge = 5120
	}
	args := []string{"--quiet", "--long-edge", strconv.Itoa(min(max(req.LongEdge, 2), maxEdge))}
	if codec == "h264" {
		args = append(args, "--codec", "h264")
	}
	if d.cfg.Home != "" {
		args = append(args, "--home", d.cfg.Home)
	}
	if req.AutoVirtual {
		args = append(args, "--auto-virtual")
	}
	if req.VirtualWidth > 0 && req.VirtualHeight > 0 {
		args = append(args, "--virtual-width", strconv.Itoa(req.VirtualWidth), "--virtual-height", strconv.Itoa(req.VirtualHeight))
		if !req.VirtualHiDPI {
			args = append(args, "--virtual-hidpi=false")
		}
	}
	if req.HideCursor {
		args = append(args, "--hide-cursor")
	}
	if req.CaptureAudio {
		args = append(args, "--audio")
	}
	// 测试用：在 iOS 模拟器上看时排除模拟器窗口，不然它被录进画面形成回环
	for _, id := range strings.Split(os.Getenv("POSSE_DESK_EXCLUDE"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			args = append(args, "--exclude-app", id)
		}
	}
	sessionExclude := desk.NormalizeWindowIDs(req.ExcludeWindows)
	mergedExclude := func() []uint32 {
		base := d.deskExcludeWindows()
		if len(sessionExclude) == 0 {
			return base
		}
		all := make([]uint32, 0, len(base)+len(sessionExclude))
		all = append(all, base...)
		all = append(all, sessionExclude...)
		return desk.NormalizeWindowIDs(all)
	}
	var resolution atomic.Uint32
	resolution.Store(desk.PinnedResolution(int64(req.Resolution)))
	var lastSpawnMu sync.Mutex
	var lastSpawnExclude []uint32
	spawn := func(display uint32) (deskProc, []byte, byte, bool, error) {
		exWins := mergedExclude()
		spawnArgs := append(deskSpawnArgs(args, display), "--resolution", strconv.Itoa(int(resolution.Load())))
		for _, id := range exWins {
			spawnArgs = append(spawnArgs, "--exclude-window", strconv.FormatUint(uint64(id), 10))
		}
		proc, head, status, locked, err := deskSpawnFirst(spawnArgs)
		if err == nil {
			lastSpawnMu.Lock()
			lastSpawnExclude = exWins
			lastSpawnMu.Unlock()
		}
		if status != 0 {
			d.deskNoteStatus(status)
		}
		return proc, head, status, locked, err
	}
	proc, head, status, initLocked, err := spawn(req.Display)
	switch {
	case status == desk.StatusNoScreen:
		return deskStartReady{}, mobile.DeskError("permission_screen", "Posse is not allowed to record the screen yet")
	case err != nil:
		return deskStartReady{}, mobile.DeskError("capture_failed", err.Error())
	}
	abort := func() { stopDeskProc(proc) }
	d.deskClearMissing("screen")
	relayCfg := d.deskRelay()
	routeOpts := desk.RouteOptions{Relay: relayCfg.Relay, Cred: relayCfg.Credential()}
	var tsHost string
	if d.ts != nil && d.ts.IsRunning() {
		if ip, ok := d.ts.IPv4(); ok {
			routeOpts.TSListen = d.ts.ListenPacket
			routeOpts.TSIsDERP = func(addr net.Addr) bool {
				qctx, qcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer qcancel()
				return d.ts.PeerRouteByAddr(qctx, addr).IsDERP()
			}
			tsHost = ip.String()
		}
	}
	conn, err := desk.ListenRoutesWithOptions(routeOpts)
	if err != nil {
		abort()
		return deskStartReady{}, mobile.DeskError("capture_failed", err.Error())
	}
	if conn.TSPort() == 0 {
		tsHost = ""
	}
	toMobile, toMac, err := desk.DeriveKeys(req.Secret, req.Nonce)
	if err != nil {
		conn.Close()
		abort()
		return deskStartReady{}, err
	}
	// 有 DeviceID 的手机会话 runCtx 与单条传输连接解耦（断链进入 Detached 宽限）；
	// 无 DeviceID 的桌面端观看/旧调用仍由 ctx 同步取消，避免取消后立即重订命中调度竞态误报 busy。
	var runCtx context.Context
	var cancel context.CancelFunc
	if req.DeviceID != "" {
		runCtx, cancel = context.WithCancel(context.Background())
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}
	attachCtx, attachCancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	sink := newDeskAttachSink(notify)
	var initToken []byte
	if req.DeviceID != "" {
		initToken = newResumeToken()
	}
	sess := &deskSession{
		gen:          myGen,
		deviceID:     req.DeviceID,
		viewer:       req.Device,
		codec:        codec,
		runCtx:       runCtx,
		runCancel:    cancel,
		doneCh:       doneCh,
		routes:       conn,
		attachGen:    1,
		attached:     true,
		resumeToken:  initToken,
		sink:         sink,
		attachCancel: attachCancel,
	}
	d.desk.mu.Lock()
	d.desk.runCtx = runCtx
	d.desk.cancel = cancel
	d.desk.doneCh = doneCh
	d.desk.notify = sink.send
	d.desk.session = sess
	initShielded := len(d.desk.excludeWindows) > 0
	d.desk.notifiedShielded = initShielded
	d.desk.locked = initLocked
	d.desk.seq++
	viewer := d.desk.viewer
	locked := d.desk.locked
	seq := d.desk.seq
	d.desk.mu.Unlock()
	d.deskBroadcast(deskLocalEvent{Event: "viewer", Viewer: viewer, Locked: locked, Seq: seq})
	d.deskAwake(true)
	port := conn.Port()
	relay, relayToken := conn.Relay()
	log.Printf("desk: %s watching, udp %d, %s", req.Device, port, codec)

	done := make(chan error, 1)
	frames, out := io.Pipe()
	helper := newDeskHelper(func(display uint32) (deskProc, []byte, byte, error) {
		p, h, st, _, e := spawn(display)
		return p, h, st, e
	}, proc, req.Display, out)
	control := desk.LockWriter(helper)
	sess.control = control
	var virtualMu sync.Mutex
	var activeVirtual *desk.VirtualDisplaySpec
	// 子进程意外重启后在切换到新管道前立即重放排除窗口集合、活跃虚拟屏与暂停状态，
	// 避免重启空档采到黑屏、丢失虚拟屏或暂停期全速编码。
	helper.onRestart = func(w io.Writer) error {
		cur := mergedExclude()
		lastSpawnMu.Lock()
		same := slices.Equal(cur, lastSpawnExclude)
		lastSpawnMu.Unlock()
		if !same {
			if err := desk.WriteControl(w, desk.Control{Kind: desk.CtrlExcludeWindows, Windows: cur}); err != nil {
				return err
			}
		}
		virtualMu.Lock()
		var vspec *desk.VirtualDisplaySpec
		if activeVirtual != nil {
			cp := *activeVirtual
			vspec = &cp
		}
		virtualMu.Unlock()
		if vspec != nil {
			if err := desk.WriteControl(w, desk.Control{Kind: desk.CtrlVirtualDisplay, VirtualDisplay: vspec}); err != nil {
				return err
			}
		}
		if d.deskSessionPaused(myGen) {
			if err := desk.WriteControl(w, desk.Control{Kind: desk.CtrlPause, Paused: true}); err != nil {
				return err
			}
		}
		return nil
	}
	// 注册控制管道并补齐子进程拉起空档内变化的排除窗口集合，串行按序写入避免倒序。
	d.desk.excludeWriteMu.Lock()
	d.desk.mu.Lock()
	d.desk.control = control
	d.desk.mu.Unlock()
	curExclude := mergedExclude()
	lastSpawnMu.Lock()
	initExclude := slices.Clone(lastSpawnExclude)
	lastSpawnMu.Unlock()
	if !slices.Equal(curExclude, initExclude) {
		_ = desk.WriteControl(control, desk.Control{Kind: desk.CtrlExcludeWindows, Windows: curExclude})
	}
	d.desk.excludeWriteMu.Unlock()
	go helper.run()
	// 子进程回的窗口列表；一次只问一个，问的人等不到就不要了
	windows := make(chan []byte, 1)
	var wmu sync.Mutex
	fpsChanges := make(chan uint32)
	resolutionChanges := make(chan desk.ResolutionChange)
	ctrlReady := make(chan *desk.CastControl, 1)
	go func() {
		done <- desk.Serve(io.MultiReader(bytes.NewReader(head), frames), control, desk.CastConfig{
			Conn: conn, ToMobile: toMobile, ToMac: toMac, IsRelay: conn.IsRelay,
			FPS: req.FPS, FPSChanges: fpsChanges,
			Resolution: req.Resolution, ResolutionChanges: resolutionChanges,
			DirectMaxBitrate: req.DirectMaxBitrate,
			OnControlReady: func(cc *desk.CastControl) {
				d.desk.mu.Lock()
				if d.desk.session == sess {
					sess.castCtrl = cc
				}
				d.desk.mu.Unlock()
				select {
				case ctrlReady <- cc:
				default:
				}
			},
			OnStatsReady: func(fn func() desk.CastStats) {
				d.desk.mu.Lock()
				if d.desk.gen == myGen {
					d.desk.statsFn = fn
				}
				d.desk.mu.Unlock()
			},
			OnCongestion: func(snap desk.CongestionSnapshot) {
				d.desk.mu.Lock()
				if d.desk.gen == myGen {
					d.desk.congestion = snap
				}
				d.desk.mu.Unlock()
			},
			OnDropResult: func(res desk.DropResult) {
				d.desk.mu.Lock()
				ch := d.desk.dropWaiters[res.DropID]
				if ch != nil {
					delete(d.desk.dropWaiters, res.DropID)
				}
				d.desk.mu.Unlock()
				if ch != nil {
					select {
					case ch <- res:
					default:
					}
				}
			},
			OnMoveWindowResult: func(res desk.MoveWindowResult) {
				d.desk.mu.Lock()
				var ch chan desk.MoveWindowResult
				if d.desk.gen == myGen && len(d.desk.moveWinWaiters) > 0 {
					ch = d.desk.moveWinWaiters[0]
					d.desk.moveWinWaiters = d.desk.moveWinWaiters[1:]
				}
				d.desk.mu.Unlock()
				if ch != nil {
					select {
					case ch <- res:
					default:
					}
				}
			},
			OnInput: desk.NewInputForwarderWithHook(control, d.deskOnInputEvents),
			OnDisplays: func(ds desk.Displays) {
				d.deskEmitDisplays(myGen, ds)
			},
			OnWindows: func(b []byte) {
				select {
				case windows <- bytes.Clone(b):
				default:
				}
			},
			OnStatus: func(code byte) {
				d.deskNoteStatus(code)
				switch code {
				case desk.StatusLocked:
					// 锁屏时照常采集，手机在锁屏界面上输密码解锁
					d.deskSetLocked(true)
					d.deskEmitEvent(myGen, mobile.DeskEvent{Type: "state", State: "locked"})
				case desk.StatusUnlocked:
					d.deskSetLocked(false)
					d.deskEmitEvent(myGen, mobile.DeskEvent{Type: "state", State: "unlocked"})
				case desk.StatusPasswordTyped:
					d.deskBroadcastCurrent("password_typed")
					d.deskEmitEvent(myGen, mobile.DeskEvent{Type: "state", State: "password_typed"})
				case desk.StatusNoAccessibility:
					d.deskEmitEvent(myGen, mobile.DeskEvent{Type: "state", State: "no_accessibility"})
				case desk.StatusAccessibility:
					d.deskEmitEvent(myGen, mobile.DeskEvent{Type: "state", State: "accessibility"})
				}
			},
		})
	}()
	go func() {
		doneClosed := false
		closeDone := func() {
			if !doneClosed {
				doneClosed = true
				close(doneCh)
			}
		}
		defer closeDone()
		var serveErr error
		served := false
		select {
		case serveErr = <-done:
			served = true
		case <-runCtx.Done():
		}
		// 在 cancel() 之前采样上游 ctx 取消态，避免 cancel() 本身把异常退出误判为 unsubscribed。
		callerCanceled := req.DeviceID == "" && ctx.Err() != nil
		// 关控制管道子进程就退出、松开按着的键；关 UDP 让 Serve 返回
		helper.close()
		conn.Close()
		if !served {
			serveErr = <-done
		}
		frames.Close()
		<-helper.done
		cancel()

		d.desk.mu.Lock()
		isCurrent := d.desk.gen == myGen
		byUser := isCurrent && d.desk.stopped
		takenOver := !isCurrent
		wasUnsub := sess.unsubscribed
		sess.closing = true
		clear(sess.resumeToken)
		sess.resumeToken = nil
		if sess.graceTimer != nil {
			sess.graceTimer.Stop()
			sess.graceTimer = nil
		}
		finalSink := sess.sink
		sess.sink = nil
		finalAttachCancel := sess.attachCancel
		sess.attachCancel = nil
		var endSeq uint64
		var endedWatch *deskWatchActive
		if isCurrent {
			endedWatch = d.desk.watch
			d.desk.viewer, d.desk.locked, d.desk.runCtx, d.desk.cancel, d.desk.doneCh, d.desk.notify, d.desk.session, d.desk.control, d.desk.statsFn, d.desk.watch, d.desk.sessionExclude, d.desk.stopped = "", false, nil, nil, nil, nil, nil, nil, nil, nil, nil, false
			d.desk.congestion = desk.CongestionSnapshot{}
			for id, ch := range d.desk.dropWaiters {
				close(ch)
				delete(d.desk.dropWaiters, id)
			}
			for _, ch := range d.desk.moveWinWaiters {
				close(ch)
			}
			d.desk.moveWinWaiters = nil
			d.desk.seq++
			endSeq = d.desk.seq
		}
		d.desk.mu.Unlock()
		if finalAttachCancel != nil {
			finalAttachCancel()
		}
		if endedWatch != nil {
			endedWatch.cancelActiveDrop()
		}
		if isCurrent {
			d.deskAwake(false)
			d.deskBroadcast(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: endSeq})
		}
		// 状态与子进程均已清完，先释放 doneCh，避免旧半开连接的阻塞写拖住 takeoverMu。
		closeDone()
		reason := deskEndReason(serveErr, byUser, wasUnsub || callerCanceled)
		if takenOver {
			reason = "taken_over"
		}
		log.Printf("desk: %s stopped: %s (%v)", req.Device, reason, serveErr)
		if finalSink != nil {
			finalSink.closeWithEnd(reason)
		}
	}()
	base := mobile.DeskReady{Port: port, Codec: codec, TSHost: tsHost, TSPort: conn.TSPort(), Relay: relay, RelayToken: relayToken,
		Shielded: initShielded,
		Display: func(id uint32) error {
			return desk.WriteControl(control, desk.Control{Kind: desk.CtrlDisplay, Display: id})
		},
		Window: func(id uint32) error {
			return desk.WriteControl(control, desk.Control{Kind: desk.CtrlWindow, Window: id})
		},
		FPS: func(fps uint32) error {
			select {
			case fpsChanges <- fps:
				return nil
			case <-runCtx.Done():
				return mobile.DeskError("unavailable", "not watching the desktop")
			}
		},
		Resolution: func(ctx context.Context, value uint32) error {
			value = desk.PinnedResolution(int64(value))
			change := desk.ResolutionChange{Resolution: value, Done: make(chan error, 1)}
			select {
			case resolutionChanges <- change:
				resolution.Store(value)
			case <-ctx.Done():
				return ctx.Err()
			case <-runCtx.Done():
				return mobile.DeskError("unavailable", "not watching the desktop")
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-change.Done:
				if err != nil {
					log.Printf("desk: change resolution: %v", err)
					return mobile.DeskError("unavailable", "could not change desktop resolution")
				}
				return nil
			case <-runCtx.Done():
				return mobile.DeskError("unavailable", "not watching the desktop")
			}
		},
		Windows: func(ctx context.Context) (json.RawMessage, error) {
			wmu.Lock()
			defer wmu.Unlock()
			// 上一次问了没等到的回答可能这时才到，先清掉
			select {
			case <-windows:
			default:
			}
			if err := desk.WriteControl(control, desk.Control{Kind: desk.CtrlWindows}); err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			select {
			case b := <-windows:
				return b, nil
			case <-ctx.Done():
				return nil, mobile.DeskError("timeout", "the capture helper did not list windows")
			}
		},
	}
	if Edition != "headless" {
		base.Shield = func(shieldCtx context.Context, on bool) (bool, error) {
			return d.deskSetShield(shieldCtx, runCtx, on)
		}
	}
	if runtime.GOOS == "darwin" {
		base.VirtualDisplay = func(spec mobile.DeskVirtualDisplaySpec) error {
			ds := desk.VirtualDisplaySpec{
				Width:       spec.Width,
				Height:      spec.Height,
				HiDPI:       spec.HiDPI,
				RefreshRate: spec.RefreshRate,
				Primary:     spec.Primary,
			}
			if err := ds.Validate(); err != nil {
				return mobile.DeskError("bad_params", err.Error())
			}
			if err := desk.WriteControl(control, desk.Control{Kind: desk.CtrlVirtualDisplay, VirtualDisplay: &ds}); err != nil {
				return err
			}
			virtualMu.Lock()
			if ds.Width == 0 && ds.Height == 0 {
				activeVirtual = nil
			} else {
				cp := ds
				activeVirtual = &cp
			}
			virtualMu.Unlock()
			return nil
		}
		base.MoveActiveWindow = func(windowID uint32) error {
			ch := make(chan desk.MoveWindowResult, 1)
			d.desk.mu.Lock()
			if d.desk.gen != myGen {
				d.desk.mu.Unlock()
				return mobile.DeskError("session_ended", "desk session ended")
			}
			d.desk.moveWinWaiters = append(d.desk.moveWinWaiters, ch)
			d.desk.mu.Unlock()
			removeWaiter := func() {
				d.desk.mu.Lock()
				for i, w := range d.desk.moveWinWaiters {
					if w == ch {
						d.desk.moveWinWaiters = append(d.desk.moveWinWaiters[:i], d.desk.moveWinWaiters[i+1:]...)
						break
					}
				}
				d.desk.mu.Unlock()
			}
			if err := desk.WriteControl(control, desk.Control{Kind: desk.CtrlMoveActiveWindow, Window: windowID}); err != nil {
				removeWaiter()
				return err
			}
			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			select {
			case res, ok := <-ch:
				if !ok {
					return mobile.DeskError("session_ended", "desk session ended")
				}
				if !res.OK {
					code := "move_failed"
					if strings.Contains(res.Error, "no active virtual display") {
						code = "unavailable"
					}
					return mobile.DeskError(code, res.Error)
				}
				return nil
			case <-timer.C:
				removeWaiter()
				return mobile.DeskError("timeout", "move window timed out")
			case <-runCtx.Done():
				removeWaiter()
				return mobile.DeskError("session_ended", "desk session ended")
			}
		}
	}
	if relay != "" {
		base.Punch = func(ctx context.Context, phone string) (string, error) {
			return deskPunch(ctx, conn, phone)
		}
	}
	sess.baseReady = base
	// 等 Serve 同步注册完 CastControl，避免刚发完 ready 紧跟的 desk.pause 命中空指针。
	select {
	case <-ctrlReady:
	case <-doneCh:
	}
	go d.deskWatchAttach(attachCtx, sess, 1)
	ready := deskStartReady{
		DeskReady: d.deskBindReady(sess, 1, false),
		gen:       myGen,
		VirtualDisplay: func(spec desk.VirtualDisplaySpec) error {
			if err := spec.Validate(); err != nil {
				return err
			}
			return desk.WriteControl(control, desk.Control{Kind: desk.CtrlVirtualDisplay, VirtualDisplay: &spec})
		},
		MatchMode: func(req desk.MatchModeRequest) error {
			if req.Width <= 0 || req.Height <= 0 {
				return mobile.DeskError("bad_params", "width and height must be positive")
			}
			return desk.WriteControl(control, desk.Control{Kind: desk.CtrlMatchMode, MatchMode: &req})
		},
		RestoreMode: func(req desk.RestoreModeRequest) error {
			return desk.WriteControl(control, desk.Control{Kind: desk.CtrlRestoreMode, RestoreMode: &req})
		},
		DropFiles: func(dropCtx context.Context, req desk.DropRequest) (desk.DropResult, error) {
			if !desk.ValidDropID(req.DropID) || len(req.Paths) == 0 {
				return desk.DropResult{DropID: req.DropID, Reason: "bad_params"}, nil
			}
			ch := make(chan desk.DropResult, 1)
			d.desk.mu.Lock()
			if d.desk.gen != myGen {
				d.desk.mu.Unlock()
				return desk.DropResult{DropID: req.DropID, Reason: "session_ended"}, nil
			}
			if d.desk.dropWaiters == nil {
				d.desk.dropWaiters = map[string]chan desk.DropResult{}
			}
			d.desk.dropWaiters[req.DropID] = ch
			d.desk.mu.Unlock()
			defer func() {
				d.desk.mu.Lock()
				delete(d.desk.dropWaiters, req.DropID)
				d.desk.mu.Unlock()
			}()
			if err := desk.WriteControl(control, desk.Control{Kind: desk.CtrlDropFiles, Drop: &req}); err != nil {
				return desk.DropResult{DropID: req.DropID, Reason: "write_failed"}, err
			}
			select {
			case res, ok := <-ch:
				if !ok {
					return desk.DropResult{DropID: req.DropID, Reason: "session_ended"}, nil
				}
				return res, nil
			case <-dropCtx.Done():
				return desk.DropResult{DropID: req.DropID, Reason: "timeout"}, dropCtx.Err()
			case <-runCtx.Done():
				return desk.DropResult{DropID: req.DropID, Reason: "session_ended"}, nil
			}
		},
	}
	return ready, nil
}

// deskPunchFor 是两端互发打洞包的时长，和手机 QUIC 打洞一样。
const deskPunchFor = 4 * time.Second

// deskPunch 是看桌面打洞的 Mac 一侧：问出出口 socket 的公网地址回给手机，同时从它向手机连发打洞包。
// 手机打通后从公网地址发来的 hello、report 解得开，Serve 就改发直连（notePeer）。
func deskPunch(ctx context.Context, conn *desk.Routes, phone string) (string, error) {
	peer, err := net.ResolveUDPAddr("udp4", phone)
	if err != nil || peer.IP == nil || peer.Port == 0 {
		return "", mobile.DeskError("bad_params", fmt.Sprintf("phone address %q", phone))
	}
	pub, err := conn.Public(ctx)
	if err != nil {
		log.Printf("desk: punch: %v", err)
		return "", mobile.DeskError("unavailable", err.Error())
	}
	log.Printf("desk: punch: phone at %s, mac at %s", peer, pub)
	go conn.PunchTo(peer, deskPunchFor)
	return pub.String(), nil
}

// deskCodec 在手机能解的编码里选一个。手机不报时按 HEVC：iPhone 都能硬解。
func deskCodec(codecs []string) (string, error) {
	if len(codecs) == 0 || slices.Contains(codecs, "hevc") {
		return "hevc", nil
	}
	if slices.Contains(codecs, "h264") {
		return "h264", nil
	}
	return "", mobile.DeskError("unsupported_codec", "this computer supports none of the codecs the phone reported")
}

// deskFirstFrames 读到子进程的第一帧配置为止，返回读过的帧（原样交给 Serve 接着处理）及首帧里的初始锁屏态。
// 配置之前出现的没授权作为 status 返回；锁屏、缺辅助功能不挡开始，留在 head 里由 Serve 照常处理。
func deskFirstFrames(r io.Reader) (head []byte, status byte, locked bool, err error) {
	type result struct {
		head   []byte
		status byte
		locked bool
		err    error
	}
	ch := make(chan result, 1)
	go func() {
		var buf bytes.Buffer
		var st byte
		var isLocked bool
		for {
			f, err := desk.ReadFrame(r)
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = errors.New("capture exited before the first frame")
				}
				ch <- result{buf.Bytes(), st, isLocked, err}
				return
			}
			desk.WriteFrame(&buf, f)
			switch f.Kind {
			case desk.KindStatus:
				if len(f.Payload) > 0 {
					switch f.Payload[0] {
					case desk.StatusNoScreen:
						st = f.Payload[0]
					case desk.StatusLocked:
						isLocked = true
					case desk.StatusUnlocked:
						isLocked = false
					}
				}
			case desk.KindConfig:
				ch <- result{buf.Bytes(), st, isLocked, nil}
				return
			}
		}
	}()
	select {
	case r := <-ch:
		return r.head, r.status, r.locked, r.err
	case <-time.After(deskStartTimeout):
		return nil, 0, false, errors.New("capture did not start in time")
	}
}

// deskEndReason 是推给手机的结束理由，固定的几个词。
func deskEndReason(err error, byUser, unsubscribed bool) string {
	switch {
	case byUser:
		return "stopped"
	case unsubscribed:
		return "unsubscribed"
	case errors.Is(err, desk.ErrNoReport), errors.Is(err, desk.ErrNoHello):
		return "no_report"
	default:
		return "capture_failed"
	}
}

func (d *Daemon) deskNoteStatus(code byte) {
	switch code {
	case desk.StatusNoScreen:
		d.deskAddMissing("screen")
	case desk.StatusNoAccessibility:
		d.deskAddMissing("accessibility")
	case desk.StatusAccessibility:
		d.deskClearMissing("accessibility")
	}
}

func (d *Daemon) deskAddMissing(what string) {
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	if !slices.Contains(d.desk.missing, what) {
		d.desk.missing = append(d.desk.missing, what)
	}
}

func (d *Daemon) deskClearMissing(what string) {
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	d.desk.missing = slices.DeleteFunc(d.desk.missing, func(s string) bool { return s == what })
}

func (d *Daemon) deskAwake(on bool) {
	if d.awake == nil {
		return
	}
	d.awake.setViewing(on)
	d.refreshAwake()
}

// deskStatus 给 daemon.status：谁在看，缺哪几项授权。仅在采集真正就绪后才对外报告 viewer，
// 避免申请录屏权限或启动失败空档被误判为正在看桌面。
func (d *Daemon) deskStatus() (viewer string, missing []string) {
	v, m, _ := d.deskStatusWithSeq()
	return v, m
}

func (d *Daemon) deskStatusWithSeq() (viewer string, missing []string, seq uint64) {
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	if d.desk.cancel == nil {
		return "", slices.Clone(d.desk.missing), d.desk.seq
	}
	return d.desk.viewer, slices.Clone(d.desk.missing), d.desk.seq
}

// deskStop 是桌面手机页的「停止」。
func (d *Daemon) deskStop(ctx context.Context, _ json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "desk.stop"); err != nil {
		return nil, err
	}
	d.desk.mu.Lock()
	cancel := d.desk.cancel
	if cancel != nil {
		d.desk.stopped = true
		if s := d.desk.session; s != nil {
			s.closing = true
			clear(s.resumeToken)
			s.resumeToken = nil
			if s.graceTimer != nil {
				s.graceTimer.Stop()
				s.graceTimer = nil
			}
		}
	}
	d.desk.mu.Unlock()
	if cancel == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "nobody is watching the desktop")
	}
	cancel()
	return map[string]bool{"stopped": true}, nil
}

// deskExcludeWindows 返回当前整屏采集需排除的窗口 ID 副本。
func (d *Daemon) deskExcludeWindows() []uint32 {
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	return slices.Clone(d.desk.excludeWindows)
}

// deskUpdateExcludeWindows 更新需排除的窗口 ID；若正在看桌面，串行按最新版本（含会话私有排除窗）向控制管道热更新。
func (d *Daemon) deskUpdateExcludeWindows(ids []uint32) {
	d.deskUpdateExcludeWindowsAck(ids, 0, "")
}

func (d *Daemon) deskUpdateExcludeWindowsAck(ids []uint32, ackSeq uint64, ackReason string) {
	norm := desk.NormalizeWindowIDs(ids)
	d.desk.mu.Lock()
	// 仅采纳属于当前 Daemon 序号范围内的回执，丢弃跨进程重启残留的越界旧 ackSeq。
	if ackSeq > 0 && ackSeq <= d.desk.seq {
		if ackSeq > d.desk.excludeAckSeq {
			d.desk.excludeAckSeq = ackSeq
			d.desk.excludeAckReason = ackReason
		} else if ackSeq == d.desk.excludeAckSeq && ackReason != "" {
			d.desk.excludeAckReason = ackReason
		}
	}
	if slices.Equal(d.desk.excludeWindows, norm) && d.desk.excludeAppliedSeq == d.desk.excludeSeq {
		if d.desk.shieldNotify != nil {
			close(d.desk.shieldNotify)
			d.desk.shieldNotify = nil
		}
		d.desk.mu.Unlock()
		d.deskPushShieldState()
		return
	}
	d.desk.excludeWindows = norm
	d.desk.excludeSeq++
	d.desk.mu.Unlock()

	d.desk.excludeWriteMu.Lock()
	d.desk.mu.Lock()
	ctrl := d.desk.control
	latest := slices.Clone(d.desk.excludeWindows)
	if len(d.desk.sessionExclude) > 0 {
		latest = desk.NormalizeWindowIDs(append(latest, d.desk.sessionExclude...))
	}
	latestSeq := d.desk.excludeSeq
	d.desk.mu.Unlock()
	if ctrl != nil {
		_ = desk.WriteControl(ctrl, desk.Control{Kind: desk.CtrlExcludeWindows, Windows: latest})
	}
	// 等 CtrlExcludeWindows 真正写进控制管道后再推进 excludeAppliedSeq 并唤醒等待方，
	// 确保并发 deskOnInputEvents / deskSetShield 不会抢跑未落管道的状态。
	d.desk.mu.Lock()
	if d.desk.excludeAppliedSeq < latestSeq {
		d.desk.excludeAppliedSeq = latestSeq
	}
	if d.desk.excludeAppliedSeq == d.desk.excludeSeq {
		if len(d.desk.excludeWindows) > 0 && d.desk.excludeNotify != nil {
			close(d.desk.excludeNotify)
			d.desk.excludeNotify = nil
		}
		if d.desk.shieldNotify != nil {
			close(d.desk.shieldNotify)
			d.desk.shieldNotify = nil
		}
	}
	d.desk.mu.Unlock()
	d.desk.excludeWriteMu.Unlock()

	d.deskPushShieldState()
}

// deskPushShieldState 串行向当前观看会话推送最新的保护态，避免并发更新导致 shielded/unshielded 乱序到达手机。
func (d *Daemon) deskPushShieldState() {
	d.desk.shieldNotifyMu.Lock()
	defer d.desk.shieldNotifyMu.Unlock()
	for {
		d.desk.mu.Lock()
		notifyFn := d.desk.notify
		applied := d.desk.excludeAppliedSeq == d.desk.excludeSeq
		now := len(d.desk.excludeWindows) > 0
		if notifyFn == nil || !applied || d.desk.notifiedShielded == now {
			d.desk.mu.Unlock()
			return
		}
		d.desk.notifiedShielded = now
		d.desk.mu.Unlock()

		state := "unshielded"
		if now {
			state = "shielded"
		}
		notifyFn(mobile.DeskEvent{Type: "state", State: state})
	}
}

// deskSetShield 请求本机桌面窗口开启或关闭实体屏隐私黑屏保护，并等待遮罩窗口列表落管道确认。
func (d *Daemon) deskSetShield(ctx, runCtx context.Context, on bool) (bool, error) {
	d.desk.mu.Lock()
	if len(d.desk.subs) == 0 {
		d.desk.mu.Unlock()
		return false, mobile.DeskError("unavailable", "desktop window is not running")
	}
	cur := len(d.desk.excludeWindows) > 0
	if cur == on && d.desk.excludeAppliedSeq == d.desk.excludeSeq {
		d.desk.mu.Unlock()
		return cur, nil
	}
	if d.desk.shieldNotify == nil {
		d.desk.shieldNotify = make(chan struct{})
	}
	waitCh := d.desk.shieldNotify
	d.desk.seq++
	viewer := ""
	if d.desk.cancel != nil {
		viewer = d.desk.viewer
	}
	locked := d.desk.locked
	seq := d.desk.seq
	d.desk.mu.Unlock()

	ev := "shield_off"
	if on {
		ev = "shield_on"
	}
	d.deskBroadcast(deskLocalEvent{Event: ev, Viewer: viewer, Locked: locked, Seq: seq})

	for {
		select {
		case <-waitCh:
			d.desk.mu.Lock()
			applied := d.desk.excludeAppliedSeq == d.desk.excludeSeq
			now := len(d.desk.excludeWindows) > 0
			if applied && now == on {
				d.desk.mu.Unlock()
				return now, nil
			}
			if applied && d.desk.excludeAckSeq >= seq {
				reason := d.desk.excludeAckReason
				d.desk.mu.Unlock()
				if reason == "password_required" {
					return now, mobile.DeskError("password_required", "set a screen saver password on your Mac first")
				}
				return now, mobile.DeskError("unavailable", "desktop privacy shield cannot be changed right now")
			}
			if d.desk.shieldNotify == nil {
				d.desk.shieldNotify = make(chan struct{})
			}
			waitCh = d.desk.shieldNotify
			d.desk.mu.Unlock()
		case <-ctx.Done():
			return len(d.deskExcludeWindows()) > 0, ctx.Err()
		case <-runCtx.Done():
			return false, mobile.DeskError("unavailable", "not watching the desktop")
		}
	}
}

// allowLocalAdmin 要求调用必须来自本机 Unix Socket 非终端进程（无有效 PeerPID 一律 Fail-Closed 拒绝），
// 防止经免 SSH QUIC 直连、desktop.call 转发或托管终端子进程越权操作本机管理接口。
func (d *Daemon) allowLocalAdmin(ctx context.Context, method string) error {
	if isDesktopRequest(ctx) {
		return rpc.Errorf(rpc.CodePermissionDenied, "%s is local-only", method)
	}
	peerPID, ok := rpc.PeerPID(ctx)
	if !ok || peerPID <= 0 {
		return rpc.Errorf(rpc.CodePermissionDenied, "%s requires a local unix socket peer", method)
	}
	for _, s := range d.sessionsIn("") {
		if s == nil || !s.Running() {
			continue
		}
		if root := s.Pid(); root > 0 && isDescendantOrSamePID(root, peerPID) {
			return rpc.Errorf(rpc.CodePermissionDenied, "%s is not available from terminal sessions", method)
		}
	}
	return nil
}

// deskAllowLocalGUI 检查本机 GUI 专属 RPC（desk.excludeWindows / desk.subscribe）：
// 拒绝远端桌面转发、无头服务端、缺少本机 PeerPID 的非 Unix 连接（MF-v2-1 Fail-Closed），以及托管终端子进程越权直连 socket。
func (d *Daemon) deskAllowLocalGUI(ctx context.Context, method string) error {
	if Edition == "headless" {
		return rpc.Errorf(rpc.CodePermissionDenied, "%s is local-only", method)
	}
	return d.allowLocalAdmin(ctx, method)
}

// deskSetExcludeWindows 接收本机窗口上报的屏保遮罩窗口 ID 列表（拒绝经 desktop.call 转发的远端调用）。
func (d *Daemon) deskSetExcludeWindows(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskAllowLocalGUI(ctx, "desk.excludeWindows"); err != nil {
		return nil, err
	}
	var p struct {
		Windows   []uint32 `json:"windows"`
		AckSeq    uint64   `json:"ackSeq"`
		AckReason string   `json:"ackReason"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	norm := desk.NormalizeWindowIDs(p.Windows)
	if len(norm) > desk.MaxExcludeWindows {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "too many excluded windows (max %d)", desk.MaxExcludeWindows)
	}
	d.deskUpdateExcludeWindowsAck(norm, p.AckSeq, p.AckReason)
	return map[string]bool{"ok": true}, nil
}

func (d *Daemon) deskSetLocked(locked bool) {
	d.desk.mu.Lock()
	d.desk.locked = locked
	d.desk.seq++
	viewer := ""
	if d.desk.cancel != nil {
		viewer = d.desk.viewer
	}
	seq := d.desk.seq
	d.desk.mu.Unlock()
	ev := "unlocked"
	if locked {
		ev = "locked"
	}
	d.deskBroadcast(deskLocalEvent{Event: ev, Viewer: viewer, Locked: locked, Seq: seq})
}

func (d *Daemon) deskBroadcastCurrent(event string) {
	d.desk.mu.Lock()
	d.desk.seq++
	viewer := ""
	if d.desk.cancel != nil {
		viewer = d.desk.viewer
	}
	locked := d.desk.locked
	seq := d.desk.seq
	d.desk.mu.Unlock()
	d.deskBroadcast(deskLocalEvent{Event: event, Viewer: viewer, Locked: locked, Seq: seq})
}

func (d *Daemon) deskBroadcast(ev deskLocalEvent) {
	d.desk.mu.Lock()
	subs := make([]*deskSubscriber, 0, len(d.desk.subs))
	for s := range d.desk.subs {
		subs = append(subs, s)
	}
	d.desk.mu.Unlock()
	for _, s := range subs {
		select {
		case s.ch <- ev:
		default:
			// 队列满时丢弃最旧事件，保证最新状态不丢失。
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
}

// deskOnInputEvents 在输入事件写入采集子进程前检查手机是否正在发起系统锁屏解锁，
// 提前通知本机 GUI 在 loginwindow 下方预垫隐私屏保遮罩并等待 excludeWindows 就绪，实现解锁零闪现。
func (d *Daemon) deskOnInputEvents(events []desk.Event) {
	d.desk.mu.Lock()
	locked := d.desk.locked
	viewer := ""
	if d.desk.cancel != nil {
		viewer = d.desk.viewer
	}
	hasSub := len(d.desk.subs) > 0
	hasExclude := len(d.desk.excludeWindows) > 0 && d.desk.excludeAppliedSeq == d.desk.excludeSeq
	var waitCh chan struct{}
	attempt := false
	for _, ev := range events {
		if ev.Kind == desk.EventPassword || (locked && ev.Kind == desk.EventText) {
			attempt = true
			break
		}
	}
	var seq uint64
	if attempt {
		d.desk.seq++
		seq = d.desk.seq
		if hasSub && !hasExclude && deskRemoteUnlockWait > 0 {
			if d.desk.excludeNotify == nil {
				d.desk.excludeNotify = make(chan struct{})
			}
			waitCh = d.desk.excludeNotify
		}
	}
	d.desk.mu.Unlock()

	if !attempt {
		return
	}
	d.deskBroadcast(deskLocalEvent{Event: "unlock_attempt", Viewer: viewer, Locked: locked, Seq: seq})
	if waitCh == nil {
		return
	}
	timer := time.NewTimer(deskRemoteUnlockWait)
	defer timer.Stop()
	select {
	case <-waitCh:
	case <-timer.C:
	}
}

const deskSubscribeWriteTimeout = 10 * time.Second

// deskSubscribe 向本机 GUI 实时推送远程桌面观看者、锁屏与远程密码解锁事件（拒绝远端与终端子进程调用）。
func (d *Daemon) deskSubscribe(ctx context.Context, _ json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
	if err := d.deskAllowLocalGUI(ctx, "desk.subscribe"); err != nil {
		return err
	}
	rpc.WriteResult(conn, map[string]bool{"subscribed": true})

	sub := &deskSubscriber{ch: make(chan deskLocalEvent, 16)}
	d.desk.mu.Lock()
	if d.desk.subs == nil {
		d.desk.subs = map[*deskSubscriber]struct{}{}
	}
	d.desk.subs[sub] = struct{}{}
	viewer := ""
	if d.desk.cancel != nil {
		viewer = d.desk.viewer
	}
	snap := deskLocalEvent{Event: "snapshot", Viewer: viewer, Locked: d.desk.locked, Seq: d.desk.seq}
	d.desk.mu.Unlock()
	defer func() {
		d.desk.mu.Lock()
		delete(d.desk.subs, sub)
		noSubs := len(d.desk.subs) == 0
		hasExclude := len(d.desk.excludeWindows) > 0
		d.desk.mu.Unlock()
		// 最后一个本机 GUI 订阅者断开时异步清空可能残留的屏保窗口 ID，防止 Posse.app 崩溃或 ⌘Q 后阻塞下次预垫。
		if noSubs && hasExclude {
			go d.deskUpdateExcludeWindows(nil)
		}
	}()

	writeEvent := func(ev deskLocalEvent) error {
		_ = conn.SetWriteDeadline(time.Now().Add(deskSubscribeWriteTimeout))
		return json.NewEncoder(conn).Encode(ev)
	}
	if err := writeEvent(snap); err != nil {
		return nil
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	peerClosed := make(chan struct{})
	go func() {
		defer close(peerClosed)
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-peerClosed:
			return nil
		case ev := <-sub.ch:
			if err := writeEvent(ev); err != nil {
				return nil
			}
		}
	}
}

// deskRelay 读 $POSSE_HOME/desk.json 里的中转设置（地址和登记用的密钥）。没有就是不用中转：
// 只有手机经隧道连着、又打不通洞时才用得上，得有一台公网服务器跑 tools/deskrelay。
func (d *Daemon) deskRelay() deskrelay.Config {
	cfg, err := deskrelay.LoadConfig(d.cfg.Home)
	if err != nil {
		log.Printf("desk: %v", err)
	}
	return cfg
}

// deskCongestion 返回当前远程桌面流的实时拥塞快照；无活跃观看会话时返回 CongestionNone。
func (d *Daemon) deskCongestion() desk.CongestionSnapshot {
	if d == nil {
		return desk.CongestionSnapshot{}
	}
	d.desk.mu.Lock()
	snap := d.desk.congestion
	d.desk.mu.Unlock()
	return snap
}

// paceBulkTransfer 在远程桌面流处于拥塞状态时为后台文件保存、图片粘贴与跨机拖拽做协作式带宽退让；
// 无桌面流或链路顺畅时零阻塞直接返回。
func (d *Daemon) paceBulkTransfer(ctx context.Context, bytes int) error {
	if d == nil || bytes <= 0 {
		return ctx.Err()
	}
	d.desk.pacerOnce.Do(func() {
		d.desk.pacer = desk.NewCongestionPacer(d.deskCongestion)
	})
	return d.desk.pacer.Wait(ctx, bytes)
}
