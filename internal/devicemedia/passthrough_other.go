//go:build !darwin

package devicemedia

import "errors"

// MP4TimeScale 是离线直通 MP4 轨道使用的统一时基（90kHz）。
const MP4TimeScale int32 = 90000

// H264Sample 描述单帧 H.264 AVCC 压缩样本（4 字节长度前缀，不含 SPS/PPS）。
type H264Sample struct {
	AVCC       []byte
	PTSUs      int64
	DurationUs int64
	KeyFrame   bool
}

// MuxH264Result 返回离线直通封装后的实际分辨率与轨道统计。
type MuxH264Result struct {
	Width        int
	Height       int
	Frames       int
	DurationMs   int64
	TimeScale    int32
	QuantizedPTS []int64
}

func MuxH264MP4(_ string, _, _ []byte, _ []H264Sample) (MuxH264Result, error) {
	return MuxH264Result{}, errors.New("H.264 passthrough MP4 mux is only supported on macOS")
}
