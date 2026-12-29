package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

// fakePNGHeader 构造仅含合法 PNG 签名与 IHDR 尺寸头的极小字节流，用于测试读盘/解码前的尺寸拦截。
func fakePNGHeader(w, h uint32) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	b.Write(lenBuf[:])
	b.WriteString("IHDR")
	b.Write(ihdr[:])
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr[:]...))
	binary.BigEndian.PutUint32(lenBuf[:], crc)
	b.Write(lenBuf[:])
	return b.Bytes()
}

func TestDecodeDocImageAndLoadDiffImageRejectOversizedDimensions(t *testing.T) {
	hdr := fakePNGHeader(10000, 10000) // 1 亿像素 > docImageMaxPixels (5000 万)
	p := filepath.Join(t.TempDir(), "huge.png")
	if err := os.WriteFile(p, hdr, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := decodeDocImage(p)
	var tooLarge imageTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.w != 10000 || tooLarge.h != 10000 {
		t.Fatalf("expected imageTooLarge(10000x10000), got %v", err)
	}

	di := loadDiffImage(hdr, true)
	if di.img != nil || !strings.Contains(di.err, "10000x10000") {
		t.Fatalf("expected loadDiffImage to reject 10000x10000 without decoding bitmap, got %+v", di)
	}
}

func TestApplyDefaultWindowMemoryLimitRespectsEnv(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	t.Setenv("GOMEMLIMIT", "")
	applyDefaultWindowMemoryLimit()
	if got := debug.SetMemoryLimit(-1); got != defaultWindowMemoryLimit {
		t.Fatalf("expected default memory limit %d, got %d", defaultWindowMemoryLimit, got)
	}

	debug.SetMemoryLimit(prev)
	t.Setenv("GOMEMLIMIT", "256MiB")
	applyDefaultWindowMemoryLimit()
	if got := debug.SetMemoryLimit(-1); got != prev {
		t.Fatalf("expected explicit GOMEMLIMIT env to skip default override, got %d (want %d)", got, prev)
	}
}

func TestCtlMemoryReturnsStatsAndValidHeapProfile(t *testing.T) {
	a := &app{}
	raw, err := json.Marshal(appMemoryParams{GC: true, IncludeHeapProfile: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.ctlMemory(context.Background(), raw)
	if err != nil {
		t.Fatalf("ctlMemory failed: %v", err)
	}
	res, ok := out.(appMemoryResult)
	if !ok {
		t.Fatalf("expected appMemoryResult, got %T", out)
	}
	if res.Pid <= 0 || res.HeapAllocBytes == 0 || res.HeapSysBytes == 0 || res.Goroutines <= 0 {
		t.Fatalf("unexpected memory stats: %+v", res)
	}
	if res.HeapProfileB64 == "" {
		t.Fatal("expected non-empty heapProfileB64")
	}
	profBytes, err := base64.StdEncoding.DecodeString(res.HeapProfileB64)
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(profBytes))
	if err != nil {
		t.Fatalf("expected gzip pprof payload: %v", err)
	}
	zr.Close()
}
