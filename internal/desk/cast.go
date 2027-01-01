package desk

import (
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net"
	"slices"
	"sync"
	"time"
)

const (
	keyGap     = 250 * time.Millisecond
	paceWindow = 16 * time.Millisecond
	// 发送节奏的下限：码率压到最低时也不要慢于它，免得一个关键帧要发好几秒。只比码率下限高一点：
	// 高太多时链路只有码率下限那么宽的话，关键帧每次都冲爆它
	paceFloor = rateFloor * 6 / 5
	// 排着的画面按发送节奏最多积压这么久，再多就丢普通帧、等关键帧
	queueBudget = time.Second
	// 留着最近发过的这么多个视频包给对端点名补发，按 RTP 序号取模放；60 Mbps 时仍覆盖 >400ms 往返窗口
	resendSlots = 4096
	// 一秒内补发的量不超过发送节奏的这一份：链路真堵了时补发只会更堵，补不上就等关键帧
	resendShare = 4
	// 帧尾发出后短时间内无新帧时补发尾序号，让手机 4ms 内察觉尾包丢失
	tailDelay = 4 * time.Millisecond
	// 收到带单调时钟的 report 时，至少间隔这么久主动回显一次 beat 校准 RTT
	echoBeatGap = 200 * time.Millisecond
	// 微突发发送上限：每帧前 3ms 预算（封顶 24 KB）免 Sleep 直发，减少普通拖动帧尾延迟
	microBurstMaxBits uint64 = 24 * 1024 * 8
	// 自适应奇偶冗余阈值：低于 3 Mbps 弱网档停发，不抢占低码率文字画质预算
	parityMinBitrate uint32 = 3_000_000
	parityMaxBlock          = 10
	// LTR 恢复帧请求的最小冷却间隔
	refreshGap = 35 * time.Millisecond
)

// reportQuiet 内没有接收报告就暂停发画面（心跳也停，什么都不往外发），reportGone 内报告回来就接着发，
// 还没回来才结束这次发送。切网络、进电梯常常断几秒，以前 3 秒就结束，手机上要手动重连（RustDesk 也是
// 延迟探测超过 2 秒没回只降帧率、不断开）。暂停期间画面不离开 Mac；手机被强退时不会发断开，
// 采集和防休眠最多多留 reportGone。从第一个 hello 起算：开播时手机往往还没发 hello，一开始就计会把订阅掐掉。
var (
	reportQuiet = 3 * time.Second
	reportGone  = 20 * time.Second
)

// helloWait 是还没有对端时最多等多久。
var helloWait = 60 * time.Second

// directHold 内直连地址还有包来，就不理会经中转来的 hello、report
const directHold = 3 * time.Second

// ErrNoReport 是已经有 hello 之后，超过 reportGone 没有收到 report。
var ErrNoReport = errors.New("desk: no report for 20s")

// ErrNoHello 是 helloWait 内没有收到 hello。
var ErrNoHello = errors.New("desk: no hello for 60s")

// Cast 从采集管道读帧，加密后发到 addr。对端先发 hello。control 写给采集子进程。
// 用固定测试密钥，给还没接进常驻进程的命令行试跑用。
func Cast(frames io.Reader, control io.Writer, addr string, resolution uint32) error {
	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	log.Printf("desk: listening %s", conn.LocalAddr())
	toMobile, toMac := TestKeys()
	return Serve(frames, control, CastConfig{Conn: conn, ToMobile: toMobile, ToMac: toMac, Verbose: true, Resolution: resolution})
}

// LockWriter 让几处同时写控制管道时每条消息完整写完：改码率、要关键帧、转发输入在不同的协程里，
// 超过 PIPE_BUF 的输入会和别的消息交错，子进程读到乱的长度就退出。
func LockWriter(w io.Writer) io.Writer { return &lockedWriter{w: w} }

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// CastConfig 是一次观看的发送参数。
type CastConfig struct {
	// Conn 由调用方绑好，Serve 结束时关掉
	Conn            net.PacketConn
	ToMobile, ToMac [32]byte
	// OnStatus 收子进程报来的状态（StatusLocked 等），在读管道的协程里调
	OnStatus func(code byte)
	// OnDisplays 收子进程报来的屏列表（开始时、切屏后、拔插或改分辨率后），在读管道的协程里调
	OnDisplays func(Displays)
	// OnWindows 收子进程回 CtrlWindows 的窗口列表（Windows 的 JSON 原样），在读管道的协程里调
	OnWindows func([]byte)
	// OnInput 收手机发来的 input 包明文，返回已经执行到的必达事件序号，随即用 beat 回给手机
	OnInput func(plain []byte) (ack uint64)
	// Verbose 每次评估码率都记日志，命令行试跑看曲线用；常驻进程里只记变化，免得 daemon.log 每秒一行
	Verbose bool
	// IsRelay 认出中转服务器的地址。手机同时向直连地址和中转发包时，直连还通就不换到中转
	IsRelay func(net.Addr) bool
	// FPS 是对端手选的帧率上限（120、60、30、15），0 是跟着码率自动选；FPSChanges 送来观看中的改动，取值同上
	FPS               uint32
	FPSChanges        <-chan uint32
	Resolution        uint32
	ResolutionChanges <-chan ResolutionChange
	// DirectMaxBitrate 允许桌面端将直连码率上限提高到 DesktopMaxBitrate（60 Mbps），0 时沿用默认 40 Mbps。
	DirectMaxBitrate uint32
	// OnStatsReady 在 Serve 启动后回传一个线程安全的实时诊断快照读取函数，供 posse desk status 查询。
	OnStatsReady func(func() CastStats)
	// OnCongestion 在每次链路拥塞评估变化（或退出清零）时回调，供常驻进程对后台文件/图片上传做拥塞退让。
	OnCongestion func(CongestionSnapshot)
	// OnDropResult 在采集子进程完成远端原生文件拖拽投递后回传结果（Wave 3）。
	OnDropResult func(DropResult)
	// OnMoveWindowResult 在采集子进程完成窗口移入虚拟屏后回传结果。
	OnMoveWindowResult func(MoveWindowResult)
	// OnControlReady 在 Serve 启动后回传运行态控制句柄（暂停/恢复、无钥分离、原子换钥附着）。
	OnControlReady func(*CastControl)
}

type castCmdKind int

const (
	castCmdPause castCmdKind = iota
	castCmdDetach
	castCmdAttach
)

type castCmd struct {
	kind     castCmdKind
	gen      uint64 // 非零时执行单调代次校验，低于 caster 已提交代次的过期命令直接忽略
	paused   bool
	toMobile [32]byte
	toMac    [32]byte
	done     chan error
}

// ErrStaleControl 表示带代次的 CastControl 指令已被更新代次取代并忽略。
var ErrStaleControl = errors.New("desk: stale cast control generation")

// CastControl 暴露给 daemon 管理单个正在运行的 caster：所有状态转换均通过 recv 协程串行执行。
type CastControl struct {
	c *caster
}

// SetPaused 进入或退出显式暂停态；暂停期间停发一切 UDP 包并下发 CtrlReleaseInput/CtrlPause。
func (cc *CastControl) SetPaused(paused bool) error {
	return cc.c.execCmd(castCmd{kind: castCmdPause, paused: paused})
}

// SetPausedAt 按单调代次进入或退出显式暂停态；过期代次直接返回 ErrStaleControl 而不修改状态。
func (cc *CastControl) SetPausedAt(gen uint64, paused bool) error {
	return cc.c.execCmd(castCmd{kind: castCmdPause, gen: gen, paused: paused})
}

// Detach 在挂接断开时立刻清掉收发密钥并清空对端地址，丢弃所有入站包（含键鼠输入）。
func (cc *CastControl) Detach() error {
	return cc.c.execCmd(castCmd{kind: castCmdDetach})
}

// DetachAt 按单调代次执行无钥分离；过期代次直接返回 ErrStaleControl，防止旧连接断开清空新连接密钥。
func (cc *CastControl) DetachAt(gen uint64) error {
	return cc.c.execCmd(castCmd{kind: castCmdDetach, gen: gen})
}

