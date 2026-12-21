//go:build darwin

package desk

import (
	"encoding/binary"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// synthEngine 是只开编码器、不采屏的引擎，画面由测试喂（不要屏幕录制授权）。
func synthEngine(t *testing.T, fps, bitrate uint32) *engine {
	t.Helper()
	if testing.Short() {
		t.Skip("encodes for seconds")
	}
	mac, err := loadMac()
	if err != nil {
		t.Skip(err)
	}
	if err := registerDelegate(mac); err != nil {
		t.Fatal(err)
	}
	e := &engine{mac: mac, opt: Options{Log: io.Discard}, out: io.Discard, pend: map[uint64]*stamp{},
		stop: make(chan struct{}), wake: make(chan struct{}, 1), nalLen: 4, born: time.Now(), wantLow: true}
	e.got = make(chan Frame, 4096)
	e.width, e.height = 1280, 720
	e.fpsCap.Store(fps)
	e.bitrate.Store(bitrate)
	e.bitrateSet.Store(true)
	active = e
	t.Cleanup(func() {
		if active == e {
			active = nil
		}
	})
	if err := e.openEncoder(CodecHEVC); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e.enc != 0 {
			e.mac.vtInvalidate(e.enc)
			e.mac.cfRelease(e.enc)
		}
	})
	return e
}

// screenLike 是像屏幕的一帧：大块不变，顶上一条每帧换内容（滚动的文字之类）。
type screenLike struct {
	buf          uintptr
	lock, unlock func(uintptr, uintptr) int32
	plane        func(uintptr, uintptr) unsafe.Pointer
	stride       func(uintptr, uintptr) uintptr
	release      func(uintptr)
	w, h         int
}

func newScreenLike(t *testing.T, w, h int) *screenLike {
	cv, err := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	s := &screenLike{w: w, h: h,
		lock:    mustFn[func(uintptr, uintptr) int32](cv, "CVPixelBufferLockBaseAddress"),
		unlock:  mustFn[func(uintptr, uintptr) int32](cv, "CVPixelBufferUnlockBaseAddress"),
		plane:   mustFn[func(uintptr, uintptr) unsafe.Pointer](cv, "CVPixelBufferGetBaseAddressOfPlane"),
		stride:  mustFn[func(uintptr, uintptr) uintptr](cv, "CVPixelBufferGetBytesPerRowOfPlane"),
		release: mustFn[func(uintptr)](cv, "CVPixelBufferRelease"),
	}
	create := mustFn[func(uintptr, uintptr, uintptr, uint32, uintptr, *uintptr) int32](cv, "CVPixelBufferCreate")
	if rc := create(0, uintptr(w), uintptr(h), pixel420v, 0, &s.buf); rc != 0 {
		t.Fatal(rc)
	}
	t.Cleanup(func() { s.release(s.buf) })
	return s
}

func (s *screenLike) draw(seed uint64) {
	r := rand.New(rand.NewPCG(seed, 7))
	s.lock(s.buf, 0)
	for p, rows := range []int{s.h, s.h / 2} {
		base, st := s.plane(s.buf, uintptr(p)), int(s.stride(s.buf, uintptr(p)))
		for row := range rows {
			line := unsafe.Slice((*byte)(unsafe.Add(base, row*st)), s.w)
			for i := range line {
				if row < rows/30 {
					line[i] = byte(r.UintN(256))
				} else {
					line[i] = 128
				}
			}
		}
	}
	s.unlock(s.buf, 0)
}

// feed 按 fps 的真实间隔编 n 帧，返回编出来的字节数。
func feed(e *engine, s *screenLike, from, n int, fps uint32) int {
	for i := range n {
		s.draw(uint64(from + i))
		e.encode(s.buf, e.enc)
		time.Sleep(time.Second / time.Duration(fps))
	}
	e.mac.vtComplete(e.enc, cmTime{})
	time.Sleep(200 * time.Millisecond)
	total := 0
	for len(e.got) > 0 {
		total += len((<-e.got).Payload)
	}
	return total
}

// 帧率上限降到 10 时实际码率还在目标附近：时间戳按 60 帧标的话只有目标的 1/4 到 3/5。
func TestEncoderHoldsRateAtLowFPS(t *testing.T) {
	for _, target := range []uint32{rateFloor, 2_000_000} {
		e := synthEngine(t, 10, target)
		s := newScreenLike(t, e.width, e.height)
		total := feed(e, s, 0, 40, 10)
		got := float64(total*8) / 4 / float64(target)
		t.Logf("target %d bps at 10 fps: %.2f of target", target, got)
		if got < 0.8 || got > 1.2 {
			t.Errorf("target %d bps at 10 fps: actual %.2f of target", target, got)
		}
	}
}

