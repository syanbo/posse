package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	xdraw "golang.org/x/image/draw"

	"posse/internal/devicemedia"
	"posse/internal/plugin"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmedia"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidruntime"
	"posse/plugins/android/internal/androidthrottle"
	"posse/plugins/android/internal/androidvideo"
)

const (
	softwareH264Encoder    = "c2.android.avc.encoder"
	softwareFallbackReason = "hardware_fallback_software"
	safeFallbackReason     = "video_settings_fallback_safe"
	safeDefaultBitrateBps  = 8_000_000
)

type androidSurface struct {
	id        string
	serial    string
	managedID string
	dec       *androidvideo.Decoder
	media     *androidmedia.Media
	ring      *plugin.SHMRing
	shmGen    uint64
	cancel    context.CancelFunc

	stateMu           sync.Mutex
	sess              *androidmirror.Session
	encoder           string
	fallback          string
	videoOpts         androidmirror.VideoOptions
	safeFallbackTried bool
	recordPath        string
	recordAt          time.Time
	displayOff        bool
	screenState       string
	clipboardMode     string
	lastSentClip      string
	lastSentAt        time.Time
	manualClipUntil   time.Time
	clipSeq           uint64
	touchFeedback     bool
	showDeviceTouches bool
	proxyActive       bool
	deviceVol         int
	deviceVolMax      int
	busyCancel        context.CancelFunc
	darkSince         time.Time
	probedDark        bool
	darkGen           uint64
	lastSampleAt      time.Time
	probingDark       atomic.Bool

	frameMu      sync.RWMutex
	lastFrame    *image.RGBA
	frameW       int
	frameH       int
	firstFrameAt atomic.Int64

	tapMu     sync.Mutex
	tapID     string
	packetTap func(androidmirror.Packet, int64)
	tapEOF    func(string)
	gopCache  surfaceGOPCache
}

func float64Ptr(v float64) *float64 { return &v }
func strPtr(v string) *string       { return &v }

func (s *androidPluginServer) notifyState(st plugin.SurfaceState) {
	if s.conn == nil || st.SessionID == "" {
		return
	}
	_ = s.conn.Notify("surface.state", st)
}

