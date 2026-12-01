package androiddevice

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

type wifiBridgeTest struct {
	request []byte
	reply   string
}

func (b *wifiBridgeTest) DeviceCommand(_ context.Context, _ string, args ...string) (string, error) {
	if len(args) != 4 || !slices.Equal(args[:3], []string{"shell", "rm", "-f"}) {
		return "", errors.New("unexpected Android command")
	}
	return "", nil
}
func (b *wifiBridgeTest) DeviceInput(_ context.Context, _ string, input []byte, args ...string) ([]byte, error) {
	if strings.Contains(strings.Join(args, " "), "cat >") {
		return nil, nil
	}
	if args[len(args)-1] != "com.posse.device.WifiProxy" {
		return nil, errors.New("unexpected helper")
	}
	b.request = slices.Clone(input)
	return []byte(b.reply), nil
}
func TestAndroidWiFiProxyRequiresCurrentNetworkAndConfiguration(t *testing.T) {
	b := &wifiBridgeTest{reply: `{"network":"same-wifi","ssid":"Example","host":"old.example","port":"8080","bypass":"local"}`}
	d := Device{Serial: "test-device", Bridge: b}
	before, err := d.Proxy(t.Context())
	if err != nil || before.Network != "same-wifi" || string(b.request) != "{}" {
		t.Fatal("read network", err)
	}
	b.reply = `{"network":"same-wifi","ssid":"Example","host":"new.example","port":"8081","bypass":"*.example.org"}`
	want := Proxy{Host: "new.example", Port: "8081", Bypass: "*.example.org"}
	if err = d.SetProxy(t.Context(), before, want); err != nil {
		t.Fatal(err)
	}
	var request struct {
		Network  string
		Expected Proxy
		Proxy
	}
	if err = json.Unmarshal(b.request, &request); err != nil || request.Network != before.Network || request.Expected != before.Proxy || request.Proxy != want {
		t.Fatal("missing network or configuration guard")
	}
	for _, response := range []string{`{"error":"changed"}`, `{"error":"pending"}`, `{"error":"permission"}`, `{"network":"other-wifi"}`} {
		b.reply = response
		if err = d.SetProxy(t.Context(), before, want); err == nil {
			t.Fatal("unconfirmed Wi-Fi proxy change returned success")
		}
	}
}