// 同一张图紧挨着再编（refine 补编）、中途重开编码器（改尺寸、切屏）：时间戳接着往后走，照样出帧。
func TestEncoderTimelineAcrossReopen(t *testing.T) {
	e := synthEngine(t, 10, 2_000_000)
	s := newScreenLike(t, e.width, e.height)
	s.draw(1)
	e.encode(s.buf, e.enc)
	first := e.lastPTS
	e.encode(s.buf, e.enc)
	if e.lastPTS <= first {
		t.Fatalf("pts went from %d to %d", first, e.lastPTS)
	}
	feed(e, s, 2, 5, 10)
	before := e.lastPTS
	old := e.enc
	if err := e.openEncoder(CodecHEVC); err != nil {
		t.Fatal(err)
	}
	e.mac.vtInvalidate(old)
	e.mac.cfRelease(old)
	if n := feed(e, s, 10, 10, 10); n == 0 {
		t.Fatal("no frames after reopening the encoder")
	}
	if e.lastPTS <= before {
		t.Fatalf("pts went back after reopening: %d then %d", before, e.lastPTS)
	}
}

// 录下的 mov 时长和真实时长一样（编 20 帧、每帧 100ms，约 2 秒）。
func TestMovieDuration(t *testing.T) {
	e := synthEngine(t, 10, 2_000_000)
	e.opt.Mov = filepath.Join(t.TempDir(), "out.mov")
	if err := e.openMovie(); err != nil {
		t.Fatal(err)
	}
	s := newScreenLike(t, e.width, e.height)
	feed(e, s, 0, 20, 10)
	e.mov.finish(e.mac)
	b, err := os.ReadFile(e.opt.Mov)
	if err != nil {
		t.Fatal(err)
	}
	secs, ok := mvhdSeconds(b)
	if !ok {
		t.Fatal("no mvhd")
	}
	if secs < 1.8 || secs > 2.3 {
		t.Fatalf("movie lasts %.2fs, want about 2s", secs)
	}
}

// drawDenseText 构造满屏高对比度精细条纹/文字纹理，供静止补帧峰值清晰度增益实测。
func (s *screenLike) drawDenseText(seed uint64) {
	r := rand.New(rand.NewPCG(seed, 99))
	s.lock(s.buf, 0)
	base, st := s.plane(s.buf, 0), int(s.stride(s.buf, 0))
	for row := range s.h {
		line := unsafe.Slice((*byte)(unsafe.Add(base, row*st)), s.w)
		for col := range line {
			if (row%14 < 9) && (col%7 < 4) {
				line[col] = byte(20 + r.UintN(220))
			} else {
				line[col] = 240
			}
		}
	}
	cBase, cSt := s.plane(s.buf, 1), int(s.stride(s.buf, 1))
	for row := range s.h / 2 {
		line := unsafe.Slice((*byte)(unsafe.Add(cBase, row*cSt)), s.w)
		for col := range line {
			line[col] = 128
		}
	}
	s.unlock(s.buf, 0)
}