func (s *androidPluginServer) notifyCursor(cur plugin.SurfaceCursor) {
	if cur.SessionID == "" {
		return
	}
	if surf := s.getSurface(cur.SessionID); surf != nil && surf.media != nil {
		surf.media.SetCursor(devicemedia.CursorOverlay{
			Kind:       cur.Kind,
			X1:         cur.X1,
			Y1:         cur.Y1,
			X2:         cur.X2,
			Y2:         cur.Y2,
			Width:      cur.Width,
			Height:     cur.Height,
			DurationMs: cur.DurationMs,
		})
	}
	if s.conn == nil {
		return
	}
	_ = s.conn.Notify("surface.cursor", cur)
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func (surf *androidSurface) currentSession() *androidmirror.Session {
	if surf == nil {
		return nil
	}
	surf.stateMu.Lock()
	sess := surf.sess
	surf.stateMu.Unlock()
	return sess
}

func (surf *androidSurface) replaceSession(next *androidmirror.Session, encoder, fallback string, opts androidmirror.VideoOptions) *androidmirror.Session {
	surf.stateMu.Lock()
	old := surf.sess
	surf.sess = next
	surf.encoder = encoder
	surf.fallback = fallback
	surf.videoOpts = opts
	surf.stateMu.Unlock()
	return old
}

func (surf *androidSurface) videoStatus() (encoder, fallback string) {
	if surf == nil {
		return "", ""
	}
	surf.stateMu.Lock()
	encoder, fallback = surf.encoder, surf.fallback
	surf.stateMu.Unlock()
	return encoder, fallback
}

func isSafeDefaultVideo(v androidmirror.VideoOptions) bool {
	return v.MaxSize == 0 && v.MaxFPS == 0 && v.BitRate == safeDefaultBitrateBps
}

func safeDefaultVideo(base androidmirror.VideoOptions) androidmirror.VideoOptions {
	base.MaxSize = 0
	base.MaxFPS = 0
	base.BitRate = safeDefaultBitrateBps
	base.Encoder = ""
	return base
}

// openMirrorSession 建立 scrcpy 视频与控制会话：硬编失败时先回退安全默认硬编（若当前非默认），再回退 Android 软件 H.264 编码器兜底。
func openMirrorSession(reqCtx, streamCtx context.Context, cli androidmirror.Client, serial string) (*androidmirror.Session, string, string, androidmirror.VideoOptions, error) {
	opts := androidmirror.VideoOptions{BitRate: safeDefaultBitrateBps}
	if cli.Video != nil {
		opts = *cli.Video
	}
	tryOpen := func(v androidmirror.VideoOptions) (*androidmirror.Session, error) {
		c := cli
		vCopy := v
		c.Video = &vCopy
		return c.Open(streamCtx, serial, true)
	}

	sess, err := tryOpen(opts)
	if err == nil {
		return sess, "hardware", "", opts, nil
	}
	if reqCtx.Err() != nil {
		return nil, "", "", opts, err
	}

	// 非安全默认参数硬编握手失败时，优先回退到安全默认（原画 8Mbps）再试硬编，避免直接降级软件编码。
	if !isSafeDefaultVideo(opts) {
		safeOpts := safeDefaultVideo(opts)
		if s2, err2 := tryOpen(safeOpts); err2 == nil {
			return s2, "hardware", safeFallbackReason, safeOpts, nil
		}
		if reqCtx.Err() != nil {
			return nil, "", "", opts, err
		}
		opts = safeOpts
	}

	// 硬编不可用时自动尝试 Android 软件 H.264 编码器兜底一次。
	swOpts := opts
	swOpts.Encoder = softwareH264Encoder
	if swSess, swErr := tryOpen(swOpts); swErr == nil {
		return swSess, softwareH264Encoder, softwareFallbackReason, swOpts, nil
	}
	return nil, "", "", opts, err
}

// fitFrameToSHM 保证待写入帧不超过 SHM 单槽容量：绝大多数分辨率零拷贝直出，仅极端大屏或旧版小槽时等比缩小到槽内上限避免静默黑屏。
func fitFrameToSHM(img *image.RGBA, slotCap int) *image.RGBA {
	if img == nil || slotCap <= 0 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w*h*4 <= slotCap {
		return img
	}
	scale := math.Sqrt(float64(slotCap) / float64(w*h*4))
	tw := max(2, int(float64(w)*scale)&^1)
	th := max(2, int(float64(h)*scale)&^1)
	for tw*th*4 > slotCap && (tw > 2 || th > 2) {
		if tw >= th && tw > 2 {
			tw -= 2
		} else if th > 2 {
			th -= 2
		}
	}
	if tw*th*4 > slotCap {
		return img
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
	return dst
}

// mapInputToVideoFrame 在触发 SHM 降采样兜底时，将宿主按 SHM 帧尺寸发来的输入坐标反算回 scrcpy 视频流原坐标。
func mapInputToVideoFrame(surf *androidSurface, x, y, w, h int) (int, int, int, int) {
	if surf == nil || w <= 0 || h <= 0 {
		return x, y, w, h
	}
	surf.frameMu.RLock()
	fw, fh := surf.frameW, surf.frameH
	surf.frameMu.RUnlock()
	if fw <= 0 || fh <= 0 || (w == fw && h == fh) {
		return x, y, w, h
	}
	mx := int(math.Round(float64(x) * float64(fw) / float64(w)))
	my := int(math.Round(float64(y) * float64(fh) / float64(h)))
	mx = min(max(mx, 0), fw-1)
	my = min(max(my, 0), fh-1)
	return mx, my, fw, fh
}

func (s *androidPluginServer) handleSurfaceOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p plugin.SurfaceOpenParams
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	if s.rt != nil {
		s.rt.SetDisconnected(p.DeviceID, false)
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	managedID := ""
	if s.rt != nil {
		managedID = s.rt.ManagedIDForSerial(p.DeviceID)
	}
	prefs, _ := s.ensureStore().EffectivePrefs(managedID)
	cli.Video = &androidmirror.VideoOptions{
		MaxSize:           prefs.MaxSize,
		MaxFPS:            prefs.FPS,
		BitRate:           int(prefs.BitrateMbps * 1_000_000),
		ClipboardAutosync: true,
		ShowTouches:       prefs.ShowDeviceTouches,
	}
	if p.MaxSize > 0 {
		cli.Video.MaxSize = p.MaxSize
	}
	if p.FPS > 0 {
		cli.Video.MaxFPS = p.FPS
	}
	if p.Bitrate > 0 {
		cli.Video.BitRate = int(p.Bitrate * 1_000_000)
	}

	dec, err := androidvideo.NewDecoder()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	var ring *plugin.SHMRing
	if p.SHMPath != "" {
		ring, err = plugin.OpenSHMRingByPath(p.SHMPath)
	} else {
		ring, err = plugin.CreateSHMRing("", defaultSHMSlotCapacity)
	}
	if err != nil {
		dec.Close()
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}

	streamCtx, cancel := context.WithCancel(context.Background())
	stopCancel := context.AfterFunc(ctx, cancel)
	sess, encoderName, fallbackReason, activeOpts, err := openMirrorSession(ctx, streamCtx, cli, p.DeviceID)
	stopCancel()
	if err != nil {
		cancel()
		dec.Close()
		_ = ring.Close()
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}

	s.mu.Lock()
	s.nextSeq++
	sid := fmt.Sprintf("and_%d", s.nextSeq)
	s.mu.Unlock()

	media := androidmedia.New(streamCtx, cli, p.DeviceID)
	media.SetVolume(prefs.AudioVolume)
	audioOn := false
	if prefs.Audio {
		if aerr := media.SetPlayback(true); aerr == nil {
			audioOn = true
		}
	}

	surf := &androidSurface{
		id:                sid,
		serial:            p.DeviceID,
		managedID:         managedID,
		sess:              sess,
		dec:               dec,
		media:             media,
		ring:              ring,
		shmGen:            1,
		cancel:            cancel,
		encoder:           encoderName,
		fallback:          fallbackReason,
		videoOpts:         activeOpts,
		safeFallbackTried: fallbackReason == safeFallbackReason || isSafeDefaultVideo(activeOpts),
		screenState:       "normal",
		clipboardMode:     prefs.ClipboardMode,
		touchFeedback:     prefs.TouchFeedback,
		showDeviceTouches: prefs.ShowDeviceTouches,
		deviceVol:         -1,
		deviceVolMax:      15,
	}

	s.mu.Lock()
	s.surfaces[sid] = surf
	s.mu.Unlock()

	go s.pumpVideo(streamCtx, cli, surf)
	go s.pumpDeviceMessages(streamCtx, surf, sess)
	go s.pumpMediaNotices(streamCtx, surf)
	go s.probeInitialDeviceState(streamCtx, cli, surf)

	return plugin.SurfaceOpenResult{
		SessionID:     sid,
		SHMGen:        surf.shmGen,
		ToolbarLayout: "right",
		Toolbar:       androidToolbarItems(audioOn, false, false),
		Drop: plugin.SurfaceDropSpec{
			Enabled:         true,
			DualZones:       true,
			TopZoneLabel:    "Photos",
			BottomZoneLabel: "Downloads",
		},
		SupportsPinch:     true,
		SupportsTilt:      true,
		SupportsClipboard: true,
		SupportsAudio:     true,
		AudioOn:           audioOn,
		AudioVolume:       prefs.AudioVolume,
		DeviceVolume:      -1,
		DeviceVolumeMax:   15,
		ClipboardMode:     prefs.ClipboardMode,
		TouchFeedback:     prefs.TouchFeedback,
		ShowDeviceTouches: prefs.ShowDeviceTouches,
		DisplayOff:        false,
		EncoderName:       encoderName,
		QualityPreset:     prefs.QualityPreset,
	}, nil
}

func androidToolbarItems(audioOn, recording, displayOff bool) []plugin.ToolbarItem {
	return []plugin.ToolbarItem{
		{ID: "back", Title: "Back", Group: "nav"},
		{ID: "home", Title: "Home", Group: "nav"},
		{ID: "recent", Title: "Recents", Group: "nav"},
		{ID: "screenshot", Title: "Screenshot", Group: "primary"},
		{ID: "record", Title: "Record", Group: "primary", Active: recording},
		{ID: "power", Title: "Power", Group: "primary"},
		{ID: "audio", Title: "Sound", Group: "primary", Active: audioOn},
		{ID: "notifications", Title: "Notifications", Group: "primary"},
		{ID: "screen_off_control", Title: "Screen Off Control", Group: "primary", Active: displayOff},
		{ID: "rotate", Title: "Rotate", Group: "primary"},
		{ID: "throttle", Title: "Network Throttle", Group: "primary"},
		{ID: "apps", Title: "Launch App", Group: "overflow", ToolKind: "apps"},
		{ID: "files", Title: "Device Files", Group: "overflow", ToolKind: "files"},
		{ID: "proxy", Title: "Wi-Fi Proxy", Group: "overflow", ToolKind: "proxy"},
		{ID: "hotspot", Title: "Hotspot", Group: "overflow", ToolKind: "hotspot"},
		{ID: "clipboard", Title: "Clipboard", Group: "overflow", ToolKind: "clipboard"},
		{ID: "touch_feedback", Title: "Touch Feedback", Group: "overflow", ToolKind: "touch_feedback"},
		{ID: "prefs", Title: "Quality & Settings", Group: "overflow", ToolKind: "prefs"},
		{ID: "reboot", Title: "Restart Device", Group: "overflow", ToolKind: "reboot"},
	}
}

func (s *androidPluginServer) probeInitialDeviceState(ctx context.Context, cli androidmirror.Client, surf *androidSurface) {
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
	encName, fbReason := surf.videoStatus()
	st := plugin.SurfaceState{
		SessionID:       surf.id,
		Ready:           true,
		EncoderName:     encName,
		QualityFallback: fbReason,
	}
	if vol, err := dev.MediaVolume(pctx); err == nil {
		surf.stateMu.Lock()
		surf.deviceVol = vol.Current
		surf.deviceVolMax = vol.Max
		surf.stateMu.Unlock()
		st.DeviceVolume = intPtr(vol.Current)
		st.DeviceVolumeMax = intPtr(vol.Max)
	}
	if wp, err := dev.Proxy(pctx); err == nil {
		active := strings.TrimSpace(wp.Host) != ""
		surf.stateMu.Lock()
		surf.proxyActive = active
		surf.stateMu.Unlock()
		st.ProxyActive = boolPtr(active)
	}
	if on, err := dev.Touches(pctx); err == nil {
		surf.stateMu.Lock()
		surf.showDeviceTouches = on
		surf.stateMu.Unlock()
		st.ShowDeviceTouches = boolPtr(on)
	}
	if s.throttle != nil {
		ts := s.throttle.Status(surf.serial)
		st.Throttle = surfaceThrottleFromStatus(ts)
	}
	s.notifyState(st)
}

func surfaceThrottleFromStatus(ts androidthrottle.Status) *plugin.SurfaceThrottleState {
	return &plugin.SurfaceThrottleState{
		Active:      ts.Active,
		Preset:      ts.Preset,
		DownKBps:    ts.DownKBps,
		UpKBps:      ts.UpKBps,
		LatencyMs:   ts.LatencyMs,
		JitterMs:    ts.JitterMs,
		DropPct:     ts.DropPct,
		Offline:     ts.Offline,
		Upstream:    ts.Upstream,
		DownRateBps: ts.DownRateBps,
		UpRateBps:   ts.UpRateBps,
		ActiveConns: ts.ActiveConns,
	}
}

func (s *androidPluginServer) pumpMediaNotices(ctx context.Context, surf *androidSurface) {
	if surf.media == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-surf.media.Notices():
			if !ok {
				return
			}
			if err != nil {
				playing, recording := surf.media.Status()
				if !recording {
					s.conn.EndTransaction(guiRecordTxID(surf.id))
				}
				s.notifyState(plugin.SurfaceState{
					SessionID:  surf.id,
					Ready:      true,
					AudioOn:    boolPtr(playing),
					AudioError: strPtr(err.Error()),
					Recording:  boolPtr(recording),
				})
			}
		}
	}
}

