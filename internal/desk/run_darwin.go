//go:build darwin

package desk

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	codecHEVCFourCC = 0x68766331
	codecH264FourCC = 0x61766331
	pixel420v       = 0x34323076
	benchWindow     = 2 * time.Second
)

// active 给屏幕采集的 Objective-C 回调用。一个进程里只有这一次采集。
var active *engine

type engine struct {
	mac *macAPI
	opt Options
	out io.Writer

	stream   objc.ID
	block    objc.Block
	observer objc.ID
	// live 是正在用的流（stream 的值），样本和停止的回调按它认：旧流排空队列在后台做，停下之后还可能交来样本、报停止
	live atomic.Uintptr
	// parts 是 stream 用着的过滤器、输出对象（也是它的 delegate，SCStream 只弱引用它）和样本队列：
	// 流确认停下、放掉之后才放，换屏、换窗口、缩放时不再每次漏一份
	parts streamParts

	// 开始时没有辅助功能权限：ticker 每秒复查，打开了报一次 StatusAccessibility，只由 ticker 读写
	axWait bool

	streamMu  sync.Mutex
	displayID uint32
	// shown 是正在看的屏，注入和滚动按它换算；和 displayID 一起改，不用拿 streamMu 就能读
	shown atomic.Uint32
	// fpsCap 是每秒最多采几帧，父进程按码率改（CtrlFPS），0 是 60
	fpsCap atomic.Uint32
	// picture 的高位是清晰度、低位是自动缩放；控制循环先存最新值，再异步重建。
	picture       atomic.Uint64
	activePicture uint64 // streamMu 保护，一次重建使用同一份设置
	fullW, fullH  int
	// locked 是 Mac 锁着屏：照常采集，打字按键码注入
	locked   atomic.Bool
	dropping atomic.Bool
	// paused 是显式后台暂停标志（CtrlPause）：独立于 fpsCap，暂停时将 SCStream 间隔降到 1s 并短路编码/音频/光标。
	paused       atomic.Bool
	pauseMu      sync.Mutex
	pauseRunning bool
	encReopen    atomic.Bool

	// win 是只看的那个窗口（ID 为 0 看整块屏），和 displayID 一起在 streamMu 下改，读用 winMu
	winMu sync.Mutex
	win   watched
	// lockWin 是锁屏时只看着的窗口：锁屏界面不在窗口里，锁屏期间看主屏，解锁后换回它。在 streamMu 下读写
	target        atomic.Pointer[captureTarget]
	appliedTarget *captureTarget // streamMu 保护
	lockWin       uint32
	// gone 是正在看的窗口没了、退回了整块屏，下一次报屏列表时告诉手机
	gone atomic.Bool
	// checking 是每秒的窗口检查还没做完，不叠着做
	checking atomic.Bool

	// excludeWins 是整屏采集需排除的 CGWindowID（如隐私屏保遮罩窗），与 --exclude-app 一起过滤。
	excludeWinMu  sync.Mutex
	excludeWins   []uint32
	filterSeq     atomic.Uint64
	filterRunning atomic.Bool

	encMu       sync.Mutex
	enc         uintptr
	codec       byte
	lowLatency  bool
	ltrEnabled  bool
	width       int
	height      int
	nalLen      int
	force       atomic.Bool
	forceLTR    atomic.Bool
	encodeFails atomic.Int32 // 连着失败的编码次数，出一帧清零
	bitrate     atomic.Uint32
	bitrateSet  atomic.Bool
	forceDict   uintptr
	frameNumber uint64
	lastPTS     int64 // 上一帧的编码时间戳（距 born 的纳秒），encodeMu 保护

	// 当前编码会话的 LTR 令牌环形表；重开编码器时清空，严禁跨 session 混用 token
	ltrMu      sync.Mutex
	ltrSession uintptr
	ltrRing    [ltrRingSize]ltrSlot
	ltrNext    int
	lastIDR    time.Time

	pendMu sync.Mutex
	pend   map[uint64]*stamp

	// 最近采到的一帧（retain 着）和它交给的编码器。画面停住后 refine 切换至静止收敛档补清文字
	lastMu          sync.Mutex
	last            uintptr
	lastSession     uintptr
	lastAt          time.Time
	refineLeft      int
	refinePass      int
	stillGen        uint64
	stillTinyStreak int
	wake            chan struct{}
	lastInputNs     atomic.Int64  // 最近一次非 Move 实质输入事件的 UnixNano，供 refine 防争抢让路
	congestionLevel atomic.Uint32 // 链路拥塞档位（CtrlCongestion），严重拥塞时跳过静止补帧
	// 采集回调和 refine 都交帧，编号、时间戳与 (appliedBits, stillApplied) 编码配置切换均由 encodeMu 串行保护
	encodeMu       sync.Mutex
	stillApplied   bool
	appliedSession uintptr
	appliedBits    uint32
	fpsDirty       atomic.Bool

	statMu  sync.Mutex
	samples []time.Duration
	fps     int
	asyncN  int
	phase   string

	wantLow, wantHW, wantPowerOff bool

	mov *movie

	born time.Time // 进程开始，量出第一帧前各步耗时

	writeMu  sync.Mutex
	stopping atomic.Bool
	stop     chan struct{}
	got      chan Frame
	err      error

	inMu sync.Mutex
	in   *injector

	vdispMu            sync.Mutex
	vmon               *virtualMonitor
	vmonID             atomic.Uint32
	origDisplayOrigins []DisplayOrigin
	vdispQueueMu       sync.Mutex
	vdispPending       *VirtualDisplaySpec
	vdispRunning       bool
	encWidth           atomic.Int32
	encHeight          atomic.Int32
	restoreStore       *DisplayRestoreStore
	headlessRetried    atomic.Bool

	audioEnc atomic.Pointer[OpusEncoder]
	dropMu   sync.Mutex
}

const (
	ltrRingSize        = 64
	cfNumberSInt64Type = 4
)

type ltrSlot struct {
	frame    uint64
	token    int64
	valid    bool
	acked    bool
	sentToVT bool
}

type stamp struct {
	session    uintptr // 交给哪个编码器的，换了编码器以后旧的报错不算
	capture    int64
	start      time.Time
	number     uint64
	pts        int64 // 编码时间戳，距 born 的纳秒
	ltrRefresh bool
	still      bool
	stillGen   uint64
	stillBits  uint32
	stillFPS   uint32
	returned   atomic.Bool
}

type movie struct {
	writer objc.ID
	input  objc.ID
	url    objc.ID
	path   string
}

func runDarwin(o Options) error {
	if o.Frames == nil {
		o.Frames = os.Stdout
	}
	if o.Control == nil {
		o.Control = os.Stdin
	}
	if o.Log == nil {
		o.Log = os.Stderr
	}
	if o.LongEdge == 0 {
		o.LongEdge = 1920
	}
	if o.Bench && o.Mov != "" {
		return fmt.Errorf("desk: --bench and --mov cannot be used together")
	}
	mac, err := loadMac()
	if err != nil {
		return err
	}
	mac.stayInBackground()
	e := &engine{
		mac: mac, opt: o, out: o.Frames,
		pend: map[uint64]*stamp{}, stop: make(chan struct{}), wake: make(chan struct{}, 1),
		nalLen: 4, born: time.Now(),
		excludeWins:  NormalizeWindowIDs(o.ExcludeWindows),
		restoreStore: NewDisplayRestoreStore(o.Home),
	}
	e.activePicture = pictureSetting(o.Resolution, 1)
	e.picture.Store(e.activePicture)
	// 低延迟码率控制默认开着。UsingHardwareAcceleratedVideoEncoder 读回来经常是 false，
	// 并不能说明这一路是软件编码，不用它决定开不开。
	// 它有画质下限：码率不够时整帧丢掉，实际帧率可能只有上限（fpsLadder）的四到五成。关掉的话帧出满，
	// 每帧却糊得多（台架上低档 SSIM 从约 0.8 掉到 0.3~0.55），桌面以文字为主，清楚优先，不关（2026-11-11 定）。
	e.wantLow = true
	active = e
	logResponsible(o.Log)
	if o.SelfTest {
		return e.selfTest()
	}
	if o.InputTest {
		return e.inputTest()
	}
	if !mac.preflight() {
		// 子进程只在用户要看桌面时才被拉起，这时弹系统授权框：它把 App 加进录屏列表，不弹就得用户自己去找
		mac.request()
		_ = WriteFrame(o.Frames, Frame{Kind: KindStatus, CaptureUnixNano: time.Now().UnixNano(), Payload: []byte{StatusNoScreen}})
		return fmt.Errorf("desk: screen recording is not allowed; turn on %s in System Settings > Privacy & Security > Screen & System Audio Recording", recordingAppName())
	}
	if err := registerDelegate(mac); err != nil {
		return err
	}
	if !e.accessibilityTrusted() {
		// 缺辅助功能不挡画面。提示是异步的，这次仍报未授权，用户打开后再拉起才生效。
		_ = WriteFrame(o.Frames, Frame{Kind: KindStatus, CaptureUnixNano: time.Now().UnixNano(), Payload: []byte{StatusNoAccessibility}})
		e.logf("accessibility is not allowed; turn on %s in System Settings > Privacy & Security > Accessibility", recordingAppName())
		e.axWait = true
	}
	e.force.Store(true)
	if o.CaptureAudio {
		if enc, aerr := NewOpusEncoder(); aerr != nil {
			e.logf("audio encoder unavailable, continuing video-only: %v", aerr)
		} else {
			e.audioEnc.Store(enc)
		}
	}
	// 控制管道和采集都等跑圈起来再开始。提前 CFRunLoopStop 停不住还没开始的跑圈。
	boot := objc.NewBlock(func(objc.Block) {
		go e.control()
		go e.ticker()
		go e.refine()
		if o.HideCursor {
			go e.cursorLoop()
		}
		if o.Seconds > 0 {
			time.AfterFunc(time.Duration(o.Seconds)*time.Second, func() { e.halt(nil) })
		}
		if e.watchScreen() {
			e.begin()
		}
	})
	mac.perform(mac.mainLoop(), mac.commonModes, uintptr(boot))
	mac.wake(mac.mainLoop())
	mac.runLoop()
	e.summary()
	return e.err
}

func (e *engine) logf(format string, args ...any) {
	fmt.Fprintf(e.opt.Log, "desk: "+format+"\n", args...)
}

func (e *engine) begin() {
	e.block = objc.NewBlock(func(_ objc.Block, content, err objc.ID) {
		// 完成回调返回后这些对象就释放了，字符串和引用要在返回前拿走。
		var msg string
		if err != 0 {
			msg = e.mac.goString(e.mac.init(err, e.mac.sel("localizedDescription")))
		}
		if content != 0 {
			e.mac.retain(content, e.mac.sel("retain"))
		}
		go e.gotContent(content, msg)
	})
	e.mac.getContent(e.mac.clsShareable, e.mac.sel("getShareableContentWithCompletionHandler:"), uintptr(e.block))
}

func (e *engine) gotContent(content objc.ID, msg string) {
	defer func() {
		if content != 0 {
			e.mac.release(content, e.mac.sel("release"))
		}
	}()
	if content == 0 {
		if msg == "" {
			msg = "ScreenCaptureKit returned no displays"
		}
		e.halt(fmt.Errorf("desk: %s", msg))
		return
	}
	e.logf("shareable content after %s", time.Since(e.born).Round(time.Millisecond))
	displays := e.mac.init(content, e.mac.sel("displays"))
	n := e.mac.count(displays, e.mac.sel("count"))
	// 手机记着的那块屏还在就看它，不然看主屏（主屏不在列表里时看第一块）
	main := e.mac.mainDisplay()
	var want, fallback objc.ID
	var wantID, fallbackID uint32
	for i := range n {
		d := e.mac.at(displays, e.mac.sel("objectAtIndex:"), i)
		id := uint32(e.mac.integer(d, e.mac.sel("displayID")))
		if id != 0 && id == e.opt.Display {
			want, wantID = d, id
		}
		if fallback == 0 || id == main {
			fallback, fallbackID = d, id
		}
	}
	display, chosen := want, wantID
	if display == 0 {
		display, chosen = fallback, fallbackID
	}
	pw, ph := e.mac.displayPixels(chosen)
	if display == 0 || pw < 2 || ph < 2 {
		// 无头 Mac mini / 合盖 MacBook 尚无活跃屏时，在报错前按配置自动拉起 HiDPI 虚拟屏并重新枚举一次。
		if (e.opt.AutoVirtual || (e.opt.VirtualWidth > 0 && e.opt.VirtualHeight > 0)) && e.headlessRetried.CompareAndSwap(false, true) {
			spec := VirtualDisplaySpec{Width: e.opt.VirtualWidth, Height: e.opt.VirtualHeight, HiDPI: e.opt.VirtualHiDPI}
			if spec.Width <= 0 || spec.Height <= 0 {
				spec = VirtualDisplaySpec{Width: 1920, Height: 1080, HiDPI: true}
			}
			if err := e.setVirtualDisplay(spec); err == nil && e.vmonID.Load() != 0 {
				e.opt.Display = e.vmonID.Load()
				e.begin()
				return
			}
		}
		e.halt(fmt.Errorf("desk: no main display"))
		return
	}
	// 配置帧先于采集流交出去，父进程可能立刻补发恢复设置；让重建等初始流打开后再执行。
	e.streamMu.Lock()
	if e.stopping.Load() {
		e.streamMu.Unlock()
		return
	}
	e.activePicture = e.picture.Load()
	e.displayID = chosen
	e.shown.Store(chosen)
	tw, th := e.fit(pw, ph, false)
	e.width, e.height = tw, th
	codec := CodecHEVC
	if e.opt.Codec == "h264" {
		codec = CodecH264
	}
	if err := e.openEncoder(codec); err != nil {
		e.streamMu.Unlock()
		e.halt(err)
		return
	}
	e.writeConfig()
	if err := e.openMovie(); err != nil {
		e.streamMu.Unlock()
		e.halt(err)
		return
	}
	filter, missed := e.buildDisplayFilter(display, content)
	err := e.openStream(filter)
	e.streamMu.Unlock()
	if err != nil {
		e.halt(err)
		return
	}
	if missed {
		e.scheduleFilterRefresh()
	}
	e.logf("capturing display %d %dx%d -> %dx%d %s low-latency=%v, started after %s", chosen, pw, ph, tw, th, codecName(e.codec), e.lowLatency, time.Since(e.born).Round(time.Millisecond))
	e.writeDisplays()
}

