package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/locales"
)

const pluginCapturePreviewDuration = 6 * time.Second

// pluginAIIdleTimeout 规定 AI 连续无新设备指令后自动退出「AI 控制中」并淡出模拟鼠标的超时，避免任务结束后状态栏永久残留。
var pluginAIIdleTimeout = 12 * time.Second

// pluginSurfaceBuffer 是窗口侧用于对接 L3 SHM 帧环的 Go 堆双缓冲适配器：
// 持住 SHM readingSlot 期间将像素拷贝到自有 Go 堆 *image.RGBA 并立即释放槽位，
// 确保传给 mygo ui.Bitmap.Update 的像素永远不指向 mmap 虚拟地址，彻底杜绝异步渲染撕裂与 munmap SIGSEGV。
type pluginSurfaceBuffer struct {
	mu      sync.Mutex
	bufs    [2]*image.RGBA
	nv12s   [2]*plugin.NV12Frame
	next    int
	lastSeq uint64
}

// CopyFromSHM 从匿名共享内存帧环拷贝最新 RGBA 帧到窗口自有 Go 堆缓冲，返回可直接喂给 ui.Bitmap.Update 的图像。
func (b *pluginSurfaceBuffer) CopyFromSHM(ring *plugin.SHMRing) (*image.RGBA, plugin.FrameMeta, bool, error) {
	img, _, meta, ok, _, err := b.CopyFrameFromSHM(ring)
	if err != nil || !ok {
		return nil, meta, ok, err
	}
	return img, meta, true, nil
}

// CopyFrameFromSHM 从匿名共享内存帧环拷贝最新 RGBA 或 NV12 帧到窗口自有 Go 堆双缓冲；
// 仅在读出完整新帧后翻转双缓冲槽位，确保喂给 mygo Update / UpdateYUV 的像素在下次更新前不被覆写。
func (b *pluginSurfaceBuffer) CopyFrameFromSHM(ring *plugin.SHMRing) (*image.RGBA, *plugin.NV12Frame, plugin.FrameMeta, bool, bool, error) {
	if ring == nil {
		return nil, nil, plugin.FrameMeta{}, false, false, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	slot := b.next
	img, nv12, meta, ok, contested, err := ring.CopyLatestFrame(b.bufs[slot], b.nv12s[slot], b.lastSeq)
	if err != nil || !ok {
		return nil, nil, meta, ok, contested, err
	}
	if meta.Format == plugin.FrameFormatNV12 {
		b.nv12s[slot] = nv12
	} else {
		b.bufs[slot] = img
	}
	b.next = (slot + 1) % len(b.bufs)
	b.lastSeq = meta.Seq
	return img, nv12, meta, true, false, nil
}

// Reset 在锁保护下清空帧缓冲与序列号，禁止直接结构体赋值覆盖内部 sync.Mutex。
func (b *pluginSurfaceBuffer) Reset() {
	b.mu.Lock()
	b.bufs = [2]*image.RGBA{}
	b.nv12s = [2]*plugin.NV12Frame{}
	b.next = 0
	b.lastSeq = 0
	b.mu.Unlock()
}

func (b *pluginSurfaceBuffer) bytes() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	var n uint64
	for _, img := range b.bufs {
		if img != nil {
			n += uint64(len(img.Pix))
		}
	}
	for _, f := range b.nv12s {
		if f != nil {
			n += f.CapBytes()
		}
	}
	return n
}

func (b *pluginSurfaceBuffer) contains(target *image.RGBA) bool {
	if target == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, img := range b.bufs {
		if img == target {
			return true
		}
	}
	return false
}

type pluginDeviceState struct {
	mu            sync.RWMutex
	devices       []plugin.DeviceInfo
	popOpen       bool
	popScroll     ui.ScrollState
	refreshing    bool
	busyDevices   map[string]bool
	err           string
	docked        *pluginSurfaceSession
	detached      []*pluginDetachedWindow
	dockDrag      rightPanelDrag
	lastRefresh   time.Time
	wireless      *pluginWirelessDialog
	tool          *pluginToolState
	rebootSess    *pluginSurfaceSession
	rebootWin     *mygo.Window
	lastFrameSize map[string][2]int // "pluginId:deviceId" → 最近一次画面宽高，重开同设备时直接按实测比例建窗不跳变
	holds         map[string]int64  // pluginHoldMapKey(pluginID, deviceID) → expiresAt unix seconds
}

type pluginDetachedWindow struct {
	win             *mygo.Window
	shown           bool
	focused         bool
	closing         bool
	hiddenBySS      bool
	snapped         bool
	ignoreMoveMu    sync.Mutex
	ignoreMoveUntil time.Time
	lastBoundsW     int
	lastBoundsH     int
	resizeAnimGen   atomic.Uint64
	sess            *pluginSurfaceSession
	sysMenu         sysMenu
}

func (slot *pluginDetachedWindow) markIgnoreMove(d time.Duration) {
	if slot == nil {
		return
	}
	slot.ignoreMoveMu.Lock()
	until := time.Now().Add(d)
	if until.After(slot.ignoreMoveUntil) {
		slot.ignoreMoveUntil = until
	}
	slot.ignoreMoveMu.Unlock()
}

func (slot *pluginDetachedWindow) isIgnoringMove() bool {
	if slot == nil {
		return false
	}
	slot.ignoreMoveMu.Lock()
	ignoring := time.Now().Before(slot.ignoreMoveUntil)
	slot.ignoreMoveMu.Unlock()
	return ignoring
}

type pluginCapturePreview struct {
	path      string
	name      string
	thumb     *ui.Bitmap
	pngBytes  []byte
	isVideo   bool
	remaining time.Duration
	lastTick  time.Time
}

type surfaceGestureMode uint8

const (
	surfaceGestureSingle surfaceGestureMode = iota
	surfaceGesturePinch
	surfaceGestureTilt
)

type surfaceGestureState struct {
	down    bool
	mode    surfaceGestureMode
	start   image.Point
	startAt time.Time
	last    image.Point
	maxDist float64
	trail   []image.Point
	size    image.Point
	box     ui.Rect
	epoch   uint64
}

type surfaceMotionEvent struct {
	seq  uint64
	kind string // "unfold_start" | "fold_start" | "panel_unfolded" | "panel_folded" | "half_flex" | "rotate_start" | "rotate_settled" | "settle_neutral"
	axis string
}

type foldAngleTarget struct {
	seq   uint64
	angle float64
	mode  string // "jump" | "drag" | "preset"
}

type pluginSurfaceSession struct {
	pluginID   string
	platform   string
	deviceID   string
	deviceName string
	deviceKind string
	stateKey   string

	mu                  sync.Mutex
	sessionID           string
	conn                net.Conn
	ring                *plugin.SHMRing
	cancel              context.CancelFunc
	closed              bool
	frameScheduled      atomic.Bool
	lastNV12            *plugin.NV12Frame
	result              plugin.SurfaceOpenResult
	loading             bool
	err                 string
	disconnected        bool
	status              string
	statusUntil         time.Time
	statusAnimatedUntil time.Time // 已播过入场动画的状态提示截止时间，防止 250ms 轮询反复重播淡入

	// 串行有序输入队列：确保 touch/move/up/key/scroll 严格按时间顺序送达插件，避免并发乱序。
	inputMu     sync.Mutex
	inputCond   *sync.Cond
	inputQueue  []plugin.SurfaceInput
	inputClosed bool
	inputGen    uint64

	// 会话局部响应式信号，避免每秒 FPS/状态推送触发主窗口全局 markDirty()。
	stateSig       *ui.Signal[uint64]
	soundPopSig    *ui.Signal[bool]
	notifPopSig    *ui.Signal[bool]
	morePopSig     *ui.Signal[bool]
	throttlePopSig *ui.Signal[bool]
	audioPlaySig   *ui.Signal[bool]
	macVolSig      *ui.Signal[float64]
	devVolSig      *ui.Signal[float64]
	touchLocalSig  *ui.Signal[bool]
	touchDeviceSig *ui.Signal[bool]

	throttleDownSig    *ui.Signal[string]
	throttleUpSig      *ui.Signal[string]
	throttleLatSig     *ui.Signal[string]
	throttleJitSig     *ui.Signal[string]
	throttleDropSig    *ui.Signal[string]
	throttleUpProxySig *ui.Signal[string]

	foldAngleSig      *ui.Signal[float64]
	foldPoseSig       *ui.Signal[string]
	foldSideSig       *ui.Signal[string]
	foldAxisSig       *ui.Signal[string]
	foldPctSig        *ui.Signal[int]
	foldInnerReadySig *ui.Signal[bool]
	foldCoverReadySig *ui.Signal[bool]
	foldHoverSig      *ui.Signal[bool]
	foldPeekSig       *ui.Signal[bool]
	foldHoverBtnSig   *ui.Signal[string]
	foldSliderDragSig *ui.Signal[bool]
	foldPillHovered   bool
	foldSliderHovered bool
	foldHoverTimer    *time.Timer
	foldPeekTimer     *time.Timer
	foldTrackRef      ui.Element

	foldMu            sync.Mutex
	foldTimer         *time.Timer
	pendingFoldAngle  float64
	foldLastSentAngle float64
	foldLastSentValid bool
	foldDraggingUntil time.Time
	foldFlipAt        time.Time
	foldInnerLumaA    float64
	foldInnerLumaB    float64
	foldInnerSharpA   float64
	foldInnerSharpB   float64
	foldCoverLuma     float64

	foldable   bool
	foldPose   string
	foldSide   string // "cover" | "inner"
	foldAngle  float64
	foldAxis   string
	foldInner  bool
	foldInnerW int
	foldInnerH int
	foldCoverW int
	foldCoverH int

	foldTargetSig       *ui.Signal[foldAngleTarget]
	foldTargetSeq       uint64
	motionSig           *ui.Signal[surfaceMotionEvent]
	motionSeq           uint64
	pendingMotion       string
	pendingMotionAxis   string
	pendingMotionUntil  time.Time
	motionFallbackTimer *time.Timer

	volMu         sync.Mutex
	macVolTimer   *time.Timer
	devVolTimer   *time.Timer
	pendingMacVol int
	pendingDevVol int

	buf                   pluginSurfaceBuffer
	bitmap                *ui.Bitmap
	foldBufA              *image.RGBA
	foldBufB              *image.RGBA
	foldCoverBuf          *image.RGBA
	foldBmpA              *ui.Bitmap
	foldBmpB              *ui.Bitmap
	foldCoverBmp          *ui.Bitmap
	foldSplitAxis         string
	foldCoverAxis         string
	foldRefA              ui.Element
	foldRefB              ui.Element
	foldCoverRef          ui.Element
	stageRef              ui.Element
	lastFrame             *image.RGBA
	frameW, frameH        int
	fittedFrameW          int
	fittedFrameH          int
	drawn                 bool
	detachedWin           *pluginDetachedWindow
	pinned                bool
	audioOn               bool
	audioVolume           int
	audioErr              string
	deviceVol             int
	deviceVolMax          int
	recording             bool
	recordElapsedSec      int
	displayOff            bool
	screenState           string // "normal", "off", "waking", "protected"
	clipboardMode         string
	lastRemoteClip        string
	lastRemoteAt          time.Time
	clipOff               func()
	touchFeedback         bool
	showDeviceTouches     bool
	proxyActive           bool
	fps                   float64
	hasFPS                bool
	encoderName           string
	qualityFallback       string
	settingsNeedReconnect bool
	actionBanner          *plugin.SurfaceBanner
	busyMessage           string
	busyProgress          float64
	canCancelBusy         bool
	aiActive              bool
	manualHold            bool
	manualHoldUntil       int64
	reclaimHintUntil      time.Time
	reclaimHintTimer      *time.Timer
	aiCursor              *plugin.SurfaceCursor
	aiCursorUntil         time.Time
	aiCursorSeq           uint64
	aiCursorGen           uint64
	aiIdleGen             uint64
	aiCursorActive        bool
	aiCursorSig           *ui.Signal[uint64]
	aiPauseTimer          *time.Timer
	aiIdleTimer           *time.Timer
	soundPopOpen          bool
	notifPopOpen          bool
	morePopOpen           bool
	throttlePopOpen       bool
	throttleCustomOpen    bool
	throttleActive        bool
	throttlePreset        string
	throttleDownKBps      int
	throttleUpKBps        int
	throttleLatency       int
	throttleJitter        int
	throttleDropPct       int
	throttleOffline       bool
	throttleUpstream      string
	throttleDownRate      int64
	throttleUpRate        int64
	throttleConns         int
	morePage              string
	screenRef             ui.Element
	screenFocused         bool
	draft                 string
	dropHot               bool
	dropZone              string
	gesture               surfaceGestureState
	gestureEpoch          uint64
	preview               *pluginCapturePreview
	previewDragging       bool
}

func (s *pluginSurfaceSession) ensureStateSig() *ui.Signal[uint64] {
	if s.stateSig == nil {
		s.stateSig = ui.NewSignal(uint64(1))
	}
	return s.stateSig
}

func (s *pluginSurfaceSession) ensureAICursorSig() *ui.Signal[uint64] {
	if s.aiCursorSig == nil {
		s.aiCursorSig = ui.NewSignal(uint64(0))
	}
	return s.aiCursorSig
}

func (s *pluginSurfaceSession) stopAITimers() {
	if s.aiPauseTimer != nil {
		s.aiPauseTimer.Stop()
		s.aiPauseTimer = nil
	}
	if s.aiIdleTimer != nil {
		s.aiIdleTimer.Stop()
		s.aiIdleTimer = nil
	}
}

// clearAIPointer 立即结束当前会话的 AI 操控态与虚拟鼠标展示，并推进 aiCursorSig 触发淡出。
func (s *pluginSurfaceSession) clearAIPointer() {
	if s == nil {
		return
	}
	s.stopAITimers()
	s.aiActive = false
	s.aiCursor = nil
	s.aiCursorActive = false
	s.aiCursorUntil = time.Time{}
	s.aiCursorGen++
	s.aiIdleGen++
	s.aiCursorSeq++
	if s.aiCursorSig != nil {
		s.aiCursorSig.Set(s.aiCursorSeq)
	}
}

// scheduleAIIdleClear 在指定时长后若无新的 AI 指令到来，自动切回主线程退出「AI 控制中」并淡出模拟鼠标。
func (s *pluginSurfaceSession) scheduleAIIdleClear(owner *app, delay time.Duration) {
	if s.aiIdleTimer != nil {
		s.aiIdleTimer.Stop()
	}
	s.aiIdleGen++
	idleGen := s.aiIdleGen
	s.aiIdleTimer = time.AfterFunc(delay, func() {
		owner.runOnMainQuiet(func() {
			if s.aiIdleGen != idleGen || !s.aiActive {
				return
			}
			s.clearAIPointer()
			s.bumpState(owner)
		})
	})
}

func (s *pluginSurfaceSession) trackState() {
	s.ensureStateSig().Get()
}

// bumpState 仅推进当前画布局部信号并刷新所属窗口，不触动主窗口全局 markDirty。
func (s *pluginSurfaceSession) bumpState(owner *app) {
	if s == nil {
		return
	}
	sig := s.ensureStateSig()
	sig.Set(sig.Peek() + 1)
	if s.detachedWin != nil && s.detachedWin.win != nil {
		s.detachedWin.win.Invalidate()
		return
	}
	if owner != nil && owner.win != nil {
		owner.win.Invalidate()
	}
}

func (s *pluginSurfaceSession) ensureSoundPopSig() *ui.Signal[bool] {
	if s.soundPopSig == nil {
		s.soundPopSig = ui.NewSignal(s.soundPopOpen)
	}
	return s.soundPopSig
}

func (s *pluginSurfaceSession) ensureNotifPopSig() *ui.Signal[bool] {
	if s.notifPopSig == nil {
		s.notifPopSig = ui.NewSignal(s.notifPopOpen)
	}
	return s.notifPopSig
}

func (s *pluginSurfaceSession) ensureMorePopSig() *ui.Signal[bool] {
	if s.morePopSig == nil {
		s.morePopSig = ui.NewSignal(s.morePopOpen)
	}
	return s.morePopSig
}

func (s *pluginSurfaceSession) ensureThrottlePopSig() *ui.Signal[bool] {
	if s.throttlePopSig == nil {
		s.throttlePopSig = ui.NewSignal(s.throttlePopOpen)
	}
	return s.throttlePopSig
}

func (s *pluginSurfaceSession) ensureThrottleInputSigs() {
	if s.throttleDownSig == nil {
		s.throttleDownSig = ui.NewSignal("100")
	}
	if s.throttleUpSig == nil {
		s.throttleUpSig = ui.NewSignal("50")
	}
	if s.throttleLatSig == nil {
		s.throttleLatSig = ui.NewSignal("250")
	}
	if s.throttleJitSig == nil {
		s.throttleJitSig = ui.NewSignal("50")
	}
	if s.throttleDropSig == nil {
		s.throttleDropSig = ui.NewSignal("0")
	}
	if s.throttleUpProxySig == nil {
		s.throttleUpProxySig = ui.NewSignal(s.throttleUpstream)
	}
}

func (s *pluginSurfaceSession) syncThrottleInputSigs() {
	s.ensureThrottleInputSigs()
	if s.throttleDownKBps > 0 {
		s.throttleDownSig.Set(strconv.Itoa(s.throttleDownKBps))
	}
	if s.throttleUpKBps > 0 {
		s.throttleUpSig.Set(strconv.Itoa(s.throttleUpKBps))
	}
	s.throttleLatSig.Set(strconv.Itoa(s.throttleLatency))
	s.throttleJitSig.Set(strconv.Itoa(s.throttleJitter))
	s.throttleDropSig.Set(strconv.Itoa(s.throttleDropPct))
	s.throttleUpProxySig.Set(s.throttleUpstream)
}

func (s *pluginSurfaceSession) closeOtherPopovers(keep string) {
	if keep != "sound" {
		s.soundPopOpen = false
		if s.soundPopSig != nil {
			s.soundPopSig.Set(false)
		}
	}
	if keep != "notif" {
		s.notifPopOpen = false
		if s.notifPopSig != nil {
			s.notifPopSig.Set(false)
		}
	}
	if keep != "more" {
		s.morePopOpen = false
		if s.morePopSig != nil {
			s.morePopSig.Set(false)
		}
	}
	if keep != "throttle" {
		s.throttlePopOpen = false
		if s.throttlePopSig != nil {
			s.throttlePopSig.Set(false)
		}
	}
}

func (s *pluginSurfaceSession) ensureAudioPlaySig() *ui.Signal[bool] {
	if s.audioPlaySig == nil {
		s.audioPlaySig = ui.NewSignal(s.audioOn)
	}
	return s.audioPlaySig
}

func (s *pluginSurfaceSession) ensureMacVolSig() *ui.Signal[float64] {
	if s.macVolSig == nil {
		s.macVolSig = ui.NewSignal(float64(s.audioVolume))
	}
	return s.macVolSig
}

func (s *pluginSurfaceSession) ensureDevVolSig() *ui.Signal[float64] {
	if s.devVolSig == nil {
		s.devVolSig = ui.NewSignal(float64(max(0, s.deviceVol)))
	}
	return s.devVolSig
}

func (s *pluginSurfaceSession) ensureTouchLocalSig() *ui.Signal[bool] {
	if s.touchLocalSig == nil {
		s.touchLocalSig = ui.NewSignal(s.touchFeedback)
	}
	return s.touchLocalSig
}

func (s *pluginSurfaceSession) ensureTouchDeviceSig() *ui.Signal[bool] {
	if s.touchDeviceSig == nil {
		s.touchDeviceSig = ui.NewSignal(s.showDeviceTouches)
	}
	return s.touchDeviceSig
}

func (s *pluginSurfaceSession) syncAudioSignals() {
	if s.audioPlaySig != nil && s.audioPlaySig.Peek() != s.audioOn {
		s.audioPlaySig.Set(s.audioOn)
	}
	if s.macVolSig != nil && int(s.macVolSig.Peek()) != s.audioVolume {
		s.macVolSig.Set(float64(s.audioVolume))
	}
	if s.devVolSig != nil && s.deviceVol >= 0 && int(s.devVolSig.Peek()) != s.deviceVol {
		s.devVolSig.Set(float64(s.deviceVol))
	}
}

func (s *pluginSurfaceSession) syncTouchSignals() {
	if s.touchLocalSig != nil && s.touchLocalSig.Peek() != s.touchFeedback {
		s.touchLocalSig.Set(s.touchFeedback)
	}
	if s.touchDeviceSig != nil && s.touchDeviceSig.Peek() != s.showDeviceTouches {
		s.touchDeviceSig.Set(s.showDeviceTouches)
	}
}

func (s *pluginSurfaceSession) stopVolumeTimers() {
	s.volMu.Lock()
	if s.macVolTimer != nil {
		s.macVolTimer.Stop()
		s.macVolTimer = nil
	}
	if s.devVolTimer != nil {
		s.devVolTimer.Stop()
		s.devVolTimer = nil
	}
	s.volMu.Unlock()
}

func (s *pluginSurfaceSession) ensureFoldAngleSig() *ui.Signal[float64] {
	if s.foldAngleSig == nil {
		s.foldAngleSig = ui.NewSignal(s.foldAngle)
	}
	return s.foldAngleSig
}

func (s *pluginSurfaceSession) ensureFoldPoseSig() *ui.Signal[string] {
	if s.foldPoseSig == nil {
		s.foldPoseSig = ui.NewSignal(cmp.Or(s.foldPose, foldPoseForSideAndAngle(s.foldSide, s.foldAngle)))
	}
	return s.foldPoseSig
}

func (s *pluginSurfaceSession) ensureFoldSideSig() *ui.Signal[string] {
	if s.foldSideSig == nil {
		initSide := s.foldSide
		if initSide == "" {
			if s.foldInner || s.foldPose == "open" || s.foldPose == "half" || s.foldAngle >= foldSwitchInnerDeg {
				initSide = "inner"
			} else {
				initSide = "cover"
			}
		}
		s.foldSide = initSide
		s.foldSideSig = ui.NewSignal(initSide)
	}
	return s.foldSideSig
}

