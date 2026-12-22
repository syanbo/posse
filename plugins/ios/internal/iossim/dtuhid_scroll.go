package iossim

import (
	"math"
	"sync"
	"time"
)

const (
	// 触控板滚轮累计位移达到该逻辑点阈值后才发出 TouchDown，杜绝轻颤误触发点击。
	scrollStartDeadzonePt = 9.0
	// 安全区边界（逻辑点），避开左右返回手势、顶部通知中心与底部 Home 指示条。
	scrollMarginSidePt   = 32.0
	scrollMarginTopPt    = 60.0
	scrollMarginBottomPt = 50.0
	// 收到最后一个无 Phase 滚轮或手指停留后超过该时长自动抬手，防误触发长按。
	scrollIdleLiftDelay = 280 * time.Millisecond
	// 离散鼠标滚轮单格目标移动逻辑点与动画步数。
	scrollWheelStepPt = 72.0
	scrollWheelSteps  = 5
)

// ScrollTouchSink 接收滚轮聚合器产出的标准视口触摸帧（与 Session.Touch 签名一致）。
type ScrollTouchSink func(action TouchAction, x, y, w, h int) error

// ScrollInput 描述一次来自宿主画布的滚轮或触控板滚动事件。
type ScrollInput struct {
	X, Y     int
	Width    int
	Height   int
	DeltaX   float64
	DeltaY   float64
	Precise  bool
	Momentum bool
	Phase    string // "", "began", "changed", "ended", "canceled"
}

type scrollAxisLock uint8

const (
	axisUnlocked scrollAxisLock = iota
	axisHorizontal
	axisVertical
)

// ScrollAggregator 将 macOS 触控板/鼠标滚轮事件聚合为平滑的连续触摸流：
//   - 延迟 start（超过死区才按下，不误触发点击）；
//   - 逻辑点安全区锚点（避开系统边缘手势）；
//   - 透传 Phase="ended" 时立即抬手，让 iOS 按末速度产生原生惯性；
//   - 触边分段前零速停顿 2 帧再抬手，避免误触发 fling 抖动；
//   - 非 Precise 鼠标滚轮走独立离散平滑动画，累加连续刻度不丢行程且在 Preempt 后绝不发帧；
//   - 通过 onBegin/onEnd 钩子精确包裹触控生命周期，确保 arbiter 在任意退出路径都会释放。
type ScrollAggregator struct {
	sink      ScrollTouchSink
	scaleFn   func() float64
	sleepFn   func(time.Duration)
	idleDelay time.Duration
	onBegin   func() bool
	onEnd     func()

	mu        sync.Mutex
	gen       uint64
	active    bool // Precise 手势已发出 TouchDown
	pending   bool // Precise 手势正在累计死区位移
	anchorX   float64
	anchorY   float64
	curX      float64
	curY      float64
	accDX     float64
	accDY     float64
	viewW     int
	viewH     int
	axis      scrollAxisLock
	idleTimer *time.Timer

	// 离散鼠标滚轮独立状态机，不与 Precise 的 gen 相互干扰。
	wheelGen    uint64
	wheelBusy   bool
	wheelActive bool
	wheelTicked bool
	wheelCurX   float64
	wheelCurY   float64
	wheelDX     float64
	wheelDY     float64
	wheelX      int
	wheelY      int
	wheelW      int
	wheelH      int
}

// NewScrollAggregator 创建滚轮触摸聚合器。
func NewScrollAggregator(sink ScrollTouchSink, scaleFn func() float64) *ScrollAggregator {
	return &ScrollAggregator{
		sink:      sink,
		scaleFn:   scaleFn,
		sleepFn:   time.Sleep,
		idleDelay: scrollIdleLiftDelay,
	}
}

// SetLifecycleHooks 注入滚轮实际触控起止回调（通常用于向 digitizerArbiter 申请/释放 ownerScroll）。
func (a *ScrollAggregator) SetLifecycleHooks(onBegin func() bool, onEnd func()) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.onBegin = onBegin
	a.onEnd = onEnd
	a.mu.Unlock()
}