// buildDisplayFilter 构造采整块屏的过滤器，去掉被排除的 App 和指定窗口（如隐私屏保遮罩窗），
// 并报告是否有指定的排除窗口尚未出现在本次 SCShareableContent 中。
func (e *engine) buildDisplayFilter(display, content objc.ID) (filter objc.ID, missedWindows bool) {
	m := e.mac
	excludeWins := e.excludedWindowIDs()
	if len(excludeWins) > 0 {
		wins, matched := e.excludedWindows(content, excludeWins)
		return m.initFilter(m.alloc(m.clsFilter, m.sel("alloc")), m.sel("initWithDisplay:excludingWindows:"), display, wins), matched < len(excludeWins)
	}
	if len(e.opt.Exclude) == 0 {
		empty := m.emptyArray(m.clsArray, m.sel("array"))
		return m.initFilter(m.alloc(m.clsFilter, m.sel("alloc")), m.sel("initWithDisplay:excludingWindows:"), display, empty), false
	}
	// exceptingWindows 留空：被排除的 App 不把单个窗口再捞回来。
	apps := e.excludedApplications(content)
	windows := m.emptyArray(m.clsArray, m.sel("array"))
	return m.initFilterApps(m.alloc(m.clsFilter, m.sel("alloc")), m.sel("initWithDisplay:excludingApplications:exceptingWindows:"), display, apps, windows), false
}

func (e *engine) excludedWindowIDs() []uint32 {
	e.excludeWinMu.Lock()
	defer e.excludeWinMu.Unlock()
	return slices.Clone(e.excludeWins)
}

func (e *engine) setExcludedWindows(ids []uint32) {
	norm := NormalizeWindowIDs(ids)
	e.excludeWinMu.Lock()
	if slices.Equal(e.excludeWins, norm) {
		e.excludeWinMu.Unlock()
		return
	}
	e.excludeWins = norm
	e.excludeWinMu.Unlock()
	e.scheduleFilterRefresh()
}

func (e *engine) scheduleFilterRefresh() {
	if e.stopping.Load() {
		return
	}
	e.filterSeq.Add(1)
	if e.filterRunning.CompareAndSwap(false, true) {
		go e.refreshDisplayFilter()
	}
}

// refreshDisplayFilter 热更新正在采集整屏的 SCContentFilter，不重启流和编码器。
func (e *engine) refreshDisplayFilter() {
	finish := func(seq uint64) bool {
		if e.filterSeq.Load() != seq {
			return false
		}
		e.filterRunning.Store(false)
		if e.filterSeq.Load() == seq || e.stopping.Load() {
			return true
		}
		return !e.filterRunning.CompareAndSwap(false, true)
	}
	retries := 0
	var retrySeq uint64
	for {
		seq := e.filterSeq.Load()
		if seq != retrySeq {
			retrySeq = seq
			retries = 0
		}
		if e.stopping.Load() {
			e.filterRunning.Store(false)
			return
		}
		e.streamMu.Lock()
		stream, dispID := e.stream, e.displayID
		watchingWin := e.watching().ID != 0
		e.streamMu.Unlock()
		if stream == 0 || dispID == 0 || watchingWin {
			if finish(seq) {
				return
			}
			continue
		}
		display, content, err := e.fetchDisplay(dispID)
		if err != nil {
			e.logf("update excluded windows: %v", err)
			if retries < 2 && e.filterSeq.Load() == seq && !e.stopping.Load() {
				retries++
				time.Sleep(time.Duration(retries) * 150 * time.Millisecond)
				continue
			}
			if finish(seq) {
				return
			}
			continue
		}
		e.streamMu.Lock()
		if e.stopping.Load() || e.stream != stream || e.displayID != dispID || e.watching().ID != 0 {
			e.streamMu.Unlock()
			e.mac.withPool(func() {
				e.mac.release(display, e.mac.sel("release"))
				e.mac.release(content, e.mac.sel("release"))
			})
			if finish(seq) {
				return
			}
			continue
		}
		type updateRes struct {
			failed bool
			msg    string
		}
		var filter objc.ID
		var missed bool
		done := make(chan updateRes, 1)
		block := objc.NewBlock(func(_ objc.Block, err objc.ID) {
			var res updateRes
			if err != 0 {
				res.failed = true
				res.msg = e.mac.goString(e.mac.init(err, e.mac.sel("localizedDescription")))
			}
			done <- res
		})
		e.mac.withPool(func() {
			filter, missed = e.buildDisplayFilter(display, content)
			e.mac.release(display, e.mac.sel("release"))
			e.mac.release(content, e.mac.sel("release"))
			if filter != 0 {
				e.mac.updateFilter(stream, e.mac.sel("updateContentFilter:completionHandler:"), filter, uintptr(block))
			}
		})
		if filter == 0 {
			e.streamMu.Unlock()
			block.Release()
			if finish(seq) {
				return
			}
			continue
		}
		shouldRetry := false
		select {
		case res := <-done:
			block.Release()
			if res.failed {
				e.mac.withPool(func() { e.mac.release(filter, e.mac.sel("release")) })
				e.logf("update excluded windows: %s", res.msg)
				shouldRetry = true
			} else {
				old := e.parts.filter
				e.parts.filter = filter
				if old != 0 {
					e.mac.withPool(func() { e.mac.release(old, e.mac.sel("release")) })
				}
				e.force.Store(true)
				// 新上屏的遮罩窗可能稍晚进入 SCShareableContent.windows，短退避补刷一次。
				shouldRetry = missed
			}
		case <-time.After(2 * time.Second):
			// 超时后由后台等待晚回调统一释放 block 与临时 filter，避免泄露或野指针。
			e.logf("update excluded windows: no answer from ScreenCaptureKit")
			go func(b objc.Block, f objc.ID, ch <-chan updateRes) {
				<-ch
				b.Release()
				e.mac.withPool(func() { e.mac.release(f, e.mac.sel("release")) })
			}(block, filter, done)
			shouldRetry = true
		}
		e.streamMu.Unlock()
		if shouldRetry && retries < 2 && e.filterSeq.Load() == seq && !e.stopping.Load() {
			retries++
			time.Sleep(time.Duration(retries) * 150 * time.Millisecond)
			continue
		}
		if finish(seq) {
			return
		}
	}
}

// streamParts 是一个采集流用着、要等流停下才能放的对象。
type streamParts struct {
	filter, del objc.ID
	queue       uintptr
	audioQueue  uintptr
}

// releaseParts 放掉一个已经停下、放掉的流用过的东西。先在样本队列上排一个空任务等它跑完：
// 停下之前排进去的样本回调还在队列里的话，会用到输出对象，不能先放。
func (m *macAPI) releaseParts(p streamParts) {
	if p.queue != 0 {
		m.queueSync(p.queue, 0, drainCallback())
	}
	if p.audioQueue != 0 {
		m.queueSync(p.audioQueue, 0, drainCallback())
	}
	if p.filter != 0 {
		m.release(p.filter, m.sel("release"))
	}
	if p.del != 0 {
		m.release(p.del, m.sel("release"))
	}
	if p.queue != 0 {
		m.queueRelease(p.queue)
	}
	if p.audioQueue != 0 {
		m.queueRelease(p.audioQueue)
	}
}

func (e *engine) openStream(filter objc.ID) error {
	m := e.mac
	if filter == 0 {
		return fmt.Errorf("desk: content filter failed")
	}
	cfg := e.streamConfig()
	del := m.init(m.alloc(delegateClass, m.sel("alloc")), m.sel("init"))
	stream := m.initStream(m.alloc(m.clsStream, m.sel("alloc")), m.sel("initWithFilter:configuration:delegate:"), filter, cfg, del)
	m.release(cfg, m.sel("release"))
	name := append([]byte("posse.desk.capture"), 0)
	queue := m.queueCreate(unsafe.Pointer(&name[0]), 0)
	parts := streamParts{filter: filter, del: del, queue: queue}
	var nserr objc.ID
	if !m.addOutput(stream, m.sel("addStreamOutput:type:sampleHandlerQueue:error:"), del, 0, queue, &nserr) {
		msg := "could not add a stream output"
		if nserr != 0 {
			msg = m.goString(m.init(nserr, m.sel("localizedDescription")))
		}
		// 还没开始采集：流和它用的东西一起放掉
		m.release(stream, m.sel("release"))
		m.releaseParts(parts)
		return fmt.Errorf("desk: %s", msg)
	}
	if e.opt.CaptureAudio && e.audioEnc.Load() != nil {
		aname := append([]byte("posse.desk.audio"), 0)
		aqueue := m.queueCreate(unsafe.Pointer(&aname[0]), 0)
		var aerr objc.ID
		if m.addOutput(stream, m.sel("addStreamOutput:type:sampleHandlerQueue:error:"), del, 1, aqueue, &aerr) {
			parts.audioQueue = aqueue
		} else {
			if aerr != 0 {
				e.logf("audio output unavailable: %s", m.goString(m.init(aerr, m.sel("localizedDescription"))))
			}
			m.queueRelease(aqueue)
		}
	}
	e.stream = stream
	e.parts = parts
	e.live.Store(uintptr(stream))
	started := make(chan error, 1)
	block := objc.NewBlock(func(_ objc.Block, err objc.ID) {
		if err == 0 {
			started <- nil
			return
		}
		started <- fmt.Errorf("desk: %s", m.goString(m.init(err, m.sel("localizedDescription"))))
	})
	m.startCapture(stream, m.sel("startCaptureWithCompletionHandler:"), uintptr(block))
	err := <-started
	// 完成回调只调一次，已经调过了
	block.Release()
	return err
}

// streamConfig 是采集设置：输出尺寸、像素格式、帧率上限。开采集和运行中改帧率共用。
func (e *engine) streamConfig() objc.ID {
	m := e.mac
	fps := e.fpsCap.Load()
	if fps == 0 {
		fps = 60
	}
	cfg := m.init(m.alloc(m.clsConfig, m.sel("alloc")), m.sel("init"))
	m.setInt(cfg, m.sel("setWidth:"), e.width)
	m.setInt(cfg, m.sel("setHeight:"), e.height)
	// keepLast 一直留着一帧给 refine，编码器异步编着的也占着，3 个不够轮转
	m.setInt(cfg, m.sel("setQueueDepth:"), 5)
	m.setU32(cfg, m.sel("setPixelFormat:"), pixel420v)
	showsCursor := 1
	if e.opt.HideCursor {
		showsCursor = 0
	}
	m.setInt(cfg, m.sel("setShowsCursor:"), showsCursor)
	if e.opt.CaptureAudio && e.audioEnc.Load() != nil {
		m.setInt(cfg, m.sel("setCapturesAudio:"), 1)
		m.setInt(cfg, m.sel("setSampleRate:"), int(AudioSampleRate))
		m.setInt(cfg, m.sel("setChannelCount:"), int(AudioChannels))
		// 本机环回调试时自动排除自身进程输出，避免产生声学回授
		m.setInt(cfg, m.sel("setExcludesCurrentProcessAudio:"), 1)
	}
	if e.paused.Load() {
		// 暂停期只拉长 SCStream 采集间隔到 1s，不改 fpsCap，避免污染编码器预期帧率与恢复首帧时长。
		m.setTime(cfg, m.sel("setMinimumFrameInterval:"), cmMake(1, 1))
	} else {
		// 比理论帧间隔短 15%（0.85/fps），避免 ScreenCaptureKit 节拍抖动导致掉半帧。
		m.setTime(cfg, m.sel("setMinimumFrameInterval:"), cmMake(85, int32(fps)*100))
	}
	if m.keyMatrix709 != 0 {
		m.setPtr(cfg, m.sel("setColorMatrix:"), m.keyMatrix709)
	}
	return cfg
}

