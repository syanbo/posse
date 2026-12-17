package iosdevice

import (
	"context"
	"errors"
	"image"
	"io"
	"strings"
	"sync"
	"sync/atomic"

	"posse/internal/devicemedia"
)

// CaptureOptions 配置 USB 物理 iPhone 的 CoreMediaIO 画面与音频采集。
type CaptureOptions struct {
	UDID         string
	DeviceName   string
	MaxLongSide  int
	DisableAudio bool
	OnFrame      func(img *image.RGBA, ptsUs int64)
}

type muxedCandidate struct {
	uniqueID string
	name     string
	modelID  string
}

// selectIOSMuxedCandidate 按三层策略匹配目标 USB iOS 采集设备；当显式指定 udid 时，
// 严禁命中带有不同非空 uniqueID 的其他真机，避免多台 iPhone 并存时串台。
func selectIOSMuxedCandidate(cands []muxedCandidate, udid, deviceName string) (int, bool) {
	if len(cands) == 0 {
		return -1, false
	}
	udid = strings.TrimSpace(udid)
	deviceName = strings.TrimSpace(deviceName)

	// 1. 归一化 UDID 精确匹配。
	if udid != "" {
		for i, c := range cands {
			if SameUDID(c.uniqueID, udid) {
				return i, true
			}
		}
	}

	// 若调用方指定了目标 UDID，剔除所有已明确属于其他 UDID 的候选设备。
	eligible := make([]int, 0, len(cands))
	for i, c := range cands {
		if udid != "" && strings.TrimSpace(c.uniqueID) != "" && !SameUDID(c.uniqueID, udid) {
			continue
		}
		eligible = append(eligible, i)
	}
	if len(eligible) == 0 {
		return -1, false
	}

	// 2. 设备名精确（忽略大小写）且唯一匹配。
	if deviceName != "" {
		var nameHits []int
		for _, idx := range eligible {
			if strings.EqualFold(strings.TrimSpace(cands[idx].name), deviceName) {
				nameHits = append(nameHits, idx)
			}
		}
		if len(nameHits) == 1 {
			return nameHits[0], true
		}
	}

	// 3. 仅剩单台 iOS 候选设备或单台候选设备时兜底。
	var iosHits []int
	for _, idx := range eligible {
		c := cands[idx]
		lowModel := strings.ToLower(c.modelID)
		lowName := strings.ToLower(c.name)
		if strings.Contains(lowModel, "ios") || strings.Contains(lowName, "iphone") || strings.Contains(lowName, "ipad") {
			iosHits = append(iosHits, idx)
		}
	}
	if len(iosHits) == 1 {
		return iosHits[0], true
	}
	if len(eligible) == 1 {
		return eligible[0], true
	}
	return -1, false
}

type captureAudioReader struct {
	ch     chan devicemedia.AudioPacket
	closed atomic.Bool
	done   chan struct{}
	once   sync.Once
}

func newCaptureAudioReader() *captureAudioReader {
	return &captureAudioReader{
		ch:   make(chan devicemedia.AudioPacket, 32),
		done: make(chan struct{}),
	}
}

func (r *captureAudioReader) push(pkt devicemedia.AudioPacket) {
	if r.closed.Load() {
		return
	}
	select {
	case r.ch <- pkt:
	default:
		select {
		case <-r.ch:
		default:
		}
		select {
		case r.ch <- pkt:
		default:
		}
	}
}

func (r *captureAudioReader) NextAudio() (devicemedia.AudioPacket, error) {
	select {
	case <-r.done:
		return devicemedia.AudioPacket{}, io.EOF
	case pkt, ok := <-r.ch:
		if !ok {
			return devicemedia.AudioPacket{}, io.EOF
		}
		return pkt, nil
	}
}

func (r *captureAudioReader) Close() error {
	r.once.Do(func() {
		r.closed.Store(true)
		close(r.done)
	})
	return nil
}

// errCaptureUnavailable 在非 macOS 平台返回。
var errCaptureUnavailable = errors.New("USB iPhone screen capture requires macOS")

// OpenAudioReader 返回绑定到当前采集会话的实时音频流，供 devicemedia 按需开启播放或录屏混音。
func (c *CaptureSession) OpenAudioReader(ctx context.Context) (devicemedia.AudioStream, error) {
	if c == nil || c.closed.Load() {
		return nil, errors.New("USB iPhone capture session is closed")
	}
	if !c.HasAudio() {
		return nil, errors.New("USB iPhone audio capture is unavailable; grant Microphone access to PossePluginIOS.app in System Settings")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := newCaptureAudioReader()
	c.audioMu.Lock()
	if c.closed.Load() {
		c.audioMu.Unlock()
		_ = r.Close()
		return nil, errors.New("USB iPhone capture session is closed")
	}
	if c.audioReader != nil {
		_ = c.audioReader.Close()
	}
	c.audioReader = r
	c.audioMu.Unlock()
	return r, nil
}