func (s *pluginSurfaceSession) ensureFoldAxisSig() *ui.Signal[string] {
	if s.foldAxisSig == nil {
		s.foldAxisSig = ui.NewSignal(cmp.Or(s.foldAxis, "vertical"))
	}
	return s.foldAxisSig
}

func (s *pluginSurfaceSession) ensureFoldPctSig() *ui.Signal[int] {
	if s.foldPctSig == nil {
		s.foldPctSig = ui.NewSignal(int(math.Round(clampFoldAngle(s.foldAngle) / 180 * 100)))
	}
	return s.foldPctSig
}

func (s *pluginSurfaceSession) ensureFoldInnerReadySig() *ui.Signal[bool] {
	if s.foldInnerReadySig == nil {
		s.foldInnerReadySig = ui.NewSignal(s.foldBmpA != nil && s.foldBmpB != nil)
	}
	return s.foldInnerReadySig
}

func (s *pluginSurfaceSession) ensureFoldCoverReadySig() *ui.Signal[bool] {
	if s.foldCoverReadySig == nil {
		s.foldCoverReadySig = ui.NewSignal(s.foldCoverBmp != nil)
	}
	return s.foldCoverReadySig
}

func (s *pluginSurfaceSession) ensureFoldHoverSig() *ui.Signal[bool] {
	if s.foldHoverSig == nil {
		s.foldHoverSig = ui.NewSignal(false)
	}
	return s.foldHoverSig
}

func (s *pluginSurfaceSession) ensureFoldPeekSig() *ui.Signal[bool] {
	if s.foldPeekSig == nil {
		s.foldPeekSig = ui.NewSignal(false)
	}
	return s.foldPeekSig
}

func (s *pluginSurfaceSession) ensureFoldHoverBtnSig() *ui.Signal[string] {
	if s.foldHoverBtnSig == nil {
		s.foldHoverBtnSig = ui.NewSignal("")
	}
	return s.foldHoverBtnSig
}

func (s *pluginSurfaceSession) ensureFoldSliderDragSig() *ui.Signal[bool] {
	if s.foldSliderDragSig == nil {
		s.foldSliderDragSig = ui.NewSignal(false)
	}
	return s.foldSliderDragSig
}

func (s *pluginSurfaceSession) syncFoldSignals() {
	if s.foldAngleSig != nil && math.Abs(s.foldAngleSig.Peek()-s.foldAngle) >= 0.25 {
		s.foldAngleSig.Set(s.foldAngle)
	}
	side := s.foldSide
	if side == "" {
		if s.foldInner || s.foldPose == "open" || s.foldPose == "half" {
			side = "inner"
		} else {
			side = "cover"
		}
		s.foldSide = side
	}
	if s.foldSideSig != nil && s.foldSideSig.Peek() != side {
		s.foldSideSig.Set(side)
	}
	pose := cmp.Or(s.foldPose, foldPoseForSideAndAngle(side, s.foldAngle))
	if s.foldPoseSig != nil && s.foldPoseSig.Peek() != pose {
		s.foldPoseSig.Set(pose)
	}
	pct := int(math.Round(clampFoldAngle(s.foldAngle) / 180 * 100))
	if s.foldPctSig != nil && s.foldPctSig.Peek() != pct {
		s.foldPctSig.Set(pct)
	}
	axis := cmp.Or(s.foldAxis, "vertical")
	if s.foldAxisSig != nil && s.foldAxisSig.Peek() != axis {
		s.foldAxisSig.Set(axis)
	}
	s.setFoldVisualAngle(s.foldAngle, "preset")
}

func (s *pluginSurfaceSession) ensureFoldTargetSig() *ui.Signal[foldAngleTarget] {
	if s.foldTargetSig == nil {
		s.foldTargetSig = ui.NewSignal(foldAngleTarget{angle: s.foldAngle, mode: "jump"})
	}
	return s.foldTargetSig
}

func (s *pluginSurfaceSession) setFoldVisualAngle(angle float64, mode string) {
	if s == nil {
		return
	}
	clamped := clampFoldAngle(angle)
	mode = cmp.Or(mode, "preset")
	sig := s.ensureFoldTargetSig()
	if cur := sig.Peek(); cur.seq > 0 && math.Abs(cur.angle-clamped) < 0.25 && cur.mode == mode {
		return
	}
	s.foldTargetSeq++
	sig.Set(foldAngleTarget{seq: s.foldTargetSeq, angle: clamped, mode: mode})
}

// triggerFoldShelfPeek 在点击「合盖 / 半折 / 展开」预设按钮后自动露出滑块抽屉 1s，与 Claude 桌面端一致。
func (s *pluginSurfaceSession) triggerFoldShelfPeek(owner *app) {
	if s == nil {
		return
	}
	if s.foldPeekTimer != nil {
		s.foldPeekTimer.Stop()
		s.foldPeekTimer = nil
	}
	peekSig := s.ensureFoldPeekSig()
	if !peekSig.Peek() {
		peekSig.Set(true)
	}
	s.foldPeekTimer = time.AfterFunc(1000*time.Millisecond, func() {
		owner.runOnMainQuiet(func() {
			s.foldPeekTimer = nil
			if peekSig.Peek() {
				peekSig.Set(false)
			}
		})
	})
}

// setFoldHoverPart 合并底部姿态条与上方悬浮滑块的悬停态，离开后保留 400ms 宽限（对齐 Claude 桌面端），避免跨缝回弹。
func (s *pluginSurfaceSession) setFoldHoverPart(owner *app, part string, in bool) {
	if part == "pill" {
		s.foldPillHovered = in
	} else {
		s.foldSliderHovered = in
	}
	if s.foldHoverTimer != nil {
		s.foldHoverTimer.Stop()
		s.foldHoverTimer = nil
	}
	hoverSig := s.ensureFoldHoverSig()
	if s.foldPillHovered || s.foldSliderHovered {
		if !hoverSig.Peek() {
			hoverSig.Set(true)
		}
		return
	}
	s.foldHoverTimer = time.AfterFunc(400*time.Millisecond, func() {
		owner.runOnMainQuiet(func() {
			s.foldHoverTimer = nil
			if s.foldPillHovered || s.foldSliderHovered || (s.foldSliderDragSig != nil && s.foldSliderDragSig.Peek()) {
				return
			}
			if hoverSig.Peek() {
				hoverSig.Set(false)
			}
		})
	})
}

func (s *pluginSurfaceSession) stopFoldTimers() {
	s.foldMu.Lock()
	if s.foldTimer != nil {
		s.foldTimer.Stop()
		s.foldTimer = nil
	}
	s.foldMu.Unlock()
	if s.foldHoverTimer != nil {
		s.foldHoverTimer.Stop()
		s.foldHoverTimer = nil
	}
	if s.foldPeekTimer != nil {
		s.foldPeekTimer.Stop()
		s.foldPeekTimer = nil
	}
	if s.motionFallbackTimer != nil {
		s.motionFallbackTimer.Stop()
		s.motionFallbackTimer = nil
	}
	s.pendingMotion = ""
	s.foldPillHovered = false
	s.foldSliderHovered = false
	if s.foldPeekSig != nil {
		s.foldPeekSig.Set(false)
	}
	if s.foldHoverBtnSig != nil {
		s.foldHoverBtnSig.Set("")
	}
	if s.foldSliderDragSig != nil {
		s.foldSliderDragSig.Set(false)
	}
}

func (s *pluginSurfaceSession) ensureMotionSig() *ui.Signal[surfaceMotionEvent] {
	if s.motionSig == nil {
		s.motionSig = ui.NewSignal(surfaceMotionEvent{})
	}
	return s.motionSig
}

// triggerMotion 驱动视频画布 60fps 合成层过渡动画（折叠 3D 翻页 / 90° 旋转），并为等待帧切换的起势设置自动回正兜底。
func (s *pluginSurfaceSession) triggerMotion(owner *app, kind, axis string) {
	if s == nil {
		return
	}
	if s.motionFallbackTimer != nil {
		s.motionFallbackTimer.Stop()
		s.motionFallbackTimer = nil
	}
	resolvedAxis := cmp.Or(axis, s.foldAxis, "vertical")
	s.motionSeq++
	seq := s.motionSeq
	s.ensureMotionSig().Set(surfaceMotionEvent{
		seq:  seq,
		kind: kind,
		axis: resolvedAxis,
	})

	var pending string
	var fallbackDelay time.Duration
	switch kind {
	case "unfold_start":
		pending = "unfold"
		fallbackDelay = 1600 * time.Millisecond
	case "fold_start":
		pending = "fold"
		fallbackDelay = 1600 * time.Millisecond
	case "rotate_start":
		pending = "rotate"
		fallbackDelay = 650 * time.Millisecond
	default:
		s.pendingMotion = ""
		s.pendingMotionUntil = time.Time{}
		return
	}
	s.pendingMotion = pending
	s.pendingMotionAxis = resolvedAxis
	s.pendingMotionUntil = time.Now().Add(fallbackDelay + 400*time.Millisecond)
	s.motionFallbackTimer = time.AfterFunc(fallbackDelay, func() {
		owner.runOnMainQuiet(func() {
			if s.motionSeq != seq || s.pendingMotion == "" {
				return
			}
			s.pendingMotion = ""
			s.motionFallbackTimer = nil
			s.triggerMotion(owner, "settle_neutral", resolvedAxis)
		})
	})
}

// foldAxisForFrame 按当前亮屏（内屏/外屏）与帧宽高立即推导铰链折轴方向，
// 使旋转或内外屏切换当帧即同步 3D 拆分轴与底部三按钮方向图标，不等待 1s 遥测。
func foldAxisForFrame(inner bool, w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	if inner {
		if w >= h {
			return "vertical"
		}
		return "horizontal"
	}
	if h >= w {
		return "vertical"
	}
	return "horizontal"
}

func (s *pluginSurfaceSession) onFrameDimensionChanged(owner *app, prevW, prevH int) {
	if s == nil || prevW <= 0 || prevH <= 0 || (s.frameW == prevW && s.frameH == prevH) {
		return
	}
	now := time.Now()
	if s.pendingMotion != "" && now.Before(s.pendingMotionUntil) {
		pending := s.pendingMotion
		s.pendingMotion = ""
		if pending == "rotate" {
			s.triggerMotion(owner, "rotate_settled", s.foldAxis)
		}
		return
	}
	// 非折叠屏的外部横竖屏切换仍播 90° 落位动画；折叠屏内外屏切换由连续 3D 铰链承接，避免与旋转动画叠撞。
	if !s.foldable && s.frameW == prevH && s.frameH == prevW {
		s.triggerMotion(owner, "rotate_settled", s.foldAxis)
	}
}

func (s *pluginSurfaceSession) detached() bool {
	return s != nil && s.detachedWin != nil
}

func (s *pluginSurfaceSession) invalidate(owner *app) {
	if s == nil {
		return
	}
	if s.detachedWin != nil && s.detachedWin.win != nil {
		owner.invalidateWin(s.detachedWin.win)
		return
	}
	if owner != nil {
		owner.invalidateWin(owner.win)
	}
}

// repaint 仅重绘已挂载画布位图与窗口，避免 60fps SHM 推帧触发视图树重建。
func (s *pluginSurfaceSession) repaint(owner *app) {
	if s == nil {
		return
	}
	if s.screenRef != (ui.Element{}) {
		s.screenRef.Repaint()
	}
	if s.foldRefA != (ui.Element{}) {
		s.foldRefA.Repaint()
	}
	if s.foldRefB != (ui.Element{}) {
		s.foldRefB.Repaint()
	}
	if s.foldCoverRef != (ui.Element{}) {
		s.foldCoverRef.Repaint()
	}
	if s.detachedWin != nil && s.detachedWin.win != nil {
		s.detachedWin.win.Invalidate()
		return
	}
	if owner != nil && owner.win != nil {
		owner.win.Invalidate()
	}
}

func (s *pluginSurfaceSession) setStatus(msg string) {
	s.status = msg
	s.statusUntil = time.Now().Add(3 * time.Second)
}

func (s *pluginSurfaceSession) closeResources() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancel := s.cancel
	conn := s.conn
	ring := s.ring
	clipOff := s.clipOff
	s.cancel = nil
	s.conn = nil
	s.ring = nil
	s.clipOff = nil
	s.mu.Unlock()
	s.stopInputQueue()
	s.stopVolumeTimers()
	s.stopFoldTimers()
	s.stopAITimers()
	if clipOff != nil {
		clipOff()
	}
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	if ring != nil {
		_ = ring.Close()
	}
	s.buf.Reset()
	s.frameScheduled.Store(false)
	s.mu.Lock()
	s.lastFrame = nil
	s.lastNV12 = nil
	s.foldBufA = nil
	s.foldBufB = nil
	s.foldCoverBuf = nil
	s.bitmap = nil
	s.foldBmpA = nil
	s.foldBmpB = nil
	s.foldCoverBmp = nil
	s.mu.Unlock()
}