// Attach 在同设备续接新控制连接时原子替换收发密钥并解除暂停（sendN、InputOrder 与 inputAck 均不复位）。
func (cc *CastControl) Attach(toMobile, toMac [32]byte) error {
	return cc.c.execCmd(castCmd{kind: castCmdAttach, toMobile: toMobile, toMac: toMac})
}

// AttachAt 按单调代次原子换钥并解除暂停；过期代次直接返回 ErrStaleControl。
func (cc *CastControl) AttachAt(gen uint64, toMobile, toMac [32]byte) error {
	return cc.c.execCmd(castCmd{kind: castCmdAttach, gen: gen, toMobile: toMobile, toMac: toMac})
}

// IsPaused 返回当前是否处于显式暂停或分离态（供 helper.onRestart 补发 CtrlPause）。
func (cc *CastControl) IsPaused() bool {
	cc.c.mu.Lock()
	defer cc.c.mu.Unlock()
	return cc.c.explicitPaused || cc.c.detached
}

// IsDetached 返回当前是否处于无钥分离态。
func (cc *CastControl) IsDetached() bool {
	cc.c.mu.Lock()
	defer cc.c.mu.Unlock()
	return cc.c.detached
}

// CastStats 描述当前远程桌面流媒体发送侧的实时脱敏诊断快照。
type CastStats struct {
	Codec           string          `json:"codec"`
	Width           int             `json:"width,omitempty"`
	Height          int             `json:"height,omitempty"`
	FullWidth       int             `json:"fullWidth,omitempty"`
	FullHeight      int             `json:"fullHeight,omitempty"`
	FPS             uint32          `json:"fps"`
	PinnedFPS       uint32          `json:"pinnedFps,omitempty"`
	Resolution      uint32          `json:"resolution,omitempty"`
	Scale           uint32          `json:"scale,omitempty"`
	Bitrate         uint32          `json:"bitrate"`
	Direct          bool            `json:"direct"`
	Relay           bool            `json:"relay"`
	RTTMs           int64           `json:"rttMs,omitempty"`
	LossRate        float64         `json:"lossRate,omitempty"`
	Congested       bool            `json:"congested,omitempty"`
	CongestionLevel CongestionLevel `json:"congestionLevel,omitempty"`
	Resent          int             `json:"resent"`
	ResendRefused   int             `json:"resendRefused"`
	Refreshes       int             `json:"refreshes"`
	Keyframes       int             `json:"keyframes"`
	QueueDrops      int             `json:"queueDrops"`
	MaxQueued       int             `json:"maxQueued"`
	AckedFrame      uint64          `json:"ackedFrame,omitempty"`
	SawtoothExempts uint64          `json:"sawtoothExempts,omitempty"`
}

// ResolutionChange 的结果只表示控制管道写入结果，采集重建失败仍由观看流报告。
type ResolutionChange struct {
	Resolution uint32
	Done       chan error
}

// PinnedFPS 把对端报来的帧率规整成能手选的档位，别的值都当自动（0）。
func PinnedFPS(v int64) uint32 {
	switch v {
	case 120, 60, 30, 15, 5:
		return uint32(v)
	}
	return 0
}

// Serve 一直发到子进程的管道结束、手机超时不报或 Conn 被关掉。
func Serve(frames io.Reader, control io.Writer, cfg CastConfig) error {
	sealAEAD, err := NewAEAD(cfg.ToMobile)
	if err != nil {
		cfg.Conn.Close()
		return err
	}
	openAEAD, err := NewAEAD(cfg.ToMac)
	if err != nil {
		cfg.Conn.Close()
		return err
	}
	now := time.Now()
	start := PictureBitrate(1920, 1080)
	directCeil := cfg.DirectMaxBitrate
	if directCeil == 0 {
		directCeil = rateCeil
	}
	if directCeil > desktopRateCeil {
		directCeil = desktopRateCeil
	}
	c := &caster{
		conn: cfg.Conn, sealAEAD: sealAEAD, openAEAD: openAEAD, control: control,
		onStatus: cfg.OnStatus, onDisplays: cfg.OnDisplays, onWindows: cfg.OnWindows, onInput: cfg.OnInput, onCongestion: cfg.OnCongestion, onDropResult: cfg.OnDropResult, onMoveWindowResult: cfg.OnMoveWindowResult, verbose: cfg.Verbose, isRelay: cfg.IsRelay,
		bitrate: start, directCeil: directCeil, fps: 60, autoFPS: 60, pinned: PinnedFPS(int64(cfg.FPS)), fullBit: start, codec: CodecHEVC,
		resolution: PinnedResolution(int64(cfg.Resolution)),
		cmdCh:      make(chan castCmd, 8),
		stopped:    make(chan struct{}), quietDeadline: now.Add(helloWait),
	}
	c.rate.reset(now, start, relayCeil)
	if cfg.OnStatsReady != nil {
		cfg.OnStatsReady(c.stats)
	}
	if cfg.OnControlReady != nil {
		cfg.OnControlReady(&CastControl{c: c})
	}
	readDone := make(chan error, 1)
	go func() { readDone <- c.readFrames(frames) }()
	go c.recv()
	go c.beat()
	if cfg.FPSChanges != nil || cfg.ResolutionChanges != nil {
		go func() {
			for {
				select {
				case <-c.stopped:
					return
				case v := <-cfg.FPSChanges:
					c.pin(v)
				case v := <-cfg.ResolutionChanges:
					err := c.chooseResolution(v.Resolution)
					select {
					case v.Done <- err:
					case <-c.stopped:
						return
					}
				}
			}
		}()
	}
	var errRun error
	select {
	case errRun = <-readDone:
	case <-c.stopped:
		errRun = c.stopErr
	}
	c.stop(errRun)
	if c.onCongestion != nil {
		c.onCongestion(CongestionSnapshot{Level: CongestionNone, UpdatedAt: time.Now()})
	}
	c.mu.Lock()
	drops, queued, rate, refreshes, keyframes := c.dropped, c.maxQueued, c.bitrate, c.refreshCount, c.keyframeCount
	c.mu.Unlock()
	c.histMu.Lock()
	resent, refused := c.resent, c.refused
	c.histMu.Unlock()
	log.Printf("desk: cast done queue-drops=%d max-queue=%d bitrate=%d resent=%d resend-refused=%d refresh=%d keyframe=%d", drops, queued, rate, resent, refused, refreshes, keyframes)
	return errRun
}

// beatEvery 内画面没变时手机收不到视频，靠 beat 知道 Mac 还在。
// 负载基础 16 字节（大端）：发出时刻（Unix 纳秒）、已执行到的必达输入序号。
// 收到过手机单调时钟后追加 12 字节：echoMonoUs（8B）+ Mac 驻留补偿 holdUs（4B），旧手机安全忽略尾部。
const beatEvery = time.Second

func (c *caster) sendBeat() {
	now := time.Now()
	c.mu.Lock()
	ack := c.inputAck
	echoMonoUs := c.lastClientMonoUs
	var holdUs uint32
	if echoMonoUs != 0 {
		if d := now.Sub(c.reportRecvAt); d > 0 {
			us := uint64(d / time.Microsecond)
			if us > math.MaxUint32 {
				us = math.MaxUint32
			}
			holdUs = uint32(us)
		}
		c.lastEchoBeatAt = now
	}
	c.mu.Unlock()
	if echoMonoUs != 0 {
		var b [28]byte
		binary.BigEndian.PutUint64(b[:8], uint64(now.UnixNano()))
		binary.BigEndian.PutUint64(b[8:16], ack)
		binary.BigEndian.PutUint64(b[16:24], echoMonoUs)
		binary.BigEndian.PutUint32(b[24:28], holdUs)
		_ = c.send(PacketBeat, b[:])
	} else {
		var b [16]byte
		binary.BigEndian.PutUint64(b[:8], uint64(now.UnixNano()))
		binary.BigEndian.PutUint64(b[8:], ack)
		_ = c.send(PacketBeat, b[:])
	}
}

