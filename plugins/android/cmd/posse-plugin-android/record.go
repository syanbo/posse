package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"

	"posse/internal/devicemedia"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidvideo"
)

const (
	maxGOPCacheBytes      = 12 << 20 // 单投屏窗口有界 GOP 缓存上限 12 MiB，关窗立即释放
	defaultRecordMaxDur   = 60 * time.Second
	hardRecordMaxDur      = 180 * time.Second
	firstIDRTimeout       = 5 * time.Second
	recorderQueueCap      = 4096
	recordingRetentionTTL = 24 * time.Hour
	maxRetainedRecordings = 20
	frameGridSize         = 16
)

type cachedVideoPacket struct {
	pkt        androidmirror.Packet
	hostRecvNs int64
}

type surfaceGOPCache struct {
	latestConfig []byte
	packets      []cachedVideoPacket
	bytes        int
	overflowed   bool
}

func (c *surfaceGOPCache) push(pkt androidmirror.Packet, hostRecvNs int64) {
	if len(pkt.Data) == 0 {
		// 会话头包表示编码器重置或分辨率变化，旧参数集与 GOP 全部作废。
		c.latestConfig = nil
		c.packets = nil
		c.bytes = 0
		c.overflowed = false
		return
	}
	if pkt.Config {
		c.latestConfig = pkt.Data
		// 有些设备把 SPS/PPS 和首帧 IDR 合并在同一包里。
		if !pkt.KeyFrame {
			return
		}
	}
	if pkt.KeyFrame {
		c.packets = []cachedVideoPacket{{pkt: pkt, hostRecvNs: hostRecvNs}}
		c.bytes = len(pkt.Data)
		c.overflowed = false
		return
	}
	if len(c.packets) == 0 || c.overflowed {
		return
	}
	if c.bytes+len(pkt.Data) > maxGOPCacheBytes {
		c.packets = nil
		c.bytes = 0
		c.overflowed = true
		return
	}
	c.packets = append(c.packets, cachedVideoPacket{pkt: pkt, hostRecvNs: hostRecvNs})
	c.bytes += len(pkt.Data)
}

func (c *surfaceGOPCache) snapshot() (cfg []byte, gop []cachedVideoPacket, ok bool) {
	if c.overflowed || len(c.packets) == 0 {
		return nil, nil, false
	}
	if len(c.latestConfig) == 0 {
		// 检查首包是否自含 SPS/PPS（同包合并场景）。
		_, sps, pps, isKey, err := androidvideo.SplitAnnexB(c.packets[0].pkt.Data)
		if err != nil || !isKey || len(sps) == 0 || len(pps) == 0 {
			return nil, nil, false
		}
	}
	out := make([]cachedVideoPacket, len(c.packets))
	copy(out, c.packets)
	return c.latestConfig, out, true
}

func (c *surfaceGOPCache) clear() int {
	freed := c.bytes + len(c.latestConfig)
	c.latestConfig = nil
	c.packets = nil
	c.bytes = 0
	c.overflowed = false
	return freed
}

type recordIndexEntry struct {
	Off        int64 `json:"off"`
	Len        int   `json:"len"`
	PTS        int64 `json:"pts"`
	Key        bool  `json:"key,omitempty"`
	Config     bool  `json:"config,omitempty"`
	HostRecvNs int64 `json:"hostRecvNs"`
	Seg        int   `json:"seg"`
	PreRoll    bool  `json:"preroll,omitempty"`
}

type recordMarker struct {
	Kind           string `json:"kind"`
	Detail         string `json:"detail,omitempty"`
	Via            string `json:"via"`
	StartNs        int64  `json:"startNs"`
	EndNs          int64  `json:"endNs"`
	HostRelMs      int64  `json:"hostRelMs"`
	HostEndRelMs   int64  `json:"hostEndRelMs"`
	PTSRelMsApprox *int64 `json:"ptsRelMsApprox,omitempty"`
}

type recordReceipt struct {
	ID             string   `json:"recordingId"`
	Serial         string   `json:"serial"`
	State          string   `json:"state"` // "recording" | "done" | "interrupted" | "error"
	Reason         string   `json:"reason,omitempty"`
	ReusedMirror   bool     `json:"reusedMirror"`
	UsedGOPCache   bool     `json:"usedGopCache,omitempty"`
	Encoder        string   `json:"encoder,omitempty"`
	Width          int      `json:"width,omitempty"`
	Height         int      `json:"height,omitempty"`
	MaxFPS         int      `json:"maxFps"`
	StartedAtNs    int64    `json:"startedAtNs"`
	StoppedAtNs    int64    `json:"stoppedAtNs,omitempty"`
	DurationMs     int64    `json:"durationMs,omitempty"`
	FrameCount     int      `json:"frameCount,omitempty"`
	Segments       int      `json:"segments,omitempty"`
	OutPath        string   `json:"path,omitempty"`
	VideoPaths     []string `json:"videoPaths,omitempty"`
	FileSize       int64    `json:"fileSize,omitempty"`
	FramesJSONPath string   `json:"framesJsonPath,omitempty"`
	Dir            string   `json:"dir"`
	Warnings       []string `json:"warnings,omitempty"`
	Error          string   `json:"error,omitempty"`
}