func (s *pluginSurfaceSession) startInputQueue(owner *app) {
	s.inputMu.Lock()
	s.inputClosed = false
	s.inputQueue = nil
	s.inputGen++
	gen := s.inputGen
	if s.inputCond == nil {
		s.inputCond = sync.NewCond(&s.inputMu)
	}
	s.inputCond.Broadcast()
	s.inputMu.Unlock()
	go func() {
		for {
			s.inputMu.Lock()
			for len(s.inputQueue) == 0 && !s.inputClosed && s.inputGen == gen {
				s.inputCond.Wait()
			}
			if s.inputClosed || s.inputGen != gen {
				s.inputMu.Unlock()
				return
			}
			in := s.inputQueue[0]
			s.inputQueue = s.inputQueue[1:]
			s.inputMu.Unlock()

			s.mu.Lock()
			sid := s.sessionID
			pid := s.pluginID
			conn := s.conn
			closed := s.closed
			s.mu.Unlock()
			if sid == "" || closed {
				continue
			}
			in.SessionID = sid
			// 优先复用 pluginSurfaceOpen 已鉴权的画布专属长连接流式发送输入，消除每事件新建 UNIX socket 短连接；
			// 超大载荷（如大图片粘贴）或连接不可用时自动回落常规 RPC。
			sentStream := false
			if conn != nil {
				if line, merr := json.Marshal(in); merr == nil && len(line) < 1<<20 {
					line = append(line, '\n')
					if _, werr := conn.Write(line); werr == nil {
						sentStream = true
					}
				}
			}
			if !sentStream {
				s.mu.Lock()
				stillClosed := s.closed
				s.mu.Unlock()
				if stillClosed {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = owner.baseClient().Call(ctx, "plugin.surfaceInput", map[string]any{
					"pluginId": pid,
					"input":    in,
				}, nil)
				cancel()
			}
		}
	}()
}

func (s *pluginSurfaceSession) stopInputQueue() {
	s.inputMu.Lock()
	s.inputClosed = true
	s.inputGen++
	s.inputQueue = nil
	if s.inputCond != nil {
		s.inputCond.Broadcast()
	}
	s.inputMu.Unlock()
}

func (s *pluginSurfaceSession) enqueueInput(in plugin.SurfaceInput) {
	s.inputMu.Lock()
	if s.inputClosed {
		s.inputMu.Unlock()
		return
	}
	// 高频 touch/move 合并同指针最新位置，避免积压拖慢响应。
	if in.Kind == "touch" && in.Action == "move" && len(s.inputQueue) > 0 {
		last := &s.inputQueue[len(s.inputQueue)-1]
		if last.Kind == "touch" && last.Action == "move" && last.PointerID == in.PointerID {
			*last = in
			s.inputMu.Unlock()
			return
		}
	}
	if len(s.inputQueue) > 128 {
		s.inputQueue = s.inputQueue[len(s.inputQueue)-64:]
	}
	s.inputQueue = append(s.inputQueue, in)
	if s.inputCond != nil {
		s.inputCond.Signal()
	}
	s.inputMu.Unlock()
}

// classifyFoldFrame 在 SHM 新帧到达瞬间判定该帧属于内屏还是外屏：
// 优先匹配已观测到的内外屏分辨率（含 90° 旋转互换），首次跨越面板时若非 90° 互换则立刻翻转 foldInner，
// 彻底杜绝滑块快速跨过 25° 时将外屏误拆成双半页 3D 折叠。
func (s *pluginSurfaceSession) classifyFoldFrame(w, h, prevW, prevH int) bool {
	if s == nil || !s.foldable || w <= 0 || h <= 0 {
		return false
	}
	matchDims := func(rw, rh int) bool {
		return rw > 0 && rh > 0 && ((w == rw && h == rh) || (w == rh && h == rw))
	}
	if matchDims(s.foldInnerW, s.foldInnerH) {
		return true
	}
	if matchDims(s.foldCoverW, s.foldCoverH) {
		return false
	}
	if prevW > 0 && prevH > 0 && (w != prevW || h != prevH) {
		isRot := w == prevH && h == prevW
		if !isRot {
			return !s.foldInner
		}
	}
	return s.foldInner
}

// pullFrame 仅在主线程调用，确保 CopyFrameFromSHM 的双缓冲切换与 ui.Bitmap.Update / UpdateYUV / Paint 完全串行无竞态。
func (s *pluginSurfaceSession) pullFrame() bool {
	updated, _ := s.pullFrameEx()
	return updated
}

func (s *pluginSurfaceSession) pullFrameEx() (updated bool, contested bool) {
	if s == nil {
		return false, false
	}
	s.mu.Lock()
	ring := s.ring
	s.mu.Unlock()
	if ring == nil {
		return false, false
	}
	img, nv12, meta, ok, cont, err := s.buf.CopyFrameFromSHM(ring)
	if err != nil || !ok {
		return false, cont
	}
	if meta.Format == plugin.FrameFormatNV12 {
		if nv12 == nil {
			return false, false
		}
		if s.foldable {
			img = nv12.ToRGBA(nil)
		} else {
			s.lastNV12 = nv12
			s.lastFrame = nil
			s.frameW = meta.Width
			s.frameH = meta.Height
			if s.bitmap == nil {
				// mygo 无 NewBitmapYUV 构造函数，须先用 1×1 占位图初始化底层 scene.Image 再切换为 YUV Surface。
				s.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
			}
			s.bitmap.UpdateYUV(&ui.YUVImage{
				Format:    ui.NV12,
				Width:     nv12.Width,
				Height:    nv12.Height,
				Planes:    [3][]byte{nv12.YPlane(), nv12.UVPlane()},
				Strides:   [3]int{nv12.YStride, nv12.UVStride},
				Matrix:    ui.YUVMatrix(nv12.Matrix),
				FullRange: nv12.FullRange,
			})
			return true, false
		}
	}
	if img == nil {
		return false, false
	}
	prevW, prevH := s.frameW, s.frameH
	s.lastNV12 = nil
	s.lastFrame = img
	s.frameW = meta.Width
	s.frameH = meta.Height
	if s.bitmap == nil {
		s.bitmap = ui.NewBitmap(img)
	} else if !s.foldable {
		// 折叠屏走双半页/外屏独立纹理，跳过无用的整帧 s.bitmap 纹理上传（省去 4.6MB/帧 主线程开销）。
		s.bitmap.Update(img)
	}
	if s.foldable {
		isInner := s.classifyFoldFrame(meta.Width, meta.Height, prevW, prevH)
		s.foldInner = isInner
		s.foldMu.Lock()
		suppressFoldEcho := time.Now().Before(s.foldDraggingUntil)
		s.foldMu.Unlock()
		frameAxis := foldAxisForFrame(isInner, meta.Width, meta.Height)
		// 仅在首帧初始化或非折叠保护期的真实 90° 同屏旋转时同步折轴；
		// 折叠/展开瞬间的唤醒过渡帧绝不翻转折轴，杜绝「错轴巨框乱飞」。
		isPureRotate := prevW > 0 && prevH > 0 && meta.Width == prevH && meta.Height == prevW
		if frameAxis != "" && (s.foldAxis == "" || (!suppressFoldEcho && isPureRotate && frameAxis != s.foldAxis)) {
			s.foldAxis = frameAxis
			if s.foldAxisSig != nil {
				s.foldAxisSig.Set(frameAxis)
			}
			// 切轴后旧朝向缓存的半页/外屏纹理不再匹配，立即标记待刷新避免横竖半屏错位拉伸。
			if s.foldInnerReadySig != nil {
				s.foldInnerReadySig.Set(s.foldBmpA != nil && s.foldBmpB != nil && s.foldSplitAxis == frameAxis)
			}
			if s.foldCoverReadySig != nil {
				s.foldCoverReadySig.Set(s.foldCoverBmp != nil && s.foldCoverAxis == frameAxis)
			}
		}
		// 折叠保护期内若模拟器吐出与锁定折轴不符的瞬态唤醒帧，不污染当前轴纹理缓存；
		// 同时冻结退场面板缓存，并在跨屏/切姿态过渡窗口（1.4s）内跳过 iOS 背光淡入期偏暗帧（< 98.5%）
		// 以及进入半折 130° 时左半屏高斯模糊过渡帧（清晰度 < 90%），彻底消除动画结束瞬间的闪烁。
		acceptFrame := !suppressFoldEcho || s.foldAxis == "" || frameAxis == "" || frameAxis == s.foldAxis
		outgoingPanel := suppressFoldEcho && s.foldSide != "" && ((s.foldSide == "inner") != isInner)
		curAxis := cmp.Or(s.foldAxis, "vertical")
		inWakeFade := !s.foldFlipAt.IsZero() && time.Since(s.foldFlipAt) < 1400*time.Millisecond
		if isInner {
			s.foldInnerW, s.foldInnerH = meta.Width, meta.Height
			hasCached := s.foldBmpA != nil && s.foldBmpB != nil && s.foldSplitAxis == curAxis
			skipDim := hasCached && isFoldInnerTransitionArtifact(img, curAxis, s.foldInnerLumaA, s.foldInnerLumaB, s.foldInnerSharpA, s.foldInnerSharpB, inWakeFade)
			if acceptFrame && !outgoingPanel && !skipDim {
				// 过渡窗内冻结稳态亮度与边缘清晰度基准，防止多帧渐暗/渐糊（半折 130° 左半屏高斯模糊）逐帧拉低基准绕过过滤。
				if !inWakeFade || (s.foldInnerLumaA < 6 && s.foldInnerLumaB < 6) {
					if la, lb := rgbaHalfLumas(img, curAxis); la >= 6 && lb >= 6 {
						s.foldInnerLumaA, s.foldInnerLumaB = la, lb
					}
					if sa, sb := rgbaHalfSharpness(img, curAxis); sa > 0 || sb > 0 {
						s.foldInnerSharpA, s.foldInnerSharpB = sa, sb
					}
				}
				s.syncFoldHalfBitmaps()
			}
		} else {
			s.foldCoverW, s.foldCoverH = meta.Width, meta.Height
			hasCached := s.foldCoverBmp != nil && s.foldCoverAxis == curAxis
			skipDim := hasCached && isFoldWakeDimFrame(img, s.foldCoverLuma, inWakeFade)
			if acceptFrame && !outgoingPanel && !skipDim {
				if !inWakeFade || s.foldCoverLuma < 6 {
					if luma := rgbaMeanLuma(img); luma >= 6 {
						s.foldCoverLuma = luma
					}
				}
				s.syncFoldCoverBitmap(img)
			}
		}
	}
	return true, false
}

func (s *pluginSurfaceSession) syncFoldCoverBitmap(img *image.RGBA) {
	if s == nil || img == nil {
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 1 || h < 1 {
		return
	}
	// 拷贝至独立缓冲，避免 SHM 双缓冲槽复用时覆盖已缓存的外屏画面。
	if s.foldCoverBuf == nil || s.foldCoverBuf.Bounds().Dx() != w || s.foldCoverBuf.Bounds().Dy() != h {
		s.foldCoverBuf = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	if s.foldCoverBuf.Stride == img.Stride {
		copy(s.foldCoverBuf.Pix, img.Pix[:h*img.Stride])
	} else {
		rowBytes := w * 4
		for y := 0; y < h; y++ {
			copy(s.foldCoverBuf.Pix[y*s.foldCoverBuf.Stride:y*s.foldCoverBuf.Stride+rowBytes], img.Pix[y*img.Stride:y*img.Stride+rowBytes])
		}
	}
	s.foldCoverAxis = cmp.Or(foldAxisForFrame(false, w, h), s.foldAxis, "vertical")
	if s.foldCoverBmp == nil {
		s.foldCoverBmp = ui.NewBitmap(s.foldCoverBuf)
	} else {
		s.foldCoverBmp.Update(s.foldCoverBuf)
	}
	if s.foldCoverReadySig != nil {
		s.foldCoverReadySig.Set(s.foldCoverAxis == cmp.Or(s.foldAxis, "vertical"))
	}
}

// syncFoldHalfBitmaps 在折叠屏内屏帧到达时将当前帧拆分为左右（竖折）或上下（横折）两张复用位图，
// 供两块独立 3D 透视铰链面板以 120fps 实时折合渲染；绝不覆盖外屏缓存位图。
func (s *pluginSurfaceSession) syncFoldHalfBitmaps() {
	if s == nil || !s.foldable || !s.foldInner || s.lastFrame == nil {
		return
	}
	img := s.lastFrame
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 2 || h < 2 {
		return
	}
	axis := cmp.Or(foldAxisForFrame(true, w, h), s.foldAxis, "vertical")
	s.foldSplitAxis = axis
	if axis == "horizontal" {
		h1 := h / 2
		h2 := h - h1
		if s.foldBufA == nil || s.foldBufA.Bounds().Dx() != w || s.foldBufA.Bounds().Dy() != h1 {
			s.foldBufA = image.NewRGBA(image.Rect(0, 0, w, h1))
		}
		if s.foldBufB == nil || s.foldBufB.Bounds().Dx() != w || s.foldBufB.Bounds().Dy() != h2 {
			s.foldBufB = image.NewRGBA(image.Rect(0, 0, w, h2))
		}
		splitOff := h1 * img.Stride
		copy(s.foldBufA.Pix, img.Pix[:splitOff])
		copy(s.foldBufB.Pix, img.Pix[splitOff:splitOff+h2*img.Stride])
	} else {
		w1 := w / 2
		w2 := w - w1
		if s.foldBufA == nil || s.foldBufA.Bounds().Dx() != w1 || s.foldBufA.Bounds().Dy() != h {
			s.foldBufA = image.NewRGBA(image.Rect(0, 0, w1, h))
		}
		if s.foldBufB == nil || s.foldBufB.Bounds().Dx() != w2 || s.foldBufB.Bounds().Dy() != h {
			s.foldBufB = image.NewRGBA(image.Rect(0, 0, w2, h))
		}
		rowBytesA := w1 * 4
		rowBytesB := w2 * 4
		for y := 0; y < h; y++ {
			srcRow := img.Pix[y*img.Stride:]
			copy(s.foldBufA.Pix[y*s.foldBufA.Stride:y*s.foldBufA.Stride+rowBytesA], srcRow[:rowBytesA])
			copy(s.foldBufB.Pix[y*s.foldBufB.Stride:y*s.foldBufB.Stride+rowBytesB], srcRow[rowBytesA:rowBytesA+rowBytesB])
		}
	}
	if s.foldBmpA == nil {
		s.foldBmpA = ui.NewBitmap(s.foldBufA)
	} else {
		s.foldBmpA.Update(s.foldBufA)
	}
	if s.foldBmpB == nil {
		s.foldBmpB = ui.NewBitmap(s.foldBufB)
	} else {
		s.foldBmpB.Update(s.foldBufB)
	}
	if s.foldInnerReadySig != nil {
		s.foldInnerReadySig.Set(s.foldSplitAxis == cmp.Or(s.foldAxis, "vertical"))
	}
}

func (a *app) deviceDockWidth() float32 {
	owner := a.windowOwner()
	if owner.pluginDev.dockDrag.start != 0 {
		return owner.pluginDev.dockDrag.width
	}
	w := owner.state.SurfaceDockWidth
	if w <= 0 {
		w = owner.state.AndroidDockWidth
	}
	if w <= 0 {
		return deviceDockDefault()
	}
	return min(max(w, deviceDockMin()), deviceDockMax())
}

func (a *app) allPluginSurfaces() []*pluginSurfaceSession {
	owner := a.windowOwner()
	st := &owner.pluginDev
	var out []*pluginSurfaceSession
	if st.docked != nil {
		out = append(out, st.docked)
	}
	for _, slot := range st.detached {
		if slot != nil && slot.sess != nil {
			out = append(out, slot.sess)
		}
	}
	return out
}

func (a *app) findPluginSurfaceByDevice(pluginID, deviceID string) *pluginSurfaceSession {
	for _, s := range a.allPluginSurfaces() {
		if s.pluginID == pluginID && strings.EqualFold(s.deviceID, deviceID) {
			return s
		}
	}
	return nil
}

func (a *app) invalidateDetachedPluginWindows() {
	owner := a.windowOwner()
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.win != nil {
			slot.win.Invalidate()
		}
	}
}

func (a *app) findPluginSurfaceBySessionID(sessionID string) *pluginSurfaceSession {
	owner := a.windowOwner()
	st := &owner.pluginDev
	st.mu.RLock()
	defer st.mu.RUnlock()
	if st.docked != nil {
		st.docked.mu.Lock()
		match := st.docked.sessionID == sessionID
		st.docked.mu.Unlock()
		if match {
			return st.docked
		}
	}
	for _, slot := range st.detached {
		if slot != nil && slot.sess != nil {
			slot.sess.mu.Lock()
			match := slot.sess.sessionID == sessionID
			slot.sess.mu.Unlock()
			if match {
				return slot.sess
			}
		}
	}
	return nil
}

// onPluginSurfaceFrame 在 plugin.subscribe 读协程中被调用，使用 atomic.Bool 合帧将最新帧拉取与位图更新调度回主线程，
// 避免高频帧在主线程队列积压；若 Seqlock 争用耗尽则主动补排一次重试防静止丢末帧。
func (a *app) onPluginSurfaceFrame(sig plugin.FrameSignal) {
	owner := a.windowOwner()
	target := owner.findPluginSurfaceBySessionID(sig.SessionID)
	if target != nil {
		target.scheduleFramePull(owner)
	}
}

func (s *pluginSurfaceSession) scheduleFramePull(owner *app) {
	if s == nil || owner == nil || !s.frameScheduled.CompareAndSwap(false, true) {
		return
	}
	owner.runOnMainQuiet(func() {
		// 无条件优先复位，避免关闭/早退分支卡死 frameScheduled 导致重连冻屏。
		s.frameScheduled.Store(false)
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		hadBitmap := s.bitmap != nil
		prevW, prevH := s.frameW, s.frameH
		updated, contested := s.pullFrameEx()
		if updated {
			sizeChanged := s.frameW != prevW || s.frameH != prevH
			if sizeChanged {
				s.onFrameDimensionChanged(owner, prevW, prevH)
			}
			if s.detached() && (sizeChanged || s.fittedFrameW != s.frameW || s.fittedFrameH != s.frameH) {
				owner.fitPluginSurfaceWindow(s, false)
			}
			if !hadBitmap {
				s.invalidate(owner)
			} else if s.foldable || sizeChanged {
				s.repaint(owner)
			}
		} else if contested {
			s.scheduleFramePull(owner)
		}
	})
}

func (a *app) onPluginSurfaceState(st plugin.SurfaceState) {
	owner := a.windowOwner()
	target := owner.findPluginSurfaceBySessionID(st.SessionID)
	if target == nil {
		return
	}
	owner.runOnMainQuiet(func() {
		needFullInvalidate := false
		if st.FPS != nil {
			target.fps = *st.FPS
			target.hasFPS = true
		} else if st.Disconnected {
			target.fps = 0
			target.hasFPS = false
		}
		if st.Width > 0 && st.Height > 0 {
			sizeChanged := target.frameW != st.Width || target.frameH != st.Height
			target.frameW = st.Width
			target.frameH = st.Height
			if sizeChanged && target.detached() {
				owner.fitPluginSurfaceWindow(target, false)
			}
		}
		if st.ScreenState != "" && target.screenState != st.ScreenState {
			target.screenState = st.ScreenState
		}
		if st.DisplayOff != nil {
			target.displayOff = *st.DisplayOff
		}
		if st.AudioOn != nil {
			target.audioOn = *st.AudioOn
		}
		if st.AudioVolume != nil {
			target.audioVolume = *st.AudioVolume
		}
		if st.AudioError != nil {
			target.audioErr = *st.AudioError
		}
		if st.DeviceVolume != nil {
			target.deviceVol = *st.DeviceVolume
		}
		if st.DeviceVolumeMax != nil {
			target.deviceVolMax = *st.DeviceVolumeMax
		}
		target.syncAudioSignals()
		if st.Recording != nil {
			target.recording = *st.Recording
			target.recordElapsedSec = st.RecordingElapsedSec
		}
		if st.ClipboardMode != "" {
			target.clipboardMode = st.ClipboardMode
		}
		if st.ClipboardText != "" {
			target.lastRemoteClip = st.ClipboardText
			target.lastRemoteAt = time.Now()
			mygo.Clipboard.WriteText(st.ClipboardText)
			target.setStatus(L().DeviceClipboardSynced())
		}
		if st.TouchFeedback != nil {
			target.touchFeedback = *st.TouchFeedback
		}
		if st.ShowDeviceTouches != nil {
			target.showDeviceTouches = *st.ShowDeviceTouches
		}
		target.syncTouchSignals()
		if st.ProxyActive != nil {
			target.proxyActive = *st.ProxyActive
		}
		if st.SettingsNeedReconnect != nil {
			target.settingsNeedReconnect = *st.SettingsNeedReconnect
		}
		if st.QualityFallback != "" {
			target.qualityFallback = st.QualityFallback
		}
		if st.EncoderName != "" {
			target.encoderName = st.EncoderName
		}
		if st.Foldable != nil {
			prevFoldable := target.foldable
			target.foldable = *st.Foldable
			if prevFoldable != target.foldable && target.detached() {
				owner.fitPluginSurfaceWindow(target, true)
			}
		}
		target.foldMu.Lock()
		suppressFoldEcho := time.Now().Before(target.foldDraggingUntil)
		target.foldMu.Unlock()
		if !suppressFoldEcho {
			if st.FoldAxis != "" && target.foldAxis != st.FoldAxis {
				target.foldAxis = st.FoldAxis
				if target.foldAxisSig != nil {
					target.foldAxisSig.Set(st.FoldAxis)
				}
				if target.foldInnerReadySig != nil {
					target.foldInnerReadySig.Set(target.foldBmpA != nil && target.foldBmpB != nil && target.foldSplitAxis == st.FoldAxis)
				}
				if target.foldCoverReadySig != nil {
					target.foldCoverReadySig.Set(target.foldCoverBmp != nil && target.foldCoverAxis == st.FoldAxis)
				}
				if target.lastFrame != nil && target.foldInner {
					target.syncFoldHalfBitmaps()
				}
			}
			// 外屏微启态停驻时（foldSide == "cover"）忽略模拟器静默回传的 closed/0°，避免松手 1.2s 后滑块意外弹回 0%。
			keepCoverAjar := target.foldSide == "cover" && st.FoldPose == "closed" && (st.FoldAngle == nil || *st.FoldAngle == 0)
			if !keepCoverAjar {
				if st.FoldPose != "" {
					target.foldPose = st.FoldPose
					if st.FoldPose != "closed" {
						target.foldSide = "inner"
					} else {
						target.foldSide = "cover"
					}
					if target.lastFrame == nil {
						target.foldInner = target.foldSide == "inner"
					}
				}
				if st.FoldAngle != nil {
					target.foldAngle = *st.FoldAngle
				}
				target.syncFoldSignals()
			}
		}
		if st.AIActive != nil {
			if !*st.AIActive {
				if target.aiActive {
					target.clearAIPointer()
				}
			} else {
				target.aiActive = true
				target.scheduleAIIdleClear(owner, pluginAIIdleTimeout)
			}
		}
		if st.Throttle != nil {
			target.throttleActive = st.Throttle.Active
			target.throttlePreset = st.Throttle.Preset
			target.throttleDownKBps = st.Throttle.DownKBps
			target.throttleUpKBps = st.Throttle.UpKBps
			target.throttleLatency = st.Throttle.LatencyMs
			target.throttleJitter = st.Throttle.JitterMs
			target.throttleDropPct = st.Throttle.DropPct
			target.throttleOffline = st.Throttle.Offline
			target.throttleUpstream = st.Throttle.Upstream
			target.throttleDownRate = st.Throttle.DownRateBps
			target.throttleUpRate = st.Throttle.UpRateBps
			target.throttleConns = st.Throttle.ActiveConns
		}
		bannerChanged := false
		if st.ActionBanner != nil {
			var next *plugin.SurfaceBanner
			if st.ActionBanner.Text != "" {
				cp := *st.ActionBanner
				next = &cp
			}
			prev := target.actionBanner
			if (prev == nil) != (next == nil) || (prev != nil && next != nil && *prev != *next) {
				bannerChanged = true
			}
			target.actionBanner = next
		}
		if bannerChanged {
			if tool := owner.pluginDev.tool; tool != nil && tool.kind == "runner" && tool.deviceID == target.deviceID && !tool.busy {
				owner.reloadRunnerToolPassive(tool)
			}
		}
		if st.BusyMessage != "" || target.busyMessage != "" {
			target.busyMessage = st.BusyMessage
			target.busyProgress = st.BusyProgress
			target.canCancelBusy = st.CanCancel
		}
		if st.StatusMessage != "" {
			target.setStatus(st.StatusMessage)
		}
		if st.Disconnected {
			if !target.disconnected {
				needFullInvalidate = true
			}
			target.disconnected = true
			if st.Error != "" {
				target.err = errtext.Message(st.Error)
			}
		}
		target.bumpState(owner)
		if needFullInvalidate {
			target.invalidate(owner)
		}
	})
}

func (a *app) onPluginSurfaceCursor(cur plugin.SurfaceCursor) {
	owner := a.windowOwner()
	target := owner.findPluginSurfaceBySessionID(cur.SessionID)
	if target == nil {
		return
	}
	owner.runOnMainQuiet(func() {
		if cur.Kind == "clear" {
			target.clearAIPointer()
			target.bumpState(owner)
			return
		}
		cp := cur
		target.aiActive = true
		target.aiCursor = &cp
		target.aiCursorActive = true
		target.aiCursorGen++
		gen := target.aiCursorGen
		target.aiCursorSeq++
		if target.aiCursorSig != nil {
			target.aiCursorSig.Set(target.aiCursorSeq)
		}

		// 动作执行完毕后将光标转入半透明驻留态（模仿 DroidMirror paused 态），连续 12s 无新 AI 指令则自动退出 AI 控制态。
		activeDur := 650 * time.Millisecond
		if cur.Kind == "swipe" || cur.Kind == "press" {
			activeDur = time.Duration(max(180, min(cur.DurationMs, 2000)))*time.Millisecond + 450*time.Millisecond
		} else if cur.Kind == "double_tap" {
			activeDur = 800 * time.Millisecond
		}
		target.aiCursorUntil = time.Now().Add(activeDur)
		target.bumpState(owner)

		target.stopAITimers()
		target.aiPauseTimer = time.AfterFunc(activeDur, func() {
			owner.runOnMainQuiet(func() {
				if target.aiCursorGen != gen || !target.aiActive {
					return
				}
				target.aiCursorActive = false
				target.aiCursorSeq++
				if target.aiCursorSig != nil {
					target.aiCursorSig.Set(target.aiCursorSeq)
				}
				target.bumpState(owner)
			})
		})
		target.scheduleAIIdleClear(owner, activeDur+pluginAIIdleTimeout)
	})
}

func isPluginDaemonNotReadyErr(err error) bool {
	return isDialError(err) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "daemon is still starting")
}

// refreshPluginDevicesOnDaemonReady 在本机常驻进程首次就绪或断线重连后补刷尚未成功的设备列表。
func (a *app) refreshPluginDevicesOnDaemonReady() {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if (st.lastRefresh.IsZero() || st.err != "") && !st.refreshing {
		owner.refreshPluginDevices()
	}
}

// refreshPluginDevices 从本机 possed 聚合所有已启用设备插件的在线与离线设备列表。
func (a *app) refreshPluginDevices() {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote || !owner.hasDeviceProviderPlugin() {
		return
	}
	st := &owner.pluginDev
	if st.refreshing {
		return
	}
	st.refreshing = true
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		var res struct {
			Devices []plugin.DeviceInfo `json:"devices"`
		}
		err := c.Call(ctx, "plugin.devices", nil, &res)
		owner.runOnMain(func() {
			st.refreshing = false
			if err != nil {
				// 冷启动常驻进程尚未完成首轮加载且浮层未打开时，拨号/未就绪错误不闪红点。
				if !owner.loaded && !st.popOpen && isPluginDaemonNotReadyErr(err) {
					return
				}
				nextErr := errtext.Text(err)
				if st.err != nextErr || st.popOpen {
					st.err = nextErr
					owner.markDeviceDirty()
				}
				return
			}
			st.lastRefresh = time.Now()
			next := sortPluginDevices(res.Devices)
			changed := st.err != "" || !reflect.DeepEqual(st.devices, next)
			st.err = ""
			st.devices = next
			if changed || st.popOpen {
				owner.markDeviceDirty()
			}
		})
	}()
}

func sortPluginDevices(in []plugin.DeviceInfo) []plugin.DeviceInfo {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b plugin.DeviceInfo) int {
		if c := cmp.Compare(a.Platform, b.Platform); c != 0 {
			return c
		}
		if a.Connected != b.Connected {
			if a.Connected {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func readyPluginDevices(in []plugin.DeviceInfo) []plugin.DeviceInfo {
	var out []plugin.DeviceInfo
	for _, d := range in {
		if d.Connected && d.Controllable {
			out = append(out, d)
		}
	}
	return out
}

func pluginDeviceBusyKey(dev plugin.DeviceInfo) string {
	return dev.PluginID + ":" + strings.ToLower(strings.TrimSpace(dev.ID))
}

func (st *pluginDeviceState) isDeviceBusy(dev plugin.DeviceInfo) bool {
	if st == nil || len(st.busyDevices) == 0 {
		return false
	}
	return st.busyDevices[pluginDeviceBusyKey(dev)]
}

func (st *pluginDeviceState) beginDeviceBusy(dev plugin.DeviceInfo) bool {
	if st == nil {
		return false
	}
	key := pluginDeviceBusyKey(dev)
	if st.busyDevices == nil {
		st.busyDevices = map[string]bool{}
	}
	if st.busyDevices[key] {
		return false
	}
	st.busyDevices[key] = true
	return true
}

func (st *pluginDeviceState) endDeviceBusy(dev plugin.DeviceInfo) {
	if st == nil || st.busyDevices == nil {
		return
	}
	delete(st.busyDevices, pluginDeviceBusyKey(dev))
}

// closePluginResourcesForDevice 立即关闭指定设备的投屏窗口与工具面板，释放宿主侧 SHM 映射与帧缓冲内存。
func (a *app) closePluginResourcesForDevice(pluginID, deviceID string) {
	owner := a.windowOwner()
	for _, sess := range owner.allPluginSurfaces() {
		if sess != nil && sess.pluginID == pluginID && strings.EqualFold(sess.deviceID, deviceID) {
			owner.closePluginSurface(sess)
		}
	}
	if tool := owner.pluginDev.tool; tool != nil && tool.pluginID == pluginID && strings.EqualFold(tool.deviceID, deviceID) {
		owner.closePluginToolDialog()
	}
}

func (a *app) bootPluginDevice(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if !st.beginDeviceBusy(dev) {
		return
	}
	st.err = ""
	c := owner.baseClient()
	if c == nil {
		st.endDeviceBusy(dev)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		payload, _ := json.Marshal(map[string]string{"deviceId": dev.ID})
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": dev.PluginID,
			"method":   "device.boot",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			st.endDeviceBusy(dev)
			if err != nil {
				st.err = errtext.Text(err)
				owner.markDeviceDirty()
				return
			}
			owner.refreshPluginDevices()
			owner.markDeviceDirty()
		})
	}()
}

// shutdownPluginDevice 关闭运行中的模拟器并释放宿主画布与系统模拟器进程内存。
func (a *app) shutdownPluginDevice(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if !st.beginDeviceBusy(dev) {
		return
	}
	st.err = ""
	owner.closePluginResourcesForDevice(dev.PluginID, dev.ID)
	c := owner.baseClient()
	if c == nil {
		st.endDeviceBusy(dev)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		payload, _ := json.Marshal(map[string]string{"deviceId": dev.ID})
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": dev.PluginID,
			"method":   "device.shutdown",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			st.endDeviceBusy(dev)
			if err != nil {
				st.err = errtext.Text(err)
				owner.markDeviceDirty()
				return
			}
			owner.refreshPluginDevices()
			owner.markDeviceDirty()
		})
	}()
}

