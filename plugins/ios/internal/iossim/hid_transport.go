package iossim

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HIDTransportKind 标识当前生效的模拟器 HID 传输通道。
type HIDTransportKind string

const (
	HIDTransportNone   HIDTransportKind = ""
	HIDTransportDTUHID HIDTransportKind = "dtuhid"
	HIDTransportIndigo HIDTransportKind = "indigo"
)

// HIDTransportMode 控制 HID 通道选择策略（支持环境变量 POSSE_IOS_HID_TRANSPORT 或插件设置覆盖）。
type HIDTransportMode string

const (
	HIDModeAuto   HIDTransportMode = "auto"
	HIDModeDTUHID HIDTransportMode = "dtuhid"
	HIDModeIndigo HIDTransportMode = "indigo"
)

const EnvHIDTransport = "POSSE_IOS_HID_TRANSPORT"

var (
	// ErrNonPrimaryUnsupported 表示当前 DTUHID 实现暂未对接多屏路由，调用方应回退 Legacy Indigo。
	ErrNonPrimaryUnsupported = errors.New("dtuhid non-primary display routing is not yet enabled")
)

// ParseHIDTransportMode 规范化通道策略字符串，未知值回退 auto。
func ParseHIDTransportMode(raw string) HIDTransportMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "dtuhid", "xpc":
		return HIDModeDTUHID
	case "indigo", "legacy":
		return HIDModeIndigo
	default:
		return HIDModeAuto
	}
}

// EffectiveHIDTransportMode 合并显式配置与环境变量（显式非 auto 优先，其次读取 POSSE_IOS_HID_TRANSPORT）。
func EffectiveHIDTransportMode(configured HIDTransportMode) HIDTransportMode {
	if configured == HIDModeDTUHID || configured == HIDModeIndigo {
		return configured
	}
	if env := strings.TrimSpace(os.Getenv(EnvHIDTransport)); env != "" {
		return ParseHIDTransportMode(env)
	}
	return HIDModeAuto
}

// NormPoint 表示设备原生竖屏物理坐标系下的归一化触控点 [0..1]。
type NormPoint struct {
	X float64
	Y float64
}

