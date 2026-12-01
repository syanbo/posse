//go:build darwin

package desk

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// TestDeskBench 是看桌面的台架：正式的 caster（码率控制、帧率阶梯、降分辨率）加正式的编码器，
// 画面是合成的（不要屏幕录制授权），收包和解码交给 tools/desksession，中间可以接 tools/deskshape。
// 只在设了 POSSE_DESK_BENCH（UDP 监听地址）时跑：
//
//	POSSE_DESK_BENCH=127.0.0.1:48991 POSSE_DESK_BENCH_SECONDS=85 POSSE_DESK_BENCH_OUT=frames.jsonl \
//	    go test ./internal/desk -run TestDeskBench -v -timeout 0
//	go run ./tools/deskshape --listen 127.0.0.1:48981 --forward 127.0.0.1:48991 \
//	    --rate 1Mbps --loss 0.02 --delay 40ms --queue 100ms --seed 9
//	/tmp/desksession --port 48981 --seconds 86   # 编法见 tools/desksession/main.swift
//
// 发送端每次评估码率记一行（rate hold/up/down、排队、码率），frames.jsonl 是每个编出来的帧。
// 画面：深色底上 POSSE_DESK_BENCH_ROWS 行（默认 2）彩色字符，按 POSSE_DESK_BENCH_HZ（默认 30）换内容，
// 像终端里滚动的输出；内容由 POSSE_DESK_BENCH_SEED 定，同一种子每次一样。采集按 min(帧率上限, 换内容的频率) 交帧。
func TestDeskBench(t *testing.T) {
	addr := os.Getenv("POSSE_DESK_BENCH")
	if addr == "" {
		t.Skip("POSSE_DESK_BENCH not set")
	}
	seconds := benchEnv("POSSE_DESK_BENCH_SECONDS", 60)
	rows := benchEnv("POSSE_DESK_BENCH_ROWS", 2)
	hz := benchEnv("POSSE_DESK_BENCH_HZ", 30)
	seed := uint64(benchEnv("POSSE_DESK_BENCH_SEED", 9))
	mode := os.Getenv("POSSE_DESK_BENCH_MODE")
	if mode == "" {
		mode = "text"
	}
	activeMs := benchEnv("POSSE_DESK_BENCH_ACTIVE_MS", 0)
	inputEcho := os.Getenv("POSSE_DESK_BENCH_INPUT_ECHO") == "1"
	var echoBit atomic.Int32
	echoWake := make(chan struct{}, 1)
	mac, err := loadMac()
	if err != nil {
		t.Skip(err)
	}
	if err := registerDelegate(mac); err != nil {
		t.Fatal(err)
	}
	const fullW, fullH = 1920, 1204
	ctlR, ctlW := io.Pipe()
	frameR, frameW := io.Pipe()
	e := &engine{mac: mac, opt: Options{Log: os.Stderr, Control: ctlR}, out: frameW, pend: map[uint64]*stamp{},
		stop: make(chan struct{}), wake: make(chan struct{}, 1), nalLen: 4, born: time.Now(), wantLow: os.Getenv("POSSE_DESK_BENCH_NOLOW") == ""}
	e.width, e.height = fullW, fullH
	active = e
	defer func() { active = nil }()
	if err := e.openEncoder(CodecHEVC); err != nil {
		t.Fatal(err)
	}
	var picMu sync.Mutex
	pics := [2]*benchPicture{newBenchPicture(t, fullW, fullH), newBenchPicture(t, fullW, fullH)}
	config := func() {
		e.write(Frame{Kind: KindConfig, CaptureUnixNano: time.Now().UnixNano(),
			Payload: MarshalConfig(Config{Codec: CodecHEVC, Width: e.width, Height: e.height, FullWidth: fullW, FullHeight: fullH})})
	}

	// 子进程那边对控制的反应：码率、关键帧照正式代码；帧率上限只改编码器的预期帧率（采集节奏在下面）；
	// 降分辨率重开编码器、换画面尺寸
	go func() {
		for {
			c, err := ReadControl(ctlR)
			if err != nil {
				return
			}
			switch c.Kind {
			case CtrlKeyframe:
				e.force.Store(true)
			case CtrlAckFrame:
				e.ackLTRFrame(c.Frame)
			case CtrlLTRRefresh:
				e.forceLTR.Store(true)
			case CtrlBitrate:
				e.bitrate.Store(c.Bitrate)
				e.bitrateSet.Store(true)
			case CtrlFPS:
				if c.FPS == 0 || c.FPS > 60 {
					continue
				}
				e.fpsCap.Store(c.FPS)
				e.encMu.Lock()
				if e.enc != 0 {
					e.mac.withPool(func() {
						n := e.mac.numLong(e.mac.clsNumber, e.mac.sel("numberWithLongLong:"), int64(c.FPS))
						e.mac.vtSet(e.enc, e.mac.keyFPS, uintptr(n))
					})
				}
				e.encMu.Unlock()
				e.logf("frame rate cap %d", c.FPS)
			case CtrlScale:
				if c.Scale == 0 || c.Scale > 4 || e.picture.Swap(pictureSetting(0, c.Scale)) == pictureSetting(0, c.Scale) {
					continue
				}
				w, h := fullW/int(c.Scale)&^1, fullH/int(c.Scale)&^1
				picMu.Lock()
				e.encodeMu.Lock()
				err := e.resizeLocked(w, h)
				e.encodeMu.Unlock()
				pics[0] = newBenchPicture(t, w, h)
				pics[1] = newBenchPicture(t, w, h)
				picMu.Unlock()
				if err != nil {
					t.Error(err)
					return
				}
				e.logf("picture scale 1/%d", c.Scale)
				config()
			}
		}
	}()

	// 采到的帧原样转给 caster，视频帧另记一行 JSON（和正式子进程交给常驻进程的一样）
	castR, castW := io.Pipe()
	var out io.Writer = io.Discard
	if p := os.Getenv("POSSE_DESK_BENCH_OUT"); p != "" {
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		out = f
	}
	start := time.Now()
	go func() {
		defer castW.Close()
		enc := json.NewEncoder(out)
		for {
			f, err := ReadFrame(frameR)
			if err != nil {
				return
			}
			if f.Kind == KindVideo {
				enc.Encode(map[string]any{"t": time.Since(start).Seconds(), "n": f.Number, "capture": f.CaptureUnixNano,
					"bytes": len(f.Payload), "key": f.Keyframe, "ltr": f.LTR, "recovery": f.Recovery, "fps": e.fpsCap.Load(), "w": e.width})
			}
			if WriteFrame(castW, f) != nil {
				return
			}
		}
	}()

	// 管道没有缓冲：转发的协程起来以后才能写
	config()
	go func() {
		if inputEcho {
			picMu.Lock()
			pics[0].draw(seed, rows)
			pics[0].stampEchoCorner(0)
			pics[1].draw(seed, rows)
			pics[1].stampEchoCorner(0)
			picMu.Unlock()
			var bufIdx int
			encodeNow := func(bit int32) {
				picMu.Lock()
				cur := pics[bufIdx]
				cur.stampEchoCorner(bit)
				session := e.holdEncoder()
				if session != 0 {
					e.encode(cur.buf, session)
					e.mac.cfRelease(session)
				}
				bufIdx ^= 1
				picMu.Unlock()
			}
			// 启动后先出几帧让解码器完成首帧建链
			encodeNow(0)
			done := time.NewTimer(time.Duration(seconds) * time.Second)
			defer done.Stop()
			hb := time.NewTicker(time.Second)
			defer hb.Stop()
			// 连接刚建立时补编一帧以响应首次关键帧请求
			warmup := time.NewTicker(100 * time.Millisecond)
			defer warmup.Stop()
			for {
				select {
				case <-done.C:
					e.stopping.Store(true)
					frameW.Close()
					return
				case <-echoWake:
					encodeNow(echoBit.Load())
				case <-warmup.C:
					if time.Since(start) < time.Second {
						encodeNow(echoBit.Load())
					}
				case <-hb.C:
					e.write(Frame{Kind: KindHeartbeat, CaptureUnixNano: time.Now().UnixNano()})
				}
			}
		}
		next := time.Now()
		var shown uint64 = ^uint64(0)
		var bufIdx int
		beat := time.Now()
		for time.Since(start) < time.Duration(seconds)*time.Second {
			cap := int(e.fpsCap.Load())
			if cap == 0 {
				cap = 60
			}
			next = next.Add(time.Second / time.Duration(min(cap, hz)))
			active := activeMs == 0 || next.Sub(start) < time.Duration(activeMs)*time.Millisecond
			// 双缓冲预绘：在睡到目标交帧时刻之前就把下一拍画入后台缓冲，消除睡醒后串行绘图抖动
			var prepared uintptr
			if active {
				frame := uint64(max(next.Sub(start), 0) * time.Duration(hz) / time.Second)
				picMu.Lock()
				cur := pics[bufIdx]
				if frame != shown {
					if mode == "drag" {
						cur.drawDrag(seed, frame)
					} else {
						cur.draw(seed*1_000_003+frame, rows)
					}
					shown = frame
				}
				prepared = cur.buf
				picMu.Unlock()
			}
			sleepPreciseUntil(next)
			if active && prepared != 0 {
				picMu.Lock()
				session := e.holdEncoder()
				if session != 0 {
					e.encode(pics[bufIdx].buf, session)
					e.mac.cfRelease(session)
				}
				bufIdx ^= 1
				picMu.Unlock()
			}
			if time.Since(beat) >= time.Second {
				beat = time.Now()
				e.write(Frame{Kind: KindHeartbeat, CaptureUnixNano: time.Now().UnixNano()})
			}
		}
		e.stopping.Store(true)
		frameW.Close()
	}()

	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	toMobile, toMac := TestKeys()
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	cfg := CastConfig{Conn: conn, ToMobile: toMobile, ToMac: toMac, Verbose: true}
	if inputEcho {
		cfg.OnInput = func(plain []byte) uint64 {
			events, err := DecodeInput(plain)
			if err != nil {
				return 0
			}
			var ack uint64
			changed := false
			for _, ev := range events {
				if uint64(ev.Seq) > ack {
					ack = uint64(ev.Seq)
				}
				if ev.Kind == EventMove || ev.Kind == EventDown {
					var b int32
					if ev.X >= 32768 {
						b = 1
					}
					echoBit.Store(b)
					changed = true
				}
			}
			if changed {
				select {
				case echoWake <- struct{}{}:
				default:
				}
			}
			return ack
		}
	}
	err = Serve(castR, ctlW, cfg)
	log.Printf("bench: serve ended after %s: %v", time.Since(start).Round(time.Millisecond), err)
	ctlW.Close()
	e.encMu.Lock()
	if e.enc != 0 {
		e.mac.vtComplete(e.enc, cmTime{})
		e.mac.vtInvalidate(e.enc)
		e.mac.cfRelease(e.enc)
		e.enc = 0
	}
	e.encMu.Unlock()
}