// disconnectPluginDevice 断开运行中的真机（USB 或无线）连接并释放投屏、Runner/scrcpy 与缓存内存。
func (a *app) disconnectPluginDevice(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if !st.beginDeviceBusy(dev) {
		return
	}
	st.err = ""
	owner.closePluginResourcesForDevice(dev.PluginID, dev.ID)
	c := owner.baseClient()
	if c == nil {
		st.endDeviceBusy(dev)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		payload, _ := json.Marshal(map[string]string{"deviceId": dev.ID, "addr": dev.ID})
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": dev.PluginID,
			"method":   "device.disconnect",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			st.endDeviceBusy(dev)
			if err != nil {
				st.err = errtext.Text(err)
				owner.markDeviceDirty()
				return
			}
			owner.refreshPluginDevices()
			owner.markDeviceDirty()
		})
	}()
}

// connectPluginDevice 重新连接已断开的 USB 真机或无线设备。
func (a *app) connectPluginDevice(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if !st.beginDeviceBusy(dev) {
		return
	}
	st.err = ""
	c := owner.baseClient()
	if c == nil {
		st.endDeviceBusy(dev)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		body := map[string]string{"deviceId": dev.ID}
		if dev.Kind == "wifi" {
			body["addr"] = dev.ID
		}
		payload, _ := json.Marshal(body)
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": dev.PluginID,
			"method":   "device.connect",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			st.endDeviceBusy(dev)
			if err != nil {
				st.err = errtext.Text(err)
				owner.markDeviceDirty()
				return
			}
			owner.refreshPluginDevices()
			owner.markDeviceDirty()
		})
	}()
}

// onPluginSurfacePresent 响应插件主动发起的 surface.present 事件，在主线程打开或聚焦对应设备的画布窗口。
func (a *app) onPluginSurfacePresent(pluginID string, req plugin.SurfacePresentEvent) {
	owner := a.windowOwner()
	if owner == nil || req.DeviceID == "" {
		return
	}
	a.runOnMain(func() {
		if owner.screenSaverBlocking() {
			return
		}
		dev := plugin.DeviceInfo{
			PluginID:     pluginID,
			Platform:     req.Platform,
			ID:           req.DeviceID,
			Name:         cmp.Or(req.Name, req.DeviceID),
			Kind:         req.Kind,
			State:        "online",
			Connected:    true,
			Controllable: true,
		}
		owner.pluginDev.mu.RLock()
		for _, d := range owner.pluginDev.devices {
			if d.PluginID == pluginID && strings.EqualFold(d.ID, req.DeviceID) {
				dev = d
				break
			}
		}
		owner.pluginDev.mu.RUnlock()
		owner.openPluginSurface(dev)
		if existing := owner.findPluginSurfaceByDevice(dev.PluginID, dev.ID); existing != nil && existing.detachedWin != nil && existing.detachedWin.win != nil {
			existing.detachedWin.win.Show()
			existing.detachedWin.win.Focus()
		} else if owner.win != nil {
			owner.win.Show()
			owner.win.Focus()
		}
	})
}

// openPluginSurface 打开或聚焦指定设备的 L3 画布会话，建立 plugin.surfaceOpen 流并经 SCM_RIGHTS 接收匿名 SHM FD。
func (a *app) openPluginSurface(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	if existing := owner.findPluginSurfaceByDevice(dev.PluginID, dev.ID); existing != nil {
		if existing.detachedWin != nil && existing.detachedWin.win != nil {
			if !owner.screenSaverBlocking() {
				existing.detachedWin.hiddenBySS = false
				if existing.detachedWin.snapped {
					owner.positionSnappedWindow(existing.detachedWin)
				}
				existing.detachedWin.win.Show()
				existing.detachedWin.win.Focus()
			} else if !existing.detachedWin.win.IsVisible() || existing.detachedWin.win.IsMinimized() {
				existing.detachedWin.hiddenBySS = true
			}
		} else {
			owner.invalidateWin(owner.win)
		}
		if !existing.loading && (existing.err != "" || existing.disconnected) {
			owner.reconnectPluginSurface(existing)
		}
		return
	}

	st := &owner.pluginDev
	if st.docked != nil {
		owner.closePluginSurface(st.docked)
	}
	// 磁吸外挂槽默认保持单台设备，避免切换设备时在主窗口右缘叠出多个完全重叠的窗口；
	// 已被用户拖出或拆分的自由独立窗不受影响。
	if owner.win != nil {
		if prevSnapped := owner.findSnappedPluginSurface(); prevSnapped != nil && prevSnapped.sess != nil {
			owner.closePluginSurface(prevSnapped.sess)
		}
	}

	stateKey := dev.StateKey
	if stateKey == "" {
		stateKey = fmt.Sprintf("%s-mirror-%s", cmp.Or(dev.Platform, "device"), dev.ID)
	}
	ctx, cancel := context.WithCancel(context.Background())
	held, holdUntil := owner.currentPluginHold(dev.PluginID, dev.ID)
	sess := &pluginSurfaceSession{
		pluginID:        dev.PluginID,
		platform:        dev.Platform,
		deviceID:        dev.ID,
		deviceName:      cmp.Or(dev.Name, dev.ID),
		deviceKind:      dev.Kind,
		stateKey:        stateKey,
		cancel:          cancel,
		loading:         true,
		manualHold:      held,
		manualHoldUntil: holdUntil,
	}
	owner.refreshPluginHolds()
	if owner.win != nil {
		owner.openPluginSurfaceWindow(sess, true)
	} else {
		st.mu.Lock()
		st.docked = sess
		st.mu.Unlock()
		owner.invalidateWin(owner.win)
	}

	owner.connectPluginSurface(ctx, sess)
}

func (a *app) reconnectPluginSurface(sess *pluginSurfaceSession) {
	if sess == nil {
		return
	}
	owner := a.windowOwner()
	sess.mu.Lock()
	oldCancel := sess.cancel
	oldConn := sess.conn
	oldRing := sess.ring
	oldClipOff := sess.clipOff
	sess.cancel = nil
	sess.conn = nil
	sess.ring = nil
	sess.clipOff = nil
	sess.sessionID = ""
	sess.closed = false
	sess.loading = true
	sess.disconnected = false
	sess.err = ""
	sess.hasFPS = false
	sess.fps = 0
	ctx, cancel := context.WithCancel(context.Background())
	sess.cancel = cancel
	sess.mu.Unlock()
	sess.clearAIPointer()
	sess.stopInputQueue()
	sess.stopVolumeTimers()
	sess.stopFoldTimers()
	if oldClipOff != nil {
		oldClipOff()
	}
	if oldCancel != nil {
		oldCancel()
	}
	if oldConn != nil {
		_ = oldConn.Close()
	}
	if oldRing != nil {
		_ = oldRing.Close()
	}
	sess.buf.Reset()
	sess.bumpState(owner)
	sess.invalidate(owner)
	owner.connectPluginSurface(ctx, sess)
}

func (a *app) connectPluginSurface(ctx context.Context, sess *pluginSurfaceSession) {
	owner := a.windowOwner()
	c := owner.baseClient()
	go func() {
		fail := func(msg string, checkClosed bool, closers ...interface{ Close() error }) {
			for _, cl := range closers {
				if cl != nil {
					_ = cl.Close()
				}
			}
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !checkClosed || !sess.closed {
					sess.loading = false
					sess.err = msg
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
		}

		openCtx, openCancel := context.WithTimeout(ctx, 25*time.Second)
		var res plugin.SurfaceOpenResult
		conn, _, err := c.Open(openCtx, "plugin.surfaceOpen", plugin.SurfaceOpenParams{
			PluginID: sess.pluginID,
			DeviceID: sess.deviceID,
		}, &res)
		openCancel()
		if err != nil {
			fail(errtext.Text(err), true)
			return
		}
		uc, ok := conn.(*net.UnixConn)
		if !ok {
			fail("surface stream is not a local unix socket", false, conn)
			return
		}
		// 发送 1 字节就绪确认后再接收 SCM_RIGHTS 匿名 SHM FD，避免与 JSON 行粘包。
		if _, err := uc.Write([]byte{'R'}); err != nil {
			fail(errtext.Text(err), true, conn)
			return
		}
		_ = uc.SetReadDeadline(time.Now().Add(5 * time.Second))
		shmFile, err := plugin.RecvFD(uc, "posse-shm")
		_ = uc.SetReadDeadline(time.Time{})
		if err != nil {
			fail(errtext.Text(err), true, conn)
			return
		}
		ring, err := plugin.OpenSHMRingFromFile(shmFile)
		if err != nil {
			fail(errtext.Text(err), true, shmFile, conn)
			return
		}

		sess.mu.Lock()
		if sess.closed || ctx.Err() != nil {
			sess.mu.Unlock()
			_ = ring.Close()
			_ = conn.Close()
			return
		}
		sess.sessionID = res.SessionID
		sess.conn = conn
		sess.ring = ring
		sess.frameScheduled.Store(false)
		sess.result = res
		sess.loading = false
		sess.err = ""
		sess.mu.Unlock()

		sess.startInputQueue(owner)

		// 所有 UI 字段更新和剪贴板全局监听器注册均切回主线程，避免与渲染线程竞态及重连泄漏。
		owner.runOnMain(func() {
			sess.mu.Lock()
			if sess.closed || ctx.Err() != nil || sess.conn != conn {
				sess.mu.Unlock()
				return
			}
			prevClip := sess.clipOff
			sess.clipOff = nil
			sess.mu.Unlock()
			if prevClip != nil {
				prevClip()
			}

			sess.disconnected = false
			sess.screenState = "normal"
			sess.audioOn = res.AudioOn
			sess.audioVolume = cmp.Or(res.AudioVolume, 100)
			sess.audioErr = ""
			if res.DeviceVolumeMax > 0 && res.DeviceVolume >= 0 {
				sess.deviceVol = res.DeviceVolume
				sess.deviceVolMax = res.DeviceVolumeMax
			} else {
				sess.deviceVol = -1
				sess.deviceVolMax = 0
			}
			sess.displayOff = res.DisplayOff
			sess.clipboardMode = cmp.Or(res.ClipboardMode, "bidirectional")
			sess.touchFeedback = res.TouchFeedback
			sess.showDeviceTouches = res.ShowDeviceTouches
			sess.proxyActive = res.ProxyActive
			sess.throttleActive = false
			sess.throttlePreset = ""
			sess.throttleDownRate = 0
			sess.throttleUpRate = 0
			sess.throttleConns = 0
			sess.encoderName = res.EncoderName
			sess.foldable = res.Foldable
			sess.foldPose = cmp.Or(res.FoldPose, foldPoseForAngle(res.FoldAngle))
			sess.foldInner = sess.foldPose != "closed"
			if sess.foldInner {
				sess.foldSide = "inner"
			} else {
				sess.foldSide = "cover"
			}
			sess.foldAngle = res.FoldAngle
			sess.foldAxis = cmp.Or(res.FoldAxis, "vertical")
			sess.foldInnerW, sess.foldInnerH = 0, 0
			sess.foldCoverW, sess.foldCoverH = 0, 0
			sess.foldFlipAt = time.Time{}
			sess.foldInnerLumaA, sess.foldInnerLumaB = 0, 0
			sess.foldInnerSharpA, sess.foldInnerSharpB = 0, 0
			sess.foldCoverLuma = 0
			if sess.lastFrame != nil {
				if sess.foldInner {
					sess.foldInnerW, sess.foldInnerH = sess.frameW, sess.frameH
					if la, lb := rgbaHalfLumas(sess.lastFrame, sess.foldAxis); la >= 6 && lb >= 6 {
						sess.foldInnerLumaA, sess.foldInnerLumaB = la, lb
					}
					sess.foldInnerSharpA, sess.foldInnerSharpB = rgbaHalfSharpness(sess.lastFrame, sess.foldAxis)
					sess.syncFoldHalfBitmaps()
				} else {
					sess.foldCoverW, sess.foldCoverH = sess.frameW, sess.frameH
					if luma := rgbaMeanLuma(sess.lastFrame); luma >= 6 {
						sess.foldCoverLuma = luma
					}
					sess.syncFoldCoverBitmap(sess.lastFrame)
				}
			}
			sess.foldMu.Lock()
			sess.foldDraggingUntil = time.Time{}
			sess.foldLastSentValid = false
			sess.foldMu.Unlock()
			if sess.foldHoverSig != nil {
				sess.foldHoverSig.Set(false)
			}
			if sess.foldPeekSig != nil {
				sess.foldPeekSig.Set(false)
			}
			sess.setFoldVisualAngle(sess.foldAngle, "jump")
			if sess.foldSideSig != nil {
				sess.foldSideSig.Set(sess.foldSide)
			}
			if sess.foldAngleSig != nil {
				sess.foldAngleSig.Set(sess.foldAngle)
			}
			if sess.foldPoseSig != nil {
				sess.foldPoseSig.Set(sess.foldPose)
			}
			if sess.foldPctSig != nil {
				sess.foldPctSig.Set(int(math.Round(clampFoldAngle(sess.foldAngle) / 180 * 100)))
			}
			if sess.foldAxisSig != nil {
				sess.foldAxisSig.Set(sess.foldAxis)
			}
			if res.ActionBanner != nil && res.ActionBanner.Text != "" {
				cp := *res.ActionBanner
				sess.actionBanner = &cp
			} else {
				sess.actionBanner = nil
			}
			sess.settingsNeedReconnect = false
			sess.qualityFallback = ""
			sess.hasFPS = false
			sess.fps = 0
			sess.syncAudioSignals()
			sess.syncTouchSignals()

			if res.SupportsClipboard && res.ToolbarLayout == "right" {
				off := mygo.Clipboard.OnChanged(func() {
					sess.mu.Lock()
					closed := sess.closed || sess.conn != conn
					sess.mu.Unlock()
					if closed || sess.disconnected {
						return
					}
					if sess.clipboardMode != "bidirectional" && sess.clipboardMode != "send" {
						return
					}
					text := mygo.Clipboard.ReadText()
					if text == "" {
						return
					}
					if text == sess.lastRemoteClip && time.Since(sess.lastRemoteAt) < 4*time.Second {
						return
					}
					owner.sendSurfaceInput(sess, plugin.SurfaceInput{
						Kind:   "paste",
						Action: "sync_only",
						Text:   text,
					})
				})
				sess.mu.Lock()
				if sess.closed || ctx.Err() != nil || sess.conn != conn {
					sess.mu.Unlock()
					off()
				} else {
					sess.clipOff = off
					sess.mu.Unlock()
				}
			}
			sess.bumpState(owner)
			sess.invalidate(owner)
		})

		// 监听流对端断开（插件崩溃或 daemon 停止），及时在界面反馈。
		buf := make([]byte, 16)
		_, readErr := conn.Read(buf)
		if readErr != nil && ctx.Err() == nil {
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !sess.closed && sess.conn == conn {
					sess.err = errtext.Text(readErr)
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
		}
	}()
}

func (a *app) closePluginSurface(sess *pluginSurfaceSession) {
	if sess == nil {
		return
	}
	owner := a.windowOwner()
	st := &owner.pluginDev
	st.mu.Lock()
	wasDocked := st.docked == sess
	if wasDocked {
		st.docked = nil
	}
	var detachedSlot *pluginDetachedWindow
	for _, slot := range st.detached {
		if slot != nil && slot.sess == sess {
			detachedSlot = slot
			slot.sess = nil
			break
		}
	}
	if detachedSlot != nil {
		st.detached = slices.DeleteFunc(st.detached, func(x *pluginDetachedWindow) bool { return x == detachedSlot })
	}
	st.mu.Unlock()

	if owner.pluginDev.tool != nil && owner.pluginDev.tool.sess == sess {
		owner.closePluginToolDialog()
	}
	sess.detachedWin = nil
	sess.closeResources()
	if detachedSlot != nil && detachedSlot.win != nil && !detachedSlot.closing {
		detachedSlot.closing = true
		detachedSlot.win.Close()
	}
	if wasDocked && !owner.pluginDev.popOpen {
		owner.restoreMainTermFocus()
	}
	owner.invalidateWin(owner.win)
}

// restoreMainTermFocus 在停靠设备面板关闭或拆出后，若主窗口当前焦点格正停留在终端上，交回终端键盘焦点。
func (a *app) restoreMainTermFocus() {
	if a.screenSaverBlocking() {
		return
	}
	d := a.displayed()
	if d == nil || d.renaming != "" {
		return
	}
	w := d.workspace(d.selected)
	if w == nil || d.filesActive(w) || d.parkedPreviewFocused(w) {
		return
	}
	if d.pane >= 0 && d.pane < len(d.panes) && d.panes[d.pane] != nil {
		d.focusTerm = true
	}
}

func (a *app) closeDockedPluginSurface() {
	owner := a.windowOwner()
	if owner.pluginDev.docked != nil {
		owner.closePluginSurface(owner.pluginDev.docked)
	}
}

func (a *app) closeAllPluginSurfaces() {
	owner := a.windowOwner()
	for _, sess := range owner.allPluginSurfaces() {
		owner.closePluginSurface(sess)
	}
}

func (a *app) cancelPluginSurfacePointers() {
	owner := a.windowOwner()
	for _, s := range owner.allPluginSurfaces() {
		owner.cancelSurfaceGesture(s)
	}
}

func (a *app) cancelSurfaceGesture(s *pluginSurfaceSession) {
	if s == nil || !s.gesture.down {
		return
	}
	g := s.gesture
	s.gesture = surfaceGestureState{}
	a.sendSurfaceTouch(s, "cancel", g.last, g.size, g.mode)
	if s.touchFeedback {
		s.bumpState(a.windowOwner())
	}
}

// fitPluginSurfaceWindow 按当前手机画面比例贴合独立窗口或主窗内嵌面板宽度，并更新 macOS 独立窗等比拉伸锁定。
func (a *app) fitPluginSurfaceWindow(s *pluginSurfaceSession, forceResize bool) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	fw, fh := s.frameW, s.frameH
	if (fw <= 0 || fh <= 0) && s.lastFrame != nil {
		b := s.lastFrame.Bounds()
		fw, fh = b.Dx(), b.Dy()
	} else if (fw <= 0 || fh <= 0) && s.lastNV12 != nil {
		fw, fh = s.lastNV12.Width, s.lastNV12.Height
	}
	if fw <= 0 || fh <= 0 {
		return
	}
	if s.pluginID != "" && s.deviceID != "" {
		owner.pluginDev.mu.Lock()
		if owner.pluginDev.lastFrameSize == nil {
			owner.pluginDev.lastFrameSize = map[string][2]int{}
		}
		owner.pluginDev.lastFrameSize[s.pluginID+":"+s.deviceID] = [2]int{fw, fh}
		owner.pluginDev.mu.Unlock()
	}
	chromeH := float64(titleHeight()) + float64(deviceStatusBarHeight()) + 2
	if s.foldable {
		chromeH += float64(deviceFoldBarHeight())
	}
	chromeW := 0.0
	s.mu.Lock()
	if s.result.ToolbarLayout == "right" {
		chromeW = float64(deviceRightRailWidth()) + 1
	}
	s.mu.Unlock()

	if s.detachedWin != nil && s.detachedWin.win != nil {
		if !forceResize && s.fittedFrameW == fw && s.fittedFrameH == fh {
			return
		}
		win := s.detachedWin.win
		wasFitted := s.fittedFrameW > 0 && s.fittedFrameH > 0
		// 折叠屏采用 Claude 风格固定舞台视口：首次开窗定为舒适工作室尺寸，
		// 后续开合/半折/90° 旋转在画布内原位 3D 过渡而不反复跳变窗口大小（仅手动点「贴合窗口」时调整）。
		if s.foldable && !forceResize {
			s.fittedFrameW, s.fittedFrameH = fw, fh
			if wasFitted {
				return
			}
			workArea := owner.displayWorkArea(win.Bounds())
			studioW := 820
			studioH := 700
			if workArea.Width > 0 && studioW > workArea.Width-80 {
				studioW = max(560, workArea.Width-80)
			}
			if workArea.Height > 0 && studioH > workArea.Height-80 {
				studioH = max(520, workArea.Height-80)
			}
			s.detachedWin.resizeAnimGen.Add(1)
			s.detachedWin.markIgnoreMove(220 * time.Millisecond)
			win.SetContentSize(studioW, studioH)
			win.SetAspectRatio(0)
			b := win.Bounds()
			s.detachedWin.lastBoundsW, s.detachedWin.lastBoundsH = b.Width, b.Height
			if s.detachedWin.snapped {
				owner.positionSnappedWindow(s.detachedWin)
			}
			return
		}
		curW, curH := win.ContentSize()
		if curH <= 0 {
			curH = 760
		}
		targetH := curH
		// 若普通手机发生竖屏 <-> 横屏旋转，按视觉面积切换目标高度避免画面被压扁。
		if !s.foldable && wasFitted {
			wasPortrait := s.fittedFrameH > s.fittedFrameW
			nowPortrait := fh > fw
			if wasPortrait != nowPortrait {
				if nowPortrait {
					targetH = min(max(curW, 640), 900)
				} else {
					targetH = min(max(int(float64(curW)*0.9), 380), 560)
				}
			}
		}
		extraPad := 0.0
		if s.foldable {
			extraPad = float64(deviceFoldStagePad() * 2)
		}
		canvasH := max(float64(targetH)-chromeH-extraPad, 240)
		targetW := int(math.Round(canvasH*float64(fw)/float64(fh) + chromeW + extraPad))
		if targetW > 1200 {
			targetW = 1200
			targetH = int(math.Round((float64(targetW)-chromeW-extraPad)*float64(fh)/float64(fw) + chromeH + extraPad))
		}
		if targetW < 240 {
			targetW = 240
			targetH = int(math.Round((float64(targetW)-chromeW-extraPad)*float64(fh)/float64(fw) + chromeH + extraPad))
		}
		targetH = min(max(targetH, 360), 1100)
		s.fittedFrameW, s.fittedFrameH = fw, fh
		aspect := float64(targetW) / float64(targetH)
		if s.foldable {
			aspect = 0
		}
		curB := win.Bounds()
		if wasFitted && (targetW != curW || targetH != curH) && curB.Width > 0 && curB.Height > 0 {
			dw := curB.Width - curW
			dh := curB.Height - curH
			outerW := targetW + dw
			outerH := targetH + dh
			var targetX, targetY int
			if s.detachedWin.snapped && owner.win != nil {
				mainB := owner.win.Bounds()
				targetX, targetY = calcSnappedSurfacePos(mainB, owner.displayWorkArea(mainB), outerW, outerH)
			} else {
				workArea := owner.displayWorkArea(curB)
				targetX = curB.X + (curB.Width-outerW)/2
				targetY = curB.Y
				if workArea.Width > 0 && workArea.Height > 0 {
					targetX = min(max(targetX, workArea.X), max(workArea.X, workArea.X+workArea.Width-outerW))
					targetY = min(max(targetY, workArea.Y), max(workArea.Y, workArea.Y+workArea.Height-outerH))
				}
			}
			owner.animateDetachedWindowBounds(s.detachedWin, curB, mygo.Rectangle{
				X:      targetX,
				Y:      targetY,
				Width:  outerW,
				Height: outerH,
			}, aspect)
			return
		}
		s.detachedWin.resizeAnimGen.Add(1)
		s.detachedWin.markIgnoreMove(220 * time.Millisecond)
		win.SetContentSize(targetW, targetH)
		win.SetAspectRatio(aspect)
		b := win.Bounds()
		s.detachedWin.lastBoundsW, s.detachedWin.lastBoundsH = b.Width, b.Height
		if s.detachedWin.snapped {
			owner.positionSnappedWindow(s.detachedWin)
		}
		return
	}

	if !forceResize || owner.win == nil {
		return
	}
	_, winH := owner.win.ContentSize()
	if winH <= 0 {
		return
	}
	canvasH := max(float64(winH)-chromeH, 240)
	targetW := float32(math.Round(canvasH*float64(fw)/float64(fh) + chromeW))
	targetW = min(max(targetW, deviceDockMin()), deviceDockMax())
	owner.state.SurfaceDockWidth = targetW
	owner.saveState()
	owner.markLayoutDirty()
}

// animateDetachedWindowBounds 在折叠屏开合或 90° 旋转时以 60fps 三次缓出平滑过渡独立窗尺寸，避免瞬间跳变。
func (a *app) animateDetachedWindowBounds(slot *pluginDetachedWindow, from, to mygo.Rectangle, finalAspect float64) {
	if slot == nil || slot.win == nil || slot.closing {
		return
	}
	owner := a.windowOwner()
	gen := slot.resizeAnimGen.Add(1)
	const steps = 14
	const stepDur = 16 * time.Millisecond
	go func() {
		for i := 1; i <= steps; i++ {
			time.Sleep(stepDur)
			if slot.closing || slot.resizeAnimGen.Load() != gen {
				return
			}
			t := float64(i) / float64(steps)
			ease := 1 - math.Pow(1-t, 3)
			cur := mygo.Rectangle{
				X:      from.X + int(math.Round(float64(to.X-from.X)*ease)),
				Y:      from.Y + int(math.Round(float64(to.Y-from.Y)*ease)),
				Width:  from.Width + int(math.Round(float64(to.Width-from.Width)*ease)),
				Height: from.Height + int(math.Round(float64(to.Height-from.Height)*ease)),
			}
			isLast := i == steps
			owner.runOnMainQuiet(func() {
				if slot.closing || slot.win == nil || slot.resizeAnimGen.Load() != gen {
					return
				}
				slot.markIgnoreMove(120 * time.Millisecond)
				slot.win.SetBounds(cur)
				slot.lastBoundsW, slot.lastBoundsH = cur.Width, cur.Height
				if isLast {
					if finalAspect > 0 {
						slot.win.SetAspectRatio(finalAspect)
					}
					if slot.snapped {
						owner.positionSnappedWindow(slot)
					}
				}
			})
		}
	}()
}

const (
	surfaceSnapGap        = 0  // 紧贴 Posse 主窗口右缘，顶部对齐
	surfaceUnsnapDistance = 36 // 拖动吸附窗标题栏离开锚点超过此距离时自动解除吸附
	surfaceResnapDistance = 24 // 自由独立窗松手落在主窗口右缘此距离内时自动磁吸贴合
)

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// calcSnappedSurfacePos 计算吸附在主窗口右外侧、顶部对齐的目标窗口左上角坐标，并钳制在当前屏幕工作区内。
func calcSnappedSurfacePos(mainBounds, workArea mygo.Rectangle, winW, winH int) (int, int) {
	x := mainBounds.X + mainBounds.Width + surfaceSnapGap
	y := mainBounds.Y
	if workArea.Width > 0 && workArea.Height > 0 {
		// 主窗口靠近屏幕右缘或最大化时，贴齐工作区右缘且仍保持顶部与主窗齐平，避免跑到屏幕外。
		maxX := workArea.X + workArea.Width - winW
		if x > maxX {
			x = max(workArea.X, maxX)
		}
		if x < workArea.X {
			x = workArea.X
		}
		maxY := workArea.Y + workArea.Height - winH
		if y > maxY {
			y = maxY
		}
		if y < workArea.Y {
			y = workArea.Y
		}
	}
	return x, y
}

func (a *app) displayWorkArea(bounds mygo.Rectangle) mygo.Rectangle {
	if bounds.Width <= 0 || bounds.Height <= 0 {
		return mygo.Screen.PrimaryDisplay().WorkArea
	}
	d := mygo.Screen.DisplayMatching(bounds)
	if d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
		return d.WorkArea
	}
	return mygo.Screen.PrimaryDisplay().WorkArea
}