func (s *androidPluginServer) pumpDeviceMessages(ctx context.Context, surf *androidSurface, sess *androidmirror.Session) {
	if sess == nil {
		return
	}
	_ = sess.ReadDeviceMessages(func(text string) {
		if ctx.Err() != nil {
			return
		}
		surf.stateMu.Lock()
		mode := surf.clipboardMode
		manualAllowed := time.Now().Before(surf.manualClipUntil)
		if manualAllowed {
			surf.manualClipUntil = time.Time{}
		}
		isEcho := !manualAllowed && text == surf.lastSentClip && time.Since(surf.lastSentAt) < 4*time.Second
		if !manualAllowed && mode != androidruntime.ClipboardBidirectional && mode != androidruntime.ClipboardReceiveOnly {
			surf.stateMu.Unlock()
			return
		}
		if isEcho {
			surf.stateMu.Unlock()
			return
		}
		surf.clipSeq++
		seq := surf.clipSeq
		surf.stateMu.Unlock()

		s.notifyState(plugin.SurfaceState{
			SessionID:     surf.id,
			Ready:         true,
			ClipboardText: text,
			ClipboardSeq:  seq,
		})
	}, nil)
}

func (s *androidPluginServer) pumpVideo(ctx context.Context, cli androidmirror.Client, surf *androidSurface) {
	var disconnectErr error
	defer func() {
		if ctx.Err() == nil {
			msg := "Android mirror stream disconnected"
			if disconnectErr != nil {
				msg = disconnectErr.Error()
			}
			s.notifyState(plugin.SurfaceState{
				SessionID:    surf.id,
				Ready:        false,
				Disconnected: true,
				Error:        msg,
			})
		}
		s.closeSurface(surf.id)
	}()

	// 每秒推送一次实时 FPS、录屏计时，并在 0 FPS 暗屏时驱动息屏/隐私黑屏探测。
	var frameCount atomic.Int64
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n := frameCount.Swap(0)
				now := time.Now()
				surf.frameMu.RLock()
				w, h := surf.frameW, surf.frameH
				lastImg := surf.lastFrame
				surf.frameMu.RUnlock()
				if n == 0 && lastImg != nil {
					// 手机息屏时往往只发 1 帧黑帧随后 0 FPS，需在 1Hz 心跳里持续推进暗屏探测，否则唤醒浮卡永不弹出。
					s.tickDarkScreen(ctx, cli, surf, lastImg, now)
				}
				elapsed := 0
				recording := false
				if surf.media != nil {
					_, recording = surf.media.Status()
				}
				surf.stateMu.Lock()
				recAt := surf.recordAt
				surf.stateMu.Unlock()
				if recording && !recAt.IsZero() {
					elapsed = max(1, int(time.Since(recAt).Seconds()))
				}
				encName, fbReason := surf.videoStatus()
				st := plugin.SurfaceState{
					SessionID:           surf.id,
					Ready:               surf.firstFrameAt.Load() > 0,
					FPS:                 float64Ptr(float64(n)),
					Width:               w,
					Height:              h,
					Recording:           boolPtr(recording),
					RecordingElapsedSec: elapsed,
					EncoderName:         encName,
					QualityFallback:     fbReason,
				}
				if s.throttle != nil {
					// 无论当前是否开启弱网均同步 Throttle 状态，确保多画布或 CLI 关闭弱网时 UI 在 1s 内收敛。
					st.Throttle = surfaceThrottleFromStatus(s.throttle.Status(surf.serial))
				}
				s.notifyState(st)
			}
		}
	}()

	for ctx.Err() == nil {
		sess := surf.currentSession()
		if sess == nil {
			return
		}
		pkt, err := sess.Next()
		if err != nil {
			// 首帧到达前即断流且当前为非默认画质参数时，自动回退安全默认重试一次（对齐 AndroidMirror）。
			if ctx.Err() == nil && surf.firstFrameAt.Load() == 0 {
				surf.stateMu.Lock()
				canFallback := !surf.safeFallbackTried && !isSafeDefaultVideo(surf.videoOpts)
				baseOpts := surf.videoOpts
				if canFallback {
					surf.safeFallbackTried = true
				}
				surf.stateMu.Unlock()
				if canFallback {
					safeCli := cli
					safeOpts := safeDefaultVideo(baseOpts)
					safeCli.Video = &safeOpts
					if newSess, encName, fbReason, activeOpts, openErr := openMirrorSession(ctx, ctx, safeCli, surf.serial); openErr == nil {
						if fbReason == "" {
							fbReason = safeFallbackReason
						}
						oldSess := surf.replaceSession(newSess, encName, fbReason, activeOpts)
						if oldSess != nil {
							oldSess.Close()
						}
						surf.dec.Reset()
						go s.pumpDeviceMessages(ctx, surf, newSess)
						s.notifyState(plugin.SurfaceState{
							SessionID:       surf.id,
							Ready:           false,
							EncoderName:     encName,
							QualityFallback: fbReason,
						})
						continue
					}
				}
			}
			disconnectErr = err
			return
		}
		// 解码之前先把原始 H.264 包与会话头包同步给有界 GOP 缓存与在途录制 tap，避免漏包或被解码错误拦截。
		surf.dispatchPacket(pkt, time.Now().UnixNano())
		if len(pkt.Data) == 0 {
			// scrcpy 4.1 尺寸变更/旋转包：主动重置 VideoToolbox 参数集与会话。
			surf.dec.Reset()
			continue
		}
		img, err := surf.dec.Decode(pkt.Data)
		if err != nil || img == nil {
			continue
		}
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		if w <= 0 || h <= 0 {
			continue
		}
		now := time.Now()
		first := surf.firstFrameAt.CompareAndSwap(0, now.UnixNano())
		surf.frameMu.Lock()
		surf.lastFrame = img
		surf.frameW = w
		surf.frameH = h
		surf.frameMu.Unlock()
		frameCount.Add(1)

		if first {
			encName, fbReason := surf.videoStatus()
			s.notifyState(plugin.SurfaceState{
				SessionID:       surf.id,
				Ready:           true,
				Width:           w,
				Height:          h,
				EncoderName:     encName,
				QualityFallback: fbReason,
			})
		}

		s.observeDarkFrame(ctx, cli, surf, img, now)

		if surf.media != nil {
			surf.media.Frame(img, pkt.PTS)
		}
		writeImg := fitFrameToSHM(img, surf.ring.SlotCapacity())
		wb := writeImg.Bounds()
		seq, werr := surf.ring.WriteRGBA(wb.Dx(), wb.Dy(), 0, now.UnixNano(), writeImg.Pix)
		if werr != nil {
			continue
		}
		_ = s.conn.Notify("surface.frame", plugin.FrameSignal{
			SessionID: surf.id,
			SHMGen:    surf.shmGen,
			Seq:       seq,
			Width:     wb.Dx(),
			Height:    wb.Dy(),
		})
	}
}

