package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/plugins/android/internal/androidmirror"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSurfaceGOPCacheBoundedAndReleasedOnDestroy(t *testing.T) {
	const (
		sps = "000000016742c00ada189b0110000003001000000303c8f1226a"
		pps = "0000000168ce0fc8"
		idr = "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e"
		pf  = "000000010930000001419a20328330"
	)
	cfgPkt := append(mustHex(t, sps), mustHex(t, pps)...)
	idrPkt := mustHex(t, idr)
	pPkt := mustHex(t, pf)

	surf := &androidSurface{id: "s-gop"}
	now := time.Now().UnixNano()
	surf.dispatchPacket(androidmirror.Packet{Data: cfgPkt, Config: true}, now)
	surf.dispatchPacket(androidmirror.Packet{Data: idrPkt, KeyFrame: true, PTS: 1000}, now+1000)
	surf.dispatchPacket(androidmirror.Packet{Data: pPkt, PTS: 17667}, now+17000)

	var seeded []cachedVideoPacket
	eofReason := ""
	hasGOP := surf.attachPacketTapWithSeed("rec-1", func(pkt androidmirror.Packet, recvNs int64, preRoll bool) {
		if preRoll {
			seeded = append(seeded, cachedVideoPacket{pkt: pkt, hostRecvNs: recvNs})
		}
	}, func(reason string) {
		eofReason = reason
	})
	if !hasGOP || len(seeded) != 3 {
		t.Fatalf("expected hasGOP=true and 3 seeded packets (cfg+idr+p), got hasGOP=%v len=%d", hasGOP, len(seeded))
	}

	// 新 IDR 到来时自动替换旧 GOP，不会无限增长
	surf.dispatchPacket(androidmirror.Packet{Data: idrPkt, KeyFrame: true, PTS: 50000}, now+50000)
	surf.tapMu.Lock()
	if len(surf.gopCache.packets) != 1 {
		surf.tapMu.Unlock()
		t.Fatalf("expected new IDR to reset GOP to 1 packet, got %d", len(surf.gopCache.packets))
	}
	surf.tapMu.Unlock()

	// 超出 12 MiB 硬上限时丢弃缓存并标 overflowed
	huge := make([]byte, maxGOPCacheBytes+1)
	surf.dispatchPacket(androidmirror.Packet{Data: huge, PTS: 60000}, now+60000)
	surf.tapMu.Lock()
	if !surf.gopCache.overflowed || len(surf.gopCache.packets) != 0 {
		surf.tapMu.Unlock()
		t.Fatalf("expected GOP cache to drop on overflow, overflowed=%v len=%d", surf.gopCache.overflowed, len(surf.gopCache.packets))
	}
	surf.tapMu.Unlock()

	// 关闭窗口释放全部缓存并触发 EOF 回调
	surf.closePacketTapAndGOP("mirror_closed")
	if eofReason != "mirror_closed" {
		t.Fatalf("expected eofReason=mirror_closed, got %q", eofReason)
	}
	surf.tapMu.Lock()
	if surf.gopCache.bytes != 0 || surf.gopCache.latestConfig != nil || surf.gopCache.packets != nil {
		surf.tapMu.Unlock()
		t.Fatal("expected GOP cache to be completely cleared on close")
	}
	surf.tapMu.Unlock()
}