// TestStillRefinementSharpensAndRestoresMotionRate 验证静止文字收敛可切入低帧率大突发档、
// 在 pass==stillPeakPass 时将编码器目标码率拉升至 1.5x 并正常出帧，随后下一帧（静止或运动）100% 准确还原常规码率。
func TestStillRefinementSharpensAndRestoresMotionRate(t *testing.T) {
	const baseBits = 1_600_000
	e := synthEngine(t, 60, baseBits)
	s := newScreenLike(t, e.width, e.height)
	fullBit := PictureBitrate(e.width, e.height)
	wantPeak := stillRefineBitrate(baseBits, fullBit, stillPeakPass, CongestionNone)
	if wantPeak != baseBits*3/2 {
		t.Fatalf("expected 1.5x peak boost %d, got %d (full=%d)", baseBits*3/2, wantPeak, fullBit)
	}

	// 先以 60fps 1.6Mbps 连续喂 15 帧滚动画面，最后 1 帧换成高细节文字图模拟弱网停滚瞬间
	for i := range 14 {
		s.draw(uint64(10 + i))
		e.encodeFrame(s.buf, e.enc, false)
		time.Sleep(16 * time.Millisecond)
	}
	s.drawDenseText(42)
	e.encodeFrame(s.buf, e.enc, false)
	if e.stillApplied || e.appliedBits != baseBits {
		t.Fatalf("motion frame state: still=%v bits=%d, want false/%d", e.stillApplied, e.appliedBits, baseBits)
	}
	pts1 := e.lastPTS

	drainSizes := func() []int {
		e.mac.vtComplete(e.enc, cmTime{})
		time.Sleep(60 * time.Millisecond)
		var sizes []int
		for len(e.got) > 0 {
			sizes = append(sizes, len((<-e.got).Payload))
		}
		return sizes
	}
	motionSizes := drainSizes()
	lastMotion := motionSizes[len(motionSizes)-1]
	t.Logf("VideoToolbox motion frames (%d frames @ %dbps): last=%d", len(motionSizes), baseBits, lastMotion)

	// 依次执行静止补帧 pass 0, 1, 2, 3(peak 1.5x), 4(steady restore)
	var passSizes [5]int
	var totalStillBytes int
	for pass := 0; pass < 5; pass++ {
		time.Sleep(stillRefineInterval(60, pass))
		e.encodeStillFrame(s.buf, e.enc, pass, 1)
		if !e.stillApplied {
			t.Fatalf("pass %d: expected stillApplied=true", pass)
		}
		wantBits := uint32(baseBits)
		if pass == stillPeakPass {
			wantBits = wantPeak
		}
		if e.appliedBits != wantBits {
			t.Fatalf("pass %d: appliedBits=%d, want %d", pass, e.appliedBits, wantBits)
		}
		got := drainSizes()
		for _, sz := range got {
			passSizes[pass] += sz
			totalStillBytes += sz
		}
	}
	t.Logf("VideoToolbox still refinement bytes by pass (0..4, peak=3 @ %dbps): %v (total=%d)", wantPeak, passSizes, totalStillBytes)
	// 验证静止收敛阶段确实注入了可观的清晰度残差字节（在 -race 或不同码控排程下可能落在 pass 0..2 或 1.5x 峰值帧 pass 3）
	if totalStillBytes < 16_000 {
		t.Fatalf("expected still refinement total bytes >= 16000, got %d (lastMotion=%d, passes=%v)", totalStillBytes, lastMotion, passSizes)
	}
	ptsStill := e.lastPTS
	if ptsStill <= pts1 {
		t.Fatalf("still PTS did not advance: %d -> %d", pts1, ptsStill)
	}

	// 新运动帧到来必须立即切回低延迟运动档且码率准确恢复为 baseBits，随后连续运动画面正常出帧
	s.draw(99)
	time.Sleep(20 * time.Millisecond)
	e.encodeFrame(s.buf, e.enc, false)
	if e.stillApplied {
		t.Fatal("expected motion frame to restore stillApplied=false")
	}
	if e.appliedBits != baseBits {
		t.Fatalf("expected motion frame appliedBits=%d, got %d", baseBits, e.appliedBits)
	}
	if e.lastPTS <= ptsStill {
		t.Fatalf("motion PTS did not advance after still: %d -> %d", ptsStill, e.lastPTS)
	}
	for i := range 8 {
		s.draw(uint64(100 + i))
		time.Sleep(33 * time.Millisecond)
		e.encodeFrame(s.buf, e.enc, false)
	}
	if got := drainSizes(); len(got) == 0 {
		t.Fatal("expected motion frame output after still refinement")
	}
}

// mvhdSeconds 读 QuickTime 文件 moov/mvhd 里的时长。
func mvhdSeconds(b []byte) (float64, bool) {
	for i := 0; i+4 <= len(b); {
		if i+8 > len(b) {
			return 0, false
		}
		size, typ := int(binary.BigEndian.Uint32(b[i:])), string(b[i+4:i+8])
		if size < 8 || i+size > len(b) {
			return 0, false
		}
		if typ == "moov" {
			return mvhdSeconds(b[i+8 : i+size])
		}
		if typ == "mvhd" {
			body := b[i+8 : i+size]
			if body[0] == 1 {
				return float64(binary.BigEndian.Uint64(body[24:])) / float64(binary.BigEndian.Uint32(body[20:])), true
			}
			return float64(binary.BigEndian.Uint32(body[16:])) / float64(binary.BigEndian.Uint32(body[12:])), true
		}
		i += size
	}
	return 0, false
}