func clampNorm(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// HIDStatus 汇总某台模拟器的 HID 通道运行状态，供诊断与遥测上报。
type HIDStatus struct {
	Transport            HIDTransportKind `json:"hidTransport,omitempty"`
	FallbackReason       string           `json:"hidFallbackReason,omitempty"`
	LastError            string           `json:"lastHidError,omitempty"`
	CoreSimulatorVersion string           `json:"coreSimulatorVersion,omitempty"`
}

// vendorDefinedSender 为支持厂商自定义 HID 报告（如折叠屏铰链角度）的通道扩展接口。
type vendorDefinedSender interface {
	VendorDefined(usagePage, usage uint16, version uint32, data []byte) error
}

// hidSender 抽象最小模拟器输入发送器，供 DTUHID 与 Legacy Indigo 共同实现。
type hidSender interface {
	Kind() HIDTransportKind
	Touch(action TouchAction, owner digitizerOwner, p1 NormPoint, p2 *NormPoint, disp DisplayInfo) error
	ReleaseActive() error
	Button(ctx context.Context, kind ButtonKind, count int) error
	KeyChord(ctx context.Context, mods []uint32, usage uint32) error
	Flush() error
	Healthy() bool
	LastError() string
	Close() error
}

// contactStep 描述经 contactTracker 规范化后需要发往底层的一次触控操作。
type contactStep struct {
	Action TouchAction
	Owner  digitizerOwner
	P1     NormPoint
	P2     *NormPoint
	Disp   DisplayInfo
}

// contactTracker 维护单台设备的活跃触点状态机，防假手指粘连并容忍宿主输入队列截断导致的缺帧。
// MarkInterrupted 仅设置无锁原子位，由后续发送/巡检路径在锁内消费，确保 XPC cbQueue 回调零锁。
type contactTracker struct {
	interrupted atomic.Bool

	mu                  sync.Mutex
	active              bool
	owner               digitizerOwner
	p1                  NormPoint
	p2                  *NormPoint
	disp                DisplayInfo
	lastAt              time.Time
	brokenDuringGesture bool
}

func (ct *contactTracker) consumeInterruptedLocked() {
	if ct.interrupted.Swap(false) {
		if ct.active {
			ct.brokenDuringGesture = true
		}
		ct.active = false
		ct.owner = ownerNone
		ct.p2 = nil
	}
}

// Plan 将上层输入规整为 0~2 条合法的底层触控帧：
//   - TouchDown 始终开启新手势并重置 brokenDuringGesture；若此前已有活跃触点（无论同屏还是跨屏），先补旧触点 end，保证线上绝不出现连续两次 start；
//   - TouchMove 在 brokenDuringGesture 时丢弃；若此前未按下（宿主队列截断丢 down），自动补齐 start；
//   - TouchUp 若未处于按下态则静默忽略。
func (ct *contactTracker) Plan(action TouchAction, owner digitizerOwner, p1 NormPoint, p2 *NormPoint, disp DisplayInfo, now time.Time) []contactStep {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	ct.consumeInterruptedLocked()

	p1 = NormPoint{X: clampNorm(p1.X), Y: clampNorm(p1.Y)}
	var p2Copy *NormPoint
	if p2 != nil {
		c := NormPoint{X: clampNorm(p2.X), Y: clampNorm(p2.Y)}
		p2Copy = &c
	}

	switch action {
	case TouchDown:
		ct.brokenDuringGesture = false
		var steps []contactStep
		if ct.active {
			steps = append(steps, contactStep{
				Action: TouchUp,
				Owner:  ct.owner,
				P1:     ct.p1,
				P2:     cloneNormPoint(ct.p2),
				Disp:   ct.disp,
			})
		}
		ct.active = true
		ct.owner = owner
		ct.p1 = p1
		ct.p2 = p2Copy
		ct.disp = disp
		ct.lastAt = now
		steps = append(steps, contactStep{
			Action: TouchDown,
			Owner:  owner,
			P1:     p1,
			P2:     cloneNormPoint(p2Copy),
			Disp:   disp,
		})
		return steps

	case TouchMove:
		if ct.brokenDuringGesture {
			return nil
		}
		var steps []contactStep
		if !ct.active {
			// 宿主队列截断可能丢掉 down，自动补发 start 避免静默失灵。
			ct.active = true
			ct.owner = owner
			ct.disp = disp
			steps = append(steps, contactStep{
				Action: TouchDown,
				Owner:  owner,
				P1:     p1,
				P2:     cloneNormPoint(p2Copy),
				Disp:   disp,
			})
		} else if ct.disp.DisplayID != disp.DisplayID {
			steps = append(steps, contactStep{
				Action: TouchUp,
				Owner:  ct.owner,
				P1:     ct.p1,
				P2:     cloneNormPoint(ct.p2),
				Disp:   ct.disp,
			})
			ct.owner = owner
			ct.disp = disp
			steps = append(steps, contactStep{
				Action: TouchDown,
				Owner:  owner,
				P1:     p1,
				P2:     cloneNormPoint(p2Copy),
				Disp:   disp,
			})
		} else {
			steps = append(steps, contactStep{
				Action: TouchMove,
				Owner:  ct.owner,
				P1:     p1,
				P2:     cloneNormPoint(p2Copy),
				Disp:   disp,
			})
		}
		ct.p1 = p1
		ct.p2 = p2Copy
		ct.lastAt = now
		return steps

	case TouchUp:
		if ct.brokenDuringGesture {
			ct.brokenDuringGesture = false
			ct.active = false
			ct.owner = ownerNone
			ct.p2 = nil
			return nil
		}
		if !ct.active {
			return nil
		}
		d := ct.disp
		prevOwner := ct.owner
		ct.active = false
		ct.owner = ownerNone
		ct.p1 = p1
		ct.p2 = nil
		ct.lastAt = now
		return []contactStep{{
			Action: TouchUp,
			Owner:  prevOwner,
			P1:     p1,
			P2:     cloneNormPoint(p2Copy),
			Disp:   d,
		}}
	}
	return nil
}

// ReleaseIfActive 若当前仍有未抬起的触点，清除状态并返回需要补发的 end 帧。
func (ct *contactTracker) ReleaseIfActive() *contactStep {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	ct.consumeInterruptedLocked()
	if !ct.active {
		return nil
	}
	st := contactStep{
		Action: TouchUp,
		Owner:  ct.owner,
		P1:     ct.p1,
		P2:     cloneNormPoint(ct.p2),
		Disp:   ct.disp,
	}
	ct.active = false
	ct.owner = ownerNone
	ct.p2 = nil
	return &st
}

// ReleaseIfStale 按触点来源选择不同空闲阈值自动归位：
// 滚轮/CLI 使用 defaultMaxAge（如 3s），画布人工长按使用 canvasMaxAge（如 60s），避免误切合法长按。
func (ct *contactTracker) ReleaseIfStale(now time.Time, defaultMaxAge, canvasMaxAge time.Duration) *contactStep {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	ct.consumeInterruptedLocked()
	if !ct.active {
		return nil
	}
	maxAge := defaultMaxAge
	if ct.owner == ownerCanvas && canvasMaxAge > 0 {
		maxAge = canvasMaxAge
	}
	if maxAge <= 0 || now.Sub(ct.lastAt) < maxAge {
		return nil
	}
	st := contactStep{
		Action: TouchUp,
		Owner:  ct.owner,
		P1:     ct.p1,
		P2:     cloneNormPoint(ct.p2),
		Disp:   ct.disp,
	}
	ct.active = false
	ct.owner = ownerNone
	ct.p2 = nil
	return &st
}

// MarkInterrupted 在收到 XPC INTERRUPTED/INVALID 时以无锁原子方式标记中断，
// 满足 XPC cbQueue 回调严禁获取 Go 锁的并发契约。
func (ct *contactTracker) MarkInterrupted() {
	ct.interrupted.Store(true)
}

// Active 返回当前是否有未抬起触点。
func (ct *contactTracker) Active() bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	ct.consumeInterruptedLocked()
	return ct.active
}

