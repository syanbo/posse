//go:build darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func iosSolidFrame(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestIOSRecorderRotationSegmentsMarkersAndFramesExport(t *testing.T) {
	dataDir := t.TempDir()
	srv := &iosPluginServer{
		dataDir:   dataDir,
		recorders: map[string]*iosRecorder{},
		recByID:   map[string]*iosRecorder{},
	}

	recID := "rec_ios_test"
	recDir := filepath.Join(srv.recordingsRoot(), recID)
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mf, err := os.Create(filepath.Join(recDir, "markers.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	nowNs := time.Now().UnixNano()
	outMP4 := filepath.Join(t.TempDir(), "ios-rot.mp4")

	rec := &iosRecorder{
		id:          recID,
		udid:        "SIM-TEST-UDID",
		kind:        "simulator",
		dir:         recDir,
		outPath:     outMP4,
		encoder:     "IOSurface",
		startedAtNs: nowNs,
		lifeCtx:     lifeCtx,
		lifeCancel:  lifeCancel,
		frameCh:     make(chan iosQueuedFrame, 32),
		firstFrame:  make(chan struct{}),
		done:        make(chan struct{}),
		markerFile:  mf,
		receipt: iosRecordReceipt{
			ID:          recID,
			UDID:        "SIM-TEST-UDID",
			Kind:        "simulator",
			State:       "recording",
			Encoder:     "IOSurface",
			StartedAtNs: nowNs,
			OutPath:     outMP4,
			Dir:         recDir,
		},
	}
	srv.recorders["SIMTESTUDID"] = rec
	srv.recByID[recID] = rec

	go rec.runWriterLoop(srv)

	// 段 0（竖屏 96x128：黑帧 + 静止黑帧 + 红帧）
	rec.enqueueFrame(iosSolidFrame(96, 128, color.RGBA{0, 0, 0, 255}), 1_000_000, nowNs+10*int64(time.Millisecond))
	rec.enqueueFrame(iosSolidFrame(96, 128, color.RGBA{0, 0, 0, 255}), 1_033_333, nowNs+43*int64(time.Millisecond))
	srv.recordActionMarker("SIM-TEST-UDID", "key", "home", "iossim", nowNs+50*int64(time.Millisecond), nowNs+60*int64(time.Millisecond))
	rec.enqueueFrame(iosSolidFrame(96, 128, color.RGBA{230, 30, 30, 255}), 1_066_666, nowNs+76*int64(time.Millisecond))
	// 段 1（旋转为横屏 128x96：蓝帧）
	rec.enqueueFrame(iosSolidFrame(128, 96, color.RGBA{30, 30, 230, 255}), 1_120_000, nowNs+130*int64(time.Millisecond))

	select {
	case <-rec.firstFrame:
	case <-rec.done:
		t.Fatalf("writer loop exited before firstFrame (receipt=%+v)", rec.receipt)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for firstFrame")
	}
	rc, err := srv.stopRecording(context.Background(), recID, "", "stopped")
	if err != nil {
		t.Fatalf("stopRecording: %v", err)
	}
	if rc.State != "done" || rc.Segments != 2 || rc.FrameCount != 4 || len(rc.VideoPaths) != 2 {
		t.Fatalf("unexpected iOS receipt: %+v", rc)
	}
	for _, vp := range rc.VideoPaths {
		if fi, err := os.Stat(vp); err != nil || fi.Size() == 0 {
			t.Fatalf("missing segment MP4 %s: %v", vp, err)
		}
	}

	// 验证 frames.json 包含 markers + 近似 PTS + nearBlack
	rawTL, err := os.ReadFile(rc.FramesJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	var tl iosFramesTimeline
	if err := json.Unmarshal(rawTL, &tl); err != nil {
		t.Fatal(err)
	}
	if len(tl.Frames) != 4 || !tl.Frames[0].NearBlack || tl.Frames[2].NearBlack {
		t.Fatalf("unexpected iOS frames timeline: %+v", tl.Frames)
	}
	if len(tl.Markers) != 1 || tl.Markers[0].Via != "iossim" || tl.Markers[0].PTSRelMsApprox == nil {
		t.Fatalf("unexpected iOS markers: %+v", tl.Markers)
	}

	// 验证 record frames --only-changed 过滤掉第 2 帧静止黑帧，只导出 3 张图片
	exp, err := srv.exportRecordingFrames(recID, iosExportFramesOptions{
		OutDir:      filepath.Join(t.TempDir(), "frames"),
		OnlyChanged: true,
		Format:      "png",
		Scale:       0.5,
	})
	if err != nil {
		t.Fatalf("exportRecordingFrames: %v", err)
	}
	if exp.Count != 3 || len(exp.Frames) != 3 {
		t.Fatalf("expected 3 changed frames, got %+v", exp)
	}
	if exp.Frames[2].Width != 64 || exp.Frames[2].Height != 48 {
		t.Fatalf("expected scaled rotated frame 64x48, got %dx%d", exp.Frames[2].Width, exp.Frames[2].Height)
	}
}

func TestIOSRecordPathAndCLIValidation(t *testing.T) {
	if got := resolveIOSLocalPath("/tmp/work", "clip.mp4"); got != "/tmp/work/clip.mp4" {
		t.Fatalf("resolveIOSLocalPath = %q", got)
	}
	if ms, err := parseIOSTimeOffsetMs("1.2s"); err != nil || ms != 1200 {
		t.Fatalf("parseIOSTimeOffsetMs = %d, %v", ms, err)
	}
	srv := &iosPluginServer{
		dataDir:   t.TempDir(),
		recorders: map[string]*iosRecorder{},
		recByID:   map[string]*iosRecorder{},
	}
	for _, args := range [][]string{{"record"}, {"record", "--duration", "bad"}, {"record", "frames"}} {
		var out, errOut bytes.Buffer
		if code := srv.runIOSCLI(context.Background(), args, true, "", "", &out, &errOut); code == 0 {
			t.Fatalf("expected non-zero exit for %v", args)
		}
	}
}
