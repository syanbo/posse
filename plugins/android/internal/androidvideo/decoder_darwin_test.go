package androidvideo

import (
	"encoding/hex"
	"image"
	"testing"
)

func TestDecodeScreenRotation(t *testing.T) {
	// 两组 Annex B 红色测试帧，各有一个 IDR 和一个依赖它的 P 帧。
	const landscapeSPS = "000000016742c00ada189b0110000003001000000303c8f1226a"
	const portraitSPS = "0000016742c00ada10db0110000003001000000303c8f1226a"
	const pps = "0000000168ce0fc8"
	const landscapeIDR = "0000016588843a118a000218f1c00040f63800087949c9c9c9c9d75d75d75d75d75d75d75d75d75e"
	const portraitIDR = "0000016588843a118a000218f1c00040f63800087949c9c9d75d75d75d75d75d75d75d75d75d75e0"
	const predictive = "000000010930000001419a20328330"
	d, err := NewDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, step := range []struct {
		data string
		want image.Point
	}{
		{landscapeSPS, image.Point{}},
		{pps, image.Point{}},
		{landscapeIDR, image.Pt(96, 64)},
		{predictive, image.Pt(96, 64)},
		{portraitSPS + pps + portraitIDR, image.Pt(64, 96)},
		{predictive, image.Pt(64, 96)},
	} {
		packet, err := hex.DecodeString(step.data)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := d.Decode(packet)
		if err != nil {
			t.Fatal(err)
		}
		if step.want == (image.Point{}) {
			if frame != nil {
				t.Fatal("unexpected picture from configuration")
			}
			continue
		}
		if frame == nil || frame.Bounds().Size() != step.want {
			t.Fatalf("unexpected decoded dimensions, wanted %v", step.want)
		}
		p := frame.RGBAAt(step.want.X/2, step.want.Y/2)
		if p.R < 220 || p.B > 30 || p.G > 30 || p.A != 255 {
			t.Fatalf("unexpected decoded color: %v", p)
		}
	}
	d.Close()
	if _, err := d.Decode([]byte{0, 0, 1, 0x65}); err != errClosed {
		t.Fatalf("decoding after close: %v", err)
	}
}
