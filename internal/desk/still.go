package desk

import "time"

// 静止文字收敛参数：
// 画面停住后不再沿用 60/120fps 的高帧率薄预算连补 40 帧，改为把编码器 ExpectedFrameRate 临时降至 3-6fps
// 并把 DataRateLimits 突发窗口从 0.1s 放宽到 0.25s，让首几帧残差拿到更高比特预算快速把小字锐化，
// 一旦新采集帧到来立即切回运动低延迟配置。
const (
	stillRefineBudget = 16
	stillBurstPasses  = 4
	stillBurstMinGap  = 45 * time.Millisecond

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

// stillRefineInterval 返回第 pass 遍（0-based）静止收敛帧之前的等待间隔：
// 前 4 遍快拍让停滚瞬间约 200ms 内文字立刻变锐，后续按 3-6fps 低频温和收敛，省 CPU 与带宽。
func stillRefineInterval(fpsCap uint32, pass int) time.Duration {
	if fpsCap == 0 {
		fpsCap = 60
	}
	if pass < stillBurstPasses {
		return max(stillBurstMinGap, time.Second/time.Duration(fpsCap))
	}
	return time.Second / time.Duration(stillRefineFPS(fpsCap))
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