// isNearBlackFrame 按 16x16 网格抽样像素亮度，判定帧是否近黑（息屏或 FLAG_SECURE）。
func isNearBlackFrame(img *image.RGBA) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return false
	}
	const grid = 16
	var darkCount, totalCount, sumLuma int
	for gy := 0; gy < grid; gy++ {
		y := b.Min.Y + (gy*h)/grid
		for gx := 0; gx < grid; gx++ {
			x := b.Min.X + (gx*w)/grid
			i := img.PixOffset(x, y)
			r, g, bl := int(img.Pix[i]), int(img.Pix[i+1]), int(img.Pix[i+2])
			luma := (299*r + 587*g + 114*bl) / 1000
			if luma <= 18 {
				darkCount++
			}
			sumLuma += luma
			totalCount++
		}
	}
	return totalCount > 0 && darkCount*10 >= totalCount*9 && sumLuma/totalCount <= 18
}

func (s *androidPluginServer) tickDarkScreen(ctx context.Context, cli androidmirror.Client, surf *androidSurface, lastImg *image.RGBA, now time.Time) {
	if lastImg == nil || !isNearBlackFrame(lastImg) {
		return
	}
	surf.stateMu.Lock()
	if surf.darkSince.IsZero() {
		surf.darkSince = now
		surf.stateMu.Unlock()
		return
	}
	shouldProbe := !surf.probedDark && now.Sub(surf.darkSince) >= 1500*time.Millisecond
	probeGen := surf.darkGen
	surf.stateMu.Unlock()
	if shouldProbe {
		s.launchDarkScreenProbe(ctx, cli, surf, probeGen)
	}
}

func (s *androidPluginServer) observeDarkFrame(ctx context.Context, cli androidmirror.Client, surf *androidSurface, img *image.RGBA, now time.Time) {
	surf.stateMu.Lock()
	// 非 normal 态（息屏/唤醒中/安全黑屏）下必须检查每一帧，防止亮屏静态尾帧落在 500ms 节流窗内导致遮罩卡住。
	if surf.screenState == "normal" && now.Sub(surf.lastSampleAt) < 500*time.Millisecond {
		surf.stateMu.Unlock()
		return
	}
	surf.lastSampleAt = now
	if !isNearBlackFrame(img) {
		surf.darkSince = time.Time{}
		surf.probedDark = false
		surf.darkGen++
		changed := surf.screenState != "normal"
		surf.screenState = "normal"
		surf.stateMu.Unlock()
		if changed {
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, ScreenState: "normal"})
		}
		return
	}
	if surf.darkSince.IsZero() {
		surf.darkSince = now
		surf.stateMu.Unlock()
		return
	}
	shouldProbe := !surf.probedDark && now.Sub(surf.darkSince) >= 1500*time.Millisecond
	probeGen := surf.darkGen
	surf.stateMu.Unlock()
	if shouldProbe {
		s.launchDarkScreenProbe(ctx, cli, surf, probeGen)
	}
}

func (s *androidPluginServer) launchDarkScreenProbe(ctx context.Context, cli androidmirror.Client, surf *androidSurface, probeGen uint64) {
	if !surf.probingDark.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer surf.probingDark.Store(false)
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		surf.stateMu.Lock()
		displayOff := surf.displayOff
		surf.stateMu.Unlock()

		dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
		nextState := "normal"
		conclusive := false
		var pwr androiddevice.DisplayPowerState
		var pwrErr error
		if displayOff {
			// 息屏控制期间 scrcpy 已关闭物理主屏，仅采信系统 mWakefulness 避免被 Display State=OFF 误判。
			pwr, pwrErr = dev.PowerWakefulness(pctx)
		} else {
			pwr, pwrErr = dev.DisplayPower(pctx)
		}
		if pwrErr == nil && pwr == androiddevice.DisplayOff {
			nextState = "off"
			conclusive = true
		} else {
			prot, protErr := dev.ScreenProtected(pctx)
			if protErr == nil && prot {
				nextState = "protected"
				conclusive = true
			} else if pwrErr == nil && pwr == androiddevice.DisplayOn && protErr == nil {
				conclusive = true
			}
		}
		surf.stateMu.Lock()
		// 探测期间若已收到亮帧（darkGen 推进），直接丢弃过期结果，避免把亮屏误盖为息屏遮罩。
		if surf.darkGen != probeGen {
			surf.stateMu.Unlock()
			return
		}
		if conclusive {
			surf.probedDark = true
		} else {
			// 探测超时或处于过渡态时不锁死 probedDark，延后 1.5s 再试避免错过真实休眠。
			surf.darkSince = time.Now()
		}
		changed := surf.screenState != nextState
		surf.screenState = nextState
		surf.stateMu.Unlock()
		if changed {
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, ScreenState: nextState})
		}
	}()
}

