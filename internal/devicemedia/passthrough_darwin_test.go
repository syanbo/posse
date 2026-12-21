package devicemedia

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func annexBToAVCCForTest(t *testing.T, hexStr string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(hexStr)
	if err != nil {
		t.Fatal(err)
	}
	start := []byte{0, 0, 1}
	pos := bytes.Index(raw, start)
	var out []byte
	for pos >= 0 {
		raw = raw[pos+3:]
		pos = bytes.Index(raw, start)
		nal := raw
		if pos >= 0 {
			nal = raw[:pos]
		}
		nal = bytes.TrimRight(nal, "\x00")
		if len(nal) == 0 {
			continue
		}
		out = binary.BigEndian.AppendUint32(out, uint32(len(nal)))
		out = append(out, nal...)
	}
	return out
}

func TestMuxH264MP4Passthrough(t *testing.T) {
	// 与 androidvideo 单测相同的合法 96x64 Annex B SPS/PPS/IDR/P 样本
	sps, _ := hex.DecodeString("6742c00ada189b0110000003001000000303c8f1226a")
	pps, _ := hex.DecodeString("68ce0fc8")
	idr := annexBToAVCCForTest(t, "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e")
	pFrame := annexBToAVCCForTest(t, "000000010930000001419a20328330")

	dst := filepath.Join(t.TempDir(), "passthrough.mp4")
	res, err := MuxH264MP4(dst, sps, pps, []H264Sample{
		{AVCC: idr, PTSUs: 0, DurationUs: 16667, KeyFrame: true},
		{AVCC: pFrame, PTSUs: 16667, DurationUs: 33333, KeyFrame: false},
		{AVCC: pFrame, PTSUs: 50000, DurationUs: 50000, KeyFrame: false},
	})
	if err != nil {
		t.Fatalf("MuxH264MP4: %v", err)
	}
	if res.Width != 96 || res.Height != 64 || res.Frames != 3 || res.DurationMs != 100 {
		t.Fatalf("unexpected mux result: %+v", res)
	}
	if len(res.QuantizedPTS) != 3 || res.QuantizedPTS[0] != 0 || res.QuantizedPTS[1] != 17 || res.QuantizedPTS[2] != 50 {
		t.Fatalf("unexpected quantized PTS: %v", res.QuantizedPTS)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, atom := range []string{"ftyp", "moov", "mdat", "avc1", "stss"} {
		if !bytes.Contains(data, []byte(atom)) {
			t.Fatalf("muxed MP4 missing %q atom", atom)
		}
	}
}

func TestMuxH264MP4ValidationAndDuplicatePTS(t *testing.T) {
	sps, _ := hex.DecodeString("6742c00ada189b0110000003001000000303c8f1226a")
	pps, _ := hex.DecodeString("68ce0fc8")
	idr := annexBToAVCCForTest(t, "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e")
	pFrame := annexBToAVCCForTest(t, "000000010930000001419a20328330")

	if _, err := MuxH264MP4("", sps, pps, []H264Sample{{AVCC: idr, KeyFrame: true}}); err == nil {
		t.Fatal("expected empty dstPath to fail")
	}
	if _, err := MuxH264MP4(filepath.Join(t.TempDir(), "a.mp4"), nil, pps, []H264Sample{{AVCC: idr, KeyFrame: true}}); err == nil {
		t.Fatal("expected empty SPS to fail")
	}
	if _, err := MuxH264MP4(filepath.Join(t.TempDir(), "a.mp4"), sps, pps, nil); err == nil {
		t.Fatal("expected empty samples to fail")
	}

	// 单帧静止屏（仅 1 个 IDR，持续 500ms）与重复 PTS 必须都能严格单调落盘
	dst := filepath.Join(t.TempDir(), "dup-pts.mp4")
	res, err := MuxH264MP4(dst, sps, pps, []H264Sample{
		{AVCC: idr, PTSUs: 0, DurationUs: 10000, KeyFrame: true},
		{AVCC: pFrame, PTSUs: 0, DurationUs: 500000, KeyFrame: false},
	})
	if err != nil {
		t.Fatalf("MuxH264MP4 duplicate PTS: %v", err)
	}
	if res.Frames != 2 || res.DurationMs < 500 {
		t.Fatalf("unexpected dup-PTS mux result: %+v", res)
	}
}