func (a *app) findSnappedPluginSurface() *pluginDetachedWindow {
	owner := a.windowOwner()
	owner.pluginDev.mu.Lock()
	defer owner.pluginDev.mu.Unlock()
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.snapped && !slot.closing {
			return slot
		}
	}
	return nil
}

func (a *app) positionSnappedWindow(slot *pluginDetachedWindow) {
	owner := a.windowOwner()
	if slot == nil || !slot.snapped || slot.closing || slot.win == nil || owner.win == nil {
		return
	}
	if !owner.win.IsVisible() || owner.win.IsMinimized() {
		return
	}
	mainB := owner.win.Bounds()
	if mainB.Width <= 0 || mainB.Height <= 0 {
		return
	}
	curB := slot.win.Bounds()
	w, h := curB.Width, curB.Height
	if w <= 0 || h <= 0 {
		w, h = slot.win.ContentSize()
	}
	x, y := calcSnappedSurfacePos(mainB, owner.displayWorkArea(mainB), w, h)
	slot.lastBoundsW, slot.lastBoundsH = curB.Width, curB.Height
	if curB.X == x && curB.Y == y {
		return
	}
	slot.markIgnoreMove(220 * time.Millisecond)
	slot.win.SetPosition(x, y)
}

// syncSnappedPluginSurfaces 在主窗口移动、缩放或恢复时同步更新所有磁吸外挂设备窗位置。
func (a *app) syncSnappedPluginSurfaces() {
	owner := a.windowOwner()
	if owner.win == nil {
		return
	}
	owner.pluginDev.mu.Lock()
	var snapped []*pluginDetachedWindow
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.snapped && !slot.closing && slot.win != nil {
			snapped = append(snapped, slot)
		}
	}
	owner.pluginDev.mu.Unlock()
	for _, slot := range snapped {
		owner.positionSnappedWindow(slot)
	}
}

func (a *app) snapPluginSurfaceWindow(slot *pluginDetachedWindow) {
	owner := a.windowOwner()
	if slot == nil || slot.closing {
		return
	}
	owner.pluginDev.mu.Lock()
	var others []*pluginDetachedWindow
	for _, other := range owner.pluginDev.detached {
		if other != nil && other != slot && other.snapped {
			other.snapped = false
			others = append(others, other)
		}
	}
	slot.snapped = true
	owner.pluginDev.mu.Unlock()
	for _, other := range others {
		if other.win != nil {
			owner.invalidateWin(other.win)
		}
	}
	owner.positionSnappedWindow(slot)
	if slot.win != nil {
		owner.invalidateWin(slot.win)
	}
}

func pluginSurfaceWindowOptions(title string, winW, winH int, snapped bool, mainB, workArea mygo.Rectangle, stateKey string, content mygo.Content) mygo.WindowOptions {
	// 不设置 Parent：macOS 下 mygo 会在父窗聚焦或排入时把子窗重新盖回父窗上方，
	// 导致重叠时点主窗要两次才退后、跨屏点主窗也强行抬起或切回手机窗所在空间；
	// 显式置顶由标题栏图钉按钮的 SetAlwaysOnTop 控制，生命周期由主窗 OnClosed 清理。
	opts := mygo.WindowOptions{
		Title:                title,
		Width:                winW,
		Height:               winH,
		MinWidth:             240,
		MinHeight:            360,
		Hidden:               true,
		TitleBarStyle:        mygo.TitleBarHidden,
		TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 13},
		Content:              content,
	}
	if snapped && mainB.Width > 0 && mainB.Height > 0 {
		x, y := calcSnappedSurfacePos(mainB, workArea, winW, winH)
		opts.Position = &mygo.Point{X: x, Y: y}
	} else {
		opts.StateKey = stateKey
	}
	return opts
}

func (a *app) openPluginSurfaceWindow(s *pluginSurfaceSession, snapped bool) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if s == nil {
		return
	}
	slot := &pluginDetachedWindow{shown: true, snapped: snapped, sess: s}
	st.mu.Lock()
	st.detached = append(st.detached, slot)
	st.mu.Unlock()
	s.detachedWin = slot
	s.fittedFrameW, s.fittedFrameH = 0, 0

	if owner.win == nil {
		return
	}

	mainB := owner.win.Bounds()
	workArea := owner.displayWorkArea(mainB)

	// 按手机实际宽高比贴合初始窗口尺寸，消除首次打开时先按 400px 胖窗再缩窄的跳变；
	// 优先取当前帧或同设备历史缓存比例，首次无缓存时按常见全面屏 9:19.5 估算（Android/iOS 默认带右侧工具栏）。
	winH := 760
	if snapped && mainB.Height > 0 {
		winH = min(max(mainB.Height, 480), 760)
	}
	if workArea.Height > 0 && winH > workArea.Height {
		winH = max(360, workArea.Height)
	}
	initFW, initFH := s.frameW, s.frameH
	if (initFW <= 0 || initFH <= 0) && s.pluginID != "" && s.deviceID != "" {
		st.mu.RLock()
		if cached, ok := st.lastFrameSize[s.pluginID+":"+s.deviceID]; ok && cached[0] > 0 && cached[1] > 0 {
			initFW, initFH = cached[0], cached[1]
		}
		st.mu.RUnlock()
	}
	if initFW <= 0 || initFH <= 0 {
		initFW, initFH = 1080, 2340
	}
	winW := 356
	canvasH := float64(winH) - float64(titleHeight()) - float64(deviceStatusBarHeight()) - 2
	railW := 0.0
	s.mu.Lock()
	layout := s.result.ToolbarLayout
	s.mu.Unlock()
	if layout == "right" || (layout == "" && (s.platform == "android" || s.platform == "ios")) {
		railW = float64(deviceRightRailWidth()) + 1
	}
	if canvasH > 200 {
		fitted := int(math.Round(canvasH*float64(initFW)/float64(initFH) + railW))
		winW = min(max(fitted, 240), 960)
	}

	opts := pluginSurfaceWindowOptions(
		cmp.Or(s.deviceName, s.deviceID, appL().DeviceGroupTitle()),
		winW,
		winH,
		snapped,
		mainB,
		workArea,
		s.stateKey,
		ui.View(func() { owner.pluginDetachedView(slot) }),
	)

	win := mygo.NewWindow(opts)
	slot.win = win

	var resizeMu sync.Mutex
	var resizeTimer *time.Timer
	var moveTimer *time.Timer
	var ignoreResizeUntil time.Time

	win.OnMove(func() {
		if slot.closing || slot.win == nil || owner.win == nil || slot.isIgnoringMove() {
			return
		}
		b := slot.win.Bounds()
		// 拖动左侧或顶侧边框缩放时 macOS 会同步触发 OnMove，尺寸发生变化说明是缩放而非拖离，不解除吸附。
		if slot.lastBoundsW > 0 && slot.lastBoundsH > 0 && (b.Width != slot.lastBoundsW || b.Height != slot.lastBoundsH) {
			slot.lastBoundsW, slot.lastBoundsH = b.Width, b.Height
			return
		}
		slot.lastBoundsW, slot.lastBoundsH = b.Width, b.Height
		mb := owner.win.Bounds()
		if mb.Width <= 0 || mb.Height <= 0 {
			return
		}
		snapX, snapY := calcSnappedSurfacePos(mb, owner.displayWorkArea(mb), b.Width, b.Height)
		if slot.snapped {
			if absInt(b.X-snapX) > surfaceUnsnapDistance || absInt(b.Y-snapY) > surfaceUnsnapDistance {
				slot.snapped = false
				owner.invalidateWin(slot.win)
			}
			return
		}
		// 自由窗口拖近主窗口右缘松手后自动磁吸贴合
		resizeMu.Lock()
		if moveTimer != nil {
			moveTimer.Stop()
		}
		moveTimer = time.AfterFunc(260*time.Millisecond, func() {
			owner.runOnMainQuiet(func() {
				if slot.closing || slot.snapped || slot.win == nil || owner.win == nil || !owner.win.IsVisible() || owner.win.IsMinimized() {
					return
				}
				cb := slot.win.Bounds()
				cmb := owner.win.Bounds()
				if cmb.Width <= 0 || cmb.Height <= 0 {
					return
				}
				sx, sy := calcSnappedSurfacePos(cmb, owner.displayWorkArea(cmb), cb.Width, cb.Height)
				if absInt(cb.X-sx) <= surfaceResnapDistance && absInt(cb.Y-sy) <= surfaceResnapDistance+8 {
					owner.snapPluginSurfaceWindow(slot)
				}
			})
		})
		resizeMu.Unlock()
	})

	win.OnResize(func() {
		if slot.isIgnoringMove() {
			return
		}
		slot.resizeAnimGen.Add(1)
		// 拖拽拉伸结束后微调一次锁定比例与宽度，避免固定标题栏/侧栏高度在大跨度缩放下累积黑边
		resizeMu.Lock()
		if time.Now().Before(ignoreResizeUntil) {
			resizeMu.Unlock()
			return
		}
		if resizeTimer != nil {
			resizeTimer.Stop()
		}
		resizeTimer = time.AfterFunc(220*time.Millisecond, func() {
			owner.runOnMainQuiet(func() {
				if slot.closing || slot.win == nil || slot.sess == nil || slot.sess.frameW <= 0 || slot.sess.frameH <= 0 {
					return
				}
				if slot.sess.foldable {
					b := slot.win.Bounds()
					slot.lastBoundsW, slot.lastBoundsH = b.Width, b.Height
					if slot.snapped {
						owner.positionSnappedWindow(slot)
					}
					return
				}
				w, h := slot.win.ContentSize()
				if h <= 0 {
					return
				}
				chromeH := float64(titleHeight()) + float64(deviceStatusBarHeight()) + 2
				if slot.sess.foldable {
					chromeH += float64(deviceFoldBarHeight())
				}
				chromeW := 0.0
				slot.sess.mu.Lock()
				if slot.sess.result.ToolbarLayout == "right" {
					chromeW = float64(deviceRightRailWidth()) + 1
				}
				slot.sess.mu.Unlock()
				canvasH := max(float64(h)-chromeH, 200)
				idealW := canvasH*float64(slot.sess.frameW)/float64(slot.sess.frameH) + chromeW
				if idealW >= 240 && idealW <= 1200 && h > 0 {
					targetW := int(math.Round(idealW))
					if math.Abs(float64(w)-idealW) >= 2 {
						resizeMu.Lock()
						ignoreResizeUntil = time.Now().Add(180 * time.Millisecond)
						resizeMu.Unlock()
						slot.markIgnoreMove(220 * time.Millisecond)
						slot.win.SetContentSize(targetW, h)
					}
					slot.win.SetAspectRatio(float64(targetW) / float64(h))
				}
				b := slot.win.Bounds()
				slot.lastBoundsW, slot.lastBoundsH = b.Width, b.Height
				if slot.snapped {
					owner.positionSnappedWindow(slot)
				}
			})
		})
		resizeMu.Unlock()
	})
	win.OnShow(func() {
		slot.shown = true
		if slot.snapped {
			owner.positionSnappedWindow(slot)
		}
		owner.invalidateWin(win)
	})
	win.OnRestore(func() {
		slot.shown = true
		if slot.snapped {
			owner.positionSnappedWindow(slot)
		}
		owner.invalidateWin(win)
	})
	win.OnFocus(func() {
		slot.focused = true
		owner.refreshMenu()
	})
	win.OnBlur(func() {
		slot.focused = false
		owner.cancelSurfaceGesture(slot.sess)
		owner.refreshMenu()
	})
	win.OnHide(func() { slot.shown = false })
	win.OnMinimize(func() { slot.shown = false })
	win.OnClosed(func() {
		slot.resizeAnimGen.Add(1)
		resizeMu.Lock()
		if resizeTimer != nil {
			resizeTimer.Stop()
		}
		if moveTimer != nil {
			moveTimer.Stop()
		}
		resizeMu.Unlock()
		slot.closing = true
		slot.shown = false
		slot.hiddenBySS = false
		if slot.sess != nil {
			owner.closePluginSurface(slot.sess)
		}
	})
	if !owner.screenSaverBlocking() {
		slot.hiddenBySS = false
		slot.markIgnoreMove(300 * time.Millisecond)
		win.Show()
		if snapped {
			owner.positionSnappedWindow(slot)
		}
		owner.fitPluginSurfaceWindow(s, true)
		b := win.Bounds()
		slot.lastBoundsW, slot.lastBoundsH = b.Width, b.Height
		win.Focus()
	} else {
		slot.shown = false
		slot.hiddenBySS = true
	}
	owner.invalidateWin(owner.win)
}

func (a *app) detachPluginSurface(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if s == nil {
		return
	}
	// 磁吸外挂窗解除吸附为自由独立窗，轻微错开 16px 给出脱离反馈
	if s.detachedWin != nil {
		slot := s.detachedWin
		if !slot.snapped {
			return
		}
		slot.snapped = false
		if slot.win != nil {
			b := slot.win.Bounds()
			wa := owner.displayWorkArea(b)
			nx, ny := b.X+16, b.Y+16
			if wa.Width > 0 && wa.Height > 0 {
				nx = min(max(nx, wa.X), max(wa.X, wa.X+wa.Width-b.Width))
				ny = min(max(ny, wa.Y), max(wa.Y, wa.Y+wa.Height-b.Height))
			}
			slot.markIgnoreMove(220 * time.Millisecond)
			slot.win.SetPosition(nx, ny)
			owner.invalidateWin(slot.win)
		}
		return
	}
	if st.docked != s {
		return
	}
	st.mu.Lock()
	st.docked = nil
	st.mu.Unlock()
	owner.restoreMainTermFocus()
	owner.openPluginSurfaceWindow(s, false)
}

func (a *app) dockPluginSurface(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	if s == nil || s.detachedWin == nil {
		return
	}
	owner.snapPluginSurfaceWindow(s.detachedWin)
}

func (a *app) pluginDetachedView(slot *pluginDetachedWindow) {
	c := ui.Current()
	owner := a.windowOwner()
	applyPosseThemes(c)
	ui.Watch(owner.sigs.track, func(_, _ uint64) {
		applyPosseThemes(c)
	})
	if slot != nil {
		c.PresentMenus(slot.sysMenu.present)
	} else {
		c.PresentMenus(owner.presentMenu)
	}
	ui.DynamicOn(func() *pluginSurfaceSession {
		owner.sigs.track()
		if slot == nil {
			return nil
		}
		return slot.sess
	}, func(sess *pluginSurfaceSession) {
		if sess == nil {
			return
		}
		a.pluginSurfaceView(sess)
	})
	if slot != nil {
		owner.sysMenuViewFor(&slot.sysMenu)
		a.pluginDeviceDialogsFor(slot.win)
	} else {
		owner.sysMenuView()
		a.pluginDeviceDialogsFor(owner.win)
	}
}