// resendCursorOnBeat 仅由 1s 定时 beat() 驱动（不挂在高频输入 ACK 的 sendBeat 上）：
// 新光标切换后前 2 秒快速补发 2 次以在 1–2s 内自愈首包丢包（含 >64B 自定义 PNG 光标），
// 稳态下标准光标每 2 秒补发（~8 B/s），自定义 PNG 光标每 6 秒补发，确保任意丢包均可自愈且无冗余刷包。
func (c *caster) resendCursorOnBeat() {
	c.mu.Lock()
	c.beatCount++
	var cursorResend []byte
	if len(c.lastCursor) > 0 {
		switch {
		case c.cursorBurstLeft > 0:
			c.cursorBurstLeft--
			cursorResend = c.lastCursor
		case len(c.lastCursor) <= 64 && c.beatCount%2 == 0:
			cursorResend = c.lastCursor
		case len(c.lastCursor) > 64 && c.beatCount%6 == 0:
			cursorResend = c.lastCursor
		}
	}
	c.mu.Unlock()
	if len(cursorResend) > 0 {
		_ = c.send(PacketCursor, cursorResend)
	}
}

func (c *caster) beat() {
	t := time.NewTicker(beatEvery)
	defer t.Stop()
	for {
		select {
		case <-c.stopped:
			return
		case <-t.C:
			if c.currentPeer() != nil && !c.paused() {
				c.sendBeat()
				c.resendCursorOnBeat()
			}
		}
	}
}

type caster struct {
	conn               net.PacketConn
	sealAEAD, openAEAD cipher.AEAD
	control            io.Writer
	onStatus           func(byte)
	onDisplays         func(Displays)
	onWindows          func([]byte)
	onInput            func([]byte) uint64
	onCongestion       func(CongestionSnapshot)
	onDropResult       func(DropResult)
	onMoveWindowResult func(MoveWindowResult)
	verbose            bool
	inputAck           uint64
	peer               net.Addr
	peerRelay          bool
	peerMu             sync.Mutex
	isRelay            func(net.Addr) bool
	directAt           time.Time // 最近一次从直连地址收到包，peerMu 保护
	replay             Replay
	sendN              uint64
	seq                uint16
	codec              byte
	busy               bool
	sendingKey         bool
	sendGen            uint64
	waitKey            bool
	queue              []Frame // 等着发的帧，按采集顺序；mu 保护
	queueBits          int
	early              []Frame       // 手机的 hello 到之前编出来的帧，从最近的关键帧起；mu 保护
	submitMu           sync.Mutex    // 攒下的帧和新来的帧按顺序交给 submitLocked
	keySend            time.Duration // 上一个关键帧发了多久，关键帧请求的间隔按它拉长
	mu                 sync.Mutex
	bitrate            uint32
	directCeil         uint32 // 直连模式下的码率上限，默认 rateCeil，桌面 4K120 可升至 desktopRateCeil
	fps                uint32 // 告诉采集子进程的帧率上限：手选了是 pinned，否则是 autoFPS；mu 保护
	autoFPS            uint32 // 按码率该用的帧率上限（fpsFor），手选时照样跟着码率算，画面减不减半看它；mu 保护
	pinned             uint32 // 手机手选的帧率上限，0 是自动；mu 保护
	fullBit            uint32 // 这个画面的满码率（PictureBitrate），帧率档位按它的比例算；mu 保护
	fullW, fullH       int    // 这个画面不降分辨率时的尺寸，直连的起始码率按它算；mu 保护
	lastCursor         []byte // 最近下发的 KindCursor 负载，hello 与 1s 定时自愈用；mu 保护
	cursorBurstLeft    int    // 新光标下发后在随后定时节拍快速补发的剩余次数，确保自定义 PNG 丢包也能快速自愈
	beatCount          uint64
	curW, curH         int // 当前输出尺寸（经缩放后），mu 保护
	lastLoss           float64
	sawtoothExempts    uint64
	congestion         CongestionSnapshot
	haveConfig         bool
	direct             bool   // 手机直连（不经中转）：起始码率和上限放开到 DirectBitrate、rateCeil；mu 保护
	scale              uint32 // 告诉子进程的长边除数，码率落到 15 帧那档及以下时为 2；fpsMu 保护
	resolution         uint32 // fpsMu 保护
	fpsMu              sync.Mutex
	rate               rateState
	sendGap            time.Duration
	lastCap            time.Time
	lastKey            time.Time
	keyArmed           bool
	maxQueued          int
	dropped            int

	// 发过的视频包明文，给补发用；histMu 保护
	histMu     sync.Mutex
	hist       [resendSlots]sentPacket
	resendAt   time.Time // 这一秒补发额度的起点
	resendBits int
	resent     int
	refused    int

	// 每帧在 Mac 这边耽搁的时间（采集到最后一个包发出），mu 保护，见 ownDelay
	own []ownSample

	// 单调时钟 RTT 回显、帧尾序号定时探测与 LTR 刷新状态，mu 保护
	lastClientMonoUs uint64
	reportRecvAt     time.Time
	lastEchoBeatAt   time.Time
	tailTimer        *time.Timer
	tailSeq          uint16
	tailDue          time.Time
	isStopped        bool
	ackedFrame       uint64
	latestFrame      uint64
	lastRefresh      time.Time
	rttEst           time.Duration
	refreshCount     int
	keyframeCount    int

	quietDeadline time.Time
	seenHello     bool
	// pausedAt 是 reportQuiet 没有报告、停发画面的时刻，没暂停时为零；mu 保护
	pausedAt time.Time
	// explicitPaused 是手机经 desk.pause 进入的显式暂停态；detached 是挂接断开后的无钥态；均由 mu 保护
	explicitPaused bool
	detached       bool
	ctrlGen        uint64 // 仅 recv 协程读写，过滤乱序到达的旧代次 CastControl 指令
	cmdCh          chan castCmd
	stopped        chan struct{}
	stopOnce       sync.Once
	stopErr        error
}

type ownSample struct {
	at time.Time
	d  time.Duration
}

// 手机报的排队延迟里扣掉的那份按最近这么久里发完的帧算：报告每 100ms 一份，再加上路上的时间
const ownRecent = 300 * time.Millisecond

// noteOwn 记下一帧在 Mac 这边耽搁了多久，留最近 10 秒（和手机算排队延迟的基线一样长）。调用方持有 mu。
func (c *caster) noteOwn(now time.Time, d time.Duration) {
	c.own = append(c.own, ownSample{now, d})
	drop := 0
	for drop < len(c.own) && now.Sub(c.own[drop].at) > 10*time.Second {
		drop++
	}
	c.own = c.own[drop:]
}

// ownDelay 是最近发完的帧在 Mac 这边比最顺的时候多耽搁的时间（中位数减 10 秒内的最小值）。
// 慢链路上一个关键帧按节奏要摊开几百毫秒，排在它后面的帧到手机时都晚了，手机量到的排队延迟里
// 有这一份是我们自己摊开的，不是网络在排队，不能拿来降码率。调用方持有 mu。
func (c *caster) ownDelay(now time.Time) time.Duration {
	if len(c.own) == 0 {
		return 0
	}
	floor := c.own[0].d
	var recent []time.Duration
	for _, s := range c.own {
		floor = min(floor, s.d)
		if now.Sub(s.at) <= ownRecent {
			recent = append(recent, s.d)
		}
	}
	if len(recent) == 0 {
		return 0
	}
	return medianGap(recent) - floor
}

type sentPacket struct {
	seq   uint16
	ok    bool
	plain []byte
}

func (c *caster) remember(seq uint16, plain []byte) {
	c.histMu.Lock()
	c.hist[int(seq)%resendSlots] = sentPacket{seq: seq, ok: true, plain: plain}
	c.histMu.Unlock()
}

