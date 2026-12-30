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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"

	"posse/internal/devicemedia"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

const (
	iosDefaultRecordMaxDur   = 60 * time.Second
	iosHardRecordMaxDur      = 180 * time.Second
	iosFirstFrameTimeout     = 5 * time.Second
	iosRecorderQueueCap      = 256
	iosRecordingRetentionTTL = 24 * time.Hour
	iosMaxRetainedRecordings = 20
	iosFrameGridSize         = 16
)

type iosQueuedFrame struct {
	img        *image.RGBA
	ptsUs      int64
	hostRecvNs int64
}

type iosRecordMarker struct {
	Kind           string `json:"kind"`
	Detail         string `json:"detail,omitempty"`
	Via            string `json:"via"`
	StartNs        int64  `json:"startNs"`
	EndNs          int64  `json:"endNs"`
	HostRelMs      int64  `json:"hostRelMs"`
	HostEndRelMs   int64  `json:"hostEndRelMs"`
	PTSRelMsApprox *int64 `json:"ptsRelMsApprox,omitempty"`
}

type iosRecordReceipt struct {
	ID             string   `json:"recordingId"`
	UDID           string   `json:"udid"`
	Kind           string   `json:"kind"` // "usb" | "simulator"
	State          string   `json:"state"`
	Reason         string   `json:"reason,omitempty"`
	ReusedMirror   bool     `json:"reusedMirror"`
	Encoder        string   `json:"encoder,omitempty"`
	Width          int      `json:"width,omitempty"`
	Height         int      `json:"height,omitempty"`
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

type iosFrameTimelineEntry struct {
	Index      int     `json:"index"`
	Seg        int     `json:"seg"`
	SegFrame   int     `json:"segFrame"` // 段内 1-based 帧号，用于 AVAssetReader 精确抽取
	PTSUs      int64   `json:"ptsUs"`
	PTSRelMs   int64   `json:"ptsRelMs"`
	MP4RelMs   int64   `json:"mp4RelMs"`
	DeltaMs    float64 `json:"deltaMs"`
	HostRecvNs int64   `json:"hostRecvNs"`
	HostRelMs  int64   `json:"hostRelMs"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	DiffRatio  float64 `json:"diffRatio"`
	NearBlack  bool    `json:"nearBlack"`
}

type iosFramesTimeline struct {
	RecordingID string                  `json:"recordingId"`
	UDID        string                  `json:"udid"`
	Kind        string                  `json:"kind"`
	StartedAtNs int64                   `json:"startedAtNs"`
	StoppedAtNs int64                   `json:"stoppedAtNs"`
	Alignment   string                  `json:"alignment"` // "approx"
	PTSOffsetUs *int64                  `json:"ptsOffsetUs,omitempty"`
	TimeScale   int32                   `json:"timeScale"`
	Markers     []iosRecordMarker       `json:"markers,omitempty"`
	Frames      []iosFrameTimelineEntry `json:"frames"`
	Warnings    []string                `json:"warnings,omitempty"`
}

type iosRecorder struct {
	id           string
	udid         string
	kind         string // "usb" | "simulator"
	dir          string
	outPath      string
	reusedMirror bool
	encoder      string
	startedAtNs  int64

	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	simSess    *iossim.Session           // 无头模拟器持有
	physCap    *iosdevice.CaptureSession // 无头 USB 真机持有
	surf       *iosSurface               // 复用投屏持有
	frameCh    chan iosQueuedFrame
	firstFrame chan struct{}
	firstOnce  sync.Once
	done       chan struct{}
	timer      *time.Timer

	mu          sync.Mutex
	stopped     bool
	stopReason  string
	stoppedAtNs int64
	warnings    []string
	markerFile  *os.File
	receipt     iosRecordReceipt
	finalized   bool
	finalizeErr error
}

func newIOSRecordingID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "rec_" + hex.EncodeToString(b[:])
}

func (s *iosPluginServer) recordingsRoot() string {
	if s.dataDir != "" {
		return filepath.Join(s.dataDir, "recordings")
	}
	return filepath.Join(os.TempDir(), "posse-ios-recordings")
}

func (s *iosPluginServer) initRecordings() {
	root := s.recordingsRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type dirItem struct {
		path    string
		modTime time.Time
	}
	var dirs []dirItem
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		dir := filepath.Join(root, ent.Name())
		rc, err := readIOSReceiptFile(dir)
		if err != nil {
			if fi, serr := ent.Info(); serr == nil && time.Since(fi.ModTime()) > iosRecordingRetentionTTL {
				_ = os.RemoveAll(dir)
			}
			continue
		}
		if rc.State == "recording" {
			rc.State = "interrupted"
			rc.Reason = "plugin_restarted"
			if rc.StoppedAtNs == 0 {
				rc.StoppedAtNs = time.Now().UnixNano()
			}
			_ = writeIOSReceiptFile(dir, rc)
		}
		if fi, serr := ent.Info(); serr == nil {
			dirs = append(dirs, dirItem{path: dir, modTime: fi.ModTime()})
		}
	}
	slices.SortFunc(dirs, func(a, b dirItem) int {
		if a.modTime.After(b.modTime) {
			return -1
		}
		if a.modTime.Before(b.modTime) {
			return 1
		}
		return 0
	})
	now := time.Now()
	for i, d := range dirs {
		if i >= iosMaxRetainedRecordings || now.Sub(d.modTime) > iosRecordingRetentionTTL {
			_ = os.RemoveAll(d.path)
		}
	}
}

func writeIOSReceiptFile(dir string, rc iosRecordReceipt) error {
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

func readIOSReceiptFile(dir string) (iosRecordReceipt, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		return iosRecordReceipt{}, err
	}
	var rc iosRecordReceipt
	if err := json.Unmarshal(raw, &rc); err != nil {
		return iosRecordReceipt{}, err
	}
	if rc.Dir == "" {
		rc.Dir = dir
	}
	return rc, nil
}

func iosSegmentOutPath(basePath string, segIdx int) string {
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

func (s *iosPluginServer) startRecording(reqCtx context.Context, dev resolvedIOSDevice, tc iossim.Toolchain, tcErr error, outPath string, maxDur time.Duration) (iosRecordReceipt, error) {
	if maxDur <= 0 {
		maxDur = iosDefaultRecordMaxDur
	}
	if maxDur < time.Second {
		maxDur = time.Second
	}
	if maxDur > iosHardRecordMaxDur {
		maxDur = iosHardRecordMaxDur
	}

	normUDID := iosdevice.NormalizeUDID(dev.UDID)
	s.recMu.Lock()
	if existing := s.recorders[normUDID]; existing != nil {
		rc := existing.currentReceipt()
		s.recMu.Unlock()
		return rc, fmt.Errorf("recording %s is already active for %s (stop it first)", rc.ID, dev.UDID)
	}
	s.recMu.Unlock()

	id := newIOSRecordingID()
	dir := filepath.Join(s.recordingsRoot(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return iosRecordReceipt{}, err
	}
	if outPath == "" {
		outPath = filepath.Join(os.TempDir(), fmt.Sprintf("posse-ios-%s.mp4", time.Now().Format("20060102-150405")))
	}
	markerFile, err := os.Create(filepath.Join(dir, "markers.jsonl"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return iosRecordReceipt{}, err
	}

	// 录制会话独立于 cli.exec 请求 ctx，避免命令返回后采集被取消。
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	nowNs := time.Now().UnixNano()
	kind := "simulator"
	if dev.Physical {
		kind = "usb"
	}
	rec := &iosRecorder{
		id:          id,
		udid:        dev.UDID,
		kind:        kind,
		dir:         dir,
		outPath:     outPath,
		startedAtNs: nowNs,
		lifeCtx:     lifeCtx,
		lifeCancel:  lifeCancel,
		frameCh:     make(chan iosQueuedFrame, iosRecorderQueueCap),
		firstFrame:  make(chan struct{}),
		done:        make(chan struct{}),
		markerFile:  markerFile,
	}

	cleanupOnFail := func() {
		lifeCancel()
		if rec.surf != nil {
			rec.surf.detachFrameTap(rec.id)
		}
		if rec.physCap != nil {
			_ = rec.physCap.Close()
		}
		if rec.simSess != nil {
			_ = rec.simSess.Close()
		}
		_ = markerFile.Close()
		_ = os.RemoveAll(dir)
	}

	surf := s.findSurfaceByUDID(dev.UDID)
	if surf != nil {
		rec.reusedMirror = true
		rec.surf = surf
		rec.encoder = surf.encoderName
		surf.attachFrameTapWithSeed(rec.id, func(img *image.RGBA, ptsUs, hostRecvNs int64) {
			rec.enqueueFrame(img, ptsUs, hostRecvNs)
		}, func(reason string) {
			rec.triggerStop(reason)
		})
	} else if dev.Physical {
		rec.reusedMirror = false
		rec.encoder = "CoreMediaIO"
		stopOpen := context.AfterFunc(reqCtx, lifeCancel)
		capSess, openErr := iosdevice.OpenCapture(lifeCtx, iosdevice.CaptureOptions{
			UDID:         dev.PhysDev.UDID,
			DeviceName:   dev.PhysDev.Name,
			MaxLongSide:  1280,
			DisableAudio: true,
			OnFrame: func(img *image.RGBA, ptsUs int64) {
				rec.enqueueFrame(img, ptsUs, time.Now().UnixNano())
			},
		})
		stopOpen()
		if openErr != nil {
			cleanupOnFail()
			return iosRecordReceipt{}, openErr
		}
		rec.physCap = capSess
	} else {
		if tcErr != nil {
			cleanupOnFail()
			return iosRecordReceipt{}, tcErr
		}
		rec.reusedMirror = false
		rec.encoder = "IOSurface"
		stopOpen := context.AfterFunc(reqCtx, lifeCancel)
		simSess, openErr := iossim.OpenSession(lifeCtx, tc, dev.UDID, iossim.SessionOptions{
			MaxLongSide: 1280,
			OnFrame: func(img *image.RGBA, _ iossim.DisplayInfo) {
				now := time.Now().UnixNano()
				rec.enqueueFrame(img, now/1000, now)
			},
		})
		stopOpen()
		if openErr != nil {
			cleanupOnFail()
			return iosRecordReceipt{}, openErr
		}
		rec.simSess = simSess
	}

	go rec.runWriterLoop(s)

	waitTimer := time.NewTimer(iosFirstFrameTimeout)
	select {
	case <-rec.firstFrame:
		waitTimer.Stop()
	case <-rec.done:
		waitTimer.Stop()
		cleanupOnFail()
		return iosRecordReceipt{}, errors.New("iOS recording stream ended before first frame arrived")
	case <-reqCtx.Done():
		waitTimer.Stop()
		rec.triggerStop("canceled")
		<-rec.done
		cleanupOnFail()
		return iosRecordReceipt{}, reqCtx.Err()
	case <-waitTimer.C:
		rec.triggerStop("first_frame_timeout")
		<-rec.done
		cleanupOnFail()
		return iosRecordReceipt{}, errors.New("no video frame received from iOS device within 5s (unlock device screen or check USB trust)")
	}

	rc := iosRecordReceipt{
		ID:           rec.id,
		UDID:         rec.udid,
		Kind:         rec.kind,
		State:        "recording",
		ReusedMirror: rec.reusedMirror,
		Encoder:      rec.encoder,
		StartedAtNs:  rec.startedAtNs,
		OutPath:      rec.outPath,
		Dir:          rec.dir,
		Warnings:     slices.Clone(rec.warnings),
	}
	rec.mu.Lock()
	rec.receipt = rc
	rec.mu.Unlock()
	_ = writeIOSReceiptFile(rec.dir, rc)

	s.recMu.Lock()
	if s.recorders[normUDID] != nil {
		s.recMu.Unlock()
		rec.triggerStop("conflict")
		<-rec.done
		cleanupOnFail()
		return iosRecordReceipt{}, fmt.Errorf("another recording started concurrently for %s", dev.UDID)
	}
	s.recorders[normUDID] = rec
	s.recByID[rec.id] = rec
	s.recMu.Unlock()

	s.conn.BeginTransaction("cli-rec:"+rec.id, "recording")

	rec.timer = time.AfterFunc(maxDur, func() {
		_, _ = s.stopRecording(context.Background(), rec.id, "", "max_duration")
	})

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
						"udid":        rec.udid,
						"state":       "recording",
					})
				}
			}
		}
	}()

	return rc, nil
}

func (r *iosRecorder) enqueueFrame(img *image.RGBA, ptsUs, hostRecvNs int64) {
	if img == nil {
		return
	}
	select {
	case r.frameCh <- iosQueuedFrame{img: img, ptsUs: ptsUs, hostRecvNs: hostRecvNs}:
	default:
		r.triggerStop("overflow")
	}
}

func (r *iosRecorder) triggerStop(reason string) {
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
		r.surf.detachFrameTap(r.id)
	}
	r.lifeCancel()
	if r.physCap != nil {
		_ = r.physCap.Close()
	}
	if r.simSess != nil {
		_ = r.simSess.Close()
	}
}

func (r *iosRecorder) runWriterLoop(s *iosPluginServer) {
	defer close(r.done)

	var (
		writer         *devicemedia.LosslessMP4Writer
		segIdx         = -1
		segSize        image.Point
		segBasePTS     int64
		segPrevRelUs   int64
		segFrameNum    int
		segLastRecvNs  int64
		frameIdx       int
		prevGrid       []iosRGBSample
		videoPaths     []string
		totalSize      int64
		totalDurMs     int64
		firstW, firstH int
		minOffsetUs    int64
		hasOffset      bool
		timelineFrames []iosFrameTimelineEntry
		writeErr       error
	)

	finishCurrentSegment := func(stopNs int64) error {
		if writer == nil {
			return nil
		}
		var tailUs int64 = 33333
		if stopNs > segLastRecvNs && segLastRecvNs > 0 {
			tailUs = min(5_000_000, max(16667, (stopNs-segLastRecvNs)/1000))
		}
		res, err := writer.Finish(segPrevRelUs + tailUs)
		writer = nil
		if err != nil {
			return err
		}
		segPath := iosSegmentOutPath(r.outPath, segIdx)
		if fi, serr := os.Stat(segPath); serr == nil {
			totalSize += fi.Size()
		}
		videoPaths = append(videoPaths, segPath)
		totalDurMs += res.DurationMs
		if segIdx == 0 {
			firstW, firstH = res.Width, res.Height
		}
		return nil
	}

	processFrame := func(qf iosQueuedFrame) bool {
		if qf.img == nil {
			return true
		}
		sz := qf.img.Bounds().Size()
		if sz.X <= 0 || sz.Y <= 0 {
			return true
		}
		if writer != nil && sz != segSize {
			// 横竖屏或分辨率变化时自动收尾当前段并切新段。
			if err := finishCurrentSegment(qf.hostRecvNs); err != nil {
				writeErr = err
				return false
			}
		}
		if writer == nil {
			segIdx++
			segPath := iosSegmentOutPath(r.outPath, segIdx)
			w, err := devicemedia.OpenLosslessMP4(segPath, sz)
			if err != nil {
				writeErr = err
				return false
			}
			writer = w
			segSize = sz
			segBasePTS = qf.ptsUs
			segPrevRelUs = -1
			segFrameNum = 0
		}

		relUs := qf.ptsUs - segBasePTS
		if segPrevRelUs >= 0 && relUs <= segPrevRelUs {
			relUs = segPrevRelUs + 1
		}
		var deltaMs float64
		if segPrevRelUs >= 0 {
			deltaMs = float64(relUs-segPrevRelUs) / 1000.0
		}
		mp4Ms, err := writer.AppendRGBA(qf.img, relUs)
		if err != nil {
			writeErr = err
			return false
		}
		segPrevRelUs = relUs
		segLastRecvNs = qf.hostRecvNs
		segFrameNum++
		frameIdx++
		r.firstOnce.Do(func() { close(r.firstFrame) })

		grid := sampleIOSFrameGrid(qf.img)
		diff := 1.0
		if len(prevGrid) > 0 {
			diff = iosGridDiffRatio(prevGrid, grid)
		}
		prevGrid = grid
		nearBlack := isIOSNearBlackFrame(qf.img)

		if segIdx == 0 {
			offUs := qf.hostRecvNs/1000 - qf.ptsUs
			if !hasOffset || offUs < minOffsetUs {
				minOffsetUs = offUs
				hasOffset = true
			}
		}

		timelineFrames = append(timelineFrames, iosFrameTimelineEntry{
			Index:      frameIdx,
			Seg:        segIdx,
			SegFrame:   segFrameNum,
			PTSUs:      qf.ptsUs,
			PTSRelMs:   relUs / 1000,
			MP4RelMs:   mp4Ms,
			DeltaMs:    deltaMs,
			HostRecvNs: qf.hostRecvNs,
			HostRelMs:  (qf.hostRecvNs - r.startedAtNs) / int64(time.Millisecond),
			Width:      sz.X,
			Height:     sz.Y,
			DiffRatio:  diff,
			NearBlack:  nearBlack,
		})
		return true
	}

loop:
	for {
		select {
		case qf := <-r.frameCh:
			if !processFrame(qf) {
				r.triggerStop("write_error")
				break loop
			}
		case <-r.lifeCtx.Done():
			for {
				select {
				case qf := <-r.frameCh:
					if !processFrame(qf) {
						break loop
					}
				default:
					break loop
				}
			}
		}
	}

	r.mu.Lock()
	if r.markerFile != nil {
		_ = r.markerFile.Close()
		r.markerFile = nil
	}
	stopNs := r.stoppedAtNs
	if stopNs == 0 {
		stopNs = time.Now().UnixNano()
		r.stoppedAtNs = stopNs
	}
	reason := r.stopReason
	if reason == "" {
		reason = "stopped"
	}
	rc := r.receipt
	rc.Reason = reason
	rc.StoppedAtNs = stopNs
	rc.Warnings = slices.Clone(r.warnings)
	r.mu.Unlock()

	if writeErr == nil && writer != nil {
		writeErr = finishCurrentSegment(stopNs)
	} else if writer != nil {
		writer.Cancel()
		writer = nil
	}

	if writeErr != nil {
		rc.State = "error"
		rc.Error = writeErr.Error()
		_ = writeIOSReceiptFile(r.dir, rc)
		r.mu.Lock()
		r.receipt = rc
		r.finalized = true
		r.finalizeErr = writeErr
		r.mu.Unlock()
	} else if frameIdx > 0 {
		markers := loadIOSRecordMarkers(r.dir)
		tl := iosFramesTimeline{
			RecordingID: r.id,
			UDID:        r.udid,
			Kind:        r.kind,
			StartedAtNs: r.startedAtNs,
			StoppedAtNs: stopNs,
			Alignment:   "approx",
			TimeScale:   devicemedia.MP4TimeScale,
			Frames:      timelineFrames,
			Warnings:    slices.Clone(rc.Warnings),
		}
		if hasOffset && len(timelineFrames) > 0 {
			off := minOffsetUs
			tl.PTSOffsetUs = &off
			seg0Base := timelineFrames[0].PTSUs
			for i := range markers {
				est := markers[i].StartNs/1000 - minOffsetUs
				relMs := (est - seg0Base) / 1000
				markers[i].PTSRelMsApprox = &relMs
			}
		}
		tl.Markers = markers
		framesJSONPath := filepath.Join(r.dir, "frames.json")
		if fb, err := json.MarshalIndent(tl, "", "  "); err == nil {
			_ = os.WriteFile(framesJSONPath, fb, 0o644)
		}

		rc.State = "done"
		rc.Width = firstW
		rc.Height = firstH
		rc.FrameCount = frameIdx
		rc.Segments = len(videoPaths)
		rc.VideoPaths = videoPaths
		rc.OutPath = videoPaths[0]
		rc.FileSize = totalSize
		rc.DurationMs = totalDurMs
		rc.FramesJSONPath = framesJSONPath
		rc.Error = ""
		_ = writeIOSReceiptFile(r.dir, rc)
		r.mu.Lock()
		r.receipt = rc
		r.finalized = true
		r.finalizeErr = nil
		r.mu.Unlock()
	}

	// 自动停止原因（关窗/溢出/断流）主动解除注册与事务
	normUDID := iosdevice.NormalizeUDID(r.udid)
	s.recMu.Lock()
	if s.recorders[normUDID] == r {
		delete(s.recorders, normUDID)
	}
	s.recMu.Unlock()
	s.conn.EndTransaction("cli-rec:" + r.id)
}

func (r *iosRecorder) appendMarker(m iosRecordMarker) {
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

func (r *iosRecorder) currentReceipt() iosRecordReceipt {
	r.mu.Lock()
	defer r.mu.Unlock()
	rc := r.receipt
	if rc.State == "recording" {
		rc.DurationMs = (time.Now().UnixNano() - r.startedAtNs) / int64(time.Millisecond)
	}
	return rc
}

func (s *iosPluginServer) recordActionMarker(udid, kind, detail, via string, startNs, endNs int64) {
	if udid == "" {
		return
	}
	norm := iosdevice.NormalizeUDID(udid)
	s.recMu.Lock()
	rec := s.recorders[norm]
	s.recMu.Unlock()
	if rec == nil {
		return
	}
	rec.appendMarker(iosRecordMarker{
		Kind:    kind,
		Detail:  detail,
		Via:     via,
		StartNs: startNs,
		EndNs:   endNs,
	})
}

func (s *iosPluginServer) stopRecording(_ context.Context, recID, udid, reason string) (iosRecordReceipt, error) {
	if reason == "" {
		reason = "stopped"
	}
	var rec *iosRecorder
	s.recMu.Lock()
	if recID != "" {
		rec = s.recByID[recID]
	} else if udid != "" {
		rec = s.recorders[iosdevice.NormalizeUDID(udid)]
	} else if len(s.recorders) == 1 {
		for _, r := range s.recorders {
			rec = r
		}
	}
	if rec != nil {
		norm := iosdevice.NormalizeUDID(rec.udid)
		if s.recorders[norm] == rec {
			delete(s.recorders, norm)
		}
	}
	s.recMu.Unlock()

	if rec == nil {
		if recID != "" {
			if strings.ContainsAny(recID, "/\\..") {
				return iosRecordReceipt{}, errors.New("invalid recordingId")
			}
			rc, err := readIOSReceiptFile(filepath.Join(s.recordingsRoot(), recID))
			if err != nil {
				return iosRecordReceipt{}, fmt.Errorf("recording %q not found", recID)
			}
			return rc, nil
		}
		return iosRecordReceipt{}, errors.New("no active iOS recording found (pass recordingId to retrieve an auto-stopped recording)")
	}

	rec.triggerStop(reason)
	<-rec.done
	s.conn.EndTransaction("cli-rec:" + rec.id)

	rec.mu.Lock()
	rc, err := rec.receipt, rec.finalizeErr
	rec.mu.Unlock()
	return rc, err
}

func (s *iosPluginServer) recordingStatus(recID, udid string) ([]iosRecordReceipt, error) {
	if recID != "" {
		s.recMu.Lock()
		rec := s.recByID[recID]
		s.recMu.Unlock()
		if rec != nil {
			return []iosRecordReceipt{rec.currentReceipt()}, nil
		}
		if strings.ContainsAny(recID, "/\\..") {
			return nil, errors.New("invalid recordingId")
		}
		rc, err := readIOSReceiptFile(filepath.Join(s.recordingsRoot(), recID))
		if err != nil {
			return nil, fmt.Errorf("recording %q not found", recID)
		}
		return []iosRecordReceipt{rc}, nil
	}
	s.recMu.Lock()
	var out []iosRecordReceipt
	if udid != "" {
		if rec := s.recorders[iosdevice.NormalizeUDID(udid)]; rec != nil {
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

func (s *iosPluginServer) stopRecorderForDevice(udid, reason string) {
	norm := iosdevice.NormalizeUDID(udid)
	if norm == "" {
		return
	}
	s.recMu.Lock()
	rec := s.recorders[norm]
	if rec != nil {
		delete(s.recorders, norm)
	}
	s.recMu.Unlock()
	if rec == nil {
		return
	}
	rec.triggerStop(reason)
	select {
	case <-rec.done:
	case <-time.After(1200 * time.Millisecond):
	}
	if s.conn != nil {
		s.conn.EndTransaction("cli-rec:" + rec.id)
	}
}

func (s *iosPluginServer) stopAllRecorders() {
	s.recMu.Lock()
	list := make([]*iosRecorder, 0, len(s.recorders))
	for k, rec := range s.recorders {
		list = append(list, rec)
		delete(s.recorders, k)
	}
	s.recMu.Unlock()
	for _, rec := range list {
		rec.triggerStop("plugin_shutdown")
		select {
		case <-rec.done:
		case <-time.After(1200 * time.Millisecond):
		}
		s.conn.EndTransaction("cli-rec:" + rec.id)
	}
}

func loadIOSRecordMarkers(dir string) []iosRecordMarker {
	f, err := os.Open(filepath.Join(dir, "markers.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []iosRecordMarker
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m iosRecordMarker
		if json.Unmarshal(line, &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

type iosExportFramesOptions struct {
	FromMs        *int64
	ToMs          *int64
	OutDir        string
	OnlyChanged   bool
	DiffThreshold float64
	Format        string
	Scale         float64
	MaxFrames     int
}

type iosExportedFrameItem struct {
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

type iosExportFramesResult struct {
	RecordingID string                 `json:"recordingId"`
	OutDir      string                 `json:"outDir"`
	Count       int                    `json:"count"`
	Truncated   bool                   `json:"truncated,omitempty"`
	Frames      []iosExportedFrameItem `json:"frames"`
}

func (s *iosPluginServer) exportRecordingFrames(recID string, opts iosExportFramesOptions) (iosExportFramesResult, error) {
	if strings.ContainsAny(recID, "/\\..") || recID == "" {
		return iosExportFramesResult{}, errors.New("valid recordingId required")
	}
	dir := filepath.Join(s.recordingsRoot(), recID)
	rc, err := readIOSReceiptFile(dir)
	if err != nil {
		return iosExportFramesResult{}, fmt.Errorf("recording %q not found", recID)
	}
	if rc.State == "recording" {
		return iosExportFramesResult{}, errors.New("recording is still active; stop it before exporting frames")
	}
	tlRaw, err := os.ReadFile(filepath.Join(dir, "frames.json"))
	if err != nil {
		return iosExportFramesResult{}, fmt.Errorf("frames.json missing for %s: %w", recID, err)
	}
	var tl iosFramesTimeline
	if err := json.Unmarshal(tlRaw, &tl); err != nil {
		return iosExportFramesResult{}, err
	}

	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "jpg"
	}
	if format == "jpeg" {
		format = "jpg"
	}
	if format != "jpg" && format != "png" {
		return iosExportFramesResult{}, fmt.Errorf("unsupported frame format %q (use jpg or png)", opts.Format)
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
		return iosExportFramesResult{}, err
	}

	bySeg := map[int]map[int]iosFrameTimelineEntry{}
	var segOrder []int
	totalSelected := 0
	truncated := false
	for _, f := range tl.Frames {
		if opts.FromMs != nil && f.HostRelMs < *opts.FromMs {
			continue
		}
		if opts.ToMs != nil && f.HostRelMs > *opts.ToMs {
			continue
		}
		if opts.OnlyChanged && f.DiffRatio < threshold {
			continue
		}
		if totalSelected >= maxFrames {
			truncated = true
			break
		}
		if _, ok := bySeg[f.Seg]; !ok {
			bySeg[f.Seg] = map[int]iosFrameTimelineEntry{}
			segOrder = append(segOrder, f.Seg)
		}
		bySeg[f.Seg][f.SegFrame] = f
		totalSelected++
	}
	if totalSelected == 0 {
		return iosExportFramesResult{RecordingID: recID, OutDir: outDir, Count: 0}, nil
	}

	var exported []iosExportedFrameItem
	for _, seg := range segOrder {
		if seg < 0 || seg >= len(rc.VideoPaths) {
			continue
		}
		wantMap := map[int]bool{}
		for sf := range bySeg[seg] {
			wantMap[sf] = true
		}
		err := devicemedia.ReadMP4Frames(rc.VideoPaths[seg], wantMap, func(frameNum int, img *image.RGBA) error {
			meta, ok := bySeg[seg][frameNum]
			if !ok {
				return nil
			}
			outImg := scaleIOSRGBA(img, scale)
			fileName := fmt.Sprintf("frame_%04d_%+dms.%s", meta.Index, meta.HostRelMs, format)
			filePath := filepath.Join(outDir, fileName)
			if err := writeIOSFrameImage(filePath, outImg, format); err != nil {
				return err
			}
			b := outImg.Bounds()
			exported = append(exported, iosExportedFrameItem{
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
			return nil
		})
		if err != nil {
			return iosExportFramesResult{}, err
		}
	}

	return iosExportFramesResult{
		RecordingID: recID,
		OutDir:      outDir,
		Count:       len(exported),
		Truncated:   truncated,
		Frames:      exported,
	}, nil
}

type iosRGBSample struct{ r, g, b uint8 }

func isIOSNearBlackFrame(img *image.RGBA) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return false
	}
	var dark, total, sum int
	for gy := range iosFrameGridSize {
		y := b.Min.Y + (gy*h)/iosFrameGridSize
		for gx := range iosFrameGridSize {
			x := b.Min.X + (gx*w)/iosFrameGridSize
			off := img.PixOffset(x, y)
			r, g, bl := int(img.Pix[off]), int(img.Pix[off+1]), int(img.Pix[off+2])
			luma := (299*r + 587*g + 114*bl) / 1000
			if luma <= 18 {
				dark++
			}
			sum += luma
			total++
		}
	}
	return total > 0 && dark*10 >= total*9 && sum/total <= 18
}

func sampleIOSFrameGrid(img *image.RGBA) []iosRGBSample {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	out := make([]iosRGBSample, 0, iosFrameGridSize*iosFrameGridSize)
	for gy := range iosFrameGridSize {
		y := b.Min.Y + (gy*h)/iosFrameGridSize
		for gx := range iosFrameGridSize {
			x := b.Min.X + (gx*w)/iosFrameGridSize
			off := img.PixOffset(x, y)
			out = append(out, iosRGBSample{img.Pix[off], img.Pix[off+1], img.Pix[off+2]})
		}
	}
	return out
}

func iosGridDiffRatio(a, b []iosRGBSample) float64 {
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

func scaleIOSRGBA(src *image.RGBA, scale float64) *image.RGBA {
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

func writeIOSFrameImage(path string, img image.Image, format string) error {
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

func parseIOSTimeOffsetMs(s string) (int64, error) {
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

func resolveIOSLocalPath(cwd, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	if filepath.IsAbs(p) || strings.TrimSpace(cwd) == "" {
		return p
	}
	return filepath.Join(cwd, p)
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	dst := image.NewRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func (surf *iosSurface) attachFrameTapWithSeed(id string, onFrame func(*image.RGBA, int64, int64), onEOF func(string)) {
	surf.frameMu.RLock()
	seed := cloneRGBA(surf.lastFrame)
	surf.frameMu.RUnlock()

	surf.tapMu.Lock()
	defer surf.tapMu.Unlock()
	if seed != nil {
		now := time.Now().UnixNano()
		onFrame(seed, now/1000, now)
	}
	surf.tapID = id
	surf.frameTap = onFrame
	surf.tapEOF = onEOF
}

func (surf *iosSurface) detachFrameTap(id string) {
	surf.tapMu.Lock()
	if surf.tapID == id {
		surf.tapID = ""
		surf.frameTap = nil
		surf.tapEOF = nil
	}
	surf.tapMu.Unlock()
}

func (surf *iosSurface) dispatchFrame(img *image.RGBA, ptsUs, hostRecvNs int64) {
	surf.tapMu.Lock()
	tap := surf.frameTap
	surf.tapMu.Unlock()
	if tap != nil {
		tap(img, ptsUs, hostRecvNs)
	}
}

func (surf *iosSurface) closeFrameTap(reason string) {
	surf.tapMu.Lock()
	eof := surf.tapEOF
	surf.tapID = ""
	surf.frameTap = nil
	surf.tapEOF = nil
	surf.tapMu.Unlock()
	if eof != nil {
		eof(reason)
	}
}