// setFPS 改采集的帧率上限，编码器的预期帧率跟着改（它按这个分配每帧的比特）。
// ScreenCaptureKit 按间隔丢帧，画面停住时最后一帧照样交出来。父进程只在变了时才发，这里不去重：
// 上一次没改成功，同样的值再来还要再试。
func (e *engine) setFPS(fps uint32) {
	if fps == 0 || fps > 120 {
		return
	}
	e.streamMu.Lock()
	defer e.streamMu.Unlock()
	if e.stream == 0 || e.stopping.Load() {
		e.fpsCap.Store(fps)
		return
	}
	e.fpsCap.Store(fps)
	done := make(chan string, 1)
	block := objc.NewBlock(func(_ objc.Block, err objc.ID) {
		msg := ""
		if err != 0 {
			msg = e.mac.goString(e.mac.init(err, e.mac.sel("localizedDescription")))
		}
		done <- msg
	})
	e.mac.withPool(func() {
		cfg := e.streamConfig()
		e.mac.updateConfig(e.stream, e.mac.sel("updateConfiguration:completionHandler:"), cfg, uintptr(block))
		// 流自己留一份，这里的引用放掉
		e.mac.release(cfg, e.mac.sel("release"))
	})
	select {
	case msg := <-done:
		block.Release()
		if msg != "" {
			e.logf("frame rate %d: %s", fps, msg)
			return
		}
	case <-time.After(2 * time.Second):
		// 后台等待迟到的 ScreenCaptureKit 回调再释放 block，防止耗尽 purego callback 槽位
		go func(b objc.Block, c <-chan string) {
			<-c
			b.Release()
		}(block, done)
		e.logf("frame rate %d: no answer from ScreenCaptureKit", fps)
		return
	}
	// SF-3-2：不在 encodeMu 锁外直接调用 vtSet(keyFPS)，仅置 fpsDirty 交由下一帧 encodeFrame 内的 applyStillProfile
	// 按当前运动/静止状态串行更新，消除与编码器属性设置的并发竞态及静止帧误覆写。
	e.fpsDirty.Store(true)
	e.logf("frame rate cap %d", fps)
}

// setPaused 切换采集子进程的显式暂停态（II′）：
// 串行更新 SCStream 采集间隔防止快速切前后台乱序反转；恢复时清音频缓冲并用缓存帧立刻出 IDR。
func (e *engine) setPaused(p bool) {
	prev := e.paused.Swap(p)
	e.pauseMu.Lock()
	needWorker := !e.pauseRunning
	e.pauseRunning = true
	e.pauseMu.Unlock()
	if needWorker {
		go e.runPauseWorker()
	}
	if !p {
		if enc := e.audioEnc.Load(); enc != nil {
			enc.Reset()
		}
		e.force.Store(true)
		if prev {
			go e.resumeFirstFrame()
		}
	}
}

func (e *engine) runPauseWorker() {
	for {
		want := e.paused.Load()
		e.applyPauseStreamConfig(want)
		e.pauseMu.Lock()
		if e.stopping.Load() || e.paused.Load() == want {
			e.pauseRunning = false
			e.pauseMu.Unlock()
			return
		}
		e.pauseMu.Unlock()
	}
}

func (e *engine) applyPauseStreamConfig(want bool) {
	e.streamMu.Lock()
	defer e.streamMu.Unlock()
	if e.stream == 0 || e.stopping.Load() {
		return
	}
	done := make(chan string, 1)
	block := objc.NewBlock(func(_ objc.Block, err objc.ID) {
		msg := ""
		if err != 0 {
			msg = e.mac.goString(e.mac.init(err, e.mac.sel("localizedDescription")))
		}
		done <- msg
	})
	e.mac.withPool(func() {
		cfg := e.streamConfig()
		e.mac.updateConfig(e.stream, e.mac.sel("updateConfiguration:completionHandler:"), cfg, uintptr(block))
		e.mac.release(cfg, e.mac.sel("release"))
	})
	select {
	case msg := <-done:
		block.Release()
		if msg != "" {
			e.logf("pause=%v updateConfiguration: %s", want, msg)
		}
	case <-time.After(2 * time.Second):
		go func(b objc.Block, c <-chan string) {
			<-c
			b.Release()
		}(block, done)
		e.logf("pause=%v updateConfiguration timed out", want)
	}
}

// kickKeyframe 用缓存的最新帧立刻编出一帧 IDR（静止屏也可立即响应恢复或关键帧请求）。
// 严格遵守锁序：不取 streamMu，先在 lastMu 内取并 retain 帧与会话，解锁后再进 encMu 核对并编码。
func (e *engine) kickKeyframe() bool {
	if e.stopping.Load() || e.dropping.Load() || e.paused.Load() {
		return false
	}
	e.lastMu.Lock()
	img := e.last
	lastSess := e.lastSession
	if img != 0 && lastSess != 0 {
		e.mac.cfRetain(img)
		e.mac.cfRetain(lastSess)
	} else {
		img, lastSess = 0, 0
	}
	e.lastMu.Unlock()
	if img == 0 {
		return false
	}
	defer e.dropLast(img, lastSess)

	e.encMu.Lock()
	valid := e.enc != 0 && e.enc == lastSess
	if valid && e.mac.pixBufWidth != nil && e.mac.pixBufHeight != nil {
		ew := int(e.encWidth.Load())
		eh := int(e.encHeight.Load())
		if ew > 0 && eh > 0 && (int(e.mac.pixBufWidth(img)) != ew || int(e.mac.pixBufHeight(img)) != eh) {
			valid = false
		}
	}
	e.encMu.Unlock()
	if !valid {
		return false
	}
	e.force.Store(true)
	e.encode(img, lastSess)
	return true
}

func (e *engine) resumeFirstFrame() {
	if e.kickKeyframe() {
		return
	}
	e.encodeMu.Lock()
	before := e.frameNumber
	e.encodeMu.Unlock()
	select {
	case <-e.stop:
		return
	case <-time.After(300 * time.Millisecond):
	}
	if e.stopping.Load() || e.paused.Load() {
		return
	}
	e.encodeMu.Lock()
	after := e.frameNumber
	e.encodeMu.Unlock()
	if after > before {
		return
	}
	// 缓存帧已失效且 300ms 内屏幕无新样本时重建流，确保 SCK 立即交出首帧。
	_ = e.rebuildDisplay(0)
}

func (e *engine) openEncoder(codec byte) error {
	m := e.mac
	fourcc := uint32(codecHEVCFourCC)
	name := "hevc"
	if codec == CodecH264 {
		fourcc = codecH264FourCC
		name = "h264"
	}
	low := e.wantLow
	session, status := e.createSession(fourcc, low)
	if status != 0 && low {
		low = false
		if session != 0 {
			m.cfRelease(session)
		}
		session, status = e.createSession(fourcc, false)
	}
	if status != 0 || session == 0 {
		return fmt.Errorf("desk: %s encoder failed (%d)", name, status)
	}
	ltrOn := e.configure(session, codec)
	e.encMu.Lock()
	e.enc = session
	e.encWidth.Store(int32(e.width))
	e.encHeight.Store(int32(e.height))
	e.codec = codec
	e.lowLatency = low
	e.ltrEnabled = ltrOn
	e.encMu.Unlock()
	e.encodeFails.Store(0)
	e.force.Store(true)
	e.forceLTR.Store(false)
	e.logf("%s encoder low-latency rate control %s, ltr %s", name, onOff(low), onOff(ltrOn))
	return nil
}

func (e *engine) createSession(fourcc uint32, low bool) (uintptr, int32) {
	m := e.mac
	var keys, vals []uintptr
	if low && m.keyLowLatency != 0 {
		keys = append(keys, m.keyLowLatency)
		vals = append(vals, uintptr(m.numBool(m.clsNumber, m.sel("numberWithBool:"), 1)))
	}
	if e.wantHW && m.keyRequireHW != 0 {
		keys = append(keys, m.keyRequireHW)
		vals = append(vals, uintptr(m.numBool(m.clsNumber, m.sel("numberWithBool:"), 1)))
	}
	var spec uintptr
	if len(keys) == 1 {
		spec = uintptr(m.dictOne(m.clsDict, m.sel("dictionaryWithObject:forKey:"), vals[0], keys[0]))
	} else if len(keys) > 1 {
		spec = uintptr(m.dictN(m.clsDict, m.sel("dictionaryWithObjects:forKeys:count:"), unsafe.Pointer(&vals[0]), unsafe.Pointer(&keys[0]), len(keys)))
	}
	var session uintptr
	status := m.vtCreate(0, int32(e.width), int32(e.height), fourcc, spec, 0, 0, vtCallback, 0, &session)
	return session, status
}

func (e *engine) configure(session uintptr, codec byte) bool {
	m := e.mac
	e.resetLTR(session)
	ltrOn := false
	m.withPool(func() {
		m.vtSet(session, m.keyRealTime, m.cfTrue)
		m.vtSet(session, m.keyReorder, m.cfFalse)
		m.vtSet(session, m.keySpeed, m.cfTrue)
		zero := m.numLong(m.clsNumber, m.sel("numberWithLongLong:"), 0)
		rate := int64(e.fpsCap.Load())
		if rate == 0 {
			rate = 60
		}
		fps := m.numLong(m.clsNumber, m.sel("numberWithLongLong:"), rate)
		m.vtSet(session, m.keyDelay, uintptr(zero))
		m.vtSet(session, m.keyFPS, uintptr(fps))
		m.vtSet(session, m.keyPrimaries, m.primaries709)
		m.vtSet(session, m.keyTransfer, m.transfer709)
		m.vtSet(session, m.keyYCbCr, m.matrix709)
		if codec == CodecHEVC && m.keyEnableLTR != 0 && m.keyAckLTRTokens != 0 &&
			m.keyForceLTRRefresh != 0 && m.keyReqLTRToken != 0 && m.cfNumberGetVal != nil {
			if st := m.vtSet(session, m.keyEnableLTR, m.cfTrue); st == 0 {
				ltrOn = true
			} else {
				e.logf("ltr rejected (%d)", st)
			}
		}
		if e.wantPowerOff && m.keyPower != 0 {
			m.vtSet(session, m.keyPower, m.cfFalse)
		}
		e.applyBitrate(session, e.initialBitrate())
		if e.forceDict == 0 && m.keyForce != 0 {
			num := m.numBool(m.clsNumber, m.sel("numberWithBool:"), 1)
			dict := m.dictOne(m.clsDict, m.sel("dictionaryWithObject:forKey:"), uintptr(num), m.keyForce)
			e.forceDict = uintptr(m.retain(dict, m.sel("retain")))
		}
	})
	return ltrOn
}

func (e *engine) resetLTR(session uintptr) {
	e.ltrMu.Lock()
	e.ltrSession = session
	e.ltrRing = [ltrRingSize]ltrSlot{}
	e.ltrNext = 0
	e.ltrMu.Unlock()
}

func (e *engine) recordLTR(session uintptr, frame uint64, token int64) {
	e.ltrMu.Lock()
	if e.ltrSession == session {
		e.ltrRing[e.ltrNext] = ltrSlot{frame: frame, token: token, valid: true}
		e.ltrNext = (e.ltrNext + 1) % ltrRingSize
	}
	e.ltrMu.Unlock()
}

func (e *engine) ackLTRFrame(ackFrame uint64) {
	if ackFrame == 0 {
		return
	}
	// 必须精确匹配帧号：手机跳过残缺帧后仅上报实际送入解码器的 LTR 帧号，严禁用 <= 误确认跳过的 LTR
	e.ltrMu.Lock()
	for i := range e.ltrRing {
		if e.ltrRing[i].valid && e.ltrRing[i].frame == ackFrame {
			e.ltrRing[i].acked = true
		}
	}
	e.ltrMu.Unlock()
}

// clearLTRBefore 在编出真实 IDR 后清除所有更早的 LTR 槽：HEVC IDR 会清空解码端 DPB，旧 LTR 不再可用。
func (e *engine) clearLTRBefore(session uintptr, frame uint64) {
	e.ltrMu.Lock()
	if e.ltrSession == session {
		for i := range e.ltrRing {
			if e.ltrRing[i].valid && e.ltrRing[i].frame < frame {
				e.ltrRing[i] = ltrSlot{}
			}
		}
	}
	e.ltrMu.Unlock()
}