func (s *androidPluginServer) handleSurfaceClose(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &p)
	s.closeSurface(p.SessionID)
	return map[string]bool{"ok": true}, nil
}

// surfaceKeyMap 将宿主标准按键名映射到 Android KeyEvent keycode。
var surfaceKeyMap = map[string]int{
	"enter": 66, "return": 66,
	"escape": 111, "esc": 111,
	"backspace": 67, "del": 67,
	"delete": 112,
	"tab":    61,
	"space":  62,
	"up":     19, "down": 20, "left": 21, "right": 22,
	"home": 122, "end": 123, "pageup": 92, "pagedown": 93,
	"a": 29, "b": 30, "c": 31, "d": 32, "e": 33, "f": 34, "g": 35,
	"h": 36, "i": 37, "j": 38, "k": 39, "l": 40, "m": 41, "n": 42,
	"o": 43, "p": 44, "q": 45, "r": 46, "s": 47, "t": 48, "u": 49,
	"v": 50, "w": 51, "x": 52, "y": 53, "z": 54,
	"0": 7, "1": 8, "2": 9, "3": 10, "4": 11, "5": 12, "6": 13, "7": 14, "8": 15, "9": 16,
	"-": 69, "=": 70, "[": 71, "]": 72, "\\": 73, ";": 74, "'": 75, ",": 55, ".": 56, "/": 76, "`": 68,
}

func androidMetaFromMods(mods uint32) uint32 {
	// mygo ui.Modifiers: Shift=1, Ctrl=2, Alt=4, Cmd=8
	var meta uint32
	if mods&1 != 0 {
		meta |= 0x01 | 0x40 // META_SHIFT_ON | META_SHIFT_LEFT_ON
	}
	if mods&2 != 0 {
		meta |= 0x1000 | 0x2000 // META_CTRL_ON | META_CTRL_LEFT_ON
	}
	if mods&4 != 0 {
		meta |= 0x02 | 0x10 // META_ALT_ON | META_ALT_LEFT_ON
	}
	return meta
}

func (s *androidPluginServer) handleSurfaceInput(ctx context.Context, raw json.RawMessage) (any, error) {
	var in plugin.SurfaceInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	surf := s.getSurface(in.SessionID)
	sess := surf.currentSession()
	if surf == nil || sess == nil {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
	}
	switch in.Kind {
	case "clear_cursor":
		if surf.media != nil {
			surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
		}
		return map[string]bool{"ok": true}, nil
	case "touch":
		mx, my, mw, mh := mapInputToVideoFrame(surf, in.X, in.Y, in.Width, in.Height)
		if surf.media != nil {
			if in.Action == "down" {
				surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
			}
			surf.stateMu.Lock()
			tf := surf.touchFeedback
			surf.stateMu.Unlock()
			w, h := mw, mh
			if w <= 0 || h <= 0 {
				surf.frameMu.RLock()
				w, h = surf.frameW, surf.frameH
				surf.frameMu.RUnlock()
			}
			surf.media.SetTouch(devicemedia.TouchOverlay{
				PointerID: max(1, in.PointerID),
				Action:    in.Action,
				X:         mx,
				Y:         my,
				Width:     w,
				Height:    h,
				Enabled:   tf,
			})
		}
		act := androidmirror.Move
		switch in.Action {
		case "down":
			act = androidmirror.Down
		case "up":
			act = androidmirror.Up
		case "cancel":
			act = androidmirror.Cancel
		}
		if err := sess.TouchPointer(uint64(max(1, in.PointerID)), act, mx, my, mw, mh); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "scroll":
		mx, my, mw, mh := mapInputToVideoFrame(surf, in.X, in.Y, in.Width, in.Height)
		if surf.media != nil {
			surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
		}
		if err := sess.Scroll(mx, my, mw, mh, in.DeltaX, in.DeltaY); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "key":
		if surf.media != nil {
			surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
		}
		code, ok := surfaceKeyMap[strings.ToLower(strings.TrimSpace(in.Key))]
		if !ok {
			if c2, ok2 := parseAndroidKeyCode(in.Key); ok2 {
				code, ok = c2, true
			}
		}
		if !ok {
			return map[string]bool{"ok": true}, nil
		}
		meta := androidMetaFromMods(in.Mods)
		var rep uint32
		if in.Repeat {
			rep = 1
		}
		if err := sess.KeyEvent(true, code, rep, meta); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if err := sess.KeyEvent(false, code, 0, meta); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "keyup":
		return map[string]bool{"ok": true}, nil
	case "text":
		if surf.media != nil {
			surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
		}
		if in.Text == "" {
			return map[string]bool{"ok": true}, nil
		}
		// 可打印短 ASCII 走原生 INJECT_TEXT；含中文/emoji 或超长文本走剪贴板粘贴（避免丢字报错）。
		if isSimpleASCII(in.Text) && len(in.Text) <= 240 {
			if err := sess.Text(in.Text); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		} else {
			if err := s.pasteTextToSurface(surf, in.Text, true); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
	case "paste":
		if in.Text == "" {
			return map[string]bool{"ok": true}, nil
		}
		pasteNow := in.Action != "sync_only"
		if !pasteNow {
			surf.stateMu.Lock()
			mode := surf.clipboardMode
			surf.stateMu.Unlock()
			if mode != androidruntime.ClipboardBidirectional && mode != androidruntime.ClipboardSendOnly {
				return map[string]bool{"ok": true}, nil
			}
		}
		if err := s.pasteTextToSurface(surf, in.Text, pasteNow); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "paste_image":
		if in.ImageBase64 == "" {
			return map[string]bool{"ok": true}, nil
		}
		pngBytes, err := base64.StdEncoding.DecodeString(in.ImageBase64)
		if err != nil {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "invalid base64 image"}
		}
		cli, err := s.bridge()
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
		if err := dev.SetClipboardImage(ctx, pngBytes); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if in.Action != "sync_only" {
			_ = sess.Key(androidKeyPaste)
		}
	case "cancel_busy":
		surf.stateMu.Lock()
		cancel := surf.busyCancel
		surf.busyCancel = nil
		surf.stateMu.Unlock()
		if cancel != nil {
			cancel()
		}
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, BusyMessage: "", CanCancel: false, StatusMessage: "Cancelled"})
	case "drop":
		go s.handleSurfaceDrop(surf, in.Paths, in.DropZone)
	}
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) pasteTextToSurface(surf *androidSurface, text string, paste bool) error {
	surf.stateMu.Lock()
	surf.clipSeq++
	seq := surf.clipSeq
	surf.lastSentClip = text
	surf.lastSentAt = time.Now()
	sess := surf.sess
	surf.stateMu.Unlock()
	if sess == nil {
		return errors.New("surface session not found")
	}
	return sess.WriteClipboard(seq, text, paste)
}