type frameTimelineEntry struct {
	Index      int     `json:"index"`
	Seg        int     `json:"seg"`
	PTSUs      int64   `json:"ptsUs"`
	PTSRelMs   int64   `json:"ptsRelMs"`
	MP4RelMs   int64   `json:"mp4RelMs"`
	DeltaMs    float64 `json:"deltaMs"`
	HostRecvNs int64   `json:"hostRecvNs"`
	HostRelMs  int64   `json:"hostRelMs"`
	Key        bool    `json:"key,omitempty"`
	PreRoll    bool    `json:"preroll,omitempty"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	DiffRatio  float64 `json:"diffRatio"`
	NearBlack  bool    `json:"nearBlack"`
}

type framesTimeline struct {
	RecordingID string               `json:"recordingId"`
	Serial      string               `json:"serial"`
	StartedAtNs int64                `json:"startedAtNs"`
	StoppedAtNs int64                `json:"stoppedAtNs"`
	Alignment   string               `json:"alignment"` // "approx"
	PTSOffsetUs *int64               `json:"ptsOffsetUs,omitempty"`
	TimeScale   int32                `json:"timeScale"`
	Markers     []recordMarker       `json:"markers,omitempty"`
	Frames      []frameTimelineEntry `json:"frames"`
	Warnings    []string             `json:"warnings,omitempty"`
}

type queuedRecPacket struct {
	pkt        androidmirror.Packet
	hostRecvNs int64
	preRoll    bool
}

type androidRecorder struct {
	id           string
	serial       string
	dir          string
	outPath      string
	reusedMirror bool
	usedGOPCache bool
	encoder      string
	maxFPS       int
	startedAtNs  int64

	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	sess      *androidmirror.Session // 仅无头模式持有
	surf      *androidSurface        // 仅复用投屏模式持有
	pktCh     chan queuedRecPacket
	firstIDR  chan struct{}
	firstOnce sync.Once
	done      chan struct{}
	timer     *time.Timer

	mu          sync.Mutex
	stopped     bool
	stopReason  string
	stoppedAtNs int64
	warnings    []string
	streamFile  *os.File
	indexFile   *os.File
	markerFile  *os.File
	streamOff   int64
	seg         int
	hasIDR      bool
	hasConfig   bool
	receipt     recordReceipt
	finalized   bool
	finalizeErr error
}

func newRecordingID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "rec_" + hex.EncodeToString(b[:])
}

func (s *androidPluginServer) recordingsRoot() string {
	if s.dataDir != "" {
		return filepath.Join(s.dataDir, "recordings")
	}
	return filepath.Join(os.TempDir(), "posse-android-recordings")
}

// initRecordings 在插件启动时扫描残留目录：把上次意外中断的录制标为 interrupted，并按 TTL 清理旧目录。
func (s *androidPluginServer) initRecordings() {
	root := s.recordingsRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type dirItem struct {
		path    string
		modTime time.Time
	}
	var finished []dirItem
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		dir := filepath.Join(root, ent.Name())
		recPath := filepath.Join(dir, "receipt.json")
		raw, err := os.ReadFile(recPath)
		if err != nil {
			if fi, serr := ent.Info(); serr == nil && time.Since(fi.ModTime()) > recordingRetentionTTL {
				_ = os.RemoveAll(dir)
			}
			continue
		}
		var rc recordReceipt
		if json.Unmarshal(raw, &rc) != nil {
			continue
		}
		if rc.State == "recording" {
			rc.State = "interrupted"
			rc.Reason = "plugin_restarted"
			if rc.StoppedAtNs == 0 {
				rc.StoppedAtNs = time.Now().UnixNano()
			}
			_ = writeReceiptFile(dir, rc)
		}
		if fi, serr := ent.Info(); serr == nil {
			finished = append(finished, dirItem{path: dir, modTime: fi.ModTime()})
		}
	}
	slices.SortFunc(finished, func(a, b dirItem) int {
		if a.modTime.After(b.modTime) {
			return -1
		}
		if a.modTime.Before(b.modTime) {
			return 1
		}
		return 0
	})
	now := time.Now()
	for i, it := range finished {
		if i >= maxRetainedRecordings || now.Sub(it.modTime) > recordingRetentionTTL {
			_ = os.RemoveAll(it.path)
		}
	}
}

func writeReceiptFile(dir string, rc recordReceipt) error {
	b, err := json.MarshalIndent(rc, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".receipt.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "receipt.json"))
}

func readReceiptFile(dir string) (recordReceipt, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		return recordReceipt{}, err
	}
	var rc recordReceipt
	if err := json.Unmarshal(raw, &rc); err != nil {
		return recordReceipt{}, err
	}
	if rc.Dir == "" {
		rc.Dir = dir
	}
	return rc, nil
}

func (s *androidPluginServer) startRecording(reqCtx context.Context, cli androidmirror.Client, serial, outPath string, maxDur time.Duration) (recordReceipt, error) {
	if maxDur <= 0 {
		maxDur = defaultRecordMaxDur
	}
	if maxDur < time.Second {
		maxDur = time.Second
	}
	if maxDur > hardRecordMaxDur {
		maxDur = hardRecordMaxDur
	}

	s.recMu.Lock()
	if existing := s.recorders[serial]; existing != nil {
		rc := existing.currentReceipt()
		s.recMu.Unlock()
		return rc, fmt.Errorf("recording %s is already active for %s (stop it first)", rc.ID, serial)
	}
	s.recMu.Unlock()

	id := newRecordingID()
	dir := filepath.Join(s.recordingsRoot(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return recordReceipt{}, err
	}
	if outPath == "" {
		outPath = filepath.Join(os.TempDir(), fmt.Sprintf("posse-android-%s.mp4", time.Now().Format("20060102-150405")))
	}
	streamFile, err := os.Create(filepath.Join(dir, "stream.h264"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return recordReceipt{}, err
	}
	indexFile, err := os.Create(filepath.Join(dir, "index.jsonl"))
	if err != nil {
		_ = streamFile.Close()
		_ = os.RemoveAll(dir)
		return recordReceipt{}, err
	}
	markerFile, err := os.Create(filepath.Join(dir, "markers.jsonl"))
	if err != nil {
		_ = streamFile.Close()
		_ = indexFile.Close()
		_ = os.RemoveAll(dir)
		return recordReceipt{}, err
	}

	// 录制会话的 ctx 必须独立于 cli.exec 请求（handler 返回后请求 ctx 即被取消）。
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	nowNs := time.Now().UnixNano()
	rec := &androidRecorder{
		id:          id,
		serial:      serial,
		dir:         dir,
		outPath:     outPath,
		startedAtNs: nowNs,
		lifeCtx:     lifeCtx,
		lifeCancel:  lifeCancel,
		pktCh:       make(chan queuedRecPacket, recorderQueueCap),
		firstIDR:    make(chan struct{}),
		done:        make(chan struct{}),
		streamFile:  streamFile,
		indexFile:   indexFile,
		markerFile:  markerFile,
	}

	cleanupOnFail := func() {
		lifeCancel()
		if rec.surf != nil {
			rec.surf.detachPacketTap(rec.id)
		}
		if rec.sess != nil {
			rec.sess.Close()
		}
		_ = streamFile.Close()
		_ = indexFile.Close()
		_ = markerFile.Close()
		_ = os.RemoveAll(dir)
	}

	surf := s.findSurfaceBySerial(serial)
	if surf != nil {
		rec.reusedMirror = true
		rec.surf = surf
		rec.encoder, _ = surf.videoStatus()
		s.mu.Lock()
		rec.maxFPS = s.fps
		s.mu.Unlock()
		if rec.maxFPS > 0 && rec.maxFPS < 60 {
			rec.warnings = append(rec.warnings, fmt.Sprintf("reused active mirror stream at %dfps; close mirror or raise quality preset for higher capture rate", rec.maxFPS))
		}
		hasGOP := surf.attachPacketTapWithSeed(rec.id, func(pkt androidmirror.Packet, hostRecvNs int64, preRoll bool) {
			rec.enqueuePacket(pkt, hostRecvNs, preRoll)
		}, func(reason string) {
			rec.triggerStop(reason)
		})
		if hasGOP {
			rec.usedGOPCache = true
		} else {
			if sess := surf.currentSession(); sess != nil {
				_ = sess.ResetVideo()
			}
		}
	} else {
		// 无头模式：临时拉起只读 scrcpy-server，max_fps=0 不人为限帧，硬编失败自动回退软编。
		rec.reusedMirror = false
		rec.maxFPS = 0
		s.mu.Lock()
		maxSize, bitrate := s.maxSize, s.bitrate
		s.mu.Unlock()
		recCli := cli
		recCli.Video = &androidmirror.VideoOptions{
			MaxSize: maxSize,
			MaxFPS:  0,
			BitRate: int(bitrate * 1_000_000),
		}
		stopOpen := context.AfterFunc(reqCtx, lifeCancel)
		encName := "hardware"
		sess, openErr := recCli.Open(lifeCtx, serial, false)
		if openErr != nil && reqCtx.Err() == nil {
			swCli := recCli
			swVideo := *recCli.Video
			swVideo.Encoder = softwareH264Encoder
			swCli.Video = &swVideo
			if swSess, swErr := swCli.Open(lifeCtx, serial, false); swErr == nil {
				sess = swSess
				openErr = nil
				encName = softwareH264Encoder
				rec.warnings = append(rec.warnings, "fell back to software H.264 encoder ("+softwareH264Encoder+")")
			}
		}
		stopOpen()
		if openErr != nil {
			cleanupOnFail()
			return recordReceipt{}, openErr
		}
		rec.sess = sess
		rec.encoder = encName
		go rec.pumpHeadless()
	}

	// 启动写日志主循环
	go rec.runWriterLoop(s)

	// 等待首帧 config + IDR（最长 5s），避免息屏时无限挂起
	waitTimer := time.NewTimer(firstIDRTimeout)
	select {
	case <-rec.firstIDR:
		waitTimer.Stop()
	case <-rec.done:
		waitTimer.Stop()
		cleanupOnFail()
		return recordReceipt{}, errors.New("recording stream ended before first keyframe arrived")
	case <-reqCtx.Done():
		waitTimer.Stop()
		rec.triggerStop("canceled")
		<-rec.done
		cleanupOnFail()
		return recordReceipt{}, reqCtx.Err()
	case <-waitTimer.C:
		rec.triggerStop("first_frame_timeout")
		<-rec.done
		cleanupOnFail()
		return recordReceipt{}, errors.New("no video frame received within 5s (device screen may be off; run `posse android unlock` first)")
	}

	rc := recordReceipt{
		ID:           rec.id,
		Serial:       rec.serial,
		State:        "recording",
		ReusedMirror: rec.reusedMirror,
		UsedGOPCache: rec.usedGOPCache,
		Encoder:      rec.encoder,
		MaxFPS:       rec.maxFPS,
		StartedAtNs:  rec.startedAtNs,
		OutPath:      rec.outPath,
		Dir:          rec.dir,
		Warnings:     slices.Clone(rec.warnings),
	}
	rec.mu.Lock()
	rec.receipt = rc
	rec.mu.Unlock()
	_ = writeReceiptFile(rec.dir, rc)

	s.recMu.Lock()
	if s.recorders[serial] != nil {
		s.recMu.Unlock()
		rec.triggerStop("conflict")
		<-rec.done
		cleanupOnFail()
		return recordReceipt{}, fmt.Errorf("another recording started concurrently for %s", serial)
	}
	s.recorders[serial] = rec
	s.recByID[rec.id] = rec
	s.recMu.Unlock()

	s.conn.BeginTransaction("cli-rec:"+rec.id, "recording")

	rec.timer = time.AfterFunc(maxDur, func() {
		_, _ = s.stopRecording(context.Background(), rec.id, "", "max_duration")
	})

	// 定时上报轻量心跳，顺带刷新宿主 lastUsedUnix
	go func() {
		tk := time.NewTicker(5 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-rec.done:
				return
			case <-tk.C:
				if s.conn != nil {
					_ = s.conn.Notify("record.state", map[string]any{
						"recordingId": rec.id,
						"serial":      rec.serial,
						"state":       "recording",
					})
				}
			}
		}
	}()

	return rc, nil
}

func (r *androidRecorder) enqueuePacket(pkt androidmirror.Packet, hostRecvNs int64, preRoll bool) {
	select {
	case r.pktCh <- queuedRecPacket{pkt: pkt, hostRecvNs: hostRecvNs, preRoll: preRoll}:
	default:
		// 队列满绝不静默丢包，立刻标 overflow 停录。
		r.triggerStop("overflow")
	}
}

func (r *androidRecorder) pumpHeadless() {
	for r.lifeCtx.Err() == nil {
		pkt, err := r.sess.Next()
		if err != nil {
			r.triggerStop("stream_eof")
			return
		}
		r.enqueuePacket(pkt, time.Now().UnixNano(), false)
	}
}

func (r *androidRecorder) triggerStop(reason string) {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	r.stopped = true
	if r.stopReason == "" {
		r.stopReason = reason
	}
	if r.stoppedAtNs == 0 {
		r.stoppedAtNs = time.Now().UnixNano()
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
	if r.surf != nil {
		r.surf.detachPacketTap(r.id)
	}
	r.lifeCancel()
	if r.sess != nil {
		r.sess.Close()
	}
}

func (r *androidRecorder) runWriterLoop(s *androidPluginServer) {
	defer close(r.done)
	defer func() {
		r.mu.Lock()
		if r.streamFile != nil {
			_ = r.streamFile.Close()
			r.streamFile = nil
		}
		if r.indexFile != nil {
			_ = r.indexFile.Close()
			r.indexFile = nil
		}
		if r.markerFile != nil {
			_ = r.markerFile.Close()
			r.markerFile = nil
		}
		r.mu.Unlock()
	}()

	writePacket := func(qp queuedRecPacket) bool {
		pkt := qp.pkt
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(pkt.Data) == 0 {
			// 会话头包（分辨率/旋转变化或重置）：已有 IDR 时推进分段号，不中断录制。
			if r.hasIDR {
				r.seg++
				r.hasIDR = false
				r.hasConfig = false
			}
			return true
		}
		avcc, sps, pps, isKey, err := androidvideo.SplitAnnexB(pkt.Data)
		if err != nil {
			return true
		}
		if len(sps) > 0 || len(pps) > 0 || pkt.Config {
			r.hasConfig = true
		}
		isIDR := isKey || pkt.KeyFrame
		// 丢弃本段首个 config+IDR 之前的孤立 P 帧，避免离线解码或 mux 开头花屏。
		if !r.hasIDR {
			if len(avcc) == 0 {
				// 独立 SPS/PPS 配置包需要写入日志供离线解码器/mux 消费。
			} else if isIDR && r.hasConfig {
				r.hasIDR = true
				r.firstOnce.Do(func() { close(r.firstIDR) })
			} else {
				return true
			}
		}

		n, werr := r.streamFile.Write(pkt.Data)
		if werr != nil {
			r.stopReason = "write_error"
			return false
		}
		ent := recordIndexEntry{
			Off:        r.streamOff,
			Len:        n,
			PTS:        pkt.PTS,
			Key:        isIDR && len(avcc) > 0,
			Config:     len(avcc) == 0 || pkt.Config,
			HostRecvNs: qp.hostRecvNs,
			Seg:        r.seg,
			PreRoll:    qp.preRoll,
		}
		r.streamOff += int64(n)
		line, _ := json.Marshal(ent)
		line = append(line, '\n')
		if _, err := r.indexFile.Write(line); err != nil {
			r.stopReason = "write_error"
			return false
		}
		return true
	}

	for {
		select {
		case qp := <-r.pktCh:
			if !writePacket(qp) {
				r.triggerStop("write_error")
				return
			}
		case <-r.lifeCtx.Done():
			// 排空停止前已入队的包，保证最后瞬态帧不丢失。
			for {
				select {
				case qp := <-r.pktCh:
					if !writePacket(qp) {
						return
					}
				default:
					// 若是因为外部流断开/溢出触发停止，异步落盘收尾并解除注册。
					r.mu.Lock()
					reason := r.stopReason
					r.mu.Unlock()
					if reason == "mirror_closed" || reason == "stream_eof" || reason == "overflow" {
						go func() {
							_, _ = s.stopRecording(context.Background(), r.id, "", reason)
						}()
					}
					return
				}
			}
		}
	}
}

func (r *androidRecorder) appendMarker(m recordMarker) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.markerFile == nil {
		return
	}
	m.HostRelMs = (m.StartNs - r.startedAtNs) / int64(time.Millisecond)
	m.HostEndRelMs = (m.EndNs - r.startedAtNs) / int64(time.Millisecond)
	line, _ := json.Marshal(m)
	line = append(line, '\n')
	_, _ = r.markerFile.Write(line)
}

func (r *androidRecorder) currentReceipt() recordReceipt {
	r.mu.Lock()
	defer r.mu.Unlock()
	rc := r.receipt
	if rc.State == "recording" {
		rc.DurationMs = (time.Now().UnixNano() - r.startedAtNs) / int64(time.Millisecond)
	}
	return rc
}

func (s *androidPluginServer) recordActionMarker(serial, kind, detail, via string, startNs, endNs int64) {
	if serial == "" {
		return
	}
	s.recMu.Lock()
	rec := s.recorders[serial]
	s.recMu.Unlock()
	if rec == nil {
		return
	}
	rec.appendMarker(recordMarker{
		Kind:    kind,
		Detail:  detail,
		Via:     via,
		StartNs: startNs,
		EndNs:   endNs,
	})
}

func (s *androidPluginServer) stopRecording(_ context.Context, recID, serial, reason string) (recordReceipt, error) {
	if reason == "" {
		reason = "stopped"
	}
	var rec *androidRecorder
	s.recMu.Lock()
	if recID != "" {
		rec = s.recByID[recID]
	} else if serial != "" {
		rec = s.recorders[serial]
	} else if len(s.recorders) == 1 {
		for _, r := range s.recorders {
			rec = r
		}
	}
	if rec != nil && s.recorders[rec.serial] == rec {
		delete(s.recorders, rec.serial)
	}
	s.recMu.Unlock()

	if rec == nil {
		// 支持查回已自动停录或上次重启中断的持久化回执。
		if recID != "" {
			return s.finalizeOrReadPersisted(recID)
		}
		return recordReceipt{}, errors.New("no active recording found (pass recordingId to retrieve an auto-stopped recording)")
	}

	rec.triggerStop(reason)
	<-rec.done
	s.conn.EndTransaction("cli-rec:" + rec.id)

	rec.mu.Lock()
	if rec.finalized {
		rc, err := rec.receipt, rec.finalizeErr
		rec.mu.Unlock()
		return rc, err
	}
	if rec.stopReason == "" {
		rec.stopReason = reason
	}
	if rec.stoppedAtNs == 0 {
		rec.stoppedAtNs = time.Now().UnixNano()
	}
	baseReceipt := rec.receipt
	baseReceipt.Reason = rec.stopReason
	baseReceipt.StoppedAtNs = rec.stoppedAtNs
	baseReceipt.Warnings = slices.Clone(rec.warnings)
	rec.mu.Unlock()

	finalRC, ferr := finalizeRecordingDir(rec.dir, baseReceipt)
	rec.mu.Lock()
	rec.receipt = finalRC
	rec.finalized = true
	rec.finalizeErr = ferr
	rec.mu.Unlock()
	return finalRC, ferr
}

func (s *androidPluginServer) finalizeOrReadPersisted(recID string) (recordReceipt, error) {
	if strings.ContainsAny(recID, "/\\..") {
		return recordReceipt{}, errors.New("invalid recordingId")
	}
	dir := filepath.Join(s.recordingsRoot(), recID)
	rc, err := readReceiptFile(dir)
	if err != nil {
		return recordReceipt{}, fmt.Errorf("recording %q not found", recID)
	}
	if rc.State == "done" {
		return rc, nil
	}
	if rc.State == "interrupted" || rc.State == "recording" {
		if rc.StoppedAtNs == 0 {
			rc.StoppedAtNs = time.Now().UnixNano()
		}
		return finalizeRecordingDir(dir, rc)
	}
	return rc, nil
}

func (s *androidPluginServer) recordingStatus(recID, serial string) ([]recordReceipt, error) {
	if recID != "" {
		s.recMu.Lock()
		rec := s.recByID[recID]
		s.recMu.Unlock()
		if rec != nil {
			return []recordReceipt{rec.currentReceipt()}, nil
		}
		rc, err := readReceiptFile(filepath.Join(s.recordingsRoot(), recID))
		if err != nil {
			return nil, fmt.Errorf("recording %q not found", recID)
		}
		return []recordReceipt{rc}, nil
	}
	s.recMu.Lock()
	var out []recordReceipt
	if serial != "" {
		if rec := s.recorders[serial]; rec != nil {
			out = append(out, rec.currentReceipt())
		}
	} else {
		for _, rec := range s.recorders {
			out = append(out, rec.currentReceipt())
		}
	}
	s.recMu.Unlock()
	return out, nil
}

func (s *androidPluginServer) stopRecorderForDevice(serial, reason string) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return
	}
	s.recMu.Lock()
	rec := s.recorders[serial]
	if rec != nil {
		delete(s.recorders, serial)
	}
	s.recMu.Unlock()
	if rec == nil {
		return
	}
	rec.triggerStop(reason)
	select {
	case <-rec.done:
	case <-time.After(800 * time.Millisecond):
	}
	if s.conn != nil {
		s.conn.EndTransaction("cli-rec:" + rec.id)
	}
	rc := rec.currentReceipt()
	rc.State = "interrupted"
	rc.Reason = reason
	rc.StoppedAtNs = time.Now().UnixNano()
	_ = writeReceiptFile(rec.dir, rc)
}

func (s *androidPluginServer) stopAllRecorders() {
	s.recMu.Lock()
	list := make([]*androidRecorder, 0, len(s.recorders))
	for k, rec := range s.recorders {
		list = append(list, rec)
		delete(s.recorders, k)
	}
	s.recMu.Unlock()
	for _, rec := range list {
		rec.triggerStop("plugin_shutdown")
		select {
		case <-rec.done:
		case <-time.After(800 * time.Millisecond):
		}
		s.conn.EndTransaction("cli-rec:" + rec.id)
		rc := rec.currentReceipt()
		rc.State = "interrupted"
		rc.Reason = "plugin_shutdown"
		rc.StoppedAtNs = time.Now().UnixNano()
		_ = writeReceiptFile(rec.dir, rc)
	}
}

func loadRecordIndex(dir string) ([]recordIndexEntry, error) {
	f, err := os.Open(filepath.Join(dir, "index.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []recordIndexEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ent recordIndexEntry
		if err := json.Unmarshal(line, &ent); err == nil {
			out = append(out, ent)
		}
	}
	return out, sc.Err()
}

func loadRecordMarkers(dir string) []recordMarker {
	f, err := os.Open(filepath.Join(dir, "markers.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []recordMarker
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m recordMarker
		if err := json.Unmarshal(line, &m); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func segmentOutPath(basePath string, segIdx int) string {
	if segIdx == 0 {
		return basePath
	}
	ext := filepath.Ext(basePath)
	if ext == "" {
		ext = ".mp4"
	}
	stem := strings.TrimSuffix(basePath, ext)
	return fmt.Sprintf("%s.seg%d%s", stem, segIdx+1, ext)
}

type muxSegment struct {
	sps        []byte
	pps        []byte
	basePTS    int64
	entries    []recordIndexEntry
	avccs      [][]byte
	isKeys     []bool
	relUs      []int64
	rawPackets [][]byte
}

// finalizeRecordingDir 离线读取 stream.h264 + index.jsonl，分段直通封装 MP4 并生成轻量的 frames.json。
func finalizeRecordingDir(dir string, rc recordReceipt) (recordReceipt, error) {
	entries, err := loadRecordIndex(dir)
	if err != nil {
		rc.State = "error"
		rc.Error = err.Error()
		_ = writeReceiptFile(dir, rc)
		return rc, err
	}
	streamBytes, err := os.ReadFile(filepath.Join(dir, "stream.h264"))
	if err != nil {
		rc.State = "error"
		rc.Error = err.Error()
		_ = writeReceiptFile(dir, rc)
		return rc, err
	}
	markers := loadRecordMarkers(dir)

	var segments []*muxSegment
	var cur *muxSegment
	var pendingSPS, pendingPPS []byte
	lastSegTag := -1
	warnSet := map[string]bool{}
	addWarn := func(w string) {
		if !warnSet[w] {
			warnSet[w] = true
			rc.Warnings = append(rc.Warnings, w)
		}
	}

	for _, ent := range entries {
		if ent.Off < 0 || ent.Len <= 0 || ent.Off+int64(ent.Len) > int64(len(streamBytes)) {
			continue
		}
		raw := streamBytes[ent.Off : ent.Off+int64(ent.Len)]
		if lastSegTag != -1 && ent.Seg != lastSegTag {
			cur = nil
			pendingSPS, pendingPPS = nil, nil
		}
		lastSegTag = ent.Seg

		avcc, sps, pps, isKey, perr := androidvideo.SplitAnnexB(raw)
		if perr != nil {
			continue
		}
		paramChanged := false
		if len(sps) > 0 && !bytes.Equal(pendingSPS, sps) {
			pendingSPS = sps
			paramChanged = true
		}
		if len(pps) > 0 && !bytes.Equal(pendingPPS, pps) {
			pendingPPS = pps
			paramChanged = true
		}
		if len(avcc) == 0 {
			continue
		}
		if paramChanged && cur != nil && (!bytes.Equal(cur.sps, pendingSPS) || !bytes.Equal(cur.pps, pendingPPS)) {
			cur = nil
		}
		if cur == nil {
			if !isKey || len(pendingSPS) == 0 || len(pendingPPS) == 0 {
				continue
			}
			cur = &muxSegment{
				sps:     bytes.Clone(pendingSPS),
				pps:     bytes.Clone(pendingPPS),
				basePTS: ent.PTS,
			}
			segments = append(segments, cur)
		} else {
			rel := ent.PTS - cur.basePTS
			prev := cur.relUs[len(cur.relUs)-1]
			if rel < prev {
				// PTS 倒退时按审查要求切分新段并打标，不污染单调时间轴。
				addWarn("non_monotonic_pts")
				if isKey && len(pendingSPS) > 0 && len(pendingPPS) > 0 {
					cur = &muxSegment{
						sps:     bytes.Clone(pendingSPS),
						pps:     bytes.Clone(pendingPPS),
						basePTS: ent.PTS,
					}
					segments = append(segments, cur)
				} else {
					cur = nil
					continue
				}
			}
		}

		rel := ent.PTS - cur.basePTS
		if len(cur.relUs) > 0 {
			if prev := cur.relUs[len(cur.relUs)-1]; rel <= prev {
				rel = prev + 1
			}
		}
		cur.entries = append(cur.entries, ent)
		cur.avccs = append(cur.avccs, avcc)
		cur.isKeys = append(cur.isKeys, isKey)
		cur.relUs = append(cur.relUs, rel)
		cur.rawPackets = append(cur.rawPackets, raw)
	}

	if len(segments) == 0 {
		err := errors.New("recording captured no decodable H.264 keyframes")
		rc.State = "error"
		rc.Error = err.Error()
		_ = writeReceiptFile(dir, rc)
		return rc, err
	}

	var videoPaths []string
	var totalSize int64
	var totalDurMs int64
	var allQuantized [][]int64

	for si, seg := range segments {
		n := len(seg.entries)
		samples := make([]devicemedia.H264Sample, n)
		for i := range n {
			var durUs int64 = 33333
			if i+1 < n {
				durUs = max(1, seg.relUs[i+1]-seg.relUs[i])
			} else if rc.StoppedAtNs > seg.entries[i].HostRecvNs {
				tailUs := (rc.StoppedAtNs - seg.entries[i].HostRecvNs) / 1000
				durUs = min(5_000_000, max(16667, tailUs))
			}
			samples[i] = devicemedia.H264Sample{
				AVCC:       seg.avccs[i],
				PTSUs:      seg.relUs[i],
				DurationUs: durUs,
				KeyFrame:   seg.isKeys[i],
			}
		}
		segPath := segmentOutPath(rc.OutPath, si)
		muxRes, merr := devicemedia.MuxH264MP4(segPath, seg.sps, seg.pps, samples)
		if merr != nil {
			rc.State = "error"
			rc.Error = fmt.Sprintf("mux segment %d: %v", si, merr)
			_ = writeReceiptFile(dir, rc)
			return rc, merr
		}
		if fi, serr := os.Stat(segPath); serr == nil {
			totalSize += fi.Size()
		}
		videoPaths = append(videoPaths, segPath)
		totalDurMs += muxRes.DurationMs
		allQuantized = append(allQuantized, muxRes.QuantizedPTS)
		if si == 0 {
			rc.Width = muxRes.Width
			rc.Height = muxRes.Height
		}
	}

	// 离线硬解统计帧时间线（仅算 16x16 降采样网格变化率与近黑标记，不落盘图片）。
	timeline := framesTimeline{
		RecordingID: rc.ID,
		Serial:      rc.Serial,
		StartedAtNs: rc.StartedAtNs,
		StoppedAtNs: rc.StoppedAtNs,
		Alignment:   "approx",
		TimeScale:   devicemedia.MP4TimeScale,
		Warnings:    slices.Clone(rc.Warnings),
	}

	dec, decErr := androidvideo.NewDecoder()
	if decErr != nil {
		addWarn("offline decoder unavailable: " + decErr.Error())
	} else {
		defer dec.Close()
	}

	frameIdx := 0
	var prevGrid []rgbSample
	var minOffsetUs int64
	hasOffset := false

	for si, seg := range segments {
		if dec != nil {
			dec.Reset()
			// 先喂 SPS/PPS 参数集给解码器
			cfgPkt := makeAnnexBConfig(seg.sps, seg.pps)
			_, _ = dec.Decode(cfgPkt)
		}
		qPTS := allQuantized[si]
		var prevPTSUs int64
		for i, ent := range seg.entries {
			frameIdx++
			var w, h = rc.Width, rc.Height
			var diffRatio float64
			var nearBlack bool
			if dec != nil {
				if img, err := dec.Decode(seg.rawPackets[i]); err == nil && img != nil {
					b := img.Bounds()
					w, h = b.Dx(), b.Dy()
					nearBlack = isNearBlackFrame(img)
					grid := sampleFrameGrid(img)
					if len(prevGrid) == 0 {
						diffRatio = 1.0
					} else {
						diffRatio = gridDiffRatio(prevGrid, grid)
					}
					prevGrid = grid
				}
			}
			var deltaMs float64
			if i > 0 {
				deltaMs = float64(seg.relUs[i]-prevPTSUs) / 1000.0
			}
			prevPTSUs = seg.relUs[i]
			mp4Ms := seg.relUs[i] / 1000
			if i < len(qPTS) {
				mp4Ms = qPTS[i]
			}
			if !ent.PreRoll && si == 0 {
				offUs := ent.HostRecvNs/1000 - ent.PTS
				if !hasOffset || offUs < minOffsetUs {
					minOffsetUs = offUs
					hasOffset = true
				}
			}
			timeline.Frames = append(timeline.Frames, frameTimelineEntry{
				Index:      frameIdx,
				Seg:        si,
				PTSUs:      ent.PTS,
				PTSRelMs:   seg.relUs[i] / 1000,
				MP4RelMs:   mp4Ms,
				DeltaMs:    deltaMs,
				HostRecvNs: ent.HostRecvNs,
				HostRelMs:  (ent.HostRecvNs - rc.StartedAtNs) / int64(time.Millisecond),
				Key:        seg.isKeys[i],
				PreRoll:    ent.PreRoll,
				Width:      w,
				Height:     h,
				DiffRatio:  diffRatio,
				NearBlack:  nearBlack,
			})
		}
	}

	// 用下包络偏移估计 marker 在段 0 PTS 轴上的近似位置（受限于编码+传输延迟，显式标 approx）。
	if hasOffset && len(segments) > 0 {
		off := minOffsetUs
		timeline.PTSOffsetUs = &off
		seg0Base := segments[0].basePTS
		for i := range markers {
			estPTSUs := markers[i].StartNs/1000 - minOffsetUs
			relMs := (estPTSUs - seg0Base) / 1000
			markers[i].PTSRelMsApprox = &relMs
		}
	}
	timeline.Markers = markers

	framesJSONPath := filepath.Join(dir, "frames.json")
	if fb, err := json.MarshalIndent(timeline, "", "  "); err == nil {
		_ = os.WriteFile(framesJSONPath, fb, 0o644)
	}

	rc.State = "done"
	rc.FrameCount = frameIdx
	rc.Segments = len(segments)
	rc.VideoPaths = videoPaths
	rc.OutPath = videoPaths[0]
	rc.FileSize = totalSize
	rc.DurationMs = totalDurMs
	rc.FramesJSONPath = framesJSONPath
	rc.Error = ""
	_ = writeReceiptFile(dir, rc)
	return rc, nil
}

func makeAnnexBConfig(sps, pps []byte) []byte {
	out := make([]byte, 0, len(sps)+len(pps)+8)
	out = append(out, 0, 0, 0, 1)
	out = append(out, sps...)
	out = append(out, 0, 0, 0, 1)
	out = append(out, pps...)
	return out
}

type rgbSample struct{ r, g, b uint8 }

func sampleFrameGrid(img *image.RGBA) []rgbSample {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	out := make([]rgbSample, 0, frameGridSize*frameGridSize)
	for gy := range frameGridSize {
		y := b.Min.Y + (gy*h)/frameGridSize
		for gx := range frameGridSize {
			x := b.Min.X + (gx*w)/frameGridSize
			off := img.PixOffset(x, y)
			out = append(out, rgbSample{img.Pix[off], img.Pix[off+1], img.Pix[off+2]})
		}
	}
	return out
}

func gridDiffRatio(a, b []rgbSample) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 1.0
	}
	changed := 0
	for i := range a {
		dr := int(a[i].r) - int(b[i].r)
		dg := int(a[i].g) - int(b[i].g)
		db := int(a[i].b) - int(b[i].b)
		if dr < 0 {
			dr = -dr
		}
		if dg < 0 {
			dg = -dg
		}
		if db < 0 {
			db = -db
		}
		if dr+dg+db > 24 {
			changed++
		}
	}
	return float64(changed) / float64(len(a))
}

type exportFramesOptions struct {
	FromMs         *int64
	ToMs           *int64
	OutDir         string
	OnlyChanged    bool
	DiffThreshold  float64
	Format         string // "jpg" | "png"
	Scale          float64
	MaxFrames      int
	IncludePreRoll bool
}

type exportedFrameItem struct {
	Index     int     `json:"index"`
	File      string  `json:"file"`
	Seg       int     `json:"seg"`
	PTSRelMs  int64   `json:"ptsRelMs"`
	HostRelMs int64   `json:"hostRelMs"`
	DeltaMs   float64 `json:"deltaMs"`
	DiffRatio float64 `json:"diffRatio"`
	NearBlack bool    `json:"nearBlack"`
	Width     int     `json:"width"`
	Height    int     `json:"height"`
}

type exportFramesResult struct {
	RecordingID string              `json:"recordingId"`
	OutDir      string              `json:"outDir"`
	Count       int                 `json:"count"`
	Truncated   bool                `json:"truncated,omitempty"`
	Frames      []exportedFrameItem `json:"frames"`
}

func (s *androidPluginServer) exportRecordingFrames(recID string, opts exportFramesOptions) (exportFramesResult, error) {
	if strings.ContainsAny(recID, "/\\..") || recID == "" {
		return exportFramesResult{}, errors.New("valid recordingId required")
	}
	dir := filepath.Join(s.recordingsRoot(), recID)
	rc, err := readReceiptFile(dir)
	if err != nil {
		return exportFramesResult{}, fmt.Errorf("recording %q not found", recID)
	}
	if rc.State == "recording" {
		return exportFramesResult{}, errors.New("recording is still active; stop it before exporting frames")
	}
	if rc.State == "interrupted" {
		rc, err = finalizeRecordingDir(dir, rc)
		if err != nil {
			return exportFramesResult{}, err
		}
	}

	tlRaw, err := os.ReadFile(filepath.Join(dir, "frames.json"))
	if err != nil {
		return exportFramesResult{}, fmt.Errorf("frames.json missing for %s: %w", recID, err)
	}
	var tl framesTimeline
	if err := json.Unmarshal(tlRaw, &tl); err != nil {
		return exportFramesResult{}, err
	}
	entries, err := loadRecordIndex(dir)
	if err != nil {
		return exportFramesResult{}, err
	}
	streamBytes, err := os.ReadFile(filepath.Join(dir, "stream.h264"))
	if err != nil {
		return exportFramesResult{}, err
	}

	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "jpg"
	}
	if format != "jpg" && format != "jpeg" && format != "png" {
		return exportFramesResult{}, fmt.Errorf("unsupported frame format %q (use jpg or png)", opts.Format)
	}
	if format == "jpeg" {
		format = "jpg"
	}
	scale := opts.Scale
	if scale <= 0 || scale > 1.0 {
		scale = 1.0
	}
	maxFrames := opts.MaxFrames
	if maxFrames <= 0 {
		maxFrames = 120
	}
	if maxFrames > 500 {
		maxFrames = 500
	}
	threshold := opts.DiffThreshold
	if threshold <= 0 {
		threshold = 0.005
	}
	outDir := opts.OutDir
	if outDir == "" {
		outDir = filepath.Join(dir, "frames")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return exportFramesResult{}, err
	}

	// 建立目标帧索引集合（按 frames.json 的 1-based index 筛选）
	wantIdx := map[int]frameTimelineEntry{}
	var selectedOrder []int
	truncated := false
	for _, f := range tl.Frames {
		if f.PreRoll && !opts.IncludePreRoll {
			continue
		}
		if opts.FromMs != nil && f.HostRelMs < *opts.FromMs {
			continue
		}
		if opts.ToMs != nil && f.HostRelMs > *opts.ToMs {
			continue
		}
		if opts.OnlyChanged && f.DiffRatio < threshold {
			continue
		}
		if len(selectedOrder) >= maxFrames {
			truncated = true
			break
		}
		wantIdx[f.Index] = f
		selectedOrder = append(selectedOrder, f.Index)
	}
	if len(selectedOrder) == 0 {
		return exportFramesResult{RecordingID: recID, OutDir: outDir, Count: 0}, nil
	}

	dec, err := androidvideo.NewDecoder()
	if err != nil {
		return exportFramesResult{}, err
	}
	defer dec.Close()

	// 按与 finalizeRecordingDir 一致的分段与过滤规则重放解码，确保 Index 1:1 对齐。
	var curSPS, curPPS []byte
	var segBasePTS, prevPTS int64
	inSeg := false
	lastSegTag := -1
	frameIdx := 0
	var exported []exportedFrameItem

	for _, ent := range entries {
		if ent.Off < 0 || ent.Len <= 0 || ent.Off+int64(ent.Len) > int64(len(streamBytes)) {
			continue
		}
		raw := streamBytes[ent.Off : ent.Off+int64(ent.Len)]
		if lastSegTag != -1 && ent.Seg != lastSegTag {
			inSeg = false
			curSPS, curPPS = nil, nil
			dec.Reset()
		}
		lastSegTag = ent.Seg
		avcc, sps, pps, isKey, perr := androidvideo.SplitAnnexB(raw)
		if perr != nil {
			continue
		}
		paramChanged := false
		if len(sps) > 0 && !bytes.Equal(curSPS, sps) {
			curSPS = sps
			paramChanged = true
		}
		if len(pps) > 0 && !bytes.Equal(curPPS, pps) {
			curPPS = pps
			paramChanged = true
		}
		if len(avcc) == 0 {
			continue
		}
		if paramChanged && inSeg {
			inSeg = false
			dec.Reset()
		}
		if !inSeg {
			if !isKey || len(curSPS) == 0 || len(curPPS) == 0 {
				continue
			}
			dec.Reset()
			_, _ = dec.Decode(makeAnnexBConfig(curSPS, curPPS))
			inSeg = true
			segBasePTS = ent.PTS
			prevPTS = -1
		} else if rel := ent.PTS - segBasePTS; rel < prevPTS {
			if isKey && len(curSPS) > 0 && len(curPPS) > 0 {
				dec.Reset()
				_, _ = dec.Decode(makeAnnexBConfig(curSPS, curPPS))
				segBasePTS = ent.PTS
				prevPTS = -1
			} else {
				inSeg = false
				continue
			}
		}
		rel := ent.PTS - segBasePTS
		if prevPTS >= 0 && rel <= prevPTS {
			rel = prevPTS + 1
		}
		prevPTS = rel
		frameIdx++

		img, derr := dec.Decode(raw)
		meta, need := wantIdx[frameIdx]
		if !need || derr != nil || img == nil {
			continue
		}
		outImg := scaleRGBA(img, scale)
		fileName := fmt.Sprintf("frame_%04d_%+dms.%s", meta.Index, meta.HostRelMs, format)
		filePath := filepath.Join(outDir, fileName)
		if err := writeFrameImage(filePath, outImg, format); err != nil {
			return exportFramesResult{}, err
		}
		b := outImg.Bounds()
		exported = append(exported, exportedFrameItem{
			Index:     meta.Index,
			File:      filePath,
			Seg:       meta.Seg,
			PTSRelMs:  meta.PTSRelMs,
			HostRelMs: meta.HostRelMs,
			DeltaMs:   meta.DeltaMs,
			DiffRatio: meta.DiffRatio,
			NearBlack: meta.NearBlack,
			Width:     b.Dx(),
			Height:    b.Dy(),
		})
		if len(exported) >= len(selectedOrder) {
			break
		}
	}

	return exportFramesResult{
		RecordingID: recID,
		OutDir:      outDir,
		Count:       len(exported),
		Truncated:   truncated,
		Frames:      exported,
	}, nil
}

func scaleRGBA(src *image.RGBA, scale float64) *image.RGBA {
	if scale >= 0.999 || src == nil {
		return src
	}
	b := src.Bounds()
	nw := max(1, int(float64(b.Dx())*scale))
	nh := max(1, int(float64(b.Dy())*scale))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

func writeFrameImage(path string, img image.Image, format string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if format == "png" {
		return png.Encode(f, img)
	}
	return jpeg.Encode(f, img, &jpeg.Options{Quality: 85})
}

func parseTimeOffsetMs(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty time offset")
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d.Milliseconds(), nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	return 0, fmt.Errorf("invalid time offset %q (use duration like 1.2s, 350ms, or milliseconds)", s)
}

// attachPacketTapWithSeed 在持有 tapMu 下先按序注入有界 GOP 缓存再挂载实时监听，保证零乱序。
func (surf *androidSurface) attachPacketTapWithSeed(id string, onPacket func(androidmirror.Packet, int64, bool), onEOF func(string)) (hasGOP bool) {
	surf.tapMu.Lock()
	defer surf.tapMu.Unlock()
	if cfgPkt, gopPkts, ok := surf.gopCache.snapshot(); ok {
		hasGOP = true
		if len(cfgPkt) > 0 {
			onPacket(androidmirror.Packet{Data: cfgPkt, Config: true}, gopPkts[0].hostRecvNs, true)
		}
		for _, gp := range gopPkts {
			onPacket(gp.pkt, gp.hostRecvNs, true)
		}
	}
	surf.tapID = id
	surf.packetTap = func(pkt androidmirror.Packet, hostRecvNs int64) {
		onPacket(pkt, hostRecvNs, false)
	}
	surf.tapEOF = onEOF
	return hasGOP
}

func (surf *androidSurface) detachPacketTap(id string) {
	surf.tapMu.Lock()
	if surf.tapID == id {
		surf.tapID = ""
		surf.packetTap = nil
		surf.tapEOF = nil
	}
	surf.tapMu.Unlock()
}

func (surf *androidSurface) dispatchPacket(pkt androidmirror.Packet, hostRecvNs int64) {
	surf.tapMu.Lock()
	surf.gopCache.push(pkt, hostRecvNs)
	tap := surf.packetTap
	surf.tapMu.Unlock()
	if tap != nil {
		tap(pkt, hostRecvNs)
	}
}

func (surf *androidSurface) closePacketTapAndGOP(reason string) {
	surf.tapMu.Lock()
	eof := surf.tapEOF
	surf.tapID = ""
	surf.packetTap = nil
	surf.tapEOF = nil
	freed := surf.gopCache.clear()
	surf.tapMu.Unlock()
	if eof != nil {
		eof(reason)
	}
	if freed >= 2<<20 {
		// 关窗释放大 GOP 缓存时主动把闲置堆页还给操作系统，保证 phys_footprint 及时回落。
		debug.FreeOSMemory()
	}
}

// 确保 io 包按需保留（便于后续扩展流式读写）。
var _ = io.EOF