// takeAckedLTRTokens 返回本帧新确认、尚未告知 VideoToolbox 的 LTR token（最多 2 个），
// 以及当前编码会话是否已有任意已确认 LTR（供 ForceLTRRefresh 决定能否编出 LTR 恢复帧）。
// 仅在有新确认时下发 AcknowledgedLTRTokens，避免重复重传同一 token 干扰编码器 LTR 槽位。
func (e *engine) takeAckedLTRTokens(session uintptr) (newTokens []int64, hasAcked bool) {
	e.ltrMu.Lock()
	defer e.ltrMu.Unlock()
	if e.ltrSession != session {
		return nil, false
	}
	var best1, best2 int = -1, -1
	for i, slot := range e.ltrRing {
		if !slot.valid || !slot.acked {
			continue
		}
		hasAcked = true
		if slot.sentToVT {
			continue
		}
		if best1 < 0 || slot.frame > e.ltrRing[best1].frame {
			if best1 >= 0 && e.ltrRing[best1].token != slot.token {
				best2 = best1
			}
			best1 = i
		} else if slot.token != e.ltrRing[best1].token && (best2 < 0 || slot.frame > e.ltrRing[best2].frame) {
			best2 = i
		}
	}
	if best1 < 0 {
		return nil, hasAcked
	}
	// 所有更旧的未发送已确认槽位一并标为已送出，防止后续帧再翻出陈旧 token
	for i := range e.ltrRing {
		if e.ltrRing[i].valid && e.ltrRing[i].acked {
			e.ltrRing[i].sentToVT = true
		}
	}
	if best2 >= 0 {
		return []int64{e.ltrRing[best1].token, e.ltrRing[best2].token}, true
	}
	return []int64{e.ltrRing[best1].token}, true
}

func (e *engine) sampleLTRToken(sample uintptr) (int64, bool) {
	if e.mac.keyReqLTRToken == 0 || e.mac.cfNumberGetVal == nil {
		return 0, false
	}
	arr := e.mac.sampleAttach(sample, 0)
	if arr == 0 || e.mac.arrayCountCF(arr) == 0 {
		return 0, false
	}
	dict := e.mac.arrayGet(arr, 0)
	num := e.mac.dictGet(dict, e.mac.keyReqLTRToken)
	if num == 0 {
		return 0, false
	}
	var token int64
	if !e.mac.cfNumberGetVal(num, cfNumberSInt64Type, unsafe.Pointer(&token)) {
		return 0, false
	}
	return token, true
}

// initialBitrate 是新开编码器的码率：切屏或自适应缩放重开编码器时延续当前已生效码率（SF-3-2），
// 避免消费 bitrateSet 标记后回退至初始 PictureBitrate。
func (e *engine) initialBitrate() uint32 {
	return e.currentBitrate()
}

func (e *engine) currentBitrate() uint32 {
	if e.bitrateSet.Load() {
		return e.bitrate.Load()
	}
	if b := e.bitrate.Load(); b > 0 {
		return b
	}
	return PictureBitrate(e.width, e.height)
}

func (e *engine) applyBitrate(session uintptr, bits uint32) {
	e.applyBitrateMode(session, bits, false)
}

func (e *engine) applyBitrateMode(session uintptr, bits uint32, still bool) {
	if bits < rateFloor {
		bits = rateFloor
	}
	if bits > desktopRateCeil {
		bits = desktopRateCeil
	}
	m := e.mac
	m.withPool(func() {
		num := m.numLong(m.clsNumber, m.sel("numberWithLongLong:"), int64(bits))
		if st := m.vtSet(session, m.keyBitrate, uintptr(num)); st != 0 {
			e.logf("average bitrate rejected (%d)", st)
		}
		limitBytes, windowSecs := dataRateLimitWindow(bits, still)
		bytes := m.numLong(m.clsNumber, m.sel("numberWithLongLong:"), limitBytes)
		secs := m.numDouble(m.clsNumber, m.sel("numberWithDouble:"), windowSecs)
		ids := [2]uintptr{uintptr(bytes), uintptr(secs)}
		arr := m.arrayCount(m.clsArray, m.sel("arrayWithObjects:count:"), unsafe.Pointer(&ids[0]), 2)
		st := m.vtSet(session, m.keyLimits, uintptr(arr))
		if st != 0 {
			e.logf("data rate limits rejected (%d)", st)
		}
	})
}

// applyEncoderProfile 在 encodeMu 内统一管理 VideoToolbox 的 (appliedBits, stillApplied) 状态切换，
// 确保峰值清晰帧（stillPeakPass）临时拉升的码率在下一帧（无论运动帧或后续静止帧）100% 恢复。
func (e *engine) applyEncoderProfile(session uintptr, bits uint32, still bool) {
	if e.appliedSession != session {
		e.appliedSession = session
		e.stillApplied = false
		e.appliedBits = 0
	}
	// 消费外部码率更新标记；最新目标值已通过 bits 传入并与 appliedBits 比对
	e.bitrateSet.Swap(false)
	if bits < rateFloor {
		bits = rateFloor
	}
	if bits > desktopRateCeil {
		bits = desktopRateCeil
	}
	dirty := e.fpsDirty.Swap(false)
	if still != e.stillApplied || dirty {
		fps := e.fpsCap.Load()
		if fps == 0 {
			fps = 60
		}
		targetFPS := fps
		if still {
			targetFPS = stillRefineFPS(fps)
		}
		m := e.mac
		m.withPool(func() {
			n := m.numLong(m.clsNumber, m.sel("numberWithLongLong:"), int64(targetFPS))
			m.vtSet(session, m.keyFPS, uintptr(n))
		})
		e.applyBitrateMode(session, bits, still)
		e.stillApplied = still
		e.appliedBits = bits
		return
	}
	if bits != e.appliedBits {
		e.applyBitrateMode(session, bits, still)
		e.appliedBits = bits
	}
}

// onSample 收一个样本。stream 是交来样本的流：不是现在这个流的（换屏、缩放后旧流队列里还没跑完的）不编，
// 旧尺寸的帧送进新编码器会编坏。
func (e *engine) onSample(stream, sample uintptr) {
	if e.stopping.Load() || e.dropping.Load() || stream != e.live.Load() {
		return
	}
	img := e.mac.sampleImage(sample)
	if img == 0 {
		return
	}
	// 入口那次核对之后可能已经换了流或原地重配了尺寸：在 encMu 锁内同时核对 live 与像素尺寸，消除 ABA 竞态。
	session := e.holdEncoderFor(stream, img)
	if session == 0 {
		return
	}
	if e.paused.Load() {
		// 暂停期只更新最新缓存帧供恢复立刻出 IDR，不叫醒 refine、不编码、不写管道。
		e.keepLast(img, session, false)
		e.mac.cfRelease(session)
		return
	}
	e.keepLast(img, session, true)
	e.encode(img, session)
	e.mac.cfRelease(session)
}

// holdEncoder 取现在的编码器并 retain，用完 cfRelease。采集回调和 refine 都在别的协程里换编码器
// （切屏、改尺寸、停止）的同时编码，不 retain 的话可能拿着已经释放的会话去编。
func (e *engine) holdEncoder() uintptr {
	e.encMu.Lock()
	defer e.encMu.Unlock()
	if e.enc != 0 {
		e.mac.cfRetain(e.enc)
	}
	return e.enc
}

func (e *engine) closeEncoder() {
	e.encMu.Lock()
	old := e.enc
	e.enc = 0
	e.encMu.Unlock()
	if old != 0 {
		e.mac.vtComplete(old, cmTime{})
		e.mac.vtInvalidate(old)
		e.mac.cfRelease(old)
	}
}

func (e *engine) isCurrentEncoder(session uintptr) bool {
	e.encMu.Lock()
	current := e.enc == session
	e.encMu.Unlock()
	return current
}

// holdEncoderFor 和 holdEncoder 一样，只在 stream 还是现在的流且样本像素尺寸与当前编码器一致时才给。
// 这样即使原地重配复用同一个 SCStream 指针，也不会把重配前遗留的旧尺寸 CVPixelBuffer 送进新编码器。
func (e *engine) holdEncoderFor(stream, img uintptr) uintptr {
	e.encMu.Lock()
	defer e.encMu.Unlock()
	if e.enc == 0 || e.live.Load() != stream {
		return 0
	}
	if img != 0 && e.mac.pixBufWidth != nil && e.mac.pixBufHeight != nil {
		ew := int(e.encWidth.Load())
		eh := int(e.encHeight.Load())
		if ew > 0 && eh > 0 && (int(e.mac.pixBufWidth(img)) != ew || int(e.mac.pixBufHeight(img)) != eh) {
			return 0
		}
	}
	e.mac.cfRetain(e.enc)
	return e.enc
}

func (e *engine) refineWait() time.Duration {
	fps := e.fpsCap.Load()
	if fps == 0 {
		fps = 60
	}
	return max(refineIdle, 3*time.Second/time.Duration(fps))
}