// deviceAwareWebAccel 在设备画布或独立设备窗聚焦时让出 ⌘R/⌘⇧R，避免菜单快捷键抢走设备重连/录屏。
func (a *app) deviceAwareWebAccel(id string) string {
	owner := a.windowOwner()
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.focused {
			return ""
		}
	}
	if owner.pluginDev.docked != nil && owner.pluginDev.docked.screenFocused {
		return ""
	}
	return a.accel(id)
}

// pluginDeviceChip 画在底部状态栏右侧，仅在本机模式且已装启用至少一个设备插件时出现。
// 外壳稳定挂载不随 deviceSig 销毁，按钮高亮/文本与 Popover 内容各自在内部响应 deviceSig。
func (a *app) pluginDeviceChip(w *workspace) {
	if a.remoteHost() || a.remoteOffline() || !a.hasDeviceProviderPlugin() {
		return
	}
	owner := a.windowOwner()
	st := &owner.pluginDev
	if st.lastRefresh.IsZero() && !st.refreshing && owner.c != nil {
		owner.refreshPluginDevices()
	}
	_, pal := curPalette()
	m := L()

	tip := m.DevicePopoverTitle()
	b := ui.Row().Key("device-chip").Style(
		style.Height(sz(24)),
		style.Padding(0, chipPad),
		style.Gap(6),
		style.Radius(rRow),
		style.Align(style.Center),
		style.NoShrink(true),
		style.Background(func() style.Color {
			owner.sigs.deviceSig().Get()
			if st.popOpen {
				return pal.wash
			}
			return style.Transparent
		}),
		style.Hover(style.Background(pal.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	b.Children(func() {
		ui.Dynamic(func() {
			owner.sigs.deviceSig().Get()
			ready := readyPluginDevices(st.devices)
			mirroring := len(owner.allPluginSurfaces()) > 0
			iconColor, textColor := style.Palette.TextMuted, style.Palette.TextMuted
			switch {
			case st.err != "" && len(st.devices) == 0:
				iconColor = style.Palette.Danger
			case mirroring:
				iconColor, textColor = style.Palette.Accent, style.Palette.Text
			case len(ready) == 0:
				iconColor = pal.faint
			}
			styledIcon(iconPhone, fsBody, iconColor)
			switch {
			case len(ready) == 1:
				smallText(cmp.Or(ready[0].Name, ready[0].ID), textColor, style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()))
			case len(ready) > 1:
				smallText(m.DeviceChipCount(len(ready)), textColor, style.FontFeatures("tnum"), style.SingleLine(true))
			}
		})
	})
	popSig := ptrSignal(&st.popOpen, func() {
		if st.popOpen {
			st.popScroll = ui.ScrollState{}
		}
		owner.markDeviceDirty()
	})
	ui.Watch(owner.sigs.deviceSig().Get, func(_, _ uint64) {
		if popSig.Peek() != st.popOpen {
			popSig.Set(st.popOpen)
		}
	})
	b.OnClick(func() {
		next := !st.popOpen
		if next {
			owner.closeSnippets()
			owner.refreshPluginDevices()
		}
		popSig.Set(next)
	})
	ui.Popover(b, popSig, func(_ ui.Element) {
		owner.reactiveOn((*appSignals).deviceSig, func() {
			owner.pluginDevicesPopover(w)
		})
	})
}

func (s *pluginSurfaceSession) hostBufferKB() uint64 {
	if s == nil {
		return 0
	}
	total := s.buf.bytes()
	s.mu.Lock()
	last := s.lastFrame
	extra := []*image.RGBA{s.foldBufA, s.foldBufB, s.foldCoverBuf}
	s.mu.Unlock()
	// lastFrame 通常复用 buf.bufs 里的双缓冲切片，避免重复计入同一份像素内存。
	if last != nil && !s.buf.contains(last) {
		total += uint64(len(last.Pix))
	}
	for _, img := range extra {
		if img != nil {
			total += uint64(len(img.Pix))
		}
	}
	return total / 1024
}

func formatDeviceMemory(kb uint64) string {
	switch {
	case kb == 0:
		return ""
	case kb >= 1<<20:
		return fmt.Sprintf("%.1f GB", float64(kb)/(1<<20))
	case kb >= 1024:
		return fmt.Sprintf("%.0f MB", float64(kb)/1024)
	default:
		return fmt.Sprintf("%d KB", kb)
	}
}

func deviceRowMemoryKB(d plugin.DeviceInfo, sess *pluginSurfaceSession) uint64 {
	mem := d.MemoryKB
	if sess != nil && !sess.disconnected {
		mem += sess.hostBufferKB()
	}
	return mem
}

func (a *app) pluginDevicesPopover(_ *workspace) {
	_, pal := curPalette()
	m := L()
	owner := a.windowOwner()
	st := &owner.pluginDev

	var totalMemKB uint64
	for _, d := range st.devices {
		if d.Offline {
			continue
		}
		totalMemKB += deviceRowMemoryKB(d, owner.findPluginSurfaceByDevice(d.PluginID, d.ID))
	}

	ui.Column().Style(style.Width(devicePanelWidth()), style.Gap(8), style.Padding(8, 8, 6, 8)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			titleText(m.DevicePopoverTitle(), fsTitle).Style(style.Grow(1))
			if totalMemKB > 0 {
				mutedText(formatDeviceMemory(totalMemKB), style.FontFeatures("tnum"), style.SingleLine(true))
			}
			iconButtonSized(iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Key("device-pop-refresh").Disabled(st.refreshing).OnClick(func() {
				if !st.refreshing {
					owner.refreshPluginDevices()
					owner.markDeviceDirty()
				}
			})
		})
		if st.err != "" {
			smallText(st.err, style.Palette.Danger)
		}
		if len(st.devices) == 0 {
			if st.err == "" {
				mutedText(m.DeviceEmpty(), style.Padding(4, 2))
			}
		} else {
			// 按平台分组展示在线设备，历史离线设备单独折叠在底部
			var platforms []string
			grouped := map[string][]plugin.DeviceInfo{}
			var offlineHistory []plugin.DeviceInfo
			for _, d := range st.devices {
				if d.Offline {
					offlineHistory = append(offlineHistory, d)
					continue
				}
				plat := cmp.Or(d.Platform, "device")
				if _, ok := grouped[plat]; !ok {
					platforms = append(platforms, plat)
				}
				grouped[plat] = append(grouped[plat], d)
			}
			if len(platforms) == 0 && len(offlineHistory) == 0 {
				mutedText(m.DeviceEmpty(), style.Padding(4, 2))
			} else {
				// 滚动区扩到 Popover 外框边缘让滚动条贴边，内容再缩回来对齐标题并与滚动条留出间距
				edge := 8 + currentTheme(ui.Current()).Space(1)
				ui.ScrollView().Key("device-pop-scroll").TrackScroll(&st.popScroll).Style(style.MaxHeight(deviceScrollMaxHeight()), style.Margin(0, -edge)).Children(func() {
					ui.Column().Style(style.Gap(8), style.Padding(0, edge)).Children(func() {
						for _, plat := range platforms {
							label := strings.ToUpper(plat)
							if plat == "android" {
								label = "Android"
							} else if plat == "ios" {
								label = "iOS"
							}
							mutedText(label, style.FontWeight(style.Weight(fwMedium)), style.Padding(4, 4, 2, 4))
							ui.Column().Style(style.Gap(2)).Children(func() {
								for _, dev := range grouped[plat] {
									d := dev
									sess := owner.findPluginSurfaceByDevice(d.PluginID, d.ID)
									active := sess != nil && sess.err == "" && !sess.disconnected
									row := ui.Row().Key("pdev-"+d.PluginID+"-"+d.ID).Style(style.Width(style.Fill), style.Padding(6, 8), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).
										Role(ui.RoleButton).Label(cmp.Or(d.Name, d.ID)).Tooltip(d.ID)
									switch {
									case active:
										row.Style(style.Background(pal.tint), hoverColorTransition)
									case d.Connected:
										row.Style(style.Background(style.Transparent), style.Hover(style.Background(pal.wash)), hoverColorTransition)
									}

									row.Children(func() {
										dotColor := pal.faint
										switch d.State {
										case "online", "booted":
											dotColor = pal.sage
										case "unauthorized":
											dotColor = pal.honey
										}
										ui.Box().Style(style.Width(6), style.Height(6), style.Radius(full(6)), style.Background(dotColor), style.NoShrink(true))
										ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
											bodyText(cmp.Or(d.Name, d.ID), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Ellipsis("…"))
											kindLabel := d.Kind
											if d.Platform == "ios" {
												switch d.Kind {
												case "usb":
													kindLabel = m.DeviceKindIOSUSB()
												case "simulator":
													kindLabel = m.DeviceKindIOSSim()
												}
											}
											sub := cmp.Or(errtext.Message(d.StatusHint), strings.TrimSpace(d.OSVersion+" · "+kindLabel), d.State)
											if d.StatusHint == "" && d.OSVersion == "" {
												sub = cmp.Or(kindLabel, d.State)
											}
											if memLabel := formatDeviceMemory(deviceRowMemoryKB(d, sess)); memLabel != "" && d.StatusHint == "" {
												if sub != "" {
													sub += " · " + memLabel
												} else {
													sub = memLabel
												}
											}
											mutedText(sub, style.FontFeatures("tnum"), style.SingleLine(true), style.Ellipsis("…"))
										})
										busy := st.isDeviceBusy(d)
										switch {
										case d.State == "shutdown" && d.Kind == "simulator":
											textButton(m.DeviceBoot()).Key("pdev-boot-" + d.ID).Disabled(busy).OnClick(func() {
												owner.bootPluginDevice(d)
												owner.markDeviceDirty()
											})
										case (d.Kind == "simulator" || d.Kind == "emulator") && d.Connected:
											textButton(m.DeviceShutdown()).Key("pdev-shut-" + d.ID).Tooltip(m.DeviceShutdownTip()).Disabled(busy).OnClick(func() {
												owner.shutdownPluginDevice(d)
												owner.markDeviceDirty()
											})
										case d.Kind == "usb" && d.State == "disconnected":
											textButton(m.DeviceWirelessConnect()).Key("pdev-conn-" + d.ID).Disabled(busy).OnClick(func() {
												owner.connectPluginDevice(d)
												owner.markDeviceDirty()
											})
										case (d.Kind == "usb" && d.Connected) || d.Kind == "wifi":
											textButton(m.DeviceDisconnect()).Key("pdev-disc-" + d.ID).Tooltip(m.DeviceDisconnectTip()).Disabled(busy).OnClick(func() {
												owner.disconnectPluginDevice(d)
												owner.markDeviceDirty()
											})
										}
									})
									if d.Connected {
										row.OnClick(func() {
											st.popOpen = false
											owner.openPluginSurface(d)
											owner.markDirty()
										})
									}
								}
							})
						}
						if len(offlineHistory) > 0 {
							mutedText(m.DeviceOfflineHistory(), style.FontWeight(style.Weight(fwMedium)), style.Padding(6, 4, 2, 4))
							ui.Column().Style(style.Gap(2)).Children(func() {
								for _, dev := range offlineHistory {
									d := dev
									row := toolListRow("poff-"+d.ManagedID, 8, pal)
									row.Children(func() {
										ui.Box().Style(style.Width(6), style.Height(6), style.Radius(full(6)), style.Background(pal.faint), style.NoShrink(true))
										ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
											mutedText(cmp.Or(d.Name, d.ID), style.SingleLine(true), style.Ellipsis("…"))
											mutedText(cmp.Or(d.OSVersion, d.Kind), style.SingleLine(true), style.Ellipsis("…"))
										})
										if d.Kind == "wifi" && strings.Contains(d.ID, ":") {
											textButton(m.DeviceWirelessConnect()).Key("poff-conn-" + d.ManagedID).OnClick(func() {
												owner.connectWirelessAddress(d.ID)
											})
										}
										iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("poff-del-" + d.ManagedID).OnClick(func() {
											owner.deleteOfflineDeviceHistory(d.ManagedID)
										})
									})
								}
							})
						}
					})
				})
			}
		}
		if owner.hasAndroidPlugin() {
			hline()
			wlRow := ui.Row().Key("device-wireless-open").Style(
				style.Width(style.Fill),
				style.Padding(6, 8),
				style.Gap(6),
				style.Radius(rRow),
				style.Align(style.Center),
				style.Background(style.Transparent),
				style.Hover(style.Background(pal.wash)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(m.DeviceWirelessBtn())
			wlRow.Children(func() {
				styledIcon(iconWifi, fsBody, style.Palette.TextMuted)
				smallText(m.DeviceWirelessBtn(), style.Palette.Text)
			})
			wlRow.OnClick(func() {
				owner.openPluginWirelessDialog()
			})
		}
	})
}

// pluginSurfaceDock 是贴在主窗口最右侧的通用设备停靠栏，跨工作区/页面切屏不断流。
func (a *app) pluginSurfaceDock() {
	owner := a.windowOwner()
	s := owner.pluginDev.docked
	if s == nil || a.remoteHost() {
		return
	}
	_, pal := curPalette()
	ui.Row().Key("device-dock").Style(
		style.Width(func() float32 {
			owner.sigs.track()
			owner.sigs.layoutSig().Get()
			return owner.deviceDockWidth()
		}),
		style.NoShrink(true),
		style.Height(style.Fill),
		style.Align(style.Stretch),
	).Children(func() {
		vline()
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(pal.canvas)).Children(func() {
			owner.pluginSurfaceView(s)
		})
	})
}

func (a *app) pluginSurfaceGrip() {
	owner := a.windowOwner()
	if owner.pluginDev.docked == nil || a.remoteHost() {
		owner.pluginDev.dockDrag = rightPanelDrag{}
		return
	}
	drag := &owner.pluginDev.dockDrag
	grip := ui.Box().Key("device-dock-grip").Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Bottom(0),
		style.Right(func() float32 {
			owner.sigs.track()
			owner.sigs.layoutSig().Get()
			return owner.deviceDockWidth() - splitGripWidth/2
		}),
		style.Width(splitGripWidth),
		style.Cursor(style.CursorResizeEW),
	).KeepFocus()
	hl := newGripHighlight(grip, drag.start != 0)
	ui.OnCleanup(func() {
		// 拖动中途若面板被收起或切走，清理残留拖拽态避免卡死宽度。
		if drag.start != 0 {
			*drag = rightPanelDrag{}
		}
	})
	grip.OnHover(hl.setHovered)
	grip.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button != 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			width := owner.deviceDockWidth()
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.Window.X}
			hl.setDragging(true)
		case ui.PointerMove:
			if drag.start == 0 {
				return
			}
			next := min(max(drag.start-(ev.Window.X-drag.grabX), deviceDockMin()), deviceDockMax())
			if next != drag.width {
				drag.width = next
				owner.markLayoutDirty()
			}
		case ui.PointerRelease, ui.PointerCancel:
			if drag.start == 0 {
				return
			}
			w := min(max(drag.start-(ev.Window.X-drag.grabX), deviceDockMin()), deviceDockMax())
			owner.state.SurfaceDockWidth = w
			owner.saveState()
			*drag = rightPanelDrag{}
			hl.setDragging(false)
			owner.markLayoutDirty()
		}
	})
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		hl.paint(pt, r, true, 0)
	})
}

func (a *app) pluginSurfaceView(s *pluginSurfaceSession) {
	c := ui.Current()
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()
	s.drawn = true
	s.pullFrame()

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
		// 顶栏
		owner.reactive(func() {
			s.mu.Lock()
			res := s.result
			s.mu.Unlock()
			tb := c.TitleBar().Get()
			leftPad := float32(pageGap)
			if s.detached() && tb.Left > 0 {
				leftPad = tb.Left + titleGap
			}
			ui.Row().Style(style.NoShrink(true), style.Width(style.Fill), style.Height(titleHeight()), style.Padding(0, iconBarPad(), 0, leftPad), style.Gap(6), style.Align(style.Center), style.Background(pal.band)).DragWindow().Children(func() {
				styledIcon(iconPhone, fsBody, style.Palette.TextMuted)
				bodyText(cmp.Or(s.deviceName, s.deviceID, m.DeviceGroupTitle()), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
				ui.Dynamic(func() {
					s.trackState()
					if s.foldable {
						s.ensureFoldPoseSig().Get()
						s.ensureFoldAngleSig().Get()
					}
					badge, accented := surfaceDisplayBadge(L(), s, res.DisplayBadge)
					if badge == "" {
						return
					}
					bg := pal.fill
					fg := style.Palette.TextMuted
					if accented {
						bg = pal.tint
						fg = style.Palette.Accent
					}
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(bg), style.NoShrink(true)).Children(func() {
						smallText(badge, fg, style.FontFeatures("tnum"), style.SingleLine(true))
					})
				})
				ui.Box().Style(style.Grow(1), style.MinWidth(0))
				if s.detached() {
					pin := iconButtonSized(iconPin, m.DevicePin(), sz(32), iconSize).Key("dev-pin").
						Style(style.TextColor(style.Palette.Text))
					if s.pinned {
						pin.Style(style.Background(pal.tint))
					}
					pin.OnClick(func() {
						if s.detachedWin != nil && s.detachedWin.win != nil {
							s.pinned = !s.pinned
							s.detachedWin.win.SetAlwaysOnTop(s.pinned)
							owner.markDirty()
						}
					})
					if s.detachedWin != nil && s.detachedWin.snapped {
						iconButtonSized(iconOpen, m.DeviceDetach(), sz(32), iconSize).Key("dev-detach-btn").
							Style(style.TextColor(style.Palette.Text)).
							OnClick(func() {
								owner.detachPluginSurface(s)
							})
					} else {
						iconButtonSized(iconPanelRight, m.DeviceDock(), sz(32), iconSize).Key("dev-dock-btn").
							Style(style.TextColor(style.Palette.Text)).
							OnClick(func() {
								owner.dockPluginSurface(s)
							})
					}
				} else {
					iconButtonSized(iconOpen, m.DeviceDetach(), sz(32), iconSize).Key("dev-detach-btn").
						Style(style.TextColor(style.Palette.Text)).
						OnClick(func() {
							owner.detachPluginSurface(s)
						})
					iconButtonSized(iconClose, m.CommonClose(), sz(32), iconSize).Key("dev-close-btn").
						Style(style.TextColor(style.Palette.Text)).
						OnClick(func() {
							owner.closePluginSurface(s)
						})
				}
			})
		})
		hline()

		// 中央区域：当插件声明右侧工具栏（AndroidMirror 风格）时，左画布 + 右 44px 竖向工具栏；
		// 折叠屏设备使用低眩光工作室灰黑舞台并在画布下方预留独立姿态条带，不遮挡手机屏幕。
		ui.Row().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Align(style.Stretch)).Children(func() {
			stageBg := func() style.Color {
				s.trackState()
				if s.foldable {
					return foldStageBgColor()
				}
				return style.RGB(0, 0, 0)
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(stageBg)).Children(func() {
				// 视频画布区，裁剪旋转/折叠过渡时的越界边角
				ui.Box().Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Background(stageBg), style.Overflow(style.Clip)).Ref(&s.stageRef).Children(func() {
					type canvasPhase struct {
						phase   int // 0=connecting, 1=error(no frame), 2=canvas
						errText string
						sid     string
					}
					ui.DynamicOn(func() canvasPhase {
						owner.sigs.track()
						s.pullFrame()
						s.mu.Lock()
						loading := s.loading
						errText := s.err
						sid := s.sessionID
						s.mu.Unlock()
						switch {
						case errText != "" && s.bitmap == nil:
							return canvasPhase{phase: 1, errText: errText}
						case loading || s.bitmap == nil:
							return canvasPhase{phase: 0, sid: sid}
						default:
							return canvasPhase{phase: 2, sid: sid}
						}
					}, func(cp canvasPhase) {
						switch cp.phase {
						case 1:
							ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(cardPad), style.Gap(pageGap)).Children(func() {
								ui.Icon(iconPhone).Style(style.FontSize(tileMedium()), style.TextColor(style.Palette.TextMuted))
								smallText(cp.errText, style.Palette.Danger)
								textButton(m.CommonRetry()).Key("dev-retry").OnClick(func() {
									owner.reconnectPluginSurface(s)
								})
							})
						case 0:
							ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
								bodyText(m.DeviceConnecting(), style.TextColor(style.Palette.TextMuted))
							})
							if cp.sid != "" {
								var cancel func()
								var poll func()
								poll = func() {
									if s.pullFrame() {
										s.invalidate(owner)
										return
									}
									cancel = afterUI(80*time.Millisecond, poll)
								}
								cancel = afterUI(80*time.Millisecond, poll)
								ui.OnCleanup(func() {
									if cancel != nil {
										cancel()
									}
								})
							}
						default:
							s.mu.Lock()
							res := s.result
							s.mu.Unlock()
							owner.drawPluginSurfaceCanvas(s, res)
						}
					})

					// 画面状态遮罩层：断连重连 / 息屏唤醒 / 隐私保护（FLAG_SECURE），仅订阅当前会话信号。
					ui.Dynamic(func() {
						s.trackState()
						if s.bitmap == nil {
							return
						}
						switch {
						case s.disconnected || s.err != "":
							ov := ui.Column().Key("ov-disconnected").Style(
								style.Position(style.Absolute),
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Background(pal.scrim),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Padding(cardPad),
								style.Gap(8),
							)
							// 消费断连遮罩背景的点击与滚轮，避免穿透命中下层画布。
							ov.OnPointer(func(ui.PointerEvent) {})
							ov.OnScroll(func(ui.ScrollEvent) bool { return true })
							ov.Children(func() {
								ui.Icon(iconPhone).Style(style.FontSize(tileMedium()), style.TextColor(white))
								bodyText(m.DeviceDisconnectedTitle(), style.TextColor(white), style.FontWeight(style.Weight(fwMedium)))
								if s.err != "" {
									smallText(s.err, style.Palette.Danger)
								}
								pressable(accentButton(m.DeviceControlReconnect())).Key("ov-reconnect").OnClick(func() {
									owner.reconnectPluginSurface(s)
								})
							})
						case s.screenState == "off":
							ov := ui.Column().Key("ov-screen-off").Style(
								style.Position(style.Absolute),
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Padding(cardPad),
							).Role(ui.RoleButton).Label(m.DeviceScreenWake())
							ov.OnClick(func() {
								owner.invokeSurfaceAction(s, "wake")
							})
							ov.Children(func() {
								// 居中圆角息屏浮卡：点按任意区域直接唤醒，不放厚重大按钮
								ui.Column().Style(
									style.MinWidth(sz(156)),
									style.Padding(16),
									style.Gap(8),
									style.Radius(rCard),
									style.Background(pal.band),
									style.BorderWidth(hairline),
									style.BorderColor(pal.line),
									style.Align(style.Center),
									style.Justify(style.Center),
									style.Hover(style.Background(pal.wash)),
									hoverColorTransition,
								).Children(func() {
									ui.Icon(iconMoonZzz).Style(style.FontSize(tileMedium()), style.TextColor(style.Palette.Text))
									bodyText(m.DeviceScreenOffTitle(), style.TextColor(style.Palette.Text), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
									smallText(m.DeviceScreenOffHint(), style.Palette.TextMuted, style.SingleLine(true))
								})
							})
						case s.screenState == "locked":
							// 锁屏后用纯黑遮罩盖住画布，避免残留锁屏前最后一帧画面。
							ui.Column().Key("ov-locked").Style(
								style.Position(style.Absolute),
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Background(style.RGB(0, 0, 0)),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Padding(cardPad),
							).IgnoreInput(true).Children(func() {
								ui.Column().Style(
									style.MinWidth(sz(156)),
									style.Padding(16),
									style.Gap(8),
									style.Radius(rCard),
									style.Background(pal.band),
									style.BorderWidth(hairline),
									style.BorderColor(pal.line),
									style.Align(style.Center),
									style.Justify(style.Center),
								).Children(func() {
									ui.Icon(iconLock).Style(style.FontSize(tileMedium()), style.TextColor(style.Palette.Text))
									bodyText(m.DeviceScreenLockedTitle(), style.TextColor(style.Palette.Text), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
									smallText(m.DeviceScreenLockedHint(), style.Palette.TextMuted, style.SingleLine(true))
								})
							})
						case s.screenState == "protected":
							ui.Column().Key("ov-protected").Style(
								style.Position(style.Absolute),
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Padding(cardPad),
							).IgnoreInput(true).Children(func() {
								ui.Column().Style(
									style.MinWidth(sz(156)),
									style.Padding(16),
									style.Gap(8),
									style.Radius(rCard),
									style.Background(pal.band),
									style.BorderWidth(hairline),
									style.BorderColor(pal.line),
									style.Align(style.Center),
									style.Justify(style.Center),
								).Children(func() {
									ui.Icon(iconLock).Style(style.FontSize(tileMedium()), style.TextColor(style.Palette.Text))
									bodyText(m.DeviceScreenProtectedTitle(), style.TextColor(style.Palette.Text), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
									smallText(m.DeviceScreenProtectedHint(), style.Palette.TextMuted, style.SingleLine(true))
								})
							})
						}
					})

					// 本地触点/双指反馈 + Agent 虚拟点击/滑动光标叠层
					owner.drawSurfaceOverlayMarks(s)

					// 仅非右侧栏布局显示顶部浮层 toast（右侧栏布局已在底部状态栏展示，避免重复）
					ui.Dynamic(func() {
						s.trackState()
						_ = curTheme()
						s.mu.Lock()
						isRightRail := s.result.ToolbarLayout == "right"
						s.mu.Unlock()
						if isRightRail {
							return
						}
						if s.status != "" && time.Now().Before(s.statusUntil) {
							toast := ui.Box().Style(style.Position(style.Absolute), style.Top(8), style.Left(pageGap), style.Padding(4, 8)).IgnoreInput(true)
							if s.statusAnimatedUntil.Equal(s.statusUntil) {
								floatingStatic(toast)
							} else {
								s.statusAnimatedUntil = s.statusUntil
								floating(toast)
							}
							toast.Children(func() {
								smallText(s.status, style.Palette.Text, style.SingleLine(true))
							})
							ui.OnCleanup(c.After(250*time.Millisecond, func() { s.bumpState(owner) }))
						} else {
							s.statusAnimatedUntil = time.Time{}
						}
					})
					ui.DynamicOn(func() *pluginCapturePreview {
						owner.sigs.track()
						return s.preview
					}, func(pv *pluginCapturePreview) {
						if pv != nil {
							owner.drawPluginCapturePreview(s)
						}
					})

					// 折叠屏底部一体化三按钮胶囊 + 贴顶滑块抽屉（1:1 对齐 Claude 模拟器，居中悬浮于画布底缘）
					owner.drawFoldPoseDock(s)
				})
			})

			// 右侧 44px 竖向工具栏（AndroidMirror 风格）
			ui.DynamicOn(func() string {
				owner.sigs.track()
				s.mu.Lock()
				layout := s.result.ToolbarLayout
				sid := s.sessionID
				s.mu.Unlock()
				if layout == "right" && sid != "" {
					return sid
				}
				return ""
			}, func(sid string) {
				if sid == "" {
					return
				}
				s.mu.Lock()
				res := s.result
				s.mu.Unlock()
				owner.drawPluginSurfaceRightRail(s, res)
			})
		})

		// 底部栏：右侧竖栏模式渲染 AndroidMirror 风格状态栏（含右下角 FPS）；否则渲染传统底栏
		ui.DynamicOn(func() string {
			owner.sigs.track()
			s.mu.Lock()
			ok := !s.loading && s.sessionID != ""
			sid := s.sessionID
			layout := s.result.ToolbarLayout
			s.mu.Unlock()
			if !ok {
				return ""
			}
			return layout + ":" + sid
		}, func(key string) {
			if key == "" {
				return
			}
			s.mu.Lock()
			res := s.result
			s.mu.Unlock()
			if res.ToolbarLayout == "right" {
				owner.drawPluginSurfaceBottomBar(s, true)
			} else if s.err == "" {
				hline()
				owner.drawPluginSurfaceToolbar(s, res)
			}
		})
	})
}