func isAPKPath(p string) bool {
	lower := strings.ToLower(p)
	return strings.HasSuffix(lower, ".apk") || strings.HasSuffix(lower, ".apks") || strings.HasSuffix(lower, ".apkm") || strings.HasSuffix(lower, ".xapk")
}

func isMediaPath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".heif", ".bmp", ".mp4", ".mov", ".mkv", ".webm", ".m4v":
		return true
	default:
		return false
	}
}

func (s *androidPluginServer) handleSurfaceDrop(surf *androidSurface, paths []string, dropZone string) {
	if len(paths) == 0 {
		return
	}
	cli, err := s.bridge()
	if err != nil {
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, StatusMessage: err.Error()})
		return
	}
	jobCtx, cancel := context.WithCancel(context.Background())
	surf.stateMu.Lock()
	if surf.busyCancel != nil {
		surf.busyCancel()
	}
	surf.busyCancel = cancel
	surf.stateMu.Unlock()
	defer func() {
		cancel()
		surf.stateMu.Lock()
		surf.busyCancel = nil
		surf.stateMu.Unlock()
	}()

	dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
	var apks, files []string
	for _, p := range paths {
		if isAPKPath(p) {
			apks = append(apks, p)
		} else {
			files = append(files, p)
		}
	}
	if len(apks) > 0 {
		s.notifyState(plugin.SurfaceState{
			SessionID:    surf.id,
			Ready:        true,
			BusyMessage:  fmt.Sprintf("Installing apps (%d)...", len(apks)),
			BusyProgress: -1,
			CanCancel:    true,
		})
		if err := dev.InstallPackages(jobCtx, apks, nil); err != nil {
			msg := fmt.Sprintf("Install failed: %s", err.Error())
			if errors.Is(err, context.Canceled) {
				msg = "Install cancelled"
			}
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, BusyMessage: "", CanCancel: false, StatusMessage: msg})
			return
		}
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, BusyMessage: "", CanCancel: false, StatusMessage: "Apps installed"})
	}
	if len(files) > 0 {
		toAlbum := dropZone == "top"
		remoteDir := "/sdcard/Download"
		if toAlbum {
			remoteDir = "/sdcard/Pictures/Posse"
		}
		if err := dev.EnsureDir(jobCtx, remoteDir); err != nil {
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, BusyMessage: "", CanCancel: false, StatusMessage: err.Error()})
			return
		}
		for i, f := range files {
			if jobCtx.Err() != nil {
				return
			}
			name := filepath.Base(f)
			s.notifyState(plugin.SurfaceState{
				SessionID:    surf.id,
				Ready:        true,
				BusyMessage:  fmt.Sprintf("Transferring %s (%d/%d)", name, i+1, len(files)),
				BusyProgress: float64(i) / float64(len(files)),
				CanCancel:    true,
			})
			finalRemote, err := dev.UploadWithPolicy(jobCtx, f, remoteDir, androiddevice.ConflictKeepBoth, nil)
			if err != nil {
				msg := fmt.Sprintf("Transfer failed: %s", err.Error())
				if errors.Is(err, context.Canceled) {
					msg = "Transfer cancelled"
				}
				s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, BusyMessage: "", CanCancel: false, StatusMessage: msg})
				return
			}
			if toAlbum && isMediaPath(f) {
				scanTarget := finalRemote
				if scanTarget == "" {
					scanTarget = path.Join(remoteDir, name)
				}
				_ = dev.ScanMedia(jobCtx, scanTarget)
			}
		}
		doneMsg := fmt.Sprintf("Saved to Downloads (%d)", len(files))
		if toAlbum {
			doneMsg = fmt.Sprintf("Imported to Photos (%d)", len(files))
		}
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, BusyMessage: "", BusyProgress: 1, CanCancel: false, StatusMessage: doneMsg})
	}
}