// keepLast 留住刚采到的一帧和它交给的编码器（都 retain，编码器留着地址就不会被新会话复用），按 wakeRefine 叫醒 refine。
func (e *engine) keepLast(img, session uintptr, wakeRefine bool) {
	e.mac.cfRetain(img)
	e.mac.cfRetain(session)
	budget := stillRefineBudgetFor(e.currentBitrate())
	e.lastMu.Lock()
	oldImg, oldSession := e.last, e.lastSession
	e.stillGen++
	e.stillTinyStreak = 0
	e.last, e.lastSession, e.lastAt, e.refineLeft, e.refinePass = img, session, time.Now(), budget, 0
	e.lastMu.Unlock()
	e.dropLast(oldImg, oldSession)
	if wakeRefine {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

func (e *engine) dropLast(img, session uintptr) {
	if img != 0 {
		e.mac.cfRelease(img)
	}
	if session != 0 {
		e.mac.cfRelease(session)
	}
}

// refine 没有要补的帧时睡着，等 keepLast 叫醒。
func (e *engine) refine() {
	defer func() {
		e.lastMu.Lock()
		img, session := e.last, e.lastSession
		e.last, e.lastSession = 0, 0
		e.lastMu.Unlock()
		e.dropLast(img, session)
	}()
	for {
		select {
		case <-e.stop:
			return
		case <-e.wake:
		}
		for e.refineOnce() {
		}
	}
}

// refineOnce 等画面真正停住后，按静止收敛节奏切换低 ExpectedFrameRate + 0.25s 突发窗口补清文字。
func (e *engine) refineOnce() bool {
	if e.paused.Load() {
		return false
	}
	fps := e.fpsCap.Load()
	if fps == 0 {
		fps = 60
	}
	e.lastMu.Lock()
	pass := e.refinePass
	e.lastMu.Unlock()
	wait := stillRefineInterval(fps, pass)
	select {
	case <-e.stop:
		return false
	case <-time.After(wait):
	}
	if e.stopping.Load() || e.dropping.Load() || e.paused.Load() {
		return false
	}
	// 严重拥塞时暂停静止文字补帧，优先把带宽留给实时交互画面与恢复包。
	if CongestionLevel(e.congestionLevel.Load()) >= CongestionSevere {
		e.lastMu.Lock()
		e.refineLeft = 0
		e.lastMu.Unlock()
		return false
	}
	session := e.holdEncoder()
	defer func() {
		if session != 0 {
			e.mac.cfRelease(session)
		}
	}()
	e.lastMu.Lock()
	img := e.last
	if img == 0 || e.refineLeft == 0 {
		e.lastMu.Unlock()
		return false
	}
	now := time.Now()
	if now.Sub(e.lastAt) < e.refineWait() {
		e.lastMu.Unlock()
		return true
	}
	if ns := e.lastInputNs.Load(); ns > 0 && shouldDeferRefineForInput(now, time.Unix(0, ns), e.lastAt) {
		e.lastMu.Unlock()
		return true
	}
	if session == 0 || e.lastSession != session {
		// 编码器重开过（改尺寸、切屏），旧帧的尺寸可能对不上，等新画面
		e.refineLeft = 0
		e.lastMu.Unlock()
		return false
	}
	curPass := e.refinePass
	gen := e.stillGen
	e.refineLeft--
	e.refinePass++
	e.mac.cfRetain(img)
	e.lastMu.Unlock()
	e.encodeStillFrame(img, session, curPass, gen)
	e.mac.cfRelease(img)
	return true
}

// ptsScale 是编码时间戳的时间基：纳秒。
const ptsScale = 1_000_000_000

// minPTSStep 是相邻两帧时间戳至少差多少：同一时刻交来两帧（refine 补编和新帧挨着）时编码器要严格递增。
const minPTSStep = int64(time.Millisecond)

// nextPTS 是下一帧的时间戳：按真实时间，不比上一帧大时往后挪一步。
func nextPTS(last, now int64) int64 {
	if now <= last {
		return last + minPTSStep
	}
	return now
}

// encode 把一帧运动画面交给编码器，不管 img 的引用计数。
func (e *engine) encode(img, session uintptr) {
	e.encodeFrame(img, session, false)
}

// encodeFrame 在 encodeMu 保护下将一帧交给编码器；still=true 时临时切入静止文字收敛档，
// 运动帧到来时立刻切回低延迟运动档。
func (e *engine) encodeFrame(img, session uintptr, still bool) {
	e.encodeFrameWithPass(img, session, still, -1, 0)
}

func (e *engine) encodeStillFrame(img, session uintptr, pass int, gen uint64) {
	e.encodeFrameWithPass(img, session, true, pass, gen)
}

func (e *engine) encodeFrameWithPass(img, session uintptr, still bool, pass int, gen uint64) {
	e.encodeMu.Lock()
	defer e.encodeMu.Unlock()
	bits := e.currentBitrate()
	if still && pass >= 0 {
		bits = stillRefineBitrate(bits, PictureBitrate(e.width, e.height), pass, CongestionLevel(e.congestionLevel.Load()))
	}
	e.applyEncoderProfile(session, bits, still)
	fps := e.fpsCap.Load()
	if fps == 0 {
		fps = 60
	}
	frameFPS := fps
	if still {
		frameFPS = stillRefineFPS(fps)
	}
	now := time.Now()
	e.lastPTS = nextPTS(e.lastPTS, now.Sub(e.born).Nanoseconds())
	st := &stamp{
		session:   session,
		capture:   now.UnixNano(),
		start:     now,
		number:    atomic.AddUint64(&e.frameNumber, 1),
		pts:       e.lastPTS,
		still:     still,
		stillGen:  gen,
		stillBits: bits,
		stillFPS:  frameFPS,
	}
	wantKey := e.force.CompareAndSwap(true, false)
	wantLTR := e.forceLTR.CompareAndSwap(true, false)
	acked, hasAcked := e.takeAckedLTRTokens(session)
	if wantLTR && !wantKey {
		if hasAcked && e.mac.keyForceLTRRefresh != 0 {
			st.ltrRefresh = true
		} else {
			// 尚无已确认 LTR 时仅在距上次 IDR 满 500ms 才回退强制 IDR，防止开局在途 IDR 期间被 35ms 刷新打成 IDR 风暴
			e.ltrMu.Lock()
			canFallbackIDR := e.lastIDR.IsZero() || now.Sub(e.lastIDR) >= 500*time.Millisecond
			e.ltrMu.Unlock()
			if canFallbackIDR {
				wantKey = true
			}
		}
	}
	if wantKey {
		e.ltrMu.Lock()
		e.lastIDR = now
		e.ltrMu.Unlock()
	}
	e.pendMu.Lock()
	e.pend[st.number] = st
	e.pendMu.Unlock()
	// 码率控制和 DataRateLimits 按时间戳算：按帧号当 60 帧标的话，帧率上限 10 时实际码率只有目标的
	// 1/4 到 3/5（TestEncoderHoldsRateAtLowFPS）。按采到的真实时间标；换编码器、refine 补编都接着这条时间轴
	var flags uint32
	var status int32
	// 时长无效时 DataRateLimits 不生效，第一帧关键帧会远超窗口上限。
	if !wantKey && len(acked) == 0 && !st.ltrRefresh {
		status = e.mac.vtEncode(session, img, cmMake(st.pts, ptsScale), cmMake(1, int32(frameFPS)), 0, uintptr(st.number), &flags)
	} else {
		e.mac.withPool(func() {
			var keys, vals [3]uintptr
			n := 0
			if wantKey && e.mac.keyForce != 0 {
				keys[n] = e.mac.keyForce
				vals[n] = e.mac.cfTrue
				n++
			}
			if len(acked) > 0 && e.mac.keyAckLTRTokens != 0 {
				var nums [2]uintptr
				cnt := min(len(acked), len(nums))
				for i := range cnt {
					nums[i] = uintptr(e.mac.numLong(e.mac.clsNumber, e.mac.sel("numberWithLongLong:"), acked[i]))
				}
				arr := e.mac.arrayCount(e.mac.clsArray, e.mac.sel("arrayWithObjects:count:"), unsafe.Pointer(&nums[0]), cnt)
				keys[n] = e.mac.keyAckLTRTokens
				vals[n] = uintptr(arr)
				n++
			}
			if st.ltrRefresh && e.mac.keyForceLTRRefresh != 0 {
				keys[n] = e.mac.keyForceLTRRefresh
				vals[n] = e.mac.cfTrue
				n++
			}
			var props uintptr
			if n == 1 {
				props = uintptr(e.mac.dictOne(e.mac.clsDict, e.mac.sel("dictionaryWithObject:forKey:"), vals[0], keys[0]))
			} else if n > 1 {
				props = uintptr(e.mac.dictN(e.mac.clsDict, e.mac.sel("dictionaryWithObjects:forKeys:count:"), unsafe.Pointer(&vals[0]), unsafe.Pointer(&keys[0]), n))
			}
			status = e.mac.vtEncode(session, img, cmMake(st.pts, ptsScale), cmMake(1, int32(frameFPS)), props, uintptr(st.number), &flags)
		})
	}
	st.returned.Store(true)
	if status != 0 {
		e.pendMu.Lock()
		delete(e.pend, st.number)
		e.pendMu.Unlock()
		// 编码器刚被换掉（切屏、停止）时交给旧会话的帧会失败，不算编码出错
		if e.isCurrentEncoder(session) {
			e.logf("encode frame: %d", status)
			e.encodeFailed(status)
		}
	}
}

// encodeFailLimit 次编码连着失败就退出，由常驻进程重新拉起子进程、重开编码器（RustDesk 硬件编码连续失败 3 次也是重建）。
const encodeFailLimit = 3

const vtInvalidSessionErr int32 = -12903

func (e *engine) encodeFailed(status int32) {
	// 暂停或息屏恢复后偶发 VideoToolbox 会话失效（-12903）：原地重开编码器，不杀子进程、不毁虚拟屏。
	if status == vtInvalidSessionErr && !e.stopping.Load() && e.encReopen.CompareAndSwap(false, true) {
		go e.reopenEncoderInPlace()
		return
	}
	if e.encodeFails.Add(1) == encodeFailLimit {
		go e.halt(fmt.Errorf("desk: encoding failed %d times in a row (%d)", encodeFailLimit, status))
	}
}

func (e *engine) reopenEncoderInPlace() {
	defer e.encReopen.Store(false)
	e.streamMu.Lock()
	defer e.streamMu.Unlock()
	if e.stopping.Load() || e.width <= 0 || e.height <= 0 {
		return
	}
	e.closeEncoder()
	if err := e.openEncoder(e.codec); err != nil {
		e.logf("reopen encoder after invalid session: %v", err)
		if e.encodeFails.Add(1) >= encodeFailLimit {
			go e.halt(err)
		}
		return
	}
	e.encodeFails.Store(0)
	e.force.Store(true)
	e.logf("reopened encoder in place after kVTInvalidSessionErr")
}

func vtOut(_, source uintptr, status int32, _ uint32, sample uintptr) {
	e := active
	if e == nil {
		return
	}
	e.pendMu.Lock()
	st := e.pend[uint64(source)]
	delete(e.pend, uint64(source))
	e.pendMu.Unlock()
	if st != nil && status != 0 {
		if e.isCurrentEncoder(st.session) {
			e.logf("encoded frame: %d", status)
			e.encodeFailed(status)
		}
	}
	if status != 0 || sample == 0 || st == nil {
		return
	}
	e.encodeFails.Store(0)
	if st.number == 1 {
		e.logf("first frame after %s", time.Since(e.born).Round(time.Millisecond))
	}
	async := st.returned.Load()
	e.note(time.Since(st.start), async)
	payload, key := e.annex(sample)
	isIDR := randomAccess(payload)
	if isIDR {
		key = true
		// 真实 IDR 会清空解码端 DPB，立即作废更早的 LTR 槽位
		e.clearLTRBefore(st.session, st.number)
	} else if st.ltrRefresh {
		// ForceLTRRefresh 编出的是参考已确认 LTR 的 P 帧（非随机接入 IDR），即使 NotSync 未置位也不标成 Keyframe
		key = false
	}
	var isLTR bool
	if token, ok := e.sampleLTRToken(sample); ok {
		isLTR = true
		e.recordLTR(st.session, st.number, token)
	}
	recovery := st.ltrRefresh && !isIDR
	if e.mov != nil {
		e.mov.append(e.mac, sample, st.pts)
	}
	if len(payload) == 0 {
		return
	}
	if st.still && st.stillGen != 0 {
		converged := isStillFrameConverged(len(payload), st.stillBits, st.stillFPS)
		e.lastMu.Lock()
		if e.stillGen == st.stillGen {
			if converged {
				e.stillTinyStreak++
				if e.stillTinyStreak >= stillTinyStopStreak {
					e.refineLeft = 0
				}
			} else {
				e.stillTinyStreak = 0
			}
		}
		e.lastMu.Unlock()
	}
	e.write(Frame{Kind: KindVideo, Keyframe: key, LTR: isLTR, Recovery: recovery, Number: st.number, CaptureUnixNano: st.capture, Payload: payload})
	if e.got != nil {
		select {
		case e.got <- Frame{Kind: KindVideo, Keyframe: key, LTR: isLTR, Recovery: recovery, Payload: payload}:
		default:
		}
	}
}

func (e *engine) annex(sample uintptr) ([]byte, bool) {
	key := e.syncSample(sample)
	format := e.mac.sampleFormat(sample)
	var sets []byte
	if key {
		sets = e.parameterSets(format)
	}
	data := e.mac.sampleData(sample)
	if data == 0 {
		return sets, key
	}
	n := e.mac.blockLength(data)
	if n == 0 {
		return sets, key
	}
	raw := make([]byte, n)
	if e.mac.blockCopy(data, 0, n, unsafe.Pointer(&raw[0])) != 0 {
		return sets, key
	}
	nal := e.nalLen
	if nal <= 0 {
		nal = 4
	}
	out := make([]byte, 0, len(sets)+len(raw)+16)
	out = append(out, sets...)
	for i := 0; i+nal <= len(raw); {
		ln := 0
		for k := range nal {
			ln = ln<<8 | int(raw[i+k])
		}
		i += nal
		if ln <= 0 || i+ln > len(raw) {
			break
		}
		out = append(out, 0, 0, 0, 1)
		out = append(out, raw[i:i+ln]...)
		i += ln
	}
	return out, key
}

func (e *engine) syncSample(sample uintptr) bool {
	arr := e.mac.sampleAttach(sample, 0)
	if arr == 0 || e.mac.arrayCountCF(arr) == 0 {
		return true
	}
	dict := e.mac.arrayGet(arr, 0)
	v := e.mac.dictGet(dict, e.mac.keyNotSync)
	return v == 0 || v == e.mac.cfFalse
}

func (e *engine) parameterSets(format uintptr) []byte {
	if format == 0 {
		return nil
	}
	fn := e.mac.hevcSet
	if e.codec == CodecH264 {
		fn = e.mac.h264Set
	}
	var count uintptr
	var nal int32
	if fn(format, 0, nil, nil, &count, &nal) != 0 || count == 0 {
		return nil
	}
	if nal == 3 || nal == 4 {
		e.nalLen = int(nal)
	}
	var buf []byte
	for i := range count {
		var p unsafe.Pointer
		var sz uintptr
		if fn(format, i, &p, &sz, nil, nil) != 0 || p == nil || sz == 0 {
			break
		}
		buf = append(buf, 0, 0, 0, 1)
		buf = append(buf, unsafe.Slice((*byte)(p), sz)...)
	}
	return buf
}

func (e *engine) writeConfig() {
	pw, ph := e.mac.displayPixels(e.displayID)
	if w := e.watching(); w.ID != 0 {
		pw, ph = w.pw, w.ph
	}
	fw, fh := e.fit(pw, ph, true)
	e.fullW, e.fullH = fw, fh
	e.write(Frame{
		Kind: KindConfig, CaptureUnixNano: time.Now().UnixNano(),
		Payload: MarshalConfig(Config{Codec: e.codec, Width: e.width, Height: e.height, FullWidth: fw, FullHeight: fh}),
	})
}

func (e *engine) fit(w, h int, full bool) (int, int) {
	v := e.activePicture
	scale := uint32(v)
	if full {
		scale = 1
	}
	return FitResolution(w, h, e.opt.LongEdge, uint32(v>>32), scale)
}

// setPicture 在控制循环里按到达顺序记最新选择，重建协程只读它，旧协程不会覆盖新选择。
func (e *engine) setPicture(resolution, scale uint32) {
	v := pictureSetting(resolution, scale)
	if e.picture.Swap(v) == v {
		return
	}
	e.rebuildPicture()
}

func (e *engine) setScale(scale uint32) {
	if scale == 0 || scale > 4 {
		return
	}
	v := e.picture.Load()
	e.setPicture(uint32(v>>32), scale)
}

func (e *engine) rebuildPicture() {
	go func() {
		if err := e.rebuildWatching(func() error { return e.rebuildDisplay(0) }, e.writeDisplays, false); err != nil {
			e.halt(err)
		}
	}()
}

// writeChangedConfig 补报同输出、不同基准的切换，不必重开编码器。
func (e *engine) writeChangedConfig(pw, ph int) {
	fw, fh := e.fit(pw, ph, true)
	if fw != e.fullW || fh != e.fullH {
		e.writeConfig()
	}
}

func (e *engine) write(f Frame) {
	e.writeMu.Lock()
	err := WriteFrame(e.out, f)
	e.writeMu.Unlock()
	if err != nil {
		// 配置帧在采集锁内写出，退出清理也要拿这把锁。
		go e.halt(nil)
	}
}

func (e *engine) note(d time.Duration, async bool) {
	e.statMu.Lock()
	e.samples = append(e.samples, d)
	e.fps++
	if async {
		e.asyncN++
	}
	e.statMu.Unlock()
}

func (e *engine) ticker() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var elapsed int
	for {
		select {
		case <-e.stop:
			return
		case <-t.C:
			elapsed++
			if !e.opt.Quiet {
				e.logStats(false)
			}
			e.write(Frame{Kind: KindHeartbeat, CaptureUnixNano: time.Now().UnixNano()})
			if e.watching().ID != 0 && e.checking.CompareAndSwap(false, true) {
				go func() {
					defer e.checking.Store(false)
					e.checkWindow()
				}()
			}
			if e.axWait && e.axGranted() {
				e.axWait = false
				e.logf("accessibility allowed")
				e.report(StatusAccessibility)
			}
			if e.opt.Probe {
				switch elapsed {
				case 2:
					e.setProbe("no-lowlat", false, true, false)
				case 4:
					e.setProbe("hw-lowlat-poweroff", true, true, true)
				case 6:
					e.halt(nil)
				}
				continue
			}
			if !e.opt.Bench {
				continue
			}
			if elapsed == int(benchWindow/time.Second) {
				e.switchCodec(CodecH264)
			}
			if elapsed == 2*int(benchWindow/time.Second) {
				e.halt(nil)
			}
		}
	}
}

func (e *engine) setProbe(name string, low, hw, powerOff bool) {
	e.logStats(true)
	e.statMu.Lock()
	e.samples = nil
	e.asyncN = 0
	e.fps = 0
	e.statMu.Unlock()
	e.phase = name
	e.wantLow, e.wantHW, e.wantPowerOff = low, hw, powerOff
	e.closeEncoder()
	if err := e.openEncoder(e.codec); err != nil {
		e.halt(err)
		return
	}
	e.force.Store(true)
	e.logf("probe %s lowlat=%v require-hw=%v poweroff=%v", name, low, hw, powerOff)
}

func (e *engine) phaseLabel() string {
	if e.phase != "" {
		return e.phase
	}
	return codecName(e.codec)
}

func (e *engine) switchCodec(codec byte) {
	e.logStats(true)
	e.statMu.Lock()
	e.samples = nil
	e.statMu.Unlock()
	e.closeEncoder()
	if err := e.openEncoder(codec); err != nil {
		e.halt(err)
		return
	}
	e.writeConfig()
}

func (e *engine) logStats(final bool) {
	e.statMu.Lock()
	samples := append([]time.Duration(nil), e.samples...)
	fps := e.fps
	e.fps = 0
	async := 0
	if len(samples) > 0 {
		async = e.asyncN * 100 / len(samples)
	}
	e.statMu.Unlock()
	if len(samples) == 0 {
		e.logf("%s waiting for frames", e.phaseLabel())
		return
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	tag := "rolling"
	if final {
		tag = "done"
	}
	e.logf("%s %s low-latency=%v async=%d%% n=%d fps=%d p50=%s p95=%s", e.phaseLabel(), tag, e.wantLow, async, len(samples), fps, samples[len(samples)*50/100], samples[min(len(samples)*95/100, len(samples)-1)])
}

// mediaDuration 读 url 处媒体文件的时长。
func (m *macAPI) mediaDuration(url objc.ID) cmTime {
	asset := m.urlAsset(objc.ID(objc.GetClass("AVURLAsset")), m.sel("assetWithURL:"), url)
	// CMTime 有 24 字节：x86_64 上要走 objc_msgSend_stret，objc.Send 按架构选
	return objc.Send[cmTime](asset, m.sel("duration"))
}

func (e *engine) summary() {
	e.logStats(true)
	if e.mov == nil {
		return
	}
	d := e.mac.mediaDuration(e.mov.url)
	if d.Timescale > 0 {
		e.logf("mov %s duration %.2fs", e.mov.path, float64(d.Value)/float64(d.Timescale))
	}
}

func (e *engine) control() {
	for {
		c, err := ReadControl(e.opt.Control)
		if err != nil {
			e.halt(nil)
			return
		}
		switch c.Kind {
		case CtrlKeyframe:
			e.force.Store(true)
			if !e.paused.Load() {
				go e.kickKeyframe()
			}
		case CtrlPause:
			e.setPaused(c.Paused)
		case CtrlReleaseInput:
			e.releaseInput()
		case CtrlAckFrame:
			e.ackLTRFrame(c.Frame)
		case CtrlLTRRefresh:
			e.forceLTR.Store(true)
		case CtrlBitrate:
			e.bitrate.Store(c.Bitrate)
			e.bitrateSet.Store(true)
		case CtrlInput:
			e.applyInput(c.Events)
		case CtrlDisplay:
			// 重开采集要等 ScreenCaptureKit 回调，不挡后面的输入
			e.selectTarget(false, c.Display)
		case CtrlFPS:
			go e.setFPS(c.FPS)
		case CtrlScale:
			e.setScale(c.Scale)
		case CtrlResolution:
			e.setPicture(c.Resolution, c.Scale)
		case CtrlWindows:
			go e.writeWindows()
		case CtrlWindow:
			e.selectTarget(true, c.Window)
		case CtrlExcludeWindows:
			e.setExcludedWindows(c.Windows)
		case CtrlVirtualDisplay:
			if c.VirtualDisplay != nil {
				e.queueVirtualDisplay(*c.VirtualDisplay)
			}
		case CtrlMoveActiveWindow:
			wid := c.Window
			go e.performMoveActiveWindow(wid)
		case CtrlMatchMode:
			if c.MatchMode != nil {
				req := *c.MatchMode
				go func() {
					if err := e.matchDisplayMode(req); err != nil {
						e.logf("match mode: %v", err)
					}
				}()
			}
		case CtrlRestoreMode:
			if c.RestoreMode != nil {
				req := *c.RestoreMode
				go func() {
					if err := e.restoreDisplayModes(req); err != nil {
						e.logf("restore mode: %v", err)
						return
					}
					_ = e.rebuildDisplay(0)
					e.writeDisplays()
				}()
			}
		case CtrlCongestion:
			e.congestionLevel.Store(uint32(c.Congestion))
		case CtrlDropFiles:
			if c.Drop != nil {
				req := *c.Drop
				go e.performFileDrop(req)
			}
		}
	}
}

func (e *engine) halt(err error) {
	if !e.stopping.CompareAndSwap(false, true) {
		return
	}
	e.halted(err)
}

// haltIfCurrent 是 stream 报了停止：在 streamMu 里核对它还是现在的流再停。入口核对之后可能刚换了流，
// 旧流迟到的停止不能把新流结束掉；stopping 在同一个临界区里置上，之后的换屏、换窗口见到就不再开新流。
func (e *engine) haltIfCurrent(stream objc.ID, err error) {
	e.streamMu.Lock()
	if e.stream != stream || !e.stopping.CompareAndSwap(false, true) {
		e.streamMu.Unlock()
		return
	}
	e.streamMu.Unlock()
	e.halted(err)
}

// halted 是 halt 置上 stopping 之后的部分。
func (e *engine) halted(err error) {
	e.releaseInput()
	e.cleanupVirtualAndModes()
	e.err = err
	if err != nil {
		e.logf("%s", err.Error())
	}
	e.streamMu.Lock()
	e.stopStream()
	e.streamMu.Unlock()
	e.closeEncoder()
	if enc := e.audioEnc.Swap(nil); enc != nil {
		enc.Close()
	}
	if e.mov != nil {
		e.mov.finish(e.mac)
	}
	close(e.stop)
	e.mac.stopLoop(e.mac.mainLoop())
}

func (e *engine) openMovie() error {
	if e.opt.Mov == "" {
		return nil
	}
	_ = os.Remove(e.opt.Mov)
	m := e.mac
	url := m.fileURL(m.clsURL, m.sel("fileURLWithPath:"), m.string(e.opt.Mov))
	var nserr objc.ID
	writer := m.initWriter(m.alloc(m.clsWriter, m.sel("alloc")), m.sel("initWithURL:fileType:error:"), url, m.string("com.apple.quicktime-movie"), &nserr)
	if writer == 0 {
		msg := "could not create a movie"
		if nserr != 0 {
			msg = m.goString(m.init(nserr, m.sel("localizedDescription")))
		}
		return fmt.Errorf("desk: %s", msg)
	}
	e.mov = &movie{writer: writer, url: m.retain(url, m.sel("retain")), path: e.opt.Mov}
	return nil
}

// append 写进一个样本；pts 是它的编码时间戳，第一帧从它开始计时。
func (mv *movie) append(m *macAPI, sample uintptr, pts int64) {
	if mv.input == 0 {
		format := m.sampleFormat(sample)
		input := m.writerInput(m.clsInput, m.sel("assetWriterInputWithMediaType:outputSettings:sourceFormatHint:"), m.string("vide"), 0, format)
		if input == 0 {
			return
		}
		input = m.retain(input, m.sel("retain"))
		m.setBool(input, m.sel("setExpectsMediaDataInRealTime:"), 1)
		m.addInput(mv.writer, m.sel("addInput:"), input)
		if !m.startWriting(mv.writer, m.sel("startWriting")) {
			return
		}
		m.startSession(mv.writer, m.sel("startSessionAtSourceTime:"), cmMake(pts, ptsScale))
		mv.input = input
	}
	if !m.appendSample(mv.input, m.sel("appendSampleBuffer:"), sample) {
		return
	}
}

func (mv *movie) finish(m *macAPI) {
	if mv.input == 0 {
		return
	}
	m.markFinished(mv.input, m.sel("markAsFinished"))
	done := make(chan struct{})
	block := objc.NewBlock(func(objc.Block) { close(done) })
	m.finishWriting(mv.writer, m.sel("finishWritingWithCompletionHandler:"), uintptr(block))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

// drainCallback 是给 dispatch_sync_f 的空函数，只建一次（purego 的回调个数有上限）
var drainCallback = sync.OnceValue(func() uintptr {
	return purego.NewCallback(func(uintptr) {})
})

var (
	delegateClass   objc.ID
	vtCallback      uintptr
	displayCallback uintptr
	delegateOnce    sync.Once
)

func registerDelegate(m *macAPI) error {
	var err error
	delegateOnce.Do(func() {
		vtCallback = purego.NewCallback(vtOut)
		displayCallback = purego.NewCallback(displayReconfigured)
		var ps []*objc.Protocol
		for _, name := range []string{"SCStreamOutput", "SCStreamDelegate"} {
			if p := objc.GetProtocol(name); p != nil {
				ps = append(ps, p)
			}
		}
		cls, regErr := objc.RegisterClass("PosseDeskOutput", objc.GetClass("NSObject"), ps, nil, []objc.MethodDef{
			{Cmd: m.sel("stream:didOutputSampleBuffer:ofType:"), Fn: streamDidOutput},
			{Cmd: m.sel("stream:didStopWithError:"), Fn: streamDidStop},
			{Cmd: m.sel("screenLocked:"), Fn: screenLocked},
			{Cmd: m.sel("screenUnlocked:"), Fn: screenUnlocked},
		})
		if regErr != nil {
			err = fmt.Errorf("desk: %w", regErr)
			return
		}
		delegateClass = objc.ID(cls)
	})
	return err
}

func (e *engine) selfTest() error {
	if err := registerDelegate(e.mac); err != nil {
		return err
	}
	e.got = make(chan Frame, 4)
	e.width, e.height = 64, 64
	for _, codec := range []byte{CodecHEVC, CodecH264} {
		if err := e.openEncoder(codec); err != nil {
			return err
		}
		buf, err := solid420(64, 64)
		if err != nil {
			return err
		}
		e.force.Store(true)
		st := &stamp{capture: time.Now().UnixNano(), start: time.Now(), number: 1}
		e.pendMu.Lock()
		e.pend[st.number] = st
		e.pendMu.Unlock()
		var flags uint32
		status := e.mac.vtEncode(e.enc, buf, cmMake(1, 60), cmMake(1, 60), e.forceDict, uintptr(st.number), &flags)
		if status != 0 {
			e.mac.cfRelease(buf)
			return fmt.Errorf("desk: selftest encode %s: %d", codecName(codec), status)
		}
		e.mac.vtComplete(e.enc, cmTime{})
		select {
		case f := <-e.got:
			e.logf("selftest %s low-latency=%v bytes=%d key=%v %s", codecName(codec), e.lowLatency, len(f.Payload), f.Keyframe, time.Since(st.start))
			if len(f.Payload) < 5 || f.Payload[0] != 0 || f.Payload[1] != 0 || f.Payload[2] != 0 || f.Payload[3] != 1 {
				e.mac.cfRelease(buf)
				return fmt.Errorf("desk: selftest %s is not Annex B", codecName(codec))
			}
		case <-time.After(3 * time.Second):
			e.mac.cfRelease(buf)
			return fmt.Errorf("desk: selftest %s produced no frame", codecName(codec))
		}
		e.mac.vtInvalidate(e.enc)
		e.mac.cfRelease(e.enc)
		e.enc = 0
		e.mac.cfRelease(buf)
	}
	return nil
}

func solid420(w, h int) (uintptr, error) {
	cv, err := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return 0, err
	}
	create := mustFn[func(uintptr, uintptr, uintptr, uint32, uintptr, *uintptr) int32](cv, "CVPixelBufferCreate")
	lock := mustFn[func(uintptr, uintptr) int32](cv, "CVPixelBufferLockBaseAddress")
	unlock := mustFn[func(uintptr, uintptr) int32](cv, "CVPixelBufferUnlockBaseAddress")
	plane := mustFn[func(uintptr, uintptr) unsafe.Pointer](cv, "CVPixelBufferGetBaseAddressOfPlane")
	stride := mustFn[func(uintptr, uintptr) uintptr](cv, "CVPixelBufferGetBytesPerRowOfPlane")
	var buf uintptr
	if rc := create(0, uintptr(w), uintptr(h), pixel420v, 0, &buf); rc != 0 || buf == 0 {
		return 0, fmt.Errorf("desk: pixel buffer %d", rc)
	}
	lock(buf, 0)
	fill(plane(buf, 0), int(stride(buf, 0)), h, w, 140)
	fill(plane(buf, 1), int(stride(buf, 1)), h/2, w, 128)
	unlock(buf, 0)
	return buf, nil
}

func fill(base unsafe.Pointer, stride, rows, cols int, value byte) {
	if base == nil {
		return
	}
	for row := range rows {
		line := unsafe.Slice((*byte)(unsafe.Add(base, row*stride)), cols)
		for i := range line {
			line[i] = value
		}
	}
}

func (e *engine) watchScreen() bool {
	obs := e.mac.init(e.mac.alloc(delegateClass, e.mac.sel("alloc")), e.mac.sel("init"))
	center := e.mac.init(objc.ID(objc.GetClass("NSDistributedNotificationCenter")), e.mac.sel("defaultCenter"))
	add := e.mac.sel("addObserver:selector:name:object:")
	e.mac.addObserver(center, add, uintptr(obs), uintptr(e.mac.sel("screenLocked:")), uintptr(e.mac.string("com.apple.screenIsLocked")), 0)
	e.mac.addObserver(center, add, uintptr(obs), uintptr(e.mac.sel("screenUnlocked:")), uintptr(e.mac.string("com.apple.screenIsUnlocked")), 0)
	e.observer = obs
	// 先订通知再查：这里在主线程上，通知要等返回后才投递，查完就解锁也不会漏。
	// 没锁也报：上一个子进程可能死在解锁那一刻、没报解锁，手机要靠这一报离开锁屏（重复的由父进程滤掉）
	if e.mac.screenLocked() {
		e.locked.Store(true)
		e.report(StatusLocked)
		e.logf("screen is locked")
		go e.wakeLocked()
	} else {
		e.report(StatusUnlocked)
	}
	if rc := e.mac.registerDisplay(displayCallback, 0); rc != 0 {
		e.logf("display reconfiguration callback: %d", rc)
	}
	return true
}

func (e *engine) report(code byte) {
	e.write(Frame{Kind: KindStatus, CaptureUnixNano: time.Now().UnixNano(), Payload: []byte{code}})
}

func (e *engine) onLocked() {
	if e.stopping.Load() || !e.locked.CompareAndSwap(false, true) {
		return
	}
	e.report(StatusLocked)
	e.logf("screen locked")
	go func() {
		e.streamMu.Lock()
		var err error
		// 锁了马上又解开时解锁的回调可能先跑完，这时不用离开窗口
		w := e.watching()
		left := w.ID != 0 && e.locked.Load() && !e.stopping.Load() && e.stream != 0
		if left {
			e.lockWin = w.ID
			e.logf("leaving window %d while locked", w.ID)
			err = e.displayLocked(e.mac.mainDisplay(), true)
		}
		e.streamMu.Unlock()
		if err != nil {
			e.halt(err)
			return
		}
		if left {
			e.writeDisplays()
		}
	}()
}

func (e *engine) onUnlocked() {
	if e.stopping.Load() || !e.locked.CompareAndSwap(true, false) {
		return
	}
	e.report(StatusUnlocked)
	e.logf("screen unlocked")
	go func() {
		e.streamMu.Lock()
		id := e.lockWin
		e.lockWin = 0
		var err error
		if id != 0 && !e.locked.Load() && !e.stopping.Load() && e.stream != 0 {
			err = e.rebuildWindowLocked(id, true)
		}
		e.streamMu.Unlock()
		if err != nil {
			e.halt(err)
			return
		}
		if id != 0 {
			e.writeDisplays()
		} else if !e.locked.Load() && !e.stopping.Load() && len(e.excludedWindowIDs()) > 0 {
			// 锁屏期间 SCShareableContent 可能尚未列出预垫遮罩窗；系统解锁后整屏模式主动补刷排除过滤器。
			e.scheduleFilterRefresh()
		}
	}()
}

// onDisplaysChanged 是拔插屏、改分辨率、改排布：正在看的屏还在就留在它上面，不在了回主屏。
func (e *engine) onDisplaysChanged() {
	if err := e.rebuildDisplay(0); err != nil {
		e.halt(err)
		return
	}
	e.writeDisplays()
}

// writeDisplays 把所有的屏、正在看的那块和只看的窗口报给父进程。
func (e *engine) writeDisplays() {
	var list []Display
	e.mac.withPool(func() {
		list = e.annotateDisplayMeta(e.displayList())
	})
	e.streamMu.Lock()
	defer e.streamMu.Unlock()
	b, err := json.Marshal(e.displaysLocked(list))
	if err != nil {
		return
	}
	e.write(Frame{Kind: KindDisplays, CaptureUnixNano: time.Now().UnixNano(), Payload: b})
}

func (e *engine) displaysLocked(list []Display) Displays {
	ds := Displays{Current: e.shown.Load(), List: list, Gone: e.gone.Swap(false), RestoreWindow: e.lockWin}
	if w := e.watching(); w.ID != 0 {
		ds.Window = &w.Window
	}
	return ds
}

// rebuildDisplay 换到 want 这块屏重新采，want 为 0 是留在现在看的画面上（只看窗口时按窗口现在的大小重开）。
// 要换的屏不在了：手机点选的（want 不为 0）不动，正在看的没了回主屏。屏和分辨率都没变时什么也不做。
func (e *engine) rebuildDisplay(want uint32) error {
	e.streamMu.Lock()
	defer e.streamMu.Unlock()
	return e.rebuildDisplayLocked(want)
}

func (e *engine) rebuildDisplayLocked(want uint32) error {
	e.activePicture = e.picture.Load()
	if e.stopping.Load() || e.stream == 0 {
		return nil
	}
	if want != 0 {
		// 锁屏期间手机自己选了屏，解锁后不再换回原来的窗口
		e.lockWin = 0
	}
	if w := e.watching(); want == 0 && w.ID != 0 {
		return e.rebuildWindowLocked(w.ID, false)
	}
	return e.displayLocked(want, false)
}

// displayLocked 是 rebuildDisplay 换整块屏的部分，force 是看的屏和尺寸没变也重开。只看窗口时总是重开。
// 要拿着 streamMu。
func (e *engine) displayLocked(want uint32, force bool) error {
	online := e.mac.displayIDs()
	id := want
	if id == 0 {
		id = e.displayID
	}
	if !slices.Contains(online, id) {
		if want != 0 && !force {
			e.logf("display %d is gone, staying on %d", want, e.displayID)
			return nil
		}
		id = e.mac.mainDisplay()
	}
	pw, ph := e.mac.displayPixels(id)
	tw, th := e.fit(pw, ph, false)
	windowed := e.watching().ID != 0
	if !force && !windowed && id == e.displayID && tw == e.width && th == e.height {
		e.writeChangedConfig(pw, ph)
		return nil
	}
	// 虚拟屏原地重配快路径：当前已在采集同一块 CGVirtualDisplay，仅分辨率/方向变化时直接
	// updateConfiguration 更新抓帧尺寸并重开编码器，跳过约 1.5s 的 SCShareableContent 全量枚举。
	inPlaceFallback := false
	if !force && !windowed && e.stream != 0 && id == e.displayID && id != 0 && id == e.vmonID.Load() {
		ok, err := e.reconfigureVirtualInPlaceLocked(id, tw, th)
		if ok {
			return err
		}
		inPlaceFallback = true
	}
	e.logf("display %d %dx%d -> %d %dx%d", e.displayID, e.width, e.height, id, tw, th)
	display, content, err := e.fetchDisplay(id)
	if err != nil {
		if want != 0 && !force && !inPlaceFallback {
			// 旧的采集还没停，接着看现在的画面
			e.logf("switch to display %d: %v", id, err)
			return nil
		}
		return err
	}
	defer e.mac.release(display, e.mac.sel("release"))
	if content != 0 {
		defer e.mac.release(content, e.mac.sel("release"))
	}
	e.stopStream()
	if err := e.resizeLocked(tw, th); err != nil {
		return err
	}
	e.setWatched(watched{})
	e.displayID = id
	e.shown.Store(id)
	e.writeConfig()
	e.force.Store(true)
	filter, missed := e.buildDisplayFilter(display, content)
	err = e.openStream(filter)
	if err == nil && missed {
		e.scheduleFilterRefresh()
	}
	return err
}

// resizeLocked 在输出尺寸变了时按新尺寸重开编码器。采集要先停。
func (e *engine) resizeLocked(tw, th int) error {
	if tw == e.width && th == e.height {
		return nil
	}
	e.width, e.height = tw, th
	e.closeEncoder()
	return e.openEncoder(e.codec)
}

// queueVirtualDisplay 合并连续的虚拟屏旋转/拖拽缩放指令，串行应用最新目标，避免多协程竞争。
func (e *engine) queueVirtualDisplay(spec VirtualDisplaySpec) {
	e.vdispQueueMu.Lock()
	cp := spec
	e.vdispPending = &cp
	if e.vdispRunning {
		e.vdispQueueMu.Unlock()
		return
	}
	e.vdispRunning = true
	e.vdispQueueMu.Unlock()
	go func() {
		for {
			e.vdispQueueMu.Lock()
			next := e.vdispPending
			e.vdispPending = nil
			if next == nil || e.stopping.Load() {
				e.vdispRunning = false
				e.vdispQueueMu.Unlock()
				return
			}
			e.vdispQueueMu.Unlock()

			prevVID := e.vmonID.Load()
			if err := e.setVirtualDisplay(*next); err != nil {
				e.logf("virtual display: %v", err)
				continue
			}
			if next.Width == 0 && next.Height == 0 {
				if prevVID != 0 && e.shown.Load() == prevVID {
					var mainID uint32
					e.mac.withPool(func() { mainID = e.mac.mainDisplay() })
					if mainID != 0 {
						e.selectTarget(false, mainID)
					}
				}
				e.writeDisplays()
				continue
			}
			if vid := e.vmonID.Load(); vid != 0 {
				e.selectTarget(false, vid)
			}
			e.writeDisplays()
		}
	}()
}

// reconfigureVirtualInPlaceLocked 原地更新虚拟屏的 SCStream 输出尺寸并重开编码器，
// 跳过 SCShareableContent 全量枚举。返回 ok=false 时调用方回退至完整 displayLocked 重建。
func (e *engine) reconfigureVirtualInPlaceLocked(id uint32, tw, th int) (bool, error) {
	if e.stream == 0 || e.stopping.Load() {
		return false, nil
	}
	started := time.Now()
	prevW, prevH := e.width, e.height
	stream := e.stream
	// 先暂停接受样本，保证旧尺寸帧不会在切编码器窗口进入新会话
	e.live.Store(0)
	if err := e.resizeLocked(tw, th); err != nil {
		e.live.Store(uintptr(stream))
		return true, err
	}
	done := make(chan string, 1)
	block := objc.NewBlock(func(_ objc.Block, err objc.ID) {
		msg := ""
		if err != 0 {
			msg = e.mac.goString(e.mac.init(err, e.mac.sel("localizedDescription")))
		}
		done <- msg
	})
	e.mac.withPool(func() {
		cfg := e.streamConfig()
		e.mac.updateConfig(stream, e.mac.sel("updateConfiguration:completionHandler:"), cfg, uintptr(block))
		e.mac.release(cfg, e.mac.sel("release"))
	})
	select {
	case msg := <-done:
		block.Release()
		if msg != "" {
			e.logf("virtual display %d in-place update failed (%s), falling back to full rebuild", id, msg)
			// 直接保留新开的 (tw, th) 编码器由外层完整重建复用，不再无谓重建旧尺寸编码器
			return false, nil
		}
	case <-time.After(2 * time.Second):
		e.logf("virtual display %d in-place update timed out, falling back to full rebuild", id)
		// 后台等待迟到的 ScreenCaptureKit 回调再释放 block，防止耗尽 purego callback 槽位
		go func(b objc.Block, c <-chan string) {
			<-c
			b.Release()
		}(block, done)
		return false, nil
	}
	e.shown.Store(id)
	e.writeConfig()
	e.force.Store(true)
	e.live.Store(uintptr(stream))
	e.logf("virtual display %d reconfigured in-place %dx%d -> %dx%d (%s)", id, prevW, prevH, tw, th, time.Since(started).Round(time.Millisecond))
	return true, nil
}

func (e *engine) fetchDisplay(id uint32) (objc.ID, objc.ID, error) {
	return e.fetchShareable(fmt.Sprintf("display %d", id), func(content objc.ID) objc.ID {
		displays := e.mac.init(content, e.mac.sel("displays"))
		for i := range e.mac.count(displays, e.mac.sel("count")) {
			d := e.mac.at(displays, e.mac.sel("objectAtIndex:"), i)
			if uint32(e.mac.integer(d, e.mac.sel("displayID"))) == id {
				return d
			}
		}
		return 0
	})
}

// fetchShareable 取一次分享内容，用 pick 从里面挑出要采的屏或窗口。返回的两个对象都已 retain，用完要 release。
func (e *engine) fetchShareable(what string, pick func(content objc.ID) objc.ID) (objc.ID, objc.ID, error) {
	type result struct {
		found   objc.ID
		content objc.ID
		err     error
	}
	ch := make(chan result, 1)
	var timedOut atomic.Bool
	block := objc.NewBlock(func(_ objc.Block, content, nserr objc.ID) {
		if timedOut.Load() {
			ch <- result{}
			return
		}
		if content == 0 {
			msg := "no shareable content"
			if nserr != 0 {
				msg = e.mac.goString(e.mac.init(nserr, e.mac.sel("localizedDescription")))
			}
			ch <- result{err: fmt.Errorf("%s", msg)}
			return
		}
		found := pick(content)
		if found == 0 {
			ch <- result{err: fmt.Errorf("%s is gone", what)}
			return
		}
		ch <- result{found: e.mac.retain(found, e.mac.sel("retain")), content: e.mac.retain(content, e.mac.sel("retain"))}
	})
	e.mac.getContent(e.mac.clsShareable, e.mac.sel("getShareableContentWithCompletionHandler:"), uintptr(block))
	select {
	case r := <-ch:
		block.Release()
		return r.found, r.content, r.err
	case <-time.After(3 * time.Second):
		timedOut.Store(true)
		go func(b objc.Block, c <-chan result) {
			r := <-c
			b.Release()
			if r.found != 0 || r.content != 0 {
				e.mac.withPool(func() {
					if r.found != 0 {
						e.mac.release(r.found, e.mac.sel("release"))
					}
					if r.content != 0 {
						e.mac.release(r.content, e.mac.sel("release"))
					}
				})
			}
		}(block, ch)
		return 0, 0, fmt.Errorf("shareable content timed out")
	}
}

// excludedApplications 从这次分享内容里按 bundle id 找出要排除的 App。
func (e *engine) excludedApplications(content objc.ID) objc.ID {
	m := e.mac
	empty := m.emptyArray(m.clsArray, m.sel("array"))
	if content == 0 {
		for _, id := range e.opt.Exclude {
			e.logf("exclude app %s is not running", id)
		}
		return empty
	}
	list := m.init(content, m.sel("applications"))
	n := m.count(list, m.sel("count"))
	ids := make([]string, n)
	objs := make([]objc.ID, n)
	for i := range n {
		app := m.at(list, m.sel("objectAtIndex:"), i)
		objs[i] = app
		ids[i] = m.goString(m.init(app, m.sel("bundleIdentifier")))
	}
	hit, missing := pickExcluded(ids, e.opt.Exclude)
	for _, id := range missing {
		e.logf("exclude app %s is not running", id)
	}
	if len(hit) == 0 {
		return empty
	}
	ptrs := make([]uintptr, len(hit))
	var names []string
	seen := map[string]bool{}
	for i, idx := range hit {
		ptrs[i] = uintptr(objs[idx])
		if id := ids[idx]; !seen[id] {
			seen[id] = true
			names = append(names, id)
		}
	}
	e.logf("excluding %s", strings.Join(names, ", "))
	return m.arrayCount(m.clsArray, m.sel("arrayWithObjects:count:"), unsafe.Pointer(&ptrs[0]), len(ptrs))
}

// excludedWindows 从分享内容里挑出所有需要排除的 SCWindow（指定 CGWindowID 与被排除 App 的全部窗口），
// 同时返回本次实际命中的指定窗口 ID 数量。
func (e *engine) excludedWindows(content objc.ID, wantWindows []uint32) (objc.ID, int) {
	m := e.mac
	empty := m.emptyArray(m.clsArray, m.sel("array"))
	if content == 0 {
		return empty, 0
	}
	list := m.init(content, m.sel("windows"))
	n := m.count(list, m.sel("count"))
	winIDs := make([]uint32, n)
	bundles := make([]string, n)
	objs := make([]objc.ID, n)
	for i := range n {
		w := m.at(list, m.sel("objectAtIndex:"), i)
		objs[i] = w
		winIDs[i] = uint32(m.integer(w, m.sel("windowID")))
		if app := m.init(w, m.sel("owningApplication")); app != 0 {
			bundles[i] = m.goString(m.init(app, m.sel("bundleIdentifier")))
		}
	}
	hit, missing := pickExcludedWindows(winIDs, bundles, wantWindows, e.opt.Exclude)
	for _, id := range missing {
		e.logf("exclude app %s is not running", id)
	}
	matchedWant := 0
	if len(wantWindows) > 0 {
		seen := make(map[uint32]struct{}, len(wantWindows))
		for _, idx := range hit {
			if slices.Contains(wantWindows, winIDs[idx]) {
				seen[winIDs[idx]] = struct{}{}
			}
		}
		matchedWant = len(seen)
	}
	if len(hit) == 0 {
		return empty, matchedWant
	}
	ptrs := make([]uintptr, len(hit))
	for i, idx := range hit {
		ptrs[i] = uintptr(objs[idx])
	}
	e.logf("excluding %d windows (ids=%v, matched=%d/%d)", len(hit), wantWindows, matchedWant, len(wantWindows))
	return m.arrayCount(m.clsArray, m.sel("arrayWithObjects:count:"), unsafe.Pointer(&ptrs[0]), len(ptrs)), matchedWant
}

func (e *engine) stopStream() {
	stream := e.stream
	if stream == 0 {
		return
	}
	e.stream = 0
	e.live.Store(0)
	e.dropping.Store(true)
	defer e.dropping.Store(false)
	parts := e.parts
	e.parts = streamParts{}
	done := make(chan struct{})
	// 回调带着 NSError 是没停成（SCStream.h）：流可能还在往队列里交样本。按有没有错误对象判断，描述只用来记日志（可能是空的）
	failed, stopErr := false, ""
	block := objc.NewBlock(func(_ objc.Block, err objc.ID) {
		if err != 0 {
			failed = true
			stopErr = e.mac.goString(e.mac.init(err, e.mac.sel("localizedDescription")))
		}
		close(done)
	})
	e.mac.stopCapture(stream, e.mac.sel("stopCaptureWithCompletionHandler:"), uintptr(block))
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		// 回调和样本还可能来：block 和流用着的东西都不能放，留着
		e.logf("stop capture timed out")
		e.mac.release(stream, e.mac.sel("release"))
		return
	}
	block.Release()
	e.mac.release(stream, e.mac.sel("release"))
	if failed {
		// 没确认停下：和超时一样，流用着的东西留着
		e.logf("stop capture: %s", stopErr)
		return
	}
	// 排空样本队列要等已经进了回调的样本编完；编码器排满、父进程不读管道时会一直等，不拿着 streamMu 等。
	// 这期间旧流的样本、停止回调按 live 认出来丢掉（onSample、streamDidStop），不会送进接着开的新流
	go e.mac.releaseParts(parts)
}

func streamDidOutput(_ objc.ID, _ objc.SEL, stream objc.ID, sample unsafe.Pointer, typ int) {
	if sample == nil || active == nil {
		return
	}
	switch typ {
	case 0:
		active.onSample(uintptr(stream), uintptr(sample))
	case 1:
		active.onAudioSample(uintptr(stream), uintptr(sample))
	}
}

func (e *engine) onAudioSample(stream, sample uintptr) {
	enc := e.audioEnc.Load()
	if e.stopping.Load() || e.paused.Load() || enc == nil || e.live.Load() != stream {
		return
	}
	pkts := enc.PushSampleBuffer(sample)
	if len(pkts) == 0 {
		return
	}
	nowMs := uint32(time.Since(e.born).Milliseconds())
	nowNs := time.Now().UnixNano()
	for i, opus := range pkts {
		wire, err := EncodeAudioPacket(AudioPacket{
			Codec:       AudioCodecOpus,
			Channels:    AudioChannels,
			SampleRate:  AudioSampleRate,
			Seq:         enc.NextSeq(),
			TimestampMs: nowMs + uint32(i*20),
			Payload:     opus,
		})
		if err != nil {
			continue
		}
		e.write(Frame{
			Kind:            KindAudio,
			CaptureUnixNano: nowNs,
			Payload:         wire,
		})
	}
}

// cursorLoop 仅在 HideCursor 启用时运行：优先用零分配 CGSCurrentCursorSeed 检测变化，变化时下发 KindCursor。
func (e *engine) cursorLoop() {
	_, hasSeed := CurrentCursorSeed()
	interval := 33 * time.Millisecond
	if !hasSeed {
		interval = 100 * time.Millisecond
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()

	var lastSeed int32
	var hasLastSeed bool
	var lastHash uint32

	emit := func() {
		shape, ok := CaptureSystemCursor()
		if !ok || shape.Hash == 0 || shape.Hash == lastHash {
			return
		}
		wire, err := EncodeCursorShape(shape)
		if err != nil {
			return
		}
		lastHash = shape.Hash
		e.write(Frame{
			Kind:            KindCursor,
			CaptureUnixNano: time.Now().UnixNano(),
			Payload:         wire,
		})
	}
	emit()

	for {
		select {
		case <-e.stop:
			return
		case <-tick.C:
			if e.stopping.Load() {
				return
			}
			if e.paused.Load() {
				continue
			}
			if hasSeed {
				seed, ok := CurrentCursorSeed()
				if ok {
					if hasLastSeed && seed == lastSeed {
						continue
					}
					lastSeed = seed
					hasLastSeed = true
				}
			}
			emit()
		}
	}
}

func screenLocked(_ objc.ID, _ objc.SEL, _ objc.ID) {
	if active != nil {
		active.onLocked()
	}
}

func screenUnlocked(_ objc.ID, _ objc.SEL, _ objc.ID) {
	if active != nil {
		active.onUnlocked()
	}
}

// kCGDisplayBeginConfigurationFlag 置位时改动还没完成，等结束那次再重建。
func displayReconfigured(_ uint32, flags uint32, _ uintptr) {
	if flags&1 != 0 || active == nil {
		return
	}
	go active.onDisplaysChanged()
}

func streamDidStop(_ objc.ID, _ objc.SEL, stream objc.ID, nserr objc.ID) {
	if active == nil {
		return
	}
	// 已经换下来的旧流迟到的停止：不是现在这个流停了，不回整屏、不结束
	if active.stopping.Load() || active.dropping.Load() || uintptr(stream) != active.live.Load() {
		return
	}
	msg := "capture stopped"
	userStopped := false
	if nserr != 0 {
		msg += ": " + active.mac.goString(active.mac.init(nserr, active.mac.sel("localizedDescription")))
		userStopped = active.mac.integer(nserr, active.mac.sel("code")) == scStreamErrorUserStopped
	}
	// 只看的窗口关掉时，系统不等每秒的检查就先停掉采集（找不到要捕获的窗口）：回到整块屏，不结束
	if active.watching().ID != 0 {
		active.logf("%s", msg)
		go active.windowStreamStopped(stream)
		return
	}
	// 用户在菜单栏停了录屏：正常退出，这次观看结束。别的原因带着错误退出，常驻进程重新拉起子进程
	if userStopped {
		active.logf("%s", msg)
		active.haltIfCurrent(stream, nil)
		return
	}
	active.haltIfCurrent(stream, fmt.Errorf("desk: %s", msg))
}

// scStreamErrorUserStopped 是 SCStreamErrorUserStopped：用户从系统的录屏指示里停了采集。
const scStreamErrorUserStopped = -3817

func logResponsible(w io.Writer) {
	exe, _ := os.Executable()
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW)
	if err != nil {
		return
	}
	sym, err := purego.Dlsym(lib, "responsibility_get_pid_responsible_for_pid")
	if err != nil {
		fmt.Fprintf(w, "desk: pid %d exe %s\n", os.Getpid(), exe)
		return
	}
	// 这个私有函数直接返回负责进程的 pid，不写输出参数。
	var fn func(int32) int32
	purego.RegisterFunc(&fn, sym)
	fmt.Fprintf(w, "desk: pid %d responsible %d exe %s\n", os.Getpid(), fn(int32(os.Getpid())), exe)
}

func recordingAppName() string {
	exe, err := os.Executable()
	if err == nil && strings.Contains(exe, "PosseDev.app") {
		return "Posse Dev"
	}
	return "Posse"
}

func codecName(c byte) string {
	if c == CodecH264 {
		return "h264"
	}
	return "hevc"
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