func (a *ScrollAggregator) pixelScale(w, h int) float64 {
	shortSide := float64(min(w, h))
	if shortSide <= 0 {
		return 1
	}
	if a.scaleFn != nil {
		if sc := a.scaleFn(); sc > 0 {
			return sc
		}
	}
	return max(1.0, shortSide/390.0)
}

func (a *ScrollAggregator) safeRect(w, h int) (minX, maxX, minY, maxY float64) {
	pxPerPt := a.pixelScale(w, h)
	mSide := min(float64(w)*0.2, scrollMarginSidePt*pxPerPt)
	mTop := min(float64(h)*0.2, scrollMarginTopPt*pxPerPt)
	mBot := min(float64(h)*0.2, scrollMarginBottomPt*pxPerPt)
	minX = mSide
	maxX = max(minX+1, float64(w)-mSide)
	minY = mTop
	maxY = max(minY+1, float64(h)-mBot)
	return
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (a *ScrollAggregator) beginScrollLocked() bool {
	if a.onBegin == nil {
		return true
	}
	return a.onBegin()
}

func (a *ScrollAggregator) endScrollLocked() {
	if a.onEnd != nil {
		a.onEnd()
	}
}

// Handle 消费一条宿主滚轮事件。
func (a *ScrollAggregator) Handle(in ScrollInput) {
	if a == nil || a.sink == nil || in.Width <= 0 || in.Height <= 0 {
		return
	}
	if in.Momentum {
		return
	}
	// 非 Precise 且无 Phase 的传统鼠标滚轮走独立离散平滑动画。
	if !in.Precise && in.Phase == "" {
		a.handleDiscreteWheel(in)
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	// 若此前有离散滚轮正在动画，切换到触控板前先干净终止离散滚轮。
	a.preemptWheelLocked()

	switch in.Phase {
	case "began":
		a.finishPreciseLocked(false)
		a.resetPendingLocked(in)
		return
	case "ended", "canceled":
		// 立即抬手保留末速度让 iOS 产生原生惯性；若从未越过死区则静默丢弃（绝不产生误点击）。
		a.finishPreciseLocked(in.Phase == "canceled")
		return
	}

	// "changed" 或 ""（Precise 触控板）
	if !a.active && !a.pending {
		a.resetPendingLocked(in)
	}
	a.viewW, a.viewH = in.Width, in.Height

	pxPerPt := a.pixelScale(in.Width, in.Height)
	dx := in.DeltaX * pxPerPt
	dy := in.DeltaY * pxPerPt
	if dx == 0 && dy == 0 {
		a.armIdleTimerLocked()
		return
	}

	if !a.active {
		a.accDX += dx
		a.accDY += dy
		if math.Hypot(a.accDX, a.accDY) < scrollStartDeadzonePt*pxPerPt {
			a.armIdleTimerLocked()
			return
		}
		if !a.beginScrollLocked() {
			// 当前被更高优先级的画布手指或 CLI 占用，丢弃本次滚动起点。
			a.pending = false
			a.accDX, a.accDY = 0, 0
			return
		}
		// 首段主轴锁定（>2:1 锁定单轴，防斜向漂移误触发横向翻页）。
		adx, ady := math.Abs(a.accDX), math.Abs(a.accDY)
		if adx > ady*2 {
			a.axis = axisHorizontal
			a.accDY = 0
		} else if ady > adx*2 {
			a.axis = axisVertical
			a.accDX = 0
		}
		a.pending = false
		a.active = true
		a.curX = a.anchorX
		a.curY = a.anchorY
		_ = a.sink(TouchDown, int(math.Round(a.curX)), int(math.Round(a.curY)), a.viewW, a.viewH)
		a.moveLocked(a.accDX, a.accDY)
		a.accDX, a.accDY = 0, 0
		a.armIdleTimerLocked()
		return
	}

	switch a.axis {
	case axisHorizontal:
		dy = 0
	case axisVertical:
		dx = 0
	}
	a.moveLocked(dx, dy)
	a.armIdleTimerLocked()
}

func (a *ScrollAggregator) resetPendingLocked(in ScrollInput) {
	minX, maxX, minY, maxY := a.safeRect(in.Width, in.Height)
	ax := float64(in.X)
	ay := float64(in.Y)
	if in.X <= 0 {
		ax = float64(in.Width) * 0.5
	}
	if in.Y <= 0 {
		ay = float64(in.Height) * 0.5
	}
	a.anchorX = clampF(ax, minX, maxX)
	a.anchorY = clampF(ay, minY, maxY)
	a.curX = a.anchorX
	a.curY = a.anchorY
	a.accDX, a.accDY = 0, 0
	a.axis = axisUnlocked
	a.viewW, a.viewH = in.Width, in.Height
	a.pending = true
}

func (a *ScrollAggregator) moveLocked(dx, dy float64) {
	minX, maxX, minY, maxY := a.safeRect(a.viewW, a.viewH)
	nx := a.curX + dx
	ny := a.curY + dy

	// 触达安全区边缘时：先在当前点补 2 帧零速驻留消除速度，再抬手重锚，避免分段产生误 fling。
	if nx < minX || nx > maxX || ny < minY || ny > maxY {
		cx := clampF(nx, minX, maxX)
		cy := clampF(ny, minY, maxY)
		_ = a.sink(TouchMove, int(math.Round(cx)), int(math.Round(cy)), a.viewW, a.viewH)
		a.zeroVelocityLiftLocked(cx, cy)

		// 从安全区中心重新落指继续剩余行程。
		a.anchorX = (minX + maxX) * 0.5
		a.anchorY = (minY + maxY) * 0.5
		a.curX = a.anchorX
		a.curY = a.anchorY
		_ = a.sink(TouchDown, int(math.Round(a.curX)), int(math.Round(a.curY)), a.viewW, a.viewH)
		remX := nx - cx
		remY := ny - cy
		a.curX = clampF(a.curX+remX, minX, maxX)
		a.curY = clampF(a.curY+remY, minY, maxY)
		_ = a.sink(TouchMove, int(math.Round(a.curX)), int(math.Round(a.curY)), a.viewW, a.viewH)
		return
	}

	a.curX = nx
	a.curY = ny
	_ = a.sink(TouchMove, int(math.Round(a.curX)), int(math.Round(a.curY)), a.viewW, a.viewH)
}

func (a *ScrollAggregator) zeroVelocityLiftLocked(x, y float64) {
	ix, iy := int(math.Round(x)), int(math.Round(y))
	for range 2 {
		if a.sleepFn != nil {
			a.sleepFn(16 * time.Millisecond)
		}
		_ = a.sink(TouchMove, ix, iy, a.viewW, a.viewH)
	}
	_ = a.sink(TouchUp, ix, iy, a.viewW, a.viewH)
}

func (a *ScrollAggregator) armIdleTimerLocked() {
	if a.idleTimer != nil {
		a.idleTimer.Stop()
	}
	a.gen++
	gen := a.gen
	delay := a.idleDelay
	if delay <= 0 {
		delay = scrollIdleLiftDelay
	}
	a.idleTimer = time.AfterFunc(delay, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.gen != gen {
			return
		}
		a.finishPreciseLocked(true)
	})
}

func (a *ScrollAggregator) finishPreciseLocked(zeroVel bool) {
	if a.idleTimer != nil {
		a.idleTimer.Stop()
		a.idleTimer = nil
	}
	a.gen++
	wasActive := a.active
	a.active = false
	a.pending = false
	a.accDX, a.accDY = 0, 0
	a.axis = axisUnlocked
	if !wasActive {
		return
	}
	if zeroVel {
		a.zeroVelocityLiftLocked(a.curX, a.curY)
	} else {
		_ = a.sink(TouchUp, int(math.Round(a.curX)), int(math.Round(a.curY)), a.viewW, a.viewH)
	}
	a.endScrollLocked()
}

func (a *ScrollAggregator) preemptWheelLocked() {
	a.wheelGen++
	a.wheelDX, a.wheelDY = 0, 0
	a.wheelTicked = false
	if a.wheelActive {
		a.wheelActive = false
		_ = a.sink(TouchUp, int(math.Round(a.wheelCurX)), int(math.Round(a.wheelCurY)), a.wheelW, a.wheelH)
		a.endScrollLocked()
	}
}

// Preempt 在真实手指按下、CLI 抢占或会话关闭时立即安全终止滚轮触摸流；
// 在锁内同步抬手并递增代次，确保后台滚轮 worker 此后绝不会再发出任何帧。
func (a *ScrollAggregator) Preempt() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.preemptWheelLocked()
	a.finishPreciseLocked(false)
	a.mu.Unlock()
}

