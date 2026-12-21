package desk

import (
	"context"
	"sync"
	"time"
)

// CongestionLevel 表示当前远程桌面传输链路的实时拥塞档位，
// 供采集端抑制静止补帧以及常驻进程后台上传流（文件保存、剪贴板图片、跨机拖拽）协同退让带宽。
type CongestionLevel uint8

const (
	CongestionNone   CongestionLevel = 0
	CongestionMild   CongestionLevel = 1
	CongestionSevere CongestionLevel = 2
)

func (l CongestionLevel) String() string {
	switch l {
	case CongestionMild:
		return "mild"
	case CongestionSevere:
		return "severe"
	default:
		return "none"
	}
}

// CongestionSnapshot 是可安全跨协程传递的链路拥塞快照。
type CongestionSnapshot struct {
	Level     CongestionLevel `json:"level"`
	LossRate  float64         `json:"lossRate,omitempty"`
	QueueMs   int64           `json:"queueMs,omitempty"`
	Bitrate   uint32          `json:"bitrate,omitempty"`
	UpdatedAt time.Time       `json:"updatedAt,omitempty"`
}

const (
	// mildQueueThreshold 是进入轻度拥塞退让的排队延迟门槛（低于严重拥塞的 40ms，提前平缓限速）。
	mildQueueThreshold = 20 * time.Millisecond
	mildLossThreshold  = 0.01
	mildCutHoldWindow  = 2 * time.Second

	// 后台大块传输在拥塞时的保底速率，防止彻底饿死同时把主要带宽让回交互画面流。
	mildTransferFloorBytesPerSec   int64 = 512 << 10 // 512 KiB/s
	severeTransferFloorBytesPerSec int64 = 128 << 10 // 128 KiB/s
	maxTransferWaitPerCall               = 250 * time.Millisecond
)

// EvaluateCongestion 根据单秒码率控制评估结果和最近一次降码率距今时长判定拥塞档位。
// 5G 锯齿抖动豁免窗口（d.sawtooth=true）不因排队延迟 >= 20ms 升入轻度拥塞，仍保留丢包与近期降码率判据。
func EvaluateCongestion(d rateDecision, lastCutAge time.Duration) CongestionLevel {
	if d.congested {
		return CongestionSevere
	}
	if d.loss >= mildLossThreshold || (!d.sawtooth && d.queue >= mildQueueThreshold) || (lastCutAge > 0 && lastCutAge < mildCutHoldWindow) {
		return CongestionMild
	}
	return CongestionNone
}

// BulkTransferRateLimit 返回在当前拥塞快照下建议分配给后台大文件/图片传输的字节速率上限（B/s）；
// 返回 0 表示无拥塞、不限速。
func (s CongestionSnapshot) BulkTransferRateLimit() int64 {
	switch s.Level {
	case CongestionMild:
		// 轻度拥塞时退让至当前桌面视频码率的 25%（不低于 512 KiB/s）
		limit := int64(s.Bitrate) / 8 / 4
		if limit < mildTransferFloorBytesPerSec {
			limit = mildTransferFloorBytesPerSec
		}
		return limit
	case CongestionSevere:
		// 严重拥塞时强退让至桌面视频码率的 1/16（不低于 128 KiB/s），优先保交互帧率与光标延迟
		limit := int64(s.Bitrate) / 8 / 16
		if limit < severeTransferFloorBytesPerSec {
			limit = severeTransferFloorBytesPerSec
		}
		return limit
	default:
		return 0
	}
}

// CongestionPacer 是供后台传输流使用的自适应限速器：无拥塞时零分配、零阻塞直接返回，
// 检测到远程桌面链路拥塞时按目标速率平滑退让，且可被 ctx 随时中断。
type CongestionPacer struct {
	snapshot func() CongestionSnapshot
	now      func() time.Time

	mu     sync.Mutex
	nextAt time.Time
}

func NewCongestionPacer(snapshot func() CongestionSnapshot) *CongestionPacer {
	return &CongestionPacer{
		snapshot: snapshot,
		now:      time.Now,
	}
}

// Wait 为即将发送或落盘的 bytes 字节数据按当前拥塞状态做协作式退让。
func (p *CongestionPacer) Wait(ctx context.Context, bytes int) error {
	if p == nil || p.snapshot == nil || bytes <= 0 {
		return ctx.Err()
	}
	snap := p.snapshot()
	rate := snap.BulkTransferRateLimit()
	if rate <= 0 {
		p.mu.Lock()
		p.nextAt = time.Time{}
		p.mu.Unlock()
		return ctx.Err()
	}
	dur := time.Duration(int64(bytes) * int64(time.Second) / rate)
	if dur <= 0 {
		return ctx.Err()
	}
	if dur > maxTransferWaitPerCall {
		dur = maxTransferWaitPerCall
	}

	nowFn := p.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	p.mu.Lock()
	if p.nextAt.Before(now) {
		p.nextAt = now
	}
	target := p.nextAt.Add(dur)
	// 防止多个并发上传叠加把退让积压到过久，单次调用最多超前 maxTransferWaitPerCall
	if maxTarget := now.Add(maxTransferWaitPerCall); target.After(maxTarget) {
		target = maxTarget
	}
	p.nextAt = target
	wait := target.Sub(now)
	p.mu.Unlock()

	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