// resend 补发手机点名要的视频包，用新的计数器重新加密（同一个计数器的 nonce 不能用两次）。
// 已经不在缓存里的、超出这一秒额度的不补，手机等不到就要关键帧。
func (c *caster) resend(plain []byte) {
	c.mu.Lock()
	budget := int(c.paceRate() / resendShare)
	c.mu.Unlock()
	now := time.Now()
	for i := 0; i+2 <= len(plain); i += 2 {
		seq := binary.BigEndian.Uint16(plain[i:])
		c.histMu.Lock()
		h := c.hist[int(seq)%resendSlots]
		if now.Sub(c.resendAt) >= time.Second {
			c.resendAt, c.resendBits = now, 0
		}
		ok := h.ok && h.seq == seq && c.resendBits+len(h.plain)*8 <= budget
		if ok {
			c.resendBits += len(h.plain) * 8
			c.resent++
		} else {
			c.refused++
		}
		c.histMu.Unlock()
		if ok {
			_ = c.send(PacketVideo, h.plain)
		}
	}
}

func (c *caster) stop(err error) {
	c.stopOnce.Do(func() {
		c.mu.Lock()
		c.isStopped = true
		c.tailDue = time.Time{}
		if c.tailTimer != nil {
			c.tailTimer.Stop()
			c.tailTimer = nil
		}
		c.mu.Unlock()
		c.stopErr = err
		if c.stopped != nil {
			close(c.stopped)
		}
		if c.conn != nil {
			c.conn.Close()
		}
	})
}

func (c *caster) readFrames(frames io.Reader) error {
	// locked 是报给手机的锁屏状态，锁屏、解锁只在变了时转给手机。每个子进程启动时都报一次当时的状态：
	// 解锁那一刻采集常被系统停掉、子进程重启，旧子进程收不到解锁通知，靠新子进程的这一报把手机从锁屏放出来
	var locked bool
	for {
		f, err := ReadFrame(frames)
		if err != nil {
			return err
		}
		switch f.Kind {
		case KindConfig:
			cfg, err := UnmarshalConfig(f.Payload)
			if err == nil {
				c.configure(cfg)
				c.mu.Lock()
				bitrate := c.bitrate
				c.mu.Unlock()
				name := "hevc"
				if cfg.Codec == CodecH264 {
					name = "h264"
				}
				log.Printf("desk: picture %dx%d %s bitrate %d", cfg.Width, cfg.Height, name, bitrate)
			}
		case KindStatus:
			if len(f.Payload) > 0 && f.Payload[0] == StatusRestarted {
				c.resync()
				continue
			}
			if len(f.Payload) > 0 {
				code := f.Payload[0]
				if code == StatusLocked || code == StatusUnlocked {
					if (code == StatusLocked) == locked {
						continue
					}
					locked = code == StatusLocked
				}
				log.Printf("desk: status %d", code)
				if c.onStatus != nil {
					c.onStatus(code)
				}
			}
		case KindDisplays:
			var d Displays
			if json.Unmarshal(f.Payload, &d) == nil && c.onDisplays != nil {
				c.onDisplays(d)
			}
		case KindWindows:
			if c.onWindows != nil {
				c.onWindows(f.Payload)
			}
		case KindVideo:
			c.submit(f)
		case KindAudio:
			// 音频帧绕过视频发送队列与拥塞窗口直发，确保低延迟实时播放
			if !c.paused() && len(f.Payload) > 0 {
				_ = c.send(PacketAudio, f.Payload)
			}
		case KindCursor:
			if len(f.Payload) > 0 {
				cp := append([]byte(nil), f.Payload...)
				c.mu.Lock()
				c.lastCursor = cp
				c.cursorBurstLeft = 2
				c.mu.Unlock()
				_ = c.send(PacketCursor, cp)
			}
		case KindDropResult:
			var res DropResult
			if json.Unmarshal(f.Payload, &res) == nil && c.onDropResult != nil {
				c.onDropResult(res)
			}
		case KindMoveWindowResult:
			var res MoveWindowResult
			if json.Unmarshal(f.Payload, &res) == nil && c.onMoveWindowResult != nil {
				c.onMoveWindowResult(res)
			}
		}
	}
}

func (c *caster) paused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.detached || c.explicitPaused || !c.pausedAt.IsZero()
}

// pause 在 reportQuiet 没有报告时停发画面，返回是不是刚停的。
func (c *caster) pause() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.detached || c.explicitPaused || !c.pausedAt.IsZero() {
		return false
	}
	c.pausedAt = time.Now()
	return true
}

// resume 在因 reportQuiet 自动暂停后又收到手机的包时接着发：路刚恢复，码率从一半起步，先丢掉普通帧、要一个关键帧。
// 显式暂停或无钥分离态绝不由此处解除，防止迟到 report 打穿暂停宽限。
func (c *caster) resume() {
	c.mu.Lock()
	if c.detached || c.explicitPaused || c.pausedAt.IsZero() {
		c.mu.Unlock()
		return
	}
	away := time.Since(c.pausedAt)
	c.pausedAt = time.Time{}
	before := c.bitrate
	bitrate := max(c.bitrate/2, rateFloor)
	c.bitrate = bitrate
	c.rate.reset(time.Now(), bitrate, c.rate.maxBit)
	// 断之前的码率是快速回去的目标
	c.rate.peak = before
	c.waitKey = true
	c.mu.Unlock()
	log.Printf("desk: reports back after %s, resuming at %d", away.Round(100*time.Millisecond), bitrate)
	_ = WriteControl(c.control, Control{Kind: CtrlBitrate, Bitrate: bitrate})
	c.applyFPS(bitrate)
	c.askKey()
}

// earlyCap 是 hello 之前最多攒几帧。画面在动时攒满了也不要紧，手机会要关键帧，接着来的帧照样能出一个。
const earlyCap = 30

func (c *caster) submit(f Frame) {
	c.submitMu.Lock()
	defer c.submitMu.Unlock()
	if c.currentPeer() == nil && c.keepEarly(f) {
		return
	}
	c.flushEarlyLocked()
	c.submitLocked(f)
}

// submitLocked 把一帧排进发送队列。调用方持有 submitMu。
func (c *caster) submitLocked(f Frame) {
	if c.paused() {
		return
	}
	c.observeCapture()
	c.mu.Lock()
	if f.Keyframe {
		c.waitKey = false
		// 排着的普通帧都在它之前，过时了。正在发的普通帧也打断；正在发的关键帧不打断，
		// 否则慢链路上一个关键帧要发几百毫秒，下一个到来时它永远发不完
		c.dropQueued(false)
		if c.busy && !c.sendingKey {
			c.sendGen++
		}
	}
	if c.waitKey {
		c.dropped++
		c.mu.Unlock()
		return
	}
	if f.Number > c.latestFrame {
		c.latestFrame = f.Number
	}
	c.queue = append(c.queue, f)
	c.queueBits += len(f.Payload) * 8
	c.maxQueued = max(c.maxQueued, len(c.queue))
	// 积压的比按现在的节奏 queueBudget 发得完的还多：链路扛不住。普通帧引用前一帧，丢一帧后面全花，
	// 只能丢掉排着的普通帧、等下一个关键帧
	if !f.Keyframe && c.queueBits > int(c.paceRate()*uint64(queueBudget)/uint64(time.Second)) {
		c.dropQueued(true)
		c.waitKey = true
		c.mu.Unlock()
		c.askKey()
		c.mu.Lock()
	}
	next, ok := c.nextLocked()
	c.mu.Unlock()
	if ok {
		c.startSend(next)
	}
}

// keepEarly 在还不知道发给谁时把帧攒着，等 hello 到了补发，返回是不是攒下了。第一帧常比手机的 hello 先编出来，
// 画面不动时 ScreenCaptureKit 不再出帧，手机要关键帧也换不来新帧，丢了它就一直等不到画面。
// 在 mu 里再看一遍对端：notePeer 先设对端再在 mu 里取走，两边不会错过。
func (c *caster) keepEarly(f Frame) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentPeer() != nil {
		return false
	}
	switch {
	case f.Keyframe:
		c.early = append(c.early[:0], f)
	case len(c.early) > 0 && len(c.early) < earlyCap:
		c.early = append(c.early, f)
	default:
		c.early = nil
	}
	return true
}

// sendEarly 在第一次知道对端后发出 hello 之前攒下的帧，画面不动时没有新帧来带它们出去。
func (c *caster) sendEarly() {
	c.submitMu.Lock()
	defer c.submitMu.Unlock()
	c.flushEarlyLocked()
}