func TestFinalizeRecordingRotationSegmentsAndExportFrames(t *testing.T) {
	const (
		landSPS = "000000016742c00ada189b0110000003001000000303c8f1226a"
		portSPS = "0000016742c00ada10db0110000003001000000303c8f1226a"
		pps     = "0000000168ce0fc8"
		landIDR = "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e"
		portIDR = "0000016588843a118a000218f1c00040f63800087949c9c9d75d75d75d75d75d75d75d75d75d75e0"
		pf      = "000000010930000001419a20328330"
	)

	dataDir := t.TempDir()
	srv := &androidPluginServer{
		dataDir:   dataDir,
		recorders: map[string]*androidRecorder{},
		recByID:   map[string]*androidRecorder{},
	}

	recID := "rec_test_rot"
	recDir := filepath.Join(srv.recordingsRoot(), recID)
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}

	baseNs := time.Now().Add(-2 * time.Second).UnixNano()
	var streamBuf bytes.Buffer
	var idxBuf bytes.Buffer
	addPkt := func(raw []byte, ptsUs int64, hostOffMs int64, seg int, key, cfg bool) {
		off := int64(streamBuf.Len())
		streamBuf.Write(raw)
		line, _ := json.Marshal(recordIndexEntry{
			Off:        off,
			Len:        len(raw),
			PTS:        ptsUs,
			Key:        key,
			Config:     cfg,
			HostRecvNs: baseNs + hostOffMs*int64(time.Millisecond),
			Seg:        seg,
		})
		idxBuf.Write(line)
		idxBuf.WriteByte('\n')
	}

	// 段 0（横屏 96x64）
	addPkt(append(mustHex(t, landSPS), mustHex(t, pps)...), 0, 10, 0, false, true)
	addPkt(mustHex(t, landIDR), 1000000, 15, 0, true, false)
	addPkt(mustHex(t, pf), 1033333, 48, 0, false, false)
	// 段 1（旋转后竖屏 64x96，编码器 PTS 重置）
	addPkt(append(append(mustHex(t, portSPS), mustHex(t, pps)...), mustHex(t, portIDR)...), 200000, 200, 1, true, true)
	addPkt(mustHex(t, pf), 233333, 233, 1, false, false)

	if err := os.WriteFile(filepath.Join(recDir, "stream.h264"), streamBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "index.jsonl"), idxBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	mLine, _ := json.Marshal(recordMarker{
		Kind:         "key",
		Detail:       "back",
		Via:          "scrcpy",
		StartNs:      baseNs + 100*int64(time.Millisecond),
		EndNs:        baseNs + 105*int64(time.Millisecond),
		HostRelMs:    100,
		HostEndRelMs: 105,
	})
	if err := os.WriteFile(filepath.Join(recDir, "markers.jsonl"), append(mLine, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	outMP4 := filepath.Join(t.TempDir(), "clip.mp4")
	initRC := recordReceipt{
		ID:          recID,
		Serial:      "SER-TEST",
		State:       "recording",
		StartedAtNs: baseNs,
		OutPath:     outMP4,
		Dir:         recDir,
	}
	if err := writeReceiptFile(recDir, initRC); err != nil {
		t.Fatal(err)
	}

	// 模拟插件重启扫描：自动把未收尾录制标为 interrupted，随后 record stop <id> 可补做 mux！
	srv.initRecordings()
	persisted, err := readReceiptFile(recDir)
	if err != nil || persisted.State != "interrupted" {
		t.Fatalf("expected interrupted state after initRecordings, got %+v err=%v", persisted, err)
	}

	finalRC, err := srv.stopRecording(context.Background(), recID, "", "stopped")
	if err != nil {
		t.Fatalf("stopRecording recovery failed: %v", err)
	}
	if finalRC.State != "done" || finalRC.Segments != 2 || finalRC.FrameCount != 4 || len(finalRC.VideoPaths) != 2 {
		t.Fatalf("unexpected finalized receipt: %+v", finalRC)
	}
	for _, vp := range finalRC.VideoPaths {
		if fi, err := os.Stat(vp); err != nil || fi.Size() == 0 {
			t.Fatalf("expected non-empty segment video %s: %v", vp, err)
		}
	}

	// 验证 frames.json 包含双时钟与近似 PTS 对齐的 marker
	tlRaw, err := os.ReadFile(finalRC.FramesJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	var tl framesTimeline
	if err := json.Unmarshal(tlRaw, &tl); err != nil {
		t.Fatal(err)
	}
	if len(tl.Frames) != 4 || tl.Frames[0].Width != 96 || tl.Frames[2].Width != 64 {
		t.Fatalf("unexpected frames timeline: %+v", tl.Frames)
	}
	if len(tl.Markers) != 1 || tl.Markers[0].PTSRelMsApprox == nil || tl.Alignment != "approx" {
		t.Fatalf("unexpected markers alignment: %+v", tl.Markers)
	}

	// 验证 record frames 按时间窗导出真实图片
	fromMs := int64(0)
	toMs := int64(300)
	exp, err := srv.exportRecordingFrames(recID, exportFramesOptions{
		FromMs: &fromMs,
		ToMs:   &toMs,
		OutDir: filepath.Join(t.TempDir(), "exported"),
		Format: "png",
		Scale:  0.5,
	})
	if err != nil {
		t.Fatalf("exportRecordingFrames: %v", err)
	}
	if exp.Count != 4 || len(exp.Frames) != 4 {
		t.Fatalf("expected 4 exported frames, got %+v", exp)
	}
	if exp.Frames[0].Width != 48 || exp.Frames[0].Height != 32 {
		t.Fatalf("expected scaled 48x32 frame, got %dx%d", exp.Frames[0].Width, exp.Frames[0].Height)
	}
	if fi, err := os.Stat(exp.Frames[0].File); err != nil || fi.Size() == 0 {
		t.Fatalf("exported frame file missing: %v", err)
	}
}

func TestSurfaceGOPCacheSinglePacketConfigAndSessionReset(t *testing.T) {
	const (
		sps = "000000016742c00ada189b0110000003001000000303c8f1226a"
		pps = "0000000168ce0fc8"
		idr = "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e"
	)
	combined := append(append(mustHex(t, sps), mustHex(t, pps)...), mustHex(t, idr)...)
	surf := &androidSurface{id: "s-combined"}
	now := time.Now().UnixNano()
	// 同包合并 SPS+PPS+IDR 时，无需单独 config 包也应可快照
	surf.dispatchPacket(androidmirror.Packet{Data: combined, KeyFrame: true, PTS: 1000}, now)
	surf.tapMu.Lock()
	_, gop, ok := surf.gopCache.snapshot()
	surf.tapMu.Unlock()
	if !ok || len(gop) != 1 {
		t.Fatalf("expected single combined SPS+PPS+IDR packet to be snapshottable, ok=%v len=%d", ok, len(gop))
	}
	// 收到空 Data 会话头包（分辨率变更/重置）必须清空旧缓存
	surf.dispatchPacket(androidmirror.Packet{Width: 64, Height: 96}, now+1000)
	surf.tapMu.Lock()
	_, _, okAfter := surf.gopCache.snapshot()
	surf.tapMu.Unlock()
	if okAfter {
		t.Fatal("expected session reset header to clear GOP cache")
	}
}

func TestFinalizeRecordingPreRollNonMonotonicPTSAndOnlyChanged(t *testing.T) {
	const (
		sps = "000000016742c00ada189b0110000003001000000303c8f1226a"
		pps = "0000000168ce0fc8"
		idr = "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e"
		pf  = "000000010930000001419a20328330"
	)
	dataDir := t.TempDir()
	srv := &androidPluginServer{
		dataDir:   dataDir,
		recorders: map[string]*androidRecorder{},
		recByID:   map[string]*androidRecorder{},
	}
	recID := "rec_test_edge"
	recDir := filepath.Join(srv.recordingsRoot(), recID)
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}

	baseNs := time.Now().Add(-3 * time.Second).UnixNano()
	var streamBuf, idxBuf bytes.Buffer
	addPkt := func(raw []byte, ptsUs int64, hostOffMs int64, key, cfg, preRoll bool) {
		off := int64(streamBuf.Len())
		streamBuf.Write(raw)
		line, _ := json.Marshal(recordIndexEntry{
			Off:        off,
			Len:        len(raw),
			PTS:        ptsUs,
			Key:        key,
			Config:     cfg,
			HostRecvNs: baseNs + hostOffMs*int64(time.Millisecond),
			Seg:        0,
			PreRoll:    preRoll,
		})
		idxBuf.Write(line)
		idxBuf.WriteByte('\n')
	}

	// Pre-roll 帧（hostRelMs < 0）+ 重复 PTS + 正常 P 帧 + PTS 倒退触发自动切段
	addPkt(append(mustHex(t, sps), mustHex(t, pps)...), 0, -500, false, true, true)
	addPkt(mustHex(t, idr), 500000, -480, true, false, true)
	addPkt(mustHex(t, pf), 500000, 10, false, false, false)  // 重复 PTS -> 单调递增 +1us
	addPkt(mustHex(t, pf), 533333, 45, false, false, false)  // 同画幅静止帧（diffRatio == 0）
	addPkt(mustHex(t, idr), 100000, 120, true, false, false) // PTS 倒退 -> non_monotonic_pts 新段
	addPkt(mustHex(t, pf), 133333, 155, false, false, false)

	_ = os.WriteFile(filepath.Join(recDir, "stream.h264"), streamBuf.Bytes(), 0o644)
	_ = os.WriteFile(filepath.Join(recDir, "index.jsonl"), idxBuf.Bytes(), 0o644)

	outMP4 := filepath.Join(t.TempDir(), "edge.mp4")
	rc, err := finalizeRecordingDir(recDir, recordReceipt{
		ID:          recID,
		Serial:      "SER-EDGE",
		State:       "recording",
		StartedAtNs: baseNs,
		StoppedAtNs: baseNs + 300*int64(time.Millisecond),
		OutPath:     outMP4,
		Dir:         recDir,
	})
	if err != nil {
		t.Fatalf("finalizeRecordingDir: %v", err)
	}
	if rc.Segments != 2 || rc.FrameCount != 5 {
		t.Fatalf("expected 2 segments and 5 frames, got segments=%d frames=%d", rc.Segments, rc.FrameCount)
	}
	hasNonMonoWarn := false
	for _, w := range rc.Warnings {
		if w == "non_monotonic_pts" {
			hasNonMonoWarn = true
		}
	}
	if !hasNonMonoWarn {
		t.Fatalf("expected non_monotonic_pts warning, got %v", rc.Warnings)
	}

	// 默认排除 preroll，开启 IncludePreRoll 后才包含首帧
	expNoPre, err := srv.exportRecordingFrames(recID, exportFramesOptions{
		OutDir: filepath.Join(t.TempDir(), "nopre"),
		Format: "jpg",
	})
	if err != nil {
		t.Fatal(err)
	}
	if expNoPre.Count != 4 {
		t.Fatalf("expected 4 non-preroll frames, got %d", expNoPre.Count)
	}
	expWithPre, err := srv.exportRecordingFrames(recID, exportFramesOptions{
		OutDir:         filepath.Join(t.TempDir(), "withpre"),
		Format:         "jpg",
		IncludePreRoll: true,
		MaxFrames:      2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if expWithPre.Count != 2 || !expWithPre.Truncated {
		t.Fatalf("expected truncated count=2 with IncludePreRoll, got count=%d truncated=%v", expWithPre.Count, expWithPre.Truncated)
	}

	// OnlyChanged 过滤静止重复帧（本样本所有帧均为纯红帧，仅首帧 diffRatio=1.0）
	expChanged, err := srv.exportRecordingFrames(recID, exportFramesOptions{
		OutDir:         filepath.Join(t.TempDir(), "changed"),
		Format:         "jpg",
		OnlyChanged:    true,
		IncludePreRoll: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if expChanged.Count != 1 {
		t.Fatalf("expected OnlyChanged to retain only 1 changed frame out of identical red frames, got %d", expChanged.Count)
	}
}

func TestRecordMarkersStatusAndCLIValidation(t *testing.T) {
	dataDir := t.TempDir()
	srv := &androidPluginServer{
		dataDir:   dataDir,
		recorders: map[string]*androidRecorder{},
		recByID:   map[string]*androidRecorder{},
	}

	// 验证活跃录制下的 marker 写入与 status 查询
	recDir := filepath.Join(srv.recordingsRoot(), "rec_live")
	if err := os.MkdirAll(recDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mf, err := os.Create(filepath.Join(recDir, "markers.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	startNs := time.Now().Add(-500 * time.Millisecond).UnixNano()
	rec := &androidRecorder{
		id:          "rec_live",
		serial:      "SER-LIVE",
		dir:         recDir,
		startedAtNs: startNs,
		markerFile:  mf,
		receipt: recordReceipt{
			ID:          "rec_live",
			Serial:      "SER-LIVE",
			State:       "recording",
			StartedAtNs: startNs,
			OutPath:     filepath.Join(recDir, "live.mp4"),
			Dir:         recDir,
		},
	}
	srv.recorders["SER-LIVE"] = rec
	srv.recByID["rec_live"] = rec

	srv.recordActionMarker("SER-LIVE", "tap", "100,200", "scrcpy", startNs+100*int64(time.Millisecond), startNs+135*int64(time.Millisecond))
	_ = mf.Close()

	markers := loadRecordMarkers(recDir)
	if len(markers) != 1 || markers[0].Kind != "tap" || markers[0].Via != "scrcpy" || markers[0].HostRelMs != 100 || markers[0].HostEndRelMs != 135 {
		t.Fatalf("unexpected markers: %+v", markers)
	}
	list, err := srv.recordingStatus("", "SER-LIVE")
	if err != nil || len(list) != 1 || list[0].ID != "rec_live" || list[0].DurationMs <= 0 {
		t.Fatalf("unexpected recordingStatus: %+v err=%v", list, err)
	}

	// 验证时间偏移解析
	if ms, err := parseTimeOffsetMs("1.5s"); err != nil || ms != 1500 {
		t.Fatalf("parseTimeOffsetMs(1.5s) = %d, %v", ms, err)
	}
	if ms, err := parseTimeOffsetMs("250ms"); err != nil || ms != 250 {
		t.Fatalf("parseTimeOffsetMs(250ms) = %d, %v", ms, err)
	}
	if ms, err := parseTimeOffsetMs("420"); err != nil || ms != 420 {
		t.Fatalf("parseTimeOffsetMs(420) = %d, %v", ms, err)
	}
	if _, err := parseTimeOffsetMs("bad"); err == nil {
		t.Fatal("expected parseTimeOffsetMs(bad) to fail")
	}

	// 验证 CLI 参数校验（无设备调用的用法/参数错误路径）
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"record-no-sub", []string{"record"}},
		{"record-bad-duration", []string{"record", "--duration", "notadur"}},
		{"record-frames-missing-id", []string{"record", "frames"}},
		{"dumpsys-no-service", []string{"dumpsys"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := srv.runAndroidCLI(context.Background(), tc.args, true, "", "", &out, &errOut)
			if code == 0 {
				t.Fatalf("expected non-zero exit for %v, stdout=%s", tc.args, out.String())
			}
		})
	}
}