func benchEnv(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

// sleepPreciseUntil 采用两段式休眠 + 末段 1.5ms 轻量高精等待，消除 macOS time.Sleep 的定时器合并过睡抖动。
func sleepPreciseUntil(target time.Time) {
	const coarseMargin = 4 * time.Millisecond
	const spinWindow = 1500 * time.Microsecond
	for {
		rem := time.Until(target)
		if rem <= spinWindow {
			break
		}
		if rem > coarseMargin {
			time.Sleep(rem - coarseMargin)
		} else {
			time.Sleep(500 * time.Microsecond)
		}
	}
	for time.Now().Before(target) {
		runtime.Gosched()
	}
}

// benchPicture 是台架的一帧画面（420v 像素缓冲）。
type benchPicture struct {
	buf          uintptr
	lock, unlock func(uintptr, uintptr) int32
	plane        func(uintptr, uintptr) unsafe.Pointer
	stride       func(uintptr, uintptr) uintptr
	w, h         int

	// drag 模式预渲染的静态桌面底图与模拟代码窗口贴图，保证 60Hz 平移绘图耗时 < 1ms
	bgYFull, bgUVFull []byte
	dragSeed          uint64
	dragW, dragH      int
	dragY             []byte
	dragUV            []byte
}

func newBenchPicture(t *testing.T, w, h int) *benchPicture {
	cv, err := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	p := &benchPicture{w: w, h: h,
		lock:   mustFn[func(uintptr, uintptr) int32](cv, "CVPixelBufferLockBaseAddress"),
		unlock: mustFn[func(uintptr, uintptr) int32](cv, "CVPixelBufferUnlockBaseAddress"),
		plane:  mustFn[func(uintptr, uintptr) unsafe.Pointer](cv, "CVPixelBufferGetBaseAddressOfPlane"),
		stride: mustFn[func(uintptr, uintptr) uintptr](cv, "CVPixelBufferGetBytesPerRowOfPlane"),
	}
	create := mustFn[func(uintptr, uintptr, uintptr, uint32, uintptr, *uintptr) int32](cv, "CVPixelBufferCreate")
	if rc := create(0, uintptr(w), uintptr(h), pixel420v, 0, &p.buf); rc != 0 {
		t.Fatal(fmt.Errorf("CVPixelBufferCreate %d", rc))
	}
	return p
}

// draw 画一屏：深色底，顶部往下 rows 行彩色字符（字形由字符号定，颜色随机），字符大小跟画面宽度走。
func (p *benchPicture) draw(seed uint64, rows int) {
	r := rand.New(rand.NewPCG(seed, 7))
	p.lock(p.buf, 0)
	defer p.unlock(p.buf, 0)
	yb, yst := p.plane(p.buf, 0), int(p.stride(p.buf, 0))
	cb, cst := p.plane(p.buf, 1), int(p.stride(p.buf, 1))
	for y := range p.h {
		line := unsafe.Slice((*byte)(unsafe.Add(yb, y*yst)), p.w)
		for x := range line {
			line[x] = 30
		}
	}
	for y := range p.h / 2 {
		line := unsafe.Slice((*byte)(unsafe.Add(cb, y*cst)), p.w)
		for x := range line {
			line[x] = 128
		}
	}
	cw := max(p.w/120, 2) &^ 1
	ch := cw * 2
	top := p.h / 12
	for row := range rows {
		for col := range p.w / cw {
			c := 1 + r.IntN(60)
			lum := byte(120 + r.IntN(130))
			u, v := byte(r.IntN(256)), byte(r.IntN(256))
			for y := range ch {
				py := top + row*ch + y
				if py >= p.h {
					break
				}
				line := unsafe.Slice((*byte)(unsafe.Add(yb, py*yst)), p.w)
				for x := range cw {
					gx, gy := x*16/cw, y*32/ch
					if (c*7+gx*3+gy*5+(gx*gy)%c)%4 == 0 {
						line[col*cw+x] = lum
					}
				}
				if y%2 == 0 {
					cl := unsafe.Slice((*byte)(unsafe.Add(cb, (py/2)*cst)), p.w)
					for x := 0; x < cw; x += 2 {
						cl[col*cw+x], cl[col*cw+x+1] = u, v
					}
				}
			}
		}
	}
}

// stampEchoCorner 在画面左上角 32×32 区域写入高对比度亮度（235 / 30），供输入变色端到端回环测量。
func (p *benchPicture) stampEchoCorner(bit int32) {
	p.lock(p.buf, 0)
	defer p.unlock(p.buf, 0)
	yb, cb := p.plane(p.buf, 0), p.plane(p.buf, 1)
	yst, cst := int(p.stride(p.buf, 0)), int(p.stride(p.buf, 1))
	lum := byte(30)
	if bit != 0 {
		lum = 235
	}
	boxW, boxH := min(32, p.w), min(32, p.h)
	for y := range boxH {
		line := unsafe.Slice((*byte)(unsafe.Add(yb, y*yst)), boxW)
		for x := range line {
			line[x] = lum
		}
	}
	for y := range boxH / 2 {
		line := unsafe.Slice((*byte)(unsafe.Add(cb, y*cst)), boxW)
		for x := range line {
			line[x] = 128
		}
	}
}

func (p *benchPicture) initDragSprite(seed uint64) {
	if p.dragY != nil && p.dragSeed == seed {
		return
	}
	p.dragSeed = seed
	p.bgYFull = make([]byte, p.w*p.h)
	p.bgUVFull = make([]byte, p.w*(p.h/2))
	for i := range p.bgYFull {
		p.bgYFull[i] = 28
	}
	for i := range p.bgUVFull {
		p.bgUVFull[i] = 128
	}
	// 底层静态桌面铺设细粒度代码文字，拖动前景窗口时持续露出的新背景区会真实产生 10-25 包 P 帧残差
	bgR := rand.New(rand.NewPCG(seed^0x5a5a5a5a, 31))
	bcw := max(p.w/180, 2) &^ 1
	bch := bcw * 2
	for row := 0; row < p.h/bch; row++ {
		for col := 0; col < p.w/bcw; col++ {
			if bgR.IntN(5) == 0 {
				continue
			}
			c := 1 + bgR.IntN(60)
			lum := byte(80 + bgR.IntN(90))
			u, v := byte(80+bgR.IntN(96)), byte(80+bgR.IntN(96))
			for y := range bch {
				py := row*bch + y
				if py >= p.h {
					break
				}
				yRow := p.bgYFull[py*p.w : (py+1)*p.w]
				for x := range bcw {
					gx, gy := x*16/bcw, y*32/bch
					if (c*7+gx*3+gy*5+(gx*gy)%c)%5 == 0 {
						yRow[col*bcw+x] = lum
					}
				}
				if y%2 == 0 {
					uvRow := p.bgUVFull[(py/2)*p.w : (py/2+1)*p.w]
					for x := 0; x < bcw; x += 2 {
						uvRow[col*bcw+x], uvRow[col*bcw+x+1] = u, v
					}
				}
			}
		}
	}

	winW := max((p.w*48/100)&^1, 64)
	winH := max((p.h*58/100)&^1, 64)
	p.dragW, p.dragH = winW, winH
	p.dragY = make([]byte, winW*winH)
	p.dragUV = make([]byte, winW*(winH/2))
	for i := range p.dragY {
		p.dragY[i] = 44
	}
	for i := range p.dragUV {
		p.dragUV[i] = 128
	}
	titleH := min(max(winH/18, 24)&^1, winH/4)
	// 标题栏与窗口边框
	for y := range titleH {
		row := p.dragY[y*winW : (y+1)*winW]
		for x := range row {
			row[x] = 62
		}
	}
	for x := range winW {
		p.dragY[x] = 96
		p.dragY[(winH-1)*winW+x] = 96
	}
	for y := range winH {
		p.dragY[y*winW] = 96
		p.dragY[y*winW+winW-1] = 96
	}
	// 窗口内部绘制多行彩色模拟代码字符，平移时由真实运动矢量与边缘残差产生 10-25 包 P 帧
	r := rand.New(rand.NewPCG(seed, 19))
	cw := max(p.w/160, 2) &^ 1
	ch := cw * 2
	padX := max(cw*2, 16) &^ 1
	padY := titleH + ch/2
	maxRows := (winH - padY - ch) / ch
	maxCols := (winW - padX*2) / cw
	for row := range maxRows {
		indent := (r.IntN(4) * 2)
		lineCols := maxCols/2 + r.IntN(max(maxCols/2, 1))
		for col := indent; col < min(lineCols, maxCols); col++ {
			if r.IntN(7) == 0 {
				continue
			}
			c := 1 + r.IntN(60)
			lum := byte(135 + r.IntN(115))
			u, v := byte(64+r.IntN(128)), byte(64+r.IntN(128))
			for y := range ch {
				py := padY + row*ch + y
				if py >= winH-1 {
					break
				}
				yRow := p.dragY[py*winW : (py+1)*winW]
				for x := range cw {
					gx, gy := x*16/cw, y*32/ch
					if (c*7+gx*3+gy*5+(gx*gy)%c)%4 == 0 {
						yRow[padX+col*cw+x] = lum
					}
				}
				if y%2 == 0 {
					uvRow := p.dragUV[(py/2)*winW : (py/2+1)*winW]
					for x := 0; x < cw; x += 2 {
						uvRow[padX+col*cw+x], uvRow[padX+col*cw+x+1] = u, v
					}
				}
			}
		}
	}
}

func pingPong(step, span int) int {
	if span <= 0 {
		return 0
	}
	period := span * 2
	pos := step % period
	if pos > span {
		pos = period - pos
	}
	return pos
}

// drawDrag 在深色底上绘制一块带模拟代码字符的窗口，按 frame 序号平滑往返平移。
func (p *benchPicture) drawDrag(seed, frame uint64) {
	p.initDragSprite(seed)
	margin := 32
	spanX := max((p.w-p.dragW-margin*2)&^1, 2)
	spanY := max((p.h-p.dragH-margin*2)&^1, 2)
	ox := (margin + pingPong(int(frame*14), spanX)) &^ 1
	oy := (margin + pingPong(int(frame*4), spanY)) &^ 1

	p.lock(p.buf, 0)
	defer p.unlock(p.buf, 0)
	yb, yst := p.plane(p.buf, 0), int(p.stride(p.buf, 0))
	cb, cst := p.plane(p.buf, 1), int(p.stride(p.buf, 1))
	for y := range p.h {
		line := unsafe.Slice((*byte)(unsafe.Add(yb, y*yst)), p.w)
		copy(line, p.bgYFull[y*p.w:(y+1)*p.w])
	}
	for y := range p.h / 2 {
		line := unsafe.Slice((*byte)(unsafe.Add(cb, y*cst)), p.w)
		copy(line, p.bgUVFull[y*p.w:(y+1)*p.w])
	}
	for y := range p.dragH {
		line := unsafe.Slice((*byte)(unsafe.Add(yb, (oy+y)*yst)), p.w)
		copy(line[ox:ox+p.dragW], p.dragY[y*p.dragW:(y+1)*p.dragW])
	}
	for y := range p.dragH / 2 {
		line := unsafe.Slice((*byte)(unsafe.Add(cb, (oy/2+y)*cst)), p.w)
		copy(line[ox:ox+p.dragW], p.dragUV[y*p.dragW:(y+1)*p.dragW])
	}
}

// TestDeskQuality 量编码器在固定帧率上限和码率下的画质，不经网络：同一段合成画面编 POSSE_DESK_QUALITY_SECONDS 秒
// （默认 8），录成 mov，另把字符那一条（会变的部分）的原图写成灰度裸数据，给 ffmpeg 的 ssim、psnr 比：
//
//	own.gray   每个编出来的帧对应的原图（和 mov 里的帧一一对应）
//	truth.gray 按 30Hz 显示时钟每一拍那一刻的原图；seen.json 是每一拍屏幕上显示的是第几个编出来的帧（丢了的帧显示上一帧）
//	frames.json 每个编出来的帧的字节数、是不是关键帧
//
// 只在设了 POSSE_DESK_QUALITY（输出目录）时跑；POSSE_DESK_QUALITY_FPS、_RATE、_SCALE 定帧率上限、码率、长边除数，
// POSSE_DESK_BENCH_NOLOW=1 关掉低延迟码率控制，画面参数和 TestDeskBench 一样。
func TestDeskQuality(t *testing.T) {
	dir := os.Getenv("POSSE_DESK_QUALITY")
	if dir == "" {
		t.Skip("POSSE_DESK_QUALITY not set")
	}
	seconds := benchEnv("POSSE_DESK_QUALITY_SECONDS", 8)
	fps := benchEnv("POSSE_DESK_QUALITY_FPS", 15)
	rate := benchEnv("POSSE_DESK_QUALITY_RATE", 800_000)
	scale := benchEnv("POSSE_DESK_QUALITY_SCALE", 1)
	rows := benchEnv("POSSE_DESK_BENCH_ROWS", 2)
	hz := benchEnv("POSSE_DESK_BENCH_HZ", 30)
	seed := uint64(benchEnv("POSSE_DESK_BENCH_SEED", 9))
	mac, err := loadMac()
	if err != nil {
		t.Skip(err)
	}
	if err := registerDelegate(mac); err != nil {
		t.Fatal(err)
	}
	frameR, frameW := io.Pipe()
	e := &engine{mac: mac, opt: Options{Log: io.Discard, Mov: dir + "/out.mov"}, out: frameW, pend: map[uint64]*stamp{},
		stop: make(chan struct{}), wake: make(chan struct{}, 1), nalLen: 4, born: time.Now(), wantLow: os.Getenv("POSSE_DESK_BENCH_NOLOW") == ""}
	e.width, e.height = 1920/scale&^1, 1204/scale&^1
	e.fpsCap.Store(uint32(fps))
	e.bitrate.Store(uint32(rate))
	e.bitrateSet.Store(true)
	active = e
	defer func() { active = nil }()
	if err := e.openEncoder(CodecHEVC); err != nil {
		t.Fatal(err)
	}
	if err := e.openMovie(); err != nil {
		t.Fatal(err)
	}
	type output struct {
		N     uint64 `json:"n"`
		Bytes int    `json:"bytes"`
		Key   bool   `json:"key"`
	}
	var outputs []output
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			f, err := ReadFrame(frameR)
			if err != nil {
				return
			}
			if f.Kind == KindVideo {
				outputs = append(outputs, output{f.Number, len(f.Payload), f.Keyframe})
			}
		}
	}()
	pic := newBenchPicture(t, e.width, e.height)
	type input struct {
		idx uint64
		pts int64
	}
	inputs := map[uint64]input{}
	start := time.Now()
	next := start
	var shown uint64 = ^uint64(0)
	for time.Since(start) < time.Duration(seconds)*time.Second {
		next = next.Add(time.Second / time.Duration(min(fps, hz)))
		time.Sleep(time.Until(next))
		idx := uint64(time.Since(start) * time.Duration(hz) / time.Second)
		if idx != shown {
			pic.draw(seed*1_000_003+idx, rows)
			shown = idx
		}
		e.encode(pic.buf, e.enc)
		inputs[atomic.LoadUint64(&e.frameNumber)] = input{idx, e.lastPTS}
	}
	e.mac.vtComplete(e.enc, cmTime{})
	time.Sleep(300 * time.Millisecond)
	e.mov.finish(e.mac)
	frameW.Close()
	<-done
	if len(outputs) == 0 {
		t.Fatal("no frames")
	}
	// 字符那一条，上下各留一点
	cw := max(e.width/120, 2) &^ 1
	y0 := (e.height/12 - cw) &^ 1
	bandH := (rows*cw*2 + 2*cw) &^ 1
	crop := func(idx uint64) []byte {
		pic.draw(seed*1_000_003+idx, rows)
		pic.lock(pic.buf, 0)
		defer pic.unlock(pic.buf, 0)
		yb, yst := pic.plane(pic.buf, 0), int(pic.stride(pic.buf, 0))
		b := make([]byte, 0, e.width*bandH)
		for y := y0; y < y0+bandH; y++ {
			b = append(b, unsafe.Slice((*byte)(unsafe.Add(yb, y*yst)), e.width)...)
		}
		return b
	}
	own, err := os.Create(dir + "/own.gray")
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	for _, o := range outputs {
		own.Write(crop(inputs[o.N].idx))
	}
	// 显示时钟从第一个编出来的帧开始，每 1/30 秒一拍，到最后一帧为止
	truth, err := os.Create(dir + "/truth.gray")
	if err != nil {
		t.Fatal(err)
	}
	defer truth.Close()
	first, last := inputs[outputs[0].N].pts, inputs[outputs[len(outputs)-1].N].pts
	startOff := start.Sub(e.born).Nanoseconds()
	var seen []int
	cur := 0
	for at := first; at <= last; at += int64(time.Second) / 30 {
		for cur+1 < len(outputs) && inputs[outputs[cur+1].N].pts <= at {
			cur++
		}
		seen = append(seen, cur)
		truth.Write(crop(uint64((at - startOff) * int64(hz) / int64(time.Second))))
	}
	meta := map[string]any{"width": e.width, "height": e.height, "y0": y0, "bandH": bandH, "inputs": len(inputs),
		"seconds": seconds, "fps": fps, "rate": rate, "lowLatency": e.lowLatency, "frames": outputs, "seen": seen}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(dir+"/meta.json", b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d inputs, %d outputs, %d display ticks", len(inputs), len(outputs), len(seen))
	e.mac.vtInvalidate(e.enc)
	e.mac.cfRelease(e.enc)
}
