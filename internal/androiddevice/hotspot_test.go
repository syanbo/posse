package androiddevice

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

type hotspotBridge struct {
	t       *testing.T
	request struct {
		Config, Expected *HotspotConfig
		On               bool
	}
	original   HotspotConfig
	installed  string
	operations int
	response   []byte
}

func (b *hotspotBridge) DeviceCommand(_ context.Context, serial string, args ...string) (string, error) {
	b.t.Helper()
	if serial != "unique-device" || !slices.Equal(args, []string{"shell", "rm", "-f", b.installed}) {
		b.t.Fatalf("unexpected cleanup %q", args)
	}
	b.installed = ""
	return "", nil
}

func (b *hotspotBridge) DeviceInput(_ context.Context, serial string, data []byte, args ...string) ([]byte, error) {
	b.t.Helper()
	line := strings.Join(args, " ")
	if serial != "unique-device" || bytes.Contains([]byte(line), []byte(b.original.Password)) {
		b.t.Fatal("private data in command arguments or incorrect device")
	}
	if strings.Contains(line, "cat >") {
		if !bytes.HasPrefix(data, []byte("dex\n")) || b.installed != "" || !strings.Contains(line, "chmod 400") {
			b.t.Fatal("unexpected helper deployment")
		}
		_, path, _ := strings.Cut(line, "chmod 400 ")
		b.installed = path
		return nil, nil
	}
	if !slices.Equal(args, []string{"shell", "-T", "CLASSPATH=" + b.installed, "app_process", "/", "com.posse.device.Hotspot"}) || b.installed == "" {
		b.t.Fatal("unbound helper")
	}
	b.operations++
	if err := json.Unmarshal(data, &b.request); err != nil {
		b.t.Fatal(err)
	}
	if b.response != nil {
		return b.response, nil
	}
	reply := b.original
	if b.request.Config != nil {
		reply = *b.request.Config
		reply.Enabled = b.request.On
	}
	return json.Marshal(map[string]HotspotConfig{"Config": reply})
}

func TestHotspotRequest(t *testing.T) {
	cfg := HotspotConfig{SSID: "test '& network", Security: "wpa2", Password: "secret test \"'", Band: "auto"}
	b := &hotspotBridge{t: t, original: cfg}
	d := Device{Bridge: b, Serial: "unique-device"}
	got, err := d.GetHotspot(t.Context())
	if err != nil || got.expected == nil || *got.expected != cfg || b.installed != "" {
		t.Fatalf("initial snapshot: %v", err)
	}
	got.Band = "5"
	got, err = d.UpdateHotspot(t.Context(), got, true)
	if err != nil || !got.Enabled || got.Band != "5" || b.request.Expected == nil || *b.request.Expected != cfg || b.installed != "" {
		t.Fatalf("update snapshot: %v", err)
	}
	b.response = []byte(`{"Error":"conflict"}`)
	if _, err = d.UpdateHotspot(t.Context(), got, false); err == nil || !strings.Contains(err.Error(), "changed") || b.installed != "" {
		t.Fatal("stale snapshot was accepted or helper leaked")
	}
	b.response = []byte("secret test: android error")
	if _, err = d.GetHotspot(t.Context()); err == nil || strings.Contains(err.Error(), "secret test") || b.installed != "" {
		t.Fatal("unexpected output was exposed or helper leaked")
	}
	got.Password = "x"
	if _, err = d.UpdateHotspot(t.Context(), got, true); err == nil || b.operations != 4 {
		t.Fatal("invalid change ran on device")
	}
}
