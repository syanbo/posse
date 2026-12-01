package app

import (
	"testing"

	"posse/internal/androiddevice"
)

func TestAndroidHotspotWiFiCode(t *testing.T) {
	cfg := androiddevice.HotspotConfig{SSID: `Posse;5G`, Password: `simulation\test`, Enabled: true, Security: "wpa2"}
	if got := hotspotWiFiCode(cfg); got != `WIFI:T:WPA;S:Posse\;5G;P:simulation\\test;;` {
		t.Fatal("incorrect Wi-Fi QR escaping")
	}
	cfg.Security = "open"
	if got := hotspotWiFiCode(cfg); got != `WIFI:T:nopass;S:Posse\;5G;;` {
		t.Fatal("open networks must omit credentials")
	}
	cfg.Enabled = false
	if hotspotWiFiCode(cfg) != "" {
		t.Fatal("inactive hotspot should not offer a QR code")
	}
}

func TestAndroidQualityDraftBounds(t *testing.T) {
	for _, x := range []struct {
		d  androidQualityDraft
		ok bool
	}{
		{androidQualityDraft{"0", "0", "8", false}, true},
		{androidQualityDraft{"1920", "60", "12", false}, true},
		{androidQualityDraft{"127", "60", "4", false}, false},
		{androidQualityDraft{"960", "241", "4", false}, false},
		{androidQualityDraft{"960", "30", "0", false}, false},
	} {
		if _, ok := x.d.parse(); ok != x.ok {
			t.Errorf("parse(%v) accepted = %t", x.d, ok)
		}
	}
}
