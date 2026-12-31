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
	"posse/internal/plugin"
)

// CaptureOptions 配置 USB 物理 iPhone 的 CoreMediaIO 画面与音频采集。
type CaptureOptions struct {
	UDID         string
	DeviceName   string
	MaxLongSide  int
	DisableAudio bool
	OnFrame      func(img *image.RGBA, ptsUs int64)
	// OnNV12Frame 启用原生 NV12 双平面直出回调，避免 AVFoundation 转 32BGRA 与 CPU 缩放/重排开销。
	// yPlane 与 uvPlane 仅在回调期间有效，调用方须在返回前完成拷贝。
	OnNV12Frame func(w, h int, matrix plugin.YUVMatrix, fullRange bool, yPlane []byte, yStride int, uvPlane []byte, uvStride int, ptsUs int64)
}

type muxedCandidate struct {
	uniqueID string
	name     string
	modelID  string
}

// looksLikeHardwareIOSUDID 判断字符串是否为苹果物理硬件 UDID（A12+ 的 24 位十六进制或旧款的 40 位十六进制），
// 从而将其与 macOS CoreMediaIO com.apple.cmio.guid.substitute 生成的 32 位随机 RFC 4122 UUID 区分开来。
func looksLikeHardwareIOSUDID(s string) bool {
	norm := NormalizeUDID(s)
	if len(norm) != 24 && len(norm) != 40 {
		return false
	}
	for i := 0; i < len(norm); i++ {
		c := norm[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// selectIOSMuxedCandidate 按三层策略匹配目标 USB iOS 采集设备；当显式指定 udid 时，
// 严禁命中带有不同硬件 UDID 的其他真机，避免多台 iPhone 并存时串台。
func selectIOSMuxedCandidate(cands []muxedCandidate, udid, deviceName string) (int, bool) {
	return selectIOSMuxedCandidateWithHint(cands, udid, deviceName, nil, 0)
}

func selectIOSMuxedCandidateWithHint(cands []muxedCandidate, udid, deviceName string, extraNames []string, usbCount int) (int, bool) {
	if len(cands) == 0 {
		return -1, false
	}
	udid = strings.TrimSpace(udid)

	// 1. 归一化 UDID 精确匹配。
	if udid != "" {
		for i, c := range cands {
			if SameUDID(c.uniqueID, udid) {
				return i, true
			}
		}
	}

	// 若调用方指定了目标 UDID，剔除所有明确带有另一台设备硬件 UDID 的候选设备；
	// macOS 隐私替换生成的 32 位随机 CMIO UUID（com.apple.cmio.guid.substitute）不含硬件 UDID，不得误剔。
	eligible := make([]int, 0, len(cands))
	for i, c := range cands {
		if udid != "" && looksLikeHardwareIOSUDID(c.uniqueID) && !SameUDID(c.uniqueID, udid) {
			continue
		}
		eligible = append(eligible, i)
	}
	if len(eligible) == 0 {
		return -1, false
	}

	// 2. 设备名精确（忽略大小写）且唯一匹配（优先匹配实时 lockdownd 名称，再回退 devicectl 缓存名）。
	names := make([]string, 0, 1+len(extraNames))
	for _, extra := range extraNames {
		if n := strings.TrimSpace(extra); n != "" {
			names = append(names, n)
		}
	}
	if n := strings.TrimSpace(deviceName); n != "" {
		names = append(names, n)
	}
	for _, wantName := range names {
		var nameHits []int
		for _, idx := range eligible {
			if strings.EqualFold(strings.TrimSpace(cands[idx].name), wantName) {
				nameHits = append(nameHits, idx)
			}
		}
		if len(nameHits) == 1 {
			return nameHits[0], true
		}
	}

	// 指定 UDID 却既未命中 UDID 又未命中设备名时，仅在明确证实 USB 总线上只有 1 台真机时才允许兜底（fail-closed 防多机串台）。
	if udid != "" && usbCount != 1 {
		return -1, false
	}

	// 3. 单台 USB 真机场景下仅兜底具备 iOS 特征的候选，避免非 iOS muxed 采集卡抢占目标真机。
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
	if udid == "" && len(eligible) == 1 {
		return eligible[0], true
	}
	return -1, false
}

type captureAudioReader struct {
	ch      chan devicemedia.AudioPacket
	closed  atomic.Bool
	done    chan struct{}
	once    sync.Once
	onClose func()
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
	var onClose func()
	r.once.Do(func() {
		r.closed.Store(true)
		close(r.done)
		onClose = r.onClose
	})
	if onClose != nil {
		onClose()
	}
	return nil
}

// errCaptureUnavailable 在非 macOS 平台返回。
var errCaptureUnavailable = errors.New("USB iPhone screen capture requires macOS")

// OpenAudioReader 按需挂载 USB iPhone 音频输出并返回实时音频流；
// 流关闭且无新订阅者时自动摘除 AVCaptureAudioDataOutput，避免仅看画面时触发 macOS 麦克风橙色指示灯。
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
	// 权限申请可能等待用户操作 macOS 弹窗，绝不可持 sessionMu 阻塞关窗流程。
	if err := c.ensureAudioAccess(ctx); err != nil {
		return nil, err
	}

	r := newCaptureAudioReader()
	r.onClose = func() {
		c.releaseAudioReader(r)
	}

	c.sessionMu.Lock()
	if c.closed.Load() {
		c.sessionMu.Unlock()
		r.onClose = nil
		_ = r.Close()
		return nil, errors.New("USB iPhone capture session is closed")
	}
	if err := c.attachAudioLocked(); err != nil {
		c.sessionMu.Unlock()
		r.onClose = nil
		_ = r.Close()
		return nil, err
	}
	c.audioMu.Lock()
	old := c.audioReader
	c.audioReader = r
	c.audioMu.Unlock()
	c.sessionMu.Unlock()

	if old != nil {
		_ = old.Close()
	}
	return r, nil
}

func (c *CaptureSession) releaseAudioReader(r *captureAudioReader) {
	if c == nil || r == nil || c.closed.Load() {
		return
	}
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if c.closed.Load() {
		return
	}
	c.audioMu.Lock()
	if c.audioReader != r {
		c.audioMu.Unlock()
		return
	}
	c.audioReader = nil
	c.audioMu.Unlock()
	c.detachAudioLocked()
}