func (a *ScrollAggregator) handleDiscreteWheel(in ScrollInput) {
	pxPerPt := a.pixelScale(in.Width, in.Height)
	// macOS 传统鼠标滚轮每格约 40 DIP，归一化为约 72pt 逻辑滑动距离。
	stepDX := math.Copysign(min(math.Abs(in.DeltaX)/40.0, 2.5)*scrollWheelStepPt*pxPerPt, in.DeltaX)
	stepDY := math.Copysign(min(math.Abs(in.DeltaY)/40.0, 2.5)*scrollWheelStepPt*pxPerPt, in.DeltaY)
	if math.Abs(in.DeltaX) < 1e-6 {
		stepDX = 0
	}
	if math.Abs(in.DeltaY) < 1e-6 {
		stepDY = 0
	}
	if stepDX == 0 && stepDY == 0 {
		return
	}

	a.mu.Lock()
	// 仅在存在未结束的 Precise 手势时才收尾，绝不触碰 wheelGen，避免打断正在运行的滚轮 worker。
	if a.active || a.pending {
		a.finishPreciseLocked(false)
	}
	a.wheelDX += stepDX
	a.wheelDY += stepDY
	a.wheelX, a.wheelY = in.X, in.Y
	a.wheelW, a.wheelH = in.Width, in.Height
	a.wheelTicked = true
	if a.wheelBusy {
		a.mu.Unlock()
		return
	}
	a.wheelBusy = true
	wgen := a.wheelGen
	a.mu.Unlock()

	go a.runDiscreteWheelWorker(wgen)
}