// surfaceFittedRectForFold 为折叠屏按「展开内屏 1:1 物理尺寸」作为参考基准计算渲染区域：
// 内屏始终居中占满可用舞台；合盖外屏严格落在折叠后居中半幅机身（竖折宽为内屏 1/2、横折高为内屏 1/2），
// 确保 0°↔180° 连续折合与触控坐标 0px 跳变。
func surfaceFittedRectForFold(box ui.Rect, size image.Point, isInner bool, axis string) (ox, oy, fw, fh, scale float32) {
	if size.X <= 0 || size.Y <= 0 || box.W <= 0 || box.H <= 0 {
		return 0, 0, 0, 0, 0
	}
	padSide := deviceFoldStagePad() + sz(22)
	padTop := deviceFoldStagePad() + sz(4)
	// 底部留出三按钮胶囊 + 贴顶滑块抽屉与工作室呼吸留白，使机身占比与 Claude 桌面端（~68% 宽）一致。
	padBottom := deviceFoldBarHeight() + sz(42)
	availW := max(box.W-padSide*2, 1)
	availH := max(box.H-padTop-padBottom, 1)
	var refW, refH float32 = 1280, 900
	if axis == "horizontal" {
		refW, refH = 900, 1280
	}
	refScale := min(availW/refW, availH/refH)
	bookW, bookH := refW*refScale, refH*refScale
	bookX := (box.W - bookW) / 2
	bookY := padTop + (availH-bookH)/2
	if isInner {
		return bookX, bookY, bookW, bookH, min(bookW/float32(size.X), bookH/float32(size.Y))
	}
	if axis == "horizontal" {
		coverW, coverH := bookW, bookH/2
		coverX, coverY := bookX, bookY+bookH/4
		return coverX, coverY, coverW, coverH, min(coverW/float32(size.X), coverH/float32(size.Y))
	}
	coverW, coverH := bookW/2, bookH
	coverX, coverY := bookX+bookW/4, bookY
	return coverX, coverY, coverW, coverH, min(coverW/float32(size.X), coverH/float32(size.Y))
}

func surfaceFittedRect(box ui.Rect, size image.Point, foldable bool) (ox, oy, fw, fh, scale float32) {
	if foldable {
		return surfaceFittedRectForFold(box, size, true, "vertical")
	}
	if size.X <= 0 || size.Y <= 0 || box.W <= 0 || box.H <= 0 {
		return 0, 0, 0, 0, 0
	}
	w, h := float32(size.X), float32(size.Y)
	scale = min(box.W/w, box.H/h)
	fw, fh = w*scale, h*scale
	ox = (box.W - fw) / 2
	oy = (box.H - fh) / 2
	return ox, oy, fw, fh, scale
}

func surfacePixelFor(box ui.Rect, size image.Point, x, y float32, foldable bool) (image.Point, bool) {
	ox, oy, _, _, scale := surfaceFittedRect(box, size, foldable)
	if scale <= 0 {
		return image.Point{}, false
	}
	w, h := float32(size.X), float32(size.Y)
	dx, dy := (x-ox)/scale, (y-oy)/scale
	inside := dx >= 0 && dy >= 0 && dx < w && dy < h
	return image.Pt(max(0, min(int(dx), size.X-1)), max(0, min(int(dy), size.Y-1))), inside
}

func surfacePixelForSession(s *pluginSurfaceSession, box ui.Rect, size image.Point, x, y float32) (image.Point, bool) {
	if s == nil || !s.foldable {
		return surfacePixelFor(box, size, x, y, false)
	}
	isInner := s.foldInner
	if s.foldSide != "" {
		isInner = s.foldSide == "inner"
	}
	ox, oy, _, _, scale := surfaceFittedRectForFold(box, size, isInner, cmp.Or(s.foldAxis, "vertical"))
	if scale <= 0 {
		return image.Point{}, false
	}
	w, h := float32(size.X), float32(size.Y)
	dx, dy := (x-ox)/scale, (y-oy)/scale
	inside := dx >= 0 && dy >= 0 && dx < w && dy < h
	return image.Pt(max(0, min(int(dx), size.X-1)), max(0, min(int(dy), size.Y-1))), inside
}

func mirrorSurfacePoint(pt, size image.Point, mode surfaceGestureMode) image.Point {
	switch mode {
	case surfaceGesturePinch:
		return image.Pt(max(0, min(size.X-1, size.X-1-pt.X)), max(0, min(size.Y-1, size.Y-1-pt.Y)))
	case surfaceGestureTilt:
		return image.Pt(pt.X, max(0, min(size.Y-1, size.Y-1-pt.Y)))
	default:
		return pt
	}
}

func (a *app) drawPluginSurfaceCanvas(s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	owner := a.windowOwner()
	_, pal := curPalette()
	screen := ui.Box().Key("dev-screen-"+s.deviceID).Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.screenRef).
		TextClient(&surfaceTextClient{owner: owner, sess: s, res: res})
	screen.OnFocus(func(on bool) {
		s.screenFocused = on
		owner.refreshMenu()
	})
	dropHotSig := ui.NewSignal(s.dropHot)
	dropZoneSig := ui.NewSignal(s.dropZone)
	if res.Drop.Enabled {
		// 使用成套 OnFileDragOver + OnFileDragMove + OnFileDrop，确保双热区悬停位置实时触发。
		screen.OnFileDragOver(func(over bool) {
			s.dropHot = over
			dropHotSig.Set(over)
			if !over {
				s.dropZone = ""
				dropZoneSig.Set("")
			}
		})
		screen.OnFileDragMove(func(at ui.Point) {
			if !res.Drop.DualZones {
				return
			}
			box := s.screenRef.Bounds()
			_, ly, ok := s.screenRef.WindowToLocal(at.X, at.Y)
			if !ok {
				ly = at.Y - box.Y
			}
			zone := "bottom"
			if box.H > 0 && ly < box.H/2 {
				zone = "top"
			}
			if s.dropZone != zone {
				s.dropZone = zone
				dropZoneSig.Set(zone)
			}
		})
		screen.OnFileDrop(func(paths []string) {
			s.dropHot = false
			dropHotSig.Set(false)
			zone := cmp.Or(s.dropZone, "bottom")
			s.dropZone = ""
			dropZoneSig.Set("")
			if len(paths) > 0 {
				if isAPKFileList(paths) || !res.Drop.DualZones {
					zone = ""
				}
				owner.sendSurfaceInput(s, plugin.SurfaceInput{
					Kind:     "drop",
					Paths:    paths,
					DropZone: zone,
				})
			}
		})
	}

	animScale := ui.NewAnimated(1, ui.Animation{Duration: 300 * time.Millisecond, Ease: ui.EaseOut})
	animRotZ := ui.NewAnimated(0, ui.Animation{Duration: 340 * time.Millisecond, Ease: ui.EaseOut})
	animRotX := ui.NewAnimated(0, ui.Animation{Duration: 340 * time.Millisecond, Ease: ui.EaseOut})
	animRotY := ui.NewAnimated(0, ui.Animation{Duration: 340 * time.Millisecond, Ease: ui.EaseOut})
	animOp := ui.NewAnimated(1, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut, NonMotion: true})
	originX := ui.NewSignal(float32(0.5))
	originY := ui.NewSignal(float32(0.5))

	// 折叠屏双独立 GPU 动画通道：
	// - bendAngle：内屏对称折角（a4）与外屏微启角（0..22°），拖动走 ω=14 临界阻尼弹簧，预设走 420ms 柔和缓动；
	// - flipProg：0.0(外屏) ↔ 1.0(内屏) 原子翻盖进度，仅在跨过 47°/53° 迟滞线时触发 520ms 刚体翻盖。
	foldEase := ui.CubicBezier(0.30, 0.06, 0.20, 1.0)
	foldBendPresetAnim := ui.Animation{Duration: 420 * time.Millisecond, Ease: foldEase}
	foldBendDragSpring := ui.Animation{Spring: ui.SpringOptions{Stiffness: 196, Damping: 28, Mass: 1}}
	foldFlipAnim := ui.Animation{Duration: 520 * time.Millisecond, Ease: foldEase}
	bendAngle := ui.NewAnimated(float32(clampFoldAngle(s.foldAngle)), foldBendPresetAnim)
	initFlip := float32(0)
	if s.ensureFoldSideSig().Peek() == "inner" {
		initFlip = 1
	}
	flipProg := ui.NewAnimated(initFlip, foldFlipAnim)
	var lastFoldTargetSeq uint64
	ui.Watch(s.ensureFoldTargetSig().Get, func(ev, _ foldAngleTarget) {
		if ev.seq == 0 || ev.seq == lastFoldTargetSeq {
			return
		}
		lastFoldTargetSeq = ev.seq
		target := float32(clampFoldAngle(ev.angle))
		switch ev.mode {
		case "jump":
			bendAngle.Jump(target)
		case "drag":
			bendAngle.Animate(target, foldBendDragSpring)
		default:
			bendAngle.Animate(target, foldBendPresetAnim)
		}
	})
	ui.Watch(s.ensureFoldSideSig().Get, func(side, prev string) {
		if side == prev {
			return
		}
		if side == "inner" {
			flipProg.Animate(1, foldFlipAnim)
		} else {
			flipProg.Animate(0, foldFlipAnim)
		}
	})

	var lastMotionSeq uint64
	ui.Watch(s.ensureMotionSig().Get, func(ev, _ surfaceMotionEvent) {
		if ev.seq == 0 || ev.seq == lastMotionSeq {
			return
		}
		lastMotionSeq = ev.seq
		// 对齐 Claude 桌面端旋转曲线 Ty: 300ms cubic-bezier(0.4, 0.07, 0.67, 1)
		rotEase := ui.CubicBezier(0.4, 0.07, 0.67, 1)
		outAnim := ui.Animation{Duration: 300 * time.Millisecond, Ease: rotEase}
		fadeAnim := ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut, NonMotion: true}
		switch ev.kind {
		case "rotate_start":
			originX.Set(0.5)
			originY.Set(0.5)
		case "rotate_settled":
			originX.Set(0.5)
			originY.Set(0.5)
			animRotZ.Jump(-90)
			animRotZ.Animate(0, outAnim)
			animScale.Jump(0.95)
			animScale.Animate(1, outAnim)
			animOp.Animate(1, fadeAnim)
		case "settle_neutral":
			animRotZ.Animate(0, outAnim)
			animRotX.Animate(0, outAnim)
			animRotY.Animate(0, outAnim)
			animScale.Animate(1, outAnim)
			animOp.Animate(1, fadeAnim)
		}
	})

	screen.Children(func() {
		ui.DynamicOn(func() bool {
			s.trackState()
			return s.foldable
		}, func(foldable bool) {
			if foldable {
				owner.drawFoldableBookCanvas(s, res, bendAngle, flipProg, animScale, animRotZ, animRotX, animRotY, animOp, originX, originY)
				return
			}
			ui.Box().Key("dev-screen-motion-"+s.deviceID).Style(
				style.Width(style.Fill),
				style.Height(style.Fill),
				ui.LivePose(func() style.Transform {
					return style.Transform{
						Scale:   animScale.Get(),
						Rotate:  animRotZ.Get(),
						OriginX: style.Frac(originX.Get()),
						OriginY: style.Frac(originY.Get()),
					}
				}),
				ui.LiveOpacity(animOp),
			).Children(func() {
				ui.Image(s.bitmap).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
			})
		})
		ui.Dynamic(func() {
			if !dropHotSig.Get() || !res.Drop.Enabled {
				return
			}
			m := L()
			curZone := dropZoneSig.Get()
			if !res.Drop.DualZones {
				label := m.DeviceDropInstallAPK()
				if res.Drop.AcceptDirs {
					label = m.DeviceToolUpload()
				}
				ui.Column().Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Background(pal.scrim), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).IgnoreInput(true).Children(func() {
					ui.Icon(iconPlus).Style(style.FontSize(tileMedium()), style.TextColor(white))
					bodyText(label, style.TextColor(white), style.FontWeight(style.Weight(fwMedium)))
				})
				return
			}
			ui.Column().Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Background(pal.scrim), style.Padding(12), style.Gap(8)).IgnoreInput(true).Children(func() {
				topActive := curZone == "top"
				botActive := curZone != "top"
				zoneBox := func(key string, active bool, glyph *ui.SVG, label string) {
					bg := style.Transparent
					border := pal.line
					if active {
						bg = pal.tint
						border = style.Palette.Accent
					}
					ui.Column().Key(key).Style(
						style.Grow(1),
						style.Width(style.Fill),
						style.Radius(rCard),
						style.Background(bg),
						style.BorderWidth(2),
						style.BorderColor(border),
						style.Align(style.Center),
						style.Justify(style.Center),
						style.Gap(6),
					).Children(func() {
						ui.Icon(glyph).Style(style.FontSize(tileMedium()), style.TextColor(white))
						bodyText(label, style.TextColor(white), style.FontWeight(style.Weight(fwMedium)))
					})
				}
				zoneBox("drop-zone-top", topActive, iconImage, m.DeviceDropPhotos())
				zoneBox("drop-zone-bot", botActive, iconFolder, m.DeviceDropDownloads())
			})
		})
	})

	currentSize := func() image.Point {
		if s.frameW > 0 && s.frameH > 0 {
			return image.Pt(s.frameW, s.frameH)
		}
		return image.Pt(res.Width, res.Height)
	}

	// 仅绑定插件实际声明支持的工具栏快捷键，保持与 posse.ios 兼容。
	if surfaceHasAction(res, "back") {
		owner.bindShortcutIn(screen, "deviceBack", func() { owner.invokeSurfaceAction(s, "back") })
	}
	if surfaceHasAction(res, "home") {
		owner.bindShortcutIn(screen, "deviceHome", func() { owner.invokeSurfaceAction(s, "home") })
	}
	if surfaceHasAction(res, "recent") {
		owner.bindShortcutIn(screen, "deviceRecent", func() { owner.invokeSurfaceAction(s, "recent") })
	}
	if surfaceHasAction(res, "screenshot") {
		owner.bindShortcutIn(screen, "deviceCapture", func() { owner.invokeSurfaceAction(s, "screenshot") })
	}
	owner.bindShortcutIn(screen, "deviceReconnect", func() { owner.reconnectPluginSurface(s) })

	screen.OnPointer(func(ev ui.PointerEvent) {
		if s.disconnected {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			// 右键单击（未按 Ctrl）仅在插件声明支持 "back" 时触发返回；Ctrl+右键进入双指捏合。
			if ev.Button == 1 && ev.Mods&ui.Ctrl == 0 {
				if surfaceHasAction(res, "back") {
					s.screenRef.Focus()
					owner.reclaimPluginDevice(s.pluginID, s.deviceID)
					owner.invokeSurfaceAction(s, "back")
				}
				return
			}
			if ev.Button != 0 && !(ev.Button == 1 && ev.Mods&ui.Ctrl != 0) {
				return
			}
			box := s.screenRef.Bounds()
			size := currentSize()
			pt, inside := surfacePixelForSession(s, box, size, ev.X, ev.Y)
			if !inside {
				return
			}
			s.screenRef.Focus()
			if s.aiActive {
				s.clearAIPointer()
				if !s.manualHold {
					s.showReclaimTakeOverHint(owner)
				}
				s.bumpState(owner)
			}
			owner.reclaimPluginDevice(s.pluginID, s.deviceID)
			mode := surfaceGestureSingle
			if ev.Mods&ui.Ctrl != 0 && res.SupportsPinch {
				mode = surfaceGesturePinch
			} else if ev.Mods&ui.Shift != 0 && res.SupportsTilt {
				mode = surfaceGestureTilt
			}
			s.gestureEpoch++
			ep := s.gestureEpoch
			s.gesture = surfaceGestureState{
				down:    true,
				mode:    mode,
				start:   pt,
				startAt: time.Now(),
				last:    pt,
				trail:   []image.Point{pt},
				size:    size,
				box:     box,
				epoch:   ep,
			}
			owner.sendSurfaceTouch(s, "down", pt, size, mode)
			if s.touchFeedback {
				s.bumpState(owner)
				if mode == surfaceGestureSingle {
					afterUI(460*time.Millisecond, func() {
						if s.gesture.down && s.gesture.epoch == ep {
							s.bumpState(owner)
						}
					})
				}
			}
		case ui.PointerMove:
			if !s.gesture.down {
				return
			}
			pt, _ := surfacePixelForSession(s, s.gesture.box, s.gesture.size, ev.X, ev.Y)
			s.gesture.last = pt
			if d := math.Hypot(float64(pt.X-s.gesture.start.X), float64(pt.Y-s.gesture.start.Y)); d > s.gesture.maxDist {
				s.gesture.maxDist = d
			}
			if s.touchFeedback && s.gesture.mode == surfaceGestureSingle {
				n := len(s.gesture.trail)
				if n == 0 || math.Hypot(float64(pt.X-s.gesture.trail[n-1].X), float64(pt.Y-s.gesture.trail[n-1].Y)) >= 8 {
					if n >= 24 {
						copy(s.gesture.trail, s.gesture.trail[1:])
						s.gesture.trail[n-1] = pt
					} else {
						s.gesture.trail = append(s.gesture.trail, pt)
					}
				}
			}
			owner.sendSurfaceTouch(s, "move", pt, s.gesture.size, s.gesture.mode)
			if s.touchFeedback {
				s.bumpState(owner)
			}
		case ui.PointerRelease:
			if !s.gesture.down {
				return
			}
			pt, _ := surfacePixelForSession(s, s.gesture.box, s.gesture.size, ev.X, ev.Y)
			mode := s.gesture.mode
			szPt := s.gesture.size
			s.gesture = surfaceGestureState{}
			owner.sendSurfaceTouch(s, "up", pt, szPt, mode)
			if s.touchFeedback {
				s.bumpState(owner)
			}
		case ui.PointerCancel:
			owner.cancelSurfaceGesture(s)
		}
	})
	screen.OnScroll(func(ev ui.ScrollEvent) bool {
		if s.disconnected {
			return true
		}
		if ev.Momentum {
			return true
		}
		if s.aiActive {
			s.clearAIPointer()
			owner.reclaimPluginDevice(s.pluginID, s.deviceID)
			s.bumpState(owner)
		}
		box := s.screenRef.Bounds()
		size := currentSize()
		pt, inside := surfacePixelForSession(s, box, size, ev.X, ev.Y)
		if !inside {
			pt = image.Pt(size.X/2, size.Y/2)
		}
		var phase string
		switch ev.Phase {
		case ui.ScrollBegan:
			phase = "began"
		case ui.ScrollMoved:
			phase = "changed"
		case ui.ScrollEnded:
			phase = "ended"
		case ui.ScrollCanceled:
			phase = "canceled"
		}
		owner.sendSurfaceInput(s, plugin.SurfaceInput{
			Kind:     "scroll",
			X:        pt.X,
			Y:        pt.Y,
			Width:    size.X,
			Height:   size.Y,
			DeltaX:   float64(ev.DX),
			DeltaY:   float64(ev.DY),
			Precise:  ev.Precise,
			Momentum: ev.Momentum,
			Phase:    phase,
		})
		return true
	})
	screen.OnKey(func(ev ui.KeyEvent) bool {
		if s.disconnected {
			return false
		}
		// 保留系统级 Cmd 快捷键（编辑命令 copy/paste/cut/selectAll/undo/redo 由 TextClient.Command 接管）。
		if ev.Mods&ui.Cmd != 0 {
			return false
		}
		if keyName := surfaceControlKeyName(ev); keyName != "" {
			if s.aiActive {
				s.clearAIPointer()
				owner.reclaimPluginDevice(s.pluginID, s.deviceID)
				s.bumpState(owner)
			}
			owner.sendSurfaceInput(s, plugin.SurfaceInput{
				Kind:   "key",
				Key:    keyName,
				Mods:   uint32(ev.Mods),
				Repeat: ev.Repeat,
			})
			return true
		}
		return false
	})
}