// flushEarlyLocked 调用方持有 submitMu。
func (c *caster) flushEarlyLocked() {
	c.mu.Lock()
	early := c.early
	c.early = nil
	c.mu.Unlock()
	for _, f := range early {
		c.submitLocked(f)
	}
}

// dropQueued 丢掉排着的帧，keepKey 时留下排着的关键帧。调用方持有 mu。
func (c *caster) dropQueued(keepKey bool) {
	kept := c.queue[:0]
	bits := 0
	for _, f := range c.queue {
		if keepKey && f.Keyframe {
			kept = append(kept, f)
			bits += len(f.Payload) * 8
			continue
		}
		c.dropped++
	}
	c.queue, c.queueBits = kept, bits
}

// nextLocked 在没有正在发的帧时取出排头，标成正在发。调用方持有 mu。
func (c *caster) nextLocked() (Frame, bool) {
	if c.busy || len(c.queue) == 0 || c.detached || c.explicitPaused || !c.pausedAt.IsZero() {
		return Frame{}, false
	}
	f := c.queue[0]
	c.queue = c.queue[1:]
	c.queueBits -= len(f.Payload) * 8
	c.busy = true
	c.sendingKey = f.Keyframe
	c.tailDue = time.Time{}
	if c.tailTimer != nil {
		c.tailTimer.Stop()
	}
	return f, true
}

// scheduleTailLocked 在帧尾发完且暂时没有下一帧时预约一次 4ms 尾序号探测。调用方持有 mu。
func (c *caster) scheduleTailLocked(seq uint16) {
	if c.isStopped {
		return
	}
	c.tailSeq = seq
	c.tailDue = time.Now().Add(tailDelay)
	if c.tailTimer == nil {
		c.tailTimer = time.AfterFunc(tailDelay, c.fireTail)
		return
	}
	c.tailTimer.Reset(tailDelay)
}

func (c *caster) fireTail() {
	c.mu.Lock()
	// 复核空闲状态、未暂停、序号未前进且不是被新预约取代的旧回调
	if c.isStopped || c.busy || len(c.queue) != 0 || !c.pausedAt.IsZero() ||
		c.seq != c.tailSeq || c.tailDue.IsZero() || time.Now().Before(c.tailDue) {
		c.mu.Unlock()
		return
	}
	c.tailDue = time.Time{}
	lastSeq := c.seq - 1
	c.mu.Unlock()
	if c.currentPeer() == nil {
		return
	}
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], lastSeq)
	_ = c.send(PacketTail, b[:])
}

// paceRate 是发画面的节奏（比特每秒）：码率的 1.5 倍。一帧一口气发出去会冲爆慢链路的缓冲，
// 关键帧比 100ms 的码率预算大好几倍（硬件编码器不守），尤其如此。调用方持有 mu。
func (c *caster) paceRate() uint64 {
	return max(uint64(c.bitrate)*3/2, paceFloor)
}

func (c *caster) startSend(f Frame) {
	c.mu.Lock()
	gen := c.sendGen
	seq := c.seq
	codec := c.codec
	rate := c.paceRate()
	c.mu.Unlock()
	pkts := Packetize(f, seq, codec)
	if f.Keyframe {
		log.Printf("desk: send keyframe %d (%d packets)", f.Number, len(pkts))
	}
	go c.sendFrame(pkts, f.Keyframe, gen, seq, rate, time.Unix(0, f.CaptureUnixNano))
}

func (c *caster) sendFrame(pkts [][]byte, key bool, gen uint64, seq0 uint16, rate uint64, captured time.Time) {
	// 微突发 pacing：每帧前 burstBits 免 Sleep 直发以降低普通拖动帧尾延迟，超出部分按 rate 平滑摊开；
	// 关键帧仍保留至少 paceWindow 的发送窗口，避免慢链路突发拥塞
	c.mu.Lock()
	useParity := c.bitrate >= parityMinBitrate
	c.mu.Unlock()

	var parityAt map[int][]byte
	if useParity && len(pkts) > 0 {
		n := len(pkts)
		blocks := max((n+parityMaxBlock-1)/parityMaxBlock, 1)
		parityAt = make(map[int][]byte, blocks)
		for b := range blocks {
			s := b * n / blocks
			e := (b + 1) * n / blocks
			parityAt[e-1] = BuildParity(seq0+uint16(s), pkts[s:e])
		}
	}

	var bits uint64
	for i, p := range pkts {
		bits += uint64(len(p)) * 8
		if pp := parityAt[i]; len(pp) > 0 {
			bits += uint64(len(pp)) * 8
		}
	}
	burstBits := min(rate*3/1000, microBurstMaxBits)
	var excessBits uint64
	if bits > burstBits {
		excessBits = bits - burstBits
	}
	span := time.Duration(excessBits * uint64(time.Second) / rate)
	if key {
		span = max(span, paceWindow)
	}
	sent := 0
	var sentBits uint64
	start := time.Now()
	for i, p := range pkts {
		c.mu.Lock()
		stop := c.sendGen != gen
		c.mu.Unlock()
		if stop {
			break
		}
		if err := c.send(PacketVideo, p); err != nil {
			log.Printf("desk: send: %v", err)
			break
		}
		c.remember(seq0+uint16(i), p)
		sent++
		sentBits += uint64(len(p)) * 8
		if pp := parityAt[i]; len(pp) > 0 {
			c.mu.Lock()
			stop = c.sendGen != gen
			c.mu.Unlock()
			if stop {
				break
			}
			if err := c.send(PacketParity, pp); err != nil {
				log.Printf("desk: send parity: %v", err)
				break
			}
			sentBits += uint64(len(pp)) * 8
		}
		if i+1 < len(pkts) && span > 2*time.Millisecond {
			var at time.Time
			if excessBits > 0 {
				if sentBits > burstBits {
					at = start.Add(time.Duration(float64(span) * float64(sentBits-burstBits) / float64(excessBits)))
				}
			} else if key {
				at = start.Add(span * time.Duration(i+1) / time.Duration(len(pkts)))
			}
			if !at.IsZero() {
				if d := time.Until(at); d > time.Millisecond {
					time.Sleep(d)
				}
			}
		}
	}
	c.mu.Lock()
	// 没发出去的包不占序号。空号会被接收端记成丢包，码率跟着自己丢掉的帧一路降到下限。
	c.seq = seq0 + uint16(sent)
	if key {
		c.keySend = time.Since(start)
	}
	if sent == len(pkts) && captured.Unix() > 0 {
		now := time.Now()
		c.noteOwn(now, now.Sub(captured))
	}
	c.busy = false
	c.sendingKey = false
	next, ok := c.nextLocked()
	if !ok && sent > 0 {
		c.scheduleTailLocked(c.seq)
	}
	c.mu.Unlock()
	if ok {
		c.startSend(next)
	}
}

func (c *caster) observeCapture() {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lastCap.IsZero() {
		d := now.Sub(c.lastCap)
		if d >= 4*time.Millisecond && d < 100*time.Millisecond {
			if c.sendGap == 0 {
				c.sendGap = d
			} else {
				c.sendGap = (c.sendGap*7 + d) / 8
			}
		}
	}
	c.lastCap = now
}

func (c *caster) send(kind byte, plain []byte) error {
	c.mu.Lock()
	if c.detached || c.explicitPaused || !c.pausedAt.IsZero() || c.sealAEAD == nil {
		c.mu.Unlock()
		return nil
	}
	// sendN 永不复位，且 (n, sealAEAD) 在同一临界区内快照，彻底杜绝换钥并发导致 AES-GCM nonce 复用。
	c.sendN++
	n := c.sendN
	aead := c.sealAEAD
	c.mu.Unlock()
	peer := c.currentPeer()
	if peer == nil {
		return nil
	}
	pkt, err := Seal(aead, DirToMobile, kind, n, plain)
	if err != nil {
		return err
	}
	_, err = c.conn.WriteTo(pkt, peer)
	return err
}

