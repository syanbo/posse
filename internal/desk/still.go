package desk

import "time"

// 静止文字收敛与输入防争抢参数：
// 画面停住后按「3 遍快拍 → ~300ms 独立峰值清晰帧（CongestionNone 时临时拉升至 1.5x 码率）→ 低频收敛」节奏补清小字；
// 高码率（>=4Mbps）设 8 遍上限、低码率保留 16 遍以保证 800kbps 清晰度，同时连续 2 遍输出低于单帧预算 3% 时早停。
const (
	stillRefineBudgetHigh = 8
	stillRefineBudgetLow  = 16
	stillHighBitrateEdge  = 4_000_000

	stillBurstPasses = 3
	stillPeakPass    = 3
	stillBurstMinGap = 50 * time.Millisecond
	stillPeakGap     = 80 * time.Millisecond
	stillPeakMaxBits = 24_000_000

	stillTinyFramePermille = 30
	stillTinyStopStreak    = 2

	// 画面停住后至少等待的静默时长（配合 stillRefineBudget/stillRefineInterval 做静止文字收敛）。
	// 停住的判定至少等 3 个采集间隔：帧率上限降到 10 帧时动着的画面也是 100ms 一帧，插进去补会抢走每帧的预算。
	refineIdle = 100 * time.Millisecond

	// 实质输入事件（排除 EventMove）到达后短暂让路，避免静止补帧抢占交互首帧预算；
	// 单次静止周期累计推迟封顶 300ms，保证高频操作间隙后必然收敛。
	inputRefineHold     = 120 * time.Millisecond
	inputRefineMaxDefer = 300 * time.Millisecond

	motionRateWindowSecs = 0.1
	stillRateWindowSecs  = 0.25
)

// stillRefineFPS 返回静止文字收敛阶段交给 VideoToolbox 的临时预期帧率（3–6 fps）。
func stillRefineFPS(fpsCap uint32) uint32 {
	if fpsCap == 0 {
		fpsCap = 60
	}
	switch {
	case fpsCap >= 60:
		return 6
	case fpsCap >= 15:
		return 4
	default:
		return 3
	}
}

// stillRefineBudgetFor 按当前码率分档返回单次静止周期的最多补帧次数：
// 码率充足（>= 4Mbps）8 遍即可收敛；低码率保留 16 遍避免 800kbps 小字未锐化就停补。
func stillRefineBudgetFor(bits uint32) int {
	if bits >= stillHighBitrateEdge {
		return stillRefineBudgetHigh
	}
	return stillRefineBudgetLow
}

// stillRefineInterval 返回第 pass 遍（0-based）静止收敛帧之前的等待间隔：
// pass 0..2 按 max(50ms, 1/fps) 快拍；pass 3 为独立峰值帧间隔 80ms（60fps 下落点约 280–330ms）；
// 后续 pass >= 4 按 3–6fps 低频温和收敛。
func stillRefineInterval(fpsCap uint32, pass int) time.Duration {
	if fpsCap == 0 {
		fpsCap = 60
	}
	if pass < stillBurstPasses {
		return max(stillBurstMinGap, time.Second/time.Duration(fpsCap))
	}
	if pass == stillPeakPass {
		return stillPeakGap
	}
	return time.Second / time.Duration(stillRefineFPS(fpsCap))
}

// stillRefineBitrate 计算第 pass 遍静止补帧的目标码率：
// 仅在无拥塞（CongestionNone）且到达峰值帧（pass == stillPeakPass）时临时拉升至 1.5x
// （不超过画面满码率 fullBit 与 24Mbps 上限），下一帧由编码器状态机自动还原至常规码率。
func stillRefineBitrate(bits, fullBit uint32, pass int, cong CongestionLevel) uint32 {
	if bits < rateFloor {
		bits = rateFloor
	}
	if pass != stillPeakPass || cong != CongestionNone {
		return bits
	}
	boost := uint32(min(uint64(bits)*3/2, uint64(stillPeakMaxBits)))
	if fullBit > 0 && boost > fullBit {
		boost = fullBit
	}
	if boost < bits {
		return bits
	}
	return boost
}

// isStillFrameConverged 判断一帧静止补帧的输出字节是否已跌至单帧预算的 3% 以下（表示残差已收敛）。
func isStillFrameConverged(payloadBytes int, bits, stillFPS uint32) bool {
	if payloadBytes < 0 {
		return false
	}
	if stillFPS == 0 {
		stillFPS = 6
	}
	frameBytes := uint64(bits) / 8 / uint64(stillFPS)
	if frameBytes == 0 {
		return false
	}
	return uint64(payloadBytes)*1000 < frameBytes*stillTinyFramePermille
}

// hasActiveInputEvents 判断一批输入事件中是否包含非光标移动的实质交互事件。
// 明确排除 EventMove，防止 HideCursor 模式下移动光标不产帧时把静止补帧饿死。
func hasActiveInputEvents(events []Event) bool {
	for _, ev := range events {
		if ev.Kind != EventMove {
			return true
		}
	}
	return false
}

// shouldDeferRefineForInput 判断当前是否应为刚发生的实质输入暂缓本次静止补帧。
// 单次静止周期累计推迟上限为 inputRefineMaxDefer（300ms），避免持续点按/滚轮后永远不补清。
func shouldDeferRefineForInput(now, lastInput, lastFrame time.Time) bool {
	if lastInput.IsZero() {
		return false
	}
	if now.Sub(lastInput) >= inputRefineHold {
		return false
	}
	if !lastFrame.IsZero() && now.Sub(lastFrame) >= refineIdle+inputRefineMaxDefer {
		return false
	}
	return true
}

// dataRateLimitWindow 计算交给 kVTCompressionPropertyKey_DataRateLimits 的 (bytes, seconds)。
// 运动模式保持严格的 0.1s 窗口（bits/80）控制延迟；静止文字收敛模式保持相同平均码率，
// 但把突发窗口放宽到 0.25s（bits/32），允许单帧残差拿到更大比特预算加速文字清晰收敛。
func dataRateLimitWindow(bits uint32, still bool) (int64, float64) {
	if bits < rateFloor {
		bits = rateFloor
	}
	if bits > desktopRateCeil {
		bits = desktopRateCeil
	}
	if still {
		return int64(bits) / 32, stillRateWindowSecs
	}
	return int64(bits) / 80, motionRateWindowSecs
}
