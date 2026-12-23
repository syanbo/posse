package androidruntime

import (
	"strings"
	"testing"
)

func TestStorePersistenceAndOverrides(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)

	// 默认使用 original 预设（不限分辨率与帧率，8 Mbps）
	def := st.Defaults()
	if def.QualityPreset != PresetOriginal || def.MaxSize != 0 || def.FPS != 0 || def.BitrateMbps != 8 {
		t.Fatalf("unexpected default prefs: %+v", def)
	}

	// 更新全局为 sharp 预设并落盘
	def.QualityPreset = PresetSharp
	def.ClipboardMode = ClipboardSendOnly
	if err := st.SetDefaults(def); err != nil {
		t.Fatalf("SetDefaults: %v", err)
	}

	// 单设备覆盖为 smooth + 双向剪贴板
	mid := StableManagedID("HW123456", "usb1")
	smooth := PresetSmooth
	bi := ClipboardBidirectional
	if err := st.SetDeviceOverride(mid, DeviceOverride{
		QualityPreset: &smooth,
		ClipboardMode: &bi,
	}); err != nil {
		t.Fatalf("SetDeviceOverride: %v", err)
	}
	st.UpsertDevice(ManagedDevice{
		ManagedID:      mid,
		HardwareSerial: "HW123456",
		Model:          "Pixel 9",
		LastSerial:     "usb1",
		LastKind:       "usb",
		LastSeen:       100,
	})
	if err := st.SetAlias(mid, "测试主力机"); err != nil {
		t.Fatalf("SetAlias: %v", err)
	}
	if err := st.RecordWireless("192.168.1.20:5555", mid, "测试主力机"); err != nil {
		t.Fatalf("RecordWireless: %v", err)
	}

	// 重新加载，确认全部持久化且无丢失
	reloaded := NewStore(dir)
	if got := reloaded.Defaults(); got.QualityPreset != PresetSharp || got.MaxSize != 2560 || got.BitrateMbps != 16 || got.ClipboardMode != ClipboardSendOnly {
		t.Fatalf("reloaded defaults = %+v", got)
	}
	eff, hasOv := reloaded.EffectivePrefs(mid)
	if !hasOv || eff.QualityPreset != PresetSmooth || eff.MaxSize != 1280 || eff.BitrateMbps != 4 || eff.ClipboardMode != ClipboardBidirectional {
		t.Fatalf("reloaded effective = %+v, hasOv=%v", eff, hasOv)
	}
	if rec := reloaded.FindByHardwareSerial("HW123456"); rec == nil || rec.Alias != "测试主力机" {
		t.Fatalf("reloaded device = %+v", rec)
	}
	if hist := reloaded.WirelessHistory(); len(hist) != 1 || hist[0].Addr != "192.168.1.20:5555" {
		t.Fatalf("reloaded wireless history = %+v", hist)
	}

	// 自定义允许 maxSize=0（原生）、fps=0（不限）和高码率
	custom := NormalizePrefs(MirrorPrefs{
		QualityPreset: PresetCustom,
		MaxSize:       0,
		FPS:           0,
		BitrateMbps:   32,
	})
	if custom.QualityPreset != PresetCustom || custom.MaxSize != 0 || custom.FPS != 0 || custom.BitrateMbps != 32 {
		t.Fatalf("unexpected custom normalized prefs: %+v", custom)
	}
}

func TestGeneratePairingQRFormat(t *testing.T) {
	qr := GeneratePairingQR()
	if !strings.HasPrefix(qr.Payload, "WIFI:T:ADB;S:") || !strings.HasSuffix(qr.Payload, ";;") || qr.ServiceName == "" || qr.Password == "" {
		t.Fatalf("unexpected pairing QR: %+v", qr)
	}
}