func (c *caster) execCmd(cmd castCmd) error {
	cmd.done = make(chan error, 1)
	select {
	case c.cmdCh <- cmd:
	case <-c.stopped:
		return errors.New("desk: cast stopped")
	}
	// 立即打断 recv 的 ReadFrom，让命令在毫秒内生效，不等 200ms 读超时。
	_ = c.conn.SetReadDeadline(time.Now())
	select {
	case err := <-cmd.done:
		return err
	case <-c.stopped:
		return errors.New("desk: cast stopped")
	}
}

func (c *caster) clearPeer() {
	c.peerMu.Lock()
	c.peer = nil
	c.peerRelay = false
	c.directAt = time.Time{}
	c.peerMu.Unlock()
}

// drainCmds 只在 recv 协程内执行，保证 openAEAD、replay、seenHello 与 quietDeadline 零并发访问。
func (c *caster) drainCmds() {
	for {
		select {
		case cmd := <-c.cmdCh:
			cmd.done <- c.applyCmd(cmd)
		default:
			return
		}
	}
}

func (c *caster) applyCmd(cmd castCmd) error {
	if cmd.gen > 0 {
		if cmd.gen < c.ctrlGen {
			return ErrStaleControl
		}
		c.ctrlGen = cmd.gen
	}
	switch cmd.kind {
	case castCmdPause:
		if cmd.paused {
			c.mu.Lock()
			c.explicitPaused = true
			if c.pausedAt.IsZero() {
				c.pausedAt = time.Now()
			}
			c.sendGen++
			c.dropQueued(false)
			c.waitKey = true
			c.mu.Unlock()
			_ = WriteControl(c.control, Control{Kind: CtrlReleaseInput})
			_ = WriteControl(c.control, Control{Kind: CtrlPause, Paused: true})
			return nil
		}
		c.mu.Lock()
		c.explicitPaused = false
		c.pausedAt = time.Time{}
		c.waitKey = true
		// CtrlPause(0) 会立刻触发 kickKeyframe，这里推进 lastKey 防止紧随其后的重复 askKey。
		c.lastKey = time.Now()
		c.mu.Unlock()
		if c.seenHello {
			c.quietDeadline = time.Now().Add(reportQuiet)
		} else {
			c.quietDeadline = time.Now().Add(helloWait)
		}
		// 显式暂停恢复沿用原码率与缩放档，不做减半，避免掉入低帧档触发 CtrlScale 全量重建。
		_ = WriteControl(c.control, Control{Kind: CtrlPause, Paused: false})
		return nil

	case castCmdDetach:
		c.openAEAD = nil
		c.seenHello = false
		c.mu.Lock()
		c.detached = true
		c.sealAEAD = nil
		c.sendGen++
		c.dropQueued(false)
		c.waitKey = true
		c.ackedFrame = 0
		c.latestFrame = 0
		c.lastRefresh = time.Time{}
		c.mu.Unlock()
		c.clearPeer()
		_ = WriteControl(c.control, Control{Kind: CtrlReleaseInput})
		_ = WriteControl(c.control, Control{Kind: CtrlPause, Paused: true})
		return nil

	case castCmdAttach:
		sealAEAD, err := NewAEAD(cmd.toMobile)
		if err != nil {
			return err
		}
		openAEAD, err := NewAEAD(cmd.toMac)
		if err != nil {
			return err
		}
		c.openAEAD = openAEAD
		c.replay = Replay{}
		c.seenHello = false
		c.quietDeadline = time.Now().Add(helloWait)
		c.mu.Lock()
		c.detached = false
		c.explicitPaused = false
		c.pausedAt = time.Time{}
		c.sealAEAD = sealAEAD
		c.sendGen++
		c.dropQueued(false)
		c.waitKey = true
		c.ackedFrame = 0
		c.latestFrame = 0
		c.lastRefresh = time.Time{}
		c.lastKey = time.Now()
		c.mu.Unlock()
		c.clearPeer()
		_ = WriteControl(c.control, Control{Kind: CtrlPause, Paused: false})
		return nil
	}
	return nil
}

func (c *caster) recv() {
	buf := make([]byte, PacketLimit)
	for {
		c.drainCmds()
		c.mu.Lock()
		holdGrace := c.detached || c.explicitPaused
		c.mu.Unlock()

		wait := 200 * time.Millisecond
		if !holdGrace {
			until := time.Until(c.quietDeadline)
			if until <= 0 {
				if c.seenHello && c.pause() {
					log.Printf("desk: no report for %.0fs, pausing the picture", reportQuiet.Seconds())
					c.quietDeadline = time.Now().Add(reportGone - reportQuiet)
					continue
				}
				if c.seenHello {
					log.Printf("desk: no report for %.0fs", reportGone.Seconds())
					c.stop(ErrNoReport)
				} else {
					log.Printf("desk: no hello for %.0fs", helloWait.Seconds())
					c.stop(ErrNoHello)
				}
				return
			}
			if until < wait {
				wait = until
			}
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(wait))
		n, addr, err := c.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		c.drainCmds()
		// Detached 无钥态丢弃一切入站包（含键鼠输入），确保断链与撤销后旧 UDP 密钥彻底作废。
		if c.openAEAD == nil {
			continue
		}
		kind, counter, plain, err := Open(c.openAEAD, DirToMac, buf[:n])
		if err != nil || !c.replay.Accept(counter) {
			continue
		}
		c.mu.Lock()
		isExplicitPaused := c.explicitPaused
		c.mu.Unlock()
		switch kind {
		case PacketHello:
			c.notePeer(addr)
			if !c.seenHello {
				c.seenHello = true
				if !isExplicitPaused {
					c.quietDeadline = time.Now().Add(reportQuiet)
				}
			}
			if !isExplicitPaused {
				c.mu.Lock()
				cur := c.lastCursor
				c.mu.Unlock()
				if len(cur) > 0 {
					_ = c.send(PacketCursor, cur)
				}
			}
			log.Printf("desk: hello from %s", addr)
		case PacketReport:
			// 显式暂停期间迟到的 report 只更新对端地址，绝不解除暂停或缩短宽限。
			if isExplicitPaused {
				c.notePeer(addr)
				continue
			}
			// 解得开的报告和 hello 一样证明手机在：hello 丢了、报告到了时也从这里起算，不再等满 helloWait 按没有 hello 断开
			c.seenHello = true
			c.quietDeadline = time.Now().Add(reportQuiet)
			c.notePeer(addr)
			c.resume()
			c.onReport(plain)
		case PacketKeyframe:
			if isExplicitPaused {
				continue
			}
			if len(plain) >= 1 && plain[0] == 1 {
				if len(plain) >= 3 {
					rttMs := min(binary.BigEndian.Uint16(plain[1:3]), 500)
					c.mu.Lock()
					c.rttEst = time.Duration(rttMs) * time.Millisecond
					c.mu.Unlock()
				}
				c.askRefresh()
			} else {
				c.askKey()
			}
		case PacketNack:
			if isExplicitPaused {
				continue
			}
			c.resend(plain)
		case PacketInput:
			if c.onInput != nil {
				ack := c.onInput(plain)
				c.mu.Lock()
				prevAck := c.inputAck
				c.inputAck = ack
				c.mu.Unlock()
				if !isExplicitPaused && (ack != prevAck || InputHasReliable(plain)) {
					c.sendBeat()
				}
			}
		}
	}
}

func (c *caster) currentPeer() net.Addr {
	c.peerMu.Lock()
	defer c.peerMu.Unlock()
	return c.peer
}

// startLocked 是新画面的起始码率和上限：直连照 Moonlight 给足，中转照旧从 PictureBitrate 起步。调用方持有 mu。
func (c *caster) startLocked() (uint32, uint32) {
	if c.direct {
		ceil := c.directCeil
		if ceil == 0 {
			ceil = rateCeil
		}
		return DirectBitrate(c.fullW, c.fullH), ceil
	}
	return PictureBitrate(c.fullW, c.fullH), relayCeil
}