func (a *app) drawPluginSurfaceToolbar(s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	owner := a.windowOwner()
	m := L()
	_, pal := curPalette()

	var primary, overflow []plugin.ToolbarItem
	for _, it := range res.Toolbar {
		if it.Group == "overflow" {
			overflow = append(overflow, it)
		} else {
			primary = append(primary, it)
		}
	}

	ui.Column().Style(style.NoShrink(true), style.Width(style.Fill), style.Background(pal.band), style.Padding(6, 8), style.Gap(6)).Children(func() {
		owner.reactive(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Align(style.Center)).Children(func() {
				for _, item := range primary {
					it := item
					glyph := surfaceToolbarIcon(s, it)
					label := surfaceToolbarLabel(m, it)
					btn := iconButtonSized(glyph, label, compactBox(), smallIcon()).Key("dev-tb-" + it.ID).Disabled(it.Disabled)
					active := it.Active || (it.ID == "audio" && s.audioOn) || (it.ID == "record" && s.recording)
					if active {
						btn.Style(style.Background(pal.tint))
					}
					btn.OnClick(func() {
						owner.invokeSurfaceAction(s, it.ID)
					})
				}
				ui.Box().Style(style.Grow(1), style.MinWidth(0))
				if len(overflow) > 0 {
					more := iconButtonSized(iconMore, m.DiscMore(), compactBox(), smallIcon()).Key("dev-tb-more")
					menuButton(more, func(pm *popMenu) {
						for _, it := range overflow {
							if pm.Item(surfaceToolbarLabel(m, it)).Disabled(it.Disabled).Chosen() {
								if it.ToolKind != "" {
									owner.openPluginToolDialog(s, it.ToolKind)
								} else {
									owner.invokeSurfaceAction(s, it.ID)
								}
							}
						}
					})
				}
			})
		})

		draftSig := ptrSignal(&s.draft, nil)
		in := ui.TextInput(draftSig).Placeholder(m.DeviceInputPlaceholder())
		in.Element.Key("dev-text-"+s.deviceID).Style(style.Width(style.Fill), style.Height(sz(28)))
		in.OnSubmit(func() {
			text := strings.TrimSpace(draftSig.Peek())
			draftSig.Set("")
			s.draft = ""
			if text != "" {
				owner.sendSurfaceInput(s, plugin.SurfaceInput{
					Kind: "text",
					Text: text,
				})
			}
		})
	})
}

func surfaceToolbarIcon(s *pluginSurfaceSession, it plugin.ToolbarItem) *ui.SVG {
	switch it.ID {
	case "back":
		return iconDeviceBack
	case "home":
		return iconHome
	case "recent":
		return iconRecents
	case "audio":
		if s != nil && s.audioOn {
			return iconVolume
		}
		return iconMute
	case "record":
		if s != nil && s.recording {
			return iconPause
		}
		return iconVideoCamera
	case "screenshot":
		return iconCamera
	case "rotate":
		return iconRotateScreen
	case "throttle":
		return iconGauge
	case "screen_off_control":
		return iconPhoneLock
	case "notifications":
		return iconBellOutline
	case "control_center":
		return iconSliders
	case "fit_window":
		return iconFitWindow
	case "lock", "power":
		return iconPower
	case "shake":
		return iconRefresh
	case "logs":
		return iconTerminal
	case "sim_env":
		return iconAppearance
	case "apps":
		return iconExtensions
	case "files":
		return iconFolder
	case "clipboard":
		return iconPaste
	default:
		return iconPhone
	}
}

func surfaceToolbarLabel(m locales.Messages, it plugin.ToolbarItem) string {
	switch it.ID {
	case "back":
		return m.DeviceControlBack()
	case "home":
		return m.DeviceControlHome()
	case "recent":
		return m.DeviceControlRecent()
	case "audio":
		return m.DeviceAudio()
	case "record":
		return m.DeviceRecord()
	case "screenshot":
		return m.DeviceControlScreenshot()
	case "lock", "power":
		return m.DeviceControlPower()
	case "rotate":
		return m.DeviceControlRotate()
	case "throttle":
		return m.DeviceControlThrottle()
	case "screen_off_control":
		return m.DeviceControlScreenOff()
	case "notifications":
		return m.DeviceControlNotifications()
	case "control_center":
		return m.DeviceControlControlCenter()
	case "fit_window":
		return m.DeviceControlFitWindow()
	case "prefs":
		return m.DeviceToolPrefs()
	case "files":
		return m.DeviceToolFiles()
	case "proxy":
		return m.DeviceToolProxy()
	case "hotspot":
		return m.DeviceToolHotspot()
	case "apps":
		return m.DeviceToolApps()
	case "logs":
		return m.DeviceToolLogs()
	case "sim_env":
		return m.DeviceToolSimEnv()
	case "runner":
		return m.DeviceToolRunner()
	case "shake":
		return m.DeviceControlShake()
	case "clipboard":
		return m.DeviceClipboardTitle()
	case "touch_feedback":
		return m.DeviceTouchFeedbackTitle()
	case "reboot":
		return m.DeviceRebootAction()
	default:
		if it.TitleZh != "" && isChineseLocale() {
			return it.TitleZh
		}
		return cmp.Or(it.Title, it.ID)
	}
}

func (a *app) sendSurfaceTouch(s *pluginSurfaceSession, action string, pt, size image.Point, mode surfaceGestureMode) {
	send := func(pointerID int, p image.Point) {
		a.sendSurfaceInput(s, plugin.SurfaceInput{
			Kind:      "touch",
			Action:    action,
			PointerID: pointerID,
			X:         p.X,
			Y:         p.Y,
			Width:     size.X,
			Height:    size.Y,
		})
	}
	if mode != surfaceGestureSingle {
		// 先发第二指再发第一指，让接收端在收到第一指时能直接合成完整双指帧，避免单指起手与半帧抖动。
		send(2, mirrorSurfacePoint(pt, size, mode))
	}
	send(1, pt)
}

func (a *app) sendSurfaceInput(s *pluginSurfaceSession, in plugin.SurfaceInput) {
	if s == nil {
		return
	}
	s.enqueueInput(in)
}

func (a *app) invokeSurfaceAction(s *pluginSurfaceSession, actionID string) {
	if actionID == "rotate" && s != nil && !s.disconnected {
		// 显式点击旋转时立刻解除折叠回声保护，确保旋转后的新折轴与新帧立即落位不延迟。
		s.foldMu.Lock()
		s.foldDraggingUntil = time.Time{}
		s.foldMu.Unlock()
		s.triggerMotion(a.windowOwner(), "rotate_start", s.foldAxis)
	}
	a.invokeSurfaceActionWithPayload(s, actionID, nil)
}

func (a *app) reclaimPluginDevice(pluginID, deviceID string) {
	c := a.windowOwner().baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.reclaim", map[string]string{
			"pluginId": pluginID,
			"deviceId": deviceID,
		}, nil)
	}()
}

type pluginHoldEvent struct {
	PluginID  string `json:"pluginId"`
	DeviceID  string `json:"deviceId"`
	Active    bool   `json:"active"`
	Since     int64  `json:"since,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func pluginHoldMapKey(pluginID, deviceID string) string {
	id := strings.TrimSpace(deviceID)
	if pluginID == plugin.OfficialIOS {
		id = strings.ToLower(strings.ReplaceAll(id, "-", ""))
	}
	return pluginID + "\x00" + id
}

func (a *app) currentPluginHold(pluginID, deviceID string) (bool, int64) {
	owner := a.windowOwner()
	key := pluginHoldMapKey(pluginID, deviceID)
	owner.pluginDev.mu.RLock()
	exp, ok := owner.pluginDev.holds[key]
	owner.pluginDev.mu.RUnlock()
	if !ok {
		return false, 0
	}
	if exp > 0 && time.Now().Unix() >= exp {
		return false, 0
	}
	return true, exp
}

func (s *pluginSurfaceSession) clearReclaimHint() {
	if s.reclaimHintTimer != nil {
		s.reclaimHintTimer.Stop()
		s.reclaimHintTimer = nil
	}
	s.reclaimHintUntil = time.Time{}
}

func (s *pluginSurfaceSession) showReclaimTakeOverHint(owner *app) {
	s.clearReclaimHint()
	s.reclaimHintUntil = time.Now().Add(5 * time.Second)
	s.reclaimHintTimer = time.AfterFunc(5*time.Second, func() {
		owner.runOnMainQuiet(func() {
			if !s.reclaimHintUntil.IsZero() && !time.Now().Before(s.reclaimHintUntil) {
				s.reclaimHintUntil = time.Time{}
				s.reclaimHintTimer = nil
				s.bumpState(owner)
			}
		})
	})
}

func (a *app) syncPluginHoldToSurfaces(pluginID, deviceID string, active bool, expiresAt int64) {
	owner := a.windowOwner()
	wantKey := pluginHoldMapKey(pluginID, deviceID)
	owner.pluginDev.mu.RLock()
	var targets []*pluginSurfaceSession
	if owner.pluginDev.docked != nil && pluginHoldMapKey(owner.pluginDev.docked.pluginID, owner.pluginDev.docked.deviceID) == wantKey {
		targets = append(targets, owner.pluginDev.docked)
	}
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.sess != nil && pluginHoldMapKey(slot.sess.pluginID, slot.sess.deviceID) == wantKey {
			targets = append(targets, slot.sess)
		}
	}
	owner.pluginDev.mu.RUnlock()
	for _, sess := range targets {
		sess.manualHold = active
		sess.manualHoldUntil = expiresAt
		if active {
			sess.clearAIPointer()
			sess.clearReclaimHint()
		}
		sess.bumpState(owner)
	}
}

func (a *app) onPluginHoldChanged(ev pluginHoldEvent) {
	owner := a.windowOwner()
	key := pluginHoldMapKey(ev.PluginID, ev.DeviceID)
	owner.pluginDev.mu.Lock()
	if owner.pluginDev.holds == nil {
		owner.pluginDev.holds = map[string]int64{}
	}
	if ev.Active {
		owner.pluginDev.holds[key] = ev.ExpiresAt
	} else {
		delete(owner.pluginDev.holds, key)
	}
	owner.pluginDev.mu.Unlock()
	owner.runOnMainQuiet(func() {
		owner.syncPluginHoldToSurfaces(ev.PluginID, ev.DeviceID, ev.Active, ev.ExpiresAt)
	})
}

func (a *app) refreshPluginHolds() {
	owner := a.windowOwner()
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var out struct {
			Holds []pluginHoldEvent `json:"holds"`
		}
		if err := c.Call(ctx, "plugin.holds", nil, &out); err != nil {
			return
		}
		next := make(map[string]int64, len(out.Holds))
		for _, h := range out.Holds {
			if h.Active && h.PluginID != "" && h.DeviceID != "" {
				next[pluginHoldMapKey(h.PluginID, h.DeviceID)] = h.ExpiresAt
			}
		}
		owner.pluginDev.mu.Lock()
		owner.pluginDev.holds = next
		var all []*pluginSurfaceSession
		if owner.pluginDev.docked != nil {
			all = append(all, owner.pluginDev.docked)
		}
		for _, slot := range owner.pluginDev.detached {
			if slot != nil && slot.sess != nil {
				all = append(all, slot.sess)
			}
		}
		owner.pluginDev.mu.Unlock()
		owner.runOnMainQuiet(func() {
			for _, sess := range all {
				exp, ok := next[pluginHoldMapKey(sess.pluginID, sess.deviceID)]
				if sess.manualHold != ok || sess.manualHoldUntil != exp {
					sess.manualHold = ok
					sess.manualHoldUntil = exp
					if ok {
						sess.clearAIPointer()
						sess.clearReclaimHint()
					}
					sess.bumpState(owner)
				}
			}
		})
	}()
}

func (a *app) setPluginDeviceHold(pluginID, deviceID string, hold bool) {
	owner := a.windowOwner()
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var out pluginHoldEvent
		if err := c.Call(ctx, "plugin.setHold", map[string]any{
			"pluginId": pluginID,
			"deviceId": deviceID,
			"hold":     hold,
		}, &out); err != nil {
			return
		}
		if out.PluginID != "" && out.DeviceID != "" {
			owner.onPluginHoldChanged(out)
		}
	}()
}

func (a *app) showPluginCapturePreview(s *pluginSurfaceSession, capRes plugin.CaptureResult) {
	if s == nil || capRes.Path == "" {
		return
	}
	isVideo := capRes.Kind == "recording"
	var pngBytes []byte
	var thumb *ui.Bitmap
	if !isVideo {
		if data, err := os.ReadFile(capRes.Path); err == nil {
			pngBytes = data
			if img, err := png.Decode(bytes.NewReader(data)); err == nil {
				if rgba, ok := img.(*image.RGBA); ok {
					thumb = ui.NewBitmap(rgba)
				} else if s.lastFrame != nil {
					thumb = ui.NewBitmap(s.lastFrame)
				}
			}
		}
	}
	if thumb == nil {
		if s.lastFrame != nil {
			thumb = ui.NewBitmap(s.lastFrame)
		} else if s.lastNV12 != nil {
			thumb = ui.NewBitmap(s.lastNV12.ToRGBA(nil))
		}
	}
	s.preview = &pluginCapturePreview{
		path:      capRes.Path,
		name:      filepath.Base(capRes.Path),
		thumb:     thumb,
		pngBytes:  pngBytes,
		isVideo:   isVideo,
		remaining: pluginCapturePreviewDuration,
		lastTick:  time.Now(),
	}
	s.invalidate(a.windowOwner())
}

func pluginCaptureDragData(pv *pluginCapturePreview) transfer.Data {
	if pv == nil || pv.path == "" {
		return transfer.Data{}
	}
	var reps []transfer.Representation
	if files, err := transfer.FileData(pv.path); err == nil {
		for _, f := range []transfer.Format{transfer.FileList, transfer.URIList} {
			if b, err := files.Read(f); err == nil && len(b) > 0 {
				reps = append(reps, transfer.Bytes(f, b))
			}
		}
	}
	if len(pv.pngBytes) > 0 {
		reps = append(reps, transfer.Bytes(transfer.PNG, pv.pngBytes))
	}
	if len(reps) == 0 {
		return transfer.TextData(pv.path)
	}
	return transfer.New(transfer.NewItem(reps...))
}

func (a *app) drawPluginCapturePreview(s *pluginSurfaceSession) {
	c := ui.Current()
	owner := a.windowOwner()
	pv := s.preview
	if pv == nil {
		return
	}
	m := L()
	_, pal := curPalette()
	card := elevFloat(ui.Row().Key("device-preview-card").Style(style.Position(style.Absolute), style.Left(pageGap), style.Bottom(pageGap), style.Padding(8), style.Gap(8), style.Radius(rCard), style.Background(pal.raised), style.Align(style.Center)))
	hovered, dragging := false, false
	card.OnHover(func(in bool) { hovered = in })
	card.OnDragging(func(d bool) { dragging = d })
	card.Drag(pathDrag{hostID: a.viewID, path: pv.path}).DragDataFrom(func() transfer.Data {
		s.previewDragging = true
		return pluginCaptureDragData(pv)
	}, transfer.DragOptions{
		Done: func(transfer.Result) {
			s.previewDragging = false
			s.invalidate(owner)
		},
	})
	card.Children(func() {
		if pv.thumb != nil {
			thumbBox := ui.Box().Key("dev-pv-open").Style(style.Width(sz(44)), style.Height(sz(56)), style.Radius(rSmall), style.Background(pal.canvas), style.Align(style.Center), style.Justify(style.Center)).
				Role(ui.RoleButton).Label(m.DeviceCaptureSaved())
			thumbBox.Children(func() {
				ui.Image(pv.thumb).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
			})
			thumbBox.OnClick(func() {
				go func(target string) { _ = exec.Command("open", "--", target).Run() }(pv.path)
			})
		}
		ui.Column().Style(style.Gap(4), style.MaxWidth(sz(180))).Children(func() {
			title := m.DeviceCaptureSaved()
			if pv.isVideo {
				title = m.DeviceRecordingSaved()
			}
			smallText(title, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1))
			mutedText(pv.name, style.MaxLines(1))
			ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
				if len(pv.pngBytes) > 0 {
					iconButtonSized(iconPaste, m.CommonCopy(), compactBox(), smallIcon()).Key("dev-pv-copy").OnClick(func() {
						if err := mygo.Clipboard.Write(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pv.pngBytes)))); err != nil {
							a.err = errtext.Text(err)
							owner.markDirty()
						}
					})
				}
				iconButtonSized(iconFolder, m.CommonRevealInFinder(), compactBox(), smallIcon()).Key("dev-pv-reveal").OnClick(func() {
					go func(target string) { _ = exec.Command("open", "-R", "--", target).Run() }(pv.path)
				})
				iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("dev-pv-close").OnClick(func() {
					s.preview = nil
					s.invalidate(owner)
				})
			})
		})
	})
	pv.lastTick = c.Now()
	var cancel func()
	var tick func()
	tick = func() {
		if s.preview != pv {
			return
		}
		now := c.Now()
		if !hovered && !dragging && !s.previewDragging {
			if !pv.lastTick.IsZero() && now.After(pv.lastTick) {
				pv.remaining -= now.Sub(pv.lastTick)
			}
			if pv.remaining <= 0 {
				s.preview = nil
				s.invalidate(owner)
				return
			}
		}
		pv.lastTick = now
		cancel = afterUI(min(pv.remaining, 250*time.Millisecond), tick)
	}
	cancel = afterUI(min(pv.remaining, 250*time.Millisecond), tick)
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
}