func cloneNormPoint(p *NormPoint) *NormPoint {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// digitizerOwner 标识当前占用某台模拟器触控通道的来源。
type digitizerOwner uint8

const (
	ownerNone digitizerOwner = iota
	ownerCanvas
	ownerScroll
	ownerCLI
)

// digitizerArbiter 协调投屏手指、滚轮聚合器与无头 CLI 对同一台模拟器触控通道的访问，
// 通过单调递增的 epoch 防止被抢占的一方继续向共享触点写入脏帧。
type digitizerArbiter struct {
	mu      sync.Mutex
	owner   digitizerOwner
	epoch   uint64
	changed chan struct{}
}

func newDigitizerArbiter() *digitizerArbiter {
	return &digitizerArbiter{changed: make(chan struct{})}
}

// Claim 声明触控所有权并返回本次持有代次 epoch 与此前持有者：
//   - ownerCanvas 拥有最高优先级，可立即抢占 ownerScroll/ownerCLI；
//   - ownerCLI 优先级高于 ownerScroll（直接抢占），仅在 ownerCanvas 活跃时等待 wait；
//   - ownerScroll 仅在 ownerNone 或自身持有时生效。
func (a *digitizerArbiter) Claim(ctx context.Context, want digitizerOwner, wait time.Duration) (epoch uint64, prev digitizerOwner, ok bool) {
	deadline := time.Now().Add(wait)
	for {
		a.mu.Lock()
		switch want {
		case ownerCanvas:
			prev = a.owner
			a.owner = ownerCanvas
			a.epoch++
			epoch = a.epoch
			a.mu.Unlock()
			return epoch, prev, true
		case ownerScroll:
			if a.owner == ownerNone {
				a.owner = ownerScroll
				a.epoch++
				epoch = a.epoch
				a.mu.Unlock()
				return epoch, ownerNone, true
			}
			if a.owner == ownerScroll {
				epoch = a.epoch
				a.mu.Unlock()
				return epoch, ownerScroll, true
			}
			a.mu.Unlock()
			return 0, a.owner, false
		case ownerCLI:
			if a.owner == ownerNone || a.owner == ownerScroll || a.owner == ownerCLI {
				prev = a.owner
				a.owner = ownerCLI
				a.epoch++
				epoch = a.epoch
				a.mu.Unlock()
				return epoch, prev, true
			}
			ch := a.changed
			a.mu.Unlock()
			rem := time.Until(deadline)
			if rem <= 0 {
				return 0, ownerCanvas, false
			}
			timer := time.NewTimer(rem)
			select {
			case <-ctx.Done():
				timer.Stop()
				return 0, ownerCanvas, false
			case <-ch:
				timer.Stop()
			case <-timer.C:
				return 0, ownerCanvas, false
			}
		default:
			a.mu.Unlock()
			return 0, ownerNone, false
		}
	}
}

// Owns 校验指定来源与 epoch 是否仍然持有触控权，用于丢弃已被抢占手势的后续 move/up 帧。
func (a *digitizerArbiter) Owns(who digitizerOwner, epoch uint64) bool {
	if epoch == 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.owner == who && a.epoch == epoch
}

// Release 无条件释放指定来源的触控所有权并唤醒等待中的 CLI（供看门狗或异常清理调用）。
func (a *digitizerArbiter) Release(cur digitizerOwner) {
	a.mu.Lock()
	if a.owner == cur {
		a.owner = ownerNone
		a.epoch++
		close(a.changed)
		a.changed = make(chan struct{})
	}
	a.mu.Unlock()
}

// ReleaseEpoch 仅在当前仍属于 (cur, epoch) 时释放所有权，避免被抢占的旧手势误释新手势的权。
func (a *digitizerArbiter) ReleaseEpoch(cur digitizerOwner, epoch uint64) {
	if epoch == 0 {
		return
	}
	a.mu.Lock()
	if a.owner == cur && a.epoch == epoch {
		a.owner = ownerNone
		a.epoch++
		close(a.changed)
		a.changed = make(chan struct{})
	}
	a.mu.Unlock()
}