func (s *androidPluginServer) handleToolbarAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string          `json:"sessionId"`
		ActionID  string          `json:"actionId"`
		Payload   json.RawMessage `json:"payload,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	surf := s.getSurface(p.SessionID)
	sess := surf.currentSession()
	if surf == nil || sess == nil {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
	}
	switch p.ActionID {
	case "back":
		return map[string]bool{"ok": true}, sess.Key(androidKeyBack)
	case "home":
		return map[string]bool{"ok": true}, sess.Key(androidKeyHome)
	case "recent":
		return map[string]bool{"ok": true}, sess.Key(androidKeyAppSwitch)
	case "power":
		return map[string]bool{"ok": true}, sess.Key(androidKeyPower)
	case "rotate":
		return map[string]bool{"ok": true}, sess.Rotate()
	case "wake":
		surf.stateMu.Lock()
		prevDisplayOff := surf.displayOff
		surf.displayOff = false
		surf.screenState = "waking"
		surf.darkGen++
		surf.probedDark = false
		surf.darkSince = time.Time{}
		surf.lastSampleAt = time.Time{}
		surf.stateMu.Unlock()
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, ScreenState: "waking", DisplayOff: boolPtr(false)})
		cli, _ := s.bridge()
		if err := s.wakeAndroidDevice(ctx, cli, surf.serial, surf); err != nil {
			surf.stateMu.Lock()
			surf.displayOff = prevDisplayOff
			surf.screenState = "off"
			surf.stateMu.Unlock()
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, ScreenState: "off", DisplayOff: boolPtr(prevDisplayOff)})
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	case "screen_off_control":
		surf.stateMu.Lock()
		nextOff := !surf.displayOff
		surf.displayOff = nextOff
		surf.stateMu.Unlock()
		var err error
		if nextOff {
			err = sess.DisplayPower(false)
		} else {
			err = sess.WakeDisplay()
		}
		if err != nil {
			surf.stateMu.Lock()
			surf.displayOff = !nextOff
			surf.stateMu.Unlock()
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, DisplayOff: boolPtr(nextOff)})
		return map[string]any{"ok": true, "displayOff": nextOff}, nil
	case "notifications":
		var body struct {
			Action string `json:"action"` // "expand" | "collapse"
		}
		_ = json.Unmarshal(p.Payload, &body)
		expand := body.Action != "collapse"
		if err := sess.Notifications(expand); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	case "audio":
		var body struct {
			Enabled      *bool `json:"enabled,omitempty"`
			Volume       *int  `json:"volume,omitempty"`
			DeviceVolume *int  `json:"deviceVolume,omitempty"`
		}
		_ = json.Unmarshal(p.Payload, &body)
		if body.DeviceVolume != nil {
			cli, err := s.bridge()
			if err != nil {
				return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
			}
			dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
			vol, err := dev.SetMediaVolume(ctx, *body.DeviceVolume)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			surf.stateMu.Lock()
			surf.deviceVol = vol.Current
			surf.deviceVolMax = vol.Max
			surf.stateMu.Unlock()
			s.notifyState(plugin.SurfaceState{
				SessionID:       surf.id,
				Ready:           true,
				DeviceVolume:    intPtr(vol.Current),
				DeviceVolumeMax: intPtr(vol.Max),
			})
			return map[string]any{"ok": true, "deviceVolume": vol.Current, "deviceVolumeMax": vol.Max}, nil
		}
		if body.Volume != nil && surf.media != nil {
			v := min(100, max(0, *body.Volume))
			surf.media.SetVolume(v)
			s.persistSurfacePref(surf.managedID, func(d *androidruntime.MirrorPrefs) { d.AudioVolume = v })
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, AudioVolume: intPtr(v)})
			if body.Enabled == nil {
				return map[string]any{"ok": true, "audioVolume": v}, nil
			}
		}
		var playing bool
		var err error
		if body.Enabled != nil {
			if surf.media == nil {
				return nil, &plugin.RPCError{Code: "unavailable", Message: "audio engine unavailable"}
			}
			err = surf.media.SetPlayback(*body.Enabled)
			playing = *body.Enabled
		} else {
			playing, err = s.toggleSurfaceAudio(surf)
		}
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.persistSurfacePref(surf.managedID, func(d *androidruntime.MirrorPrefs) { d.Audio = playing })
		s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, AudioOn: boolPtr(playing), AudioError: strPtr("")})
		return map[string]any{"ok": true, "audio": playing}, nil
	case "paste_image":
		var body struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(p.Payload, &body); err != nil || strings.TrimSpace(body.Path) == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "path required"}
		}
		cleanPath := filepath.Clean(body.Path)
		cleanTmp := filepath.Clean(os.TempDir())
		base := filepath.Base(cleanPath)
		if filepath.Dir(cleanPath) != cleanTmp || !strings.HasPrefix(base, "posse-clip-") || !strings.HasSuffix(base, ".png") {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "invalid temp image path"}
		}
		pngBytes, err := os.ReadFile(cleanPath)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		cli, err := s.bridge()
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
		if err := dev.SetClipboardImage(ctx, pngBytes); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		_ = sess.Key(androidKeyPaste)
		return map[string]bool{"ok": true}, nil
	case "clipboard":
		var body struct {
			Action string `json:"action"` // "set_mode" | "copy" | "pull"
			Mode   string `json:"mode"`
		}
		_ = json.Unmarshal(p.Payload, &body)
		switch body.Action {
		case "copy":
			surf.stateMu.Lock()
			surf.manualClipUntil = time.Now().Add(5 * time.Second)
			surf.stateMu.Unlock()
			if err := sess.RequestClipboard(1); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		case "pull":
			surf.stateMu.Lock()
			surf.manualClipUntil = time.Now().Add(5 * time.Second)
			surf.stateMu.Unlock()
			if err := sess.RequestClipboard(0); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]bool{"ok": true}, nil
		default:
			if body.Mode == "" {
				return nil, &plugin.RPCError{Code: "bad_request", Message: "clipboard mode required"}
			}
			surf.stateMu.Lock()
			surf.clipboardMode = body.Mode
			surf.stateMu.Unlock()
			s.persistSurfacePref(surf.managedID, func(d *androidruntime.MirrorPrefs) { d.ClipboardMode = body.Mode })
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, ClipboardMode: body.Mode})
			return map[string]any{"ok": true, "clipboardMode": body.Mode}, nil
		}
	case "touch_feedback":
		var body struct {
			Local  *bool `json:"local,omitempty"`
			Device *bool `json:"device,omitempty"`
		}
		_ = json.Unmarshal(p.Payload, &body)
		st := plugin.SurfaceState{SessionID: surf.id, Ready: true}
		if body.Local != nil {
			v := *body.Local
			surf.stateMu.Lock()
			surf.touchFeedback = v
			surf.stateMu.Unlock()
			if !v && surf.media != nil {
				surf.media.SetTouch(devicemedia.TouchOverlay{Enabled: false})
			}
			s.persistSurfacePref(surf.managedID, func(d *androidruntime.MirrorPrefs) { d.TouchFeedback = v })
			st.TouchFeedback = boolPtr(v)
		}
		if body.Device != nil {
			cli, err := s.bridge()
			if err != nil {
				return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
			}
			dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
			if err := dev.SetTouches(ctx, *body.Device); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			v := *body.Device
			surf.stateMu.Lock()
			surf.showDeviceTouches = v
			surf.stateMu.Unlock()
			s.persistSurfacePref(surf.managedID, func(d *androidruntime.MirrorPrefs) { d.ShowDeviceTouches = v })
			st.ShowDeviceTouches = boolPtr(v)
		}
		s.notifyState(st)
		return map[string]bool{"ok": true}, nil
	case "reboot":
		cli, err := s.bridge()
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
		if err := dev.Reboot(ctx); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	case "record":
		res, err := s.toggleSurfaceRecord(surf)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return res, nil
	case "throttle":
		if s.throttle == nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: "network throttle unavailable"}
		}
		var body struct {
			Action    string   `json:"action"` // "status" | "set" | "off"
			Preset    string   `json:"preset"`
			DownKBps  int      `json:"downKBps"`
			UpKBps    int      `json:"upKBps"`
			LatencyMs int      `json:"latencyMs"`
			JitterMs  int      `json:"jitterMs"`
			DropPct   int      `json:"dropPct"`
			Offline   bool     `json:"offline"`
			Upstream  string   `json:"upstream"`
			Bypass    []string `json:"bypass"`
		}
		_ = json.Unmarshal(p.Payload, &body)
		switch strings.ToLower(strings.TrimSpace(body.Action)) {
		case "", "status":
			ts := s.throttle.Status(surf.serial)
			macProxies, _, _ := androiddevice.MacProxyCandidates(ctx)
			return map[string]any{
				"throttle":   ts,
				"macProxies": macProxies,
			}, nil
		case "off":
			cli, err := s.bridge()
			if err != nil {
				return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
			}
			if err := s.throttle.Stop(ctx, cli, surf.serial, false); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			ts := s.throttle.Status(surf.serial)
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, Throttle: surfaceThrottleFromStatus(ts)})
			return map[string]any{"ok": true, "throttle": ts}, nil
		case "set":
			cli, err := s.bridge()
			if err != nil {
				return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
			}
			ts, err := s.throttle.Apply(ctx, cli, surf.serial, surf.managedID, androidthrottle.Profile{
				Preset:    body.Preset,
				DownKBps:  body.DownKBps,
				UpKBps:    body.UpKBps,
				LatencyMs: body.LatencyMs,
				JitterMs:  body.JitterMs,
				DropPct:   body.DropPct,
				Offline:   body.Offline,
				Upstream:  body.Upstream,
				Bypass:    body.Bypass,
			}, false)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, Throttle: surfaceThrottleFromStatus(ts)})
			return map[string]any{"ok": true, "throttle": ts}, nil
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: "unknown throttle action"}
		}
	case "screenshot":
		surf.frameMu.RLock()
		img := surf.lastFrame
		surf.frameMu.RUnlock()
		if img == nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: "no frame captured yet"}
		}
		homeDir, _ := os.UserHomeDir()
		outDir := filepath.Join(homeDir, "Downloads", "Posse")
		_ = os.MkdirAll(outDir, 0o755)
		outPath := filepath.Join(outDir, fmt.Sprintf("Android-%s.png", time.Now().Format("20060102-150405")))
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return plugin.CaptureResult{
			SessionID: surf.id,
			Kind:      "screenshot",
			Path:      outPath,
			Width:     img.Bounds().Dx(),
			Height:    img.Bounds().Dy(),
		}, nil
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown action %q", p.ActionID)}
	}
}

func (s *androidPluginServer) persistSurfacePref(managedID string, mutate func(*androidruntime.MirrorPrefs)) {
	store := s.ensureStore()
	defs := store.Defaults()
	mutate(&defs)
	_ = store.SetDefaults(defs)
	s.mu.Lock()
	s.maxSize, s.fps, s.bitrate, s.audio = defs.MaxSize, defs.FPS, defs.BitrateMbps, defs.Audio
	s.mu.Unlock()
	if managedID != "" {
		if eff, hasOv := store.EffectivePrefs(managedID); hasOv {
			mutate(&eff)
			ov := androidruntime.DeviceOverride{
				QualityPreset:     &eff.QualityPreset,
				MaxSize:           &eff.MaxSize,
				FPS:               &eff.FPS,
				BitrateMbps:       &eff.BitrateMbps,
				Audio:             &eff.Audio,
				AudioVolume:       &eff.AudioVolume,
				ClipboardMode:     &eff.ClipboardMode,
				TouchFeedback:     &eff.TouchFeedback,
				ShowDeviceTouches: &eff.ShowDeviceTouches,
				AutoReconnectWiFi: &eff.AutoReconnectWiFi,
			}
			_ = store.SetDeviceOverride(managedID, ov)
		}
	}
}

func (s *androidPluginServer) getSurface(id string) *androidSurface {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.surfaces[id]
}

func destroySurface(surf *androidSurface) {
	if surf == nil {
		return
	}
	surf.closePacketTapAndGOP("mirror_closed")
	surf.stateMu.Lock()
	busyCancel := surf.busyCancel
	surf.busyCancel = nil
	surf.stateMu.Unlock()
	if busyCancel != nil {
		busyCancel()
	}
	if surf.media != nil {
		_ = surf.media.Close()
	}
	if surf.cancel != nil {
		surf.cancel()
	}
	if sess := surf.currentSession(); sess != nil {
		sess.Close()
	}
	if surf.dec != nil {
		surf.dec.Close()
	}
	if surf.ring != nil {
		_ = surf.ring.Close()
	}
	surf.frameMu.Lock()
	surf.lastFrame = nil
	surf.frameMu.Unlock()
}

func (s *androidPluginServer) notifyDeviceChanged(deviceID string) {
	if s.conn == nil {
		return
	}
	payload := map[string]string{"pluginId": plugin.OfficialAndroid}
	if deviceID != "" {
		payload["deviceId"] = deviceID
	}
	_ = s.conn.Notify("device.changed", payload)
}

// releaseDeviceResources 释放单台 Android 设备的投屏会话、解码器、SHM、录屏、弱网、UI 层级守护与快照缓存以回收内存。
func (s *androidPluginServer) releaseDeviceResources(ctx context.Context, serial string) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return
	}
	s.stopRecorderForDevice(serial, "device_disconnected")

	s.mu.Lock()
	var surfIDs []string
	for id, surf := range s.surfaces {
		if surf != nil && surf.serial == serial {
			surfIDs = append(surfIDs, id)
		}
	}
	hd := s.hds[serial]
	delete(s.hds, serial)
	delete(s.snaps, serial)
	s.mu.Unlock()

	for _, id := range surfIDs {
		s.closeSurface(id)
	}
	if hd != nil {
		_ = hd.Close()
	}
	if s.throttle != nil {
		if cli, err := s.bridge(); err == nil {
			tctx, tcancel := context.WithTimeout(ctx, 2*time.Second)
			_ = s.throttle.Stop(tctx, cli, serial, false)
			tcancel()
		}
	}
	debug.FreeOSMemory()
}

func (s *androidPluginServer) closeSurface(id string) {
	s.mu.Lock()
	surf, ok := s.surfaces[id]
	delete(s.surfaces, id)
	s.mu.Unlock()
	if !ok {
		return
	}
	s.conn.EndTransaction(guiRecordTxID(id))
	// 关闭投屏时自动停止由界面开启的弱网模拟，避免遗忘导致手机断网/变慢
	if s.throttle != nil && surf != nil {
		if cli, err := s.bridge(); err == nil {
			_ = s.throttle.Stop(context.Background(), cli, surf.serial, true)
		}
	}
	destroySurface(surf)
}

func (s *androidPluginServer) closeAllSurfaces() {
	s.mu.Lock()
	list := make([]*androidSurface, 0, len(s.surfaces))
	for id, surf := range s.surfaces {
		list = append(list, surf)
		delete(s.surfaces, id)
	}
	hds := make([]*androiddevice.HierarchyDaemon, 0, len(s.hds))
	for k, hd := range s.hds {
		hds = append(hds, hd)
		delete(s.hds, k)
	}
	s.mu.Unlock()
	for _, hd := range hds {
		if hd != nil {
			hd.Close()
		}
	}
	for _, surf := range list {
		if surf != nil {
			s.conn.EndTransaction(guiRecordTxID(surf.id))
		}
		if s.throttle != nil && surf != nil {
			if cli, err := s.bridge(); err == nil {
				_ = s.throttle.Stop(context.Background(), cli, surf.serial, true)
			}
		}
		destroySurface(surf)
	}
}

// wakeAndroidDevice 统一处理投屏唤醒与 CLI `key wake`，并在定制 ROM（如华为 HarmonyOS）忽略 KEYCODE_WAKEUP 时以电源键兜底。
func (s *androidPluginServer) wakeAndroidDevice(ctx context.Context, cli androidmirror.Client, serial string, surf *androidSurface) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sess := surf.currentSession(); sess != nil {
		if err := sess.WakeDisplay(); err != nil {
			return err
		}
	} else {
		if cli.ADBPath == "" {
			return errors.New("android bridge unavailable")
		}
		if _, err := cli.DeviceCommand(ctx, serial, "shell", "input", "keyevent", "224"); err != nil {
			return err
		}
	}
	if cli.ADBPath == "" {
		return nil
	}
	if err := sleepCtx(ctx, 150*time.Millisecond); err != nil {
		return err
	}
	dev := androiddevice.Device{Bridge: cli, Serial: serial}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	st, derr := dev.DisplayPower(pctx)
	cancel()
	if derr == nil && st == androiddevice.DisplayOff {
		if err := ctx.Err(); err != nil {
			return err
		}
		if sess := surf.currentSession(); sess != nil {
			_ = sess.Key(androidKeyPower)
			_ = sess.ResetVideo()
		} else {
			_, _ = cli.DeviceCommand(ctx, serial, "shell", "input", "keyevent", strconv.Itoa(androidKeyPower))
		}
	}
	return nil
}