func (c *caster) stats() CastStats {
	c.mu.Lock()
	codec := "hevc"
	if c.codec == CodecH264 {
		codec = "h264"
	}
	st := CastStats{
		Codec:           codec,
		Width:           c.curW,
		Height:          c.curH,
		FullWidth:       c.fullW,
		FullHeight:      c.fullH,
		FPS:             c.fps,
		PinnedFPS:       c.pinned,
		Bitrate:         c.bitrate,
		Direct:          c.direct,
		RTTMs:           c.rttEst.Milliseconds(),
		LossRate:        c.lastLoss,
		Congested:       c.congestion.Level != CongestionNone,
		CongestionLevel: c.congestion.Level,
		Refreshes:       c.refreshCount,
		Keyframes:       c.keyframeCount,
		QueueDrops:      c.dropped,
		MaxQueued:       c.maxQueued,
		AckedFrame:      c.ackedFrame,
		SawtoothExempts: c.sawtoothExempts,
	}
	c.mu.Unlock()
	c.peerMu.Lock()
	st.Relay = c.peerRelay
	c.peerMu.Unlock()
	c.fpsMu.Lock()
	st.Resolution = c.resolution
	st.Scale = max(c.scale, 1)
	c.fpsMu.Unlock()
	c.histMu.Lock()
	st.Resent = c.resent
	st.ResendRefused = c.refused
	c.histMu.Unlock()
	return st
}

// setPath 在画面改走直连或中转时换上限。手机的 hello 常比第一个画面配置晚到，开头按中转起步，
// 第一次认出直连（first）再换成直连的起始码率。之后换线路（中转打洞成直连、直连断了走中转）只改上限，
// 码率和调码率的记录照旧：刚因为拥堵降下来的码率不该一换线路就跳回去。
func (c *caster) setPath(direct, first bool) {
	c.mu.Lock()
	if c.direct == direct {
		c.mu.Unlock()
		return
	}
	c.direct = direct
	if !c.haveConfig {
		c.mu.Unlock()
		return
	}
	start, ceil := c.startLocked()
	bitrate := min(c.bitrate, ceil)
	if first {
		bitrate = start
		c.rate.reset(time.Now(), bitrate, ceil)
	} else {
		c.rate.setCeiling(ceil)
	}
	unchanged := bitrate == c.bitrate
	c.bitrate = bitrate
	c.mu.Unlock()
	if unchanged {
		log.Printf("desk: path direct=%v, ceiling %d", direct, ceil)
		return
	}
	log.Printf("desk: path direct=%v, bitrate %d, ceiling %d", direct, bitrate, ceil)
	_ = WriteControl(c.control, Control{Kind: CtrlBitrate, Bitrate: bitrate})
	c.applyFPS(bitrate)
}

// notePeer 在 hello 或 report 解得开时记下源地址。地址变了（切网络）或同一地址的中转/直连属性变了就更新路径。
func (c *caster) notePeer(addr net.Addr) {
	if addr == nil {
		return
	}
	c.peerMu.Lock()
	changed, first := false, false
	defer func() {
		direct := c.peer != nil && !c.peerRelay
		c.peerMu.Unlock()
		if changed {
			c.setPath(direct, first)
		}
	}()
	relay := c.isRelay != nil && c.isRelay(addr)
	if !relay {
		c.directAt = time.Now()
	}
	if c.peer != nil && sameAddr(c.peer, addr) {
		if c.peerRelay != relay {
			c.peerRelay = relay
			changed = true
		}
		return
	}
	if relay && c.peer != nil && !c.peerRelay && time.Since(c.directAt) < directHold {
		return
	}
	next := cloneAddr(addr)
	first = c.peer == nil
	if !first {
		log.Printf("desk: peer %s -> %s", c.peer, next)
	}
	c.peer = next
	c.peerRelay = relay
	changed = true
	if first {
		// 不能在 peerMu 里发：submit 要再取它
		go c.sendEarly()
	}
}

// ReadFrom 交回来的地址只保证到下一次读，对端要留着用，得自己拷一份。
func cloneAddr(a net.Addr) net.Addr {
	u, ok := a.(*net.UDPAddr)
	if !ok {
		return a
	}
	c := *u
	if u.IP != nil {
		c.IP = append(net.IP(nil), u.IP...)
	}
	return &c
}

func sameAddr(a, b net.Addr) bool {
	return a.String() == b.String()
}

func (c *caster) onReport(plain []byte) {
	if len(plain) < 8+4+4+8+8+4 {
		return
	}
	now := time.Now()
	loss := binary.BigEndian.Uint32(plain[8:12])
	packets := binary.BigEndian.Uint32(plain[12:16])
	gap := time.Duration(binary.BigEndian.Uint32(plain[32:36])) * time.Microsecond
	var shouldBeat bool
	var sendAckFrame uint64
	c.mu.Lock()
	if len(plain) >= 44 {
		if monoUs := binary.BigEndian.Uint64(plain[36:44]); monoUs != 0 {
			firstEcho := c.lastClientMonoUs == 0
			c.lastClientMonoUs = monoUs
			c.reportRecvAt = now
			if firstEcho || now.Sub(c.lastEchoBeatAt) >= echoBeatGap {
				shouldBeat = true
			}
		}
	}
	if len(plain) >= 52 {
		if ackFrame := binary.BigEndian.Uint64(plain[44:52]); ackFrame > c.ackedFrame && ackFrame <= c.latestFrame {
			c.ackedFrame = ackFrame
			sendAckFrame = ackFrame
		}
	}
	if binary.BigEndian.Uint64(plain[24:32]) == 1 {
		q := time.Duration(binary.BigEndian.Uint64(plain[16:24])) * time.Microsecond
		own := c.ownDelay(now)
		c.rate.addQueueWithOwn(max(q-own, 0), own)
	}
	// 帧率上限降下来以后帧间隔本来就长，和采集节奏的估计比要按上限算，不然把降帧当成排队
	base := max(c.sendGap, time.Second/time.Duration(max(c.fps, 1)))
	d := c.rate.add(now, loss, packets, gap, base)
	var (
		congChanged bool
		congSnap    CongestionSnapshot
	)
	if d.evaluated {
		c.lastLoss = d.loss
		if d.sawtooth {
			c.sawtoothExempts++
		}
		var cutAge time.Duration
		if !c.rate.lastCut.IsZero() {
			cutAge = now.Sub(c.rate.lastCut)
		}
		level := EvaluateCongestion(d, cutAge)
		congChanged = level != c.congestion.Level
		congSnap = CongestionSnapshot{
			Level:     level,
			LossRate:  d.loss,
			QueueMs:   d.queue.Milliseconds(),
			Bitrate:   d.bitrate,
			UpdatedAt: now,
		}
		c.congestion = congSnap
	}
	if d.changed {
		c.bitrate = d.bitrate
	}
	c.mu.Unlock()
	if sendAckFrame > 0 && c.control != nil {
		_ = WriteControl(c.control, Control{Kind: CtrlAckFrame, Frame: sendAckFrame})
	}
	if shouldBeat {
		c.sendBeat()
	}
	if !d.evaluated {
		return
	}
	if congChanged && c.control != nil {
		_ = WriteControl(c.control, Control{Kind: CtrlCongestion, Congestion: congSnap.Level})
	}
	if c.onCongestion != nil && (congChanged || congSnap.Level != CongestionNone) {
		c.onCongestion(congSnap)
	}
	action := "hold"
	if d.changed && d.bitrate < d.from {
		action = "down"
	} else if d.changed && d.bitrate > d.from {
		action = "up"
	}
	if !d.changed && !c.verbose {
		return
	}
	log.Printf("desk: rate %s loss=%.3f packets=%d late=%v sawtooth=%v gap=%s queue=%s qdist=n:%d,own:%d,min:%s,p25:%s,p50:%s,p75:%s,max:%s bitrate=%d congested=%v",
		action, d.loss, d.packets, d.late, d.sawtooth, d.gap, d.queue,
		d.qdist.n, d.qdist.own, d.qdist.min, d.qdist.p25, d.qdist.p50, d.qdist.p75, d.qdist.max,
		d.bitrate, d.congested)
	if !d.changed {
		return
	}
	_ = WriteControl(c.control, Control{Kind: CtrlBitrate, Bitrate: d.bitrate})
	c.applyFPS(d.bitrate)
}