func (a *ScrollAggregator) sleepStep() {
	if a.sleepFn != nil {
		a.sleepFn(16 * time.Millisecond)
	}
}

func (a *ScrollAggregator) runDiscreteWheelWorker(wgen uint64) {
	for {
		a.mu.Lock()
		if a.wheelGen != wgen {
			a.wheelBusy = false
			a.mu.Unlock()
			return
		}
		if math.Abs(a.wheelDX) < 1 && math.Abs(a.wheelDY) < 1 {
			a.wheelBusy = false
			a.mu.Unlock()
			return
		}
		if !a.beginScrollLocked() {
			// 触控权被画布手指或 CLI 占用，清掉积压增量并退出。
			a.wheelDX, a.wheelDY = 0, 0
			a.wheelTicked = false
			a.wheelBusy = false
			a.mu.Unlock()
			return
		}

		dx, dy := a.wheelDX, a.wheelDY
		a.wheelDX, a.wheelDY = 0, 0
		a.wheelTicked = false
		x, y, w, h := a.wheelX, a.wheelY, a.wheelW, a.wheelH
		minX, maxX, minY, maxY := a.safeRect(w, h)
		ax := clampF(float64(x), minX, maxX)
		ay := clampF(float64(y), minY, maxY)
		if x <= 0 {
			ax = (minX + maxX) * 0.5
		}
		if y <= 0 {
			ay = (minY + maxY) * 0.5
		}
		// 若单次目标超出安全区，把超出部分留回 wheelDX/DY，走完本段后自动重锚继续，防止多格丢行程。
		tx := clampF(ax+dx, minX, maxX)
		ty := clampF(ay+dy, minY, maxY)
		movedX, movedY := tx-ax, ty-ay
		if math.Hypot(movedX, movedY) < 1 {
			// 锚点正好贴在目标方向的边界上：从安全区中心落指。
			ax = (minX + maxX) * 0.5
			ay = (minY + maxY) * 0.5
			tx = clampF(ax+dx, minX, maxX)
			ty = clampF(ay+dy, minY, maxY)
			movedX, movedY = tx-ax, ty-ay
		}
		if remX, remY := dx-movedX, dy-movedY; math.Hypot(movedX, movedY) >= 1 && (math.Abs(remX) >= 1 || math.Abs(remY) >= 1) {
			a.wheelDX += remX
			a.wheelDY += remY
			a.wheelX = int(math.Round((minX + maxX) * 0.5))
			a.wheelY = int(math.Round((minY + maxY) * 0.5))
		}

		cx, cy := ax, ay
		a.wheelActive = true
		a.wheelCurX, a.wheelCurY = cx, cy
		_ = a.sink(TouchDown, int(math.Round(cx)), int(math.Round(cy)), w, h)
		a.mu.Unlock()

		// 逐帧插值：睡眠全程在锁外执行；每次发帧前在锁内校验 wheelGen，并在新刻度到达时平滑接续剩余行程。
		step := 1
		for step <= scrollWheelSteps {
			a.sleepStep()
			a.mu.Lock()
			if a.wheelGen != wgen {
				a.wheelBusy = false
				a.mu.Unlock()
				return
			}
			if a.wheelTicked && (math.Abs(a.wheelDX) >= 1 || math.Abs(a.wheelDY) >= 1) {
				// 合并当前段未走完的剩余距离与新刻度增量，在同一手指按住期间无缝续滑。
				totDX := (tx - cx) + a.wheelDX
				totDY := (ty - cy) + a.wheelDY
				a.wheelDX, a.wheelDY = 0, 0
				a.wheelTicked = false
				ntx := clampF(cx+totDX, minX, maxX)
				nty := clampF(cy+totDY, minY, maxY)
				nMovedX, nMovedY := ntx-cx, nty-cy
				if remX, remY := totDX-nMovedX, totDY-nMovedY; math.Abs(remX) >= 1 || math.Abs(remY) >= 1 {
					// 超出安全区的余量留待下一段从中心重锚播放。
					a.wheelDX += remX
					a.wheelDY += remY
					a.wheelX = int(math.Round((minX + maxX) * 0.5))
					a.wheelY = int(math.Round((minY + maxY) * 0.5))
				}
				ax, ay = cx, cy
				tx, ty = ntx, nty
				step = 1
			}
			cx = ax + (tx-ax)*float64(step)/float64(scrollWheelSteps)
			cy = ay + (ty-ay)*float64(step)/float64(scrollWheelSteps)
			a.wheelCurX, a.wheelCurY = cx, cy
			_ = a.sink(TouchMove, int(math.Round(cx)), int(math.Round(cy)), w, h)
			a.mu.Unlock()
			step++
		}

		// 到位后零速停顿一帧再抬手，避免单格滚轮猛甩；期间始终在锁内复查 wheelGen。
		a.sleepStep()
		a.mu.Lock()
		if a.wheelGen != wgen {
			a.wheelBusy = false
			a.mu.Unlock()
			return
		}
		_ = a.sink(TouchMove, int(math.Round(cx)), int(math.Round(cy)), w, h)
		a.mu.Unlock()

		a.sleepStep()
		a.mu.Lock()
		if a.wheelGen != wgen {
			a.wheelBusy = false
			a.mu.Unlock()
			return
		}
		a.wheelActive = false
		_ = a.sink(TouchUp, int(math.Round(cx)), int(math.Round(cy)), w, h)
		a.endScrollLocked()
		a.mu.Unlock()
	}
}
