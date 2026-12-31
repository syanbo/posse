//go:build unix

package plugin

import (
	"image"
	"sync"
	"testing"
)

func TestSHMRingNV12PaddedAndOddWidth(t *testing.T) {
	// 覆盖奇数宽高（375x667）与带行填充的源 CoreVideo 平面，验证 UVStride 恒为偶数且像素无错位。
	const w, h = 375, 667
	const srcYStride = 384
	const srcUVStride = 400
	ch := (h + 1) / 2
	dstYStride, dstUVStride, _, _, total := NV12Layout(w, h)
	if dstUVStride%2 != 0 || dstUVStride != 376 {
		t.Fatalf("dstUVStride = %d, want even 376", dstUVStride)
	}

	ring, err := CreateSHMRing(t.TempDir(), total+4096)
	if err != nil {
		t.Fatalf("CreateSHMRing: %v", err)
	}
	defer ring.Close()

	ySrc := make([]byte, srcYStride*h)
	uvSrc := make([]byte, srcUVStride*ch)
	for r := 0; r < h; r++ {
		for c := 0; c < w; c++ {
			ySrc[r*srcYStride+c] = byte((r + c) & 0xFF)
		}
	}
	for r := 0; r < ch; r++ {
		for c := 0; c < dstUVStride; c++ {
			uvSrc[r*srcUVStride+c] = byte((r*3 + c + 17) & 0xFF)
		}
	}

	seq, err := ring.WriteNV12(w, h, 90, YUVMatrixBT709, true, 123456, ySrc, srcYStride, uvSrc, srcUVStride)
	if err != nil {
		t.Fatalf("WriteNV12: %v", err)
	}

	// 旧 RGBA 读者遇到 NV12 帧应明确返回格式错误而非误报 stride 损坏。
	if _, _, _, err := ring.CopyLatest(nil, 0); err == nil {
		t.Fatal("CopyLatest expected error on NV12 frame")
	}

	var dstRGBA *image.RGBA
	var dstNV12 *NV12Frame
	_, dstNV12, meta, ok, contested, err := ring.CopyLatestFrame(dstRGBA, dstNV12, 0)
	if err != nil || !ok || contested {
		t.Fatalf("CopyLatestFrame ok=%v contested=%v err=%v", ok, contested, err)
	}
	if meta.Seq != seq || meta.Format != FrameFormatNV12 || meta.Orientation != 90 || meta.Matrix != YUVMatrixBT709 || !meta.FullRange {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if dstNV12.YStride != dstYStride || dstNV12.UVStride != dstUVStride {
		t.Fatalf("unexpected strides: y=%d uv=%d", dstNV12.YStride, dstNV12.UVStride)
	}
	yp := dstNV12.YPlane()
	uvp := dstNV12.UVPlane()
	for r := 0; r < h; r++ {
		for c := 0; c < w; c++ {
			if yp[r*dstYStride+c] != byte((r+c)&0xFF) {
				t.Fatalf("Y mismatch at (%d,%d)", c, r)
			}
		}
	}
	for r := 0; r < ch; r++ {
		for c := 0; c < dstUVStride; c++ {
			if uvp[r*dstUVStride+c] != byte((r*3+c+17)&0xFF) {
				t.Fatalf("UV mismatch at (%d,%d)", c, r)
			}
		}
	}
	rgba := dstNV12.ToRGBA(nil)
	if rgba.Bounds().Dx() != w || rgba.Bounds().Dy() != h {
		t.Fatalf("ToRGBA bounds = %v, want %dx%d", rgba.Bounds(), w, h)
	}
}

func TestSHMRingNV12ConcurrentReadWrite(t *testing.T) {
	const w, h = 160, 120
	_, dstUVStride, yBytes, uvBytes, total := NV12Layout(w, h)
	ring, err := CreateSHMRing(t.TempDir(), total+1024)
	if err != nil {
		t.Fatalf("CreateSHMRing: %v", err)
	}
	defer ring.Close()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		var lastSeq uint64
		var nv12 *NV12Frame
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, nv12, meta, ok, _, err := ring.CopyLatestFrame(nil, nv12, lastSeq)
			if err != nil {
				t.Errorf("CopyLatestFrame err: %v", err)
				return
			}
			if ok {
				if meta.Format != FrameFormatNV12 || nv12 == nil || len(nv12.YPlane()) != yBytes || len(nv12.UVPlane()) != uvBytes {
					t.Errorf("corrupt NV12 frame meta=%+v", meta)
					return
				}
				lastSeq = meta.Seq
			}
		}
	}()

	yBuf := make([]byte, yBytes)
	uvBuf := make([]byte, uvBytes)
	for i := 0; i < 120; i++ {
		yBuf[0] = byte(i)
		uvBuf[0] = byte(255 - i)
		if _, err := ring.WriteNV12(w, h, 0, YUVMatrixBT709, false, int64(i), yBuf, w, uvBuf, dstUVStride); err != nil {
			t.Fatalf("WriteNV12 %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
}