// applyFPS 按码率定采集的帧率上限，变了才告诉子进程。
// 读管道、收报告两个协程都会调：fpsMu 盖住决定和写控制，子进程收到的顺序和决定的顺序一致。
func (c *caster) applyFPS(bitrate uint32) {
	c.fpsMu.Lock()
	defer c.fpsMu.Unlock()
	c.applyFPSLocked(bitrate)
}

// applyFPSLocked 调用方持有 fpsMu。
func (c *caster) applyFPSLocked(bitrate uint32) {
	c.mu.Lock()
	cur := c.autoFPS
	if cur == 0 {
		cur = 60
	}
	auto := fpsFor(bitrate, c.fullBit, cur)
	c.autoFPS = auto
	next := auto
	if c.pinned != 0 {
		next = c.pinned
	}
	changed := next != c.fps
	c.fps = next
	pinned := c.pinned
	c.mu.Unlock()
	if changed {
		log.Printf("desk: frame rate cap %d at bitrate %d (pinned %d)", next, bitrate, pinned)
		_ = WriteControl(c.control, Control{Kind: CtrlFPS, FPS: next})
	}
	// 码率落到 15 帧那一档及以下时画面长边减半：关键帧的大小大致跟像素数走，小到三分之一上下，慢链路上才发得完整。
	// 在手机上看，整屏缩在手机宽度里，减半看着差别不大。硬件编码器出关键帧不看码率，满尺寸的关键帧
	// 实测有 200 KB，所以要回到 30 帧那档（码率约 1.9 Mbps 以上）才升回满尺寸，那时半秒左右能发完。
	// 看的是按码率该用的档位，不是手选的帧率：手选 15 帧不该把好网络上的画面减半，手选 60 帧也不该让慢链路发满尺寸
	scale := uint32(1)
	if auto <= 15 && c.resolution == 0 {
		scale = 2
	}
	if c.scale == 0 {
		c.scale = 1
	}
	if scale != c.scale {
		c.scale = scale
		log.Printf("desk: picture scale 1/%d at bitrate %d", scale, bitrate)
		_ = WriteControl(c.control, Control{Kind: CtrlScale, Scale: scale})
	}
}

// configure 按真实基准尺寸更新预算；已有网络测量在切档、切源和恢复时都保留。
func (c *caster) configure(cfg Config) {
	c.fpsMu.Lock()
	defer c.fpsMu.Unlock()
	c.mu.Lock()
	c.codec = cfg.Codec
	c.curW, c.curH = cfg.Width, cfg.Height
	changed := !c.haveConfig || cfg.FullWidth != c.fullW || cfg.FullHeight != c.fullH
	if changed {
		c.fullW, c.fullH = cfg.FullWidth, cfg.FullHeight
		c.fullBit = PictureBitrate(c.fullW, c.fullH)
		start, ceil := c.startLocked()
		if !c.haveConfig {
			c.bitrate = start
			c.rate.reset(time.Now(), start, ceil)
		} else {
			c.rate.setCeiling(ceil)
			c.bitrate = min(c.bitrate, start, ceil)
			c.rate.bitrate = c.bitrate
			c.rate.peak = min(c.rate.peak, start)
		}
	}
	c.haveConfig = true
	bitrate := c.bitrate
	c.mu.Unlock()
	_ = WriteControl(c.control, Control{Kind: CtrlBitrate, Bitrate: bitrate})
	if changed {
		c.applyFPSLocked(bitrate)
	}
}

func (c *caster) chooseResolution(resolution uint32) error {
	c.fpsMu.Lock()
	defer c.fpsMu.Unlock()
	c.resolution = PinnedResolution(int64(resolution))
	c.mu.Lock()
	auto := c.autoFPS
	c.mu.Unlock()
	c.scale = 1
	if c.resolution == 0 && auto > 0 && auto <= 15 {
		c.scale = 2
	}
	log.Printf("desk: resolution chosen by the phone: %d, scale 1/%d", c.resolution, c.scale)
	return WriteControl(c.control, Control{Kind: CtrlResolution, Resolution: c.resolution, Scale: c.scale})
}

// pin 换手选的帧率上限（0 是回到自动），立即按现在的码率重新定帧率上限告诉子进程。
func (c *caster) pin(fps uint32) {
	fps = PinnedFPS(int64(fps))
	c.fpsMu.Lock()
	defer c.fpsMu.Unlock()
	c.mu.Lock()
	c.pinned = fps
	bitrate := c.bitrate
	c.mu.Unlock()
	log.Printf("desk: frame rate chosen by the phone: %d", fps)
	c.applyFPSLocked(bitrate)
}

// resync 把码率、帧率上限和长边除数告诉新拉起的子进程：它按默认值起步，这边记着的是告诉旧子进程的。
func (c *caster) resync() {
	c.fpsMu.Lock()
	defer c.fpsMu.Unlock()
	c.mu.Lock()
	c.ackedFrame = 0
	c.latestFrame = 0
	c.lastRefresh = time.Time{}
	bitrate, fps := c.bitrate, c.fps
	paused := c.explicitPaused || c.detached
	c.mu.Unlock()
	log.Printf("desk: helper restarted, bitrate %d, frame rate cap %d, picture scale 1/%d", bitrate, fps, max(c.scale, 1))
	_ = WriteControl(c.control, Control{Kind: CtrlBitrate, Bitrate: bitrate})
	if fps > 0 && fps != 60 {
		_ = WriteControl(c.control, Control{Kind: CtrlFPS, FPS: fps})
	}
	_ = WriteControl(c.control, Control{Kind: CtrlResolution, Resolution: c.resolution, Scale: max(c.scale, 1)})
	if paused {
		_ = WriteControl(c.control, Control{Kind: CtrlPause, Paused: true})
	}
}

// askKey 让子进程出一个关键帧。两次请求至少隔 keyGap，慢链路上还要隔上一个关键帧发送时长的两倍；
// 关键帧正在发或排着时先不要：手机丢包后每 200ms 要一次，不拦着的话关键帧一个接一个，把链路堵死。
func (c *caster) askKey() {
	c.mu.Lock()
	gap := max(keyGap, 2*c.keySend)
	pending := c.sendingKey || slices.ContainsFunc(c.queue, func(f Frame) bool { return f.Keyframe })
	if pending && !c.keyArmed {
		c.keyArmed = true
		time.AfterFunc(gap, c.fireKey)
	}
	if pending {
		c.mu.Unlock()
		return
	}
	if !c.lastKey.IsZero() {
		if wait := gap - time.Since(c.lastKey); wait > 0 {
			// 间隔没到就先记着，到点再要。丢掉这次请求要等手机 200ms 后重试，补帧会晚一截。
			if !c.keyArmed {
				c.keyArmed = true
				time.AfterFunc(wait, c.fireKey)
			}
			c.mu.Unlock()
			return
		}
	}
	c.keyArmed = false
	c.lastKey = time.Now()
	c.keyframeCount++
	c.mu.Unlock()
	if c.control != nil {
		_ = WriteControl(c.control, Control{Kind: CtrlKeyframe})
	}
	log.Printf("desk: keyframe requested")
}

// askRefresh 向子进程请求一帧基于已确认 LTR 的小体积无花屏恢复帧，不置 waitKey 丢弃在途普通帧，
// 让 NACK 补包与恢复帧并行赛跑，谁先就绪用谁。若关键帧已在途或排队、或发送队列已积压则暂不叠发。
func (c *caster) askRefresh() {
	c.mu.Lock()
	if len(c.queue) >= 2 || c.sendingKey || slices.ContainsFunc(c.queue, func(f Frame) bool { return f.Keyframe }) {
		c.mu.Unlock()
		return
	}
	gap := max(refreshGap, c.rttEst)
	if !c.lastRefresh.IsZero() && time.Since(c.lastRefresh) < gap {
		c.mu.Unlock()
		return
	}
	c.lastRefresh = time.Now()
	c.refreshCount++
	c.mu.Unlock()
	if c.control != nil {
		_ = WriteControl(c.control, Control{Kind: CtrlLTRRefresh})
	}
	log.Printf("desk: ltr refresh requested")
}

func (c *caster) fireKey() {
	c.mu.Lock()
	c.keyArmed = false
	c.mu.Unlock()
	c.askKey()
}
